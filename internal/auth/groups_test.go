package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestOIDCGroupScopeAndToken(t *testing.T) {
	var token atomic.Value
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "FAKE-TEST-MARKER", "id_token": token.Load().(string)})
	}))
	defer idp.Close()
	for _, tc := range []struct {
		name, claim string
		payload     map[string]any
		want        []string
	}{
		{"scope_configurable", "teams", map[string]any{"teams": []string{"employee"}}, []string{"employee"}},
		{"empty", "teams", map[string]any{"teams": []string{}}, []string{}},
		{"missing", "teams", map[string]any{"groups": []string{"employee"}}, nil},
		{"scalar", "teams", map[string]any{"teams": "employee"}, nil},
		{"mixed", "teams", map[string]any{"teams": []any{"employee", 1}}, nil},
		{"null_element", "teams", map[string]any{"teams": []any{"employee", nil}}, nil},
		{"null", "teams", map[string]any{"teams": nil}, nil},
		{"no_config_unchanged", "", map[string]any{"groups": []string{"employee"}}, nil},
		{"missing_user_claim", "teams", map[string]any{"teams": []string{"employee"}, "preferred_username": nil, "email": "fixture@example.test"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Config{Issuer: "mock", PublicURL: "https://idp.example.test", InternalURL: idp.URL, GroupsClaim: tc.claim}
			wantScope := "openid profile email"
			if tc.claim != "" {
				cfg.Scopes = []string{"openid", "profile", "email", "groups"}
				wantScope += " groups"
			}
			mgr, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			login := httptest.NewRecorder()
			mgr.Login(login, httptest.NewRequest(http.MethodGet, "/auth/login", nil))
			loc, err := url.Parse(login.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.name != "missing_user_claim" {
				tc.payload["preferred_username"] = "fixture-member"
			}
			for k, v := range map[string]any{"iss": mgr.Mock.Issuer, "aud": "tollarch", "sub": "fake-subject", "nonce": loc.Query().Get("nonce"), "exp": time.Now().Add(time.Minute).Unix()} {
				tc.payload[k] = v
			}
			token.Store(mgr.Mock.sign(tc.payload))
			if scope := loc.Query().Get("scope"); scope != wantScope {
				t.Fatalf("scope = %q, want %q", scope, wantScope)
			}
			callback := httptest.NewRequest(http.MethodGet, "/auth/callback?code=fake&state="+url.QueryEscape(loc.Query().Get("state")), nil)
			callback.AddCookie(login.Result().Cookies()[0])
			id, err := mgr.Callback(httptest.NewRecorder(), callback)
			if tc.name == "missing_user_claim" {
				if err == nil {
					t.Fatal("group-enabled sign-in fell back to a different user identifier")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (id.Groups == nil) != (tc.want == nil) || !slices.Equal(id.Groups, tc.want) {
				t.Fatalf("groups = %#v, want %#v", id.Groups, tc.want)
			}
		})
	}
}
