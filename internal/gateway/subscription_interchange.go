package gateway

import (
	"context"
	"net/url"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
	"github.com/caoergou/tollarch/internal/subscription"
)

// Permission to use one account does not imply interchangeability. Only a
// verified issuer and organization can assert the same data policy. Store the
// opaque comparison key with the consent so pausing, expiration and temporary
// loss of a second proof cannot turn an incompatible peer into a match.
func routingPermission(a subscription.Agreement) string {
	p, i := a.SharedRouting, a.Instance
	if i == nil || p == nil || !p.Authorized || !extension.ValidID(p.DataPolicy) {
		return ""
	}
	u, err := url.Parse(a.TermsURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return planRouteRef("interchange", u.Host, i.Issuer, i.Organization, a.Region, a.Use, p.DataPolicy)
}

func planForReview(c Channel, a access.SubscriptionConsent) controlledPlan {
	p := controlledPlan{id: c.ConnectionID, subject: stopSubject(c.ConnectionID, a)}
	if r := a.Attribution; r != nil {
		p.project, p.allowances = r.Project, r.Allowances
		u, err := url.Parse(c.BaseURL)
		if r.Account != "" && r.Project != "" && a.RoutingRef != "" && err == nil && u.Host != "" {
			// Each exact endpoint (including the port) is separately approved.
			// Distinct listeners at the same provider can implement different
			// protocols. History still pins the full origin and protocol.
			p.boundary = planRouteRef(a.RoutingRef, u.Scheme, u.Hostname(), c.UpstreamModel)
		}
	}
	return p
}

type approvalImpact struct {
	Model        string `json:"model"`
	Before       int    `json:"before"`
	After        int    `json:"after"`
	LimitsBefore *int   `json:"limits_before,omitempty"`
	LimitsAfter  *int   `json:"limits_after,omitempty"`
	Paused       bool   `json:"paused,omitempty"`
}

type approvalCapacity struct {
	accounts map[[2]string]bool
	limits   map[string]bool
	unknown  bool
}

func (a *approvalCapacity) add(p controlledPlan) {
	if a.accounts == nil {
		a.accounts = map[[2]string]bool{}
		a.limits = map[string]bool{}
	}
	a.accounts[[2]string{p.subject, p.project}] = true
	a.unknown = a.unknown || len(p.allowances) == 0
	for _, id := range p.allowances {
		a.limits[id] = true
	}
}

func (a approvalCapacity) count() *int {
	if a.unknown {
		return nil
	}
	n := len(a.limits)
	return &n
}

func (g *Gateway) reviewInterchange(ctx context.Context, id string, next *access.SubscriptionConsent, out *subscriptionPreview, routes, channels []Channel, active map[string]bool) error {
	limits := g.capacityReader(ctx)
	inventory, err := g.controlInventory(ctx, active, limits)
	if err != nil {
		return err
	}
	stops, _, err := g.readSubscriptionStops(ctx)
	if err != nil {
		return err
	}
	for _, name := range out.Models {
		var before, after approvalCapacity
		item := approvalImpact{Model: name}
		existing := inventory[name]
		if existing == nil {
			// A stale replica can still be reviewing a record converted to
			// metered billing. The account CAS rejects that write with a conflict.
			existing = &controlModel{}
		}
		for _, p := range existing.plans {
			if p.ready && !stops.applies(name, p) {
				before.add(p)
				if p.id != id {
					after.add(p)
				}
			}
		}
		for _, ch := range routes {
			if ch.PublicModel != name {
				continue
			}
			incoming := planForReview(ch, *next)
			for _, p := range existing.approvals {
				if p.id != id && (incoming.boundary == "" || p.boundary != incoming.boundary) {
					out.Blocked = "incompatible_accounts"
					out.Routing = nil
					return nil
				}
			}
			item.Paused = stops.applies(name, incoming)
			if !item.Paused && ch.routable() && !limits.capacity(*next, ch.UpstreamModel).blocked && g.router().selectableFrom(g, ch.candidate("managed/"+name), channels) {
				after.add(incoming)
			}
		}
		item.Before, item.After = len(before.accounts), len(after.accounts)
		item.LimitsBefore, item.LimitsAfter = before.count(), after.count()
		out.Routing = append(out.Routing, item)
	}
	return nil
}
