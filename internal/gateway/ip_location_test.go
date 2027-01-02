package gateway

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/iplocation"
	"github.com/caoergou/tollarch/internal/meter"
)

// The place of an address is worked out when a record is read: administrators
// and the owner of a key see it, and nothing of it is stored.
func TestLocationIsLookedUpOnReadAndNeverStored(t *testing.T) {
	e, stored := storedEnv(t)
	statsSession(t, e)
	key, _, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	google := iplocation.Describe("8.8.8.8")
	if google == nil || !strings.Contains(google.Operator, "Google") {
		t.Fatalf("the data does not know 8.8.8.8: %+v", google)
	}
	for ip, want := range map[string]*iplocation.Place{
		"10.0.3.18":            {Internal: true},
		"2001:4860:4860::8888": {},
		"203.0.113.7":          {},
		"8.8.8.8":              google,
	} {
		row := auditRowOf(t, e, callFrom(t, e, ip, "curl/8.5.0", key, "/v1/chat/completions", echoChat, 200))
		if row.ClientIP != ip || !reflect.DeepEqual(row.ClientIPLocation, want) {
			t.Errorf("%s reads %q %+v, want %+v", ip, row.ClientIP, row.ClientIPLocation, want)
		}
	}
	// A record without an address has no place either, not even an unknown one.
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now(), RequestID: "old", User: "bob", Capability: "model:mock/echo", Status: "ok"}); err != nil {
		t.Fatal(err)
	}
	if w := limitsResponse(e, http.MethodGet, "/admin/api/audit?request_id=old", "alice", "", ""); w.Code != 200 || strings.Contains(w.Body.String(), "client_ip") {
		t.Errorf("a record without an address: %d %s", w.Code, w.Body)
	}

	callFrom(t, e, "8.8.8.8", "curl/8.5.0", key, "/v1/chat/completions", echoChat, 200)
	read := func(path, user string) string {
		return limitsResponse(e, http.MethodGet, path, user, "", "").Body.String()
	}
	for path, user := range map[string]string{"/admin/api/audit": "alice", "/admin/api/people/bob/keys": "alice", "/portal/api/keys": "bob"} {
		if raw := read(path, user); !strings.Contains(raw, google.Operator) {
			t.Errorf("%s for %s has no location: %s", path, user, raw)
		}
	}
	for _, path := range []string{"/admin/api/audit", "/admin/api/people/bob/keys", "/portal/api/keys", "/portal/api/usage", "/portal/api/sessions?infer=1"} {
		if raw := read(path, "carol"); strings.Contains(raw, google.Operator) || strings.Contains(raw, "_location") {
			t.Errorf("a member reads the location of another at %s: %s", path, raw)
		}
	}
	if raw := read("/admin/api/audit.csv", "alice"); !strings.Contains(raw, "8.8.8.8") || strings.Contains(raw, google.Operator) {
		t.Errorf("the CSV has the address and no location: %s", raw)
	}
	if raw := stored(); !strings.Contains(raw, "8.8.8.8") || strings.Contains(raw, google.Operator) || strings.Contains(raw, google.Area) {
		t.Error("the location was written to the database")
	}
}

// The options of the member filter: every service account by its present name.
func TestPeopleListsServiceAccounts(t *testing.T) {
	f := newSvcFixture(t)
	list := func() string {
		var out map[string]json.RawMessage
		if err := json.Unmarshal(f.req(http.MethodGet, "/admin/api/people", "", "", f.admin, 200).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(out["service_accounts"])), "")
	}
	if got := list(); got != "[]" {
		t.Fatalf("without service accounts: %s", got)
	}
	a := f.account("Report job")
	a.change(http.MethodPut, "", `"name":"Nightly","owner":"alice","groups":["eng"]`)
	a.change(http.MethodPost, "/disable", "")
	if got, want := list(), `[{"id":"`+a.ID+`","name":"Nightly"}]`; got != want {
		t.Errorf("renamed and disabled: %s, want %s", got, want)
	}
	if raw := f.req(http.MethodGet, "/admin/api/people", "", "", f.member, 403).Body.String(); strings.Contains(raw, a.ID) {
		t.Errorf("a member reads the service accounts: %s", raw)
	}
	f.unreadable(true)
	if got := list(); got != "" {
		t.Errorf("a failed read must leave the list out: %s", got)
	}
}

type svcAccount struct {
	f        svcFixture
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	key      string
}

func (f svcFixture) account(name string) *svcAccount {
	f.t.Helper()
	a := &svcAccount{f: f}
	if err := json.Unmarshal(f.req(http.MethodPost, svcPath, `{"revision":0,"name":"`+name+`","owner":"alice","groups":["eng"]}`, "", f.admin, 201).Body.Bytes(), a); err != nil {
		f.t.Fatal(err)
	}
	var issued struct {
		Key      string `json:"key"`
		Revision uint64 `json:"revision"`
	}
	if err := json.Unmarshal(f.req(http.MethodPost, svcPath+"/"+a.ID+"/keys", fmt.Sprintf(`{"revision":%d,"name":"runner"}`, a.Revision), "", f.admin, 201).Body.Bytes(), &issued); err != nil {
		f.t.Fatal(err)
	}
	a.key, a.Revision = issued.Key, issued.Revision
	return a
}

func (a *svcAccount) change(method, path, fields string) {
	a.f.t.Helper()
	body := fmt.Sprintf(`{"revision":%d`, a.Revision)
	if fields != "" {
		body += "," + fields
	}
	if err := json.Unmarshal(a.f.req(method, svcPath+"/"+a.ID+path, body+"}", "", a.f.admin, 200).Body.Bytes(), a); err != nil {
		a.f.t.Fatal(err)
	}
}

func (f svcFixture) sql(query string, args ...any) {
	f.t.Helper()
	if _, err := f.g.Access.SQLiteStore().DB().Exec(query, args...); err != nil {
		f.t.Fatal(err)
	}
}

func (f svcFixture) unreadable(on bool) {
	f.t.Helper()
	if on {
		f.sql(`ALTER TABLE service_accounts RENAME TO away`)
	} else {
		f.sql(`ALTER TABLE away RENAME TO service_accounts`)
	}
}

// Every answer with a sender says who the service account is now, so that no page
// has to work out from an older list whether it still exists.
func TestAnswersNameTheServiceAccount(t *testing.T) {
	f := newSvcFixture(t)
	if err := f.g.Ledger.AttachStore(f.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	other := f.account("Other")
	f.sendAs(other.key)
	f.sendAs("kb")
	// A page that is already open asks the same addresses again.
	verdicts := func(id string) map[string]string {
		t.Helper()
		out := map[string]string{}
		seen := func(path string, user any, verdict any) {
			if user == id {
				raw, _ := json.Marshal(verdict)
				out[path] = string(raw)
			}
		}
		get := func(path string) (doc map[string]any) {
			if err := json.Unmarshal(f.req(http.MethodGet, path, "", "", f.admin, 200).Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			return doc
		}
		each := func(path, list string) {
			for _, row := range get(path)[list].([]any) {
				row := row.(map[string]any)
				seen(strings.Split(path, "?")[0], row["user"], row["service_account"])
				if row["user"] == "bob" && row["service_account"] != nil {
					t.Errorf("%s calls a person a service account: %v", path, row)
				}
			}
		}
		each("/admin/api/audit?capability=model:", "rows")
		each("/admin/api/sessions", "sessions")
		each("/admin/api/sessions/live", "sessions")
		each("/admin/api/stats/flows", "flows")
		if plain := get("/admin/api/audit?capability=model:&user=bob")["choices"].(map[string]any); plain["service_account"] != nil {
			t.Errorf("bob is no service account: %v", plain)
		}
		choices := get("/admin/api/audit?capability=model:&user=" + id)["choices"].(map[string]any)
		if asked, ok := choices["service_account"].(map[string]any); ok {
			delete(asked, "id")
			seen("filter", id, asked)
		}
		return out
	}
	want := func(when, id, verdict string) {
		t.Helper()
		got := verdicts(id)
		for _, path := range []string{"/admin/api/audit", "/admin/api/sessions", "/admin/api/sessions/live", "/admin/api/stats/flows", "filter"} {
			if got[path] != verdict {
				t.Errorf("%s, %s says %q, want %s", when, path, got[path], verdict)
			}
		}
	}
	a := f.account("Report job")
	id := f.sendAs(a.key)
	want("created after the first answer", a.ID, `{"name":"Report job"}`)
	if row := f.req(http.MethodGet, "/admin/api/audit?request_id="+id, "", "", f.admin, 200).Body.String(); !strings.Contains(row, `"name": "Report job"`) {
		t.Errorf("the record: %s", row)
	}
	a.change(http.MethodPut, "", `"name":"Nightly","owner":"alice","groups":["eng"]`)
	want("renamed", a.ID, `{"name":"Nightly"}`)
	a.change(http.MethodPost, "/disable", "")
	want("disabled", a.ID, `{"name":"Nightly"}`)
	f.unreadable(true)
	want("unreadable after a good read", a.ID, `{}`)
	f.unreadable(false)
	want("readable again", a.ID, `{"name":"Nightly"}`)

	f.sql(`DELETE FROM service_accounts WHERE id = ?`, a.ID)
	want("deleted", a.ID, `{"deleted":true}`)
	want("another one", other.ID, `{"name":"Other"}`)

	for _, path := range []string{"/admin/api/audit.csv", "/admin/api/usage/export.csv"} {
		if raw := f.req(http.MethodGet, path, "", "", f.admin, 200).Body.String(); !strings.Contains(raw, other.ID) || strings.Contains(raw, "Other") {
			t.Errorf("%s keeps the ID: %s", path, raw)
		}
	}
	for _, path := range []string{"/portal/api/sessions", "/portal/api/sessions/live", "/portal/api/usage"} {
		if raw := f.req(http.MethodGet, path, "", "", f.member, 200).Body.String(); strings.Contains(raw, "service_account") || strings.Contains(raw, "svc_") {
			t.Errorf("a member reads about service accounts at %s: %s", path, raw)
		}
	}
	for _, path := range []string{"/admin/api/audit", "/admin/api/sessions", "/admin/api/stats/flows"} {
		f.req(http.MethodGet, path, "", "", f.member, 403)
	}
}

// One answer reads the names once, however many records it has, and not at all without one.
func TestServiceAccountNamesAreReadOnce(t *testing.T) {
	f := newSvcFixture(t)
	a := f.account("Report job")
	kind := access.PrincipalKindService
	names := f.g.callerAccounts(t.Context())
	if human := "human"; names(&human, "bob") != nil || names(nil, "bob") != nil || names(&human, a.ID) != nil {
		t.Error("a person is not a service account")
	}
	if got := names(&kind, a.ID); got == nil || got.Name != "Report job" {
		t.Fatalf("got %+v", got)
	}
	f.unreadable(true)
	if got := names(nil, a.ID); got == nil || got.Name != "Report job" {
		t.Errorf("the second record read the names again: %+v", got)
	}
}

// sendAs makes one model request with a key, inside a session of that key, and returns its ID.
func (f svcFixture) sendAs(key string) string {
	f.t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(echoChat))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+key)
	r.Header.Set("X-Tollarch-Session-Id", fmt.Sprintf("nightly-%x", sha256.Sum256([]byte(key))))
	w := httptest.NewRecorder()
	f.requestHandler().ServeHTTP(w, r)
	f.g.Bus.Wait()
	if w.Code != 200 {
		f.t.Fatalf("%d %s", w.Code, w.Body)
	}
	return w.Header().Get("X-Tollarch-Request-Id")
}

// The search knows a service account by the name that the list shows. Names that
// cannot be read are never an empty result without a word.
func TestSearchFindsServiceAccountsByName(t *testing.T) {
	f := newSvcFixture(t)
	if err := f.g.Ledger.AttachStore(f.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	var bob string
	for _, p := range f.g.Access.People() {
		if p.User == "bob" {
			bob = p.Name
		}
	}
	namesake, other := f.account(bob), f.account("Report job")
	for _, key := range []string{"kb", namesake.key, other.key} {
		f.sendAs(key)
	}
	search := func(q string) (senders string, incomplete bool) {
		t.Helper()
		var out struct {
			Rows []struct {
				User string `json:"user"`
			} `json:"rows"`
			Matched    int  `json:"matched"`
			Incomplete bool `json:"search_incomplete"`
		}
		path := "/admin/api/audit?capability=model:&q=" + url.QueryEscape(q)
		if err := json.Unmarshal(f.req(http.MethodGet, path, "", "", f.admin, 200).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var users []string
		for _, r := range out.Rows {
			users = append(users, r.User)
		}
		if out.Matched != len(users) {
			t.Errorf("%q: %d rows, matched %d", q, len(users), out.Matched)
		}
		slices.Sort(users)
		return strings.Join(users, " "), out.Incomplete
	}
	want := func(when, q, users string, incomplete bool) {
		t.Helper()
		if got, missing := search(q); got != users || missing != incomplete {
			t.Errorf("%s, %q finds %q (incomplete %v), want %q (%v)", when, q, got, missing, users, incomplete)
		}
	}
	csv := "/admin/api/audit.csv?capability=model:&q=report"
	want("by name", "report JOB", other.ID, false)
	want("a member with the same name", bob, "bob "+namesake.ID, false)
	want("by ID", other.ID, other.ID, false)
	want("nobody", "nightly", "", false)
	if raw := f.req(http.MethodGet, csv, "", "", f.admin, 200).Body.String(); !strings.Contains(raw, other.ID) || strings.Contains(raw, namesake.ID) {
		t.Errorf("the CSV has the rows of the list: %s", raw)
	}

	f.unreadable(true)
	want("unreadable", "report job", "", true)
	want("unreadable", bob, "bob", true)
	want("unreadable, other rows left out", other.ID, other.ID, true)
	want("unreadable, nothing left out", "o", "bob "+strings.Join(sorted(namesake.ID, other.ID), " "), false)
	want("unreadable without a search", "", "bob "+strings.Join(sorted(namesake.ID, other.ID), " "), false)
	// A file cannot say that rows are missing.
	f.req(http.MethodGet, csv, "", "", f.admin, 503)
	f.req(http.MethodGet, "/admin/api/audit.csv?capability=model:", "", "", f.admin, 200)
}

func sorted(ids ...string) []string { slices.Sort(ids); return ids }

// A record from before records had a kind is told by the ID, in every answer. Who
// may see and pause its session stays as it was.
func TestRecordsWithoutAKindNameTheServiceAccount(t *testing.T) {
	for _, stored := range []any{nil, ""} {
		f := newSvcFixture(t)
		if err := f.g.Ledger.AttachStore(f.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		a := f.account("Report job")
		f.sendAs(a.key)
		f.sendAs("kb")
		f.sql(`UPDATE ledger_events SET principal_kind = ?`, stored)
		type row struct {
			ID      string         `json:"id"`
			User    string         `json:"user"`
			Kind    string         `json:"principal_kind"`
			Account *callerAccount `json:"service_account"`
			Pause   *pauseStatus   `json:"pause"`
		}
		read := func(path, list string) (service row) {
			t.Helper()
			var out map[string]json.RawMessage
			var rows []row
			if err := json.Unmarshal(f.req(http.MethodGet, path, "", "", f.admin, 200).Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(out[list], &rows); err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				if r.User == a.ID {
					service = r
				} else if r.Account != nil || r.Kind == "service" {
					t.Errorf("%v, %s calls %s a service account", stored, path, r.User)
				}
			}
			if service.Account == nil || service.Account.Name != "Report job" {
				t.Errorf("%v, %s: %+v", stored, path, service)
			}
			return service
		}
		read("/admin/api/audit?capability=model:", "rows")
		read("/admin/api/stats/flows", "flows")
		s := read("/admin/api/sessions", "sessions")
		if s.Kind != "service" {
			t.Errorf("%v, the session is of a %q", stored, s.Kind)
		}
		read("/admin/api/sessions/live", "sessions")

		if raw := f.req(http.MethodGet, "/portal/api/sessions", "", "", f.member, 200).Body.String(); strings.Contains(raw, s.ID) {
			t.Errorf("%v, a member sees the session: %s", stored, raw)
		}
		f.req(http.MethodPost, "/portal/api/sessions/"+s.ID+"/pause", `{"revision":0,"minutes":5}`, "", f.member, 404)
		f.req(http.MethodPost, "/admin/api/sessions/"+s.ID+"/pause", `{"revision":0,"minutes":5}`, "", f.admin, 200)
		for _, path := range []string{"/admin/api/sessions", "/admin/api/sessions/live"} {
			if got := read(path, "sessions"); got.Pause == nil || got.Pause.PausedUntil == nil {
				t.Errorf("%v, %s does not show the pause: %+v", stored, path, got)
			}
		}
		// The pause outlives the records.
		f.sql(`DELETE FROM ledger_events`)
		read("/admin/api/sessions/live", "sessions")
	}
}
