package gateway

import (
	"log/slog"
	"maps"
	"net/http"
	"slices"
)

// The kinds of work in GET /admin/api/pending. An entry is one item of the inbox.
const (
	pendingService   = "service_account_request"
	pendingRequest   = "access_request"
	pendingGuardrail = "guardrail"
	pendingRoute     = "route"
	pendingModel     = "model"

	watchTool  = "tool_change"
	watchOwner = "service_account_owner"
)

type pendingItem struct {
	Kind    string   `json:"kind"`
	ID      string   `json:"id,omitempty"`
	Reasons []string `json:"reasons,omitempty"`
}

// pendingWork holds IDs only. Unknown names each kind that could not be read, or
// not completely: its entries are then not all there are (INV-03).
type pendingWork struct {
	Actionable []pendingItem `json:"actionable"` // what the badge of the sidebar counts
	Watch      []pendingItem `json:"watch"`      // what the inbox lists besides
	Unknown    []string      `json:"unknown"`
}

func (p *pendingWork) missing(kind string, err error) {
	slog.Warn("could not read all pending work", "kind", kind, "error", err)
	if !slices.Contains(p.Unknown, kind) {
		p.Unknown = append(p.Unknown, kind)
	}
}

func pendingItems(kind string, ids []string) []pendingItem {
	out := make([]pendingItem, len(ids))
	for i, id := range ids {
		out[i] = pendingItem{Kind: kind, ID: id}
	}
	return out
}

// handlePending says what waits for an administrator. Every admin page reads it,
// so it adds up no request records.
func (g *Gateway) handlePending(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ensureRequestID(w)
	ctx := r.Context()
	out := pendingWork{Actionable: []pendingItem{}, Watch: []pendingItem{}, Unknown: []string{}}

	requests, err := g.Access.PendingRequestIDs(ctx)
	if err != nil {
		out.missing(pendingRequest, err)
	}
	out.Actionable = append(out.Actionable, pendingItems(pendingRequest, requests)...)

	applications, err := g.Access.ServiceAccountRequests(ctx, "")
	if err != nil {
		out.missing(pendingService, err)
	}
	for _, application := range applications {
		out.Actionable = append(out.Actionable, pendingItem{Kind: pendingService, ID: application.ID})
	}

	// An alert that is known counts, whatever the other processes do.
	alert, err := g.readGuardrailAlert(ctx)
	if alert != nil {
		out.Actionable = append(out.Actionable, pendingItem{Kind: pendingGuardrail})
	} else if err != nil {
		out.missing(pendingGuardrail, err)
	}

	rows := g.channels.snapshot()
	now, routes := g.router().nowTime(), channelRoutes(rows)
	reach := newRouteReach(routes, g.RouterHealth(), g.slotList())
	states := make(map[string]string, len(rows))
	for i, c := range rows {
		states[c.ID] = currentRouteStatus(reach, routes[i], now).State
	}
	failing := failingRoutes(rows, func(id string) string { return states[id] })
	out.Actionable = append(out.Actionable, pendingItems(pendingRoute, failing)...)

	prices, err := g.judgePrices(ctx, rows, func(c Channel) string { return g.describeChannelDestination(c).CatalogID })
	if err != nil {
		out.missing(pendingModel, err)
	}
	reasons := map[string][]string{}
	for name := range prices.effect {
		reasons[name] = append(reasons[name], "unpriced")
	}
	for name := range prices.missingRates {
		reasons[name] = append(reasons[name], "missing_rate")
	}
	for _, name := range slices.Sorted(maps.Keys(reasons)) {
		out.Actionable = append(out.Actionable, pendingItem{Kind: pendingModel, ID: name, Reasons: reasons[name]})
	}

	changes, unchecked := g.providerReviews(g.shownTime())
	if len(unchecked) > 0 {
		out.Unknown = append(out.Unknown, pendingProvider)
	}
	for _, p := range changes {
		item := pendingItem{Kind: pendingProvider, ID: p.ID}
		if p.Deferred {
			out.Watch = append(out.Watch, item)
		} else {
			out.Actionable = append(out.Actionable, item)
		}
	}
	tools, err := g.Access.DriftedTools(ctx)
	if err != nil {
		out.missing(watchTool, err)
	}
	out.Watch = append(out.Watch, pendingItems(watchTool, tools)...)
	owners, err := g.Access.ServiceAccountsNeedingOwner(ctx)
	if err != nil {
		out.missing(watchOwner, err)
	}
	out.Watch = append(out.Watch, pendingItems(watchOwner, owners)...)
	writeJSON(w, http.StatusOK, out)
}

// failingRoutes names, in routing order, the routes that an administrator has to
// look at: those that are on and do not answer, and those that are off together
// with every other route of their account or of their model.
func failingRoutes(rows []Channel, state func(id string) string) []string {
	accountOn, modelOn := map[string]bool{}, map[string]bool{}
	for _, c := range rows {
		accountOn[c.ConnectionID] = accountOn[c.ConnectionID] || c.Enabled
		modelOn[c.PublicModel] = modelOn[c.PublicModel] || c.Enabled
	}
	var out []string
	for _, c := range rows {
		if !c.Enabled {
			if c.ConnectionID != "" && !accountOn[c.ConnectionID] || c.PublicModel != "" && !modelOn[c.PublicModel] {
				out = append(out, c.ID)
			}
			continue
		}
		switch state(c.ID) {
		case "failed", "cooldown", "unopenable_credential", "credential_paused", "missing_credential",
			"missing_proxy", "credential_origin_mismatch", "missing_seal_key":
			out = append(out, c.ID)
		}
	}
	return out
}
