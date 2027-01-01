package gateway

import (
	"context"
	"database/sql"
	"net/http"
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
