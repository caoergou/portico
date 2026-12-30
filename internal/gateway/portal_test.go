package gateway

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

const testShell = "<!doctype html><title>shell</title><div id=root></div>"

func portalGet(h http.Handler, method, path string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
	return w
}

func portalRequest(h http.Handler, method, path string, ifNoneMatch ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	for _, value := range ifNoneMatch {
		req.Header.Add("If-None-Match", value)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func expectedStrongETag(data []byte) string {
	sum := sha256.Sum256(data)
	return fmt.Sprintf("\"%x\"", sum[:16])
}

func assertPortalSecurityHeaders(t *testing.T, label string, h http.Header) {
	t.Helper()
	if h.Get("Content-Security-Policy") != "frame-ancestors 'self'" ||
		h.Get("X-Frame-Options") != "SAMEORIGIN" ||
		h.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("%s missing expected security headers: %v", label, h)
	}
}

type unreadableArtworkFS struct {
	base fs.FS
	fail string
}

func (f unreadableArtworkFS) Open(name string) (fs.File, error) {
	if name == f.fail {
		return nil, errors.New("simulated read error")
	}
	return f.base.Open(name)
}

func (f unreadableArtworkFS) Stat(name string) (fs.FileInfo, error) {
	return fs.Stat(f.base, name)
}

func TestPortalServesShellLegacyAndAssets(t *testing.T) {
	h := newPortalHandler(fstest.MapFS{
		"index.html":           {Data: []byte(testShell)},
		"assets/index-abc.js":  {Data: []byte("console.log(1)")},
		"assets/vendors-x.css": {Data: []byte("body{}")},
	})
	for _, p := range []string{
		"/", "/index.html", "/overview", "/status", "/models", "/models/gpt-4.1", "/models/tollarch/coding",
		"/connect", "/connect/tools", "/connect/tools/",
		"/keys", "/api-reference", "/account", "/vendors", "/vendors/new", "/vendors/conn-1", "/people", "/people/bob", "/people/bob%40example.com", "/people/team%2Fbob", "/settings", "/changes", "/traces?id=a%2Fb", "/usage", "/plugins", "/signin",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := portalGet(h, method, p)
			if w.Code != http.StatusOK || method == http.MethodGet && w.Body.String() != testShell || method == http.MethodHead && w.Body.Len() != 0 {
				t.Fatalf("%s %s = %d %q, want the shell", method, p, w.Code, w.Body.String())
			}
			if w.Header().Get("Cache-Control") != "no-cache" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") {
				t.Fatalf("%s %s headers = %v", method, p, w.Header())
			}
		}
	}
	for _, p := range []string{"/vendors", "/legacy/", "/channels.js", "/assets/index-abc.js"} {
		w := portalGet(h, http.MethodGet, p)
		if w.Header().Get("Content-Security-Policy") != "frame-ancestors 'self'" || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
			t.Fatalf("GET %s may be framed by other origins: %v", p, w.Header())
		}
	}
	for _, file := range []struct{ path, contents, media string }{
		{"/assets/index-abc.js", "console.log(1)", "javascript"},
		{"/assets/vendors-x.css", "body{}", "text/css"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := portalGet(h, method, file.path)
			want := file.contents
			if method == http.MethodHead {
				want = ""
			}
			if w.Code != http.StatusOK || w.Body.String() != want || !strings.Contains(w.Header().Get("Content-Type"), file.media) ||
				w.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" || w.Header().Get("X-Content-Type-Options") != "nosniff" {
				t.Fatalf("%s %s = %d %q %v", method, file.path, w.Code, w.Body.String(), w.Header())
			}
		}
	}
}

func TestPortalRejectsUnpublishedFiles(t *testing.T) {
	app := fstest.MapFS{"index.html": {Data: []byte(testShell)}}
	// A stale or accidental file in dist must not reopen an old route.
	for _, name := range []string{
		".gitkeep", "AGENTS.md", "assets/.draft.js", "assets/app.js.map", "assets/nested/file.js", "assets/raw.html",
		"legacy/channels.js", "legacy/i18n/registry.js", "channels.js", "channels.css", "i18n/registry.js", "i18n/zh-CN.js",
		"provider-icons/catalog/index.js", "provider-icons/.hidden.svg", "provider-icons/custom/extra.svg", "model-icons/test.html",
	} {
		app[name] = &fstest.MapFile{Data: []byte("must not be served")}
	}
	h := newPortalHandler(app)
	bad := []string{
		"/assets", "/assets/", "/assets/missing.js", "/assets/unknown", "/assets/%2e%2e/index.html", "/.git/config",
		"/missing.css", "/i18n/unregistered.js", "/legacy", "/legacy/", "/legacy/?embed=1", "/legacy?signin=1&next=//example.test",
		"/legacy/overview", "/legacy/index.html", "/legacy%2Fsettings",
		"/provider-icons", "/provider-icons/catalog/", "/client-icons/", "/model-icons", "/model-icons/missing.svg",
		"/invite/accept/other", "/auth/unknown", "/connect/exchange", "/portal/api/no-route", "/setup/backup",
	}
	for name := range app {
		if name != "index.html" {
			bad = append(bad, "/"+name)
		}
	}
	for _, p := range bad {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			if w := portalGet(h, method, p); w.Code != http.StatusNotFound || w.Body.String() == testShell || strings.Contains(w.Body.String(), "must not be served") {
				t.Fatalf("%s %s = %d, want 404 instead of a file or the shell", method, p, w.Code)
			}
		}
	}
}

func TestPortalPlaceholderWithoutBuild(t *testing.T) {
	h := newPortalHandler(fstest.MapFS{".gitkeep": {}})
	for _, p := range []string{"/", "/vendors", "/signin"} {
		w := portalGet(h, http.MethodGet, p)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "make web") || strings.Contains(w.Body.String(), "/legacy") ||
			w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("GET %s = %d %q, want the build instructions", p, w.Code, w.Body.String())
		}
	}
}

func TestPortalFallbackDoesNotSwallowRoutes(t *testing.T) {
	e := setup(t)
	get := func(path string) (int, string) {
		t.Helper()
		res, err := http.Get(e.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(body)
	}
	_, shell := get("/vendors")
	if code, root := get("/"); code != http.StatusOK || root != shell {
		t.Fatalf("GET / = %d, want the same shell as /vendors", code)
	}
	for _, p := range []string{"/portal/api/me", "/portal/api/unknown", "/admin/api/people", "/admin/api/unknown", "/v1/models", "/v1/unknown", "/v1beta/models", "/mcp", "/setup.html", "/invite.html", "/auth/callback", "/auth/unknown", "/connect.sh", "/connect.ps1", "/install.sh", "/install.ps1", "/connect/exchange", "/connect/bin/unknown/amd64", "/metrics"} {
		code, body := get(p)
		if body == shell || code == http.StatusOK && strings.Contains(body, "<div id=\"root\">") {
			t.Fatalf("GET %s returned the web shell (%d)", p, code)
		}
	}
	if code, body := get("/healthz"); code != http.StatusOK || body != "ok" {
		t.Fatalf("GET /healthz = %d %q", code, body)
	}
	if code, body := get("/readyz"); code != http.StatusOK || body != "ready" {
		t.Fatalf("GET /readyz = %d %q", code, body)
	}
	for _, p := range []string{"/setup.html", "/invite.html", "/legacy", "/legacy/", "/legacy/channels.js", "/i18n/registry.js", "/.gitkeep", "/assets/"} {
		if code, _ := get(p); code != http.StatusNotFound {
			t.Fatalf("GET %s = %d, want 404", p, code)
		}
	}
}

func TestPortalArtworkETagValidation(t *testing.T) {
	artwork := []struct {
		name  string
		body  string
		media string
	}{
		{"favicon.png", "\x89PNG\r\n\x1a\npng-bytes", "image/png"},
		{"tollarch.svg", `<svg xmlns="http://www.w3.org/2000/svg"><circle r="4"/></svg>`, "image/svg+xml"},
		{"client-icons/codex.svg", `<svg xmlns="http://www.w3.org/2000/svg"><rect width="8" height="8"/></svg>`, "image/svg+xml"},
		{"provider-icons/catalog/a.svg", `<svg xmlns="http://www.w3.org/2000/svg"><symbol id="acme"/></svg>`, "image/svg+xml"},
		{"provider-icons/LICENSE.txt", "MIT License\n", "text/plain"},
	}
	app := fstest.MapFS{
		"index.html":          {Data: []byte(testShell)},
		"assets/index-abc.js": {Data: []byte("console.log(1)")},
	}
	for _, item := range artwork {
		app[item.name] = &fstest.MapFile{Data: []byte(item.body)}
	}
	h := newPortalHandler(app)

	// 验证首次 GET/HEAD 返回 200、强 ETag、no-cache 及安全头，并覆盖命中与未命中的条件请求。
	for _, item := range artwork {
		wantETag := expectedStrongETag([]byte(item.body))
		urlPath := "/" + item.name

		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := portalGet(h, method, urlPath)
			wantBody := item.body
			if method == http.MethodHead {
				wantBody = ""
			}
			if w.Code != http.StatusOK || w.Body.String() != wantBody {
				t.Fatalf("%s %s = %d %q, want 200 %q", method, urlPath, w.Code, w.Body.String(), wantBody)
			}
			if got := w.Header().Get("ETag"); got != wantETag || !strings.HasPrefix(got, "\"") || !strings.HasSuffix(got, "\"") {
				t.Fatalf("%s %s ETag = %q, want strong ETag %q", method, urlPath, got, wantETag)
			}
			if w.Header().Get("Cache-Control") != "no-cache" {
				t.Fatalf("%s %s Cache-Control = %q, want no-cache", method, urlPath, w.Header().Get("Cache-Control"))
			}
			if !strings.HasPrefix(w.Header().Get("Content-Type"), item.media) {
				t.Fatalf("%s %s Content-Type = %q, want prefix %q", method, urlPath, w.Header().Get("Content-Type"), item.media)
			}
			assertPortalSecurityHeaders(t, method+" "+urlPath, w.Header())
		}

		matchingCases := []struct {
			label   string
			headers []string
		}{
			{"exact", []string{wantETag}},
			{"weak", []string{"W/" + wantETag}},
			{"list", []string{`"other", ` + wantETag}},
			{"quoted-comma-list", []string{`"a,b", W/` + wantETag}},
			{"wildcard", []string{"*"}},
			{"wildcard-ows", []string{"  *  "}},
		}
		for _, tc := range matchingCases {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := portalRequest(h, method, urlPath, tc.headers...)
				if w.Code != http.StatusNotModified || w.Body.Len() != 0 {
					t.Fatalf("%s %s If-None-Match(%s) = %d body=%q, want 304 empty", method, urlPath, tc.label, w.Code, w.Body.String())
				}
				if w.Header().Get("ETag") != wantETag {
					t.Fatalf("%s %s If-None-Match(%s) ETag = %q, want %q", method, urlPath, tc.label, w.Header().Get("ETag"), wantETag)
				}
				if w.Header().Get("Cache-Control") != "no-cache" {
					t.Fatalf("%s %s If-None-Match(%s) Cache-Control = %q, want no-cache", method, urlPath, tc.label, w.Header().Get("Cache-Control"))
				}
				assertPortalSecurityHeaders(t, method+" "+urlPath+" "+tc.label, w.Header())
			}
		}

		nonMatchingCases := []struct {
			label   string
			headers []string
		}{
			{"stale", []string{`"stale"`}},
			{"weak-stale", []string{`W/"stale"`}},
			{"quoted-star", []string{`"*"`}},
			{"lowercase-weak", []string{"w/" + wantETag}},
			{"unquoted", []string{strings.Trim(wantETag, "\"")}},
			{"unclosed-quote", []string{strings.TrimSuffix(wantETag, "\"")}},
		}
		for _, tc := range nonMatchingCases {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				w := portalRequest(h, method, urlPath, tc.headers...)
				wantBody := item.body
				if method == http.MethodHead {
					wantBody = ""
				}
				if w.Code != http.StatusOK || w.Body.String() != wantBody {
					t.Fatalf("%s %s If-None-Match(%s) = %d %q, want 200 %q", method, urlPath, tc.label, w.Code, w.Body.String(), wantBody)
				}
				if w.Header().Get("ETag") != wantETag || w.Header().Get("Cache-Control") != "no-cache" {
					t.Fatalf("%s %s If-None-Match(%s) headers = %v", method, urlPath, tc.label, w.Header())
				}
				assertPortalSecurityHeaders(t, method+" "+urlPath+" "+tc.label, w.Header())
			}
		}
	}

	// 验证指纹化 assets/* 不受插画 ETag 逻辑影响，仍保持一年不可变缓存且不附带内容 ETag。
	wAsset := portalGet(h, http.MethodGet, "/assets/index-abc.js")
	if wAsset.Code != http.StatusOK || wAsset.Body.String() != "console.log(1)" ||
		wAsset.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" ||
		wAsset.Header().Get("ETag") != "" {
		t.Fatalf("GET /assets/index-abc.js = %d %q %v", wAsset.Code, wAsset.Body.String(), wAsset.Header())
	}
}

func TestPortalArtworkETagIsolatedPerHandler(t *testing.T) {
	v1 := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle r="1"/></svg>`)
	v2 := []byte(`<svg xmlns="http://www.w3.org/2000/svg"><circle r="2"/></svg>`)
	h1 := newPortalHandler(fstest.MapFS{"tollarch.svg": {Data: v1}})
	h2 := newPortalHandler(fstest.MapFS{"tollarch.svg": {Data: v2}})

	w1 := portalGet(h1, http.MethodGet, "/tollarch.svg")
	w2 := portalGet(h2, http.MethodGet, "/tollarch.svg")
	etag1 := w1.Header().Get("ETag")
	etag2 := w2.Header().Get("ETag")
	if etag1 != expectedStrongETag(v1) || etag2 != expectedStrongETag(v2) || etag1 == etag2 {
		t.Fatalf("expected distinct handler-local ETags, got h1=%q h2=%q", etag1, etag2)
	}
	if w := portalRequest(h2, http.MethodGet, "/tollarch.svg", etag1); w.Code != http.StatusOK || w.Header().Get("ETag") != etag2 {
		t.Fatalf("stale ETag from another handler must not match: %d %v", w.Code, w.Header())
	}
}

func TestPortalArtworkETagReadFailureFailsSafe(t *testing.T) {
	base := fstest.MapFS{
		"tollarch.svg": {Data: []byte(`<svg/>`)},
	}
	h := newPortalHandler(unreadableArtworkFS{base: base, fail: "tollarch.svg"})
	w := portalGet(h, http.MethodGet, "/tollarch.svg")
	if w.Code != http.StatusNotFound || w.Header().Get("ETag") != "" {
		t.Fatalf("read failure = %d ETag=%q, want 404 with empty ETag", w.Code, w.Header().Get("ETag"))
	}
}

func TestPortalArtworkETagConcurrentAccess(t *testing.T) {
	files := map[string]string{
		"favicon.png":                  "\x89PNG\r\n\x1a\nconcurrent",
		"tollarch.svg":                 `<svg xmlns="http://www.w3.org/2000/svg"><path d="M0 0"/></svg>`,
		"client-icons/claude.svg":      `<svg xmlns="http://www.w3.org/2000/svg"><rect width="4" height="4"/></svg>`,
		"provider-icons/catalog/b.svg": `<svg xmlns="http://www.w3.org/2000/svg"><symbol id="beta"/></svg>`,
		"provider-icons/LICENSE.txt":   "MIT License\n",
	}
	app := fstest.MapFS{}
	expected := make(map[string]string, len(files))
	for name, body := range files {
		app[name] = &fstest.MapFile{Data: []byte(body)}
		expected[name] = expectedStrongETag([]byte(body))
	}
	h := newPortalHandler(app)

	const workers = 16
	const rounds = 20
	var wg sync.WaitGroup
	errs := make(chan string, workers*rounds*3)
	for worker := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for round := range rounds {
				for name, wantETag := range expected {
					urlPath := "/" + name
					method := http.MethodGet
					if (id+round)%2 == 1 {
						method = http.MethodHead
					}
					w200 := portalGet(h, method, urlPath)
					if w200.Code != http.StatusOK || w200.Header().Get("ETag") != wantETag {
						errs <- fmt.Sprintf("%s %s = %d ETag=%q want 200 %q", method, urlPath, w200.Code, w200.Header().Get("ETag"), wantETag)
						return
					}
					w304 := portalRequest(h, method, urlPath, "W/"+wantETag)
					if w304.Code != http.StatusNotModified || w304.Body.Len() != 0 || w304.Header().Get("ETag") != wantETag {
						errs <- fmt.Sprintf("%s %s 304 = %d len=%d ETag=%q", method, urlPath, w304.Code, w304.Body.Len(), w304.Header().Get("ETag"))
						return
					}
					wMiss := portalRequest(h, method, urlPath, `"stale"`)
					if wMiss.Code != http.StatusOK || wMiss.Header().Get("ETag") != wantETag {
						errs <- fmt.Sprintf("%s %s miss = %d ETag=%q", method, urlPath, wMiss.Code, wMiss.Header().Get("ETag"))
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}
