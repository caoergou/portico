package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func setRouteAccountAndProvider(t *testing.T, e *env, deploymentID, connectionID, providerID string) {
	t.Helper()
	e.g.channels.mu.Lock()
	defer e.g.channels.mu.Unlock()
	rows := slices.Clone(e.g.channels.rows)
	found := false
	for i := range rows {
		if rows[i].ID == deploymentID {
			if connectionID != "" {
				rows[i].ConnectionID = connectionID
			}
			rows[i].providerID = providerID
			found = true
		}
	}
	if !found {
		t.Fatalf("deployment %s not found", deploymentID)
	}
	e.g.channels.rows = rows
}

func readSingleAuditedRow(t *testing.T, e *env, reqID string) auditedRow {
	t.Helper()
	code, _, rawAudit := e.do("GET", "/admin/api/audit?request_id="+reqID, "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("audit %s returned %d: %s", reqID, code, rawAudit)
	}
	var payload struct {
		Rows []auditedRow `json:"rows"`
	}
	if err := json.Unmarshal([]byte(rawAudit), &payload); err != nil || len(payload.Rows) != 1 {
		t.Fatalf("unexpected audit payload for %s: %s (err=%v)", reqID, rawAudit, err)
	}
	return payload.Rows[0]
}

func TestBalanceExhaustedStopsChoosingAccountAndExplainsWhy(t *testing.T) {
	t.Parallel()
	const secretMarker = "secret-provider-balance-msg-4422"

	for _, tc := range []struct {
		name       string
		providerID string
		status     int
		body       string
		stream     bool
	}{
		{
			name:       "openai 429 insufficient_quota",
			providerID: "openai",
			status:     http.StatusTooManyRequests,
			body:       `{"error":{"message":"You exceeded your current quota ` + secretMarker + `","type":"insufficient_quota","code":"insufficient_quota"}}`,
		},
		{
			name:       "deepseek 402 payment required",
			providerID: "deepseek",
			status:     http.StatusPaymentRequired,
			body:       `{"error":{"message":"Insufficient Balance ` + secretMarker + `","type":"invalid_request_error"}}`,
		},
		{
			name:       "anthropic 400 credit balance low",
			providerID: "anthropic",
			status:     http.StatusBadRequest,
			body:       `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low to access the Anthropic API ` + secretMarker + `"}}`,
		},
		{
			name:       "minimax 200 inline base_resp 1008",
			providerID: "minimax-cn",
			status:     http.StatusOK,
			body:       `{"choices":null,"base_resp":{"status_code":1008,"status_msg":"insufficient balance ` + secretMarker + `"}}`,
		},
		{
			name:       "minimax 200 inline base_resp 1008 on stream request",
			providerID: "minimax-cn",
			status:     http.StatusOK,
			stream:     true,
			body:       `{"base_resp":{"status_code":1008,"status_msg":"insufficient balance ` + secretMarker + `"}}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t)
			var primaryHits, siblingHits, backupHits atomic.Int32

			primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				primaryHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			t.Cleanup(primarySrv.Close)

			siblingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				siblingHits.Add(1)
				poolReply(chatAPI)(w, r)
			}))
			t.Cleanup(siblingSrv.Close)

			backupSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				backupHits.Add(1)
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
					_, _ = w.Write([]byte("data: {\"id\":\"1\",\"choices\":[{\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1}}\n\ndata: [DONE]\n\n"))
					return
				}
				poolReply(chatAPI)(w, r)
			}))
			t.Cleanup(backupSrv.Close)

			// Two routes on the same exhausted account (conn-empty), plus one healthy backup account (conn-backup).
			for _, ch := range []Channel{
				{ID: "dep-primary", Name: "Exhausted Primary", Protocol: string(chatAPI), BaseURL: primarySrv.URL + "/v1", PublicModel: "pool", UpstreamModel: "m1", Priority: 20, Enabled: true},
				{ID: "dep-sibling", Name: "Exhausted Sibling", Protocol: string(chatAPI), BaseURL: siblingSrv.URL + "/v1", PublicModel: "other-model", UpstreamModel: "m2", Priority: 20, Enabled: true},
				{ID: "dep-backup", Name: "Healthy Backup", Protocol: string(chatAPI), BaseURL: backupSrv.URL + "/v1", PublicModel: "pool", UpstreamModel: "m1", Priority: 10, Enabled: true},
			} {
				if _, err := e.g.saveChannel(ch, true); err != nil {
					t.Fatal(err)
				}
			}
			setRouteAccountAndProvider(t, e, "dep-primary", "conn-empty", tc.providerID)
			setRouteAccountAndProvider(t, e, "dep-sibling", "conn-empty", tc.providerID)
			setRouteAccountAndProvider(t, e, "dep-backup", "conn-backup", "openai")

			send := func(modelName string) *httptest.ResponseRecorder {
				payload := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, modelName, tc.stream)
				req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(payload))
				req.Header.Set("Authorization", "Bearer kb")
				rec := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(rec, req)
				e.g.Bus.Wait()
				return rec
			}

			// 1. First request fails over from dep-primary to dep-backup and pauses conn-empty.
			w1 := send("pool")
			if w1.Code != http.StatusOK || primaryHits.Load() != 1 || backupHits.Load() != 1 {
				t.Fatalf("first call did not fail over cleanly: status=%d primary=%d backup=%d body=%s", w1.Code, primaryHits.Load(), backupHits.Load(), w1.Body.String())
			}
			if strings.Contains(w1.Body.String(), secretMarker) {
				t.Fatalf("secret marker leaked: %s", w1.Body.String())
			}

			dh := e.g.RouterHealth()["dep-primary"]
			if dh.State != HealthCredentialPaused || dh.Reason != "balance_exhausted" {
				t.Fatalf("expected dep-primary paused with balance_exhausted, got %+v", dh)
			}

			// 2. Next call to "pool" skips dep-primary completely without touching primarySrv.
			w2 := send("pool")
			if w2.Code != http.StatusOK || primaryHits.Load() != 1 || backupHits.Load() != 2 {
				t.Fatalf("exhausted route continued being chosen: status=%d primary=%d backup=%d", w2.Code, primaryHits.Load(), backupHits.Load())
			}

			// 3. Sibling route on the same exhausted account (conn-empty) also stops being chosen!
			wSibling := send("other-model")
			if wSibling.Code == http.StatusOK || siblingHits.Load() != 0 {
				t.Fatalf("sibling route on balance-exhausted account should not be called: status=%d hits=%d body=%s", wSibling.Code, siblingHits.Load(), wSibling.Body.String())
			}

			// 4. Verify admin audit records attempt failure_class == "balance_exhausted" and zero raw text leak.
			firstRow := readSingleAuditedRow(t, e, w1.Header().Get("X-Tollarch-Request-Id"))
			if len(firstRow.Attempts) != 2 || firstRow.Attempts[0].FailureClass != "balance_exhausted" || strings.Contains(firstRow.Error, secretMarker) {
				t.Fatalf("expected attempt[0].FailureClass=balance_exhausted without secret leak, got %+v", firstRow)
			}

			// 5. Skipped route on exhausted account reports cause == "balance_exhausted" & charge == "not_billed" to admin.
			siblingRow := readSingleAuditedRow(t, e, wSibling.Header().Get("X-Tollarch-Request-Id"))
			if siblingRow.Cause != "balance_exhausted" || siblingRow.Charge != "not_billed" || strings.Contains(siblingRow.Error, secretMarker) {
				t.Fatalf("expected admin audit cause=balance_exhausted charge=not_billed: %+v", siblingRow)
			}
		})
	}
}

func TestFailureClassesRoutingAndINV02Invariants(t *testing.T) {
	t.Parallel()
	const secretMarker = "secret-upstream-detail-8833"

	t.Run("model_not_found cools only the missing model route, not sibling models on same account", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		var missingHits, siblingHits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] == "retired-model" {
				missingHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"1211","message":"模型不存在 ` + secretMarker + `"}}`))
				return
			}
			siblingHits.Add(1)
			poolReply(chatAPI)(w, r)
		}))
		t.Cleanup(srv.Close)

		for _, ch := range []Channel{
			{ID: "dep-retired", Name: "Zhipu Retired", Protocol: string(chatAPI), BaseURL: srv.URL + "/v1", PublicModel: "m-retired", UpstreamModel: "retired-model", Priority: 10, Enabled: true},
			{ID: "dep-alive", Name: "Zhipu Alive", Protocol: string(chatAPI), BaseURL: srv.URL + "/v1", PublicModel: "m-alive", UpstreamModel: "alive-model", Priority: 10, Enabled: true},
		} {
			if _, err := e.g.saveChannel(ch, true); err != nil {
				t.Fatal(err)
			}
		}
		setRouteAccountAndProvider(t, e, "dep-retired", "conn-zhipu", "zhipuai")
		setRouteAccountAndProvider(t, e, "dep-alive", "conn-zhipu", "zhipuai")

		req1 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m-retired","messages":[{"role":"user","content":"hi"}]}`))
		req1.Header.Set("Authorization", "Bearer kb")
		w1 := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w1, req1)
		e.g.Bus.Wait()

		if strings.Contains(w1.Body.String(), secretMarker) {
			t.Fatalf("secret leaked: %s", w1.Body.String())
		}
		dh := e.g.RouterHealth()["dep-retired"]
		if dh.State != HealthCooldown || dh.Reason != "model_not_found" {
			t.Fatalf("expected dep-retired in cooldown with model_not_found, got %+v", dh)
		}
		retiredAudit := readSingleAuditedRow(t, e, w1.Header().Get("X-Tollarch-Request-Id"))
		if retiredAudit.Cause != "model_not_found" || retiredAudit.Charge != "not_billed" {
			t.Fatalf("expected cause=model_not_found charge=not_billed, got %+v", retiredAudit)
		}

		// Sibling model on the same account remains healthy and serves traffic!
		req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"m-alive","messages":[{"role":"user","content":"hi"}]}`))
		req2.Header.Set("Authorization", "Bearer kb")
		w2 := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w2, req2)
		e.g.Bus.Wait()
		if w2.Code != http.StatusOK || siblingHits.Load() != 1 {
			t.Fatalf("sibling model on same account was wrongly blocked: status=%d hits=%d body=%s", w2.Code, siblingHits.Load(), w2.Body.String())
		}
	})

	t.Run("region_refused cools only the deployment and fails over cleanly", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		_, primaryHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":{"code":"unsupported_country_region_territory","message":"Country, region, or territory not supported ` + secretMarker + `"}}`))
		})
		_, backupHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
		setRouteAccountAndProvider(t, e, "a", "conn-shared", "openai")
		var siblingHits atomic.Int32
		sibSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			siblingHits.Add(1)
			poolReply(chatAPI)(w, r)
		}))
		t.Cleanup(sibSrv.Close)
		if _, err := e.g.saveChannel(Channel{ID: "sib", Name: "Sibling", Protocol: string(chatAPI), BaseURL: sibSrv.URL + "/v1", PublicModel: "other-model", UpstreamModel: "m2", Priority: 10, Enabled: true}, true); err != nil {
			t.Fatal(err)
		}
		setRouteAccountAndProvider(t, e, "sib", "conn-shared", "openai")

		w := poolClientRequest(t, e, chatAPI)
		if w.Code != http.StatusOK || primaryHits.Load() != 1 || backupHits.Load() != 1 {
			t.Fatalf("expected failover on region_refused: status=%d primary=%d backup=%d", w.Code, primaryHits.Load(), backupHits.Load())
		}
		if dh := e.g.RouterHealth()["a"]; dh.State != HealthCooldown || dh.Reason != "region_refused" {
			t.Fatalf("expected cooldown/region_refused, got %+v", dh)
		}
		// Sibling model on the same ConnectionID remains unaffected!
		reqSib := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"other-model","messages":[{"role":"user","content":"hi"}]}`))
		reqSib.Header.Set("Authorization", "Bearer kb")
		wSib := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(wSib, reqSib)
		e.g.Bus.Wait()
		if wSib.Code != http.StatusOK || siblingHits.Load() != 1 {
			t.Fatalf("sibling model on same account was wrongly paused by region_refused: status=%d hits=%d body=%s", wSib.Code, siblingHits.Load(), wSib.Body.String())
		}
	})

	t.Run("content_refused does not fail over and does not cool down route", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		_, primaryHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"code":"DataInspectionFailed","message":"sensitive prompt echo ` + secretMarker + `"}}`))
		})
		_, backupHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
		setRouteProvider(t, e, "a", "qwen")

		w := poolClientRequest(t, e, chatAPI)
		if primaryHits.Load() != 1 || backupHits.Load() != 0 {
			t.Fatalf("content_refused must not fail over: primary=%d backup=%d", primaryHits.Load(), backupHits.Load())
		}
		if strings.Contains(w.Body.String(), secretMarker) {
			t.Fatalf("secret leaked on content_refused: %s", w.Body.String())
		}
		if dh := e.g.RouterHealth()["a"]; dh.State != HealthHealthy {
			t.Fatalf("content_refused must not cool down route: %+v", dh)
		}
		row := readSingleAuditedRow(t, e, w.Header().Get("X-Tollarch-Request-Id"))
		if row.Cause != "content_refused" || row.Charge != "not_billed" {
			t.Fatalf("expected cause=content_refused charge=not_billed in audit: %+v", row)
		}
	})

	t.Run("INV-02 balance_exhausted with reported usage never fails over", func(t *testing.T) {
		t.Parallel()
		e := setup(t)
		_, primaryHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusPaymentRequired)
			_, _ = w.Write([]byte(`{"error":{"message":"balance exhausted mid-run ` + secretMarker + `","code":"insufficient_quota"},"usage":{"prompt_tokens":9,"completion_tokens":2}}`))
		})
		_, backupHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
		setRouteProvider(t, e, "a", "openai")

		w := poolClientRequest(t, e, chatAPI)
		if primaryHits.Load() != 1 || backupHits.Load() != 0 || w.Header().Get("X-Should-Retry") != "false" {
			t.Fatalf("billed error must never fail over: primary=%d backup=%d retry=%q", primaryHits.Load(), backupHits.Load(), w.Header().Get("X-Should-Retry"))
		}
	})
}

func TestContextTooLongClientExpectedFormatsIssue286(t *testing.T) {
	t.Parallel()
	const secretMarker = "raw-provider-context-echo-secret-5566"

	upstreams := []struct {
		name       string
		protocol   modelAPI
		providerID string
		status     int
		body       string
	}{
		{
			name:       "openai_chat_upstream",
			protocol:   chatAPI,
			providerID: "openai",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"This model's maximum context length is 128000 tokens. ` + secretMarker + `","type":"invalid_request_error","param":"messages","code":"context_length_exceeded"}}`,
		},
		{
			name:       "anthropic_messages_upstream",
			protocol:   messagesAPI,
			providerID: "anthropic",
			status:     http.StatusBadRequest,
			body:       `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 210000 tokens > 200000 maximum ` + secretMarker + `"}}`,
		},
		{
			name:       "openai_responses_upstream",
			protocol:   responsesAPI,
			providerID: "openai",
			status:     http.StatusBadRequest,
			body:       `{"error":{"message":"context window exceeded ` + secretMarker + `","type":"invalid_request_error","code":"context_length_exceeded"}}`,
		},
		{
			name:       "gemini_native_upstream",
			protocol:   geminiAPI,
			providerID: "gemini",
			status:     http.StatusBadRequest,
			body:       `{"error":{"code":400,"message":"The input token count exceeds the maximum number of tokens allowed ` + secretMarker + `","status":"INVALID_ARGUMENT"}}`,
		},
		{
			name:       "minimax_http200_inline_1039",
			protocol:   chatAPI,
			providerID: "minimax-cn",
			status:     http.StatusOK,
			body:       `{"choices":null,"base_resp":{"status_code":1039,"status_msg":"token limit ` + secretMarker + `"}}`,
		},
	}

	clients := []modelAPI{messagesAPI, chatAPI, responsesAPI, geminiAPI}

	for _, client := range clients {
		for _, up := range upstreams {
			if client != up.protocol && !clientTranslates(client, string(up.protocol)) {
				continue
			}
			t.Run(string(client)+"_via_"+up.name, func(t *testing.T) {
				t.Parallel()
				e := setup(t)
				var primaryHits, backupHits atomic.Int32

				pSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					primaryHits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(up.status)
					_, _ = w.Write([]byte(up.body))
				}))
				t.Cleanup(pSrv.Close)

				bSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					backupHits.Add(1)
					poolReply(up.protocol)(w, r)
				}))
				t.Cleanup(bSrv.Close)

				if up.protocol == geminiAPI {
					for _, ch := range []Channel{
						newGeminiTestChannel("a", "ctx-pool", "gemini-2.5-flash", pSrv.URL, 20),
						newGeminiTestChannel("b", "ctx-pool", "gemini-2.5-flash", bSrv.URL, 10),
					} {
						if _, err := e.g.saveChannel(ch, true); err != nil {
							t.Fatal(err)
						}
					}
				} else {
					pBase, bBase := pSrv.URL+"/v1", bSrv.URL+"/v1"
					if up.protocol == messagesAPI {
						pBase, bBase = pSrv.URL, bSrv.URL
					}
					for _, ch := range []Channel{
						{ID: "a", ConnectionID: "conn-a", Name: "Primary", Protocol: string(up.protocol), BaseURL: pBase, PublicModel: "ctx-pool", UpstreamModel: "up-m", Priority: 20, Enabled: true},
						{ID: "b", ConnectionID: "conn-b", Name: "Backup", Protocol: string(up.protocol), BaseURL: bBase, PublicModel: "ctx-pool", UpstreamModel: "up-m", Priority: 10, Enabled: true},
					} {
						if _, err := e.g.saveChannel(ch, true); err != nil {
							t.Fatal(err)
						}
					}
				}
				setRouteProvider(t, e, "a", up.providerID)

				var req *http.Request
				switch client {
				case messagesAPI:
					req = httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"ctx-pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`))
					req.Header.Set("Authorization", "Bearer kb")
				case chatAPI:
					req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"ctx-pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`))
					req.Header.Set("Authorization", "Bearer kb")
				case responsesAPI:
					req = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(`{"model":"ctx-pool","max_output_tokens":32,"input":"hello"}`))
					req.Header.Set("Authorization", "Bearer kb")
				case geminiAPI:
					req = httptest.NewRequest(http.MethodPost, "/v1beta/models/ctx-pool:generateContent", strings.NewReader(`{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`))
					req.Header.Set("X-Goog-Api-Key", "kb")
				}
				req.Header.Set("Content-Type", "application/json")

				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, req)
				e.g.Bus.Wait()

				raw := w.Body.String()
				reqID := w.Header().Get("X-Tollarch-Request-Id")
				if w.Code != http.StatusBadRequest || reqID == "" {
					t.Fatalf("expected HTTP 400 with X-Tollarch-Request-Id, got status=%d reqID=%q body=%s", w.Code, reqID, raw)
				}
				if strings.Contains(raw, secretMarker) {
					t.Fatalf("raw upstream context error leaked to client: %s", raw)
				}
				if primaryHits.Load() != 1 || backupHits.Load() != 0 {
					t.Fatalf("context_too_long must not fail over: primary=%d backup=%d", primaryHits.Load(), backupHits.Load())
				}
				if dh := e.g.RouterHealth()["a"]; dh.State != HealthHealthy {
					t.Fatalf("context_too_long must not cool down route: %+v", dh)
				}

				switch client {
				case messagesAPI:
					var env struct {
						Type  string `json:"type"`
						Error struct {
							Type    string `json:"type"`
							Message string `json:"message"`
						} `json:"error"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
						t.Fatalf("invalid Anthropic JSON: %v (%s)", err, raw)
					}
					wantMsg := "prompt is too long: request exceeds the model context window (request_id: " + reqID + ")"
					if env.Type != "error" || env.Error.Type != "invalid_request_error" || env.Error.Message != wantMsg {
						t.Fatalf("unexpected Anthropic context_too_long payload: %s", raw)
					}
				case responsesAPI:
					var env struct {
						Error struct {
							Message string `json:"message"`
							Type    string `json:"type"`
							Param   string `json:"param"`
							Code    string `json:"code"`
						} `json:"error"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
						t.Fatalf("invalid OpenAI Responses JSON: %v (%s)", err, raw)
					}
					wantMsg := "Your input exceeds the context window of this model. Please adjust your input and try again. (request_id: " + reqID + ")"
					if env.Error.Type != "invalid_request_error" || env.Error.Code != "context_length_exceeded" || env.Error.Param != "input" || env.Error.Message != wantMsg {
						t.Fatalf("unexpected OpenAI Responses context_too_long payload: %s", raw)
					}
				case chatAPI:
					var env struct {
						Error struct {
							Message string `json:"message"`
							Type    string `json:"type"`
							Param   string `json:"param"`
							Code    string `json:"code"`
						} `json:"error"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
						t.Fatalf("invalid OpenAI JSON: %v (%s)", err, raw)
					}
					wantMsg := "This model's maximum context length was exceeded. Reduce the prompt or message history and try again. (request_id: " + reqID + ")"
					if env.Error.Type != "invalid_request_error" || env.Error.Code != "context_length_exceeded" || env.Error.Param != "messages" || env.Error.Message != wantMsg {
						t.Fatalf("unexpected OpenAI context_too_long payload: %s", raw)
					}
				case geminiAPI:
					var env struct {
						Error struct {
							Code    int    `json:"code"`
							Message string `json:"message"`
							Status  string `json:"status"`
						} `json:"error"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
						t.Fatalf("invalid Gemini JSON: %v (%s)", err, raw)
					}
					if env.Error.Code != 400 || env.Error.Status != "INVALID_ARGUMENT" || !strings.Contains(env.Error.Message, reqID) {
						t.Fatalf("unexpected Gemini context_too_long payload: %s", raw)
					}
				}

				row := readSingleAuditedRow(t, e, reqID)
				if row.Cause != "context_too_long" || row.Charge != "not_billed" || strings.Contains(row.Error, secretMarker) {
					t.Fatalf("expected audit cause=context_too_long and charge=not_billed: %+v", row)
				}
			})
		}
	}
}
