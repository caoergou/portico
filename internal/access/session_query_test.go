package access

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSessionReaderScopesBeforeGrouping(t *testing.T) {
	s, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := t.Context()
	start := time.Now().UTC()
	hash := strings.Repeat("b", 64)
	svc := PrincipalKindService
	for i := 0; i < 6; i++ {
		a := AttemptIntent{RequestID: fmt.Sprintf("req-%d", i), UserID: "bob", Capability: "model:private", SessionKeyHash: hash, SessionSource: "header", CreatedAt: start.Add(time.Duration(i) * time.Second)}
		switch i {
		case 0:
			a.PrincipalKind = &svc
		case 1:
			a.UserID = "other"
		case 2:
			a.SessionKeyHash, a.SessionSource = "", ""
		case 3:
			a.Capability = "tool:skill"
		}
		if _, err := s.InsertAttemptIntent(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().ExecContext(ctx, `UPDATE ledger_events SET attempts_json='[{}]', skipped_json='[{}]', raw_json='{"private":true}'`); err != nil {
		t.Fatal(err)
	}
	f := UsageFilter{UserID: "bob", From: start, To: start.Add(time.Minute), Limit: 1}
	for _, tc := range []struct {
		unmarked   bool
		hash, want string
	}{
		{false, "", "req-4 req-5"}, {true, "", "req-2 req-4 req-5"}, {true, hash, "req-4 req-5"}, {false, strings.Repeat("a", 64), ""},
	} {
		var ids []string
		err := s.VisitSessionRows(ctx, f, tc.hash, tc.unmarked, func(row LedgerEvent) error {
			if row.AttemptsJSON != "[{}]" || row.SkippedJSON != "[{}]" {
				t.Fatal("wrong history projection")
			}
			ids = append(ids, row.RequestID)
			return nil
		})
		if err != nil || strings.Join(ids, " ") != tc.want {
			t.Fatalf("%v: %v, %v", tc, ids, err)
		}
	}
}

// The export reads the lists only where the verdict on a cost needs them. They
// are the largest part of a row, and most rows are settled.
func TestExportLeavesTheListsOfSettledRows(t *testing.T) {
	s, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, r := range []struct {
		id, status, currency, source string
		micros                       any
		pending                      int
	}{
		{"settled", "ok", "USD", "rate_card", 5, 0},
		{"pending", "ok", "", "unknown", nil, 1},
		{"no-currency", "ok", "", "rate_card", 5, 0},
		{"negative", "ok", "USD", "rate_card", -5, 0},
		{"failed", "error", "USD", "rate_card", 5, 0},
	} {
		if _, err := s.DB().Exec(`INSERT INTO ledger_events (id, request_id, status, currency, price_source, microdollars, cost_pending, attempts_json, skipped_json, raw_json, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, '[{}]', '[{}]', 'private', '2026-12-01T00:00:00Z')`, r.id, r.id, r.status, r.currency, r.source, r.micros, r.pending); err != nil {
			t.Fatal(err)
		}
	}
	seen := 0
	if err := s.VisitExportRows(t.Context(), UsageFilter{}, func(ev LedgerEvent) error {
		seen++
		if (ev.AttemptsJSON == "") != (ev.ID == "settled") || (ev.SkippedJSON != "") != (ev.ID == "failed") {
			t.Errorf("%s: attempts %q, skipped %q", ev.ID, ev.AttemptsJSON, ev.SkippedJSON)
		}
		return nil
	}); err != nil || seen != 5 {
		t.Fatalf("%d rows, %v", seen, err)
	}
}
