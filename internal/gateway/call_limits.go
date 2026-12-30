package gateway

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

// spendAmounts are the amounts that bind p beside the limits of a member: the
// amount of the key and the shared amounts of the groups.
type spendAmounts struct {
	key         bool
	keyCurrency string
	keyAmount   int64
	pools       []access.GroupSharedPool
}

func readSpendAmountsTx(ctx context.Context, tx access.QuotaTx, p *access.Principal) (spendAmounts, error) {
	if p == nil {
		return spendAmounts{}, nil
	}
	a := spendAmounts{key: p.KeyID != "" && p.KeySubBudgetMicros != nil, keyCurrency: keyAmountCurrency(p.KeySubBudgetCurrency)}
	if a.key {
		a.keyAmount = *p.KeySubBudgetMicros
	}
	if tx != nil && len(p.Groups) > 0 {
		var err error
		if a.pools, err = tx.ReadEnabledGroupSharedPools(ctx, p.Groups); err != nil {
			return spendAmounts{}, errLedgerUnavailable
		}
	}
	return a, nil
}

func (a spendAmounts) any() bool { return a.key || len(a.pools) > 0 }

func keyAmountCurrency(stored string) string {
	return cmp.Or(strings.ToUpper(strings.TrimSpace(stored)), "USD")
}

// callLimits are all the limits that one call must pass: those of the member,
// the amount of the key and the shared amounts of the groups.
type callLimits struct {
	quotaPolicy
	spendAmounts
}

// withCallLimits reads every limit of p in one read-only snapshot transaction.
func (g *Gateway) withCallLimits(ctx context.Context, p *access.Principal, use func(access.QuotaTx, callLimits) error) error {
	return g.withQuotaPolicyRead(ctx, p, func(tx access.QuotaTx, policy quotaPolicy) error {
		amounts, err := readSpendAmountsTx(ctx, tx, p)
		if err != nil {
			return err
		}
		return use(tx, callLimits{policy, amounts})
	})
}

func (l callLimits) any() bool { return len(l.limits) > 0 || l.spendAmounts.any() }

// currencies leaves out the amounts of zero: they refuse every call, whatever
// its price.
func (l callLimits) currencies() []string {
	var out []string
	for _, limit := range l.limits {
		if limit.Amount != 0 {
			out = append(out, limit.Currency)
		}
	}
	if l.key {
		out = append(out, l.keyCurrency)
	}
	for _, pool := range l.pools {
		out = append(out, pool.Currency())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// paused reports that spending is paused, until somebody resumes it.
func (l callLimits) paused() bool { return quota.CheckPaused(l.limits) != nil }

// refusesAll reports that no call passes, whatever it costs: spending is paused,
// or the key has an amount of zero, which nobody can resume.
func (l callLimits) refusesAll() bool { return l.paused() || l.key && l.keyAmount <= 0 }

// whole returns every limit with the layer and the period that name it in an error.
// Organization limits come before the limit of a key, so a refusal never tells a
// member to switch keys when a personal, group or shared limit is also too small.
func (l callLimits) whole() []quota.Limit {
	out := slices.Clone(l.limits)
	for _, pool := range l.pools {
		for _, limit := range []quota.Limit{{Period: quota.Daily, Amount: pool.SharedPoolDailyMicros}, {Period: quota.Weekly, Amount: pool.SharedPoolWeeklyMicros}, {Period: quota.Monthly, Amount: pool.SharedPoolMonthlyMicros}} {
			if limit.Amount > 0 { // zero is not set
				limit.Layer, limit.Source, limit.Currency = "group_pool", pool.GroupID, pool.Currency()
				out = append(out, limit)
			}
		}
	}
	if l.key {
		out = append(out, quota.Limit{Layer: "key", Period: "total", Currency: l.keyCurrency, Amount: l.keyAmount})
	}
	return out
}

// clipOverLimit refuses a clip that can cost more than a whole limit. Its text is
// that of refusal, which the records and the pages look for.
type clipOverLimit struct {
	refusal       error
	selected      quota.Limit
	needed, limit int64
	currency      string // of both amounts
	key           bool   // the limit is the amount of the key
	source        string // which limit it is, see quota.LimitSource
	output        bool   // with a shorter answer it fits
}

func (e *clipOverLimit) Error() string { return e.refusal.Error() }
func (e *clipOverLimit) Unwrap() error { return e.refusal }

// need and whole write the amounts with as many decimals as the limit has, at
// least two. need is rounded up, so it is never the same as whole.
func (e *clipOverLimit) need() string {
	_, unit := e.decimals()
	return e.format((e.needed + unit - 1) / unit * unit)
}
func (e *clipOverLimit) whole() string { return e.format(e.limit) }

func (e *clipOverLimit) format(micros int64) string {
	digits, _ := e.decimals()
	return strconv.FormatFloat(float64(micros)/1e6, 'f', digits, 64) + " " + e.currency
}

func (e *clipOverLimit) decimals() (digits int, unit int64) {
	for digits, unit = 2, 10_000; e.limit%unit != 0; digits, unit = digits+1, unit/10 {
	}
	return digits, unit
}

// smallerThan returns the first limit that is smaller as a whole than amount, so
// that no reset makes room for it. When every call is refused, no amount is small
// enough.
func (l callLimits) smallerThan(amount int64, currency string) (*clipOverLimit, error) {
	if l.refusesAll() {
		return nil, nil
	}
	for _, limit := range l.whole() {
		needed, err := quota.Convert(amount, currency, limit.Currency, l.rates)
		if err != nil {
			return nil, err
		}
		if needed > limit.Amount {
			detail := limit.Refusal("", nil, nil, new(needed), time.Time{})
			return &clipOverLimit{refusal: limitRefusal(limit, detail), selected: limit, needed: needed, limit: limit.Amount, currency: limit.Currency,
				key: limit.Layer == "key", source: detail.Source()}, nil
		}
	}
	return nil, nil
}

// clipRefusal explains why the reservation refused the clip in q for c, when
// waiting does not help.
func (g *Gateway) clipRefusal(ctx context.Context, tx access.QuotaTx, q *modelRequest, c candidate, call *Call, policy quotaPolicy, amount int64, currency string, refusal error) error {
	if !errors.Is(refusal, access.ErrBudget) || !model.HasClip(q.body) {
		return refusal
	}
	p := call.Principal
	amounts, err := readSpendAmountsTx(ctx, tx, p)
	if err != nil {
		return refusal
	}
	limits := callLimits{policy, amounts}
	over, err := limits.smallerThan(amount, currency)
	if err != nil || over == nil {
		return refusal
	}
	// The whole limit named to the caller may differ from the first one
	// checked. Only use the measured spend and holds for that exact limit.
	if chosen, ok := errors.AsType[*BudgetDetail](over); ok {
		r := chosen.Refusal
		switch r.Layer {
		case quota.LayerPerson:
			r.OwnerID, r.OwnerName = p.User, p.Name
		case "key":
			r.OwnerID, r.OwnerName = p.KeyID, p.KeyName
		case "group_pool":
			for _, pool := range amounts.pools {
				if pool.GroupID == r.OwnerID {
					r.OwnerName = pool.Name
					break
				}
			}
		}
		if actual, ok := errors.AsType[*BudgetDetail](refusal); ok && actual.Refusal != nil &&
			actual.Source() == over.source && actual.Currency == r.Currency && actual.Refusal.OwnerID == r.OwnerID {
			over.refusal = refusal
		} else if r.Layer != "key" {
			// Only the selected cap may be shown. Fetch its totals here,
			// while the reservation still holds the same policy snapshot.
			start, end := policy.calendar.Window(call.Started, over.selected.Period)
			r.ResetsAt = end
			now := g.router().nowTime()
			var spent, held int64
			if r.Layer == "group_pool" {
				var members []string
				if err = checkSharedAccounts(ctx, tx, amounts.pools, policy.calendar, call.Started, now); err == nil {
					members, err = tx.ResolveGroupMemberIDs(ctx, r.OwnerID, p.User)
				}
				if err == nil {
					spent, held, err = sumMembersWindowSpendAndHolds(ctx, tx, members, call.RequestID, start, end, now, r.Currency, policy.rates)
				}
			} else {
				spent, held, err = quota.RefusedTotalsInTx(ctx, tx, p.User, r.Currency, call.RequestID, start, end, now, policy.rates)
			}
			if err == nil {
				r.SpentMicros, r.HeldMicros = &spent, &held
			}
		}
	}
	if least, currency, err := g.clipHold(c); err == nil {
		still, err := limits.smallerThan(least, currency)
		over.output = err == nil && still == nil
	}
	return over
}

// clearerRefusal picks what to tell a member when no route took a clip: which
// limit is paused or used up, then the smallest amount that would be enough, then
// the last other reason.
func clearerRefusal(before, now error) error {
	var a, b *clipOverLimit
	wasOver, isOver := errors.As(before, &a), errors.As(now, &b)
	switch {
	case errors.Is(before, access.ErrBudget) && !wasOver:
		return before
	case wasOver && isOver && (a.currency != b.currency || a.needed <= b.needed), wasOver && !errors.Is(now, access.ErrBudget):
		return before
	}
	return now
}

// accept reports whether the reservation can hold an amount at these prices:
// they are complete, and every limit can count their currency.
func (l callLimits) accept(r pricing.ResolvedRates) bool {
	return l.priceBlock(r) == ""
}

func (l callLimits) priceBlock(r pricing.ResolvedRates) string {
	if _, err := quota.ManagedAmount(r, 0, 0, 1); err != nil {
		return "price"
	}
	for _, currency := range l.currencies() {
		if quota.RateMissing(r, currency, l.rates) {
			return "exchange_rate"
		}
	}
	return ""
}

func (l callLimits) staticPriceBlock(prices map[string]float64, currency string) string {
	if _, err := quota.StaticAmount(prices, 0, 0, 1); err != nil {
		return "config_price"
	}
	for _, limit := range l.currencies() {
		if quota.StaticRateMissing(prices, currency, limit, l.rates) {
			return "exchange_rate"
		}
	}
	return ""
}

// limitCurrencies returns the currency of every limit that applies to somebody.
func (g *Gateway) limitCurrencies(ctx context.Context) ([]string, error) {
	var callers []*access.Principal
	for _, person := range g.Access.People() {
		if person.Disabled == nil {
			if person.GroupsUnknown {
				return nil, errors.New("the groups of a member cannot be read")
			}
			callers = append(callers, &access.Principal{User: person.User, Groups: person.Groups})
		}
	}
	accounts, err := g.Access.ServiceAccounts(ctx)
	if err != nil && !errors.Is(err, access.ErrNoStore) {
		return nil, err
	}
	for _, account := range accounts {
		if !account.Disabled {
			callers = append(callers, &access.Principal{User: account.ID, Groups: account.Groups, Kind: access.PrincipalKindService})
		}
	}
	out, err := g.Access.KeyAmountCurrencies(ctx, g.router().nowTime())
	if err != nil {
		return nil, err
	}
	for _, p := range callers {
		// One short transaction for each keeps running requests from waiting.
		if err := g.withCallLimits(ctx, p, func(_ access.QuotaTx, limits callLimits) error {
			out = append(out, limits.currencies()...)
			return nil
		}); err != nil {
			return nil, err
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
