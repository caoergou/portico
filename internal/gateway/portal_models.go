package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

// Model protocols describe member-facing text requests. Native extensions and
// other input modalities still go through the per-request capability checks.
func modelClientProtocols(upstream string, available bool) []string {
	if !available {
		return nil
	}
	switch upstream {
	case "openai-chat", "mock":
		// Messages, Responses and Gemini clients reach Chat deployments through translators.
		return []string{"openai-chat", "anthropic", "openai-responses", "gemini"}
	case "anthropic":
		return []string{"anthropic", "openai-chat", "openai-responses", "gemini"}
	case "openai-responses":
		return []string{"openai-responses", "openai-chat", "anthropic", "gemini"}
	case "gemini":
		return []string{"gemini", "openai-chat", "anthropic", "openai-responses"}
	default:
		// 未声明或未知协议必须返回 nil，禁止默认回落为 Chat/Messages。
		return nil
	}
}

// Member model details describe only the catalog and the input policy. Keep
// upstream identifiers, routing credentials and administrator diagnostics out.
type memberModelProfile struct {
	MultipleRoutes   bool                                  `json:"multiple_routes,omitempty"`
	CatalogMatched   bool                                  `json:"catalog_matched,omitempty"`
	ToolCall         *bool                                 `json:"tool_call,omitempty"`
	Reasoning        *bool                                 `json:"reasoning,omitempty"`
	Context          int                                   `json:"context,omitempty"`
	CatalogInputs    []string                              `json:"catalog_inputs,omitempty"`
	AllowedInputs    []string                              `json:"allowed_inputs,omitempty"`
	VerifiedFeatures map[string]map[string]featureCoverage `json:"verified_features,omitempty"`
}

func memberProfile(record *catalog.Model, policy []string) *memberModelProfile {
	profile := &memberModelProfile{AllowedInputs: policy}
	if record != nil {
		profile.CatalogMatched = true
		profile.ToolCall, profile.Reasoning, profile.Context = record.ToolCall, record.Reasoning, record.Context
		if record.Modalities != nil {
			profile.CatalogInputs = record.Modalities.Input
		}
	}
	return profile
}

type modelClients struct {
	Model          string   `json:"model"`
	Protocols      []string `json:"protocols"`
	ClaudeCode     bool     `json:"claude_code"`
	CodexWebSearch bool     `json:"codex_web_search,omitempty"`
	ready          []*Channel
}

// Both portals use the same snapshot and effective credentials/egress checks.
func (g *Gateway) channelModelClients(channels []Channel) map[string]modelClients {
	out := make(map[string]modelClients)
	for i := range channels {
		c := &channels[i]
		m, ok := out[c.PublicModel]
		if !ok {
			m.Model = c.PublicModel
			if g.staticModelNameConflict(c.PublicModel) {
				m.Model = g.hiddenManagedQualifier(c.PublicModel)
			}
		}
		available := c.routable()
		if available {
			m.ready = append(m.ready, c)
		}
		// Claude Code can send Anthropic beta headers that the Chat translator cannot forward.
		m.ClaudeCode = m.ClaudeCode || (available && c.Protocol == "anthropic")
		for _, protocol := range modelClientProtocols(c.Protocol, available) {
			if !slices.Contains(m.Protocols, protocol) {
				m.Protocols = append(m.Protocols, protocol)
			}
		}
		out[c.PublicModel] = m
	}
	for k, m := range out {
		if len(m.ready) > 0 {
			supported := true
			for _, route := range m.ready {
				if !g.routeSupportsCodexWebSearch(route.candidate("model:managed/" + route.PublicModel)) {
					supported = false
					break
				}
			}
			m.CodexWebSearch = supported
			out[k] = m
		}
	}
	return out
}

// Members see the coverage of their enabled routes for a client protocol.
// The underlying deployment identities and the administrator's traces stay private.
type featureCoverage struct {
	Total       int       `json:"total"`
	Passed      int       `json:"passed"`
	Failed      int       `json:"failed"`
	Unsupported int       `json:"unsupported"`
	CheckedAt   time.Time `json:"checked_at"`
}

func (g *Gateway) memberVerifiedFeatures(routes []*Channel) map[string]map[string]featureCoverage {
	totals := make(map[string]int)
	covered := make(map[string]map[string]featureCoverage)
	for _, route := range routes {
		protocols := modelClientProtocols(route.Protocol, true)
		for _, protocol := range protocols {
			totals[protocol]++
		}
		for _, result := range g.featureProbeResults(*route) {
			if !result.Current || !slices.Contains(protocols, result.Protocol) {
				continue
			}
			byFeature := covered[result.Protocol]
			if byFeature == nil {
				byFeature = make(map[string]featureCoverage)
				covered[result.Protocol] = byFeature
			}
			c := byFeature[result.Feature]
			switch result.Status {
			case "passed":
				c.Passed++
			case "failed":
				c.Failed++
			case "unsupported":
				c.Unsupported++
			default:
				continue
			}
			if result.CheckedAt.After(c.CheckedAt) {
				c.CheckedAt = result.CheckedAt
			}
			byFeature[result.Feature] = c
		}
	}
	for protocol, features := range covered {
		for name, c := range features {
			c.Total = totals[protocol]
			features[name] = c
		}
	}
	return covered
}

// portalModelCard is the redacted member-facing model directory entry (INV-11).
// Never include upstream base_url, channel_id, connection_id, proxy, upstream_model,
// credentials, or admin rate_card cost rates.
type portalModelCard struct {
	ID               string                 `json:"id"`
	Name             string                 `json:"name"`
	CanonicalModelID string                 `json:"canonical_model_id,omitempty"`
	Family           string                 `json:"family,omitempty"`
	ModelType        string                 `json:"model_type,omitempty"`
	Status           string                 `json:"status,omitempty"`
	Retired          bool                   `json:"retired,omitempty"`
	Context          int                    `json:"context,omitempty"`
	MaxOutput        int                    `json:"max_output,omitempty"`
	Reasoning        *bool                  `json:"reasoning,omitempty"`
	ToolCall         *bool                  `json:"tool_call,omitempty"`
	StructuredOutput *bool                  `json:"structured_output,omitempty"`
	Modalities       *catalog.Modalities    `json:"modalities,omitempty"`
	ClientProtocols  []string               `json:"client_protocols,omitempty"`
	ClaudeCode       bool                   `json:"claude_code,omitempty"`
	CodexWebSearch   bool                   `json:"codex_web_search,omitempty"`
	FixedName        bool                   `json:"fixed_name,omitempty"`
	ViaBackup        bool                   `json:"via_backup,omitempty"`
	Availability     string                 `json:"availability"` // ready | cooldown | failed | disabled
	CooldownUntil    *time.Time             `json:"cooldown_until,omitempty"`
	Priority         int                    `json:"priority,omitempty"`
	Price            *portalModelPrice      `json:"price"`
	PricesByProvider []portalProviderPrice  `json:"prices_by_provider,omitempty"`
	DataLeavesRegion *bool                  `json:"data_leaves_region,omitempty"`
	Video            *portalVideoCapability `json:"video,omitempty"`
}

// portalProviderPrice 为成员侧按供应商去重汇总的每百万 token 价格摘要（仅在显示供应商时输出）。
type portalProviderPrice struct {
	Provider string            `json:"provider"`
	Price    *portalModelPrice `json:"price"`
}

// portalModelPrice contains only the member's per-million-token rates, and whether
// they are those that the maker of the model publishes. List names the maker and
// is set only where members see providers.
type portalModelPrice struct {
	Currency   string             `json:"currency"`
	Input      *float64           `json:"input"`
	Output     *float64           `json:"output"`
	CacheRead  *float64           `json:"cache_read"`
	CacheWrite *float64           `json:"cache_write"`
	Official   bool               `json:"official,omitempty"`
	List       *catalog.PriceList `json:"list,omitempty"`
}

func (g *Gateway) portalManagedModelPrice(ch Channel, showProviders bool) *portalModelPrice {
	rates := g.resolvePrice(ch.priceQuery(g.describeDestination(ch.BaseURL, ch.UpstreamModel).CatalogID))
	if rates.Source == pricing.SourceUnknown {
		return nil
	}
	price := &portalModelPrice{
		Currency:   rates.Currency,
		Input:      perMillion(rates.InputMicrodollarsPer1M),
		Output:     perMillion(rates.OutputMicrodollarsPer1M),
		CacheRead:  perMillion(rates.CacheReadMicrodollarsPer1M),
		CacheWrite: perMillion(rates.CacheWriteMicrodollarsPer1M),
	}
	if id, linked := rates.Source.List(); linked {
		list := g.Catalog.PriceListFor(id, rates.BaseModel)
		// Amounts at the terms of an account are not those that the maker publishes.
		if price.Official = list.Official && rates.Charged == nil; price.Official && showProviders {
			price.List = &list
		}
	}
	return price
}

func (g *Gateway) portalStaticModelPrice(m *manifest.Manifest, model string) *portalModelPrice {
	rates, currency, _ := pricing.ModelRates(m, g.Catalog, model)
	if _, err := quota.StaticAmount(rates, 0, 0, 1); err != nil {
		return nil
	}
	amount := func(dim string) *float64 {
		value, known := rates[dim]
		if !known {
			return nil
		}
		return &value
	}
	return &portalModelPrice{
		Currency:   currency,
		Input:      amount("input_tokens"),
		Output:     amount("output_tokens"),
		CacheRead:  amount("cache_read_tokens"),
		CacheWrite: amount("cache_write_tokens"),
	}
}

// handlePortalModels serves GET /portal/api/models for authenticated portal members.
func (g *Gateway) handlePortalModels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	p := principalFrom(r.Context())
	showProviders := g.showProviders()
	caps, registered := g.slotSafeCapabilities(r.Context(), p, showProviders)
	caps, block := g.filterPricedModels(r.Context(), p, caps)
	if !showProviders {
		// Build a shared model card from a route the member can actually call.
		slices.SortStableFunc(caps, func(a, b Capability) int { return hiddenRouteRank(b) - hiddenRouteRank(a) })
	}
	all := g.channels.snapshot()
	accountHealth := newRouteReach(channelRoutes(all), g.RouterHealth(), registered)
	channels := g.memberSubscriptionRoutes(p, all, "")
	reach := accountHealth.restrictedTo(channels)
	pluginsByID := make(map[string]*manifest.Manifest)
	for _, m := range g.Plugins() {
		pluginsByID[m.ID] = m
	}

	videos := map[string][]*portalVideoCapability{}
	buildCard := func(c Capability, cardID string, channels []Channel, reach *routeReach) portalModelCard {
		card := portalModelCard{
			ID:               cardID,
			Name:             c.Model,
			ClientProtocols:  c.ClientProtocols,
			ClaudeCode:       c.ClaudeCode,
			Priority:         c.Priority,
			DataLeavesRegion: c.DataLeavesRegion,
		}
		if card.Name == "" {
			card.Name = cardID
		}

		var supplierTokens []string
		if c.Plugin == "managed" {
			card.Availability, card.CooldownUntil = reach.modelAvailability(c.Model)
			var readyRoutes []Channel
			// The channel snapshot is ordered by configured priority within each model.
			for _, ch := range channels {
				if ch.PublicModel == c.Model && ch.routable() {
					readyRoutes = append(readyRoutes, ch)
				}
			}
			if len(readyRoutes) > 0 {
				card.Price = g.portalManagedModelPrice(readyRoutes[0], showProviders)
				if showProviders {
					card.PricesByProvider = g.portalManagedPricesByProvider(readyRoutes)
				}
				card.CodexWebSearch = g.routesSupportCodexWebSearch(readyRoutes)
			}
			applyCatalogToPortalCard(&card, g.resolveDisplayCatalogModel(readyRoutes, c.Model))
			card.Video = videoCapability(&card, g.videoRoutes(readyRoutes))
			for _, route := range readyRoutes {
				dest := g.describeChannelDestination(route)
				supplierTokens = append(supplierTokens, dest.SupplierID, dest.SupplierName)
			}
			if !showProviders {
				for _, ch := range readyRoutes {
					supplierTokens = append(supplierTokens, ch.providerID)
					if spec, ok := provider.Lookup(ch.providerID); ok {
						supplierTokens = append(supplierTokens, spec.Name)
					}
				}
				sanitizeHiddenModelCard(&card, c.Model, supplierTokens)
			}
		} else {
			card.CodexWebSearch = c.CodexWebSearch
			switch {
			case c.Available && len(c.ClientProtocols) > 0:
				card.Availability = "ready"
			case len(c.Missing) > 0:
				card.Availability = "failed"
			default:
				card.Availability = "disabled"
			}
			if m := pluginsByID[c.Plugin]; m != nil {
				card.Price = g.portalStaticModelPrice(m, c.Model)
				if g.Catalog != nil {
					if rec, ok := g.Catalog.Lookup(m.Provider(), c.Model); ok {
						applyCatalogToPortalCard(&card, &rec)
					}
				}
				card.Video = videoCapability(&card, []videoRoute{{protocol: m.Upstream.Protocol, candidate: candidate{m: m, upstream: c.Model}}})
				supplierTokens = append(supplierTokens, m.Provider(), m.Name)
			}
			if card.Context == 0 && c.Context > 0 {
				card.Context = c.Context
			}
			if card.Reasoning == nil && c.ModelProfile != nil {
				card.Reasoning = c.ModelProfile.Reasoning
			}
			if card.ToolCall == nil && c.ModelProfile != nil {
				card.ToolCall = c.ModelProfile.ToolCall
			}
			if !showProviders {
				sanitizeHiddenModelCard(&card, c.Model, supplierTokens)
			}
		}
		if card.Video != nil {
			videos[c.ID] = append(videos[c.ID], card.Video)
		}
		return card
	}

	cards := make([]portalModelCard, 0)
	seenIdx := make(map[string]int)
	for _, c := range caps {
		if c.Kind != "model" || !c.Entitled {
			continue
		}
		cardID := g.memberModelName(c, showProviders)
		if idx, dup := seenIdx[cardID]; dup {
			card := &cards[idx]
			card.DataLeavesRegion = mergeDataLeavesRegion(card.DataLeavesRegion, c.DataLeavesRegion)
			if !showProviders && c.Available {
				card.ClaudeCode = card.ClaudeCode || c.ClaudeCode
				if card.Availability == "ready" {
					card.CodexWebSearch = card.CodexWebSearch && c.CodexWebSearch
				} else {
					card.CodexWebSearch = c.CodexWebSearch
				}
				card.ClientProtocols = unionClientProtocols(card.ClientProtocols, c.ClientProtocols)
			}
			continue
		}
		seenIdx[cardID] = len(cards)
		cards = append(cards, buildCard(c, cardID, channels, reach))
	}

	// Reuse the member's redacted target card (or build it for a slot-scoped key), including its prices and protocols.
	for _, slot := range g.visibleSlotsAt(p, caps, reach) {
		targetID := g.memberModelName(slot.target, showProviders)
		var card portalModelCard
		if slot.routes != nil {
			card = buildCard(slot.target, targetID, slot.routes, accountHealth.restrictedTo(slot.routes))
		} else if idx, ok := seenIdx[targetID]; ok {
			card = cards[idx]
		} else {
			card = buildCard(slot.target, targetID, channels, reach)
		}
		if card.Availability != "ready" {
			continue
		}
		card.ID, card.Name = slot.name, slot.name
		card.FixedName, card.ViaBackup = true, slot.viaBackup
		card.CodexWebSearch = slot.codexWebSearch
		cards = append(cards, card)
	}

	g.limitVideo(r.Context(), p, videos)

	sort.SliceStable(cards, func(i, j int) bool {
		if cards[i].Priority != cards[j].Priority {
			return cards[i].Priority > cards[j].Priority
		}
		return cards[i].ID < cards[j].ID
	})

	var softBudget *meSoftBudget
	softBudgetUnavailable := false
	if g.Ledger != nil {
		spend, err := g.memberSpend(r.Context(), p.User, g.spendMonthAt(r.Context(), g.router().nowTime()))
		if err != nil {
			softBudgetUnavailable = true
		} else {
			summary := spend.Summary()
			budgetsMap := g.Access.Budgets(p)
			usdLimit, hasUSDBudget := budgetsMap["USD"]
			sb := buildSoftBudget("USD", usdLimit, hasUSDBudget, summary.Cost["USD"], summary.PendingCostRows)
			softBudget = &sb
		}
	}

	resp := map[string]any{
		"models":         cards,
		"soft_budget":    softBudget,
		"show_providers": showProviders,
	}
	if len(cards) == 0 && block != "" && p.CanAdminister() {
		resp["price_block_reason"] = block
		resp["price_blocked"] = true
	}
	if softBudgetUnavailable {
		resp["soft_budget_unavailable"] = true
	}
	writeJSON(w, http.StatusOK, resp)
}

// portalManagedPricesByProvider 按已排序的可路由候选提取多供应商去重价格摘要；单供应商时返回 nil。
func (g *Gateway) portalManagedPricesByProvider(readyRoutes []Channel) []portalProviderPrice {
	seen := make(map[string]struct{}, len(readyRoutes))
	out := make([]portalProviderPrice, 0, len(readyRoutes))
	for _, ch := range readyRoutes {
		if memberProviderID(ch.providerID, ch.billingPolicy.Mode) == "" {
			continue
		}
		if _, dup := seen[ch.providerID]; dup {
			continue
		}
		seen[ch.providerID] = struct{}{}
		out = append(out, portalProviderPrice{
			Provider: ch.providerID,
			Price:    g.portalManagedModelPrice(ch, true),
		})
	}
	if len(out) < 2 {
		return nil
	}
	return out
}

// sanitizeHiddenModelCard 在隐藏供应商模式下移除卡片显示名中的供应商前后缀，并清理与供应商重合的规范 ID 前缀。
func sanitizeHiddenModelCard(card *portalModelCard, fallbackName string, ownTokens []string) {
	allKnown := make(map[string]struct{})
	own := make([]string, 0, len(ownTokens))
	addKnown := func(raw string) {
		norm := strings.ToLower(strings.TrimSpace(raw))
		if norm != "" {
			allKnown[norm] = struct{}{}
		}
	}
	for _, p := range provider.Presets() {
		addKnown(p.ID)
		addKnown(p.Name)
	}
	for _, tok := range ownTokens {
		norm := strings.ToLower(strings.TrimSpace(tok))
		if norm != "" {
			allKnown[norm] = struct{}{}
			if !slices.Contains(own, norm) {
				own = append(own, norm)
			}
		}
	}
	if card.CanonicalModelID != "" {
		if prefix, rest, ok := strings.Cut(card.CanonicalModelID, "/"); ok {
			if _, known := allKnown[strings.ToLower(strings.TrimSpace(prefix))]; known && rest != "" {
				card.CanonicalModelID = rest
			}
		}
		if containsAnyToken(card.CanonicalModelID, own) {
			card.CanonicalModelID = ""
		}
	}
	cleaned := stripSupplierDisplayAffixes(card.Name, allKnown)
	if cleaned == "" || containsAnyToken(cleaned, own) {
		if card.CanonicalModelID != "" && !containsAnyToken(card.CanonicalModelID, own) {
			cleaned = card.CanonicalModelID
		} else {
			cleaned = fallbackName
		}
	}
	card.Name = cleaned
}

func stripSupplierDisplayAffixes(name string, known map[string]struct{}) string {
	cur := strings.TrimSpace(name)
	for strings.HasSuffix(cur, ")") {
		idx := strings.LastIndex(cur, " (")
		if idx <= 0 {
			break
		}
		inner := strings.ToLower(strings.TrimSpace(cur[idx+2 : len(cur)-1]))
		if _, ok := known[inner]; !ok {
			break
		}
		cur = strings.TrimSpace(cur[:idx])
	}
	for _, sep := range []string{": ", " / "} {
		if prefix, rest, ok := strings.Cut(cur, sep); ok {
			if _, matched := known[strings.ToLower(strings.TrimSpace(prefix))]; matched && strings.TrimSpace(rest) != "" {
				cur = strings.TrimSpace(rest)
			}
		}
	}
	return cur
}

func containsAnyToken(text string, tokens []string) bool {
	lower := strings.ToLower(text)
	for _, tok := range tokens {
		if len(tok) >= 2 && strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

func applyCatalogToPortalCard(card *portalModelCard, rec *catalog.Model) {
	if rec == nil {
		return
	}
	if rec.Name != "" {
		card.Name = rec.Name
	}
	if rec.CanonicalID != "" {
		card.CanonicalModelID = rec.CanonicalID
	}
	if rec.Family != "" {
		card.Family = rec.Family
	}
	card.ModelType = rec.ModelType
	if rec.Status != "" {
		card.Status = rec.Status
	}
	if rec.Retired || rec.Status == "deprecated" {
		card.Retired = true
	}
	if rec.Context > 0 {
		card.Context = rec.Context
	}
	if rec.MaxOutput > 0 {
		card.MaxOutput = rec.MaxOutput
	}
	if rec.Reasoning != nil {
		card.Reasoning = rec.Reasoning
	}
	if rec.ToolCall != nil {
		card.ToolCall = rec.ToolCall
	}
	if rec.StructuredOutput != nil {
		card.StructuredOutput = rec.StructuredOutput
	}
	if rec.Modalities != nil {
		card.Modalities = rec.Modalities
	}
}

// modelAvailability is the member catalog's word for whether a call to the
// model reaches a route now, read from the same rule as alerts.
func (r *routeReach) modelAvailability(publicModel string) (string, *time.Time) {
	var enabled, configured bool
	var earliestCooldown *time.Time
	hasCooldown := false
	for _, x := range r.routes {
		if x.Model != publicModel || !x.Enabled {
			continue
		}
		enabled = true
		state, _ := r.state(x)
		switch state {
		case "ready":
			return "ready", nil
		case "cooldown":
			configured, hasCooldown = true, true
			if until := r.health[x.ID].CooldownUntil; !until.IsZero() && (earliestCooldown == nil || until.Before(*earliestCooldown)) {
				earliestCooldown = &until
			}
		case "failed":
			configured = true
		}
	}
	switch {
	case !enabled:
		return "disabled", nil
	case !configured:
		return "failed", nil
	case hasCooldown:
		return "cooldown", earliestCooldown
	}
	return "failed", nil
}

type portalTryRequest struct {
	Model    string          `json:"model"`
	Protocol string          `json:"protocol"`
	Prompt   string          `json:"prompt"`
	Provider json.RawMessage `json:"provider"` // 仅用于隐藏模式下按统一规则拒绝，不转发
}

type portalTryCapture struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func newPortalTryCapture() *portalTryCapture {
	return &portalTryCapture{header: make(http.Header), code: http.StatusOK}
}

func (c *portalTryCapture) Header() http.Header         { return c.header }
func (c *portalTryCapture) WriteHeader(statusCode int)  { c.code = statusCode }
func (c *portalTryCapture) Write(p []byte) (int, error) { return c.body.Write(p) }

func (g *Gateway) portalTryBodyLimit(r *http.Request) int64 {
	if g != nil && g.PublicDemo != nil {
		return publicDemoBodyBytes
	}
	return bodyLimitForRequest(r)
}

// handlePortalTry serves POST /portal/api/try as a concise inline smoke test
// dispatched through the gateway's own model handler with redacted errors (INV-11).
func (g *Gateway) handlePortalTry(w http.ResponseWriter, r *http.Request) {
	reqID := newID()
	w.Header().Set("X-Tollarch-Request-Id", reqID)
	w.Header().Set("Cache-Control", "no-store")

	show := g.showProviders()
	var req portalTryRequest
	if err := decode(r, &req); err != nil {
		if uploadFailure(r.Context()) == nil && trialBodyTooLarge(r, err, g.portalTryBodyLimit(r)) {
			const code = "request_too_large"
			body, _ := actionableErrorBody(w, code, code, nil)
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]any{"ok": false, "request_id": reqID, "error": body})
			return
		}
		g.failBody(w, r, "model:", err, func(w http.ResponseWriter, err error) {
			status, reason := http.StatusBadRequest, map[string]string{"type": "invalid_request", "message": "invalid request body"}
			if uploadFailure(r.Context()) != nil {
				status, reason = http.StatusRequestTimeout, map[string]string{"type": "upload_incomplete", "message": err.Error()}
			}
			writeJSON(w, status, map[string]any{"ok": false, "request_id": w.Header().Get("X-Tollarch-Request-Id"), "error": reason})
		})
		return
	}

	if req.Provider != nil {
		if err := hiddenProviderFieldError(show, map[string]any{"provider": req.Provider}); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{
				"ok":         false,
				"request_id": reqID,
				"error":      map[string]string{"type": "invalid_request", "code": "provider_routing_disabled", "message": err.Error()},
			})
			return
		}
	}

	modelName := strings.TrimSpace(req.Model)
	if modelName == "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":         false,
			"request_id": reqID,
			"error":      map[string]string{"type": "invalid_request", "message": "model is required"},
		})
		return
	}

	p := principalFrom(r.Context())
	resolvedName, supplier, revision := g.resolveVisibleModelRef(modelName, show)
	if revision != 0 {
		resolvedName = modelName
	} else if supplier != "" {
		resolvedName = "managed/" + resolvedName
	}
	var target *Capability
	for _, c := range g.memberCapabilitiesFor(r.Context(), p, show) {
		if c.Kind == "model" && (c.Name == resolvedName || c.ID == "model:"+resolvedName) {
			c := c
			target = &c
			break
		}
	}
	if target == nil || !target.Entitled {
		denied := map[string]any{
			"ok":         false,
			"request_id": reqID,
			"error":      map[string]string{"type": "forbidden", "message": "model is not entitled for this account"},
		}
		if show {
			// 隐藏模式下不回显所填模型，避免与未知模型的响应体产生差异。
			denied["model"] = modelName
		}
		writeJSON(w, http.StatusForbidden, denied)
		return
	}
	if !target.Available || len(target.ClientProtocols) == 0 {
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"ok":         false,
			"model":      modelName,
			"request_id": reqID,
			"error":      map[string]string{"type": "unavailable", "message": "model is currently unavailable"},
		})
		return
	}

	protocol := strings.TrimSpace(req.Protocol)
	if protocol == "" {
		if slices.Contains(target.ClientProtocols, "openai-chat") {
			protocol = "openai-chat"
		} else {
			protocol = target.ClientProtocols[0]
		}
	}
	if !slices.Contains(target.ClientProtocols, protocol) {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":         false,
			"model":      modelName,
			"protocol":   protocol,
			"request_id": reqID,
			"error":      map[string]string{"type": "invalid_request", "message": "protocol is not supported for this model"},
		})
		return
	}

	prompt := strings.TrimSpace(req.Prompt)
	if len(prompt) > 4096 {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":         false,
			"model":      modelName,
			"protocol":   protocol,
			"request_id": reqID,
			"error":      map[string]string{"type": "invalid_request", "message": "prompt exceeds smoke test limit"},
		})
		return
	}
	if prompt == "" {
		prompt = "Say hello in one sentence."
	}

	const maxOutputCap = 64
	var api modelAPI
	var payload map[string]any
	switch protocol {
	case "openai-responses":
		api = responsesAPI
		payload = map[string]any{"model": modelName, "input": prompt, "max_output_tokens": maxOutputCap}
	case "anthropic":
		api = messagesAPI
		payload = map[string]any{
			"model":      modelName,
			"messages":   []map[string]string{{"role": "user", "content": prompt}},
			"max_tokens": maxOutputCap,
		}
	case "gemini":
		api = geminiAPI
		payload = map[string]any{
			"contents": []any{
				map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}},
			},
			"generationConfig": map[string]any{"maxOutputTokens": maxOutputCap},
		}
	default:
		api = chatAPI
		payload = map[string]any{
			"model":      modelName,
			"messages":   []map[string]string{{"role": "user", "content": prompt}},
			"max_tokens": maxOutputCap,
		}
	}
	rawPayload, _ := json.Marshal(payload)

	subReq := r.Clone(r.Context())
	subReq.Method = http.MethodPost
	subReq.Body = io.NopCloser(bytes.NewReader(rawPayload))
	subReq.ContentLength = int64(len(rawPayload))
	subReq.Header = r.Header.Clone()
	subReq.Header.Set("Content-Type", "application/json")
	if api == messagesAPI && subReq.Header.Get("anthropic-version") == "" {
		subReq.Header.Set("anthropic-version", "2023-06-01")
	}

	rec := newPortalTryCapture()
	start := time.Now()
	if api == geminiAPI {
		// 原生 Gemini 试调直接复用共享调度流水线，保持模型名在路径语义中而不写入请求体。
		q := modelRequest{api: geminiAPI, body: payload, header: subReq.Header, showProviders: show}
		g.runModelRequest(rec, subReq, &q, modelName, ProviderPrefs{}, writeErr)
	} else {
		g.serveModelRequest(rec, subReq, api, show)
	}
	latencyMS := time.Since(start).Milliseconds()

	if rid := rec.Header().Get("X-Tollarch-Request-Id"); rid != "" {
		reqID = rid
		w.Header().Set("X-Tollarch-Request-Id", reqID)
	}

	if rec.code < 200 || rec.code >= 300 {
		errType := "upstream_error"
		errMsg := "smoke test request failed"
		var errBody struct {
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.Unmarshal(rec.body.Bytes(), &errBody) == nil {
			if errBody.Error.Type != "" {
				errType = errBody.Error.Type
			}
			if errBody.Error.Message != "" {
				errMsg = errBody.Error.Message
			}
		}
		writeJSON(w, rec.code, map[string]any{
			"ok":         false,
			"model":      modelName,
			"protocol":   protocol,
			"latency_ms": latencyMS,
			"request_id": reqID,
			"error":      map[string]string{"type": errType, "message": errMsg},
		})
		return
	}

	reply := extractTryReplyText(protocol, rec.body.Bytes())
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"model":      modelName,
		"protocol":   protocol,
		"reply":      reply,
		"latency_ms": latencyMS,
		"request_id": reqID,
	})
}

func extractTryReplyText(protocol string, raw []byte) string {
	switch protocol {
	case "openai-responses":
		var resp struct {
			Output []struct {
				Type    string `json:"type"`
				Role    string `json:"role"`
				Content []struct {
					Type    string `json:"type"`
					Text    string `json:"text"`
					Refusal string `json:"refusal"`
				} `json:"content"`
			} `json:"output"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			return ""
		}
		var b strings.Builder
		for _, item := range resp.Output {
			if item.Type != "message" || item.Role != "assistant" {
				continue
			}
			for _, block := range item.Content {
				switch block.Type {
				case "output_text":
					b.WriteString(block.Text)
				case "refusal":
					b.WriteString(block.Refusal)
				}
			}
		}
		return b.String()
	case "anthropic":
		var resp struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal(raw, &resp) != nil {
			return ""
		}
		var b strings.Builder
		for _, block := range resp.Content {
			if block.Type == "text" {
				b.WriteString(block.Text)
			}
		}
		return b.String()
	case "gemini":
		var resp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(raw, &resp) != nil || len(resp.Candidates) == 0 {
			return ""
		}
		var b strings.Builder
		for _, part := range resp.Candidates[0].Content.Parts {
			if !part.Thought {
				b.WriteString(part.Text)
			}
		}
		return b.String()
	default:
		var resp struct {
			Choices []struct {
				Message struct {
					Content string `json:"content"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(raw, &resp) != nil || len(resp.Choices) == 0 {
			return ""
		}
		return resp.Choices[0].Message.Content
	}
}

func mergeHiddenCapability(dst *Capability, src Capability) {
	if rank := hiddenRouteRank(src) - hiddenRouteRank(*dst); rank != 0 {
		if rank > 0 {
			*dst = src
		}
		return
	}
	dst.ClaudeCode = dst.ClaudeCode || src.ClaudeCode
	dst.CodexWebSearch = dst.CodexWebSearch && src.CodexWebSearch
	dst.ClientProtocols = unionClientProtocols(dst.ClientProtocols, src.ClientProtocols)
	dst.DataLeavesRegion = mergeDataLeavesRegion(dst.DataLeavesRegion, src.DataLeavesRegion)
	dst.Request = mergeHiddenRequest(dst.Request, src.Request, dst.Entitled)
}

func unionClientProtocols(dst, src []string) []string {
	for _, protocol := range src {
		if !slices.Contains(dst, protocol) {
			dst = append(dst, protocol)
		}
	}
	return dst
}

func mergeDataLeavesRegion(a, b *bool) *bool {
	if (a != nil && *a) || (b != nil && *b) {
		v := true
		return &v
	}
	if a != nil {
		return a
	}
	return b
}
