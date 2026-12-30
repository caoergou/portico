package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

// What the gateway decides about a limit, or about a member as a whole.
const (
	limitPaused  = "paused"  // an amount of zero blocks every request
	limitReached = "reached" // nothing is left
	limitNear    = "near"    // 80% or more is used
	limitUnknown = "unknown" // the limits or the amount used could not be read
	limitOK      = "ok"
	limitNone    = "none"   // no level sets a limit
	limitExempt  = "exempt" // an administrator chose no limit for this member
)

const nearLimitPercent = 80

var limitSeverity = map[string]int{limitPaused: 0, limitReached: 1, limitNear: 2, limitUnknown: 3, limitOK: 4}

// memberLimitRow is one limit with its verdict. UsedPercent counts held money
// too, because enforcement does.
type memberLimitRow struct {
	portalSpendLimit
	State       string `json:"state"`
	UsedPercent *int   `json:"used_percent"`
	// Group is the ID of the group that sets the limit.
	Group string `json:"group,omitempty"`
}

func judgeLimit(l portalSpendLimit) memberLimitRow {
	row := memberLimitRow{portalSpendLimit: l, State: limitUnknown, Group: l.group}
	if l.Limit == 0 {
		row.State = limitPaused
		return row
	}
	if l.Spent == nil || l.Held == nil || l.Remaining == nil {
		return row
	}
	percent := int(math.Floor((float64(*l.Spent) + float64(*l.Held)) / float64(l.Limit) * 100))
	switch {
	case *l.Remaining == 0:
		percent, row.State = max(percent, 100), limitReached
	case percent >= nearLimitPercent:
		percent, row.State = min(percent, 99), limitNear
	default:
		row.State = limitOK
	}
	row.UsedPercent = &percent
	return row
}

// memberLimits is every limit that applies to one member, the closest to being reached first.
type memberLimits struct {
	rows  []memberLimitRow
	state string
	// certain has the limits that could be read while the state is unknown.
	certain []memberLimitRow
}

func summarizeLimits(limits []portalSpendLimit) memberLimits {
	out := memberLimits{rows: make([]memberLimitRow, len(limits)), state: limitNone}
	for i, l := range limits {
		out.rows[i] = judgeLimit(l)
	}
	percent := func(r memberLimitRow) int {
		if r.UsedPercent == nil {
			return -1
		}
		return *r.UsedPercent
	}
	slices.SortStableFunc(out.rows, func(a, b memberLimitRow) int {
		return cmp.Or(cmp.Compare(limitSeverity[a.State], limitSeverity[b.State]), cmp.Compare(percent(b), percent(a)))
	})
	if len(out.rows) > 0 {
		out.state = out.rows[0].State
	}
	return out
}

// forOverview has the limit that decides the state first, as Members has it, then
// every other limit that refuses, the person's own monthly limits and the closest
// shared one.
func (m memberLimits) forOverview() []memberLimitRow {
	out, shared := []memberLimitRow{}, false
	for i, l := range m.rows {
		pool := l.Layer == "group_pool"
		if i == 0 || l.State == limitReached || pool && !shared || !pool && l.Period == quota.Monthly {
			out = append(out, l)
		}
		shared = shared || pool
	}
	return out
}

// listMemberLimits evaluates the limits of every listed person with the totals
// that enforcement uses. A failed read makes a member's state unknown, never "none".
// policies comes from readMemberPolicies.
func (g *Gateway) listMemberLimits(ctx context.Context, people []access.Person, policies map[string]listedPolicy, now time.Time) (map[string]memberLimits, error) {
	shared, sharedErr := g.sharedLimitsByGroup(ctx, now)
	if sharedErr != nil {
		slog.Error("could not read shared group limits", "error", sharedErr)
	}
	var all []*portalSpendLimit
	for _, group := range shared {
		for i := range group.rows {
			all = append(all, &group.rows[i])
		}
	}
	own, err := g.readMembersSpend(ctx, people, policies, now)
	if err != nil {
		slog.Error("could not read what the members spent", "error", err)
	}
	for _, limits := range own {
		all = append(all, limitRows(limits)...)
	}
	if err := g.countMissingCosts(ctx, all...); err != nil {
		return nil, err
	}
	out := make(map[string]memberLimits, len(people))
	for _, person := range people {
		limits, known := own[person.User]
		if !known {
			out[person.User] = memberLimits{state: limitUnknown}
			continue
		}
		var rows []portalSpendLimit
		sharedKnown := sharedErr == nil || len(person.Groups) == 0
		for _, group := range person.Groups {
			rows = append(rows, shared[group].rows...)
			sharedKnown = sharedKnown && shared[group].err == nil
		}
		mine := policies[person.User]
		out[person.User] = judgeMember(limits, rows, !person.GroupsUnknown && !mine.open, sharedKnown, mine.without)
	}
	return out, nil
}

// readMembersSpend is readPolicySpend for every listed person, with one read for
// all. A person whose limits or amounts could not be read has no entry. The error
// is one of those of the amounts; what could be read is there all the same.
func (g *Gateway) readMembersSpend(ctx context.Context, people []access.Person, policies map[string]listedPolicy, now time.Time) (map[string][]meSpendLimit, error) {
	store, err := g.spendStore()
	if err != nil {
		return nil, err
	}
	limits := map[string][]quota.Limit{}
	var shared quotaPolicy // for its calendar and rates, which are the same in every policy
	for _, person := range people {
		if mine := policies[person.User]; mine.err == nil {
			limits[person.User], shared = mine.policy.limits, mine.policy
		}
	}
	names := map[string]limitLabel{}
	groupName := func(group string) limitLabel {
		if _, ok := names[group]; !ok {
			names[group] = g.groupLimitLabel(ctx, group)
		}
		return names[group]
	}
	out := make(map[string][]meSpendLimit, len(limits))
	for user, read := range quota.ReadMembersSpend(ctx, store, now, shared.calendar, limits, shared.rates) {
		if read.Err != nil {
			err = read.Err
		} else {
			out[user] = limitsWithSpend(user, policies[user].policy, read.Spend, now, groupName)
		}
	}
	return out, err
}

// judgeMember gives a member's state from the limits that could be read. When
// groups or shared limits are missing, only a refusal by a limit that applies in
// any case is certain; everything else is unknown. Without groups that can be
// read, a default is not certain to apply, because another group may decide.
// Without any limit the state is the one given.
func judgeMember(own []meSpendLimit, shared []portalSpendLimit, groupsKnown, sharedKnown bool, without string) memberLimits {
	var certain []portalSpendLimit
	for _, l := range own {
		if groupsKnown || l.Layer == quota.LayerPerson {
			certain = append(certain, l.portalSpendLimit)
		}
	}
	m := summarizeLimits(append(certain, shared...))
	switch {
	case m.state == limitPaused || m.state == limitReached:
	case !groupsKnown || !sharedKnown:
		return memberLimits{state: limitUnknown, certain: m.rows}
	case len(m.rows) == 0:
		m.state = without
	}
	return m
}

// listedPolicy is what applies to one person, and their state if nothing does.
type listedPolicy struct {
	policy   quotaPolicy
	personal []quota.Limit // the member's own limits, which policy contains
	without  string
	// open reports that a level after the personal one could not be read. The policy
	// then has the personal limits alone, as if the groups were unknown.
	open bool
	err  error
}

// monthlyBudgets is quotaPolicy.monthlyBudgets for a listed person. It is unknown
// when the limits could not be read, or when a group or a limit that could not be
// read may decide: only a monthly limit of the person's own comes before every group.
func (l listedPolicy) monthlyBudgets(groupsUnknown bool) (budgets map[string]float64, sources map[string]string, unknown bool) {
	own := func(limit quota.Limit) bool { return limit.Period == quota.Monthly }
	if l.err != nil || (groupsUnknown || l.open) && !slices.ContainsFunc(l.personal, own) {
		return nil, nil, true
	}
	budgets, sources = l.policy.monthlyBudgets()
	return budgets, sources, false
}

// monthlyBudgets picks the monthly limits, by currency, and the level that sets each.
func (p quotaPolicy) monthlyBudgets() (budgets map[string]float64, sources map[string]string) {
	for _, limit := range p.limits {
		if limit.Period != quota.Monthly {
			continue
		}
		if budgets == nil {
			budgets, sources = map[string]float64{}, map[string]string{}
		}
		budgets[limit.Currency] = float64(limit.Amount) / 1e6
		sources[limit.Currency] = limit.Layer
		if limit.Layer == quota.LayerPerson {
			sources[limit.Currency] = "personal"
		}
	}
	return budgets, sources
}

// readMemberPolicies works out the policy of every listed person from one read
// of the settings. A setting that cannot be decoded concerns only the members it
// applies to.
func (g *Gateway) readMemberPolicies(ctx context.Context, people []access.Person) map[string]listedPolicy {
	return g.readPrincipalPolicies(ctx, people, "")
}

// Carry the caller kind into the same policy selection used at request time.
// A service account never inherits the default for everyone.
func (g *Gateway) readPrincipalPolicies(ctx context.Context, people []access.Person, kind string) map[string]listedPolicy {
	var tx access.QuotaTx
	var readErr error
	if store := g.quotaRepo(); store != nil {
		var saved savedSettings
		readErr = store.WithQuotaRead(ctx, func(live access.QuotaTx) (err error) {
			saved.values, err = readSavedSettings(ctx, live)
			return err
		})
		tx = saved
	}
	out := make(map[string]listedPolicy, len(people))
	for _, person := range people {
		mine := listedPolicy{err: readErr}
		if mine.err == nil {
			p := &access.Principal{User: person.User, Groups: person.Groups, Kind: kind}
			layers, err := g.readQuotaLayers(ctx, tx, p)
			if err != nil {
				// Requests are refused. A personal limit that can be read still applies.
				layers, mine.err = g.readPersonalLayer(ctx, tx, p)
				mine.open = true
			}
			if mine.err == nil {
				mine.policy, mine.err = layers.policy()
				mine.personal, mine.without = layers.person, stateWithoutLimit(layers.person)
			}
		}
		out[person.User] = mine
	}
	return out
}

// savedSettings answers ReadSetting from memory, so that the rules for limits
// work on many members without a query for each. It has no transaction: only
// ReadSetting may be called.
type savedSettings struct {
	access.QuotaTx
	values map[savedSettingKey]savedSetting
}

type savedSettingKey struct{ kind, target string }

type savedSetting struct {
	raw      string
	revision int64
}

func (s savedSettings) ReadSetting(_ context.Context, kind, target string, value any) (int64, error) {
	found, ok := s.values[savedSettingKey{kind, target}]
	if !ok {
		return 0, nil
	}
	return found.revision, json.Unmarshal([]byte(found.raw), value)
}

func (s savedSettings) ReadSettings(_ context.Context, keys []access.QuotaSettingKey) (map[access.QuotaSettingKey]access.QuotaSettingRow, error) {
	out := make(map[access.QuotaSettingKey]access.QuotaSettingRow, len(keys))
	for _, k := range keys {
		if k.Kind == "_watermark" {
			continue
		}
		if found, ok := s.values[savedSettingKey{k.Kind, k.Target}]; ok {
			out[k] = access.QuotaSettingRow{Raw: found.raw, Revision: found.revision}
		}
	}
	return out, nil
}

func readSavedSettings(ctx context.Context, tx access.QuotaTx) (map[savedSettingKey]savedSetting, error) {
	rows, err := tx.SQLTx().QueryContext(ctx, tx.Rebind(`SELECT kind, target, value, revision FROM quota_settings WHERE kind IN (?, ?, ?, ?, ?)`),
		quotaGateway, quotaGroup, quotaFromConfig, quotaMember, quotaEveryone)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[savedSettingKey]savedSetting{}
	for rows.Next() {
		var key savedSettingKey
		var saved savedSetting
		if err := rows.Scan(&key.kind, &key.target, &saved.raw, &saved.revision); err != nil {
			return nil, err
		}
		out[key] = saved
	}
	return out, rows.Err()
}

func stateWithoutLimit(personal []quota.Limit) string {
	if choseNoLimit(personal) {
		return limitExempt
	}
	return limitNone
}

type sharedLimits struct {
	rows []portalSpendLimit
	err  error
}

// sharedLimitsByGroup adds up each shared limit once, however many members it
// has. A limit that cannot be read concerns the members of its group only.
func (g *Gateway) sharedLimitsByGroup(ctx context.Context, now time.Time) (map[string]sharedLimits, error) {
	out := map[string]sharedLimits{}
	pools, err := g.Access.ListGroupSharedPools(ctx)
	if errors.Is(err, access.ErrNoStore) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, pool := range pools {
		if !pool.SharedPoolEnabled {
			continue
		}
		rows, err := g.readPortalSharedPoolLimits(ctx, &access.Principal{Groups: []string{pool.GroupID}}, now)
		if err != nil {
			slog.Error("could not read a shared group limit", "error", err)
		}
		out[pool.GroupID] = sharedLimits{rows, err}
	}
	return out, nil
}
