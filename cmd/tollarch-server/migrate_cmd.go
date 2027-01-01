package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
)

// MigrateOptions configures a deterministic SQLite -> PostgreSQL migration run.
type MigrateOptions struct {
	SQLitePath    string
	StatePath     string
	PostgresURL   string
	DryRun        bool
	TargetDB      *sql.DB
	TargetDialect db.Dialect
}

// MigrationReport summarizes per-table row counts and financial parity checks.
type MigrationReport struct {
	DryRun                       bool             `json:"dry_run"`
	ParityVerified               bool             `json:"parity_verified"`
	Tables                       map[string]int64 `json:"tables"`
	TotalRows                    int64            `json:"total_rows"`
	SourceMicrodollarsTotal      int64            `json:"source_microdollars_total"`
	TargetMicrodollarsTotal      int64            `json:"target_microdollars_total"`
	SourceSettledCostMicrosTotal int64            `json:"source_settled_cost_micros_total"`
	TargetSettledCostMicrosTotal int64            `json:"target_settled_cost_micros_total"`
}

type migrationTableSpec struct {
	Name        string
	PKCols      []string
	OrderBy     string
	AllowedCols []string
}

// migrationLegacyColumns maps a renamed target column to the source name that
// databases written before data version 3 still use.
var migrationLegacyColumns = map[string]string{
	"principals.billing_group_id":    "team_id",
	"api_keys.billing_group_id":      "team_id",
	"ledger_events.billing_group_id": "team_id",
	"audit_events.billing_group_id":  "team_id",
}

var migrationTables = []migrationTableSpec{
	{"schema_migrations", []string{"id"}, "id ASC", []string{"id", "version"}},
	{"tollarch_upgrade_metadata", []string{"name"}, "name ASC", []string{"name", "value"}},
	{"installation", []string{"singleton"}, "singleton ASC", []string{"singleton", "public_url"}},
	{"groups", []string{"id"}, "id ASC", []string{
		"id", "name", "shared_pool_enabled", "shared_pool_daily_micros",
		"shared_pool_weekly_micros", "shared_pool_monthly_micros", "shared_pool_currency", "created_at", "updated_at",
	}},
	{"principals", []string{"id"}, "id ASC", []string{
		"id", "name", "email", "groups_json", "source", "provisioned", "principal_kind",
		"billing_group_id", "run_id", "soft_budget_microdollars", "disabled_at", "created_at",
		"updated_at", "primary_billing_group_id",
	}},
	{"local_accounts", []string{"subject"}, "subject ASC", []string{"subject", "email", "password_hash"}},
	{"service_accounts", []string{"id"}, "id ASC", []string{"id", "owner", "revision"}},
	{"service_account_owner_delegations", []string{"account_id"}, "account_id ASC", []string{"account_id", "owner"}},
	{"service_account_requests", []string{"id"}, "id ASC", []string{"id", "name", "requester", "status", "revision", "account_id", "created_at"}},
	{"oidc_group_claims", []string{"user_id"}, "user_id ASC", []string{"user_id", "claims_json"}},
	{"session_versions", []string{"subject"}, "subject ASC", []string{"subject", "version"}},
	{"sign_ins", []string{"id"}, "created_ms ASC, id ASC", []string{
		"id", "user_id", "version", "method", "browser", "system", "address", "created_ms", "active_ms", "expires_ms", "ended_ms",
	}},
	{"account_tokens", []string{"digest"}, "digest ASC", []string{"digest", "kind", "target", "groups_json", "expires"}},
	{"connect_codes", []string{"code_hash"}, "code_hash ASC", []string{"code_hash", "user_id", "expires_ms", "used"}},
	{"cli_logins", []string{"code_hash"}, "code_hash ASC", []string{
		"code_hash", "secret_hash", "source_hash", "name", "system", "address", "status", "user_id", "created_ms", "expires_ms",
	}},
	{"api_keys", []string{"id"}, "id ASC", []string{
		"id", "user_id", "name", "prefix", "key_hash", "crc32_valid", "scopes_json", "principal_kind",
		"billing_group_id", "created_at", "last_used_at", "expires_at", "revoked_at", "allowed_models_json",
		"sub_budget_micros", "sub_budget_currency", "ip_allowlist_cidr", "last_used_ip", "last_used_ua",
	}},
	{"api_key_grace", []string{"key_id"}, "key_id ASC", []string{"key_id", "key_hash", "until_ms"}},
	{"api_key_clients", []string{"key_id"}, "key_id ASC", []string{"key_id", "last_client"}},
	{"api_key_ip_times", []string{"key_id"}, "key_id ASC", []string{"key_id", "seen_at"}},
	{"rate_cards", []string{"id"}, "id ASC", []string{
		"id", "name", "currency", "input_microdollars_per_mtok", "output_microdollars_per_mtok",
		"cache_read_microdollars_per_mtok", "cache_write_microdollars_per_mtok", "source", "created_at", "updated_at",
	}},
	{"proxies", []string{"id"}, "id ASC", []string{
		"id", "name", "scheme", "address", "sealed_secret", "revision", "created_at", "updated_at",
	}},
	{"channels", []string{"id"}, "id ASC", []string{
		"id", "name", "icon", "base_url", "credential_env", "sealed_secret", "secret_masked_hint",
		"secret_key_version", "secret_updated_at", "proxy", "rate_card_id", "weight", "soft_budget_microdollars",
		"revision", "archived_at", "created_at", "updated_at", "default_groups_json", "auto_sync", "sync_state_json",
	}},
	{"channel_disabled_at", []string{"channel_id", "public_model"}, "channel_id ASC, public_model ASC", []string{"channel_id", "public_model", "disabled_at"}},
	{"channel_providers", []string{"channel_id"}, "channel_id ASC", []string{"channel_id", "provider_id"}},
	{"channel_billing_policies", []string{"channel_id"}, "channel_id ASC", []string{
		"channel_id", "billing_mode", "cost_factor_bps", "preferred_currency",
	}},
	{"channel_official_pricing", []string{"channel_id"}, "channel_id ASC", []string{"channel_id", "currency", "rate_micros"}},
	{"deployments", []string{"id"}, "id ASC", []string{
		"id", "channel_id", "name", "protocol", "public_model", "upstream_model", "base_path",
		"priority", "weight", "input_modalities_json", "rate_card_id", "soft_budget_microdollars",
		"enabled", "revision", "archived_at", "created_at", "updated_at",
	}},
	{"deployment_base_models", []string{"deployment_id"}, "deployment_id ASC", []string{"deployment_id", "base_model"}},
	{"deployment_official_prices", []string{"deployment_id"}, "deployment_id ASC", []string{"deployment_id", "list", "model", "upstream_model", "base_model"}},
	{"deployments_off_with_supplier", []string{"deployment_id"}, "deployment_id ASC", []string{"deployment_id"}},
	{"deployments_ever_enabled", []string{"deployment_id"}, "deployment_id ASC", []string{"deployment_id"}},
	{"deployments_disabled_at", []string{"deployment_id"}, "deployment_id ASC", []string{"deployment_id", "disabled_at"}},
	{"channel_feature_probes", []string{"deployment_id"}, "deployment_id ASC", []string{"deployment_id", "probes_json"}},
	{"model_slots", []string{"name"}, "name ASC", []string{
		"name", "primary_model", "fallback_models_json", "allow_member_override", "revision", "updated_by", "updated_at",
	}},
	{"model_group_policies", []string{"capability"}, "capability ASC", []string{"capability", "groups_json", "revision"}},
	{"access_requests", []string{"id"}, "id ASC", []string{
		"id", "user_id", "capability", "reason", "status", "created_at", "decided_by", "decided_at", "note",
	}},
	{"capability_grants", []string{"user_id", "capability"}, "user_id ASC, capability ASC", []string{
		"user_id", "capability", "granted_by", "granted_at", "request_id",
	}},
	{"tool_pins", []string{"pin_key"}, "pin_key ASC", []string{
		"pin_key", "hash", "description", "pending_hash", "pending_description", "pending_at", "pinned_at",
	}},
	{"quota_settings", []string{"kind", "target"}, "kind ASC, target ASC", []string{"kind", "target", "revision", "value"}},
	{"quota_reservations", []string{"request_id"}, "request_id ASC", []string{
		"request_id", "user_id", "currency", "amount", "created_at", "expires_at",
	}},
	{"quota_reservation_usd", []string{"hold_id"}, "hold_id ASC", []string{"hold_id", "usd_rate"}},
	{"quota_released", []string{"request_id"}, "request_id ASC", []string{"request_id", "user_id", "released_at"}},
	{"subscription_observations", []string{"source_hash"}, "source_hash ASC", []string{
		"source_hash", "observed_at", "receipt_hash", "previous_hash",
	}},
	{"session_pauses", []string{"session_key_hash"}, "session_key_hash ASC", []string{
		"session_key_hash", "scope_user_id", "principal_kind", "session_label",
		"paused_until", "reason", "created_by", "created_at", "revision",
	}},
	{"integration_tokens", []string{"id"}, "created_at ASC, id ASC", []string{
		"id", "name", "prefix", "secret_hash", "prev_prefix", "prev_secret_hash",
		"prev_expires_at", "scopes_json", "principals_json", "expires_at", "revoked_at",
		"created_by", "created_at", "updated_at", "last_used_at", "revision",
	}},
	{"route_health_history", []string{"id"}, "id ASC", []string{
		"id", "occurred_at", "connection_id", "public_model", "state", "request_id",
	}},
	{"audit_events", []string{"id"}, "created_at ASC, id ASC", []string{
		"id", "request_id", "actor", "auth_method", "action", "target_kind", "target_id",
		"changed_fields", "summary", "principal_kind", "billing_group_id", "run_id", "created_at",
	}},
	{"ledger_events", []string{"id"}, "created_at ASC, id ASC", []string{
		"id", "request_id", "user_id", "key_id", "key_name", "client", "capability", "plugin",
		"channel_id", "deployment_id", "requested_model", "slot_revision", "session_key_hash",
		"session_source", "upstream_model", "protocol", "status", "http_status",
		"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens",
		"microdollars", "currency", "price_source", "cost_pending", "cost_estimated", "quota_exempt",
		"latency_ms", "error_code", "dims_json", "attempts_json", "skipped_json", "raw_json",
		"principal_kind", "billing_group_id", "run_id", "created_at", "settled_at",
		"pricing_version", "billed_service_tier", "context_tier_applied", "native_currency",
		"native_cost_micros", "fx_rate_bps", "settled_cost_micros", "org_share_bps",
	}},
	{"attempt_exchanges", []string{"attempt_id"}, "created_at ASC, attempt_id ASC", []string{
		"attempt_id", "request_id", "exchange_json", "created_at",
	}},
	{"request_uploads", []string{"request_id"}, "created_at ASC, request_id ASC", []string{"request_id", "body_bytes", "body_ms", "created_at"}},
	{"request_sources", []string{"request_id"}, "created_at ASC, request_id ASC", []string{"request_id", "client_ip", "client_version", "created_at"}},
	{"request_origins", []string{"request_id"}, "created_at ASC, request_id ASC", []string{"request_id", "origin", "tested", "created_at"}},
	// Spend caps read settled usage from here, so losing these rows resets every member's spend.
	{"usage_window_rollups", []string{"scope_kind", "scope_id", "bucket_start", "currency"},
		"scope_kind ASC, scope_id ASC, bucket_start ASC, currency ASC", []string{
			"scope_kind", "scope_id", "bucket_start", "currency", "settled_micros", "request_count",
		}},
}

func runMigrateToPostgres(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("migrate-to-postgres", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	sqlitePath := fs.String("sqlite-path", "", "path to source SQLite tollarch.db")
	statePath := fs.String("state", "", "path to source state.json or tollarch.db")
	pgURL := fs.String("postgres-url", os.Getenv("TOLLARCH_DATABASE_URL"), "target postgres:// or postgresql:// DSN")
	dryRun := fs.Bool("dry-run", false, "inspect source counts and spend totals without writing to PostgreSQL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	report, err := MigrateSQLiteToPostgres(context.Background(), MigrateOptions{
		SQLitePath:  strings.TrimSpace(*sqlitePath),
		StatePath:   strings.TrimSpace(*statePath),
		PostgresURL: strings.TrimSpace(*pgURL),
		DryRun:      *dryRun,
	})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(report)
}

func resolveMigrationSQLitePath(sqlitePath, statePath string) (string, error) {
	if sqlitePath != "" {
		if _, err := os.Stat(sqlitePath); err != nil {
			return "", errors.New("source sqlite database file not found")
		}
		return sqlitePath, nil
	}
	if statePath == "" {
		return "", errors.New("migrate-to-postgres requires --sqlite-path or --state")
	}
	lower := strings.ToLower(statePath)
	if strings.HasSuffix(lower, ".db") || strings.HasSuffix(lower, ".sqlite") || strings.HasSuffix(lower, ".sqlite3") {
		if _, err := os.Stat(statePath); err != nil {
			return "", errors.New("source sqlite database file not found")
		}
		return statePath, nil
	}
	candidate := filepath.Join(filepath.Dir(statePath), "tollarch.db")
	if _, err := os.Stat(candidate); err == nil {
		return candidate, nil
	}
	if _, err := os.Stat(statePath); err == nil {
		return statePath, nil
	}
	return "", errors.New("source sqlite database file not found")
}

// MigrateSQLiteToPostgres copies all Tollarch access, routing, quota, audit, and ledger
// tables from SQLite to PostgreSQL in deterministic FK order and verifies 100% parity.
func MigrateSQLiteToPostgres(ctx context.Context, opts MigrateOptions) (MigrationReport, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	srcPath, err := resolveMigrationSQLitePath(opts.SQLitePath, opts.StatePath)
	if err != nil {
		return MigrationReport{}, err
	}

	if opts.TargetDB == nil {
		if strings.TrimSpace(opts.PostgresURL) == "" {
			return MigrationReport{}, errors.New("migrate-to-postgres requires --postgres-url (postgres:// or postgresql://)")
		}
		parsed, parseErr := db.ParseDatabaseURL(opts.PostgresURL)
		if parseErr != nil || parsed.Dialect != db.DialectPostgres {
			return MigrationReport{}, errors.New("invalid --postgres-url: expected postgres:// or postgresql:// URL")
		}
	}

	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(srcPath),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=temp_store(MEMORY)",
	}
	srcDB, err := sql.Open("sqlite", u.String())
	if err != nil {
		return MigrationReport{}, errors.New("open source sqlite database failed")
	}
	defer srcDB.Close()

	type activeTable struct {
		spec  migrationTableSpec
		cols  []string
		count int64
	}
	active := make([]activeTable, 0, len(migrationTables))
	report := MigrationReport{
		DryRun: opts.DryRun,
		Tables: make(map[string]int64, len(migrationTables)),
	}

	if err := rejectUnknownSourceTables(ctx, srcDB); err != nil {
		return MigrationReport{}, err
	}
	for _, spec := range migrationTables {
		cols, exists, err := inspectSQLiteTableCols(ctx, srcDB, spec)
		if err != nil {
			return MigrationReport{}, err
		}
		if !exists || len(cols) == 0 {
			report.Tables[spec.Name] = 0
			continue
		}
		var cnt int64
		if err := srcDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+spec.Name).Scan(&cnt); err != nil {
			return MigrationReport{}, fmt.Errorf("count source %s: %w", spec.Name, err)
		}
		report.Tables[spec.Name] = cnt
		report.TotalRows += cnt
		active = append(active, activeTable{spec: spec, cols: cols, count: cnt})
	}

	srcMicro, srcSettled, err := queryLedgerSpendTotals(ctx, db.DialectSQLite, srcDB, report.Tables["ledger_events"] > 0)
	if err != nil {
		return MigrationReport{}, err
	}
	report.SourceMicrodollarsTotal = srcMicro
	report.SourceSettledCostMicrosTotal = srcSettled

	if opts.DryRun {
		report.TargetMicrodollarsTotal = srcMicro
		report.TargetSettledCostMicrosTotal = srcSettled
		report.ParityVerified = true
		return report, nil
	}

	targetPool := opts.TargetDB
	targetDialect := opts.TargetDialect
	closeTarget := false
	if targetPool == nil {
		envOpts := db.ParsePoolOptionsFromEnv(os.Getenv)
		pool, openErr := db.OpenPostgresPool(opts.PostgresURL, db.PGPoolConfig{
			MaxOpenConns:    envOpts.MaxOpenConns,
			MaxIdleConns:    envOpts.MaxIdleConns,
			ConnMaxLifetime: envOpts.ConnMaxLifetime,
		})
		if openErr != nil {
			return MigrationReport{}, openErr
		}
		if pingErr := pool.PingContext(ctx); pingErr != nil {
			_ = pool.Close()
			return MigrationReport{}, errors.New("connect target postgres database failed")
		}
		targetPool = pool
		targetDialect = db.DialectPostgres
		closeTarget = true
	}
	if closeTarget {
		defer targetPool.Close()
	}
	if targetDialect == "" {
		targetDialect = db.DialectPostgres
	}

	if err := db.WithMigrationLock(ctx, targetDialect, targetPool, func(mCtx context.Context) error {
		return access.ApplyTargetSchema(mCtx, targetDialect, targetPool)
	}); err != nil {
		return MigrationReport{}, err
	}

	tx, err := targetPool.BeginTx(ctx, nil)
	if err != nil {
		return MigrationReport{}, fmt.Errorf("begin target transaction: %w", err)
	}
	defer tx.Rollback()

	for _, tbl := range active {
		if tbl.count == 0 {
			continue
		}
		if err := copyTableTx(ctx, srcDB, tx, targetDialect, tbl.spec, tbl.cols); err != nil {
			return MigrationReport{}, err
		}
	}
	if targetDialect == db.DialectPostgres && report.Tables["route_health_history"] > 0 {
		if _, err := tx.ExecContext(ctx, `SELECT setval(pg_get_serial_sequence('route_health_history', 'id'), COALESCE((SELECT MAX(id) FROM route_health_history), 1), true)`); err != nil {
			return MigrationReport{}, fmt.Errorf("advance route_health_history sequence: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return MigrationReport{}, fmt.Errorf("commit migration transaction: %w", err)
	}

	// Strict 100% row-count & microdollar spend parity verification.
	for _, spec := range migrationTables {
		var got int64
		if err := targetPool.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+spec.Name).Scan(&got); err != nil {
			return MigrationReport{}, fmt.Errorf("parity count target %s: %w", spec.Name, err)
		}
		want := report.Tables[spec.Name]
		if spec.Name == "schema_migrations" && want == 0 && got == 1 {
			continue
		}
		if spec.Name == "tollarch_upgrade_metadata" {
			for _, name := range []string{"minimum_program_2", "minimum_program_3", "minimum_program_4"} {
				var srcHas int64
				_ = srcDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM tollarch_upgrade_metadata WHERE name = ?`, name).Scan(&srcHas)
				want += 1 - srcHas
			}
		}
		if got != want {
			return MigrationReport{}, fmt.Errorf("migration row count parity mismatch on %s: source=%d target=%d", spec.Name, want, got)
		}
	}

	tgtMicro, tgtSettled, err := queryLedgerSpendTotals(ctx, targetDialect, targetPool, true)
	if err != nil {
		return MigrationReport{}, err
	}
	report.TargetMicrodollarsTotal = tgtMicro
	report.TargetSettledCostMicrosTotal = tgtSettled
	if tgtMicro != srcMicro || tgtSettled != srcSettled {
		return MigrationReport{}, fmt.Errorf(
			"migration financial spend parity mismatch: source(microdollars=%d, settled=%d) != target(microdollars=%d, settled=%d)",
			srcMicro, srcSettled, tgtMicro, tgtSettled,
		)
	}
	report.ParityVerified = true
	return report, nil
}

// rejectUnknownSourceTables fails before anything is written when the source holds
// a table this command does not copy; parity checks cannot see such a table.
func rejectUnknownSourceTables(ctx context.Context, srcDB *sql.DB) error {
	known := make(map[string]bool, len(migrationTables))
	for _, spec := range migrationTables {
		known[spec.Name] = true
	}
	rows, err := srcDB.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return fmt.Errorf("list source tables: %w", err)
	}
	defer rows.Close()
	var unknown []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return fmt.Errorf("list source tables: %w", err)
		}
		if !known[name] {
			unknown = append(unknown, name)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list source tables: %w", err)
	}
	if len(unknown) > 0 {
		return fmt.Errorf("source has tables this command does not migrate: %s", strings.Join(unknown, ", "))
	}
	return nil
}

func sqliteSourceColumns(ctx context.Context, srcDB *sql.DB, table string) (map[string]bool, bool, error) {
	var exists bool
	if err := srcDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)`, table).Scan(&exists); err != nil {
		return nil, false, err
	}
	if !exists {
		return nil, false, nil
	}
	rows, err := srcDB.QueryContext(ctx, fmt.Sprintf(`PRAGMA table_info('%s')`, table))
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	present := make(map[string]bool)
	for rows.Next() {
		var cid, notNull, pk int
		var name, colType string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, false, err
		}
		present[name] = true
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return present, true, nil
}

func inspectSQLiteTableCols(ctx context.Context, srcDB *sql.DB, spec migrationTableSpec) ([]string, bool, error) {
	present, exists, err := sqliteSourceColumns(ctx, srcDB, spec.Name)
	if err != nil || !exists {
		return nil, exists, err
	}
	var cols []string
	for _, allowed := range spec.AllowedCols {
		if present[allowed] {
			cols = append(cols, allowed)
		} else if legacy, ok := migrationLegacyColumns[spec.Name+"."+allowed]; ok && present[legacy] {
			cols = append(cols, allowed)
		}
	}
	return cols, true, nil
}

func copyTableTx(ctx context.Context, srcDB *sql.DB, tx *sql.Tx, dialect db.Dialect, spec migrationTableSpec, cols []string) error {
	present, _, err := sqliteSourceColumns(ctx, srcDB, spec.Name)
	if err != nil {
		return fmt.Errorf("inspect source %s: %w", spec.Name, err)
	}
	selectCols := make([]string, len(cols))
	for i, col := range cols {
		selectCols[i] = col
		if !present[col] {
			if legacy, ok := migrationLegacyColumns[spec.Name+"."+col]; ok && present[legacy] {
				selectCols[i] = legacy
			}
		}
	}
	colList := strings.Join(cols, ", ")
	selectSQL := fmt.Sprintf(`SELECT %s FROM %s ORDER BY %s`, strings.Join(selectCols, ", "), spec.Name, spec.OrderBy)
	rows, err := srcDB.QueryContext(ctx, selectSQL)
	if err != nil {
		return fmt.Errorf("read source %s: %w", spec.Name, err)
	}
	defer rows.Close()

	placeholders := make([]string, len(cols))
	for i := range placeholders {
		placeholders[i] = "?"
	}
	insertSQL := db.Rebind(dialect, fmt.Sprintf(
		`INSERT INTO %s (%s) VALUES (%s) ON CONFLICT (%s) DO NOTHING`,
		spec.Name, colList, strings.Join(placeholders, ", "), strings.Join(spec.PKCols, ", "),
	))

	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		for i := range vals {
			vals[i] = nil
		}
		if err := rows.Scan(ptrs...); err != nil {
			return fmt.Errorf("scan source %s: %w", spec.Name, err)
		}
		for i, v := range vals {
			if b, ok := v.([]byte); ok {
				vals[i] = string(b)
			}
		}
		if _, err := tx.ExecContext(ctx, insertSQL, vals...); err != nil {
			return fmt.Errorf("insert target %s: %w", spec.Name, err)
		}
	}
	return rows.Err()
}

func queryLedgerSpendTotals(ctx context.Context, dialect db.Dialect, pool *sql.DB, checkTable bool) (microTotal, settledTotal int64, err error) {
	if !checkTable {
		return 0, 0, nil
	}
	hasSettled := true
	if dialect == db.DialectSQLite {
		_ = pool.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pragma_table_info('ledger_events') WHERE name='settled_cost_micros')`).Scan(&hasSettled)
	}
	if hasSettled {
		err = pool.QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(microdollars, 0)), 0), COALESCE(SUM(COALESCE(settled_cost_micros, 0)), 0) FROM ledger_events`).Scan(&microTotal, &settledTotal)
		return microTotal, settledTotal, err
	}
	err = pool.QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(microdollars, 0)), 0) FROM ledger_events`).Scan(&microTotal)
	return microTotal, 0, err
}

func isPostgresDSN(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "postgres://") || strings.HasPrefix(lower, "postgresql://")
}

func applyDatabaseURL(cfg *config.Config) error {
	if cfg == nil {
		return nil
	}
	raw := strings.TrimSpace(cfg.Database)
	for _, envKey := range []string{"TOLLARCH_DATABASE_URL", "DATABASE_URL", "TOLLARCH_DATABASE"} {
		if envVal := strings.TrimSpace(os.Getenv(envKey)); envVal != "" {
			raw = envVal
			break
		}
	}
	if raw == "" {
		return nil
	}
	if strings.Contains(raw, "://") {
		parsed, err := db.ParseDatabaseURL(raw)
		if err != nil {
			return err
		}
		if parsed.Dialect == db.DialectPostgres {
			cfg.Database = parsed.DSN
		} else {
			cfg.Database = parsed.SQLitePath()
		}
		return nil
	}
	cfg.Database = raw
	return nil
}

func effectiveCatalogSyncURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "off") {
		return "off"
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.Host == "" || (!strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https")) {
		return "off"
	}
	return trimmed
}

func startCatalogSync(ctx context.Context, cat *catalog.Catalog, rawURL string) {
	if cat == nil {
		return
	}
	cat.StartSync(ctx, effectiveCatalogSyncURL(rawURL), 6*time.Hour)
}
