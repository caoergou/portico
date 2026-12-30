package gateway

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

type slotCaller struct {
	Name     string `json:"name"`
	Service  bool   `json:"service"`
	Client   string `json:"client"`
	Requests int    `json:"requests"`
	Raw      string `json:"raw,omitempty"`
}

type slotTraffic struct {
	Members     int          `json:"members"`
	Services    int          `json:"services"`
	Callers     []slotCaller `json:"callers"`
	Failures    int          `json:"failures"`
	LastFailure string       `json:"last_failure,omitempty"`

	slot modelSlot
	keys []meter.Row // only the fields needed to recheck one use of each key

	protocols                          []string
	toolProtocols, streamProtocols     map[string]bool
	tools, stream, bound, specialTools bool
	restricted, unknown                bool
	maxInput                           int64
	inputUnknown                       bool
	active                             int64
	successes                          map[string]uint64
}

func (t *slotTraffic) observe(a meter.Attempt) {
	client := a.ClientProtocol
	if !publicFormat(client) {
		t.unknown = true
	} else if !slices.Contains(t.protocols, client) {
		t.protocols = append(t.protocols, client)
	}
	if a.Stream == nil {
		t.unknown = true
	} else if *a.Stream {
		t.stream, t.streamProtocols[client] = true, true
	}
	if n := a.SlotNeeds; n == nil {
		t.unknown = true
	} else {
		if n.Tools {
			t.tools, t.toolProtocols[client] = true, true
			t.specialTools = t.specialTools || n.Hosted || a.Stream != nil && *a.Stream
		}
		t.bound = t.bound || n.Bound
		t.restricted = t.restricted || n.Restricted
	}
	// Normalized input excludes both cache reads and writes. A retry is
	// another attempt on the same prompt, never an additional context.
	var input int64
	seen := map[string]bool{}
	for _, d := range a.Dims {
		switch d.Dim {
		case "input_tokens", "cache_read_tokens", "cache_write_tokens":
			if seen[d.Dim] || d.Quantity < 0 || d.Quantity > 1<<53-1 || float64(int64(d.Quantity)) != d.Quantity {
				t.inputUnknown = true
				return
			}
			input += int64(d.Quantity)
			seen[d.Dim] = true
		}
	}
	if seen["input_tokens"] {
		t.maxInput = max(t.maxInput, input)
	} else if a.Status == "ok" {
		t.inputUnknown = true
	}
}

// slotCallers keeps one counter per caller, never a copy of the request
// history. Requirements follow the exact fixed name across target changes.
// Only failures at the current revision belong to the latest change.
func (g *Gateway) slotCallers(ctx context.Context, slot modelSlot, rows []Channel) (slotTraffic, error) {
	if g.Ledger == nil || g.Ledger.WriteError() != nil {
		return slotTraffic{}, errLedgerUnavailable
	}
	t := slotTraffic{slot: slot, Callers: []slotCaller{}, successes: map[string]uint64{},
		toolProtocols: map[string]bool{}, streamProtocols: map[string]bool{}}
	type key struct {
		callerKey
		id string
	}
	type use struct {
		key
		client, raw string
	}
	counts, people := map[use]int{}, map[callerKey]bool{}
	sources := map[key]meter.Row{}
	targets := map[string]bool{slot.PrimaryModel: true}
	for _, m := range slot.FallbackModels {
		targets[m] = true
	}
	routes := map[string]*Channel{}
	for i := range rows {
		routes[rows[i].ID] = &rows[i]
	}
	var lastFailure time.Time
	lastSeen := map[string]time.Time{}
	now := g.shownTime()
	filter := meter.UsageFilter{From: now.Add(-30 * 24 * time.Hour), To: now.Add(time.Nanosecond), Capability: "model:managed/", Evidence: true}
	err := g.Ledger.EachOutline(ctx, filter, func(_ meter.RowRef, r meter.Row) {
		model, managed := strings.CutPrefix(r.Capability, "model:managed/")
		outcome := auditOutcome(r.Status)
		if !managed || r.Time.Before(filter.From) || r.Time.After(now) ||
			r.Origin == meter.OriginTest || r.Origin == meter.OriginTrial || slices.ContainsFunc(r.Attempts, func(a meter.Attempt) bool { return a.Test }) {
			return
		}
		fixed := r.RequestedModel == slot.Name && r.SlotRevision > 0
		if !fixed && r.SlotRevision != 0 {
			return
		}
		if fixed && r.SlotRevision == slot.Revision && outcome != "ok" && outcome != "pending" {
			t.Failures++
			if !r.Time.Before(lastFailure) {
				t.LastFailure, lastFailure = r.RequestID, r.Time
			}
		}
		if r.Status == "denied" {
			return
		}
		called, raw := false, ""
		if outcome == "pending" {
			if !fixed {
				return
			}
			// A remote replica may be running a tool or continuing a session.
			// Only a local, ordinary text call has a known protocol and shape.
			if protocol := g.slots.plainProtocol(r.RequestID); protocol != "" {
				t.active++
				if !slices.Contains(t.protocols, protocol) {
					t.protocols = append(t.protocols, protocol)
				}
				t.inputUnknown = true
			}
			called = true
		}
		for _, a := range r.Attempts {
			c := routes[a.DeploymentID]
			provider := a.SupplierID
			if c != nil && provider == "" {
				provider = c.providerID
			}
			// A successful call to a previous binding may prove it is still
			// usable. A newer failed call or a changed route invalidates it.
			if c != nil && a.Revision > 0 && a.Revision == c.Revision && a.ConnectionID == c.ConnectionID &&
				a.UpstreamModel == c.UpstreamModel && !r.Time.Before(lastSeen[c.ID]) {
				lastSeen[c.ID] = r.Time
				if a.Status == "ok" && outcome == "ok" {
					t.successes[c.ID] = c.Revision
				} else {
					delete(t.successes, c.ID)
				}
			}
			if fixed {
				t.observe(a)
				called = true
			} else if targets[model] && (r.RequestedModel == model || r.RequestedModel == "managed/"+model ||
				provider != "" && r.RequestedModel == provider+"/"+model) {
				raw, called = r.RequestedModel, true
			}
		}
		if !called {
			if fixed && outcome == "ok" {
				t.unknown = true
			}
			return
		}
		person := callerKey{r.User, usagePrincipalKind(r.PrincipalKind, r.User)}
		k := key{person, r.KeyID}
		counts[use{k, recognizedClient(r.Client), raw}]++
		if fixed {
			people[person] = true
			if !r.Time.Before(sources[k].Time) {
				sources[k] = meter.Row{RequestID: r.RequestID, Time: r.Time, User: r.User, KeyID: r.KeyID, PrincipalKind: r.PrincipalKind}
			}
		}
	})
	if err != nil {
		return slotTraffic{}, err
	}
	slices.Sort(t.protocols)
	for person := range people {
		if person.kind == access.PrincipalKindService {
			t.Services++
		} else {
			t.Members++
		}
	}
	for _, source := range sources {
		t.keys = append(t.keys, source)
	}
	slices.SortFunc(t.keys, func(a, b meter.Row) int {
		return cmp.Or(strings.Compare(a.User, b.User), strings.Compare(a.KeyID, b.KeyID))
	})
	if err := g.Ledger.AddSources(ctx, t.keys); err != nil {
		return slotTraffic{}, err
	}
	names := map[string]string{}
	members, err := g.Access.PeopleNames(ctx)
	if err != nil {
		return slotTraffic{}, err
	}
	for _, p := range members {
		names[p.User] = p.Name
	}
	accounts := g.callerAccounts(ctx)
	for k, n := range counts {
		caller := slotCaller{Name: cmp.Or(names[k.user], k.user), Client: k.client, Requests: n, Raw: k.raw}
		if a := accounts(&k.kind, k.user); a != nil {
			caller.Name, caller.Service = a.Name, true
		}
		t.Callers = append(t.Callers, caller)
	}
	slices.SortFunc(t.Callers, func(a, b slotCaller) int {
		if a.Service != b.Service {
			if a.Service {
				return 1
			}
			return -1
		}
		return cmp.Or(strings.Compare(a.Raw, b.Raw), strings.Compare(a.Name, b.Name), strings.Compare(a.Client, b.Client), cmp.Compare(b.Requests, a.Requests))
	})
	return t, nil
}

// Recheck the keys that actually called the fixed name. An administrator's
// permissions cannot answer this question. No attempt or hold is created.
func (g *Gateway) slotCallerAccess(ctx context.Context, traffic slotTraffic, rows []Channel, target string, earlier ...string) (string, error) {
	if len(traffic.keys) == 0 {
		return "unknown", nil
	}
	result := "verified"
	if traffic.restricted || traffic.unknown {
		// We retain that a request narrowed its providers, never its choices.
		result = "unknown"
	}
	// A route excluded from this review may still have paused the key
	// used by an eligible route on the same account.
	all := g.channels.snapshot()
	reach := newRouteReach(channelRoutes(all), g.routerHealth(all, true), nil).restrictedTo(rows)
	var usable []Channel
	policy := g.CompliancePolicy()
	for i, c := range rows {
		if c.PublicModel != target || !reach.serves(reach.routes[i]) || reach.health[c.ID].HalfOpenInFlight || g.slotRouteRetired(c) {
			continue
		}
		if allowed, err := g.filterCompliantCandidates([]candidate{c.candidate("managed/" + target)}, policy); err == nil && len(allowed) > 0 {
			usable = append(usable, c)
		}
	}
	if len(usable) == 0 {
		return "incompatible", nil
	}
	previous := []string{traffic.slot.PrimaryModel}
	if i := len(earlier); i > 0 && i <= len(traffic.slot.FallbackModels) {
		previous = append(previous, traffic.slot.FallbackModels[i-1])
	}
	live := make(map[string]bool, len(previous))
	for _, row := range rows {
		live[row.PublicModel] = true
	}
	for _, key := range traffic.keys {
		var p *access.Principal
		var err error
		if usagePrincipalKind(key.PrincipalKind, key.User) == access.PrincipalKindService {
			p, err = g.Access.RecordedServiceKeyPrincipal(ctx, key.User, key.KeyID, key.ClientIP)
		} else {
			p, err = g.Access.RecordedKeyPrincipal(key.User, key.KeyID, key.ClientIP)
		}
		if errors.Is(err, access.ErrUnauthenticated) {
			result = "unknown"
			continue
		}
		if err != nil {
			return "", err
		}
		allowed := func(target string) bool {
			return g.entitledForModel(p, target, traffic.slot.Name)
		}
		if !access.ReachesSlotTarget(earlier, allowed) {
			continue
		}
		wasAllowed := func(from string) bool {
			capability := "model:managed/" + from
			if live[from] {
				return allowed(capability)
			}
			// A retirement clears base grants, which the policy review
			// compares with its snapshot. Key scope still applies.
			return p.AllowsModel(capability) || p.AllowsModel(traffic.slot.Name)
		}
		old, next := "managed/"+traffic.slot.PrimaryModel, "managed/"+target
		if !allowed(next) {
			// The caller stops at the same standby in both chains.
			// The primary still has to work for each recorded caller.
			if len(previous) == 2 && !wasAllowed(previous[1]) {
				continue
			}
			return "incompatible", nil
		}
		for _, from := range previous {
			if !wasAllowed(from) || !g.Access.KeepsDailyQuotas(p, "model:managed/"+from, "model:"+next) {
				return "incompatible", nil
			}
		}
		var limits callLimits
		var wasExempt, exempt bool
		err = g.withCallLimits(ctx, p, func(tx access.QuotaTx, current callLimits) error {
			if tx == nil {
				return errLedgerUnavailable
			}
			limits = current
			var err error
			if wasExempt, _, err = readModelQuotaExemption(ctx, tx, old); err != nil {
				return err
			}
			exempt, _, err = readModelQuotaExemption(ctx, tx, next)
			return err
		})
		if err != nil {
			return "", err
		}
		if exempt && !wasExempt || !exempt && !slices.ContainsFunc(usable, func(c Channel) bool { return g.nativePriceAllowed(c, limits, p) }) {
			return "incompatible", nil
		}
	}
	return result, nil
}
