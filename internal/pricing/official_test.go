package pricing

import (
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
)

func officialCatalog() *catalog.Catalog {
	c := catalog.New()
	c.SetModels("openai", priced("gpt-x", 3, 4), priced("gpt-mini", 1, 2))
	c.SetModels("reseller", priced("gpt-x", 7, 8), priced("openai/gpt-x", 9, 9))
	return c
}

func TestOfficialPriceOrder(t *testing.T) {
	cat, link := officialCatalog(), &OfficialLink{List: "openai", Model: "gpt-x"}
	own := &RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1)), OutputMicrodollarsPer1M: new(int64(2))}
	listed := listOf("gpt-x", quote("USD", 5_000_000, 6_000_000), time.Now())
	for name, tc := range map[string]struct {
		req    Request
		source PriceSource
		input  int64
	}{
		"an own price wins":                 {Request{Own: own, Official: link}, SourceRateCard, 1},
		"then the chosen official price":    {Request{Official: link, Listed: listed, CatalogID: "reseller", BaseModel: "gpt-mini"}, "official:openai", 3_000_000},
		"without a choice the list applies": {Request{Listed: listed, CatalogID: "reseller"}, SourceProvider, 5_000_000},
		// A link whose entry is gone does not fall back to another price in silence.
		"an entry that is gone": {Request{Official: &OfficialLink{List: "openai", Model: "gone"}, Listed: listed, CatalogID: "reseller"}, SourceUnknown, 0},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Catalog, tc.req.Model = cat, "gpt-x"
			got := Resolve(tc.req)
			if got.Source != tc.source || tc.input != 0 && *got.InputMicrodollarsPer1M != tc.input || tc.input == 0 && got.InputMicrodollarsPer1M != nil {
				t.Fatalf("%+v", got)
			}
			if list, linked := got.Source.List(); linked != (list == "openai") || linked != (got.BaseModel == "gpt-x") || got.Source.known() == (tc.input == 0) {
				t.Fatalf("source %q, model %q", got.Source, got.BaseModel)
			}
		})
	}
	if plan := Resolve(Request{Catalog: cat, Official: link, Policy: AccountBillingPolicy{Mode: BillingSubscriptionQuota}}); *plan.InputMicrodollarsPer1M != 0 {
		t.Fatalf("a plan costs nothing per request: %+v", plan)
	}
}

// The factor applies once, and the price keeps its name.
func TestOfficialPriceWithTheAccountFactor(t *testing.T) {
	half := int64(5_000)
	got := Resolve(Request{Catalog: officialCatalog(), Official: &OfficialLink{List: "openai", Model: "gpt-x"}, Policy: AccountBillingPolicy{CostFactorBPS: &half}})
	if *got.InputMicrodollarsPer1M != 1_500_000 || *got.OutputMicrodollarsPer1M != 2_000_000 || got.Source != "official:openai" || got.FactoredSource != got.Source {
		t.Fatalf("%+v", got)
	}
	if gone := Resolve(Request{Catalog: officialCatalog(), Official: &OfficialLink{List: "openai", Model: "gone"}, Policy: AccountBillingPolicy{CostFactorBPS: &half}}); gone.Source != SourceUnknown {
		t.Fatalf("a factor made an unknown price known: %+v", gone)
	}
}

// A maker's discount outside peak hours says nothing about what a reseller charges.
func TestOfficialPriceIsAlwaysThePeakPrice(t *testing.T) {
	cat, off := catalog.NewEmbedded(), time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC)
	direct := Resolve(Request{Catalog: cat, CatalogID: "deepseek", Model: "deepseek-v4-pro"})
	linked := Resolve(Request{Catalog: cat, Official: &OfficialLink{List: "deepseek", Model: "deepseek-v4-pro"}})
	if *direct.At(off).InputMicrodollarsPer1M >= *direct.InputMicrodollarsPer1M {
		t.Fatal("the test needs a model with a discount")
	}
	if at := linked.At(off); *at.InputMicrodollarsPer1M != *direct.InputMicrodollarsPer1M || *at.OutputMicrodollarsPer1M != *direct.OutputMicrodollarsPer1M {
		t.Errorf("off-peak %+v, want the peak price %+v", at, direct)
	}
}

// The part before "/" of a name no longer chooses a price list, except for a
// route that an earlier version saved and that was not converted yet.
func TestANamePrefixIsNoPriceList(t *testing.T) {
	cat := officialCatalog()
	req := Request{Catalog: cat, Model: "openai/gpt-x"}
	if got := Resolve(req); got.Source != SourceUnknown {
		t.Errorf("priced without a choice: %+v", got)
	}
	req.Prefix = true
	if got := Resolve(req); got.Source != SourceCatalog || *got.InputMicrodollarsPer1M != 3_000_000 {
		t.Errorf("a saved route lost its price: %+v", got)
	}
	// The cache prices of a list that states the same price still come from there.
	cache := 0.3
	m := priced("gpt-x", 3, 4)
	m.Cache = &cache
	cat.SetModels("openai", m)
	same := Resolve(Request{Catalog: cat, Model: "openai/gpt-x", Listed: listOf("openai/gpt-x", quote("USD", 3_000_000, 4_000_000), time.Now())})
	if same.Source != SourceProvider || same.CacheReadMicrodollarsPer1M == nil || *same.CacheReadMicrodollarsPer1M != 300_000 {
		t.Errorf("the provider's list lost its cache price: %+v", same)
	}
}

func TestPrefixLinkKeepsExactlyThePricesThatThePrefixGave(t *testing.T) {
	cat := officialCatalog()
	yuan := priced("gpt-y", 1, 2)
	yuan.Prices = map[string]catalog.CardCurrencyPrice{"CNY": quote("CNY", 7_000_000, 14_000_000)}
	cat.SetModels("openai", yuan)
	own := &RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1)), OutputMicrodollarsPer1M: new(int64(2))}
	half := int64(5_000)
	for name, tc := range map[string]struct {
		req  Request
		want string
	}{
		"a prefixed name":           {Request{Model: "openai/gpt-x"}, "openai gpt-x"},
		"with the account's factor": {Request{Model: "openai/gpt-x", Policy: AccountBillingPolicy{CostFactorBPS: &half}}, "openai gpt-x"},
		"in the account's currency": {Request{Model: "openai/gpt-y", Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}}, "openai gpt-y"},
		"before the provider's USD": {Request{Model: "openai/gpt-y", Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}, Listed: listOf("openai/gpt-y", quote("USD", 5, 6), time.Now())}, "openai gpt-y"},
		"a prefixed accepted model": {Request{Model: "ep-1", BaseModel: "openai/gpt-x"}, "openai gpt-x"},
		"the list of a reseller":    {Request{Model: "reseller/gpt-x"}, "reseller gpt-x"},
		"no prefix":                 {Request{Model: "gpt-x"}, ""},
		"a name that is not listed": {Request{Model: "openai/gpt-z"}, ""},
		"an own price":              {Request{Model: "openai/gpt-x", Own: own}, ""},
		"a plan":                    {Request{Model: "openai/gpt-x", Policy: AccountBillingPolicy{Mode: BillingSubscriptionQuota}}, ""},
		"the provider's list":       {Request{Model: "openai/gpt-x", Listed: listOf("openai/gpt-x", quote("USD", 5, 6), time.Now())}, ""},
		"the provider's catalog":    {Request{Model: "openai/gpt-x", CatalogID: "reseller"}, ""},
		"an account in the catalog": {Request{Model: "openai/gpt-mini", CatalogID: "reseller"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			tc.req.Catalog = cat
			got := ""
			link := PrefixLink(tc.req)
			if link != nil {
				got = link.List + " " + link.Model
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
			before := tc.req
			before.Prefix = true
			after := tc.req
			after.Official = link
			b, a := Resolve(before), Resolve(after)
			if !sameRates(a, b) {
				t.Fatalf("the price changed from %+v to %+v", b, a)
			}
			if link != nil && string(a.Source) != map[string]string{"openai": "official:openai", "reseller": "catalog:reseller"}[link.List] {
				t.Fatalf("source %q", a.Source)
			}
		})
	}
}
