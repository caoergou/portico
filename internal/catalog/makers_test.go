package catalog

import (
	"slices"
	"strings"
	"testing"
)

func priced(id string, in, out float64) Model {
	return Model{ID: id, ModelPrice: ModelPrice{Input: &in, Output: &out}}
}

func makerCatalog() *Catalog {
	c := New()
	c.SetModels("openai", priced("gpt-5.5", 5, 30), priced("gpt-4o", 2.5, 10), priced("gpt-4o-2024-08-06", 2, 8), Model{ID: "gpt-secret"})
	c.SetModels("anthropic", priced("claude-sonnet-4-5", 3, 15))
	c.SetModels("zai", priced("glm-4.6", 0.6, 2.2))
	c.SetModels("zhipuai", priced("glm-4.6", 0.3, 1.1))
	c.SetModels("alibaba-cn", priced("qwen3-max", 1, 4), priced("deepseek-v4", 9, 9), priced("ZHIPU/GLM-4.6", 9, 9))
	c.SetModels("deepseek", priced("deepseek-v4", 1, 2))
	c.SetModels("azure", priced("gpt-5.6", 7, 7))
	return c
}

func TestOfficialPricesFindTheMakersOwnEntry(t *testing.T) {
	c := makerCatalog()
	for name, want := range map[string][]string{
		"gpt-5.5":        {"openai gpt-5.5"},
		"openai/gpt-5.5": {"openai gpt-5.5"},
		"GPT-5-5":        {"openai gpt-5.5"}, // a reseller writes dots and dashes as it likes
		"vip/gpt-5.5":    {"openai gpt-5.5"},
		"global.anthropic.claude-sonnet-4-5-v1:0": {"anthropic claude-sonnet-4-5"},
		"claude-sonnet-4.5":                       {"anthropic claude-sonnet-4-5"},
		// Both sites of a maker, and no other provider that also has the model.
		"z-ai/glm-4.6":            {"zai glm-4.6", "zhipuai glm-4.6"},
		"deepseek-ai/DeepSeek-V4": {"deepseek deepseek-v4"},
		"qwen3-max":               {"alibaba-cn qwen3-max"},
		// A dated version has its own price, or the one of the model without the date, marked.
		"gpt-4o-2024-08-06": {"openai gpt-4o-2024-08-06"},
		"gpt-4o-2024-11-20": {"openai gpt-4o undated"},
		// No price of the maker applies.
		"openai/gpt-5.5:free": nil, "free/gpt-5.5": nil, "[free]gpt-5.5": nil, "【免费】gpt-5.5": nil, "gpt-5.5:thinking": nil,
		"gpt-5.5-high": nil, "gpt-secret": nil, "gpt-5.6": nil, "raw-model": nil, "": nil, "gpt-4o-4096": nil,
	} {
		var got []string
		for _, p := range c.OfficialPrices(name, "") {
			s := p.List.ID + " " + p.Model
			if p.Undated {
				s += " undated"
			}
			got = append(got, s)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: got %v, want %v", name, got, want)
		}
	}
}

func TestAnAccountAtTheMakerNeedsNoOfficialPrice(t *testing.T) {
	c := makerCatalog()
	for account, want := range map[string]int{"": 2, "azure": 2, "zhipuai-coding-plan": 2, "zhipuai": 0, "zai": 0} {
		if got := c.OfficialPrices("glm-4.6", account); len(got) != want {
			t.Errorf("%q: got %+v, want %d", account, got, want)
		}
	}
}

func TestOfficialPricesNeedOneMakerAndOneEntry(t *testing.T) {
	c := makerCatalog()
	c.SetModels("xai", priced("gpt-5.5", 1, 1)) // two makers claim the name
	if got := c.OfficialPrices("gpt-5.5", ""); got != nil {
		t.Errorf("two makers: got %v", got)
	}
	c = makerCatalog()
	c.SetModels("openai", priced("gpt-5-5", 1, 1)) // two entries of one list have the name
	if got := c.OfficialPrices("gpt-5.5", ""); got != nil {
		t.Errorf("two entries: got %v", got)
	}
}

// A price applies without a question only when one USD entry of a maker is meant.
func TestOfficialMatchIsCertain(t *testing.T) {
	c := makerCatalog()
	c.SetModels("volcengine", priced("doubao-9", 0.44, 2.2))
	for name, want := range map[string]string{
		"gpt-5.5": "openai gpt-5.5", "openai/GPT-5-5": "openai gpt-5.5", "gpt.5.5": "openai gpt-5.5", "claude-sonnet-4.5": "anthropic claude-sonnet-4-5",
		"gpt-4o-2024-08-06": "openai gpt-4o-2024-08-06", // the date has an entry
		"z-ai/glm-4.6":      "zai glm-4.6",              // the site that states USD
		"zhipuai/GLM-4-6":   "zai glm-4.6", "Anthropic/claude-sonnet-4.5": "anthropic claude-sonnet-4-5",
		"gpt-4o-1017": "", "gpt-4o-2024-11-20": "", // only the model without the date
		"qwen3-max": "", "doubao-9": "", // converted from CNY
		"gpt-5.5:free": "", "gpt-5.5-high": "", "gpt-secret": "", "gpt-5.6": "", "house-model": "", "": "",
	} {
		got := ""
		if p, ok := c.OfficialMatch(name, "USD"); ok {
			got = p.List.ID + " " + p.Model
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
	// A name with anything else around it can have another price. The entry is an offer.
	for _, name := range []string{
		"gpt-5.5-v2:0", "vip/gpt-5.5:12", "gpt-5.5:12", "vip/gpt-5.5", "Pro/openai/gpt-5.5", "router/openai/gpt-5.5", "anthropic/gpt-5.5",
		"o.p.e.n.a.i/gpt-5.5", "op-en-ai/gpt-5.5", "Open AI/gpt-5.5", "openai./gpt-5.5", "zai-/glm-4.6", "Z.AI/glm-4.6", // no spelling of a maker is guessed
		"/gpt-5.5", "gpt_5.5", "[sale]gpt-5.5", "claude-sonnet-4-5-v1:0", "anthropic.claude-sonnet-4-5", "global.anthropic.claude-sonnet-4-5-v1:0", "zhipu/glm-4.6",
	} {
		if p, ok := c.OfficialMatch(name, "USD"); ok {
			t.Errorf("%q: matched %s %s without a decision", name, p.List.ID, p.Model)
		}
		if len(c.OfficialPrices(name, "")) == 0 {
			t.Errorf("%q: no offer", name)
		}
	}
	// An addition that can mean another price is not even an offer.
	for _, name := range []string{"vip/gpt-5.5-high", "vip/gpt-5.5:free", "gpt-5.5-high", "gpt-5.5:thinking"} {
		if _, ok := c.OfficialMatch(name, "USD"); ok || len(c.OfficialPrices(name, "")) > 0 {
			t.Errorf("%q: offered", name)
		}
	}
	c.SetModels("xai", priced("gpt-5.5", 1, 1))
	if p, ok := c.OfficialMatch("gpt-5.5", "USD"); ok {
		t.Errorf("two makers: got %+v", p)
	}
}

// An account starts from the price that the maker publishes in its currency, then from
// the one in USD. An amount that the catalog converted is neither.
func TestOfficialMatchTakesThePublishedCurrency(t *testing.T) {
	in := func(currency string, m Model, flat bool) Model {
		m.Prices = map[string]CardCurrencyPrice{currency: {Currency: currency, InputMicrosPer1M: new(int64(12_000_000)), OutputMicrosPer1M: new(int64(36_000_000)), Flat: flat}}
		return m
	}
	c := makerCatalog()
	c.SetModels("alibaba", priced("qwen4", 2, 6), priced("qwen4-flat", 2, 6))
	c.SetModels("alibaba-cn", in("CNY", priced("qwen4", 1.7, 5), false), in("CNY", priced("qwen4-flat", 1.7, 5), true), in("CNY", priced("qwen4-home", 1.7, 5), false))
	c.SetModels("volcengine", in("CNY", priced("doubao-9", 0.44, 2.2), false), priced("doubao-8", 0.44, 2.2))
	c.SetModels("xai", in("EUR", Model{ID: "grok-9"}, false), in("EUR", Model{ID: "grok-8"}, true))
	c.SetModels("minimax", in("CNY", priced("minimax-9", 1, 2), false))
	c.SetModels("minimax-cn", in("CNY", priced("minimax-9", 1, 2), false))
	for _, tc := range []struct{ name, currency, want string }{
		{"qwen4", "CNY", "alibaba-cn qwen4"}, {"qwen4", "USD", "alibaba qwen4"}, {"qwen4", "EUR", "alibaba qwen4"},
		// The site in the name says who the maker is, not which of its prices counts.
		{"alibaba/qwen4", "CNY", "alibaba-cn qwen4"}, {"alibaba-cn/qwen4", "CNY", "alibaba-cn qwen4"}, {"alibaba-cn/qwen4", "USD", "alibaba qwen4"}, {"Alibaba/QWEN4", "EUR", "alibaba qwen4"},
		{"qwen4-flat", "CNY", "alibaba qwen4-flat"}, // the flat price is not the one of the peak hours
		{"qwen4-home", "CNY", "alibaba-cn qwen4-home"}, {"qwen4-home", "USD", ""},
		{"doubao-9", "CNY", "volcengine doubao-9"}, {"doubao-9", "USD", ""}, {"doubao-9", "EUR", ""},
		{"doubao-8", "CNY", ""}, {"doubao-8", "USD", ""}, // only converted
		{"gpt-5.5", "CNY", "openai gpt-5.5"},
		{"grok-9", "EUR", "xai grok-9"}, {"grok-9", "USD", ""}, {"grok-9", "CNY", ""}, {"grok-8", "EUR", ""}, // in EUR only
		{"minimax-9", "CNY", ""}, {"minimax-9", "USD", "minimax minimax-9"}, // two sites in one currency
	} {
		got := ""
		if p, ok := c.OfficialMatch(tc.name, tc.currency); ok {
			got = p.List.ID + " " + p.Model
		}
		if got != tc.want {
			t.Errorf("%s in %s: got %q, want %q", tc.name, tc.currency, got, tc.want)
		}
		if tc.want == "" && len(c.officialPrices(officialKey(tc.name), false)) == 0 {
			t.Errorf("%s in %s: no underlying entry", tc.name, tc.currency)
		}
	}
	if got := c.OtherPublishedCurrencies("minimax-9", "CNY"); len(got) != 0 {
		t.Errorf("an ambiguous match is not a currency mismatch: %q", got)
	}
	for name, want := range map[string]string{"doubao-9": "CNY", "doubao-8": "", "grok-9": "EUR", "grok-9-1017": "", "vip/grok-9": "", "grok-8": ""} {
		if got := strings.Join(c.OtherPublishedCurrencies(name, "USD"), ","); got != want {
			t.Errorf("%s: published currencies %q, want %q", name, got, want)
		}
	}
	// An account without the terms keeps the offers that it had before them.
	for name, want := range map[string]int{"grok-9": 0, "doubao-9": 1, "gpt-5.5": 1} {
		if got := c.OfficialPrices(name, ""); len(got) != want {
			t.Errorf("%s: %d offers without the terms, want %d", name, len(got), want)
		}
	}
}

// The example of the guide: a contract in HKD starts from the USD price of the global site.
func TestOfficialMatchOnTheBundledCatalog(t *testing.T) {
	c := NewEmbedded()
	for currency, want := range map[string]string{"CNY": "alibaba-cn CNY", "USD": "alibaba USD", "HKD": "alibaba USD"} {
		p, ok := c.OfficialMatch("qwen3.8-max", currency)
		card, _ := c.LookupCard(p.List.ID, p.Model)
		if q, converted := PublishedQuote(card, currency); !ok || converted || p.List.ID+" "+q.Currency != want {
			t.Errorf("in %s: %v %s %s", currency, ok, p.List.ID, q.Currency)
		}
	}
}

// Every alias is in use on one of these lists of the bundled catalog, for models of that maker only.
func TestMakerAliasesAreInUse(t *testing.T) {
	c := NewEmbedded()
	for _, m := range makers {
		for _, alias := range m.aliases {
			found := 0
			for _, reseller := range []string{"302ai", "aihubmix", "openrouter", "volcengine", "tencent-tokenhub"} {
				for id := range c.providers[reseller] {
					if prefix, _, ok := strings.Cut(id, "/"); !ok || prefix != alias {
						continue
					}
					for _, p := range c.OfficialPrices(id, "") {
						if found++; p.List.maker != m.name {
							t.Errorf("%s: %+v is not of %s", id, p, m.name)
						}
					}
				}
			}
			if found == 0 {
				t.Errorf("%s: no reseller uses %q", m.name, alias)
			}
		}
	}
}

func TestPriceListNames(t *testing.T) {
	c := makerCatalog()
	for _, tc := range []struct {
		list, model, name, site string
		official                bool
	}{
		{"openai", "gpt-5.5", "OpenAI", "", true},
		{"zhipuai", "glm-4.6", "Zhipu AI", SiteChina, true},
		{"zai", "glm-4.6", "Z.AI", SiteGlobal, true},
		{"alibaba-cn", "deepseek-v4", "Alibaba Cloud", SiteChina, false}, // sold there, made elsewhere
		{"azure", "gpt-5.6", "azure", "", false},
	} {
		got := c.PriceListFor(tc.list, tc.model)
		if got.ID != tc.list || got.Name != tc.name || got.Site != tc.site || got.Official != tc.official {
			t.Errorf("%s %s: got %+v", tc.list, tc.model, got)
		}
	}
}

// The rule holds for every name that the providers of the bundled catalog use.
func TestOfficialPricesOnTheBundledCatalog(t *testing.T) {
	c := NewEmbedded()
	offers, resellers := 0, map[string]bool{}
	for provider, models := range c.providers {
		for id := range models {
			prices := c.OfficialPrices(id, "")
			for _, p := range prices {
				if !p.List.Official || p.List.Name != prices[0].List.Name && p.List.maker != prices[0].List.maker {
					t.Fatalf("%s/%s: %+v is not the list of one maker", provider, id, prices)
				}
				if m, ok := c.providers[p.List.ID][p.Model]; !ok || m.Input == nil || m.Output == nil {
					t.Fatalf("%s/%s: %+v has no complete price", provider, id, p)
				}
				if tag := strings.ToLower(id); strings.Contains(tag, ":free") || strings.Contains(tag, ":thinking") {
					t.Fatalf("%s/%s got %+v", provider, id, p)
				}
			}
			if len(prices) > 0 {
				offers++
				resellers[provider] = true
			}
		}
	}
	// A maker that also serves the models of others must not price them as its own.
	families := map[string]string{"deepseek": "DeepSeek", "glm": "Zhipu AI", "qwen": "Alibaba Cloud", "kimi": "Moonshot AI", "minimax": "MiniMax",
		"gpt": "OpenAI", "claude": "Anthropic", "gemini": "Google", "grok": "xAI", "llama": "Meta", "mistral": "Mistral AI"}
	for key, at := range c.index.official {
		for family, want := range families {
			for _, i := range at {
				list := c.index.entries[i].ProviderID
				if got := c.PriceListFor(list, key).maker; strings.Contains(key, family) && got != want {
					t.Errorf("%s of the list %s passes for a model of %s", key, list, got)
				}
			}
		}
	}
	// A renamed list or a changed ID format would silently take the offers away.
	if offers < 3000 || len(resellers) < 150 {
		t.Errorf("only %d names of %d providers have an official price", offers, len(resellers))
	}
	for _, m := range makers {
		for _, l := range m.lists {
			if len(c.providers[l.id]) == 0 {
				t.Errorf("the bundled catalog has no list %q", l.id)
			}
		}
	}
}

func TestOfficialPricesJoinBedrockAndPDecimalNames(t *testing.T) {
	c := NewEmbedded()
	for name, wantMaker := range map[string]string{
		"minimax.minimax-m2.5":                         "MiniMax",
		"us-gov.openai.gpt-5.4":                        "OpenAI",
		"ca.anthropic.claude-sonnet-5-5":               "Anthropic",
		"accounts/fireworks/models/qwen3p8-max":        "Alibaba Cloud",
		"qwen3p8-max":                                  "Alibaba Cloud",
		"accounts/fireworks/models/qwen3p8-2p4t-a95b":  "Alibaba Cloud",
		"accounts/fireworks/models/glm-5p3":            "Zhipu AI",
		"accounts/fireworks/models/kimi-k3p1-pro":      "Moonshot AI",
		"accounts/fireworks/models/minimax-m3p1-flash": "MiniMax",
		"Google-Vertex/gemini-3.5-flash":               "Google",
	} {
		offers := c.OfficialPrices(name, "")
		if len(offers) == 0 {
			t.Errorf("%q: got no official offers, want %s", name, wantMaker)
			continue
		}
		if offers[0].List.maker != wantMaker {
			t.Errorf("%q: got maker %q (%+v), want %q", name, offers[0].List.maker, offers, wantMaker)
		}
	}

	// Automatic contract pricing (OfficialMatch) must stay strict for Bedrock dot
	// prefixes, Fireworks p-decimal IDs, and google-vertex reseller prefixes.
	for _, name := range []string{
		"minimax.minimax-m2.5",
		"us-gov.openai.gpt-5.4",
		"ca.anthropic.claude-sonnet-5-5",
		"qwen3p8-max",
		"accounts/fireworks/models/qwen3p8-max",
		"Google-Vertex/gemini-3.5-flash",
		"google-vertex/gemini-3.5-flash",
	} {
		if p, ok := c.OfficialMatch(name, "USD"); ok {
			t.Errorf("OfficialMatch(%q, USD) unexpectedly matched %+v", name, p)
		}
	}

	// Negative controls: p-decimal normalization must leave non-decimal 'p' intact,
	// and Bedrock deepseek.* preserves the "deepseek-" stem when not repeated.
	for in, want := range map[string]string{
		"fp8":                 "fp8",
		"1080p":               "1080p",
		"gpt-4p-mini":         "gpt-4p-mini",
		"1p2p3":               "1-2-3",
		"qwen3p8-max":         "qwen3-8-max",
		"deepseek.v3.2":       "deepseek-v3-2",
		"deepseek.r1-v1:0":    "deepseek-r1",
		"us.deepseek.r1-v1:0": "deepseek-r1",
	} {
		if got := officialKey(in); got != want {
			t.Errorf("officialKey(%q) = %q, want %q", in, got, want)
		}
	}
}
