package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestOIDCSignInProvisionsAndSelfServiceKeys(t *testing.T) {
	cfg := &config.Config{
		Profile: "selfhost",
		Users:   map[string]config.User{"alice": {Groups: []string{"eng"}}},
		Groups:  map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	statePath := filepath.Join(t.TempDir(), "state.json")
	if err := g.Access.UseStore(statePath); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewUnstartedServer(nil)
	srv.Start()
	defer srv.Close()
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: srv.URL, InternalURL: srv.URL, DefaultGroups: []string{"eng"}})
	if err != nil {
		t.Fatal(err)
	}
	g.Auth = mgr
	cfg.PublicURL = srv.URL
	srv.Config.Handler = g.Handler()

	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	get := func(u string) (int, string) {
		resp, err := c.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	daveLink := regexp.MustCompile(`href="\?([^"]*user=dave[^"]*)"`)
	loginDave := func() (int, string) {
		t.Helper()
		code, page := get(srv.URL + "/auth/login")
		link := daveLink.FindStringSubmatch(page)
		if code != 200 || len(link) != 2 {
			t.Fatalf("picker: %d %s", code, page)
		}
		rawQuery := strings.ReplaceAll(link[1], "&amp;", "&")
		if !strings.Contains(rawQuery, "code_challenge_method=S256") || !strings.Contains(rawQuery, "nonce=") {
			t.Fatalf("OIDC authorize query missing PKCE S256 or nonce: %s", rawQuery)
		}
		return get(srv.URL + "/mock-idp/authorize?" + rawQuery)
	}

	// Tampered OIDC callback returns a redacted 401 without exposing internal details.
	badCode, badBody := get(srv.URL + "/auth/callback?state=tampered&code=invalid")
	if badCode != http.StatusUnauthorized || strings.Contains(badBody, "code exchange") || !strings.Contains(badBody, "Sign-in failed") {
		t.Fatalf("tampered callback: %d %s", badCode, badBody)
	}

	// A failed save must leave neither a provisioned user nor a session.
	if _, err := g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER fail_oidc_prov BEFORE INSERT ON principals BEGIN SELECT RAISE(ABORT, 'simulated storage failure'); END;`); err != nil {
		t.Fatal(err)
	}
	code, page := loginDave()
	if code != 500 || strings.Contains(page, statePath) {
		t.Fatalf("callback with broken storage: %d %s", code, page)
	}
	if _, err := g.Access.PrincipalFor("dave"); err == nil {
		t.Fatal("failed provisioning left the new user in memory")
	}
	if code, _ := get(srv.URL + "/portal/api/me"); code != 401 {
		t.Fatalf("failed provisioning signed in the user: %d", code)
	}
	if _, err := g.Access.SQLiteStore().DB().Exec(`DROP TRIGGER fail_oidc_prov;`); err != nil {
		t.Fatal(err)
	}
	code, page = loginDave()
	if code != 200 || !strings.Contains(page, "<title>Tollarch") {
		t.Fatalf("after callback: %d %.200s", code, page)
	}
	code, me := get(srv.URL + "/portal/api/me")
	if code != 200 || !strings.Contains(me, `"user": "dave"`) || !strings.Contains(me, `"eng"`) {
		t.Fatalf("me: %d %.300s", code, me)
	}
	if code, keys := get(srv.URL + "/portal/api/keys"); code != 200 || !strings.Contains(keys, `"keys": []`) {
		t.Fatalf("a member without keys should get an empty list: %d %s", code, keys)
	}
	// Create a key in the session, use it without the cookie, then revoke it.
	req, _ := http.NewRequest("POST", srv.URL+"/portal/api/keys", strings.NewReader(`{"name":"laptop"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil || resp.StatusCode != 201 {
		t.Fatalf("create key: %v %v", err, resp.StatusCode)
	}
	var created struct {
		Key  string `json:"key"`
		Meta struct {
			ID string `json:"id"`
		} `json:"meta"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&created)
	resp.Body.Close()
	try := func() int {
		r, _ := http.NewRequest("GET", srv.URL+"/v1/models", nil)
		r.Header.Set("Authorization", "Bearer "+created.Key)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	if got := try(); got != 200 {
		t.Fatalf("new key: %d", got)
	}
	req, _ = http.NewRequest("DELETE", srv.URL+"/portal/api/keys/"+created.Meta.ID, nil)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", srv.URL)
	if resp, _ := c.Do(req); resp.StatusCode != 204 {
		t.Fatalf("revoke: %d", resp.StatusCode)
	}
	if got := try(); got != 401 {
		t.Fatalf("revoked key still works: %d", got)
	}
}

func TestAuthInfoDemoKeys(t *testing.T) {
	mock, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		auth    *auth.Manager
		profile string
		demo    bool
	}{
		{name: "disabled"},
		{name: "oidc", auth: &auth.Manager{}, profile: "selfhost"},
		{name: "mock", auth: mock, demo: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := (&Gateway{Auth: tc.auth, Cfg: &config.Config{Profile: tc.profile}}).handleAuthInfo
			w := httptest.NewRecorder()
			h(w, httptest.NewRequest("GET", "/auth/info", nil))
			body := w.Body.String()
			if w.Code != 200 || strings.Contains(body, "demo_keys") != tc.demo ||
				strings.Contains(body, "pk-alice-demo") != tc.demo ||
				strings.Contains(body, `"session_keys": true`) != (tc.profile == "selfhost") {
				t.Fatalf("auth info: %d %s", w.Code, body)
			}
		})
	}
}

func TestAuthInfoFiltersUnusableDemoKeys(t *testing.T) {
	mock, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Profile:   "demo",
		PublicURL: "http://example.test",
		Users: map[string]config.User{
			"alice": {Name: "Alice Admin", Groups: []string{"admins"}},
			"bob":   {Name: "Bob Builder", Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
		},
		Keys: []config.Key{
			{Key: "pk-alice-demo", User: "alice", Name: "alice-demo"},
			{Key: "pk-bob-demo", User: "bob", Name: "bob-demo"},
			{Key: "pk-ghost-demo", User: "ghost", Name: "ghost-demo"},
		},
	}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(""); err != nil {
		t.Fatal(err)
	}
	g.Auth = mock

	w := httptest.NewRecorder()
	g.handleAuthInfo(w, httptest.NewRequest("GET", "/auth/info", nil))
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, "pk-alice-demo") || !strings.Contains(body, "pk-bob-demo") || strings.Contains(body, "pk-ghost-demo") {
		t.Fatalf("expected only usable demo keys in /auth/info, got: %d %s", w.Code, body)
	}
	if !strings.Contains(body, `"name": "Alice Admin"`) || !strings.Contains(body, `"admin": true`) {
		t.Fatalf("expected demo_accounts role metadata in /auth/info, got: %s", body)
	}
	if strings.Contains(body, "Dave Newhire") || strings.Contains(body, "Carol Design") {
		t.Fatalf("expected unprovisioned mock personas excluded when default_groups is empty, got: %s", body)
	}
	loginW := httptest.NewRecorder()
	g.handleLogin(loginW, httptest.NewRequest("GET", "/auth/login?user=alice", nil))
	if loginW.Code != http.StatusFound || !strings.Contains(loginW.Header().Get("Location"), "user=alice") {
		t.Fatalf("expected mock login redirect to carry user=alice, got %d %s", loginW.Code, loginW.Header().Get("Location"))
	}
}

func TestSelfhostKeysRequireOIDCSession(t *testing.T) {
	cfg := &config.Config{
		Profile:   "selfhost",
		PublicURL: "http://example.test",
		Users:     map[string]config.User{"alice": {}},
		Keys:      []config.Key{{Key: "configured-key", User: "alice"}},
	}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(""); err != nil {
		t.Fatal(err)
	}
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	g.Auth = mgr
	cookieWriter := httptest.NewRecorder()
	setSession(g, cookieWriter, "alice", time.Hour)
	cookie := cookieWriter.Result().Cookies()[0]
	h := g.Handler()
	request := func(method, path, header, value string, session bool) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(`{"name":"laptop"}`))
		r.Header.Set("Content-Type", "application/json")
		if header != "" {
			r.Header.Set(header, value)
		}
		if session {
			r.Header.Set("Origin", "http://example.test")
			r.AddCookie(cookie)
		}
		h.ServeHTTP(w, r)
		return w
	}
	const path = "/portal/api/keys"
	created := request("POST", path, "", "", true)
	if created.Code != 201 {
		t.Fatalf("key creation with session: %d %s", created.Code, created.Body.String())
	}
	var key struct {
		Key  string           `json:"key"`
		Meta access.StoredKey `json:"meta"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &key); err != nil || key.Key == "" || key.Meta.ID == "" {
		t.Fatal("create response missing key or ID")
	}
	for _, route := range []struct{ method, path string }{
		{"GET", path}, {"POST", path}, {"DELETE", path + "/" + key.Meta.ID},
		{"POST", previewPage},
	} {
		for _, credentials := range []struct {
			header, value string
			session       bool
			status        int
		}{
			{"", "", false, 401},
			{"Authorization", "Bearer configured-key", false, 403},
			{"Authorization", "Bearer " + key.Key, false, 403},
			{"Authorization", "Bearer " + key.Key, true, 403},
			{"Authorization", "bearer configured-key", true, 403},
			{"Authorization", "Bearer", true, 403},
			{"X-API-Key", "configured-key", true, 403},
		} {
			w := request(route.method, route.path, credentials.header, credentials.value, credentials.session)
			if w.Code != credentials.status {
				t.Errorf("%s: %s with session=%t returned %d, want %d",
					route.method, credentials.header, credentials.session, w.Code, credentials.status)
			}
		}
	}
	if w := request("GET", path, "", "", true); w.Code != 200 || !strings.Contains(w.Body.String(), key.Meta.ID) {
		t.Fatalf("list with session: %d %s", w.Code, w.Body.String())
	}
	if w := request("DELETE", path+"/"+key.Meta.ID, "", "", true); w.Code != 204 {
		t.Fatalf("revoke with session: %d %s", w.Code, w.Body.String())
	}
}

func TestSelfServiceKeyPersistence(t *testing.T) {
	cfg := &config.Config{
		Users: map[string]config.User{"alice": {}},
		Keys:  []config.Key{{Key: "configured-key", User: "alice"}},
	}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	statePath := filepath.Join(t.TempDir(), "state.json")
	useStore := func() {
		t.Helper()
		if err := g.Access.UseStore(statePath); err != nil {
			t.Fatal(err)
		}
	}
	useStore()
	h := g.Handler()
	request := func(method, path, key, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	checkStatus := func(w *httptest.ResponseRecorder, want int) {
		t.Helper()
		if w.Code != want {
			t.Fatalf("status = %d, want %d (%s)", w.Code, want, w.Body.String())
		}
	}

	w := request("GET", "/", "", "")
	checkStatus(w, 200)
	if strings.Contains(w.Body.String(), "pk-alice-demo") {
		t.Fatal("portal HTML includes demo keys")
	}
	const path = "/portal/api/keys"
	const key = "configured-key"
	w = request("POST", path, key, `{"name":"laptop"}`)
	checkStatus(w, 201)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("key disclosure Cache-Control = %q", got)
	}
	var created struct {
		Key  string           `json:"key"`
		Meta access.StoredKey `json:"meta"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Key == "" || created.Meta.ID == "" || created.Meta.Hash != "" {
		t.Fatal("create response must include the plaintext key and sanitized metadata")
	}
	_, _ = g.Access.SQLiteStore().DB().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	dbPath := filepath.Join(filepath.Dir(statePath), "tollarch.db")
	persisted, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(persisted), created.Key) {
		t.Fatal("sqlite database includes the plaintext key")
	}
	useStore()
	checkStatus(request("GET", "/portal/api/me", created.Key, ""), 200)

	// Blocking api_keys mutations forces key create/revoke to fail atomically.
	if _, err := g.Access.SQLiteStore().DB().Exec(`
		CREATE TRIGGER fail_key_ins BEFORE INSERT ON api_keys BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
		CREATE TRIGGER fail_key_upd BEFORE UPDATE OF revoked_at ON api_keys BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
	`); err != nil {
		t.Fatal(err)
	}
	w = request("POST", path, key, `{"name":"failed-create"}`)
	checkStatus(w, 500)
	if strings.Contains(w.Body.String(), "tla_") || strings.Contains(w.Body.String(), "pk-") || strings.Contains(w.Body.String(), statePath) {
		t.Fatal("failed creation returned a key or exposed the local state path")
	}
	checkStatus(request("DELETE", path+"/"+created.Meta.ID, key, ""), 500)
	checkStatus(request("GET", "/portal/api/me", created.Key, ""), 200)
	w = request("GET", path, key, "")
	checkStatus(w, 200)
	var listed struct {
		Keys []access.StoredKey `json:"keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Keys) != 1 || listed.Keys[0].ID != created.Meta.ID || listed.Keys[0].Name != "laptop" ||
		listed.Keys[0].Prefix != created.Meta.Prefix || listed.Keys[0].LastUse.IsZero() ||
		listed.Keys[0].Hash != "" || strings.Contains(w.Body.String(), created.Key) {
		t.Fatal("failed operations changed the key list or list response exposed secret material")
	}

	if _, err := g.Access.SQLiteStore().DB().Exec(`DROP TRIGGER fail_key_ins; DROP TRIGGER fail_key_upd;`); err != nil {
		t.Fatal(err)
	}
	checkStatus(request("DELETE", path+"/"+created.Meta.ID, key, ""), 204)
	checkStatus(request("GET", "/portal/api/me", created.Key, ""), 401)
	useStore()
	checkStatus(request("GET", "/portal/api/me", created.Key, ""), 401)
}

func TestOIDCUnknownUserWithoutDefaultGroupsIsRefused(t *testing.T) {
	cfg := &config.Config{Users: map[string]config.User{}, Groups: map[string]config.Group{}}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(""); err != nil {
		t.Fatal(err)
	}
	if allowed, err := g.Access.EnsureUser("mallory", "", "", nil); err != nil || allowed {
		t.Fatalf("unknown user without default groups must be refused: %t, %v", allowed, err)
	}
}

func TestAuthInfoEnabledMethods(t *testing.T) {
	for _, tc := range []struct {
		name, profile string
		manager       *auth.Manager
		local         bool
		want          []string
	}{
		{name: "gateway key", want: []string{"gateway_key"}},
		{name: "oidc and gateway key", manager: &auth.Manager{}, want: []string{"oidc", "gateway_key"}},
		{name: "selfhost oidc", profile: "selfhost", manager: &auth.Manager{}, want: []string{"oidc"}},
		{name: "selfhost without oidc", profile: "selfhost", want: []string{}},
		{name: "selfhost local password", profile: "selfhost", manager: &auth.Manager{}, local: true, want: []string{"password"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := &Gateway{Auth: tc.manager, Cfg: &config.Config{Profile: tc.profile}}
			if tc.local {
				g.setup = &setupState{}
			}
			w := httptest.NewRecorder()
			g.setupAuthInfo(w, httptest.NewRequest("GET", "/auth/info", nil))
			var result struct {
				Methods []string `json:"methods"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || w.Code != http.StatusOK || result.Methods == nil || !slices.Equal(result.Methods, tc.want) {
				t.Fatalf("status=%d methods=%v want %v: %v", w.Code, result.Methods, tc.want, err)
			}
		})
	}
}

func TestServedPullScriptReadsTollarchAPIKey(t *testing.T) {
	g := &Gateway{Cfg: &config.Config{PublicURL: "https://gateway.example.test"}}
	w := httptest.NewRecorder()
	g.handlePullScript(w, httptest.NewRequest("GET", "/v1/skills/pull.sh", nil))
	dir := t.TempDir()
	stub := filepath.Join(dir, "curl")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\"\nexit 79\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ current, legacy, want string }{
		{"new-fixture", "old-fixture", "new-fixture"}, {"", "old-fixture", "old-fixture"}, {"new-fixture", "", "new-fixture"},
	} {
		cmd := exec.Command("sh")
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "TOLLARCH_API_KEY="+tc.current, "TOLLARCH_KEY="+tc.legacy)
		cmd.Stdin = strings.NewReader(w.Body.String())
		output, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 79 || !strings.Contains(string(output), "Authorization: Bearer "+tc.want+"\n") {
			t.Fatalf("script did not pass the expected fixture to curl: %v, %s", err, output)
		}
	}
}
