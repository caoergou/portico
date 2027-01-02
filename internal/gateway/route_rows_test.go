package gateway

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// rowAccount saves an account whose model-a is served in two API formats and
// whose model-b in one. All routes end up enabled.
func rowAccount(t *testing.T, e *env, admin *http.Cookie, id, base string) {
	t.Helper()
	dep := func(suffix, protocol, model string) map[string]any {
		return map[string]any{"id": id + "-" + suffix, "name": model, "protocol": protocol,
			"public_model": model, "upstream_model": model, "enabled": false}
	}
	deps := []map[string]any{dep("a-chat", "openai-chat", "model-a"), dep("a-resp", "openai-responses", "model-a"), dep("b-chat", "openai-chat", "model-b")}
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, map[string]any{
		"id": id, "name": "Rows " + id, "base_url": base, "provider": "custom-relay", "proxy": "direct",
		"api_key": "test-r0w5-" + id, "deployments": deps,
	})
	if code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", id, code, raw)
	}
	conn, _ := e.g.findConnection(id)
	for i := range deps {
		deps[i]["enabled"], deps[i]["revision"] = true, conn.Deployments[i].Revision
	}
	code, _, raw = e.doAdminCookie(http.MethodPut, "/admin/api/connections/"+id, admin, map[string]any{
		"id": id, "name": "Rows " + id, "base_url": base, "provider": "custom-relay", "proxy": "direct",
		"revision": conn.Revision, "deployments": deps, "default_groups": []string{},
	})
	if code != http.StatusOK {
		t.Fatalf("enable %s: %d %s", id, code, raw)
	}
}

func routeRefs(t *testing.T, e *env, conn, model string) []map[string]any {
	t.Helper()
	c, ok := e.g.findConnection(conn)
	if !ok {
		t.Fatalf("account %s missing", conn)
	}
	var refs []map[string]any
	for _, d := range c.Deployments {
		if d.archivedAt == nil && d.PublicModel == model {
			refs = append(refs, map[string]any{"id": d.ID, "revision": d.Revision})
		}
	}
	return refs
}

func auditCount(t *testing.T, e *env, action string) int {
	t.Helper()
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: action,
		From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	return len(events)
}

func liveModels(g *Gateway) []string {
	var out []string
	for _, row := range g.channels.snapshot() {
		out = append(out, row.ID)
	}
	return out
}

func TestRemovingAProviderRowArchivesItsRoutes(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, _ := newVaultTestEnv(t, dir, true)
	srv, _, _ := publishTestUpstream(t, nil)
	rowAccount(t, e, admin, "rows", srv.URL+"/v1")
	const path = "/admin/api/channels/archive"

	// Two API formats of one provider and model form one row.
	refs := routeRefs(t, e, "rows", "model-a")
	if len(refs) != 2 {
		t.Fatalf("want both formats of model-a, got %v", refs)
	}
	// A write that names only part of the row, or an old revision, changes nothing.
	stale := []map[string]any{refs[0], {"id": refs[1]["id"], "revision": refs[1]["revision"].(uint64) - 1}}
	for _, body := range [][]map[string]any{refs[:1], stale} {
		if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"routes": body}); code != http.StatusConflict {
			t.Fatalf("partial or stale removal: %d %s", code, raw)
		}
	}
	if n := auditCount(t, e, "channel.archive"); n != 0 {
		t.Fatalf("refused writes left %d audit records", n)
	}
	before, _ := e.g.findConnection("rows")

	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"routes": refs}); code != http.StatusOK {
		t.Fatalf("remove: %d %s", code, raw)
	}
	if n := auditCount(t, e, "channel.archive"); n != 1 {
		t.Fatalf("removal left %d audit records, want 1", n)
	}
	after, _ := e.g.findConnection("rows")
	if after.Revision != before.Revision+1 {
		t.Fatalf("account revision %d -> %d", before.Revision, after.Revision)
	}
	check := func(g *Gateway) {
		t.Helper()
		if live := liveModels(g); !slices.Equal(live, []string{"rows-b-chat"}) {
			t.Fatalf("removed routes still routable: %v", live)
		}
		conn, _ := g.findConnection("rows")
		archived := 0
		for _, d := range conn.Deployments {
			if d.archivedAt != nil {
				archived++
				if d.Enabled {
					t.Fatalf("removed route %s stays enabled", d.ID)
				}
			}
		}
		// Past requests still resolve to their account.
		if archived != 2 || g.deploymentToConnectionMap()["rows-a-chat"] != "rows" {
			t.Fatalf("history lost: archived=%d", archived)
		}
	}
	check(e.g)
	_, data, raw := e.doAdminCookie(http.MethodGet, "/admin/api/connections", admin, nil)
	if conns := data["connections"].([]any); len(conns[0].(map[string]any)["deployments"].([]any)) != 1 {
		t.Fatalf("removed routes are listed: %s", raw)
	}
	// Removing again is refused: the row no longer exists.
	if code, _, _ := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"routes": refs}); code != http.StatusConflict {
		t.Fatalf("second removal: %d", code)
	}

	// An ordinary account edit neither lists nor revives removed routes.
	conn, _ := e.g.findConnection("rows")
	live := routeRefs(t, e, "rows", "model-b")
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/rows", admin, map[string]any{
		"id": "rows", "name": "Renamed", "base_url": srv.URL + "/v1", "provider": "custom-relay", "proxy": "direct",
		"revision": conn.Revision, "default_groups": []string{}, "deployments": []map[string]any{{
			"id": "rows-b-chat", "name": "model-b", "protocol": "openai-chat", "public_model": "model-b",
			"upstream_model": "model-b", "enabled": true, "revision": live[0]["revision"]}},
	})
	if code != http.StatusOK {
		t.Fatalf("edit after removal: %d %s", code, raw)
	}
	check(e.g)
	// A removed route's ID cannot be reused.
	code, _, _ = e.doAdminCookie(http.MethodPost, "/admin/api/channels", admin, map[string]any{
		"id": "rows-a-chat", "name": "again", "protocol": "openai-chat", "base_url": "https://other.invalid/v1",
		"public_model": "other", "upstream_model": "other"})
	if code != http.StatusConflict {
		t.Fatalf("reused removed ID: %d", code)
	}

	// The same model can be published again from the provider's directory.
	code, data, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/rows/publish", admin, e.publishBody("rows", []string{"model-a"}, nil))
	if code != http.StatusOK {
		t.Fatalf("publish again: %d %s", code, raw)
	}
	dep := publishedDeployment(t, data, raw)
	if dep["status"] != "enabled" || slices.Contains([]any{"rows-a-chat", "rows-a-resp"}, dep["id"]) {
		t.Fatalf("publish again: %s", raw)
	}

	// A restart keeps the result.
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, _, _ := newVaultTestEnv(t, dir, true)
	if live := liveModels(restarted.g); len(live) != 2 || slices.Contains(live, "rows-a-chat") || slices.Contains(live, "rows-a-resp") {
		t.Fatalf("after restart: %v", live)
	}
	conn, _ = restarted.g.findConnection("rows")
	archived := 0
	for _, d := range conn.Deployments {
		if d.archivedAt != nil {
			archived++
		}
	}
	if archived != 2 {
		t.Fatalf("after restart %d removed routes, want 2", archived)
	}
}

func TestProviderOrderAppliesToEveryRouteOfTheRow(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, _, _ := publishTestUpstream(t, nil)
	rowAccount(t, e, admin, "first", srv.URL+"/v1")
	rowAccount(t, e, admin, "second", srv.URL+"/v2")
	const path = "/admin/api/channels/order"
	plan := func(first, second int) []map[string]any {
		var out []map[string]any
		for _, r := range routeRefs(t, e, "first", "model-a") {
			r["priority"] = first
			out = append(out, r)
		}
		for _, r := range routeRefs(t, e, "second", "model-a") {
			r["priority"] = second
			out = append(out, r)
		}
		return out
	}
	// Every route of the model must be named, at its current revision.
	if code, _, _ := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"model": "model-a", "routes": plan(0, 1)[:3]}); code != http.StatusConflict {
		t.Fatalf("incomplete order: %d", code)
	}
	stale := plan(0, 1)
	stale[0]["revision"] = stale[0]["revision"].(uint64) + 5
	if code, _, _ := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"model": "model-a", "routes": stale}); code != http.StatusConflict {
		t.Fatalf("stale order: %d", code)
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"model": "model-a", "routes": plan(0, 1)}); code != http.StatusOK {
		t.Fatalf("order: %d %s", code, raw)
	}
	if n := auditCount(t, e, "model.order.update"); n != 1 {
		t.Fatalf("order left %d audit records, want 1", n)
	}
	got := map[string]int32{}
	for _, row := range e.g.channels.snapshot() {
		if row.PublicModel == "model-a" {
			got[row.ConnectionID+"/"+row.Protocol] = row.Priority
		}
	}
	want := map[string]int32{"first/openai-chat": 0, "first/openai-responses": 0, "second/openai-chat": 1, "second/openai-responses": 1}
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("priorities %v, want %v", got, want)
		}
	}
	// Model-b keeps its order; an unchanged plan writes nothing.
	if code, _, _ := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"model": "model-a", "routes": plan(0, 1)}); code != http.StatusOK {
		t.Fatalf("repeat: %d", code)
	}
	if n := auditCount(t, e, "model.order.update"); n != 1 {
		t.Fatalf("an unchanged order wrote an audit record")
	}
}
