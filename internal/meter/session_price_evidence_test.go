package meter

import (
	"encoding/json"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSessionPriceEvidenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	const line = `{"time":"2026-12-01T00:00:00Z","request_id":"switch","user":"bob","capability":"model:managed/b","status":"error","attempts":[{"status":"error","upstream_model":"a"},{"status":"error","upstream_model":"b","context_threshold_tokens":272000,"cache_read_zero":true}]}`
	var parsed Row
	if err := json.Unmarshal([]byte(line), &parsed); err != nil {
		t.Fatal(err)
	}
	st, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	for name, store := range map[string]LedgerStore{"memory": nil, "sqlite": st} {
		t.Run(name, func(t *testing.T) {
			l, err := NewWithStore(store)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if err := l.Record(parsed); err != nil {
				t.Fatal(err)
			}
			rows, err := l.QueryHistory(t.Context(), UsageFilter{RequestID: "switch"})
			if err != nil || len(rows) != 1 {
				t.Fatalf("query: %d rows, %v", len(rows), err)
			}
			var a []map[string]json.RawMessage
			raw := rows[0].AttemptsJSON
			if json.Unmarshal([]byte(raw), &a) != nil || len(a) != 2 ||
				a[0]["context_threshold_tokens"] != nil || a[0]["cache_read_zero"] != nil ||
				string(a[1]["context_threshold_tokens"]) != "272000" || string(a[1]["cache_read_zero"]) != "true" {
				t.Fatalf("lost or fabricated attempt evidence: %s", raw)
			}
		})
	}
}
