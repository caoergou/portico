package pricing

import (
	"testing"

	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/manifest"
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
