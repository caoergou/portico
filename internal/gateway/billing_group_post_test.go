package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestBillingGroupUnavailableOnPOST(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := limitsFixture(t)
	var chatHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/messages/count_tokens":
			io.WriteString(w, `{"input_tokens":17}`)
		case "/v1beta/models/gemini-2.5-pro:countTokens":
			io.WriteString(w, `{"totalTokens":19}`)
		case "/v1/chat/completions":
			chatHits.Add(1)
			poolReply(chatAPI).ServeHTTP(w, r)
		default:
			t.Errorf("unexpected upstream path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(up.Close)
	chat := slotChannel("billing-chat")
	chat.BaseURL, chat.Proxy = up.URL+"/v1", "direct"
	anthropic := slotChannel("billing-claude")
	anthropic.Protocol, anthropic.BaseURL, anthropic.Proxy = string(messagesAPI), up.URL, "direct"
	anthropic.UpstreamModel = "claude-sonnet-4-5"
	gemini := newGeminiTestChannel("billing-gemini", "billing-gemini", "gemini-2.5-pro", up.URL, 10)
	for _, ch := range []Channel{chat, anthropic, gemini} {
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
	}
	type post struct {
		name, path, key, body string
	}
	const countPath = "/v1/messages/count_tokens"
	metered := []post{
		{"chat", "/v1/chat/completions", "kb", `{"model":"billing-chat","messages":[{"role":"user","content":"hi"}]}`},
		{"MCP tool call", "/mcp", "kc", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"example"}}}`},
	}
	unmetered := []struct {
		post
		wantBody, countSource string
	}{
		{post{"Anthropic estimate", countPath, "kb", `{"messages":[{"role":"user","content":"hi"}]}`}, `"input_tokens":`, "estimate"},
		{post{"Anthropic native", countPath, "kb", `{"model":"billing-claude","messages":[{"role":"user","content":"hi"}]}`}, `"input_tokens":17`, "provider"},
		{post{"Gemini native", "/v1beta/models/billing-gemini:countTokens", "kb", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`}, `"totalTokens":19`, ""},
		{post{"MCP ping", "/mcp", "kc", `{"jsonrpc":"2.0","id":1,"method":"ping"}`}, `{"jsonrpc":"2.0","id":1,"result":{}}`, ""},
		{post{"MCP tools list", "/mcp", "kc", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`}, `"name":"generate_image"`, ""},
		{post{"MCP tool discovery", "/mcp", "kc", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"image"}}}`}, `"structuredContent":`, ""},
		{post{"MCP invalid tool arguments", "/mcp", "kc", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_image","arguments":{}}}`}, `"isError":true`, ""},
	}
	for _, tc := range metered {
		w := limitsRequest(t, e, http.MethodPost, tc.path, "", tc.key, tc.body, http.StatusOK)
		if ev := limitsLedgerEvent(t, e, w); ev.Status != "ok" {
			t.Fatalf("healthy %s did not record a successful call: %+v", tc.name, ev)
		}
	}
	if got := chatHits.Load(); got != 1 {
		t.Fatalf("healthy chat sent %d upstream requests, want one", got)
	}

	// Break only the assignment query so authentication and the ledger still work.
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
		"ALTER TABLE principals RENAME COLUMN primary_billing_group_id TO unavailable_billing_group"); err != nil {
		t.Fatal(err)
	}
	noRows := func(t *testing.T, w *httptest.ResponseRecorder) {
		t.Helper()
		id := w.Header().Get("X-Tollarch-Request-Id")
		if id == "" {
			t.Fatal("missing request ID")
		}
		rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: id})
		if err != nil || len(rows) != 0 {
			t.Errorf("request wrote %d ledger rows, error = %v", len(rows), err)
		}
	}
	historySize := func(t *testing.T) int {
		t.Helper()
		rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{})
		if err != nil {
			t.Fatal(err)
		}
		return len(rows)
	}
	before := historySize(t)
	for _, tc := range unmetered {
		t.Run(tc.name, func(t *testing.T) {
			w := limitsResponse(e, http.MethodPost, tc.path, "", tc.key, tc.body)
			var body bytes.Buffer
			if err := json.Compact(&body, w.Body.Bytes()); err != nil ||
				w.Code != http.StatusOK || !strings.Contains(body.String(), tc.wantBody) {
				t.Errorf("unmetered POST with billing group unavailable: HTTP %d, body %s", w.Code, w.Body)
			}
			if got := w.Header().Get(tokenCountSourceHeader); got != tc.countSource {
				t.Errorf("token count source = %q, want %q", got, tc.countSource)
			}
			if got := historySize(t); got != before {
				t.Errorf("unmetered POST wrote %d ledger rows, want zero", got-before)
			}
		})
	}
	for _, tc := range metered {
		t.Run(tc.name, func(t *testing.T) {
			w := limitsResponse(e, http.MethodPost, tc.path, "", tc.key, tc.body)
			readActionable(t, w, http.StatusServiceUnavailable, "ledger_unavailable")
			noRows(t, w)
		})
	}
	if got := chatHits.Load(); got != 1 {
		t.Errorf("refused chat reached upstream, total requests = %d, want one", got)
	}
}
