package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

func priced(id string, input, output float64) catalog.Model {
	return catalog.Model{ID: id, ModelPrice: catalog.ModelPrice{Input: &input, Output: &output}}
}

// One supplier publishes a price list per region. Billing and the console must
// read the list of the endpoint's own region.
func TestCatalogPriceFollowsTheEndpointRegion(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_QWEN", "test-key")
	e := setup(t)
	e.g.Catalog.SetModels("alibaba", priced("qwen-x", 2, 6), priced("only-global", 1, 1))
	e.g.Catalog.SetModels("alibaba-cn", priced("qwen-x", 1.5, 4.5))
	for _, tc := range []struct {
		base, model string
		input       int64 // zero means no known price
	}{
		{"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "qwen-x", 1_500_000},
		{"https://ws-demo.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", "qwen-x", 2_000_000},
		{"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "only-global", 0},
	} {
		ch := Channel{ID: "east", Revision: 1, Protocol: "openai-chat", BaseURL: tc.base, UpstreamModel: tc.model}
		dest := e.g.describeDestination(tc.base, tc.model)
		billed := e.g.resolveAttemptRates(candidate{m: ch.manifest(), upstream: tc.model, revision: 1}, dest.CatalogID).managed
		shown := e.g.enrichProviderModelCard("qwen", tc.base, tc.model).CatalogRateCard
		if tc.input == 0 {
			if billed.Source != pricing.SourceUnknown || shown == nil || shown.InputMicrodollarsPer1M != nil {
				t.Fatalf("%s %s: another region's price was used: billed=%+v shown=%+v", tc.base, tc.model, billed, shown)
			}
			continue
		}
		if billed.Source != pricing.SourceCatalog || *billed.InputMicrodollarsPer1M != tc.input || shown == nil || *shown.InputMicrodollarsPer1M != tc.input {
			t.Fatalf("%s: billed=%+v shown=%+v", tc.base, billed, shown)
		}
		if admin, member := e.g.resolveAdminModelPrice(ch, dest.CatalogID), e.g.portalManagedModelPrice(ch, true); admin == nil || member == nil || *admin.Input != *member.Input || int64(*admin.Input*1e6) != tc.input {
			t.Fatalf("%s: admin=%+v member=%+v", tc.base, admin, member)
		}
	}
}

func TestClearRateCardReturnsToTheCatalogPrice(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_DEEPSEEK", "test-key")
	e := setup(t)
	e.g.Catalog.SetModels("deepseek", priced("ds-chat", 3, 9))
	const path = "/admin/api/channels/east"
	price := func() (float64, string) {
		t.Helper()
		ch := e.g.channels.snapshot()[0]
		p := e.g.resolveAdminModelPrice(ch, e.g.describeDestination(ch.BaseURL, ch.UpstreamModel).CatalogID)
		if p == nil {
			t.Fatal("no price")
		}
		return *p.Input, p.Source
	}
	c := Channel{ID: "east", Name: "East", Protocol: "openai-chat", BaseURL: "https://api.deepseek.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_DEEPSEEK",
		PublicModel: "team-code", UpstreamModel: "ds-chat", RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(500_000)), OutputMicrodollarsPer1M: new(int64(700_000))}}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", c); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}
	write := func(body map[string]any, want int) string {
		t.Helper()
		ch := e.g.channels.snapshot()[0]
		base := map[string]any{"id": ch.ID, "name": ch.Name, "revision": ch.Revision, "protocol": ch.Protocol, "base_url": ch.BaseURL,
			"credential_env": ch.CredentialEnv, "public_model": ch.PublicModel, "upstream_model": ch.UpstreamModel}
		for k, v := range body {
			base[k] = v
		}
		code, _, raw := e.do("PUT", path, "ka", base)
		if code != want {
			t.Fatalf("write %v: %d %s", body, code, raw)
		}
		return raw
	}
	if in, src := price(); in != 0.5 || src != "rate_card" {
		t.Fatalf("custom price: %v %s", in, src)
	}
	write(map[string]any{"priority": 1}, http.StatusOK)
	if in, _ := price(); in != 0.5 {
		t.Fatalf("an omitted price must keep the saved one: %v", in)
	}
	write(map[string]any{"clear_rate_card": true, "rate_card": map[string]any{"currency": "USD"}}, http.StatusBadRequest)
	if raw := write(map[string]any{"clear_rate_card": true}, http.StatusOK); strings.Contains(raw, "clear_rate_card") {
		t.Fatalf("the write flag must not be stored or returned: %s", raw)
	}
	if in, src := price(); in != 3 || src != "catalog" {
		t.Fatalf("cleared price: %v %s", in, src)
	}

	// The account write used by the provider page follows the same rule.
	conn := e.g.listConnections()[0]
	conn.Deployments[0].RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(800_000)), OutputMicrodollarsPer1M: new(int64(900_000))}
	save := func() {
		t.Helper()
		code, _, raw := e.do("PUT", "/admin/api/connections/"+conn.ID, "ka", conn)
		if code != http.StatusOK || strings.Contains(raw, "clear_rate_card") {
			t.Fatalf("account write: %d %s", code, raw)
		}
		conn = e.g.listConnections()[0]
	}
	save()
	if in, src := price(); in != 0.8 || src != "rate_card" {
		t.Fatalf("account price: %v %s", in, src)
	}
	conn.Deployments[0].RateCard, conn.Deployments[0].ClearRateCard = nil, true
	save()
	if in, src := price(); in != 3 || src != "catalog" {
		t.Fatalf("cleared account price: %v %s", in, src)
	}
}

// The console names the supplier and its address. The gateway picks the list.
func TestCatalogSearchAndFallbackUseTheListOfTheAddress(t *testing.T) {
	e := setup(t)
	e.g.Catalog.SetModels("alibaba", priced("qwen-x", 2, 6), priced("only-global", 1, 1))
	e.g.Catalog.SetModels("alibaba-cn", priced("qwen-x", 1.5, 4.5))
	const beijing, singapore = "https://ws-demo.cn-beijing.maas.aliyuncs.com", "https://ws-demo.ap-southeast-1.maas.aliyuncs.com"
	for base, want := range map[string]float64{beijing: 1.5, singapore: 2, "": 2} {
		var found catalog.SearchResult
		code, _, raw := e.do("GET", "/admin/api/model-catalog?q=qwen-x&provider=qwen&base_url="+base, "ka", nil)
		if err := json.Unmarshal([]byte(raw), &found); err != nil || code != http.StatusOK || len(found.Models) != 1 || *found.Models[0].Model.Input != want {
			t.Fatalf("%q: %d %s", base, code, raw)
		}
	}
	ids, cards := e.g.catalogFallbackModels("qwen", beijing)
	if len(ids) != 2 {
		t.Fatalf("models %v", ids)
	}
	for _, card := range cards {
		known := card.CatalogRateCard != nil && card.CatalogRateCard.InputMicrodollarsPer1M != nil
		if card.ID == "qwen-x" && (!known || *card.CatalogRateCard.InputMicrodollarsPer1M != 1_500_000) || card.ID == "only-global" && (known || card.InputPerMTok != nil) {
			t.Fatalf("%s shows a price of another region: %+v", card.ID, card)
		}
	}
}

func TestEnrichProviderModelCardMixedCaseVertexPrefix(t *testing.T) {
	e := setup(t)
	e.g.Catalog.SetModels("google-vertex", priced("gemini-3.5-flash", 0.5, 1.5))
	e.g.Catalog.SetModels("llmgateway-providers", priced("google-vertex/gemini-3.5-flash", 9, 9))

	const vertexURL = "https://us-central1-aiplatform.googleapis.com/v1/projects/demo/locations/us-central1/endpoints/openapi"
	lower := e.g.enrichProviderModelCard("google-vertex", vertexURL, "google-vertex/gemini-3.5-flash")
	mixed := e.g.enrichProviderModelCard("google-vertex", vertexURL, "Google-Vertex/gemini-3.5-flash")
	if mixed.ProviderID != "google-vertex" || mixed.ProviderID != lower.ProviderID ||
		mixed.CatalogRateCard == nil || mixed.CatalogRateCard.InputMicrodollarsPer1M == nil ||
		*mixed.CatalogRateCard.InputMicrodollarsPer1M != 500_000 {
		t.Fatalf("mixed-case vertex card = %+v (rate=%+v), want google-vertex price matching %+v", mixed, mixed.CatalogRateCard, lower.CatalogRateCard)
	}

	// Non-Vertex custom endpoint must still drop the foreign google-vertex price.
	custom := e.g.enrichProviderModelCard("", "https://relay.example/v1", "Google-Vertex/gemini-3.5-flash")
	if custom.ProviderID != "google-vertex" || custom.CatalogRateCard == nil ||
		custom.CatalogRateCard.Source != string(pricing.SourceUnknown) ||
		custom.CatalogRateCard.InputMicrodollarsPer1M != nil {
		t.Fatalf("custom endpoint leaked foreign vertex price: %+v (rate=%+v)", custom, custom.CatalogRateCard)
	}
}

func TestEnrichProviderModelCardSuggestsCatalogRateForRecognizedCompatibleModel(t *testing.T) {
	e := setup(t)
	cm := priced("sonnet-9", 3, 15)
	cm.Name, cm.ReleaseDate = "Sonnet 9", "2025-09-29"
	cacheRead, cacheWrite := 0.3, 3.75
	cm.Cache, cm.CacheWrite = &cacheRead, &cacheWrite
	tierIn, tierOut := 6.0, 30.0
	cm.Tiers = []catalog.CostTier{{AboveTokens: 200_000, Input: &tierIn, Output: &tierOut}}
	cm.ExplicitCacheReadBps, cm.CacheWrite1hBps = 1_000, 20_000
	e.g.Catalog.SetModels("anthropic", cm)
	const baseURL = "https://relay.example/v1"
	for _, modelID := range []string{"sonnet-9", "Pro/sonnet-9", "anthropic/sonnet-9"} {
		card := e.g.enrichProviderModelCard("", baseURL, modelID)
		if card.Name != "Sonnet 9" || card.ReleaseDate != "2025-09-29" {
			t.Fatalf("%s: recognized metadata lost: %+v", modelID, card)
		}
		if card.CatalogRateCard == nil || card.CatalogRateCard.Source != string(pricing.SourceUnknown) || card.CatalogRateCard.InputMicrodollarsPer1M != nil {
			t.Fatalf("%s: foreign price must stay unattributed: %+v", modelID, card.CatalogRateCard)
		}
		rate := card.SuggestedRateCard
		if rate == nil || rate.Source != string(pricing.SourceCatalog) || rate.Currency != "USD" ||
			rate.InputMicrodollarsPer1M == nil || *rate.InputMicrodollarsPer1M != 3_000_000 ||
			rate.OutputMicrodollarsPer1M == nil || *rate.OutputMicrodollarsPer1M != 15_000_000 ||
			rate.CacheReadMicrodollarsPer1M == nil || *rate.CacheReadMicrodollarsPer1M != 300_000 ||
			rate.CacheWriteMicrodollarsPer1M == nil || *rate.CacheWriteMicrodollarsPer1M != 3_750_000 ||
			rate.ExplicitCacheReadBps != 1_000 || rate.CacheWrite1hBps != 20_000 ||
			len(rate.Tiers) != 1 || rate.Tiers[0].AboveTokens != 200_000 ||
			rate.Tiers[0].InputMicrodollarsPer1M == nil || *rate.Tiers[0].InputMicrodollarsPer1M != 6_000_000 ||
			rate.Tiers[0].OutputMicrodollarsPer1M == nil || *rate.Tiers[0].OutputMicrodollarsPer1M != 30_000_000 {
			t.Fatalf("%s: catalog suggestion incomplete: %+v", modelID, rate)
		}
	}
	unknown := e.g.enrichProviderModelCard("", baseURL, "house-model-9")
	if unknown.SuggestedRateCard != nil || unknown.CatalogRateCard == nil || unknown.CatalogRateCard.Source != string(pricing.SourceUnknown) {
		t.Fatalf("unrecognized model got a price: %+v", unknown)
	}
}

func TestProviderModelsCustomRelaySuggestsCatalogRateWithCachePrices(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	cm := priced("sonnet-9", 3, 15)
	cm.Name, cm.ReleaseDate = "Sonnet 9", "2025-09-29"
	cacheRead, cacheWrite := 0.3, 3.75
	cm.Cache, cm.CacheWrite = &cacheRead, &cacheWrite
	explicitRead := 0.45
	cm.ExplicitCacheRead = &explicitRead
	cm.CacheWrite1hBps = 20_000
	e.g.Catalog.SetModels("anthropic", cm)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"Pro/sonnet-9"}]}`)
	}))
	defer srv.Close()
	code, _, raw := e.do(http.MethodPost, "/admin/api/provider-models/custom", "ka", map[string]any{
		"proxy": "direct", "base_url": srv.URL + "/v1",
	})
	if code != http.StatusOK {
		t.Fatalf("custom relay discovery: %d %s", code, raw)
	}
	var resp struct {
		Models     []string            `json:"models"`
		ModelCards []providerModelCard `json:"model_cards"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil || len(resp.ModelCards) != 1 || resp.Models[0] != "Pro/sonnet-9" {
		t.Fatalf("unexpected discovery response: %v %s", err, raw)
	}
	card := resp.ModelCards[0]
	if card.Name != "Sonnet 9" || card.ReleaseDate != "2025-09-29" || card.CatalogRateCard == nil ||
		card.CatalogRateCard.Source != string(pricing.SourceUnknown) || card.CatalogRateCard.InputMicrodollarsPer1M != nil {
		t.Fatalf("recognized relay card has wrong price attribution: %+v", card)
	}
	rate := card.SuggestedRateCard
	if rate == nil || rate.Source != string(pricing.SourceCatalog) || rate.Currency != "USD" ||
		rate.InputMicrodollarsPer1M == nil || *rate.InputMicrodollarsPer1M != 3_000_000 ||
		rate.OutputMicrodollarsPer1M == nil || *rate.OutputMicrodollarsPer1M != 15_000_000 ||
		rate.CacheReadMicrodollarsPer1M == nil || *rate.CacheReadMicrodollarsPer1M != 300_000 ||
		rate.CacheWriteMicrodollarsPer1M == nil || *rate.CacheWriteMicrodollarsPer1M != 3_750_000 ||
		rate.ExplicitCacheReadMicrodollarsPer1M == nil || *rate.ExplicitCacheReadMicrodollarsPer1M != 450_000 ||
		rate.CacheWrite1hBps != 20_000 {
		t.Fatalf("custom relay catalog suggestion incomplete: %+v", rate)
	}
}

func TestEnrichProviderModelCardSuggestsPriceFromOtherCatalogList(t *testing.T) {
	e := setup(t)
	e.g.Catalog.SetModels("alibaba", priced("only-global", 1, 1))
	e.g.Catalog.SetModels("alibaba-cn", priced("qwen-x", 1.5, 4.5))
	const beijing = "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
	card := e.g.enrichProviderModelCard("qwen", beijing, "only-global")
	if card.CatalogRateCard == nil || card.CatalogRateCard.Source != string(pricing.SourceUnknown) || card.CatalogRateCard.InputMicrodollarsPer1M != nil {
		t.Fatalf("another region's price must stay unattributed: %+v", card)
	}
	rate := card.SuggestedRateCard
	if rate == nil || rate.Source != string(pricing.SourceCatalog) || rate.InputMicrodollarsPer1M == nil ||
		*rate.InputMicrodollarsPer1M != 1_000_000 || rate.OutputMicrodollarsPer1M == nil || *rate.OutputMicrodollarsPer1M != 1_000_000 {
		t.Fatalf("other-region catalog price was not suggested: %+v", rate)
	}
	_, cards := e.g.catalogFallbackModels("qwen", beijing)
	var fallback *providerModelCard
	for i := range cards {
		if cards[i].ID == "only-global" {
			fallback = &cards[i]
		}
	}
	if fallback == nil || fallback.CatalogRateCard == nil || fallback.CatalogRateCard.InputMicrodollarsPer1M != nil ||
		fallback.SuggestedRateCard == nil || fallback.SuggestedRateCard.InputMicrodollarsPer1M == nil ||
		*fallback.SuggestedRateCard.InputMicrodollarsPer1M != 1_000_000 {
		t.Fatalf("fallback card suggestion missing: %+v", fallback)
	}
}

func TestEncodeRateCardKeepsCacheRulesAndTiers(t *testing.T) {
	tierIn, tierOut := int64(6_000_000), int64(30_000_000)
	exactRead, exactHour := int64(450_000), int64(6_000_000)
	raw, err := encodeRateCard(&pricing.RateCard{
		Currency: "usd", InputMicrodollarsPer1M: new(int64(3_000_000)), OutputMicrodollarsPer1M: new(int64(15_000_000)),
		Tiers:                []pricing.PriceTier{{AboveTokens: 200_000, InputMicrodollarsPer1M: &tierIn, OutputMicrodollarsPer1M: &tierOut}},
		ExplicitCacheReadBps: 1_000, CacheWrite1hBps: 20_000,
		ExplicitCacheReadMicrodollarsPer1M: &exactRead, CacheWrite1hMicrodollarsPer1M: &exactHour,
	})
	if err != nil || raw == nil {
		t.Fatalf("encode rate card: %v", err)
	}
	stored := parseRateCard(raw)
	if stored == nil || stored.Currency != "USD" || len(stored.Tiers) != 1 ||
		stored.ExplicitCacheReadBps != 1_000 || stored.CacheWrite1hBps != 20_000 ||
		stored.ExplicitCacheReadMicrodollarsPer1M == nil || *stored.ExplicitCacheReadMicrodollarsPer1M != exactRead ||
		stored.CacheWrite1hMicrodollarsPer1M == nil || *stored.CacheWrite1hMicrodollarsPer1M != exactHour {
		t.Fatalf("rate card round trip lost fields: %s", *raw)
	}
	for name, bad := range map[string]*pricing.RateCard{
		"negative explicit read": {Currency: "USD", ExplicitCacheReadMicrodollarsPer1M: new(int64(-1))},
		"negative hourly write":  {Currency: "USD", CacheWrite1hMicrodollarsPer1M: new(int64(-1))},
		"negative explicit bps":  {Currency: "USD", ExplicitCacheReadBps: -1},
		"negative hourly bps":    {Currency: "USD", CacheWrite1hBps: -1},
	} {
		if _, err := encodeRateCard(bad); err == nil {
			t.Fatalf("%s accepted", name)
		}
	}
}
