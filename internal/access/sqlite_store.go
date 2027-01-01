package access

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/quota/cost"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

// ErrStoreLocked is returned when another process/instance already holds the data directory lock.
var ErrStoreLocked = errors.New("sqlite store is locked by another instance")

// ErrAttemptAlreadySettled is returned when SettleAttempt targets a ledger row no longer in pending state.
var ErrAttemptAlreadySettled = errors.New("ledger attempt is already settled")

const (
	sqliteSchemaVersion   = 1
	sqliteFixedTimeLayout = "2006-01-02T15:04:05.000000000Z"
)

// Store exposes SQLite-backed persistence operations for access, routing metadata,
// two-phase ledger events, and configuration audit events.
//
// Concurrency note: WithTx acquires a non-reentrant mutex around a single SQLite
// connection; callbacks passed to WithTx MUST use tx and *Tx methods only and
// MUST NOT invoke non-Tx Store methods.
type Store interface {
	Close() error
	JournalMode() (string, error)
	SchemaVersion() (int, error)
	WithTx(ctx context.Context, fn func(*sql.Tx) error) error
	InsertAttemptIntent(ctx context.Context, intent AttemptIntent) (string, error)
	SettleAttempt(ctx context.Context, settlement AttemptSettlement) error
	QueryUsageHistory(ctx context.Context, filter UsageFilter) ([]LedgerEvent, error)
	InsertAuditEvent(ctx context.Context, ev AuditEvent) (string, error)
	InsertAuditEventTx(ctx context.Context, tx *sql.Tx, ev AuditEvent) (string, error)
	QueryAuditEvents(ctx context.Context, query AuditQuery) ([]AuditEvent, error)
	UpsertChannel(ctx context.Context, ch ChannelRecord) error
	UpsertChannelTx(ctx context.Context, tx *sql.Tx, ch ChannelRecord) error
	ListChannels(ctx context.Context) ([]ChannelRecord, error)
	UpsertProxy(ctx context.Context, p ProxyRecord) error
	UpsertProxyTx(ctx context.Context, tx *sql.Tx, p ProxyRecord) error
	ListProxies(ctx context.Context) ([]ProxyRecord, error)
}

// AttemptIntent records an outbound request attempt before egress.
type AttemptIntent struct {
	ID             string
	RequestID      string
	UserID         string
	KeyID          string
	KeyName        string
	Client         string
	Capability     string
	Plugin         string
	ChannelID      string
	DeploymentID   string
	RequestedModel string
	SlotRevision   int64  `json:"slot_revision,omitempty"`
	SessionKeyHash string `json:"session_key_hash,omitempty"`
	SessionSource  string `json:"session_source,omitempty"`
	UpstreamModel  string
	Protocol       string
	QuotaExempt    bool
	PrincipalKind  *string
	BillingGroupID *string
	RunID          *string
	CreatedAt      time.Time
}

// AttemptSettlement completes a previously recorded attempt intent.
type AttemptSettlement struct {
	ID               string
	Status           string
	HTTPStatus       *int
	InputTokens      *int64
	OutputTokens     *int64
	CacheReadTokens  *int64
	CacheWriteTokens *int64
	Microdollars     *int64
	Currency         string
	PriceSource      string
	CostPending      bool
	CostEstimated    bool
	LatencyMS        int64
	ErrorCode        string
	DimsJSON         string
	AttemptsJSON     string
	SkippedJSON      string
	SettledAt        time.Time

	PricingVersion       string
	BilledServiceTier    string
	ContextTierApplied   int
	NativeCurrency       string
	NativeCostMicros     int64
	FXRateBps            int64
	SettledCostMicros    int64
	OrgShareBps          int
	ExplicitZeroOrgShare bool
}

// UsageFilter scopes usage history queries.
type UsageFilter struct {
	// FundingEvidence retains attempts for subscription attribution on
	// settled rows. Amount-only exports can omit these lists.
	FundingEvidence bool
	// ActiveSince applies only to VisitSessionRows. Select active identities
	// before fetching their history so early settled charges are retained.
	ActiveSince    time.Time
	UserID         string
	RequestID      string
	Capability     string
	Status         string
	BillingGroupID string
	RunID          string
	From           time.Time
	To             time.Time
	Limit          int
}

// LedgerEvent represents a persisted row in ledger_events.
type LedgerEvent struct {
	ID               string     `json:"id"`
	RequestID        string     `json:"request_id"`
	UserID           string     `json:"user_id"`
	KeyID            string     `json:"key_id,omitempty"`
	KeyName          string     `json:"key_name,omitempty"`
	Client           string     `json:"client,omitempty"`
	Capability       string     `json:"capability,omitempty"`
	Plugin           string     `json:"plugin,omitempty"`
	ChannelID        string     `json:"channel_id,omitempty"`
	DeploymentID     string     `json:"deployment_id,omitempty"`
	RequestedModel   string     `json:"requested_model,omitempty"`
	SlotRevision     int64      `json:"slot_revision,omitempty"`
	SessionKeyHash   string     `json:"session_key_hash,omitempty"`
	SessionSource    string     `json:"session_source,omitempty"`
	UpstreamModel    string     `json:"upstream_model,omitempty"`
	Protocol         string     `json:"protocol,omitempty"`
	Status           string     `json:"status"`
	HTTPStatus       *int       `json:"http_status,omitempty"`
	InputTokens      *int64     `json:"input_tokens,omitempty"`
	OutputTokens     *int64     `json:"output_tokens,omitempty"`
	CacheReadTokens  *int64     `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64     `json:"cache_write_tokens,omitempty"`
	Microdollars     *int64     `json:"microdollars,omitempty"`
	Currency         string     `json:"currency,omitempty"`
	PriceSource      string     `json:"price_source"`
	CostPending      bool       `json:"cost_pending"`
	CostEstimated    bool       `json:"cost_estimated,omitempty"`
	QuotaExempt      bool       `json:"quota_exempt,omitempty"`
	LatencyMS        int64      `json:"latency_ms"`
	ErrorCode        string     `json:"error_code,omitempty"`
	DimsJSON         string     `json:"dims_json"`
	AttemptsJSON     string     `json:"attempts_json"`
	SkippedJSON      string     `json:"skipped_json"`
	PrincipalKind    *string    `json:"principal_kind,omitempty"`
	BillingGroupID   *string    `json:"billing_group_id,omitempty"`
	RunID            *string    `json:"run_id,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	SettledAt        *time.Time `json:"settled_at,omitempty"`

	Refusal *cost.Refusal `json:"-"`

	PricingVersion     string `json:"pricing_version,omitempty"`
	BilledServiceTier  string `json:"billed_service_tier,omitempty"`
	ContextTierApplied int    `json:"context_tier_applied,omitempty"`
	NativeCurrency     string `json:"native_currency,omitempty"`
	NativeCostMicros   int64  `json:"native_cost_micros,omitempty"`
	FXRateBps          int64  `json:"fx_rate_bps,omitempty"`
	SettledCostMicros  int64  `json:"settled_cost_micros,omitempty"`
	OrgShareBps        int    `json:"org_share_bps,omitempty"`
}

// AuditEvent represents a configuration, authorization, credential, or identity change.
type AuditEvent struct {
	ID            string   `json:"id"`
	RequestID     string   `json:"request_id,omitempty"`
	Actor         string   `json:"actor"`
	AuthMethod    string   `json:"auth_method,omitempty"`
	Action        string   `json:"action"`
	TargetKind    string   `json:"target_kind,omitempty"`
	TargetID      string   `json:"target_id,omitempty"`
	ChangedFields []string `json:"changed_fields,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	// TargetName is the display name at the time of the change. Failure is a
	// stable code for a write that did not succeed.
	TargetName     string        `json:"target_name,omitempty"`
	Failure        string        `json:"failure,omitempty"`
	Changes        []AuditChange `json:"changes,omitempty"`
	MoreChanges    int           `json:"more_changes,omitempty"`
	PrincipalKind  *string       `json:"principal_kind,omitempty"`
	BillingGroupID *string       `json:"billing_group_id,omitempty"`
	RunID          *string       `json:"run_id,omitempty"`
	CreatedAt      time.Time     `json:"created_at"`
	retiredSlots   map[string]retiredSlotGrants
}

// AuditQuery filters audit_events records.
type AuditQuery struct {
	Actor      string
	Action     string
	TargetKind string // one kind, or several separated by commas
	TargetID   string
	RequestID  string
	From       time.Time
	To         time.Time
	Limit      int
	Offset     int
}

// ChannelRecord models a persisted upstream connection and its deployments.
type ChannelRecord struct {
	DisabledSince          map[string]time.Time // public model, or "" for the whole account
	PresetDraft            *SubscriptionConsent `json:"-"` // transient, written once with a new subscription account
	PrepareSubscription    bool                 `json:"-"` // transient precondition for the onboarding write
	ID                     string
	ProviderID             string
	Name                   string
	Icon                   *string
	BaseURL                string
	CredentialEnv          string
	SealedSecret           *string
	SecretMaskedHint       *string
	SecretKeyVersion       *string
	SecretUpdatedAt        *time.Time
	Proxy                  string
	RateCardID             *string
	Weight                 int
	SoftBudgetMicrodollars *int64
	Revision               uint64
	ArchivedAt             *time.Time
	CreatedAt              time.Time
	UpdatedAt              time.Time
	Deployments            []DeploymentRecord
	DefaultGroups          []string
	AutoSync               bool
	SyncStateJSON          *string
	BillingMode            string
	CostFactorBPS          *int64
	PreferredCurrency      string
	// The account charges the makers' official prices when OfficialCurrency is set.
	OfficialCurrency   string
	OfficialRateMicros int64
}

// DeploymentRecord models a deployment bound to a channel.
type DeploymentRecord struct {
	ID                     string
	ChannelID              string
	Name                   string
	Protocol               string
	PublicModel            string
	UpstreamModel          string
	BaseModel              string
	BasePath               string
	Priority               int32
	Weight                 int
	InputModalities        []string
	RateCardID             *string
	SoftBudgetMicrodollars *int64
	Enabled                bool
	EverEnabled            bool       // enabled at least once; see Deployment.EverEnabled
	OffWithSupplier        bool       // turned off together with its supplier, not on its own
	DisabledAt             *time.Time // when the route became off; nil when on or unknown
	// OfficialList and OfficialModel name the entry of a price list that an
	// administrator chose. PriceOpen marks a route that a version without this
	// choice saved; see SettleOfficialPrices.
	OfficialList, OfficialModel string
	PriceOpen                   bool
	Revision                    uint64
	ArchivedAt                  *time.Time
	CreatedAt                   time.Time
	UpdatedAt                   time.Time
}

// ProxyRecord models a persisted outbound proxy profile.
type ProxyRecord struct {
	ID           string
	Name         string
	Scheme       string
	Address      string
	SealedSecret string
	Revision     uint64
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// SQLiteStore manages an exclusively locked SQLite WAL database.
type SQLiteStore struct {
	dialect  db.Dialect
	dataDir  string
	dbPath   string
	lockPath string
	lockFile *os.File
	db       *sql.DB
	roDB     *sql.DB // Dedicated read-only pool for concurrent WAL reads on file-backed databases.
	exportDB *sql.DB // Independent, single-reader pool for a consistent export during WAL writes.
	upgrade  sqliteUpgrade

	mu     sync.Mutex
	closed atomic.Bool
}

// OpenSQLiteStore opens (or initializes) a WAL-mode SQLite database in dataDir
// with an exclusive non-blocking file lock. An empty dataDir opens an isolated
// in-memory SQLite instance for tests.
func OpenSQLiteStore(dataDir string) (*SQLiteStore, error) {
	dbPath := ""
	if dataDir != "" {
		dbPath = filepath.Join(dataDir, "tollarch.db")
	}
	return openSQLiteDB(dataDir, dbPath, UpgradeOptions{})
}

func openSQLiteDB(dataDir, dbPath string, upgrade UpgradeOptions) (*SQLiteStore, error) {
	if upgrade.migrations == nil {
		upgrade.migrations = sqliteMigrations
	}
	if err := upgrade.validate(); err != nil {
		return nil, err
	}
	var startup sqliteUpgrade
	var lockFile *os.File
	var lockPath string
	var writerPath string

	if dataDir != "" {
		if info, err := os.Stat(dataDir); err == nil && !info.IsDir() {
			return nil, fmt.Errorf("data directory path %q is not a directory", filepath.Base(dataDir))
		}
		if err := os.MkdirAll(dataDir, 0o700); err != nil {
			return nil, err
		}
		lockPath = filepath.Join(dataDir, ".tollarch.lock")
		// Pre-rename servers use a directory-wide lock, even for a custom database.
		oldLock := filepath.Join(dataDir, ".portico.lock")
		if _, err := os.Lstat(oldLock); err == nil || !errors.Is(err, os.ErrNotExist) {
			lockPath = oldLock
		}
		lf, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = lf.Close()
			return nil, fmt.Errorf("%w: another process holds the data directory lock", ErrStoreLocked)
		}
		lockFile = lf

		if dbPath == "" {
			dbPath = filepath.Join(dataDir, "tollarch.db")
		}
		dbPath, err = filepath.Abs(dbPath)
		if err == nil {
			startup, err = prepareSQLiteUpgrade(dataDir, dbPath, upgrade)
		}
		if err != nil {
			releaseFileLock(lockFile)
			return nil, err
		}
		// Ensure newly created SQLite files use 0600 permissions.
		f, err := os.OpenFile(dbPath, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			releaseFileLock(lockFile)
			return nil, err
		}
		_ = f.Close()
		writerPath = dbPath
	}

	writer, err := db.OpenSQLiteWriter(writerPath)
	if err != nil {
		releaseFileLock(lockFile)
		return nil, err
	}

	s := &SQLiteStore{
		dataDir:  dataDir,
		dbPath:   dbPath,
		lockPath: lockPath,
		lockFile: lockFile,
		db:       writer,
		upgrade:  startup,
	}
	if err := s.recordUpgradeBackup(); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := s.init(upgrade.migrations); err != nil {
		_ = s.Close()
		return nil, err
	}
	if dataDir != "" {
		roDB, err := db.OpenSQLiteReader(dbPath)
		if err != nil {
			_ = s.Close()
			return nil, err
		}
		s.roDB = roDB
		var hasCoreSchema bool
		if err := s.roDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='principals')`).Scan(&hasCoreSchema); err != nil || !hasCoreSchema {
			_ = s.Close()
			if err != nil {
				return nil, fmt.Errorf("verify sqlite read pool: %w", err)
			}
			return nil, errors.New("verify sqlite read pool: missing expected schema")
		}
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(dbPath), RawQuery: "mode=ro&_pragma=busy_timeout(5000)"}
		s.exportDB, err = sql.Open("sqlite", u.String())
		if err != nil {
			_ = s.Close()
			return nil, err
		}
		s.exportDB.SetMaxOpenConns(1)
	}
	return s, nil
}

func releaseFileLock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

func (s *SQLiteStore) init(migrations []sqliteMigration) error {
	pragmas := []string{
		"PRAGMA journal_mode=WAL;",
		"PRAGMA synchronous=NORMAL;",
		"PRAGMA foreign_keys=ON;",
		"PRAGMA busy_timeout=5000;",
	}
	for _, p := range pragmas {
		if _, err := s.db.Exec(p); err != nil {
			return fmt.Errorf("apply sqlite pragma %q: %w", p, err)
		}
	}
	if s.dataDir != "" {
		mode, err := s.JournalMode()
		if err != nil {
			return err
		}
		if !strings.EqualFold(mode, "wal") {
			return fmt.Errorf("expected sqlite journal_mode=wal, got %q", mode)
		}
	}
	if err := applyDomainSchema(context.Background(), db.DialectSQLite, s.db); err != nil {
		return fmt.Errorf("initialize sqlite schema: %w", err)
	}
	if err := s.applySQLiteMigrations(s.upgrade.dataVersion, migrations); err != nil {
		return err
	}
	var hasQuotaTable bool
	if err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='quota_reservations')`).Scan(&hasQuotaTable); err != nil {
		return err
	}
	if hasQuotaTable {
		if _, err := s.db.Exec(hold.DeleteExpired, hold.Timestamp(time.Now())); err != nil {
			return fmt.Errorf("expire quota reservations: %w", err)
		}
	}
	return nil
}

// Dialect returns the active SQL dialect (defaulting to DialectSQLite).
func (s *SQLiteStore) Dialect() db.Dialect {
	if s == nil || s.dialect == "" {
		return db.DialectSQLite
	}
	return s.dialect
}

func (s *SQLiteStore) rebind(query string) string {
	return db.Rebind(s.Dialect(), query)
}

// SchemaVersion returns the migration version after checking the SQLite mirror (or schema_migrations on Postgres).
func (s *SQLiteStore) SchemaVersion() (int, error) {
	if s.Dialect() == db.DialectPostgres {
		n, err := db.MigrationVersion(context.Background(), s.readDB())
		return int(n), err
	}
	version, tracked, err := readSQLiteVersion(context.Background(), s.readDB())
	if err == nil && !tracked {
		return 0, errors.New("missing schema_migrations table")
	}
	return version, err
}

// DB exposes the underlying writer *sql.DB handle.
func (s *SQLiteStore) DB() *sql.DB {
	return s.db
}

// readDB returns the dedicated read-only pool on file-backed stores, falling
// back to the writer pool for in-memory databases or uninitialized test doubles.
func (s *SQLiteStore) readDB() *sql.DB {
	if s.roDB != nil {
		return s.roDB
	}
	return s.db
}

// JournalMode returns the active SQLite journal_mode pragma value (or "wal" on Postgres MVCC).
func (s *SQLiteStore) JournalMode() (string, error) {
	if s.Dialect() == db.DialectPostgres {
		return "wal", nil
	}
	var mode string
	if err := s.db.QueryRow("PRAGMA journal_mode;").Scan(&mode); err != nil {
		return "", err
	}
	return strings.ToLower(strings.TrimSpace(mode)), nil
}

// Close releases the database handles and the exclusive directory lock.
func (s *SQLiteStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed.Load() {
		return nil
	}
	s.closed.Store(true)
	var errs []error
	if s.exportDB != nil {
		if err := s.exportDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.roDB != nil && s.roDB != s.db {
		if err := s.roDB.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.db != nil {
		if err := s.db.Close(); err != nil {
			errs = append(errs, err)
		}
	}
	if s.lockFile != nil {
		_ = syscall.Flock(int(s.lockFile.Fd()), syscall.LOCK_UN)
		if err := s.lockFile.Close(); err != nil {
			errs = append(errs, err)
		}
		s.lockFile = nil
	}
	return errors.Join(errs...)
}

// WithReadTx 在 readDB() 上开启只读快照事务，不获取 SQLite 写锁或 PostgreSQL 全局写咨询锁。
func (s *SQLiteStore) WithReadTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s == nil || s.closed.Load() || s.readDB() == nil {
		return errors.New("sqlite store is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	opts := &sql.TxOptions{ReadOnly: true}
	if s.Dialect() == db.DialectPostgres {
		opts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := s.readDB().BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

// pgWriteLockKey serializes WithTx across replicas, matching SQLite's single writer:
// reservations read spend and insert holds in one transaction, which READ COMMITTED alone would over-release.
var pgWriteLockKey = db.AdvisoryLockKey("store_write", "global")

// WithTx runs fn inside a serialized write transaction: a process mutex on SQLite, a cluster-wide advisory lock on PostgreSQL.
// member_tx.go has the transactions that run beside each other on PostgreSQL.
func (s *SQLiteStore) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if isInsideWrite(ctx) {
		return errStoreLockHeld
	}
	if s.Dialect().IsSingleWriter() {
		s.mu.Lock()
		defer s.mu.Unlock()
	}
	return s.runTx(ctx, "SELECT pg_advisory_xact_lock($1)", fn)
}

// runTx runs fn in a transaction that first takes the store lock with lockSQL on PostgreSQL.
func (s *SQLiteStore) runTx(ctx context.Context, lockSQL string, fn func(*sql.Tx) error) error {
	if s.closed.Load() {
		return errors.New("sqlite store is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// Pin READ COMMITTED on PostgreSQL: under REPEATABLE READ the snapshot is fixed at the
	// first statement (the lock below), so a transaction that blocks on the lock would read
	// stale headroom after waking and over-release. READ COMMITTED re-snapshots per statement.
	var opts *sql.TxOptions
	if s.Dialect() == db.DialectPostgres {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback() // also after a panic in fn, which would keep the lock
	if s.Dialect() == db.DialectPostgres {
		if _, err := tx.ExecContext(ctx, lockSQL, pgWriteLockKey); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLiteStore) runTxWithLocks(ctx context.Context, ids []int64, exclusive []bool, fn func(*sql.Tx) error) error {
	if s.closed.Load() {
		return errors.New("sqlite store is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var opts *sql.TxOptions
	if s.Dialect() == db.DialectPostgres {
		opts = &sql.TxOptions{Isolation: sql.LevelReadCommitted}
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if s.Dialect() == db.DialectPostgres && len(ids) > 0 {
		// Preserve caller-supplied order: store lock first, member lock second.
		if _, err := tx.ExecContext(ctx, `SELECT CASE WHEN k.exclusive THEN pg_advisory_xact_lock(k.id) ELSE pg_advisory_xact_lock_shared(k.id) END
			FROM unnest($1::bigint[], $2::boolean[]) AS k(id, exclusive)`, ids, exclusive); err != nil {
			return err
		}
	}
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func randomHexID(numBytes int) string {
	b := make([]byte, numBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func formatTimeRFC3339Nano(t time.Time) string {
	if t.IsZero() {
		t = time.Now().UTC()
	}
	return t.UTC().Format(sqliteFixedTimeLayout)
}

func formatNullTime(t *time.Time) any {
	if t == nil || t.IsZero() {
		return nil
	}
	return t.UTC().Format(sqliteFixedTimeLayout)
}

func parseNullTime(raw sql.NullString) (*time.Time, error) {
	if !raw.Valid || raw.String == "" {
		return nil, nil
	}
	t, err := parseTimeFlexible(raw.String)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func parseTimeFlexible(raw string) (time.Time, error) {
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t, nil
	}
	return time.Parse(time.RFC3339, raw)
}

func nullStringPtr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	v := s.String
	return &v
}

func nullInt64Ptr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	val := v.Int64
	return &val
}

func nullIntPtr(v sql.NullInt64) *int {
	if !v.Valid {
		return nil
	}
	val := int(v.Int64)
	return &val
}

func boolToInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// InsertAttemptIntent persists a pre-egress attempt intent with status "pending"
// and NULL microdollars until SettleAttempt records the outcome.
func (s *SQLiteStore) InsertAttemptIntent(ctx context.Context, intent AttemptIntent) (string, error) {
	if intent.ID == "" {
		intent.ID = "att_" + randomHexID(8)
	}
	if intent.CreatedAt.IsZero() {
		intent.CreatedAt = time.Now().UTC()
	}
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := s.CheckSlotRevisionTx(ctx, tx, intent.RequestedModel, intent.SlotRevision); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO ledger_events (
				id, request_id, user_id, key_id, key_name, client, capability, plugin,
				channel_id, deployment_id, requested_model, slot_revision, session_key_hash, session_source, upstream_model, protocol,
				status, microdollars, price_source, cost_pending,
				principal_kind, billing_group_id, run_id, created_at, quota_exempt
			) VALUES (?, ?, ?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), ?, ?, 'pending', NULL, 'unknown', 1, ?, ?, ?, ?, ?)
		`),
			intent.ID, intent.RequestID, intent.UserID, intent.KeyID, intent.KeyName, intent.Client, intent.Capability, intent.Plugin,
			intent.ChannelID, intent.DeploymentID, intent.RequestedModel, intent.SlotRevision, intent.SessionKeyHash, intent.SessionSource, intent.UpstreamModel, intent.Protocol,
			intent.PrincipalKind, intent.BillingGroupID, intent.RunID, formatTimeRFC3339Nano(intent.CreatedAt), boolToInt(intent.QuotaExempt),
		)
		return err
	})
	if err != nil {
		return "", err
	}
	return intent.ID, nil
}

// SettleAttempt synchronously settles a previously inserted pending attempt intent.
// Unknown costs remain NULL (INV-03), recorded token counts never accept negative values (INV-04),
// and already settled rows reject re-settlement with ErrAttemptAlreadySettled.
func (s *SQLiteStore) SettleAttempt(ctx context.Context, settlement AttemptSettlement) error {
	if settlement.ID == "" {
		return ErrNotFound
	}
	if settlement.Status == "pending" {
		return errors.New("settlement status cannot remain pending")
	}
	if settlement.Status == "" {
		settlement.Status = "error"
	}
	if settlement.SettledAt.IsZero() {
		settlement.SettledAt = time.Now().UTC()
	}
	if settlement.DimsJSON == "" {
		settlement.DimsJSON = "[]"
	}
	if settlement.AttemptsJSON == "" {
		settlement.AttemptsJSON = "[]"
	}
	if settlement.SkippedJSON == "" {
		settlement.SkippedJSON = "[]"
	}
	microIn := settlement.Microdollars
	if microIn == nil && settlement.SettledCostMicros > 0 && !settlement.CostPending {
		v := settlement.SettledCostMicros
		microIn = &v
	}
	amount, currency, priceSource, costPending := cost.Resolve(settlement.Status, microIn, settlement.Currency, settlement.PriceSource, settlement.CostPending)
	billedTier := strings.TrimSpace(settlement.BilledServiceTier)
	if billedTier == "" {
		billedTier = "standard"
	}
	nativeCur := strings.ToUpper(strings.TrimSpace(settlement.NativeCurrency))
	if nativeCur == "" {
		if currency != "" {
			nativeCur = currency
		} else {
			nativeCur = "USD"
		}
	}
	fxBps := settlement.FXRateBps
	if fxBps <= 0 {
		fxBps = 10000
	}
	orgBps := settlement.OrgShareBps
	if orgBps <= 0 && !settlement.ExplicitZeroOrgShare {
		orgBps = 10000
	}
	nativeMicros := settlement.NativeCostMicros
	if nativeMicros == 0 && amount != nil && !costPending {
		nativeMicros = *amount
	}
	settledMicros := settlement.SettledCostMicros
	if settledMicros == 0 && amount != nil && !costPending {
		settledMicros = *amount
	}

	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var curStatus, curUserID, curCapability, curCreatedRaw string
		var curQuotaExempt int
		var curIn, curOut, curCacheRead, curCacheWrite sql.NullInt64
		err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT user_id, created_at, quota_exempt, capability, status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens
			FROM ledger_events WHERE id = ?
		`), settlement.ID).Scan(&curUserID, &curCreatedRaw, &curQuotaExempt, &curCapability, &curStatus, &curIn, &curOut, &curCacheRead, &curCacheWrite)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if curStatus != "pending" {
			return ErrAttemptAlreadySettled
		}

		inTok := monotonicTokenCount(curIn, settlement.InputTokens)
		outTok := monotonicTokenCount(curOut, settlement.OutputTokens)
		crTok := monotonicTokenCount(curCacheRead, settlement.CacheReadTokens)
		cwTok := monotonicTokenCount(curCacheWrite, settlement.CacheWriteTokens)

		_, err = tx.ExecContext(ctx, s.rebind(`
			UPDATE ledger_events
			SET status = ?,
			    http_status = ?,
			    input_tokens = ?,
			    output_tokens = ?,
			    cache_read_tokens = ?,
			    cache_write_tokens = ?,
			    microdollars = ?,
			    currency = ?,
			    price_source = ?,
			    cost_pending = ?,
			    cost_estimated = ?,
			    latency_ms = ?,
			    error_code = ?,
			    dims_json = ?,
			    attempts_json = ?,
			    skipped_json = ?,
			    settled_at = ?,
			    pricing_version = ?,
			    billed_service_tier = ?,
			    context_tier_applied = ?,
			    native_currency = ?,
			    native_cost_micros = ?,
			    fx_rate_bps = ?,
			    settled_cost_micros = ?,
			    org_share_bps = ?
			WHERE id = ?
		`),
			settlement.Status, settlement.HTTPStatus,
			inTok, outTok, crTok, cwTok,
			amount, currency, priceSource, boolToInt(costPending), boolToInt(settlement.CostEstimated && !costPending),
			settlement.LatencyMS, settlement.ErrorCode,
			settlement.DimsJSON, settlement.AttemptsJSON, settlement.SkippedJSON,
			formatTimeRFC3339Nano(settlement.SettledAt),
			settlement.PricingVersion, billedTier, settlement.ContextTierApplied,
			nativeCur, nativeMicros, fxBps, settledMicros, orgBps,
			settlement.ID,
		)
		if err != nil {
			return err
		}
		if curUserID != "" && amount != nil && !costPending && curQuotaExempt == 0 &&
			priceSource != "unknown" && settlement.Status != "denied" && settlement.Status != "unknown" && settlement.Status != "pending" &&
			!strings.HasPrefix(curCapability, "channel:probe/") && currency != "" {
			if createdAt, perr := parseTimeFlexible(curCreatedRaw); perr == nil && !createdAt.IsZero() {
				bucket := formatTimeRFC3339Nano(createdAt.UTC().Truncate(time.Hour))
				if _, rerr := tx.ExecContext(ctx, s.rebind(`
					INSERT INTO usage_window_rollups (scope_kind, scope_id, bucket_start, currency, settled_micros, request_count)
					VALUES (?, ?, ?, ?, ?, 1)
					ON CONFLICT (scope_kind, scope_id, bucket_start, currency) DO UPDATE SET
						settled_micros = CASE WHEN usage_window_rollups.settled_micros < 0 OR usage_window_rollups.settled_micros <> CAST(usage_window_rollups.settled_micros AS BIGINT)
							THEN usage_window_rollups.settled_micros -- a damaged total must stay visible
							ELSE usage_window_rollups.settled_micros + excluded.settled_micros END,
						request_count = usage_window_rollups.request_count + 1
				`), "user", curUserID, bucket, currency, *amount); rerr != nil {
					return rerr
				}
			}
		}
		return s.DeductReservation(ctx, tx, settlement.ID)
	})
}

// DeductReservation ends or shortens a hold by the outcome recorded in the same transaction.
func (s *SQLiteStore) DeductReservation(ctx context.Context, tx *sql.Tx, attemptID string) error {
	expired, args := hold.DeleteExpired, []any{hold.Timestamp(time.Now())}
	if s.Dialect() == db.DialectPostgres {
		// Other members reserve at the same time, so only this one's holds are cleaned up.
		expired, args = hold.DeleteExpiredOf+`(SELECT user_id FROM ledger_events WHERE id = ?)`, append(args, attemptID)
	}
	if _, err := tx.ExecContext(ctx, s.rebind(expired), args...); err != nil {
		return err
	}
	return hold.End(ctx, tx, s.rebind, attemptID)
}

// DeductSettledReservation prunes expired holds and applies an already-returned
// settlement outcome without re-reading ledger_events.
func (s *SQLiteStore) DeductSettledReservation(ctx context.Context, tx *sql.Tx, o hold.SettledOutcome) error {
	return hold.EndSettled(ctx, tx, s.rebind, s.Dialect() == db.DialectPostgres, time.Now(), o)
}

func monotonicTokenCount(cur sql.NullInt64, next *int64) *int64 {
	if next == nil || *next < 0 {
		return nullInt64Ptr(cur)
	}
	v := *next
	if cur.Valid && cur.Int64 > v {
		v = cur.Int64
	}
	return &v
}

// QueryUsageHistory lists ledger events matching filter, newest first.
func (s *SQLiteStore) QueryUsageHistory(ctx context.Context, filter UsageFilter) ([]LedgerEvent, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return nil, errors.New("sqlite store is closed")
	}

	var out []LedgerEvent
	err := walkUsageHistory(ctx, s.Dialect(), s.readDB(), filter, historyRead{}, func(ev LedgerEvent) error {
		out = append(out, ev)
		return nil
	})
	return out, err
}

// VisitExportRows visits one ordered snapshot. The file-backed reader never occupies
// the writer connection or the store mutex while the consumer writes its response.
func (s *SQLiteStore) VisitExportRows(ctx context.Context, filter UsageFilter, visit func(LedgerEvent) error) error {
	pool := s.exportDB
	if pool == nil {
		pool = s.db
	} // Isolated in-memory test database.
	return walkUsageHistory(ctx, s.Dialect(), pool, filter, historyRead{export: true}, visit)
}

// VisitAttemptRows 在并发只读连接池上流式读取单语句快照，不占用导出连接或写锁。
func (s *SQLiteStore) VisitAttemptRows(ctx context.Context, from, to time.Time, visit func(string, string, []byte) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return errors.New("sqlite store is closed")
	}
	orderTie := "rowid DESC"
	if s.Dialect() == db.DialectPostgres {
		orderTie = "id DESC"
	}
	rows, err := s.readDB().QueryContext(ctx, s.rebind(`SELECT created_at, request_id, attempts_json FROM ledger_events
		WHERE created_at >= ? AND created_at < ? AND attempts_json NOT IN ('[]', 'null')
		ORDER BY created_at DESC, `+orderTie), formatTimeRFC3339Nano(from), formatTimeRFC3339Nano(to))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var at, requestID string
		var attempts sql.RawBytes
		if err := rows.Scan(&at, &requestID, &attempts); err != nil {
			return err
		}
		if err := visit(at, requestID, attempts); err != nil {
			return err
		}
	}
	return rows.Err()
}

// VisitStatsRows streams lightweight model stats and attempt columns in newest-first order without loading raw_json.
func (s *SQLiteStore) VisitStatsRows(
	ctx context.Context,
	from, to time.Time,
	visit func(rawTime, requestID, capability, channelID, deploymentID, plugin, upstreamModel, status string, micro *int64, currency, priceSource string, costPending bool, errorCode string, rawAttempts []byte) error,
) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return errors.New("sqlite store is closed")
	}
	orderTie := "rowid DESC"
	if s.Dialect() == db.DialectPostgres {
		orderTie = "id DESC"
	}
	rows, err := s.readDB().QueryContext(ctx, s.rebind(`
		SELECT created_at, request_id, capability, channel_id, deployment_id, plugin, upstream_model,
		       status, microdollars, currency, price_source, cost_pending, error_code, attempts_json
		FROM ledger_events
		WHERE created_at >= ? AND created_at < ?
		  AND (
		    attempts_json NOT IN ('[]', 'null')
		    OR capability LIKE 'model:%'
		  )
		ORDER BY created_at DESC, `+orderTie), formatTimeRFC3339Nano(from), formatTimeRFC3339Nano(to))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			at, reqID, capName, channelID, depID, plugin, upstreamModel, status, currency, priceSource, errorCode string
			micro                                                                                                 sql.NullInt64
			costPendingInt                                                                                        int
			rawAttempts                                                                                           sql.RawBytes
		)
		if err := rows.Scan(
			&at, &reqID, &capName, &channelID, &depID, &plugin, &upstreamModel,
			&status, &micro, &currency, &priceSource, &costPendingInt, &errorCode, &rawAttempts,
		); err != nil {
			return err
		}
		var microPtr *int64
		if micro.Valid {
			v := micro.Int64
			microPtr = &v
		}
		if err := visit(at, reqID, capName, channelID, depID, plugin, upstreamModel, status, microPtr, currency, priceSource, costPendingInt != 0, errorCode, rawAttempts); err != nil {
			return err
		}
	}
	return rows.Err()
}

// Only a model or a search can make a task pausable. Show other supported
// calls with an exact task marker, without adding them to inferred windows.
const sessionStepSQL = "(" + sessionCapabilitySQL + ` OR (session_key_hash IS NOT NULL AND (
 capability='tool:image-generation' OR
 substr(capability,1,4)='mcp:' AND length(capability)>4 OR
 substr(capability,1,6)='skill:' AND length(capability)>6)))`

// VisitSessionRows streams task steps in chronological order from one
// snapshot. A user filter always means the human member, never their services.
// Limit applies to groups in the caller, never to the underlying requests.
func (s *SQLiteStore) VisitSessionRows(ctx context.Context, filter UsageFilter, hash string, unmarked bool, visit func(LedgerEvent) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return errors.New("sqlite store is closed")
	}
	return walkUsageHistory(ctx, s.Dialect(), s.readDB(), filter, historyRead{sessions: true, hash: hash, unmarked: unmarked}, visit)
}

type historyRead struct {
	export, sessions, unmarked bool
	hash                       string
}

func usageHistoryQuery(filter UsageFilter, mode historyRead) (string, []any) {
	return usageHistoryQueryForDialect(db.DialectSQLite, filter, mode)
}

func usageHistoryQueryForDialect(d db.Dialect, filter UsageFilter, mode historyRead) (string, []any) {
	var conds []string
	var args []any
	if filter.UserID != "" {
		conds = append(conds, "user_id = ?")
		args = append(args, filter.UserID)
	}
	if filter.RequestID != "" {
		conds = append(conds, "request_id = ?")
		args = append(args, filter.RequestID)
	}
	if filter.Capability != "" {
		conds = append(conds, "capability LIKE ?")
		args = append(args, "%"+filter.Capability+"%")
	}
	if filter.Status != "" {
		conds = append(conds, "status = ?")
		args = append(args, filter.Status)
	}
	if filter.BillingGroupID != "" {
		conds = append(conds, "billing_group_id = ?")
		args = append(args, filter.BillingGroupID)
	}
	if filter.RunID != "" {
		conds = append(conds, "run_id = ?")
		args = append(args, filter.RunID)
	}
	if !filter.From.IsZero() {
		conds = append(conds, "created_at >= ?")
		args = append(args, formatTimeRFC3339Nano(filter.From))
	}
	if !filter.To.IsZero() {
		conds = append(conds, "created_at < ?")
		args = append(args, formatTimeRFC3339Nano(filter.To))
	}
	// Every reader needs the calls and the skipped providers: the skipped ones can
	// hold the only proof that nothing was sent, and so that nothing is billed.
	historyJSON := "attempts_json, skipped_json"
	if mode.sessions {
		conds = append(conds, sessionStepSQL)
		if filter.UserID != "" {
			conds = append(conds, "COALESCE(principal_kind, '') IN ('', 'human')")
		}
		if !filter.ActiveSince.IsZero() && filter.UserID != "" {
			// Separate the recent time range from long-lived pending attempts.
			// Otherwise SQLite walks this member's entire history twice.
			const marked = "session_key_hash IS NOT NULL AND " + sessionStepSQL + " AND COALESCE(principal_kind, '') IN ('', 'human') AND user_id = ?"
			recent := "SELECT session_key_hash FROM ledger_events WHERE " + marked + " AND created_at >= ?"
			pendingIdx := " INDEXED BY idx_ledger_events_status"
			if d == db.DialectPostgres {
				pendingIdx = ""
			}
			pending := "SELECT session_key_hash FROM ledger_events" + pendingIdx + " WHERE " + marked + " AND status = 'pending'"
			args = append(args, filter.UserID, formatTimeRFC3339Nano(filter.ActiveSince))
			if !filter.To.IsZero() {
				recent += " AND created_at < ?"
				args = append(args, formatTimeRFC3339Nano(filter.To))
			}
			args = append(args, filter.UserID)
			if !filter.To.IsZero() {
				pending += " AND created_at < ?"
				args = append(args, formatTimeRFC3339Nano(filter.To))
			}
			conds = append(conds, "session_key_hash IS NOT NULL AND session_key_hash IN ("+recent+" UNION ALL "+pending+")")
		} else if !filter.ActiveSince.IsZero() {
			// The activity check and the historical rows belong to one snapshot.
			// A completed call with an unresolved bill is not an open intent.
			active := "session_key_hash IS NOT NULL AND " + sessionStepSQL + " AND (created_at >= ? OR status = 'pending')"
			args = append(args, formatTimeRFC3339Nano(filter.ActiveSince))
			if !filter.To.IsZero() {
				active += " AND created_at < ?"
				args = append(args, formatTimeRFC3339Nano(filter.To))
			}
			conds = append(conds, "(user_id,session_key_hash) IN (SELECT user_id,session_key_hash FROM ledger_events WHERE "+active+")")
		}
		if mode.hash != "" {
			conds = append(conds, "session_key_hash = ?")
			args = append(args, mode.hash)
		} else if !mode.unmarked {
			conds = append(conds, "session_key_hash IS NOT NULL")
		}
	} else if mode.export {
		// A settled row, including a zero marginal amount, still needs its
		// original attempts to identify the subscription for the export.
		attempts := "attempts_json"
		if !filter.FundingEvidence {
			attempts = "CASE WHEN status = 'ok' AND cost_pending = 0 AND currency = 'USD' AND microdollars >= 0 AND price_source <> 'unknown' THEN '' ELSE attempts_json END"
		}
		historyJSON = attempts + ", CASE WHEN status = 'ok' THEN '' ELSE skipped_json END"
	}
	q := `
		SELECT id, request_id, user_id, key_id, key_name, COALESCE(client, ''), capability, plugin,
		       channel_id, deployment_id, requested_model, slot_revision, COALESCE(session_key_hash, ''), COALESCE(session_source, ''), upstream_model, protocol,
		       status, http_status, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens,
		       microdollars, currency, price_source, cost_pending, cost_estimated, latency_ms, error_code,
		       dims_json, ` + historyJSON + `,
		       principal_kind, billing_group_id, run_id, created_at, settled_at, quota_exempt,
		       COALESCE(pricing_version, ''), COALESCE(billed_service_tier, 'standard'), COALESCE(context_tier_applied, 0),
		       COALESCE(native_currency, 'USD'), COALESCE(native_cost_micros, 0), COALESCE(fx_rate_bps, 10000),
		       COALESCE(settled_cost_micros, 0), COALESCE(org_share_bps, 10000)
		FROM ledger_events`
	if d == db.DialectSQLite && mode.sessions && !filter.ActiveSince.IsZero() && filter.UserID != "" {
		q += " INDEXED BY idx_ledger_user_session"
	}
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	if mode.sessions {
		q += " ORDER BY created_at, id"
	} else {
		q += " ORDER BY created_at DESC, id DESC"
	}
	if !mode.export && !mode.sessions {
		limit := filter.Limit
		if limit <= 0 {
			limit = 500
		}
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return q, args
}

func walkUsageHistory(ctx context.Context, d db.Dialect, pool *sql.DB, filter UsageFilter, mode historyRead, visit func(LedgerEvent) error) error {
	q, args := usageHistoryQueryForDialect(d, filter, mode)
	rows, err := pool.QueryContext(ctx, db.Rebind(d, q), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			ev                                             LedgerEvent
			httpStatus                                     sql.NullInt64
			inTok, outTok, crTok, cwTok, micro             sql.NullInt64
			costPending                                    int
			pKind, billingGroupID, runID, created, settled sql.NullString
		)
		if err := rows.Scan(
			&ev.ID, &ev.RequestID, &ev.UserID, &ev.KeyID, &ev.KeyName, &ev.Client, &ev.Capability, &ev.Plugin,
			&ev.ChannelID, &ev.DeploymentID, &ev.RequestedModel, &ev.SlotRevision, &ev.SessionKeyHash, &ev.SessionSource, &ev.UpstreamModel, &ev.Protocol,
			&ev.Status, &httpStatus, &inTok, &outTok, &crTok, &cwTok,
			&micro, &ev.Currency, &ev.PriceSource, &costPending, &ev.CostEstimated, &ev.LatencyMS, &ev.ErrorCode,
			&ev.DimsJSON, &ev.AttemptsJSON, &ev.SkippedJSON,
			&pKind, &billingGroupID, &runID, &created, &settled, &ev.QuotaExempt,
			&ev.PricingVersion, &ev.BilledServiceTier, &ev.ContextTierApplied,
			&ev.NativeCurrency, &ev.NativeCostMicros, &ev.FXRateBps,
			&ev.SettledCostMicros, &ev.OrgShareBps,
		); err != nil {
			return err
		}
		ev.HTTPStatus = nullIntPtr(httpStatus)
		ev.InputTokens = nullInt64Ptr(inTok)
		ev.OutputTokens = nullInt64Ptr(outTok)
		ev.CacheReadTokens = nullInt64Ptr(crTok)
		ev.CacheWriteTokens = nullInt64Ptr(cwTok)
		ev.Microdollars = nullInt64Ptr(micro)
		ev.CostPending = costPending != 0
		if ev.CostEstimated {
			_, _, _, pending := cost.Resolve(ev.Status, ev.Microdollars, ev.Currency, ev.PriceSource, ev.CostPending)
			ev.CostEstimated = ev.Status != "pending" && !pending
		}
		ev.PrincipalKind = nullStringPtr(pKind)
		ev.BillingGroupID = nullStringPtr(billingGroupID)
		ev.RunID = nullStringPtr(runID)
		if created.Valid && created.String != "" {
			if t, err := parseTimeFlexible(created.String); err == nil {
				ev.CreatedAt = t
			}
		}
		if st, err := parseNullTime(settled); err == nil {
			ev.SettledAt = st
		}
		if err := visit(ev); err != nil {
			return err
		}
	}
	return rows.Err()
}

// InsertAuditEvent writes an audit event in its own transaction.
func (s *SQLiteStore) InsertAuditEvent(ctx context.Context, ev AuditEvent) (string, error) {
	var id string
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		id, err = s.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	return id, err
}

// InsertAuditEventTx appends an audit event inside an existing transaction so
// configuration writes and audit logs commit or roll back atomically (INV-18).
func (s *SQLiteStore) InsertAuditEventTx(ctx context.Context, tx *sql.Tx, ev AuditEvent) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ev.ID == "" {
		ev.ID = "aud_" + randomHexID(8)
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now().UTC()
	}
	fields := ev.ChangedFields
	if fields == nil {
		fields = []string{}
	}
	fieldsJSON, err := json.Marshal(fields)
	if err != nil {
		return "", err
	}
	summary, err := encodeAuditSummary(ev)
	if err != nil {
		return "", err
	}
	_, err = tx.ExecContext(ctx, s.rebind(`
		INSERT INTO audit_events (
			id, request_id, actor, auth_method, action,
			target_kind, target_id, changed_fields, summary,
			principal_kind, billing_group_id, run_id, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`),
		ev.ID, ev.RequestID, ev.Actor, ev.AuthMethod, ev.Action,
		ev.TargetKind, ev.TargetID, string(fieldsJSON), summary,
		ev.PrincipalKind, ev.BillingGroupID, ev.RunID, formatTimeRFC3339Nano(ev.CreatedAt),
	)
	if err != nil {
		return "", err
	}
	return ev.ID, nil
}

func auditWhere(query AuditQuery) ([]string, []any) {
	var conds []string
	var args []any
	if query.Actor != "" {
		conds = append(conds, "actor = ?")
		args = append(args, query.Actor)
	}
	if query.Action != "" {
		conds = append(conds, "action = ?")
		args = append(args, query.Action)
	}
	if query.TargetKind != "" {
		kinds := strings.Split(query.TargetKind, ",")
		conds = append(conds, "target_kind IN (?"+strings.Repeat(",?", len(kinds)-1)+")")
		for _, kind := range kinds {
			args = append(args, strings.TrimSpace(kind))
		}
	}
	if query.TargetID != "" {
		conds = append(conds, "target_id = ?")
		args = append(args, query.TargetID)
	}
	if query.RequestID != "" {
		conds = append(conds, "request_id = ?")
		args = append(args, query.RequestID)
	}
	if !query.From.IsZero() {
		conds = append(conds, "created_at >= ?")
		args = append(args, formatTimeRFC3339Nano(query.From))
	}
	if !query.To.IsZero() {
		conds = append(conds, "created_at < ?")
		args = append(args, formatTimeRFC3339Nano(query.To))
	}
	return conds, args
}

// CountAuditEvents returns the total number of audit events matching query.
func (s *SQLiteStore) CountAuditEvents(ctx context.Context, query AuditQuery) (int, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return 0, errors.New("sqlite store is closed")
	}
	conds, args := auditWhere(query)
	q := `SELECT COUNT(*) FROM audit_events`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	var count int
	if err := s.readDB().QueryRowContext(ctx, s.rebind(q), args...).Scan(&count); err != nil {
		return 0, err
	}
	return count, nil
}

// QueryAuditEvents returns audit events matching query, newest first.
func (s *SQLiteStore) QueryAuditEvents(ctx context.Context, query AuditQuery) ([]AuditEvent, error) {
	if query.Limit <= 0 {
		query.Limit = 200
	}
	var out []AuditEvent
	err := s.EachAuditEvent(ctx, query, func(ev AuditEvent) { out = append(out, ev) })
	return out, err
}

// EachAuditEvent visits the audit events matching query, newest first. Without
// a limit it visits all of them.
func (s *SQLiteStore) EachAuditEvent(ctx context.Context, query AuditQuery, visit func(AuditEvent)) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return errors.New("sqlite store is closed")
	}

	conds, args := auditWhere(query)
	q := `
		SELECT id, request_id, actor, auth_method, action,
		       target_kind, target_id, changed_fields, summary,
		       principal_kind, billing_group_id, run_id, created_at
		FROM audit_events`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC, id DESC"
	if query.Limit > 0 {
		q += " LIMIT ? OFFSET ?"
		args = append(args, query.Limit, max(query.Offset, 0))
	}

	rows, err := s.readDB().QueryContext(ctx, s.rebind(q), args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var (
			ev                                    AuditEvent
			fieldsRaw                             string
			pKind, billingGroupID, runID, created sql.NullString
		)
		if err := rows.Scan(
			&ev.ID, &ev.RequestID, &ev.Actor, &ev.AuthMethod, &ev.Action,
			&ev.TargetKind, &ev.TargetID, &fieldsRaw, &ev.Summary,
			&pKind, &billingGroupID, &runID, &created,
		); err != nil {
			return err
		}
		if fieldsRaw != "" {
			_ = json.Unmarshal([]byte(fieldsRaw), &ev.ChangedFields)
		}
		decodeAuditSummary(&ev)
		ev.PrincipalKind = nullStringPtr(pKind)
		ev.BillingGroupID = nullStringPtr(billingGroupID)
		ev.RunID = nullStringPtr(runID)
		if created.Valid && created.String != "" {
			if t, err := parseTimeFlexible(created.String); err == nil {
				ev.CreatedAt = t
			}
		}
		visit(ev)
	}
	return rows.Err()
}

// UpsertChannel inserts or updates a channel and its deployments atomically.
func (s *SQLiteStore) UpsertChannel(ctx context.Context, ch ChannelRecord) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := s.UpsertChannelTx(ctx, tx, ch); err != nil {
			return err
		}
		return bumpConfigWatermarkTx(ctx, tx)
	})
}

// UpsertChannelTx inserts or updates a channel and its deployments inside tx so callers
// (e.g. W2B) can write configuration changes and audit events atomically (INV-18).
func (s *SQLiteStore) UpsertChannelTx(ctx context.Context, tx *sql.Tx, ch ChannelRecord) error {
	return upsertChannelDialectTx(ctx, s.Dialect(), tx, ch)
}

func upsertChannelDialectTx(ctx context.Context, dialect db.Dialect, tx *sql.Tx, ch ChannelRecord) error {
	now := time.Now().UTC()
	if ch.CreatedAt.IsZero() {
		ch.CreatedAt = now
	}
	if ch.UpdatedAt.IsZero() {
		ch.UpdatedAt = now
	}
	if ch.Weight == 0 {
		ch.Weight = 1
	}
	if ch.Revision == 0 {
		ch.Revision = 1
	}
	defaultGroups := ch.DefaultGroups
	if defaultGroups == nil {
		defaultGroups = []string{}
	}
	groupsJSON, err := json.Marshal(defaultGroups)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, db.Rebind(dialect, `
		INSERT INTO channels (
			id, name, icon, base_url, credential_env,
			sealed_secret, secret_masked_hint, secret_key_version, secret_updated_at,
			proxy, rate_card_id, weight, soft_budget_microdollars,
			revision, archived_at, created_at, updated_at,
			default_groups_json, auto_sync, sync_state_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			icon = excluded.icon,
			base_url = excluded.base_url,
			credential_env = excluded.credential_env,
			sealed_secret = excluded.sealed_secret,
			secret_masked_hint = excluded.secret_masked_hint,
			secret_key_version = excluded.secret_key_version,
			secret_updated_at = excluded.secret_updated_at,
			proxy = excluded.proxy,
			rate_card_id = excluded.rate_card_id,
			weight = excluded.weight,
			soft_budget_microdollars = excluded.soft_budget_microdollars,
			revision = excluded.revision,
			archived_at = excluded.archived_at,
			updated_at = excluded.updated_at,
			default_groups_json = excluded.default_groups_json,
			auto_sync = excluded.auto_sync,
			sync_state_json = excluded.sync_state_json
	`),
		ch.ID, ch.Name, ch.Icon, ch.BaseURL, ch.CredentialEnv,
		ch.SealedSecret, ch.SecretMaskedHint, ch.SecretKeyVersion, formatNullTime(ch.SecretUpdatedAt),
		ch.Proxy, ch.RateCardID, ch.Weight, ch.SoftBudgetMicrodollars,
		int64(ch.Revision), formatNullTime(ch.ArchivedAt),
		formatTimeRFC3339Nano(ch.CreatedAt), formatTimeRFC3339Nano(ch.UpdatedAt),
		string(groupsJSON), boolToInt(ch.AutoSync), ch.SyncStateJSON,
	)
	if err != nil {
		return err
	}
	if ch.ProviderID != "" {
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
			INSERT INTO channel_providers (channel_id, provider_id) VALUES (?, ?)
			ON CONFLICT(channel_id) DO UPDATE SET provider_id = excluded.provider_id
		`), ch.ID, ch.ProviderID); err != nil {
			return err
		}
	}
	bMode := strings.TrimSpace(ch.BillingMode)
	if bMode == "" {
		bMode = "paygo"
	}
	bFactor := int64(10000)
	if ch.CostFactorBPS != nil {
		bFactor = *ch.CostFactorBPS
	}
	bCur := strings.ToUpper(strings.TrimSpace(ch.PreferredCurrency))
	if bMode != "paygo" || ch.CostFactorBPS != nil || bCur != "" {
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
			INSERT INTO channel_billing_policies (channel_id, billing_mode, cost_factor_bps, preferred_currency)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(channel_id) DO UPDATE SET
				billing_mode = excluded.billing_mode,
				cost_factor_bps = excluded.cost_factor_bps,
				preferred_currency = excluded.preferred_currency
		`), ch.ID, bMode, bFactor, bCur); err != nil {
			return err
		}
	} else {
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `DELETE FROM channel_billing_policies WHERE channel_id = ?`), ch.ID); err != nil {
			return err
		}
	}
	if ch.OfficialCurrency != "" {
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
			INSERT INTO channel_official_pricing (channel_id, currency, rate_micros) VALUES (?, ?, ?)
			ON CONFLICT(channel_id) DO UPDATE SET currency = excluded.currency, rate_micros = excluded.rate_micros
		`), ch.ID, ch.OfficialCurrency, ch.OfficialRateMicros); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `DELETE FROM channel_official_pricing WHERE channel_id = ?`), ch.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `DELETE FROM channel_disabled_at WHERE channel_id = ?`), ch.ID); err != nil {
		return err
	}
	for model, at := range ch.DisabledSince {
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `INSERT INTO channel_disabled_at (channel_id, public_model, disabled_at) VALUES (?, ?, ?)`), ch.ID, model, formatTimeRFC3339Nano(at)); err != nil {
			return err
		}
	}
	for _, d := range ch.Deployments {
		if d.ChannelID == "" {
			d.ChannelID = ch.ID
		}
		if d.CreatedAt.IsZero() {
			d.CreatedAt = ch.CreatedAt
		}
		if d.UpdatedAt.IsZero() {
			d.UpdatedAt = ch.UpdatedAt
		}
		if d.Weight == 0 {
			d.Weight = 1
		}
		if d.Revision == 0 {
			d.Revision = 1
		}
		mods := d.InputModalities
		if mods == nil {
			mods = []string{}
		}
		modsJSON, err := json.Marshal(mods)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
			INSERT INTO deployments (
				id, channel_id, name, protocol, public_model, upstream_model, base_path,
				priority, weight, input_modalities_json, rate_card_id, soft_budget_microdollars,
				enabled, revision, archived_at, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				channel_id = excluded.channel_id,
				name = excluded.name,
				protocol = excluded.protocol,
				public_model = excluded.public_model,
				upstream_model = excluded.upstream_model,
				base_path = excluded.base_path,
				priority = excluded.priority,
				weight = excluded.weight,
				input_modalities_json = excluded.input_modalities_json,
				rate_card_id = excluded.rate_card_id,
				soft_budget_microdollars = excluded.soft_budget_microdollars,
				enabled = excluded.enabled,
				revision = excluded.revision,
				archived_at = excluded.archived_at,
				updated_at = excluded.updated_at
		`),
			d.ID, d.ChannelID, d.Name, d.Protocol, d.PublicModel, d.UpstreamModel, d.BasePath,
			d.Priority, d.Weight, string(modsJSON), d.RateCardID, d.SoftBudgetMicrodollars,
			boolToInt(d.Enabled), int64(d.Revision), formatNullTime(d.ArchivedAt),
			formatTimeRFC3339Nano(d.CreatedAt), formatTimeRFC3339Nano(d.UpdatedAt),
		); err != nil {
			return err
		}
		if bm := strings.TrimSpace(d.BaseModel); bm != "" {
			if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
				INSERT INTO deployment_base_models (deployment_id, base_model)
				VALUES (?, ?)
				ON CONFLICT(deployment_id) DO UPDATE SET base_model = excluded.base_model
			`), d.ID, bm); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `DELETE FROM deployment_base_models WHERE deployment_id = ?`), d.ID); err != nil {
				return err
			}
		}
		if !d.PriceOpen {
			if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
				INSERT INTO deployment_official_prices (deployment_id, list, model, upstream_model, base_model)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(deployment_id) DO UPDATE SET list = excluded.list, model = excluded.model,
					upstream_model = excluded.upstream_model, base_model = excluded.base_model
			`), d.ID, d.OfficialList, d.OfficialModel, d.UpstreamModel, strings.TrimSpace(d.BaseModel)); err != nil {
				return err
			}
		}
		offWrite := `DELETE FROM deployments_off_with_supplier WHERE deployment_id = ?`
		if d.OffWithSupplier {
			offWrite = `INSERT INTO deployments_off_with_supplier (deployment_id) VALUES (?) ON CONFLICT(deployment_id) DO NOTHING`
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, offWrite), d.ID); err != nil {
			return err
		}
		everWrite := `DELETE FROM deployments_ever_enabled WHERE deployment_id = ?`
		if d.EverEnabled || d.Enabled {
			everWrite = `INSERT INTO deployments_ever_enabled (deployment_id) VALUES (?) ON CONFLICT(deployment_id) DO NOTHING`
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(dialect, everWrite), d.ID); err != nil {
			return err
		}
		switch {
		case d.Enabled:
			if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `DELETE FROM deployments_disabled_at WHERE deployment_id = ?`), d.ID); err != nil {
				return err
			}
		case d.DisabledAt != nil && !d.DisabledAt.IsZero():
			if _, err := tx.ExecContext(ctx, db.Rebind(dialect, `
				INSERT INTO deployments_disabled_at (deployment_id, disabled_at) VALUES (?, ?)
				ON CONFLICT(deployment_id) DO UPDATE SET disabled_at = excluded.disabled_at
			`), d.ID, formatTimeRFC3339Nano(*d.DisabledAt)); err != nil {
				return err
			}
		}
	}
	return nil
}

// UpdateChannelSyncState persists a refreshed upstream snapshot without advancing
// the configuration revision, guarded by compare-and-set on the current revision.
// The audit record commits in the same transaction; a stale revision writes nothing.
func (s *SQLiteStore) UpdateChannelSyncState(ctx context.Context, id string, revision uint64, syncStateJSON *string, ev AuditEvent, expected ...*string) (bool, error) {
	applied := false
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		query := `UPDATE channels SET sync_state_json = ?, updated_at = ? WHERE id = ? AND revision = ?`
		args := []any{syncStateJSON, formatTimeRFC3339Nano(time.Now().UTC()), id, int64(revision)}
		// A refresh or a review can change the snapshot without a revision bump.
		if len(expected) > 0 {
			if expected[0] == nil {
				query += " AND sync_state_json IS NULL"
			} else {
				query += " AND sync_state_json = ?"
				args = append(args, *expected[0])
			}
		}
		res, err := tx.ExecContext(ctx, s.rebind(query), args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		if _, err := s.InsertAuditEventTx(ctx, tx, ev); err != nil {
			return err
		}
		applied = true
		return bumpConfigWatermarkTx(ctx, tx) // the list can hold prices
	})
	return applied, err
}

// ListChannels loads all persisted channels along with their deployments.
func (s *SQLiteStore) ListChannels(ctx context.Context) ([]ChannelRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return nil, errors.New("sqlite store is closed")
	}
	tx, err := s.readDB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	cRows, err := tx.QueryContext(ctx, `
		SELECT c.id, COALESCE(p.provider_id, ''), name, icon, base_url, credential_env,
		       sealed_secret, secret_masked_hint, secret_key_version, secret_updated_at,
		       proxy, rate_card_id, weight, soft_budget_microdollars,
		       revision, archived_at, created_at, updated_at,
		       default_groups_json, auto_sync, sync_state_json,
		       COALESCE(bp.billing_mode, ''), bp.cost_factor_bps, COALESCE(bp.preferred_currency, ''),
		       COALESCE(op.currency, ''), COALESCE(op.rate_micros, 0)
		FROM channels c
		LEFT JOIN channel_providers p ON p.channel_id = c.id
		LEFT JOIN channel_billing_policies bp ON bp.channel_id = c.id
		LEFT JOIN channel_official_pricing op ON op.channel_id = c.id
		ORDER BY c.id ASC
	`)
	if err != nil {
		return nil, err
	}
	var channels []ChannelRecord
	byID := map[string]int{}
	for cRows.Next() {
		var (
			c                                          ChannelRecord
			icon, sealed, hint, keyVer, secUpd, rateID sql.NullString
			softBudget, costFactor                     sql.NullInt64
			rev                                        int64
			archived, created, updated                 sql.NullString
			groupsRaw, syncState                       sql.NullString
			autoSync                                   int
		)
		if err := cRows.Scan(
			&c.ID, &c.ProviderID, &c.Name, &icon, &c.BaseURL, &c.CredentialEnv,
			&sealed, &hint, &keyVer, &secUpd,
			&c.Proxy, &rateID, &c.Weight, &softBudget,
			&rev, &archived, &created, &updated,
			&groupsRaw, &autoSync, &syncState,
			&c.BillingMode, &costFactor, &c.PreferredCurrency, &c.OfficialCurrency, &c.OfficialRateMicros,
		); err != nil {
			cRows.Close()
			return nil, err
		}
		c.Icon = nullStringPtr(icon)
		c.SealedSecret = nullStringPtr(sealed)
		c.SecretMaskedHint = nullStringPtr(hint)
		c.SecretKeyVersion = nullStringPtr(keyVer)
		c.SecretUpdatedAt, _ = parseNullTime(secUpd)
		c.RateCardID = nullStringPtr(rateID)
		c.SoftBudgetMicrodollars = nullInt64Ptr(softBudget)
		c.CostFactorBPS = nullInt64Ptr(costFactor)
		if rev > 0 {
			c.Revision = uint64(rev)
		}
		c.ArchivedAt, _ = parseNullTime(archived)
		if created.Valid {
			c.CreatedAt, _ = parseTimeFlexible(created.String)
		}
		if updated.Valid {
			c.UpdatedAt, _ = parseTimeFlexible(updated.String)
		}
		c.DefaultGroups = []string{}
		if groupsRaw.Valid && groupsRaw.String != "" {
			_ = json.Unmarshal([]byte(groupsRaw.String), &c.DefaultGroups)
		}
		if c.DefaultGroups == nil {
			c.DefaultGroups = []string{}
		}
		c.AutoSync = autoSync != 0
		c.SyncStateJSON = nullStringPtr(syncState)
		byID[c.ID] = len(channels)
		channels = append(channels, c)
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return nil, err
	}
	cRows.Close()

	times, err := tx.QueryContext(ctx, `SELECT channel_id, public_model, disabled_at FROM channel_disabled_at`)
	if err != nil {
		return nil, err
	}
	for times.Next() {
		var channel, model, raw string
		if err := times.Scan(&channel, &model, &raw); err != nil {
			times.Close()
			return nil, err
		}
		i, found := byID[channel]
		if at, err := parseTimeFlexible(raw); found && err == nil && !at.IsZero() {
			if channels[i].DisabledSince == nil {
				channels[i].DisabledSince = make(map[string]time.Time)
			}
			channels[i].DisabledSince[model] = at
		}
	}
	times.Close()
	if err := times.Err(); err != nil {
		return nil, err
	}

	dRows, err := tx.QueryContext(ctx, `
		SELECT d.id, d.channel_id, d.name, d.protocol, d.public_model, d.upstream_model, COALESCE(bm.base_model, ''), d.base_path,
		       d.priority, d.weight, d.input_modalities_json, d.rate_card_id, d.soft_budget_microdollars,
		       d.enabled, CASE WHEN so.deployment_id IS NULL THEN 0 ELSE 1 END,
		       CASE WHEN ee.deployment_id IS NULL THEN 0 ELSE 1 END,
		       CASE WHEN op.deployment_id IS NULL THEN 1 ELSE 0 END, COALESCE(op.list, ''), COALESCE(op.model, ''),
		       d.revision, d.archived_at, d.created_at, d.updated_at, da.disabled_at
		FROM deployments d
		LEFT JOIN deployment_base_models bm ON bm.deployment_id = d.id
		LEFT JOIN deployment_official_prices op ON op.deployment_id = d.id
			AND op.upstream_model = d.upstream_model AND op.base_model = COALESCE(bm.base_model, '')
		LEFT JOIN deployments_off_with_supplier so ON so.deployment_id = d.id
		LEFT JOIN deployments_ever_enabled ee ON ee.deployment_id = d.id
		LEFT JOIN deployments_disabled_at da ON da.deployment_id = d.id
		ORDER BY d.channel_id ASC, d.priority DESC, d.id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer dRows.Close()

	for dRows.Next() {
		var (
			d                          DeploymentRecord
			modsRaw                    string
			rateID                     sql.NullString
			softBudget                 sql.NullInt64
			enabled, offWithSupplier   int
			everEnabled                int
			priceOpen                  int
			rev                        int64
			archived, created, updated sql.NullString
			disabledAt                 sql.NullString
		)
		if err := dRows.Scan(
			&d.ID, &d.ChannelID, &d.Name, &d.Protocol, &d.PublicModel, &d.UpstreamModel, &d.BaseModel, &d.BasePath,
			&d.Priority, &d.Weight, &modsRaw, &rateID, &softBudget,
			&enabled, &offWithSupplier, &everEnabled, &priceOpen, &d.OfficialList, &d.OfficialModel, &rev, &archived, &created, &updated, &disabledAt,
		); err != nil {
			return nil, err
		}
		d.OffWithSupplier, d.PriceOpen = offWithSupplier != 0, priceOpen != 0
		// A route that is on now has been enabled at least once, even when it
		// was saved before deployments_ever_enabled existed.
		d.EverEnabled = everEnabled != 0 || enabled != 0
		if modsRaw != "" {
			if err := json.Unmarshal([]byte(modsRaw), &d.InputModalities); err != nil {
				return nil, fmt.Errorf("invalid deployment %q input_modalities_json: %w", d.ID, err)
			}
		}
		d.RateCardID = nullStringPtr(rateID)
		d.SoftBudgetMicrodollars = nullInt64Ptr(softBudget)
		d.Enabled = enabled != 0
		if !d.Enabled {
			d.DisabledAt, _ = parseNullTime(disabledAt)
		}
		if rev > 0 {
			d.Revision = uint64(rev)
		}
		d.ArchivedAt, _ = parseNullTime(archived)
		if created.Valid {
			d.CreatedAt, _ = parseTimeFlexible(created.String)
		}
		if updated.Valid {
			d.UpdatedAt, _ = parseTimeFlexible(updated.String)
		}
		if idx, ok := byID[d.ChannelID]; ok {
			channels[idx].Deployments = append(channels[idx].Deployments, d)
		}
	}
	return channels, dRows.Err()
}

// UpsertProxy inserts or updates a persisted outbound proxy record.
func (s *SQLiteStore) UpsertProxy(ctx context.Context, p ProxyRecord) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := s.UpsertProxyTx(ctx, tx, p); err != nil {
			return err
		}
		return bumpConfigWatermarkTx(ctx, tx)
	})
}

// UpsertProxyTx inserts or updates a proxy record inside tx so callers can commit
// proxy mutations alongside audit events atomically (INV-18).
func (s *SQLiteStore) UpsertProxyTx(ctx context.Context, tx *sql.Tx, p ProxyRecord) error {
	return upsertProxyDialectTx(ctx, s.Dialect(), tx, p)
}

func upsertProxyDialectTx(ctx context.Context, d db.Dialect, tx *sql.Tx, p ProxyRecord) error {
	now := time.Now().UTC()
	if p.CreatedAt.IsZero() {
		p.CreatedAt = now
	}
	if p.UpdatedAt.IsZero() {
		p.UpdatedAt = now
	}
	if p.Revision == 0 {
		p.Revision = 1
	}
	_, err := tx.ExecContext(ctx, db.Rebind(d, `
		INSERT INTO proxies (id, name, scheme, address, sealed_secret, revision, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			scheme = excluded.scheme,
			address = excluded.address,
			sealed_secret = excluded.sealed_secret,
			revision = excluded.revision,
			updated_at = excluded.updated_at
	`), p.ID, p.Name, p.Scheme, p.Address, p.SealedSecret, int64(p.Revision), formatTimeRFC3339Nano(p.CreatedAt), formatTimeRFC3339Nano(p.UpdatedAt))
	return err
}

// ListProxies returns all persisted outbound proxies ordered by ID.
func (s *SQLiteStore) ListProxies(ctx context.Context) ([]ProxyRecord, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.closed.Load() {
		return nil, errors.New("sqlite store is closed")
	}

	rows, err := s.readDB().QueryContext(ctx, `
		SELECT id, name, scheme, address, sealed_secret, revision, created_at, updated_at
		FROM proxies
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []ProxyRecord
	for rows.Next() {
		var p ProxyRecord
		var rev int64
		var created, updated string
		if err := rows.Scan(&p.ID, &p.Name, &p.Scheme, &p.Address, &p.SealedSecret, &rev, &created, &updated); err != nil {
			return nil, err
		}
		if rev > 0 {
			p.Revision = uint64(rev)
		}
		p.CreatedAt, _ = parseTimeFlexible(created)
		p.UpdatedAt, _ = parseTimeFlexible(updated)
		out = append(out, p)
	}
	return out, rows.Err()
}
