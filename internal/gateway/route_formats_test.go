package gateway

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// formatAccount is one account whose server counts hits per format.
type formatAccount struct {
	chat, messages atomic.Int32
	chatStatus     atomic.Int32
}

func (a *formatAccount) hits() int32 { return a.chat.Load() + a.messages.Load() }

func addFormatAccount(t *testing.T, e *env, id string, priorities map[modelAPI]int32) *formatAccount {
	t.Helper()
	a := &formatAccount{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/messages") {
			a.messages.Add(1)
			writeProtocolReply(w, string(messagesAPI), "completion")
			return
		}
		a.chat.Add(1)
		if s := a.chatStatus.Load(); s != 0 {
			w.WriteHeader(int(s))
			fmt.Fprint(w, `{"code":"InvalidParameter","message":"x"}`)
			return
		}
		writeProtocolReply(w, string(chatAPI), "completion")
	}))
	t.Cleanup(server.Close)
	conn := Connection{ID: id, Name: id, BaseURL: server.URL + "/v1"}
	for _, api := range []modelAPI{chatAPI, messagesAPI} {
		p, ok := priorities[api]
		if !ok {
			continue
		}
		d := Deployment{ID: id + "-chat", Name: id + " chat", Protocol: string(api), PublicModel: "pool", UpstreamModel: "shared", Priority: p}
		if api == messagesAPI {
			d.ID, d.Name, d.BasePath = id+"-messages", id+" messages", "/anthropic"
		}
		conn.Deployments = append(conn.Deployments, d)
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", id, code, raw)
	}
	conn.Revision = 1
	for i := range conn.Deployments {
		conn.Deployments[i].Revision, conn.Deployments[i].Enabled = 1, true
	}
	if code, _, raw := e.do("PUT", "/admin/api/connections/"+id, "ka", conn); code != http.StatusOK {
		t.Fatalf("enable %s: %d %s", id, code, raw)
	}
	return a
}

func responsesBody(i int) string {
	return fmt.Sprintf(`{"model":"pool","input":"question %d","max_output_tokens":20}`, i)
}

var bothFormats = map[modelAPI]int32{chatAPI: 0, messagesAPI: 0}

// The format never depends on the session: a Responses client reaches the same
// format of an account whatever it asks.
func TestOneRouteUsesOneFormatForEverySession(t *testing.T) {
	t.Parallel()
	e := setup(t)
	a := addFormatAccount(t, e, "acct", bothFormats)
	for i := range 12 {
		if w := pinCall(e, "kb", "/v1/responses", responsesBody(i), nil); w.Code != http.StatusOK {
			t.Fatalf("question %d: %d %s", i, w.Code, w.Body)
		}
	}
	if a.chat.Load() != 12 || a.messages.Load() != 0 {
		t.Fatalf("sessions were spread over formats: chat=%d messages=%d", a.chat.Load(), a.messages.Load())
	}
}

// An account with two formats takes one share of the round robin, not two.
func TestFormatsDoNotAddUpInTheRoundRobin(t *testing.T) {
	t.Parallel()
	e := setup(t)
	addFormatAccount(t, e, "two", bothFormats)
	addFormatAccount(t, e, "one", map[modelAPI]int32{chatAPI: 0})
	var cands []candidate
	for _, c := range e.g.channels.snapshot() {
		cands = append(cands, candidate{m: c.manifest(), id: "managed/pool", upstream: c.UpstreamModel, revision: c.Revision,
			connectionID: c.ConnectionID, deploymentID: c.ID, providerID: c.providerID})
	}
	first := map[string]int{}
	for range 20 {
		out := e.g.orderManagedCandidates("pool", append([]candidate(nil), cands...), ProviderPrefs{})
		if len(out) != 3 {
			t.Fatalf("lost a format: %+v", out)
		}
		first[out[0].connectionID]++
		if out[0].connectionID == "two" && out[1].connectionID != "two" {
			t.Fatalf("formats of one route must follow each other: %s, %s, %s", out[0].deploymentID, out[1].deploymentID, out[2].deploymentID)
		}
	}
	if first["two"] != 10 || first["one"] != 10 {
		t.Fatalf("want an even split between accounts: %v", first)
	}
}

// Unequal priorities inside one account do not split it into two tiers.
func TestFormatsShareTheRoutePriority(t *testing.T) {
	t.Parallel()
	e := setup(t)
	a := addFormatAccount(t, e, "a", map[modelAPI]int32{chatAPI: 9, messagesAPI: 1})
	b := addFormatAccount(t, e, "b", map[modelAPI]int32{messagesAPI: 5})
	w := pinCall(e, "kb", "/v1/messages", `{"model":"pool","max_tokens":20,"messages":[{"role":"user","content":"hi"}]}`, nil)
	if w.Code != http.StatusOK || a.messages.Load() != 1 || a.chat.Load() != 0 || b.hits() != 0 {
		t.Fatalf("want the first route in the caller's format: %d a=%d/%d b=%d", w.Code, a.chat.Load(), a.messages.Load(), b.hits())
	}
}

// A refused format is replaced inside the route before another account is tried,
// and the session stays bound to the route.
func TestRefusedFormatStaysOnTheRoute(t *testing.T) {
	t.Parallel()
	e := setup(t)
	a := addFormatAccount(t, e, "a", map[modelAPI]int32{chatAPI: 9, messagesAPI: 9})
	b := addFormatAccount(t, e, "b", bothFormats)
	a.chatStatus.Store(http.StatusBadRequest)
	for turn := 1; turn <= 2; turn++ {
		w := pinCall(e, "kb", "/v1/responses", responsesBody(1), nil)
		if w.Code != http.StatusOK || a.messages.Load() != int32(turn) || b.hits() != 0 {
			t.Fatalf("turn %d: %d a=%d/%d b=%d %s", turn, w.Code, a.chat.Load(), a.messages.Load(), b.hits(), w.Body)
		}
	}
}

// Turning one format off moves its sessions to the other format of the same
// account, not to another account.
func TestSessionKeepsItsRouteWhenAFormatIsDisabled(t *testing.T) {
	t.Parallel()
	e := setup(t)
	accounts := map[string]*formatAccount{"a": addFormatAccount(t, e, "a", bothFormats), "b": addFormatAccount(t, e, "b", bothFormats)}
	served := map[int]string{}
	for i := range 8 {
		before := accounts["a"].hits()
		pinCall(e, "kb", "/v1/responses", responsesBody(i), nil)
		served[i] = "b"
		if accounts["a"].hits() > before {
			served[i] = "a"
		}
	}
	for _, ch := range e.g.channels.snapshot() {
		if ch.Protocol != string(chatAPI) {
			continue
		}
		ch.Enabled = false
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+ch.ID, "ka", ch); code != http.StatusOK {
			t.Fatalf("disable %s: %d %s", ch.ID, code, raw)
		}
	}
	for i := range 8 {
		before := accounts[served[i]].messages.Load()
		w := pinCall(e, "kb", "/v1/responses", responsesBody(i), nil)
		if w.Code != http.StatusOK || accounts[served[i]].messages.Load() != before+1 {
			t.Fatalf("session %d left account %s: %d %s", i, served[i], w.Code, w.Body)
		}
	}
}

func TestRouteIndex(t *testing.T) {
	x := indexRoutes([]Channel{
		{ID: "b", ConnectionID: "c", PublicModel: "p", UpstreamModel: "m", Revision: 2, Priority: 3},
		{ID: "a", ConnectionID: "c", PublicModel: "p", UpstreamModel: "m", Revision: 5, Priority: 1},
		{ID: "d", ConnectionID: "c", PublicModel: "p", UpstreamModel: "other", Revision: 1},
		{ID: "e", ConnectionID: "c", PublicModel: "q", UpstreamModel: "m", Revision: 1},
	})
	if got := x.route("b", 0); got != (routeInfo{id: "a", revision: 7, priority: 3}) {
		t.Fatalf("route of two formats: %+v", got)
	}
	if x.key("d") == x.key("a") || x.key("e") == x.key("a") {
		t.Fatal("another upstream or public model is another route")
	}
	if got := x.route("gone", 4); got.id != "gone" || got.revision != 4 {
		t.Fatalf("missing deployment: %+v", got)
	}
}
