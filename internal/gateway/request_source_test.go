package gateway

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

// sourceStores runs a test with SQLite and PostgreSQL. reopen starts the
// gateway again on the same database.
func sourceStores(t *testing.T, run func(t *testing.T, e *env, reopen func() *env)) {
	open := func(t *testing.T, dsn string) *env {
		e := setup(t)
		statsSession(t, e)
		if err := e.g.Access.UseStore(dsn); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
		if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		return e
	}
	each := func(t *testing.T, dsn string) {
		e := open(t, dsn)
		run(t, e, func() *env {
			e.g.Bus.Wait()
			if err := e.g.Access.Close(); err != nil {
				t.Fatal(err)
			}
			e = open(t, dsn)
			return e
		})
	}
	t.Run("SQLite", func(t *testing.T) { each(t, filepath.Join(t.TempDir(), "tollarch.db")) })
	t.Run("PostgreSQL", func(t *testing.T) { each(t, postgresTestDSN(t)) })
}

const echoChat = `{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`

// callFrom sends a request from an address and returns the ID of its record.
func callFrom(t *testing.T, e *env, ip, userAgent, key, path, body string, want int) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.RemoteAddr = "[" + ip + "]:4711"
	if !strings.Contains(ip, ":") {
		r.RemoteAddr = ip + ":4711"
	}
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Authorization", "Bearer "+key)
	if userAgent != "" {
		r.Header.Set("User-Agent", userAgent)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	id := w.Header().Get("X-Tollarch-Request-Id")
	if w.Code != want || id == "" {
		t.Fatalf("%s from %s: %d, want %d, request %q: %s", path, ip, w.Code, want, id, w.Body)
	}
	return id
}

func sourceOf(t *testing.T, e *env, id string) [3]string {
	t.Helper()
	row := auditRowOf(t, e, id)
	return [3]string{row.ClientIP, row.Client, row.ClientVersion}
}

// Two requests with one key from two addresses keep both, and the list, its
// choices and the CSV find them by address and client.
func TestRequestsOfOneKeyKeepBothAddresses(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		if e.g.Auth == nil {
			statsSession(t, e)
		}
		first := callFrom(t, e, "203.0.113.7", "claude-cli/2.1.44 (external)", "kb", "/v1/chat/completions", echoChat, 200)
		second := callFrom(t, e, "2001:db8::9", "SomeTool/9.9 (secret-marker)", "kb", "/v1/chat/completions", echoChat, 200)
		third := callFrom(t, e, "::ffff:203.0.113.7", "", "kb", "/v1/chat/completions", echoChat, 200)
		for id, want := range map[string][3]string{
			first:  {"203.0.113.7", "claude-code", "2.1.44"},
			second: {"2001:db8::9", "other", ""},
			third:  {"203.0.113.7", "none", ""},
		} {
			if got := sourceOf(t, e, id); got != want {
				t.Errorf("recorded %v, want %v", got, want)
			}
		}
		for query, want := range map[string][]string{
			"ip=203.0.113.7":                     {third, first},
			"ip=%3A%3Affff%3A203.0.113.7":        {third, first},
			"ip=2001%3Adb8%3A0%3A0%3A%3A9":       {second},
			"ip=203.0.113.70":                    {},
			"client=claude-code":                 {first},
			"client=other":                       {second},
			"client=none&ip=203.0.113.7":         {third},
			"client=other&ip=203.0.113.7":        {},
			"user=carol&ip=203.0.113.7":          {},
			"ip=203.0.113.7&to=2020-01-01":       {},
			"ip=203.0.113.7&from=2020-01-01":     {third, first},
			"ip=203.0.113.7&request_id=" + first: {first},
		} {
			if got := listRequests(t, e, query); !slices.Equal(requestIDs(got.Rows), want) || got.Summary.Calls != len(want) {
				t.Errorf("%s = %v, want %v", query, requestIDs(got.Rows), want)
			}
			_, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if err != nil || len(lines) != len(want)+1 {
				t.Fatalf("CSV %s: %v %s", query, err, raw)
			}
			ids, ips := slices.Index(lines[0], "request_id"), slices.Index(lines[0], "client_ip")
			for i, id := range want {
				if lines[i+1][ids] != id || lines[i+1][ips] != sourceOf(t, e, id)[0] {
					t.Errorf("CSV %s: %v", query, lines[i+1])
				}
			}
		}
		// The choices describe the period, whatever the filter is.
		if got := listRequests(t, e, "ip=2001%3Adb8%3A%3A9").Choices.Clients; !slices.Equal(got, []string{"claude-code", "none", "other"}) {
			t.Errorf("clients %v", got)
		}
		if code, _, raw := e.do("GET", "/admin/api/audit?ip=203.0", "ka", nil); code != http.StatusBadRequest {
			t.Errorf("half an address: %d %s", code, raw)
		}
	})
}

// Behind a trusted proxy the record names the caller; anyone else's header is
// not believed.
func TestRecordedAddressFollowsTrustedProxies(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.TrustedProxies = []string{"10.0.0.0/8"}
	for remote, want := range map[string]string{"10.0.0.1": "198.51.100.4", "203.0.113.7": "203.0.113.7"} {
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(echoChat))
		r.RemoteAddr = remote + ":1"
		r.Header.Set("X-Forwarded-For", "198.51.100.4")
		r.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		if got := sourceOf(t, e, w.Header().Get("X-Tollarch-Request-Id"))[0]; got != want {
			t.Errorf("from %s: recorded %q, want %q", remote, got, want)
		}
	}
}

func TestRefusedRequestsRecordTheirSource(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, _ func() *env) {
		for i, tc := range []struct {
			key, path, body string
			want            int
		}{
			{"kc", "/v1/chat/completions", echoChat, http.StatusForbidden},
			{"kc", "/v1/messages", `{"model":"mock/echo","max_tokens":9,"messages":[{"role":"user","content":"hi"}]}`, http.StatusForbidden},
			{"kc", "/v1/responses", `{"model":"mock/echo","input":"hi"}`, http.StatusForbidden},
			{"kc", "/v1beta/models/mock%2Fecho:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, http.StatusForbidden},
			{"kb", "/v1/images/generations", `{"prompt":"x"}`, http.StatusForbidden},
			{"kd", "/v1/search", `{"query":"x"}`, http.StatusForbidden},
			{"kb", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"generate_image","arguments":{"prompt":"x"}}}`, http.StatusOK},
		} {
			id := callFrom(t, e, "203.0.113.7", "codex_cli_rs/0.46.0", tc.key, tc.path, tc.body, tc.want)
			row := auditRowOf(t, e, id)
			if row.Status != "denied" || row.ClientIP != "203.0.113.7" || row.Client != "codex" || row.ClientVersion != "0.46.0" {
				t.Errorf("%d %s: %s from %q %q %q", i, tc.path, row.Status, row.ClientIP, row.Client, row.ClientVersion)
			}
		}
	})
}

// A User-Agent is the caller's text. Only a known name and a short version of
// digits get past it, into any answer, log line or file.
func TestForgedUserAgentIsNotRecorded(t *testing.T) {
	e, disk := storedEnv(t)
	statsSession(t, e)
	for _, ua := range []string{
		`codex/<img src=x onerror=alert('ua-marker')>`,
		`codex/1<script>ua-marker</script>`,
		"codex/" + strings.Repeat("1", 200_000) + " ua-marker",
		"codex ua-marker " + strings.Repeat("x", 200_000),
	} {
		id := callFrom(t, e, "203.0.113.7", ua, "kb", "/v1/chat/completions", echoChat, 200)
		if got := sourceOf(t, e, id); got[1] != "codex" || len(got[2]) > 1 {
			t.Errorf("%.40q: recorded %.80q", ua, got)
		}
		for _, path := range []string{"/admin/api/audit?request_id=" + id, "/admin/api/audit.csv", "/admin/api/people", "/portal/api/usage"} {
			if _, _, raw := e.do("GET", path, "ka", nil); strings.Contains(raw, "ua-marker") || len(raw) > 60_000 {
				t.Errorf("%s repeats the header (%d bytes)", path, len(raw))
			}
		}
	}
	if strings.Contains(disk(), "ua-marker") {
		t.Error("the header is stored")
	}
}

// Without the new table a database is one from before this version. Opening it
// adds the table; the old record reads as one without an address.
func TestOlderDatabaseGetsRequestSources(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, reopen func() *env) {
		if err := e.g.Ledger.Record(meter.Row{Time: time.Now().Add(-time.Hour), RequestID: "old", User: "bob", Capability: "model:mock/echo", Status: "ok"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`DROP TABLE request_sources`); err != nil {
			t.Fatal(err)
		}
		e = reopen()
		id := callFrom(t, e, "203.0.113.7", "curl/8.5.0", "kb", "/v1/chat/completions", echoChat, 200)
		if got := sourceOf(t, e, id); got != [3]string{"203.0.113.7", "curl", "8.5.0"} {
			t.Errorf("new record: %v", got)
		}
		w := limitsResponse(e, http.MethodGet, "/admin/api/audit?request_id=old", "alice", "", "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"request_id": "old"`) ||
			strings.Contains(w.Body.String(), "client_ip") || strings.Contains(w.Body.String(), `"client"`) {
			t.Errorf("old record: %d %s", w.Code, w.Body)
		}
		// A second start changes nothing.
		if got := sourceOf(t, reopen(), id); got[0] != "203.0.113.7" {
			t.Errorf("after a restart: %v", got)
		}
	})
}

// When the retention is over, the address is gone from the record, the key and
// the filter. The record and its client stay.
func TestAddressesAreForgottenAfterTheRetention(t *testing.T) {
	run := func(t *testing.T, e *env) {
		if e.g.Auth == nil {
			statsSession(t, e)
		}
		key := ""
		if e.g.Access.Store() != nil {
			var err error
			if key, _, err = e.g.Access.CreateKey("bob", "laptop"); err != nil {
				t.Fatal(err)
			}
		} else {
			key = "kb"
		}
		id := callFrom(t, e, "203.0.113.7", "codex_cli_rs/0.46.0", key, "/v1/chat/completions", echoChat, 200)
		keyIP := func() string {
			if key == "kb" {
				return sourceOf(t, e, id)[0]
			}
			return e.g.Access.ListKeys("bob")[0].LastUsedIP
		}
		forget := func(after time.Duration) {
			t.Helper()
			if err := e.g.forgetIPs(context.Background(), time.Now().Add(after)); err != nil {
				t.Fatal(err)
			}
		}
		day := 24 * time.Hour
		forget(89 * day)
		if got := sourceOf(t, e, id); got[0] != "203.0.113.7" || keyIP() != "203.0.113.7" {
			t.Fatalf("removed too early: %v, key %q", got, keyIP())
		}
		forget(91 * day)
		if got := sourceOf(t, e, id); got != [3]string{"", "codex", "0.46.0"} || keyIP() != "" {
			t.Errorf("after 91 days: %v, key %q", got, keyIP())
		}
		if got := listRequests(t, e, "ip=203.0.113.7"); got.Matched != 0 {
			t.Errorf("still found by address: %v", requestIDs(got.Rows))
		}
		week := 7
		e.g.Cfg.IPRetentionDays = &week
		id = callFrom(t, e, "203.0.113.8", "", key, "/v1/chat/completions", echoChat, 200)
		if got := keyIP(); got != "203.0.113.8" {
			t.Errorf("key address after earlier sweep = %q, want 203.0.113.8", got)
		}
		forget(8 * day)
		if got := sourceOf(t, e, id); got[0] != "" || got[1] != "none" {
			t.Errorf("a shorter retention: %v", got)
		}
	}
	eachLedger(t, run)

	t.Run("no copy on disk", func(t *testing.T) {
		e, _ := storedEnv(t)
		statsSession(t, e)
		callFrom(t, e, "203.0.113.7", "", "kc", "/v1/chat/completions", echoChat, http.StatusForbidden)
		var held int
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM ledger_events WHERE raw_json LIKE '%203.0.113.7%'`).Scan(&held); err != nil || held != 0 {
			t.Errorf("%d request rows hold the address outside its table (%v)", held, err)
		}
	})
}

func TestIPRetentionRunsInTheBackground(t *testing.T) {
	e, _ := storedEnv(t)
	statsSession(t, e)
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now().AddDate(0, 0, -91), RequestID: "old", User: "bob", Capability: "model:mock/echo", Status: "ok", ClientIP: "203.0.113.7"}); err != nil {
		t.Fatal(err)
	}
	if got := sourceOf(t, e, "old")[0]; got == "" {
		t.Fatal("the fixture has no address")
	}
	e.g.StartIPRetention(t.Context())
	for end := time.Now().Add(5 * time.Second); sourceOf(t, e, "old")[0] != ""; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the address is still there")
		}
	}
}

// No answer to a member holds the address of someone else, and the member list
// and the metrics hold no address at all.
func TestAddressesStayWithAdministrators(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, _ func() *env) {
		carolKey, carolMeta, err := e.g.Access.CreateKey("carol", "desk")
		if err != nil {
			t.Fatal(err)
		}
		bobKey, _, err := e.g.Access.CreateKey("bob", "laptop")
		if err != nil {
			t.Fatal(err)
		}
		const theirs, own = "198.51.100.77", "203.0.113.7"
		id := callFrom(t, e, theirs, "codex/1.0", carolKey, "/v1/chat/completions", echoChat, http.StatusForbidden)
		callFrom(t, e, own, "codex/1.0", bobKey, "/v1/chat/completions", echoChat, 200)

		read := func(path, user, key string) (int, string) {
			w := limitsResponse(e, http.MethodGet, path, user, key, "")
			return w.Code, w.Body.String()
		}
		if _, raw := read("/portal/api/keys", "bob", ""); !strings.Contains(raw, own) {
			t.Errorf("a member lost the address of the own key: %s", raw)
		}

		admin := []string{"/admin/api/audit?request_id=" + id, "/admin/api/audit.csv", "/admin/api/people/carol/keys"}
		for _, path := range admin {
			if code, raw := read(path, "alice", ""); code != http.StatusOK || !strings.Contains(raw, theirs) {
				t.Errorf("an administrator cannot read the address at %s: %d %s", path, code, raw)
			}
		}
		for _, path := range append(admin, "/admin/api/audit", "/admin/api/audit?ip="+theirs, "/admin/api/people",
			"/portal/api/usage", "/portal/api/usage?key="+carolMeta.ID, "/portal/api/usage?user=carol", "/portal/api/usage/daily",
			"/portal/api/keys", "/portal/api/keys?user=carol", "/portal/api/me", "/portal/api/me/limits", "/portal/api/requests",
			"/portal/api/sessions?infer=1", "/portal/api/sessions/live", "/v1/me/limits", "/v1/models", "/api/v1/requests", "/api/v1/usage") {
			for who, cred := range map[string][2]string{"session": {"bob", ""}, "key": {"", bobKey}} {
				code, raw := read(path, cred[0], cred[1])
				if strings.Contains(raw, theirs) {
					t.Errorf("a member's %s reads another address at %s: %s", who, path, raw)
				}
				if strings.HasPrefix(path, "/admin/") && code != http.StatusForbidden {
					t.Errorf("a member's %s gets %d at %s", who, code, path)
				}
			}
		}
		if code, raw := read("/admin/api/people", "alice", ""); code != http.StatusOK || strings.Contains(raw, own) || strings.Contains(raw, theirs) ||
			!strings.Contains(raw, `"last_client": "codex"`) {
			t.Errorf("member list: %d %s", code, raw)
		}
		w := httptest.NewRecorder()
		scrape := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		scrape.RemoteAddr = "127.0.0.1:9"
		e.requestHandler().ServeHTTP(w, scrape)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "tollarch_requests_total{") || strings.Contains(w.Body.String(), own) || strings.Contains(w.Body.String(), theirs) {
			t.Errorf("metrics: %d %s", w.Code, w.Body)
		}
	})
}

// The row's JSON goes to places that outlive the retention.
func TestRowJSONHoldsNoAddress(t *testing.T) {
	raw, err := json.Marshal(meter.Row{RequestID: "r", ClientIP: "203.0.113.7", ClientVersion: "1.0"})
	if err != nil || strings.Contains(string(raw), "203.0.113.7") {
		t.Fatalf("%s %v", raw, err)
	}
}

// Requests of clients the gateway does not know are not one conversation.
func TestUnknownClientsAreNotGroupedIntoSessions(t *testing.T) {
	for client, want := range map[string]bool{"codex": true, "other": false, access.ClientMissing: false, "": false} {
		ev := meter.LedgerEvent{RequestID: "r", UserID: "bob", KeyID: "k", Client: client, RequestedModel: "m", CreatedAt: time.Now()}
		if got := (traceKey{1}).windowID(map[taskScope]taskWindow{}, ev) != ""; got != want {
			t.Errorf("client %q grouped: %v", client, got)
		}
	}
}

func TestIPRetentionSetting(t *testing.T) {
	load := func(line string) (*config.Config, error) {
		path := filepath.Join(t.TempDir(), "tollarch.yaml")
		if err := os.WriteFile(path, []byte("listen: :0\n"+line), 0o600); err != nil {
			t.Fatal(err)
		}
		return config.Load(path)
	}
	for line, want := range map[string]int{"": 90, "ip_retention_days: 1\n": 1, "ip_retention_days: 3650\n": 3650, "ip_retention_days: 0\n": -1, "ip_retention_days: -5\n": -1, "ip_retention_days: 3651\n": -1} {
		c, err := load(line)
		if want < 0 {
			if err == nil {
				t.Errorf("%q was accepted", line)
			}
		} else if err != nil || c.IPRetention() != want {
			t.Errorf("%q: %v", line, err)
		}
	}
	t.Setenv("TOLLARCH_IP_RETENTION_DAYS", "30")
	if c, err := load("ip_retention_days: 10\n"); err != nil || c.IPRetention() != 30 {
		t.Errorf("the environment does not win: %v", err)
	}
	t.Setenv("TOLLARCH_IP_RETENTION_DAYS", "a month")
	if _, err := load(""); err == nil {
		t.Error("a malformed value was accepted")
	}
}

// Each kind of test by an administrator leaves records with both values, which
// the client filter finds.
func TestAdministratorTestsRecordTheirClient(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, _, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "tests", srv.URL+"/v1", "test-s3u8-5c21-7", nil, nil)
	records := func() []auditedRow {
		t.Helper()
		_, _, raw := e.doAdminCookie(http.MethodGet, "/admin/api/audit?client=other&origin=test", admin, nil)
		var got listedRequests
		if err := json.Unmarshal([]byte(raw), &got); err != nil {
			t.Fatalf("%v %s", err, raw)
		}
		return got.Rows
	}
	run := func(name, path string, body any) {
		t.Helper()
		before := len(records())
		if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, body); code != http.StatusOK {
			t.Fatalf("%s: %d %s", name, code, raw)
		}
		rows := records()
		if len(rows) <= before {
			t.Errorf("%s: the client filter finds no new record", name)
			return
		}
		if rows[0].ClientIP != "127.0.0.1" || rows[0].Client != "other" || !meter.IsProbe(rows[0].Capability) {
			t.Errorf("%s: %q from %q %q", name, rows[0].Capability, rows[0].ClientIP, rows[0].Client)
		}
	}
	run("publish", "/admin/api/connections/tests/publish", e.publishBody("tests", []string{"model-a"}, nil))
	id := e.g.listConnections()[0].Deployments[0].ID
	revision := e.g.listConnections()[0].Deployments[0].Revision
	run("route test", "/admin/api/channels/"+id+"/probe", nil)
	run("provider test", "/admin/api/suppliers/test", map[string]any{"routes": []map[string]any{{"id": id, "revision": e.g.listConnections()[0].Deployments[0].Revision}}})
	run("feature test", "/admin/api/channels/"+id+"/feature-probes", map[string]any{"revision": revision, "protocol": "openai-chat", "feature": "reasoning"})
}

// Reading usage with a key is a use without an address. It must not make an old
// address look new, and an address of unknown age is not kept.
func TestKeyAddressAgesFromWhenItWasSeen(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, reopen func() *env) {
		key, meta, err := e.g.Access.CreateKey("bob", "laptop")
		if err != nil {
			t.Fatal(err)
		}
		exec := func(query string) {
			t.Helper()
			if _, err := e.g.Access.SQLiteStore().DB().Exec(query); err != nil {
				t.Fatal(err)
			}
		}
		address := func() string { return e.g.Access.ListKeys("bob")[0].LastUsedIP }
		sweep := func(now time.Time) {
			t.Helper()
			if err := e.g.forgetIPs(t.Context(), now); err != nil {
				t.Fatal(err)
			}
		}
		callFrom(t, e, "203.0.113.7", "", key, "/v1/chat/completions", echoChat, 200)
		sweep(time.Now())
		if address() != "203.0.113.7" {
			t.Fatalf("a new address is gone: %q", address())
		}
		// The address was seen 91 days ago; the key is used today without one.
		old := time.Now().UTC().AddDate(0, 0, -91).Format("2006-01-02T15:04:05.000000000Z")
		exec(`UPDATE api_key_ip_times SET seen_at = '` + old + `'`)
		if w := limitsResponse(e, http.MethodGet, "/portal/api/me", "", key, ""); w.Code != http.StatusOK {
			t.Fatalf("read with the key: %d %s", w.Code, w.Body)
		}
		if used := e.g.Access.ListKeys("bob")[0].LastUse; time.Since(used) > time.Hour {
			t.Fatalf("the read did not count as a use: %v", used)
		}
		sweep(time.Now())
		if address() != "" {
			t.Errorf("kept %q past its retention", address())
		}

		// A database from before the time was recorded.
		callFrom(t, e, "203.0.113.8", "", key, "/v1/chat/completions", echoChat, 200)
		if err := e.g.Access.FlushKeyUse(t.Context()); err != nil {
			t.Fatal(err)
		}
		exec(`DROP TABLE api_key_ip_times`)
		e = reopen()
		if address() != "203.0.113.8" {
			t.Fatalf("upgrade changed the address: %q", address())
		}
		sweep(time.Now())
		if address() != "" {
			t.Errorf("kept %q of unknown age", address())
		}
		callFrom(t, e, "203.0.113.9", "", key, "/v1/chat/completions", echoChat, 200)
		sweep(time.Now())
		if keys := e.g.Access.ListKeys("bob"); keys[0].ID != meta.ID || address() != "203.0.113.9" {
			t.Errorf("the next use is not recorded: %q", address())
		}
	})
}

// countingStore counts transactions and may act after each.
type countingStore struct {
	*access.SQLiteStore
	count int
	after func(n int)
}

func (s *countingStore) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	err := s.SQLiteStore.WithTx(ctx, fn)
	s.count++
	if s.after != nil {
		s.after(s.count)
	}
	return err
}

func TestAddressesAreForgottenInBatches(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, _ func() *env) {
		const old = 2500
		store := &countingStore{SQLiteStore: e.g.Access.SQLiteStore()}
		ledger, err := meter.NewWithStore(store)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 2510)
			INSERT INTO request_sources (request_id, client_ip, client_version, created_at)
			SELECT 'r' || i, '203.0.113.7', '1.0', CASE WHEN i <= 2500 THEN '2026-01-01T00:00:00.000000000Z' ELSE '2026-06-01T00:00:00.000000000Z' END FROM n`); err != nil {
			t.Fatal(err)
		}
		held := func() (n int) {
			t.Helper()
			if err := store.DB().QueryRow(`SELECT COUNT(client_ip) FROM request_sources`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		cutoff := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		store.count, store.after = 0, func(int) { cancel() }
		if err := ledger.ForgetIPs(ctx, cutoff); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled after the first batch: %v", err)
		}
		if left := held(); left >= old+10 || left <= 10 || store.count != 1 {
			t.Errorf("after cancellation %d addresses are left, %d transactions", left, store.count)
		}

		store.count, store.after = 0, nil
		if err := ledger.ForgetIPs(t.Context(), cutoff); err != nil {
			t.Fatal(err)
		}
		if held() != 10 || store.count < 2 {
			t.Errorf("%d addresses are left after %d transactions", held(), store.count)
		}
		var rows int
		if err := store.DB().QueryRow(`SELECT COUNT(*) FROM request_sources WHERE client_version = '1.0'`).Scan(&rows); err != nil || rows != old+10 {
			t.Errorf("%d rows are left (%v)", rows, err)
		}
	})
}

// The server says which field it refused, so the page can answer beside it.
func TestRefusedAddressFilterNamesItsField(t *testing.T) {
	e := setup(t)
	for query, want := range map[string]int{"ip=999.1.1.1": 400, "ip=203.0": 400, "ip=x": 400, "ip=fe80%3A%3A1%25eth0": 200, "since=x": 400} {
		code, body, raw := e.do("GET", "/admin/api/audit?"+query, "ka", nil)
		if code != want {
			t.Errorf("%s: %d %s", query, code, raw)
			continue
		}
		if code == http.StatusBadRequest {
			if param := body["error"].(map[string]any)["param"]; (param == "ip") != strings.HasPrefix(query, "ip=") {
				t.Errorf("%s: param %v", query, param)
			}
		}
	}
}

// The records and their CSV carry addresses, so no answer may stay in a cache.
func TestRequestRecordsAreNeverCached(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	for _, path := range []string{"/admin/api/audit", "/admin/api/audit.csv"} {
		for _, tc := range []struct {
			query, user string
			want        int
		}{
			{"", "alice", http.StatusOK}, {"?request_id=x", "alice", http.StatusOK}, {"?kind=config", "alice", http.StatusOK},
			{"?ip=x", "alice", http.StatusBadRequest}, {"", "bob", http.StatusForbidden}, {"", "", http.StatusUnauthorized},
		} {
			w := limitsResponse(e, http.MethodGet, path+tc.query, tc.user, "", "")
			if got := w.Header().Get("Cache-Control"); w.Code != tc.want || got != "no-store" {
				t.Errorf("%s%s as %q: %d %q, want %d no-store", path, tc.query, tc.user, w.Code, got, tc.want)
			}
		}
	}
	// A member's keys carry the last address of each key.
	w := limitsResponse(e, http.MethodGet, "/portal/api/keys", "bob", "", "")
	if got := w.Header().Get("Cache-Control"); w.Code != http.StatusOK || got != "no-store" {
		t.Errorf("a member's keys: %d %q, want 200 no-store", w.Code, got)
	}
}

func TestSessionAffinityIgnoresUnknownClients(t *testing.T) {
	for recorded, want := range map[string]string{"codex": "codex", "curl": "curl", "other": "", "none": "", "": "", "codex/1.0 (raw)": ""} {
		if got := recognizedClient(recorded); got != want {
			t.Errorf("recognizedClient(%q) = %q, want %q", recorded, got, want)
		}
	}
}

func errorRequestIDFromBody(t *testing.T, raw string) string {
	t.Helper()
	var payload map[string]any
	if err := json.Unmarshal([]byte(raw), &payload); err != nil {
		t.Fatalf("decode error JSON %q: %v", raw, err)
	}
	if id, _ := payload["request_id"].(string); id != "" {
		return id
	}
	if errObj, _ := payload["error"].(map[string]any); errObj != nil {
		if id, _ := errObj["request_id"].(string); id != "" {
			return id
		}
	}
	return ""
}

func mcpErrorTextAndHasID(t *testing.T, raw, wantID string) string {
	t.Helper()
	var resp struct {
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode MCP JSON %q: %v", raw, err)
	}
	if !resp.Result.IsError || len(resp.Result.Content) == 0 {
		t.Fatalf("expected MCP tool error result, got %s", raw)
	}
	text := resp.Result.Content[0].Text
	if wantID != "" && !strings.Contains(text, wantID) {
		t.Errorf("MCP error text %q does not include recorded request_id %q", text, wantID)
	}
	return text
}

// Every tool, skill, MCP, probe and portal trial route that records a call
// returns that exact record's ID in X-Tollarch-Request-Id and in any error body,
// whether the call was refused, failed upstream, or succeeded.
func TestRecordedRoutesAnswerWithTheirRecordID(t *testing.T) {
	e := setup(t)
	statsSession(t, e)

	assertHTTP := func(label string, w *httptest.ResponseRecorder, wantCode int, wantStatus string) {
		t.Helper()
		id := w.Header().Get("X-Tollarch-Request-Id")
		if w.Code != wantCode || id == "" {
			t.Fatalf("%s: status=%d (want %d) X-Tollarch-Request-Id=%q body=%s", label, w.Code, wantCode, id, w.Body.String())
		}
		if wantCode >= 400 {
			if bodyID := errorRequestIDFromBody(t, w.Body.String()); bodyID != id {
				t.Errorf("%s: error body request_id=%q != header %q (body=%s)", label, bodyID, id, w.Body.String())
			}
		}
		row := auditRowOf(t, e, id)
		if row.RequestID != id || row.Status != wantStatus {
			t.Errorf("%s: ledger row=%+v, want request_id=%q status=%q", label, row, id, wantStatus)
		}
	}

	assertMCP := func(label, user, key, tool string, args map[string]any, wantErr bool, wantStatus string) {
		t.Helper()
		rawBody, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params":  map[string]any{"name": tool, "arguments": args},
		})
		w := limitsResponse(e, http.MethodPost, "/mcp", user, key, string(rawBody))
		id := w.Header().Get("X-Tollarch-Request-Id")
		if w.Code != http.StatusOK || id == "" {
			t.Fatalf("%s: status=%d X-Tollarch-Request-Id=%q body=%s", label, w.Code, id, w.Body.String())
		}
		if wantErr {
			mcpErrorTextAndHasID(t, w.Body.String(), id)
		}
		row := auditRowOf(t, e, id)
		if row.RequestID != id || row.Status != wantStatus {
			t.Errorf("%s: ledger row=%+v, want request_id=%q status=%q", label, row, id, wantStatus)
		}
	}

	// 1. Success & refusal on images, search, portal trials, skills, and MCP.
	assertHTTP("v1 images refused", limitsResponse(e, http.MethodPost, "/v1/images/generations", "", "kb", `{"prompt":"cat"}`), http.StatusForbidden, "denied")
	assertHTTP("portal try images refused", limitsResponse(e, http.MethodPost, "/portal/api/try/images/generations", "bob", "", `{"prompt":"cat"}`), http.StatusForbidden, "denied")
	assertHTTP("v1 images ok", limitsResponse(e, http.MethodPost, "/v1/images/generations", "", "kc", `{"prompt":"cat"}`), http.StatusOK, "ok")
	assertHTTP("portal try images ok", limitsResponse(e, http.MethodPost, "/portal/api/try/images/generations", "carol", "", `{"prompt":"cat"}`), http.StatusOK, "ok")

	assertHTTP("v1 search refused", limitsResponse(e, http.MethodPost, "/v1/search", "", "kd", `{"query":"tollarch"}`), http.StatusForbidden, "denied")
	assertHTTP("portal try search refused", limitsResponse(e, http.MethodPost, "/portal/api/try/search", "dan", "", `{"query":"tollarch"}`), http.StatusForbidden, "denied")
	assertHTTP("v1 search ok", limitsResponse(e, http.MethodPost, "/v1/search", "", "kb", `{"query":"tollarch"}`), http.StatusOK, "ok")
	assertHTTP("portal try search ok", limitsResponse(e, http.MethodPost, "/portal/api/try/search", "bob", "", `{"query":"tollarch"}`), http.StatusOK, "ok")

	assertHTTP("v1 skill ok", limitsResponse(e, http.MethodGet, "/v1/skills/demo-skill", "", "ka", ""), http.StatusOK, "ok")
	assertHTTP("portal skill ok", limitsResponse(e, http.MethodGet, "/portal/api/skills/demo-skill", "alice", "", ""), http.StatusOK, "ok")
	assertHTTP("v1 skill file ok", limitsResponse(e, http.MethodGet, "/v1/skills/demo-skill/files/notes.md", "", "ka", ""), http.StatusOK, "ok")
	assertHTTP("portal skill file ok", limitsResponse(e, http.MethodGet, "/portal/api/skills/demo-skill/files/notes.md", "alice", "", ""), http.StatusOK, "ok")
	assertHTTP("v1 skill file failed", limitsResponse(e, http.MethodGet, "/v1/skills/demo-skill/files/missing.md", "", "ka", ""), http.StatusBadGateway, "error")
	assertHTTP("portal skill file failed", limitsResponse(e, http.MethodGet, "/portal/api/skills/demo-skill/files/missing.md", "alice", "", ""), http.StatusBadGateway, "error")
	assertHTTP("v1 skills archive ok", limitsResponse(e, http.MethodGet, "/v1/skills.tar.gz", "", "ka", ""), http.StatusOK, "ok")

	assertMCP("mcp image refused", "", "kb", "generate_image", map[string]any{"prompt": "cat"}, true, "denied")
	assertMCP("mcp image ok", "", "ka", "generate_image", map[string]any{"prompt": "cat"}, false, "ok")
	assertMCP("mcp search refused", "", "kd", "web_search", map[string]any{"query": "tollarch"}, true, "denied")
	assertMCP("mcp search ok", "", "kb", "web_search", map[string]any{"query": "tollarch"}, false, "ok")
	assertMCP("mcp get_skill ok", "", "ka", "get_skill", map[string]any{"name": "demo-skill"}, false, "ok")
	assertMCP("mcp get_skill failed", "", "ka", "get_skill", map[string]any{"name": "demo-skill", "file": "missing.md"}, true, "error")
	assertMCP("mcp upstream refused", "", "kc", "mcp-demo-docs__whoami", map[string]any{}, true, "denied")
	assertMCP("mcp upstream missing vault", "", "kb", "mcp-demo-docs__whoami", map[string]any{}, true, "error")
	assertMCP("mcp upstream disallowed tool", "", "kb", "mcp-demo-docs__create-doc", map[string]any{"title": "x"}, true, "error")
	assertMCP("mcp upstream ok", "", "ka", "mcp-demo-docs__whoami", map[string]any{}, false, "ok")

	// 2. Upstream failures on images, search, and MCP tools.
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream down", http.StatusBadGateway)
	}))
	defer failSrv.Close()
	origPlugins := e.g.Plugins()
	var broken []*manifest.Manifest
	for _, m := range origPlugins {
		switch m.ID {
		case "search-mock", "search-tavily":
			continue
		case "image-mock":
			continue
		default:
			broken = append(broken, m)
		}
	}
	t.Setenv("TOLLARCH_SECRET_BROKEN_SEARCH_API_KEY", "k")
	t.Setenv("TOLLARCH_SECRET_BROKEN_IMAGE_API_KEY", "k")
	broken = append(broken,
		&manifest.Manifest{
			ID: "broken-search", Kind: manifest.KindTool, Category: "web-search@1", Adapter: "tavily",
			Upstream: manifest.Upstream{URL: failSrv.URL},
			Supply:   map[string]any{"api_key": map[string]any{"secret": true}},
		},
		&manifest.Manifest{
			ID: "broken-image", Kind: manifest.KindTool, Category: "image-generation@1", Adapter: "openai-image",
			Upstream: manifest.Upstream{URL: failSrv.URL},
			Supply:   map[string]any{"api_key": map[string]any{"secret": true}},
		},
		&manifest.Manifest{
			ID: "broken-mcp", Kind: manifest.KindMCP, Name: "Broken MCP",
			Upstream: manifest.Upstream{URL: failSrv.URL + "/mcp"},
			Tools:    map[string][]string{"read": {"ping"}},
		},
	)
	e.g.SetPlugins(broken)

	assertHTTP("v1 images upstream failed", limitsResponse(e, http.MethodPost, "/v1/images/generations", "", "ka", `{"prompt":"cat"}`), http.StatusBadGateway, "error")
	assertHTTP("portal try images circuit-open failed", limitsResponse(e, http.MethodPost, "/portal/api/try/images/generations", "alice", "", `{"prompt":"cat"}`), http.StatusServiceUnavailable, "error")
	assertHTTP("v1 search upstream failed", limitsResponse(e, http.MethodPost, "/v1/search", "", "ka", `{"query":"tollarch"}`), http.StatusBadGateway, "unknown")
	assertHTTP("portal try search circuit-open failed", limitsResponse(e, http.MethodPost, "/portal/api/try/search", "alice", "", `{"query":"tollarch"}`), http.StatusServiceUnavailable, "error")
	assertMCP("mcp image upstream failed", "", "ka", "generate_image", map[string]any{"prompt": "cat"}, true, "error")
	assertMCP("mcp search upstream failed", "", "ka", "web_search", map[string]any{"query": "tollarch"}, true, "error")
	assertMCP("mcp upstream call failed", "", "ka", "broken-mcp__ping", map[string]any{}, true, "error")

	// 3. Channel probe and feature probe refusals/failures carry the recorded request_id in header and error JSON.
	ch := testChannel(failSrv.URL)
	ch.CredentialEnv = ""
	savedCh, err := e.g.saveChannel(ch, true)
	if err != nil {
		t.Fatal(err)
	}
	e.g.Bus.On(hooks.QuotaReserve, "test/deny-probe", 1, func(context.Context, any) (any, error) {
		return nil, access.ErrQuota
	})
	assertHTTP("channel probe quota denied", limitsResponse(e, http.MethodPost, "/admin/api/channels/"+savedCh.ID+"/probe", "alice", "", ""), http.StatusTooManyRequests, "denied")
	fpBody, _ := json.Marshal(map[string]any{"revision": savedCh.Revision, "protocol": "openai-chat", "feature": "reasoning"})
	assertHTTP("feature probe quota denied", limitsResponse(e, http.MethodPost, "/admin/api/channels/"+savedCh.ID+"/feature-probes", "alice", "", string(fpBody)), http.StatusTooManyRequests, "denied")
}

// A static guard over internal/gateway ensures every site that constructs a
// metered Call either goes through beginCall (which binds X-Tollarch-Request-Id
// on the active HTTP response) or belongs to the audited set of handlers that
// set X-Tollarch-Request-Id (or return per-item probe IDs in a batch response).
func TestEveryCallRecordingSiteBindsRequestID(t *testing.T) {
	allowedCallConstructors := map[string]bool{
		"beginCall":                true, // binds X-Tollarch-Request-Id synchronously via bindRecordedRequestID
		"checkSkillPause":          true, // binds the refusal before recording a paused skill request
		"rejectMissingSearchQuery": true, // binds the same ID for HTTP and MCP before recording
		"newProbeCall":             true, // probeChannel/handleFeatureProbes set X-Tollarch-Request-Id; batch publish/testSupplier return per-route request_id
		"failBody":                 true, // sets w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
		"recordChannelRejection":   true, // sets w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
		"rejectPausedSession":      true, // sets w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
		"checkBudget":              true, // read-only policy check; never emits MeterRecord
		"prepareSlotFallback":      true, // read-only policy check carrying existing call.RequestID; never emits MeterRecord
	}
	allowedProbeCallers := map[string]bool{
		"probeChannel":            true,
		"sendProbeStep":           true,
		"probePublishDeployments": true,
		"testSupplierRoute":       true,
	}

	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	foundBeginBind := false
	foundSearchBind := false
	foundSkillBind := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			fnName := fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch node := n.(type) {
				case *ast.CompositeLit:
					if id, ok := node.Type.(*ast.Ident); ok && id.Name == "Call" {
						if !allowedCallConstructors[fnName] {
							pos := fset.Position(node.Pos())
							t.Errorf("%s:%d: unexpected Call construction in %s; route through beginCall or bind X-Tollarch-Request-Id and register here", pos.Filename, pos.Line, fnName)
						}
					}
				case *ast.CallExpr:
					if id, ok := node.Fun.(*ast.Ident); ok {
						if fnName == "beginCall" && id.Name == "bindRecordedRequestID" {
							foundBeginBind = true
						}
						if fnName == "checkSkillPause" && id.Name == "bindRecordedRequestID" {
							foundSkillBind = true
						}
						if fnName == "rejectMissingSearchQuery" && id.Name == "bindRecordedRequestID" {
							foundSearchBind = true
						}
						if id.Name == "newProbeCall" && !allowedProbeCallers[fnName] {
							pos := fset.Position(node.Pos())
							t.Errorf("%s:%d: unexpected newProbeCall in %s; verify X-Tollarch-Request-Id binding", pos.Filename, pos.Line, fnName)
						}
					}
				}
				return true
			})
		}
	}
	if !foundBeginBind {
		t.Errorf("beginCall must invoke bindRecordedRequestID synchronously so every recorded route carries X-Tollarch-Request-Id")
	}
	if !foundSkillBind {
		t.Errorf("checkSkillPause must invoke bindRecordedRequestID so the refusal and receipt share an ID")
	}
	if !foundSearchBind {
		t.Errorf("rejectMissingSearchQuery must invoke bindRecordedRequestID so the MCP error and HTTP header match the record")
	}
}
