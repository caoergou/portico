package gateway

import (
	"context"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

// Check the endpoint against the registry, even when an account was labeled
// manually. A package or an administrator cannot weaken this decision.
func planRestriction(plan access.SubscriptionPlan) (string, string) {
	return provider.SubscriptionPolicy(plan.BaseURL, false)
}

// A grant of free API credits is neither an approval for a dedicated
// plan endpoint nor evidence of an ordinary pay-as-you-go contract.
func endpointPolicy(base string, mode pricing.BillingMode) (string, string) {
	if mode == pricing.BillingFreePool {
		if providerID, terms := provider.SubscriptionPolicy(base, true); providerID != "" {
			return providerID, terms
		}
	}
	return provider.SubscriptionPolicy(base, meteredMode(mode))
}

// A deployment can override the connection's path at the same origin.
func restrictedEndpoint(c Channel) bool {
	mode := c.billingPolicy.Mode
	if c.plan.BaseURL != "" && c.plan.BaseURL != c.BaseURL {
		if restricted, _ := endpointPolicy(c.plan.BaseURL, mode); restricted != "" {
			return true
		}
	}
	restricted, _ := endpointPolicy(c.BaseURL, mode)
	return restricted != ""
}

func subscriptionTarget(c Channel, slots []modelSlot) access.SubscriptionTarget {
	t := access.SubscriptionTarget{Model: c.PublicModel, Endpoint: c.BaseURL, Upstream: c.UpstreamModel, Protocol: c.Protocol, Slots: map[string]int64{}}
	for _, slot := range slots {
		if slot.PrimaryModel == c.PublicModel || slices.Contains(slot.FallbackModels, c.PublicModel) {
			t.Slots[slot.Name] = slot.Revision
		}
	}
	return t
}

func sameSubscriptionTarget(target access.SubscriptionTarget, c Channel) bool {
	return target.Endpoint == c.BaseURL && target.Model == c.PublicModel && target.Upstream == c.UpstreamModel && target.Protocol == c.Protocol
}

func (g *Gateway) approvedEntry(consent access.SubscriptionConsent, p *access.Principal, c Channel, asked string) bool {
	return p != nil && (p.Kind != access.PrincipalKindService || consent.Automation) &&
		g.Access.BaseEntitled(p, "model:managed/"+c.PublicModel) &&
		g.approvedRoute(consent, c, asked)
}

// Keep caller checks separate so a preview can review one route once for
// the whole audience. Dispatch still verifies the route on each attempt.
func (g *Gateway) approvedRoute(consent access.SubscriptionConsent, c Channel, asked string) bool {
	if !consent.Active() || c.sealedSecret == "" || c.secretUpdatedAt == nil || consent.NoticeSHA256 != subscriptionNoticeSHA256() {
		return false
	}
	target, ok := consent.Scope[c.ID]
	if !ok || !sameSubscriptionTarget(target, c) {
		return false
	}
	if slot, ok := g.lookupSlot(asked); ok {
		if rev, found := target.Slots[asked]; !found || rev != slot.Revision {
			return false
		}
	} else if asked == "" {
		// The catalog must not advertise a spelling that lacks a saved
		// spending decision after an overlapping static model was added.
		if g.staticModelNameConflict(c.PublicModel) && target.ManagedName != g.hiddenManagedQualifier(c.PublicModel) {
			return false
		}
	} else if asked != c.PublicModel {
		managed := asked == target.ManagedName && asked == g.hiddenManagedQualifier(c.PublicModel)
		qualified := asked == target.SupplierName && asked == c.providerID+"/"+c.PublicModel
		if !managed && !qualified {
			return false
		}
	}
	return g.agreementProblem(c.ConnectionID, consent, c.PublicModel) == ""
}

// When the settings store is unavailable, preserve the guardrail refusal
// and its operator alert. Both checks must succeed before sending.
func (g *Gateway) fundingReadError(id string, err error) error {
	if err != nil {
		if policy := g.guardrailUnavailableError(context.Background()); policy != nil {
			return policy
		}
	}
	return unreadableConsent(id, err)
}

// When a catalog refresh adds an overlapping static model, a bare
// subscription name cannot become a new paid path through that catalog.
func (g *Gateway) staticSpending(ctx context.Context, asked string) error {
	boundary, err := access.ReadSpendingBoundary(ctx, g.configRepo(), asked)
	if err != nil {
		return g.fundingReadError("", err)
	}
	if boundary.Owner != "" {
		return access.ErrNotEntitled
	}
	return nil
}

// A protected public name or fixed name stays protected across changes in
// route priority and even after withdrawal or removal of the last source.
func (g *Gateway) paidEntry(c Channel, asked string) (bool, error) {
	if !meteredRoute(c) {
		return true, nil
	}
	names := []string{c.PublicModel}
	if asked != "" && asked != c.PublicModel {
		names = append(names, asked)
	}
	boundaries, err := access.ReadSpendingBoundaries(context.Background(), g.configRepo(), names...)
	if err != nil {
		return false, g.fundingReadError(c.ConnectionID, err)
	}
	var alias access.SpendingBoundary
	if asked != "" && asked != c.PublicModel {
		alias = boundaries[asked]
	}
	return g.paidEntryWith(c, asked, boundaries[c.PublicModel], alias, nil, false)
}

func (g *Gateway) paidEntryWith(c Channel, asked string, direct, alias access.SpendingBoundary, stored *access.StoredAccount, hasStored bool) (bool, error) {
	if !meteredRoute(c) {
		return true, nil
	}
	repo := g.configRepo()
	slot, fixed := g.lookupSlot(asked)
	// A deleted fixed name can reappear as a provider-qualified name
	// or an alias. Resolving it to a different public model never grants
	// permission to charge an old client that still sends that name.
	if asked != "" && asked != c.PublicModel && alias.Owner != "" {
		// A fixed name and a supplier spelling are different
		// decisions, even when their text is identical.
		if fixed && alias.QualifiedModel != "" || !fixed && alias.QualifiedModel != c.PublicModel {
			return false, nil
		}
	}
	if direct.Owner == "" && alias.Owner == "" {
		return true, nil
	}
	// Distinguish a stale replica from an actual denial. Never tell the
	// operator to grant access to solve a pricing or fixed-name change.
	shared := hasStored
	if !hasStored {
		var readErr error
		stored, shared, readErr = access.ReadStoredAccount(context.Background(), repo, c.ConnectionID, c.ID, asked, priorTargets(slot, c.PublicModel))
		if readErr != nil {
			return false, unreadableConsent(c.ConnectionID, readErr)
		}
	}
	if shared && (stored == nil || stored.Subscription || stored.MeteredStandby || stored.SlotRevision != slot.Revision || stored.DeploymentRevision != int64(c.Revision)) {
		return false, routeChangedError{"subscription funding changed"}
	}
	if shared {
		stored.Plan.Provider = loadedProvider(stored.Plan.BaseURL, stored.Plan.Provider, stored.Name, c.ConnectionID)
		if !stored.Plan.SameAs(c.plan) {
			return false, routeChangedError{"paid account changed"}
		}
	}
	if permitsPaid(direct, c, 0) && permitsPaid(alias, c, slot.Revision) {
		return true, nil
	}
	// An administrator can explicitly change the original account to paygo
	// after withdrawal. This never authorizes a different account, a new
	// credential or a remapped name to inherit subscription traffic.
	// The store elides a default paygo policy on reload.
	if direct.Owner != c.ConnectionID || (alias.Owner != "" && alias.Owner != c.ConnectionID) {
		return false, nil
	}
	if c.billingPolicy.Mode != "" && c.billingPolicy.Mode != pricing.BillingPayGo {
		return false, nil
	}
	prior, err := g.subscriptionConsent(c.ConnectionID, c.plan)
	if err != nil {
		return false, unreadableConsent(c.ConnectionID, err)
	}
	t, ok := prior.Scope[c.ID]
	if prior.State != access.SubscriptionRevoked || !prior.Plan.SameAs(c.plan) || !ok || !sameSubscriptionTarget(t, c) || !slices.Contains(prior.ProtectedNames, c.PublicModel) {
		return false, nil
	}
	if slot, ok := g.lookupSlot(asked); ok {
		return t.Slots[asked] == slot.Revision, nil
	}
	return true, nil
}

// A paid fallback after a subscription in a fixed name requires a separate
// spending decision. Use the same prefix for local and shared checks.
func priorTargets(slot modelSlot, model string) []string {
	if slot.PrimaryModel == "" || slot.PrimaryModel == model {
		return nil
	}
	prefix := []string{slot.PrimaryModel}
	for _, target := range slot.FallbackModels {
		if model == target {
			break
		}
		prefix = append(prefix, target)
	}
	return prefix
}

func meteredRoute(c Channel) bool {
	return meteredMode(c.billingPolicy.Mode)
}

func meteredMode(mode pricing.BillingMode) bool {
	return mode == "" || mode == pricing.BillingPayGo
}

func hasSubscriptionTarget(rows []Channel, targets []string) bool {
	return slices.ContainsFunc(rows, func(plan Channel) bool {
		return plan.billingPolicy.Mode == pricing.BillingSubscriptionQuota && slices.Contains(targets, plan.PublicModel)
	})
}

// A configured paid primary is eligible only above the entire subscription
// tier. A disabled, cooling or higher-ranked paid sibling cannot promote a
// lower-ranked standby into that tier.
func meteredStandby(rows []Channel, ch Channel, previous []string) bool {
	return meteredRoute(ch) && slices.ContainsFunc(rows, func(plan Channel) bool {
		return plan.billingPolicy.Mode == pricing.BillingSubscriptionQuota && ((plan.PublicModel == ch.PublicModel && plan.Priority >= ch.Priority) || slices.Contains(previous, plan.PublicModel))
	})
}

func (g *Gateway) memberSubscriptionRoutes(p *access.Principal, channels []Channel, asked string) []Channel {
	if p == nil {
		return channels
	}
	approved := map[string]subscriptionRoute{}
	reaches := g.subscriptionGateFor(p, asked, approved)
	boundaries := map[string]routingBoundary{}
	visible := make([]Channel, 0, len(channels))
	slot, _ := g.lookupSlot(asked)
	for _, ch := range channels {
		if meteredStandby(channels, ch, priorTargets(slot, ch.PublicModel)) {
			continue
		}
		if ok, _ := reaches(ch); ok {
			visible = append(visible, ch)
			if policy, ok := approved[ch.ID]; ok && ch.routable() {
				boundaries[ch.PublicModel] = boundaries[ch.PublicModel].with(policy.boundary)
			}
		}
	}
	return slices.DeleteFunc(visible, func(ch Channel) bool { return boundaries[ch.PublicModel].conflict })
}

// After a subscription was attempted, stop on all provider failures. A
// refusal is not permission to switch accounts, keys or price schedules.
func (c candidate) maySwitchAccount() bool {
	return c.billingPolicy.Mode != pricing.BillingSubscriptionQuota
}
