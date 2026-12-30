package gateway

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

// These actions write their record in the same transaction as the change, so a
// name lookup that fails loses the change as well on PostgreSQL.
func checkMemberActionsAreSavedWithAName(t *testing.T, e *env) {
	t.Helper()
	const want = "Bob Demo"
	bob := e.g.Cfg.Users["bob"]
	bob.Name = want
	e.g.Cfg.Users["bob"] = bob
	type key struct {
		Meta struct{ ID, Prefix string } `json:"meta"`
	}
	newKey := func(name string) (k key) {
		t.Helper()
		rec := limitsRequest(t, e, http.MethodPost, "/portal/api/keys", "bob", "", `{"name":"`+name+`"}`, http.StatusCreated)
		if err := json.Unmarshal(rec.Body.Bytes(), &k); err != nil || k.Meta.ID == "" {
			t.Fatalf("new key: %v %s", err, rec.Body)
		}
		return k
	}
	first, second := newKey("laptop"), newKey("desktop")
	limitsRequest(t, e, http.MethodPost, "/portal/api/keys/"+second.Meta.ID+"/replace", "bob", "", `{"prefix":"`+second.Meta.Prefix+`","grace_hours":0}`, http.StatusCreated)
	limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/keys/"+first.Meta.ID+"/revoke", "alice", "", `{}`, http.StatusOK)
	limitsRequest(t, e, http.MethodPost, "/portal/api/session/sign-out-others", "bob", "", `{}`, http.StatusOK)
	limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/sign-out", "alice", "", `{}`, http.StatusOK)

	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]string{}
	for _, ev := range events {
		if ev.TargetKind == "person" {
			names[ev.Action] = ev.TargetName
		}
	}
	for _, action := range []string{"person.key.create", "person.key.revoke", "session.sign_out_others", "person.session.sign_out"} {
		if names[action] != want {
			t.Errorf("%s names %q, want %q", action, names[action], want)
		}
	}
}

func TestMemberActionsAreSavedWithAName(t *testing.T) {
	checkMemberActionsAreSavedWithAName(t, limitsFixture(t))
}

func TestPostgresMemberActionsAreSavedWithAName(t *testing.T) {
	checkMemberActionsAreSavedWithAName(t, postgresFixture(t, postgresTestDSN(t)))
}

func TestGrantTargetNameNeedsTheMember(t *testing.T) {
	if got := grantTargetName("", "demo-gpt-5"); got != "" {
		t.Errorf("without a member name: %q, want none", got)
	}
	if got := grantTargetName("Bob", "demo-gpt-5"); got != "Bob · demo-gpt-5" {
		t.Errorf("with a member name: %q", got)
	}
}

// checkRecordsNameWhoAndWhich covers the records that named an ID or nothing:
// the members of a group, the owner of a service account, and service keys.
func checkRecordsNameWhoAndWhich(t *testing.T, e *env) {
	t.Helper()
	for id, name := range map[string]string{"alice": "Alice Admin", "bob": "Bob Builder", "carol": "Carol Demo"} {
		user := e.g.Cfg.Users[id]
		user.Name = name
		e.g.Cfg.Users[id] = user
	}
	members := func(body string) {
		t.Helper()
		limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", body, http.StatusOK)
	}
	members(`{"members":["bob"]}`)
	members(`{"members":["carol"]}`)
	wantChanges(t, lastAudit(t, e, "group.members.update", "eng"),
		access.AuditChange{Field: "members_added", To: "Carol Demo", Named: true},
		access.AuditChange{Field: "members_removed", To: "Bob Builder", Named: true})

	revision := uint64(0)
	ev := access.AuditEvent{Actor: "alice"}
	account, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Name: "CI", Owner: "alice", Groups: []string{}, Revision: &revision}, ev)
	if err != nil {
		t.Fatal(err)
	}
	if created := lastAudit(t, e, "service_account.create", account.ID); len(created.Changes) != 2 || created.Changes[1] != (access.AuditChange{Field: "owner", To: "Alice Admin", Named: true}) {
		t.Errorf("the owner of a new service account: %+v", created.Changes)
	}
	after, key, plain, err := e.g.Access.IssueServiceKey(t.Context(), account.ID, access.ServiceAccountChange{Name: "nightly", Revision: &account.Revision}, ev)
	if err != nil {
		t.Fatal(err)
	}
	label := access.SafeKeyLabel("nightly", key.Prefix)
	wantChanges(t, lastAudit(t, e, "service_account.key.issue", account.ID), access.AuditChange{Field: "key_created", To: label})
	if strings.Contains(label, plain) {
		t.Error("the record holds the key")
	}
	if _, err := e.g.Access.RevokeServiceKey(t.Context(), account.ID, key.ID, &after, ev); err != nil {
		t.Fatal(err)
	}
	wantChanges(t, lastAudit(t, e, "service_account.key.revoke", account.ID), access.AuditChange{Field: "key_revoked", To: label})
}

func TestRecordsNameWhoAndWhich(t *testing.T) {
	checkRecordsNameWhoAndWhich(t, limitsFixture(t))
}

func TestPostgresRecordsNameWhoAndWhich(t *testing.T) {
	checkRecordsNameWhoAndWhich(t, postgresFixture(t, postgresTestDSN(t)))
}

func checkSuspendingTwiceRecordsOnce(t *testing.T, e *env) {
	t.Helper()
	suspend := func() string {
		t.Helper()
		return limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/offboard", "alice", "", `{}`, http.StatusOK).Body.String()
	}
	count := func() int {
		t.Helper()
		n, err := e.g.Access.CountAuditEvents(t.Context(), access.AuditQuery{Action: "person.offboard"})
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	since := func() (at string) {
		t.Helper()
		for _, p := range e.g.Access.People() {
			if p.User == "bob" && p.Disabled != nil {
				at = p.Disabled.String()
			}
		}
		return at
	}
	suspend()
	first := since()
	if answer := suspend(); !strings.Contains(answer, `"keys_deleted": 0`) {
		t.Errorf("second answer: %s", answer)
	}
	if n := count(); n != 1 {
		t.Errorf("%d records, want 1", n)
	}
	if again := since(); first == "" || again != first {
		t.Errorf("the time of the suspension moved from %q to %q", first, again)
	}
	limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/restore", "alice", "", `{}`, http.StatusOK)
	suspend()
	if n := count(); n != 2 {
		t.Errorf("%d records after a restore, want 2", n)
	}
}

func TestSuspendingTwiceRecordsOnce(t *testing.T) {
	checkSuspendingTwiceRecordsOnce(t, limitsFixture(t))
}

func TestPostgresSuspendingTwiceRecordsOnce(t *testing.T) {
	checkSuspendingTwiceRecordsOnce(t, postgresFixture(t, postgresTestDSN(t)))
}

// A change of the status that cannot be recorded does not happen (INV-18), so
// the next try makes it and records it.
func checkStatusChangesNeedTheirRecord(t *testing.T, e *env) {
	t.Helper()
	records := func(from, to string) {
		t.Helper()
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []string{"offboard", "restore"} {
		post := func(status int) {
			t.Helper()
			limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/"+action, "alice", "", `{}`, status)
		}
		_, before := e.g.Access.Disabled("bob")
		records("audit_events", "audit_events_away")
		post(http.StatusInternalServerError)
		if _, off := e.g.Access.Disabled("bob"); off != before {
			t.Errorf("%s without a record: suspended is %t", action, off)
		}
		records("audit_events_away", "audit_events")
		post(http.StatusOK)
		if n, err := e.g.Access.CountAuditEvents(t.Context(), access.AuditQuery{Action: "person." + action}); err != nil || n != 1 {
			t.Errorf("%s: %d records, %v, want 1", action, n, err)
		}
	}
}

func TestStatusChangesNeedTheirRecord(t *testing.T) {
	checkStatusChangesNeedTheirRecord(t, limitsFixture(t))
}

func TestPostgresStatusChangesNeedTheirRecord(t *testing.T) {
	checkStatusChangesNeedTheirRecord(t, postgresFixture(t, postgresTestDSN(t)))
}

// A member without a name has the email everywhere, not the ID.
func checkAMemberWithoutANameHasTheEmail(t *testing.T, e *env) {
	t.Helper()
	const want = "bob@demo.invalid"
	e.g.Cfg.Users["bob"] = config.User{Email: want, Groups: []string{"eng"}}
	for _, members := range []string{`["bob","carol"]`, `["carol"]`} {
		limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", `{"members":`+members+`}`, http.StatusOK)
	}
	wantChanges(t, lastAudit(t, e, "group.members.update", "eng"), access.AuditChange{Field: "members_removed", To: want, Named: true})
	limitsRequest(t, e, http.MethodPost, "/admin/api/people/bob/sign-out", "alice", "", `{}`, http.StatusOK)
	if got := lastAudit(t, e, "person.session.sign_out", "bob").TargetName; got != want {
		t.Errorf("the record of the sign-out names %q", got)
	}
	if _, err := e.g.Access.InsertAuditEvent(t.Context(), access.AuditEvent{ID: "own", Actor: "bob", Action: "cli_login.collect", TargetKind: "person", TargetID: "bob", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	history := readHistory(t, e, map[string][]string{"q": {want}}).Events
	if len(history) != 4 || history[0].ActorName != want || history[0].TargetPerson != want {
		t.Errorf("the change history names %+v", history)
	}
	recordRequests(t, e, meter.Row{Time: time.Now().Add(-time.Minute), RequestID: "failed", User: "bob", Capability: "model:managed/pool", RequestedModel: "pool", Status: "error",
		Attempts: []meter.Attempt{{ConnectionID: "a", DeploymentID: "a", Status: "error", HTTPStatus: 502}}})
	var recent requestEvents
	readAsAdmin(t, e, "stats/events", &recent)
	if len(recent.Events) != 1 || recent.Events[0].UserName != want {
		t.Errorf("the recent failure names %+v", recent.Events)
	}
}

func TestAMemberWithoutANameHasTheEmail(t *testing.T) {
	checkAMemberWithoutANameHasTheEmail(t, limitsFixture(t))
}

func TestPostgresAMemberWithoutANameHasTheEmail(t *testing.T) {
	checkAMemberWithoutANameHasTheEmail(t, postgresFixture(t, postgresTestDSN(t)))
}
