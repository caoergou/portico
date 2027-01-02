package meter

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	_ "modernc.org/sqlite"
)

func TestLedgerReportsDamagedStorage(t *testing.T) {
	st := openTestSQLiteStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	if err = l.Record(Row{RequestID: "lost"}); err == nil || l.WriteError() == nil {
		t.Fatal("failed store write was not reported")
	}
}

func TestUnknownManagedPriceAndKnownFreeRemainDistinct(t *testing.T) {
	const month = "2026-12"
	dir := t.TempDir()
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	ts := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	if err := l.Record(Row{
		Time:       ts,
		User:       "member",
		Capability: "model:managed/public",
		RequestID:  "unpriced",
		Status:     "ok",
		Dims:       []Dim{{Dim: "output_tokens", Quantity: 3, PriceStatus: "unknown"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.Record(Row{
		Time:       ts.Add(time.Second),
		User:       "member",
		Capability: "model:managed/public",
		RequestID:  "priced",
		Status:     "ok",
		Dims: []Dim{
			{Dim: "output_tokens", Quantity: 3, Currency: "USD", PriceStatus: "known"},
			{Dim: "input_tokens", PriceStatus: "known", Currency: "USD"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	l, err = NewWithStore(reopened)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	rows := mustRecent(t, l, "member", 2)
	unknown, err := json.Marshal(rows[1].Dims[0])
	if err != nil {
		t.Fatal(err)
	}
	if !rows[1].CostPending || strings.Contains(string(unknown), `"cost":`) || !strings.Contains(string(unknown), `"price_status":"unknown"`) || rows[0].CostPending {
		t.Fatalf("incorrect price provenance %s / %+v", unknown, rows[0])
	}
	total := mustMonthlySpend(t, l, "member", month)
	zero, priced := total.Cost["USD"]
	if total.PendingCostRows != 1 || !priced || zero != 0 {
		t.Fatalf("monthly totals %+v", total)
	}
}

type testSQLiteStore struct {
	mu sync.Mutex
	db *sql.DB
}

func openTestSQLiteStore(t *testing.T, dbPath string) *testSQLiteStore {
	t.Helper()
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath)}
	dsn := u.String() + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	const ddl = `
CREATE TABLE IF NOT EXISTS ledger_events (
	id TEXT PRIMARY KEY NOT NULL,
	request_id TEXT NOT NULL,
	user_id TEXT NOT NULL DEFAULT '',
	key_id TEXT NOT NULL DEFAULT '',
	key_name TEXT NOT NULL DEFAULT '',
	client TEXT NULL,
	capability TEXT NOT NULL DEFAULT '',
	plugin TEXT NOT NULL DEFAULT '',
	channel_id TEXT NOT NULL DEFAULT '',
	deployment_id TEXT NOT NULL DEFAULT '',
	requested_model TEXT NOT NULL DEFAULT '',
	slot_revision INTEGER NOT NULL DEFAULT 0 CHECK (slot_revision >= 0),
	session_key_hash TEXT NULL,
	session_source TEXT NULL,
	upstream_model TEXT NOT NULL DEFAULT '',
	protocol TEXT NOT NULL DEFAULT '',
	status TEXT NOT NULL,
	http_status INTEGER NULL,
	input_tokens INTEGER NULL,
	output_tokens INTEGER NULL,
	cache_read_tokens INTEGER NULL,
	cache_write_tokens INTEGER NULL,
	microdollars INTEGER NULL,
	currency TEXT NOT NULL DEFAULT '',
	price_source TEXT NOT NULL DEFAULT 'unknown',
	cost_pending INTEGER NOT NULL DEFAULT 0,
	cost_estimated INTEGER NOT NULL DEFAULT 0 CHECK (cost_estimated IN (0, 1)),
	quota_exempt INTEGER NOT NULL DEFAULT 0 CHECK (quota_exempt IN (0, 1)),
	latency_ms INTEGER NOT NULL DEFAULT 0,
	error_code TEXT NOT NULL DEFAULT '',
	dims_json TEXT NOT NULL DEFAULT '[]',
	attempts_json TEXT NOT NULL DEFAULT '[]',
	skipped_json TEXT NOT NULL DEFAULT '[]',
	raw_json TEXT NOT NULL DEFAULT '',
	principal_kind TEXT NULL,
	billing_group_id TEXT NULL,
	run_id TEXT NULL,
	created_at TEXT NOT NULL,
	settled_at TEXT NULL,
	pricing_version TEXT NOT NULL DEFAULT '',
	billed_service_tier TEXT NOT NULL DEFAULT 'standard',
	context_tier_applied INTEGER NOT NULL DEFAULT 0,
	native_currency TEXT NOT NULL DEFAULT 'USD',
	native_cost_micros INTEGER NOT NULL DEFAULT 0,
	fx_rate_bps INTEGER NOT NULL DEFAULT 10000,
	settled_cost_micros INTEGER NOT NULL DEFAULT 0,
	org_share_bps INTEGER NOT NULL DEFAULT 10000
);
CREATE TABLE IF NOT EXISTS usage_window_rollups (
	scope_kind TEXT NOT NULL,
	scope_id TEXT NOT NULL,
	bucket_start TEXT NOT NULL,
	currency TEXT NOT NULL,
	settled_micros BIGINT NOT NULL DEFAULT 0,
	request_count BIGINT NOT NULL DEFAULT 0,
	PRIMARY KEY (scope_kind, scope_id, bucket_start, currency)
);
CREATE INDEX IF NOT EXISTS idx_ledger_events_request_id ON ledger_events(request_id);
CREATE INDEX IF NOT EXISTS idx_ledger_events_user_created ON ledger_events(user_id, created_at);
CREATE INDEX IF NOT EXISTS idx_ledger_events_status ON ledger_events(status);`
	if _, err := db.Exec(ddl); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return &testSQLiteStore{db: db}
}

func (s *testSQLiteStore) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ctx == nil {
		ctx = context.Background()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *testSQLiteStore) Close() error {
	return s.db.Close()
}

func TestQuotaExemptLedgerRoundTrip(t *testing.T) {
	for _, name := range []string{"memory", "sqlite"} {
		t.Run(name, func(t *testing.T) {
			var store LedgerStore
			if name == "sqlite" {
				st := openTestSQLiteStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
				t.Cleanup(func() { _ = st.Close() })
				store = st
			}
			l, err := NewWithStore(store)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			charge := int64(17)
			id, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "intent", UserID: "alice", QuotaExempt: true})
			if err != nil {
				t.Fatal(err)
			}
			if err := l.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "ok", Microdollars: &charge, Currency: "USD", PriceSource: "rate_card"}); err != nil {
				t.Fatal(err)
			}
			if err := l.Record(Row{RequestID: "appended", User: "alice", Status: "ok", QuotaExempt: true, Microdollars: &charge, Currency: "USD", PriceSource: "rate_card"}); err != nil {
				t.Fatal(err)
			}
			events, err := l.QueryHistory(ctx, UsageFilter{UserID: "alice"})
			if err != nil || len(events) != 2 {
				t.Fatalf("ledger events: %+v, %v", events, err)
			}
			for _, event := range events {
				if !event.QuotaExempt || event.Microdollars == nil || *event.Microdollars != charge {
					t.Fatalf("history lost exemption or cost: %+v", event)
				}
			}
			recent := mustRecent(t, l, "alice", 2)
			if len(recent) != 2 {
				t.Fatalf("recent usage: %+v", recent)
			}
			for _, row := range recent {
				if !row.QuotaExempt || row.Microdollars == nil || *row.Microdollars != charge {
					t.Fatalf("recent usage lost exemption or cost: %+v", row)
				}
			}
		})
	}
}

func TestW2C_PreIntentSyncSettlementAndRestartRehydrate(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")
	st := openTestSQLiteStore(t, dbPath)
	t.Cleanup(func() { _ = st.Close() })

	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}

	kindBot := "service_account"
	groupEng := "team-platform"
	runID := "run-w2c-1"
	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	// 1. Pre-egress intent starts pending with nil microdollars & cost_pending=true.
	attOK, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:      "req-w2c-ok-01",
		UserID:         "alice",
		KeyID:          "key_alice_1",
		Capability:     "model:managed/claude-sonnet",
		Plugin:         "channel-anthropic",
		ChannelID:      "ch-anth",
		DeploymentID:   "dep-sonnet",
		RequestedModel: "claude-sonnet",
		UpstreamModel:  "claude-sonnet-4-5",
		Protocol:       "anthropic",
		PrincipalKind:  &kindBot,
		BillingGroupID: &groupEng,
		RunID:          &runID,
		CreatedAt:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	pendingRows, err := l.QueryHistory(ctx, UsageFilter{RequestID: "req-w2c-ok-01"})
	if err != nil || len(pendingRows) != 1 || pendingRows[0].Status != "pending" ||
		pendingRows[0].Microdollars != nil || !pendingRows[0].CostPending ||
		pendingRows[0].PrincipalKind == nil || *pendingRows[0].PrincipalKind != kindBot {
		t.Fatalf("expected pending pre-egress intent row, got %+v err=%v", pendingRows, err)
	}

	// Settle normal request with exact microdollars and reserved metadata intact.
	inTok, outTok, crTok := int64(1000), int64(250), int64(500)
	http200 := 200
	settledCost := int64(6900)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:              attOK,
		Status:          "succeeded",
		HTTPStatus:      &http200,
		InputTokens:     &inTok,
		OutputTokens:    &outTok,
		CacheReadTokens: &crTok,
		Microdollars:    &settledCost,
		Currency:        "USD",
		PriceSource:     "rate_card",
		LatencyMS:       185,
		Dims: []Dim{
			{Dim: "input_tokens", Quantity: 1000, Currency: "USD", UnitPrice: 3e-6, Cost: 0.003, PriceStatus: "known"},
			{Dim: "output_tokens", Quantity: 250, Currency: "USD", UnitPrice: 15e-6, Cost: 0.00375, PriceStatus: "known"},
			{Dim: "cache_read_tokens", Quantity: 500, Currency: "USD", UnitPrice: 3e-7, Cost: 0.00015, PriceStatus: "known"},
		},
		SettledAt: now.Add(185 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// Duplicate settlement must fail with ErrAttemptAlreadySettled (INV-05).
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           attOK,
		Status:       "succeeded",
		Microdollars: &settledCost,
		Currency:     "USD",
		PriceSource:  "rate_card",
	}); !errors.Is(err, ErrAttemptAlreadySettled) {
		t.Fatalf("expected ErrAttemptAlreadySettled, got %v", err)
	}

	// 2. 429 failed request with zero tokens and explicit $0 rate card settles as failed with 0 µ$.
	att429, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:      "req-w2c-429-02",
		UserID:         "alice",
		KeyID:          "key_alice_1",
		Capability:     "model:managed/claude-sonnet",
		Plugin:         "channel-anthropic",
		ChannelID:      "ch-anth",
		DeploymentID:   "dep-sonnet",
		RequestedModel: "claude-sonnet",
		UpstreamModel:  "claude-sonnet-4-5",
		Protocol:       "anthropic",
		CreatedAt:      now.Add(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	http429 := 429
	zeroTok := int64(0)
	zeroCost := int64(0)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           att429,
		Status:       "failed",
		HTTPStatus:   &http429,
		InputTokens:  &zeroTok,
		OutputTokens: &zeroTok,
		Microdollars: &zeroCost,
		Currency:     "USD",
		PriceSource:  "rate_card",
		ErrorCode:    "rate_limit_exceeded",
		LatencyMS:    42,
		SettledAt:    now.Add(1042 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Aborted / stream-cut request with negative/missing token count keeps NULL microdollars & cost_pending=true.
	attAbort, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:      "req-w2c-abort-03",
		UserID:         "alice",
		KeyID:          "key_alice_1",
		Capability:     "model:managed/claude-sonnet",
		Plugin:         "channel-anthropic",
		ChannelID:      "ch-anth",
		DeploymentID:   "dep-sonnet",
		RequestedModel: "claude-sonnet",
		UpstreamModel:  "claude-sonnet-4-5",
		Protocol:       "anthropic",
		CreatedAt:      now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	negTok := int64(-7)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:          attAbort,
		Status:      "aborted",
		InputTokens: &negTok,
		PriceSource: "unknown",
		ErrorCode:   "client_stream_aborted",
		LatencyMS:   310,
		SettledAt:   now.Add(2310 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	abortedRows, err := l.QueryHistory(ctx, UsageFilter{RequestID: "req-w2c-abort-03"})
	if err != nil || len(abortedRows) != 1 || abortedRows[0].Status != "aborted" ||
		abortedRows[0].InputTokens != nil || abortedRows[0].Microdollars != nil || !abortedRows[0].CostPending {
		t.Fatalf("aborted row violated INV-03/INV-04: %+v err=%v", abortedRows, err)
	}

	// 4. Write >5000 additional settled rows directly via Record/SettleAttempt and verify restart rehydration.
	const bulkRows = 5007
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		for i := 0; i < bulkRows; i++ {
			mic := int64(10)
			ts := now.Add(time.Duration(i+10) * time.Millisecond)
			ev := LedgerEvent{
				ID:             fmt.Sprintf("bulk-%05d", i),
				RequestID:      fmt.Sprintf("req-bulk-%05d", i),
				UserID:         "bob",
				Capability:     "model:managed/bulk",
				DeploymentID:   "dep-bulk",
				RequestedModel: "bulk",
				UpstreamModel:  "bulk-v1",
				Status:         "succeeded",
				Microdollars:   &mic,
				Currency:       "USD",
				PriceSource:    "catalog",
				CostPending:    false,
				DimsJSON:       "[]",
				AttemptsJSON:   "[]",
				SkippedJSON:    "[]",
				CreatedAt:      ts,
				SettledAt:      &ts,
			}
			if err := insertLedgerEventTx(ctx, tx, ev); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen DB & Ledger after simulated restart.
	st2 := openTestSQLiteStore(t, dbPath)
	t.Cleanup(func() { _ = st2.Close() })
	l2, err := NewWithStore(st2)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()

	allRows, err := l2.QueryHistory(ctx, UsageFilter{})
	if err != nil {
		t.Fatal(err)
	}
	wantTotalRows := 3 + bulkRows
	if len(allRows) != wantTotalRows {
		t.Fatalf("restart lost rows past 5000-row ring: got %d, want %d", len(allRows), wantTotalRows)
	}

	globalSpend, err := l2.GlobalMonthlyMicrodollars(ctx, "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	wantGlobalMicro := int64(6900 + bulkRows*10)
	if globalSpend.SpentMicrodollars != wantGlobalMicro || globalSpend.PendingCostRows != 1 || !globalSpend.SpentIsLowerBound {
		t.Fatalf("unexpected rehydrated global spend: %+v (want %d µ$, pending=1)", globalSpend, wantGlobalMicro)
	}

	aliceTotals := mustTotals(t, l2, "alice", false, true)
	if len(aliceTotals) != 1 || aliceTotals[0].Calls != 3 || aliceTotals[0].PendingCostRows != 1 {
		t.Fatalf("unexpected rehydrated alice totals: %+v", aliceTotals)
	}
}

func TestInterruptedIntentRecoveryIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tollarch.db")
	st := openTestSQLiteStore(t, path)
	t.Cleanup(func() { _ = st.Close() })
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	const requestID = "interrupted-intent"
	id, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: requestID, UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	filter := UsageFilter{RequestID: requestID}
	rows, err := l.QueryHistory(ctx, filter)
	if err != nil || len(rows) != 1 || rows[0].Status != "pending" {
		t.Fatalf("runtime import changed an active intent: %+v, %v", rows, err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	var recoveredAt time.Time
	for restart := 0; restart < 2; restart++ {
		reopened := openTestSQLiteStore(t, path)
		t.Cleanup(func() { _ = reopened.Close() })
		l, err := NewWithStore(reopened)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := l.QueryHistory(ctx, filter)
		if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Status != "unknown" || rows[0].Microdollars != nil ||
			!rows[0].CostPending || rows[0].PriceSource != "unknown" || rows[0].SettledAt == nil {
			t.Fatalf("restart %d: expected one recovered intent, got %+v, %v", restart+1, rows, err)
		}
		if restart > 0 && !rows[0].SettledAt.Equal(recoveredAt) {
			t.Fatalf("second restart changed recovery time: got %v, want %v", rows[0].SettledAt, recoveredAt)
		}
		recoveredAt = *rows[0].SettledAt
		if err := reopened.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestW2C_SoftMonthlyBudgetThresholdsAndScopes(t *testing.T) {
	ctx := context.Background()
	st := openTestSQLiteStore(t, filepath.Join(t.TempDir(), "tollarch.db"))
	t.Cleanup(func() { _ = st.Close() })

	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	limit := int64(1_000_000) // $1.00
	if ev := EvaluateSoftBudget(0, nil, 0); ev.State != BudgetUnconfigured || ev.AlertTriggered || ev.Mode != "soft" {
		t.Fatalf("unexpected unconfigured eval: %+v", ev)
	}
	if ev := EvaluateSoftBudget(799_999, &limit, 0); ev.State != BudgetOK || ev.AlertTriggered || *ev.RemainingMicrodollars != 200_001 {
		t.Fatalf("79.9999%% must remain ok: %+v", ev)
	}
	if ev := EvaluateSoftBudget(800_000, &limit, 0); ev.State != BudgetWarning80 || !ev.AlertTriggered || *ev.RemainingMicrodollars != 200_000 {
		t.Fatalf("80.0000%% must trigger warning_80: %+v", ev)
	}
	if ev := EvaluateSoftBudget(999_999, &limit, 1); ev.State != BudgetWarning80 || !ev.AlertTriggered || !ev.SpentIsLowerBound || ev.PendingCostRows != 1 {
		t.Fatalf("99.9999%% with pending must remain warning_80 lower bound: %+v", ev)
	}
	if ev := EvaluateSoftBudget(1_000_000, &limit, 0); ev.State != BudgetExceeded100 || !ev.AlertTriggered || *ev.RemainingMicrodollars != 0 {
		t.Fatalf("100.0000%% must trigger exceeded_100: %+v", ev)
	}

	ts := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	capability := "model:managed/test"
	insertSettled := func(reqID, user, dep string, mic int64, cur, src string, pending bool) {
		id, err := l.BeginAttempt(ctx, AttemptIntent{
			RequestID:    reqID,
			UserID:       user,
			DeploymentID: dep,
			Capability:   capability,
			CreatedAt:    ts,
		})
		if err != nil {
			t.Fatal(err)
		}
		var mPtr *int64
		if !pending {
			v := mic
			mPtr = &v
		}
		if err := l.SettleAttempt(ctx, AttemptSettlement{
			ID:           id,
			Status:       "succeeded",
			Microdollars: mPtr,
			Currency:     cur,
			PriceSource:  src,
			CostPending:  pending,
			SettledAt:    ts,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Non-USD CNY row must NOT contaminate USD microdollar totals (B5).
	insertSettled("req-cny", "alice", "dep-1", 500_000, "CNY", "rate_card", false)
	// Explicit $0 rate_card row is settled and non-pending.
	insertSettled("req-free", "alice", "dep-1", 0, "USD", "rate_card", false)
	// Unknown model row increments pending count without adding $0 spend.
	insertSettled("req-unk", "alice", "dep-1", 0, "", "unknown", true)
	// Paid USD rows across two deployments & two users.
	insertSettled("req-u1", "alice", "dep-1", 820_000, "USD", "rate_card", false)
	insertSettled("req-u2", "bob", "dep-2", 250_000, "USD", "catalog", false)

	aliceEval, err := l.CheckSoftBudget(ctx, SpendScope{Month: "2026-12", UserID: "alice"}, &limit)
	if err != nil {
		t.Fatal(err)
	}
	if aliceEval.State != BudgetWarning80 || aliceEval.SpentMicrodollars != 820_000 || aliceEval.PendingCostRows != 1 || !aliceEval.SpentIsLowerBound {
		t.Fatalf("unexpected alice soft budget eval: %+v", aliceEval)
	}

	dep2Spend, err := l.DeploymentMonthlyMicrodollars(ctx, "dep-2", "2026-12")
	if err != nil {
		t.Fatal(err)
	}
	if dep2Spend.SpentMicrodollars != 250_000 || dep2Spend.PendingCostRows != 0 {
		t.Fatalf("unexpected dep-2 spend: %+v", dep2Spend)
	}

	globalEval, err := l.CheckSoftBudget(ctx, SpendScope{Month: "2026-12"}, &limit)
	if err != nil {
		t.Fatal(err)
	}
	if globalEval.State != BudgetExceeded100 || globalEval.SpentMicrodollars != 1_070_000 || globalEval.PendingCostRows != 1 {
		t.Fatalf("unexpected global soft budget eval: %+v", globalEval)
	}

	// A provider test is a cost of the organization, not of the member who ran it.
	capability = ProbeCapability + "dep-1"
	insertSettled("req-test", "alice", "dep-1", 300_000, "USD", "rate_card", false)
	insertSettled("req-test-unknown", "alice", "dep-1", 0, "", "unknown", true)
	if again, err := l.CheckSoftBudget(ctx, SpendScope{Month: "2026-12", UserID: "alice"}, &limit); err != nil || !reflect.DeepEqual(again, aliceEval) {
		t.Fatalf("a test changed the soft budget of alice: %+v, %v", again, err)
	}
	if all, err := l.GlobalMonthlyMicrodollars(ctx, "2026-12"); err != nil || all.SpentMicrodollars != 1_370_000 || all.PendingCostRows != 2 {
		t.Fatalf("the workspace leaves out a test: %+v, %v", all, err)
	}
}

func TestW2C_FailoverSettlementUpdatesAttributionAndSurvivesRestart(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	const month = "2026-12"

	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "tollarch.db")
			var store LedgerStore
			var st *testSQLiteStore
			if mode == "sqlite" {
				st = openTestSQLiteStore(t, dbPath)
				t.Cleanup(func() { _ = st.Close() })
				store = st
			}
			l, err := NewWithStore(store)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()

			// 1. 预出站意图先写入首选部署 A（conn-openai / dep-a），切备到部署 B（conn-anthropic / dep-b）后按 B 归属与费率结算。
			intentID, err := l.BeginAttempt(ctx, AttemptIntent{
				RequestID: "req-failover-ab-01", UserID: "alice", KeyID: "key_alice_1", Capability: "model:managed/team-chat",
				Plugin: "channel-dep-a", ChannelID: "conn-openai", DeploymentID: "dep-a",
				RequestedModel: "managed/team-chat", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat", CreatedAt: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			inTok, outTok, standbyMicro := int64(120), int64(30), int64(810)
			http200 := 200
			dimsB := []Dim{
				{Dim: "input_tokens", Quantity: 120, Currency: "USD", UnitPrice: 3e-6, Cost: 0.00036, PriceStatus: "known"},
				{Dim: "output_tokens", Quantity: 30, Currency: "USD", UnitPrice: 15e-6, Cost: 0.00045, PriceStatus: "known"},
			}
			attempts := []Attempt{
				{ID: "att-a-429", ConnectionID: "conn-openai", DeploymentID: "dep-a", Plugin: "channel-dep-a", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat", HTTPStatus: 429, Status: "error", LatencyMS: 15},
				{ID: "att-b-200", ConnectionID: "conn-anthropic", DeploymentID: "dep-b", Plugin: "channel-dep-b", UpstreamModel: "claude-sonnet-4-5", Protocol: "anthropic", HTTPStatus: 200, Status: "ok", LatencyMS: 95, Dims: dimsB},
			}
			if err := l.SettleAttempt(ctx, AttemptSettlement{
				ID: intentID, Status: "ok", Plugin: "channel-dep-b", ChannelID: "conn-anthropic", DeploymentID: "dep-b",
				UpstreamModel: "claude-sonnet-4-5", Protocol: "anthropic", HTTPStatus: &http200,
				InputTokens: &inTok, OutputTokens: &outTok, Microdollars: &standbyMicro, Currency: "USD", PriceSource: "rate_card",
				LatencyMS: 110, Dims: dimsB, Attempts: attempts, SettledAt: now.Add(110 * time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}

			// 2. 切备到无父连接的独立部署时清空旧 channel_id，并传入 [attA, attStandalone] 验证读回内存 Row.ChannelID == ""。
			standaloneID, err := l.BeginAttempt(ctx, AttemptIntent{
				RequestID: "req-failover-standalone-02", UserID: "alice", Capability: "model:managed/team-chat",
				Plugin: "channel-dep-a", ChannelID: "conn-openai", DeploymentID: "dep-a",
				RequestedModel: "managed/team-chat", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat", CreatedAt: now.Add(time.Second),
			})
			if err != nil {
				t.Fatal(err)
			}
			standaloneMicro := int64(200)
			standaloneDims := []Dim{
				{Dim: "input_tokens", Quantity: 120, Currency: "USD", UnitPrice: 1e-6, Cost: 0.00012, PriceStatus: "known"},
				{Dim: "output_tokens", Quantity: 30, Currency: "USD", UnitPrice: 2.6666666667e-6, Cost: 0.00008, PriceStatus: "known"},
			}
			standaloneAttempts := []Attempt{
				{ID: "att-a-429-s", ConnectionID: "conn-openai", DeploymentID: "dep-a", Plugin: "channel-dep-a", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat", HTTPStatus: 429, Status: "error", LatencyMS: 12},
				{ID: "att-standalone-200", ConnectionID: "", DeploymentID: "dep-standalone", Plugin: "channel-dep-standalone", UpstreamModel: "deepseek-chat", Protocol: "openai-chat", HTTPStatus: 200, Status: "ok", LatencyMS: 88, Dims: standaloneDims},
			}
			if err := l.SettleAttempt(ctx, AttemptSettlement{
				ID: standaloneID, Status: "ok", Plugin: "channel-dep-standalone", DeploymentID: "dep-standalone",
				UpstreamModel: "deepseek-chat", Protocol: "openai-chat", HTTPStatus: &http200,
				InputTokens: &inTok, OutputTokens: &outTok, Microdollars: &standaloneMicro, Currency: "USD", PriceSource: "rate_card",
				Dims: standaloneDims, Attempts: standaloneAttempts, SettledAt: now.Add(1100 * time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}

			verifyLedger := func(target *Ledger, stage string) {
				t.Helper()
				evs, err := target.QueryHistory(ctx, UsageFilter{RequestID: "req-failover-ab-01"})
				if err != nil || len(evs) != 1 {
					t.Fatalf("%s: expected 1 ledger event, got %+v err=%v", stage, evs, err)
				}
				ev := evs[0]
				if ev.Plugin != "channel-dep-b" || ev.ChannelID != "conn-anthropic" || ev.DeploymentID != "dep-b" ||
					ev.UpstreamModel != "claude-sonnet-4-5" || ev.Protocol != "anthropic" ||
					ev.Microdollars == nil || *ev.Microdollars != standbyMicro || ev.CostPending {
					t.Fatalf("%s: failover attribution or cost mismatch: %+v", stage, ev)
				}
				var gotAttempts []Attempt
				if err := json.Unmarshal([]byte(ev.AttemptsJSON), &gotAttempts); err != nil || len(gotAttempts) != 2 ||
					gotAttempts[0].DeploymentID != "dep-a" || gotAttempts[0].HTTPStatus != 429 ||
					gotAttempts[1].DeploymentID != "dep-b" || gotAttempts[1].HTTPStatus != 200 {
					t.Fatalf("%s: attempts mismatch: %+v err=%v", stage, gotAttempts, err)
				}
				standaloneEvs, err := target.QueryHistory(ctx, UsageFilter{RequestID: "req-failover-standalone-02"})
				if err != nil || len(standaloneEvs) != 1 || standaloneEvs[0].ChannelID != "" ||
					standaloneEvs[0].DeploymentID != "dep-standalone" || standaloneEvs[0].Plugin != "channel-dep-standalone" ||
					standaloneEvs[0].UpstreamModel != "deepseek-chat" || standaloneEvs[0].Protocol != "openai-chat" {
					t.Fatalf("%s: standalone failover retained stale channel_id: %+v err=%v", stage, standaloneEvs, err)
				}
				eachByID := map[string]Row{}
				mustEach(t, target, func(r Row) {
					eachByID[r.RequestID] = r
				})
				foundRow, ok := eachByID["req-failover-ab-01"]
				if !ok || foundRow.Plugin != "channel-dep-b" || foundRow.ChannelID != "conn-anthropic" ||
					foundRow.DeploymentID != "dep-b" || foundRow.UpstreamModel != "claude-sonnet-4-5" ||
					foundRow.Protocol != "anthropic" || len(foundRow.Attempts) != 2 {
					t.Fatalf("%s: Each in-memory Row attribution mismatch: %+v", stage, foundRow)
				}
				standaloneRow, ok := eachByID["req-failover-standalone-02"]
				if !ok || standaloneRow.ChannelID != "" || standaloneRow.DeploymentID != "dep-standalone" ||
					standaloneRow.Plugin != "channel-dep-standalone" || standaloneRow.UpstreamModel != "deepseek-chat" ||
					standaloneRow.Protocol != "openai-chat" || len(standaloneRow.Attempts) != 2 {
					t.Fatalf("%s: Each standalone Row mismatch: %+v", stage, standaloneRow)
				}
				recentByID := map[string]Row{}
				for _, r := range mustRecent(t, target, "alice", 10) {
					recentByID[r.RequestID] = r
				}
				if r, ok := recentByID["req-failover-standalone-02"]; !ok || r.ChannelID != "" ||
					r.DeploymentID != "dep-standalone" || r.Plugin != "channel-dep-standalone" || len(r.Attempts) != 2 {
					t.Fatalf("%s: Recent standalone Row mismatch: %+v", stage, r)
				}
				for _, chk := range []struct {
					scope SpendScope
					want  int64
					rows  int
				}{
					{SpendScope{Month: month, DeploymentID: "dep-a"}, 0, 0},
					{SpendScope{Month: month, DeploymentID: "dep-b"}, standbyMicro, 1},
					{SpendScope{Month: month, ChannelID: "conn-openai"}, 0, 0},
					{SpendScope{Month: month, ChannelID: "conn-anthropic"}, standbyMicro, 1},
					{SpendScope{Month: month, UserID: "alice"}, standbyMicro + standaloneMicro, 2},
				} {
					got, err := target.MonthlySpendMicrodollars(ctx, chk.scope)
					if err != nil || got.SpentMicrodollars != chk.want || got.SettledRows != chk.rows {
						t.Fatalf("%s: scope %+v spend=%+v err=%v, want %d/%d", stage, chk.scope, got, err, chk.want, chk.rows)
					}
				}
			}

			verifyLedger(l, "before_restart")
			if mode == "sqlite" {
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
				stReopened := openTestSQLiteStore(t, dbPath)
				t.Cleanup(func() { _ = stReopened.Close() })
				lReopened, err := NewWithStore(stReopened)
				if err != nil {
					t.Fatal(err)
				}
				defer lReopened.Close()
				verifyLedger(lReopened, "after_restart")
			}
		})
	}
}

func TestW2C_SettlementWithoutAttributionChangePreservesIntent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 10, 30, 0, 0, time.UTC)

	for _, mode := range []string{"memory", "sqlite"} {
		t.Run(mode, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), "tollarch.db")
			var store LedgerStore
			var st *testSQLiteStore
			if mode == "sqlite" {
				st = openTestSQLiteStore(t, dbPath)
				t.Cleanup(func() { _ = st.Close() })
				store = st
			}
			l, err := NewWithStore(store)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()

			// 1. 未出站（len(Attempts) == 0）结算时保留初始意图归属。
			noEgressID, err := l.BeginAttempt(ctx, AttemptIntent{
				RequestID: "req-no-egress-01", UserID: "alice", KeyID: "key_alice_1", Capability: "model:managed/team-chat",
				Plugin: "channel-dep-a", ChannelID: "conn-openai", DeploymentID: "dep-a",
				RequestedModel: "managed/team-chat", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat", CreatedAt: now,
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := l.SettleAttempt(ctx, AttemptSettlement{
				ID: noEgressID, Status: "aborted", ErrorCode: "client_canceled_before_egress",
				LatencyMS: 5, SettledAt: now.Add(5 * time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}

			// 2. 正常结算但未传任何归属覆盖字段时保留初始意图归属。
			keepIntentID, err := l.BeginAttempt(ctx, AttemptIntent{
				RequestID: "req-keep-intent-02", UserID: "alice", KeyID: "key_alice_1", Capability: "model:managed/team-chat",
				Plugin: "channel-dep-a", ChannelID: "conn-openai", DeploymentID: "dep-a",
				RequestedModel: "managed/team-chat", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat", CreatedAt: now.Add(time.Second),
			})
			if err != nil {
				t.Fatal(err)
			}
			inTok, outTok, micro := int64(50), int64(25), int64(100)
			http200 := 200
			dimsA := []Dim{
				{Dim: "input_tokens", Quantity: 50, Currency: "USD", UnitPrice: 1e-6, Cost: 0.00005, PriceStatus: "known"},
				{Dim: "output_tokens", Quantity: 25, Currency: "USD", UnitPrice: 2e-6, Cost: 0.00005, PriceStatus: "known"},
			}
			if err := l.SettleAttempt(ctx, AttemptSettlement{
				ID: keepIntentID, Status: "ok", HTTPStatus: &http200,
				InputTokens: &inTok, OutputTokens: &outTok, Microdollars: &micro, Currency: "USD", PriceSource: "rate_card",
				LatencyMS: 40, Dims: dimsA, SettledAt: now.Add(1040 * time.Millisecond),
			}); err != nil {
				t.Fatal(err)
			}

			verify := func(target *Ledger, stage string) {
				t.Helper()
				for _, reqID := range []string{"req-no-egress-01", "req-keep-intent-02"} {
					evs, err := target.QueryHistory(ctx, UsageFilter{RequestID: reqID})
					if err != nil || len(evs) != 1 {
						t.Fatalf("%s/%s: expected 1 event, got %+v err=%v", stage, reqID, evs, err)
					}
					ev := evs[0]
					if ev.Plugin != "channel-dep-a" || ev.ChannelID != "conn-openai" || ev.DeploymentID != "dep-a" ||
						ev.UpstreamModel != "gpt-4o-mini" || ev.Protocol != "openai-chat" {
						t.Fatalf("%s/%s: initial intent attribution lost: %+v", stage, reqID, ev)
					}
				}
				eachByID := map[string]Row{}
				mustEach(t, target, func(r Row) { eachByID[r.RequestID] = r })
				recentByID := map[string]Row{}
				for _, r := range mustRecent(t, target, "alice", 10) {
					recentByID[r.RequestID] = r
				}
				for _, reqID := range []string{"req-no-egress-01", "req-keep-intent-02"} {
					for view, m := range map[string]map[string]Row{"Each": eachByID, "Recent": recentByID} {
						r, ok := m[reqID]
						if !ok || r.Plugin != "channel-dep-a" || r.ChannelID != "conn-openai" ||
							r.DeploymentID != "dep-a" || r.UpstreamModel != "gpt-4o-mini" || r.Protocol != "openai-chat" {
							t.Fatalf("%s/%s/%s: Row intent attribution lost: %+v", stage, view, reqID, r)
						}
					}
				}
			}

			verify(l, "before_restart")
			if mode == "sqlite" {
				if err := l.Close(); err != nil {
					t.Fatal(err)
				}
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
				stReopened := openTestSQLiteStore(t, dbPath)
				t.Cleanup(func() { _ = stReopened.Close() })
				lReopened, err := NewWithStore(stReopened)
				if err != nil {
					t.Fatal(err)
				}
				defer lReopened.Close()
				verify(lReopened, "after_restart")
			}
		})
	}
}

func TestFillAttributionFromAttemptsAcrossEntries(t *testing.T) {
	type attrTuple struct {
		plugin, channelID, deploymentID, upstreamModel, protocol string
	}
	attA := Attempt{ID: "att-a", ConnectionID: "conn-a", DeploymentID: "dep-a", Plugin: "channel-dep-a", UpstreamModel: "gpt-4o-mini", Protocol: "openai-chat"}
	attB := Attempt{ID: "att-b", ConnectionID: "conn-b", DeploymentID: "dep-b", Plugin: "channel-dep-b", UpstreamModel: "claude-sonnet-4-5", Protocol: "anthropic"}
	attStandalone := Attempt{ID: "att-standalone", ConnectionID: "", DeploymentID: "dep-standalone", Plugin: "channel-dep-standalone", UpstreamModel: "deepseek-chat", Protocol: "openai-chat"}

	cases := []struct {
		name     string
		in       attrTuple
		attempts []Attempt
		want     attrTuple
	}{
		{
			name: "empty_attempts_keeps_existing",
			in:   attrTuple{"channel-dep-a", "conn-a", "dep-a", "gpt-4o-mini", "openai-chat"},
			want: attrTuple{"channel-dep-a", "conn-a", "dep-a", "gpt-4o-mini", "openai-chat"},
		},
		{
			name:     "all_empty_fills_all_five_fields",
			attempts: []Attempt{attA, attB},
			want:     attrTuple{"channel-dep-b", "conn-b", "dep-b", "claude-sonnet-4-5", "anthropic"},
		},
		{
			name:     "standalone_all_empty_keeps_empty_channel_id",
			attempts: []Attempt{attA, attStandalone},
			want:     attrTuple{"channel-dep-standalone", "", "dep-standalone", "deepseek-chat", "openai-chat"},
		},
		{
			name:     "standalone_matching_deployment_keeps_empty_channel_id",
			in:       attrTuple{deploymentID: "dep-standalone"},
			attempts: []Attempt{attA, attStandalone},
			want:     attrTuple{"channel-dep-standalone", "", "dep-standalone", "deepseek-chat", "openai-chat"},
		},
		{
			// 反例 A1：行级仅有 ChannelID="conn-a" 且 last 为 conn-b/dep-b，拒绝跨连接撕裂及混填任何字段。
			name:     "counterexample_A_channel_conflict_with_bound_last",
			in:       attrTuple{channelID: "conn-a"},
			attempts: []Attempt{attB},
			want:     attrTuple{channelID: "conn-a"},
		},
		{
			// 反例 A2：行级仅有 ChannelID="conn-a" 且 last 为无父连接的独立部署，拒绝写入 dep-standalone 或混填元数据。
			name:     "counterexample_A_channel_conflict_with_standalone_last",
			in:       attrTuple{plugin: "channel-dep-a", channelID: "conn-a"},
			attempts: []Attempt{attStandalone},
			want:     attrTuple{plugin: "channel-dep-a", channelID: "conn-a"},
		},
		{
			// 反例 B：行级仅有 DeploymentID="dep-b" 且与 last 一致，正确补齐 ChannelID="conn-b" 与其余空字段。
			name:     "counterexample_B_matching_deployment_backfills_channel",
			in:       attrTuple{deploymentID: "dep-b"},
			attempts: []Attempt{attA, attB},
			want:     attrTuple{"channel-dep-b", "conn-b", "dep-b", "claude-sonnet-4-5", "anthropic"},
		},
		{
			// 反例 C1：行级 DeploymentID 与 last 冲突，不混填 Plugin/UpstreamModel/Protocol/ChannelID。
			name:     "counterexample_C_deployment_conflict_blocks_metadata_mix",
			in:       attrTuple{deploymentID: "dep-a"},
			attempts: []Attempt{attB},
			want:     attrTuple{deploymentID: "dep-a"},
		},
		{
			// 反例 C2：行级 ChannelID 与 DeploymentID 同时存在但 ChannelID 与 last 冲突，拒绝混填剩余字段。
			name:     "counterexample_C_channel_conflict_with_matching_deployment_blocks_mix",
			in:       attrTuple{channelID: "conn-a", deploymentID: "dep-b"},
			attempts: []Attempt{attB},
			want:     attrTuple{channelID: "conn-a", deploymentID: "dep-b"},
		},
	}

	now := time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			check := func(entry string, got attrTuple) {
				t.Helper()
				if got != tc.want {
					t.Errorf("%s got %+v, want %+v", entry, got, tc.want)
				}
			}
			baseRow := Row{
				Time: now, RequestID: "req-" + tc.name, User: "alice", Capability: "model:managed/test",
				Plugin: tc.in.plugin, ChannelID: tc.in.channelID, DeploymentID: tc.in.deploymentID,
				UpstreamModel: tc.in.upstreamModel, Protocol: tc.in.protocol, Status: "ok", Attempts: tc.attempts,
			}

			// 入口 1：(*Row).prepareCost
			row := baseRow
			row.prepareCost()
			check("prepareCost", attrTuple{row.Plugin, row.ChannelID, row.DeploymentID, row.UpstreamModel, row.Protocol})

			// 入口 2：rowToEvent
			ev := rowToEvent("ev-"+tc.name, baseRow)
			check("rowToEvent", attrTuple{ev.Plugin, ev.ChannelID, ev.DeploymentID, ev.UpstreamModel, ev.Protocol})

			// 入口 3：eventToRow
			attemptsJSON, err := json.Marshal(tc.attempts)
			if err != nil {
				t.Fatal(err)
			}
			if tc.attempts == nil {
				attemptsJSON = []byte("[]")
			}
			gotRow := eventToRow(LedgerEvent{
				ID: "ev-" + tc.name, RequestID: "req-" + tc.name, UserID: "alice", Capability: "model:managed/test",
				Plugin: tc.in.plugin, ChannelID: tc.in.channelID, DeploymentID: tc.in.deploymentID,
				UpstreamModel: tc.in.upstreamModel, Protocol: tc.in.protocol, Status: "ok",
				AttemptsJSON: string(attemptsJSON), CreatedAt: now,
			})
			check("eventToRow", attrTuple{gotRow.Plugin, gotRow.ChannelID, gotRow.DeploymentID, gotRow.UpstreamModel, gotRow.Protocol})
		})
	}
}

func TestStableKeyIDAndAmbiguousHistoryAcrossRestart(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "ledger.db")

	st := openTestSQLiteStore(t, dbPath)
	l, err := NewWithStore(st)
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	cost1 := int64(1200)
	cost2 := int64(2300)
	// 两把同名 key 写入不同稳定 KeyID，验证意图、结算与重启回读不混淆。
	att1, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID: "req-same-1", UserID: "bob", KeyID: "key-id-1", KeyName: "laptop",
		Capability: "model:mock/echo", Plugin: "model-mock", CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID: att1, Status: "ok", Microdollars: &cost1, Currency: "USD", PriceSource: "rate_card",
		Dims:      []Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", Cost: 0.0012}},
		SettledAt: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	att2, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID: "req-same-2", UserID: "bob", KeyID: "key-id-2", KeyName: "laptop",
		Capability: "model:mock/echo", Plugin: "model-mock", CreatedAt: now.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID: att2, Status: "ok", Microdollars: &cost2, Currency: "USD", PriceSource: "rate_card",
		Dims:      []Dim{{Dim: "input_tokens", Quantity: 20, Currency: "USD", Cost: 0.0023}},
		SettledAt: now.Add(3 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	// 写入一笔未结算 pending 意图，用于验证重启崩溃恢复后保留稳定 KeyID 与 KeyName。
	if _, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID: "req-pending-crash", UserID: "bob", KeyID: "key-pending-1", KeyName: "cli-pending",
		Capability: "model:mock/echo", Plugin: "model-mock", CreatedAt: now.Add(4 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}

	// 仅含 key 名称、无 key_id 的记录，归属应保持未知且显示名与金额完整保留。
	if err := l.Record(Row{
		Time:       time.Date(2026, 12, 8, 11, 0, 0, 0, time.UTC),
		RequestID:  "req-legacy-name",
		User:       "bob",
		Key:        "laptop",
		Capability: "model:mock/echo",
		Plugin:     "model-mock",
		Status:     "ok",
		Dims: []Dim{
			{Dim: "input_tokens", Quantity: 5, Currency: "USD", Cost: 0.0003},
			{Dim: "output_tokens", Quantity: 2, Currency: "USD", Cost: 0.0002},
		},
	}); err != nil {
		t.Fatalf("写入仅含显示名的账本行失败: %v", err)
	}

	verify := func(led *Ledger, stage string, restarted bool) {
		t.Helper()
		events, err := led.QueryHistory(ctx, UsageFilter{UserID: "bob"})
		if err != nil {
			t.Fatalf("%s QueryHistory: %v", stage, err)
		}
		if len(events) != 4 {
			t.Fatalf("%s 预期 4 条事件，实际 %d", stage, len(events))
		}
		byReq := map[string]LedgerEvent{}
		for _, ev := range events {
			byReq[ev.RequestID] = ev
		}
		if ev := byReq["req-same-1"]; ev.KeyID != "key-id-1" || ev.KeyName != "laptop" {
			t.Fatalf("%s req-same-1 归属异常: %+v", stage, ev)
		}
		if ev := byReq["req-same-2"]; ev.KeyID != "key-id-2" || ev.KeyName != "laptop" {
			t.Fatalf("%s req-same-2 归属异常: %+v", stage, ev)
		}
		if ev := byReq["req-legacy-name"]; ev.KeyID != "" || ev.KeyName != "laptop" || ev.Microdollars == nil || *ev.Microdollars != 500 {
			t.Fatalf("%s 旧 JSONL 记录归属应未知且保留名称金额: %+v", stage, ev)
		}
		if ev := byReq["req-pending-crash"]; ev.KeyID != "key-pending-1" || ev.KeyName != "cli-pending" ||
			(restarted && (ev.Status != "unknown" || ev.ErrorCode != "settlement_interrupted")) ||
			(!restarted && ev.Status != "pending") {
			t.Fatalf("%s pending 意图恢复归属或状态异常: %+v", stage, ev)
		}
		rowByReq := map[string]Row{}
		for _, r := range mustRecent(t, led, "bob", 10) {
			rowByReq[r.RequestID] = r
		}
		if r := rowByReq["req-same-1"]; r.KeyID != "key-id-1" || r.Key != "laptop" {
			t.Fatalf("%s Recent req-same-1 异常: %+v", stage, r)
		}
		if r := rowByReq["req-legacy-name"]; r.KeyID != "" || r.Key != "laptop" {
			t.Fatalf("%s Recent req-legacy-name 异常: %+v", stage, r)
		}
		monthly := mustMonthlySpend(t, led, "bob", "2026-12")
		if diff := monthly.Cost["USD"] - 0.004; diff < -1e-9 || diff > 1e-9 {
			t.Fatalf("%s 月度汇总不应重复或丢失，实际 USD=%v", stage, monthly.Cost["USD"])
		}
	}

	verify(l, "before_restart", false)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2 := openTestSQLiteStore(t, dbPath)
	defer st2.Close()
	l2, err := NewWithStore(st2)
	if err != nil {
		t.Fatal(err)
	}
	defer l2.Close()
	verify(l2, "after_restart", true)
}

func TestSQLiteLedgerClientMigrationAndRoundTrip(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "ledger.db")
	st := openTestSQLiteStore(t, dbPath)
	if _, err := st.db.Exec(`
		INSERT INTO ledger_events (id, request_id, user_id, status, created_at)
		VALUES ('old', 'old', 'alice', 'ok', '2026-12-08T00:00:00Z')
	`); err != nil {
		t.Fatal(err)
	}

	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := l.Record(Row{RequestID: "appended", User: "alice", Status: "ok", Client: "claude-code"}); err != nil {
		t.Fatal(err)
	}
	id, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "intent", UserID: "alice", Client: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	if rows := mustRecent(t, l, "alice", 1); len(rows) != 1 || rows[0].RequestID != "intent" || rows[0].Client != "codex" {
		t.Fatalf("settled row: %+v", rows)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := openTestSQLiteStore(t, dbPath)
	defer reopened.Close()
	l, err = NewWithStore(reopened)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	rows := mustRecent(t, l, "alice", 10)
	want := map[string]string{"appended": "claude-code", "intent": "codex", "old": ""}
	if len(rows) != len(want) {
		t.Fatalf("rehydrated rows: %+v", rows)
	}
	for _, row := range rows {
		if client, ok := want[row.RequestID]; !ok || row.Client != client {
			t.Fatalf("rehydrated request %q has client %q", row.RequestID, row.Client)
		}
		delete(want, row.RequestID)
	}
}

func TestSlotRevisionLedgerRoundTrip(t *testing.T) {
	dir := t.TempDir()
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Row{
		{RequestID: "old", Status: "ok", Time: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)},
		{RequestID: "slot", Status: "ok", Time: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), RequestedModel: "tollarch/coding", SlotRevision: 3},
	} {
		if err := l.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	rows := mustRecent(t, l, "", 2)
	if len(rows) != 2 || rows[0].SlotRevision != 3 || rows[1].SlotRevision != 0 {
		t.Fatalf("recorded rows: %+v", rows)
	}
	old, err := json.Marshal(rows[1])
	if err != nil || strings.Contains(string(old), "slot_revision") {
		t.Fatalf("unexpected revision on row without slot_revision: %s, %v", old, err)
	}
}

func TestSlotRevisionSurvivesSettlementAndRestart(t *testing.T) {
	const name = "tollarch/coding"
	ctx := t.Context()
	dir := t.TempDir()
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	seedMeterSlot(t, st, name, "a", 0, 1)
	id, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID: "first", RequestedModel: name, SlotRevision: 1, Capability: "model:a", CreatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, err := st.QueryUsageHistory(ctx, access.UsageFilter{RequestID: "first"})
	if err != nil || len(pending) != 1 || pending[0].SlotRevision != 1 || pending[0].Status != "pending" {
		t.Fatalf("pending intent: %+v, %v", pending, err)
	}
	if err := l.Record(Row{
		RequestID: "refused", RequestedModel: name, SlotRevision: 2, Capability: "model:b", Status: "denied", Time: at.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{ID: id, Status: "unknown", Attempts: []Attempt{{ID: "attempt", Revision: 17}}}); err != nil {
		t.Fatal(err)
	}
	seedMeterSlot(t, st, name, "c", 1, 3)
	if _, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{
		RequestID: "interrupted", RequestedModel: name, SlotRevision: 3, Capability: "model:c", CreatedAt: at.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	l, err = NewWithStore(reopened)
	if err != nil {
		t.Fatal(err)
	}
	events, err := l.QueryHistory(ctx, UsageFilter{})
	if err != nil || len(events) != 3 || events[0].SlotRevision != 3 || events[1].SlotRevision != 2 ||
		events[2].SlotRevision != 1 || events[2].RequestedModel != name || events[2].Capability != "model:a" {
		t.Fatalf("reopened history: %+v, %v", events, err)
	}
	rows := mustRecent(t, l, "", 3)
	if len(rows) != 3 || rows[0].Status != "unknown" || rows[0].SlotRevision != 3 || rows[1].SlotRevision != 2 ||
		rows[2].SlotRevision != 1 || rows[2].RequestID != "first" || len(rows[2].Attempts) != 1 || rows[2].Attempts[0].Revision != 17 {
		t.Fatalf("reopened rows: %+v", rows)
	}
}

func TestSearchCallDimensions(t *testing.T) {
	amount := int64(5000)
	dims := []Dim{{Dim: "call", Quantity: 1, PriceStatus: "known", Currency: "USD", Cost: .005}}
	r := Row{Capability: "tool:web-search", Status: "ok", PriceSource: "rate_card", Microdollars: &amount, Dims: dims, Attempts: []Attempt{{HTTPStatus: 200, Dims: dims}}}
	r.prepareCost()
	if r.CostPending {
		t.Error("a priced search needs no token dimensions")
	}
}
