package main

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

func seedMigrationFixtureSQLite(t *testing.T, dir string) string {
	t.Helper()
	store, err := access.OpenSQLiteStore(dir)
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.UpsertGroupSharedPool(ctx, access.GroupSharedPool{
		GroupID:                 "eng",
		Name:                    "Engineering",
		SharedPoolEnabled:       true,
		SharedPoolDailyMicros:   50_000_000,
		SharedPoolWeeklyMicros:  200_000_000,
		SharedPoolMonthlyMicros: 500_000_000,
		SharedPoolCurrency:      "CNY",
	}); err != nil {
		t.Fatalf("UpsertGroupSharedPool: %v", err)
	}

	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	rawDB := store.DB()
	stmts := []struct {
		q    string
		args []any
	}{
		{
			q: `INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, created_at, updated_at, primary_billing_group_id)
				VALUES (?, ?, ?, ?, 'sign-in', 1, 'human', ?, ?, ?)`,
			args: []any{"alice", "Alice Admin", "alice@tollarch.test", `["admins","eng"]`, now, now, "eng"},
		},
		{
			q: `INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, created_at, updated_at, primary_billing_group_id)
				VALUES (?, ?, ?, ?, 'sign-in', 1, 'human', ?, ?, ?)`,
			args: []any{"bob", "Bob Builder", "bob@tollarch.test", `["eng"]`, now, now, "eng"},
		},
		{
			q: `INSERT INTO api_keys (id, user_id, name, prefix, key_hash, crc32_valid, scopes_json, principal_kind, created_at, allowed_models_json, sub_budget_micros, sub_budget_currency, ip_allowlist_cidr)
				VALUES (?, ?, ?, ?, ?, 1, '[]', 'human', ?, ?, ?, ?, ?)`,
			args: []any{"key-alice-1", "alice", "laptop", "tla_abcd1234…", "hash_alice_1", now, `["tollarch/coding"]`, int64(25_000_000), "CNY", "10.0.0.0/8"},
		},
		{
			q:    `INSERT INTO subscription_observations (source_hash, observed_at, receipt_hash, previous_hash) VALUES (?,?,?,?)`,
			args: []any{strings.Repeat("a", 64), "2026-11-30T04:00:00.000000000Z", strings.Repeat("b", 64), strings.Repeat("c", 64)},
		},
		{
			q: `INSERT INTO rate_cards (id, name, currency, input_microdollars_per_mtok, output_microdollars_per_mtok, cache_read_microdollars_per_mtok, cache_write_microdollars_per_mtok, source, created_at, updated_at)
				VALUES (?, ?, 'USD', 3000000, 15000000, 300000, 3750000, 'rate_card', ?, ?)`,
			args: []any{"rc-sonnet", "Sonnet 4.5 Rate", now, now},
		},
		{
			q: `INSERT INTO channels (id, name, base_url, credential_env, proxy, rate_card_id, weight, revision, created_at, updated_at, default_groups_json, auto_sync)
				VALUES (?, ?, ?, '', 'direct', ?, 1, 1, ?, ?, '[]', 0)`,
			args: []any{"ch-primary", "Anthropic Primary", "https://api.anthropic.com", "rc-sonnet", now, now},
		},
		{
			q:    `INSERT INTO channel_providers (channel_id, provider_id) VALUES (?, ?)`,
			args: []any{"ch-primary", "anthropic"},
		},
		{
			q: `INSERT INTO deployments (id, channel_id, name, protocol, public_model, upstream_model, base_path, priority, weight, input_modalities_json, rate_card_id, enabled, revision, created_at, updated_at)
				VALUES (?, ?, ?, 'anthropic', 'claude-sonnet-4-5', 'claude-sonnet-4-5-20250929', '', 100, 1, '["text"]', ?, 1, 1, ?, ?)`,
			args: []any{"dep-sonnet", "ch-primary", "Sonnet Primary", "rc-sonnet", now, now},
		},
		{
			q: `INSERT INTO model_slots (name, primary_model, fallback_models_json, allow_member_override, revision, updated_by, updated_at)
				VALUES ('tollarch/coding', 'claude-sonnet-4-5', '[]', 0, 1, 'alice', ?)`,
			args: []any{now},
		},
		{
			q: `INSERT INTO audit_events (id, request_id, actor, auth_method, action, target_kind, target_id, changed_fields, summary, created_at)
				VALUES ('aud-1', 'req-setup', 'alice', 'session', 'slot.write', 'model_slot', 'tollarch/coding', '["primary_model"]', 'configured coding slot', ?)`,
			args: []any{now},
		},
		{
			q: `INSERT INTO ledger_events (
				id, request_id, user_id, key_id, key_name, capability, plugin, channel_id, deployment_id,
				requested_model, slot_revision, upstream_model, protocol, status, http_status,
				input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
				microdollars, currency, price_source, cost_pending, quota_exempt, latency_ms,
				dims_json, attempts_json, skipped_json, raw_json, created_at, settled_at,
				pricing_version, billed_service_tier, context_tier_applied, native_currency,
				native_cost_micros, fx_rate_bps, settled_cost_micros, org_share_bps
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, 'anthropic', 'ok', 200, 2000, 500, 1000, 0, ?, 'USD', 'rate_card', 0, 0, 320, '[]', '[]', '[]', '{}', ?, ?, 'v2026.12', 'priority', 0, 'USD', ?, 10000, ?, 10000)`,
			args: []any{
				"led-1", "req-1", "alice", "key-alice-1", "laptop", "model:managed/claude-sonnet-4-5", "channel-dep-sonnet",
				"ch-primary", "dep-sonnet", "tollarch/coding", "claude-sonnet-4-5-20250929",
				int64(13800), now, now, int64(13800), int64(13800),
			},
		},
		{
			q: `INSERT INTO ledger_events (
				id, request_id, user_id, key_id, key_name, capability, plugin, channel_id, deployment_id,
				requested_model, slot_revision, upstream_model, protocol, status, http_status,
				input_tokens, output_tokens, microdollars, currency, price_source, cost_pending, quota_exempt,
				latency_ms, dims_json, attempts_json, skipped_json, raw_json, created_at, settled_at,
				pricing_version, billed_service_tier, context_tier_applied, native_currency,
				native_cost_micros, fx_rate_bps, settled_cost_micros, org_share_bps
			) VALUES (?, ?, ?, '', '', ?, ?, ?, ?, ?, 1, ?, 'anthropic', 'ok', 200, 10000, 1000, ?, 'CNY', 'rate_card', 0, 0, 410, '[]', '[]', '[]', '{}', ?, ?, 'v2026.12', 'standard', 1, 'CNY', ?, 1400, ?, 8000)`,
			args: []any{
				"led-2", "req-2", "bob", "model:managed/claude-sonnet-4-5", "channel-dep-sonnet",
				"ch-primary", "dep-sonnet", "tollarch/coding", "claude-sonnet-4-5-20250929",
				int64(45000), now, now, int64(321428), int64(45000),
			},
		},
	}
	for _, s := range stmts {
		if _, err := rawDB.Exec(s.q, s.args...); err != nil {
			t.Fatalf("seed statement failed: %v\nSQL: %s", err, s.q)
		}
	}
	return filepath.Join(dir, "tollarch.db")
}

func TestMigrateToPostgres_DryRunAndFullParity(t *testing.T) {
	srcDir := t.TempDir()
	srcDB := seedMigrationFixtureSQLite(t, srcDir)

	// 1. CLI --dry-run must inspect SQLite counts & spend totals without dialing Postgres.
	var dryOut bytes.Buffer
	if err := runMigrateToPostgres([]string{
		"--sqlite-path", srcDB,
		"--postgres-url", "postgres://tollarch:super-secret@127.0.0.1:1/tollarch?sslmode=disable",
		"--dry-run",
	}, &dryOut); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if strings.Contains(dryOut.String(), "super-secret") {
		t.Fatalf("dry-run leaked password in output: %s", dryOut.String())
	}
	var dryReport MigrationReport
	if err := json.Unmarshal(dryOut.Bytes(), &dryReport); err != nil {
		t.Fatalf("unmarshal dry-run report: %v\nraw: %s", err, dryOut.String())
	}
	if !dryReport.DryRun || !dryReport.ParityVerified {
		t.Fatalf("unexpected dry-run flags: %+v", dryReport)
	}
	if dryReport.SourceMicrodollarsTotal != 58800 || dryReport.SourceSettledCostMicrosTotal != 58800 {
		t.Fatalf("expected 58800 microdollars in dry-run, got micro=%d settled=%d", dryReport.SourceMicrodollarsTotal, dryReport.SourceSettledCostMicrosTotal)
	}
	if dryReport.Tables["principals"] != 2 || dryReport.Tables["ledger_events"] != 2 || dryReport.Tables["deployments"] != 1 {
		t.Fatalf("unexpected table counts in dry-run: %+v", dryReport.Tables)
	}

	// 2. Full migration into a SQL target pool + 100% row-count & microdollar parity check.
	targetPath := filepath.Join(t.TempDir(), "pg_target_harness.db")
	targetPool, err := sql.Open("sqlite", "file:"+targetPath)
	if err != nil {
		t.Fatalf("open target harness db: %v", err)
	}
	defer targetPool.Close()

	ctx := context.Background()
	report, err := MigrateSQLiteToPostgres(ctx, MigrateOptions{
		SQLitePath:    srcDB,
		TargetDB:      targetPool,
		TargetDialect: db.DialectSQLite,
	})
	if err != nil {
		t.Fatalf("MigrateSQLiteToPostgres: %v", err)
	}
	if report.DryRun || !report.ParityVerified {
		t.Fatalf("expected live parity-verified report, got %+v", report)
	}
	if report.TargetMicrodollarsTotal != 58800 || report.TargetSettledCostMicrosTotal != 58800 {
		t.Fatalf("spend parity mismatch: %+v", report)
	}
	var migratedPoolCur, migratedKeyCur string
	if err := targetPool.QueryRow(`SELECT shared_pool_currency FROM groups WHERE id = 'eng'`).Scan(&migratedPoolCur); err != nil || migratedPoolCur != "CNY" {
		t.Fatalf("migrated group shared_pool_currency = %q, err=%v, want CNY", migratedPoolCur, err)
	}
	if err := targetPool.QueryRow(`SELECT sub_budget_currency FROM api_keys WHERE id = 'key-alice-1'`).Scan(&migratedKeyCur); err != nil || migratedKeyCur != "CNY" {
		t.Fatalf("migrated api_keys sub_budget_currency = %q, err=%v, want CNY", migratedKeyCur, err)
	}

	// 3. Idempotent re-run against the already-populated target must succeed with 100% parity.
	report2, err := MigrateSQLiteToPostgres(ctx, MigrateOptions{
		StatePath:     filepath.Join(srcDir, "state.json"),
		TargetDB:      targetPool,
		TargetDialect: db.DialectSQLite,
	})
	if err != nil {
		t.Fatalf("idempotent re-run failed: %v", err)
	}
	if !report2.ParityVerified || report2.TargetMicrodollarsTotal != 58800 || report2.Tables["ledger_events"] != 2 {
		t.Fatalf("idempotent re-run corrupted counts or totals: %+v", report2)
	}

	var at, current, prior string
	if err := targetPool.QueryRow("SELECT observed_at,receipt_hash,previous_hash FROM subscription_observations WHERE source_hash=?", strings.Repeat("a", 64)).Scan(&at, &current, &prior); err != nil || at != "2026-11-30T04:00:00.000000000Z" || current != strings.Repeat("b", 64) || prior != strings.Repeat("c", 64) {
		t.Fatalf("lost a subscription watermark or its comparison baseline: %v", err)
	}

	// 4. Verify parity check fails closed if target spend is tampered by even 1 microdollar.
	if _, err := targetPool.Exec(`UPDATE ledger_events SET settled_cost_micros = settled_cost_micros + 1 WHERE id = 'led-1'`); err != nil {
		t.Fatalf("tamper target ledger: %v", err)
	}
	if _, err := MigrateSQLiteToPostgres(ctx, MigrateOptions{
		SQLitePath:    srcDB,
		TargetDB:      targetPool,
		TargetDialect: db.DialectSQLite,
	}); err == nil || !strings.Contains(err.Error(), "parity") {
		t.Fatalf("expected parity failure after 1-microdollar tamper, got: %v", err)
	}
}

// Every table and column of the current schema must be copied. A new one that is
// missing from migrationTables would otherwise be dropped while parity still passes.
func TestMigrateEstimatedCostMarker(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		name := "marked"
		if legacy {
			name = "before estimates"
		}
		t.Run(name, func(t *testing.T) {
			src := seedMigrationFixtureSQLite(t, t.TempDir())
			source, err := sql.Open("sqlite", "file:"+src)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			want := 1
			q := `UPDATE ledger_events SET cost_estimated = 1 WHERE id = 'led-1'`
			if legacy {
				want = 0
				q = `ALTER TABLE ledger_events DROP COLUMN cost_estimated;
				UPDATE schema_migrations SET version = 3 WHERE id = 1;
				PRAGMA user_version = 3;
				DELETE FROM tollarch_upgrade_metadata WHERE name = 'minimum_program_4'`
			}
			if _, err := source.Exec(q); err != nil {
				t.Fatal(err)
			}
			target, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "target.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			for range 2 {
				report, err := MigrateSQLiteToPostgres(context.Background(), MigrateOptions{SQLitePath: src, TargetDB: target, TargetDialect: db.DialectSQLite})
				if err != nil || !report.ParityVerified || report.TargetSettledCostMicrosTotal != 58800 {
					t.Fatalf("migration report = %+v, err = %v", report, err)
				}
				for id, flag := range map[string]int{"led-1": want, "led-2": 0} {
					var got int
					if err := target.QueryRow("SELECT cost_estimated FROM ledger_events WHERE id = ?", id).Scan(&got); err != nil || got != flag {
						t.Fatalf("%s estimate marker = %d, want %d, err = %v", id, got, flag, err)
					}
				}
			}
		})
	}
}

func TestMigrationTablesCoverSchema(t *testing.T) {
	store, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	defer store.Close()
	copied := map[string]bool{}
	for _, spec := range migrationTables {
		for _, col := range spec.AllowedCols {
			copied[spec.Name+"."+col] = true
		}
	}
	rows, err := store.DB().Query(`SELECT m.name, c.name FROM sqlite_master m, pragma_table_info(m.name) c
		WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite\_%' ESCAPE '\'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := 0
	for rows.Next() {
		var table, col string
		if err := rows.Scan(&table, &col); err != nil {
			t.Fatal(err)
		}
		seen++
		if !copied[table+"."+col] {
			t.Errorf("%s.%s is not copied by migrate-to-postgres", table, col)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if seen == 0 {
		t.Fatal("schema has no columns")
	}
}

func TestMigrateToPostgres_CopiesSpendAndRoutePolicies(t *testing.T) {
	src := seedMigrationFixtureSQLite(t, t.TempDir())
	srcDB, err := sql.Open("sqlite", "file:"+src)
	if err != nil {
		t.Fatal(err)
	}
	defer srcDB.Close()
	for _, q := range []string{
		`INSERT INTO principals (id, name, groups_json, source, provisioned, principal_kind, created_at, updated_at)
			VALUES ('svc_test', 'Reports', '["eng"]', 'service', 0, 'service', '2026-12-14', '2026-12-14')`,
		`INSERT INTO service_accounts VALUES ('svc_test', 'bob', 3)`,
		`INSERT INTO service_account_owner_delegations VALUES ('svc_test', 'bob')`,
		`INSERT INTO service_account_requests VALUES ('first', 'Reports', 'bob', 'approved', 2, 'svc_test', '2026-12-14')`,
		`INSERT INTO service_account_requests VALUES ('second', 'Digest', 'bob', 'pending', 1, NULL, '2026-12-15')`,
		`INSERT INTO usage_window_rollups VALUES ('user', 'alice', '2026-12-14T10:00:00.000000000Z', 'USD', 13800, 1)`,
		`INSERT INTO channel_billing_policies VALUES ('ch-primary', 'subscription_quota', 5000, 'CNY')`,
		`INSERT INTO channel_official_pricing VALUES ('ch-primary', 'CNY', 7200000)`,
		`INSERT INTO deployment_base_models VALUES ('dep-sonnet', 'claude-sonnet-4-5')`,
		`INSERT INTO deployment_official_prices VALUES ('dep-sonnet', 'anthropic', 'claude-sonnet-4-5', 'claude-sonnet-4-5', '')`,
	} {
		if _, err := srcDB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	target, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "target.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	opts := MigrateOptions{SQLitePath: src, TargetDB: target, TargetDialect: db.DialectSQLite}
	if _, err := MigrateSQLiteToPostgres(context.Background(), opts); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for q, want := range map[string]string{
		`SELECT r.status || '/' || d.owner FROM service_account_requests r JOIN service_account_owner_delegations d ON d.account_id=r.account_id`: "approved/bob",
		`SELECT requester FROM service_account_requests WHERE status='pending' AND account_id IS NULL`:                                            "bob",
		`SELECT settled_micros || '/' || request_count FROM usage_window_rollups WHERE scope_id = 'alice'`:                                        "13800/1",
		`SELECT billing_mode || '/' || cost_factor_bps || '/' || preferred_currency FROM channel_billing_policies`:                                "subscription_quota/5000/CNY",
		`SELECT currency || '/' || rate_micros FROM channel_official_pricing`:                                                                     "CNY/7200000",
		`SELECT base_model FROM deployment_base_models WHERE deployment_id = 'dep-sonnet'`:                                                        "claude-sonnet-4-5",
		`SELECT list || '/' || model FROM deployment_official_prices WHERE deployment_id = 'dep-sonnet'`:                                          "anthropic/claude-sonnet-4-5",
	} {
		var got string
		if err := target.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, err=%v, want %q", q, got, err, want)
		}
	}

	if _, err := srcDB.Exec(`CREATE TABLE future_feature (id TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := MigrateSQLiteToPostgres(context.Background(), opts); err == nil || !strings.Contains(err.Error(), "future_feature") {
		t.Fatalf("expected an unknown source table to be refused, got %v", err)
	}
}

// A source database written before data version 3 stores the billing group in
// team_id. The copy keeps those values under billing_group_id.
func TestMigrateToPostgresCopiesLegacyTeamIDColumn(t *testing.T) {
	src := seedMigrationFixtureSQLite(t, t.TempDir())
	srcDB, err := sql.Open("sqlite", "file:"+src)
	if err != nil {
		t.Fatal(err)
	}
	defer srcDB.Close()
	for _, table := range []string{"principals", "api_keys", "ledger_events", "audit_events"} {
		if _, err := srcDB.Exec(`ALTER TABLE ` + table + ` RENAME COLUMN billing_group_id TO team_id`); err != nil {
			t.Fatalf("rename %s: %v", table, err)
		}
	}
	for _, q := range []string{
		`UPDATE schema_migrations SET version = 2 WHERE id = 1`,
		`PRAGMA user_version = 2`,
		`DELETE FROM tollarch_upgrade_metadata WHERE name = 'minimum_program_3'`,
		`UPDATE principals SET team_id = 'eng' WHERE id = 'alice'`,
		`UPDATE api_keys SET team_id = 'eng' WHERE id = 'key-alice-1'`,
		`INSERT INTO ledger_events (id, request_id, user_id, status, created_at, team_id) VALUES ('led-legacy', 'req-legacy', 'alice', 'ok', '2026-12-14T10:00:00Z', 'eng')`,
		`INSERT INTO audit_events (id, actor, action, created_at, team_id) VALUES ('aud-legacy', 'alice', 'slot.write', '2026-12-14T10:00:00Z', 'eng')`,
	} {
		if _, err := srcDB.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	target, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "target.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	if _, err := MigrateSQLiteToPostgres(context.Background(), MigrateOptions{SQLitePath: src, TargetDB: target, TargetDialect: db.DialectSQLite}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for q, want := range map[string]string{
		`SELECT billing_group_id FROM principals WHERE id = 'alice'`:         "eng",
		`SELECT billing_group_id FROM api_keys WHERE id = 'key-alice-1'`:     "eng",
		`SELECT billing_group_id FROM ledger_events WHERE id = 'led-legacy'`: "eng",
		`SELECT billing_group_id FROM audit_events WHERE id = 'aud-legacy'`:  "eng",
	} {
		var got string
		if err := target.QueryRow(q).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, err=%v, want %q", q, got, err, want)
		}
	}
}

func TestMigrateToPostgres_RejectsInvalidFlagsAndRedactsDSN(t *testing.T) {
	srcDir := t.TempDir()
	srcDB := seedMigrationFixtureSQLite(t, srcDir)

	var out bytes.Buffer
	err := runMigrateToPostgres([]string{
		"--sqlite-path", srcDB,
		"--postgres-url", "mysql://root:my-secret-pw@127.0.0.1:3306/tollarch",
	}, &out)
	if err == nil {
		t.Fatal("expected unsupported scheme error")
	}
	if strings.Contains(err.Error(), "my-secret-pw") {
		t.Fatalf("error leaked DSN secret: %v", err)
	}
}

func TestApplyDatabaseURL_PostgresAndSQLite(t *testing.T) {
	t.Run("postgres_dsn_overrides_database_and_skips_local_dir_checks", func(t *testing.T) {
		t.Setenv("TOLLARCH_DATABASE_URL", "postgres://tollarch:pw123@pg.internal:5432/tollarch?sslmode=require")
		cfg := &config.Config{
			Profile:  "selfhost",
			Database: "/data/tollarch.db",
		}
		if err := applyDatabaseURL(cfg); err != nil {
			t.Fatalf("applyDatabaseURL: %v", err)
		}
		if !isPostgresDSN(cfg.Database) {
			t.Fatalf("expected postgres DSN in cfg.Database, got %q", cfg.Database)
		}
		if err := checkKeyPaths(cfg, "/keys"); err != nil {
			t.Fatalf("checkKeyPaths should skip stateless postgres DSN, got: %v", err)
		}
	})

	t.Run("sqlite_dsn_resolves_file_path", func(t *testing.T) {
		dir := t.TempDir()
		dbFile := filepath.Join(dir, "data", "tollarch.db")
		t.Setenv("TOLLARCH_DATABASE_URL", "sqlite://"+dbFile)
		cfg := &config.Config{Profile: "selfhost"}
		if err := applyDatabaseURL(cfg); err != nil {
			t.Fatalf("applyDatabaseURL sqlite: %v", err)
		}
		if cfg.Database != dbFile {
			t.Fatalf("expected cfg.Database=%q, got %q", dbFile, cfg.Database)
		}
	})

	t.Run("invalid_dsn_fails_closed_without_secret_leak", func(t *testing.T) {
		t.Setenv("TOLLARCH_DATABASE_URL", "mysql://admin:topsecret@db:3306/tollarch")
		cfg := &config.Config{Profile: "selfhost"}
		err := applyDatabaseURL(cfg)
		if err == nil {
			t.Fatal("expected invalid TOLLARCH_DATABASE_URL error")
		}
		if strings.Contains(err.Error(), "topsecret") {
			t.Fatalf("error leaked secret: %v", err)
		}
	})
}

func TestAirGappedCatalogStartup(t *testing.T) {
	for _, raw := range []string{"", "off", "OFF", "  off  ", "file:///etc/passwd"} {
		if got := effectiveCatalogSyncURL(raw); got != "off" {
			t.Fatalf("effectiveCatalogSyncURL(%q) = %q, want \"off\"", raw, got)
		}
	}
	if got := effectiveCatalogSyncURL("https://models.dev/api.json"); got != "https://models.dev/api.json" {
		t.Fatalf("expected explicit https URL preserved, got %q", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Empty or "off" CatalogURL must load embedded catalog immediately with zero network egress.
	catOff := catalog.New()
	startCatalogSync(ctx, catOff, "")
	st := catOff.Status()
	if st["embedded"] != true || st["providers"].(int) == 0 {
		t.Fatalf("expected embedded catalog loaded on empty CatalogURL, got %+v", st)
	}

	// Unreachable explicit HTTP CatalogURL must NEVER block startup.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	catUnreachable := catalog.New()
	start := time.Now()
	startCatalogSync(ctx, catUnreachable, "http://"+closedAddr+"/api.json")
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("unreachable CatalogURL blocked startup for %s", elapsed)
	}
	st2 := catUnreachable.Status()
	if st2["providers"].(int) == 0 {
		t.Fatalf("expected embedded catalog available immediately when remote is unreachable, got %+v", st2)
	}
}

// The migrated store may come from a version that recorded no sign-ins. Its first start must not claim that there were none.
func TestMigratedStoreSaysSinceWhenSignInsAreRecorded(t *testing.T) {
	for name, tc := range map[string]struct {
		source []string
		missed bool
	}{
		"the version before sign-ins": {[]string{`DROP TABLE sign_ins`, `INSERT INTO tollarch_upgrade_metadata VALUES ('last_program', 'v1.0.0')`}, true},
		"a version without a name":    {[]string{`DROP TABLE sign_ins`, `DROP TABLE tollarch_upgrade_metadata`}, true},
		"no member in the database":   {[]string{`DROP TABLE sign_ins`, `DROP TABLE tollarch_upgrade_metadata`, `DELETE FROM principals`, `DELETE FROM api_keys`}, true},
		"a version that records them": {[]string{`INSERT INTO tollarch_upgrade_metadata VALUES ('last_program', 'v2.0.0'), ('sign_ins_program', 'v2.0.0')`}, false},
	} {
		t.Run(name, func(t *testing.T) {
			src := seedMigrationFixtureSQLite(t, t.TempDir())
			srcDB, err := sql.Open("sqlite", "file:"+src)
			if err != nil {
				t.Fatal(err)
			}
			defer srcDB.Close()
			for _, q := range tc.source {
				if _, err := srcDB.Exec(q); err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			path := filepath.Join(t.TempDir(), "tollarch.db")
			target, err := sql.Open("sqlite", "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			_, err = MigrateSQLiteToPostgres(t.Context(), MigrateOptions{SQLitePath: src, TargetDB: target, TargetDialect: db.DialectSQLite})
			if err := cmp.Or(err, target.Close()); err != nil {
				t.Fatal(err)
			}
			svc := access.New(&config.Config{Users: map[string]config.User{"alice": {}}})
			if err := svc.UseStore(path); err != nil {
				t.Fatal(err)
			}
			defer svc.Close()
			if err := svc.SQLiteStore().MarkProgramStarted("v2.0.0"); err != nil {
				t.Fatal(err)
			}
			list, err := svc.SignIns(t.Context(), "alice", "", time.Now())
			if err != nil || list.Since.IsZero() == tc.missed {
				t.Fatalf("recorded since %v, %v", list.Since, err)
			}
		})
	}
}
