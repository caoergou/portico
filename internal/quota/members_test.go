package quota

import (
	"database/sql"
	"fmt"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
)

func pick[T any](r *rand.Rand, from ...T) T { return from[r.IntN(len(from))] }

// Reading all members together answers what reading each alone does, which has the
// totals of a reservation.
func TestMembersSpendMatchesEachMember(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) {
		st, _ := boundStore(t)
		compareMembersSpend(t, st)
	})
	t.Run("postgres", func(t *testing.T) {
		st, err := access.OpenPostgresStore(t.Context(), postgresQuotaTestDSN(t), db.PGPoolConfig{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		compareMembersSpend(t, st)
	})
}

func compareMembersSpend(t *testing.T, st *access.SQLiteStore) {
	r := rand.New(rand.NewPCG(681, 1))
	shanghai, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	kolkata, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	calendars := []Calendar{{Location: time.UTC}, {Location: shanghai}, {Location: kolkata, Previous: shanghai, ChangedAt: now.Add(-time.Hour),
		CarryStarts: map[Period]time.Time{Daily: now.Add(-20 * time.Hour), Monthly: now.AddDate(0, -1, 0)}}}
	periods, currencies := []Period{Daily, Weekly, Monthly}, []string{"USD", "CNY", "EUR", "JPY"}
	// Half of the times are at the edge of a period.
	moment := func() time.Time {
		if r.IntN(2) == 0 {
			return now.Add(-time.Duration(r.IntN(40*24*60)) * time.Minute)
		}
		start, end := pick(r, calendars...).Window(now, pick(r, periods...))
		return pick(r, start, end).Add(time.Duration(r.IntN(3)-1) * time.Nanosecond)
	}
	// The amounts of the last three are too large or below zero, in one currency.
	users := []string{"ann", "bob", "cid", "dee", "eve", "no-requests", "no-limits", "stranger", "too-large", "too-much-held", "negative"}
	var holds, events []any
	for i := range 3000 {
		user, id := pick(r, users...), fmt.Sprintf("r%04d", i)
		at, amount, currency := moment(), int64(r.IntN(4)*r.IntN(5000)), pick(r, currencies...)
		native, nativeAmount := pick(r, append(currencies, "")...), int64(r.IntN(3)*r.IntN(5000))
		switch user {
		case "no-requests":
			continue
		case "too-large", "too-much-held":
			amount, currency, native = math.MaxInt64/3, "CNY", ""
		case "negative":
			amount, currency, native = -1, "CNY", ""
		}
		if user == "too-much-held" || r.IntN(8) == 0 {
			if user != "too-large" && user != "negative" {
				holds = append(holds, id, user, currency, amount, timestamp(at), timestamp(now.Add(time.Duration(r.IntN(5)-1)*time.Hour)))
			}
			continue
		}
		var cost any = amount
		if r.IntN(15) == 0 {
			cost = nil
		}
		events = append(events, id, id, user,
			pick(r, "model:a", "model:a", "model:a", "tool:b", "channel:probe/x"), pick(r, "ok", "ok", "ok", "ok", "succeeded", "error", "denied", "unknown", "pending"), cost, currency, native, nativeAmount,
			pick(r, "rate_card", "rate_card", "rate_card", "catalog", "unknown"), pick(r, 0, 0, 0, 0, 0, 1), pick(r, 0, 0, 0, 0, 0, 1), timestamp(at))
	}

	// Keep the seeded draws in their original order and write both tables
	// in one transaction. Bound each statement by rows so it fits either store.
	if err := st.WithTx(t.Context(), func(tx *sql.Tx) error {
		insert := func(query, row string, args []any) error {
			width := strings.Count(row, "?")
			for batch := range slices.Chunk(args, 256*width) {
				stmt := query + row + strings.Repeat(","+row, len(batch)/width-1)
				if _, err := tx.ExecContext(t.Context(), db.Rebind(st.Dialect(), stmt), batch...); err != nil {
					return err
				}
			}
			return nil
		}
		if err := insert(`INSERT INTO quota_reservations (request_id, user_id, currency, amount, created_at, expires_at) VALUES `,
			`(?, ?, ?, ?, ?, ?)`, holds); err != nil {
			return err
		}
		return insert(`INSERT INTO ledger_events (id, request_id, user_id, capability, status, microdollars, currency, native_currency, native_cost_micros, price_source, cost_pending, quota_exempt, created_at) VALUES `,
			`(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, events)
	}); err != nil {
		t.Fatal(err)
	}

	known, missing, refused, holding := 0, 0, 0, 0
	for round := range 60 {
		limits := map[string][]Limit{"no-limits": nil}
		for _, user := range users {
			for range r.IntN(4) {
				if user != "no-limits" && user != "stranger" {
					limits[user] = append(limits[user], Limit{Currency: pick(r, currencies...), Period: pick(r, periods...), Amount: int64(r.IntN(3) * r.IntN(3_000_000))})
				}
			}
		}
		calendar := pick(r, calendars...)
		rates := pick(r, map[string]float64{"CNY": 0.13895, "EUR": 1.1, "JPY": 0.0067}, map[string]float64{"CNY": 0.14, "EUR": 1.1}, nil)
		got := ReadMembersSpend(t.Context(), st, now, calendar, limits, rates)
		if len(got) != len(limits) {
			t.Fatalf("round %d: %d members, want %d", round, len(got), len(limits))
		}
		for user, own := range limits {
			want, err := ReadSpend(t.Context(), st, user, now, calendar, own, rates)
			if (got[user].Err != nil) != (err != nil) {
				t.Fatalf("round %d, %s: error %v, alone %v", round, user, got[user].Err, err)
			}
			if err != nil {
				refused++
				continue
			}
			if !reflect.DeepEqual(got[user].Spend, want) {
				t.Fatalf("round %d, %s with %+v:\n%s\nalone\n%s", round, user, own, spendText(got[user].Spend), spendText(want))
			}
			for _, s := range want {
				switch {
				case s.Spent == nil:
					missing++
				case *s.Held > 0:
					holding++
					fallthrough
				case *s.Spent > 0:
					known++
				}
			}
		}
	}
	if known < 100 || missing < 50 || refused < 20 || holding < 50 {
		t.Fatalf("too little compared: %d known, %d without a rate, %d refused, %d with holds", known, missing, refused, holding)
	}
}

func spendText(spend []Spend) string {
	out := ""
	for _, s := range spend {
		if s.Spent == nil {
			out += " unknown"
		} else {
			out += fmt.Sprintf(" %d+%d left %d", *s.Spent, *s.Held, *s.Remaining)
		}
	}
	return out
}

// SQLite stores a text in a column of numbers and adds it up as 0.
func TestDamagedAmountConcernsOneMember(t *testing.T) {
	at := time.Now()
	limits := map[string][]Limit{"alice": {{Currency: "USD", Period: Monthly, Amount: 1000}}, "bob": {{Currency: "USD", Period: Monthly, Amount: 1000}}}
	for _, damage := range []string{`microdollars='abc'`, `microdollars=50.5`, `microdollars=-1`, `native_currency='USD', native_cost_micros='abc'`, `currency='CNY', native_currency='CNY', microdollars='abc'`} {
		st, _ := boundStore(t)
		insertSpend(t, st, at, 2, "USD", 100)
		insertSpend(t, st, at, 2, "USD", 100)
		if _, err := st.DB().Exec(`UPDATE ledger_events SET user_id='bob' WHERE rowid>2;
			UPDATE ledger_events SET ` + damage + ` WHERE rowid=4`); err != nil {
			t.Fatal(err)
		}
		got := ReadMembersSpend(t.Context(), st, at, Calendar{Location: time.UTC}, limits, map[string]float64{"CNY": 1})
		if got["bob"].Err == nil {
			t.Errorf("%s counted as %s", damage, spendText(got["bob"].Spend))
		}
		if got["alice"].Err != nil || *got["alice"].Spend[0].Spent != 200 {
			t.Errorf("%s changed the other member: %+v", damage, got["alice"])
		}
	}
}

// A query takes a limited number of values.
func TestMembersSpendOfVeryManyMembers(t *testing.T) {
	st, _ := boundStore(t)
	at := time.Now()
	insertSpend(t, st, at, 1, "CNY", 100) // of one member, and it needs the second query
	var user string
	if err := st.DB().QueryRow(`SELECT user_id FROM ledger_events`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	own := []Limit{{Layer: LayerPerson, Currency: "USD", Period: Monthly, Amount: 1000}}
	limits := map[string][]Limit{user: own}
	for i := range 25_000 {
		limits[fmt.Sprint("member-", i)] = own
	}
	got := ReadMembersSpend(t.Context(), st, at, Calendar{Location: time.UTC}, limits, map[string]float64{"CNY": 0.5})
	for member, read := range got {
		want := int64(0)
		if member == user {
			want = 50
		}
		if read.Err != nil || read.Spend[0].Spent == nil || *read.Spend[0].Spent != want {
			t.Fatalf("%s: %+v, want %d", member, read, want)
		}
	}
}
