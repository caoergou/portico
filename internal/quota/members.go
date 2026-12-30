package quota

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"time"
)

// MemberSpend is what ReadSpend answers for one member.
type MemberSpend struct {
	Spend []Spend
	Err   error
}

// ReadMembersSpend is ReadSpend for the limits of many members, in one snapshot
// and with two queries for each currency, period and ten thousand members. A
// damaged amount is the Err of its member alone, and a failed query that of
// everyone with a limit.
func ReadMembersSpend(ctx context.Context, store Store, at time.Time, calendar Calendar, limits map[string][]Limit, rates map[string]float64) map[string]MemberSpend {
	type sum struct {
		currency string
		period   Period
	}
	members := map[sum][]string{}
	out := make(map[string]MemberSpend, len(limits))
	for user, own := range limits {
		out[user] = MemberSpend{Spend: make([]Spend, len(own))}
		seen := map[sum]bool{}
		for _, limit := range own {
			if of := (sum{limit.Currency, limit.Period}); !seen[of] {
				seen[of] = true
				members[of] = append(members[of], user)
			}
		}
	}
	if store == nil || len(members) == 0 {
		return out
	}
	run := store.WithTx
	if rs, ok := store.(readStore); ok {
		run = rs.WithReadTx
	}
	err := run(ctx, func(tx *sql.Tx) error {
		for of, users := range members {
			start, end := calendar.Window(at, of.period)
			totals := make(map[string]memberTotal, len(users))
			// SQLite takes 32,766 values in one query, and each member can be two.
			for batch := range slices.Chunk(users, 10_000) {
				if err := memberTotals(ctx, tx, totals, batch, of.currency, start, end, at, rates); err != nil {
					return err
				}
			}
			for _, user := range users {
				total, mine := totals[user], out[user]
				switch {
				case errors.Is(total.err, ErrMissingExchangeRate):
					continue
				case total.err != nil:
					mine.Err = total.err
				}
				for i, limit := range limits[user] {
					if limit.Currency == of.currency && limit.Period == of.period {
						remaining := headroom(limit.Amount, total.spent, total.held)
						mine.Spend[i] = Spend{Spent: &total.spent, Held: &total.held, Remaining: &remaining}
					}
				}
				out[user] = mine
			}
		}
		return nil
	})
	if err != nil {
		for _, users := range members {
			for _, user := range users {
				out[user] = MemberSpend{Err: err}
			}
		}
	}
	return out
}

type memberTotal struct {
	spent, held int64
	err         error
}

// memberTotals puts the totals of each of the members into out.
func memberTotals(ctx context.Context, tx *sql.Tx, out map[string]memberTotal, members []string, currency string, start, end, at time.Time, rates map[string]float64) error {
	ledgerWhere, holdWhere, users := membersSQL(members, start, end)
	ledgerArgs := append([]any{currency, currency}, users...)
	// The sum is in two halves, because one that is too large for a member would
	// fail the query for all.
	const half = 1 << 32
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`SELECT user_id, CAST(COALESCE(SUM(amt/%[1]d),0) AS BIGINT), CAST(COALESCE(SUM(amt%%%[1]d),0) AS BIGINT), `, half)+
		othersAndDamaged+` FROM (SELECT user_id, `+sameCurrencyRows+ledgerWhere+`) counted GROUP BY user_id`, ledgerArgs...)
	if err != nil {
		return err
	}
	defer rows.Close()
	anyOther := false
	for rows.Next() {
		var user string
		var high, low, others int64
		var damaged sql.NullString
		if err := rows.Scan(&user, &high, &low, &others, &damaged); err != nil {
			return err
		}
		high += low / half
		total := memberTotal{spent: high*half + low%half}
		if damaged.Valid {
			slog.Error("the amount of a request cannot be counted", "request_id", damaged.String)
		}
		if damaged.Valid || high > math.MaxInt64/half {
			total.err = errInvalidTotals
		}
		anyOther = anyOther || others != 0
		out[user] = total
	}
	if err := rows.Err(); err != nil {
		return err
	}

	query, args := `SELECT user_id, 1, currency, amount, usd_rate`+holdSource+`WHERE `+holdWhere, append(users, "", timestamp(at))
	if anyOther {
		query, args = `SELECT user_id, 0, currency, microdollars, NULL`+otherCurrencyRows+ledgerWhere+` UNION ALL `+query, append(ledgerArgs, args...)
	}
	rows, err = tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var user, from string
		var isHold bool
		var amount int64
		var rate sql.NullFloat64
		err := rows.Scan(&user, &isHold, &from, &amount, &rate)
		total := out[user]
		if total.err != nil {
			continue
		}
		var converted int64
		if err == nil {
			converted, err = convertSpend(amount, from, currency, isHold, rate, rates)
		}
		into := &total.spent
		if isHold {
			into = &total.held
		}
		if err == nil && (converted < 0 || converted > math.MaxInt64-*into) {
			err = errInvalidTotals
		}
		*into += converted
		total.err = err
		out[user] = total
	}
	return rows.Err()
}
