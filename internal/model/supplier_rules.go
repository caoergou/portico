package model

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/provider"
)

// TollarchWarningHeader surfaces human-readable, supplier-neutral request rewrite
// descriptions alongside standard RFC 7234 Warning: 299 tollarch "..." headers.
const TollarchWarningHeader = "X-Tollarch-Warning"

// ManifestSupplierID resolves the registered supplier ID for m, or "" when m
// points to an unregistered custom endpoint.
func ManifestSupplierID(m *manifest.Manifest) string {
	if m == nil {
		return ""
	}
	if id := provider.ResolveSupplierID(m.SupplierID, ""); id != "" {
		return id
	}
	if strings.HasPrefix(m.ID, "channel-") {
		return provider.ResolveSupplierID("", m.Upstream.URL)
	}
	return provider.ResolveSupplierID(m.Provider(), m.Upstream.URL)
}

// ManifestSupplierFamily returns the envelope binding provider family for m.
func ManifestSupplierFamily(m *manifest.Manifest) string {
	if sid := ManifestSupplierID(m); sid != "" {
		return sid
	}
	if m != nil && !strings.HasPrefix(m.ID, "channel-") && m.Provider() != "" {
		return m.Provider()
	}
	return "openai"
}

// ManifestBehavior resolves the optional supplier Behavior hooks for m, or nil.
func ManifestBehavior(m *manifest.Manifest) *provider.Behavior {
	if m == nil {
		return nil
	}
	id := ManifestSupplierID(m)
	if id == "" {
		return nil
	}
	return provider.ResolveBehavior(id, m.Upstream.URL)
}

// ApplySupplierRequestRules runs the supplier's optional RewriteRequest hook in
// place on body. RewriteRequest implementations are idempotent.
func ApplySupplierRequestRules(m *manifest.Manifest, protocol, upstreamModel string, body map[string]any) ([]string, error) {
	beh := ManifestBehavior(m)
	if beh == nil || beh.RewriteRequest == nil || body == nil {
		return nil, nil
	}
	return beh.RewriteRequest(protocol, upstreamModel, body)
}

// DeepCopyBody clones a JSON-like request map recursively so preflight validation
// never mutates the caller's original request body.
func DeepCopyBody(in map[string]any) map[string]any {
	if in == nil {
		return nil
	}
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = deepCopyValue(v)
	}
	return out
}

func deepCopyValue(v any) any {
	switch node := v.(type) {
	case map[string]any:
		return DeepCopyBody(node)
	case []any:
		cp := make([]any, len(node))
		for i, elem := range node {
			cp[i] = deepCopyValue(elem)
		}
		return cp
	case []map[string]any: // the encoder of Messages builds typed lists
		cp := make([]map[string]any, len(node))
		for i, elem := range node {
			cp[i] = DeepCopyBody(elem)
		}
		return cp
	default:
		return v
	}
}

func sanitizeWarningText(msg string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(msg) {
		switch {
		case r == '"':
			b.WriteRune('\'')
		case r < 0x20 || r == 0x7f:
			b.WriteRune(' ')
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(b.String())
}

func formatRFCWarning(msg string) string {
	return fmt.Sprintf(`299 tollarch "%s"`, sanitizeWarningText(msg))
}

// AddSupplierWarnings appends deduplicated supplier rewrite warnings to hdr using
// both RFC 7234 Warning (299 tollarch "...") and X-Tollarch-Warning.
func AddSupplierWarnings(hdr http.Header, warnings ...string) {
	if hdr == nil || len(warnings) == 0 {
		return
	}
	existing := ExtractSupplierWarnings(hdr)
	changed := false
	for _, raw := range warnings {
		clean := sanitizeWarningText(raw)
		if clean == "" || slices.Contains(existing, clean) {
			continue
		}
		existing = append(existing, clean)
		changed = true
	}
	if !changed {
		return
	}
	hdr.Set(TollarchWarningHeader, strings.Join(existing, "; "))
	currentRFC := hdr.Values("Warning")
	for _, w := range existing {
		rfc := formatRFCWarning(w)
		if !slices.Contains(currentRFC, rfc) {
			hdr.Add("Warning", rfc)
			currentRFC = append(currentRFC, rfc)
		}
	}
}

// ExtractSupplierWarnings reads recorded supplier rewrite warnings from hdr.
func ExtractSupplierWarnings(hdr http.Header) []string {
	if hdr == nil {
		return nil
	}
	var out []string
	if joined := strings.TrimSpace(hdr.Get(TollarchWarningHeader)); joined != "" {
		for _, part := range strings.Split(joined, ";") {
			if s := sanitizeWarningText(part); s != "" && !slices.Contains(out, s) {
				out = append(out, s)
			}
		}
	}
	for _, rfc := range hdr.Values("Warning") {
		const prefix = `299 tollarch "`
		if after, ok := strings.CutPrefix(strings.TrimSpace(rfc), prefix); ok {
			if inner, ok := strings.CutSuffix(after, `"`); ok {
				if s := sanitizeWarningText(inner); s != "" && !slices.Contains(out, s) {
					out = append(out, s)
				}
			}
		}
	}
	return out
}

// ApplySupplierStatus200Hooks runs DetectStatus200Error on a complete HTTP 200
// payload before any response bytes are committed.
func ApplySupplierStatus200Hooks(m *manifest.Manifest, protocol, upstreamModel string, raw []byte) ([]byte, int, error) {
	beh := ManifestBehavior(m)
	if beh == nil {
		return raw, http.StatusOK, nil
	}
	out := raw
	if beh.DetectStatus200Error != nil {
		norm, embErr := beh.DetectStatus200Error(protocol, upstreamModel, out)
		if embErr != nil {
			status := embErr.Status
			if status < 400 {
				status = http.StatusBadGateway
			}
			return nil, status, &ProviderError{Status: status, Type: embErr.Type, Code: embErr.Code}
		}
		if len(norm) > 0 {
			out = norm
		}
	}
	return out, http.StatusOK, nil
}

// ApplySupplierStreamFrameHooks runs NormalizeStreamFrame on one SSE JSON data
// payload, returning updated data and SSE frame bytes.
func ApplySupplierStreamFrameHooks(m *manifest.Manifest, protocol, upstreamModel string, data, frame []byte) ([]byte, []byte, error) {
	beh := ManifestBehavior(m)
	if beh == nil || len(data) == 0 {
		return data, frame, nil
	}
	outData := data
	rewroteFrame := false
	if beh.NormalizeStreamFrame != nil {
		norm, embErr := beh.NormalizeStreamFrame(protocol, upstreamModel, outData)
		if embErr != nil {
			status := embErr.Status
			if status < 400 {
				status = http.StatusBadGateway
			}
			return nil, nil, &ProviderError{Status: status, Type: embErr.Type, Code: embErr.Code}
		}
		if len(norm) > 0 && !bytes.Equal(norm, outData) {
			outData = norm
			rewroteFrame = true
		}
	}
	if !rewroteFrame {
		return outData, frame, nil
	}
	var rebuilt bytes.Buffer
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		trimmed := bytes.TrimRight(line, "\r")
		if len(trimmed) == 0 || bytes.HasPrefix(trimmed, []byte("data:")) {
			continue
		}
		rebuilt.Write(trimmed)
		rebuilt.WriteByte('\n')
	}
	rebuilt.WriteString("data: ")
	rebuilt.Write(outData)
	rebuilt.WriteString("\n\n")
	return outData, rebuilt.Bytes(), nil
}

func writeEmbeddedStatusError(w http.ResponseWriter, status int, omit bool) {
	if omit {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body, _ := json.Marshal(map[string]any{
		"error": map[string]string{
			"type":    "upstream_error",
			"message": "The model provider could not complete the request.",
		},
	})
	_, _ = w.Write(body)
}

type supplierRulesAppliedCtxKey struct{}

// WithSupplierRulesApplied marks ctx so model.Proxy skips re-running
// ApplySupplierRequestRules on an outbound body that already had them applied.
func WithSupplierRulesApplied(ctx context.Context) context.Context {
	return context.WithValue(ctx, supplierRulesAppliedCtxKey{}, true)
}

func supplierRulesApplied(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(supplierRulesAppliedCtxKey{}).(bool)
	return v
}

// PrepareResponsesToChat translates an OpenAI Responses request into an OpenAI
// Chat Completions request for a specific candidate deployment (m, upstreamModel):
//  1. Unwraps authenticated tollarch:rs1 reasoning envelopes bound to (supplier, upstreamModel)
//     to restore prior assistant reasoning_content when required by the supplier.
//  2. Applies the supplier's RewriteRequest rules for reasoning parameters.
//  3. Enforces the supplier's ReasoningHistory rule when an assistant tool-call turn
//     lacks restorable reasoning_content: turns thinking off with a visible warning
//     if supported, or refuses with ErrThinkingToolHistory (never inventing content).
func PrepareResponsesToChat(body map[string]any, m *manifest.Manifest, upstreamModel string) (chat map[string]any, supplierWarnings []string, compatWarnings []string, err error) {
	return PrepareResponsesToChatWithScope(body, m, upstreamModel, ReasoningScope{})
}

// PrepareResponsesToChatWithScope is PrepareResponsesToChat bound to a
// ReasoningScope (PrincipalID, ConnectionID, DeploymentID).
func PrepareResponsesToChatWithScope(body map[string]any, m *manifest.Manifest, upstreamModel string, scope ReasoningScope) (chat map[string]any, supplierWarnings []string, compatWarnings []string, err error) {
	ir, decErr := DecodeCanonicalRequest(ProtocolResponses, body, nil, IRDecodeOptions{})
	if decErr != nil {
		return nil, nil, nil, decErr
	}
	ctx := WithReasoningScope(context.Background(), scope)
	chatManifest := m
	if chatManifest == nil {
		chatManifest = &manifest.Manifest{Upstream: manifest.Upstream{Protocol: "openai-chat"}}
	} else if NormalizeProtocol(chatManifest.Upstream.Protocol) != ProtocolChat {
		cp := *chatManifest
		cp.Upstream.Protocol = "openai-chat"
		chatManifest = &cp
	}
	plan, supWarns, prepErr := PrepareCanonicalPlan(ctx, chatManifest, ir, IRExecuteOptions{
		UpstreamModel: upstreamModel,
	})
	if prepErr != nil {
		return nil, nil, nil, prepErr
	}
	return plan.Body, supWarns, plan.Warnings, nil
}

func chatHasToolCallMissingReasoning(chat map[string]any) bool {
	msgs, _ := chat["messages"].([]any)
	for _, rawM := range msgs {
		msg, ok := rawM.(map[string]any)
		if !ok || msg["role"] != "assistant" {
			continue
		}
		calls, _ := msg["tool_calls"].([]any)
		if len(calls) == 0 {
			continue
		}
		rc, _ := msg["reasoning_content"].(string)
		if rc == "" {
			return true
		}
	}
	return false
}

// CheckChatReasoningHistory enforces a supplier's ReasoningHistory rule on direct
// Chat Completions requests when assistant tool-call turns lack reasoning_content.
func CheckChatReasoningHistory(m *manifest.Manifest, protocol, upstreamModel string, body map[string]any) ([]string, error) {
	beh := ManifestBehavior(m)
	if beh == nil || beh.ReasoningHistory == nil || beh.ReasoningHistory.RequireOnToolCalls == nil || body == nil {
		return nil, nil
	}
	if !beh.ReasoningHistory.RequireOnToolCalls(protocol, upstreamModel, body) || !chatHasToolCallMissingReasoning(body) {
		return nil, nil
	}
	if beh.ReasoningHistory.DisableThinkingForTurn != nil {
		cp := maps.Clone(body)
		if warnMsg, ok := beh.ReasoningHistory.DisableThinkingForTurn(protocol, upstreamModel, cp); ok {
			maps.Copy(body, cp)
			if cp["reasoning_effort"] == nil {
				delete(body, "reasoning_effort")
			}
			return []string{warnMsg}, nil
		}
	}
	return nil, ErrThinkingToolHistory
}
