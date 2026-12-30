package access

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

// Request is a person asking for a capability their groups do not grant.
type Request struct {
	ID         string    `json:"id"`
	User       string    `json:"user"`
	Capability string    `json:"capability"`
	Reason     string    `json:"reason"`
	Status     string    `json:"status"` // pending | approved | rejected
	Created    time.Time `json:"created"`
	DecidedBy  string    `json:"decided_by,omitempty"`
	DecidedAt  time.Time `json:"decided_at,omitzero"`
	Note       string    `json:"note,omitempty"`
}

// Grant gives one person a capability on top of their groups.
type Grant struct {
	Capability string    `json:"capability"`
	By         string    `json:"by"`
	At         time.Time `json:"at"`
	Request    string    `json:"request,omitempty"`
	Revision   string    `json:"revision"`
}

var (
	ErrGrantConflict  = errors.New("grant changed")
	ErrNoStore        = errors.New("this needs a state file")
	ErrNotFound       = errors.New("not found")
	ErrAlreadyDecided = errors.New("request already decided")
	// ErrAlreadyOffboarded: the person is suspended, so nothing was changed.
	ErrAlreadyOffboarded = errors.New("already offboarded")
)

func newID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// RequestAccess records a request. An open request for the same capability is
// returned instead of creating a second one.
func (s *Service) RequestAccess(user, capability, reason string) (Request, error) {
	st := s.activeStore()
	if st == nil {
		return Request{}, ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	ctx := context.Background()
	var out Request
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var createdRaw string
		err := tx.QueryRowContext(ctx, `
			SELECT id, user_id, capability, reason, status, created_at
			FROM access_requests
			WHERE user_id = ? AND capability = ? AND status = 'pending'
			LIMIT 1
		`, user, capability).Scan(&out.ID, &out.User, &out.Capability, &out.Reason, &out.Status, &createdRaw)
		if err == nil {
			out.Created, _ = parseTimeFlexible(createdRaw)
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		out = Request{
			ID:         newID(),
			User:       user,
			Capability: capability,
			Reason:     reason,
			Status:     "pending",
			Created:    time.Now().UTC(),
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO access_requests (id, user_id, capability, reason, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?)
		`, out.ID, out.User, out.Capability, out.Reason, out.Status, formatTimeRFC3339Nano(out.Created)); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return Request{}, err
	}
	return out, nil
}

// Requests lists requests, newest first. Empty user or status means all.
func (s *Service) Requests(user, status string) []Request {
	st := s.activeStore()
	if st == nil {
		return nil
	}
	rows, err := st.sql.readDB().Query(st.sql.rebind(`
		SELECT id, user_id, capability, reason, status, created_at, decided_by, decided_at, note
		FROM access_requests
		WHERE (? = '' OR user_id = ?) AND (? = '' OR status = ?)
		ORDER BY created_at DESC
	`), user, user, status, status)
	if err != nil {
		return nil
	}
	defer rows.Close()

	var out []Request
	for rows.Next() {
		var r Request
		var createdRaw string
		var decidedRaw sql.NullString
		if err := rows.Scan(&r.ID, &r.User, &r.Capability, &r.Reason, &r.Status, &createdRaw, &r.DecidedBy, &decidedRaw, &r.Note); err != nil {
			return nil
		}
		r.Created, _ = parseTimeFlexible(createdRaw)
		if t, _ := parseNullTime(decidedRaw); t != nil {
			r.DecidedAt = *t
		}
		out = append(out, r)
	}
	return out
}

// PendingRequestIDs lists the requests that wait for a decision, newest first.
// Unlike Requests it reports a failed read, so that nobody takes it for none.
func (s *Service) PendingRequestIDs(ctx context.Context) ([]string, error) {
	return s.listIDs(ctx, `SELECT id FROM access_requests WHERE status = 'pending' ORDER BY created_at DESC, id`)
}

func (s *Service) listIDs(ctx context.Context, query string) (ids []string, err error) {
	st := s.activeStore()
	if st == nil {
		return nil, nil // nothing can be saved without a store
	}
	rows, err := st.sql.readDB().QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

var errNoAuditEvent = errors.New("access is not changed without an audit event")

// DecideWithAudit approves or rejects a pending request and commits the decision
// and its audit event together. Approving grants the capability. The event builder
// runs inside the transaction and must not call back into the store.
func (s *Service) DecideWithAudit(ctx context.Context, id string, approve bool, by, note string, event func(Request, string) AuditEvent) (Request, error) {
	if event == nil {
		return Request{}, errNoAuditEvent
	}
	st := s.activeStore()
	if st == nil {
		return Request{}, ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	var out Request
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var createdRaw string
		var decidedRaw sql.NullString
		err := tx.QueryRowContext(ctx, st.sql.rebind(`
			SELECT id, user_id, capability, reason, status, created_at, decided_by, decided_at, note
			FROM access_requests WHERE id = ?
		`), id).Scan(&out.ID, &out.User, &out.Capability, &out.Reason, &out.Status, &createdRaw, &out.DecidedBy, &decidedRaw, &out.Note)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out.Created, _ = parseTimeFlexible(createdRaw)
		if t, _ := parseNullTime(decidedRaw); t != nil {
			out.DecidedAt = *t
		}
		if out.Status != "pending" {
			return fmt.Errorf("%w: %s is %s", ErrAlreadyDecided, id, out.Status)
		}

		now := time.Now().UTC()
		out.Status = "rejected"
		if approve {
			out.Status = "approved"
		}
		out.DecidedBy = by
		out.DecidedAt = now
		out.Note = note

		if _, err := tx.ExecContext(ctx, st.sql.rebind(`
			UPDATE access_requests
			SET status = ?, decided_by = ?, decided_at = ?, note = ?
			WHERE id = ?
		`), out.Status, out.DecidedBy, formatTimeRFC3339Nano(out.DecidedAt), out.Note, out.ID); err != nil {
			return err
		}
		if approve {
			result, err := tx.ExecContext(ctx, st.sql.rebind(`
				INSERT INTO capability_grants (user_id, capability, granted_by, granted_at, request_id)
				VALUES (?, ?, ?, ?, ?)
				ON CONFLICT(user_id, capability) DO NOTHING
			`), out.User, out.Capability, by, formatTimeRFC3339Nano(now), out.ID)
			if err != nil {
				return err
			}
			if _, err := markGrantChangeTx(ctx, tx, result); err != nil {
				return err
			}
		}
		name, err := s.principalNameTx(ctx, tx, st.sql.rebind, out.User)
		if err != nil {
			return err
		}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, event(out, name))
		return err
	})
	if err != nil {
		if errors.Is(err, ErrAlreadyDecided) {
			return out, err
		}
		return Request{}, err
	}
	return out, nil
}

// A personal grant can change who may use a fixed name after review and
// before commit. Only a change to the grant itself invalidates that review.
func markGrantChangeTx(ctx context.Context, tx *sql.Tx, result sql.Result) (bool, error) {
	n, err := result.RowsAffected()
	if err != nil || n == 0 {
		return false, err
	}
	return true, bumpConfigWatermarkTx(ctx, tx)
}

// Two legacy grants can have the same issuer and timestamp but no request
// ID. When a renamed model takes another model's former name, moveModelAccessTx
// advances the policy revision under both names. Check it on read and delete.
const grantModelRevisionSQL = `CASE WHEN request_id = '' AND capability LIKE '` + managedModelPrefix + `%'
	THEN COALESCE((SELECT revision FROM model_group_policies
		WHERE model_group_policies.capability = capability_grants.capability), 0)
	ELSE 0 END`

const listGrantsSQL = `SELECT user_id, capability, granted_by, granted_at, request_id, ` + grantModelRevisionSQL + ` FROM capability_grants`

func grantRevision(user, capability, by, at, request string, modelRevision int64) string {
	fields := []string{user, capability, by, at, request}
	if modelRevision != 0 {
		fields = append(fields, strconv.FormatInt(modelRevision, 10))
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf("%q", fields)))
	return hex.EncodeToString(sum[:16])
}

func scanGrant(rows *sql.Rows) (string, Grant, error) {
	var user, at string
	var modelRevision int64
	var g Grant
	if err := rows.Scan(&user, &g.Capability, &g.By, &at, &g.Request, &modelRevision); err != nil {
		return "", Grant{}, err
	}
	g.At, _ = parseTimeFlexible(at)
	g.Revision = grantRevision(user, g.Capability, g.By, at, g.Request, modelRevision)
	return user, g, nil
}

// Grants returns every person's individual grants.
func (s *Service) Grants() map[string][]Grant {
	out := map[string][]Grant{}
	st := s.activeStore()
	if st == nil {
		return out
	}
	rows, err := st.sql.readDB().Query(listGrantsSQL)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		user, g, err := scanGrant(rows)
		if err != nil {
			return out
		}
		out[user] = append(out[user], g)
	}
	return out
}

// RevokeGrantWithAudit removes one individual grant and commits that and its audit
// event together. Supply the revision from Grants or the ID of the specific
// approval to undo. The event builder runs inside the
// transaction and must not call back into the store.
func (s *Service) RevokeGrantWithAudit(ctx context.Context, user, capability, request, revision string, event func(string) AuditEvent) (bool, error) {
	if event == nil {
		return false, errNoAuditEvent
	}
	st := s.activeStore()
	if st == nil {
		return false, ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if (request == "") == (revision == "") {
		return false, ErrGrantConflict
	}
	revoked := false
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		var by, at, issued string
		var modelRevision int64
		err := tx.QueryRowContext(ctx, st.sql.rebind(`
			SELECT granted_by, granted_at, request_id, `+grantModelRevisionSQL+` FROM capability_grants
			WHERE user_id = ? AND capability = ?`), user, capability).Scan(&by, &at, &issued, &modelRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if request != "" && request != issued {
			return nil
		}
		if revision != "" && revision != grantRevision(user, capability, by, at, issued, modelRevision) {
			return ErrGrantConflict
		}
		// Another replica may replace the row after the read. Compare again
		// in the DELETE so only the checked grant can be removed.
		res, err := tx.ExecContext(ctx, st.sql.rebind(`
			DELETE FROM capability_grants WHERE user_id = ? AND capability = ?
			AND granted_by = ? AND granted_at = ? AND request_id = ?
			AND `+grantModelRevisionSQL+` = ?`), user, capability, by, at, issued, modelRevision)
		if err != nil {
			return err
		}
		revoked, err = markGrantChangeTx(ctx, tx, res)
		if err != nil {
			return err
		}
		if !revoked {
			if revision != "" {
				return ErrGrantConflict
			}
			return nil
		}
		name, err := s.principalNameTx(ctx, tx, st.sql.rebind, user)
		if err != nil {
			return err
		}
		_, err = st.sql.InsertAuditEventTx(ctx, tx, event(name))
		return err
	})
	if err != nil {
		return false, err
	}
	return revoked, nil
}

func (s *Service) grantedTo(user, capability string) bool {
	patterns, _ := s.personalGrants(user)
	return slices.ContainsFunc(patterns, func(p string) bool { return s.glob(p).MatchString(capability) })
}

// personalGrants reads the capabilities granted to one person. With an error it holds what could be read.
func (s *Service) personalGrants(user string) ([]string, error) {
	st := s.activeStore()
	if st == nil {
		return nil, nil
	}
	rows, err := st.sql.readDB().Query(st.sql.rebind(`SELECT capability FROM capability_grants WHERE user_id = ?`), user)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var c string
		if err := rows.Scan(&c); err != nil {
			return out, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// disabledState checks offboard status and fails closed (off=true) on any store read error (INV-03).
func (s *Service) disabledState(user string) (time.Time, bool, error) {
	st := s.activeStore()
	if st == nil {
		return time.Time{}, false, nil
	}
	var disabledRaw sql.NullString
	err := st.sql.readDB().QueryRow(st.sql.rebind(`SELECT disabled_at FROM principals WHERE id = ? AND disabled_at IS NOT NULL`), user).Scan(&disabledRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, true, unreadable("account state", err)
	}
	t, parseErr := parseNullTime(disabledRaw)
	if parseErr != nil || t == nil {
		return time.Time{}, true, nil // the account is off, only the time is damaged
	}
	return *t, true, nil
}

// Disabled reports when a person was offboarded, if they were. Any store read error fails closed.
func (s *Service) Disabled(user string) (time.Time, bool) {
	t, off, _ := s.disabledState(user)
	return t, off
}

// Offboard disables a person: every key (config file ones too) and portal
// sign-in stop working, their self-service keys are deleted and connected
// accounts are forgotten. Records stay. It returns how many keys were deleted
// and which accounts were disconnected.
// It returns ErrAlreadyOffboarded, and changes nothing, for somebody who is
// suspended already. ev is written with the change or neither is (INV-18).
func (s *Service) Offboard(ctx context.Context, user string, ev AuditEvent) (int, []string, error) {
	st := s.activeStore()
	if st == nil {
		return 0, nil, ErrNoStore
	}
	if _, ok, err := s.user(user); err != nil {
		return 0, nil, err
	} else if !ok {
		return 0, nil, ErrNotFound
	}
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	var accounts []string
	s.mu.RLock()
	for plugin, users := range s.cfg.Vault {
		if _, ok := users[user]; ok {
			accounts = append(accounts, plugin)
		}
	}
	s.mu.RUnlock()
	sort.Strings(accounts)

	_ = s.flushAllKeyUse(ctx)
	st.mu.Lock()
	var deletedKeys int
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		suspended, err := tx.ExecContext(ctx, `
			INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, disabled_at, created_at, updated_at)
			VALUES (?, '', '', '[]', 'config', 0, 'human', ?, ?, ?)
			ON CONFLICT(id) DO UPDATE SET
				disabled_at = excluded.disabled_at,
				updated_at = excluded.updated_at
			WHERE principals.disabled_at IS NULL
		`, user, nowStr, nowStr, nowStr)
		if err != nil {
			return err
		}
		if n, err := suspended.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrAlreadyOffboarded
		}
		if err := advanceSessionVersion(ctx, tx, user); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM account_tokens WHERE kind='reset' AND target=?`, user); err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE api_keys SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL
		`, nowStr, user)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		deletedKeys = int(n)
		if _, err := deleteUnusedConnectCodesTx(ctx, tx, user); err != nil {
			return err
		}
		ev.Action = "person.offboard"
		ev.ChangedFields = []string{"disabled_at", "keys", "accounts"}
		ev.Changes = []AuditChange{{Field: "status", From: "active", To: "suspended"}, {Field: "keys_revoked", To: strconv.Itoa(deletedKeys)}}
		ev.Summary = fmt.Sprintf("offboarded %s (keys_deleted=%d, accounts_disconnected=%d)", user, deletedKeys, len(accounts))
		return s.recordPersonTx(ctx, tx, user, ev)
	})
	st.mu.Unlock()
	if err != nil {
		return 0, nil, err
	}

	s.mu.Lock()
	for _, plugin := range accounts {
		delete(s.cfg.Vault[plugin], user)
	}
	s.mu.Unlock()
	return deletedKeys, accounts, nil
}

// recordPersonTx writes the record of a change to user, with the name of that time.
func (s *Service) recordPersonTx(ctx context.Context, tx *sql.Tx, user string, ev AuditEvent) error {
	st := s.SQLiteStore()
	name, err := s.principalNameTx(ctx, tx, st.rebind, user)
	if err != nil {
		return err
	}
	ev.TargetKind, ev.TargetID, ev.TargetName = "person", user, name
	_, err = st.InsertAuditEventTx(ctx, tx, ev)
	return err
}

// Restore re-enables an offboarded person. Deleted keys stay deleted. ev is
// written with the change or neither is (INV-18).
func (s *Service) Restore(ctx context.Context, user string, ev AuditEvent) (bool, error) {
	st := s.activeStore()
	if st == nil {
		return false, ErrNoStore
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	nowStr := formatTimeRFC3339Nano(time.Now().UTC())
	restored := false
	err := st.sql.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			UPDATE principals
			SET disabled_at = NULL, updated_at = ?
			WHERE id = ? AND disabled_at IS NOT NULL AND principal_kind != 'service'
		`, nowStr, user)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return err
		}
		restored = true
		ev.Action = "person.restore"
		ev.ChangedFields = []string{"disabled_at"}
		ev.Changes = []AuditChange{{Field: "status", From: "suspended", To: "active"}}
		ev.Summary = "restored access for " + user
		return s.recordPersonTx(ctx, tx, user, ev)
	})
	if err != nil {
		return false, err
	}
	return restored, nil
}

// Person is one entry in the admin people list.
type Person struct {
	User   string   `json:"user"`
	Name   string   `json:"name"` // what every page calls the person: the name, else the email, else the ID
	Email  string   `json:"email,omitempty"`
	Groups []string `json:"groups"`
	// GroupSources names where each membership comes from (MembershipSignIn, MembershipManual).
	GroupSources map[string][]string `json:"group_sources,omitempty"`
	// GroupsUnknown reports that stored groups exist but could not be read:
	// Groups then holds only the ones that are known.
	GroupsUnknown bool   `json:"groups_unknown,omitempty"`
	Source        string `json:"source"` // config | sign-in
	// Joined says how the person came to be here and is empty when nothing on
	// record tells. Added is when, if that is known.
	Joined     string      `json:"joined,omitempty"` // JoinedConfig, JoinedLocal or JoinedSingleSignOn
	Added      *time.Time  `json:"added_at,omitempty"`
	Disabled   *time.Time  `json:"disabled,omitempty"`
	Keys       []StoredKey `json:"keys"`
	ConfigKeys []string    `json:"config_keys,omitempty"`
	Accounts   []string    `json:"accounts,omitempty"`
	Grants     []Grant     `json:"grants,omitempty"`

	admin bool
}

const (
	JoinedConfig       = "config"
	JoinedLocal        = "local_account" // first setup or an invitation
	JoinedSingleSignOn = "single_sign_on"
)

// IsAdmin reports whether the person administers this installation.
func (p Person) IsAdmin() bool { return p.admin }

func (s *Service) memberAdmin(user string, groups []string, signInAdmin bool) bool {
	return signInAdmin || slices.ContainsFunc(groups, func(g string) bool { return s.cfg.Groups[g].Admin }) ||
		(s.cfg.OIDC != nil && s.cfg.OIDC.UserClaim == "sub" && user != "" && user == s.cfg.OIDC.AdminSubject)
}

// People lists everyone Tollarch knows: people in the config file and people
// provisioned on first sign-in.
func (s *Service) People() []Person {
	byUser := map[string]*Person{}
	for u, c := range s.cfg.Users {
		byUser[u] = &Person{User: u, Email: c.Email, Groups: c.Groups, Source: "config", Joined: JoinedConfig}
	}
	for _, k := range s.cfg.Keys {
		if p := byUser[k.User]; p != nil {
			p.ConfigKeys = append(p.ConfigKeys, k.Name)
		}
	}
	s.mu.RLock()
	for plugin, users := range s.cfg.Vault {
		for u := range users {
			if p := byUser[u]; p != nil {
				p.Accounts = append(p.Accounts, plugin)
			}
		}
	}
	s.mu.RUnlock()

	stored := map[string]config.User{}
	resolved := map[string]membership{}
	for u, c := range s.cfg.Users {
		resolved[u] = s.resolveMembership(c.Groups, nil)
	}
	var membersErr error
	if st := s.activeStore(); st != nil {
		ctx := context.Background()
		q := st.sql.readDB()
		if st.sql.closed.Load() || q == nil {
			membersErr = errors.New("sqlite store is closed")
			slog.Error("could not read group memberships", "error", membersErr)
		} else {
			// Run each read independently on readDB() so one failing query on
			// PostgreSQL cannot abort a shared transaction and blank the rest (INV-03).
			if saved, err := s.memberships(ctx, q); err != nil {
				membersErr = err
				slog.Error("could not read group memberships", "error", err)
			} else {
				resolved = saved
			}
			if pRows, err := q.QueryContext(ctx, `SELECT id, name, email, source, provisioned, disabled_at, created_at FROM principals WHERE principal_kind != 'service'`); err == nil {
				for pRows.Next() {
					var id, name, email, source, createdRaw string
					var provisioned int
					var disabledRaw sql.NullString
					if err := pRows.Scan(&id, &name, &email, &source, &provisioned, &disabledRaw, &createdRaw); err != nil {
						break
					}
					stored[id] = config.User{Name: name, Email: email}
					if provisioned != 0 && byUser[id] == nil {
						p := &Person{User: id, Email: email, Source: "sign-in"}
						if source == "local" {
							p.Joined = JoinedLocal
						}
						if created, err := parseTimeFlexible(createdRaw); err == nil && !created.IsZero() {
							p.Added = &created
						}
						byUser[id] = p
					}
					if t, _ := parseNullTime(disabledRaw); t != nil {
						if p := byUser[id]; p != nil {
							dt := *t
							p.Disabled = &dt
						}
					}
				}
				pRows.Close()
			}
			// An administrator can also add an ID that never signed in. Without this
			// read nobody knows how a person joined, but the person is still listed.
			// Earlier versions recorded a sign-in with the kind "principal".
			if sRows, err := q.QueryContext(ctx, `SELECT id FROM principals p WHERE principal_kind != 'service' AND (
				EXISTS (SELECT 1 FROM oidc_group_claims c WHERE c.user_id = p.id) OR EXISTS (SELECT 1 FROM sign_ins i WHERE i.user_id = p.id AND i.method = 'single_sign_on')
					OR EXISTS (SELECT 1 FROM audit_events a WHERE a.target_kind IN ('person', 'principal') AND a.target_id = p.id AND a.action = 'oidc.sign_in'))`); err == nil {
				for sRows.Next() {
					var id string
					if err := sRows.Scan(&id); err != nil {
						break
					}
					if p := byUser[id]; p != nil && p.Joined == "" {
						p.Joined = JoinedSingleSignOn
					}
				}
				sRows.Close()
			}
			if kRows, err := q.QueryContext(ctx, `SELECT id, user_id, name, prefix, created_at, last_used_at FROM api_keys WHERE revoked_at IS NULL`); err == nil {
				for kRows.Next() {
					var k StoredKey
					var createdRaw string
					var lastRaw sql.NullString
					if err := kRows.Scan(&k.ID, &k.User, &k.Name, &k.Prefix, &createdRaw, &lastRaw); err != nil {
						break
					}
					if p := byUser[k.User]; p != nil {
						k.Created, _ = parseTimeFlexible(createdRaw)
						if t, _ := parseNullTime(lastRaw); t != nil {
							k.LastUse = *t
						}
						if u, ok := st.keyUses.lookup(k.ID); ok && !u.usedAt.Before(k.LastUse) {
							k.LastUse = u.usedAt
						}
						p.Keys = append(p.Keys, k)
					}
				}
				kRows.Close()
			}
			if gRows, err := q.QueryContext(ctx, listGrantsSQL); err == nil {
				for gRows.Next() {
					user, g, err := scanGrant(gRows)
					if err != nil {
						break
					}
					if p := byUser[user]; p != nil {
						p.Grants = append(p.Grants, g)
					}
				}
				gRows.Close()
			}
		}
	}

	out := make([]Person, 0, len(byUser))
	for _, p := range byUser {
		m := resolved[p.User]
		if m.err != nil {
			slog.Error("could not read a member's groups", "error", m.err)
		}
		p.Groups, p.GroupSources = m.groups(), m.sources()
		p.GroupsUnknown = membersErr != nil || m.err != nil
		p.admin = s.memberAdmin(p.User, p.Groups, m.admin)
		p.Name = cmp.Or(personName(stored[p.User], s.cfg.Users[p.User]), p.User)
		if p.Keys == nil {
			p.Keys = []StoredKey{}
		}
		sort.Strings(p.Accounts)
		out = append(out, *p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User < out[j].User })
	return out
}

// PeopleNames lists the people of People with only what they are called, by ID.
// Unlike People it fails when the store cannot be read, so that a list with
// people missing never looks complete.
func (s *Service) PeopleNames(ctx context.Context) ([]PersonName, error) {
	listed := map[string]bool{}
	for u := range s.cfg.Users {
		listed[u] = true
	}
	stored := map[string]config.User{}
	if st := s.SQLiteStore(); st != nil {
		if err := st.WithReadTx(ctx, func(tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT id, name, email, provisioned FROM principals WHERE principal_kind != 'service'`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id, name, email string
				var provisioned int
				if err := rows.Scan(&id, &name, &email, &provisioned); err != nil {
					return err
				}
				stored[id] = config.User{Name: name, Email: email}
				if provisioned != 0 {
					listed[id] = true
				}
			}
			return rows.Err()
		}); err != nil {
			return nil, err
		}
	}
	out := make([]PersonName, 0, len(listed))
	for u := range listed {
		out = append(out, PersonName{User: u, Name: cmp.Or(personName(stored[u], s.cfg.Users[u]), u)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].User < out[j].User })
	return out, nil
}

// PersonName is what every page calls a person.
type PersonName struct {
	User string `json:"user"`
	Name string `json:"name"`
}

// GroupInfo is a group as configured, with its members.
type GroupInfo struct {
	Name    string                        `json:"name"`
	Admin   bool                          `json:"admin"`
	Allow   []string                      `json:"allow"`
	Tools   map[string][]string           `json:"tools,omitempty"`
	Quota   map[string]map[string]float64 `json:"quota,omitempty"`
	Budget  map[string]float64            `json:"budget,omitempty"`
	Members []string                      `json:"members"`
	// Source is "config" for a group defined in the configuration file, "console" otherwise.
	Source string `json:"source"`
	// JoinedBy lists the identity-provider groups whose members join at sign-in.
	JoinedBy []string `json:"joined_by,omitempty"`
	// MembersUnknown counts people whose groups could not be read, so Members may be incomplete.
	MembersUnknown int `json:"members_unknown,omitempty"`
	// DisplayName is the optional stored label. Name remains the group ID.
	DisplayName string `json:"-"`
}

// GroupList returns every configured group with its members.
func (s *Service) GroupList() []GroupInfo { return s.GroupListOf(s.People()) }

// GroupListOf is GroupList for a people list the caller already read.
func (s *Service) GroupListOf(people []Person) []GroupInfo {
	groups, _ := s.GroupListWithNames(context.Background(), people)
	return groups
}

// GroupListWithNames returns the configured groups even if the stored groups
// and their display names could not be read. The error reports that failure.
func (s *Service) GroupListWithNames(ctx context.Context, people []Person) ([]GroupInfo, error) {
	members, unknown := map[string][]string{}, 0
	for _, p := range people {
		if p.GroupsUnknown {
			unknown++
		}
		for _, g := range p.Groups {
			members[g] = append(members[g], p.User)
		}
	}
	var out []GroupInfo
	added := s.groupAllowList()
	byID := make(map[string]int, len(s.cfg.Groups))
	for name, g := range s.cfg.Groups {
		byID[name] = len(out)
		m := members[name]
		if m == nil {
			m = []string{}
		}
		out = append(out, GroupInfo{Name: name, Admin: g.Admin, Allow: append(append([]string(nil), g.Allow...), added[name]...), Tools: g.Tools, Quota: g.Quota, Budget: g.Budget, Members: m,
			Source: "config", JoinedBy: s.claimsForGroup(name), MembersUnknown: unknown})
	}
	// 同时合并数据库 groups 表中的持久化组织分组，避免未写进 YAML 时界面和权限失灵。
	pools, err := s.ListGroupSharedPools(ctx)
	if errors.Is(err, ErrNoStore) {
		// A configuration-only service has no stored groups.
		err = nil
	}
	if err == nil {
		for _, pool := range pools {
			displayName := strings.TrimSpace(pool.Name)
			if i, ok := byID[pool.GroupID]; ok {
				out[i].DisplayName = displayName
				continue
			}
			byID[pool.GroupID] = len(out)
			m := members[pool.GroupID]
			if m == nil {
				m = []string{}
			}
			out = append(out, GroupInfo{
				Name:        pool.GroupID,
				DisplayName: displayName,
				Admin:       false,
				Allow:       append([]string(nil), added[pool.GroupID]...),
				Members:     m,
				Source:      "console", MembersUnknown: unknown,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, err
}
