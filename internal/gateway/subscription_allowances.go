package gateway

import (
	"context"
	"crypto/sha256"
	"maps"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/subscription"
)

// An operator may attach a report to any compatible connection for reference.
// Only the same opaque allowance in the approved agreement and the report
// permits pooling balances, counting consumers or linking historical usage.
type allowanceMember struct {
	Required                                                                 []string
	Simultaneous                                                             bool
	Connection, Account, Project, Subscription, Model, Upstream, Entitlement string
	Enabled                                                                  bool
}
type allowanceAvailability struct {
	Model     string                  `json:"model"`
	Total     int                     `json:"total"`
	Enabled   int                     `json:"enabled"`
	Available *int                    `json:"available"`
	Limit     subscription.Constraint `json:"limit"`
}

func (g *Gateway) allowanceMembers(ctx context.Context, views []reportView, accounts poolAccounts) map[string][]allowanceMember {
	requested := map[string]bool{}
	for _, v := range views {
		if v.claim != "" {
			requested[v.claim] = true
		}
	}
	out := map[string][]allowanceMember{}
	if len(requested) == 0 {
		return out
	}
	stops, _, err := g.readSubscriptionStops(ctx)
	if err != nil {
		return out
	}
	// Use the same persisted snapshot as the report links. A replica's
	// routing cache can lag a concurrent addition or credential update.
	for _, record := range accounts {
		c := persistedConnection(*record, laterValues{})
		if !c.onSubscription() || c.archivedAt != nil {
			continue
		}
		consent, err := access.ReadSubscriptionConsent(ctx, g.configRepo(), c.ID, c.subscriptionPlan())
		a := consent.Attribution
		if err != nil || !consent.Active() || a == nil || a.Account == "" || a.Project == "" ||
			g.agreementProblem(c.ID, consent, "") != "" {
			continue
		}
		agreement, problem := g.agreement(agreementScope(c.ID, consent), consent.Plan)
		if problem != "" || agreement.Reference() != consent.AgreementRef || !agreement.Matches(a) {
			continue
		}
		subjects := agreement.AllowanceSubjects()
		for _, d := range c.Deployments {
			channel, err := c.channel(d)
			if err != nil || d.archivedAt != nil || d.PublicModel == "" {
				continue
			}
			enabled := d.Enabled && !stops.blocked(d.PublicModel, c.ID, consent) && g.approvedRoute(consent, channel, d.PublicModel)
			for _, ref := range a.Allowances {
				if !requested[ref] {
					continue
				}
				out[ref] = append(out[ref], allowanceMember{
					Connection: c.ID, Account: a.Account, Project: a.Project, Subscription: a.Subscription,
					Model: d.PublicModel, Upstream: d.UpstreamModel, Entitlement: subjects[ref], Enabled: enabled,
					Required: a.Allowances, Simultaneous: agreement.Instance.LimitPolicy == "simultaneous",
				})
			}
		}
	}
	return out
}

// An agreement may tie several independently observed resources together.
// Without the operator's explicit evidence, don't infer whether they stack,
// substitute for one another or must all be usable at once.
func (m allowanceMember) constraint(row *reportView, heads map[string]*reportView) subscription.Constraint {
	result := row.Usage.ForConsumer(m.Upstream, "", m.Account, m.Project)
	if len(m.Required) <= 1 {
		return result
	}
	if !m.Simultaneous {
		return subscription.Constraint{Unknown: true}
	}
	unknown := result.Unknown
	blockers := 0
	if result.Blocked {
		blockers++
	}
	for _, ref := range m.Required {
		if ref == row.Reference {
			continue
		}
		other := heads[ref]
		if other == nil {
			unknown = true
			continue
		}
		if other.Usage.Excludes(m.Upstream, "") {
			continue
		}
		c := other.Usage.ForConsumer(m.Upstream, "", m.Account, m.Project)
		unknown = unknown || c.Unknown
		if !c.Blocked {
			continue
		}
		blockers++
		if !result.Blocked || result.Recheck != nil && (c.Recheck == nil || c.Recheck.After(*result.Recheck)) {
			result = c
			result.Source = other.Source
		}
	}
	if unknown || blockers > 1 || result.Source != "" {
		result.Covering = nil
	}
	if unknown {
		result.Recheck = nil
		result.Unknown = true
	}
	return result
}

func modelAvailability(row *reportView, members []allowanceMember, heads map[string]*reportView) {
	// Two protocols or keys for the same account and project count once.
	byModel := map[string][]allowanceMember{}
	plans := map[string]bool{}
	for _, m := range members {
		if row.Usage.Excludes(m.Upstream, "") {
			continue
		}
		byModel[m.Model] = append(byModel[m.Model], m)
		plans[m.Subscription] = true
	}
	row.Subscriptions = slices.Sorted(maps.Keys(plans))
	for _, id := range slices.Sorted(maps.Keys(byModel)) {
		type account struct{ account, project string }
		all, enabled, ready := map[account]bool{}, map[account]bool{}, map[account]bool{}
		summary := allowanceAvailability{Model: id}
		unknown := map[account]bool{}
		for _, m := range byModel[id] {
			key := account{m.Account, m.Project}
			all[key] = true
			if !m.Enabled {
				continue
			}
			enabled[key] = true
			limit := m.constraint(row, heads)
			if limit.Unknown && !limit.Blocked {
				if !ready[key] {
					unknown[key] = true
				}
			}
			if !limit.Unknown && !limit.Blocked {
				ready[key] = true
				delete(unknown, key)
			}
			if summary.Limit.Primary == "" || summary.Limit.Blocked && (!limit.Blocked || limit.Recheck != nil && (summary.Limit.Recheck == nil || limit.Recheck.Before(*summary.Limit.Recheck))) {
				summary.Limit = limit
			}
		}
		summary.Total, summary.Enabled = len(all), len(enabled)
		if len(unknown) == 0 && row.Usage.Origin != "local_estimate" {
			summary.Available = new(len(ready))
		}
		row.Models = append(row.Models, summary)
	}
}

// Combine simultaneous reads before exposing any one of them. Readers stay
// independently controllable even when they report the very same allowance.
func (g *Gateway) combineAllowances(ctx context.Context, views []reportView, members map[string][]allowanceMember) {
	groups := map[string][]*reportView{}
	for i := range views {
		row := &views[i]
		if row.claim == "" || len(row.AccountIDs) == 0 || row.Usage.Origin == "local_estimate" || row.Usage.State != "ok" && !row.withdrawn && row.Usage.State != "conflict" {
			continue
		}
		if row.subject != "" && slices.ContainsFunc(members[row.claim], func(m allowanceMember) bool {
			return row.subject != m.Account && row.subject != m.Project
		}) || !slices.ContainsFunc(members[row.claim], func(m allowanceMember) bool {
			return row.entitlement != "" && row.entitlement == m.Entitlement && slices.Contains(row.AccountIDs, m.Connection)
		}) {
			row.Usage = subscription.Snapshot{State: "unverified"}
			continue
		}
		groups[row.claim] = append(groups[row.claim], row)
	}
	heads := map[string]*reportView{}
	for ref, group := range groups {
		head := group[0]
		for _, v := range group[1:] {
			if v.observed.After(head.observed) || v.observed.Equal(head.observed) && head.Usage.State != "ok" {
				head = v
			}
		}
		key := allowanceKey(ref)
		accepted := head.Usage.State == "ok" || head.withdrawn && (head.Usage.State == "unavailable" || head.Usage.State == "stale")
		for _, v := range group {
			if !v.observed.Equal(head.observed) {
				continue
			}
			ok, prior, err := access.AcceptSeriesObservation(ctx, g.configRepo(), key, v.observed, v.receipt)
			if err != nil || !ok {
				accepted = false
			}
			if v == head && (prior == "" || prior != head.previous) {
				// The preceding reading on this reader is not the preceding
				// verified receipt, or a replica disputed it in the meantime.
				for i := range head.Usage.Windows {
					head.Usage.Windows[i].Rate = nil
					head.Usage.Windows[i].Exhaustion = nil
				}
				limit := head.Usage.Constraint("", "")
				if limit.Primary != "" {
					head.Usage.Limit = &limit
				}
			}
		}
		for _, v := range group {
			if !accepted {
				v.Usage = subscription.Snapshot{State: "conflict"}
				continue
			}
			if v != head && v.Usage.State == "ok" {
				v.SharedWith = head.Source
				v.Usage = subscription.Snapshot{State: "shared", Observed: v.Usage.Observed, Origin: v.Usage.Origin}
			}
		}
		if accepted && head.Usage.State == "ok" {
			head.Reference = ref
			heads[ref] = head
		}
	}
	g.publishAllowances(ctx, groups, heads, members)
}
func allowanceKey(ref string) [32]byte { return sha256.Sum256([]byte("allowance:" + ref)) }

func (g *Gateway) publishAllowances(ctx context.Context, groups map[string][]*reportView, heads map[string]*reportView, members map[string][]allowanceMember) {
	checks := make([]access.Observation, 0, len(heads))
	for ref, head := range heads {
		checks = append(checks, access.Observation{Key: allowanceKey(ref), At: head.observed, Digest: head.receipt})
	}
	current, err := access.CurrentObservations(ctx, g.configRepo(), checks)
	for ref := range heads {
		if err == nil && current[allowanceKey(ref)] {
			continue
		}
		for _, row := range groups[ref] {
			row.Reference, row.SharedWith = "", ""
			row.Usage = subscription.Snapshot{State: "conflict"}
		}
		delete(heads, ref)
	}
	// Resolve every resource before counting distinct consumers. Disconnecting
	// a duplicate reader must not shrink the denominator.
	for ref, head := range heads {
		modelAvailability(head, members[ref], heads)
	}
}
