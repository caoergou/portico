package gateway

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
)

func TestGatewayOIDCGroupLogin(t *testing.T) {
	e := setup(t)
	t.Cleanup(func() { _ = e.g.Access.Close() })
	state := filepath.Join(t.TempDir(), "tollarch.db")
	if err := e.g.Access.UseStore(state); err != nil {
		t.Fatal(err)
	}
	e.g.Cfg.Profile = "selfhost"
	e.g.Cfg.OIDC = &config.OIDC{UserClaim: "en_name", GroupsClaim: "groups", GroupMap: map[string]string{"employee": "staff", "team_owner": "owners"}, AdminGroups: []string{"platform_admin"}}
	e.g.Cfg.Groups["staff"] = config.Group{Allow: []string{"model:mock/echo"}}
	e.g.Cfg.Groups["owners"] = config.Group{Admin: true}
	mgr, sign := groupLoginIDP(t, e.g.Cfg.PublicURL, e.g.Cfg.OIDC.UserClaim)
	mgr.UseSessions(e.g.Access.SQLiteStore().Session)
	e.g.Auth = mgr
	handler := e.requestHandler()

	login := func(t *testing.T, groups any, present bool) *http.Cookie {
		t.Helper()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
		loc, err := url.Parse(w.Header().Get("Location"))
		if err != nil || w.Code != http.StatusFound || len(w.Result().Cookies()) != 1 {
			t.Fatalf("unexpected authorize response: %d, %v", w.Code, err)
		}
		sign(loc.Query().Get("nonce"), groups, present)
		r := httptest.NewRequest(http.MethodGet, "/auth/callback?code=fake&state="+url.QueryEscape(loc.Query().Get("state")), nil)
		r.AddCookie(w.Result().Cookies()[0])
		w = httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusFound || w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("unexpected callback response: %d", w.Code)
		}
		for _, c := range w.Result().Cookies() {
			if c.Name == "tollarch_session" && c.Value != "" {
				return c
			}
		}
		t.Fatal("callback issued no session")
		return nil
	}
	call := func(t *testing.T, method, path, body, key string, cookie *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, e.g.Cfg.PublicURL+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", e.g.Cfg.PublicURL)
		if cookie != nil {
			r.AddCookie(cookie)
		}
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d", method, path, w.Code, want)
		}
		return w
	}
	var key, adminKey struct{ Key string }
	const overview = "/admin/api/overview"
	const chat = "/v1/chat/completions"
	const prompt = `{"model":"mock/echo","messages":[{"role":"user","content":"fixture"}]}`
	createKey := func(t *testing.T, session *http.Cookie, result *struct{ Key string }) {
		t.Helper()
		w := call(t, http.MethodPost, "/portal/api/keys", `{"name":"fixture"}`, "", session, http.StatusCreated)
		if err := json.Unmarshal(w.Body.Bytes(), result); err != nil || result.Key == "" {
			t.Fatal("key was not issued")
		}
	}
	var admin *http.Cookie
	if !t.Run("first_login_group", func(t *testing.T) {
		first := login(t, []string{"employee"}, true)
		if got := mgr.SessionUser(httptestRequestWithCookie(first)); got != "fixture-member" {
			t.Fatal("session did not use en_name")
		}
		createKey(t, first, &key)
		call(t, http.MethodPost, chat, prompt, key.Key, nil, http.StatusOK)
	}) {
		return
	}
	if !t.Run("admin_from_group", func(t *testing.T) {
		admin = login(t, []string{"employee", "platform_admin"}, true)
		call(t, http.MethodGet, overview, "", "", admin, http.StatusOK)
		createKey(t, admin, &adminKey)
		call(t, http.MethodGet, overview, "", adminKey.Key, nil, http.StatusForbidden)
		member := login(t, []string{"employee"}, true)
		call(t, http.MethodGet, overview, "", "", member, http.StatusForbidden)
		call(t, http.MethodPost, chat, prompt, key.Key, nil, http.StatusOK)
		admin = login(t, []string{"employee", "platform_admin"}, true)
	}) {
		return
	}
	t.Run("claim_missing_keeps", func(t *testing.T) {
		for _, session := range []*http.Cookie{login(t, nil, false), login(t, []any{"employee", nil}, true)} {
			call(t, http.MethodGet, overview, "", "", session, http.StatusOK)
			call(t, http.MethodPost, chat, prompt, key.Key, nil, http.StatusOK)
		}
	})
	t.Run("group_removed", func(t *testing.T) {
		next := login(t, []string{}, true)
		call(t, http.MethodGet, overview, "", "", next, http.StatusForbidden)
		call(t, http.MethodGet, overview, "", "", admin, http.StatusForbidden)
		call(t, http.MethodPost, chat, prompt, key.Key, nil, http.StatusForbidden)
	})
	t.Run("mapped_admin_group", func(t *testing.T) {
		session := login(t, []string{"team_owner"}, true)
		call(t, http.MethodGet, overview, "", "", session, http.StatusOK)
		var mappedKey struct{ Key string }
		createKey(t, session, &mappedKey)
		call(t, http.MethodGet, overview, "", mappedKey.Key, nil, http.StatusForbidden)
	})
	t.Run("config_narrowed_no_relogin", func(t *testing.T) {
		session := login(t, []string{"employee", "platform_admin"}, true)
		call(t, http.MethodGet, overview, "", "", session, http.StatusOK)
		var originalKey struct{ Key string }
		createKey(t, session, &originalKey)
		call(t, http.MethodPost, chat, prompt, originalKey.Key, nil, http.StatusOK)
		e.g.Bus.Wait()
		if err := e.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			name   string
			admins []string
		}{
			{"replaced", []string{"other_admin"}},
			{"removed", nil},
		} {
			t.Run(tc.name, func(t *testing.T) {
				cfg := *e.g.Cfg
				oidc := *cfg.OIDC
				oidc.GroupMap, oidc.AdminGroups = nil, tc.admins
				if len(tc.admins) == 0 {
					// 自托管无管理员组时要求 sub；已有会话仍绑定原用户。
					oidc.UserClaim = "sub"
				}
				cfg.OIDC = &oidc
				restarted := New(&cfg, e.g.plugins, e.g.Ledger, e.g.Catalog)
				if err := restarted.Access.UseStore(state); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = restarted.Access.Close() })
				restarted.Auth, _ = groupLoginIDP(t, cfg.PublicURL, oidc.UserClaim)
				restarted.Auth.UseSessions(restarted.Access.SQLiteStore().Session)
				handler = restarted.Handler()
				t.Run("session", func(t *testing.T) { call(t, http.MethodGet, overview, "", "", session, http.StatusForbidden) })
				t.Run("key", func(t *testing.T) { call(t, http.MethodPost, chat, prompt, originalKey.Key, nil, http.StatusForbidden) })
				restarted.Bus.Wait()
			})
		}
	})
	e.g.Bus.Wait()
}

func TestGatewayOIDCGroupCallbackRequestID(t *testing.T) {
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock"})
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	g := &Gateway{Auth: mgr, Cfg: &config.Config{}}
	w := httptest.NewRecorder()
	g.handleCallback(w, httptest.NewRequest(http.MethodGet, "/auth/callback?code=FAKE-TEST-MARKER", nil))
	id := w.Header().Get("X-Tollarch-Request-Id")
	if w.Code != http.StatusUnauthorized || id == "" || !strings.Contains(logs.String(), "request_id="+id) {
		t.Fatalf("OIDC callback failure: status=%d, correlated request ID missing", w.Code)
	}
	if strings.Contains(logs.String(), "state mismatch") || strings.Contains(logs.String(), "FAKE-TEST-MARKER") {
		t.Fatal("OIDC callback failure logged sensitive details")
	}
}

func httptestRequestWithCookie(cookie *http.Cookie) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(cookie)
	return r
}

func groupLoginIDP(t *testing.T, portal, userClaim string) (*auth.Manager, func(string, any, bool)) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	encode := base64.RawURLEncoding.EncodeToString
	var token atomic.Value
	mux := http.NewServeMux()
	idp := httptest.NewServer(mux)
	t.Cleanup(idp.Close)
	issuer := idp.URL
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/authorize", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks", "id_token_signing_alg_values_supported": []string{"RS256"}})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{"kty": "RSA", "kid": "fixture", "alg": "RS256", "n": encode(key.N.Bytes()), "e": encode(big.NewInt(int64(key.E)).Bytes())}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "FAKE-TEST-MARKER", "id_token": token.Load().(string)})
	})
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: issuer, ClientID: "tollarch", ClientSecret: "FAKE-TEST-MARKER", SessionSecret: strings.Repeat("FAKE-TEST-MARKER", 3), PublicURL: portal, GroupsClaim: "groups", UserClaim: userClaim})
	if err != nil {
		t.Fatal(err)
	}
	return mgr, func(nonce string, groups any, present bool) {
		payload := map[string]any{"iss": issuer, "aud": "tollarch", "sub": "fixture-subject", "en_name": "fixture-member", "nonce": nonce, "exp": time.Now().Add(time.Minute).Unix()}
		if present {
			payload["groups"] = groups
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		unsigned := encode([]byte(`{"alg":"RS256","kid":"fixture"}`)) + "." + encode(raw)
		digest := sha256.Sum256([]byte(unsigned))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
		if err != nil {
			t.Fatal(err)
		}
		token.Store(unsigned + "." + encode(sig))
	}
}
