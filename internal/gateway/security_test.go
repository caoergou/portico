package gateway

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
)

func init() {
	// Tests spin up local httptest upstream servers; keep loopback disabled by default in production builds.
	_ = os.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
}

func newSelfhostSecurityEnv(t *testing.T, publicURL string) (*Gateway, http.Handler, *http.Cookie, *http.Cookie) {
	t.Helper()
	dir := t.TempDir()
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile: "selfhost", PublicURL: publicURL,
		DatabasePath: filepath.Join(dir, "tollarch.db"),
		Users:        map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins", "eng"}}, "bob": {Name: "Bob", Groups: []string{"eng"}}},
		Keys: []config.Key{
			{Key: "alice-data-key-marker", User: "alice", Name: "alice-key"},
			{Key: "bob-data-key-marker", User: "bob", Name: "bob-key"},
		},
		Groups: map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}, "eng": {Allow: []string{"model:*", "mcp:*"}}},
		Plugins: []*manifest.Manifest{{
			ID: "model-mock", Kind: manifest.KindModel, Name: "Mock",
			Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"echo"},
			Upstream: manifest.Upstream{Protocol: "mock"},
		}},
		EnableExperimentalHub: true,
	})
	return g, g.Handler(), issueSessionCookie(t, g, "alice", time.Hour), issueSessionCookie(t, g, "bob", time.Hour)
}

func TestPlaneSplitCredentialMatrix(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, aliceCookie, bobCookie := newSelfhostSecurityEnv(t, publicURL)

	type credKind string
	const (
		credAnon           credKind = "anonymous"
		credMemberKey      credKind = "member_key"
		credAdminKey       credKind = "admin_key"
		credMemberCookie   credKind = "member_cookie"
		credAdminCookie    credKind = "admin_cookie"
		credAdminCookieKey credKind = "admin_cookie_plus_key"
		credXAPIKeyAdmin   credKind = "x_api_key_admin"
	)

	send := func(method, path, body string, cred credKind) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		switch cred {
		case credMemberKey:
			req.Header.Set("Authorization", "Bearer bob-data-key-marker")
		case credAdminKey:
			req.Header.Set("Authorization", "Bearer alice-data-key-marker")
		case credMemberCookie:
			req.Header.Set("Origin", publicURL)
			req.AddCookie(bobCookie)
		case credAdminCookie:
			req.Header.Set("Origin", publicURL)
			req.AddCookie(aliceCookie)
		case credAdminCookieKey:
			req.Header.Set("Origin", publicURL)
			req.AddCookie(aliceCookie)
			req.Header.Set("Authorization", "Bearer alice-data-key-marker")
		case credXAPIKeyAdmin:
			req.Header.Set("x-api-key", "alice-data-key-marker")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		g.Bus.Wait()
		return w
	}

	routes := []struct {
		method, path, body string
		plane              string
	}{
		{"GET", "/v1/models", "", "data"},
		{"POST", "/v1/chat/completions", `{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`, "data"},
		{"POST", "/v1/messages", `{"model":"mock/echo","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, "data"},
		{"POST", "/v1/responses", `{"model":"mock/echo","input":"hi"}`, "data"},
		{"POST", "/mcp", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, "data"},
		{"GET", "/portal/api/me", "", "portal"},
		{"GET", "/portal/api/keys", "", "portal"},
		{"POST", "/portal/api/keys", `{"name":"test"}`, "portal"},
		{"POST", "/portal/api/session/sign-out-others", `{}`, "portal"},
		{"GET", "/portal/api/sign-ins", "", "portal"},
		{"GET", "/portal/api/usage", "", "portal"},
		{"GET", "/portal/api/usage/daily", "", "portal"},
		{"GET", "/portal/api/requests", "", "portal"},
		{"PUT", "/portal/api/vault/unknown", `{"token":"x"}`, "portal"},
		{"GET", "/admin/api/channels", "", "admin"},
		{"GET", "/admin/api/plugins", "", "admin"},
		{"GET", "/admin/api/usage", "", "admin"},
		{"GET", "/admin/api/overview", "", "admin"},
		{"GET", "/admin/api/people", "", "admin"},
		{"GET", "/admin/api/people/bob/keys", "", "admin"},
		{"GET", "/admin/api/people/bob/sign-ins", "", "admin"},
		{"POST", "/admin/api/people/bob/sign-ins/missing/end", `{}`, "admin"},
		{"POST", "/admin/api/people/nonexistent/keys/missing/revoke", `{}`, "admin"},
		{"POST", "/admin/api/people/nonexistent/sign-out", `{}`, "admin"},
		{"POST", "/admin/api/people/nonexistent/offboard", "", "admin"},
		{"GET", "/admin/api/first-request", "", "admin"},
		{"GET", "/admin/api/audit", "", "admin"},
		{"GET", "/admin/api/audit.csv", "", "admin"},
	}

	creds := []credKind{credAnon, credMemberKey, credAdminKey, credXAPIKeyAdmin, credMemberCookie, credAdminCookie, credAdminCookieKey}
	for _, rt := range routes {
		for _, ck := range creds {
			t.Run(rt.method+"_"+rt.path+"_"+string(ck), func(t *testing.T) {
				beforeRows := len(mustLedgerRecent(t, g.Ledger, "", 100))
				w := send(rt.method, rt.path, rt.body, ck)
				switch rt.plane {
				case "data":
					if ck == credAnon || ck == credMemberCookie || ck == credAdminCookie {
						if w.Code != http.StatusUnauthorized {
							t.Fatalf("data plane %s %s with %s = %d, want 401 (%s)", rt.method, rt.path, ck, w.Code, w.Body.String())
						}
						if got := len(mustLedgerRecent(t, g.Ledger, "", 100)); got != beforeRows {
							t.Fatalf("rejected cookie request on data plane wrote %d ledger rows", got-beforeRows)
						}
					} else if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
						t.Fatalf("data plane %s %s with %s unexpectedly denied: %d %s", rt.method, rt.path, ck, w.Code, w.Body.String())
					}
				case "portal":
					switch ck {
					case credAnon:
						if w.Code != http.StatusUnauthorized {
							t.Fatalf("portal %s %s anonymous = %d, want 401", rt.method, rt.path, w.Code)
						}
					case credMemberKey, credAdminKey, credXAPIKeyAdmin, credAdminCookieKey:
						if w.Code != http.StatusForbidden {
							t.Fatalf("portal %s %s with %s = %d, want 403", rt.method, rt.path, ck, w.Code)
						}
					case credMemberCookie, credAdminCookie:
						if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
							t.Fatalf("portal %s %s with %s unexpectedly denied: %d %s", rt.method, rt.path, ck, w.Code, w.Body.String())
						}
					}
				case "admin":
					switch ck {
					case credAnon:
						if w.Code != http.StatusUnauthorized {
							t.Fatalf("admin %s %s anonymous = %d, want 401", rt.method, rt.path, w.Code)
						}
					case credMemberKey, credAdminKey, credXAPIKeyAdmin, credMemberCookie, credAdminCookieKey:
						if w.Code != http.StatusForbidden {
							t.Fatalf("admin %s %s with %s = %d, want 403", rt.method, rt.path, ck, w.Code)
						}
					case credAdminCookie:
						if w.Code == http.StatusUnauthorized || w.Code == http.StatusForbidden {
							t.Fatalf("admin %s %s with %s unexpectedly denied: %d %s", rt.method, rt.path, ck, w.Code, w.Body.String())
						}
					}
				}
			})
		}
	}

	// Cross-origin browser request to /mcp is rejected with 403.
	mcpReq := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
	mcpReq.Header.Set("Authorization", "Bearer bob-data-key-marker")
	mcpReq.Header.Set("Origin", "https://evil.example")
	mcpW := httptest.NewRecorder()
	h.ServeHTTP(mcpW, mcpReq)
	if mcpW.Code != http.StatusForbidden {
		t.Fatalf("cross-origin /mcp returned %d, want 403", mcpW.Code)
	}

	// Simultaneous valid key + admin cookie on /v1/chat/completions authenticates by key (bob), never cookie (alice).
	bothReq := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`))
	bothReq.Header.Set("Authorization", "Bearer bob-data-key-marker")
	bothReq.AddCookie(aliceCookie)
	bothW := httptest.NewRecorder()
	h.ServeHTTP(bothW, bothReq)
	g.Bus.Wait()
	if bothW.Code != http.StatusOK {
		t.Fatalf("key+cookie data plane returned %d: %s", bothW.Code, bothW.Body.String())
	}
	latest := mustLedgerRecent(t, g.Ledger, "", 1)
	if len(latest) != 1 || latest[0].User != "bob" {
		t.Fatalf("expected ledger attribution to bob's key, got %+v", latest)
	}
}

func TestCookieCSRFAndJSONEnforcement(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, aliceCookie, bobCookie := newSelfhostSecurityEnv(t, publicURL)

	// Create one key via valid same-origin JSON request so DELETE can be tested too.
	initReq := httptest.NewRequest("POST", "/portal/api/keys", strings.NewReader(`{"name":"seed"}`))
	initReq.Header.Set("Origin", publicURL)
	initReq.Header.Set("Sec-Fetch-Site", "same-origin")
	initReq.Header.Set("Content-Type", "application/json")
	initReq.AddCookie(bobCookie)
	initW := httptest.NewRecorder()
	h.ServeHTTP(initW, initReq)
	if initW.Code != http.StatusCreated {
		t.Fatalf("seed key failed: %d %s", initW.Code, initW.Body.String())
	}
	var seed struct {
		Meta struct{ ID string } `json:"meta"`
	}
	_ = json.Unmarshal(initW.Body.Bytes(), &seed)

	// OPTIONS preflight must never emit Access-Control-* headers.
	optReq := httptest.NewRequest("OPTIONS", "/portal/api/keys", nil)
	optReq.Header.Set("Origin", "https://evil.example")
	optW := httptest.NewRecorder()
	h.ServeHTTP(optW, optReq)
	for name := range optW.Header() {
		if strings.HasPrefix(strings.ToLower(name), "access-control-") {
			t.Fatalf("unexpected CORS header %s on OPTIONS", name)
		}
	}

	applyHeaders := func(req *http.Request, hdrs http.Header) {
		for k, vals := range hdrs {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
	}

	csrfCases := []struct {
		name       string
		headers    http.Header
		wantStatus int
	}{
		{"missing_origin_and_sec_fetch", http.Header{"Content-Type": {"application/json"}}, http.StatusForbidden},
		{"matching_referer_only", http.Header{"Referer": {publicURL + "/portal"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"cross_referer_only", http.Header{"Referer": {"https://evil.example/form.html"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"cross_origin_header", http.Header{"Origin": {"https://evil.example"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"null_origin", http.Header{"Origin": {"null"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"multi_value_origin", http.Header{"Origin": {publicURL, publicURL}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"multi_value_origin_mixed", http.Header{"Origin": {publicURL, "https://evil.example"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"sec_fetch_cross_site", http.Header{"Sec-Fetch-Site": {"cross-site"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"sec_fetch_same_site", http.Header{"Sec-Fetch-Site": {"same-site"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"origin_with_cross_site", http.Header{"Origin": {publicURL}, "Sec-Fetch-Site": {"cross-site"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"origin_with_same_site", http.Header{"Origin": {publicURL}, "Sec-Fetch-Site": {"same-site"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"sec_fetch_none_without_origin", http.Header{"Sec-Fetch-Site": {"none"}, "Content-Type": {"application/json"}}, http.StatusForbidden},
		{"form_urlencoded", http.Header{"Origin": {publicURL}, "Content-Type": {"application/x-www-form-urlencoded"}}, http.StatusUnsupportedMediaType},
		{"text_plain", http.Header{"Origin": {publicURL}, "Content-Type": {"text/plain"}}, http.StatusUnsupportedMediaType},
		{"missing_content_type", http.Header{"Origin": {publicURL}}, http.StatusUnsupportedMediaType},
		{"sec_fetch_same_origin_non_json", http.Header{"Sec-Fetch-Site": {"same-origin"}, "Content-Type": {"text/plain"}}, http.StatusUnsupportedMediaType},
	}

	for _, tc := range csrfCases {
		t.Run(tc.name, func(t *testing.T) {
			beforeKeys := len(g.Access.ListKeys("bob"))
			// 1) POST /portal/api/keys
			r1 := httptest.NewRequest("POST", "/portal/api/keys", strings.NewReader(`{"name":"csrf"}`))
			r1.AddCookie(bobCookie)
			applyHeaders(r1, tc.headers)
			w1 := httptest.NewRecorder()
			h.ServeHTTP(w1, r1)
			if w1.Code != tc.wantStatus || len(g.Access.ListKeys("bob")) != beforeKeys {
				t.Fatalf("POST /portal/api/keys got %d (keys=%d), want %d", w1.Code, len(g.Access.ListKeys("bob")), tc.wantStatus)
			}

			// 2) DELETE /portal/api/keys/{id}
			r2 := httptest.NewRequest("DELETE", "/portal/api/keys/"+seed.Meta.ID, nil)
			r2.AddCookie(bobCookie)
			applyHeaders(r2, tc.headers)
			w2 := httptest.NewRecorder()
			h.ServeHTTP(w2, r2)
			if w2.Code != tc.wantStatus || len(g.Access.ListKeys("bob")) != beforeKeys {
				t.Fatalf("DELETE /portal/api/keys got %d (keys=%d), want %d", w2.Code, len(g.Access.ListKeys("bob")), tc.wantStatus)
			}

			// 3) POST /admin/api/people/bob/offboard (无 body 管理员写操作)
			r3 := httptest.NewRequest("POST", "/admin/api/people/bob/offboard", nil)
			r3.AddCookie(aliceCookie)
			applyHeaders(r3, tc.headers)
			w3 := httptest.NewRecorder()
			h.ServeHTTP(w3, r3)
			if w3.Code != tc.wantStatus {
				t.Fatalf("POST offboard got %d, want %d", w3.Code, tc.wantStatus)
			}
			if _, off := g.Access.Disabled("bob"); off {
				t.Fatal("bob was offboarded despite CSRF/media-type failure")
			}

			// 4) 已登录会话的 POST /auth/logout 必须拒绝且不得清除会话 cookie
			r4 := httptest.NewRequest("POST", "/auth/logout", nil)
			r4.AddCookie(bobCookie)
			applyHeaders(r4, tc.headers)
			w4 := httptest.NewRecorder()
			h.ServeHTTP(w4, r4)
			if w4.Code != tc.wantStatus {
				t.Fatalf("authenticated logout got %d, want %d", w4.Code, tc.wantStatus)
			}
			if len(w4.Result().Cookies()) != 0 {
				t.Fatalf("rejected logout unexpectedly set cookies: %+v", w4.Result().Cookies())
			}
			meReq := httptest.NewRequest("GET", "/portal/api/me", nil)
			meReq.AddCookie(bobCookie)
			meW := httptest.NewRecorder()
			h.ServeHTTP(meW, meReq)
			if meW.Code != http.StatusOK {
				t.Fatalf("session invalidated after rejected logout: GET /portal/api/me = %d", meW.Code)
			}

			// 5) POST /portal/api/session/sign-out-others 必须拒绝、不下发新 Cookie 且携带请求 ID 与 no-store
			beforeVer, _ := g.Access.SQLiteStore().SessionVersion(context.Background(), "bob")
			r5 := httptest.NewRequest("POST", "/portal/api/session/sign-out-others", strings.NewReader(`{}`))
			r5.AddCookie(bobCookie)
			applyHeaders(r5, tc.headers)
			w5 := httptest.NewRecorder()
			h.ServeHTTP(w5, r5)
			if w5.Code != tc.wantStatus || w5.Header().Get("X-Tollarch-Request-Id") == "" || w5.Header().Get("Cache-Control") != "no-store" || len(w5.Result().Cookies()) != 0 {
				t.Fatalf("sign-out-others got %d reqID=%q cc=%q cookies=%d, want %d", w5.Code, w5.Header().Get("X-Tollarch-Request-Id"), w5.Header().Get("Cache-Control"), len(w5.Result().Cookies()), tc.wantStatus)
			}
			afterVer, _ := g.Access.SQLiteStore().SessionVersion(context.Background(), "bob")
			if afterVer != beforeVer {
				t.Fatalf("rejected sign-out-others changed session version: %q -> %q", beforeVer, afterVer)
			}

			// 6) POST /admin/api/people/bob/keys/{id}/revoke 必须拒绝、携带 no-store 且不得吊销密钥
			r6 := httptest.NewRequest("POST", "/admin/api/people/bob/keys/"+seed.Meta.ID+"/revoke", strings.NewReader(`{}`))
			r6.AddCookie(aliceCookie)
			applyHeaders(r6, tc.headers)
			w6 := httptest.NewRecorder()
			h.ServeHTTP(w6, r6)
			if w6.Code != tc.wantStatus || w6.Header().Get("X-Tollarch-Request-Id") == "" || w6.Header().Get("Cache-Control") != "no-store" || len(g.Access.ListKeys("bob")) != beforeKeys {
				t.Fatalf("admin revoke key got %d reqID=%q cc=%q keys=%d, want %d", w6.Code, w6.Header().Get("X-Tollarch-Request-Id"), w6.Header().Get("Cache-Control"), len(g.Access.ListKeys("bob")), tc.wantStatus)
			}

			// 7) POST /admin/api/people/bob/sign-out 必须拒绝、携带 no-store 且不得推进会话版本号
			r7 := httptest.NewRequest("POST", "/admin/api/people/bob/sign-out", strings.NewReader(`{}`))
			r7.AddCookie(aliceCookie)
			applyHeaders(r7, tc.headers)
			w7 := httptest.NewRecorder()
			h.ServeHTTP(w7, r7)
			if w7.Code != tc.wantStatus || w7.Header().Get("X-Tollarch-Request-Id") == "" || w7.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("admin sign-out got %d reqID=%q cc=%q, want %d", w7.Code, w7.Header().Get("X-Tollarch-Request-Id"), w7.Header().Get("Cache-Control"), tc.wantStatus)
			}
			afterAdminVer, _ := g.Access.SQLiteStore().SessionVersion(context.Background(), "bob")
			if afterAdminVer != beforeVer {
				t.Fatalf("rejected admin sign-out changed session version: %q -> %q", beforeVer, afterAdminVer)
			}
		})
	}
}

// doJarRequest 使用同一个浏览器 cookie jar 发送请求并回写响应的 Set-Cookie。
func doJarRequest(t *testing.T, h http.Handler, jar http.CookieJar, baseURL, method, path, body string, headers http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, baseURL+path, strings.NewReader(body))
	for _, c := range jar.Cookies(req.URL) {
		req.AddCookie(c)
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if cookies := w.Result().Cookies(); len(cookies) > 0 {
		jar.SetCookies(req.URL, cookies)
	}
	return w
}

func TestCookieCSRFPositiveAndLogoutMatrix(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, aliceCookie, _ := newSelfhostSecurityEnv(t, publicURL)
	parsedBase, err := url.Parse(publicURL)
	if err != nil {
		t.Fatal(err)
	}

	// 验证四组有效同源证明在同一浏览器 cookie jar 下均允许写操作与登出，并真正移除原会话 cookie。
	validProofs := []struct {
		name    string
		headers http.Header
	}{
		{"origin_and_same_origin", http.Header{"Origin": {publicURL}, "Sec-Fetch-Site": {"same-origin"}, "Content-Type": {"application/json"}}},
		{"origin_and_none", http.Header{"Origin": {publicURL}, "Sec-Fetch-Site": {"none"}, "Content-Type": {"application/json"}}},
		{"origin_only", http.Header{"Origin": {publicURL}, "Content-Type": {"application/json"}}},
		{"sec_fetch_same_origin_only", http.Header{"Sec-Fetch-Site": {"same-origin"}, "Content-Type": {"application/json"}}},
	}

	for _, tc := range validProofs {
		t.Run(tc.name, func(t *testing.T) {
			jar, err := cookiejar.New(nil)
			if err != nil {
				t.Fatal(err)
			}
			// 1) 登录签发会话并写入浏览器 cookie jar，核验登录态有效
			loginW := httptest.NewRecorder()
			setSession(g, loginW, "bob", time.Hour)
			issued := loginW.Result().Cookies()
			if len(issued) == 0 || issued[0].Value == "" {
				t.Fatalf("expected non-empty session cookie on sign-in, got %+v", issued)
			}
			origSessionName := issued[0].Name
			jar.SetCookies(parsedBase, issued)
			if beforeW := doJarRequest(t, h, jar, publicURL, "GET", "/portal/api/me", "", nil); beforeW.Code != http.StatusOK {
				t.Fatalf("signed-in GET /portal/api/me got %d, want 200", beforeW.Code)
			}

			// 2) 使用同一 cookie jar 创建个人密钥
			if createW := doJarRequest(t, h, jar, publicURL, "POST", "/portal/api/keys", `{"name":"`+tc.name+`"}`, tc.headers); createW.Code != http.StatusCreated {
				t.Fatalf("POST /portal/api/keys got %d, want 201 (%s)", createW.Code, createW.Body.String())
			}

			// 3) 使用同一 cookie jar 执行合法登出，校验原会话 cookie 从 jar 中彻底消失且后续 /portal/api/me 返回 401
			if logoutW := doJarRequest(t, h, jar, publicURL, "POST", "/auth/logout", `{}`, tc.headers); logoutW.Code != http.StatusNoContent {
				t.Fatalf("authenticated logout got %d, want 204 (%s)", logoutW.Code, logoutW.Body.String())
			}
			for _, remaining := range jar.Cookies(parsedBase) {
				if remaining.Name == origSessionName {
					t.Fatalf("original session cookie %q survived in cookie jar after logout: %+v", origSessionName, remaining)
				}
			}
			if afterW := doJarRequest(t, h, jar, publicURL, "GET", "/portal/api/me", "", nil); afterW.Code != http.StatusUnauthorized {
				t.Fatalf("GET /portal/api/me with same cookie jar after logout got %d, want 401", afterW.Code)
			}
		})
	}

	// 无 body 写操作携带有效同源与 JSON 媒体类型成功。
	offboardReq := httptest.NewRequest("POST", "/admin/api/people/bob/offboard", nil)
	offboardReq.Header.Set("Sec-Fetch-Site", "same-origin")
	offboardReq.Header.Set("Content-Type", "application/json")
	offboardReq.AddCookie(aliceCookie)
	offboardW := httptest.NewRecorder()
	h.ServeHTTP(offboardW, offboardReq)
	if offboardW.Code != http.StatusOK {
		t.Fatalf("same-origin bodyless offboard failed: %d %s", offboardW.Code, offboardW.Body.String())
	}

	// 未认证的 POST /auth/logout 不带来源头与媒体类型仍返回 204。
	anonLogout := httptest.NewRequest("POST", "/auth/logout", nil)
	anonW := httptest.NewRecorder()
	h.ServeHTTP(anonW, anonLogout)
	if anonW.Code != http.StatusNoContent {
		t.Fatalf("unauthenticated logout got %d, want 204", anonW.Code)
	}
}

func TestBearerAndMCPOriginRules(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, _, _ := newSelfhostSecurityEnv(t, publicURL)

	// 数据面 Bearer API key 请求不带 Origin 头仍可正常工作。
	chatReq := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`))
	chatReq.Header.Set("Authorization", "Bearer bob-data-key-marker")
	chatReq.Header.Set("Content-Type", "application/json")
	chatW := httptest.NewRecorder()
	h.ServeHTTP(chatW, chatReq)
	g.Bus.Wait()
	if chatW.Code != http.StatusOK {
		t.Fatalf("Bearer /v1/chat/completions without Origin got %d, want 200 (%s)", chatW.Code, chatW.Body.String())
	}

	// /mcp 独立 Origin 规则：无 Origin 放行；带 Origin 时复用严格同源判定。
	mcpCases := []struct {
		name       string
		headers    http.Header
		wantStatus int
	}{
		{"no_origin", http.Header{}, http.StatusOK},
		{"same_origin", http.Header{"Origin": {publicURL}}, http.StatusOK},
		{"same_origin_and_same_origin_fetch", http.Header{"Origin": {publicURL}, "Sec-Fetch-Site": {"same-origin"}}, http.StatusOK},
		{"cross_origin", http.Header{"Origin": {"https://evil.example"}}, http.StatusForbidden},
		{"multi_value_origin", http.Header{"Origin": {publicURL, "https://evil.example"}}, http.StatusForbidden},
		{"origin_with_cross_site_fetch", http.Header{"Origin": {publicURL}, "Sec-Fetch-Site": {"cross-site"}}, http.StatusForbidden},
	}
	for _, tc := range mcpCases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize"}`))
			req.Header.Set("Authorization", "Bearer bob-data-key-marker")
			req.Header.Set("Content-Type", "application/json")
			for k, vals := range tc.headers {
				for _, v := range vals {
					req.Header.Add(k, v)
				}
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("/mcp %s got %d, want %d (%s)", tc.name, w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}

func TestServerLimitsAndBodyCap(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, _, bobCookie := newSelfhostSecurityEnv(t, publicURL)

	srv := g.NewHTTPServer(":0")
	if srv.ReadHeaderTimeout != DefaultReadHeaderTimeout || srv.ReadTimeout != DefaultReadTimeout ||
		srv.IdleTimeout != DefaultIdleTimeout || srv.MaxHeaderBytes != DefaultMaxHeaderBytes || srv.WriteTimeout != 0 {
		t.Fatalf("unexpected HTTP server timeouts: %+v", srv)
	}
	if srv.Protocols == nil || !srv.Protocols.HTTP1() || !srv.Protocols.HTTP2() || !srv.Protocols.UnencryptedHTTP2() {
		t.Fatalf("unexpected HTTP server protocols: %+v", srv.Protocols)
	}

	oversized := `{"name":"` + strings.Repeat("x", 80<<10) + `"}`
	req := httptest.NewRequest("POST", "/portal/api/keys", strings.NewReader(oversized))
	req.Header.Set("Origin", publicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(bobCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized key create returned %d, want 413 (%s)", w.Code, w.Body.String())
	}
}

func TestMetricsIsolation(t *testing.T) {
	g, h, _, bobCookie := newSelfhostSecurityEnv(t, "https://portal.example.test")

	scrape := func(remoteAddr string, headers map[string]string, cookie *http.Cookie) int {
		req := httptest.NewRequest("GET", "/metrics", nil)
		req.RemoteAddr = remoteAddr
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}

	t.Setenv("TOLLARCH_METRICS_TOKEN", "")
	if code := scrape("203.0.113.10:54321", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("non-loopback /metrics without token = %d, want 401", code)
	}
	if code := scrape("127.0.0.1:54321", map[string]string{"X-Forwarded-For": "203.0.113.10"}, nil); code != http.StatusForbidden {
		t.Fatalf("forwarded /metrics without token = %d, want 403", code)
	}
	if code := scrape("127.0.0.1:54321", map[string]string{"Authorization": "Bearer bob-data-key-marker"}, nil); code != http.StatusForbidden {
		t.Fatalf("member key on /metrics = %d, want 403", code)
	}
	if code := scrape("127.0.0.1:54321", nil, bobCookie); code != http.StatusForbidden {
		t.Fatalf("member cookie on /metrics = %d, want 403", code)
	}
	if code := scrape("127.0.0.1:54321", nil, nil); code != http.StatusOK {
		t.Fatalf("direct loopback /metrics = %d, want 200", code)
	}

	t.Setenv("TOLLARCH_METRICS_TOKEN", "metrics-bearer-marker")
	if code := scrape("127.0.0.1:54321", nil, nil); code != http.StatusUnauthorized {
		t.Fatalf("missing metrics bearer token = %d, want 401", code)
	}
	if code := scrape("127.0.0.1:54321", map[string]string{"Authorization": "Bearer wrong-token"}, nil); code != http.StatusForbidden {
		t.Fatalf("wrong metrics bearer token = %d, want 403", code)
	}
	if code := scrape("203.0.113.10:54321", map[string]string{"Authorization": "Bearer metrics-bearer-marker"}, nil); code != http.StatusOK {
		t.Fatalf("valid metrics bearer token = %d, want 200", code)
	}
	_ = g
}

func TestHelmDefaultValuesNoDemoCredentials(t *testing.T) {
	valuesPath := filepath.Join("..", "..", "deploy", "helm", "tollarch", "values.yaml")
	notesPath := filepath.Join("..", "..", "deploy", "helm", "tollarch", "templates", "NOTES.txt")

	rawValues, err := os.ReadFile(valuesPath)
	if err != nil {
		t.Fatal(err)
	}
	rawNotes, err := os.ReadFile(notesPath)
	if err != nil {
		t.Fatal(err)
	}
	combined := string(rawValues) + "\n" + string(rawNotes)
	for _, forbidden := range []string{"pk-alice-demo", "pk-bob-demo", "pk-carol-demo", "issuer: mock", "demo-plugins", "Alice Admin", "Bob Builder"} {
		if strings.Contains(combined, forbidden) {
			t.Fatalf("production Helm defaults contain demo artifact %q", forbidden)
		}
	}

	var chart struct {
		PublicURL string `yaml:"publicURL"`
		MockMCP   struct {
			Enabled bool `yaml:"enabled"`
		} `yaml:"mockMcp"`
		Metrics struct {
			PodAnnotations bool `yaml:"podAnnotations"`
		} `yaml:"metrics"`
		Persistence struct {
			Enabled bool `yaml:"enabled"`
		} `yaml:"persistence"`
		Config string `yaml:"config"`
	}
	if err := yaml.Unmarshal(rawValues, &chart); err != nil {
		t.Fatal(err)
	}
	if chart.MockMCP.Enabled || chart.PublicURL != "" || !chart.Persistence.Enabled {
		t.Fatalf("unexpected Helm defaults: mockMcp=%v publicURL=%q persistence=%v", chart.MockMCP.Enabled, chart.PublicURL, chart.Persistence.Enabled)
	}

	cfgPath := filepath.Join(t.TempDir(), "tollarch.yaml")
	if err := os.WriteFile(cfgPath, []byte(chart.Config), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"TOLLARCH_PUBLIC_URL", "TOLLARCH_OIDC_ISSUER", "TOLLARCH_OIDC_CLIENT_ID", "TOLLARCH_OIDC_CLIENT_SECRET", "TOLLARCH_SESSION_SECRET"} {
		t.Setenv(env, "")
	}
	if _, err := config.Load(cfgPath); err == nil {
		t.Fatal("default Helm config loaded without required OIDC/session secrets")
	}

	t.Setenv("TOLLARCH_PUBLIC_URL", "https://tollarch.example.com")
	t.Setenv("TOLLARCH_OIDC_ISSUER", "https://idp.example.com")
	t.Setenv("TOLLARCH_OIDC_CLIENT_ID", "tollarch-client")
	t.Setenv("TOLLARCH_OIDC_CLIENT_SECRET", "oidc-secret-marker")
	t.Setenv("TOLLARCH_SESSION_SECRET", strings.Repeat("k", 32))
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("valid selfhost Helm config failed to load: %v", err)
	}
	if loaded.Profile != "selfhost" || len(loaded.Keys) != 0 || len(loaded.Users) != 0 {
		t.Fatalf("unexpected loaded Helm config: %+v", loaded)
	}
}

func TestPortalTryAndSkillsRoutesPreservePlaneSplitAndCSRF(t *testing.T) {
	const publicURL = "https://portal.example.test"
	dir := t.TempDir()
	pluginDir := filepath.Join(dir, "plugins")
	skillDir := filepath.Join(pluginDir, "sk", "demo")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	respUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"resp-ok","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":3}}`)
	}))
	defer respUp.Close()

	write(filepath.Join(skillDir, "SKILL.md"), "---\nname: demo-skill\ndescription: Demo\n---\n# Demo\n")
	write(filepath.Join(skillDir, "notes.md"), "portal notes\n")
	write(filepath.Join(pluginDir, "skill.yaml"), "id: skill-demo\nkind: skill\nname: Demo skill\npath: sk/demo\n")
	write(filepath.Join(pluginDir, "model.yaml"), "id: model-mock\nkind: model\nname: Mock\ncatalog: { provider: mock }\nmodels: [echo]\nupstream: { protocol: mock }\n")
	write(filepath.Join(pluginDir, "model-resp.yaml"), "id: model-resp\nkind: model\nname: Mock Responses\ncatalog: { provider: mock }\nmodels: [resp]\nupstream: { url: \""+respUp.URL+"/v1\", protocol: openai-responses }\n")
	write(filepath.Join(pluginDir, "search.yaml"), "id: search-mock\nkind: tool\ncategory: web-search@1\nadapter: mock-search\n")
	write(filepath.Join(pluginDir, "image.yaml"), "id: image-mock\nkind: tool\ncategory: image-generation@1\nadapter: mock-image\n")

	plugins, err := manifest.LoadDirs([]string{pluginDir})
	if err != nil {
		t.Fatal(err)
	}
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile: "selfhost", PublicURL: publicURL,
		DatabasePath: filepath.Join(dir, "tollarch.db"),
		Users:        map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}},
		Keys:         []config.Key{{Key: "bob-data-key-marker", User: "bob", Name: "bob-key"}},
		Groups:       map[string]config.Group{"eng": {Allow: []string{"*"}}},
		Plugins:      plugins, EnableExperimentalHub: true,
	})
	h := g.Handler()
	bobCookie := issueSessionCookie(t, g, "bob", time.Hour)

	doReq := func(method, path, body, origin, contentType string, cookie *http.Cookie, bearer string) *httptest.ResponseRecorder {
		var rd *strings.Reader
		if body != "" {
			rd = strings.NewReader(body)
		} else {
			rd = strings.NewReader("")
		}
		req := httptest.NewRequest(method, path, rd)
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Positive: authenticated portal session cookie can exercise all /portal/api/try/* and /portal/api/skills/* endpoints.
	for _, tc := range []struct {
		method string
		path   string
		body   string
	}{
		{"POST", "/portal/api/try/chat/completions", `{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`},
		{"POST", "/portal/api/try/responses", `{"model":"mock/resp","input":"hi"}`},
		{"POST", "/portal/api/try/messages", `{"model":"mock/echo","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`},
		{"POST", "/portal/api/try/search", `{"query":"tollarch"}`},
		{"POST", "/portal/api/try/images/generations", `{"prompt":"tollarch"}`},
		{"GET", "/portal/api/skills/demo-skill", ""},
		{"GET", "/portal/api/skills/demo-skill/files/notes.md", ""},
	} {
		ct := ""
		org := ""
		if tc.method == http.MethodPost {
			ct = "application/json"
			org = publicURL
		}
		rec := doReq(tc.method, tc.path, tc.body, org, ct, bobCookie, "")
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s with portal cookie returned %d, want 200 (%s)", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Negative: CSRF cross-origin & non-JSON rejected; data key rejected on /portal/api/*; cookie still rejected on /v1/*.
	if rec := doReq("POST", "/portal/api/try/chat/completions", `{"model":"mock/echo"}`, "https://evil.example", "application/json", bobCookie, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin portal try returned %d, want 403", rec.Code)
	}
	if rec := doReq("POST", "/portal/api/try/chat/completions", `{"model":"mock/echo"}`, publicURL, "text/plain", bobCookie, ""); rec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-JSON portal try returned %d, want 415", rec.Code)
	}
	if rec := doReq("POST", "/portal/api/try/chat/completions", `{"model":"mock/echo"}`, "", "application/json", nil, "bob-data-key-marker"); rec.Code != http.StatusForbidden {
		t.Fatalf("data-plane key on portal try returned %d, want 403", rec.Code)
	}
	if rec := doReq("GET", "/portal/api/skills/demo-skill", "", "", "", nil, "bob-data-key-marker"); rec.Code != http.StatusForbidden {
		t.Fatalf("data-plane key on portal skill returned %d, want 403", rec.Code)
	}
	if rec := doReq("POST", "/portal/api/try/messages", `{"model":"mock/echo"}`, publicURL, "application/json", nil, ""); rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), `"authentication_error"`) {
		t.Fatalf("unauthenticated /portal/api/try/messages returned %d body=%s", rec.Code, rec.Body.String())
	}
	if rec := doReq("POST", "/v1/chat/completions", `{"model":"mock/echo"}`, publicURL, "application/json", bobCookie, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("portal cookie on /v1/chat/completions returned %d, want 401", rec.Code)
	}

	// Positive: body limit on /portal/api/try/chat/completions matches /v1/chat/completions (allows >64 KiB model payload).
	bigMsg := strings.Repeat("a", 80<<10)
	if rec := doReq("POST", "/portal/api/try/chat/completions", `{"model":"mock/echo","messages":[{"role":"user","content":"`+bigMsg+`"}]}`, publicURL, "application/json", bobCookie, ""); rec.Code != http.StatusOK {
		t.Fatalf("80 KiB /portal/api/try/chat/completions returned %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestAdminCredentialBoundary(t *testing.T) {
	const origin = "https://portal.example.test"
	for _, tc := range []struct {
		name, profile    string
		configuredStatus int
	}{
		{"demo", "", http.StatusOK},
		{"selfhost", "selfhost", http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, _, admin, member := newSelfhostSecurityEnv(t, origin)
			t.Cleanup(func() { _ = g.Access.Close() })
			g.Cfg.Profile = tc.profile
			h := g.Handler()
			// Use the configured key's owner and display name. Neither identifies a credential.
			personal, _, err := g.Access.CreateKey("alice", "alice-key")
			if err != nil {
				t.Fatal(err)
			}
			memberKey, _, err := g.Access.CreateKey("bob", "portal")
			if err != nil {
				t.Fatal(err)
			}
			request := func(method, path, body, header, value string, cookie *http.Cookie, want int) {
				t.Helper()
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.Header.Set("Origin", origin)
				r.Header.Set("Content-Type", "application/json")
				if header != "" {
					r.Header.Set(header, value)
				}
				if cookie != nil {
					r.AddCookie(cookie)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				if w.Code != want {
					t.Errorf("%s %s header=%s session=%t: got %d, want %d", method, path, header, cookie != nil, w.Code, want)
				}
				if want >= 400 && w.Header().Get("X-Tollarch-Request-Id") == "" {
					t.Errorf("%s %s missing request ID on refusal", method, path)
				}
			}

			for _, path := range []string{"/admin/api/plugins", "/admin/api/proxies"} {
				request("GET", path, "", "", "", nil, 401)
				request("GET", path, "", "", "", member, 403)
				request("GET", path, "", "", "", admin, 200)
				request("GET", path, "", "Authorization", "Bearer "+memberKey, nil, 403)
				request("GET", path, "", "Authorization", "Bearer "+personal, nil, 403)
				request("GET", path, "", "X-API-Key", personal, admin, 403)
				request("GET", path, "", "X-Goog-Api-Key", personal, nil, 403)
				request("GET", path, "", "Authorization", "Bearer alice-data-key-marker", nil, tc.configuredStatus)
			}
			for _, path := range []string{"/admin/api/limits/settings", "/admin/api/service-accounts", "/admin/api/stats/routing", "/admin/api/people/bob/keys", "/admin/api/settings/member-visibility"} {
				request("GET", path, "", "Authorization", "Bearer "+personal, nil, 403)
				request("GET", path, "", "Authorization", "Bearer alice-data-key-marker", nil, 403)
			}

			counts := func() (int, int) {
				t.Helper()
				events, err := g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{})
				if err != nil {
					t.Fatal(err)
				}
				return len(g.proxyProfiles()), len(events)
			}
			before, audits := counts()
			const proxy = `{"name":"test","scheme":"http","address":"proxy.example.test:8080"}`
			request("POST", "/admin/api/proxies", proxy, "Authorization", "Bearer "+personal, nil, 403)
			if n, a := counts(); n != before || a != audits {
				t.Fatal("rejected key changed proxy configuration or audit log")
			}
			request("POST", "/admin/api/proxies", proxy, "", "", admin, 201)
			if n, a := counts(); n != before+1 || a != audits+1 {
				t.Fatal("admin session did not create one proxy and one audit event")
			}
			request("POST", "/v1/chat/completions", `{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`, "Authorization", "Bearer "+personal, nil, 200)
		})
	}
}

func TestPersonalKeyMemberReadEndpointsSelfhost(t *testing.T) {
	const publicURL = "https://portal.example.test"
	g, h, aliceCookie, _ := newSelfhostSecurityEnv(t, publicURL)
	t.Cleanup(func() { _ = g.Access.Close() })

	bobPersonalKey, _, err := g.Access.CreateKey("bob", "bob-cli")
	if err != nil {
		t.Fatal(err)
	}
	alicePersonalKey, _, err := g.Access.CreateKey("alice", "alice-cli")
	if err != nil {
		t.Fatal(err)
	}

	call := func(method, path, body, bearer string, cookie *http.Cookie) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.Header.Set("Origin", publicURL)
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	// Read-only member endpoints used by `tollarch status`, `tollarch usage`, and `tollarch models`.
	for _, path := range []string{
		"/portal/api/me",
		"/portal/api/me/limits",
		"/portal/api/models",
		"/portal/api/slots",
		"/portal/api/usage",
		"/portal/api/usage/daily",
	} {
		for _, key := range []string{bobPersonalKey, alicePersonalKey} {
			w := call(http.MethodGet, path, "", key, nil)
			if w.Code != http.StatusOK {
				t.Fatalf("GET %s with personal key = %d, want 200 (%s)", path, w.Code, w.Body.String())
			}
			if path == "/portal/api/me" {
				var me struct {
					CanAdminister bool `json:"can_administer"`
				}
				if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil || me.CanAdminister {
					t.Fatalf("personal key on /portal/api/me must never grant can_administer=true: %s", w.Body.String())
				}
			}
		}
		// Mixed session cookie + personal key must remain rejected (403).
		if w := call(http.MethodGet, path, "", alicePersonalKey, aliceCookie); w.Code != http.StatusForbidden {
			t.Fatalf("GET %s with cookie+personal key = %d, want 403", path, w.Code)
		}
	}

	// Session-only portal write/key endpoints and all admin routes must still reject personal keys (403).
	for _, denied := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/portal/api/keys", ""},
		{http.MethodPost, "/portal/api/keys", `{"name":"x"}`},
		{http.MethodPost, "/portal/api/connect-codes", `{}`},
		{http.MethodPost, "/portal/api/cli-login/lookup", `{"code":"ZZZZ-ZZZZ"}`},
		{http.MethodPost, "/portal/api/cli-login/allow", `{"code":"ZZZZ-ZZZZ"}`},
		{http.MethodPost, "/portal/api/session/sign-out-others", `{}`},
		{http.MethodGet, "/portal/api/sign-ins", ""},
		{http.MethodPost, "/portal/api/sign-ins/missing/end", `{}`},
		{http.MethodGet, "/portal/api/requests", ""},
		{http.MethodPut, "/portal/api/vault/unknown", `{"token":"x"}`},
		{http.MethodGet, "/admin/api/channels", ""},
		{http.MethodGet, "/admin/api/people", ""},
		{http.MethodGet, "/admin/api/overview", ""},
	} {
		for _, key := range []string{bobPersonalKey, alicePersonalKey} {
			if w := call(denied.method, denied.path, denied.body, key, nil); w.Code != http.StatusForbidden {
				t.Fatalf("%s %s with personal key = %d, want 403 (%s)", denied.method, denied.path, w.Code, w.Body.String())
			}
		}
	}
}
