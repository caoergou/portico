package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"maps"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
)

// MockIDP is a minimal OIDC provider for demos: pick a person, get signed in.
// Never use it in production.
type MockIDP struct {
	Issuer   string
	ClientID string
	Intro    map[string]string
	keyOnce  sync.Once
	key      *rsa.PrivateKey
	keyErr   error
	mu       sync.Mutex
	codes    map[string]mockAuthCode
	People   []mockPerson
}

type mockPerson struct {
	User, Name, Email string
	About             map[string]string // what one sees with the account, by language
	Main              bool              // one of the two accounts to start with
}

type mockAuthCode struct {
	person      mockPerson
	nonce       string
	challenge   string
	method      string
	redirectURI string
	expires     time.Time
}

// NewMockIDP creates a provider with its own signing key, generated on first use.
func NewMockIDP(issuer, clientID string) *MockIDP {
	return &MockIDP{Issuer: issuer, ClientID: clientID, codes: map[string]mockAuthCode{}, People: []mockPerson{
		{"alice", "Alice Admin", "alice@example.com", map[string]string{
			"en": "Administrator. Sees the whole team: spending, limits, providers and the record of every request.",
			"zh": "管理员。能看到整个团队的花费、上限、供应商和每一条请求记录。"}, true},
		{"bob", "Bob Builder", "bob@example.com", map[string]string{
			"en": "Member. Sees what a developer sees: the models, what is left to spend, and their own requests.",
			"zh": "成员。看到的是开发者的页面：可用的模型、剩余额度和自己的请求。"}, true},
		{"carol", "Carol Design", "carol@example.com", map[string]string{"en": "Member of another group", "zh": "另一个组的成员"}, false},
		{"dave", "Dave Newhire", "dave@example.com", map[string]string{"en": "Signs in for the first time", "zh": "第一次登录的新成员"}, false},
	}}
}

func (p *MockIDP) signingKey() (*rsa.PrivateKey, error) {
	p.keyOnce.Do(func() {
		p.key, p.keyErr = rsa.GenerateKey(rand.Reader, 2048)
	})
	return p.key, p.keyErr
}

// KeySet verifies tokens signed by this provider without HTTP discovery.
func (p *MockIDP) KeySet() oidc.KeySet { return mockKeySet{p} }

type mockKeySet struct{ provider *MockIDP }

func (s mockKeySet) VerifySignature(_ context.Context, jwt string) ([]byte, error) {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return nil, fmt.Errorf("malformed jwt")
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	key, err := s.provider.signingKey()
	if err != nil {
		return nil, err
	}
	if err := rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, h[:], sig); err != nil {
		return nil, err
	}
	return base64.RawURLEncoding.DecodeString(parts[1])
}

func b64(v any) string {
	b, _ := json.Marshal(v)
	return base64.RawURLEncoding.EncodeToString(b)
}

func (p *MockIDP) sign(claims map[string]any) string {
	head := b64(map[string]string{"alg": "RS256", "typ": "JWT", "kid": "mock"})
	body := b64(claims)
	h := sha256.Sum256([]byte(head + "." + body))
	key, err := p.signingKey()
	if err != nil {
		return ""
	}
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, h[:])
	if err != nil {
		return ""
	}
	return head + "." + body + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// Handler serves discovery, JWKS, an authorize page and the token endpoint.
// Mount it at the issuer path (e.g. /mock-idp/).
func (p *MockIDP) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                p.Issuer,
			"authorization_endpoint":                p.Issuer + "/authorize",
			"token_endpoint":                        p.Issuer + "/token",
			"jwks_uri":                              p.Issuer + "/jwks",
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"code_challenge_methods_supported":      []string{"S256"},
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		key, err := p.signingKey()
		if err != nil {
			http.Error(w, "mock signing key unavailable", http.StatusInternalServerError)
			return
		}
		pub := key.PublicKey
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]string{"kty": "RSA", "alg": "RS256", "use": "sig", "kid": "mock",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()), "e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes())}}})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if who := q.Get("user"); who != "" {
			nonce := q.Get("nonce")
			challenge := q.Get("code_challenge")
			method := q.Get("code_challenge_method")
			redirectURI := q.Get("redirect_uri")
			u, err := url.Parse(redirectURI)
			if nonce == "" || challenge == "" || method != "S256" || err != nil || u.Scheme == "" || u.Host == "" {
				http.Error(w, "invalid authorization request", http.StatusBadRequest)
				return
			}
			for _, person := range p.People {
				if person.User == who {
					code := randString()
					p.mu.Lock()
					p.codes[code] = mockAuthCode{
						person:      person,
						nonce:       nonce,
						challenge:   challenge,
						method:      method,
						redirectURI: redirectURI,
						expires:     time.Now().Add(5 * time.Minute),
					}
					p.mu.Unlock()
					v := u.Query()
					v.Set("code", code)
					v.Set("state", q.Get("state"))
					u.RawQuery = v.Encode()
					http.Redirect(w, r, u.String(), http.StatusFound)
					return
				}
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, p.page(q, r.Header.Get("Accept-Language")))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.Form.Get("code")
		p.mu.Lock()
		authCode, ok := p.codes[code]
		delete(p.codes, code)
		p.mu.Unlock()
		if !ok || time.Now().After(authCode.expires) {
			w.Header().Set("Content-Type", "application/json")
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		if r.Form.Get("redirect_uri") != authCode.redirectURI || !verifyPKCES256(r.Form.Get("code_verifier"), authCode.challenge) {
			w.Header().Set("Content-Type", "application/json")
			http.Error(w, `{"error":"invalid_grant"}`, http.StatusBadRequest)
			return
		}
		now := time.Now()
		idt := p.sign(map[string]any{
			"iss":                p.Issuer,
			"sub":                "mock-" + authCode.person.User,
			"aud":                p.ClientID,
			"iat":                now.Unix(),
			"exp":                now.Add(time.Hour).Unix(),
			"nonce":              authCode.nonce,
			"email":              authCode.person.Email,
			"name":               authCode.person.Name,
			"preferred_username": authCode.person.User,
		})
		if idt == "" {
			http.Error(w, "mock signing failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": randString(), "token_type": "Bearer", "expires_in": 3600, "id_token": idt})
	})
	return mux
}

func verifyPKCES256(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || challenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(got), []byte(challenge)) == 1
}

func randString() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

var mockTexts = map[string]map[string]string{
	"en": {"lang": "en", "other": "zh", "switch": "中文", "title": "Tollarch demo", "choose": "Who do you want to be?", "intro": "The accounts are invented and need no password.", "more": "More accounts"},
	"zh": {"lang": "zh-CN", "other": "en", "switch": "English", "title": "Tollarch 演示", "choose": "你想以谁的身份进入？", "intro": "账号都是虚构的，不需要密码。", "more": "其他账号"},
}

// The colors are those of the console, see DESIGN.md.
const mockStyle = `<style>
:root{color-scheme:light dark;--page:#fcfcfa;--ink:#252421;--mute:#67635b;--line:#8a867d;--hover:#eeede8;--accent:#534aa6}
@media (prefers-color-scheme:dark){:root{--page:#101013;--ink:#f4f4f6;--mute:#9898a3;--line:#72727e;--hover:#1f1f25;--accent:#b6adff}}
*{box-sizing:border-box}
body{margin:0;background:var(--page);color:var(--ink);font:14px/1.6 system-ui,sans-serif}
main{max-width:520px;margin:0 auto;padding:48px 20px}
header{display:flex;align-items:center;justify-content:space-between;color:var(--mute)}
h1{margin:24px 0 8px;font-size:22px;line-height:1.3}
h2{margin:32px 0 4px;font-size:14px}
p{margin:0 0 8px;color:var(--mute)}
a{color:var(--accent)}
a:focus-visible{outline:2px solid var(--accent);outline-offset:2px}
.lang{display:inline-flex;align-items:center;min-height:44px}
.who{display:block;color:var(--ink);text-decoration:none;border:1px solid var(--line);border-radius:8px;padding:12px 16px;margin-top:12px}
.who:hover{background:var(--hover)}
.who span{display:block;color:var(--mute)}
.main{padding:20px}
.main b{font-size:16px}
</style>`

// page asks who one wants to be. q is the sign-in request, which every link keeps.
func (p *MockIDP) page(q url.Values, accept string) string {
	lang := q.Get("lang")
	if mockTexts[lang] == nil {
		if lang = "en"; strings.HasPrefix(strings.ToLower(strings.TrimSpace(accept)), "zh") {
			lang = "zh"
		}
	}
	text := mockTexts[lang]
	link := func(key, value string) string {
		v := maps.Clone(q)
		v.Set(key, value)
		return html.EscapeString("?" + v.Encode())
	}
	var b strings.Builder
	fmt.Fprintf(&b, `<!doctype html><html lang="%s"><meta charset="utf-8"><meta name="viewport" content="width=device-width"><link rel="icon" href="/favicon.png"><title>%s</title>%s<main><header><span>%s</span><a class="lang" href="%s">%s</a></header><h1>%s</h1><p>%s</p>`,
		text["lang"], text["title"], mockStyle, text["title"], link("lang", text["other"]), text["switch"], text["choose"], text["intro"])
	if p.Intro[lang] != "" {
		fmt.Fprintf(&b, `<p>%s</p>`, html.EscapeString(p.Intro[lang]))
	}
	list := func(main bool, class string) {
		for _, person := range p.People {
			if person.Main == main {
				fmt.Fprintf(&b, `<a class="%s" href="%s"><b>%s</b><span>%s</span></a>`, class, link("user", person.User), html.EscapeString(person.Name), html.EscapeString(person.About[lang]))
			}
		}
	}
	list(true, "who main")
	fmt.Fprintf(&b, `<h2>%s</h2>`, text["more"])
	list(false, "who")
	b.WriteString(`</main></html>`)
	return b.String()
}
