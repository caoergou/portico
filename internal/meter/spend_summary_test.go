package meter

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func openSpendLedger(t testing.TB) (*Ledger, *access.SQLiteStore) {
	t.Helper()
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	return l, st
}

func TestEachCostReadsBillingGroup(t *testing.T) {
	l, _ := openSpendLedger(t)
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	micros := int64(250_000)
	team := "data"
	for _, row := range []Row{
		{Time: now, RequestID: "with-team", User: "bob", BillingGroupID: &team, Capability: "model:m", Status: "ok", Microdollars: &micros, Currency: "USD", PriceSource: "rate_card"},
		{Time: now.Add(time.Second), RequestID: "without-team", User: "bob", Capability: "model:m", Status: "ok", Microdollars: &micros, Currency: "USD", PriceSource: "rate_card"},
	} {
		if err := l.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	var got []string
	if err := l.EachCost(t.Context(), UsageFilter{}, false, func(r Row) {
		if r.BillingGroupID == nil {
			got = append(got, "")
		} else {
			got = append(got, *r.BillingGroupID)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, []string{"data", ""}) {
		t.Fatalf("EachCost BillingGroupIDs = %v, want [data \"\"]", got)
	}
}

// EachCost leaves out only what no reader of costs may need: for every mix of
// status, price and lists the cost is that of the complete row, and the lists
// are missing only on a success at a known amount.
func TestEachCostAgreesWithCompleteRows(t *testing.T) {
	l, st := openSpendLedger(t)
	const (
		known    = `[{"dim":"input_tokens","quantity":3,"currency":"USD","cost":0.25,"price_status":"known"},{"dim":"calls","quantity":1,"currency":"CNY","cost":0.5}]`
		attempts = `[{"attempt_id":"a","plugin":"late","deployment_id":"dep","connection_id":"conn","status":"ok"}]`
		skipped  = `[{"plugin":"p","reason":"rate_limited"}]`
	)
	n := 0
	if err := st.WithTx(t.Context(), func(tx *sql.Tx) error {
		for _, status := range []string{"ok", "succeeded", "success", "error", "failed", "aborted", "denied", "unknown", "pending"} {
			for _, source := range []string{"rate_card", "dims", "unknown", ""} {
				for _, micros := range []any{nil, 0, 1_500_001} {
					for _, pending := range []int{0, 1} {
						for _, plugin := range []string{"", "early"} {
							for _, dims := range []string{"[]", known, "{damaged"} {
								n++
								if _, err := tx.Exec(`INSERT INTO ledger_events (id, request_id, user_id, principal_kind, capability, plugin, requested_model, slot_revision, status, error_code,
									microdollars, currency, price_source, cost_pending, latency_ms, dims_json, attempts_json, skipped_json, created_at)
									VALUES (?, ?, 'bob', 'human', 'model:m', ?, 'fast', 2, ?, 'why', ?, ' usd ', ?, ?, 7, ?, ?, ?, ?)`,
									fmt.Sprintf("r%04d", n), fmt.Sprintf("r%04d", n), plugin, status, micros, source, pending, dims, attempts, skipped,
									formatTimeRFC3339Nano(time.Date(2026, 12, 1, 0, 0, n, 0, time.UTC))); err != nil {
									return err
								}
							}
						}
					}
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var complete []Row
	mustEach(t, l, func(r Row) { complete = append(complete, r) })
	for _, quantities := range []bool{false, true} {
		i, light := 0, 0
		if err := l.EachCost(t.Context(), UsageFilter{}, quantities, func(got Row) {
			want := complete[i]
			i++
			name := want.RequestID
			if !reflect.DeepEqual(got.CostSummary(), want.CostSummary()) {
				t.Errorf("%s: cost %+v, want %+v", name, got.CostSummary(), want.CostSummary())
			}
			if len(got.Attempts) == 0 {
				light++
				if want.CostPending || want.Status != "ok" && want.Status != "succeeded" {
					t.Errorf("%s: a row with status %s lost its evidence", name, want.Status)
				}
				want.Attempts, want.Skipped = nil, nil
			}
			if len(got.Dims) == 0 && !quantities && !want.CostPending && (want.Status == "ok" || want.Status == "succeeded") {
				want.Dims = nil
			}
			want.RequestID, want.ChannelID, want.DeploymentID, want.UpstreamModel, want.Protocol, want.Origin = "", "", "", "", "", ""
			want.BilledServiceTier, want.NativeCurrency, want.FXRateBps, want.OrgShareBps = "", "", 0, 0
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s:\n got %+v\nwant %+v", name, got, want)
			}
		}); err != nil {
			t.Fatal(err)
		}
		if i != n || light == 0 {
			t.Errorf("%d of %d rows, %d of them without evidence", i, n, light)
		}
	}
}

// The month is a UTC month. Tests of a provider count toward neither the soft budget
// nor a member's own spend, and running requests are pending in both.
func TestMonthlySpendBoundariesAndBatch(t *testing.T) {
	stored, _ := openSpendLedger(t)
	for name, l := range map[string]*Ledger{"memory": New(), "sqlite": stored} {
		t.Run(name, func(t *testing.T) {
			start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			end := start.AddDate(0, 1, 0)
			east := time.FixedZone("east", 8*3600)
			for i, r := range []struct {
				at         time.Time
				user       string
				capability string
				dollars    int64
				currency   string
			}{
				{start.Add(-1), "bob", "tool:x", 1, "USD"}, {start.In(east), "bob", "tool:x", 2, "USD"},
				{end.Add(-1).In(east), "bob", "tool:x", 4, "usd"}, {end, "bob", "tool:x", 8, "USD"},
				{start, "bob", "tool:x", 16, "CNY"}, {start, "bob", ProbeCapability + "d", 32, "USD"},
				{start, "carol", "tool:x", 64, "USD"},
			} {
				micros := r.dollars * 1_000_000
				if err := l.Record(Row{Time: r.at, RequestID: fmt.Sprint(i), User: r.user, Capability: r.capability, Status: "ok", Microdollars: &micros, Currency: r.currency, PriceSource: "rate_card"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := l.BeginAttempt(t.Context(), AttemptIntent{RequestID: "running", UserID: "dan", Capability: "model:m", CreatedAt: start}); err != nil {
				t.Fatal(err)
			}
			months, err := l.SpendByUser(t.Context(), "", Period{start, end})
			if err != nil {
				t.Fatal(err)
			}
			all := map[string]CostSummary{}
			for user, month := range months[0] {
				all[user] = month.Summary()
			}
			if want := map[string]float64{"USD": 6, "CNY": 16}; !reflect.DeepEqual(all["bob"].Cost, want) || len(all) != 3 || all["dan"].PendingCostRows != 1 {
				t.Errorf("all members: %+v", all)
			}
			for _, user := range []string{"bob", "carol", "dan"} {
				one := mustMonthlySpend(t, l, user, "2026-12")
				if all[user].PendingCostRows != one.PendingCostRows || len(all[user].Cost) != len(one.Cost) || all[user].Cost["USD"] != one.Cost["USD"] {
					t.Errorf("%s: %+v in the batch, %+v alone", user, all[user], one)
				}
			}
			limit := int64(7_000_000)
			soft, err := l.CheckSoftBudget(t.Context(), SpendScope{Month: "2026-12", UserID: "bob"}, &limit)
			if err != nil || soft.SpentMicrodollars != 6_000_000 || soft.State != BudgetWarning80 || soft.PendingCostRows != 0 {
				t.Errorf("soft budget: %+v, %v", soft, err)
			}
			if _, err := l.MonthlySpend("bob", "2026-13"); err == nil {
				t.Error("an invalid month is accepted")
			}
		})
	}
}

// The sums in SQL agree with adding up complete events, saturate instead of
// overflowing, and refuse an amount that is not a number.
func TestSoftBudgetSumsInTheDatabase(t *testing.T) {
	l, st := openSpendLedger(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if err := st.WithTx(t.Context(), func(tx *sql.Tx) error { _, err := tx.Exec(query, args...); return err }); err != nil {
			t.Fatal(err)
		}
	}
	var rows []string
	var args []any
	n := 0
	for _, status := range []string{"ok", "error", "denied", "unknown", "pending"} {
		for _, source := range []string{"rate_card", "dims", "unknown"} {
			for _, currency := range []string{"USD", " usd", "CNY", ""} {
				for _, micros := range []any{nil, -5, 0, 7, int64(5<<32 + 9)} {
					for _, pending := range []int{0, 1} {
						n++
						rows = append(rows, `(?, ?, 'bob', ?, ?, ?, ?, ?, ?, ?, '2026-12-05T00:00:00.000000000Z')`)
						args = append(args, n, n, []string{"model:m", "model:m", ProbeCapability + "d"}[n%3], fmt.Sprint("d", n%2), status, micros, currency, source, pending)
					}
				}
			}
		}
	}
	exec(`INSERT INTO ledger_events (id, request_id, user_id, capability, deployment_id, status, microdollars, currency, price_source, cost_pending, created_at)
		VALUES `+strings.Join(rows, ","), args...)
	for _, scope := range []SpendScope{{Month: "2026-12"}, {Month: "2026-12", UserID: "bob"}, {Month: "2026-12", DeploymentID: "d1"}, {Month: "2026-12", UserID: "nobody"}} {
		want := MicrodollarSpend{Month: "2026-12", Currency: "USD"}
		events, err := l.QueryHistory(t.Context(), UsageFilter{UserID: scope.UserID, DeploymentID: scope.DeploymentID})
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			switch {
			case scope.UserID != "" && IsProbe(ev.Capability): // a cost of the organization
			case ev.Status == "pending" || ev.CostPending:
				want.PendingCostRows++
			case ev.Microdollars != nil && *ev.Microdollars >= 0 && ev.PriceSource != "unknown" && strings.EqualFold(strings.TrimSpace(ev.Currency), "USD"):
				want.SettledRows++
				want.SpentMicrodollars += *ev.Microdollars
			}
		}
		want.SpentIsLowerBound = want.PendingCostRows > 0
		if got, err := l.MonthlySpendMicrodollars(t.Context(), scope); err != nil || got != want {
			t.Errorf("%+v: %+v, want %+v (%v)", scope, got, want, err)
		}
	}
	exec(`UPDATE ledger_events SET microdollars = ? WHERE microdollars = 7`, int64(math.MaxInt64))
	if got, err := l.UserMonthlyMicrodollars(t.Context(), "bob", "2026-12"); err != nil || got.SpentMicrodollars != math.MaxInt64 {
		t.Errorf("past the largest amount: %+v, %v", got, err)
	}
	exec(`UPDATE ledger_events SET microdollars = 'damaged' WHERE id = '4'`)
	if got, err := l.UserMonthlyMicrodollars(t.Context(), "bob", "2026-12"); err == nil {
		t.Errorf("a damaged amount reads as %+v", got)
	}
}

func TestLastRequestsOfManyUsers(t *testing.T) {
	stored, st := openSpendLedger(t)
	at := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	record := func(l *Ledger, user, client, capability string, at time.Time) {
		t.Helper()
		if err := l.Record(Row{Time: at, RequestID: user + client, User: user, Client: client, Capability: capability, Status: "denied", Error: "quota exceeded"}); err != nil {
			t.Fatal(err)
		}
	}
	users := []string{"none"}
	for i := range 501 { // more than one statement holds
		users = append(users, fmt.Sprintf("u%d", i))
	}
	for name, l := range map[string]*Ledger{"memory": New(), "sqlite": stored} {
		for _, user := range []string{"u0", "u500"} {
			record(l, user, "old", "model:m", at.AddDate(-2, 0, 0))
			record(l, user, "new", "model:m", at)
			record(l, user, "test", ProbeCapability+"d", at.Add(time.Hour))
		}
		record(l, "u1", "test", ProbeCapability+"d", at)
		got, err := l.LastRequests(t.Context(), users)
		want := map[string]LastRequest{
			"u0":   {Time: at, Client: "new", RequestID: "u0new", Status: "denied", Error: "quota exceeded"},
			"u500": {Time: at, Client: "new", RequestID: "u500new", Status: "denied", Error: "quota exceeded"},
		}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	// Of two requests at one time the first in the order of the ledger counts.
	if err := st.WithTx(t.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO ledger_events (id, request_id, user_id, client, status, created_at) VALUES ('b', 'b', 'u2', 'second', 'ok', ?), ('a', 'a', 'u2', 'first', 'ok', ?)`,
			formatTimeRFC3339Nano(at), formatTimeRFC3339Nano(at))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := stored.LastRequests(t.Context(), []string{"u2"}); err != nil || got["u2"].Client != "first" {
		t.Errorf("two requests at one time: %+v, %v", got, err)
	}
}

func TestLastRequestDistinguishesUnreadableAttempts(t *testing.T) {
	l, st := openSpendLedger(t)
	for _, user := range []string{"bad", "called", "empty"} {
		if err := l.Record(Row{Time: time.Now().UTC(), User: user, RequestID: user, Capability: "model:m", Status: "error"}); err != nil {
			t.Fatal(err)
		}
	}
	for user, raw := range map[string]string{"bad": `[{"status":"error"},false]`, "called": `[{"status":"error"}]`, "empty": " [ ] "} {
		if _, err := st.DB().Exec("UPDATE ledger_events SET attempts_json=? WHERE user_id=?", raw, user); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.LastRequests(t.Context(), []string{"bad", "called", "empty"})
	if err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"bad", "called", "empty"} {
		last := got[user]
		if last.RequestID != user || last.AttemptsUnknown != (user == "bad") || last.Called != (user == "called") {
			t.Errorf("%s: %+v", user, last)
		}
	}
}

// TestLastRequestsInMemoryParity 验证内存账本与 SQLite 账本在空 users、子集过滤、非 UTC 时区归一与探针排除上完全一致，并验证内存模式同时间戳平局保持首条记录。
func TestLastRequestsInMemoryParity(t *testing.T) {
	stored, _ := openSpendLedger(t)
	east := time.FixedZone("east", 8*3600)
	west := time.FixedZone("west", -5*3600)
	baseUTC := time.Date(2026, 12, 5, 10, 30, 0, 0, time.UTC)

	for name, l := range map[string]*Ledger{"memory": New(), "sqlite": stored} {
		t.Run(name, func(t *testing.T) {
			records := []Row{
				{Time: baseUTC.Add(-time.Hour).In(east), RequestID: "r1", User: "u0", Client: "old", Capability: "model:m", Status: "ok"},
				{Time: baseUTC.In(east), RequestID: "r2", User: "u0", Client: "latest", Capability: "model:m", Status: "ok", Attempts: []Attempt{{Status: "ok"}}},
				{Time: baseUTC.Add(time.Hour).In(west), RequestID: "r3", User: "u0", Client: "probe", Capability: ProbeCapability + "east", Status: "ok"},
				{Time: baseUTC.Add(2 * time.Hour).In(west), RequestID: "r4", User: "other", Client: "excluded", Capability: "model:m", Status: "ok"},
			}
			for _, r := range records {
				if err := l.Record(r); err != nil {
					t.Fatalf("Record(%s): %v", r.RequestID, err)
				}
			}

			for _, emptyUsers := range [][]string{nil, {}} {
				got, err := l.LastRequests(t.Context(), emptyUsers)
				if err != nil || len(got) != 0 {
					t.Fatalf("empty users (%#v): got=%+v err=%v, want empty map", emptyUsers, got, err)
				}
			}

			got, err := l.LastRequests(t.Context(), []string{"u0", "missing"})
			if err != nil {
				t.Fatalf("LastRequests(subset): %v", err)
			}
			want := map[string]LastRequest{"u0": {Time: baseUTC, Client: "latest", RequestID: "r2", Status: "ok", Called: true}}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("subset got %+v (loc=%v), want %+v (loc=%v)", got, got["u0"].Time.Location(), want, time.UTC)
			}
			if got["u0"].Time.Location() != time.UTC {
				t.Fatalf("location = %v, want UTC", got["u0"].Time.Location())
			}
			if _, leaked := got["other"]; leaked {
				t.Fatalf("unexpected non-requested user in result: %+v", got)
			}
		})
	}

	// 内存模式平局语义：严格使用 r.Time.After，同一时刻（即使输入时区不同）保留先写入的记录并归一到 UTC。
	t.Run("memory tie breaking", func(t *testing.T) {
		mem := New()
		for _, r := range []Row{
			{Time: baseUTC.In(east), RequestID: "tie-1", User: "u0", Client: "first-tie", Capability: "model:m", Status: "ok"},
			{Time: baseUTC.In(west), RequestID: "tie-2", User: "u0", Client: "second-tie", Capability: "model:m", Status: "ok"},
		} {
			if err := mem.Record(r); err != nil {
				t.Fatalf("Record(%s): %v", r.RequestID, err)
			}
		}
		got, err := mem.LastRequests(t.Context(), []string{"u0"})
		want := map[string]LastRequest{"u0": {Time: baseUTC, Client: "first-tie", RequestID: "tie-1", Status: "ok"}}
		if err != nil || !reflect.DeepEqual(got, want) || got["u0"].Time.Location() != time.UTC {
			t.Fatalf("memory tie got %+v (err=%v), want %+v", got, err, want)
		}
	})
}

// A row keeps no second copy of itself.
func TestRecordStoresNoCopyOfTheRow(t *testing.T) {
	l, st := openSpendLedger(t)
	if err := l.Record(Row{RequestID: "r", User: "bob", Capability: "tool:x", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := st.DB().QueryRow(`SELECT raw_json FROM ledger_events WHERE request_id = 'r'`).Scan(&raw); err != nil || raw != "" {
		t.Errorf("raw_json = %q, %v", raw, err)
	}
}

// BenchmarkSpendRead compares the readers over 20,000 stored requests.
func BenchmarkSpendRead(b *testing.B) {
	l, st := openSpendLedger(b)
	if err := st.WithTx(b.Context(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`INSERT INTO ledger_events (id, request_id, user_id, capability, plugin, status, microdollars, currency, price_source, dims_json, attempts_json, raw_json, created_at)
			WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < 20000)
			SELECT n, n, 'u' || (n % 100), 'model:m', 'p', 'ok', 1000, 'USD', 'rate_card', '[{"dim":"input_tokens","quantity":1},{"dim":"output_tokens","quantity":1}]',
			'[{"attempt_id":"a","plugin":"p","warnings":["' || ? || '"]}]', ?, '2026-12-05T00:00:00.000000000Z' FROM seq`, strings.Repeat("w", 900), strings.Repeat("r", 2000))
		return err
	}); err != nil {
		b.Fatal(err)
	}
	from := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, bc := range []struct {
		name string
		read func(context.Context) error
	}{
		{"complete rows", func(ctx context.Context) error { return l.EachSince(ctx, from, func(Row) {}) }},
		{"cost only", func(ctx context.Context) error { return l.EachCost(ctx, UsageFilter{From: from}, false, func(Row) {}) }},
		{"cost and quantities", func(ctx context.Context) error { return l.EachCost(ctx, UsageFilter{From: from}, true, func(Row) {}) }},
		{"sum in SQL", func(ctx context.Context) error { _, err := l.GlobalMonthlyMicrodollars(ctx, "2026-12"); return err }},
		{"one member, sum in SQL", func(ctx context.Context) error {
			_, err := l.UserMonthlyMicrodollars(ctx, "u7", "2026-12")
			return err
		}},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if err := bc.read(b.Context()); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// 0.1 and 0.2 are 0.3, and what no ledger can hold stays the largest amount.
func TestAmountsAddWholeMillionths(t *testing.T) {
	a := Amounts{}
	for _, cost := range []float64{0.1, 0.2} {
		a.AddCost(map[string]float64{"USD": cost})
	}
	for range 2 {
		a.AddCost(map[string]float64{"CNY": float64(math.MaxInt64) / 1e6})
	}
	if a["USD"] != 300_000 || a.Cost()["USD"] != 0.3 || a["CNY"] != math.MaxInt64 {
		t.Fatalf("%v, %v", a, a.Cost())
	}
}
