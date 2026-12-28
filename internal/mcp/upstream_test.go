package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestUpstreamSessions(t *testing.T) {
	const a, b = "fixture-a", "fixture-b"
	steps := []struct {
		key, method, session string
		status               int
		newSession           string
	}{
		{a, "initialize", "", 200, "s1"},
		{a, "notifications/initialized", "s1", 202, ""},
		{a, "tools/call", "s1", 200, ""},
		{b, "initialize", "", 200, "s2"},
		{b, "notifications/initialized", "s2", 202, ""},
		{b, "tools/call", "s2", 200, ""},
		{a, "tools/call", "s1", 200, ""},

		{a, "tools/call", "s1", 404, ""},
		{a, "initialize", "", 200, "s3"},
		{a, "notifications/initialized", "s3", 202, ""},
		{a, "tools/call", "s3", 200, ""},
		{b, "tools/call", "s2", 200, ""},
		{a, "tools/call", "s3", 503, ""},

		{a, "tools/call", "s3", 404, ""},
		{a, "initialize", "", 200, "s4"},
		{a, "notifications/initialized", "s4", 202, ""},
		{a, "tools/call", "s4", 404, ""},
		{b, "tools/call", "s2", 200, ""},
		{a, "initialize", "", 200, "s5"},
		{a, "notifications/initialized", "s5", 202, ""},
		{a, "tools/call", "s5", 200, ""},
	}

	var sent atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(sent.Add(1))
		if n > len(steps) {
			t.Errorf("unexpected request %d", n)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		want := steps[n-1]
		var req Request
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("request %d: %v", n, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if req.Method != want.method || (len(req.ID) == 0) != (want.method == "notifications/initialized") {
			t.Errorf("request %d: expected a valid %s request", n, want.method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.Header.Get("X-Test-Caller") != want.key || r.Header.Get("Mcp-Session-Id") != want.session {
			t.Errorf("request %d: wrong caller or session for %s", n, want.method)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if want.status != http.StatusOK {
			w.WriteHeader(want.status)
			return
		}
		var result any = TextResult("ok", false)
		if want.newSession != "" {
			w.Header().Set("Mcp-Session-Id", want.newSession)
			result = map[string]string{"protocolVersion": ProtocolVersion}
		}
		writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: result})
	}))
	defer server.Close()

	up := NewUpstream(server.URL)
	call := func(key string, requests int32, wantErr bool) {
		t.Helper()
		before := sent.Load()
		result, err := up.CallTool(t.Context(), key, map[string]string{"X-Test-Caller": key}, "test", nil)
		if got := sent.Load() - before; got != requests {
			t.Fatalf("sent %d requests, want %d", got, requests)
		}
		if (err != nil) != wantErr {
			t.Fatalf("CallTool error = %v, want error = %t", err, wantErr)
		}
		if !wantErr && (result.IsError || len(result.Content) != 1 || result.Content[0].Text != "ok") {
			t.Fatal("missing successful tool result")
		}
	}
	call(a, 3, false)
	call(b, 3, false)
	call(a, 1, false)
	call(a, 4, false) // A expired, so initialize once and retry.
	call(b, 1, false)
	call(a, 1, true) // A 503 must leave the session intact.
	call(a, 4, true) // The replacement also expired. Stop after the retry.
	call(b, 1, false)
	call(a, 3, false) // The next call needs a fresh session.
}

func TestUpstreamBlocksRedirectsOversizedPayloadsAndMetadataIPs(t *testing.T) {
	// 1. Redirects must never be followed (prevents credential header leakage).
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		targetHits.Add(1)
		writeJSON(w, Response{JSONRPC: "2.0", ID: json.RawMessage("1"), Result: map[string]string{"protocolVersion": ProtocolVersion}})
	}))
	defer target.Close()

	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer redirector.Close()

	if _, err := NewUpstream(redirector.URL).ListTools(t.Context(), "cred", map[string]string{"Authorization": "Bearer mcp-secret-marker"}); err == nil {
		t.Fatal("expected 302 redirect from MCP upstream to be rejected")
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target hit %d times; expected 0", got)
	}

	// 2. Oversized non-SSE JSON responses (> 8 MiB) must fail closed without unbounded memory read.
	oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":`))
		_, _ = w.Write(req.ID)
		_, _ = w.Write([]byte(`,"result":{"blob":"`))
		_, _ = w.Write([]byte(strings.Repeat("x", (8<<20)+1024)))
		_, _ = w.Write([]byte(`"}}`))
	}))
	defer oversized.Close()

	if _, err := NewUpstream(oversized.URL).ListTools(t.Context(), "cred", nil); err == nil {
		t.Fatal("expected >8 MiB JSON response from MCP upstream to fail closed")
	}

	// 3. Cloud instance metadata / link-local destinations must fail before opening a socket.
	for _, metaURL := range []string{"http://169.254.169.254/latest/meta-data", "http://100.100.100.200/latest/meta-data"} {
		if _, err := NewUpstream(metaURL).ListTools(t.Context(), "cred", nil); err == nil {
			t.Fatalf("expected cloud metadata URL %s to be blocked before dial", metaURL)
		}
	}
}
