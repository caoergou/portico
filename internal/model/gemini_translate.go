package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/caoergou/tollarch/internal/pricing"
)

type geminiBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type geminiFunctionResponse struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
	InlineData       *geminiBlob             `json:"inlineData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiCandidate struct {
	Index        int           `json:"index"`
	Content      geminiContent `json:"content"`
	FinishReason string        `json:"finishReason,omitempty"`
}

// geminiReply is the rich parse of a GenerateContentResponse used by translators.
// The native passthrough keeps using geminiResponse; this type never feeds it.
type geminiReply struct {
	Error          json.RawMessage   `json:"error"`
	Candidates     []geminiCandidate `json:"candidates"`
	UsageMetadata  *geminiUsage      `json:"usageMetadata"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	ModelVersion string `json:"modelVersion"`
}

// geminiUsageFromPricing renders client-facing usageMetadata from metered usage.
// Unknown dimensions stay absent rather than becoming zero (INV-03).
func geminiUsageFromPricing(u pricing.Usage) map[string]any {
	if output, invalid := usageWithInvalidCacheRead(u, "candidatesTokenCount"); invalid {
		return output
	}
	if len(u) == 0 {
		return nil
	}
	in, hasIn := u["input_tokens"]
	cached, hasCached := u["cache_read_tokens"]
	written, hasWritten := u["cache_write_tokens"]
	out, hasOut := u["output_tokens"]
	m := map[string]any{}
	hasPrompt := hasIn || hasCached || hasWritten
	promptTotal := in + cached + written
	if hasPrompt {
		m["promptTokenCount"] = promptTotal
		if hasCached {
			m["cachedContentTokenCount"] = cached
		}
	}
	if hasOut {
		m["candidatesTokenCount"] = out
	}
	if hasPrompt && hasOut {
		m["totalTokenCount"] = promptTotal + out
	}
	return m
}

// geminiResponseObject turns a tool result string into the object Gemini requires.
// A JSON object passes through; anything else is wrapped so no text is lost.
func geminiResponseObject(content string) map[string]any {
	var obj map[string]any
	if content != "" && json.Unmarshal([]byte(content), &obj) == nil && obj != nil {
		return obj
	}
	return map[string]any{"result": content}
}

func geminiCallID(n int) string { return fmt.Sprintf("call_tollarch_%d", n) }

// normalizeGeminiBody renders a translated request as JSON-native maps so it is
// structurally identical to a decoded native body. Downstream map-based checks
// (quota.textOnly, modality gates) then see inlineData and tool keys exactly as
// they would for a native request, and the body can be re-parsed by translators.
func normalizeGeminiBody(out map[string]any) (map[string]any, error) {
	raw, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	var normalized map[string]any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return nil, err
	}
	return normalized, nil
}

// parseGeminiCompletion validates a non-stream Gemini reply for translation.
func parseGeminiCompletion(raw []byte) (geminiReply, pricing.Usage, error) {
	var reply geminiReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return reply, nil, errors.New("invalid Gemini completion")
	}
	usage := reply.UsageMetadata.toUsage()
	blocked := reply.PromptFeedback != nil && reply.PromptFeedback.BlockReason != ""
	if hasJSONError(reply.Error) || (len(reply.Candidates) == 0 && !blocked) {
		if pe := inlineProviderError(http.StatusOK, raw); pe != nil {
			return reply, usage, pe
		}
		return reply, usage, errors.New("provider did not return a Gemini completion")
	}
	return reply, usage, nil
}
