package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTokenCountingRespectsSubscriptionScope(t *testing.T) {
	for _, protocol := range []string{"anthropic", "gemini"} {
		t.Run(protocol, func(t *testing.T) {
			e := newConsentEnv(t)
			add := func(id, mode, model string, priority, status int) *atomic.Int32 {
				t.Helper()
				var hits atomic.Int32
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.Header().Set("Request-Id", "private-count")
					w.WriteHeader(status)
					switch {
					case status != http.StatusOK:
						_, _ = w.Write([]byte(`{"error":{"message":"rejected"}}`))
					case protocol == "gemini":
						_, _ = w.Write([]byte(`{"totalTokens":17,"modelVersion":"private-count"}`))
					default:
						_, _ = w.Write([]byte(`{"input_tokens":17}`))
					}
				}))
				t.Cleanup(up.Close)
				e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
					"id": id, "name": id, "base_url": up.URL, "api_key": id, "proxy": "direct", "auto_sync": false,
					"billing_mode": mode, "default_groups": []string{},
					"deployments": []map[string]any{{"id": id + "-route", "name": id, "protocol": protocol,
						"public_model": model, "upstream_model": "studio", "priority": priority, "enabled": false}},
				}, http.StatusCreated)
				e.mustEnable(id, nil)
				return &hits
			}
			t.Run("provider-bound history", func(t *testing.T) {
				paid := add("history-paid", "paygo", "history", 30, 200)
				a := add("history-a", "subscription_quota", "history", 10, 200)
				b := add("history-b", "subscription_quota", "history", 20, 200)
				e.approve("history-a")
				e.approve("history-b")
				p, err := e.g.Access.PrincipalFor("bob")
				if err != nil {
					t.Fatal(err)
				}
				candidates, err := e.g.candidatesForVisibility(p, "history", ProviderPrefs{}, "", false)
				if err != nil {
					t.Fatal(err)
				}
				var pin string
				for _, c := range candidates {
					if c.connectionID == "history-a" {
						pin = e.g.issueSessionPin(p, "history", c.historyTarget())
					}
				}
				if pin == "" {
					t.Fatal("missing binding")
				}
				path := "/v1/messages/count_tokens"
				payload := `{"model":"history","messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"ok","signature":"fixture"}]},{"role":"user","content":"hi"}]}`
				if protocol == "gemini" {
					path = "/v1beta/models/history:countTokens"
					payload = `{"contents":[{"role":"model","parts":[{"text":"ok","thoughtSignature":"Zml4dHVyZQ=="}]},{"role":"user","parts":[{"text":"hi"}]}]}`
				}
				count := func(binding string) int {
					req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(payload))
					req.Header.Set("Authorization", "Bearer "+consentBob)
					req.Header.Set("Content-Type", "application/json")
					if binding != "" {
						req.Header.Set(sessionPinHeader, binding)
					}
					w := httptest.NewRecorder()
					e.requestHandler().ServeHTTP(w, req)
					return w.Code
				}
				if code := count(""); code != 400 || a.Load() != 0 || b.Load() != 0 {
					t.Errorf("unbound history reached counting: status %d, a %d b %d", code, a.Load(), b.Load())
				}
				if code := count(pin); code != 200 || a.Load() != 1 || b.Load() != 0 {
					t.Errorf("valid binding: status %d, a %d b %d", code, a.Load(), b.Load())
				}
				stop := controlFor(t, e, "model", "history")
				controlRequest(e, http.MethodPut, stop.change(), 200)
				if code := count(""); code != 400 || paid.Load() != 0 {
					t.Errorf("unbound history reached an independent paid path with subscriptions paused: status %d, paid %d", code, paid.Load())
				}
				e.revoke("history-a")
				if code := count(pin); code != 400 || a.Load() != 1 || b.Load() != 0 {
					t.Errorf("stale binding: status %d, a %d b %d", code, a.Load(), b.Load())
				}
				e.revoke("history-b")
				for _, id := range []string{"history-a", "history-b"} {
					d := e.conn(id)["deployments"].([]any)[0].(map[string]any)
					e.admin(http.MethodPost, "/admin/api/channels/archive", map[string]any{"routes": []map[string]any{{"id": d["id"], "revision": d["revision"]}}}, 200)
				}
				if code := count(""); code != 400 || paid.Load() != 0 {
					t.Errorf("unbound history reached paid counting after archival: status %d, paid %d", code, paid.Load())
				}
				if protocol == "gemini" {
					path = "/v1beta/models/history:generateContent"
				} else {
					path = "/v1/messages"
					payload = strings.Replace(payload, "{", `{"max_tokens":8,`, 1)
				}
				if code := count(""); code != 400 || paid.Load() != 0 {
					t.Errorf("unbound history reached paid generation after archival: status %d, paid %d", code, paid.Load())
				}
			})
			count := func(name string) (int, string) {
				t.Helper()
				path := "/v1/messages/count_tokens"
				body := map[string]any{"model": name, "messages": []map[string]string{{"role": "user", "content": "hi"}}}
				if protocol == "gemini" {
					path = "/v1beta/models/" + name + ":countTokens"
					body = map[string]any{"contents": []any{map[string]any{"parts": []map[string]string{{"text": "hi"}}}}}
				}
				data, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(data))
				req.Header.Set("Authorization", "Bearer "+consentBob)
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, req)
				if name == "team/subscription_quota" && (w.Header().Get("X-Tollarch-Request-Id") == "" || w.Header().Get("X-Request-Id") != "" || strings.Contains(w.Body.String(), "private-count")) {
					t.Error("missing gateway ID or exposed upstream count metadata")
				}
				return w.Code, w.Body.String()
			}
			for _, mode := range []string{"paygo", "subscription_quota"} {
				id := "route-" + strings.ReplaceAll(mode, "_", "-")
				target := "model-" + mode
				hits := add(id, mode, target, 10, http.StatusOK)
				slot := modelSlot{Name: "team/" + mode, PrimaryModel: target}
				if _, _, err := e.g.saveModelSlot(context.Background(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
					t.Fatal(err)
				}
				if mode == "subscription_quota" {
					e.approve(id)
				}
				if code, raw := count(slot.Name); code != 200 || !strings.Contains(raw, "17") || hits.Load() != 1 {
					t.Errorf("count via %s = %d, %d calls: %s", slot.Name, code, hits.Load(), raw)
				}
				if mode == "subscription_quota" {
					before := hits.Load()
					e.revoke(id)
					if code, _ := count(slot.Name); code == 200 || hits.Load() != before {
						t.Errorf("withdrawn count = %d, %d new calls", code, hits.Load()-before)
					}
				}
			}
			for _, status := range []int{http.StatusTooManyRequests, http.StatusNotFound} {
				id := strings.ToLower(http.StatusText(status))
				id = strings.ReplaceAll(id, " ", "-")
				first := add(id, "subscription_quota", id, 20, status)
				second := add(id+"-other", "subscription_quota", id, 10, http.StatusOK)
				for _, account := range []string{id, id + "-other"} {
					e.approve(account)
				}
				code, _ := count(id)
				if first.Load() != 1 || second.Load() != 0 {
					t.Errorf("after %d, count = %d, first=%d other=%d", status, code, first.Load(), second.Load())
				}
			}
		})
	}
}

func TestPostgresSubscriptionRecheckBeforeCounting(t *testing.T) {
	for _, tc := range []struct{ protocol, path, body string }{
		{"anthropic", "/v1/messages/count_tokens", `{"model":"studio","messages":[{"role":"user","content":"hi"}]}`},
		{"gemini", "/v1beta/models/studio:countTokens", `{"contents":[{"parts":[{"text":"hi"}]}]}`},
	} {
		t.Run(tc.protocol, func(t *testing.T) {
			e := newConsentEnvOn(t, postgresTestDSN(t))
			var hits atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"totalTokens":17,"input_tokens":17}`))
			}))
			t.Cleanup(up.Close)
			e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
				"id": "plan", "name": "Plan", "base_url": up.URL, "api_key": "test", "proxy": "direct",
				"auto_sync": false, "billing_mode": "subscription_quota", "default_groups": []string{},
				"deployments": []map[string]any{{"id": "plan-route", "name": "Count", "protocol": tc.protocol,
					"public_model": "studio", "upstream_model": "studio", "enabled": false}},
			}, http.StatusCreated)
			e.mustEnable("plan", nil)
			e.approve("plan")
			// The shared policy read runs on a worker. Pause it after routing
			// and exercise the admin API on the test goroutine.
			reading, resume := make(chan struct{}), make(chan struct{})
			var reads atomic.Int32
			ctx := context.WithValue(t.Context(), guardrailReadObserverKey{}, func(int64) {
				if reads.Add(1) == 1 {
					close(reading)
					<-resume
				}
			})
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, tc.path, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+consentBob)
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() {
				defer close(done)
				e.requestHandler().ServeHTTP(w, req)
			}()
			func() {
				defer close(resume)
				select {
				case <-reading:
					e.revoke("plan")
				case <-done:
					t.Fatalf("count returned HTTP %d before reading the policy", w.Code)
				}
			}()
			<-done
			if w.Code != http.StatusForbidden || hits.Load() != 0 {
				t.Errorf("withdrawn during count: %d reads, status %d, %d new calls", reads.Load(), w.Code, hits.Load())
			}
		})
	}
}
