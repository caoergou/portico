package pricing

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/catalog"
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
	c.SetModels("openai", in("gpt-both", 1, 9_000_000), priced("gpt-x", 3, 4))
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
			req.Catalog = c
			req.Policy = AccountBillingPolicy{CostFactorBPS: new(int64(9_000)), PreferredCurrency: currency}
			off := Resolve(req)
			req.Policy.Official = &OfficialTerms{Currency: "CNY", RateMicros: 7_200_000}
			if on := Resolve(req); !reflect.DeepEqual(on, off) || name != "no price" && on.Source != SourceRateCard {
				t.Errorf("%s: with the terms %+v, without %+v", name, on, off)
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
