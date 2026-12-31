package pricing

import (
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
)

func quote(currency string, in, out int64) catalog.CardCurrencyPrice {
	return catalog.CardCurrencyPrice{Currency: currency, InputMicrosPer1M: &in, OutputMicrosPer1M: &out}
}

func priced(id string, in, out float64) catalog.Model {
	return catalog.Model{ID: id, ModelPrice: catalog.ModelPrice{Input: &in, Output: &out}}
}

func listOf(model string, q catalog.CardCurrencyPrice, at time.Time) func(string) *ListedPrice {
	return func(m string) *ListedPrice {
		if m != model {
			return nil
		}
		return &ListedPrice{CardCurrencyPrice: q, ReadAt: at}
	}
}

func TestResolveOrder(t *testing.T) {
	in, out := 3.0, 4.0
	cat := catalog.New()
	cat.SetModels("p", priced("m", in, out), priced("base", in, out), catalog.Model{ID: "bare"})
	at := time.Date(2026, 12, 24, 1, 2, 3, 0, time.UTC)
	own := &RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1)), OutputMicrodollarsPer1M: new(int64(2))}
	partial := &RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1))}
	listed := listOf("m", quote("USD", 5_000_000, 6_000_000), at)
	for name, tc := range map[string]struct {
		req    Request
		source PriceSource
		input  int64
	}{
		"own price first":                    {Request{Own: own, Model: "m", Listed: listed, BaseModel: "base"}, SourceRateCard, 1},
		"an incomplete own price is unknown": {Request{Own: partial, Model: "m", Listed: listed, BaseModel: "base"}, SourceUnknown, 0},
		"then the provider's list":           {Request{Model: "m", Listed: listed, BaseModel: "base"}, SourceProvider, 5_000_000},
		"then the public catalog":            {Request{Model: "m", BaseModel: "base"}, SourceCatalog, 3_000_000},
		"then the accepted model":            {Request{Model: "m-0902", BaseModel: "base"}, SourceBaseModel, 3_000_000},
		"the accepted model's listed price":  {Request{Model: "m-0902", BaseModel: "m", Listed: listed}, SourceBaseModel, 5_000_000},
		"then unknown":                       {Request{Model: "m-0902"}, SourceUnknown, 0},
		"accepted model without a price":     {Request{Model: "m-0902", BaseModel: "bare"}, SourceUnknown, 0},
		"list with half a price":             {Request{Model: "m", Listed: listOf("m", catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: new(int64(9))}, at)}, SourceCatalog, 3_000_000},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Catalog, tc.req.CatalogID = cat, "p"
			got := Resolve(tc.req)
			if got.Source != tc.source || tc.input != 0 && *got.InputMicrodollarsPer1M != tc.input || tc.input == 0 && got.InputMicrodollarsPer1M != nil {
				t.Fatalf("%+v", got)
			}
			if (got.Source == SourceProvider) != (got.ReadAt != nil) || got.ReadAt != nil && !got.ReadAt.Equal(at) {
				t.Fatalf("date of the list: %v", got.ReadAt)
			}
			if (got.Source == SourceBaseModel) != (got.BaseModel != "") {
				t.Fatalf("accepted model: %q", got.BaseModel)
			}
		})
	}
	plan := Resolve(Request{Own: own, Model: "m", Listed: listed, Policy: AccountBillingPolicy{Mode: BillingSubscriptionQuota}})
	if *plan.InputMicrodollarsPer1M != 0 || !plan.Source.known() {
		t.Fatalf("a plan costs nothing per request: %+v", plan)
	}
}

// USD is the currency unless the account asks for another one that has a price.
func TestResolveCurrency(t *testing.T) {
	cat := catalog.NewEmbedded()
	const beijing, both, usdOnly = "alibaba-cn", "deepseek-v4.1-flash", "glm-5.2"
	listed := listOf(both, quote("USD", 5_000_000, 6_000_000), time.Now())
	cny := AccountBillingPolicy{PreferredCurrency: "CNY"}
	for name, tc := range map[string]struct {
		req      Request
		source   PriceSource
		currency string
		input    int64
	}{
		"USD without a choice":                 {Request{Model: both}, SourceCatalog, "USD", 297_540},
		"the account's currency":               {Request{Model: both, Policy: cny}, SourceCatalog, "CNY", 2_000_000},
		"USD when the choice has no price":     {Request{Model: usdOnly, Policy: cny}, SourceCatalog, "USD", 1_100_000},
		"provider list":                        {Request{Model: both, Listed: listed}, SourceProvider, "USD", 5_000_000},
		"provider list in a currency not used": {Request{Model: both, Listed: listed, Policy: cny}, SourceCatalog, "CNY", 2_000_000},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Catalog, tc.req.CatalogID = cat, beijing
			if got := Resolve(tc.req); got.Source != tc.source || got.Currency != tc.currency || *got.InputMicrodollarsPer1M != tc.input {
				t.Fatalf("%s %s %d", got.Source, got.Currency, *got.InputMicrodollarsPer1M)
			}
		})
	}
}

// A provider's list can leave out cache prices. The catalog adds them only while
// it describes the same price.
func TestListedPriceTakesCachePricesOnlyFromTheSamePrice(t *testing.T) {
	const model = "qwen3.8-max-0902"
	resolve := func(in int64) ResolvedRates {
		return Resolve(Request{Catalog: catalog.NewEmbedded(), CatalogID: "alibaba", Model: model, Listed: listOf(model, quote("USD", in, 6_000_000), time.Now())})
	}
	usage := Usage{"input_tokens": 1_000, "cache_read_tokens": 100_000, "output_tokens": 1_000}
	same := resolve(2_000_000)
	micro, _, pending := ComputeMicrodollars(same, usage)
	if same.Source != SourceProvider || pending || micro == nil || *micro != 2_000+25_000+6_000 {
		t.Fatalf("same price: %v %t %+v", micro, pending, same)
	}
	if hit := same.WithExplicitCache(true, false).CacheReadMicrodollarsPer1M; hit == nil || *hit != 170_000 {
		t.Fatalf("explicit cache hit: %v", hit)
	}
	changed := resolve(1_000_000)
	if micro, _, pending := ComputeMicrodollars(changed, usage); micro != nil || !pending || changed.CacheReadMicrodollarsPer1M != nil {
		t.Fatalf("another price: the cost must be unknown, got %v %+v", micro, changed)
	}
}

// The catalog has the peak price, and the discount applies once.
func TestOffPeakDiscountAppliesOnce(t *testing.T) {
	cat := catalog.NewEmbedded()
	peak, off := time.Date(2026, 12, 24, 2, 0, 0, 0, time.UTC), time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	// What a million tokens of input, of cache reads and of output cost. The three
	// are compared one by one: in a sum, one that rose hides one that fell.
	cost := func(r ResolvedRates) (out [3]int64) {
		t.Helper()
		for i, dim := range []string{"input_tokens", "cache_read_tokens", "output_tokens"} {
			usage := Usage{"input_tokens": 0, "output_tokens": 0}
			usage[dim] = 1_000_000
			micro, _, pending := ComputeMicrodollars(r, usage)
			if pending || micro == nil {
				t.Fatalf("no cost of %s: %+v", dim, r)
			}
			out[i] = *micro
		}
		return out
	}
	full, lower, quarter := [3]int64{1_320_000, 44_000, 3_960_000}, [3]int64{660_000, 22_000, 1_980_000}, [3]int64{330_000, 11_000, 990_000}
	direct := Resolve(Request{Catalog: cat, CatalogID: "deepseek", Model: "deepseek-v4-pro"})
	if got := cost(direct); got != full {
		t.Fatalf("held: %d, want the peak price %d", got, full)
	}
	if got := cost(direct.At(peak)); got != full {
		t.Errorf("peak: %d, want %d", got, full)
	}
	if got := cost(direct.At(off)); got != lower {
		t.Errorf("off-peak: %d, want %d", got, lower)
	}
	if got := cost(direct.At(off).At(off)); got != lower {
		t.Errorf("the discount applied twice: %d", got)
	}
	if got := cost(direct); got != full {
		t.Errorf("the held rates changed: %d", got)
	}
	half := int64(5_000)
	contract := Resolve(Request{Catalog: cat, CatalogID: "deepseek", Model: "deepseek-v4-pro", Policy: AccountBillingPolicy{CostFactorBPS: &half}})
	if got := cost(contract.At(off)); got != quarter {
		t.Errorf("with the account's factor: %d, want %d", got, quarter)
	}
	linked := Resolve(Request{Catalog: cat, CatalogID: "deepseek", Model: "deepseek-v4-pro-0102", BaseModel: "deepseek-v4-pro"})
	if got := cost(linked.At(off)); linked.Source != SourceBaseModel || got != lower {
		t.Errorf("the accepted model's price: %s %d", linked.Source, got)
	}
	own := Resolve(Request{Catalog: cat, CatalogID: "deepseek", Model: "deepseek-v4-pro", Own: &RateCard{InputMicrodollarsPer1M: new(int64(7)), OutputMicrodollarsPer1M: new(int64(8))}})
	if got := own.At(off); *got.InputMicrodollarsPer1M != 7 || *got.OutputMicrodollarsPer1M != 8 {
		t.Errorf("an own price has no discount: %+v", got)
	}
	// https://docs.volcengine.com/docs/ark/model-pricing?lang=zh (read 2026-12-29)
	for _, id := range []string{"deepseek-v4-1-flash-261214", "deepseek-v4-1-flash-261017"} {
		cny := Resolve(Request{Catalog: cat, CatalogID: "volcengine", Model: id, Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}})
		if got := cost(cny.At(peak)); cny.Currency != "CNY" || got != [3]int64{2_000_000, 40_000, 8_000_000} {
			t.Errorf("%s: peak price in CNY: %d %+v", id, got, cny)
		}
		if got := cost(cny.At(off)); got != [3]int64{1_000_000, 20_000, 4_000_000} {
			t.Errorf("%s: off-peak price in CNY: %d", id, got)
		}
		// A route of an earlier version that has the price because of the prefix of
		// its name keeps the entry, and pays the peak price at every hour. The
		// upgrade guide states these amounts.
		prefixed := Request{Catalog: cat, Model: "volcengine/" + id, Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}}
		if prefixed.Official = PrefixLink(prefixed); prefixed.Official == nil {
			t.Fatalf("%s: the prefix gives no price", id)
		}
		kept := Resolve(prefixed)
		for name, at := range map[string]time.Time{"peak": peak, "off-peak": off} {
			if got := cost(kept.At(at)); kept.Currency != "CNY" || got != [3]int64{2_000_000, 40_000, 8_000_000} {
				t.Errorf("volcengine/%s, %s: %s %d", id, name, kept.Currency, got)
			}
		}
	}
	discounted, flat := priced("m", 1, 2), quote("CNY", 7_000_000, 14_000_000)
	discounted.OffPeak, flat.Flat = direct.OffPeak, true
	discounted.Prices = map[string]catalog.CardCurrencyPrice{"CNY": flat}
	custom := catalog.New()
	custom.SetModels("p", discounted)
	kept := Resolve(Request{Catalog: custom, CatalogID: "p", Model: "m", Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}})
	if got := kept.At(off); got.Currency != "CNY" || *got.InputMicrodollarsPer1M != 7_000_000 {
		t.Errorf("a CNY price that already is the lower one: %+v", got)
	}
	beijing := Resolve(Request{Catalog: cat, CatalogID: "alibaba-cn", Model: "deepseek-v4.1-flash", Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}})
	if *beijing.At(peak).InputMicrodollarsPer1M != 2_000_000 || *beijing.At(off).InputMicrodollarsPer1M != 1_000_000 || *beijing.At(off).OutputMicrodollarsPer1M != 4_000_000 {
		t.Errorf("CNY on Alibaba Cloud: %+v", beijing)
	}
}

func TestResolveAppliesTheAccountFactorToEveryPrice(t *testing.T) {
	half := int64(5_000)
	q := quote("USD", 10_000_000, 20_000_000)
	q.CacheReadMicrosPer1M, q.CacheWrite1hMicrosPer1M = new(int64(1_000_000)), new(int64(20_000_000))
	q.Tiers = []catalog.CardPriceTier{{AboveTokens: 100, InputMicrodollarsPer1M: new(int64(30_000_000)), OutputMicrodollarsPer1M: new(int64(40_000_000))}}
	got := Resolve(Request{Model: "m", Listed: listOf("m", q, time.Now()), Policy: AccountBillingPolicy{CostFactorBPS: &half}})
	if got.Source != SourceRateCard || got.FactoredSource != SourceProvider || *got.InputMicrodollarsPer1M != 5_000_000 || *got.CacheReadMicrodollarsPer1M != 500_000 ||
		*got.CacheWrite1hMicrodollarsPer1M != 10_000_000 || *got.Tiers[0].InputMicrodollarsPer1M != 15_000_000 || *q.Tiers[0].InputMicrodollarsPer1M != 30_000_000 {
		t.Fatalf("%+v", got)
	}
}

func TestRateCardHasOwnTokenPrice(t *testing.T) {
	cat := catalog.New()
	cat.SetModels("p", priced("m", 3, 4))
	searchFee := int64(4000)
	inRate := int64(1_000_000)
	outRate := int64(2_000_000)

	searchOnly := &RateCard{Currency: "CNY", SearchPerCallMicrodollars: &searchFee}
	if searchOnly.HasOwnTokenPrice() {
		t.Fatal("search-only RateCard must not claim own token pricing")
	}
	if got := Resolve(Request{Own: searchOnly, Catalog: cat, CatalogID: "p", Model: "m"}); got.Source != SourceCatalog || *got.InputMicrodollarsPer1M != 3_000_000 {
		t.Fatalf("search-only RateCard blocked catalog fallback: %+v", got)
	}

	partialWithSearch := &RateCard{Currency: "CNY", InputMicrodollarsPer1M: &inRate, SearchPerCallMicrodollars: &searchFee}
	if !partialWithSearch.HasOwnTokenPrice() {
		t.Fatal("partial token RateCard with search fee must claim own token pricing")
	}
	if got := Resolve(Request{Own: partialWithSearch, Catalog: cat, CatalogID: "p", Model: "m"}); got.Source != SourceUnknown {
		t.Fatalf("partial token RateCard fell back instead of unknown: %+v", got)
	}

	currencyOnly := &RateCard{Currency: "CNY"}
	if !currencyOnly.HasOwnTokenPrice() {
		t.Fatal("currency-only RateCard must fail closed as own token pricing")
	}
	if got := Resolve(Request{Own: currencyOnly, Catalog: cat, CatalogID: "p", Model: "m"}); got.Source != SourceUnknown {
		t.Fatalf("currency-only RateCard fell back instead of unknown: %+v", got)
	}

	complete := &RateCard{Currency: "CNY", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate, SearchPerCallMicrodollars: &searchFee}
	if !complete.HasOwnTokenPrice() {
		t.Fatal("complete RateCard must claim own token pricing")
	}
	if got := Resolve(Request{Own: complete, Catalog: cat, CatalogID: "p", Model: "m"}); got.Source != SourceRateCard || got.Currency != "CNY" || *got.InputMicrodollarsPer1M != inRate {
		t.Fatalf("complete RateCard unexpected: %+v", got)
	}
}

func TestResolveModelRatesKeepsTiersAndCacheRules(t *testing.T) {
	in, out, cacheRead, cacheWrite := int64(3_000_000), int64(15_000_000), int64(300_000), int64(3_750_000)
	tierIn, tierOut := int64(6_000_000), int64(30_000_000)
	own := &RateCard{
		Currency:               "USD",
		InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out,
		CacheReadMicrodollarsPer1M: &cacheRead, CacheWriteMicrodollarsPer1M: &cacheWrite,
		Tiers:                []PriceTier{{AboveTokens: 200_000, InputMicrodollarsPer1M: &tierIn, OutputMicrodollarsPer1M: &tierOut}},
		ExplicitCacheReadBps: 5_000, CacheWrite1hBps: 20_000,
	}
	got := ResolveModelRates(own, nil, "", "")
	if got.Source != SourceRateCard || len(got.Tiers) != 1 || got.Tiers[0].AboveTokens != 200_000 ||
		*got.Tiers[0].InputMicrodollarsPer1M != tierIn || *got.Tiers[0].OutputMicrodollarsPer1M != tierOut ||
		got.ExplicitCacheReadBps != 5_000 || got.CacheWrite1hBps != 20_000 {
		t.Fatalf("own rates lost tiers or cache rules: %+v", got)
	}
	explicit := got.WithExplicitCache(true, true)
	if explicit.CacheReadMicrodollarsPer1M == nil || *explicit.CacheReadMicrodollarsPer1M != 1_500_000 ||
		explicit.CacheWriteMicrodollarsPer1M == nil || *explicit.CacheWriteMicrodollarsPer1M != 6_000_000 ||
		len(explicit.Tiers) != 1 || explicit.Tiers[0].CacheReadMicrodollarsPer1M == nil ||
		*explicit.Tiers[0].CacheReadMicrodollarsPer1M != 3_000_000 ||
		explicit.Tiers[0].CacheWriteMicrodollarsPer1M == nil || *explicit.Tiers[0].CacheWriteMicrodollarsPer1M != 12_000_000 {
		t.Fatalf("explicit cache rules were not applied: %+v", explicit)
	}
	micro, _, pending, tier := ComputeMicrodollarsWithTier(got, Usage{"input_tokens": 200_001, "output_tokens": 1_000})
	if pending || micro == nil || *micro != 1_230_006 || tier != 200_000 {
		t.Fatalf("tier billing from own card: micro=%v pending=%v tier=%d", micro, pending, tier)
	}
	// A compatible API that reports only a cache-write total must settle at the
	// saved five-minute rate instead of waiting for a duration breakdown.
	plainUsage := Usage{"input_tokens": 1_000, "output_tokens": 1_000, "cache_write_tokens": 1_000}
	if cost, _, pending := ComputeMicrodollars(got, plainUsage); pending || cost == nil || *cost != 21_750 {
		t.Fatalf("total-only cache write from own card: cost=%v pending=%v", cost, pending)
	}
	if cost, _, pending := ComputeMicrodollars(got.WithExplicitCache(true, true), plainUsage); pending || cost == nil || *cost != 24_000 {
		t.Fatalf("one-hour marker cache write from own card: cost=%v pending=%v", cost, pending)
	}
	splitUsage := Usage{"input_tokens": 1_000, "output_tokens": 1_000, "cache_write_tokens": 1_000, Write5m: 600, Write1h: 400}
	if cost, _, pending := ComputeMicrodollars(got, splitUsage); pending || cost == nil || *cost != 22_650 {
		t.Fatalf("split cache write from own card: cost=%v pending=%v", cost, pending)
	}
	exactRead, exactHour := int64(450_000), int64(7_500_000)
	exact := ResolveModelRates(&RateCard{
		Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out,
		CacheReadMicrodollarsPer1M: &cacheRead, CacheWriteMicrodollarsPer1M: &cacheWrite,
		ExplicitCacheReadMicrodollarsPer1M: &exactRead, CacheWrite1hMicrodollarsPer1M: &exactHour,
	}, nil, "", "")
	projected := exact.WithExplicitCache(true, true)
	if projected.CacheReadMicrodollarsPer1M == nil || *projected.CacheReadMicrodollarsPer1M != exactRead ||
		projected.CacheWriteMicrodollarsPer1M == nil || *projected.CacheWriteMicrodollarsPer1M != exactHour {
		t.Fatalf("exact cache prices were not applied: %+v", projected)
	}
	for name, bad := range map[string]*RateCard{
		"negative explicit read": {Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out, ExplicitCacheReadMicrodollarsPer1M: new(int64(-1))},
		"negative hourly write":  {Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out, CacheWrite1hMicrodollarsPer1M: new(int64(-1))},
		"negative explicit bps":  {Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out, ExplicitCacheReadBps: -1},
		"negative hourly bps":    {Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out, CacheWrite1hBps: -1},
	} {
		if bad.HasOwnTokenPrice() != true || ResolveModelRates(bad, nil, "", "").Source != SourceUnknown {
			t.Fatalf("%s must fail closed: %+v", name, ResolveModelRates(bad, nil, "", ""))
		}
	}
	if (&RateCard{CacheWrite1hBps: 20_000}).HasOwnTokenPrice() != true {
		t.Fatal("cache rules alone must claim own token pricing")
	}
}
