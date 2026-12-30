package gateway

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
)

// The preview is computed from persisted connections, including disabled
// routes. A search or a pool filter must never narrow a stop.
type controlledPlan struct {
	accepted             string // routing boundary before applying health and manual stops
	boundary             string
	allowances           []string
	id, subject, project string
	ready                bool
}
type controlModel struct {
	approvals   []controlledPlan
	plans       []controlledPlan
	independent []string
}

func (g *Gateway) controlInventory(ctx context.Context, reviewed map[string]bool, limits *capacityReader) (map[string]*controlModel, error) {
	rows, err := g.configRepo().ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	type source struct {
		c       Channel
		consent access.SubscriptionConsent
		plan    bool
	}
	var sources []source
	var channels []Channel
	result := map[string]*controlModel{}
	for _, record := range rows {
		if record.ArchivedAt != nil && reviewed == nil {
			continue
		}
		conn := persistedConnection(record, laterValues{})
		var consent access.SubscriptionConsent
		if conn.onSubscription() {
			consent, err = access.ReadSubscriptionConsent(ctx, g.configRepo(), conn.ID, conn.subscriptionPlan())
			if err != nil {
				return nil, err
			}
		}
		// A dormant deployment may become eligible again without an approval
		// edit. The original reviewed scope still reserves its routing policy.
		if reviewed != nil && consent.Active() {
			for _, target := range consent.Scope {
				m := result[target.Model]
				if m == nil {
					m = &controlModel{}
					result[target.Model] = m
				}
				approved := Channel{ConnectionID: conn.ID, BaseURL: target.Endpoint, UpstreamModel: target.Upstream}
				m.approvals = append(m.approvals, planForReview(approved, consent))
			}
		}
		if record.ArchivedAt != nil {
			continue
		}
		for _, d := range conn.Deployments {
			if d.archivedAt != nil || d.PublicModel == "" {
				continue
			}
			ch, err := conn.channel(d)
			if err != nil {
				return nil, err
			}
			sources = append(sources, source{ch, consent, conn.onSubscription()})
			channels = append(channels, ch)
			if conn.onSubscription() && result[ch.PublicModel] == nil {
				result[ch.PublicModel] = &controlModel{}
			}
		}
	}
	for _, src := range sources {
		ch, a := src.c, src.consent
		m := result[ch.PublicModel]
		if m == nil {
			continue
		}
		live := ch.routable() && g.router().selectableFrom(g, ch.candidate("managed/"+ch.PublicModel), channels)
		if !src.plan {
			if live && !meteredStandby(channels, ch, nil) {
				ok, err := g.paidEntry(ch, ch.PublicModel)
				if err != nil {
					return nil, err
				}
				if ok {
					m.independent = append(m.independent, ch.ConnectionID)
				}
			}
			continue
		}
		p := planForReview(ch, a)
		eligible, checked := reviewed[ch.ID]
		if !checked && ch.routable() {
			eligible = g.approvedRoute(a, ch, ch.PublicModel)
		}
		if ch.routable() && !restrictedEndpoint(ch) && eligible && !limits.capacity(a, ch.UpstreamModel).blocked {
			p.accepted = subscriptionRouteFor(ch, a).boundary
			p.ready = live
		}
		m.plans = append(m.plans, p)
	}
	for _, m := range result {
		slices.Sort(m.independent)
		m.independent = slices.Compact(m.independent)
	}
	return result, nil
}

// Evaluate the same approved combination as dispatch, before cooling
// routes are removed. A pause can change which approvals coexist.
func (m *controlModel) conflicts(name string, stops subscriptionStops) bool {
	var boundary routingBoundary
	for _, p := range m.plans {
		if p.accepted != "" && !stops.applies(name, p) {
			boundary = boundary.with(p.accepted)
		}
	}
	return boundary.conflict
}

func (s subscriptionStops) applies(name string, p controlledPlan) bool {
	return s.Models[name] || s.owner(p.id, p.subject) != ""
}

func (g *Gateway) subscriptionControls(ctx context.Context, s subscriptionStops, stamp access.ConfigRevisionWatermark) ([]subscriptionControl, error) {
	inventory, err := g.controlInventory(ctx, nil, g.capacityReader(ctx))
	if err != nil {
		return nil, err
	}
	accounts := map[string]string{}
	controls := []subscriptionControl{}
	for name, m := range inventory {
		controls = append(controls, subscriptionControl{Kind: "model", ID: name, Paused: s.Models[name]})
		for _, p := range m.plans {
			accounts[p.id] = p.subject
		}
	}
	for id, subject := range accounts {
		owner := s.owner(id, subject)
		controls = append(controls, subscriptionControl{Kind: "account", ID: id, Paused: owner != "", subject: subject, owner: owner})
	}
	for i := range controls {
		c := &controls[i]
		next := s.changed(*c)
		impacted := map[string]bool{}
		for name, m := range inventory {
			wasBlocked, blocked := m.conflicts(name, s), m.conflicts(name, next)
			type key struct{ subject, project string }
			all, before, after := map[key]bool{}, map[key]bool{}, map[key]bool{}
			touched, ready, held, stopping, restoring := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
			for _, p := range m.plans {
				k := key{p.subject, p.project}
				all[k] = true
				affected := c.Kind == "model" && c.ID == name || c.Kind == "account" && (p.id == c.ID || p.subject == c.subject || c.owner != "" && s.owner(p.id, p.subject) == c.owner)
				wasActive := p.ready && !wasBlocked && !s.applies(name, p)
				willBeActive := p.ready && !blocked && !next.applies(name, p)
				if wasActive != willBeActive {
					// Resolving an incompatible combination can restore a
					// different account. Include every actual transition.
					impacted[p.id] = true
					if wasActive {
						stopping[p.id] = true
					} else {
						restoring[p.id] = true
					}
				}
				if affected {
					touched[p.id] = true
					impacted[p.id] = true
					if c.Kind == "model" && next.owner(p.id, p.subject) != "" {
						held[p.id] = true
					}
					if p.ready && !(c.Paused && blocked || !c.Paused && wasBlocked) {
						ready[p.id] = true
					}
				}
				if !p.ready {
					continue
				}
				if wasActive {
					before[k] = true
				}
				if willBeActive {
					after[k] = true
				}
				// Account readiness is assessed independently under an explicit
				// model pause. Clearing one stop must leave the other one intact.
				if affected && !blocked && c.Paused && (c.Kind == "account" && next.owner(p.id, p.subject) == "" || !next.applies(name, p)) {
					c.CanResume = true
				}
			}
			if len(touched) > 0 {
				unavailable := maps.Clone(touched)
				maps.DeleteFunc(unavailable, func(id string, _ bool) bool { return ready[id] || held[id] })
				independent := m.independent
				if blocked {
					// Dispatch withholds the whole combination, including paid
					// primaries. Never promise an independent route will survive.
					independent = nil
				}
				c.Models = append(c.Models, subscriptionImpact{
					Model: name, Total: len(all), Available: len(before), After: len(after), Independent: independent, Incompatible: blocked,
					ModelPaused: s.Models[name], Stopping: slices.Sorted(maps.Keys(stopping)), Restoring: slices.Sorted(maps.Keys(restoring)), Held: slices.Sorted(maps.Keys(held)), Unavailable: slices.Sorted(maps.Keys(unavailable)),
				})
			}
		}
		// An account switch affects all its models at once. One eligible
		// model cannot authorize an incompatible combination on another.
		if c.Paused && slices.ContainsFunc(c.Models, func(m subscriptionImpact) bool { return m.Incompatible }) {
			c.CanResume = false
		}
		c.Connections = slices.Sorted(maps.Keys(impacted))
		c.seal(stamp)
	}
	slices.SortFunc(controls, func(a, b subscriptionControl) int { return strings.Compare(a.Kind+"/"+a.ID, b.Kind+"/"+b.ID) })
	return controls, nil
}
