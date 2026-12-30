package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

// limitEffect says whom a change of the limits per member would reach. Members
// whose groups could not be read are counted apart and never guessed.
type limitEffect struct {
	Affected     int              `json:"affected"`
	Refused      int              `json:"refused"`       // a changed limit is already reached
	NewlyRefused int              `json:"newly_refused"` // of these, the ones whose requests no limit refuses now
	Unlimited    int              `json:"unlimited"`     // left without any limit
	Unknown      int              `json:"unknown"`
	Members      []affectedMember `json:"members"` // refused ones first
}

type everyoneEffect struct {
	limitEffect
	WithoutLimit int `json:"without_limit"` // before the change
	// ServiceAccounts lists the active ones no limit applies to.
	ServiceAccounts []namedID `json:"service_accounts_without_limit"`
}

type namedID struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type affectedMember struct {
	User    string `json:"user"`
	Name    string `json:"name"`
	Refused bool   `json:"refused"`
	// The use of the changed limit that is closest to its amount, when one applies.
	Period   quota.Period `json:"period,omitempty"`
	Currency string       `json:"currency,omitempty"`
	Used     *int64       `json:"used,omitempty"`
}

const maxAffectedMembers = 20

// handleEveryonePreview evaluates a proposed default without saving it.
// Without a limits parameter it reports the current state.
func (g *Gateway) handleEveryonePreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	proposed := r.URL.Query().Has("limits")
	next, err := previewLimits(r)
	if proposed && err != nil {
		writeErr(w, err)
		return
	}
	effect, err := g.everyoneEffect(r.Context(), next, proposed)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, effect)
}

// previewLimits reads the proposed limits per member. None of them can be unlimited.
func previewLimits(r *http.Request) ([]quota.Limit, error) {
	var in []limitInput
	if json.Unmarshal([]byte(r.URL.Query().Get("limits")), &in) != nil || in == nil {
		return nil, errBadRequest
	}
	next, err := parseQuotaLimits(in)
	if err != nil || slices.ContainsFunc(next, func(l quota.Limit) bool { return l.Unlimited }) {
		return nil, errBadRequest
	}
	return next, nil
}

// handleGroupPreview evaluates proposed limits for each member of a group without saving them.
func (g *Gateway) handleGroupPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	next, err := previewLimits(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	effect, err := g.groupEffect(r.Context(), r.PathValue("target"), next)
	if err != nil {
		writeQuotaErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, effect)
}

func (g *Gateway) groupEffect(ctx context.Context, group string, next []quota.Limit) (limitEffect, error) {
	out := limitEffect{Members: []affectedMember{}}
	store := g.quotaRepo()
	if store == nil || !g.Ledger.HasStore() {
		return out, errLedgerUnavailable
	}
	if err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		if err := quotaTargetExists(ctx, tx, quotaGroup, group); err != nil {
			return err
		}
		settings, _, err := g.readQuotaSettings(ctx, tx)
		if err != nil {
			return err
		}
		doc, _, err := g.readLimitsDoc(ctx, tx, quotaGroup, group)
		if err != nil {
			return err
		}
		// While spending is paused, a save leaves the zero amounts in force.
		doc, err = doc.save(quotaGroup, next, settings.ExchangeRates)
		next = slices.Clone(doc.enforced)
		return err
	}); err != nil {
		return out, err
	}
	for i := range next {
		next[i].Source = group
	}
	full, err := g.fullSharedLimits(ctx)
	if err != nil {
		return out, err
	}
	change := func(l *quotaLayers) {
		l.groups = slices.DeleteFunc(l.groups, func(l quota.Limit) bool { return l.Source == group })
		l.groups = append(l.groups, next...)
	}
	reach := func(p *access.Principal, name string) error {
		if !slices.Contains(p.Groups, group) {
			return nil
		}
		return store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
			layers, err := g.readQuotaLayers(ctx, tx, p)
			if err != nil {
				return err
			}
			pools, err := tx.ReadEnabledGroupSharedPools(ctx, p.Groups)
			if err != nil {
				return err
			}
			return g.addEffect(ctx, tx, &out, p.User, name, layers, change, len(pools) > 0, full(p.Groups))
		})
	}
	for _, person := range g.Access.People() {
		if person.Disabled != nil {
			continue
		}
		if person.GroupsUnknown {
			out.Unknown++
			continue
		}
		if err := reach(&access.Principal{User: person.User, Groups: person.Groups}, person.Name); err != nil {
			return out, err
		}
	}
	accounts, err := g.Access.ServiceAccounts(ctx)
	if err != nil {
		return out, err
	}
	for _, account := range accounts {
		if account.Disabled {
			continue
		}
		if err := reach(&access.Principal{User: account.ID, Groups: account.Groups, Kind: access.PrincipalKindService}, account.Name); err != nil {
			return out, err
		}
	}
	out.sortMembers()
	return out, nil
}

func (g *Gateway) everyoneEffect(ctx context.Context, next []quota.Limit, proposed bool) (everyoneEffect, error) {
	out := everyoneEffect{limitEffect: limitEffect{Members: []affectedMember{}}, ServiceAccounts: []namedID{}}
	store := g.quotaRepo()
	if store == nil || !g.Ledger.HasStore() {
		return out, errLedgerUnavailable
	}
	var full func(groups []string) bool
	if proposed {
		var err error
		if full, err = g.fullSharedLimits(ctx); err != nil {
			return out, err
		}
	}
	for _, person := range g.Access.People() {
		if person.Disabled != nil {
			continue
		}
		if person.GroupsUnknown {
			out.Unknown++
			continue
		}
		p := &access.Principal{User: person.User, Groups: person.Groups}
		// One short transaction per member keeps running requests from waiting.
		if err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
			layers, err := g.readQuotaLayers(ctx, tx, p)
			if err != nil {
				return err
			}
			pools, err := tx.ReadEnabledGroupSharedPools(ctx, p.Groups)
			if err != nil {
				return err
			}
			if len(layers.effective()) == 0 && len(pools) == 0 && !choseNoLimit(layers.person) {
				out.WithoutLimit++
			}
			if !proposed {
				return nil
			}
			return g.addEffect(ctx, tx, &out.limitEffect, p.User, person.Name, layers, func(l *quotaLayers) { l.everyone = next }, len(pools) > 0, full(p.Groups))
		}); err != nil {
			return out, err
		}
	}
	out.sortMembers()
	return out, g.unlimitedServiceAccounts(ctx, store, &out)
}

func (e *limitEffect) sortMembers() {
	slices.SortStableFunc(e.Members, func(a, b affectedMember) int {
		if a.Refused != b.Refused {
			if a.Refused {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.Name, b.Name)
	})
	e.Members = e.Members[:min(len(e.Members), maxAffectedMembers)]
}

// fullSharedLimits tells whether a shared limit already refuses the members of one
// of these groups. One that could not be read refuses nobody for certain.
func (g *Gateway) fullSharedLimits(ctx context.Context) (func(groups []string) bool, error) {
	shared, err := g.sharedLimitsByGroup(ctx, g.router().nowTime())
	return func(groups []string) bool {
		return slices.ContainsFunc(groups, func(group string) bool {
			return slices.ContainsFunc(shared[group].rows, func(l portalSpendLimit) bool { return judgeLimit(l).State == limitReached })
		})
	}, err
}

// addEffect counts one caller when the change gives them other amounts. The level
// that an amount comes from makes no difference to them.
func (g *Gateway) addEffect(ctx context.Context, tx access.QuotaTx, out *limitEffect, user, name string, layers quotaLayers, change func(*quotaLayers), shared, sharedFull bool) error {
	before := layers.effective()
	change(&layers)
	after := layers.effective()
	without := func(limits, others []quota.Limit) []quota.Limit {
		return slices.DeleteFunc(slices.Clone(limits), func(l quota.Limit) bool {
			return slices.ContainsFunc(others, func(o quota.Limit) bool {
				return o.Period == l.Period && o.Currency == l.Currency && o.Amount == l.Amount
			})
		})
	}
	changed := without(after, before)
	if len(changed) == 0 && len(without(before, after)) == 0 {
		return nil
	}
	member := affectedMember{User: user, Name: name}
	if err := g.readLimitUse(ctx, tx, layers.settings, &member, changed); err != nil {
		return err
	}
	out.Affected++
	if member.Refused {
		out.Refused++
		now := affectedMember{User: user}
		if err := g.readLimitUse(ctx, tx, layers.settings, &now, before); err != nil {
			return err
		}
		if !now.Refused && !sharedFull {
			out.NewlyRefused++
		}
	}
	if len(after) == 0 && !shared {
		out.Unlimited++
	}
	out.Members = append(out.Members, member)
	return nil
}

// readLimitUse finds the limit closest to its amount with the totals that enforcement uses.
func (g *Gateway) readLimitUse(ctx context.Context, tx access.QuotaTx, settings storedQuotaSettings, member *affectedMember, limits []quota.Limit) error {
	calendar, err := settings.calendar()
	if err != nil {
		return err
	}
	spend, err := quota.ReadSpendInTx(ctx, tx, member.User, g.router().nowTime(), calendar, limits, settings.ExchangeRates)
	if err != nil {
		return err
	}
	worst := -1.0
	for i, limit := range limits {
		if spend[i].Spent == nil {
			continue
		}
		used := *spend[i].Spent + *spend[i].Held
		ratio := 1.0
		if limit.Amount > 0 {
			ratio = float64(used) / float64(limit.Amount)
		}
		member.Refused = member.Refused || *spend[i].Remaining == 0
		if ratio > worst {
			worst = ratio
			member.Period, member.Currency, member.Used = limit.Period, limit.Currency, &used
		}
	}
	return nil
}

// choseNoLimit reports a deliberate personal choice, which no default changes.
func choseNoLimit(person []quota.Limit) bool {
	return slices.ContainsFunc(person, func(l quota.Limit) bool { return l.Unlimited })
}

func (g *Gateway) unlimitedServiceAccounts(ctx context.Context, store access.QuotaCoordinator, out *everyoneEffect) error {
	accounts, err := g.Access.ServiceAccounts(ctx)
	if err != nil {
		return err
	}
	for _, account := range accounts {
		if account.Disabled {
			continue
		}
		if err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
			layers, err := g.readQuotaLayers(ctx, tx, &access.Principal{User: account.ID, Groups: account.Groups, Kind: access.PrincipalKindService})
			if err != nil {
				return err
			}
			pools, err := tx.ReadEnabledGroupSharedPools(ctx, account.Groups)
			if err == nil && len(layers.effective()) == 0 && len(pools) == 0 {
				out.ServiceAccounts = append(out.ServiceAccounts, namedID{account.ID, account.Name})
			}
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func (g *Gateway) everyoneLimitSet(ctx context.Context) (set bool, err error) {
	store := g.quotaRepo()
	if store == nil {
		return false, nil
	}
	err = store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		limits, _, err := g.readQuotaLimits(ctx, tx, quotaEveryone, quotaEveryone)
		set = len(limits) > 0
		return err
	})
	return set, err
}
