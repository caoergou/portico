package provider

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const relayProbeSubTimeout = 2500 * time.Millisecond

// compatibleModelItem captures optional inline metadata returned on /v1/models
// by OpenAI-compatible engines (vLLM, SGLang, GPUStack, OpenRouter, LiteLLM, New-API, Ollama).
type compatibleModelItem struct {
	ID                     string         `json:"id"`
	Name                   string         `json:"name"`
	DisplayName            string         `json:"display_name"`
	OwnedBy                string         `json:"owned_by"`
	Root                   string         `json:"root"`
	ModelType              string         `json:"model_type"`
	Categories             []string       `json:"categories"`
	Meta                   map[string]any `json:"meta"`
	MaxModelLen            int            `json:"max_model_len"`
	ContextLength          int            `json:"context_length"`
	MaxCompletionTokens    int            `json:"max_completion_tokens"`
	SupportedEndpointTypes []string       `json:"supported_endpoint_types"`
	TopProvider            *struct {
		ContextLength       int `json:"context_length"`
		MaxCompletionTokens int `json:"max_completion_tokens"`
	} `json:"top_provider"`
	Architecture *struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	Pricing json.RawMessage `json:"pricing"`
}

func mapGPUStackCategories(categories []string) (modelType string, inMods, outMods []string) {
	for _, raw := range categories {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "embedding", "embeddings":
			return "embedding", []string{"text"}, nil
		case "reranker", "rerank":
			return "rerank", []string{"text"}, nil
		case "image":
			return "image", []string{"text"}, []string{"image"}
		case "speech_to_text", "text_to_speech", "audio":
			return "audio", []string{"audio"}, []string{"audio"}
		case "llm":
			modelType = "chat"
		}
	}
	return modelType, nil, nil
}

func extractMetaContext(meta map[string]any) int {
	for _, key := range []string{"max_model_len", "n_ctx", "context_length"} {
		if v, ok := meta[key].(float64); ok && v > 0 && v <= float64(maxSaneTokenLimit) {
			return int(v)
		}
	}
	return 0
}

func (item compatibleModelItem) inlineCard() (ModelCard, bool) {
	var c ModelCard
	if dn := strings.TrimSpace(item.DisplayName); dn != "" {
		c.Name = dn
	} else if nm := strings.TrimSpace(item.Name); nm != "" && nm != item.ID {
		c.Name = nm
	}
	if mt := sanitizeDiscoveredModelType(item.ModelType); mt != "" {
		c.ModelType = mt
	} else if mt, inM, outM := mapGPUStackCategories(item.Categories); mt != "" {
		c.ModelType = mt
		c.InputModalities = inM
		c.OutputModalities = outM
	}
	switch {
	case item.MaxModelLen > 0:
		c.Context = item.MaxModelLen
	case item.ContextLength > 0:
		c.Context = item.ContextLength
	case item.TopProvider != nil && item.TopProvider.ContextLength > 0:
		c.Context = item.TopProvider.ContextLength
	case len(item.Meta) > 0:
		c.Context = extractMetaContext(item.Meta)
	}
	switch {
	case item.MaxCompletionTokens > 0:
		c.MaxOutput = item.MaxCompletionTokens
	case item.TopProvider != nil && item.TopProvider.MaxCompletionTokens > 0:
		c.MaxOutput = item.TopProvider.MaxCompletionTokens
	}
	if item.Architecture != nil {
		if len(item.Architecture.InputModalities) > 0 {
			c.InputModalities = normalizeLowerStrings(item.Architecture.InputModalities)
		}
		if len(item.Architecture.OutputModalities) > 0 {
			c.OutputModalities = normalizeLowerStrings(item.Architecture.OutputModalities)
		}
	}
	c.EndpointTypes = item.SupportedEndpointTypes
	var pricing struct {
		Prompt     string `json:"prompt"`
		Completion string `json:"completion"`
	}
	if len(item.Pricing) > 0 && json.Unmarshal(item.Pricing, &pricing) == nil {
		inMicros := parsePerTokenStringToMicrosPer1M(pricing.Prompt)
		outMicros := parsePerTokenStringToMicrosPer1M(pricing.Completion)
		if inMicros != nil && outMicros != nil {
			c.suggestRate(inMicros, outMicros)
		}
	}
	return SanitizeDiscoveredCard(c)
}

// suggestRate offers the price in a model list for the administrator to accept.
func (c *ModelCard) suggestRate(in, out *int64) {
	c.SuggestedInputMicrosPer1M, c.SuggestedOutputMicrosPer1M, c.SuggestedRateSource = in, out, "inline_models_pricing"
}

func normalizeLowerStrings(in []string) []string {
	var out []string
	for _, s := range in {
		if v := strings.ToLower(strings.TrimSpace(s)); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func parsePerTokenStringToMicrosPer1M(raw string) *int64 {
	s := strings.TrimSpace(raw)
	if s == "" {
		return nil
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return nil
	}
	return perTokenFloatToMicrosPer1M(v)
}

func perTokenFloatToMicrosPer1M(perToken float64) *int64 {
	if math.IsNaN(perToken) || math.IsInf(perToken, 0) || perToken < 0 {
		return nil
	}
	return safeMicrosPer1M(perToken * 1e12) // USD per token * 1,000,000 tokens * 1,000,000 microdollars
}

// RelayDialectProber enriches a custom compatible /models listing when response
// headers or item fields identify a known relay or local engine dialect (OCP:
// new dialects register without modifying compatibleDirectory, while ProberSandbox
// enforces credential confinement, sub-request budgets, and card sanitization).
type RelayDialectProber interface {
	Name() string
	Matches(header http.Header, items []compatibleModelItem) bool
	Probe(ctx context.Context, sb *ProberSandbox, items []compatibleModelItem) map[string]ModelCard
}

var (
	relayProbersMu sync.RWMutex
	relayProbers   = []RelayDialectProber{
		liteLLMProber{},
		newAPIProber{},
		ollamaProber{},
		gpuStackProber{},
		sglangProber{},
	}
)

// RegisterRelayDialectProber registers an additional relay/local engine dialect prober.
func RegisterRelayDialectProber(p RelayDialectProber) {
	if p == nil {
		return
	}
	relayProbersMu.Lock()
	relayProbers = append(relayProbers, p)
	relayProbersMu.Unlock()
}

func runMatchingRelayProbers(ctx context.Context, q directoryQuery, header http.Header, items []compatibleModelItem, dst map[string]ModelCard) {
	relayProbersMu.RLock()
	probers := append([]RelayDialectProber(nil), relayProbers...)
	relayProbersMu.RUnlock()

	sb := newProberSandbox(q)
	for _, p := range probers {
		if !p.Matches(header, items) {
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, relayProbeSubTimeout)
		extra := p.Probe(pctx, sb, items)
		cancel()
		for id, overlay := range extra {
			if clean, ok := SanitizeDiscoveredCard(overlay); ok {
				dst[id] = mergeProviderModelCards(dst[id], clean)
			}
		}
	}
}

func mergeProviderModelCards(base, over ModelCard) ModelCard {
	if base.Name == "" && over.Name != "" {
		base.Name = over.Name
	}
	if base.ModelType == "" && over.ModelType != "" {
		base.ModelType = over.ModelType
	}
	if base.Context == 0 && over.Context > 0 {
		base.Context = over.Context
	}
	if base.MaxInput == 0 && over.MaxInput > 0 {
		base.MaxInput = over.MaxInput
	}
	if base.MaxOutput == 0 && over.MaxOutput > 0 {
		base.MaxOutput = over.MaxOutput
	}
	if base.Reasoning == nil && over.Reasoning != nil {
		base.Reasoning = over.Reasoning
	}
	if base.ToolCall == nil && over.ToolCall != nil {
		base.ToolCall = over.ToolCall
	}
	if base.StructuredOutput == nil && over.StructuredOutput != nil {
		base.StructuredOutput = over.StructuredOutput
	}
	if len(base.InputModalities) == 0 && len(over.InputModalities) > 0 {
		base.InputModalities = over.InputModalities
	}
	if len(base.OutputModalities) == 0 && len(over.OutputModalities) > 0 {
		base.OutputModalities = over.OutputModalities
	}
	if len(base.EndpointTypes) == 0 && len(over.EndpointTypes) > 0 {
		base.EndpointTypes = over.EndpointTypes
	}
	if base.SuggestedInputMicrosPer1M == nil && over.SuggestedInputMicrosPer1M != nil {
		base.SuggestedInputMicrosPer1M = over.SuggestedInputMicrosPer1M
		base.SuggestedOutputMicrosPer1M = over.SuggestedOutputMicrosPer1M
		base.SuggestedRateSource = over.SuggestedRateSource
	}
	return base
}

// 1. LiteLLM Proxy Prober (scoped relative "model/info")
type liteLLMProber struct{}

func (liteLLMProber) Name() string { return "litellm" }

func (liteLLMProber) Matches(header http.Header, items []compatibleModelItem) bool {
	if header != nil && (header.Get("x-litellm-version") != "" || header.Get("X-Litellm-Version") != "") {
		return true
	}
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it.OwnedBy), "litellm") {
			return true
		}
	}
	return false
}

func (liteLLMProber) Probe(ctx context.Context, sb *ProberSandbox, _ []compatibleModelItem) map[string]ModelCard {
	raw, _, err := sb.GetScoped(ctx, "model/info", ProberAuthScoped)
	if err != nil {
		return nil
	}
	var payload struct {
		Data []struct {
			ModelName string `json:"model_name"`
			ModelInfo struct {
				MaxTokens               int      `json:"max_tokens"`
				MaxInputTokens          int      `json:"max_input_tokens"`
				MaxOutputTokens         int      `json:"max_output_tokens"`
				InputCostPerToken       *float64 `json:"input_cost_per_token"`
				OutputCostPerToken      *float64 `json:"output_cost_per_token"`
				SupportsFunctionCalling *bool    `json:"supports_function_calling"`
				SupportsReasoning       *bool    `json:"supports_reasoning"`
				SupportsResponseSchema  *bool    `json:"supports_response_schema"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Data) == 0 {
		return nil
	}
	out := make(map[string]ModelCard, len(payload.Data))
	for _, row := range payload.Data {
		id := strings.TrimSpace(row.ModelName)
		if id == "" {
			continue
		}
		var card ModelCard
		if row.ModelInfo.MaxInputTokens > 0 {
			card.Context = row.ModelInfo.MaxInputTokens
			card.MaxInput = row.ModelInfo.MaxInputTokens
		} else if row.ModelInfo.MaxTokens > 0 {
			card.Context = row.ModelInfo.MaxTokens
		}
		if row.ModelInfo.MaxOutputTokens > 0 {
			card.MaxOutput = row.ModelInfo.MaxOutputTokens
		}
		card.ToolCall = row.ModelInfo.SupportsFunctionCalling
		card.Reasoning = row.ModelInfo.SupportsReasoning
		card.StructuredOutput = row.ModelInfo.SupportsResponseSchema
		if row.ModelInfo.InputCostPerToken != nil && row.ModelInfo.OutputCostPerToken != nil {
			inM := perTokenFloatToMicrosPer1M(*row.ModelInfo.InputCostPerToken)
			outM := perTokenFloatToMicrosPer1M(*row.ModelInfo.OutputCostPerToken)
			if inM != nil && outM != nil {
				card.SuggestedInputMicrosPer1M = inM
				card.SuggestedOutputMicrosPer1M = outM
				card.SuggestedRateSource = "litellm_model_info"
			}
		}
		out[id] = card
	}
	return out
}

// 2. New-API / One-API Relay Prober (public unauthenticated "/api/pricing" under the relay mount)
type newAPIProber struct{}

// newAPIPlaceholderRatio is what New-API lists for a model whose ratio nobody
// set. It is not a price: resellers show it for models they sell at another one.
const newAPIPlaceholderRatio = 37.5

func (newAPIProber) Name() string { return "newapi" }

func (newAPIProber) Matches(header http.Header, items []compatibleModelItem) bool {
	if header != nil && (header.Get("New-Api-Version") != "" || header.Get("X-Oneapi-Request-Id") != "") {
		return true
	}
	for _, it := range items {
		if len(it.SupportedEndpointTypes) > 0 {
			return true
		}
		ob := strings.ToLower(strings.TrimSpace(it.OwnedBy))
		if ob == "new-api" || ob == "one-api" || ob == "voapi" {
			return true
		}
	}
	return false
}

func (newAPIProber) Probe(ctx context.Context, sb *ProberSandbox, _ []compatibleModelItem) map[string]ModelCard {
	raw, _, err := sb.GetPublicMount(ctx, "/api/pricing")
	if err != nil {
		return nil
	}
	var payload struct {
		Data []struct {
			ModelName       string   `json:"model_name"`
			QuotaType       int      `json:"quota_type"` // 0 = token ratio ($2/1M * model_ratio)
			ModelRatio      *float64 `json:"model_ratio"`
			CompletionRatio *float64 `json:"completion_ratio"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Data) == 0 {
		return nil
	}
	// A model with the placeholder in any of its rows gets no price from this
	// list, whatever its other rows say: unknown stays unknown (INV-03).
	placeholder := map[string]bool{}
	for _, row := range payload.Data {
		if row.ModelRatio != nil && *row.ModelRatio == newAPIPlaceholderRatio {
			placeholder[strings.TrimSpace(row.ModelName)] = true
		}
	}
	out := make(map[string]ModelCard, len(payload.Data))
	for _, row := range payload.Data {
		id := strings.TrimSpace(row.ModelName)
		if id == "" || row.QuotaType != 0 || row.ModelRatio == nil || math.IsNaN(*row.ModelRatio) || math.IsInf(*row.ModelRatio, 0) || *row.ModelRatio < 0 {
			continue
		}
		if placeholder[id] {
			continue
		}
		comp := 1.0
		if row.CompletionRatio != nil {
			if math.IsNaN(*row.CompletionRatio) || math.IsInf(*row.CompletionRatio, 0) || *row.CompletionRatio < 0 {
				continue
			}
			if *row.CompletionRatio > 0 {
				comp = *row.CompletionRatio
			}
		}
		// New-API base unit: model_ratio 1.0 == $2.00 per 1M input tokens (2,000,000 microdollars).
		inMicros := safeMicrosPer1M(*row.ModelRatio * 2_000_000)
		if inMicros == nil {
			continue
		}
		outMicros := safeMicrosPer1M(float64(*inMicros) * comp)
		if outMicros == nil {
			continue
		}
		out[id] = ModelCard{
			SuggestedInputMicrosPer1M:  inMicros,
			SuggestedOutputMicrosPer1M: outMicros,
			SuggestedRateSource:        "newapi_pricing",
		}
	}
	return out
}

// 3. Local Ollama Engine Prober (unauthenticated "/api/show" only)
type ollamaProber struct{}

func (ollamaProber) Name() string { return "ollama" }

func (ollamaProber) Matches(_ http.Header, items []compatibleModelItem) bool {
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it.OwnedBy), "library") && it.MaxModelLen == 0 && it.ContextLength == 0 {
			return true
		}
	}
	return false
}

func (ollamaProber) Probe(ctx context.Context, sb *ProberSandbox, items []compatibleModelItem) map[string]ModelCard {
	if sb.HasCredential() {
		return nil
	}
	out := map[string]ModelCard{}
	for i := 0; i < len(items); i++ {
		id := strings.TrimSpace(items[i].ID)
		if id == "" || !strings.EqualFold(strings.TrimSpace(items[i].OwnedBy), "library") {
			continue
		}
		raw, _, err := sb.PostLocalUnauthJSON(ctx, "/api/show", map[string]string{"model": id})
		if err != nil {
			if err == errProberBudgetExceeded {
				break
			}
			continue
		}
		var show struct {
			ModelInfo    map[string]any `json:"model_info"`
			Capabilities []string       `json:"capabilities"`
		}
		if json.Unmarshal(raw, &show) != nil {
			continue
		}
		var card ModelCard
		for k, v := range show.ModelInfo {
			if strings.HasSuffix(strings.ToLower(k), ".context_length") {
				if num, ok := v.(float64); ok && num > 0 && num <= float64(maxSaneTokenLimit) {
					card.Context = int(num)
					break
				}
			}
		}
		for _, capName := range show.Capabilities {
			switch strings.ToLower(strings.TrimSpace(capName)) {
			case "tools":
				b := true
				card.ToolCall = &b
			case "thinking":
				b := true
				card.Reasoning = &b
			case "vision":
				card.InputModalities = []string{"text", "image"}
			}
		}
		if card.Context > 0 || card.ToolCall != nil || card.Reasoning != nil || len(card.InputModalities) > 0 {
			out[id] = card
		}
	}
	return out
}

// 4. GPUStack Private Cluster Prober (scoped relative "model-instances" or "model-sets")
type gpuStackProber struct{}

func (gpuStackProber) Name() string { return "gpustack" }

func (gpuStackProber) Matches(header http.Header, items []compatibleModelItem) bool {
	if header != nil {
		if header.Get("X-Gpustack-Version") != "" || strings.Contains(strings.ToLower(header.Get("Server")), "gpustack") {
			return true
		}
	}
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it.OwnedBy), "gpustack") {
			return true
		}
	}
	return false
}

func (gpuStackProber) Probe(ctx context.Context, sb *ProberSandbox, _ []compatibleModelItem) map[string]ModelCard {
	raw, _, err := sb.GetScoped(ctx, "model-sets", ProberAuthScoped)
	if err != nil {
		return nil
	}
	var payload struct {
		Items []struct {
			Name       string         `json:"name"`
			Categories []string       `json:"categories"`
			Meta       map[string]any `json:"meta"`
		} `json:"items"`
	}
	if json.Unmarshal(raw, &payload) != nil || len(payload.Items) == 0 {
		return nil
	}
	out := make(map[string]ModelCard, len(payload.Items))
	for _, item := range payload.Items {
		id := strings.TrimSpace(item.Name)
		if id == "" {
			continue
		}
		var card ModelCard
		card.ModelType, card.InputModalities, card.OutputModalities = mapGPUStackCategories(item.Categories)
		card.Context = extractMetaContext(item.Meta)
		if card.ModelType != "" || card.Context > 0 {
			out[id] = card
		}
	}
	return out
}

// 5. SGLang Engine Prober (public unauthenticated "/get_model_info")
type sglangProber struct{}

func (sglangProber) Name() string { return "sglang" }

func (sglangProber) Matches(header http.Header, items []compatibleModelItem) bool {
	if header != nil {
		if header.Get("X-Sglang-Version") != "" || strings.Contains(strings.ToLower(header.Get("Server")), "sglang") {
			return true
		}
	}
	for _, it := range items {
		if strings.EqualFold(strings.TrimSpace(it.OwnedBy), "sglang") {
			return true
		}
	}
	return false
}

func (sglangProber) Probe(ctx context.Context, sb *ProberSandbox, items []compatibleModelItem) map[string]ModelCard {
	if len(items) == 0 {
		return nil
	}
	raw, _, err := sb.GetPublicMount(ctx, "/get_model_info")
	if err != nil {
		return nil
	}
	var info struct {
		ModelPath         string `json:"model_path"`
		IsGeneration      *bool  `json:"is_generation"`
		ContextLength     int    `json:"context_length"`
		MaxReqInputLen    int    `json:"max_req_input_len"`
		MaxTotalNumTokens int    `json:"max_total_num_tokens"`
	}
	if json.Unmarshal(raw, &info) != nil {
		return nil
	}
	var card ModelCard
	switch {
	case info.ContextLength > 0:
		card.Context = info.ContextLength
	case info.MaxReqInputLen > 0:
		card.Context = info.MaxReqInputLen
	case info.MaxTotalNumTokens > 0:
		card.Context = info.MaxTotalNumTokens
	}
	if info.IsGeneration != nil && !*info.IsGeneration {
		card.ModelType = "embedding"
		card.InputModalities = []string{"text"}
	}
	if card.Context == 0 && card.ModelType == "" {
		return nil
	}
	// SGLang serves a primary worker model per endpoint (plus optional LoRA adapters sharing its context window).
	out := make(map[string]ModelCard, len(items))
	for _, it := range items {
		if id := strings.TrimSpace(it.ID); id != "" {
			out[id] = card
		}
	}
	return out
}
