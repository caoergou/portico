package gateway

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/iplocation"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// --- access requests ---

func (g *Gateway) handleCreateRequest(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	var body struct {
		Capability string `json:"capability"`
		Reason     string `json:"reason"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	body.Reason = strings.TrimSpace(body.Reason)
	if body.Reason == "" {
		writeErr(w, hintRequestReason)
		return
	}
	show := g.showProviders()
	targetID, entitled, found := g.resolveMemberRequestTarget(r.Context(), p, body.Capability, show)
	if !found {
		writeErr(w, hintUnknownCapability)
		return
	}
	if entitled {
		writeErr(w, hintAlreadyGranted)
		return
	}
	req, err := g.Access.RequestAccess(p.User, targetID, body.Reason)
	if err != nil {
		writeAccessStoreError(w, err)
		return
	}
	writeJSON(w, 201, g.projectMemberRequest(req, show))
}

func (g *Gateway) handleMyRequests(w http.ResponseWriter, r *http.Request) {
	show := g.showProviders()
	writeJSON(w, 200, map[string]any{"requests": g.projectMemberRequests(g.Access.Requests(principalFrom(r.Context()).User, ""), show)})
}

func (g *Gateway) handleAdminRequests(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"requests": nonNil(g.Access.Requests("", r.URL.Query().Get("status")))})
}

func (g *Gateway) handleDecideRequest(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	var body struct {
		Approve bool   `json:"approve"`
		Note    string `json:"note"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	actor := g.auditActor(w, r)
	req, err := g.Access.DecideWithAudit(r.Context(), r.PathValue("id"), body.Approve, p.User, strings.TrimSpace(body.Note), func(req access.Request, personName string) access.AuditEvent {
		action := "access_request.reject"
		changed := []string{"status", "decided_by", "decided_at"}
		if body.Approve {
			action = "access_request.approve"
		}
		if req.Note != "" {
			changed = append(changed, "note")
		}
		capLabel := access.CleanCapabilityLabel(req.Capability)
		targetName := grantTargetName(personName, capLabel)
		if targetName == "" {
			targetName = capLabel
		}
		changes := []access.AuditChange{{Field: "status", From: "pending", To: req.Status}}
		if req.Note != "" {
			changes = append(changes, access.AuditChange{Field: "note", To: req.Note})
		}
		return access.AuditEvent{
			RequestID:     actor.requestID,
			Actor:         actor.actor,
			AuthMethod:    actor.authMethod,
			Action:        action,
			TargetKind:    "access_request",
			TargetID:      req.ID,
			TargetName:    targetName,
			ChangedFields: changed,
			Changes:       changes,
			Summary:       fmt.Sprintf("%s request %s (%s) for %s", req.Status, req.ID, req.Capability, req.User),
		}
	})
	switch {
	case errors.Is(err, access.ErrNotFound):
		writeJSON(w, 404, map[string]any{"error": map[string]any{"type": "not_found", "message": "no such request"}})
	case errors.Is(err, access.ErrAlreadyDecided):
		writeErr(w, badRequestCause("This request has already been decided; refresh the request list.", err))
	case err != nil:
		writeAccessStoreError(w, err)
	default:
		writeJSON(w, 200, req)
	}
}

func (g *Gateway) handleRevokeGrant(w http.ResponseWriter, r *http.Request) {
	user, capName := r.PathValue("user"), r.PathValue("cap")
	actor := g.auditActor(w, r)
	// The inbox names one approval. People sends the revision it displayed.
	query, err := url.ParseQuery(r.URL.RawQuery)
	request, revision := query.Get("request"), query.Get("revision")
	if err != nil || len(query["request"])+len(query["revision"]) != 1 || strings.TrimSpace(request+revision) == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request_error", "message": "Specify the grant revision or the request ID to undo."}})
		return
	}
	revoked, err := g.Access.RevokeGrantWithAudit(r.Context(), user, capName, request, revision, func(personName string) access.AuditEvent {
		capLabel := access.CleanCapabilityLabel(capName)
		return access.AuditEvent{
			RequestID:     actor.requestID,
			Actor:         actor.actor,
			AuthMethod:    actor.authMethod,
			Action:        "grant.revoke",
			TargetKind:    "grant",
			TargetID:      user + "/" + capName,
			TargetName:    grantTargetName(personName, capLabel),
			ChangedFields: []string{"grants"},
			Changes:       []access.AuditChange{{Field: "grant_revoked", To: capLabel}},
			Summary:       fmt.Sprintf("revoked grant %s for %s", capName, user),
		}
	})
	if errors.Is(err, access.ErrGrantConflict) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]string{"type": "access_changed", "message": "This permission changed. Reload and review it before removing access."}})
		return
	}
	if err != nil {
		writeAccessStoreError(w, err)
		return
	}
	if !revoked {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"type": "not_found", "message": "no such grant"}})
		return
	}
	writeJSON(w, 200, map[string]any{"revoked": true})
}

func writeAccessStoreError(w http.ResponseWriter, err error) {
	slog.Error("save model or capability access", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{"error": map[string]string{"type": "internal_error", "message": "Could not save the access change. Check gateway storage and retry."}})
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// --- usage over time ---

type dayTotal struct {
	Day    string `json:"day"`
	Calls  int    `json:"calls"`
	Errors int    `json:"errors"`
	meter.CostSummary
	// UnpricedRows counts a member's requests whose model has no price.
	UnpricedRows int `json:"unpriced_rows,omitempty"`
	// ByCapability splits the day's known USD cost by capability.
	ByCapability map[string]float64 `json:"by_capability,omitempty"`
}

func (d *dayTotal) add(capability string, cost meter.CostSummary, failed bool) {
	d.Calls++
	if failed {
		d.Errors++
	}
	d.Add(cost)
	if usd := cost.Cost["USD"]; usd > 0 {
		if d.ByCapability == nil {
			d.ByCapability = map[string]float64{}
		}
		d.ByCapability[capability] += usd
	}
}

func lastDays(n int, today time.Time) ([]dayTotal, map[string]int) {
	out := make([]dayTotal, n)
	idx := map[string]int{}
	for i := 0; i < n; i++ {
		d := today.AddDate(0, 0, i-n+1).Format("2006-01-02")
		out[i] = dayTotal{Day: d, CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
		idx[d] = i
	}
	return out, idx
}

type capTotal struct {
	Capability string `json:"capability"`
	Calls      int    `json:"calls"`
	meter.CostSummary
	UnpricedRows int `json:"unpriced_rows,omitempty"`
}

func sortedCaps(m map[string]*capTotal) []capTotal {
	out := make([]capTotal, 0, len(m))
	for _, c := range m {
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if a, b := sumCost(out[i].Cost), sumCost(out[j].Cost); a != b {
			return a > b
		}
		return out[i].Calls > out[j].Calls
	})
	return out
}

// sumCost orders mixed currencies roughly; only used for sorting.
func sumCost(c map[string]float64) float64 {
	t := 0.0
	for cur, v := range c {
		if cur == "CNY" {
			v /= 7
		}
		t += v
	}
	return t
}

func (g *Gateway) handleMyDaily(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	// On the 31st the month starts before the 30 days do.
	now := g.router().nowTime().UTC()
	month := g.spendMonthAt(r.Context(), now)
	from := month.From
	if first := now.Truncate(24*time.Hour).AddDate(0, 0, -29); first.Before(from) {
		from = first
	}
	days, idx := lastDays(30, now)
	caps := map[string]*capTotal{}
	slotNames := map[string]bool{}
	// The member's entire history counts, not only the days and the month below.
	// Session trials have no key ID. Any external client counts.
	hasExternalRequest, err := g.Ledger.HasRequestOutside(r.Context(), p.User, portalClient)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if err := g.Ledger.EachCost(r.Context(), meter.UsageFilter{UserID: p.User, From: from, Personal: true}, false, func(row meter.Row) {
		capability := row.MemberCapability()
		cost, unpriced := memberCost(row)
		i, inRange := idx[row.Time.UTC().Format("2006-01-02")]
		inMonth := month.contains(row.Time)
		// A past slot can disappear from the directory. Only mark names from
		// this member's own rows, without disclosing any current binding.
		if row.SlotRevision > 0 && (inRange || inMonth) {
			slotNames[row.RequestedModel] = true
		}
		if inRange {
			days[i].add(capability, cost, row.Status != "ok")
			if unpriced {
				days[i].UnpricedRows++
			}
		}
		if inMonth {
			c := caps[capability]
			if c == nil {
				c = &capTotal{Capability: capability, CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
				caps[capability] = c
			}
			c.Calls++
			c.Add(cost)
			if unpriced {
				c.UnpricedRows++
			}
		}
	}); err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	// The days are UTC days; by_capability is the month of the limits.
	out := map[string]any{"daily": days, "by_capability": sortedCaps(caps), "month_timezone": month.Zone, "has_external_request": hasExternalRequest}
	month.nameStart(out)
	if len(slotNames) > 0 {
		names := make([]string, 0, len(slotNames))
		for name := range slotNames {
			names = append(names, name)
		}
		sort.Strings(names)
		out["slot_names"] = names
	}
	writeJSON(w, 200, out)
}

// --- admin overview ---

// Keep detailed limits bounded even when the operator expands the full caller list.
const overviewMembersShown = 50

func (g *Gateway) handleOverview(w http.ResponseWriter, r *http.Request) {
	if w.Header().Get("X-Tollarch-Request-Id") == "" {
		w.Header().Set("X-Tollarch-Request-Id", newID())
	}
	pendingOwners, err := g.Access.ServiceAccountsWithOffboardedOwners(r.Context())
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	now := g.router().nowTime().UTC()
	span, ok := parseDayRange(r.URL.Query(), now)
	if !ok {
		setupError(w, http.StatusBadRequest, "invalid_range",
			"Use from and to as YYYY-MM-DD, with from on or before to and at most five years apart.")
		return
	}
	// Budgets stay on the month of the limits whatever range the page shows.
	month := g.spendMonthAt(r.Context(), now)
	buckets := span.trendBuckets()
	days := make([]dayTotal, 0, len(buckets))
	idx := map[string]int{}
	for i, bucket := range buckets {
		key := bucket.Format(dayLayout)
		idx[key] = i
		days = append(days, dayTotal{Day: key, CostSummary: meter.CostSummary{Cost: map[string]float64{}}})
	}
	type groupTotal struct {
		Group  string `json:"group"`
		People int    `json:"people"`
		Calls  int    `json:"calls"`
		meter.CostSummary
	}
	type pluginTotal struct {
		Plugin string `json:"plugin"`
		Calls  int    `json:"calls"`
		Errors int    `json:"errors"`
	}
	type personTotal struct {
		User  string `json:"user"`
		Name  string `json:"name"`
		Calls int    `json:"calls"`
		meter.CostSummary
	}
	groups := map[string]*groupTotal{}
	directory := g.Access.People()
	groupList := g.Access.GroupListOf(directory)
	byGroupIncomplete := false
	for _, gi := range groupList {
		byGroupIncomplete = byGroupIncomplete || gi.MembersUnknown > 0
		groups[gi.Name] = &groupTotal{Group: gi.Name, People: len(gi.Members), CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
	}
	type groupCallerKey struct {
		billingGroupID string
		user           string
	}
	type groupCallerTotal struct {
		calls int
		meter.CostSummary
	}
	caps := map[string]*capTotal{}
	plugins := map[string]*pluginTotal{}
	people := map[string]*personTotal{}
	groupCallers := map[groupCallerKey]*groupCallerTotal{}
	// One kind per caller, as in the flow map, so both answers put a caller
	// whose rows disagree about the kind into the same group.
	callerKinds := map[string]*string{}
	activeMembers := map[string]bool{}
	total, tests := meter.CostSummary{Cost: map[string]float64{}}, meter.CostSummary{Cost: map[string]float64{}}
	calls, errs := 0, 0
	err = g.Ledger.EachCost(r.Context(), meter.UsageFilter{From: span.scanFrom(), To: span.To}, false, func(row meter.Row) {
		t := row.Time.UTC()
		failed := requestFailed(row)
		cost := requestCost(row)
		// A test is never a part of what was spent, nor is it missing there when its
		// cost is unknown. What tests cost is a line of its own.
		testCost := meter.CostSummary{}
		if meter.IsProbe(row.Capability) {
			testCost, cost = cost, testCost
		}
		if dayIndex, inBucket := idx[span.bucketStart(t).Format(dayLayout)]; inBucket {
			days[dayIndex].add(row.Capability, cost, failed)
		}
		// A row before the range belongs to the classic trend only.
		if t.Before(span.From) {
			return
		}
		calls++
		if failed {
			errs++
		}
		total.Add(cost)
		tests.Add(testCost)
		c := caps[row.Capability]
		if c == nil {
			c = &capTotal{Capability: row.Capability, CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
			caps[row.Capability] = c
		}
		c.Calls++
		c.Add(cost)
		c.Add(testCost) // its name says that this is a test
		if row.Plugin != "" {
			pt := plugins[row.Plugin]
			if pt == nil {
				pt = &pluginTotal{Plugin: row.Plugin}
				plugins[row.Plugin] = pt
			}
			pt.Calls++
			if failed {
				pt.Errors++
			}
		}
		if usagePrincipalKind(row.PrincipalKind, row.User) != access.PrincipalKindService {
			activeMembers[row.User] = true
		}
		pp := people[row.User]
		if pp == nil {
			pp = &personTotal{User: row.User, CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
			people[row.User] = pp
		}
		pp.Calls++
		pp.Add(cost)
		gk := groupCallerKey{billingGroupID: derefString(row.BillingGroupID), user: row.User}
		gc := groupCallers[gk]
		if gc == nil {
			gc = &groupCallerTotal{CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
			groupCallers[gk] = gc
		}
		if row.PrincipalKind != nil && *row.PrincipalKind != "" {
			callerKinds[row.User] = row.PrincipalKind
		}
		gc.calls++
		gc.Add(cost)
	})
	if err != nil {
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read the usage ledger.")
		return
	}
	// Each request counts once toward its recorded billing group, or else the
	// caller's current group (members and service accounts alike, matching the
	// overview flow map). A caller without a group is expected. An unreadable
	// group leaves the breakdown incomplete but never reduces the total.
	lookup := g.callerGroupsOf(r.Context(), directory, groupList)
	for gk, gc := range groupCallers {
		group, unknown := lookup.groupFor(gk.billingGroupID, callerKinds[gk.user], gk.user)
		if unknown {
			byGroupIncomplete = true
			continue
		}
		if group == "" {
			continue
		}
		gt := groups[group]
		if gt == nil {
			gt = &groupTotal{Group: group, CostSummary: meter.CostSummary{Cost: map[string]float64{}}}
			groups[group] = gt
		}
		gt.Calls += gc.calls
		gt.Add(gc.CostSummary)
	}
	var gl []groupTotal
	for _, gt := range groups {
		gl = append(gl, *gt)
	}
	sort.Slice(gl, func(i, j int) bool {
		return sumCost(gl[i].Cost) > sumCost(gl[j].Cost) || (sumCost(gl[i].Cost) == sumCost(gl[j].Cost) && gl[i].Group < gl[j].Group)
	})
	var pl []pluginTotal
	for _, pt := range plugins {
		pl = append(pl, *pt)
	}
	sort.Slice(pl, func(i, j int) bool {
		return pl[i].Errors > pl[j].Errors || (pl[i].Errors == pl[j].Errors && pl[i].Calls > pl[j].Calls)
	})

	months, err := g.memberMonths(r.Context(), directory, month, now)
	if err != nil {
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read the usage ledger.")
		return
	}
	type nearBudget struct {
		User     string  `json:"user"`
		Name     string  `json:"name"`
		Currency string  `json:"currency"`
		Spent    float64 `json:"spent"`
		Limit    float64 `json:"limit"`
	}
	// monthSpend has every member, so that a member without an entry is unknown.
	type monthSpend struct {
		User              string             `json:"user"`
		Spent             map[string]float64 `json:"spent"`
		PendingCostRows   int                `json:"pending_cost_rows"`
		EstimatedRequests int                `json:"estimated_requests,omitempty"`
		// Limits: see memberLimits.forOverview. Only the people that the page can
		// show have it, so that the answer stays small.
		Limits     []memberLimitRow `json:"limits,omitempty"`
		LimitState string           `json:"limit_state"`
	}
	var near []nearBudget
	var ppl []personTotal
	members := make([]monthSpend, 0, len(directory))
	for _, person := range directory {
		if pp := people[person.User]; pp != nil {
			pp.Name = person.Name
			ppl = append(ppl, *pp)
		}
		own := months[person.User]
		limits := own.limits.forOverview()
		members = append(members, monthSpend{person.User, own.spend.Spent.Cost(), own.unknown, own.spend.Estimated, limits, own.limits.state})
		if person.Disabled != nil {
			continue
		}
		// A personal limit warns also while the groups of the member cannot be read.
		for _, l := range slices.Concat(own.limits.rows, own.limits.certain) {
			if l.Layer != "group_pool" && l.Period == quota.Monthly && (l.State == limitNear || l.State == limitReached) {
				near = append(near, nearBudget{person.User, person.Name, l.Currency, float64(*l.Spent+*l.Held) / 1e6, float64(l.Limit) / 1e6})
			}
		}
	}
	sort.Slice(ppl, func(i, j int) bool { return sumCost(ppl[i].Cost) > sumCost(ppl[j].Cost) })
	shown := map[string]bool{}
	for _, pp := range ppl[:min(len(ppl), overviewMembersShown)] {
		shown[pp.User] = true
	}
	for i := range members {
		if !shown[members[i].User] {
			members[i].Limits = nil
		}
	}
	sort.Slice(near, func(i, j int) bool { return near[i].Spent/near[i].Limit > near[j].Spent/near[j].Limit })
	rate := 0.0
	if calls > 0 {
		rate = float64(errs) / float64(calls)
	}
	// Budget figures keep the month of the limits and never follow the range.
	budget := map[string]any{"month": month.Name, "month_timezone": month.Zone, "near_budget": nonNil(near), "members": members}
	month.nameStart(budget)
	overviewResp := map[string]any{
		"from": span.fromDay(), "to": span.toDay(), "bucket": span.bucketName(),
		"calls": calls, "errors": errs, "error_rate": rate, "failure_level": rateState(calls, errs), "cost": total.Cost, "pending_cost_rows": total.PendingCostRows, "estimated_requests": total.EstimatedRequests,
		"test_cost":     tests.Cost,
		"active_people": len(activeMembers), "daily": days,
		"by_group": nonNil(gl), "by_group_incomplete": byGroupIncomplete,
		"by_capability": sortedCaps(caps), "by_plugin": nonNil(pl), "by_person": nonNil(ppl),
		"service_accounts_needing_owner": pendingOwners,
		"budget":                         budget,
	}
	waiting := g.readWaitingWork(r.Context())
	if waiting.requests != nil {
		overviewResp["pending_requests"] = *waiting.requests
	}
	if waiting.drifted != nil {
		overviewResp["held_tools"] = *waiting.drifted
	}
	if alert := g.GuardrailAlert(r.Context()); alert != nil {
		overviewResp["guardrail_alert"] = alert
	}
	writeJSON(w, 200, overviewResp)
}

// waitingWork counts what waits for an administrator. Nil means that the count
// could not be read; responses then leave the field out.
type waitingWork struct{ requests, drifted *int }

func (g *Gateway) readWaitingWork(ctx context.Context) (out waitingWork) {
	if ids, err := g.Access.PendingRequestIDs(ctx); err == nil {
		out.requests = new(len(ids))
	} else {
		slog.Warn("could not count the pending access requests", "error", err)
	}
	if ids, err := g.Access.DriftedTools(ctx); err == nil {
		out.drifted = new(len(ids))
	} else {
		slog.Warn("could not count the changed tools", "error", err)
	}
	return out
}

// --- entitlements ---

// groupRow adds the default each member of the group gets. While it is paused,
// Limits are the ones that return, or null when they are not known.
type groupRow struct {
	access.GroupInfo
	Limits       []quota.Limit `json:"limits"`
	LimitsPaused bool          `json:"limits_paused"`
}

func (g *Gateway) groupsWithLimits(ctx context.Context, groups []access.GroupInfo) ([]groupRow, error) {
	out := make([]groupRow, len(groups))
	read := func(tx access.QuotaTx) error {
		for i, info := range groups {
			out[i].GroupInfo = info
			doc, _, err := g.readLimitsDoc(ctx, tx, quotaGroup, info.Name)
			if err != nil {
				return err
			}
			out[i].Limits, out[i].LimitsPaused = doc.limits, doc.paused
		}
		return nil
	}
	if store := g.quotaRepo(); store != nil {
		return out, store.WithQuotaRead(ctx, read)
	}
	return out, read(nil)
}

func (g *Gateway) handleEntitlements(w http.ResponseWriter, r *http.Request) {
	type grantRow struct {
		User string `json:"user"`
		Name string `json:"name"`
		access.Grant
	}
	names := map[string]string{}
	people := g.Access.People()
	for _, p := range people {
		names[p.User] = p.Name
	}
	var grants []grantRow
	for u, gs := range g.Access.Grants() {
		for _, gr := range gs {
			grants = append(grants, grantRow{u, names[u], gr})
		}
	}
	sort.Slice(grants, func(i, j int) bool { return grants[i].At.After(grants[j].At) })
	var defaults []string
	if g.Auth != nil {
		defaults = g.Auth.DefaultGroups()
	}
	groups, err := g.groupsWithLimits(r.Context(), g.Access.GroupListOf(people))
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	views, configured, err := g.groupViews(r.Context(), groups)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, 200, map[string]any{"groups": views, "configured_models": configured, "grants": nonNil(grants), "default_groups": nonNil(defaults)})
}

// --- audit ---

// connectionNames maps connection and deployment IDs to the name of the account.
func (g *Gateway) connectionNames() map[string]string {
	names := map[string]string{}
	for _, c := range g.listConnections() {
		if c.Name != "" {
			names[c.ID] = c.Name
			for _, d := range c.Deployments {
				names[d.ID] = c.Name
			}
		}
	}
	return names
}

func (g *Gateway) handleAudit(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	kind := strings.TrimSpace(q.Get("kind"))
	f, err := parseAudit(r, 500)
	if err != nil {
		writeErr(w, err)
		return
	}
	f.explainCosts = true
	actor := strings.TrimSpace(q.Get("actor"))
	if actor == "" && kind == "config" {
		actor = f.user
	}
	aq := access.AuditQuery{
		Actor:      actor,
		Action:     strings.TrimSpace(q.Get("action")),
		TargetKind: strings.TrimSpace(q.Get("target_kind")),
		TargetID:   strings.TrimSpace(q.Get("target_id")),
		RequestID:  f.requestID,
		From:       f.from,
		To:         f.to,
		Limit:      f.limit,
		Offset:     f.offset,
	}
	history := configFilter{AuditQuery: aq, labels: wordSet(q.Get("label")), search: f.search, words: wordSet(q.Get("q_labels"))}
	if kind == "config" {
		events, total, err := g.configHistory(r.Context(), history)
		if err != nil {
			writeAccessStoreError(w, err)
			return
		}
		writeJSON(w, 200, map[string]any{
			"rows":           nonNil(events),
			"events":         nonNil(events),
			"config_events":  nonNil(events),
			"matched":        total,
			"config_matched": total,
			"total":          total,
			"limit":          f.limit,
			"offset":         f.offset,
		})
		return
	}
	page, err := g.audit(r.Context(), f)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	rows := page.rows
	var configEvents []configEvent
	if f.includeConfig {
		configEvents, _, err = g.configHistory(r.Context(), history)
		if err != nil {
			configEvents = nil
		}
	}
	connNames := g.connectionNames()
	if err := g.Ledger.AddUploads(r.Context(), rows); err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if err := g.Ledger.AddSources(r.Context(), rows); err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	accounts := g.callerAccounts(r.Context())
	if account := accounts(nil, f.user); account != nil {
		page.choices.ServiceAccount = &filteredAccount{f.user, *account}
	}
	// Only this admin response can include the owner and pooled amounts.
	type requestRecord struct {
		auditedRow
		Funding              *meter.FundingSource `json:"funding,omitempty"`
		SubscriptionEstimate map[string]float64   `json:"subscription_estimate,omitempty"`
		BudgetRefusal        *budgetRefusal       `json:"budget_refusal,omitempty"`
	}
	audited := make([]requestRecord, 0, len(rows))
	exchanges := map[string]meter.AttemptExchange{}
	if f.requestID != "" {
		// Only the record of one request carries the text of its calls.
		if exchanges, err = g.Ledger.AttemptExchanges(r.Context(), f.requestID); err != nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
	}
	for _, row := range rows {
		nameAccounts(&row, connNames)
		guidance := g.requestFormatGuidance(r.Context(), &row, f.requestID != "")
		if len(row.Skipped) > 0 {
			skipped := make([]meter.SkippedChannel, len(row.Skipped))
			copy(skipped, row.Skipped)
			for i, s := range skipped {
				if name := firstNonEmptyStr(connNames[s.ConnectionID], connNames[s.DeploymentID]); name != "" {
					skipped[i].ConnectionID = name
				}
			}
			row.Skipped = skipped
		}
		guardAction, redactedCount, guardMatches := extractRowGuardrail(row)
		var hold *quota.Hold
		if f.requestID != "" {
			hold = g.requestHold(r.Context(), row)
		}
		var skippedCauses []string
		for _, s := range row.Skipped {
			skippedCauses = append(skippedCauses, skippedCause(s.Reason))
		}
		requestType := auditType(row.Capability)
		charge, costStatus := memberCharge(row), costVerdict(row)
		row.Currency = shownCurrency(row)
		record := auditedRow{
			Type:              requestType,
			ToolName:          g.auditToolName(requestType, row.Capability),
			SkippedCauses:     skippedCauses,
			Observed:          observe(row),
			Exchanges:         exchanges,
			Hold:              hold,
			FormatGuidance:    guidance,
			DetailsUnrecorded: untracedTest(row),
			Row:               row,
			ServiceAccount:    accounts(row.PrincipalKind, row.User),
			ClientIP:          row.ClientIP,
			ClientIPLocation:  iplocation.Describe(row.ClientIP),
			ClientVersion:     row.ClientVersion,
			Cause:             rowCause(row),
			Charge:            charge,
			CostStatus:        costStatus,
			CompatWarnings:    extractRowCompatWarnings(row),
			Adjustments:       rowAdjustments(row),
			CacheSaved:        usageFacts(row, charge).CacheSaved,
			GuardrailAction:   guardAction,
			RedactedCount:     redactedCount,
			GuardrailMatches:  guardMatches,

			GuardrailUnchecked: extractRowUnchecked(row),
		}
		item := requestRecord{auditedRow: record, BudgetRefusal: recordedBudgetRefusal(row, true)}
		if requestType == "model" {
			source := requestFunding(row)
			item.Funding = &source
			item.SubscriptionEstimate = subscriptionEstimate(row, source)
		}
		audited = append(audited, item)
	}
	resp := map[string]any{
		"rows":    audited,
		"matched": page.matched,
		"summary": page.summary,
		"choices": page.choices, "funding": page.funding,
		"cost_reasons":   page.costReasons,
		"hidden_tests":   page.hiddenTests,
		"unknown_origin": page.unknownOrigin,
		// Rows are missing whose service account may have the name searched for.
		"search_incomplete": page.incomplete,
	}
	if amount := subscriptionSubtotal(page.funding); amount != nil {
		resp["subscription_estimate"] = amount
	}
	if f.includeConfig {
		resp["config_events"] = nonNil(configEvents)
		resp["config_matched"] = len(configEvents)
	}
	writeJSON(w, 200, resp)
}

func (g *Gateway) handleAuditCSV(w http.ResponseWriter, r *http.Request) {
	f, err := parseAudit(r, 1<<30)
	if err != nil {
		writeErr(w, err)
		return
	}
	page, err := g.audit(r.Context(), f)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if page.incomplete {
		// A file cannot say that rows are missing.
		setupError(w, http.StatusServiceUnavailable, "service_accounts_unavailable", "Could not read the names of service accounts for this search.")
		return
	}
	rows := page.rows
	if err := g.Ledger.AddSources(r.Context(), rows); err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	curSet := map[string]bool{}
	for _, row := range rows {
		for c := range row.CostSummary().Cost {
			curSet[c] = true
		}
	}
	var curs []string
	for c := range curSet {
		curs = append(curs, c)
	}
	sort.Strings(curs)
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="tollarch-calls-%s.csv"`, g.router().nowTime().UTC().Format("20060102")))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	cw := csv.NewWriter(w)
	head := []string{"time_utc", "request_id", "user", "key", "capability", "plugin", "status", "error", "latency_ms", "quantities"}
	for _, c := range curs {
		head = append(head, "cost_"+c)
	}
	head = append(head, "requested_model", "upstream_model", "cost_pending", "client", "client_version", "client_ip", "cost_status", "origin", "tested", "funding_mode", "subscription_id", "subscription_label", "subscription_estimate", "subscription_estimate_currency", "subscription_ids", "selected_subscription_id", "selected_deployment_ids", "cost_estimated")
	_ = cw.Write(head)
	for _, row := range rows {
		var qs []string
		for _, d := range row.Dims {
			if d.Counted() {
				qs = append(qs, fmt.Sprintf("%s=%g", d.Dim, d.Quantity))
			}
		}
		rec := []string{
			row.Time.UTC().Format(time.RFC3339),
			sanitizeCSVCell(row.RequestID),
			sanitizeCSVCell(row.User),
			sanitizeCSVCell(row.Key),
			sanitizeCSVCell(row.Capability),
			sanitizeCSVCell(row.Plugin),
			sanitizeCSVCell(row.Status),
			sanitizeCSVCell(row.Error),
			strconv.FormatInt(row.LatencyMS, 10),
			sanitizeCSVCell(strings.Join(qs, " ")),
		}
		cost := row.CostSummary()
		for _, c := range curs {
			if v, ok := cost.Cost[c]; ok || !row.CostPending {
				rec = append(rec, strconv.FormatFloat(v, 'f', -1, 64))
			} else {
				rec = append(rec, "")
			}
		}
		verdict := costVerdict(row)
		rec = append(rec,
			sanitizeCSVCell(row.RequestedModel),
			sanitizeCSVCell(row.UpstreamModel),
			strconv.FormatBool(row.CostPending),
			sanitizeCSVCell(row.Client),
			sanitizeCSVCell(row.ClientVersion),
			sanitizeCSVCell(row.ClientIP),
			sanitizeCSVCell(verdict),
			sanitizeCSVCell(row.Origin),
			sanitizeCSVCell(row.Tested),
		)
		src := requestFunding(row)
		estimate, estimateCurrency := subscriptionEstimateCSV(row, src)
		rec = append(rec, sanitizeCSVCell(src.Mode), sanitizeCSVCell(src.SubscriptionID), sanitizeCSVCell(src.Label), estimate, estimateCurrency, subscriptionIDs(row), sanitizeCSVCell(f.subscription), selectedDeployments(row, f.subscription), strconv.FormatBool(verdict == costEstimated))
		_ = cw.Write(rec)
	}
	cw.Flush()
}

// --- people ---

func (g *Gateway) handlePeople(w http.ResponseWriter, r *http.Request) {
	if w.Header().Get("X-Tollarch-Request-Id") == "" {
		w.Header().Set("X-Tollarch-Request-Id", newID())
	}
	type row struct {
		access.Person
		Admin               bool               `json:"admin"`
		Calls               int                `json:"calls"`
		Spent               map[string]float64 `json:"spent"`
		MonthlyBudget       map[string]float64 `json:"monthly_budget,omitempty"`
		MonthlyBudgetSource map[string]string  `json:"monthly_budget_source,omitempty"`
		// MonthlyBudgetUnknown: see listedPolicy.monthlyBudgets.
		MonthlyBudgetUnknown bool       `json:"monthly_budget_unknown,omitempty"`
		LastSeen             *time.Time `json:"last_seen,omitempty"`
		LastClient           string     `json:"last_client,omitempty"` // of the request at LastSeen
		// LastRefusal links that request for a known or unverifiable limit refusal.
		LastRefusal       *lastRefusal `json:"last_refusal,omitempty"`
		PendingCostRows   int          `json:"pending_cost_rows"`
		EstimatedRequests int          `json:"estimated_requests,omitempty"`
		// Limits lists every limit that applies, the closest to being reached first.
		Limits     []memberLimitRow `json:"limits"`
		LimitState string           `json:"limit_state"`
		// TestCost is what this month's provider tests of the member cost, beside Spent.
		TestCost map[string]float64 `json:"test_cost,omitempty"`
		// Unpriced counts this month's requests that Spent leaves out.
		Unpriced int `json:"unpriced_requests"`
	}
	now := g.router().nowTime()
	month := g.spendMonthAt(r.Context(), now)
	people := g.Access.People()
	users := make([]string, len(people))
	for i, p := range people {
		users[i] = p.User
	}
	last, err := g.Ledger.LastRequests(r.Context(), users)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	months, err := g.memberMonths(r.Context(), people, month, now)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	var out []row
	for _, p := range people {
		own := months[p.User]
		monthlyBudget, monthlyBudgetSource, budgetUnknown := own.policy.monthlyBudgets(p.GroupsUnknown)
		rw := row{
			Person:               p,
			Admin:                p.IsAdmin(),
			Calls:                own.spend.Calls,
			Spent:                own.spend.Spent.Cost(),
			TestCost:             own.spend.Tests.Cost(),
			MonthlyBudget:        monthlyBudget,
			MonthlyBudgetSource:  monthlyBudgetSource,
			MonthlyBudgetUnknown: budgetUnknown,
			PendingCostRows:      own.unknown,
			EstimatedRequests:    own.spend.Estimated,
			Limits:               nonNil(own.limits.rows),
			LimitState:           own.limits.state,
			Unpriced:             own.unknown,
		}
		if request, ok := last[p.User]; ok {
			rw.LastSeen, rw.LastClient, rw.LastRefusal = &request.Time, request.Client, refusedByLimit(request)
		}
		out = append(out, rw)
	}
	resp := map[string]any{"people": nonNil(out), "limits_timezone": month.Zone}
	// month_start is a display hint only for a carried month. Always send
	// its actual boundaries to drill down into the same use in any zone.
	resp["usage_period"] = map[string]time.Time{"from": month.From, "to": month.To}
	month.nameStart(resp)
	// Absent when it could not be read, so the page does not claim that none is set.
	if set, err := g.everyoneLimitSet(r.Context()); err == nil {
		resp["everyone_limit_set"] = set
	}
	// The names of all callers come from one read. Absent when it failed, so the
	// page does not call an account deleted.
	if accounts, err := g.Access.ServiceAccounts(r.Context()); err == nil {
		services := make([]namedID, 0, len(accounts))
		for _, a := range accounts {
			services = append(services, namedID{a.ID, a.Name})
		}
		resp["service_accounts"] = services
	}
	writeJSON(w, 200, resp)
}

func (g *Gateway) handleOffboard(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	p, user := principalFrom(r.Context()), r.PathValue("user")
	if g.PublicDemo != nil && (strings.TrimSpace(user) == "alice" || strings.TrimSpace(user) == "bob") {
		demoRefusal(w, r)
		return
	}
	if user == p.User {
		writeErr(w, hintSelfOffboard)
		return
	}
	actor := g.auditActor(w, r)
	n, accounts, err := g.Access.Offboard(r.Context(), user, access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod})
	if errors.Is(err, access.ErrNotFound) {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"type": "not_found", "message": "no such person"}})
		return
	}
	if errors.Is(err, access.ErrAlreadyOffboarded) { // the state asked for; nothing changed, so nothing is recorded
		writeJSON(w, 200, map[string]any{"user": user, "keys_deleted": 0, "accounts_disconnected": []string{}})
		return
	}
	if err != nil {
		writeAccessStoreError(w, err)
		return
	}
	g.toolCache.Range(func(k, _ any) bool {
		if strings.HasSuffix(k.(string), "|"+user) {
			g.toolCache.Delete(k)
		}
		return true
	})
	writeJSON(w, 200, map[string]any{"user": user, "keys_deleted": n, "accounts_disconnected": nonNil(accounts)})
}

func (g *Gateway) handleRestore(w http.ResponseWriter, r *http.Request) {
	user := r.PathValue("user")
	actor := g.auditActor(w, r)
	restored, err := g.Access.Restore(r.Context(), user, access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod})
	if err != nil {
		writeAccessStoreError(w, err)
		return
	}
	if !restored {
		writeJSON(w, 404, map[string]any{"error": map[string]any{"type": "not_found", "message": "this person is not offboarded"}})
		return
	}
	writeJSON(w, 200, map[string]any{"restored": true})
}

func (g *Gateway) clockUTC() time.Time {
	if g == nil {
		return time.Now().UTC()
	}
	clock := g.router().attemptClock()
	return clock().UTC()
}

type auditActorContext struct {
	requestID  string
	actor      string
	authMethod string
	now        time.Time
}

func (a auditActorContext) eventTime() time.Time {
	if !a.now.IsZero() {
		return a.now.UTC()
	}
	return time.Now().UTC()
}

func (g *Gateway) defaultAuditActor() auditActorContext {
	return auditActorContext{
		requestID:  newID(),
		actor:      "system",
		authMethod: "internal",
		now:        g.clockUTC(),
	}
}

func (g *Gateway) auditActor(w http.ResponseWriter, r *http.Request) auditActorContext {
	reqID := ""
	if w != nil {
		reqID = strings.TrimSpace(w.Header().Get("X-Tollarch-Request-Id"))
	}
	if reqID == "" {
		reqID = newID()
		if w != nil {
			w.Header().Set("X-Tollarch-Request-Id", reqID)
		}
	}
	actor := "system"
	authMethod := "internal"
	if r != nil {
		if p := principalFrom(r.Context()); p != nil && p.User != "" {
			actor = p.User
			authMethod = "session"
		}
		if hasKeyHeader(r) {
			authMethod = "api_key"
		} else if g.Auth != nil && g.Auth.SessionUser(r) != "" {
			authMethod = "oidc_session"
		}
	}
	return auditActorContext{
		requestID:  reqID,
		actor:      actor,
		authMethod: authMethod,
		now:        g.clockUTC(),
	}
}

func buildConnectionAuditEvent(actor auditActorContext, c Connection, prev Connection, create bool, secAction string) access.AuditEvent {
	action := "connection.update"
	if create {
		action = "connection.create"
	} else if secAction != "" {
		action = "connection." + secAction
	}
	summary := fmt.Sprintf("%s %s (rev=%d, deployments=%d, has_secret=%t", action, c.ID, c.Revision, len(c.Deployments), c.sealedSecret != "")
	if c.sealedSecret != "" {
		summary += fmt.Sprintf(", masked_hint=%s, key_version=%s", c.secretMaskedHint, c.secretKeyVersion)
	}
	summary += ")"
	var changes access.AuditChanges
	if !create { // a new account has nothing to compare with
		changes = auditConnection(prev, c)
	}
	return withAuditChanges(access.AuditEvent{
		RequestID:  actor.requestID,
		Actor:      actor.actor,
		AuthMethod: actor.authMethod,
		Action:     action,
		TargetKind: "connection",
		TargetID:   c.ID,
		Summary:    summary,
		CreatedAt:  actor.eventTime(),
	}, c.Name, changes)
}

func buildChannelAuditEvent(actor auditActorContext, c Channel, conn, prev Connection, create bool, secAction string) access.AuditEvent {
	action := "channel.update"
	if create {
		action = "channel.create"
	} else if secAction != "" {
		action = "channel." + secAction
	}
	hasSecret := c.sealedSecret != "" || conn.sealedSecret != ""
	hint := c.secretMaskedHint
	if hint == "" {
		hint = conn.secretMaskedHint
	}
	ver := c.secretKeyVersion
	if ver == "" {
		ver = conn.secretKeyVersion
	}
	summary := fmt.Sprintf("%s %s (connection=%s, rev=%d, model=%s, enabled=%t, has_secret=%t", action, c.ID, c.ConnectionID, c.Revision, c.PublicModel, c.Enabled, hasSecret)
	if hasSecret {
		summary += fmt.Sprintf(", masked_hint=%s, key_version=%s", hint, ver)
	}
	summary += ")"
	changes, name := auditChannel(c.ID, prev, conn)
	if create {
		changes = access.AuditChanges{}
	}
	return withAuditChanges(access.AuditEvent{
		RequestID:  actor.requestID,
		Actor:      actor.actor,
		AuthMethod: actor.authMethod,
		Action:     action,
		TargetKind: "channel",
		TargetID:   c.ID,
		Summary:    summary,
		CreatedAt:  actor.eventTime(),
	}, name, changes)
}

// recordConsoleEvent adds the caller and time to one console audit row.
func (g *Gateway) recordConsoleEvent(w http.ResponseWriter, r *http.Request, ev access.AuditEvent) error {
	if g.Access == nil || g.Access.Store() == nil {
		return nil
	}
	actor := g.auditActor(w, r)
	ev.RequestID, ev.Actor, ev.AuthMethod, ev.CreatedAt = actor.requestID, actor.actor, actor.authMethod, g.clockUTC()
	_, err := g.Access.InsertAuditEvent(r.Context(), ev)
	return err
}

// auditPersonName names a member for the change history. The change is already
// saved, so a failed lookup is logged and the record is written without a name.
func (g *Gateway) auditPersonName(ctx context.Context, user string) string {
	if g.Access == nil || g.Access.Store() == nil {
		return ""
	}
	name, err := g.Access.PrincipalName(ctx, user)
	if err != nil {
		slog.Error("could not read a member name for the change history", "err", err)
	}
	return name
}

// grantTargetName is "" without a member name: the page then finds the member by ID.
func grantTargetName(person, capability string) string {
	if person == "" || capability == "" {
		return person
	}
	return person + " · " + capability
}
