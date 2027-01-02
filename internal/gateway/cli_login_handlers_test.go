package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func cliLoginCall(h http.Handler, path, peer, body string, edit func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = peer + ":42"
	if edit != nil {
		edit(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type cliLoginReply struct {
	Code, Secret, Status, Key, Account, Name, System string
	Interval                                         int
	ExpiresIn                                        int `json:"expires_in"`
}

func cliLoginOK(t *testing.T, w *httptest.ResponseRecorder, status int) cliLoginReply {
	t.Helper()
	var out cliLoginReply
	if w.Code != status || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("status = %d headers = %v body = %s, want %d", w.Code, w.Header(), w.Body, status)
	}
	if w.Body.Len() > 0 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func startCLILoginForTest(t *testing.T, h http.Handler, peer string) cliLoginReply {
	t.Helper()
	out := cliLoginOK(t, cliLoginCall(h, "/connect/login", peer, `{"name":"erin-dev","system":"Ubuntu 24.04"}`, nil), 201)
	if !cliLoginCodeFormat.MatchString(out.Code) || !connectCodeFormat.MatchString(out.Secret) || out.ExpiresIn != 600 || out.Interval != 2 {
		t.Fatalf("unexpected start reply: %+v", out)
	}
	return out
}

func asSession(cookie *http.Cookie) func(*http.Request) {
	return func(r *http.Request) {
		r.Header.Set("Origin", connectTestURL)
		r.AddCookie(cookie)
	}
}

func codeBody(code string) string { return `{"code":"` + code + `"}` }

func TestCLILoginNeedsADeliberateSameOriginMemberDecision(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	login := startCLILoginForTest(t, h, "192.0.2.10")

	// 匿名请求对存在和不存在的 code 得到同样的回答。
	for _, action := range []string{"lookup", "allow", "deny"} {
		path := "/portal/api/cli-login/" + action
		real := cliLoginCall(h, path, "192.0.2.11", codeBody(login.Code), nil)
		fake := cliLoginCall(h, path, "192.0.2.11", codeBody("ZZZZ-ZZZZ"), nil)
		body := func(w *httptest.ResponseRecorder) string {
			return strings.ReplaceAll(w.Body.String(), w.Header().Get("X-Tollarch-Request-Id"), "")
		}
		if real.Code != 401 || fake.Code != 401 || body(real) != body(fake) {
			t.Fatalf("%s tells an anonymous caller which codes exist: %d %d", action, real.Code, fake.Code)
		}
		for name, tc := range map[string]struct {
			edit func(*http.Request)
			want int
		}{
			"personal key":     {func(r *http.Request) { r.Header.Set("Authorization", "Bearer bob-data-key-marker") }, 403},
			"session and key":  {func(r *http.Request) { asSession(bob)(r); r.Header.Set("X-Api-Key", "bob-data-key-marker") }, 403},
			"no origin":        {func(r *http.Request) { r.AddCookie(bob) }, 403},
			"other origin":     {func(r *http.Request) { asSession(bob)(r); r.Header.Set("Origin", "https://other.example") }, 403},
			"cross-site fetch": {func(r *http.Request) { asSession(bob)(r); r.Header.Set("Sec-Fetch-Site", "cross-site") }, 403},
			"form post":        {func(r *http.Request) { asSession(bob)(r); r.Header.Set("Content-Type", "text/plain") }, 415},
			"empty body":       {func(r *http.Request) { asSession(bob)(r); r.Body = http.NoBody }, 400},
		} {
			if w := cliLoginCall(h, path, "192.0.2.11", codeBody(login.Code), tc.edit); w.Code != tc.want {
				t.Fatalf("%s with %s = %d, want %d", action, name, w.Code, tc.want)
			}
		}
		// 打开链接只会发 GET，不能触发决定。
		r := httptest.NewRequest(http.MethodGet, path+"?code="+login.Code, nil)
		asSession(bob)(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code < 400 {
			t.Fatalf("GET %s = %d", path, w.Code)
		}
	}
	if got := cliLoginOK(t, cliLoginCall(h, "/connect/login/poll", "192.0.2.10", `{"secret":"`+login.Secret+`"}`, nil), 200); got.Status != access.CLILoginPending {
		t.Fatalf("status = %q after refused decisions", got.Status)
	}
}

func TestCLILoginDeliversTheKeyOnceAndNeverLogsIt(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })

	login := startCLILoginForTest(t, h, "192.0.2.20")
	poll := func(secret string) *httptest.ResponseRecorder {
		return cliLoginCall(h, "/connect/login/poll", "192.0.2.20", `{"secret":"`+secret+`"}`, nil)
	}
	seen := cliLoginOK(t, cliLoginCall(h, "/portal/api/cli-login/lookup", "192.0.2.21", codeBody(login.Code), asSession(bob)), 200)
	if seen.Status != "pending" || seen.Name != "erin-dev" || seen.System != "Ubuntu 24.04" || seen.Secret != "" {
		t.Fatalf("lookup = %+v", seen)
	}
	cliLoginOK(t, cliLoginCall(h, "/portal/api/cli-login/allow", "192.0.2.21", codeBody(login.Code), asSession(bob)), 204)
	if w := cliLoginCall(h, "/portal/api/cli-login/allow", "192.0.2.21", codeBody(login.Code), asSession(alice)); w.Code != 404 {
		t.Fatalf("second decision = %d, want 404", w.Code)
	}
	got := cliLoginOK(t, poll(login.Secret), 201)
	if !strings.HasPrefix(got.Key, "tla_") || got.Account != "Bob" {
		t.Fatalf("unexpected collection for %q", got.Account)
	}
	if again := cliLoginOK(t, poll(login.Secret), 200); again.Status != "used" || again.Key != "" {
		t.Fatalf("second collection = %q", again.Status)
	}
	after := cliLoginOK(t, cliLoginCall(h, "/portal/api/cli-login/lookup", "192.0.2.21", codeBody(login.Code), asSession(alice)), 404)
	if after.Status != "" || after.Name != "" || after.System != "" {
		t.Fatalf("a finished sign-in still shows its computer: %+v", after)
	}
	if w := cliLoginCall(h, "/portal/api/cli-login/lookup", "192.0.2.21", codeBody("ZZZZ-ZZZZ"), asSession(alice)); w.Code != 404 {
		t.Fatalf("unknown code = %d", w.Code)
	}
	for _, private := range []string{got.Key, login.Secret, login.Code} {
		if strings.Contains(logs.String(), private) {
			t.Fatal("logs contain a sign-in secret")
		}
	}
	if keys := g.Access.ListKeys("bob"); len(keys) != 1 || keys[0].Name != "erin-dev-tollarch" {
		t.Fatalf("keys = %+v", keys)
	}
}

func TestCLILoginApprovalIdentifiesOnlyItsOwnKey(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	const header = "X-Tollarch-Cli-Key-Id"
	first := startCLILoginForTest(t, h, "192.0.2.20")
	second := startCLILoginForTest(t, h, "192.0.2.20")
	decide := func(login cliLoginReply, action string, cookie *http.Cookie, status int) string {
		t.Helper()
		w := cliLoginCall(h, "/portal/api/cli-login/"+action, "192.0.2.21", codeBody(login.Code), asSession(cookie))
		cliLoginOK(t, w, status)
		id := w.Header().Get(header)
		if status == 204 && action == "allow" {
			if w.Body.Len() != 0 || len(id) != 32 || strings.Trim(id, "0123456789abcdef") != "" {
				t.Fatal("approval must return only an opaque key ID in its header")
			}
		} else if id != "" {
			t.Fatal("only a successful approval may reveal the key ID")
		}
		return id
	}
	decide(first, "lookup", bob, 200)
	a := decide(first, "allow", bob, 204)
	b := decide(second, "allow", bob, 204)
	if a == b || len(g.Access.ListKeys("bob")) != 0 {
		t.Fatal("overlapping approvals must reserve distinct IDs without issuing keys")
	}
	decide(first, "allow", alice, 404)
	decide(first, "lookup", alice, 404)
	decide(startCLILoginForTest(t, h, "192.0.2.20"), "deny", bob, 204)
	collect := func(login cliLoginReply, want string) {
		t.Helper()
		poll := cliLoginCall(h, "/connect/login/poll", "192.0.2.20", `{"secret":"`+login.Secret+`"}`, nil)
		got := cliLoginOK(t, poll, 201)
		member, err := g.Access.Authenticate(got.Key)
		if err != nil || member.User != "bob" || member.KeyID != want || poll.Header().Get(header) != "" {
			t.Fatal("the terminal received a key unrelated to its own approval")
		}
		if _, err := g.Access.Authenticate(want); err == nil {
			t.Fatal("the approval ID must not authenticate a request")
		}
	}
	collect(second, b)
	if keys := g.Access.ListKeys("bob"); len(keys) != 1 || keys[0].ID != b {
		t.Fatal("only the second terminal has collected its key")
	}
	collect(first, a)
	if keys := g.Access.ListKeys("bob"); len(keys) != 2 || keys[0].Name != keys[1].Name {
		t.Fatal("both terminals should be signed in with the same name")
	}
}

func TestKeyListCountsComputersThatSignedIn(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	computers := func(cookie *http.Cookie) *int {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/portal/api/keys", nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out struct {
			Computers *int `json:"cli_computers"`
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("keys = %d %s", w.Code, w.Body)
		}
		return out.Computers
	}
	want := func(cookie *http.Cookie, n int) {
		t.Helper()
		if got := computers(cookie); got == nil || *got != n {
			t.Fatalf("computers = %v, want %d", got, n)
		}
	}
	signIn := func(name string) {
		t.Helper()
		login := cliLoginOK(t, cliLoginCall(h, "/connect/login", "192.0.2.60", `{"name":"`+name+`","system":"Linux"}`, nil), 201)
		cliLoginOK(t, cliLoginCall(h, "/portal/api/cli-login/allow", "192.0.2.60", codeBody(login.Code), asSession(bob)), 204)
		cliLoginOK(t, cliLoginCall(h, "/connect/login/poll", "192.0.2.60", `{"secret":"`+login.Secret+`"}`, nil), 201)
	}
	want(bob, 0)
	// 自己起的名字不算登录；同一台电脑登录两次算一台。
	if _, _, err := g.Access.CreateKey("bob", "fake-tollarch"); err != nil {
		t.Fatal(err)
	}
	want(bob, 0)
	signIn("laptop")
	signIn("laptop")
	want(bob, 1)
	signIn("desktop")
	want(bob, 2)
	want(alice, 0)
	for _, k := range g.Access.ListKeys("bob") {
		if k.Name == "desktop-tollarch" {
			if ok, err := g.Access.RevokeKey("bob", k.ID); err != nil || !ok {
				t.Fatal(err)
			}
		}
	}
	want(bob, 1)
	if _, err := g.Access.SQLiteStore().DB().Exec(`ALTER TABLE audit_events RENAME TO audit_events_gone`); err != nil {
		t.Fatal(err)
	}
	if got := computers(bob); got != nil {
		t.Fatalf("an unreadable audit reads as %d computers", *got)
	}
}

func TestCLILoginRejectsUntrustedTextAndLimitsAttempts(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	for _, body := range []string{
		`{}`, `{"name":"a","system":""}`, `{"name":"<b>x</b>","system":"Linux"}`, `{"name":"a","system":"Linux\u202egnp"}`,
		`{"name":"a","system":"` + strings.Repeat("x", 65) + `"}`, `{"name":"` + strings.Repeat("x", 64) + `","system":"Linux"}`,
		`{"name":"a","system":"Linux","user":"alice"}`, `{"name":"a b","system":"Linux"}`,
	} {
		if w := cliLoginCall(h, "/connect/login", "192.0.2.30", body, nil); w.Code != 400 {
			t.Fatalf("%s = %d, want 400", body, w.Code)
		}
	}
	limited := func(name string, max int, call func() *httptest.ResponseRecorder) {
		t.Helper()
		for range max {
			if w := call(); w.Code == 429 {
				t.Fatalf("%s was limited too early", name)
			}
		}
		if w := call(); w.Code != 429 || w.Header().Get("Retry-After") == "" {
			t.Fatalf("%s = %d, want 429 with Retry-After", name, w.Code)
		}
	}
	limited("start", 30, func() *httptest.ResponseRecorder {
		return cliLoginCall(h, "/connect/login", "192.0.2.31", `{"name":"a","system":"Linux"}`, nil)
	})
	login := startCLILoginForTest(t, h, "192.0.2.32")
	limited("lookup", 30, func() *httptest.ResponseRecorder {
		return cliLoginCall(h, "/portal/api/cli-login/lookup", "192.0.2.32", codeBody("ZZZZ-ZZZZ"), asSession(bob))
	})
	limited("poll", 60, func() *httptest.ResponseRecorder {
		return cliLoginCall(h, "/connect/login/poll", "192.0.2.32", `{"secret":"`+login.Secret+`"}`, nil)
	})
	guess := `{"secret":"` + strings.Repeat("A", 43) + `"}`
	limited("guessing", 20, func() *httptest.ResponseRecorder {
		return cliLoginCall(h, "/connect/login/poll", "192.0.2.33", guess, nil)
	})
	limiter := newAttemptLimiter(1)
	for i := range 5000 {
		limiter.take(strings.Repeat("x", i), time.Now())
	}
	if len(limiter.windows) != 4096 {
		t.Fatalf("limiter keeps %d sources", len(limiter.windows))
	}
}

func TestCLILoginBrowserCannotDistinguishClosedCodes(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	const peer = "192.0.2.34"
	browser := func(action, code string) *httptest.ResponseRecorder {
		return cliLoginCall(h, "/portal/api/cli-login/"+action, peer, codeBody(code), asSession(bob))
	}
	// Use the same member for lookup and decisions, including attempts to change a closed sign-in.
	bad := browser("lookup", "ABCD-EFGH")
	cliLoginOK(t, bad, 404)
	check := func(state, code string) {
		t.Helper()
		for _, action := range []string{"lookup", "allow", "deny"} {
			got := browser(action, code)
			cliLoginOK(t, got, 404)
			if bad.Body.String() != got.Body.String() {
				t.Errorf("%s distinguishes %s from an unknown code", action, state)
			}
		}
	}
	check("unknown", "ABCD-EFGH")
	login := startCLILoginForTest(t, h, peer)
	cliLoginOK(t, browser("allow", login.Code), 204)
	check("approved", login.Code)
	cliLoginOK(t, cliLoginCall(h, "/connect/login/poll", peer, `{"secret":"`+login.Secret+`"}`, nil), 201)
	check("used", login.Code)
	login = startCLILoginForTest(t, h, peer)
	cliLoginOK(t, browser("deny", login.Code), 204)
	check("denied", login.Code)
	login = startCLILoginForTest(t, h, peer)
	cliLoginOK(t, cliLoginCall(h, "/connect/login/cancel", peer, `{"secret":"`+login.Secret+`"}`, nil), 200)
	check("cancelled", login.Code)
	login = startCLILoginForTest(t, h, peer)
	if _, err := g.Access.SQLiteStore().DB().Exec(`UPDATE cli_logins SET expires_ms=0 WHERE status='pending'`); err != nil {
		t.Fatal(err)
	}
	check("expired", login.Code)
}

func TestCLILoginConcurrentGuessesShareTheSameLimit(t *testing.T) {
	limit := newAttemptLimiter(30)
	now := time.Now()
	start := make(chan struct{})
	results := make(chan bool, 128)
	for range cap(results) {
		go func() { <-start; results <- limit.take("member", now) }()
	}
	close(start)
	n := 0
	for range cap(results) {
		if <-results {
			n++
		}
	}
	if n != 30 || !limit.take("member", now.Add(time.Minute)) {
		t.Fatalf("allowed %d attempts, want 30 and a fresh minute", n)
	}
}

func TestCLILoginShowsWhereItCameFrom(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	via := func(headers ...string) func(*http.Request) {
		return func(r *http.Request) {
			for i := 0; i < len(headers); i += 2 {
				r.Header.Set(headers[i], headers[i+1])
			}
		}
	}
	const proxy = "10.9.9.9"
	for name, tc := range map[string]struct {
		trusted    bool
		peer       string
		start      func(*http.Request)
		browser    string
		browserVia func(*http.Request)
		want       string // address, internal, same; absent parts are "-"
	}{
		"same computer on the internal network": {false, "10.0.3.18", nil, "10.0.3.18", nil, "10.0.3.18 true true"},
		"another computer":                      {false, "203.0.113.7", nil, "198.51.100.2", nil, "203.0.113.7 false false"},
		"behind a configured proxy":             {true, proxy, via("X-Forwarded-For", "203.0.113.7"), proxy, via("X-Forwarded-For", "203.0.113.7"), "203.0.113.7 false true"},
		"a made-up first hop changes nothing":   {true, proxy, via("X-Forwarded-For", "10.0.0.1, 203.0.113.7"), proxy, via("X-Forwarded-For", "10.0.0.1"), "203.0.113.7 false false"},
		"behind a proxy nobody configured":      {false, proxy, via("X-Forwarded-For", "203.0.113.7"), proxy, via("X-Forwarded-For", "203.0.113.7"), "- - -"},
		"a header sent without a proxy":         {false, "203.0.113.7", via("X-Forwarded-For", "198.51.100.2"), "198.51.100.2", nil, "- - -"},
		"a proxy that names no client":          {true, proxy, nil, proxy, nil, "- - -"},
		"a browser that cannot be placed":       {false, "203.0.113.7", nil, "203.0.113.7", via("X-Real-IP", "203.0.113.7"), "203.0.113.7 false -"},
	} {
		t.Run(name, func(t *testing.T) {
			g.Cfg.TrustedProxies = nil
			if tc.trusted {
				g.Cfg.TrustedProxies = []string{proxy}
			}
			login := cliLoginOK(t, cliLoginCall(h, "/connect/login", tc.peer, `{"name":"erin-dev","system":"Ubuntu 24.04"}`, tc.start), 201)
			w := cliLoginCall(h, "/portal/api/cli-login/lookup", tc.browser, codeBody(login.Code), func(r *http.Request) {
				asSession(bob)(r)
				if tc.browserVia != nil {
					tc.browserVia(r)
				}
			})
			cliLoginOK(t, w, 200)
			var out map[string]any
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			got := []string{}
			if place, ok := out["address_location"].(map[string]any); ok {
				out["internal"] = place["internal"] == true
			}
			for _, key := range []string{"address", "internal", "address_same"} {
				if value, ok := out[key]; ok {
					got = append(got, fmt.Sprint(value))
				} else {
					got = append(got, "-")
				}
			}
			if strings.Join(got, " ") != tc.want {
				t.Fatalf("got %v, want %s", got, tc.want)
			}
		})
	}
}

func TestCLILoginPageCannotBeFramed(t *testing.T) {
	h := newPortalHandler(fstest.MapFS{"index.html": {Data: []byte(testShell)}})
	for _, path := range []string{"/cli/login", "/cli/login/", "/cli/login?code=K7QF-29XM"} {
		w := portalGet(h, http.MethodGet, path)
		if w.Code != 200 || w.Header().Get("Content-Security-Policy") != "frame-ancestors 'none'" || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("GET %s = %d %v", path, w.Code, w.Header())
		}
	}
	if w := portalGet(h, http.MethodGet, "/cli"); w.Code != 200 {
		t.Fatalf("GET /cli = %d", w.Code)
	}
	if w := portalGet(h, http.MethodGet, "/cli/other"); w.Code != 404 {
		t.Fatalf("GET /cli/other = %d", w.Code)
	}
}

// 两个网关共用一个 PostgreSQL：一处发起、另一处确认，并发领取也只签发一把密钥，来源上限跨副本生效。
func TestPostgresCLILoginAcrossReplicas(t *testing.T) {
	dsn := postgresTestDSN(t)
	a, b := postgresFixture(t, dsn), postgresFixture(t, dsn)
	ctx := context.Background()
	code, secret, _, err := a.g.Access.StartCLILogin(ctx, "laptop", "Linux", "peer", "10.0.3.18")
	if err != nil {
		t.Fatal(err)
	}
	wantID, err := b.g.Access.DecideCLILoginWithKeyID(ctx, code, "bob", true, "allow")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	issued := 0
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			status, key, _, err := []*env{a, b}[i%2].g.Access.CollectCLILogin(ctx, secret, "collect")
			mu.Lock()
			defer mu.Unlock()
			if err != nil || key == "" && status != access.CLILoginUsed {
				t.Errorf("collect = %q %v", status, err)
			}
			if key != "" {
				issued++
			}
		})
	}
	wg.Wait()
	if keys := b.g.Access.ListKeys("bob"); issued != 1 || len(keys) != 1 || keys[0].ID != wantID {
		t.Fatalf("issued %d keys, want one with the ID promised by the other replica", issued)
	}
	limited := 0
	for i := range 40 {
		if _, _, _, err := []*env{a, b}[i%2].g.Access.StartCLILogin(ctx, "laptop", "Linux", "peer", "10.0.3.18"); err != nil {
			limited++
		}
	}
	if limited != 11 {
		t.Fatalf("%d of 40 starts refused, want 11 after one earlier sign-in", limited)
	}
	if status, err := a.g.Access.CancelCLILogin(ctx, secret); err != nil || status != access.CLILoginUsed {
		t.Fatalf("cancel after use = %q %v", status, err)
	}
	if err := b.g.Access.SignOut(ctx, "bob", "", access.AuditEvent{RequestID: "logout", Actor: "bob"}); err != nil {
		t.Fatal(err)
	}
}
