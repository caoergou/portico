package pricing

import (
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestResolve_CNYDiscountAndCodingPlan(t *testing.T) {
	cat := catalog.NewEmbedded()

	// 1. Native CNY selection on alibaba-cn + 80% negotiated enterprise discount (8000 bps)
	bps80 := int64(8000)
	ratesCNY := Resolve(Request{Catalog: cat, CatalogID: "alibaba-cn", Model: "deepseek-v4.1-flash-1214", Policy: AccountBillingPolicy{
		Mode:              BillingPayGo,
		CostFactorBPS:     &bps80,
		PreferredCurrency: "CNY",
	}})
	if ratesCNY.Currency != "CNY" || ratesCNY.Source != SourceRateCard {
		t.Fatalf("expected CNY SourceRateCard after 0.80x discount, got %+v", ratesCNY)
	}
	// Base CNY 2.00 / 8.00 -> 0.80x = CNY 1.60 / 6.40 (1,600,000 / 6,400,000 micros)
	if *ratesCNY.InputMicrodollarsPer1M != 1_600_000 || *ratesCNY.OutputMicrodollarsPer1M != 6_400_000 {
		t.Fatalf("expected 1,600,000 / 6,400,000 micro-CNY, got %d / %d", *ratesCNY.InputMicrodollarsPer1M, *ratesCNY.OutputMicrodollarsPer1M)
	}

	// 2. Coding Plan (subscription_quota) settles at explicit known 0 without marking costPending
	subRates := Resolve(Request{Catalog: cat, CatalogID: "alibaba-cn", Model: "deepseek-v4.1-flash-1214", Policy: AccountBillingPolicy{
		Mode:              BillingSubscriptionQuota,
		PreferredCurrency: "CNY",
	}})
	micros, dims, pending := ComputeMicrodollars(subRates, Usage{"input_tokens": 10_000, "output_tokens": 2_000})
	if pending || micros == nil || *micros != 0 || len(dims) != 2 || dims[0].Currency != "CNY" || dims[0].PriceStatus != "known" {
		t.Fatalf("expected Coding Plan to settle at explicit 0 CNY known rate: micros=%v pending=%v dims=%+v", micros, pending, dims)
	}

	// 3. Unified Supplier Pack manifest rate resolution (B6 integer math, no float64 accumulator)
	inF, outF := 1.5, 6.0
	m := &manifest.Manifest{
		ID:      "pack-test",
		Kind:    manifest.KindModel,
		Catalog: &manifest.Catalog{Provider: "custom"},
		Meter: []manifest.MeterDim{{
			Dim: "tokens",
			Price: manifest.Price{
				Currency:      "CNY",
				InputPerMTok:  &inF,
				OutputPerMTok: &outF,
			},
		}},
	}
	mRates := ResolveManifestModelRates(m, cat, "custom-m1")
	if mRates.Currency != "CNY" || *mRates.InputMicrodollarsPer1M != 1_500_000 || *mRates.OutputMicrodollarsPer1M != 6_000_000 {
		t.Fatalf("unexpected manifest resolved rates: %+v", mRates)
	}
}

func TestAccountFactorKeepsUnknownCachePricesPending(t *testing.T) {
	usage := Usage{"input_tokens": 0, "output_tokens": 0, "cache_read_tokens": 1_000_000}
	for _, tc := range []struct {
		name            string
		rate, bps, want int64
	}{
		{"unchanged", -1, DefaultCostFactorBPS, -1},
		{"discount", -1, 5_000, -1},
		{"markup", -1, 15_000, -1},
		{"zero factor", -1, 0, 0},
		{"explicitly free", 0, 5_000, 0},
		{"known discount", 200, 5_000, 100},
		{"known markup", 200, 15_000, 300},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := quote("USD", 1_000, 2_000)
			q.ExplicitCacheReadMicrosPer1M = &tc.rate
			cat := catalog.New()
			cat.SetModels("p", catalog.Model{ID: "m", Prices: map[string]catalog.CardCurrencyPrice{"USD": q}})
			rates := Resolve(Request{Catalog: cat, CatalogID: "p", Model: "m", Policy: AccountBillingPolicy{CostFactorBPS: &tc.bps}}).WithExplicitCache(true, false)
			cost, dims, pending := ComputeMicrodollars(rates, usage)
			if len(dims) != 3 || dims[2].Dim != "cache_read_tokens" {
				t.Fatalf("missing cache usage: %+v", dims)
			}
			if tc.want < 0 {
				if cost != nil || !pending || dims[2].PriceStatus != "unknown" {
					t.Errorf("unknown cache price: pending=%v dims=%+v", pending, dims)
				}
			} else if cost == nil || *cost != tc.want || pending || dims[2].PriceStatus != "known" {
				t.Errorf("want %d micros: pending=%v dims=%+v", tc.want, pending, dims)
			}
			if rates.CacheReadMicrodollarsPer1M == nil {
				t.Fatal("explicit cache price was dropped")
			}
			if got := *rates.CacheReadMicrodollarsPer1M; got != tc.want {
				t.Errorf("cache rate = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestTierKeepsUnknownOneHourWritePrice(t *testing.T) {
	// A 5/4 tier price would round -1 to zero if treated as a real amount.
	rates := ResolvedRates{
		InputMicrodollarsPer1M:        new(int64(4)),
		CacheWrite1hMicrodollarsPer1M: new(int64(-1)),
		Tiers:                         []PriceTier{{InputMicrodollarsPer1M: new(int64(5))}},
	}
	got := rates.WithExplicitCache(true, true).Tiers[0].CacheWriteMicrodollarsPer1M
	if got == nil {
		t.Fatal("one-hour write price was dropped")
	}
	if *got != -1 {
		t.Errorf("one-hour write price = %d, want unknown", *got)
	}
}
