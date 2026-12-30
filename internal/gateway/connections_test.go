package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
)

func TestLoadChannelsNormalizesProvidersWithoutMutatingStore(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, false)
	store := e.g.Access.SQLiteStore()
	rows := []access.ChannelRecord{
		{ID: "official-account", Name: "Official account", BaseURL: "https://api.openai.com/v1", Revision: 7},
		{ID: "custom-account", Name: "Custom account", BaseURL: "https://custom.invalid/v1", Revision: 7},
		{ID: "x", Name: "自定义", BaseURL: "https://other.invalid/v1", Revision: 7},
	}
	for _, row := range rows {
		if err := store.UpsertChannel(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE test_provider_writes (id TEXT);
			CREATE TRIGGER test_track_provider_insert AFTER INSERT ON channel_providers
			BEGIN INSERT INTO test_provider_writes VALUES (new.channel_id); END;
			CREATE TRIGGER test_track_provider_update AFTER UPDATE ON channel_providers
			BEGIN INSERT INTO test_provider_writes VALUES (new.channel_id); END;
		`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, c := range e.g.listConnections() {
		got[c.ID] = derefStr(c.ProviderID)
	}
	if got["official-account"] != "openai" || !strings.HasPrefix(got["custom-account"], "acct-") ||
		!strings.HasPrefix(got["x"], "acct-") || got["custom-account"] == got["x"] {
		t.Fatalf("unexpected normalized provider assignments: %v", got)
	}
	var writes int
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM test_provider_writes").Scan(&writes)
	}); err != nil {
		t.Fatal(err)
	}
	if writes != 0 {
		t.Fatalf("LoadChannels mutated channel_providers (%d writes) during read-only load", writes)
	}
}

func TestConnectionProviderJSONFallbackAndDefaults(t *testing.T) {
	g := connectionTestGateway(t)
	legacy := Connection{ID: "old-account", Name: "Old Relay", BaseURL: "https://relay.invalid", Revision: 3, Deployments: []Deployment{}}
	legacy.ProviderID = strPtrOrNil("Invalid_stored_value")
	collision := Connection{ID: "reserved-account", Name: "OpenAI", BaseURL: "https://relay.invalid", Revision: 3, Deployments: []Deployment{}}
	collision.ProviderID = strPtrOrNil("openai")
	if err := commitRoutingRepo(context.Background(), g.Access.SQLiteStore(), []Connection{legacy, collision}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		loaded := g.listConnections()
		if got := derefStr(loaded[0].ProviderID); got != "acct-9ec706c43b3df0f30c4946ab" {
			t.Fatalf("expected stable account-derived fallback, got %q", got)
		}
		if got := derefStr(loaded[1].ProviderID); got != "custom-openai" {
			t.Fatalf("expected repaired registry collision, got %q", got)
		}
	}
	var storedOld, storedCollision string
	if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT provider_id FROM channel_providers WHERE channel_id = 'old-account'`).Scan(&storedOld); err != nil || storedOld != "Invalid_stored_value" {
		t.Fatalf("LoadChannels unexpectedly rewrote stored provider_id: %q (%v)", storedOld, err)
	}
	if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT provider_id FROM channel_providers WHERE channel_id = 'reserved-account'`).Scan(&storedCollision); err != nil || storedCollision != "openai" {
		t.Fatalf("LoadChannels unexpectedly rewrote stored provider_id: %q (%v)", storedCollision, err)
	}

	for _, tc := range []struct{ id, name, endpoint, want string }{
		{"new-account", "New Relay", "https://relay.invalid", "new-relay"},
		{"openai-account", "Unused Name", "https://api.openai.com/v1", "openai"},
	} {
		created, err := g.saveConnection(Connection{ID: tc.id, Name: tc.name, BaseURL: tc.endpoint}, true)
		if err != nil || derefStr(created.ProviderID) != tc.want {
			t.Fatalf("new account %s: provider=%q (%v)", tc.id, derefStr(created.ProviderID), err)
		}
		created.ProviderID, created.Name = nil, "Renamed"
		updated, err := g.saveConnection(created, false)
		if err != nil || derefStr(updated.ProviderID) != tc.want {
			t.Fatalf("omitted provider on update %s: provider=%q (%v)", tc.id, derefStr(updated.ProviderID), err)
		}
	}
}

func TestLoadedChannelSnapshotsUseBackfilledProvider(t *testing.T) {
	upstream := httptest.NewServer(poolReply(chatAPI))
	t.Cleanup(upstream.Close)
	var conns []Connection
	for _, stored := range []struct{ id, provider, endpoint string }{
		{"missing", "", "https://relay.invalid"},
		{"invalid", "INVALID_ID", "https://relay.invalid"},
		{"reserved", "openai", upstream.URL},
		{"official", "wrong-relay", "https://api.openai.com"},
	} {
		ch := testChannel(stored.endpoint)
		ch.ID, ch.Name, ch.Revision = stored.id, "OpenAI", 1
		ch.CredentialEnv, ch.PublicModel, ch.Enabled = "", "restart-model", stored.id == "reserved"
		conn := singleConnection(ch.ID, ch.Revision, ch)
		conn.ProviderID = strPtrOrNil(stored.provider)
		conns = append(conns, conn)
	}
	checkSnapshot := func(t *testing.T, g *Gateway) {
		t.Helper()
		want := map[string]string{
			"missing": "acct-ffa63583dfa6706b87d284b8", "invalid": "acct-f1234d75178d892a133a4103",
			"reserved": "custom-openai", "official": "openai",
		}
		for _, conn := range g.listConnections() {
			if got := derefStr(conn.ProviderID); got != want[conn.ID] {
				t.Errorf("%s account provider = %q, want %q", conn.ID, got, want[conn.ID])
			}
		}
		rows := g.channels.snapshot()
		if len(rows) != len(conns) {
			t.Fatalf("projected %d channel rows, want %d", len(rows), len(conns))
		}
		for _, row := range rows {
			if row.providerID != want[row.ConnectionID] {
				t.Errorf("%s channel provider = %q, want %q", row.ID, row.providerID, want[row.ConnectionID])
			}
		}
	}
	t.Run("SQLite_restart", func(t *testing.T) {
		dir := t.TempDir()
		e, _, _ := newVaultTestEnv(t, dir, false)
		if err := commitRoutingRepo(context.Background(), e.g.Access.SQLiteStore(), conns, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
		if err := e.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
		e, _, _ = newVaultTestEnv(t, dir, false)
		checkSnapshot(t, e.g)
		if code, _, raw := e.do(http.MethodPost, "/v1/chat/completions", "kb", hi("restart-model")); code != http.StatusOK {
			t.Fatalf("model request after SQLite restart returned %d: %s", code, raw)
		}
		rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
		if len(rows) != 1 || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].SupplierID != "custom-openai" {
			t.Errorf("ledger did not record the corrected supplier after restart: %+v", rows)
		}
		t.Setenv("TOLLARCH_METRICS_TOKEN", "test-metrics")
		if code, _, raw := e.do(http.MethodGet, "/metrics", "test-metrics", nil); code != http.StatusOK ||
			!strings.Contains(raw, `tollarch_gen_ai_tokens_total{gen_ai_provider_name="custom-openai",gen_ai_request_model="restart-model",gen_ai_token_type="input"} 11`) {
			t.Errorf("metrics did not use the corrected supplier after restart: status=%d", code)
		}
	})
}

func TestConnectionProviderTrustLabel(t *testing.T) {
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	const path = "/admin/api/connections"
	custom := Connection{ID: "custom-account", Name: "OpenAI", BaseURL: "https://relay.invalid/v1"}
	registered := Connection{ID: "official", Name: "Official Relay", BaseURL: "https://api.openai.com/v1"}
	for _, tc := range []struct {
		name, supplied, hint string
		account              Connection
	}{
		{"custom_rejects_registry_id", "anthropic", "Set provider to a custom ID that does not match a registered provider.", custom},
		{"registered_rejects_mismatch", "wrong-relay", "Set provider to the registered ID for this endpoint.", registered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.account.ProviderID = &tc.supplied
			code, response, raw := e.doAdminCookie(http.MethodPost, path, admin, tc.account)
			errBody, _ := response["error"].(map[string]any)
			if code != http.StatusBadRequest || errBody["code"] != "invalid_request" || errBody["next_step"] != tc.hint ||
				strings.Contains(raw, tc.supplied) {
				t.Fatalf("provider trust check returned %d: %s", code, raw)
			}
		})
	}
	t.Run("default_avoids_registry_collision", func(t *testing.T) {
		code, result, raw := e.doAdminCookie(http.MethodPost, path, admin, custom)
		if code != http.StatusCreated || result["provider"] != "custom-openai" {
			t.Fatalf("custom provider default returned %d: %s", code, raw)
		}
	})
	t.Run("connection_put_rederives_after_endpoint_change", func(t *testing.T) {
		code, result, raw := e.doAdminCookie(http.MethodPost, path, admin, registered)
		if code != http.StatusCreated || result["provider"] != "openai" {
			t.Fatalf("registered provider returned %d: %s", code, raw)
		}
		registered.Revision, registered.BaseURL = 1, custom.BaseURL
		code, result, raw = e.doAdminCookie(http.MethodPut, path+"/official", admin, registered)
		if code != http.StatusOK || result["provider"] != "official-relay" {
			t.Fatalf("endpoint update did not rederive provider: %d %s", code, raw)
		}
	})
}

func TestChannelEndpointChangeAuditsProvider(t *testing.T) {
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	c := testChannel("https://api.openai.com")
	c.CredentialEnv = ""
	const path = "/admin/api/channels"
	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, c); code != http.StatusCreated {
		t.Fatalf("create channel: %d %s", code, raw)
	}
	c.Revision, c.BaseURL = 1, "https://relay.invalid/v1"
	if code, _, raw := e.doAdminCookie(http.MethodPut, path+"/"+c.ID, admin, c); code != http.StatusOK {
		t.Fatalf("update channel: %d %s", code, raw)
	}
	conns := e.g.listConnections()
	if len(conns) != 1 || derefStr(conns[0].ProviderID) != "east-deployment" {
		t.Fatalf("channel endpoint update retained its previous provider: %+v", conns)
	}
	audit, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{TargetID: c.ID})
	if err != nil || len(audit) != 2 || audit[0].Action != "channel.update" || !slices.Contains(audit[0].ChangedFields, "provider") {
		t.Fatalf("channel endpoint change did not audit the provider: %+v (%v)", audit, err)
	}
}

func TestConnectionProviderAdminAPI(t *testing.T) {
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	const list = "/admin/api/connections"
	const update = list + "/west-account"
	payload := func(id, providerID string, rev int) map[string]any {
		return map[string]any{"id": id, "name": "Relay account", "base_url": "https://relay.invalid/v1", "provider": providerID, "revision": rev}
	}
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, list}, {http.MethodPost, list}, {http.MethodPut, update},
	} {
		body := payload("west-account", "shared-relay", 0)
		if code, _, _ := e.do(route.method, route.path, "", body); code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s returned %d", route.method, route.path, code)
		}
		if code, _, _ := e.do(route.method, route.path, "ka", body); code != http.StatusForbidden {
			t.Fatalf("personal key %s %s returned %d", route.method, route.path, code)
		}
		if code, _, _ := e.doAdminCookie(route.method, route.path, member, body); code != http.StatusForbidden {
			t.Fatalf("member %s %s returned %d", route.method, route.path, code)
		}
	}

	for _, id := range []string{"west-account", "east-account"} {
		code, result, raw := e.doAdminCookie(http.MethodPost, list, admin, payload(id, "shared-relay", 0))
		if code != http.StatusCreated || result["provider"] != "shared-relay" {
			t.Fatalf("create %s returned %d: %s", id, code, raw)
		}
	}
	if code, _, raw := e.doAdminCookie(http.MethodGet, list, admin, nil); code != http.StatusOK ||
		strings.Count(raw, `"provider": "shared-relay"`) != 2 {
		t.Fatalf("list returned %d: %s", code, raw)
	}

	for _, value := range []string{"", "x", "UPPER", "bad_id", strings.Repeat("p", 33)} {
		code, result, raw := e.doAdminCookie(http.MethodPut, update, admin, payload("west-account", value, 1))
		errBody, _ := result["error"].(map[string]any)
		if code != http.StatusBadRequest || errBody["code"] != "invalid_request" ||
			errBody["next_step"] != "Use 2 to 32 lowercase letters, digits, or hyphens for the provider ID." {
			t.Fatalf("invalid provider was not rejected with catalog error: %d %s", code, raw)
		}
	}
	if code, result, raw := e.doAdminCookie(http.MethodPut, update, admin, payload("west-account", "renamed", 1)); code != http.StatusOK ||
		result["provider"] != "renamed" || result["revision"] != 2.0 {
		t.Fatalf("update returned %d: %s", code, raw)
	}
	if code, _, raw := e.doAdminCookie(http.MethodPut, update, admin, payload("west-account", "stale-write", 1)); code != http.StatusConflict {
		t.Fatalf("stale update returned %d: %s", code, raw)
	}
	rows, err := e.g.Access.SQLiteStore().ListChannels(context.Background())
	if err != nil || len(rows) != 2 || rows[1].ID != "west-account" || rows[1].ProviderID != "renamed" || rows[1].Revision != 2 {
		t.Fatalf("failed writes changed saved accounts: %+v (%v)", rows, err)
	}
	code, result, raw := e.doAdminCookie(http.MethodGet, "/admin/api/audit?kind=config&target_id=west-account", admin, nil)
	events, _ := result["config_events"].([]any)
	if code != http.StatusOK || len(events) != 2 {
		t.Fatalf("expected one audit per successful write: %d %s", code, raw)
	}
	fields, _ := events[0].(map[string]any)["changed_fields"].([]any)
	if !slices.Contains(fields, any("provider")) {
		t.Fatalf("audit omitted the changed provider field: %s", raw)
	}
}

func connectionTestGateway(t *testing.T) *Gateway {
	t.Helper()
	cfg := &config.Config{Database: filepath.Join(t.TempDir(), "tollarch.db")}
	g := New(cfg, nil, nil, catalog.New())
	if err := g.Access.UseStore(cfg.Database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	return g
}

func TestSharedConnectionDeploymentEdits(t *testing.T) {
	g := connectionTestGateway(t)
	base := Connection{ID: "lab", Name: "Shared", BaseURL: "https://models.example/v1"}
	conn, err := g.saveConnection(base, true)
	if err != nil || conn.Revision != 1 || conn.Deployments == nil {
		t.Fatalf("empty connection: %+v %v", conn, err)
	}
	d1 := Deployment{ID: "lab", Name: "Chat", Protocol: "openai-chat", PublicModel: "public", UpstreamModel: "one", InputModalities: []string{"text"}}
	d2 := Deployment{ID: "language", Name: "Messages", Protocol: "anthropic", PublicModel: "language", UpstreamModel: "two", BasePath: "/anthropic"}
	conn.Deployments = []Deployment{d1, d2}
	conn, err = g.saveConnection(conn, false)
	if err != nil || conn.Revision != 2 || conn.Deployments[0].Revision != 1 || conn.Deployments[1].Revision != 1 {
		t.Fatalf("new deployments: %+v %v", conn, err)
	}
	setBase := conn.clone()
	setBase.BaseURL = "https://models.example/openai/v1"
	conn, err = g.saveConnection(setBase, false)
	if err != nil || conn.Revision != 3 || conn.Deployments[0].Revision != 2 || conn.Deployments[1].Revision != 1 {
		t.Fatalf("only the inherited endpoint should change: %+v %v", conn, err)
	}
	setBase = conn.clone()
	setBase.CredentialEnv = "TOLLARCH_CHANNEL_KEY_GROUP"
	conn, err = g.saveConnection(setBase, false)
	if err != nil || conn.Deployments[0].Revision != 3 || conn.Deployments[1].Revision != 2 {
		t.Fatalf("credential changes must invalidate all deployments: %+v %v", conn, err)
	}
	if err := g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	before := g.listConnections()
	for _, tc := range []struct {
		update func(*Connection)
		want   error
	}{
		{func(c *Connection) { c.Deployments = c.Deployments[:1] }, errBadRequest},
		{func(c *Connection) { c.Deployments[0].Revision-- }, channelConflict},
		{func(c *Connection) { c.Deployments[1].ID = c.Deployments[0].ID }, channelConflict},
		{func(c *Connection) { c.CredentialEnv = "TOLLARCH_CHANNEL_KEY_OPENAI" }, errBadRequest},
		{func(c *Connection) { c.Deployments = append(c.Deployments, Deployment{ID: "new", Enabled: true}) }, errBadRequest},
	} {
		change := conn.clone()
		tc.update(&change)
		if _, err := g.saveConnection(change, false); !errors.Is(err, tc.want) {
			t.Errorf("expected %v, got %v", tc.want, err)
		}
	}
	for _, bad := range []string{"https://other.example", "//other.example", "bad", "/x?query", "/a#fragment", "/%2e%2e", "/../out", "/a//b", "/a\\b", "/a b"} {
		change := conn.clone()
		change.Deployments[1].BasePath = bad
		if _, err := g.saveConnection(change, false); !errors.Is(err, errBadRequest) {
			t.Errorf("invalid path %q: %v", bad, err)
		}
	}
	conn.Deployments[0].InputModalities[0] = "image"
	if !reflect.DeepEqual(before, g.listConnections()) {
		t.Fatal("rejected edit or mutation of a returned value affected in-memory settings")
	}
	if err := g.LoadChannels(); err != nil || !reflect.DeepEqual(before, g.listConnections()) {
		t.Fatalf("rejected edit or mutation of a returned value affected persisted settings: %v", err)
	}
	legacy := g.channels.snapshot()[1] // public Chat deployment
	legacy.BaseURL = "https://independent.example/v1"
	isolated, err := g.saveChannel(legacy, false)
	if err != nil || isolated.ID != "lab" || isolated.ConnectionID != "lab-2" || isolated.Revision != legacy.Revision+1 {
		t.Fatalf("unexpected legacy split: %+v %v", isolated, err)
	}
	if _, err := g.saveConnection(before[0], false); !errors.Is(err, channelConflict) {
		t.Errorf("parent revision survived legacy split: %v", err)
	}
	conns := g.listConnections()
	if len(conns) != 2 || conns[0].Revision != before[0].Revision+1 || conns[0].Deployments[0].ID != "language" || conns[0].Deployments[0].Revision != 2 {
		t.Fatalf("unexpected sibling change after split: %+v", conns)
	}
}

func TestSharedConnectionCASAndAtomicFailure(t *testing.T) {
	g := connectionTestGateway(t)
	d := Deployment{ID: "one", Name: "Route", Protocol: "openai-chat", PublicModel: "team", UpstreamModel: "v1"}
	conn, err := g.saveConnection(Connection{ID: "lab", Name: "Lab", BaseURL: "https://models.example", Deployments: []Deployment{d}}, true)
	if err != nil {
		t.Fatal(err)
	}
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			edit := conn.clone()
			edit.Deployments[0].UpstreamModel = fmt.Sprintf("v%d", i+2)
			if _, err := g.saveConnection(edit, false); err == nil {
				winners.Add(1)
			} else if !errors.Is(err, channelConflict) {
				t.Errorf("unexpected concurrent error: %v", err)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("%d edits accepted on one revision", winners.Load())
	}
	before := g.listConnections()
	if before[0].Revision != 2 || before[0].Deployments[0].Revision != 2 {
		t.Fatalf("wrong revisions: %+v", before)
	}
	if _, err := g.Access.SQLiteStore().DB().Exec(`INSERT INTO channel_feature_probes (deployment_id, probes_json) VALUES ('one', '{corrupt')`); err != nil {
		t.Fatal(err)
	}
	if err := g.LoadChannels(); err == nil || !reflect.DeepEqual(before, g.listConnections()) {
		t.Fatal("corrupt database probe payload replaced active connections")
	}
	if _, err := g.Access.SQLiteStore().DB().Exec(`DELETE FROM channel_feature_probes WHERE deployment_id = 'one'`); err != nil {
		t.Fatal(err)
	}
	if err := g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	edit := before[0].clone()
	edit.Name = "Should not persist"
	if _, err := g.saveConnection(edit, false); err == nil || !reflect.DeepEqual(before, g.listConnections()) {
		t.Fatal("failed persistence published partial changes")
	}
}

func TestRoutingSaveChecksAllAccounts(t *testing.T) {
	testRoutingSaveChecksAllAccounts(t, newConsentEnv(t))
}

func TestPostgresRoutingSaveChecksAllAccounts(t *testing.T) {
	testRoutingSaveChecksAllAccounts(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

func testRoutingSaveChecksAllAccounts(t *testing.T, first *consentEnv) {
	first.account("east", "paygo", "east-m", 0)
	first.account("west", "paygo", "west-m", 0)
	stale := first.replica()
	update := func(e *consentEnv, id string, status int) {
		t.Helper()
		body := e.conn(id)
		body["name"] = "new " + id
		e.admin(http.MethodPut, "/admin/api/connections/"+id, body, status)
	}

	update(first, "east", http.StatusOK)
	update(stale, "west", http.StatusConflict)
	fresh := first.replica()
	if east := fresh.conn("east"); east["name"] != "new east" || east["revision"] != float64(2) {
		t.Fatalf("lost the first edit: name=%v revision=%v", east["name"], east["revision"])
	}
	if west := fresh.conn("west"); west["name"] != "west" || west["revision"] != float64(1) {
		t.Fatalf("stale edit persisted: name=%v revision=%v", west["name"], west["revision"])
	}
	var edits int
	if err := first.g.configRepo().WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow("SELECT COUNT(*) FROM audit_events WHERE action='connection.update'").Scan(&edits)
	}); err != nil || edits != 1 {
		t.Fatalf("want exactly one audited edit, got %d: %v", edits, err)
	}

	// A new account is absent from every revision that the old replica knows.
	first.account("north", "paygo", "north-m", 0)
	update(fresh, "west", http.StatusConflict)
	reloaded := first.replica()
	reloaded.conn("north")
	update(reloaded, "west", http.StatusOK)
}

func TestRoutingSaveChecksDirectoryAndProxies(t *testing.T) {
	first := newConsentEnv(t)
	first.account("east", "paygo", "east-m", 0)
	first.account("west", "paygo", "west-m", 0)
	reject := func(stale *consentEnv) {
		t.Helper()
		edit := stale.conn("west")
		edit["name"] = "changed"
		stale.admin(http.MethodPut, "/admin/api/connections/west", edit, http.StatusConflict)
	}
	stale := first.replica()
	if err := first.g.persistSyncState(t.Context(), "east", 1, &connectionSyncState{}, access.AuditEvent{Action: "connection.sync"}); err != nil {
		t.Fatal(err)
	}
	reject(stale)
	stale = first.replica()
	input := proxyInput{proxySpec: proxySpec{Name: "Shared", Scheme: "http", Address: "example.test:8080"}}
	view, err := first.g.saveProxy("proxy-shared", input, true)
	if err != nil {
		t.Fatal(err)
	}
	reject(stale)
	stale = first.replica()
	input.Revision = view.Revision
	input.Name = "Updated"
	if _, err := first.g.saveProxy("proxy-shared", input, false); err != nil {
		t.Fatal(err)
	}
	reject(stale)
	stale = first.replica()
	if err := first.g.deleteProxy("proxy-shared", view.Revision+1); err != nil {
		t.Fatal(err)
	}
	reject(stale)
}
