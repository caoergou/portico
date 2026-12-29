package access

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

var (
	ErrSessionPauseConflict = errors.New("session pause revision or status changed")
	ErrInvalidSessionPause  = errors.New("invalid session pause")
)

// SessionPause retains the revision after a resume or expiry (zero PausedUntil).
// Source is the only label saved for a session. Hash is the keyed ledger digest.
type SessionPause struct {
	Hash, UserID, PrincipalKind, Source, Reason, CreatedBy string
	Revision                                               int64
	PausedUntil, CreatedAt                                 time.Time
}

func validPauseTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1 && t.Year() <= 9999
}

func (p SessionPause) validScope() bool {
	if len(p.Hash) != sha256.Size*2 || strings.TrimSpace(p.UserID) == "" {
		return false
	}
	_, err := hex.DecodeString(p.Hash)
	return err == nil && (p.PrincipalKind == "human" || p.PrincipalKind == PrincipalKindService) &&
		(p.Source == "header" || p.Source == "client_native")
}

const pauseRows = `SELECT session_key_hash, scope_user_id, principal_kind, session_label, reason,
	created_by, revision, paused_until, created_at FROM session_pauses`

// SessionPauses returns the full snapshot, including tombstones for future CAS.
func (s *SQLiteStore) SessionPauses(ctx context.Context) ([]SessionPause, error) {
	return readSessionPauses(s.db.QueryContext(ctx, pauseRows+" ORDER BY session_key_hash"))
}

func readSessionPauses(rows *sql.Rows, err error) ([]SessionPause, error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SessionPause
	for rows.Next() {
		var p SessionPause
		var until sql.NullString
		var created string
		if err := rows.Scan(&p.Hash, &p.UserID, &p.PrincipalKind, &p.Source, &p.Reason,
			&p.CreatedBy, &p.Revision, &until, &created); err != nil {
			return nil, err
		}
		p.CreatedAt, err = time.Parse(sqliteFixedTimeLayout, created)
		if err != nil || !validPauseTime(p.CreatedAt) || !p.validScope() || p.Revision <= 0 || p.CreatedBy == "" || p.Reason != "manual" {
			return nil, ErrInvalidSessionPause
		}
		if until.Valid {
			p.PausedUntil, err = time.Parse(sqliteFixedTimeLayout, until.String)
			if err != nil || !p.PausedUntil.After(p.CreatedAt) {
				return nil, ErrInvalidSessionPause
			}
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

const sessionCapabilitySQL = "(substr(capability,1,6)='model:' AND length(capability)>6 OR capability='" + WebSearch + "')"

// Every row must agree on the owner and source. Related tool and skill
// records may accompany a pausable request, but cannot create one by themselves.
// Failed model uploads record the bare capability "model:" before the model is
// known; leave them out of the scope query so they neither block pausing or
// resuming an existing task nor create a pausable scope on their own.
func sessionPauseTarget(ctx context.Context, tx *sql.Tx, hash, member string) (SessionPause, error) {
	p := SessionPause{Hash: hash, Reason: "manual"}
	err := tx.QueryRowContext(ctx, `WITH records AS (
		SELECT user_id, COALESCE(NULLIF(principal_kind,''),'human') AS kind,
			COALESCE(session_source,'') AS source, request_id,
			`+sessionCapabilitySQL+` AS pausable,
			(substr(capability,1,5)='tool:' AND length(capability)>5 OR
			 substr(capability,1,4)='mcp:' AND length(capability)>4 OR
			 substr(capability,1,6)='skill:' AND length(capability)>6) AS related
		FROM ledger_events WHERE session_key_hash=? AND COALESCE(capability,'') <> 'model:'
	), scopes AS (
		SELECT DISTINCT user_id, kind, source, request_id <> '' AND (pausable OR related) AS valid
		FROM records LIMIT 2
	) SELECT user_id, kind, source FROM scopes
	WHERE valid AND (SELECT COUNT(*) FROM scopes)=1 AND EXISTS (SELECT 1 FROM records WHERE pausable)`, hash).
		Scan(&p.UserID, &p.PrincipalKind, &p.Source)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return SessionPause{}, err
	}
	if !p.validScope() || member != "" && (p.UserID != member || p.PrincipalKind != "human") {
		return SessionPause{}, ErrNotFound
	}
	return p, nil
}

// ChangeSessionPause accepts an empty member only for an authenticated admin.
// Pass a zero until to resume. A due pause must be expired and audited before
// another write can use its new revision.
func (s *SQLiteStore) ChangeSessionPause(ctx context.Context, hash, member string, revision int64, until, now time.Time, ev AuditEvent) (SessionPause, error) {
	if len(hash) != sha256.Size*2 || member != "" && member != ev.Actor {
		return SessionPause{}, ErrNotFound
	}
	var next SessionPause
	now, until = now.UTC(), until.UTC()
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		target, err := sessionPauseTarget(ctx, tx, hash, member)
		if err != nil {
			return err
		}
		rows, err := readSessionPauses(tx.QueryContext(ctx, pauseRows+" WHERE session_key_hash=?", hash))
		if err != nil {
			return err
		}
		var old SessionPause
		if len(rows) != 0 {
			old = rows[0]
			if old.UserID != target.UserID || old.PrincipalKind != target.PrincipalKind || old.Source != target.Source {
				return ErrNotFound
			}
		}
		expired := !old.PausedUntil.IsZero() && !old.PausedUntil.After(now)
		if old.Revision != revision || expired || until.IsZero() && old.PausedUntil.IsZero() {
			return ErrSessionPauseConflict
		}
		if !validPauseTime(now) || ev.Actor == "" || ev.AuthMethod == "" || ev.RequestID == "" ||
			!until.IsZero() && (!until.After(now) || !validPauseTime(until)) {
			return ErrInvalidSessionPause
		}
		action := "session.pause"
		if until.IsZero() {
			action = "session.resume"
		}
		next = target
		next.Revision, next.PausedUntil = revision, until
		return s.writeSessionPause(ctx, tx, &next, now, action, ev)
	})
	if err != nil {
		return SessionPause{}, err
	}
	return next, nil
}

// ExpireSessionPauses selects and retires only due revisions under the same
// writer lock as a renewal. Publish changes to the caller only after commit.
func (s *SQLiteStore) ExpireSessionPauses(ctx context.Context, now time.Time) ([]SessionPause, error) {
	now = now.UTC()
	if !validPauseTime(now) {
		return nil, ErrInvalidSessionPause
	}
	var due []SessionPause
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		due, err = readSessionPauses(tx.QueryContext(ctx, pauseRows+" WHERE paused_until <= ?", formatTimeRFC3339Nano(now)))
		if err != nil {
			return err
		}
		for i := range due {
			due[i].PausedUntil = time.Time{}
			ev := AuditEvent{Actor: "system", AuthMethod: "internal", RequestID: "expiry_" + randomHexID(8)}
			if err := s.writeSessionPause(ctx, tx, &due[i], now, "session.expire", ev); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return due, nil
}

func (s *SQLiteStore) writeSessionPause(ctx context.Context, tx *sql.Tx, p *SessionPause, now time.Time, action string, ev AuditEvent) error {
	if p.Revision == math.MaxInt64 {
		return ErrSessionPauseConflict
	}
	p.Revision++
	p.CreatedAt, p.CreatedBy = now, ev.Actor
	res, err := tx.ExecContext(ctx, `INSERT INTO session_pauses
		(session_key_hash,scope_user_id,principal_kind,session_label,reason,created_by,revision,paused_until,created_at)
		VALUES(?,?,?,?,?,?,?,?,?) ON CONFLICT(session_key_hash) DO UPDATE SET
		created_by=excluded.created_by, revision=excluded.revision, paused_until=excluded.paused_until, created_at=excluded.created_at
		WHERE session_pauses.revision=?`, p.Hash, p.UserID, p.PrincipalKind, p.Source, p.Reason, p.CreatedBy, p.Revision,
		formatNullTime(&p.PausedUntil), formatTimeRFC3339Nano(now), p.Revision-1)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrSessionPauseConflict
	}
	if err := bumpConfigWatermarkTx(ctx, tx); err != nil {
		return err
	}
	_, err = s.InsertAuditEventTx(ctx, tx, AuditEvent{
		Actor: ev.Actor, AuthMethod: ev.AuthMethod, RequestID: ev.RequestID, CreatedAt: now,
		Action: action, TargetKind: "session", TargetID: p.Hash,
		ChangedFields: []string{"revision", "paused_until", "created_by", "created_at"},
		Summary:       fmt.Sprintf("revision=%d", p.Revision),
	})
	return err
}
