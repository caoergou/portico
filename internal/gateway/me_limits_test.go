package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestMeLimitsAuthAndRedaction(t *testing.T) {
	e := setup(t)
	e.g.Cfg.Profile = "selfhost"
	e.g.Cfg.Keys = append(e.g.Cfg.Keys, config.Key{Key: "pk-bob-marker-secret-7788", User: "bob", Name: "bob-marker"})
	e.g.Access = access.New(e.g.Cfg)
	attachTempSQLiteStore(t, e, false)
	statsSession(t, e)

	// 1. Anonymous and invalid keys return 401 with X-Tollarch-Request-Id.
	for _, tc := range []struct {
		name, authHeader string
	}{
		{"anonymous", ""},
		{"invalid_key", "Bearer pk-does-not-exist"},
	} {
		req := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
		if tc.authHeader != "" {
			req.Header.Set("Authorization", tc.authHeader)
		}
		rec := httptest.NewRecorder()
		e.g.handleMeLimits(rec, req)
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("%s: expected 401 with request id, got %d", tc.name, rec.Code)
		}
	}

	// 2. OIDC session cookie without a Data-plane key is rejected with 401 (S6 / INV-11).
	cookieReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	cookieReq.AddCookie(issueSessionCookie(t, e.g, "alice", time.Hour))
	sessionResp := httptest.NewRecorder()
	e.g.handleMeLimits(sessionResp, cookieReq)
	if sessionResp.Code != http.StatusUnauthorized {
		t.Fatalf("cookie session must not access /v1/me/limits, got %d", sessionResp.Code)
	}

	// 3. Record admin spend (must not leak), bob USD spend, and bob unknown-price call.
	now := time.Now().UTC()
	for _, row := range []meter.Row{
		{
			Time: now, RequestID: "admin-secret-req", User: "alice", Capability: "model:mock/echo",
			Plugin: "channel-secret-upstream", UpstreamModel: "secret-upstream-model", Status: "ok",
			Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 100, Currency: "USD", Cost: 99.0}},
		},
		{
			Time: now, RequestID: "bob-paid-req", User: "bob", Capability: "model:mock/echo",
			Plugin: "channel-internal-east", UpstreamModel: "upstream-private-v1", Status: "ok",
			Attempts: []meter.Attempt{{ID: "att-1", Plugin: "channel-internal-east", Egress: "corp-proxy", ProviderRequestID: "prov-999"}},
			Dims: []meter.Dim{
				{Dim: "input_tokens", Quantity: 1000, Currency: "USD", Cost: 0.30},
				{Dim: "output_tokens", Quantity: 500, Currency: "USD", Cost: 0.12},
			},
		},
		{
			Time: now, RequestID: "bob-unknown-req", User: "bob", Capability: "model:mock/echo",
			Status: "unknown", Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 10, PriceStatus: "unknown"}},
		},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	req.Header.Set("Authorization", "Bearer pk-bob-marker-secret-7788")
	rec := httptest.NewRecorder()
	e.g.handleMeLimits(rec, req)
	raw := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("unexpected response: %d %s", rec.Code, raw)
	}

	var out meLimitsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.User != "bob" || out.Key.Name != "bob-marker" || out.Key.Prefix == "" ||
		out.SpentMicrodollars != 420_000 || out.PendingCostRows != 1 ||
		out.SoftBudget.Status != "unconfigured" || len(out.AllowedModels) == 0 {
		t.Fatalf("unexpected me limits payload: %+v", out)
	}
	for _, forbidden := range []string{
		"pk-bob-marker-secret-7788", "7788", "secret", "alice", "99",
		"channel-internal-east", "upstream-private-v1", "corp-proxy", "prov-999",
		"attempts", "upstream_model", "base_url", "credential_env", "plugin",
	} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("response leaked forbidden token %q: %s", forbidden, raw)
		}
	}

	// 4. Stored self-service key resolves ID and Prefix without exposing secret body; POST returns 405.
	plain, meta, err := e.g.Access.CreateKey("bob", "bob-self")
	if err != nil {
		t.Fatal(err)
	}
	selfReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	selfReq.Header.Set("Authorization", "Bearer "+plain)
	selfRec := httptest.NewRecorder()
	e.g.handleMeLimits(selfRec, selfReq)
	var selfOut meLimitsResponse
	if err := json.Unmarshal(selfRec.Body.Bytes(), &selfOut); err != nil {
		t.Fatal(err)
	}
	if selfRec.Code != http.StatusOK || selfOut.Key.ID != meta.ID || selfOut.Key.Prefix != meta.Prefix || strings.Contains(selfRec.Body.String(), plain) {
		t.Fatalf("stored key metadata mismatch or leaked plaintext: %d %+v", selfRec.Code, selfOut)
	}
	// Pre-populated context principal skips redundant Authenticate while enforcing key/budget DTO rules (S4).
	bobP, err := e.g.Access.Authenticate(plain)
	if err != nil {
		t.Fatal(err)
	}
	ctxReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	ctxReq = ctxReq.WithContext(context.WithValue(ctxReq.Context(), ctxKey{}, bobP))
	ctxRec := httptest.NewRecorder()
	e.g.handleMeLimits(ctxRec, ctxReq)
	var ctxOut meLimitsResponse
	if err := json.Unmarshal(ctxRec.Body.Bytes(), &ctxOut); err != nil {
		t.Fatal(err)
	}
	if ctxRec.Code != http.StatusOK || ctxOut.Key.ID != meta.ID || ctxOut.Key.Name != meta.Name || ctxOut.Key.Prefix != meta.Prefix {
		t.Fatalf("context principal path expected 200 with exact key metadata, got %d (%+v)", ctxRec.Code, ctxOut.Key)
	}

	postReq := httptest.NewRequest(http.MethodPost, "/v1/me/limits", nil)
	postRec := httptest.NewRecorder()
	e.g.handleMeLimits(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 405 with request id, got %d", postRec.Code)
	}
}

func TestMeLimitsBudgetThresholdsAndCurrencyIsolation(t *testing.T) {
	e := setup(t)
	e.g.Cfg.Groups["eng"] = config.Group{
		Allow:  []string{"model:*"},
		Budget: map[string]float64{"USD": 1.0},
	}

	callBob := func() meLimitsResponse {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
		req.Header.Set("x-api-key", "kb")
		rec := httptest.NewRecorder()
		e.g.handleMeLimits(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out meLimitsResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	if out := callBob(); out.SoftBudget.Status != "ok" || out.SoftBudget.LimitMicrodollars == nil || *out.SoftBudget.LimitMicrodollars != 1_000_000 ||
		out.SoftBudget.RemainingMicrodollars == nil || *out.SoftBudget.RemainingMicrodollars != 1_000_000 {
		t.Fatalf("expected ok budget: %+v", out)
	}

	// Pending unknown-cost rows under budget surface ok_pending + spent_is_lower_bound=true (S3 / INV-03).
	now := time.Now().UTC()
	_ = e.g.Ledger.Record(meter.Row{
		Time: now, RequestID: "bob-pending-under", User: "bob", Capability: "model:mock/echo", Status: "unknown",
		Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 10, PriceStatus: "unknown"}},
	})
	if out := callBob(); out.SoftBudget.Status != "ok_pending" || !out.SoftBudget.SpentIsLowerBound || out.SoftBudget.PendingCostRows != 1 {
		t.Fatalf("expected ok_pending with spent_is_lower_bound=true when pending rows exist: %+v", out.SoftBudget)
	}

	_ = e.g.Ledger.Record(meter.Row{
		Time: now, RequestID: "bob-warn", User: "bob", Capability: "model:mock/echo", Status: "ok",
		Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 0.85}},
	})
	if out := callBob(); out.SoftBudget.Status != "warning" || !out.SoftBudget.SpentIsLowerBound || *out.SoftBudget.SpentMicrodollars != 850_000 || *out.SoftBudget.RemainingMicrodollars != 150_000 {
		t.Fatalf("expected warning budget at 85%%: %+v", out)
	}

	_ = e.g.Ledger.Record(meter.Row{
		Time: now, RequestID: "bob-over", User: "bob", Capability: "model:mock/echo", Status: "ok",
		Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 0.25}},
	})
	if out := callBob(); out.SoftBudget.Status != "exceeded" || *out.SoftBudget.SpentMicrodollars != 1_100_000 || *out.SoftBudget.RemainingMicrodollars != 0 {
		t.Fatalf("expected exceeded budget: %+v", out)
	}

	// Non-USD budget (carol/design with CNY) preserves explicit 0 spent before any usage (O4),
	// and never contaminates USD spent_microdollars (B5).
	design := e.g.Cfg.Groups["design"]
	design.Budget = map[string]float64{"CNY": 1.0}
	e.g.Cfg.Groups["design"] = design

	zeroCheckReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	zeroCheckReq.Header.Set("Authorization", "Bearer kc")
	zeroCheckRec := httptest.NewRecorder()
	e.g.handleMeLimits(zeroCheckRec, zeroCheckReq)
	if zeroCheckRec.Code != http.StatusOK || !strings.Contains(zeroCheckRec.Body.String(), `"spent": 0`) {
		t.Fatalf("explicit 0 non-USD spent must not be omitted: %s", zeroCheckRec.Body.String())
	}

	_ = e.g.Ledger.Record(meter.Row{
		Time: now, RequestID: "carol-cny", User: "carol", Capability: "tool:image-generation", Status: "ok",
		Dims: []meter.Dim{{Dim: "output_image", Quantity: 1, Currency: "CNY", Cost: 0.13}},
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	req.Header.Set("Authorization", "Bearer kc")
	rec := httptest.NewRecorder()
	e.g.handleMeLimits(rec, req)
	var carolOut meLimitsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &carolOut); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusOK || carolOut.SpentMicrodollars != 0 || carolOut.SoftBudget.Status != "unconfigured" ||
		len(carolOut.Budgets) != 1 || carolOut.Budgets[0].Currency != "CNY" || carolOut.Budgets[0].LimitMicrodollars != nil ||
		carolOut.Budgets[0].Spent == nil || *carolOut.Budgets[0].Spent != 0.13 {
		t.Fatalf("non-USD budget violated currency isolation: %+v", carolOut)
	}
}

func TestStableKeyIDEndToEndAcceptanceMatrix(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")
	const staticLaptopKey = "pk-static-laptop-TEST_ONLY_MARKER_9876"

	e := setup(t)
	e.g.Cfg.Profile = "selfhost"
	e.g.Cfg.Keys = append(e.g.Cfg.Keys, config.Key{Key: staticLaptopKey, User: "bob", Name: "laptop"})
	e.g.Access = access.New(e.g.Cfg)
	if err := e.g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.g.Access.Close() })
	led, err := meter.NewWithStore(e.g.Access.SQLiteStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led.Close() })
	e.g.Ledger = led
	mgr, err := auth.New(ctx, auth.Config{Issuer: "mock", PublicURL: "http://tollarch.test"})
	if err != nil {
		t.Fatal(err)
	}
	e.g.Auth = mgr
	handler := e.requestHandler()

	bobCookie := issueSessionCookie(t, e.g, "bob", time.Hour)
	adminCookie := issueSessionCookie(t, e.g, "alice", time.Hour)

	callChat := func(bearer string, cookie *http.Cookie, path string) (int, string) {
		t.Helper()
		body := bytes.NewBufferString(`{"model":"mock/echo","messages":[{"role":"user","content":"ping"}]}`)
		req := httptest.NewRequest(http.MethodPost, path, body)
		req.Header.Set("Content-Type", "application/json")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("Origin", "http://tollarch.test")
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		e.g.Bus.Wait()
		return rec.Code, rec.Header().Get("X-Tollarch-Request-Id")
	}
	callLimits := func(bearer string) (int, meLimitsResponse, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		var out meLimitsResponse
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, out, rec.Body.String()
	}
	fetchPortalUsage := func() (map[string]memberUsageRow, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/portal/api/usage?n=50", nil)
		req.AddCookie(bobCookie)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("/portal/api/usage status=%d body=%s", rec.Code, rec.Body.String())
		}
		var payload struct {
			Recent []memberUsageRow `json:"recent"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
			t.Fatal(err)
		}
		byReq := map[string]memberUsageRow{}
		for _, r := range payload.Recent {
			byReq[r.RequestID] = r
		}
		return byReq, rec.Body.String()
	}
	findLedgerEvent := func(reqID string) meter.LedgerEvent {
		t.Helper()
		events, err := e.g.Ledger.QueryHistory(ctx, meter.UsageFilter{RequestID: reqID})
		if err != nil || len(events) != 1 {
			t.Fatalf("按请求 ID %q 查询账本失败: len=%d err=%v", reqID, len(events), err)
		}
		return events[0]
	}

	// 1. same_name：同一成员两把同名 personal key，意图/账本/本人额度/用量查询各自精准归属。
	plain1, meta1, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	plain2, meta2, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	code1, reqID1 := callChat(plain1, nil, "/v1/chat/completions")
	code2, reqID2 := callChat(plain2, nil, "/v1/chat/completions")
	if code1 != http.StatusOK || code2 != http.StatusOK || reqID1 == "" || reqID2 == "" {
		t.Fatalf("同名个人 key 调用失败: (%d,%q) (%d,%q)", code1, reqID1, code2, reqID2)
	}
	if ev1 := findLedgerEvent(reqID1); ev1.KeyID != meta1.ID || ev1.KeyName != "laptop" {
		t.Fatalf("req1 账本归属异常: %+v", ev1)
	}
	if ev2 := findLedgerEvent(reqID2); ev2.KeyID != meta2.ID || ev2.KeyName != "laptop" {
		t.Fatalf("req2 账本归属异常: %+v", ev2)
	}
	if c, lim1, _ := callLimits(plain1); c != http.StatusOK || lim1.Key.ID != meta1.ID || lim1.Key.Prefix != meta1.Prefix || lim1.Key.Name != "laptop" {
		t.Fatalf("key1 /v1/me/limits 归属异常: code=%d %+v", c, lim1.Key)
	}
	if c, lim2, _ := callLimits(plain2); c != http.StatusOK || lim2.Key.ID != meta2.ID || lim2.Key.Prefix != meta2.Prefix || lim2.Key.Name != "laptop" {
		t.Fatalf("key2 /v1/me/limits 归属异常: code=%d %+v", c, lim2.Key)
	}
	// 同步覆盖非预意图记账路径（如 /v1/search）透传稳定 KeyID 与 KeyName。
	searchReq := httptest.NewRequest(http.MethodPost, "/v1/search", bytes.NewBufferString(`{"query":"tollarch"}`))
	searchReq.Header.Set("Content-Type", "application/json")
	searchReq.Header.Set("Authorization", "Bearer "+plain2)
	searchRec := httptest.NewRecorder()
	handler.ServeHTTP(searchRec, searchReq)
	e.g.Bus.Wait()
	if searchRec.Code != http.StatusOK {
		t.Fatalf("工具调用失败: %d %s", searchRec.Code, searchRec.Body.String())
	}
	toolRows, err := e.g.Ledger.QueryHistory(ctx, meter.UsageFilter{UserID: "bob", Capability: "tool:web-search"})
	if err != nil || len(toolRows) != 1 || toolRows[0].KeyID != meta2.ID || toolRows[0].KeyName != "laptop" {
		t.Fatalf("非预意图路径账本归属异常: rows=%+v err=%v", toolRows, err)
	}

	// 2. existing_keys：预植升级前合法存储密钥，首次调用直接沿用原编号。
	const existingPlain = "legacy-bob-existing-key-marker"
	const existingID = "existing-key-id-01"
	sumExisting := sha256.Sum256([]byte(existingPlain))
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`
		INSERT INTO api_keys (id, user_id, name, prefix, key_hash, created_at)
		VALUES (?, 'bob', 'old-laptop', 'legacy…', ?, ?)
	`, existingID, hex.EncodeToString(sumExisting[:]), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	codeEx, reqIDEx := callChat(existingPlain, nil, "/v1/chat/completions")
	if codeEx != http.StatusOK || reqIDEx == "" {
		t.Fatalf("升级前既有密钥调用失败: %d", codeEx)
	}
	if evEx := findLedgerEvent(reqIDEx); evEx.KeyID != existingID || evEx.KeyName != "old-laptop" {
		t.Fatalf("升级前既有密钥未沿用原编号: %+v", evEx)
	}
	if c, limEx, _ := callLimits(existingPlain); c != http.StatusOK || limEx.Key.ID != existingID {
		t.Fatalf("升级前既有密钥 /v1/me/limits 异常: code=%d %+v", c, limEx.Key)
	}

	// 3. credential_planes：同名静态 YAML key、门户会话与名为 portal 的个人 key 严格隔离。
	portalKeyPlain, portalKeyMeta, err := e.g.Access.CreateKey("bob", "portal")
	if err != nil {
		t.Fatal(err)
	}
	codeStatic, reqIDStatic := callChat(staticLaptopKey, nil, "/v1/chat/completions")
	codeTry, reqIDTry := callChat("", bobCookie, "/portal/api/try/chat/completions")
	codePortalKey, reqIDPortalKey := callChat(portalKeyPlain, nil, "/v1/chat/completions")
	if codeStatic != http.StatusOK || codeTry != http.StatusOK || codePortalKey != http.StatusOK {
		t.Fatalf("多凭证平面调用失败: static=%d try=%d portalKey=%d", codeStatic, codeTry, codePortalKey)
	}
	evStatic := findLedgerEvent(reqIDStatic)
	if !strings.HasPrefix(evStatic.KeyID, "cfg_") || evStatic.KeyID == meta1.ID || evStatic.KeyID == meta2.ID || evStatic.KeyName != "laptop" {
		t.Fatalf("静态 key 不得串户到同名个人 key: %+v", evStatic)
	}
	cStaticLim, limStatic, rawStaticLim := callLimits(staticLaptopKey)
	if cStaticLim != http.StatusOK || limStatic.Key.ID != evStatic.KeyID || limStatic.Key.Prefix == "" || limStatic.Key.ID == meta1.ID || limStatic.Key.ID == meta2.ID {
		t.Fatalf("静态 key /v1/me/limits 串户或异常: code=%d %+v", cStaticLim, limStatic.Key)
	}
	// 无请求头的预置上下文主体路径同样返回静态 key 的稳定编号与安全掩码前缀。
	pStaticCtx, err := e.g.Access.Authenticate(staticLaptopKey)
	if err != nil {
		t.Fatal(err)
	}
	staticCtxReq := httptest.NewRequest(http.MethodGet, "/v1/me/limits", nil)
	staticCtxReq = staticCtxReq.WithContext(context.WithValue(staticCtxReq.Context(), ctxKey{}, pStaticCtx))
	staticCtxRec := httptest.NewRecorder()
	e.g.handleMeLimits(staticCtxRec, staticCtxReq)
	var staticCtxOut meLimitsResponse
	if err := json.Unmarshal(staticCtxRec.Body.Bytes(), &staticCtxOut); err != nil {
		t.Fatal(err)
	}
	if staticCtxRec.Code != http.StatusOK || staticCtxOut.Key.ID != evStatic.KeyID ||
		staticCtxOut.Key.Name != "laptop" || staticCtxOut.Key.Prefix != limStatic.Key.Prefix {
		t.Fatalf("上下文注入静态 key 返回异常: code=%d %+v", staticCtxRec.Code, staticCtxOut.Key)
	}
	// 服务账号两把同名 "runner" 密钥同样携带独立稳定编号，且 /portal/api/usage 返回 403。
	var zeroSvcRev uint64
	sa, err := e.g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{
		Revision: &zeroSvcRev, Name: "ci-runner", Owner: "alice", Groups: []string{"eng"},
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	saRev1, svcMeta1, svcPlain1, err := e.g.Access.IssueServiceKey(ctx, sa.ID, access.ServiceAccountChange{
		Revision: &sa.Revision, Name: "runner",
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	_, svcMeta2, svcPlain2, err := e.g.Access.IssueServiceKey(ctx, sa.ID, access.ServiceAccountChange{
		Revision: &saRev1, Name: "runner",
	}, access.AuditEvent{Actor: "alice", AuthMethod: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	cSvc1, svcReqID1 := callChat(svcPlain1, nil, "/v1/chat/completions")
	cSvc2, svcReqID2 := callChat(svcPlain2, nil, "/v1/chat/completions")
	if cSvc1 != http.StatusOK || cSvc2 != http.StatusOK || svcReqID1 == "" || svcReqID2 == "" {
		t.Fatalf("服务账号同名 key 调用失败: (%d,%q) (%d,%q)", cSvc1, svcReqID1, cSvc2, svcReqID2)
	}
	if evS1 := findLedgerEvent(svcReqID1); evS1.KeyID != svcMeta1.ID || evS1.KeyName != "runner" {
		t.Fatalf("服务账号 key1 账本归属异常: %+v", evS1)
	}
	if evS2 := findLedgerEvent(svcReqID2); evS2.KeyID != svcMeta2.ID || evS2.KeyName != "runner" || evS2.KeyID == svcMeta1.ID {
		t.Fatalf("服务账号 key2 账本归属异常: %+v", evS2)
	}
	if c, limS1, _ := callLimits(svcPlain1); c != http.StatusOK || limS1.Key.ID != svcMeta1.ID || limS1.Key.Prefix != svcMeta1.Prefix || limS1.Key.Name != "runner" {
		t.Fatalf("服务账号 key1 /v1/me/limits 异常: code=%d %+v", c, limS1.Key)
	}
	if c, limS2, _ := callLimits(svcPlain2); c != http.StatusOK || limS2.Key.ID != svcMeta2.ID || limS2.Key.Prefix != svcMeta2.Prefix || limS2.Key.Name != "runner" {
		t.Fatalf("服务账号 key2 /v1/me/limits 异常: code=%d %+v", c, limS2.Key)
	}
	svcPortalReq := httptest.NewRequest(http.MethodGet, "/portal/api/usage", nil)
	svcPortalReq.Header.Set("Authorization", "Bearer "+svcPlain1)
	svcPortalRec := httptest.NewRecorder()
	handler.ServeHTTP(svcPortalRec, svcPortalReq)
	if svcPortalRec.Code != http.StatusForbidden {
		t.Fatalf("服务账号 key 访问 /portal/api/usage 应返回 403，实际 %d", svcPortalRec.Code)
	}
	if evTry := findLedgerEvent(reqIDTry); evTry.KeyID != "" || evTry.KeyName != "portal" {
		t.Fatalf("门户会话不得写入个人 key 编号: %+v", evTry)
	}
	if evPK := findLedgerEvent(reqIDPortalKey); evPK.KeyID != portalKeyMeta.ID || evPK.KeyName != "portal" {
		t.Fatalf("名为 portal 的个人 key 应归属自身编号: %+v", evPK)
	}
	// selfhost 模式下个人 key 可只读本人用量（供 tollarch usage 使用），但仍不可调用会话专属密钥管理接口。
	portalKeyUsageReq := httptest.NewRequest(http.MethodGet, "/portal/api/usage", nil)
	portalKeyUsageReq.Header.Set("Authorization", "Bearer "+portalKeyPlain)
	portalKeyUsageRec := httptest.NewRecorder()
	handler.ServeHTTP(portalKeyUsageRec, portalKeyUsageReq)
	if portalKeyUsageRec.Code != http.StatusOK {
		t.Fatalf("selfhost 下个人 key 访问 /portal/api/usage 应返回 200，实际 %d", portalKeyUsageRec.Code)
	}
	portalKeyKeysReq := httptest.NewRequest(http.MethodGet, "/portal/api/keys", nil)
	portalKeyKeysReq.Header.Set("Authorization", "Bearer "+portalKeyPlain)
	portalKeyKeysRec := httptest.NewRecorder()
	handler.ServeHTTP(portalKeyKeysRec, portalKeyKeysReq)
	if portalKeyKeysRec.Code != http.StatusForbidden {
		t.Fatalf("selfhost 下个人 key 访问 /portal/api/keys 应返回 403，实际 %d", portalKeyKeysRec.Code)
	}

	// 4. revoke_reissue：吊销 key1 后同名重签 key3，旧调用保持归属旧编号、旧 key 返回 401，重启后结论不变。
	if ok, err := e.g.Access.RevokeKey("bob", meta1.ID); !ok || err != nil {
		t.Fatalf("吊销 key1 失败: ok=%v err=%v", ok, err)
	}
	plain3, meta3, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if meta3.ID == meta1.ID {
		t.Fatalf("重签 key 编号不得与已吊销旧编号重复: %s", meta3.ID)
	}
	if c, _ := callChat(plain1, nil, "/v1/chat/completions"); c != http.StatusUnauthorized {
		t.Fatalf("已吊销旧 key 调用模型应返回 401，实际 %d", c)
	}
	if c, _, _ := callLimits(plain1); c != http.StatusUnauthorized {
		t.Fatalf("已吊销旧 key 访问 /v1/me/limits 应返回 401，实际 %d", c)
	}
	code3, reqID3 := callChat(plain3, nil, "/v1/chat/completions")
	if code3 != http.StatusOK {
		t.Fatalf("重签 key3 调用失败: %d", code3)
	}

	// 验证 /portal/api/usage 展示各请求的准确稳定编号与显示名称。
	usageByReq, rawPortalUsage := fetchPortalUsage()
	if r := usageByReq[reqID1]; r.KeyID != meta1.ID || r.Key != "laptop" {
		t.Fatalf("吊销前调用在 /portal/api/usage 中必须保留旧编号: %+v", r)
	}
	if r := usageByReq[reqID2]; r.KeyID != meta2.ID || r.Key != "laptop" {
		t.Fatalf("key2 在 /portal/api/usage 中归属异常: %+v", r)
	}
	if r := usageByReq[reqID3]; r.KeyID != meta3.ID || r.Key != "laptop" {
		t.Fatalf("key3 在 /portal/api/usage 中归属异常: %+v", r)
	}
	if r := usageByReq[reqIDTry]; r.KeyID != "" || r.Key != "portal" {
		t.Fatalf("门户会话在 /portal/api/usage 中不应带 key_id: %+v", r)
	}

	// 5. identity_privacy：FOCUS 导出、/portal/api/usage、/v1/me/limits 沿用授权且绝不泄露明文或 key_hash。
	// 成员会话与个人 key 访问导出接口均应返回 403。
	for _, tc := range []struct {
		name   string
		cookie *http.Cookie
		bearer string
	}{
		{"member_cookie", bobCookie, ""},
		{"personal_key", nil, plain2},
	} {
		req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv", nil)
		if tc.cookie != nil {
			req.AddCookie(tc.cookie)
		}
		if tc.bearer != "" {
			req.Header.Set("Authorization", "Bearer "+tc.bearer)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s 访问 FOCUS 导出应返回 403，实际 %d", tc.name, rec.Code)
		}
	}

	expReq := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv", nil)
	expReq.AddCookie(adminCookie)
	expRec := httptest.NewRecorder()
	handler.ServeHTTP(expRec, expReq)
	if expRec.Code != http.StatusOK {
		t.Fatalf("管理员导出 FOCUS 失败: %d %s", expRec.Code, expRec.Body.String())
	}
	rawCSV := expRec.Body.String()
	csvRows, err := csv.NewReader(strings.NewReader(rawCSV)).ReadAll()
	if err != nil || len(csvRows) < 2 {
		t.Fatalf("解析 FOCUS CSV 失败: rows=%d err=%v", len(csvRows), err)
	}
	colIdx := map[string]int{}
	for i, h := range csvRows[0] {
		colIdx[h] = i
	}
	csvKeyByReq := map[string]string{}
	for _, row := range csvRows[1:] {
		csvKeyByReq[row[colIdx["x_tollarch_request_id"]]] = row[colIdx["x_tollarch_key_id"]]
	}
	if csvKeyByReq[reqID1] != meta1.ID || csvKeyByReq[reqID2] != meta2.ID || csvKeyByReq[reqID3] != meta3.ID ||
		csvKeyByReq[reqIDStatic] != evStatic.KeyID || csvKeyByReq[reqIDTry] != "" ||
		csvKeyByReq[svcReqID1] != svcMeta1.ID || csvKeyByReq[svcReqID2] != svcMeta2.ID {
		t.Fatalf("FOCUS CSV x_tollarch_key_id 归属不匹配: %+v", csvKeyByReq)
	}
	auditCSVReq := httptest.NewRequest(http.MethodGet, "/admin/api/audit.csv", nil)
	auditCSVReq.AddCookie(adminCookie)
	auditCSVRec := httptest.NewRecorder()
	handler.ServeHTTP(auditCSVRec, auditCSVReq)
	if auditCSVRec.Code != http.StatusOK {
		t.Fatalf("管理员导出 audit.csv 失败: %d %s", auditCSVRec.Code, auditCSVRec.Body.String())
	}
	portalMeReq := httptest.NewRequest(http.MethodGet, "/portal/api/me", nil)
	portalMeReq.AddCookie(bobCookie)
	portalMeRec := httptest.NewRecorder()
	handler.ServeHTTP(portalMeRec, portalMeReq)
	if portalMeRec.Code != http.StatusOK || strings.Contains(portalMeRec.Body.String(), `"key_prefix"`) {
		t.Fatalf("/portal/api/me 异常或暴露内部 key_prefix 字段: %d %s", portalMeRec.Code, portalMeRec.Body.String())
	}
	_, _, rawLim2 := callLimits(plain2)
	var svcHash1, svcHash2 string
	for id, dst := range map[string]*string{svcMeta1.ID: &svcHash1, svcMeta2.ID: &svcHash2} {
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT key_hash FROM api_keys WHERE id = ?`, id).Scan(dst); err != nil {
			t.Fatalf("读取服务账号 key_hash 失败 (%s): %v", id, err)
		}
	}
	secrets := []string{
		staticLaptopKey, "TEST_ONLY_MARKER_9876",
		plain1, meta1.Hash, plain2, meta2.Hash, plain3, meta3.Hash,
		portalKeyPlain, portalKeyMeta.Hash, existingPlain, hex.EncodeToString(sumExisting[:]),
		svcPlain1, svcHash1, svcPlain2, svcHash2,
	}
	for _, surface := range []struct {
		name, body string
	}{
		{"focus_csv", rawCSV},
		{"audit_csv", auditCSVRec.Body.String()},
		{"portal_me", portalMeRec.Body.String()},
		{"portal_usage", rawPortalUsage},
		{"me_limits_static", rawStaticLim},
		{"me_limits_personal", rawLim2},
	} {
		for _, secret := range secrets {
			if secret != "" && strings.Contains(surface.body, secret) {
				t.Fatalf("%s 泄露了敏感凭证或哈希 %q", surface.name, secret)
			}
		}
	}

	// 重启存储与账本，验证撤销状态与新旧归属结论一致。
	if err := e.g.Ledger.Close(); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e.g.Access = access.New(e.g.Cfg)
	if err := e.g.Access.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	led2, err := meter.NewWithStore(e.g.Access.SQLiteStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = led2.Close() })
	e.g.Ledger = led2
	handler = e.requestHandler()
	if c, _ := callChat(plain1, nil, "/v1/chat/completions"); c != http.StatusUnauthorized {
		t.Fatalf("重启后已吊销旧 key 仍应返回 401，实际 %d", c)
	}
	if ev1 := findLedgerEvent(reqID1); ev1.KeyID != meta1.ID || ev1.KeyName != "laptop" {
		t.Fatalf("重启后旧调用归属改变: %+v", ev1)
	}
	if ev3 := findLedgerEvent(reqID3); ev3.KeyID != meta3.ID || ev3.KeyName != "laptop" {
		t.Fatalf("重启后重签调用归属改变: %+v", ev3)
	}
}

func TestPortalLimitsIncludesPersonalKeySubBudget(t *testing.T) {
	e := limitsFixture(t)
	subCap := int64(2_000_000)
	plain, meta, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "cli-capped", access.ScopedKeyOptions{
		SubBudgetMicros:   &subCap,
		SubBudgetCurrency: "USD",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	paidMicros := int64(450_000)
	for _, row := range []meter.Row{
		{
			Time: now, RequestID: "key-sub-paid", User: "bob", KeyID: meta.ID, Key: meta.Name,
			Capability: "model:mock/echo", Status: "ok",
			Microdollars: &paidMicros, Currency: "USD", PriceSource: "rate_card",
			Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1000, Currency: "USD", Cost: 0.30}, {Dim: "output_tokens", Quantity: 500, Currency: "USD", Cost: 0.15}},
		},
		{
			Time: now, RequestID: "key-sub-unpriced", User: "bob", KeyID: meta.ID, Key: meta.Name,
			Capability: "model:mock/echo", Status: "unknown", CostPending: true,
			Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 100, PriceStatus: "unknown"}},
		},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}

	wKey := limitsRequest(t, e, "GET", "/portal/api/me/limits", "", plain, "", 200)
	var keyOut struct {
		Limits []portalSpendLimit `json:"limits"`
	}
	if err := json.Unmarshal(wKey.Body.Bytes(), &keyOut); err != nil {
		t.Fatal(err)
	}
	if len(keyOut.Limits) != 1 {
		t.Fatalf("expected 1 key sub-budget limit row, got %+v", keyOut.Limits)
	}
	got := keyOut.Limits[0]
	if got.Layer != "key" || string(got.Period) != "total" || got.Currency != "USD" || got.Limit != 2_000_000 ||
		got.Spent == nil || *got.Spent != 450_000 || got.Remaining == nil || *got.Remaining != 1_550_000 ||
		got.Unpriced != 1 || got.Label != "cli-capped" {
		t.Fatalf("unexpected key sub-budget row: %+v", got)
	}

	// Browser session requests have no active key_id and must omit the key row.
	wSession := limitsRequest(t, e, "GET", "/portal/api/me/limits", "bob", "", "", 200)
	var sessOut struct {
		Limits []portalSpendLimit `json:"limits"`
	}
	if err := json.Unmarshal(wSession.Body.Bytes(), &sessOut); err != nil || len(sessOut.Limits) != 0 {
		t.Fatalf("expected browser session to omit key sub-budget row, got %s", wSession.Body.String())
	}
}

func TestPortalLimitsDefaultGroup(t *testing.T) {
	for _, tc := range []struct {
		id, name, label string
		wantDefault     bool
	}{
		{"selfhost", "  ", "selfhost", true},
		{"selfhost", "selfhost", "selfhost", false},
		{"selfhost", "Platform", "Platform", false},
		{"eng", "selfhost", "selfhost", false},
		{"Selfhost", "  ", "Selfhost", false},
	} {
		t.Run(tc.id+"/"+tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			e.g.Cfg.Users["bob"] = config.User{Groups: []string{tc.id}}
			e.g.Cfg.Groups[tc.id] = config.Group{Budget: map[string]float64{"USD": 1}}
			err := e.g.Access.UpsertGroupSharedPool(t.Context(), access.GroupSharedPool{
				GroupID: tc.id, Name: tc.name, SharedPoolEnabled: true, SharedPoolDailyMicros: 200,
			})
			if err != nil {
				t.Fatal(err)
			}
			w := limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200)
			var body struct{ Limits []map[string]any }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Limits) != 2 {
				t.Fatalf("portal limits: %v %s", err, w.Body)
			}
			for i, layer := range []string{"group", "group_pool"} {
				row := body.Limits[i]
				flag, present := row["default_group"]
				if row["layer"] != layer || row["label"] != tc.label || present != tc.wantDefault || present && flag != true {
					t.Errorf("unexpected %s label or default flag: %v", layer, row)
				}
				for _, field := range []string{"source", "group", "group_id", "members"} {
					if _, ok := row[field]; ok {
						t.Errorf("portal exposed %s", field)
					}
				}
			}
			for _, w := range []*httptest.ResponseRecorder{
				limitsRequest(t, e, "GET", "/v1/me/limits", "", "kb", "", 200),
				limitsRequest(t, e, "GET", "/admin/api/people", "alice", "", "", 200),
			} {
				if strings.Contains(w.Body.String(), `"default_group"`) {
					t.Error("portal-only field appeared outside the portal")
				}
			}
		})
	}
}

func TestPortalLimitsDefaultGroupPause(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Users["bob"] = config.User{Groups: []string{"selfhost", "eng"}}
	e.g.Cfg.Groups["selfhost"] = config.Group{}
	limitsRequest(t, e, "PUT", limitsGroup+"selfhost", "alice", "", monthly(0, 0), 200)
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"shared_pool_enabled":true,"shared_pool_daily_micros":100}`, 200)

	// The shared amount is unreadable, but the group pause is certain.
	id, _ := serviceAccountIn(t, e, "Job", "eng")
	execOverviewSQL(t, e, `UPDATE principals SET groups_json='{' WHERE id=?`, id)
	check := func(wantDefault bool) {
		t.Helper()
		w := limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200)
		var body struct {
			Unknown bool `json:"shared_limits_unknown"`
			Limits  []map[string]any
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || !body.Unknown || len(body.Limits) != 1 {
			t.Fatalf("pause: %v %s", err, w.Body)
		}
		row := body.Limits[0]
		flag, present := row["default_group"]
		if row["layer"] != "group" || row["label"] != "selfhost" || row["limit"] != float64(0) || present != wantDefault || present && flag != true {
			t.Errorf("unexpected paused group: %v", row)
		}
	}
	check(true) // The group has a limit but no saved name.
	execOverviewSQL(t, e, `ALTER TABLE groups RENAME TO unavailable_groups`)
	check(false) // An unreadable name must not be treated as absent.
}

func TestPortalLimitsDefaultGroupFromConfig(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e.g.Cfg.Users["bob"] = config.User{Groups: []string{"selfhost"}}
	e.g.Cfg.Groups["selfhost"] = config.Group{Budget: map[string]float64{"USD": 1}}
	w := limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200)
	var body struct{ Limits []map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || len(body.Limits) != 1 ||
		body.Limits[0]["default_group"] != true || body.Limits[0]["label"] != "selfhost" {
		t.Fatalf("configuration-only group: %v %s", err, w.Body)
	}
}
