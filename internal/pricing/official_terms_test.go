package pricing

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
)

func chargedPolicy(factor, rate int64, currency string) AccountBillingPolicy {
	return AccountBillingPolicy{CostFactorBPS: &factor, Official: &OfficialTerms{Currency: currency, RateMicros: rate}}
}

func tieredCatalog() *catalog.Catalog {
	c := officialCatalog()
	m := priced("gpt-long", 2.5, 15)
	m.Cache, m.CacheWrite = new(0.25), new(3.125)
	m.Tiers = []catalog.CostTier{{AboveTokens: 272_000, Input: new(5.0), Output: new(22.5), Cache: new(0.5), CacheWrite: new(6.25)}}
	c.SetModels("openai", priced("gpt-x", 3, 4), m)
	return c
}

func amounts(t *testing.T, got []*int64, want ...int64) {
	t.Helper()
	for i, p := range got {
		if p == nil {
			t.Errorf("amount %d: unknown, want %d", i, want[i])
		} else if *p != want[i] {
			t.Errorf("amount %d: got %d, want %d", i, *p, want[i])
		}
	}
}

// Every amount of the entry is official x multiplier x rate, in the currency of the account.
func TestAccountChargesTheOfficialPrice(t *testing.T) {
	got := Resolve(Request{Catalog: tieredCatalog(), Model: "openai/GPT-Long", Policy: chargedPolicy(9_000, 7_200_000, "CNY")})
	if got.Source != "official:openai" || got.FactoredSource != got.Source || got.BaseModel != "gpt-long" || got.Currency != "CNY" || got.Charged == nil || got.Charged.RateMicros != 7_200_000 {
		t.Fatalf("%+v", got)
	}
	amounts(t, []*int64{got.InputMicrodollarsPer1M, got.OutputMicrodollarsPer1M, got.CacheReadMicrodollarsPer1M, got.CacheWriteMicrodollarsPer1M},
		16_200_000, 97_200_000, 1_620_000, 20_250_000)
	if len(got.Tiers) != 1 || got.Tiers[0].AboveTokens != 272_000 {
		t.Fatalf("tiers %+v", got.Tiers)
	}
	tier := got.Tiers[0]
	amounts(t, []*int64{tier.InputMicrodollarsPer1M, tier.OutputMicrodollarsPer1M, tier.CacheReadMicrodollarsPer1M, tier.CacheWriteMicrodollarsPer1M},
		32_400_000, 145_800_000, 3_240_000, 40_500_000)
}

// The catalog keeps six decimals, and the terms start from what it keeps.
func TestAccountTermsStartFromTheSavedPrice(t *testing.T) {
	c := officialCatalog()
	c.SetModels("openai", priced("fine", 0.1234567, 1))
	got := Resolve(Request{Catalog: c, Model: "fine", Policy: chargedPolicy(10_000, 10_000_000, "CNY")})
	amounts(t, []*int64{got.Stated().InputMicrodollarsPer1M, got.InputMicrodollarsPer1M}, 123_457, 1_234_570)
}

func TestAccountTermsRoundOnceAndNeverToFree(t *testing.T) {
	c := officialCatalog()
	c.SetModels("openai", priced("odd", 0.000005, 0.000001), priced("huge", 9_000_000, 9_000_000))
	// 5 x 0.5 x 7 is 17.5; rounding after the multiplier would give 21.
	got := Resolve(Request{Catalog: c, Model: "odd", Policy: chargedPolicy(5_000, 7_000_000, "EUR")})
	amounts(t, []*int64{got.InputMicrodollarsPer1M, got.OutputMicrodollarsPer1M}, 18, 4)
	got = Resolve(Request{Catalog: c, Model: "odd", Policy: chargedPolicy(100, 1_000_000, "USD")})
	amounts(t, []*int64{got.InputMicrodollarsPer1M, got.OutputMicrodollarsPer1M}, 1, 1)
	if got = Resolve(Request{Catalog: c, Model: "huge", Policy: chargedPolicy(MaxCostFactorBPS, MaxOfficialRateMicros, "IDR")}); *got.InputMicrodollarsPer1M != math.MaxInt64 {
		t.Errorf("an amount wrapped: %d", *got.InputMicrodollarsPer1M)
	}
}

// An account may not get the discount of the maker, so the hour changes nothing and
// each amount is rounded once.
func TestAccountTermsIgnoreTheHour(t *testing.T) {
	odd := priced("odd", 0.000003, 0.000003)
	odd.Cache, odd.CacheWrite = new(0.000003), new(0.000003)
	odd.Tiers = []catalog.CostTier{{AboveTokens: 100, Input: new(0.000003), Output: new(0.000003), Cache: new(0.000003), CacheWrite: new(0.000003)}}
	odd.OffPeak = &catalog.OffPeakSchedule{InputBps: 5_000, OutputBps: 5_000, Peak: []catalog.PeakHours{{Days: []string{"mon"}, StartMinuteUTC: 60, EndMinuteUTC: 120}}}
	c, off := officialCatalog(), time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	c.SetModels("openai", odd)
	if direct := Resolve(Request{Catalog: c, CatalogID: "openai", Model: "odd"}); *direct.At(off).InputMicrodollarsPer1M >= *direct.InputMicrodollarsPer1M {
		t.Fatal("the test needs a model with a discount")
	}
	for _, tc := range []struct{ factor, rate, want int64 }{
		{5_000, 7_000_000, 11}, // 10.5
		{100, 1_000_000, 1},    // 0.03
	} {
		currency := "CNY"
		if tc.rate == 1_000_000 {
			currency = "USD"
		}
		got := Resolve(Request{Catalog: c, Model: "odd", Policy: chargedPolicy(tc.factor, tc.rate, currency)})
		for _, r := range []ResolvedRates{got, got.At(off)} {
			amounts(t, []*int64{r.InputMicrodollarsPer1M, r.OutputMicrodollarsPer1M, r.CacheReadMicrodollarsPer1M, r.CacheWriteMicrodollarsPer1M,
				r.Tiers[0].InputMicrodollarsPer1M, r.Tiers[0].OutputMicrodollarsPer1M, r.Tiers[0].CacheReadMicrodollarsPer1M, r.Tiers[0].CacheWriteMicrodollarsPer1M},
				tc.want, tc.want, tc.want, tc.want, tc.want, tc.want, tc.want, tc.want)
		}
	}
}

// A cache price that is a share of the input price is rounded once as well, from the
// price of the maker, and it is not free because it is small.
func TestAccountTermsRoundTheExplicitCachePriceOnce(t *testing.T) {
	c := officialCatalog()
	small := priced("small", 0.0001, 0.0001) // 100 millionths
	small.ExplicitCacheReadBps, small.CacheWrite1hBps = 1_000, 2_000
	share := priced("share", 0.000003, 0.000003)
	share.ExplicitCacheReadBps, share.CacheWrite1hBps = 5_000, 20_000
	share.Tiers = []catalog.CostTier{{AboveTokens: 100, Input: new(0.000005), Output: new(0.000005)}}
	exact := priced("exact", 0.000002, 0.000002)
	exact.ExplicitCacheRead = new(0.000003)
	exact.Tiers = []catalog.CostTier{{AboveTokens: 100, Input: new(0.000003), Output: new(0.000003)}}
	c.SetModels("openai", small, share, exact)
	for _, tc := range []struct {
		model        string
		factor, rate int64
		want         []int64 // read and one-hour write, then the same of the long context
	}{
		{"small", 100, 1_000_000, []int64{1, 1}},             // 0.1 and 0.2
		{"share", 5_000, 7_000_000, []int64{5, 21, 9, 35}},   // 5.25 and 21, 8.75 and 35; after a first rounding 6 and 22
		{"exact", 5_000, 7_000_000, []int64{11, -1, 16, -1}}, // 10.5, and 15.75 in the same ratio as the input
		{"share", 10_000, 1_000_000, []int64{2, 6, 3, 10}},   // 1.5 and 2.5
	} {
		currency := "CNY"
		if tc.rate == 1_000_000 {
			currency = "USD"
		}
		got := Resolve(Request{Catalog: c, Model: tc.model, Policy: chargedPolicy(tc.factor, tc.rate, currency)}).WithExplicitCache(true, true)
		all := []*int64{got.CacheReadMicrodollarsPer1M, got.CacheWriteMicrodollarsPer1M}
		for _, tier := range got.Tiers {
			all = append(all, tier.CacheReadMicrodollarsPer1M, tier.CacheWriteMicrodollarsPer1M)
		}
		for i, p := range all {
			if p == nil && tc.want[i] != -1 || p != nil && *p != tc.want[i] {
				t.Errorf("%s times %d at %d: amount %d is %v, want %d", tc.model, tc.factor, tc.rate, i, show(p), tc.want[i])
			}
		}
	}
}

// The settlement of an account without the terms is that of the releases before them:
// a small price may round to zero there, and no share is taken of a raised one. With
// the terms each amount is the maker's price for the same request times the contract.
// The first case costs 100 x 5 = 500 at the maker, the second more than an int64 holds.
func TestOnlyAccountTermsKeepASmallPrice(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		long, explicit, factor      int64
		atMaker, plain, withTheRule int64
	}{
		{"a long context", 5, 100, 4_000, 500, 40, 200},
		{"a long context at the limit", math.MaxInt64, 6, 4_999, math.MaxInt64, 3, math.MaxInt64},
		{"a small cache price", 1, 1, 4_000, 1, 0, 1},
	} {
		one := int64(1)
		rates := ResolvedRates{Source: "official:openai", Currency: "USD", InputMicrodollarsPer1M: &one, OutputMicrodollarsPer1M: &one,
			ExplicitCacheReadMicrodollarsPer1M: &tc.explicit, Tiers: []PriceTier{{AboveTokens: 100, InputMicrodollarsPer1M: &tc.long, OutputMicrodollarsPer1M: &one}}}
		settle := func(p AccountBillingPolicy) int64 {
			r := rates
			if p.Official != nil {
				r.Charged = &OfficialCharge{OfficialTerms: *p.Official, From: "USD"}
			}
			cost, _, pending := ComputeMicrodollars(Request{Policy: p}.adjust(r).WithExplicitCache(true, false),
				Usage{"input_tokens": 0, "output_tokens": 0, "cache_read_tokens": 1_000_000})
			if pending {
				t.Fatalf("%s: no settlement", tc.name)
			}
			return *cost
		}
		for _, c := range []struct {
			account string
			policy  AccountBillingPolicy
			want    int64
		}{
			{"without a factor", AccountBillingPolicy{}, tc.atMaker},
			{"with a factor", AccountBillingPolicy{CostFactorBPS: &tc.factor}, tc.plain},
			{"with official pricing", chargedPolicy(tc.factor, 1_000_000, "USD"), tc.withTheRule},
		} {
			if got := settle(c.policy); got != c.want {
				t.Errorf("%s, an account %s: settled %d, want %d", tc.name, c.account, got, c.want)
			}
		}
	}
}

func show(p *int64) any {
	if p == nil {
		return "unknown"
	}
	return *p
}

// A price marked flat is the one outside peak hours. No contract currency takes it.
func TestAccountTermsNeverTakeAFlatPrice(t *testing.T) {
	c := officialCatalog()
	flat := func(id string, currencies ...string) catalog.Model {
		m := catalog.Model{ID: id, Prices: map[string]catalog.CardCurrencyPrice{}}
		for _, cur := range currencies {
			m.Prices[cur] = catalog.CardCurrencyPrice{Currency: cur, InputMicrosPer1M: new(int64(1_000_000)), OutputMicrosPer1M: new(int64(2_000_000)), Flat: true}
		}
		return m
	}
	both := priced("flat-cny", 3, 4)
	both.Prices = flat("", "CNY").Prices
	c.SetModels("openai", flat("flat-usd", "USD"), flat("flat-all", "USD", "CNY", "EUR"), both)
	if card, _ := c.LookupCard("openai", "flat-usd"); !card.Prices["USD"].Flat || !card.Prices["USD"].Complete() {
		t.Fatalf("the test needs a flat price: %+v", card.Prices)
	}
	for _, tc := range []struct {
		currency string
		rate     int64
	}{{"USD", 1_000_000}, {"CNY", 7_200_000}, {"EUR", 900_000}} {
		for _, model := range []string{"flat-usd", "flat-all"} {
			for _, link := range []*OfficialLink{nil, {List: "openai", Model: model}} {
				if got := Resolve(Request{Catalog: c, Model: model, Official: link, Policy: chargedPolicy(9_000, tc.rate, tc.currency)}); got.Source != SourceUnknown || got.InputMicrodollarsPer1M != nil {
					t.Errorf("%s in %s, chosen %v: %+v", model, tc.currency, link != nil, got)
				}
			}
		}
	}
	// The price in USD of the peak hours still counts.
	if got := Resolve(Request{Catalog: c, Model: "flat-cny", Policy: chargedPolicy(10_000, 7_000_000, "CNY")}); got.InputMicrodollarsPer1M == nil || *got.InputMicrodollarsPer1M != 21_000_000 {
		t.Errorf("beside a flat price: %+v", got)
	}
}

func yuanCatalog() *catalog.Catalog {
	in := func(id string, usd float64, cny int64) catalog.Model {
		m := priced(id, usd, usd)
		m.Cache, m.CacheWrite = new(usd), new(usd)
		n := func(v int64) *int64 { return &v }
		m.Prices = map[string]catalog.CardCurrencyPrice{"CNY": {Currency: "CNY", InputMicrosPer1M: n(cny), OutputMicrosPer1M: n(4 * cny), CacheReadMicrosPer1M: n(cny / 10), CacheWriteMicrosPer1M: n(2 * cny),
			Tiers: []catalog.CardPriceTier{{AboveTokens: 1_000, InputMicrodollarsPer1M: n(3 * cny), OutputMicrodollarsPer1M: n(5 * cny), CacheReadMicrodollarsPer1M: n(cny / 5), CacheWriteMicrodollarsPer1M: n(6 * cny)}}}}
		return m
	}
	c := officialCatalog()
	c.SetModels("volcengine", in("doubao-9", 0.28, 2_000_000), priced("doubao-8", 0.28, 1.1))
	euro := catalog.Model{ID: "gpt-eu", Prices: map[string]catalog.CardCurrencyPrice{"EUR": {Currency: "EUR", InputMicrosPer1M: new(int64(12_000_000)), OutputMicrosPer1M: new(int64(20_000_000))}}}
	c.SetModels("openai", in("gpt-both", 1, 9_000_000), priced("gpt-x", 3, 4), euro)
	return c
}

// A maker that publishes in the currency of the account gives that price: the rate of
// the contract plays no part, in no tier and for no cache.
func TestAccountChargesThePublishedPriceInItsCurrency(t *testing.T) {
	c := yuanCatalog()
	for _, rate := range []int64{7_200_000, 1, 9_000_000_000} {
		got := Resolve(Request{Catalog: c, Model: "doubao-9", Policy: chargedPolicy(9_000, rate, "CNY")})
		if got.Source != "official:volcengine" || got.Currency != "CNY" || got.Charged == nil || got.Charged.From != "CNY" || got.Charged.Converted || len(got.Tiers) != 1 {
			t.Fatalf("%+v", got)
		}
		tier := got.Tiers[0]
		amounts(t, []*int64{got.InputMicrodollarsPer1M, got.OutputMicrodollarsPer1M, got.CacheReadMicrodollarsPer1M, got.CacheWriteMicrodollarsPer1M,
			tier.InputMicrodollarsPer1M, tier.OutputMicrodollarsPer1M, tier.CacheReadMicrodollarsPer1M, tier.CacheWriteMicrodollarsPer1M},
			1_800_000, 7_200_000, 180_000, 3_600_000, 5_400_000, 9_000_000, 360_000, 10_800_000)
	}
	for name, tc := range map[string]struct {
		model, currency string
		link            *OfficialLink
		from            string
		input           int64
		converted       bool
	}{
		"both published, in CNY":      {"gpt-both", "CNY", nil, "CNY", 8_100_000, false},
		"both published, in USD":      {"gpt-both", "USD", nil, "USD", 900_000, false},
		"published in USD":            {"gpt-x", "CNY", nil, "USD", 19_440_000, false},
		"chosen, published in CNY":    {"any", "CNY", &OfficialLink{List: "volcengine", Model: "doubao-9"}, "CNY", 1_800_000, false},
		"chosen, converted to USD":    {"any", "CNY", &OfficialLink{List: "volcengine", Model: "doubao-8"}, "USD", 1_814_400, true},
		"converted, and nobody chose": {"doubao-8", "CNY", nil, "", 0, false},
		"in CNY only, charged in USD": {"doubao-9", "USD", nil, "", 0, false},
		"in CNY only, charged in EUR": {"doubao-9", "EUR", nil, "", 0, false},
		"in EUR only, charged in EUR": {"gpt-eu", "EUR", nil, "EUR", 10_800_000, false},
		"in EUR only, charged in USD": {"gpt-eu", "USD", nil, "", 0, false},
	} {
		rate := int64(7_200_000)
		if tc.currency == "USD" {
			rate = 1_000_000
		}
		got := Resolve(Request{Catalog: c, Model: tc.model, Official: tc.link, Policy: chargedPolicy(9_000, rate, tc.currency)})
		if tc.from == "" {
			if got.Source != SourceUnknown || got.InputMicrodollarsPer1M != nil {
				t.Errorf("%s: %+v", name, got)
			}
			continue
		}
		if got.Charged == nil || got.Charged.From != tc.from || got.Charged.Converted != tc.converted || got.Currency != tc.currency || *got.InputMicrodollarsPer1M != tc.input {
			t.Errorf("%s: %+v, charged %+v", name, got, got.Charged)
		}
	}
}

// The catalog in the build has prices in CNY for the makers in China. An account that
// charges in CNY takes each of them, whatever its rate is, and one that charges in USD
// takes none. A maker that publishes only in USD is still converted.
func TestAccountTermsWithTheCatalogOfTheBuild(t *testing.T) {
	c := catalog.NewEmbedded()
	published, matched, converted := 0, 0, 0
	for _, card := range c.ListCards("") {
		if !c.PriceListFor(card.ProviderID, card.ID).Official {
			continue
		}
		cny := card.Prices["CNY"]
		if !cny.Complete() || cny.Flat {
			if got := Resolve(Request{Catalog: c, Model: card.ID, Policy: chargedPolicy(9_000, 7_200_000, "CNY")}); got.Charged != nil && got.Charged.From == "USD" {
				converted++
				if want := (*got.Stated().InputMicrodollarsPer1M*648 + 50) / 100; got.Currency != "CNY" || max(want, min(1, *got.Stated().InputMicrodollarsPer1M)) != *got.InputMicrodollarsPer1M {
					t.Errorf("%s/%s from USD: %d, want %d", card.ProviderID, card.ID, *got.InputMicrodollarsPer1M, want)
				}
			}
			continue
		}
		published++
		links := []*OfficialLink{{List: card.ProviderID, Model: card.ID}}
		if m, ok := c.OfficialMatch(card.ID, "CNY"); ok && m.List.ID == card.ProviderID && m.Model == card.ID {
			matched++
			links = append(links, nil)
		}
		for _, link := range links {
			for _, rate := range []int64{7_200_000, 1} {
				got := Resolve(Request{Catalog: c, Model: card.ID, Official: link, Policy: chargedPolicy(9_000, rate, "CNY")})
				if got.Charged == nil || got.Charged.From != "CNY" || got.Charged.Converted || got.Currency != "CNY" ||
					*got.InputMicrodollarsPer1M != (*cny.InputMicrosPer1M*9+5)/10 || *got.OutputMicrodollarsPer1M != (*cny.OutputMicrosPer1M*9+5)/10 {
					t.Errorf("%s/%s at %d, chosen %v: %+v", card.ProviderID, card.ID, rate, link != nil, got)
				}
			}
		}
		if got := Resolve(Request{Catalog: c, Model: card.ID, Policy: chargedPolicy(9_000, 1_000_000, "USD")}); got.Charged != nil && got.Charged.From != "USD" {
			t.Errorf("%s/%s in USD: %+v", card.ProviderID, card.ID, got)
		}
	}
	if published == 0 || matched == 0 || converted == 0 {
		t.Fatalf("compared %d prices in CNY, %d of them matched, and %d in USD", published, matched, converted)
	}
}

// A model without an official price costs the same with the terms and without them.
func TestAccountTermsLeaveAnUnmatchedModelAlone(t *testing.T) {
	c := officialCatalog()
	c.SetModels("reseller", priced("house-model", 5, 6), priced("vip/gpt-x", 7, 8))
	for _, currency := range []string{"", "CNY"} {
		for name, req := range map[string]Request{
			"the provider's list": {Model: "listed-model", CatalogID: "reseller", Listed: listOf("listed-model", quote("CNY", 5_000_000, 6_000_000), time.Now())},
			"the public catalog":  {Model: "house-model", CatalogID: "reseller"}, "another price of a reseller": {Model: "vip/gpt-x", CatalogID: "reseller"},
			"another model": {Model: "ep-1", BaseModel: "house-model", CatalogID: "reseller"}, "no price": {Model: "nobody-knows", CatalogID: "reseller"},
		} {
			for _, factor := range []int64{9_000, 10_000} {
				req.Catalog = c
				req.Policy = AccountBillingPolicy{CostFactorBPS: &factor, PreferredCurrency: currency}
				off := Resolve(req)
				req.Policy.Official = &OfficialTerms{Currency: "CNY", RateMicros: 7_200_000}
				on := Resolve(req)
				on.stated, on.by = nil, share{} // where the amounts come from, not what they are
				if !reflect.DeepEqual(on, off) || name != "no price" && (on.Source == SourceUnknown || factor != 10_000 && on.Source != SourceRateCard) {
					t.Errorf("%s at %d: with the terms %+v, without %+v", name, factor, on, off)
				}
			}
		}
	}
}

func TestAccountTermsOrder(t *testing.T) {
	cat := officialCatalog()
	cat.SetModels("zhipuai", priced("glm-9", 0.5, 1))
	policy := chargedPolicy(10_000, 7_000_000, "CNY")
	own := &RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1)), OutputMicrodollarsPer1M: new(int64(2))}
	listed := func(id string) func(string) *ListedPrice {
		return listOf(id, quote("USD", 5_000_000, 6_000_000), time.Now())
	}
	for name, tc := range map[string]struct {
		req      Request
		source   PriceSource
		currency string
		input    int64
	}{
		"a price typed for the route wins":       {Request{Model: "gpt-x", Own: own}, SourceRateCard, "USD", 1},
		"a chosen entry corrects the match":      {Request{Model: "gpt-x", Official: &OfficialLink{List: "openai", Model: "gpt-mini"}}, "official:openai", "CNY", 7_000_000},
		"a chosen entry of a list in CNY":        {Request{Model: "glm-9", Official: &OfficialLink{List: "zhipuai", Model: "glm-9"}}, "official:zhipuai", "CNY", 3_500_000},
		"the match is before the provider's":     {Request{Model: "gpt-x", Listed: listed("gpt-x"), CatalogID: "reseller"}, "official:openai", "CNY", 21_000_000},
		"an accepted model can match":            {Request{Model: "ep-1", BaseModel: "gpt-mini"}, "official:openai", "CNY", 7_000_000},
		"without a match the provider's applies": {Request{Model: "house-model", Listed: listed("house-model")}, SourceProvider, "USD", 5_000_000},
		"nothing matches":                        {Request{Model: "house-model"}, SourceUnknown, "", 0},
		"a dated version is not certain":         {Request{Model: "gpt-x-1017"}, SourceUnknown, "", 0},
		"a version of a cloud is not certain":    {Request{Model: "gpt-x-v2:0"}, SourceUnknown, "", 0},
		"another prefix is not certain":          {Request{Model: "vip/gpt-x"}, SourceUnknown, "", 0},
		"a list in CNY is not certain":           {Request{Model: "glm-9"}, SourceUnknown, "", 0},
		"another effort is another model":        {Request{Model: "gpt-x-high"}, SourceUnknown, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Catalog, tc.req.Policy = cat, policy
			tc.req.Policy.CostFactorBPS = new(int64(10_000))
			got := Resolve(tc.req)
			if got.Source != tc.source || got.Currency != tc.currency || tc.input == 0 && got.InputMicrodollarsPer1M != nil || tc.input != 0 && *got.InputMicrodollarsPer1M != tc.input {
				t.Fatalf("%+v", got)
			}
		})
	}
	plan := policy
	plan.Mode = BillingSubscriptionQuota
	if got := Resolve(Request{Catalog: cat, Model: "gpt-x", Policy: plan}); *got.InputMicrodollarsPer1M != 0 {
		t.Errorf("a plan costs nothing per request: %+v", got)
	}
	if got := Resolve(Request{Model: "gpt-x", Policy: policy}); got.Source != SourceUnknown {
		t.Errorf("priced without a catalog: %+v", got)
	}
}

// With the terms, an amount that nobody knows stays unknown after the multiplier, the
// rate and the floor: neither zero nor a positive one, and no other price takes its place.
// A request that needs it has no known cost, and any other request is charged as before.
func TestAccountTermsKeepAnUnknownAmountUnknown(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	type quote = catalog.CardCurrencyPrice
	price := func(change func(*quote), policy AccountBillingPolicy, marked bool) (official, other ResolvedRates) {
		q := quote{Currency: "USD", InputMicrosPer1M: n(3_000_000), OutputMicrosPer1M: n(4_000_000), CacheReadMicrosPer1M: n(300_000), CacheWriteMicrosPer1M: n(3_750_000),
			ExplicitCacheReadMicrosPer1M: n(150_000), CacheWrite1hMicrosPer1M: n(6_000_000)}
		change(&q)
		c := officialCatalog()
		c.SetModels("openai", catalog.Model{ID: "gpt-odd", Prices: map[string]quote{"USD": q}})
		c.SetModels("reseller", catalog.Model{ID: "house-odd", Prices: map[string]quote{"USD": q}})
		official = Resolve(Request{Catalog: c, Model: "gpt-odd", Policy: policy})
		other = Resolve(Request{Catalog: c, CatalogID: "reseller", Model: "house-odd", Policy: policy})
		if _, _, pending := ComputeMicrodollars(official, Usage{"input_tokens": 1, "output_tokens": 1}); !pending && (official.Charged == nil || other.Charged != nil) {
			t.Fatalf("the first is an official price and the second is not: %+v, %+v", official, other)
		}
		return official.WithExplicitCache(marked, marked), other.WithExplicitCache(marked, marked)
	}
	plain := Usage{"input_tokens": 1_000_000, "output_tokens": 1_000_000}
	reads, writes := Usage{"input_tokens": 0, "output_tokens": 0, "cache_read_tokens": 1_000_000}, Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 1_000_000}
	for name, tc := range map[string]struct {
		set    func(*quote, *int64)
		marked bool
		needs  Usage
		others map[bool][]Usage // by whether the request asks for an explicit cache
	}{
		"cache read":          {func(q *quote, v *int64) { q.CacheReadMicrosPer1M = v }, false, reads, map[bool][]Usage{false: {plain, writes}, true: {plain, reads, writes}}},
		"cache write":         {func(q *quote, v *int64) { q.CacheWriteMicrosPer1M = v }, false, writes, map[bool][]Usage{false: {plain, reads}, true: {plain, reads, writes}}},
		"explicit cache read": {func(q *quote, v *int64) { q.ExplicitCacheReadMicrosPer1M = v }, true, reads, map[bool][]Usage{false: {plain, reads, writes}, true: {plain, writes}}},
		"one-hour write":      {func(q *quote, v *int64) { q.CacheWrite1hMicrosPer1M = v }, true, writes, map[bool][]Usage{false: {plain, reads, writes}, true: {plain, reads}}},
	} {
		for account, policy := range map[string]AccountBillingPolicy{"in USD": chargedPolicy(10_000, 1_000_000, "USD"), "in CNY": chargedPolicy(9_000, 7_200_000, "CNY"), "with a tiny factor": chargedPolicy(1, 1_000_000, "USD")} {
			for state, amount := range map[string]*int64{"negative": n(-1), "missing": nil} {
				if amount == nil && tc.marked {
					continue // without a price of its own, the ordinary one applies to it
				}
				change := func(q *quote) { tc.set(q, amount) }
				check := func(kind string, needs ResolvedRates, others map[bool][2]ResolvedRates) {
					if cost, _, pending := ComputeMicrodollars(needs, tc.needs); !pending || cost != nil {
						t.Errorf("%s, %s, a %s %s: charged %v", kind, account, state, name, show(cost))
					}
					for marked, usages := range tc.others {
						for _, u := range usages {
							want, _, _ := ComputeMicrodollars(others[marked][1], u)
							if cost, _, pending := ComputeMicrodollars(others[marked][0], u); pending || cost == nil || want == nil || *cost != *want || *cost == 0 {
								t.Errorf("%s, %s, a %s %s, not needed by %v (explicit %v): %v, want %v", kind, account, state, name, u, marked, show(cost), show(want))
							}
						}
					}
				}
				official, other := map[bool][2]ResolvedRates{}, map[bool][2]ResolvedRates{}
				for _, marked := range []bool{false, true} {
					a, b := price(change, policy, marked)
					fullA, fullB := price(func(*quote) {}, policy, marked)
					official[marked], other[marked] = [2]ResolvedRates{a, fullA}, [2]ResolvedRates{b, fullB}
				}
				check("an official price", official[tc.marked][0], official)
				check("another price", other[tc.marked][0], other)
			}
			for base, change := range map[string]func(*quote){"input": func(q *quote) { q.InputMicrosPer1M = n(-1) }, "output": func(q *quote) { q.OutputMicrosPer1M = n(-1) }} {
				official, other := price(change, policy, false)
				for _, got := range []ResolvedRates{official, other} {
					if got.Source != SourceUnknown || got.InputMicrodollarsPer1M != nil {
						t.Errorf("%s, a negative %s: %+v", account, base, got)
					}
				}
			}
		}
	}
}

// An account without the terms runs the arithmetic of the releases before them. There a
// price with an amount below zero has no cost, for the official price of a route too.
func TestANegativeAmountHasNoCostWithoutTheTerms(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	type quote = catalog.CardCurrencyPrice
	for name, change := range map[string]func(*quote){
		"nothing": func(*quote) {}, "input": func(q *quote) { q.InputMicrosPer1M = n(-1) }, "output": func(q *quote) { q.OutputMicrosPer1M = n(-1) },
		"cache read": func(q *quote) { q.CacheReadMicrosPer1M = n(-1) }, "cache write": func(q *quote) { q.CacheWriteMicrosPer1M = n(-1) },
		"explicit cache read": func(q *quote) { q.ExplicitCacheReadMicrosPer1M = n(-1) }, "one-hour write": func(q *quote) { q.CacheWrite1hMicrosPer1M = n(-1) },
	} {
		q := quote{Currency: "USD", InputMicrosPer1M: n(3_000_000), OutputMicrosPer1M: n(4_000_000), CacheReadMicrosPer1M: n(300_000), CacheWriteMicrosPer1M: n(3_750_000)}
		change(&q)
		c := officialCatalog()
		c.SetModels("openai", catalog.Model{ID: "gpt-odd", Prices: map[string]quote{"USD": q}})
		for _, link := range []*OfficialLink{nil, {List: "openai", Model: "gpt-odd"}} {
			rates := Resolve(Request{Catalog: c, CatalogID: "openai", Model: "gpt-odd", Official: link}).WithExplicitCache(true, true)
			cost, _, pending := ComputeMicrodollars(rates, Usage{"input_tokens": 0, "output_tokens": 0, "cache_read_tokens": 1_000_000, "cache_write_tokens": 1_000_000})
			if known := name == "nothing"; pending == known || (cost != nil) != known {
				t.Errorf("a negative %s, chosen %v: pending %v, cost %s", name, link != nil, pending, show(cost))
			}
		}
	}
}

// Terms that a store holds incomplete give no price: not 1, not zero, not USD.
func TestIncompleteAccountTermsGiveNoPrice(t *testing.T) {
	missing := chargedPolicy(10_000, 7_000_000, "CNY")
	missing.CostFactorBPS = nil
	for name, policy := range map[string]AccountBillingPolicy{
		"no multiplier": missing, "a multiplier of zero": chargedPolicy(0, 7_000_000, "CNY"), "no rate": chargedPolicy(10_000, 0, "CNY"),
		"no currency": chargedPolicy(10_000, 7_000_000, ""), "a rate for USD": chargedPolicy(10_000, 7_000_000, "USD"),
		"a negative rate": chargedPolicy(10_000, -1, "CNY"), "a rate out of range": chargedPolicy(10_000, MaxOfficialRateMicros+1, "CNY"),
	} {
		if got := Resolve(Request{Catalog: officialCatalog(), Model: "gpt-x", Policy: policy}); got.Source != SourceUnknown || got.InputMicrodollarsPer1M != nil {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := Resolve(Request{Catalog: officialCatalog(), Model: "gpt-x", Policy: chargedPolicy(10_000, 1_000_000, "USD")}); *got.InputMicrodollarsPer1M != 3_000_000 {
		t.Errorf("in USD: %+v", got)
	}
}

// The contract applies before projecting either lifetime. The aggregate is
// counted once and a marker cannot stand in for a missing provider receipt.
func TestAccountTermsCacheWriteLifetimes(t *testing.T) {
	r := Resolve(Request{Catalog: catalog.NewEmbedded(), Model: "claude-sonnet-4-6", Policy: chargedPolicy(9_000, 7_200_000, "CNY")})
	if r.Source != "official:anthropic" || r.Currency != "CNY" {
		t.Fatalf("expected a Sonnet contract price, got %+v", r)
	}
	for _, marked := range []bool{false, true} {
		got := r.WithExplicitCache(marked, marked)
		amounts(t, []*int64{got.ForWriteHold().CacheWriteMicrodollarsPer1M}, 38_880_000)
		u := Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 100_000}
		if c, _, pending := ComputeMicrodollars(got, u); c != nil || !pending {
			t.Errorf("marked %v: missing durations cost %v", marked, show(c))
		}
		u[Write5m], u[Write1h] = 75_000, 25_000
		c, dims, pending := ComputeMicrodollars(got, u)
		if pending || c == nil || *c != 2_794_500 || len(dims) != 3 || dims[2].CacheWrite == nil {
			t.Errorf("marked %v: cost %v, want 2794500, dims %+v", marked, show(c), dims)
		} else {
			w := dims[2].CacheWrite
			if w.RateCurrency != "CNY" || w.FiveMinuteTokens != 75_000 || w.OneHourTokens != 25_000 {
				t.Errorf("marked %v: wrong breakdown %+v", marked, w)
			}
			amounts(t, []*int64{w.FiveMinuteRate, w.OneHourRate}, 24_300_000, 38_880_000)
		}
		for _, field := range []string{InvalidCacheRead, InvalidCacheWrite} {
			u[field] = 1
			if c, _, pending := ComputeMicrodollars(got, u); c != nil || !pending {
				t.Errorf("marked %v: damaged receipt %s settled at %v", marked, field, show(c))
			}
			delete(u, field)
		}
	}
}

// An unmatched model can inherit the catalog's discount. The hourly price
// may first be needed at settlement, after the clock discount was applied.
func TestAccountTermsKeepFallbackWriteDiscount(t *testing.T) {
	base := CatalogReferenceRates(catalog.NewEmbedded(), "anthropic", "claude-sonnet-4-6")
	base.OffPeak = &catalog.OffPeakSchedule{InputBps: 5_000, OutputBps: 5_000, Peak: []catalog.PeakHours{{Days: []string{"mon"}, EndMinuteUTC: 60}}}
	rates := chargedPolicy(9_000, 7_200_000, "CNY").charge(base)
	off := time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	for _, marked := range []bool{false, true} {
		five, hour := rates.WithExplicitCache(marked, marked).At(off).writePrices()
		amounts(t, []*int64{five.CacheWriteMicrodollarsPer1M, hour.CacheWriteMicrodollarsPer1M}, 1_687_500, 2_700_000)
	}
}
