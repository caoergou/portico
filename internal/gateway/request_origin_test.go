package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func originOfRecord(t *testing.T, e *env, id string) string {
	t.Helper()
	row := auditRowOf(t, e, id)
	return strings.TrimSuffix(row.Origin+"/"+row.Tested, "/")
}

// Every way to call a model leaves its origin, and a test names what it was
// about and who ran it.
func TestEveryRequestRecordsItsOrigin(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	srv, _, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "origins", srv.URL+"/v1", "test-s3u8-5c21-8", nil, nil)
	read := func(query string) []auditedRow {
		t.Helper()
		_, _, raw := e.doAdminCookie(http.MethodGet, "/admin/api/audit?capability=model:&"+query, admin, nil)
		var got listedRequests
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("%v %s", err, raw)
		}
		return got.Rows
	}
	seen := map[string]bool{}
	run := func(name, path string, cookie *http.Cookie, body any, user, origin, tested string) {
		t.Helper()
		if code, _, raw := e.doAdminCookie(http.MethodPost, path, cookie, body); code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		found := 0
		for _, r := range read("origin=all") {
			if seen[r.RequestID] {
				continue
			}
			seen[r.RequestID] = true
			found++
			if r.User != user || r.Origin != origin || r.Tested != tested || r.RequestedModel != "model-a" {
				t.Errorf("%s: %s %q %q %q", name, r.User, r.Origin, r.Tested, r.RequestedModel)
			}
		}
		if found == 0 {
			t.Errorf("%s left no record", name)
		}
	}
	run("publish", "/admin/api/connections/origins/publish", admin, e.publishBody("origins", []string{"model-a"}, map[string]any{"groups": []string{"eng"}}), "alice", "test", "route")
	route := func() (string, uint64) {
		d := e.g.listConnections()[0].Deployments[0]
		return d.ID, d.Revision
	}
	id, revision := route()
	run("route test", "/admin/api/channels/"+id+"/probe", admin, nil, "alice", "test", "route")
	run("provider test", "/admin/api/suppliers/test", admin, map[string]any{"routes": []map[string]any{{"id": id, "revision": revision}}}, "alice", "test", "route")
	for _, feature := range probeFeatures {
		if feature != "disconnect" && feature != "streaming" { // the fake provider does not stream
			run(feature, "/admin/api/channels/"+id+"/feature-probes", admin, map[string]any{"revision": revision, "protocol": "openai-chat", "feature": feature}, "alice", "test", feature)
		}
	}
	chat := map[string]any{"model": "model-a", "messages": []map[string]string{{"role": "user", "content": "hi"}}}
	run("quick trial", "/portal/api/try", member, map[string]any{"model": "model-a"}, "bob", "trial", "")
	run("trial", "/portal/api/try/chat/completions", member, chat, "bob", "trial", "")
	run("trial of an administrator", "/portal/api/try/chat/completions", admin, chat, "alice", "trial", "")

	if len(read("")) != 3 || len(read("origin=trial")) != 3 || len(read("origin=client")) != 0 {
		t.Errorf("listed %d, trials %d, client requests %d", len(read("")), len(read("origin=trial")), len(read("origin=client")))
	}
	// A member sees the own trials, and never a test or the field.
	_, _, usage := e.doAdminCookie(http.MethodGet, "/portal/api/usage", admin, nil)
	if n := strings.Count(usage, `"request_id"`); n != 1 || strings.Contains(usage, `"origin"`) || strings.Contains(usage, `"tested"`) {
		t.Errorf("the usage of the administrator has %d requests: %s", n, usage)
	}
}

// A replica that only serves model calls records who sent them too.
func TestProxyReplicaRecordsTheSource(t *testing.T) {
	e := limitsFixture(t)
	e.g.SetRole(RoleProxy)
	r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer kb")
	r.Header.Set("User-Agent", "codex_cli_rs/0.46.0")
	r.RemoteAddr = "203.0.113.7:4000"
	w := httptest.NewRecorder()
	e.g.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	e.g.Bus.Wait()
	e.g.SetRole(RoleAll) // the console reads the records of the replica
	row := auditRowOf(t, e, w.Header().Get("X-Tollarch-Request-Id"))
	if row.Origin != meter.OriginClient || row.ClientIP != "203.0.113.7" || row.Client != "codex" {
		t.Fatalf("recorded %q from %q, %q", row.Origin, row.ClientIP, row.Client)
	}
}

// Nothing that a client sends changes the origin of its request.
func TestClientCannotChooseTheOrigin(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	for _, origin := range []string{"test", "trial", "all"} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?origin="+origin,
			strings.NewReader(`{"model":"mock/echo","origin":"`+origin+`","tested":"route","metadata":{"origin":"`+origin+`"},"messages":[{"role":"user","content":"hi"}]}`))
		for _, name := range []string{"Origin", "X-Origin", "X-Tollarch-Origin", "X-Tollarch-Client", "X-Tollarch-Tested", "Referer"} {
			r.Header.Set(name, origin)
		}
		r.Header.Set("User-Agent", origin+"/1.0")
		r.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
		if got := originOfRecord(t, e, w.Header().Get("X-Tollarch-Request-Id")); got != "client" {
			t.Errorf("claiming %s: recorded %q", origin, got)
		}
	}
}

// Exercise the shared demo with Bob's own key, then read both records as
// Alice. An exact request_id lookup alone cannot test the Client filter.
func TestPublicDemoClientOrigin(t *testing.T) {
	e := limitsFixture(t)
	e.g.PublicDemo = &PublicDemo{}
	issued := limitsResponse(e, "POST", "/portal/api/keys", "bob", "", `{"name":"demo-laptop"}`)
	var key struct {
		Key  string    `json:"key"`
		Meta listedKey `json:"meta"`
	}
	if issued.Code != 201 || json.Unmarshal(issued.Body.Bytes(), &key) != nil || key.Key == "" || key.Meta.ID == "" {
		t.Fatalf("could not issue a personal key: HTTP %d", issued.Code)
	}

	const path = "/v1/chat/completions?origin=trial"
	limitsRequest(t, e, "POST", path, "bob", "", limitsChat, 401) // a cookie alone is not a client key
	call := func(want int) auditedRow {
		t.Helper()
		id := callFrom(t, e, "203.0.113.7", "codex_cli_rs/0.46.0", key.Key, path, limitsChat, want)
		row := auditRowOf(t, e, id)
		if row.RequestID != id || row.User != "bob" || row.KeyID != key.Meta.ID || row.Key != "demo-laptop" {
			t.Errorf("HTTP %d: record does not match Bob's key and request ID", want)
		}
		if row.ClientIP != "" || row.Client != "" || row.ClientVersion != "" {
			t.Errorf("HTTP %d: recorded visitor metadata", want)
		}
		if row.Origin != meter.OriginClient || row.Tested != "" {
			t.Errorf("HTTP %d: origin %q, tested %q, want client only", want, row.Origin, row.Tested)
		}
		filtered := limitsRequest(t, e, "GET", "/admin/api/audit?origin=client&q="+id, "alice", "", "", 200)
		var page struct {
			listedRequests
			Unknown int `json:"unknown_origin"`
		}
		if err := json.Unmarshal(filtered.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Matched != 1 || page.Unknown != 0 || len(page.Rows) != 1 || page.Rows[0].RequestID != id {
			t.Errorf("HTTP %d: client filter for %s matched %d, unknown %d, listed %v", want, id, page.Matched, page.Unknown, requestIDs(page.Rows))
		}
		return row
	}

	ok := call(200) // mock/echo charges 9 input tokens at 1 and 5 output tokens at 2 microdollars.
	if ok.Status != "ok" || len(ok.Attempts) != 1 || ok.CostStatus != "known" || ok.Currency != "USD" || ok.Microdollars == nil || *ok.Microdollars != 19 {
		t.Errorf("unexpected success: %s, %d attempts, cost %s", ok.Status, len(ok.Attempts), ok.CostStatus)
	}
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":1}]}`, 200)
	denied := call(402)
	if denied.RequestID == ok.RequestID || denied.Status != "denied" || len(denied.Attempts) != 0 || denied.Charge != "not_billed" {
		t.Errorf("unexpected refusal: %s, %d attempts, charge %q", denied.Status, len(denied.Attempts), denied.Charge)
	}
}

func TestPublicDemoRouteOrigins(t *testing.T) {
	e := limitsFixture(t)
	addPoolDeployment(t, e, "demo", chatAPI, 1, poolReply(chatAPI))
	recordRequests(t, e, meter.Row{Time: time.Now(), RequestID: "old", User: "bob", Capability: "model:mock/echo", Status: "ok"})
	e.g.PublicDemo = &PublicDemo{}
	for _, tc := range []struct{ method, path, user, key, body, want string }{
		{"POST", "/portal/api/try/chat/completions?origin=client", "bob", "", limitsChat, "trial"},
		{"POST", "/admin/api/channels/demo/probe", "alice", "", "", "test/route"},
		{"POST", "/mcp", "", "kb", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"x"}}}`, "client"},
		{"GET", "/v1/skills/demo-skill", "", "ka", "", "client"},
		{"GET", "/portal/api/skills/demo-skill", "alice", "", "", ""},
	} {
		w := limitsRequest(t, e, tc.method, tc.path, tc.user, tc.key, tc.body, 200)
		if got := originOfRecord(t, e, w.Header().Get("X-Tollarch-Request-Id")); got != tc.want {
			t.Errorf("%s: recorded %q, want %q", tc.path, got, tc.want)
		}
	}
	if got := originOfRecord(t, e, "old"); got != "" {
		t.Errorf("historical request acquired origin %q", got)
	}
}

// The list leaves tests out by default and says how many, with the same
// filters. The chart, the totals and the CSV have the same selection.
func TestTestsAreLeftOutAndCounted(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		via := []meter.Attempt{{ID: "a", ConnectionID: "east", Status: "ok"}}
		row := func(minute int, id, user, capability, model, origin, tested, status string) meter.Row {
			return meter.Row{Time: start.Add(time.Duration(minute) * time.Minute), RequestID: id, User: user, Capability: capability,
				RequestedModel: model, Origin: origin, Tested: tested, Status: status, Client: "codex", Attempts: via}
		}
		// A model, a client and an account that nothing but a test used.
		only := row(5, "tools", "alice", "channel:probe/r2", "m2", "test", "tool_call", "ok")
		only.Client, only.Attempts = "other", []meter.Attempt{{ID: "a", ConnectionID: "west", SupplierName: "Supplier west", Status: "ok"}}
		recordRequests(t, e,
			row(0, "old", "bob", "model:m1", "m1", "", "", "ok"),
			row(1, "old-test", "alice", "channel:probe/r1", "", "", "", "ok"), // from before origins, without a model
			row(2, "asked", "bob", "model:m1", "m1", "client", "", "ok"),
			row(3, "tried", "bob", "model:m1", "m1", "trial", "", "error"),
			row(4, "route", "alice", "channel:probe/r1", "m1", "test", "route", "error"),
			only,
		)
		read := func(query string) (out struct {
			listedRequests
			HiddenTests   int `json:"hidden_tests"`
			UnknownOrigin int `json:"unknown_origin"`
		}) {
			t.Helper()
			code, _, raw := e.do("GET", "/admin/api/audit?capability=model%3A&"+query, "ka", nil)
			if err := json.Unmarshal([]byte(raw), &out); code != http.StatusOK || err != nil {
				t.Fatalf("%s: %d %v %s", query, code, err, raw)
			}
			return out
		}
		exported := func(query string) (ids, origins []string) {
			t.Helper()
			_, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if err != nil || len(lines) == 0 {
				t.Fatalf("CSV %s: %v %s", query, err, raw)
			}
			id, origin, tested := slices.Index(lines[0], "request_id"), slices.Index(lines[0], "origin"), slices.Index(lines[0], "tested")
			ids = []string{}
			for _, line := range lines[1:] {
				ids, origins = append(ids, line[id]), append(origins, line[origin]+"/"+line[tested])
			}
			return ids, origins
		}

		for query, want := range map[string]struct {
			ids             []string
			hidden, unknown int
		}{
			"":                          {[]string{"tried", "asked", "old"}, 3, 0},
			"origin=all":                {[]string{"tools", "route", "tried", "asked", "old-test", "old"}, 0, 0},
			"origin=test":               {[]string{"tools", "route", "old-test"}, 0, 0},
			"origin=trial":              {[]string{"tried"}, 0, 1},
			"origin=client":             {[]string{"asked"}, 0, 1},
			"origin=test&model=m1":      {[]string{"route"}, 0, 0},
			"model=m1":                  {[]string{"tried", "asked", "old"}, 1, 0},
			"model=m2":                  {[]string{}, 1, 0},
			"user=alice":                {[]string{}, 3, 0},
			"user=alice&origin=all":     {[]string{"tools", "route", "old-test"}, 0, 0},
			"status=error":              {[]string{"tried"}, 1, 0},
			"q=tool":                    {[]string{}, 1, 0},
			"q=r1&origin=test":          {[]string{}, 0, 0}, // an internal ID is not a model
			"model=r1&origin=test":      {[]string{}, 0, 0},
			"client=codex&account=east": {[]string{"tried", "asked", "old"}, 2, 0},
			"from=2026-12-02":           {[]string{}, 0, 0},
			"origin=client&user=alice":  {[]string{}, 0, 0},
		} {
			got := read(query)
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want.ids) || got.Matched != len(want.ids) || got.Summary.Calls != len(want.ids) {
				t.Errorf("%q lists %v, matched %d, summary %d, want %v", query, ids, got.Matched, got.Summary.Calls, want.ids)
			}
			if got.HiddenTests != want.hidden || got.UnknownOrigin != want.unknown {
				t.Errorf("%q hides %d tests and %d without origin, want %d and %d", query, got.HiddenTests, got.UnknownOrigin, want.hidden, want.unknown)
			}
			bars := 0
			for _, b := range got.Summary.Buckets {
				bars += b.Calls
			}
			if bars != len(want.ids) {
				t.Errorf("%q: the chart has %d", query, bars)
			}
			if ids, _ := exported(query); !slices.Equal(ids, want.ids) {
				t.Errorf("%q exports %v, want %v", query, ids, want.ids)
			}
			// Show adds exactly the tests that were counted.
			if !strings.Contains(query, "origin=") {
				if all := read(query + "&origin=all"); all.Summary.Calls != got.Summary.Calls+got.HiddenTests {
					t.Errorf("%q: %d and %d hidden, but %d with tests", query, got.Summary.Calls, got.HiddenTests, all.Summary.Calls)
				}
			}
		}
		if _, origins := exported("origin=all"); !slices.Equal(origins, []string{"test/tool_call", "test/route", "trial/", "client/", "test/", "/"}) {
			t.Errorf("the export has the origins %q", origins)
		}
		// The filters offer what the selection has, and never the ID of a route. An account
		// that is asked for keeps its name.
		for query, want := range map[string]string{
			"":             "[m1] [codex] [{east east}]",
			"origin=trial": "[m1] [codex] [{east east}]",
			"origin=test":  "[m1 m2] [codex other] [{west Supplier west} {east east}]",
			"origin=all":   "[m1 m2] [codex other] [{west Supplier west} {east east}]",
			"account=west": "[m1] [codex] [{west Supplier west} {east east}]",
		} {
			if c := read(query).Choices; fmt.Sprint(c.Models, c.Clients, c.Accounts) != want {
				t.Errorf("%q offers %v, want %s", query, fmt.Sprint(c.Models, c.Clients, c.Accounts), want)
			}
		}
		// With one bar of the chart, the number is about that bar, like the list, and Show
		// adds exactly those tests to it.
		window := "since=" + start.Add(4*time.Minute).Format(time.RFC3339) + "&until=" + start.Add(5*time.Minute).Format(time.RFC3339)
		if got := read(window); got.HiddenTests != 1 || got.Matched != 0 || got.Summary.Calls != 3 {
			t.Errorf("one bar: %d hidden, %d matched, %d in the period", got.HiddenTests, got.Matched, got.Summary.Calls)
		}
		if got := read(window + "&origin=all"); got.Matched != 1 {
			t.Errorf("one bar with its tests has %v", requestIDs(got.Rows))
		}
		// A link to one record opens it, whatever it is.
		for id, want := range map[string]string{"old": "", "old-test": "test", "route": "test/route", "tools": "test/tool_call", "tried": "trial", "asked": "client"} {
			if rows := read("request_id=" + id).Rows; len(rows) != 1 || strings.TrimSuffix(rows[0].Origin+"/"+rows[0].Tested, "/") != want {
				t.Errorf("the record %s: %+v, want %q", id, rows, want)
			}
		}
		for _, path := range []string{"/admin/api/audit", "/admin/api/audit.csv"} {
			if code, body, raw := e.do("GET", path+"?origin=script", "ka", nil); code != http.StatusBadRequest || body["error"].(map[string]any)["param"] != "origin" {
				t.Errorf("%s with an unknown origin: %d %s", path, code, raw)
			}
		}
	})
}

// The overview counts tests in a range; the list with the same range has them.
func TestOverviewCountsTheTestsOfTheList(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	day := time.Now().UTC().Truncate(24 * time.Hour)
	recordRequests(t, e,
		meter.Row{Time: day.Add(-time.Second), RequestID: "before", User: "alice", Capability: "channel:probe/a", RequestedModel: "m", Status: "ok"},
		meter.Row{Time: day, RequestID: "first", User: "alice", Capability: "channel:probe/a", RequestedModel: "m", Status: "ok"},
		meter.Row{Time: day, RequestID: "nameless", User: "alice", Capability: "channel:probe/b", Status: "denied"},
		meter.Row{Time: day, RequestID: "member", User: "bob", Capability: "model:m", RequestedModel: "m", Status: "ok"},
	)
	span := fmt.Sprintf("from=%s&to=%[1]s", day.Format(time.DateOnly))
	w := limitsResponse(e, http.MethodGet, "/admin/api/stats/flows?"+span, "alice", "", "")
	var flows struct {
		Probes int `json:"probes"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &flows); err != nil || flows.Probes != 2 {
		t.Fatalf("%d tests: %d %s", flows.Probes, w.Code, w.Body)
	}
	if got := listRequests(t, e, "capability=model:&origin=test&"+span); got.Matched != flows.Probes {
		t.Errorf("the list has %v", requestIDs(got.Rows))
	}
}

// A database from an earlier version gets the table when it is opened. Records
// written before, or by an earlier version that still runs, have no origin.
func TestOlderDatabaseGetsRequestOrigins(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, reopen func() *env) {
		record := func(id, capability string) {
			t.Helper()
			if err := e.g.Ledger.Record(meter.Row{Time: time.Now().Add(-time.Hour), RequestID: id, User: "bob", Capability: capability, Status: "ok"}); err != nil {
				t.Fatal(err)
			}
		}
		sql := func(statement string) {
			t.Helper()
			if _, err := e.g.Access.SQLiteStore().DB().Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
		record("old", "model:mock/echo")
		record("old-test", "channel:probe/a")
		sql(`DROP TABLE request_origins`)
		e = reopen()
		id := callFrom(t, e, "203.0.113.7", "curl/8.5.0", "kb", "/v1/chat/completions", echoChat, 200)
		trial := callFrom(t, e, "203.0.113.7", "curl/8.5.0", "kb", "/portal/api/try/chat/completions", echoChat, 200)
		// What an earlier version writes: the same row, nothing in the new table.
		record("beside", "model:mock/echo")
		sql(`DELETE FROM request_origins WHERE request_id = 'beside'`)
		check := func() {
			t.Helper()
			for id, want := range map[string]string{"old": "", "old-test": "test", "beside": "", id: "client", trial: "trial"} {
				if got := originOfRecord(t, e, id); got != want {
					t.Errorf("%s: origin %q, want %q", id, got, want)
				}
			}
		}
		check()
		e = reopen()
		check()

		if _, err := e.g.Ledger.PruneLedgerEvents(context.Background(), 1, time.Now().AddDate(0, 0, 3)); err != nil {
			t.Fatal(err)
		}
		var left int
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM request_origins`).Scan(&left); err != nil || left != 0 {
			t.Errorf("%d origins outlive their records (%v)", left, err)
		}
	})
}
