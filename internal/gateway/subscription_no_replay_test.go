package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// Metered deployments can try a different format after an unclassified 400.
// A subscription must stop with the original receipt even in that case.
func TestSubscriptionStopsAtTheFirstFormat(t *testing.T) {
	for _, status := range []int{400, 401, 403, 422, 429, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			e := newConsentEnv(t)
			var chat, other atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/chat/completions") {
					chat.Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(status)
					_, _ = w.Write([]byte(`{"code":"InvalidParameter","message":"x"}`))
					return
				}
				other.Add(1)
				writeProtocolReply(w, string(messagesAPI), "completion")
			}))
			t.Cleanup(up.Close)
			e.admin(http.MethodPost, "/admin/api/connections", map[string]any{
				"id": "team", "name": "team", "base_url": up.URL + "/v1", "api_key": "team", "proxy": "direct",
				"auto_sync": false, "billing_mode": "subscription_quota", "default_groups": []string{},
				"deployments": []map[string]any{
					{"id": "chat", "name": "Chat", "protocol": "openai-chat", "public_model": "studio", "upstream_model": "m", "enabled": false, "priority": 20},
					{"id": "messages", "name": "Messages", "protocol": "anthropic", "base_path": "/anthropic", "public_model": "studio", "upstream_model": "m", "enabled": false, "priority": 20},
				},
			}, http.StatusCreated)
			body := e.conn("team")
			for _, d := range body["deployments"].([]any) {
				d.(map[string]any)["enabled"] = true
			}
			e.admin(http.MethodPut, "/admin/api/connections/team", body, http.StatusOK)
			e.approve("team")
			e.account("second", "subscription_quota", "studio", 10)
			e.mustEnable("second", nil)
			e.approve("second")
			e.account("paid", "paygo", "studio", 0)
			e.mustEnable("paid", nil)
			code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
				"model": "studio", "messages": []map[string]string{{"role": "user", "content": "hi"}},
			})
			if code == http.StatusOK || chat.Load() != 1 || other.Load() != 0 || e.calls("second")+e.calls("paid") != 0 {
				t.Fatalf("HTTP %d, first=%d other format=%d other subscription=%d paid=%d", code, chat.Load(), other.Load(), e.calls("second"), e.calls("paid"))
			}
		})
	}
}
