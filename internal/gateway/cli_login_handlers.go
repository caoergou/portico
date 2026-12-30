package gateway

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/netip"
	"regexp"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/iplocation"
)

// 命令行登录：终端发起并拿到 code 与 secret，成员在网页上按 code 确认，终端凭 secret 领取一次密钥。
// 终端侧接口不认会话，网页侧接口只认会话；知道链接或 code 都换不到密钥。

const cliLoginPollSeconds = 2

var (
	cliLoginCodeFormat   = regexp.MustCompile(`^[2-9A-HJKMNP-TV-Z]{4}-[2-9A-HJKMNP-TV-Z]{4}$`)
	cliLoginSystemFormat = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._()+-]{0,63}$`)
)

// attemptLimiter 是每副本的一分钟固定窗口计数；跨副本的硬上限由数据库里的登录记录数保证。
type attemptLimiter struct {
	mu      sync.Mutex
	limit   int
	windows map[string]connectWindow
}

func newAttemptLimiter(limit int) *attemptLimiter {
	return &attemptLimiter{limit: limit, windows: map[string]connectWindow{}}
}

func (l *attemptLimiter) blocked(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.blockedLocked(key, now)
}

func (l *attemptLimiter) blockedLocked(key string, now time.Time) bool {
	w := l.windows[key]
	return now.Sub(w.start) < time.Minute && w.count >= l.limit
}

// take 必须在同一个锁内检查和计数，否则并发猜测会同时占用最后一次机会。
func (l *attemptLimiter) take(key string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.blockedLocked(key, now) {
		return false
	}
	w, exists := l.windows[key]
	if !exists && len(l.windows) >= 4096 {
		var oldest string
		for k, candidate := range l.windows {
			if oldest == "" || candidate.start.Before(l.windows[oldest].start) {
				oldest = k
			}
		}
		delete(l.windows, oldest)
	}
	if now.Sub(w.start) >= time.Minute {
		w = connectWindow{start: now}
	}
	w.count++
	l.windows[key] = w
	return true
}

type cliLoginLimits struct {
	start, lookup, poll, unknown *attemptLimiter
}

func newCLILoginLimits() *cliLoginLimits {
	return &cliLoginLimits{
		start:   newAttemptLimiter(30), // 每来源
		lookup:  newAttemptLimiter(30), // 每成员，查看与确认合计
		poll:    newAttemptLimiter(60), // 每个 secret
		unknown: newAttemptLimiter(20), // 每来源的无效 secret
	}
}

func writeCLILoginError(w http.ResponseWriter, status int, kind, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"type": kind, "message": message}})
}

func writeCLILoginLimit(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "60")
	writeCLILoginError(w, http.StatusTooManyRequests, "cli_login_rate_limit", "Too many sign-in attempts. Try again in one minute.")
}

func writeCLILoginStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, access.ErrKeysDisabled):
		writeErr(w, hintConnectStorage)
	case errors.Is(err, access.ErrUnauthenticated):
		writeErr(w, access.ErrUnauthenticated)
	case errors.Is(err, access.ErrCLILoginUnknown), errors.Is(err, access.ErrCLILoginClosed):
		writeCLILoginError(w, http.StatusNotFound, "cli_login_unknown", "This sign-in is not available.")
	default:
		slog.Error("command-line sign-in failed", "request_id", w.Header().Get("X-Tollarch-Request-Id"), "err", err)
		writeCLILoginError(w, http.StatusInternalServerError, "internal_error", "Could not complete the sign-in. Ask the administrator to check storage.")
	}
}

func decodeCLILogin(w http.ResponseWriter, r *http.Request, into any) bool {
	media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if media != "application/json" {
		writeCLILoginError(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "Send the request as application/json.")
		return false
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	dec.DisallowUnknownFields()
	if dec.Decode(into) != nil || dec.Decode(new(any)) != io.EOF {
		writeCLILoginError(w, http.StatusBadRequest, "invalid_request", "The sign-in request is not valid.")
		return false
	}
	return true
}

// cliLoginPeer 把无法识别的来源归为同一桶，不能借此绕过限制。
func (g *Gateway) cliLoginPeer(r *http.Request) string {
	if peer := g.clientPeer(r); peer != "" {
		return peer
	}
	return "unknown"
}

func (g *Gateway) handleCLILoginStart(w http.ResponseWriter, r *http.Request) {
	connectRequest(w)
	peer := g.cliLoginPeer(r)
	if !g.cliLogins.start.take(peer, time.Now()) {
		writeCLILoginLimit(w)
		return
	}
	var in struct {
		Name   string `json:"name"`
		System string `json:"system"`
	}
	if !decodeCLILogin(w, r, &in) {
		return
	}
	if !connectHostFormat.MatchString(in.Name) || !cliLoginSystemFormat.MatchString(in.System) {
		writeCLILoginError(w, http.StatusBadRequest, "invalid_request", "The computer or system name is not valid.")
		return
	}
	address := ""
	if ip, ok := g.clientAddress(r); ok {
		address = ip.String()
	}
	code, secret, expires, err := g.Access.StartCLILogin(r.Context(), in.Name, in.System, peer, address)
	if errors.Is(err, access.ErrCLILoginLimit) {
		writeCLILoginLimit(w)
		return
	}
	if err != nil {
		writeCLILoginStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"code": code, "secret": secret, "expires_at": expires,
		"expires_in": int(access.CLILoginTTL / time.Second), "interval": cliLoginPollSeconds,
	})
}

// cliLoginSecret 读取并校验终端的 secret；无效的 secret 按来源限速。
func (g *Gateway) cliLoginSecret(w http.ResponseWriter, r *http.Request) (string, bool) {
	if g.cliLogins.unknown.blocked(g.cliLoginPeer(r), time.Now()) {
		writeCLILoginLimit(w)
		return "", false
	}
	var in struct {
		Secret string `json:"secret"`
	}
	if !decodeCLILogin(w, r, &in) {
		return "", false
	}
	if !connectCodeFormat.MatchString(in.Secret) {
		g.cliLogins.unknown.take(g.cliLoginPeer(r), time.Now())
		writeCLILoginStoreError(w, access.ErrCLILoginUnknown)
		return "", false
	}
	return in.Secret, true
}

func (g *Gateway) handleCLILoginPoll(w http.ResponseWriter, r *http.Request) {
	id := connectRequest(w)
	secret, ok := g.cliLoginSecret(w, r)
	if !ok {
		return
	}
	// 限速只记摘要，内存里不留 secret。
	digest := sha256.Sum256([]byte(secret))
	if !g.cliLogins.poll.take(hex.EncodeToString(digest[:]), time.Now()) {
		writeCLILoginLimit(w)
		return
	}
	status, key, user, err := g.Access.CollectCLILogin(r.Context(), secret, id)
	if errors.Is(err, access.ErrCLILoginUnknown) {
		g.cliLogins.unknown.take(g.cliLoginPeer(r), time.Now())
	}
	if err != nil {
		writeCLILoginStoreError(w, err)
		return
	}
	if key == "" {
		writeJSON(w, http.StatusOK, map[string]string{"status": status})
		return
	}
	account := user
	if p, err := g.Access.PrincipalFor(user); err == nil {
		account = cmp.Or(p.Email, p.Name, p.User)
	}
	writeJSON(w, http.StatusCreated, map[string]string{"status": status, "key": key, "account": account})
}

func (g *Gateway) handleCLILoginCancel(w http.ResponseWriter, r *http.Request) {
	connectRequest(w)
	secret, ok := g.cliLoginSecret(w, r)
	if !ok {
		return
	}
	status, err := g.Access.CancelCLILogin(r.Context(), secret)
	if errors.Is(err, access.ErrCLILoginUnknown) {
		g.cliLogins.unknown.take(g.cliLoginPeer(r), time.Now())
	}
	if err != nil {
		writeCLILoginStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status})
}

// cliLoginSession 只接受已登录成员的网页会话，个人密钥与匿名请求在读取 code 之前就被拒绝。
func (g *Gateway) cliLoginSession(next func(http.ResponseWriter, *http.Request, string, string)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		connectRequest(w)
		if hasKeyHeader(r) {
			writeErr(w, access.ErrNotEntitled)
			return
		}
		if _, err := g.session(r); err != nil {
			writeErr(w, err)
			return
		}
		g.portalAuth(func(w http.ResponseWriter, r *http.Request) {
			user := principalFrom(r.Context()).User
			if !g.cliLogins.lookup.take(user, time.Now()) {
				writeCLILoginLimit(w)
				return
			}
			var in struct {
				Code string `json:"code"`
			}
			if !decodeCLILogin(w, r, &in) {
				return
			}
			if !cliLoginCodeFormat.MatchString(in.Code) {
				writeCLILoginStoreError(w, access.ErrCLILoginUnknown)
				return
			}
			next(w, r, in.Code, user)
		})(w, r)
	}
}

func (g *Gateway) handleCLILoginLookup(w http.ResponseWriter, r *http.Request, code, _ string) {
	login, err := g.Access.LookupCLILogin(r.Context(), code)
	if err != nil {
		writeCLILoginStoreError(w, err)
		return
	}
	if login.Status != access.CLILoginPending {
		writeCLILoginStoreError(w, access.ErrCLILoginClosed)
		return
	}
	out := map[string]any{"status": login.Status}
	out["name"], out["system"] = login.Name, login.System
	out["started_at"], out["expires_at"] = login.CreatedAt, login.ExpiresAt
	// 页面按剩余秒数计时，不依赖本机时钟。
	out["expires_in"] = max(1, int(time.Until(login.ExpiresAt)/time.Second))
	if from, err := netip.ParseAddr(login.Address); err == nil {
		out["address"], out["address_location"] = login.Address, iplocation.Describe(login.Address)
		if own, ok := g.clientAddress(r); ok {
			// IPv6 按 /64 比较：同一台电脑会更换后半段。
			out["address_same"] = normalizePeerIP(own) == normalizePeerIP(from)
		}
	}
	writeJSON(w, http.StatusOK, out)
}

func (g *Gateway) handleCLILoginDecision(allow bool) func(http.ResponseWriter, *http.Request, string, string) {
	return func(w http.ResponseWriter, r *http.Request, code, user string) {
		keyID, err := g.Access.DecideCLILoginWithKeyID(r.Context(), code, user, allow, w.Header().Get("X-Tollarch-Request-Id"))
		if err != nil {
			writeCLILoginStoreError(w, err)
			return
		}
		if allow {
			w.Header().Set("X-Tollarch-Cli-Key-Id", keyID)
		}
		w.WriteHeader(http.StatusNoContent)
	}
}
