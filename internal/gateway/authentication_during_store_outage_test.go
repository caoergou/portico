package gateway

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// checkKeysSurvive makes the store unreadable and readable again. Nobody is told
// that a good key or session has ended, and nothing reaches a provider meanwhile.
func checkKeysSurvive(t *testing.T, e *env, away func(t *testing.T), back func(t *testing.T)) {
	t.Helper()
	e.g.Auth.UseSessions(e.g.Access.SQLiteStore().Session)
	_, sent := addPoolDeployment(t, e, "a", chatAPI, 0, poolReply(chatAPI))
	stored, _, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	revoked, meta, err := e.g.Access.CreateKey("bob", "old")
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := e.g.Access.RevokeKey("bob", meta.ID); !ok || err != nil {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	unknown, _, err := access.GeneratePersonalKey()
	if err != nil {
		t.Fatal(err)
	}
	signedIn := signInFrom(t, e, "bob", "192.0.2.40", chromeOnWindows)
	console := func(method, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.Header.Set("Origin", e.g.Cfg.PublicURL)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(signedIn)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		return w
	}
	readable := func(when string) {
		t.Helper()
		before := sent.Load()
		for _, key := range []string{"kb", stored} {
			if w := actionableRequest(e.requestHandler(), retryFormats[0].path, key, "en", retryFormats[0].body); w.Code != 200 {
				t.Fatalf("%s: %d %s", when, w.Code, w.Body)
			}
		}
		if sent.Load() != before+2 {
			t.Fatalf("%s: %d requests sent", when, sent.Load()-before)
		}
		for _, f := range retryFormats {
			for name, key := range map[string]string{"revoked": revoked, "unknown": unknown} {
				w := actionableRequest(e.requestHandler(), f.path, key, "en", f.body)
				if w.Code != 401 {
					t.Fatalf("%s, %s key, %s: %d %s", when, name, f.api, w.Code, w.Body)
				}
				checkRetryHeaders(t, w, "false", "")
			}
		}
		if w := console("GET", "/portal/api/me"); w.Code != 200 {
			t.Fatalf("%s: session %d %s", when, w.Code, w.Body)
		}
	}
	readable("before")

	away(t)
	before := sent.Load()
	for _, f := range retryFormats {
		for name, key := range map[string]string{"configured": "kb", "stored": stored, "revoked": revoked, "unknown": unknown} {
			t.Run(string(f.api)+"/"+name, func(t *testing.T) {
				w := actionableRequest(e.requestHandler(), f.path, key, "en", f.body)
				unreadableAnswer(t, w)
				checkRetryHeaders(t, w, "true", "")
			})
		}
	}
	for _, path := range []string{"/v1/models", "/v1/me/limits"} {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Authorization", "Bearer "+stored)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		unreadableAnswer(t, w)
	}
	for _, c := range [][2]string{
		{"GET", "/portal/api/me"}, {"GET", "/portal/api/me/limits"}, {"POST", "/portal/api/session/sign-out-others"},
		{"POST", "/portal/api/connect-codes"},
	} {
		w := console(c[0], c[1])
		unreadableAnswer(t, w)
		if len(w.Result().Cookies()) != 0 {
			t.Errorf("%s changed the session: %v", c[1], w.Result().Cookies())
		}
	}
	for name, key := range map[string]string{"personal": stored, "unknown": unknown} {
		r := httptest.NewRequest("GET", "/admin/api/service-accounts", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		if w.Code != 503 {
			t.Errorf("service accounts with the %s key: HTTP %d %s", name, w.Code, w.Body)
		}
	}
	if sent.Load() != before {
		t.Errorf("%d requests sent without a checked key", sent.Load()-before)
	}
	checkSignOut(t, e, signedIn, 503)
	back(t)
	readable("after")
}

// checkSignOut signs a browser out. Whatever the store does, the browser does not
// keep the session, unless the request came from another site.
func checkSignOut(t *testing.T, e *env, session *http.Cookie, want int) {
	t.Helper()
	for origin, status := range map[string]int{e.g.Cfg.PublicURL: want, "https://other.example": 403} {
		r := httptest.NewRequest("POST", "/auth/logout", strings.NewReader("{}"))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(session)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		cookies := w.Result().Cookies()
		if w.Code != status || status == 503 && !strings.Contains(w.Body.String(), `"session_not_ended"`) {
			t.Errorf("sign-out from %s: HTTP %d, want %d: %s", origin, w.Code, status, w.Body)
		}
		if removed := len(cookies) == 1 && cookies[0].Name == session.Name && cookies[0].MaxAge < 0; removed != (status != 403) {
			t.Errorf("sign-out from %s: cookies %v", origin, cookies)
		}
	}
}

// Ending the session is more than removing the cookie. Each step can fail.
func TestSignOutWhenConnectCodesCannotBeRevoked(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	attachTempSQLiteStore(t, e, true)
	signedIn := httptest.NewRecorder()
	setSession(e.g, signedIn, "bob", time.Hour)
	session := signedIn.Result().Cookies()[0]
	checkSignOut(t, e, session, 204)
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`ALTER TABLE connect_codes RENAME TO away`); err != nil {
		t.Fatal(err)
	}
	checkSignOut(t, e, session, 503)
}

// unreadableAnswer also checks that the answer keeps details of the database to itself.
func unreadableAnswer(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	body := strings.ToLower(w.Body.String())
	if w.Code != 503 || !strings.Contains(body, `"ledger_unavailable"`) {
		t.Errorf("HTTP %d, want 503 ledger_unavailable: %s", w.Code, w.Body)
	}
	for _, detail := range []string{"principals", "api_keys", "sql", "relation", "connect:", "database"} {
		if strings.Contains(body, detail) {
			t.Errorf("the answer names %q: %s", detail, w.Body)
		}
	}
}

func TestUnreadableStoreDoesNotEndKeysOrSessions(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	rename := func(from, to string) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			for _, table := range []string{"principals", "api_keys"} {
				if _, err := e.g.Access.SQLiteStore().DB().Exec("ALTER TABLE " + from + table + " RENAME TO " + to + table); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	attachTempSQLiteStore(t, e, true)
	checkKeysSurvive(t, e, rename("", "away_"), rename("away_", ""))
}

// The whole server refuses connections, as during a failover.
func TestPostgresAwayDoesNotEndKeysOrSessions(t *testing.T) {
	dsn := postgresTestDSN(t)
	e := postgresFixture(t, dsn)
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := strings.TrimPrefix(u.Path, "/")
	admin, err := sql.Open("pgx", os.Getenv("TOLLARCH_TEST_POSTGRES_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	run := func(statements ...string) func(*testing.T) {
		return func(t *testing.T) {
			t.Helper()
			for _, s := range statements {
				if _, err := admin.ExecContext(context.Background(), s); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	checkKeysSurvive(t, e,
		run("ALTER DATABASE "+name+" WITH ALLOW_CONNECTIONS false", "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = '"+name+"'"),
		run("ALTER DATABASE "+name+" WITH ALLOW_CONNECTIONS true"))
}

func TestPasswordSignInTellsAnUnreadableStoreFromAWrongPassword(t *testing.T) {
	g, h, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 200)
	signIn := func(password string) *httptest.ResponseRecorder {
		return passwordRequest(h, "192.0.2.9:1", "", "admin@example.test", password)
	}
	expectSetupStatus(t, signIn("not the password"), 401)
	db := g.Access.SQLiteStore().DB()
	for _, table := range []string{"local_accounts", "principals"} {
		if _, err := db.Exec("ALTER TABLE " + table + " RENAME TO away"); err != nil {
			t.Fatal(err)
		}
		// More than the number of wrong passwords that make a person wait.
		for range 6 {
			unreadableAnswer(t, signIn(setupPassword))
		}
		if _, err := db.Exec("ALTER TABLE away RENAME TO " + table); err != nil {
			t.Fatal(err)
		}
	}
	expectSetupStatus(t, signIn(setupPassword), 204)
}

// The store goes away after the first check, while a provider is answering.
func TestStoreLostBetweenAttemptsStopsTheRequest(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	attachTempSQLiteStore(t, e, true)
	_, first := addPoolDeployment(t, e, "a", chatAPI, 1, func(w http.ResponseWriter, _ *http.Request) {
		if _, err := e.g.Access.SQLiteStore().DB().Exec("ALTER TABLE principals RENAME TO away"); err != nil {
			t.Error(err)
		}
		answer(429, `{"error":{"message":"busy"}}`)(w, nil)
	})
	_, second := addPoolDeployment(t, e, "b", chatAPI, 0, poolReply(chatAPI))
	w := actionableRequest(e.g.Handler(), retryFormats[0].path, "kb", "en", retryFormats[0].body)
	if first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("%d and %d requests sent, want only the first", first.Load(), second.Load())
	}
	if w.Code == 401 || w.Code == 403 {
		t.Fatalf("HTTP %d blames the key: %s", w.Code, w.Body)
	}
	checkRetryHeaders(t, w, "true", "")
}

func TestManagementAPITellsAnUnreadableStoreFromAnInvalidToken(t *testing.T) {
	f := newSvcFixture(t)
	_, token, err := f.g.Access.CreateIntegrationToken(context.Background(), access.CreateIntegrationTokenInput{
		Name: "erp", Scopes: []string{"usage:read"}, Principals: []string{"*"}}, access.AuditEvent{Actor: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := access.GeneratePersonalKey()
	if err != nil {
		t.Fatal(err)
	}
	f.req(http.MethodGet, "/api/v1/usage", "", token, nil, http.StatusOK)
	f.req(http.MethodGet, "/api/v1/usage", "", key, nil, http.StatusUnauthorized)
	db := f.g.Access.SQLiteStore().DB()
	for _, table := range []string{"integration_tokens", "api_keys"} {
		if _, err := db.Exec("ALTER TABLE " + table + " RENAME TO away_" + table); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/api/v1/usage", "/api/v1/integration-tokens"} {
		for _, credential := range []string{token, key} {
			if w := f.req(http.MethodGet, path, "", credential, nil, http.StatusServiceUnavailable); !strings.Contains(w.Body.String(), `"store_unavailable"`) {
				t.Errorf("%s: %s", path, w.Body)
			}
		}
	}
}
