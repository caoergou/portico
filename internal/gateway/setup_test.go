package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	setupfiles "github.com/caoergou/tollarch/internal/setup"
)

const setupOrigin = "http://localhost:8080"
const setupPassword = "fixture-password"

func setupFixture(t *testing.T) (*Gateway, http.Handler, string, string) {
	t.Helper()
	dir := t.TempDir()
	ledger := meter.New()
	t.Cleanup(func() { ledger.Close() })
	g := New(&config.Config{Profile: "selfhost", PublicURL: setupOrigin, Users: map[string]config.User{"member": {}}, Keys: []config.Key{{User: "member", Key: "fixture-key"}}}, nil, ledger, nil)
	if err := g.Access.UseStore(filepath.Join(dir, "data", "state.json")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Access.Close() })
	keys := filepath.Join(dir, "keys")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := g.PrepareSetup(ctx, keys, strings.Repeat("s", 32), "fixture-backup"); err != nil {
		t.Fatal(err)
	}
	return g, g.Handler(), dir, g.setup.token
}

func setupRequest(h http.Handler, method, path, origin, body string, cookie *http.Cookie) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, setupOrigin+path, strings.NewReader(body))
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func setupSubmit(h http.Handler, token, origin string) *httptest.ResponseRecorder {
	return setupSubmitFrom(h, token, origin, "")
}

func setupSubmitFrom(h http.Handler, token, origin, source string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"token": token, "email": "admin@example.test", "password": setupPassword, "publicURL": setupOrigin})
	return setupRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if source != "" {
			r.RemoteAddr = source
		}
		r.Header.Set("X-Forwarded-For", "198.51.100.7")
		h.ServeHTTP(w, r)
	}), "POST", "/setup", origin, string(body), nil)
}

func expectSetupStatus(t *testing.T, w *httptest.ResponseRecorder, want int) {
	t.Helper()
	if w.Code != want {
		t.Fatalf("status = %d, want %d", w.Code, want)
	}
}

func TestSetupGate(t *testing.T) {
	_, h, _, _ := setupFixture(t)
	for _, path := range []string{"/admin/api/people", "/portal/api/me", "/v1/models", "/mcp"} {
		w := setupRequest(h, "GET", path, "", "", nil)
		expectSetupStatus(t, w, 503)
		if !strings.Contains(w.Body.String(), "setup_required") || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("missing setup diagnostic at %s", path)
		}
	}
	for _, path := range []string{"/healthz", "/readyz", "/setup"} {
		expectSetupStatus(t, setupRequest(h, "GET", path, "", "", nil), 200)
	}
	w := setupRequest(h, "GET", "/portal/", "", "", nil)
	expectSetupStatus(t, w, 303)
	if w.Header().Get("Location") != "/setup" {
		t.Fatal("missing redirect to setup")
	}
}

func TestSetupPageLockedOrigin(t *testing.T) {
	g, h, _, token := setupFixture(t)
	const meta = `<meta name="tollarch-public-url" content="`
	check := func(want string) {
		t.Helper()
		w := setupRequest(h, "GET", "/setup", "", "", nil)
		expectSetupStatus(t, w, http.StatusOK)
		if !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") || w.Header().Get("Cache-Control") != "no-store" ||
			w.Header().Get("X-Tollarch-Request-Id") == "" || w.Header().Get("Set-Cookie") != "" {
			t.Fatal("invalid setup page headers")
		}
		body := w.Body.String()
		if strings.Contains(body, token) || strings.Contains(body, "private-marker") {
			t.Fatal("setup must not include secrets or invalid configuration")
		}
		if want == "" && strings.Contains(body, meta) || want != "" && strings.Count(body, want) != 1 {
			t.Fatalf("wrong public URL metadata, want %q", want)
		}
	}
	check("")
	g.setup.configuredURL = "https://PUBLIC.example.test:443/"
	check(meta + `https://public.example.test">`)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusForbidden)
	expectSetupStatus(t, setupSubmit(h, token, "https://public.example.test"), http.StatusForbidden)
	for _, invalid := range []string{"https://user:private-marker@example.test", "https://example.test/private-marker", "https://example.test/?private-marker", "http://example.test"} {
		g.setup.configuredURL = invalid
		check(meta + `">`)
		expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusForbidden)
	}
	g.setup.configuredURL = setupOrigin
	check(meta + setupOrigin + `">`)
	expectSetupStatus(t, setupRequest(h, "GET", "/auth/info", "", "", nil), http.StatusServiceUnavailable)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusOK)
	closed := setupRequest(h, "GET", "/setup", "", "", nil)
	expectSetupStatus(t, closed, http.StatusOK)
	if !strings.Contains(closed.Body.String(), `<meta name="tollarch-setup-closed" content="1">`) ||
		strings.Contains(closed.Body.String(), token) || strings.Contains(closed.Body.String(), "private-marker") {
		t.Fatal("completed GET /setup must render closed notice without leaking setup secrets")
	}
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusNotFound)
}

func TestSetupTokenWhitespace(t *testing.T) {
	_, h, _, token := setupFixture(t)
	pasted := " \t" + token + "\r\n "
	short, _ := json.Marshal(map[string]string{"token": pasted, "email": "admin@example.test", "password": "short", "publicURL": setupOrigin})
	expectSetupStatus(t, setupRequest(h, "POST", "/setup", setupOrigin, string(short), nil), http.StatusBadRequest)
	w := setupSubmit(h, token[:1]+" "+token[1:], setupOrigin)
	expectSetupStatus(t, w, http.StatusForbidden)
	if !strings.Contains(w.Body.String(), "invalid_token") {
		t.Fatal("whitespace inside a setup code must invalidate it")
	}
	expectSetupStatus(t, setupSubmit(h, pasted, setupOrigin), http.StatusTooManyRequests)
	expectSetupStatus(t, setupSubmitFrom(h, pasted, setupOrigin, "192.0.2.88:5000"), http.StatusOK)
}

// Vite includes registered locales in its JS chunks. Include the stylesheet
// too so setup works under the restrictive pre-installation gate.
func registeredSetupAssets(t *testing.T) []string {
	t.Helper()
	var paths []string
	for _, pattern := range []string{"webui/dist/assets/*.js", "webui/dist/assets/*.css"} {
		names, err := fs.Glob(webui, pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			paths = append(paths, strings.TrimPrefix(name, "webui/dist"))
		}
	}
	if _, err := webui.ReadFile("webui/dist/index.html"); err == nil && len(paths) < 3 {
		t.Fatalf("expected scripts and CSS in web build, got %v", paths)
	}
	slices.Sort(paths)
	return paths
}

func TestSetupLocaleScriptsMatchTheRegistry(t *testing.T) {
	got := make([]string, 0)
	for path := range setupAssets(webui) {
		got = append(got, path)
	}
	slices.Sort(got)
	want := append(registeredSetupAssets(t), "/favicon.png", "/tollarch-light.svg", "/tollarch-dark.svg")
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("public assets = %q, want %q", got, want)
	}
}

func TestSetupGateServesAnAddedLocaleBeforeSetup(t *testing.T) {
	g, _, _, _ := setupFixture(t)
	g.setup.assets = setupAssets(fstest.MapFS{
		"webui/dist/assets/index-abc.js":    {},
		"webui/dist/assets/en-abc.js":       {},
		"webui/dist/assets/ja-abc.js":       {},
		"webui/dist/assets/theme-abc.css":   {},
		"webui/dist/assets/.draft.js":       {},
		"webui/dist/assets/notes.txt":       {},
		"webui/dist/assets/nested/extra.js": {},
	})
	served := ""
	gate := g.setupGate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { served = r.URL.Path }))
	for path, want := range map[string]bool{
		"/assets/ja-abc.js": true, "/assets/en-abc.js": true, "/assets/zh-CN.js": false,
		"/assets/theme-abc.css": true, "/assets/.draft.js": false, "/assets/notes.txt": false, "/assets/nested/extra.js": false, "/assets/": false,
	} {
		served = ""
		w := httptest.NewRecorder()
		gate.ServeHTTP(w, httptest.NewRequest(http.MethodGet, setupOrigin+path, nil))
		if (served == path) != want {
			t.Errorf("%s reached the file server = %v, want %v (status %d)", path, served == path, want, w.Code)
		}
	}
}

func TestSetupLocaleScriptsAreExplicitlyPublic(t *testing.T) {
	_, h, _, token := setupFixture(t)
	paths := registeredSetupAssets(t)
	checkScripts := func(t *testing.T) {
		t.Helper()
		for _, path := range paths {
			t.Run(path, func(t *testing.T) {
				want, err := webui.ReadFile("webui/dist" + path)
				if err != nil {
					t.Fatal(err)
				}
				w := setupRequest(h, http.MethodGet, path, "", "", nil)
				expectSetupStatus(t, w, http.StatusOK)
				media := "javascript"
				if strings.HasSuffix(path, ".css") {
					media = "text/css"
				}
				if !bytes.Equal(w.Body.Bytes(), want) || !strings.Contains(w.Header().Get("Content-Type"), media) {
					t.Fatalf("expected the bundled file with a %s media type", media)
				}
				head := setupRequest(h, http.MethodHead, path, "", "", nil)
				expectSetupStatus(t, head, http.StatusOK)
				if head.Body.Len() != 0 {
					t.Fatal("HEAD returned a body")
				}
			})
		}
	}
	t.Run("before setup", func(t *testing.T) {
		checkScripts(t)
		for _, test := range []struct{ method, path string }{
			{http.MethodGet, "/assets/"},
			{http.MethodGet, "/assets/unknown.js"},
			{http.MethodHead, "/assets/unknown.js"},
			{http.MethodGet, "/assets/bundle.js.map"},
			{http.MethodPost, "/favicon.png"},
			{http.MethodGet, "/i18n/registry.js"},
			{http.MethodGet, "/i18n/"},
			{http.MethodGet, "/i18n/unregistered.js"},
			{http.MethodHead, "/i18n/unregistered.js"},
			{http.MethodGet, "/i18n/registry.js.map"},
			{http.MethodGet, "/index.html"},
			{http.MethodGet, "/connections.js"},
			{http.MethodGet, "/invite/accept"},
			{http.MethodPost, "/i18n/registry.js"},
		} {
			t.Run(test.method+" "+test.path, func(t *testing.T) {
				w := setupRequest(h, test.method, test.path, "", "", nil)
				expectSetupStatus(t, w, http.StatusSeeOther)
				if w.Header().Get("Location") != "/setup" {
					t.Fatal("expected redirect to setup")
				}
			})
		}
		expectSetupStatus(t, setupRequest(h, http.MethodGet, "/admin/api/people", "", "", nil), http.StatusServiceUnavailable)
	})
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusOK)
	t.Run("anonymous after setup", func(t *testing.T) {
		checkScripts(t)
		expectSetupStatus(t, setupRequest(h, http.MethodGet, "/admin/api/people", "", "", nil), http.StatusUnauthorized)
	})
}

func TestAccountPagesLocaleScriptCSP(t *testing.T) {
	_, h, _, token := setupFixture(t)
	csp := regexp.MustCompile(`^default-src 'none'; img-src 'self' data:; style-src 'self'; script-src 'self' 'nonce-([A-Za-z0-9]{26,})'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'$`)
	seen := map[string]bool{}
	check := func(path string) {
		t.Helper()
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := setupRequest(h, method, path, "", "", nil)
			expectSetupStatus(t, w, http.StatusOK)
			policies := w.Header().Values("Content-Security-Policy")
			if len(policies) != 1 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("%s %s invalid headers %v", method, path, w.Header())
			}
			match := csp.FindStringSubmatch(policies[0])
			if match == nil || seen[match[1]] {
				t.Fatalf("%s invalid or repeated CSP: %q", path, policies)
			}
			seen[match[1]] = true
			if method == http.MethodHead {
				if w.Body.Len() != 0 {
					t.Fatal("HEAD returned a body")
				}
				continue
			}
			entry, err := webui.ReadFile("webui/dist/index.html")
			if err != nil {
				if !strings.Contains(w.Body.String(), "make web") {
					t.Fatalf("%s missing build instructions", path)
				}
				continue
			}
			body := strings.Replace(w.Body.String(), `<script nonce="`+match[1]+`">`, "<script>", 1)
			if body != string(entry) || strings.Contains(w.Body.String(), "<script>") || !strings.Contains(body, `type="module"`) || strings.Contains(body, "/i18n/") {
				t.Fatalf("%s must load the native boot script and bundled locale registry under CSP", path)
			}
		}
	}
	check("/setup")
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusOK)
	check("/invite/accept")
	check("/invite/reset")
}

func TestSetupToken(t *testing.T) {
	g, h, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(h, token, "https://other.example.test"), 403)
	expectSetupStatus(t, setupSubmit(h, "wrong", setupOrigin), 403)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 429)
	var wg sync.WaitGroup
	responses := make(chan int, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); responses <- setupSubmitFrom(h, token, setupOrigin, "192.0.2.88:5000").Code }()
	}
	wg.Wait()
	close(responses)
	codes := map[int]int{}
	for status := range responses {
		codes[status]++
	}
	if codes[200] != 1 || codes[404] != 1 {
		t.Fatalf("concurrent status counts: %v", codes)
	}
	closed := setupRequest(h, "GET", "/setup", "", "", nil)
	expectSetupStatus(t, closed, 200)
	if !strings.Contains(closed.Body.String(), `<meta name="tollarch-setup-closed" content="1">`) ||
		closed.Header().Get("Cache-Control") != "no-store" || closed.Header().Get("Referrer-Policy") != "no-referrer" {
		t.Fatal("completed GET /setup must include closed meta and strict headers")
	}
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 404)
	for _, p := range []string{"/setup.html", "/auth/login", "/auth/callback"} {
		result := setupRequest(h, "GET", p, "", "", nil)
		expectSetupStatus(t, result, 404)
		if result.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("missing request ID on %s", p)
		}
	}
	rows, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "installation.complete"})
	if err != nil || len(rows) != 1 || rows[0].RequestID == "" {
		t.Fatal("setup must leave one correlated audit record")
	}
}

func TestSetupTokenNotPersisted(t *testing.T) {
	var log bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(prev)
	g, h, dir, token := setupFixture(t)
	path := filepath.Join(dir, "keys", "setup-token")
	b, err := os.ReadFile(path)
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || info.Mode().Perm() != 0600 || strings.TrimSpace(string(b)) != token {
		t.Fatal("invalid setup token file")
	}
	g.setup.expires = time.Now().Add(-time.Second)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 410)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("expired token file still exists")
	}
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 410)
	_, h, dir, token = setupFixture(t)
	path = filepath.Join(dir, "keys", "setup-token")
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 200)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("setup token file still exists")
	}
	if value, err := setupfiles.ReadToken(filepath.Dir(path), time.Now()); value != "" || err == nil || !strings.HasPrefix(err.Error(), "setup is complete") {
		t.Fatal("the setup command must report completed setup")
	}
	if strings.Contains(log.String(), token) || !strings.Contains(log.String(), "tollarch-server setup-token") {
		t.Fatal("unexpected setup log contents")
	}
	entries, err := os.ReadDir(filepath.Join(dir, "data"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, "data", entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(token)) || bytes.Contains(b, []byte(setupPassword)) {
			t.Fatalf("plaintext in %s", entry.Name())
		}
	}
}

func TestSetupINV10AfterSetup(t *testing.T) {
	g, h, _, token := setupFixture(t)
	w := setupSubmit(h, token, setupOrigin)
	expectSetupStatus(t, w, 200)
	cookie := w.Result().Cookies()[0]
	expectSetupStatus(t, setupRequest(h, "GET", "/admin/api/people", "", "", cookie), 200)
	expectSetupStatus(t, setupRequest(h, "GET", "/admin/api/people", "", "", nil), 401)
	member := httptest.NewRecorder()
	setSession(g, member, "member", time.Hour)
	expectSetupStatus(t, setupRequest(h, "GET", "/admin/api/people", "", "", member.Result().Cookies()[0]), 403)
	req := httptest.NewRequest("GET", setupOrigin+"/admin/api/people", nil)
	req.Header.Set("Authorization", "Bearer fixture-key")
	denied := httptest.NewRecorder()
	h.ServeHTTP(denied, req)
	expectSetupStatus(t, denied, 403)
	expectSetupStatus(t, setupRequest(h, "POST", "/setup/backup", setupOrigin, "{}", nil), 404)
	// "There is no backup" would be wrong while nobody can say who asks.
	for _, rename := range []string{"principals RENAME TO away", "away RENAME TO principals"} {
		if _, err := g.Access.SQLiteStore().DB().Exec("ALTER TABLE " + rename); err != nil {
			t.Fatal(err)
		}
		if strings.HasSuffix(rename, "away") {
			expectSetupStatus(t, setupRequest(h, "POST", "/setup/backup", setupOrigin, "{}", cookie), 503)
		}
	}
	backup := setupRequest(h, "POST", "/setup/backup", setupOrigin, "{}", cookie)
	expectSetupStatus(t, backup, 200)
	if backup.Header().Get("Cache-Control") != "no-store" || strings.TrimSpace(backup.Body.String()) != "fixture-backup" {
		t.Fatal("missing protected backup")
	}
	expectSetupStatus(t, setupRequest(h, "POST", "/setup/backup", setupOrigin, "{}", cookie), 404)
}

func TestSetupPasswordHash(t *testing.T) {
	g, h, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 200)
	_, hash, err := g.Access.SQLiteStore().LocalAccount(context.Background(), "admin@example.test")
	if err != nil || !strings.HasPrefix(hash, "$argon2id$v=19$m=19456,t=2,p=1$") || !auth.VerifyPassword(setupPassword, hash) {
		t.Fatal("incorrect stored password hash")
	}
	login := func(password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"email": "admin@example.test", "password": password})
		return setupRequest(h, "POST", "/auth/password/login", setupOrigin, string(body), nil)
	}
	expectSetupStatus(t, login(setupPassword), 204)
	for range 5 {
		expectSetupStatus(t, login("incorrect"), 401)
	}
	expectSetupStatus(t, login(setupPassword), 429)
}

func TestSetupPasswordBackoffBySource(t *testing.T) {
	g, h, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(h, token, setupOrigin), 200)
	login := func(source, password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"email": "admin@example.test", "password": password})
		return setupRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = source
			r.Header.Set("X-Forwarded-For", "192.0.2.250")
			h.ServeHTTP(w, r)
		}), "POST", "/auth/password/login", setupOrigin, string(body), nil)
	}
	for range 8 {
		expectSetupStatus(t, login("192.0.2.1:1010", setupPassword), 204)
	}
	for range 5 {
		expectSetupStatus(t, login("192.0.2.2:1010", "bad"), 401)
	}
	expectSetupStatus(t, login("192.0.2.2:2020", setupPassword), 429)
	expectSetupStatus(t, login("192.0.2.1:2020", setupPassword), 204)
	if len(g.setup.login.failures) != 1 {
		t.Fatal("successful logins should not create failure records")
	}
}

func TestSetupRateLimitRetryAfter(t *testing.T) {
	t.Run("per-source cooldown reports remaining seconds and clears after Retry-After", func(t *testing.T) {
		g, h, _, token := setupFixture(t)
		now := time.Now()
		g.SetRouterClock(func() time.Time { return now })

		expectSetupStatus(t, setupSubmit(h, "wrong", setupOrigin), http.StatusForbidden)
		limited := setupSubmit(h, token, setupOrigin)
		expectSetupStatus(t, limited, http.StatusTooManyRequests)
		raw := limited.Header().Get("Retry-After")
		secs, err := strconv.Atoi(raw)
		if err != nil || secs <= 0 || time.Duration(secs)*time.Second > 2*time.Second {
			t.Fatalf("Retry-After = %q, want positive integer seconds <= 2", raw)
		}
		if !strings.Contains(limited.Body.String(), "try_later") || !strings.Contains(limited.Body.String(), raw) {
			t.Fatalf("429 body = %s, want try_later mentioning %s seconds", limited.Body.String(), raw)
		}

		// Halfway through the cooldown, Retry-After rounds up the remaining wait to 1s.
		now = now.Add(1500 * time.Millisecond)
		mid := setupSubmit(h, token, setupOrigin)
		expectSetupStatus(t, mid, http.StatusTooManyRequests)
		if got := mid.Header().Get("Retry-After"); got != "1" {
			t.Fatalf("mid-window Retry-After = %q, want %q", got, "1")
		}

		// After the reported Retry-After elapses, the correct attempt succeeds.
		now = now.Add(time.Second)
		expectSetupStatus(t, setupSubmit(h, token, setupOrigin), http.StatusOK)
	})

	t.Run("full attempts table still sends positive Retry-After within window", func(t *testing.T) {
		g, h, _, token := setupFixture(t)
		now := time.Now()
		g.SetRouterClock(func() time.Time { return now })
		g.setup.mu.Lock()
		for i := range 4096 {
			g.setup.attempts["peer-"+strconv.Itoa(i)] = now.Add(2 * time.Second)
		}
		g.setup.mu.Unlock()

		limited := setupSubmitFrom(h, "wrong", setupOrigin, "192.0.2.99:5000")
		expectSetupStatus(t, limited, http.StatusTooManyRequests)
		raw := limited.Header().Get("Retry-After")
		secs, err := strconv.Atoi(raw)
		if err != nil || secs <= 0 || time.Duration(secs)*time.Second > 2*time.Second {
			t.Fatalf("full-table Retry-After = %q, want positive integer seconds <= 2", raw)
		}

		now = now.Add(time.Duration(secs) * time.Second)
		expectSetupStatus(t, setupSubmitFrom(h, token, setupOrigin, "192.0.2.99:5000"), http.StatusOK)
	})
}
