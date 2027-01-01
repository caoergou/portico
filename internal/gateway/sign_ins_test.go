package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

const (
	chromeOnWindows = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
	safariOnIPhone  = "Mozilla/5.0 (iPhone; CPU iPhone OS 19_1 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/19.1 Mobile/15E148 Safari/604.1"
)

// useSessions wires browser sessions as the server does, with a secret that replicas share.
func useSessions(t *testing.T, e *env) *env {
	t.Helper()
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: e.g.Cfg.PublicURL, SessionSecret: strings.Repeat("s", 32)})
	if err != nil {
		t.Fatal(err)
	}
	mgr.UseSessions(e.g.Access.SQLiteStore().Session)
	e.g.Auth = mgr
	return e
}

func fromBrowser(method, path, ip, userAgent string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader("{}"))
	r.RemoteAddr = ip + ":4711"
	r.Header.Set("User-Agent", userAgent)
	r.Header.Set("Content-Type", "application/json")
	return r
}

func signInFrom(t *testing.T, e *env, user, ip, userAgent string) *http.Cookie {
	t.Helper()
	version, err := e.g.Access.SQLiteStore().SessionVersion(t.Context(), user)
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	if err := e.g.startSession(w, fromBrowser("POST", "/auth/password/login", ip, userAgent), user, version, access.SignInPassword); err != nil {
		t.Fatal(err)
	}
	return w.Result().Cookies()[0]
}

// browse sends one request of a browser that moved to another address.
func browse(e *env, method, path string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := fromBrowser(method, path, "198.51.100.9", chromeOnWindows)
	r.Header.Set("Origin", e.g.Cfg.PublicURL)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	return w
}

func browseOK(t *testing.T, e *env, method, path string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := browse(e, method, path, cookie)
	if w.Code != want || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("%s %s = %d, want %d with a request ID: %s", method, path, w.Code, want, w.Body)
	}
	return w
}

type listedSignIns struct {
	Last *struct {
		At     time.Time `json:"at"`
		Method string    `json:"method"`
	} `json:"last_sign_in"`
	Since     *time.Time `json:"recorded_since"`
	KeptDays  int        `json:"kept_days"`
	Browsers  []listedSignIn
	Ended     []listedSignIn
	Computers []struct {
		KeyID      string `json:"key_id"`
		Name       string
		System     string
		Address    string
		SignedInAt time.Time  `json:"signed_in_at"`
		LastUsedAt *time.Time `json:"last_used_at"`
	}
}

type listedSignIn struct {
	ID, Browser, System, Address, Method string
	Place                                *struct{ Internal bool } `json:"address_location"`
	SignedInAt                           time.Time                `json:"signed_in_at"`
	LastActiveAt                         time.Time                `json:"last_active_at"`
	Current                              bool
}

func signInsOf(t *testing.T, e *env, path string, cookie *http.Cookie) (out listedSignIns) {
	t.Helper()
	w := browseOK(t, e, "GET", path, cookie, 200)
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%s: %v %v %s", path, err, w.Header(), w.Body)
	}
	if out.Browsers == nil || out.Ended == nil || out.Computers == nil {
		t.Fatalf("a list is null: %s", w.Body)
	}
	return out
}

func auditsOf(t *testing.T, e *env, action string) []access.AuditEvent {
	t.Helper()
	rows, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Action: action})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

const (
	ownSignIns = "/portal/api/sign-ins"
	bobSignIns = "/admin/api/people/bob/sign-ins"
	ownPage    = "/portal/api/me"
)

func TestTwoBrowsersAreTwoSignIns(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		windows := signInFrom(t, e, "bob", "10.0.0.12", chromeOnWindows)
		phone := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)

		own := signInsOf(t, e, ownSignIns, windows)
		if len(own.Browsers) != 2 || len(own.Ended) != 0 {
			t.Fatalf("own list: %+v", own)
		}
		byBrowser := map[string]listedSignIn{}
		for _, row := range own.Browsers {
			byBrowser[row.Browser+" on "+row.System] = row
		}
		first, second := byBrowser["Chrome on Windows"], byBrowser["Safari on iPhone"]
		if !first.Current || second.Current || first.Address != "10.0.0.12" || first.Place == nil || !first.Place.Internal || second.Address != "192.0.2.40" ||
			first.Method != "password" || time.Since(first.SignedInAt) > time.Minute || time.Since(second.LastActiveAt) > time.Minute {
			t.Fatalf("own list: %+v", own.Browsers)
		}
		if own.Last == nil || own.Last.Method != "password" || own.KeptDays != 90 {
			t.Fatalf("last sign-in: %+v", own)
		}

		// The member ends the phone. The computer goes on.
		end := func(path string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
			t.Helper()
			return browseOK(t, e, "POST", path+"/end", cookie, want)
		}
		end(ownSignIns+"/"+second.ID, windows, 200)
		browseOK(t, e, "GET", ownPage, phone, 401)
		browseOK(t, e, "GET", ownPage, windows, 200)
		end(ownSignIns+"/"+second.ID, windows, 404)
		if rows := auditsOf(t, e, "session.end"); len(rows) != 1 || rows[0].Actor != "bob" || rows[0].TargetID != "bob" {
			t.Fatalf("audit of the member: %+v", rows)
		}

		// The administrator sees the same and ends the other one.
		seen := signInsOf(t, e, bobSignIns, admin)
		if len(seen.Browsers) != 1 || seen.Browsers[0].ID != first.ID || seen.Browsers[0].Current || len(seen.Ended) != 1 || seen.Ended[0].ID != second.ID {
			t.Fatalf("seen by the administrator: %+v", seen)
		}
		w := end(bobSignIns+"/"+first.ID, admin, 200)
		if !strings.Contains(w.Body.String(), `"ended": true`) && !strings.Contains(w.Body.String(), `"ended":true`) {
			t.Fatalf("answer: %s", w.Body)
		}
		browseOK(t, e, "GET", ownPage, windows, 401)
		browseOK(t, e, "GET", ownPage, admin, 200)
		rows := auditsOf(t, e, "person.session.end")
		if len(rows) != 1 || rows[0].Actor != "alice" || rows[0].TargetKind != "person" || rows[0].TargetID != "bob" || rows[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") ||
			len(rows[0].Changes) != 1 || rows[0].Changes[0].From != "Chrome, Windows" {
			t.Fatalf("audit of the administrator: %+v", rows)
		}
		end("/admin/api/people/nobody/sign-ins/"+first.ID, admin, 404)
		browseOK(t, e, "GET", "/admin/api/people/nobody/sign-ins", admin, 404)
	})
}

func TestEndedSessionIsRefusedByEveryReplica(t *testing.T) {
	dsn := postgresTestDSN(t)
	a, b := useSessions(t, postgresFixture(t, dsn)), useSessions(t, postgresFixture(t, dsn))
	cookie := signInFrom(t, a, "bob", "192.0.2.40", safariOnIPhone)
	other := signInFrom(t, b, "bob", "192.0.2.41", chromeOnWindows)
	for _, e := range []*env{a, b} {
		browseOK(t, e, "GET", ownPage, cookie, 200)
	}
	id := ""
	for _, row := range signInsOf(t, b, ownSignIns, other).Browsers {
		if !row.Current {
			id = row.ID
		}
	}
	browseOK(t, b, "POST", ownSignIns+"/"+id+"/end", other, 200)
	for _, e := range []*env{a, b} {
		browseOK(t, e, "GET", ownPage, cookie, 401)
		browseOK(t, e, "GET", ownPage, other, 200)
	}
}

func TestEverySessionEndsTogether(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		db := e.g.Access.SQLiteStore()
		for name, end := range map[string]func(){
			"sign out everywhere": func() { browseOK(t, e, "POST", "/admin/api/people/bob/sign-out", admin, 200) },
			// A version without this table moves the session version only.
			"an earlier version": func() {
				if err := db.WithTx(t.Context(), func(tx *sql.Tx) error {
					_, err := tx.Exec(`INSERT INTO session_versions VALUES ('bob', 'moved') ON CONFLICT(subject) DO UPDATE SET version = excluded.version`)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			},
		} {
			one, two := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone), signInFrom(t, e, "bob", "192.0.2.41", chromeOnWindows)
			if list := signInsOf(t, e, bobSignIns, admin); len(list.Browsers) != 2 {
				t.Fatalf("%s, before: %+v", name, list)
			}
			end()
			for _, cookie := range []*http.Cookie{one, two} {
				browseOK(t, e, "GET", ownPage, cookie, 401)
			}
			if list := signInsOf(t, e, bobSignIns, admin); len(list.Browsers) != 0 || len(list.Ended) < 2 || list.Last == nil {
				t.Errorf("%s: %+v", name, list)
			}
		}

		// The member keeps the browser that asks, with its record.
		keep, drop := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone), signInFrom(t, e, "bob", "192.0.2.41", chromeOnWindows)
		renewed := browseOK(t, e, "POST", "/portal/api/session/sign-out-others", keep, 200).Result().Cookies()[0]
		browseOK(t, e, "GET", ownPage, drop, 401)
		browseOK(t, e, "GET", ownPage, keep, 401)
		if list := signInsOf(t, e, ownSignIns, renewed); len(list.Browsers) != 1 || !list.Browsers[0].Current || list.Browsers[0].Browser != "Safari" {
			t.Fatalf("after signing out the others: %+v", list)
		}
		// Disabling ends it, and restoring does not bring it back.
		browseOK(t, e, "POST", "/admin/api/people/bob/offboard", admin, 200)
		browseOK(t, e, "GET", ownPage, renewed, 401)
		browseOK(t, e, "POST", "/admin/api/people/bob/restore", admin, 200)
		browseOK(t, e, "GET", ownPage, renewed, 401)
		if list := signInsOf(t, e, bobSignIns, admin); len(list.Browsers) != 0 {
			t.Fatalf("after disabling: %+v", list)
		}
	})
}

func TestSigningOutEndsTheSession(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	cookie := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
	if w := browse(e, "POST", "/auth/logout", cookie); w.Code != 204 {
		t.Fatalf("sign out = %d %s", w.Code, w.Body)
	}
	// A copy of the cookie is worth nothing.
	browseOK(t, e, "GET", ownPage, cookie, 401)
}

// Cookies from a version without records go on, cannot be listed, and end with all others.
func TestCookiesFromBeforeTheUpgrade(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		old := issueSessionCookie(t, e.g, "bob", time.Hour)
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		if list := signInsOf(t, e, ownSignIns, old); len(list.Browsers) != 0 || list.Last != nil {
			t.Fatalf("listed: %+v", list)
		}
		browseOK(t, e, "POST", "/admin/api/people/bob/sign-out", admin, 200)
		browseOK(t, e, "GET", ownPage, old, 401)
		old = issueSessionCookie(t, e.g, "bob", time.Hour)
		renewed := browseOK(t, e, "POST", "/portal/api/session/sign-out-others", old, 200).Result().Cookies()[0]
		browseOK(t, e, "GET", ownPage, old, 401)
		browseOK(t, e, "GET", ownPage, renewed, 200)
	})
}

func TestLastActivityIsWrittenRarely(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		cookie := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		db := e.g.Access.SQLiteStore().DB()
		activeAt := func(ago time.Duration) int64 {
			t.Helper()
			at := time.Now().Add(-ago).UnixMilli()
			if _, err := db.Exec(fmt.Sprintf(`UPDATE sign_ins SET active_ms = %d`, at)); err != nil {
				t.Fatal(err)
			}
			return at
		}
		stored := func() (at int64, address string) {
			t.Helper()
			if err := db.QueryRow(`SELECT active_ms, address FROM sign_ins`).Scan(&at, &address); err != nil {
				t.Fatal(err)
			}
			return at, address
		}
		recent := activeAt(4 * time.Minute)
		for range 3 {
			browseOK(t, e, "GET", ownPage, cookie, 200)
		}
		if at, address := stored(); at != recent || address != "192.0.2.40" {
			t.Fatalf("written within five minutes: %d %s", at, address)
		}
		activeAt(6 * time.Minute)
		browseOK(t, e, "GET", ownPage, cookie, 200)
		written, address := stored()
		if time.Since(time.UnixMilli(written)) > time.Minute || address != "198.51.100.9" {
			t.Fatalf("after five minutes: %d %s", written, address)
		}
		browseOK(t, e, "GET", ownPage, cookie, 200)
		if at, _ := stored(); at != written {
			t.Fatal("the next request wrote again")
		}
	})
}

// Between two writes a request does not even start a transaction, which would wait for every other write.
func TestRecentActivityNeedsNoTransaction(t *testing.T) {
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	e := useSessions(t, limitsFixture(t))
	r := fromBrowser("GET", ownPage, "192.0.2.40", chromeOnWindows)
	e.g.Bus.Wait()
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	for ago, want := range map[time.Duration]bool{4 * time.Minute: false, 6 * time.Minute: true} {
		logs.Reset()
		e.g.sessionActive(r, auth.Session{User: "bob", ID: "fixture", ActiveAt: time.Now().Add(-ago)})
		e.g.Bus.Wait()
		if tried := strings.Contains(logs.String(), "activity of a session"); tried != want {
			t.Errorf("active %s ago: tried to write %v, want %v", ago, tried, want)
		}
	}
}

func TestForgedUserAgentIsAnUnknownDevice(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	for _, ua := range []string{"", `<img src=x onerror=alert(1)>`, "Tool/1 (secret-marker)", strings.Repeat("A", 300_000), strings.Repeat("x", 5000) + chromeOnWindows} {
		cookie := signInFrom(t, e, "bob", "192.0.2.40", ua)
		w := browseOK(t, e, "GET", ownSignIns, cookie, 200)
		var list listedSignIns
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		if list.Browsers[0].Browser+list.Browsers[0].System != "" || w.Body.Len() > 8000 || strings.Contains(w.Body.String(), "onerror") || strings.Contains(w.Body.String(), "secret-marker") {
			t.Fatalf("%.40q: %.400s", ua, w.Body)
		}
	}
	var longest int
	if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT max(length(browser || system)) FROM sign_ins`).Scan(&longest); err != nil || longest != 0 {
		t.Fatalf("stored %d characters: %v", longest, err)
	}
}

func TestMembersReachOnlyTheirOwnSignIns(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		e.g.Cfg.Profile = "selfhost"
		bob, alice := signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone), signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		hers := signInsOf(t, e, ownSignIns, alice).Browsers[0].ID
		for _, row := range signInsOf(t, e, ownSignIns, bob).Browsers {
			if row.ID == hers {
				t.Fatal("a member sees the session of someone else")
			}
		}
		// The same answer as for an ID that does not exist.
		foreign, missing := browse(e, "POST", ownSignIns+"/"+hers+"/end", bob), browse(e, "POST", ownSignIns+"/missing/end", bob)
		if foreign.Code != 404 || missing.Code != 404 || foreign.Body.String() != missing.Body.String() {
			t.Fatalf("foreign %d %s, missing %d %s", foreign.Code, foreign.Body, missing.Code, missing.Body)
		}
		// An administrator names the member the session belongs to.
		browseOK(t, e, "POST", bobSignIns+"/"+hers+"/end", alice, 404)
		key, _, err := e.g.Access.CreateKey("alice", "laptop")
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"GET /admin/api/people/alice/sign-ins", "POST /admin/api/people/alice/sign-ins/" + hers + "/end", "GET " + ownSignIns, "POST " + ownSignIns + "/" + hers + "/end"} {
			method, path, _ := strings.Cut(path, " ")
			if strings.HasPrefix(path, "/admin") {
				browseOK(t, e, method, path, bob, 403)
			}
			browseOK(t, e, method, path, nil, 401)
			for _, header := range [][2]string{{"Authorization", "Bearer " + key}, {"X-Api-Key", key}} {
				r := fromBrowser(method, path, "10.0.0.2", chromeOnWindows)
				r.Header.Set(header[0], header[1])
				r.AddCookie(alice)
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				if w.Code != 403 || w.Header().Get("Cache-Control") != "no-store" {
					t.Errorf("%s %s with a key = %d", method, path, w.Code)
				}
			}
			if method == "POST" {
				r := fromBrowser(method, path, "10.0.0.2", chromeOnWindows)
				r.Header.Set("Origin", "https://other.example")
				r.AddCookie(alice)
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				if w.Code != 403 {
					t.Errorf("%s from another site = %d", path, w.Code)
				}
			}
		}
		browseOK(t, e, "GET", ownPage, alice, 200)
		// The list of members has no address.
		if w := browseOK(t, e, "GET", "/admin/api/people", alice, 200); strings.Contains(w.Body.String(), "192.0.2.40") {
			t.Fatal("the list of members holds an address")
		}
	})
}

func TestUnreadableSignInsAreRefused(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		db := e.g.Access.SQLiteStore().DB()
		rename := func(from, to string) {
			t.Helper()
			if _, err := db.Exec(`ALTER TABLE ` + from + ` RENAME TO ` + to); err != nil {
				t.Fatal(err)
			}
		}
		// A part that cannot be read is an error, not an empty list.
		rename("audit_events", "away")
		if w := browseOK(t, e, "GET", bobSignIns, admin, 503); strings.Contains(w.Body.String(), "browsers") {
			t.Fatalf("a failed read has a list: %s", w.Body)
		}
		rename("away", "audit_events")
		rename("sign_ins", "away")
		unreadableAnswer(t, browse(e, "GET", ownPage, admin))
		w := httptest.NewRecorder()
		if err := e.g.startSession(w, fromBrowser("POST", "/", "192.0.2.40", chromeOnWindows), "bob", "", access.SignInPassword); err == nil || len(w.Result().Cookies()) != 0 {
			t.Fatalf("a sign-in without a record got a cookie: %v", err)
		}
		rename("away", "sign_ins")
		browseOK(t, e, "GET", ownPage, admin, 200)
	})
}

func TestEndedSignInsAreForgotten(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		db := e.g.Access.SQLiteStore().DB()
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		day := 24 * time.Hour.Milliseconds()
		shift := func(days int64) {
			t.Helper()
			if _, err := db.Exec(fmt.Sprintf(`UPDATE sign_ins SET created_ms = created_ms - %[1]d, active_ms = active_ms - %[1]d, expires_ms = expires_ms - %[1]d WHERE user_id = 'bob'`, days*day)); err != nil {
				t.Fatal(err)
			}
			if err := e.g.forgetIPs(t.Context(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		shift(89)
		if list := signInsOf(t, e, bobSignIns, admin); len(list.Browsers) != 0 || len(list.Ended) != 1 || list.Ended[0].Address != "192.0.2.40" || list.Last == nil {
			t.Fatalf("within the period: %+v", list)
		}
		shift(2)
		if list := signInsOf(t, e, bobSignIns, admin); len(list.Ended) != 0 || list.Last != nil {
			t.Fatalf("after the period: %+v", list)
		}
		browseOK(t, e, "GET", ownPage, admin, 200)
	})
}

// The answer says from when on the list is complete, whenever a version that recorded no sign-ins ran before.
func TestSignInsAreRecordedSinceTheUpgrade(t *testing.T) {
	sourceStores(t, func(t *testing.T, e *env, reopen func() *env) {
		exec := func(statement string) {
			t.Helper()
			if _, err := e.g.Access.SQLiteStore().DB().Exec(statement); err != nil {
				t.Fatal(err)
			}
		}
		list := func() listedSignIns {
			t.Helper()
			return signInsOf(t, e, bobSignIns, issueSessionCookie(t, e.g, "alice", time.Hour))
		}
		start := func(version string) listedSignIns {
			t.Helper()
			e = useSessions(t, reopen())
			if err := e.g.Access.SQLiteStore().MarkProgramStarted(version); err != nil {
				t.Fatal(err)
			}
			return list()
		}
		complete := func(what string, got listedSignIns) {
			t.Helper()
			if got.Since != nil {
				t.Fatalf("%s misses sign-ins before %v", what, got.Since)
			}
		}
		recent := func(what string, got listedSignIns, before time.Time) time.Time {
			t.Helper()
			if got.Since == nil || got.Since.Before(before) || time.Since(*got.Since) > time.Minute || got.Last != nil {
				t.Fatalf("%s: recorded since %v, the last sign-in %v", what, got.Since, got.Last)
			}
			return *got.Since
		}
		// All members of this fixture come from the configuration.
		complete("a new installation", start("v2.0.0"))
		signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		complete("a restart", start("v2.0.0"))
		complete("an upgrade between versions that record", start("v2.1.0"))
		if list().Last == nil {
			t.Fatal("the sign-in is lost")
		}

		// A version without this record ran in between. All it leaves is its name.
		exec(`UPDATE tollarch_upgrade_metadata SET value = 'v1.0.0' WHERE name = 'last_program'`)
		before := time.Now().Truncate(time.Millisecond)
		since := recent("back and forth", start("v2.1.0"), before)
		if again := recent("the next start", start("v2.1.0"), before); !again.Equal(since) {
			t.Fatalf("the next start moved it: %v, %v", since, again)
		}
		signInFrom(t, e, "bob", "192.0.2.40", safariOnIPhone)
		if got := list(); got.Last == nil || got.Since == nil {
			t.Fatalf("after a new sign-in: %+v", got)
		}

		// The first start after a version without this record, which not always left its name.
		var members int
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM principals`).Scan(&members); err != nil || members != 0 {
			t.Fatalf("%d members in the database: %v", members, err)
		}
		if _, _, err := e.g.Access.IssueConnectCode(t.Context(), "bob", "trace"); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"last_program", "none"} {
			exec(`DELETE FROM tollarch_upgrade_metadata WHERE name LIKE 'sign_ins%' OR name <> '` + name + `'`)
			exec(`DELETE FROM sign_ins`)
			before = time.Now().Truncate(time.Millisecond)
			recent("the upgrade with "+name, start("v2.1.0"), before)
		}

		// Later than the kept period it no longer matters.
		e.g.Cfg.IPRetentionDays = new(int)
		*e.g.Cfg.IPRetentionDays = 1
		exec(`UPDATE tollarch_upgrade_metadata SET value = '2026-01-01T00:00:00.000000000Z' WHERE name = 'sign_ins_since'`)
		if got := list(); got.Since != nil || got.KeptDays != 1 {
			t.Fatalf("after the kept period: %+v", got)
		}
	})
}

func TestComputersOfTheCommandLine(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		useSessions(t, e)
		admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
		login := func(name, system string) string {
			t.Helper()
			code, secret, _, err := e.g.Access.StartCLILogin(t.Context(), name, system, "peer", "10.0.3.18")
			if err != nil {
				t.Fatal(err)
			}
			if err := e.g.Access.DecideCLILogin(t.Context(), code, "bob", true, "allow"); err != nil {
				t.Fatal(err)
			}
			_, key, _, err := e.g.Access.CollectCLILogin(t.Context(), secret, "collect")
			if err != nil || key == "" {
				t.Fatalf("collect: %v", err)
			}
			return key
		}
		laptop := login("bob-laptop", "Ubuntu 24.04")
		login("bob-desktop", "Windows 11")
		if ev := auditsOf(t, e, "cli_login.collect")[0]; !strings.HasPrefix(ev.TargetName, "bob-desktop-tollarch (tla_") || len(ev.Changes) != 1 || ev.Changes[0] != (access.AuditChange{Field: "system", To: "Windows 11"}) {
			t.Fatalf("record of the sign-in: %+v", ev)
		}
		// A key with such a name is no computer.
		if _, _, err := e.g.Access.CreateKey("bob", "fake-tollarch"); err != nil {
			t.Fatal(err)
		}
		callFrom(t, e, "203.0.113.9", "curl/8", laptop, "/v1/chat/completions", echoChat, 200)
		computers := signInsOf(t, e, bobSignIns, admin).Computers
		if len(computers) != 2 || computers[0].Name != "bob-desktop" || computers[0].System != "Windows 11" || computers[0].LastUsedAt != nil || computers[0].Address != "" ||
			computers[1].Name != "bob-laptop" || computers[1].System != "Ubuntu 24.04" || computers[1].Address != "203.0.113.9" || computers[1].LastUsedAt == nil || time.Since(computers[1].SignedInAt) > time.Minute {
			t.Fatalf("computers: %+v", computers)
		}
		// Ending one is the revocation that exists already.
		browseOK(t, e, "POST", "/admin/api/people/bob/keys/"+computers[1].KeyID+"/revoke", admin, 200)
		if _, err := e.g.Access.Authenticate(laptop); err == nil {
			t.Fatal("the key of an ended computer works")
		}
		// An earlier version did not record the system.
		db := e.g.Access.SQLiteStore().DB()
		if _, err := db.Exec(`UPDATE audit_events SET summary = '' WHERE action = 'cli_login.collect'`); err != nil {
			t.Fatal(err)
		}
		if left := signInsOf(t, e, bobSignIns, admin).Computers; len(left) != 1 || left[0].Name != "bob-desktop" || left[0].System != "" {
			t.Fatalf("computers: %+v", left)
		}
		if _, err := db.Exec(`UPDATE api_keys SET expires_at = '2026-01-01T00:00:00.000000000Z'`); err != nil {
			t.Fatal(err)
		}
		if left := signInsOf(t, e, bobSignIns, admin).Computers; len(left) != 0 {
			t.Fatalf("an expired key is listed: %+v", left)
		}
	})
}

// Every way to sign in leaves a record, and none signs in without one.
func TestEveryWayToSignInIsRecorded(t *testing.T) {
	g, h, admin := localAccountFixture(t)
	db := g.Access.SQLiteStore().DB()
	methods := func(user string) string {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT COALESCE(group_concat(method, ' '), '') FROM (SELECT method FROM sign_ins WHERE user_id = ? ORDER BY created_ms, method)`, user).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	owner := g.Auth.SessionUser(httptestRequestWithCookie(admin))
	if got := methods(owner); got != "setup" {
		t.Fatalf("first setup: %q", got)
	}
	token := issueLink(t, h, admin, "/admin/api/invites", `{"email":"member@example.test","group":"test-members"}`)
	expectSetupStatus(t, redeemLink(h, "invite", token, setupPassword), 204)
	user, _, err := g.Access.SQLiteStore().LocalAccount(context.Background(), "member@example.test")
	if err != nil {
		t.Fatal(err)
	}
	login := func(want int) *httptest.ResponseRecorder {
		t.Helper()
		w := passwordRequest(h, "192.0.2.7:9", "", "member@example.test", setupPassword)
		expectSetupStatus(t, w, want)
		return w
	}
	cookie := login(204).Result().Cookies()[0]
	if got := methods(user); got != "invitation password" {
		t.Fatalf("invitation and password: %q", got)
	}
	// A new password ends both.
	expectSetupStatus(t, redeemLink(h, "reset", issueLink(t, h, admin, "/admin/api/people/"+url.PathEscape(user)+"/password-reset", "{}"), setupPassword), 204)
	expectSetupStatus(t, setupRequest(h, "GET", ownPage, "", "", cookie), 401)
	w := setupRequest(h, "GET", "/admin/api/people/"+url.PathEscape(user)+"/sign-ins", "", "", admin)
	var list listedSignIns
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Browsers) != 0 || len(list.Ended) != 2 {
		t.Fatalf("after a new password: %v %s", err, w.Body)
	}
	if _, err := db.Exec(`CREATE TRIGGER no_record BEFORE INSERT ON sign_ins BEGIN SELECT RAISE(ABORT, 'simulated failure'); END`); err != nil {
		t.Fatal(err)
	}
	if w := login(500); len(w.Result().Cookies()) != 0 {
		t.Fatal("a sign-in without a record got a cookie")
	}
}

func TestSingleSignOnIsRecorded(t *testing.T) {
	e := setup(t)
	t.Cleanup(func() { _ = e.g.Access.Close() })
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	e.g.Cfg.OIDC = &config.OIDC{UserClaim: "en_name", GroupsClaim: "groups", GroupMap: map[string]string{"employee": "eng"}}
	mgr, sign := groupLoginIDP(t, e.g.Cfg.PublicURL, "en_name")
	mgr.UseSessions(e.g.Access.SQLiteStore().Session)
	e.g.Auth = mgr
	h := e.requestHandler()
	callback := func() *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/auth/login", nil))
		loc, err := url.Parse(w.Header().Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		sign(loc.Query().Get("nonce"), []string{"employee"}, true)
		r := fromBrowser("GET", "/auth/callback?code=fake&state="+url.QueryEscape(loc.Query().Get("state")), "192.0.2.40", safariOnIPhone)
		r.AddCookie(w.Result().Cookies()[0])
		w = httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	session := func(w *httptest.ResponseRecorder) *http.Cookie {
		for _, c := range w.Result().Cookies() {
			if c.Name == "tollarch_session" && c.Value != "" {
				return c
			}
		}
		return nil
	}
	w := callback()
	if w.Code != 302 || session(w) == nil {
		t.Fatalf("callback = %d %s", w.Code, w.Body)
	}
	if list := signInsOf(t, e, ownSignIns, session(w)); list.Last == nil || list.Last.Method != "single_sign_on" || list.Browsers[0].System != "iPhone" {
		t.Fatalf("list: %+v", list)
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER no_record BEFORE INSERT ON sign_ins BEGIN SELECT RAISE(ABORT, 'simulated failure'); END`); err != nil {
		t.Fatal(err)
	}
	// The log says why, once, and for which request.
	reason := func(want string) {
		t.Helper()
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		w := callback()
		slog.SetDefault(old)
		if w.Code != 500 || session(w) != nil || strings.Contains(w.Body.String(), want) {
			t.Fatalf("without a record = %d %s", w.Code, w.Body)
		}
		request := `msg="record a sign-in" request_id=` + w.Header().Get("X-Tollarch-Request-Id") + " "
		if strings.Count(logs.String(), want) != 1 || strings.Count(logs.String(), request) != 1 {
			t.Fatalf("log of %q: %s", request, logs.String())
		}
	}
	reason("simulated failure")
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`ALTER TABLE session_versions RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	reason("no such table: session_versions")
}

// The ID is part of what is signed: a cookie cannot drop or change it.
func TestSessionIDIsSigned(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	cookie := signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
	payload, sig, _ := strings.Cut(cookie.Value, ".")
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	id := text[strings.LastIndexByte(text, '|')+1:]
	var stored int
	if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM sign_ins WHERE id = ?`, id).Scan(&stored); err != nil || stored != 0 || len(id) < 20 {
		t.Fatalf("the ID %q of the cookie is in the database: %v", id, err)
	}
	for _, forged := range []string{strings.TrimSuffix(text, "|"+id), text + "x", strings.TrimSuffix(text, id)} {
		c := *cookie
		c.Value = base64.RawURLEncoding.EncodeToString([]byte(forged)) + "." + sig
		browseOK(t, e, "GET", ownPage, &c, 401)
	}
	browseOK(t, e, "GET", ownPage, cookie, 200)
}

// Only the member's own calls belong beside their sign-ins. A service
// account is a separate caller, and an administrator's provider test is a probe.
func TestMemberLastPersonalRequest(t *testing.T) {
	e := useSessions(t, limitsFixture(t))
	admin := signInFrom(t, e, "alice", "10.0.0.2", chromeOnWindows)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	for i, row := range []meter.Row{
		{RequestID: "personal", User: "bob", Capability: "model:chat"},
		{RequestID: "service", User: "svc:nightly", Capability: "model:chat"},
		{RequestID: "probe", User: "bob", Capability: "channel:probe/east", Origin: meter.OriginTest},
	} {
		row.Time = at.Add(time.Duration(i) * time.Minute)
		row.Status = "ok"
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	var got signInAnswer
	if err := json.Unmarshal(browseOK(t, e, "GET", bobSignIns, admin, 200).Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.LastRequestAt == nil || !got.LastRequestAt.Equal(at) {
		t.Fatalf("last personal request = %v, want %v", got.LastRequestAt, at)
	}
}
