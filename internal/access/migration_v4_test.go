package access

import (
	"database/sql"
	"errors"
	"testing"

	"github.com/caoergou/tollarch/internal/db"
)

func TestMigrationV4EstimateDefaults(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenSQLiteStore(dir)
	mustUpgrade(t, err)
	_, err = s.DB().Exec("INSERT INTO ledger_events(id, request_id, status, created_at) VALUES ('new', 'new', 'ok', '')")
	mustUpgrade(t, err)
	var flag int
	mustUpgrade(t, s.DB().QueryRow("SELECT cost_estimated FROM ledger_events WHERE id='new'").Scan(&flag))
	if flag != 0 {
		t.Fatalf("fresh row marked estimated: %d", flag)
	}
	checkSchemaVersion(t, s.DB(), 4)
	mustUpgrade(t, s.Close())
}

func seedBeforeEstimates(t *testing.T, pool *sql.DB, dialect db.Dialect) {
	t.Helper()
	for _, stmt := range []string{
		"ALTER TABLE ledger_events DROP COLUMN cost_estimated",
		"DELETE FROM tollarch_upgrade_metadata WHERE name='minimum_program_4'",
		"UPDATE schema_migrations SET version=3 WHERE id=1",
		"INSERT INTO ledger_events(id, request_id, status, created_at, microdollars, currency, price_source) VALUES ('old', 'before', 'ok', '', 37, 'USD', 'rate_card')",
	} {
		_, err := pool.Exec(stmt)
		mustUpgrade(t, err)
	}
	if dialect == db.DialectSQLite {
		_, err := pool.Exec("PRAGMA user_version=3")
		mustUpgrade(t, err)
	}
}

func checkEstimateUpgrade(t *testing.T, pool *sql.DB) {
	t.Helper()
	var version, flag, amount int
	var minimum string
	mustUpgrade(t, pool.QueryRow("SELECT version FROM schema_migrations WHERE id=1").Scan(&version))
	mustUpgrade(t, pool.QueryRow("SELECT value FROM tollarch_upgrade_metadata WHERE name='minimum_program_4'").Scan(&minimum))
	mustUpgrade(t, pool.QueryRow("SELECT cost_estimated, microdollars FROM ledger_events WHERE request_id='before'").Scan(&flag, &amount))
	if version != 4 || minimum != "v0.1.0" || flag != 0 || amount != 37 {
		t.Fatalf("upgrade: version %d, minimum %q, estimated %d, amount %d", version, minimum, flag, amount)
	}
}

func TestMigrationV4EstimateSQLite(t *testing.T) {
	dir := t.TempDir()
	s, err := OpenSQLiteStore(dir)
	mustUpgrade(t, err)
	seedBeforeEstimates(t, s.DB(), db.DialectSQLite)
	mustUpgrade(t, s.Close())
	s, err = OpenSQLiteStore(dir)
	mustUpgrade(t, err)
	defer s.Close()
	checkSchemaVersion(t, s.DB(), 4)
	checkEstimateUpgrade(t, s.DB())
}

func TestMigrationV4EstimateSQLiteTarget(t *testing.T) {
	s, err := OpenSQLiteStore("")
	mustUpgrade(t, err)
	defer s.Close()
	seedBeforeEstimates(t, s.DB(), db.DialectSQLite)
	mustUpgrade(t, ApplyTargetSchema(t.Context(), db.DialectSQLite, s.DB()))
	checkSchemaVersion(t, s.DB(), 4)
	checkEstimateUpgrade(t, s.DB())
}

func TestMigrationV4EstimatePostgres(t *testing.T) {
	pool, err := db.OpenPostgresPool(postgresAccessTestDSN(t), db.PGPoolConfig{})
	mustUpgrade(t, err)
	defer pool.Close()
	mustUpgrade(t, ApplyTargetSchema(t.Context(), db.DialectPostgres, pool))
	seedBeforeEstimates(t, pool, db.DialectPostgres)
	mustUpgrade(t, ApplyTargetSchema(t.Context(), db.DialectPostgres, pool))
	checkEstimateUpgrade(t, pool)
}

func TestSettlementEstimateSurvivesRestart(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		dir := t.TempDir()
		checkEstimateRestart(t, func() (*SQLiteStore, error) { return OpenSQLiteStore(dir) })
	})
	t.Run("postgres", func(t *testing.T) {
		dsn := postgresAccessTestDSN(t)
		checkEstimateRestart(t, func() (*SQLiteStore, error) {
			return OpenPostgresStore(t.Context(), dsn, db.PGPoolConfig{})
		})
	})
}

func checkEstimateRestart(t *testing.T, open func() (*SQLiteStore, error)) {
	t.Helper()
	ctx := t.Context()
	s, err := open()
	mustUpgrade(t, err)
	cases := []struct {
		request            string
		amount             int64
		estimated, pending bool
	}{
		{"estimate", 37, true, false},
		{"zero", 0, true, false},
		{"reported", 37, false, false},
		{"unpriced", 37, true, true},
	}
	for _, tc := range cases {
		id, err := s.InsertAttemptIntent(ctx, AttemptIntent{RequestID: tc.request, UserID: "alice"})
		mustUpgrade(t, err)
		settle := AttemptSettlement{ID: id, Status: "aborted", Microdollars: &tc.amount, Currency: "USD", PriceSource: "rate_card", CostEstimated: tc.estimated, CostPending: tc.pending}
		mustUpgrade(t, s.SettleAttempt(ctx, settle))
		settle.CostEstimated = !tc.estimated
		if err := s.SettleAttempt(ctx, settle); !errors.Is(err, ErrAttemptAlreadySettled) {
			t.Fatalf("repeat settlement for %s: %v", tc.request, err)
		}
	}
	mustUpgrade(t, s.Close())
	s, err = open()
	mustUpgrade(t, err)
	defer s.Close()
	for _, tc := range cases {
		var marker int
		mustUpgrade(t, s.DB().QueryRow(s.rebind("SELECT cost_estimated FROM ledger_events WHERE request_id=?"), tc.request).Scan(&marker))
		rows, err := s.QueryUsageHistory(ctx, UsageFilter{RequestID: tc.request})
		mustUpgrade(t, err)
		if len(rows) != 1 {
			t.Fatalf("got %d rows for %s", len(rows), tc.request)
		}
		ev := rows[0]
		want := tc.estimated && !tc.pending
		if marker != boolToInt(want) || ev.CostEstimated != want || ev.CostPending != tc.pending ||
			ev.RequestID != tc.request || ev.Status != "aborted" || ev.UserID != "alice" ||
			(tc.pending && ev.Microdollars != nil) ||
			(!tc.pending && (ev.Microdollars == nil || *ev.Microdollars != tc.amount || ev.SettledCostMicros != tc.amount || ev.Currency != "USD")) {
			t.Errorf("%s after restart: stored flag %d, event %+v", tc.request, marker, ev)
		}
	}
	// The marker alone cannot turn a missing amount into an estimate.
	_, err = s.DB().Exec("UPDATE ledger_events SET cost_estimated=1 WHERE request_id='unpriced'")
	mustUpgrade(t, err)
	rows, err := s.QueryUsageHistory(ctx, UsageFilter{RequestID: "unpriced"})
	if err != nil || len(rows) != 1 || rows[0].CostEstimated || !rows[0].CostPending || rows[0].Microdollars != nil {
		t.Fatalf("stale marker changed unknown cost: %+v, %v", rows, err)
	}
}
