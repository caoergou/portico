package gateway

import (
	"context"
	"sync"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
)

// routeAvailability checks the account policy for an administrative snapshot.
// It cannot grant caller access. Dispatch must still check approvedEntry for
// the actual principal. The caller checks health after this decision.
func (g *Gateway) routeAvailability(ctx context.Context, rows []Channel) func(id, asked string) bool {
	modelOf := make(map[string]string, len(rows))
	byModel := map[string][]int{}
	var plans []Channel
	for i, c := range rows {
		modelOf[c.ID] = c.PublicModel
		byModel[c.PublicModel] = append(byModel[c.PublicModel], i)
		if c.billingPolicy.Mode == pricing.BillingSubscriptionQuota {
			// Even a disabled subscription can preclude a paid fallback.
			plans = append(plans, c)
		}
	}
	stops := sync.OnceValues(func() (subscriptionStops, error) {
		s, _, err := g.readSubscriptionStops(ctx)
		return s, err
	})
	limits := g.capacityReader(ctx)
	type approval struct {
		consent access.SubscriptionConsent
		err     error
	}
	accounts := map[string]approval{}
	cache := map[[2]string]map[string]bool{}
	return func(id, asked string) bool {
		model, ok := modelOf[id]
		if !ok {
			return false
		}
		// Direct calls and fixed names may have different approvals. Like
		// channelCandidates, check peers together before skipping a sick route.
		key := [2]string{model, asked}
		if allowed, ok := cache[key]; ok {
			return allowed[id]
		}
		allowed := map[string]bool{}
		slot, _ := g.lookupSlot(asked)
		previous := priorTargets(slot, model)
		var boundary routingBoundary
		for _, i := range byModel[model] {
			c := rows[i]
			if !c.routable() || restrictedEndpoint(c) || meteredStandby(plans, c, previous) {
				continue
			}
			if c.billingPolicy.Mode != pricing.BillingSubscriptionQuota {
				paid, err := g.paidEntry(c, asked)
				allowed[c.ID] = err == nil && paid
				continue
			}
			a, found := accounts[c.ConnectionID]
			if !found {
				a.consent, a.err = g.subscriptionConsent(c.ConnectionID, c.plan)
				accounts[c.ConnectionID] = a
			}
			s, err := stops()
			if a.err != nil || err != nil || s.blocked(model, c.ConnectionID, a.consent) ||
				!g.approvedRoute(a.consent, c, asked) || limits.capacity(a.consent, c.UpstreamModel).blocked {
				continue
			}
			boundary = boundary.with(subscriptionRouteFor(c, a.consent).boundary)
			if boundary.conflict {
				// Dispatch refuses the whole model, including non-plan peers.
				clear(allowed)
				break
			}
			allowed[c.ID] = true
		}
		cache[key] = allowed
		return allowed[id]
	}
}
