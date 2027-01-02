package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/meter"
)

const svcPath = "/admin/api/service-accounts"

type svcFixture struct {
	*env
	admin, member *http.Cookie
	dir           string
}

func newSvcFixture(t *testing.T) svcFixture {
	e := setup(t)
	dir := t.TempDir()
	if err := e.g.Access.UseStore(filepath.Join(dir, "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.g.Access.Close() })
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: e.g.Cfg.PublicURL})
	if err != nil {
		t.Fatal(err)
	}
	e.g.Auth = mgr
	cookie := func(user string) *http.Cookie {
		w := httptest.NewRecorder()
		setSession(e.g, w, user, time.Hour)
		return w.Result().Cookies()[0]
	}
	return svcFixture{e, cookie("alice"), cookie("bob"), dir}
}

func (f svcFixture) req(method, path, body, key string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", f.g.Cfg.PublicURL)
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	f.requestHandler().ServeHTTP(w, r)
	f.g.Bus.Wait()
	if w.Code != want {
		f.t.Fatalf("%s %s: status %d, want %d", method, path, w.Code, want)
	}
	return w
}

func svcJSON[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var out T
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal("invalid service account response")
	}
	return out
}

type svcKeyResponse struct {
	Key      string
	Meta     access.ServiceKey
	Revision uint64
}

func (f svcFixture) createIssue(group string) (string, svcKeyResponse, *httptest.ResponseRecorder) {
	f.t.Helper()
	w := f.req("POST", svcPath, fmt.Sprintf(`{"revision":0,"name":"CI","owner":"alice","groups":[%q]}`, group), "", f.admin, 201)
	a := svcJSON[access.ServiceAccount](f.t, w)
	if a.ID == "" || a.Name != "CI" || a.Owner != "alice" || a.Kind != "service" || a.Revision != 1 {
		f.t.Fatal("incorrect account metadata")
	}
	w = f.req("POST", svcPath+"/"+a.ID+"/keys", `{"revision":1,"name":"runner"}`, "", f.admin, 201)
	k := svcJSON[svcKeyResponse](f.t, w)
	if !access.ValidateKeyFormat(k.Key) || k.Meta.ID == "" || k.Revision != 2 {
		f.t.Fatal("incorrect issuing response")
	}
	return a.ID, k, w
}

func (f svcFixture) call(key, model string, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	body, err := json.Marshal(hi(model))
	if err != nil {
		f.t.Fatal(err)
	}
	return f.req("POST", "/v1/chat/completions", string(body), key, nil, want)
}

func TestServiceAccountCreateIssueCall(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	store := f.g.Access.SQLiteStore()
	if err := f.g.Ledger.AttachStore(store); err != nil {
		t.Fatal(err)
	}
	pending := make(chan []meter.LedgerEvent, 1)
	_, hits := addPoolDeployment(t, f.env, "service-test", chatAPI, 10, func(w http.ResponseWriter, r *http.Request) {
		rows, _ := f.g.Ledger.QueryHistory(r.Context(), meter.UsageFilter{Status: "pending"})
		pending <- rows
		poolReply(chatAPI)(w, r)
	})
	f.g.Cfg.Profile = "selfhost"
	id, k, _ := f.createIssue("eng")
	check := func(rows []meter.LedgerEvent, status string) {
		t.Helper()
		if len(rows) != 1 || rows[0].PrincipalKind == nil || *rows[0].PrincipalKind != "service" || rows[0].UserID != id || rows[0].Status != status {
			t.Fatalf("missing %s attribution for the service account", status)
		}
	}
	checkHistory := func(w *httptest.ResponseRecorder, status string) {
		t.Helper()
		rows, err := f.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
		if err != nil {
			t.Fatal(err)
		}
		check(rows, status)
	}
	checkHistory(f.call(k.Key, "pool", 200), "ok")
	if hits.Load() != 1 {
		t.Fatal("model request reached the upstream more than once")
	}
	check(<-pending, "pending")
	f.req("PUT", svcPath+"/"+id, `{"revision":2,"name":"CI","owner":"alice","groups":["design"]}`, "", f.admin, 200)
	checkHistory(f.call(k.Key, "pool", 403), "denied")
}

func TestServiceAccountGroupAuthz(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	_, hits := addPoolDeployment(t, f.env, "service-test", chatAPI, 10, poolReply(chatAPI))
	_, k, _ := f.createIssue("design")
	f.call(k.Key, "pool", 403)
	if hits.Load() != 0 {
		t.Fatal("a denied service account reached the upstream")
	}
}

func TestServiceAccountDisableBlocks(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	id, k, _ := f.createIssue("eng")
	f.call(k.Key, "mock/echo", 200)
	f.req("POST", svcPath+"/"+id+"/disable", `{"revision":2}`, "", f.admin, 200)
	f.call(k.Key, "mock/echo", 401)
	f.req("POST", svcPath+"/"+id+"/enable", `{"revision":3}`, "", f.admin, 200)
	f.call(k.Key, "mock/echo", 200)
	f.req("DELETE", svcPath+"/"+id+"/keys/"+k.Meta.ID, `{"revision":4}`, "", f.admin, 200)
	f.call(k.Key, "mock/echo", 401)
}

func TestServiceAccountSurvivesOwnerOffboard(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	id, k, _ := f.createIssue("eng")
	path := svcPath + "/" + id
	f.req("PUT", path, `{"revision":2,"name":"CI","owner":"bob","groups":["eng"]}`, "", f.admin, 400)
	if ok, err := f.g.Access.EnsureUser("backup", "Backup", "", []string{"admins"}); err != nil || !ok {
		t.Fatal("could not provision backup administrator")
	}
	w := f.req("PUT", path, `{"revision":2,"name":"CI","owner":"backup","groups":["eng"]}`, "", f.admin, 200)
	if svcJSON[access.ServiceAccount](t, w).Owner != "backup" {
		t.Fatal("owner transfer did not take effect")
	}
	overview := func() []access.ServiceOwnerPending {
		t.Helper()
		w := f.req("GET", "/admin/api/overview", "", "", f.admin, 200)
		return svcJSON[struct {
			Pending []access.ServiceOwnerPending `json:"service_accounts_needing_owner"`
		}](t, w).Pending
	}
	if items := overview(); items == nil || len(items) != 0 {
		t.Fatal("active owner appeared in pending items")
	}
	if _, _, err := f.g.Access.Offboard(t.Context(), "backup", access.AuditEvent{}); err != nil {
		t.Fatal(err)
	}
	if items := overview(); len(items) != 1 || items[0].ID != id || items[0].Owner != "backup" {
		t.Fatalf("unexpected owner pending items: %+v", items)
	}
	f.call(k.Key, "mock/echo", 200)
	f.req("PUT", path, `{"revision":3,"name":"CI","owner":"alice","groups":["eng"]}`, "", f.admin, 200)
	if items := overview(); items == nil || len(items) != 0 {
		t.Fatal("owner pending item remained after reassignment")
	}
}

func TestServiceAccountNoPortal(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	id, k, _ := f.createIssue("admins")
	p, err := f.g.Access.Authenticate(k.Key)
	if err != nil || p.Kind != "service" || p.Admin {
		t.Fatal("admin group must not make a service key an admin credential")
	}
	if ok, err := f.g.Access.EnsureUser(id, "human", "", []string{"admins"}); err != nil || ok {
		t.Fatal("OIDC provisioning accepted a service account ID")
	}
	if _, err := f.g.Access.PrincipalFor(id); err == nil {
		t.Fatal("a service account authenticated as a session user")
	}
	if _, _, err := f.g.Access.CreateKey(id, "personal"); err == nil || len(f.g.Access.ListKeys(id)) != 0 {
		t.Fatal("personal key store exposed a service account")
	}
	if revoked, err := f.g.Access.RevokeKey(id, k.Meta.ID); err != nil || revoked {
		t.Fatal("personal key store revoked a service key outside its revision")
	}
	for _, profile := range []string{"demo", "selfhost"} {
		f.g.Cfg.Profile = profile
		f.req("GET", "/portal/api/me", "", k.Key, nil, 403)
		f.req("GET", "/admin/api/people", "", k.Key, nil, 403)
	}
}

func TestServiceAccountMemberCannotManage(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	key, _, err := f.g.Access.CreateKey("alice", "personal")
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []string{"demo", "selfhost"} {
		f.g.Cfg.Profile = profile
		for _, route := range []struct{ method, suffix string }{
			{"GET", ""}, {"POST", ""}, {"PUT", "/id"}, {"POST", "/id/keys"},
			{"DELETE", "/id/keys/key"}, {"POST", "/id/disable"}, {"POST", "/id/enable"},
		} {
			path := svcPath + route.suffix
			f.req(route.method, path, `{}`, "", nil, 401)
			f.req(route.method, path, `{}`, "bogus-bearer", nil, 401)
			f.req(route.method, path, `{}`, "bogus-bearer", f.member, 403)
			f.req(route.method, path, `{}`, "", f.member, 403)
			f.req(route.method, path, `{}`, key, nil, 403)
			f.req(route.method, path, `{}`, key, f.admin, 403)
		}
	}
}

func TestServiceAccountAuditEachWrite(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	id, k, _ := f.createIssue("eng")
	path := svcPath + "/" + id
	for _, tc := range []struct{ method, path, body, action string }{
		{"PUT", path, `{"revision":2,"name":"new","owner":"alice","groups":["eng"]}`, "update"},
		{"POST", path + "/disable", `{"revision":3}`, "disable"},
		{"POST", path + "/enable", `{"revision":4}`, "enable"},
		{"DELETE", path + "/keys/" + k.Meta.ID, `{"revision":5}`, "key.revoke"},
	} {
		w := f.req(tc.method, tc.path, tc.body, "", f.admin, 200)
		rows, err := f.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
		if err != nil || len(rows) != 1 || rows[0].Action != "service_account."+tc.action || rows[0].Actor != "alice" || rows[0].TargetID != id {
			t.Fatalf("wrong audit for %s", tc.action)
		}
		f.req(tc.method, tc.path, tc.body, "", f.admin, 409)
	}
	store := f.g.Access.SQLiteStore()
	var count, rev int
	if err := store.DB().QueryRow(`SELECT count(*) FROM audit_events WHERE target_id = ?`, id).Scan(&count); err != nil || count != 6 {
		t.Fatalf("got %d audit rows, want 6", count)
	}
	if _, err := store.DB().Exec(`CREATE TRIGGER deny_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'audit denied'); END`); err != nil {
		t.Fatal(err)
	}
	f.req("POST", path+"/disable", `{"revision":6}`, "", f.admin, 503)
	if err := store.DB().QueryRow(`SELECT revision FROM service_accounts WHERE id = ?`, id).Scan(&rev); err != nil || rev != 6 {
		t.Fatal("audit failure did not roll the revision back")
	}
}

func TestServiceAccountSecretOnce(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	f := newSvcFixture(t)
	_, k, w := f.createIssue("eng")
	if w.Header().Get("Cache-Control") != "no-store" || bytes.Count(w.Body.Bytes(), []byte(k.Key)) != 1 {
		t.Fatal("issuing response must disclose one uncached copy")
	}
	for _, response := range []*httptest.ResponseRecorder{
		f.req("GET", svcPath, "", "", f.admin, 200), f.req("GET", "/admin/api/audit", "", "", f.admin, 200), f.call(k.Key, "mock/echo", 200),
	} {
		if bytes.Contains(response.Body.Bytes(), []byte(k.Key)) {
			t.Fatal("non-issuing response disclosed the key")
		}
	}
	audit, err := f.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{})
	data, marshalErr := json.Marshal(audit)
	if err != nil || marshalErr != nil || len(audit) != 2 || bytes.Contains(data, []byte(k.Key)) {
		t.Fatal("service account audit scan failed")
	}
	files, err := os.ReadDir(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(f.dir, file.Name()))
		if err != nil || bytes.Contains(data, []byte(k.Key)) {
			t.Fatalf("secret scan failed for %s", file.Name())
		}
	}
	if bytes.Contains(logs.Bytes(), []byte(k.Key)) {
		t.Fatal("logs disclosed the key")
	}
}

func TestServiceAccountEmptyOwner(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	f.req("POST", svcPath, `{"revision":0,"name":"CI","owner":""}`, "", f.admin, 400)
	id, _, _ := f.createIssue("eng")
	f.req("PUT", svcPath+"/"+id, `{"revision":2,"name":"CI","owner":""}`, "", f.admin, 400)
}

func TestServiceAccountCapabilityLedgerKinds(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	id, k, _ := f.createIssue("admins")
	f.g.Access.SetVaultToken("mcp-demo-docs", id, "test-vault-value")
	for _, tc := range []struct{ method, path, body, capability string }{
		{"POST", "/v1/search", `{"query":"test"}`, "tool:web-search"},
		{"POST", "/v1/images/generations", `{"prompt":"test","size":"1K"}`, "tool:image-generation"},
		{"GET", "/v1/skills/skill-demo", "", "skill:skill-demo"},
		{"GET", "/v1/skills/demo-skill/files/notes.md", "", "skill:skill-demo"},
		{"GET", "/v1/skills.tar.gz", "", "skill:skill-demo"},
		{"MCP", "mcp-demo-docs__whoami", "", "mcp:mcp-demo-docs"},
		{"MCP", "get_skill", "", "skill:skill-demo"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			before := len(mustLedgerRecent(t, f.g.Ledger, id, 100))
			if tc.method == "MCP" {
				result := f.mcpCall(k.Key, "tools/call", map[string]any{"name": tc.path, "arguments": map[string]any{"name": "demo-skill"}})
				if result["isError"] == true {
					t.Fatal("MCP call failed")
				}
				f.g.Bus.Wait()
			} else {
				f.req(tc.method, tc.path, tc.body, k.Key, nil, 200)
			}
			rows := mustLedgerRecent(t, f.g.Ledger, id, 100)
			if len(rows) != before+1 || rows[0].Capability != tc.capability || rows[0].PrincipalKind == nil || *rows[0].PrincipalKind != "service" {
				t.Fatalf("missing service ledger kind for %s", tc.capability)
			}
		})
	}
}

func TestServiceAccountRestart(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	reopen := func() {
		t.Helper()
		if err := f.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
		if err := f.g.Access.UseStore(filepath.Join(f.dir, "tollarch.db")); err != nil {
			t.Fatal(err)
		}
	}
	personal, _, err := f.g.Access.CreateKey("bob", "preexisting")
	if err != nil {
		t.Fatal(err)
	}
	id, k, _ := f.createIssue("eng")
	f.req("POST", svcPath+"/"+id+"/disable", `{"revision":2}`, "", f.admin, 200)
	reopen()
	f.call(personal, "mock/echo", 200)
	w := f.req("GET", svcPath, "", "", f.admin, 200)
	rows := svcJSON[struct {
		Accounts []access.ServiceAccount `json:"service_accounts"`
	}](t, w).Accounts
	if len(rows) != 1 || rows[0].ID != id || !rows[0].Disabled || rows[0].Revision != 3 || len(rows[0].Keys) != 1 || rows[0].Keys[0] != k.Meta {
		t.Fatal("account, key metadata or disabled state did not survive restart")
	}
	f.call(k.Key, "mock/echo", 401)
	f.req("POST", svcPath+"/"+id+"/enable", `{"revision":3}`, "", f.admin, 200)
	f.call(k.Key, "mock/echo", 200)
}
