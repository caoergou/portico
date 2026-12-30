package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMockSignInExplainsTheAccounts(t *testing.T) {
	mgr, err := New(context.Background(), Config{Issuer: "mock", PublicURL: "https://demo.example"})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Mock.Intro = map[string]string{"en": "An invented team <b>", "zh": "虚构的团队"}
	page := func(query, accept string) string {
		r := httptest.NewRequest(http.MethodGet, "/authorize?"+query, nil)
		r.Header.Set("Accept-Language", accept)
		w := httptest.NewRecorder()
		mgr.Mock.Handler().ServeHTTP(w, r)
		return w.Body.String()
	}
	for _, tc := range []struct{ query, accept, lang, says, not string }{
		{"state=s", "", "en", "Administrator. Sees the whole team", "管理员"},
		{"state=s", "de-DE,de;q=0.9,zh;q=0.1", "en", "An invented team &lt;b&gt;", "虚构的团队"},
		{"state=s", "zh-TW,zh;q=0.9,en;q=0.8", "zh-CN", "成员。看到的是开发者的页面", "Administrator"},
		{"state=s&lang=zh", "en-US", "zh-CN", "虚构的团队", "An invented team"},
		{"state=s&lang=en", "zh-CN", "en", "Member. Sees what a developer sees", "管理员"},
		{"state=s&lang=%22%3E%3Cscript%3E", "en", "en", "Who do you want to be?", "<script>"},
	} {
		got := page(tc.query, tc.accept)
		if !strings.Contains(got, `<html lang="`+tc.lang+`">`) || !strings.Contains(got, tc.says) || strings.Contains(got, tc.not) {
			t.Errorf("%s for %q: %s", tc.query, tc.accept, got)
		}
		// Every link keeps the sign-in request, and the two roles come first.
		last := 0
		for _, user := range []string{"alice", "bob", "carol", "dave"} {
			at := strings.Index(got, "state=s&amp;user="+user+`"`)
			if at <= last {
				t.Errorf("%s: the link of %s is at %d after %d", tc.query, user, at, last)
			}
			last = at
		}
	}
}

func BenchmarkMockManagerSetup(b *testing.B) {
	for b.Loop() {
		mgr, err := New(b.Context(), Config{Issuer: "mock", PublicURL: "https://demo.example"})
		if err != nil {
			b.Fatal(err)
		}
		mgr.Mock.Handler()
	}
}

func TestMockSigningKeyOnFirstUse(t *testing.T) {
	cfg := Config{Issuer: "mock", PublicURL: "https://demo.example"}
	mgr, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := mgr.Mock
	h := p.Handler()
	for _, path := range []string{"/.well-known/openid-configuration", "/authorize"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d", path, w.Code)
		}
	}
	if p.key != nil {
		t.Fatal("mock setup, discovery or account selection generated a signing key")
	}

	claims := map[string]any{"iss": p.Issuer, "aud": p.ClientID, "sub": "bob", "exp": time.Now().Add(time.Hour).Unix()}
	var wg sync.WaitGroup
	var tokens [4]string
	w := httptest.NewRecorder()
	wg.Go(func() { h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/jwks", nil)) })
	for i := range tokens {
		wg.Go(func() { tokens[i] = p.sign(claims) })
	}
	wg.Wait()

	var set struct {
		Keys []struct{ Kty, Alg, N, E string }
	}
	if err := json.Unmarshal(w.Body.Bytes(), &set); err != nil || w.Code != http.StatusOK || len(set.Keys) != 1 {
		t.Fatalf("JWKS status %d, %d keys: %v", w.Code, len(set.Keys), err)
	}
	k := set.Keys[0]
	if p.key == nil || p.key.N.BitLen() != 2048 || k.Kty != "RSA" || k.Alg != "RS256" || k.N != base64.RawURLEncoding.EncodeToString(p.key.N.Bytes()) || k.E != "AQAB" {
		t.Fatal("JWKS did not publish the provider's 2048-bit signing key")
	}
	for _, token := range tokens {
		id, err := mgr.verifier.Verify(t.Context(), token)
		if err != nil || id.Subject != "bob" {
			t.Fatalf("mock verifier rejected its provider's token: %v", err)
		}
	}

	other, err := New(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.verifier.Verify(t.Context(), tokens[0]); err == nil {
		t.Fatal("second provider accepted the first provider's token")
	}
	if other.Mock.key == nil || other.Mock.key.PublicKey.Equal(&p.key.PublicKey) {
		t.Fatal("first verification did not initialize an independent key")
	}
}
