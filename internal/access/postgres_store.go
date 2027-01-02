package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/caoergou/tollarch/internal/db"
)

// schemaDomainDDL returns the canonical Schema v1 domain and metadata table DDL
// shared across SQLite and PostgreSQL without ad-hoc ALTER TABLE hot-patches.
func schemaDomainDDL(d db.Dialect) []string {
	oidcClaimsCol := "claims_json TEXT NOT NULL"
	if d == db.DialectSQLite {
		oidcClaimsCol = "claims_json TEXT NOT NULL CHECK (json_type(claims_json) = 'array')"
	}
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS tollarch_upgrade_metadata (
			name TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS principals (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			email TEXT NOT NULL DEFAULT '',
			groups_json TEXT NOT NULL DEFAULT '[]',
			source TEXT NOT NULL DEFAULT 'sign-in',
			provisioned INTEGER NOT NULL DEFAULT 1,
			principal_kind TEXT NOT NULL DEFAULT 'human',
			billing_group_id TEXT NULL,
			run_id TEXT NULL,
			soft_budget_microdollars BIGINT NULL,
			disabled_at TEXT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			primary_billing_group_id TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_principals_primary_billing_group ON principals(primary_billing_group_id)`,
		`CREATE TABLE IF NOT EXISTS groups (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			shared_pool_enabled INTEGER NOT NULL DEFAULT 0 CHECK (shared_pool_enabled IN (0, 1)),
			shared_pool_daily_micros BIGINT NOT NULL DEFAULT 0 CHECK (shared_pool_daily_micros >= 0),
			shared_pool_weekly_micros BIGINT NOT NULL DEFAULT 0 CHECK (shared_pool_weekly_micros >= 0),
			shared_pool_monthly_micros BIGINT NOT NULL DEFAULT 0 CHECK (shared_pool_monthly_micros >= 0),
			created_at TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE TABLE IF NOT EXISTS api_keys (
			id TEXT PRIMARY KEY NOT NULL,
			user_id TEXT NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			prefix TEXT NOT NULL DEFAULT '',
			key_hash TEXT NOT NULL UNIQUE,
			crc32_valid INTEGER NOT NULL DEFAULT 0,
			scopes_json TEXT NOT NULL DEFAULT '[]',
			principal_kind TEXT NOT NULL DEFAULT 'human',
			billing_group_id TEXT NULL,
			created_at TEXT NOT NULL,
			last_used_at TEXT NULL,
			expires_at TEXT NULL,
			revoked_at TEXT NULL,
			allowed_models_json TEXT NULL,
			sub_budget_micros BIGINT NULL,
			ip_allowlist_cidr TEXT NULL,
			last_used_ip TEXT NULL,
			last_used_ua TEXT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_api_keys_service_user ON api_keys(user_id) WHERE principal_kind = 'service'`,
		`CREATE INDEX IF NOT EXISTS idx_api_keys_user ON api_keys(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_api_keys_hash ON api_keys(key_hash)`,
		`CREATE TABLE IF NOT EXISTS api_key_grace (
			key_id TEXT PRIMARY KEY NOT NULL,
			key_hash TEXT NOT NULL UNIQUE,
			until_ms BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS api_key_clients (
			key_id TEXT PRIMARY KEY,
			last_client TEXT NOT NULL
		)`,
		// When api_keys.last_used_ip was seen. last_used_at also moves without an address.
		`CREATE TABLE IF NOT EXISTS api_key_ip_times (
			key_id TEXT PRIMARY KEY,
			seen_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS channels (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL,
			icon TEXT NULL,
			base_url TEXT NOT NULL,
			credential_env TEXT NOT NULL DEFAULT '',
			sealed_secret TEXT NULL,
			secret_masked_hint TEXT NULL,
			secret_key_version TEXT NULL,
			secret_updated_at TEXT NULL,
			proxy TEXT NOT NULL DEFAULT '',
			rate_card_id TEXT NULL,
			weight INTEGER NOT NULL DEFAULT 1,
			soft_budget_microdollars BIGINT NULL,
			revision BIGINT NOT NULL DEFAULT 1,
			archived_at TEXT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			default_groups_json TEXT NOT NULL DEFAULT '[]',
			auto_sync INTEGER NOT NULL DEFAULT 1,
			sync_state_json TEXT NULL
		)`,
		// Empty public_model identifies the account as a whole.
		`CREATE TABLE IF NOT EXISTS channel_disabled_at (
			channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
			public_model TEXT NOT NULL,
			disabled_at TEXT NOT NULL,
			PRIMARY KEY(channel_id, public_model)
		)`,
		`CREATE TABLE IF NOT EXISTS channel_providers (
			channel_id TEXT PRIMARY KEY REFERENCES channels(id) ON DELETE CASCADE,
			provider_id TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS channel_billing_policies (
			channel_id TEXT PRIMARY KEY REFERENCES channels(id) ON DELETE CASCADE,
			billing_mode TEXT NOT NULL DEFAULT 'paygo',
			cost_factor_bps BIGINT NOT NULL DEFAULT 10000,
			preferred_currency TEXT NOT NULL DEFAULT ''
		)`,
		// A row says that an account charges the official prices of the makers, in
		// currency at rate_micros for one USD, times cost_factor_bps above.
		`CREATE TABLE IF NOT EXISTS channel_official_pricing (
			channel_id TEXT PRIMARY KEY REFERENCES channels(id) ON DELETE CASCADE,
			currency TEXT NOT NULL,
			rate_micros BIGINT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS deployments (
			id TEXT PRIMARY KEY NOT NULL,
			channel_id TEXT NOT NULL REFERENCES channels(id) ON DELETE CASCADE,
			name TEXT NOT NULL,
			protocol TEXT NOT NULL,
			public_model TEXT NOT NULL,
			upstream_model TEXT NOT NULL,
			base_path TEXT NOT NULL DEFAULT '',
			priority INTEGER NOT NULL DEFAULT 0,
			weight INTEGER NOT NULL DEFAULT 1,
			input_modalities_json TEXT NOT NULL DEFAULT '[]',
			rate_card_id TEXT NULL,
			soft_budget_microdollars BIGINT NULL,
			enabled INTEGER NOT NULL DEFAULT 0,
			revision BIGINT NOT NULL DEFAULT 1,
			archived_at TEXT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_deployments_channel ON deployments(channel_id)`,
		`CREATE INDEX IF NOT EXISTS idx_deployments_public_model ON deployments(public_model)`,
		`CREATE TABLE IF NOT EXISTS deployment_base_models (
			deployment_id TEXT PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE,
			base_model TEXT NOT NULL
		)`,
		// A row says that the price of a route is decided: by the entry of a maker's
		// price list, or without one when list and model are empty. The names are
		// those of the route at that time. A route without a row, or whose names
		// differ, was written by a version that does not know this table.
		`CREATE TABLE IF NOT EXISTS deployment_official_prices (
			deployment_id TEXT PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE,
			list TEXT NOT NULL,
			model TEXT NOT NULL,
			upstream_model TEXT NOT NULL,
			base_model TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS deployments_off_with_supplier (
			deployment_id TEXT PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE
		)`,
		// A row says that the route has been enabled at least once, so a disabled
		// route that never carried traffic can be told apart from a paused one.
		`CREATE TABLE IF NOT EXISTS deployments_ever_enabled (
			deployment_id TEXT PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE
		)`,
		// A row records when the route became off: turned off, or created off.
		// An enabled route, and an older disabled route with no recorded time,
		// has no row.
		`CREATE TABLE IF NOT EXISTS deployments_disabled_at (
			deployment_id TEXT PRIMARY KEY REFERENCES deployments(id) ON DELETE CASCADE,
			disabled_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS proxies (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL,
			scheme TEXT NOT NULL,
			address TEXT NOT NULL,
			sealed_secret TEXT NOT NULL DEFAULT '',
			revision BIGINT NOT NULL DEFAULT 1,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS channel_feature_probes (
			deployment_id TEXT PRIMARY KEY,
			probes_json TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS rate_cards (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			currency TEXT NOT NULL DEFAULT 'USD',
			input_microdollars_per_mtok BIGINT NULL,
			output_microdollars_per_mtok BIGINT NULL,
			cache_read_microdollars_per_mtok BIGINT NULL,
			cache_write_microdollars_per_mtok BIGINT NULL,
			source TEXT NOT NULL DEFAULT 'rate_card',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ledger_events (
			id TEXT PRIMARY KEY NOT NULL,
			request_id TEXT NOT NULL,
			user_id TEXT NOT NULL DEFAULT '',
			key_id TEXT NOT NULL DEFAULT '',
			key_name TEXT NOT NULL DEFAULT '',
			client TEXT NULL,
			capability TEXT NOT NULL DEFAULT '',
			plugin TEXT NOT NULL DEFAULT '',
			channel_id TEXT NOT NULL DEFAULT '',
			deployment_id TEXT NOT NULL DEFAULT '',
			requested_model TEXT NOT NULL DEFAULT '',
			slot_revision BIGINT NOT NULL DEFAULT 0 CHECK (slot_revision >= 0),
			session_key_hash TEXT NULL,
			session_source TEXT NULL,
			upstream_model TEXT NOT NULL DEFAULT '',
			protocol TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			http_status INTEGER NULL,
			input_tokens BIGINT NULL,
			output_tokens BIGINT NULL,
			cache_read_tokens BIGINT NULL,
			cache_write_tokens BIGINT NULL,
			microdollars BIGINT NULL,
			currency TEXT NOT NULL DEFAULT '',
			price_source TEXT NOT NULL DEFAULT 'unknown',
			cost_pending INTEGER NOT NULL DEFAULT 0,
			` + costEstimatedColumn + `,
			quota_exempt INTEGER NOT NULL DEFAULT 0 CHECK (quota_exempt IN (0, 1)),
			latency_ms BIGINT NOT NULL DEFAULT 0,
			error_code TEXT NOT NULL DEFAULT '',
			dims_json TEXT NOT NULL DEFAULT '[]',
			attempts_json TEXT NOT NULL DEFAULT '[]',
			skipped_json TEXT NOT NULL DEFAULT '[]',
			raw_json TEXT NOT NULL DEFAULT '',
			principal_kind TEXT NULL,
			billing_group_id TEXT NULL,
			run_id TEXT NULL,
			created_at TEXT NOT NULL,
			settled_at TEXT NULL,
			pricing_version TEXT NOT NULL DEFAULT '',
			billed_service_tier TEXT NOT NULL DEFAULT 'standard',
			context_tier_applied INTEGER NOT NULL DEFAULT 0,
			native_currency TEXT NOT NULL DEFAULT 'USD',
			native_cost_micros BIGINT NOT NULL DEFAULT 0,
			fx_rate_bps BIGINT NOT NULL DEFAULT 10000,
			settled_cost_micros BIGINT NOT NULL DEFAULT 0,
			org_share_bps INTEGER NOT NULL DEFAULT 10000
		)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_events_request_id ON ledger_events(request_id)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_events_user_created ON ledger_events(user_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_events_key_created ON ledger_events(key_id, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_events_status ON ledger_events(status)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_events_created ON ledger_events(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_events_created_id ON ledger_events(created_at, id)`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_user_session ON ledger_events(user_id, session_key_hash, created_at DESC) WHERE session_key_hash IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_ledger_session_hash ON ledger_events(session_key_hash) WHERE session_key_hash IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS attempt_exchanges (
			attempt_id TEXT PRIMARY KEY,
			request_id TEXT NOT NULL,
			exchange_json TEXT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_attempt_exchanges_request ON attempt_exchanges(request_id)`,
		`CREATE INDEX IF NOT EXISTS idx_attempt_exchanges_created ON attempt_exchanges(created_at)`,
		`CREATE TABLE IF NOT EXISTS request_uploads (
			request_id TEXT PRIMARY KEY,
			body_bytes BIGINT NOT NULL,
			body_ms BIGINT NOT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_request_uploads_created ON request_uploads(created_at)`,
		`CREATE TABLE IF NOT EXISTS request_sources (
			request_id TEXT PRIMARY KEY,
			client_ip TEXT NULL,
			client_version TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_request_sources_ip ON request_sources(client_ip, created_at) WHERE client_ip IS NOT NULL`,
		`CREATE INDEX IF NOT EXISTS idx_request_sources_held ON request_sources(created_at) WHERE client_ip IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS request_origins (
			request_id TEXT PRIMARY KEY,
			origin TEXT NOT NULL,
			tested TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_request_origins_created ON request_origins(created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_request_origins_origin ON request_origins(origin, created_at, request_id)`,
		`CREATE TABLE IF NOT EXISTS audit_events (
			id TEXT PRIMARY KEY NOT NULL,
			request_id TEXT NOT NULL DEFAULT '',
			actor TEXT NOT NULL,
			auth_method TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			target_kind TEXT NOT NULL DEFAULT '',
			target_id TEXT NOT NULL DEFAULT '',
			changed_fields TEXT NOT NULL DEFAULT '[]',
			summary TEXT NOT NULL DEFAULT '',
			principal_kind TEXT NULL,
			billing_group_id TEXT NULL,
			run_id TEXT NULL,
			created_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_events_created_at ON audit_events(created_at DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_events_actor ON audit_events(actor)`,
		`CREATE INDEX IF NOT EXISTS idx_audit_events_target ON audit_events(target_kind, target_id)`,
		`CREATE TABLE IF NOT EXISTS model_group_policies (
			capability TEXT PRIMARY KEY,
			groups_json TEXT NOT NULL DEFAULT '[]',
			revision BIGINT NOT NULL DEFAULT 0
		)`,
		`CREATE TABLE IF NOT EXISTS access_requests (
			id TEXT PRIMARY KEY NOT NULL,
			user_id TEXT NOT NULL,
			capability TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			created_at TEXT NOT NULL,
			decided_by TEXT NOT NULL DEFAULT '',
			decided_at TEXT NULL,
			note TEXT NOT NULL DEFAULT ''
		)`,
		`CREATE INDEX IF NOT EXISTS idx_access_requests_user_status ON access_requests(user_id, status)`,
		`CREATE TABLE IF NOT EXISTS capability_grants (
			user_id TEXT NOT NULL,
			capability TEXT NOT NULL,
			granted_by TEXT NOT NULL DEFAULT '',
			granted_at TEXT NOT NULL,
			request_id TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (user_id, capability)
		)`,
		`CREATE TABLE IF NOT EXISTS tool_pins (
			pin_key TEXT PRIMARY KEY,
			hash TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			pending_hash TEXT NOT NULL DEFAULT '',
			pending_description TEXT NOT NULL DEFAULT '',
			pending_at TEXT NULL,
			pinned_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS quota_reservations (
			request_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			currency TEXT NOT NULL,
			amount BIGINT NOT NULL CHECK (amount >= 0),
			created_at TEXT NOT NULL,
			expires_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_quota_reservations_user ON quota_reservations(user_id, currency, created_at)`,
		`CREATE INDEX IF NOT EXISTS idx_quota_reservations_expires ON quota_reservations(expires_at)`,
		`CREATE TABLE IF NOT EXISTS quota_reservation_usd (
			hold_id TEXT PRIMARY KEY REFERENCES quota_reservations(request_id) ON DELETE CASCADE,
			usd_rate TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS quota_released (
			request_id TEXT PRIMARY KEY,
			user_id TEXT NOT NULL,
			released_at TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_quota_released_released ON quota_released(released_at)`,
		`CREATE TABLE IF NOT EXISTS quota_settings (
			kind TEXT NOT NULL,
			target TEXT NOT NULL,
			revision BIGINT NOT NULL CHECK (revision > 0),
			value TEXT NOT NULL,
			PRIMARY KEY (kind, target)
		)`,
		`CREATE TABLE IF NOT EXISTS oidc_group_claims (
			user_id TEXT PRIMARY KEY NOT NULL,
			` + oidcClaimsCol + `
		)`,
		`CREATE TABLE IF NOT EXISTS local_accounts (
			subject TEXT PRIMARY KEY REFERENCES principals(id),
			email TEXT NOT NULL UNIQUE,
			password_hash TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS installation (
			singleton INTEGER PRIMARY KEY CHECK (singleton = 1),
			public_url TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS model_slots (
			name TEXT PRIMARY KEY NOT NULL,
			primary_model TEXT NOT NULL,
			fallback_models_json TEXT NOT NULL DEFAULT '[]',
			allow_member_override INTEGER NOT NULL DEFAULT 0,
			revision BIGINT NOT NULL CHECK (revision > 0),
			updated_by TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS service_accounts (
			id TEXT PRIMARY KEY NOT NULL REFERENCES principals(id),
			owner TEXT NOT NULL,
			revision BIGINT NOT NULL CHECK (revision > 0)
		)`,
		`CREATE INDEX IF NOT EXISTS service_accounts_by_owner ON service_accounts(owner)`,
		`CREATE TABLE IF NOT EXISTS service_account_owner_delegations (
			account_id TEXT PRIMARY KEY NOT NULL REFERENCES service_accounts(id) ON DELETE CASCADE,
			owner TEXT NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS service_account_requests (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL,
			requester TEXT NOT NULL,
			status TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'rejected')),
			revision BIGINT NOT NULL CHECK (revision > 0),
			account_id TEXT,
			created_at TEXT NOT NULL,
			CHECK ((status = 'approved') = (account_id IS NOT NULL))
		)`,
		`CREATE INDEX IF NOT EXISTS service_account_requests_by_requester ON service_account_requests(requester, created_at, id)`,
		`CREATE INDEX IF NOT EXISTS service_account_requests_pending ON service_account_requests(created_at, id) WHERE status = 'pending'`,
		`CREATE TABLE IF NOT EXISTS session_versions (
			subject TEXT PRIMARY KEY,
			version TEXT NOT NULL
		)`,
		// One row per browser sign-in. id is the digest of the random ID in the session cookie.
		`CREATE TABLE IF NOT EXISTS sign_ins (
			id TEXT PRIMARY KEY NOT NULL,
			user_id TEXT NOT NULL,
			version TEXT NOT NULL,
			method TEXT NOT NULL,
			browser TEXT NOT NULL,
			system TEXT NOT NULL,
			address TEXT NOT NULL,
			created_ms BIGINT NOT NULL,
			active_ms BIGINT NOT NULL,
			expires_ms BIGINT NOT NULL,
			ended_ms BIGINT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sign_ins_user ON sign_ins(user_id, created_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_sign_ins_active ON sign_ins(active_ms)`,
		`CREATE TABLE IF NOT EXISTS account_tokens (
			digest TEXT PRIMARY KEY,
			kind TEXT NOT NULL,
			target TEXT NOT NULL,
			groups_json TEXT NOT NULL,
			expires BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS account_tokens_target ON account_tokens(kind, target)`,
		`CREATE TABLE IF NOT EXISTS connect_codes (
			code_hash TEXT PRIMARY KEY NOT NULL,
			user_id TEXT NOT NULL,
			expires_ms BIGINT NOT NULL,
			used INTEGER NOT NULL DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_connect_codes_user ON connect_codes(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_connect_codes_expiry ON connect_codes(expires_ms)`,
		`CREATE TABLE IF NOT EXISTS cli_logins (
			code_hash TEXT PRIMARY KEY NOT NULL,
			secret_hash TEXT NOT NULL UNIQUE,
			source_hash TEXT NOT NULL,
			name TEXT NOT NULL,
			system TEXT NOT NULL,
			address TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL CHECK (status IN ('pending', 'approved', 'denied', 'cancelled', 'used')),
			user_id TEXT NOT NULL DEFAULT '',
			created_ms BIGINT NOT NULL,
			expires_ms BIGINT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_cli_logins_expiry ON cli_logins(expires_ms)`,
		`CREATE INDEX IF NOT EXISTS idx_cli_logins_source ON cli_logins(source_hash, expires_ms)`,
		`CREATE TABLE IF NOT EXISTS route_health_history (
			id BIGSERIAL PRIMARY KEY,
			occurred_at TEXT NOT NULL,
			connection_id TEXT NOT NULL,
			public_model TEXT NOT NULL,
			state TEXT NOT NULL CHECK(state IN ('cooldown', 'credential_paused', 'healthy')),
			request_id TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS route_health_time ON route_health_history(occurred_at, id)`,
		`CREATE TABLE IF NOT EXISTS subscription_observations (
            source_hash TEXT PRIMARY KEY NOT NULL,
            observed_at TEXT NOT NULL,
            receipt_hash TEXT NOT NULL,
            previous_hash TEXT NOT NULL
        )`,
		`CREATE TABLE IF NOT EXISTS session_pauses (
			session_key_hash TEXT PRIMARY KEY NOT NULL,
			scope_user_id TEXT NOT NULL CHECK (scope_user_id <> ''),
			principal_kind TEXT NOT NULL CHECK (principal_kind IN ('human','service')),
			session_label TEXT NOT NULL CHECK (session_label IN ('header','client_native')),
			paused_until TEXT,
			reason TEXT NOT NULL CHECK (reason = 'manual'),
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			revision BIGINT NOT NULL CHECK (revision > 0)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_session_pauses_until ON session_pauses(paused_until) WHERE paused_until IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS integration_tokens (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL,
			prefix TEXT NOT NULL,
			secret_hash TEXT NOT NULL UNIQUE,
			prev_prefix TEXT,
			prev_secret_hash TEXT,
			prev_expires_at TEXT,
			scopes_json TEXT NOT NULL,
			principals_json TEXT NOT NULL,
			expires_at TEXT,
			revoked_at TEXT,
			created_by TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL,
			last_used_at TEXT,
			revision BIGINT NOT NULL CHECK (revision > 0)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_integration_tokens_prev_hash ON integration_tokens(prev_secret_hash) WHERE prev_secret_hash IS NOT NULL`,
		`CREATE TABLE IF NOT EXISTS usage_window_rollups (
			scope_kind TEXT NOT NULL,
			scope_id TEXT NOT NULL,
			bucket_start TEXT NOT NULL,
			currency TEXT NOT NULL,
			settled_micros BIGINT NOT NULL DEFAULT 0,
			request_count BIGINT NOT NULL DEFAULT 0,
			PRIMARY KEY (scope_kind, scope_id, bucket_start, currency)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_window_rollups_lookup ON usage_window_rollups(scope_kind, scope_id, bucket_start)`,
	}
	if d == db.DialectSQLite {
		for i, stmt := range stmts {
			stmt = strings.ReplaceAll(stmt, "BIGSERIAL PRIMARY KEY", "INTEGER PRIMARY KEY")
			stmt = strings.ReplaceAll(stmt, "DOUBLE PRECISION", "REAL")
			stmts[i] = stmt
		}
	}
	return stmts
}

func postgresMigrationsDDL() []string {
	// PostgreSQL locks the table before checking ADD COLUMN IF NOT EXISTS.
	// Gate each ALTER by the prior version, including in exported schema SQL.
	// Keep schema changes and their version advance in one atomic statement.
	return []string{
		`DO $v2$
		BEGIN
			IF (SELECT version FROM schema_migrations WHERE id = 1) = 1 THEN
				ALTER TABLE groups ADD COLUMN IF NOT EXISTS shared_pool_currency TEXT NOT NULL DEFAULT 'USD';
				ALTER TABLE api_keys ADD COLUMN IF NOT EXISTS sub_budget_currency TEXT NOT NULL DEFAULT 'USD';
				INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_2', 'v0.1.0')
					ON CONFLICT (name) DO UPDATE SET value = excluded.value;
				UPDATE schema_migrations SET version = 2 WHERE id = 1 AND version = 1;
			END IF;
		END
		$v2$`,
		`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_2', 'v0.1.0') ON CONFLICT (name) DO NOTHING`,
		// Version 3 renames the billing group column. New databases already
		// have billing_group_id, so check the old column before each rename.
		`DO $v3$
		BEGIN
			IF (SELECT version FROM schema_migrations WHERE id = 1) = 2 THEN
				IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'principals' AND column_name = 'team_id')
					AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'principals' AND column_name = 'billing_group_id') THEN
					ALTER TABLE principals RENAME COLUMN team_id TO billing_group_id;
				END IF;
				IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'api_keys' AND column_name = 'team_id')
					AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'api_keys' AND column_name = 'billing_group_id') THEN
					ALTER TABLE api_keys RENAME COLUMN team_id TO billing_group_id;
				END IF;
				IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'ledger_events' AND column_name = 'team_id')
					AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'ledger_events' AND column_name = 'billing_group_id') THEN
					ALTER TABLE ledger_events RENAME COLUMN team_id TO billing_group_id;
				END IF;
				IF EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'audit_events' AND column_name = 'team_id')
					AND NOT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'audit_events' AND column_name = 'billing_group_id') THEN
					ALTER TABLE audit_events RENAME COLUMN team_id TO billing_group_id;
				END IF;
				INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_3', 'v0.1.0')
					ON CONFLICT (name) DO UPDATE SET value = excluded.value;
				UPDATE schema_migrations SET version = 3 WHERE id = 1 AND version = 2;
			END IF;
		END
		$v3$`,
		`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_3', 'v0.1.0') ON CONFLICT (name) DO NOTHING`,
		`DO $v4$
		BEGIN
			IF (SELECT version FROM schema_migrations WHERE id = 1) = 3 THEN
				ALTER TABLE ledger_events ADD COLUMN IF NOT EXISTS ` + costEstimatedColumn + `;
				INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_4', 'v0.1.0')
					ON CONFLICT (name) DO UPDATE SET value = excluded.value;
				UPDATE schema_migrations SET version = 4 WHERE id = 1 AND version = 3;
			END IF;
		END
		$v4$`,
		`INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_4', 'v0.1.0') ON CONFLICT (name) DO NOTHING`,
	}
}

// PostgresSchemaDDL returns the complete idempotent PostgreSQL schema statements
// (base Schema v1 plus numbered forward migrations) for all Tollarch tables.
func PostgresSchemaDDL() []string {
	head := []string{
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			version INTEGER NOT NULL CHECK (version > 0)
		)`,
		`INSERT INTO schema_migrations (id, version) VALUES (1, 1) ON CONFLICT (id) DO NOTHING`,
	}
	out := append(head, schemaDomainDDL(db.DialectPostgres)...)
	return append(out, postgresMigrationsDDL()...)
}

// A pool or a dedicated connection owns one transaction for the whole
// batch. When the caller already supplies a transaction, it owns the commit.
func runSchema(ctx context.Context, d db.Dialect, exec db.TxExecer, apply func(context.Context, db.Dialect, db.TxExecer) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := d.Validate(); err != nil {
		return err
	}
	if exec == nil {
		return errors.New("nil target sql execer")
	}
	starter, ok := exec.(interface {
		BeginTx(context.Context, *sql.TxOptions) (*sql.Tx, error)
	})
	var owned *sql.Tx
	if ok {
		var opts *sql.TxOptions
		if d == db.DialectPostgres {
			opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
		}
		tx, err := starter.BeginTx(ctx, opts)
		if err != nil {
			return fmt.Errorf("begin schema transaction (%s): %w", d, err)
		}
		defer tx.Rollback()
		exec, owned = tx, tx
	}
	// CREATE INDEX IF NOT EXISTS can lock even an existing table. Keep
	// writers out before taking any table lock: a reservation can touch
	// quota_released and quota_reservations in the opposite order.
	if d == db.DialectPostgres {
		if _, err := exec.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", pgWriteLockKey); err != nil {
			return fmt.Errorf("lock schema for writes: %w", err)
		}
	}
	if err := apply(ctx, d, exec); err != nil || owned == nil {
		return err
	}
	if err := owned.Commit(); err != nil {
		return fmt.Errorf("commit schema transaction (%s): %w", d, err)
	}
	return nil
}

func applyDomainSchema(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
	return runSchema(ctx, d, exec, createDomainTables)
}

func createDomainTables(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
	if err := renameLegacyMetadata(ctx, d, exec); err != nil {
		return fmt.Errorf("upgrade metadata (%s): %w", d, err)
	}
	for _, stmt := range schemaDomainDDL(d) {
		sqlStmt := db.Rebind(d, stmt)
		if _, err := exec.ExecContext(ctx, sqlStmt); err != nil {
			return fmt.Errorf("apply domain schema (%s): %w", d, err)
		}
	}
	return nil
}

// ApplyTargetSchema prepares a new or supported target for migration.
func ApplyTargetSchema(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
	return applyTargetSchemaForProgram(ctx, d, exec, "")
}

func applyTargetSchemaForProgram(ctx context.Context, d db.Dialect, exec db.TxExecer, programVersion string) error {
	return runSchema(ctx, d, exec, func(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
		// Check under the same write lock and on the same connection as
		// setup. Even CREATE IF NOT EXISTS can change a newer database.
		q, ok := exec.(db.RowQuerier)
		if !ok {
			return errors.New("cannot read the target schema version")
		}
		query := "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE name='schema_migrations' COLLATE NOCASE AND type <> 'trigger')"
		if d == db.DialectPostgres {
			query = "SELECT to_regclass('schema_migrations') IS NOT NULL"
		}
		var tracked bool
		if err := q.QueryRowContext(ctx, query).Scan(&tracked); err != nil {
			return fmt.Errorf("inspect %s schema_migrations: %w", d, err)
		}
		if tracked {
			if err := verifyTargetSchemaVersionForProgram(ctx, d, q, programVersion); err != nil {
				return err
			}
		}
		return createTargetSchema(ctx, d, exec)
	})
}

func createTargetSchema(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			id INTEGER PRIMARY KEY CHECK (id = 1),
			version INTEGER NOT NULL CHECK (version > 0)
		)`,
		`INSERT INTO schema_migrations (id, version) VALUES (1, 1) ON CONFLICT (id) DO NOTHING`,
	} {
		if _, err := exec.ExecContext(ctx, db.Rebind(d, stmt)); err != nil {
			return fmt.Errorf("apply target schema (%s): %w", d, err)
		}
	}
	if err := createDomainTables(ctx, d, exec); err != nil {
		return err
	}
	return applyTargetMigrations(ctx, d, exec)
}

func applyTargetMigrations(ctx context.Context, d db.Dialect, exec db.TxExecer) error {
	if d == db.DialectPostgres {
		for _, stmt := range postgresMigrationsDDL() {
			if _, err := exec.ExecContext(ctx, db.Rebind(d, stmt)); err != nil {
				return fmt.Errorf("apply target migration (%s): %w", d, err)
			}
		}
		return nil
	}
	q, ok := exec.(db.RowQuerier)
	if !ok {
		return nil
	}
	ver, err := db.MigrationVersion(ctx, q)
	if err != nil {
		return fmt.Errorf("read target migration version (%s): %w", d, err)
	}
	if ver < 2 {
		for _, col := range []struct{ table, name string }{
			{"groups", "shared_pool_currency"},
			{"api_keys", "sub_budget_currency"},
		} {
			has, err := sqliteTableHasColumnTx(ctx, q, col.table, col.name)
			if err != nil {
				return fmt.Errorf("inspect target column %s.%s: %w", col.table, col.name, err)
			}
			if !has {
				if _, err := exec.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s ADD COLUMN %s TEXT NOT NULL DEFAULT 'USD'`, col.table, col.name)); err != nil {
					return fmt.Errorf("apply target migration v2 (%s.%s): %w", col.table, col.name, err)
				}
			}
		}
		if _, err := exec.ExecContext(ctx, `INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_2', 'v0.1.0') ON CONFLICT(name) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("record target minimum_program_2: %w", err)
		}
		if _, err := exec.ExecContext(ctx, `UPDATE schema_migrations SET version = 2 WHERE id = 1 AND version < 2`); err != nil {
			return fmt.Errorf("advance target schema_migrations v2: %w", err)
		}
		if _, err := exec.ExecContext(ctx, `PRAGMA user_version = 2`); err != nil {
			return fmt.Errorf("advance target user_version v2: %w", err)
		}
	}
	if ver < 3 {
		for _, table := range []string{"principals", "api_keys", "ledger_events", "audit_events"} {
			hasOld, err := sqliteTableHasColumnTx(ctx, q, table, "team_id")
			if err != nil {
				return fmt.Errorf("inspect target column %s.team_id: %w", table, err)
			}
			hasNew, err := sqliteTableHasColumnTx(ctx, q, table, "billing_group_id")
			if err != nil {
				return fmt.Errorf("inspect target column %s.billing_group_id: %w", table, err)
			}
			if hasOld && !hasNew {
				if _, err := exec.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE %s RENAME COLUMN team_id TO billing_group_id`, table)); err != nil {
					return fmt.Errorf("apply target migration v3 (%s): %w", table, err)
				}
			}
		}
		if _, err := exec.ExecContext(ctx, `INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_3', 'v0.1.0') ON CONFLICT(name) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("record target minimum_program_3: %w", err)
		}
		if _, err := exec.ExecContext(ctx, `UPDATE schema_migrations SET version = 3 WHERE id = 1 AND version < 3`); err != nil {
			return fmt.Errorf("advance target schema_migrations v3: %w", err)
		}
		if _, err := exec.ExecContext(ctx, `PRAGMA user_version = 3`); err != nil {
			return fmt.Errorf("advance target user_version v3: %w", err)
		}
	}
	if ver < 4 {
		if err := addSQLiteCostEstimated(ctx, q, exec); err != nil {
			return fmt.Errorf("apply target migration v4 (ledger_events.cost_estimated): %w", err)
		}
		if _, err := exec.ExecContext(ctx, `INSERT INTO tollarch_upgrade_metadata(name, value) VALUES ('minimum_program_4', 'v0.1.0') ON CONFLICT(name) DO UPDATE SET value = excluded.value`); err != nil {
			return fmt.Errorf("record target minimum_program_4: %w", err)
		}
		if _, err := exec.ExecContext(ctx, `UPDATE schema_migrations SET version = 4 WHERE id = 1 AND version < 4`); err != nil {
			return fmt.Errorf("advance target schema_migrations v4: %w", err)
		}
		if _, err := exec.ExecContext(ctx, `PRAGMA user_version = 4`); err != nil {
			return fmt.Errorf("advance target user_version v4: %w", err)
		}
	}
	return nil
}

func verifyTargetSchemaVersion(ctx context.Context, d db.Dialect, q db.RowQuerier) error {
	return verifyTargetSchemaVersionForProgram(ctx, d, q, "")
}

func verifyTargetSchemaVersionForProgram(ctx context.Context, d db.Dialect, q db.RowQuerier, programVersion string) error {
	ver, err := db.MigrationVersion(ctx, q)
	if err != nil {
		return fmt.Errorf("verify %s schema_migrations version: %w", d, err)
	}
	maxVersion := int64(sqliteSchemaVersion + len(sqliteMigrations))
	if ver > maxVersion {
		var minimum string
		_ = q.QueryRowContext(ctx, db.Rebind(d, `SELECT value FROM tollarch_upgrade_metadata WHERE name = ?`), fmt.Sprintf("minimum_program_%d", ver)).Scan(&minimum)
		return unsupportedSchemaVersionError(d.String(), ver, maxVersion, minimum, programVersion)
	}
	return nil
}

// OpenPostgresStore opens a PostgreSQL-backed *SQLiteStore using pgx/v5/stdlib,
// applies pool options from TOLLARCH_DB_* env vars when poolCfg is zero, and runs
// Schema v1 initialization + forward-only version verification under an advisory lock.
func OpenPostgresStore(ctx context.Context, dsn string, poolCfg db.PGPoolConfig) (*SQLiteStore, error) {
	return openPostgresStore(ctx, dsn, poolCfg, "")
}

func openPostgresStore(ctx context.Context, dsn string, poolCfg db.PGPoolConfig, programVersion string) (*SQLiteStore, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if poolCfg == (db.PGPoolConfig{}) {
		envOpts := db.ParsePoolOptionsFromEnv(os.Getenv)
		poolCfg = db.PGPoolConfig{
			MaxOpenConns:    envOpts.MaxOpenConns,
			MaxIdleConns:    envOpts.MaxIdleConns,
			ConnMaxLifetime: envOpts.ConnMaxLifetime,
		}
	}
	pool, err := db.OpenPostgresPool(dsn, poolCfg)
	if err != nil {
		return nil, err
	}
	if err := pool.PingContext(ctx); err != nil {
		_ = pool.Close()
		return nil, errors.New("connect postgres database failed")
	}
	if err := db.WithMigrationLock(ctx, db.DialectPostgres, pool, func(mCtx context.Context) error {
		if err := applyTargetSchemaForProgram(mCtx, db.DialectPostgres, pool, programVersion); err != nil {
			return err
		}
		return verifyTargetSchemaVersionForProgram(mCtx, db.DialectPostgres, pool, programVersion)
	}); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return &SQLiteStore{
		dialect:  db.DialectPostgres,
		db:       pool,
		roDB:     pool,
		exportDB: pool,
	}, nil
}

// OpenSQLStoreWithDB wraps an existing *sql.DB pool with the specified dialect,
// applies Schema v1 idempotently, and enforces forward-only version checks.
func OpenSQLStoreWithDB(ctx context.Context, pool *sql.DB, dialect db.Dialect) (*SQLiteStore, error) {
	if pool == nil {
		return nil, errors.New("nil database pool")
	}
	if err := ApplyTargetSchema(ctx, dialect, pool); err != nil {
		return nil, err
	}
	if err := verifyTargetSchemaVersion(ctx, dialect, pool); err != nil {
		return nil, err
	}
	return &SQLiteStore{
		dialect:  dialect,
		db:       pool,
		roDB:     pool,
		exportDB: pool,
	}, nil
}
