package gateway

import (
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

const poolsPath = "/admin/api/account-pools"

func TestAccountPoolAdminOnly(t *testing.T) {
	e, admin, member := newVaultTestEnv(t, "", true)
	for _, r := range []struct{ method, path string }{
		{"GET", poolsPath}, {"POST", poolsPath}, {"PUT", poolsPath + "/missing"}, {"DELETE", poolsPath + "/missing"},
	} {
		if status, _, _ := e.do(r.method, r.path, "", nil); status != 401 {
			t.Errorf("%s anonymous: %d", r.method, status)
		}
		if status, _, _ := e.doAdminCookie(r.method, r.path, member, nil); status != 403 {
			t.Errorf("%s member: %d", r.method, status)
		}
		for _, key := range []string{"ka", "kb"} {
			if status, _, _ := e.do(r.method, r.path, key, nil); status != 403 {
				t.Errorf("%s personal key: %d", r.method, status)
			}
		}
		req := httptest.NewRequest(r.method, r.path, nil)
		req.AddCookie(admin)
		req.Header.Set("Authorization", "Bearer ka")
		w := httptest.NewRecorder()
		e.srv.Config.Handler.ServeHTTP(w, req)
		if w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Errorf("%s mixed authentication: %d %v", r.method, w.Code, w.Header())
		}
	}
}

func TestAccountPoolLifecycle(t *testing.T) {
	dir := t.TempDir()
	e, admin, member := newVaultTestEnv(t, dir, true)
	type body = map[string]any
	call := func(method, path string, input any, want int) body {
		t.Helper()
		code, out, raw := e.doAdminCookie(method, path, admin, input)
		if code != want || strings.HasPrefix(path, poolsPath) && (strings.Contains(raw, "relay.invalid") || strings.Contains(raw, "credential")) {
			t.Fatalf("%s %s: %d %s", method, path, code, raw)
		}
		return out
	}
	for _, id := range []string{"west", "east"} {
		call("POST", "/admin/api/connections", body{"id": id, "name": id, "base_url": "https://relay.invalid/v1", "revision": 0}, 201)
	}
	original := e.g.listConnections()
	east, west := body{"id": "east", "revision": 1}, body{"id": "west", "revision": 1}
	check := func(rev int, pools ...any) {
		t.Helper()
		got := call("GET", poolsPath, nil, 200)
		if got["revision"] != float64(rev) || !slices.EqualFunc(got["pools"].([]any), pools, reflect.DeepEqual) {
			t.Fatalf("unexpected pools: %v", got)
		}
	}
	check(0)
	memberView := func() map[string]any {
		t.Helper()
		code, view, _ := e.doAdminCookie("GET", "/portal/api/models", member, nil)
		if code != 200 || view["models"] == nil {
			t.Fatalf("member models = %d, %v", code, view)
		}
		return view
	}
	before := memberView()
	create := body{"name": " Team ", "revision": 0, "accounts": []body{west, east}}
	id := call("POST", poolsPath, create, 200)["id"].(string)
	if !reflect.DeepEqual(before, memberView()) {
		t.Fatal("creating a pool changed the member directory")
	}
	path := poolsPath + "/" + id
	call("POST", poolsPath, create, 409)
	call("POST", poolsPath, body{"name": "TEAM", "revision": 1, "accounts": []body{}}, 400)
	for _, input := range []body{
		{"name": "a", "accounts": []body{}}, {"revision": 1, "name": "missing accounts"},
		{"revision": 1, "name": " ", "accounts": []body{}}, {"revision": 1, "name": "a", "accounts": []body{west, west}},
		{"revision": 1, "name": "a", "accounts": []body{west}, "allow_sharing": true},
	} {
		call("PUT", path, input, 400)
	}
	for _, ref := range []body{{"id": "west", "revision": 2}, {"id": "unknown", "revision": 1}} {
		call("PUT", path, body{"name": "a", "revision": 1, "accounts": []body{east, ref}}, 409)
	}
	expected := body{"id": id, "name": "Team", "account_ids": []any{"east", "west"}, "missing": float64(0)}
	check(1, expected)
	if !reflect.DeepEqual(original, e.g.listConnections()) {
		t.Fatal("grouping changed accounts or routes")
	}
	e.srv.Close()
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e, admin, _ = newVaultTestEnv(t, dir, true)
	original = e.g.listConnections()
	check(1, expected)
	call("PUT", path, body{"revision": 1, "name": "QA", "accounts": []body{east}}, 200)
	check(2, body{"id": id, "name": "QA", "account_ids": []any{"east"}, "missing": float64(0)})
	call("DELETE", path, body{"revision": 1}, 409)
	call("DELETE", path, body{"revision": 2}, 200)
	check(3)
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetID: accountPoolTarget})
	if err != nil || len(events) != 3 {
		t.Fatalf("audit events: %v %v", events, err)
	}
	for i, action := range []string{"account_pool.delete", "account_pool.update", "account_pool.create"} {
		ev := events[i]
		if ev.Action != action || ev.Actor != "alice" || ev.RequestID == "" || ev.TargetName == "" || !slices.Contains(ev.ChangedFields, "in_account_pool") {
			t.Errorf("incomplete audit: %+v", ev)
		}
	}
	if !reflect.DeepEqual(original, e.g.listConnections()) {
		t.Fatal("deleting pool changed accounts or routes")
	}
}

func TestAccountPoolRollsBackWithAudit(t *testing.T) {
	e, admin, _ := newVaultTestEnv(t, "", true)
	if _, err := e.g.Access.SQLiteStore().DB().Exec("CREATE TRIGGER reject_pool BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT,'test'); END"); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := e.doAdminCookie("POST", poolsPath, admin, map[string]any{"revision": 0, "name": "Team", "accounts": []any{}}); code != 503 {
		t.Fatalf("audit failure: %d", code)
	}
	if code, out, _ := e.doAdminCookie("GET", poolsPath, admin, nil); code != 200 || out["revision"] != float64(0) {
		t.Fatalf("failed write persisted: %v", out)
	}
}

func TestAccountPoolDoesNotSubstituteNewAccount(t *testing.T) {
	e, admin, _ := newVaultTestEnv(t, "", true)
	type body = map[string]any
	if code, _, raw := e.doAdminCookie("POST", "/admin/api/connections", admin, body{"id": "east", "name": "East", "base_url": "https://relay.invalid/v1", "revision": 0}); code != 201 {
		t.Fatal(raw)
	}
	input := body{"name": "Team", "revision": 0, "accounts": []body{{"id": "east", "revision": 1}}}
	code, out, raw := e.doAdminCookie("POST", poolsPath, admin, input)
	if code != 200 {
		t.Fatal(raw)
	}
	// A replacement can have the same ID and initial revision.
	if _, err := e.g.Access.SQLiteStore().DB().Exec("UPDATE channels SET created_at='2021-01-01T00:00:00Z' WHERE id='east'"); err != nil {
		t.Fatal(err)
	}
	_, index, _ := e.doAdminCookie("GET", poolsPath, admin, nil)
	pool := index["pools"].([]any)[0].(body)
	if pool["missing"] != float64(1) || len(pool["account_ids"].([]any)) != 0 {
		t.Fatalf("account substituted: %v", pool)
	}
	input["revision"] = 1
	if code, _, _ := e.doAdminCookie("PUT", poolsPath+"/"+out["id"].(string), admin, input); code != 409 {
		t.Fatalf("stale selection accepted: %d", code)
	}
}

func TestAccountPoolPostgresReplicas(t *testing.T) {
	dsn := postgresTestDSN(t)
	a, b := postgresFixture(t, dsn), postgresFixture(t, dsn)
	w := httptest.NewRecorder()
	setSession(a.g, w, "alice", time.Hour)
	admin := w.Result().Cookies()[0]
	input := map[string]any{"revision": 0, "name": "Team", "accounts": []any{}}
	if code, _, raw := a.doAdminCookie("POST", poolsPath, admin, input); code != 200 {
		t.Fatalf("create: %d %s", code, raw)
	}
	w = httptest.NewRecorder()
	setSession(b.g, w, "alice", time.Hour)
	admin = w.Result().Cookies()[0]
	input["name"] = "Other"
	if code, _, raw := b.doAdminCookie("POST", poolsPath, admin, input); code != 409 {
		t.Fatalf("stale write: %d %s", code, raw)
	}
	if code, index, raw := b.doAdminCookie("GET", poolsPath, admin, nil); code != 200 || index["revision"] != float64(1) || !strings.Contains(raw, "Team") {
		t.Fatalf("read: %d %s", code, raw)
	}
}
