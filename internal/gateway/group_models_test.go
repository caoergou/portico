package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
)

func modelsFixture(t *testing.T, e *env, names ...string) {
	t.Helper()
	t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", "test-upstream-only")
	for _, name := range names {
		c := testChannel("http://127.0.0.1:1")
		c.ID, c.PublicModel = name, name
		if _, err := e.g.saveChannel(c, true); err != nil {
			t.Fatal(err)
		}
	}
}

func groupAccessOf(t *testing.T, e *env, group string) groupAccess {
	t.Helper()
	groups := entitlements(t, e).Groups
	return groups[slices.IndexFunc(groups, func(g groupView) bool { return g.Name == group })].Access
}

func putGroupModels(e *env, group, revision string, add, remove []string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(groupModelsChange{Revision: revision, Add: add, Remove: remove})
	return limitsResponse(e, "PUT", "/admin/api/groups/"+group+"/models", "alice", "", string(body))
}

func groupModelEvents(t *testing.T, e *env) []access.AuditEvent {
	t.Helper()
	rows, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "group.models.update"})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func setModelGroups(t *testing.T, e *env, model string, groups ...string) {
	t.Helper()
	capability := "model:managed/" + model
	if _, err := e.g.Access.SetModelGroups(capability, e.g.Access.ModelGroups(capability).Revision, groups); err != nil {
		t.Fatal(err)
	}
}

// eachStore runs a test on SQLite and, where a server is named, on PostgreSQL.
func eachStore(t *testing.T, test func(t *testing.T, e *env)) {
	t.Run("sqlite", func(t *testing.T) { test(t, limitsFixture(t)) })
	t.Run("postgres", func(t *testing.T) { test(t, postgresFixture(t, postgresTestDSN(t))) })
}

func TestGroupModelsWrite(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		modelsFixture(t, e, "one", "two", "three")
		setModelGroups(t, e, "one", "design", "frugal")
		read := groupAccessOf(t, e, "design")
		// An edit of another group is no conflict, even on the same model.
		setModelGroups(t, e, "two", "frugal")
		w := putGroupModels(e, "design", read.Revision, []string{"managed/two", "managed/three"}, []string{"managed/one"})
		var out struct{ Revision string }
		if err := json.Unmarshal(w.Body.Bytes(), &out); w.Code != 200 || err != nil {
			t.Fatalf("save: %d %s", w.Code, w.Body)
		}
		after := groupAccessOf(t, e, "design")
		if !slices.Equal(after.Models, []string{"managed/three", "managed/two"}) || after.Revision != out.Revision || out.Revision == read.Revision {
			t.Fatalf("after the save: %+v, answered %q", after, out.Revision)
		}
		if one, two := e.g.Access.ModelGroups("model:managed/one").Groups, e.g.Access.ModelGroups("model:managed/two").Groups; !slices.Equal(one, []string{"frugal"}) || !slices.Equal(two, []string{"design", "frugal"}) {
			t.Fatalf("other groups changed: %v %v", one, two)
		}
		events := groupModelEvents(t, e)
		if len(events) != 1 || events[0].TargetKind != "group" || events[0].TargetID != "design" || events[0].Actor != "alice" || events[0].RequestID == "" ||
			!slices.Equal(events[0].Changes, []access.AuditChange{{Field: "models_added", To: "three, two"}, {Field: "models_removed", To: "one"}}) {
			t.Fatalf("audit: %+v", events)
		}
		// The same write again is stale: nothing is saved twice.
		if w := putGroupModels(e, "design", read.Revision, []string{"managed/two"}, nil); w.Code != 409 {
			t.Fatalf("stale: %d %s", w.Code, w.Body)
		}
		// With the present revision it changes nothing and records nothing.
		if w := putGroupModels(e, "design", out.Revision, []string{"managed/two"}, nil); w.Code != 200 || len(groupModelEvents(t, e)) != 1 {
			t.Fatalf("no change: %d %s", w.Code, w.Body)
		}
	})
}

func TestGroupModelsWriteRefusals(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		modelsFixture(t, e, "one", "two", "file-model")
		e.g.Cfg.Groups["filed"] = config.Group{Allow: []string{"model:managed/file-*", "model:mock/echo"}}
		read := groupAccessOf(t, e, "filed")
		if !slices.Equal(read.Configured, []string{"managed/file-model", "mock/echo"}) {
			t.Fatalf("configured: %v", read.Configured)
		}
		for name, tc := range map[string]struct {
			group, revision string
			add, remove     []string
			status          int
			kind            string
		}{
			"locked model":      {"filed", read.Revision, []string{"managed/one"}, []string{"managed/file-model"}, 400, "configured_model"},
			"locked, to add":    {"filed", read.Revision, []string{"managed/one", "managed/file-model"}, nil, 400, "configured_model"},
			"model of the file": {"filed", read.Revision, []string{"managed/one"}, []string{"mock/echo"}, 400, "configured_model"},
			"unknown model":     {"filed", read.Revision, []string{"managed/one", "managed/zz-gone"}, nil, 400, "unknown_model"},
			"unknown provider":  {"filed", read.Revision, []string{"managed/one", "nobody/x"}, nil, 400, "unknown_model"},
			"administrators":    {"admins", groupAccessOf(t, e, "admins").Revision, []string{"managed/one"}, nil, 400, "admin_group"},
			"unknown group":     {"nobody", read.Revision, []string{"managed/one"}, nil, 404, "unknown_group"},
			"stale":             {"filed", "0", []string{"managed/one"}, nil, 409, "access_changed"},
			"no revision":       {"filed", "", []string{"managed/one"}, nil, 400, "invalid_request_error"},
			"nothing":           {"filed", read.Revision, nil, nil, 400, "invalid_request_error"},
			"both":              {"filed", read.Revision, []string{"managed/one"}, []string{"managed/one"}, 400, "invalid_request_error"},
		} {
			w := putGroupModels(e, tc.group, tc.revision, tc.add, tc.remove)
			var out struct {
				Error struct{ Type, Message string }
			}
			_ = json.Unmarshal(w.Body.Bytes(), &out)
			if name == "stale" && out.Error.Message != "Access for this group changed. Read it again before saving." {
				t.Error(out.Error.Message)
			}
			if w.Code != tc.status || out.Error.Type != tc.kind || out.Error.Message == "" || w.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Errorf("%s: %d %s", name, w.Code, w.Body)
			}
		}
		if got := e.g.Access.ModelGroups("model:managed/one"); got.Revision != 0 || len(groupModelEvents(t, e)) != 0 {
			t.Fatalf("a refused write left %+v and %d records", got, len(groupModelEvents(t, e)))
		}
	})
}

// A model that was removed cannot be allowed. A page read before the name was
// given up cannot allow the model that has the name afterwards.
func TestGroupModelsWriteAfterARemoval(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		modelsFixture(t, e, "one", "two", "three")
		setModelGroups(t, e, "one", "design")
		setModelGroups(t, e, "two", "design")
		account := func(model string) string {
			rows := e.g.channels.snapshot()
			return rows[slices.IndexFunc(rows, func(c Channel) bool { return c.PublicModel == model })].ConnectionID
		}
		refused := func(step, revision, model string, status int, kind string) {
			t.Helper()
			if w := putGroupModels(e, "design", revision, []string{"managed/" + model}, nil); w.Code != status || !strings.Contains(w.Body.String(), kind) {
				t.Errorf("%s: %d %s", step, w.Code, w.Body)
			}
		}
		publish := func(id, model string) {
			t.Helper()
			c := testChannel("http://127.0.0.1:1")
			c.ID, c.PublicModel = id, model
			if _, err := e.g.saveChannel(c, true); err != nil {
				t.Fatal(err)
			}
		}
		// The group never had this model, so its own grants stay the same.
		before := groupAccessOf(t, e, "design").Revision
		if err := e.g.archiveRoutes(refsOf(t, e, account("three"), "three"), e.g.defaultAuditActor()); err != nil {
			t.Fatal(err)
		}
		refused("removed", groupAccessOf(t, e, "design").Revision, "three", 400, "unknown_model")
		publish("three-again", "three")
		refused("published again", before, "three", 409, "access_changed")

		before = groupAccessOf(t, e, "design").Revision
		if err := e.g.renameModel(modelRenameRequest{Model: "three", Name: "four", Routes: refsOf(t, e, account("three"), "three")}, e.g.defaultAuditActor()); err != nil {
			t.Fatal(err)
		}
		publish("three-new", "three")
		refused("name used again", before, "three", 409, "access_changed")

		before = groupAccessOf(t, e, "design").Revision
		if err := e.g.archiveRoutes(refsOf(t, e, account("two"), "two"), e.g.defaultAuditActor()); err != nil {
			t.Fatal(err)
		}
		if after := groupAccessOf(t, e, "design"); !slices.Equal(after.Models, []string{"managed/one"}) || after.Revision == before {
			t.Errorf("after the removal of a model of the group: %+v", after)
		}
	})
}

// A failure in the middle of the write leaves no part of it.
func TestGroupModelsWriteIsAtomic(t *testing.T) {
	e := limitsFixture(t)
	modelsFixture(t, e, "one", "two")
	read := groupAccessOf(t, e, "design")
	for _, trigger := range []string{
		`BEFORE INSERT ON model_group_policies WHEN NEW.capability = 'model:managed/two'`, `BEFORE INSERT ON audit_events WHEN NEW.action = 'group.models.update'`,
	} {
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER broken ` + trigger + ` BEGIN SELECT RAISE(ABORT, 'simulated failure'); END`); err != nil {
			t.Fatal(err)
		}
		if w := putGroupModels(e, "design", read.Revision, []string{"managed/one", "managed/two"}, nil); w.Code != 500 || strings.Contains(w.Body.String(), "simulated") {
			t.Fatalf("broken write: %d %s", w.Code, w.Body)
		}
		if now := groupAccessOf(t, e, "design"); len(now.Models) != 0 || now.Revision != read.Revision {
			t.Fatalf("part of the write stayed: %+v", now)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`DROP TRIGGER broken`); err != nil {
			t.Fatal(err)
		}
	}
	if w := putGroupModels(e, "design", read.Revision, []string{"managed/one", "managed/two"}, nil); w.Code != 200 {
		t.Fatalf("another try: %d %s", w.Code, w.Body)
	}
}

// Writers of one group on the same read: one wins. Writers of different groups all do.
func concurrentGroupModels(t *testing.T, replicas ...*env) {
	t.Helper()
	groups := []string{"design", "ops"}
	for _, e := range replicas {
		e.g.Cfg.Groups["ops"] = config.Group{}
	}
	read := map[string]string{}
	for _, group := range groups {
		read[group] = groupAccessOf(t, replicas[0], group).Revision
	}
	codes := make([]int, 8)
	var wait sync.WaitGroup
	for i := range codes {
		e, group := replicas[i%len(replicas)], groups[i/2%2]
		body := fmt.Sprintf(`{"revision":%q,"add":["managed/one","managed/two"]}`, read[group])
		wait.Go(func() {
			codes[i] = limitsResponse(e, "PUT", "/admin/api/groups/"+group+"/models", "alice", "", body).Code
		})
	}
	wait.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{200, 200, 409, 409, 409, 409, 409, 409}) {
		t.Fatalf("codes: %v", codes)
	}
	for _, e := range replicas {
		for _, model := range []string{"one", "two"} {
			if got := e.g.Access.ModelGroups("model:managed/" + model).Groups; !slices.Equal(got, groups) {
				t.Fatalf("%s: %v", model, got)
			}
		}
		if events := groupModelEvents(t, e); len(events) != 2 {
			t.Fatalf("%d audit records", len(events))
		}
	}
}

func TestGroupModelsConcurrentWrites(t *testing.T) {
	e := limitsFixture(t)
	modelsFixture(t, e, "one", "two")
	concurrentGroupModels(t, e)
}

func TestGroupModelsTwoReplicas(t *testing.T) {
	dsn := postgresTestDSN(t)
	a := postgresFixture(t, dsn)
	modelsFixture(t, a, "one", "two")
	b := postgresFixture(t, dsn)
	concurrentGroupModels(t, a, b)
	// b still lists the old name. A rename moves the grants, so its write must not bring back one for the old name.
	for _, statement := range []string{`UPDATE deployments SET public_model = 'renamed' WHERE public_model = 'two'`,
		`UPDATE model_group_policies SET capability = 'model:managed/renamed' WHERE capability = 'model:managed/two'`} {
		if _, err := a.g.Access.SQLiteStore().DB().Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	old, revision := []string{"managed/two"}, groupAccessOf(t, b, "design").Revision
	for _, w := range []*httptest.ResponseRecorder{putGroupModels(b, "design", revision, old, nil), putGroupModels(b, "design", revision, nil, old)} {
		if w.Code != 400 || !strings.Contains(w.Body.String(), "unknown_model") {
			t.Fatalf("renamed on the other replica: %d %s", w.Code, w.Body)
		}
	}
}

func TestGroupModelsCredentials(t *testing.T) {
	e := limitsFixture(t)
	modelsFixture(t, e, "one")
	e.g.Cfg.Profile = "selfhost"
	revision := func() string {
		reach, err := e.g.Access.GroupReach()
		if err != nil {
			t.Fatal(err)
		}
		return reach.Revision("design")
	}
	for _, tc := range []struct {
		header, value, user string
		status              int
	}{
		{"", "", "", 401},
		{"Authorization", "Bearer ka", "", 403},
		{"Authorization", "bearer ka", "alice", 403},
		{"Authorization", "Bearer", "alice", 403},
		{"X-API-Key", "ka", "alice", 403},
		{"", "", "bob", 403},
		{"", "", "alice", 200},
	} {
		r := httptest.NewRequest(http.MethodPut, "/admin/api/groups/design/models", strings.NewReader(fmt.Sprintf(`{"revision":%q,"add":["managed/one"]}`, revision())))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", e.g.Cfg.PublicURL)
		if tc.header != "" {
			r.Header.Set(tc.header, tc.value)
		}
		if tc.user != "" {
			c := httptest.NewRecorder()
			setSession(e.g, c, tc.user, time.Hour)
			r.AddCookie(c.Result().Cookies()[0])
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		if granted := len(e.g.Access.ModelGroups("model:managed/one").Groups) > 0; w.Code != tc.status || granted != (tc.status == 200) {
			t.Errorf("%q as %q: %d, granted %v, %s", tc.header, tc.user, w.Code, granted, w.Body)
		}
	}
	// Another site cannot use the session.
	r := httptest.NewRequest(http.MethodPut, "/admin/api/groups/design/models", strings.NewReader(fmt.Sprintf(`{"revision":%q,"remove":["managed/one"]}`, revision())))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "https://elsewhere.test")
	c := httptest.NewRecorder()
	setSession(e.g, c, "alice", time.Hour)
	r.AddCookie(c.Result().Cookies()[0])
	w := httptest.NewRecorder()
	if e.requestHandler().ServeHTTP(w, r); w.Code != 403 {
		t.Errorf("another origin: %d", w.Code)
	}
}

func TestGroupSearchGrant(t *testing.T) {
	e := limitsFixture(t)
	admin := limitsRequest(t, e, "PUT", "/admin/api/groups/admins/models", "alice", "", fmt.Sprintf(`{"revision":%q,"web_search":false}`, groupAccessOf(t, e, "admins").Revision), 400)
	if !strings.Contains(admin.Body.String(), "web search") || strings.Contains(admin.Body.String(), "every model") {
		t.Error(admin.Body.String())
	}
	e.g.Cfg.Groups["design"] = config.Group{}
	_, service := serviceAccountIn(t, e, "search job", "design")
	group := groupAccessOf(t, e, "design")
	put := func(rev string, allow bool, want int) {
		limitsRequest(t, e, "PUT", "/admin/api/groups/design/models", "alice", "", fmt.Sprintf(`{"revision":%q,"web_search":%t}`, rev, allow), want)
	}
	check := func(allow bool, status int) {
		if groupAccessOf(t, e, "design").WebSearch != allow {
			t.Fatal("group verdict")
		}
		for _, key := range []string{"kc", service} {
			limitsRequest(t, e, "POST", "/v1/search", "", key, searchBody, status)
		}
	}
	check(false, 403)
	put(group.Revision, true, 200)
	check(true, 200)
	put(group.Revision, false, 409)
	check(true, 200)
	put(groupAccessOf(t, e, "design").Revision, false, 200)
	check(false, 403)
	if len(groupModelEvents(t, e)) != 2 {
		t.Fatal("audit count")
	}
	locked := groupAccessOf(t, e, "eng")
	if !locked.WebSearch || !locked.SearchConfigured {
		t.Fatal(locked)
	}
	limitsRequest(t, e, "PUT", "/admin/api/groups/eng/models", "alice", "", fmt.Sprintf(`{"revision":%q,"web_search":false}`, locked.Revision), 400)
}
