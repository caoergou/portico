package meter

import "testing"

// The filter for costs that a limit can miss selects the same events in memory as in SQL.
func TestCostPendingFilterInMemory(t *testing.T) {
	for name, c := range map[string]struct {
		ev   LedgerEvent
		want bool
	}{
		"without a cost": {LedgerEvent{Status: "ok", CostPending: true}, true},
		"settled":        {LedgerEvent{Status: "ok"}, false},
		"running":        {LedgerEvent{Status: "pending", CostPending: true}, false},
		"exempt":         {LedgerEvent{Status: "ok", CostPending: true, QuotaExempt: true}, false},
	} {
		if got := matchesFilter(c.ev, UsageFilter{CostPending: true}); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
