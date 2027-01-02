package meter_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

// Both reads of the first-run guide follow an index in the order of their
// answer, so they stop at the first record that decides.
func TestClientRequestsUseIndexes(t *testing.T) {
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const want = "SEARCH o USING COVERING INDEX idx_request_origins_origin (origin=?); SEARCH e USING INDEX idx_ledger_events_request_id (request_id=?)"
	for _, query := range meter.ClientRequestQueries {
		rows, err := st.DB().Query("EXPLAIN QUERY PLAN "+query, make([]any, strings.Count(query, "?"))...)
		if err != nil {
			t.Fatal(err)
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				t.Fatal(err)
			}
			plan = append(plan, detail)
		}
		_ = rows.Close()
		t.Log(strings.Join(plan, "; "))
		if got := strings.Join(plan, "; "); got != want {
			t.Errorf("plan %q, want %q", got, want)
		}
	}
}
