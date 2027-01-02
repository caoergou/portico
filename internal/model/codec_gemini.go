package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/pricing"
)

type geminiProtocolCodec struct{}

func init() {
	RegisterProtocolCodec(geminiProtocolCodec{})
}

func (geminiProtocolCodec) Protocol() Protocol { return ProtocolGemini }

func (c geminiProtocolCodec) DecodeRequest(body map[string]any, headers http.Header) (*CanonicalRequest, error) {
	return c.DecodeRequestWithOptions(body, headers, IRDecodeOptions{})
}

func (geminiProtocolCodec) DecodeRequestWithOptions(body map[string]any, _ http.Header, opts IRDecodeOptions) (*CanonicalRequest, error) {
	if body == nil {
		return nil, NewTranslationError("request body is required")
	}
	ir := &CanonicalRequest{
		OriginProtocol:     ProtocolGemini,
		IncludeStreamUsage: true,
		Ext: DialectExt{
			Origin:       ProtocolGemini,
			OriginVendor: opts.OriginVendor,
			Headers:      map[string]string{},
			SafeFields:   map[string]any{},
			VendorFields: map[string]any{},
		},
	}

	if mStr, ok := body["model"].(string); ok {
		ir.PublicModel = mStr
	}

	// S7 共享资源拦截：cachedContent / cached_content / fileData / 非白名单 tools / 嵌套 generateContentRequest。
	collectGeminiS7SharedRefs(body, &ir.ProhibitedStateRefs)

	for k, v := range body {
		if v == nil {
			continue
		}
		switch k {
		case "contents", "systemInstruction", "system_instruction",
			"generationConfig", "generation_config",
			"tools", "toolConfig", "tool_config":
		case "cachedContent", "cached_content":
		case "generateContentRequest", "generate_content_request":
			ir.Ext.SafeFields[k] = deepCopyValue(v)
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    k,
				Feature: "Gemini " + k,
				Code:    "unsupported_feature",
			})
		default:
			ir.Ext.SafeFields[k] = deepCopyValue(v)
			if slices.Contains(opts.VendorOnlyParams, k) {
				ir.Ext.VendorFields[k] = deepCopyValue(v)
			} else {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    k,
					Feature: "Gemini " + k,
					Code:    "unsupported_feature",
				})
			}
		}
	}

	// 解析嵌套 generateContentRequest 内携带的模态以便 ValidateIRS7AndModalities 统一校验。
	for _, nk := range []string{"generateContentRequest", "generate_content_request"} {
		if nested, ok := body[nk].(map[string]any); ok {
			nestedParts := extractGeminiModalitiesRecursive(nested)
			if len(nestedParts) > 0 && body["contents"] == nil {
				ir.Turns = append(ir.Turns, IRTurn{
					Role:  RoleUser,
					Parts: nestedParts,
					Ext:   DialectExt{Origin: ProtocolGemini, SafeFields: map[string]any{"_nested_only": true}},
				})
			}
		}
	}

	// systemInstruction / system_instruction
	if body["systemInstruction"] != nil || body["system_instruction"] != nil {
		sysParts, sysStrict, sysErr := decodeGeminiSystem(body)
		if sysErr != nil {
			return nil, sysErr
		}
		ir.System = sysParts
		ir.Ext.StrictFields = append(ir.Ext.StrictFields, sysStrict...)
	}

	// generationConfig / generation_config
	if err := decodeGeminiGenConfig(body, ir, opts); err != nil {
		return nil, err
	}

	// tools & toolConfig
	if body["tools"] != nil {
		tools, hosted, tStrict, tErr := decodeGeminiTools(body["tools"])
		if tErr != nil {
			return nil, tErr
		}
		ir.Tools = tools
		if hosted {
			ir.HasHostedTools = true
		}
		ir.Ext.StrictFields = append(ir.Ext.StrictFields, tStrict...)
	}
	if body["toolConfig"] != nil || body["tool_config"] != nil {
		tc, tcStrict, tcErr := decodeGeminiToolChoice(body)
		if tcErr != nil {
			return nil, tcErr
		}
		ir.ToolChoice = tc
		ir.Ext.StrictFields = append(ir.Ext.StrictFields, tcStrict...)
	}

	// contents
	if rawContents, hasC := body["contents"]; hasC && rawContents != nil {
		contents, ok := rawContents.([]any)
		if !ok || len(contents) == 0 {
			return nil, NewTranslationError("contents must contain at least one turn")
		}
		if err := decodeGeminiContents(contents, ir); err != nil {
			return nil, err
		}
	} else if len(ir.Turns) == 0 && ir.Ext.SafeFields["generateContentRequest"] == nil && ir.Ext.SafeFields["generate_content_request"] == nil {
		return nil, NewTranslationError("contents must contain at least one turn")
	}

	return ir, nil
}

func collectGeminiS7SharedRefs(body map[string]any, refs *[]string) {
	if body == nil {
		return
	}
	if _, present := body["cachedContent"]; present {
		*refs = append(*refs, "cachedContent")
	}
	if _, present := body["cached_content"]; present {
		*refs = append(*refs, "cached_content")
	}
	if rawTools, present := body["tools"]; present {
		tools, ok := rawTools.([]any)
		if !ok {
			*refs = append(*refs, "tools")
		} else {
			for _, item := range tools {
				tm, ok := item.(map[string]any)
				if !ok || len(tm) == 0 {
					*refs = append(*refs, "tools.entry")
					continue
				}
				for k := range tm {
					switch k {
					case "functionDeclarations", "function_declarations",
						"googleSearch", "google_search",
						"googleSearchRetrieval", "google_search_retrieval",
						"codeExecution", "code_execution",
						"urlContext", "url_context":
					default:
						*refs = append(*refs, "tools."+k)
					}
				}
			}
		}
	}
	for _, key := range []string{"contents", "systemInstruction", "system_instruction"} {
		collectGeminiFileDataRefs(body[key], refs)
	}
	for _, key := range []string{"generateContentRequest", "generate_content_request"} {
		rawNested, present := body[key]
		if !present || rawNested == nil {
			continue
		}
		nested, ok := rawNested.(map[string]any)
		if !ok {
			*refs = append(*refs, key)
			continue
		}
		collectGeminiS7SharedRefs(nested, refs)
	}
}

func collectGeminiFileDataRefs(raw any, refs *[]string) {
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			collectGeminiFileDataRefs(item, refs)
		}
	case map[string]any:
		if IsGeminiClip(v) {
			return // CheckIRClips decides about its address
		}
		if _, present := v["fileData"]; present {
			*refs = append(*refs, "fileData")
		}
		if _, present := v["file_data"]; present {
			*refs = append(*refs, "file_data")
		}
		for _, key := range []string{"parts", "functionResponse", "function_response"} {
			if child, ok := v[key]; ok {
				collectGeminiFileDataRefs(child, refs)
			}
		}
	}
}

// extractGeminiModalitiesRecursive leaves out what a tool takes and returns,
// which is data of the caller.
func extractGeminiModalitiesRecursive(raw any) []IRPart {
	var out []IRPart
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			out = append(out, extractGeminiModalitiesRecursive(item)...)
		}
	case map[string]any:
		var sig string
		if v["thoughtSignature"] != nil || v["thought_signature"] != nil {
			sig, _ = v["thoughtSignature"].(string)
			if sig == "" {
				sig, _ = v["thought_signature"].(string)
			}
			if sig == "" {
				sig = "raw_bound_gemini_sig"
			}
		}
		if mp, ok := geminiMediaPart(v); ok {
			mp.ThoughtSignature = sig
			out = append(out, mp)
		} else if sig != "" {
			txt, _ := v["text"].(string)
			out = append(out, IRPart{Kind: PartText, Text: txt, ThoughtSignature: sig})
		}
		for k, child := range v {
			if k != "response" && k != "args" {
				out = append(out, extractGeminiModalitiesRecursive(child)...)
			}
		}
	}
	return out
}

func geminiMediaPart(part map[string]any) (IRPart, bool) {
	if IsGeminiClip(part) {
		return clipPart(part, ProtocolGemini), true
	}
	blob, ok := geminiPartInline(part)
	if !ok {
		return IRPart{}, false
	}
	return geminiBlobToIRMediaPart(blob), true
}

func geminiBlobToIRMediaPart(blob geminiBlob) IRPart {
	lm := strings.ToLower(strings.TrimSpace(blob.MimeType))
	mod := IRModality(lm)
	switch {
	case strings.HasPrefix(lm, "image/"):
		mod = ModalityImage
	case strings.HasPrefix(lm, "audio/"):
		mod = ModalityAudio
	case lm == "application/pdf":
		mod = ModalityDocument
	default:
		// 其他非图像/音频/PDF 内联 MIME 保留原始标识，使带白名单策略的通道按非允许模态拦截。
		if mod == "" {
			mod = "unknown_inline_mime"
		}
	}
	return IRPart{
		Kind:       PartMedia,
		Modality:   mod,
		SourceKind: MediaSourceBase64,
		MIMEType:   blob.MimeType,
		Data:       blob.Data,
	}
}

func decodeGeminiSystem(body map[string]any) ([]IRPart, []IRStrictField, error) {
	raw, ok := body["systemInstruction"].(map[string]any)
	if !ok {
		raw, ok = body["system_instruction"].(map[string]any)
	}
	if !ok {
		return nil, nil, NewTranslationError("systemInstruction must be an object")
	}
	partsArr, _ := raw["parts"].([]any)
	var parts []IRPart
	var strict []IRStrictField
	for _, pr := range partsArr {
		pm, isMap := pr.(map[string]any)
		if !isMap {
			continue
		}
		var sig string
		if pm["thoughtSignature"] != nil || pm["thought_signature"] != nil || pm["thought"] == true {
			sig, _ = pm["thoughtSignature"].(string)
			if sig == "" {
				sig, _ = pm["thought_signature"].(string)
			}
			if (pm["thoughtSignature"] != nil || pm["thought_signature"] != nil) && sig == "" {
				sig = "raw_bound_gemini_sig"
			}
			strict = append(strict, IRStrictField{
				Name:    "systemInstruction.thought",
				Feature: "Gemini signed systemInstruction",
				Code:    "unsupported_feature",
			})
		}
		if mp, hasMedia := geminiMediaPart(pm); hasMedia {
			mp.ThoughtSignature = sig
			mp.Ext = DialectExt{
				Origin: ProtocolGemini,
				StrictFields: []IRStrictField{{
					Name:    "systemInstruction.inlineData",
					Feature: "Gemini systemInstruction inlineData",
					Code:    "unsupported_feature",
				}},
			}
			parts = append(parts, mp)
			continue
		}
		if s, isStr := pm["text"].(string); isStr {
			parts = append(parts, IRPart{Kind: PartText, Text: s, ThoughtSignature: sig})
			continue
		}
		if sig == "" && pm["thought"] != true {
			strict = append(strict, IRStrictField{
				Name:    "systemInstruction.part",
				Feature: "Gemini systemInstruction part",
				Code:    "unsupported_feature",
			})
		}
		parts = append(parts, geminiExtensionPart(pm, sig))
	}
	return parts, strict, nil
}

// Keep native-only parts in the inspected IR, with their signature visible
// to both routing and reasoning envelope normalization.
func geminiExtensionPart(part map[string]any, sig string) IRPart {
	// Caller fields, including names starting with an underscore, belong
	// inside the inspected payload. Keep signature metadata separate.
	payload := stripResponsesTurnPayloadKeys(part, "thoughtSignature", "thought_signature")
	fields := map[string]any{"gemini_part": payload, "_snake_signature": part["thought_signature"] != nil}
	return IRPart{
		Kind:             PartText,
		ThoughtSignature: sig,
		Ext:              DialectExt{Origin: ProtocolGemini, SafeFields: fields},
	}
}

func decodeGeminiGenConfig(body map[string]any, ir *CanonicalRequest, opts IRDecodeOptions) error {
	camel, hasCamel := body["generationConfig"].(map[string]any)
	snake, hasSnake := body["generation_config"].(map[string]any)
	if body["generationConfig"] != nil && !hasCamel {
		return NewTranslationError("generationConfig must be an object")
	}
	if body["generation_config"] != nil && !hasSnake {
		return NewTranslationError("generation_config must be an object")
	}
	if hasCamel && hasSnake {
		return NewTranslationError("specify only one of generationConfig or generation_config")
	}
	cfg := camel
	if hasSnake {
		cfg = snake
	}
	if cfg == nil {
		return nil
	}
	ir.Ext.SafeFields["raw_generation_config"] = DeepCopyBody(cfg)

	for k, v := range cfg {
		if v == nil {
			continue
		}
		switch k {
		case "temperature":
			if f, ok := toFloat64Ptr(v); ok {
				ir.Sampling.Temperature = f
			}
		case "topP", "top_p":
			if f, ok := toFloat64Ptr(v); ok {
				ir.Sampling.TopP = f
			}
		case "topK", "top_k":
			if lim, err := parsePositiveInt(v); err == nil {
				ir.Sampling.TopK = &lim
			}
		case "maxOutputTokens", "max_output_tokens":
			if lim, err := parsePositiveInt(v); err == nil {
				ir.Sampling.MaxOutputTokens = &lim
			}
		case "stopSequences", "stop_sequences":
			if arr, ok := v.([]any); ok {
				for _, item := range arr {
					if s, isStr := item.(string); isStr {
						ir.Sampling.StopSequences = append(ir.Sampling.StopSequences, s)
					}
				}
			}
		case "presencePenalty", "presence_penalty":
			if f, ok := toFloat64Ptr(v); ok {
				ir.Sampling.PresencePenalty = f
			}
		case "frequencyPenalty", "frequency_penalty":
			if f, ok := toFloat64Ptr(v); ok {
				ir.Sampling.FrequencyPenalty = f
			}
		case "seed":
			if s, ok := toInt64Ptr(v); ok {
				ir.Sampling.Seed = s
			}
		case "candidateCount", "candidate_count":
			if !isNumericOne(v) {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "generationConfig." + k,
					Feature: "Gemini candidateCount other than 1",
					Code:    "unsupported_feature",
				})
			}
		default:
			if slices.Contains(opts.VendorOnlyParams, "generationConfig."+k) {
				ir.Ext.VendorFields["generationConfig."+k] = deepCopyValue(v)
			} else {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "generationConfig." + k,
					Feature: "Gemini generationConfig." + k,
					Code:    "unsupported_feature",
				})
			}
		}
	}
	return nil
}

func decodeGeminiTools(raw any) ([]IRTool, bool, []IRStrictField, error) {
	arr, ok := raw.([]any)
	if !ok {
		return nil, false, nil, NewTranslationError("Gemini tools must be an array")
	}
	var out []IRTool
	var strict []IRStrictField
	hosted := false

	for _, item := range arr {
		tm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		decls, hasDecls := tm["functionDeclarations"].([]any)
		if !hasDecls {
			decls, hasDecls = tm["function_declarations"].([]any)
		}
		if hasDecls && len(tm) == 1 {
			for _, dRaw := range decls {
				decl, isMap := dRaw.(map[string]any)
				if !isMap {
					continue
				}
				name, _ := decl["name"].(string)
				if name == "" {
					return nil, false, nil, NewTranslationError("Gemini functionDeclaration requires a name")
				}
				desc, _ := decl["description"].(string)
				params, _ := decl["parameters"].(map[string]any)
				out = append(out, IRTool{
					Kind:        ToolKindFunction,
					Name:        name,
					Description: desc,
					Parameters:  DeepCopyBody(params),
					Ext:         DialectExt{Origin: ProtocolGemini, SafeFields: DeepCopyBody(decl)},
				})
			}
			continue
		}
		// 其余 Gemini 原生服务端工具（googleSearch, codeExecution, urlContext 等）同协议保留，跨协议拒绝。
		hosted = true
		strict = append(strict, IRStrictField{
			Name:    "tools",
			Feature: "Gemini non-function tools",
			Code:    "unsupported_feature",
		})
		for k := range tm {
			switch k {
			case "googleSearch", "google_search", "googleSearchRetrieval", "google_search_retrieval":
				out = append(out, IRTool{Kind: ToolKindWebSearch, Name: k, Ext: DialectExt{Origin: ProtocolGemini, SafeFields: DeepCopyBody(tm)}})
			case "codeExecution", "code_execution":
				out = append(out, IRTool{Kind: ToolKindCodeExecution, Name: k, Ext: DialectExt{Origin: ProtocolGemini, SafeFields: DeepCopyBody(tm)}})
			case "urlContext", "url_context":
				out = append(out, IRTool{Kind: ToolKindURLContext, Name: k, Ext: DialectExt{Origin: ProtocolGemini, SafeFields: DeepCopyBody(tm)}})
			default:
				out = append(out, IRTool{Kind: ToolKindHostedOther, Name: k, Ext: DialectExt{Origin: ProtocolGemini, SafeFields: DeepCopyBody(tm)}})
			}
			break
		}
	}
	return out, hosted, strict, nil
}

func decodeGeminiToolChoice(body map[string]any) (*IRToolChoice, []IRStrictField, error) {
	raw, ok := body["toolConfig"].(map[string]any)
	if !ok {
		raw, ok = body["tool_config"].(map[string]any)
	}
	if !ok {
		return nil, nil, NewTranslationError("toolConfig must be an object")
	}
	var strict []IRStrictField
	for k, v := range raw {
		if v != nil && k != "functionCallingConfig" && k != "function_calling_config" {
			strict = append(strict, IRStrictField{
				Name:    "toolConfig." + k,
				Feature: "Gemini toolConfig." + k,
				Code:    "unsupported_feature",
			})
		}
	}
	fcc, ok := raw["functionCallingConfig"].(map[string]any)
	if !ok {
		fcc, ok = raw["function_calling_config"].(map[string]any)
	}
	if !ok {
		return nil, strict, nil
	}
	mode, _ := fcc["mode"].(string)
	var allowedNames []string
	if namesRaw, hasN := fcc["allowedFunctionNames"].([]any); hasN {
		for _, n := range namesRaw {
			if s, isStr := n.(string); isStr && s != "" {
				allowedNames = append(allowedNames, s)
			}
		}
	} else if namesRaw, hasN := fcc["allowed_function_names"].([]any); hasN {
		for _, n := range namesRaw {
			if s, isStr := n.(string); isStr && s != "" {
				allowedNames = append(allowedNames, s)
			}
		}
	}
	switch strings.ToUpper(mode) {
	case "", "AUTO":
		if len(allowedNames) > 0 {
			strict = append(strict, IRStrictField{
				Name:    "toolConfig.allowedFunctionNames",
				Feature: "Gemini allowedFunctionNames with AUTO mode",
				Code:    "unsupported_feature",
			})
		}
		return &IRToolChoice{Mode: "auto"}, strict, nil
	case "NONE":
		return &IRToolChoice{Mode: "none"}, strict, nil
	case "ANY", "VALIDATED":
		if strings.ToUpper(mode) == "VALIDATED" {
			strict = append(strict, IRStrictField{
				Name:    "functionCallingConfig.mode",
				Feature: "Gemini functionCallingConfig.mode",
				Code:    "unsupported_feature",
			})
		}
		if len(allowedNames) == 1 {
			return &IRToolChoice{Mode: "tool", Name: allowedNames[0]}, strict, nil
		}
		if len(allowedNames) > 1 {
			strict = append(strict, IRStrictField{
				Name:    "toolConfig.allowedFunctionNames",
				Feature: "Gemini multi-tool allowedFunctionNames",
				Code:    "unsupported_feature",
			})
		}
		return &IRToolChoice{Mode: "required"}, strict, nil
	default:
		strict = append(strict, IRStrictField{
			Name:    "functionCallingConfig.mode",
			Feature: "Gemini functionCallingConfig.mode",
			Code:    "unsupported_feature",
		})
		return &IRToolChoice{Mode: mode}, strict, nil
	}
}

func decodeGeminiContents(contents []any, ir *CanonicalRequest) error {
	callIDs := map[string]string{}
	for _, rawC := range contents {
		cm, ok := rawC.(map[string]any)
		if !ok {
			return NewTranslationError("each content turn must be an object")
		}
		roleStr, _ := cm["role"].(string)
		irRole := RoleUser
		switch roleStr {
		case "user":
			irRole = RoleUser
		case "model":
			irRole = RoleAssistant
		default:
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    "contents.role",
				Feature: "Gemini content role " + roleStr,
				Code:    "unsupported_feature",
			})
		}

		partsArr, _ := cm["parts"].([]any)
		var mainParts []IRPart
		var toolResultParts []IRPart

		for _, pr := range partsArr {
			part, isMap := pr.(map[string]any)
			if !isMap {
				continue
			}
			sig, _ := part["thoughtSignature"].(string)
			if sig == "" {
				sig, _ = part["thought_signature"].(string)
			}
			if part["thoughtSignature"] != nil || part["thought_signature"] != nil {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "thoughtSignature",
					Feature: "Gemini thoughtSignature",
					Code:    "unsupported_feature",
				})
				if sig == "" {
					sig = "raw_bound_gemini_sig"
				}
			}
			if IsGeminiClip(part) {
				mp := clipPart(part, ProtocolGemini)
				mp.ThoughtSignature = sig
				mainParts = append(mainParts, mp)
				continue
			}
			if part["executableCode"] != nil || part["executable_code"] != nil || part["codeExecutionResult"] != nil || part["code_execution_result"] != nil {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "executableCode",
					Feature: "Gemini code execution parts",
					Code:    "unsupported_feature",
				})
				mainParts = append(mainParts, geminiExtensionPart(part, sig))
				continue
			}

			if part["thought"] == true {
				ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
					Name:    "thought",
					Feature: "Gemini thought parts",
					Code:    "unsupported_feature",
				})
				txt, _ := part["text"].(string)
				mainParts = append(mainParts, IRPart{
					Kind:            PartReasoning,
					Thinking:        txt,
					CarrierKind:     ReasoningKindGeminiThoughtSig,
					SealedOrRawData: sig,
					Ext:             DialectExt{Origin: ProtocolGemini, SafeFields: stripResponsesTurnPayloadKeys(part, "text", "thoughtSignature", "thought_signature")},
				})
				continue
			}

			fc, hasFC := part["functionCall"].(map[string]any)
			if !hasFC {
				fc, hasFC = part["function_call"].(map[string]any)
			}
			if hasFC {
				name, _ := fc["name"].(string)
				if name == "" {
					return NewTranslationError("Gemini functionCall requires a name")
				}
				id, _ := fc["id"].(string)
				hasOrigID := id != ""
				if !hasOrigID {
					id = geminiCallID(len(callIDs))
				}
				callIDs[name] = id
				argsMap, _ := fc["args"].(map[string]any)
				if argsMap == nil {
					argsMap = map[string]any{}
				}
				argRaw, _ := json.Marshal(argsMap)
				mainParts = append(mainParts, IRPart{
					Kind:             PartToolCall,
					ID:               id,
					Name:             name,
					ArgumentsJSON:    string(argRaw),
					ThoughtSignature: sig,
					Ext:              DialectExt{Origin: ProtocolGemini, SafeFields: map[string]any{"_had_id": hasOrigID}},
				})
				continue
			}
			fr, hasFR := part["functionResponse"].(map[string]any)
			if !hasFR {
				fr, hasFR = part["function_response"].(map[string]any)
			}
			if hasFR {
				name, _ := fr["name"].(string)
				id, found := callIDs[name]
				if !found {
					if rawID, isStr := fr["id"].(string); isStr && rawID != "" {
						id = rawID
					} else {
						id = firstNonEmpty(name, "gemini_unmatched_call")
						ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
							Name:   "contents.functionResponse",
							Code:   "invalid_request_error",
							Reason: "Gemini functionResponse references an unknown functionCall",
						})
					}
				}
				respRaw, _ := json.Marshal(fr["response"])
				nestedParts := extractGeminiModalitiesRecursive(fr["parts"])
				toolResultParts = append(toolResultParts, IRPart{
					Kind:             PartToolResult,
					ToolCallID:       id,
					ToolName:         name,
					Text:             string(respRaw),
					Content:          nestedParts,
					ThoughtSignature: sig,
					Ext:              DialectExt{Origin: ProtocolGemini, SafeFields: DeepCopyBody(fr)},
				})
				continue
			}
			if blob, hasBlob := geminiPartInline(part); hasBlob {
				mp := geminiBlobToIRMediaPart(blob)
				mp.ThoughtSignature = sig
				mainParts = append(mainParts, mp)
				continue
			}
			if s, isStr := part["text"].(string); isStr {
				mainParts = append(mainParts, IRPart{
					Kind:             PartText,
					Text:             s,
					ThoughtSignature: sig,
				})
				continue
			}
			if part["fileData"] != nil || part["file_data"] != nil {
				continue
			}
			ir.Ext.StrictFields = append(ir.Ext.StrictFields, IRStrictField{
				Name:    "part",
				Feature: "Gemini content part",
				Code:    "unsupported_feature",
			})
			mainParts = append(mainParts, geminiExtensionPart(part, sig))
		}

		if len(mainParts) > 0 {
			ir.Turns = append(ir.Turns, IRTurn{
				Role:  irRole,
				Parts: mainParts,
				Ext:   DialectExt{Origin: ProtocolGemini, SafeFields: map[string]any{"_orig_role": roleStr}},
			})
		}
		if len(toolResultParts) > 0 {
			ir.Turns = append(ir.Turns, IRTurn{
				Role:  RoleTool,
				Parts: toolResultParts,
				Ext:   DialectExt{Origin: ProtocolGemini, SafeFields: map[string]any{"_orig_role": roleStr}},
			})
		}
	}
	return nil
}

func (geminiProtocolCodec) EncodeRequest(ir *CanonicalRequest, opts IREncodeOptions) (*IREncodedPlan, error) {
	if ir == nil {
		return nil, NewTranslationError("nil canonical request")
	}
	ir, err := resolveDeferredTools(ir)
	if err != nil {
		return nil, err
	}
	warns, err := ArbitrateDialectExt(ir.Ext, ProtocolGemini, opts.AllowedParams...)
	if err != nil {
		return nil, err
	}

	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}
	nsCodec := NewNamespaceToolCodec()
	idCodec := NewToolIDCodec()

	// 同协议 Gemini -> Gemini：无损保留原生配置与结构，同时应用脱敏后的文本/参数及解封后的 thoughtSignature。
	if ir.OriginProtocol == ProtocolGemini {
		out, sameWarns, sameErr := encodeSameDialectGeminiRequest(ir)
		if sameErr != nil {
			return nil, sameErr
		}
		for _, sw := range sameWarns {
			warns = appendUniqueWarning(warns, sw)
		}
		return &IREncodedPlan{
			Body: out,
			State: &IRCodecState{
				OriginProtocol:      ir.OriginProtocol,
				TargetProtocol:      ProtocolGemini,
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

	// 跨协议 -> Gemini 预检防线。
	if ir.OriginProtocol == ProtocolResponses && len(ir.ProhibitedStateRefs) > 0 {
		return nil, NewTranslationError("cannot translate " + ir.ProhibitedStateRefs[0] + " to Gemini")
	}
	if ir.Sampling.Reasoning != nil || (ir.OriginProtocol == ProtocolMessages && ir.Ext.SafeFields["raw_thinking"] != nil) {
		return nil, NewTranslationError("cannot translate reasoning to Gemini")
	}
	if ir.Sampling.ParallelToolCalls != nil && !*ir.Sampling.ParallelToolCalls {
		return nil, NewTranslationError("cannot translate parallel_tool_calls=false to Gemini")
	}
	if ir.User != "" || len(ir.Metadata) > 0 {
		return nil, NewTranslationError("cannot translate metadata to Gemini")
	}
	if ir.Output != nil && ir.Output.Kind != OutputText && ir.OriginProtocol != ProtocolDecision {
		return nil, NewTranslationError("cannot translate structured output to Gemini")
	}

	out := map[string]any{}
	gen := map[string]any{}
	if ir.Sampling.MaxOutputTokens != nil {
		gen["maxOutputTokens"] = *ir.Sampling.MaxOutputTokens
	}
	if ir.Sampling.Temperature != nil {
		gen["temperature"] = *ir.Sampling.Temperature
	}
	if ir.Sampling.TopP != nil {
		gen["topP"] = *ir.Sampling.TopP
	}
	if ir.Sampling.PresencePenalty != nil {
		gen["presencePenalty"] = *ir.Sampling.PresencePenalty
	}
	if ir.Sampling.FrequencyPenalty != nil {
		gen["frequencyPenalty"] = *ir.Sampling.FrequencyPenalty
	}
	if ir.Sampling.Seed != nil {
		gen["seed"] = *ir.Sampling.Seed
	}
	if len(ir.Sampling.StopSequences) > 0 {
		gen["stopSequences"] = slices.Clone(ir.Sampling.StopSequences)
	}
	if ir.OriginProtocol == ProtocolDecision {
		gen["responseMimeType"] = "application/json"
	}

	if len(ir.System) > 0 {
		var sysParts []geminiPart
		for _, sp := range ir.System {
			if sp.Cache != nil {
				warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
			}
			if len(sp.Citations) > 0 {
				return nil, NewTranslationError("cannot translate text.citations to Gemini")
			}
			if sp.Kind != PartText {
				return nil, NewTranslationError("cannot translate non-text system content to Gemini")
			}
			if sp.Text != "" {
				sysParts = append(sysParts, geminiPart{Text: sp.Text})
			}
		}
		if len(sysParts) > 0 {
			out["systemInstruction"] = geminiContent{Parts: sysParts}
		}
	}

	var contents []geminiContent
	callNames := map[string]string{}
	appendContent := func(grole string, parts []geminiPart) {
		if len(parts) == 0 {
			return
		}
		if len(contents) > 0 && contents[len(contents)-1].Role == grole {
			last := &contents[len(contents)-1]
			last.Parts = append(last.Parts, parts...)
		} else {
			contents = append(contents, geminiContent{Role: grole, Parts: parts})
		}
	}

	for _, turn := range ir.Turns {
		switch turn.Role {
		case RoleUser:
			var gparts []geminiPart
			for _, p := range turn.Parts {
				if p.Cache != nil {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				switch p.Kind {
				case PartText:
					if len(p.Citations) > 0 {
						return nil, NewTranslationError("cannot translate text.citations to Gemini")
					}
					if p.Text != "" {
						gparts = append(gparts, geminiPart{Text: p.Text})
					}
				case PartMedia:
					if p.Modality != ModalityImage {
						return nil, NewTranslationError("cannot translate " + string(p.Modality) + " content to Gemini")
					}
					if ir.OriginProtocol == ProtocolChat && p.Detail != "" {
						return nil, NewTranslationError("cannot translate image_url.detail to Gemini")
					}
					if p.SourceKind != MediaSourceBase64 || p.MIMEType == "" || p.Data == "" {
						return nil, NewTranslationError("cannot translate image URL to Gemini: image must be an inline data URL")
					}
					gparts = append(gparts, geminiPart{InlineData: &geminiBlob{MimeType: p.MIMEType, Data: p.Data}})
				default:
					return nil, NewTranslationError("cannot translate " + string(p.Kind) + " content to Gemini")
				}
			}
			if len(gparts) == 0 {
				return nil, NewTranslationError("empty user message")
			}
			appendContent("user", gparts)

		case RoleAssistant:
			var gparts []geminiPart
			sawStrippedReasoning := false
			for _, p := range turn.Parts {
				if p.Cache != nil {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				switch p.Kind {
				case PartReasoning:
					if ir.OriginProtocol == ProtocolChat {
						field := "reasoning_content"
						if f, ok := p.Ext.SafeFields["field"].(string); ok && f != "" {
							field = f
						}
						return nil, NewTranslationError("cannot translate message." + field + " to Gemini")
					}
					if ir.OriginProtocol == ProtocolMessages && p.SealedOrRawData != "" && !IsReasoningEnvelope(p.SealedOrRawData) {
						return nil, NewTranslationError("cannot translate thinking content to Gemini")
					}
					if IsReasoningEnvelope(p.SealedOrRawData) {
						warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
					}
					sawStrippedReasoning = true

				case PartText:
					if len(p.Citations) > 0 {
						return nil, NewTranslationError("cannot translate text.citations to Gemini")
					}
					if p.Text != "" {
						gparts = append(gparts, geminiPart{Text: p.Text})
					}

				case PartMedia:
					return nil, NewTranslationError("cannot translate assistant media content to Gemini")

				case PartToolCall:
					if p.ServerToolKind != "" {
						return nil, NewTranslationError("cannot translate " + p.ServerToolKind + " content to Gemini")
					}
					wireName := p.Name
					if p.Namespace != "" {
						wireName = FlattenNamespaceToolName(p.Namespace, p.Name)
					}
					if p.ID == "" || wireName == "" {
						return nil, NewTranslationError("tool call requires id and name")
					}
					var inputObj map[string]any
					if p.IsCustom && strings.TrimSpace(p.ArgumentsJSON) == "" {
						inputObj = map[string]any{"input": p.CustomInput}
					} else {
						if err := json.Unmarshal([]byte(p.ArgumentsJSON), &inputObj); err != nil || inputObj == nil {
							return nil, NewTranslationError("invalid function tool call arguments")
						}
					}
					argRaw, _ := json.Marshal(inputObj)
					gparts = append(gparts, geminiPart{FunctionCall: &geminiFunctionCall{ID: p.ID, Name: wireName, Args: argRaw}})
					callNames[p.ID] = wireName
				}
			}
			if len(gparts) == 0 && !sawStrippedReasoning {
				return nil, NewTranslationError("empty assistant message")
			}
			appendContent("model", gparts)

		case RoleTool:
			var gparts []geminiPart
			for _, p := range turn.Parts {
				if p.Kind != PartToolResult {
					continue
				}
				if p.Cache != nil {
					warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
				}
				if p.IsError && ir.OriginProtocol == ProtocolMessages {
					return nil, NewTranslationError("cannot translate tool_result.is_error to Gemini")
				}
				for _, sp := range p.Content {
					if sp.Kind == PartMedia {
						return nil, NewTranslationError("cannot translate tool output media to Gemini")
					}
				}
				if p.ToolCallID == "" {
					return nil, NewTranslationError("tool message requires tool_call_id")
				}
				name, ok := callNames[p.ToolCallID]
				if !ok {
					return nil, NewTranslationError("tool message references an unknown tool_call_id")
				}
				respRaw, _ := json.Marshal(geminiResponseObject(p.Text))
				gparts = append(gparts, geminiPart{FunctionResponse: &geminiFunctionResponse{ID: p.ToolCallID, Name: name, Response: respRaw}})
			}
			appendContent("user", gparts)
		}
	}

	if len(contents) == 0 {
		return nil, NewTranslationError("conversation must contain at least one turn")
	}
	out["contents"] = contents
	if len(gen) > 0 {
		out["generationConfig"] = gen
	}

	// Tools & toolConfig
	if len(ir.Tools) > 0 {
		decls, toolWarns, tErr := encodeIRToolsToGemini(ir.Tools, nsCodec, ir.OriginProtocol)
		if tErr != nil {
			return nil, tErr
		}
		for _, tw := range toolWarns {
			warns = appendUniqueWarning(warns, tw)
		}
		if len(decls) > 0 {
			out["tools"] = []any{map[string]any{"functionDeclarations": decls}}
		}
	}
	if ir.ToolChoice != nil {
		tcMap, tcErr := encodeIRToolChoiceToGemini(ir.ToolChoice, ir.OriginProtocol)
		if tcErr != nil {
			return nil, tcErr
		}
		if len(tcMap) > 0 {
			out["toolConfig"] = map[string]any{"functionCallingConfig": tcMap}
		}
	}

	normBody, normErr := normalizeGeminiBody(out)
	if normErr != nil {
		return nil, normErr
	}

	return &IREncodedPlan{
		Body: normBody,
		State: &IRCodecState{
			OriginProtocol:      ir.OriginProtocol,
			TargetProtocol:      ProtocolGemini,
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

func encodeGeminiMedia(p IRPart) map[string]any {
	if p.Clip != nil {
		return withGeminiSignature(DeepCopyBody(p.Clip), p)
	}
	part := map[string]any{"inlineData": map[string]any{"mimeType": p.MIMEType, "data": p.Data}}
	return withGeminiSignature(part, p)
}

func encodeGeminiTextPart(p IRPart) map[string]any {
	part := map[string]any{"text": p.Text}
	if payload, ok := p.Ext.SafeFields["gemini_part"].(map[string]any); ok {
		part = DeepCopyBody(payload)
	}
	return withGeminiSignature(part, p)
}

func withGeminiSignature(part map[string]any, p IRPart) map[string]any {
	signature := p.ThoughtSignature
	key := "thoughtSignature"
	if part["thought_signature"] != nil || p.Ext.SafeFields["_snake_signature"] == true {
		key = "thought_signature"
	}
	// Never replay an envelope from before normalization.
	delete(part, "thought_signature")
	delete(part, "thoughtSignature")
	if signature != "" && signature != "raw_bound_gemini_sig" && !IsReasoningEnvelope(signature) {
		part[key] = signature
	}
	return part
}

func encodeSameDialectGeminiRequest(ir *CanonicalRequest) (map[string]any, []string, error) {
	out := map[string]any{}
	var warns []string
	for k, v := range ir.Ext.SafeFields {
		if k == "raw_generation_config" {
			out["generationConfig"] = deepCopyValue(v)
			continue
		}
		out[k] = deepCopyValue(v)
	}
	if len(ir.System) > 0 {
		var spList []any
		for _, sp := range ir.System {
			switch sp.Kind {
			case PartText:
				spList = append(spList, encodeGeminiTextPart(sp))
			case PartMedia:
				spList = append(spList, encodeGeminiMedia(sp))
			}
		}
		if len(spList) > 0 {
			out["systemInstruction"] = map[string]any{"parts": spList}
		}
	}

	var contents []any
	for _, turn := range ir.Turns {
		if turn.Ext.SafeFields["_nested_only"] == true {
			continue
		}
		grole, _ := turn.Ext.SafeFields["_orig_role"].(string)
		if grole == "" {
			if turn.Role == RoleAssistant {
				grole = "model"
			} else {
				grole = "user"
			}
		}
		var parts []any
		for _, p := range turn.Parts {
			switch p.Kind {
			case PartReasoning:
				pm := map[string]any{"thought": true, "text": p.Thinking}
				if p.Ext.SafeFields != nil {
					for k, v := range p.Ext.SafeFields {
						pm[k] = deepCopyValue(v)
					}
					pm["text"] = p.Thinking
				}
				if p.SealedOrRawData != "" && p.SealedOrRawData != "raw_bound_gemini_sig" {
					if IsReasoningEnvelope(p.SealedOrRawData) {
						warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
					} else {
						pm["thoughtSignature"] = p.SealedOrRawData
					}
				}
				parts = append(parts, pm)

			case PartText:
				parts = append(parts, encodeGeminiTextPart(p))

			case PartMedia:
				parts = append(parts, encodeGeminiMedia(p))

			case PartToolCall:
				var argsMap map[string]any
				if p.ArgumentsJSON != "" {
					if err := json.Unmarshal([]byte(p.ArgumentsJSON), &argsMap); err != nil {
						return nil, nil, NewTranslationError("tool call arguments are not a JSON object")
					}
				}
				if argsMap == nil {
					argsMap = map[string]any{}
				}
				fc := map[string]any{"name": p.Name, "args": argsMap}
				if p.Ext.SafeFields["_had_id"] == true && p.ID != "" {
					fc["id"] = p.ID
				}
				pm := map[string]any{"functionCall": fc}
				if p.ThoughtSignature != "" && p.ThoughtSignature != "raw_bound_gemini_sig" {
					if IsReasoningEnvelope(p.ThoughtSignature) {
						warns = appendUniqueWarning(warns, WarnStrippedForeignReasoningEnvelope)
					} else {
						pm["thoughtSignature"] = p.ThoughtSignature
					}
				}
				parts = append(parts, pm)

			case PartToolResult:
				if p.Ext.SafeFields != nil {
					fr := DeepCopyBody(p.Ext.SafeFields)
					var respObj any
					// fr still holds the response as received, so it cannot stand in for one that no longer parses.
					if p.Text != "" {
						if err := json.Unmarshal([]byte(p.Text), &respObj); err != nil {
							return nil, nil, NewTranslationError("tool result is not valid JSON")
						}
					}
					if respObj != nil {
						fr["response"] = respObj
					}
					parts = append(parts, map[string]any{"functionResponse": fr})
				} else {
					parts = append(parts, map[string]any{
						"functionResponse": map[string]any{
							"name":     p.ToolName,
							"response": geminiResponseObject(p.Text),
						},
					})
				}
			}
		}
		if len(parts) == 0 {
			continue
		}
		if len(contents) > 0 {
			prev := contents[len(contents)-1].(map[string]any)
			if prev["role"] == grole && turn.Role == RoleTool {
				prev["parts"] = append(prev["parts"].([]any), parts...)
				continue
			}
		}
		cm := map[string]any{"parts": parts}
		if grole != "" {
			cm["role"] = grole
		}
		contents = append(contents, cm)
	}
	if len(contents) > 0 {
		out["contents"] = contents
	}

	if len(ir.Tools) > 0 {
		var toolEntries []any
		var fnDecls []any
		for _, t := range ir.Tools {
			if t.Kind == ToolKindFunction {
				if t.Ext.SafeFields != nil {
					fnDecls = append(fnDecls, DeepCopyBody(t.Ext.SafeFields))
				} else {
					d := map[string]any{"name": t.Name, "parameters": t.Parameters}
					if t.Description != "" {
						d["description"] = t.Description
					}
					fnDecls = append(fnDecls, d)
				}
			} else if t.Ext.SafeFields != nil {
				if len(fnDecls) > 0 {
					toolEntries = append(toolEntries, map[string]any{"functionDeclarations": fnDecls})
					fnDecls = nil
				}
				toolEntries = append(toolEntries, DeepCopyBody(t.Ext.SafeFields))
			}
		}
		if len(fnDecls) > 0 {
			toolEntries = append(toolEntries, map[string]any{"functionDeclarations": fnDecls})
		}
		if len(toolEntries) > 0 {
			out["tools"] = toolEntries
		}
	}
	if ir.ToolChoice != nil {
		if fcc, err := encodeIRToolChoiceToGemini(ir.ToolChoice, ProtocolGemini); err == nil && len(fcc) > 0 {
			out["toolConfig"] = map[string]any{"functionCallingConfig": fcc}
		}
	}
	return out, warns, nil
}

func encodeIRToolsToGemini(tools []IRTool, nsCodec *NamespaceToolCodec, origin Protocol) ([]map[string]any, []string, error) {
	var decls []map[string]any
	var warns []string
	var copiedBytes int
	var walk func(list []IRTool, nsPrefix, nsDesc string) error
	walk = func(list []IRTool, nsPrefix, nsDesc string) error {
		for _, t := range list {
			if t.Cache != nil {
				warns = appendUniqueWarning(warns, WarnStrippedUnsupportedCacheControl)
			}
			for _, sf := range t.Ext.StrictFields {
				return NewTranslationError("cannot translate " + firstNonEmpty(sf.Feature, sf.Name) + " to Gemini")
			}
			switch t.Kind {
			case ToolKindNamespace:
				if t.Name == "" {
					return NewTranslationError("namespace tool requires a name")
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
					return NewTranslationError("cannot translate non-function tools to Gemini")
				}
				if origin == ProtocolChat && t.Strict != nil && *t.Strict {
					return NewTranslationError("cannot translate strict function schema enforcement to Gemini")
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
				compiled, scWarns := CompileToolSchema(t.Parameters, "gemini")
				for _, sw := range scWarns {
					warns = appendUniqueWarning(warns, sw)
				}
				d := map[string]any{"name": wireName, "parameters": compiled}
				if desc != "" {
					d["description"] = desc
				}
				decls = append(decls, d)

			case ToolKindCustom:
				if origin != ProtocolResponses {
					return NewTranslationError("cannot translate non-function tools to Gemini")
				}
				if t.Name == "" {
					return NewTranslationError("custom tool requires a name")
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
				decls = append(decls, map[string]any{
					"name":        wireName,
					"description": desc,
					"parameters":  DeepCopyBody(customInputSchema),
				})

			default:
				return NewTranslationError("cannot translate hosted tool " + t.Name + " to Gemini")
			}
		}
		return nil
	}
	if err := walk(tools, "", ""); err != nil {
		return nil, nil, err
	}
	return decls, warns, nil
}

func encodeIRToolChoiceToGemini(tc *IRToolChoice, origin Protocol) (map[string]any, error) {
	if tc == nil {
		return nil, nil
	}
	if tc.DisableParallel != nil && *tc.DisableParallel && origin != ProtocolGemini {
		return nil, NewTranslationError("cannot translate disable_parallel_tool_use to Gemini")
	}
	fcc := map[string]any{}
	switch tc.Mode {
	case "":
		return nil, nil
	case "auto":
		fcc["mode"] = "AUTO"
	case "none":
		fcc["mode"] = "NONE"
	case "required":
		fcc["mode"] = "ANY"
	case "tool":
		if tc.Name == "" {
			return nil, NewTranslationError("tool_choice requires a name")
		}
		wireName := tc.Name
		if tc.Namespace != "" {
			wireName = FlattenNamespaceToolName(tc.Namespace, tc.Name)
		}
		fcc["mode"] = "ANY"
		fcc["allowedFunctionNames"] = []string{wireName}
	case "allowed_tools":
		if tc.Name == "required" {
			fcc["mode"] = "ANY"
		} else {
			fcc["mode"] = "AUTO"
		}
		var names []string
		var collectNames func(list []IRTool, ns string)
		collectNames = func(list []IRTool, ns string) {
			for _, item := range list {
				if item.Kind == ToolKindNamespace {
					collectNames(item.Nested, item.Name)
					continue
				}
				if item.Name != "" {
					wn := item.Name
					if ns != "" {
						wn = FlattenNamespaceToolName(ns, item.Name)
					}
					names = append(names, wn)
				}
			}
		}
		collectNames(tc.AllowedTools, "")
		if len(names) > 0 {
			if fcc["mode"] == "AUTO" && origin != ProtocolGemini {
				return nil, NewTranslationError("cannot translate allowed_tools with auto mode to Gemini")
			}
			fcc["allowedFunctionNames"] = names
		}
	default:
		return nil, NewTranslationError("cannot translate tool_choice to Gemini")
	}
	return fcc, nil
}

func (geminiProtocolCodec) DecodeResponse(ctx context.Context, raw []byte, state *IRCodecState) (*CanonicalResponse, error) {
	searchReport(ctx).observeGeminiSearch(raw)
	reply, usage, err := parseGeminiCompletion(raw)
	if err != nil {
		searchReport(ctx).markSearchIncomplete()
		return nil, err
	}
	upModel := reply.ModelVersion
	if state != nil && state.UpstreamModel != "" {
		upModel = state.UpstreamModel
	}
	scope := ReasoningScopeFromContext(ctx)
	sameDialect := state == nil || state.OriginProtocol == "" || state.OriginProtocol == ProtocolGemini

	var parts []IRPart
	stop := StopContentFilter
	sawCalls := false

	if len(reply.Candidates) > 0 {
		cand := reply.Candidates[0]
		callOrd := 0
		for _, p := range cand.Content.Parts {
			sealedSig := p.ThoughtSignature
			if sealedSig != "" && !IsReasoningEnvelope(sealedSig) {
				if env, sErr := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
					ProviderFamily: "gemini",
					ModelID:        upModel,
					Kind:           ReasoningKindGeminiThoughtSig,
					RawData:        p.ThoughtSignature,
					Thinking:       p.Text,
				}, scope); sErr == nil {
					sealedSig = env
				}
			}

			switch {
			case p.FunctionCall != nil:
				if !sameDialect && p.ThoughtSignature != "" {
					return nil, ErrThinkingToolHistory
				}
				sawCalls = true
				fc := p.FunctionCall
				id := fc.ID
				if id == "" {
					id = geminiCallID(callOrd)
				}
				callOrd++
				name := fc.Name
				var ns string
				if state != nil && state.Namespaces != nil {
					if origNS, origName, ok := state.Namespaces.Restore(name); ok {
						ns, name = origNS, origName
					}
				}
				args := strings.TrimSpace(string(fc.Args))
				if args == "" {
					args = "{}"
				}
				parts = append(parts, IRPart{
					Kind:             PartToolCall,
					ID:               id,
					Name:             name,
					Namespace:        ns,
					ArgumentsJSON:    args,
					ThoughtSignature: sealedSig,
				})

			case p.Thought:
				if !sameDialect && state != nil && (state.OriginProtocol == ProtocolMessages || state.OriginProtocol == ProtocolChat) && p.ThoughtSignature != "" {
					return nil, ErrThinkingToolHistory
				}
				parts = append(parts, IRPart{
					Kind:             PartReasoning,
					Thinking:         p.Text,
					Summary:          []string{p.Text},
					CarrierKind:      ReasoningKindGeminiThoughtSig,
					SealedOrRawData:  sealedSig,
					ThoughtSignature: sealedSig,
				})

			case p.InlineData != nil:
				if !sameDialect {
					return nil, errors.New("unsupported Gemini image output")
				}
				parts = append(parts, IRPart{
					Kind:             PartMedia,
					Modality:         ModalityImage,
					SourceKind:       MediaSourceBase64,
					MIMEType:         p.InlineData.MimeType,
					Data:             p.InlineData.Data,
					ThoughtSignature: sealedSig,
				})

			case p.FunctionResponse != nil:
				if !sameDialect {
					return nil, errors.New("unexpected Gemini functionResponse in completion")
				}

			case p.Text != "":
				parts = append(parts, IRPart{
					Kind:             PartText,
					Text:             p.Text,
					ThoughtSignature: sealedSig,
				})
			}
		}

		if sawCalls {
			stop = StopToolCalls
		} else {
			switch cand.FinishReason {
			case "STOP", "OTHER", "":
				if cand.FinishReason == "" && !sameDialect {
					return nil, fmt.Errorf("unsupported Gemini finish reason %q", cand.FinishReason)
				}
				stop = StopEndTurn
			case "MAX_TOKENS":
				stop = StopMaxTokens
			case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
				stop = StopContentFilter
			default:
				if !sameDialect {
					return nil, fmt.Errorf("unsupported Gemini finish reason %q", cand.FinishReason)
				}
				stop = StopEndTurn
			}
		}
	}

	var rTok *float64
	if reply.UsageMetadata != nil && validCount(reply.UsageMetadata.ThoughtsTokenCount) {
		v := *reply.UsageMetadata.ThoughtsTokenCount
		rTok = &v
	}
	var rawDoc map[string]any
	_ = json.Unmarshal(raw, &rawDoc)
	var rawUsage map[string]any
	if rawDoc != nil {
		rawUsage, _ = rawDoc["usageMetadata"].(map[string]any)
	}

	return &CanonicalResponse{
		OriginProtocol:  ProtocolGemini,
		Model:           reply.ModelVersion,
		Parts:           parts,
		StopReason:      stop,
		Usage:           usage,
		ReasoningTokens: rTok,
		RawUsage:        rawUsage,
		RawBytes:        slices.Clone(raw),
		Ext:             DialectExt{Origin: ProtocolGemini, SafeFields: rawDoc},
	}, nil
}

func (geminiProtocolCodec) EncodeResponse(resp *CanonicalResponse, state *IRCodecState) ([]byte, error) {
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

	if resp.OriginProtocol == ProtocolGemini && resp.Ext.SafeFields != nil {
		hasSealedSig := false
		for _, p := range resp.Parts {
			if IsReasoningEnvelope(p.ThoughtSignature) || IsReasoningEnvelope(p.SealedOrRawData) {
				hasSealedSig = true
				break
			}
		}
		if !hasSealedSig && len(resp.RawBytes) > 0 {
			if state != nil && state.PublicModel != "" {
				return ProjectResponseJSON(resp.RawBytes, "gemini", state.PublicModel), nil
			}
			return slices.Clone(resp.RawBytes), nil
		}
		doc := DeepCopyBody(resp.Ext.SafeFields)
		if state != nil && state.PublicModel != "" {
			doc["modelVersion"] = state.PublicModel
		}
		patchGeminiDocThoughtSignatures(doc, state, resp.Model, ReasoningScope{})
		return marshalNoEscape(doc)
	}

	var gparts []any
	for _, p := range resp.Parts {
		switch p.Kind {
		case PartReasoning:
			txt := p.Thinking
			if txt == "" && len(p.Summary) > 0 {
				txt = strings.Join(p.Summary, "")
			}
			if txt != "" {
				gparts = append(gparts, map[string]any{"text": txt, "thought": true})
			}
		case PartText:
			if p.Text != "" {
				gparts = append(gparts, map[string]any{"text": p.Text})
			}
		case PartToolCall:
			var argsObj any = map[string]any{}
			if p.IsCustom && strings.TrimSpace(p.ArgumentsJSON) == "" {
				argsObj = map[string]any{"input": p.CustomInput}
			} else if strings.TrimSpace(p.ArgumentsJSON) != "" {
				if err := json.Unmarshal([]byte(p.ArgumentsJSON), &argsObj); err != nil {
					return nil, errors.New("invalid upstream tool arguments")
				}
			}
			name := p.Name
			if p.Namespace != "" {
				name = FlattenNamespaceToolName(p.Namespace, p.Name)
			}
			fc := map[string]any{"name": name, "args": argsObj}
			if p.ID != "" {
				fc["id"] = p.ID
			}
			gparts = append(gparts, map[string]any{"functionCall": fc})
		}
	}
	if gparts == nil {
		gparts = []any{}
	}

	reason := "STOP"
	switch resp.StopReason {
	case StopMaxTokens, StopIncomplete:
		reason = "MAX_TOKENS"
	case StopContentFilter:
		reason = "SAFETY"
	}

	out := map[string]any{
		"candidates": []any{
			map[string]any{
				"index":        0,
				"finishReason": reason,
				"content": map[string]any{
					"role":  "model",
					"parts": gparts,
				},
			},
		},
	}
	if uMeta := geminiUsageFromPricing(resp.Usage); uMeta != nil {
		out["usageMetadata"] = uMeta
	}
	if modelName != "" {
		out["modelVersion"] = modelName
	}
	return marshalNoEscape(out)
}

func patchGeminiDocThoughtSignatures(doc map[string]any, state *IRCodecState, fallbackModel string, scope ReasoningScope) bool {
	upModel := fallbackModel
	if state != nil && state.UpstreamModel != "" {
		upModel = state.UpstreamModel
	}
	cands, _ := doc["candidates"].([]any)
	changed := false
	for _, rawCand := range cands {
		cm, _ := rawCand.(map[string]any)
		if cm == nil {
			continue
		}
		content, _ := cm["content"].(map[string]any)
		if content == nil {
			continue
		}
		parts, _ := content["parts"].([]any)
		for _, rawP := range parts {
			pm, _ := rawP.(map[string]any)
			if pm == nil {
				continue
			}
			for _, sk := range []string{"thoughtSignature", "thought_signature"} {
				if sig, ok := pm[sk].(string); ok && sig != "" && !IsReasoningEnvelope(sig) {
					txt, _ := pm["text"].(string)
					if env, err := SealReasoningEnvelopeWithScope(ReasoningEnvelopePayload{
						ProviderFamily: "gemini",
						ModelID:        upModel,
						Kind:           ReasoningKindGeminiThoughtSig,
						RawData:        sig,
						Thinking:       txt,
					}, scope); err == nil {
						pm[sk] = env
						changed = true
					}
				}
			}
		}
	}
	return changed
}

func (geminiProtocolCodec) DecodeStream(ctx context.Context, r io.Reader, state *IRCodecState, emit func(CanonicalStreamEvent) error) (pricing.Usage, error) {
	verifier := NewStreamTerminalVerifier()
	var totalUsage geminiUsage
	tracker := &geminiSSETracker{r: r}
	sameDialect := state != nil && state.OriginProtocol == ProtocolGemini && state.TargetProtocol == ProtocolGemini
	scope := ReasoningScopeFromContext(ctx)

	started := false
	sawFinish := false
	sawCalls := false
	reasoningOpen := false
	nextToolSlot := 0
	lastStop := StopEndTurn
	lastModel := ""
	if state != nil {
		lastModel = state.UpstreamModel
	}

	currentReasoningTokens := func() *float64 {
		if validCount(totalUsage.ThoughtsTokenCount) {
			v := *totalUsage.ThoughtsTokenCount
			return &v
		}
		return nil
	}

	closeOpenReasoning := func() error {
		if !reasoningOpen {
			return nil
		}
		reasoningOpen = false
		re := CanonicalStreamEvent{
			Kind:           StreamEventReasoningDone,
			ReasoningKind:  ReasoningKindGeminiThoughtSig,
			OriginProtocol: ProtocolGemini,
		}
		verifier.Observe(re)
		return emit(re)
	}

	err := readSSE(tracker, 32<<20, func(data, frame []byte) (bool, error) {
		searchReport(ctx).observeStreamReceipt(ProtocolGemini, data)
		if len(data) == 0 {
			ev := CanonicalStreamEvent{Kind: StreamEventKeepAlive, OriginProtocol: ProtocolGemini, RawFrame: slices.Clone(frame)}
			verifier.Observe(ev)
			return false, emit(ev)
		}
		trimmed := bytes.TrimSpace(data)
		if !bytes.HasPrefix(trimmed, []byte("{")) {
			searchReport(ctx).markSearchIncomplete()
			return false, errors.New("invalid JSON in Gemini stream")
		}
		searchReport(ctx).observeGeminiSearch(trimmed)
		var chunk geminiReply
		if err := json.Unmarshal(trimmed, &chunk); err != nil {
			searchReport(ctx).markSearchIncomplete()
			return false, errors.New("invalid JSON in Gemini stream")
		}
		if chunk.ModelVersion != "" && (state == nil || state.UpstreamModel == "") {
			lastModel = chunk.ModelVersion
		}
		totalUsage.update(chunk.UsageMetadata)
		if hasJSONError(chunk.Error) {
			sErr := errors.New("provider returned a Gemini stream error")
			ev := CanonicalStreamEvent{
				Kind:            StreamEventError,
				Usage:           totalUsage.toUsage(),
				ReasoningTokens: currentReasoningTokens(),
				Err:             sErr,
				OriginProtocol:  ProtocolGemini,
				RawFrame:        slices.Clone(frame),
			}
			verifier.Observe(ev)
			_ = emit(ev)
			return true, sErr
		}

		// 同协议帧级 thoughtSignature 封包与单次 RawFrame 投递。
		patchedFrame := slices.Clone(frame)
		if sameDialect && bytes.Contains(trimmed, []byte("thought")) {
			var doc map[string]any
			if json.Unmarshal(trimmed, &doc) == nil && patchGeminiDocThoughtSignatures(doc, state, lastModel, scope) {
				if b, mErr := marshalNoEscape(doc); mErr == nil {
					patchedFrame = []byte(fmt.Sprintf("data: %s\n\n", b))
				}
			}
		}
		rawAttached := false
		takeRaw := func() []byte {
			if rawAttached {
				return nil
			}
			rawAttached = true
			return patchedFrame
		}

		if !started {
			started = true
			ev := CanonicalStreamEvent{
				Kind:            StreamEventStart,
				Model:           chunk.ModelVersion,
				Usage:           totalUsage.toUsage(),
				ReasoningTokens: currentReasoningTokens(),
				OriginProtocol:  ProtocolGemini,
				RawFrame:        takeRaw(),
			}
			verifier.Observe(ev)
			if err := emit(ev); err != nil {
				return false, err
			}
		}

		for _, cand := range chunk.Candidates {
			if !sameDialect {
				for _, p := range cand.Content.Parts {
					if p.InlineData != nil {
						return false, errors.New("unsupported Gemini image output")
					}
					if p.ThoughtSignature != "" && p.FunctionCall != nil {
						return false, ErrThinkingToolHistory
					}
					if p.ThoughtSignature != "" && p.Thought && state != nil &&
						(state.OriginProtocol == ProtocolMessages || state.OriginProtocol == ProtocolChat) {
						return false, ErrThinkingToolHistory
					}
				}
			}

			for _, p := range cand.Content.Parts {
				switch {
				case p.Thought:
					reasoningOpen = true
					ev := CanonicalStreamEvent{
						Kind:            StreamEventReasoningDelta,
						Text:            p.Text,
						ReasoningKind:   ReasoningKindGeminiThoughtSig,
						Usage:           totalUsage.toUsage(),
						ReasoningTokens: currentReasoningTokens(),
						OriginProtocol:  ProtocolGemini,
						RawFrame:        takeRaw(),
					}
					verifier.Observe(ev)
					if err := emit(ev); err != nil {
						return false, err
					}

				case p.FunctionCall != nil:
					if err := closeOpenReasoning(); err != nil {
						return false, err
					}
					sawCalls = true
					slot := nextToolSlot
					nextToolSlot++
					fc := p.FunctionCall
					callID := fc.ID
					if callID == "" {
						callID = geminiCallID(slot)
					}
					name := fc.Name
					var ns string
					if state != nil && state.Namespaces != nil {
						if origNS, origName, ok := state.Namespaces.Restore(name); ok {
							ns, name = origNS, origName
						}
					}
					args := strings.TrimSpace(string(fc.Args))
					if args == "" {
						args = "{}"
					}
					se := CanonicalStreamEvent{
						Kind:           StreamEventToolCallStart,
						Index:          slot,
						ToolCallID:     callID,
						ToolName:       name,
						ToolNamespace:  ns,
						OriginProtocol: ProtocolGemini,
						RawFrame:       takeRaw(),
					}
					verifier.Observe(se)
					if err := emit(se); err != nil {
						return false, err
					}
					de := CanonicalStreamEvent{
						Kind:           StreamEventToolCallDelta,
						Index:          slot,
						ArgumentsDelta: args,
						OriginProtocol: ProtocolGemini,
					}
					verifier.Observe(de)
					if err := emit(de); err != nil {
						return false, err
					}
					doneEv := CanonicalStreamEvent{
						Kind:           StreamEventToolCallDone,
						Index:          slot,
						ToolCallID:     callID,
						ToolName:       name,
						ToolNamespace:  ns,
						OriginProtocol: ProtocolGemini,
					}
					verifier.Observe(doneEv)
					if err := emit(doneEv); err != nil {
						return false, err
					}

				case p.Text != "":
					if err := closeOpenReasoning(); err != nil {
						return false, err
					}
					ev := CanonicalStreamEvent{
						Kind:            StreamEventTextDelta,
						Text:            p.Text,
						Usage:           totalUsage.toUsage(),
						ReasoningTokens: currentReasoningTokens(),
						OriginProtocol:  ProtocolGemini,
						RawFrame:        takeRaw(),
					}
					verifier.Observe(ev)
					if err := emit(ev); err != nil {
						return false, err
					}
				}
			}

			if cand.FinishReason != "" {
				sawFinish = true
				switch cand.FinishReason {
				case "STOP", "OTHER":
					lastStop = StopEndTurn
				case "MAX_TOKENS":
					lastStop = StopMaxTokens
				case "SAFETY", "RECITATION", "LANGUAGE", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY":
					lastStop = StopContentFilter
				default:
					if !sameDialect {
						return false, fmt.Errorf("unsupported Gemini finish reason %q", cand.FinishReason)
					}
					lastStop = StopEndTurn
				}
			}
		}

		if !rawAttached {
			ev := CanonicalStreamEvent{
				Kind:            StreamEventUsage,
				Usage:           totalUsage.toUsage(),
				ReasoningTokens: currentReasoningTokens(),
				OriginProtocol:  ProtocolGemini,
				RawFrame:        takeRaw(),
			}
			verifier.Observe(ev)
			if err := emit(ev); err != nil {
				return false, err
			}
		}
		return false, nil
	})

	completeStream := errors.Is(err, io.ErrUnexpectedEOF) && sawFinish && tracker.cleanEOF && !tracker.inFrame && !tracker.pendingCR
	if !completeStream {
		searchReport(ctx).markSearchIncomplete()
	}
	if completeStream {
		err = nil
		if cErr := closeOpenReasoning(); cErr != nil {
			err = cErr
		} else {
			stop := lastStop
			if sawCalls && stop == StopEndTurn {
				stop = StopToolCalls
			}
			term := CanonicalStreamEvent{
				Kind:            StreamEventTerminal,
				StopReason:      stop,
				Usage:           totalUsage.toUsage(),
				ReasoningTokens: currentReasoningTokens(),
				OriginProtocol:  ProtocolGemini,
			}
			verifier.Observe(term)
			err = emit(term)
		}
	}
	return verifier.Finish(err)
}

type geminiEncoderToolSlot struct {
	id   string
	name string
	args strings.Builder
}

type geminiIRStreamEncoder struct {
	w            http.ResponseWriter
	flusher      http.Flusher
	state        *IRCodecState
	passthrough  bool
	wroteClient  bool
	sentTerminal bool
	toolsByIndex map[int]*geminiEncoderToolSlot
	toolOrder    []*geminiEncoderToolSlot
	latestUsage  pricing.Usage
}

func (geminiProtocolCodec) NewStreamEncoder(w http.ResponseWriter, state *IRCodecState) IRStreamEncoder {
	fl, _ := w.(http.Flusher)
	return &geminiIRStreamEncoder{
		w:            w,
		flusher:      fl,
		state:        state,
		passthrough:  state != nil && state.OriginProtocol == ProtocolGemini && state.TargetProtocol == ProtocolGemini,
		toolsByIndex: map[int]*geminiEncoderToolSlot{},
	}
}

func (e *geminiIRStreamEncoder) ensureHeaders() {
	if e.wroteClient {
		return
	}
	e.wroteClient = true
	e.w.Header().Set("Content-Type", "text/event-stream")
	e.w.Header().Set("Cache-Control", "no-cache")
	e.w.WriteHeader(http.StatusOK)
}

func (e *geminiIRStreamEncoder) sendJSONFrame(v map[string]any) error {
	e.ensureHeaders()
	b, err := marshalNoEscape(v)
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

func (e *geminiIRStreamEncoder) WriteEvent(ev CanonicalStreamEvent) error {
	if ev.Usage != nil {
		e.latestUsage = ev.Usage
	}
	if e.passthrough && ev.OriginProtocol == ProtocolGemini {
		if ev.Kind == StreamEventTerminal {
			e.sentTerminal = true
			return nil
		}
		if ev.Kind == StreamEventError {
			e.sentTerminal = true
			if e.wroteClient {
				_, err := io.WriteString(e.w, geminiStreamError)
				if e.flusher != nil {
					e.flusher.Flush()
				}
				return err
			}
			return nil
		}
		// 首帧业务数据前忽略空注释心跳帧，防止首字节前断连过早提交 200 状态码。
		if ev.Kind == StreamEventKeepAlive && !e.wroteClient {
			return nil
		}
		if len(ev.RawFrame) == 0 {
			return nil
		}
		e.ensureHeaders()
		out := ev.RawFrame
		if e.state != nil && e.state.PublicModel != "" {
			if projected := ProjectSSEFrame(ev.RawFrame, "gemini", e.state.PublicModel); projected != nil {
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

	switch ev.Kind {
	case StreamEventKeepAlive, StreamEventStart, StreamEventReasoningDone, StreamEventToolCallDone, StreamEventUsage:
		return nil

	case StreamEventReasoningDelta:
		if ev.Text == "" {
			return nil
		}
		return e.sendJSONFrame(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": ev.Text, "thought": true}},
					},
				},
			},
		})

	case StreamEventTextDelta:
		if ev.Text == "" {
			return nil
		}
		return e.sendJSONFrame(map[string]any{
			"candidates": []any{
				map[string]any{
					"index": 0,
					"content": map[string]any{
						"role":  "model",
						"parts": []any{map[string]any{"text": ev.Text}},
					},
				},
			},
		})

	case StreamEventToolCallStart:
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			slot = &geminiEncoderToolSlot{}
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
		return nil

	case StreamEventToolCallDelta:
		slot := e.toolsByIndex[ev.Index]
		if slot == nil {
			slot = &geminiEncoderToolSlot{}
			e.toolsByIndex[ev.Index] = slot
			e.toolOrder = append(e.toolOrder, slot)
		}
		if ev.ArgumentsDelta != "" {
			slot.args.WriteString(ev.ArgumentsDelta)
		}
		return nil

	case StreamEventTerminal:
		var callParts []any
		for i, slot := range e.toolOrder {
			if slot.name == "" {
				return errors.New("incomplete upstream tool call")
			}
			argsRaw := strings.TrimSpace(slot.args.String())
			if argsRaw == "" {
				argsRaw = "{}"
			}
			var argsObj any = map[string]any{}
			if err := json.Unmarshal([]byte(argsRaw), &argsObj); err != nil {
				return errors.New("invalid upstream tool arguments")
			}
			callID := slot.id
			if callID == "" {
				callID = geminiCallID(i)
			}
			callParts = append(callParts, map[string]any{
				"functionCall": map[string]any{
					"id":   callID,
					"name": slot.name,
					"args": argsObj,
				},
			})
		}
		if callParts == nil {
			callParts = []any{}
		}
		reason := "STOP"
		if len(callParts) == 0 {
			switch ev.StopReason {
			case StopMaxTokens, StopIncomplete:
				reason = "MAX_TOKENS"
			case StopContentFilter:
				reason = "SAFETY"
			}
		}
		frameObj := map[string]any{
			"candidates": []any{
				map[string]any{
					"index":        0,
					"finishReason": reason,
					"content": map[string]any{
						"role":  "model",
						"parts": callParts,
					},
				},
			},
		}
		if uMeta := geminiUsageFromPricing(e.latestUsage); uMeta != nil {
			frameObj["usageMetadata"] = uMeta
		}
		if m := e.state.modelName(); m != "" {
			frameObj["modelVersion"] = m
		}
		e.sentTerminal = true
		return e.sendJSONFrame(frameObj)

	case StreamEventError:
		e.sentTerminal = true
		e.ensureHeaders()
		_, err := io.WriteString(e.w, geminiStreamError)
		if e.flusher != nil {
			e.flusher.Flush()
		}
		return err
	}
	return nil
}

func (e *geminiIRStreamEncoder) Close(upstreamErr error) error {
	if upstreamErr != nil && e.wroteClient && !e.sentTerminal {
		e.sentTerminal = true
		_, _ = io.WriteString(e.w, geminiStreamError)
		if e.flusher != nil {
			e.flusher.Flush()
		}
	}
	return upstreamErr
}
