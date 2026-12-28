package model

import (
	"slices"
	"strings"
)

// resolveDeferredTools prepares a Messages request that uses client-side tool
// search for a protocol without it. Anthropic keeps a tool marked defer_loading
// out of the model's context until a tool_reference names it. Here such a tool
// is left out until then, and the reference becomes a sentence in the tool
// result, so the model sees the same tools. Other requests are returned as is.
func resolveDeferredTools(ir *CanonicalRequest) (*CanonicalRequest, error) {
	isReference := func(p IRPart) bool { return p.ServerToolKind == "tool_reference" }
	hasReference := func(t IRTurn) bool {
		return slices.ContainsFunc(t.Parts, func(p IRPart) bool { return slices.ContainsFunc(p.Content, isReference) })
	}
	if ir.OriginProtocol != ProtocolMessages || (!slices.ContainsFunc(ir.Tools, func(t IRTool) bool { return t.DeferLoading }) &&
		!slices.ContainsFunc(ir.Turns, hasReference)) {
		return ir, nil
	}
	out := ir.Clone()
	loaded := map[string]bool{}
	if out.ToolChoice != nil {
		loaded[out.ToolChoice.Name] = true
	}
	for i := range out.Turns {
		for j := range out.Turns[i].Parts {
			result := &out.Turns[i].Parts[j]
			if result.Kind != PartToolResult || !slices.ContainsFunc(result.Content, isReference) {
				continue
			}
			var text strings.Builder
			for k, p := range result.Content {
				if isReference(p) {
					name, _ := p.Ext.SafeFields["tool_name"].(string)
					if name == "" {
						return nil, NewTranslationError("tool_reference requires tool_name")
					}
					loaded[name] = true
					p = IRPart{Kind: PartText, Text: "Tool " + name + " is now available.\n"}
					result.Content[k] = p
				}
				if p.Kind == PartText {
					text.WriteString(p.Text)
				}
			}
			result.Text = text.String()
		}
	}
	out.Tools = slices.DeleteFunc(out.Tools, func(t IRTool) bool { return t.DeferLoading && !loaded[t.Name] })
	if len(out.Tools) == 0 && len(ir.Tools) > 0 {
		return nil, NewTranslationError("at least one tool must be available without defer_loading")
	}
	for i := range out.Tools {
		out.Tools[i].DeferLoading = false
	}
	return out, nil
}
