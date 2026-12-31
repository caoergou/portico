package access

import (
	"context"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

func TestFinOpsGroupSharedPoolsAndBatchMembership(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	cfg := &config.Config{
		Users: map[string]config.User{
			"alice": {Name: "Alice", Email: "alice@example.com", Groups: []string{"eng"}},
		},
		Groups: map[string]config.Group{
			"eng":      {Allow: []string{"model:*"}},
			"research": {Allow: []string{"model:*"}},
		},
	}
	svc := New(cfg)
	if err := svc.UseStore(filepath.Join(dir, "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	// Forward migrations advance SchemaVersion to the latest data version.
	if ver, err := svc.SQLiteStore().SchemaVersion(); err != nil || ver != TargetSchemaVersion() {
		t.Fatalf("SchemaVersion = (%d, %v), want (%d, nil)", ver, err, TargetSchemaVersion())
	}

	ctx := context.Background()
	poolCfg := GroupSharedPool{
		GroupID:                 "eng",
		Name:                    "Engineering",
		SharedPoolEnabled:       true,
		SharedPoolDailyMicros:   50_000_000,
		SharedPoolWeeklyMicros:  200_000_000,
		SharedPoolMonthlyMicros: 500_000_000,
	}
	if err := svc.UpsertGroupSharedPool(ctx, poolCfg); err != nil {
		t.Fatalf("UpsertGroupSharedPool: %v", err)
	}

	gotPool, err := svc.GetGroupSharedPool(ctx, "eng")
	if err != nil {
		t.Fatalf("GetGroupSharedPool: %v", err)
	}
	if !gotPool.SharedPoolEnabled ||
		gotPool.SharedPoolDailyMicros != 50_000_000 ||
		gotPool.SharedPoolWeeklyMicros != 200_000_000 ||
		gotPool.SharedPoolMonthlyMicros != 500_000_000 {
		t.Fatalf("unexpected group shared pool: %+v", gotPool)
	}

	// Verify underlying columns exist directly on groups table.
	var enabled int
	var daily, weekly, monthly int64
	if err := svc.SQLiteStore().DB().QueryRowContext(ctx, `
		SELECT shared_pool_enabled, shared_pool_daily_micros, shared_pool_weekly_micros, shared_pool_monthly_micros
		FROM groups WHERE id = 'eng'
	`).Scan(&enabled, &daily, &weekly, &monthly); err != nil {
		t.Fatalf("query groups columns: %v", err)
	}
	if enabled != 1 || daily != 50_000_000 || weekly != 200_000_000 || monthly != 500_000_000 {
		t.Fatalf("raw columns mismatch: %d %d %d %d", enabled, daily, weekly, monthly)
	}

	// Provision bob and carol, then batch-update group members for "research".
	if _, err := svc.EnsureUser("bob", "Bob", "bob@example.com", []string{"eng"}); err != nil {
		t.Fatalf("EnsureUser bob: %v", err)
	}
	if _, err := svc.EnsureUser("carol", "Carol", "carol@example.com", []string{"research"}); err != nil {
		t.Fatalf("EnsureUser carol: %v", err)
	}

	// Batch set research -> [alice, bob, dave] (carol should be removed from research; dave provisioned).
	if err := svc.SetGroupMembersBatch(ctx, "research", []string{"bob", "alice", "bob", "dave"}); err != nil {
		t.Fatalf("SetGroupMembersBatch: %v", err)
	}

	for _, check := range []struct {
		user       string
		wantInResp bool
	}{
		{"alice", true},
		{"bob", true},
		{"dave", true},
		{"carol", false},
	} {
		p, err := svc.keyPrincipal(check.user, "")
		if err != nil {
			t.Fatalf("user %s: %v", check.user, err)
		}
		if slices.Contains(p.Groups, "research") != check.wantInResp {
			t.Fatalf("user %s groups=%v, want research=%v", check.user, p.Groups, check.wantInResp)
		}
	}

	// Primary billing group ID round-trip on users (principals).
	if err := svc.SetPrimaryBillingGroup(ctx, "bob", "research"); err != nil {
		t.Fatalf("SetPrimaryBillingGroup: %v", err)
	}
	pbg, err := svc.GetPrimaryBillingGroup(ctx, "bob")
	if err != nil || pbg != "research" {
		t.Fatalf("GetPrimaryBillingGroup(bob) = (%q, %v), want (research, nil)", pbg, err)
	}
}

func TestSavePrimaryBillingDoesNotReacquireServiceLock(t *testing.T) {
	t.Parallel()

	svc := New(&config.Config{Users: map[string]config.User{"bob": {Name: "Bob"}}})
	if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.UpsertGroupSharedPool(t.Context(), GroupSharedPool{GroupID: "research"}); err != nil {
		t.Fatal(err)
	}
	writer := svc.SQLiteStore().DB()
	conn, err := writer.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	done := make(chan struct{})
	defer func() {
		cancel()
		_ = conn.Close()
		<-done
	}()
	waitCount := writer.Stats().WaitCount
	var saved BillingGroup
	var saveErr error
	go func() {
		defer close(done)
		saved, saveErr = svc.SavePrimaryBilling(ctx, "bob", BillingGroup{GroupID: "research"}, AuditEvent{Actor: "admin"})
	}()

	// Waiting for the only writer proves SavePrimaryBilling has fetched the
	// store. Hold the sign-in lock before letting it enter the transaction.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for writer.Stats().WaitCount == waitCount {
		select {
		case <-ticker.C:
		case <-done:
			t.Fatalf("SavePrimaryBilling returned before waiting for the writer: %v", saveErr)
		case <-ctx.Done():
			t.Fatal("SavePrimaryBilling did not reach the write transaction")
		}
	}
	svc.mu.Lock()
	defer svc.mu.Unlock()
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case <-done:
		if saveErr != nil || saved.GroupID != "research" || saved.Revision == "" {
			t.Fatalf("SavePrimaryBilling = (%+v, %v), want a saved assignment to research", saved, saveErr)
		}
	case <-ctx.Done():
		t.Fatal("SavePrimaryBilling blocked on Service.mu inside the write transaction")
	}
}

// Two configured callers whose IDs differ only in a trailing space keep
// separate billing assignments.
func TestPrimaryBillingKeepsUserIDExact(t *testing.T) {
	t.Parallel()

	svc := New(&config.Config{Users: map[string]config.User{"bob": {Name: "Bob"}, "bob ": {Name: "Other Bob"}}})
	if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	ctx := t.Context()
	for _, group := range []string{"eng", "data"} {
		if err := svc.UpsertGroupSharedPool(ctx, GroupSharedPool{GroupID: group}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.SavePrimaryBilling(ctx, "bob", BillingGroup{GroupID: "eng"}, AuditEvent{Actor: "admin"}); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.GetPrimaryBillingGroup(ctx, "bob "); err != nil || got != "" {
		t.Fatalf(`GetPrimaryBillingGroup("bob ") = (%q, %v), want no assignment`, got, err)
	}
	if _, err := svc.SavePrimaryBilling(ctx, "bob ", BillingGroup{GroupID: "data"}, AuditEvent{Actor: "admin"}); err != nil {
		t.Fatalf(`assign "bob ": %v`, err)
	}
	for user, want := range map[string]string{"bob": "eng", "bob ": "data"} {
		if got, err := svc.GetPrimaryBillingGroup(ctx, user); err != nil || got != want {
			t.Errorf("GetPrimaryBillingGroup(%q) = (%q, %v), want %q", user, got, err, want)
		}
	}
	if _, err := svc.PrimaryBilling(ctx, " bob"); !errors.Is(err, ErrNotFound) {
		t.Errorf(`PrimaryBilling(" bob") = %v, want ErrNotFound`, err)
	}
}

func TestScopedAPIKeyColumnsValidationAndAuthEnforcement(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	future := now.Add(2 * time.Hour)
	past := now.Add(-1 * time.Minute)

	// Pure validation helpers on StoredKey.
	unrestricted := StoredKey{ID: "k_open"}
	if unrestricted.IsExpired(now) {
		t.Fatal("unrestricted key reported expired")
	}
	if !unrestricted.AllowsModel("tollarch/coding") || !unrestricted.AllowsModel("anthropic/claude-sonnet-4-5") {
		t.Fatal("unrestricted key rejected model")
	}
	if !unrestricted.AllowsIP("203.0.113.42") || !unrestricted.AllowsIP("2001:db8::1") {
		t.Fatal("unrestricted key rejected IP")
	}

	scoped := StoredKey{
		ID:              "k_scoped",
		ExpiresAt:       &future,
		AllowedModels:   []string{"tollarch/coding", "claude-*"},
		IPAllowlistCIDR: "10.20.0.0/16, 203.0.113.9, 2001:db8:abcd::/48",
	}
	if scoped.IsExpired(now) {
		t.Fatal("future-expiring key reported expired")
	}
	if !scoped.IsExpired(future) {
		t.Fatal("key at exact expiry timestamp must be expired")
	}
	expiredKey := scoped
	expiredKey.ExpiresAt = &past
	if !expiredKey.IsExpired(now) {
		t.Fatal("past-expiring key did not report expired")
	}

	if !scoped.AllowsModel("tollarch/coding") || !scoped.AllowsModel("model:claude-sonnet-4-5") {
		t.Fatal("scoped key rejected allowed model")
	}
	if scoped.AllowsModel("openai/gpt-5") || scoped.AllowsModel("") {
		t.Fatal("scoped key allowed unauthorized model")
	}

	if !scoped.AllowsIP("10.20.3.4:54321") || !scoped.AllowsIP("203.0.113.9") || !scoped.AllowsIP("[2001:db8:abcd::7]:8443") {
		t.Fatal("scoped key rejected allowed IP")
	}
	if scoped.AllowsIP("10.21.0.1") || scoped.AllowsIP("invalid-ip") || scoped.AllowsIP("") {
		t.Fatal("scoped key allowed unauthorized or malformed IP")
	}

	// Persistence + live AuthenticateRequest check.
	dir := t.TempDir()
	cfg := &config.Config{
		Users:  map[string]config.User{"alice": {Name: "Alice", Groups: []string{"eng"}}},
		Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	}
	svc := New(cfg)
	if err := svc.UseStore(filepath.Join(dir, "tollarch.db")); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	ctx := context.Background()
	subBudget := int64(25_000_000)
	exp := time.Now().UTC().Add(time.Hour)
	plain, created, err := svc.CreateScopedKey(ctx, "alice", "ci-runner", ScopedKeyOptions{
		ExpiresAt:       &exp,
		AllowedModels:   []string{"tollarch/coding", "tollarch/fast"},
		SubBudgetMicros: &subBudget,
		IPAllowlistCIDR: "10.88.0.0/16",
	})
	if err != nil {
		t.Fatalf("CreateScopedKey: %v", err)
	}

	// Request from disallowed IP must fail closed.
	badReq := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	badReq.RemoteAddr = "198.51.100.77:41000"
	badReq.Header.Set("Authorization", "Bearer "+plain)
	badReq.Header.Set("User-Agent", "codex-cli/0.9")
	if _, err := svc.AuthenticateRequest(badReq); err == nil {
		t.Fatal("AuthenticateRequest unexpectedly accepted disallowed source IP")
	}

	// Request from allowed CIDR succeeds and records last_used_at, last_used_ip, last_used_ua.
	okReq := httptest.NewRequest("POST", "/v1/chat/completions", nil)
	okReq.RemoteAddr = "10.88.4.19:52100"
	okReq.Header.Set("Authorization", "Bearer "+plain)
	okReq.Header.Set("User-Agent", "codex-cli/0.9")
	if p, err := svc.AuthenticateRequest(okReq); err != nil || p.User != "alice" {
		t.Fatalf("AuthenticateRequest allowed IP = (%+v, %v)", p, err)
	}

	if err := svc.FlushKeyUse(ctx); err != nil {
		t.Fatalf("FlushKeyUse: %v", err)
	}

	var modelsJSON, cidr, usedAt, usedIP, usedUA string
	var gotSubBudget int64
	if err := svc.SQLiteStore().DB().QueryRowContext(ctx, `
		SELECT allowed_models_json, sub_budget_micros, ip_allowlist_cidr, last_used_at, last_used_ip, last_used_ua
		FROM api_keys WHERE id = ?
	`, created.ID).Scan(&modelsJSON, &gotSubBudget, &cidr, &usedAt, &usedIP, &usedUA); err != nil {
		t.Fatalf("query api_keys scoped columns: %v", err)
	}
	if gotSubBudget != subBudget || cidr != "10.88.0.0/16" || usedIP != "10.88.4.19" || usedUA == "" || usedAt == "" {
		t.Fatalf("unexpected persisted scoped key telemetry: models=%s budget=%d cidr=%s ip=%s ua=%s at=%s",
			modelsJSON, gotSubBudget, cidr, usedIP, usedUA, usedAt)
	}
}

func TestPostgresSchemaDDLValidity(t *testing.T) {
	t.Parallel()

	stmts := PostgresSchemaDDL()
	if len(stmts) < 20 {
		t.Fatalf("expected comprehensive PostgresSchemaDDL, got %d statements", len(stmts))
	}
	for i, s := range stmts {
		rebound := db.Rebind(db.DialectPostgres, s)
		if rebound == "" {
			t.Fatalf("empty Postgres DDL at %d", i)
		}
	}
}

func TestMigrationV2LimitCurrencies_PreservesExistingUSDAndStoresNativeCurrency(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")

	// 1. Seed a Schema v1 SQLite database (migrations disabled via empty non-nil slice) with an existing group pool and key limit.
	v1Svc := New(&config.Config{
		Users:  map[string]config.User{"alice": {Name: "Alice", Groups: []string{"eng"}}},
		Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	})
	if err := v1Svc.UseStore(dbPath, UpgradeOptions{ProgramVersion: "v0.1.0", migrations: []sqliteMigration{}}); err != nil {
		t.Fatalf("UseStore v1: %v", err)
	}
	if ver, err := v1Svc.SQLiteStore().SchemaVersion(); err != nil || ver != 1 {
		t.Fatalf("v1 SchemaVersion = (%d, %v), want (1, nil)", ver, err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := v1Svc.SQLiteStore().DB().Exec(`
		INSERT INTO groups (id, name, shared_pool_enabled, shared_pool_daily_micros, shared_pool_weekly_micros, shared_pool_monthly_micros, created_at, updated_at)
		VALUES ('eng', 'Engineering', 1, 10000000, 0, 100000000, ?, ?)
	`, now, now); err != nil {
		t.Fatalf("insert v1 group: %v", err)
	}
	if _, err := v1Svc.SQLiteStore().DB().Exec(`
		INSERT INTO api_keys (id, user_id, name, prefix, key_hash, crc32_valid, scopes_json, principal_kind, created_at, sub_budget_micros)
		VALUES ('k-v1', 'alice', 'legacy-usd-key', 'tla_legacy…', 'hash-legacy-v1', 1, '[]', 'human', ?, 50000000)
	`, now); err != nil {
		t.Fatalf("insert v1 key: %v", err)
	}
	if err := v1Svc.SQLiteStore().MarkProgramStarted("v0.1.0"); err != nil {
		t.Fatalf("MarkProgramStarted v1: %v", err)
	}
	if err := v1Svc.Close(); err != nil {
		t.Fatalf("close v1: %v", err)
	}

	// 2. Upgrade to current Schema v2: creates pre-upgrade v1 backup snapshot and defaults existing limits to USD.
	v2Svc := New(&config.Config{
		Users:  map[string]config.User{"alice": {Name: "Alice", Groups: []string{"eng"}}},
		Groups: map[string]config.Group{"eng": {Allow: []string{"model:*"}}},
	})
	if err := v2Svc.UseStore(dbPath, UpgradeOptions{ProgramVersion: "v0.2.0"}); err != nil {
		t.Fatalf("UseStore v2 upgrade: %v", err)
	}
	t.Cleanup(func() { _ = v2Svc.Close() })

	if ver, err := v2Svc.SQLiteStore().SchemaVersion(); err != nil || ver != TargetSchemaVersion() {
		t.Fatalf("upgraded SchemaVersion = (%d, %v), want (%d, nil)", ver, err, TargetSchemaVersion())
	}
	snap := openUpgradeSnapshot(t, onlyUpgradeBackup(t, dir, "v0.1.0"))
	assertUpgradeVersion(t, snap, 1)

	ctx := context.Background()
	legacyPool, err := v2Svc.GetGroupSharedPool(ctx, "eng")
	if err != nil {
		t.Fatalf("GetGroupSharedPool after v2 upgrade: %v", err)
	}
	if legacyPool.SharedPoolCurrency != "USD" || legacyPool.SharedPoolMonthlyMicros != 100_000_000 {
		t.Fatalf("legacy group pool after v2 upgrade = %+v, want USD 100000000", legacyPool)
	}
	keys := v2Svc.ListKeys("alice")
	if len(keys) != 1 || keys[0].SubBudgetMicros == nil || *keys[0].SubBudgetMicros != 50_000_000 || keys[0].SubBudgetCurrency != "USD" {
		t.Fatalf("legacy key after v2 upgrade = %+v, want USD 50000000", keys)
	}

	// 3. New limits in CNY preserve native currency across GroupSharedPool and ScopedKeyOptions.
	if err := v2Svc.UpsertGroupSharedPool(ctx, GroupSharedPool{
		GroupID:                 "eng",
		Name:                    "Engineering",
		SharedPoolEnabled:       true,
		SharedPoolMonthlyMicros: 300_000_000,
		SharedPoolCurrency:      "CNY",
	}); err != nil {
		t.Fatalf("UpsertGroupSharedPool CNY: %v", err)
	}
	cnyPool, err := v2Svc.GetGroupSharedPool(ctx, "eng")
	if err != nil || cnyPool.SharedPoolCurrency != "CNY" || cnyPool.SharedPoolMonthlyMicros != 300_000_000 {
		t.Fatalf("CNY group pool = %+v, err=%v", cnyPool, err)
	}

	cnyCap := int64(300_000_000)
	plainCNY, createdCNY, err := v2Svc.CreateScopedKey(ctx, "alice", "cny-key", ScopedKeyOptions{
		SubBudgetMicros:   &cnyCap,
		SubBudgetCurrency: "CNY",
	})
	if err != nil {
		t.Fatalf("CreateScopedKey CNY: %v", err)
	}
	if createdCNY.SubBudgetCurrency != "CNY" || createdCNY.SubBudgetMicros == nil || *createdCNY.SubBudgetMicros != 300_000_000 {
		t.Fatalf("created CNY key = %+v", createdCNY)
	}
	authPrincipal, err := v2Svc.Authenticate(plainCNY)
	if err != nil || authPrincipal.KeySubBudgetCurrency != "CNY" || authPrincipal.KeySubBudgetMicros == nil || *authPrincipal.KeySubBudgetMicros != 300_000_000 {
		t.Fatalf("authenticated CNY key principal = %+v, err=%v", authPrincipal, err)
	}
}
