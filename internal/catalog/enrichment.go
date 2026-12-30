package catalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed catalog_overlays.json
var embeddedOverlaysJSON []byte

// ModelType classifies a model's primary invocation modality for console filtering
// and protocol routing (including emerging /v1/decisions models).
const (
	ModelTypeChat      = "chat"
	ModelTypeDecision  = "decision"
	ModelTypeEmbedding = "embedding"
	ModelTypeRerank    = "rerank"
	ModelTypeImage     = "image"
	ModelTypeAudio     = "audio"

	ProtocolGemini   = "gemini"
	ProtocolDecision = "tollarch-decision"
)

// CardCurrencyPrice carries native integer micro-units (1e6 per 1.00 currency unit)
// per 1M tokens for a specific currency (such as native CNY on domestic clouds).
type CardCurrencyPrice struct {
	Currency                string `json:"currency"`
	InputMicrosPer1M        *int64 `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrosPer1M       *int64 `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrosPer1M    *int64 `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrosPer1M   *int64 `json:"cache_write_microdollars_per_1m,omitempty"`
	CacheWrite5mMicrosPer1M *int64 `json:"cache_write_5m_microdollars_per_1m,omitempty"`
	CacheWrite1hMicrosPer1M *int64 `json:"cache_write_1h_microdollars_per_1m,omitempty"`
	// ExplicitCacheReadMicrosPer1M is the exact price that ExplicitCacheReadBps
	// of the model would only approximate.
	ExplicitCacheReadMicrosPer1M *int64          `json:"explicit_cache_read_microdollars_per_1m,omitempty"`
	Tiers                        []CardPriceTier `json:"tiers,omitempty"`
	// Flat keeps the model's off-peak discount away from this price, because the
	// price already is the lower one.
	Flat bool `json:"flat,omitempty"`
}

// Complete reports whether the quote has the two prices every request needs.
func (p CardCurrencyPrice) Complete() bool {
	return p.InputMicrosPer1M != nil && p.OutputMicrosPer1M != nil
}

func cloneCurrencyPrices(in map[string]CardCurrencyPrice) map[string]CardCurrencyPrice {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]CardCurrencyPrice, len(in))
	for k, v := range in {
		code := strings.ToUpper(strings.TrimSpace(k))
		if code == "" {
			code = strings.ToUpper(strings.TrimSpace(v.Currency))
		}
		if code == "" {
			continue
		}
		cp := CardCurrencyPrice{
			Currency:                code,
			InputMicrosPer1M:        cloneInt64Ptr(v.InputMicrosPer1M),
			OutputMicrosPer1M:       cloneInt64Ptr(v.OutputMicrosPer1M),
			CacheReadMicrosPer1M:    cloneInt64Ptr(v.CacheReadMicrosPer1M),
			CacheWriteMicrosPer1M:   cloneInt64Ptr(v.CacheWriteMicrosPer1M),
			CacheWrite5mMicrosPer1M: cloneInt64Ptr(v.CacheWrite5mMicrosPer1M),
			CacheWrite1hMicrosPer1M: cloneInt64Ptr(v.CacheWrite1hMicrosPer1M),

			ExplicitCacheReadMicrosPer1M: cloneInt64Ptr(v.ExplicitCacheReadMicrosPer1M),
			Flat:                         v.Flat,
		}
		if len(v.Tiers) > 0 {
			cp.Tiers = make([]CardPriceTier, len(v.Tiers))
			for i, t := range v.Tiers {
				cp.Tiers[i] = CardPriceTier{
					AboveTokens:                 t.AboveTokens,
					InputMicrodollarsPer1M:      cloneInt64Ptr(t.InputMicrodollarsPer1M),
					OutputMicrodollarsPer1M:     cloneInt64Ptr(t.OutputMicrodollarsPer1M),
					CacheReadMicrodollarsPer1M:  cloneInt64Ptr(t.CacheReadMicrodollarsPer1M),
					CacheWriteMicrodollarsPer1M: cloneInt64Ptr(t.CacheWriteMicrodollarsPer1M),
				}
			}
		}
		out[code] = cp
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneInt64Ptr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

// OffPeakSchedule is a discount that applies outside the peak hours. The price of
// the model is its peak price.
type OffPeakSchedule struct {
	Peak []PeakHours `json:"peak"`
	// Holidays names the calendar whose days are off-peak from start to end, such
	// as CN. A year that the calendar does not list has ordinary weekdays, so its
	// holidays are charged at the peak price.
	Holidays  string `json:"holidays,omitempty"`
	InputBps  int64  `json:"input_bps"`  // 5000 = half of the peak price
	OutputBps int64  `json:"output_bps"` // likewise
	Label     string `json:"label,omitempty"`
	LabelZH   string `json:"label_zh,omitempty"`
}

// PeakHours is a part of the listed UTC days, from the start minute up to the end minute.
type PeakHours struct {
	Days           []string `json:"days"` // mon to sun
	StartMinuteUTC int      `json:"start_minute_utc"`
	EndMinuteUTC   int      `json:"end_minute_utc"`
}

// ActiveAt reports whether the discount applies at t. A schedule without peak
// hours or with a factor that is no discount never applies.
func (s *OffPeakSchedule) ActiveAt(t time.Time) bool {
	if s == nil || len(s.Peak) == 0 || !validDiscount(s.InputBps) || !validDiscount(s.OutputBps) {
		return false
	}
	t = t.UTC()
	if slices.Contains(builtinOverlays().Holidays[s.Holidays].Dates, t.Format(time.DateOnly)) {
		return true
	}
	day, minute := strings.ToLower(t.Weekday().String()[:3]), t.Hour()*60+t.Minute()
	return !slices.ContainsFunc(s.Peak, func(p PeakHours) bool {
		return slices.Contains(p.Days, day) && minute >= p.StartMinuteUTC && minute < p.EndMinuteUTC
	})
}

func validDiscount(bps int64) bool { return bps > 0 && bps <= 10_000 }

// Clone returns a copy that shares nothing with s.
func (s *OffPeakSchedule) Clone() *OffPeakSchedule {
	if s == nil {
		return nil
	}
	cp := *s
	cp.Peak = slices.Clone(s.Peak)
	for i := range cp.Peak {
		cp.Peak[i].Days = slices.Clone(cp.Peak[i].Days)
	}
	return &cp
}

// WireConstraints 声明模型或供应商级的请求参数卫生与协议扩展策略，在出站前自动协商执行（OCP）。
type WireConstraints struct {
	DisabledParams               []string `json:"disabled_params,omitempty"`
	DisableSamplingWhenReasoning bool     `json:"disable_sampling_when_reasoning,omitempty"`
	AllowedParams                []string `json:"allowed_params,omitempty"`
	VendorOnlyParams             []string `json:"vendor_only_params,omitempty"`
}

// Clone 深拷贝一份 WireConstraints，完整保留禁用参数、推理采样约束与声明式协议扩展字段。
func (w *WireConstraints) Clone() *WireConstraints {
	if w == nil {
		return nil
	}
	return &WireConstraints{
		DisabledParams:               slices.Clone(w.DisabledParams),
		DisableSamplingWhenReasoning: w.DisableSamplingWhenReasoning,
		AllowedParams:                slices.Clone(w.AllowedParams),
		VendorOnlyParams:             slices.Clone(w.VendorOnlyParams),
	}
}

// OverlayRules holds declarative, hot-reloadable classification, wire hygiene,
// bilingual positioning, holiday, and native currency rules so adding
// new model generations or vendor rate sheets requires zero Go code edits (OCP).
type OverlayRules struct {
	SchemaVersion          int                          `json:"schema_version"`
	RelayPrefixes          []string                     `json:"relay_prefixes,omitempty"`
	RelayTagSuffixes       []string                     `json:"relay_tag_suffixes,omitempty"`
	TypeRules              []overlayTypeRule            `json:"type_rules,omitempty"`
	EndpointRules          []overlayEndpointRule        `json:"endpoint_rules,omitempty"`
	ProtocolRules          []overlayProtocolRule        `json:"protocol_rules,omitempty"`
	WireRules              []overlayWireRule            `json:"wire_rules,omitempty"`
	DescriptionRules       []overlayDescriptionRule     `json:"description_rules,omitempty"`
	CachePriceRules        []overlayCachePriceRule      `json:"cache_price_rules,omitempty"`
	HostedSearchRules      []HostedSearchRule           `json:"hosted_search_rules,omitempty"`
	CurrencyPriceOverrides map[string]CardCurrencyPrice `json:"currency_price_overrides,omitempty"`
	Holidays               map[string]holidayCalendar   `json:"holidays,omitempty"`
}

type overlayTypeRule struct {
	ModelType   string   `json:"model_type"`
	ContainsAny []string `json:"contains_any,omitempty"`
	PrefixesAny []string `json:"prefixes_any,omitempty"`
	SuffixesAny []string `json:"suffixes_any,omitempty"`
}

type overlayProtocolRule struct {
	Provider    string   `json:"provider,omitempty"`
	NPM         string   `json:"npm,omitempty"`
	PrefixesAny []string `json:"prefixes_any,omitempty"`
	ContainsAny []string `json:"contains_any,omitempty"`
	Protocol    string   `json:"protocol"`
}

type overlayWireRule struct {
	RequiresReasoning     bool            `json:"requires_reasoning,omitempty"`
	PrefixesAny           []string        `json:"prefixes_any,omitempty"`
	ContainsAny           []string        `json:"contains_any,omitempty"`
	OrHasReasoningOptions bool            `json:"or_has_reasoning_options,omitempty"`
	WireConstraints       WireConstraints `json:"wire_constraints"`
}

type overlayDescriptionRule struct {
	PrefixesAny        []string `json:"prefixes_any,omitempty"`
	ContainsAny        []string `json:"contains_any,omitempty"`
	FamilyContainsAny  []string `json:"family_contains_any,omitempty"`
	MustAlsoContainAny []string `json:"must_also_contain_any,omitempty"`
	Description        string   `json:"description"`
	DescriptionZH      string   `json:"description_zh"`
}

// holidayCalendar lists public holidays as dates of the country itself. Every peak
// window must lie on the same date there and in UTC.
type holidayCalendar struct {
	SourceURL string   `json:"source_url"`
	Dates     []string `json:"dates"`
}

// overlayCachePriceRule gives cache prices as basis points of the input rate.
// ReadBps and WriteBps only fill prices the catalog does not have.
type overlayCachePriceRule struct {
	Provider        string   `json:"provider"`
	Models          []string `json:"models"` // exact IDs: snapshots of one model differ in price
	ReadBps         int64    `json:"read_bps,omitempty"`
	WriteBps        int64    `json:"write_bps,omitempty"`
	Write1hBps      int64    `json:"write_1h_bps,omitempty"`
	ExplicitReadBps int64    `json:"explicit_read_bps,omitempty"`
}

var (
	relayBracketDecoratorRe = regexp.MustCompile(`^(?:\[[^\]]+\]|\([^\)]+\)|【[^】]+】)\s*`)
	trailingShortDateRe     = regexp.MustCompile(`[-_](?:20\d{6}|\d{6}|\d{4})$`)

	defaultOverlaysOnce sync.Once
	defaultOverlays     OverlayRules
)

func builtinOverlays() OverlayRules {
	defaultOverlaysOnce.Do(func() {
		var parsed OverlayRules
		if err := json.Unmarshal(embeddedOverlaysJSON, &parsed); err == nil {
			defaultOverlays = normalizeOverlays(parsed)
		}
	})
	return defaultOverlays
}

func normalizeOverlays(in OverlayRules) OverlayRules {
	if len(in.CurrencyPriceOverrides) > 0 {
		norm := make(map[string]CardCurrencyPrice, len(in.CurrencyPriceOverrides))
		for k, v := range in.CurrencyPriceOverrides {
			key := strings.ToLower(strings.TrimSpace(k))
			if key == "" {
				continue
			}
			code := strings.ToUpper(strings.TrimSpace(v.Currency))
			if code == "" {
				code = "CNY"
			}
			v.Currency = code
			norm[key] = v
		}
		in.CurrencyPriceOverrides = norm
	}
	return in
}

// ParseOverlayRules validates and normalizes a declarative JSON overlay rule document.
func ParseOverlayRules(raw []byte) (OverlayRules, error) {
	var parsed OverlayRules
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return OverlayRules{}, fmt.Errorf("catalog: decode overlay rules: %w", err)
	}
	return normalizeOverlays(parsed), nil
}

// ApplyOverlaysJSON installs custom declarative overlay rules on c and re-enriches
// all currently loaded providers in place without recompiling Go code.
func (c *Catalog) ApplyOverlaysJSON(raw []byte) error {
	if c == nil {
		return nil
	}
	rules, err := ParseOverlayRules(raw)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.detachProvidersLocked()
	c.overlays = &rules
	for pid, ms := range c.providers {
		enrichProviderModelsWithRules(pid, ms, rules)
	}
	c.index = indexEntries(sortedEntries(c.providers, c.names))
	c.mu.Unlock()
	return nil
}

func (c *Catalog) activeOverlaysLocked() OverlayRules {
	if c != nil && c.overlays != nil {
		return *c.overlays
	}
	return builtinOverlays()
}

func matchesAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(s, strings.ToLower(p)) {
			return true
		}
	}
	return false
}

func matchesAnyContains(s string, needles []string) bool {
	for _, n := range needles {
		if n != "" && strings.Contains(s, strings.ToLower(n)) {
			return true
		}
	}
	return false
}

func matchesAnySuffix(s string, suffixes []string) bool {
	for _, sfx := range suffixes {
		if sfx != "" && strings.HasSuffix(s, strings.ToLower(sfx)) {
			return true
		}
	}
	return false
}

// CleanRelayModelSlug strips common 3rd-party relay prefixes/badges ([特价], Pro/, vip/,
// :free, vendor namespaces) while keeping version numbers so cards can match accurately.
func CleanRelayModelSlug(raw string) string {
	return cleanRelayModelSlugWithRules(raw, builtinOverlays())
}

func cleanRelayModelSlugWithRules(raw string, rules OverlayRules) string {
	s := strings.TrimSpace(raw)
	for {
		next := relayBracketDecoratorRe.ReplaceAllString(s, "")
		if next == s {
			break
		}
		s = strings.TrimSpace(next)
	}
	lower := strings.ToLower(s)
	for _, pfx := range rules.RelayPrefixes {
		lp := strings.ToLower(pfx)
		if lp != "" && strings.HasPrefix(lower, lp) {
			s = s[len(lp):]
			lower = strings.ToLower(s)
		}
	}
	for _, tag := range rules.RelayTagSuffixes {
		lt := strings.ToLower(tag)
		if lt != "" && strings.HasSuffix(lower, lt) {
			s = s[:len(s)-len(lt)]
			lower = strings.ToLower(s)
		}
	}
	return strings.TrimSpace(s)
}

// InferModelType classifies a model ID and its modalities into chat, decision,
// embedding, rerank, image, or audio using declarative overlay rules + modality fallback.
func InferModelType(modelID string, mod *Modalities) string {
	return inferModelTypeWithRules(modelID, mod, builtinOverlays())
}

func inferModelTypeWithRules(modelID string, mod *Modalities, rules OverlayRules) string {
	id := strings.ToLower(cleanRelayModelSlugWithRules(modelID, rules))
	for _, r := range rules.TypeRules {
		if r.ModelType != "" && (matchesAnyContains(id, r.ContainsAny) || matchesAnyPrefix(id, r.PrefixesAny) || matchesAnySuffix(id, r.SuffixesAny)) {
			return r.ModelType
		}
	}
	if mod != nil && len(mod.Output) == 1 {
		out0 := strings.ToLower(strings.TrimSpace(mod.Output[0]))
		if out0 == "image" {
			return ModelTypeImage
		}
		if out0 == "audio" && !slices.Contains(mod.Input, "text") {
			return ModelTypeAudio
		}
	}
	return ModelTypeChat
}

func inferProtocolHintWithRules(providerID, modelID, npm string, rules OverlayRules) string {
	pid := strings.ToLower(strings.TrimSpace(providerID))
	mid := strings.ToLower(strings.TrimSpace(modelID))
	npmTrim := strings.ToLower(strings.TrimSpace(npm))
	if inferModelTypeWithRules(mid, nil, rules) == ModelTypeDecision {
		return ProtocolDecision
	}
	for _, r := range rules.ProtocolRules {
		if r.Provider != "" && !strings.EqualFold(r.Provider, pid) {
			continue
		}
		if r.NPM != "" && !strings.EqualFold(r.NPM, npmTrim) {
			continue
		}
		hasNameFilter := len(r.PrefixesAny) > 0 || len(r.ContainsAny) > 0
		if hasNameFilter && !matchesAnyPrefix(mid, r.PrefixesAny) && !matchesAnyContains(mid, r.ContainsAny) {
			continue
		}
		if r.Protocol != "" {
			return r.Protocol
		}
	}
	return ProtocolOpenAIChat
}

func inferWireConstraintsWithRules(_, modelID string, reasoning bool, opts []ReasoningOption, rules OverlayRules) *WireConstraints {
	id := strings.ToLower(cleanRelayModelSlugWithRules(modelID, rules))
	if _, rest, ok := strings.Cut(id, "/"); ok && rest != "" {
		id = rest
	}
	var merged *WireConstraints
	for _, r := range rules.WireRules {
		if r.RequiresReasoning && !reasoning {
			continue
		}
		matched := matchesAnyPrefix(id, r.PrefixesAny) || matchesAnyContains(id, r.ContainsAny) || (r.OrHasReasoningOptions && len(opts) > 0)
		if !matched {
			continue
		}
		if merged == nil {
			merged = r.WireConstraints.Clone()
			continue
		}
		if r.WireConstraints.DisableSamplingWhenReasoning {
			merged.DisableSamplingWhenReasoning = true
		}
		for _, p := range r.WireConstraints.DisabledParams {
			if !slices.Contains(merged.DisabledParams, p) {
				merged.DisabledParams = append(merged.DisabledParams, p)
			}
		}
		for _, p := range r.WireConstraints.AllowedParams {
			if !slices.Contains(merged.AllowedParams, p) {
				merged.AllowedParams = append(merged.AllowedParams, p)
			}
		}
		for _, p := range r.WireConstraints.VendorOnlyParams {
			if !slices.Contains(merged.VendorOnlyParams, p) {
				merged.VendorOnlyParams = append(merged.VendorOnlyParams, p)
			}
		}
	}
	return merged
}

func inferBilingualDescriptionWithRules(modelID, family string, m Model, rules OverlayRules) (en, zh string) {
	id := strings.ToLower(cleanRelayModelSlugWithRules(modelID, rules))
	fam := strings.ToLower(strings.TrimSpace(family))
	mtype := m.ModelType
	if mtype == "" {
		mtype = inferModelTypeWithRules(modelID, m.Modalities, rules)
	}

	switch mtype {
	case ModelTypeDecision:
		return "Calibrated decision and rubric evaluation model for structured yes/no, multi-choice, and scored judgments via /v1/decisions.",
			"结构化决策与量表评审模型，支持通过 /v1/decisions 输出校准后的二元裁决、多选路由与分项打分。"
	case ModelTypeEmbedding:
		return "Dense vector embedding model for semantic retrieval, RAG indexing, and similarity search.",
			"高维向量表征模型，适用于语义检索、知识库索引与相似度匹配。"
	case ModelTypeRerank:
		return "Cross-encoder reranking model for high-precision retrieval candidate ordering.",
			"交叉编码精排模型，用于对召回候选文档做高精度相关性重排。"
	case ModelTypeImage:
		return "Multimodal visual generation and editing model.",
			"多模态图像生成与编辑模型。"
	case ModelTypeAudio:
		return "Speech transcription, synthesis, and real-time voice processing model.",
			"语音识别、自然语音合成与实时音频处理模型。"
	}

	for _, r := range rules.DescriptionRules {
		primary := matchesAnyPrefix(id, r.PrefixesAny) || matchesAnyContains(id, r.ContainsAny) || matchesAnyContains(fam, r.FamilyContainsAny)
		if !primary {
			continue
		}
		if len(r.MustAlsoContainAny) > 0 && !matchesAnyContains(id, r.MustAlsoContainAny) {
			continue
		}
		return r.Description, r.DescriptionZH
	}

	if m.Reasoning != nil && *m.Reasoning {
		return "Multimodal reasoning and tool-use model.", "支持深度思考与工具调用的大语言模型。"
	}
	return "General-purpose language and tool-use model.", "通用对话与工具调用模型。"
}

func buildCuratedCurrencyPriceWithRules(providerID, modelID string, rules OverlayRules) *CardCurrencyPrice {
	if len(rules.CurrencyPriceOverrides) == 0 {
		return nil
	}
	key := strings.ToLower(strings.TrimSpace(providerID)) + "/" + strings.ToLower(strings.TrimSpace(modelID))
	ov, ok := rules.CurrencyPriceOverrides[key]
	if !ok {
		return nil
	}
	cp := cloneCurrencyPrices(map[string]CardCurrencyPrice{ov.Currency: ov})
	if res, exists := cp[strings.ToUpper(strings.TrimSpace(ov.Currency))]; exists {
		return &res
	}
	return nil
}

func applyCachePriceRules(providerID, modelID string, m *Model, rules OverlayRules) {
	fill := func(dst **float64, input *float64, bps int64) {
		if *dst == nil && input != nil && bps > 0 {
			v := *input * float64(bps) / 10_000
			*dst = &v
		}
	}
	for _, r := range rules.CachePriceRules {
		if !strings.EqualFold(r.Provider, strings.TrimSpace(providerID)) ||
			!slices.ContainsFunc(r.Models, func(id string) bool { return strings.EqualFold(id, modelID) }) {
			continue
		}
		fillPrice := func(p *ModelPrice) {
			fill(&p.Cache, p.Input, r.ReadBps)
			fill(&p.CacheWrite, p.Input, r.WriteBps)
			p.Tiers = slices.Clone(p.Tiers) // search results may still hold the old slice
			for i := range p.Tiers {
				fill(&p.Tiers[i].Cache, p.Tiers[i].Input, r.ReadBps)
				fill(&p.Tiers[i].CacheWrite, p.Tiers[i].Input, r.WriteBps)
			}
		}
		fillPrice(&m.ModelPrice)
		m.LaterPrices = slices.Clone(m.LaterPrices)
		for i := range m.LaterPrices {
			fillPrice(&m.LaterPrices[i].ModelPrice)
		}
		m.ExplicitCacheReadBps, m.CacheWrite1hBps = r.ExplicitReadBps, r.Write1hBps
	}
}

func snapshotStemKey(m Model) string {
	base := strings.ToLower(strings.TrimSpace(m.ID))
	base = trailingShortDateRe.ReplaceAllString(base, "")
	return base
}

func familyLineageKey(m Model) string {
	ns := ""
	if idx := strings.IndexByte(m.ID, '/'); idx > 0 {
		ns = strings.ToLower(m.ID[:idx+1])
	}
	if f := strings.TrimSpace(m.Family); f != "" {
		return ns + strings.ToLower(f)
	}
	return snapshotStemKey(m)
}

func formatCompactTokens(n int) string {
	switch {
	case n >= 1_000_000 && n%1_000_000 == 0:
		return fmt.Sprintf("%dM", n/1_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1024 && n%1024 == 0:
		return fmt.Sprintf("%dK", n/1024)
	case n >= 1000:
		return fmt.Sprintf("%dK", int(math.Round(float64(n)/1000)))
	default:
		return fmt.Sprintf("%d", n)
	}
}

// enrichProviderModelsWithRules computes deterministic sibling snapshot relationships
// and fills missing metadata in strict precedence order:
// 1. Upstream catalog JSON fields (highest precedence, untouched if present)
// 2. Declarative OverlayRules (catalog_overlays.json or runtime ApplyOverlaysJSON)
// 3. Structural capability/modality/snapshot-date lineage fallback.
func enrichProviderModelsWithRules(providerID string, models map[string]Model, rules OverlayRules) {
	if len(models) == 0 {
		return
	}
	byStem := map[string][]string{}
	byFamily := map[string][]string{}
	for mid, m := range models {
		if strings.TrimSpace(m.ModelType) == "" {
			m.ModelType = inferModelTypeWithRules(mid, m.Modalities, rules)
		}
		en, zh := inferBilingualDescriptionWithRules(mid, m.Family, m, rules)
		if !m.explicitDesc {
			m.Description = en
		}
		if !m.explicitDescZH {
			m.DescriptionZH = zh
		}
		inferredWC := inferWireConstraintsWithRules(providerID, mid, m.Reasoning != nil && *m.Reasoning, m.ReasoningOptions, rules)
		if m.WireConstraints == nil {
			m.WireConstraints = inferredWC
		} else if inferredWC != nil {
			// A search may still be reading the previous index.
			m.WireConstraints = m.WireConstraints.Clone()
			for _, p := range inferredWC.AllowedParams {
				if !slices.Contains(m.WireConstraints.AllowedParams, p) {
					m.WireConstraints.AllowedParams = append(m.WireConstraints.AllowedParams, p)
				}
			}
			for _, p := range inferredWC.VendorOnlyParams {
				if !slices.Contains(m.WireConstraints.VendorOnlyParams, p) {
					m.WireConstraints.VendorOnlyParams = append(m.WireConstraints.VendorOnlyParams, p)
				}
			}
		}
		applyCachePriceRules(providerID, mid, &m, rules)
		models[mid] = m
		if sk := snapshotStemKey(m); sk != "" {
			byStem[sk] = append(byStem[sk], mid)
		}
		if fk := familyLineageKey(m); fk != "" {
			byFamily[fk] = append(byFamily[fk], mid)
		}
	}

	sortIDs := func(ids []string) {
		sort.Slice(ids, func(i, j int) bool {
			mi, mj := models[ids[i]], models[ids[j]]
			di, dj := mi.ReleaseDate, mj.ReleaseDate
			if di != dj && di != "" && dj != "" {
				return di < dj
			}
			iDated, jDated := trailingShortDateRe.MatchString(mi.ID), trailingShortDateRe.MatchString(mj.ID)
			if iDated != jDated {
				return !iDated && jDated
			}
			return mi.ID < mj.ID
		})
	}

	applyLineagePass := func(groups map[string][]string) {
		for _, ids := range groups {
			if len(ids) < 2 {
				continue
			}
			sortIDs(ids)
			latestActiveID := ""
			for i := len(ids) - 1; i >= 0; i-- {
				if c := models[ids[i]]; !c.Retired && c.Status != "deprecated" {
					latestActiveID = c.ID
					break
				}
			}
			if latestActiveID != "" {
				lm := models[latestActiveID]
				lm.IsLatestSnapshot = true
				models[latestActiveID] = lm
			}
			for idx, id := range ids {
				cur := models[id]
				if (cur.Retired || cur.Status == "deprecated") && cur.SuccessorModel == "" && latestActiveID != "" && latestActiveID != id {
					cur.SuccessorModel = latestActiveID
				}
				if idx > 0 && len(cur.WhatsNew) == 0 {
					prev := models[ids[idx-1]]
					enDiffs, zhDiffs := computeDeterministicDiff(prev, cur)
					if len(enDiffs) > 0 {
						cur.ComparedTo = prev.ID
						cur.WhatsNew = enDiffs
						cur.WhatsNewZH = zhDiffs
					}
				}
				models[id] = cur
			}
		}
	}

	applyLineagePass(byStem)
	applyLineagePass(byFamily)
}

func computeDeterministicDiff(prev, cur Model) (en, zh []string) {
	if prev.Context > 0 && cur.Context > prev.Context {
		en = append(en, fmt.Sprintf("Context %s → %s", formatCompactTokens(prev.Context), formatCompactTokens(cur.Context)))
		zh = append(zh, fmt.Sprintf("上下文 %s → %s", formatCompactTokens(prev.Context), formatCompactTokens(cur.Context)))
	}
	if prev.MaxOutput > 0 && cur.MaxOutput > prev.MaxOutput {
		en = append(en, fmt.Sprintf("Max output %s → %s", formatCompactTokens(prev.MaxOutput), formatCompactTokens(cur.MaxOutput)))
		zh = append(zh, fmt.Sprintf("最大输出 %s → %s", formatCompactTokens(prev.MaxOutput), formatCompactTokens(cur.MaxOutput)))
	}
	prevReason := prev.Reasoning != nil && *prev.Reasoning
	curReason := cur.Reasoning != nil && *cur.Reasoning
	if !prevReason && curReason {
		en = append(en, "+ Reasoning")
		zh = append(zh, "新增深度思考")
	}
	prevStruct := prev.StructuredOutput != nil && *prev.StructuredOutput
	curStruct := cur.StructuredOutput != nil && *cur.StructuredOutput
	if !prevStruct && curStruct {
		en = append(en, "+ Structured output")
		zh = append(zh, "新增结构化输出")
	}
	prevTool := prev.ToolCall != nil && *prev.ToolCall
	curTool := cur.ToolCall != nil && *cur.ToolCall
	if !prevTool && curTool {
		en = append(en, "+ Tool calling")
		zh = append(zh, "新增工具调用")
	}
	// The catalog converts CNY prices with rates that differ by up to a tenth, so a
	// smaller difference is no lower price.
	if prev.Input != nil && cur.Input != nil && *prev.Input > 0 {
		if pct := int(math.Round((1 - *cur.Input / *prev.Input) * 100)); pct > 10 {
			en = append(en, fmt.Sprintf("Input price -%d%%", pct))
			zh = append(zh, fmt.Sprintf("输入单价下降 %d%%", pct))
		}
	}
	if len(en) == 0 && cur.ReleaseDate != "" && prev.ReleaseDate != "" && cur.ReleaseDate > prev.ReleaseDate {
		en = append(en, fmt.Sprintf("Updated snapshot (%s)", cur.ReleaseDate))
		zh = append(zh, fmt.Sprintf("最新权重快照（%s）", cur.ReleaseDate))
	}
	return en, zh
}
