package gateway

import (
	"context"
	"database/sql"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

type disableOnLedgerRead struct {
	store     *access.SQLiteStore
	switchOff func()
}

func (s *disableOnLedgerRead) beforeRead() {
	if off := s.switchOff; off != nil {
		s.switchOff = nil
		off()
	}
}

func (s *disableOnLedgerRead) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.beforeRead()
	return s.store.WithTx(ctx, fn)
}

func (s *disableOnLedgerRead) RequestEventRows(ctx context.Context, from, through time.Time) (*sql.Rows, error) {
	s.beforeRead()
	return s.store.RequestEventRows(ctx, from, through)
}

func TestProviderDisabledAtSharesRouteSnapshot(t *testing.T) {
	for _, path := range []string{"flows", "events"} {
		t.Run(path, func(t *testing.T) {
			catalogTestSealKey(t)
			e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
			rowAccount(t, e, admin, "rows", newSupplierUpstream(t).URL+"/v1")
			off := func(model string) {
				t.Helper()
				if err := e.g.switchSupplier(refsOf(t, e, "rows", model), false, e.g.defaultAuditActor()); err != nil {
					t.Fatal(err)
				}
			}
			off("model-a")
			store := &disableOnLedgerRead{store: e.g.Access.SQLiteStore()}
			ledger, err := meter.NewWithStore(store)
			if err != nil {
				t.Fatal(err)
			}
			e.g.Ledger = ledger
			store.switchOff = func() { off("model-b") }
			get := func() map[string]any {
				t.Helper()
				code, body, raw := e.doAdminCookie(http.MethodGet, "/admin/api/stats/"+path, admin, nil)
				if code != http.StatusOK {
					t.Fatalf("%d %s", code, raw)
				}
				return body
			}
			body := get()
			if store.switchOff != nil {
				t.Fatal("ledger was not read")
			}
			p := dsProvider(t, body, "rows")
			alert := dsAlert(body, "rows", "model-b")
			if (p["state"] == "disabled") != (alert != nil) || (alert != nil && p["disabled_at"] != alert["disabled_at"]) {
				t.Errorf("inconsistent provider and route during update: %v %v", p, alert)
			}
			at := liveDeployments(t, e, "rows", "model-b")[0].DisabledAt
			if at == nil {
				t.Fatal("missing route timestamp")
			}
			body = get()
			dsCheckDisabledAt(t, "provider", dsProvider(t, body, "rows"), at)
			dsCheckDisabledAt(t, "model", dsAlert(body, "rows", "model-b"), at)
		})
	}
}

func TestModelDisabledAtStaysUnknownAfterReplacingLegacyRoute(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, _ := newVaultTestEnv(t, dir, true)
	rowAccount(t, e, admin, "rows", newSupplierUpstream(t).URL+"/v1")
	dsPutEnabled(t, e, admin, "rows", "rows-b-chat", false)
	// Simulate an upgrade from before gateway timestamps were recorded.
	store := e.g.Access.SQLiteStore()
	for _, query := range []string{"DELETE FROM deployments_disabled_at", "DELETE FROM channel_disabled_at"} {
		if _, err := store.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	restart := func() {
		t.Helper()
		if err := e.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
		e, admin, _ = newVaultTestEnv(t, dir, true)
	}
	check := func(label string) {
		t.Helper()
		alert := dsAlert(dsFlowBody(t, e, admin), "rows", "model-b")
		if alert["state"] != "disabled" {
			t.Fatalf("%s: missing disabled alert: %v", label, alert)
		}
		dsCheckDisabledAt(t, label, alert, nil)
	}
	restart()
	check("upgraded")
	conn := mustConnection(t, e, "rows")
	conn.Deployments = append(conn.Deployments, Deployment{ID: "other-format", Name: "model-b", Protocol: "openai-responses", PublicModel: "model-b", UpstreamModel: "model-b"})
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatal(err)
	}
	check("another route created off")
	conn = mustConnection(t, e, "rows")
	for i, d := range conn.Deployments {
		if d.ID == "rows-b-chat" {
			conn.Deployments[i].PublicModel = "other"
		}
	}
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatal(err)
	}
	check("original route moved")
	restart()
	check("restarted")
	dsPutEnabled(t, e, admin, "rows", "other-format", true)
	dsPutEnabled(t, e, admin, "rows", "other-format", false)
	route := liveDeployments(t, e, "rows", "model-b")[0]
	if route.DisabledAt == nil {
		t.Fatal("no time for a new disable")
	}
	dsCheckDisabledAt(t, "after a real switch", dsAlert(dsFlowBody(t, e, admin), "rows", "model-b"), route.DisabledAt)
}

func TestProviderDisabledAtMatchesArchiveOnAdvancingClock(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	var ticks atomic.Int64
	start := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Minute) })
	rowAccount(t, e, admin, "rows", newSupplierUpstream(t).URL+"/v1")
	actor := e.g.defaultAuditActor()
	if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-a"), false, actor); err != nil {
		t.Fatal(err)
	}
	if err := e.g.archiveRoutes(refsOf(t, e, "rows", "model-b"), actor); err != nil {
		t.Fatal(err)
	}
	var archived *time.Time
	for _, d := range mustConnection(t, e, "rows").Deployments {
		if d.ID == "rows-b-chat" {
			archived = d.archivedAt
		}
	}
	if archived == nil {
		t.Fatal("last route missing archive time")
	}
	dsCheckDisabledAt(t, "after archive", dsProvider(t, dsFlowBody(t, e, admin), "rows"), archived)
}

func TestProviderDisabledAtMatchesCreationOnAdvancingClock(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	var ticks atomic.Int64
	start := time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return start.Add(time.Duration(ticks.Add(1)) * time.Minute) })
	code, view, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, map[string]any{
		"id": "created-off", "name": "Created off", "base_url": "https://relay.example.test/v1", "provider": "custom-relay",
		"proxy": "direct", "api_key": "test-off-only",
		"deployments": []map[string]any{{"id": "route-off", "name": "Off", "public_model": "model-a", "upstream_model": "model-a", "protocol": "openai-chat", "enabled": false}},
	})
	if code != http.StatusCreated {
		t.Fatal(code, raw)
	}
	c := mustConnection(t, e, "created-off")
	if c.createdAt.IsZero() {
		t.Fatal("missing account creation time")
	}
	dsCheckDisabledAt(t, "route created off", viewDeployment(t, view, "route-off"), &c.createdAt)
	body := dsFlowBody(t, e, admin)
	dsCheckDisabledAt(t, "account created off", dsProvider(t, body, c.ID), &c.createdAt)
	dsCheckDisabledAt(t, "model created off", dsAlert(body, c.ID, "model-a"), &c.createdAt)
}
