package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

const myServices = "/portal/api/service-accounts"
const serviceDecisions = "/admin/api/service-account-requests/"

type serviceApplication struct {
	ID, Name, Requester, Status string
	Revision                    uint64
}
type serviceList struct {
	Accounts []access.ServiceAccount `json:"service_accounts"`
	Requests []serviceApplication    `json:"requests"`
}

func TestManagedServiceLifecycle(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if ok, err := e.g.Access.EnsureUser("backup", "Backup", "", []string{"eng"}); err != nil || !ok {
			t.Fatal("could not provision second member")
		}
		request := func(user, method, path, body string, status int) *httptest.ResponseRecorder {
			t.Helper()
			w := limitsResponse(e, method, path, user, "", body)
			if w.Code != status || w.Header().Get("X-Tollarch-Request-Id") == "" || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s %s got %d, want %d with no-store and request ID", method, path, w.Code, status)
			}
			return w
		}
		list := func(user string, private ...string) serviceList {
			t.Helper()
			endpoint := myServices
			if user == "alice" {
				endpoint = svcPath
			} else {
				private = append(private, `"groups"`, `"review"`, `"owner"`, `"requester"`, `"account_id"`)
			}
			w := request(user, "GET", endpoint, "", 200)
			for _, field := range private {
				if strings.Contains(w.Body.String(), field) {
					t.Fatal("list disclosed private data")
				}
			}
			return svcJSON[serviceList](t, w)
		}
		const submit = `{"revision":0,"name":"Overnight report"}`
		const issue = `{"revision":1,"name":"runner"}`
		const approve = `{"revision":1,"groups":["eng"]}`
		request("bob", "POST", myServices, `{"revision":0,"name":"Job","groups":["admins"]}`, 400)
		request("bob", "POST", myServices, `{"revision":0,"name":".."}`, 400)
		app := svcJSON[serviceApplication](t, request("bob", "POST", myServices, submit, 201))
		if app.ID == "" || app.Status != "pending" || app.Revision != 1 || app.Requester != "" {
			t.Fatal("unexpected application receipt")
		}
		admin := list("alice")
		if len(admin.Accounts) != 0 || len(admin.Requests) != 1 || admin.Requests[0].Requester != "bob" || admin.Requests[0].ID != app.ID || len(list("backup", app.ID).Requests) != 0 {
			t.Fatal("wrong approval scope")
		}
		var work pendingWork
		readAsAdmin(t, e, "pending", &work)
		if !slices.Contains(work.ids("service_account_request"), app.ID) {
			t.Fatal("missing approval from inbox")
		}
		decision := serviceDecisions + app.ID + "/approve"
		request("bob", "POST", myServices+"/"+app.ID+"/keys", issue, 404)
		limitsRequest(t, e, "POST", decision, "bob", "", approve, 403)
		request("alice", "POST", decision, `{"revision":1,"owner":"backup","groups":["eng"]}`, 400)
		request("alice", "POST", decision, approve, 200)
		request("alice", "POST", decision, approve, 409)
		admin = list("alice")
		own := list("bob")
		if len(admin.Requests) != 0 || len(admin.Accounts) != 1 || admin.Accounts[0].Owner != "bob" || !slices.Equal(admin.Accounts[0].Groups, []string{"eng"}) || len(own.Requests) != 1 || own.Requests[0].Status != "approved" || len(own.Accounts) != 1 || len(own.Accounts[0].Keys) != 0 {
			t.Fatal("approval must create one account without keys")
		}
		id := admin.Accounts[0].ID
		keys := myServices + "/" + id + "/keys"
		transfer := svcPath + "/" + id + "/transfer"
		request("backup", "POST", keys, issue, 404)
		key := svcJSON[svcKeyResponse](t, request("bob", "POST", keys, issue, 201))
		if key.Key == "" || key.Meta.ID == "" || key.Revision != 2 || len(list("bob", key.Key).Accounts[0].Keys) != 1 {
			t.Fatal("missing key or invalid revision")
		}
		for _, session := range []string{"", "bob"} {
			limitsRequest(t, e, "GET", myServices, session, key.Key, "", 403)
		}
		call := func(status int) {
			t.Helper()
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", key.Key, limitsChat, status)
		}
		call(200)
		out := `{"revision":2,"owner":"backup"}`
		limitsRequest(t, e, "POST", transfer, "bob", "", out, 403)
		request("alice", "POST", transfer, out, 200)
		request("alice", "POST", transfer, out, 409)
		if len(list("bob", key.Meta.ID).Accounts) != 0 || len(list("backup").Accounts) != 1 {
			t.Fatal("transfer did not change management rights")
		}
		revoke := keys + "/" + key.Meta.ID
		request("bob", "DELETE", revoke, `{"revision":3}`, 404)
		request("bob", "POST", keys, `{"revision":3,"name":"old"}`, 404)
		call(200)
		limitsRequest(t, e, "POST", "/admin/api/people/backup/offboard", "alice", "", "{}", 200)
		if !readAccountReviews(t, e)[id].NeedsOwner {
			t.Fatal("offboarding must flag delegated owner")
		}
		call(200)
		request("alice", "POST", transfer, `{"revision":3,"owner":"bob"}`, 200)
		if readAccountReviews(t, e)[id].NeedsOwner {
			t.Fatal("handover did not resolve warning")
		}
		request("alice", "POST", svcPath+"/"+id+"/disable", `{"revision":4}`, 200)
		request("bob", "POST", keys, `{"revision":5,"name":"new"}`, 404)
		call(401)
		request("bob", "DELETE", revoke, `{"revision":5}`, 200)
		request("alice", "POST", svcPath+"/"+id+"/enable", `{"revision":6}`, 200)
		call(401)
		newKey := svcJSON[svcKeyResponse](t, request("bob", "POST", keys, `{"revision":7,"name":"new"}`, 201))
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", newKey.Key, limitsChat, 200)
		second := svcJSON[serviceApplication](t, request("bob", "POST", myServices, `{"revision":0,"name":"other"}`, 201))
		request("alice", "POST", fmt.Sprintf("%s%s/reject", serviceDecisions, second.ID), `{"revision":1}`, 200)
		after := list("bob")
		if len(after.Accounts) != 1 || !slices.ContainsFunc(after.Requests, func(r serviceApplication) bool { return r.ID == second.ID && r.Status == "rejected" }) {
			t.Fatal("rejection created access or missing receipt")
		}
	})
}

// A queue outage must not make a running job impossible to stop.
func TestManagedServiceQueueUnavailable(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		id, key := serviceAccountIn(t, e, "Nightly", "eng")
		limitsRequest(t, e, "POST", svcPath+"/"+id+"/transfer", "alice", "", `{"revision":2,"owner":"bob"}`, 200)
		execOverviewSQL(t, e, `ALTER TABLE service_account_requests RENAME TO unavailable_applications`)
		w := limitsRequest(t, e, "GET", svcPath, "alice", "", "", 200)
		list := svcJSON[serviceList](t, w)
		if len(list.Accounts) != 1 || list.Accounts[0].ID != id || list.Accounts[0].Revision != 3 || string(svcJSON[map[string]json.RawMessage](t, w)["requests"]) != "null" {
			t.Fatal("a failed queue should be unknown without hiding existing accounts")
		}
		var work pendingWork
		readAsAdmin(t, e, "pending", &work)
		if !slices.Contains(work.Unknown, pendingService) {
			t.Fatal("failed queue cannot be treated as empty")
		}
		w = limitsRequest(t, e, "GET", myServices, "bob", "", "", 200)
		own := svcJSON[serviceList](t, w)
		if len(own.Accounts) != 1 || len(own.Accounts[0].Keys) != 1 || string(svcJSON[map[string]json.RawMessage](t, w)["requests"]) != "null" {
			t.Fatal("application history must not block a manager from revoking an existing key")
		}
		limitsRequest(t, e, "POST", svcPath+"/"+id+"/disable", "alice", "", `{"revision":3}`, 200)
		limitsRequest(t, e, "DELETE", myServices+"/"+id+"/keys/"+own.Accounts[0].Keys[0].ID, "bob", "", `{"revision":4}`, 200)
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, limitsChat, 401)
	})
}

func TestManagedServiceDelegateWhileDisabled(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		id, key := serviceAccountIn(t, e, "Nightly", "eng")
		if _, err := e.g.Access.EnsureUser("previous", "Former admin", "", []string{"admins"}); err != nil {
			t.Fatal(err)
		}
		path := svcPath + "/" + id
		limitsRequest(t, e, "PUT", path, "alice", "", `{"revision":2,"name":"Nightly","owner":"previous","groups":["eng"]}`, 200)
		limitsRequest(t, e, "POST", path+"/disable", "alice", "", `{"revision":3}`, 200)
		execOverviewSQL(t, e, `UPDATE principals SET groups_json='["eng"]' WHERE id='previous'`)
		row := readAccountReviews(t, e)[id]
		if !row.Disabled || row.NeedsOwner || !row.NeedsDelegation {
			t.Fatal("missing explicit management choice on a disabled job")
		}
		var pending pendingWork
		readAsAdmin(t, e, "pending", &pending)
		if len(pending.ids(watchOwner)) != 0 {
			t.Fatal("disabled job raised a pending handover")
		}
		limitsRequest(t, e, "POST", path+"/transfer", "alice", "", `{"revision":4,"owner":"previous"}`, 200)
		if a := readAccountReviews(t, e)[id]; !a.Disabled || a.NeedsDelegation || a.NeedsOwner || a.Revision != 5 {
			t.Fatal("delegation failed or activated the job")
		}
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, limitsChat, 401)
	})
}
