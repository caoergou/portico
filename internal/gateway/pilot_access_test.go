package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSelfhostManagedModelRequiresPilotGrant(t *testing.T) {
	t.Setenv("TOLLARCH_PUBLIC_URL", "http://localhost:8080")
	t.Setenv("TOLLARCH_OIDC_ISSUER", "http://localhost:9999")
	t.Setenv("TOLLARCH_OIDC_CLIENT_ID", "test")
	t.Setenv("TOLLARCH_OIDC_CLIENT_SECRET", "test")
	t.Setenv("TOLLARCH_SESSION_SECRET", strings.Repeat("x", 32))
	t.Setenv("TOLLARCH_ADMIN_SUB", "admin")
	cfg, err := config.Load("../../deploy/selfhost/tollarch.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg.Database = filepath.Join(t.TempDir(), "tollarch.db")
	cfg.Groups["pilot"] = config.Group{Allow: []string{"model:managed/team-code"}}
	cfg.Users = map[string]config.User{"group-member": {Groups: []string{"selfhost", "pilot"}}}

	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(cfg.Database); err != nil {
		t.Fatal(err)
	}
	g.Auth, err = auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: cfg.PublicURL})
	if err != nil {
		t.Fatal(err)
	}
	handler := g.Handler()

	// Use signed portal sessions to issue personal keys and perform admin actions.
	keys := map[string]string{}
	sessions := map[string]*http.Cookie{}
	request := func(method, path, body string, session *http.Cookie, key string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if session != nil {
			req.Header.Set("Origin", cfg.PublicURL)
			req.AddCookie(session)
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, w.Code, want)
		}
		return w
	}
	for _, member := range []string{"admin", "pilot-member", "group-member", "other-member"} {
		if known, err := g.Access.EnsureUser(member, member, "", cfg.OIDC.DefaultGroups); !known || err != nil {
			t.Fatalf("provision %s: %v", member, err)
		}
		session := httptest.NewRecorder()
		setSession(g, session, member, time.Hour)
		sessions[member] = session.Result().Cookies()[0]
		created := request("POST", "/portal/api/keys", `{"name":"laptop"}`, sessions[member], "", 201)
		var issued struct{ Key string }
		if err := json.NewDecoder(created.Body).Decode(&issued); err != nil || issued.Key == "" {
			t.Fatal("personal key not issued")
		}
		keys[member] = issued.Key
	}

	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
	}))
	defer up.Close()
	ch := testChannel(up.URL)
	ch.CredentialEnv = ""
	channelBody, _ := json.Marshal(ch)
	request("POST", "/admin/api/channels", string(channelBody), sessions["other-member"], "", 403)
	request("POST", "/admin/api/channels", string(channelBody), sessions["admin"], "", 201)
	ch.Revision = 1
	channelBody, _ = json.Marshal(ch)
	request("PUT", "/admin/api/channels/"+ch.ID, string(channelBody), sessions["other-member"], "", 403)

	check := func(member string, want int) {
		t.Helper()
		catalog := request("GET", "/v1/models", "", nil, keys[member], 200)
		if listed := strings.Contains(catalog.Body.String(), `"team-code"`); listed != (want == 200) {
			t.Fatalf("%s: model list and entitlement disagree", member)
		}
		request("POST", "/v1/chat/completions", `{"model":"team-code","messages":[{"role":"user","content":"hello"}]}`, nil, keys[member], want)
	}
	check("group-member", 200)
	check("pilot-member", 403)
	check("other-member", 403)
	ask := request("POST", "/portal/api/requests", `{"capability":"model:managed/team-code","reason":"pilot"}`, sessions["pilot-member"], "", 201)
	var pending struct{ ID string }
	if err := json.NewDecoder(ask.Body).Decode(&pending); err != nil || pending.ID == "" {
		t.Fatal("missing request ID")
	}
	request("POST", "/admin/api/requests/"+pending.ID, `{"approve":true}`, sessions["other-member"], "", 403)
	request("POST", "/admin/api/requests/"+pending.ID, `{"approve":true}`, sessions["admin"], "", 200)
	check("pilot-member", 200)
	check("other-member", 403)
	request("DELETE", "/admin/api/grants/pilot-member/model:managed/team-code?revision="+g.Access.Grants()["pilot-member"][0].Revision, "", sessions["admin"], "", 200)
	check("pilot-member", 403)
	if got := hits.Load(); got != 2 {
		t.Fatalf("upstream received %d requests, want only the 2 authorized calls", got)
	}
}
