package access

import (
	"slices"
	"testing"
	"time"
)

func TestRequestEventRowsProjection(t *testing.T) {
	st, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	now := time.Now().UTC()
	rows, err := st.RequestEventRows(t.Context(), now.Add(-time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"created_at", "request_id", "user_id", "principal_kind", "client", "capability", "requested_model", "status", "error_code",
		"microdollars", "currency", "price_source", "cost_pending", "cost_estimated", "deployment_id", "plugin", "dims_json", "attempts_json", "skipped_json"}
	if !slices.Equal(columns, want) {
		t.Fatalf("unexpected request event columns: %q", columns)
	}
	if st.db.Stats().InUse != 0 || st.exportDB.Stats().InUse != 0 || st.roDB.Stats().InUse != 1 {
		t.Fatal("file-backed event snapshot did not use the concurrent readers")
	}
}
