package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

// RoutingRevisions identifies every account and proxy in the last routing snapshot.
// A save can replace or remove rows, including rows the user did not edit.
type RoutingRevisions struct {
	Accounts map[string]uint64
	Proxies  map[string]uint64
	// Directory refreshes can change prices without advancing the account revision.
	SyncState map[string]*string
}

// ConfigRepository defines the narrow control-plane configuration seam for
// reading and atomically updating routing, slot, proxy, and policy settings.
// Implementations must preserve revision-based optimistic concurrency (INV-15)
// and emit audit events on writes (INV-18).
type ConfigRepository interface {
	WithTx(ctx context.Context, fn func(*sql.Tx) error) error
	ConfigRevisionWatermark(ctx context.Context) (ConfigRevisionWatermark, error)
	ListChannels(ctx context.Context) ([]ChannelRecord, error)
	ListProxies(ctx context.Context) ([]ProxyRecord, error)
	LoadFeatureProbeBlobs(ctx context.Context) (map[string]json.RawMessage, error)
	SyncFeatureProbeBlobs(ctx context.Context, blobs map[string]json.RawMessage) error
	CommitRouting(ctx context.Context, expected *RoutingRevisions, channels []ChannelRecord, probeBlobs map[string]json.RawMessage, proxies []ProxyRecord, auditEv *AuditEvent) error
	CommitModelRename(ctx context.Context, expected *RoutingRevisions, channels []ChannelRecord, probeBlobs map[string]json.RawMessage, proxies []ProxyRecord, rename ModelRename, ev AuditEvent) error
	SettleOfficialPrices(ctx context.Context, prices []SettledPrice, audit func(linked map[string]bool) []AuditEvent) (int, error)
	UpdateChannelSyncState(ctx context.Context, id string, revision uint64, syncStateJSON *string, ev AuditEvent, expected ...*string) (bool, error)
	ModelSlots(ctx context.Context) ([]ModelSlot, error)
	WriteModelSlot(ctx context.Context, next ModelSlot, ev AuditEvent) (ModelSlot, error)
	SessionPauses(ctx context.Context) ([]SessionPause, error)
	ExpireSessionPauses(ctx context.Context, now time.Time) ([]SessionPause, error)
	ChangeSessionPause(ctx context.Context, id, member string, revision int64, until, now time.Time, ev AuditEvent) (SessionPause, error)
	ReadSetting(ctx context.Context, kind, target string, value any) (int64, error)
	UpdateSetting(ctx context.Context, kind, target string, fn func(curRev int64, decodePrev func(any) error) (expected int64, next any, ev AuditEvent, err error)) (int64, error)
}

// SharedByReplicas reports whether other gateway processes can change what
// repo stores. PostgreSQL serves several replicas; a SQLite file has one.
func SharedByReplicas(repo ConfigRepository) bool {
	store, ok := repo.(interface{ Dialect() db.Dialect })
	return ok && store.Dialect() == db.DialectPostgres
}

// IdentityRepository defines the narrow identity, credential metadata, session
// revocation, local bootstrap/invite, and audit log seam.
type IdentityRepository interface {
	WithTx(ctx context.Context, fn func(*sql.Tx) error) error
	SessionVersion(ctx context.Context, user string) (string, error)
	Session(ctx context.Context, user, session string) (version string, active time.Time, err error)
	SetupURL(ctx context.Context) (string, error)
	CreateFirstAdmin(ctx context.Context, subject, name, email, hash, publicURL, requestID string) error
	LocalLogin(ctx context.Context, email string) (user, hash, version string, err error)
	IssueAccountToken(ctx context.Context, t AccountToken, ev AuditEvent) error
	AccountTokenInfo(ctx context.Context, digest, kind string, now time.Time) (AccountLinkInfo, error)
	RedeemAccountTokenWithSession(ctx context.Context, digest, kind, hash, displayName, requestID string, now time.Time) (redeemedUser, sessionVersion string, err error)
	QueryAuditEvents(ctx context.Context, query AuditQuery) ([]AuditEvent, error)
}

// TelemetryRepository defines the narrow route-health history and streaming
// ledger row visitor seam so gateway handlers do not depend on *SQLiteStore.
type TelemetryRepository interface {
	RecordRouteHealth(ctx context.Context, batch []RouteHealthChange) error
	RecentRouteHealth(ctx context.Context, now time.Time) ([]RouteHealthChange, bool, error)
	VisitSessionRows(ctx context.Context, f UsageFilter, hash string, infer bool, visit func(LedgerEvent) error) error
	VisitExportRows(ctx context.Context, f UsageFilter, visit func(LedgerEvent) error) error
}

// QuotaSettingKey identifies a row in quota_settings by (kind, target).
type QuotaSettingKey struct {
	Kind   string
	Target string
}

// QuotaSettingRow holds the raw JSON payload and revision of a quota_settings row.
type QuotaSettingRow struct {
	Raw      string
	Revision int64
}

// QuotaTx abstracts an active quota policy & budget reservation transaction so
// internal/gateway never imports database/sql or manipulates *sql.Tx directly.
type QuotaTx interface {
	ReadSetting(ctx context.Context, kind, target string, value any) (int64, error)
	ReadSettings(ctx context.Context, keys []QuotaSettingKey) (map[QuotaSettingKey]QuotaSettingRow, error)
	WriteSetting(ctx context.Context, expected int64, value any, event AuditEvent) (int64, error)
	MarkSetting(ctx context.Context, mark, target string, revision int64) error
	IsKnownGroup(ctx context.Context, group string) (bool, error)
	QuotaMemberExists(ctx context.Context, user string) (bool, error)
	InsertAuditEvent(ctx context.Context, ev AuditEvent) (string, error)
	ReadEnabledGroupSharedPools(ctx context.Context, groups []string) ([]GroupSharedPool, error)
	ResolveGroupMemberIDs(ctx context.Context, groupID, callerUser string) ([]string, error)
	SetPendingQuotaExemption(ctx context.Context, attemptID string, exempt bool) error
	// LockMembers acquires member locks lazily inside WithOptionalReservationTx
	// before reading shared group spending or writing holds/attempt exemptions.
	LockMembers(ctx context.Context, p *Principal) error
	// LocksOneMember reports that only one member's rows may be written: other
	// members reserve at the same time.
	LocksOneMember() bool
	SQLTx() *sql.Tx
	Rebind(query string) string
}

// QuotaCoordinator abstracts atomic pre-egress budget hold deduction and
// transactional execution so callers do not depend on a concrete SQLite/PG type.
type QuotaCoordinator interface {
	WithTx(ctx context.Context, fn func(*sql.Tx) error) error
	WithQuotaTx(ctx context.Context, fn func(QuotaTx) error) error
	// WithReservationTx runs the reservation of one attempt of p. On PostgreSQL it
	// runs beside those of members who share no amount with p. fn must use the
	// context that it gets and cannot change settings.
	WithReservationTx(ctx context.Context, p *Principal, fn func(context.Context, QuotaTx) error) error
	// WithOptionalReservationTx runs with the shared store lock and defers
	// PostgreSQL member locks until fn calls QuotaTx.LockMembers.
	WithOptionalReservationTx(ctx context.Context, p *Principal, fn func(context.Context, QuotaTx) error) error
	// WithQuotaRead runs fn inside a read-only snapshot transaction without
	// holding st.mu or the PostgreSQL advisory write lock. SQLTx() is always
	// rolled back even on in-memory SQLite, so mutations never persist.
	WithQuotaRead(ctx context.Context, fn func(QuotaTx) error) error
	DeductReservation(ctx context.Context, tx *sql.Tx, attemptID string) error
}

// LedgerRetentionStore supports pruning raw trace events from ledger_events
// while keeping aggregated usage_window_rollups permanently intact.
type LedgerRetentionStore interface {
	WithTx(ctx context.Context, fn func(*sql.Tx) error) error
	DB() *sql.DB
}

// ConfigRevisionWatermark summarizes the monotonically advancing revision
// numbers polled by stateless --role=proxy replicas to refresh in-memory caches
// without requiring Redis.
type ConfigRevisionWatermark struct {
	Sequence       int64
	ChannelsMaxRev int64
	SlotsMaxRev    int64
	QuotaRevision  int64
	PausesCount    int64
}

const configWatermarkSelectSQL = `
	SELECT
		COALESCE((SELECT revision FROM quota_settings WHERE kind = '_watermark' AND target = ''), 0),
		COALESCE((SELECT MAX(revision) FROM deployments), 0),
		COALESCE((SELECT MAX(revision) FROM model_slots), 0),
		COALESCE((SELECT MAX(revision) FROM quota_settings WHERE kind <> '_watermark'), 0),
		(SELECT COUNT(*) FROM session_pauses)`

// Compile-time checks verifying SQLiteStore satisfies the domain seams.
var (
	_ ConfigRepository     = (*SQLiteStore)(nil)
	_ IdentityRepository   = (*SQLiteStore)(nil)
	_ TelemetryRepository  = (*SQLiteStore)(nil)
	_ QuotaCoordinator     = (*SQLiteStore)(nil)
	_ LedgerRetentionStore = (*SQLiteStore)(nil)
)

// ConfigRevisionWatermark reads a single lightweight watermark summarizing
// control-plane revisions in one read-only query so proxy replicas skip reloads
// when nothing changed while catching every write and deletion.
func (s *SQLiteStore) ConfigRevisionWatermark(ctx context.Context) (ConfigRevisionWatermark, error) {
	var wm ConfigRevisionWatermark
	if s == nil || s.db == nil {
		return wm, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return scanConfigWatermark(s.readDB().QueryRowContext(ctx, configWatermarkSelectSQL))
}

func scanConfigWatermark(row *sql.Row) (ConfigRevisionWatermark, error) {
	var wm ConfigRevisionWatermark
	err := row.Scan(
		&wm.Sequence,
		&wm.ChannelsMaxRev,
		&wm.SlotsMaxRev,
		&wm.QuotaRevision,
		&wm.PausesCount,
	)
	if err != nil {
		return wm, err
	}
	return wm, nil
}

// CommitReviewedSetting invalidates an impact preview when a related
// approval, model or deployment changed before the writer lock was taken.
// The setting revision and the audit receipt commit in that same transaction.
func CommitReviewedSetting(ctx context.Context, repo ConfigRepository, seen ConfigRevisionWatermark, expected int64, next any, ev AuditEvent) (int64, error) {
	s, ok := repo.(*SQLiteStore)
	if !ok || s == nil {
		return 0, ErrQuotaSettingsConflict
	}
	var rev int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		current, err := scanConfigWatermark(tx.QueryRowContext(ctx, configWatermarkSelectSQL))
		if err != nil {
			return err
		}
		if current != seen {
			return ErrQuotaSettingsConflict
		}
		rev, err = s.WriteQuotaSettingTx(ctx, tx, expected, next, ev)
		return err
	})
	return rev, err
}
