package gateway

import (
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/pricing"
)

// One rule answers "would a member's request fail right now, and for which
// model names". Route state, alerts, the status events, the overview and the
// member catalog read it, so they give the same answer for the same moment.

// reachRoute is one route as routing sees it.
type reachRoute struct {
	ID          string
	Account     string // the account the route belongs to; its own ID when it has none
	Name        string
	Model       string // the public model name members call
	Enabled     bool
	DisabledAt  *time.Time
	everEnabled bool   // see Deployment.EverEnabled
	Problem     string // a configuration problem that stops the route
	mode        pricing.BillingMode
	priority    int32
}

func channelRoutes(rows []Channel) []reachRoute {
	out := make([]reachRoute, 0, len(rows))
	for _, ch := range rows {
		r := reachRoute{ID: ch.ID, Account: ch.ConnectionID, Name: ch.Name, Model: ch.PublicModel, Enabled: ch.Enabled, DisabledAt: cloneTimePtr(ch.DisabledAt), everEnabled: ch.everEnabled, mode: ch.billingPolicy.Mode, priority: ch.Priority}
		if r.Account == "" {
			r.Account = ch.ID
		}
		if ch.Enabled {
			r.Problem = ch.configurationProblem()
		}
		out = append(out, r)
	}
	return out
}

// routesDisabledSince is when every route in the set became off. Routes that
// were ever on decide it: the latest recorded disable time counts, and a legacy
// route without a time was already off before the recorded ones. A set whose
// routes were all created off has been off since its oldest recorded route.
// A route still on, or an all-off set with no usable time, has no answer.
func routesDisabledSince(routes []reachRoute) *time.Time {
	var latest time.Time
	anyEver, haveKnown := false, false
	for _, r := range routes {
		if r.Enabled {
			return nil
		}
		if !r.everEnabled {
			continue
		}
		anyEver = true
		if r.DisabledAt != nil && !r.DisabledAt.IsZero() && (!haveKnown || r.DisabledAt.After(latest)) {
			latest, haveKnown = *r.DisabledAt, true
		}
	}
	if anyEver {
		if !haveKnown {
			return nil
		}
		at := latest
		return &at
	}
	var earliest time.Time
	for _, r := range routes {
		if r.DisabledAt == nil || r.DisabledAt.IsZero() {
			return nil
		}
		if earliest.IsZero() || r.DisabledAt.Before(earliest) {
			earliest = *r.DisabledAt
		}
	}
	if earliest.IsZero() {
		return nil
	}
	at := earliest
	return &at
}

type routeReach struct {
	routes    []reachRoute
	health    map[string]DeploymentHealth
	slots     []modelSlot
	permitted func(id, asked string) bool // optional account approval check for administrative alerts
	plans     []Channel                   // only the fields meteredStandby needs, including disabled subscriptions
	pausedBy  map[string]string           // account to the deployment whose credential was rejected
}

func newRouteReach(routes []reachRoute, health map[string]DeploymentHealth, slots []modelSlot) *routeReach {
	r := &routeReach{routes: routes, health: health, slots: slots, pausedBy: map[string]string{}}
	for _, x := range routes {
		if x.mode == pricing.BillingSubscriptionQuota {
			r.plans = append(r.plans, x.billingRoute())
		}
		if h, ok := health[x.ID]; ok && x.Enabled && h.State == HealthCredentialPaused {
			// Concurrent failures can leave several routes paused. The
			// latest rejection determines the account's remaining wait.
			prev := r.pausedBy[x.Account]
			if prev == "" || h.CooldownUntil.After(health[prev].CooldownUntil) {
				r.pausedBy[x.Account] = x.ID
			}
		}
	}
	return r
}

// Restrict the routes a caller can see while retaining account-wide pauses.
// A provider can reject the same key on another, invisible model.
func (r *routeReach) restrictedTo(rows []Channel) *routeReach {
	copy := *r
	copy.routes = channelRoutes(rows)
	return &copy
}

// state is what routing does with the route now: "ready" when it takes the
// next request, else "disabled", the configuration problem, "cooldown", or
// "failed" with reason credential_paused. It matches isSelectableLocked: a
// cooldown or a pause skips the route until it ends, and a half-open route
// takes the next request as its probe. One rejected key stops every route on
// its account, since they all send it.
func (r *routeReach) state(x reachRoute) (state, reason string) {
	h, tracked := r.health[x.ID]
	switch {
	case !x.Enabled:
		return "disabled", ""
	case x.Problem != "":
		return x.Problem, ""
	case tracked && h.State == HealthCooldown:
		return "cooldown", h.Reason
	case tracked && h.State == HealthCredentialPaused, r.pausedBy[x.Account] != "":
		return "failed", "credential_paused"
	}
	return "ready", ""
}

func (r *routeReach) serves(x reachRoute) bool {
	state, _ := r.state(x)
	// A half-open route takes one probe. Other requests must still fall back.
	return state == "ready" && !r.health[x.ID].HalfOpenInFlight
}

func (x reachRoute) billingRoute() Channel {
	return Channel{PublicModel: x.Model, Priority: x.priority, billingPolicy: pricing.AccountBillingPolicy{Mode: x.mode}}
}

// Match channelCandidates. An unavailable route can be skipped but an
// approval refusal must not grant access through another model.
func (r *routeReach) eligible(x reachRoute, asked string, previous []string) (candidate, withheld bool) {
	if !x.Enabled || x.Problem != "" || len(r.plans) > 0 && meteredStandby(r.plans, x.billingRoute(), previous) {
		return false, false
	}
	if r.permitted != nil && !r.permitted(x.ID, asked) {
		return false, true
	}
	return true, false
}

func (r *routeReach) canAnswer(x reachRoute) bool {
	if !r.serves(x) {
		return false
	}
	ok, _ := r.eligible(x, x.Model, nil)
	return ok
}

// modelServed reports whether a direct call to the model reaches a route now.
func (r *routeReach) modelServed(model string) bool {
	return slices.ContainsFunc(r.routes, func(x reachRoute) bool { return x.Model == model && r.canAnswer(x) })
}

// Before dispatch a fixed name can skip a target with no candidates.
// Once dispatch begins, only a health skip permits another fallback.
// A failed candidate lookup ends dispatch even if a later model is ready.
func (r *routeReach) servedBy(slot modelSlot) string {
	started := false
	for _, m := range append([]string{slot.PrimaryModel}, slot.FallbackModels...) {
		previous := priorTargets(slot, m)
		found, withheld := false, false
		for _, x := range r.routes {
			if x.Model != m {
				continue
			}
			ok, denied := r.eligible(x, slot.Name, previous)
			if !ok {
				withheld = withheld || denied
				continue
			}
			found = true
			if r.serves(x) {
				return m
			}
		}
		if !found && (started || withheld) {
			return ""
		}
		started = started || found
	}
	return ""
}

type fixedNameReach struct {
	Name     string `json:"name"`
	ServedBy string `json:"served_by,omitempty"` // empty when requests through the name fail
}

// impact says which member requests fail while the model has no route. Direct
// calls to the model fail; a fixed name that would use the model reports the
// backup model that answers instead, or fails too.
func (r *routeReach) impact(model string) (directFails bool, fixed []fixedNameReach) {
	fixed = []fixedNameReach{}
	directFails = !r.modelServed(model)
	for _, slot := range r.slots {
		if !slices.Contains(slot.FallbackModels, model) && slot.PrimaryModel != model {
			continue
		}
		if by := r.servedBy(slot); by != slot.PrimaryModel && (slot.PrimaryModel == model || directFails || by == "") {
			fixed = append(fixed, fixedNameReach{slot.Name, by})
		}
	}
	return directFails, fixed
}

// membersAffected is true when a member's request fails now.
func membersAffected(directFails bool, fixed []fixedNameReach) bool {
	return directFails || slices.ContainsFunc(fixed, func(f fixedNameReach) bool { return f.ServedBy == "" })
}

// A route can leave a model or an account without being switched off. For
// example, a change of address can move the last enabled route elsewhere.
// At the routing write, record transitions of the sets that still exist.
// Route timestamps themselves stay with their routes.
func trackDisabledSets(before, after []Connection, now time.Time) {
	enabled := func(c Connection) map[string]bool {
		sets := make(map[string]bool)
		for _, d := range c.Deployments {
			if d.archivedAt != nil {
				continue
			}
			sets[""] = sets[""] || d.Enabled
			sets[d.PublicModel] = sets[d.PublicModel] || d.Enabled
		}
		return sets
	}
	prior := make(map[string]Connection, len(before))
	previouslyOn := make(map[string]bool)
	for _, c := range before {
		prior[c.ID] = c
		for _, d := range c.Deployments {
			previouslyOn[d.ID] = d.Enabled
		}
	}
	for i, c := range after {
		old := prior[c.ID]
		was := enabled(old)
		// An ordinary switch has already stamped the route. Use that same
		// instant for all affected sets, including when archiving the last
		// live route. A route that merely moved retains
		// its own older timestamp and cannot date the set transition.
		stopped := make(map[string]time.Time)
		for _, d := range c.Deployments {
			if d.Enabled || d.DisabledAt == nil {
				continue
			}
			if on, existed := previouslyOn[d.ID]; existed && !on {
				continue
			}
			for _, key := range []string{"", d.PublicModel} {
				if d.DisabledAt.After(stopped[key]) {
					stopped[key] = *d.DisabledAt
				}
			}
		}
		var times map[string]time.Time
		for key, on := range enabled(c) {
			if on {
				continue
			}
			at, known := old.disabledSince[key]
			if prev, exists := was[key]; !exists || prev {
				at, known = now, true
				if stamp, ok := stopped[key]; ok {
					at = stamp
				}
			}
			if known {
				if times == nil {
					times = make(map[string]time.Time)
				}
				times[key] = at
			}
		}
		after[i].disabledSince = times
	}
}
