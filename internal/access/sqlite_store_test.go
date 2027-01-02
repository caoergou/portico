package access

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func TestW1B_SQLiteWALAndLock(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	ctx := context.Background()

	store1, err := OpenSQLiteStore(dataDir)
	if err != nil {
		t.Fatalf("OpenSQLiteStore(store1): %v", err)
	}
	t.Cleanup(func() { _ = store1.Close() })

	mode, err := store1.JournalMode()
	if err != nil {
		t.Fatalf("JournalMode: %v", err)
	}
	if mode != "wal" {
		t.Fatalf("expected journal_mode=wal, got %q", mode)
	}

	// Verify directory and file permissions meet SB-40 (0700 dir, 0600 files).
	if info, err := os.Stat(dataDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("dataDir perm = %v, err = %v", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(filepath.Join(dataDir, "tollarch.db")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("tollarch.db perm = %v, err = %v", info.Mode().Perm(), err)
	}

	intentID, err := store1.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID:      "req-lock-1",
		UserID:         "alice",
		Capability:     "model:managed/team-code",
		RequestedModel: "team-code",
	})
	if err != nil {
		t.Fatalf("InsertAttemptIntent: %v", err)
	}

	// Second instance opening the same data directory must be rejected by the exclusive lock.
	store2, err := OpenSQLiteStore(dataDir)
	if !errors.Is(err, ErrStoreLocked) {
		if store2 != nil {
			_ = store2.Close()
		}
		t.Fatalf("expected ErrStoreLocked for second instance, got store=%v err=%v", store2, err)
	}
	svc2 := New(&config.Config{})
	if err := svc2.UseStore(filepath.Join(dataDir, "state.json")); !errors.Is(err, ErrStoreLocked) {
		_ = svc2.Close()
		t.Fatalf("expected ErrStoreLocked for second Service.UseStore, got %v", err)
	}

	// First instance must remain healthy and uncorrupted.
	zeroCost := int64(0)
	inTok, outTok := int64(12), int64(8)
	if err := store1.SettleAttempt(ctx, AttemptSettlement{
		ID:           intentID,
		Status:       "succeeded",
		InputTokens:  &inTok,
		OutputTokens: &outTok,
		Microdollars: &zeroCost,
		Currency:     "USD",
		PriceSource:  "rate_card",
	}); err != nil {
		t.Fatalf("SettleAttempt on store1 after lock rejection: %v", err)
	}

	if err := store1.Close(); err != nil {
		t.Fatalf("store1.Close: %v", err)
	}

	// After releasing the lock, a new instance opens cleanly and sees the persisted row.
	store3, err := OpenSQLiteStore(dataDir)
	if err != nil {
		t.Fatalf("OpenSQLiteStore(store3) after store1.Close: %v", err)
	}
	defer store3.Close()

	rows, err := store3.QueryUsageHistory(ctx, UsageFilter{RequestID: "req-lock-1"})
	if err != nil {
		t.Fatalf("QueryUsageHistory: %v", err)
	}
	if len(rows) != 1 || rows[0].Status != "succeeded" || rows[0].Microdollars == nil || *rows[0].Microdollars != 0 {
		t.Fatalf("unexpected rows after reopen: %+v", rows)
	}
}

func TestPricedFailureSettlementKeepsKnownCost(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	id, err := store.InsertAttemptIntent(ctx, AttemptIntent{RequestID: "priced-error", UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	amount := int64(125)
	http429 := 429
	if err := store.SettleAttempt(ctx, AttemptSettlement{
		ID: id, Status: "error", HTTPStatus: &http429, Microdollars: &amount,
		Currency: "USD", PriceSource: "rate_card",
	}); err != nil {
		t.Fatal(err)
	}
	rows, err := store.QueryUsageHistory(ctx, UsageFilter{RequestID: "priced-error"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("priced failure history: %+v, %v", rows, err)
	}
	row := rows[0]
	if row.Status != "error" || row.Microdollars == nil || *row.Microdollars != 125 || row.CostPending || row.PriceSource != "rate_card" || row.Currency != "USD" {
		t.Fatalf("priced failure lost its settled cost: %+v", row)
	}
}

func TestW1B_ReservedEvolutionColumns(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer store.Close()

	type colSpec struct {
		notNull bool
		dflt    string
	}
	checkColumns := func(table string, expected map[string]colSpec) {
		t.Helper()
		rows, err := store.DB().Query("PRAGMA table_info(" + table + ");")
		if err != nil {
			t.Fatalf("PRAGMA table_info(%s): %v", table, err)
		}
		defer rows.Close()
		found := map[string]colSpec{}
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull, pk int
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			found[name] = colSpec{notNull: notnull != 0, dflt: dflt.String}
		}
		for col, want := range expected {
			got, ok := found[col]
			if !ok {
				t.Fatalf("table %s missing expected column %q", table, col)
			}
			if got.notNull != want.notNull {
				t.Fatalf("table %s.%s notNull=%v, want %v", table, col, got.notNull, want.notNull)
			}
			if want.dflt != "" && got.dflt != want.dflt {
				t.Fatalf("table %s.%s default=%q, want %q", table, col, got.dflt, want.dflt)
			}
		}
	}

	checkColumns("principals", map[string]colSpec{
		"principal_kind":   {notNull: true, dflt: "'human'"},
		"billing_group_id": {notNull: false},
		"run_id":           {notNull: false},
	})
	checkColumns("groups", map[string]colSpec{
		"shared_pool_currency": {notNull: true, dflt: "'USD'"},
	})
	checkColumns("api_keys", map[string]colSpec{
		"prefix":              {notNull: true},
		"crc32_valid":         {notNull: true, dflt: "0"},
		"revoked_at":          {notNull: false},
		"expires_at":          {notNull: false},
		"billing_group_id":    {notNull: false},
		"principal_kind":      {notNull: true, dflt: "'human'"},
		"sub_budget_currency": {notNull: true, dflt: "'USD'"},
	})
	checkColumns("channels", map[string]colSpec{
		"rate_card_id":             {notNull: false},
		"weight":                   {notNull: true, dflt: "1"},
		"soft_budget_microdollars": {notNull: false},
	})
	checkColumns("deployments", map[string]colSpec{
		"rate_card_id":             {notNull: false},
		"weight":                   {notNull: true, dflt: "1"},
		"soft_budget_microdollars": {notNull: false},
	})
	checkColumns("ledger_events", map[string]colSpec{
		"id":               {notNull: true},
		"request_id":       {notNull: true},
		"status":           {notNull: true},
		"microdollars":     {notNull: false},
		"principal_kind":   {notNull: false},
		"billing_group_id": {notNull: false},
		"run_id":           {notNull: false},
	})
	checkColumns("audit_events", map[string]colSpec{
		"id":               {notNull: true},
		"actor":            {notNull: true},
		"action":           {notNull: true},
		"principal_kind":   {notNull: false},
		"billing_group_id": {notNull: false},
		"run_id":           {notNull: false},
	})

	// Insert principal with NULL billing_group_id and run_id (must not error) and default principal_kind.
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`
		INSERT INTO principals (id, name, created_at, updated_at) VALUES ('alice', 'Alice', ?, ?)
	`, now, now); err != nil {
		t.Fatalf("insert principal with null reserved columns: %v", err)
	}
	var pKind string
	var billingGroupID, runID sql.NullString
	if err := store.DB().QueryRow(`SELECT principal_kind, billing_group_id, run_id FROM principals WHERE id='alice'`).Scan(&pKind, &billingGroupID, &runID); err != nil {
		t.Fatal(err)
	}
	if pKind != "human" || billingGroupID.Valid || runID.Valid {
		t.Fatalf("unexpected principal defaults: kind=%q billing_group=%v run=%v", pKind, billingGroupID, runID)
	}

	// Test two-phase ledger intent/settlement with NULL reserved columns vs populated columns,
	// INV-03 (unknown nil vs explicit 0), and INV-04 (monotonic token counts).
	idNull, err := store.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID:      "req-null-cols",
		UserID:         "alice",
		Capability:     "model:managed/chat",
		RequestedModel: "chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Unknown price settlement: Microdollars=nil must persist NULL and cost_pending=1.
	in1, out1 := int64(100), int64(40)
	if err := store.SettleAttempt(ctx, AttemptSettlement{
		ID:           idNull,
		Status:       "succeeded",
		InputTokens:  &in1,
		OutputTokens: &out1,
		Microdollars: nil,
		PriceSource:  "unknown",
	}); err != nil {
		t.Fatal(err)
	}
	// Re-settling an already settled row must return ErrAttemptAlreadySettled (S2).
	smallerIn := int64(25)
	if err := store.SettleAttempt(ctx, AttemptSettlement{
		ID:           idNull,
		Status:       "succeeded",
		InputTokens:  &smallerIn,
		Microdollars: nil,
		PriceSource:  "unknown",
	}); !errors.Is(err, ErrAttemptAlreadySettled) {
		t.Fatalf("expected ErrAttemptAlreadySettled on duplicate settle, got %v", err)
	}

	// Negative token count must remain NULL rather than turning unknown into known 0 (S2 / billing B1).
	idNeg, err := store.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID:      "req-neg-tok",
		UserID:         "alice",
		Capability:     "model:managed/chat",
		RequestedModel: "chat",
	})
	if err != nil {
		t.Fatal(err)
	}
	negTok := int64(-5)
	if err := store.SettleAttempt(ctx, AttemptSettlement{
		ID:          idNeg,
		Status:      "error",
		InputTokens: &negTok,
		PriceSource: "unknown",
	}); err != nil {
		t.Fatal(err)
	}
	negRows, err := store.QueryUsageHistory(ctx, UsageFilter{RequestID: "req-neg-tok"})
	if err != nil || len(negRows) != 1 || negRows[0].InputTokens != nil {
		t.Fatalf("negative token count must keep InputTokens nil, got %+v err=%v", negRows, err)
	}

	// All numbered forward migrations must run.
	if ver, err := store.SchemaVersion(); err != nil || ver != TargetSchemaVersion() {
		t.Fatalf("expected SchemaVersion=%d, got ver=%d err=%v", TargetSchemaVersion(), ver, err)
	}

	kindBot := "service_account"
	groupEng := "team_platform"
	runSub := "run_subagent_01"
	idPopulated, err := store.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID:      "req-populated-cols",
		UserID:         "bot-1",
		Capability:     "model:managed/chat",
		RequestedModel: "chat",
		PrincipalKind:  &kindBot,
		BillingGroupID: &groupEng,
		RunID:          &runSub,
	})
	if err != nil {
		t.Fatal(err)
	}
	explicitFree := int64(0)
	if err := store.SettleAttempt(ctx, AttemptSettlement{
		ID:           idPopulated,
		Status:       "succeeded",
		InputTokens:  &in1,
		OutputTokens: &out1,
		Microdollars: &explicitFree,
		Currency:     "USD",
		PriceSource:  "rate_card",
	}); err != nil {
		t.Fatal(err)
	}

	nullRows, err := store.QueryUsageHistory(ctx, UsageFilter{RequestID: "req-null-cols"})
	if err != nil || len(nullRows) != 1 {
		t.Fatalf("QueryUsageHistory(null): len=%d err=%v", len(nullRows), err)
	}
	if nullRows[0].Microdollars != nil || !nullRows[0].CostPending || *nullRows[0].InputTokens != 100 || nullRows[0].BillingGroupID != nil || nullRows[0].RunID != nil {
		t.Fatalf("unexpected null-col ledger row: %+v", nullRows[0])
	}

	popRows, err := store.QueryUsageHistory(ctx, UsageFilter{BillingGroupID: groupEng, RunID: runSub})
	if err != nil || len(popRows) != 1 {
		t.Fatalf("QueryUsageHistory(populated): len=%d err=%v", len(popRows), err)
	}
	if popRows[0].Microdollars == nil || *popRows[0].Microdollars != 0 || popRows[0].CostPending || *popRows[0].PrincipalKind != kindBot {
		t.Fatalf("unexpected populated ledger row: %+v", popRows[0])
	}

	// Test audit_events insert, query, and transactional rollback (INV-18).
	if _, err := store.InsertAuditEvent(ctx, AuditEvent{
		RequestID:     "req-aud-1",
		Actor:         "admin",
		AuthMethod:    "oidc_session",
		Action:        "channel.update",
		TargetKind:    "channel",
		TargetID:      "ch-1",
		ChangedFields: []string{"weight", "rate_card_id"},
		Summary:       "updated weight",
	}); err != nil {
		t.Fatalf("InsertAuditEvent: %v", err)
	}

	boom := errors.New("simulated tx failure")
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := store.InsertAuditEventTx(ctx, tx, AuditEvent{
			RequestID: "req-aud-rolled-back",
			Actor:     "admin",
			Action:    "channel.delete",
			TargetID:  "ch-1",
		}); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected boom rollback error, got %v", err)
	}

	audits, err := store.QueryAuditEvents(ctx, AuditQuery{})
	if err != nil {
		t.Fatalf("QueryAuditEvents: %v", err)
	}
	if len(audits) != 1 || audits[0].RequestID != "req-aud-1" || len(audits[0].ChangedFields) != 2 {
		t.Fatalf("unexpected audit events after rollback test: %+v", audits)
	}

	// Atomic UpsertChannelTx + InsertAuditEventTx must commit together and roll back together (S5.3 / INV-18).
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if err := store.UpsertChannelTx(ctx, tx, ChannelRecord{
			ID: "ch-rollback", Name: "Rollback Ch", BaseURL: "https://rb.example.test/v1",
		}); err != nil {
			return err
		}
		if _, err := store.InsertAuditEventTx(ctx, tx, AuditEvent{
			RequestID: "req-aud-ch-rb", Actor: "admin", Action: "channel.create", TargetID: "ch-rollback",
		}); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}
	if chs, err := store.ListChannels(ctx); err != nil || len(chs) != 0 {
		t.Fatalf("rolled back UpsertChannelTx persisted channel: %+v err=%v", chs, err)
	}
	if err := store.WithTx(ctx, func(tx *sql.Tx) error {
		if err := store.UpsertChannelTx(ctx, tx, ChannelRecord{
			ID: "ch-commit", Name: "Commit Ch", BaseURL: "https://ok.example.test/v1",
		}); err != nil {
			return err
		}
		_, err := store.InsertAuditEventTx(ctx, tx, AuditEvent{
			RequestID: "req-aud-ch-ok", Actor: "admin", Action: "channel.create", TargetID: "ch-commit",
		})
		return err
	}); err != nil {
		t.Fatalf("atomic UpsertChannelTx+InsertAuditEventTx commit failed: %v", err)
	}
	if chs, err := store.ListChannels(ctx); err != nil || len(chs) != 1 || chs[0].ID != "ch-commit" {
		t.Fatalf("expected committed channel ch-commit, got %+v err=%v", chs, err)
	}
}

func TestW1B_SubSecondTimeOrdering(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	t0 := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(500 * time.Millisecond)

	if _, err := store.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID: "req-t0", UserID: "alice", Capability: "model:mock/echo", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID: "req-t1", UserID: "alice", Capability: "model:mock/echo", CreatedAt: t1,
	}); err != nil {
		t.Fatal(err)
	}

	desc, err := store.QueryUsageHistory(ctx, UsageFilter{UserID: "alice"})
	if err != nil || len(desc) != 2 {
		t.Fatalf("QueryUsageHistory: %+v err=%v", desc, err)
	}
	if desc[0].RequestID != "req-t1" || desc[1].RequestID != "req-t0" {
		t.Fatalf("sub-second DESC order wrong: got [%s, %s], want [req-t1, req-t0]", desc[0].RequestID, desc[1].RequestID)
	}

	filtered, err := store.QueryUsageHistory(ctx, UsageFilter{UserID: "alice", From: t0.Add(100 * time.Millisecond)})
	if err != nil || len(filtered) != 1 || filtered[0].RequestID != "req-t1" {
		t.Fatalf("sub-second From filter wrong: got %+v err=%v", filtered, err)
	}
}

func TestQueryUsageHistoryUnlimitedIsOptIn(t *testing.T) {
	ctx := context.Background()
	store, err := OpenSQLiteStore("")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	err = store.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `WITH RECURSIVE fixture(n) AS (
			SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n < 501
		)
		INSERT INTO ledger_events (id, request_id, status, created_at)
		SELECT printf('%03d', n), printf('req-%03d', n), 'succeeded', ? FROM fixture`,
			formatTimeRFC3339Nano(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		filter UsageFilter
		count  int
	}{
		{"default", UsageFilter{}, 500},
		{"limited", UsageFilter{Limit: 2}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events, err := store.QueryUsageHistory(ctx, tc.filter)
			if err != nil || len(events) != tc.count {
				t.Fatalf("QueryUsageHistory returned %d rows, want %d, err=%v", len(events), tc.count, err)
			}
		})
	}
	count := 0
	if err := store.VisitExportRows(ctx, UsageFilter{}, func(LedgerEvent) error { count++; return nil }); err != nil || count != 501 {
		t.Fatalf("export visited %d rows, want 501, err=%v", count, err)
	}
}

func TestW1B_OffboardFailClosedAndCloseNoPanic(t *testing.T) {
	cfg := &config.Config{
		Users: map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}},
		Keys:  []config.Key{{Key: "cfg-TEST_ONLY_MARKER-bob", User: "bob", Name: "cfg"}},
	}
	svc := New(cfg)
	if err := svc.UseStore(filepath.Join(t.TempDir(), "state.json")); err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if _, _, err := svc.Offboard(t.Context(), "bob", AuditEvent{}); err != nil {
		t.Fatalf("Offboard(bob): %v", err)
	}
	if _, err := svc.Authenticate("cfg-TEST_ONLY_MARKER-bob"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("expected offboarded user key rejected, got %v", err)
	}

	// Simulate underlying DB handle closing while Service remains active (B1 + S5.1):
	// guard MUST fail closed and MUST NOT panic.
	if err := svc.SQLiteStore().Close(); err != nil {
		t.Fatal(err)
	}
	if _, off := svc.Disabled("bob"); !off {
		t.Fatal("Disabled must fail closed (true) when DB read fails")
	}
	if p, err := svc.Authenticate("cfg-TEST_ONLY_MARKER-bob"); p != nil || !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("Authenticate must deny config key when DB handle failed, got %+v, %v", p, err)
	}
	if p, err := svc.PrincipalFor("bob"); p != nil || !errors.Is(err, ErrStoreUnreadable) {
		t.Fatalf("PrincipalFor must deny user when DB handle failed, got %+v, %v", p, err)
	}
}

func TestExportSnapshotAllowsConcurrentSettlement(t *testing.T) {
	store, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	id, err := store.InsertAttemptIntent(ctx, AttemptIntent{ID: "a", RequestID: "in-flight", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.InsertAttemptIntent(ctx, AttemptIntent{ID: "z", RequestID: "first", CreatedAt: time.Now().Add(time.Second)})
	if err != nil {
		t.Fatal(err)
	}

	seen := 0
	err = store.VisitExportRows(ctx, UsageFilter{}, func(ev LedgerEvent) error {
		seen++
		if seen == 1 {
			done := make(chan error, 1)
			go func() {
				done <- store.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "succeeded", SettledAt: time.Now()})
			}()
			select {
			case err := <-done:
				return err
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if ev.ID != id || ev.Status != "pending" {
			return errors.New("export mixed settlement into earlier snapshot")
		}
		return nil
	})
	if err != nil || seen != 2 {
		t.Fatalf("export saw %d rows: %v", seen, err)
	}
	rows, err := store.QueryUsageHistory(ctx, UsageFilter{RequestID: "in-flight"})
	if err != nil || len(rows) != 1 || rows[0].Status != "succeeded" {
		t.Fatalf("settlement after export: %+v, %v", rows, err)
	}
}
