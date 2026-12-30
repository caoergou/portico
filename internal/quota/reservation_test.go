package quota_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

var ctx = context.Background()

func TestBoundNotBelowActual(t *testing.T) {
	in, out, cache := int64(1_000_000), int64(2_000_000), int64(7_000_000)
	rates := pricing.ResolvedRates{Source: pricing.SourceRateCard, Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out, CacheWriteMicrodollarsPer1M: &cache}
	for _, tc := range []struct {
		name, text string
		cached     bool
	}{
		{"all cache write", strings.Repeat("a", 768), true},
		{"dense tokens", strings.Repeat("界#:=é", 128), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input, err := quota.Input(map[string]any{"messages": []any{map[string]any{"content": tc.text}}})
			if err != nil {
				t.Fatal(err)
			}
			// Take one billable token per encoded byte, including the envelope.
			usage := pricing.Usage{"input_tokens": float64(input), "output_tokens": 3}
			if tc.cached {
				usage["input_tokens"] = 0
				usage["cache_write_tokens"] = float64(input)
			}
			actual, _, pending := pricing.ComputeMicrodollars(rates, usage)
			hold, err := quota.ManagedAmount(rates, input, 3, 1)
			if err != nil || pending || actual == nil || hold < *actual || input < int64(len(tc.text)) {
				t.Fatalf("bytes=%d actual=%v hold=%d pending=%v err=%v", input, actual, hold, pending, err)
			}
		})
	}
}

func TestRestartLeftover(t *testing.T) {
	const env = "TOLLARCH_QUOTA_RESTART_TEST_DIR"
	at := time.Date(2036, 12, 15, 0, 0, 0, 0, time.UTC)
	lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 10}
	if dir := os.Getenv(env); dir != "" {
		st, err := access.OpenSQLiteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := reserve(st, "interrupted", 10, at, time.UTC, lim); err != nil {
			t.Fatal(err)
		}
		if _, err = st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: "interrupted", UserID: "alice", CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		// Exit without closing or settling the database, as in a crash.
		os.Exit(0)
	}
	dir := t.TempDir()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRestartLeftover$")
	cmd.Env = append(os.Environ(), env+"="+dir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("pre-restart process: %v: %s", err, out)
	}
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	led, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	defer led.Close()
	next := time.Date(2037, 1, 1, 0, 0, 0, 0, time.UTC)
	detail(t, reserve(st, "same-period", 1, at.Add(23*time.Hour+59*time.Minute), time.UTC, lim), "person", quota.Monthly, 0, next)
	if err := reserve(st, "after-retention", 10, at.Add(24*time.Hour), time.UTC, lim); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := st.DB().QueryRow(`SELECT count(*) FROM quota_reservations WHERE request_id='interrupted'`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("expired rows=%d err=%v", rows, err)
	}
	var status string
	var pending bool
	if err := st.DB().QueryRow(`SELECT status,cost_pending FROM ledger_events WHERE request_id='interrupted'`).Scan(&status, &pending); err != nil || status != "unknown" || !pending {
		t.Fatalf("recovered status=%q pending=%v err=%v", status, pending, err)
	}
}

func storeFor(t *testing.T) *access.SQLiteStore {
	t.Helper()
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func reserve(st quota.Store, id string, amount int64, now time.Time, loc *time.Location, limits ...quota.Limit) error {
	return quota.Reserve(ctx, st, id, "alice", "USD", amount, now, loc, limits)
}

func detail(t *testing.T, err error, layer string, period quota.Period, spent int64, end time.Time) {
	t.Helper()
	var d *quota.BudgetDetail
	if !errors.Is(err, access.ErrBudget) || !errors.As(err, &d) || d.Layer != layer || d.Period != map[quota.Period]string{quota.Daily: "day", quota.Weekly: "week", quota.Monthly: "month"}[period] || d.Spent != float64(spent)/1e6 || !d.ResetsAt.Equal(end) || d.Currency != "USD" {
		t.Fatalf("budget detail: %+v, error: %v", d, err)
	}
}

func charge(t *testing.T, st *access.SQLiteStore, id string, at time.Time, amount int64) {
	t.Helper()
	row, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: id, UserID: "alice", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.SettleAttempt(ctx, access.AttemptSettlement{ID: row, Status: "ok", Currency: "USD", Microdollars: &amount}); err != nil {
		t.Fatal(err)
	}
}

func TestSpendIncludesPricedFailuresButExcludesUnknownDeniedAndExempt(t *testing.T) {
	st := storeFor(t)
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 125}
	settle := func(requestID, status string, amount int64, pending, exempt bool) {
		t.Helper()
		id, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: requestID, UserID: "alice", CreatedAt: at, QuotaExempt: exempt})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SettleAttempt(ctx, access.AttemptSettlement{ID: id, Status: status, Currency: "USD", Microdollars: &amount, PriceSource: "rate_card", CostPending: pending}); err != nil {
			t.Fatal(err)
		}
	}
	settle("priced-error", "error", 125, false, false)
	spend, err := quota.ReadSpend(ctx, st, "alice", at, quota.Calendar{Location: time.UTC}, []quota.Limit{lim}, nil)
	if err != nil || len(spend) != 1 || spend[0].Spent == nil || *spend[0].Spent != 125 || spend[0].Remaining == nil || *spend[0].Remaining != 0 {
		t.Fatalf("priced failure spend: %+v, %v", spend, err)
	}

	// 待核价、拒绝和豁免行都不能增加已消费金额。
	settle("denied", "denied", 500, false, false)
	settle("pending", "error", 900, true, false)
	settle("unknown-source", "error", 900, false, false)
	settle("unknown-status", "error", 900, false, false)
	// 分别构造只触犯单一过滤条件的异常行，确保 cost_pending=0、price_source<>'unknown' 与 status NOT IN(...) 各自独立生效。
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`UPDATE ledger_events SET microdollars=900, currency='USD', price_source='rate_card' WHERE request_id='pending'`,
			`UPDATE ledger_events SET price_source='unknown' WHERE request_id='unknown-source'`,
			`UPDATE ledger_events SET status='unknown' WHERE request_id='unknown-status'`,
		} {
			if _, err := tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	settle("exempt", "ok", 700, false, true)
	spend, err = quota.ReadSpend(ctx, st, "alice", at, quota.Calendar{Location: time.UTC}, []quota.Limit{lim}, nil)
	if err != nil || len(spend) != 1 || spend[0].Spent == nil || *spend[0].Spent != 125 || spend[0].Remaining == nil || *spend[0].Remaining != 0 {
		t.Fatalf("requests without a known cost must not change the known spend: %+v, %v", spend, err)
	}
	// 可用性检查仍按已定损行计算，恰好只计入失败请求的 125 微美元。
	detail(t, quota.CheckAvailable(ctx, st, "alice", at, time.UTC, []quota.Limit{lim}, nil), "person", quota.Monthly, 125, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
}

func TestLayersIndependent(t *testing.T) {
	st := storeFor(t)
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	group := []quota.Limit{{Currency: "USD", Period: quota.Monthly, Amount: 10}, {Currency: "USD", Period: quota.Monthly, Amount: 20}}
	person := []quota.Limit{{Currency: "USD", Period: quota.Daily, Amount: 5}}
	charge(t, st, "yesterday", at.AddDate(0, 0, -1), 13)
	charge(t, st, "today", at, 2)
	effective := quota.Effective(nil, group, person)
	if err := reserve(st, "one", 3, at, time.UTC, effective...); err != nil {
		t.Fatal(err)
	}
	detail(t, reserve(st, "person", 1, at, time.UTC, effective...), "person", quota.Daily, 2, at.Truncate(24*time.Hour).AddDate(0, 0, 1))
	detail(t, reserve(st, "group", 3, at.Add(13*time.Hour), time.UTC, effective...), "group", quota.Monthly, 15, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	effective = quota.Effective(nil, group, []quota.Limit{{Currency: "USD", Period: quota.Monthly, Amount: 14}})
	detail(t, reserve(st, "override", 1, at, time.UTC, effective...), "person", quota.Monthly, 15, time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
}

func TestPeriodsIndependent(t *testing.T) {
	st := storeFor(t)
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	charge(t, st, "today", at, 1_000_000)
	charge(t, st, "yesterday", at.AddDate(0, 0, -1), 2_000_000)
	limits := quota.Effective(nil, nil, []quota.Limit{{Currency: "USD", Period: quota.Daily, Amount: 1_000_000}, {Currency: "USD", Period: quota.Monthly, Amount: 10_000_000}})
	detail(t, reserve(st, "call", 1, at, time.UTC, limits...), "person", quota.Daily, 1_000_000, time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC))
}

func TestTimezoneBoundary(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	monday := time.Date(2026, 12, 7, 0, 0, 0, 0, loc)
	for _, p := range []quota.Period{quota.Daily, quota.Weekly} {
		t.Run(string(p), func(t *testing.T) {
			st := storeFor(t)
			before := monday.Add(-time.Millisecond)
			lim := quota.Limit{Layer: "person", Currency: "USD", Period: p, Amount: 9}
			id := string(p)
			if err := reserve(st, id+"before", 9, before, loc, lim); err != nil {
				t.Fatal(err)
			}
			detail(t, reserve(st, id+"old", 1, before, loc, lim), "person", p, 0, monday)
			if err := quota.Release(ctx, st, id+"before"); err != nil {
				t.Fatal(err)
			}
			charge(t, st, id+"actual", before, 9)
			if err := reserve(st, id+"after", 9, monday, loc, lim); err != nil {
				t.Fatal(err)
			}
			if err := quota.Release(ctx, st, id+"after"); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRetryIdempotent(t *testing.T) {
	st := storeFor(t)
	now := time.Now()
	lim := quota.Limit{Currency: "USD", Period: quota.Monthly, Amount: 10}
	for _, n := range []int64{4, 8, 3} {
		if err := reserve(st, "same", n, now, time.UTC, lim); err != nil {
			t.Fatal(err)
		}
	}
	var count, held int
	if err := st.DB().QueryRow(`SELECT count(*),sum(amount) FROM quota_reservations`).Scan(&count, &held); err != nil || count != 1 || held != 8 {
		t.Fatalf("rows=%d held=%d err=%v", count, held, err)
	}
}

// afterCommit observes the first instant at which another reservation can enter.
type afterCommit struct {
	*access.SQLiteStore
	inspect func()
}

func (s *afterCommit) WithTx(ctx context.Context, f func(*sql.Tx) error) error {
	err := s.SQLiteStore.WithTx(ctx, f)
	if err == nil && s.inspect != nil {
		inspect := s.inspect
		s.inspect = nil
		inspect()
	}
	return err
}

func TestReservationAndChargeReplaceAtomically(t *testing.T) {
	for _, viaMeter := range []bool{false, true} {
		name := "access"
		if viaMeter {
			name = "meter"
		}
		t.Run(name, func(t *testing.T) {
			st := storeFor(t)
			wrapped := &afterCommit{SQLiteStore: st}
			led, err := meter.NewWithStore(wrapped)
			if err != nil {
				t.Fatal(err)
			}
			defer led.Close()
			at := time.Now()
			lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 10}
			if err = reserve(st, "first", 10, at, time.UTC, lim); err != nil {
				t.Fatal(err)
			}
			id, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: "first", UserID: "alice", CreatedAt: at})
			if err != nil {
				t.Fatal(err)
			}
			observe := func() {
				if err := reserve(st, "next", 6, at, time.UTC, lim); err != nil {
					t.Fatalf("saw settled charge and old hold together: %v", err)
				}
			}
			amount := int64(4)
			if viaMeter {
				wrapped.inspect = observe
				err = led.SettleAttempt(ctx, meter.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &amount})
			} else {
				// Abort a release via trigger. The ledger update must also roll back.
				if _, err = st.DB().Exec(`CREATE TRIGGER reject_release BEFORE DELETE ON quota_reservations BEGIN SELECT RAISE(ABORT,'forced release failure'); END`); err != nil {
					t.Fatal(err)
				}
				if err = st.SettleAttempt(ctx, access.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &amount}); err == nil {
					t.Fatal("settlement committed despite failing release")
				}
				if _, err = st.DB().Exec(`DROP TRIGGER reject_release`); err != nil {
					t.Fatal(err)
				}
				err = st.SettleAttempt(ctx, access.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &amount})
				observe()
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSpentAndHeldAtLimitRefusesEvenAZeroReservation(t *testing.T) {
	st := storeFor(t)
	at := time.Date(2036, 12, 8, 12, 0, 0, 0, time.UTC)
	lim := quota.Limit{Currency: "USD", Period: quota.Daily, Amount: 100}
	charge(t, st, "spent", at, 40)
	if err := reserve(st, "first", 60, at, time.UTC, lim); err != nil {
		t.Fatalf("reservation should be allowed to fill the remaining headroom: %v", err)
	}
	if err := quota.CheckAvailable(ctx, st, "alice", at, time.UTC, []quota.Limit{lim}, nil); !errors.Is(err, access.ErrBudget) {
		t.Fatalf("availability at the exact limit: %v", err)
	}
	if err := reserve(st, "another", 0, at, time.UTC, lim); !errors.Is(err, access.ErrBudget) {
		t.Fatalf("zero reservation at the exact limit: %v", err)
	}
	if err := reserve(st, "first", 60, at, time.UTC, lim); err != nil {
		t.Fatalf("idempotent retry must exclude its own hold: %v", err)
	}
}
