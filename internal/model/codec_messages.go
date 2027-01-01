package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/pricing"
)

type messagesProtocolCodec struct{}

func init() {
	RegisterProtocolCodec(messagesProtocolCodec{})
}

func (messagesProtocolCodec) Protocol() Protocol { return ProtocolMessages }

func (c messagesProtocolCodec) DecodeRequest(body map[string]any, headers http.Header) (*CanonicalRequest, error) {
	return c.DecodeRequestWithOptions(body, headers, IRDecodeOptions{})
}

func (messagesProtocolCodec) DecodeRequestWithOptions(body map[string]any, headers http.Header, opts IRDecodeOptions) (*CanonicalRequest, error) {
	if body == nil {
		return nil, NewTranslationError("request body is required")
	}
	ir := &CanonicalRequest{
		OriginProtocol:     ProtocolMessages,
		IncludeStreamUsage: true,
		Ext: DialectExt{
			Origin:       ProtocolMessages,
			OriginVendor: opts.OriginVendor,
			Headers:      map[string]string{},
			SafeFields:   map[string]any{},
			VendorFields: map[string]any{},
		},
	}

	if headers != nil {
		if ver := strings.TrimSpace(headers.Get("anthropic-version")); ver != "" {
			ir.Ext.Headers["anthropic-version"] = ver
		}
		if beta := strings.TrimSpace(headers.Get("anthropic-beta")); beta != "" {
			// The header only opts into Anthropic betas. Body fields a beta enables are
			// arbitrated on their own, so another protocol drops the header with a warning.
			ir.Ext.Headers["anthropic-beta"] = beta
			ir.Ext.CosmeticWarnings = appendUniqueWarning(ir.Ext.CosmeticWarnings, WarnAutoStrippedVendorParamPrefix+"anthropic-beta")
		}
	}

	ir.PublicModel, _ = body["model"].(string)
	if s, ok := body["stream"].(bool); ok {
		ir.Stream = s
	} else if body["stream"] != nil {
		return nil, NewTranslationError("stream must be a boolean")
	}

	for key, val := range body {
		if val == nil {
			continue
		}
		switch key {
		case "model", "system", "messages", "tools", "tool_choice", "stream",
			"max_tokens", "temperature", "top_p", "stop_sequences", "metadata",
			"thinking", "cache_control", "output_config":
		case "context_management":
			// Server-side context editing only trims history; another protocol sends the full history.
			ir.Ext.SafeFields[key] = val
			ir.Ext.CosmeticWarnings = appendUniqueWarning(ir.Ext.CosmeticWarnings, WarnAutoStrippedVendorParamPrefix+key)
		case "mcp_servers":
			ir.HasHostedTools = true
			ir.Ext.SafeFields[key] = val
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    "mcp_servers",
				Feature: "mcp_servers",
				Code:    "unsupported_feature",
			})
		case "top_k":
			tk, err := parsePositiveInt(val)
			if err != nil {
				return nil, NewTranslationError("top_k " + err.Error())
			}
			ir.Sampling.TopK = &tk
			ir.Ext.SafeFields["top_k"] = tk
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    "top_k",
				Feature: "top_k",
				Code:    "unsupported_feature",
			})
		default:
			ir.Ext.SafeFields[key] = val
			if slices.Contains(opts.VendorOnlyParams, key) {
				ir.Ext.VendorFields[key] = val
			} else {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    key,
					Feature: key,
					Code:    "unsupported_feature",
				})
			}
		}
	}

	if rawCC, hasCC := body["cache_control"]; hasCC && rawCC != nil {
		ccHint, ccErr := decodeAnthropicCacheControl(rawCC, "")
		if ccErr != nil {
			return nil, ccErr
		}
		ir.TopCache = ccHint
		ir.Ext.CosmeticWarnings = appendUniqueWarning(ir.Ext.CosmeticWarnings, WarnStrippedUnsupportedCacheControl)
	}

	if rawMax := body["max_tokens"]; rawMax != nil {
		lim, err := parsePositiveInt(rawMax)
		if err != nil {
			return nil, NewTranslationError("max_tokens " + err.Error())
		}
		ir.Sampling.MaxOutputTokens = &lim
	}
	if t, ok := toFloat64Ptr(body["temperature"]); ok {
		ir.Sampling.Temperature = t
	}
	if p, ok := toFloat64Ptr(body["top_p"]); ok {
		ir.Sampling.TopP = p
	}
	if rawStops := body["stop_sequences"]; rawStops != nil {
		switch sv := rawStops.(type) {
		case []any:
			for _, item := range sv {
				s, ok := item.(string)
				if !ok {
					return nil, NewTranslationError("stop_sequences must be an array of strings")
				}
				ir.Sampling.StopSequences = append(ir.Sampling.StopSequences, s)
			}
		case []string:
			ir.Sampling.StopSequences = slices.Clone(sv)
		default:
			return nil, NewTranslationError("stop_sequences must be an array of strings")
		}
	}

	if rawMeta := body["metadata"]; rawMeta != nil {
		meta, ok := rawMeta.(map[string]any)
		if !ok {
			return nil, NewTranslationError("metadata must be an object")
		}
		ir.Ext.SafeFields["raw_metadata"] = DeepCopyBody(meta)
		ir.Metadata = map[string]string{}
		for mk, mv := range meta {
			if mv == nil {
				continue
			}
			if mk == "user_id" {
				uid, isStr := mv.(string)
				if !isStr {
					return nil, NewTranslationError("metadata.user_id must be a string")
				}
				ir.User = upstreamUserID(uid)
				ir.Metadata[mk] = ir.User
			} else if ms, isStr := mv.(string); isStr {
				ir.Metadata[mk] = ms
			} else {
				ir.Metadata[mk] = fmt.Sprint(mv)
			}
		}
	}

	if rawThink := body["thinking"]; rawThink != nil {
		thinkMap, ok := rawThink.(map[string]any)
		if !ok {
			return nil, NewTranslationError("thinking must be an object")
		}
		tType, _ := thinkMap["type"].(string)
		rc := &IRReasoningConfig{Mode: tType}
		switch tType {
		case "disabled", "adaptive":
		case "enabled":
			if rawB, hasB := thinkMap["budget_tokens"]; hasB && rawB != nil {
				bVal, bErr := parsePositiveInt(rawB)
				if bErr != nil {
					return nil, NewTranslationError("thinking.budget_tokens " + bErr.Error())
				}
				rc.BudgetTokens = &bVal
			}
		default:
			return nil, NewTranslationError("unsupported thinking.type " + tType)
		}
		ir.Sampling.Reasoning = rc
		ir.Ext.SafeFields["raw_thinking"] = DeepCopyBody(thinkMap)
	}

	if rawOC := body["output_config"]; rawOC != nil {
		if err := decodeMessagesOutputConfig(ir, rawOC); err != nil {
			return nil, err
		}
	}

	if rawSys := body["system"]; rawSys != nil {
		sysParts, s7Refs, sysWasStr, sysErr := decodeMessagesSystem(rawSys)
		if sysErr != nil {
			return nil, sysErr
		}
		ir.System = sysParts
		ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
		ir.Ext.SafeFields["_system_was_string"] = sysWasStr
	}

	if rawTools := body["tools"]; rawTools != nil {
		tools, hosted, tErr := decodeMessagesTools(rawTools)
		if tErr != nil {
			return nil, tErr
		}
		ir.Tools = tools
		if hosted {
			ir.HasHostedTools = true
		}
	}

	if rawChoice := body["tool_choice"]; rawChoice != nil {
		tc, tcErr := decodeMessagesToolChoice(rawChoice)
		if tcErr != nil {
			return nil, tcErr
		}
		ir.ToolChoice = tc
	}

	rawMsgs, ok := body["messages"].([]any)
	if !ok || len(rawMsgs) == 0 {
		if body["messages"] != nil && !ok {
			return nil, NewTranslationError("messages must be an array")
		}
		return nil, NewTranslationError("messages must contain at least one user or assistant turn")
	}

	for _, rawTurn := range rawMsgs {
		turnMap, ok := rawTurn.(map[string]any)
		if !ok {
			return nil, NewTranslationError("each message turn must be an object")
		}
		for mk, mv := range turnMap {
			if mv != nil && mk != "role" && mk != "content" {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "message." + mk,
					Feature: "message." + mk,
					Code:    "unsupported_feature",
				})
			}
		}
		roleStr, _ := turnMap["role"].(string)
		if roleStr == "system" {
			// A system turn joins the system prompt, as late Chat system messages do.
			sysParts, s7Refs, _, sysErr := decodeMessagesSystem(turnMap["content"])
			if sysErr != nil {
				return nil, sysErr
			}
			ir.System = append(ir.System, sysParts...)
			ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
			continue
		}
		if roleStr != "user" && roleStr != "assistant" {
			return nil, NewTranslationError("message role must be user or assistant")
		}
		turns, s7Refs, decErr := decodeMessagesTurn(roleStr, turnMap)
		if decErr != nil {
			return nil, decErr
		}
		ir.ProhibitedStateRefs = append(ir.ProhibitedStateRefs, s7Refs...)
		ir.Turns = append(ir.Turns, turns...)
	}

	return ir, nil
}

func decodeAnthropicCacheControl(raw any, scope string) (*IRCacheHint, error) {
	cc, ok := raw.(map[string]any)
	if !ok {
		return nil, NewTranslationError(scope + "cache_control must be an object")
	}
	for k, v := range cc {
		if v != nil && k != "type" && k != "ttl" && k != "scope" {
			return nil, CannotTranslateError(scope+"cache_control."+k, ProtocolChat)
		}
	}
	kind, _ := cc["type"].(string)
	if kind == "" {
		return nil, NewTranslationError(scope + "cache_control requires type")
	}
	if kind != "ephemeral" {
		return nil, CannotTranslateError(scope+"cache_control.type", ProtocolChat)
	}
	var ttl, ccScope string
	if rawTTL := cc["ttl"]; rawTTL != nil {
		s, isStr := rawTTL.(string)
		if !isStr {
			return nil, NewTranslationError(scope + "cache_control.ttl must be a string")
		}
		ttl = s
	}
	if rawScope := cc["scope"]; rawScope != nil {
		s, isStr := rawScope.(string)
		if !isStr {
			return nil, NewTranslationError(scope + "cache_control.scope must be a string")
		}
		ccScope = s
	}
	return &IRCacheHint{Type: kind, TTL: ttl, Scope: ccScope}, nil
}

func extractMessagesAttachmentS7(blk map[string]any) []string {
	var refs []string
	for _, field := range []string{"source", "file", "image_url"} {
		if att, ok := blk[field].(map[string]any); ok {
			if att["file_id"] != nil || (field == "source" && att["type"] == "file") {
				refs = append(refs, field+".file_id")
			}
		}
	}
	if blk["file_id"] != nil {
		refs = append(refs, "file_id")
	}
	return refs
}

func decodeMessagesSystem(raw any) ([]IRPart, []string, bool, error) {
	if s, ok := raw.(string); ok {
		if s == "" {
			return nil, nil, true, nil
		}
		return []IRPart{{Kind: PartText, Text: s}}, nil, true, nil
	}
	arr, ok := raw.([]any)
	if !ok {
		return nil, nil, false, NewTranslationError("expected text or a content block array")
	}
	var parts []IRPart
	var s7 []string
	for _, item := range arr {
		blk, ok := item.(map[string]any)
		if !ok {
			return nil, nil, false, NewTranslationError("system block must be an object")
		}
		s7 = append(s7, extractMessagesAttachmentS7(blk)...)
		p, subS7, err := decodeMessagesBlock(blk, "system")
		if err != nil {
			return nil, nil, false, err
		}
		s7 = append(s7, subS7...)
		parts = append(parts, p)
	}
	return parts, s7, false, nil
}

func decodeMessagesTurn(roleStr string, turnMap map[string]any) ([]IRTurn, []string, error) {
	irRole := RoleUser
	if roleStr == "assistant" {
		irRole = RoleAssistant
	}
	rawContent := turnMap["content"]
	if s, ok := rawContent.(string); ok {
		return []IRTurn{{
			Role:  irRole,
			Parts: []IRPart{{Kind: PartText, Text: s}},
			Ext:   DialectExt{Origin: ProtocolMessages, SafeFields: map[string]any{"_content_was_string": true}},
		}}, nil, nil
	}
	blocks, ok := rawContent.([]any)
	if !ok || len(blocks) == 0 {
		return nil, nil, NewTranslationError("empty message content")
	}

	var s7 []string
	if roleStr == "assistant" {
		var parts []IRPart
		for _, item := range blocks {
			blk, isMap := item.(map[string]any)
			if !isMap {
				return nil, nil, NewTranslationError("content block must be an object")
			}
			s7 = append(s7, extractMessagesAttachmentS7(blk)...)
			p, subS7, err := decodeMessagesBlock(blk, roleStr)
			if err != nil {
				return nil, nil, err
			}
			s7 = append(s7, subS7...)
			parts = append(parts, p)
		}
		return []IRTurn{{
			Role:  RoleAssistant,
			Parts: parts,
			Ext:   DialectExt{Origin: ProtocolMessages},
		}}, s7, nil
	}

	// user turn：可能混合 tool_result 与普通文本/图像块。
	// 在 IR 中将前置 tool_result 拆分为 RoleTool、后续内容拆分为 RoleUser；
	// 同时记录 _merge_with_prev_user 标记以便同协议编码回 Anthropic Messages 时无损合并回单条 user 消息。
	var outTurns []IRTurn
	var toolParts []IRPart
	var userParts []IRPart
	sawNonToolResult := false
	for _, item := range blocks {
		blk, isMap := item.(map[string]any)
		if !isMap {
			return nil, nil, NewTranslationError("content block must be an object")
		}
		s7 = append(s7, extractMessagesAttachmentS7(blk)...)
		p, subS7, err := decodeMessagesBlock(blk, roleStr)
		if err != nil {
			return nil, nil, err
		}
		s7 = append(s7, subS7...)
		if p.Kind == PartToolResult {
			if sawNonToolResult {
				return nil, nil, NewTranslationError("user tool_result must precede text and include tool_use_id")
			}
			toolParts = append(toolParts, p)
		} else {
			sawNonToolResult = true
			userParts = append(userParts, p)
		}
	}
	if len(toolParts) > 0 {
		outTurns = append(outTurns, IRTurn{
			Role:  RoleTool,
			Parts: toolParts,
			Ext:   DialectExt{Origin: ProtocolMessages},
		})
	}
	if len(userParts) > 0 {
		outTurns = append(outTurns, IRTurn{
			Role:  RoleUser,
			Parts: userParts,
			Ext:   DialectExt{Origin: ProtocolMessages},
		})
	}
	if len(outTurns) == 0 {
		return nil, nil, NewTranslationError("empty message content")
	}
	return outTurns, s7, nil
}

func decodeMessagesBlock(blk map[string]any, roleStr string) (IRPart, []string, error) {
	bType, _ := blk["type"].(string)
	if bType == "" {
		return IRPart{}, nil, NewTranslationError("content block requires a type")
	}
	var cache *IRCacheHint
	if rawCC := blk["cache_control"]; rawCC != nil {
		var err error
		cache, err = decodeAnthropicCacheControl(rawCC, bType+".")
		if err != nil {
			return IRPart{}, nil, err
		}
	}

	if IsClip(blk) {
		return clipPart(blk, ProtocolMessages), nil, nil
	}

	switch bType {
	case "text":
		var citations []IRCitation
		for k, v := range blk {
			if v == nil || k == "type" || k == "text" || k == "cache_control" {
				continue
			}
			if k == "citations" {
				if arr, ok := v.([]any); ok && len(arr) > 0 {
					for _, rawC := range arr {
						cm, _ := rawC.(map[string]any)
						citations = append(citations, IRCitation{RawDialect: DeepCopyBody(cm)})
					}
				} else {
					citations = append(citations, IRCitation{Kind: "raw"})
				}
				continue
			}
			return IRPart{}, nil, CannotTranslateError("text."+k, ProtocolChat)
		}
		txt, ok := blk["text"].(string)
		if !ok {
			return IRPart{}, nil, NewTranslationError("text block requires text")
		}
		return IRPart{
			Kind:      PartText,
			Text:      txt,
			Citations: citations,
			Cache:     cache,
			Ext:       DialectExt{Origin: ProtocolMessages, SafeFields: stripResponsesTurnPayloadKeys(blk, "text")},
		}, nil, nil

	case "image":
		for k, v := range blk {
			if v != nil && k != "type" && k != "source" && k != "cache_control" {
				return IRPart{}, nil, CannotTranslateError("image."+k, ProtocolChat)
			}
		}
		src, ok := blk["source"].(map[string]any)
		if !ok || src == nil {
			return IRPart{}, nil, CannotTranslateError("invalid image source", ProtocolChat)
		}
		switch src["type"] {
		case "base64":
			for k, v := range src {
				if v != nil && k != "type" && k != "media_type" && k != "data" {
					return IRPart{}, nil, CannotTranslateError("image.source."+k, ProtocolChat)
				}
			}
			mime, _ := src["media_type"].(string)
			data, _ := src["data"].(string)
			if !validImageMediaType(mime) || strings.TrimSpace(data) == "" || strings.ContainsAny(data, " \t\r\n") {
				return IRPart{}, nil, CannotTranslateError("invalid image source", ProtocolChat)
			}
			return IRPart{
				Kind:       PartMedia,
				Modality:   ModalityImage,
				SourceKind: MediaSourceBase64,
				MIMEType:   mime,
				Data:       data,
				Cache:      cache,
			}, nil, nil
		case "url":
			for k, v := range src {
				if v != nil && k != "type" && k != "url" {
					return IRPart{}, nil, CannotTranslateError("image.source."+k, ProtocolChat)
				}
			}
			rawURL, _ := src["url"].(string)
			if !validHTTPImageURL(rawURL) {
				return IRPart{}, nil, CannotTranslateError("invalid image source", ProtocolChat)
			}
			return IRPart{
				Kind:       PartMedia,
				Modality:   ModalityImage,
				SourceKind: MediaSourceURL,
				URL:        rawURL,
				Cache:      cache,
			}, nil, nil
		case "file":
			return IRPart{Kind: PartMedia, Modality: ModalityImage}, []string{"image.source.file"}, nil
		default:
			return IRPart{}, nil, CannotTranslateError("invalid image source", ProtocolChat)
		}

	case "document":
		src, _ := blk["source"].(map[string]any)
		var subParts []IRPart
		var s7 []string
		srcKind := MediaSourceBase64
		var mime, data, docURL string
		if src != nil {
			switch src["type"] {
			case "file":
				s7 = append(s7, "document.source.file")
			case "base64":
				mime, _ = src["media_type"].(string)
				data, _ = src["data"].(string)
			case "text":
				srcKind = MediaSourceText
				mime, _ = src["media_type"].(string)
				data, _ = src["data"].(string)
			case "url":
				srcKind = MediaSourceURL
				docURL, _ = src["url"].(string)
			case "content":
				srcKind = MediaSourceContent
				if cStr, isStr := src["content"].(string); isStr {
					subParts = append(subParts, IRPart{Kind: PartText, Text: cStr})
				} else if cArr, isArr := src["content"].([]any); isArr {
					for _, subRaw := range cArr {
						subBlk, isMap := subRaw.(map[string]any)
						if !isMap {
							continue
						}
						s7 = append(s7, extractMessagesAttachmentS7(subBlk)...)
						sp, subS7, sErr := decodeMessagesBlock(subBlk, roleStr)
						if sErr != nil {
							return IRPart{}, nil, sErr
						}
						s7 = append(s7, subS7...)
						subParts = append(subParts, sp)
					}
				}
			}
		}
		title, _ := blk["title"].(string)
		ctxText, _ := blk["context"].(string)
		return IRPart{
			Kind:       PartMedia,
			Modality:   ModalityDocument,
			SourceKind: srcKind,
			MIMEType:   mime,
			Data:       data,
			URL:        docURL,
			Title:      title,
			Context:    ctxText,
			SubParts:   subParts,
			Cache:      cache,
			Ext: DialectExt{
				Origin:     ProtocolMessages,
				SafeFields: stripResponsesTurnPayloadKeys(blk, "source", "title", "context"),
				StrictFields: []IRStrictField{{
					Name:    "document",
					Feature: "document content",
					Code:    "unsupported_feature",
				}},
			},
		}, s7, nil

	case "thinking":
		if roleStr != "assistant" {
			return IRPart{}, nil, CannotTranslateError("thinking content", ProtocolChat)
		}
		for k, v := range blk {
			if v != nil && k != "type" && k != "thinking" && k != "signature" && k != "cache_control" {
				return IRPart{}, nil, CannotTranslateError("thinking."+k, ProtocolChat)
			}
		}
		thinkTxt, _ := blk["thinking"].(string)
		sig, _ := blk["signature"].(string)
		if sig == "" {
			sig = "raw_bound_missing_sig"
		}
		return IRPart{
			Kind:            PartReasoning,
			Thinking:        thinkTxt,
			CarrierKind:     ReasoningKindAnthropicThinking,
			SealedOrRawData: sig,
			Cache:           cache,
		}, nil, nil

	case "redacted_thinking":
		if roleStr != "assistant" {
			return IRPart{}, nil, CannotTranslateError("redacted_thinking content", ProtocolChat)
		}
		for k, v := range blk {
			if v != nil && k != "type" && k != "data" && k != "cache_control" {
				return IRPart{}, nil, CannotTranslateError("redacted_thinking."+k, ProtocolChat)
			}
		}
		data, _ := blk["data"].(string)
		if data == "" {
			data = "raw_bound_missing_data"
		}
		return IRPart{
			Kind:            PartReasoning,
			Redacted:        true,
			CarrierKind:     ReasoningKindAnthropicRedacted,
			SealedOrRawData: data,
			Cache:           cache,
		}, nil, nil

	case "tool_use":
		for k, v := range blk {
			if v != nil && k != "type" && k != "id" && k != "name" && k != "input" && k != "cache_control" {
				return IRPart{}, nil, CannotTranslateError("tool_use."+k, ProtocolChat)
			}
		}
		id, _ := blk["id"].(string)
		name, _ := blk["name"].(string)
		input, ok := blk["input"].(map[string]any)
		if roleStr != "assistant" || id == "" || name == "" || !ok || input == nil {
			return IRPart{}, nil, NewTranslationError("assistant tool_use requires id, name and an input object")
		}
		argsBytes, err := json.Marshal(input)
		if err != nil {
			return IRPart{}, nil, err
		}
		return IRPart{
			Kind:          PartToolCall,
			ID:            id,
			Name:          name,
			ArgumentsJSON: string(argsBytes),
			Cache:         cache,
		}, nil, nil

	case "tool_result":
		for k, v := range blk {
			if v != nil && k != "type" && k != "tool_use_id" && k != "content" && k != "is_error" && k != "cache_control" {
				return IRPart{}, nil, CannotTranslateError("tool_result."+k, ProtocolChat)
			}
		}
		isErr := false
		if rawErr := blk["is_error"]; rawErr != nil {
			b, isBool := rawErr.(bool)
			if !isBool {
				return IRPart{}, nil, NewTranslationError("tool_result.is_error must be a boolean")
			}
			isErr = b
		}
		id, _ := blk["tool_use_id"].(string)
		if roleStr != "user" || id == "" {
			return IRPart{}, nil, NewTranslationError("user tool_result must precede text and include tool_use_id")
		}
		var subParts []IRPart
		var s7 []string
		var txtBuf strings.Builder
		contentWasStr := false
		if rawC := blk["content"]; rawC != nil {
			switch cv := rawC.(type) {
			case string:
				contentWasStr = true
				txtBuf.WriteString(cv)
			case []any:
				for _, subRaw := range cv {
					subBlk, isMap := subRaw.(map[string]any)
					if !isMap {
						return IRPart{}, nil, NewTranslationError("tool_result content block must be an object")
					}
					s7 = append(s7, extractMessagesAttachmentS7(subBlk)...)
					sp, subS7, sErr := decodeMessagesBlock(subBlk, "user")
					if sErr != nil {
						return IRPart{}, nil, sErr
					}
					s7 = append(s7, subS7...)
					if sp.Kind == PartText {
						txtBuf.WriteString(sp.Text)
					}
					subParts = append(subParts, sp)
				}
			default:
				return IRPart{}, nil, NewTranslationError("expected text or a content block array")
			}
		}
		return IRPart{
			Kind:       PartToolResult,
			ToolCallID: id,
			IsError:    isErr,
			Text:       txtBuf.String(),
			Content:    subParts,
			Cache:      cache,
			Ext:        DialectExt{Origin: ProtocolMessages, SafeFields: map[string]any{"_content_was_string": contentWasStr, "_has_raw_content": blk["content"] != nil}},
		}, s7, nil

	case "server_tool_use", "mcp_tool_use", "web_search_tool_result", "code_execution_tool_result",
		"mcp_tool_result", "container_upload", "search_result", "tool_reference":
		return IRPart{
			Kind:           PartToolCall,
			ServerToolKind: bType,
			Cache:          cache,
			Ext: DialectExt{
				Origin:     ProtocolMessages,
				SafeFields: DeepCopyBody(blk),
				StrictFields: []IRStrictField{{
					Name:    bType,
					Feature: bType + " content",
					Code:    "unsupported_feature",
				}},
			},
		}, nil, nil

	default:
		// 未知内容块：标记非文本模态供通道策略校验，并在跨协议时按 "<type> content" 拒绝。
		return IRPart{
			Kind: PartMedia,
			Ext: DialectExt{
				Origin:     ProtocolMessages,
				SafeFields: DeepCopyBody(blk),
				StrictFields: []IRStrictField{{
					Name:    bType,
					Feature: bType + " content",
					Code:    "unsupported_feature",
				}},
			},
		}, nil, nil
	}
}

func decodeMessagesTools(raw any) ([]IRTool, bool, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, false, NewTranslationError("tools must be an array")
	}
	var out []IRTool
	hosted := false
	for _, entry := range arr {
		tm, ok := entry.(map[string]any)
		if !ok {
			return nil, false, NewTranslationError("tool entry must be an object")
		}
		var cache *IRCacheHint
		if rawCC := tm["cache_control"]; rawCC != nil {
			var err error
			cache, err = decodeAnthropicCacheControl(rawCC, "tool.")
			if err != nil {
				return nil, false, err
			}
		}
		typ, _ := tm["type"].(string)
		if typ != "" && typ != "custom" {
			hosted = true
			name, _ := tm["name"].(string)
			out = append(out, IRTool{
				Kind:  ToolKindWebSearch,
				Name:  name,
				Cache: cache,
				Ext: DialectExt{
					Origin:     ProtocolMessages,
					SafeFields: DeepCopyBody(tm),
					StrictFields: []IRStrictField{{
						Name:    "tools." + typ,
						Feature: "server tool " + typ,
						Code:    "unsupported_feature",
					}},
				},
			})
			continue
		}
		for k, v := range tm {
			if v != nil && k != "type" && k != "name" && k != "description" && k != "input_schema" && k != "cache_control" && k != "defer_loading" {
				return nil, false, CannotTranslateError("tool."+k, ProtocolChat)
			}
		}
		deferred := false
		if raw := tm["defer_loading"]; raw != nil {
			if deferred, ok = raw.(bool); !ok {
				return nil, false, NewTranslationError("tool.defer_loading must be a boolean")
			}
		}
		name, _ := tm["name"].(string)
		schema, ok := tm["input_schema"].(map[string]any)
		if name == "" || !ok || schema == nil {
			return nil, false, NewTranslationError("custom tool requires a name and input_schema")
		}
		desc, _ := tm["description"].(string)
		out = append(out, IRTool{
			Kind:         ToolKindFunction,
			Name:         name,
			Description:  desc,
			Parameters:   DeepCopyBody(schema),
			DeferLoading: deferred,
			Cache:        cache,
			Ext:          DialectExt{Origin: ProtocolMessages, SafeFields: DeepCopyBody(tm)},
		})
	}
	return out, hosted, nil
}

func decodeMessagesToolChoice(raw any) (*IRToolChoice, error) {
	cm, ok := raw.(map[string]any)
	if !ok {
		return nil, NewTranslationError("tool_choice must be an object")
	}
	for k, v := range cm {
		if v != nil && k != "type" && k != "name" && k != "disable_parallel_tool_use" {
			return nil, CannotTranslateError("tool_choice."+k, ProtocolChat)
		}
	}
	var disablePar *bool
	if rawDP := cm["disable_parallel_tool_use"]; rawDP != nil {
		b, isBool := rawDP.(bool)
		if !isBool {
			return nil, NewTranslationError("tool_choice.disable_parallel_tool_use must be a boolean")
		}
		disablePar = &b
	}
	typ, _ := cm["type"].(string)
	switch typ {
	case "auto", "none":
		return &IRToolChoice{Mode: typ, DisableParallel: disablePar}, nil
	case "any":
		return &IRToolChoice{Mode: "required", DisableParallel: disablePar}, nil
	case "tool":
		name, _ := cm["name"].(string)
		if name == "" {
			return nil, NewTranslationError("tool_choice requires a name")
		}
		return &IRToolChoice{Mode: "tool", Name: name, DisableParallel: disablePar}, nil
	default:
		return nil, CannotTranslateError("tool_choice.type", ProtocolChat)
	}
}

func flattenIRToolsForMessages(tools []IRTool, origin Protocol) ([]map[string]any, *NamespaceToolCodec, []string, error) {
	nsCodec := NewNamespaceToolCodec()
	var out []map[string]any
	var warns []string
	var copiedBytes int

	var walk func(list []IRTool, nsPrefix, nsDesc string) error
	walk = func(list []IRTool, nsPrefix, nsDesc string) error {
		for _, t := range list {
			if t.Ext.Origin == ProtocolMessages && origin == ProtocolMessages && t.Ext.SafeFields != nil {
				out = append(out, DeepCopyBody(t.Ext.SafeFields))
				continue
			}
			for _, sf := range t.Ext.StrictFields {
				if origin != ProtocolMessages {
					return CannotTranslateError(firstNonEmpty(sf.Feature, sf.Name), ProtocolMessages)
				}
			}
			switch t.Kind {
			case ToolKindNamespace:
				if t.Name == "" {
					return responsesMessagesErr("invalid_request_error", "tools.namespace", "namespace tool requires a name")
				}
				combinedNS := t.Name
				if nsPrefix != "" {
					combinedNS = nsPrefix + NamespaceToolSeparator + t.Name
				}
				combinedDesc := t.Description
				if nsDesc != "" && t.Description != "" {
					combinedDesc = nsDesc + "\n" + t.Description
				} else if nsDesc != "" {
					combinedDesc = nsDesc
				}
				if err := walk(t.Nested, combinedNS, combinedDesc); err != nil {
					return err
				}
			case ToolKindFunction:
				if t.Name == "" {
					if origin == ProtocolResponses {
						return responsesMessagesErr("invalid_request_error", "tools.name", "function tool requires a name")
					}
					return CannotTranslateError("non-function tools", ProtocolMessages)
				}
				if origin == ProtocolChat && t.Strict != nil && *t.Strict {
					return CannotTranslateError("strict function schema enforcement", ProtocolMessages)
				}
				wireName := t.Name
				if nsPrefix != "" {
					wireName = nsCodec.Register(nsPrefix, t.Name)
				} else if t.Namespace != "" {
					wireName = nsCodec.Register(t.Namespace, t.Name)
				}
				desc := t.Description
				if nsPrefix != "" && nsDesc != "" {
					copiedBytes += len(nsDesc)
					if copiedBytes > MaxNamespaceToolsDescriptionBytes {
						return &NamespaceToolsTooLargeError{CopiedBytes: copiedBytes, LimitBytes: MaxNamespaceToolsDescriptionBytes}
					}
					if desc != "" {
						desc = nsDesc + "\n" + desc
					} else {
						desc = nsDesc
					}
				}
				compiled, scWarns := CompileToolSchema(t.Parameters, "anthropic")
				for _, sw := range scWarns {
					warns = appendUniqueWarning(warns, sw)
				}
				def := map[string]any{
					"name":         wireName,
					"input_schema": compiled,
				}
				if desc != "" {
					def["description"] = desc
				}
				if t.Cache != nil {
					def["cache_control"] = encodeIRCacheHintToAnthropic(t.Cache)
				}
				out = append(out, def)

			case ToolKindCustom:
				if origin != ProtocolResponses {
					return CannotTranslateError("non-function tools", ProtocolMessages)
				}
				if t.Name == "" {
					return responsesMessagesErr("invalid_request_error", "tools.name", "custom tool requires a name")
				}
				wireName := t.Name
				if nsPrefix != "" {
					wireName = nsCodec.Register(nsPrefix, t.Name)
				} else if t.Namespace != "" {
					wireName = nsCodec.Register(t.Namespace, t.Name)
				}
				baseDesc := t.Description
				if nsPrefix != "" && nsDesc != "" {
					copiedBytes += len(nsDesc)
					if copiedBytes > MaxNamespaceToolsDescriptionBytes {
						return &NamespaceToolsTooLargeError{CopiedBytes: copiedBytes, LimitBytes: MaxNamespaceToolsDescriptionBytes}
					}
					if baseDesc != "" {
						baseDesc = nsDesc + "\n" + baseDesc
					} else {
						baseDesc = nsDesc
					}
				}
				desc := strings.TrimSpace(baseDesc + "\nPass the complete raw text as the input field.")
				out = append(out, map[string]any{
					"name":         wireName,
					"description":  desc,
					"input_schema": DeepCopyBody(customInputSchema),
				})

			default:
				if origin == ProtocolResponses {
					fieldName := "tools." + firstNonEmpty(t.Name, string(t.Kind))
					return responsesMessagesErr("unsupported_feature", fieldName, fmt.Sprintf("built-in tool %q is not supported on Anthropic Messages upstream", firstNonEmpty(t.Name, string(t.Kind))))
				}
				if origin == ProtocolGemini {
					return NewTranslationError("cannot translate Gemini non-function tools to Anthropic Messages")
				}
				return CannotTranslateError("non-function tools", ProtocolMessages)
			}
		}
		return nil
	}
	if err := walk(tools, "", ""); err != nil {
		return nil, nil, nil, err
	}
	return out, nsCodec, warns, nil
}

func encodeIRCacheHintToAnthropic(c *IRCacheHint) map[string]any {
	if c == nil {
		return nil
	}
	m := map[string]any{"type": firstNonEmpty(c.Type, "ephemeral")}
	if c.TTL != "" {
		m["ttl"] = c.TTL
	}
	if c.Scope != "" {
		m["scope"] = c.Scope
	}
	return m
}

func (messagesProtocolCodec) EncodeRequest(ir *CanonicalRequest, opts IREncodeOptions) (*IREncodedPlan, error) {
	if ir == nil {
		return nil, NewTranslationError("nil canonical request")
	}
	warns, err := ArbitrateDialectExt(ir.Ext, ProtocolMessages, opts.AllowedParams...)
	if err != nil {
		return nil, err
	}

	// 跨协议输入预检：精确匹配既有转换防线的拒绝语义。
	if ir.OriginProtocol != ProtocolMessages {
		if ir.OriginProtocol == ProtocolResponses {
			if len(ir.ProhibitedStateRefs) > 0 {
				ref := ir.ProhibitedStateRefs[0]
				return nil, responsesMessagesErr("unsupported_feature", ref, ref+" is not supported on Anthropic Messages upstream")
			}
			if ir.HasServerStateItems {
				return nil, responsesMessagesErr("unsupported_feature", "compaction", "compaction items depend on OpenAI server-side state and cannot be translated to Anthropic Messages; disable server-side compaction or use client-side local compaction")
			}
		}
		if ir.OriginProtocol == ProtocolChat {
			if ir.Sampling.Reasoning != nil {
				return nil, CannotTranslateError("reasoning_effort", ProtocolMessages)
			}
			if ir.Sampling.PresencePenalty != nil {
				return nil, CannotTranslateError("presence_penalty", ProtocolMessages)
			}
			if ir.Sampling.FrequencyPenalty != nil {
				return nil, CannotTranslateError("frequency_penalty", ProtocolMessages)
			}
			if ir.Sampling.Seed != nil {
				return nil, CannotTranslateError("seed", ProtocolMessages)
			}
			if ir.User != "" {
				return nil, CannotTranslateError("user", ProtocolMessages)
			}
			if len(ir.Metadata) > 0 {
				return nil, CannotTranslateError("metadata", ProtocolMessages)
			}
			if ir.Output != nil && ir.Output.Kind != OutputText {
				return nil, CannotTranslateError("response_format other than text", ProtocolMessages)
			}
		}
		if ir.OriginProtocol == ProtocolGemini {
			if ir.Sampling.TopK != nil {
				return nil, NewTranslationError("cannot translate Gemini generationConfig.topK to Anthropic Messages")
			}
			if ir.Sampling.Reasoning != nil {
				return nil, NewTranslationError("cannot translate Gemini generationConfig.thinkingConfig to Anthropic Messages")
			}
			if ir.Output != nil && ir.Output.Kind != OutputText {
				return nil, NewTranslationError("cannot translate Gemini generationConfig.responseMimeType to Anthropic Messages")
			}
		}
	}

	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}

	maxTokens := 0
	if ir.Sampling.MaxOutputTokens != nil && *ir.Sampling.MaxOutputTokens > 0 {
		maxTokens = *ir.Sampling.MaxOutputTokens
	} else if opts.FallbackMaxTokens > 0 {
		maxTokens = opts.FallbackMaxTokens
	} else if ir.OriginProtocol == ProtocolResponses {
		return nil, responsesMessagesErr(
			"max_tokens_required",
			"max_output_tokens",
			"max_output_tokens is required when translating Responses requests to Anthropic Messages without a configured fallback",
		)
	} else {
		maxTokens = 1024
	}

	out := map[string]any{
		"model":      targetModel,
		"max_tokens": maxTokens,
	}

	if ir.OriginProtocol == ProtocolMessages {
		for k, v := range ir.Ext.SafeFields {
			switch k {
			case "raw_metadata", "raw_thinking", "_system_was_string":
				continue
			default:
				out[k] = deepCopyValue(v)
			}
		}
		if ir.TopCache != nil {
			out["cache_control"] = encodeIRCacheHintToAnthropic(ir.TopCache)
		}
		if ir.Ext.SafeFields["raw_metadata"] != nil {
			out["metadata"] = deepCopyValue(ir.Ext.SafeFields["raw_metadata"])
		}
		if ir.Ext.SafeFields["raw_thinking"] != nil {
			out["thinking"] = deepCopyValue(ir.Ext.SafeFields["raw_thinking"])
		}
	}

	if ir.Stream {
		out["stream"] = true
	}
	if ir.Sampling.Temperature != nil {
		out["temperature"] = *ir.Sampling.Temperature
	}
	if ir.Sampling.TopP != nil {
		out["top_p"] = *ir.Sampling.TopP
	}
	if ir.Sampling.TopK != nil && ir.OriginProtocol == ProtocolMessages {
		out["top_k"] = *ir.Sampling.TopK
	}
	if len(ir.Sampling.StopSequences) > 0 {
		out["stop_sequences"] = slices.Clone(ir.Sampling.StopSequences)
	}

	if ir.OriginProtocol != ProtocolMessages && ir.Sampling.Reasoning != nil {
		if ir.Sampling.Reasoning.BudgetTokens != nil && *ir.Sampling.Reasoning.BudgetTokens >= 1024 && *ir.Sampling.Reasoning.BudgetTokens < maxTokens {
			out["thinking"] = map[string]any{
				"type":          "enabled",
				"budget_tokens": *ir.Sampling.Reasoning.BudgetTokens,
			}
		} else if ir.Sampling.Reasoning.Effort != "" && ir.Sampling.Reasoning.Effort != "none" {
			if budget := reasoningEffortToBudget(ir.Sampling.Reasoning.Effort, maxTokens); budget > 0 {
				out["thinking"] = map[string]any{
					"type":          "enabled",
					"budget_tokens": budget,
				}
			}
		}
	}

	// System 编码：Responses 起源转为 system block 数组以支持自动缓存断点；Chat/Gemini/Decision 起源转为拼接文本。
	var systemBlocks []map[string]any
	if len(ir.System) > 0 {
		if ir.OriginProtocol == ProtocolMessages && ir.Ext.SafeFields["_system_was_string"] == true && len(ir.System) == 1 && ir.System[0].Cache == nil {
			out["system"] = ir.System[0].Text
		} else if ir.OriginProtocol == ProtocolMessages || ir.OriginProtocol == ProtocolResponses {
			for _, sp := range ir.System {
				if sp.Clip != nil {
					systemBlocks = append(systemBlocks, DeepCopyBody(sp.Clip))
					continue
				}
				if sp.Kind != PartText {
					if ir.OriginProtocol == ProtocolMessages && sp.Ext.SafeFields != nil {
						systemBlocks = append(systemBlocks, DeepCopyBody(sp.Ext.SafeFields))
						continue
					}
					return nil, CannotTranslateError("non-text content", ProtocolMessages)
				}
				if sp.Text == "" && ir.OriginProtocol != ProtocolMessages {
					continue
				}
				blk := map[string]any{"type": "text", "text": sp.Text}
				if ir.OriginProtocol == ProtocolMessages && sp.Ext.SafeFields != nil {
					for k, v := range sp.Ext.SafeFields {
						blk[k] = deepCopyValue(v)
					}
					blk["text"] = sp.Text
				}
				if sp.Cache != nil {
					blk["cache_control"] = encodeIRCacheHintToAnthropic(sp.Cache)
				}
				systemBlocks = append(systemBlocks, blk)
			}
			if len(systemBlocks) > 0 {
				out["system"] = systemBlocks
			}
		} else {
			var sb strings.Builder
			for _, sp := range ir.System {
				if sp.Kind != PartText {
					return nil, CannotTranslateError("non-text content", ProtocolMessages)
				}
				if sb.Len() > 0 && sp.Text != "" {
					sb.WriteString("\n\n")
				}
				sb.WriteString(sp.Text)
			}
			if sb.Len() > 0 {
				out["system"] = sb.String()
			}
		}
	}

	// Tools 与 tool_choice 编码。
	var toolsList []map[string]any
	var nsCodec *NamespaceToolCodec
	if len(ir.Tools) > 0 {
		var tWarns []string
		var tErr error
		toolsList, nsCodec, tWarns, tErr = flattenIRToolsForMessages(ir.Tools, ir.OriginProtocol)
		if tErr != nil {
			return nil, tErr
		}
		for _, tw := range tWarns {
			warns = appendUniqueWarning(warns, tw)
		}
		if len(toolsList) > 0 {
			out["tools"] = toolsList
		}
	}
	if nsCodec == nil {
		nsCodec = NewNamespaceToolCodec()
	}

	if choice, tcErr := encodeIRToolChoiceToMessages(ir.ToolChoice, ir.Sampling.ParallelToolCalls, len(toolsList) > 0, ir.OriginProtocol); tcErr != nil {
		return nil, tcErr
	} else if choice != nil {
		out["tool_choice"] = choice
	}

	// 对话轮次编码（合并相邻同角色消息）。
	idCodec := NewToolIDCodec()
	var turns []map[string]any
	appendTurn := func(role string, blocks []map[string]any, asString bool) {
		if len(blocks) == 0 {
			return
		}
		if asString && len(blocks) == 1 && blocks[0]["type"] == "text" && blocks[0]["cache_control"] == nil && blocks[0]["citations"] == nil {
			if len(turns) == 0 || turns[len(turns)-1]["role"] != role {
				turns = append(turns, map[string]any{"role": role, "content": blocks[0]["text"]})
				return
			}
		}
		if len(turns) > 0 && turns[len(turns)-1]["role"] == role {
			prev := turns[len(turns)-1]
			if prevStr, isStr := prev["content"].(string); isStr {
				prev["content"] = append([]map[string]any{{"type": "text", "text": prevStr}}, blocks...)
			} else {
				prev["content"] = append(prev["content"].([]map[string]any), blocks...)
			}
		} else {
			turns = append(turns, map[string]any{"role": role, "content": blocks})
		}
	}

	for _, turn := range ir.Turns {
		for _, sf := range turn.Ext.StrictFields {
			if ir.OriginProtocol != ProtocolMessages {
				return nil, CannotTranslateError(firstNonEmpty(sf.Feature, sf.Name), ProtocolMessages)
			}
		}
		asStr := ir.OriginProtocol == ProtocolMessages && turn.Ext.SafeFields["_content_was_string"] == true
		switch turn.Role {
		case RoleUser:
			blocks, bWarns, bErr := encodeIRUserPartsToMessages(turn.Parts, ir.OriginProtocol)
			if bErr != nil {
				return nil, bErr
			}
			for _, bw := range bWarns {
				warns = appendUniqueWarning(warns, bw)
			}
			if len(blocks) == 0 && ir.OriginProtocol == ProtocolChat {
				return nil, NewTranslationError("empty chat message")
			}
			appendTurn("user", blocks, asStr)

		case RoleAssistant:
			blocks, bWarns, bErr := encodeIRAssistantPartsToMessages(turn.Parts, ir.OriginProtocol, targetModel, idCodec)
			if bErr != nil {
				return nil, bErr
			}
			for _, bw := range bWarns {
				warns = appendUniqueWarning(warns, bw)
			}
			if len(blocks) == 0 && ir.OriginProtocol == ProtocolChat {
				return nil, NewTranslationError("empty chat message")
			}
			appendTurn("assistant", blocks, asStr)

		case RoleTool:
			blocks, bErr := encodeIRToolResultsToMessages(turn.Parts, ir.OriginProtocol, idCodec)
			if bErr != nil {
				return nil, bErr
			}
			appendTurn("user", blocks, false)
		}
	}

	if len(turns) == 0 && ir.OriginProtocol != ProtocolDecision {
		if ir.OriginProtocol == ProtocolResponses {
			return nil, responsesMessagesErr("invalid_request_error", "input", "input must contain at least one conversation message")
		}
		return nil, NewTranslationError("messages must contain at least one user or assistant turn")
	}

	// Responses -> Messages 默认注入至多 3 个自动缓存断点（PROTO1d）。
	autoCache := opts.AutoCacheBreakpoints == nil || *opts.AutoCacheBreakpoints
	if ir.OriginProtocol == ProtocolResponses && autoCache {
		applyAutoCacheBreakpoints(toolsList, systemBlocks, turns)
	}
	out["messages"] = turns

	// 第 4 层参数协商：处理启用 thinking 时的温度/top_p 冲突及 Bedrock cache_control.ttl 剥离。
	for _, nw := range NegotiateParams(out, "anthropic", opts.UpstreamVendor) {
		warns = appendUniqueWarning(warns, nw)
	}

	hdr := http.Header{}
	hdr.Set("anthropic-version", firstNonEmpty(ir.Ext.Headers["anthropic-version"], "2023-06-01"))
	if beta := ir.Ext.Headers["anthropic-beta"]; beta != "" && ir.OriginProtocol == ProtocolMessages {
		hdr.Set("anthropic-beta", beta)
	}

	return &IREncodedPlan{
		Body:    out,
		Headers: hdr,
		State: &IRCodecState{
			OriginProtocol:      ir.OriginProtocol,
			TargetProtocol:      ProtocolMessages,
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

func encodeIRToolChoiceToMessages(tc *IRToolChoice, parallel *bool, hasTools bool, origin Protocol) (map[string]any, error) {
	choice := map[string]any{}
	if tc != nil {
		switch tc.Mode {
		case "":
		case "auto", "none":
			choice["type"] = tc.Mode
		case "required":
			choice["type"] = "any"
		case "tool":
			if tc.Name == "" {
				return nil, NewTranslationError("tool_choice requires a name")
			}
			wireName := tc.Name
			if tc.Namespace != "" {
				wireName = FlattenNamespaceToolName(tc.Namespace, tc.Name)
			}
			choice["type"] = "tool"
			choice["name"] = wireName
		case "allowed_tools":
			if tc.Name == "required" {
				choice["type"] = "any"
			} else {
				choice["type"] = "auto"
			}
		default:
			if origin == ProtocolResponses {
				return nil, responsesMessagesErr("unsupported_feature", "tool_choice", "unsupported tool_choice "+tc.Mode)
			}
			return nil, CannotTranslateError("tool_choice", ProtocolMessages)
		}
		if tc.DisableParallel != nil {
			choice["disable_parallel_tool_use"] = *tc.DisableParallel
		}
	}
	if parallel != nil && hasTools && choice["type"] != "none" {
		if origin == ProtocolChat || !*parallel {
			if choice["type"] == nil {
				choice["type"] = "auto"
			}
			choice["disable_parallel_tool_use"] = !*parallel
		}
	}
	if len(choice) == 0 {
		return nil, nil
	}
	if !hasTools && origin == ProtocolResponses {
		return nil, nil
	}
	return choice, nil
}

func encodeIRUserPartsToMessages(parts []IRPart, origin Protocol) ([]map[string]any, []string, error) {
	var blocks []map[string]any
	var warns []string
	var chatTextBuf strings.Builder
	if origin == ProtocolChat {
		for _, p := range parts {
			if p.Clip != nil {
				return nil, nil, CannotTranslateError("video content", ProtocolMessages)
			}
			if p.Kind != PartText {
				return nil, nil, CannotTranslateError("non-text content", ProtocolMessages)
			}
			chatTextBuf.WriteString(p.Text)
		}
		if chatTextBuf.Len() > 0 {
			return []map[string]any{{"type": "text", "text": chatTextBuf.String()}}, nil, nil
		}
		return nil, nil, nil
	}

	for _, p := range parts {
		for _, sf := range p.Ext.StrictFields {
			if origin != ProtocolMessages {
				return nil, nil, CannotTranslateError(firstNonEmpty(sf.Feature, sf.Name), ProtocolMessages)
			}
		}
		switch p.Kind {
		case PartText:
			if p.Text == "" && origin == ProtocolResponses {
				continue
			}
			blk := map[string]any{"type": "text", "text": p.Text}
			if origin == ProtocolMessages && p.Ext.SafeFields != nil {
				for k, v := range p.Ext.SafeFields {
					blk[k] = deepCopyValue(v)
				}
				blk["text"] = p.Text
			}
			if p.Cache != nil {
				blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
			}
			blocks = append(blocks, blk)

		case PartMedia:
			if p.Clip != nil {
				if origin != ProtocolMessages {
					return nil, nil, CannotTranslateError("video content", ProtocolMessages)
				}
				blocks = append(blocks, DeepCopyBody(p.Clip))
				continue
			}
			if origin == ProtocolMessages && p.Modality == ModalityDocument {
				blk := encodeMessagesDocumentPart(p)
				blocks = append(blocks, blk)
				continue
			}
			if origin == ProtocolMessages && p.Modality == "" && p.Ext.SafeFields != nil {
				blocks = append(blocks, DeepCopyBody(p.Ext.SafeFields))
				continue
			}
			if p.Modality != ModalityImage {
				if origin == ProtocolResponses {
					return nil, nil, responsesMessagesErr("unsupported_feature", "input.content", "unsupported media modality on Anthropic Messages")
				}
				return nil, nil, CannotTranslateError("non-text content", ProtocolMessages)
			}
			imgBlk, err := encodeIRImageToAnthropicBlock(p, origin)
			if err != nil {
				return nil, nil, err
			}
			blocks = append(blocks, imgBlk)
		}
	}
	return blocks, warns, nil
}

func encodeMessagesDocumentPart(p IRPart) map[string]any {
	blk := map[string]any{"type": "document"}
	if p.Ext.SafeFields != nil {
		for k, v := range p.Ext.SafeFields {
			blk[k] = deepCopyValue(v)
		}
	}
	if p.Title != "" {
		blk["title"] = p.Title
	}
	if p.Context != "" {
		blk["context"] = p.Context
	}
	switch p.SourceKind {
	case MediaSourceBase64:
		blk["source"] = map[string]any{"type": "base64", "media_type": firstNonEmpty(p.MIMEType, "application/pdf"), "data": p.Data}
	case MediaSourceText:
		blk["source"] = map[string]any{"type": "text", "media_type": firstNonEmpty(p.MIMEType, "text/plain"), "data": p.Data}
	case MediaSourceURL:
		blk["source"] = map[string]any{"type": "url", "url": p.URL}
	case MediaSourceContent:
		var sub []any
		for _, sp := range p.SubParts {
			if sp.Clip != nil {
				sub = append(sub, DeepCopyBody(sp.Clip))
			} else if sp.Kind == PartText {
				sub = append(sub, map[string]any{"type": "text", "text": sp.Text})
			} else if sp.Modality == ModalityImage {
				if ib, err := encodeIRImageToAnthropicBlock(sp, ProtocolMessages); err == nil {
					sub = append(sub, ib)
				}
			}
		}
		blk["source"] = map[string]any{"type": "content", "content": sub}
	}
	if p.Cache != nil {
		blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
	}
	return blk
}

func encodeIRImageToAnthropicBlock(p IRPart, origin Protocol) (map[string]any, error) {
	var blk map[string]any
	switch p.SourceKind {
	case MediaSourceBase64:
		if p.MIMEType == "" || p.Data == "" {
			if origin == ProtocolResponses {
				return nil, responsesMessagesErr("invalid_request_error", "input.content.image_url", "invalid base64 data URL")
			}
			return nil, NewTranslationError("invalid base64 image")
		}
		blk = map[string]any{
			"type": "image",
			"source": map[string]any{
				"type":       "base64",
				"media_type": p.MIMEType,
				"data":       p.Data,
			},
		}
	case MediaSourceURL:
		if !validHTTPImageURL(p.URL) {
			if origin == ProtocolResponses {
				return nil, responsesMessagesErr("invalid_request_error", "input.content.image_url", "unsupported image_url scheme")
			}
			return nil, NewTranslationError("unsupported image URL")
		}
		blk = map[string]any{
			"type": "image",
			"source": map[string]any{
				"type": "url",
				"url":  p.URL,
			},
		}
	default:
		return nil, NewTranslationError("unsupported image source")
	}
	if p.Cache != nil {
		blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
	}
	return blk, nil
}

func encodeIRAssistantPartsToMessages(parts []IRPart, origin Protocol, targetModel string, idCodec *ToolIDCodec) ([]map[string]any, []string, error) {
	var blocks []map[string]any
	var warns []string
	for _, p := range parts {
		switch p.Kind {
		case PartReasoning:
			if origin == ProtocolChat {
				field := "reasoning_content"
				if f, ok := p.Ext.SafeFields["field"].(string); ok && f != "" {
					field = f
				}
				return nil, nil, CannotTranslateError("message."+field, ProtocolMessages)
			}
			if origin == ProtocolGemini {
				return nil, nil, NewTranslationError("cannot translate Gemini thought parts to Anthropic Messages")
			}
			if IsReasoningEnvelope(p.SealedOrRawData) {
				if env, act, ok := decodeThinkingEnvelopeForTarget(p.SealedOrRawData, targetModel); ok {
					if env.Type == "redacted_thinking" {
						blocks = append(blocks, map[string]any{"type": "redacted_thinking", "data": env.Data})
					} else {
						blocks = append(blocks, map[string]any{"type": "thinking", "thinking": env.Thinking, "signature": env.Signature})
					}
				} else if act == EnvelopeActionStripped {
					warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
				}
				continue
			}
			if p.SealedOrRawData != "" {
				switch p.CarrierKind {
				case ReasoningKindAnthropicRedacted:
					blk := map[string]any{"type": "redacted_thinking", "data": p.SealedOrRawData}
					if p.Cache != nil {
						blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
					}
					blocks = append(blocks, blk)
				case ReasoningKindAnthropicThinking:
					sig := p.SealedOrRawData
					if sig == "raw_bound_missing_sig" {
						sig = ""
					}
					blk := map[string]any{"type": "thinking", "thinking": p.Thinking}
					if sig != "" {
						blk["signature"] = sig
					}
					if p.Cache != nil {
						blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
					}
					blocks = append(blocks, blk)
				default:
					if origin != ProtocolMessages {
						warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
					}
				}
			}

		case PartText:
			if p.Text == "" && origin != ProtocolMessages {
				continue
			}
			blk := map[string]any{"type": "text", "text": p.Text}
			if origin == ProtocolMessages && p.Ext.SafeFields != nil {
				for k, v := range p.Ext.SafeFields {
					blk[k] = deepCopyValue(v)
				}
				blk["text"] = p.Text
			}
			if p.Cache != nil {
				blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
			}
			blocks = append(blocks, blk)

		case PartMedia:
			if origin == ProtocolResponses {
				return nil, nil, responsesMessagesErr("unsupported_feature", "input.content", "assistant messages cannot contain input_image")
			}
			if origin != ProtocolMessages {
				return nil, nil, CannotTranslateError("non-text content", ProtocolMessages)
			}
			if p.Clip != nil {
				blocks = append(blocks, DeepCopyBody(p.Clip))
			}
			if p.Modality == ModalityImage {
				ib, err := encodeIRImageToAnthropicBlock(p, origin)
				if err != nil {
					return nil, nil, err
				}
				blocks = append(blocks, ib)
			}

		case PartToolCall:
			if p.ThoughtSignature != "" && origin == ProtocolGemini {
				return nil, nil, NewTranslationError("cannot translate Gemini thoughtSignature to Anthropic Messages")
			}
			if p.ServerToolKind != "" && origin == ProtocolMessages && p.Ext.SafeFields != nil {
				blocks = append(blocks, DeepCopyBody(p.Ext.SafeFields))
				continue
			}
			wireName := p.Name
			if p.Namespace != "" {
				wireName = FlattenNamespaceToolName(p.Namespace, p.Name)
			}
			if p.ID == "" || wireName == "" {
				if origin == ProtocolResponses {
					return nil, nil, responsesMessagesErr("invalid_request_error", "input.function_call", "function_call requires call_id and name")
				}
				return nil, nil, NewTranslationError("invalid function tool call")
			}
			var inputObj map[string]any
			if p.IsCustom && strings.TrimSpace(p.ArgumentsJSON) == "" {
				inputObj = map[string]any{"input": p.CustomInput}
			} else {
				args := strings.TrimSpace(p.ArgumentsJSON)
				if args == "" && origin != ProtocolChat {
					args = "{}"
				}
				if err := json.Unmarshal([]byte(args), &inputObj); err != nil || inputObj == nil {
					if origin == ProtocolResponses {
						return nil, nil, responsesMessagesErr("invalid_request_error", "input.function_call.arguments", "function_call arguments must be a JSON object")
					}
					return nil, nil, NewTranslationError("invalid function tool call")
				}
			}
			callID := p.ID
			if origin == ProtocolResponses && idCodec != nil {
				callID = idCodec.Encode(callID)
			}
			blk := map[string]any{
				"type":  "tool_use",
				"id":    callID,
				"name":  wireName,
				"input": inputObj,
			}
			if p.Cache != nil {
				blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
			}
			blocks = append(blocks, blk)
		}
	}
	return blocks, warns, nil
}

func encodeIRToolResultsToMessages(parts []IRPart, origin Protocol, idCodec *ToolIDCodec) ([]map[string]any, error) {
	var blocks []map[string]any
	for _, p := range parts {
		if p.Kind != PartToolResult {
			continue
		}
		if p.ToolCallID == "" {
			if origin == ProtocolResponses {
				return nil, responsesMessagesErr("invalid_request_error", "input.call_id", "tool output requires call_id")
			}
			return nil, NewTranslationError("tool message requires tool_call_id")
		}
		callID := p.ToolCallID
		if origin == ProtocolResponses && idCodec != nil {
			callID = idCodec.Encode(callID)
		}
		blk := map[string]any{
			"type":        "tool_result",
			"tool_use_id": callID,
		}
		if p.IsError {
			blk["is_error"] = true
		}
		if p.Cache != nil {
			blk["cache_control"] = encodeIRCacheHintToAnthropic(p.Cache)
		}

		hasMedia := false
		for _, sp := range p.Content {
			if sp.Kind == PartMedia {
				hasMedia = true
				break
			}
		}
		if origin == ProtocolChat && hasMedia {
			return nil, CannotTranslateError("non-text content", ProtocolMessages)
		}

		if len(p.Content) > 0 && (hasMedia || origin == ProtocolMessages) {
			var subBlocks []map[string]any
			for _, sp := range p.Content {
				switch sp.Kind {
				case PartText:
					subBlk := map[string]any{"type": "text", "text": sp.Text}
					if sp.Cache != nil {
						subBlk["cache_control"] = encodeIRCacheHintToAnthropic(sp.Cache)
					}
					subBlocks = append(subBlocks, subBlk)
				case PartMedia:
					if origin == ProtocolMessages && sp.Clip != nil {
						subBlocks = append(subBlocks, DeepCopyBody(sp.Clip))
						continue
					}
					if origin == ProtocolMessages && sp.Modality == ModalityDocument {
						subBlocks = append(subBlocks, encodeMessagesDocumentPart(sp))
						continue
					}
					if sp.Modality != ModalityImage {
						return nil, responsesMessagesErr("unsupported_feature", "input.output", "unsupported tool output media block")
					}
					ib, err := encodeIRImageToAnthropicBlock(sp, origin)
					if err != nil {
						return nil, err
					}
					subBlocks = append(subBlocks, ib)
				case PartToolCall: // tool_reference and other Anthropic-only result blocks
					if origin == ProtocolMessages && sp.ServerToolKind != "" {
						subBlocks = append(subBlocks, DeepCopyBody(sp.Ext.SafeFields))
					}
				}
			}
			blk["content"] = subBlocks
		} else if origin != ProtocolMessages || p.Ext.SafeFields["_has_raw_content"] == true {
			blk["content"] = p.Text
		}
		blocks = append(blocks, blk)
	}
	return blocks, nil
}

func (messagesProtocolCodec) DecodeResponse(ctx context.Context, raw []byte, state *IRCodecState) (*CanonicalResponse, error) {
	var wire struct {
		ID           string               `json:"id"`
		Type         string               `json:"type"`
		Role         string               `json:"role"`
		Model        string               `json:"model"`
		Content      []anthropicRespBlock `json:"content"`
		StopReason   string               `json:"stop_reason"`
		StopSequence string               `json:"stop_sequence"`
		Error        json.RawMessage      `json:"error"`
		Usage        *anthropicUsage      `json:"usage"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, err
	}
	searchReport(ctx).observeMessagesSearch(raw)
	metered := wire.Usage.toUsage()
	if wire.Type != "message" || wire.Role != "assistant" || wire.Content == nil || hasJSONError(wire.Error) || (len(wire.Content) == 0 && hasInlineBaseRespError(raw)) {
		if pe := inlineProviderError(http.StatusOK, raw); pe != nil {
			return nil, pe
		}
		return nil, errors.New("provider did not return an assistant Messages response")
	}

	upModel := wire.Model
	if state != nil && state.UpstreamModel != "" {
		upModel = state.UpstreamModel
	}
	scope := ReasoningScopeFromContext(ctx)

	var parts []IRPart
	for _, b := range wire.Content {
		switch b.Type {
		case "thinking":
			sealed := b.Signature
			if sealed != "" && !IsReasoningEnvelope(sealed) {
				if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
					ProviderFamily: "anthropic",
					ModelID:        upModel,
					Kind:           ReasoningKindAnthropicThinking,
					Thinking:       b.Thinking,
					RawData:        b.Signature,
				}, scope); sErr == nil {
					sealed = env
				}
			}
			parts = append(parts, IRPart{
				Kind:            PartReasoning,
				Thinking:        b.Thinking,
				Summary:         []string{b.Thinking},
				CarrierKind:     ReasoningKindAnthropicThinking,
				SealedOrRawData: sealed,
			})

		case "redacted_thinking":
			sealed := b.Data
			if sealed != "" && !IsReasoningEnvelope(sealed) {
				if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
					ProviderFamily: "anthropic",
					ModelID:        upModel,
					Kind:           ReasoningKindAnthropicRedacted,
					RawData:        b.Data,
				}, scope); sErr == nil {
					sealed = env
				}
			}
			parts = append(parts, IRPart{
				Kind:            PartReasoning,
				Redacted:        true,
				CarrierKind:     ReasoningKindAnthropicRedacted,
				SealedOrRawData: sealed,
			})

		case "text":
			parts = append(parts, IRPart{Kind: PartText, Text: b.Text})

		case "tool_use":
			if b.ID == "" || b.Name == "" || len(b.Input) == 0 {
				return nil, errors.New("invalid upstream Anthropic tool_use block")
			}
			callID := b.ID
			name := b.Name
			var ns string
			if state != nil {
				if state.ToolIDs != nil {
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
				ArgumentsJSON: strings.TrimSpace(string(b.Input)),
			})

		default:
			if state != nil && state.OriginProtocol != ProtocolMessages {
				return nil, fmt.Errorf("unsupported upstream Anthropic content block %q", b.Type)
			}
		}
	}

	stop := StopEndTurn
	switch wire.StopReason {
	case "end_turn", "stop_sequence":
		stop = StopEndTurn
	case "max_tokens", "model_context_window_exceeded":
		stop = StopMaxTokens
	case "tool_use":
		stop = StopToolCalls
	case "refusal":
		stop = StopContentFilter
	case "pause_turn":
		stop = StopPauseTurn
		if state != nil && state.OriginProtocol == ProtocolChat {
			return nil, errors.New("unsupported upstream stop reason")
		}
	default:
		if wire.StopReason != "" && state != nil && state.OriginProtocol != ProtocolMessages {
			return nil, errors.New("unsupported upstream stop reason")
		}
	}

	var rawDoc map[string]any
	_ = json.Unmarshal(raw, &rawDoc)
	var rawUsage map[string]any
	if rawDoc != nil {
		rawUsage, _ = rawDoc["usage"].(map[string]any)
	}

	return &CanonicalResponse{
		OriginProtocol: ProtocolMessages,
		ID:             wire.ID,
		Model:          wire.Model,
		Parts:          parts,
		StopReason:     stop,
		StopSequence:   wire.StopSequence,
		Usage:          metered,
		RawUsage:       rawUsage,
		RawBytes:       slices.Clone(raw),
		Ext:            DialectExt{Origin: ProtocolMessages, SafeFields: rawDoc},
	}, nil
}

func (messagesProtocolCodec) EncodeResponse(resp *CanonicalResponse, state *IRCodecState) ([]byte, error) {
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

	if resp.OriginProtocol == ProtocolMessages && resp.Ext.SafeFields != nil {
		// 检查是否有推理签名被封包为 tollarch:rs1: 需要写回。
		sealedList := []IRPart{}
		for _, p := range resp.Parts {
			if p.Kind == PartReasoning && IsReasoningEnvelope(p.SealedOrRawData) {
				sealedList = append(sealedList, p)
			}
		}
		if len(sealedList) == 0 && len(resp.RawBytes) > 0 {
			if state != nil && state.PublicModel != "" {
				return ProjectResponseJSON(resp.RawBytes, "anthropic", state.PublicModel), nil
			}
			return slices.Clone(resp.RawBytes), nil
		}
		doc := DeepCopyBody(resp.Ext.SafeFields)
		if state != nil && state.PublicModel != "" {
			doc["model"] = state.PublicModel
		}
		if cArr, ok := doc["content"].([]any); ok && len(sealedList) > 0 {
			sIdx := 0
			for _, rawBlk := range cArr {
				bm, _ := rawBlk.(map[string]any)
				if bm == nil {
					continue
				}
				switch bm["type"] {
				case "thinking":
					if sIdx < len(sealedList) {
						bm["signature"] = sealedList[sIdx].SealedOrRawData
						sIdx++
					}
				case "redacted_thinking":
					if sIdx < len(sealedList) {
						bm["data"] = sealedList[sIdx].SealedOrRawData
						sIdx++
					}
				}
			}
		}
		return marshalNoEscape(doc)
	}

	var content []any
	hasToolUse := false
	for i, p := range resp.Parts {
		switch p.Kind {
		case PartReasoning:
			if p.ThoughtSignature != "" && resp.OriginProtocol == ProtocolGemini {
				return nil, ErrThinkingToolHistory
			}
			thinkText := p.Thinking
			if thinkText == "" && len(p.Summary) > 0 {
				thinkText = strings.Join(p.Summary, "")
			}
			switch {
			case p.Redacted || (thinkText == "" && p.SealedOrRawData != ""):
				content = append(content, EmbedReasoningInMessages("", p.SealedOrRawData, true))
			case thinkText != "":
				blk := map[string]any{"type": "thinking", "thinking": thinkText}
				if p.SealedOrRawData != "" {
					blk["signature"] = p.SealedOrRawData
				}
				content = append(content, blk)
			}

		case PartText:
			if p.Text != "" {
				content = append(content, map[string]any{"type": "text", "text": p.Text})
			}

		case PartToolCall:
			if p.ThoughtSignature != "" && resp.OriginProtocol == ProtocolGemini {
				return nil, ErrThinkingToolHistory
			}
			hasToolUse = true
			callID := p.ID
			if callID == "" {
				callID = fmt.Sprintf("toolu_tollarch_%d", i)
			}
			callID = SanitizeToolCallID(callID)
			name := p.Name
			if p.Namespace != "" {
				name = FlattenNamespaceToolName(p.Namespace, p.Name)
			}
			args := strings.TrimSpace(p.ArgumentsJSON)
			if p.IsCustom && args == "" {
				b, _ := json.Marshal(map[string]any{"input": p.CustomInput})
				args = string(b)
			}
			if args == "" {
				args = "{}"
			}
			var inputObj any = map[string]any{}
			if err := json.Unmarshal([]byte(args), &inputObj); err != nil {
				return nil, errors.New("invalid upstream tool arguments")
			}
			if mObj, isMap := inputObj.(map[string]any); !isMap || mObj == nil {
				return nil, errors.New("invalid upstream tool arguments")
			}
			content = append(content, map[string]any{
				"type":  "tool_use",
				"id":    callID,
				"name":  name,
				"input": inputObj,
			})
		}
	}
	if content == nil {
		content = []any{}
	}

	stopReason := "end_turn"
	switch resp.StopReason {
	case StopMaxTokens, StopIncomplete:
		stopReason = "max_tokens"
	case StopContentFilter:
		stopReason = "refusal"
	case StopToolCalls:
		stopReason = "tool_use"
	default:
		if hasToolUse {
			stopReason = "tool_use"
		}
	}

	msgID := resp.ID
	switch {
	case msgID == "":
		msgID = fmt.Sprintf("msg_tollarch_%d", time.Now().UnixNano())
	case strings.HasPrefix(msgID, "msg_"):
	case strings.HasPrefix(msgID, "chatcmpl-"):
		msgID = "msg_" + strings.TrimPrefix(msgID, "chatcmpl-")
	case strings.HasPrefix(msgID, "resp_"):
		msgID = "msg_" + strings.TrimPrefix(msgID, "resp_")
	default:
		msgID = "msg_" + msgID
	}

	var stopSeq any
	if resp.StopSequence != "" {
		stopSeq = resp.StopSequence
	}

	out := map[string]any{
		"id":            msgID,
		"type":          "message",
		"role":          "assistant",
		"model":         modelName,
		"content":       content,
		"stop_reason":   stopReason,
		"stop_sequence": stopSeq,
		"usage":         messageUsage(resp.Usage),
	}
	return marshalNoEscape(out)
}

type openAnthropicStreamBlock struct {
	blockType string
	toolSlot  int
	toolID    string
	toolName  string
	toolNS    string
	thinking  strings.Builder
	signature strings.Builder
	redacted  string
}

func (messagesProtocolCodec) DecodeStream(ctx context.Context, r io.Reader, state *IRCodecState, emit func(CanonicalStreamEvent) error) (pricing.Usage, error) {
	verifier := NewStreamTerminalVerifier()
	var totalUsage anthropicUsage
	openBlocks := map[int]*openAnthropicStreamBlock{}
	nextToolSlot := 0
	started := false
	hasStopReason := false
	lastStop := StopEndTurn
	lastModel := ""
	if state != nil {
		lastModel = state.UpstreamModel
	}
	sameDialect := state != nil && state.OriginProtocol == ProtocolMessages && state.TargetProtocol == ProtocolMessages

	err := readSSE(r, maxMessagesSSEFrameBytes, func(data, frame []byte) (bool, error) {
		searchReport(ctx).observeStreamReceipt(ProtocolMessages, data)
		if len(data) == 0 {
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)
		}
		searchReport(ctx).observeMessagesSearch(data)
		var e anthropicSSEEvent
		if err := json.Unmarshal(data, &e); err != nil || e.Type == "" {
			return false, errors.New("invalid Messages event")
		}

		switch e.Type {
		case "ping":
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)

		case "error":
			totalUsage.update(e.Usage)
			sErr := errors.New("provider returned a stream error")
			rawFrame := slices.Clone(frame)
			if state != nil && state.OmitFailureResponse {
				rawFrame = []byte(anthropicStreamError)
			}
			errCode := "server_error"
			errMsg := responseErrorMessage
			if e.Error != nil {
				switch e.Error.Type {
				case "invalid_request_error":
					errCode = "invalid_request_error"
				case "authentication_error":
					errCode = "invalid_api_key"
				case "permission_error":
					errCode = "insufficient_permissions"
				case "not_found_error":
					errCode = "not_found"
				case "rate_limit_error":
					errCode = "rate_limit_exceeded"
				case "request_too_large":
					errCode = "context_length_exceeded"
				case "overloaded_error":
					errCode = "server_overloaded"
				}
				if e.Error.Message != "" {
					errMsg = e.Error.Message
				}
			}
			ev := CanonicalStreamEvent{
				Kind:             StreamEventError,
				Text:             errMsg,
				IncompleteReason: errCode,
				Usage:            totalUsage.toUsage(),
				Err:              sErr,
				OriginProtocol:   ProtocolMessages,
				RawFrame:         rawFrame,
			}
			verifier.Observe(ev)
			_ = emit(ev)
			return true, sErr

		case "message_start":
			if !sameDialect && (started || e.Message.ID == "") {
				return false, errors.New("invalid message_start")
			}
			started = true
			if e.Message.Model != "" && (state == nil || state.UpstreamModel == "") {
				lastModel = e.Message.Model
			}
			totalUsage.update(e.Message.Usage)
			ev := CanonicalStreamEvent{
				Kind:           StreamEventStart,
				ID:             e.Message.ID,
				Model:          e.Message.Model,
				Usage:          totalUsage.toUsage(),
				OriginProtocol: ProtocolMessages,
				RawFrame:       slices.Clone(frame),
			}
			verifier.Observe(ev)
			return false, emit(ev)

		case "content_block_start":
			if !sameDialect && !started {
				return false, errors.New("missing message_start")
			}
			if !sameDialect {
				if _, exists := openBlocks[e.Index]; exists {
					return false, errors.New("duplicate upstream content block index")
				}
			}
			blk := &openAnthropicStreamBlock{blockType: e.Block.Type}
			openBlocks[e.Index] = blk

			switch e.Block.Type {
			case "thinking":
				if e.Block.Signature != "" {
					blk.signature.WriteString(e.Block.Signature)
				}
				if e.Block.Thinking != "" {
					blk.thinking.WriteString(e.Block.Thinking)
					ev := CanonicalStreamEvent{
						Kind:           StreamEventReasoningDelta,
						Text:           e.Block.Thinking,
						ReasoningKind:  ReasoningKindAnthropicThinking,
						OriginProtocol: ProtocolMessages,
						RawFrame:       slices.Clone(frame),
					}
					verifier.Observe(ev)
					return false, emit(ev)
				}
				ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
				verifier.Observe(ev)
				return false, emit(ev)

			case "redacted_thinking":
				blk.redacted = e.Block.Data
				if blk.redacted != "" && !IsReasoningEnvelope(blk.redacted) {
					env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
						ProviderFamily: "anthropic",
						ModelID:        lastModel,
						Kind:           ReasoningKindAnthropicRedacted,
						RawData:        blk.redacted,
					}, ReasoningScopeFromContext(ctx))
					if sErr != nil {
						return false, sErr
					}
					blk.redacted = env
					if sameDialect {
						frame = patchAnthropicRedactedStartFrame(frame, data, env)
					}
				}
				// Signal private thinking immediately for the tool-history guard.
				// Only content_block_stop completes the item and carries its envelope.
				ev := CanonicalStreamEvent{
					Kind:           StreamEventReasoningDelta,
					ReasoningKind:  ReasoningKindAnthropicRedacted,
					OriginProtocol: ProtocolMessages,
				}
				if sameDialect {
					ev.RawFrame = slices.Clone(frame)
				}
				verifier.Observe(ev)
				return false, emit(ev)

			case "text":
				if e.Block.Text != "" {
					ev := CanonicalStreamEvent{
						Kind:           StreamEventTextDelta,
						Text:           e.Block.Text,
						OriginProtocol: ProtocolMessages,
						RawFrame:       slices.Clone(frame),
					}
					verifier.Observe(ev)
					return false, emit(ev)
				}
				ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
				verifier.Observe(ev)
				return false, emit(ev)

			case "tool_use":
				if !sameDialect && (e.Block.ID == "" || e.Block.Name == "") {
					return false, errors.New("invalid upstream tool call")
				}
				slot := nextToolSlot
				nextToolSlot++
				callID := e.Block.ID
				name := e.Block.Name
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
				blk.toolSlot = slot
				blk.toolID = callID
				blk.toolName = name
				blk.toolNS = ns
				ev := CanonicalStreamEvent{
					Kind:           StreamEventToolCallStart,
					Index:          slot,
					ToolCallID:     callID,
					ToolName:       name,
					ToolNamespace:  ns,
					OriginProtocol: ProtocolMessages,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ev)
				return false, emit(ev)

			default:
				if !sameDialect {
					return false, errors.New("unsupported upstream content block")
				}
				ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
				verifier.Observe(ev)
				return false, emit(ev)
			}

		case "content_block_delta":
			if !sameDialect && !started {
				return false, errors.New("missing message_start")
			}
			blk := openBlocks[e.Index]
			switch e.Delta.Type {
			case "thinking_delta":
				if !sameDialect && (blk == nil || blk.blockType != "thinking") {
					return false, errors.New("thinking delta outside an open thinking block")
				}
				if blk != nil {
					blk.thinking.WriteString(e.Delta.Thinking)
				}
				ev := CanonicalStreamEvent{
					Kind:           StreamEventReasoningDelta,
					Text:           e.Delta.Thinking,
					ReasoningKind:  ReasoningKindAnthropicThinking,
					OriginProtocol: ProtocolMessages,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ev)
				return false, emit(ev)

			case "signature_delta":
				if !sameDialect && (blk == nil || blk.blockType != "thinking") {
					return false, errors.New("thinking delta outside an open thinking block")
				}
				if blk != nil {
					blk.signature.WriteString(e.Delta.Signature)
				}
				if sameDialect {
					// 同协议流：延迟到 content_block_stop 时一次性封包为 tollarch:rs1: signature_delta 帧写出，防止泄漏裸签名分片。
					return false, nil
				}
				return false, nil

			case "text_delta":
				if !sameDialect && (blk == nil || blk.blockType != "text") {
					return false, errors.New("text delta outside an open text block")
				}
				ev := CanonicalStreamEvent{
					Kind:           StreamEventTextDelta,
					Text:           e.Delta.Text,
					OriginProtocol: ProtocolMessages,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ev)
				return false, emit(ev)

			case "input_json_delta":
				if !sameDialect && (blk == nil || blk.blockType != "tool_use") {
					return false, errors.New("delta for unknown upstream tool")
				}
				slot := 0
				if blk != nil {
					slot = blk.toolSlot
				}
				ev := CanonicalStreamEvent{
					Kind:           StreamEventToolCallDelta,
					Index:          slot,
					ArgumentsDelta: e.Delta.PartialJSON,
					OriginProtocol: ProtocolMessages,
					RawFrame:       slices.Clone(frame),
				}
				verifier.Observe(ev)
				return false, emit(ev)

			default:
				if !sameDialect {
					return false, errors.New("unsupported upstream content delta")
				}
				ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
				verifier.Observe(ev)
				return false, emit(ev)
			}

		case "content_block_stop":
			if !sameDialect && !started {
				return false, errors.New("missing message_start")
			}
			blk, exists := openBlocks[e.Index]
			if !sameDialect && !exists {
				return false, errors.New("stop for unknown upstream content block")
			}
			delete(openBlocks, e.Index)

			if blk != nil {
				switch blk.blockType {
				case "thinking":
					sig := blk.signature.String()
					sealed := sig
					if sig != "" && !IsReasoningEnvelope(sig) {
						if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
							ProviderFamily: "anthropic",
							ModelID:        lastModel,
							Kind:           ReasoningKindAnthropicThinking,
							Thinking:       blk.thinking.String(),
							RawData:        sig,
						}, ReasoningScopeFromContext(ctx)); sErr == nil {
							sealed = env
						}
					}
					rawOut := slices.Clone(frame)
					if sameDialect && sealed != "" {
						sigDeltaPayload, _ := marshalNoEscape(map[string]any{
							"type":  "content_block_delta",
							"index": e.Index,
							"delta": map[string]any{"type": "signature_delta", "signature": sealed},
						})
						var combined bytes.Buffer
						fmt.Fprintf(&combined, "event: content_block_delta\ndata: %s\n\n", sigDeltaPayload)
						combined.Write(frame)
						rawOut = combined.Bytes()
					}
					ev := CanonicalStreamEvent{
						Kind:            StreamEventReasoningDone,
						ReasoningKind:   ReasoningKindAnthropicThinking,
						SealedOrRawData: sealed,
						OriginProtocol:  ProtocolMessages,
						RawFrame:        rawOut,
					}
					verifier.Observe(ev)
					return false, emit(ev)

				case "redacted_thinking":
					ev := CanonicalStreamEvent{
						Kind:            StreamEventReasoningDone,
						ReasoningKind:   ReasoningKindAnthropicRedacted,
						SealedOrRawData: blk.redacted,
						OriginProtocol:  ProtocolMessages,
						RawFrame:        slices.Clone(frame),
					}
					verifier.Observe(ev)
					return false, emit(ev)

				case "tool_use":
					ev := CanonicalStreamEvent{
						Kind:           StreamEventToolCallDone,
						Index:          blk.toolSlot,
						ToolCallID:     blk.toolID,
						ToolName:       blk.toolName,
						ToolNamespace:  blk.toolNS,
						OriginProtocol: ProtocolMessages,
						RawFrame:       slices.Clone(frame),
					}
					verifier.Observe(ev)
					return false, emit(ev)
				}
			}
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)

		case "message_delta":
			if !sameDialect && !started {
				return false, errors.New("missing message_start")
			}
			if e.Delta.StopReason != "" {
				hasStopReason = true
				switch e.Delta.StopReason {
				case "end_turn", "stop_sequence":
					lastStop = StopEndTurn
				case "max_tokens", "model_context_window_exceeded":
					lastStop = StopMaxTokens
				case "tool_use":
					lastStop = StopToolCalls
				case "refusal":
					lastStop = StopContentFilter
				case "pause_turn":
					lastStop = StopPauseTurn
					if state != nil && state.OriginProtocol == ProtocolChat {
						return false, errors.New("unsupported upstream stop reason")
					}
				default:
					if !sameDialect {
						return false, errors.New("unsupported upstream stop reason")
					}
				}
			}
			totalUsage.update(e.Usage)
			ev := CanonicalStreamEvent{
				Kind:           StreamEventUsage,
				Usage:          totalUsage.toUsage(),
				OriginProtocol: ProtocolMessages,
				RawFrame:       slices.Clone(frame),
			}
			verifier.Observe(ev)
			return false, emit(ev)

		case "message_stop":
			if !sameDialect {
				if !started {
					return false, errors.New("missing message_start")
				}
				if len(openBlocks) != 0 {
					return false, errors.New("upstream message stopped with open content blocks")
				}
				if !hasStopReason {
					return false, errors.New("missing upstream finish reason")
				}
			}
			ev := CanonicalStreamEvent{
				Kind:           StreamEventTerminal,
				StopReason:     lastStop,
				Usage:          totalUsage.toUsage(),
				OriginProtocol: ProtocolMessages,
				RawFrame:       slices.Clone(frame),
			}
			verifier.Observe(ev)
			return true, emit(ev)

		default:
			if !sameDialect {
				return false, errors.New("unsupported upstream Messages event")
			}
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolMessages, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)
		}
	})
	usage, err := verifier.Finish(err)
	// The verifier keeps earlier counts when a snapshot omits them. Messages
	// also omits damaged counts until the provider corrects them.
	if totalUsage.badInput {
		delete(usage, "input_tokens")
	}
	if totalUsage.badOutput {
		delete(usage, "output_tokens")
	}
	if len(usage) == 0 {
		return nil, err
	}
	return usage, err
}

func patchAnthropicRedactedStartFrame(frame, data []byte, sealed string) []byte {
	var doc map[string]any
	if json.Unmarshal(data, &doc) != nil {
		return slices.Clone(frame)
	}
	cb, _ := doc["content_block"].(map[string]any)
	if cb == nil {
		return slices.Clone(frame)
	}
	cb["data"] = sealed
	b, err := marshalNoEscape(doc)
	if err != nil {
		return slices.Clone(frame)
	}
	return []byte(fmt.Sprintf("event: content_block_start\ndata: %s\n\n", b))
}

type messagesEncoderToolSlot struct {
	id        string
	name      string
	args      strings.Builder
	opened    bool
	closed    bool
	wireIndex int
}

type messagesIRStreamEncoder struct {
	w             http.ResponseWriter
	flusher       http.Flusher
	state         *IRCodecState
	msgID         string
	passthrough   bool
	started       bool
	sentTerminal  bool
	nextBlockIdx  int
	activeKind    string // "", "thinking", "text", "tool_use"
	activeWireIdx int
	activeTool    *messagesEncoderToolSlot
	toolsByIndex  map[int]*messagesEncoderToolSlot
	toolOrder     []*messagesEncoderToolSlot
	trailingText  strings.Builder
	sawTools      bool
	latestUsage   pricing.Usage
}

func (messagesProtocolCodec) NewStreamEncoder(w http.ResponseWriter, state *IRCodecState) IRStreamEncoder {
	fl, _ := w.(http.Flusher)
	return &messagesIRStreamEncoder{
		w:            w,
		flusher:      fl,
		state:        state,
		msgID:        fmt.Sprintf("msg_tollarch_%d", time.Now().UnixNano()),
		passthrough:  state != nil && state.OriginProtocol == ProtocolMessages && state.TargetProtocol == ProtocolMessages,
		toolsByIndex: map[int]*messagesEncoderToolSlot{},
	}
}

func (e *messagesIRStreamEncoder) writeRaw(raw []byte) error {
	out := raw
	if e.state != nil && e.state.PublicModel != "" {
		if projected := ProjectSSEFrame(raw, "anthropic", e.state.PublicModel); projected != nil {
			out = projected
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

func (e *messagesIRStreamEncoder) emit(name string, payload map[string]any) error {
	payload["type"] = name
	b, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(e.w, "event: %s\ndata: %s\n\n", name, b); err != nil {
		return err
	}
	if e.flusher != nil {
		e.flusher.Flush()
	}
	return nil
}

func (e *messagesIRStreamEncoder) ensureStarted() error {
	if e.started {
		return nil
	}
	e.started = true
	return e.emit("message_start", map[string]any{
		"message": map[string]any{
			"id":            e.msgID,
			"type":          "message",
			"role":          "assistant",
			"model":         e.state.modelName(),
			"content":       []any{},
			"stop_reason":   nil,
			"stop_sequence": nil,
			"usage":         messageUsage(e.latestUsage),
		},
	})
}

func (e *messagesIRStreamEncoder) closeActiveBlock() error {
	switch e.activeKind {
	case "":
		return nil
	case "thinking", "text":
		idx := e.activeWireIdx
		e.activeKind = ""
		return e.emit("content_block_stop", map[string]any{"index": idx})
	case "tool_use":
		tool := e.activeTool
		e.activeKind = ""
		e.activeTool = nil
		if tool != nil && !tool.closed {
			return e.finishToolSlot(tool)
		}
		return nil
	}
	return nil
}

func (e *messagesIRStreamEncoder) openToolSlot(slot *messagesEncoderToolSlot) error {
	if slot.opened || slot.closed {
		return nil
	}
	if err := e.closeActiveBlock(); err != nil {
		return err
	}
	slot.opened = true
	slot.wireIndex = e.nextBlockIdx
	e.nextBlockIdx++
	e.activeKind = "tool_use"
	e.activeWireIdx = slot.wireIndex
	e.activeTool = slot

	callID := slot.id
	if callID == "" {
		callID = fmt.Sprintf("toolu_tollarch_%d", slot.wireIndex)
	}
	callID = SanitizeToolCallID(callID)
	slot.id = callID

	if err := e.emit("content_block_start", map[string]any{
		"index": slot.wireIndex,
		"content_block": map[string]any{
			"type":  "tool_use",
			"id":    callID,
			"name":  slot.name,
			"input": map[string]any{},
		},
	}); err != nil {
		return err
	}
	if slot.args.Len() > 0 {
		if err := e.emit("content_block_delta", map[string]any{
			"index": slot.wireIndex,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": slot.args.String()},
		}); err != nil {
			return err
		}
	}
	return nil
}

func (e *messagesIRStreamEncoder) finishToolSlot(slot *messagesEncoderToolSlot) error {
	if slot == nil || slot.closed {
		return nil
	}
	if slot.name == "" {
		return errors.New("incomplete upstream tool call")
	}
	if !slot.opened {
		if err := e.openToolSlot(slot); err != nil {
			return err
		}
	}
	rawArgs := strings.TrimSpace(slot.args.String())
	if rawArgs == "" {
		if err := e.emit("content_block_delta", map[string]any{
			"index": slot.wireIndex,
			"delta": map[string]any{"type": "input_json_delta", "partial_json": "{}"},
		}); err != nil {
			return err
		}
	} else {
		var obj map[string]any
		if err := json.Unmarshal([]byte(rawArgs), &obj); err != nil || obj == nil {
			return errors.New("invalid upstream tool arguments")
		}
	}
	slot.closed = true
	if e.activeTool == slot {
		e.activeKind = ""
		e.activeTool = nil
	}
	return e.emit("content_block_stop", map[string]any{"index": slot.wireIndex})
}

func (e *messagesIRStreamEncoder) WriteEvent(ev CanonicalStreamEvent) error {
	if ev.Usage != nil {
		e.latestUsage = ev.Usage
	}
	if e.passthrough && ev.OriginProtocol == ProtocolMessages {
		if ev.Kind != StreamEventKeepAlive || len(ev.RawFrame) > 0 {
			e.started = true
		}
		if ev.Kind == StreamEventTerminal || ev.Kind == StreamEventError {
			e.sentTerminal = true
		}
		if len(ev.RawFrame) == 0 {
			return nil
		}
		return e.writeRaw(ev.RawFrame)
	}

	switch ev.Kind {
	case StreamEventKeepAlive, StreamEventUsage:
		return nil

	case StreamEventStart:
		if ev.ID != "" && !e.started {
			switch {
			case strings.HasPrefix(ev.ID, "msg_"):
				e.msgID = ev.ID
			case strings.HasPrefix(ev.ID, "resp_"):
				if cand := "msg_" + strings.TrimPrefix(ev.ID, "resp_"); cand != "msg_" {
					e.msgID = cand
				}
			case strings.HasPrefix(ev.ID, "chatcmpl-"):
				e.msgID = "msg_" + strings.TrimPrefix(ev.ID, "chatcmpl-")
			}
		}
		return e.ensureStarted()

	case StreamEventReasoningDelta:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if e.activeKind != "thinking" {
			if err := e.closeActiveBlock(); err != nil {
				return err
			}
			idx := e.nextBlockIdx
			e.nextBlockIdx++
			e.activeKind = "thinking"
			e.activeWireIdx = idx
			if err := e.emit("content_block_start", map[string]any{
				"index":         idx,
				"content_block": map[string]any{"type": "thinking", "thinking": ""},
			}); err != nil {
				return err
			}
		}
		if ev.Text == "" {
			return nil
		}
		return e.emit("content_block_delta", map[string]any{
			"index": e.activeWireIdx,
			"delta": map[string]any{"type": "thinking_delta", "thinking": ev.Text},
		})

	case StreamEventReasoningDone:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if e.activeKind == "thinking" {
			if ev.SealedOrRawData != "" {
				if err := e.emit("content_block_delta", map[string]any{
					"index": e.activeWireIdx,
					"delta": map[string]any{"type": "signature_delta", "signature": ev.SealedOrRawData},
				}); err != nil {
					return err
				}
			}
			return e.closeActiveBlock()
		}
		if ev.SealedOrRawData == "" {
			return nil
		}
		// An encrypted item without a summary has its own redacted block.
		if err := e.closeActiveBlock(); err != nil {
			return err
		}
		idx := e.nextBlockIdx
		e.nextBlockIdx++
		if err := e.emit("content_block_start", map[string]any{
			"index":         idx,
			"content_block": EmbedReasoningInMessages("", ev.SealedOrRawData, true),
		}); err != nil {
			return err
		}
		return e.emit("content_block_stop", map[string]any{"index": idx})

	case StreamEventTextDelta:
		if ev.Text == "" {
			return nil
		}
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if len(e.toolOrder) > 0 && e.activeKind == "tool_use" {
			if e.trailingText.Len()+len(ev.Text) > 1<<20 {
				return errors.New("buffered assistant content exceeds 1 MiB")
			}
			e.trailingText.WriteString(ev.Text)
			return nil
		}
		if e.activeKind != "text" {
			if err := e.closeActiveBlock(); err != nil {
				return err
			}
			idx := e.nextBlockIdx
			e.nextBlockIdx++
			e.activeKind = "text"
			e.activeWireIdx = idx
			if err := e.emit("content_block_start", map[string]any{
				"index":         idx,
				"content_block": map[string]any{"type": "text", "text": ""},
			}); err != nil {
				return err
			}
		}
		return e.emit("content_block_delta", map[string]any{
			"index": e.activeWireIdx,
			"delta": map[string]any{"type": "text_delta", "text": ev.Text},
		})

	case StreamEventToolCallStart:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		e.sawTools = true
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			slot = &messagesEncoderToolSlot{wireIndex: -1}
			e.toolsByIndex[ev.Index] = slot
			e.toolOrder = append(e.toolOrder, slot)
		}
		if ev.ToolCallID != "" {
			slot.id = ev.ToolCallID
		}
		if ev.ToolName != "" {
			name := ev.ToolName
			if ev.ToolNamespace != "" {
				name = FlattenNamespaceToolName(ev.ToolNamespace, ev.ToolName)
			}
			slot.name = name
		}
		if ev.ArgumentsDelta != "" {
			slot.args.WriteString(ev.ArgumentsDelta)
		}
		if !slot.opened && slot.name != "" && (e.activeKind != "tool_use" || e.activeTool == nil) {
			return e.openToolSlot(slot)
		}
		return nil

	case StreamEventToolCallDelta:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		e.sawTools = true
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			slot = &messagesEncoderToolSlot{wireIndex: -1}
			e.toolsByIndex[ev.Index] = slot
			e.toolOrder = append(e.toolOrder, slot)
		}
		if ev.ArgumentsDelta != "" {
			slot.args.WriteString(ev.ArgumentsDelta)
		}
		if slot.opened && e.activeTool == slot && ev.ArgumentsDelta != "" {
			return e.emit("content_block_delta", map[string]any{
				"index": slot.wireIndex,
				"delta": map[string]any{"type": "input_json_delta", "partial_json": ev.ArgumentsDelta},
			})
		}
		if !slot.opened && slot.name != "" && e.activeKind != "tool_use" {
			return e.openToolSlot(slot)
		}
		return nil

	case StreamEventToolCallDone:
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			return nil
		}
		if ev.ToolCallID != "" && slot.id == "" {
			slot.id = ev.ToolCallID
		}
		if ev.ToolName != "" && slot.name == "" {
			name := ev.ToolName
			if ev.ToolNamespace != "" {
				name = FlattenNamespaceToolName(ev.ToolNamespace, ev.ToolName)
			}
			slot.name = name
		}
		return e.finishToolSlot(slot)

	case StreamEventTerminal:
		if err := e.ensureStarted(); err != nil {
			return err
		}
		if err := e.closeActiveBlock(); err != nil {
			return err
		}
		for _, slot := range e.toolOrder {
			if !slot.closed {
				if err := e.finishToolSlot(slot); err != nil {
					return err
				}
			}
		}
		if e.trailingText.Len() > 0 {
			idx := e.nextBlockIdx
			e.nextBlockIdx++
			if err := e.emit("content_block_start", map[string]any{
				"index":         idx,
				"content_block": map[string]any{"type": "text", "text": ""},
			}); err != nil {
				return err
			}
			if err := e.emit("content_block_delta", map[string]any{
				"index": idx,
				"delta": map[string]any{"type": "text_delta", "text": e.trailingText.String()},
			}); err != nil {
				return err
			}
			if err := e.emit("content_block_stop", map[string]any{"index": idx}); err != nil {
				return err
			}
			e.trailingText.Reset()
		}

		stop := "end_turn"
		switch ev.StopReason {
		case StopMaxTokens, StopIncomplete:
			stop = "max_tokens"
		case StopContentFilter:
			stop = "refusal"
		case StopToolCalls:
			stop = "tool_use"
		case StopPauseTurn:
			stop = "pause_turn"
		default:
			if e.sawTools {
				stop = "tool_use"
			}
		}

		if err := e.emit("message_delta", map[string]any{
			"delta": map[string]any{"stop_reason": stop, "stop_sequence": nil},
			"usage": messageUsage(e.latestUsage),
		}); err != nil {
			return err
		}
		e.sentTerminal = true
		return e.emit("message_stop", map[string]any{})

	case StreamEventError:
		e.sentTerminal = true
		_, err := io.WriteString(e.w, anthropicStreamError)
		if e.flusher != nil {
			e.flusher.Flush()
		}
		return err
	}
	return nil
}

func (e *messagesIRStreamEncoder) Close(upstreamErr error) error {
	if upstreamErr != nil && e.started && !e.sentTerminal {
		e.sentTerminal = true
		if errors.Is(upstreamErr, ErrThinkingToolHistory) {
			failure, _ := json.Marshal(map[string]any{
				"type": "error",
				"error": map[string]string{
					"type":    "incompatible_tool_history",
					"message": ErrThinkingToolHistory.Error(),
				},
			})
			_, _ = fmt.Fprintf(e.w, "event: error\ndata: %s\n\n", failure)
		} else {
			_, _ = io.WriteString(e.w, anthropicStreamError)
		}
		if e.flusher != nil {
			e.flusher.Flush()
		}
	}
	return upstreamErr
}

// messagesEffortToIR maps Anthropic output_config.effort onto the canonical reasoning effort scale.
var messagesEffortToIR = map[string]string{"low": "low", "medium": "medium", "high": "high", "max": "xhigh"}

// decodeMessagesOutputConfig keeps output_config for same-dialect calls and carries
// a known effort across protocols. Any other output_config value stays a strict field.
func decodeMessagesOutputConfig(ir *CanonicalRequest, raw any) error {
	oc, ok := raw.(map[string]any)
	if !ok {
		return NewTranslationError("output_config must be an object")
	}
	ir.Ext.SafeFields["output_config"] = DeepCopyBody(oc)
	for k, v := range oc {
		if v == nil {
			continue
		}
		if k == "format" {
			if out := messagesOutputFormatToIR(v); out != nil {
				ir.Output = out
				continue
			}
		}
		s, _ := v.(string)
		effort, known := messagesEffortToIR[s]
		if k != "effort" || !known {
			// Same-dialect calls still pass these through untouched.
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    "output_config." + k,
				Feature: "output_config",
				Code:    "unsupported_feature",
			})
			continue
		}
		if ir.Sampling.Reasoning == nil {
			ir.Sampling.Reasoning = &IRReasoningConfig{Mode: "effort"}
		}
		if ir.Sampling.Reasoning.Mode != "disabled" {
			ir.Sampling.Reasoning.Effort = effort
		}
	}
	return nil
}

// messagesOutputFormatToIR reads output_config.format; only a json_schema
// format with an object schema maps onto the other dialects' structured output.
func messagesOutputFormatToIR(raw any) *IROutputContract {
	f, ok := raw.(map[string]any)
	if !ok || f["type"] != "json_schema" {
		return nil
	}
	schema, ok := f["schema"].(map[string]any)
	if !ok {
		return nil
	}
	for k, v := range f {
		if v != nil && k != "type" && k != "schema" {
			return nil
		}
	}
	return &IROutputContract{Kind: OutputJSONSchema, Schema: DeepCopyBody(schema)}
}

// upstreamUserIDMaxLen is the longest end-user identifier OpenAI accepts.
const upstreamUserIDMaxLen = 64

// upstreamUserID shortens an end-user identifier that OpenAI would reject to its
// SHA-256 hex digest, which keeps it stable per user and hides the original.
func upstreamUserID(id string) string {
	if len(id) <= upstreamUserIDMaxLen {
		return id
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}
