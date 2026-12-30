package gateway

import (
	"cmp"
	"context"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

// sharedLimitCaller is the part of one person or service account in a shared limit.
type sharedLimitCaller struct {
	User     string `json:"user"`
	Spent    *int64 `json:"spent"` // absent when an exchange rate is missing
	Held     *int64 `json:"held"`
	Unpriced int    `json:"unpriced_requests"`
}

// used puts an amount that is not known first: it can be the highest.
func (c sharedLimitCaller) used() int64 {
	if c.Spent == nil || c.Held == nil {
		return math.MaxInt64
	}
	return *c.Spent + *c.Held
}

// sharedLimitUse is one amount of a shared limit with everybody who used some of it.
type sharedLimitUse struct {
	memberLimitRow
	Callers []sharedLimitCaller `json:"callers"` // the highest amount first
}

// readSharedLimitUse reads the total and the parts in one transaction and by one
// rule, so the parts add up to the total that refuses requests.
func (g *Gateway) readSharedLimitUse(ctx context.Context, group string, now time.Time) ([]sharedLimitUse, error) {
	st := g.quotaRepo()
	if st == nil || g.Ledger == nil || !g.Ledger.HasStore() {
		return nil, errLedgerUnavailable
	}
	var totals []portalSpendLimit
	parts := map[quota.Period][]portalSpendLimit{}
	err := st.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		settings, _, err := g.readQuotaSettings(ctx, tx)
		if err != nil {
			return err
		}
		cal, err := settings.calendar()
		if err != nil {
			return err
		}
		pools, err := tx.ReadEnabledGroupSharedPools(ctx, []string{group})
		if err != nil || len(pools) == 0 {
			return err
		}
		if err := checkSharedAccounts(ctx, tx, pools, cal, now, now); err != nil {
			return err
		}
		members, err := tx.ResolveGroupMemberIDs(ctx, group, "")
		if err != nil {
			return err
		}
		if totals, err = sharedLimitRows(ctx, tx, pools[0], members, cal, now, settings.ExchangeRates); err != nil {
			return err
		}
		from, to := now, now
		for _, total := range totals {
			if total.StartsAt.Before(from) {
				from = total.StartsAt
			}
			if total.ResetsAt.After(to) {
				to = total.ResetsAt
			}
		}
		spenders, err := quota.SpendersInTx(ctx, tx, members, from, to, now)
		if err != nil {
			return err
		}
		for _, member := range members {
			rows := slices.Clone(totals)
			if spenders[member] {
				if rows, err = sharedLimitRows(ctx, tx, pools[0], []string{member}, cal, now, settings.ExchangeRates); err != nil {
					return err
				}
			}
			for _, row := range rows {
				if !spenders[member] {
					row.members, row.Spent, row.Held = []string{member}, new(int64), new(int64)
				}
				parts[row.Period] = append(parts[row.Period], row)
			}
		}
		return nil
	})
	if err != nil {
		return nil, errLedgerUnavailable
	}
	var counted []*portalSpendLimit
	for i := range totals {
		counted = append(counted, &totals[i])
		for j := range parts[totals[i].Period] {
			counted = append(counted, &parts[totals[i].Period][j])
		}
	}
	if err := g.countMissingCosts(ctx, counted...); err != nil {
		return nil, err
	}
	out := make([]sharedLimitUse, len(totals))
	for i, total := range totals {
		out[i] = sharedLimitUse{memberLimitRow: judgeLimit(total), Callers: []sharedLimitCaller{}}
		for _, part := range parts[total.Period] {
			c := sharedLimitCaller{part.members[0], part.Spent, part.Held, part.Unpriced}
			if c.used() > 0 || c.Unpriced > 0 {
				out[i].Callers = append(out[i].Callers, c)
			}
		}
		slices.SortStableFunc(out[i].Callers, func(a, b sharedLimitCaller) int {
			return cmp.Compare(b.used(), a.used())
		})
	}
	return out, nil
}

// handleSharedLimitUse says who used up the shared limit of a group.
func (g *Gateway) handleSharedLimitUse(w http.ResponseWriter, r *http.Request) {
	group := strings.TrimSpace(r.PathValue("group"))
	if _, err := g.Access.GetGroupSharedPool(r.Context(), group); errors.Is(err, access.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]string{"type": "not_found", "message": "No shared budget pool is configured for this group."},
		})
		return
	}
	limits, err := g.readSharedLimitUse(r.Context(), group, g.router().nowTime())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"limits": nonNil(limits)})
}
