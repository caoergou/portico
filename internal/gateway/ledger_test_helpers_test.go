package gateway

import (
	"testing"

	"github.com/caoergou/tollarch/internal/meter"
)

func mustLedgerRecent(t *testing.T, l *meter.Ledger, user string, n int) []meter.Row {
	t.Helper()
	rows, err := l.Recent(user, n)
	if err != nil {
		t.Fatalf("Ledger.Recent(%q, %d): %v", user, n, err)
	}
	return rows
}

func mustLedgerMonthlySpend(t *testing.T, l *meter.Ledger, user, month string) meter.CostSummary {
	t.Helper()
	summary, err := l.MonthlySpend(user, month)
	if err != nil {
		t.Fatalf("Ledger.MonthlySpend(%q, %q): %v", user, month, err)
	}
	return summary
}

func mustLedgerTotals(t *testing.T, l *meter.Ledger, user string, byUser, byCapability bool) []meter.Total {
	t.Helper()
	totals, err := l.Totals(user, byUser, byCapability)
	if err != nil {
		t.Fatalf("Ledger.Totals(%q, %t, %t): %v", user, byUser, byCapability, err)
	}
	return totals
}

func mustLedgerEach(t *testing.T, l *meter.Ledger, fn func(meter.Row)) {
	t.Helper()
	if err := l.Each(fn); err != nil {
		t.Fatalf("Ledger.Each: %v", err)
	}
}
