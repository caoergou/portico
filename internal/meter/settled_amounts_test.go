package meter_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

// A settled request keeps its amount, its exchange rate and the rule that priced
// it when the price or the rate changes later, in the history, in the export and
// in the total of the month.
func TestSettledAmountsStayWhenPricesAndRatesChange(t *testing.T) {
	ctx := context.Background()
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ledger, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })

	micros := func(n int64) *int64 { return &n }
	settle := func(request, version, tier string, at time.Time, rates pricing.ResolvedRates, u pricing.Usage, bps int64, share int) int64 {
		t.Helper()
		id, err := ledger.BeginAttempt(ctx, meter.AttemptIntent{RequestID: request, UserID: "alice", KeyID: "key-1", Capability: "model:m",
			Plugin: "p", RequestedModel: "tollarch/coding", UpstreamModel: "m", Protocol: "anthropic", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		native, dims, pending, above := pricing.ComputeMicrodollarsWithTier(rates, u)
		if pending || native == nil {
			t.Fatalf("%s has no price", request)
		}
		in, out, read, write := meter.TokenCounts(dims)
		settled := *native * bps / 10_000
		if err := ledger.SettleAttempt(ctx, meter.AttemptSettlement{ID: id, Status: "ok", InputTokens: in, OutputTokens: out, CacheReadTokens: read, CacheWriteTokens: write,
			Microdollars: &settled, Currency: "USD", PriceSource: string(rates.Source), Dims: dims, ContextTierApplied: above, SettledAt: at.Add(time.Second),
			NativeCurrency: rates.Currency, NativeCostMicros: *native, FXRateBps: bps, SettledCostMicros: settled,
			PricingVersion: version, BilledServiceTier: tier, OrgShareBps: share}); err != nil {
			t.Fatal(err)
		}
		return settled
	}
	read := func(request string) (meter.LedgerEvent, access.LedgerEvent) {
		t.Helper()
		rows, err := ledger.QueryHistory(ctx, meter.UsageFilter{RequestID: request})
		if err != nil || len(rows) != 1 {
			t.Fatalf("history of %s: %d rows, %v", request, len(rows), err)
		}
		var exported []access.LedgerEvent
		if err := st.VisitExportRows(ctx, access.UsageFilter{RequestID: request}, func(ev access.LedgerEvent) error {
			exported = append(exported, ev)
			return nil
		}); err != nil || len(exported) != 1 {
			t.Fatalf("export of %s: %d rows, %v", request, len(exported), err)
		}
		return rows[0], exported[0]
	}
	month := func() int64 {
		t.Helper()
		sum, err := ledger.MonthlySpend("alice", "2026-12")
		if err != nil {
			t.Fatal(err)
		}
		return int64(sum.Cost["USD"]*1_000_000 + 0.5)
	}

	old := pricing.ResolvedRates{Source: pricing.SourceCatalog, Currency: "CNY", InputMicrodollarsPer1M: micros(2_000_000), OutputMicrodollarsPer1M: micros(10_000_000),
		CacheReadMicrodollarsPer1M: micros(200_000), CacheWriteMicrodollarsPer1M: micros(2_500_000),
		Tiers: []pricing.PriceTier{{AboveTokens: 100_000, InputMicrodollarsPer1M: micros(4_000_000), OutputMicrodollarsPer1M: micros(20_000_000),
			CacheReadMicrodollarsPer1M: micros(400_000), CacheWriteMicrodollarsPer1M: micros(5_000_000)}}}
	// 116,000 tokens go in, so the prices above 100,000 hold: 80,000 + 100,000 + 36,000 + 30,000.
	first := settle("before", "v1", "priority", time.Date(2026, 12, 10, 9, 30, 0, 0, time.UTC), old,
		pricing.Usage{"input_tokens": 20_000, "output_tokens": 5_000, "cache_read_tokens": 90_000, "cache_write_tokens": 6_000}, 1_400, 7_500)
	if first != 34_440 || month() != first {
		t.Fatalf("settled %d, month %d", first, month())
	}
	history, export := read("before")
	for where, row := range map[string]meter.LedgerEvent{"history": history, "export": meter.LedgerEvent(export)} {
		if row.PricingVersion != "v1" || row.BilledServiceTier != "priority" || row.ContextTierApplied != 100_000 || row.OrgShareBps != 7_500 ||
			row.NativeCurrency != "CNY" || row.NativeCostMicros != 246_000 || row.FXRateBps != 1_400 || row.SettledCostMicros != first ||
			row.Microdollars == nil || *row.Microdollars != first {
			t.Fatalf("settled record in the %s: %+v", where, row)
		}
	}

	dearer := old
	dearer.InputMicrodollarsPer1M, dearer.OutputMicrodollarsPer1M, dearer.Tiers = micros(12_000_000), micros(60_000_000), nil
	second := settle("after", "v2", "standard", time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC), dearer,
		pricing.Usage{"input_tokens": 1_000, "output_tokens": 1_000}, 1_500, 10_000)
	if second != 10_800 || month() != first+second {
		t.Errorf("settled %d, month %d", second, month())
	}
	if h, x := read("before"); !reflect.DeepEqual(h, history) || !reflect.DeepEqual(x, export) {
		t.Errorf("the earlier record changed:\n%+v\n%+v\n%+v\n%+v", history, h, export, x)
	}
}
