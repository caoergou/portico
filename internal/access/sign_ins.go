package access

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// How a browser session began.
const (
	SignInPassword     = "password"
	SignInSingleSignOn = "single_sign_on"
	SignInInvitation   = "invitation"
	SignInSetup        = "setup"
)

const (
	// SignInActivityInterval is the shortest time between two writes of the last activity of a session.
	SignInActivityInterval = 5 * time.Minute
	// maxSignIns bounds each list of browser sessions in one answer.
	maxSignIns = 200
	// signInsSince names the time from which on every sign-in is on record, when there were others before.
	signInsSince = "sign_ins_since"
)

// SignIn is one browser session, from the sign-in on. The random ID in its
// cookie is not stored; ID is the digest that stands for it.
type SignIn struct {
	ID         string
	User       string
	Version    string // the session version it was issued for
	Method     string
	Browser    string // from a fixed list, empty when not recognized
	System     string
	Address    string // of the last recorded activity
	SignedInAt time.Time
	ActiveAt   time.Time
	ExpiresAt  time.Time
}

// SignInID is the digest under which the session of a cookie is stored.
func SignInID(session string) string { return hashKey(session) }

// StartSignIn records a sign-in that lasts for lifetime. It returns the random
// ID for the cookie, which exists nowhere else, and the end of the session.
func (s *Service) StartSignIn(ctx context.Context, in SignIn, lifetime time.Duration) (session string, expires time.Time, err error) {
	st := s.activeStore()
	if st == nil {
		return "", time.Time{}, ErrNoStore
	}
	session = rand.Text()
	now := time.Now().UTC()
	expires = now.Add(lifetime).Truncate(time.Second) // a cookie ends at a full second
	st.mu.Lock()
	defer st.mu.Unlock()
	err = st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, st.sql.rebind(`INSERT INTO sign_ins (id, user_id, version, method, browser, system, address, created_ms, active_ms, expires_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			SignInID(session), in.User, in.Version, in.Method, in.Browser, in.System, in.Address, now.UnixMilli(), now.UnixMilli(), expires.UnixMilli())
		return err
	})
	if err != nil {
		return "", time.Time{}, err
	}
	return session, expires, nil
}

// SignInActive records that a session was used, at most once per SignInActivityInterval.
// 不持 st.mu 锁，避免后台写事务等待数据库写锁时阻塞并发只读鉴权；WithTx 本身负责 SQLite 单写串行、PostgreSQL 写锁与关闭检查。
func (s *Service) SignInActive(ctx context.Context, session, address string, now time.Time) error {
	st := s.activeStore()
	if st == nil {
		return ErrNoStore
	}
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, st.sql.rebind(`UPDATE sign_ins SET active_ms = ?, address = COALESCE(NULLIF(?, ''), address)
			WHERE id = ? AND ended_ms IS NULL AND active_ms <= ?`),
			now.UnixMilli(), address, SignInID(session), now.Add(-SignInActivityInterval).UnixMilli())
		return err
	})
}

// SignInList is what is recorded about the sign-ins of one person, the latest first.
type SignInList struct {
	Active, Ended         []SignIn
	MoreActive, MoreEnded bool // the list was cut
	Computers             []CLIComputer
	// Since is when recording began, or zero when it covers the whole life of the installation.
	Since time.Time
}

// SignIns reads the sign-ins of one person. The session with the ID current, if
// it is one of them, comes first. Any failed part fails the read.
func (s *Service) SignIns(ctx context.Context, user, current string, now time.Time) (SignInList, error) {
	var out SignInList
	st := s.activeStore()
	if st == nil {
		return out, ErrNoStore
	}
	tx, err := st.sql.readDB().BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	exists, err := s.userExistsTx(ctx, tx, user)
	if err != nil {
		return out, err
	}
	if !exists {
		return out, ErrNotFound
	}
	if out.Active, out.MoreActive, err = st.sql.signInsTx(ctx, tx, user, current, true, now); err != nil {
		return out, err
	}
	if out.Ended, out.MoreEnded, err = st.sql.signInsTx(ctx, tx, user, current, false, now); err != nil {
		return out, err
	}
	if out.Computers, err = st.sql.cliComputersTx(ctx, tx, user, now); err != nil {
		return out, err
	}
	for i := range out.Computers {
		st.keyUses.applyToCLIComputer(&out.Computers[i])
	}
	out.Since, err = st.sql.signInsSinceTx(ctx, tx)
	return out, err
}

func (s *SQLiteStore) signInsTx(ctx context.Context, tx *sql.Tx, user, first string, active bool, now time.Time) (out []SignIn, more bool, err error) {
	which := "NOT"
	if active {
		which = ""
	}
	// A session also ends when the session version moves on, which versions without this table do too.
	rows, err := tx.QueryContext(ctx, s.rebind(`SELECT s.id, s.version, s.method, s.browser, s.system, s.address, s.created_ms, s.active_ms, s.expires_ms
		FROM sign_ins s LEFT JOIN session_versions v ON v.subject = s.user_id
		WHERE s.user_id = ? AND `+which+` (s.ended_ms IS NULL AND s.expires_ms > ? AND s.version = COALESCE(v.version, ''))
		ORDER BY CASE WHEN s.id = ? THEN 0 ELSE 1 END, s.created_ms DESC, s.id LIMIT ?`), user, now.UnixMilli(), first, maxSignIns+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out = []SignIn{}
	for rows.Next() {
		in := SignIn{User: user}
		var created, seen, expires int64
		if err := rows.Scan(&in.ID, &in.Version, &in.Method, &in.Browser, &in.System, &in.Address, &created, &seen, &expires); err != nil {
			return nil, false, err
		}
		in.SignedInAt, in.ActiveAt, in.ExpiresAt = time.UnixMilli(created).UTC(), time.UnixMilli(seen).UTC(), time.UnixMilli(expires).UTC()
		out = append(out, in)
	}
	if len(out) > maxSignIns {
		out, more = out[:maxSignIns], true
	}
	return out, more, rows.Err()
}

// EndSignIn ends one session of a person. It answers ErrNotFound for a session
// that is over or belongs to someone else.
func (s *Service) EndSignIn(ctx context.Context, user, id string, ev AuditEvent) error {
	st := s.activeStore()
	if st == nil {
		return ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		ended, err := s.endSignInTx(ctx, tx, user, id, ev)
		if err == nil && !ended {
			return ErrNotFound
		}
		return err
	})
}

// SignOut ends the session that asks. session is the ID in its cookie, empty in
// one from before sign-ins were recorded, where only the connect codes go.
func (s *Service) SignOut(ctx context.Context, user, session string, ev AuditEvent) error {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := s.endSignInTx(ctx, tx, user, SignInID(session), ev)
		return err
	})
}

// endSignInTx ends one session of a person and cancels their unused connect
// codes, which any of their sessions may have issued. One record says what it
// did, if anything. ended is false for a session that is over or not theirs.
func (s *Service) endSignInTx(ctx context.Context, tx *sql.Tx, user, id string, ev AuditEvent) (ended bool, err error) {
	now := time.Now().UTC().UnixMilli()
	var browser, system string
	err = tx.QueryRowContext(ctx, s.SQLiteStore().rebind(`UPDATE sign_ins SET ended_ms = ? WHERE id = ? AND user_id = ? AND ended_ms IS NULL AND expires_ms > ?
		AND version = COALESCE((SELECT version FROM session_versions WHERE subject = sign_ins.user_id), '') RETURNING browser, system`), now, id, user, now).Scan(&browser, &system)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	ended = err == nil
	codes, err := deleteUnusedConnectCodesTx(ctx, tx, user)
	if err != nil || !ended && codes == 0 {
		return ended, err
	}
	if ended {
		ev.ChangedFields = []string{"browser_session"}
		ev.Changes = []AuditChange{{Field: "browser_session", From: cmp.Or(strings.Trim(browser+", "+system, ", "), "unknown")}}
	} else {
		ev.Action = "connect_code.revoke_unused"
	}
	if codes > 0 {
		ev.ChangedFields = append(ev.ChangedFields, "connect_codes")
		ev.Changes = append(ev.Changes, AuditChange{Field: "connect_codes", To: "revoked"})
	}
	return ended, s.recordPersonTx(ctx, tx, user, ev)
}

// endSignInsTx ends the sessions of a person whose session version moved on to
// version. The session named by keep goes on under it, if it did not end meanwhile.
func endSignInsTx(ctx context.Context, tx *sql.Tx, user, keep, version string) error {
	now, id := time.Now().UTC().UnixMilli(), ""
	if keep != "" {
		id = SignInID(keep)
		res, err := tx.ExecContext(ctx, `UPDATE sign_ins SET version = ? WHERE id = ? AND user_id = ? AND ended_ms IS NULL AND expires_ms > ?`, version, id, user, now)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return cmp.Or(err, ErrUnauthenticated)
		}
	}
	_, err := tx.ExecContext(ctx, `UPDATE sign_ins SET ended_ms = ? WHERE user_id = ? AND id <> ? AND ended_ms IS NULL AND expires_ms > ?`, now, user, id, now)
	return err
}

// ForgetSignIns removes sign-ins that were last active before the given time,
// with their addresses. A session lasts less than the shortest period to keep
// them, so none of these can still be used.
func (s *Service) ForgetSignIns(ctx context.Context, before time.Time) error {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, st.sql.rebind(`DELETE FROM sign_ins WHERE active_ms < ?`), before.UnixMilli())
		return err
	})
}

// markSignInsRecorded notes that version, which records sign-ins, starts now.
// The list of sign-ins begins anew when a version that recorded none ran
// before it. Such a version writes last_program, but not sign_ins_program. The
// first time, any trace of earlier use counts, also in a copy of an old database.
func (s *SQLiteStore) markSignInsRecorded(tx *sql.Tx, version string) error {
	set := func(name, value string) error {
		_, err := tx.Exec(s.rebind(`INSERT INTO tollarch_upgrade_metadata (name, value) VALUES (?, ?)
			ON CONFLICT (name) DO UPDATE SET value = excluded.value`), name, value)
		return err
	}
	var missed bool
	if err := tx.QueryRow(`SELECT CASE WHEN EXISTS (SELECT 1 FROM tollarch_upgrade_metadata WHERE name = 'sign_ins_program')
		THEN NOT EXISTS (SELECT 1 FROM tollarch_upgrade_metadata a JOIN tollarch_upgrade_metadata b ON b.value = a.value WHERE a.name = 'sign_ins_program' AND b.name = 'last_program')
		ELSE EXISTS (SELECT 1 FROM tollarch_upgrade_metadata WHERE name = 'last_program') OR EXISTS (SELECT 1 FROM principals)
			OR EXISTS (SELECT 1 FROM api_keys) OR EXISTS (SELECT 1 FROM audit_events) OR EXISTS (SELECT 1 FROM ledger_events) END`).Scan(&missed); err != nil {
		return err
	}
	if missed {
		if err := set(signInsSince, formatTimeRFC3339Nano(time.Now().UTC())); err != nil {
			return err
		}
	}
	return set("sign_ins_program", version)
}

func (s *SQLiteStore) signInsSinceTx(ctx context.Context, tx *sql.Tx) (time.Time, error) {
	var raw string
	err := tx.QueryRowContext(ctx, s.rebind(`SELECT COALESCE((SELECT value FROM tollarch_upgrade_metadata WHERE name = ?), '')`), signInsSince).Scan(&raw)
	if err != nil || raw == "" {
		return time.Time{}, err
	}
	return parseTimeFlexible(raw)
}
