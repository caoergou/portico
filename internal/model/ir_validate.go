package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// ErrIRChannelInput indicates an S7 shared-credential state violation or a
// modality disallowed by the target channel policy.
var ErrIRChannelInput = errors.New("unsupported input for the configured model channel")

// ErrIRImageInputDisabled indicates an image part was supplied to a channel with image input disabled.
var ErrIRImageInputDisabled = errors.New("image input is disabled")

// ArbitrateDialectExt enforces P6 on DialectExt:
//   - Same-dialect (target == ext.Origin): all validated extensions are allowed with zero warnings.
//   - Cross-dialect (target != ext.Origin): any StrictFields entry not covered by allowedParams
//     fails closed with *TranslationError / *ResponsesTranslationError; VendorFields and
//     CosmeticWarnings are emitted as deduplicated X-Tollarch-Compat-Warnings.
func ArbitrateDialectExt(ext DialectExt, target Protocol, allowedParams ...string) ([]string, error) {
	normTarget := NormalizeProtocol(string(target))
	if normTarget == ProtocolMock {
		normTarget = ProtocolChat
	}
	normOrigin := NormalizeProtocol(string(ext.Origin))
	if normOrigin == "" || normOrigin == normTarget {
		return nil, nil
	}
	for _, sf := range ext.StrictFields {
		if sf.Name != "" && slices.Contains(allowedParams, sf.Name) {
			continue
		}
		if sf.Name != "" && ext.VendorFields != nil {
			if _, isVendor := ext.VendorFields[sf.Name]; isVendor {
				continue
			}
		}
		msg := sf.Reason
		if sf.Feature != "" {
			msg = "cannot translate " + sf.Feature + " to " + ProtocolDisplayName(normTarget)
		} else if msg == "" {
			msg = fmt.Sprintf("cannot translate %s to %s", sf.Name, ProtocolDisplayName(normTarget))
		}
		if normTarget == ProtocolResponses || (normOrigin == ProtocolResponses && normTarget == ProtocolMessages) {
			code := sf.Code
			if code == "" {
				code = "unsupported_feature"
			}
			return nil, &ResponsesTranslationError{
				StatusCode: 400,
				Code:       code,
				Field:      sf.Name,
				Message:    msg,
			}
		}
		return nil, NewTranslationError(msg)
	}
	var warns []string
	for k := range ext.VendorFields {
		if !slices.Contains(allowedParams, k) {
			warns = appendUniqueWarning(warns, WarnAutoStrippedVendorParamPrefix+k)
		}
	}
	for _, w := range ext.CosmeticWarnings {
		warns = appendUniqueWarning(warns, w)
	}
	return warns, nil
}

// ValidateIRS7AndModalities enforces S7 shared-credential provider-state prohibitions
// and channel input modality allowlists uniformly across any CanonicalRequest.
func ValidateIRS7AndModalities(ir *CanonicalRequest, allowedModalities []string) error {
	if ir == nil {
		return fmt.Errorf("%w: nil canonical request", ErrIRChannelInput)
	}
	if err := CheckIRClips(ir, allowedModalities); err != nil {
		return err
	}
	if len(ir.ProhibitedStateRefs) > 0 {
		return fmt.Errorf("%w: %s requires provider-side state; send the input inline", ErrIRChannelInput, ir.ProhibitedStateRefs[0])
	}
	for _, tool := range ir.Tools {
		if err := validateIRToolS7(tool); err != nil {
			return err
		}
	}
	if ir.ToolChoice != nil {
		for _, tool := range ir.ToolChoice.AllowedTools {
			if err := validateIRToolS7(tool); err != nil {
				return err
			}
		}
	}
	for _, p := range ir.System {
		if err := validateIRPartModality(p, allowedModalities); err != nil {
			return err
		}
	}
	for _, turn := range ir.Turns {
		for _, p := range turn.Parts {
			if err := validateIRPartModality(p, allowedModalities); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateIRToolS7(t IRTool) error {
	switch t.Kind {
	case ToolKindToolSearch:
		if t.Execution != "client" {
			return fmt.Errorf("%w: only client-executed tool_search is supported", ErrIRChannelInput)
		}
	case ToolKindHostedOther:
		return fmt.Errorf("%w: unsupported hosted tool %q for a shared channel", ErrIRChannelInput, t.Name)
	case ToolKindNamespace:
		for _, nested := range t.Nested {
			if err := validateIRToolS7(nested); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateIRPartModality(p IRPart, allowedModalities []string) error {
	if p.Kind == PartMedia && p.Clip == nil { // CheckIRClips has checked the clips
		if allowedModalities != nil {
			switch p.Modality {
			case ModalityImage:
				if !slices.Contains(allowedModalities, "image") {
					return fmt.Errorf("%w: %w", ErrIRChannelInput, ErrIRImageInputDisabled)
				}
			case ModalityAudio:
				if !slices.Contains(allowedModalities, "audio") {
					return fmt.Errorf("%w: audio input is outside the channel's declared input modalities", ErrIRChannelInput)
				}
			case ModalityDocument:
				if len(p.SubParts) == 0 && !slices.Contains(allowedModalities, "pdf") && !slices.Contains(allowedModalities, "document") {
					return fmt.Errorf("%w: document input is outside the channel's declared input modalities", ErrIRChannelInput)
				}
			default:
				return fmt.Errorf("%w: media block is outside the channel's declared input modalities", ErrIRChannelInput)
			}
		}
		for _, sub := range p.SubParts {
			if err := validateIRPartModality(sub, allowedModalities); err != nil {
				return err
			}
		}
	}
	if p.Kind == PartToolResult {
		for _, sub := range p.Content {
			if err := validateIRPartModality(sub, allowedModalities); err != nil {
				return err
			}
		}
		for _, t := range p.Tools {
			if err := validateIRToolS7(t); err != nil {
				return err
			}
		}
	}
	return nil
}

// IsClientExecuted reports whether all tools and options on ir execute on the client
// rather than triggering provider-hosted side effects.
func (r *CanonicalRequest) IsClientExecuted() bool {
	if r == nil || r.HasHostedTools || len(r.ProhibitedStateRefs) > 0 {
		return false
	}
	return allToolsClientExecuted(r.Tools)
}

func allToolsClientExecuted(tools []IRTool) bool {
	for _, t := range tools {
		switch t.Kind {
		case ToolKindFunction, ToolKindCustom, ToolKindLocalShell:
		case ToolKindToolSearch:
			if t.Execution != "client" {
				return false
			}
		case ToolKindNamespace:
			if !allToolsClientExecuted(t.Nested) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// HasBoundHistory reports whether ir carries raw unsealed provider-bound reasoning
// signatures or provider-side conversation references that bind it to a single deployment.
// Gateway-authenticated tollarch:rs1 envelopes remain portable across failover candidates.
func (r *CanonicalRequest) HasBoundHistory() bool {
	if r == nil {
		return false
	}
	for _, ref := range r.ProhibitedStateRefs {
		if ref == "previous_response_id" || ref == "conversation" || ref == "item_reference" {
			return true
		}
	}
	for _, p := range r.System {
		if partHasRawBoundSignature(p) {
			return true
		}
	}
	for _, turn := range r.Turns {
		for _, p := range turn.Parts {
			if partHasRawBoundSignature(p) {
				return true
			}
		}
	}
	return false
}

func partHasRawBoundSignature(p IRPart) bool {
	if p.Kind == PartReasoning && p.SealedOrRawData != "" && !IsReasoningEnvelope(p.SealedOrRawData) {
		return true
	}
	if p.ThoughtSignature != "" && !IsReasoningEnvelope(p.ThoughtSignature) {
		return true
	}
	for _, sub := range p.SubParts {
		if partHasRawBoundSignature(sub) {
			return true
		}
	}
	for _, sub := range p.Content {
		if partHasRawBoundSignature(sub) {
			return true
		}
	}
	return false
}

// IsReplayable reports whether ir can safely fail over to another candidate deployment (P1).
func (r *CanonicalRequest) IsReplayable() bool {
	return r != nil && r.IsClientExecuted() && !r.HasBoundHistory()
}

// IsCostBoundable reports whether the request payload contains all billed input. The
// tokens of a clip do not follow from it: see HasClip.
func (r *CanonicalRequest) IsCostBoundable() bool {
	return r != nil && r.IsClientExecuted() && !r.HasServerStateItems && len(r.ProhibitedStateRefs) == 0
}

// Only split at authenticated separators, never at newlines inside a part.
// Use the current visible text so an edit or redaction cannot be undone.
func (part *IRPart) restoreSummaryParts(env *ReasoningEnvelopePayload) {
	if env.Kind != ReasoningKindOpenAIEncrypted || env.SummaryBreaks == nil || len(part.Summary) != 0 {
		return
	}
	var parts []string
	start := 0
	for _, end := range *env.SummaryBreaks {
		if end < start || end >= len(part.Thinking) || part.Thinking[end] != '\n' {
			return
		}
		parts = append(parts, part.Thinking[start:end])
		start = end + 1
	}
	part.Summary = append(parts, part.Thinking[start:])
}

// NormalizeIRReasoningWithScope performs candidate- and scope-bound tollarch:rs1
// reasoning envelope normalization on a deep copy of ir.
func NormalizeIRReasoningWithScope(ir *CanonicalRequest, targetProviderFamily, targetModelID string, scope ReasoningScope) (*CanonicalRequest, EnvelopeAction, []string) {
	if ir == nil {
		return nil, EnvelopeActionNone, nil
	}
	out := ir.Clone()
	action := EnvelopeActionNone
	var warnings []string
	record := func(next EnvelopeAction) {
		switch next {
		case EnvelopeActionStripped:
			action = EnvelopeActionStripped
			warnings = appendUniqueWarning(warnings, WarnStrippedForeignReasoningEnvelope)
		case EnvelopeActionUnwrapped:
			if action == EnvelopeActionNone {
				action = EnvelopeActionUnwrapped
			}
		}
	}

	normalize := func(parts []IRPart) []IRPart {
		if len(parts) == 0 {
			return parts
		}
		cleaned := make([]IRPart, 0, len(parts))
		for _, part := range parts {
			switch part.Kind {
			case PartReasoning:
				if !IsReasoningEnvelope(part.SealedOrRawData) {
					cleaned = append(cleaned, part)
					continue
				}
				env, act, err := OpenReasoningEnvelopeWithScope(part.SealedOrRawData, targetProviderFamily, targetModelID, scope)
				if err == nil && act == EnvelopeActionUnwrapped && env != nil {
					part.CarrierKind = env.Kind
					part.SealedOrRawData = env.RawData
					if part.Thinking == "" && env.Thinking != "" {
						part.Thinking = env.Thinking
					}
					part.restoreSummaryParts(env)
					record(EnvelopeActionUnwrapped)
					cleaned = append(cleaned, part)
					continue
				}
				part.SealedOrRawData = ""
				record(EnvelopeActionStripped)
				// Keep human-readable summary/thinking text if present; drop opaque-only redacted shells.
				if !part.Redacted && (part.Thinking != "" || len(part.Summary) > 0) {
					cleaned = append(cleaned, part)
				}
			default:
				// A raw signature already binds the route. Only unwrap envelopes,
				// even when the request contains both forms.
				if IsReasoningEnvelope(part.ThoughtSignature) {
					env, act, err := OpenReasoningEnvelopeWithScope(part.ThoughtSignature, targetProviderFamily, targetModelID, scope)
					if err == nil && act == EnvelopeActionUnwrapped && env != nil && env.Kind == ReasoningKindGeminiThoughtSig {
						part.ThoughtSignature = env.RawData
						record(EnvelopeActionUnwrapped)
					} else {
						part.ThoughtSignature = ""
						record(EnvelopeActionStripped)
					}
				}
				cleaned = append(cleaned, part)
			}
		}
		return cleaned
	}
	out.System = normalize(out.System)
	for ti := range out.Turns {
		out.Turns[ti].Parts = normalize(out.Turns[ti].Parts)
	}
	return out, action, warnings
}

// IRStringVisitor inspects one text/argument string on CanonicalRequest during GUARD1b checks.
type IRStringVisitor func(text string) (redacted string, changed bool, blocked bool, err error)

// Fields of a message or content block that are part of the protocol. Identifiers
// must keep matching each other, and signatures and ciphertext break when changed.
var (
	protocolFields = []string{
		"type", "role", "status", "id", "call_id", "tool_use_id", "tool_call_id", "file_id",
		"signature", "thoughtSignature", "thought_signature", "encrypted_content", "encrypted_index",
		"cache_control", "tools",
		"tc_type", "raw_field", // set by the Chat decoder
	}
	toolNameFields = []string{"name", "namespace", "server_name"}
	// These hold more protocol objects. Any other field holds the caller's content.
	protocolContainers = []string{
		"content", "source", "citations", "parts", "thinking_blocks", "reasoning_details", "msg_extras",
		"executableCode", "executable_code", "codeExecutionResult", "code_execution_result",
		"inlineData", "inline_data", "fileData", "file_data",
	}
)

// redactProtocolValue checks the content inside a protocol object or a list of
// them, in place. parent is the field that holds v.
func redactProtocolValue(v any, parent string, isPart bool, visit IRStringVisitor) (any, bool, error) {
	switch node := v.(type) {
	case []any:
		for i, item := range node {
			next, blocked, err := redactProtocolValue(item, parent, isPart, visit)
			if blocked || err != nil {
				return nil, blocked, err
			}
			node[i] = next
		}
		return node, false, nil
	case map[string]any:
		if IsGeminiClip(node) { // in the result of a tool
			return redactClip(node, "", visit)
		}
		fileBytes := parent == "inlineData" || parent == "inline_data" ||
			parent == "source" && node["type"] == "base64" || node["type"] == "redacted_thinking"
		for k, item := range node {
			if strings.HasPrefix(k, "_") || slices.Contains(protocolFields, k) ||
				isPart && slices.Contains(toolNameFields, k) || k == "data" && fileBytes {
				continue
			}
			var next any
			var blocked bool
			var err error
			if slices.Contains(protocolContainers, k) {
				// The extras of a Chat system message are message fields, not part fields.
				next, blocked, err = redactProtocolValue(item, k, isPart && k != "msg_extras", visit)
			} else {
				next, blocked, err = RedactJSONValue(item, visit)
			}
			if blocked || err != nil {
				return nil, blocked, err
			}
			node[k] = next
		}
		return node, false, nil
	}
	return RedactJSONValue(v, visit)
}

// RedactJSONValue returns a copy of v with every string, number and object name
// checked. A number that matches becomes a string, as in nested tool arguments.
func RedactJSONValue(v any, visit IRStringVisitor) (any, bool, error) {
	switch node := v.(type) {
	case string:
		next, changed, blocked, err := visit(node)
		if blocked || err != nil || !changed {
			return v, blocked, err
		}
		return next, false, nil
	case float64, json.Number:
		text := fmt.Sprint(node)
		if f, ok := node.(float64); ok {
			text = strconv.FormatFloat(f, 'f', -1, 64)
		}
		next, changed, blocked, err := visit(text)
		if blocked || err != nil || !changed {
			return v, blocked, err
		}
		return next, false, nil
	case map[string]any:
		if node == nil {
			return v, false, nil
		}
		out := make(map[string]any, len(node))
		for k, item := range node {
			name, changed, blocked, err := visit(k)
			if blocked || err != nil {
				return nil, blocked, err
			}
			if !changed {
				name = k
			}
			if _, taken := out[name]; taken {
				return nil, false, errors.New("two object names redact to the same text")
			}
			next, blocked, err := RedactJSONValue(item, visit)
			if blocked || err != nil {
				return nil, blocked, err
			}
			out[name] = next
		}
		return out, false, nil
	case []any:
		if node == nil {
			return v, false, nil
		}
		out := make([]any, len(node))
		for i, item := range node {
			next, blocked, err := RedactJSONValue(item, visit)
			if blocked || err != nil {
				return nil, blocked, err
			}
			out[i] = next
		}
		return out, false, nil
	}
	return v, false, nil
}

// RedactIRStrings runs GUARD1b secret inspection/redaction over semantic text,
// tool arguments, tool outputs, decision inputs, and the content held in the
// extension fields of messages and blocks—never touching binary base64 media
// payloads (PartMedia.Data), cryptographic reasoning envelopes or identifiers.
// The extension fields matter because same-dialect encoding sends them as received.
func RedactIRStrings(ir *CanonicalRequest, visit IRStringVisitor) (*CanonicalRequest, int, bool, error) {
	if ir == nil || visit == nil {
		return ir, 0, false, nil
	}
	out := ir.Clone()
	redactedCount := 0
	// seen maps the parsed texts of the current message to their result, so that a
	// second copy in an extension field is replaced but not counted again.
	seen := map[string]string{}

	apply := func(dst *string) (bool, error) {
		if dst == nil || *dst == "" {
			return false, nil
		}
		original := *dst
		next, changed, blocked, err := visit(original)
		if err != nil || blocked {
			return true, err
		}
		if changed {
			*dst = next
			redactedCount++
		}
		seen[original] = *dst
		return false, nil
	}
	visitCopy := func(text string) (string, bool, bool, error) {
		if known, ok := seen[text]; ok {
			return known, known != text, false, nil
		}
		next, changed, blocked, err := visit(text)
		if changed && !blocked && err == nil {
			redactedCount++
		}
		return next, changed, blocked, err
	}
	applyExt := func(fields map[string]any, isPart bool) (bool, error) {
		_, blocked, err := redactProtocolValue(fields, "", isPart, visitCopy)
		return blocked || err != nil, err
	}

	var walkParts func(parts []IRPart) (bool, error)
	walkParts = func(parts []IRPart) (bool, error) {
		for i := range parts {
			p := &parts[i]
			switch p.Kind {
			case PartText:
				if stop, err := apply(&p.Text); stop {
					return true, err
				}
			case PartMedia:
				if _, blocked, err := redactClip(p.Clip, "", visitCopy); blocked || err != nil {
					return true, err
				}
				if p.SourceKind == MediaSourceText {
					if stop, err := apply(&p.Data); stop {
						return true, err
					}
				}
				if stop, err := apply(&p.Title); stop {
					return true, err
				}
				if stop, err := apply(&p.Context); stop {
					return true, err
				}
				if stop, err := walkParts(p.SubParts); stop {
					return true, err
				}
			case PartToolCall:
				if stop, err := apply(&p.ArgumentsJSON); stop {
					return true, err
				}
				if stop, err := apply(&p.CustomInput); stop {
					return true, err
				}
			case PartToolResult:
				if stop, err := apply(&p.Text); stop {
					return true, err
				}
				if stop, err := walkParts(p.Content); stop {
					return true, err
				}
				if p.Ext.Origin == ProtocolGemini && p.Text != "" && p.Text != "null" {
					delete(p.Ext.SafeFields, "response") // the encoder rebuilds it from Text
				}
			case PartReasoning:
				if stop, err := apply(&p.Thinking); stop {
					return true, err
				}
				// The Chat encoder sends this field as plain reasoning text.
				if p.CarrierKind == ReasoningKindChatReasoningContent && !IsReasoningEnvelope(p.SealedOrRawData) {
					next, changed, stop, err := visitCopy(p.SealedOrRawData)
					if stop || err != nil {
						return true, err
					}
					if changed {
						p.SealedOrRawData = next
					}
				}
				for si := range p.Summary {
					if stop, err := apply(&p.Summary[si]); stop {
						return true, err
					}
				}
			}
			if stop, err := applyExt(p.Ext.SafeFields, true); stop {
				return true, err
			}
		}
		return false, nil
	}

	if out.Output != nil && out.Output.Decision != nil {
		// The prompts only repeat the spec, so they are rendered again instead of checked.
		spec := out.Output.Decision
		fields := []*string{&spec.Input, &spec.Context}
		for i := range spec.Options {
			fields = append(fields, &spec.Options[i])
		}
		for i := range spec.Rubric {
			fields = append(fields, &spec.Rubric[i].Name, &spec.Rubric[i].Description)
		}
		for _, field := range fields {
			if stop, err := apply(field); stop {
				return nil, redactedCount, true, err
			}
		}
		if refreshDecision(out) {
			return out, redactedCount, false, nil
		}
	}
	// Gemini accepts a whole request in this field and sends it unparsed.
	for _, key := range []string{"generateContentRequest", "generate_content_request"} {
		if nested, ok := out.Ext.SafeFields[key].(map[string]any); ok {
			rest, links := TakeClipLinks(nested)
			next, blocked, err := RedactJSONValue(rest, visitCopy)
			if blocked || err != nil {
				return nil, redactedCount, true, err
			}
			if !links.PutBack(next.(map[string]any)) {
				return nil, redactedCount, true, errors.New("the link to a clip was replaced")
			}
			out.Ext.SafeFields[key] = next
		}
	}
	if stop, err := walkParts(out.System); stop {
		return nil, redactedCount, true, err
	}
	for ti := range out.Turns {
		clear(seen)
		if stop, err := walkParts(out.Turns[ti].Parts); stop {
			return nil, redactedCount, true, err
		}
		if stop, err := applyExt(out.Turns[ti].Ext.SafeFields, false); stop {
			return nil, redactedCount, true, err
		}
	}
	return out, redactedCount, false, nil
}
