package quota

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

type txOnly struct {
	access.QuotaTx
	tx *sql.Tx
}

func (q txOnly) SQLTx() *sql.Tx { return q.tx }

func boundStore(t testing.TB) (*access.SQLiteStore, *meter.Ledger) {
	t.Helper()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	return st, l
}

// rowByRow is the rule that the sums in the database must reproduce: read every
// row, prefer an original amount in the currency of the limit, round each up.
func rowByRow(ctx context.Context, tx *sql.Tx, currency string, rates map[string]float64, ledgerWhere string, ledgerArgs []any, holdWhere string, holdArgs []any) (spent, held int64, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT currency, microdollars, 0, native_currency, native_cost_micros FROM ledger_events
		WHERE `+ledgerWhere+` AND microdollars IS NOT NULL AND cost_pending=0 AND price_source<>'unknown'
		AND status NOT IN ('denied','unknown','pending') AND quota_exempt=0
		UNION ALL SELECT currency, amount, 1, '', 0 FROM quota_reservations WHERE `+holdWhere, append(ledgerArgs, holdArgs...)...)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var from, native string
		var amount, nativeAmount int64
		var isHold bool
		if err := rows.Scan(&from, &amount, &isHold, &native, &nativeAmount); err != nil {
			return 0, 0, err
		}
		if native == currency && nativeAmount > 0 {
			from, amount = native, nativeAmount
		}
		converted, err := Convert(amount, from, currency, rates)
		if err != nil {
			return 0, 0, err
		}
		if isHold {
			held += converted
		} else {
			spent += converted
		}
	}
	return spent, held, rows.Err()
}

func TestSpendSumsMatchRowByRowConversion(t *testing.T) {
	ctx := context.Background()
	st, l := boundStore(t)
	// A settlement removes holds that expired by the clock of the machine.
	base := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 1)
	rates := map[string]float64{"CNY": 0.13895, "EUR": 1.1, "JPY": 0.0067}
	r := rand.New(rand.NewPCG(1, 2))
	users, keys := []string{"alice", "bob", "carol"}, []string{"k1", "k2"}
	for i := range 400 {
		at := base.Add(time.Duration(r.IntN(48*60)) * time.Minute)
		user, id := users[r.IntN(3)], fmt.Sprintf("r%d", i)
		capability := "model:echo"
		if r.IntN(20) == 0 {
			capability = "channel:probe/x"
		}
		row, err := l.BeginAttempt(ctx, meter.AttemptIntent{RequestID: id, UserID: user, KeyID: keys[r.IntN(2)], Capability: capability, CreatedAt: at, QuotaExempt: r.IntN(15) == 0})
		if err != nil {
			t.Fatal(err)
		}
		if r.IntN(12) == 0 {
			if err := Reserve(ctx, st, id, user, []string{"USD", "CNY", "EUR"}[r.IntN(3)], int64(r.IntN(1000)), at, time.UTC, nil); err != nil {
				t.Fatal(err)
			}
			continue // still running
		}
		// Few distinct amounts, so that equal ones meet; a third of them are zero.
		native, currency := int64(r.IntN(3)*r.IntN(40)), []string{"USD", "CNY", "EUR", "JPY"}[r.IntN(4)]
		s := meter.AttemptSettlement{ID: row, Status: "ok", Currency: currency, Microdollars: &native, PriceSource: "rate_card", SettledAt: at}
		switch r.IntN(6) {
		case 0:
			s.Microdollars, s.PriceSource, s.CostPending = nil, "unknown", true
		case 1, 2, 3: // converted when it was settled, at the rate of that day
			usd, bps, err := Settle(native, currency, map[string]float64{"CNY": 0.2, "EUR": 1.3, "JPY": 0.01})
			if err != nil {
				t.Fatal(err)
			}
			s.Currency, s.Microdollars, s.NativeCurrency, s.NativeCostMicros, s.FXRateBps = "USD", &usd, currency, native, bps
		}
		if err := l.SettleAttempt(ctx, s); err != nil {
			t.Fatal(err)
		}
	}

	now := base.Add(20 * time.Hour) // the first holds have not expired
	windows := [][2]time.Time{
		{base, base.Add(24 * time.Hour)},
		{base.Add(5*time.Hour + 30*time.Minute), base.Add(29*time.Hour + 30*time.Minute)},
		{base.Add(17 * time.Minute), base.Add(41 * time.Minute)},
		{base, base.Add(72 * time.Hour)},
	}
	compared, refused, holding := 0, 0, 0
	for _, available := range []map[string]float64{rates, {"CNY": 0.13895, "EUR": 1.1}, nil} {
		for _, currency := range []string{"USD", "CNY", "EUR", "JPY"} {
			for _, w := range windows {
				start, end := timestamp(w[0]), timestamp(w[1])
				if err := st.WithTx(ctx, func(tx *sql.Tx) error {
					check := func(name string, got func() (int64, int64, error), where string, args []any, holds string, holdArgs []any) {
						t.Helper()
						wantSpent, wantHeld, wantErr := rowByRow(ctx, tx, currency, available, where, args, holds, holdArgs)
						spent, held, err := got()
						if spent != wantSpent || held != wantHeld || (err == nil) != (wantErr == nil) || errors.Is(err, ErrMissingExchangeRate) != errors.Is(wantErr, ErrMissingExchangeRate) {
							t.Errorf("%s in %s %v at %v: %d, %d, %v; row by row %d, %d, %v", name, currency, w, available, spent, held, err, wantSpent, wantHeld, wantErr)
						}
						if compared++; err != nil {
							refused++
						}
						if held > 0 {
							holding++
						}
					}
					member, memberHolds := `user_id=? AND created_at>=? AND created_at<? AND capability NOT LIKE 'channel:probe/%'`,
						`user_id=? AND request_id<>? AND created_at>=? AND created_at<? AND `+hold.Live
					for _, user := range users {
						args, holds := []any{user, start, end}, []any{user, "r1", start, end, timestamp(now)}
						check("member "+user, func() (int64, int64, error) {
							return totals(ctx, tx, user, currency, "r1", w[0], w[1], now, available)
						}, member, args, memberHolds, holds)
						check("reservation "+user, func() (int64, int64, error) {
							return reserveTotals(ctx, tx, user, currency, "r1", w[0], w[1], now, available)
						}, member, args, memberHolds, holds)
					}
					for _, key := range keys {
						check("key "+key, func() (int64, int64, error) {
							return SumKeySpendAndHoldsInTx(ctx, txOnly{tx: tx}, key, "bob", "r1", now, currency, available)
						}, `key_id=? AND capability NOT LIKE 'channel:probe/%'`, []any{key}, `user_id=? AND request_id<>? AND `+hold.Live+` AND request_id IN (SELECT request_id FROM ledger_events WHERE key_id=?)`,
							[]any{"bob", "r1", timestamp(now), key})
					}
					check("pool", func() (int64, int64, error) {
						return SumMembersWindowSpendAndHoldsInTx(ctx, txOnly{tx: tx}, []string{"alice", "carol"}, "r1", w[0], w[1], now, currency, available)
					}, `user_id IN ('alice','carol') AND created_at>=? AND created_at<? AND capability NOT LIKE 'channel:probe/%'`, []any{start, end},
						`user_id IN ('alice','carol') AND request_id<>? AND created_at>=? AND created_at<? AND `+hold.Live, []any{"r1", start, end, timestamp(now)})
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if refused == 0 || refused == compared {
		t.Fatalf("%d of %d comparisons had no rate: the cases are one-sided", refused, compared)
	}
	if holding == 0 {
		t.Fatal("no comparison had a hold")
	}
}

// insertSpend writes counted rows directly, n for each amount.
func insertSpend(t testing.TB, st *access.SQLiteStore, at time.Time, n int, currency string, amounts ...int64) {
	t.Helper()
	if err := st.WithTx(context.Background(), func(tx *sql.Tx) error {
		for i := range n {
			for _, amount := range amounts {
				if _, err := tx.Exec(`INSERT INTO ledger_events(id, request_id, user_id, key_id, capability, status, price_source, currency, microdollars, native_currency, created_at)
					VALUES(lower(hex(randomblob(8))), 'r', 'alice', 'k', 'model:echo', 'ok', 'rate_card', ?, ?, ?, ?)`, currency, amount, currency, timestamp(at.Add(time.Duration(i)*time.Millisecond))); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func keySpend(st *access.SQLiteStore, at time.Time, currency string, rates map[string]float64) (spent int64, err error) {
	err = st.WithTx(context.Background(), func(tx *sql.Tx) (err error) {
		spent, _, err = SumKeySpendAndHoldsInTx(context.Background(), txOnly{tx: tx}, "k", "alice", "", at, currency, rates)
		return err
	})
	return spent, err
}

// Adding up before converting would count 3 here and let the limit slip.
func TestEveryForeignRowRoundsUpByItself(t *testing.T) {
	st, _ := boundStore(t)
	at := time.Now()
	insertSpend(t, st, at, 4, "CNY", 1, 2, 3) // 0.14, 0.28 and 0.42 round up to 1 each
	if spent, err := keySpend(st, at, "USD", map[string]float64{"CNY": 0.14}); err != nil || spent != 12 {
		t.Fatalf("spent %d (%v), want 12", spent, err)
	}
}

func TestInvalidSpendIsRefused(t *testing.T) {
	at := time.Now()
	rates := map[string]float64{"CNY": 1}
	for name, amounts := range map[string][]int64{
		"more than can be counted": {math.MaxInt64, math.MaxInt64},
		"a negative amount":        {-5, 100},
	} {
		for _, currency := range []string{"USD", "CNY"} {
			st, _ := boundStore(t)
			insertSpend(t, st, at, 1, currency, amounts...)
			if spent, err := keySpend(st, at, "USD", rates); err == nil {
				t.Errorf("%s in %s counted as %d", name, currency, spent)
			}
		}
	}
}

// SQLite stores a text in a column of numbers and adds it up as 0.
func TestDamagedSpendIsRefused(t *testing.T) {
	at := time.Now()
	rates := map[string]float64{"CNY": 1}
	for _, damage := range []string{
		`microdollars='abc'`,
		`microdollars=x'616263'`,
		`microdollars=50.5`,
		`native_currency='USD', native_cost_micros='abc'`,
	} {
		for _, currency := range []string{"USD", "CNY"} {
			st, _ := boundStore(t)
			insertSpend(t, st, at, 1, currency, 0, 200, 100)
			if spent, err := keySpend(st, at, "USD", rates); err != nil || spent != 300 {
				t.Fatalf("%s: spent %d (%v), want 300", currency, spent, err)
			}
			res, err := st.DB().Exec(`UPDATE ledger_events SET ` + damage + ` WHERE rowid=(SELECT MAX(rowid) FROM ledger_events)`)
			if err != nil {
				t.Fatal(err)
			}
			if n, err := res.RowsAffected(); err != nil || n != 1 {
				t.Fatalf("%d rows damaged: %v", n, err)
			}
			if spent, err := keySpend(st, at, "USD", rates); err == nil {
				t.Errorf("%s with %s counted as %d", currency, damage, spent)
			}
		}
	}

	// The hourly totals of a member.
	st, l := boundStore(t)
	hour := at.UTC().Truncate(time.Hour)
	settle := func(id string, at time.Time) {
		t.Helper()
		row, err := l.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: id, UserID: "alice", Capability: "model:echo", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		amount := int64(100)
		if err := l.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: row, Status: "ok", Currency: "USD", Microdollars: &amount, PriceSource: "rate_card", SettledAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	settle("a", hour)
	settle("b", hour.Add(-time.Hour))
	read := func() (spent int64, err error) {
		err = st.WithTx(t.Context(), func(tx *sql.Tx) (err error) {
			spent, _, err = reserveTotals(t.Context(), tx, "alice", "USD", "new", hour.Add(-5*time.Hour), hour.Add(time.Hour), at, nil)
			return err
		})
		return spent, err
	}
	if spent, err := read(); err != nil || spent != 200 {
		t.Fatalf("spent %d (%v), want 200", spent, err)
	}
	settleInStore := func(id string, at time.Time) {
		t.Helper()
		row, err := st.InsertAttemptIntent(t.Context(), access.AttemptIntent{RequestID: id, UserID: "alice", Capability: "model:echo", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		amount := int64(100)
		if err := st.SettleAttempt(t.Context(), access.AttemptSettlement{ID: row, Status: "ok", Currency: "USD", Microdollars: &amount, PriceSource: "rate_card"}); err != nil {
			t.Fatal(err)
		}
	}
	for i, damage := range []string{`'abc'`, `50.5`, `-50`} {
		if _, err := st.DB().Exec(`UPDATE usage_window_rollups SET settled_micros=` + damage + ` WHERE bucket_start=(SELECT MIN(bucket_start) FROM usage_window_rollups)`); err != nil {
			t.Fatal(err)
		}
		if spent, err := read(); err == nil {
			t.Errorf("an hour of %s counted as %d", damage, spent)
		}
		// The next settlement in that hour must not turn it into a sound number.
		settle(fmt.Sprint("late", i), hour.Add(-time.Hour))
		if spent, err := read(); err == nil {
			t.Errorf("an hour of %s counted as %d after one more request", damage, spent)
		}
		settleInStore(fmt.Sprint("later", i), hour.Add(-time.Hour))
		if spent, err := read(); err == nil {
			t.Errorf("an hour of %s counted as %d after a settlement in the store", damage, spent)
		}
	}
}

// A hold turns into spend and never counts twice or not at all.
func TestReservationsAndSettlementsInterleave(t *testing.T) {
	ctx := context.Background()
	st, l := boundStore(t)
	loc := time.FixedZone("half", 5*3600+1800) // no hour of UTC starts its day
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	rates := map[string]float64{"CNY": 0.14}
	limits := []Limit{{Layer: "person", Currency: "CNY", Period: Daily, Amount: 1000}}
	reserve := func(id string, amount int64) error {
		return st.WithTx(ctx, func(tx *sql.Tx) error {
			return ReserveTx(ctx, tx, id, "alice", "CNY", amount, at, at, Calendar{Location: loc}, limits, rates)
		})
	}
	for i := range 9 {
		id := fmt.Sprintf("r%d", i)
		if err := reserve(id, 200); err != nil {
			t.Fatalf("request %d with %d spent: %v", i, i*100, err)
		}
		if room := int64(1000 - i*100 - 200); room > 0 && reserve("over", room+1) == nil {
			t.Fatalf("request %d: more than the %d left was held", i, room)
		}
		row, err := l.BeginAttempt(ctx, meter.AttemptIntent{RequestID: id, UserID: "alice", Capability: "model:echo", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		usd := int64(14)
		if err := l.SettleAttempt(ctx, meter.AttemptSettlement{ID: row, Status: "ok", Currency: "USD", Microdollars: &usd, NativeCurrency: "CNY", NativeCostMicros: 100, PriceSource: "rate_card"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := reserve("last", 101); !errors.Is(err, access.ErrBudget) {
		t.Fatalf("101 with 100 left: %v", err)
	}
	if err := reserve("last", 100); err != nil {
		t.Fatalf("100 with 100 left: %v", err)
	}
}

func TestSpendSumsUseIndexes(t *testing.T) {
	const snapshot = "; SEARCH quota_reservation_usd USING INDEX sqlite_autoindex_quota_reservation_usd_1 (hold_id=?) LEFT-JOIN"
	st, _ := boundStore(t)
	key, pool := `key_id=? AND capability NOT LIKE 'channel:probe/%'`, `user_id IN (?,?) AND `+periodSQL(time.Now(), time.Now())+` AND capability NOT LIKE 'channel:probe/%'`
	byKey := "SEARCH ledger_events USING INDEX idx_ledger_events_key_created (key_id=?)"
	byUser := "SEARCH ledger_events USING INDEX idx_ledger_events_user_created (user_id=? AND created_at>? AND created_at<?)"
	for _, tc := range []struct{ name, query, want string }{
		{"deleted accounts", hold.UnplacedSQL, "SCAN k USING COVERING INDEX idx_api_keys_service_user; CORRELATED SCALAR SUBQUERY 1; SEARCH p USING COVERING INDEX sqlite_autoindex_principals_1 (id=?); CORRELATED SCALAR SUBQUERY 2; SEARCH l USING INDEX idx_ledger_events_user_created (user_id=? AND created_at>? AND created_at<?); CORRELATED SCALAR SUBQUERY 3; SEARCH r USING INDEX idx_quota_reservations_user (user_id=?)"},
		{"key, same currency", sameCurrencySQL + key + ") counted", byKey},
		{"key, others", otherCurrencySQL + key, byKey},
		{"pool, same currency", sameCurrencySQL + pool + ") counted", byUser},
		{"pool, others", otherCurrencySQL + pool, byUser},
		{"holds", holdsSQL + `user_id=? AND request_id<>? AND ` + hold.Live, "SEARCH quota_reservations USING INDEX idx_quota_reservations_user (user_id=?)" + snapshot},
		{"holds of a key", holdsSQL + keyHoldsSQL, "SEARCH quota_reservations USING INDEX idx_quota_reservations_user (user_id=?); " +
			"CORRELATED SCALAR SUBQUERY 1; SEARCH l USING INDEX idx_ledger_events_request_id (request_id=?)" + snapshot},
	} {
		rows, err := st.DB().Query("EXPLAIN QUERY PLAN "+tc.query, make([]any, strings.Count(tc.query, "?"))...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		t.Logf("%s: %s", tc.name, strings.Join(plan, "; "))
		if got := strings.Join(plan, "; "); got != tc.want {
			t.Errorf("%s: plan %q, want %q", tc.name, got, tc.want)
		}
	}
}

// BenchmarkKeySpend compares reading 10,000 rows of a key, among 100,000,
// with adding them up in the database.
func BenchmarkKeySpend(b *testing.B) {
	ctx, at := context.Background(), time.Now()
	rates := map[string]float64{"CNY": 1}
	for _, mix := range []string{"one currency", "half foreign"} {
		st, _ := boundStore(b)
		insertSpend(b, st, at, 5_000, "USD", 7, 9)
		insertSpend(b, st, at, 90_000, "USD", 11)
		change := `UPDATE ledger_events SET key_id='other' WHERE microdollars=11`
		if mix == "half foreign" {
			change += `; UPDATE ledger_events SET currency='CNY', native_currency='CNY' WHERE microdollars=9`
		}
		if _, err := st.DB().Exec(change); err != nil {
			b.Fatal(err)
		}
		run := func(name string, sum func(*sql.Tx) (int64, int64, error)) {
			b.Run(mix+"/"+name, func(b *testing.B) {
				for b.Loop() {
					if err := st.WithTx(ctx, func(tx *sql.Tx) error {
						_, _, err := sum(tx)
						return err
					}); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
		byRow := func(tx *sql.Tx) (int64, int64, error) {
			return rowByRow(ctx, tx, "USD", rates, `key_id=? AND capability NOT LIKE 'channel:probe/%'`, []any{"k"}, `user_id=? AND `+hold.Live, []any{"alice", timestamp(at)})
		}
		run("sum", func(tx *sql.Tx) (int64, int64, error) {
			return SumKeySpendAndHoldsInTx(ctx, txOnly{tx: tx}, "k", "alice", "", at, "USD", rates)
		})
		run("rows", byRow)
		if _, err := st.DB().Exec(`DROP INDEX idx_ledger_events_key_created`); err != nil {
			b.Fatal(err)
		}
		run("rows without the index", byRow)
	}
}
