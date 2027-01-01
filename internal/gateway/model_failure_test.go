package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSelfhostModelFailuresUseGatewayDiagnostics(t *testing.T) {
	const upstreamDiagnostic = "Scheduled maintenance provider diagnostic."
	const upstreamResponseID = "provider-response-id"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		status := http.StatusTooManyRequests
		retryAfter := "12"
		if strings.HasPrefix(r.URL.Path, "/maintenance/") {
			status = http.StatusServiceUnavailable
			retryAfter = "Wed, 21 Oct 2015 07:28:00 GMT"
		}
		if strings.HasPrefix(r.URL.Path, "/bad-retry/") {
			retryAfter = upstreamDiagnostic
		}
		w.Header().Set("X-Request-Id", upstreamResponseID)
		w.Header().Set("Retry-After", retryAfter)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]string{"type": "vendor_error", "message": upstreamDiagnostic},
		})
	}))
	defer upstream.Close()
	unavailable := httptest.NewServer(http.NotFoundHandler())
	unavailable.Close()

	for _, tc := range []struct {
		name, route, protocol, baseURL string
		stream                         bool
		status                         int
		errorType, retryAfter          string
	}{
		{"chat-rate-limit", "/v1/chat/completions", "openai-chat", upstream.URL, false, 429, "upstream_error", "12"},
		{"chat-stream", "/v1/chat/completions", "openai-chat", upstream.URL + "/maintenance", true, 503, "upstream_error", "Wed, 21 Oct 2015 07:28:00 GMT"},
		{"chat-invalid-retry", "/v1/chat/completions", "openai-chat", upstream.URL + "/bad-retry", false, 429, "upstream_error", ""},
		{"chat-connection-error", "/v1/chat/completions", "openai-chat", unavailable.URL, false, 502, "upstream_error", ""},
		{"native-messages", "/v1/messages", "anthropic", upstream.URL, false, 429, "rate_limit_error", "12"},
		{"native-messages-stream", "/v1/messages", "anthropic", upstream.URL, true, 429, "rate_limit_error", "12"},
		{"native-messages-connection-error", "/v1/messages", "anthropic", unavailable.URL, false, 502, "api_error", ""},
		{"translated-messages", "/v1/messages", "openai-chat", upstream.URL, false, 429, "rate_limit_error", "12"},
		{"translated-messages-stream", "/v1/messages", "openai-chat", upstream.URL, true, 429, "rate_limit_error", "12"},
		{"translated-messages-stream-connection-error", "/v1/messages", "openai-chat", unavailable.URL, true, 502, "api_error", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ledger := meter.New()
			t.Cleanup(func() { _ = ledger.Close() })
			cfg := &config.Config{
				Profile: "selfhost",
				Users:   map[string]config.User{"tester": {Groups: []string{"eng"}}},
				Keys:    []config.Key{{Key: "ordinary-test-client-key", User: "tester"}},
				Groups:  map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
			}
			plugin := &manifest.Manifest{ID: "model-upstream", Kind: manifest.KindModel, Models: []string{"test"},
				Upstream: manifest.Upstream{URL: tc.baseURL, Protocol: tc.protocol}}
			g := New(cfg, []*manifest.Manifest{plugin}, ledger, catalog.New())
			raw, err := json.Marshal(map[string]any{"model": "upstream/test", "max_tokens": 20, "stream": tc.stream,
				"messages": []map[string]string{{"role": "user", "content": "Explain the weather."}}})
			if err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", tc.route, strings.NewReader(string(raw)))
			r.Header.Set("Authorization", "Bearer ordinary-test-client-key")
			w := httptest.NewRecorder()
			g.Handler().ServeHTTP(w, r)
			g.Bus.Wait()

			body := w.Body.String()
			if w.Code != tc.status || w.Header().Get("Retry-After") != tc.retryAfter || w.Header().Get("X-Request-Id") != "" ||
				strings.Contains(body, upstreamDiagnostic) || strings.Contains(body, tc.baseURL) {
				t.Fatalf("failure response: %d %v %s", w.Code, w.Header(), body)
			}
			var envelope struct {
				Type  string `json:"type"`
				Error struct {
					Type    string
					Message string
				}
			}
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil ||
				envelope.Error.Type != tc.errorType || envelope.Error.Message != errModelFailure.Error() ||
				(envelope.Type == "error") != (tc.route == "/v1/messages") {
				t.Fatalf("unexpected error envelope: %s", body)
			}
			g.Bus.Wait()
			rows := mustLedgerRecent(t, ledger, "", 2)
			if len(rows) != 1 {
				t.Fatalf("expected 1 recorded ledger row, got %d", len(rows))
			}
			row := rows[0]
			if got := w.Header().Get("X-Tollarch-Request-Id"); got == "" || got != row.RequestID ||
				row.Status != "error" || row.Error != errModelFailure.Error() {
				t.Fatalf("unexpected audit record: %+v", row)
			}
		})
	}
}

func TestUpstream401And403And404RedactionAndCredentialPause(t *testing.T) {
	const secretMarker = "tollarch-test-secret-marker-401"

	for _, profile := range []string{"selfhost", "demo"} {
		for _, tc := range []struct {
			upstreamStatus int
			wantCode       string
			expectPaused   bool
		}{
			{http.StatusUnauthorized, "upstream_credential_rejected", true},
			{http.StatusForbidden, "upstream_forbidden", true},
			{http.StatusNotFound, "upstream_model_unavailable", false},
		} {
			for _, api := range []modelAPI{chatAPI, messagesAPI, responsesAPI} {
				name := profile + "/" + tc.wantCode + "/" + string(api)
				t.Run(name, func(t *testing.T) {
					e := setup(t)
					var hits atomic.Int32
					up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						hits.Add(1)
						w.Header().Set("X-Request-Id", "up-secret-req-"+secretMarker)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(tc.upstreamStatus)
						_, _ = w.Write([]byte(`{"error":{"message":"upstream failure detail ` + secretMarker + `"}}`))
					}))
					defer up.Close()

					base := up.URL
					if api != messagesAPI {
						base += "/v1"
					}
					ch := Channel{
						ID: "primary", Name: "Primary", Protocol: string(api), BaseURL: base,
						PublicModel: "redacted-pool", UpstreamModel: "up-model", Priority: 10, Enabled: true,
					}
					if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
						t.Fatalf("create channel: %d %s", code, raw)
					}
					e.g.Cfg.Profile = profile

					path := protocolPath(string(api))
					body := `{"model":"redacted-pool","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`
					if api == responsesAPI {
						path = "/v1/responses"
						body = `{"model":"redacted-pool","input":"hi"}`
					}

					send := func() *httptest.ResponseRecorder {
						req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
						req.Header.Set("Authorization", "Bearer kb")
						w := httptest.NewRecorder()
						e.requestHandler().ServeHTTP(w, req)
						e.g.Bus.Wait()
						return w
					}

					w := send()
					rawBody := w.Body.String()
					reqID := w.Header().Get("X-Tollarch-Request-Id")
					if w.Code != http.StatusBadGateway || reqID == "" || w.Header().Get("X-Request-Id") != "" {
						t.Fatalf("expected 502 with X-Tollarch-Request-Id and no X-Request-Id, got %d %v %s", w.Code, w.Header(), rawBody)
					}
					if strings.Contains(rawBody, secretMarker) {
						t.Fatalf("raw upstream error leaked to member: %s", rawBody)
					}

					var envelope struct {
						Type      string `json:"type"`
						RequestID string `json:"request_id"`
						Error     struct {
							Type      string `json:"type"`
							Code      string `json:"code"`
							Message   string `json:"message"`
							RequestID string `json:"request_id"`
						} `json:"error"`
					}
					if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
						t.Fatalf("invalid error JSON %s: %v", rawBody, err)
					}
					if envelope.Error.Code != tc.wantCode || envelope.RequestID != reqID || envelope.Error.RequestID != reqID {
						t.Fatalf("unexpected 502 error envelope: %s", rawBody)
					}
					if api == messagesAPI {
						if envelope.Type != "error" || envelope.Error.Type != "api_error" {
							t.Fatalf("unexpected Anthropic error envelope: %s", rawBody)
						}
					} else if envelope.Error.Type != tc.wantCode {
						t.Fatalf("unexpected OpenAI error type: %s", rawBody)
					}

					if profile == "selfhost" && tc.upstreamStatus == http.StatusUnauthorized && api == chatAPI {
						t.Logf("request_id=%s", reqID)
					}

					rows := mustLedgerRecent(t, e.g.Ledger, "bob", 5)
					if len(rows) != 1 || rows[0].RequestID != reqID || rows[0].Status != "error" ||
						strings.Contains(rows[0].Error, secretMarker) ||
						len(rows[0].Attempts) != 1 || rows[0].Attempts[0].HTTPStatus != tc.upstreamStatus {
						t.Fatalf("unexpected ledger trace row: %+v", rows)
					}

					dh := e.g.RouterHealth()["primary"]
					if tc.expectPaused && dh.State != HealthCredentialPaused {
						t.Fatalf("expected credential_paused state, got %+v", dh)
					}
					if !tc.expectPaused && dh.State != HealthCooldown {
						t.Fatalf("expected cooldown state for 404, got %+v", dh)
					}

					// Subsequent call while paused/cooling must skip upstream (hits stays 1) and still return sanitized 502.
					w2 := send()
					if w2.Code != http.StatusBadGateway || hits.Load() != 1 || strings.Contains(w2.Body.String(), secretMarker) || !strings.Contains(w2.Body.String(), tc.wantCode) {
						t.Fatalf("paused/cooling skip returned unexpected result: status=%d hits=%d body=%s", w2.Code, hits.Load(), w2.Body.String())
					}
				})
			}
		}
	}

	// Verify 401 failover to healthy standby + automatic recovery on channel revision update.
	t.Run("credential_pause_failover_and_revision_recovery", func(t *testing.T) {
		e := setup(t)

		var aReject atomic.Bool
		aReject.Store(true)
		aCh, aHits := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
			if aReject.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"bad key ` + secretMarker + `"}`))
				return
			}
			poolReply(chatAPI)(w, r)
		})
		_, bHits := addPoolDeployment(t, e, "b", chatAPI, 10, poolReply(chatAPI))
		e.g.Cfg.Profile = "selfhost"

		call := func() (int, http.Header, string) {
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"pool","messages":[{"role":"user","content":"hi"}]}`))
			req.Header.Set("Authorization", "Bearer kb")
			w := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(w, req)
			e.g.Bus.Wait()
			return w.Code, w.Header(), w.Body.String()
		}

		// 1. Primary returns 401 -> fails over immediately to b, marks a credential_paused.
		code, hdr, body := call()
		if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-b" || hdr.Get("X-Tollarch-Fallback-From") != "provider-a" || strings.Contains(body, secretMarker) {
			t.Fatalf("expected failover to b without secret leak, got %d %v %s", code, hdr, body)
		}
		if e.g.RouterHealth()["a"].State != HealthCredentialPaused || aHits.Load() != 1 || bHits.Load() != 1 {
			t.Fatalf("unexpected state/hits after 401 failover: health=%+v a=%d b=%d", e.g.RouterHealth()["a"], aHits.Load(), bHits.Load())
		}

		// 2. Subsequent traffic skips paused deployment a completely.
		code, hdr, _ = call()
		if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-b" || aHits.Load() != 1 || bHits.Load() != 2 {
			t.Fatalf("paused primary a was not skipped: code=%d prov=%q a=%d b=%d", code, hdr.Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
		}

		// 3. Updating channel a (Revision increments) resets credential_paused immediately.
		aReject.Store(false)
		aCh.Name = "Primary rotated"
		if _, err := e.g.saveChannel(aCh, false); err != nil {
			t.Fatalf("update channel a: %v", err)
		}
		if h := e.g.RouterHealth()["a"]; h.State != HealthHealthy || h.Revision != 2 {
			t.Fatalf("expected revision update to reset credential pause, got %+v", h)
		}

		code, hdr, _ = call()
		if code != http.StatusOK || hdr.Get("X-Tollarch-Provider") != "provider-a" || aHits.Load() != 2 || bHits.Load() != 2 {
			t.Fatalf("recovered primary a did not serve after revision update: code=%d prov=%q a=%d b=%d", code, hdr.Get("X-Tollarch-Provider"), aHits.Load(), bHits.Load())
		}
	})
}
