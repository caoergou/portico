package gateway

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

// What a member does to the own keys is in the change history with the request.
func TestOwnKeyRequestsAreRecorded(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		var ids []string
		for _, body := range []map[string]any{{"name": "plain"}, {"name": "limited", "allowed_models": []string{"model:*"}}} {
			code, out, raw := e.do("POST", "/portal/api/keys", "kb", body)
			if code != 201 {
				t.Fatalf("create: %d %s", code, raw)
			}
			ids = append(ids, out["meta"].(map[string]any)["id"].(string))
		}
		if code, _, raw := e.do("DELETE", "/portal/api/keys/"+ids[0], "kb", nil); code != 204 {
			t.Fatalf("revoke: %d %s", code, raw)
		}
		if code, _, raw := e.do("DELETE", "/portal/api/keys/"+ids[0], "kb", nil); code != 400 {
			t.Errorf("revoke again: %d %s", code, raw)
		}
		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Limit: 10})
		if err != nil || len(events) != 3 {
			t.Fatalf("records: %+v %v", events, err)
		}
		for i, want := range [][2]string{{"person.key.revoke", ids[0]}, {"person.key.create", ids[1]}, {"person.key.create", ids[0]}} {
			got := events[i]
			if got.Action != want[0] || got.Summary != "key_id="+want[1] || got.Actor != "bob" || got.TargetID != "bob" || got.AuthMethod != "api_key" || got.RequestID == "" {
				t.Errorf("record %d: %+v, want %v", i, got, want)
			}
		}
	})
}

// The operator gets no key without its record.
func TestOperatorKeyNeedsItsRecord(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		path := filepath.Join(t.TempDir(), "operator.sock")
		stop, err := e.g.StartOperatorSocket(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		ask := func(when, body string, want int) {
			t.Helper()
			status, out := operatorDo(t, operatorTestClient(path), "POST", "/v1/keys", body)
			if status != want || out["key"] != nil || len(e.g.Access.ListKeys("bob")) != 0 {
				t.Errorf("%s: %d %v, keys %v", when, status, out, e.g.Access.ListKeys("bob"))
			}
		}
		ask("wrong limits", `{"user":"bob","allowed_models":[" "]}`, http.StatusBadRequest)
		execOverviewSQL(t, e, `ALTER TABLE audit_events RENAME TO gone`)
		ask("no record", `{"user":"bob"}`, http.StatusInternalServerError)
		execOverviewSQL(t, e, `ALTER TABLE gone RENAME TO audit_events`)
	})
}
