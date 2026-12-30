package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

// What one level says about one period.
const (
	levelNone      = "none"      // it says nothing, so the next level decides
	levelSet       = "set"       // it sets an amount
	levelUnlimited = "unlimited" // an administrator chose no limit for this person
	levelPaused    = "paused"    // an amount of zero refuses every request
	levelUnknown   = "unknown"   // it could not be read, or was not kept by an older version
)

type policyAmount struct {
	Currency string `json:"currency"`
	Amount   int64  `json:"amount"`
	// The group that sets the amount, on the group level only.
	Group     string `json:"group,omitempty"`
	GroupName string `json:"group_name,omitempty"`
}

type policyLevel struct {
	Status string         `json:"status"`
	Limits []policyAmount `json:"limits"`
}

type policyPeriod struct {
	Period   quota.Period `json:"period"`
	Personal policyLevel  `json:"personal"`
	Group    policyLevel  `json:"group"`
	Everyone policyLevel  `json:"everyone"`
	// Source is the level that applies: person, group, everyone, none or unknown.
	Source   string           `json:"source"`
	InEffect []memberLimitRow `json:"in_effect"`
	// NotCompared reports that several groups limit the period in currencies that
	// need a missing exchange rate, so the highest amount of each currency applies.
	NotCompared bool `json:"not_compared,omitempty"`
}

// memberPolicy explains one member's limits. While spending is paused, Limits
// and Periods are the ones that apply after it resumes.
type memberPolicy struct {
	User          string           `json:"user"`
	Revision      int64            `json:"revision"` // of the personal limits
	Timezone      string           `json:"timezone"`
	Paused        bool             `json:"paused"`
	Limits        []quota.Limit    `json:"limits"` // personal; null when an old pause did not keep them
	Groups        []namedID        `json:"groups"`
	GroupsUnknown bool             `json:"groups_unknown"`
	Periods       []policyPeriod   `json:"periods"`
	Shared        []memberLimitRow `json:"shared"` // null when they could not be read
	State         string           `json:"state"`  // the limit_state of the member list
	// NextRequestRefused is null when it cannot be told.
	NextRequestRefused *bool    `json:"next_request_refused"`
	MissingRates       []string `json:"missing_exchange_rates"`
}

// handleMemberPolicy says which limits apply to one member and why. With a
// limits parameter it answers for these personal limits without saving them.
func (g *Gateway) handleMemberPolicy(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var proposed []quota.Limit
	if r.URL.Query().Has("limits") {
		var in []limitInput
		err := json.Unmarshal([]byte(r.URL.Query().Get("limits")), &in)
		if err == nil && in != nil {
			proposed, err = parseQuotaLimits(in)
		}
		if err != nil || in == nil {
			writeErr(w, errBadRequest)
			return
		}
	}
	policy, err := g.memberPolicy(r.Context(), r.PathValue("target"), proposed)
	if err != nil {
		writeQuotaErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, policy)
}

// policyFacts are the stored settings behind one member's policy, from one transaction.
type policyFacts struct {
	person   access.Person
	doc      limitsDoc
	revision int64
	settings storedQuotaSettings
	layers   quotaLayers
}

// readPolicyFacts reads the saved personal limits, or takes the proposed ones when they are not nil.
func (g *Gateway) readPolicyFacts(ctx context.Context, user string, proposed []quota.Limit) (policyFacts, error) {
	var out policyFacts
	store := g.quotaRepo()
	if store == nil || !g.Ledger.HasStore() {
		return out, errLedgerUnavailable
	}
	people := g.Access.People()
	i := slices.IndexFunc(people, func(p access.Person) bool { return p.User == user })
	err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		err := quotaTargetExists(ctx, tx, quotaMember, user)
		if err != nil {
			return err
		}
		if i < 0 {
			return errLedgerUnavailable // the member exists, so the list is incomplete
		}
		out.person = people[i]
		if out.settings, _, err = g.readQuotaSettings(ctx, tx); err != nil {
			return err
		}
		if out.doc, out.revision, err = g.readLimitsDoc(ctx, tx, quotaMember, user); err != nil {
			return err
		}
		if proposed != nil {
			if out.doc, err = out.doc.save(quotaMember, proposed, out.settings.ExchangeRates); err != nil {
				return err
			}
		}
		out.layers, err = g.readQuotaLayers(ctx, tx, &access.Principal{User: user, Groups: out.person.Groups})
		out.layers.person = out.doc.limits
		return err
	})
	return out, err
}

func (g *Gateway) memberPolicy(ctx context.Context, user string, proposed []quota.Limit) (memberPolicy, error) {
	facts, err := g.readPolicyFacts(ctx, user, proposed)
	if err != nil {
		return memberPolicy{}, err
	}
	calendar, err := facts.settings.calendar()
	if err != nil {
		return memberPolicy{}, err
	}
	now, rates := g.router().nowTime(), facts.settings.ExchangeRates
	own, err := g.readPolicySpend(ctx, user, quotaPolicy{limits: facts.layers.effective(), calendar: calendar, rates: rates}, now)
	if err != nil {
		return memberPolicy{}, err
	}
	out := memberPolicy{User: user, Revision: facts.revision, Timezone: facts.settings.Timezone,
		Paused: facts.doc.paused, Limits: facts.doc.limits, GroupsUnknown: facts.person.GroupsUnknown,
		Groups: []namedID{}, MissingRates: []string{}}
	var pools []portalSpendLimit
	sharedKnown := !out.GroupsUnknown
	for _, group := range facts.person.Groups {
		out.Groups = append(out.Groups, namedID{group, g.groupDisplayName(ctx, group)})
		rows, err := g.readPortalSharedPoolLimits(ctx, &access.Principal{Groups: []string{group}}, now)
		if err != nil {
			slog.Error("could not read a shared group limit", "error", err)
			sharedKnown = false
		}
		pools = append(pools, rows...)
	}
	counted := limitRows(own)
	for i := range pools {
		counted = append(counted, &pools[i])
	}
	if err := g.countMissingCosts(ctx, counted...); err != nil {
		return memberPolicy{}, err
	}
	if _, err := g.addNotCounted(ctx, user, g.spendMonthAt(ctx, now), counted...); err != nil {
		return memberPolicy{}, errLedgerUnavailable
	}
	shared := make([]memberLimitRow, len(pools))
	for i, pool := range pools {
		shared[i] = judgeLimit(pool)
	}
	if sharedKnown {
		out.Shared = shared
	}
	out.explain(facts.layers, own)
	out.decide(own, shared, facts.layers.person, rates)
	return out, nil
}

// explain lists what each level says and which one applies, as quota.Effective decides it.
func (p *memberPolicy) explain(layers quotaLayers, own []meSpendLimit) {
	names := map[string]string{}
	for _, group := range p.Groups {
		names[group.ID] = group.Name
	}
	level := func(period quota.Period, unknown bool, limits []quota.Limit) policyLevel {
		out := policyLevel{Status: levelNone, Limits: []policyAmount{}}
		if unknown {
			out.Status = levelUnknown
			return out
		}
		for _, l := range limits {
			if l.Period != period {
				continue
			}
			if l.Amount == 0 {
				out.Status = levelPaused // in one currency is enough to refuse
			} else if out.Status == levelNone {
				out.Status = levelSet
			}
			amount := policyAmount{Currency: l.Currency, Amount: l.Amount}
			if l.Layer == quota.LayerGroup {
				amount.Group, amount.GroupName = l.Source, names[l.Source]
			}
			out.Limits = append(out.Limits, amount)
		}
		return out
	}
	personal, group := quota.Effective(nil, nil, layers.person), quota.Effective(layers.settings.ExchangeRates, layers.groups, nil)
	everyone := quota.Effective(nil, nil, nil, layers.everyone...)
	for _, period := range []quota.Period{quota.Monthly, quota.Weekly, quota.Daily} {
		row := policyPeriod{Period: period, Source: levelNone, InEffect: []memberLimitRow{},
			Personal: level(period, p.Limits == nil, personal),
			Group:    level(period, p.GroupsUnknown, group),
			Everyone: level(period, false, everyone)}
		if slices.ContainsFunc(layers.person, func(l quota.Limit) bool { return l.Period == period && l.Unlimited }) {
			row.Personal.Status, row.Source = levelUnlimited, quota.LayerPerson
		}
		if row.Personal.Status == levelUnknown || row.Personal.Status == levelNone && p.GroupsUnknown {
			row.Source = levelUnknown // the level that decides could not be read
			p.Periods = append(p.Periods, row)
			continue
		}
		for _, l := range own {
			if l.Period != period {
				continue
			}
			row.Source = l.Layer
			row.InEffect = append(row.InEffect, judgeLimit(l.portalSpendLimit))
		}
		if row.Source == quota.LayerGroup {
			_, compared := quota.WidestGroup(slices.DeleteFunc(slices.Clone(layers.groups), func(l quota.Limit) bool { return l.Period != period }), layers.settings.ExchangeRates)
			row.NotCompared = !compared
		}
		p.Periods = append(p.Periods, row)
	}
}

// decide gives the member's state and says whether the next request is refused.
// shared holds the shared limits that could be read, even if others could not.
func (p *memberPolicy) decide(own []meSpendLimit, shared []memberLimitRow, personal []quota.Limit, rates map[string]float64) {
	if p.Paused {
		own = append(slices.Clone(own), meSpendLimit{portalSpendLimit: portalSpendLimit{Layer: quota.LayerPerson, Period: quota.Monthly}}) // the zero amount that enforcement reads
	}
	var pools []portalSpendLimit
	for _, l := range shared {
		pools = append(pools, l.portalSpendLimit)
	}
	p.State = judgeMember(own, pools, !p.GroupsUnknown, p.Shared != nil, stateWithoutLimit(personal)).state

	refused, unsure := p.State == limitPaused || p.State == limitReached, p.State == limitUnknown
	judged := slices.Clone(shared)
	for _, period := range p.Periods {
		judged = append(judged, period.InEffect...)
	}
	for _, l := range judged {
		unsure = unsure || l.State == limitUnknown
		if _, err := quota.Convert(1, "USD", l.Currency, rates); errors.Is(err, quota.ErrMissingExchangeRate) {
			unsure = true
			if !slices.Contains(p.MissingRates, l.Currency) {
				p.MissingRates = append(p.MissingRates, l.Currency)
			}
		}
	}
	if refused || !unsure {
		p.NextRequestRefused = &refused
	}
}
