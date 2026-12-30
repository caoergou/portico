package gateway

import (
	"encoding/json"
	"net/http"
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
