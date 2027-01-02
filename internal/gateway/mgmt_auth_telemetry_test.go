package gateway

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// TestDeniedAdminAndMgmtRoutesDoNotWriteKeyTelemetry 验证个人密钥与服务账号密钥访问被拒绝的管理路由时：
// 1. 合法密钥返回 403，CIDR 拦截/已吊销/已过期密钥返回 401；
// 2. 借助 SQLite AFTER UPDATE OF last_used_at 触发器证明 api_keys.last_used_at 零写入。
func TestDeniedAdminAndMgmtRoutesDoNotWriteKeyTelemetry(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	f.g.Cfg.TrustedProxies = []string{"10.0.0.0/8"}

	db := f.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`
		CREATE TABLE api_key_last_used_audit (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			key_id TEXT NOT NULL
		);
		CREATE TRIGGER audit_api_key_last_used_at
		AFTER UPDATE OF last_used_at ON api_keys
		BEGIN
			INSERT INTO api_key_last_used_audit(key_id) VALUES (NEW.id);
		END;
	`); err != nil {
		t.Fatalf("install last_used_at audit trigger: %v", err)
	}

	auditCount := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM api_key_last_used_audit`).Scan(&n); err != nil {
			t.Fatalf("query api_key_last_used_audit: %v", err)
		}
		return n
	}

	assertLastUsedNull := func(keyID string) {
		t.Helper()
		var raw sql.NullString
		if err := db.QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, keyID).Scan(&raw); err != nil {
			t.Fatalf("query last_used_at for %s: %v", keyID, err)
		}
		if raw.Valid && raw.String != "" {
			t.Fatalf("key %s last_used_at = %q, want NULL", keyID, raw.String)
		}
	}

	// 1. 普通个人密钥（无 CIDR 限制）
	personalKey, personalMeta, err := f.g.Access.CreateKey("bob", "bob-plain")
	if err != nil {
		t.Fatalf("CreateKey(personal): %v", err)
	}

	// 2. 带 CIDR 白名单的个人密钥
	cidrKey, cidrMeta, err := f.g.Access.CreateScopedKey(t.Context(), "bob", "bob-cidr", access.ScopedKeyOptions{
		IPAllowlistCIDR: "192.0.2.0/24",
	})
	if err != nil {
		t.Fatalf("CreateScopedKey(cidr): %v", err)
	}

	// 3. 已吊销的个人密钥
	revokedKey, revokedMeta, err := f.g.Access.CreateKey("bob", "bob-revoked")
	if err != nil {
		t.Fatalf("CreateKey(revoked): %v", err)
	}
	if ok, err := f.g.Access.RevokeKey("bob", revokedMeta.ID); !ok || err != nil {
		t.Fatalf("RevokeKey: ok=%v err=%v", ok, err)
	}

	// 4. 已过期的个人密钥
	future := time.Now().UTC().Add(time.Hour)
	expiredKey, expiredMeta, err := f.g.Access.CreateScopedKey(t.Context(), "bob", "bob-expired", access.ScopedKeyOptions{
		ExpiresAt: &future,
	})
	if err != nil {
		t.Fatalf("CreateScopedKey(expired): %v", err)
	}
	past := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano)
	if _, err := db.Exec(`UPDATE api_keys SET expires_at = ? WHERE id = ?`, past, expiredMeta.ID); err != nil {
		t.Fatalf("backdate expires_at: %v", err)
	}

	// 5. 有效服务账号密钥
	_, svcResp, _ := f.createIssue("eng")

	routes := []string{
		"/admin/api/service-accounts",
		"/api/v1/integration-tokens",
		"/api/v1/usage",
	}

	send := func(path, key, clientIP string, want int) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+key)
		if clientIP != "" {
			r.RemoteAddr = "10.0.0.5:12345"
			r.Header.Set("X-Forwarded-For", clientIP)
		}
		w := httptest.NewRecorder()
		f.requestHandler().ServeHTTP(w, r)
		f.g.Bus.Wait()
		if w.Code != want {
			t.Fatalf("GET %s (ip=%q): status=%d, want %d; body=%s", path, clientIP, w.Code, want, w.Body.String())
		}
	}

	cases := []struct {
		name     string
		key      string
		clientIP string
		want     int
	}{
		{name: "valid personal key", key: personalKey, want: http.StatusForbidden},
		{name: "valid service key", key: svcResp.Key, want: http.StatusForbidden},
		{name: "cidr personal key allowed ip", key: cidrKey, clientIP: "192.0.2.7", want: http.StatusForbidden},
		{name: "cidr personal key blocked ip", key: cidrKey, clientIP: "198.51.100.10", want: http.StatusUnauthorized},
		{name: "revoked personal key", key: revokedKey, want: http.StatusUnauthorized},
		{name: "expired personal key", key: expiredKey, want: http.StatusUnauthorized},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, route := range routes {
				send(route, tc.key, tc.clientIP, tc.want)
			}
		})
	}

	if err := f.g.Access.FlushKeyUse(t.Context()); err != nil {
		t.Fatalf("FlushKeyUse after denied routes: %v", err)
	}
	if got := auditCount(); got != 0 {
		t.Fatalf("api_keys.last_used_at trigger fired %d times on denied admin/mgmt routes, want 0", got)
	}
	for _, keyID := range []string{personalMeta.ID, cidrMeta.ID, revokedMeta.ID, expiredMeta.ID, svcResp.Meta.ID} {
		assertLastUsedNull(keyID)
	}

	// 正向校验：触发器本身正常工作，数据面合法调用会触发一次 last_used_at 写入。
	send("/v1/models", cidrKey, "192.0.2.7", http.StatusOK)
	if err := f.g.Access.FlushKeyUse(t.Context()); err != nil {
		t.Fatalf("FlushKeyUse after /v1/models: %v", err)
	}
	if got := auditCount(); got != 1 {
		t.Fatalf("sanity check: expected trigger count 1 after /v1/models, got %d", got)
	}
}
