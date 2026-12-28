package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/pricing"
)

type responsesProtocolCodec struct{}

func init() {
	RegisterProtocolCodec(responsesProtocolCodec{})
}

func (responsesProtocolCodec) Protocol() Protocol { return ProtocolResponses }

func (c responsesProtocolCodec) DecodeRequest(body map[string]any, headers http.Header) (*CanonicalRequest, error) {
	return c.DecodeRequestWithOptions(body, headers, IRDecodeOptions{})
}

func (responsesProtocolCodec) DecodeRequestWithOptions(body map[string]any, headers http.Header, opts IRDecodeOptions) (*CanonicalRequest, error) {
	if body == nil {
		return nil, NewTranslationError("request body is required")
	}
	ir := &CanonicalRequest{
		OriginProtocol:     ProtocolResponses,
		IncludeStreamUsage: true,
		Ext: DialectExt{
			Origin:       ProtocolResponses,
			OriginVendor: opts.OriginVendor,
			Headers:      map[string]string{},
			SafeFields:   map[string]any{},
			VendorFields: map[string]any{},
		},
	}
	if headers != nil {
		if beta := headers.Get("OpenAI-Beta"); beta != "" {
			ir.Ext.Headers["OpenAI-Beta"] = beta
		}
	}
	ir.PublicModel, _ = body["model"].(string)
	if s, ok := body["stream"].(bool); ok {
		ir.Stream = s
	} else if body["stream"] != nil {
		return nil, responsesMessagesErr("invalid_request_error", "stream", "stream must be a boolean")
	}

	for _, key := range []string{"previous_response_id", "conversation", "prompt"} {
		if body[key] != nil {
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, key)
		}
	}
	for _, key := range []string{"store", "background"} {
		if val, present := body[key]; present && val != false {
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, key)
		}
	}

	for key, val := range body {
		switch key {
		case "model", "input", "instructions", "reasoning", "text", "temperature", "top_p", "max_output_tokens",
			"tools", "tool_choice", "parallel_tool_calls", "include", "stream", "stream_options",
			"store", "background", "previous_response_id", "conversation", "prompt", "metadata", "user":
		case "max_tool_calls", "client_metadata", "service_tier", "truncation", "top_logprobs",
			"prompt_cache_key", "prompt_cache_retention", "safety_identifier":
			if val != nil {
				ir.Ext.SafeFields[key] = val
			}
		case "context_management":
			if val != nil {
				ir.HasServerStateItems = true
				ir.Ext.SafeFields[key] = val
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    key,
					Feature: key,
					Code:    "unsupported_feature",
					Reason:  "Responses context_management cannot be translated across protocols",
				})
			}
		default:
			if slices.Contains(opts.AllowedParams, key) {
				if val != nil {
					ir.Ext.SafeFields[key] = val
					if slices.Contains(opts.VendorOnlyParams, key) {
						ir.Ext.VendorFields[key] = val
					} else {
						ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
							Name:    key,
							Feature: key,
							Code:    "unsupported_feature",
							Reason:  fmt.Sprintf("Responses field %q cannot be translated across protocols", key),
						})
					}
				}
				continue
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, key)
		}
	}

	if inst, ok := body["instructions"].(string); ok && inst != "" {
		ir.System = append(ir.System, IRPart{Kind: PartText, Text: inst})
	}
	if limRaw := body["max_output_tokens"]; limRaw != nil {
		lim, err := parsePositiveInt(limRaw)
		if err != nil {
			return nil, responsesMessagesErr("invalid_request_error", "max_output_tokens", "max_output_tokens "+err.Error())
		}
		ir.Sampling.MaxOutputTokens = &lim
	}
	if t, ok := toFloat64Ptr(body["temperature"]); ok {
		ir.Sampling.Temperature = t
	}
	if p, ok := toFloat64Ptr(body["top_p"]); ok {
		ir.Sampling.TopP = p
	}
	if ptc, ok := body["parallel_tool_calls"].(bool); ok {
		ir.Sampling.ParallelToolCalls = &ptc
	}
	if u, ok := body["user"].(string); ok {
		ir.User = u
	}
	if meta, ok := body["metadata"].(map[string]any); ok {
		ir.Metadata = map[string]string{}
		for mk, mv := range meta {
			if ms, isStr := mv.(string); isStr {
				ir.Metadata[mk] = ms
			}
		}
		ir.Ext.SafeFields["raw_metadata"] = DeepCopyBody(meta)
	}

	if inc, ok := body["include"].([]any); ok {
		ir.Ext.SafeFields["include"] = slices.Clone(inc)
		for _, item := range inc {
			if s, _ := item.(string); s == "reasoning.encrypted_content" {
				if ir.Sampling.Reasoning == nil {
					ir.Sampling.Reasoning = &IRReasoningConfig{}
				}
				ir.Sampling.Reasoning.IncludeEncrypted = true
			}
		}
	}
	if rm, ok := body["reasoning"].(map[string]any); ok {
		if ir.Sampling.Reasoning == nil {
			ir.Sampling.Reasoning = &IRReasoningConfig{}
		}
		ir.Sampling.Reasoning.Mode = "effort"
		ir.Sampling.Reasoning.Effort, _ = rm["effort"].(string)
		ir.Sampling.Reasoning.Summary, _ = rm["summary"].(string)
		for _, bk := range []string{"budget_tokens", "max_tokens"} {
			if rawB, has := rm[bk]; has && rawB != nil {
				if bVal, bErr := parsePositiveInt(rawB); bErr == nil {
					ir.Sampling.Reasoning.BudgetTokens = &bVal
				}
				break
			}
		}
		ir.Ext.SafeFields["raw_reasoning"] = DeepCopyBody(rm)
	}

	if textObj, ok := body["text"].(map[string]any); ok {
		oc, err := decodeResponsesTextConfig(textObj)
		if err != nil {
			return nil, err
		}
		ir.Output = oc
		ir.Ext.SafeFields["raw_text"] = DeepCopyBody(textObj)
	}

	if rawTools := body["tools"]; rawTools != nil {
		tools, hosted, s7Refs, err := decodeResponsesTools(rawTools)
		if err != nil {
			return nil, err
		}
		ir.Tools = tools
		if hosted {
			ir.HasHostedTools = true
		}
		ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
	}
	if rawChoice := body["tool_choice"]; rawChoice != nil {
		tc, s7Refs, err := decodeResponsesToolChoice(rawChoice)
		if err != nil {
			return nil, err
		}
		ir.ToolChoice = tc
		ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
	}

	switch inVal := body["input"].(type) {
	case string:
		ir.Turns = append(ir.Turns, IRTurn{
			Role:  RoleUser,
			Parts: []IRPart{{Kind: PartText, Text: inVal}},
		})
		ir.Ext.SafeFields["input_was_string"] = true
	case []any:
		if err := decodeResponsesInputItems(ir, inVal); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: Responses requires an inline string or list of input items", ErrIRChannelInput)
	}

	return ir, nil
}

func (responsesProtocolCodec) EncodeRequest(ir *CanonicalRequest, opts IREncodeOptions) (*IREncodedPlan, error) {
	if ir == nil {
		return nil, NewTranslationError("nil canonical request")
	}
	ir, err := resolveDeferredTools(ir)
	if err != nil {
		return nil, err
	}
	respAllowed := append(slices.Clone(opts.AllowedParams),
		"service_tier", "prompt_cache_key", "prompt_cache_retention", "safety_identifier",
	)
	warns, err := ArbitrateDialectExt(ir.Ext, ProtocolResponses, respAllowed...)
	if err != nil {
		return nil, err
	}

	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}
	out := map[string]any{
		"store": false,
	}
	if ir.OriginProtocol == ProtocolResponses {
		for k, v := range ir.Ext.SafeFields {
			switch k {
			case "raw_metadata", "raw_reasoning", "raw_text", "input_was_string":
				continue
			default:
				out[k] = v
			}
		}
	} else if ir.OriginProtocol == ProtocolChat && ir.Ext.SafeFields != nil {
		for _, k := range []string{"service_tier", "prompt_cache_key", "prompt_cache_retention", "safety_identifier"} {
			if v, has := ir.Ext.SafeFields[k]; has && v != nil {
				out[k] = v
			}
		}
	}
	if targetModel != "" {
		out["model"] = targetModel
	}
	if ir.Stream {
		out["stream"] = true
	}

	idCodec := NewToolIDCodec()
	nsCodec := NewNamespaceToolCodec()
	includeEncrypted := false
	thinkingActive := false

	if len(ir.System) > 0 {
		var sysBuf strings.Builder
		for _, sp := range ir.System {
			if sp.Cache != nil && ir.OriginProtocol != ProtocolResponses {
				warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
			}
			if len(sp.Citations) > 0 && ir.OriginProtocol != ProtocolResponses {
				return nil, responsesMessagesErr("unsupported_feature", "system.citations", "citations cannot be represented on OpenAI Responses")
			}
			if sp.Kind == PartText && sp.Text != "" {
				if sysBuf.Len() > 0 {
					sysBuf.WriteString("\n\n")
				}
				sysBuf.WriteString(sp.Text)
			} else if sp.Kind != PartText && ir.OriginProtocol != ProtocolResponses {
				return nil, responsesMessagesErr("unsupported_feature", "system."+string(sp.Kind), "non-text system block cannot be represented on OpenAI Responses")
			}
		}
		if sysBuf.Len() > 0 {
			out["instructions"] = sysBuf.String()
		}
	}

	if ir.OriginProtocol != ProtocolResponses {
		if len(ir.Sampling.StopSequences) > 0 {
			stopField := "stop"
			switch ir.OriginProtocol {
			case ProtocolMessages:
				stopField = "stop_sequences"
			case ProtocolGemini:
				stopField = "generationConfig.stopSequences"
			}
			return nil, responsesMessagesErr("unsupported_feature", stopField, "stop sequences cannot be represented on OpenAI Responses")
		}
		if ir.Sampling.TopK != nil {
			tkField := "top_k"
			if ir.OriginProtocol == ProtocolGemini {
				tkField = "generationConfig.topK"
			}
			return nil, responsesMessagesErr("unsupported_feature", tkField, "top_k cannot be represented on OpenAI Responses")
		}
		if ir.Sampling.PresencePenalty != nil {
			return nil, responsesMessagesErr("unsupported_feature", "presence_penalty", "presence_penalty cannot be represented on OpenAI Responses")
		}
		if ir.Sampling.FrequencyPenalty != nil {
			return nil, responsesMessagesErr("unsupported_feature", "frequency_penalty", "frequency_penalty cannot be represented on OpenAI Responses")
		}
		if ir.Sampling.Seed != nil {
			return nil, responsesMessagesErr("unsupported_feature", "seed", "seed cannot be represented on OpenAI Responses")
		}
	}
	if ir.Sampling.MaxOutputTokens != nil {
		out["max_output_tokens"] = *ir.Sampling.MaxOutputTokens
	}
	if ir.Sampling.Temperature != nil {
		out["temperature"] = *ir.Sampling.Temperature
	}
	if ir.Sampling.TopP != nil {
		out["top_p"] = *ir.Sampling.TopP
	}
	if ir.Sampling.ParallelToolCalls != nil {
		out["parallel_tool_calls"] = *ir.Sampling.ParallelToolCalls
	}
	if ir.User != "" {
		out["user"] = ir.User
	}
	if ir.OriginProtocol == ProtocolResponses && ir.Ext.SafeFields["raw_metadata"] != nil {
		out["metadata"] = ir.Ext.SafeFields["raw_metadata"]
	} else if len(ir.Metadata) > 0 {
		if ir.OriginProtocol == ProtocolMessages {
			for k, v := range ir.Metadata {
				if k != "user_id" {
					return nil, responsesMessagesErr("unsupported_feature", "metadata."+k, "unsupported metadata."+k+" on Responses upstream")
				}
				if v != "" {
					out["user"] = v
				}
			}
		} else {
			m := make(map[string]any, len(ir.Metadata))
			for k, v := range ir.Metadata {
				m[k] = v
			}
			out["metadata"] = m
		}
	}

	if ir.OriginProtocol == ProtocolResponses && ir.Ext.SafeFields["raw_reasoning"] != nil {
		out["reasoning"] = ir.Ext.SafeFields["raw_reasoning"]
	} else if ir.Sampling.Reasoning != nil {
		switch ir.Sampling.Reasoning.Mode {
		case "disabled":
			// 显式关闭思考时不发送 reasoning 字段。
		default:
			rc := map[string]any{}
			if ir.Sampling.Reasoning.Effort != "" {
				rc["effort"] = ir.Sampling.Reasoning.Effort
				if ir.Sampling.Reasoning.Effort != "none" {
					thinkingActive = true
					includeEncrypted = true
				}
			} else if ir.Sampling.Reasoning.BudgetTokens != nil && *ir.Sampling.Reasoning.BudgetTokens > 0 {
				thinkingActive = true
				includeEncrypted = true
				rc["effort"] = irBudgetToResponsesEffort(*ir.Sampling.Reasoning.BudgetTokens)
			} else if ir.Sampling.Reasoning.Mode == "enabled" || ir.Sampling.Reasoning.Mode == "adaptive" {
				thinkingActive = true
				includeEncrypted = true
				rc["effort"] = "medium"
			}
			if len(rc) > 0 {
				if ir.Sampling.Reasoning.Summary != "" {
					rc["summary"] = ir.Sampling.Reasoning.Summary
				} else {
					rc["summary"] = "auto"
				}
				out["reasoning"] = rc
			}
			if ir.Sampling.Reasoning.IncludeEncrypted {
				includeEncrypted = true
			}
		}
	}

	// 当跨协议启用思考且存在非 1 的 temperature 或 top_p 时自动剥离并发出兼容警告。
	if thinkingActive && ir.OriginProtocol != ProtocolResponses {
		stripped := false
		if rawTemp, ok := out["temperature"]; ok && rawTemp != nil && !isNumericOne(rawTemp) {
			delete(out, "temperature")
			stripped = true
		}
		if _, ok := out["top_p"]; ok {
			delete(out, "top_p")
			stripped = true
		}
		if stripped {
			warns = appendUniqueWarning(warns, WarnAutoStrippedSamplingParamsForThinking)
		}
	}

	if ir.OriginProtocol == ProtocolResponses && ir.Ext.SafeFields["raw_text"] != nil {
		out["text"] = ir.Ext.SafeFields["raw_text"]
	} else if ir.Output != nil {
		textCfg, tWarns := encodeIROutputToResponsesText(ir.Output)
		for _, tw := range tWarns {
			warns = appendUniqueWarning(warns, tw)
		}
		if textCfg != nil {
			out["text"] = textCfg
		}
	}

	if len(ir.Tools) > 0 {
		encodedTools, tWarns, tErr := encodeIRToolsToResponses(ir.Tools, ir.OriginProtocol)
		if tErr != nil {
			return nil, tErr
		}
		for _, tw := range tWarns {
			warns = appendUniqueWarning(warns, tw)
		}
		if len(encodedTools) > 0 {
			out["tools"] = encodedTools
		}
	}
	if ir.ToolChoice != nil {
		tc, ptcOverride, tcErr := encodeIRToolChoiceToResponses(ir.ToolChoice, ir.OriginProtocol)
		if tcErr != nil {
			return nil, tcErr
		}
		if tc != nil {
			out["tool_choice"] = tc
		}
		if ptcOverride != nil {
			out["parallel_tool_calls"] = *ptcOverride
		}
	}

	if ir.OriginProtocol == ProtocolResponses && ir.Ext.SafeFields["input_was_string"] == true &&
		len(ir.Turns) == 1 && ir.Turns[0].Role == RoleUser && len(ir.Turns[0].Parts) == 1 && ir.Turns[0].Parts[0].Kind == PartText {
		out["input"] = ir.Turns[0].Parts[0].Text
	} else {
		items, sawEnc, iWarns, iErr := encodeIRTurnsToResponsesItems(ir.Turns, idCodec, ir.OriginProtocol, targetModel)
		if iErr != nil {
			return nil, iErr
		}
		if sawEnc {
			includeEncrypted = true
		}
		for _, iw := range iWarns {
			warns = appendUniqueWarning(warns, iw)
		}
		if len(items) == 0 && ir.OriginProtocol != ProtocolResponses {
			return nil, responsesMessagesErr("invalid_request_error", "messages", "conversation produced no input items")
		}
		out["input"] = items
	}

	if includeEncrypted && out["include"] == nil {
		out["include"] = []string{"reasoning.encrypted_content"}
	}

	hdr := http.Header{}
	if beta := ir.Ext.Headers["OpenAI-Beta"]; beta != "" {
		hdr.Set("OpenAI-Beta", beta)
	}

	return &IREncodedPlan{
		Body:    out,
		Headers: hdr,
		State: &IRCodecState{
			OriginProtocol:      ir.OriginProtocol,
			TargetProtocol:      ProtocolResponses,
			OriginVendor:        ir.Ext.OriginVendor,
			TargetVendor:        opts.UpstreamVendor,
			PublicModel:         ir.PublicModel,
			UpstreamModel:       targetModel,
			Stream:              ir.Stream,
			IncludeUsage:        ir.IncludeStreamUsage,
			OmitFailureResponse: opts.OmitFailureResponse,
			CustomTools:         collectIRCustomToolNames(ir.Tools),
			ToolIDs:             idCodec,
			Namespaces:          nsCodec,
		},
		Warnings: warns,
	}, nil
}

func irBudgetToResponsesEffort(budget int) string {
	switch {
	case budget < 4096:
		return "low"
	case budget < 16384:
		return "medium"
	default:
		return "high"
	}
}

// Responses can send the same summary as deltas, completed text, completed
// parts and finally the complete reasoning item. Track one item until done.
type responsesSummary struct {
	text   strings.Builder
	breaks []int
}

func (s *responsesSummary) add(index int, text string, delta bool) error {
	if index < 0 || index > len(s.breaks)+1 {
		return errors.New("out-of-order Responses summary")
	}
	if index > len(s.breaks) {
		s.breaks = append(s.breaks, s.text.Len())
		s.text.WriteByte('\n')
	}
	if !delta {
		previous := s.text.String()
		if index < len(s.breaks) {
			previous = previous[:s.breaks[index]]
		}
		if index > 0 {
			previous = previous[s.breaks[index-1]+1:]
		}
		var ok bool
		text, ok = strings.CutPrefix(text, previous)
		if !ok {
			return errors.New("inconsistent Responses summary")
		}
	}
	if index < len(s.breaks) && text != "" {
		return errors.New("out-of-order Responses summary")
	}
	if s.text.Len()+len(text)+8*len(s.breaks) > 32<<20 {
		return errors.New("oversized Responses summary")
	}
	s.text.WriteString(text)
	return nil
}

func (s *responsesSummary) seal(encrypted, model string, scope ReasoningScope, stream bool) (string, error) {
	if encrypted == "" || IsReasoningEnvelope(encrypted) {
		return encrypted, nil
	}
	payload := ReasoningEnvelopePayload{
		ProviderFamily: "openai",
		ModelID:        model,
		Kind:           ReasoningKindOpenAIEncrypted,
		RawData:        encrypted,
	}
	if len(s.breaks) > 0 {
		payload.SummaryBreaks = &s.breaks
	} else if !stream {
		payload.Thinking = s.text.String()
	}
	return SealReasoningEnvelopeWithScope(payload, scope)
}

func (responsesProtocolCodec) DecodeResponse(ctx context.Context, raw []byte, state *IRCodecState) (*CanonicalResponse, error) {
	searchReport(ctx).observeResponsesSearch(raw)
	var wire responsesWireReply
	if err := json.Unmarshal(raw, &wire); err != nil || wire.ID == "" {
		if pe := inlineProviderError(http.StatusOK, raw); pe != nil {
			return nil, pe
		}
		return nil, errors.New("invalid Responses object")
	}
	switch wire.Status {
	case "completed", "incomplete", "failed", "cancelled":
	default:
		return nil, errors.New("missing Responses terminal status")
	}
	if wire.Status == "completed" && hasJSONError(wire.Error) {
		return nil, errors.New("provider did not complete the Responses request")
	}

	var parts []IRPart
	sawTool := false
	scope := ReasoningScopeFromContext(ctx)
	upModel := wire.Model
	if state != nil && state.UpstreamModel != "" {
		upModel = state.UpstreamModel
	}
	sealFam := state.sealFamily("openai")
	// OpenAI Responses encrypted_content 统一绑定到 "openai" 供应商族（除非显式为其他原生 Responses 供应商）。
	if sealFam == "" {
		sealFam = "openai"
	}

	for _, item := range wire.Output {
		switch item.Type {
		case "reasoning":
			var summary responsesSummary
			var summaries []string
			for _, sp := range item.Summary {
				if sp.Text != "" {
					if err := summary.add(len(summaries), sp.Text, false); err != nil {
						return nil, err
					}
					summaries = append(summaries, sp.Text)
				}
			}
			sealed, err := summary.seal(item.EncryptedContent, upModel, scope, false)
			if err != nil {
				return nil, err
			}
			parts = append(parts, IRPart{
				Kind:            PartReasoning,
				ID:              item.ID,
				Thinking:        summary.text.String(),
				Summary:         summaries,
				CarrierKind:     ReasoningKindOpenAIEncrypted,
				SealedOrRawData: sealed,
			})
		case "message":
			for _, cp := range item.Content {
				switch cp.Type {
				case "output_text", "text":
					parts = append(parts, IRPart{Kind: PartText, Text: cp.Text})
				case "refusal":
					txt := cp.Refusal
					if txt == "" {
						txt = cp.Text
					}
					parts = append(parts, IRPart{Kind: PartText, Text: txt, Refusal: true})
				}
			}
		case "function_call", "custom_tool_call":
			sawTool = true
			callID := item.CallID
			if state != nil && state.ToolIDs != nil && callID != "" {
				callID = state.ToolIDs.Decode(callID)
			}
			args := item.Arguments
			isCustom := item.Type == "custom_tool_call"
			if isCustom && strings.TrimSpace(args) == "" {
				b, _ := json.Marshal(map[string]any{"input": item.Input})
				args = string(b)
			}
			parts = append(parts, IRPart{
				Kind:          PartToolCall,
				ID:            callID,
				Name:          item.Name,
				ArgumentsJSON: args,
				CustomInput:   item.Input,
				IsCustom:      isCustom,
			})
		}
	}

	stop := StopEndTurn
	switch wire.Status {
	case "incomplete":
		stop = StopMaxTokens
		if wire.IncompleteDetails != nil && wire.IncompleteDetails.Reason == "content_filter" {
			stop = StopContentFilter
		}
	case "failed":
		stop = StopFailed
	case "cancelled":
		stop = StopCancelled
	default:
		if sawTool {
			stop = StopToolCalls
		}
	}

	var rawDoc map[string]any
	_ = json.Unmarshal(raw, &rawDoc)
	var rawUsage map[string]any
	if rawDoc != nil {
		rawUsage, _ = rawDoc["usage"].(map[string]any)
	}
	incReason := ""
	if wire.IncompleteDetails != nil {
		incReason = wire.IncompleteDetails.Reason
	}
	var reasoningTok *float64
	if wire.Usage != nil && validCount(wire.Usage.OutputDetails.Reasoning) {
		v := *wire.Usage.OutputDetails.Reasoning
		reasoningTok = &v
	}

	return &CanonicalResponse{
		OriginProtocol:   ProtocolResponses,
		ID:               wire.ID,
		Model:            wire.Model,
		Parts:            parts,
		StopReason:       stop,
		IncompleteReason: incReason,
		Usage:            wire.Usage.toPricingUsage(),
		ReasoningTokens:  reasoningTok,
		RawUsage:         rawUsage,
		RawBytes:         slices.Clone(raw),
		Ext:              DialectExt{Origin: ProtocolResponses, SafeFields: rawDoc},
	}, nil
}

func (responsesProtocolCodec) EncodeResponse(resp *CanonicalResponse, state *IRCodecState) ([]byte, error) {
	if resp == nil {
		return nil, errors.New("nil canonical response")
	}
	modelName := resp.Model
	if state != nil && state.PublicModel != "" {
		modelName = state.PublicModel
	}
	if resp.OriginProtocol == ProtocolResponses && resp.Ext.SafeFields != nil {
		if resp.StopReason == StopFailed && state != nil && state.OmitFailureResponse {
			var obj responseObject
			if len(resp.RawBytes) > 0 {
				_ = json.Unmarshal(resp.RawBytes, &obj)
			}
			if obj.ID == "" {
				obj.ID = resp.ID
			}
			safe := safeFailedResponse(obj)
			if state.PublicModel != "" {
				safe["model"] = state.PublicModel
			}
			return json.Marshal(safe)
		}

		// 检查是否有推理项需要写回 portico:rs1: 封包密文。
		sealedByIndex := map[int]string{}
		reasoningOrd := 0
		for _, p := range resp.Parts {
			if p.Kind == PartReasoning {
				if IsReasoningEnvelope(p.SealedOrRawData) {
					sealedByIndex[reasoningOrd] = p.SealedOrRawData
				}
				reasoningOrd++
			}
		}
		if len(sealedByIndex) == 0 && len(resp.RawBytes) > 0 {
			if state != nil && state.PublicModel != "" {
				return ProjectResponseJSON(resp.RawBytes, "openai-responses", state.PublicModel), nil
			}
			return slices.Clone(resp.RawBytes), nil
		}

		doc := DeepCopyBody(resp.Ext.SafeFields)
		if state != nil && state.PublicModel != "" {
			doc["model"] = state.PublicModel
		}
		if outArr, ok := doc["output"].([]any); ok && len(sealedByIndex) > 0 {
			rIdx := 0
			for _, rawItem := range outArr {
				im, _ := rawItem.(map[string]any)
				if im != nil && im["type"] == "reasoning" {
					if env, has := sealedByIndex[rIdx]; has {
						im["encrypted_content"] = env
					}
					rIdx++
				}
			}
		}
		return marshalNoEscape(doc)
	}

	id := resp.ID
	if id == "" || !strings.HasPrefix(id, "resp_") {
		id = fmt.Sprintf("resp_portico_%d", time.Now().UnixNano())
	}
	created := resp.CreatedAt
	if created == 0 {
		created = time.Now().Unix()
	}

	var customTools map[string]bool
	if state != nil {
		customTools = state.CustomTools
	}

	var output []any
	var msgContent []any
	flushMsg := func() {
		if len(msgContent) > 0 {
			output = append(output, map[string]any{
				"type":    "message",
				"id":      fmt.Sprintf("msg_%d", len(output)),
				"status":  "completed",
				"role":    "assistant",
				"content": msgContent,
			})
			msgContent = nil
		}
	}

	fcOrd := 0
	for idx, p := range resp.Parts {
		switch p.Kind {
		case PartReasoning:
			flushMsg()
			summaryText := p.Thinking
			if summaryText == "" && len(p.Summary) > 0 {
				summaryText = strings.Join(p.Summary, "\n")
			}
			rid := p.ID
			if rid == "" {
				rid = fmt.Sprintf("rs_%d", idx)
			}
			output = append(output, EmbedReasoningInResponses(rid, summaryText, p.SealedOrRawData))
		case PartText:
			if p.Refusal {
				msgContent = append(msgContent, map[string]any{"type": "refusal", "refusal": p.Text})
			} else {
				msgContent = append(msgContent, map[string]any{"type": "output_text", "text": p.Text, "annotations": []any{}})
			}
		case PartToolCall:
			flushMsg()
			args := p.ArgumentsJSON
			if args == "" {
				args = "{}"
			}
			callID := p.ID
			if callID == "" {
				callID = fmt.Sprintf("call_%d", fcOrd)
			}
			fcID := fmt.Sprintf("fc_%d", fcOrd)
			fcOrd++
			item := toolCallItem(fcID, callID, p.Name, args, customTools)
			if p.IsCustom && item["type"] != "custom_tool_call" {
				item = map[string]any{
					"type":    "custom_tool_call",
					"id":      fcID,
					"status":  "completed",
					"call_id": callID,
					"name":    p.Name,
					"input":   p.CustomInput,
				}
			}
			if p.Namespace != "" {
				item["namespace"] = p.Namespace
			}
			output = append(output, item)
		}
	}
	flushMsg()
	if output == nil {
		output = []any{}
	}

	status := "completed"
	var incomplete any
	switch resp.StopReason {
	case StopMaxTokens, StopIncomplete:
		status = "incomplete"
		incomplete = map[string]any{"reason": "max_output_tokens"}
	case StopContentFilter:
		status = "incomplete"
		incomplete = map[string]any{"reason": "content_filter"}
	case StopFailed:
		status = "failed"
	case StopCancelled:
		status = "cancelled"
	}

	out := map[string]any{
		"id":                 id,
		"object":             "response",
		"created_at":         created,
		"status":             status,
		"model":              modelName,
		"output":             output,
		"incomplete_details": incomplete,
		"error":              nil,
	}
	if uMap := pricingUsageToResponsesUsageMap(resp.Usage, resp.ReasoningTokens); uMap != nil {
		out["usage"] = uMap
	}
	return marshalNoEscape(out)
}

// Emit only the suffix that was missing from the stream. A part or item
// snapshot may be the first indication that any summary exists.
func (s *responsesSummary) complete(kind string, index int, data []byte) error {
	type part struct{ Type, Text string }
	var done struct {
		Text string `json:"text"`
		Part part   `json:"part"`
		Item struct {
			Summary []part `json:"summary"`
		} `json:"item"`
	}
	if err := json.Unmarshal(data, &done); err != nil {
		return errors.New("invalid Responses summary")
	}
	parts := done.Item.Summary
	switch kind {
	case "response.reasoning_summary_text.done":
		return s.add(index, done.Text, false)
	case "response.reasoning_summary_part.done":
		parts = []part{done.Part}
	case "response.output_item.done":
		index = 0
	}
	for i, p := range parts {
		if p.Type != "summary_text" {
			return errors.New("unsupported Responses summary part")
		}
		if err := s.add(index+i, p.Text, false); err != nil {
			return err
		}
	}
	return nil
}

func (responsesProtocolCodec) DecodeStream(ctx context.Context, r io.Reader, state *IRCodecState, emit func(CanonicalStreamEvent) error) (pricing.Usage, error) {
	verifier := NewStreamTerminalVerifier()
	native := state != nil && state.OriginProtocol == ProtocolResponses && state.TargetProtocol == ProtocolResponses
	var summary responsesSummary
	emitSummary := func(text string, frame []byte) error {
		ce := CanonicalStreamEvent{
			Kind: StreamEventReasoningDelta, Text: text,
			ReasoningKind: ReasoningKindOpenAIEncrypted, OriginProtocol: ProtocolResponses,
			RawFrame: slices.Clone(frame),
		}
		verifier.Observe(ce)
		return emit(ce)
	}
	var totalUsage responsesFullUsage
	toolSlot := 0
	itemToToolSlot := map[string]int{}
	outIdxToToolSlot := map[int]int{}
	sentToolArgs := map[int]bool{}
	sawTool := false
	lastModel := ""
	if state != nil {
		lastModel = state.UpstreamModel
	}

	resolveSlot := func(itemID string, outIdx int) int {
		if itemID != "" {
			if slot, ok := itemToToolSlot[itemID]; ok {
				return slot
			}
		}
		if slot, ok := outIdxToToolSlot[outIdx]; ok {
			if itemID != "" {
				itemToToolSlot[itemID] = slot
			}
			return slot
		}
		slot := toolSlot
		toolSlot++
		if itemID != "" {
			itemToToolSlot[itemID] = slot
		}
		outIdxToToolSlot[outIdx] = slot
		return slot
	}

	err := readSSE(r, 32<<20, func(data, frame []byte) (bool, error) {
		if len(data) == 0 {
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolResponses, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)
		}
		var ev struct {
			Type         string `json:"type"`
			Sequence     int64  `json:"sequence_number"`
			ItemID       string `json:"item_id"`
			OutputIndex  int    `json:"output_index"`
			SummaryIndex int    `json:"summary_index"`
			Delta        string `json:"delta"`
			Response     struct {
				ID                string              `json:"id"`
				Status            string              `json:"status"`
				Model             string              `json:"model"`
				Error             json.RawMessage     `json:"error"`
				Usage             *responsesFullUsage `json:"usage"`
				IncompleteDetails *struct {
					Reason string `json:"reason"`
				} `json:"incomplete_details"`
			} `json:"response"`
			Item struct {
				ID               string `json:"id"`
				Type             string `json:"type"`
				CallID           string `json:"call_id"`
				Name             string `json:"name"`
				Namespace        string `json:"namespace"`
				Arguments        string `json:"arguments"`
				Input            string `json:"input"`
				EncryptedContent string `json:"encrypted_content"`
			} `json:"item"`
		}
		if err := json.Unmarshal(data, &ev); err != nil || ev.Type == "" {
			return false, errors.New("invalid Responses event")
		}
		for line := range bytes.SplitSeq(frame, []byte("\n")) {
			if name, ok := bytes.CutPrefix(line, []byte("event:")); ok && string(bytes.TrimSpace(name)) != ev.Type {
				return false, errors.New("mismatched Responses event name")
			}
		}
		searchReport(ctx).observeResponsesSearch(data)
		if ev.Response.Model != "" && (state == nil || state.UpstreamModel == "") {
			lastModel = ev.Response.Model
		}
		if ev.Response.Usage != nil {
			totalUsage.update(ev.Response.Usage)
		}

		var rTok *float64
		if validCount(totalUsage.OutputDetails.Reasoning) {
			v := *totalUsage.OutputDetails.Reasoning
			rTok = &v
		}

		switch ev.Type {
		case "response.created":
			ce := CanonicalStreamEvent{
				Kind:            StreamEventStart,
				ID:              ev.Response.ID,
				Model:           ev.Response.Model,
				Usage:           totalUsage.toPricingUsage(),
				ReasoningTokens: rTok,
				OriginProtocol:  ProtocolResponses,
				RawFrame:        slices.Clone(frame),
			}
			verifier.Observe(ce)
			return false, emit(ce)

		case "response.reasoning_summary_text.delta", "response.reasoning_summary_text.done", "response.reasoning_summary_part.done":
			text := ev.Delta
			if !native {
				start := summary.text.Len()
				var err error
				if ev.Type == "response.reasoning_summary_text.delta" {
					err = summary.add(ev.SummaryIndex, text, true)
				} else {
					err = summary.complete(ev.Type, ev.SummaryIndex, data)
				}
				if err != nil {
					return false, err
				}
				text = summary.text.String()[start:]
			}
			if text != "" {
				return false, emitSummary(text, frame)
			}

		case "response.output_text.delta":
			if ev.Delta != "" {
				ce := CanonicalStreamEvent{
					Kind:           StreamEventTextDelta,
					Text:           ev.Delta,
					OriginProtocol: ProtocolResponses,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ce)
				return false, emit(ce)
			}

		case "response.refusal.delta":
			if ev.Delta != "" {
				ce := CanonicalStreamEvent{
					Kind:           StreamEventTextDelta,
					Text:           ev.Delta,
					Refusal:        true,
					OriginProtocol: ProtocolResponses,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ce)
				return false, emit(ce)
			}

		case "response.output_item.added":
			if ev.Item.Type == "function_call" || ev.Item.Type == "custom_tool_call" {
				sawTool = true
				slot := resolveSlot(ev.Item.ID, ev.OutputIndex)
				callID := ev.Item.CallID
				if state != nil && state.ToolIDs != nil && callID != "" {
					callID = state.ToolIDs.Decode(callID)
				}
				ce := CanonicalStreamEvent{
					Kind:           StreamEventToolCallStart,
					Index:          slot,
					ToolCallID:     callID,
					ToolName:       ev.Item.Name,
					ToolNamespace:  ev.Item.Namespace,
					OriginProtocol: ProtocolResponses,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ce)
				if err := emit(ce); err != nil {
					return false, err
				}
				if ev.Item.Arguments != "" {
					sentToolArgs[slot] = true
					de := CanonicalStreamEvent{
						Kind:           StreamEventToolCallDelta,
						Index:          slot,
						ArgumentsDelta: ev.Item.Arguments,
						OriginProtocol: ProtocolResponses,
					}
					verifier.Observe(de)
					return false, emit(de)
				}
				return false, nil
			}

		case "response.function_call_arguments.delta":
			if ev.Delta != "" {
				slot := resolveSlot(ev.ItemID, ev.OutputIndex)
				sentToolArgs[slot] = true
				ce := CanonicalStreamEvent{
					Kind:           StreamEventToolCallDelta,
					Index:          slot,
					ArgumentsDelta: ev.Delta,
					OriginProtocol: ProtocolResponses,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ce)
				return false, emit(ce)
			}

		case "response.custom_tool_call_input.delta":
			if ev.Delta != "" {
				slot := resolveSlot(ev.ItemID, ev.OutputIndex)
				// 同协议 RawFrame 直通保留；跨协议在 output_item.done 中汇总为 JSON input 参数。
				_ = slot
			}

		case "response.output_item.done":
			switch ev.Item.Type {
			case "reasoning":
				if !native {
					start := summary.text.Len()
					if err := summary.complete(ev.Type, 0, data); err != nil {
						return false, err
					}
					if text := summary.text.String()[start:]; text != "" {
						if err := emitSummary(text, nil); err != nil {
							return false, err
						}
					}
				}
				sealed, err := summary.seal(ev.Item.EncryptedContent, lastModel, ReasoningScopeFromContext(ctx), true)
				if err != nil {
					return false, err
				}
				summary = responsesSummary{}
				patchedFrame := patchResponsesReasoningSSEFrame(frame, data, sealed)
				ce := CanonicalStreamEvent{
					Kind:            StreamEventReasoningDone,
					ReasoningKind:   ReasoningKindOpenAIEncrypted,
					SealedOrRawData: sealed,
					OriginProtocol:  ProtocolResponses,
					RawFrame:        patchedFrame,
				}
				verifier.Observe(ce)
				return false, emit(ce)

			case "function_call", "custom_tool_call":
				sawTool = true
				_, alreadyStarted := outIdxToToolSlot[ev.OutputIndex]
				if !alreadyStarted && ev.Item.ID != "" {
					_, alreadyStarted = itemToToolSlot[ev.Item.ID]
				}
				slot := resolveSlot(ev.Item.ID, ev.OutputIndex)
				callID := ev.Item.CallID
				if state != nil && state.ToolIDs != nil && callID != "" {
					callID = state.ToolIDs.Decode(callID)
				}
				rawAttached := false
				takeRaw := func() []byte {
					if rawAttached {
						return nil
					}
					rawAttached = true
					return slices.Clone(frame)
				}
				if !alreadyStarted {
					se := CanonicalStreamEvent{
						Kind:           StreamEventToolCallStart,
						Index:          slot,
						ToolCallID:     callID,
						ToolName:       ev.Item.Name,
						ToolNamespace:  ev.Item.Namespace,
						OriginProtocol: ProtocolResponses,
						RawFrame:       takeRaw(),
					}
					verifier.Observe(se)
					if err := emit(se); err != nil {
						return false, err
					}
				}
				if !sentToolArgs[slot] {
					args := ev.Item.Arguments
					if ev.Item.Type == "custom_tool_call" && args == "" {
						b, _ := json.Marshal(map[string]any{"input": ev.Item.Input})
						args = string(b)
					}
					if args != "" {
						sentToolArgs[slot] = true
						de := CanonicalStreamEvent{
							Kind:           StreamEventToolCallDelta,
							Index:          slot,
							ArgumentsDelta: args,
							OriginProtocol: ProtocolResponses,
							RawFrame:       takeRaw(),
						}
						verifier.Observe(de)
						if err := emit(de); err != nil {
							return false, err
						}
					}
				}
				doneEv := CanonicalStreamEvent{
					Kind:           StreamEventToolCallDone,
					Index:          slot,
					ToolCallID:     callID,
					ToolName:       ev.Item.Name,
					ToolNamespace:  ev.Item.Namespace,
					OriginProtocol: ProtocolResponses,
					RawFrame:       takeRaw(),
				}
				verifier.Observe(doneEv)
				return false, emit(doneEv)
			}

		case "error":
			sErr := errors.New("provider returned a Responses stream error")
			rawFrame := slices.Clone(frame)
			if state != nil && state.OmitFailureResponse {
				rawFrame = responseErrorFrame(ev.Sequence)
			}
			ce := CanonicalStreamEvent{
				Kind:            StreamEventError,
				Usage:           totalUsage.toPricingUsage(),
				ReasoningTokens: rTok,
				Err:             sErr,
				OriginProtocol:  ProtocolResponses,
				RawFrame:        rawFrame,
			}
			verifier.Observe(ce)
			_ = emit(ce)
			return true, sErr

		case "response.completed", "response.incomplete", "response.failed", "response.cancelled":
			if ev.Response.ID == "" || ev.Type != "response."+ev.Response.Status {
				return false, errors.New("invalid Responses terminal event")
			}
			if ev.Response.Status == "completed" && hasJSONError(ev.Response.Error) {
				return false, errors.New("provider did not complete the Responses request")
			}
			if ev.Response.Status == "failed" {
				sErr := errors.New("provider did not complete the Responses request")
				rawFrame := slices.Clone(frame)
				if state != nil && state.OmitFailureResponse {
					var obj responseObject
					obj.ID = ev.Response.ID
					obj.Status = "failed"
					var rawEvent struct {
						Response responseObject `json:"response"`
					}
					if json.Unmarshal(data, &rawEvent) == nil && rawEvent.Response.ID != "" {
						obj = rawEvent.Response
					}
					b, _ := json.Marshal(map[string]any{
						"type": ev.Type, "sequence_number": ev.Sequence, "response": safeFailedResponse(obj),
					})
					rawFrame = []byte(fmt.Sprintf("event: response.failed\ndata: %s\n\n", b))
				}
				ce := CanonicalStreamEvent{
					Kind:            StreamEventError,
					Usage:           totalUsage.toPricingUsage(),
					ReasoningTokens: rTok,
					Err:             sErr,
					OriginProtocol:  ProtocolResponses,
					RawFrame:        rawFrame,
				}
				verifier.Observe(ce)
				_ = emit(ce)
				return true, sErr
			}
			stop := StopEndTurn
			switch ev.Response.Status {
			case "incomplete":
				stop = StopMaxTokens
				if ev.Response.IncompleteDetails != nil && ev.Response.IncompleteDetails.Reason == "content_filter" {
					stop = StopContentFilter
				}
			case "cancelled":
				stop = StopCancelled
			default:
				if sawTool {
					stop = StopToolCalls
				}
			}
			patchedTerminal := patchResponsesTerminalReasoningSSEFrame(frame, data, lastModel, ReasoningScopeFromContext(ctx))
			ce := CanonicalStreamEvent{
				Kind:            StreamEventTerminal,
				ID:              ev.Response.ID,
				StopReason:      stop,
				Usage:           totalUsage.toPricingUsage(),
				ReasoningTokens: rTok,
				OriginProtocol:  ProtocolResponses,
				RawFrame:        patchedTerminal,
			}
			verifier.Observe(ce)
			if err := emit(ce); err != nil {
				return true, err
			}
			// 原生同协议 Responses -> Responses 对 incomplete/cancelled 仍向账本报告未完成错误；跨协议视 incomplete 为合法截断响应。
			if ev.Response.Status == "cancelled" ||
				(ev.Response.Status == "incomplete" && (state == nil || state.OriginProtocol == "" || state.OriginProtocol == ProtocolResponses)) {
				return true, errors.New("provider did not complete the Responses request")
			}
			return true, nil
		}

		// 未在上面单列的其他 Responses 原生事件（如 response.in_progress, content_part.added/done 等）：
		// 同协议通过保真直通帧无损保留，跨协议自动忽略。
		ce := CanonicalStreamEvent{
			Kind:            StreamEventKeepAlive,
			Usage:           totalUsage.toPricingUsage(),
			ReasoningTokens: rTok,
			OriginProtocol:  ProtocolResponses,
			RawFrame:        slices.Clone(frame),
		}
		verifier.Observe(ce)
		return false, emit(ce)
	})
	return verifier.Finish(err)
}

func patchResponsesReasoningSSEFrame(frame, data []byte, sealed string) []byte {
	if !IsReasoningEnvelope(sealed) {
		return slices.Clone(frame)
	}
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return slices.Clone(frame)
	}
	item, _ := doc["item"].(map[string]any)
	if item == nil {
		return slices.Clone(frame)
	}
	item["encrypted_content"] = sealed
	b, err := marshalNoEscape(doc)
	if err != nil {
		return slices.Clone(frame)
	}
	evType, _ := doc["type"].(string)
	if evType != "" {
		return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", evType, b))
	}
	return []byte(fmt.Sprintf("data: %s\n\n", b))
}

func patchResponsesTerminalReasoningSSEFrame(frame, data []byte, upModel string, scope ReasoningScope) []byte {
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return slices.Clone(frame)
	}
	respMap, _ := doc["response"].(map[string]any)
	if respMap == nil {
		return slices.Clone(frame)
	}
	outArr, _ := respMap["output"].([]any)
	changed := false
	for _, rawItem := range outArr {
		im, _ := rawItem.(map[string]any)
		if im == nil || im["type"] != "reasoning" {
			continue
		}
		enc, _ := im["encrypted_content"].(string)
		if enc != "" && !IsReasoningEnvelope(enc) {
			if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
				ProviderFamily: "openai",
				ModelID:        upModel,
				Kind:           ReasoningKindOpenAIEncrypted,
				RawData:        enc,
			}, scope); sErr == nil {
				im["encrypted_content"] = env
				changed = true
			}
		}
	}
	if !changed {
		return slices.Clone(frame)
	}
	b, err := marshalNoEscape(doc)
	if err != nil {
		return slices.Clone(frame)
	}
	evType, _ := doc["type"].(string)
	if evType != "" {
		return []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", evType, b))
	}
	return []byte(fmt.Sprintf("data: %s\n\n", b))
}

type responsesStreamSlot struct {
	outputIndex int
	id          string
	callID      string
	name        string
	namespace   string
	buf         strings.Builder
	refusal     bool
	added       bool
	done        bool
}

type responsesIRStreamEncoder struct {
	w               http.ResponseWriter
	flusher         http.Flusher
	state           *IRCodecState
	respID          string
	createdAt       int64
	seq             int64
	nextOutput      int
	started         bool
	passthrough     bool
	reasoning       *responsesStreamSlot
	message         *responsesStreamSlot
	toolsByIndex    map[int]*responsesStreamSlot
	toolOrder       []*responsesStreamSlot
	completedOutput []any
	latestUsage     pricing.Usage
	reasoningTokens *float64
	sentTerminal    bool
}

func (responsesProtocolCodec) NewStreamEncoder(w http.ResponseWriter, state *IRCodecState) IRStreamEncoder {
	fl, _ := w.(http.Flusher)
	now := time.Now()
	return &responsesIRStreamEncoder{
		w:            w,
		flusher:      fl,
		state:        state,
		respID:       fmt.Sprintf("resp_portico_%d", now.UnixNano()),
		createdAt:    now.Unix(),
		passthrough:  state != nil && state.OriginProtocol == ProtocolResponses && state.TargetProtocol == ProtocolResponses,
		toolsByIndex: map[int]*responsesStreamSlot{},
	}
}

func (e *responsesIRStreamEncoder) modelName() string {
	if e.state != nil && e.state.PublicModel != "" {
		return e.state.PublicModel
	}
	if e.state != nil {
		return e.state.UpstreamModel
	}
	return ""
}

func (e *responsesIRStreamEncoder) isCustomTool(name string) bool {
	return e.state != nil && e.state.CustomTools != nil && e.state.CustomTools[name]
}

func (e *responsesIRStreamEncoder) writeRaw(raw []byte) error {
	out := raw
	if pub := ""; e.state != nil && e.state.PublicModel != "" {
		pub = e.state.PublicModel
		if projected := ProjectSSEFrame(raw, "openai-responses", pub); projected != nil {
			out = projected
		}
	}
	var ev struct {
		Sequence *int64 `json:"sequence_number"`
	}
	for line := range bytes.SplitSeq(out, []byte("\n")) {
		if after, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data:")); ok {
			if json.Unmarshal(bytes.TrimSpace(after), &ev) == nil && ev.Sequence != nil && *ev.Sequence+1 > e.seq {
				e.seq = *ev.Sequence + 1
			}
		}
	}
	if _, err := e.w.Write(out); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func (e *responsesIRStreamEncoder) sendEvent(eventType string, payload map[string]any) error {
	payload["type"] = eventType
	payload["sequence_number"] = e.seq
	e.seq++
	b, err := marshalNoEscape(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", eventType, b); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func (e *responsesIRStreamEncoder) baseResponseMap(status string, output []any) map[string]any {
	if output == nil {
		output = []any{}
	}
	return map[string]any{
		"id":                 e.respID,
		"object":             "response",
		"created_at":         e.createdAt,
		"status":             status,
		"model":              e.modelName(),
		"output":             output,
		"incomplete_details": nil,
		"error":              nil,
	}
}

func (e *responsesIRStreamEncoder) ensureStarted() error {
	if e.started {
		return nil
	}
	e.started = true
	r := e.baseResponseMap("in_progress", nil)
	if err := e.sendEvent("response.created", map[string]any{"response": r}); err != nil {
		return err
	}
	return e.sendEvent("response.in_progress", map[string]any{"response": r})
}

func (e *responsesIRStreamEncoder) openReasoning() error {
	if e.reasoning != nil {
		return nil
	}
	if err := e.ensureStarted(); err != nil {
		return err
	}
	if err := e.closeMessage(); err != nil {
		return err
	}
	r := &responsesStreamSlot{outputIndex: e.nextOutput, id: fmt.Sprintf("rs_%d", e.nextOutput)}
	e.nextOutput++
	e.reasoning = r
	return e.sendEvent("response.output_item.added", map[string]any{
		"output_index": r.outputIndex,
		"item":         map[string]any{"type": "reasoning", "id": r.id, "summary": []any{}},
	})
}

func (e *responsesIRStreamEncoder) closeReasoning(sealed string) error {
	if e.reasoning == nil {
		if sealed == "" {
			return nil
		}
		// Redacted blocks have an envelope but no summary deltas.
		if err := e.openReasoning(); err != nil {
			return err
		}
	}
	r := e.reasoning
	e.reasoning = nil
	text := r.buf.String()
	if text != "" {
		if err := e.sendEvent("response.reasoning_summary_text.done", map[string]any{
			"item_id":       r.id,
			"output_index":  r.outputIndex,
			"summary_index": 0,
			"text":          text,
		}); err != nil {
			return err
		}
		if err := e.sendEvent("response.reasoning_summary_part.done", map[string]any{
			"item_id":       r.id,
			"output_index":  r.outputIndex,
			"summary_index": 0,
			"part":          map[string]any{"type": "summary_text", "text": text},
		}); err != nil {
			return err
		}
	}
	item := EmbedReasoningInResponses(r.id, text, sealed)
	e.completedOutput = append(e.completedOutput, item)
	return e.sendEvent("response.output_item.done", map[string]any{
		"output_index": r.outputIndex,
		"item":         item,
	})
}

func (e *responsesIRStreamEncoder) closeMessage() error {
	m := e.message
	if m == nil || m.done {
		return nil
	}
	m.done = true
	text := m.buf.String()
	var part map[string]any
	if m.refusal {
		if err := e.sendEvent("response.refusal.done", map[string]any{
			"item_id":       m.id,
			"output_index":  m.outputIndex,
			"content_index": 0,
			"refusal":       text,
		}); err != nil {
			return err
		}
		part = map[string]any{"type": "refusal", "refusal": text}
	} else {
		if err := e.sendEvent("response.output_text.done", map[string]any{
			"item_id":       m.id,
			"output_index":  m.outputIndex,
			"content_index": 0,
			"text":          text,
		}); err != nil {
			return err
		}
		part = map[string]any{"type": "output_text", "text": text, "annotations": []any{}}
	}
	if err := e.sendEvent("response.content_part.done", map[string]any{
		"item_id":       m.id,
		"output_index":  m.outputIndex,
		"content_index": 0,
		"part":          part,
	}); err != nil {
		return err
	}
	msgItem := map[string]any{
		"type":    "message",
		"id":      m.id,
		"status":  "completed",
		"role":    "assistant",
		"content": []any{part},
	}
	e.completedOutput = append(e.completedOutput, msgItem)
	return e.sendEvent("response.output_item.done", map[string]any{
		"output_index": m.outputIndex,
		"item":         msgItem,
	})
}

func (e *responsesIRStreamEncoder) addFunctionToolSlot(slot *responsesStreamSlot) error {
	if slot.added {
		return nil
	}
	slot.added = true
	slot.outputIndex = e.nextOutput
	e.nextOutput++
	callID := slot.callID
	if callID == "" {
		callID = fmt.Sprintf("call_portico_%d", slot.outputIndex)
		slot.callID = callID
	}
	added := map[string]any{
		"type":      "function_call",
		"id":        slot.id,
		"status":    "in_progress",
		"call_id":   callID,
		"name":      slot.name,
		"arguments": "",
	}
	if slot.namespace != "" {
		added["namespace"] = slot.namespace
	}
	return e.sendEvent("response.output_item.added", map[string]any{
		"output_index": slot.outputIndex,
		"item":         added,
	})
}

func (e *responsesIRStreamEncoder) closeToolSlot(slot *responsesStreamSlot) error {
	if slot == nil || slot.done {
		return nil
	}
	slot.done = true
	args := slot.buf.String()
	callID := slot.callID
	if callID == "" {
		callID = fmt.Sprintf("call_portico_%d", len(e.completedOutput))
		slot.callID = callID
	}
	if !slot.added && e.isCustomTool(slot.name) {
		slot.added = true
		slot.outputIndex = e.nextOutput
		e.nextOutput++
		item := toolCallItem(slot.id, callID, slot.name, args, e.state.CustomTools)
		if slot.namespace != "" {
			item["namespace"] = slot.namespace
		}
		added := maps.Clone(item)
		added["status"] = "in_progress"
		if err := e.sendEvent("response.output_item.added", map[string]any{
			"output_index": slot.outputIndex,
			"item":         added,
		}); err != nil {
			return err
		}
		if input, _ := item["input"].(string); item["type"] == "custom_tool_call" {
			if err := e.sendEvent("response.custom_tool_call_input.delta", map[string]any{
				"item_id":      slot.id,
				"output_index": slot.outputIndex,
				"delta":        input,
			}); err != nil {
				return err
			}
			if err := e.sendEvent("response.custom_tool_call_input.done", map[string]any{
				"item_id":      slot.id,
				"output_index": slot.outputIndex,
				"input":        input,
			}); err != nil {
				return err
			}
		}
		if err := e.sendEvent("response.output_item.done", map[string]any{
			"output_index": slot.outputIndex,
			"item":         item,
		}); err != nil {
			return err
		}
		e.completedOutput = append(e.completedOutput, item)
		return nil
	}
	if !slot.added {
		if err := e.addFunctionToolSlot(slot); err != nil {
			return err
		}
		if args != "" {
			if err := e.sendEvent("response.function_call_arguments.delta", map[string]any{
				"item_id":      slot.id,
				"output_index": slot.outputIndex,
				"delta":        args,
			}); err != nil {
				return err
			}
		}
	}
	if args == "" {
		args = "{}"
	}
	if err := e.sendEvent("response.function_call_arguments.done", map[string]any{
		"item_id":      slot.id,
		"output_index": slot.outputIndex,
		"arguments":    args,
	}); err != nil {
		return err
	}
	item := map[string]any{
		"type":      "function_call",
		"id":        slot.id,
		"status":    "completed",
		"call_id":   callID,
		"name":      slot.name,
		"arguments": args,
	}
	if slot.namespace != "" {
		item["namespace"] = slot.namespace
	}
	if err := e.sendEvent("response.output_item.done", map[string]any{
		"output_index": slot.outputIndex,
		"item":         item,
	}); err != nil {
		return err
	}
	e.completedOutput = append(e.completedOutput, item)
	return nil
}

func (e *responsesIRStreamEncoder) WriteEvent(ev CanonicalStreamEvent) error {
	if ev.Usage != nil {
		e.latestUsage = ev.Usage
	}
	if ev.ReasoningTokens != nil && *ev.ReasoningTokens >= 0 {
		v := *ev.ReasoningTokens
		e.reasoningTokens = &v
	}

	if e.passthrough && ev.OriginProtocol == ProtocolResponses {
		if ev.Kind == StreamEventTerminal || ev.Kind == StreamEventError {
			e.sentTerminal = true
		}
		if len(ev.RawFrame) == 0 {
			return nil
		}
		return e.writeRaw(ev.RawFrame)
	}

	switch ev.Kind {
	case StreamEventKeepAlive:
		return nil

	case StreamEventStart:
		if ev.ID != "" && strings.HasPrefix(ev.ID, "resp_") {
			e.respID = ev.ID
		}
		return e.ensureStarted()

	case StreamEventReasoningDelta:
		if ev.Text == "" {
			return nil
		}
		if err := e.openReasoning(); err != nil {
			return err
		}
		r := e.reasoning
		if r.buf.Len() == 0 {
			if err := e.sendEvent("response.reasoning_summary_part.added", map[string]any{
				"item_id":       r.id,
				"output_index":  r.outputIndex,
				"summary_index": 0,
				"part":          map[string]any{"type": "summary_text", "text": ""},
			}); err != nil {
				return err
			}
		}
		r.buf.WriteString(ev.Text)
		return e.sendEvent("response.reasoning_summary_text.delta", map[string]any{
			"item_id":       r.id,
			"output_index":  r.outputIndex,
			"summary_index": 0,
			"delta":         ev.Text,
		})

	case StreamEventReasoningDone:
		return e.closeReasoning(ev.SealedOrRawData)

	case StreamEventTextDelta:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if err := e.closeReasoning(""); err != nil {
			return err
		}
		m := e.message
		if m == nil || m.done || m.refusal != ev.Refusal {
			if m != nil && !m.done {
				if err := e.closeMessage(); err != nil {
					return err
				}
			}
			m = &responsesStreamSlot{
				outputIndex: e.nextOutput,
				id:          fmt.Sprintf("msg_%d", e.nextOutput),
				refusal:     ev.Refusal,
				added:       true,
			}
			e.nextOutput++
			e.message = m
			if err := e.sendEvent("response.output_item.added", map[string]any{
				"output_index": m.outputIndex,
				"item":         map[string]any{"type": "message", "id": m.id, "status": "in_progress", "role": "assistant", "content": []any{}},
			}); err != nil {
				return err
			}
			part := map[string]any{"type": "output_text", "text": "", "annotations": []any{}}
			if ev.Refusal {
				part = map[string]any{"type": "refusal", "refusal": ""}
			}
			if err := e.sendEvent("response.content_part.added", map[string]any{
				"item_id":       m.id,
				"output_index":  m.outputIndex,
				"content_index": 0,
				"part":          part,
			}); err != nil {
				return err
			}
		}
		m.buf.WriteString(ev.Text)
		if ev.Refusal {
			return e.sendEvent("response.refusal.delta", map[string]any{
				"item_id":       m.id,
				"output_index":  m.outputIndex,
				"content_index": 0,
				"delta":         ev.Text,
			})
		}
		return e.sendEvent("response.output_text.delta", map[string]any{
			"item_id":       m.id,
			"output_index":  m.outputIndex,
			"content_index": 0,
			"delta":         ev.Text,
		})

	case StreamEventToolCallStart:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if err := e.closeReasoning(""); err != nil {
			return err
		}
		if err := e.closeMessage(); err != nil {
			return err
		}
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			slot = &responsesStreamSlot{
				outputIndex: -1,
				id:          fmt.Sprintf("fc_%d", len(e.toolOrder)),
			}
			e.toolsByIndex[ev.Index] = slot
			e.toolOrder = append(e.toolOrder, slot)
		}
		if ev.ToolCallID != "" {
			slot.callID = ev.ToolCallID
		}
		if ev.ToolName != "" {
			slot.name = ev.ToolName
		}
		if ev.ToolNamespace != "" {
			slot.namespace = ev.ToolNamespace
		}
		if ev.ArgumentsDelta != "" {
			slot.buf.WriteString(ev.ArgumentsDelta)
		}
		if !slot.added && slot.name != "" && !e.isCustomTool(slot.name) {
			if err := e.addFunctionToolSlot(slot); err != nil {
				return err
			}
			if slot.buf.Len() > 0 {
				return e.sendEvent("response.function_call_arguments.delta", map[string]any{
					"item_id":      slot.id,
					"output_index": slot.outputIndex,
					"delta":        slot.buf.String(),
				})
			}
		}
		return nil

	case StreamEventToolCallDelta:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			slot = &responsesStreamSlot{
				outputIndex: -1,
				id:          fmt.Sprintf("fc_%d", len(e.toolOrder)),
			}
			e.toolsByIndex[ev.Index] = slot
			e.toolOrder = append(e.toolOrder, slot)
		}
		slot.buf.WriteString(ev.ArgumentsDelta)
		if !slot.added && slot.name != "" && !e.isCustomTool(slot.name) {
			if err := e.addFunctionToolSlot(slot); err != nil {
				return err
			}
			if slot.buf.Len() > 0 {
				return e.sendEvent("response.function_call_arguments.delta", map[string]any{
					"item_id":      slot.id,
					"output_index": slot.outputIndex,
					"delta":        slot.buf.String(),
				})
			}
			return nil
		}
		if slot.added && ev.ArgumentsDelta != "" {
			return e.sendEvent("response.function_call_arguments.delta", map[string]any{
				"item_id":      slot.id,
				"output_index": slot.outputIndex,
				"delta":        ev.ArgumentsDelta,
			})
		}
		return nil

	case StreamEventToolCallDone:
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			return nil
		}
		if ev.ToolCallID != "" && slot.callID == "" {
			slot.callID = ev.ToolCallID
		}
		if ev.ToolName != "" && slot.name == "" {
			slot.name = ev.ToolName
		}
		if ev.ToolNamespace != "" && slot.namespace == "" {
			slot.namespace = ev.ToolNamespace
		}
		return e.closeToolSlot(slot)

	case StreamEventTerminal:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if err := e.closeReasoning(""); err != nil {
			return err
		}
		if err := e.closeMessage(); err != nil {
			return err
		}
		for _, slot := range e.toolOrder {
			if err := e.closeToolSlot(slot); err != nil {
				return err
			}
		}
		status := "completed"
		evName := "response.completed"
		var incDetails any
		switch ev.StopReason {
		case StopMaxTokens, StopIncomplete:
			status = "incomplete"
			evName = "response.incomplete"
			incDetails = map[string]any{"reason": "max_output_tokens"}
		case StopContentFilter:
			status = "incomplete"
			evName = "response.incomplete"
			incDetails = map[string]any{"reason": "content_filter"}
		case StopCancelled:
			status = "cancelled"
			evName = "response.cancelled"
		}
		respObj := e.baseResponseMap(status, e.completedOutput)
		respObj["incomplete_details"] = incDetails
		if uMap := pricingUsageToResponsesUsageMap(e.latestUsage, e.reasoningTokens); uMap != nil {
			respObj["usage"] = uMap
		}
		e.sentTerminal = true
		return e.sendEvent(evName, map[string]any{"response": respObj})

	case StreamEventError:
		e.sentTerminal = true
		if e.passthrough {
			_, err := e.w.Write(responseErrorFrame(e.seq))
			if e.flusher != nil {
				e.flusher.Flush()
			}
			return err
		}
		_ = e.ensureStarted()
		r := e.baseResponseMap("failed", e.completedOutput)
		if uMap := pricingUsageToResponsesUsageMap(e.latestUsage, e.reasoningTokens); uMap != nil {
			r["usage"] = uMap
		}
		errCode := firstNonEmpty(ev.IncompleteReason, "server_error")
		errMsg := firstNonEmpty(ev.Text, responseErrorMessage)
		r["error"] = map[string]any{
			"code":    errCode,
			"message": errMsg,
		}
		return e.sendEvent("response.failed", map[string]any{"response": r})
	}
	return nil
}

func (e *responsesIRStreamEncoder) Close(upstreamErr error) error {
	if upstreamErr != nil && !e.sentTerminal {
		e.sentTerminal = true
		if e.passthrough {
			_, _ = e.w.Write(responseErrorFrame(e.seq))
			if e.flusher != nil {
				e.flusher.Flush()
			}
			return upstreamErr
		}
		_ = e.ensureStarted()
		r := e.baseResponseMap("failed", e.completedOutput)
		if uMap := pricingUsageToResponsesUsageMap(e.latestUsage, e.reasoningTokens); uMap != nil {
			r["usage"] = uMap
		}
		r["error"] = map[string]any{
			"code":    "server_error",
			"message": "The model provider stopped before completing the response.",
		}
		_ = e.sendEvent("response.failed", map[string]any{"response": r})
	}
	return upstreamErr
}

// --- Responses Codec Helpers ---

func decodeResponsesTextConfig(textObj map[string]any) (*IROutputContract, error) {
	oc := &IROutputContract{Kind: OutputText}
	if v, ok := textObj["verbosity"].(string); ok {
		oc.Verbosity = v
	}
	if fmtObj, ok := textObj["format"].(map[string]any); ok {
		typ, _ := fmtObj["type"].(string)
		switch typ {
		case "", "text":
			oc.Kind = OutputText
		case "json_object":
			oc.Kind = OutputJSONObject
		case "json_schema":
			oc.Kind = OutputJSONSchema
			oc.SchemaName, _ = fmtObj["name"].(string)
			oc.SchemaDescription, _ = fmtObj["description"].(string)
			if sc, ok := fmtObj["schema"].(map[string]any); ok {
				oc.Schema = DeepCopyBody(sc)
			}
			if st, ok := fmtObj["strict"].(bool); ok {
				oc.Strict = &st
			}
		default:
			return nil, responsesMessagesErr("unsupported_feature", "text.format.type", "unsupported Responses text.format.type "+typ)
		}
	}
	return oc, nil
}

func decodeResponsesTools(raw any) ([]IRTool, bool, []string, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, false, []string{"tools"}, nil
	}
	var out []IRTool
	var s7 []string
	hosted := false
	for _, entry := range arr {
		tm, ok := entry.(map[string]any)
		if !ok {
			s7 = append(s7, "tools")
			continue
		}
		typ, _ := tm["type"].(string)
		switch typ {
		case "function":
			name, _ := tm["name"].(string)
			desc, _ := tm["description"].(string)
			params, _ := tm["parameters"].(map[string]any)
			var strict *bool
			if st, ok := tm["strict"].(bool); ok {
				strict = &st
			}
			deferLoad, _ := tm["defer_loading"].(bool)
			out = append(out, IRTool{
				Kind:         ToolKindFunction,
				Name:         name,
				Description:  desc,
				Parameters:   DeepCopyBody(params),
				Strict:       strict,
				DeferLoading: deferLoad,
				Ext:          DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(tm)},
			})
		case "custom":
			name, _ := tm["name"].(string)
			desc, _ := tm["description"].(string)
			fmtMap, _ := tm["format"].(map[string]any)
			out = append(out, IRTool{
				Kind:        ToolKindCustom,
				Name:        name,
				Description: desc,
				Format:      DeepCopyBody(fmtMap),
				Ext:         DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(tm)},
			})
		case "namespace":
			nsName, _ := tm["name"].(string)
			nsDesc, _ := tm["description"].(string)
			nested, nh, ns7, err := decodeResponsesTools(tm["tools"])
			if err != nil {
				return nil, false, nil, err
			}
			if nh {
				hosted = true
			}
			s7 = append(s7, ns7...)
			out = append(out, IRTool{
				Kind:        ToolKindNamespace,
				Name:        nsName,
				Description: nsDesc,
				Nested:      nested,
				Ext:         DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(tm)},
			})
		case "tool_search":
			exec, _ := tm["execution"].(string)
			if exec != "client" {
				hosted = true
				s7 = append(s7, "tools.tool_search")
			}
			out = append(out, IRTool{
				Kind:      ToolKindToolSearch,
				Name:      "tool_search",
				Execution: exec,
				Ext:       DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(tm)},
			})
		case "local_shell":
			out = append(out, IRTool{
				Kind: ToolKindLocalShell,
				Name: "local_shell",
				Ext:  DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(tm)},
			})
		case "web_search", "web_search_preview":
			hosted = true
			out = append(out, IRTool{
				Kind: ToolKindWebSearch,
				Name: typ,
				Ext:  DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(tm)},
			})
		default:
			hosted = true
			s7 = append(s7, "tools."+typ)
			out = append(out, IRTool{Kind: ToolKindHostedOther, Name: typ})
		}
	}
	return out, hosted, s7, nil
}

func decodeResponsesToolChoice(raw any) (*IRToolChoice, []string, error) {
	switch v := raw.(type) {
	case string:
		return &IRToolChoice{Mode: v}, nil, nil
	case map[string]any:
		typ, _ := v["type"].(string)
		switch typ {
		case "function", "custom":
			name, _ := v["name"].(string)
			ns, _ := v["namespace"].(string)
			return &IRToolChoice{Mode: "tool", Name: name, Namespace: ns, IsCustom: typ == "custom"}, nil, nil
		case "allowed_tools":
			allowed, _, s7, err := decodeResponsesTools(v["tools"])
			if err != nil {
				return nil, nil, err
			}
			mode, _ := v["mode"].(string)
			if mode == "" {
				mode = "allowed_tools"
			}
			return &IRToolChoice{Mode: "allowed_tools", Name: mode, AllowedTools: allowed}, s7, nil
		default:
			_, _, s7, _ := decodeResponsesTools([]any{v})
			return &IRToolChoice{Mode: typ}, s7, nil
		}
	default:
		return nil, []string{"tool_choice"}, nil
	}
}

func decodeResponsesInputItems(ir *CanonicalRequest, items []any) error {
	appendAssistantParts := func(parts []IRPart, meta map[string]any) {
		if len(ir.Turns) > 0 && ir.Turns[len(ir.Turns)-1].Role == RoleAssistant && len(ir.Turns[len(ir.Turns)-1].Parts) > 0 {
			last := &ir.Turns[len(ir.Turns)-1]
			last.Parts = append(last.Parts, parts...)
			if last.Ext.SafeFields == nil && meta != nil {
				last.Ext.SafeFields = meta
			}
			return
		}
		ir.Turns = append(ir.Turns, IRTurn{
			Role:  RoleAssistant,
			Parts: parts,
			Ext:   DialectExt{Origin: ProtocolResponses, SafeFields: meta},
		})
	}

	for _, rawItem := range items {
		item, ok := rawItem.(map[string]any)
		if !ok {
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input.item")
			continue
		}
		typ, _ := item["type"].(string)
		switch typ {
		case "", "message":
			if item["role"] == nil || item["content"] == nil {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input.message")
				continue
			}
			roleStr, _ := item["role"].(string)
			parts, s7, err := decodeResponsesContentParts(item["content"])
			if err != nil {
				return err
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7...)
			meta := stripResponsesTurnPayloadKeys(item, "content")
			switch roleStr {
			case "system", "developer":
				ir.System = append(ir.System, parts...)
			case "user":
				ir.Turns = append(ir.Turns, IRTurn{Role: RoleUser, Parts: parts, Ext: DialectExt{Origin: ProtocolResponses, SafeFields: meta}})
			case "assistant":
				appendAssistantParts(parts, meta)
			default:
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:   "input.role",
					Code:   "invalid_request_error",
					Reason: "unsupported Responses message role",
				})
				ir.Turns = append(ir.Turns, IRTurn{Role: IRRole(roleStr), Parts: parts, Ext: DialectExt{Origin: ProtocolResponses, SafeFields: meta}})
			}
		case "function_call", "custom_tool_call":
			if item["call_id"] == nil || item["name"] == nil || (item["arguments"] == nil && item["input"] == nil) {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input."+typ)
				continue
			}
			callID, _ := item["call_id"].(string)
			name, _ := item["name"].(string)
			ns, _ := item["namespace"].(string)
			args, _ := item["arguments"].(string)
			cin, _ := item["input"].(string)
			appendAssistantParts([]IRPart{{
				Kind:          PartToolCall,
				ID:            callID,
				Name:          name,
				Namespace:     ns,
				ArgumentsJSON: args,
				CustomInput:   cin,
				IsCustom:      typ == "custom_tool_call",
				Ext:           DialectExt{Origin: ProtocolResponses, SafeFields: stripResponsesTurnPayloadKeys(item, "arguments", "input")},
			}}, nil)
		case "function_call_output", "custom_tool_call_output", "local_shell_call_output":
			if item["call_id"] == nil && item["id"] == nil {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input."+typ)
				continue
			}
			callID, _ := item["call_id"].(string)
			if callID == "" {
				callID, _ = item["id"].(string)
			}
			parts, s7, err := decodeResponsesContentParts(item["output"])
			if err != nil {
				return err
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7...)
			var txt strings.Builder
			for _, sp := range parts {
				if sp.Kind == PartText {
					txt.WriteString(sp.Text)
				}
			}
			_, outputWasString := item["output"].(string)
			meta := stripResponsesTurnPayloadKeys(item, "output")
			meta["_output_was_string"] = outputWasString
			ir.Turns = append(ir.Turns, IRTurn{
				Role: RoleTool,
				Parts: []IRPart{{
					Kind:       PartToolResult,
					ToolCallID: callID,
					Text:       txt.String(),
					Content:    parts,
					Ext:        DialectExt{Origin: ProtocolResponses, SafeFields: meta},
				}},
			})
		case "reasoning":
			if item["encrypted_content"] == nil && item["summary"] == nil && item["content"] == nil {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input.reasoning")
				continue
			}
			enc, _ := item["encrypted_content"].(string)
			var summaries []string
			if sumArr, ok := item["summary"].([]any); ok {
				for _, s := range sumArr {
					sm, _ := s.(map[string]any)
					if t, _ := sm["text"].(string); t != "" {
						summaries = append(summaries, t)
					}
				}
			}
			id, _ := item["id"].(string)
			appendAssistantParts([]IRPart{{
				Kind:            PartReasoning,
				ID:              id,
				Thinking:        strings.Join(summaries, "\n"),
				Summary:         summaries,
				CarrierKind:     ReasoningKindOpenAIEncrypted,
				SealedOrRawData: enc,
				Ext:             DialectExt{Origin: ProtocolResponses, SafeFields: stripResponsesTurnPayloadKeys(item, "encrypted_content", "summary")},
			}}, nil)
		case "compaction":
			if item["encrypted_content"] == nil && item["summary"] == nil && item["content"] == nil {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input.compaction")
				continue
			}
			ir.HasServerStateItems = true
			ir.Turns = append(ir.Turns, IRTurn{
				Role: RoleAssistant,
				Ext:  DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(item)},
			})
		case "item_reference":
			ir.HasServerStateItems = true
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "item_reference")
		case "tool_search_call", "local_shell_call", "web_search_call":
			if item["arguments"] == nil && item["action"] == nil {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input."+typ)
				continue
			}
			ir.Turns = append(ir.Turns, IRTurn{
				Role: RoleAssistant,
				Ext:  DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(item)},
			})
		case "tool_search_output":
			if item["call_id"] == nil || item["tools"] == nil {
				ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input.tool_search_output")
				continue
			}
			tools, hosted, s7, _ := decodeResponsesTools(item["tools"])
			if hosted {
				ir.HasServerStateItems = true
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7...)
			callID, _ := item["call_id"].(string)
			ir.Turns = append(ir.Turns, IRTurn{
				Role: RoleTool,
				Parts: []IRPart{{
					Kind:       PartToolResult,
					ToolCallID: callID,
					Tools:      tools,
					Ext:        DialectExt{Origin: ProtocolResponses, SafeFields: DeepCopyBody(item)},
				}},
			})
		default:
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "input."+typ)
		}
	}
	return nil
}

func stripResponsesTurnPayloadKeys(item map[string]any, dropKeys ...string) map[string]any {
	out := make(map[string]any, len(item))
	for k, v := range item {
		if slices.Contains(dropKeys, k) {
			continue
		}
		out[k] = deepCopyValue(v)
	}
	return out
}

func decodeResponsesContentParts(raw any) ([]IRPart, []string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil, nil
	case string:
		return []IRPart{{Kind: PartText, Text: v}}, nil, nil
	case []any:
		var parts []IRPart
		var s7 []string
		for _, entry := range v {
			blk, ok := entry.(map[string]any)
			if !ok {
				s7 = append(s7, "content")
				continue
			}
			switch blk["type"] {
			case "input_text", "output_text":
				txt, _ := blk["text"].(string)
				parts = append(parts, IRPart{
					Kind: PartText,
					Text: txt,
					Ext:  DialectExt{Origin: ProtocolResponses, SafeFields: stripResponsesTurnPayloadKeys(blk, "text")},
				})
			case "refusal":
				txt, _ := blk["refusal"].(string)
				if txt == "" {
					txt, _ = blk["text"].(string)
				}
				parts = append(parts, IRPart{Kind: PartText, Text: txt, Refusal: true})
			case "input_image":
				if blk["file_id"] != nil || blk["image_url"] == nil {
					s7 = append(s7, "input_image.file_id")
				}
				u, _ := blk["image_url"].(string)
				detail, _ := blk["detail"].(string)
				media := decodeImageURL(u, ProtocolResponses)
				media.Detail = detail
				parts = append(parts, media)
			case "input_file":
				if blk["file_id"] != nil {
					s7 = append(s7, "input_file.file_id")
					continue
				}
				rawData, _ := blk["file_data"].(string)
				if rawData == "" {
					s7 = append(s7, "input_file.file_data")
					continue
				}
				parts = append(parts, decodeInlineFile(blk, ProtocolResponses))
			case "input_audio":
				ia, _ := blk["input_audio"].(map[string]any)
				if ia == nil || blk["file_id"] != nil || ia["file_id"] != nil {
					s7 = append(s7, "input_audio.file_id")
					continue
				}
				data, _ := ia["data"].(string)
				format, _ := ia["format"].(string)
				if data == "" {
					s7 = append(s7, "input_audio.data")
					continue
				}
				mime := "audio/" + strings.ToLower(strings.TrimSpace(format))
				if format == "" {
					mime = "audio/wav"
				}
				parts = append(parts, IRPart{
					Kind:       PartMedia,
					Modality:   ModalityAudio,
					SourceKind: MediaSourceBase64,
					MIMEType:   mime,
					Data:       data,
					Detail:     format,
				})
			default:
				if IsClip(blk) {
					parts = append(parts, clipPart(blk, ProtocolResponses))
					continue
				}
				s7 = append(s7, "content.block")
			}
		}
		return parts, s7, nil
	default:
		return nil, []string{"content"}, nil
	}
}

func encodeIROutputToResponsesText(oc *IROutputContract) (map[string]any, []string) {
	if oc == nil {
		return nil, nil
	}
	var warns []string
	res := map[string]any{}
	if oc.Verbosity != "" {
		res["verbosity"] = oc.Verbosity
	}
	switch oc.Kind {
	case OutputText:
		if len(res) == 0 {
			return nil, nil
		}
		res["format"] = map[string]any{"type": "text"}
	case OutputJSONObject:
		res["format"] = map[string]any{"type": "json_object"}
	case OutputJSONSchema:
		name := oc.SchemaName
		if name == "" {
			name = "response"
		}
		compiled, scWarns := CompileToolSchema(oc.Schema, "openai-responses")
		for _, sw := range scWarns {
			warns = appendUniqueWarning(warns, sw)
		}
		f := map[string]any{
			"type":   "json_schema",
			"name":   name,
			"schema": compiled,
		}
		if oc.SchemaDescription != "" {
			f["description"] = oc.SchemaDescription
		}
		if oc.Strict != nil {
			f["strict"] = *oc.Strict
		} else {
			f["strict"] = true
		}
		res["format"] = f
	}
	return res, warns
}

func encodeIRToolsToResponses(tools []IRTool, origin Protocol) ([]any, []string, error) {
	var out []any
	var warns []string
	for _, t := range tools {
		if t.Cache != nil && origin != ProtocolResponses {
			warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
		}
		if t.Ext.Origin == ProtocolResponses && t.Ext.SafeFields != nil {
			out = append(out, DeepCopyBody(t.Ext.SafeFields))
			continue
		}
		if origin != ProtocolResponses && len(t.Ext.StrictFields) > 0 {
			sf := t.Ext.StrictFields[0]
			return nil, nil, responsesMessagesErr("unsupported_feature", sf.Name, firstNonEmpty(sf.Reason, "cannot translate "+firstNonEmpty(sf.Feature, sf.Name)+" to OpenAI Responses"))
		}
		switch t.Kind {
		case ToolKindFunction:
			params := DeepCopyBody(t.Parameters)
			if params == nil {
				params = map[string]any{"type": "object", "properties": map[string]any{}}
			}
			compiled, scWarns := CompileToolSchema(params, "openai-responses")
			for _, sw := range scWarns {
				warns = appendUniqueWarning(warns, sw)
			}
			entry := map[string]any{
				"type":       "function",
				"name":       t.Name,
				"parameters": compiled,
			}
			if t.Description != "" {
				entry["description"] = t.Description
			}
			if t.Strict != nil {
				entry["strict"] = *t.Strict
				norm, nWarns := NormalizeOpenAIFunctionTool(entry)
				entry = norm
				for _, nw := range nWarns {
					warns = appendUniqueWarning(warns, nw)
				}
			}
			out = append(out, entry)
		case ToolKindCustom:
			entry := map[string]any{
				"type": "custom",
				"name": t.Name,
			}
			if t.Description != "" {
				entry["description"] = t.Description
			}
			if t.Format != nil {
				entry["format"] = DeepCopyBody(t.Format)
			}
			out = append(out, entry)
		case ToolKindWebSearch:
			if origin == ProtocolMessages {
				return nil, nil, responsesMessagesErr("unsupported_feature", "tools.web_search", "Anthropic hosted server tools cannot be translated to OpenAI Responses")
			}
			out = append(out, map[string]any{"type": "web_search"})
		default:
			return nil, nil, responsesMessagesErr("unsupported_feature", "tools."+string(t.Kind), fmt.Sprintf("tool kind %q cannot be represented on OpenAI Responses", t.Kind))
		}
	}
	return out, warns, nil
}

func encodeIRToolChoiceToResponses(tc *IRToolChoice, origin Protocol) (any, *bool, error) {
	var ptc *bool
	if tc.DisableParallel != nil {
		allow := !*tc.DisableParallel
		ptc = &allow
	}
	switch tc.Mode {
	case "":
		return nil, ptc, nil
	case "none", "auto", "required":
		return tc.Mode, ptc, nil
	case "tool":
		typ := "function"
		if tc.IsCustom {
			typ = "custom"
		}
		m := map[string]any{"type": typ, "name": tc.Name}
		if tc.Namespace != "" {
			m["namespace"] = tc.Namespace
		}
		return m, ptc, nil
	case "allowed_tools":
		if origin == ProtocolResponses {
			allowedTools, _, err := encodeIRToolsToResponses(tc.AllowedTools, origin)
			if err != nil {
				return nil, nil, err
			}
			mode := tc.Name
			if mode == "" || mode == "allowed_tools" {
				mode = "auto"
			}
			return map[string]any{"type": "allowed_tools", "mode": mode, "tools": allowedTools}, ptc, nil
		}
		return "auto", ptc, nil
	default:
		return nil, nil, responsesMessagesErr("unsupported_feature", "tool_choice", fmt.Sprintf("unsupported tool_choice mode %q on OpenAI Responses", tc.Mode))
	}
}

func encodeIRTurnsToResponsesItems(turns []IRTurn, idCodec *ToolIDCodec, origin Protocol, targetModel string) ([]any, bool, []string, error) {
	var items []any
	var warns []string
	sawEncrypted := false

	for _, turn := range turns {
		if origin == ProtocolResponses && len(turn.Parts) == 0 && turn.Ext.SafeFields != nil {
			items = append(items, DeepCopyBody(turn.Ext.SafeFields))
			continue
		}
		switch turn.Role {
		case RoleUser:
			var content []any
			for _, p := range turn.Parts {
				if p.Cache != nil && origin != ProtocolResponses {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				switch p.Kind {
				case PartText:
					if len(p.Citations) > 0 && origin != ProtocolResponses {
						return nil, false, nil, responsesMessagesErr("unsupported_feature", "messages.content.citations", "text citations cannot be represented on OpenAI Responses")
					}
					if p.Text == "" && origin != ProtocolResponses {
						continue
					}
					blk := map[string]any{"type": "input_text", "text": p.Text}
					if origin == ProtocolResponses && p.Ext.SafeFields != nil {
						for k, v := range p.Ext.SafeFields {
							blk[k] = deepCopyValue(v)
						}
						blk["text"] = p.Text
					}
					content = append(content, blk)
				case PartMedia:
					blk, mErr := encodeIRMediaPartToResponses(p, origin)
					if mErr != nil {
						return nil, false, nil, mErr
					}
					content = append(content, blk)
				}
			}
			if len(content) == 0 && origin != ProtocolResponses {
				return nil, false, nil, responsesMessagesErr("invalid_request_error", "messages.content", "user message must not be empty")
			}
			msg := map[string]any{"type": "message", "role": "user", "content": content}
			if origin == ProtocolResponses && turn.Ext.SafeFields != nil {
				for k, v := range turn.Ext.SafeFields {
					msg[k] = deepCopyValue(v)
				}
				msg["content"] = content
			}
			items = append(items, msg)

		case RoleAssistant:
			var msgContent []any
			flushMsg := func() {
				if len(msgContent) > 0 {
					msg := map[string]any{"type": "message", "role": "assistant", "content": msgContent}
					if origin == ProtocolResponses && turn.Ext.SafeFields != nil {
						for k, v := range turn.Ext.SafeFields {
							msg[k] = deepCopyValue(v)
						}
						msg["content"] = msgContent
					}
					items = append(items, msg)
					msgContent = nil
				}
			}
			for _, p := range turn.Parts {
				if p.Cache != nil && origin != ProtocolResponses {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				switch p.Kind {
				case PartReasoning:
					flushMsg()
					rawEnc := ""
					if p.SealedOrRawData != "" {
						if IsReasoningEnvelope(p.SealedOrRawData) {
							if env, act, err := OpenReasoningEnvelope(p.SealedOrRawData, "openai", targetModel); err == nil && act == EnvelopeActionUnwrapped && env != nil && env.Kind == ReasoningKindOpenAIEncrypted && env.RawData != "" {
								rawEnc = env.RawData
								p.restoreSummaryParts(env)
							} else {
								warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
							}
						} else if p.CarrierKind == ReasoningKindOpenAIEncrypted {
							rawEnc = p.SealedOrRawData
						} else if origin != ProtocolResponses {
							warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
						}
					}
					if origin != ProtocolResponses && rawEnc == "" {
						// 跨协议请求若未携带可解封的目标 OpenAI encrypted_content，跳过异构推理历史块。
						continue
					}
					var sumObjs []any
					for _, s := range p.Summary {
						sumObjs = append(sumObjs, map[string]any{"type": "summary_text", "text": s})
					}
					if len(sumObjs) == 0 && p.Thinking != "" {
						sumObjs = append(sumObjs, map[string]any{"type": "summary_text", "text": p.Thinking})
					}
					rItem := map[string]any{"type": "reasoning", "summary": sumObjs}
					if origin == ProtocolResponses && p.Ext.SafeFields != nil {
						for k, v := range p.Ext.SafeFields {
							rItem[k] = deepCopyValue(v)
						}
						rItem["summary"] = sumObjs
					}
					if p.ID != "" {
						rItem["id"] = p.ID
					}
					if rawEnc != "" {
						rItem["encrypted_content"] = rawEnc
						sawEncrypted = true
					}
					if len(sumObjs) > 0 || rItem["encrypted_content"] != nil || origin == ProtocolResponses {
						items = append(items, rItem)
					}

				case PartText:
					if len(p.Citations) > 0 && origin != ProtocolResponses {
						return nil, false, nil, responsesMessagesErr("unsupported_feature", "messages.content.citations", "text citations cannot be represented on OpenAI Responses")
					}
					if p.Text == "" && origin != ProtocolResponses {
						continue
					}
					if p.Refusal {
						msgContent = append(msgContent, map[string]any{"type": "refusal", "refusal": p.Text})
					} else {
						blk := map[string]any{"type": "output_text", "text": p.Text}
						if origin == ProtocolResponses && p.Ext.SafeFields != nil {
							for k, v := range p.Ext.SafeFields {
								blk[k] = deepCopyValue(v)
							}
							blk["text"] = p.Text
						}
						msgContent = append(msgContent, blk)
					}

				case PartMedia:
					if origin != ProtocolResponses {
						return nil, false, nil, responsesMessagesErr("unsupported_feature", "messages.content.image", "assistant media blocks cannot be represented on OpenAI Responses")
					}
					blk, mErr := encodeIRMediaPartToResponses(p, origin)
					if mErr != nil {
						return nil, false, nil, mErr
					}
					msgContent = append(msgContent, blk)

				case PartToolCall:
					if p.ServerToolKind != "" && origin != ProtocolResponses {
						return nil, false, nil, responsesMessagesErr("unsupported_feature", "messages.content."+p.ServerToolKind, p.ServerToolKind+" cannot be represented on OpenAI Responses")
					}
					flushMsg()
					callID := p.ID
					if origin != ProtocolResponses && idCodec != nil && callID != "" {
						callID = idCodec.Encode(callID)
					}
					var fc map[string]any
					if p.IsCustom {
						fc = map[string]any{
							"type":    "custom_tool_call",
							"call_id": callID,
							"name":    p.Name,
							"input":   p.CustomInput,
						}
					} else {
						args := p.ArgumentsJSON
						if args == "" {
							args = "{}"
						}
						fc = map[string]any{
							"type":      "function_call",
							"call_id":   callID,
							"name":      p.Name,
							"arguments": args,
						}
					}
					if origin == ProtocolResponses && p.Ext.SafeFields != nil {
						for k, v := range p.Ext.SafeFields {
							fc[k] = deepCopyValue(v)
						}
						fc["call_id"] = callID
						fc["name"] = p.Name
						if p.IsCustom {
							fc["input"] = p.CustomInput
						} else {
							fc["arguments"] = p.ArgumentsJSON
						}
					}
					if p.Namespace != "" {
						fc["namespace"] = p.Namespace
					}
					items = append(items, fc)
				}
			}
			flushMsg()

		case RoleTool:
			for _, p := range turn.Parts {
				if p.Kind != PartToolResult {
					continue
				}
				if p.Cache != nil && origin != ProtocolResponses {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				if len(p.Tools) > 0 && origin == ProtocolResponses && p.Ext.SafeFields != nil {
					items = append(items, DeepCopyBody(p.Ext.SafeFields))
					continue
				}
				if origin == ProtocolResponses && p.Ext.SafeFields != nil {
					cp := DeepCopyBody(p.Ext.SafeFields)
					wasStr, _ := cp["_output_was_string"].(bool)
					delete(cp, "_output_was_string")
					if wasStr {
						cp["output"] = p.Text
					} else {
						outParts, oErr := encodeIRToolResultOutputToResponses(p, origin)
						if oErr != nil {
							return nil, false, nil, oErr
						}
						cp["output"] = outParts
					}
					items = append(items, cp)
					continue
				}
				callID := p.ToolCallID
				if idCodec != nil && callID != "" {
					callID = idCodec.Encode(callID)
				}
				outVal, oErr := encodeIRToolResultOutputToResponses(p, origin)
				if oErr != nil {
					return nil, false, nil, oErr
				}
				items = append(items, map[string]any{
					"type":    "function_call_output",
					"call_id": callID,
					"output":  outVal,
				})
			}
		}
	}
	return items, sawEncrypted, warns, nil
}

func encodeIRMediaPartToResponses(p IRPart, origin Protocol) (map[string]any, error) {
	switch p.fileBlockModality(ProtocolResponses) {
	case ModalityVideo:
		return nil, CannotTranslateError("video content", ProtocolResponses)
	case ModalityImage:
		u := p.URL
		if p.SourceKind == MediaSourceBase64 {
			u = p.dataURL(ProtocolResponses)
		}
		blk := map[string]any{"type": "input_image", "image_url": u}
		if p.Detail != "" {
			blk["detail"] = p.Detail
		}
		return blk, nil
	case ModalityDocument:
		if origin != ProtocolResponses {
			return nil, responsesMessagesErr("unsupported_feature", "messages.content.document", "document content blocks cannot be translated to OpenAI Responses")
		}
		blk := encodeInlineFile(p)
		blk["type"] = "input_file"
		return blk, nil
	case ModalityAudio:
		if origin != ProtocolResponses {
			return nil, responsesMessagesErr("unsupported_feature", "messages.content.input_audio", "audio content blocks cannot be translated to OpenAI Responses")
		}
		format := p.Detail
		if format == "" {
			format = strings.TrimPrefix(p.MIMEType, "audio/")
		}
		return map[string]any{
			"type": "input_audio",
			"input_audio": map[string]any{
				"data":   p.Data,
				"format": format,
			},
		}, nil
	default:
		return nil, responsesMessagesErr("unsupported_feature", "messages.content.media", fmt.Sprintf("media modality %q cannot be represented on OpenAI Responses", p.Modality))
	}
}

func encodeIRToolResultOutputToResponses(p IRPart, origin Protocol) (any, error) {
	prefix := ""
	if p.IsError {
		prefix = "Error: "
	}
	if len(p.Content) == 0 {
		return prefix + p.Text, nil
	}
	var parts []any
	var plain strings.Builder
	hasMedia := false
	for _, sp := range p.Content {
		switch sp.Kind {
		case PartText:
			if len(sp.Citations) > 0 && origin != ProtocolResponses {
				return nil, responsesMessagesErr("unsupported_feature", "messages.content.tool_result.citations", "tool_result citations cannot be represented on OpenAI Responses")
			}
			plain.WriteString(sp.Text)
			parts = append(parts, map[string]any{"type": "input_text", "text": sp.Text})
		case PartMedia:
			blk, err := encodeIRMediaPartToResponses(sp, origin)
			if err != nil {
				return nil, err
			}
			parts = append(parts, blk)
			hasMedia = true
		default:
			return nil, responsesMessagesErr("unsupported_feature", "messages.content.tool_result", "unsupported tool_result content block")
		}
	}
	if !hasMedia && origin != ProtocolResponses {
		return prefix + plain.String(), nil
	}
	if prefix != "" {
		parts = append([]any{map[string]any{"type": "input_text", "text": prefix}}, parts...)
	}
	return parts, nil
}

func pricingUsageToResponsesUsageMap(u pricing.Usage, reasoningTokens *float64) map[string]any {
	if len(u) == 0 && reasoningTokens == nil {
		return nil
	}
	in, hasIn := u["input_tokens"]
	cached, hasCached := u["cache_read_tokens"]
	written, hasWritten := u["cache_write_tokens"]
	out, hasOut := u["output_tokens"]

	res := map[string]any{}
	inputTotal := in + cached + written
	if hasIn || hasCached || hasWritten {
		res["input_tokens"] = inputTotal
		inDetails := map[string]any{"cached_tokens": cached}
		if hasWritten {
			inDetails["cache_write_tokens"] = written
		}
		res["input_tokens_details"] = inDetails
	}
	var rt float64
	if reasoningTokens != nil && *reasoningTokens >= 0 {
		rt = *reasoningTokens
	}
	if hasOut || reasoningTokens != nil {
		res["output_tokens"] = out
		res["output_tokens_details"] = map[string]any{"reasoning_tokens": rt}
	}
	if (hasIn || hasCached || hasWritten) && hasOut {
		res["total_tokens"] = inputTotal + out
	}
	if len(res) == 0 {
		return nil
	}
	return res
}
