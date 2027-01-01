package meter

import (
	"encoding/json"
	"testing"
	"time"
)

func TestEstimatedRequestsInSpend(t *testing.T) {
	stored, _ := openSpendLedger(t)
	for name, l := range map[string]*Ledger{"memory": New(), "SQLite": stored} {
		t.Run(name, func(t *testing.T) {
			at := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
			for _, status := range []string{"aborted", "failed", "error", "unknown"} {
				amount := int64(1000)
				if status == "error" {
					amount = 0
				}
				if err := l.Record(Row{Time: at, User: "bob", RequestID: status, Status: status, Capability: "model:demo",
					CostEstimated: true, Microdollars: &amount, PriceSource: "rate_card", Currency: "CNY"}); err != nil {
					t.Fatal(err)
				}
			}
			summary, err := l.MonthlySpend("bob", "2026-12")
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(summary)
			if err != nil {
				t.Fatal(err)
			}
			var counts struct {
				Estimated int `json:"estimated_requests"`
			}
			if err := json.Unmarshal(raw, &counts); err != nil || counts.Estimated != 3 || summary.PendingCostRows != 1 || roundedCostMicros(summary.Cost["CNY"]) != 2000 {
				t.Errorf("monthly spend: %s, %v", raw, err)
			}
		})
	}
}

func TestEstimatedUsageGroupsRespectPrincipalFilter(t *testing.T) {
	stored, _ := openSpendLedger(t)
	for name, ledger := range map[string]*Ledger{"memory": New(), "SQLite": stored} {
		t.Run(name, func(t *testing.T) {
			for _, user := range []string{"bob", "carol"} {
				for _, code := range []string{"EUR", "USD"} {
					amount := int64(350)
					if err := ledger.Record(Row{Time: time.Now().UTC(), User: user, RequestID: user + code, Status: "aborted", Capability: "model:demo",
						RequestedModel: "demo", ChannelID: "provider", CostEstimated: code == "EUR", Microdollars: &amount, Currency: code, PriceSource: "rate_card"}); err != nil {
						t.Fatal(err)
					}
				}
			}
			sum, err := ledger.AggregateUsage(t.Context(), UsageFilter{UserIDs: []string{"bob"}})
			if err != nil || len(sum.ByPrincipal) != 1 || sum.ByPrincipal["carol"] != nil {
				t.Fatalf("principal filter: %+v, %v", sum, err)
			}
			for _, b := range []*UsageAggregateBucket{&sum.Total, sum.ByPrincipal["bob"], sum.ByModel["demo"], sum.ByChannel["provider"]} {
				if b == nil || b.EstimatedRequests != 1 || b.RequestCount != 2 || b.MicrosByCurrency["EUR"] != 350 || b.MicrosByCurrency["USD"] != 350 {
					t.Errorf("estimated totals after filtering: %+v", b)
				}
			}
		})
	}
}
