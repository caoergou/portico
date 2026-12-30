package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"

	"time"

	"github.com/caoergou/tollarch/internal/access"
)

type slotReviewRoute struct {
	ID      string           `json:"id"`
	Name    string           `json:"name"`
	Ready   bool             `json:"ready"`
	Context int              `json:"context"`
	Price   *adminModelPrice `json:"price,omitempty"`
}

type slotReviewTarget struct {
	Model  string            `json:"model"`
	Groups []string          `json:"groups"`
	Ready  bool              `json:"ready"`
	Exempt bool              `json:"exempt"`
	Routes []slotReviewRoute `json:"routes"`
}

type slotReview struct {
	Name     string             `json:"name"`
	Revision int64              `json:"revision"`
	Current  []slotReviewTarget `json:"current"`
	Proposed []slotReviewTarget `json:"proposed"`
	Traffic  slotTraffic        `json:"traffic"`
	MaxInput int64              `json:"max_input"`
	Checks   map[string]string  `json:"checks"`
	Allowed  bool               `json:"allowed"`
	Reasons  []string           `json:"reasons"`
	Token    string             `json:"token"`
	sequence int64
	activity slotActivity
	usage    access.SlotUsageGuard
}

// Confirmation covers the unknowns in this exact review. A repeated
// name cannot substitute for an omitted one or authorize a failed check.
func (r *slotReview) confirms(token string, names []string) bool {
	if !r.Allowed || token != r.Token {
		return false
	}
	var unknown []string
	for key, verdict := range r.Checks {
		if verdict == "unknown" {
			unknown = append(unknown, key)
		}
	}
	slices.Sort(names)
	slices.Sort(unknown)
	return slices.Equal(names, unknown)
}

func (r *slotReview) block(reason string) {
	if !slices.Contains(r.Reasons, reason) {
		r.Reasons = append(r.Reasons, reason)
	}
}

func (r *slotReview) check(feature, verdict string) {
	// A working deployment cannot cover up a failing peer that can receive
	// the same request. Never infer tool support from an ordinary text call.
	prior := r.Checks[feature]
	if prior != "incompatible" && (prior != "unknown" || verdict == "incompatible") {
		r.Checks[feature] = verdict
	}
}

func (g *Gateway) slotRouteEvidence(r *slotReview, c Channel, limit int) {
	t := r.Traffic
	if t.maxInput > 0 {
		switch {
		case limit == 0:
			r.check("context", "unknown")
		case int64(limit) < t.maxInput:
			r.check("context", "incompatible")
		default:
			r.check("context", "verified")
		}
	}
	if t.inputUnknown {
		r.check("context", "unknown")
	}
	supported := modelClientProtocols(c.Protocol, true)
	for _, proto := range t.protocols {
		if !slices.Contains(supported, proto) {
			r.block("protocol")
		}
	}
	if !t.tools && !t.stream {
		return
	}
	probes := g.featureProbeResults(c)
	check := func(name, feature, detail string, protocols map[string]bool) {
		for protocol := range protocols {
			verdict := "unknown"
			for _, p := range probes {
				if !p.Current || p.Protocol != protocol || p.Feature != feature {
					continue
				}
				// A failed exchange or an empty stream proves nothing about
				// the feature. A valid tool response can show a mismatch.
				switch {
				case p.Status == "passed" && p.Detail == detail:
					verdict = "verified"
				case p.Status == "unsupported" || p.Status == "failed" && feature == "tool_call" &&
					(p.Detail == "no_tool_call" || p.Detail == "tool_result_mismatch"):
					verdict = "incompatible"
				}
				break
			}
			r.check(name, verdict)
		}
	}
	check("tools", "tool_call", "tool_roundtrip_ok", t.toolProtocols)
	check("streaming", "streaming", "stream_completed", t.streamProtocols)
	// Independent text-stream and local function checks do not exercise
	// provider-executed tools or streamed tool calls.
	if t.specialTools {
		r.check("tools", "unknown")
	}
}

func (g *Gateway) slotRouteRetired(c Channel) bool {
	expired := func(value string) bool {
		if value == "" {
			return false
		}
		end, err := time.Parse(time.RFC3339, value)
		if err != nil {
			end, err = time.Parse(time.DateOnly, value)
		}
		return err == nil && !g.shownTime().Before(end)
	}
	if m := g.resolveDisplayCatalogModel([]Channel{c}, c.PublicModel); m != nil && (m.Retired || m.Status == "retired" || expired(m.SunsetDate)) {
		return true
	}
	if c.ConnectionID == "" {
		return false
	}
	conn, ok := g.findConnection(c.ConnectionID)
	if !ok || conn.SyncState == nil || conn.listedModels() == nil {
		return false
	}
	for _, m := range conn.SyncState.Upstream {
		if m.ID != c.UpstreamModel {
			continue
		}
		if m.Status == "retired" {
			return true
		}
		return expired(m.OfflineAt)
	}
	return false
}

func slotTargets(s modelSlot) []string { return append([]string{s.PrimaryModel}, s.FallbackModels...) }

// reviewSlot never dials a provider, reserves money or alters configuration.
// Snapshot reads are outside slots.mu; channel publication locks channels first.
func (g *Gateway) reviewSlot(ctx context.Context, repo access.ConfigRepository, old, next modelSlot, rollback bool) (slotReview, error) {
	var r slotReview
	wm, err := repo.ConfigRevisionWatermark(ctx)
	if err != nil {
		return r, err
	}
	rows := g.channels.snapshot()
	if !validSlotTargets(next, func(name string) bool {
		return rollback || slices.ContainsFunc(rows, func(c Channel) bool { return c.PublicModel == name })
	}) {
		return r, errBadRequest
	}
	if old.Name != next.Name || old.Revision != next.Revision || old.Revision == 0 {
		return r, access.ErrSlotConflict
	}
	usage, err := g.Access.SlotUsageSnapshot(ctx, old.Name, g.shownTime().Add(-30*24*time.Hour))
	if err != nil {
		return r, err
	}
	activity := g.slots.activityFor(old.Name)
	t, err := g.slotCallers(ctx, old, rows)
	if err != nil {
		return r, err
	}
	r = slotReview{usage: usage, activity: activity, Name: old.Name, Revision: old.Revision, Traffic: t, MaxInput: t.maxInput, Reasons: []string{}, sequence: wm.Sequence,
		Checks: map[string]string{"tools": "unused", "streaming": "unused", "context": "unused", "continuation": "unused", "access": "unused"}}
	if activity.pending > 0 || usage.Pending != t.active {
		r.block("pending")
	}
	if t.unknown {
		for k := range r.Checks {
			r.Checks[k] = "unknown"
		}
	}
	if t.bound && !slices.Equal(slotTargets(old), slotTargets(next)) {
		// The history flag does not identify a still-active pin. A client
		// presenting a pin for a removed route will get invalid_session_pin.
		r.check("continuation", "unknown")
	}
	names := map[string]bool{}
	for _, name := range append(slotTargets(old), slotTargets(next)...) {
		names[name] = true
	}
	exempt, unread := g.exemptModels(ctx, names)
	if len(unread) > 0 {
		return r, errLedgerUnavailable
	}
	grants, err := g.Access.GroupReach()
	if err != nil {
		return r, err
	}
	groups := g.Access.GroupListOf(nil)
	reach := newRouteReach(channelRoutes(rows), g.routerHealth(rows, true), nil)
	targets := map[string]slotReviewTarget{}
	for name := range names {
		target := slotReviewTarget{Model: name, Groups: []string{}, Routes: []slotReviewRoute{}, Exempt: exempt[name]}
		for _, group := range groups {
			if grants.Allows(group.Name, "model:managed/"+name) {
				target.Groups = append(target.Groups, group.Name)
			}
		}
		slices.Sort(target.Groups)
		for i, c := range rows {
			if c.PublicModel != name {
				continue
			}
			d := g.describeChannelDestination(c)
			limit := g.routeMaxInput(c.candidate("managed/"+name), d)
			ready := reach.serves(reach.routes[i]) && !reach.health[c.ID].HalfOpenInFlight && !g.slotRouteRetired(c)
			target.Ready = target.Ready || ready
			target.Routes = append(target.Routes, slotReviewRoute{ID: c.ID, Name: c.Name, Ready: ready, Context: limit, Price: g.resolveAdminModelPrice(c, d.CatalogID)})
		}
		targets[name] = target
	}
	// Current approvals and administrative stops apply to the saved name.
	// A proposed revision has its own spending checks below, even when the
	// same public model appears in both lists.
	available := g.routeAvailability(ctx, rows)
	for _, name := range slotTargets(old) {
		current := targets[name]
		current.Routes = slices.Clone(current.Routes)
		current.Ready = false
		for i, route := range current.Routes {
			ready := route.Ready && available(route.ID, old.Name)
			current.Routes[i].Ready = ready
			current.Ready = current.Ready || ready
		}
		r.Current = append(r.Current, current)
	}
	prior, err := g.previousSlotGroups(ctx, r.Current[0])
	if err != nil {
		return r, err
	}
	excluded, err := excludedSlotRoutes(ctx, repo, next, rows)
	if err != nil {
		return r, err
	}
	eligible := rows
	if len(excluded) != 0 {
		eligible = slices.DeleteFunc(slices.Clone(rows), func(c Channel) bool { return excluded[c.ID] })
	}
	var earlier []string
	for i, name := range slotTargets(next) {
		target := targets[name]
		if !target.Ready {
			r.block("unavailable")
		}
		if len(excluded) != 0 && len(target.Routes) != 0 {
			target.Routes = slices.Clone(target.Routes)
			anyEligible, anyReady := false, false
			for j, route := range target.Routes {
				if excluded[route.ID] {
					target.Routes[j].Ready = false
					continue
				}
				anyEligible = true
				anyReady = anyReady || route.Ready
			}
			// A disabled subscription still needs approval after recovery.
			if !anyEligible || target.Ready && !anyReady {
				r.block("subscription")
				r.check("access", "incompatible")
			}
			target.Ready = anyReady
		}
		r.Proposed = append(r.Proposed, target)
		// Every target must respect the original primary's billing rules.
		// A standby can have stricter limits and different grants of its own.
		if err := g.reviewSlotPolicy(ctx, &r, r.Current[0], prior, target, i == 0, earlier); err != nil {
			return r, err
		}
		if i > 0 && i < len(r.Current) && r.Current[i].Model != name {
			standby := r.Current[i]
			grants, err := g.previousSlotGroups(ctx, standby)
			if err != nil {
				return r, err
			}
			if err := g.reviewSlotPolicy(ctx, &r, standby, grants, target, true, earlier); err != nil {
				return r, err
			}
		}
		verdict, err := g.slotCallerAccess(ctx, t, eligible, name, earlier...)
		if err != nil {
			return r, err
		}
		r.check("access", verdict)
		earlier = append(earlier, "model:managed/"+name)
		evidence := false
		for _, c := range eligible {
			if c.PublicModel != name || !c.Enabled {
				continue
			}
			// A temporarily cooling route can be picked again without a config edit.
			if g.slotRouteRetired(c) {
				// A working peer cannot keep an enabled, retired route out of
				// selection. A failed first call may not be safe to retry.
				r.block("unavailable")
			}
			limit := g.routeMaxInput(c.candidate("managed/"+name), g.describeChannelDestination(c))
			if t.active > 0 && limit > 0 {
				r.block("pending")
			}
			g.slotRouteEvidence(&r, c, limit)
			if t.successes[c.ID] == c.Revision && c.Revision > 0 && slices.ContainsFunc(target.Routes, func(rt slotReviewRoute) bool { return rt.ID == c.ID && rt.Ready }) {
				evidence = true
			}
		}
		if rollback && i == 0 && !evidence {
			r.block("rollback_unverified")
		}
	}
	if rollback {
		history, err := g.Access.PreviousSlotBindings(ctx, []modelSlot{old})
		if err != nil {
			return r, err
		}
		if prior, ok := history[old.Name]; !ok || !slices.Equal(slotTargets(prior), slotTargets(next)) {
			r.block("rollback_unverified")
		}
	}
	for _, k := range []string{"tools", "streaming", "context", "access"} {
		if k == "access" && slices.Contains(r.Reasons, "subscription") {
			continue // use the specific funding explanation
		}
		if r.Checks[k] == "incompatible" {
			r.block(k)
		}
	}
	after, err := repo.ConfigRevisionWatermark(ctx)
	if err != nil {
		return r, err
	}
	if after != wm {
		return r, access.ErrSlotConflict
	}
	r.Allowed = len(r.Reasons) == 0
	// Bind the exact order, config revisions, verdicts and affected callers.
	// Calls continuing during the review must not invalidate an unchanged plan.
	snapshot := r
	snapshot.Traffic.Failures, snapshot.Traffic.LastFailure = 0, ""
	snapshot.Traffic.Callers = slices.Clone(t.Callers)
	for i := range snapshot.Traffic.Callers {
		snapshot.Traffic.Callers[i].Requests = 0
	}
	data, err := json.Marshal(struct {
		Review   slotReview
		Sequence int64
		Rollback bool
	}{snapshot, wm.Sequence, rollback})
	if err != nil {
		return r, err
	}
	digest := sha256.Sum256(data)
	r.Token = hex.EncodeToString(digest[:])
	return r, nil
}
