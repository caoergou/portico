// Layer 1 inbound carrier normalization & cross-model failover stripping across
// OpenAI Responses, Anthropic Messages, OpenAI Chat Completions, and Gemini.
package model

import (
	"maps"
	"strings"
)

// NormalizeInboundReasoning inspects inbound reasoning carriers on body for clientProtocol,
// unwrapping valid envelopes matching (targetProviderFamily, targetModelID) and cleanly
// stripping foreign or mismatched encrypted payloads/signatures with WarnStrippedForeignReasoningEnvelope.
func NormalizeInboundReasoning(body map[string]any, clientProtocol, targetProviderFamily, targetModelID string) (map[string]any, EnvelopeAction, []string) {
	if body == nil {
		return nil, EnvelopeActionNone, nil
	}
	out := maps.Clone(body)
	var action = EnvelopeActionNone
	var warnings []string
	recordAction := func(next EnvelopeAction) {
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

	switch strings.ToLower(strings.TrimSpace(clientProtocol)) {
	case "openai-responses", "responses":
		normalizeResponsesInboundReasoning(out, targetProviderFamily, targetModelID, recordAction)
	case "anthropic", "messages":
		normalizeMessagesInboundReasoning(out, targetProviderFamily, targetModelID, recordAction)
	case "openai-chat", "chat":
		normalizeChatInboundReasoning(out, targetProviderFamily, targetModelID, recordAction)
	case "gemini":
		normalizeGeminiInboundReasoning(out, targetProviderFamily, targetModelID, recordAction)
	}
	return out, action, warnings
}

func normalizeResponsesInboundReasoning(out map[string]any, targetProvider, targetModel string, record func(EnvelopeAction)) {
	items, ok := out["input"].([]any)
	if !ok {
		return
	}
	var cleaned []any
	for _, raw := range items {
		item, isMap := raw.(map[string]any)
		if !isMap || item["type"] != "reasoning" {
			cleaned = append(cleaned, raw)
			continue
		}
		enc, _ := item["encrypted_content"].(string)
		if enc == "" {
			cleaned = append(cleaned, item)
			continue
		}
		cp := maps.Clone(item)
		if p, act, err := OpenReasoningEnvelope(enc, targetProvider, targetModel); err == nil && act == EnvelopeActionUnwrapped && p.Kind == ReasoningKindOpenAIEncrypted {
			cp["encrypted_content"] = p.RawData
			record(EnvelopeActionUnwrapped)
			cleaned = append(cleaned, cp)
			continue
		}
		delete(cp, "encrypted_content")
		record(EnvelopeActionStripped)
		if summary, _ := cp["summary"].([]any); len(summary) > 0 {
			cleaned = append(cleaned, cp)
		}
	}
	out["input"] = cleaned
}

func normalizeMessagesInboundReasoning(out map[string]any, targetProvider, targetModel string, record func(EnvelopeAction)) {
	msgs, ok := out["messages"].([]any)
	if !ok {
		return
	}
	newMsgs := make([]any, 0, len(msgs))
	for _, rawMsg := range msgs {
		msg, isMap := rawMsg.(map[string]any)
		if !isMap || msg["role"] != "assistant" {
			newMsgs = append(newMsgs, rawMsg)
			continue
		}
		blocks, isSlice := msg["content"].([]any)
		if !isSlice {
			newMsgs = append(newMsgs, rawMsg)
			continue
		}
		var newBlocks []any
		for _, rawBlk := range blocks {
			blk, ok := rawBlk.(map[string]any)
			if !ok {
				newBlocks = append(newBlocks, rawBlk)
				continue
			}
			switch blk["type"] {
			case "thinking":
				sig, _ := blk["signature"].(string)
				if p, act, err := OpenReasoningEnvelope(sig, targetProvider, targetModel); err == nil && act == EnvelopeActionUnwrapped && p.Kind == ReasoningKindAnthropicThinking {
					cp := maps.Clone(blk)
					cp["signature"] = p.RawData
					if cp["thinking"] == nil || cp["thinking"] == "" {
						cp["thinking"] = p.Thinking
					}
					record(EnvelopeActionUnwrapped)
					newBlocks = append(newBlocks, cp)
				} else {
					record(EnvelopeActionStripped)
				}
			case "redacted_thinking":
				data, _ := blk["data"].(string)
				if p, act, err := OpenReasoningEnvelope(data, targetProvider, targetModel); err == nil && act == EnvelopeActionUnwrapped && p.Kind == ReasoningKindAnthropicRedacted {
					cp := maps.Clone(blk)
					cp["data"] = p.RawData
					record(EnvelopeActionUnwrapped)
					newBlocks = append(newBlocks, cp)
				} else {
					record(EnvelopeActionStripped)
				}
			default:
				newBlocks = append(newBlocks, rawBlk)
			}
		}
		msgCopy := maps.Clone(msg)
		msgCopy["content"] = newBlocks
		if len(newBlocks) > 0 {
			newMsgs = append(newMsgs, msgCopy)
		}
	}
	out["messages"] = newMsgs
}

func normalizeChatInboundReasoning(out map[string]any, targetProvider, targetModel string, record func(EnvelopeAction)) {
	msgs, ok := out["messages"].([]any)
	if !ok {
		return
	}
	newMsgs := make([]any, 0, len(msgs))
	for _, rawMsg := range msgs {
		msg, isMap := rawMsg.(map[string]any)
		if !isMap || msg["role"] != "assistant" || msg["reasoning_details"] == nil {
			newMsgs = append(newMsgs, rawMsg)
			continue
		}
		cp := maps.Clone(msg)
		details, _ := cp["reasoning_details"].([]any)
		var kept []any
		for _, rawD := range details {
			d, ok := rawD.(map[string]any)
			if !ok {
				continue
			}
			if d["type"] == "reasoning.encrypted" {
				data, _ := d["data"].(string)
				if p, act, err := OpenReasoningEnvelope(data, targetProvider, targetModel); err == nil && act == EnvelopeActionUnwrapped {
					record(EnvelopeActionUnwrapped)
					if p.Kind == ReasoningKindChatReasoningContent {
						if p.RawData != "" {
							prev, _ := cp["reasoning_content"].(string)
							cp["reasoning_content"] = prev + p.RawData
						}
					} else {
						dCopy := maps.Clone(d)
						dCopy["data"] = p.RawData
						kept = append(kept, dCopy)
					}
				} else {
					record(EnvelopeActionStripped)
				}
				continue
			}
			kept = append(kept, d)
		}
		hasEncrypted := false
		for _, rawD := range kept {
			if d, ok := rawD.(map[string]any); ok && d["type"] == "reasoning.encrypted" {
				hasEncrypted = true
			}
		}
		if hasEncrypted {
			cp["reasoning_details"] = kept
		} else {
			delete(cp, "reasoning_details")
		}
		newMsgs = append(newMsgs, cp)
	}
	out["messages"] = newMsgs
}

func normalizeGeminiInboundReasoning(out map[string]any, targetProvider, targetModel string, record func(EnvelopeAction)) {
	contents, ok := out["contents"].([]any)
	if !ok {
		return
	}
	newContents := make([]any, 0, len(contents))
	for _, rawC := range contents {
		c, isMap := rawC.(map[string]any)
		if !isMap {
			newContents = append(newContents, rawC)
			continue
		}
		parts, isSlice := c["parts"].([]any)
		if !isSlice {
			newContents = append(newContents, rawC)
			continue
		}
		var newParts []any
		for _, rawP := range parts {
			pMap, ok := rawP.(map[string]any)
			if !ok {
				newParts = append(newParts, rawP)
				continue
			}
			var sig string
			if s, ok := pMap["thoughtSignature"].(string); ok && s != "" {
				sig = s
			} else if s, ok := pMap["thought_signature"].(string); ok && s != "" {
				sig = s
			}
			if sig == "" {
				newParts = append(newParts, rawP)
				continue
			}
			pCopy := maps.Clone(pMap)
			if env, act, err := OpenReasoningEnvelope(sig, targetProvider, targetModel); err == nil && act == EnvelopeActionUnwrapped && env.Kind == ReasoningKindGeminiThoughtSig {
				delete(pCopy, "thought_signature")
				pCopy["thoughtSignature"] = env.RawData
				record(EnvelopeActionUnwrapped)
				newParts = append(newParts, pCopy)
			} else {
				delete(pCopy, "thoughtSignature")
				delete(pCopy, "thought_signature")
				record(EnvelopeActionStripped)
				if len(pCopy) > 0 {
					newParts = append(newParts, pCopy)
				}
			}
		}
		cCopy := maps.Clone(c)
		cCopy["parts"] = newParts
		if len(newParts) > 0 {
			newContents = append(newContents, cCopy)
		}
	}
	out["contents"] = newContents
}
