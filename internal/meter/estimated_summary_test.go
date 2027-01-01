package meter

import (
	"encoding/json"
	"strconv"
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

func TestEstimatedZeroSettlement(t *testing.T) {
	stored, _ := openSpendLedger(t)
	for name, ledger := range map[string]*Ledger{"memory": New(), "SQLite": stored} {
		t.Run(name, func(t *testing.T) {
			for _, status := range []int{200, 429} {
				ctx := t.Context()
				intent := AttemptIntent{UserID: "bob", Capability: "model:demo", CreatedAt: time.Now().UTC(), RequestID: strconv.Itoa(status)}
				id, err := ledger.BeginAttempt(ctx, intent)
				if err != nil {
					t.Fatal(err)
				}
				s := AttemptSettlement{ID: id, Status: "error", CostEstimated: true, Microdollars: new(int64), Currency: "USD", PriceSource: "rate_card",
					Attempts: []Attempt{{HTTPStatus: status, Status: "error"}}}
				if status == 200 {
					s.Dims = []Dim{{Dim: "output_tokens", Quantity: 1, PriceStatus: "known", Currency: "USD"}}
					s.Attempts[0].Dims = s.Dims
				}
				if err := ledger.SettleAttempt(ctx, s); err != nil {
					t.Fatal(err)
				}
				ev := RecordedSettlement(intent, s)
				rows, err := ledger.QueryHistory(ctx, UsageFilter{RequestID: intent.RequestID})
				if err != nil || len(rows) != 1 {
					t.Fatalf("read %d rows: %v", len(rows), err)
				}
				for _, got := range []LedgerEvent{ev, rows[0]} {
					if got.CostEstimated != (status == 200) || got.CostPending || got.Microdollars == nil || *got.Microdollars != 0 {
						t.Errorf("HTTP %d: estimated=%t pending=%t amount=%v", status, got.CostEstimated, got.CostPending, got.Microdollars)
					}
				}
			}
		})
	}
}

func TestEstimatedZeroNeedsOutputAfterRefusal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		firstByte *int64
		want      bool
	}{
		{"inline refusal", nil, false},
		{"interrupted after output", new(int64), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := Attempt{Status: "error", HTTPStatus: 200, FailureClass: "overloaded", FirstByteMS: tc.firstByte}
			r := Row{Status: "error", Capability: "model:m", Microdollars: new(int64), PriceSource: "rate_card", Currency: "USD", CostEstimated: true, Attempts: []Attempt{a}}
			s := AttemptSettlement{Status: r.Status, Microdollars: r.Microdollars, PriceSource: r.PriceSource, Currency: r.Currency, CostEstimated: true, Attempts: r.Attempts}
			// A direct record with no quantities on a 200 stays pending.
			if direct := RecordedRow(r); direct.CostEstimated || !direct.CostPending {
				t.Errorf("incomplete direct record: estimated=%t pending=%t", direct.CostEstimated, direct.CostPending)
			}
			ev := RecordedSettlement(AttemptIntent{Capability: r.Capability}, s)
			if ev.CostEstimated != tc.want || ev.CostPending || ev.Microdollars == nil || *ev.Microdollars != 0 {
				t.Errorf("wrong zero verdict: estimated=%t pending=%t", ev.CostEstimated, ev.CostPending)
			}
		})
	}
}
