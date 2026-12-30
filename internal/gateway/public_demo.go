package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/meter"
)

// PublicDemo is installed only by the public demo command. Keep the traffic
// budget across store rotations, including rotations close to UTC midnight.
type PublicDemo struct {
	Version, AddressHeader string
	mu                     sync.Mutex
	day, remaining         int64
	used                   map[string]int64
}

type demoHead struct{}

// Match the registered pattern, never a user-supplied prefix. GET / is
// exclusively the embedded shell and its assets. HEAD uses the same handler.
var demoReads = map[string]bool{
	"GET /admin/api/limits/settings":           true,
	"GET /admin/api/limits/everyone":           true,
	"GET /admin/api/limits/groups/{target}":    true,
	"GET /admin/api/limits/members/{target}":   true,
	"GET /admin/api/limits/models/{target...}": true,
	"GET /": true, "GET /healthz": true, "GET /readyz": true,
	"GET /admin/api/account-pools":                  true,
	"GET /admin/api/audit":                          true,
	"GET /admin/api/audit.csv":                      true,
	"GET /admin/api/billing-groups/{id}":            true,
	"GET /admin/api/budget-pools":                   true,
	"GET /admin/api/budget-pools/{group}":           true,
	"GET /admin/api/budget-pools/{group}/preview":   true,
	"GET /admin/api/budget-pools/{group}/use":       true,
	"GET /admin/api/catalog":                        true,
	"GET /admin/api/channels":                       true,
	"GET /admin/api/channels/{id}/feature-probes":   true,
	"GET /admin/api/connections":                    true,
	"GET /admin/api/directory/names":                true,
	"GET /admin/api/drift":                          true,
	"GET /admin/api/entitlements":                   true,
	"GET /admin/api/extensions":                     true,
	"GET /admin/api/first-request":                  true,
	"GET /admin/api/guardrails":                     true,
	"GET /admin/api/hooks":                          true,
	"GET /admin/api/limits/everyone/preview":        true,
	"GET /admin/api/limits/groups/{target}/preview": true,
	"GET /admin/api/limits/members/{target}/holds":  true,
	"GET /admin/api/limits/members/{target}/policy": true,
	"GET /admin/api/model-access/{model}":           true,
	"GET /admin/api/model-catalog":                  true,
	"GET /admin/api/overview":                       true,
	"GET /admin/api/overview/status":                true,
	"GET /admin/api/provider-changes":               true,
	"GET /admin/api/pending":                        true,
	"GET /admin/api/people":                         true,
	"GET /admin/api/people/{user}/keys":             true,
	"GET /admin/api/people/{user}/models":           true,
	"GET /admin/api/people/{user}/sign-ins":         true,
	"GET /admin/api/plugins":                        true,
	"GET /admin/api/proxies":                        true,
	"GET /admin/api/requests":                       true,
	"GET /admin/api/service-accounts":               true,
	"GET /admin/api/sessions":                       true,
	"GET /admin/api/sessions/live":                  true,
	"GET /admin/api/sessions/{id}":                  true,
	"GET /admin/api/settings/member-visibility":     true,
	"GET /admin/api/slots":                          true,
	"GET /admin/api/stats/events":                   true,
	"GET /admin/api/stats/flows":                    true,
	"GET /admin/api/stats/health-history":           true,
	"GET /admin/api/stats/model":                    true,
	"GET /admin/api/stats/routing":                  true,
	"GET /admin/api/stats/upstreams":                true,
	"GET /admin/api/subscription-controls":          true,
	"GET /admin/api/subscription-providers":         true,
	"GET /admin/api/usage":                          true,
	"GET /admin/api/usage/billing":                  true,
	"GET /admin/api/usage/export.csv":               true,
	"GET /connect/bin/manifest.json":                true,
	"GET /portal/api/keys":                          true,
	"GET /portal/api/service-accounts":              true,
	"GET /portal/api/me":                            true,
	"GET /portal/api/me/limits":                     true,
	"GET /portal/api/models":                        true,
	"GET /portal/api/requests":                      true,
	"GET /portal/api/session":                       true,
	"GET /portal/api/sessions":                      true,
	"GET /portal/api/sessions/live":                 true,
	"GET /portal/api/sessions/{id}":                 true,
	"GET /portal/api/sign-ins":                      true,
	"GET /portal/api/skills/{id}":                   true,
	"GET /portal/api/skills/{id}/files/{path...}":   true,
	"GET /portal/api/slots":                         true,
	"GET /portal/api/usage":                         true,
	"GET /portal/api/usage/daily":                   true,
}

var demoWrites = map[string]bool{
	"PUT /admin/api/provider-changes":                           true,
	"DELETE /admin/api/grants/{user}/{cap...}":                  true,
	"DELETE /admin/api/limits/members/{target}/holds/{request}": true,
	"DELETE /admin/api/service-accounts/{id}/keys/{key}":        true,
	"DELETE /admin/api/sessions/{id}/pause":                     true,
	"DELETE /admin/api/slots":                                   true,
	"DELETE /mcp":                                               true,
	"DELETE /portal/api/keys/{id}":                              true,
	"DELETE /portal/api/service-accounts/{id}/keys/{key}":       true,
	"DELETE /portal/api/sessions/{id}/pause":                    true,
	"GET /mcp":                                                  true,
	"GET /v1/me/limits":                                         true,
	"GET /v1/models":                                            true,
	"GET /v1/skills":                                            true,
	"GET /v1/skills.tar.gz":                                     true,
	"GET /v1/skills/pull.sh":                                    true,
	"GET /v1/skills/{id}":                                       true,
	"GET /v1/skills/{id}/files/{path...}":                       true,
	"POST /admin/api/catalog/sync":                              true,
	"POST /admin/api/channels":                                  true,
	"POST /admin/api/channels/archive":                          true,
	"POST /admin/api/channels/order":                            true,
	"POST /admin/api/channels/{id}/balance":                     true,
	"POST /admin/api/channels/{id}/feature-probes":              true,
	"POST /admin/api/channels/{id}/probe":                       true,
	"POST /admin/api/connections":                               true,
	"POST /admin/api/connections/{id}/official-pricing/preview": true,
	"POST /admin/api/connections/{id}/publish":                  true,
	"POST /admin/api/connections/{id}/sync":                     true,
	"POST /admin/api/drift/{plugin}/{tool}":                     true,
	"POST /admin/api/guardrails/dry-run":                        true,
	"POST /admin/api/models/rename":                             true,
	"POST /admin/api/people/{user}/keys/{id}/revoke":            true,
	"POST /admin/api/people/{user}/offboard":                    true,
	"POST /admin/api/people/{user}/restore":                     true,
	"POST /admin/api/provider-models/{id}":                      true,
	"POST /admin/api/requests/{id}":                             true,
	"POST /admin/api/service-account-requests/{id}/approve":     true,
	"POST /admin/api/service-account-requests/{id}/reject":      true,
	"POST /admin/api/service-accounts":                          true,
	"POST /admin/api/service-accounts/{id}/disable":             true,
	"POST /admin/api/service-accounts/{id}/enable":              true,
	"POST /admin/api/service-accounts/{id}/keys":                true,
	"POST /admin/api/service-accounts/{id}/transfer":            true,
	"POST /admin/api/sessions/{id}/pause":                       true,
	"POST /admin/api/suppliers/test":                            true,
	"POST /mcp":                                                 true,
	"POST /portal/api/keys":                                     true,
	"POST /portal/api/keys/{id}/replace":                        true,
	"POST /portal/api/requests":                                 true,
	"POST /portal/api/service-accounts":                         true,
	"POST /portal/api/service-accounts/{id}/keys":               true,
	"POST /portal/api/sessions/{id}/pause":                      true,
	"POST /portal/api/try":                                      true,
	"POST /portal/api/try/chat/completions":                     true,
	"POST /portal/api/try/decisions":                            true,
	"POST /portal/api/try/images/generations":                   true,
	"POST /portal/api/try/messages":                             true,
	"POST /portal/api/try/responses":                            true,
	"POST /portal/api/try/search":                               true,
	"POST /v1/audio/speech":                                     true,
	"POST /v1/audio/transcriptions":                             true,
	"POST /v1/audio/translations":                               true,
	"POST /v1/chat/completions":                                 true,
	"POST /v1/decisions":                                        true,
	"POST /v1/embeddings":                                       true,
	"POST /v1/images/generations":                               true,
	"POST /v1/messages":                                         true,
	"POST /v1/messages/count_tokens":                            true,
	"POST /v1/rerank":                                           true,
	"POST /v1/responses":                                        true,
	"POST /v1/search":                                           true,
	"PUT /admin/api/billing-groups/{id}":                        true,
	"PUT /admin/api/budget-pools/{group}":                       true,
	"PUT /admin/api/channels/{id}":                              true,
	"PUT /admin/api/connections/{id}":                           true,
	"PUT /admin/api/groups/{group}/members":                     true,
	"PUT /admin/api/groups/{group}/models":                      true,
	"PUT /admin/api/guardrails":                                 true,
	"PUT /admin/api/limits/everyone":                            true,
	"PUT /admin/api/limits/groups/{target}":                     true,
	"PUT /admin/api/limits/groups/{target}/pause":               true,
	"PUT /admin/api/limits/members/{target}":                    true,
	"PUT /admin/api/limits/members/{target}/pause":              true,
	"PUT /admin/api/limits/models/{target...}":                  true,
	"PUT /admin/api/limits/settings":                            true,
	"PUT /admin/api/model-access/{model}":                       true,
	"PUT /admin/api/service-accounts/{id}":                      true,
	"PUT /admin/api/settings/member-visibility":                 true,
	"POST /admin/api/slots/review":                              true,
	"PUT /admin/api/slots":                                      true,
	"PUT /admin/api/suppliers":                                  true,
	"PUT /admin/api/suppliers/official-prices":                  true,
}

func (g *Gateway) publicHandler(mux gatewayMux) http.Handler {
	writes := newAttemptLimiter(60)
	var stored atomic.Int64
	var mu sync.Mutex
	changes := map[string]int{} // of each visitor, no more entries than stored allows
	var salt [32]byte
	_, _ = rand.Read(salt[:])
	return g.PublicDemo.limit(g.logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		w.Header().Set("Cache-Control", "no-store")
		_, pattern := mux.Handler(r)
		r.Pattern = pattern
		_, path, _ := strings.Cut(pattern, " ")
		data := demoWrites[pattern] && (strings.HasPrefix(path, "/v1/") || path == "/mcp")
		visitor := g.PublicDemo.visitor(r)
		if len(r.URL.RequestURI()) > publicDemoAddressBytes {
			demoRefusal(w, r)
			return
		}
		if data || pattern == "GET /readyz" || (!hasKeyHeader(r) && len(r.Header.Values("Authorization")) == 0) {
			if (demoWrites[pattern] || r.Method == "POST" && (r.URL.Path == "/auth/login" || r.URL.Path == "/auth/logout")) && !writes.take(visitor, time.Now()) {
				demoBusy(w)
				return
			}
			if demoWrites[pattern] && r.Method != "HEAD" {
				if data && !hasKeyHeader(r) {
					writeErr(w, access.ErrUnauthenticated)
					return
				}
				// Bound accumulated rows even when many addresses share the demo.
				full := r.Method != "GET" && stored.Add(1) > 10_000
				if !full && demoChange(pattern) {
					if !demoChangeBody(w, r) {
						return
					}
					// Behind an unknown proxy all visitors share one address.
					if g.PublicDemo.AddressHeader != "" {
						mu.Lock()
						changes[visitor]++
						full = changes[visitor] > publicDemoVisitorChanges
						mu.Unlock()
					}
				}
				if full {
					demoFullRefusal(w, r)
					return
				}
				// Leave two seconds for the final stream event and accounting.
				ctx, cancel := context.WithTimeout(r.Context(), 18*time.Second)
				defer cancel()
				if data {
					// Record only the route's origin. The shared demo omits visitor IPs and client details.
					ctx = meter.WithSource(ctx, meter.Source{Origin: meter.OriginClient})
				}
				r = r.WithContext(ctx)
				r.RemoteAddr = net.JoinHostPort(demoAlias(salt[:], visitor).String(), "0")
				mux.ServeHTTP(w, r)
				return
			}
			switch r.Method + " " + r.URL.Path {
			case "GET /auth/info":
				writeJSON(w, 200, map[string]any{"oidc": true, "mock": true, "session_keys": true, "methods": []string{"oidc"}})
				return
			case "POST /auth/login", "POST /auth/logout":
				if !g.enforceCookieMutation(w, r) {
					return
				}
				if r.URL.Path == "/auth/logout" {
					g.Auth.ClearSession(w)
				} else {
					user := r.URL.Query().Get("user")
					if user != "alice" && user != "bob" {
						demoRefusal(w, r)
						return
					}
					// No OIDC sync, shared sign-in record, session activity or audit writes.
					g.Auth.IssueSession(w, auth.Session{User: user, ExpiresAt: time.Now().Add(8 * time.Hour)})
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if r.Method == "GET" || r.Method == "HEAD" {
				// Some handlers treat any method other than GET as a write.
				if demoReads[pattern] && (r.Method == "GET" || pattern == "GET /" || pattern == "GET /readyz" || pattern == "GET /healthz") {
					if pattern == "GET /" {
						r = r.WithContext(context.WithValue(r.Context(), demoHead{}, html.EscapeString(g.PublicDemo.Version)))
					}
					mux.ServeHTTP(w, r)
					return
				}
			}
		}
		demoRefusal(w, r)
	})))
}

const (
	demoUnavailable = "public_demo_not_available"
	demoFull        = "public_demo_full"
)

var errDemoGemini = errors.New("Gemini is unavailable in the shared demo")

func demoRefusal(w http.ResponseWriter, r *http.Request) { refuseDemo(w, r, demoUnavailable) }

// demoFullRefusal answers a change that is allowed but has no room until the
// demo starts again with fresh data.
func demoFullRefusal(w http.ResponseWriter, r *http.Request) { refuseDemo(w, r, demoFull) }

func refuseDemo(w http.ResponseWriter, r *http.Request, code string) {
	if strings.HasPrefix(r.URL.Path, "/api/v1/") {
		w.Header().Add("Vary", "Accept-Language")
		text := localized(errorCatalog[code], negotiateServerLocale(r.Header.Get("Accept-Language")))
		writeMgmtV1Error(w, 403, code, text.message+" "+text.next)
		return
	}
	var reason error
	if code == demoUnavailable && isGeminiPath(r.URL.Path) {
		reason = errDemoGemini
	}
	writeActionableError(w, 403, code, code, anthropicErrorPath(r.URL.Path), reason)
}

func (d *PublicDemo) visitor(r *http.Request) string {
	if d.AddressHeader != "" {
		if values := r.Header.Values(d.AddressHeader); len(values) == 1 {
			if ip, ok := access.NormalizeAddr(strings.TrimSpace(values[0])); ok {
				return normalizePeerIP(ip)
			}
		}
	}
	return requestPeer(r.RemoteAddr)
}

const publicDemoBodyBytes = 256 << 10

func trialBodyTooLarge(r *http.Request, err error, limit int64) bool {
	if isMaxBytesError(err) {
		return true
	}
	// Invalid JSON can stop decoding before the size limit. Only read the
	// bounded remainder if the client did not declare the length.
	if r.ContentLength >= 0 {
		return r.ContentLength > limit
	}
	return isMaxBytesError(readToEnd(r.Body))
}

func (d *PublicDemo) limit(next http.Handler) http.Handler {
	requests := newAttemptLimiter(600)
	var mu sync.Mutex
	type visitorState struct {
		active int
		reads  chan struct{}
	}
	active := map[string]*visitorState{}
	reads := make(chan struct{}, 8)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == "GET" || r.Method == "HEAD") && r.URL.Path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}
		visitor := d.visitor(r)
		mu.Lock()
		state := active[visitor]
		if state == nil {
			state = &visitorState{reads: make(chan struct{}, 3)}
		}
		ok := state.active < 64 && requests.take(visitor, time.Now())
		if ok {
			state.active++
			active[visitor] = state
		}
		mu.Unlock()
		if !ok {
			demoBusy(w)
			return
		}
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			state.active--
			if state.active == 0 {
				delete(active, visitor)
			}
		}()
		if status := d.reserve(visitor, demoHeaderBytes); status != 0 {
			demoLimitResponse(w, r, status)
			return
		}
		if r.Method == "GET" && (strings.HasPrefix(r.URL.Path, "/admin/api/") || strings.HasPrefix(r.URL.Path, "/portal/api/")) {
			// Queue locally first so one visitor cannot occupy the shared pool.
			ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
			defer cancel()
			for _, slots := range []chan struct{}{state.reads, reads} {
				select {
				case slots <- struct{}{}:
					defer func() { <-slots }()
				case <-ctx.Done():
					demoBusy(w)
					return
				}
			}
			// Other reads may have used the last bytes while this one waited.
			if status := d.reserve(visitor, 0); status != 0 {
				demoLimitResponse(w, r, status)
				return
			}
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, publicDemoBodyBytes)
		}
		next.ServeHTTP(&demoWriter{w, d, visitor}, r)
	})
}

func demoBusy(w http.ResponseWriter) {
	ensureRequestID(w)
	w.Header().Set("Retry-After", "60")
	http.Error(w, "Public demo busy. Try again in a minute.", 429)
}

// demoHeaderBytes is what an answer costs beside its body. It also bounds the
// number of addresses that a day can hold.
const demoHeaderBytes = 1 << 10

const (
	demoVisitorLimit = "public_demo_visitor_limit"
	demoDayLimit     = "public_demo_day_limit"
)

func demoLimitResponse(w http.ResponseWriter, r *http.Request, status int) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Vary", "Accept")
	now := time.Now().UTC()
	w.Header().Set("Retry-After", retryAfterSeconds(now.Truncate(24*time.Hour).Add(24*time.Hour).Sub(now)))
	code := demoDayLimit
	if status == 429 {
		code = demoVisitorLimit
	}
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		// The limits stand before the log, which chooses the language elsewhere.
		sw := &statusWriter{ResponseWriter: w, errorLang: negotiateServerLocale(r.Header.Get("Accept-Language"))}
		writeActionableError(sw, status, code, code, anthropicErrorPath(r.URL.Path), nil)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	en, zh := errorCatalog[code]["en"], errorCatalog[code]["zh-CN"]
	io.WriteString(w, `<!doctype html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Tollarch demo · 演示</title>
<style>body{font:1.1rem/1.6 system-ui;max-width:34rem;margin:10vh auto;padding:1rem;color-scheme:light dark}p{margin:2rem 0}</style>
<h1>Tollarch</h1><p>`+html.EscapeString(en.message+" "+en.next)+` <a href="https://github.com/caoergou/tollarch/blob/main/docs/demo.md">Run it locally</a></p>
<p lang="zh-CN">`+html.EscapeString(zh.message+" "+zh.next)+` <a href="https://github.com/caoergou/tollarch/blob/main/docs/demo.zh-CN.md">运行本地演示</a></p></html>`)
}

func (d *PublicDemo) reserve(visitor string, n int64) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	if day := time.Now().Unix() / 86400; day != d.day {
		d.day = day
		d.remaining = 170 << 20
		d.used = make(map[string]int64)
	}
	if d.AddressHeader != "" {
		const limit = 25 << 20
		if d.used[visitor] >= limit || n > limit-d.used[visitor] {
			d.used[visitor] = limit
			return 429
		}
	}
	if d.remaining == 0 || n > d.remaining {
		d.remaining = 0
		return 503
	}
	if d.AddressHeader != "" && n > 0 {
		d.used[visitor] += n
	}
	d.remaining -= n
	return 0
}

type demoWriter struct {
	http.ResponseWriter
	budget  *PublicDemo
	visitor string
}

func (w *demoWriter) Write(p []byte) (int, error) {
	// Abort instead of reporting success for a partial CSV or bundle.
	if w.budget.reserve(w.visitor, int64(len(p))) != 0 {
		panic(http.ErrAbortHandler)
	}
	return w.ResponseWriter.Write(p)
}

func refusedByDemo(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, egress.ErrPublicDemo) {
		return false
	}
	writeErr(w, err)
	return true
}

func (w *demoWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (w *demoWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// demoAlias stands for the address of a visitor in everything that is recorded.
// Administrators see where a request came from, and here every visitor can be
// one. It is an address for documentation, stays the same until the next start
// and says nothing about the real one.
func demoAlias(key []byte, visitor string) netip.Addr {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(visitor))
	address := [16]byte{0x20, 0x01, 0x0d, 0xb8}
	copy(address[4:], mac.Sum(nil))
	return netip.AddrFrom16(address)
}
