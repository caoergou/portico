package meter

import "testing"

func mustRecent(t *testing.T, l *Ledger, user string, n int) []Row {
	t.Helper()
	rows, err := l.Recent(user, n)
	if err != nil {
		t.Fatalf("Recent(%q, %d): %v", user, n, err)
	}
	return rows
}

func mustMonthlySpend(t *testing.T, l *Ledger, user, month string) CostSummary {
	t.Helper()
	summary, err := l.MonthlySpend(user, month)
	if err != nil {
		t.Fatalf("MonthlySpend(%q, %q): %v", user, month, err)
	}
	return summary
}

func mustTotals(t *testing.T, l *Ledger, user string, byUser, byCapability bool) []Total {
	t.Helper()
	totals, err := l.Totals(user, byUser, byCapability)
	if err != nil {
		t.Fatalf("Totals(%q, %t, %t): %v", user, byUser, byCapability, err)
	}
	return totals
}

func mustEach(t *testing.T, l *Ledger, fn func(Row)) {
	t.Helper()
	if err := l.Each(fn); err != nil {
		t.Fatalf("Each: %v", err)
	}
}
