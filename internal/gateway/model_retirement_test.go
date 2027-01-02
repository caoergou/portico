package gateway

import (
	"net/http"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

const archivedCap = "model:managed/model-a"

func TestArchiveAndRepublishRejectsPreviousGroup(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, calls, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "account", srv.URL+"/v1", "test-for-archive", nil, nil)
	publish := func() {
		t.Helper()
		code, _, raw := e.doAdminCookie("POST", "/admin/api/connections/account/publish", admin, e.publishBody("account", []string{"model-a"}, map[string]any{"groups": []string{}}))
		if code != 200 {
			t.Fatalf("publish %d, %s", code, raw)
		}
	}
	call := func(key string, want int) {
		t.Helper()
		code, _, raw := e.do("POST", "/v1/chat/completions", key, map[string]any{"model": "model-a", "messages": []any{map[string]any{"role": "user", "content": "hi"}}})
		if code != want {
			t.Fatalf("chat got %d want %d; %s", code, want, raw)
		}
	}
	publish()
	if code, _, raw := e.doAdminCookie("PUT", "/admin/api/model-access/model-a", admin, map[string]any{"revision": 0, "groups": []string{"design"}}); code != 200 {
		t.Fatalf("group: %d, %s", code, raw)
	}
	call("kc", 200)
	if code, _, raw := e.doAdminCookie("POST", "/admin/api/channels/archive", admin, map[string]any{"routes": routeRefs(t, e, "account", "model-a")}); code != 200 {
		t.Fatalf("archive: %d, %s", code, raw)
	}
	clear := map[string]any{"revision": 1, "groups": []string{}}
	if code, _, _ := e.doAdminCookie("PUT", "/admin/api/model-access/model-a", admin, clear); code != 404 {
		t.Fatalf("removed model: %d", code)
	}
	checkDesignAccess(t, e, false)
	publish()
	before := calls.Load()
	call("kc", http.StatusForbidden)
	if calls.Load() != before {
		t.Fatal("refused request reached provider")
	}
	call("kb", http.StatusOK) // inherited from the configuration
	if code, _, _ := e.doAdminCookie("PUT", "/admin/api/model-access/model-a", admin, clear); code != 409 {
		t.Fatalf("stale policy: %d", code)
	}
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Action: "channel.archive"})
	if err != nil || len(events) != 1 || !slices.ContainsFunc(events[0].Changes, func(c access.AuditChange) bool { return c.Field == "groups" && c.From == "design" && c.To == "" }) {
		t.Fatalf("missing revoked groups: %+v, %v", events, err)
	}
}

func checkDesignAccess(t *testing.T, e *env, want bool) {
	t.Helper()
	for _, g := range e.g.Access.GroupList() {
		if g.Name == "design" {
			if slices.Contains(g.Allow, archivedCap) != want || slices.Contains(e.g.Access.ModelGroups(archivedCap).Groups, "design") != want {
				t.Errorf("group row and policy should both have access=%t: %+v", want, g)
			}
			return
		}
	}
	t.Fatal("missing design group")
}

func TestArchiveLastProviderClearsAccessAtomically(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv := newSupplierUpstream(t)
	rowAccount(t, e, admin, "first", srv.URL+"/v1")
	rowAccount(t, e, admin, "second", srv.URL+"/v2")
	if _, err := e.g.Access.SetModelGroups(archivedCap, 0, []string{"design"}); err != nil {
		t.Fatal(err)
	}
	req, err := e.g.Access.RequestAccess("carol", archivedCap, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decideAccess(e, req.ID, true, "alice", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := e.g.Access.RequestAccess("bob", archivedCap, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.g.Access.CreateScopedKey(t.Context(), "carol", "limited", access.ScopedKeyOptions{AllowedModels: []string{"model-a"}}); err != nil {
		t.Fatal(err)
	}
	remove := func(id string) error { return e.g.archiveRoutes(refsOf(t, e, id, "model-a"), e.g.defaultAuditActor()) }
	if err := remove("first"); err != nil {
		t.Fatal(err)
	}
	checkDesignAccess(t, e, true)
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec("CREATE TRIGGER reject_archive BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT,'test'); END"); err != nil {
		t.Fatal(err)
	}
	if err := remove("second"); err == nil {
		t.Fatal("archive succeeded without audit")
	}
	checkDesignAccess(t, e, true)
	if len(e.g.Access.Grants()["carol"]) != 1 || len(e.g.Access.Requests("bob", "pending")) != 1 {
		t.Fatal("partial provider removal or failed audit changed individual access")
	}
	if _, err := db.Exec("DROP TRIGGER reject_archive"); err != nil {
		t.Fatal(err)
	}
	if err := remove("second"); err != nil {
		t.Fatal(err)
	}
	checkDesignAccess(t, e, false)
	if len(e.g.Access.Grants()["carol"]) != 0 {
		t.Fatal("grant survived")
	}
	if _, err := decideAccess(e, pending.ID, true, "alice", ""); err == nil {
		t.Fatal("removed model request could still be approved")
	}
	if keys := e.g.Access.ListKeys("carol"); len(keys) != 1 || !slices.Equal(keys[0].AllowedModels, []string{"model-a"}) {
		t.Fatal("key restriction changed")
	}
}

func TestUnroutedGrantsClearedOnUpgradeAndPublication(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, _ := newVaultTestEnv(t, dir, true)
	srv, _, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "account", srv.URL+"/v1", "test-for-archive", nil, nil)
	grant := func() {
		if _, err := e.g.Access.SetModelGroups(archivedCap, e.g.Access.ModelGroups(archivedCap).Revision, []string{"design"}); err != nil {
			t.Fatal(err)
		}
	}
	grant()
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e, admin, _ = newVaultTestEnv(t, dir, true)
	checkDesignAccess(t, e, false)
	// An older writer may leave a fresh orphan even after startup.
	grant()
	if code, _, raw := e.doAdminCookie("POST", "/admin/api/connections/account/publish", admin, e.publishBody("account", []string{"model-a"}, map[string]any{"groups": []string{}})); code != 200 {
		t.Fatalf("publish %d %s", code, raw)
	}
	checkDesignAccess(t, e, false)
}

func TestArchiveConfirmsCurrentGroupLoss(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv := newSupplierUpstream(t)
	rowAccount(t, e, admin, "first", srv.URL+"/v1")
	rowAccount(t, e, admin, "second", srv.URL+"/v2")
	if _, err := e.g.Access.SetModelGroups(archivedCap, 0, []string{"design", "eng"}); err != nil {
		t.Fatal(err)
	}
	check := func(id string, groups []string, want int) {
		t.Helper()
		body := map[string]any{"routes": routeRefs(t, e, id, "model-a"), "removal_groups": groups}
		if code, _, raw := e.doAdminCookie("POST", "/admin/api/channels/archive", admin, body); code != want {
			t.Fatalf("group confirmation %d, want %d: %s", code, want, raw)
		}
	}
	check("second", []string{}, 200)
	check("first", []string{}, 409)
	code, data, raw := e.doAdminCookie("GET", "/admin/api/channels", admin, nil)
	if code != 200 {
		t.Fatalf("directory %d %s", code, raw)
	}
	preview := data["model_summaries"].(map[string]any)["model-a"].(map[string]any)["removal_groups"]
	groups, ok := preview.([]any)
	if !ok || len(groups) != 1 || groups[0] != "design" {
		t.Fatalf("confirmation should only list design, got %v", preview)
	}
	check("first", []string{"design"}, 200)
}
