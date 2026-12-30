package gateway

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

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

	dep, raw = publish("model-c", nil)
	if dep["status"] != "probe_failed" || dep["error"] == nil || probes.Load() != 2 || enabled("pub-reenable-model-c") {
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
	conn, _ := e.g.findConnection("pub-proto")
	for i := range conn.Deployments {
		if conn.Deployments[i].ID == "z-msg" {
			conn.Deployments[i].Enabled = true
		}
	}
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatalf("enable z-msg: %v", err)
	}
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
