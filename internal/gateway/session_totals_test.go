package gateway

import (
	"encoding/json"
	"maps"
	"math"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func addSessionEvent(t *testing.T, s *sessionTotals, ev meter.LedgerEvent) sessionCharge {
	t.Helper()
	step, err := s.add(ev)
	if err != nil {
		t.Fatal(err)
	}
	return step
}

func TestSessionTotalsCountEachSettlementOnce(t *testing.T) {
	var s sessionTotals
	large, small := int64(1<<53+1), int64(2)
	const success = `{"connection_id":"private-B","status":"ok","stream":true,"latency_ms":100,"first_byte_ms":30,"dims":[{"dim":"output_tokens","quantity":1,"currency":"USD","unit_price":0.000002}]}`
	row := meter.LedgerEvent{RequestID: "paid", Status: "ok", PriceSource: "rate_card", Microdollars: &small, Currency: "usd", LatencyMS: 200,
		AttemptsJSON: `[{"connection_id":"private-A","status":"error"},{"connection_id":"private-A","status":"error"},` + success + `]`,
		SkippedJSON:  `[{"deployment_id":"private-standby"}]`, ErrorCode: "private-error"}
	step := addSessionEvent(t, &s, row)
	if step.CostPending || step.Microdollars == nil || *step.Microdollars != 2 || step.Currency != "USD" || step.Retries != 2 || step.Failovers != 1 {
		t.Fatalf("standby settlement %+v", step)
	}
	addSessionEvent(t, &s, meter.LedgerEvent{RequestID: "billed-failure", Status: "failed", PriceSource: "catalog", Microdollars: &large, Currency: "USD", LatencyMS: 3})
	addSessionEvent(t, &s, meter.LedgerEvent{RequestID: "other", Status: "succeeded", PriceSource: "dims", Microdollars: &small, Currency: "EUR", AttemptsJSON: "[" + strings.Replace(success, "30", "0", 1) + "]"})
	s.finish()
	if s.Requests != 3 || s.Errors != 1 || s.Retries != 2 || s.Failovers != 1 || s.LatencyMS != 203 || s.TTFTP50 == nil || *s.TTFTP50 != 0 ||
		!maps.Equal(s.CostMicrodollars, map[string]int64{"USD": large + 2, "EUR": 2}) ||
		!maps.Equal(s.MostExpensiveRequestID, map[string]string{"USD": "billed-failure", "EUR": "other"}) {
		t.Fatalf("summary %+v", s)
	}
	data, err := json.Marshal([]any{s, step})
	if err != nil || strings.Contains(string(data), "private") || strings.Contains(string(data), "attempts") || strings.Contains(string(data), "dims") {
		t.Fatalf("unexpected projection %s (%v)", data, err)
	}
}

func TestSessionTotalsUnknownAndExplicitFree(t *testing.T) {
	var s sessionTotals
	for _, ev := range []meter.LedgerEvent{
		{Status: "pending", PriceSource: "unknown"},
		{Status: "error", PriceSource: "unknown", DimsJSON: `[{"dim":"input_tokens","quantity":3,"price_status":"unknown"}]`},
		{Status: "unknown", PriceSource: "catalog", Microdollars: new(int64), Currency: "USD", CostPending: true},
	} {
		if step := addSessionEvent(t, &s, ev); !step.CostPending || step.Microdollars != nil {
			t.Fatalf("invented charge %+v", step)
		}
	}
	step := addSessionEvent(t, &s, meter.LedgerEvent{Status: "denied", PriceSource: priceNoEgress, Microdollars: new(int64)})
	if step.CostPending || step.Charge != chargeNotBilled || step.Microdollars != nil || step.Currency != "" || s.CostMicrodollars != nil {
		t.Fatalf("imported denial %+v", step)
	}
	// A refusal never had a cost, so it is no request with an unknown one.
	for _, code := range []string{ErrUnpricedModel.Error(), access.ErrBudget.Error(), "principal_rate_limited"} {
		if step := addSessionEvent(t, &s, meter.LedgerEvent{Status: "denied", ErrorCode: code, CostPending: true}); step.CostPending || step.Charge != chargeNotBilled || step.Microdollars != nil {
			t.Fatalf("refusal %s: %+v", code, step)
		}
	}
	// A model call that failed before any provider was called is not billed and not pending.
	unsentStep := addSessionEvent(t, &s, meter.LedgerEvent{Status: "error", Capability: "model:m", ErrorCode: model.ErrRequestTranslation.Error(), PriceSource: "unknown", CostPending: true})
	if unsentStep.CostPending || unsentStep.Charge != chargeNotBilled || unsentStep.Microdollars != nil {
		t.Fatalf("unsent step %+v", unsentStep)
	}
	addSessionEvent(t, &s, meter.LedgerEvent{RequestID: "free", Status: "ok", PriceSource: "catalog", Microdollars: new(int64), Currency: "USD"})
	s.finish()
	if s.Denied != 4 || s.Errors != 2 || s.PendingCostRows != 3 || s.UnpricedRows != 1 || !maps.Equal(s.CostMicrodollars, map[string]int64{"USD": 0}) ||
		s.MostExpensiveRequestID["USD"] != "free" || s.CacheInputFraction != nil || s.CacheSavingsMicrodollars != nil || s.TTFTP50 != nil {
		t.Fatalf("summary %+v", s)
	}
}

func TestSessionTotalsPairedCacheEvidence(t *testing.T) {
	var s sessionTotals
	const input = `{"dim":"input_tokens","currency":"USD","unit_price":0.00000025,"quantity":3}`
	const read = `{"dim":"cache_read_tokens","currency":"USD","price_status":"known","unit_price":0,"quantity":1}`
	const pair = `[` + input + `,` + read + `]`
	addSessionEvent(t, &s, meter.LedgerEvent{AttemptsJSON: `[{"dims":[` + input + `]},{"dims":[` + read + `]}]`, DimsJSON: pair})
	s.finish()
	if s.CacheInputFraction != nil || s.CacheSavingsMicrodollars != nil || s.CacheSavingsPending != 1 {
		t.Fatalf("paired across attempts %+v", s)
	}
	addSessionEvent(t, &s, meter.LedgerEvent{AttemptsJSON: `[{"dims":` + pair + `}]`, DimsJSON: pair})
	addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: pair})
	addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: strings.ReplaceAll(strings.Replace(pair, "0.00000025", "0.000003", 1), "USD", "EUR")})
	addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: strings.ReplaceAll(strings.Replace(pair, "0.00000025", "0", 1), "USD", "CNY")})
	addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: strings.Replace(pair, `"unit_price":0,`, "", 1)})
	addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: strings.Replace(pair, "known", "unknown", 1)})
	addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: strings.Replace(pair, "USD", "CNY", 1)})
	s.finish()
	if s.CacheReports != 8 || s.CacheInputReports != 7 || s.CacheInputFraction == nil || *s.CacheInputFraction != 0.25 || s.CacheSavingsPending != 4 ||
		!maps.Equal(s.CacheSavingsMicrodollars, map[string]int64{"USD": 1, "EUR": 3, "CNY": 0}) {
		t.Fatalf("cache %+v", s)
	}
}

func TestSessionTotalsMissingRatesAndReportedZero(t *testing.T) {
	var s sessionTotals
	input := int64(8)
	addSessionEvent(t, &s, meter.LedgerEvent{Status: "ok", InputTokens: &input, CacheReadTokens: new(int64)})
	s.finish()
	if s.CacheInputFraction == nil || *s.CacheInputFraction != 0 || s.CacheSavingsPending != 1 || s.CacheSavingsMicrodollars != nil {
		t.Fatalf("cache columns %+v", s)
	}
}

func TestSessionTotalsCorruptionAndOverflow(t *testing.T) {
	var s sessionTotals
	for _, bad := range []meter.LedgerEvent{{DimsJSON: "broken"}, {AttemptsJSON: "broken"}} {
		if _, err := s.add(bad); err == nil || s.Requests != 0 {
			t.Fatal("counted corrupt record")
		}
	}
	maximum := int64(math.MaxInt64)
	for range 2 {
		addSessionEvent(t, &s, meter.LedgerEvent{Status: "ok", Microdollars: &maximum, Currency: "USD", PriceSource: "catalog", LatencyMS: maximum})
	}
	if s.CostMicrodollars["USD"] != maximum || s.LatencyMS != maximum {
		t.Fatalf("overflow %+v", s)
	}
}

func TestSessionStepSaysThatTheClientLeft(t *testing.T) {
	for _, c := range []struct {
		status, code, attempts, want string
	}{
		{"error", "", `[{"status":"error","ended_by":"client"}]`, "canceled"},
		{"aborted", "", `[{"status":"error"}]`, "canceled"},
		{"error", "", `[{"status":"error","ended_by":"provider"}]`, ""},
		{"ok", "", `[{"status":"error","ended_by":"client"},{"status":"ok"}]`, ""},
		{"denied", "key_budget_exceeded", "", "key_budget_exceeded"},
	} {
		var s sessionTotals
		if step := addSessionEvent(t, &s, meter.LedgerEvent{Status: c.status, ErrorCode: c.code, AttemptsJSON: c.attempts}); step.Reason != c.want {
			t.Errorf("%s %s: reason %q, want %q", c.status, c.attempts, step.Reason, c.want)
		}
	}
}
