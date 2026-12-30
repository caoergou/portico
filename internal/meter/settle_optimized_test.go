package meter

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

type wrappedLedgerStore struct {
	LedgerStore
}

func openSettleTestLedger(t *testing.T) (*access.SQLiteStore, *Ledger) {
	t.Helper()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "settle_opt.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatalf("NewWithStore: %v", err)
	}
	return st, l
}

func seedHold(t *testing.T, st *access.SQLiteStore, reqID, userID, currency string, amount int64, createdAt, expiresAt time.Time) {
	t.Helper()
	if _, err := st.DB().Exec(`INSERT INTO quota_reservations (request_id, user_id, currency, amount, created_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)`,
		reqID, userID, currency, amount, hold.Timestamp(createdAt), hold.Timestamp(expiresAt)); err != nil {
		t.Fatalf("seedHold(%s): %v", reqID, err)
	}
}

func holdExpires(t *testing.T, st *access.SQLiteStore, reqID string) (string, bool) {
	t.Helper()
	var exp string
	err := st.DB().QueryRow(`SELECT expires_at FROM quota_reservations WHERE request_id = ?`, reqID).Scan(&exp)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false
	}
	if err != nil {
		t.Fatalf("holdExpires(%s): %v", reqID, err)
	}
	return exp, true
}

func TestSharesStore(t *testing.T) {
	st1, l := openSettleTestLedger(t)
	st2, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "other.db"))
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = st2.Close() })

	if !l.SharesStore(st1) {
		t.Error("expected SharesStore to return true for exact attached store")
	}
	if l.SharesStore(nil) {
		t.Error("expected SharesStore to return false for nil")
	}
	if l.SharesStore(st2) {
		t.Error("expected SharesStore to return false for distinct store instance")
	}
	if l.SharesStore(wrappedLedgerStore{st1}) {
		t.Error("expected SharesStore to return false for wrapped store")
	}
}

func TestBeginAttemptTxAtomicRollback(t *testing.T) {
	st, l := openSettleTestLedger(t)
	ctx := context.Background()
	now := time.Now().UTC()
	sentinel := errors.New("rollback after intent")

	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO quota_reservations (request_id, user_id, currency, amount, created_at, expires_at) VALUES (?, ?, 'USD', 500, ?, ?)`,
			"req-rb", "bob", hold.Timestamp(now), hold.Timestamp(now.Add(time.Hour))); err != nil {
			return err
		}
		if _, err := l.BeginAttemptTx(ctx, tx, AttemptIntent{
			RequestID:  "req-rb",
			UserID:     "bob",
			Capability: "model:chat",
			CreatedAt:  now,
		}); err != nil {
			return err
		}
		return sentinel
	})
	if !errors.Is(err, sentinel) {
		t.Fatalf("WithTx err = %v, want sentinel", err)
	}
	var holds, events int
	if err := st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM quota_reservations WHERE request_id='req-rb'), (SELECT COUNT(*) FROM ledger_events WHERE request_id='req-rb')`).Scan(&holds, &events); err != nil {
		t.Fatal(err)
	}
	if holds != 0 || events != 0 {
		t.Fatalf("expected atomic rollback (holds=0, events=0), got holds=%d events=%d", holds, events)
	}

	// Slot revision mismatch must also reject cleanly without leaving rows.
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO quota_reservations (request_id, user_id, currency, amount, created_at, expires_at) VALUES (?, ?, 'USD', 500, ?, ?)`,
			"req-slot", "bob", hold.Timestamp(now), hold.Timestamp(now.Add(time.Hour))); err != nil {
			return err
		}
		_, err := l.BeginAttemptTx(ctx, tx, AttemptIntent{
			RequestID:      "req-slot",
			UserID:         "bob",
			Capability:     "model:managed/m",
			RequestedModel: "missing-slot",
			SlotRevision:   1,
			CreatedAt:      now,
		})
		return err
	})
	if !errors.Is(err, access.ErrSlotConflict) {
		t.Fatalf("slot conflict err = %v, want ErrSlotConflict", err)
	}
	if err := st.DB().QueryRow(`SELECT (SELECT COUNT(*) FROM quota_reservations WHERE request_id='req-slot'), (SELECT COUNT(*) FROM ledger_events WHERE request_id='req-slot')`).Scan(&holds, &events); err != nil {
		t.Fatal(err)
	}
	if holds != 0 || events != 0 {
		t.Fatalf("expected slot conflict rollback (holds=0, events=0), got holds=%d events=%d", holds, events)
	}
}

func TestSettleAttemptOptimizedSemantics(t *testing.T) {
	st, l := openSettleTestLedger(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	// Missing ID returns ErrAttemptNotFound.
	if err := l.SettleAttempt(ctx, AttemptSettlement{ID: "att_missing", Status: "ok"}); !errors.Is(err, ErrAttemptNotFound) {
		t.Fatalf("missing attempt err = %v, want ErrAttemptNotFound", err)
	}

	// Known charge clears its hold and expired holds while keeping live unrelated holds,
	// preserves attribution on empty updates, and rejects double settlement.
	seedHold(t, st, "req-exp", "bob", "USD", 10, now.Add(-48*time.Hour), now.Add(-time.Hour))
	seedHold(t, st, "req-live", "gina", "USD", 20, now, now.Add(2*time.Hour))
	seedHold(t, st, "req-ok", "bob", "USD", 500, now, now.Add(2*time.Hour))
	idOK, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:    "req-ok",
		UserID:       "bob",
		Capability:   "model:chat",
		Plugin:       "p1",
		ChannelID:    "ch1",
		DeploymentID: "dep1",
		CreatedAt:    now,
	})
	if err != nil {
		t.Fatal(err)
	}
	micro := int64(123)
	inTok, outTok, crTok, cwTok := int64(10), int64(20), int64(6), int64(4)
	http200 := 200
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:               idOK,
		UserID:           "bob",
		Status:           "ok",
		HTTPStatus:       &http200,
		Currency:         "USD",
		Microdollars:     &micro,
		PriceSource:      "rate_card",
		InputTokens:      &inTok,
		OutputTokens:     &outTok,
		CacheReadTokens:  &crTok,
		CacheWriteTokens: &cwTok,
		SettledAt:        now.Add(time.Second),
	}); err != nil {
		t.Fatalf("SettleAttempt ok: %v", err)
	}
	if _, ok := holdExpires(t, st, "req-ok"); ok {
		t.Error("expected req-ok hold deleted")
	}
	if _, ok := holdExpires(t, st, "req-exp"); ok {
		t.Error("expected expired hold deleted")
	}
	if _, ok := holdExpires(t, st, "req-live"); !ok {
		t.Error("expected unrelated live hold preserved")
	}
	var gotCh, gotDep, gotPlug string
	var gotHTTP int
	if err := st.DB().QueryRow(`SELECT channel_id, deployment_id, plugin, http_status FROM ledger_events WHERE id = ?`, idOK).Scan(&gotCh, &gotDep, &gotPlug, &gotHTTP); err != nil {
		t.Fatal(err)
	}
	if gotCh != "ch1" || gotDep != "dep1" || gotPlug != "p1" || gotHTTP != 200 {
		t.Errorf("attribution/http mutated unexpectedly: ch=%q dep=%q plug=%q http=%d", gotCh, gotDep, gotPlug, gotHTTP)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{ID: idOK, Status: "ok"}); !errors.Is(err, ErrAttemptAlreadySettled) {
		t.Fatalf("double settle err = %v, want ErrAttemptAlreadySettled", err)
	}

	// Deployment switch without ChannelID clears old channel_id; nil HTTPStatus preserves existing value;
	// pre-existing higher tokens (incl. cache_read/cache_write) stay monotonic; negative token count marks
	// cost_pending=1 and keeps hold intact. (PG errAttemptUserMismatch fallback is tested in gateway PG tests.)
	seedHold(t, st, "req-neg", "bob", "USD", 300, now, now.Add(2*time.Hour))
	idNeg, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:    "req-neg",
		UserID:       "bob",
		Capability:   "model:chat",
		ChannelID:    "old-ch",
		DeploymentID: "dep-old",
		CreatedAt:    now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`UPDATE ledger_events SET http_status = 502, input_tokens = 15, output_tokens = 7, cache_read_tokens = 12, cache_write_tokens = 9 WHERE id = ?`, idNeg); err != nil {
		t.Fatal(err)
	}
	smallIn, negOut, smallCR, negCW := int64(5), int64(-1), int64(3), int64(-2)
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:               idNeg,
		Status:           "ok",
		DeploymentID:     "dep-new",
		Currency:         "USD",
		Microdollars:     &micro,
		PriceSource:      "rate_card",
		InputTokens:      &smallIn,
		OutputTokens:     &negOut,
		CacheReadTokens:  &smallCR,
		CacheWriteTokens: &negCW,
		SettledAt:        now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("SettleAttempt neg: %v", err)
	}
	var gotIn, gotOut, gotCR, gotCW int64
	var gotPending int
	var gotMicro sql.NullInt64
	if err := st.DB().QueryRow(`SELECT channel_id, deployment_id, http_status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, cost_pending, microdollars FROM ledger_events WHERE id = ?`, idNeg).
		Scan(&gotCh, &gotDep, &gotHTTP, &gotIn, &gotOut, &gotCR, &gotCW, &gotPending, &gotMicro); err != nil {
		t.Fatal(err)
	}
	if gotCh != "" || gotDep != "dep-new" || gotHTTP != 502 {
		t.Errorf("expected channel cleared and http_status=502 preserved: ch=%q dep=%q http=%d", gotCh, gotDep, gotHTTP)
	}
	if gotIn != 15 || gotOut != 7 || gotCR != 12 || gotCW != 9 {
		t.Errorf("expected monotonic tokens (15,7,12,9), got (%d,%d,%d,%d)", gotIn, gotOut, gotCR, gotCW)
	}
	if gotPending != 1 || gotMicro.Valid {
		t.Errorf("expected cost_pending=1 and microdollars=NULL, got pending=%d micro=%v", gotPending, gotMicro)
	}
	if _, ok := holdExpires(t, st, "req-neg"); !ok {
		t.Error("expected hold preserved when cost is pending")
	}

	// Aborted without tokens or dims shortens hold to SettledAt + CanceledDuration.
	origExp := now.Add(2 * time.Hour)
	settledAt := now.Add(5 * time.Second)
	seedHold(t, st, "req-abort-clean", "bob", "USD", 200, now, origExp)
	idAbortClean, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "req-abort-clean", UserID: "bob", Capability: "model:chat", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:          idAbortClean,
		Status:      "aborted",
		CostPending: true,
		SettledAt:   settledAt,
	}); err != nil {
		t.Fatalf("SettleAttempt abort clean: %v", err)
	}
	wantShort := hold.Timestamp(settledAt.Add(hold.CanceledDuration))
	if exp, ok := holdExpires(t, st, "req-abort-clean"); !ok || exp != wantShort {
		t.Errorf("abort clean hold = (%q, %v), want (%q, true)", exp, ok, wantShort)
	}

	// Aborted with dims keeps hold at original expiration.
	seedHold(t, st, "req-abort-dims", "bob", "USD", 200, now, origExp)
	idAbortDims, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "req-abort-dims", UserID: "bob", Capability: "model:chat", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:          idAbortDims,
		Status:      "aborted",
		CostPending: true,
		Dims:        []Dim{{Dim: "input", Quantity: 3}},
		SettledAt:   settledAt,
	}); err != nil {
		t.Fatalf("SettleAttempt abort dims: %v", err)
	}
	if exp, ok := holdExpires(t, st, "req-abort-dims"); !ok || exp != hold.Timestamp(origExp) {
		t.Errorf("abort with dims hold = (%q, %v), want (%q, true)", exp, ok, hold.Timestamp(origExp))
	}

	// Aborted with input or output tokens keeps hold at original expiration.
	zero := int64(0)
	for _, tc := range []struct {
		req string
		in  *int64
		out *int64
	}{
		{req: "req-abort-in", in: &zero},
		{req: "req-abort-out", out: &zero},
	} {
		seedHold(t, st, tc.req, "bob", "USD", 200, now, origExp)
		idAbortTok, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: tc.req, UserID: "bob", Capability: "model:chat", CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SettleAttempt(ctx, AttemptSettlement{
			ID:           idAbortTok,
			Status:       "aborted",
			CostPending:  true,
			InputTokens:  tc.in,
			OutputTokens: tc.out,
			SettledAt:    settledAt,
		}); err != nil {
			t.Fatalf("SettleAttempt %s: %v", tc.req, err)
		}
		if exp, ok := holdExpires(t, st, tc.req); !ok || exp != hold.Timestamp(origExp) {
			t.Errorf("%s hold = (%q, %v), want (%q, true)", tc.req, exp, ok, hold.Timestamp(origExp))
		}
	}

	// Unknown outcome keeps hold at original expiration.
	seedHold(t, st, "req-unknown", "bob", "USD", 200, now, origExp)
	idUnknown, err := l.BeginAttempt(ctx, AttemptIntent{RequestID: "req-unknown", UserID: "bob", Capability: "model:chat", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.SettleAttempt(ctx, AttemptSettlement{
		ID:           idUnknown,
		Status:       "unknown",
		Currency:     "USD",
		Microdollars: &micro,
		PriceSource:  "rate_card",
		SettledAt:    settledAt,
	}); err != nil {
		t.Fatalf("SettleAttempt unknown: %v", err)
	}
	if exp, ok := holdExpires(t, st, "req-unknown"); !ok || exp != hold.Timestamp(origExp) {
		t.Errorf("unknown hold = (%q, %v), want (%q, true)", exp, ok, hold.Timestamp(origExp))
	}
}
