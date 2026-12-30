package pricing

import (
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
)

// Prices: https://help.aliyun.com/zh/model-studio/context-cache (read 2026-12-23).
func TestModelStudioCachePrices(t *testing.T) {
	cat := catalog.NewEmbedded()
	usage := Usage{"input_tokens": 1_000, "cache_write_tokens": 2_000, "cache_read_tokens": 100_000, "output_tokens": 1_000}
	half := int64(5_000)
	for _, tc := range []struct {
		name, model string
		factor      *int64
		explicit    bool
		read, micro int64
	}{
		{"implicit read costs 20% of input", "qwen3.7-plus", nil, false, 44_160, 6_070},
		{"explicit read costs 10% of input", "qwen3.7-plus", nil, true, 22_080, 3_862},
		{"account discount applies to an explicit read", "qwen3.7-plus", &half, true, 11_040, 1_931},
		{"a documented exception keeps its catalog price", "qwen3.8-flash", nil, true, 14_844, 2_375},
	} {
		rates := Resolve(Request{Catalog: cat, CatalogID: "alibaba-cn", Model: tc.model, Policy: AccountBillingPolicy{CostFactorBPS: tc.factor}})
		if tc.explicit {
			rates = rates.WithExplicitCache(true, false)
		}
		micro, _, pending := ComputeMicrodollars(rates, usage)
		if pending || micro == nil || *micro != tc.micro || *rates.CacheReadMicrodollarsPer1M != tc.read {
			t.Errorf("%s: micro=%v pending=%v rates=%+v", tc.name, micro, pending, rates)
		}
	}

	// A context tier has its own input rate, so its explicit read follows that rate.
	base := CatalogReferenceRates(cat, "alibaba-cn", "qwen3.7-plus")
	tiered := base.WithExplicitCache(true, false)
	if len(tiered.Tiers) != 1 || *tiered.Tiers[0].CacheReadMicrodollarsPer1M != 66_080 || *base.Tiers[0].CacheReadMicrodollarsPer1M != 132_160 {
		t.Errorf("tiers: explicit=%+v base=%+v", tiered.Tiers, base.Tiers)
	}

	// Prices the catalog lacks are filled, so these requests do not end up without a cost.
	for model, u := range map[string]Usage{
		"deepseek-v4-pro": {"input_tokens": 28, "cache_read_tokens": 256, "output_tokens": 60},
		"kimi-k3.1-pro":   {"input_tokens": 28, "cache_write_tokens": 2_000, "output_tokens": 60},
		"qwen3.5-plus":    {"input_tokens": 28, "cache_write_tokens": 2_000, "output_tokens": 60},
	} {
		if micro, dims, pending := ComputeMicrodollars(CatalogReferenceRates(cat, "alibaba-cn", model), u); pending || micro == nil {
			t.Errorf("%s has no cost: %+v", model, dims)
		}
	}

	// An operator's own price is exact and never adjusted.
	card := &RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(100)), OutputMicrodollarsPer1M: new(int64(100)), CacheReadMicrodollarsPer1M: new(int64(70))}
	if r := ResolveModelRates(card, cat, "alibaba-cn", "qwen3.7-plus").WithExplicitCache(true, true); *r.CacheReadMicrodollarsPer1M != 70 {
		t.Errorf("rate card was changed: %+v", r)
	}

	kimi := CatalogReferenceRates(cat, "alibaba-cn", "kimi-k3.1-pro")
	if five, hour := kimi.WithExplicitCache(true, false), kimi.WithExplicitCache(true, true); *five.CacheWriteMicrodollarsPer1M != *kimi.InputMicrodollarsPer1M ||
		*hour.CacheWriteMicrodollarsPer1M != 2**kimi.InputMicrodollarsPer1M {
		t.Errorf("one-hour write: five=%+v hour=%+v", five, hour)
	}

	cny := Resolve(Request{Catalog: cat, CatalogID: "alibaba-cn", Model: "deepseek-v4-pro", Policy: AccountBillingPolicy{PreferredCurrency: "CNY"}})
	micro, _, pending := ComputeMicrodollars(cny, Usage{"input_tokens": 1_000, "cache_read_tokens": 1_000, "output_tokens": 1_000})
	if cny.Currency != "CNY" || pending || micro == nil || *micro != 12_000+1_000+24_000 {
		t.Errorf("CNY price: micro=%v pending=%v rates=%+v", micro, pending, cny)
	}
}
