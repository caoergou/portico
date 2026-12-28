package gateway

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestPreEgressDenialCost(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	_, hits := addPoolDeployment(t, e, "main", chatAPI, 1, func(w http.ResponseWriter, _ *http.Request) {
		writeProtocolReply(w, string(chatAPI), "without_usage")
	})
	const body = `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`
	blocked := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kc", body, 403)
	row := limitsLedgerEvent(t, e, blocked)
	if hits.Load() != 0 || row.Status != "denied" || row.AttemptsJSON != "[]" || row.CostPending || row.Microdollars == nil || *row.Microdollars != 0 {
		t.Errorf("refusal: calls=%d status=%s attempts=%s pending=%t amount=%v", hits.Load(), row.Status, row.AttemptsJSON, row.CostPending, row.Microdollars)
	}
	for _, tc := range []struct{ user, path, field string }{
		{"carol", "/portal/api/usage?n=20", "recent"},
		{"alice", "/admin/api/audit?request_id=" + row.RequestID, "rows"},
	} {
		w := limitsResponse(e, "GET", tc.path, tc.user, "", "")
		var data map[string]json.RawMessage
		var records []struct {
			ID      string `json:"request_id"`
			Pending bool   `json:"cost_pending"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &data) != nil || json.Unmarshal(data[tc.field], &records) != nil ||
			len(records) != 1 || records[0].ID != row.RequestID || records[0].Pending {
			t.Errorf("%s must show the refusal without a pending charge: %+v", tc.field, records)
		}
	}
	accepted := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 200)
	got := limitsLedgerEvent(t, e, accepted)
	if hits.Load() != 1 || !got.CostPending || got.Microdollars != nil {
		t.Fatal("accepted request without usage must stay pending")
	}
}
