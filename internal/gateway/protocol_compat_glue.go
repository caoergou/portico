package gateway

import (
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/model"
)

// entitledForModel checks whether principal p is authorized for routeID ("managed/foo" or "plugin/foo"),
// honoring both direct model/glob key scopes and slot-scoped key allowlists ("portico/coding").
func (g *Gateway) entitledForModel(p *access.Principal, routeID, requestedModel string) bool {
	if p == nil {
		return false
	}
	capID := routeID
	if !strings.HasPrefix(capID, "model:") {
		capID = "model:" + capID
	}
	if !g.Access.BaseEntitled(p, capID) {
		return false
	}
	if len(p.KeyAllowedModels) == 0 {
		return true
	}
	if p.AllowsModel(capID) {
		return true
	}
	if requestedModel != "" {
		if _, isSlot := g.lookupSlot(requestedModel); isSlot && p.AllowsModel(requestedModel) {
			return true
		}
	}
	return false
}

// isEnvelopeString reports whether v is a gateway-authenticated portico:rs1 reasoning envelope.
func isEnvelopeString(v any) bool {
	s, ok := v.(string)
	return ok && model.IsReasoningEnvelope(s)
}

// bodyHasReasoningEnvelope reports whether any reasoning carrier in v holds a portico:rs1 envelope.
func bodyHasReasoningEnvelope(v any) bool {
	switch node := v.(type) {
	case string:
		return model.IsReasoningEnvelope(node)
	case []any:
		for _, item := range node {
			if bodyHasReasoningEnvelope(item) {
				return true
			}
		}
	case map[string]any:
		for _, child := range node {
			if bodyHasReasoningEnvelope(child) {
				return true
			}
		}
	}
	return false
}

// chatAssistantHasRawBoundReasoning reports whether a Chat assistant message carries
// raw provider-bound reasoning history (as opposed to portable portico:rs1 envelopes).
func chatAssistantHasRawBoundReasoning(msg map[string]any) bool {
	if msg["role"] != "assistant" {
		return false
	}
	if msg["reasoning"] != nil || msg["thinking_blocks"] != nil {
		return true
	}
	// Non-string reasoning_content (e.g., provider-specific block arrays) is raw bound history.
	if rc := msg["reasoning_content"]; rc != nil {
		if _, isStr := rc.(string); !isStr {
			return true
		}
		if msg["reasoning_details"] == nil {
			return true
		}
	}
	if rd := msg["reasoning_details"]; rd != nil {
		items, ok := rd.([]any)
		if !ok || len(items) == 0 {
			return true
		}
		sawEnvelope := false
		for _, raw := range items {
			d, ok := raw.(map[string]any)
			if !ok {
				return true
			}
			if d["type"] == "reasoning.encrypted" {
				if !isEnvelopeString(d["data"]) {
					return true
				}
				sawEnvelope = true
				continue
			}
			if d["type"] != "reasoning.text" && d["type"] != "reasoning.summary" {
				return true
			}
		}
		return !sawEnvelope
	}
	return false
}

// isRawBoundReasoningMap inspects one map node for raw (non-envelope) provider-bound history.
// Portable portico:rs1 envelopes return false so they can safely failover or switch models.
func isRawBoundReasoningMap(v map[string]any) bool {
	switch v["type"] {
	case "item_reference":
		return true
	case "thinking":
		return !isEnvelopeString(v["signature"])
	case "redacted_thinking":
		return !isEnvelopeString(v["data"])
	}
	if chatAssistantHasRawBoundReasoning(v) {
		return true
	}
	if v["encrypted_content"] != nil && !isEnvelopeString(v["encrypted_content"]) {
		return true
	}
	if v["reasoning_signature"] != nil && !isEnvelopeString(v["reasoning_signature"]) {
		return true
	}
	if v["thoughtSignature"] != nil && !isEnvelopeString(v["thoughtSignature"]) {
		return true
	}
	if v["thought_signature"] != nil && !isEnvelopeString(v["thought_signature"]) {
		return true
	}
	return false
}

func candidateProviderFamily(c candidate) string {
	for _, hint := range []string{c.providerID, func() string {
		if c.m != nil {
			return c.m.Provider()
		}
		return ""
	}(), func() string {
		if c.m != nil {
			return c.m.Upstream.Protocol
		}
		return ""
	}()} {
		lh := strings.ToLower(strings.TrimSpace(hint))
		switch {
		case strings.Contains(lh, "anthropic") || strings.Contains(lh, "claude"):
			return "anthropic"
		case strings.Contains(lh, "gemini") || strings.Contains(lh, "google") || strings.Contains(lh, "vertex"):
			return "gemini"
		case strings.Contains(lh, "openai") || lh == "openai-responses" || lh == "openai-chat":
			return "openai"
		}
	}
	return strings.ToLower(strings.TrimSpace(c.providerID))
}

func candidateUpstreamVendor(c candidate) string {
	for _, s := range []string{c.providerID, func() string {
		if c.m != nil {
			return c.m.Upstream.URL
		}
		return ""
	}()} {
		ls := strings.ToLower(s)
		if strings.Contains(ls, "bedrock") || strings.Contains(ls, "amazonaws.com") {
			return "bedrock"
		}
	}
	return strings.ToLower(strings.TrimSpace(c.providerID))
}

// prepareInboundEnvelopeForCandidate normalizes portico:rs1 reasoning envelopes on inbound
// payloads when dispatching natively or via translators that do not unwrap portico:rs1 directly.
func prepareInboundEnvelopeForCandidate(body map[string]any, clientAPI modelAPI, c candidate) (map[string]any, []string) {
	if body == nil || !bodyHasReasoningEnvelope(body) {
		return body, nil
	}
	norm, _, warns := model.NormalizeInboundReasoning(body, string(clientAPI), candidateProviderFamily(c), c.effectiveModel())
	return norm, warns
}

// resolveCandidateWireConstraints resolves declarative WireConstraints for candidate c
// from the live catalog (including canonical relay slug lookup).
func resolveCandidateWireConstraints(g *Gateway, c candidate) *catalog.WireConstraints {
	eff := strings.TrimSpace(c.effectiveModel())
	if g == nil || g.Catalog == nil || eff == "" {
		return nil
	}
	providerHint := c.providerID
	if providerHint == "" && c.m != nil {
		providerHint = c.m.Provider()
	}
	if card, ok := g.Catalog.LookupCardCanonical(providerHint, eff); ok && card.WireConstraints != nil {
		return card.WireConstraints
	}
	if up := strings.TrimSpace(c.upstream); up != "" && up != eff {
		if card, ok := g.Catalog.LookupCardCanonical(providerHint, up); ok {
			return card.WireConstraints
		}
	}
	return nil
}

func buildNegotiationSpecForGateway(g *Gateway, originVendor string, c candidate) *model.NegotiationSpec {
	if c.m == nil {
		return nil
	}
	spec := &model.NegotiationSpec{
		TargetProtocol: c.m.Upstream.Protocol,
		OriginVendor:   originVendor,
		UpstreamVendor: candidateUpstreamVendor(c),
	}
	if wc := resolveCandidateWireConstraints(g, c); wc != nil {
		spec.DisabledParams = wc.DisabledParams
		spec.AllowedParams = wc.AllowedParams
		spec.VendorOnlyParams = wc.VendorOnlyParams
		spec.DisableSamplingWhenReasoning = wc.DisableSamplingWhenReasoning
	}
	return spec
}

func negotiateOutboundBodyForGateway(g *Gateway, outboundBody map[string]any, c candidate) []string {
	if outboundBody == nil || c.m == nil {
		return nil
	}
	spec := buildNegotiationSpecForGateway(g, "", c)
	if spec == nil {
		return nil
	}
	return model.NegotiateOutbound(outboundBody, *spec)
}

// mergeCompatWarnings appends unique warning tokens into X-Portico-Compat-Warnings.
func mergeCompatWarnings(hdr http.Header, warnings ...string) {
	if hdr == nil || len(warnings) == 0 {
		return
	}
	var merged []string
	if existing := strings.TrimSpace(hdr.Get("X-Portico-Compat-Warnings")); existing != "" {
		for _, tok := range strings.Split(existing, ",") {
			if t := strings.TrimSpace(tok); t != "" && !slices.Contains(merged, t) {
				merged = append(merged, t)
			}
		}
	}
	for _, w := range warnings {
		for _, tok := range strings.Split(w, ",") {
			if t := strings.TrimSpace(tok); t != "" && !slices.Contains(merged, t) {
				merged = append(merged, t)
			}
		}
	}
	if len(merged) > 0 {
		hdr.Set("X-Portico-Compat-Warnings", strings.Join(merged, ","))
	}
}
