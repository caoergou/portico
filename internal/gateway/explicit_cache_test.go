package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestExplicitCacheReadIsPricedByTheRequest(t *testing.T) {
	e := setup(t)
	_, _ = addPoolDeployment(t, e, "cached", messagesAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"m","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn",
			"usage":{"input_tokens":1000,"cache_creation_input_tokens":0,"cache_read_input_tokens":100000,"output_tokens":1000}}`))
	})
	m := priced("cached-deployment", 1, 2)
	read := 0.2
	m.Cache, m.ExplicitCacheReadBps = &read, 1_000
	e.g.Catalog.SetModels("", m)

	const marker = `,"cache_control":{"type":"ephemeral"}`
	for _, tc := range []struct {
		name, body string
		unit       float64
	}{
		{"no marker", `"messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]`, 2e-7},
		{"message marker", `"messages":[{"role":"user","content":[{"type":"text","text":"hi"` + marker + `}]}]`, 1e-7},
		{"system marker", `"system":[{"type":"text","text":"s"` + marker + `}],"messages":[{"role":"user","content":"hi"}]`, 1e-7},
		{"tool marker only", `"tools":[{"name":"t","input_schema":{"type":"object"}` + marker + `}],"messages":[{"role":"user","content":"hi"}]`, 2e-7},
	} {
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"pool","max_tokens":2000,`+tc.body+`}`))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.name, w.Code, w.Body)
		}
		row := waitForAuditRow(t, e, w.Header().Get("X-Tollarch-Request-Id"))
		var unit float64
		for _, d := range row.Dims {
			if d.Dim == "cache_read_tokens" {
				unit = d.UnitPrice
			}
		}
		if unit != tc.unit {
			t.Errorf("%s: cache read price=%v, want %v; dims=%+v", tc.name, unit, tc.unit, row.Dims)
		}
	}

	for _, tc := range []struct {
		name            string
		body            map[string]any
		marked, oneHour bool
	}{
		{"tool arguments are the caller's data", map[string]any{"messages": []any{map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "input": map[string]any{"cache_control": map[string]any{"ttl": "1h"}}}}}}}, false, false},
		{"tool result block", map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "content": []any{map[string]any{"type": "text", "cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}}}}}}}, true, true},
		{"whole request", map[string]any{"cache_control": map[string]any{"type": "ephemeral", "ttl": "1h"}}, false, true},
	} {
		q := &modelRequest{api: messagesAPI, body: tc.body}
		c := candidate{m: (&Channel{ID: "c", Protocol: string(messagesAPI), BaseURL: "https://example.com"}).manifest()}
		// Another candidate's body must not decide this one's price.
		q.translated = map[modelAPI]map[string]any{messagesAPI: {"system": []any{map[string]any{"cache_control": map[string]any{"ttl": "1h"}}}}}
		if marked, oneHour := q.cacheMarkers(c); marked != tc.marked || oneHour != tc.oneHour {
			t.Errorf("%s: marked=%v oneHour=%v", tc.name, marked, oneHour)
		}
	}
}

func TestHoldCoversOneHourCacheWrites(t *testing.T) {
	g := &Gateway{Catalog: catalog.New()}
	m := priced("alpha", 1, 1)
	m.CacheWrite1hBps = 20_000
	g.Catalog.SetModels("example", m)
	c := candidate{m: slotChannel("alpha").manifest(), revision: 1, upstream: "alpha"}
	bound := func(ttl string) int64 {
		t.Helper()
		q := &modelRequest{api: messagesAPI, body: map[string]any{"max_tokens": float64(1), "messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": strings.Repeat("a", 10_000), "cache_control": map[string]any{"type": "ephemeral", "ttl": ttl}}}}}}}
		n, err := modelAttemptBound(q, c, g.ratesForRequest(q, c, "example"), channelDestination{})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if five, hour := bound("5m"), bound("1h"); hour < 2*five-2 {
		t.Errorf("hold for a one-hour write = %d, five minutes = %d; want about twice", hour, five)
	}
}

func TestCacheWritesCountAsPromptTokens(t *testing.T) {
	var s channelStats
	s.addCacheUsage([]meter.Dim{{Dim: "input_tokens", Quantity: 100}, {Dim: "cache_read_tokens", Quantity: 100}, {Dim: "cache_write_tokens", Quantity: 800}})
	if s.pairedCached != 100 || s.pairedInput != 1_000 {
		t.Errorf("hit rate = %v/%v, want 100/1000", s.pairedCached, s.pairedInput)
	}
}
