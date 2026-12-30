package auth

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

// setSession sets a cookie without an ID, as versions before sign-ins were recorded did, also one that is over.
func setSession(m *Manager, w http.ResponseWriter, user, version string, ttl time.Duration) {
	m.writeSessionCookie(w, user, version, "", m.currentTime().Add(ttl).Unix(), max(1, int(ttl.Seconds())))
}

func TestSessionRoundTripWithOIDCSubject(t *testing.T) {
	m := Manager{cfg: Config{PublicURL: "https://portal.example"}, secret: []byte("test-only")}
	w := httptest.NewRecorder()
	const sub = "issuer|account|123"
	setSession(&m, w, sub, "", time.Hour)
	c := w.Result().Cookies()[0]
	if c.Name != "__Host-tollarch_session" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" {
		t.Fatalf("HTTPS session cookie missing protection: %+v", c)
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(c)
	if got := m.SessionUser(r); got != sub {
		t.Fatalf("session subject = %q", got)
	}
}

func TestNonMockOIDCRequiresSecretAndClientConfig(t *testing.T) {
	ctx := context.Background()
	for _, cfg := range []Config{
		{Issuer: "https://idp.example", ClientSecret: "sec", SessionSecret: strings.Repeat("a", 32)},
		{Issuer: "https://idp.example", ClientID: "cid", SessionSecret: strings.Repeat("a", 32)},
		{Issuer: "https://idp.example", ClientID: "cid", ClientSecret: "sec", SessionSecret: "too-short"},
	} {
		if _, err := New(ctx, cfg); err == nil {
			t.Fatalf("expected error for incomplete OIDC config: %+v", cfg)
		}
	}
}

func TestOIDCLoginEnforcesNonceAndPKCES256(t *testing.T) {
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	mgr, err := New(context.Background(), Config{
		Issuer:        "mock",
		PublicURL:     srv.URL,
		InternalURL:   srv.URL,
		SessionSecret: strings.Repeat("s", 32),
	})
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.Handle("/mock-idp/", http.StripPrefix("/mock-idp", mgr.Mock.Handler()))
	handler = mux

	startLogin := func() (string, *http.Cookie, string) {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/auth/login", nil)
		mgr.Login(w, r)
		res := w.Result()
		if res.StatusCode != http.StatusFound {
			t.Fatalf("login status = %d", res.StatusCode)
		}
		loc, err := url.Parse(res.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		q := loc.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" || q.Get("nonce") == "" || q.Get("state") == "" {
			t.Fatalf("login redirect missing PKCE/nonce/state: %s", res.Header.Get("Location"))
		}
		var loginCookie *http.Cookie
		for _, c := range res.Cookies() {
			if c.Name == loginCookieBase {
				loginCookie = c
			}
		}
		if loginCookie == nil || !loginCookie.HttpOnly || loginCookie.SameSite != http.SameSiteLaxMode {
			t.Fatalf("unexpected login cookie: %+v", loginCookie)
		}
		return res.Header.Get("Location"), loginCookie, q.Get("state")
	}

	authorizeNoFollow := func(authURL string) *url.URL {
		t.Helper()
		u, _ := url.Parse(authURL)
		q := u.Query()
		q.Set("user", "alice")
		u.RawQuery = q.Encode()
		client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := client.Get(u.String())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("authorize status = %d", resp.StatusCode)
		}
		cb, err := url.Parse(resp.Header.Get("Location"))
		if err != nil {
			t.Fatal(err)
		}
		return cb
	}

	// Happy path passes PKCE S256 and nonce checks.
	authURL, cookie, state := startLogin()
	cbURL := authorizeNoFollow(authURL)
	cbReq := httptest.NewRequest("GET", "/auth/callback?"+cbURL.RawQuery, nil)
	cbReq.AddCookie(cookie)
	cbW := httptest.NewRecorder()
	id, err := mgr.Callback(cbW, cbReq)
	if err != nil || id.User != "alice" {
		t.Fatalf("valid callback failed: id=%+v err=%v", id, err)
	}

	// Replaying the same authorization code or login state fails.
	replayReq := httptest.NewRequest("GET", "/auth/callback?"+cbURL.RawQuery, nil)
	replayReq.AddCookie(cookie)
	if _, err := mgr.Callback(httptest.NewRecorder(), replayReq); err == nil {
		t.Fatal("replayed callback unexpectedly succeeded")
	}

	// Mismatched state is rejected.
	authURL, cookie, state = startLogin()
	cbURL = authorizeNoFollow(authURL)
	q := cbURL.Query()
	q.Set("state", state+"-tampered")
	badStateReq := httptest.NewRequest("GET", "/auth/callback?"+q.Encode(), nil)
	badStateReq.AddCookie(cookie)
	if _, err := mgr.Callback(httptest.NewRecorder(), badStateReq); err == nil {
		t.Fatal("tampered state unexpectedly succeeded")
	}

	// Tampered PKCE code_verifier in cookie fails token exchange.
	_, cookie2, state2 := startLogin()
	authURL3, _, _ := startLogin()
	// Swap cookie from another login (different verifier & nonce) with code issued for authURL3.
	cbURL3 := authorizeNoFollow(authURL3)
	q3 := cbURL3.Query()
	q3.Set("state", state2) // even if state matched cookie2, verifier & nonce won't match authURL3
	mismatchReq := httptest.NewRequest("GET", "/auth/callback?"+q3.Encode(), nil)
	mismatchReq.AddCookie(cookie2)
	if _, err := mgr.Callback(httptest.NewRecorder(), mismatchReq); err == nil {
		t.Fatal("mismatched PKCE verifier unexpectedly succeeded")
	}

	// Mismatched nonce in ID token (issue token with different nonce than cookie expects) is rejected.
	authURL4, cookie4, _ := startLogin()
	u4, _ := url.Parse(authURL4)
	q4 := u4.Query()
	q4.Set("nonce", "different-nonce-value")
	u4.RawQuery = q4.Encode()
	cbURL4 := authorizeNoFollow(u4.String())
	badNonceReq := httptest.NewRequest("GET", "/auth/callback?"+cbURL4.RawQuery, nil)
	badNonceReq.AddCookie(cookie4)
	if _, err := mgr.Callback(httptest.NewRecorder(), badNonceReq); err == nil || !strings.Contains(err.Error(), "nonce") {
		t.Fatalf("mismatched nonce expected nonce error, got: %v", err)
	}

	// Direct MockIDP authorize without PKCE or nonce is rejected.
	uNoPKCE, _ := url.Parse(srv.URL + "/mock-idp/authorize")
	nq := uNoPKCE.Query()
	nq.Set("user", "alice")
	nq.Set("redirect_uri", srv.URL+"/auth/callback")
	uNoPKCE.RawQuery = nq.Encode()
	resp, err := http.Get(uNoPKCE.String())
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("authorize without PKCE/nonce = %d, want 400", resp.StatusCode)
	}
}

func TestCookieDomainSeparationRejectsCrossPurposeCookies(t *testing.T) {
	var handler http.Handler
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()

	mgr, err := New(context.Background(), Config{
		Issuer:        "mock",
		PublicURL:     "https://portal.example",
		InternalURL:   srv.URL,
		SessionSecret: strings.Repeat("d", 32),
	})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/mock-idp/", http.StripPrefix("/mock-idp", mgr.Mock.Handler()))
	handler = mux

	// 1. Login cookie replayed into Session cookie must fail SessionUser.
	loginW := httptest.NewRecorder()
	mgr.Login(loginW, httptest.NewRequest("GET", "/auth/login", nil))
	loginCookie := loginW.Result().Cookies()[0]
	sessReq := httptest.NewRequest("GET", "/portal/api/me", nil)
	sessReq.AddCookie(&http.Cookie{Name: mgr.sessionCookieName(), Value: loginCookie.Value})
	if got := mgr.SessionUser(sessReq); got != "" {
		t.Fatalf("login cookie accepted as session cookie for user %q", got)
	}

	// 2. Session cookie (or session-domain signature) replayed into Login cookie must fail Callback.
	sessW := httptest.NewRecorder()
	setSession(mgr, sessW, "alice", "", time.Hour)
	sessCookie := sessW.Result().Cookies()[0]
	cbReq := httptest.NewRequest("GET", "/auth/callback?state=alice&code=fake", nil)
	cbReq.AddCookie(&http.Cookie{Name: mgr.loginCookieName(), Value: sessCookie.Value})
	if _, err := mgr.Callback(httptest.NewRecorder(), cbReq); err == nil {
		t.Fatal("session cookie accepted as login cookie in Callback")
	}

	// Even a 4-part payload signed with "session" purpose must not authenticate as a login cookie.
	crossPayload := "state1|nonce1|verifier1|9999999999"
	crossVal := base64.RawURLEncoding.EncodeToString([]byte(crossPayload)) + "." + mgr.signPurpose("session", crossPayload)
	crossReq := httptest.NewRequest("GET", "/auth/callback?state=state1&code=fake", nil)
	crossReq.AddCookie(&http.Cookie{Name: mgr.loginCookieName(), Value: crossVal})
	if _, err := mgr.Callback(httptest.NewRecorder(), crossReq); err == nil {
		t.Fatal("session-signed payload accepted in Callback")
	}
}

func TestSessionRemainingTTLPreservesExpiryAndRejectsInvalid(t *testing.T) {
	version := "v1"
	m := Manager{
		cfg:    Config{PublicURL: "https://portal.example"},
		secret: []byte("test-only-session-secret-32bytes"),
	}
	m.UseSessions(func(context.Context, string, string) (string, time.Time, error) {
		return version, time.Time{}, nil
	})

	extractExp := func(t *testing.T, c *http.Cookie) int64 {
		t.Helper()
		enc, _, ok := strings.Cut(c.Value, ".")
		if !ok {
			t.Fatalf("cookie 缺少签名分隔符: %q", c.Value)
		}
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(string(raw), "|")
		if len(parts) < 2 {
			t.Fatalf("cookie payload 格式异常: %q", string(raw))
		}
		exp, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return exp
	}

	// 签发剩余 5 分钟的会话，确认 SessionRemainingTTL 精确提取且重签发不延长到 12 小时。
	w1 := httptest.NewRecorder()
	setSession(&m, w1, "bob", version, 5*time.Minute)
	c1 := w1.Result().Cookies()[0]
	oldExp := extractExp(t, c1)

	r1 := httptest.NewRequest("POST", "/portal/api/session/sign-out-others", nil)
	r1.AddCookie(c1)
	user, ttl, ok := m.SessionRemainingTTL(r1)
	if !ok || user != "bob" {
		t.Fatalf("SessionRemainingTTL 失败: user=%q ttl=%v ok=%v", user, ttl, ok)
	}
	if ttl <= 4*time.Minute || ttl > 5*time.Minute+time.Second {
		t.Fatalf("剩余 TTL 超出预期区间: %v", ttl)
	}

	// 推进版本号并按剩余 TTL 重签发，旧 Cookie 失效，新 Cookie 有效且过期时间不晚于原过期时间。
	version = "v2"
	w2 := httptest.NewRecorder()
	setSession(&m, w2, user, version, ttl)
	c2 := w2.Result().Cookies()[0]
	newExp := extractExp(t, c2)
	if newExp > oldExp {
		t.Fatalf("重签发会话延长了过期时间: oldExp=%d newExp=%d", oldExp, newExp)
	}
	if c2.MaxAge <= 0 || c2.MaxAge > 300 {
		t.Fatalf("重签发 MaxAge 超出剩余时长: %d", c2.MaxAge)
	}

	rOld := httptest.NewRequest("GET", "/portal/api/me", nil)
	rOld.AddCookie(c1)
	if _, _, ok := m.SessionRemainingTTL(rOld); ok {
		t.Fatal("旧版本 Cookie 必须失效")
	}

	rNew := httptest.NewRequest("GET", "/portal/api/me", nil)
	rNew.AddCookie(c2)
	if gotUser, _, ok := m.SessionRemainingTTL(rNew); !ok || gotUser != "bob" {
		t.Fatalf("新版本 Cookie 验证失败: user=%q ok=%v", gotUser, ok)
	}

	// 过期、缺失、篡改 Cookie 均应返回 false。
	wExp := httptest.NewRecorder()
	setSession(&m, wExp, "bob", version, -time.Minute)
	rExp := httptest.NewRequest("GET", "/portal/api/me", nil)
	rExp.AddCookie(wExp.Result().Cookies()[0])
	if _, _, ok := m.SessionRemainingTTL(rExp); ok {
		t.Fatal("已过期 Cookie 不应通过校验")
	}
	if _, _, ok := m.SessionRemainingTTL(httptest.NewRequest("GET", "/", nil)); ok {
		t.Fatal("无 Cookie 请求不应通过校验")
	}
}

func TestSessionExpiryAndReissueBoundaries(t *testing.T) {
	base := time.Unix(1_800_000_000, 0).UTC()
	cur := base
	version := ""
	m := Manager{
		cfg:    Config{PublicURL: "https://portal.example"},
		secret: []byte("test-only-session-secret-32bytes"),
		now:    func() time.Time { return cur },
	}
	m.UseSessions(func(context.Context, string, string) (string, time.Time, error) {
		return version, time.Time{}, nil
	})

	extractExp := func(t *testing.T, c *http.Cookie) int64 {
		t.Helper()
		enc, _, ok := strings.Cut(c.Value, ".")
		if !ok {
			t.Fatalf("cookie 缺少签名分隔符: %q", c.Value)
		}
		raw, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil {
			t.Fatal(err)
		}
		parts := strings.Split(string(raw), "|")
		exp, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return exp
	}

	// 1. v1 -> v2 Cookie 版本升级后，旧 v1 Cookie 立即失效。
	wV1 := httptest.NewRecorder()
	setSession(&m, wV1, "bob", "", 10*time.Second)
	cV1 := wV1.Result().Cookies()[0]
	rV1 := httptest.NewRequest("GET", "/portal/api/me", nil)
	rV1.AddCookie(cV1)
	if u, exp, ok := m.SessionExpiry(rV1); !ok || u != "bob" || exp.Unix() != base.Unix()+10 {
		t.Fatalf("v1 Cookie 应有效: user=%q exp=%v ok=%v", u, exp, ok)
	}
	version = "v2"
	if _, _, ok := m.SessionExpiry(rV1); ok || m.SessionUser(rV1) != "" {
		t.Fatal("升级为 v2 版本号后，旧 v1 Cookie 必须立即失效")
	}

	// 2. 模拟读取与重签之间写锁等待 >= 1s（跨秒延迟）：新 Cookie exp 严格等于原 exp，绝不延长 1 秒。
	cur = base.Add(800 * time.Millisecond)
	wV2 := httptest.NewRecorder()
	setSession(&m, wV2, "bob", version, 10*time.Second)
	cV2 := wV2.Result().Cookies()[0]
	origExp := extractExp(t, cV2)

	rRead := httptest.NewRequest("POST", "/portal/api/session/sign-out-others", nil)
	rRead.AddCookie(cV2)
	u, expAt, ok := m.SessionExpiry(rRead)
	if !ok || u != "bob" || expAt.Unix() != origExp {
		t.Fatalf("读取绝对过期时间失败: user=%q expAt=%v origExp=%d ok=%v", u, expAt, origExp, ok)
	}
	// 模拟等待 1.5s（跨秒）后再重签。
	cur = cur.Add(1500 * time.Millisecond)
	version = "v3"
	wReissue := httptest.NewRecorder()
	if !m.IssueSession(wReissue, Session{User: u, Version: version, ExpiresAt: expAt}) {
		t.Fatal("未过期会话调用 IssueSession 应成功")
	}
	cReissue := wReissue.Result().Cookies()[0]
	if gotExp := extractExp(t, cReissue); gotExp != origExp {
		t.Fatalf("跨秒延迟重签发改变了过期时间: got=%d want=%d", gotExp, origExp)
	}
	if cReissue.MaxAge != 8 {
		t.Fatalf("跨秒延迟重签发 MaxAge = %d, want 8", cReissue.MaxAge)
	}

	// 3. <1s 亚秒剩余 TTL（剩余 600ms）不提前判过期，仍可验证与按原 exp 重签（MaxAge=1）。
	cur = time.Unix(origExp, 0).UTC().Add(-600 * time.Millisecond)
	rSub := httptest.NewRequest("GET", "/portal/api/me", nil)
	rSub.AddCookie(cReissue)
	if u, rem, ok := m.SessionRemainingTTL(rSub); !ok || u != "bob" || rem != 600*time.Millisecond {
		t.Fatalf("亚秒剩余 TTL 不应提前判过期: user=%q rem=%v ok=%v", u, rem, ok)
	}
	wSub := httptest.NewRecorder()
	if !m.IssueSession(wSub, Session{User: "bob", Version: version, ExpiresAt: expAt}) {
		t.Fatal("亚秒剩余 TTL 调用 IssueSession 应成功")
	}
	cSub := wSub.Result().Cookies()[0]
	if extractExp(t, cSub) != origExp || cSub.MaxAge != 1 {
		t.Fatalf("亚秒重签发结果异常: exp=%d maxAge=%d", extractExp(t, cSub), cSub.MaxAge)
	}

	// 4. now == exp 整秒边界：判定过期，且 IssueSession 拒绝签发有效 Cookie。
	cur = time.Unix(origExp, 0).UTC()
	if _, _, ok := m.SessionExpiry(rSub); ok || m.SessionUser(rSub) != "" {
		t.Fatal("now == exp 整秒边界必须判过期")
	}
	wBoundary := httptest.NewRecorder()
	if m.IssueSession(wBoundary, Session{User: "bob", Version: version, ExpiresAt: expAt}) {
		t.Fatal("now == exp 边界 IssueSession 不应签发 Cookie")
	}
	if len(wBoundary.Result().Cookies()) != 0 {
		t.Fatalf("过期边界不应写入 Set-Cookie: %+v", wBoundary.Result().Cookies())
	}
}

// A cookie that stands for nothing and a state that cannot be read are two answers.
func TestSessionTellsNobodyFromUnreadable(t *testing.T) {
	unreadable := errors.New("simulated failure")
	version, lookup := "v1", error(nil)
	m := &Manager{cfg: Config{PublicURL: "https://portal.example"}, secret: []byte(strings.Repeat("s", 32))}
	m.UseSessions(func(context.Context, string, string) (string, time.Time, error) { return version, time.Time{}, lookup })
	w := httptest.NewRecorder()
	if !m.IssueSession(w, Session{User: "bob", ID: "one", Version: "v1", ExpiresAt: time.Now().Add(time.Hour)}) {
		t.Fatal("no cookie")
	}
	good := w.Result().Cookies()[0]
	forged := *good
	forged.Value += "0"
	read := func(c *http.Cookie) (Session, error) {
		r := httptest.NewRequest("GET", "/", nil)
		if c != nil {
			r.AddCookie(c)
		}
		s, err := m.Session(r)
		if user, _, ok := m.SessionExpiry(r); user != s.User || ok != (err == nil && s.User != "") {
			t.Errorf("SessionExpiry = %q %v, Session: %q %v", user, ok, s.User, err)
		}
		return s, err
	}
	if s, err := read(good); err != nil || s.User != "bob" || s.ID != "one" || s.Version != "v1" {
		t.Fatalf("a good cookie: %+v, %v", s, err)
	}
	lookup = unreadable
	if s, err := read(good); s != (Session{}) || !errors.Is(err, unreadable) {
		t.Errorf("unreadable: %+v, %v", s, err)
	}
	for name, c := range map[string]*http.Cookie{"none": nil, "forged": &forged} {
		if s, err := read(c); s != (Session{}) || err != nil {
			t.Errorf("%s: %+v, %v", name, s, err)
		}
	}
	version, lookup = "v2", nil
	if s, err := read(good); s != (Session{}) || err != nil {
		t.Errorf("another version: %+v, %v", s, err)
	}
}

// SessionToEnd 仅在带会话 ID 且签名有效、未过期时放行旧版本 Cookie，供登出结束续期后的服务端会话；
// Session 在所有其他入口仍必须拒绝旧版本 Cookie。
func TestSessionToEndAllowsOnlyStaleVersionWithID(t *testing.T) {
	base := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	cur := base
	version, lookup := "v1", error(nil)
	m := &Manager{
		cfg:    Config{PublicURL: "https://portal.example"},
		secret: []byte(strings.Repeat("s", 32)),
		now:    func() time.Time { return cur },
	}
	m.UseSessions(func(context.Context, string, string) (string, time.Time, error) { return version, base, lookup })

	issue := func(s Session) *http.Cookie {
		t.Helper()
		w := httptest.NewRecorder()
		if !m.IssueSession(w, s) {
			t.Fatalf("failed to issue session %+v", s)
		}
		return w.Result().Cookies()[0]
	}
	reqWith := func(c *http.Cookie) *http.Request {
		r := httptest.NewRequest("POST", "/auth/logout", nil)
		if c != nil {
			r.AddCookie(c)
		}
		return r
	}

	withID := issue(Session{User: "bob", ID: "sid-1", Version: "v1", ExpiresAt: base.Add(time.Hour)})
	v2NoID := issue(Session{User: "bob", Version: "v1", ExpiresAt: base.Add(time.Hour)})
	v1NoID := issue(Session{User: "bob", ExpiresAt: base.Add(time.Hour)})

	// 续期后服务端版本号变为 v2：Session 拒绝旧 Cookie，SessionToEnd 仅对带会话 ID 的旧 Cookie 返回 user+ID。
	version = "v2"
	if s, err := m.Session(reqWith(withID)); s != (Session{}) || err != nil {
		t.Fatalf("Session accepted stale version cookie: %+v, %v", s, err)
	}
	if s, err := m.SessionToEnd(reqWith(withID)); err != nil || s.User != "bob" || s.ID != "sid-1" {
		t.Fatalf("SessionToEnd rejected stale version cookie with ID: %+v, %v", s, err)
	}
	for name, c := range map[string]*http.Cookie{"v2 without ID": v2NoID, "v1 without ID": v1NoID} {
		if s, err := m.SessionToEnd(reqWith(c)); s != (Session{}) || err != nil {
			t.Errorf("SessionToEnd accepted stale %s: %+v, %v", name, s, err)
		}
	}

	// 错签名与已过期（含 now == exp 边界）均被拒绝。
	badSig := *withID
	badSig.Value += "0"
	if s, err := m.SessionToEnd(reqWith(&badSig)); s != (Session{}) || err != nil {
		t.Errorf("SessionToEnd accepted wrong signature: %+v, %v", s, err)
	}
	cur = base.Add(time.Hour)
	if s, err := m.SessionToEnd(reqWith(withID)); s != (Session{}) || err != nil {
		t.Errorf("SessionToEnd accepted expired cookie at boundary: %+v, %v", s, err)
	}
	cur = base.Add(time.Hour + time.Second)
	if s, err := m.SessionToEnd(reqWith(withID)); s != (Session{}) || err != nil {
		t.Errorf("SessionToEnd accepted expired cookie: %+v, %v", s, err)
	}

	// 存储不可读错误透传给调用方。
	cur = base
	unreadable := errors.New("store down")
	lookup = unreadable
	if s, err := m.SessionToEnd(reqWith(withID)); s != (Session{}) || !errors.Is(err, unreadable) {
		t.Errorf("SessionToEnd lost lookup error: %+v, %v", s, err)
	}
}
