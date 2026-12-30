package gateway

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"github.com/caoergou/tollarch/internal/access"
	"net/http"
	"net/mail"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/auth"
)

const maxSourceLogins = 60

type loginLimit struct {
	mu       sync.Mutex
	failures map[loginPair]loginAttempts
	work     chan struct{}
	sources  map[string]sourceLoginAttempts
}

type loginPair struct{ email, source string }
type loginAttempts struct {
	count          int
	expires, retry time.Time
}

type sourceLoginAttempts struct {
	count, inFlight   int
	expires, lastUsed time.Time
}

func (l *loginLimit) reserveSource(source string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sources == nil {
		l.sources = make(map[string]sourceLoginAttempts)
	}
	if _, exists := l.sources[source]; !exists && len(l.sources) >= 4096 {
		var oldestKey string
		var oldest time.Time
		found := false
		for key, entry := range l.sources {
			if entry.inFlight == 0 && (!found || entry.lastUsed.Before(oldest)) {
				oldestKey, oldest, found = key, entry.lastUsed, true
			}
		}
		if !found {
			return false
		}
		delete(l.sources, oldestKey)
	}
	entry := l.sources[source]
	if !now.Before(entry.expires) {
		entry.count = 0
		entry.expires = now.Add(time.Minute)
	}
	if entry.count >= maxSourceLogins || entry.inFlight >= 2 {
		return false
	}
	entry.lastUsed = now
	entry.count++
	entry.inFlight++
	l.sources[source] = entry
	return true
}

func (l *loginLimit) releaseSource(source string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	entry := l.sources[source]
	entry.inFlight--
	l.sources[source] = entry
}

func (l *loginLimit) admit(ctx context.Context, pair loginPair, now time.Time) (func(), bool) {
	l.mu.Lock()
	blocked := now.Before(l.failures[pair].retry)
	if l.work == nil {
		l.work = make(chan struct{}, 4)
	}
	work := l.work
	l.mu.Unlock()
	if blocked || ctx.Err() != nil {
		return nil, false
	}
	ctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	select {
	case work <- struct{}{}:
		if ctx.Err() != nil {
			<-work
			return nil, false
		}
		return func() { <-work }, true
	case <-ctx.Done():
		return nil, false
	}
}

func (l *loginLimit) recordFailure(pair loginPair, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failures == nil {
		l.failures = make(map[loginPair]loginAttempts)
	}
	if len(l.failures) >= 4096 {
		for k, v := range l.failures {
			if !now.Before(v.expires) {
				delete(l.failures, k)
			}
		}
		if len(l.failures) >= 4096 && l.failures[pair].count == 0 {
			for k := range l.failures {
				delete(l.failures, k)
				break
			}
		}
	}
	attempt := l.failures[pair]
	if !now.Before(attempt.expires) {
		attempt = loginAttempts{}
	}
	attempt.count = min(attempt.count+1, 10)
	attempt.expires = now.Add(5 * time.Minute)
	if attempt.count >= 5 {
		attempt.retry = now.Add(time.Second << (attempt.count - 5))
	}
	l.failures[pair] = attempt
}

// A busy worker can free up right away. A source window or a sign-in
// cooldown can last longer. Round the remaining delay up to whole seconds.
func (l *loginLimit) writeLimited(w http.ResponseWriter, pair loginPair) {
	l.mu.Lock()
	source, retry := l.sources[pair.source], l.failures[pair].retry
	l.mu.Unlock()
	if source.count >= maxSourceLogins && source.expires.After(retry) {
		retry = source.expires
	}
	w.Header().Set("Retry-After", retryAfterSeconds(max(time.Second, time.Until(retry))))
	setupError(w, http.StatusTooManyRequests, "try_later", "Wait and try again.")
}

func (g *Gateway) handlePasswordLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Tollarch-Request-Id", newID())
	if g.setup == nil || g.setup.active.Load() || g.Auth == nil {
		setupNotFound(w, r)
		return
	}
	if !g.enforceCookieMutation(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var in struct{ Email, Password string }
	if err := decode(r, &in); err != nil || len(in.Email) > 254 || len(in.Password) > 1024 {
		setupError(w, 400, "invalid_input", "Check the sign-in fields.")
		return
	}
	email := strings.ToLower(strings.TrimSpace(in.Email))
	source := g.clientPeer(r)
	allowed, version, limited, err := g.passwordLogin(r, email, source, in.Password)
	switch {
	case err != nil:
		writeErr(w, err)
	case limited:
		g.setup.login.writeLimited(w, loginPair{email, source})
	case allowed == "":
		setupError(w, 401, "invalid_credentials", "Check your email and password.")
	default:
		if err := g.startSession(w, r, allowed, version, access.SignInPassword); err != nil {
			setupError(w, 500, "sign_in_failed", "Could not save the sign-in. Try again.")
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func (g *Gateway) passwordLogin(r *http.Request, email, source, password string) (user, version string, limited bool, err error) {
	l := &g.setup.login
	pair := loginPair{email, source}
	if !l.reserveSource(source, time.Now()) {
		return "", "", true, nil
	}
	defer l.releaseSource(source)
	release, ok := l.admit(r.Context(), pair, time.Now())
	if !ok {
		return "", "", true, nil
	}
	defer release()
	user, hash, version, err := g.Access.IdentityRepo().LocalLogin(r.Context(), email)
	if errors.Is(err, access.ErrStoreUnreadable) {
		return "", "", false, err // says nothing about the password
	}
	if !auth.VerifyPassword(password, hash) || err != nil {
		l.recordFailure(pair, time.Now())
		return "", "", false, nil
	}
	if _, err := g.Access.PrincipalFor(user); errors.Is(err, access.ErrStoreUnreadable) {
		return "", "", false, err
	} else if err != nil {
		return "", "", false, nil
	}
	l.mu.Lock()
	delete(l.failures, pair)
	l.mu.Unlock()
	return user, version, false, nil
}

func (g *Gateway) setupAuthInfo(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && g.reportOriginMismatch(w, r) {
		return
	}
	if g.setup == nil {
		g.handleAuthInfo(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]any{"oidc": false, "password": true, "session_keys": true, "methods": []string{"password"}})
}

func (g *Gateway) oidcOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if g.setup != nil {
			setupNotFound(w, r)
			return
		}
		next(w, r)
	}
}

func accountDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func accountResponse(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Tollarch-Request-Id", newID())
}

func (g *Gateway) accountLinksEnabled() bool { return g.setup != nil && !g.setup.active.Load() }

func (g *Gateway) handleAccountPage(w http.ResponseWriter, r *http.Request) {
	accountResponse(w)
	if !g.accountLinksEnabled() || (r.PathValue("flow") != "accept" && r.PathValue("flow") != "reset") {
		setupNotFound(w, r)
		return
	}
	serveAccountHTML(w, r)
}

func validAccountDisplayName(name string) bool {
	return utf8.RuneCountInString(name) <= 120 && !strings.ContainsFunc(name, unicode.IsControl)
}

func (g *Gateway) issueAccountLink(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		accountResponse(w)
		if !g.accountLinksEnabled() {
			setupNotFound(w, r)
			return
		}
		token := rand.Text()
		target := r.PathValue("user")
		lifetime, flow := time.Hour, "reset"
		var groups []string
		var inviteName string
		changed := []string{"expires"}
		if kind == "invite" {
			r.Body = http.MaxBytesReader(w, r.Body, 4096)
			var in struct{ Email, Group, Name string }
			err := decode(r, &in)
			target = strings.ToLower(strings.TrimSpace(in.Email))
			inviteName = strings.TrimSpace(in.Name)
			address, parseErr := mail.ParseAddress(target)
			group, inCfg := g.Cfg.Groups[in.Group]
			exists := inCfg || g.Access.IsKnownGroup(in.Group)
			if err != nil || parseErr != nil || address.Address != target || len(target) > 254 || !exists || group.Admin || !validAccountDisplayName(inviteName) {
				setupError(w, 400, "invalid_input", "Enter an email address and select a member group.")
				return
			}
			groups = []string{in.Group}
			if inviteName != "" {
				changed = append(changed, "name")
			}
			lifetime, flow = 7*24*time.Hour, "accept"
		}
		expires := time.Now().UTC().Add(lifetime)
		actor := g.auditActor(w, r)
		ev := access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod, Action: "account." + kind + ".issue", TargetKind: "person", TargetID: target, ChangedFields: changed}
		err := g.Access.IdentityRepo().IssueAccountToken(r.Context(), access.AccountToken{Digest: accountDigest(token), Kind: kind, Target: target, Name: inviteName, Groups: groups, Expires: expires}, ev)
		if err != nil {
			writeAccountLinkError(w, err)
			return
		}
		writeJSON(w, 201, map[string]any{"url": strings.TrimRight(g.Cfg.PublicURL, "/") + "/invite/" + flow + "#" + token, "expires_at": expires})
	}
}

func writeAccountLinkError(w http.ResponseWriter, err error) {
	if errors.Is(err, access.ErrNotFound) {
		setupError(w, 404, "invalid_link", "The account or link is unavailable.")
		return
	}
	if errors.Is(err, access.ErrAlreadyDecided) {
		setupError(w, 409, "account_exists", "A local account already uses that email address.")
		return
	}
	setupError(w, 500, "account_failed", "Could not complete the request.")
}

func (g *Gateway) accountLinkInput(w http.ResponseWriter, r *http.Request) (token, password, kind, name string, ok bool) {
	accountResponse(w)
	if !g.accountLinksEnabled() {
		setupNotFound(w, r)
		return
	}
	if !g.enforceCookieMutation(w, r) {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var in struct{ Token, Password, Kind, Name string }
	if err := decode(r, &in); err != nil || len(in.Token) != len(rand.Text()) {
		writeAccountLinkError(w, access.ErrNotFound)
		return
	}
	return in.Token, in.Password, in.Kind, strings.TrimSpace(in.Name), true
}

func (g *Gateway) accountLinkStatus(w http.ResponseWriter, r *http.Request) {
	token, _, kind, _, ok := g.accountLinkInput(w, r)
	if !ok {
		return
	}
	info, err := g.Access.IdentityRepo().AccountTokenInfo(r.Context(), accountDigest(token), kind, time.Now())
	if err != nil {
		writeAccountLinkError(w, err)
		return
	}
	writeJSON(w, 200, info)
}

func (g *Gateway) redeemAccountLink(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, password, _, name, ok := g.accountLinkInput(w, r)
		if !ok {
			return
		}
		if !auth.ValidPassword(password) || !validAccountDisplayName(name) {
			setupError(w, 400, "invalid_input", "Use at least 10 characters.")
			return
		}
		store := g.Access.IdentityRepo()
		digest := accountDigest(token)
		if _, err := store.AccountTokenInfo(r.Context(), digest, kind, time.Now()); err != nil {
			writeAccountLinkError(w, err)
			return
		}
		release, ok := g.setup.login.admit(r.Context(), loginPair{}, time.Now())
		if !ok {
			g.setup.login.writeLimited(w, loginPair{})
			return
		}
		defer release()
		hash := auth.HashPassword(password)
		user, version, err := store.RedeemAccountTokenWithSession(r.Context(), digest, kind, hash, name, w.Header().Get("X-Tollarch-Request-Id"), time.Now())
		if err != nil {
			writeAccountLinkError(w, err)
			return
		}
		if kind == "invite" && g.Auth != nil && user != "" {
			// The account exists now. Without a session, the member signs in with the new password.
			_ = g.startSession(w, r, user, version, access.SignInInvitation)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
