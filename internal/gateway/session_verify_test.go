package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSessionVerifyAuthGateParityWithMe(t *testing.T) {
	t.Parallel()

	const publicURL = "https://portal.example.test"
	g, h, adminCookie, memberCookie := newSelfhostSecurityEnv(t, publicURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	g.Auth.UseSessions(g.Access.SQLiteStore().Session)

	expiredCookie := signSessionV3ForTest(memberCookie.Name, "bob", "", "expired", time.Now().Add(-time.Minute).Unix())
	tamperedCookie := &http.Cookie{Name: memberCookie.Name, Value: memberCookie.Value + "tampered"}

	// 为 bob 签发一个旧会话后推进会话版本，再签发一个新会话验证旧会话被吊销而新会话有效。
	revokedSessionCookie := issueSessionCookie(t, g, "bob", time.Hour)
	if _, err := g.Access.RotateSessionVersion(context.Background(), "bob", "", "", access.AuditEvent{
		Actor: "bob", AuthMethod: "session", RequestID: "req-rotate-test",
	}); err != nil {
		t.Fatalf("RotateSessionVersion: %v", err)
	}
	freshMemberCookie := issueSessionCookie(t, g, "bob", time.Hour)

	adminPersonalKey, _, err := g.Access.CreateKey("alice", "alice-laptop")
	if err != nil {
		t.Fatalf("CreateKey(alice): %v", err)
	}
	memberPersonalKey, _, err := g.Access.CreateKey("bob", "bob-laptop")
	if err != nil {
		t.Fatalf("CreateKey(bob): %v", err)
	}
	revokedPersonalKey, revokedMeta, err := g.Access.CreateKey("bob", "bob-old")
	if err != nil {
		t.Fatalf("CreateKey(revoked): %v", err)
	}
	if ok, err := g.Access.RevokeKey("bob", revokedMeta.ID); !ok || err != nil {
		t.Fatalf("RevokeKey: %v %v", ok, err)
	}
	unknownPersonalKey, _, err := access.GeneratePersonalKey()
	if err != nil {
		t.Fatalf("GeneratePersonalKey: %v", err)
	}

	// 创建一个服务账号及其密钥，验证服务账号密钥与 /portal/api/me 一样被拒绝。
	var zeroRev uint64
	svc, err := g.Access.SaveServiceAccount(context.Background(), "", access.ServiceAccountChange{
		Name: "ci-bot", Owner: "alice", Groups: []string{"eng"}, Revision: &zeroRev,
	}, access.AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "req-svc-create"})
	if err != nil {
		t.Fatalf("SaveServiceAccount: %v", err)
	}
	rev := svc.Revision
	_, _, serviceKey, err := g.Access.IssueServiceKey(context.Background(), svc.ID, access.ServiceAccountChange{
		Name: "ci-key", Revision: &rev,
	}, access.AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "req-svc-key"})
	if err != nil {
		t.Fatalf("IssueServiceKey: %v", err)
	}

	type authCase struct {
		name           string
		cookie         *http.Cookie
		bearer         string
		wantStatus     int
		wantUser       string
		wantAdmin      bool
		wantCanAdmin   bool
		wantHasKeyID   bool
		wantGroups     []string
		wantKind       string
		secretToRedact string
	}

	cases := []authCase{
		{name: "anonymous", wantStatus: http.StatusUnauthorized},
		{name: "expired_cookie", cookie: expiredCookie, wantStatus: http.StatusUnauthorized},
		{name: "tampered_cookie", cookie: tamperedCookie, wantStatus: http.StatusUnauthorized},
		{name: "revoked_session_cookie", cookie: revokedSessionCookie, wantStatus: http.StatusUnauthorized},
		{
			name:         "member_cookie",
			cookie:       freshMemberCookie,
			wantStatus:   http.StatusOK,
			wantUser:     "bob",
			wantAdmin:    false,
			wantCanAdmin: false,
			wantGroups:   []string{"eng"},
		},
		{
			name:         "admin_cookie",
			cookie:       adminCookie,
			wantStatus:   http.StatusOK,
			wantUser:     "alice",
			wantAdmin:    true,
			wantCanAdmin: true,
			wantGroups:   []string{"admins", "eng"},
		},
		{
			name:           "member_personal_key",
			bearer:         memberPersonalKey,
			wantStatus:     http.StatusOK,
			wantUser:       "bob",
			wantAdmin:      false,
			wantCanAdmin:   false,
			wantHasKeyID:   true,
			wantGroups:     []string{"eng"},
			secretToRedact: memberPersonalKey,
		},
		{
			// 管理员的个人密钥不能具备管理权限（INV-10）。
			name:           "admin_personal_key",
			bearer:         adminPersonalKey,
			wantStatus:     http.StatusOK,
			wantUser:       "alice",
			wantAdmin:      true,
			wantCanAdmin:   false,
			wantHasKeyID:   true,
			wantGroups:     []string{"admins", "eng"},
			secretToRedact: adminPersonalKey,
		},
		{name: "revoked_personal_key", bearer: revokedPersonalKey, wantStatus: http.StatusUnauthorized, secretToRedact: revokedPersonalKey},
		{name: "unknown_personal_key", bearer: unknownPersonalKey, wantStatus: http.StatusUnauthorized, secretToRedact: unknownPersonalKey},
		{name: "mixed_cookie_and_personal_key", cookie: adminCookie, bearer: adminPersonalKey, wantStatus: http.StatusForbidden, secretToRedact: adminPersonalKey},
		{name: "static_configured_key_selfhost", bearer: "bob-data-key-marker", wantStatus: http.StatusForbidden, secretToRedact: "bob-data-key-marker"},
		{name: "service_account_key", bearer: serviceKey, wantStatus: http.StatusForbidden, secretToRedact: serviceKey},
	}

	send := func(path string, tc authCase) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if tc.cookie != nil {
			r.AddCookie(tc.cookie)
		}
		if tc.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wSession := send("/portal/api/session", tc)
			wMe := send("/portal/api/me", tc)

			if wSession.Code != tc.wantStatus {
				t.Fatalf("GET /portal/api/session = %d, want %d; body=%s", wSession.Code, tc.wantStatus, wSession.Body.String())
			}
			if wSession.Code != wMe.Code {
				t.Fatalf("status mismatch: /portal/api/session=%d vs /portal/api/me=%d", wSession.Code, wMe.Code)
			}
			if cc := wSession.Header().Get("Cache-Control"); cc != "no-store" {
				t.Fatalf("Cache-Control = %q, want %q", cc, "no-store")
			}
			if reqID := wSession.Header().Get("X-Tollarch-Request-Id"); reqID == "" {
				t.Fatalf("missing X-Tollarch-Request-Id header")
			}
			if tc.secretToRedact != "" && strings.Contains(wSession.Body.String(), tc.secretToRedact) {
				t.Fatalf("response leaked secret credential")
			}
			if tc.wantStatus != http.StatusOK {
				return
			}

			var sessionBody map[string]any
			if err := json.Unmarshal(wSession.Body.Bytes(), &sessionBody); err != nil {
				t.Fatalf("invalid /portal/api/session JSON: %v", err)
			}
			// 顶层字段必须严格白名单：仅 principal 与 can_administer（INV-11）。
			keys := make([]string, 0, len(sessionBody))
			for k := range sessionBody {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			wantKeys := []string{"can_administer", "principal"}
			if !reflect.DeepEqual(keys, wantKeys) {
				t.Fatalf("top-level keys = %v, want %v", keys, wantKeys)
			}

			var meBody map[string]any
			if err := json.Unmarshal(wMe.Body.Bytes(), &meBody); err != nil {
				t.Fatalf("invalid /portal/api/me JSON: %v", err)
			}
			if !reflect.DeepEqual(sessionBody["principal"], meBody["principal"]) {
				t.Fatalf("principal mismatch:\n session=%#v\n me=%#v", sessionBody["principal"], meBody["principal"])
			}
			if sessionBody["can_administer"] != meBody["can_administer"] {
				t.Fatalf("can_administer mismatch: session=%v me=%v", sessionBody["can_administer"], meBody["can_administer"])
			}

			var typed struct {
				Principal     access.Principal `json:"principal"`
				CanAdminister bool             `json:"can_administer"`
			}
			if err := json.Unmarshal(wSession.Body.Bytes(), &typed); err != nil {
				t.Fatalf("decode typed session response: %v", err)
			}
			if typed.Principal.User != tc.wantUser {
				t.Fatalf("principal.user = %q, want %q", typed.Principal.User, tc.wantUser)
			}
			if typed.Principal.Admin != tc.wantAdmin {
				t.Fatalf("principal.admin = %v, want %v", typed.Principal.Admin, tc.wantAdmin)
			}
			if typed.CanAdminister != tc.wantCanAdmin {
				t.Fatalf("can_administer = %v, want %v", typed.CanAdminister, tc.wantCanAdmin)
			}
			if (typed.Principal.KeyID != "") != tc.wantHasKeyID {
				t.Fatalf("principal.key_id = %q, wantHasKeyID=%v", typed.Principal.KeyID, tc.wantHasKeyID)
			}
			if typed.Principal.Kind != tc.wantKind {
				t.Fatalf("principal.kind = %q, want %q", typed.Principal.Kind, tc.wantKind)
			}
			gotGroups := append([]string(nil), typed.Principal.Groups...)
			sort.Strings(gotGroups)
			wantGroups := append([]string(nil), tc.wantGroups...)
			sort.Strings(wantGroups)
			if !reflect.DeepEqual(gotGroups, wantGroups) {
				t.Fatalf("principal.groups = %v, want %v", gotGroups, wantGroups)
			}

			// 确保内部字段和重型字段不会出现在响应中。
			raw := wSession.Body.String()
			for _, forbidden := range []string{
				`"budgets"`, `"capabilities"`, `"public_url"`, `"version"`,
				`"show_providers"`, `"capability_hub"`, `"currency"`,
				`"key_prefix"`, `"key_allowed_models"`, `"key_sub_budget_micros"`,
			} {
				if strings.Contains(raw, forbidden) {
					t.Fatalf("unexpected forbidden field %s in /portal/api/session: %s", forbidden, raw)
				}
			}
		})
	}
}

func TestSessionVerifyDemoProfileParity(t *testing.T) {
	t.Parallel()

	e := setup(t)
	h := e.requestHandler()

	send := func(path, key string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		if key != "" {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	for _, key := range []string{"kb", "kc", "invalid-key"} {
		wSession := send("/portal/api/session", key)
		wMe := send("/portal/api/me", key)
		if wSession.Code != wMe.Code {
			t.Fatalf("key=%q status mismatch: session=%d me=%d", key, wSession.Code, wMe.Code)
		}
		if wSession.Code == http.StatusOK {
			var sBody, mBody map[string]any
			if err := json.Unmarshal(wSession.Body.Bytes(), &sBody); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(wMe.Body.Bytes(), &mBody); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sBody["principal"], mBody["principal"]) {
				t.Fatalf("key=%q principal mismatch: session=%#v me=%#v", key, sBody["principal"], mBody["principal"])
			}
			if sBody["can_administer"] != mBody["can_administer"] {
				t.Fatalf("key=%q can_administer mismatch: session=%v me=%v", key, sBody["can_administer"], mBody["can_administer"])
			}
		}
	}
}

func TestSessionVerifyPreSetupGate(t *testing.T) {
	t.Parallel()

	_, h, _, _ := setupFixture(t)
	for _, path := range []string{"/portal/api/session", "/portal/api/me"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"setup_required"`) {
			t.Fatalf("GET %s before setup = %d %s, want 503 setup_required", path, w.Code, w.Body.String())
		}
	}
}

func TestSessionVerifyFailsClosedOnUnreadableStore(t *testing.T) {
	t.Parallel()

	e := setup(t)
	statsSession(t, e)
	attachTempSQLiteStore(t, e, true)
	e.g.Auth.UseSessions(e.g.Access.SQLiteStore().Session)

	storedKey, _, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	cookie := issueSessionCookie(t, e.g, "bob", time.Hour)
	h := e.g.Handler()

	callWithCookie := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/portal/api/session", nil)
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	callWithKey := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/portal/api/session", nil)
		r.Header.Set("Authorization", "Bearer "+storedKey)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	if w := callWithCookie(); w.Code != http.StatusOK {
		t.Fatalf("before outage (cookie): %d %s", w.Code, w.Body.String())
	}
	if w := callWithKey(); w.Code != http.StatusOK {
		t.Fatalf("before outage (key): %d %s", w.Code, w.Body.String())
	}

	db := e.g.Access.SQLiteStore().DB()
	for _, table := range []string{"principals", "api_keys"} {
		if _, err := db.Exec("ALTER TABLE " + table + " RENAME TO away_" + table); err != nil {
			t.Fatal(err)
		}
	}

	// 存储不可读时必须 fail-closed 返回 503，不得当成 200 或 401，且不得清除会话 Cookie（INV-03）。
	for name, fn := range map[string]func() *httptest.ResponseRecorder{
		"cookie": callWithCookie,
		"key":    callWithKey,
	} {
		w := fn()
		unreadableAnswer(t, w)
		if w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("%s: missing X-Tollarch-Request-Id", name)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: Cache-Control = %q, want no-store", name, w.Header().Get("Cache-Control"))
		}
		if len(w.Result().Cookies()) != 0 {
			t.Fatalf("%s: unexpected Set-Cookie on store outage: %v", name, w.Result().Cookies())
		}
	}

	for _, table := range []string{"principals", "api_keys"} {
		if _, err := db.Exec("ALTER TABLE away_" + table + " RENAME TO " + table); err != nil {
			t.Fatal(err)
		}
	}

	if w := callWithCookie(); w.Code != http.StatusOK {
		t.Fatalf("after recovery (cookie): %d %s", w.Code, w.Body.String())
	}
	if w := callWithKey(); w.Code != http.StatusOK {
		t.Fatalf("after recovery (key): %d %s", w.Code, w.Body.String())
	}
}

func TestSessionVerifyZeroLedgerAndZeroCapabilityReads(t *testing.T) {
	t.Parallel()

	g, h, _, memberCookie := newSelfhostSecurityEnv(t, "https://portal.example.test")
	t.Cleanup(func() { _ = g.Access.Close() })

	// 配置群组预算并将 SQLite 挂载到账本，随后破坏 ledger_events 与 quota_settings 表。
	group := g.Cfg.Groups["eng"]
	group.Budget = map[string]float64{"USD": 25}
	g.Cfg.Groups["eng"] = group

	st := g.Access.SQLiteStore()
	if err := g.Ledger.AttachStore(st); err != nil {
		t.Fatalf("AttachStore: %v", err)
	}
	db := st.DB()
	if _, err := db.Exec(`ALTER TABLE ledger_events RENAME TO ledger_events_broken`); err != nil {
		t.Fatalf("break ledger_events: %v", err)
	}
	if _, err := db.Exec(`ALTER TABLE quota_settings RENAME TO quota_settings_broken`); err != nil {
		t.Fatalf("break quota_settings: %v", err)
	}

	doCookieGet := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.AddCookie(memberCookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	// 对照验证：/portal/api/me 会读取账本，因此在账本损坏时出现 budgets_unavailable 降级。
	wMe := doCookieGet("/portal/api/me")
	if wMe.Code != http.StatusOK {
		t.Fatalf("GET /portal/api/me = %d %s", wMe.Code, wMe.Body.String())
	}
	var meBody map[string]any
	if err := json.Unmarshal(wMe.Body.Bytes(), &meBody); err != nil {
		t.Fatalf("decode /portal/api/me: %v", err)
	}
	if unavailable, _ := meBody["budgets_unavailable"].(bool); !unavailable {
		t.Fatalf("expected /portal/api/me to hit ledger and report budgets_unavailable=true, got %v", meBody)
	}

	// 进一步投毒：置空 Ledger 与 Catalog，并独占锁定插件/通道/槽位锁。
	// 若 /portal/api/session 发生任何账本读取、目录读取或能力枚举，将立即 panic 或超时死锁。
	g.Ledger = nil
	g.Catalog = nil
	g.mu.Lock()
	g.channels.mu.Lock()
	g.slots.mu.Lock()
	defer func() {
		g.slots.mu.Unlock()
		g.channels.mu.Unlock()
		g.mu.Unlock()
	}()

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done <- doCookieGet("/portal/api/session")
	}()

	select {
	case w := <-done:
		if w.Code != http.StatusOK {
			t.Fatalf("GET /portal/api/session with poisoned ledger/catalog/locks = %d %s", w.Code, w.Body.String())
		}
		var body struct {
			Principal     access.Principal `json:"principal"`
			CanAdminister bool             `json:"can_administer"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode /portal/api/session: %v", err)
		}
		if body.Principal.User != "bob" || body.CanAdminister {
			t.Fatalf("unexpected session verify body: %+v", body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("GET /portal/api/session blocked on plugin/channel/slot lock (unexpected capability enumeration)")
	}
}
