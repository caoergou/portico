package gateway

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

type demoMux struct {
	*http.ServeMux
	patterns []string
}

func (m *demoMux) Handle(pattern string, h http.Handler) {
	m.patterns = append(m.patterns, pattern)
	m.ServeMux.Handle(pattern, h)
}
func (m *demoMux) HandleFunc(pattern string, h func(http.ResponseWriter, *http.Request)) {
	m.Handle(pattern, http.HandlerFunc(h))
}

var demoDenied = map[string]bool{
	"PUT /admin/api/subscription-controls":                                true,
	"DELETE /admin/api/account-pools/{id}":                                true,
	"POST /admin/api/account-pools":                                       true,
	"POST /admin/api/connections/{id}/subscription-preview":               true,
	"GET /admin/api/connections/{id}/subscription-operations/{operation}": true,
	"PUT /admin/api/account-pools/{id}":                                   true,
	"PUT /admin/api/extensions":                                           true,
	"PUT /admin/api/subscription-providers":                               true,

	"GET /api/v1/":    true,
	"POST /api/v1/":   true,
	"PUT /api/v1/":    true,
	"PATCH /api/v1/":  true,
	"DELETE /api/v1/": true,

	"DELETE /admin/api/":                              true,
	"DELETE /admin/api/proxies/{id}":                  true,
	"DELETE /api/v1/integration-tokens/{id}":          true,
	"DELETE /mcp/":                                    true,
	"DELETE /portal/api/":                             true,
	"DELETE /portal/api/vault/{plugin}":               true,
	"DELETE /v1beta":                                  true,
	"DELETE /v1beta/":                                 true,
	"DELETE /v1beta/models":                           true,
	"DELETE /v1beta/models/":                          true,
	"GET /.well-known/agent-skills/index.json":        true,
	"GET /admin/api/":                                 true,
	"GET /api/v1/integration-tokens":                  true,
	"GET /api/v1/integration-tokens/{id}":             true,
	"GET /api/v1/openapi.json":                        true,
	"GET /api/v1/requests":                            true,
	"GET /api/v1/service-principals":                  true,
	"GET /api/v1/service-principals/{id}":             true,
	"GET /api/v1/usage":                               true,
	"GET /auth/callback":                              true,
	"GET /auth/login":                                 true,
	"GET /connect.ps1":                                true,
	"GET /connect.sh":                                 true,
	"GET /connect/agent.md":                           true,
	"GET /connect/bin/SHA256SUMS":                     true,
	"GET /connect/bin/{os}/{arch}":                    true,
	"GET /install.ps1":                                true,
	"GET /install.sh":                                 true,
	"GET /invite.html":                                true,
	"GET /invite/{flow}":                              true,
	"GET /mcp/":                                       true,
	"GET /metrics":                                    true,
	"GET /mock-idp/":                                  true,
	"GET /portal/api/":                                true,
	"GET /setup":                                      true,
	"GET /setup.html":                                 true,
	"GET /v1/":                                        true,
	"GET /v1beta":                                     true,
	"GET /v1beta/":                                    true,
	"GET /v1beta/models":                              true,
	"GET /v1beta/models/":                             true,
	"HEAD /.well-known/agent-skills/index.json":       true,
	"OPTIONS /v1beta":                                 true,
	"OPTIONS /v1beta/":                                true,
	"OPTIONS /v1beta/models":                          true,
	"OPTIONS /v1beta/models/":                         true,
	"PATCH /v1beta":                                   true,
	"PATCH /v1beta/":                                  true,
	"PATCH /v1beta/models":                            true,
	"PATCH /v1beta/models/":                           true,
	"POST /admin/api/":                                true,
	"POST /admin/api/invites":                         true,
	"POST /admin/api/people/{user}/password-reset":    true,
	"POST /admin/api/people/{user}/sign-ins/{id}/end": true,
	"POST /admin/api/people/{user}/sign-out":          true,
	"POST /admin/api/proxies":                         true,
	"POST /admin/api/proxies/{id}/compare":            true,
	"POST /admin/api/proxies/{id}/ip":                 true,
	"POST /admin/api/proxies/{id}/probe":              true,
	"POST /api/v1/integration-tokens":                 true,
	"POST /api/v1/integration-tokens/{id}/rotate":     true,
	"POST /api/v1/service-principals":                 true,
	"POST /api/v1/service-principals/{id}/disable":    true,
	"POST /api/v1/service-principals/{id}/enable":     true,
	"POST /auth/account-link/status":                  true,
	"POST /auth/invite/accept":                        true,
	"POST /auth/password/login":                       true,
	"POST /auth/password/reset":                       true,
	"POST /connect/exchange":                          true,
	"POST /connect/login":                             true,
	"POST /connect/login/cancel":                      true,
	"POST /connect/login/poll":                        true,
	"POST /mcp/":                                      true,
	"POST /mock-idp/":                                 true,
	"POST /portal/api/":                               true,
	"POST /portal/api/cli-login/allow":                true,
	"POST /portal/api/cli-login/deny":                 true,
	"POST /portal/api/cli-login/lookup":               true,
	"POST /portal/api/connect-codes":                  true,
	"POST /portal/api/session/sign-out-others":        true,
	"POST /portal/api/sign-ins/{id}/end":              true,
	"POST /setup":                                     true,
	"POST /setup/backup":                              true,
	"POST /v1/":                                       true,
	"POST /v1beta":                                    true,
	"POST /v1beta/":                                   true,
	"POST /v1beta/models":                             true,
	"POST /v1beta/models/":                            true,
	"PUT /admin/api/":                                 true,
	"PUT /admin/api/proxies/{id}":                     true,
	"PUT /api/v1/service-principals/{id}":             true,
	"PUT /portal/api/":                                true,
	"PUT /portal/api/vault/{plugin}":                  true,
	"PUT /v1beta":                                     true,
	"PUT /v1beta/":                                    true,
	"PUT /v1beta/models":                              true,
	"PUT /v1beta/models/":                             true,
}

func TestPublicDemoRoutes(t *testing.T) {
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo"})
	g.PublicDemo = &PublicDemo{}
	mux := &demoMux{ServeMux: http.NewServeMux()}
	h := g.routes(mux)
	if len(mux.patterns) < 150 {
		t.Fatal("missing routes")
	}
	param := regexp.MustCompile(`\{[^}]+\}`)
	seen := map[string]bool{}
	check := func(method, path string) {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("Accept-Language", "zh-CN")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 || w.Header().Get("X-Tollarch-Request-Id") == "" || !strings.Contains(w.Body.String(), "public_demo_not_available") || !strings.Contains(w.Body.String(), "本地演示") {
			t.Errorf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
	}
	for _, pattern := range mux.patterns {
		method, path, _ := strings.Cut(pattern, " ")
		path = param.ReplaceAllString(path, "sample")
		if demoReads[pattern] {
			if method != "GET" || !(path == "/" || path == "/healthz" || path == "/readyz" || path == "/connect/bin/manifest.json" || strings.HasPrefix(path, "/admin/api/") || strings.HasPrefix(path, "/portal/api/")) {
				t.Fatalf("unexpected exception %s", pattern)
			}
			if strings.Contains(path, "/api/") {
				check("HEAD", path)
			}
			seen[pattern] = true
			continue
		}
		if pattern == "POST /auth/logout" || pattern == "GET /auth/info" {
			continue
		}
		if demoWrites[pattern] {
			if demoDenied[pattern] {
				t.Fatal(pattern)
			}
			continue
		}
		if !demoDenied[pattern] {
			t.Errorf("unclassified: %s", pattern)
		}
		check(method, path)
		if method == "GET" {
			check("HEAD", path)
		}
	}
	for _, path := range []string{"/admin/api/billing-groups/{id}", "/admin/api/limits/everyone", "/admin/api/limits/members/{target}", "/admin/api/limits/settings", "/admin/api/usage/billing", "/admin/api/usage/export.csv", "/portal/api/me", "/portal/api/usage"} {
		if !seen["GET "+path] {
			t.Errorf("missing page read %s", path)
		}
	}
	if len(seen) != len(demoReads) {
		t.Fatalf("only %d of %d exceptions registered", len(seen), len(demoReads))
	}
	for _, path := range []string{"/connect/login", "/admin/api/proxies", "/mock-idp/token", "/readyz", "/auth/callback", "/new"} {
		check("POST", path)
	}
	check("GET", "/mock-idp/token")
	check("GET", "/auth/callback")
	mux.HandleFunc("GET /future", func(http.ResponseWriter, *http.Request) { t.Fatal("new GET reached handler") })
	check("GET", "/future")
	mux.HandleFunc("POST /future", func(http.ResponseWriter, *http.Request) { t.Fatal("new POST reached handler") })
	check("POST", "/future")
}

func TestPublicDemoRoles(t *testing.T) {
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo"})
	normal := g.Handler()
	g.PublicDemo = &PublicDemo{}
	h := g.Handler()
	call := func(handler http.Handler, path, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
	for _, user := range []string{"alice", "bob"} {
		path := "/auth/login?user=" + user
		w := call(h, path, g.Cfg.PublicURL)
		if w.Code != 204 || len(w.Result().Cookies()) != 1 {
			t.Fatal(w.Code, w.Body.String())
		}
		c := w.Result().Cookies()[0]
		r := httptest.NewRequest("GET", "/portal/api/me", nil)
		r.AddCookie(c)
		if !c.Secure || !c.HttpOnly || g.Auth.SessionUser(r) != user {
			t.Fatal("wrong role or insecure cookie")
		}
		r.Header.Set("Authorization", "Bearer example")
		rejected := httptest.NewRecorder()
		h.ServeHTTP(rejected, r)
		if rejected.Code != 403 {
			t.Fatal("key accepted")
		}
		if call(h, path, "https://elsewhere.invalid").Code != 403 || call(normal, path, g.Cfg.PublicURL).Header().Get("Set-Cookie") != "" {
			t.Fatal("unexpected role switch")
		}
	}
	if call(h, "/auth/login?user=dave", g.Cfg.PublicURL).Code != 403 {
		t.Fatal("first sign-in accepted")
	}
	if call(h, "/auth/logout", g.Cfg.PublicURL).Result().Cookies()[0].MaxAge >= 0 {
		t.Fatal("logout")
	}
}

func TestPublicDemoLimits(t *testing.T) {
	d := &PublicDemo{AddressHeader: "X-Visitor"}
	var h http.Handler
	call := func(path, ip string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("X-Visitor", ip)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	depth := 0
	h = d.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/nested" {
			depth++
			if depth > 64 {
				t.Fatal("concurrency bound missing")
			}
			if got := call("/nested", "192.0.2.2"); (got == 429) != (depth == 64) {
				t.Fatal(depth, got)
			}
			depth--
		}
		w.Write([]byte("ok"))
	}))
	call("/nested", "192.0.2.2")
	for i := 0; i < 600; i++ {
		if call("/", "192.0.2.1") != 200 {
			t.Fatal(i)
		}
	}
	if call("/", "192.0.2.1") != 429 || call("/", "192.0.2.2") != 200 {
		t.Fatal("address limit")
	}
	d.remaining = demoHeaderBytes + 2
	if call("/", "192.0.2.2") != 200 || call("/", "192.0.2.2") != 503 || call("/readyz", "192.0.2.1") != 200 {
		t.Fatal("traffic or readiness")
	}
	d.day = time.Now().Unix()/86400 - 1
	if call("/", "192.0.2.2") != 200 {
		t.Fatal("new UTC day")
	}
}

func TestPublicDemoLanguage(t *testing.T) {
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo"})
	g.PublicDemo = &PublicDemo{}
	h := g.routes(http.NewServeMux())
	for _, path := range []string{"/portal/api/connect-codes", "/auth/password/login", "/api/v1/users"} {
		for _, lang := range []string{"en", "zh-CN"} {
			r := httptest.NewRequest("POST", path, nil)
			r.Header.Set("Accept-Language", lang)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			body := w.Body.String()
			if w.Code != 403 || strings.Contains(body, "shared demo") != (lang == "en") || strings.Contains(body, "共享演示") != (lang == "zh-CN") {
				t.Fatalf("%s %s: %s", path, lang, body)
			}
		}
	}
}

func TestPublicDemoVisitorBytes(t *testing.T) {
	d := &PublicDemo{AddressHeader: "X-Visitor"}
	h := d.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) }))
	call := func(ip string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/", nil)
		r.Header.Set(d.AddressHeader, ip)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const ip = "192.0.2.1"
	if d.reserve(ip, 25<<20-demoHeaderBytes-2) != 0 || call(ip).Code != 200 {
		t.Fatal("visitor stopped early")
	}
	if w := call(ip); w.Code != 429 || w.Header().Get("Retry-After") == "" || call("192.0.2.2").Code != 200 {
		t.Fatal("visitor limit or isolation")
	}
	d.day--
	if call(ip).Code != 200 {
		t.Fatal("visitor not reset")
	}
	shared := &PublicDemo{}
	if shared.reserve(ip, 26<<20) != 0 {
		t.Fatal("no trusted address header")
	}
}

func TestPublicDemoIPv6PrefixBuckets(t *testing.T) {
	d := &PublicDemo{AddressHeader: "X-Visitor"}
	makeReq := func(headerValues []string, remote string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		for _, v := range headerValues {
			r.Header.Add(d.AddressHeader, v)
		}
		r.RemoteAddr = remote
		return r
	}

	// Same /64 via AddressHeader and RemoteAddr share one bucket; adjacent /64 is distinct.
	const wantPrefix = "2001:db8:1:2::/64"
	if got := d.visitor(makeReq([]string{"2001:db8:1:2::1"}, "[198.51.100.1]:1000")); got != wantPrefix {
		t.Fatalf("AddressHeader IPv6 host 1 = %q, want %q", got, wantPrefix)
	}
	if got := d.visitor(makeReq([]string{"2001:db8:1:2:ffff::99"}, "[198.51.100.2]:2000")); got != wantPrefix {
		t.Fatalf("AddressHeader IPv6 host 2 = %q, want %q", got, wantPrefix)
	}
	if got := d.visitor(makeReq(nil, "[2001:db8:1:2::abcd]:3000")); got != wantPrefix {
		t.Fatalf("RemoteAddr IPv6 host = %q, want %q", got, wantPrefix)
	}
	if got := d.visitor(makeReq([]string{"2001:db8:1:3::1"}, "[198.51.100.3]:1000")); got != "2001:db8:1:3::/64" {
		t.Fatalf("adjacent /64 = %q, want 2001:db8:1:3::/64", got)
	}
	// IPv4-mapped IPv6 unmaps to the IPv4 bucket.
	if got := d.visitor(makeReq([]string{"::ffff:192.0.2.1"}, "[198.51.100.4]:1000")); got != "192.0.2.1" {
		t.Fatalf("IPv4-mapped IPv6 = %q, want 192.0.2.1", got)
	}
	// Invalid or multiple AddressHeader values fall back to normalized RemoteAddr.
	if got := d.visitor(makeReq([]string{"not-an-ip"}, "[2001:db8:1:2::7]:4000")); got != wantPrefix {
		t.Fatalf("invalid AddressHeader fallback = %q, want %q", got, wantPrefix)
	}
	if got := d.visitor(makeReq([]string{"2001:db8:9:9::1", "2001:db8:9:9::2"}, "[2001:db8:1:2::8]:5000")); got != wantPrefix {
		t.Fatalf("multiple AddressHeader fallback = %q, want %q", got, wantPrefix)
	}

	// End-to-end 600-request rate limit shared across two hosts in the same /64.
	rateDemo := &PublicDemo{AddressHeader: "X-Visitor"}
	rateHandler := rateDemo.limit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	call := func(h http.Handler, headerIP, remote string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, makeReq([]string{headerIP}, remote))
		return w.Code
	}
	for i := 0; i < 300; i++ {
		if code := call(rateHandler, fmt.Sprintf("2001:db8:1:2::%x", i+1), "[198.51.100.10]:1"); code != http.StatusOK {
			t.Fatalf("first half request %d: got %d, want 200", i, code)
		}
		if code := call(rateHandler, fmt.Sprintf("2001:db8:1:2:1::%x", i+1), "[198.51.100.11]:1"); code != http.StatusOK {
			t.Fatalf("second half request %d: got %d, want 200", i, code)
		}
	}
	if code := call(rateHandler, "2001:db8:1:2:ffff::dead", "[198.51.100.12]:1"); code != http.StatusTooManyRequests {
		t.Fatalf("601st request in same /64: got %d, want 429", code)
	}
	if code := call(rateHandler, "2001:db8:1:3::1", "[198.51.100.13]:1"); code != http.StatusOK {
		t.Fatalf("request in adjacent /64: got %d, want 200", code)
	}

	// End-to-end visitor-byte limit shared across two hosts in the same /64.
	byteDemo := &PublicDemo{AddressHeader: "X-Visitor"}
	byteHandler := byteDemo.limit(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	if byteDemo.reserve(wantPrefix, 25<<20-demoHeaderBytes-2) != 0 {
		t.Fatal("initial /64 reserve failed")
	}
	if code := call(byteHandler, "2001:db8:1:2::1", "[198.51.100.20]:1"); code != http.StatusOK {
		t.Fatalf("final allowed byte request in /64: got %d, want 200", code)
	}
	if code := call(byteHandler, "2001:db8:1:2:aaaa::2", "[198.51.100.21]:1"); code != http.StatusTooManyRequests {
		t.Fatalf("second host in exhausted /64: got %d, want 429", code)
	}
	if code := call(byteHandler, "2001:db8:1:3::2", "[198.51.100.22]:1"); code != http.StatusOK {
		t.Fatalf("host in adjacent /64 after exhaustion: got %d, want 200", code)
	}
}

// The smallest answers from ever new addresses use up the day before they fill
// the memory.
func TestPublicDemoAddressesAreBounded(t *testing.T) {
	d := &PublicDemo{AddressHeader: "X-Visitor"}
	n := 0
	for d.reserve(strconv.Itoa(n), demoHeaderBytes) == 0 {
		n++
	}
	if n != 170<<10 || len(d.used) != n {
		t.Fatal(n, len(d.used))
	}
	h := d.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("served") }))
	d.remaining = demoHeaderBytes - 1
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != 503 || len(d.used) != n {
		t.Fatal("an answer without a body is free", w.Code)
	}
}

func TestPublicDemoKeyHeaders(t *testing.T) {
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo"})
	g.PublicDemo = &PublicDemo{}
	h := g.Handler()
	for _, key := range []string{"X-API-Key", "X-Goog-Api-Key"} {
		r := httptest.NewRequest("GET", "/auth/info", nil)
		r.Header.Set(key, "example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 403 || !strings.Contains(w.Body.String(), demoUnavailable) {
			t.Error(key, w.Code)
		}
	}
}

func TestPublicDemoIncomplete(t *testing.T) {
	d := &PublicDemo{}
	d.reserve("", 170<<20-demoHeaderBytes-4096)
	server := httptest.NewServer(d.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write(make([]byte, 4096))
		w.Write([]byte("end"))
	})))
	defer server.Close()
	res, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if len(b) != 4096 || err != io.ErrUnexpectedEOF {
		t.Fatal(len(b), err)
	}
}

func TestPublicDemoExhausted(t *testing.T) {
	r := httptest.NewRequest("GET", "/portal/api/me", nil)
	r.Header.Set("Accept-Language", "zh-CN")
	w := httptest.NewRecorder()
	demoLimitResponse(w, r, 429)
	if !strings.Contains(w.Body.String(), "流量已用完") {
		t.Fatal(w.Body.String())
	}
	for code, status := range map[string]int{demoVisitorLimit: 429, demoDayLimit: 503} {
		for _, accept := range []string{"application/json", "text/html"} {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Accept", accept)
			w := httptest.NewRecorder()
			left := func() int { return 86400 - int(time.Now().Unix()%86400) }
			before := left()
			demoLimitResponse(w, r, status)
			b := w.Body.String()
			if w.Code != status || !strings.Contains(b, "00:00 UTC") {
				t.Error(status, b)
			}
			after := left()
			wait, err := strconv.Atoi(w.Header().Get("Retry-After"))
			ok := after <= wait && wait <= before
			if after > before { // the day ended in between
				ok = wait <= before || wait >= after
			}
			if err != nil || !ok {
				t.Error(status, w.Header().Get("Retry-After"), before, after)
			}
			if accept == "text/html" {
				if len(b) >= 2048 || strings.Contains(b, "<script") || !strings.Contains(b, "流量") || !strings.Contains(b, "demo.md") {
					t.Error(b)
				}
			} else if !strings.Contains(b, code) {
				t.Error(b)
			}
		}
	}
}

func TestPublicDemoReadSlots(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		d := &PublicDemo{AddressHeader: "X-Visitor"}
		release := make(chan struct{})
		entered := make(chan string, 10)
		h := d.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/readyz" {
				entered <- d.visitor(r)
				<-release
			}
		}))
		call := func(ip, path string) int {
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set(d.AddressHeader, ip)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w.Code
		}
		defer close(release)
		for i, ip := range []string{"192.0.2.1", "192.0.2.1", "192.0.2.1", "192.0.2.2", "192.0.2.2", "192.0.2.2", "192.0.2.3", "192.0.2.3"} {
			go call(ip, "/admin/api/audit")
			if <-entered != ip {
				t.Fatal(ip)
			}
			if i == 2 {
				start := time.Now()
				if call(ip, "/portal/api/me") != 429 || time.Since(start) != 10*time.Second {
					t.Fatal("visitor queue")
				}
			}
		}
		if call("192.0.2.1", "/readyz") != 200 {
			t.Fatal("readiness queued")
		}
		start := time.Now()
		if call("192.0.2.4", "/portal/api/me") != 429 || time.Since(start) != 10*time.Second {
			t.Fatal("shared queue")
		}
	})
}

func TestPublicDemoWriteWindowAndDeadline(t *testing.T) {
	g := &Gateway{PublicDemo: &PublicDemo{AddressHeader: "X-Visitor"}}
	mux := http.NewServeMux()
	for _, pattern := range []string{"POST /portal/api/try", "GET /v1/models", "POST /mcp"} {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !strings.HasPrefix(r.RemoteAddr, "[2001:db8:") {
				t.Error("visitor address was not masked")
			}
			deadline, ok := r.Context().Deadline()
			if !ok || time.Until(deadline) >= 20*time.Second {
				t.Error("missing stream deadline")
			}
			if _, err := io.ReadAll(r.Body); err != nil {
				writeErr(w, err)
				return
			}
			w.WriteHeader(204)
		})
	}
	h := g.publicHandler(mux)
	request := func(method, path, addr, body string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Visitor", addr)
		if path != "/portal/api/try" {
			r.Header.Set("Authorization", "Bearer example")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: %d want %d", method, path, w.Code, want)
		}
	}
	for range 20 {
		request("POST", "/portal/api/try", "192.0.2.1", "", 204)
		request("GET", "/v1/models", "192.0.2.1", "", 204)
		request("POST", "/mcp", "192.0.2.1", "", 204)
	}
	request("GET", "/v1/models", "192.0.2.1", "", 429)
	request("GET", "/v1/models", "192.0.2.2", "", 204)
	request("POST", "/portal/api/try", "192.0.2.2", strings.Repeat("a", 256<<10+1), 413)
}

// A visitor cannot take the places of the others for good: a revoked key gives
// its place back, and a group that nobody has takes none.
func TestPublicDemoBounds(t *testing.T) {
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo", Users: map[string]config.User{"alice": {}}})
	g.PublicDemo = &PublicDemo{}
	r := httptest.NewRequest("PUT", "/", nil)
	full := func(refuse func(w http.ResponseWriter) bool) bool {
		w := httptest.NewRecorder()
		stopped := refuse(w)
		if stopped && (w.Code != 403 || !strings.Contains(w.Body.String(), demoFull)) {
			t.Fatal(w.Code, w.Body.String())
		}
		return stopped
	}
	keys := func(w http.ResponseWriter) bool { return g.demoKeysFull(w, r) }
	group := func(id string) func(http.ResponseWriter) bool {
		return func(w http.ResponseWriter) bool { return g.demoGroupFull(w, r, id) }
	}
	var last access.StoredKey
	for i := range publicDemoMaxKeys {
		if full(keys) {
			t.Fatal("no place for key", i)
		}
		var err error
		if _, last, err = g.Access.CreateKey("alice", strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if !full(keys) {
		t.Fatal("one key more")
	}
	if ok, err := g.Access.RevokeKey("alice", last.ID); !ok || err != nil || full(keys) {
		t.Fatal("a revoked key kept its place", err)
	}
	for i := range publicDemoMaxGroups * 2 {
		if full(group("nobody-" + strconv.Itoa(i))) {
			t.Fatal("a name without a group took a place", i)
		}
	}
	for i := 0; !full(group("next")); i++ {
		if err := g.Access.UpsertGroupSharedPool(r.Context(), access.GroupSharedPool{GroupID: "group-" + strconv.Itoa(i), Name: "Group"}); err != nil || i > publicDemoMaxGroups {
			t.Fatal(i, err)
		}
	}
	if full(group("group-0")) {
		t.Fatal("a known group cannot change")
	}
}

func TestPublicDemoLogsOnlyRegisteredPaths(t *testing.T) {
	var logs strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	g := &Gateway{PublicDemo: &PublicDemo{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/skills/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	h := g.publicHandler(mux)
	for _, path := range []string{"/v1/skills/visitor-marker", "/unknown/visitor-marker"} {
		r := httptest.NewRequest("GET", path+"?key=visitor-marker", nil)
		r.Header.Set("Authorization", "Bearer visitor-marker")
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	if strings.Contains(logs.String(), "visitor-marker") || !strings.Contains(logs.String(), "/v1/skills/{id}") {
		t.Fatal("expected only the route in the demo log")
	}
}

func TestPublicDemoLogsNoTypedModel(t *testing.T) {
	var logs strings.Builder
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	attempt := meter.Attempt{DeploymentID: "visitor-marker", UpstreamModel: "visitor-marker", Endpoint: "visitor-marker", Status: "error", HTTPStatus: 404}
	c := &Call{RequestID: "req-demo"}
	(&Gateway{PublicDemo: &PublicDemo{}}).addAttempt(c, attempt, nil, errors.New("visitor-marker"), false)
	if strings.Contains(logs.String(), "visitor-marker") || !strings.Contains(logs.String(), "http_status=404") {
		t.Fatal(logs.String())
	}
	if len(c.Attempts) != 1 || c.Attempts[0].UpstreamModel != "visitor-marker" {
		t.Fatal("the request record lost the model")
	}
}

// publicDemoCaller sends a request of a signed-in visitor from an address.
func publicDemoCaller(g *Gateway) func(visitor, user, method, path, body string) *httptest.ResponseRecorder {
	h := g.Handler()
	return func(visitor, user, method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("X-Visitor", visitor)
		r.Header.Set("Origin", g.Cfg.PublicURL)
		r.Header.Set("Content-Type", "application/json")
		login := httptest.NewRecorder()
		g.Auth.IssueSession(login, auth.Session{User: user, ExpiresAt: time.Now().Add(time.Hour)})
		r.AddCookie(login.Result().Cookies()[0])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

// What one visitor sends must not break the pages of the next one.
func TestPublicDemoVisitorCannotFillPages(t *testing.T) {
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo", Users: map[string]config.User{"alice": {}, "bob": {}},
		Groups: map[string]config.Group{"engineering": {}}})
	g.PublicDemo = &PublicDemo{AddressHeader: "X-Visitor"}
	call := publicDemoCaller(g)
	key := func(visitor, name string) int {
		return call(visitor, "bob", "POST", "/portal/api/keys", `{"name":"`+name+`"}`).Code
	}
	if code := key("192.0.2.1", "deploy"); code != 201 {
		t.Fatal(code)
	}
	for _, body := range []string{`{"name":"` + strings.Repeat("a", publicDemoChangeBytes) + `"}`, `{"name":"a","allowed_models":["` + strings.Repeat("a", publicDemoChangeBytes) + `"]}`} {
		if w := call("192.0.2.1", "bob", "POST", "/portal/api/keys", body); w.Code < 400 {
			t.Error("a long key was stored", w.Code)
		}
	}
	// A page reads every key back, and < takes six bytes there.
	small := call("192.0.2.1", "bob", "GET", "/portal/api/keys", "").Body.Len()
	for range 20 {
		if code := key("192.0.2.1", strings.Repeat("<", publicDemoChangeBytes-20)); code != 400 {
			t.Fatal("a name that grows was stored", code)
		}
		models := strings.TrimSuffix(strings.Repeat(`"<",`, 35), ",")
		if w := call("192.0.2.4", "bob", "POST", "/portal/api/keys", `{"name":"`+strings.Repeat("<", 42)+`","allowed_models":[`+models+`]}`); w.Code != 201 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if grown := call("192.0.2.5", "bob", "GET", "/portal/api/keys", "").Body.Len() - small; grown > 20*(2<<10) {
		t.Error("20 keys add", grown, "bytes to the page")
	}
	people := len(g.Access.People())
	if w := call("192.0.2.1", "alice", "PUT", "/admin/api/groups/engineering/members", `{"members":["alice","nobody"]}`); w.Code != 403 || len(g.Access.People()) != people {
		t.Error("a visitor made a person", w.Code, w.Body.String())
	}
	if w := call("192.0.2.1", "alice", "PUT", "/admin/api/groups/engineering/members", `{"members":["alice","bob"]}`); w.Code != 200 {
		t.Error("a known person was refused", w.Code, w.Body.String())
	}
	if w := call("192.0.2.1", "alice", "POST", "/admin/api/sessions/"+strings.Repeat("a", publicDemoAddressBytes)+"/pause", "{}"); w.Code != 403 {
		t.Error("a long address was accepted", w.Code)
	}
	for id := range demoChangeSizes {
		if !demoWrites[id] {
			t.Error("no such change", id)
		}
	}
	// The handlers ask for a place, not only the function above.
	for i := range publicDemoMaxKeys {
		if _, _, err := g.Access.CreateKey("bob", strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
		if err := g.Access.UpsertGroupSharedPool(t.Context(), access.GroupSharedPool{GroupID: "group-" + strconv.Itoa(i), Name: "Group"}); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range map[string]string{"POST /portal/api/keys": `{"name":"one more"}`, "PUT /admin/api/groups/new/members": `{"members":["bob"]}`,
		"PUT /admin/api/budget-pools/new": `{"name":"New"}`, "POST /admin/api/service-accounts/any/keys": `{"revision":1}`, "POST /portal/api/service-accounts/any/keys": `{"revision":1}`} {
		method, path, _ := strings.Cut(path, " ")
		user := "alice"
		if strings.HasPrefix(path, "/portal/") {
			user = "bob"
		}
		if w := call("192.0.2.3", user, method, path, body); w.Code != 403 || !strings.Contains(w.Body.String(), demoFull) {
			t.Error(path, w.Code, w.Body.String())
		}
	}
}

// Every member of every group has three shared limits: the longest page that
// visitors can build without a refusal.
func TestPublicDemoFullGroups(t *testing.T) {
	users := map[string]config.User{"alice": {}, "bob": {}}
	members := `"alice","bob"`
	for i := range 9 {
		id := "member-" + strconv.Itoa(i)
		users[id], members = config.User{}, members+`,"`+id+`"`
	}
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo", Users: users})
	g.PublicDemo = &PublicDemo{AddressHeader: "X-Visitor"}
	call := publicDemoCaller(g)
	groups := 0
	for ; groups <= publicDemoMaxGroups; groups++ {
		visitor, path := "192.0.2."+strconv.Itoa(groups), "/admin/api/budget-pools/group-"+strconv.Itoa(groups)
		w := call(visitor, "alice", "PUT", path, `{"revision":0,"name":"`+strings.Repeat("<", 42)+`","shared_pool_enabled":true,"shared_pool_daily_micros":1000000,"shared_pool_weekly_micros":2000000,"shared_pool_monthly_micros":3000000}`)
		if w.Code == 403 && strings.Contains(w.Body.String(), demoFull) {
			break
		}
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
		if w := call(visitor, "alice", "PUT", "/admin/api/groups/group-"+strconv.Itoa(groups)+"/members", `{"members":[`+members+`]}`); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	w := call("192.0.2.200", "alice", "GET", "/admin/api/people", "")
	if groups < 10 || groups > publicDemoMaxGroups || w.Code != 200 || strings.Count(w.Body.String(), "group-9") < 11 {
		t.Fatal("the groups are missing", groups, w.Code)
	}
	if n := w.Body.Len(); n > 5<<18 {
		t.Error("the page of members has", n, "bytes")
	}
}

func TestPublicDemoChangeSizes(t *testing.T) {
	pattern := `"` + strings.Repeat("一", 256) + `"`
	model := `{"id":"demo-model-with-a-long-name","name":"Demo model with a long name","protocol":"openai-chat","public_model":"demo-model-with-a-long-name","upstream_model":"demo-model-with-a-long-name","priority":1,"weight":1,"enabled":true,"input_modalities":["text","image","video"],"price":{"currency":"USD","input":1.25,"output":10,"cache_read":0.125}}`
	list := func(s string, n int) string { return strings.TrimSuffix(strings.Repeat(s+",", n), ",") }
	for _, c := range []struct {
		pattern, body string
		ok            bool
	}{
		{"PUT /admin/api/guardrails", `{"revision":1,"action":"block","custom_patterns":[` + list(pattern, 20) + `]}`, true},
		{"PUT /admin/api/connections/{id}", `{"id":"demo","name":"Demo","base_url":"http://127.0.0.1:1/v1","deployments":[` + list(model, 10) + `]}`, true},
		{"POST /portal/api/keys", `{"name":"laptop","allowed_models":[` + list(`"demo-gemini-4-hydrogen"`, 10) + `]}`, true},
		{"POST /portal/api/requests", `{"capability":"managed/demo","reason":"` + strings.Repeat("一", 160) + `"}`, true},
		{"POST /portal/api/requests", `{"capability":"managed/demo","reason":"` + strings.Repeat("一", 180) + `"}`, false},
		{"PUT /admin/api/billing-groups/{id}", `{"primary_billing_group_id":"engineering","revision":"2026-12-01T00:00:00Z"}`, true},
		{"PUT /admin/api/billing-groups/{id}", `{"primary_billing_group_id":"` + strings.Repeat("a", 300) + `","revision":""}`, false},
		{"PUT /admin/api/budget-pools/{group}", `{"name":"` + strings.Repeat("<", 43) + `"}`, false},
		{"PUT /admin/api/budget-pools/{group}", `{"name":"` + strings.Repeat("<", 43) + `","name":null}`, false},
		{"POST /portal/api/keys", `{"allowed_models":[` + list(`"<"`, 200) + `]}`, false},
		{"POST /portal/api/keys", `{"x":1e999,"name":"` + strings.Repeat("<", 100) + `"}`, false},
		{"POST /portal/api/keys", `{"x":` + strings.Repeat("9", 400) + `,"name":"laptop"}`, false},
	} {
		r := httptest.NewRequest("POST", "/", strings.NewReader(c.body))
		r.Pattern = c.pattern
		w := httptest.NewRecorder()
		if ok := demoChangeBody(w, r); ok != c.ok {
			t.Errorf("%s with %d bytes: %v %s", c.pattern, len(c.body), ok, w.Body.String())
		}
		if b, _ := io.ReadAll(r.Body); c.ok && string(b) != c.body {
			t.Error("the handler does not get the whole body", c.pattern)
		}
	}
}

func TestPublicDemoVisitorAllowance(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := &Gateway{PublicDemo: &PublicDemo{AddressHeader: "X-Visitor"}}
		mux := http.NewServeMux()
		for _, pattern := range []string{"POST /portal/api/keys", "POST /v1/messages"} {
			mux.HandleFunc(pattern, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
		}
		h := g.publicHandler(mux)
		call := func(visitor, path string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("POST", path, nil)
			r.Header.Set("X-Visitor", visitor)
			if path == "/v1/messages" {
				r.Header.Set("X-API-Key", "example")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			return w
		}
		for i := range publicDemoVisitorChanges {
			if i%60 == 59 {
				time.Sleep(time.Minute)
			}
			if w := call("192.0.2.1", "/portal/api/keys"); w.Code != 204 {
				t.Fatal(i, w.Code)
			}
		}
		time.Sleep(time.Minute)
		if w := call("192.0.2.1", "/portal/api/keys"); w.Code != 403 || !strings.Contains(w.Body.String(), demoFull) {
			t.Fatal(w.Code, w.Body.String())
		}
		if call("192.0.2.1", "/v1/messages").Code != 204 || call("192.0.2.2", "/portal/api/keys").Code != 204 {
			t.Fatal("the allowance of one visitor stopped a call or another visitor")
		}
	})
}
