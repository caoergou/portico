package meter

import (
	"errors"
	"maps"
	"testing"
	"time"
)

func TestEstimatedCostRoundTrip(t *testing.T) {
	stored, _ := openSpendLedger(t)
	for name, ledger := range map[string]*Ledger{"memory": New(), "sqlite": stored} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			at := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
			amount := int64(47)
			for _, tc := range []struct {
				id            string
				mark, pending bool
			}{
				{"estimated", true, false}, {"reported", false, false}, {"unknown", true, true},
			} {
				r := Row{RequestID: "direct-" + tc.id, User: "alice", Capability: "model:x", Time: at, Status: "aborted",
					Microdollars: &amount, Currency: "USD", PriceSource: "rate_card", CostEstimated: tc.mark, CostPending: tc.pending}
				if err := ledger.Record(r); err != nil {
					t.Fatal(err)
				}
				intent := AttemptIntent{RequestID: tc.id, UserID: r.User, Capability: r.Capability, CreatedAt: at}
				id, err := ledger.BeginAttempt(ctx, intent)
				if err != nil {
					t.Fatal(err)
				}
				s := AttemptSettlement{ID: id, Status: r.Status, Microdollars: &amount, Currency: r.Currency,
					PriceSource: r.PriceSource, CostEstimated: tc.mark, CostPending: tc.pending}
				if err := ledger.SettleAttempt(ctx, s); err != nil {
					t.Fatal(err)
				}
				want := tc.mark && !tc.pending
				if RecordedRow(r).CostEstimated != want || RecordedSettlement(intent, s).CostEstimated != want {
					t.Errorf("%s: immediate receipt lost estimate state", tc.id)
				}
				s.CostEstimated = !tc.mark
				if err := ledger.SettleAttempt(ctx, s); !errors.Is(err, ErrAttemptAlreadySettled) {
					t.Fatalf("repeat settlement: %v", err)
				}
				for _, request := range []string{tc.id, r.RequestID} {
					history, err := ledger.QueryHistory(ctx, UsageFilter{RequestID: request})
					if err != nil || len(history) != 1 || history[0].RequestID != request {
						t.Fatalf("%s: history %v, %v", request, history, err)
					}
					ev := history[0]
					if ev.CostEstimated != want || ev.CostPending != tc.pending || ev.Status != r.Status ||
						(tc.pending && ev.Microdollars != nil) || (!tc.pending && (ev.Microdollars == nil || *ev.Microdollars != amount || ev.Currency != "USD")) ||
						EventRow(ev).CostEstimated != want || VerdictRow(ev, false).CostEstimated != want {
						t.Errorf("%s: wrong estimate or amount: %+v", request, ev)
					}
				}
			}
			counts := map[string]int{}
			check := func(view string, r Row) {
				t.Helper()
				// The reduced cost reader does not select request IDs.
				if r.RequestID != "" && r.CostEstimated != (r.RequestID == "estimated" || r.RequestID == "direct-estimated") {
					t.Errorf("%s/%s: estimated=%t", view, r.RequestID, r.CostEstimated)
				}
				if r.CostEstimated {
					if n, currency, ok := r.SettledAmount(); !ok || n != amount || currency != "USD" {
						t.Errorf("%s: estimated amount %d %q, settled=%t", view, n, currency, ok)
					}
					counts[view]++
				}
			}
			var refs []RowRef
			if err := ledger.EachCost(ctx, UsageFilter{}, false, func(r Row) { check("cost", r) }); err != nil {
				t.Fatal(err)
			}
			if err := ledger.EachOutline(ctx, UsageFilter{Evidence: true}, func(ref RowRef, r Row) {
				check("outline", r)
				refs = append(refs, ref)
			}); err != nil {
				t.Fatal(err)
			}
			if err := ledger.VisitRequestEvents(ctx, at, at, func(r Row) { check("events", r) }); err != nil {
				t.Fatal(err)
			}
			rows, err := ledger.Rows(ctx, refs)
			if err != nil || len(rows) != 6 {
				t.Fatalf("full rows: %d, %v", len(rows), err)
			}
			for _, r := range rows {
				check("full", r)
			}
			if !maps.Equal(counts, map[string]int{"cost": 2, "outline": 2, "events": 2, "full": 2}) {
				t.Errorf("estimated request counts: %v", counts)
			}
		})
	}
}

func TestUnknownAmountCannotBeEstimated(t *testing.T) {
	negative, amount := int64(-1), int64(47)
	for _, s := range []AttemptSettlement{
		{Status: "unknown", Microdollars: &amount},
		{Status: "pending", Microdollars: &amount},
		{Status: "aborted", PriceSource: "unknown", Microdollars: &amount},
		{Status: "aborted", Currency: "US$", Microdollars: &amount},
		{Status: "aborted", OutputTokens: &negative, Microdollars: &amount},
		{Status: "aborted", Microdollars: &negative},
		{Status: "aborted"},
	} {
		s.CostEstimated = true
		if RecordedSettlement(AttemptIntent{}, s).CostEstimated {
			t.Errorf("invalid settlement marked estimated: %+v", s)
		}
	}
}
