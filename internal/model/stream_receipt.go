package model

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/caoergou/tollarch/internal/pricing"
)

// A codec can reject a damaged receipt or discard an invalid field. Neither
// case permits a local estimate. Keep the observation separate from pricing,
// forwarding and retry decisions.
type streamReceiptCheck struct {
	invalid  bool
	seen     pricing.Usage
	validate func([]byte) (pricing.Usage, bool)
}

// CanEstimateStreamUsage checks the upstream receipt before the gateway fills
// any gaps. Only the codec supplies the actual quantities for settlement.
func (ex *Exchange) CanEstimateStreamUsage(usage pricing.Usage) bool {
	if ex == nil {
		return false
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	if ex.streamReceipt.invalid {
		return false
	}
	for key := range ex.streamReceipt.seen {
		if _, ok := usage[key]; !ok {
			return false
		}
	}
	return true
}

func (ex *Exchange) observeStreamReceipt(protocol Protocol, data []byte) {
	// Text deltas normally have no usage field. Avoid a second JSON parse
	// on that path. An escaped key can still introduce a count.
	if ex == nil || !mightContainUsage(data) {
		return
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	check := &ex.streamReceipt
	// readSSE already bounds each frame by the protocol limit. A large
	// text delta says nothing about the validity of its receipt.
	if check.invalid {
		return
	}
	if check.validate == nil {
		switch protocol {
		case ProtocolChat:
			check.validate = newStreamFrameCheck("usage", (*openAIUsage).toUsage)
		case ProtocolMessages:
			check.validate = newStreamFrameCheck("usage", (*anthropicUsage).toUsage)
		case ProtocolResponses:
			check.validate = newStreamFrameCheck("usage", (*responsesUsage).quantities)
		case ProtocolGemini:
			check.validate = newStreamFrameCheck("usageMetadata", (*geminiUsage).toUsage)
		default:
			check.invalid = true
			return
		}
	}
	check.seen, check.invalid = check.validate(data)
}

func mightContainUsage(data []byte) bool {
	return bytes.Contains(data, []byte(`"u`)) || bytes.Contains(data, []byte(`"U`)) || bytes.Contains(data, []byte(`\u`))
}

func streamTotalKey(frame any, name string) bool {
	switch frame.(type) {
	case *openAIUsage, *responsesUsage:
		return name == "total_tokens"
	case *geminiUsage:
		return name == "totalTokenCount"
	}
	return false
}

// Use the existing receipt validator for counts, duplicates and cache splits.
// Unlike a non-2xx rejection, a stream frame can contain real output. Examine
// only the receipt locations, including per-choice Chat counts.
func newStreamFrameCheck[T failureCounts](field string, quantities func(*T) pricing.Usage) func([]byte) (pricing.Usage, bool) {
	r := failureReceipt[T]{quantities: quantities, requireKnownUnits: true}
	receipt := func(key string, value json.RawMessage) {
		if key == field {
			r.add(value)
		} else if strings.EqualFold(key, "usage") || strings.EqualFold(key, "usageMetadata") {
			r.unknown = true
		}
	}
	return func(data []byte) (pricing.Usage, bool) {
		r.object(bytes.TrimSpace(data), func(key string, value json.RawMessage) {
			switch strings.ToLower(key) {
			case "message", "response", "error":
				if bytes.HasPrefix(value, []byte("{")) {
					r.object(value, receipt)
				}
			case "choices":
				if !mightContainUsage(value) {
					return
				}
				var choices []json.RawMessage
				if json.Unmarshal(value, &choices) != nil {
					r.unknown = true
					return
				}
				for _, choice := range choices {
					r.object(choice, receipt)
				}
			default:
				receipt(key, value)
			}
		})
		// Visible text cannot measure a missing completion count when
		// the provider reports hidden reasoning in that completion.
		if chat, ok := any(&r.total).(*openAIUsage); ok {
			reasoning := chat.CompletionTokensDetails.ReasoningTokens
			if reasoning != nil && *reasoning > 0 && (chat.CompletionTokens == nil || *reasoning > *chat.CompletionTokens) {
				r.unknown = true
			}
		}
		// Gemini reports candidate and thought counts independently. Even
		// individually valid counters can overflow the exact range together.
		if g, ok := any(&r.total).(*geminiUsage); ok && (g.CandidatesTokenCount != nil || g.ThoughtsTokenCount != nil) {
			if _, hasOutput := r.usage["output_tokens"]; !hasOutput {
				r.unknown = true
			}
		}
		return r.usage, r.unknown || r.usage[pricing.InvalidCacheRead] != 0 || r.usage[pricing.InvalidCacheWrite] != 0
	}
}
