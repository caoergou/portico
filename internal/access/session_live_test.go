package access

import (
	"strings"
	"testing"
	"time"
)

func TestSessionLiveMemberPlan(t *testing.T) {
	s, err := OpenSQLiteStore("")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now().UTC()
	q, args := usageHistoryQuery(UsageFilter{
		UserID: "bob", ActiveSince: now.Add(-10 * time.Minute), To: now,
	}, historyRead{sessions: true})
	rows, err := s.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var a, b, c int
		var detail string
		if err := rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// Only active tasks need their older charges. Avoid a scan of every
	// prior session of this member on every refresh of the live panel.
	for _, want := range []string{"user_id=? AND session_key_hash=?", "user_id=? AND created_at>?", "status=?"} {
		if !strings.Contains(strings.Join(plan, "\n"), want) {
			t.Errorf("missing %q in %v", want, plan)
		}
	}
}
