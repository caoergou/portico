package gateway

import (
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestProviderReviewCacheDimensions(t *testing.T) {
	e := newPriceEnv(t)
	for _, dim := range []string{"cache_write_tokens", "cache_read_tokens"} {
		p := changeImpact{providerChange: providerChange{Kind: "price", Before: quoteUSD(1, 2, 3), After: quoteUSD(4, 5, 6)}}
		p.Before.CacheWriteMicrosPer1M = new(int64(5))
		p.After.CacheWriteMicrosPer1M = new(int64(6))
		p.Before.CacheWrite1hMicrosPer1M = new(int64(10))
		p.After.ExplicitCacheReadMicrosPer1M = new(int64(1))
		p.prepare(nil, e.g, nil, nil)
		p.priceAttempt([]meter.Dim{{Dim: "input_tokens", Currency: "USD", Quantity: 1000}, {Dim: "output_tokens", Currency: "USD"}, {Dim: dim, Currency: "USD", Quantity: 10}})
		if p.Estimate != nil || !p.CacheUnknown {
			t.Errorf("guessed %s: %+v", dim, p.Estimate)
		}
	}
}

func TestProviderReviewBaseUsage(t *testing.T) {
	e := newPriceEnv(t)
	e.g.Ledger = meter.New()
	e.listed(quoteUSD(4, 5, 6))
	rows := e.g.channels.snapshot()
	for i := range rows {
		if rows[i].ConnectionID == "a" {
			rows[i].BaseModel = "a-deployment"
			rows[i].UpstreamModel = "custom"
		}
	}
	now := time.Now().UTC()
	dims := []meter.Dim{{Dim: "input_tokens", Quantity: 1000000, Currency: "USD"}, {Dim: "output_tokens", Currency: "USD"}}
	record := func(id string, a meter.Attempt, pending bool) {
		a.UpstreamModel = "custom"
		a.ConnectionID = "a"
		if err := e.g.Ledger.Record(meter.Row{Time: now, RequestID: id, User: "bob", Attempts: []meter.Attempt{a}, CostPending: pending}); err != nil {
			t.Fatal(err)
		}
	}
	record("ok", meter.Attempt{Status: "ok", Dims: dims}, false)
	record("refused", meter.Attempt{Status: "error", HTTPStatus: 429}, false)
	record("test", meter.Attempt{Test: true, Dims: dims}, false)
	reach, err := e.g.Access.GroupReach()
	if err != nil {
		t.Fatal(err)
	}
	read := func() changeImpact {
		items := []changeImpact{{providerChange: providerChange{Model: "a-deployment", Kind: "price", Source: "list", Before: quoteUSD(2, 5, 6), After: quoteUSD(4, 5, 6)}, connection: "a"}}
		items[0].prepare(rows, e.g, map[string]string{"eng": "Engineering", "unrelated": "Other"}, reach)
		if err := e.g.addChangeUsage(t.Context(), items, now); err != nil {
			t.Fatal(err)
		}
		return items[0]
	}
	p := read()
	if !p.Applies || len(p.Groups) != 1 || p.Groups[0] != "Engineering" || len(p.Callers) != 1 || p.Callers[0].Requests != 1 || p.Estimate == nil || p.Estimate.Difference != 2 {
		t.Errorf("base: %+v", p)
	}
	record("canceled", meter.Attempt{Status: "error", EndedBy: meter.EndedByClient}, true)
	if p := read(); p.Excluded != 1 || p.Estimate == nil || p.Estimate.Difference != 2 {
		t.Error("canceled request hid estimate")
	}
	if err := e.g.Ledger.Record(meter.Row{Time: now, RequestID: "aborted", Status: "aborted", CostPending: true, Attempts: []meter.Attempt{{ConnectionID: "a", UpstreamModel: "custom", Status: "error"}}}); err != nil {
		t.Fatal(err)
	}
	if p := read(); p.Excluded != 2 || p.Estimate == nil || p.Estimate.Difference != 2 {
		t.Error("aborted request hid estimate")
	}
	record("pending", meter.Attempt{Status: "ok", Dims: dims}, true)
	record("unknown", meter.Attempt{Status: "ok", Dims: []meter.Dim{{Dim: "input_tokens", PriceStatus: "unknown"}}}, false)
	record("partial", meter.Attempt{Status: "error", EndedBy: meter.EndedByClient, Dims: dims}, false)
	if p := read(); p.Excluded != 5 || p.Estimate == nil || p.Estimate.Difference != 2 {
		t.Fatal("unsettled requests must not change the known subtotal", p)
	}
	e.g.Ledger = meter.New()
	record("only", meter.Attempt{Status: "ok", Dims: dims}, true)
	if p := read(); p.Excluded != 1 || p.Estimate != nil || p.Reason != "usage" {
		t.Fatal("invented zero", p)
	}
	if err := e.g.Ledger.Record(meter.Row{Time: now, RequestID: "tier", BilledServiceTier: "priority", Attempts: []meter.Attempt{{ConnectionID: "a", UpstreamModel: "custom", Status: "ok", Dims: dims}}}); err != nil {
		t.Fatal(err)
	}
	if p := read(); p.Estimate != nil || p.Reason != "tier" {
		t.Fatal("guessed nonstandard price", p)
	}
}
