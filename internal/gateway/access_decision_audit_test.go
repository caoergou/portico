package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

// decideAccess and revokeGrant change access as the console does, with a record of it.
func decideAccess(e *env, id string, approve bool, by, note string) (access.Request, error) {
	return e.g.Access.DecideWithAudit(context.Background(), id, approve, by, note, func(r access.Request, _ string) access.AuditEvent {
		return access.AuditEvent{Actor: by, Action: "decision", TargetKind: "test_decision", TargetID: r.ID}
	})
}

func revokeGrant(e *env, user, capability string) (bool, error) {
	var revision string
	for _, grant := range e.g.Access.Grants()[user] {
		if grant.Capability == capability {
			revision = grant.Revision
		}
	}
	return e.g.Access.RevokeGrantWithAudit(context.Background(), user, capability, "", revision, func(string) access.AuditEvent {
		return access.AuditEvent{Actor: "alice", Action: "revocation", TargetKind: "test_revocation", TargetID: user + "/" + capability}
	})
}

func TestAccessDecisionAuditAtomicity(t *testing.T) {
	checkAccessDecisionAuditAtomicity(t, limitsFixture,
		`CREATE TRIGGER fail_access_audit BEFORE INSERT ON audit_events
			BEGIN SELECT RAISE(ABORT,'test audit failure'); END`,
		`DROP TRIGGER fail_access_audit`)
}

func TestPostgresAccessDecisionAuditAtomicity(t *testing.T) {
	checkAccessDecisionAuditAtomicity(t, func(t *testing.T) *env {
		return postgresFixture(t, postgresTestDSN(t))
	}, `ALTER TABLE audit_events ADD CONSTRAINT fail_access_audit CHECK (id = '') NOT VALID`,
		`ALTER TABLE audit_events DROP CONSTRAINT fail_access_audit`)
}

func checkAccessDecisionAuditAtomicity(t *testing.T, fixture func(*testing.T) *env, failInsert, allowInsert string) {
	t.Helper()
	for _, tc := range []struct {
		action, body, status string
		grants               int
	}{
		{"access_request.approve", `{"approve":true}`, "approved", 1},
		{"access_request.reject", `{"approve":false,"note":"use a shared model"}`, "rejected", 0},
		{"grant.revoke", "", "approved", 0},
	} {
		t.Run(tc.action, func(t *testing.T) {
			e := fixture(t)
			const user, capability = "carol", "model:mock/echo"
			person := e.g.Cfg.Users[user]
			person.Name = "Carol Demo"
			e.g.Cfg.Users[user] = person
			req, err := e.g.Access.RequestAccess(user, capability, "pilot")
			if err != nil {
				t.Fatal(err)
			}
			method, path := http.MethodPost, "/admin/api/requests/"+req.ID
			kind, targetID := "access_request", req.ID
			missingPath := "/admin/api/requests/missing"
			duplicateStatus := http.StatusBadRequest
			initialGrants := 0
			if tc.action == "grant.revoke" {
				if _, err := decideAccess(e, req.ID, true, "alice", ""); err != nil {
					t.Fatal(err)
				}
				method, path = http.MethodDelete, "/admin/api/grants/"+user+"/"+capability+"?revision="+e.g.Access.Grants()[user][0].Revision
				kind, targetID = "grant", user+"/"+capability
				missingPath = "/admin/api/grants/" + user + "/missing?revision=missing"
				duplicateStatus = http.StatusNotFound
				initialGrants = 1
			}
			before := e.g.Access.Requests(user, "")
			grantsBefore := e.g.Access.Grants()[user]
			if len(before) != 1 || len(grantsBefore) != initialGrants {
				t.Fatalf("unexpected initial requests or grants: %+v / %+v", before, grantsBefore)
			}
			checkAudit := func(want int) []access.AuditEvent {
				t.Helper()
				events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetKind: kind, TargetID: targetID})
				if err != nil || len(events) != want {
					t.Fatalf("audit for %s: got %+v (%v), want %d events", tc.action, events, err, want)
				}
				return events
			}

			db := e.g.Access.SQLiteStore().DB()
			if _, err := db.Exec(failInsert); err != nil {
				t.Fatal(err)
			}
			limitsRequest(t, e, method, path, "alice", "", tc.body, http.StatusInternalServerError)
			after := e.g.Access.Requests(user, "")
			if len(after) != 1 || after[0] != before[0] {
				t.Errorf("failed audit changed the request: before %+v, after %+v", before, after)
			}
			if grants := e.g.Access.Grants()[user]; !slices.Equal(grantsBefore, grants) {
				t.Errorf("failed audit changed grants: before %+v, after %+v", grantsBefore, grants)
			}
			checkAudit(0)
			if _, err := db.Exec(allowInsert); err != nil {
				t.Fatal(err)
			}
			if t.Failed() {
				return
			}

			ok := limitsRequest(t, e, method, path, "alice", "", tc.body, http.StatusOK)
			after = e.g.Access.Requests(user, "")
			if len(after) != 1 || after[0].Status != tc.status || after[0].DecidedBy != "alice" || after[0].DecidedAt.IsZero() {
				t.Fatalf("unexpected request after success: %+v", after)
			}
			grants := e.g.Access.Grants()[user]
			if len(grants) != tc.grants || tc.grants == 1 && (grants[0].Capability != capability || grants[0].Request != req.ID) {
				t.Fatalf("unexpected grants after success: %+v", grants)
			}
			ev := checkAudit(1)[0]
			if ev.Action != tc.action || ev.RequestID != ok.Header().Get("X-Tollarch-Request-Id") ||
				ev.Actor != "alice" || ev.AuthMethod != "oidc_session" || ev.CreatedAt.IsZero() ||
				ev.TargetName != "Carol Demo · mock/echo" {
				t.Fatalf("unexpected audit event: %+v", ev)
			}
			change := access.AuditChange{Field: "status", From: "pending", To: tc.status}
			if tc.action == "grant.revoke" {
				change = access.AuditChange{Field: "grant_revoked", To: "mock/echo"}
			}
			if len(ev.Changes) == 0 || ev.Changes[0] != change {
				t.Fatalf("audit changes = %+v, want first change %+v", ev.Changes, change)
			}
			limitsRequest(t, e, method, path, "alice", "", tc.body, duplicateStatus)
			limitsRequest(t, e, method, missingPath, "alice", "", tc.body, http.StatusNotFound)
			checkAudit(1)
		})
	}
}

// The inbox takes back what one approval gave. Access from before that approval, or
// from somebody else after it, is not touched.
func TestTakeBackLeavesOtherGrants(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const user, capability = "carol", "model:mock/echo"
		approve := func(by string) string {
			req, err := e.g.Access.RequestAccess(user, capability, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decideAccess(e, req.ID, true, by, ""); err != nil {
				t.Fatal(err)
			}
			return req.ID
		}
		takeBack := func(request string, code int, left string) {
			t.Helper()
			limitsRequest(t, e, "DELETE", "/admin/api/grants/"+user+"/"+capability+"?request="+request, "alice", "", "", code)
			got := ""
			for _, grant := range e.g.Access.Grants()[user] {
				got += grant.Request
			}
			if got != left {
				t.Errorf("after taking back %s: grant of %q, want %q", request, got, left)
			}
		}
		first, second := approve("alice"), approve("alice")
		takeBack(second, 404, first)
		takeBack(first, 200, "")
		third := approve("alice")
		limitsRequest(t, e, "DELETE", "/admin/api/grants/"+user+"/"+capability+"?revision="+e.g.Access.Grants()[user][0].Revision, "alice", "", "", 200)
		fourth := approve("erin")
		takeBack(third, 404, fourth)
	})
}

func TestRevokeRequiresReviewedGrant(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const user, capability = "carol", "model:mock/echo"
		const path = "/admin/api/grants/" + user + "/" + capability
		approve := func() string {
			t.Helper()
			req, err := e.g.Access.RequestAccess(user, capability, "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := decideAccess(e, req.ID, true, "alice", ""); err != nil {
				t.Fatal(err)
			}
			return req.ID
		}
		revision := func() string {
			t.Helper()
			reply := limitsResponse(e, "GET", "/admin/api/entitlements", "alice", "", "")
			if reply.Code != http.StatusOK {
				t.Fatalf("read grants: %d", reply.Code)
			}
			var data struct{ Grants []struct{ Revision string } }
			if err := json.Unmarshal(reply.Body.Bytes(), &data); err != nil || len(data.Grants) != 1 || data.Grants[0].Revision == "" {
				t.Fatalf("expected one reviewed grant with a revision: %+v, %v", data, err)
			}
			return data.Grants[0].Revision
		}
		remove := func(query string, status int) {
			t.Helper()
			limitsRequest(t, e, "DELETE", path+query, "alice", "", "", status)
		}
		first := approve()
		remove("", 400)
		old := revision()
		for _, query := range []string{"?request=", "?revision=", "?request=" + first + "&revision=" + old, "?revision=" + old + "&revision=" + old, "?request=" + first + "&request=other"} {
			remove(query, 400)
		}
		remove("?request="+first, 200)
		next := approve()
		current := revision()
		remove("?revision="+old, 409)
		if grants := e.g.Access.Grants()[user]; len(grants) != 1 || grants[0].Request != next {
			t.Fatalf("stale removal changed the replacement: %+v", grants)
		}
		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetKind: "grant", TargetID: user + "/" + capability})
		if err != nil || len(events) != 1 {
			t.Fatalf("expected only the successful removal in the audit: %+v (%v)", events, err)
		}
		remove("?revision="+current, 200)
		remove("?revision="+current, 404)
	})
}
