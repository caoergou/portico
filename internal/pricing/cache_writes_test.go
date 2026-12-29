package pricing

import (
	"math"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/manifest"
)

// https://platform.claude.com/docs/en/about-claude/pricing (2026-12-29).
// One hour costs twice the input rate. Cache writes count once for context.
func TestAnthropicCacheWriteRates(t *testing.T) {
	cat := catalog.NewEmbedded()
	const id = "claude-sonnet-4-6"
	base := CatalogReferenceRates(cat, "anthropic", id)
	if base.CacheWrite1hBps != 20_000 {
		t.Fatal("missing one-hour rule")
	}
	u := Usage{"input_tokens": 700, "output_tokens": 100, "cache_read_tokens": 200, "cache_write_tokens": 100000, Write5m: 75000, Write1h: 25000}
	totalOnly := Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 100000}
	if c, _, pending := ComputeMicrodollars(base.WithExplicitCache(true, true), totalOnly); c != nil || !pending {
		t.Fatal("a request marker cannot replace the missing receipt split")
	}
	if c, _, pending := ComputeMicrodollars(base, totalOnly); c != nil || !pending {
		t.Error("a tool breakpoint can select either duration even without a detected marker")
	}
	half := int64(5000)
	deal := Resolve(Request{Catalog: cat, CatalogID: "anthropic", Model: id, Policy: AccountBillingPolicy{CostFactorBPS: &half}})
	off := base
	off.OffPeak = &catalog.OffPeakSchedule{InputBps: 5000, OutputBps: 5000, Peak: []catalog.PeakHours{{Days: []string{"mon"}, EndMinuteUTC: 60}}}
	free := Resolve(Request{Catalog: cat, CatalogID: "anthropic", Model: id, Policy: AccountBillingPolicy{Mode: BillingFreePool}})
	for _, tc := range []struct {
		name string
		r    ResolvedRates
		want int64
	}{
		{"no request marker", base, 434910},
		{"hour marker", base.WithExplicitCache(true, true), 434910},
		{"factor", deal.WithExplicitCache(true, true), 217455},
		{"off peak", off.WithExplicitCache(true, true).At(time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)), 217455},
		{"free pool", free, 0},
	} {
		cost, dims, pending := ComputeMicrodollars(tc.r, u)
		if pending || cost == nil || *cost != tc.want || len(dims) != 4 || dims[3].Quantity != 100000 || dims[3].CacheWrite == nil {
			t.Errorf("%s: cost=%v pending=%v dims=%+v", tc.name, cost, pending, dims)
		}
	}
	// A manifest with a catalog price can receive either duration.
	m := &manifest.Manifest{Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "anthropic"}, Meter: []manifest.MeterDim{{Dim: "tokens", Price: manifest.Price{From: "catalog"}}}}
	if got := ModelBoundRates(m, cat, id, 100900)["cache_write_tokens"]; got < 6 {
		t.Fatalf("hold per million %v", got)
	}
	if ds := Price(m, cat, id, totalOnly); len(ds) != 3 || ds[2].PriceStatus != "unknown" {
		t.Fatalf("manifest mistook a total for a duration: %+v", ds)
	}
	if ds := Price(m, cat, id, u); len(ds) != 4 || ds[3].CacheWrite == nil || ds[3].CacheWrite.OneHourTokens != 25000 {
		t.Fatalf("manifest lost breakdown: %+v", ds)
	}
}

func TestCacheWriteBreakdownBoundaries(t *testing.T) {
	p := func(n int64) *int64 { return &n }
	base := ResolvedRates{Source: SourceCatalog, Currency: "USD", InputMicrodollarsPer1M: p(2_000_000), OutputMicrodollarsPer1M: p(1), CacheWriteMicrodollarsPer1M: p(250_000), CacheWrite1hMicrodollarsPer1M: p(250_000)}
	known := Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 2, Write5m: 1, Write1h: 1}
	// The two quarters of a microdollar round together.
	if got, _, pending := ComputeMicrodollars(base, known); pending || got == nil || *got != 1 {
		t.Fatal("rounded before summing")
	}
	for _, tc := range []struct {
		key   string
		value float64
	}{{"cache_write_tokens", 3}, {Write5m, -1}, {Write1h, 1.5}, {Write5m, math.Inf(1)}, {Write1h, 1 << 53}} {
		copy := known[tc.key]
		known[tc.key] = tc.value
		if cost, _, pending := ComputeMicrodollars(base, known); !pending || cost != nil {
			t.Errorf("accepted invalid breakdown %s=%v", tc.key, tc.value)
		}
		known[tc.key] = copy
	}
	missing := base
	missing.CacheWriteMicrodollarsPer1M = nil
	if c, _, pending := ComputeMicrodollars(missing.WithExplicitCache(true, true), known); !pending || c != nil {
		t.Fatal("a known hour price covered missing five-minute price")
	}
	missing.CacheWriteMicrodollarsPer1M = p(0)
	if c, _, pending := ComputeMicrodollars(missing.WithExplicitCache(true, true), known); pending || c == nil || *c != 0 {
		t.Fatal("explicit zero is known")
	}
	single := base
	single.CacheWrite1hMicrodollarsPer1M = nil
	single.Source = SourceRateCard
	single.CacheWriteMicrodollarsPer1M = p(4_000_000)
	if c, _, pending := ComputeMicrodollars(single, known); pending || c == nil || *c != 8 {
		t.Fatal("a single custom rate applies to the full quantity")
	}
	single.Currency = "CNY"
	if _, ds, pending := ComputeMicrodollars(single, known); pending || ds[2].CacheWrite.RateCurrency != "CNY" {
		t.Error("the original write prices need their own currency")
	}
	partial := Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 2, Write1h: 1}
	if c, dims, pending := ComputeMicrodollars(single, partial); pending || c == nil || *c != 8 || dims[2].CacheWrite != nil {
		t.Error("a partial breakdown cannot invalidate a single rate or imply an unreported duration")
	}
	base.Tiers = []PriceTier{{AboveTokens: 2, InputMicrodollarsPer1M: p(4_000_000), OutputMicrodollarsPer1M: p(1), CacheWriteMicrodollarsPer1M: p(2_000_000)}}
	hour := base.WithExplicitCache(true, true)
	if c, _, pending, tier := ComputeMicrodollarsWithTier(hour, known); pending || c == nil || *c != 1 || tier != 0 {
		t.Fatal("counted writes twice for the threshold")
	}
	known["input_tokens"] = 1
	if c, _, pending, tier := ComputeMicrodollarsWithTier(hour, known); pending || c == nil || *c != 7 || tier != 2 {
		t.Fatal("expected 4 + 2 + 0.5 at tier 2")
	}
}
