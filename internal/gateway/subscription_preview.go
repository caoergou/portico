package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/subscription"
)

// An administrator can review the exact intersection without saving a grant
// or probing the supplier. This describes this account's model permissions,
// not key restrictions, quota, health, price, or access through other accounts.
type subscriptionReader struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Owner   string   `json:"owner,omitempty"`
	Service bool     `json:"service"`
	Models  []string `json:"models,omitempty"`
}

type subscriptionPreview struct {
	Plugin           *subscription.ProviderPlugin         `json:"provider_plugin,omitempty"`
	Routing          []approvalImpact                     `json:"routing,omitempty"`
	Binding          *subscription.Scope                  `json:"review_scope,omitempty"`
	Agreement        *subscription.Terms                  `json:"agreement,omitempty"`
	Blocked          string                               `json:"blocked,omitempty"`
	ChangedAgreement bool                                 `json:"changed_agreement,omitempty"`
	NeedsSavedKey    bool                                 `json:"needs_saved_key,omitempty"`
	RestrictedTarget bool                                 `json:"restricted_target,omitempty"`
	Targets          map[string]access.SubscriptionTarget `json:"targets"`
	Automation       bool                                 `json:"automation"`
	PaidFirst        []string                             `json:"paid_first,omitempty"`
	Protected        []string                             `json:"protected_names,omitempty"`
	Current          []subscriptionReader                 `json:"current"`
	Eligible         []subscriptionReader                 `json:"eligible"`
	Models           []string                             `json:"models"`
	Slots            []string                             `json:"slots"`
	ChangedTargets   []string                             `json:"changed_targets,omitempty"`
	ChangedSlots     []string                             `json:"changed_slots,omitempty"`
	CanApprove       bool                                 `json:"can_approve"`
	Preview          string                               `json:"preview"`
}

func (g *Gateway) handleSubscriptionPreview(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		Revision        uint64 `json:"revision"`
		ConsentRevision *int64 `json:"consent_revision"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<20), &in); err != nil || in.ConsentRevision == nil {
		writeErr(w, errBadRequest)
		return
	}
	c, ok := g.findConnection(r.PathValue("id"))
	if !ok {
		writeChannelSaveResult(w, false, nil, channelNotFound)
		return
	}
	plan := c.subscriptionPlan()
	if restriction, _ := planRestriction(plan); restriction != "" || !c.onSubscription() {
		writeErr(w, errBadRequest)
		return
	}
	current, err := g.subscriptionConsent(c.ID, plan)
	if err != nil || g.configRepo() == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if c.Revision != in.Revision || current.Revision != *in.ConsentRevision {
		writeChannelSaveResult(w, false, nil, channelConflict)
		return
	}
	next := access.SubscriptionConsent{State: access.SubscriptionApproved, Plan: plan, Revision: current.Revision}
	out, err := g.reviewSubscription(r.Context(), c, current, &next, g.channels.snapshot())
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// Recompute the actual affected callers and targets for every decision.
// A digest here is only an optimistic concurrency check, never an authorization.
func (g *Gateway) reviewSubscription(ctx context.Context, c Connection, current access.SubscriptionConsent, next *access.SubscriptionConsent, channels []Channel) (subscriptionPreview, error) {
	out := subscriptionPreview{Current: []subscriptionReader{}, Eligible: []subscriptionReader{}}
	stamp, err := g.configRepo().ConfigRevisionWatermark(ctx)
	if err != nil {
		return out, errLedgerUnavailable
	}
	next.ReviewedAt = &stamp
	owners := make(map[string]string)
	people, err := g.currentCallers(ctx, owners)
	if err != nil {
		return out, errLedgerUnavailable
	}
	next.Scope = map[string]access.SubscriptionTarget{}
	out.Targets = next.Scope
	out.NeedsSavedKey = c.sealedSecret == "" || c.secretUpdatedAt == nil
	slots := g.slotList()
	var routes []Channel
	for _, d := range c.Deployments {
		if !d.Enabled || d.archivedAt != nil {
			continue
		}
		route, err := c.channel(d)
		if err != nil {
			return out, errLedgerUnavailable
		}
		out.RestrictedTarget = out.RestrictedTarget || restrictedEndpoint(route)
		target := subscriptionTarget(route, slots)
		target.ManagedName = g.hiddenManagedQualifier(route.PublicModel)
		if route.providerID != "" && g.validateQualifiedName(route.providerID, route.PublicModel) == nil {
			target.SupplierName = route.providerID + "/" + route.PublicModel
		}
		next.Scope[d.ID] = target
		if current.State == access.SubscriptionApproved {
			out.compareTarget(route, current.Scope[d.ID], target)
		}
		routes = append(routes, route)
		out.Models = append(out.Models, target.Model)
		for slot := range target.Slots {
			out.Slots = append(out.Slots, slot)
		}
	}
	out.ChangedTargets = normalizeConnectionGroups(out.ChangedTargets)
	out.ChangedSlots = normalizeConnectionGroups(out.ChangedSlots)
	out.Models = normalizeConnectionGroups(out.Models)
	out.Slots = normalizeConnectionGroups(out.Slots)
	active := make(map[string]bool, len(routes))
	for _, route := range routes {
		// Losing the direct catalog name does not withdraw reviewed fixed
		// names or an independently approved supplier-qualified spelling.
		name := ""
		target := current.Scope[route.ID]
		if g.staticModelNameConflict(route.PublicModel) && target.ManagedName != g.hiddenManagedQualifier(route.PublicModel) {
			if g.showProviders() && target.SupplierName != "" && target.SupplierName == next.Scope[route.ID].SupplierName {
				name = target.SupplierName
			} else {
				for _, slot := range slots {
					if rev, ok := target.Slots[slot.Name]; ok && rev == slot.Revision {
						name = slot.Name
						break
					}
				}
			}
		}
		active[route.ID] = g.approvedRoute(current, route, name)
	}
	for _, p := range people {
		person := subscriptionReader{ID: p.User, Name: p.Name, Service: p.Kind == access.PrincipalKindService}
		if person.Service {
			person.Owner = owners[p.User]
		}
		old := person
		for _, route := range routes {
			if !g.Access.BaseEntitled(p, "model:managed/"+route.PublicModel) {
				continue
			}
			if active[route.ID] && (!person.Service || current.Automation) {
				old.Models = append(old.Models, route.PublicModel)
			}
			person.Models = append(person.Models, route.PublicModel)
		}
		if len(old.Models) > 0 {
			old.Models = normalizeConnectionGroups(old.Models)
			out.Current = append(out.Current, old)
		}
		if len(person.Models) > 0 {
			person.Models = normalizeConnectionGroups(person.Models)
			out.Eligible = append(out.Eligible, person)
			out.Automation = out.Automation || person.Service
		}
	}
	// A paid primary can coexist with subscriptions. Preserve only the
	// destinations reviewed here, including the prefix of each fixed name.
	next.Boundaries = make(map[string]access.SpendingBoundary)
	for _, name := range out.Models {
		if err := g.reviewSpending(c.ID, name, []string{name}, modelSlot{}, channels, next, &out); err != nil {
			return out, err
		}
	}
	// Preserve every spelling that can select the approved account. A
	// catalog refresh or a new fixed name can otherwise put a different
	// paid model behind a spelling still used by an existing client.
	for _, route := range routes {
		boundary := next.Boundaries[route.PublicModel]
		boundary.QualifiedModel = route.PublicModel
		target := next.Scope[route.ID]
		next.Boundaries[target.ManagedName] = boundary
		if target.SupplierName != "" {
			next.Boundaries[target.SupplierName] = boundary
		}
	}
	for _, slot := range slots {
		if !slices.Contains(out.Slots, slot.Name) {
			continue
		}
		models := append([]string{slot.PrimaryModel}, slot.FallbackModels...)
		if err := g.reviewSpending(c.ID, slot.Name, models, slot, channels, next, &out); err != nil {
			return out, err
		}
	}
	out.Protected = normalizeConnectionGroups(out.Protected)
	out.PaidFirst = normalizeConnectionGroups(out.PaidFirst)
	next.ProtectedNames = out.Protected
	g.reviewAgreement(c.ID, next, &out)
	g.reviewPreset(current, next, &out)
	if out.Blocked == "" && len(routes) > 0 {
		if err := g.reviewInterchange(ctx, c.ID, next, &out, routes, channels, active); err != nil {
			return out, errLedgerUnavailable
		}
	}
	out.ChangedAgreement = current.Active() && next.AgreementRef != current.AgreementRef
	out.CanApprove = out.Blocked == "" && next.AgreementRef != "" && len(out.Eligible) > 0 && !out.NeedsSavedKey && !out.RestrictedTarget
	data, err := json.Marshal([]any{c.ID, c.Revision, next.Plan, next.Revision, next.AgreementRef, out.Routing, out.Blocked, out.NeedsSavedKey, out.RestrictedTarget, out.Protected, out.PaidFirst, out.Automation, next.Scope, next.Boundaries, out.Current, out.Eligible, out.ChangedTargets, out.ChangedSlots})
	if err != nil {
		return out, errLedgerUnavailable
	}
	out.Preview = fmt.Sprintf("%x", sha256.Sum256(data))
	return out, nil
}

// A historical exception is specific to the reviewed account, credential,
// destination, protocol and fixed name revision. A new key cannot inherit it.
func paidTarget(c Channel, revision int64) string {
	data, _ := json.Marshal([]any{subscriptionID(c.ConnectionID, c.plan), subscriptionTarget(c, nil), revision})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func permitsPaid(boundary access.SpendingBoundary, c Channel, revision int64) bool {
	return boundary.Owner == "" || boundary.Paid[c.ID] == paidTarget(c, revision)
}

func (g *Gateway) reviewSpending(owner, name string, models []string, slot modelSlot, channels []Channel, next *access.SubscriptionConsent, out *subscriptionPreview) error {
	boundary := access.SpendingBoundary{Owner: owner, Paid: make(map[string]string)}
	for _, route := range channels {
		if !route.Enabled || !meteredRoute(route) || !slices.Contains(models, route.PublicModel) ||
			meteredStandby(channels, route, priorTargets(slot, route.PublicModel)) {
			continue
		}
		allowed, err := g.paidEntry(route, name)
		if err != nil {
			return err
		}
		if allowed {
			boundary.Paid[route.ID] = paidTarget(route, slot.Revision)
			out.PaidFirst = append(out.PaidFirst, name+" · "+route.accountName)
		}
	}
	if len(boundary.Paid) == 0 {
		out.Protected = append(out.Protected, name)
	}
	next.Boundaries[name] = boundary
	return nil
}

// Compare the bindings this approval will cover. A second route can add a
// target even when everyone's list of public model names stays the same.
func (out *subscriptionPreview) compareTarget(route Channel, old, next access.SubscriptionTarget) {
	if !sameSubscriptionTarget(old, route) || old.ManagedName != next.ManagedName || old.SupplierName != next.SupplierName {
		out.ChangedTargets = append(out.ChangedTargets, route.PublicModel)
	}
	for name, rev := range next.Slots {
		if prior, ok := old.Slots[name]; !ok || prior != rev {
			out.ChangedSlots = append(out.ChangedSlots, name)
		}
	}
}
