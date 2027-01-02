package gateway

import (
	"context"
	"errors"
	"mime"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

type catalogRateCard struct {
	Source                             string              `json:"source"`
	Currency                           string              `json:"currency,omitempty"`
	InputMicrodollarsPer1M             *int64              `json:"input_microdollars_per_1m,omitempty"`
	OutputMicrodollarsPer1M            *int64              `json:"output_microdollars_per_1m,omitempty"`
	CacheReadMicrodollarsPer1M         *int64              `json:"cache_read_microdollars_per_1m,omitempty"`
	CacheWriteMicrodollarsPer1M        *int64              `json:"cache_write_microdollars_per_1m,omitempty"`
	ExplicitCacheReadBps               int64               `json:"explicit_cache_read_bps,omitempty"`
	CacheWrite1hBps                    int64               `json:"cache_write_1h_bps,omitempty"`
	ExplicitCacheReadMicrodollarsPer1M *int64              `json:"explicit_cache_read_microdollars_per_1m,omitempty"`
	CacheWrite1hMicrodollarsPer1M      *int64              `json:"cache_write_1h_microdollars_per_1m,omitempty"`
	Tiers                              []pricing.PriceTier `json:"tiers,omitempty"`
}

type providerModelCard struct {
	ID                  string                    `json:"id"`
	Name                string                    `json:"name"`
	ProviderID          string                    `json:"provider_id"`
	CanonicalModelID    string                    `json:"canonical_model_id,omitempty"`
	Family              string                    `json:"family,omitempty"`
	ReleaseDate         string                    `json:"release_date,omitempty"`
	LastUpdated         string                    `json:"last_updated,omitempty"`
	CatalogStatus       string                    `json:"catalog_status,omitempty"`
	Ubiquity            int                       `json:"ubiquity,omitempty"`
	Context             int                       `json:"context,omitempty"`
	MaxOutput           int                       `json:"max_output,omitempty"`
	Reasoning           *bool                     `json:"reasoning,omitempty"`
	ReasoningOptions    []catalog.ReasoningOption `json:"reasoning_options,omitempty"`
	ToolCall            *bool                     `json:"tool_call,omitempty"`
	StructuredOutput    *bool                     `json:"structured_output,omitempty"`
	Modalities          *catalog.Modalities       `json:"modalities,omitempty"`
	InputPerMTok        *float64                  `json:"input_per_mtok,omitempty"`
	OutputPerMTok       *float64                  `json:"output_per_mtok,omitempty"`
	CacheReadPerMTok    *float64                  `json:"cache_read_per_mtok,omitempty"`
	Tiers               []catalog.CostTier        `json:"tiers,omitempty"`
	RecommendedProtocol string                    `json:"recommended_protocol"`
	CatalogRateCard     *catalogRateCard          `json:"catalog_rate_card,omitempty"`
	Retired             bool                      `json:"retired,omitempty"`
	OfflineAt           string                    `json:"offline_at,omitempty"`
	ModelType           string                    `json:"model_type,omitempty"`
	Description         string                    `json:"description,omitempty"`
	DescriptionZH       string                    `json:"description_zh,omitempty"`
	SuccessorModel      string                    `json:"successor_model,omitempty"`
	ComparedTo          string                    `json:"compared_to,omitempty"`
	WhatsNew            []string                  `json:"whats_new,omitempty"`
	WhatsNewZH          []string                  `json:"whats_new_zh,omitempty"`
	IsLatestSnapshot    bool                      `json:"is_latest_snapshot,omitempty"`
	WireConstraints     *catalog.WireConstraints  `json:"wire_constraints,omitempty"`
	OffPeak             *catalog.OffPeakSchedule  `json:"off_peak,omitempty"`
	SuggestedRateCard   *catalogRateCard          `json:"suggested_rate_card,omitempty"`
	EndpointTypes       []string                  `json:"endpoint_types,omitempty"`
	GatewaySupported    bool                      `json:"gateway_supported"`
}

// nativeProtocolBase is one native protocol the supplier supports on the
// connection endpoint, with the origin-relative base path it needs. The
// account wizard expands each selected model into one disabled deployment per
// entry, mirroring the server-side native auto-fill used by batch publish.
type nativeProtocolBase struct {
	Protocol string `json:"protocol"`
	BasePath string `json:"base_path"`
}

// nativeProtocolList resolves the supplier's native protocols for a connection
// base through the same origin-bound pipeline as batch publish. An empty base
// yields the generic openai-chat default so custom relays keep a single route.
func nativeProtocolList(providerID, baseURL string) []nativeProtocolBase {
	pid := providerID
	bases := connectionProtocolBases(Connection{ProviderID: &pid, BaseURL: baseURL})
	out := make([]nativeProtocolBase, 0, len(bases))
	for protocol, basePath := range bases {
		out = append(out, nativeProtocolBase{Protocol: protocol, BasePath: basePath})
	}
	slices.SortFunc(out, func(a, b nativeProtocolBase) int { return strings.Compare(a.Protocol, b.Protocol) })
	return out
}

func sameCatalogOrigin(providerID, endpointURL, targetOriginURL string) bool {
	return sameEndpointOrigin(endpointURL, targetOriginURL) || provider.AllowsCatalogOrigin(providerID, endpointURL, targetOriginURL)
}

// This directory is synced separately from the credentialed provider lookup.
func (g *Gateway) handleModelCatalog(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params := r.URL.Query()
	list := ""
	if ids := provider.CatalogIDs(params.Get("provider"), params.Get("base_url")); len(ids) != 0 {
		list = ids[0]
	}
	var found catalog.SearchResult
	if query := strings.TrimSpace(params.Get("q")); list == "" && params.Get("sort") == "newest" {
		found = g.Catalog.SearchNewest(query)
	} else if query == "" && list != "" {
		found = g.Catalog.Browse(list)
	} else {
		found = g.Catalog.Search(query, list)
	}
	writeJSON(w, http.StatusOK, g.modelCatalogView(found))
}

func (g *Gateway) handleProviderModels(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		writeCatalogError(w, http.StatusUnsupportedMediaType, "Send the catalog request as application/json.")
		return
	}
	var options *struct {
		Proxy        string `json:"proxy"`
		APIKey       string `json:"api_key"`
		ConnectionID string `json:"connection_id"`
		ChannelID    string `json:"channel_id"`
		BaseURL      string `json:"base_url"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 8<<10), &options); err != nil || options == nil {
		writeCatalogError(w, http.StatusBadRequest, "Send a JSON object with an optional proxy profile.")
		return
	}
	proxyURL := g.proxyURL(options.Proxy)
	if proxyURL == nil && model.CheckProxyProfile(options.Proxy) != nil {
		writeCatalogError(w, http.StatusBadRequest, "Select an available gateway connection profile.")
		return
	}
	baseURLOverride := provider.SanitizeEndpointBaseURL(options.BaseURL)
	if baseURLOverride != "" {
		if _, err := connectionFields("probe-id", "probe", baseURLOverride, "", options.Proxy); err != nil {
			if refusedByDemo(w, err) {
				return
			}
			writeCatalogError(w, http.StatusBadRequest, err.Error())
			return
		}
	}

	providerID := strings.TrimSpace(r.PathValue("id"))
	if providerID == "custom" {
		providerID = ""
	}
	vendor, hasVendor := provider.Lookup(providerID)

	targetOriginURL := baseURLOverride
	if targetOriginURL == "" && hasVendor {
		targetOriginURL = vendor.CatalogURL
	}

	credential := ""
	if options.APIKey != "" {
		if err := validateUpstreamAPIKey(options.APIKey); err != nil {
			writeCatalogError(w, http.StatusBadRequest, "Provide a valid printable API key.")
			return
		}
		credential = options.APIKey
	} else if options.ConnectionID != "" {
		conn, ok := g.findConnection(options.ConnectionID)
		if !ok {
			writeCatalogError(w, http.StatusNotFound, "The selected connection was not found.")
			return
		}
		if !g.permitsCatalog(conn.ID, conn.subscriptionPlan()) {
			writeCatalogError(w, http.StatusForbidden, "This provider plugin does not allow model discovery.")
			return
		}
		if baseURLOverride == "" {
			if override := provider.CatalogOverrideForConnection(providerID, conn.BaseURL); override != "" {
				resolved := provider.CatalogURLForConnection(providerID, conn.BaseURL)
				if resolved == "" {
					writeCatalogError(w, http.StatusBadRequest, "The stored connection endpoint has no supported model catalog.")
					return
				}
				baseURLOverride, targetOriginURL = override, resolved
			}
		}
		if targetOriginURL != "" && !sameCatalogOrigin(providerID, conn.BaseURL, targetOriginURL) {
			writeCatalogError(w, http.StatusBadRequest, "Stored credential origin does not match the target provider endpoint.")
			return
		}
		if targetOriginURL == "" {
			targetOriginURL = conn.BaseURL
		}
		sec, err := conn.resolveSealedSecret()
		if err != nil {
			writeCatalogError(w, http.StatusBadRequest, "Could not open the stored connection credential.")
			return
		}
		if sec != "" {
			credential = sec
		} else if conn.CredentialEnv != "" && provider.CheckCredentialOrigin(conn.CredentialEnv, targetOriginURL) == nil {
			credential = os.Getenv(conn.CredentialEnv)
		}
	} else if options.ChannelID != "" {
		ch, ok := g.findChannel(options.ChannelID)
		if !ok {
			writeCatalogError(w, http.StatusNotFound, "The selected channel was not found.")
			return
		}
		if !g.permitsCatalog(ch.ConnectionID, ch.plan) {
			writeCatalogError(w, http.StatusForbidden, "This provider plugin does not allow model discovery.")
			return
		}
		if targetOriginURL != "" && !sameCatalogOrigin(providerID, ch.BaseURL, targetOriginURL) {
			writeCatalogError(w, http.StatusBadRequest, "Stored credential origin does not match the target provider endpoint.")
			return
		}
		if targetOriginURL == "" {
			targetOriginURL = ch.BaseURL
		}
		sec, err := ch.resolveSealedSecret()
		if err != nil {
			writeCatalogError(w, http.StatusBadRequest, "Could not open the stored channel credential.")
			return
		}
		if sec != "" {
			credential = sec
		} else if ch.CredentialEnv != "" && provider.CheckCredentialOrigin(ch.CredentialEnv, targetOriginURL) == nil {
			credential = os.Getenv(ch.CredentialEnv)
		}
	}

	var blocked error
	list, err := provider.ListModelsWithCredential(r.Context(), providerID, options.Proxy, credential, baseURLOverride, func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
		m.ProxyURL = proxyURL
		res, err := model.DoChannelRequest(m, req)
		if blocked = nil; errors.Is(err, model.ErrBlockedAddress) {
			blocked = err
		}
		return res, err
	})
	if err != nil {
		if refusedByDemo(w, blocked) {
			return
		}
		if blocked != nil {
			writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{
				"type": "egress_address_blocked", "message": "The outbound security policy blocked the provider address.",
			}})
			return
		}
		if errors.Is(err, provider.ErrNoModelCatalog) && hasVendor &&
			((baseURLOverride == "" && (!vendor.ModelCatalog || strings.Contains(vendor.CatalogURL, "{"))) ||
				(baseURLOverride != "" && provider.IsOfficialHost(providerID, targetOriginURL))) {
			fallbackModels, fallbackCards := g.catalogFallbackModels(providerID, targetOriginURL)
			writeJSON(w, http.StatusOK, map[string]any{
				"models":           fallbackModels,
				"truncated":        false,
				"model_cards":      fallbackCards,
				"native_protocols": nativeProtocolList(providerID, baseURLOverride),
			})
			return
		}
		status := http.StatusBadGateway
		switch {
		case errors.Is(err, provider.ErrCatalogCredential), errors.Is(err, provider.ErrNoModelCatalog):
			status = http.StatusBadRequest
		case errors.Is(err, context.DeadlineExceeded):
			status = http.StatusGatewayTimeout
		}
		if errors.Is(err, provider.ErrCatalogRateLimited) {
			writeSyncError(w, status, "provider_rate_limited", err.Error())
			return
		}
		writeCatalogError(w, status, err.Error())
		return
	}

	cards := make([]providerModelCard, 0, len(list.Models))
	for _, modelID := range list.Models {
		card := g.enrichProviderModelCard(providerID, baseURLOverride, modelID)
		if live, ok := list.Cards[modelID]; ok {
			card = mergeLiveModelCard(card, live)
		}
		card.GatewaySupported = g.supportsModel(card)
		cards = append(cards, card)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"models":           list.Models,
		"truncated":        list.Truncated,
		"model_cards":      cards,
		"native_protocols": nativeProtocolList(providerID, baseURLOverride),
	})
}

// mergeLiveModelCard overlays account-live directory metadata onto the
// catalog-enriched card. The prices on the card stay those of the public
// catalog and a list never fills in a RateCard, which belongs to the
// administrator. A price from the list is stored with the account's model list
// and used by pricing.Resolve.
func mergeLiveModelCard(card providerModelCard, live provider.ModelCard) providerModelCard {
	if live.Name != "" {
		card.Name = live.Name
	}
	if live.ModelType != "" && card.ModelType == "" {
		card.ModelType = live.ModelType
	}
	if live.Context > 0 {
		card.Context = live.Context
	}
	if live.MaxOutput > 0 {
		card.MaxOutput = live.MaxOutput
	}
	if live.Reasoning != nil {
		card.Reasoning = live.Reasoning
	}
	if live.ToolCall != nil {
		card.ToolCall = live.ToolCall
	}
	if live.StructuredOutput != nil {
		card.StructuredOutput = live.StructuredOutput
	}
	if len(live.InputModalities) > 0 || len(live.OutputModalities) > 0 {
		card.Modalities = &catalog.Modalities{Input: live.InputModalities, Output: live.OutputModalities}
	}
	card.EndpointTypes = live.EndpointTypes
	card.Retired = card.Retired || live.Retired
	if live.OfflineAt != "" {
		card.OfflineAt = live.OfflineAt
	}
	if live.SuggestedInputMicrosPer1M != nil && live.SuggestedOutputMicrosPer1M != nil {
		src := live.SuggestedRateSource
		if src == "" {
			src = "relay_pricing"
		}
		card.SuggestedRateCard = &catalogRateCard{
			Source:                  src,
			Currency:                "USD",
			InputMicrodollarsPer1M:  live.SuggestedInputMicrosPer1M,
			OutputMicrodollarsPer1M: live.SuggestedOutputMicrosPer1M,
		}
	}
	return card
}

func (g *Gateway) findConnection(id string) (Connection, bool) {
	for _, c := range g.listConnections() {
		if c.ID == id {
			return c, true
		}
	}
	return Connection{}, false
}

func (g *Gateway) findChannel(id string) (Channel, bool) {
	for _, c := range g.channels.snapshot() {
		if c.ID == id {
			return c, true
		}
	}
	return Channel{}, false
}

func normalizeRecommendedProtocol(providerID, hint string) string {
	if strings.EqualFold(strings.TrimSpace(providerID), "anthropic") || hint == catalog.ProtocolAnthropicMessages {
		return "anthropic"
	}
	if hint == catalog.ProtocolOpenAIResponses {
		return "openai-responses"
	}
	return "openai-chat"
}

// dropPrice is for a card read from another region's entry: it describes the
// same model, but its price does not apply here.
func (card *providerModelCard) dropPrice() {
	card.InputPerMTok, card.OutputPerMTok, card.CacheReadPerMTok = nil, nil, nil
	card.Tiers = nil
	card.CatalogRateCard = &catalogRateCard{Source: string(pricing.SourceUnknown)}
}

// suggestCatalogRate keeps the public catalog price of a recognized model as a
// suggestion when it cannot be attributed to this endpoint. The price includes
// the catalog's cache prices, cache lifetime rules and tiers so a saved route
// can price cached tokens alike.
func (g *Gateway) suggestCatalogRate(card *providerModelCard, catalogProviderID, modelID string) {
	if g.Catalog == nil || card.SuggestedRateCard != nil ||
		card.CatalogRateCard == nil || card.CatalogRateCard.Source != string(pricing.SourceUnknown) {
		return
	}
	ref := pricing.CatalogReferenceRates(g.Catalog, catalogProviderID, modelID)
	if ref.Source == pricing.SourceUnknown || ref.InputMicrodollarsPer1M == nil || ref.OutputMicrodollarsPer1M == nil {
		return
	}
	card.SuggestedRateCard = &catalogRateCard{
		Source:                             string(ref.Source),
		Currency:                           ref.Currency,
		InputMicrodollarsPer1M:             ref.InputMicrodollarsPer1M,
		OutputMicrodollarsPer1M:            ref.OutputMicrodollarsPer1M,
		CacheReadMicrodollarsPer1M:         ref.CacheReadMicrodollarsPer1M,
		CacheWriteMicrodollarsPer1M:        ref.CacheWriteMicrodollarsPer1M,
		ExplicitCacheReadBps:               ref.ExplicitCacheReadBps,
		CacheWrite1hBps:                    ref.CacheWrite1hBps,
		ExplicitCacheReadMicrodollarsPer1M: ref.ExplicitCacheReadMicrodollarsPer1M,
		CacheWrite1hMicrodollarsPer1M:      ref.CacheWrite1hMicrodollarsPer1M,
		Tiers:                              ref.Tiers,
	}
}

func (g *Gateway) catalogFallbackModels(providerID, baseURL string) ([]string, []providerModelCard) {
	if g.Catalog == nil {
		return []string{}, []providerModelCard{}
	}
	var models []string
	var cards []providerModelCard
	seen := make(map[string]bool)
	for i, pid := range provider.CatalogIDs(providerID, baseURL) {
		res := g.Catalog.Browse(pid)
		for _, entry := range res.Models {
			if seen[entry.Model.ID] {
				continue
			}
			seen[entry.Model.ID] = true
			models = append(models, entry.Model.ID)
			card := g.buildProviderModelCard(providerID, entry.ProviderID, entry.Model)
			if i > 0 {
				card.dropPrice()
				g.suggestCatalogRate(&card, pid, entry.Model.ID)
			}
			card.GatewaySupported = g.supportsModel(card)
			cards = append(cards, card)
		}
	}
	if models == nil {
		models = []string{}
		cards = []providerModelCard{}
	}
	return models, cards
}

// dropForeignPrice removes a price that a saved route would not have: it is on
// the list of another provider than the one at this address.
func (g *Gateway) dropForeignPrice(card *providerModelCard, list, baseURL string) {
	if g.describeDestination(baseURL, card.ID).CatalogID != list {
		card.dropPrice()
	}
}

func (g *Gateway) enrichProviderModelCard(providerID, baseURL, modelID string) providerModelCard {
	if g.Catalog != nil {
		for i, pid := range provider.CatalogIDs(providerID, baseURL) {
			if cm, ok := g.Catalog.Lookup(pid, modelID); ok {
				card := g.buildProviderModelCard(providerID, pid, cm)
				card.ID = modelID
				if i > 0 {
					card.dropPrice()
					g.suggestCatalogRate(&card, pid, cm.ID)
				}
				return card
			}
			if _, bare, cut := strings.Cut(modelID, "/"); cut {
				if cm, ok := g.Catalog.Lookup(pid, bare); ok && strings.EqualFold(cm.CanonicalID, modelID) {
					card := g.buildProviderModelCard(providerID, pid, cm)
					card.ID = modelID
					if i > 0 {
						card.dropPrice()
						g.suggestCatalogRate(&card, pid, cm.ID)
					}
					return card
				}
			}
		}
		if strings.Contains(modelID, "/") {
			if p, m, ok := strings.Cut(modelID, "/"); ok {
				lookupProvider := p
				cm, found := g.Catalog.Lookup(lookupProvider, m)
				if !found {
					if lp := strings.ToLower(strings.TrimSpace(p)); lp != lookupProvider {
						lookupProvider = lp
						cm, found = g.Catalog.Lookup(lookupProvider, m)
					}
				}
				if found {
					card := g.buildProviderModelCard(providerID, lookupProvider, cm)
					card.ID = modelID
					g.dropForeignPrice(&card, lookupProvider, baseURL)
					g.suggestCatalogRate(&card, lookupProvider, cm.ID)
					return card
				}
			}
		}
		res := g.Catalog.Search(modelID, "")
		if idx := slices.IndexFunc(res.Models, func(e catalog.SearchEntry) bool {
			return strings.EqualFold(e.Model.ID, modelID) || strings.EqualFold(e.Model.CanonicalID, modelID)
		}); idx >= 0 {
			e := res.Models[idx]
			card := g.buildProviderModelCard(providerID, e.ProviderID, e.Model)
			card.ID = modelID
			if _, registered := provider.Lookup(providerID); !registered {
				g.dropForeignPrice(&card, e.ProviderID, baseURL)
			}
			g.suggestCatalogRate(&card, e.ProviderID, e.Model.ID)
			return card
		}
		cleaned := catalog.CleanRelayModelSlug(modelID)
		if matchedProvider, cm, ok := g.Catalog.LookupCanonicalDisplayEntry(providerID, cleaned); ok {
			card := g.buildProviderModelCard(providerID, providerID, cm)
			card.ID = modelID
			if providerID == "" {
				card.ProviderID = "custom"
				card.dropPrice()
				g.suggestCatalogRate(&card, matchedProvider, cm.ID)
			} else if _, exact := g.Catalog.Lookup(providerID, cm.ID); !exact {
				card.dropPrice()
				g.suggestCatalogRate(&card, matchedProvider, cm.ID)
			}
			return card
		}
	}
	rec := normalizeRecommendedProtocol(providerID, catalog.InferProtocolHint(providerID, modelID, ""))
	pid := providerID
	if pid == "" {
		pid = "custom"
	}
	return providerModelCard{
		ID:                  modelID,
		Name:                modelID,
		ProviderID:          pid,
		RecommendedProtocol: rec,
		CatalogRateCard: &catalogRateCard{
			Source: string(pricing.SourceUnknown),
		},
	}
}

func (g *Gateway) buildProviderModelCard(requestedProviderID, catalogProviderID string, cm catalog.Model) providerModelCard {
	hint := catalog.InferProtocolHint(catalogProviderID, cm.ID, "")
	rec := normalizeRecommendedProtocol(requestedProviderID, hint)
	name := cm.Name
	if name == "" {
		name = cm.ID
	}
	var rateCard *catalogRateCard
	if g.Catalog != nil {
		ref := pricing.CatalogReferenceRates(g.Catalog, catalogProviderID, cm.ID)
		rateCard = &catalogRateCard{
			Source:                      string(ref.Source),
			Currency:                    ref.Currency,
			InputMicrodollarsPer1M:      ref.InputMicrodollarsPer1M,
			OutputMicrodollarsPer1M:     ref.OutputMicrodollarsPer1M,
			CacheReadMicrodollarsPer1M:  ref.CacheReadMicrodollarsPer1M,
			CacheWriteMicrodollarsPer1M: ref.CacheWriteMicrodollarsPer1M,
			Tiers:                       ref.Tiers,
		}
	} else {
		rateCard = &catalogRateCard{
			Source:                     string(pricing.SourceCatalog),
			Currency:                   "USD",
			InputMicrodollarsPer1M:     catalog.USDToMicrodollars(cm.Input),
			OutputMicrodollarsPer1M:    catalog.USDToMicrodollars(cm.Output),
			CacheReadMicrodollarsPer1M: catalog.USDToMicrodollars(cm.Cache),
		}
	}
	return providerModelCard{
		ID:                  cm.ID,
		Name:                name,
		ProviderID:          catalogProviderID,
		CanonicalModelID:    cm.CanonicalID,
		Family:              cm.Family,
		ReleaseDate:         cm.ReleaseDate,
		OfflineAt:           cm.SunsetDate,
		LastUpdated:         cm.LastUpdated,
		CatalogStatus:       cm.Status,
		Ubiquity:            cm.Ubiquity,
		Context:             cm.Context,
		MaxOutput:           cm.MaxOutput,
		Reasoning:           cm.Reasoning,
		ReasoningOptions:    cm.ReasoningOptions,
		ToolCall:            cm.ToolCall,
		StructuredOutput:    cm.StructuredOutput,
		Modalities:          cm.Modalities,
		InputPerMTok:        cm.Input,
		OutputPerMTok:       cm.Output,
		CacheReadPerMTok:    cm.Cache,
		Tiers:               cm.Tiers,
		RecommendedProtocol: rec,
		CatalogRateCard:     rateCard,
		Retired:             cm.Retired || cm.Status == "deprecated",
		ModelType:           cm.ModelType,
		Description:         cm.Description,
		DescriptionZH:       cm.DescriptionZH,
		SuccessorModel:      cm.SuccessorModel,
		ComparedTo:          cm.ComparedTo,
		WhatsNew:            slices.Clone(cm.WhatsNew),
		WhatsNewZH:          slices.Clone(cm.WhatsNewZH),
		IsLatestSnapshot:    cm.IsLatestSnapshot,
		WireConstraints:     cm.WireConstraints,
		OffPeak:             cm.OffPeak,
	}
}

func writeCatalogError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"type": "model_catalog_error", "message": message}})
}
