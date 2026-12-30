package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func syncTestUpstream(t *testing.T, models func() []string, status func() int) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/v1/models" {
			t.Errorf("unexpected catalog path %s", r.URL.Path)
		}
		if code := status(); code != http.StatusOK {
			w.WriteHeader(code)
			io.WriteString(w, `{"error":"upstream-marker-sentence"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"data":[`)
		for i, m := range models() {
			if i > 0 {
				fmt.Fprint(w, ",")
			}
			fmt.Fprintf(w, `{"id":%q}`, m)
		}
		fmt.Fprint(w, `]}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func createSyncTestConnection(t *testing.T, e *env, admin *http.Cookie, id, base, secret string, autoSync any, upstreamModels []string) {
	t.Helper()
	deps := make([]map[string]any, 0, len(upstreamModels))
	for _, m := range upstreamModels {
		deps = append(deps, map[string]any{
			"id": id + "-" + strings.ReplaceAll(m, ".", "-"), "name": m, "protocol": "openai-chat",
			"public_model": m, "upstream_model": m, "enabled": false,
		})
	}
	body := map[string]any{
		"id": id, "name": "Sync " + id, "base_url": base, "provider": "custom-relay",
		"proxy": "direct", "deployments": deps,
	}
	if secret != "" {
		body["api_key"] = secret
	}
	if autoSync != nil {
		body["auto_sync"] = autoSync
	}
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, body)
	if code != http.StatusCreated {
		t.Fatalf("create %s: %d %s", id, code, raw)
	}
}

func syncAuditEvents(t *testing.T, e *env, connID string) []access.AuditEvent {
	t.Helper()
	events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		TargetID: connID, Action: "connection.sync",
		From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 50,
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func TestConnectionSyncDiffPersistsSnapshotWithoutTouchingDeployments(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	models := []string{"model-a", "model-b"}
	srv, hits := syncTestUpstream(t, func() []string { return models }, func() int { return http.StatusOK })
	createSyncTestConnection(t, e, admin, "sync-relay", srv.URL+"/v1", "test-y6v3-7p319-2", nil, []string{"model-a"})

	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/sync-relay/sync", admin, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("sync: %d %s", code, raw)
	}
	if hits.Load() != 1 {
		t.Fatalf("sync must read the catalog exactly once: %d", hits.Load())
	}
	diff, _ := data["diff"].(map[string]any)
	if diff["upstream_count"] != float64(2) || diff["new_count"] != float64(1) || diff["configured_count"] != float64(1) {
		t.Fatalf("diff summary: %s", raw)
	}
	added, _ := diff["added"].([]any)
	if len(added) != 1 || added[0] != "model-b" {
		t.Fatalf("added list: %s", raw)
	}
	state, _ := data["sync_state"].(map[string]any)
	upstream, _ := state["upstream"].([]any)
	statuses := map[string]string{}
	for _, item := range upstream {
		entry, _ := item.(map[string]any)
		statuses[entry["id"].(string)], _ = entry["status"].(string)
	}
	if statuses["model-a"] != "configured" || statuses["model-b"] != "new" {
		t.Fatalf("upstream statuses: %v", statuses)
	}
	if state["last_synced_at"] == nil || state["last_error"] != nil {
		t.Fatalf("snapshot metadata: %s", raw)
	}
	if events := syncAuditEvents(t, e, "sync-relay"); len(events) != 1 {
		t.Fatalf("expected exactly one connection.sync audit: %+v", events)
	}
	conn, ok := e.g.findConnection("sync-relay")
	if !ok || conn.Revision != 1 || len(conn.Deployments) != 1 || conn.Deployments[0].Revision != 1 || conn.Deployments[0].Enabled {
		t.Fatalf("sync must not touch configuration revisions or enablement: %+v", conn)
	}

	models = []string{"model-b", "model-c"}
	code, data, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/sync-relay/sync", admin, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("second sync: %d %s", code, raw)
	}
	diff, _ = data["diff"].(map[string]any)
	retired, _ := diff["retired"].([]any)
	if len(retired) != 0 || diff["unchecked"] != true {
		t.Fatalf("absence cannot prove retirement: %s", raw)
	}
	conn, _ = e.g.findConnection("sync-relay")
	if len(conn.Deployments) != 1 || conn.Deployments[0].UpstreamModel != "model-a" || conn.Deployments[0].Revision != 1 {
		t.Fatalf("retirement must keep the deployment and its history: %+v", conn.Deployments)
	}
	if conn.SyncState == nil || len(conn.SyncState.Upstream) != 3 || conn.SyncState.Upstream[0].Status != "unchecked" || conn.SyncState.Upstream[0].Retired {
		t.Fatalf("snapshot must keep the unchecked entry: %+v", conn.SyncState)
	}
	if events := syncAuditEvents(t, e, "sync-relay"); len(events) != 2 {
		t.Fatalf("each sync writes one audit: %+v", events)
	}

	code, data, raw = e.doAdminCookie(http.MethodGet, "/admin/api/connections", admin, nil)
	if code != http.StatusOK || !strings.Contains(raw, `"sync_state"`) || !strings.Contains(raw, `"unchecked"`) || !strings.Contains(raw, `"model-a"`) {
		t.Fatalf("list view must expose the persisted snapshot: %d %s", code, raw)
	}
}

func TestConnectionSyncFailureKeepsPreviousSnapshot(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	status := http.StatusOK
	srv, _ := syncTestUpstream(t, func() []string { return []string{"model-a"} }, func() int { return status })
	createSyncTestConnection(t, e, admin, "fail-relay", srv.URL+"/v1", "test-t6n5-z0246-3", nil, nil)

	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/fail-relay/sync", admin, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("first sync: %d %s", code, raw)
	}
	state, _ := data["sync_state"].(map[string]any)
	firstSyncedAt, _ := state["last_synced_at"].(string)
	firstSynced, err := time.Parse(time.RFC3339Nano, firstSyncedAt)
	if err != nil {
		t.Fatalf("last_synced_at format: %v", err)
	}

	status = http.StatusInternalServerError
	code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/fail-relay/sync", admin, map[string]any{})
	if code != http.StatusBadGateway {
		t.Fatalf("failed sync status: %d %s", code, raw)
	}
	if strings.Contains(raw, "upstream-marker-sentence") || strings.Contains(raw, "test-t6n5-z0246-3") {
		t.Fatalf("sync failure leaked upstream text or secret: %s", raw)
	}
	conn, _ := e.g.findConnection("fail-relay")
	if conn.SyncState == nil || len(conn.SyncState.Upstream) != 1 || conn.SyncState.Upstream[0].ID != "model-a" {
		t.Fatalf("failure must preserve the previous upstream snapshot: %+v", conn.SyncState)
	}
	if conn.SyncState.LastError == "" {
		t.Fatal("failure must record last_error")
	}
	if conn.SyncState.LastSyncedAt == nil || !conn.SyncState.LastSyncedAt.Equal(firstSynced) {
		t.Fatalf("failure must not advance last_synced_at: %v vs %s", conn.SyncState.LastSyncedAt, firstSyncedAt)
	}
	if events := syncAuditEvents(t, e, "fail-relay"); len(events) != 2 {
		t.Fatalf("failed sync also leaves one audit: %+v", events)
	}

	status = http.StatusTooManyRequests
	code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/fail-relay/sync", admin, map[string]any{})
	if code != http.StatusBadGateway || !strings.Contains(raw, `"provider_rate_limited"`) {
		t.Fatalf("a rate-limited sync needs its own error type: %d %s", code, raw)
	}
	conn, _ = e.g.findConnection("fail-relay")
	if conn.SyncState == nil || len(conn.SyncState.Upstream) != 1 || conn.SyncState.Upstream[0].ID != "model-a" {
		t.Fatalf("a rate limit must preserve the previous upstream snapshot: %+v", conn.SyncState)
	}
}

func TestConnectionSyncEgressFailClosedAndOriginBound(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", "")
	createSyncTestConnection(t, e, admin, "private-relay", "http://10.20.30.40:8123/v1", "test-p8r4-1t293-9", nil, nil)
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/private-relay/sync", admin, map[string]any{})
	if code != http.StatusBadGateway || !strings.Contains(raw, "egress_address_blocked") {
		t.Fatalf("private address must fail closed: %d %s", code, raw)
	}
	if strings.Contains(raw, "10.20.30.40") || strings.Contains(raw, "test-p8r4-1t293-9") {
		t.Fatalf("egress failure leaked address or secret: %s", raw)
	}
	conn, _ := e.g.findConnection("private-relay")
	if conn.SyncState == nil || conn.SyncState.LastError == "" || len(conn.SyncState.Upstream) != 0 {
		t.Fatalf("blocked sync records the error without inventing models: %+v", conn.SyncState)
	}
}

func TestConnectionSyncStaleRevisionIsRefused(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, _ := syncTestUpstream(t, func() []string { return []string{"model-a"} }, func() int { return http.StatusOK })
	createSyncTestConnection(t, e, admin, "cas-relay", srv.URL+"/v1", "test-c4s9-2e821-7", nil, nil)
	state := &connectionSyncState{Upstream: []upstreamModelEntry{}}
	ev := access.AuditEvent{RequestID: "req-stale", Actor: "alice", AuthMethod: "oidc_session", Action: "connection.sync", TargetKind: "connection", TargetID: "cas-relay", CreatedAt: time.Now().UTC()}
	err := e.g.persistSyncState(context.Background(), "cas-relay", 99, state, ev)
	if err == nil || !strings.Contains(err.Error(), "revision") {
		t.Fatalf("stale snapshot must be refused: %v", err)
	}
	if events := syncAuditEvents(t, e, "cas-relay"); len(events) != 0 {
		t.Fatalf("refused write must leave no audit: %+v", events)
	}
}

func TestRunAutoSyncSkipsOptOutAndCredentiallessAccounts(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, hits := syncTestUpstream(t, func() []string { return []string{"model-a"} }, func() int { return http.StatusOK })
	createSyncTestConnection(t, e, admin, "auto-on", srv.URL+"/v1", "test-a1u8-7o42-1", nil, nil)
	createSyncTestConnection(t, e, admin, "auto-off", srv.URL+"/v1", "test-a9f4-4o31-2", false, nil)
	createSyncTestConnection(t, e, admin, "auto-nokey", srv.URL+"/v1", "", nil, nil)

	e.g.runAutoSync(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("only the opted-in credentialed account may be refreshed: %d", hits.Load())
	}
	on, _ := e.g.findConnection("auto-on")
	off, _ := e.g.findConnection("auto-off")
	nokey, _ := e.g.findConnection("auto-nokey")
	if on.SyncState == nil || off.SyncState != nil || nokey.SyncState != nil {
		t.Fatalf("auto sync filter: on=%v off=%v nokey=%v", on.SyncState != nil, off.SyncState != nil, nokey.SyncState != nil)
	}
	events := syncAuditEvents(t, e, "auto-on")
	if len(events) != 1 || events[0].Actor != "system" || events[0].AuthMethod != "internal" {
		t.Fatalf("background sync audits as system: %+v", events)
	}
}

func TestConnectionSyncAdminSurface(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	srv, _ := syncTestUpstream(t, func() []string { return []string{"model-a"} }, func() int { return http.StatusOK })
	createSyncTestConnection(t, e, admin, "surface-relay", srv.URL+"/v1", "test-s5u2-6a48-4", nil, nil)
	const path = "/admin/api/connections/surface-relay/sync"
	if code, _, _ := e.do(http.MethodPost, path, "", map[string]any{}); code != http.StatusUnauthorized {
		t.Fatalf("anonymous sync: %d", code)
	}
	if code, _, _ := e.do(http.MethodPost, path, "kb", map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("personal key sync: %d", code)
	}
	if code, _, _ := e.doAdminCookie(http.MethodPost, path, member, map[string]any{}); code != http.StatusForbidden {
		t.Fatalf("member session sync: %d", code)
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{}); code != http.StatusOK {
		t.Fatalf("admin sync: %d %s", code, raw)
	}
}

func waitForSyncHits(t *testing.T, hits *atomic.Int32, want int32, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if hits.Load() >= want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for sync hits >= %d (got %d)", want, hits.Load())
}

func TestAccountSyncRunsRightAfterSave(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	stop := e.g.StartConnectionSync(t.Context())
	t.Cleanup(stop)

	models := []string{"model-initial"}
	var mu sync.Mutex
	srv, hits := syncTestUpstream(t, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(models)
	}, func() int { return http.StatusOK })

	// Opted-out and credentialless saves must not trigger background sync.
	createSyncTestConnection(t, e, admin, "save-off", srv.URL+"/v1", "test-off-key-01", false, nil)
	createSyncTestConnection(t, e, admin, "save-nokey", srv.URL+"/v1", "", nil, nil)
	time.Sleep(40 * time.Millisecond)
	if hits.Load() != 0 {
		t.Fatalf("opt-out or keyless save must not sync: hits=%d", hits.Load())
	}

	// Saving an opted-in credentialed account syncs once right away.
	createSyncTestConnection(t, e, admin, "save-on", srv.URL+"/v1", "test-on-key-01", nil, nil)
	waitForSyncHits(t, hits, 1, 2*time.Second)

	deadline := time.Now().Add(2 * time.Second)
	for {
		conn, ok := e.g.findConnection("save-on")
		if ok && conn.SyncState != nil && conn.SyncState.LastSyncedAt != nil && len(conn.SyncState.Upstream) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("saved account did not persist initial sync snapshot: %+v", conn.SyncState)
		}
		time.Sleep(5 * time.Millisecond)
	}

	// Updating the saved account syncs once right after the update as well.
	mu.Lock()
	models = []string{"model-initial", "model-after-edit"}
	mu.Unlock()
	conn, _ := e.g.findConnection("save-on")
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/save-on", admin, map[string]any{
		"id": "save-on", "name": "Sync save-on edited", "base_url": srv.URL + "/v1",
		"provider": "custom-relay", "proxy": "direct", "revision": conn.Revision, "deployments": []any{},
	})
	if code != http.StatusOK {
		t.Fatalf("update save-on: %d %s", code, raw)
	}
	waitForSyncHits(t, hits, 2, 2*time.Second)
	for {
		conn, _ = e.g.findConnection("save-on")
		if conn.SyncState != nil && len(conn.SyncState.Upstream) == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("updated account did not refresh snapshot: %+v", conn.SyncState)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestAccountSyncStartupOverdueJitterAndRestartBeforeIntervalEnds(t *testing.T) {
	catalogTestSealKey(t)

	// 1. Overdue account at startup syncs soon with positive jitter (and distinct jitter draws across replicas).
	draws := make([]time.Duration, 0, 16)
	var probe Gateway
	for range 16 {
		d := probe.drawSyncJitter(30 * time.Second)
		if d <= 0 || d >= 30*time.Second {
			t.Fatalf("startup jitter %v out of (0, 30s) bounds", d)
		}
		draws = append(draws, d)
	}
	distinct := false
	for _, d := range draws[1:] {
		if d != draws[0] {
			distinct = true
			break
		}
	}
	if !distinct {
		t.Fatalf("expected randomized jitter across replicas, got identical draws: %v", draws)
	}

	dir := t.TempDir()
	srv, hits := syncTestUpstream(t, func() []string { return []string{"model-a"} }, func() int { return http.StatusOK })

	// Seed an account whose last sync is older than the interval, then start sync and verify it catches up soon.
	e1, admin1, _ := newVaultTestEnv(t, dir, true)
	createSyncTestConnection(t, e1, admin1, "overdue-acct", srv.URL+"/v1", "test-overdue-key-01", nil, nil)
	conn1, _ := e1.g.findConnection("overdue-acct")
	staleAt := time.Now().UTC().Add(-2 * time.Hour)
	staleState := &connectionSyncState{LastSyncedAt: &staleAt, Upstream: []upstreamModelEntry{}}
	staleEv := access.AuditEvent{Actor: "system", AuthMethod: "internal", Action: "connection.sync", TargetKind: "connection", TargetID: "overdue-acct", CreatedAt: staleAt}
	if err := e1.g.persistSyncState(t.Context(), "overdue-acct", conn1.Revision, staleState, staleEv); err != nil {
		t.Fatal(err)
	}

	const testInterval = 360 * time.Millisecond
	e1.g.syncLoop.interval = testInterval
	e1.g.syncLoop.startupJitter = 40 * time.Millisecond
	stop1 := e1.g.StartConnectionSync(t.Context())

	// Overdue account catches up within startupJitter (well before testInterval).
	waitForSyncHits(t, hits, 1, 200*time.Millisecond)
	deadline := time.Now().Add(time.Second)
	var firstSynced time.Time
	for {
		c, _ := e1.g.findConnection("overdue-acct")
		if c.SyncState != nil && c.SyncState.LastSyncedAt != nil && c.SyncState.LastSyncedAt.After(staleAt) {
			firstSynced = *c.SyncState.LastSyncedAt
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("overdue account did not persist fresh LastSyncedAt on startup")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 2. Wait part of the interval (150ms < 360ms), then restart the gateway BEFORE the interval ends!
	time.Sleep(150 * time.Millisecond)
	stop1()
	e1.srv.Close()
	_ = e1.g.Access.Close()
	if got := hits.Load(); got != 1 {
		t.Fatalf("expected exactly 1 sync before restart, got %d", got)
	}

	e2, _, _ := newVaultTestEnv(t, dir, true)
	e2.g.syncLoop.interval = testInterval
	e2.g.syncLoop.startupJitter = 30 * time.Millisecond
	restartAt := time.Now()
	stop2 := e2.g.StartConnectionSync(t.Context())
	t.Cleanup(stop2)

	// Even if the second instance also only stays up for < testInterval,
	// it must sync when firstSynced + testInterval elapses (~210ms + jitter after restart)!
	waitForSyncHits(t, hits, 2, 330*time.Millisecond)
	if elapsed := time.Since(restartAt); elapsed >= testInterval {
		t.Fatalf("restarted gateway waited a full interval (%v >= %v) instead of resuming remaining schedule", elapsed, testInterval)
	}
	deadline2 := time.Now().Add(time.Second)
	for {
		c, _ := e2.g.findConnection("overdue-acct")
		if c.SyncState != nil && c.SyncState.LastSyncedAt != nil && c.SyncState.LastSyncedAt.After(firstSynced) {
			break
		}
		if time.Now().After(deadline2) {
			t.Fatal("restarted gateway did not advance LastSyncedAt")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func setStoredSyncState(t *testing.T, e *env, connID, raw string) {
	t.Helper()
	res, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE channels SET sync_state_json = ? WHERE id = ?`), raw, connID)
	if err != nil {
		t.Fatalf("set sync_state_json: %v", err)
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		t.Fatalf("set sync_state_json rows=%d err=%v", n, err)
	}
}

func storedSyncStateValue(t *testing.T, e *env, connID string) *string {
	t.Helper()
	recs, err := e.g.Access.SQLiteStore().ListChannels(t.Context())
	if err != nil {
		t.Fatalf("ListChannels: %v", err)
	}
	for _, rec := range recs {
		if rec.ID == connID {
			return rec.SyncStateJSON
		}
	}
	t.Fatalf("channel %q not found", connID)
	return nil
}

func TestInvalidSyncStateRepairsItself(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		catalogTestSealKey(t)
		admin := httptest.NewRecorder()
		setSession(e.g, admin, "alice", time.Hour)
		adminCookie := admin.Result().Cookies()[0]

		status := http.StatusOK
		srv, hits := syncTestUpstream(t, func() []string { return []string{"model-a"} }, func() int { return status })
		create := func(id string, autoSync any) {
			t.Helper()
			createSyncTestConnection(t, e, adminCookie, id, srv.URL+"/v1", "test-repair-key-01", autoSync, nil)
		}
		reloadWith := func(id, raw string) {
			t.Helper()
			setStoredSyncState(t, e, id, raw)
			if err := e.g.LoadChannels(); err != nil {
				t.Fatalf("LoadChannels: %v", err)
			}
			conn, ok := e.g.findConnection(id)
			if !ok || conn.SyncState != nil {
				t.Fatalf("%s: expected nil SyncState after loading %q, got ok=%v state=%+v", id, raw, ok, conn.SyncState)
			}
		}

		// 1. Manual sync repairs non-NULL invalid JSON values and clears stale raw CAS state.
		for i, corrupt := range []string{"{corrupt", "[]", ""} {
			id := fmt.Sprintf("repair-manual-%d", i)
			create(id, false)
			reloadWith(id, corrupt)

			code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/"+id+"/sync", adminCookie, map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("manual sync (%q): got %d %s, want 200", corrupt, code, raw)
			}
			stored := storedSyncStateValue(t, e, id)
			if stored == nil {
				t.Fatalf("manual sync (%q): stored sync_state_json is nil", corrupt)
			}
			var decoded connectionSyncState
			if err := json.Unmarshal([]byte(*stored), &decoded); err != nil || len(decoded.Upstream) != 1 || decoded.Upstream[0].ID != "model-a" {
				t.Fatalf("manual sync (%q): invalid repaired snapshot %q err=%v", corrupt, *stored, err)
			}
			if events := syncAuditEvents(t, e, id); len(events) != 1 {
				t.Fatalf("manual sync (%q): expected 1 audit event, got %+v", corrupt, events)
			}
			code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/"+id+"/sync", adminCookie, map[string]any{})
			if code != http.StatusOK {
				t.Fatalf("second manual sync (%q): got %d %s, want 200", corrupt, code, raw)
			}
		}

		// 2. Failed upstream fetch also repairs a corrupt snapshot to valid JSON with last_error.
		create("repair-fail", false)
		reloadWith("repair-fail", "{corrupt")
		status = http.StatusInternalServerError
		code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/repair-fail/sync", adminCookie, map[string]any{})
		if code != http.StatusBadGateway {
			t.Fatalf("failed sync: got %d %s, want 502", code, raw)
		}
		stored := storedSyncStateValue(t, e, "repair-fail")
		if stored == nil {
			t.Fatal("failed sync: corrupt sync_state_json was not repaired")
		}
		var failedDecoded connectionSyncState
		if err := json.Unmarshal([]byte(*stored), &failedDecoded); err != nil || failedDecoded.LastError == "" {
			t.Fatalf("failed sync: expected valid JSON with last_error, got %q err=%v", *stored, err)
		}
		if events := syncAuditEvents(t, e, "repair-fail"); len(events) != 1 {
			t.Fatalf("failed sync: expected 1 audit event, got %+v", events)
		}
		status = http.StatusOK
		if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/repair-fail/sync", adminCookie, map[string]any{}); code != http.StatusOK {
			t.Fatalf("sync after failed-sync repair: got %d %s, want 200", code, raw)
		}

		// 3. Background auto-sync repairs corrupt sync_state_json automatically.
		create("repair-auto", true)
		reloadWith("repair-auto", "{corrupt")
		hitsBefore := hits.Load()
		e.g.runDueAutoSyncs(t.Context(), time.Hour, map[string]time.Time{})
		if hits.Load() <= hitsBefore {
			t.Fatalf("auto-sync did not run for repair-auto: before=%d after=%d", hitsBefore, hits.Load())
		}
		stored = storedSyncStateValue(t, e, "repair-auto")
		if stored == nil {
			t.Fatal("auto-sync: corrupt sync_state_json was not repaired")
		}
		var autoDecoded connectionSyncState
		if err := json.Unmarshal([]byte(*stored), &autoDecoded); err != nil || len(autoDecoded.Upstream) != 1 || autoDecoded.LastError != "" {
			t.Fatalf("auto-sync: invalid repaired snapshot %q err=%v", *stored, err)
		}
		if events := syncAuditEvents(t, e, "repair-auto"); len(events) != 1 {
			t.Fatalf("auto-sync: expected 1 audit event, got %+v", events)
		}

		// 4. Editing/saving a connection repairs corrupt sync_state_json to NULL on both
		// the edited connection and an untouched sibling connection, clearing syncStateRaw
		// so subsequent saves and syncs succeed without reloading channels.
		create("repair-sibling", false)
		create("repair-save", false)
		setStoredSyncState(t, e, "repair-sibling", "{corrupt")
		reloadWith("repair-save", "{corrupt")
		if sib, ok := e.g.findConnection("repair-sibling"); !ok || sib.SyncState != nil {
			t.Fatalf("repair-sibling: expected nil SyncState after reload, got ok=%v state=%+v", ok, sib.SyncState)
		}
		conn, _ := e.g.findConnection("repair-save")
		editBody := func(name string, rev uint64) map[string]any {
			return map[string]any{
				"id": "repair-save", "name": name, "base_url": srv.URL + "/v1",
				"provider": "custom-relay", "proxy": "direct", "revision": rev, "deployments": []any{},
			}
		}
		code, _, raw = e.doAdminCookie(http.MethodPut, "/admin/api/connections/repair-save", adminCookie, editBody("Repaired 1", conn.Revision))
		if code != http.StatusOK {
			t.Fatalf("save with corrupt sync_state_json: got %d %s, want 200", code, raw)
		}
		if stored := storedSyncStateValue(t, e, "repair-save"); stored != nil {
			t.Fatalf("save should persist NULL sync_state_json when SyncState is nil, got %q", *stored)
		}
		if stored := storedSyncStateValue(t, e, "repair-sibling"); stored != nil {
			t.Fatalf("sibling save should persist NULL sync_state_json when SyncState is nil, got %q", *stored)
		}
		conn, _ = e.g.findConnection("repair-save")
		code, _, raw = e.doAdminCookie(http.MethodPut, "/admin/api/connections/repair-save", adminCookie, editBody("Repaired 2", conn.Revision))
		if code != http.StatusOK {
			t.Fatalf("second save after repair: got %d %s, want 200", code, raw)
		}
		code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/repair-save/sync", adminCookie, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("sync after save repair: got %d %s, want 200", code, raw)
		}
		code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/repair-sibling/sync", adminCookie, map[string]any{})
		if code != http.StatusOK {
			t.Fatalf("sibling sync after unrelated save without reload: got %d %s, want 200", code, raw)
		}

		// 5. Negative CAS control: another replica writes valid JSON (or clears to NULL)
		// after LoadChannels saw "{corrupt".
		const otherSnapshot = `{"last_synced_at":null,"upstream":[]}`
		create("cas-sync", false)
		reloadWith("cas-sync", "{corrupt")
		setStoredSyncState(t, e, "cas-sync", otherSnapshot)
		code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/cas-sync/sync", adminCookie, map[string]any{})
		if code != http.StatusConflict {
			t.Fatalf("sync CAS conflict: got %d %s, want 409", code, raw)
		}
		if got := storedSyncStateValue(t, e, "cas-sync"); got == nil || *got != otherSnapshot {
			t.Fatalf("sync overwrote concurrent snapshot: got %v, want %q", got, otherSnapshot)
		}
		if events := syncAuditEvents(t, e, "cas-sync"); len(events) != 0 {
			t.Fatalf("conflicted sync must leave no audit event, got %+v", events)
		}
		if err := e.g.LoadChannels(); err != nil {
			t.Fatalf("LoadChannels after cas-sync conflict: %v", err)
		}

		create("cas-save", false)
		reloadWith("cas-save", "{corrupt")
		conn, _ = e.g.findConnection("cas-save")
		setStoredSyncState(t, e, "cas-save", otherSnapshot)
		code, _, raw = e.doAdminCookie(http.MethodPut, "/admin/api/connections/cas-save", adminCookie, map[string]any{
			"id": "cas-save", "name": "Stale Save", "base_url": srv.URL + "/v1",
			"provider": "custom-relay", "proxy": "direct", "revision": conn.Revision, "deployments": []any{},
		})
		if code != http.StatusConflict {
			t.Fatalf("save CAS conflict: got %d %s, want 409", code, raw)
		}
		if got := storedSyncStateValue(t, e, "cas-save"); got == nil || *got != otherSnapshot {
			t.Fatalf("save overwrote concurrent snapshot: got %v, want %q", got, otherSnapshot)
		}
		if audits, err := e.g.Access.SQLiteStore().QueryAuditEvents(t.Context(), access.AuditQuery{
			TargetID: "cas-save", Action: "connection.update",
			From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 10,
		}); err != nil || len(audits) != 0 {
			t.Fatalf("conflicted save must leave no audit event: err=%v events=%+v", err, audits)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE channels SET sync_state_json = NULL WHERE id = ?`), "cas-save"); err != nil {
			t.Fatalf("clear sync_state_json: %v", err)
		}
		code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/cas-save/sync", adminCookie, map[string]any{})
		if code != http.StatusConflict {
			t.Fatalf("sync CAS conflict against NULL: got %d %s, want 409", code, raw)
		}
		if got := storedSyncStateValue(t, e, "cas-save"); got != nil {
			t.Fatalf("sync overwrote concurrent NULL snapshot: got %q", *got)
		}
		if err := e.g.persistSyncState(t.Context(), "cas-save", conn.Revision, &connectionSyncState{Upstream: []upstreamModelEntry{}}, access.AuditEvent{Action: "connection.sync"}, &connectionSyncState{Upstream: []upstreamModelEntry{}}); !errors.Is(err, channelConflict) {
			t.Fatalf("in-memory prior mismatch must still return channelConflict, got %v", err)
		}
	})
}
