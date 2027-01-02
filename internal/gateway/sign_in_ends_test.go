package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
)

const signOutOthers = "/portal/api/session/sign-out-others"

// codesOf gives bob one connect code and one approved command-line sign-in. The
// result says whether each of them can still become a personal key.
func codesOf(t *testing.T, e *env) func() (code, login bool) {
	t.Helper()
	code, _, err := e.g.Access.IssueConnectCode(t.Context(), "bob", "issue")
	if err != nil {
		t.Fatal(err)
	}
	public, secret, _, err := e.g.Access.StartCLILogin(t.Context(), "laptop", "Linux", "peer", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := e.g.Access.DecideCLILogin(t.Context(), public, "bob", true, "allow"); err != nil {
		t.Fatal(err)
	}
	return func() (bool, bool) {
		_, err := e.g.Access.ExchangeConnectCode(t.Context(), code, "bob", "setup", "exchange")
		_, key, _, _ := e.g.Access.CollectCLILogin(t.Context(), secret, "collect")
		return err == nil, key != ""
	}
}

// Every way to end sessions also cancels what those sessions may have handed out, and says so once, with the name of the member.
func TestEndingSessionsCancelsUnusedCodes(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		member := e.g.Cfg.Users["bob"]
		member.Name = "Bob Demo"
		e.g.Cfg.Users["bob"] = member
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		for _, tc := range []struct {
			name, action string
			end          func(bob *http.Cookie)
		}{
			{"everywhere else", "session.sign_out_others", func(bob *http.Cookie) { browseOK(t, e, "POST", signOutOthers, bob, 200) }},
			{"everywhere", "person.session.sign_out", func(*http.Cookie) { browseOK(t, e, "POST", "/admin/api/people/bob/sign-out", admin, 200) }},
			{"one session", "session.end", func(bob *http.Cookie) {
				browseOK(t, e, "POST", ownSignIns+"/"+signInsOf(t, e, ownSignIns, bob).Browsers[0].ID+"/end", bob, 200)
			}},
			{"signing out", "session.end", func(bob *http.Cookie) {
				if w := browse(e, "POST", "/auth/logout", bob); w.Code != 204 {
					t.Fatalf("sign out = %d %s", w.Code, w.Body)
				}
			}},
			// The session of such a cookie is not on record, so only the codes go.
			{"signing out of a sign-in from before the upgrade", "connect_code.revoke_unused", func(*http.Cookie) {
				if w := browse(e, "POST", "/auth/logout", issueSessionCookie(t, e.g, "bob", time.Hour)); w.Code != 204 {
					t.Fatalf("sign out = %d %s", w.Code, w.Body)
				}
			}},
		} {
			usable := codesOf(t, e)
			bob := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
			before := len(auditsOf(t, e, ""))
			tc.end(bob)
			records := auditsOf(t, e, "")
			if len(records) != before+1 || records[0].Action != tc.action || !slices.Contains(records[0].ChangedFields, "connect_codes") {
				t.Errorf("%s: %d records, the last %+v", tc.name, len(records)-before, records[0])
			}
			if got := records[0]; got.TargetKind != "person" || got.TargetName != "Bob Demo" || !slices.Contains(got.Changes, access.AuditChange{Field: "connect_codes", To: "revoked"}) {
				t.Errorf("%s: the change history cannot name it: %+v", tc.name, got)
			}
			if code, login := usable(); code || login {
				t.Errorf("%s: the connect code works %v, the command-line sign-in %v", tc.name, code, login)
			}
		}
	})
}

// A session that is ended while its own request runs must not end the others, whenever that happens.
func TestAnEndedSessionCannotEndTheOthers(t *testing.T) {
	for _, recorded := range []bool{true, false} {
		// 先测出一次请求实际读取会话的次数，避免固定上限触发 t.Skipf。
		probe := useSessions(t, limitsFixture(t))
		probeStore := probe.g.Access.SQLiteStore()
		probeCookie := issueSessionCookie(t, probe.g, "bob", time.Hour)
		if recorded {
			probeCookie = signInFrom(t, probe, "bob", "192.0.2.40", safariOnIPhone)
		}
		totalReads := 0
		probe.g.Auth.UseSessions(func(ctx context.Context, user, session string) (string, time.Time, error) {
			if user == "bob" {
				totalReads++
			}
			return probeStore.Session(ctx, user, session)
		})
		browseOK(t, probe, "POST", signOutOthers, probeCookie, 200)
		if totalReads == 0 {
			t.Fatalf("recorded %v: sign-out-others did not read the session", recorded)
		}

		for at := 1; at <= totalReads; at++ {
			t.Run(fmt.Sprintf("recorded %v, after read %d", recorded, at), func(t *testing.T) {
				e := useSessions(t, limitsFixture(t))
				store := e.g.Access.SQLiteStore()
				admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
				thief := issueSessionCookie(t, e.g, "bob", time.Hour)
				other := func() *http.Cookie { return signInFrom(t, e, "bob", "192.0.2.41", chromeOnWindows) }
				keep := other()
				end := func() { // of a cookie without a record, together with all others
					browseOK(t, e, "POST", "/admin/api/people/bob/sign-out", admin, 200)
					keep = other()
				}
				if recorded {
					thief = signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
					id := signInsOf(t, e, ownSignIns, thief).Browsers
					end = func() {
						for _, row := range id {
							if row.Current {
								browseOK(t, e, "POST", bobSignIns+"/"+row.ID+"/end", admin, 200)
							}
						}
					}
				}
				reads, done := 0, false
				e.g.Auth.UseSessions(func(ctx context.Context, user, session string) (string, time.Time, error) {
					version, active, err := store.Session(ctx, user, session)
					if user == "bob" && !done {
						if reads++; reads == at {
							done = true
							end()
						}
					}
					return version, active, err
				})
				w := browse(e, "POST", signOutOthers, thief)
				if !done {
					t.Fatalf("expected session read %d (request read the session %d times)", at, reads)
				}
				if w.Code != 401 || len(w.Result().Cookies()) != 0 {
					t.Errorf("an ended session signed the others out: %d %s", w.Code, w.Body)
				}
				browseOK(t, e, "GET", ownPage, keep, 200)
			})
		}
	}
}

// While the store cannot be read, signing out removes the cookie and says that the session goes on elsewhere.
func TestSigningOutNeedsTheStore(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		cookie := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		db := e.g.Access.SQLiteStore().DB()
		if _, err := db.Exec(`ALTER TABLE sign_ins RENAME TO away`); err != nil {
			t.Fatal(err)
		}
		checkSignOut(t, e, cookie, 503)
		if _, err := db.Exec(`ALTER TABLE away RENAME TO sign_ins`); err != nil {
			t.Fatal(err)
		}
		// A copy of the cookie works, and the member can end it from another browser.
		browseOK(t, e, "GET", ownPage, cookie, 200)
		again := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		if list := signInsOf(t, e, ownSignIns, again).Browsers; len(list) != 2 {
			t.Fatalf("the session that goes on is not listed: %+v", list)
		}
		// Without a session there is nothing to end: signed out, ended, forged, none.
		forged := *cookie
		forged.Value += "0"
		for _, c := range []*http.Cookie{cookie, cookie, &forged, nil} {
			if w := browse(e, "POST", "/auth/logout", c); w.Code != 204 || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].Value != "" {
				t.Fatalf("sign out = %d %v", w.Code, w.Header())
			}
		}
		browseOK(t, e, "GET", ownPage, cookie, 401)
	})
}

// A session ends in one transaction with the record of it. If that fails, nothing ends, and the answer and the log say so.
func TestEndingSessionsNeedsTheRecord(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	db := e.g.Access.SQLiteStore().DB()
	admin, cookie := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows), signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
	id := signInsOf(t, e, ownSignIns, cookie).Browsers[0].ID
	if _, err := db.Exec(`CREATE TRIGGER no_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'simulated failure'); END`); err != nil {
		t.Fatal(err)
	}
	for path, asks := range map[string]*http.Cookie{"/auth/logout": cookie, ownSignIns + "/" + id + "/end": cookie, signOutOthers: cookie,
		bobSignIns + "/" + id + "/end": admin, "/admin/api/people/bob/sign-out": admin} {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		w := browse(e, "POST", path, asks)
		slog.SetDefault(old)
		request, status, message, logged := w.Header().Get("X-Tollarch-Request-Id"), 500, "session could not be ended", "end a session"
		if path == "/auth/logout" { // the browser forgets the cookie all the same
			status, message, logged = 503, "session_not_ended", "without ending its session"
		}
		if w.Code != status || (len(w.Result().Cookies()) != 0) != (status == 503) || !strings.Contains(w.Body.String(), message) || strings.Contains(w.Body.String(), "simulated") {
			t.Fatalf("%s without a record: %d %v %s", path, w.Code, w.Header(), w.Body)
		}
		if line := logs.String(); request == "" || !strings.Contains(line, logged) || !strings.Contains(line, request) || !strings.Contains(line, "simulated failure") {
			t.Fatalf("%s, log of request %q: %s", path, request, line)
		}
		browseOK(t, e, "GET", ownPage, cookie, 200)
	}
	if _, err := db.Exec(`DROP TRIGGER no_audit`); err != nil {
		t.Fatal(err)
	}
	if w := browse(e, "POST", "/auth/logout", cookie); w.Code != 204 {
		t.Fatalf("sign out = %d", w.Code)
	}
	rows := auditsOf(t, e, "session.end")
	if len(rows) != 1 || rows[0].Actor != "bob" || rows[0].TargetKind != "person" || rows[0].TargetID != "bob" || rows[0].RequestID == "" ||
		len(rows[0].Changes) != 1 || rows[0].Changes[0].From != "Safari, iPhone" || slices.Contains(rows[0].ChangedFields, "connect_codes") {
		t.Fatalf("records: %+v", rows)
	}
}

// A list that is cut says so, and always has the browser that asks.
func TestLongListsAreCutWithAMark(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		db := e.g.Access.SQLiteStore()
		admin, own := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows), signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		fill := func(n int, prefix, ended string) {
			t.Helper()
			now := time.Now().UnixMilli()
			for i := range n {
				if _, err := db.DB().Exec(fmt.Sprintf(`INSERT INTO sign_ins (id, user_id, version, method, browser, system, address, created_ms, active_ms, expires_ms, ended_ms)
					VALUES ('%s%d', 'bob', '', 'password', 'Chrome', 'Linux', '', %d, %d, %d, %s)`, prefix, i, now+int64(i), now, now+3_600_000, ended)); err != nil {
					t.Fatal(err)
				}
			}
		}
		type marks struct {
			Browsers []listedSignIn
			Ended    []listedSignIn
			More     bool `json:"browsers_truncated"`
			MoreOver bool `json:"ended_truncated"`
		}
		read := func(path string, cookie *http.Cookie) (out marks) {
			t.Helper()
			if err := json.Unmarshal(browseOK(t, e, "GET", path, cookie, 200).Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		fill(199, "open-", "NULL")
		fill(200, "over-", "1")
		if got := read(bobSignIns, admin); len(got.Browsers) != 200 || len(got.Ended) != 200 || got.More || got.MoreOver {
			t.Fatalf("complete lists: %d %v, %d %v", len(got.Browsers), got.More, len(got.Ended), got.MoreOver)
		}
		// 使用非十六进制前缀，避免误命中真实会话的 SHA-256 摘要 ID。
		if _, err := db.DB().Exec(`UPDATE sign_ins SET id = 'x' || id WHERE id LIKE 'open-%' OR id LIKE 'over-%'`); err != nil {
			t.Fatal(err)
		}
		fill(1, "open-", "NULL")
		fill(1, "over-", "1")
		got := read(ownSignIns, own)
		if len(got.Browsers) != 200 || len(got.Ended) != 200 || !got.More || !got.MoreOver {
			t.Fatalf("cut lists: %d %v, %d %v", len(got.Browsers), got.More, len(got.Ended), got.MoreOver)
		}
		// It is the oldest of all.
		if !got.Browsers[0].Current || got.Browsers[0].Browser != "Safari" {
			t.Fatalf("this browser is not first: %+v", got.Browsers[0])
		}
	})
}

// The address is only kept when it is known to be the client's.
func TestUnknownSignInAddressStaysEmpty(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	e.g.Cfg.TrustedProxies = []string{"10.0.0.0/8"}
	for _, tc := range []struct {
		name, peer, header, value, want string
	}{
		{"proxy with an address", "10.0.0.1", "X-Forwarded-For", "203.0.113.7", "203.0.113.7"},
		{"proxy with X-Real-IP", "10.0.0.1", "X-Real-IP", "203.0.113.8", "203.0.113.8"},
		{"proxy without a header", "10.0.0.1", "", "", ""},
		{"proxy that does not know", "10.0.0.1", "X-Forwarded-For", "unknown", ""},
		{"a proxy that is not trusted", "192.0.2.66", "X-Forwarded-For", "203.0.113.7", ""},
		{"no proxy", "192.0.2.67", "", "", "192.0.2.67"},
	} {
		request := func(path string, c *http.Cookie) *http.Request {
			r := fromBrowser("POST", path, tc.peer, chromeOnWindows)
			if tc.header != "" {
				r.Header.Set(tc.header, tc.value)
			}
			if c != nil {
				r.AddCookie(c)
			}
			return r
		}
		w := httptest.NewRecorder()
		if err := e.g.startSession(w, request("/", nil), "bob", "", access.SignInPassword); err != nil {
			t.Fatal(err)
		}
		cookie := w.Result().Cookies()[0]
		list := signInsOf(t, e, ownSignIns, cookie).Browsers
		if got := list[0].Address; !list[0].Current || got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		// Later activity keeps the last address that was known.
		s, err := e.g.session(request("/", cookie))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE sign_ins SET address = '198.51.100.1', active_ms = 0`); err != nil {
			t.Fatal(err)
		}
		s.ActiveAt = time.Time{}
		e.g.sessionActive(request("/", cookie), s)
		e.g.Bus.Wait()
		want := tc.want
		if want == "" {
			want = "198.51.100.1"
		}
		if got := signInsOf(t, e, ownSignIns, cookie).Browsers[0].Address; got != want {
			t.Errorf("%s, later: %q, want %q", tc.name, got, want)
		}
	}
}

// Requests of one page that find the same old activity do not wait for each other to write it.
func TestOneRequestWritesTheActivity(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	r := fromBrowser("GET", ownPage, "192.0.2.40", chromeOnWindows)
	r.AddCookie(signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows))
	s, err := e.g.session(r)
	if err != nil {
		t.Fatal(err)
	}
	s.ActiveAt = time.Now().Add(-time.Hour)
	busy, err := e.g.Access.SQLiteStore().DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{}, 5)
	for range 5 {
		go func() { e.g.sessionActive(r, s); done <- struct{}{} }()
	}
	for i := range 4 {
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = busy.Rollback()
			t.Fatalf("%d of 5 requests went on while one waits for the database, want 4", i)
		}
	}
	if err := busy.Rollback(); err != nil {
		t.Fatal(err)
	}
	<-done
	e.g.Bus.Wait()
	// The next activity is written again.
	e.g.sessionActive(r, auth.Session{User: "bob", ID: s.ID, ActiveAt: time.Now().Add(-time.Hour)})
	e.g.Bus.Wait()
}

// What a member gets about their own sign-ins, field by field.
func TestOwnSignInsHaveOnlyTheseFields(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	other, cookie := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone), signInFrom(t, e, "bob", "192.0.2.41", chromeOnWindows)
	if w := browse(e, "POST", "/auth/logout", other); w.Code != 204 {
		t.Fatalf("sign out = %d", w.Code)
	}
	usable := codesOf(t, e)
	if _, login := usable(); !login {
		t.Fatal("no computer")
	}
	key, _, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	callFrom(t, e, "203.0.113.9", "curl/8", key, "/v1/chat/completions", echoChat, 200)
	var got map[string]any
	if err := json.Unmarshal(browseOK(t, e, "GET", ownSignIns, cookie, 200).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	fields := map[string]bool{}
	var walk func(prefix string, v any)
	walk = func(prefix string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for name, inner := range v {
				fields[prefix+name] = true
				walk(prefix+name+".", inner)
			}
		case []any:
			for _, inner := range v {
				walk(prefix, inner)
			}
		}
	}
	walk("", got)
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	slices.Sort(names)
	want := strings.Fields(`browsers browsers.address browsers.address_location browsers.browser browsers.current browsers.id browsers.last_active_at browsers.method
		browsers.signed_in_at browsers.system browsers_truncated
		computers computers.key_id computers.name computers.signed_in_at computers.system
		ended ended.address ended.address_location ended.browser ended.id ended.last_active_at ended.method ended.signed_in_at ended.system ended_truncated
		kept_days last_request_at last_sign_in last_sign_in.at last_sign_in.method`)
	if !slices.Equal(names, want) {
		t.Fatalf("fields:\n%v\nwant:\n%v", names, want)
	}
}

// signSessionV3ForTest 按 auth.Manager 的 session-v3 签名格式构造测试 Cookie，用于覆盖过期但签名合法的边界。
func signSessionV3ForTest(name, user, version, id string, expSec int64) *http.Cookie {
	v := user + "|" + strconv.FormatInt(expSec, 10) + "|" + version + "|" + id
	mac := hmac.New(sha256.New, []byte(strings.Repeat("s", 32)))
	mac.Write([]byte("session-v3"))
	mac.Write([]byte{0})
	mac.Write([]byte(v))
	return &http.Cookie{
		Name:  name,
		Value: base64.RawURLEncoding.EncodeToString([]byte(v)) + "." + hex.EncodeToString(mac.Sum(nil)),
	}
}

func rawSessionIDOfCookie(t *testing.T, c *http.Cookie) string {
	t.Helper()
	payload, _, ok := strings.Cut(c.Value, ".")
	if !ok {
		t.Fatalf("cookie 缺少签名分隔符: %q", c.Value)
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	cut := strings.LastIndexByte(text, '|')
	if cut <= 0 {
		t.Fatalf("cookie 缺少会话 ID: %q", text)
	}
	return text[cut+1:]
}

// 同一会话续期后，持旧版本 Cookie 退出登录必须结束服务端会话并记一条 session.end 审计；
// 该旧 Cookie 仍不得打开任何其他接口，且非法签名、过期或无会话 ID 的 Cookie 不得结束任何会话。
func TestSignOutWithOlderCookieOfRenewedSession(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		e.g.Cfg.Profile = "selfhost"

		// 1. 同一会话有两份 Cookie：副本 A 调用 sign-out-others 续期，副本 B 仍保留旧版本号。
		older := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		other := signInFrom(t, e, "bob", "192.0.2.41", chromeOnWindows)
		renewed := browseOK(t, e, "POST", signOutOthers, older, 200).Result().Cookies()[0]
		browseOK(t, e, "GET", ownPage, renewed, 200)
		browseOK(t, e, "GET", ownPage, other, 401)
		renewedID := signInsOf(t, e, ownSignIns, renewed).Browsers[0].ID

		// 管理员续期后的旧 Cookie 同样不得访问任何接口。
		adminOlder := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		adminRenewed := browseOK(t, e, "POST", signOutOthers, adminOlder, 200).Result().Cookies()[0]
		browseOK(t, e, "GET", "/admin/api/people", adminRenewed, 200)

		// 2. 旧版本 Cookie 在除退出登录外的所有接口上均返回 401。
		for _, tc := range []struct {
			method, path string
			cookie       *http.Cookie
		}{
			{"GET", ownPage, older},
			{"GET", ownSignIns, older},
			{"GET", "/portal/api/keys", older},
			{"POST", signOutOthers, older},
			{"POST", ownSignIns + "/" + renewedID + "/end", older},
			{"GET", "/admin/api/people", adminOlder},
			{"GET", bobSignIns, adminOlder},
		} {
			w := browseOK(t, e, tc.method, tc.path, tc.cookie, 401)
			if len(w.Result().Cookies()) != 0 {
				t.Fatalf("%s %s with older cookie set cookies: %v", tc.method, tc.path, w.Result().Cookies())
			}
		}

		// 3. 旧版本 Cookie 调 POST /auth/logout 仍须通过同源与 JSON 媒体类型校验。
		crossOrigin := fromBrowser("POST", "/auth/logout", "198.51.100.9", chromeOnWindows)
		crossOrigin.Header.Set("Origin", "https://other.example")
		crossOrigin.AddCookie(older)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, crossOrigin)
		if w.Code != 403 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("cross-origin logout with older cookie = %d cookies=%v %s", w.Code, w.Result().Cookies(), w.Body)
		}
		badType := fromBrowser("POST", "/auth/logout", "198.51.100.9", chromeOnWindows)
		badType.Header.Set("Origin", e.g.Cfg.PublicURL)
		badType.Header.Set("Content-Type", "text/plain")
		badType.AddCookie(older)
		w = httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, badType)
		if w.Code != 415 || len(w.Result().Cookies()) != 0 {
			t.Fatalf("non-JSON logout with older cookie = %d cookies=%v %s", w.Code, w.Result().Cookies(), w.Body)
		}
		browseOK(t, e, "GET", ownPage, renewed, 200)

		// 4. 合法同源 POST /auth/logout 使用旧版本 Cookie 必须结束续期后的会话、作废未使用接入码并写审计。
		usable := codesOf(t, e)
		beforeAudit := len(auditsOf(t, e, "session.end"))
		if w := browse(e, "POST", "/auth/logout", older); w.Code != 204 || len(w.Result().Cookies()) != 1 || w.Result().Cookies()[0].Value != "" {
			t.Fatalf("logout with older cookie = %d cookies=%v %s", w.Code, w.Result().Cookies(), w.Body)
		}
		browseOK(t, e, "GET", ownPage, renewed, 401)
		if code, login := usable(); code || login {
			t.Fatalf("unused codes survived logout with older cookie: code=%v login=%v", code, login)
		}
		endAudits := auditsOf(t, e, "session.end")
		if len(endAudits) != beforeAudit+1 || endAudits[0].Actor != "bob" || endAudits[0].AuthMethod != "oidc_session" || endAudits[0].TargetID != "bob" ||
			!slices.Contains(endAudits[0].ChangedFields, "browser_session") {
			t.Fatalf("expected one session.end audit record, got %+v", endAudits)
		}

		// 5. 错签名、已过期、无会话 ID（含旧版本与当前版本）的 Cookie 均不得结束任何会话。
		legacyStale := issueSessionCookie(t, e.g, "bob", time.Hour)
		older2 := signInFrom(t, e, "bob", "192.0.2.42", safariOnIPhone)
		renewed2 := browseOK(t, e, "POST", signOutOthers, older2, 200).Result().Cookies()[0]
		browseOK(t, e, "GET", ownPage, renewed2, 200)
		usable2 := codesOf(t, e)
		auditCountBefore := len(auditsOf(t, e, ""))

		badSig := *older2
		badSig.Value += "0"
		expired := signSessionV3ForTest(renewed2.Name, "bob", "", rawSessionIDOfCookie(t, renewed2), time.Now().Add(-time.Second).Unix())
		for _, tc := range []struct {
			name   string
			cookie *http.Cookie
		}{
			{"wrong signature", &badSig},
			{"expired", expired},
			{"stale cookie without session ID", legacyStale},
		} {
			if w := browse(e, "POST", "/auth/logout", tc.cookie); w.Code != 204 {
				t.Fatalf("%s logout = %d %s", tc.name, w.Code, w.Body)
			}
			browseOK(t, e, "GET", ownPage, renewed2, 200)
			if got := len(auditsOf(t, e, "")); got != auditCountBefore {
				t.Fatalf("%s wrote an audit record: before=%d after=%d", tc.name, auditCountBefore, got)
			}
		}
		if code, login := usable2(); !code || !login {
			t.Fatalf("invalid/expired/legacy-stale logout revoked codes: code=%v login=%v", code, login)
		}

		// 当前版本但无会话 ID 的升级前 Cookie 退出登录不得结束其他已记录会话。
		legacyCurrent := issueSessionCookie(t, e.g, "bob", time.Hour)
		if w := browse(e, "POST", "/auth/logout", legacyCurrent); w.Code != 204 {
			t.Fatalf("legacy current logout = %d %s", w.Code, w.Body)
		}
		browseOK(t, e, "GET", ownPage, renewed2, 200)
	})
}

// 写锁被占用时，记录会话最近活动不得阻塞只读请求，并在释放后由后台单写任务完成且可干净退出。
func TestReadRequestDoesNotWaitForSessionActivityWriteLock(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		bobCookie := signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
		aliceCookie := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		store := e.g.Access.SQLiteStore()
		db := store.DB()
		if _, err := db.Exec(`UPDATE sign_ins SET active_ms = 0 WHERE user_id = 'bob'`); err != nil {
			t.Fatal(err)
		}

		rBob := fromBrowser("GET", ownPage, "198.51.100.9", chromeOnWindows)
		rBob.AddCookie(bobCookie)
		sBob, err := e.g.session(rBob)
		if err != nil {
			t.Fatal(err)
		}
		sBob.ActiveAt = time.Time{}

		// 占住写事务锁（SQLite 为 s.mu 与唯一写连接，PostgreSQL 为全局 advisory 写锁）。
		txStarted := make(chan struct{})
		release := make(chan struct{})
		txDone := make(chan error, 1)
		go func() {
			txDone <- store.WithTx(context.Background(), func(*sql.Tx) error {
				close(txStarted)
				<-release
				return nil
			})
		}()
		<-txStarted

		const n = 5
		if store.Dialect().IsSingleWriter() {
			// SQLite 内存测试库共享唯一连接，这里直接验证 sessionActive 不会在写锁上阻塞。
			done := make(chan struct{}, n)
			for range n {
				go func() {
					e.g.sessionActive(rBob, sBob)
					done <- struct{}{}
				}()
			}
			for i := range n {
				select {
				case <-done:
				case <-time.After(500 * time.Millisecond):
					close(release)
					<-txDone
					e.g.Bus.Wait()
					t.Fatalf("sessionActive call %d blocked on write lock", i)
				}
			}
		} else {
			// PostgreSQL 下发出不走 WithTx 的真实 HTTP 只读请求（/portal/api/sign-ins）：
			// bob 触发最近活动写入，alice 并发读取，均须立即返回 200。
			statusCh := make(chan int, n+1)
			for range n {
				go func() {
					r := fromBrowser("GET", ownSignIns, "198.51.100.9", chromeOnWindows)
					r.AddCookie(bobCookie)
					w := httptest.NewRecorder()
					e.requestHandler().ServeHTTP(w, r)
					statusCh <- w.Code
				}()
			}
			go func() {
				r := fromBrowser("GET", ownSignIns, "10.0.0.2", chromeOnWindows)
				r.AddCookie(aliceCookie)
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				statusCh <- w.Code
			}()
			for i := range n + 1 {
				select {
				case code := <-statusCh:
					if code != 200 {
						close(release)
						<-txDone
						e.g.Bus.Wait()
						t.Fatalf("read request %d = %d, want 200", i, code)
					}
				case <-time.After(500 * time.Millisecond):
					close(release)
					<-txDone
					e.g.Bus.Wait()
					t.Fatalf("read request %d blocked on session activity write lock", i)
				}
			}
		}

		close(release)
		if err := <-txDone; err != nil {
			t.Fatal(err)
		}
		e.g.Bus.Wait()

		var activeMS int64
		var address string
		if err := db.QueryRow(`SELECT active_ms, address FROM sign_ins WHERE user_id = 'bob'`).Scan(&activeMS, &address); err != nil {
			t.Fatal(err)
		}
		if activeMS == 0 || address != "198.51.100.9" {
			t.Fatalf("background activity write did not complete: active_ms=%d address=%q", activeMS, address)
		}
	})
}
