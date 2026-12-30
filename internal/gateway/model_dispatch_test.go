package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
)

func TestManagedProviderAttributionUsesAccountProvider(t *testing.T) {
	e := setup(t)
	for _, id := range []string{"west-deployment", "east-deployment"} {
		addPoolDeployment(t, e, id, chatAPI, 10, poolReply(chatAPI))
	}
	setPoolProviders(t, e, map[string]string{"west-deployment": "west-relay", "east-deployment": "east-relay"})
	call := func(id, providerID string) http.Header {
		t.Helper()
		body := `{"model":"pool","messages":[{"role":"user","content":"hi"}],"provider":{"only":["` + providerID + `"]}}`
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer kb")
		req.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "pool", id))
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("member response: %d %v", w.Code, w.Header())
		}
		h := w.Result().Header.Clone()
		h.Del("X-Tollarch-Request-Id")
		return h
	}
	before := call("west-deployment", "west-relay")
	if before.Get("X-Tollarch-Provider") != "west-relay" || before.Get("X-Tollarch-Fallback-From") != "" {
		t.Fatalf("unexpected member headers: %v", before)
	}
	setPoolProviders(t, e, map[string]string{"west-deployment": "shared-relay", "east-deployment": "shared-relay"})
	before.Set("X-Tollarch-Provider", "shared-relay")
	after := call("west-deployment", "shared-relay")
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	// 会话固定令牌前缀包含秒级过期时间戳，跨秒时会自然变化；先分别验签解析确认均指向目标部署，再比对其余响应头。
	for name, h := range map[string]http.Header{"before": before, "after": after} {
		pins := h.Values(sessionPinHeader)
		if len(pins) != 1 || pins[0] == "" {
			t.Fatalf("%s response expected single %s header: %v", name, sessionPinHeader, h)
		}
		resolved, err := e.g.resolvePin(p, "pool", pins[0], []string{"west-deployment", "east-deployment"})
		if err != nil || resolved != "west-deployment" {
			t.Fatalf("%s %s did not resolve to west-deployment: got=%q err=%v", name, sessionPinHeader, resolved, err)
		}
		h.Del(sessionPinHeader)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("member headers did not follow the account provider: want=%v after=%v", before, after)
	}
	if got := call("east-deployment", "shared-relay").Get("X-Tollarch-Provider"); got != "shared-relay" {
		t.Fatalf("east member header = %q", got)
	}
	cands, err := e.g.candidates(p, "pool", ProviderPrefs{Only: []string{"shared-relay"}}, "")
	if err != nil || len(cands) != 2 || cands[0].connectionID == cands[1].connectionID {
		t.Fatalf("shared supplier filter must retain both accounts: %v (%v)", cands, err)
	}
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 2)
	seen := map[string]bool{}
	for _, row := range rows {
		if len(row.Attempts) != 1 || row.Attempts[0].SupplierID != "shared-relay" {
			t.Fatalf("expected one attempt attributed to shared-relay: %+v", row.Attempts)
		}
		seen[row.Attempts[0].ConnectionID] = true
	}
	if len(seen) != 2 {
		t.Fatalf("expected attempts from two accounts: %v", seen)
	}
	code, trace, raw := e.do(http.MethodGet, "/admin/api/audit?request_id="+rows[0].RequestID, "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("admin trace returned %d: %s", code, raw)
	}
	attempt := trace["rows"].([]any)[0].(map[string]any)["attempts"].([]any)[0].(map[string]any)
	if attempt["supplier_id"] != "shared-relay" || attempt["supplier_name"] != "channel-east-deployment" {
		t.Errorf("admin trace did not retain the custom endpoint title: %v", attempt)
	}
	const metricsToken = "synthetic-metrics-token"
	t.Setenv("TOLLARCH_METRICS_TOKEN", metricsToken)
	code, _, raw = e.do(http.MethodGet, "/metrics", metricsToken, nil)
	for _, want := range []string{
		`tollarch_gen_ai_tokens_total{gen_ai_provider_name="shared-relay",gen_ai_request_model="pool",gen_ai_token_type="input"} 22`,
		`gen_ai_client_token_usage{gen_ai_system="openai",gen_ai_operation_name="chat",gen_ai_request_model="pool",gen_ai_token_type="input"} 33`,
	} {
		if code != http.StatusOK || !strings.Contains(raw, want) {
			t.Errorf("missing metric %q: status=%d", want, code)
		}
	}
}

func TestCandidateSnapshotCarriesAccountProvider(t *testing.T) {
	t.Parallel()
	e := setup(t)
	addPoolDeployment(t, e, "west-deployment", chatAPI, 10, poolReply(chatAPI))
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	first, err := e.g.candidates(p, "pool", ProviderPrefs{}, "")
	if err != nil || len(first) != 1 || first[0].providerID != "west-deployment" {
		t.Fatalf("unexpected initial provider snapshot: %+v (%v)", first, err)
	}
	conn := e.g.listConnections()[0]
	conn.ProviderID = strPtrOrNil("new-relay")
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatal(err)
	}
	next, err := e.g.candidates(p, "pool", ProviderPrefs{}, "")
	if err != nil || len(next) != 1 || next[0].providerID != "new-relay" || first[0].providerID != "west-deployment" {
		t.Fatalf("provider snapshots changed unexpectedly: before=%+v after=%+v (%v)", first, next, err)
	}
}

func TestManagedResponseSupplierHeaders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, fallback string
		stream              bool
		upstream, want      int
	}{
		{"single", "kb", "", false, 200, 200},
		{"failover", "kb", "first-relay,second-relay", false, 200, 200},
		{"stream", "kb", "first-relay,second-relay", true, 200, 200},
		{"upstream_refusal", "kb", "", false, 401, 502},
		{"unknown_outcome", "kb", "", false, 504, 504},
		{"unauthorized", "kc", "", false, 200, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := setup(t)
			ids := map[string]string{"private-final": "final-relay"}
			if tc.fallback != "" {
				for i, supplier := range []string{"first-relay", "second-relay", "first-relay"} {
					id := fmt.Sprintf("private-%d", i)
					ids[id] = supplier
					addPoolDeployment(t, e, id, chatAPI, 10-int32(i), func(w http.ResponseWriter, _ *http.Request) {
						w.WriteHeader(http.StatusTooManyRequests)
					})
				}
			}
			addPoolDeployment(t, e, "private-final", chatAPI, 1, func(w http.ResponseWriter, r *http.Request) {
				if tc.upstream != http.StatusOK {
					w.WriteHeader(tc.upstream)
					return
				}
				if tc.stream {
					writeProtocolReply(w, string(chatAPI), "stream")
					return
				}
				poolReply(chatAPI)(w, r)
			})
			setPoolProviders(t, e, ids)
			body := fmt.Sprintf(`{"model":"pool","messages":[{"role":"user","content":"hi"}],"stream":%t}`, tc.stream)
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+tc.key)
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			wantProvider := "final-relay"
			if tc.want == http.StatusForbidden {
				wantProvider = ""
			}
			h := w.Result().Header
			if w.Code != tc.want || h.Get("X-Tollarch-Request-Id") == "" ||
				h.Get("X-Tollarch-Provider") != wantProvider || h.Get("X-Tollarch-Fallback-From") != tc.fallback {
				t.Fatalf("response attribution mismatch: status=%d headers=%v body=%s", w.Code, h, w.Body)
			}
			if strings.Contains(w.Body.String(), "private-") || (tc.stream && !strings.HasPrefix(h.Get("Content-Type"), "text/event-stream")) {
				t.Fatalf("unexpected member response: headers=%v body=%s", h, w.Body)
			}
		})
	}
}

func TestOpenRouterProviderRoutingPolicy(t *testing.T) {
	t.Parallel()
	t.Run("only_and_allow_fallbacks_false", func(t *testing.T) {
		e := setup(t)

		var sawProviderField atomic.Bool
		_, aHits := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
		var bStatus atomic.Int32
		bStatus.Store(http.StatusOK)
		_, bHits := addPoolDeployment(t, e, "b", chatAPI, 5, func(w http.ResponseWriter, r *http.Request) {
			var payload map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &payload)
			if _, exists := payload["provider"]; exists {
				sawProviderField.Store(true)
			}
			if st := int(bStatus.Load()); st != http.StatusOK {
				w.WriteHeader(st)
				return
			}
			poolReply(chatAPI)(w, r)
		})
		e.g.Cfg.Profile = "selfhost"

		// 1. provider.only=["provider-b"] + allow_fallbacks=false routes exclusively to lower-priority b.
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
			"model":"pool",
			"provider":{"only":["provider-b"],"allow_fallbacks":false},
			"messages":[{"role":"user","content":"route to b"}]
		}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()

		if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != "provider-b" {
			t.Fatalf("expected 200 from b, got status=%d provider=%q body=%s", w.Code, w.Header().Get("X-Tollarch-Provider"), w.Body.String())
		}
		if sawProviderField.Load() {
			t.Fatal("Tollarch forwarded private 'provider' routing object upstream")
		}
		if aHits.Load() != 0 || bHits.Load() != 1 {
			t.Fatalf("unexpected hit counts: a=%d b=%d, want 0/1", aHits.Load(), bHits.Load())
		}
		t.Logf("request_id=%s", w.Header().Get("X-Tollarch-Request-Id"))

		// 2. When b fails (429) with only=["provider-b"] and allow_fallbacks=false, never fail over to a.
		bStatus.Store(http.StatusTooManyRequests)
		req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
			"model":"pool",
			"provider":{"only":["provider-b"],"allow_fallbacks":false},
			"messages":[{"role":"user","content":"still only b"}]
		}`))
		req2.Header.Set("Authorization", "Bearer kb")
		w2 := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w2, req2)
		e.g.Bus.Wait()

		if w2.Code != http.StatusTooManyRequests || aHits.Load() != 0 || bHits.Load() != 2 {
			t.Fatalf("expected 429 without fallback to a, got status=%d a=%d b=%d", w2.Code, aHits.Load(), bHits.Load())
		}
		t.Logf("request_id=%s", w2.Header().Get("X-Tollarch-Request-Id"))
	})

	t.Run("allow_fallbacks_false_without_only_truncates_to_first", func(t *testing.T) {
		e := setup(t)

		_, aHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
		})
		_, bHits := addPoolDeployment(t, e, "b", chatAPI, 5, poolReply(chatAPI))
		e.g.Cfg.Profile = "selfhost"

		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
			"model":"pool",
			"provider":{"allow_fallbacks":false},
			"messages":[{"role":"user","content":"no fallback"}]
		}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()

		if w.Code != http.StatusTooManyRequests || aHits.Load() != 1 || bHits.Load() != 0 {
			t.Fatalf("allow_fallbacks=false failed over to b: status=%d a=%d b=%d", w.Code, aHits.Load(), bHits.Load())
		}
	})

	t.Run("ignore_and_equal_priority_order", func(t *testing.T) {
		e := setup(t)

		_, aHits := addNamedPoolDeployment(t, e, "dep-a", "Account A", chatAPI, 10, poolReply(chatAPI))
		_, bHits := addNamedPoolDeployment(t, e, "dep-b", "Account B", chatAPI, 10, poolReply(chatAPI))
		setPoolProviders(t, e, map[string]string{"dep-a": "provider-a", "dep-b": "provider-b"})
		e.g.Cfg.Profile = "selfhost"

		// order ranks b ahead of equal-priority a.
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
			"model":"pool",
			"provider":{"order":["provider-b","provider-a"]},
			"messages":[{"role":"user","content":"prefer b"}]
		}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != "provider-b" || aHits.Load() != 0 || bHits.Load() != 1 {
			t.Fatalf("order preference ignored at equal priority: status=%d prov=%q a=%d b=%d", w.Code, w.Header().Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
		}

		// ignore excludes b even if b has equal/higher priority.
		req2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{
			"model":"pool",
			"provider":{"ignore":["provider-b"]},
			"messages":[{"role":"user","content":"ignore b"}]
		}`))
		req2.Header.Set("Authorization", "Bearer kb")
		w2 := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w2, req2)
		e.g.Bus.Wait()
		if w2.Code != http.StatusOK || w2.Header().Get("X-Tollarch-Provider") != "provider-a" || aHits.Load() != 1 || bHits.Load() != 1 {
			t.Fatalf("ignore filter failed: status=%d prov=%q a=%d b=%d", w2.Code, w2.Header().Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
		}
		if got := wrrProvider(t, e, `"hi"`, `,"provider":{"order":["dep-b"]}`); got != "provider-a" {
			t.Fatalf("deployment ID influenced provider.order: %q", got)
		}
		if got := wrrProvider(t, e, `"hi"`, `,"provider":{"order":["provider-a"],"ignore":["dep-a"]}`); got != "provider-a" {
			t.Fatalf("deployment ID influenced provider.ignore: %q", got)
		}
	})

	t.Run("internal_ids_do_not_match_and_invalid_provider_400", func(t *testing.T) {
		e := setup(t)

		var connAHits, connBHits atomic.Int32
		srvA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connAHits.Add(1)
			poolReply(chatAPI)(w, r)
		}))
		defer srvA.Close()
		srvB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			connBHits.Add(1)
			poolReply(chatAPI)(w, r)
		}))
		defer srvB.Close()

		for _, conn := range []Connection{
			{
				ID: "conn-alpha", Name: "Alpha", BaseURL: srvA.URL + "/v1",
				Deployments: []Deployment{{ID: "dep-alpha", Name: "Alpha Dep", Protocol: "openai-chat", PublicModel: "shared", UpstreamModel: "m1", Priority: 20, Enabled: false}},
			},
			{
				ID: "conn-beta", Name: "Beta", BaseURL: srvB.URL + "/v1",
				Deployments: []Deployment{{ID: "dep-beta", Name: "Beta Dep", Protocol: "openai-chat", PublicModel: "shared", UpstreamModel: "m2", Priority: 5, Enabled: false}},
			},
		} {
			if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
				t.Fatalf("create connection %s: %d %s", conn.ID, code, raw)
			}
			conn.Revision = 1
			conn.Deployments[0].Revision = 1
			conn.Deployments[0].Enabled = true
			if code, _, raw := e.do("PUT", "/admin/api/connections/"+conn.ID, "ka", conn); code != http.StatusOK {
				t.Fatalf("enable deployment %s: %d %s", conn.ID, code, raw)
			}
		}
		e.g.Cfg.Profile = "selfhost"

		for _, id := range []string{"conn-beta", "dep-beta"} {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(
				fmt.Sprintf(`{"model":"shared","provider":{"only":[%q]},"messages":[{"role":"user","content":"hi"}]}`, id)))
			req.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			if w.Code != http.StatusServiceUnavailable || connAHits.Load() != 0 || connBHits.Load() != 0 ||
				w.Header().Get("X-Tollarch-Provider") != "" || strings.Contains(w.Body.String(), id) {
				t.Fatalf("internal ID matched provider.only: status=%d a=%d b=%d body=%s", w.Code, connAHits.Load(), connBHits.Load(), w.Body.String())
			}
		}

		// Invalid/conflicting provider object returns 400 invalid_request_error with X-Tollarch-Request-Id and 0 upstream hits.
		for _, tc := range []struct {
			name, path, body, headerPin, wantCode string
		}{
			{"only_and_ignore_conflict", "/v1/chat/completions", `{"model":"shared","provider":{"only":["conn-beta"],"ignore":["conn-alpha"]},"messages":[{"role":"user","content":"hi"}]}`, "", "conflicting_provider_filters"},
			{"unknown_field_messages", "/v1/messages", `{"model":"shared","max_tokens":16,"provider":{"sort":"price"},"messages":[{"role":"user","content":"hi"}]}`, "", "unknown_provider_field"},
			{"invalid_type_string", "/v1/chat/completions", `{"model":"shared","provider":"conn-beta","messages":[{"role":"user","content":"hi"}]}`, "", "invalid_provider_field_type"},
			{"empty_only_list", "/v1/chat/completions", `{"model":"shared","provider":{"only":[]},"messages":[{"role":"user","content":"hi"}]}`, "", "empty_provider_field"},
			{"channel_pin_conflict", "/v1/chat/completions", `{"model":"shared","provider":{"only":["beta"]},"messages":[{"role":"user","content":"hi"}]}`, "pin:dep-alpha", "invalid_session_pin"},
			{"member_raw_deployment_pin", "/v1/chat/completions", `{"model":"shared","messages":[{"role":"user","content":"hi"}]}`, "dep-alpha", "invalid_session_pin"},
			{"invalid_channel_pin", "/v1/chat/completions", `{"model":"shared","messages":[{"role":"user","content":"hi"}]}`, "../bad", "invalid_session_pin"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				beforeA, beforeB := connAHits.Load(), connBHits.Load()
				badReq := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
				badReq.Header.Set("Authorization", "Bearer kb")
				if deployment, ok := strings.CutPrefix(tc.headerPin, "pin:"); ok {
					badReq.Header.Set("X-Tollarch-Channel", memberPin(t, e, "kb", "shared", deployment))
				} else if tc.headerPin != "" {
					badReq.Header.Set("X-Tollarch-Channel", tc.headerPin)
				}
				badW := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(badW, badReq)
				e.g.Bus.Wait()

				if badW.Code != http.StatusBadRequest || connAHits.Load() != beforeA || connBHits.Load() != beforeB {
					t.Fatalf("expected 400 with 0 upstream hits, got status=%d a=%d b=%d body=%s", badW.Code, connAHits.Load(), connBHits.Load(), badW.Body.String())
				}
				reqID := badW.Header().Get("X-Tollarch-Request-Id")
				if reqID == "" {
					t.Fatal("missing X-Tollarch-Request-Id on 400 routing policy error")
				}
				var env struct {
					Type      string `json:"type"`
					RequestID string `json:"request_id"`
					Error     struct {
						Type      string `json:"type"`
						Code      string `json:"code"`
						RequestID string `json:"request_id"`
					} `json:"error"`
				}
				if err := json.Unmarshal(badW.Body.Bytes(), &env); err != nil || env.Error.Type != "invalid_request_error" || env.Error.Code != tc.wantCode || env.RequestID != reqID || env.Error.RequestID != reqID {
					t.Fatalf("unexpected 400 error body: %s", badW.Body.String())
				}
				if tc.path == "/v1/messages" && env.Type != "error" {
					t.Fatalf("expected Anthropic type=error envelope, got %s", badW.Body.String())
				}
			})
		}
	})
}
