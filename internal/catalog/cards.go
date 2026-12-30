package catalog

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed models_dev_snapshot.json
var embeddedSnapshotJSON []byte

const (
	ProtocolOpenAIChat        = "openai-chat"
	ProtocolAnthropicMessages = "anthropic-messages"
	ProtocolOpenAIResponses   = "openai-responses"

	PriceSourceCatalog = "catalog"
	PriceSourceUnknown = "unknown"

	EmbeddedSnapshotSourceURL = "https://models.dev/api.json"
)

type embeddedSnapshot struct {
	SchemaVersion   int                         `json:"schema_version"`
	SourceURL       string                      `json:"source_url"`
	CapturedAt      string                      `json:"captured_at"`
	InputSHA256     string                      `json:"input_sha256"`
	GeneratorSHA256 string                      `json:"generator_sha256"`
	Providers       map[string]snapshotProvider `json:"providers"`
	PricesURL       string                      `json:"prices_url,omitempty"`
	PricesSHA256    string                      `json:"prices_sha256,omitempty"`
}

type snapshotProvider struct {
	Name   string                   `json:"n"`
	API    string                   `json:"a"`
	NPM    string                   `json:"p"`
	Models map[string]snapshotModel `json:"m"`
}

type snapshotReasoningOption struct {
	Type   string   `json:"t"`
	Values []string `json:"v,omitempty"`
	Min    *int     `json:"min,omitempty"`
	Max    *int     `json:"max,omitempty"`
}

type snapshotCostTier struct {
	AboveTokens int64    `json:"a"`
	Input       *float64 `json:"i,omitempty"`
	Output      *float64 `json:"o,omitempty"`
	CacheRead   *float64 `json:"r,omitempty"`
	CacheWrite  *float64 `json:"w,omitempty"`
}

type snapshotCost struct {
	Input             *float64           `json:"i"`
	Output            *float64           `json:"o"`
	CacheRead         *float64           `json:"r"`
	CacheWrite        *float64           `json:"w"`
	ExplicitCacheRead *float64           `json:"e,omitempty"`
	Tiers             []snapshotCostTier `json:"t,omitempty"`
}

type snapshotLaterPrice struct {
	From    string           `json:"d"`
	Cost    snapshotCost     `json:"p"`
	OffPeak *OffPeakSchedule `json:"op,omitempty"`
}

type snapshotModel struct {
	Name             string                    `json:"n"`
	CanonicalID      string                    `json:"c"`
	Family           string                    `json:"f"`
	ReleaseDate      string                    `json:"d,omitempty"`
	LastUpdated      string                    `json:"u,omitempty"`
	Status           string                    `json:"st,omitempty"`
	ToolCall         *bool                     `json:"t"`
	Reasoning        *bool                     `json:"r"`
	ReasoningOptions []snapshotReasoningOption `json:"ro,omitempty"`
	StructuredOutput *bool                     `json:"s"`
	Modalities       *snapshotModalities       `json:"m"`
	Cost             snapshotCost              `json:"p"`
	OffPeak          *OffPeakSchedule          `json:"op,omitempty"`
	LaterPrices      []snapshotLaterPrice      `json:"nx,omitempty"`
	KeepPrice        bool                      `json:"k,omitempty"`
	Limit            struct {
		Context int `json:"c"`
		Output  int `json:"o"`
	} `json:"l"`
}

type snapshotModalities struct {
	Input  []string `json:"i"`
	Output []string `json:"o"`
}

func (c snapshotCost) price(offPeak *OffPeakSchedule) ModelPrice {
	p := ModelPrice{Input: c.Input, Output: c.Output, Cache: c.CacheRead, CacheWrite: c.CacheWrite, ExplicitCacheRead: c.ExplicitCacheRead, OffPeak: offPeak}
	for _, t := range c.Tiers {
		p.Tiers = append(p.Tiers, CostTier{AboveTokens: t.AboveTokens, Input: t.Input, Output: t.Output, Cache: t.CacheRead, CacheWrite: t.CacheWrite})
	}
	return p
}

// CardPriceTier carries integer microdollar per-1M-token rates for one context tier.
type CardPriceTier struct {
	AboveTokens                 int64  `json:"above_tokens"`
	InputMicrodollarsPer1M      *int64 `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrodollarsPer1M     *int64 `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrodollarsPer1M  *int64 `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrodollarsPer1M *int64 `json:"cache_write_microdollars_per_1m,omitempty"`
}

// ModelInfoCard carries structured UI and pricing metadata for one model.
type ModelInfoCard struct {
	ID                          string                       `json:"id"`
	DisplayName                 string                       `json:"display_name"`
	ProviderID                  string                       `json:"provider_id"`
	ReleaseDate                 string                       `json:"release_date,omitempty"`
	LastUpdated                 string                       `json:"last_updated,omitempty"`
	Status                      string                       `json:"status,omitempty"`
	Retired                     bool                         `json:"retired,omitempty"`
	ContextWindow               int                          `json:"context_window"`
	MaxOutput                   int                          `json:"max_output"`
	Modalities                  []string                     `json:"modalities"`
	Reasoning                   bool                         `json:"reasoning"`
	ReasoningOptions            []ReasoningOption            `json:"reasoning_options,omitempty"`
	ToolCall                    bool                         `json:"tool_call"`
	StructuredOutput            bool                         `json:"structured_output"`
	ProtocolHint                string                       `json:"protocol_hint"`
	PriceSource                 string                       `json:"price_source"`
	InputMicrodollarsPer1M      *int64                       `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrodollarsPer1M     *int64                       `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrodollarsPer1M  *int64                       `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrodollarsPer1M *int64                       `json:"cache_write_microdollars_per_1m,omitempty"`
	Tiers                       []CardPriceTier              `json:"tiers,omitempty"`
	Currency                    string                       `json:"currency,omitempty"`
	Prices                      map[string]CardCurrencyPrice `json:"prices,omitempty"`
	ModelType                   string                       `json:"model_type,omitempty"`
	Description                 string                       `json:"description,omitempty"`
	DescriptionZH               string                       `json:"description_zh,omitempty"`
	DeprecationDate             string                       `json:"deprecation_date,omitempty"`
	SunsetDate                  string                       `json:"sunset_date,omitempty"`
	SuccessorModel              string                       `json:"successor_model,omitempty"`
	ComparedTo                  string                       `json:"compared_to,omitempty"`
	WhatsNew                    []string                     `json:"whats_new,omitempty"`
	WhatsNewZH                  []string                     `json:"whats_new_zh,omitempty"`
	IsLatestSnapshot            bool                         `json:"is_latest_snapshot,omitempty"`
	WireConstraints             *WireConstraints             `json:"wire_constraints,omitempty"`
	OffPeak                     *OffPeakSchedule             `json:"off_peak,omitempty"`
	ExplicitCacheReadBps        int64                        `json:"explicit_cache_read_bps,omitempty"`
	CacheWrite1hBps             int64                        `json:"cache_write_1h_bps,omitempty"`
	PricedAt                    time.Time                    `json:"-"` // the date of the prices in USD
}

type embeddedTemplate struct {
	providers  map[string]apiProvider
	built      *Catalog
	capturedAt time.Time
	sourceURL  string
	err        error
}

var (
	embeddedOnce  sync.Once
	embeddedCache embeddedTemplate
)

func decodeSnapshotBytes(data []byte) embeddedTemplate {
	var snapshot embeddedSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return embeddedTemplate{err: fmt.Errorf("catalog: decode embedded snapshot: %w", err)}
	}
	capturedAt, err := time.Parse("2006-01-02", snapshot.CapturedAt)
	if snapshot.SchemaVersion != 1 || snapshot.SourceURL == "" || len(snapshot.InputSHA256) != 64 || len(snapshot.GeneratorSHA256) != 64 || err != nil {
		return embeddedTemplate{err: fmt.Errorf("catalog: embedded snapshot has invalid metadata")}
	}
	raw := make(map[string]apiProvider, len(snapshot.Providers))
	for providerID, provider := range snapshot.Providers {
		models := make(map[string]apiModel, len(provider.Models))
		for modelID, model := range provider.Models {
			converted := apiModel{
				Name:             model.Name,
				CanonicalID:      model.CanonicalID,
				Family:           model.Family,
				ReleaseDate:      model.ReleaseDate,
				LastUpdated:      model.LastUpdated,
				Status:           model.Status,
				ToolCall:         model.ToolCall,
				Reasoning:        model.Reasoning,
				StructuredOutput: model.StructuredOutput,
				OffPeak:          model.OffPeak,
				KeepPrice:        model.KeepPrice,
			}
			if len(model.ReasoningOptions) > 0 {
				ro := make([]ReasoningOption, 0, len(model.ReasoningOptions))
				for _, item := range model.ReasoningOptions {
					ro = append(ro, ReasoningOption{
						Type:   item.Type,
						Values: slices.Clone(item.Values),
						Min:    cloneIntPtr(item.Min),
						Max:    cloneIntPtr(item.Max),
					})
				}
				converted.ReasoningOptions = ro
			}
			converted.Cost.Input = model.Cost.Input
			converted.Cost.Output = model.Cost.Output
			converted.Cost.CacheRead = model.Cost.CacheRead
			converted.Cost.CacheWrite = model.Cost.CacheWrite
			converted.Cost.ExplicitCacheRead = model.Cost.ExplicitCacheRead
			for _, later := range model.LaterPrices {
				converted.LaterPrices = append(converted.LaterPrices, LaterPrice{From: later.From, ModelPrice: later.Cost.price(later.OffPeak)})
			}
			if len(model.Cost.Tiers) > 0 {
				tiers := make([]apiCostTier, 0, len(model.Cost.Tiers))
				for _, t := range model.Cost.Tiers {
					var item apiCostTier
					item.Input = t.Input
					item.Output = t.Output
					item.CacheRead = t.CacheRead
					item.CacheWrite = t.CacheWrite
					item.Tier.Type = "context"
					item.Tier.Size = t.AboveTokens
					tiers = append(tiers, item)
				}
				converted.Cost.Tiers = tiers
			}
			converted.Limit.Context = model.Limit.Context
			converted.Limit.Output = model.Limit.Output
			if model.Modalities != nil {
				converted.Modalities = &Modalities{
					Input:  slices.Clone(model.Modalities.Input),
					Output: slices.Clone(model.Modalities.Output),
				}
			}
			models[modelID] = converted
		}
		raw[providerID] = apiProvider{Name: provider.Name, API: provider.API, NPM: provider.NPM, Models: models}
	}
	if len(raw) == 0 || countSnapshotModels(raw) == 0 {
		return embeddedTemplate{err: fmt.Errorf("catalog: embedded snapshot has zero models")}
	}
	return embeddedTemplate{
		providers:  raw,
		capturedAt: capturedAt,
		sourceURL:  snapshot.SourceURL,
	}
}

// loadEmbeddedTemplate 仅解析并校验内嵌快照一次，返回包级只读模板。
func loadEmbeddedTemplate() embeddedTemplate {
	embeddedOnce.Do(func() {
		embeddedCache = decodeSnapshotBytes(embeddedSnapshotJSON)
		if embeddedCache.err == nil {
			ref := New()
			ref.setAt("embedded:models.dev", embeddedCache.providers, embeddedCache.capturedAt, embeddedCache.sourceURL)
			embeddedCache.built = ref
		}
	})
	return embeddedCache
}

func (c *Catalog) loadSnapshotBytes(data []byte) error {
	tpl := decodeSnapshotBytes(data)
	if tpl.err != nil {
		return c.setErr(tpl.err)
	}
	c.setAt("embedded:models.dev", tpl.providers, tpl.capturedAt, tpl.sourceURL)
	return nil
}

func cloneBoolPtr(v *bool) *bool {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func cloneFloatPtr(v *float64) *float64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

// NewEmbedded returns a Catalog pre-seeded with the embedded models.dev snapshot.
func NewEmbedded() *Catalog { c := New(); _ = c.LoadEmbedded(); return c }

// LoadEmbedded loads the bundled offline models.dev snapshot into the catalog.
func (c *Catalog) LoadEmbedded() error {
	tpl := loadEmbeddedTemplate()
	if tpl.err != nil {
		return c.setErr(tpl.err)
	}
	ref := tpl.built
	// The template is immutable. Each Catalog owns its clock, client, sync state
	// and overlays. Writers that enrich models in place detach the provider maps.
	c.mu.Lock()
	c.providers, c.names, c.endpoints, c.npms, c.index = ref.providers, ref.names, ref.endpoints, ref.npms, ref.index
	c.sharedProviders = true
	c.loadedAt, c.source, c.err = time.Now(), ref.source, nil
	c.snapshotCapturedAt, c.snapshotSourceURL, c.syncFailedAt = ref.snapshotCapturedAt, ref.snapshotSourceURL, time.Time{}
	c.mu.Unlock()
	return nil
}

// USDToMicrodollars converts a USD-per-1M-tokens pointer into integer microdollars.
func USDToMicrodollars(usd *float64) *int64 {
	if usd == nil || math.IsNaN(*usd) || math.IsInf(*usd, 0) || *usd < 0 || *usd*1_000_000 >= float64(math.MaxInt64) {
		return nil
	}
	v := int64(math.Round(*usd * 1_000_000))
	if *usd > 0 && v == 0 {
		v = 1
	}
	return &v
}

// InferProtocolHint returns the preferred native passthrough protocol for a provider/model pair.
func InferProtocolHint(providerID, modelID, npm string) string {
	return inferProtocolHintWithRules(providerID, modelID, npm, builtinOverlays())
}

// LookupCard returns rich metadata for a provider/model pair.
func (c *Catalog) LookupCard(providerID, modelID string) (ModelInfoCard, bool) {
	pid, mid := strings.TrimSpace(providerID), strings.TrimSpace(modelID)
	if pid == "" {
		if p, m, ok := strings.Cut(mid, "/"); ok {
			pid, mid = p, m
		}
	}
	if c == nil || mid == "" {
		return unknownCard(pid, mid), false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if m, ok := c.providers[pid][mid]; ok {
		return buildCardWithRules(pid, m.at(c.now()), c.npms[pid], c.activeOverlaysLocked()), true
	}
	if lp := strings.ToLower(strings.TrimSpace(pid)); lp != pid {
		if m, ok := c.providers[lp][mid]; ok {
			return buildCardWithRules(lp, m.at(c.now()), c.npms[lp], c.activeOverlaysLocked()), true
		}
	}
	return unknownCard(pid, mid), false
}

// ListCards returns sorted ModelInfoCards for providerID (or all providers when empty).
func (c *Catalog) ListCards(providerID string) []ModelInfoCard {
	if c == nil {
		return []ModelInfoCard{}
	}
	pid := strings.TrimSpace(providerID)
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := []ModelInfoCard{}
	for p, models := range c.providers {
		if pid != "" && p != pid {
			continue
		}
		rules := c.activeOverlaysLocked()
		for _, m := range models {
			out = append(out, buildCardWithRules(p, m.at(c.now()), c.npms[p], rules))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ProviderID != out[j].ProviderID {
			return out[i].ProviderID < out[j].ProviderID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func unknownCard(providerID, modelID string) ModelInfoCard {
	return ModelInfoCard{ID: modelID, DisplayName: modelID, ProviderID: providerID, Modalities: []string{}, ProtocolHint: InferProtocolHint(providerID, modelID, ""), PriceSource: PriceSourceUnknown}
}

func buildCard(providerID string, m Model, npm string) ModelInfoCard {
	return buildCardWithRules(providerID, m, npm, builtinOverlays())
}

func buildCardWithRules(providerID string, m Model, npm string, rules OverlayRules) ModelInfoCard {
	display := strings.TrimSpace(m.Name)
	if display == "" {
		display = m.ID
	}
	in, out := USDToMicrodollars(m.Input), USDToMicrodollars(m.Output)
	source := PriceSourceUnknown
	if in != nil && out != nil {
		source = PriceSourceCatalog
	}
	var cardTiers []CardPriceTier
	if source == PriceSourceCatalog && len(m.Tiers) > 0 {
		for _, t := range m.Tiers {
			tIn, tOut := USDToMicrodollars(t.Input), USDToMicrodollars(t.Output)
			if t.AboveTokens <= 0 || tIn == nil || tOut == nil {
				continue
			}
			cardTiers = append(cardTiers, CardPriceTier{
				AboveTokens:                 t.AboveTokens,
				InputMicrodollarsPer1M:      tIn,
				OutputMicrodollarsPer1M:     tOut,
				CacheReadMicrodollarsPer1M:  USDToMicrodollars(t.Cache),
				CacheWriteMicrodollarsPer1M: USDToMicrodollars(t.CacheWrite),
			})
		}
	}
	cr, cw := USDToMicrodollars(m.Cache), USDToMicrodollars(m.CacheWrite)
	prices := cloneCurrencyPrices(m.Prices)
	if source == PriceSourceCatalog {
		if prices == nil {
			prices = map[string]CardCurrencyPrice{}
		}
		if _, hasUSD := prices["USD"]; !hasUSD {
			prices["USD"] = CardCurrencyPrice{
				Currency:              "USD",
				InputMicrosPer1M:      in,
				OutputMicrosPer1M:     out,
				CacheReadMicrosPer1M:  cr,
				CacheWriteMicrosPer1M: cw,
				Tiers:                 slices.Clone(cardTiers),

				ExplicitCacheReadMicrosPer1M: USDToMicrodollars(m.ExplicitCacheRead),
			}
		}
		if ov := buildCuratedCurrencyPriceWithRules(providerID, m.ID, rules); ov != nil {
			if _, exists := prices[ov.Currency]; !exists {
				prices[ov.Currency] = *ov
			}
		}
	} else if len(prices) > 0 {
		source = PriceSourceCatalog
	}
	mtype := m.ModelType
	if mtype == "" {
		mtype = inferModelTypeWithRules(m.ID, m.Modalities, rules)
	}
	wc := m.WireConstraints.Clone()
	curCode := ""
	if source == PriceSourceCatalog {
		curCode = "USD"
	}
	return ModelInfoCard{
		ID: m.ID, DisplayName: display, ProviderID: providerID,
		ReleaseDate: m.ReleaseDate, LastUpdated: m.LastUpdated,
		Status: m.Status, Retired: m.Retired || m.Status == "deprecated",
		ContextWindow: m.Context, MaxOutput: m.MaxOutput,
		Modalities: normalizeModalities(m.Modalities), Reasoning: m.Reasoning != nil && *m.Reasoning,
		ReasoningOptions: normalizeReasoningOptions(m.ReasoningOptions),
		ToolCall:         m.ToolCall != nil && *m.ToolCall, StructuredOutput: m.StructuredOutput != nil && *m.StructuredOutput,
		ProtocolHint: inferProtocolHintWithRules(providerID, m.ID, npm, rules), PriceSource: source,
		InputMicrodollarsPer1M: in, OutputMicrodollarsPer1M: out,
		CacheReadMicrodollarsPer1M: cr, CacheWriteMicrodollarsPer1M: cw,
		Tiers: cardTiers, Currency: curCode, Prices: prices,
		ModelType: mtype, Description: m.Description, DescriptionZH: m.DescriptionZH,
		DeprecationDate: m.DeprecationDate, SunsetDate: m.SunsetDate, SuccessorModel: m.SuccessorModel,
		ComparedTo: m.ComparedTo, WhatsNew: slices.Clone(m.WhatsNew), WhatsNewZH: slices.Clone(m.WhatsNewZH),
		IsLatestSnapshot: m.IsLatestSnapshot, WireConstraints: wc, OffPeak: m.OffPeak.Clone(),
		ExplicitCacheReadBps: m.ExplicitCacheReadBps, CacheWrite1hBps: m.CacheWrite1hBps, PricedAt: m.PricedAt,
	}
}

func normalizeModalities(mod *Modalities) []string {
	if mod == nil {
		return []string{}
	}
	var text, vision, audio bool
	for _, item := range mod.Input {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "text":
			text = true
		case "image", "vision":
			vision = true
		case "audio":
			audio = true
		}
	}
	for _, item := range mod.Output {
		switch strings.ToLower(strings.TrimSpace(item)) {
		case "text":
			text = true
		case "audio":
			audio = true
		}
	}
	out := make([]string, 0, 3)
	for _, m := range []struct {
		ok   bool
		name string
	}{{text, "text"}, {vision, "vision"}, {audio, "audio"}} {
		if m.ok {
			out = append(out, m.name)
		}
	}
	return out
}

// LookupCardCanonical resolves a rich ModelInfoCard even when an upstream relay
// mangles the model ID with badges ([特价], Pro/, vip/, :free, vendor prefixes).
// Exact provider+model matches always take precedence; canonical display fallback
// preserves capability/description/limit metadata while marking PriceSourceUnknown
// when falling across providers so relay rates are never misattributed.
func (c *Catalog) LookupCardCanonical(providerID, rawModelID string) (ModelInfoCard, bool) {
	if card, ok := c.LookupCard(providerID, rawModelID); ok {
		return card, true
	}
	cleaned := CleanRelayModelSlug(rawModelID)
	if cleaned != "" && cleaned != rawModelID {
		if card, ok := c.LookupCard(providerID, cleaned); ok {
			card.ID = strings.TrimSpace(rawModelID)
			return card, true
		}
	}
	if c == nil {
		return unknownCard(providerID, rawModelID), false
	}
	// Compare the display match and the price source on a single snapshot.
	c.mu.RLock()
	defer c.mu.RUnlock()
	if m, ok := c.lookupCanonicalDisplayLocked(providerID, cleaned); ok {
		card := buildCard(providerID, m, "")
		card.ID = strings.TrimSpace(rawModelID)
		// Cross-provider canonical fallback keeps specs/descriptions/wire constraints
		// without claiming another supplier's list price as exact.
		if providerID == "" || c.providers[providerID][m.ID].ID == "" {
			card.PriceSource = PriceSourceUnknown
			card.Currency = ""
			card.Prices = nil
			card.InputMicrodollarsPer1M = nil
			card.OutputMicrodollarsPer1M = nil
			card.CacheReadMicrodollarsPer1M = nil
			card.CacheWriteMicrodollarsPer1M = nil
			card.Tiers = nil
		}
		return card, true
	}
	return unknownCard(providerID, rawModelID), false
}
