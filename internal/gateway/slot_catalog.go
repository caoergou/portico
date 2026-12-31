package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/pricing"
)

type visibleSlot struct {
	name           string
	target         Capability
	viaBackup      bool
	codexWebSearch bool
	routes         []Channel // fixed-name grants may differ from grants for the direct spelling
}

// A vendor catalog can refresh after a slot has been registered. Reserve
// the displayed name even if this member cannot see the binding. Reuse
// this same slot snapshot when appending the authorized entries.
func (g *Gateway) slotSafeCapabilities(ctx context.Context, p *access.Principal, show bool) ([]Capability, []modelSlot) {
	caps, slots := g.Capabilities(ctx, p), g.slotList()
	// Static plugins can appear after a subscription was approved or
	// withdrawn. Reserve exactly the name this caller would send.
	static := func(c Capability) bool { return c.Kind == "model" && c.Plugin != "managed" }
	if slices.ContainsFunc(caps, static) {
		protected, err := access.SpendingBoundaryNames(ctx, g.configRepo())
		caps = slices.DeleteFunc(caps, func(c Capability) bool {
			if !static(c) {
				return false
			}
			name := g.memberModelName(c, show)
			_, reserved := slotIndex(slots, name)
			return reserved || err != nil || protected[name]
		})
	}
	return caps, slots
}

// Match against unprojected, spend-filtered capabilities. In hidden mode a
// static model can otherwise have the same display name and plugin as a route.
func (g *Gateway) visibleSlots(p *access.Principal, caps []Capability, slots []modelSlot) []visibleSlot {
	if len(slots) == 0 {
		return nil
	}
	return g.visibleSlotsAt(p, caps, newRouteReach(channelRoutes(g.channels.snapshot()), g.RouterHealth(), slots))
}

func (g *Gateway) visibleSlotsAt(p *access.Principal, caps []Capability, reach *routeReach) []visibleSlot {
	targets := map[string]Capability{}
	for _, c := range caps {
		if c.Plugin == "managed" && c.ID == "model:managed/"+c.Model && c.Available && (p != nil || c.Entitled) {
			targets[c.Model] = c
		}
	}
	rows := g.channels.snapshot()
	var visible []visibleSlot
	for _, slot := range reach.slots {
		// A fixed name can survive a change in the direct spelling or
		// exclude an account still approved for direct calls. Resolve
		// the selected model and its metadata from the same set of rows.
		var scoped []Channel
		selection := reach
		if p != nil && slices.ContainsFunc(rows, func(c Channel) bool {
			return c.billingPolicy.Mode == pricing.BillingSubscriptionQuota && (c.PublicModel == slot.PrimaryModel || slices.Contains(slot.FallbackModels, c.PublicModel))
		}) {
			var candidates []Channel
			for _, row := range rows {
				if row.PublicModel == slot.PrimaryModel || slices.Contains(slot.FallbackModels, row.PublicModel) {
					candidates = append(candidates, row)
				}
			}
			scoped = g.memberSubscriptionRoutes(p, candidates, slot.Name)
			selection = reach.restrictedTo(scoped)
		}
		served := selection.servedBy(slot)
		sc, servedOK := targets[served]
		if scoped != nil && served != "" {
			eligible, _ := g.filterPricedRoutes(context.Background(), p, g.capabilitiesForRoutes(p, scoped), scoped)
			servedOK = false
			for _, c := range eligible {
				if c.Model == served && c.Available {
					sc, servedOK = c, true
					break
				}
			}
		}
		if p != nil && len(rows) > 0 && servedOK {
			// A live primary that denies access stops dispatch before a healthy
			// backup. Check each name against the unfiltered rows for this slot.
			for _, model := range append([]string{slot.PrimaryModel}, slot.FallbackModels...) {
				_, known, err := g.channelCandidates(p, g.hiddenManagedQualifier(model), slot.Name, true, rows)
				if err != nil && !errors.Is(err, category.ErrNoVendor) {
					servedOK = false
					break
				}
				if model == served {
					servedOK = known && err == nil
					break
				}
			}
		}
		if !servedOK {
			continue
		}
		// A fixed name stays listed while its primary or a backup model answers,
		// and only when this member (and any slot-scoped key allowlist) may call it.
		allowed := g.Access.Entitled(nil, "model:managed/"+slot.PrimaryModel) && sc.Entitled
		if p != nil {
			// Dispatch stops at the first denied target, even if it is disabled.
			allowed = g.entitledForModel(p, "managed/"+slot.PrimaryModel, slot.Name)
			if served != slot.PrimaryModel {
				for _, target := range slot.FallbackModels {
					allowed = allowed && g.entitledForModel(p, "managed/"+target, slot.Name)
					if !allowed || target == served {
						break
					}
				}
			}
		}
		if allowed {
			slotCodex := sc.CodexWebSearch && !searchModel(slot.Name)
			if slotCodex {
				slotRows := scoped
				if slotRows == nil {
					if p != nil {
						slotRows = g.memberSubscriptionRoutes(p, rows, "")
					} else {
						slotRows = rows
					}
				}
				for _, targetModel := range append([]string{slot.PrimaryModel}, slot.FallbackModels...) {
					var enabled []Channel
					for _, ch := range slotRows {
						if ch.PublicModel == targetModel && ch.Enabled {
							enabled = append(enabled, ch)
						}
					}
					if !g.routesSupportCodexWebSearch(enabled) {
						slotCodex = false
						break
					}
				}
			}
			visible = append(visible, visibleSlot{name: slot.Name, target: sc, viaBackup: served != slot.PrimaryModel, codexWebSearch: slotCodex, routes: scoped})
		}
	}
	return visible
}

// Add aliases after projecting supplier names so a slash in a slot remains literal.
func appendSlotModels(caps []Capability, slots []visibleSlot) []Capability {
	for _, s := range slots {
		caps = append(caps, Capability{
			ID: "model:" + s.name, Kind: "model", Name: s.name, Model: s.name, Plugin: "managed",
			Entitled: true, Available: true, ClientProtocols: s.target.ClientProtocols, ClaudeCode: s.target.ClaudeCode, CodexWebSearch: s.codexWebSearch, fixedName: true,
		})
	}
	return caps
}

func (g *Gateway) handleMemberSlots(w http.ResponseWriter, r *http.Request) {
	type memberSlot struct {
		Name string `json:"name"`
	}
	p := principalFrom(r.Context())
	caps := g.withoutUnpricedRefusals(r.Context(), p, g.channelCapabilities(p))
	slots := []memberSlot{}
	for _, slot := range g.visibleSlots(p, caps, g.slotList()) {
		slots = append(slots, memberSlot{slot.name})
	}
	writeJSON(w, http.StatusOK, struct {
		Slots []memberSlot `json:"slots"`
	}{slots})
}
