package access

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

// ConfigRepo returns the active ConfigRepository or nil when no persistent store is attached.
func (s *Service) ConfigRepo() ConfigRepository {
	if s == nil {
		return nil
	}
	if st := s.SQLiteStore(); st != nil {
		return st
	}
	return nil
}

// IdentityRepo returns the active IdentityRepository or nil when no persistent store is attached.
func (s *Service) IdentityRepo() IdentityRepository {
	if s == nil {
		return nil
	}
	if st := s.SQLiteStore(); st != nil {
		return st
	}
	return nil
}

// TelemetryRepo returns the active TelemetryRepository or nil when no persistent store is attached.
func (s *Service) TelemetryRepo() TelemetryRepository {
	if s == nil {
		return nil
	}
	if st := s.SQLiteStore(); st != nil {
		return st
	}
	return nil
}

// QuotaRepo returns a Service-bound QuotaCoordinator or nil when no persistent store is attached.
func (s *Service) QuotaRepo() QuotaCoordinator {
	if s == nil {
		return nil
	}
	if st := s.SQLiteStore(); st != nil {
		return &serviceQuotaCoordinator{svc: s, st: st}
	}
	return nil
}

type serviceQuotaCoordinator struct {
	svc *Service
	st  *SQLiteStore
}

func (c *serviceQuotaCoordinator) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	return c.st.WithTx(ctx, fn)
}

func (c *serviceQuotaCoordinator) WithReadTx(ctx context.Context, fn func(*sql.Tx) error) error {
	return c.st.WithReadTx(ctx, fn)
}

func (c *serviceQuotaCoordinator) DeductReservation(ctx context.Context, tx *sql.Tx, attemptID string) error {
	return c.st.DeductReservation(ctx, tx, attemptID)
}

func (c *serviceQuotaCoordinator) DeductSettledReservation(ctx context.Context, tx *sql.Tx, o hold.SettledOutcome) error {
	return c.st.DeductSettledReservation(ctx, tx, o)
}

var (
	errGroupsUnreadable   = errors.New("the groups of a member cannot be read")
	errReadOnlyQuotaTx    = errors.New("quota transaction is read-only")
	errReservationQuotaTx = errors.New("a reservation cannot change settings or write audit records")
)

func (c *serviceQuotaCoordinator) WithQuotaTx(ctx context.Context, fn func(QuotaTx) error) error {
	return c.st.WithTx(ctx, func(tx *sql.Tx) error {
		return fn(&sqliteQuotaTx{svc: c.svc, st: c.st, tx: tx})
	})
}

// WithQuotaRead 在只读快照事务内执行配额查询，避免占用写锁或 PostgreSQL 全局写咨询锁。
func (c *serviceQuotaCoordinator) WithQuotaRead(ctx context.Context, fn func(QuotaTx) error) error {
	return c.st.WithReadTx(ctx, func(tx *sql.Tx) error {
		return fn(&sqliteQuotaTx{svc: c.svc, st: c.st, tx: tx, readOnly: true})
	})
}

// WithQuotaTx satisfies QuotaCoordinator directly on SQLiteStore when no Service config is needed.
func (s *SQLiteStore) WithQuotaTx(ctx context.Context, fn func(QuotaTx) error) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		return fn(&sqliteQuotaTx{st: s, tx: tx})
	})
}

// WithQuotaRead 在 SQLiteStore 上直接执行只读配额快照查询。
func (s *SQLiteStore) WithQuotaRead(ctx context.Context, fn func(QuotaTx) error) error {
	return s.WithReadTx(ctx, func(tx *sql.Tx) error {
		return fn(&sqliteQuotaTx{st: s, tx: tx, readOnly: true})
	})
}

type sqliteQuotaTx struct {
	svc      *Service
	st       *SQLiteStore
	tx       *sql.Tx
	readOnly bool

	// reservation refuses every write that is not part of a reservation, because on
	// PostgreSQL other reservations run at the same time. locked then has the members
	// whose spending may be added up, and lockedPools the shared amounts of the
	// caller's groups. locked is nil while the store lock is exclusive.
	reservation        bool
	needsMemberLock    bool
	exclusiveStoreLock bool
	member             string // who reserves
	locked             map[string]bool
	lockedGroups       []string
	lockedPools        []GroupSharedPool

	hasCachedPools bool
	cachedGroups   []string
	cachedPools    []GroupSharedPool
	resolved       map[string]membership // 单事务内只读取一次（写事务持锁，只读事务持一致性快照）
}

// refuseSettings returns why this transaction must not write settings or audit records.
func (q *sqliteQuotaTx) refuseSettings() error {
	switch {
	case q.readOnly:
		return errReadOnlyQuotaTx
	case q.reservation:
		return errReservationQuotaTx
	}
	return nil
}

func (q *sqliteQuotaTx) LocksOneMember() bool { return q.locked != nil }

func (q *sqliteQuotaTx) NeedsMemberLock() bool { return q.needsMemberLock }

func (q *sqliteQuotaTx) SQLTx() *sql.Tx { return q.tx }

func (q *sqliteQuotaTx) Rebind(query string) string {
	if q.st != nil {
		return db.Rebind(q.st.Dialect(), query)
	}
	return query
}

const quotaBatchChunkSize = 200

func readQuotaSetting(ctx context.Context, q db.RowQuerier, rebind func(string) string, kind, target string, value any) (int64, error) {
	if kind == configWatermarkKind {
		return 0, nil
	}
	query := `SELECT value, revision FROM quota_settings WHERE kind=? AND target=?`
	if rebind != nil {
		query = rebind(query)
	}
	var raw string
	var revision int64
	err := q.QueryRowContext(ctx, query, kind, target).Scan(&raw, &revision)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return revision, json.Unmarshal([]byte(raw), value)
}

func readQuotaSettings(
	ctx context.Context,
	q interface {
		QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	},
	rebind func(string) string,
	keys []QuotaSettingKey,
) (map[QuotaSettingKey]QuotaSettingRow, error) {
	out := make(map[QuotaSettingKey]QuotaSettingRow, len(keys))
	unique := make([]QuotaSettingKey, 0, len(keys))
	seen := make(map[QuotaSettingKey]bool, len(keys))
	for _, k := range keys {
		if k.Kind == configWatermarkKind || seen[k] {
			continue
		}
		seen[k] = true
		unique = append(unique, k)
	}
	for i := 0; i < len(unique); i += quotaBatchChunkSize {
		chunk := unique[i:min(i+quotaBatchChunkSize, len(unique))]
		var b strings.Builder
		b.WriteString(`SELECT kind, target, value, revision FROM quota_settings WHERE `)
		args := make([]any, 0, len(chunk)*2)
		for j, k := range chunk {
			if j > 0 {
				b.WriteString(` OR `)
			}
			b.WriteString(`(kind=? AND target=?)`)
			args = append(args, k.Kind, k.Target)
		}
		query := b.String()
		if rebind != nil {
			query = rebind(query)
		}
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var k QuotaSettingKey
			var row QuotaSettingRow
			if err := rows.Scan(&k.Kind, &k.Target, &row.Raw, &row.Revision); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[k] = row
		}
		err = rows.Err()
		_ = rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (q *sqliteQuotaTx) ReadSetting(ctx context.Context, kind, target string, value any) (int64, error) {
	return readQuotaSetting(ctx, q.tx, q.Rebind, kind, target, value)
}

func (q *sqliteQuotaTx) ReadSettings(ctx context.Context, keys []QuotaSettingKey) (map[QuotaSettingKey]QuotaSettingRow, error) {
	return readQuotaSettings(ctx, q.tx, q.Rebind, keys)
}

func (q *sqliteQuotaTx) WriteSetting(ctx context.Context, expected int64, value any, event AuditEvent) (int64, error) {
	if err := q.refuseSettings(); err != nil {
		return 0, err
	}
	return q.st.WriteQuotaSettingTx(ctx, q.tx, expected, value, event)
}

func (q *sqliteQuotaTx) MarkSetting(ctx context.Context, mark, target string, revision int64) error {
	if err := q.refuseSettings(); err != nil {
		return err
	}
	return MarkQuotaSettingTx(ctx, q.tx, mark, target, revision)
}

func (q *sqliteQuotaTx) IsKnownGroup(ctx context.Context, group string) (bool, error) {
	if q.svc != nil {
		return q.svc.IsKnownGroupTx(ctx, q.tx, group)
	}
	var exists bool
	err := q.tx.QueryRowContext(ctx, q.Rebind(`SELECT EXISTS(SELECT 1 FROM groups WHERE id = ?)`), group).Scan(&exists)
	return exists, err
}

func (q *sqliteQuotaTx) QuotaMemberExists(ctx context.Context, user string) (bool, error) {
	if q.svc != nil {
		return q.svc.QuotaMemberExistsTx(ctx, q.tx, user)
	}
	var exists bool
	err := q.tx.QueryRowContext(ctx, q.Rebind(`SELECT EXISTS(SELECT 1 FROM principals WHERE id=? AND provisioned=1 AND principal_kind != 'service')`), user).Scan(&exists)
	return exists, err
}

func (q *sqliteQuotaTx) InsertAuditEvent(ctx context.Context, ev AuditEvent) (string, error) {
	if err := q.refuseSettings(); err != nil {
		return "", err
	}
	return q.st.InsertAuditEventTx(ctx, q.tx, ev)
}

func (q *sqliteQuotaTx) ReadEnabledGroupSharedPools(ctx context.Context, groups []string) ([]GroupSharedPool, error) {
	if q.locked != nil && slices.Equal(groups, q.lockedGroups) {
		return slices.Clone(q.lockedPools), nil // the store lock keeps them as they were read
	}
	if (q.reservation || q.readOnly) && q.hasCachedPools && slices.Equal(groups, q.cachedGroups) {
		return slices.Clone(q.cachedPools), nil
	}
	unique := make([]string, 0, len(groups))
	seen := make(map[string]bool, len(groups))
	for _, raw := range groups {
		gid := strings.TrimSpace(raw)
		if gid == "" || seen[gid] {
			continue
		}
		seen[gid] = true
		unique = append(unique, gid)
	}
	var out []GroupSharedPool
	if len(unique) > 0 {
		byID := make(map[string]GroupSharedPool, len(unique))
		for i := 0; i < len(unique); i += quotaBatchChunkSize {
			chunk := unique[i:min(i+quotaBatchChunkSize, len(unique))]
			var b strings.Builder
			b.WriteString(`
			SELECT id, name, shared_pool_enabled, shared_pool_daily_micros,
			       shared_pool_weekly_micros, shared_pool_monthly_micros, COALESCE(shared_pool_currency, 'USD')
			FROM groups
			WHERE id IN (`)
			args := make([]any, 0, len(chunk))
			for j, gid := range chunk {
				if j > 0 {
					b.WriteString(`,`)
				}
				b.WriteString(`?`)
				args = append(args, gid)
			}
			b.WriteString(`)`)
			rows, err := q.tx.QueryContext(ctx, q.Rebind(b.String()), args...)
			if err != nil {
				return nil, err
			}
			for rows.Next() {
				var pool GroupSharedPool
				var enabled int
				if err := rows.Scan(
					&pool.GroupID, &pool.Name, &enabled,
					&pool.SharedPoolDailyMicros, &pool.SharedPoolWeeklyMicros, &pool.SharedPoolMonthlyMicros, &pool.SharedPoolCurrency,
				); err != nil {
					_ = rows.Close()
					return nil, err
				}
				pool.SharedPoolEnabled = enabled != 0
				byID[pool.GroupID] = pool
			}
			err = rows.Err()
			_ = rows.Close()
			if err != nil {
				return nil, err
			}
		}
		for _, gid := range unique {
			pool, ok := byID[gid]
			if !ok {
				continue
			}
			if pool.SharedPoolEnabled && (pool.SharedPoolDailyMicros > 0 || pool.SharedPoolWeeklyMicros > 0 || pool.SharedPoolMonthlyMicros > 0) {
				out = append(out, pool)
			}
		}
	}
	if q.reservation || q.readOnly {
		q.cachedGroups = slices.Clone(groups)
		q.cachedPools = slices.Clone(out)
		q.hasCachedPools = true
	}
	return out, nil
}

// memberships reads everybody once in a transaction, people and service accounts,
// however many shared limits apply to the caller. Groups are JSON, so no index can
// narrow the read, and a record that cannot be read must refuse the call whatever
// group it names.
func (q *sqliteQuotaTx) memberships(ctx context.Context) (map[string]membership, error) {
	if q.resolved != nil {
		return q.resolved, nil
	}
	svc := q.svc
	if svc == nil || svc.cfg == nil {
		svc = &Service{cfg: &config.Config{}}
	}
	resolved, err := svc.memberships(ctx, q.tx)
	if err != nil {
		return nil, err
	}
	accounts, err := serviceMemberships(ctx, q.tx)
	if err != nil {
		return nil, err
	}
	maps.Copy(resolved, accounts)
	q.resolved = resolved
	return resolved, nil
}

// LockMembers acquires PostgreSQL member locks lazily inside WithOptionalReservationTx.
func (q *sqliteQuotaTx) LockMembers(ctx context.Context, p *Principal) error {
	if q.readOnly {
		return errReadOnlyQuotaTx
	}
	if q.st == nil || q.st.Dialect() != db.DialectPostgres || q.exclusiveStoreLock || q.locked != nil {
		q.needsMemberLock = false
		return nil
	}
	if p == nil {
		return errNeedsStoreLock
	}
	if err := q.lockMembers(ctx, p); err != nil {
		return err
	}
	q.needsMemberLock = false
	return nil
}

// ResolveGroupMemberIDs lists whose spending counts toward the shared limit of a
// group: its people and its service accounts.
func (q *sqliteQuotaTx) ResolveGroupMemberIDs(ctx context.Context, groupID, callerUser string) ([]string, error) {
	if q.needsMemberLock {
		return nil, errOutsideLocks
	}
	return q.resolveGroupMemberIDs(ctx, groupID, callerUser)
}

func (q *sqliteQuotaTx) resolveGroupMemberIDs(ctx context.Context, groupID, callerUser string) ([]string, error) {
	memberSet := map[string]bool{}
	if callerUser != "" {
		memberSet[callerUser] = true
	}
	resolved, err := q.memberships(ctx)
	if err != nil {
		return nil, err
	}
	for id, m := range resolved {
		// Whoever cannot be placed makes the shared total unknown, never smaller.
		if m.err != nil {
			slog.Error("could not resolve shared limit members", "group", groupID, "error", m.err)
			return nil, fmt.Errorf("%w: %w", errGroupsUnreadable, m.err)
		}
		if slices.Contains(m.groups(), groupID) {
			memberSet[id] = true
		}
	}
	members := make([]string, 0, len(memberSet))
	for uid := range memberSet {
		if q.locked != nil && !q.locked[uid] {
			return nil, errOutsideLocks
		}
		members = append(members, uid)
	}
	slices.Sort(members)
	return members, nil
}

func (q *sqliteQuotaTx) SetPendingQuotaExemption(ctx context.Context, attemptID string, exempt bool) error {
	if q.readOnly {
		return errReadOnlyQuotaTx
	}
	if q.needsMemberLock {
		return errOutsideLocks
	}
	val := 0
	if exempt {
		val = 1
	}
	query, args := `UPDATE ledger_events SET quota_exempt = ? WHERE id = ? AND status = 'pending'`, []any{val, attemptID}
	if q.reservation {
		query, args = query+` AND user_id = ?`, append(args, q.member)
	}
	res, err := q.tx.ExecContext(ctx, q.Rebind(query), args...)
	if err != nil {
		return err
	}
	if n, rerr := res.RowsAffected(); rerr == nil && n != 1 {
		return ErrNotFound
	}
	return nil
}

// ReadSetting 直接经 readDB() 读取单个配额/配置 JSON 文档及其版本号，不进入写事务。
func (s *SQLiteStore) ReadSetting(ctx context.Context, kind, target string, value any) (int64, error) {
	if s == nil || s.closed.Load() || s.readDB() == nil {
		return 0, errors.New("sqlite store is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return readQuotaSetting(ctx, s.readDB(), s.rebind, kind, target, value)
}

// UpdateSetting atomically reads the current setting, derives the next value
// and audit record via fn, and commits them with optimistic revision CAS.
func (s *SQLiteStore) UpdateSetting(ctx context.Context, kind, target string, fn func(curRev int64, decodePrev func(any) error) (expected int64, next any, ev AuditEvent, err error)) (int64, error) {
	return s.updateSetting(ctx, nil, kind, target, fn)
}

// UpdateAccountSetting validates the referenced account incarnations inside the
// same writer transaction as the revision check and audit event. Changes to
// unrelated accounts need not invalidate an editor.
func UpdateAccountSetting(ctx context.Context, repo ConfigRepository, accounts map[string]*ChannelRecord, target string, fn func(int64, func(any) error) (int64, any, AuditEvent, error)) (int64, error) {
	s, ok := repo.(*SQLiteStore)
	if !ok {
		return 0, ErrQuotaSettingsConflict
	}
	return s.updateSetting(ctx, accounts, "gateway", target, fn)
}

func (s *SQLiteStore) updateSetting(ctx context.Context, accounts map[string]*ChannelRecord, kind, target string, fn func(curRev int64, decodePrev func(any) error) (expected int64, next any, ev AuditEvent, err error)) (int64, error) {
	var newRev int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		for id, account := range accounts {
			var created string
			var revision uint64
			err := tx.QueryRowContext(ctx, s.rebind("SELECT created_at,revision FROM channels WHERE id = ? AND archived_at IS NULL"), id).Scan(&created, &revision)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err != nil || revision != account.Revision || created != formatTimeRFC3339Nano(account.CreatedAt) {
				return ErrQuotaSettingsConflict
			}
		}
		var raw json.RawMessage
		curRev, err := ReadQuotaSetting(ctx, tx, kind, target, &raw)
		var syntax *json.SyntaxError
		if err != nil && !errors.As(err, &syntax) {
			return err
		}
		decodeErr := err
		decodePrev := func(dst any) error {
			if decodeErr != nil {
				return decodeErr
			}
			if curRev == 0 || len(raw) == 0 {
				return nil
			}
			return json.Unmarshal(raw, dst)
		}
		expected, next, ev, err := fn(curRev, decodePrev)
		if err != nil {
			return err
		}
		// WriteQuotaSettingTx takes its key from the audit event. Never apply
		// a revision read from a different document.
		if ev.TargetKind != kind || ev.TargetID != target {
			return errors.New("setting key does not match audit target")
		}
		newRev, err = s.WriteQuotaSettingTx(ctx, tx, expected, next, ev)
		return err
	})
	return newRev, err
}

// LoadFeatureProbeBlobs 直接经 readDB() 读取按 deployment_id 索引的探测历史 JSON，不进入写事务。
func (s *SQLiteStore) LoadFeatureProbeBlobs(ctx context.Context) (map[string]json.RawMessage, error) {
	if s == nil || s.closed.Load() || s.readDB() == nil {
		return nil, errors.New("sqlite store is closed")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	rows, err := s.readDB().QueryContext(ctx, `SELECT deployment_id, probes_json FROM channel_feature_probes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out map[string]json.RawMessage
	for rows.Next() {
		var depID, raw string
		if err := rows.Scan(&depID, &raw); err != nil {
			return nil, err
		}
		if out == nil {
			out = make(map[string]json.RawMessage)
		}
		out[depID] = json.RawMessage(raw)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func syncFeatureProbeBlobsTx(ctx context.Context, s *SQLiteStore, tx *sql.Tx, blobs map[string]json.RawMessage) error {
	rows, err := tx.QueryContext(ctx, `SELECT deployment_id FROM channel_feature_probes`)
	if err != nil {
		return err
	}
	var toDelete []string
	for rows.Next() {
		var depID string
		if err := rows.Scan(&depID); err != nil {
			rows.Close()
			return err
		}
		if len(blobs[depID]) == 0 {
			toDelete = append(toDelete, depID)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, depID := range toDelete {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM channel_feature_probes WHERE deployment_id = ?`), depID); err != nil {
			return err
		}
	}
	for depID, raw := range blobs {
		if len(raw) == 0 {
			continue
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO channel_feature_probes (deployment_id, probes_json)
			VALUES (?, ?)
			ON CONFLICT(deployment_id) DO UPDATE SET probes_json = excluded.probes_json
		`), depID, string(raw)); err != nil {
			return err
		}
	}
	return nil
}

// SyncFeatureProbeBlobs atomically synchronizes deployment probe history blobs.
func (s *SQLiteStore) SyncFeatureProbeBlobs(ctx context.Context, blobs map[string]json.RawMessage) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := syncFeatureProbeBlobsTx(ctx, s, tx, blobs); err != nil {
			return err
		}
		return bumpConfigWatermarkTx(ctx, tx)
	})
}

var ErrRoutingChanged = errors.New("routing snapshot changed")

// CommitRouting atomically reconciles proxies, channels, deployments, feature
// probe blobs, and the optional audit event in a single transaction.
func (s *SQLiteStore) CommitRouting(ctx context.Context, expected *RoutingRevisions, channels []ChannelRecord, probeBlobs map[string]json.RawMessage, proxies []ProxyRecord, auditEv *AuditEvent) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if err := s.resetChangedModelsTx(ctx, tx, channels, auditEv); err != nil {
			return err
		}
		return s.commitRoutingTx(ctx, tx, expected, channels, probeBlobs, proxies, auditEv)
	})
}

func (s *SQLiteStore) commitRoutingTx(ctx context.Context, tx *sql.Tx, expected *RoutingRevisions, channels []ChannelRecord, probeBlobs map[string]json.RawMessage, proxies []ProxyRecord, auditEv *AuditEvent) error {
	preparing := slices.ContainsFunc(channels, func(c ChannelRecord) bool { return c.PrepareSubscription })
	if preparing {
		if err := checkSubscriptionDrafts(ctx, tx, channels); err != nil {
			return err
		}
	}
	if err := s.guardSubscriptionsTx(ctx, tx, channels); err != nil {
		return err
	}
	keepProxies := make(map[string]bool, len(proxies))
	for _, p := range proxies {
		keepProxies[p.ID] = true
	}
	pRows, err := tx.QueryContext(ctx, `SELECT id, revision FROM proxies`)
	if err != nil {
		return err
	}
	var deleteProxies []string
	seenProxies := 0
	for pRows.Next() {
		var id string
		var revision uint64
		if err := pRows.Scan(&id, &revision); err != nil {
			pRows.Close()
			return err
		}
		if expected != nil {
			if want, ok := expected.Proxies[id]; !ok || want != revision {
				pRows.Close()
				return ErrRoutingChanged
			}
			seenProxies++
		}
		if !keepProxies[id] {
			deleteProxies = append(deleteProxies, id)
		}
	}
	if err := pRows.Err(); err != nil {
		pRows.Close()
		return err
	}
	pRows.Close()
	if expected != nil && seenProxies != len(expected.Proxies) {
		return ErrRoutingChanged
	}
	for _, id := range deleteProxies {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM proxies WHERE id = ?`), id); err != nil {
			return err
		}
	}
	for _, p := range proxies {
		if err := s.UpsertProxyTx(ctx, tx, p); err != nil {
			return err
		}
	}

	keepChannels := make(map[string]bool, len(channels))
	keepDeployments := make(map[string]bool)
	for _, c := range channels {
		keepChannels[c.ID] = true
		for _, d := range c.Deployments {
			keepDeployments[d.ID] = true
		}
	}

	dRows, err := tx.QueryContext(ctx, `SELECT id FROM deployments`)
	if err != nil {
		return err
	}
	var deleteDeps []string
	for dRows.Next() {
		var id string
		if err := dRows.Scan(&id); err != nil {
			dRows.Close()
			return err
		}
		if !keepDeployments[id] {
			deleteDeps = append(deleteDeps, id)
		}
	}
	if err := dRows.Err(); err != nil {
		dRows.Close()
		return err
	}
	dRows.Close()
	for _, id := range deleteDeps {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM deployments WHERE id = ?`), id); err != nil {
			return err
		}
	}

	cRows, err := tx.QueryContext(ctx, `SELECT id, revision, sync_state_json FROM channels`)
	if err != nil {
		return err
	}
	var deleteChs []string
	seen := 0
	for cRows.Next() {
		var id string
		var revision uint64
		var state sql.NullString
		if err := cRows.Scan(&id, &revision, &state); err != nil {
			cRows.Close()
			return err
		}
		// A nil snapshot is reserved for bootstrap. Even an empty snapshot
		// must reject an account created elsewhere or the save would delete it.
		if expected != nil {
			want, ok := expected.Accounts[id]
			raw := expected.SyncState[id]
			if !ok || want != revision || (raw != nil) != state.Valid || raw != nil && *raw != state.String {
				cRows.Close()
				return ErrRoutingChanged
			}
			seen++
		}
		if !keepChannels[id] {
			deleteChs = append(deleteChs, id)
		}
	}
	if err := cRows.Err(); err != nil {
		cRows.Close()
		return err
	}
	cRows.Close()
	if expected != nil && seen != len(expected.Accounts) {
		return ErrRoutingChanged
	}
	for _, id := range deleteChs {
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM channels WHERE id = ?`), id); err != nil {
			return err
		}
		// A later account with this ID starts without the decision about this one.
		if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM quota_settings WHERE kind = ? AND target = ?`), subscriptionConsentKind, id); err != nil {
			return err
		}
	}

	for _, rec := range channels {
		// Record the requested preset and the existing account-create audit in
		// the same transaction. A draft is never an approval.
		if draft := rec.PresetDraft; draft != nil {
			if !rec.PrepareSubscription || rec.BillingMode != billingSubscription || draft.State != SubscriptionNone || draft.Plugin == nil ||
				auditEv == nil || auditEv.Action != "connection.create" || auditEv.TargetKind != subscriptionConsentKind || auditEv.TargetID != rec.ID {
				return ErrRoutingChanged
			}
			if _, err := s.WriteQuotaSettingTx(ctx, tx, 0, draft, *auditEv); err != nil {
				return err
			}
			auditEv = nil
		}
		if err := s.UpsertChannelTx(ctx, tx, rec); err != nil {
			return err
		}
	}
	if err := syncFeatureProbeBlobsTx(ctx, s, tx, probeBlobs); err != nil {
		return err
	}
	if err := bumpConfigWatermarkTx(ctx, tx); err != nil {
		return err
	}
	if auditEv != nil {
		if _, err := s.InsertAuditEventTx(ctx, tx, *auditEv); err != nil {
			return err
		}
	}
	return nil
}
