package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func doVisibilityReq(h http.Handler, method, body string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, "https://portal.example.test/admin/api/settings/member-visibility", strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, "https://portal.example.test/admin/api/settings/member-visibility", nil)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func sameOriginJSONHeaders() map[string]string {
	return map[string]string{
		"Origin":         "https://portal.example.test",
		"Sec-Fetch-Site": "same-origin",
		"Content-Type":   "application/json",
	}
}

func TestMemberVisibilityAdminPlaneIsolationAndValidation(t *testing.T) {
	for _, profile := range []string{"selfhost", "demo", ""} {
		t.Run("profile_"+profile, func(t *testing.T) {
			g, h, _ := newMemberKeysTestEnv(t, profile)
			adminCookie := issueSessionCookie(t, g, "alice", time.Hour)
			memberCookie := issueSessionCookie(t, g, "bob", time.Hour)

			// 签发管理员和成员个人密钥，用于校验任意 profile 下 API Key 均返回 403 且不触发密钥使用元数据更新。
			adminKey, _, err := g.Access.CreateKey("alice", "admin-cli")
			if err != nil {
				t.Fatal(err)
			}
			memberKey, _, err := g.Access.CreateKey("bob", "member-cli")
			if err != nil {
				t.Fatal(err)
			}

			cases := []struct {
				name    string
				method  string
				body    string
				cookie  *http.Cookie
				headers map[string]string
				want    int
			}{
				{name: "anonymous_get", method: http.MethodGet, want: http.StatusUnauthorized},
				{name: "anonymous_put", method: http.MethodPut, body: `{"show_providers":false,"revision":0}`, headers: sameOriginJSONHeaders(), want: http.StatusUnauthorized},
				{name: "member_session_get", method: http.MethodGet, cookie: memberCookie, want: http.StatusForbidden},
				{name: "member_session_put", method: http.MethodPut, body: `{"show_providers":false,"revision":0}`, cookie: memberCookie, headers: sameOriginJSONHeaders(), want: http.StatusForbidden},
				{name: "admin_bearer_key_get", method: http.MethodGet, headers: map[string]string{"Authorization": "Bearer " + adminKey, "User-Agent": "curl/8.0"}, want: http.StatusForbidden},
				{name: "admin_x_api_key_put", method: http.MethodPut, body: `{"show_providers":false,"revision":0}`, headers: map[string]string{"X-API-Key": adminKey, "Origin": "https://portal.example.test", "Content-Type": "application/json"}, want: http.StatusForbidden},
				{name: "member_google_key_get", method: http.MethodGet, headers: map[string]string{"X-Goog-Api-Key": memberKey, "User-Agent": "curl/8.0"}, want: http.StatusForbidden},
				{name: "admin_cookie_plus_key_get", method: http.MethodGet, cookie: adminCookie, headers: map[string]string{"Authorization": "Bearer " + adminKey}, want: http.StatusForbidden},
				{name: "admin_put_cross_origin", method: http.MethodPut, body: `{"show_providers":false,"revision":0}`, cookie: adminCookie, headers: map[string]string{"Origin": "https://evil.example", "Content-Type": "application/json"}, want: http.StatusForbidden},
				{name: "admin_put_missing_origin", method: http.MethodPut, body: `{"show_providers":false,"revision":0}`, cookie: adminCookie, headers: map[string]string{"Content-Type": "application/json"}, want: http.StatusForbidden},
				{name: "admin_put_wrong_content_type", method: http.MethodPut, body: `{"show_providers":false,"revision":0}`, cookie: adminCookie, headers: map[string]string{"Origin": "https://portal.example.test", "Content-Type": "text/plain"}, want: http.StatusUnsupportedMediaType},
			}
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					rec := doVisibilityReq(h, tc.method, tc.body, tc.cookie, tc.headers)
					if rec.Code != tc.want {
						t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.want, rec.Body.String())
					}
					if rec.Header().Get("X-Tollarch-Request-Id") == "" {
						t.Fatalf("缺少 X-Tollarch-Request-Id 响应头")
					}
					if rec.Header().Get("Cache-Control") != "no-store" {
						t.Fatalf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
					}
				})
			}

			// 校验 API 密钥被提前拒绝时未触发 AuthenticateRequest，last_used_at / last_client 保持为空。
			for _, user := range []string{"alice", "bob"} {
				for _, meta := range g.Access.ListKeys(user) {
					if !meta.LastUse.IsZero() || meta.LastClient != "" {
						t.Fatalf("管理端点拒绝密钥后不应写入使用元数据: user=%s meta=%+v", user, meta)
					}
				}
			}

			// 校验严格解码：未知字段、缺字段、null、负修订号、尾部多余 token、超长载荷全部拒绝且不写审计。
			invalidPayloads := []struct {
				name string
				body string
				want int
			}{
				{name: "unknown_field", body: `{"show_providers":false,"revision":0,"extra":1}`, want: http.StatusBadRequest},
				{name: "missing_show_providers", body: `{"revision":0}`, want: http.StatusBadRequest},
				{name: "null_show_providers", body: `{"show_providers":null,"revision":0}`, want: http.StatusBadRequest},
				{name: "missing_revision", body: `{"show_providers":false}`, want: http.StatusBadRequest},
				{name: "negative_revision", body: `{"show_providers":false,"revision":-1}`, want: http.StatusBadRequest},
				{name: "trailing_json", body: `{"show_providers":false,"revision":0}{}`, want: http.StatusBadRequest},
				{name: "oversized_body", body: `{"show_providers":false,"revision":0,"pad":"` + strings.Repeat("x", 5000) + `"}`, want: http.StatusRequestEntityTooLarge},
			}
			for _, tc := range invalidPayloads {
				t.Run(tc.name, func(t *testing.T) {
					rec := doVisibilityReq(h, http.MethodPut, tc.body, adminCookie, sameOriginJSONHeaders())
					if rec.Code != tc.want {
						t.Fatalf("status = %d, want %d; body=%s", rec.Code, tc.want, rec.Body.String())
					}
				})
			}
			events, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{TargetKind: memberVisibilityKind, Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			if len(events) != 0 {
				t.Fatalf("无效写请求不应产生审计记录，实际=%d", len(events))
			}
		})
	}
}

func TestMemberVisibilityCASConsistencyAuditAndRestartRecovery(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")

	buildGateway := func(t *testing.T) (*Gateway, http.Handler, *http.Cookie) {
		t.Helper()
		g := newOIDCTestGateway(t, oidcTestGatewayOpts{
			Profile: "selfhost", PublicURL: "https://portal.example.test",
			DatabasePath: dbPath,
			Users:        map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins", "eng"}}, "bob": {Name: "Bob", Groups: []string{"eng"}}},
			Groups:       map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}, "eng": {Allow: []string{"model:*"}}},
			Plugins: []*manifest.Manifest{{
				ID: "model-mock", Kind: manifest.KindModel, Name: "Mock",
				Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"echo"},
				Upstream: manifest.Upstream{Protocol: "mock"},
			}},
			UseSessionVersions: true,
		})
		return g, g.Handler(), issueSessionCookie(t, g, "alice", time.Hour)
	}

	g1, h1, adminCookie1 := buildGateway(t)

	// 1. 默认值为 true，revision=0。
	rec := doVisibilityReq(h1, http.MethodGet, "", adminCookie1, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var got memberVisibilityResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.ShowProviders || got.Revision != 0 {
		t.Fatalf("默认配置 = %+v, want {ShowProviders:true Revision:0}", got)
	}

	// 2. 首次 PUT(revision=0 -> false) 成功，revision=1，且写入恰好 1 条审计记录。
	rec = doVisibilityReq(h1, http.MethodPut, `{"show_providers":false,"revision":0}`, adminCookie1, sameOriginJSONHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT status = %d, body=%s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.ShowProviders || got.Revision != 1 {
		t.Fatalf("更新后配置 = %+v, want {ShowProviders:false Revision:1}", got)
	}

	// 3. 过期 revision=0 冲突返回 409，且不增加审计记录。
	rec = doVisibilityReq(h1, http.MethodPut, `{"show_providers":true,"revision":0}`, adminCookie1, sameOriginJSONHeaders())
	if rec.Code != http.StatusConflict {
		t.Fatalf("过期 revision 应返回 409，实际=%d body=%s", rec.Code, rec.Body.String())
	}

	events, err := g1.Access.QueryAuditEvents(context.Background(), access.AuditQuery{TargetKind: memberVisibilityKind, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 {
		t.Fatalf("首次写入后应恰好有 1 条审计记录，实际=%d", len(events))
	}
	ev := events[0]
	if ev.Action != memberVisibilityAuditAction || ev.TargetKind != memberVisibilityKind || ev.TargetID != memberVisibilityTarget ||
		len(ev.ChangedFields) != 1 || ev.ChangedFields[0] != "show_providers" || ev.Summary != "show_providers: true -> false" {
		t.Fatalf("审计记录不符合预期: %+v", ev)
	}

	// 签发成员密钥以测试重启后首次成员读取是否自动恢复 SQLite 持久化开关。
	memberKey, _, err := g1.Access.CreateKey("bob", "restart-check")
	if err != nil {
		t.Fatal(err)
	}
	_ = g1.Access.Close()

	// 4. 模拟进程重启：全新 Gateway 实例不先调管理端，直接访问成员端 /v1/models 即应按 false 脱敏。
	g2, h2, adminCookie2 := buildGateway(t)
	modelReq := httptest.NewRequest(http.MethodGet, "https://portal.example.test/v1/models", nil)
	modelReq.Header.Set("Authorization", "Bearer "+memberKey)
	modelRec := httptest.NewRecorder()
	h2.ServeHTTP(modelRec, modelReq)
	if modelRec.Code != http.StatusOK {
		t.Fatalf("重启后 /v1/models status=%d body=%s", modelRec.Code, modelRec.Body.String())
	}
	if strings.Contains(modelRec.Body.String(), "mock") {
		t.Fatalf("重启后未自动恢复隐藏模式，/v1/models 泄露供应商: %s", modelRec.Body.String())
	}
	if g2.showProviders() {
		t.Fatalf("重启后 g2.showProviders() 应为 false")
	}

	// 管理员读取同样恢复 revision=1，再次切回 true 产生第 2 条审计记录。
	rec = doVisibilityReq(h2, http.MethodGet, "", adminCookie2, nil)
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got.ShowProviders || got.Revision != 1 {
		t.Fatalf("重启后 GET 配置 = %+v, err=%v", got, err)
	}
	rec = doVisibilityReq(h2, http.MethodPut, `{"show_providers":true,"revision":1}`, adminCookie2, sameOriginJSONHeaders())
	if rec.Code != http.StatusOK {
		t.Fatalf("切回 true 失败: %d %s", rec.Code, rec.Body.String())
	}
	events, err = g2.Access.QueryAuditEvents(context.Background(), access.AuditQuery{TargetKind: memberVisibilityKind, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 || events[0].Summary != "show_providers: false -> true" {
		t.Fatalf("切回 true 后审计记录异常: %+v", events)
	}
}

// 真正未挂载存储的网关：读取返回默认显示态，写入被拒绝且不改变状态（无存储就无审计）。
func TestMemberVisibilityNoStoreRejectsWrites(t *testing.T) {
	ledger := meter.New()
	g := New(&config.Config{PublicURL: "http://tollarch.test"}, nil, ledger, catalog.New())
	if g.visibilityStore() != nil {
		t.Fatal("测试前提：网关不应挂载存储")
	}
	show, rev, err := g.readMemberVisibility(context.Background())
	if err != nil || !show || rev != 0 || !g.showProviders() {
		t.Fatalf("无存储默认态 = (%v, %d, %v), want (true, 0, nil)", show, rev, err)
	}
	if _, err := g.updateMemberVisibility(context.Background(), false, 0, g.defaultAuditActor()); !errors.Is(err, errMemberVisibilityNoStore) {
		t.Fatalf("无存储写入应被拒绝，实际 err=%v", err)
	}
	if show, rev := g.visibility(); !show || rev != 0 {
		t.Fatalf("被拒绝的写入不应改变状态: (%v, %d)", show, rev)
	}
	rec := httptest.NewRecorder()
	g.handlePutMemberVisibility(rec, httptest.NewRequest(http.MethodPut, "/admin/api/settings/member-visibility", strings.NewReader(`{"show_providers":false,"revision":0}`)))
	var body struct {
		RequestID string `json:"request_id"`
		Error     struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusServiceUnavailable || body.Error.Type != "ledger_unavailable" || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("无存储 PUT 应返回带 request ID 的 503 ledger_unavailable: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}

// 开关与 revision 在同一把锁下读取：并发写入期间读到的组合必须来自同一次写入。
func TestMemberVisibilityReadsValueAndRevisionTogether(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				// 偶数 revision 对应显示，奇数对应隐藏。
				if show, rev := e.g.visibility(); show != (rev%2 == 0) {
					t.Errorf("读到不属于同一次写入的组合: show=%v revision=%d", show, rev)
					return
				}
			}
		}()
	}
	for rev := int64(0); rev < 60; rev++ {
		if _, err := e.g.updateMemberVisibility(ctx, rev%2 == 1, rev, e.g.defaultAuditActor()); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
}

// 磁盘上已关闭、首次读取失败（行损坏或缺字段）时必须按隐藏处理，且失败不被缓存：行修复后恢复为持久化值。
func TestMemberVisibilityColdStartReadFailureFailsClosed(t *testing.T) {
	dir := t.TempDir()
	open := func(t *testing.T) (*Gateway, http.Handler) {
		t.Helper()
		cfg := &config.Config{
			Profile: "selfhost", PublicURL: "https://portal.example.test", Database: filepath.Join(dir, "tollarch.db"),
			Users:  map[string]config.User{"bob": {Name: "Bob", Groups: []string{"eng"}}},
			Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
		}
		plugins := []*manifest.Manifest{{ID: "model-mock", Kind: manifest.KindModel, Name: "Mock", Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"echo"}, Upstream: manifest.Upstream{Protocol: "mock"}}}
		ledger := meter.New()
		g := New(cfg, plugins, ledger, catalog.New())
		if err := g.Access.UseStore(cfg.Database); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = g.Access.Close() })
		return g, g.Handler()
	}
	g1, _ := open(t)
	key, _, err := g1.Access.CreateKey("bob", "cold")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g1.updateMemberVisibility(context.Background(), false, 0, g1.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	_ = g1.Access.Close()

	for _, bad := range []string{`{not json`, `{}`, `{"show_providers":"no"}`} {
		g2, h2 := open(t)
		if _, err := g2.Access.SQLiteStore().DB().Exec(`UPDATE quota_settings SET value=? WHERE kind=? AND target=?`, bad, memberVisibilityKind, memberVisibilityTarget); err != nil {
			t.Fatal(err)
		}
		if g2.showProviders() {
			t.Fatalf("行内容 %q 无法读取时应按隐藏处理", bad)
		}
		req := httptest.NewRequest(http.MethodGet, "https://portal.example.test/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		rec := httptest.NewRecorder()
		h2.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "mock") {
			t.Fatalf("行内容 %q 时成员出口应为隐藏态: %d %s", bad, rec.Code, rec.Body.String())
		}
		// 失败不缓存：行恢复后读到持久化的关闭值，而不是内存初值。
		if _, err := g2.Access.SQLiteStore().DB().Exec(`UPDATE quota_settings SET value=? WHERE kind=? AND target=?`, `{"show_providers":false}`, memberVisibilityKind, memberVisibilityTarget); err != nil {
			t.Fatal(err)
		}
		if g2.showProviders() {
			t.Fatalf("行恢复后应读到已关闭的持久化值")
		}
		if show, rev := g2.visibility(); show || rev != 1 {
			t.Fatalf("恢复后加载结果 = (%v, %d), want (false, 1)", show, rev)
		}
		_ = g2.Access.Close()
	}
}

func normalizeRequestID(raw []byte) string {
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return string(raw)
	}
	if _, ok := doc["request_id"]; ok {
		doc["request_id"] = "<rid>"
	}
	if errObj, ok := doc["error"].(map[string]any); ok {
		if _, ok := errObj["request_id"]; ok {
			errObj["request_id"] = "<rid>"
		}
	}
	out, _ := json.Marshal(doc)
	return string(out)
}

func stripProtocolFields(v any) any {
	switch cur := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(cur))
		for k, val := range cur {
			if k == "client_protocols" || k == "protocols" || k == "protocol" {
				continue
			}
			out[k] = stripProtocolFields(val)
		}
		return out
	case []any:
		out := make([]any, len(cur))
		for i, item := range cur {
			out[i] = stripProtocolFields(item)
		}
		return out
	default:
		return v
	}
}

func assertNoProviderLeaks(t *testing.T, label string, rec *httptest.ResponseRecorder, forbidden []string) {
	t.Helper()
	if rec.Header().Get("X-Tollarch-Provider") != "" || rec.Header().Get("X-Tollarch-Fallback-From") != "" {
		t.Fatalf("%s 隐藏模式下泄露供应商响应头: provider=%q fallback=%q", label, rec.Header().Get("X-Tollarch-Provider"), rec.Header().Get("X-Tollarch-Fallback-From"))
	}
	bodyText := rec.Body.String()
	var parsed any
	if json.Unmarshal(rec.Body.Bytes(), &parsed) == nil {
		if sanitized, err := json.Marshal(stripProtocolFields(parsed)); err == nil {
			bodyText = string(sanitized)
		}
	}
	var all strings.Builder
	all.WriteString(bodyText)
	for k, vals := range rec.Header() {
		all.WriteByte('\n')
		all.WriteString(k)
		all.WriteByte(':')
		all.WriteString(strings.Join(vals, ","))
	}
	lower := strings.ToLower(all.String())
	for _, needle := range forbidden {
		if needle != "" && strings.Contains(lower, strings.ToLower(needle)) {
			t.Fatalf("%s 隐藏模式下泄露 %q:\nheaders=%v\nbody=%s", label, needle, rec.Header(), rec.Body.String())
		}
	}
}

type visibilityGuardEnv struct {
	t            *testing.T
	g            *Gateway
	h            http.Handler
	publicURL    string
	adminCookie  *http.Cookie
	memberCookie *http.Cookie
	memberKey    string
	forbidden    []string
	chatFail429  atomic.Bool
	chatFail401  atomic.Bool
	respFail401  atomic.Bool
	anthFail500  atomic.Bool
	gemFail429   atomic.Bool
	hits         atomic.Int32
	now          time.Time
}

func (v *visibilityGuardEnv) call(method, path, body string, cookie *http.Cookie, headers map[string]string) *httptest.ResponseRecorder {
	var r *http.Request
	if body != "" {
		r = httptest.NewRequest(method, v.publicURL+path, strings.NewReader(body))
	} else {
		r = httptest.NewRequest(method, v.publicURL+path, nil)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	for k, val := range headers {
		r.Header.Set(k, val)
	}
	w := httptest.NewRecorder()
	v.h.ServeHTTP(w, r)
	return w
}

func (v *visibilityGuardEnv) bearer() map[string]string {
	return map[string]string{"Authorization": "Bearer " + v.memberKey, "Content-Type": "application/json"}
}

func (v *visibilityGuardEnv) advanceRouterClock() {
	rs := v.g.router()
	rs.mu.Lock()
	v.now = v.now.Add(time.Minute)
	rs.mu.Unlock()
}

func newVisibilityGuardEnv(t *testing.T) *visibilityGuardEnv {
	t.Helper()
	dir := t.TempDir()
	const publicURL = "https://portal.example.test"
	env := &visibilityGuardEnv{t: t, publicURL: publicURL, now: time.Now()}

	chatAlpha := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env.hits.Add(1)
		switch {
		case env.chatFail401.Load():
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"AcctAlphaSecret bad upstream token"}}`)
		case env.chatFail429.Load():
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
		default:
			var req map[string]any
			_ = json.NewDecoder(r.Body).Decode(&req)
			if stream, _ := req["stream"].(bool); stream {
				writeProtocolReply(w, string(chatAPI), "stream")
			} else {
				writeProtocolReply(w, string(chatAPI), "completion")
			}
		}
	}))
	chatBeta := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		env.hits.Add(1)
		writeProtocolReply(w, string(chatAPI), "completion")
	}))
	respSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		env.hits.Add(1)
		if env.respFail401.Load() {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"message":"AcctRespSecret unauthorized"}}`)
			return
		}
		fmt.Fprint(w, `{"id":"resp-1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":5,"output_tokens":3}}`)
	}))
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		env.hits.Add(1)
		if env.anthFail500.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"message":"AcctAnthSecret internal failure"}}`)
			return
		}
		writeProtocolReply(w, string(messagesAPI), "completion")
	}))
	gemHandler := func(isAlpha bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			env.hits.Add(1)
			if isAlpha && env.gemFail429.Load() {
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"quota hit"}}`)
				return
			}
			if strings.HasSuffix(r.URL.Path, ":countTokens") {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"totalTokens":9}`)
				return
			}
			if strings.HasSuffix(r.URL.Path, ":streamGenerateContent") {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"gem-ok\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":4,\"candidatesTokenCount\":2,\"totalTokenCount\":6}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"gem-ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2,"totalTokenCount":6}}`)
		}
	}
	gemAlpha, gemBeta := httptest.NewServer(gemHandler(true)), httptest.NewServer(gemHandler(false))
	for _, s := range []*httptest.Server{chatAlpha, chatBeta, respSrv, anthSrv, gemAlpha, gemBeta} {
		t.Cleanup(s.Close)
	}

	plugins := []*manifest.Manifest{
		{ID: "model-static-a", Kind: manifest.KindModel, Name: "Static Vendor A", Catalog: &manifest.Catalog{Provider: "staticvendor"}, Models: []string{"echo"}, Upstream: manifest.Upstream{Protocol: "mock"}, Supply: map[string]any{"data_leaves_region": true}},
		{ID: "model-static-b", Kind: manifest.KindModel, Name: "Static Vendor B", Catalog: &manifest.Catalog{Provider: "staticvendorb"}, Models: []string{"echo"}, Priority: -1, Upstream: manifest.Upstream{Protocol: "mock"}},
		{ID: "search-vendor", Kind: manifest.KindTool, Name: "Search Vendor", Category: "web-search@1", Adapter: "mock-search", Supply: map[string]any{"data_leaves_region": true}},
	}
	cat := catalog.New()
	cat.SetModels("openrouter", catalog.Model{ID: "upstream-secret-or", Name: "Claude Sonnet 4 (OpenRouter)", CanonicalID: "anthropic/claude-sonnet-4", Family: "claude", Context: 200000})
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile: "selfhost", PublicURL: publicURL,
		DatabasePath: filepath.Join(dir, "tollarch.db"),
		Users:        map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins", "eng"}}, "bob": {Name: "Bob", Groups: []string{"eng"}}},
		Groups:       map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}, "eng": {Allow: []string{"model:*", "tool:web-search"}}},
		Plugins:      plugins, Catalog: cat, EnableExperimentalHub: true, UseSessionVersions: true,
	})
	rs := g.router()
	rs.mu.Lock()
	rs.now = func() time.Time { return env.now }
	rs.mu.Unlock()

	i64 := func(v int64) *int64 { return &v }
	for _, spec := range []struct {
		id, name, base, provider, depID, pub, up string
		proto                                    modelAPI
		pri                                      int32
		rc                                       *pricing.RateCard
	}{
		{"conn-alpha", "AcctAlphaSecret", chatAlpha.URL, "acme-alpha", "dep-alpha-secret", "shared-chat", "upstream-secret-alpha", chatAPI, 20, &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: i64(1_000_000), OutputMicrodollarsPer1M: i64(2_000_000)}},
		{"conn-beta", "AcctBetaSecret", chatBeta.URL, "acme-beta", "dep-beta-secret", "shared-chat", "upstream-secret-beta", chatAPI, 10, &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: i64(3_000_000), OutputMicrodollarsPer1M: i64(6_000_000)}},
		{"conn-or", "AcctOpenRouterSecret", "https://openrouter.ai/api/v1", "openrouter", "dep-or-secret", "or-single", "upstream-secret-or", chatAPI, 10, &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: i64(2_000_000), OutputMicrodollarsPer1M: i64(4_000_000)}},
		{"conn-resp", "AcctRespSecret", respSrv.URL, "resp-relay", "dep-resp-secret", "shared-resp", "upstream-secret-resp", responsesAPI, 10, nil},
		{"conn-anth", "AcctAnthSecret", anthSrv.URL, "anth-relay", "dep-anth-secret", "shared-claude", "upstream-secret-anth", messagesAPI, 10, nil},
		{"conn-gem-a", "AcctGemAlphaSecret", gemAlpha.URL + "/v1beta", "gem-alpha", "dep-gem-a-secret", "shared-gemini", "upstream-secret-gema", geminiAPI, 20, nil},
		{"conn-gem-b", "AcctGemBetaSecret", gemBeta.URL + "/v1beta", "gem-beta", "dep-gem-b-secret", "shared-gemini", "upstream-secret-gemb", geminiAPI, 10, nil},
	} {
		pSlug := spec.provider
		saved, err := g.saveConnection(Connection{
			ID: spec.id, Name: spec.name, BaseURL: spec.base, ProviderID: &pSlug,
			Deployments: []Deployment{{ID: spec.depID, Name: spec.name, PublicModel: spec.pub, UpstreamModel: spec.up, Protocol: string(spec.proto), Priority: spec.pri, RateCard: spec.rc, Enabled: false}},
		}, true)
		if err != nil {
			t.Fatalf("saveConnection(%s create): %v", spec.id, err)
		}
		saved.Deployments[0].Enabled = true
		if _, err := g.saveConnection(saved, false); err != nil {
			t.Fatalf("saveConnection(%s enable): %v", spec.id, err)
		}
	}

	memberKey, _, err := g.Access.CreateKey("bob", "member-key")
	if err != nil {
		t.Fatal(err)
	}
	env.g, env.h, env.memberKey = g, g.Handler(), memberKey
	env.adminCookie = issueSessionCookie(t, g, "alice", time.Hour)
	env.memberCookie = issueSessionCookie(t, g, "bob", time.Hour)
	env.forbidden = []string{
		"acme-alpha", "acme-beta", "openrouter", "openai", "anthropic", "resp-relay", "anth-relay",
		"gem-alpha", "gem-beta", "staticvendor", "staticvendorb", "model-static-a", "model-static-b", "search-vendor",
		"AcctAlphaSecret", "AcctBetaSecret", "AcctOpenRouterSecret", "AcctRespSecret", "AcctAnthSecret", "AcctGemAlphaSecret", "AcctGemBetaSecret",
		"dep-alpha-secret", "dep-beta-secret", "dep-or-secret", "dep-resp-secret", "dep-anth-secret", "dep-gem-a-secret", "dep-gem-b-secret",
		"upstream-secret-", chatAlpha.URL, chatBeta.URL, respSrv.URL, anthSrv.URL, gemAlpha.URL, gemBeta.URL,
	}
	return env
}

func TestMemberVisibilityPortalAndListRedaction(t *testing.T) {
	v := newVisibilityGuardEnv(t)

	// 显示态：确认 show_providers=true、多供应商 prices_by_provider 与原始显示名。
	meOn := v.call(http.MethodGet, "/portal/api/me", "", v.memberCookie, nil)
	var meOnDoc map[string]any
	_ = json.Unmarshal(meOn.Body.Bytes(), &meOnDoc)
	if meOn.Code != 200 || meOnDoc["show_providers"] != true {
		t.Fatalf("显示模式下 /portal/api/me 应返回 show_providers=true: %d %s", meOn.Code, meOn.Body.String())
	}
	modelsOn := v.call(http.MethodGet, "/portal/api/models", "", v.memberCookie, nil)
	var modelsOnDoc struct {
		ShowProviders bool              `json:"show_providers"`
		Models        []portalModelCard `json:"models"`
	}
	if err := json.Unmarshal(modelsOn.Body.Bytes(), &modelsOnDoc); err != nil || !modelsOnDoc.ShowProviders {
		t.Fatalf("显示模式下 /portal/api/models 解析失败: %v %s", err, modelsOn.Body.String())
	}
	var foundShared, foundOR bool
	for _, m := range modelsOnDoc.Models {
		if m.ID == "shared-chat" {
			foundShared = true
			if len(m.PricesByProvider) != 2 || m.PricesByProvider[0].Provider != "acme-alpha" || m.PricesByProvider[1].Provider != "acme-beta" {
				t.Fatalf("显示模式下 shared-chat 应返回两家去重价格摘要: %+v", m.PricesByProvider)
			}
		}
		if m.ID == "or-single" {
			foundOR = true
			if m.Name != "Claude Sonnet 4 (OpenRouter)" {
				t.Fatalf("显示模式下 or-single 显示名异常: %q", m.Name)
			}
		}
	}
	if !foundShared || !foundOR {
		t.Fatalf("显示模式下缺少预期托管模型卡片")
	}

	// 切换为隐藏态。
	if rec := doVisibilityReq(v.h, http.MethodPut, `{"show_providers":false,"revision":0}`, v.adminCookie, sameOriginJSONHeaders()); rec.Code != 200 {
		t.Fatalf("关闭 show_providers 失败: %d %s", rec.Code, rec.Body.String())
	}

	// 1. /portal/api/me：零供应商泄露，保留模型与工具的 data_leaves_region=true。
	meOff := v.call(http.MethodGet, "/portal/api/me", "", v.memberCookie, nil)
	assertNoProviderLeaks(t, "GET /portal/api/me", meOff, v.forbidden)
	var meOffDoc struct {
		ShowProviders bool         `json:"show_providers"`
		Capabilities  []Capability `json:"capabilities"`
	}
	if err := json.Unmarshal(meOff.Body.Bytes(), &meOffDoc); err != nil || meOffDoc.ShowProviders {
		t.Fatalf("隐藏模式下 /portal/api/me show_providers 应为 false: %s", meOff.Body.String())
	}
	var echoLeaves, searchLeaves bool
	for _, c := range meOffDoc.Capabilities {
		if c.Kind == "model" && c.Name == "echo" && c.DataLeavesRegion != nil && *c.DataLeavesRegion {
			echoLeaves = true
		}
		if c.Kind == "tool" && c.Name == "web-search" && c.DataLeavesRegion != nil && *c.DataLeavesRegion {
			searchLeaves = true
		}
	}
	if !echoLeaves || !searchLeaves {
		t.Fatalf("隐藏模式下必须保留模型与工具的 data_leaves_region=true: %+v", meOffDoc.Capabilities)
	}

	// 2. /portal/api/models：省略 prices_by_provider、剥离后缀、去重静态模型并保留 data_leaves_region。
	modelsOff := v.call(http.MethodGet, "/portal/api/models", "", v.memberCookie, nil)
	assertNoProviderLeaks(t, "GET /portal/api/models", modelsOff, v.forbidden)
	if strings.Contains(modelsOff.Body.String(), "prices_by_provider") {
		t.Fatalf("隐藏模式下不得返回 prices_by_provider: %s", modelsOff.Body.String())
	}
	var modelsOffDoc struct {
		ShowProviders bool              `json:"show_providers"`
		Models        []portalModelCard `json:"models"`
	}
	if err := json.Unmarshal(modelsOff.Body.Bytes(), &modelsOffDoc); err != nil || modelsOffDoc.ShowProviders {
		t.Fatalf("隐藏模式下 /portal/api/models 异常: %s", modelsOff.Body.String())
	}
	var echoCount int
	for _, m := range modelsOffDoc.Models {
		switch m.ID {
		case "shared-chat":
			if m.Price == nil || m.Price.Input == nil || *m.Price.Input != 1.0 {
				t.Fatalf("隐藏模式下 shared-chat 应保留第一优先级路由价格: %+v", m.Price)
			}
		case "or-single":
			if m.Name != "Claude Sonnet 4" {
				t.Fatalf("隐藏模式下 or-single 未剥离供应商后缀: %q", m.Name)
			}
		case "echo":
			echoCount++
			if m.DataLeavesRegion == nil || !*m.DataLeavesRegion {
				t.Fatalf("隐藏模式下静态模型卡片未保留 data_leaves_region: %+v", m)
			}
		}
	}
	if echoCount != 1 {
		t.Fatalf("隐藏模式下同名静态模型应合并去重为 1 条，实际=%d", echoCount)
	}

	// 3. /v1/models、/v1beta/models、/v1/me/limits、/connect/exchange、/portal/api/try 与管理端点对照。
	v1Models := v.call(http.MethodGet, "/v1/models", "", nil, v.bearer())
	assertNoProviderLeaks(t, "GET /v1/models", v1Models, v.forbidden)
	var v1List struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	_ = json.Unmarshal(v1Models.Body.Bytes(), &v1List)
	for _, item := range v1List.Data {
		if item.OwnedBy != "managed" {
			t.Fatalf("隐藏模式下 /v1/models owned_by 必须全为 managed: %+v", item)
		}
	}

	gemModels := v.call(http.MethodGet, "/v1beta/models", "", nil, map[string]string{"x-goog-api-key": v.memberKey})
	if gemModels.Code != 200 {
		t.Fatalf("GET /v1beta/models status=%d body=%s", gemModels.Code, gemModels.Body.String())
	}
	assertNoProviderLeaks(t, "GET /v1beta/models", gemModels, v.forbidden)

	meLimits := v.call(http.MethodGet, "/v1/me/limits", "", nil, v.bearer())
	if meLimits.Code != 200 {
		t.Fatalf("GET /v1/me/limits status=%d body=%s", meLimits.Code, meLimits.Body.String())
	}
	assertNoProviderLeaks(t, "GET /v1/me/limits", meLimits, v.forbidden)

	codeRec := v.call(http.MethodPost, "/portal/api/connect-codes", `{}`, v.memberCookie, sameOriginJSONHeaders())
	var issued struct {
		Code string `json:"code"`
	}
	if codeRec.Code != http.StatusCreated || json.Unmarshal(codeRec.Body.Bytes(), &issued) != nil {
		t.Fatalf("签发连接码失败: %d %s", codeRec.Code, codeRec.Body.String())
	}
	exRec := v.call(http.MethodPost, "/connect/exchange", fmt.Sprintf(`{"code":%q,"hostname":"devbox","client":"api"}`, issued.Code), nil, map[string]string{"Content-Type": "application/json"})
	if exRec.Code != http.StatusCreated {
		t.Fatalf("POST /connect/exchange status=%d body=%s", exRec.Code, exRec.Body.String())
	}
	var exDoc struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(exRec.Body.Bytes(), &exDoc); err != nil || len(exDoc.Models) == 0 {
		t.Fatalf("POST /connect/exchange models 异常: %v %s", err, exRec.Body.String())
	}
	modelsOnly := httptest.NewRecorder()
	_ = json.NewEncoder(modelsOnly).Encode(exDoc.Models)
	assertNoProviderLeaks(t, "POST /connect/exchange models", modelsOnly, v.forbidden)

	tryOK := v.call(http.MethodPost, "/portal/api/try", `{"model":"shared-chat","protocol":"openai-chat","prompt":"hi"}`, v.memberCookie, sameOriginJSONHeaders())
	if tryOK.Code != 200 {
		t.Fatalf("隐藏模式 /portal/api/try 裸模型失败: %d %s", tryOK.Code, tryOK.Body.String())
	}
	assertNoProviderLeaks(t, "POST /portal/api/try", tryOK, v.forbidden)

	tryQual := v.call(http.MethodPost, "/portal/api/try", `{"model":"acme-alpha/shared-chat"}`, v.memberCookie, sameOriginJSONHeaders())
	tryUnknown := v.call(http.MethodPost, "/portal/api/try", `{"model":"nosuch/not-real"}`, v.memberCookie, sameOriginJSONHeaders())
	var tryQualDoc, tryUnknownDoc map[string]any
	_ = json.Unmarshal(tryQual.Body.Bytes(), &tryQualDoc)
	_ = json.Unmarshal(tryUnknown.Body.Bytes(), &tryUnknownDoc)
	if tryQual.Code != tryUnknown.Code || !reflect.DeepEqual(tryQualDoc["error"], tryUnknownDoc["error"]) {
		t.Fatalf("/portal/api/try 隐藏模式下 <supplier>/<model> 报错与未知模型不一致: qual=%d/%v unknown=%d/%v", tryQual.Code, tryQualDoc["error"], tryUnknown.Code, tryUnknownDoc["error"])
	}

	adminConns := v.call(http.MethodGet, "/admin/api/connections", "", v.adminCookie, nil)
	if adminConns.Code != 200 || !strings.Contains(adminConns.Body.String(), "acme-alpha") || !strings.Contains(adminConns.Body.String(), "AcctAlphaSecret") {
		t.Fatalf("管理员连接接口不应受隐藏开关影响: %d %s", adminConns.Code, adminConns.Body.String())
	}
}

// visibilityProbe 是一次固定的成员出口请求，两态下以同样的输入发送。
type visibilityProbe struct {
	label, method, path, body string
	header                    func(*visibilityGuardEnv) map[string]string
	arm                       func(*visibilityGuardEnv)
	wantProvider, wantFallbk  bool
}

type visibilitySnapshot struct {
	status  int
	headers []string
	keys    []string
	body    string
	rec     *httptest.ResponseRecorder
}

func jsonKeyPaths(v any, prefix string, out map[string]bool) {
	switch cur := v.(type) {
	case map[string]any:
		for k, val := range cur {
			out[prefix+"."+k] = true
			jsonKeyPaths(val, prefix+"."+k, out)
		}
	case []any:
		for _, item := range cur {
			jsonKeyPaths(item, prefix+"[]", out)
		}
	}
}

func snapshotOf(rec *httptest.ResponseRecorder) visibilitySnapshot {
	s := visibilitySnapshot{status: rec.Code, rec: rec, body: normalizeRequestID(rec.Body.Bytes())}
	for k := range rec.Header() {
		s.headers = append(s.headers, k)
	}
	sort.Strings(s.headers)
	paths := map[string]bool{}
	var parsed any
	if json.Unmarshal(rec.Body.Bytes(), &parsed) == nil {
		jsonKeyPaths(parsed, "", paths)
	}
	for p := range paths {
		s.keys = append(s.keys, p)
	}
	sort.Strings(s.keys)
	return s
}

func withoutSupplierHeaders(names []string) []string {
	out := []string{}
	for _, n := range names {
		if n != "X-Tollarch-Provider" && n != "X-Tollarch-Fallback-From" {
			out = append(out, n)
		}
	}
	return out
}

func (v *visibilityGuardEnv) hide() {
	v.t.Helper()
	if rec := doVisibilityReq(v.h, http.MethodPut, `{"show_providers":false,"revision":0}`, v.adminCookie, sameOriginJSONHeaders()); rec.Code != 200 {
		v.t.Fatalf("关闭 show_providers 失败: %d %s", rec.Code, rec.Body.String())
	}
}

func (v *visibilityGuardEnv) run(p visibilityProbe) visibilitySnapshot {
	if p.arm != nil {
		p.arm(v)
	}
	headers := p.header(v)
	return snapshotOf(v.call(p.method, p.path, p.body, nil, headers))
}

func (v *visibilityGuardEnv) bearerHdr() map[string]string { return v.bearer() }
func (v *visibilityGuardEnv) anthropicHdr() map[string]string {
	return map[string]string{"x-api-key": v.memberKey, "anthropic-version": "2023-06-01", "Content-Type": "application/json"}
}
func (v *visibilityGuardEnv) geminiHdr() map[string]string {
	return map[string]string{"x-goog-api-key": v.memberKey, "Content-Type": "application/json"}
}

const (
	chatBody   = `{"model":"shared-chat","messages":[{"role":"user","content":"hi"}]}`
	geminiBody = `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`
)

func visibilityProbes() []visibilityProbe {
	bear := func(v *visibilityGuardEnv) map[string]string { return v.bearerHdr() }
	anth := func(v *visibilityGuardEnv) map[string]string { return v.anthropicHdr() }
	gem := func(v *visibilityGuardEnv) map[string]string { return v.geminiHdr() }
	return []visibilityProbe{
		{label: "chat success", method: "POST", path: "/v1/chat/completions", body: chatBody, header: bear, wantProvider: true},
		{label: "chat sse", method: "POST", path: "/v1/chat/completions", body: `{"model":"shared-chat","stream":true,"messages":[{"role":"user","content":"hi"}]}`, header: bear, wantProvider: true},
		{label: "responses success", method: "POST", path: "/v1/responses", body: `{"model":"shared-resp","input":"hi"}`, header: bear, wantProvider: true},
		{label: "messages success", method: "POST", path: "/v1/messages", body: `{"model":"shared-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, header: anth, wantProvider: true},
		{label: "gemini success", method: "POST", path: "/v1beta/models/shared-gemini:generateContent", body: geminiBody, header: gem, wantProvider: true},
		{label: "gemini stream", method: "POST", path: "/v1beta/models/shared-gemini:streamGenerateContent?alt=sse", body: geminiBody, header: gem, wantProvider: true},
		{label: "gemini count tokens", method: "POST", path: "/v1beta/models/shared-gemini:countTokens", body: geminiBody, header: gem, wantProvider: true},
		{label: "chat unknown model", method: "POST", path: "/v1/chat/completions", body: `{"model":"nosuch/not-real","messages":[{"role":"user","content":"hi"}]}`, header: bear},
		{label: "gemini unknown model", method: "POST", path: "/v1beta/models/nosuch:generateContent", body: geminiBody, header: gem},
		{label: "chat failover", method: "POST", path: "/v1/chat/completions", body: chatBody, header: bear, wantProvider: true, wantFallbk: true,
			arm: func(v *visibilityGuardEnv) { v.chatFail429.Store(true) }},
		{label: "gemini failover", method: "POST", path: "/v1beta/models/shared-gemini:generateContent", body: geminiBody, header: gem, wantProvider: true, wantFallbk: true,
			arm: func(v *visibilityGuardEnv) { v.gemFail429.Store(true) }},
		{label: "responses upstream 401", method: "POST", path: "/v1/responses", body: `{"model":"shared-resp","input":"hi"}`, header: bear, wantProvider: true,
			arm: func(v *visibilityGuardEnv) { v.respFail401.Store(true) }},
		{label: "messages upstream 500", method: "POST", path: "/v1/messages", body: `{"model":"shared-claude","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, header: anth, wantProvider: true,
			arm: func(v *visibilityGuardEnv) { v.anthFail500.Store(true) }},
	}
}

// 双态快照：隐藏态与显示态状态码、字段集合一致，响应头只少两个供应商头，且无任何泄露。
func TestMemberVisibilityInferenceSnapshotParity(t *testing.T) {
	show, hide := newVisibilityGuardEnv(t), newVisibilityGuardEnv(t)
	hide.hide()
	for _, p := range visibilityProbes() {
		on, off := show.run(p), hide.run(p)
		if on.status != off.status {
			t.Errorf("%s: 状态码两态不一致 show=%d hide=%d body=%s", p.label, on.status, off.status, off.rec.Body.String())
			continue
		}
		if got, want := off.headers, withoutSupplierHeaders(on.headers); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: 隐藏态响应头集合 %v，期望显示态去掉供应商头后的 %v", p.label, got, want)
		}
		if !reflect.DeepEqual(on.keys, off.keys) {
			t.Errorf("%s: JSON 字段集合两态不一致\nshow=%v\nhide=%v", p.label, on.keys, off.keys)
		}
		if p.wantProvider && on.rec.Header().Get("X-Tollarch-Provider") == "" {
			t.Errorf("%s: 显示态应带 X-Tollarch-Provider，守护测试失去意义: %v", p.label, on.rec.Header())
		}
		if p.wantFallbk && on.rec.Header().Get("X-Tollarch-Fallback-From") == "" {
			t.Errorf("%s: 显示态应带 X-Tollarch-Fallback-From: %v", p.label, on.rec.Header())
		}
		if off.rec.Header().Get("X-Tollarch-Request-Id") == "" && on.rec.Header().Get("X-Tollarch-Request-Id") != "" {
			t.Errorf("%s: 隐藏态丢失 X-Tollarch-Request-Id", p.label)
		}
		assertNoProviderLeaks(t, p.label, off.rec, hide.forbidden)
	}
}

type visibilityEndpoint struct {
	name, path string
	body       func(model, extra string) string
	header     func(*visibilityGuardEnv) map[string]string
}

func visibilityEndpoints() []visibilityEndpoint {
	chat := func(model, extra string) string {
		return fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]%s}`, model, extra)
	}
	return []visibilityEndpoint{
		{"chat", "/v1/chat/completions", chat, (*visibilityGuardEnv).bearerHdr},
		{"responses", "/v1/responses", func(m, x string) string { return fmt.Sprintf(`{"model":%q,"input":"hi"%s}`, m, x) }, (*visibilityGuardEnv).bearerHdr},
		{"messages", "/v1/messages", func(m, x string) string {
			return fmt.Sprintf(`{"model":%q,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]%s}`, m, x)
		}, (*visibilityGuardEnv).anthropicHdr},
		{"portal chat try", "/portal/api/try/chat/completions", chat, nil},
	}
}

func (v *visibilityGuardEnv) post(e visibilityEndpoint, body string) *httptest.ResponseRecorder {
	if e.header == nil {
		return v.call(http.MethodPost, e.path, body, v.memberCookie, sameOriginJSONHeaders())
	}
	return v.call(http.MethodPost, e.path, body, nil, e.header(v))
}

// 隐藏态下 <supplier>/<model> 与不存在的模型逐字节一致，且不触达上游。
func TestMemberVisibilitySupplierQualifiedMatchesUnknownModel(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	before := v.hits.Load()
	for _, e := range visibilityEndpoints() {
		qualified := v.post(e, e.body("acme-alpha/shared-chat", ""))
		unknown := v.post(e, e.body("nosuch/not-real", ""))
		if qualified.Code != unknown.Code || normalizeRequestID(qualified.Body.Bytes()) != normalizeRequestID(unknown.Body.Bytes()) {
			t.Errorf("%s: 带供应商前缀与未知模型不一致\nqualified=%d %s\nunknown=%d %s", e.name, qualified.Code, qualified.Body.String(), unknown.Code, unknown.Body.String())
		}
		if qualified.Code < 400 || qualified.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Errorf("%s: 带供应商前缀应被拒绝且带 request ID: %d %v", e.name, qualified.Code, qualified.Header())
		}
		assertNoProviderLeaks(t, e.name+" qualified", qualified, v.forbidden)
	}
	// Gemini 使用真实配置的 Gemini 供应商名，覆盖生成、流式与 countTokens。
	for _, action := range []string{":generateContent", ":streamGenerateContent?alt=sse", ":countTokens"} {
		qual := v.call(http.MethodPost, "/v1beta/models/gem-alpha/shared-gemini"+action, geminiBody, nil, v.geminiHdr())
		unk := v.call(http.MethodPost, "/v1beta/models/nosuch/not-real"+action, geminiBody, nil, v.geminiHdr())
		if qual.Code < 400 || qual.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Errorf("Gemini %s 带供应商前缀应被拒绝且带 request ID: %d %v", action, qual.Code, qual.Header())
		}
		if qual.Code != unk.Code || normalizeRequestID(qual.Body.Bytes()) != normalizeRequestID(unk.Body.Bytes()) {
			t.Errorf("Gemini %s 带供应商前缀与未知模型不一致\nqualified=%d %s\nunknown=%d %s", action, qual.Code, qual.Body.String(), unk.Code, unk.Body.String())
		}
		assertNoProviderLeaks(t, "gemini qualified "+action, qual, v.forbidden)
	}
	if got := v.hits.Load(); got != before {
		t.Fatalf("被拒绝的请求不应触达上游: hits %d -> %d", before, got)
	}
}

// 隐藏态下任何非空 provider 偏好对象得到同一个 400，不泄露候选是否存在。
func TestMemberVisibilityProviderPreferenceRejectedUniformly(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	before := v.hits.Load()
	prefs := []string{`{"only":["acme-alpha"]}`, `{"only":["zz-none"]}`, `{"ignore":["acme-beta"]}`, `{"order":["acme-beta","acme-alpha"]}`, `{"allow_fallbacks":false}`}
	for _, e := range visibilityEndpoints() {
		var first *httptest.ResponseRecorder
		for _, pref := range prefs {
			rec := v.post(e, e.body("shared-chat", `,"provider":`+pref))
			if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("%s provider=%s: 期望带 request ID 的 400，实际 %d %s", e.name, pref, rec.Code, rec.Body.String())
			}
			assertNoProviderLeaks(t, e.name+" provider "+pref, rec, v.forbidden)
			if first == nil {
				first = rec
			} else if normalizeRequestID(first.Body.Bytes()) != normalizeRequestID(rec.Body.Bytes()) {
				t.Errorf("%s: provider 偏好报错不一致\nfirst=%s\nthis=%s", e.name, first.Body.String(), rec.Body.String())
			}
		}
	}
	for _, pref := range prefs {
		body := fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}],"provider":%s}`, pref)
		rec := v.call(http.MethodPost, "/v1beta/models/shared-gemini:generateContent", body, nil, v.geminiHdr())
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("Gemini provider=%s: 期望 400，实际 %d %s", pref, rec.Code, rec.Body.String())
		}
		assertNoProviderLeaks(t, "gemini provider "+pref, rec, v.forbidden)
	}
	if got := v.hits.Load(); got != before {
		t.Fatalf("被拒绝的请求不应触达上游: hits %d -> %d", before, got)
	}
	// 显示态仍接受合法偏好，保证隐藏态的拒绝来自开关而非请求本身。
	show := newVisibilityGuardEnv(t)
	rec := show.call(http.MethodPost, "/v1/chat/completions", `{"model":"shared-chat","messages":[{"role":"user","content":"hi"}],"provider":{"only":["acme-alpha"]}}`, nil, show.bearer())
	if rec.Code != 200 || rec.Header().Get("X-Tollarch-Provider") != "acme-alpha" {
		t.Fatalf("显示态应接受 provider.only: %d %v %s", rec.Code, rec.Header(), rec.Body.String())
	}
}

// 搜索工具响应的 vendor 字段在隐藏态为空，显示态保留供应商标识。
func TestMemberVisibilityToolVendorField(t *testing.T) {
	show, hide := newVisibilityGuardEnv(t), newVisibilityGuardEnv(t)
	hide.hide()
	vendorOf := func(rec *httptest.ResponseRecorder) string {
		var doc struct {
			Vendor string `json:"vendor"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &doc) != nil {
			t.Fatalf("搜索请求失败: %d %s", rec.Code, rec.Body.String())
		}
		return doc.Vendor
	}
	on := show.call(http.MethodPost, "/v1/search", `{"query":"tollarch"}`, nil, show.bearer())
	off := hide.call(http.MethodPost, "/v1/search", `{"query":"tollarch"}`, nil, hide.bearer())
	if vendorOf(on) == "" {
		t.Fatalf("显示态应返回 vendor，守护测试失去意义: %s", on.Body.String())
	}
	if got := vendorOf(off); got != "" {
		t.Fatalf("隐藏态 vendor 应为空，实际 %q", got)
	}
	assertNoProviderLeaks(t, "POST /v1/search", off, hide.forbidden)
}

// 试用接口与 count_tokens：隐藏态下拒绝体不回显所填模型，顶层 provider 与其他入口同样得到 400。
func TestMemberVisibilityTryAndCountTokensHiddenRules(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	try := func(body string) *httptest.ResponseRecorder {
		return v.call(http.MethodPost, "/portal/api/try", body, v.memberCookie, sameOriginJSONHeaders())
	}
	unknown := try(`{"model":"nosuch/not-real","prompt":"hi"}`)
	for _, name := range []string{"acme-alpha/shared-chat", "gem-alpha/shared-gemini", "managed/acme-alpha/shared-chat"} {
		rec := try(fmt.Sprintf(`{"model":%q,"prompt":"hi"}`, name))
		if rec.Code != unknown.Code || normalizeRequestID(rec.Body.Bytes()) != normalizeRequestID(unknown.Body.Bytes()) {
			t.Errorf("试用 %s 与未知模型响应不一致\ngot=%d %s\nunknown=%d %s", name, rec.Code, rec.Body.String(), unknown.Code, unknown.Body.String())
		}
		if strings.Contains(rec.Body.String(), name) || strings.Contains(unknown.Body.String(), "not-real") {
			t.Errorf("试用拒绝体回显了所填模型: %s | %s", rec.Body.String(), unknown.Body.String())
		}
		assertNoProviderLeaks(t, "try "+name, rec, v.forbidden)
	}
	if unknown.Code != http.StatusForbidden {
		t.Fatalf("未知模型试用应为 403，实际 %d %s", unknown.Code, unknown.Body.String())
	}
	hits := v.hits.Load()
	for _, pref := range []string{`{"only":["acme-alpha"]}`, `{"only":["zz-none"]}`, `"acme-alpha"`} {
		rec := try(`{"model":"shared-chat","prompt":"hi","provider":` + pref + `}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "provider_routing_disabled") {
			t.Errorf("试用 provider=%s 应得 400 provider_routing_disabled: %d %s", pref, rec.Code, rec.Body.String())
		}
		assertNoProviderLeaks(t, "try provider "+pref, rec, v.forbidden)
		ct := v.call(http.MethodPost, "/v1/messages/count_tokens", `{"model":"shared-claude","messages":[{"role":"user","content":"hi"}],"provider":`+pref+`}`, nil, v.anthropicHdr())
		if ct.Code != http.StatusBadRequest || !strings.Contains(ct.Body.String(), "provider_routing_disabled") || ct.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Errorf("count_tokens provider=%s 应得带 request ID 的 400: %d %v %s", pref, ct.Code, ct.Header(), ct.Body.String())
		}
	}
	if got := v.hits.Load(); got != hits {
		t.Fatalf("被拒绝的请求不应触达上游: hits %d -> %d", hits, got)
	}
	if ct := v.call(http.MethodPost, "/v1/messages/count_tokens", `{"model":"shared-claude","messages":[{"role":"user","content":"hi"}]}`, nil, v.anthropicHdr()); ct.Code != 200 {
		t.Fatalf("隐藏态无 provider 的 count_tokens 应成功: %d %s", ct.Code, ct.Body.String())
	}
	// 显示态保持原行为：试用回显模型，count_tokens 忽略 provider。
	show := newVisibilityGuardEnv(t)
	rec := show.call(http.MethodPost, "/portal/api/try", `{"model":"nosuch/not-real","prompt":"hi"}`, show.memberCookie, sameOriginJSONHeaders())
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "nosuch/not-real") {
		t.Fatalf("显示态试用拒绝体应保持回显: %d %s", rec.Code, rec.Body.String())
	}
	ct := show.call(http.MethodPost, "/v1/messages/count_tokens", `{"messages":[{"role":"user","content":"hi"}],"provider":{"only":["acme-alpha"]}}`, nil, show.anthropicHdr())
	if ct.Code != 200 {
		t.Fatalf("显示态 count_tokens 不应因 provider 拒绝: %d %s", ct.Code, ct.Body.String())
	}
}

func TestMemberVisibilityPublicSlashName(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	const public = "team/edition/model"
	v.g.SetPlugins(append(v.g.Plugins(), &manifest.Manifest{
		ID: "model-editions", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "editions"},
		Models: []string{public}, Upstream: manifest.Upstream{Protocol: "mock"},
	}))
	list := v.call(http.MethodGet, "/v1/models", "", nil, v.bearer())
	type modelEntry struct {
		ID string `json:"id"`
	}
	var catalog struct {
		Data []modelEntry `json:"data"`
	}
	if err := json.Unmarshal(list.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	if list.Code != http.StatusOK || !slices.Contains(catalog.Data, modelEntry{ID: public}) {
		t.Fatalf("模型列表未返回公开名称: %d %s", list.Code, list.Body)
	}
	if name, action, ok := parseGeminiModelAction("/v1beta/models/" + public + ":generateContent"); !ok || name != public || action != "generateContent" {
		t.Fatalf("Gemini 路径未保留公开名称: %q %q %v", name, action, ok)
	}
	if _, err := v.g.candidatesForVisibility(&access.Principal{User: "unentitled"}, public, ProviderPrefs{}, "", false); err == nil {
		t.Fatal("未获授权的调用方不应取得该路由")
	}

	for _, stream := range []bool{false, true} {
		body := fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"hi"}]}`, public, stream)
		rec := v.call(http.MethodPost, "/v1/chat/completions", body, nil, v.bearer())
		if rec.Code != http.StatusOK {
			t.Fatalf("调用公开名称 stream=%t: %d %s", stream, rec.Code, rec.Body)
		}
	}
	try := v.call(http.MethodPost, "/portal/api/try", fmt.Sprintf(`{"model":%q,"prompt":"hi"}`, public), v.memberCookie, sameOriginJSONHeaders())
	if try.Code != http.StatusOK {
		t.Fatalf("门户试用: %d %s", try.Code, try.Body)
	}
}

func TestMemberVisibilityTryProviderPresence(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	const prefix = `{"model":"shared-chat","prompt":"hi","provider":`
	try := func(val string) *httptest.ResponseRecorder {
		return v.call(http.MethodPost, "/portal/api/try", prefix+val+"}", v.memberCookie, sameOriginJSONHeaders())
	}
	if rec := try("1e999"); rec.Code != http.StatusOK {
		t.Fatalf("显示模式应忽略 provider: %d %s", rec.Code, rec.Body)
	}
	v.hide()
	for _, endpoint := range []string{"/portal/api/try", "/v1/messages/count_tokens"} {
		var expected string
		for _, val := range []string{`{"only":["any"]}`, "null", "false"} {
			var rec *httptest.ResponseRecorder
			if endpoint == "/portal/api/try" {
				rec = try(val)
			} else {
				rec = v.call(http.MethodPost, endpoint, `{"messages":[],"provider":`+val+"}", nil, v.anthropicHdr())
			}
			body := normalizeRequestID(rec.Body.Bytes())
			if rec.Code != http.StatusBadRequest || !strings.Contains(body, `"code":"provider_routing_disabled"`) {
				t.Fatalf("%s provider=%s: %d %s", endpoint, val, rec.Code, body)
			}
			if expected == "" {
				expected = body
			} else if body != expected {
				t.Fatalf("%s: 不同 provider 值应返回相同拒绝体: %s / %s", endpoint, expected, body)
			}
		}
	}
}

type visibilityRecoveryReader struct {
	io.Reader
	once         sync.Once
	recoverStore func()
}

func (r *visibilityRecoveryReader) Read(buf []byte) (int, error) {
	r.once.Do(r.recoverStore)
	return r.Reader.Read(buf)
}

func TestMemberVisibilityReadRecoveryAppliesToNextRequest(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	store := v.g.Access.SQLiteStore()
	setValue := func(value string) {
		t.Helper()
		if _, err := store.DB().Exec("UPDATE quota_settings SET value=? WHERE kind=? AND target=?", value, memberVisibilityKind, memberVisibilityTarget); err != nil {
			t.Fatal(err)
		}
	}
	// 保留同一个持久化数据库，模拟新网关尚未读取过该库。
	v.g.memberVisibility.mu.Lock()
	v.g.memberVisibility.loadedStore = nil
	v.g.memberVisibility.mu.Unlock()
	setValue("{}")
	srv := v.g.NewHTTPServer("")
	req := httptest.NewRequest(http.MethodPost, v.publicURL+"/v1/chat/completions", &visibilityRecoveryReader{
		Reader: strings.NewReader(chatBody), recoverStore: func() { setValue(`{"show_providers":true}`) },
	})
	for key, val := range v.bearer() {
		req.Header.Set(key, val)
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Header().Get("X-Tollarch-Provider") != "" {
		t.Fatalf("首次读失败的请求应保持隐藏: %d %v", rec.Code, rec.Header())
	}
	next := v.call(http.MethodPost, "/v1/chat/completions", chatBody, nil, v.bearer())
	if next.Code != 200 || next.Header().Get("X-Tollarch-Provider") == "" {
		t.Fatalf("后续请求应使用恢复后的显示设置: %d %v", next.Code, next.Header())
	}
	// 在启动时成功读过的数据库，无需等到收到第一个模型请求才建立缓存。
	v.g.memberVisibility.mu.Lock()
	v.g.memberVisibility.loadedStore = nil
	v.g.memberVisibility.mu.Unlock()
	v.g.NewHTTPServer("")
	v.g.memberVisibility.mu.RLock()
	loaded := v.g.memberVisibility.loadedStore == store
	v.g.memberVisibility.mu.RUnlock()
	if !loaded {
		t.Fatal("服务启动前没有加载可见性设置")
	}
}

func addVisibilityDeployment(t *testing.T, g *Gateway, id, base, prov, pub, up, proto string, pri int32) {
	t.Helper()
	p := prov
	saved, err := g.saveConnection(Connection{
		ID: id, Name: id, BaseURL: base, ProviderID: &p,
		Deployments: []Deployment{{ID: "d-" + id, Name: id, PublicModel: pub, UpstreamModel: up, Protocol: proto, Priority: pri}},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	saved.Deployments[0].Enabled = true
	if _, err := g.saveConnection(saved, false); err != nil {
		t.Fatal(err)
	}
}

// 验收 1：隐藏态普通 JSON/SSE 元数据投影为对外模型名，原文/工具参数/用量/流终止/重试界线不变，上游 X-Request-Id 只进管理追踪。
func TestMemberVisibilityResponseModelProjectionAndUpstreamRequestID(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	var chat429, chatTruncSSE, chatBadJSON atomic.Bool
	var chatBHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		stream, _ := body["stream"].(bool)
		switch {
		case strings.HasPrefix(r.URL.Path, "/chat-a/"):
			w.Header().Set("X-Request-Id", "up-req-chat-a")
			if chat429.Swap(false) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"type":"rate_limit","message":"busy"}}`)
				return
			}
			if chatTruncSSE.Swap(false) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"c1\",\"model\":\"internal-chat-a\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"part-1\"}}]}\n\ndata: {\"id\":\"c1\",\"model\":\"internal-chat-a\",\"choices\":[{\"index\":0")
				return
			}
			if chatBadJSON.Swap(false) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"c1","model":"internal-chat-a","choices":[{"message":{"role":"assistant"`)
				return
			}
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"id\":\"c1\",\"model\":\"internal-chat-a\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"keep internal-chat-a\",\"tool_calls\":[{\"index\":0,\"id\":\"tc1\",\"type\":\"function\",\"function\":{\"name\":\"fn\",\"arguments\":\"{\\\"m\\\":\\\"internal-chat-a\\\"}\"}}]}}]}\n\ndata: {\"id\":\"c1\",\"model\":\"internal-chat-a\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c1","object":"chat.completion","model":"internal-chat-a","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"keep internal-chat-a","tool_calls":[{"id":"tc1","type":"function","function":{"name":"fn","arguments":"{\"m\":\"internal-chat-a\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":4}}`)
		case strings.HasPrefix(r.URL.Path, "/chat-b/"):
			chatBHits.Add(1)
			w.Header().Set("X-Request-Id", "up-req-chat-b")
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"cb","object":"chat.completion","model":"internal-chat-b","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"backup ok"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
		case strings.HasPrefix(r.URL.Path, "/anth/"):
			w.Header().Set("X-Request-Id", "up-req-anth")
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"internal-anth\",\"content\":[],\"usage\":{\"input_tokens\":9}}}\n\nevent: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"keep internal-anth\"}}\n\nevent: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":5}}\n\nevent: message_stop\ndata: {\"type\":\"message_stop\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"m1","type":"message","role":"assistant","model":"internal-anth","content":[{"type":"text","text":"keep internal-anth"},{"type":"tool_use","id":"tu1","name":"fn","input":{"m":"internal-anth"}}],"stop_reason":"end_turn","usage":{"input_tokens":9,"output_tokens":5}}`)
		case strings.HasPrefix(r.URL.Path, "/resp/"):
			w.Header().Set("X-Request-Id", "up-req-resp")
			if stream {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"r1\",\"status\":\"in_progress\",\"model\":\"internal-resp\"}}\n\nevent: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":1,\"delta\":\"keep internal-resp\"}\n\nevent: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":2,\"response\":{\"id\":\"r1\",\"status\":\"completed\",\"model\":\"internal-resp\",\"usage\":{\"input_tokens\":12,\"output_tokens\":6}}}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"r1","object":"response","status":"completed","model":"internal-resp","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"keep internal-resp"}]},{"type":"function_call","name":"fn","arguments":"{\"m\":\"internal-resp\"}"}],"usage":{"input_tokens":12,"output_tokens":6}}`)
		case strings.HasPrefix(r.URL.Path, "/gem/"):
			w.Header().Set("X-Request-Id", "up-req-gem")
			if strings.Contains(r.URL.Path, ":streamGenerateContent") {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"candidates\":[{\"index\":0,\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"keep internal-gem\"}]}}],\"modelVersion\":\"internal-gem\"}\n\ndata: {\"candidates\":[{\"index\":0,\"finishReason\":\"STOP\",\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"\"}]}}],\"usageMetadata\":{\"promptTokenCount\":7,\"candidatesTokenCount\":3},\"modelVersion\":\"internal-gem\"}\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"candidates":[{"index":0,"finishReason":"STOP","content":{"role":"model","parts":[{"text":"keep internal-gem"},{"functionCall":{"name":"fn","args":{"m":"internal-gem"}}}]}}],"usageMetadata":{"promptTokenCount":7,"candidatesTokenCount":3},"modelVersion":"internal-gem"}`)
		}
	}))
	defer srv.Close()

	addVisibilityDeployment(t, v.g, "p-ca", srv.URL+"/chat-a", "pr-ca", "pub-chat", "internal-chat-a", string(chatAPI), 20)
	addVisibilityDeployment(t, v.g, "p-cb", srv.URL+"/chat-b", "pr-cb", "pub-chat", "internal-chat-b", string(chatAPI), 10)
	v.g.SetPlugins(append(v.g.Plugins(), &manifest.Manifest{
		ID: "model-slash-pub", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "sl-prov"},
		Models: []string{"team/pub-chat"}, Upstream: manifest.Upstream{URL: srv.URL + "/chat-a", Protocol: string(chatAPI)},
	}))
	addVisibilityDeployment(t, v.g, "p-an", srv.URL+"/anth", "pr-an", "pub-anth", "internal-anth", string(messagesAPI), 10)
	addVisibilityDeployment(t, v.g, "p-re", srv.URL+"/resp", "pr-re", "pub-resp", "internal-resp", string(responsesAPI), 10)
	addVisibilityDeployment(t, v.g, "p-ge", srv.URL+"/gem", "pr-ge", "pub-gem", "internal-gem", string(geminiAPI), 10)

	// 显示态保留上游 model，但成员响应不带上游 X-Request-Id。
	if r := v.call(http.MethodPost, "/v1/chat/completions", `{"model":"pub-chat","messages":[{"role":"user","content":"hi"}]}`, nil, v.bearerHdr()); r.Code != 200 || !strings.Contains(r.Body.String(), `"model":"internal-chat-a"`) || r.Header().Get("X-Request-Id") != "" || r.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("显示态异常: %d hdr=%v body=%s", r.Code, r.Header(), r.Body.String())
	}
	v.hide()
	for _, tc := range []struct {
		name, path, body, internal, wantUp, reqID, meta, argKeep, term string
		hdr                                                            map[string]string
	}{
		{"chat-json", "/v1/chat/completions", `{"model":"pub-chat","messages":[{"role":"user","content":"hi"}]}`, "internal-chat-a", "internal-chat-a", "up-req-chat-a", `"model":"pub-chat"`, `\"m\":\"internal-chat-a\"`, "", v.bearerHdr()},
		{"chat-slash-json", "/v1/chat/completions", `{"model":"team/pub-chat","messages":[{"role":"user","content":"hi"}]}`, "internal-chat-a", "team/pub-chat", "up-req-chat-a", `"model":"team/pub-chat"`, `\"m\":\"internal-chat-a\"`, "", v.bearerHdr()},
		{"chat-sse", "/v1/chat/completions", `{"model":"pub-chat","stream":true,"messages":[{"role":"user","content":"hi"}]}`, "internal-chat-a", "internal-chat-a", "up-req-chat-a", `"model":"pub-chat"`, `\"m\":\"internal-chat-a\"`, "data: [DONE]", v.bearerHdr()},
		{"anth-json", "/v1/messages", `{"model":"pub-anth","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, "internal-anth", "internal-anth", "up-req-anth", `"model":"pub-anth"`, `"m":"internal-anth"`, "", v.anthropicHdr()},
		{"anth-sse", "/v1/messages", `{"model":"pub-anth","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, "internal-anth", "internal-anth", "up-req-anth", `"model":"pub-anth"`, "", "event: message_stop", v.anthropicHdr()},
		{"resp-json", "/v1/responses", `{"model":"pub-resp","input":"hi"}`, "internal-resp", "internal-resp", "up-req-resp", `"model":"pub-resp"`, `\"m\":\"internal-resp\"`, "", v.bearerHdr()},
		{"resp-sse", "/v1/responses", `{"model":"pub-resp","stream":true,"input":"hi"}`, "internal-resp", "internal-resp", "up-req-resp", `"model":"pub-resp"`, "", "event: response.completed", v.bearerHdr()},
		{"gem-json", "/v1beta/models/pub-gem:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, "internal-gem", "internal-gem", "up-req-gem", `"modelVersion":"pub-gem"`, `"m":"internal-gem"`, "", v.geminiHdr()},
		{"gem-sse", "/v1beta/models/pub-gem:streamGenerateContent?alt=sse", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`, "internal-gem", "internal-gem", "up-req-gem", `"modelVersion":"pub-gem"`, "", `"finishReason":"STOP"`, v.geminiHdr()},
	} {
		rec := v.call(http.MethodPost, tc.path, tc.body, nil, tc.hdr)
		v.g.Bus.Wait()
		out, rid := rec.Body.String(), rec.Header().Get("X-Tollarch-Request-Id")
		if rec.Code != 200 || rid == "" || rec.Header().Get("X-Request-Id") != "" || !strings.Contains(out, tc.meta) ||
			strings.Contains(out, `"model":"`+tc.internal+`"`) || strings.Contains(out, `"modelVersion":"`+tc.internal+`"`) ||
			!strings.Contains(out, "keep "+tc.internal) || (tc.argKeep != "" && !strings.Contains(out, tc.argKeep)) || (tc.term != "" && !strings.Contains(out, tc.term)) {
			t.Fatalf("%s 投影异常: code=%d hdr=%v body=%s", tc.name, rec.Code, rec.Header(), out)
		}
		if rows := mustLedgerRecent(t, v.g.Ledger, "bob", 1); len(rows) != 1 || rows[0].RequestID != rid || len(rows[0].Attempts) != 1 || rows[0].Attempts[0].ProviderRequestID != tc.reqID || rows[0].Attempts[0].UpstreamModel != tc.wantUp || len(rows[0].Dims) == 0 {
			t.Fatalf("%s 账本追踪异常: %+v", tc.name, rows)
		}
	}
	chat429.Store(true)
	recFO := v.call(http.MethodPost, "/v1/chat/completions", `{"model":"pub-chat","messages":[{"role":"user","content":"hi"}]}`, nil, v.bearerHdr())
	v.g.Bus.Wait()
	if recFO.Code != 200 || !strings.Contains(recFO.Body.String(), `"model":"pub-chat"`) || strings.Contains(recFO.Body.String(), "internal-chat-b") || recFO.Header().Get("X-Request-Id") != "" {
		t.Fatalf("切备响应异常: %d hdr=%v body=%s", recFO.Code, recFO.Header(), recFO.Body.String())
	}
	if rows := mustLedgerRecent(t, v.g.Ledger, "bob", 1); len(rows) != 1 || len(rows[0].Attempts) != 2 || rows[0].Attempts[0].ProviderRequestID != "up-req-chat-a" || rows[0].Attempts[1].ProviderRequestID != "up-req-chat-b" {
		t.Fatalf("切备追踪异常: %+v", rows)
	}

	// 截断 SSE 尾帧：完整首帧投影交付，截断尾帧不回显原始元数据、不伪造 [DONE]、不切备。
	v.advanceRouterClock()
	hitsBefore := chatBHits.Load()
	chatTruncSSE.Store(true)
	recTrunc := v.call(http.MethodPost, "/v1/chat/completions", `{"model":"pub-chat","stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil, v.bearerHdr())
	v.g.Bus.Wait()
	truncOut := recTrunc.Body.String()
	if recTrunc.Code != 200 || !strings.Contains(truncOut, `"model":"pub-chat"`) || !strings.Contains(truncOut, "part-1") ||
		!strings.Contains(truncOut, `"upstream_error"`) || strings.Contains(truncOut, "internal-chat-a") || strings.Contains(truncOut, "[DONE]") || chatBHits.Load() != hitsBefore {
		t.Fatalf("截断 SSE 异常: code=%d hits=%d->%d body=%s", recTrunc.Code, hitsBefore, chatBHits.Load(), truncOut)
	}

	// 截断/非法普通 JSON：走协议错误路径，不回显原始未投影元数据，不切备。
	v.advanceRouterClock()
	chatBadJSON.Store(true)
	recBad := v.call(http.MethodPost, "/v1/chat/completions", `{"model":"pub-chat","messages":[{"role":"user","content":"hi"}]}`, nil, v.bearerHdr())
	v.g.Bus.Wait()
	if recBad.Code == 200 || strings.Contains(recBad.Body.String(), "internal-chat-a") || recBad.Header().Get("X-Tollarch-Request-Id") == "" || chatBHits.Load() != hitsBefore {
		t.Fatalf("截断普通 JSON 异常: code=%d hits=%d->%d hdr=%v body=%s", recBad.Code, hitsBefore, chatBHits.Load(), recBad.Header(), recBad.Body.String())
	}
}

// 验收 requests：隐藏态用门户公开能力 ID 申请与读回新旧记录（含带斜杠公开名），内部仍按真实授权对象审批，内部 ID 与未知 ID 无存在性差异。
func TestMemberVisibilityAccessRequestsPublicIDAndNoOracle(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.g.SetPlugins(append(v.g.Plugins(), &manifest.Manifest{
		ID: "model-editions", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "editions"},
		Models: []string{"team/edition/model"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}))
	v.forbidden = append(v.forbidden, "editions", "model-editions")
	v.g.Cfg.Users["carol"] = config.User{Name: "Carol", Groups: []string{"limited"}}
	v.g.Cfg.Groups["limited"] = config.Group{Allow: []string{"tool:web-search", "model:staticvendor/granted-only"}}
	v.g.SetPlugins(append(v.g.Plugins(), &manifest.Manifest{
		ID: "model-granted", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "staticvendor"},
		Models: []string{"granted-only"}, Upstream: manifest.Upstream{Protocol: "mock"},
	}))
	carolCookie := issueSessionCookie(t, v.g, "carol", time.Hour)
	carolKey, _, err := v.g.Access.CreateKey("carol", "carol-k")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v.g.Access.RequestAccess("carol", "model:staticvendor/legacy-old", "old req"); err != nil {
		t.Fatal(err)
	}
	v.hide()

	unknown := v.call(http.MethodPost, "/portal/api/requests", `{"capability":"model:nosuch/not-real","reason":"probe"}`, carolCookie, sameOriginJSONHeaders())
	// 覆盖未授权内部 ID、已授权内部 ID、历史遗留内部 ID 以及带斜杠模型的内部 ID，均与未知 ID 完全一致。
	for _, internalID := range []string{
		"model:staticvendor/echo",
		"model:staticvendorb/echo",
		"model:staticvendor/granted-only",
		"model:staticvendor/legacy-old",
		"model:editions/team/edition/model",
	} {
		rec := v.call(http.MethodPost, "/portal/api/requests", fmt.Sprintf(`{"capability":%q,"reason":"probe"}`, internalID), carolCookie, sameOriginJSONHeaders())
		if rec.Code != http.StatusBadRequest || rec.Code != unknown.Code || normalizeRequestID(rec.Body.Bytes()) != normalizeRequestID(unknown.Body.Bytes()) {
			t.Fatalf("内部 ID %s 与未知 ID 提示存在差异: %d %s vs %d %s", internalID, rec.Code, rec.Body.String(), unknown.Code, unknown.Body.String())
		}
		assertNoProviderLeaks(t, "request "+internalID, rec, v.forbidden)
	}
	if dup := v.call(http.MethodPost, "/portal/api/requests", `{"capability":"tool:web-search","reason":"dup"}`, carolCookie, sameOriginJSONHeaders()); dup.Code != http.StatusBadRequest {
		t.Fatalf("已授权能力应返回 400: %d %s", dup.Code, dup.Body.String())
	}
	var req1, req2, reqSlash access.Request
	create1 := v.call(http.MethodPost, "/portal/api/requests", `{"capability":"model:echo","reason":"need echo"}`, carolCookie, sameOriginJSONHeaders())
	if create1.Code != http.StatusCreated || json.Unmarshal(create1.Body.Bytes(), &req1) != nil || req1.Capability != "model:echo" {
		t.Fatalf("公开 ID 创建申请失败: %d %s", create1.Code, create1.Body.String())
	}
	assertNoProviderLeaks(t, "create model:echo", create1, v.forbidden)
	// 已有真实 pending 申请后，再用其内部 ID 探测仍须与未知 ID 完全一致，不暴露已存在待审批记录。
	pendingProbe := v.call(http.MethodPost, "/portal/api/requests", `{"capability":"model:staticvendor/echo","reason":"probe pending"}`, carolCookie, sameOriginJSONHeaders())
	if pendingProbe.Code != http.StatusBadRequest || pendingProbe.Code != unknown.Code || normalizeRequestID(pendingProbe.Body.Bytes()) != normalizeRequestID(unknown.Body.Bytes()) {
		t.Fatalf("已有 pending 申请的内部 ID 与未知 ID 提示存在差异: %d %s vs %d %s", pendingProbe.Code, pendingProbe.Body.String(), unknown.Code, unknown.Body.String())
	}
	assertNoProviderLeaks(t, "request pending model:staticvendor/echo", pendingProbe, v.forbidden)
	create2 := v.call(http.MethodPost, "/portal/api/requests", `{"capability":"model:echo","reason":"again"}`, carolCookie, sameOriginJSONHeaders())
	if create2.Code != http.StatusCreated || json.Unmarshal(create2.Body.Bytes(), &req2) != nil || req2.ID != req1.ID || req2.Capability != "model:echo" {
		t.Fatalf("重复提交应幂等复用公开 ID: %d %s", create2.Code, create2.Body.String())
	}
	createSlash := v.call(http.MethodPost, "/portal/api/requests", `{"capability":"model:team/edition/model","reason":"need slash"}`, carolCookie, sameOriginJSONHeaders())
	if createSlash.Code != http.StatusCreated || json.Unmarshal(createSlash.Body.Bytes(), &reqSlash) != nil || reqSlash.Capability != "model:team/edition/model" {
		t.Fatalf("带斜杠公开 ID 创建申请失败: %d %s", createSlash.Code, createSlash.Body.String())
	}
	assertNoProviderLeaks(t, "create model:team/edition/model", createSlash, v.forbidden)

	myReqs := v.call(http.MethodGet, "/portal/api/requests", "", carolCookie, nil)
	if myReqs.Code != http.StatusOK || !strings.Contains(myReqs.Body.String(), `"model:legacy-old"`) || !strings.Contains(myReqs.Body.String(), `"model:echo"`) || !strings.Contains(myReqs.Body.String(), `"model:team/edition/model"`) {
		t.Fatalf("成员读回新旧记录异常: %d %s", myReqs.Code, myReqs.Body.String())
	}
	assertNoProviderLeaks(t, "GET /portal/api/requests", myReqs, v.forbidden)
	meRec := v.call(http.MethodGet, "/portal/api/me", "", carolCookie, nil)
	if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), `"model:echo"`) || !strings.Contains(meRec.Body.String(), `"model:team/edition/model"`) {
		t.Fatalf("GET /portal/api/me 缺少公开 ID: %d %s", meRec.Code, meRec.Body.String())
	}
	assertNoProviderLeaks(t, "GET /portal/api/me", meRec, v.forbidden)

	adminReqs := v.call(http.MethodGet, "/admin/api/requests?status=pending", "", v.adminCookie, nil)
	if adminReqs.Code != http.StatusOK || !strings.Contains(adminReqs.Body.String(), `"model:staticvendor/echo"`) || !strings.Contains(adminReqs.Body.String(), `"model:staticvendor/legacy-old"`) || !strings.Contains(adminReqs.Body.String(), `"model:editions/team/edition/model"`) {
		t.Fatalf("管理员视图应保留真实内部能力 ID: %d %s", adminReqs.Code, adminReqs.Body.String())
	}
	if dec := v.call(http.MethodPost, "/admin/api/requests/"+req1.ID, `{"approve":true,"note":"ok"}`, v.adminCookie, sameOriginJSONHeaders()); dec.Code != http.StatusOK {
		t.Fatalf("管理员审批失败: %d %s", dec.Code, dec.Body.String())
	}
	if chat := v.call(http.MethodPost, "/v1/chat/completions", `{"model":"echo","messages":[{"role":"user","content":"hi"}]}`, nil, map[string]string{"Authorization": "Bearer " + carolKey, "Content-Type": "application/json"}); chat.Code != http.StatusOK {
		t.Fatalf("审批后应能用公开名 echo 调用: %d %s", chat.Code, chat.Body.String())
	}
}

// 验收 collisions：静态与托管模型同名时，显示与隐藏两态均能按列表公开名调用有权限候选，选路沿用冻结的本次可见性快照，不扩大授权、不改已绑定对话供应商。
func TestMemberVisibilityStaticAndManagedSameNameRouting(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	var staticHits, explicitHits, depAHits, depBHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasPrefix(r.URL.Path, "/static/"):
			staticHits.Add(1)
			fmt.Fprint(w, `{"id":"st","object":"chat.completion","model":"overlap","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"from-static"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
		case strings.HasPrefix(r.URL.Path, "/explicit/"):
			explicitHits.Add(1)
			fmt.Fprint(w, `{"id":"ex","object":"chat.completion","model":"explicit-overlap","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"from-explicit"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
		case strings.HasPrefix(r.URL.Path, "/dep-a/"):
			depAHits.Add(1)
			fmt.Fprint(w, `{"id":"da","object":"chat.completion","model":"up-a","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"from-dep-a"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
		case strings.HasPrefix(r.URL.Path, "/dep-b/"):
			depBHits.Add(1)
			fmt.Fprint(w, `{"id":"db","object":"chat.completion","model":"up-b","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"from-dep-b"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`)
		}
	}))
	defer srv.Close()

	v.g.Cfg.Users["u-s"], v.g.Cfg.Users["u-m"], v.g.Cfg.Users["u-b"] = config.User{Groups: []string{"g-s"}}, config.User{Groups: []string{"g-m"}}, config.User{Groups: []string{"g-b"}}
	v.g.Cfg.Groups["g-s"] = config.Group{Allow: []string{"model:dynvendor/overlap", "model:expvendor/explicit-overlap"}}
	v.g.Cfg.Groups["g-m"] = config.Group{Allow: []string{"model:managed/overlap", "model:managed/explicit-overlap"}}
	v.g.Cfg.Groups["g-b"] = config.Group{Allow: []string{"model:dynvendor/overlap", "model:managed/overlap", "model:expvendor/explicit-overlap", "model:managed/explicit-overlap"}}
	addVisibilityDeployment(t, v.g, "dep-a", srv.URL+"/dep-a", "prov-a", "overlap", "up-a", string(chatAPI), 20)
	addVisibilityDeployment(t, v.g, "dep-b", srv.URL+"/dep-b", "prov-b", "overlap", "up-b", string(chatAPI), 10)
	// 先建托管通道，再挂载同名静态插件（含目录派生与显式声明列表），模拟既有持久化重叠场景。
	addVisibilityDeployment(t, v.g, "dep-ex", srv.URL+"/dep-a", "prov-a", "explicit-overlap", "up-ex", string(chatAPI), 10)
	v.g.SetPlugins([]*manifest.Manifest{
		{ID: "model-dyn", Kind: manifest.KindModel, Name: "DynVendor", Catalog: &manifest.Catalog{Provider: "dynvendor", Source: "models.dev"}, Upstream: manifest.Upstream{Protocol: "openai-chat", URL: srv.URL + "/static"}},
		{ID: "model-exp", Kind: manifest.KindModel, Name: "ExpVendor", Catalog: &manifest.Catalog{Provider: "expvendor"}, Models: []string{"explicit-overlap"}, Upstream: manifest.Upstream{Protocol: "openai-chat", URL: srv.URL + "/explicit"}},
	})
	v.g.Catalog.SetModels("dynvendor", catalog.Model{ID: "overlap"})

	mkKey := func(u string) string {
		k, _, err := v.g.Access.CreateKey(u, "k")
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	kS, kM, kB := mkKey("u-s"), mkKey("u-m"), mkKey("u-b")
	pS, _ := v.g.Access.PrincipalFor("u-s")
	pB, _ := v.g.Access.PrincipalFor("u-b")
	listIDs := func(key string) []string {
		rec := v.call(http.MethodGet, "/v1/models", "", nil, map[string]string{"Authorization": "Bearer " + key})
		var out struct{ Data []struct{ ID string } }
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		ids := make([]string, len(out.Data))
		for i, item := range out.Data {
			ids[i] = item.ID
		}
		sort.Strings(ids)
		return ids
	}
	call := func(key, mdl, pin string) *httptest.ResponseRecorder {
		hdr := map[string]string{"Authorization": "Bearer " + key, "Content-Type": "application/json"}
		if pin != "" {
			hdr[sessionPinHeader] = pin
		}
		return v.call(http.MethodPost, "/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hi"}]}`, mdl), nil, hdr)
	}

	if !reflect.DeepEqual(listIDs(kS), []string{"dynvendor/overlap", "expvendor/explicit-overlap"}) ||
		!reflect.DeepEqual(listIDs(kM), []string{"managed/explicit-overlap", "managed/overlap"}) ||
		!reflect.DeepEqual(listIDs(kB), []string{"dynvendor/overlap", "expvendor/explicit-overlap", "managed/explicit-overlap", "managed/overlap"}) {
		t.Fatalf("显示态列表异常: s=%v m=%v b=%v", listIDs(kS), listIDs(kM), listIDs(kB))
	}
	if r := call(kS, "dynvendor/overlap", ""); r.Code != 200 || !strings.Contains(r.Body.String(), "from-static") {
		t.Fatalf("显示态静态调用失败: %d %s", r.Code, r.Body.String())
	}
	if r := call(kM, "managed/overlap", ""); r.Code != 200 || !strings.Contains(r.Body.String(), "from-dep-a") {
		t.Fatalf("显示态托管调用失败: %d %s", r.Code, r.Body.String())
	}
	if r := call(kB, "overlap", ""); r.Code != http.StatusBadRequest {
		t.Fatalf("显示态歧义裸名应返回 400: %d", r.Code)
	}
	// 持久化设置为显示态时，显式传入冻结的 show=false 应按隐藏态解析静态候选，证明 channelCandidates 不二次读设置。
	if cands, err := v.g.candidatesForVisibility(pS, "overlap", ProviderPrefs{}, "", false); err != nil || len(cands) != 1 || cands[0].id != "dynvendor/overlap" {
		t.Fatalf("冻结 show=false 不应受持久化显示态影响: cands=%+v err=%v", cands, err)
	}

	v.hide()
	// 持久化设置为隐藏态时，显式传入冻结的 show=true 应按显示态拒绝歧义裸名，证明 channelCandidates 不二次读设置。
	if _, err := v.g.candidatesForVisibility(pB, "overlap", ProviderPrefs{}, "", true); err == nil {
		t.Fatal("冻结 show=true 不应受持久化隐藏态影响")
	}
	if !reflect.DeepEqual(listIDs(kS), []string{"explicit-overlap", "overlap"}) ||
		!reflect.DeepEqual(listIDs(kM), []string{"managed/explicit-overlap", "managed/overlap"}) ||
		!reflect.DeepEqual(listIDs(kB), []string{"explicit-overlap", "managed/explicit-overlap", "managed/overlap", "overlap"}) {
		t.Fatalf("隐藏态列表异常: s=%v m=%v b=%v", listIDs(kS), listIDs(kM), listIDs(kB))
	}
	if r := call(kS, "overlap", ""); r.Code != 200 || !strings.Contains(r.Body.String(), "from-static") {
		t.Fatalf("隐藏态静态公开名调用失败: %d %s", r.Code, r.Body.String())
	}
	if r := call(kS, "explicit-overlap", ""); r.Code != 200 || !strings.Contains(r.Body.String(), "from-explicit") || explicitHits.Load() == 0 {
		t.Fatalf("隐藏态显式声明静态公开名调用失败: %d %s", r.Code, r.Body.String())
	}
	if r := call(kS, "managed/overlap", ""); r.Code != http.StatusForbidden {
		t.Fatalf("隐藏态 u-s 不应越权调托管: %d", r.Code)
	}
	if r := call(kM, "managed/overlap", ""); r.Code != 200 || !strings.Contains(r.Body.String(), "from-dep-a") {
		t.Fatalf("隐藏态托管公开名调用失败: %d %s", r.Code, r.Body.String())
	}
	if r := call(kM, "overlap", ""); r.Code != http.StatusBadRequest {
		t.Fatalf("隐藏态 u-m 不应越权调静态: %d", r.Code)
	}
	// 隐藏态显式指定供应商继续受控拒绝。
	if r := v.call(http.MethodPost, "/v1/chat/completions", `{"model":"managed/overlap","messages":[{"role":"user","content":"hi"}],"provider":{"only":["prov-a"]}}`, nil, map[string]string{"Authorization": "Bearer " + kB, "Content-Type": "application/json"}); r.Code != http.StatusBadRequest {
		t.Fatalf("隐藏态 provider 选路应继续被拒绝: %d %s", r.Code, r.Body.String())
	}
	if r := call(kB, "prov-a/overlap", ""); r.Code != http.StatusBadRequest {
		t.Fatalf("隐藏态供应商限定名应被拒绝: %d %s", r.Code, r.Body.String())
	}
	rPin := call(kB, "managed/overlap", "")
	pin := rPin.Header().Get(sessionPinHeader)
	if rPin.Code != 200 || pin == "" {
		t.Fatalf("托管模型应签发会话 pin: %d hdr=%v", rPin.Code, rPin.Header())
	}
	depABefore, staticBefore := depAHits.Load(), staticHits.Load()
	if r := call(kB, "managed/overlap", pin); r.Code != 200 || depAHits.Load() != depABefore+1 || depBHits.Load() != 0 {
		t.Fatalf("已绑定对话应锁定原供应商 dep-a: %d %s", r.Code, r.Body.String())
	}
	if r := call(kB, "overlap", pin); r.Code != http.StatusBadRequest || staticHits.Load() != staticBefore {
		t.Fatalf("带托管 pin 调裸名不应切换至静态供应商: %d", r.Code)
	}
}

// 验收 mcp 与 admin：MCP 搜索与图片工具隐藏态去除供应商元数据并保留原文与作品，显示态保留 vendor；成员设置与成员密钥共享管理鉴权并保留审计与请求编号。
func TestMemberVisibilityMCPToolsAndSharedAdminAuth(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.g.SetPlugins(append(v.g.Plugins(), &manifest.Manifest{ID: "image-vendor-secret", Kind: manifest.KindTool, Name: "Image Vendor Secret", Category: "image-generation@1", Adapter: "mock-image"}))
	v.g.Cfg.Groups["eng"] = config.Group{Allow: []string{"model:*", "tool:web-search", "tool:image-generation"}}
	p, err := v.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	ctx, pr := context.WithValue(context.Background(), ctxKey{}, p), mcpProvider{g: v.g}

	srShow, _ := pr.CallTool(ctx, "web_search", map[string]any{"query": "keep search-vendor verbatim"})
	irShow, _ := pr.CallTool(ctx, "generate_image", map[string]any{"prompt": "draw cat"})
	if srShow.IsError || irShow.IsError || !strings.Contains(srShow.Content[0].Text, `"vendor": "search-vendor"`) || !strings.Contains(irShow.Content[0].Text, `"vendor": "image-vendor-secret"`) {
		t.Fatalf("显示态 MCP 工具应保留 vendor: search=%+v image=%+v", srShow, irShow)
	}

	v.hide()
	for _, tc := range []struct {
		tool, key, wantContent string
		args                   map[string]any
	}{
		{"web_search", "results", "keep search-vendor verbatim", map[string]any{"query": "keep search-vendor verbatim"}},
		{"generate_image", "images", "url", map[string]any{"prompt": "draw cat"}},
	} {
		res, err := pr.CallTool(ctx, tc.tool, tc.args)
		if err != nil || res.IsError {
			t.Fatalf("隐藏态 MCP %s 失败: %v %+v", tc.tool, err, res)
		}
		var tm, sm map[string]any
		sb, _ := json.Marshal(res.StructuredContent)
		if json.Unmarshal([]byte(res.Content[0].Text), &tm) != nil || json.Unmarshal(sb, &sm) != nil {
			t.Fatalf("%s 输出不是合法 JSON: %s | %s", tc.tool, res.Content[0].Text, sb)
		}
		if _, hasT := tm["vendor"]; hasT {
			t.Fatalf("%s 隐藏态文本含 vendor 键: %s", tc.tool, res.Content[0].Text)
		}
		if _, hasS := sm["vendor"]; hasS {
			t.Fatalf("%s 隐藏态结构化含 vendor 键: %s", tc.tool, sb)
		}
		items, ok := tm[tc.key].([]any)
		if !ok || len(items) == 0 || (tc.wantContent != "" && !strings.Contains(res.Content[0].Text, tc.wantContent)) {
			t.Fatalf("%s 隐藏态丢失结果、URL 或原文: %s", tc.tool, res.Content[0].Text)
		}
	}

	adminKey, _, err := v.g.Access.CreateKey("alice", "admin-k")
	if err != nil {
		t.Fatal(err)
	}
	for _, ep := range []string{"/admin/api/settings/member-visibility", "/admin/api/people/bob/keys"} {
		for _, tc := range []struct {
			cookie *http.Cookie
			hdr    map[string]string
			want   int
		}{
			{nil, nil, http.StatusUnauthorized},
			{v.memberCookie, nil, http.StatusForbidden},
			{nil, map[string]string{"Authorization": "Bearer " + adminKey}, http.StatusForbidden},
			{v.adminCookie, nil, http.StatusOK},
		} {
			rec := v.call(http.MethodGet, ep, "", tc.cookie, tc.hdr)
			if rec.Code != tc.want || rec.Header().Get("X-Tollarch-Request-Id") == "" || rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s want=%d got=%d hdr=%v", ep, tc.want, rec.Code, rec.Header())
			}
		}
	}
	// PUT 切换设置留下一条带请求编号的审计记录。
	beforeAudit, err := v.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{TargetKind: memberVisibilityKind, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	putRec := v.call(http.MethodPut, "/admin/api/settings/member-visibility", `{"show_providers":true,"revision":1}`, v.adminCookie, sameOriginJSONHeaders())
	putReqID := putRec.Header().Get("X-Tollarch-Request-Id")
	if putRec.Code != http.StatusOK || putReqID == "" || putRec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("PUT member-visibility 失败: %d hdr=%v body=%s", putRec.Code, putRec.Header(), putRec.Body.String())
	}
	afterAudit, err := v.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{TargetKind: memberVisibilityKind, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(afterAudit) != len(beforeAudit)+1 || afterAudit[0].RequestID != putReqID {
		t.Fatalf("PUT 审计条数或请求编号异常: before=%d after=%d reqID=%q top=%+v", len(beforeAudit), len(afterAudit), putReqID, afterAudit)
	}
}

func TestMemberVisibilityAdapterResponseFormats(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		var request struct{ Stream bool }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			return
		}
		if !request.Stream {
			fmt.Fprint(w, "{\"model\":\"upstream\",\"choices\":[{\"message\":{\"role\":\"assistant\",\"content\":\"ok\"}}]}\n\n")
			return
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"first","arguments":"{}"}},{"index":1,"id":"b","function":{"name":"second","arguments":"{\"value\":\""}}]}}]}`+"\n\n")
		// Small upstream events become one escaped Messages delta when the second tool is emitted.
		piece := strings.Repeat("<", 1<<20)
		for range 6 {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":1,\"function\":{\"arguments\":\"%s\"}}]}}]}\n\n", piece)
		}
		fmt.Fprint(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":1,"function":{"arguments":"\"}"}}]}}]}`+"\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"tool_calls\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	addVisibilityDeployment(t, v.g, "fixture", up.URL, "provider", "public", "upstream", string(chatAPI), 10)
	t.Run("json", func(t *testing.T) {
		rec := v.call("POST", "/v1/chat/completions", `{"model":"public","messages":[{"role":"user","content":"hi"}]}`, nil, v.bearerHdr())
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"model":"public"`) || rec.Header().Get("Content-Type") != "application/json" {
			t.Fatalf("unexpected JSON response: %d %v %s", rec.Code, rec.Header(), rec.Body)
		}
	})
	t.Run("translated-tools", func(t *testing.T) {
		rec := v.call("POST", "/v1/messages", `{"model":"public","max_tokens":64,"stream":true,"messages":[{"role":"user","content":"hi"}]}`, nil, v.anthropicHdr())
		out := rec.Body.Bytes()
		if rec.Code != 200 || !bytes.Contains(out, []byte(`"model":"public"`)) || !bytes.Contains(out, []byte("event: message_stop")) || bytes.Count(out, []byte(`\u003c`)) != 6<<20 {
			t.Fatalf("incomplete translated tool stream: status %d, bytes %d", rec.Code, len(out))
		}
	})
	if hits.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", hits.Load())
	}
}

func TestMemberVisibilityToolFailures(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.g.Cfg.Groups["eng"] = config.Group{Allow: []string{"tool:web-search", "tool:image-generation"}}
	v.g.SetPlugins([]*manifest.Manifest{
		{ID: "private-search", Kind: manifest.KindTool, Category: "web-search@1", Adapter: "fixture-unavailable"},
		{ID: "private-image", Kind: manifest.KindTool, Category: "image-generation@1", Adapter: "fixture-unavailable"},
	})
	p, err := v.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(context.Background(), ctxKey{}, p)
	v.hide()
	for _, name := range []string{"web_search", "generate_image"} {
		res, err := (mcpProvider{g: v.g}).CallTool(ctx, name, map[string]any{"query": "check", "prompt": "check"})
		if err != nil || !res.IsError || len(res.Content) != 1 || res.Content[0].Text == "" || strings.Contains(res.Content[0].Text, "private-") || strings.Contains(res.Content[0].Text, "fixture-unavailable") || res.StructuredContent != nil {
			t.Errorf("%s: unexpected member error %+v, %v", name, res, err)
		}
	}
	// The administrator changes the setting while the category adapter is running.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := v.g.updateMemberVisibility(context.Background(), true, 1, auditActorContext{})
		if err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"results":[],"answer":"fixture reply"}`)
	}))
	defer upstream.Close()
	v.g.SetPlugins([]*manifest.Manifest{{ID: "private-search", Kind: manifest.KindTool, Category: "web-search@1", Adapter: "tavily", Upstream: manifest.Upstream{URL: upstream.URL}}})
	res, err := (mcpProvider{g: v.g}).CallTool(ctx, "web_search", map[string]any{"query": "check"})
	if err != nil || res.IsError || !strings.Contains(res.Content[0].Text, "fixture reply") || strings.Contains(res.Content[0].Text, "private-search") || !v.g.showProviders() {
		t.Fatalf("visibility changed during a call: %+v, %v", res, err)
	}
}

func TestMemberVisibilityRequestReadyRoute(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	v.hide()
	v.g.Cfg.Groups["eng"] = config.Group{Allow: []string{"model:offline/example"}}
	offline := &manifest.Manifest{ID: "offline-model", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "offline"}, Models: []string{"example"}, Upstream: manifest.Upstream{Protocol: "openai-chat"}, Supply: map[string]any{"api_key": map[string]any{"secret": true}}}
	t.Setenv(offline.SecretEnv("api_key"), "")
	ready := &manifest.Manifest{ID: "ready-model", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "ready"}, Models: []string{"example"}, Upstream: manifest.Upstream{Protocol: "mock"}}
	v.g.SetPlugins([]*manifest.Manifest{offline, ready})
	rec := v.call("GET", "/v1/models", "", nil, v.bearerHdr())
	if rec.Code != 200 || strings.Contains(rec.Body.String(), `"example"`) {
		t.Errorf("unusable model advertised: %d %s", rec.Code, rec.Body)
	}
	rec = v.call("POST", "/portal/api/requests", `{"capability":"model:example","reason":"enable ready route"}`, v.memberCookie, sameOriginJSONHeaders())
	if rec.Code != 201 {
		t.Fatalf("request failed: %d %s", rec.Code, rec.Body)
	}
	rows := v.g.Access.Requests("bob", "pending")
	if len(rows) != 1 || rows[0].Capability != "model:ready/example" {
		t.Fatalf("incorrect approval target: %+v", rows)
	}
	v.g.Cfg.Groups["eng"] = config.Group{Allow: []string{"model:offline/example", "model:ready/example"}}
	rec = v.call("GET", "/portal/api/models", "", v.memberCookie, nil)
	var models struct{ Models []portalModelCard }
	if err := json.Unmarshal(rec.Body.Bytes(), &models); err != nil {
		t.Fatal(err)
	}
	for _, card := range models.Models {
		if card.ID == "example" && card.Availability == "ready" && len(card.ClientProtocols) > 0 {
			return
		}
	}
	t.Fatalf("missing callable portal card: %d %s", rec.Code, rec.Body)
}

func TestMemberVisibilityNestedManagedNames(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"managed reply"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer up.Close()
	const bare = "echo"
	const static = "managed/echo"
	const managed = "managed/managed/managed/echo"
	v.g.SetPlugins(nil)
	addVisibilityDeployment(t, v.g, "example", up.URL, "up", bare, "fixture", "openai-chat", 10)
	v.g.SetPlugins([]*manifest.Manifest{{ID: "model-editions", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "editions"}, Models: []string{bare, static, "managed/managed/echo"}, Upstream: manifest.Upstream{Protocol: "mock"}}})
	v.hide()
	post := func(path, body string) *httptest.ResponseRecorder {
		return v.call("POST", path, body, v.memberCookie, sameOriginJSONHeaders())
	}
	grant := func(names ...string) {
		v.g.Bus.Wait()
		v.g.Cfg.Groups["eng"] = config.Group{Allow: names}
	}
	call := func(name string) *httptest.ResponseRecorder {
		return v.call("POST", "/v1/chat/completions", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"hello"}]}`, name), nil, v.bearer())
	}
	staticID, managedID := "model:editions/"+static, "model:managed/"+bare
	for _, tc := range []struct {
		allow              []string
		visible, forbidden string
	}{
		{[]string{staticID}, static, managed}, {[]string{managedID}, managed, static}, {[]string{staticID, managedID}, managed, ""},
	} {
		grant(tc.allow...)
		for path, r := range map[string]*httptest.ResponseRecorder{
			"/v1/models":         v.call("GET", "/v1/models", "", nil, v.bearer()),
			"/portal/api/models": v.call("GET", "/portal/api/models", "", v.memberCookie, nil),
		} {
			if r.Code != 200 || !strings.Contains(r.Body.String(), fmt.Sprintf("%q", tc.visible)) {
				t.Errorf("%s missing %q: %d %s", path, tc.visible, r.Code, r.Body)
			}
		}
		r := call(tc.visible)
		if r.Code != 200 || strings.Contains(r.Body.String(), "managed reply") != (tc.visible == managed) {
			t.Errorf("wrong target for %q: %d %s", tc.visible, r.Code, r.Body)
		}
		r = post("/portal/api/try", fmt.Sprintf(`{"model":%q,"prompt":"hello"}`, tc.visible))
		if r.Code != 200 || strings.Contains(r.Body.String(), "managed reply") != (tc.visible == managed) {
			t.Errorf("try %q: %d %s", tc.visible, r.Code, r.Body)
		}
		if tc.forbidden != "" && call(tc.forbidden).Code == 200 {
			t.Fatalf("unexpected access to %q", tc.forbidden)
		}
	}
	grant()
	for _, tc := range []struct{ public, real string }{{static, staticID}, {managed, managedID}} {
		r := post("/portal/api/requests", fmt.Sprintf(`{"capability":"model:%s","reason":"use model"}`, tc.public))
		var receipt access.Request
		if r.Code != 201 || json.Unmarshal(r.Body.Bytes(), &receipt) != nil || receipt.Capability != "model:"+tc.public {
			t.Fatalf("request %q: %d %s", tc.public, r.Code, r.Body)
		}
		var found bool
		for _, row := range v.g.Access.Requests("bob", "pending") {
			if row.ID == receipt.ID && row.Capability == tc.real {
				found = true
			}
		}
		if !found {
			t.Fatalf("approval target for %q should be %q", tc.public, tc.real)
		}
		history := v.call("GET", "/portal/api/requests", "", v.memberCookie, nil)
		if history.Code != 200 || !strings.Contains(history.Body.String(), fmt.Sprintf("%q", receipt.Capability)) {
			t.Fatalf("request history for %q: %d %s", tc.public, history.Code, history.Body)
		}
		r = v.call("POST", "/admin/api/requests/"+receipt.ID, `{"approve":true}`, v.adminCookie, sameOriginJSONHeaders())
		if r.Code != 200 || call(tc.public).Code != 200 {
			t.Fatalf("approval did not enable %q", tc.public)
		}
	}
}

func TestMemberVisibilityGeminiListedPathRoundTrip(t *testing.T) {
	v := newVisibilityGuardEnv(t)
	const modelName = "team/edition/model"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		action := strings.TrimPrefix(r.URL.Path, "/v1beta/models/"+modelName+":")
		switch action {
		case "generateContent":
			fmt.Fprint(w, `{"candidates":[{"content":{"role":"model","parts":[{"text":"native fixture"}]},"finishReason":"STOP"}]}`)
		case "countTokens":
			fmt.Fprint(w, `{"totalTokens":3}`)
		case "streamGenerateContent":
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: "+`{"candidates":[{"content":{"parts":[{"text":"native fixture"}]},"finishReason":"STOP"}]}`+"\n\n")
		default:
			t.Errorf("unexpected path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer up.Close()
	v.g.SetPlugins([]*manifest.Manifest{{ID: "model-editions", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "editions"}, Models: []string{modelName}, Upstream: manifest.Upstream{Protocol: "gemini", URL: up.URL + "/v1beta"}}})
	for _, show := range []bool{true, false} {
		name := modelName
		if show {
			name = "editions/" + name
		} else {
			v.hide()
		}
		r := v.call("GET", "/v1beta/models", "", nil, v.geminiHdr())
		if r.Code != 200 || !strings.Contains(r.Body.String(), fmt.Sprintf("%q", "models/"+name)) {
			t.Fatalf("missing listed name %q: %s", name, r.Body)
		}
		for _, action := range []string{"generateContent", "streamGenerateContent?alt=sse", "countTokens"} {
			r = v.call("POST", "/v1beta/models/"+name+":"+action, `{"contents":[{"parts":[{"text":"hi"}]}]}`, nil, v.geminiHdr())
			want := "native fixture"
			if action == "countTokens" {
				want = "totalTokens"
			}
			if r.Code != 200 || !strings.Contains(r.Body.String(), want) {
				t.Errorf("%s %s: %d %s", name, action, r.Code, r.Body)
			}
		}
	}
}
