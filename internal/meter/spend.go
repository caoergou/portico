package meter

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/quota/cost"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

// Spent has one meaning on every page: what a person's requests are known to have
// cost, without the tests of an administrator. Row.CostSummary decides it for one
// request, and SpendByUser adds it up.
//
// Not all of it counts toward a limit. A request for an exempt model does not, and
// of a request that ended without its whole cost only a part is known, while the
// limit counts the money held for it. NotCounted has these amounts.

// Amounts are exact, in millionths of each currency. A currency with zero had
// free requests; one that is missing had none.
type Amounts map[string]int64

func (a Amounts) add(currency string, micros int64) {
	a[currency] = saturatingAddInt64(a[currency], micros)
}

// roundedCostMicros rounds once after adding the nonnegative prices. Test
// the rounded value before conversion: float64(math.MaxInt64) is already 2^63.
func roundedCostMicros(amount float64) int64 {
	micros := math.Round(amount * 1e6)
	if micros >= math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(micros)
}

// AddCost adds the cost of one request. What is too large for the ledger counts
// as its largest amount.
func (a Amounts) AddCost(cost map[string]float64) {
	for currency, amount := range cost {
		if amount >= 0 && amount <= math.MaxFloat64 {
			a.add(currency, roundedCostMicros(amount))
		}
	}
}

// Cost has the amounts in whole units, as the pages take them. It is never nil.
func (a Amounts) Cost() map[string]float64 {
	out := make(map[string]float64, len(a))
	for currency, micros := range a {
		out[currency] = float64(micros) / 1e6
	}
	return out
}

// Period includes From and excludes To.
type Period struct{ From, To time.Time }

// Spend is what one person spent in a period.
type Spend struct {
	Spent Amounts
	// NotCounted is the part of Spent that counts toward no limit.
	NotCounted Amounts
	// Tests is what their provider tests cost, beside Spent.
	Tests Amounts
	// Pending counts the requests without a settled cost, tests left out.
	Pending   int
	Estimated int
	// Calls counts all requests, tests left out.
	Calls int
}

func newSpend() Spend { return Spend{Spent: Amounts{}, NotCounted: Amounts{}, Tests: Amounts{}} }

// merge adds other, which has its own maps.
func (s *Spend) merge(other Spend) {
	for _, pair := range [][2]Amounts{{s.Spent, other.Spent}, {s.NotCounted, other.NotCounted}, {s.Tests, other.Tests}} {
		for currency, micros := range pair[1] {
			pair[0].add(currency, micros)
		}
	}
	s.Pending += other.Pending
	s.Estimated += other.Estimated
	s.Calls += other.Calls
}

// add takes one request.
func (s *Spend) add(r Row) {
	test := IsProbe(r.Capability)
	if !test {
		s.Calls++
	}
	if (r.CostPending || r.Status == "pending" || r.HasUnpricedSearch()) && !test {
		s.Pending++
	}
	into := s.Spent
	if test {
		into = s.Tests
	}
	// As in hold.CountedSQL.
	counted := !r.CostPending && r.Status != "denied" && r.Status != "unknown" && !r.QuotaExempt &&
		// Only a row in memory lacks the amount that the store works out.
		(r.Microdollars == nil || r.PriceSource != "unknown")
	summary := r.CostSummary()
	if !test {
		s.Estimated += summary.EstimatedRequests
	}
	for currency, cost := range summary.Cost {
		micros := roundedCostMicros(cost)
		into.add(currency, micros)
		if !test && !counted {
			s.NotCounted.add(currency, micros)
		}
	}
}

// spendSQL adds up one period in the database, so that no page holds the
// requests in memory. The largest numbers find a damaged row: SQLite sorts text
// after every number, and the scan refuses it.
//
// The second part has the requests without a whole cost of which a part may be
// known. That part stands only in the list of quantities.
const spendSQL = `SELECT %[1]d, user_id, currency, MAX(microdollars), MAX(latency_ms),
	%[6]s, %[7]s, %[8]s,
	SUM(CASE WHEN %[9]s AND NOT %[4]s THEN 1 ELSE 0 END), SUM(CASE WHEN %[4]s THEN 0 ELSE 1 END),
	SUM(CASE WHEN %[10]s AND NOT %[4]s THEN 1 ELSE 0 END), 0, ''
	FROM ledger_events WHERE created_at>=? AND created_at<?%[5]s GROUP BY user_id, currency
	UNION ALL SELECT %[1]d, user_id, '', NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, 0, 0, 0, CASE WHEN %[4]s THEN 1 ELSE 0 END, dims_json
	FROM ledger_events WHERE created_at>=? AND created_at<?%[5]s AND NOT (%[2]s) AND status<>'pending' AND dims_json LIKE '%%"cost":%%'`

// sumSQL adds up the amounts of the rows that match, in two halves as in
// addMicrodollarSpend. It is NULL without such a row.
func sumSQL(where string) string {
	return fmt.Sprintf(`CAST(SUM(CASE WHEN %[1]s THEN microdollars / %[2]d END) AS BIGINT), CAST(SUM(CASE WHEN %[1]s THEN microdollars %% %[2]d END) AS BIGINT)`, where, int64(halfSum))
}

const testSQL = `(capability LIKE '` + ProbeCapability + `%')`

// SpendByUser adds up what each person spent in each period, with one read for
// all periods. An empty user selects everyone; a person without requests in a
// period has no entry there.
func (l *Ledger) SpendByUser(ctx context.Context, user string, periods ...Period) ([]map[string]Spend, error) {
	out := make([]map[string]Spend, len(periods))
	for i := range out {
		out[i] = map[string]Spend{}
	}
	if len(periods) == 0 {
		return out, nil
	}
	st := l.attachedStore()
	if st == nil {
		l.spendInMemory(user, periods, out)
		return out, nil
	}
	const known = hold.KnownSQL
	only := ""
	if user != "" {
		only = " AND user_id=?"
	}
	var queries []string
	var args []any
	for i, p := range periods {
		queries = append(queries, fmt.Sprintf(spendSQL, i, known, hold.CountedSQL, testSQL, only,
			sumSQL(known+" AND NOT "+testSQL), sumSQL(known+" AND NOT "+testSQL+" AND NOT ("+hold.CountedSQL+")"), sumSQL(known+" AND "+testSQL), unsettledCostSQL, estimatedCostSQL))
		for range 2 {
			args = append(args, formatTimeRFC3339Nano(p.From), formatTimeRFC3339Nano(p.To))
			if user != "" {
				args = append(args, user)
			}
		}
	}
	err := readStore(ctx, st, db.Rebind(storeDialect(st), strings.Join(queries, " UNION ALL ")), args, func(rows *sql.Rows) error {
		for rows.Next() {
			var period, pending, calls, estimated, test int
			var id, currency, dims string
			var largest, slowest sql.NullInt64
			var spent, notCounted, tests [2]sql.NullInt64
			if err := rows.Scan(&period, &id, &currency, &largest, &slowest,
				&spent[0], &spent[1], &notCounted[0], &notCounted[1], &tests[0], &tests[1], &pending, &calls, &estimated, &test, &dims); err != nil {
				return err
			}
			total, ok := out[period][id]
			if !ok {
				total = newSpend()
			}
			if dims != "" {
				part := Row{CostPending: true, Status: "unknown"}
				if test != 0 {
					part.Capability = ProbeCapability
				}
				_ = json.Unmarshal([]byte(dims), &part.Dims) // a damaged list is empty, as in eventToRow
				total.add(part)
				// The first part has counted this request.
				total.Pending -= 1 - test
				total.Calls -= 1 - test
				out[period][id] = total
				continue
			}
			currency = cost.SettlementCurrency(currency)
			for _, sum := range []struct {
				of     Amounts
				halves [2]sql.NullInt64
			}{{total.Spent, spent}, {total.NotCounted, notCounted}, {total.Tests, tests}} {
				if high, low := sum.halves[0], sum.halves[1]; high.Valid {
					sum.of.add(currency, joinHalves(high.Int64, low.Int64))
				}
			}
			total.Pending += pending
			total.Estimated += estimated
			total.Calls += calls
			out[period][id] = total
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// spendInMemory answers without a store. The totals by UTC month include the
// rows that memory no longer holds; another period has only the rows it holds.
func (l *Ledger) spendInMemory(user string, periods []Period, out []map[string]Spend) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	for i, p := range periods {
		into := func(id string, add func(*Spend)) {
			if user != "" && id != user {
				return
			}
			total, ok := out[i][id]
			if !ok {
				total = newSpend()
			}
			add(&total)
			out[i][id] = total
		}
		from := p.From.UTC()
		if from.Equal(time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, time.UTC)) && p.To.Equal(from.AddDate(0, 1, 0)) {
			for key, spent := range l.spend {
				if id, ok := strings.CutPrefix(key, from.Format("2006-01")+"|"); ok {
					into(id, func(s *Spend) { s.merge(spent) })
				}
			}
		} else {
			for _, r := range l.rows {
				if !r.Time.Before(p.From) && r.Time.Before(p.To) {
					into(r.User, func(s *Spend) { s.add(r) })
				}
			}
		}
		for _, ev := range l.memEvents {
			if ev.Status == "pending" && !IsProbe(ev.Capability) && !ev.CreatedAt.Before(p.From) && ev.CreatedAt.Before(p.To) {
				into(ev.UserID, func(s *Spend) { s.Pending++ })
			}
		}
	}
}

// MonthlySpend is what one person spent in a UTC month.
func (l *Ledger) MonthlySpend(user, month string) (CostSummary, error) {
	from, to, _, err := monthRangeUTC(month)
	if err != nil {
		return CostSummary{}, err
	}
	months, err := l.SpendByUser(context.Background(), user, Period{from, to})
	if err != nil {
		return CostSummary{Cost: map[string]float64{}}, err
	}
	return months[0][user].Summary(), nil
}

// Summary is what was spent, without the amounts beside it.
func (s Spend) Summary() CostSummary {
	return CostSummary{Cost: s.Spent.Cost(), PendingCostRows: s.Pending, EstimatedRequests: s.Estimated}
}

// Counted is the part of what was spent that counts toward limits, without the
// currencies in which it is zero.
func (s Spend) Counted() map[string]float64 {
	out := Amounts{}
	for currency, micros := range s.Spent {
		if counted := micros - s.NotCounted[currency]; counted > 0 {
			out[currency] = counted
		}
	}
	return out.Cost()
}
