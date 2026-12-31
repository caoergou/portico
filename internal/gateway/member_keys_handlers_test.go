package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
)

func newMemberKeysTestEnv(t *testing.T, profile string) (*Gateway, http.Handler, string) {
	t.Helper()
	dir := t.TempDir()
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile:      profile,
		PublicURL:    "https://portal.example.test",
		DatabasePath: filepath.Join(dir, "tollarch.db"),
		Users: map[string]config.User{
			"alice": {Name: "Alice", Groups: []string{"admins", "eng"}},
			"bob":   {Name: "Bob", Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*", "mcp:*"}},
		},
		Plugins: []*manifest.Manifest{{
			ID: "model-mock", Kind: manifest.KindModel, Name: "Mock",
			Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"echo"},
			Upstream: manifest.Upstream{Protocol: "mock"},
		}},
		EnableExperimentalHub: true,
		UseSessionVersions:    true,
	})
	return g, g.Handler(), dir
}

// setSession signs user in without a record, as versions before sign-ins were recorded did.
func setSession(g *Gateway, w http.ResponseWriter, user string, ttl time.Duration) {
	version := ""
	if repo := g.Access.IdentityRepo(); repo != nil {
		var err error
		if version, err = repo.SessionVersion(context.Background(), user); err != nil {
			return
		}
	}
	g.Auth.IssueSession(w, auth.Session{User: user, Version: version, ExpiresAt: time.Now().Add(ttl)})
}

func issueSessionCookie(t *testing.T, g *Gateway, user string, ttl time.Duration) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	setSession(g, w, user, ttl)
	cookies := w.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatalf("未能为用户 %q 签发会话 Cookie", user)
	}
	return cookies[0]
}

func extractSessionExp(t *testing.T, c *http.Cookie) int64 {
	t.Helper()
	enc, _, ok := strings.Cut(c.Value, ".")
	if !ok {
		t.Fatalf("Cookie 缺少签名分隔符: %q", c.Value)
	}
	raw, err := base64.RawURLEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(raw), "|")
	if len(parts) < 2 {
		t.Fatalf("Cookie 载荷格式非法: %q", string(raw))
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return exp
}

func TestLastClientTrackedAcrossDataPlaneRoutesAndNeverStoresRawUA(t *testing.T) {
	g, h, dir := newMemberKeysTestEnv(t, "selfhost")
	aliceCookie := issueSessionCookie(t, g, "alice", time.Hour)
	bobCookie := issueSessionCookie(t, g, "bob", time.Hour)

	// 为 bob 创建 5 把 key：4 把分别用不同客户端与协议入口调用，1 把保持未使用。
	kClaude, mClaude, err := g.Access.CreateKey("bob", "k-claude")
	if err != nil {
		t.Fatal(err)
	}
	kCodex, mCodex, err := g.Access.CreateKey("bob", "k-codex")
	if err != nil {
		t.Fatal(err)
	}
	kCurl, mCurl, err := g.Access.CreateKey("bob", "k-curl")
	if err != nil {
		t.Fatal(err)
	}
	kUnknown, mUnknown, err := g.Access.CreateKey("bob", "k-unknown")
	if err != nil {
		t.Fatal(err)
	}
	_, mUnused, err := g.Access.CreateKey("bob", "k-unused")
	if err != nil {
		t.Fatal(err)
	}

	callDataPlane := func(method, path, key, ua, body string, useXAPIKey bool) {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if useXAPIKey {
			req.Header.Set("x-api-key", key)
		} else {
			req.Header.Set("Authorization", "Bearer "+key)
		}
		req.Header.Set("User-Agent", ua)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		g.Bus.Wait()
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s (ua=%q) = %d, want 200 (%s)", method, path, ua, w.Code, w.Body.String())
		}
	}

	const secretUA = "CustomAgent-SecretToken/v9x-ua-probe"
	callDataPlane("POST", "/v1/messages", kClaude, "claude-code/1.2.3 (anthropic)", `{"model":"mock/echo","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, true)
	callDataPlane("POST", "/v1/chat/completions", kCodex, "codex-cli/0.5 (openai)", `{"model":"mock/echo","messages":[{"role":"user","content":"hi"}]}`, false)
	callDataPlane("POST", "/mcp", kCurl, "curl/8.6.0", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, false)
	callDataPlane("GET", "/v1/models", kUnknown, secretUA, "", false)

	// 1. 成员本人 GET /portal/api/keys 应返回每把个人 key 的 last_client，未使用 key 省略该字段且不暴露 hash。
	portalReq := httptest.NewRequest("GET", "/portal/api/keys", nil)
	portalReq.AddCookie(bobCookie)
	portalW := httptest.NewRecorder()
	h.ServeHTTP(portalW, portalReq)
	if portalW.Code != http.StatusOK {
		t.Fatalf("GET /portal/api/keys = %d: %s", portalW.Code, portalW.Body.String())
	}
	if strings.Contains(portalW.Body.String(), `"hash"`) || strings.Contains(portalW.Body.String(), "CustomAgent") || strings.Contains(portalW.Body.String(), "v9x-ua-probe") {
		t.Fatalf("GET /portal/api/keys 泄露 hash 或原始 UA: %s", portalW.Body.String())
	}
	var portalResp struct {
		Keys []access.StoredKey `json:"keys"`
	}
	if err := json.Unmarshal(portalW.Body.Bytes(), &portalResp); err != nil {
		t.Fatal(err)
	}
	portalByID := map[string]access.StoredKey{}
	for _, k := range portalResp.Keys {
		portalByID[k.ID] = k
	}
	wantClients := map[string]string{
		mClaude.ID:  "claude-code",
		mCodex.ID:   "codex",
		mCurl.ID:    "curl",
		mUnknown.ID: "other",
		mUnused.ID:  "",
	}
	for id, want := range wantClients {
		if got := portalByID[id].LastClient; got != want {
			t.Fatalf("GET /portal/api/keys key=%s last_client=%q, want %q", id, got, want)
		}
	}

	// 2. 管理员 GET /admin/api/people/bob/keys 仅含白名单字段且携带 Cache-Control: no-store 与请求 ID。
	adminReq := httptest.NewRequest("GET", "/admin/api/people/bob/keys", nil)
	adminReq.AddCookie(aliceCookie)
	adminW := httptest.NewRecorder()
	h.ServeHTTP(adminW, adminReq)
	if adminW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/people/bob/keys = %d: %s", adminW.Code, adminW.Body.String())
	}
	if adminW.Header().Get("Cache-Control") != "no-store" || adminW.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("响应头缺少 no-store 或请求 ID: %v", adminW.Header())
	}
	var rawAdmin struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal(adminW.Body.Bytes(), &rawAdmin); err != nil {
		t.Fatal(err)
	}
	allowedFields := map[string]bool{
		"id": true, "name": true, "prefix": true, "created_at": true,
		"last_used_at": true, "last_client": true, "last_used_ip": true, "last_used_ip_location": true, "service_account": true,
		"expires_at": true, "allowed_models": true, "sub_budget_micros": true, "sub_budget_currency": true, "ip_allowlist_cidr": true, "limits_unreadable": true,
	}
	if len(rawAdmin.Keys) != 5 {
		t.Fatalf("管理员视图应返回 5 把 key，实际=%d", len(rawAdmin.Keys))
	}
	for _, row := range rawAdmin.Keys {
		for field := range row {
			if !allowedFields[field] {
				t.Fatalf("管理员 key 列表出现白名单外字段 %q: %v", field, row)
			}
		}
		id, _ := row["id"].(string)
		want := wantClients[id]
		got, exists := row["last_client"].(string)
		if want == "" && exists {
			t.Fatalf("未使用 key %s 不应输出 last_client 字段: %v", id, row)
		}
		if want != "" && got != want {
			t.Fatalf("管理员 key %s last_client=%q, want %q", id, got, want)
		}
	}

	// 3. 确认 SQLite 数据库文件与日志状态中彻底不存在原始 User-Agent。
	_, _ = g.Access.SQLiteStore().DB().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	for _, file := range []string{filepath.Join(dir, "tollarch.db"), filepath.Join(dir, "tollarch.db-wal"), filepath.Join(dir, "state.json")} {
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			continue
		}
		for _, forbidden := range []string{"CustomAgent", "SecretToken", "v9x-ua-probe"} {
			if strings.Contains(string(data), forbidden) {
				t.Fatalf("文件 %s 落盘了原始 User-Agent 片段 %q", filepath.Base(file), forbidden)
			}
		}
	}
}

func TestAdminMemberKeysServiceAccountAndRevoke(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "selfhost")
	const publicURL = "https://portal.example.test"
	aliceCookie := issueSessionCookie(t, g, "alice", time.Hour)

	bobPlain1, bobMeta1, err := g.Access.CreateKey("bob", "bob-primary")
	if err != nil {
		t.Fatal(err)
	}
	bobPlain2, _, err := g.Access.CreateKey("bob", "bob-backup")
	if err != nil {
		t.Fatal(err)
	}
	alicePlain, aliceMeta, err := g.Access.CreateKey("alice", "alice-personal")
	if err != nil {
		t.Fatal(err)
	}

	// 创建一个归属 alice 的服务账号及其 key。
	rev0 := uint64(0)
	sa, err := g.Access.SaveServiceAccount(context.Background(), "", access.ServiceAccountChange{
		Revision: &rev0, Name: "Deploy Bot", Owner: "alice", Groups: []string{"eng"},
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "seed-sa"})
	if err != nil {
		t.Fatal(err)
	}
	saRev := sa.Revision
	_, saKey, saPlain, err := g.Access.IssueServiceKey(context.Background(), sa.ID, access.ServiceAccountChange{
		Revision: &saRev, Name: "ci-runner",
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "seed-sa-key"})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 管理员查看 alice 的 key 列表，应包含个人 key（service_account=false）及归属服务账号 key（service_account=true）。
	req := httptest.NewRequest("GET", "/admin/api/people/alice/keys", nil)
	req.AddCookie(aliceCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/people/alice/keys = %d: %s", w.Code, w.Body.String())
	}
	var aliceList struct {
		Keys []access.AdminMemberKey `json:"keys"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &aliceList); err != nil {
		t.Fatal(err)
	}
	if len(aliceList.Keys) != 2 {
		t.Fatalf("alice 应返回 2 把有效 key，实际=%+v", aliceList.Keys)
	}
	foundPersonal, foundSA := false, false
	for _, k := range aliceList.Keys {
		if k.ID == aliceMeta.ID && !k.ServiceAccount {
			foundPersonal = true
		}
		if k.ID == saKey.ID && k.ServiceAccount {
			foundSA = true
		}
	}
	if !foundPersonal || !foundSA {
		t.Fatalf("alice 列表未正确区分个人 key 与服务账号 key: %+v", aliceList.Keys)
	}

	// 2. 未知用户列表返回 404 且带请求 ID。
	ghostReq := httptest.NewRequest("GET", "/admin/api/people/ghost/keys", nil)
	ghostReq.AddCookie(aliceCookie)
	ghostW := httptest.NewRecorder()
	h.ServeHTTP(ghostW, ghostReq)
	if ghostW.Code != http.StatusNotFound || ghostW.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("未知用户查询 = %d reqID=%q, want 404", ghostW.Code, ghostW.Header().Get("X-Tollarch-Request-Id"))
	}

	postAdmin := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", path, strings.NewReader(`{}`))
		r.Header.Set("Origin", publicURL)
		r.Header.Set("Content-Type", "application/json")
		r.AddCookie(aliceCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}

	// 3. 管理员吊销 bob 的第一把个人 key：该 key 立即 401，第二把仍 200，恰好 1 条审计。
	revW := postAdmin("/admin/api/people/bob/keys/" + bobMeta1.ID + "/revoke")
	if revW.Code != http.StatusOK || revW.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("吊销 bob key 失败: %d %s", revW.Code, revW.Body.String())
	}
	checkKey := func(plain string, want int) {
		t.Helper()
		r := httptest.NewRequest("GET", "/v1/models", nil)
		r.Header.Set("Authorization", "Bearer "+plain)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("GET /v1/models status=%d, want %d", rec.Code, want)
		}
	}
	checkKey(bobPlain1, http.StatusUnauthorized)
	checkKey(bobPlain2, http.StatusOK)

	audits, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "person.key.revoke"})
	if err != nil || len(audits) != 1 || audits[0].TargetID != "bob" || !strings.Contains(audits[0].Summary, bobMeta1.ID) {
		t.Fatalf("吊销 bob 个人 key 审计异常: %+v err=%v", audits, err)
	}

	// 4. 重复吊销返回 404 且不新增审计；跨用户吊销返回 404 且不新增审计。
	if dupW := postAdmin("/admin/api/people/bob/keys/" + bobMeta1.ID + "/revoke"); dupW.Code != http.StatusNotFound {
		t.Fatalf("重复吊销 = %d, want 404", dupW.Code)
	}
	if crossW := postAdmin("/admin/api/people/bob/keys/" + aliceMeta.ID + "/revoke"); crossW.Code != http.StatusNotFound {
		t.Fatalf("跨用户吊销 = %d, want 404", crossW.Code)
	}

	// 5. 吊销 alice 名下的服务账号 key：该服务账号 key 立即 401，alice 个人 key 仍 200，新增恰好 1 条审计。
	saRevW := postAdmin("/admin/api/people/alice/keys/" + saKey.ID + "/revoke")
	if saRevW.Code != http.StatusOK {
		t.Fatalf("吊销服务账号 key 失败: %d %s", saRevW.Code, saRevW.Body.String())
	}
	checkKey(saPlain, http.StatusUnauthorized)
	checkKey(alicePlain, http.StatusOK)
	auditsAfter, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "person.key.revoke"})
	if err != nil || len(auditsAfter) != 2 {
		t.Fatalf("服务账号 key 吊销后审计条数应为 2，实际=%d err=%v", len(auditsAfter), err)
	}
}

func TestAdminSignOutUserInvalidatesSessionsWithoutTouchingKeys(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "selfhost")
	const publicURL = "https://portal.example.test"
	aliceCookie := issueSessionCookie(t, g, "alice", time.Hour)
	bobCookie1 := issueSessionCookie(t, g, "bob", time.Hour)
	bobCookie2 := issueSessionCookie(t, g, "bob", time.Hour)
	bobKey, _, err := g.Access.CreateKey("bob", "bob-cli")
	if err != nil {
		t.Fatal(err)
	}
	// 下线前为 bob 签发一个尚未兑换的 connect code，确认强制下线时同步失效。
	ccReq := httptest.NewRequest("POST", "/portal/api/connect-codes", strings.NewReader(`{}`))
	ccReq.Header.Set("Origin", publicURL)
	ccReq.Header.Set("Content-Type", "application/json")
	ccReq.AddCookie(bobCookie1)
	ccW := httptest.NewRecorder()
	h.ServeHTTP(ccW, ccReq)
	if ccW.Code != http.StatusCreated {
		t.Fatalf("签发 connect code 失败: %d %s", ccW.Code, ccW.Body.String())
	}
	var ccResp struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(ccW.Body.Bytes(), &ccResp); err != nil || ccResp.Code == "" {
		t.Fatalf("解析 connect code 失败: err=%v body=%s", err, ccW.Body.String())
	}

	// 管理员对 bob 执行 sign-out。
	req := httptest.NewRequest("POST", "/admin/api/people/bob/sign-out", strings.NewReader(`{}`))
	req.Header.Set("Origin", publicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(aliceCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("POST /admin/api/people/bob/sign-out = %d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}

	// bob 全部旧会话立即返回 401。
	for i, c := range []*http.Cookie{bobCookie1, bobCookie2} {
		meReq := httptest.NewRequest("GET", "/portal/api/me", nil)
		meReq.AddCookie(c)
		meW := httptest.NewRecorder()
		h.ServeHTTP(meW, meReq)
		if meW.Code != http.StatusUnauthorized {
			t.Fatalf("bob 旧会话 #%d 应返回 401，实际=%d", i+1, meW.Code)
		}
	}

	// bob 的个人 key 与管理员自己的会话不受影响；下线前签发的 connect code 应被联动吊销。
	exReq := httptest.NewRequest("POST", "/connect/exchange", strings.NewReader(`{"code":"`+ccResp.Code+`","hostname":"laptop","client":"api"}`))
	exReq.Header.Set("Content-Type", "application/json")
	exW := httptest.NewRecorder()
	h.ServeHTTP(exW, exReq)
	if exW.Code != http.StatusUnauthorized {
		t.Fatalf("sign-out 后旧 connect code 兑换应返回 401，实际=%d body=%s", exW.Code, exW.Body.String())
	}

	keyReq := httptest.NewRequest("GET", "/v1/models", nil)
	keyReq.Header.Set("Authorization", "Bearer "+bobKey)
	keyW := httptest.NewRecorder()
	h.ServeHTTP(keyW, keyReq)
	if keyW.Code != http.StatusOK {
		t.Fatalf("bob API key 不应受 sign-out 影响，实际=%d", keyW.Code)
	}

	aliceMe := httptest.NewRequest("GET", "/portal/api/me", nil)
	aliceMe.AddCookie(aliceCookie)
	aliceMeW := httptest.NewRecorder()
	h.ServeHTTP(aliceMeW, aliceMe)
	if aliceMeW.Code != http.StatusOK {
		t.Fatalf("管理员本人会话不应受影响，实际=%d", aliceMeW.Code)
	}

	// 未知用户返回 404 且不写审计。
	ghostReq := httptest.NewRequest("POST", "/admin/api/people/ghost/sign-out", strings.NewReader(`{}`))
	ghostReq.Header.Set("Origin", publicURL)
	ghostReq.Header.Set("Content-Type", "application/json")
	ghostReq.AddCookie(aliceCookie)
	ghostW := httptest.NewRecorder()
	h.ServeHTTP(ghostW, ghostReq)
	if ghostW.Code != http.StatusNotFound {
		t.Fatalf("未知用户 sign-out = %d, want 404", ghostW.Code)
	}

	audits, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "person.session.sign_out"})
	if err != nil || len(audits) != 1 || audits[0].TargetID != "bob" || audits[0].RequestID == "" {
		t.Fatalf("person.session.sign_out 审计异常: %+v err=%v", audits, err)
	}
}

func TestPortalSignOutOthersReissuesCurrentCookieWithoutExtendingTTL(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "selfhost")
	const publicURL = "https://portal.example.test"

	// 当前浏览器 Cookie 仅剩 5 分钟寿命，另一台浏览器 Cookie 剩余 12 小时。
	currentCookie := issueSessionCookie(t, g, "bob", 5*time.Minute)
	otherCookie := issueSessionCookie(t, g, "bob", 12*time.Hour)
	oldExp := extractSessionExp(t, currentCookie)
	bobKey, _, err := g.Access.CreateKey("bob", "bob-laptop")
	if err != nil {
		t.Fatal(err)
	}

	// 执行「退出其他设备」。
	req := httptest.NewRequest("POST", "/portal/api/session/sign-out-others", strings.NewReader(`{}`))
	req.Header.Set("Origin", publicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(currentCookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("POST /portal/api/session/sign-out-others = %d headers=%v body=%s", w.Code, w.Header(), w.Body.String())
	}
	cookies := w.Result().Cookies()
	if len(cookies) != 1 {
		t.Fatalf("预期重签发 1 个会话 Cookie，实际=%d", len(cookies))
	}
	newCookie := cookies[0]
	newExp := extractSessionExp(t, newCookie)
	if newExp > oldExp || newCookie.MaxAge <= 0 || newCookie.MaxAge > 300 {
		t.Fatalf("重签发会话非法延长了有效期: oldExp=%d newExp=%d maxAge=%d", oldExp, newExp, newCookie.MaxAge)
	}

	// 新 Cookie 访问 /portal/api/me 返回 200，原 Cookie 与其他浏览器 Cookie 均返回 401。
	checkMe := func(c *http.Cookie, want int, label string) {
		t.Helper()
		r := httptest.NewRequest("GET", "/portal/api/me", nil)
		r.AddCookie(c)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Fatalf("%s 访问 /portal/api/me = %d, want %d", label, rec.Code, want)
		}
	}
	checkMe(newCookie, http.StatusOK, "新 Cookie")
	checkMe(currentCookie, http.StatusUnauthorized, "原旧 Cookie")
	checkMe(otherCookie, http.StatusUnauthorized, "其他浏览器 Cookie")

	// 个人 API key 不受影响。
	keyReq := httptest.NewRequest("GET", "/v1/models", nil)
	keyReq.Header.Set("Authorization", "Bearer "+bobKey)
	keyW := httptest.NewRecorder()
	h.ServeHTTP(keyW, keyReq)
	if keyW.Code != http.StatusOK {
		t.Fatalf("个人 API key 不应受 sign-out-others 影响，实际=%d", keyW.Code)
	}

	// 恰好 1 条 session.sign_out_others 审计。
	audits, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "session.sign_out_others"})
	if err != nil || len(audits) != 1 || audits[0].TargetID != "bob" || audits[0].Actor != "bob" {
		t.Fatalf("session.sign_out_others 审计异常: %+v err=%v", audits, err)
	}

	// 非 selfhost 模式下，使用 API key 调用 sign-out-others 也必须返回 403，匿名返回 401。
	gDemo, hDemo, _ := newMemberKeysTestEnv(t, "demo")
	demoKey, _, err := gDemo.Access.CreateKey("bob", "demo-cli")
	if err != nil {
		t.Fatal(err)
	}
	apiKeyReq := httptest.NewRequest("POST", "/portal/api/session/sign-out-others", strings.NewReader(`{}`))
	apiKeyReq.Header.Set("Authorization", "Bearer "+demoKey)
	apiKeyReq.Header.Set("Content-Type", "application/json")
	apiKeyW := httptest.NewRecorder()
	hDemo.ServeHTTP(apiKeyW, apiKeyReq)
	if apiKeyW.Code != http.StatusForbidden || apiKeyW.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("demo 模式 API key 调用 sign-out-others = %d reqID=%q, want 403", apiKeyW.Code, apiKeyW.Header().Get("X-Tollarch-Request-Id"))
	}
	anonReq := httptest.NewRequest("POST", "/portal/api/session/sign-out-others", strings.NewReader(`{}`))
	anonReq.Header.Set("Content-Type", "application/json")
	anonW := httptest.NewRecorder()
	hDemo.ServeHTTP(anonW, anonReq)
	if anonW.Code != http.StatusUnauthorized || anonW.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("demo 模式匿名调用 sign-out-others = %d reqID=%q, want 401", anonW.Code, anonW.Header().Get("X-Tollarch-Request-Id"))
	}
}

func TestMemberKeysRoutesRejectAPIKeysInDemoProfileAndPreserveNoStore(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "demo")
	const publicURL = "https://portal.example.test"
	bobCookie := issueSessionCookie(t, g, "bob", time.Hour)

	aliceKey, aliceMeta, err := g.Access.CreateKey("alice", "alice-demo-key")
	if err != nil {
		t.Fatal(err)
	}
	bobKey, bobMeta, err := g.Access.CreateKey("bob", "bob-demo-key")
	if err != nil {
		t.Fatal(err)
	}

	routes := []struct {
		method, path, body string
		isAdmin            bool
	}{
		{"GET", "/admin/api/people/bob/keys", "", true},
		{"POST", "/admin/api/people/bob/keys/" + bobMeta.ID + "/revoke", `{}`, true},
		{"POST", "/admin/api/people/bob/sign-out", `{}`, true},
		{"POST", "/portal/api/session/sign-out-others", `{}`, false},
		{"GET", "/portal/api/sign-ins", "", false},
		{"POST", "/portal/api/sign-ins/missing/end", `{}`, false},
		{"GET", "/admin/api/people/bob/sign-ins", "", true},
		{"POST", "/admin/api/people/bob/sign-ins/missing/end", `{}`, true},
	}

	for _, rt := range routes {
		// 1. 管理员与成员的个人 API key（Bearer 与 x-api-key）在 demo 模式下均返回 403、带 no-store 与请求 ID，且不写入 last_client/last_used_at。
		for _, tc := range []struct {
			name, hdr, val string
		}{
			{"admin_bearer", "Authorization", "Bearer " + aliceKey},
			{"admin_x_api_key", "x-api-key", aliceKey},
			{"member_bearer", "Authorization", "Bearer " + bobKey},
		} {
			req := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
			if rt.body != "" {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set(tc.hdr, tc.val)
			req.Header.Set("User-Agent", "claude-code/1.9.0")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("demo %s %s (%s) = %d cc=%q reqID=%q, want 403+no-store", rt.method, rt.path, tc.name, w.Code, w.Header().Get("Cache-Control"), w.Header().Get("X-Tollarch-Request-Id"))
			}
		}

		// 2. 匿名调用返回 401 且带 no-store 与请求 ID。
		anonReq := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
		if rt.body != "" {
			anonReq.Header.Set("Content-Type", "application/json")
		}
		anonW := httptest.NewRecorder()
		h.ServeHTTP(anonW, anonReq)
		if anonW.Code != http.StatusUnauthorized || anonW.Header().Get("Cache-Control") != "no-store" || anonW.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("demo anon %s %s = %d cc=%q reqID=%q, want 401+no-store", rt.method, rt.path, anonW.Code, anonW.Header().Get("Cache-Control"), anonW.Header().Get("X-Tollarch-Request-Id"))
		}

		// 3. 成员 Cookie 访问管理员路由返回 403 且带 no-store 与请求 ID。
		if rt.isAdmin {
			memReq := httptest.NewRequest(rt.method, rt.path, strings.NewReader(rt.body))
			if rt.body != "" {
				memReq.Header.Set("Origin", publicURL)
				memReq.Header.Set("Content-Type", "application/json")
			}
			memReq.AddCookie(bobCookie)
			memW := httptest.NewRecorder()
			h.ServeHTTP(memW, memReq)
			if memW.Code != http.StatusForbidden || memW.Header().Get("Cache-Control") != "no-store" || memW.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("demo member cookie %s %s = %d cc=%q reqID=%q, want 403+no-store", rt.method, rt.path, memW.Code, memW.Header().Get("Cache-Control"), memW.Header().Get("X-Tollarch-Request-Id"))
			}
		}
	}

	// 核验被拒绝的管理员/成员个人 key 均未污染 last_used_at 或 last_client。
	for _, tc := range []struct {
		user, keyID string
	}{
		{"alice", aliceMeta.ID},
		{"bob", bobMeta.ID},
	} {
		keys := g.Access.ListKeys(tc.user)
		if len(keys) != 1 || keys[0].ID != tc.keyID || !keys[0].LastUse.IsZero() || keys[0].LastClient != "" {
			t.Fatalf("被拒请求污染了 %s 的密钥使用元数据: %+v", tc.user, keys)
		}
	}
}

func TestDataPlaneReadOnlyRoutesTrackLastClientAndPreserveContracts(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "selfhost")
	bobKey, bobMeta, err := g.Access.CreateKey("bob", "bob-readonly")
	if err != nil {
		t.Fatal(err)
	}

	// 1. GET /v1/me/limits 记录 last_client 与 last_used_at，并保留 401/405/Vary/no-store 契约。
	anonLimits := httptest.NewRequest("GET", "/v1/me/limits", nil)
	anonLimitsW := httptest.NewRecorder()
	h.ServeHTTP(anonLimitsW, anonLimits)
	if anonLimitsW.Code != http.StatusUnauthorized || anonLimitsW.Header().Get("X-Tollarch-Request-Id") == "" ||
		anonLimitsW.Header().Get("Cache-Control") != "no-store" || anonLimitsW.Header().Get("Vary") != "Authorization, X-API-Key, Cookie" {
		t.Fatalf("匿名 GET /v1/me/limits 契约异常: %d %v", anonLimitsW.Code, anonLimitsW.Header())
	}

	headLimits := httptest.NewRequest("HEAD", "/v1/me/limits", nil)
	headLimitsW := httptest.NewRecorder()
	h.ServeHTTP(headLimitsW, headLimits)
	if headLimitsW.Code != http.StatusMethodNotAllowed || headLimitsW.Header().Get("Allow") != "GET" || headLimitsW.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("HEAD /v1/me/limits 应透传原 handler 返回 405+Allow: %d %v", headLimitsW.Code, headLimitsW.Header())
	}

	limitsReq := httptest.NewRequest("GET", "/v1/me/limits", nil)
	limitsReq.Header.Set("Authorization", "Bearer "+bobKey)
	limitsReq.Header.Set("User-Agent", "Cursor/0.46.0")
	limitsW := httptest.NewRecorder()
	h.ServeHTTP(limitsW, limitsReq)
	if limitsW.Code != http.StatusOK {
		t.Fatalf("GET /v1/me/limits = %d: %s", limitsW.Code, limitsW.Body.String())
	}
	if keys := g.Access.ListKeys("bob"); len(keys) != 1 || keys[0].ID != bobMeta.ID || keys[0].LastClient != "cursor" || keys[0].LastUse.IsZero() {
		t.Fatalf("GET /v1/me/limits 未更新 last_client/last_used_at: %+v", keys)
	}

	// 2. GET / HEAD /.well-known/agent-skills/index.json 记录 last_client 且保留 401/Vary/no-store 契约。
	anonSkills := httptest.NewRequest("GET", "/.well-known/agent-skills/index.json", nil)
	anonSkillsW := httptest.NewRecorder()
	h.ServeHTTP(anonSkillsW, anonSkills)
	if anonSkillsW.Code != http.StatusUnauthorized || anonSkillsW.Header().Get("X-Tollarch-Request-Id") == "" ||
		anonSkillsW.Header().Get("Cache-Control") != "no-store" || anonSkillsW.Header().Get("Vary") != "Authorization, X-API-Key" {
		t.Fatalf("匿名 GET /.well-known/agent-skills/index.json 契约异常: %d %v", anonSkillsW.Code, anonSkillsW.Header())
	}

	getSkills := httptest.NewRequest("GET", "/.well-known/agent-skills/index.json", nil)
	getSkills.Header.Set("Authorization", "Bearer "+bobKey)
	getSkills.Header.Set("User-Agent", "OpenAI/Python 1.55.0")
	getSkillsW := httptest.NewRecorder()
	h.ServeHTTP(getSkillsW, getSkills)
	if getSkillsW.Code != http.StatusOK {
		t.Fatalf("GET /.well-known/agent-skills/index.json = %d: %s", getSkillsW.Code, getSkillsW.Body.String())
	}
	if keys := g.Access.ListKeys("bob"); len(keys) != 1 || keys[0].LastClient != "openai-sdk" {
		t.Fatalf("GET /.well-known/agent-skills/index.json 未更新 last_client=openai-sdk: %+v", keys)
	}

	headSkills := httptest.NewRequest("HEAD", "/.well-known/agent-skills/index.json", nil)
	headSkills.Header.Set("Authorization", "Bearer "+bobKey)
	headSkills.Header.Set("User-Agent", "Anthropic/JS 0.30.0")
	headSkillsW := httptest.NewRecorder()
	h.ServeHTTP(headSkillsW, headSkills)
	if headSkillsW.Code != http.StatusOK || headSkillsW.Body.Len() != 0 {
		t.Fatalf("HEAD /.well-known/agent-skills/index.json = %d bodyLen=%d", headSkillsW.Code, headSkillsW.Body.Len())
	}
	if keys := g.Access.ListKeys("bob"); len(keys) != 1 || keys[0].LastClient != "anthropic-sdk" {
		t.Fatalf("HEAD /.well-known/agent-skills/index.json 未更新 last_client=anthropic-sdk: %+v", keys)
	}
}

func TestDisabledServiceAccountKeyReturns401WithoutMutatingLastClient(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "selfhost")
	aliceCookie := issueSessionCookie(t, g, "alice", time.Hour)

	rev0 := uint64(0)
	sa, err := g.Access.SaveServiceAccount(context.Background(), "", access.ServiceAccountChange{
		Revision: &rev0, Name: "Disabled Bot", Owner: "alice", Groups: []string{"eng"},
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-sa"})
	if err != nil {
		t.Fatal(err)
	}
	saRev := sa.Revision
	saRev, saKey, saPlain, err := g.Access.IssueServiceKey(context.Background(), sa.ID, access.ServiceAccountChange{
		Revision: &saRev, Name: "runner",
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-sa-k"})
	if err != nil {
		t.Fatal(err)
	}

	// 停用前以 curl 成功调用，记录基线 last_client 与 last_used_at。
	req1 := httptest.NewRequest("GET", "/v1/models", nil)
	req1.Header.Set("Authorization", "Bearer "+saPlain)
	req1.Header.Set("User-Agent", "curl/8.5.0")
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, req1)
	if w1.Code != http.StatusOK {
		t.Fatalf("启用状态服务账号调用 = %d, want 200", w1.Code)
	}

	fetchSAKey := func() access.AdminMemberKey {
		t.Helper()
		req := httptest.NewRequest("GET", "/admin/api/people/alice/keys", nil)
		req.AddCookie(aliceCookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /admin/api/people/alice/keys = %d", w.Code)
		}
		var out struct {
			Keys []access.AdminMemberKey `json:"keys"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		for _, k := range out.Keys {
			if k.ID == saKey.ID {
				return k
			}
		}
		t.Fatalf("未找到服务账号 key %s", saKey.ID)
		return access.AdminMemberKey{}
	}
	before := fetchSAKey()
	if before.LastClient != "curl" || before.LastUsedAt == nil {
		t.Fatalf("停用前基线异常: %+v", before)
	}

	// 停用服务账号后再用 claude-code 调用必须 401，且不改写 last_client 与 last_used_at。
	if _, err := g.Access.SetServiceAccountDisabled(context.Background(), sa.ID, &saRev, true, access.AuditEvent{Actor: "alice", RequestID: "req-dis"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	req2 := httptest.NewRequest("GET", "/v1/models", nil)
	req2.Header.Set("Authorization", "Bearer "+saPlain)
	req2.Header.Set("User-Agent", "claude-code/2.1.0")
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req2)
	if w2.Code != http.StatusUnauthorized {
		t.Fatalf("停用服务账号调用 = %d, want 401", w2.Code)
	}
	after := fetchSAKey()
	if after.LastClient != "curl" || after.LastUsedAt == nil || !after.LastUsedAt.Equal(*before.LastUsedAt) {
		t.Fatalf("停用服务账号 401 改写了使用元数据: before=%+v after=%+v", before, after)
	}
}

func TestAdminMemberKeysExposeLimitsAndExpiry(t *testing.T) {
	g, h, _ := newMemberKeysTestEnv(t, "selfhost")
	aliceCookie := issueSessionCookie(t, g, "alice", time.Hour)
	ctx := context.Background()

	expires := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	budget := int64(12_500_000)
	_, scopedMeta, err := g.Access.CreateScopedKey(ctx, "alice", "scoped", access.ScopedKeyOptions{
		ExpiresAt: &expires, AllowedModels: []string{"tollarch/coding", "demo-*"}, SubBudgetMicros: &budget, SubBudgetCurrency: "USD", IPAllowlistCIDR: "203.0.113.0/24",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, modelIPMeta, err := g.Access.CreateScopedKey(ctx, "alice", "model-ip", access.ScopedKeyOptions{
		AllowedModels: []string{"tollarch/coding"}, IPAllowlistCIDR: "198.51.100.0/24",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, plainMeta, err := g.Access.CreateKey("alice", "plain")
	if err != nil {
		t.Fatal(err)
	}
	rev0 := uint64(0)
	sa, err := g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{
		Revision: &rev0, Name: "Deploy Bot", Owner: "alice", Groups: []string{"eng"},
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "seed-sa"})
	if err != nil {
		t.Fatal(err)
	}
	saRev := sa.Revision
	_, saKey, _, err := g.Access.IssueServiceKey(ctx, sa.ID, access.ServiceAccountChange{
		Revision: &saRev, Name: "runner",
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "seed-sa-key"})
	if err != nil {
		t.Fatal(err)
	}

	list := func() map[string]map[string]any {
		t.Helper()
		req := httptest.NewRequest("GET", "/admin/api/people/alice/keys", nil)
		req.AddCookie(aliceCookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /admin/api/people/alice/keys = %d: %s", w.Code, w.Body.String())
		}
		var out struct {
			Keys []map[string]any `json:"keys"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		byID := map[string]map[string]any{}
		for _, row := range out.Keys {
			id, _ := row["id"].(string)
			byID[id] = row
		}
		return byID
	}

	got := list()
	scoped := got[scopedMeta.ID]
	if scoped == nil {
		t.Fatalf("scoped key missing: %+v", got)
	}
	if scoped["expires_at"] != "2027-01-15T00:00:00Z" {
		t.Errorf("expires_at = %v, want 2027-01-15T00:00:00Z", scoped["expires_at"])
	}
	if scoped["sub_budget_micros"] != float64(budget) {
		t.Errorf("sub_budget_micros = %v, want %d", scoped["sub_budget_micros"], budget)
	}
	if scoped["sub_budget_currency"] != "USD" {
		t.Errorf("sub_budget_currency = %v, want USD", scoped["sub_budget_currency"])
	}
	if _, ok := scoped["limits_unreadable"]; ok {
		t.Errorf("readable key has limits_unreadable: %v", scoped)
	}
	if models, ok := scoped["allowed_models"].([]any); !ok || len(models) != 2 || models[0] != "tollarch/coding" || models[1] != "demo-*" {
		t.Errorf("allowed_models = %v, want [tollarch/coding demo-*]", scoped["allowed_models"])
	}
	if scoped["ip_allowlist_cidr"] != "203.0.113.0/24" {
		t.Errorf("ip_allowlist_cidr = %v, want 203.0.113.0/24", scoped["ip_allowlist_cidr"])
	}
	modelIP := got[modelIPMeta.ID]
	if modelIP == nil {
		t.Fatalf("model-ip key missing: %+v", got)
	}
	if models, ok := modelIP["allowed_models"].([]any); !ok || len(models) != 1 || models[0] != "tollarch/coding" {
		t.Errorf("model-ip allowed_models = %v, want [tollarch/coding]", modelIP["allowed_models"])
	}
	if modelIP["ip_allowlist_cidr"] != "198.51.100.0/24" {
		t.Errorf("model-ip ip_allowlist_cidr = %v, want 198.51.100.0/24", modelIP["ip_allowlist_cidr"])
	}
	if _, ok := modelIP["limits_unreadable"]; ok {
		t.Errorf("model-ip key has limits_unreadable: %v", modelIP)
	}
	for _, field := range []string{"expires_at", "sub_budget_micros", "sub_budget_currency"} {
		if _, ok := modelIP[field]; ok {
			t.Errorf("model-ip key should omit %s: %v", field, modelIP)
		}
	}
	for _, id := range []string{plainMeta.ID, saKey.ID} {
		row := got[id]
		if row == nil {
			t.Fatalf("key %s missing: %+v", id, got)
		}
		for _, field := range []string{"expires_at", "allowed_models", "sub_budget_micros", "sub_budget_currency", "ip_allowlist_cidr", "limits_unreadable"} {
			if _, ok := row[field]; ok {
				t.Errorf("key %s should omit %s: %v", id, field, row)
			}
		}
	}

	db := g.Access.SQLiteStore().DB()
	damages := []struct {
		name string
		set  string
	}{
		{"budget", `sub_budget_micros = 'five'`},
		{"currency", `sub_budget_currency = '?'`},
		{"expiry", `expires_at = 'tomorrow'`},
		{"models", `allowed_models_json = '["pool'`},
		{"ip", `ip_allowlist_cidr = 'not-a-cidr'`},
	}
	for _, damage := range damages {
		t.Run(damage.name, func(t *testing.T) {
			_, meta, err := g.Access.CreateScopedKey(ctx, "alice", "damaged-"+damage.name, access.ScopedKeyOptions{
				ExpiresAt: &expires, SubBudgetMicros: &budget, SubBudgetCurrency: "USD",
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE api_keys SET `+damage.set+` WHERE id = ?`, meta.ID); err != nil {
				t.Fatal(err)
			}
			row := list()[meta.ID]
			if row == nil {
				t.Fatal("damaged key missing from the admin list")
			}
			if row["limits_unreadable"] != true {
				t.Errorf("limits_unreadable = %v, want true: %v", row["limits_unreadable"], row)
			}
			for _, field := range []string{"expires_at", "allowed_models", "sub_budget_micros", "sub_budget_currency", "ip_allowlist_cidr"} {
				if _, ok := row[field]; ok {
					t.Errorf("damaged key shows %s = %v: %v", field, row[field], row)
				}
			}
		})
	}
}
