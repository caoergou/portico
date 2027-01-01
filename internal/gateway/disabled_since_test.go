package gateway

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func dsAt(t time.Time) *time.Time { return &t }

func dsCheckDisabledAt(t *testing.T, label string, obj map[string]any, want *time.Time) {
	t.Helper()
	raw, ok := obj["disabled_at"]
	if want == nil {
		if ok {
			t.Errorf("%s: disabled_at = %v, want absent", label, raw)
		}
		return
	}
	text, ok := raw.(string)
	if !ok {
		t.Errorf("%s: disabled_at = %#v, want %s", label, raw, want.Format(time.RFC3339Nano))
		return
	}
	got, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || !got.Equal(*want) {
		t.Errorf("%s: disabled_at = %q (%v), want %s", label, text, err, want.Format(time.RFC3339Nano))
	}
}

func dsFlowBody(t *testing.T, e *env, admin *http.Cookie) map[string]any {
	t.Helper()
	code, body, raw := e.doAdminCookie(http.MethodGet, "/admin/api/stats/flows", admin, nil)
	if code != http.StatusOK {
		t.Fatalf("GET flows: %d %s", code, raw)
	}
	return body
}

func dsAlert(body map[string]any, connection, model string) map[string]any {
	alerts, _ := body["alerts"].([]any)
	for _, item := range alerts {
		alert, _ := item.(map[string]any)
		if alert["connection"] == connection && alert["model"] == model {
			return alert
		}
	}
	return nil
}

func dsProvider(t *testing.T, body map[string]any, connection string) map[string]any {
	t.Helper()
	verdict, _ := body["health_verdict"].(map[string]any)
	providers, _ := verdict["providers"].([]any)
	for _, item := range providers {
		provider, _ := item.(map[string]any)
		if provider["connection"] == connection {
			return provider
		}
	}
	t.Fatalf("provider %s missing from health_verdict: %v", connection, verdict)
	return nil
}

func dsPutEnabled(t *testing.T, e *env, admin *http.Cookie, connID, depID string, enabled bool) map[string]any {
	t.Helper()
	conn := mustConnection(t, e, connID)
	deps := make([]map[string]any, 0, len(conn.Deployments))
	for _, d := range conn.Deployments {
		dep := map[string]any{
			"id": d.ID, "name": d.Name, "protocol": d.Protocol, "public_model": d.PublicModel,
			"upstream_model": d.UpstreamModel, "priority": d.Priority, "revision": d.Revision, "enabled": d.Enabled,
		}
		if d.ID == depID {
			dep["enabled"] = enabled
		}
		deps = append(deps, dep)
	}
	code, view, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/"+connID, admin, map[string]any{
		"id": conn.ID, "name": conn.Name, "base_url": conn.BaseURL, "provider": derefStr(conn.ProviderID),
		"proxy": conn.Proxy, "revision": conn.Revision, "default_groups": []string{}, "deployments": deps,
	})
	if code != http.StatusOK {
		t.Fatalf("PUT connections/%s enabled=%v: %d %s", connID, enabled, code, raw)
	}
	return view
}

func TestRoutesDisabledSince(t *testing.T) {
	t1 := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(2 * time.Hour)
	t3 := t1.Add(4 * time.Hour)
	route := func(enabled, ever bool, at *time.Time) reachRoute {
		return reachRoute{Enabled: enabled, everEnabled: ever, DisabledAt: at}
	}
	equal := func(name string, got *time.Time, want *time.Time) {
		t.Helper()
		if want == nil {
			if got != nil {
				t.Errorf("%s = %v, want nil", name, got)
			}
			return
		}
		if got == nil || !got.Equal(*want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	equal("latest ever-enabled", routesDisabledSince([]reachRoute{route(false, true, &t1), route(false, true, &t2)}), &t2)
	equal("new never-enabled route ignored", routesDisabledSince([]reachRoute{route(false, true, &t1), route(false, true, &t2), route(false, false, &t3)}), &t2)
	equal("legacy unknown beside a dated route", routesDisabledSince([]reachRoute{route(false, true, nil), route(false, true, &t2)}), &t2)
	equal("only legacy ever-enabled", routesDisabledSince([]reachRoute{route(false, true, nil)}), nil)
	equal("all never-enabled uses the oldest", routesDisabledSince([]reachRoute{route(false, false, &t2), route(false, false, &t1)}), &t1)
	equal("never-enabled missing one time", routesDisabledSince([]reachRoute{route(false, false, nil), route(false, false, &t1)}), nil)
	equal("one route still on", routesDisabledSince([]reachRoute{route(true, true, nil), route(false, true, &t1)}), nil)
	equal("empty", routesDisabledSince(nil), nil)
}

func TestDisabledRouteSinceWhenRequest(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, _ := newVaultTestEnv(t, dir, true)
	t1 := time.Date(2026, 12, 31, 17, 20, 0, 0, time.UTC)
	t2, t3, t4 := t1.Add(time.Hour), t1.Add(2*time.Hour), t1.Add(3*time.Hour)
	clock := t1
	e.g.SetRouterClock(func() time.Time { return clock })

	code, created, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, map[string]any{
		"id": "off-conn", "name": "Off Conn", "provider": "custom-relay", "base_url": "https://relay.example.test/v1",
		"proxy": "direct", "api_key": "test-disabled-at-key",
		"deployments": []map[string]any{{
			"id": "off-dep", "name": "Model A", "protocol": "openai-chat", "public_model": "model-a",
			"upstream_model": "model-a", "enabled": false, "disabled_at": "2000-01-01T00:00:00Z",
		}},
	})
	if code != http.StatusCreated {
		t.Fatalf("create connection: %d %s", code, raw)
	}
	view := viewDeployment(t, created, "off-dep")
	dsCheckDisabledAt(t, "created route", view, &t1)

	records, err := e.g.Access.SQLiteStore().ListChannels(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var record *access.DeploymentRecord
	for i := range records {
		if records[i].ID != "off-conn" {
			continue
		}
		for j := range records[i].Deployments {
			if records[i].Deployments[j].ID == "off-dep" {
				record = &records[i].Deployments[j]
			}
		}
	}
	if record == nil || record.DisabledAt == nil || !record.DisabledAt.Equal(t1) || record.EverEnabled {
		t.Fatalf("persisted created-off route: %+v", record)
	}

	body := dsFlowBody(t, e, admin)
	alert := dsAlert(body, "off-conn", "model-a")
	if alert == nil || alert["state"] != "disabled" {
		t.Fatalf("missing disabled alert: %v", body["alerts"])
	}
	dsCheckDisabledAt(t, "disabled alert", alert, &t1)
	provider := dsProvider(t, body, "off-conn")
	if provider["state"] != "disabled" {
		t.Fatalf("provider state = %v, want disabled", provider["state"])
	}
	dsCheckDisabledAt(t, "disabled provider", provider, &t1)
	// System health reads the same alert and verdict from the request events endpoint.
	code, events, raw := e.doAdminCookie(http.MethodGet, "/admin/api/stats/events", admin, nil)
	if code != http.StatusOK {
		t.Fatalf("GET events: %d %s", code, raw)
	}
	dsCheckDisabledAt(t, "events alert", dsAlert(events, "off-conn", "model-a"), &t1)
	dsCheckDisabledAt(t, "events provider", dsProvider(t, events, "off-conn"), &t1)
	code, directory, raw := e.doAdminCookie(http.MethodGet, "/admin/api/channels", admin, nil)
	if code != http.StatusOK {
		t.Fatalf("GET channels: %d %s", code, raw)
	}
	dsCheckDisabledAt(t, "channels provider", dsProvider(t, directory, "off-conn"), &t1)

	// Editing another field of a route that stays off keeps its time.
	clock = t2
	conn := mustConnection(t, e, "off-conn")
	conn.Deployments[0].Name = "Renamed"
	saved, err := e.g.saveConnection(conn, false)
	if err != nil {
		t.Fatalf("save unrelated edit: %v", err)
	}
	if saved.Deployments[0].DisabledAt == nil || !saved.Deployments[0].DisabledAt.Equal(t1) {
		t.Fatalf("disabled_at changed by an unrelated edit: %v", saved.Deployments[0].DisabledAt)
	}

	// Enabling clears the time and the disabled alert and verdict.
	clock = t3
	enabled := dsPutEnabled(t, e, admin, "off-conn", "off-dep", true)
	dsCheckDisabledAt(t, "enabled route", viewDeployment(t, enabled, "off-dep"), nil)
	body = dsFlowBody(t, e, admin)
	if alert := dsAlert(body, "off-conn", "model-a"); alert != nil {
		t.Fatalf("alert after enabling: %v", alert)
	}
	provider = dsProvider(t, body, "off-conn")
	if provider["state"] == "disabled" {
		t.Fatalf("provider stayed disabled after enabling: %v", provider)
	}
	dsCheckDisabledAt(t, "provider after enabling", provider, nil)

	// Turning it off again records the new time, and a restart reads it back.
	clock = t4
	disabled := dsPutEnabled(t, e, admin, "off-conn", "off-dep", false)
	dsCheckDisabledAt(t, "disabled again", viewDeployment(t, disabled, "off-dep"), &t4)
	body = dsFlowBody(t, e, admin)
	dsCheckDisabledAt(t, "alert after disabling again", dsAlert(body, "off-conn", "model-a"), &t4)
	dsCheckDisabledAt(t, "provider after disabling again", dsProvider(t, body, "off-conn"), &t4)

	if err := e.g.Access.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}
	restarted, admin2, _ := newVaultTestEnv(t, dir, true)
	restarted.g.SetRouterClock(func() time.Time { return clock })
	body = dsFlowBody(t, restarted, admin2)
	dsCheckDisabledAt(t, "alert after restart", dsAlert(body, "off-conn", "model-a"), &t4)
	dsCheckDisabledAt(t, "provider after restart", dsProvider(t, body, "off-conn"), &t4)
}

func TestProviderDisabledAtTracksLastModelAndIgnoresNewOffRoute(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	t0 := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	t1, t2, t3, t4, t5 := t0.Add(time.Hour), t0.Add(2*time.Hour), t0.Add(3*time.Hour), t0.Add(4*time.Hour), t0.Add(5*time.Hour)
	clock := t0
	e.g.SetRouterClock(func() time.Time { return clock })
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")

	clock = t1
	if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-a"), false, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	for _, d := range liveDeployments(t, e, "rows", "model-a") {
		if d.Enabled || d.DisabledAt == nil || !d.DisabledAt.Equal(t1) || !d.EverEnabled {
			t.Fatalf("model-a route after supplier off: %+v", d)
		}
	}
	body := dsFlowBody(t, e, admin)
	if got := dsProvider(t, body, "rows"); got["state"] == "disabled" {
		t.Fatalf("provider disabled while model-b is still on: %v", got)
	}
	dsCheckDisabledAt(t, "model-a alert while model-b is on", dsAlert(body, "rows", "model-a"), &t1)

	clock = t2
	if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-b"), false, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	body = dsFlowBody(t, e, admin)
	provider := dsProvider(t, body, "rows")
	if provider["state"] != "disabled" {
		t.Fatalf("provider state = %v, want disabled", provider["state"])
	}
	dsCheckDisabledAt(t, "provider after last model off", provider, &t2)
	dsCheckDisabledAt(t, "model-a alert after all off", dsAlert(body, "rows", "model-a"), &t1)
	dsCheckDisabledAt(t, "model-b alert after all off", dsAlert(body, "rows", "model-b"), &t2)

	// A route created off later does not move the provider's all-off time.
	clock = t3
	conn := mustConnection(t, e, "rows")
	conn.Deployments = append(conn.Deployments, Deployment{
		ID: "rows-c", Name: "model-c", Protocol: "openai-chat", PublicModel: "model-c", UpstreamModel: "model-c", Enabled: false,
	})
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatalf("add never-enabled route: %v", err)
	}
	body = dsFlowBody(t, e, admin)
	dsCheckDisabledAt(t, "provider after new off route", dsProvider(t, body, "rows"), &t2)
	dsCheckDisabledAt(t, "model-c alert", dsAlert(body, "rows", "model-c"), &t3)

	// Enabling model-a clears its time and leaves the provider on; model-b keeps its earlier time.
	clock = t4
	if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-a"), true, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	for _, d := range liveDeployments(t, e, "rows", "model-a") {
		if !d.Enabled || d.DisabledAt != nil {
			t.Fatalf("model-a route after supplier on: %+v", d)
		}
	}
	body = dsFlowBody(t, e, admin)
	provider = dsProvider(t, body, "rows")
	if provider["state"] == "disabled" {
		t.Fatalf("provider stayed disabled after enabling model-a: %v", provider)
	}
	dsCheckDisabledAt(t, "provider after enabling model-a", provider, nil)
	if alert := dsAlert(body, "rows", "model-a"); alert != nil {
		t.Fatalf("model-a alert after enabling: %v", alert)
	}
	dsCheckDisabledAt(t, "model-b alert after enabling model-a", dsAlert(body, "rows", "model-b"), &t2)

	clock = t5
	if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-a"), false, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	body = dsFlowBody(t, e, admin)
	dsCheckDisabledAt(t, "provider after disabling model-a again", dsProvider(t, body, "rows"), &t5)
	dsCheckDisabledAt(t, "model-a alert after disabling again", dsAlert(body, "rows", "model-a"), &t5)
}

func dsPublished(t *testing.T, data map[string]any, upstream string) (status, id string) {
	t.Helper()
	results, _ := data["results"].([]any)
	for _, item := range results {
		result, _ := item.(map[string]any)
		if result["upstream_model"] != upstream {
			continue
		}
		deps, _ := result["deployments"].([]any)
		if len(deps) == 0 {
			t.Fatalf("no deployment for %s: %v", upstream, result)
		}
		dep, _ := deps[0].(map[string]any)
		status, _ = dep["status"].(string)
		id, _ = dep["id"].(string)
		return status, id
	}
	t.Fatalf("no publish result for %s: %v", upstream, results)
	return "", ""
}

func TestPublishDisabledAtStagesAndClears(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	t0 := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	t1, t2 := t0.Add(time.Hour), t0.Add(2*time.Hour)
	clock := t0
	e.g.SetRouterClock(func() time.Time { return clock })
	srv, _, _ := publishTestUpstream(t, map[string]bool{"model-b": true})
	createSyncTestConnection(t, e, admin, "pub-off", srv.URL+"/v1", "test-disabled-at-publish", nil, nil)

	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-off/publish", admin,
		e.publishBody("pub-off", []string{"model-a", "model-b"}, nil))
	if code != http.StatusOK {
		t.Fatalf("publish: %d %s", code, raw)
	}
	if status, id := dsPublished(t, data, "model-a"); status != "enabled" {
		t.Fatalf("model-a status = %q: %s", status, raw)
	} else {
		dsCheckDisabledAt(t, "enabled publish route", viewDeployment(t, data["connection"], id), nil)
	}
	if status, id := dsPublished(t, data, "model-b"); status != "probe_failed" {
		t.Fatalf("model-b status = %q: %s", status, raw)
	} else {
		dsCheckDisabledAt(t, "failed probe route", viewDeployment(t, data["connection"], id), &t0)
	}

	clock = t1
	code, data, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-off/publish", admin,
		e.publishBody("pub-off", []string{"model-c"}, map[string]any{"probe": false}))
	if code != http.StatusOK {
		t.Fatalf("stage: %d %s", code, raw)
	}
	statusC, idC := dsPublished(t, data, "model-c")
	if statusC != "staged" {
		t.Fatalf("model-c status = %q: %s", statusC, raw)
	}
	dsCheckDisabledAt(t, "staged route", viewDeployment(t, data["connection"], idC), &t1)

	clock = t2
	code, data, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-off/publish", admin,
		e.publishBody("pub-off", []string{"model-c"}, nil))
	if code != http.StatusOK {
		t.Fatalf("retest: %d %s", code, raw)
	}
	if status, id := dsPublished(t, data, "model-c"); status != "enabled" {
		t.Fatalf("model-c retest status = %q: %s", status, raw)
	} else {
		dsCheckDisabledAt(t, "retested route", viewDeployment(t, data["connection"], id), nil)
	}
}

func TestLegacyChannelDisabledAt(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "test-upstream-only")
	e := setup(t)
	t1 := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	t2, t3, t4 := t1.Add(time.Hour), t1.Add(2*time.Hour), t1.Add(3*time.Hour)
	clock := t1
	e.g.SetRouterClock(func() time.Time { return clock })
	c := testChannel("https://provider.example")
	c.Enabled = false
	c.DisabledAt = dsAt(time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC))

	code, obj, raw := e.do("POST", "/admin/api/channels", "ka", c)
	if code != http.StatusCreated {
		t.Fatalf("create channel: %d %s", code, raw)
	}
	dsCheckDisabledAt(t, "legacy created route", obj, &t1)
	c.Revision = uint64(obj["revision"].(float64))

	clock = t2
	c.Name = "Renamed"
	code, obj, raw = e.do("PUT", "/admin/api/channels/east", "ka", c)
	if code != http.StatusOK {
		t.Fatalf("update disabled channel: %d %s", code, raw)
	}
	dsCheckDisabledAt(t, "legacy disabled route after edit", obj, &t1)
	c.Revision = uint64(obj["revision"].(float64))

	clock = t3
	c.Enabled = true
	code, obj, raw = e.do("PUT", "/admin/api/channels/east", "ka", c)
	if code != http.StatusOK {
		t.Fatalf("enable legacy channel: %d %s", code, raw)
	}
	dsCheckDisabledAt(t, "legacy enabled route", obj, nil)
	c.Revision = uint64(obj["revision"].(float64))

	clock = t4
	c.Enabled = false
	code, obj, raw = e.do("PUT", "/admin/api/channels/east", "ka", c)
	if code != http.StatusOK {
		t.Fatalf("disable legacy channel: %d %s", code, raw)
	}
	dsCheckDisabledAt(t, "legacy disabled again", obj, &t4)
}

func TestProviderDisabledAtSurvivesArchivingLastModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stopFirst bool
	}{{"archive while on", false}, {"archive after stopping", true}} {
		t.Run(tc.name, func(t *testing.T) {
			catalogTestSealKey(t)
			dir := t.TempDir()
			e, admin, _ := newVaultTestEnv(t, dir, true)
			now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
			e.g.SetRouterClock(func() time.Time { return now })
			up := newSupplierUpstream(t)
			rowAccount(t, e, admin, "rows", up.URL+"/v1")
			actor := e.g.defaultAuditActor()
			first, last := now.Add(time.Hour), now.Add(2*time.Hour)
			now = first
			if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-a"), false, actor); err != nil {
				t.Fatal(err)
			}
			now = last
			if tc.stopFirst {
				if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-b"), false, actor); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Hour)
			}
			if err := e.g.archiveRoutes(refsOf(t, e, "rows", "model-b"), actor); err != nil {
				t.Fatal(err)
			}
			body := dsFlowBody(t, e, admin)
			dsCheckDisabledAt(t, "provider", dsProvider(t, body, "rows"), &last)
			dsCheckDisabledAt(t, "remaining model", dsAlert(body, "rows", "model-a"), &first)
			if err := e.g.Access.Close(); err != nil {
				t.Fatal(err)
			}
			restarted, admin2, _ := newVaultTestEnv(t, dir, true)
			restarted.g.SetRouterClock(func() time.Time { return now })
			dsCheckDisabledAt(t, "after restart", dsProvider(t, dsFlowBody(t, restarted, admin2), "rows"), &last)
		})
	}
}

func TestProviderDisabledAtSurvivesRouteSplit(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, _ := newVaultTestEnv(t, dir, true)
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	first, last := now.Add(time.Hour), now.Add(2*time.Hour)
	now = first
	dsPutEnabled(t, e, admin, "rows", "rows-a-resp", false)
	if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-b"), false, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	now = last
	other := newSupplierUpstream(t)
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/channels/rows-a-chat", admin, map[string]any{
		"id": "rows-a-chat", "name": "model-a", "protocol": "openai-chat", "base_url": other.URL + "/v1",
		"public_model": "model-a", "upstream_model": "model-a", "enabled": true, "revision": 2, "api_key": "test-split",
	})
	if code != http.StatusOK {
		t.Fatalf("split: %d %s", code, raw)
	}
	check := func(body map[string]any) {
		dsCheckDisabledAt(t, "provider", dsProvider(t, body, "rows"), &last)
		dsCheckDisabledAt(t, "model A", dsAlert(body, "rows", "model-a"), &last)
		dsCheckDisabledAt(t, "model B", dsAlert(body, "rows", "model-b"), &first)
	}
	check(dsFlowBody(t, e, admin))
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, admin2, _ := newVaultTestEnv(t, dir, true)
	restarted.g.SetRouterClock(func() time.Time { return now })
	check(dsFlowBody(t, restarted, admin2))
}

func TestModelDisabledAtSurvivesRenamingLastActiveRoute(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	now := time.Date(2026, 12, 31, 8, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	rowAccount(t, e, admin, "rows", newSupplierUpstream(t).URL+"/v1")
	now = now.Add(time.Hour)
	dsPutEnabled(t, e, admin, "rows", "rows-a-chat", false)
	now = now.Add(time.Hour)
	conn := mustConnection(t, e, "rows")
	for i, d := range conn.Deployments {
		if d.ID == "rows-a-resp" {
			conn.Deployments[i].PublicModel = "renamed-a"
		}
	}
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatal(err)
	}
	body := dsFlowBody(t, e, admin)
	dsCheckDisabledAt(t, "model A", dsAlert(body, "rows", "model-a"), &now)
	dsCheckDisabledAt(t, "still active provider", dsProvider(t, body, "rows"), nil)
}
