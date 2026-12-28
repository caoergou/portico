package gateway

import (
	"net/http"
	"strings"
	"testing"
)

func TestGroupMembersRequireRegisteredGroup(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const action = "group.members.update"
		put := func(group, body string, status int) string {
			return limitsRequest(t, e, http.MethodPut, "/admin/api/groups/"+group+"/members", "alice", "", body, status).Body.String()
		}
		people, before := len(e.g.Access.People()), auditCount(t, e, action)
		for _, body := range []string{`{"members":["bob","new-person"]}`, `{"members":[]}`} {
			if got := put("unknown-team", body, http.StatusNotFound); !strings.Contains(got, `"unknown_group"`) {
				t.Fatalf("missing group response: %s", got)
			}
		}
		members, err := e.g.Access.GroupMembers(t.Context(), "unknown-team")
		if err != nil || len(members) != 0 || len(e.g.Access.People()) != people || auditCount(t, e, action) != before {
			t.Fatalf("unknown group changed the directory or recorded a success: %v, %v", members, err)
		}
		put("eng", `{"members":["bob"]}`, http.StatusOK)
		limitsRequest(t, e, http.MethodPut, "/admin/api/budget-pools/new-team", "alice", "", `{"revision":0,"name":"New team"}`, http.StatusOK)
		put("new-team", `{"members":["bob","new-person"]}`, http.StatusOK)
		m, err := e.g.Access.GroupMembers(t.Context(), "new-team")
		if err != nil || len(m) != 2 || auditCount(t, e, action) != before+2 {
			t.Fatalf("expected two updates to known groups: %v, %v", m, err)
		}
	})
}
