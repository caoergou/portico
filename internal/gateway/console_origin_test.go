package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestConsoleOriginMismatch(t *testing.T) {
	const expected = "https://portal.example.test"
	const alias = "https://old.example.test:8443"
	g, h, admin, member := newSelfhostSecurityEnv(t, expected)
	logs := captureLogsForTest(t)
	_, password, _, token := setupFixture(t)
	expectSetupStatus(t, setupSubmit(password, token, setupOrigin), http.StatusOK)
	g.PublicDemo = &PublicDemo{}
	demo := g.Handler()
	for _, tc := range []struct {
		name, method, path, want string
		handler                  http.Handler
		cookie                   *http.Cookie
	}{
		{"OIDC or key", "GET", "/auth/info", expected, h, nil},
		{"password form", "GET", "/auth/info", setupOrigin, password, nil},
		{"password submit", "POST", "/auth/password/login", setupOrigin, password, nil},
		{"demo role", "POST", "/auth/login?user=bob", expected, demo, nil},
		{"member write", "POST", "/portal/api/keys", expected, h, member},
		{"admin write", "POST", "/admin/api/channels", expected, h, admin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for lang, word := range map[string]string{"en": "public URL", "zh-CN": "对外地址"} {
				r := httptest.NewRequest(tc.method, alias+tc.path, strings.NewReader(`{"name":"body-marker"}`))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Accept-Language", lang)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
				if tc.method == "GET" {
					r.Header.Set("X-Tollarch-Console-Origin", alias)
				} else {
					r.Header.Set("Origin", alias)
				}
				if tc.cookie != nil {
					r.AddCookie(tc.cookie)
				}
				w := httptest.NewRecorder()
				tc.handler.ServeHTTP(w, r)
				body := readActionable(t, w, 403, "origin_mismatch")
				if body["type"] != "origin_mismatch" || body["expected_origin"] != tc.want ||
					!strings.Contains(body["message"].(string), word) || strings.Contains(w.Body.String(), alias) ||
					w.Header().Get("Set-Cookie") != "" || w.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("unexpected address diagnostic: %v %s", w.Header(), w.Body)
				}
				if matches := strings.Count(logs.String(), "expected_origin="+tc.want+" received_origin="+alias+" request_id="+body["request_id"].(string)); matches != 1 {
					t.Fatalf("want one diagnostic with request ID, got %d", matches)
				}
			}
		})
	}
	if strings.Contains(logs.String(), "body-marker") {
		t.Fatal("logged request body")
	}
}

func TestConsoleOriginNeverAuthorizes(t *testing.T) {
	const expected = "https://portal.example.test"
	const alias = "https://old.example.test"
	_, h, _, member := newSelfhostSecurityEnv(t, expected)
	logs := captureLogsForTest(t)
	for _, tc := range []struct {
		name         string
		origin, site []string
	}{
		{"foreign", []string{"https://other.example.test"}, nil},
		{"foreign with conflicting metadata", []string{"https://other.example.test"}, []string{"same-origin"}},
		{"null", []string{"null"}, nil},
		{"missing", nil, nil},
		{"repeated", []string{alias, alias}, nil},
		{"malformed", []string{alias + "/path?query=marker-secret"}, nil},
		{"cross site", []string{alias}, []string{"cross-site"}},
		{"same site", []string{alias}, []string{"same-site"}},
		{"none", []string{alias}, []string{"none"}},
		{"repeated site", []string{alias}, []string{"same-origin", "same-origin"}},
		{"right origin wrong site", []string{expected}, []string{"cross-site"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", alias+"/portal/api/keys", strings.NewReader("{}"))
			r.AddCookie(member)
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("X-Tollarch-Console-Origin", expected)
			r.Header["Origin"] = tc.origin
			r.Header["Sec-Fetch-Site"] = tc.site
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			readActionable(t, w, 403, "not_entitled")
			if strings.Contains(w.Body.String(), expected) || strings.Contains(w.Body.String(), "expected_origin") {
				t.Fatalf("unexpected disclosure: %s", w.Body)
			}
		})
	}
	if strings.Contains(logs.String(), "marker-secret") {
		t.Fatal("logged raw input")
	}
}

func TestConsoleOriginInfo(t *testing.T) {
	const expected = "https://portal.example.test"
	const alias = "http://localhost:8180"
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{Profile: "demo", PublicURL: expected})
	h := g.Handler()
	for _, tc := range []struct {
		name, address, origin, site string
		hints                       []string
		mismatch                    bool
	}{
		{"plain API read", alias, "", "", nil, false},
		{"default port", expected, "", "same-origin", []string{expected + ":443"}, false},
		{"local HTTP browser", alias, "", "", []string{alias}, true},
		{"TLS proxy", "http://team.example.test", "", "same-origin", []string{"https://team.example.test"}, true},
		{"conflicting origin", alias, expected, "same-origin", []string{alias}, false},
		{"foreign", expected, alias, "cross-site", []string{alias}, false},
		{"no source proof", expected, "", "", []string{alias}, false},
		{"conflicting protocol", expected, "", "", []string{"http://portal.example.test"}, false},
		{"double hint", alias, "", "", []string{alias, alias}, false},
		{"invalid hint", alias, "", "", []string{"http://user:marker@localhost:8180"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", tc.address+"/auth/info", nil)
			if tc.origin != "" {
				r.Header.Set("Origin", tc.origin)
			}
			if tc.site != "" {
				r.Header.Set("Sec-Fetch-Site", tc.site)
			}
			for _, hint := range tc.hints {
				r.Header.Add("X-Tollarch-Console-Origin", hint)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if tc.mismatch {
				if body := readActionable(t, w, 403, "origin_mismatch"); body["expected_origin"] != expected {
					t.Fatal("missing public address")
				}
			} else if w.Code != 200 || strings.Contains(w.Body.String(), expected) || strings.Contains(w.Body.String(), "expected_origin") {
				t.Fatalf("changed auth method response: %d %s", w.Code, w.Body)
			}
		})
	}
}
