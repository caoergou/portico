package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

func TestUseStoreRejectsInvalidState(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")
	path := filepath.Join(dir, "state.json")
	svc := New(&config.Config{})
	for _, contents := range []string{`{"users":{},`, "null"} {
		if err := os.WriteFile(dbPath, []byte(contents), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := svc.UseStore(path); err == nil {
			t.Fatalf("loaded invalid sqlite db %q", contents)
		}
		if _, _, err := svc.CreateKey("alice", "laptop"); err == nil {
			t.Fatal("issued key after failing to open the store")
		}
	}
	if err := svc.UseStore(dir); err == nil {
		t.Fatal("loaded a directory as a state file")
	}
}

func TestOffboardAndRestoreOnlySucceedAfterSave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	cfg := &config.Config{Users: map[string]config.User{"member": {}}}
	service := New(cfg)
	if err := service.UseStore(path); err != nil {
		t.Fatal(err)
	}
	key, _, err := service.CreateKey("member", "pilot")
	if err != nil {
		t.Fatal(err)
	}
	installFail := func() {
		t.Helper()
		if _, err := service.SQLiteStore().DB().Exec(`
			CREATE TRIGGER fail_principals_ins BEFORE INSERT ON principals BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END;
			CREATE TRIGGER fail_principals_upd BEFORE UPDATE ON principals BEGIN SELECT RAISE(ABORT, 'simulated write failure'); END;
		`); err != nil {
			t.Fatal(err)
		}
	}
	clearFail := func() {
		t.Helper()
		if _, err := service.SQLiteStore().DB().Exec(`DROP TRIGGER fail_principals_ins; DROP TRIGGER fail_principals_upd;`); err != nil {
			t.Fatal(err)
		}
	}
	installFail()
	if _, _, err := service.Offboard(t.Context(), "member", AuditEvent{}); err == nil {
		t.Fatal("reported a successful offboarding without saving it")
	}
	if _, err := service.Authenticate(key); err != nil {
		t.Fatalf("lost member access on failed write: %v", err)
	}
	clearFail()
	if count, _, err := service.Offboard(t.Context(), "member", AuditEvent{}); count != 1 || err != nil {
		t.Fatalf("offboard: count=%d, err=%v", count, err)
	}
	installFail()
	if restored, err := service.Restore(t.Context(), "member", AuditEvent{}); restored || err == nil {
		t.Fatal("reported a successful restore without saving it")
	}
	if _, off := service.Disabled("member"); !off {
		t.Fatal("failed restore enabled the member")
	}
	clearFail()
	if _, _, err := service.CreateKey("member", "in-flight"); err != ErrUnauthenticated {
		t.Fatal("issued a key after offboarding")
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	reopened := New(cfg)
	if err := reopened.UseStore(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if restored, err := reopened.Restore(t.Context(), "member", AuditEvent{}); !restored || err != nil {
		t.Fatalf("restore after restart: restored=%t, err=%v", restored, err)
	}
	if _, err := reopened.Authenticate(key); err != ErrUnauthenticated {
		t.Fatal("restore revived a revoked member key")
	}
}

func TestAccessWritesRollbackOnStorageFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	service := New(&config.Config{})
	if err := service.UseStore(path); err != nil {
		t.Fatal(err)
	}
	installFail := func() {
		t.Helper()
		if _, err := service.SQLiteStore().DB().Exec(`
			CREATE TRIGGER fail_req_ins BEFORE INSERT ON access_requests BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
			CREATE TRIGGER fail_req_upd BEFORE UPDATE ON access_requests BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
			CREATE TRIGGER fail_grant_ins BEFORE INSERT ON capability_grants BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
			CREATE TRIGGER fail_grant_del BEFORE DELETE ON capability_grants BEGIN SELECT RAISE(ABORT, 'simulated failure'); END;
		`); err != nil {
			t.Fatal(err)
		}
	}
	clearFail := func() {
		t.Helper()
		if _, err := service.SQLiteStore().DB().Exec(`
			DROP TRIGGER fail_req_ins;
			DROP TRIGGER fail_req_upd;
			DROP TRIGGER fail_grant_ins;
			DROP TRIGGER fail_grant_del;
		`); err != nil {
			t.Fatal(err)
		}
	}
	installFail()
	const member, capability = "member", "model:managed/team-code"
	if _, err := service.RequestAccess(member, capability, "pilot"); err == nil || len(service.Requests(member, "")) != 0 {
		t.Fatal("unsaved request appeared in the inbox")
	}
	clearFail()
	request, err := service.RequestAccess(member, capability, "pilot")
	if err != nil {
		t.Fatal(err)
	}
	installFail()
	if _, err := decide(service, request.ID, true, "admin", ""); err == nil || service.grantedTo(member, capability) || len(service.Requests(member, "pending")) != 1 {
		t.Fatal("failed approval changed pending request or model access")
	}
	clearFail()
	if _, err := decide(service, request.ID, true, "admin", ""); err != nil {
		t.Fatal(err)
	}
	installFail()
	if revoked, err := revokeGrant(service, member, capability); revoked || err == nil || !service.grantedTo(member, capability) {
		t.Fatal("failed revocation did not preserve the saved grant")
	}
	clearFail()
	if revoked, err := revokeGrant(service, member, capability); !revoked || err != nil {
		t.Fatalf("retrying revocation: revoked=%v err=%v", revoked, err)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	if err := service.UseStore(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	if service.grantedTo(member, capability) {
		t.Fatal("revoked grant returned after reloading the state")
	}
}

func TestStableKeyIDCredentialPlanesAndExistingKeys(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	const existingPlain = "legacy-existing-key-marker"
	const existingID = "pre-upgrade-key-01"
	const staticKey = "pk-static-laptop-TEST_ONLY_MARKER"

	// 预植升级前合法存储密钥（直接写入 SQLite），验证首次调用沿用既有稳定编号。
	seedStore, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := seedStore.DB().Exec(`
		INSERT INTO principals (id, name, groups_json, source, provisioned, created_at, updated_at)
		VALUES ('alice', 'Alice', '["admins"]', 'config', 0, ?, ?)
	`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := seedStore.DB().Exec(`
		INSERT INTO api_keys (id, user_id, name, prefix, key_hash, crc32_valid, principal_kind, created_at)
		VALUES (?, 'alice', 'existing-cli', 'legacy…', ?, 0, 'human', ?)
	`, existingID, hashKey(existingPlain), now); err != nil {
		t.Fatal(err)
	}
	if err := seedStore.Close(); err != nil {
		t.Fatal(err)
	}

	cfg := &config.Config{
		Users: map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
		},
		Keys: []config.Key{{Key: staticKey, User: "alice", Name: "laptop"}},
	}
	svc := New(cfg)
	if err := svc.UseStore(statePath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	// 1. existing_keys：升级前密钥直接沿用原编号，无需重签。
	pExisting, err := svc.Authenticate(existingPlain)
	if err != nil || pExisting.KeyID != existingID || pExisting.KeyName != "existing-cli" || pExisting.KeyPrefix != "legacy…" {
		t.Fatalf("升级前密钥未沿用原编号: p=%+v err=%v", pExisting, err)
	}

	// 2. same_name：同一成员两把同名个人 key 对应各自稳定编号与前缀。
	plain1, meta1, err := svc.CreateKey("alice", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	plain2, meta2, err := svc.CreateKey("alice", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if meta1.ID == "" || meta2.ID == "" || meta1.ID == meta2.ID {
		t.Fatalf("同名个人 key 必须拥有不同稳定编号: %+v vs %+v", meta1, meta2)
	}
	p1, err := svc.Authenticate(plain1)
	if err != nil || p1.KeyID != meta1.ID || p1.KeyName != "laptop" || p1.KeyPrefix != meta1.Prefix {
		t.Fatalf("第一把同名 key 鉴权结果异常: %+v err=%v", p1, err)
	}
	p2, err := svc.Authenticate(plain2)
	if err != nil || p2.KeyID != meta2.ID || p2.KeyName != "laptop" || p2.KeyPrefix != meta2.Prefix {
		t.Fatalf("第二把同名 key 鉴权结果异常: %+v err=%v", p2, err)
	}

	// 3. credential_planes：门户会话、同名个人 key、服务账号 key、静态配置 key 互不串户。
	portalPlain, portalMeta, err := svc.CreateKey("alice", "portal")
	if err != nil {
		t.Fatal(err)
	}
	pPortalKey, err := svc.Authenticate(portalPlain)
	if err != nil || pPortalKey.KeyID != portalMeta.ID || pPortalKey.KeyName != "portal" {
		t.Fatalf("名为 portal 的个人 key 鉴权异常: %+v err=%v", pPortalKey, err)
	}
	pPortalSession, err := svc.PrincipalFor("alice")
	if err != nil || pPortalSession.KeyName != "portal" || pPortalSession.KeyID != "" || pPortalSession.KeyPrefix != "" {
		t.Fatalf("门户会话必须不带个人 key 编号: %+v err=%v", pPortalSession, err)
	}

	pStatic, err := svc.Authenticate(staticKey)
	if err != nil || !strings.HasPrefix(pStatic.KeyID, "cfg_") || len(pStatic.KeyID) != 20 || pStatic.KeyName != "laptop" || pStatic.KeyPrefix == "" {
		t.Fatalf("静态 key 编号或前缀不符合约束: %+v err=%v", pStatic, err)
	}
	if pStatic.KeyID == meta1.ID || pStatic.KeyID == meta2.ID {
		t.Fatalf("静态 key 编号与同名个人 key 发生碰撞: %s", pStatic.KeyID)
	}
	for _, ch := range strings.TrimPrefix(pStatic.KeyID, "cfg_") {
		if !strings.ContainsRune(configuredKeyIDAlphabet, ch) {
			t.Fatalf("静态 key 编号包含非法字符 %q: %s", ch, pStatic.KeyID)
		}
	}
	if strings.Contains(pStatic.KeyID, "TEST_ONLY_MARKER") || strings.Contains(pStatic.KeyID, hashKey(staticKey)) {
		t.Fatalf("静态 key 编号泄露明文或哈希: %s", pStatic.KeyID)
	}

	// 服务账号同名 key 同样携带各自稳定编号与前缀。
	var zeroRev uint64
	sa, err := svc.SaveServiceAccount(context.Background(), "", ServiceAccountChange{
		Revision: &zeroRev, Name: "ci-bot", Owner: "alice", Groups: []string{"eng"},
	}, AuditEvent{Actor: "alice", AuthMethod: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	rev1, sk1, svcPlain1, err := svc.IssueServiceKey(context.Background(), sa.ID, ServiceAccountChange{Revision: &sa.Revision, Name: "runner"}, AuditEvent{Actor: "alice", AuthMethod: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	_, sk2, svcPlain2, err := svc.IssueServiceKey(context.Background(), sa.ID, ServiceAccountChange{Revision: &rev1, Name: "runner"}, AuditEvent{Actor: "alice", AuthMethod: "oidc"})
	if err != nil {
		t.Fatal(err)
	}
	ps1, err := svc.Authenticate(svcPlain1)
	if err != nil || ps1.Kind != PrincipalKindService || ps1.KeyID != sk1.ID || ps1.KeyPrefix != sk1.Prefix {
		t.Fatalf("服务账号 key1 鉴权异常: %+v err=%v", ps1, err)
	}
	ps2, err := svc.Authenticate(svcPlain2)
	if err != nil || ps2.Kind != PrincipalKindService || ps2.KeyID != sk2.ID || ps2.KeyPrefix != sk2.Prefix || ps2.KeyID == ps1.KeyID {
		t.Fatalf("服务账号 key2 鉴权异常: %+v err=%v", ps2, err)
	}

	// 4. revoke_reissue：吊销后同名重签产生新编号，重启后结论一致。
	if ok, err := svc.RevokeKey("alice", meta1.ID); !ok || err != nil {
		t.Fatalf("吊销旧 key 失败: ok=%v err=%v", ok, err)
	}
	plain3, meta3, err := svc.CreateKey("alice", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	if meta3.ID == meta1.ID {
		t.Fatalf("吊销后同名重签不能复用旧编号: %s", meta3.ID)
	}
	if err := svc.Close(); err != nil {
		t.Fatal(err)
	}

	reopened := New(cfg)
	if err := reopened.UseStore(statePath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if _, err := reopened.Authenticate(plain1); err != ErrUnauthenticated {
		t.Fatalf("重启后已吊销旧 key 必须拒绝，实际: %v", err)
	}
	p3, err := reopened.Authenticate(plain3)
	if err != nil || p3.KeyID != meta3.ID {
		t.Fatalf("重启后重签 key 编号异常: %+v err=%v", p3, err)
	}
	pStaticReload, err := reopened.Authenticate(staticKey)
	if err != nil || pStaticReload.KeyID != pStatic.KeyID {
		t.Fatalf("静态 key 编号重启后未保持稳定: %q vs %q", pStaticReload.KeyID, pStatic.KeyID)
	}
}

func TestClassifyKeyClientAndStorage(t *testing.T) {
	// 1. 验证固定枚举归类顺序与边界。
	cases := []struct {
		ua   string
		want string
	}{
		{"claude-code/1.2.3", "claude-code"},
		{"claude-cli/2.0.1 (anthropic-sdk)", "claude-code"},
		{"Codex-CLI/0.8 (openai)", "codex"},
		{"Cursor/0.46.0", "cursor"},
		{"Anthropic/JS 0.30.0", "anthropic-sdk"},
		{"OpenAI/Python 1.55.0", "openai-sdk"},
		{"curl/8.5.0", "curl"},
		{"", "other"},
		{"   ", "other"},
		{"CustomAgent-SecretToken/v9x-ua-probe", "other"},
	}
	for _, tc := range cases {
		if got := ClassifyKeyClient(tc.ua); got != tc.want {
			t.Fatalf("ClassifyKeyClient(%q) = %q, want %q", tc.ua, got, tc.want)
		}
	}

	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	cfg := &config.Config{
		Users:  map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}},
		Groups: map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}},
	}
	svc := New(cfg)
	if err := svc.UseStore(statePath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	// 核验加性建表不改动 user_version 也不改动 api_keys 表结构。
	if ver, err := svc.SQLiteStore().SchemaVersion(); err != nil || ver != TargetSchemaVersion() {
		t.Fatalf("SchemaVersion = %d err=%v, want %d", ver, err, TargetSchemaVersion())
	}
	var hasLastClientCol bool
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT EXISTS(SELECT 1 FROM pragma_table_info('api_keys') WHERE name='last_client')`).Scan(&hasLastClientCol); err != nil {
		t.Fatal(err)
	}
	if hasLastClientCol {
		t.Fatal("api_keys 表不应新增 last_client 列，应使用加性独立表 api_key_clients")
	}

	plain, meta, err := svc.CreateKey("alice", "workstation")
	if err != nil {
		t.Fatal(err)
	}

	// 未曾使用的 key：api_key_clients 无行，last_client 为空且 JSON 省略，hash 永不序列化。
	var clientRows int
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM api_key_clients WHERE key_id = ?`, meta.ID).Scan(&clientRows); err != nil {
		t.Fatal(err)
	}
	if clientRows != 0 {
		t.Fatalf("未使用密钥不应存在 api_key_clients 记录，实际=%d", clientRows)
	}
	listed := svc.ListKeys("alice")
	if len(listed) != 1 || listed[0].LastClient != "" || listed[0].Hash != "" {
		t.Fatalf("未使用密钥 ListKeys 异常: %+v", listed)
	}
	rawList, _ := json.Marshal(listed)
	if strings.Contains(string(rawList), `"hash"`) || strings.Contains(string(rawList), `"last_client"`) {
		t.Fatalf("未使用密钥 JSON 不应包含 hash 或 last_client: %s", rawList)
	}

	// 带不同 User-Agent 走 AuthenticateRequest，验证 last_client 随 last_used_at 同步更新。
	authWithUA := func(ua string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+plain)
		if ua != "" {
			req.Header.Set("User-Agent", ua)
		}
		if _, err := svc.AuthenticateRequest(req); err != nil {
			t.Fatalf("AuthenticateRequest(%q) failed: %v", ua, err)
		}
	}

	authWithUA("claude-code/1.4.0")
	if keys := svc.ListKeys("alice"); len(keys) != 1 || keys[0].LastClient != "claude-code" {
		t.Fatalf("ListKeys 未记录 claude-code: %+v", keys)
	}

	// 内部复核调用 Authenticate(plain) 不应把已记录的 last_client 覆盖成 other。
	if _, err := svc.Authenticate(plain); err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	if keys := svc.ListKeys("alice"); len(keys) != 1 || keys[0].LastClient != "claude-code" {
		t.Fatalf("无请求复核覆盖了 last_client: %+v", keys)
	}

	// 未知 User-Agent 归类为 other，且原始字符串不得落盘（SQLite/WAL/state.json 均不可见）。
	const markerUA = "CustomAgent-SecretToken/v9x-ua-probe"
	authWithUA(markerUA)
	if keys := svc.ListKeys("alice"); len(keys) != 1 || keys[0].LastClient != "other" {
		t.Fatalf("未知 UA 未归类为 other: %+v", keys)
	}
	adminKeys, err := svc.ListMemberKeysForAdmin(context.Background(), "alice")
	if err != nil || len(adminKeys) != 1 || adminKeys[0].LastClient != "other" || adminKeys[0].LastUsedAt == nil {
		t.Fatalf("ListMemberKeysForAdmin 异常: %+v err=%v", adminKeys, err)
	}
	adminJSON, _ := json.Marshal(adminKeys)
	for _, needle := range []string{"CustomAgent", "SecretToken", "v9x-ua-probe", plain, meta.Hash} {
		if strings.Contains(string(adminJSON), needle) {
			t.Fatalf("管理员响应泄露敏感或原始 UA 内容 %q: %s", needle, adminJSON)
		}
	}
	// 强制刷写并 checkpoint 后扫描整个 SQLite 文件和 state.json，确保原始 User-Agent 零落盘。
	if err := svc.FlushKeyUse(context.Background()); err != nil {
		t.Fatalf("FlushKeyUse: %v", err)
	}
	_, _ = svc.SQLiteStore().DB().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	for _, file := range []string{filepath.Join(dir, "tollarch.db"), filepath.Join(dir, "tollarch.db-wal"), statePath} {
		data, readErr := os.ReadFile(file)
		if readErr != nil {
			continue
		}
		for _, needle := range []string{"CustomAgent", "SecretToken", "v9x-ua-probe"} {
			if strings.Contains(string(data), needle) {
				t.Fatalf("持久化文件 %s 包含原始 User-Agent 片段 %q", filepath.Base(file), needle)
			}
		}
	}
}

func TestAdminMemberKeysAndSessionVersionLifecycle(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := &config.Config{
		Users: map[string]config.User{
			"alice": {Name: "Alice", Groups: []string{"admins"}},
			"bob":   {Name: "Bob", Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
		},
	}
	svc := New(cfg)
	if err := svc.UseStore(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	// 未知用户操作均返回 ErrNotFound 且不写审计。
	if _, err := svc.ListMemberKeysForAdmin(ctx, "ghost"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知用户 ListMemberKeysForAdmin = %v, want ErrNotFound", err)
	}
	if err := svc.RevokeMemberKeyForAdmin(ctx, "ghost", "any", AuditEvent{Actor: "alice"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知用户 RevokeMemberKeyForAdmin = %v, want ErrNotFound", err)
	}
	if err := svc.SignOutUser(ctx, "ghost", AuditEvent{Actor: "alice"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未知用户 SignOutUser = %v, want ErrNotFound", err)
	}
	if events, err := svc.QueryAuditEvents(ctx, AuditQuery{}); err != nil || len(events) != 0 {
		t.Fatalf("失败操作不应写入审计: len=%d err=%v", len(events), err)
	}

	// 为 alice 创建个人 key 与归属其名下的服务账号 key，为 bob 创建两把个人 key。
	alicePlain, aliceMeta, err := svc.CreateKey("alice", "alice-mac")
	if err != nil {
		t.Fatal(err)
	}
	bobPlain1, bobMeta1, err := svc.CreateKey("bob", "bob-1")
	if err != nil {
		t.Fatal(err)
	}
	bobPlain2, bobMeta2, err := svc.CreateKey("bob", "bob-2")
	if err != nil {
		t.Fatal(err)
	}
	rev0 := uint64(0)
	sa, err := svc.SaveServiceAccount(ctx, "", ServiceAccountChange{
		Revision: &rev0, Name: "CI Bot", Owner: "alice", Groups: []string{"eng"},
	}, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-sa-create"})
	if err != nil {
		t.Fatal(err)
	}
	saRev := sa.Revision
	_, saKey, saPlain, err := svc.IssueServiceKey(ctx, sa.ID, ServiceAccountChange{
		Revision: &saRev, Name: "runner-key",
	}, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-sa-key"})
	if err != nil {
		t.Fatal(err)
	}
	// 用 codex 调一次服务账号 key。
	saReq := httptest.NewRequest("GET", "/v1/models", nil)
	saReq.Header.Set("Authorization", "Bearer "+saPlain)
	saReq.Header.Set("User-Agent", "codex-cli/0.9")
	if _, err := svc.AuthenticateRequest(saReq); err != nil {
		t.Fatal(err)
	}

	// alice 列表应含个人 key（service_account=false）及归属其名下的服务账号 key（service_account=true），不含 bob 的 key。
	aliceKeys, err := svc.ListMemberKeysForAdmin(ctx, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(aliceKeys) != 2 {
		t.Fatalf("alice 应有 2 把有效 key，实际: %+v", aliceKeys)
	}
	byID := map[string]AdminMemberKey{}
	for _, item := range aliceKeys {
		byID[item.ID] = item
	}
	if k, ok := byID[aliceMeta.ID]; !ok || k.ServiceAccount || k.LastClient != "" {
		t.Fatalf("alice 个人 key 投影异常: %+v", k)
	}
	if k, ok := byID[saKey.ID]; !ok || !k.ServiceAccount || k.LastClient != "codex" {
		t.Fatalf("alice 服务账号 key 投影异常: %+v", k)
	}

	// 跨用户吊销必须返回 ErrNotFound。
	if err := svc.RevokeMemberKeyForAdmin(ctx, "bob", aliceMeta.ID, AuditEvent{Actor: "alice", RequestID: "req-cross"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("跨用户吊销应返回 ErrNotFound，实际=%v", err)
	}

	// 吊销 bob 的第一把 key：立即失效，第二把不受影响，且恰好 1 条 person.key.revoke 审计。
	if err := svc.RevokeMemberKeyForAdmin(ctx, "bob", bobMeta1.ID, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-revoke-bob1"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(bobPlain1); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("已吊销 key 应立即失效，实际 err=%v", err)
	}
	if _, err := svc.Authenticate(bobPlain2); err != nil {
		t.Fatalf("同成员其余 key 不应受影响，实际 err=%v", err)
	}
	// 重复吊销返回 ErrNotFound。
	if err := svc.RevokeMemberKeyForAdmin(ctx, "bob", bobMeta1.ID, AuditEvent{Actor: "alice", RequestID: "req-revoke-dup"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("重复吊销应返回 ErrNotFound，实际=%v", err)
	}

	// 吊销 alice 名下服务账号 key：立即失效，alice 个人 key 不受影响。
	if err := svc.RevokeMemberKeyForAdmin(ctx, "alice", saKey.ID, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-revoke-sa"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(saPlain); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("已吊销服务账号 key 应立即失效，实际 err=%v", err)
	}
	if _, err := svc.Authenticate(alicePlain); err != nil {
		t.Fatalf("alice 个人 key 不应受影响: %v", err)
	}
	revokeAudits, err := svc.QueryAuditEvents(ctx, AuditQuery{Action: "person.key.revoke"})
	if err != nil || len(revokeAudits) != 2 {
		t.Fatalf("person.key.revoke 审计数量应为 2，实际=%d err=%v", len(revokeAudits), err)
	}

	// SignOutUser 推进 session_version、联动吊销未使用 connect_code 且写 1 条审计，不影响 API key。
	connectCode, _, err := svc.IssueConnectCode(ctx, "bob", "req-cc-issue")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ConnectCodePrincipal(ctx, connectCode); err != nil {
		t.Fatalf("SignOutUser 前 connect_code 应有效: %v", err)
	}
	v0, err := svc.SQLiteStore().SessionVersion(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.SignOutUser(ctx, "bob", AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-signout-bob"}); err != nil {
		t.Fatal(err)
	}
	v1, err := svc.SQLiteStore().SessionVersion(ctx, "bob")
	if err != nil || v1 == "" || v1 == v0 {
		t.Fatalf("SignOutUser 未推进会话版本号: before=%q after=%q err=%v", v0, v1, err)
	}
	if _, err := svc.ConnectCodePrincipal(ctx, connectCode); !errors.Is(err, ErrConnectCodeInvalid) {
		t.Fatalf("SignOutUser 应联动吊销未使用 connect_code，实际 err=%v", err)
	}
	if _, err := svc.Authenticate(bobPlain2); err != nil {
		t.Fatalf("SignOutUser 不应影响 API key: %v", err)
	}
	signOutAudits, err := svc.QueryAuditEvents(ctx, AuditQuery{Action: "person.session.sign_out"})
	if err != nil || len(signOutAudits) != 1 || signOutAudits[0].TargetID != "bob" {
		t.Fatalf("person.session.sign_out 审计异常: %+v err=%v", signOutAudits, err)
	}

	// RotateSessionVersion 推进版本并返回新版本，写 1 条 session.sign_out_others 审计。
	v2, err := svc.RotateSessionVersion(ctx, "bob", "", v1, AuditEvent{Actor: "bob", AuthMethod: "oidc_session", RequestID: "req-rotate-bob"})
	if err != nil || v2 == "" || v2 == v1 {
		t.Fatalf("RotateSessionVersion 异常: v1=%q v2=%q err=%v", v1, v2, err)
	}
	v2Read, err := svc.SQLiteStore().SessionVersion(ctx, "bob")
	if err != nil || v2Read != v2 {
		t.Fatalf("读取新版本号不一致: got=%q want=%q err=%v", v2Read, v2, err)
	}
	rotateAudits, err := svc.QueryAuditEvents(ctx, AuditQuery{Action: "session.sign_out_others"})
	if err != nil || len(rotateAudits) != 1 || rotateAudits[0].TargetID != "bob" {
		t.Fatalf("session.sign_out_others 审计异常: %+v err=%v", rotateAudits, err)
	}
	_ = bobMeta2
}

func TestRevokeMemberKeyForAdminRollbackKeepsStateAndDBConsistent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	cfg := &config.Config{
		Users:  map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}, "bob": {Name: "Bob", Groups: []string{"eng"}}},
		Groups: map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}, "eng": {Allow: []string{"model:*"}}},
	}
	svc := New(cfg)
	if err := svc.UseStore(statePath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	plain, meta, err := svc.CreateKey("bob", "bob-rollback")
	if err != nil {
		t.Fatal(err)
	}

	// 审计写入失败时，SQLite 事务与内存状态原子回滚。
	if _, err := svc.SQLiteStore().DB().Exec(`
		CREATE TRIGGER fail_audit_insert_test
		BEFORE INSERT ON audit_events
		BEGIN
			SELECT RAISE(ABORT, 'simulated audit failure');
		END;
	`); err != nil {
		t.Fatal(err)
	}
	if err := svc.RevokeMemberKeyForAdmin(ctx, "bob", meta.ID, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-audit-fail"}); err == nil {
		t.Fatal("审计写入失败时 RevokeMemberKeyForAdmin 必须返回错误")
	}
	if _, err := svc.Authenticate(plain); err != nil {
		t.Fatalf("审计失败回滚后 key 应仍有效: %v", err)
	}
	if audits, err := svc.QueryAuditEvents(ctx, AuditQuery{Action: "person.key.revoke"}); err != nil || len(audits) != 0 {
		t.Fatalf("回滚后不应残留审计记录: %+v err=%v", audits, err)
	}
	if _, err := svc.SQLiteStore().DB().Exec(`DROP TRIGGER fail_audit_insert_test`); err != nil {
		t.Fatal(err)
	}

	// 恢复正常路径后吊销成功，内存与 SQLite 一致。
	if err := svc.RevokeMemberKeyForAdmin(ctx, "bob", meta.ID, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-ok"}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(plain); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("吊销成功后 key 应立即失效: %v", err)
	}
	var revokedNull bool
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT revoked_at IS NULL FROM api_keys WHERE id = ?`, meta.ID).Scan(&revokedNull); err != nil || revokedNull {
		t.Fatalf("吊销成功后 SQLite api_keys.revoked_at 应已写入: null=%v err=%v", revokedNull, err)
	}
}

func TestDisabledPrincipalAuthDoesNotRecordLastUsedOrLastClient(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	cfg := &config.Config{
		Users:  map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}, "bob": {Name: "Bob", Groups: []string{"eng"}}},
		Groups: map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}, "eng": {Allow: []string{"model:*"}}},
	}
	svc := New(cfg)
	if err := svc.UseStore(filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	// 1. 已停用服务账号：未使用过的 key 401 后保持空；用过的 key 401 后不刷新 last_used_at 与 last_client。
	rev0 := uint64(0)
	sa, err := svc.SaveServiceAccount(ctx, "", ServiceAccountChange{
		Revision: &rev0, Name: "Disabled SA", Owner: "alice", Groups: []string{"eng"},
	}, AuditEvent{Actor: "alice", AuthMethod: "oidc_session", RequestID: "req-sa-1"})
	if err != nil {
		t.Fatal(err)
	}
	saRev := sa.Revision
	saRev, saUsedMeta, saUsedPlain, err := svc.IssueServiceKey(ctx, sa.ID, ServiceAccountChange{Revision: &saRev, Name: "used"}, AuditEvent{Actor: "alice", RequestID: "req-sa-k1"})
	if err != nil {
		t.Fatal(err)
	}
	saRev, saFreshMeta, saFreshPlain, err := svc.IssueServiceKey(ctx, sa.ID, ServiceAccountChange{Revision: &saRev, Name: "fresh"}, AuditEvent{Actor: "alice", RequestID: "req-sa-k2"})
	if err != nil {
		t.Fatal(err)
	}

	reqUsed := httptest.NewRequest("GET", "/v1/models", nil)
	reqUsed.Header.Set("Authorization", "Bearer "+saUsedPlain)
	reqUsed.Header.Set("User-Agent", "curl/8.5.0")
	if _, err := svc.AuthenticateRequest(reqUsed); err != nil {
		t.Fatal(err)
	}
	if err := svc.FlushKeyUse(ctx); err != nil {
		t.Fatalf("FlushKeyUse before disable: %v", err)
	}
	var beforeUsedAt sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT last_used_at FROM api_keys WHERE id = ?`, saUsedMeta.ID).Scan(&beforeUsedAt); err != nil || !beforeUsedAt.Valid {
		t.Fatalf("读取停用前 last_used_at 失败: %v %+v", err, beforeUsedAt)
	}

	// 停用服务账号。
	if _, err := svc.SetServiceAccountDisabled(ctx, sa.ID, &saRev, true, AuditEvent{Actor: "alice", RequestID: "req-sa-dis"}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)

	for _, tc := range []struct {
		plain string
		ua    string
	}{
		{saUsedPlain, "claude-code/2.0"},
		{saFreshPlain, "codex-cli/1.0"},
	} {
		req := httptest.NewRequest("GET", "/v1/models", nil)
		req.Header.Set("Authorization", "Bearer "+tc.plain)
		req.Header.Set("User-Agent", tc.ua)
		if _, err := svc.AuthenticateRequest(req); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("停用服务账号 key 应返回 ErrUnauthenticated，实际=%v", err)
		}
	}

	if err := svc.FlushKeyUse(ctx); err != nil {
		t.Fatalf("FlushKeyUse after disabled SA: %v", err)
	}
	var afterUsedAt, afterUsedClient sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT k.last_used_at, c.last_client FROM api_keys k LEFT JOIN api_key_clients c ON c.key_id = k.id WHERE k.id = ?`, saUsedMeta.ID).Scan(&afterUsedAt, &afterUsedClient); err != nil {
		t.Fatal(err)
	}
	if afterUsedAt.String != beforeUsedAt.String || afterUsedClient.String != "curl" {
		t.Fatalf("停用服务账号 401 不得改写 last_used_at/last_client: before=%q after=%q client=%q", beforeUsedAt.String, afterUsedAt.String, afterUsedClient.String)
	}
	var freshUsedAt, freshClient sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT k.last_used_at, c.last_client FROM api_keys k LEFT JOIN api_key_clients c ON c.key_id = k.id WHERE k.id = ?`, saFreshMeta.ID).Scan(&freshUsedAt, &freshClient); err != nil {
		t.Fatal(err)
	}
	if freshUsedAt.Valid || freshClient.Valid {
		t.Fatalf("停用服务账号未用过 key 401 后不应写入记录: last_used_at=%+v last_client=%+v", freshUsedAt, freshClient)
	}

	// 2. 已停用成员的未吊销个人 key：401 同样不得写入 last_used_at 与 last_client。
	bobPlain, bobMeta, err := svc.CreateKey("bob", "bob-disabled-key")
	if err != nil {
		t.Fatal(err)
	}
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	if _, err := svc.SQLiteStore().DB().Exec(`
		INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, disabled_at, created_at, updated_at)
		VALUES ('bob', 'Bob', '', '["eng"]', 'config', 0, 'human', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET disabled_at = excluded.disabled_at
	`, nowStr, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	bobReq := httptest.NewRequest("GET", "/v1/models", nil)
	bobReq.Header.Set("Authorization", "Bearer "+bobPlain)
	bobReq.Header.Set("User-Agent", "cursor/0.45")
	if _, err := svc.AuthenticateRequest(bobReq); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("已停用成员 key 应返回 ErrUnauthenticated，实际=%v", err)
	}
	if err := svc.FlushKeyUse(ctx); err != nil {
		t.Fatalf("FlushKeyUse after disabled member: %v", err)
	}
	var bobUsedAt, bobClient sql.NullString
	if err := svc.SQLiteStore().DB().QueryRow(`SELECT k.last_used_at, c.last_client FROM api_keys k LEFT JOIN api_key_clients c ON c.key_id = k.id WHERE k.id = ?`, bobMeta.ID).Scan(&bobUsedAt, &bobClient); err != nil {
		t.Fatal(err)
	}
	if bobUsedAt.Valid || bobClient.Valid {
		t.Fatalf("已停用成员 401 不应写入 last_used_at/last_client: last_used_at=%+v last_client=%+v", bobUsedAt, bobClient)
	}
}
