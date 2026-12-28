package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// One account that serves a model on both Chat and Messages endpoints, as the
// Bailian pilot does. The endpoints are one route group, not two accounts.
func addAccountEndpoints(t *testing.T, e *env) (chat, messages *atomic.Int32) {
	t.Helper()
	chat, messages = &atomic.Int32{}, &atomic.Int32{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			messages.Add(1)
			writeProtocolReply(w, string(messagesAPI), "completion")
			return
		}
		chat.Add(1)
		writeProtocolReply(w, string(chatAPI), "completion")
	}))
	t.Cleanup(server.Close)
	conn := Connection{ID: "account", Name: "Account", BaseURL: server.URL + "/v1", Deployments: []Deployment{
		{ID: "account-chat", Name: "Account Chat", Protocol: string(chatAPI), PublicModel: "pool", UpstreamModel: "shared-model", Priority: 10},
		{ID: "account-messages", Name: "Account Messages", Protocol: string(messagesAPI), PublicModel: "pool", UpstreamModel: "shared-model", Priority: 10, BasePath: "/anthropic"},
	}}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
		t.Fatalf("create account: %d %s", code, raw)
	}
	conn.Revision = 1
	for i := range conn.Deployments {
		conn.Deployments[i].Revision, conn.Deployments[i].Enabled = 1, true
	}
	if code, _, raw := e.do("PUT", "/admin/api/connections/account", "ka", conn); code != http.StatusOK {
		t.Fatalf("enable account: %d %s", code, raw)
	}
	return chat, messages
}

func TestOneAccountEndpointsKeepBoundHistoryWithoutPin(t *testing.T) {
	e := setup(t)
	chat, messages := addAccountEndpoints(t, e)
	body := `{"model":"pool","max_tokens":32,"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"working","signature":"fixture"},{"type":"text","text":"done"}]},{"role":"user","content":"next"}]}`
	w := pinCall(e, "kb", "/v1/messages", body, nil)
	if w.Code != http.StatusOK || messages.Load() != 1 || chat.Load() != 0 {
		t.Fatalf("thinking history on one account must reach its Messages endpoint: %d chat=%d messages=%d %s", w.Code, chat.Load(), messages.Load(), w.Body)
	}
}

func TestSameTierPrefersNativeProtocol(t *testing.T) {
	e := setup(t)
	chat, messages := addAccountEndpoints(t, e)
	for i := 1; i <= 4; i++ {
		w := pinCall(e, "kb", "/v1/messages", `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hi"}]}`, nil)
		if w.Code != http.StatusOK || messages.Load() != int32(i) || chat.Load() != 0 {
			t.Fatalf("Messages request %d was translated although a native endpoint exists: %d chat=%d messages=%d", i, w.Code, chat.Load(), messages.Load())
		}
	}
	for i := 1; i <= 4; i++ {
		w := pinCall(e, "kb", "/v1/chat/completions", pinChat, nil)
		if w.Code != http.StatusOK || chat.Load() != int32(i) {
			t.Fatalf("Chat request %d was translated although a native endpoint exists: %d chat=%d messages=%d", i, w.Code, chat.Load(), messages.Load())
		}
	}
}

func TestTranslationRefusalRecordsCause(t *testing.T) {
	e := setup(t)
	if _, err := e.g.saveChannel(Channel{ID: "chat-only", Name: "Chat only", Protocol: "openai-chat",
		BaseURL: "https://api.openai.com/v1", PublicModel: "pool", UpstreamModel: "m", Enabled: true}, true); err != nil {
		t.Fatal(err)
	}
	w := pinCall(e, "kb", "/v1/messages", `{"model":"pool","max_tokens":32,"top_k":5,"messages":[{"role":"user","content":"hi"}]}`, nil)
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
	if w.Code != http.StatusBadRequest || len(rows) != 1 || !strings.Contains(rows[0].Error, "top_k") {
		t.Fatalf("translation refusal lost its cause: %d %+v", w.Code, rows)
	}
}
