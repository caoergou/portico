package meter

import (
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// SQLite adds up a text as 0, which would make a total too low.
func TestDamagedAmountIsNotATotal(t *testing.T) {
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l := New()
	if err := l.AttachStore(st); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 12, 30, 0, 0, time.UTC)
	amount := int64(100)
	for _, id := range []string{"a", "b"} {
		row, err := l.BeginAttempt(t.Context(), AttemptIntent{RequestID: id, UserID: "alice", Capability: "model:echo", CreatedAt: at})
		if err != nil {
			t.Fatal(err)
		}
		if err := l.SettleAttempt(t.Context(), AttemptSettlement{ID: row, Status: "ok", Currency: "USD", Microdollars: &amount, PriceSource: "rate_card", SettledAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	if sum, err := l.AggregateUsage(t.Context(), UsageFilter{}); err != nil || sum.Total.MicrosByCurrency["USD"] != 200 {
		t.Fatalf("total %+v: %v", sum.Total, err)
	}
	for _, damage := range []string{`'abc'`, `50.5`, `-5`} {
		if _, err := st.DB().Exec(`UPDATE ledger_events SET microdollars=` + damage + ` WHERE request_id='a'`); err != nil {
			t.Fatal(err)
		}
		if sum, err := l.AggregateUsage(t.Context(), UsageFilter{}); err == nil || !strings.Contains(err.Error(), "request a ") {
			t.Errorf("%s: total %+v, error %v", damage, sum.Total, err)
		}
	}
}
