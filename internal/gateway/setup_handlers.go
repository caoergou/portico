package gateway

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"html"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	setupfiles "github.com/caoergou/tollarch/internal/setup"
)

type setupState struct {
	active                                           atomic.Bool
	login                                            loginLimit
	mu                                               sync.Mutex
	dir, token, secret, backup, owner, configuredURL string
	expires                                          time.Time
	attempts                                         map[string]time.Time
	expiryTimer                                      *time.Timer
	assets                                           map[string]bool
}

// The web build bundles all locales with the page scripts. Allow new chunks
// automatically, but never expose a directory, source maps or unrelated files.
func setupAssets(fsys fs.FS) map[string]bool {
	paths := map[string]bool{"/favicon.png": true, "/tollarch-light.svg": true, "/tollarch-dark.svg": true}
	entries, _ := fs.ReadDir(fsys, "webui/dist/assets")
	for _, entry := range entries {
		if name := entry.Name(); entry.Type().IsRegular() && bundleFile(name) {
			paths["/assets/"+name] = true
		}
	}
	return paths
}

const setupAttemptCooldown = 2 * time.Second

func setupWaitMessage(wait time.Duration) string {
	secs := retryAfterSeconds(wait)
	if secs == "1" {
		return "Wait 1 second and try again."
	}
	return "Wait " + secs + " seconds and try again."
}

// PrepareSetup must run before HTTP starts.
func (g *Gateway) PrepareSetup(ctx context.Context, dir, secret, backup string) error {
	if g.Access.IdentityRepo() == nil {
		return errors.New("setup requires a persistent store")
	}
	if len(secret) < 32 {
		return errors.New("setup requires a session secret of at least 32 bytes")
	}
	if !g.hasKeyring {
		g.traceKey = deriveTraceKey(secret)
		if pk, ok := deriveSessionPinKeyFromSecret(secret); ok {
			g.pinKey = pk
			g.pinKeys = [][32]byte{pk}
		}
		if prk, ok := deriveProbeKeyFromSecret(secret); ok {
			g.probeKey = prk
		}
	}
	saved, err := g.Access.IdentityRepo().SetupURL(ctx)
	if err != nil {
		return err
	}
	if g.Auth != nil {
		if saved != "" {
			return errors.New("OIDC cannot be enabled on an initialized local installation yet")
		}
		return nil
	}
	if g.Cfg.Groups == nil {
		g.Cfg.Groups = map[string]config.Group{}
	}
	if _, exists := g.Cfg.Groups[access.LocalAdminGroup]; exists {
		return errors.New("reserved local administrator group is configured")
	}
	g.Cfg.Groups[access.LocalAdminGroup] = config.Group{Admin: true}
	s := &setupState{dir: dir, secret: secret, backup: backup, assets: setupAssets(webui)}
	if g.Cfg.PublicURLConfigured {
		s.configuredURL = g.Cfg.PublicURL
	}
	g.setup = s
	if saved != "" {
		if !g.Cfg.PublicURLConfigured {
			g.Cfg.PublicURL = saved
		}
		g.Auth = g.localSession(g.Cfg.PublicURL, secret)
		if err := s.removeToken(); err != nil {
			return err
		}
		setupfiles.MarkComplete(dir)
		return nil
	}
	s.token, err = setupfiles.GenerateToken(dir)
	if err != nil {
		return err
	}
	s.expires = g.router().nowTime().Add(setupfiles.TokenLifetime)
	s.attempts = make(map[string]time.Time)
	s.active.Store(true)
	s.expiryTimer = time.AfterFunc(time.Until(s.expires), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.active.Load() {
			s.clearToken()
		}
	})
	context.AfterFunc(ctx, func() { s.expiryTimer.Stop() })
	slog.Info("setup required: run docker compose exec tollarch tollarch-server setup-token (Compose) or docker exec <container> tollarch-server setup-token (Docker); the setup code expires in one hour")
	return nil
}

func (g *Gateway) localSession(publicURL, secret string) *auth.Manager {
	mgr := auth.NewLocalSession(publicURL, secret)
	mgr.UseSessions(g.Access.IdentityRepo().Session)
	return mgr
}

// HasFixedPublicURL reports whether a public URL is already fixed by
// configuration or by completed first-run setup.
func (g *Gateway) HasFixedPublicURL() bool {
	if g.Cfg.PublicURLConfigured {
		return true
	}
	return g.setup != nil && !g.setup.active.Load()
}

func (s *setupState) removeToken() error {
	err := os.Remove(filepath.Join(s.dir, "setup-token"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (s *setupState) clearToken() {
	s.token = ""
	if err := s.removeToken(); err != nil {
		slog.Warn("could not remove setup-token file")
	}
}

func setupNotFound(w http.ResponseWriter, r *http.Request) {
	if w.Header().Get("X-Tollarch-Request-Id") == "" {
		w.Header().Set("X-Tollarch-Request-Id", newID())
	}
	http.NotFound(w, r)
}

func (g *Gateway) setupGate(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g.setup == nil || !g.setup.active.Load() {
			next.ServeHTTP(w, r)
			return
		}
		p := r.URL.Path
		switch p {
		case "/setup", "/healthz", "/readyz":
			next.ServeHTTP(w, r)
			return
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && g.setup.assets[p] {
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Tollarch-Request-Id", newID())
		// 初始化完成前阻断所有 API 前缀（含原生 Gemini /v1beta）并返回 503 setup_required。
		for _, prefix := range []string{"/admin/api", "/portal/api", "/api/v1", "/v1", "/v1beta", "/mcp", "/auth"} {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				writeActionableError(w, http.StatusServiceUnavailable, "setup_required", "setup_required", anthropicErrorPath(p), nil)
				return
			}
		}
		http.Redirect(w, r, "/setup", http.StatusSeeOther)
	})
}

func setupError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"type": code, "message": message}})
}

func (s *setupState) publicOrigin(submitted string) string {
	if s.configuredURL != "" {
		submitted = s.configuredURL
	}
	origin, ok := canonicalOrigin(submitted)
	if !ok || !config.ValidSetupURL(origin) {
		return ""
	}
	return origin
}

// Account pages share the bundled React entry, but must never inherit
// the shell's cache or framing policy. Only its theme bootstrap runs inline.
func serveAccountHTML(w http.ResponseWriter, r *http.Request) {
	serveAccountPage(w, r, nil, false)
}

func serveAccountPage(w http.ResponseWriter, r *http.Request, setup *setupState, closed bool) {
	page, err := webui.ReadFile("webui/dist/index.html")
	if err != nil {
		page, _ = webui.ReadFile("webui/placeholder.html")
	}
	nonce := rand.Text()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src 'self' data:; style-src 'self'; script-src 'self' 'nonce-"+nonce+"'; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	if r.Method == http.MethodGet {
		content := strings.Replace(string(page), "<script>", `<script nonce="`+nonce+`">`, 1)
		// 已完成初始化后注入关闭元标签，提示用户前往登录页而不是暴露裸 404。
		if closed {
			content = strings.Replace(content, "</head>", `<meta name="tollarch-setup-closed" content="1">`+"</head>", 1)
		}
		// No extra request before first sign-in. An empty meta means a locked,
		// invalid configuration. Never reflect the raw setting or setup token.
		if setup != nil && setup.configuredURL != "" {
			meta := `<meta name="tollarch-public-url" content="` + html.EscapeString(setup.publicOrigin("")) + `">`
			content = strings.Replace(content, "</head>", meta+"</head>", 1)
		}
		_, _ = w.Write([]byte(content))
	}
}

func (g *Gateway) handleSetup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Tollarch-Request-Id", newID())
	if g.setup == nil {
		http.NotFound(w, r)
		return
	}
	if !g.setup.active.Load() {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			serveAccountPage(w, r, nil, true)
			return
		}
		http.NotFound(w, r)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		serveAccountPage(w, r, g.setup, false)
		return
	}
	var in struct{ Token, PublicURL, Name, Email, Password string }
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		setupError(w, 415, "unsupported_media_type", "Send the request as application/json.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	if err := decode(r, &in); err != nil {
		setupError(w, 400, "invalid_input", "Check the setup fields.")
		return
	}
	publicURL := g.setup.publicOrigin(in.PublicURL)
	hostOrigin, _ := canonicalOrigin(strings.SplitN(publicURL, ":", 2)[0] + "://" + r.Host)
	if publicURL == "" || !sameOriginRequest(r, publicURL) || hostOrigin != publicURL || (r.TLS != nil && !strings.HasPrefix(publicURL, "https://")) {
		setupError(w, 403, "invalid_origin", "Open setup from the public address and try again.")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Email = strings.ToLower(strings.TrimSpace(in.Email))
	address, err := mail.ParseAddress(in.Email)
	if err != nil || address.Address != in.Email || len(in.Email) > 254 || len(in.Name) > 120 || !auth.ValidPassword(in.Password) {
		setupError(w, 400, "invalid_input", "Check the setup fields.")
		return
	}
	if in.Name == "" {
		in.Name = strings.SplitN(in.Email, "@", 2)[0]
	}
	id := w.Header().Get("X-Tollarch-Request-Id")
	in.Token = strings.TrimSpace(in.Token)
	status, code, message, user, backup, retryAfter := g.finishSetup(r.Context(), in.Token, publicURL, in.Name, in.Email, in.Password, id, g.clientPeer(r))
	if status != 200 {
		if status == http.StatusTooManyRequests && retryAfter > 0 {
			w.Header().Set("Retry-After", retryAfterSeconds(retryAfter))
		}
		setupError(w, status, code, message)
		return
	}
	// Setup is done and cannot be repeated. Without a session, the administrator signs in with the password.
	_ = g.startCurrentSession(w, r, user, access.SignInSetup)
	writeJSON(w, 200, map[string]bool{"backup_available": backup})
}

func (g *Gateway) finishSetup(ctx context.Context, token, publicURL, name, email, password, id, source string) (int, string, string, string, bool, time.Duration) {
	s := g.setup
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.active.Load() {
		return 404, "not_found", "Setup is closed.", "", false, 0
	}
	now := g.router().nowTime()
	if !now.Before(s.expires) || s.token == "" {
		s.clearToken()
		return 410, "token_expired", "Restart Tollarch to get a new setup code.", "", false, 0
	}
	if until := s.attempts[source]; now.Before(until) {
		wait := until.Sub(now)
		return 429, "try_later", setupWaitMessage(wait), "", false, wait
	}
	if subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) != 1 {
		if len(s.attempts) >= 4096 {
			var earliest time.Time
			for key, until := range s.attempts {
				if !now.Before(until) {
					delete(s.attempts, key)
					continue
				}
				if earliest.IsZero() || until.Before(earliest) {
					earliest = until
				}
			}
			if len(s.attempts) >= 4096 {
				wait := earliest.Sub(now)
				return 429, "try_later", setupWaitMessage(wait), "", false, wait
			}
		}
		s.attempts[source] = now.Add(setupAttemptCooldown)
		return 403, "invalid_token", "Check the setup code and try again.", "", false, 0
	}
	user := "local:" + rand.Text()
	if err := g.Access.IdentityRepo().CreateFirstAdmin(ctx, user, name, email, auth.HashPassword(password), publicURL, id); err != nil {
		return 500, "setup_failed", "Check storage and try again.", "", false, 0
	}
	s.expiryTimer.Stop()
	s.clearToken()
	setupfiles.MarkComplete(s.dir)
	g.Cfg.PublicURL = publicURL
	g.Auth = g.localSession(publicURL, s.secret)
	s.owner = user
	s.active.Store(false)
	return 200, "", "", user, s.backup != "", 0
}

func (g *Gateway) handleSetupBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Tollarch-Request-Id", newID())
	s := g.setup
	if s == nil || s.active.Load() || g.Auth == nil {
		http.NotFound(w, r)
		return
	}
	if !g.enforceCookieMutation(w, r) {
		return
	}
	p, _, err := g.sessionPrincipal(r)
	if errors.Is(err, access.ErrStoreUnreadable) {
		writeErr(w, err)
		return
	}
	if err != nil || !p.Admin {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	value := ""
	if p.User == s.owner {
		value = s.backup
		s.backup = ""
	}
	s.mu.Unlock()
	if value == "" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="tollarch-credential-key.txt"`)
	_, _ = w.Write([]byte(value + "\n"))
}
