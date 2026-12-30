package pricing

import (
	"encoding/json"
	"maps"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestMissingPriceIsDistinctFromAnExplicitFreeRate(t *testing.T) {
	cat := catalog.New()
	empty := &manifest.Manifest{Kind: manifest.KindModel, ID: "channel-test"}
	usage := Usage{"input_tokens": 3, "output_tokens": 2, "cache_read_tokens": 0}
	if dims := Price(empty, cat, "deploy", usage); len(dims) != 3 || dims[0].PriceStatus != "unknown" || dims[0].Currency != "" {
		t.Fatalf("unpriced managed usage: %+v", dims)
	}
	fromCatalog := &manifest.Manifest{Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "test"}, Meter: []manifest.MeterDim{{Dim: "tokens", Price: manifest.Price{From: "catalog"}}}}
	paid := 2.0
	cat.SetModels("test", catalog.Model{ID: "deploy", ModelPrice: catalog.ModelPrice{Input: new(float64), Output: &paid}})
	dims := Price(fromCatalog, cat, "deploy", usage)
	if dims[0].PriceStatus != "known" || dims[0].Cost != 0 || dims[1].Cost != 4e-6 || dims[2].PriceStatus != "unknown" {
		t.Fatalf("catalog free, paid and unquoted dimensions: %+v", dims)
	}
	cwRate := 0.5
	cat.SetModels("test", catalog.Model{ID: "deploy-cw", ModelPrice: catalog.ModelPrice{Input: new(float64), Output: &paid, CacheWrite: &cwRate}})
	cwDims := Price(fromCatalog, cat, "deploy-cw", Usage{"input_tokens": 10, "output_tokens": 2, "cache_write_tokens": 2000})
	if len(cwDims) != 3 || cwDims[2].Dim != "cache_write_tokens" || cwDims[2].PriceStatus != "known" || cwDims[2].Cost != 1e-3 {
		t.Fatalf("catalog cache_write_tokens pricing: %+v", cwDims)
	}
}

func TestManifestTokenPricesPreserveMissingAndExplicitZero(t *testing.T) {
	for _, tc := range []struct {
		name, price string
		rates       map[string]float64
	}{
		{"only currency", "currency: CNY", map[string]float64{}},
		{"input only", "currency: CNY, input_per_mtok: 3", map[string]float64{"input_tokens": 3}},
		{"free output", "currency: CNY, output_per_mtok: 0", map[string]float64{"output_tokens": 0}},
		{"both quoted", "currency: CNY, input_per_mtok: 0, output_per_mtok: 2", map[string]float64{"input_tokens": 0, "output_tokens": 2}},
		{"cache read and write quoted", "currency: CNY, input_per_mtok: 1, output_per_mtok: 2, cache_read_per_mtok: 0, cache_write_per_mtok: 1.25", map[string]float64{"input_tokens": 1, "output_tokens": 2, "cache_read_tokens": 0, "cache_write_tokens": 1.25}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "model.yaml")
			data := "id: model-test\nkind: model\nmeter:\n  - dim: tokens\n    price: {" + tc.price + "}\n"
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			m, err := manifest.LoadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			rates, currency, _ := ModelRates(m, nil, "deploy")
			if !maps.Equal(rates, tc.rates) || currency != "CNY" {
				t.Fatalf("portal prices = %v %s", rates, currency)
			}
			dims := Price(m, nil, "deploy", Usage{"input_tokens": 7, "output_tokens": 5})
			if len(dims) != 2 {
				t.Fatalf("missing usage: %+v", dims)
			}
			for _, dim := range dims {
				if rate, ok := tc.rates[dim.Dim]; ok {
					if dim.PriceStatus != "known" || dim.Currency != "CNY" || dim.Cost != dim.Quantity*rate/1e6 {
						t.Errorf("quoted dimension: %+v", dim)
					}
				} else if dim.PriceStatus != "unknown" || dim.Currency != "" {
					t.Errorf("unquoted dimension: %+v", dim)
				}
			}
		})
	}
}

func newCatalogPricingFixture() *catalog.Catalog {
	rate := func(value float64) *float64 { return &value }
	cat := catalog.New()
	cat.SetModels("anthropic", catalog.Model{
		ID: "claude-sonnet-4-5", ModelPrice: catalog.ModelPrice{Input: rate(3), Output: rate(15), Cache: rate(0.3), CacheWrite: rate(3.75)},
	})
	cat.SetModels("openrouter", catalog.Model{
		ID: "meta-llama/llama-3.3-70b-instruct:free", ModelPrice: catalog.ModelPrice{Input: rate(0), Output: rate(0)},
	})
	return cat
}

func TestResolveModelRatesDistinguishesCatalogRateCardAndUnknown(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }
	float64Ptr := func(v float64) *float64 { return &v }

	cat := newCatalogPricingFixture()

	// 1. Official catalog fallback in microdollars.
	got := ResolveModelRates(nil, cat, "anthropic", "claude-sonnet-4-5")
	if got.Source != SourceCatalog || got.Currency != "USD" ||
		got.InputMicrodollarsPer1M == nil || *got.InputMicrodollarsPer1M != 3_000_000 ||
		got.OutputMicrodollarsPer1M == nil || *got.OutputMicrodollarsPer1M != 15_000_000 ||
		got.CacheReadMicrodollarsPer1M == nil || *got.CacheReadMicrodollarsPer1M != 300_000 ||
		got.CacheWriteMicrodollarsPer1M == nil || *got.CacheWriteMicrodollarsPer1M != 3_750_000 {
		t.Fatalf("unexpected catalog rates: %+v", got)
	}

	// 2. Explicit $0 free model in catalog stays SourceCatalog with non-nil 0.
	freeCat := CatalogReferenceRates(cat, "openrouter", "meta-llama/llama-3.3-70b-instruct:free")
	if freeCat.Source != SourceCatalog || freeCat.InputMicrodollarsPer1M == nil || *freeCat.InputMicrodollarsPer1M != 0 ||
		freeCat.OutputMicrodollarsPer1M == nil || *freeCat.OutputMicrodollarsPer1M != 0 {
		t.Fatalf("unexpected explicit free catalog rates: %+v", freeCat)
	}

	// 3. Deployment RateCard overrides catalog rates (paid and explicit $0).
	rc := &RateCard{InputMicrodollarsPer1M: int64Ptr(120_000), OutputMicrodollarsPer1M: int64Ptr(480_000)}
	if got := ResolveModelRates(rc, cat, "anthropic", "claude-sonnet-4-5"); got.Source != SourceRateCard ||
		*got.InputMicrodollarsPer1M != 120_000 || *got.OutputMicrodollarsPer1M != 480_000 {
		t.Fatalf("expected rate_card override, got %+v", got)
	}
	freeRC := &RateCard{Currency: "USD", InputMicrodollarsPer1M: int64Ptr(0), OutputMicrodollarsPer1M: int64Ptr(0)}
	if got := ResolveModelRates(freeRC, cat, "openai", "missing-model"); got.Source != SourceRateCard ||
		got.InputMicrodollarsPer1M == nil || *got.InputMicrodollarsPer1M != 0 ||
		got.OutputMicrodollarsPer1M == nil || *got.OutputMicrodollarsPer1M != 0 {
		t.Fatalf("expected explicit zero rate_card, got %+v", got)
	}

	// 4. Unknown model never defaults to $0 (INV-03).
	unknown := ResolveModelRates(nil, cat, "openai", "not-in-catalog")
	rawUnknown, err := json.Marshal(unknown)
	if err != nil {
		t.Fatal(err)
	}
	if unknown.Source != SourceUnknown || unknown.Currency != "" ||
		unknown.InputMicrodollarsPer1M != nil || unknown.OutputMicrodollarsPer1M != nil ||
		strings.Contains(string(rawUnknown), "microdollars") {
		t.Fatalf("unknown model leaked zero price: %+v (%s)", unknown, rawUnknown)
	}

	// 5. Partial catalog quotes, and partial RateCards stay SourceUnknown.
	partialCat := catalog.New()
	partialCat.SetModels("partial", catalog.Model{ID: "only-input", ModelPrice: catalog.ModelPrice{Input: float64Ptr(1.5)}})
	if got := CatalogReferenceRates(partialCat, "partial", "only-input"); got.Source != SourceUnknown ||
		got.InputMicrodollarsPer1M != nil || got.OutputMicrodollarsPer1M != nil {
		t.Fatalf("partial catalog quote must stay unknown: %+v", got)
	}
	if got := ResolveModelRates(&RateCard{InputMicrodollarsPer1M: int64Ptr(100)}, cat, "openai", "gpt-4o"); got.Source != SourceUnknown {
		t.Fatalf("partial rate_card must stay unknown instead of falling back or zeroing: %+v", got)
	}
	// 6. A price in another currency keeps it and takes nothing from the USD catalog.
	if got := ResolveModelRates(&RateCard{Currency: "cny", InputMicrodollarsPer1M: int64Ptr(100), OutputMicrodollarsPer1M: int64Ptr(200)}, cat, "openai", "gpt-4o"); got.Source != SourceRateCard ||
		got.Currency != "CNY" || *got.InputMicrodollarsPer1M != 100 || got.CacheReadMicrodollarsPer1M != nil || got.CacheWriteMicrodollarsPer1M != nil {
		t.Fatalf("non-USD rate_card must not mix with USD microdollar catalog: %+v", got)
	}
	if got := ResolveModelRates(&RateCard{Currency: "yuan", InputMicrodollarsPer1M: int64Ptr(100), OutputMicrodollarsPer1M: int64Ptr(200)}, cat, "openai", "gpt-4o"); got.Source != SourceUnknown {
		t.Fatalf("an invalid currency must stay unknown: %+v", got)
	}
}

func TestW2C_ComputeMicrodollarsZeroVsUnknownAndOverflow(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }
	cat := newCatalogPricingFixture()

	// 1. Explicit $0 RateCard produces deterministic microdollars=0 and costPending=false.
	freeRates := ResolveModelRates(&RateCard{
		Currency:               "USD",
		InputMicrodollarsPer1M: int64Ptr(0), OutputMicrodollarsPer1M: int64Ptr(0),
	}, cat, "openai", "missing-model")
	mic, dims, pending := ComputeMicrodollars(freeRates, Usage{"input_tokens": 1200, "output_tokens": 340})
	if pending || mic == nil || *mic != 0 || len(dims) != 2 || dims[0].PriceStatus != "known" || dims[0].Cost != 0 {
		t.Fatalf("explicit zero rate_card failed: mic=%v pending=%v dims=%+v", mic, pending, dims)
	}

	// 2. Unknown model never invents $0 (INV-03, INV-14).
	unknownRates := ResolveModelRates(nil, cat, "openai", "not-in-catalog")
	mic, dims, pending = ComputeMicrodollars(unknownRates, Usage{"input_tokens": 1200, "output_tokens": 340})
	if !pending || mic != nil || len(dims) != 2 || dims[0].PriceStatus != "unknown" {
		t.Fatalf("unknown model must yield nil microdollars & costPending: mic=%v pending=%v dims=%+v", mic, pending, dims)
	}
	rawUnknown, err := json.Marshal(dims)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawUnknown), `"cost"`) || strings.Contains(string(rawUnknown), `"unit_price"`) {
		t.Fatalf("unknown dims leaked cost/unit_price: %s", rawUnknown)
	}

	// 3. Exact math/big picodollar summation without intermediate rounding.
	// 0.3 µ$ + 0.3 µ$ = 0.6 µ$ -> rounds half-up to 1 µ$.
	subMicroRates := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(300_000),
		OutputMicrodollarsPer1M: int64Ptr(300_000),
	}, nil, "custom", "sub-micro")
	mic, _, pending = ComputeMicrodollars(subMicroRates, Usage{"input_tokens": 1, "output_tokens": 1})
	if pending || mic == nil || *mic != 1 {
		t.Fatalf("expected sub-microdollar sum 0.6 µ$ -> 1 µ$, got mic=%v pending=%v", mic, pending)
	}
	// Exact half-up boundary: 999_999_000_000 + 500_000 = 999_999_500_000 picodollars -> 1_000_000 µ$.
	halfUpRates := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(3_000_000),
		OutputMicrodollarsPer1M: int64Ptr(500_000),
	}, nil, "custom", "half-up")
	mic, _, pending = ComputeMicrodollars(halfUpRates, Usage{"input_tokens": 333_333, "output_tokens": 1})
	if pending || mic == nil || *mic != 1_000_000 {
		t.Fatalf("expected 1_000_000 µ$ on half-up boundary, got mic=%v pending=%v", mic, pending)
	}
	// Just below half-up: 499_999 picodollars -> 0 µ$.
	belowHalfRates := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(499_999),
		OutputMicrodollarsPer1M: int64Ptr(0),
	}, nil, "custom", "below-half")
	mic, _, pending = ComputeMicrodollars(belowHalfRates, Usage{"input_tokens": 1, "output_tokens": 1})
	if pending || mic == nil || *mic != 0 {
		t.Fatalf("expected 0 µ$ below half-up boundary, got mic=%v pending=%v", mic, pending)
	}

	// 4. Catalog fallback (anthropic/claude-sonnet-4-5) with cache_read & cache_write.
	catRates := ResolveModelRates(nil, cat, "anthropic", "claude-sonnet-4-5")
	mic, dims, pending = ComputeMicrodollars(catRates, Usage{
		"input_tokens":       1_000,
		"output_tokens":      500,
		"cache_read_tokens":  2_000,
		"cache_write_tokens": 400,
	})
	// (1000*3_000_000 + 500*15_000_000 + 2000*300_000 + 400*3_750_000) / 1e6
	// = (3_000_000_000 + 7_500_000_000 + 600_000_000 + 1_500_000_000) / 1e6 = 12_600 µ$
	if pending || mic == nil || *mic != 12_600 || len(dims) != 4 {
		t.Fatalf("catalog compute mismatch: mic=%v pending=%v dims=%+v", mic, pending, dims)
	}

	// 5. Non-zero cache usage with nil cache rate pointer must mark unknown/costPending (INV-03).
	noCacheRates := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(1_000_000),
		OutputMicrodollarsPer1M: int64Ptr(2_000_000),
	}, nil, "custom", "no-cache-rate")
	mic, dims, pending = ComputeMicrodollars(noCacheRates, Usage{
		"input_tokens":      100,
		"output_tokens":     50,
		"cache_read_tokens": 10,
	})
	if !pending || mic != nil || len(dims) != 3 || dims[2].PriceStatus != "unknown" {
		t.Fatalf("cache_read_tokens > 0 with nil rate must be unknown: mic=%v pending=%v dims=%+v", mic, pending, dims)
	}
	mic, _, pending = ComputeMicrodollars(noCacheRates, Usage{
		"input_tokens":       100,
		"output_tokens":      50,
		"cache_write_tokens": 5,
	})
	if !pending || mic != nil {
		t.Fatalf("cache_write_tokens > 0 with nil rate must be unknown: mic=%v pending=%v", mic, pending)
	}
	// Explicit 0 cache tokens with nil cache rate does not block known base settlement.
	mic, dims, pending = ComputeMicrodollars(noCacheRates, Usage{
		"input_tokens":      100,
		"output_tokens":     50,
		"cache_read_tokens": 0,
	})
	if pending || mic == nil || *mic != 200 || len(dims) != 2 {
		t.Fatalf("zero cache tokens with nil rate should settle base tokens: mic=%v pending=%v dims=%+v", mic, pending, dims)
	}

	// 6. Missing or invalid token counts stay unknown / costPending.
	for name, u := range map[string]Usage{
		"empty":          {},
		"missing_output": {"input_tokens": 10},
		"negative":       {"input_tokens": -1, "output_tokens": 10},
		"fractional":     {"input_tokens": 1.5, "output_tokens": 10},
		"nan":            {"input_tokens": math.NaN(), "output_tokens": 10},
		"over_exact":     {"input_tokens": float64(uint64(1) << 53), "output_tokens": 10},
		"extra_dim":      {"input_tokens": 10, "output_tokens": 10, "reasoning_tokens": 5},
	} {
		mic, _, pending = ComputeMicrodollars(noCacheRates, u)
		if !pending || mic != nil {
			t.Fatalf("%s: expected costPending=true and mic=nil, got mic=%v pending=%v", name, mic, pending)
		}
	}

	// 7. Overflow saturation at math.MaxInt64 (B7).
	hugeRates := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(math.MaxInt64),
		OutputMicrodollarsPer1M: int64Ptr(math.MaxInt64),
	}, nil, "custom", "huge")
	mic, _, pending = ComputeMicrodollars(hugeRates, Usage{
		"input_tokens":  float64(maxExactTokenQuantity),
		"output_tokens": float64(maxExactTokenQuantity),
	})
	if pending || mic == nil || *mic != math.MaxInt64 {
		t.Fatalf("expected overflow saturation at math.MaxInt64, got mic=%v pending=%v", mic, pending)
	}
}

func TestTieredContextPricingAndOverridePrecedence(t *testing.T) {
	rate := func(v float64) *float64 { return &v }
	int64Ptr := func(v int64) *int64 { return &v }

	cat := catalog.New()
	cat.SetModels("google", catalog.Model{
		ID: "gemini-3.1-pro-preview", ModelPrice: catalog.ModelPrice{Input: rate(2), Output: rate(12), Cache: rate(0.2), Tiers: []catalog.CostTier{{
			AboveTokens: 200_000, Input: rate(4), Output: rate(18), Cache: rate(0.4),
		}}},
	})
	cat.SetModels("alibaba", catalog.Model{
		ID: "qwen-tiered", ModelPrice: catalog.ModelPrice{Input: rate(0.4), Output: rate(1.2), Cache: rate(0.08), CacheWrite: rate(0.5), Tiers: []catalog.CostTier{
			{AboveTokens: 128_000, Input: rate(0.8), Output: rate(2.4), Cache: rate(0.16), CacheWrite: rate(1.0)},
			{AboveTokens: 256_000, Input: rate(1.2), Output: rate(3.6), Cache: rate(0.24), CacheWrite: rate(1.5)},
		}},
	})
	cat.SetModels("aggregator", catalog.Model{
		ID: "tier-missing-cache", ModelPrice: catalog.ModelPrice{Input: rate(3), Output: rate(15), Cache: rate(0.3), Tiers: []catalog.CostTier{
			{AboveTokens: 200_000, Input: rate(6), Output: rate(22.5)},
		}},
	})

	gemRates := ResolveModelRates(nil, cat, "google", "gemini-3.1-pro-preview")
	if len(gemRates.Tiers) != 1 || gemRates.Tiers[0].AboveTokens != 200_000 ||
		*gemRates.Tiers[0].InputMicrodollarsPer1M != 4_000_000 || *gemRates.Tiers[0].OutputMicrodollarsPer1M != 18_000_000 {
		t.Fatalf("expected resolved 200K tier on gemini, got %+v", gemRates)
	}

	// 1. Exact boundary 200,000 input tokens stays on base tier (strictly > 200,000 activates tier).
	mic, _, pending, tier := ComputeMicrodollarsWithTier(gemRates, Usage{
		"input_tokens":  200_000,
		"output_tokens": 1_000,
	})
	// Base: 200,000 * $2/1M + 1,000 * $12/1M = $0.40 + $0.012 = 412,000 µ$
	if pending || mic == nil || *mic != 412_000 || tier != 0 {
		t.Fatalf("exact 200K boundary must use base tier: mic=%v pending=%v tier=%d", mic, pending, tier)
	}

	// 2. Combined prompt context (input + cache_read > 200,000) activates 200K tier across all dimensions.
	mic, _, pending, tier = ComputeMicrodollarsWithTier(gemRates, Usage{
		"input_tokens":      150_000,
		"cache_read_tokens": 50_001,
		"output_tokens":     1_000,
	})
	// 200K tier: 150,000 * $4/1M (600,000) + 50,001 * $0.40/1M (20,000.4) + 1,000 * $18/1M (18,000) = 638,000.4 -> 638,000 µ$
	if pending || mic == nil || *mic != 638_000 || tier != 200_000 {
		t.Fatalf(">200K combined context must use 200K tier: mic=%v pending=%v tier=%d", mic, pending, tier)
	}

	// 3. Multi-tier Qwen (base <= 128K, 128K < ctx <= 256K, ctx > 256K) including cache_write_tokens.
	qwenRates := ResolveModelRates(nil, cat, "alibaba", "qwen-tiered")
	for _, tc := range []struct {
		name     string
		usage    Usage
		wantMic  int64
		wantTier int
	}{
		{
			name:     "base_128k",
			usage:    Usage{"input_tokens": 100_000, "cache_write_tokens": 28_000, "output_tokens": 1_000},
			wantMic:  100_000*400_000/1_000_000 + 28_000*500_000/1_000_000 + 1_000*1_200_000/1_000_000,
			wantTier: 0,
		},
		{
			name:     "tier_over_128k",
			usage:    Usage{"input_tokens": 100_000, "cache_read_tokens": 50_000, "output_tokens": 1_000},
			wantMic:  100_000*800_000/1_000_000 + 50_000*160_000/1_000_000 + 1_000*2_400_000/1_000_000,
			wantTier: 128_000,
		},
		{
			name:     "tier_over_256k",
			usage:    Usage{"input_tokens": 200_000, "cache_read_tokens": 30_000, "cache_write_tokens": 30_000, "output_tokens": 1_000},
			wantMic:  200_000*1_200_000/1_000_000 + 30_000*240_000/1_000_000 + 30_000*1_500_000/1_000_000 + 1_000*3_600_000/1_000_000,
			wantTier: 256_000,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mic, _, pending, tier := ComputeMicrodollarsWithTier(qwenRates, tc.usage)
			if pending || mic == nil || *mic != tc.wantMic || tier != tc.wantTier {
				t.Fatalf("%s: got (mic=%v, pending=%v, tier=%d), want (%d, false, %d)", tc.name, mic, pending, tier, tc.wantMic, tc.wantTier)
			}
		})
	}

	// 4. Flat RateCard override stays authoritative and does not mix catalog tiers.
	flatOverride := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(1_500_000),
		OutputMicrodollarsPer1M: int64Ptr(5_000_000),
	}, cat, "alibaba", "qwen-tiered")
	if flatOverride.Source != SourceRateCard || len(flatOverride.Tiers) != 0 {
		t.Fatalf("flat RateCard override must not inherit catalog tiers: %+v", flatOverride)
	}
	mic, _, pending, tier = ComputeMicrodollarsWithTier(flatOverride, Usage{
		"input_tokens":  300_000,
		"output_tokens": 1_000,
	})
	if pending || mic == nil || *mic != 455_000 || tier != 0 {
		t.Fatalf("flat override settlement mismatch: mic=%v pending=%v tier=%d", mic, pending, tier)
	}

	// 5. Explicit RateCard.Tiers is validated, sorted, and applied.
	tieredOverride := ResolveModelRates(&RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  int64Ptr(1_000_000),
		OutputMicrodollarsPer1M: int64Ptr(2_000_000),
		Tiers: []PriceTier{
			{AboveTokens: 200_000, InputMicrodollarsPer1M: int64Ptr(3_000_000), OutputMicrodollarsPer1M: int64Ptr(6_000_000)},
		},
	}, nil, "custom", "custom-tiered")
	mic, _, pending, tier = ComputeMicrodollarsWithTier(tieredOverride, Usage{
		"input_tokens":  250_000,
		"output_tokens": 1_000,
	})
	if pending || mic == nil || *mic != 756_000 || tier != 200_000 {
		t.Fatalf("tiered RateCard settlement mismatch: mic=%v pending=%v tier=%d", mic, pending, tier)
	}

	// 6. INV-03 on tiers: missing cache_read in active tier stays unknown when cache_read_tokens > 0.
	aggRates := ResolveModelRates(nil, cat, "aggregator", "tier-missing-cache")
	mic, _, pending, tier = ComputeMicrodollarsWithTier(aggRates, Usage{
		"input_tokens":      180_000,
		"cache_read_tokens": 30_000,
		"output_tokens":     1_000,
	})
	if !pending || mic != nil || tier != 200_000 {
		t.Fatalf("expected unknown/costPending when active tier omits cache_read and cache_read_tokens > 0: mic=%v pending=%v tier=%d", mic, pending, tier)
	}
}

func TestToolCatalogBackedMeterNeverFabricatesZeroWhenCatalogUnpriced(t *testing.T) {
	m, err := manifest.LoadFile(filepath.Join("..", "..", "plugins", "tool", "openai-image.yaml"))
	if err != nil {
		t.Fatalf("load openai-image.yaml: %v", err)
	}
	cat := catalog.New()
	cat.SetModels("openai", catalog.Model{ID: "gpt-image-2", Name: "gpt-image-2"})

	dims := Price(m, cat, "gpt-image-2", Usage{"input_tokens": 120, "output_tokens": 4000, "output_image": 1, "pixels": 1024 * 1024})
	if len(dims) == 0 {
		t.Fatal("expected non-empty meter dimensions")
	}
	for _, d := range dims {
		if d.PriceStatus != "unknown" || d.Currency != "" || d.Cost != 0 {
			t.Fatalf("unpriced catalog-backed tool dim must stay PriceStatus=unknown (never settled $0): %+v", d)
		}
	}
}
