package gateway

import (
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

type demoAccountInfo struct {
	Key   string `json:"key"`
	User  string `json:"user"`
	Name  string `json:"name"`
	Admin bool   `json:"admin"`
}

func (g *Gateway) groupListHasAdmin(groups []string) bool {
	if g.Cfg == nil {
		return false
	}
	for _, grp := range groups {
		if g.Cfg.Groups[grp].Admin {
			return true
		}
	}
	return false
}

func (g *Gateway) configuredDemoAccounts() ([]string, []demoAccountInfo) {
	if g.Cfg == nil {
		return nil, nil
	}
	var keys []string
	keyByUser := map[string]string{}
	seenKeys := map[string]bool{}
	recordKey := func(raw, user string) {
		if raw == "" || user == "" || seenKeys[raw] {
			return
		}
		seenKeys[raw] = true
		keys = append(keys, raw)
		if keyByUser[user] == "" {
			keyByUser[user] = raw
		}
	}

	for _, k := range g.Cfg.Keys {
		raw := strings.TrimSpace(k.Key)
		user := strings.TrimSpace(k.User)
		if raw == "" || user == "" {
			continue
		}
		if g.Access != nil {
			if p, err := g.Access.PrincipalFor(user); err == nil && p != nil {
				recordKey(raw, p.User)
			}
		} else if _, ok := g.Cfg.Users[user]; ok {
			recordKey(raw, user)
		}
	}
	if g.Access != nil {
		for _, candidate := range []string{"pk-alice-demo", "pk-bob-demo", "pk-carol-demo"} {
			if seenKeys[candidate] {
				continue
			}
			if p, err := g.Access.Authenticate(candidate); err == nil && p != nil {
				recordKey(candidate, p.User)
			}
		}
	}

	var accts []demoAccountInfo
	seenUsers := map[string]bool{}
	if g.Auth != nil && g.Auth.Mock != nil {
		defaultGroups := g.Auth.DefaultGroups()
		for _, person := range g.Auth.Mock.People {
			if person.User == "" || seenUsers[person.User] {
				continue
			}
			if g.Access != nil {
				if p, err := g.Access.PrincipalFor(person.User); err == nil && p != nil {
					name := strings.TrimSpace(p.Name)
					if name == "" {
						name = person.Name
					}
					seenUsers[p.User] = true
					accts = append(accts, demoAccountInfo{
						Key:   keyByUser[p.User],
						User:  p.User,
						Name:  name,
						Admin: p.Admin,
					})
				} else if len(defaultGroups) > 0 {
					seenUsers[person.User] = true
					accts = append(accts, demoAccountInfo{
						Key:   keyByUser[person.User],
						User:  person.User,
						Name:  person.Name,
						Admin: g.groupListHasAdmin(defaultGroups),
					})
				}
				continue
			}
			if u, ok := g.Cfg.Users[person.User]; ok {
				name := strings.TrimSpace(u.Name)
				if name == "" {
					name = person.Name
				}
				seenUsers[person.User] = true
				accts = append(accts, demoAccountInfo{
					Key:   keyByUser[person.User],
					User:  person.User,
					Name:  name,
					Admin: g.groupListHasAdmin(u.Groups),
				})
			} else if len(defaultGroups) > 0 {
				seenUsers[person.User] = true
				accts = append(accts, demoAccountInfo{
					Key:   keyByUser[person.User],
					User:  person.User,
					Name:  person.Name,
					Admin: g.groupListHasAdmin(defaultGroups),
				})
			}
		}
	}

	for _, k := range g.Cfg.Keys {
		raw := strings.TrimSpace(k.Key)
		user := strings.TrimSpace(k.User)
		if raw == "" || user == "" || !seenKeys[raw] || seenUsers[user] {
			continue
		}
		if g.Access != nil {
			if p, err := g.Access.PrincipalFor(user); err == nil && p != nil {
				seenUsers[p.User] = true
				accts = append(accts, demoAccountInfo{
					Key:   raw,
					User:  p.User,
					Name:  p.Name,
					Admin: p.Admin,
				})
			}
		} else if u, ok := g.Cfg.Users[user]; ok {
			name := strings.TrimSpace(u.Name)
			if name == "" {
				name = user
			}
			seenUsers[user] = true
			accts = append(accts, demoAccountInfo{
				Key:   raw,
				User:  user,
				Name:  name,
				Admin: g.groupListHasAdmin(u.Groups),
			})
		}
	}
	return keys, accts
}

func (g *Gateway) handleAuthInfo(w http.ResponseWriter, _ *http.Request) {
	sessionKeys := g.Cfg.Profile == "selfhost"
	methods := []string{}
	if g.Auth != nil {
		methods = append(methods, "oidc")
	}
	if !sessionKeys {
		methods = append(methods, "gateway_key")
	}
	info := map[string]any{"oidc": g.Auth != nil, "session_keys": sessionKeys, "methods": methods}
	if g.Auth != nil {
		mock := g.Auth.IsMock()
		info["mock"] = mock
		if mock && g.Cfg.Profile != "selfhost" {
			if g.Access == nil && len(g.Cfg.Keys) == 0 && len(g.Cfg.Users) == 0 {
				info["demo_keys"] = []string{"pk-alice-demo", "pk-bob-demo", "pk-carol-demo"}
			} else {
				keys, accts := g.configuredDemoAccounts()
				if len(keys) > 0 {
					info["demo_keys"] = keys
				}
				if len(accts) > 0 {
					info["demo_accounts"] = accts
				}
			}
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, info)
}

type mockLoginRedirectWriter struct {
	http.ResponseWriter
	user string
}

func (m *mockLoginRedirectWriter) WriteHeader(statusCode int) {
	if statusCode == http.StatusFound && m.user != "" {
		if loc := m.Header().Get("Location"); loc != "" {
			if u, err := url.Parse(loc); err == nil {
				q := u.Query()
				q.Set("user", m.user)
				u.RawQuery = q.Encode()
				m.Header().Set("Location", u.String())
			}
		}
	}
	m.ResponseWriter.WriteHeader(statusCode)
}

func (g *Gateway) handleLogin(w http.ResponseWriter, r *http.Request) {
	if g.Auth == nil {
		http.Error(w, "OIDC sign-in is not configured", http.StatusNotFound)
		return
	}
	if g.Auth.IsMock() {
		if who := strings.TrimSpace(r.URL.Query().Get("user")); who != "" {
			g.Auth.Login(&mockLoginRedirectWriter{ResponseWriter: w, user: who}, r)
			return
		}
	}
	g.Auth.Login(w, r)
}

func (g *Gateway) handleCallback(w http.ResponseWriter, r *http.Request) {
	requestID := g.auditActor(w, nil).requestID
	if g.Auth == nil {
		http.Error(w, "OIDC sign-in is not configured", http.StatusNotFound)
		return
	}
	id, err := g.Auth.Callback(w, r)
	if err != nil {
		slog.Warn("sign-in failed", "request_id", requestID)
		http.Error(w, "Sign-in failed. Start sign-in again from the portal.", http.StatusUnauthorized)
		return
	}
	permitted, err := g.Access.SyncOIDCIdentity(r.Context(), id.User, id.Name, id.Email, g.Auth.DefaultGroups(), id.Groups, requestID)
	if err != nil {
		slog.Error("save signed-in user failed", "request_id", requestID)
		http.Error(w, "Could not save the signed-in user. Try again after the administrator checks storage.", http.StatusInternalServerError)
		return
	}
	if !permitted {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, "<p>%s signed in, but has no access to Tollarch. Ask an admin to add you.</p>", html.EscapeString(id.User))
		return
	}
	if err := g.startCurrentSession(w, r, id.User, access.SignInSingleSignOn); err != nil {
		http.Error(w, "Could not save the sign-in. Try again after the administrator checks storage.", http.StatusInternalServerError)
		return
	}
	slog.Info("signed in", "user", id.User)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (g *Gateway) handleLogout(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	if g.Auth != nil {
		// 已登录会话（含续期前的旧版本 Cookie）的登出按 cookie 写操作校验同源与 JSON 媒体类型，校验不通过时保留会话 cookie。
		s, err := g.Auth.SessionToEnd(r)
		signedIn, unchecked := err == nil && s.User != "", errors.Is(err, access.ErrStoreUnreadable)
		if (signedIn || unchecked) && !g.enforceCookieMutation(w, r) {
			return
		}
		if signedIn {
			actor := g.auditActor(w, r)
			err = g.Access.SignOut(r.Context(), s.User, s.ID, access.AuditEvent{RequestID: actor.requestID, Actor: s.User, AuthMethod: "oidc_session", Action: "session.end"})
		}
		// Another person may use this computer next, so the cookie goes in any case.
		g.Auth.ClearSession(w)
		if unchecked || signedIn && err != nil {
			slog.Error("signed a browser out without ending its session", "request_id", w.Header().Get("X-Tollarch-Request-Id"), "error", err)
			writeActionableError(w, http.StatusServiceUnavailable, "session_not_ended", "session_not_ended", false, nil)
			return
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// keyManagement guards the personal key routes. Every answer, refusals
// included, carries a request ID.
func (g *Gateway) keyManagement(next http.HandlerFunc) http.HandlerFunc {
	check := g.portalAuth(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		check(w, r)
	}
}

func hasKeyHeader(r *http.Request) bool {
	// 识别个人密钥请求头（含 Gemini x-goog-api-key），确保管理接口按策略拒绝密钥凭据。
	if len(r.Header.Values("X-API-Key")) > 0 || len(r.Header.Values("X-Goog-Api-Key")) > 0 {
		return true
	}
	for _, header := range r.Header.Values("Authorization") {
		parts := strings.Fields(header)
		if len(parts) > 0 && strings.EqualFold(parts[0], "Bearer") {
			return true
		}
	}
	return false
}

func (g *Gateway) handleListKeys(w http.ResponseWriter, r *http.Request) {
	user := principalFrom(r.Context()).User
	now, keys := g.router().nowTime(), g.Access.ListKeys(user)
	out := g.memberKeyList(r.Context(), user, keys, now)
	// 读不到时不返回该字段：未知不等于没有登录过。
	if n, err := g.Access.CLILoginComputers(r.Context(), user, now); err == nil {
		out["cli_computers"] = n
	} else if !errors.Is(err, access.ErrKeysDisabled) {
		slog.Error("count command-line sign-ins", "err", err)
	}
	writeJSON(w, 200, out)
}

func (g *Gateway) handleCreateKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name            string     `json:"name"`
		ExpiresAt       *time.Time `json:"expires_at,omitempty"`
		AllowedModels   []string   `json:"allowed_models,omitempty"`
		SubBudgetMicros *int64     `json:"sub_budget_micros,omitempty"`
		// The currency of sub_budget_micros; stored alongside the limit and compared at spend time.
		SubBudgetCurrency string `json:"sub_budget_currency,omitempty"`
		IPAllowlistCIDR   string `json:"ip_allowlist_cidr,omitempty"`
	}
	if err := decode(r, &body); err != nil {
		writeErr(w, err)
		return
	}
	if g.demoKeysFull(w, r) {
		return
	}
	if body.Name == "" {
		body.Name = "key-" + time.Now().Format("0102-1504")
	}
	user, actor := principalFrom(r.Context()).User, g.auditActor(w, r)
	by := access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod}
	hasScope := body.ExpiresAt != nil || len(body.AllowedModels) > 0 || body.SubBudgetMicros != nil || strings.TrimSpace(body.IPAllowlistCIDR) != ""
	var (
		plain string
		k     access.StoredKey
		err   error
	)
	if !hasScope {
		plain, k, err = g.Access.CreateKey(user, body.Name, by)
	} else {
		if body.ExpiresAt != nil && !body.ExpiresAt.After(time.Now().UTC()) {
			writeErr(w, badRequestHint("Choose a future expiration timestamp for expires_at."))
			return
		}
		if body.SubBudgetMicros != nil && *body.SubBudgetMicros < 0 {
			writeErr(w, badRequestHint("Set sub_budget_micros to zero or a positive microdollar limit."))
			return
		}
		var subCurrency string
		if body.SubBudgetMicros != nil {
			subCurrency, err = g.validateLimitCurrency(r.Context(), body.SubBudgetCurrency, badRequestHint("Enter the limit in a currency that has an exchange rate, or ask your administrator to add one."))
			if err != nil {
				writeErr(w, err)
				return
			}
		}
		plain, k, err = g.Access.CreateScopedKey(r.Context(), user, body.Name, access.ScopedKeyOptions{
			ExpiresAt:         body.ExpiresAt,
			AllowedModels:     body.AllowedModels,
			SubBudgetMicros:   body.SubBudgetMicros,
			SubBudgetCurrency: subCurrency,
			IPAllowlistCIDR:   body.IPAllowlistCIDR,
		}, by)
	}
	if err != nil {
		if errors.Is(err, access.ErrUnauthenticated) {
			writeErr(w, err)
			return
		}
		if errors.Is(err, access.ErrKeysDisabled) {
			writeErr(w, badRequestCause("Configure persistent storage to enable personal keys.", err))
			return
		}
		if errors.Is(err, access.ErrKeyOptions) {
			writeErr(w, badRequestCause("Review the scoped key allowed models, sub-budget, or IP allowlist.", err))
			return
		}
		writeKeyStoreError(w, err)
		return
	}
	k.Hash = ""
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, map[string]any{"key": plain, "meta": k, "note": "Copy the key now; Tollarch keeps only its hash."})
}

func (g *Gateway) handleReplaceKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Prefix     string `json:"prefix"`
		GraceHours *int   `json:"grace_hours"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1024), &body); err != nil || body.Prefix == "" || body.GraceHours == nil || *body.GraceHours < 0 || *body.GraceHours > 24 {
		writeErr(w, errBadRequest)
		return
	}
	id := r.PathValue("id")
	actor := g.auditActor(w, r)
	plain, err := g.Access.ReplacePersonalKey(r.Context(), principalFrom(r.Context()).User, id, body.Prefix, *body.GraceHours, access.AuditEvent{
		RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod,
	})
	if err != nil {
		writeMemberKeyStoreError(w, err, "Key changed or unavailable. Refresh your keys and try again.")
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": plain, "meta": map[string]string{"id": id}})
}

func (g *Gateway) handleRevokeKey(w http.ResponseWriter, r *http.Request) {
	actor := g.auditActor(w, r)
	revoked, err := g.Access.RevokeKey(principalFrom(r.Context()).User, r.PathValue("id"),
		access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod})
	if err != nil {
		writeKeyStoreError(w, err)
		return
	}
	if !revoked {
		writeErr(w, badRequestHint("No such key; refresh your personal keys and try again."))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeKeyStoreError(w http.ResponseWriter, err error) {
	slog.Error("save gateway keys", "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{
		"error": map[string]string{"message": "Could not save changes to gateway keys.", "type": "internal_error"},
	})
}
