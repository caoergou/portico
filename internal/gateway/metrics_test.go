package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestW2C_OTelGenAIMetricsChatMessagesAndAlerts(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":      "chatcmpl-w2c",
				"object":  "chat.completion",
				"model":   "gpt-4o",
				"choices": []any{map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
				"usage": map[string]any{
					"prompt_tokens":         120,
					"completion_tokens":     45,
					"prompt_tokens_details": map[string]any{"cached_tokens": 20},
				},
			})
		case "/v1/messages":
			var reqBody map[string]any
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			if reqBody["model"] == "claude-rate-limit" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"UPSTREAM_SECRET_MARKER_SHOULD_NOT_APPEAR"}}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":          "msg-w2c",
				"type":        "message",
				"role":        "assistant",
				"model":       "claude-sonnet-4-5",
				"content":     []any{map[string]any{"type": "text", "text": "hello"}},
				"stop_reason": "end_turn",
				"usage": map[string]any{
					"input_tokens":                80,
					"output_tokens":               30,
					"cache_read_input_tokens":     15,
					"cache_creation_input_tokens": 10,
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	write(t, dir, "openai.yaml", `id: model-openai
kind: model
name: OpenAI
catalog: { provider: openai }
models: [gpt-4o]
upstream: { protocol: openai-chat, url: "`+upstream.URL+`/v1" }
meter:
  - dim: tokens
    price: { currency: USD, input_per_mtok: 2.5, output_per_mtok: 10 }
`)
	write(t, dir, "anthropic.yaml", `id: model-anthropic
kind: model
name: Anthropic
catalog: { provider: anthropic }
models: [claude-sonnet-4-5, claude-rate-limit]
upstream: { protocol: anthropic, url: "`+upstream.URL+`" }
meter:
  - dim: tokens
    price: { currency: USD, input_per_mtok: 3, output_per_mtok: 15 }
`)
	plugins, err := manifest.LoadDirs([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		PublicURL: "http://tollarch.test",
		Users:     map[string]config.User{"bob": {Groups: []string{"eng"}}},
		Keys:      []config.Key{{Key: "kb", User: "bob"}},
		Groups:    map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	}
	ledger := meter.New()
	g := New(cfg, plugins, ledger, catalog.NewEmbedded())
	_ = g.Access.UseStore("")
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)

	post := func(path string, body any) int {
		b, _ := json.Marshal(body)
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(string(b)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer kb")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		g.Bus.Wait()
		return resp.StatusCode
	}

	if code := post("/v1/chat/completions", map[string]any{
		"model":    "openai/gpt-4o",
		"messages": []any{map[string]any{"role": "user", "content": "hello"}},
	}); code != http.StatusOK {
		t.Fatalf("chat status = %d", code)
	}
	if code := post("/v1/messages", map[string]any{
		"model":      "anthropic/claude-sonnet-4-5",
		"max_tokens": 64,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	}); code != http.StatusOK {
		t.Fatalf("messages status = %d", code)
	}
	if code := post("/v1/messages", map[string]any{
		"model":      "anthropic/claude-rate-limit",
		"max_tokens": 64,
		"messages":   []any{map[string]any{"role": "user", "content": "rate limit"}},
	}); code != http.StatusTooManyRequests {
		t.Fatalf("messages 429 status = %d", code)
	}

	// Simulate cache_write_tokens observation + alert/cooldown counters.
	g.metrics.observe(&Call{
		RequestID:      "req-cache-write-metrics",
		Capability:     "model:managed/claude-sonnet",
		RequestedModel: "claude-sonnet",
		Plugin:         "channel-anth",
		Started:        time.Now().Add(-50 * time.Millisecond),
		Status:         "ok",
		Attempts: []meter.Attempt{{
			ID:         "att-1",
			Plugin:     "channel-anth",
			SupplierID: "anthropic",
			Protocol:   "anthropic",
			HTTPStatus: http.StatusOK,
			Status:     "ok",
		}},
		Dims: []meter.Dim{{Dim: "cache_write_tokens", Quantity: 42, Currency: "USD", PriceStatus: "known"}},
	})
	g.RecordSoftBudgetAlert("user", "warning_80", "USD")
	g.RecordChannelCooldown("ch-anth", "dep-sonnet", "deployment", "429")

	resp, err := http.Get(srv.URL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(bodyBytes)

	if strings.Contains(body, "UPSTREAM_SECRET_MARKER_SHOULD_NOT_APPEAR") {
		t.Fatalf("metrics leaked upstream error marker: %s", body)
	}
	for _, want := range []string{
		// Legacy tollarch_* metrics remain intact.
		`tollarch_requests_total{kind="model",capability="model:openai/gpt-4o",plugin="model-openai",status="ok"} 1`,
		`tollarch_requests_total{kind="model",capability="model:anthropic/claude-sonnet-4-5",plugin="model-anthropic",status="ok"} 1`,
		`tollarch_gen_ai_tokens_total{gen_ai_provider_name="openai",gen_ai_request_model="gpt-4o",gen_ai_token_type="input"} 100`,
		`tollarch_gen_ai_tokens_total{gen_ai_provider_name="anthropic",gen_ai_request_model="claude-sonnet-4-5",gen_ai_token_type="cache_read"} 15`,
		// OTel GenAI v0.1.0 token usage counter.
		`# TYPE gen_ai_client_token_usage counter`,
		`gen_ai_client_token_usage{gen_ai_system="openai",gen_ai_operation_name="chat",gen_ai_request_model="gpt-4o",gen_ai_token_type="input"} 100`,
		`gen_ai_client_token_usage{gen_ai_system="openai",gen_ai_operation_name="chat",gen_ai_request_model="gpt-4o",gen_ai_token_type="output"} 45`,
		`gen_ai_client_token_usage{gen_ai_system="openai",gen_ai_operation_name="chat",gen_ai_request_model="gpt-4o",gen_ai_token_type="cache_read"} 20`,
		`gen_ai_client_token_usage{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-sonnet-4-5",gen_ai_token_type="input"} 80`,
		`gen_ai_client_token_usage{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-sonnet-4-5",gen_ai_token_type="cache_write"} 10`,
		`gen_ai_client_token_usage{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-sonnet-4-5",gen_ai_token_type="output"} 30`,
		`gen_ai_client_token_usage{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-sonnet-4-5",gen_ai_token_type="cache_read"} 15`,
		`gen_ai_client_token_usage{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-sonnet",gen_ai_token_type="cache_write"} 42`,
		// OTel GenAI v0.1.0 operation duration histogram.
		`# TYPE gen_ai_client_operation_duration_seconds histogram`,
		`gen_ai_client_operation_duration_seconds_bucket{gen_ai_system="openai",gen_ai_operation_name="chat",gen_ai_request_model="gpt-4o",le="+Inf"} 1`,
		`gen_ai_client_operation_duration_seconds_count{gen_ai_system="openai",gen_ai_operation_name="chat",gen_ai_request_model="gpt-4o"} 1`,
		`gen_ai_client_operation_duration_seconds_count{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-sonnet-4-5"} 1`,
		`gen_ai_client_operation_duration_seconds_count{gen_ai_system="anthropic",gen_ai_operation_name="chat",gen_ai_request_model="claude-rate-limit",error_type="429"} 1`,
		// Soft budget & cooldown counters.
		`tollarch_soft_budget_alerts_total{scope="user",state="warning_80",currency="USD"} 1`,
		`tollarch_channel_cooldowns_total{channel="ch-anth",deployment="dep-sonnet",level="deployment",reason="429"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing metric line %s in:\n%s", want, body)
		}
	}
}
