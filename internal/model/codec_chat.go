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

type chatProtocolCodec struct{}

func init() {
	RegisterProtocolCodec(chatProtocolCodec{})
}

func (chatProtocolCodec) Protocol() Protocol { return ProtocolChat }

func (c chatProtocolCodec) DecodeRequest(body map[string]any, headers http.Header) (*CanonicalRequest, error) {
	return c.DecodeRequestWithOptions(body, headers, IRDecodeOptions{})
}

func (chatProtocolCodec) DecodeRequestWithOptions(body map[string]any, headers http.Header, opts IRDecodeOptions) (*CanonicalRequest, error) {
	if body == nil {
		return nil, NewTranslationError("request body is required")
	}
	ir := &CanonicalRequest{
		OriginProtocol: ProtocolChat,
		Ext: DialectExt{
			Origin:       ProtocolChat,
			OriginVendor: opts.OriginVendor,
			SafeFields:   map[string]any{},
			VendorFields: map[string]any{},
		},
	}
	ir.PublicModel, _ = body["model"].(string)
	if _, hasStream := body["stream"]; hasStream {
		s, ok := body["stream"].(bool)
		if !ok {
			return nil, responsesMessagesErr("invalid_request_error", "stream", "stream must be a boolean")
		}
		ir.Stream = s
		ir.Ext.SafeFields["_explicit_stream"] = true
	}

	for k, v := range body {
		if v == nil {
			continue
		}
		switch k {
		case "model", "stream", "messages", "tools", "tool_choice", "response_format",
			"max_tokens", "max_completion_tokens", "temperature", "top_p", "stop",
			"parallel_tool_calls", "presence_penalty", "frequency_penalty", "seed",
			"reasoning_effort", "user", "metadata", "stream_options":
		case "web_search_options", "mcp_servers":
			ir.HasHostedTools = true
			ir.Ext.SafeFields[k] = v
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    k,
				Feature: k,
				Code:    "unsupported_feature",
			})
		case "n":
			ir.Ext.SafeFields[k] = v
			if !isNumericOne(v) {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "n",
					Feature: "n other than 1",
					Code:    "unsupported_feature",
				})
			}
		case "store":
			ir.Ext.SafeFields[k] = v
			if b, ok := v.(bool); !ok || b {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "store",
					Feature: "store",
					Code:    "unsupported_feature",
					Reason:  "store=true is not supported on shared channels",
				})
			}
		default:
			ir.Ext.SafeFields[k] = v
			if slices.Contains(opts.VendorOnlyParams, k) {
				ir.Ext.VendorFields[k] = v
			} else if !slices.Contains(opts.AllowedParams, k) {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    k,
					Feature: k,
					Code:    "unsupported_feature",
				})
			}
		}
	}

	if rawOpts, ok := body["stream_options"].(map[string]any); ok {
		if inc, _ := rawOpts["include_usage"].(bool); inc {
			ir.IncludeStreamUsage = true
		}
		ir.Ext.SafeFields["stream_options"] = DeepCopyBody(rawOpts)
		for sk := range rawOpts {
			if sk != "include_usage" && sk != "include_obfuscation" {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:   "stream_options." + sk,
					Code:   "unsupported_feature",
					Reason: "unsupported stream_options." + sk,
				})
			}
		}
	} else if body["stream_options"] != nil {
		return nil, responsesMessagesErr("invalid_request_error", "stream_options", "stream_options must be an object")
	}

	if body["max_completion_tokens"] != nil && body["max_tokens"] != nil {
		ir.Ext.SafeFields["max_tokens"] = body["max_tokens"]
		ir.Ext.SafeFields["max_completion_tokens"] = body["max_completion_tokens"]
		ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
			Name:   "max_completion_tokens",
			Code:   "invalid_request_error",
			Reason: "specify only one of max_tokens or max_completion_tokens",
		})
	} else if rawLim := firstNonNil(body["max_completion_tokens"], body["max_tokens"]); rawLim != nil {
		lim, err := parsePositiveInt(rawLim)
		if err != nil {
			return nil, fmt.Errorf("%w: max_tokens %v", ErrRequestTranslation, err)
		}
		ir.Sampling.MaxOutputTokens = &lim
		if body["max_completion_tokens"] != nil {
			ir.Ext.SafeFields["use_max_completion_tokens"] = true
		}
	}

	if t, ok := toFloat64Ptr(body["temperature"]); ok {
		ir.Sampling.Temperature = t
	}
	if p, ok := toFloat64Ptr(body["top_p"]); ok {
		ir.Sampling.TopP = p
	}
	if pp, ok := toFloat64Ptr(body["presence_penalty"]); ok {
		ir.Sampling.PresencePenalty = pp
	}
	if fp, ok := toFloat64Ptr(body["frequency_penalty"]); ok {
		ir.Sampling.FrequencyPenalty = fp
	}
	if sd, ok := toInt64Ptr(body["seed"]); ok {
		ir.Sampling.Seed = sd
	}
	if ptc, ok := body["parallel_tool_calls"].(bool); ok {
		ir.Sampling.ParallelToolCalls = &ptc
	}
	if rawStop := body["stop"]; rawStop != nil {
		switch s := rawStop.(type) {
		case string:
			ir.Sampling.StopSequences = []string{s}
		case []any:
			for _, item := range s {
				str, ok := item.(string)
				if !ok {
					return nil, fmt.Errorf("%w: stop sequence must be string", ErrRequestTranslation)
				}
				ir.Sampling.StopSequences = append(ir.Sampling.StopSequences, str)
			}
		default:
			return nil, fmt.Errorf("%w: invalid stop field", ErrRequestTranslation)
		}
	}

	if eff, ok := body["reasoning_effort"].(string); ok {
		ir.Sampling.Reasoning = &IRReasoningConfig{
			Mode:             "effort",
			Effort:           eff,
			Summary:          "auto",
			IncludeEncrypted: eff != "none",
		}
	} else if body["reasoning_effort"] != nil {
		return nil, responsesMessagesErr("invalid_request_error", "reasoning_effort", "reasoning_effort must be a string")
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

	if rf := body["response_format"]; rf != nil {
		outContract, err := decodeChatResponseFormat(rf)
		if err != nil {
			return nil, err
		}
		ir.Output = outContract
	}

	if rawTools := body["tools"]; rawTools != nil {
		tools, err := decodeChatTools(rawTools)
		if err != nil {
			return nil, err
		}
		ir.Tools = tools
	}
	if rawChoice := body["tool_choice"]; rawChoice != nil {
		tc, err := decodeChatToolChoice(rawChoice)
		if err != nil {
			return nil, err
		}
		ir.ToolChoice = tc
	}

	rawMsgs, ok := body["messages"].([]any)
	if !ok {
		return nil, fmt.Errorf("%w: messages array is required", ErrRequestTranslation)
	}
	for _, rawMsg := range rawMsgs {
		msg, isMap := rawMsg.(map[string]any)
		if !isMap {
			return nil, fmt.Errorf("%w: each message must be an object", ErrRequestTranslation)
		}
		if audio, hasAudio := msg["audio"].(map[string]any); hasAudio && audio["id"] != nil {
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, "messages.audio.id")
		}
		roleStr, _ := msg["role"].(string)
		switch roleStr {
		case "system", "developer":
			if len(ir.Turns) > 0 {
				ir.Ext.SafeFields["late_system_message"] = true
			}
			parts, s7Refs, err := decodeChatContentParts(msg["content"], false)
			if err != nil {
				return nil, err
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
			extras := extractChatMessageExtras(msg, "role", "content")
			if roleStr == "developer" || len(extras) > 0 {
				if len(parts) == 0 {
					parts = []IRPart{{Kind: PartText}}
				}
				for i := range parts {
					if parts[i].Ext.SafeFields == nil {
						parts[i].Ext.SafeFields = map[string]any{}
					}
					parts[i].Ext.Origin = ProtocolChat
					if roleStr == "developer" {
						parts[i].Ext.SafeFields["role"] = "developer"
					}
					if i == 0 && len(extras) > 0 {
						parts[i].Ext.SafeFields["msg_extras"] = extras
					}
				}
			}
			ir.System = append(ir.System, parts...)
		case "user":
			parts, s7Refs, err := decodeChatContentParts(msg["content"], false)
			if err != nil {
				return nil, err
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
			if msg["tool_calls"] != nil {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "messages.tool_calls",
					Feature: "tool_calls outside assistant messages",
				})
			}
			ir.Turns = append(ir.Turns, IRTurn{
				Role:  RoleUser,
				Parts: parts,
				Ext:   DialectExt{Origin: ProtocolChat, SafeFields: extractChatMessageExtras(msg, "role", "content")},
			})
		case "assistant":
			var parts []IRPart
			if rField := ChatReasoningField(msg); rField != "" && msg["reasoning_details"] == nil {
				rc, _ := msg[rField].(string)
				rawMark := rc
				if rawMark == "" {
					rawMark = "raw_bound_" + rField
				}
				parts = append(parts, IRPart{
					Kind:            PartReasoning,
					Thinking:        rc,
					CarrierKind:     ReasoningKindChatReasoningContent,
					SealedOrRawData: rawMark,
					Ext:             DialectExt{Origin: ProtocolChat, SafeFields: map[string]any{"raw_field": rField}},
				})
			}
			if rdSlice, ok := msg["reasoning_details"].([]any); ok {
				if len(rdSlice) == 0 {
					parts = append(parts, IRPart{
						Kind:            PartReasoning,
						CarrierKind:     ReasoningKindChatReasoningContent,
						SealedOrRawData: "raw_bound_empty_details",
					})
				}
				for _, rawD := range rdSlice {
					dm, okD := rawD.(map[string]any)
					if !okD {
						parts = append(parts, IRPart{Kind: PartReasoning, SealedOrRawData: "raw_bound_malformed"})
						continue
					}
					switch dm["type"] {
					case "reasoning.encrypted":
						data, _ := dm["data"].(string)
						if data == "" {
							data = "raw_bound_empty_encrypted"
						}
						parts = append(parts, IRPart{
							Kind:            PartReasoning,
							Thinking:        stringValue(msg["reasoning_content"]),
							CarrierKind:     ReasoningKindChatReasoningContent,
							SealedOrRawData: data,
						})
					case "reasoning.summary":
						if s, _ := dm["summary"].(string); s != "" {
							parts = append(parts, IRPart{Kind: PartReasoning, Summary: []string{s}})
						}
					case "reasoning.text":
						if t, _ := dm["text"].(string); t != "" {
							parts = append(parts, IRPart{Kind: PartReasoning, Thinking: t})
						}
					default:
						parts = append(parts, IRPart{Kind: PartReasoning, SealedOrRawData: "raw_bound_unknown_detail"})
					}
				}
			}
			textParts, s7Refs, err := decodeChatContentParts(msg["content"], true)
			if err != nil {
				return nil, err
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
			parts = append(parts, textParts...)
			if ref, ok := msg["refusal"].(string); ok && ref != "" {
				parts = append(parts, IRPart{Kind: PartText, Text: ref, Refusal: true})
			}
			if rawTCs, hasTC := msg["tool_calls"]; hasTC && rawTCs != nil {
				tcs, okTC := rawTCs.([]any)
				if !okTC {
					return nil, responsesMessagesErr("invalid_request_error", "messages.tool_calls", "tool_calls must be an array")
				}
				for _, rawTC := range tcs {
					tcMap, _ := rawTC.(map[string]any)
					tcType, _ := tcMap["type"].(string)
					fn, _ := tcMap["function"].(map[string]any)
					id, _ := tcMap["id"].(string)
					name, _ := fn["name"].(string)
					args, hasArgs := fn["arguments"].(string)
					parts = append(parts, IRPart{
						Kind:          PartToolCall,
						ID:            id,
						Name:          name,
						ArgumentsJSON: args,
						Ext: DialectExt{
							Origin: ProtocolChat,
							SafeFields: map[string]any{
								"tc_type":  tcType,
								"has_args": hasArgs,
							},
						},
					})
				}
			}
			ir.Turns = append(ir.Turns, IRTurn{
				Role:  RoleAssistant,
				Parts: parts,
				Ext:   DialectExt{Origin: ProtocolChat, SafeFields: extractChatAssistantExtras(msg)},
			})
		case "tool":
			callID, _ := msg["tool_call_id"].(string)
			subParts, s7Refs, err := decodeChatContentParts(msg["content"], false)
			if err != nil {
				return nil, err
			}
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
			var flat strings.Builder
			for _, sp := range subParts {
				if sp.Kind == PartText {
					flat.WriteString(sp.Text)
				}
			}
			ir.Turns = append(ir.Turns, IRTurn{
				Role: RoleTool,
				Parts: []IRPart{{
					Kind:       PartToolResult,
					ToolCallID: callID,
					Text:       flat.String(),
					Content:    subParts,
				}},
				Ext: DialectExt{Origin: ProtocolChat, SafeFields: extractChatMessageExtras(msg, "role", "content", "tool_call_id")},
			})
		default:
			return nil, NewTranslationError(fmt.Sprintf("unsupported Chat role %q", roleStr))
		}
	}
	_ = headers
	return ir, nil
}

func (chatProtocolCodec) EncodeRequest(ir *CanonicalRequest, opts IREncodeOptions) (*IREncodedPlan, error) {
	if ir == nil {
		return nil, NewTranslationError("nil canonical request")
	}
	ir, err := resolveDeferredTools(ir)
	if err != nil {
		return nil, err
	}
	warns, err := ArbitrateDialectExt(ir.Ext, ProtocolChat, opts.AllowedParams...)
	if err != nil {
		return nil, err
	}
	if ir.TopCache != nil && ir.OriginProtocol != ProtocolChat {
		warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
	}
	if ir.Sampling.TopK != nil && ir.OriginProtocol != ProtocolChat {
		return nil, CannotTranslateError("top_k", ProtocolChat)
	}

	out := map[string]any{}
	if ir.OriginProtocol == ProtocolChat {
		for k, v := range ir.Ext.SafeFields {
			if k == "use_max_completion_tokens" || k == "raw_metadata" || k == "late_system_message" || k == "_explicit_stream" {
				continue
			}
			out[k] = v
		}
	}

	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}
	if targetModel != "" {
		out["model"] = targetModel
	}
	if ir.Stream {
		out["stream"] = true
		if ir.OriginProtocol == ProtocolChat && out["stream_options"] != nil {
			so, _ := out["stream_options"].(map[string]any)
			so = maps.Clone(so)
			if so == nil {
				so = map[string]any{}
			}
			so["include_usage"] = true
			out["stream_options"] = so
		}
	} else if ir.OriginProtocol == ProtocolChat && ir.Ext.SafeFields["_explicit_stream"] == true {
		out["stream"] = false
	}

	idCodec := NewToolIDCodec()
	nsCodec := NewNamespaceToolCodec()

	if ir.OriginProtocol == ProtocolResponses && len(ir.ProhibitedStateRefs) > 0 {
		return nil, NewTranslationError("Responses " + ir.ProhibitedStateRefs[0] + " cannot be represented on Chat Completions")
	}

	// 跨协议输入来自 Anthropic Messages 时，非法 metadata 子键需显式拒绝；thinking 映射为 reasoning_effort。
	if ir.OriginProtocol == ProtocolMessages {
		if rawMeta, ok := ir.Ext.SafeFields["raw_metadata"].(map[string]any); ok {
			for mk, mv := range rawMeta {
				if mv != nil && mk != "user_id" {
					return nil, CannotTranslateError("metadata."+mk, ProtocolChat)
				}
			}
		}
	}
	if ir.OriginProtocol == ProtocolGemini {
		if ir.Sampling.TopK != nil {
			return nil, NewTranslationError("cannot translate Gemini generationConfig.topK to Chat Completions")
		}
	}

	// Sampling
	if ir.Sampling.MaxOutputTokens != nil {
		if ir.OriginProtocol == ProtocolChat && ir.Ext.SafeFields["use_max_completion_tokens"] == true {
			out["max_completion_tokens"] = *ir.Sampling.MaxOutputTokens
		} else {
			out["max_tokens"] = *ir.Sampling.MaxOutputTokens
		}
	}
	if ir.Sampling.Temperature != nil {
		out["temperature"] = *ir.Sampling.Temperature
	}
	if ir.Sampling.TopP != nil {
		out["top_p"] = *ir.Sampling.TopP
	}
	if ir.Sampling.PresencePenalty != nil {
		out["presence_penalty"] = *ir.Sampling.PresencePenalty
	}
	if ir.Sampling.FrequencyPenalty != nil {
		out["frequency_penalty"] = *ir.Sampling.FrequencyPenalty
	}
	if ir.Sampling.Seed != nil {
		out["seed"] = *ir.Sampling.Seed
	}
	if ir.Sampling.ParallelToolCalls != nil {
		out["parallel_tool_calls"] = *ir.Sampling.ParallelToolCalls
	}
	if len(ir.Sampling.StopSequences) == 1 && ir.OriginProtocol == ProtocolChat {
		out["stop"] = ir.Sampling.StopSequences[0]
	} else if len(ir.Sampling.StopSequences) > 0 {
		stops := make([]any, len(ir.Sampling.StopSequences))
		for i, s := range ir.Sampling.StopSequences {
			stops[i] = s
		}
		out["stop"] = stops
	}
	if ir.Sampling.Reasoning != nil && ir.OriginProtocol == ProtocolMessages {
		if effort := messagesReasoningToChatEffort(ir.Sampling.Reasoning); effort != "" {
			out["reasoning_effort"] = effort
			if effort != "none" {
				stripped := false
				if t, ok := out["temperature"]; ok && t != nil && !isNumericOne(t) {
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
		}
	} else if ir.Sampling.Reasoning != nil {
		if ir.Sampling.Reasoning.Effort != "" {
			out["reasoning_effort"] = ir.Sampling.Reasoning.Effort
		}
		if ir.Sampling.Reasoning.BudgetTokens != nil && ir.OriginProtocol == ProtocolResponses {
			out["thinking_budget"] = *ir.Sampling.Reasoning.BudgetTokens
		}
	}
	if ir.User != "" {
		out["user"] = ir.User
	}
	if ir.OriginProtocol == ProtocolChat && ir.Ext.SafeFields["raw_metadata"] != nil {
		out["metadata"] = ir.Ext.SafeFields["raw_metadata"]
	} else if len(ir.Metadata) > 0 && ir.OriginProtocol != ProtocolMessages {
		// Anthropic metadata holds only user_id, already sent as user; Chat refuses metadata without store.
		m := make(map[string]any, len(ir.Metadata))
		for k, v := range ir.Metadata {
			m[k] = v
		}
		out["metadata"] = m
	}

	// Output contract -> response_format
	if ir.Output != nil {
		switch ir.Output.Kind {
		case OutputText:
			if ir.OriginProtocol == ProtocolChat {
				out["response_format"] = map[string]any{"type": "text"}
			}
		case OutputJSONObject:
			out["response_format"] = map[string]any{"type": "json_object"}
		case OutputJSONSchema:
			name := ir.Output.SchemaName
			if name == "" {
				name = "response"
			}
			compiled, scWarns := CompileToolSchema(ir.Output.Schema, "openai-chat")
			for _, sw := range scWarns {
				warns = appendUniqueWarning(warns, sw)
			}
			js := map[string]any{
				"name":   name,
				"schema": compiled,
			}
			if ir.Output.SchemaDescription != "" {
				js["description"] = ir.Output.SchemaDescription
			}
			if ir.Output.Strict != nil {
				js["strict"] = *ir.Output.Strict
			}
			out["response_format"] = map[string]any{
				"type":        "json_schema",
				"json_schema": js,
			}
		}
	}

	// Tools
	if len(ir.Tools) > 0 {
		encodedTools, toolWarns, terr := encodeIRToolsToChat(ir.Tools, ir.OriginProtocol, nsCodec)
		if terr != nil {
			return nil, terr
		}
		for _, tw := range toolWarns {
			warns = appendUniqueWarning(warns, tw)
		}
		if len(encodedTools) > 0 {
			out["tools"] = encodedTools
		}
	}
	if ir.ToolChoice != nil {
		tc, tcErr := encodeIRToolChoiceToChat(ir.ToolChoice, nsCodec)
		if tcErr != nil {
			return nil, tcErr
		}
		if tc != nil {
			out["tool_choice"] = tc
		}
		if ir.ToolChoice.DisableParallel != nil && out["parallel_tool_calls"] == nil {
			out["parallel_tool_calls"] = !*ir.ToolChoice.DisableParallel
		}
	}

	// Messages
	var msgs []any
	if len(ir.System) > 0 {
		if ir.OriginProtocol == ProtocolResponses {
			for _, sp := range ir.System {
				if sp.Kind != PartText {
					return nil, CannotTranslateError(string(sp.Kind)+" content", ProtocolChat)
				}
				if sp.Text != "" {
					msgs = append(msgs, map[string]any{"role": "system", "content": sp.Text})
				}
			}
		} else {
			var sysText strings.Builder
			role := "system"
			var sysExtras map[string]any
			for _, sp := range ir.System {
				if sp.Cache != nil && ir.OriginProtocol != ProtocolChat {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				if len(sp.Citations) > 0 && ir.OriginProtocol != ProtocolChat {
					return nil, CannotTranslateError("text.citations", ProtocolChat)
				}
				if r, ok := sp.Ext.SafeFields["role"].(string); ok && r == "developer" && ir.OriginProtocol == ProtocolChat {
					role = "developer"
				}
				if ex, ok := sp.Ext.SafeFields["msg_extras"].(map[string]any); ok && sysExtras == nil && ir.OriginProtocol == ProtocolChat {
					sysExtras = ex
				}
				if sp.Kind == PartText {
					if sysText.Len() > 0 && ir.OriginProtocol != ProtocolMessages {
						sysText.WriteString("\n")
					}
					sysText.WriteString(sp.Text)
				} else if sp.Clip != nil {
					return nil, CannotTranslateError("video content", ProtocolChat)
				} else if ir.OriginProtocol != ProtocolChat {
					return nil, CannotTranslateError(string(sp.Kind)+" content", ProtocolChat)
				}
			}
			if sysText.Len() > 0 {
				sm := map[string]any{"role": role, "content": sysText.String()}
				mergeChatMessageExtras(sm, sysExtras)
				msgs = append(msgs, sm)
			}
		}
	}

	for _, turn := range ir.Turns {
		switch turn.Role {
		case RoleUser:
			content, uWarns, uErr := encodeIRUserPartsToChat(turn.Parts, ir.OriginProtocol)
			if uErr != nil {
				return nil, uErr
			}
			for _, uw := range uWarns {
				warns = appendUniqueWarning(warns, uw)
			}
			um := map[string]any{"role": "user", "content": content}
			if ir.OriginProtocol == ProtocolChat {
				mergeChatMessageExtras(um, turn.Ext.SafeFields)
			}
			msgs = append(msgs, um)
		case RoleAssistant:
			m := map[string]any{"role": "assistant"}
			if ir.OriginProtocol == ProtocolChat {
				mergeChatMessageExtras(m, turn.Ext.SafeFields)
			}
			var textBuf strings.Builder
			var refusalBuf strings.Builder
			var toolCalls []any
			var reasoningBuf strings.Builder
			for _, p := range turn.Parts {
				if p.Cache != nil && ir.OriginProtocol != ProtocolChat {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				switch p.Kind {
				case PartText:
					if len(p.Citations) > 0 && ir.OriginProtocol != ProtocolChat {
						return nil, CannotTranslateError("text.citations", ProtocolChat)
					}
					if len(toolCalls) > 0 && ir.OriginProtocol == ProtocolMessages {
						return nil, CannotTranslateError("text after a tool_use block", ProtocolChat)
					}
					if p.Refusal {
						refusalBuf.WriteString(p.Text)
					} else {
						textBuf.WriteString(p.Text)
					}
				case PartMedia:
					if p.Clip != nil {
						return nil, CannotTranslateError("video content", ProtocolChat)
					}
					if ir.OriginProtocol != ProtocolChat {
						return nil, CannotTranslateError("assistant image content", ProtocolChat)
					}
				case PartReasoning:
					if IsReasoningEnvelope(p.SealedOrRawData) {
						warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
						continue
					}
					if p.SealedOrRawData != "" && ir.OriginProtocol == ProtocolMessages && p.CarrierKind != ReasoningKindChatReasoningContent {
						// Signed Anthropic thinking only replays on Anthropic; drop it as the Responses encoder does.
						warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
						continue
					}
					if p.CarrierKind == ReasoningKindChatReasoningContent && p.SealedOrRawData != "" {
						if ir.OriginProtocol == ProtocolChat || opts.RestoreReasoningHistory {
							if !strings.HasPrefix(p.SealedOrRawData, "raw_bound_") {
								reasoningBuf.WriteString(p.SealedOrRawData)
							} else if p.Thinking != "" {
								reasoningBuf.WriteString(p.Thinking)
							}
						}
					} else if ir.OriginProtocol == ProtocolChat && p.Thinking != "" {
						reasoningBuf.WriteString(p.Thinking)
					}
				case PartToolCall:
					if p.ServerToolKind != "" && ir.OriginProtocol != ProtocolChat {
						return nil, CannotTranslateError(p.ServerToolKind+" content", ProtocolChat)
					}
					fnName := p.Name
					if p.Namespace != "" {
						fnName = FlattenNamespaceToolName(p.Namespace, p.Name)
					}
					args := p.ArgumentsJSON
					if p.IsCustom && args == "" {
						b, _ := json.Marshal(map[string]any{"input": p.CustomInput})
						args = string(b)
					}
					if args == "" {
						args = "{}"
					}
					callID := p.ID
					if callID == "" {
						callID = idCodec.Encode(fnName)
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   callID,
						"type": "function",
						"function": map[string]any{
							"name":      fnName,
							"arguments": args,
						},
					})
				}
			}
			if textBuf.Len() > 0 {
				m["content"] = textBuf.String()
			} else if len(toolCalls) == 0 && ir.OriginProtocol == ProtocolMessages {
				m["content"] = ""
			} else {
				m["content"] = nil
			}
			if refusalBuf.Len() > 0 {
				m["refusal"] = refusalBuf.String()
			}
			if reasoningBuf.Len() > 0 {
				m["reasoning_content"] = reasoningBuf.String()
			}
			if len(toolCalls) > 0 {
				m["tool_calls"] = toolCalls
			}
			msgs = append(msgs, m)
		case RoleTool:
			for _, p := range turn.Parts {
				if p.Kind != PartToolResult {
					continue
				}
				if p.Cache != nil && ir.OriginProtocol != ProtocolChat {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				if ir.OriginProtocol != ProtocolChat {
					for _, sp := range p.Content {
						if sp.Kind == PartMedia {
							return nil, CannotTranslateError("tool_result image content", ProtocolChat)
						}
						if len(sp.Citations) > 0 {
							return nil, CannotTranslateError("text.citations", ProtocolChat)
						}
					}
				}
				var contentVal any
				if ir.OriginProtocol == ProtocolChat && hasNonTextPart(p.Content) {
					var err error
					var subWarns []string
					contentVal, subWarns, err = encodeIRUserPartsToChat(p.Content, ir.OriginProtocol)
					if err != nil {
						return nil, err
					}
					for _, sw := range subWarns {
						warns = appendUniqueWarning(warns, sw)
					}
				} else {
					txt := p.Text
					if txt == "" && len(p.Content) > 0 {
						var tb strings.Builder
						for _, sp := range p.Content {
							if sp.Kind == PartText {
								tb.WriteString(sp.Text)
							}
						}
						txt = tb.String()
					}
					if p.IsError {
						if txt == "" {
							txt = "[tool_error]"
						} else {
							txt = "[tool_error]\n" + txt
						}
					}
					contentVal = txt
				}
				tm := map[string]any{
					"role":         "tool",
					"tool_call_id": p.ToolCallID,
					"content":      contentVal,
				}
				if ir.OriginProtocol == ProtocolChat {
					mergeChatMessageExtras(tm, turn.Ext.SafeFields)
				}
				msgs = append(msgs, tm)
			}
		}
	}
	if len(msgs) == 0 && ir.OriginProtocol != ProtocolChat {
		return nil, NewTranslationError("conversation produced no messages")
	}
	out["messages"] = msgs

	return &IREncodedPlan{
		Body: out,
		State: &IRCodecState{
			OriginProtocol:      ir.OriginProtocol,
			TargetProtocol:      ProtocolChat,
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

func (chatProtocolCodec) DecodeResponse(ctx context.Context, raw []byte, state *IRCodecState) (*CanonicalResponse, error) {
	usage, err := chatCompletionUsage(raw)
	if err != nil {
		// 部分兼容中转在 tool_calls 非流式回复中省略 message.role 字段；跨协议响应转换时允许容错提取。
		if state != nil && state.OriginProtocol != ProtocolChat && err.Error() == "missing assistant message in chat completion" {
			usage = usageFrom(raw)
		} else {
			if pe := inlineProviderError(http.StatusOK, raw); pe != nil {
				return nil, pe
			}
			return nil, err
		}
	}
	var wire struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Created int64  `json:"created"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Content          string `json:"content"`
				Refusal          string `json:"refusal"`
				ReasoningContent string `json:"reasoning_content"`
				ToolCalls        []struct {
					ID       string `json:"id"`
					Function struct {
						Name      string `json:"name"`
						Arguments string `json:"arguments"`
					} `json:"function"`
				} `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
		Usage map[string]any `json:"usage"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil || len(wire.Choices) == 0 {
		return nil, errors.New("invalid chat completion")
	}
	ch := wire.Choices[0]
	var parts []IRPart
	if ch.Message.ReasoningContent != "" {
		sealed := ch.Message.ReasoningContent
		scope := ReasoningScopeFromContext(ctx)
		upModel := wire.Model
		if state != nil && state.UpstreamModel != "" {
			upModel = state.UpstreamModel
		}
		if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
			ProviderFamily: state.sealFamily("openai"),
			ModelID:        upModel,
			Kind:           ReasoningKindChatReasoningContent,
			RawData:        ch.Message.ReasoningContent,
			Thinking:       ch.Message.ReasoningContent,
		}, scope); sErr == nil {
			sealed = env
		}
		parts = append(parts, IRPart{
			Kind:            PartReasoning,
			Thinking:        ch.Message.ReasoningContent,
			Summary:         []string{ch.Message.ReasoningContent},
			CarrierKind:     ReasoningKindChatReasoningContent,
			SealedOrRawData: sealed,
		})
	}
	if ch.Message.Content != "" {
		parts = append(parts, IRPart{Kind: PartText, Text: ch.Message.Content})
	}
	if ch.Message.Refusal != "" {
		parts = append(parts, IRPart{Kind: PartText, Text: ch.Message.Refusal, Refusal: true})
	}
	for _, tc := range ch.Message.ToolCalls {
		callID := tc.ID
		name := tc.Function.Name
		var ns string
		if state != nil {
			if state.ToolIDs != nil && callID != "" {
				callID = state.ToolIDs.Decode(callID)
			}
			if state.Namespaces != nil {
				if origNS, origName, wasFlat := state.Namespaces.Restore(name); wasFlat {
					ns, name = origNS, origName
				}
			}
		}
		parts = append(parts, IRPart{
			Kind:          PartToolCall,
			ID:            callID,
			Name:          name,
			Namespace:     ns,
			ArgumentsJSON: tc.Function.Arguments,
		})
	}

	stop := StopEndTurn
	switch ch.FinishReason {
	case "length":
		stop = StopMaxTokens
	case "tool_calls":
		stop = StopToolCalls
	case "content_filter":
		stop = StopContentFilter
	default:
		if len(ch.Message.ToolCalls) > 0 {
			stop = StopToolCalls
		}
	}

	var rawDoc map[string]any
	_ = json.Unmarshal(raw, &rawDoc)
	var reasoningTok *float64
	var parsedUsage struct {
		Usage *openAIUsage `json:"usage"`
	}
	if json.Unmarshal(raw, &parsedUsage) == nil && parsedUsage.Usage != nil && validCount(parsedUsage.Usage.CompletionTokensDetails.ReasoningTokens) {
		val := *parsedUsage.Usage.CompletionTokensDetails.ReasoningTokens
		reasoningTok = &val
	}
	return &CanonicalResponse{
		OriginProtocol:  ProtocolChat,
		ID:              wire.ID,
		Model:           wire.Model,
		CreatedAt:       wire.Created,
		Parts:           parts,
		StopReason:      stop,
		Usage:           usage,
		ReasoningTokens: reasoningTok,
		RawUsage:        wire.Usage,
		RawBytes:        slices.Clone(raw),
		Ext:             DialectExt{Origin: ProtocolChat, SafeFields: rawDoc},
	}, nil
}

func (chatProtocolCodec) EncodeResponse(resp *CanonicalResponse, state *IRCodecState) ([]byte, error) {
	if resp == nil {
		return nil, errors.New("nil canonical response")
	}
	if resp.StopReason == StopFailed || resp.StopReason == StopCancelled {
		return nil, errors.New("provider did not complete the request")
	}
	modelName := resp.Model
	if state != nil && state.PublicModel != "" {
		modelName = state.PublicModel
	}
	if resp.OriginProtocol == ProtocolChat && resp.Ext.SafeFields != nil {
		hasSealedReasoning := false
		for _, p := range resp.Parts {
			if p.Kind == PartReasoning && IsReasoningEnvelope(p.SealedOrRawData) {
				hasSealedReasoning = true
				break
			}
		}
		if !hasSealedReasoning && len(resp.RawBytes) > 0 {
			if state != nil && state.PublicModel != "" {
				return ProjectResponseJSON(resp.RawBytes, "openai-chat", state.PublicModel), nil
			}
			return slices.Clone(resp.RawBytes), nil
		}
		doc := DeepCopyBody(resp.Ext.SafeFields)
		if modelName != "" {
			doc["model"] = modelName
		}
		// 将 DecodeResponse 已封包的 portico:rs1: 推理信封写回同协议响应文档，防止裸密文透传导致切备失能。
		for _, p := range resp.Parts {
			if p.Kind == PartReasoning && IsReasoningEnvelope(p.SealedOrRawData) {
				if choices, ok := doc["choices"].([]any); ok && len(choices) > 0 {
					if ch0, ok := choices[0].(map[string]any); ok {
						if msgMap, ok := ch0["message"].(map[string]any); ok && msgMap["reasoning_details"] == nil {
							if details := EmbedReasoningInChat(p.Thinking, p.SealedOrRawData); len(details) > 0 {
								msgMap["reasoning_details"] = details
							}
						}
					}
				}
				break
			}
		}
		return marshalNoEscape(doc)
	}

	msg := map[string]any{"role": "assistant"}
	var textBuf, refusalBuf strings.Builder
	var toolCalls []any
	hasForeignPrivateThinking := false
	for _, p := range resp.Parts {
		switch p.Kind {
		case PartReasoning:
			if resp.OriginProtocol == ProtocolMessages || resp.OriginProtocol == ProtocolGemini {
				// Anthropic 与 Gemini 的思考块属于上游私有状态，严禁泄漏进 Chat 响应；若同轮伴随工具调用则拒绝并要求原生端点。
				hasForeignPrivateThinking = true
				continue
			}
			if p.Thinking != "" {
				msg["reasoning_content"] = p.Thinking
				if details := EmbedReasoningInChat(p.Thinking, p.SealedOrRawData); len(details) > 0 {
					msg["reasoning_details"] = details
				}
			} else if p.SealedOrRawData != "" {
				sumTxt := strings.Join(p.Summary, "")
				if sumTxt != "" {
					msg["reasoning_content"] = sumTxt
				}
				if details := EmbedReasoningInChat(sumTxt, p.SealedOrRawData); len(details) > 0 {
					msg["reasoning_details"] = details
				}
			}
		case PartText:
			if p.Refusal {
				refusalBuf.WriteString(p.Text)
			} else {
				textBuf.WriteString(p.Text)
			}
		case PartToolCall:
			if p.ThoughtSignature != "" && resp.OriginProtocol != ProtocolChat {
				return nil, ErrThinkingToolHistory
			}
			name := p.Name
			if p.Namespace != "" {
				name = FlattenNamespaceToolName(p.Namespace, p.Name)
			}
			args := p.ArgumentsJSON
			if args == "" {
				args = "{}"
			}
			id := p.ID
			if id == "" {
				id = fmt.Sprintf("call_portico_%d", len(toolCalls))
			}
			toolCalls = append(toolCalls, map[string]any{
				"id":   id,
				"type": "function",
				"function": map[string]any{
					"name":      name,
					"arguments": args,
				},
			})
		}
	}
	if hasForeignPrivateThinking && (len(toolCalls) > 0 || resp.StopReason == StopToolCalls) {
		return nil, ErrThinkingToolHistory
	}
	if textBuf.Len() > 0 || len(toolCalls) == 0 {
		msg["content"] = textBuf.String()
	} else {
		msg["content"] = nil
	}
	if refusalBuf.Len() > 0 {
		msg["refusal"] = refusalBuf.String()
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}

	finish := "stop"
	switch resp.StopReason {
	case StopMaxTokens, StopIncomplete:
		finish = "length"
	case StopToolCalls:
		finish = "tool_calls"
	case StopContentFilter:
		finish = "content_filter"
	}

	id := resp.ID
	if id == "" {
		id = fmt.Sprintf("chatcmpl_portico_%d", time.Now().UnixNano())
	} else if !strings.HasPrefix(id, "chatcmpl") {
		id = "chatcmpl_" + id
	}
	created := resp.CreatedAt
	if created == 0 {
		created = time.Now().Unix()
	}

	out := map[string]any{
		"id":      id,
		"object":  "chat.completion",
		"created": created,
		"model":   modelName,
		"choices": []any{
			map[string]any{
				"index":         0,
				"message":       msg,
				"finish_reason": finish,
			},
		},
	}
	if uMap := pricingUsageToChatUsageMap(resp.Usage, resp.ReasoningTokens); uMap != nil {
		out["usage"] = uMap
	}
	return marshalNoEscape(out)
}

func (chatProtocolCodec) DecodeStream(ctx context.Context, r io.Reader, state *IRCodecState, emit func(CanonicalStreamEvent) error) (pricing.Usage, error) {
	verifier := NewStreamTerminalVerifier()
	var totalUsage openAIUsage
	var reasoningBuf strings.Builder
	var lastModel string
	started := false
	reasoningEmittedDone := false
	lastStop := StopEndTurn
	sawTool := false

	flushReasoningDone := func() error {
		if reasoningBuf.Len() == 0 || reasoningEmittedDone {
			return nil
		}
		reasoningEmittedDone = true
		upModel := lastModel
		if state != nil && state.UpstreamModel != "" {
			upModel = state.UpstreamModel
		}
		sealed := reasoningBuf.String()
		if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
			ProviderFamily: state.sealFamily("openai"),
			ModelID:        upModel,
			Kind:           ReasoningKindChatReasoningContent,
			RawData:        reasoningBuf.String(),
			Thinking:       reasoningBuf.String(),
		}, ReasoningScopeFromContext(ctx)); sErr == nil {
			sealed = env
		}
		re := CanonicalStreamEvent{
			Kind:            StreamEventReasoningDone,
			ReasoningKind:   ReasoningKindChatReasoningContent,
			SealedOrRawData: sealed,
			OriginProtocol:  ProtocolChat,
		}
		verifier.Observe(re)
		return emit(re)
	}

	err := readSSE(r, 32<<20, func(data, frame []byte) (bool, error) {
		if len(data) == 0 {
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolChat, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)
		}
		if bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]")) {
			if err := flushReasoningDone(); err != nil {
				return true, err
			}
			var rTok *float64
			if validCount(totalUsage.CompletionTokensDetails.ReasoningTokens) {
				v := *totalUsage.CompletionTokensDetails.ReasoningTokens
				rTok = &v
			}
			ev := CanonicalStreamEvent{
				Kind:            StreamEventTerminal,
				StopReason:      lastStop,
				Usage:           totalUsage.toUsage(),
				ReasoningTokens: rTok,
				OriginProtocol:  ProtocolChat,
				RawFrame:        slices.Clone(frame),
			}
			verifier.Observe(ev)
			return true, emit(ev)
		}
		var chunk struct {
			ID      string          `json:"id"`
			Model   string          `json:"model"`
			Error   json.RawMessage `json:"error"`
			Usage   *openAIUsage    `json:"usage"`
			Choices []struct {
				FinishReason *string `json:"finish_reason"`
				Usage        *openAIUsage
				Delta        struct {
					Content          string `json:"content"`
					Refusal          string `json:"refusal"`
					ReasoningContent string `json:"reasoning_content"`
					ToolCalls        []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
		}
		if err := json.Unmarshal(data, &chunk); err != nil {
			return false, errors.New("invalid chat SSE chunk")
		}
		if chunk.Model != "" {
			lastModel = chunk.Model
		}
		for _, ch := range chunk.Choices {
			if ch.Usage != nil {
				totalUsage.update(ch.Usage)
			}
		}
		if chunk.Usage != nil {
			totalUsage.update(chunk.Usage)
		}
		if hasJSONError(chunk.Error) {
			sErr := errors.New("provider returned a stream error")
			ev := CanonicalStreamEvent{Kind: StreamEventError, Usage: totalUsage.toUsage(), Err: sErr, OriginProtocol: ProtocolChat, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			_ = emit(ev)
			return true, sErr
		}
		rawAttached := false
		takeRaw := func() []byte {
			if rawAttached {
				return nil
			}
			rawAttached = true
			return slices.Clone(frame)
		}
		if !started {
			started = true
			ev := CanonicalStreamEvent{
				Kind:           StreamEventStart,
				ID:             chunk.ID,
				Model:          chunk.Model,
				Usage:          totalUsage.toUsage(),
				OriginProtocol: ProtocolChat,
				RawFrame:       takeRaw(),
			}
			verifier.Observe(ev)
			if err := emit(ev); err != nil {
				return false, err
			}
		}
		for _, ch := range chunk.Choices {
			if ch.Delta.ReasoningContent != "" {
				reasoningBuf.WriteString(ch.Delta.ReasoningContent)
				ev := CanonicalStreamEvent{
					Kind:           StreamEventReasoningDelta,
					Text:           ch.Delta.ReasoningContent,
					ReasoningKind:  ReasoningKindChatReasoningContent,
					OriginProtocol: ProtocolChat,
					RawFrame:       takeRaw(),
				}
				verifier.Observe(ev)
				if err := emit(ev); err != nil {
					return false, err
				}
			}
			if ch.Delta.Content != "" {
				if err := flushReasoningDone(); err != nil {
					return false, err
				}
				ev := CanonicalStreamEvent{Kind: StreamEventTextDelta, Text: ch.Delta.Content, OriginProtocol: ProtocolChat, RawFrame: takeRaw()}
				verifier.Observe(ev)
				if err := emit(ev); err != nil {
					return false, err
				}
			}
			if ch.Delta.Refusal != "" {
				if err := flushReasoningDone(); err != nil {
					return false, err
				}
				ev := CanonicalStreamEvent{Kind: StreamEventTextDelta, Text: ch.Delta.Refusal, Refusal: true, OriginProtocol: ProtocolChat, RawFrame: takeRaw()}
				verifier.Observe(ev)
				if err := emit(ev); err != nil {
					return false, err
				}
			}
			for _, tc := range ch.Delta.ToolCalls {
				if err := flushReasoningDone(); err != nil {
					return false, err
				}
				sawTool = true
				if tc.ID != "" || tc.Function.Name != "" {
					callID := tc.ID
					name := tc.Function.Name
					var ns string
					if state != nil {
						if state.ToolIDs != nil && callID != "" {
							callID = state.ToolIDs.Decode(callID)
						}
						if state.Namespaces != nil && name != "" {
							if origNS, origName, ok := state.Namespaces.Restore(name); ok {
								ns, name = origNS, origName
							}
						}
					}
					ev := CanonicalStreamEvent{
						Kind:           StreamEventToolCallStart,
						Index:          tc.Index,
						ToolCallID:     callID,
						ToolName:       name,
						ToolNamespace:  ns,
						OriginProtocol: ProtocolChat,
						RawFrame:       takeRaw(),
					}
					verifier.Observe(ev)
					if err := emit(ev); err != nil {
						return false, err
					}
				}
				if tc.Function.Arguments != "" {
					ev := CanonicalStreamEvent{
						Kind:           StreamEventToolCallDelta,
						Index:          tc.Index,
						ArgumentsDelta: tc.Function.Arguments,
						OriginProtocol: ProtocolChat,
						RawFrame:       takeRaw(),
					}
					verifier.Observe(ev)
					if err := emit(ev); err != nil {
						return false, err
					}
				}
			}
			if ch.FinishReason != nil && *ch.FinishReason != "" {
				switch *ch.FinishReason {
				case "length":
					lastStop = StopMaxTokens
				case "tool_calls":
					lastStop = StopToolCalls
				case "content_filter":
					lastStop = StopContentFilter
				default:
					if sawTool {
						lastStop = StopToolCalls
					} else {
						lastStop = StopEndTurn
					}
				}
			}
		}
		if u := totalUsage.toUsage(); len(u) > 0 {
			var rTok *float64
			if validCount(totalUsage.CompletionTokensDetails.ReasoningTokens) {
				v := *totalUsage.CompletionTokensDetails.ReasoningTokens
				rTok = &v
			}
			ev := CanonicalStreamEvent{Kind: StreamEventUsage, Usage: u, ReasoningTokens: rTok, OriginProtocol: ProtocolChat, RawFrame: takeRaw()}
			verifier.Observe(ev)
			if err := emit(ev); err != nil {
				return false, err
			}
		}
		// 若该帧仅携带扩展字段（如 logprobs 或未知新字段），仍透传一帧保活事件以保证同协议原帧零丢失。
		if !rawAttached {
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolChat, RawFrame: takeRaw()}
			verifier.Observe(ev)
			if err := emit(ev); err != nil {
				return false, err
			}
		}
		return false, nil
	})
	return verifier.Finish(err)
}

type chatIRStreamEncoder struct {
	w                  http.ResponseWriter
	flusher            http.Flusher
	state              *IRCodecState
	id                 string
	created            int64
	sentRole           bool
	sentDone           bool
	sentError          bool
	hasPrivateThinking bool
	sawToolCalls       bool
	latestUse          pricing.Usage
	reasoningTokens    *float64
}

func (chatProtocolCodec) NewStreamEncoder(w http.ResponseWriter, state *IRCodecState) IRStreamEncoder {
	fl, _ := w.(http.Flusher)
	return &chatIRStreamEncoder{
		w:       w,
		flusher: fl,
		state:   state,
		id:      fmt.Sprintf("chatcmpl_portico_%d", time.Now().UnixNano()),
		created: time.Now().Unix(),
	}
}

func (e *chatIRStreamEncoder) modelName() string {
	if e.state != nil && e.state.PublicModel != "" {
		return e.state.PublicModel
	}
	if e.state != nil {
		return e.state.UpstreamModel
	}
	return ""
}

func (e *chatIRStreamEncoder) writeChunk(choices []any, usage map[string]any) error {
	chunk := map[string]any{
		"id":      e.id,
		"object":  "chat.completion.chunk",
		"created": e.created,
		"model":   e.modelName(),
		"choices": choices,
	}
	if usage != nil {
		chunk["usage"] = usage
	}
	b, err := marshalNoEscape(chunk)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.w, "data: %s\n\n", b); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func (e *chatIRStreamEncoder) WriteEvent(ev CanonicalStreamEvent) error {
	if ev.Usage != nil {
		e.latestUse = ev.Usage
	}
	if ev.ReasoningTokens != nil {
		v := *ev.ReasoningTokens
		e.reasoningTokens = &v
	}
	sameDialect := e.state != nil && e.state.OriginProtocol == ProtocolChat && e.state.TargetProtocol == ProtocolChat
	if sameDialect && ev.Kind != StreamEventError {
		if len(ev.RawFrame) == 0 {
			return nil
		}
		e.sentRole = true
		if ev.Kind == StreamEventTerminal {
			e.sentDone = true
		}
		outFrame := ev.RawFrame
		if pub := e.modelName(); pub != "" && (e.state == nil || pub != e.state.UpstreamModel) {
			if projected := ProjectSSEFrame(outFrame, "openai-chat", pub); len(projected) > 0 {
				outFrame = projected
			}
		}
		_, err := e.w.Write(outFrame)
		if e.flusher != nil {
			e.flusher.Flush()
		}
		return err
	}
	switch ev.Kind {
	case StreamEventKeepAlive:
		return nil
	case StreamEventStart:
		if ev.ID != "" {
			if strings.HasPrefix(ev.ID, "chatcmpl") {
				e.id = ev.ID
			} else {
				e.id = "chatcmpl_" + ev.ID
			}
		}
		e.sentRole = true
		return e.writeChunk([]any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant", "content": ""}, "finish_reason": nil}}, nil)
	case StreamEventReasoningDelta:
		if ev.OriginProtocol == ProtocolMessages || ev.OriginProtocol == ProtocolGemini {
			if e.sawToolCalls {
				return ErrThinkingToolHistory
			}
			e.hasPrivateThinking = true
			return nil
		}
		delta := map[string]any{"reasoning_content": ev.Text}
		if !e.sentRole {
			delta["role"] = "assistant"
			e.sentRole = true
		}
		return e.writeChunk([]any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}, nil)
	case StreamEventReasoningDone:
		if ev.OriginProtocol == ProtocolMessages || ev.OriginProtocol == ProtocolGemini {
			if e.sawToolCalls {
				return ErrThinkingToolHistory
			}
			e.hasPrivateThinking = true
			return nil
		}
		if ev.SealedOrRawData != "" {
			delta := map[string]any{
				"reasoning_details": []any{
					map[string]any{"type": "reasoning.encrypted", "data": ev.SealedOrRawData},
				},
			}
			if !e.sentRole {
				delta["role"] = "assistant"
				e.sentRole = true
			}
			return e.writeChunk([]any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}, nil)
		}
		return nil
	case StreamEventTextDelta:
		key := "content"
		if ev.Refusal {
			key = "refusal"
		}
		delta := map[string]any{key: ev.Text}
		if !e.sentRole {
			delta["role"] = "assistant"
			e.sentRole = true
		}
		return e.writeChunk([]any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}, nil)
	case StreamEventToolCallStart:
		if e.hasPrivateThinking {
			return ErrThinkingToolHistory
		}
		e.sawToolCalls = true
		name := ev.ToolName
		if ev.ToolNamespace != "" {
			name = FlattenNamespaceToolName(ev.ToolNamespace, ev.ToolName)
		}
		callID := ev.ToolCallID
		if callID == "" {
			callID = fmt.Sprintf("call_portico_%d", ev.Index)
		}
		tc := map[string]any{
			"index": ev.Index,
			"id":    callID,
			"type":  "function",
			"function": map[string]any{
				"name":      name,
				"arguments": ev.ArgumentsDelta,
			},
		}
		delta := map[string]any{"tool_calls": []any{tc}}
		if !e.sentRole {
			delta["role"] = "assistant"
			e.sentRole = true
		}
		return e.writeChunk([]any{map[string]any{"index": 0, "delta": delta, "finish_reason": nil}}, nil)
	case StreamEventToolCallDelta:
		tc := map[string]any{
			"index":    ev.Index,
			"function": map[string]any{"arguments": ev.ArgumentsDelta},
		}
		return e.writeChunk([]any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{tc}}, "finish_reason": nil}}, nil)
	case StreamEventTerminal:
		if e.hasPrivateThinking && (e.sawToolCalls || ev.StopReason == StopToolCalls) {
			return ErrThinkingToolHistory
		}
		finish := "stop"
		switch ev.StopReason {
		case StopMaxTokens, StopIncomplete:
			finish = "length"
		case StopToolCalls:
			finish = "tool_calls"
		case StopContentFilter:
			finish = "content_filter"
		}
		if err := e.writeChunk([]any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": finish}}, nil); err != nil {
			return err
		}
		if (e.state == nil || e.state.IncludeUsage) && len(e.latestUse) > 0 {
			if err := e.writeChunk([]any{}, pricingUsageToChatUsageMap(e.latestUse, e.reasoningTokens)); err != nil {
				return err
			}
		}
		e.sentDone = true
		_, err := io.WriteString(e.w, "data: [DONE]\n\n")
		if e.flusher != nil {
			e.flusher.Flush()
		}
		return err
	case StreamEventError:
		e.sentError = true
		if sameDialect && e.state != nil && !e.state.OmitFailureResponse && len(ev.RawFrame) > 0 {
			_, err := e.w.Write(ev.RawFrame)
			if e.flusher != nil {
				e.flusher.Flush()
			}
			return err
		}
		_, err := io.WriteString(e.w, chatStreamError)
		if e.flusher != nil {
			e.flusher.Flush()
		}
		return err
	}
	return nil
}

func (e *chatIRStreamEncoder) Close(upstreamErr error) error {
	if upstreamErr != nil && e.sentRole && !e.sentDone && !e.sentError {
		e.sentError = true
		if errors.Is(upstreamErr, ErrThinkingToolHistory) {
			failure, _ := json.Marshal(map[string]any{
				"error": map[string]string{
					"type":    "incompatible_tool_history",
					"message": ErrThinkingToolHistory.Error(),
				},
			})
			_, _ = fmt.Fprintf(e.w, "data: %s\n\n", failure)
		} else {
			_, _ = io.WriteString(e.w, chatStreamError)
		}
		if e.flusher != nil {
			e.flusher.Flush()
		}
	}
	return upstreamErr
}

// --- Chat Codec Helpers ---

func toFloat64Ptr(v any) (*float64, bool) {
	switch n := v.(type) {
	case float64:
		return &n, true
	case int:
		f := float64(n)
		return &f, true
	case int64:
		f := float64(n)
		return &f, true
	}
	return nil, false
}

func toInt64Ptr(v any) (*int64, bool) {
	switch n := v.(type) {
	case float64:
		i := int64(n)
		return &i, true
	case int:
		i := int64(n)
		return &i, true
	case int64:
		return &n, true
	}
	return nil, false
}

func stringValue(v any) string {
	s, _ := v.(string)
	return s
}

func decodeChatResponseFormat(raw any) (*IROutputContract, error) {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, responsesMessagesErr("invalid_request_error", "response_format", "response_format must be an object")
	}
	typ, _ := m["type"].(string)
	switch typ {
	case "text":
		return &IROutputContract{Kind: OutputText}, nil
	case "json_object":
		return &IROutputContract{Kind: OutputJSONObject}, nil
	case "json_schema":
		js, ok := m["json_schema"].(map[string]any)
		if !ok {
			return nil, responsesMessagesErr("invalid_request_error", "response_format.json_schema", "json_schema must be an object")
		}
		name, _ := js["name"].(string)
		desc, _ := js["description"].(string)
		schema, _ := js["schema"].(map[string]any)
		var strict *bool
		if st, ok := js["strict"].(bool); ok {
			strict = &st
		}
		return &IROutputContract{
			Kind:              OutputJSONSchema,
			SchemaName:        name,
			SchemaDescription: desc,
			Schema:            DeepCopyBody(schema),
			Strict:            strict,
		}, nil
	default:
		return nil, responsesMessagesErr("unsupported_feature", "response_format", fmt.Sprintf("unsupported response_format.type %q", typ))
	}
}

func decodeChatTools(raw any) ([]IRTool, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, responsesMessagesErr("invalid_request_error", "tools", "tools must be an array")
	}
	out := make([]IRTool, 0, len(arr))
	for _, entry := range arr {
		tm, ok := entry.(map[string]any)
		if !ok {
			return nil, responsesMessagesErr("invalid_request_error", "tools", "tool entry must be an object")
		}
		kind, _ := tm["type"].(string)
		if kind != "function" {
			out = append(out, IRTool{
				Kind: ToolKindCustom,
				Name: kind,
				Ext: DialectExt{
					Origin:     ProtocolChat,
					SafeFields: DeepCopyBody(tm),
					StrictFields: []IRStrictField{{
						Name:    "tools",
						Feature: "non-function tools",
						Code:    "unsupported_feature",
					}},
				},
			})
			continue
		}
		fn, ok := tm["function"].(map[string]any)
		if !ok {
			return nil, responsesMessagesErr("invalid_request_error", "tools.function", "function definition must be an object")
		}
		name, _ := fn["name"].(string)
		desc, _ := fn["description"].(string)
		params, _ := fn["parameters"].(map[string]any)
		var strict *bool
		if st, ok := fn["strict"].(bool); ok {
			strict = &st
		}
		out = append(out, IRTool{
			Kind:        ToolKindFunction,
			Name:        name,
			Description: desc,
			Parameters:  DeepCopyBody(params),
			Strict:      strict,
			Ext:         DialectExt{Origin: ProtocolChat, SafeFields: DeepCopyBody(tm)},
		})
	}
	return out, nil
}

func decodeChatToolChoice(raw any) (*IRToolChoice, error) {
	switch v := raw.(type) {
	case string:
		switch v {
		case "none", "auto", "required":
			return &IRToolChoice{Mode: v}, nil
		default:
			return nil, responsesMessagesErr("invalid_request_error", "tool_choice", "unsupported tool_choice "+v)
		}
	case map[string]any:
		if v["type"] == "function" {
			fn, _ := v["function"].(map[string]any)
			name, _ := fn["name"].(string)
			return &IRToolChoice{Mode: "tool", Name: name}, nil
		}
		return nil, responsesMessagesErr("unsupported_feature", "tool_choice", "unsupported Chat tool_choice object")
	default:
		return nil, responsesMessagesErr("invalid_request_error", "tool_choice", "invalid tool_choice")
	}
}

func decodeChatContentParts(raw any, isAssistant bool) ([]IRPart, []string, error) {
	switch v := raw.(type) {
	case nil:
		return nil, nil, nil
	case string:
		if v == "" && isAssistant {
			return nil, nil, nil
		}
		return []IRPart{{Kind: PartText, Text: v}}, nil, nil
	case []any:
		var parts []IRPart
		var s7 []string
		for _, elem := range v {
			blk, ok := elem.(map[string]any)
			if !ok {
				return nil, nil, NewTranslationError("content block must be an object")
			}
			if IsClip(blk) {
				parts = append(parts, clipPart(blk, ProtocolChat))
				continue
			}
			if blk["file_id"] != nil {
				s7 = append(s7, "file_id")
			}
			var cache *IRCacheHint
			if ccMap, hasCC := blk["cache_control"].(map[string]any); hasCC {
				cache = &IRCacheHint{
					Type:  stringValue(ccMap["type"]),
					TTL:   stringValue(ccMap["ttl"]),
					Scope: stringValue(ccMap["scope"]),
				}
			}
			switch blk["type"] {
			case "text":
				txt, okTxt := blk["text"].(string)
				if !okTxt {
					return nil, nil, NewTranslationError("text block requires text")
				}
				parts = append(parts, IRPart{Kind: PartText, Text: txt, Cache: cache})
			case "refusal":
				txt, _ := blk["refusal"].(string)
				parts = append(parts, IRPart{Kind: PartText, Text: txt, Refusal: true, Cache: cache})
			case "image_url":
				iu, _ := blk["image_url"].(map[string]any)
				if iu["file_id"] != nil {
					s7 = append(s7, "image_url.file_id")
				}
				u, _ := iu["url"].(string)
				detail, _ := iu["detail"].(string)
				media := decodeImageURL(u, ProtocolChat)
				media.Detail, media.Cache = detail, cache
				parts = append(parts, media)
			case "input_audio":
				ia, _ := blk["input_audio"].(map[string]any)
				if ia["id"] != nil || ia["file_id"] != nil {
					s7 = append(s7, "input_audio.id")
				}
				data, _ := ia["data"].(string)
				format, _ := ia["format"].(string)
				mime := "audio/wav"
				if format != "" {
					mime = "audio/" + format
				}
				parts = append(parts, IRPart{
					Kind:       PartMedia,
					Modality:   ModalityAudio,
					SourceKind: MediaSourceBase64,
					MIMEType:   mime,
					Data:       data,
					Cache:      cache,
					Ext: DialectExt{
						Origin:     ProtocolChat,
						SafeFields: map[string]any{"audio_format": format},
					},
				})
			case "file":
				f, _ := blk["file"].(map[string]any)
				if f["file_id"] != nil {
					s7 = append(s7, "file.file_id")
				}
				media := decodeInlineFile(f, ProtocolChat)
				media.Cache = cache
				parts = append(parts, media)
			default:
				if f, ok := blk["file"].(map[string]any); ok && f["file_id"] != nil {
					s7 = append(s7, "file.file_id")
				}
				parts = append(parts, IRPart{
					Kind:     PartMedia,
					Modality: ModalityDocument,
					Cache:    cache,
					Ext:      DialectExt{Origin: ProtocolChat, SafeFields: DeepCopyBody(blk)},
				})
			}
		}
		return parts, s7, nil
	default:
		return nil, nil, NewTranslationError("unsupported Chat message content type")
	}
}

func extractChatAssistantExtras(msg map[string]any) map[string]any {
	skip := []string{"role", "content", "refusal", "tool_calls", "reasoning_details"}
	// Only the empty placeholder needs a native copy. The IR holds actual reasoning.
	if msg["reasoning_content"] != "" {
		skip = append(skip, "reasoning_content")
	}
	return extractChatMessageExtras(msg, skip...)
}

func extractChatMessageExtras(msg map[string]any, skipKeys ...string) map[string]any {
	var out map[string]any
	for k, v := range msg {
		if slices.Contains(skipKeys, k) {
			continue
		}
		if out == nil {
			out = map[string]any{}
		}
		out[k] = DeepCopyBodyValue(v)
	}
	return out
}

func mergeChatMessageExtras(dst, extras map[string]any) {
	for k, v := range extras {
		if _, exists := dst[k]; !exists {
			dst[k] = DeepCopyBodyValue(v)
		}
	}
}

// DeepCopyBodyValue 递归深拷贝任意 JSON 值（对象或切片）。
func DeepCopyBodyValue(v any) any {
	return deepCopyValue(v)
}

func hasNonTextPart(parts []IRPart) bool {
	for _, p := range parts {
		if p.Kind != PartText {
			return true
		}
	}
	return false
}

func collectIRCustomToolNames(tools []IRTool) map[string]bool {
	var out map[string]bool
	for _, t := range tools {
		switch t.Kind {
		case ToolKindCustom:
			if out == nil {
				out = map[string]bool{}
			}
			out[t.Name] = true
		case ToolKindNamespace:
			for k, v := range collectIRCustomToolNames(t.Nested) {
				if out == nil {
					out = map[string]bool{}
				}
				out[k] = v
			}
		}
	}
	return out
}

func encodeIRToolsToChat(tools []IRTool, origin Protocol, nsCodec *NamespaceToolCodec) ([]any, []string, error) {
	var out []any
	var warns []string
	for _, t := range tools {
		if origin == ProtocolChat && t.Ext.Origin == ProtocolChat && t.Kind != ToolKindFunction && t.Ext.SafeFields != nil {
			out = append(out, DeepCopyBody(t.Ext.SafeFields))
			continue
		}
		if _, err := ArbitrateDialectExt(t.Ext, ProtocolChat); err != nil {
			return nil, nil, err
		}
		if t.Cache != nil {
			warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
		}
		switch t.Kind {
		case ToolKindFunction:
			name := t.Name
			if t.Namespace != "" && nsCodec != nil {
				var err error
				name, _, err = registerIRNamespaceTool(nsCodec, t.Namespace, "", t.Name, t.Description)
				if err != nil {
					return nil, nil, err
				}
			}
			compiled, scWarns := CompileToolSchema(t.Parameters, "openai-chat")
			for _, sw := range scWarns {
				warns = appendUniqueWarning(warns, sw)
			}
			fn := map[string]any{
				"name":       name,
				"parameters": compiled,
			}
			if t.Description != "" {
				fn["description"] = t.Description
			}
			if t.Strict != nil {
				fn["strict"] = *t.Strict
			}
			out = append(out, map[string]any{"type": "function", "function": fn})
		case ToolKindCustom:
			desc := strings.TrimSpace(t.Description + "\nPass the complete raw text as the input field.")
			fn := map[string]any{
				"name":        t.Name,
				"description": desc,
				"parameters":  DeepCopyBody(customInputSchema),
			}
			out = append(out, map[string]any{"type": "function", "function": fn})
		case ToolKindNamespace:
			for _, nested := range t.Nested {
				flatName, flatDesc, err := registerIRNamespaceTool(nsCodec, t.Name, t.Description, nested.Name, nested.Description)
				if err != nil {
					return nil, nil, err
				}
				compiled, scWarns := CompileToolSchema(nested.Parameters, "openai-chat")
				for _, sw := range scWarns {
					warns = appendUniqueWarning(warns, sw)
				}
				fn := map[string]any{"name": flatName, "parameters": compiled}
				if flatDesc != "" {
					fn["description"] = flatDesc
				}
				out = append(out, map[string]any{"type": "function", "function": fn})
			}
		case ToolKindWebSearch:
			if origin != ProtocolResponses {
				return nil, nil, CannotTranslateError("server tool "+firstNonEmpty(t.Name, "web_search"), ProtocolChat)
			}
		default:
			return nil, nil, fmt.Errorf("%w: tool kind %q cannot be represented on OpenAI Chat Completions", ErrRequestTranslation, t.Kind)
		}
	}
	return out, warns, nil
}

func encodeIRToolChoiceToChat(tc *IRToolChoice, _ *NamespaceToolCodec) (any, error) {
	switch tc.Mode {
	case "", "auto":
		if tc.Mode == "" {
			return nil, nil
		}
		return "auto", nil
	case "none", "required":
		return tc.Mode, nil
	case "tool":
		name := tc.Name
		if tc.Namespace != "" {
			name = FlattenNamespaceToolName(tc.Namespace, tc.Name)
		}
		return map[string]any{
			"type":     "function",
			"function": map[string]any{"name": name},
		}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported tool_choice mode %q on OpenAI Chat Completions", ErrRequestTranslation, tc.Mode)
	}
}

func encodeIRUserPartsToChat(parts []IRPart, origin Protocol) (any, []string, error) {
	var warns []string
	onlyText := true
	hasSameOriginCache := false
	for _, p := range parts {
		if p.Cache != nil {
			if origin == ProtocolChat {
				hasSameOriginCache = true
			} else {
				warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
			}
		}
		if len(p.Citations) > 0 && origin != ProtocolChat {
			return nil, nil, CannotTranslateError("text.citations", ProtocolChat)
		}
		if p.Kind != PartText {
			onlyText = false
		}
	}
	if onlyText && !hasSameOriginCache {
		if len(parts) == 0 {
			return "", warns, nil
		}
		if len(parts) == 1 {
			return parts[0].Text, warns, nil
		}
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Text)
		}
		return b.String(), warns, nil
	}
	arr := make([]any, 0, len(parts))
	for _, p := range parts {
		attachCache := func(m map[string]any) map[string]any {
			if origin == ProtocolChat && p.Cache != nil {
				cc := map[string]any{"type": p.Cache.Type}
				if p.Cache.TTL != "" {
					cc["ttl"] = p.Cache.TTL
				}
				if p.Cache.Scope != "" {
					cc["scope"] = p.Cache.Scope
				}
				m["cache_control"] = cc
			}
			return m
		}
		switch p.Kind {
		case PartText:
			arr = append(arr, attachCache(map[string]any{"type": "text", "text": p.Text}))
		case PartMedia:
			switch p.fileBlockModality(ProtocolChat) {
			case ModalityImage:
				imgURL := p.URL
				if p.SourceKind == MediaSourceBase64 {
					if !validImageMediaType(p.MIMEType) || strings.TrimSpace(p.Data) == "" || strings.ContainsAny(p.Data, " \t\r\n") {
						return nil, nil, CannotTranslateError("invalid image source", ProtocolChat)
					}
					imgURL = p.dataURL(ProtocolChat)
				} else if origin != ProtocolChat && !validHTTPImageURL(imgURL) {
					return nil, nil, CannotTranslateError("invalid image source", ProtocolChat)
				}
				iu := map[string]any{"url": imgURL}
				if p.Detail != "" {
					iu["detail"] = p.Detail
				}
				arr = append(arr, attachCache(map[string]any{"type": "image_url", "image_url": iu}))
			case ModalityVideo:
				if origin != ProtocolChat {
					return nil, nil, CannotTranslateError("video content", ProtocolChat)
				}
				arr = append(arr, DeepCopyBody(p.Clip))
			case ModalityAudio:
				if origin != ProtocolChat {
					return nil, nil, CannotTranslateError("audio content", ProtocolChat)
				}
				format, _ := p.Ext.SafeFields["audio_format"].(string)
				if format == "" {
					format = strings.TrimPrefix(p.MIMEType, "audio/")
				}
				ia := map[string]any{"data": p.Data}
				if format != "" {
					ia["format"] = format
				}
				arr = append(arr, attachCache(map[string]any{"type": "input_audio", "input_audio": ia}))
			case ModalityDocument:
				if origin != ProtocolChat {
					return nil, nil, CannotTranslateError("document content", ProtocolChat)
				}
				if p.Ext.SafeFields != nil && p.Ext.SafeFields["type"] != nil {
					arr = append(arr, attachCache(DeepCopyBody(p.Ext.SafeFields)))
					continue
				}
				arr = append(arr, attachCache(map[string]any{"type": "file", "file": encodeInlineFile(p)}))
			default:
				return nil, nil, CannotTranslateError(string(p.Modality)+" content", ProtocolChat)
			}
		default:
			return nil, nil, NewTranslationError(fmt.Sprintf("unsupported user part %q on OpenAI Chat Completions", p.Kind))
		}
	}
	return arr, warns, nil
}

func pricingUsageToChatUsageMap(u pricing.Usage, reasoningTokens ...*float64) map[string]any {
	if len(u) == 0 {
		return nil
	}
	in, hasIn := u["input_tokens"]
	cached, hasCached := u["cache_read_tokens"]
	written, hasWritten := u["cache_write_tokens"]
	out, hasOut := u["output_tokens"]

	res := map[string]any{}
	promptTotal := in + cached + written
	if hasIn || hasCached || hasWritten {
		res["prompt_tokens"] = promptTotal
		if hasCached || hasWritten {
			details := map[string]any{}
			if hasCached {
				details["cached_tokens"] = cached
			}
			if hasWritten {
				details["cache_write_tokens"] = written
			}
			res["prompt_tokens_details"] = details
		}
	}
	if hasOut {
		res["completion_tokens"] = out
		if len(reasoningTokens) > 0 && reasoningTokens[0] != nil && validCount(reasoningTokens[0]) {
			res["completion_tokens_details"] = map[string]any{"reasoning_tokens": *reasoningTokens[0]}
		}
	}
	if (hasIn || hasCached || hasWritten) && hasOut {
		res["total_tokens"] = promptTotal + out
	}
	if len(res) == 0 {
		return nil
	}
	return res
}

func registerIRNamespaceTool(c *NamespaceToolCodec, ns, nsDesc, name, fnDesc string) (string, string, error) {
	flatName := FlattenNamespaceToolName(ns, name)
	if c != nil && ns != "" && name != "" {
		c.flatToOrigin[flatName] = NamespaceToolOrigin{Namespace: ns, Name: name}
	}
	if len(nsDesc) > MaxNamespaceToolsDescriptionBytes {
		return "", "", &NamespaceToolsTooLargeError{CopiedBytes: len(nsDesc), LimitBytes: MaxNamespaceToolsDescriptionBytes}
	}
	combined := fnDesc
	if nsDesc != "" && fnDesc != "" {
		combined = nsDesc + "\n" + fnDesc
	} else if nsDesc != "" {
		combined = nsDesc
	}
	return flatName, combined, nil
}

// messagesReasoningToChatEffort maps Anthropic thinking and output_config.effort
// onto Chat reasoning_effort with the same rules the Responses encoder uses.
func messagesReasoningToChatEffort(r *IRReasoningConfig) string {
	switch {
	case r == nil || r.Mode == "disabled":
		return ""
	case r.Effort != "":
		return r.Effort
	case r.BudgetTokens != nil && *r.BudgetTokens > 0:
		return irBudgetToResponsesEffort(*r.BudgetTokens)
	case r.Mode == "enabled" || r.Mode == "adaptive":
		return "medium"
	}
	return ""
}
