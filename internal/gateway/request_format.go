package gateway

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

type formatGuidance struct {
	ClientProtocol  string   `json:"client_protocol,omitempty"`
	NativeProtocols []string `json:"native_protocols,omitempty"`
	ManagedModel    string   `json:"managed_model,omitempty"`
	OmitField       string   `json:"omit_field,omitempty"`
	SuggestedModel  string   `json:"suggested_model,omitempty"`
}

func publicFormat(protocol string) bool {
	switch modelAPI(protocol) {
	case chatAPI, messagesAPI, responsesAPI, geminiAPI:
		return true
	}
	return false
}

// Called only when no candidate passed preflight. Preserve the formats available
// for that request, not account identities, request contents or today's catalog.
func (q *modelRequest) rejectedFormats(cands []candidate, unrestricted bool) []meter.SkippedChannel {
	if !publicFormat(string(q.api)) {
		return nil
	}
	suggest := unrestricted && q.replayable() && cands[0].id == "managed/"+q.asked
	var out []meter.SkippedChannel
	for _, c := range cands {
		protocol := c.m.Upstream.Protocol
		if !publicFormat(protocol) || slices.ContainsFunc(out, func(s meter.SkippedChannel) bool { return s.Protocol == protocol }) {
			continue
		}
		out = append(out, meter.SkippedChannel{
			Reason: "protocol_unsupported", ClientProtocol: string(q.api), Protocol: protocol, SuggestModel: suggest,
		})
	}
	return out
}

// Keep the diagnostic catalog as the only source of public field names. A
// failure inside a message or tool isn't a reason to remove the whole array.
func optionalFormatField(recorded string) string {
	diagnostic, ok := strings.CutPrefix(recorded, model.ErrRequestTranslation.Error()+": ")
	if !ok {
		return ""
	}
	item := unsupportedTranslationItem(errors.New(diagnostic))
	field, _, _ := strings.Cut(strings.TrimPrefix(diagnostic, "cannot translate "), " to ")
	if item.param != "" && slices.Contains(knownRequestFields, field) {
		return field
	}
	if item.param == "messages" || item.param == "tools" {
		return ""
	}
	return item.param
}

func (g *Gateway) requestFormatGuidance(ctx context.Context, row *meter.Row, detail bool) *formatGuidance {
	// nameAccounts made a private copy. Format-only entries must never look
	// like additional providers or attempted calls in either audit response.
	var facts []meter.SkippedChannel
	row.Skipped = slices.DeleteFunc(row.Skipped, func(s meter.SkippedChannel) bool {
		if s.ClientProtocol == "" {
			return false
		}
		if detail {
			facts = append(facts, s)
		}
		return true
	})
	if !detail || len(row.Attempts) != 0 || rowCause(*row) != causeFormat || !strings.HasPrefix(row.Capability, "model:") {
		return nil
	}
	a := &formatGuidance{OmitField: optionalFormatField(row.Error)}
	if name, ok := strings.CutPrefix(row.Capability, "model:managed/"); ok {
		a.ManagedModel = name
	}
	suggest := true
	for _, f := range facts {
		if f.Reason != "protocol_unsupported" || !publicFormat(f.ClientProtocol) || !publicFormat(f.Protocol) || a.ClientProtocol != "" && f.ClientProtocol != a.ClientProtocol {
			a.ClientProtocol, a.NativeProtocols = "", nil
			return a
		}
		a.ClientProtocol = f.ClientProtocol
		if !slices.Contains(a.NativeProtocols, f.Protocol) {
			a.NativeProtocols = append(a.NativeProtocols, f.Protocol)
		}
		suggest = suggest && f.SuggestModel
	}
	if suggest && a.ClientProtocol != "" && a.ManagedModel != "" && !slices.Contains(a.NativeProtocols, a.ClientProtocol) {
		a.SuggestedModel = g.nativeAlternative(ctx, row, a.ClientProtocol, a.ManagedModel)
	}
	return a
}

// Recheck the original caller, never the administrator reading the request.
// Suggest only an unambiguous public name that routes directly to a currently
// available native endpoint. Do not reserve budget, probe or replay the input.
func (g *Gateway) nativeAlternative(ctx context.Context, row *meter.Row, protocol, current string) string {
	if usagePrincipalKind(row.PrincipalKind, row.User) != "human" {
		return ""
	}
	var p *access.Principal
	var err error
	if row.KeyID == "" && row.Origin == meter.OriginTrial {
		p, err = g.Access.PrincipalFor(row.User)
	} else {
		p, err = g.Access.RecordedKeyPrincipal(row.User, row.KeyID, row.ClientIP)
	}
	if err != nil {
		return ""
	}
	// Do not hold the transaction while inspecting the catalog or reserving funds.
	var limits callLimits
	err = g.withCallLimits(ctx, p, func(tx access.QuotaTx, current callLimits) error {
		if limits = current; tx == nil {
			return errLedgerUnavailable
		}
		return nil
	})
	if err != nil {
		return ""
	}
	grants, err := g.Access.MemberReach(access.Person{User: p.User, Groups: p.Groups})
	if err != nil {
		return ""
	}
	channels := g.channels.snapshot()
	reach := newRouteReach(channelRoutes(channels), g.RouterHealth(), nil)
	show, compliance := g.showProviders(), g.CompliancePolicy()
	for i, c := range channels {
		if c.Protocol != protocol || c.PublicModel == current || !reach.serves(reach.routes[i]) || reach.health[c.ID].HalfOpenInFlight {
			continue
		}
		id, supplier, slot := g.resolveVisibleModelRef(c.PublicModel, show)
		if id != c.PublicModel || supplier != "" || slot != 0 {
			continue
		}
		// The direct name must resolve to this managed model, not a static
		// model, alias or fixed name. Check grants once for the entire catalog.
		route := "managed/" + id
		if g.staticModelNameConflict(id) || !p.AllowsModel(route) || !grants.Of("model:"+route).Any() {
			continue
		}
		native := candidate{id: route, deploymentID: c.ID, providerID: c.providerID, m: c.manifest()}
		allowed, err := g.filterCompliantCandidates([]candidate{native}, compliance)
		if err != nil || len(allowed) == 0 || !g.nativePriceAllowed(c, limits, p) {
			continue
		}
		// Only the selected name needs the final dispatch authorization check.
		if g.entitledForModel(p, route, id) {
			return id
		}
		return ""
	}
	return ""
}

// A priced translator for the same name cannot make the native route usable.
func (g *Gateway) nativePriceAllowed(c Channel, limits callLimits, p *access.Principal) bool {
	if !limits.any() {
		return true
	}
	if g.Ledger == nil || !g.Ledger.HasStore() || limits.refusesAll() {
		return false
	}
	return limits.accept(g.resolvePrice(c.priceQuery(g.describeDestination(c.BaseURL, c.UpstreamModel).CatalogID)))
}
