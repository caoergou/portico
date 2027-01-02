package gateway

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func viewDeployment(t *testing.T, connection any, id any) map[string]any {
	t.Helper()
	view, _ := connection.(map[string]any)
	deps, _ := view["deployments"].([]any)
	for _, item := range deps {
		dep, _ := item.(map[string]any)
		if dep["id"] == id {
			return dep
		}
	}
	t.Fatalf("deployment %v missing from %v", id, deps)
	return nil
}

func publishedDeployment(t *testing.T, data map[string]any, raw string) map[string]any {
	t.Helper()
	results, _ := data["results"].([]any)
	if len(results) != 1 {
		t.Fatalf("want one result: %s", raw)
	}
	result, _ := results[0].(map[string]any)
	deps, _ := result["deployments"].([]any)
	if len(deps) != 1 {
		t.Fatalf("existing deployment was recreated: %s", raw)
	}
	dep, _ := deps[0].(map[string]any)
	return dep
}

func TestPublishReenablesDisabledDeployments(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, probes, _ := publishTestUpstream(t, map[string]bool{"model-c": true})
	createSyncTestConnection(t, e, admin, "pub-reenable", srv.URL+"/v1", "test-r5e2-8n17-4", nil, []string{"model-a", "model-b", "model-c"})
	setEnabled := func(id string, enabled bool) {
		t.Helper()
		conn, _ := e.g.findConnection("pub-reenable")
		for i := range conn.Deployments {
			if conn.Deployments[i].ID == id {
				conn.Deployments[i].Enabled = enabled
			}
		}
		if _, err := e.g.saveConnection(conn, false); err != nil {
			t.Fatalf("set %s enabled=%v: %v", id, enabled, err)
		}
	}
	// A route that was enabled before and then turned off is re-enabled.
	setEnabled("pub-reenable-model-a", true)
	setEnabled("pub-reenable-model-a", false)
	publish := func(model string, extra map[string]any) (map[string]any, string) {
		t.Helper()
		code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-reenable/publish", admin, e.publishBody("pub-reenable", []string{model}, extra))
		if code != http.StatusOK {
			t.Fatalf("publish %s: %d %s", model, code, raw)
		}
		return publishedDeployment(t, data, raw), raw
	}
	enabled := func(id string) bool {
		conn, _ := e.g.findConnection("pub-reenable")
		for _, d := range conn.Deployments {
			if d.ID == id {
				return d.Enabled
			}
		}
		t.Fatalf("deployment %s missing", id)
		return false
	}

	revisions := func() (uint64, uint64) {
		conn, _ := e.g.findConnection("pub-reenable")
		for _, d := range conn.Deployments {
			if d.ID == "pub-reenable-model-a" {
				return conn.Revision, d.Revision
			}
		}
		t.Fatal("deployment pub-reenable-model-a missing")
		return 0, 0
	}
	publishAudits := func() int {
		events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
			TargetID: "pub-reenable", Action: "connection.publish", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 20,
		})
		if err != nil {
			t.Fatal(err)
		}
		return len(events)
	}
	connBefore, depBefore := revisions()

	dep, raw := publish("model-a", nil)
	if dep["status"] != "reenabled" || dep["request_id"] == nil || probes.Load() != 1 || !enabled("pub-reenable-model-a") {
		t.Fatalf("disabled deployment was not probed and enabled: probes=%d %s", probes.Load(), raw)
	}
	// Re-enabling is one configuration write: one revision step, one audit record.
	if connAfter, depAfter := revisions(); connAfter != connBefore+1 || depAfter != depBefore+1 {
		t.Fatalf("re-enable revisions: connection %d->%d, deployment %d->%d", connBefore, connAfter, depBefore, depAfter)
	}
	if n := publishAudits(); n != 1 {
		t.Fatalf("re-enable left %d connection.publish audit records, want 1", n)
	}
	connBefore, depBefore = revisions()
	dep, raw = publish("model-a", nil)
	if dep["status"] != "existing" || probes.Load() != 1 {
		t.Fatalf("an enabled deployment must be reported as already enabled without a probe: probes=%d %s", probes.Load(), raw)
	}
	if connAfter, depAfter := revisions(); connAfter != connBefore || depAfter != depBefore || publishAudits() != 1 {
		t.Fatalf("publishing an enabled deployment wrote configuration: connection %d->%d, deployment %d->%d", connBefore, connAfter, depBefore, depAfter)
	}

	dep, raw = publish("model-b", map[string]any{"probe": false})
	if dep["status"] != "disabled" || probes.Load() != 1 || enabled("pub-reenable-model-b") {
		t.Fatalf("probe=false must leave the deployment disabled and say so: probes=%d %s", probes.Load(), raw)
	}
	// A route that has never been enabled is enabled for the first time, not re-enabled.
	dep, raw = publish("model-b", nil)
	if dep["status"] != "enabled" || probes.Load() != 2 || !enabled("pub-reenable-model-b") {
		t.Fatalf("never-enabled deployment must be reported as enabled: probes=%d %s", probes.Load(), raw)
	}

	dep, raw = publish("model-c", nil)
	if dep["status"] != "probe_failed" || dep["error"] == nil || probes.Load() != 3 || enabled("pub-reenable-model-c") {
		t.Fatalf("failed probe must keep the deployment disabled: probes=%d %s", probes.Load(), raw)
	}
}

// The protocols named in a selection limit which disabled deployments are
// re-enabled. The test upstream only answers Chat probes, so probing a
// Messages deployment fails the test.
func TestPublishReenableHonorsSelectedProtocols(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, probes, _ := publishTestUpstream(t, nil)
	deployment := func(id, model, protocol string, enabled bool) map[string]any {
		d := map[string]any{"id": id, "name": id, "protocol": protocol, "public_model": model, "upstream_model": model, "enabled": enabled}
		if protocol == "anthropic" {
			d["base_path"] = "/anthropic"
		}
		return d
	}
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, map[string]any{
		"id": "pub-proto", "name": "Sync pub-proto", "base_url": srv.URL + "/v1", "provider": "custom-relay",
		"proxy": "direct", "api_key": "test-p7q2-4k81-3",
		"deployments": []map[string]any{
			deployment("x-chat", "model-x", "openai-chat", false),
			deployment("y-msg", "model-y", "anthropic", false),
			deployment("z-chat", "model-z", "openai-chat", false),
			deployment("z-msg", "model-z", "anthropic", false),
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("create connection: %d %s", code, raw)
	}
	setEnabled := func(enabled bool, ids ...string) {
		t.Helper()
		conn, _ := e.g.findConnection("pub-proto")
		for i := range conn.Deployments {
			if slices.Contains(ids, conn.Deployments[i].ID) {
				conn.Deployments[i].Enabled = enabled
			}
		}
		if _, err := e.g.saveConnection(conn, false); err != nil {
			t.Fatalf("set %v enabled=%v: %v", ids, enabled, err)
		}
	}
	setEnabled(true, "z-msg")
	// x-chat and z-chat were enabled before and turned off, so they are re-enabled.
	setEnabled(true, "x-chat", "z-chat")
	setEnabled(false, "x-chat", "z-chat")
	publish := func(selection map[string]any) map[string]map[string]any {
		t.Helper()
		code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-proto/publish", admin, e.publishBody("pub-proto", []any{selection}, nil))
		if code != http.StatusOK {
			t.Fatalf("publish %v: %d %s", selection, code, raw)
		}
		results, _ := data["results"].([]any)
		if len(results) != 1 {
			t.Fatalf("want one result: %s", raw)
		}
		result, _ := results[0].(map[string]any)
		deps, _ := result["deployments"].([]any)
		byID := map[string]map[string]any{}
		for _, d := range deps {
			dep, _ := d.(map[string]any)
			id, _ := dep["id"].(string)
			byID[id] = dep
		}
		return byID
	}
	enabled := func(id string) bool {
		conn, _ := e.g.findConnection("pub-proto")
		for _, d := range conn.Deployments {
			if d.ID == id {
				return d.Enabled
			}
		}
		t.Fatalf("deployment %s missing", id)
		return false
	}

	// The named protocol matches the disabled deployment: it is re-enabled.
	deps := publish(map[string]any{"upstream_model": "model-x", "protocols": []string{"openai-chat"}})
	if len(deps) != 1 || deps["x-chat"]["status"] != "reenabled" || !enabled("x-chat") || probes.Load() != 1 {
		t.Fatalf("named protocol did not re-enable its deployment: probes=%d %v", probes.Load(), deps)
	}

	// The named protocol misses the disabled deployment: it stays disabled and
	// the Chat route is created instead.
	deps = publish(map[string]any{"upstream_model": "model-y", "protocols": []string{"openai-chat"}})
	if len(deps) != 2 || deps["y-msg"]["status"] != "disabled" || enabled("y-msg") || probes.Load() != 2 {
		t.Fatalf("a deployment of another protocol was touched: probes=%d %v", probes.Load(), deps)
	}
	for id, dep := range deps {
		if id != "y-msg" && dep["status"] != "enabled" {
			t.Fatalf("the missing Chat route was not created and enabled: %v", deps)
		}
	}

	// One deployment of the model enabled, one disabled: only the disabled one
	// is probed and enabled; the enabled one is left as is.
	deps = publish(map[string]any{"upstream_model": "model-z"})
	if len(deps) != 2 || deps["z-chat"]["status"] != "reenabled" || deps["z-msg"]["status"] != "existing" ||
		!enabled("z-chat") || !enabled("z-msg") || probes.Load() != 3 {
		t.Fatalf("mixed deployments: probes=%d %v", probes.Load(), deps)
	}
}

// A route that never carried traffic stays distinguishable from one that was
// enabled and then disabled: ever_enabled is false after a failed first test
// and stays true once the route was enabled, including after disabling it.
func TestConnectionEverEnabledTracksFirstEnable(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	var fail atomic.Bool
	fail.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"upstream-marker-sentence"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	createSyncTestConnection(t, e, admin, "pub-history", srv.URL+"/v1", "test-e4h1-9k23-7", nil, nil)

	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-history/publish", admin,
		e.publishBody("pub-history", []string{"model-a"}, nil))
	if code != http.StatusOK {
		t.Fatalf("first publish: %d %s", code, raw)
	}
	dep := publishedDeployment(t, data, raw)
	if dep["status"] != "probe_failed" {
		t.Fatalf("first test must fail: %s", raw)
	}
	route := viewDeployment(t, data["connection"], dep["id"])
	if route["enabled"] != false || route["ever_enabled"] != false {
		t.Fatalf("never-enabled route after a failed test: %v", route)
	}

	save := func(enabled bool) map[string]any {
		t.Helper()
		conn, _ := e.g.findConnection("pub-history")
		deps := make([]map[string]any, 0, len(conn.Deployments))
		for _, d := range conn.Deployments {
			deps = append(deps, map[string]any{
				"id": d.ID, "name": d.Name, "protocol": d.Protocol, "public_model": d.PublicModel,
				"upstream_model": d.UpstreamModel, "enabled": enabled, "priority": d.Priority, "revision": d.Revision,
			})
		}
		code, view, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/pub-history", admin, map[string]any{
			"id": "pub-history", "name": conn.Name, "base_url": conn.BaseURL, "provider": "custom-relay",
			"proxy": "direct", "revision": conn.Revision, "default_groups": []string{}, "deployments": deps,
		})
		if code != http.StatusOK {
			t.Fatalf("save enabled=%v: %d %s", enabled, code, raw)
		}
		return viewDeployment(t, view, dep["id"])
	}

	// Retest after the failed first test passes and enables the route.
	fail.Store(false)
	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels/"+route["id"].(string)+"/probe", admin, map[string]any{}); code != http.StatusOK {
		t.Fatalf("retest probe: %d %s", code, raw)
	}
	first := save(true)
	if first["enabled"] != true || first["ever_enabled"] != true {
		t.Fatalf("first enable must record history: %v", first)
	}

	// Turning the route off keeps the history, so a later pass is a re-enable.
	disabled := save(false)
	if disabled["enabled"] != false || disabled["ever_enabled"] != true {
		t.Fatalf("disabled route lost its history: %v", disabled)
	}
	records, err := e.g.Access.SQLiteStore().ListChannels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	persisted := false
	for _, rec := range records {
		if rec.ID != "pub-history" {
			continue
		}
		for _, d := range rec.Deployments {
			if d.ID == dep["id"] && d.EverEnabled && !d.Enabled {
				persisted = true
			}
		}
	}
	if !persisted {
		t.Fatalf("ever_enabled was not persisted after disabling the route")
	}

	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels/"+route["id"].(string)+"/probe", admin, map[string]any{}); code != http.StatusOK {
		t.Fatalf("second retest probe: %d %s", code, raw)
	}
	again := save(true)
	if again["enabled"] != true || again["ever_enabled"] != true {
		t.Fatalf("re-enable lost its history: %v", again)
	}
}
