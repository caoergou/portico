package gateway

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// What an administrator can select requests by: is the cost known, and if not,
// why. A request has exactly one of the verdicts without costUnknown, which
// stands for all of unknownCosts.
const (
	costKnown     = "known"
	costEstimated = "estimated"
	costNotBilled = chargeNotBilled
	costUnknown   = "unknown"
	costUnpriced  = chargeUnpriced // the model or tool has no price
	costNoUsage   = "no_usage"     // answered, but the provider did not say what was used
	costEnded     = "ended"        // broke off before the usage was known
	costRunning   = "running"

	// costUncounted stands for the unknown costs that are missing beside a
	// spending limit (see missingFromLimits). No request has it as its verdict.
	costUncounted = "uncounted"
)

var unknownCosts = []string{chargeSearchFee, costUnpriced, costNoUsage, costEnded, costRunning}

// costVerdict refines memberCharge for the administrator: it says why a cost is
// pending. The word for the cost itself is that of memberCharge on every page.
func costVerdict(row meter.Row) string {
	switch memberCharge(row) {
	case "":
		if row.CostEstimated {
			return costEstimated
		}
		return costKnown
	case chargeNotBilled:
		return costNotBilled
	case chargeSearchFee:
		return chargeSearchFee
	case chargeUnpriced:
		return costUnpriced
	}
	switch {
	case row.Status == "pending":
		return costRunning
	case eventStatus(row.Status) == "ok" && !slices.ContainsFunc(row.Attempts, func(a meter.Attempt) bool { return a.Status == "unknown" }):
		return costNoUsage
	}
	return costEnded
}

func isCostUnknown(verdict string) bool { return slices.Contains(unknownCosts, verdict) }

// missingFromLimits reports a finished request that a member's limit would count
// if its cost were known, from the verdict of costVerdict. A running one is not
// missing, because the limit counts the amount held for it. The limits of a
// member leave out exempt requests and tests in any case.
func missingFromLimits(row meter.Row, verdict string) bool {
	return isCostUnknown(verdict) && verdict != costRunning && !row.QuotaExempt && !meter.IsProbe(row.Capability)
}

// missingCosts counts the requests that are missingFromLimits, by period of a
// limit and by user. It keeps none of them, because their number has no bound.
type missingCosts struct {
	held   map[string]bool // see heldRequests
	counts map[limitPeriod]map[string]missingCount
}

// limitPeriod is in UTC, so that equal periods compare as equal. The limit of a
// key covers the whole life of the key, and both ends are zero.
type limitPeriod struct{ from, to time.Time }

// missingCount has the requests beside a limit, and those of them that hold no
// money any more, which its amounts lack.
type missingCount struct{ requests, uncovered int }

func periodOf(l *portalSpendLimit) limitPeriod {
	return limitPeriod{l.StartsAt.UTC(), l.ResetsAt.UTC()}
}

func newMissingCosts(held map[string]bool, limits ...*portalSpendLimit) missingCosts {
	m := missingCosts{held: held, counts: map[limitPeriod]map[string]missingCount{}}
	for _, l := range limits {
		if period := periodOf(l); m.counts[period] == nil {
			m.counts[period] = map[string]missingCount{}
		}
	}
	return m
}

func (m missingCosts) add(r meter.Row, verdict string) {
	if !missingFromLimits(r, verdict) {
		return
	}
	for period, users := range m.counts {
		if r.Time.Before(period.from) || !period.to.IsZero() && !r.Time.Before(period.to) {
			continue
		}
		n := users[r.User]
		n.requests++
		if !m.held[r.RequestID] {
			n.uncovered++
		}
		users[r.User] = n
	}
}

// set writes the number beside each limit: the requests of its members in its period.
func (m missingCosts) set(limits ...*portalSpendLimit) {
	for _, l := range limits {
		l.Unpriced, l.LowerBound = 0, false
		users := m.counts[periodOf(l)]
		for _, user := range l.members {
			l.Unpriced += users[user].requests
			l.LowerBound = l.LowerBound || users[user].uncovered > 0
		}
	}
}

// countMissingCosts sets the number beside each limit, with one read for all of
// them. Without a store no limit has an amount, and none has a number.
func (g *Gateway) countMissingCosts(ctx context.Context, limits ...*portalSpendLimit) error {
	var of meter.UsageFilter
	for _, l := range limits {
		of.UserIDs = append(of.UserIDs, l.members...)
		if of.From.IsZero() || l.StartsAt.Before(of.From) {
			of.From = l.StartsAt
		}
		if l.ResetsAt.After(of.To) {
			of.To = l.ResetsAt
		}
	}
	return g.countMissingCostsOf(ctx, of, limits...)
}

// countMissingCostsOf is countMissingCosts for the requests that SQL narrows
// down with of. Call it outside a transaction.
func (g *Gateway) countMissingCostsOf(ctx context.Context, of meter.UsageFilter, limits ...*portalSpendLimit) error {
	slices.Sort(of.UserIDs)
	of.UserIDs = slices.Compact(of.UserIDs)
	if len(of.UserIDs) == 0 || !g.Ledger.HasStore() { // a filter without users selects everyone
		return nil
	}
	held, err := g.heldRequests(ctx)
	if err != nil {
		return errLedgerUnavailable
	}
	of.Personal, of.CostPending, of.Evidence = true, true, true
	missing := newMissingCosts(held, limits...)
	if err := g.Ledger.EachOutline(ctx, of, func(_ meter.RowRef, r meter.Row) { missing.add(r, costVerdict(r)) }); err != nil {
		return errLedgerUnavailable
	}
	missing.set(limits...)
	return nil
}

// requestCost is what a request adds to a total of the overview, of Members and
// of the usage API. Its count of unknown costs has the verdict of the list that
// it opens. The ledger marks more rows as pending: also those of requests that
// cannot have been charged. Task sessions add up exact amounts and take only the
// verdict from memberCharge. The figures of provider accounts and the request
// flow count calls, not requests, on their own.
func requestCost(row meter.Row) meter.CostSummary {
	cost := row.CostSummary()
	cost.PendingCostRows = 0
	if isCostUnknown(costVerdict(row)) {
		cost.PendingCostRows = 1
	}
	return cost
}

// costReason is one reason why costs are unknown, with the requests it concerns.
type costReason struct {
	Reason   string `json:"reason"`
	Requests int    `json:"requests"`
	// Held counts the requests that still hold money against a limit. It is
	// absent when the holds could not be read.
	Held  *int        `json:"held,omitempty"`
	Items []costGroup `json:"items"` // most requests first
}

type costGroup struct {
	// The same text can identify a model and a tool. Keep the exact capability
	// in Model for tools and resolve their display names only after grouping.
	Type     string `json:"type"`
	ToolName string `json:"tool_name,omitempty"`
	Model    string `json:"model"`
	Account  string `json:"account,omitempty"` // name of the provider account of the last attempt
	// CanSetPrice reports that the model exists here, so that its price can be set.
	CanSetPrice bool `json:"can_set_price,omitempty"`
	Requests    int  `json:"requests"`
}

// costReasons collects the reasons over the requests of a selection.
type costReasons map[string]map[costGroup][]string // request IDs

// add takes a request with an unknown cost.
func (c costReasons) add(verdict, requestType string, r meter.Row, accountNames map[string]string) {
	group := costGroup{Type: requestType, Model: r.Capability}
	if requestType == "model" {
		group.Model = auditModel(r)
		if verdict == costUnpriced {
			group.Model = servedModel(r)
		}
	}
	if n := len(r.Attempts); n > 0 && verdict != costUnpriced {
		group.Account = attemptAccountName(r.Attempts[n-1], accountNames)
	}
	if c[verdict] == nil {
		c[verdict] = map[costGroup][]string{}
	}
	c[verdict][group] = append(c[verdict][group], r.RequestID)
}

// servedModel is the model that answered, which has the price. A fixed model
// name that was asked for has none.
func servedModel(r meter.Row) string {
	return cmp.Or(recordedModel(r.Capability), auditModel(r))
}

func (g *Gateway) listCostReasons(ctx context.Context, found costReasons) []costReason {
	out := []costReason{}
	if len(found) == 0 {
		return out
	}
	models := map[string]bool{}
	for _, c := range g.listConnections() {
		for _, d := range c.Deployments {
			if d.archivedAt == nil {
				models[d.PublicModel] = true
			}
		}
	}
	held, heldErr := g.heldRequests(ctx)
	for _, verdict := range unknownCosts {
		groups := found[verdict]
		if len(groups) == 0 {
			continue
		}
		reason, holds := costReason{Reason: verdict}, 0
		for group, ids := range groups {
			group.Requests = len(ids)
			group.ToolName = g.auditToolName(group.Type, group.Model)
			group.CanSetPrice = group.Type == "model" && verdict == costUnpriced && models[group.Model]
			reason.Requests += len(ids)
			reason.Items = append(reason.Items, group)
			for _, id := range ids {
				if held[id] {
					holds++
				}
			}
		}
		if heldErr == nil {
			reason.Held = &holds
		}
		slices.SortFunc(reason.Items, func(a, b costGroup) int {
			return cmp.Or(b.Requests-a.Requests, strings.Compare(a.Model, b.Model), strings.Compare(a.Type, b.Type), strings.Compare(a.Account, b.Account))
		})
		out = append(out, reason)
	}
	return out
}

// heldRequests are the requests that hold money against a limit now.
func (g *Gateway) heldRequests(ctx context.Context) (map[string]bool, error) {
	store := g.quotaRepo()
	if store == nil {
		return nil, nil
	}
	var held map[string]bool
	err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) (err error) {
		held, err = quota.HeldRequestsInTx(ctx, tx, g.router().nowTime())
		return err
	})
	return held, err
}
