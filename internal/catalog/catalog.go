// Package catalog syncs model metadata and list prices from models.dev.
package catalog

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	maxSnapshotBytes   int64 = 32 << 20
	defaultSyncTimeout       = 20 * time.Second
)

var syncClient = &http.Client{
	Timeout: defaultSyncTimeout,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// redactCatalogSource 对同步源 URL 脱敏，仅保留协议、主机与路径，隐藏鉴权信息、查询串与畸形输入原文。
func redactCatalogSource(raw string) string {
	if raw == "" || strings.HasPrefix(raw, "embedded:") {
		return raw
	}
	parsed, err := url.Parse(raw)
	if err != nil || (!strings.EqualFold(parsed.Scheme, "http") && !strings.EqualFold(parsed.Scheme, "https")) || parsed.Host == "" || parsed.Opaque != "" {
		return "<invalid>"
	}
	parsed.User = nil
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	parsed.Fragment = ""
	parsed.RawFragment = ""
	return parsed.String()
}

// redactCatalogError 剥离 *url.Error 内层可能回显原始 URL 或端口明文的错误文本。
func redactCatalogError(err error) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		// Go url.Parse 的错误信息（例如非法端口）会直接包含输入片段，需统一收口。
		if urlErr.Op == "parse" {
			return fmt.Errorf("%s %q: invalid URL", urlErr.Op, redactCatalogSource(urlErr.URL))
		}
		// 缺双斜杠的输入会触发不支持的协议提示并在文本中暴露 scheme 原文。
		if urlErr.Err != nil && strings.Contains(urlErr.Err.Error(), "unsupported protocol scheme") {
			return fmt.Errorf("%s %q: unsupported protocol scheme", urlErr.Op, redactCatalogSource(urlErr.URL))
		}
		return fmt.Errorf("%s %q: %w", urlErr.Op, redactCatalogSource(urlErr.URL), redactCatalogError(urlErr.Err))
	}
	return err
}

// ReasoningOption describes one models.dev reasoning capability configuration
// (toggle, effort level list, or token budget bounds).
type ReasoningOption struct {
	Type   string   `json:"type"`
	Values []string `json:"values,omitempty"`
	Min    *int     `json:"min,omitempty"`
	Max    *int     `json:"max,omitempty"`
}

// CostTier describes context-window-tiered token prices that apply when total
// prompt context tokens strictly exceed AboveTokens.
type CostTier struct {
	AboveTokens int64    `json:"above_tokens"`
	Input       *float64 `json:"input_per_mtok,omitempty"`
	Output      *float64 `json:"output_per_mtok,omitempty"`
	Cache       *float64 `json:"cache_read_per_mtok,omitempty"`
	CacheWrite  *float64 `json:"cache_write_per_mtok,omitempty"`
}

// ModelPrice is the price of a standard request in USD per 1M tokens. With an
// off-peak discount it is the peak price.
type ModelPrice struct {
	Input      *float64   `json:"input_per_mtok"`
	Output     *float64   `json:"output_per_mtok"`
	Cache      *float64   `json:"cache_read_per_mtok,omitempty"`
	CacheWrite *float64   `json:"cache_write_per_mtok,omitempty"`
	Tiers      []CostTier `json:"tiers,omitempty"`
	// ExplicitCacheRead is the price of reading a cache that the request asked for
	// with cache_control, when it differs from Cache.
	ExplicitCacheRead *float64         `json:"explicit_cache_read_per_mtok,omitempty"`
	OffPeak           *OffPeakSchedule `json:"off_peak,omitempty"`
}

func (p ModelPrice) clone() ModelPrice {
	return ModelPrice{
		Input: cloneFloatPtr(p.Input), Output: cloneFloatPtr(p.Output),
		Cache: cloneFloatPtr(p.Cache), CacheWrite: cloneFloatPtr(p.CacheWrite),
		Tiers: cloneCostTiers(p.Tiers), ExplicitCacheRead: cloneFloatPtr(p.ExplicitCacheRead), OffPeak: p.OffPeak.Clone(),
	}
}

// LaterPrice replaces the price of a model from a UTC date on. The provider has
// announced it, for example as the end of a promotion.
type LaterPrice struct {
	From string `json:"from"` // 2027-01-01
	ModelPrice
}

// at returns the model with the price of one moment.
func (m Model) at(now time.Time) Model {
	day := now.UTC().Format(time.DateOnly)
	for _, later := range m.LaterPrices { // in the order of their dates
		if later.From <= day {
			m.ModelPrice = later.ModelPrice
		}
	}
	return m
}

// Model is what Tollarch uses from a models.dev entry.
type Model struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	ModelPrice
	LaterPrices      []LaterPrice                 `json:"-"`
	Context          int                          `json:"context,omitempty"`
	CanonicalID      string                       `json:"canonical_model_id,omitempty"`
	Family           string                       `json:"family,omitempty"`
	ReleaseDate      string                       `json:"release_date,omitempty"`
	LastUpdated      string                       `json:"last_updated,omitempty"`
	Status           string                       `json:"status,omitempty"`
	Retired          bool                         `json:"retired,omitempty"`
	MaxOutput        int                          `json:"max_output,omitempty"`
	ToolCall         *bool                        `json:"tool_call,omitempty"`
	Reasoning        *bool                        `json:"reasoning,omitempty"`
	ReasoningOptions []ReasoningOption            `json:"reasoning_options,omitempty"`
	StructuredOutput *bool                        `json:"structured_output,omitempty"`
	Modalities       *Modalities                  `json:"modalities,omitempty"`
	Ubiquity         int                          `json:"ubiquity,omitempty"`
	ModelType        string                       `json:"model_type,omitempty"`
	Description      string                       `json:"description,omitempty"`
	DescriptionZH    string                       `json:"description_zh,omitempty"`
	DeprecationDate  string                       `json:"deprecation_date,omitempty"`
	SunsetDate       string                       `json:"sunset_date,omitempty"`
	SuccessorModel   string                       `json:"successor_model,omitempty"`
	ComparedTo       string                       `json:"compared_to,omitempty"`
	WhatsNew         []string                     `json:"whats_new,omitempty"`
	WhatsNewZH       []string                     `json:"whats_new_zh,omitempty"`
	IsLatestSnapshot bool                         `json:"is_latest_snapshot,omitempty"`
	WireConstraints  *WireConstraints             `json:"wire_constraints,omitempty"`
	Prices           map[string]CardCurrencyPrice `json:"prices,omitempty"`
	// ExplicitCacheReadBps prices reads of a cache the request asked for with
	// cache_control, as basis points of the input rate. 0: same as Cache.
	ExplicitCacheReadBps int64 `json:"explicit_cache_read_bps,omitempty"`
	// CacheWrite1hBps prices writes to a cache kept for one hour, likewise. 0: same as CacheWrite.
	CacheWrite1hBps int64 `json:"cache_write_1h_bps,omitempty"`
	// PricedAt is the date of the catalog that ModelPrice comes from.
	PricedAt       time.Time `json:"-"`
	explicitDesc   bool
	explicitDescZH bool
}

type Modalities struct {
	Input  []string `json:"input,omitempty"`
	Output []string `json:"output,omitempty"`
}

// Catalog holds providers -> models.
type Catalog struct {
	mu              sync.RWMutex
	providers       map[string]map[string]Model
	sharedProviders bool
	names           map[string]string
	endpoints       map[string][]string
	npms            map[string]string
	index           entryIndex
	loadedAt        time.Time
	source          string
	syncURL         string
	synced          bool   // read from its source at least once
	afterSync       func() // see AfterSync
	err             error
	maxBytes        int64

	snapshotCapturedAt time.Time
	snapshotSourceURL  string
	syncFailedAt       time.Time
	clientProvider     func() *http.Client
	overlays           *OverlayRules
	clock              func() time.Time // nil: time.Now
}

func (c *Catalog) now() time.Time {
	if c.clock != nil {
		return c.clock()
	}
	return time.Now()
}

// SetHTTPClientProvider configures an optional HTTP client factory (for example,
// routing remote catalog syncs through an outbound proxy in Mainland China)
// while keeping internal/catalog free of internal package imports.
func (c *Catalog) SetHTTPClientProvider(fn func() *http.Client) {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.clientProvider = fn
	c.mu.Unlock()
}

func (c *Catalog) httpClient() *http.Client {
	if c != nil {
		c.mu.RLock()
		fn := c.clientProvider
		c.mu.RUnlock()
		if fn != nil {
			if cl := fn(); cl != nil {
				return cl
			}
		}
	}
	return syncClient
}

// New returns an empty catalog.
func New() *Catalog { return &Catalog{providers: map[string]map[string]Model{}} }

type apiCostRates struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

type apiCostTier struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
	Tier       struct {
		Type string `json:"type"`
		Size int64  `json:"size"`
	} `json:"tier"`
}

type apiModel struct {
	Name             string                       `json:"name"`
	CanonicalID      string                       `json:"canonical_model_id"`
	Family           string                       `json:"family"`
	ReleaseDate      string                       `json:"release_date"`
	LastUpdated      string                       `json:"last_updated"`
	Status           string                       `json:"status"`
	ToolCall         *bool                        `json:"tool_call"`
	Reasoning        *bool                        `json:"reasoning"`
	ReasoningOptions []ReasoningOption            `json:"reasoning_options"`
	StructuredOutput *bool                        `json:"structured_output"`
	Modalities       *Modalities                  `json:"modalities"`
	ModelType        string                       `json:"model_type,omitempty"`
	Description      string                       `json:"description,omitempty"`
	DescriptionZH    string                       `json:"description_zh,omitempty"`
	DeprecationDate  string                       `json:"deprecation_date,omitempty"`
	SunsetDate       string                       `json:"sunset_date,omitempty"`
	SuccessorModel   string                       `json:"successor_model,omitempty"`
	WireConstraints  *WireConstraints             `json:"wire_constraints,omitempty"`
	OffPeak          *OffPeakSchedule             `json:"off_peak,omitempty"`
	Prices           map[string]CardCurrencyPrice `json:"prices,omitempty"`
	// Only the bundled catalog has the next two.
	LaterPrices []LaterPrice `json:"-"`
	KeepPrice   bool         `json:"-"` // see keepBundledPrices
	PricedAt    time.Time    `json:"-"` // zero: with the rest of the catalog
	Cost        struct {
		Input           *float64      `json:"input"`
		Output          *float64      `json:"output"`
		CacheRead       *float64      `json:"cache_read"`
		CacheWrite      *float64      `json:"cache_write"`
		Tiers           []apiCostTier `json:"tiers"`
		ContextOver200k *apiCostRates `json:"context_over_200k"`
		// The bundled catalog states it; the synced one does not have it.
		ExplicitCacheRead *float64 `json:"-"`
	} `json:"cost"`
	Limit struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
}

type apiProvider struct {
	Name   string              `json:"name"`
	API    string              `json:"api"`
	NPM    string              `json:"npm"`
	Models map[string]apiModel `json:"models"`
}

func cloneIntPtr(v *int) *int {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}

func normalizeReasoningOptions(in []ReasoningOption) []ReasoningOption {
	if len(in) == 0 {
		return nil
	}
	out := make([]ReasoningOption, 0, len(in))
	for _, item := range in {
		kind := strings.ToLower(strings.TrimSpace(item.Type))
		if kind == "" {
			continue
		}
		var vals []string
		for _, v := range item.Values {
			if trimmed := strings.TrimSpace(v); trimmed != "" {
				vals = append(vals, trimmed)
			}
		}
		out = append(out, ReasoningOption{
			Type:   kind,
			Values: vals,
			Min:    cloneIntPtr(item.Min),
			Max:    cloneIntPtr(item.Max),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneCostTiers(in []CostTier) []CostTier {
	if len(in) == 0 {
		return nil
	}
	byThreshold := make(map[int64]CostTier, len(in))
	for _, t := range in {
		if t.AboveTokens <= 0 {
			continue
		}
		if t.Input == nil && t.Output == nil && t.Cache == nil && t.CacheWrite == nil {
			continue
		}
		byThreshold[t.AboveTokens] = CostTier{
			AboveTokens: t.AboveTokens,
			Input:       cloneFloatPtr(t.Input),
			Output:      cloneFloatPtr(t.Output),
			Cache:       cloneFloatPtr(t.Cache),
			CacheWrite:  cloneFloatPtr(t.CacheWrite),
		}
	}
	if len(byThreshold) == 0 {
		return nil
	}
	out := make([]CostTier, 0, len(byThreshold))
	for _, t := range byThreshold {
		out = append(out, t)
	}
	slices.SortFunc(out, func(a, b CostTier) int {
		if a.AboveTokens < b.AboveTokens {
			return -1
		}
		if a.AboveTokens > b.AboveTokens {
			return 1
		}
		return 0
	})
	return out
}

func normalizeAPICostTiers(tiers []apiCostTier, over200k *apiCostRates) []CostTier {
	if len(tiers) > 0 {
		converted := make([]CostTier, 0, len(tiers))
		for _, t := range tiers {
			if !strings.EqualFold(strings.TrimSpace(t.Tier.Type), "context") || t.Tier.Size <= 0 {
				continue
			}
			converted = append(converted, CostTier{
				AboveTokens: t.Tier.Size,
				Input:       t.Input,
				Output:      t.Output,
				Cache:       t.CacheRead,
				CacheWrite:  t.CacheWrite,
			})
		}
		if normalized := cloneCostTiers(converted); len(normalized) > 0 {
			return normalized
		}
	}
	if over200k != nil {
		return cloneCostTiers([]CostTier{{
			AboveTokens: 200_000,
			Input:       over200k.Input,
			Output:      over200k.Output,
			Cache:       over200k.CacheRead,
			CacheWrite:  over200k.CacheWrite,
		}})
	}
	return nil
}

func cloneModel(m Model) Model {
	cp := m
	cp.ModelPrice = m.ModelPrice.clone()
	cp.LaterPrices = slices.Clone(m.LaterPrices)
	for i, later := range cp.LaterPrices {
		cp.LaterPrices[i].ModelPrice = later.ModelPrice.clone()
	}
	cp.ToolCall = cloneBoolPtr(m.ToolCall)
	cp.Reasoning = cloneBoolPtr(m.Reasoning)
	cp.ReasoningOptions = normalizeReasoningOptions(m.ReasoningOptions)
	cp.StructuredOutput = cloneBoolPtr(m.StructuredOutput)
	if m.Modalities != nil {
		cp.Modalities = &Modalities{
			Input:  slices.Clone(m.Modalities.Input),
			Output: slices.Clone(m.Modalities.Output),
		}
	}
	cp.WhatsNew = slices.Clone(m.WhatsNew)
	cp.WhatsNewZH = slices.Clone(m.WhatsNewZH)
	if m.WireConstraints != nil {
		cp.WireConstraints = m.WireConstraints.Clone()
	}
	cp.Prices = cloneCurrencyPrices(m.Prices)
	return cp
}

func (c *Catalog) snapshotLimit() int64 {
	if c.maxBytes > 0 {
		return c.maxBytes
	}
	return maxSnapshotBytes
}

// Sync fetches a models.dev-compatible v1 snapshot and updates the catalog
// while preserving any existing snapshot if the fetch fails.
func (c *Catalog) Sync(ctx context.Context, rawURL string) error {
	return c.Load(ctx, rawURL)
}

// SyncWithClient fetches a catalog snapshot using an explicit *http.Client (e.g. outbound proxy).
func (c *Catalog) SyncWithClient(ctx context.Context, rawURL string, client *http.Client) error {
	return c.loadWithClient(ctx, rawURL, client)
}

// Load fetches models.dev's api.json (v1 shape: provider -> models).
func (c *Catalog) Load(ctx context.Context, rawURL string) error {
	return c.loadWithClient(ctx, rawURL, nil)
}

func (c *Catalog) loadWithClient(ctx context.Context, rawURL string, client *http.Client) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultSyncTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return c.setErr(err)
	}
	req.Header.Set("User-Agent", "tollarch/0 (+https://github.com/caoergou/tollarch)")
	req.Header.Set("Accept", "application/json")
	if client == nil {
		client = c.httpClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		return c.setErr(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("catalog: %s returned %d", redactCatalogSource(rawURL), resp.StatusCode)
		return c.setErr(err)
	}
	limit := c.snapshotLimit()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return c.setErr(err)
	}
	if int64(len(body)) > limit {
		err := fmt.Errorf("catalog: %s response exceeded %d byte limit", redactCatalogSource(rawURL), limit)
		return c.setErr(err)
	}
	var raw map[string]apiProvider
	if err := json.Unmarshal(body, &raw); err != nil {
		return c.setErr(err)
	}
	if raw == nil || len(raw) == 0 || countSnapshotModels(raw) == 0 {
		err := fmt.Errorf("catalog: expected a non-empty v1 provider object with at least one model")
		return c.setErr(err)
	}
	keepBundledPrices(raw)
	dropUndeclaredZeros(raw)
	c.Set(rawURL, raw)
	c.mu.Lock()
	c.synced = true
	afterSync := c.afterSync
	c.mu.Unlock()
	if afterSync != nil {
		afterSync()
	}
	return nil
}

// AfterSync sets what runs after each catalog read from its source.
func (c *Catalog) AfterSync(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.afterSync = fn
}

// Current reports whether the catalog is the one the gateway is configured to
// use: read from its source, or the bundled one when no source is set.
func (c *Catalog) Current() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.synced || len(c.providers) > 0 && (c.syncURL == "" || c.syncURL == "off")
}

// keepBundledPrices restores the bundled price where the synced catalog cannot
// state it. That catalog has one price for each context size, so it lacks peak
// hours, announced changes and some models altogether. Taking it as it is would
// charge, for example, half the price in peak hours. The generator of the bundled
// catalog marks these models. A catalog that states a schedule or prices by
// currency itself is taken as it is.
func keepBundledPrices(raw map[string]apiProvider) {
	template := loadEmbeddedTemplate()
	for providerID, bundled := range template.providers {
		synced, ok := raw[providerID]
		if !ok || synced.Models == nil {
			continue
		}
		for modelID, kept := range bundled.Models {
			if !kept.KeepPrice {
				continue
			}
			model, listed := synced.Models[modelID]
			switch {
			case !listed:
				model = kept
			case model.OffPeak != nil || len(model.Prices) > 0:
				continue
			default:
				model.Cost, model.OffPeak, model.LaterPrices = kept.Cost, kept.OffPeak, kept.LaterPrices
			}
			model.PricedAt = template.capturedAt
			synced.Models[modelID] = model
		}
	}
}

func countSnapshotModels(raw map[string]apiProvider) int {
	total := 0
	for _, p := range raw {
		total += len(p.Models)
	}
	return total
}

// Set replaces the catalog contents (also used by tests).
func (c *Catalog) Set(source string, raw map[string]apiProvider) {
	c.setAt(source, raw, time.Now(), source)
}

func (c *Catalog) setAt(source string, raw map[string]apiProvider, capturedAt time.Time, sourceURL string) {
	source = redactCatalogSource(source)
	sourceURL = redactCatalogSource(sourceURL)
	out := map[string]map[string]Model{}
	names := map[string]string{}
	endpoints := map[string][]string{}
	npms := map[string]string{}
	for pid, p := range raw {
		name := strings.TrimSpace(p.Name)
		if name == "" {
			name = pid
		}
		names[pid] = name
		if npm := strings.TrimSpace(p.NPM); npm != "" {
			npms[pid] = npm
		}
		ms := map[string]Model{}
		for mid, m := range p.Models {
			status := strings.ToLower(strings.TrimSpace(m.Status))
			ms[mid] = cloneModel(Model{
				ID:   mid,
				Name: m.Name,
				ModelPrice: ModelPrice{
					Input: m.Cost.Input, Output: m.Cost.Output, Cache: m.Cost.CacheRead, CacheWrite: m.Cost.CacheWrite,
					Tiers:             normalizeAPICostTiers(m.Cost.Tiers, m.Cost.ContextOver200k),
					ExplicitCacheRead: m.Cost.ExplicitCacheRead, OffPeak: m.OffPeak,
				},
				LaterPrices:      m.LaterPrices,
				PricedAt:         cmp.Or(m.PricedAt, capturedAt),
				Context:          m.Limit.Context,
				MaxOutput:        m.Limit.Output,
				CanonicalID:      m.CanonicalID,
				Family:           strings.TrimSpace(m.Family),
				ReleaseDate:      strings.TrimSpace(m.ReleaseDate),
				LastUpdated:      strings.TrimSpace(m.LastUpdated),
				Status:           status,
				Retired:          status == "deprecated",
				ToolCall:         m.ToolCall,
				Reasoning:        m.Reasoning,
				ReasoningOptions: m.ReasoningOptions,
				StructuredOutput: m.StructuredOutput,
				Modalities:       m.Modalities,
				ModelType:        strings.TrimSpace(m.ModelType),
				Description:      strings.TrimSpace(m.Description),
				DescriptionZH:    strings.TrimSpace(m.DescriptionZH),
				explicitDesc:     strings.TrimSpace(m.Description) != "",
				explicitDescZH:   strings.TrimSpace(m.DescriptionZH) != "",
				DeprecationDate:  strings.TrimSpace(m.DeprecationDate),
				SunsetDate:       strings.TrimSpace(m.SunsetDate),
				SuccessorModel:   strings.TrimSpace(m.SuccessorModel),
				WireConstraints:  m.WireConstraints,
				Prices:           m.Prices,
			})
		}
		c.mu.RLock()
		rules := c.activeOverlaysLocked()
		c.mu.RUnlock()
		enrichProviderModelsWithRules(pid, ms, rules)
		out[pid] = ms
		if key := endpointKey(p.API); key != "" && pid != "" {
			endpoints[key] = append(endpoints[key], pid)
		}
	}
	populateUbiquity(out)
	index := indexEntries(sortedEntries(out, names))
	c.mu.Lock()
	c.providers, c.names, c.endpoints, c.npms, c.index = out, names, endpoints, npms, index
	c.sharedProviders = false
	c.loadedAt, c.source, c.err = time.Now(), source, nil
	c.snapshotCapturedAt, c.snapshotSourceURL, c.syncFailedAt = capturedAt, sourceURL, time.Time{}
	c.mu.Unlock()
}

// detachProvidersLocked gives an in-place writer its own copy. Updating a
// single provider also recomputes model ubiquity across all other providers.
// The search index is read-only and replaced in full after the update.
func (c *Catalog) detachProvidersLocked() {
	if !c.sharedProviders {
		return
	}
	out := make(map[string]map[string]Model, len(c.providers))
	for id, models := range c.providers {
		private := make(map[string]Model, len(models))
		for name, m := range models {
			private[name] = cloneModel(m)
		}
		out[id] = private
	}
	c.providers, c.sharedProviders = out, false
}

// SetModels adds models for one provider (tests and offline seeds).
func (c *Catalog) SetModels(provider string, models ...Model) {
	c.SetProviderModels(map[string][]Model{provider: models})
}

// SetProviderModels adds offline models and rebuilds the catalog index once
// for the entire batch. Existing models not in the batch stay available.
func (c *Catalog) SetProviderModels(batch map[string][]Model) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.detachProvidersLocked()
	for provider, models := range batch {
		if c.providers[provider] == nil {
			c.providers[provider] = map[string]Model{}
		}
		for _, m := range models {
			m.Status = strings.ToLower(strings.TrimSpace(m.Status))
			m.Retired = m.Retired || m.Status == "deprecated"
			m.explicitDesc = strings.TrimSpace(m.Description) != ""
			m.explicitDescZH = strings.TrimSpace(m.DescriptionZH) != ""
			c.providers[provider][m.ID] = cloneModel(m)
		}
		enrichProviderModelsWithRules(provider, c.providers[provider], c.activeOverlaysLocked())
	}
	populateUbiquity(c.providers)
	c.index = indexEntries(sortedEntries(c.providers, c.names))
}

func (c *Catalog) setErr(err error) error {
	err = redactCatalogError(err)
	c.mu.Lock()
	c.err = err
	c.syncFailedAt = time.Now()
	c.mu.Unlock()
	return err
}

// Lookup returns one model.
func (c *Catalog) Lookup(provider, model string) (Model, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	m, ok := c.providers[provider][model]
	if !ok {
		return Model{}, false
	}
	return cloneModel(m.at(c.now())), true
}

var (
	bedrockVersionSuffixRe = regexp.MustCompile(`(?:-v\d+)?:\d+$`)
	dateSnapshotSuffixRe   = regexp.MustCompile(`-20\d{6}$`)
	isoDateSnapshotRe      = regexp.MustCompile(`-20\d{2}-\d{2}-\d{2}$`)
	datedVersionRe         = regexp.MustCompile(`^(.*?)-(?:20\d{2}-(\d{2})-(\d{2})|(?:(?:20)?\d{2})?(\d{2})(\d{2}))$`)
)

func ubiquityKey(m Model) string {
	raw := strings.TrimSpace(m.CanonicalID)
	if raw == "" {
		raw = m.ID
	}
	s := CanonicalModelKey(raw)
	for _, tag := range []string{":free", ":tee", ":extended", ":thinking"} {
		s = strings.TrimSuffix(s, tag)
	}
	s = isoDateSnapshotRe.ReplaceAllString(s, "")
	s = dateSnapshotSuffixRe.ReplaceAllString(s, "")
	return s
}

func populateUbiquity(providers map[string]map[string]Model) {
	counts := make(map[string]int, 512)
	for _, models := range providers {
		seen := make(map[string]struct{}, len(models))
		for _, m := range models {
			if k := ubiquityKey(m); k != "" {
				seen[k] = struct{}{}
			}
		}
		for k := range seen {
			counts[k]++
		}
	}
	for _, models := range providers {
		for id, m := range models {
			if k := ubiquityKey(m); k != "" {
				m.Ubiquity = counts[k]
				models[id] = m
			}
		}
	}
}

// CanonicalModelKey 提取用于展示元数据回填与同款模型归一化的规范键（仅用于非计费展示判定）。
func CanonicalModelKey(raw string) string {
	s := strings.ToLower(CleanRelayModelSlug(raw))
	if s == "" {
		return ""
	}
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 && idx+1 < len(s) {
		s = s[idx+1:]
	}
	s = stripCloudPrefixes(s)
	s = normalizePDecimal(s, '.')
	s = bedrockVersionSuffixRe.ReplaceAllString(s, "")
	s = dateSnapshotSuffixRe.ReplaceAllString(s, "")
	return s
}

// LookupCanonicalDisplay 按规范模型名查找内置目录的展示元数据（能力与上下文），不影响精确路由或计费。
func (c *Catalog) LookupCanonicalDisplay(providerHint, target string) (Model, bool) {
	_, m, ok := c.LookupCanonicalDisplayEntry(providerHint, target)
	return m, ok
}

// LookupCanonicalDisplayEntry also returns the catalog provider that owns the
// matched entry, for callers that need its published price as a suggestion.
func (c *Catalog) LookupCanonicalDisplayEntry(providerHint, target string) (string, Model, bool) {
	if c == nil {
		return "", Model{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lookupCanonicalDisplayEntryLocked(providerHint, target)
}

func (c *Catalog) lookupCanonicalDisplayLocked(providerHint, target string) (Model, bool) {
	_, m, ok := c.lookupCanonicalDisplayEntryLocked(providerHint, target)
	return m, ok
}

func (c *Catalog) lookupCanonicalDisplayEntryLocked(providerHint, target string) (string, Model, bool) {
	want := CanonicalModelKey(target)
	if want == "" {
		return "", Model{}, false
	}
	index := c.index

	hint := strings.ToLower(strings.TrimSpace(providerHint))
	var fallback *SearchEntry
	for _, at := range index.byCanonical[want] {
		entry := index.entries[at]
		m := entry.Model
		if hint != "" && strings.EqualFold(entry.ProviderID, hint) {
			return entry.ProviderID, cloneModel(m.at(c.now())), true
		}
		if entry.ProviderID == "anthropic" || entry.ProviderID == "amazon-bedrock" || entry.ProviderID == "openai" || entry.ProviderID == "google" {
			return entry.ProviderID, cloneModel(m.at(c.now())), true
		}
		if fallback == nil {
			copyEntry := entry
			copyEntry.Model = cloneModel(m.at(c.now()))
			fallback = &copyEntry
		}
	}
	if fallback != nil {
		return fallback.ProviderID, fallback.Model, true
	}
	return "", Model{}, false
}

var (
	endpointDNS  = regexp.MustCompile(`^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z](?:[a-z0-9-]{0,61}[a-z0-9])?$`)
	endpointPart = regexp.MustCompile(`^[a-zA-Z0-9._~-]+$`)
)

// Compare literal HTTPS bases only. Do not resolve templates, percent escapes,
// dot segments or vendor-specific version paths into an apparent match.
func endpointKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || strings.ContainsAny(raw, "%?#") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if len(host) > 253 || !endpointDNS.MatchString(host) {
		return ""
	}
	authority := strings.ToLower(u.Host)
	if authority != host {
		port := u.Port()
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 || strconv.FormatUint(n, 10) != port || authority != host+":"+port {
			return ""
		}
		if n == 443 {
			authority = host
		}
	}
	path := strings.TrimSuffix(u.Path, "/")
	if path != "" {
		for part := range strings.SplitSeq(strings.TrimPrefix(path, "/"), "/") {
			if part == "." || part == ".." || !endpointPart.MatchString(part) {
				return ""
			}
		}
	}
	return authority + path
}

// MatchEndpoint returns display metadata for an exact API base and model ID
// when a single catalog provider lists that combination. It does not route calls.
func (c *Catalog) MatchEndpoint(rawURL, upstream string) (providerID, providerName string, model Model, ok bool) {
	key := endpointKey(rawURL)
	if key == "" || upstream == "" {
		return "", "", Model{}, false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, id := range c.endpoints[key] {
		m, found := c.providers[id][upstream]
		if !found {
			continue
		}
		if ok {
			return "", "", Model{}, false
		}
		providerID, providerName, model, ok = id, c.names[id], cloneModel(m.at(c.now())), true
	}
	return
}

// Models lists a provider's model IDs.
func (c *Catalog) Models(provider string) []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []string
	for id := range c.providers[provider] {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

// Status reports when and from where the catalog was loaded.
func (c *Catalog) Status() map[string]any {
	return c.statusAt(time.Now())
}

func (c *Catalog) statusAt(now time.Time) map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	models := 0
	for _, m := range c.providers {
		models += len(m)
	}
	st := map[string]any{
		"providers": len(c.providers),
		"models":    models,
		"source":    c.source,
		"embedded":  c.source == "embedded:models.dev",
	}
	if !c.snapshotCapturedAt.IsZero() {
		st["snapshot_captured_at"] = c.snapshotCapturedAt.UTC().Format("2006-01-02")
		st["stale"] = now.Sub(c.snapshotCapturedAt) > 90*24*time.Hour
	}
	if c.snapshotSourceURL != "" {
		st["snapshot_source_url"] = c.snapshotSourceURL
	}
	if !c.loadedAt.IsZero() {
		st["loaded_at"] = c.loadedAt
	}
	if !c.syncFailedAt.IsZero() {
		st["sync_failed_at"] = c.syncFailedAt
	}
	if c.err != nil {
		st["error"] = c.err.Error()
	}
	return st
}

// SyncURL returns the configured live sync URL, if any.
func (c *Catalog) SyncURL() string {
	if c == nil {
		return ""
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.syncURL
}

// Refresh re-fetches from the configured live sync URL, if any.
func (c *Catalog) Refresh(ctx context.Context) error {
	c.mu.RLock()
	url := c.syncURL
	c.mu.RUnlock()
	if url == "" || url == "off" {
		return fmt.Errorf("catalog: live sync source is not configured")
	}
	return c.Sync(ctx, url)
}

// StartSync seeds the embedded snapshot if empty, then loads url now and every interval.
func (c *Catalog) StartSync(ctx context.Context, url string, every time.Duration) {
	url = strings.TrimSpace(url)
	c.mu.Lock()
	c.syncURL = url
	unloaded := c.loadedAt.IsZero() && len(c.providers) == 0
	c.mu.Unlock()
	if unloaded {
		if err := c.LoadEmbedded(); err != nil {
			slog.Warn("embedded catalog load failed", "err", err)
		}
	}
	if url == "" || url == "off" {
		return
	}
	if every <= 0 {
		every = 6 * time.Hour
	}
	go func() {
		for {
			lctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if err := c.Load(lctx, url); err != nil {
				slog.Warn("catalog sync failed; model prices fall back to manifest values", "err", err)
			} else {
				slog.Info("catalog synced", "source", redactCatalogSource(url), "providers", c.Status()["providers"])
			}
			cancel()
			select {
			case <-ctx.Done():
				return
			case <-time.After(every):
			}
		}
	}()
}
