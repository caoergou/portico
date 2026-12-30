// Package auth handles portal sign-in with OIDC, signed session cookies, and a
// built-in mock identity provider for demos.
package auth

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Config is the OIDC configuration.
type Config struct {
	Issuer        string // "mock" for the built-in demo provider
	ClientID      string
	ClientSecret  string
	UserClaim     string   // claim used as the Tollarch user name; default preferred_username, then email
	DefaultGroups []string // groups for people seen for the first time
	Scopes        []string
	GroupsClaim   string
	PublicURL     string
	InternalURL   string // how the gateway reaches itself (mock provider token endpoint)
	SessionSecret string
}

// Identity is what sign-in yields.
type Identity struct {
	User   string
	Name   string
	Email  string
	Groups []string // nil 表示缺失或格式错误；空数组可撤销已有授权。
}

// Manager runs the sign-in flow.
type Manager struct {
	cfg      Config
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	secret   []byte
	Mock     *MockIDP
	sessions SessionLookup
	now      func() time.Time
}

// SessionLookup reads what the store knows about a session now: the session
// version of the user and when the session was last active. It fails for a user
// who is disabled and for a session that has ended or is not on record. session
// is the ID in the cookie, empty in a cookie from before sign-ins were recorded.
type SessionLookup func(ctx context.Context, user, session string) (version string, active time.Time, err error)

// Session is what a valid session cookie stands for.
type Session struct {
	User      string
	ID        string // random; empty in a cookie from before sign-ins were recorded
	Version   string // the session version it was issued for
	ExpiresAt time.Time
	ActiveAt  time.Time // the last activity on record
}

func (m *Manager) currentTime() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

const (
	sessionCookieBase = "tollarch_session"
	loginCookieBase   = "tollarch_oidc"
)

func isHTTPS(publicURL string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(publicURL)), "https://")
}

func (m *Manager) sessionCookieName() string {
	if isHTTPS(m.cfg.PublicURL) {
		return "__Host-" + sessionCookieBase
	}
	return sessionCookieBase
}

func (m *Manager) loginCookieName() string {
	if isHTTPS(m.cfg.PublicURL) {
		return "__Host-" + loginCookieBase
	}
	return loginCookieBase
}

// New prepares the OIDC client. For Issuer "mock" it mounts nothing itself;
// the caller serves m.Mock under /mock-idp.
func New(ctx context.Context, cfg Config) (*Manager, error) {
	if cfg.Issuer != "mock" {
		if cfg.ClientID == "" || cfg.ClientSecret == "" || len(cfg.SessionSecret) < 32 {
			return nil, errors.New("oidc requires client_id, client_secret and a session_secret of at least 32 bytes")
		}
		if !isHTTPS(cfg.PublicURL) {
			slog.Warn("OIDC cookies running without __Host- prefix on non-HTTPS public_url", "public_url", cfg.PublicURL)
		}
	}
	m := &Manager{cfg: cfg}
	if cfg.SessionSecret != "" {
		m.secret = []byte(cfg.SessionSecret)
	} else {
		m.secret = make([]byte, 32)
		_, _ = rand.Read(m.secret)
	}
	if cfg.UserClaim == "" {
		cfg.UserClaim = "preferred_username"
		m.cfg.UserClaim = cfg.UserClaim
	}
	scopes := cfg.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "profile", "email"}
	}
	redirect := strings.TrimRight(cfg.PublicURL, "/") + "/auth/callback"
	if cfg.Issuer == "mock" {
		issuer := strings.TrimRight(cfg.PublicURL, "/") + "/mock-idp"
		m.Mock = NewMockIDP(issuer, "tollarch")
		m.cfg.ClientID = "tollarch"
		m.oauth = oauth2.Config{ClientID: "tollarch", ClientSecret: "mock", RedirectURL: redirect, Scopes: scopes,
			Endpoint: oauth2.Endpoint{AuthURL: issuer + "/authorize", TokenURL: strings.TrimRight(cfg.InternalURL, "/") + "/mock-idp/token"}}
		m.verifier = oidc.NewVerifier(issuer, m.Mock.KeySet(), &oidc.Config{ClientID: "tollarch"})
		return m, nil
	}
	provider, err := oidc.NewProvider(ctx, cfg.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidc discovery for %s: %w", cfg.Issuer, err)
	}
	m.oauth = oauth2.Config{ClientID: cfg.ClientID, ClientSecret: cfg.ClientSecret, RedirectURL: redirect,
		Scopes: scopes, Endpoint: provider.Endpoint()}
	m.verifier = provider.Verifier(&oidc.Config{ClientID: cfg.ClientID})
	return m, nil
}

// DefaultGroups returns groups for newly seen people.
func (m *Manager) DefaultGroups() []string { return m.cfg.DefaultGroups }

// IsMock reports whether the built-in provider is in use.
func (m *Manager) IsMock() bool { return m.Mock != nil }

func (m *Manager) signPurpose(purpose, v string) string {
	mac := hmac.New(sha256.New, m.secret)
	mac.Write([]byte(purpose))
	mac.Write([]byte{0})
	mac.Write([]byte(v))
	return hex.EncodeToString(mac.Sum(nil))
}

func randomToken(size int) string {
	b := make([]byte, size)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// Login redirects to the identity provider with state, nonce, and PKCE S256.
func (m *Manager) Login(w http.ResponseWriter, r *http.Request) {
	state := randomToken(16)
	nonce := randomToken(16)
	verifier := oauth2.GenerateVerifier()
	exp := strconv.FormatInt(time.Now().Add(10*time.Minute).Unix(), 10)
	payload := state + "|" + nonce + "|" + verifier + "|" + exp
	cookieValue := base64.RawURLEncoding.EncodeToString([]byte(payload)) + "." + m.signPurpose("login", payload)
	http.SetCookie(w, &http.Cookie{
		Name:     m.loginCookieName(),
		Value:    cookieValue,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(m.cfg.PublicURL),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   600,
	})
	url := m.oauth.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(verifier))
	http.Redirect(w, r, url, http.StatusFound)
}

// Callback finishes sign-in, validates state/PKCE/nonce, and returns the identity.
func (m *Manager) Callback(w http.ResponseWriter, r *http.Request) (*Identity, error) {
	c, err := r.Cookie(m.loginCookieName())
	http.SetCookie(w, &http.Cookie{
		Name:     m.loginCookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(m.cfg.PublicURL),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
	if err != nil || c.Value == "" {
		return nil, errors.New("sign-in state mismatch; start again")
	}
	encoded, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return nil, errors.New("sign-in state mismatch; start again")
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil || !hmac.Equal([]byte(sig), []byte(m.signPurpose("login", string(rawPayload)))) {
		return nil, errors.New("sign-in state mismatch; start again")
	}
	parts := strings.Split(string(rawPayload), "|")
	if len(parts) != 4 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, errors.New("sign-in state mismatch; start again")
	}
	exp, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || time.Now().Unix() > exp {
		return nil, errors.New("sign-in state expired; start again")
	}
	expectedState, expectedNonce, verifier := parts[0], parts[1], parts[2]
	gotState := r.URL.Query().Get("state")
	if gotState == "" || subtle.ConstantTimeCompare([]byte(gotState), []byte(expectedState)) != 1 {
		return nil, errors.New("sign-in state mismatch; start again")
	}
	code := r.URL.Query().Get("code")
	if code == "" {
		return nil, errors.New("missing authorization code")
	}
	tok, err := m.oauth.Exchange(r.Context(), code, oauth2.VerifierOption(verifier))
	if err != nil {
		return nil, fmt.Errorf("code exchange: %w", err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, errors.New("no id_token in token response")
	}
	idt, err := m.verifier.Verify(r.Context(), raw)
	if err != nil {
		return nil, fmt.Errorf("id_token: %w", err)
	}
	if idt.Nonce == "" || subtle.ConstantTimeCompare([]byte(idt.Nonce), []byte(expectedNonce)) != 1 {
		return nil, errors.New("id_token: nonce mismatch")
	}
	var claims map[string]any
	if err := idt.Claims(&claims); err != nil {
		return nil, err
	}
	str := func(k string) string { s, _ := claims[k].(string); return s }
	user := str(m.cfg.UserClaim)
	if m.cfg.UserClaim == "sub" && user == "" {
		return nil, errors.New("id_token: missing subject")
	}
	if m.cfg.GroupsClaim != "" && user == "" {
		return nil, errors.New("id_token: missing configured user claim")
	}
	if user == "" {
		user = strings.SplitN(str("email"), "@", 2)[0]
	}
	if user == "" {
		user = idt.Subject
	}
	var groups []string
	if m.cfg.GroupsClaim != "" {
		groups = stringArrayClaim(claims[m.cfg.GroupsClaim])
	}
	return &Identity{User: user, Name: str("name"), Email: str("email"), Groups: groups}, nil
}

func stringArrayClaim(value any) []string {
	array, ok := value.([]any)
	if !ok {
		return nil
	}
	groups := make([]string, len(array))
	for i, v := range array {
		group, ok := v.(string)
		if !ok {
			return nil
		}
		groups[i] = group
	}
	return groups
}

// UseSessions installs the store lookup before serving requests.
func (m *Manager) UseSessions(lookup SessionLookup) {
	m.sessions = lookup
}

func (m *Manager) lookup(ctx context.Context, user, session string) (string, time.Time, error) {
	if m.sessions == nil {
		return "", time.Time{}, nil
	}
	return m.sessions(ctx, user, session)
}

// IssueSession sets the cookie of a session, new or continued, bound to its version, which was
// observed during authentication. 按原始绝对过期时间戳签发，避免写锁等待或跨秒导致寿命延长。
// 当剩余寿命 <= 0（含 now >= exp 边界）时拒绝签发并返回 false。
func (m *Manager) IssueSession(w http.ResponseWriter, s Session) bool {
	expSec := s.ExpiresAt.Unix()
	remaining := time.Unix(expSec, 0).Sub(m.currentTime())
	if remaining <= 0 {
		return false
	}
	maxAge := int((remaining + time.Second - 1) / time.Second)
	m.writeSessionCookie(w, s.User, s.Version, s.ID, expSec, maxAge)
	return true
}

// The purpose of the signature names the format, so no part can be dropped or added.
func (m *Manager) writeSessionCookie(w http.ResponseWriter, user, version, id string, expSec int64, maxAge int) {
	v := user + "|" + strconv.FormatInt(expSec, 10)
	purpose := "session"
	if id != "" {
		v += "|" + version + "|" + id
		purpose = "session-v3"
	} else if version != "" {
		v += "|" + version
		purpose = "session-v2"
	}
	http.SetCookie(w, &http.Cookie{
		Name:     m.sessionCookieName(),
		Value:    base64.RawURLEncoding.EncodeToString([]byte(v)) + "." + m.signPurpose(purpose, v),
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(m.cfg.PublicURL),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

// ClearSession removes the cookie.
func (m *Manager) ClearSession(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     m.sessionCookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPS(m.cfg.PublicURL),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// Session returns the session of a request. Its user is empty when nobody is signed in:
// the cookie is missing, not valid, over (也含 now == exp 整秒边界) or of another session version.
// An error is that of the SessionLookup. Unless it says that the session has ended, the session
// could not be checked, which is no reason to call it ended.
func (m *Manager) Session(r *http.Request) (Session, error) {
	return m.session(r, false)
}

// SessionToEnd returns the session of a sign-out request. Unlike Session, a
// validly signed, unexpired cookie that carries a session ID still returns its
// user and ID when only the session version differs, so signing out with an
// older copy ends the renewed session on the server. Every other endpoint uses
// Session, which refuses cookies of another version.
func (m *Manager) SessionToEnd(r *http.Request) (Session, error) {
	return m.session(r, true)
}

func (m *Manager) session(r *http.Request, anyVersion bool) (Session, error) {
	c, err := r.Cookie(m.sessionCookieName())
	if err != nil {
		return Session{}, nil
	}
	payload, sig, ok := strings.Cut(c.Value, ".")
	if !ok {
		return Session{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil || len(raw) > 4096 {
		return Session{}, nil
	}
	text := string(raw)
	signed := func(purpose string) bool { return hmac.Equal([]byte(sig), []byte(m.signPurpose(purpose, text))) }
	// Fields are taken from the end: a user name can contain the separator.
	last := func() (field string) {
		cut := strings.LastIndexByte(text, '|')
		if cut <= 0 {
			return ""
		}
		text, field = text[:cut], text[cut+1:]
		return field
	}
	var s Session
	switch {
	case signed("session-v3"):
		s.ID, s.Version = last(), last()
		if s.ID == "" {
			return Session{}, nil
		}
	case signed("session-v2"):
		if s.Version = last(); s.Version == "" {
			return Session{}, nil
		}
	case !signed("session"):
		return Session{}, nil
	}
	t, err := strconv.ParseInt(last(), 10, 64)
	if err != nil {
		return Session{}, nil
	}
	s.User, s.ExpiresAt = text, time.Unix(t, 0).UTC()
	if !s.ExpiresAt.After(m.currentTime()) {
		return Session{}, nil
	}
	current, active, err := m.lookup(r.Context(), s.User, s.ID)
	if err != nil {
		return Session{}, err
	}
	if current != s.Version && (!anyVersion || s.ID == "") {
		return Session{}, nil
	}
	s.ActiveAt = active
	return s, nil
}

// SessionExpiry 返回当前会话的登录用户与原始绝对过期时间。
func (m *Manager) SessionExpiry(r *http.Request) (user string, expiresAt time.Time, ok bool) {
	s, err := m.Session(r)
	return s.User, s.ExpiresAt, err == nil && s.User != ""
}

// SessionRemainingTTL 验证当前请求的会话 Cookie，并返回登录用户与剩余有效时长。
func (m *Manager) SessionRemainingTTL(r *http.Request) (user string, ttl time.Duration, ok bool) {
	user, expiresAt, ok := m.SessionExpiry(r)
	if !ok {
		return "", 0, false
	}
	remaining := expiresAt.Sub(m.currentTime())
	if remaining <= 0 {
		return "", 0, false
	}
	return user, remaining, true
}

// SessionUser returns the signed-in user, if any.
func (m *Manager) SessionUser(r *http.Request) string {
	user, _, ok := m.SessionExpiry(r)
	if !ok {
		return ""
	}
	return user
}
