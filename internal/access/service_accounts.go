package access

import (
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"
)

var (
	ErrInvalidServiceAccount = errors.New("invalid service account fields")
	ErrServiceRevision       = errors.New("service account revision conflict")
)

// IsServiceAccountID reports whether an ID has the form of one made here.
func IsServiceAccountID(id string) bool {
	raw, ok := strings.CutPrefix(id, serviceAccountPrefix)
	_, err := hex.DecodeString(raw)
	return ok && err == nil && len(raw) == 32
}

const serviceAccountPrefix = "svc_"

type ServiceAccount struct {
	ID       string       `json:"id"`
	Name     string       `json:"name"`
	Kind     string       `json:"kind"`
	Owner    string       `json:"owner"`
	Groups   []string     `json:"groups"`
	Disabled bool         `json:"disabled"`
	Revision uint64       `json:"revision"`
	Keys     []ServiceKey `json:"keys"`
	// BillingGroupID is the explicit assignment, independent of access groups.
	BillingGroupID string `json:"-"`
}

type ServiceKey struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Prefix string `json:"prefix"`
}

type ServiceAccountChange struct {
	Revision *uint64  `json:"revision"`
	Name     string   `json:"name"`
	Owner    string   `json:"owner"`
	Groups   []string `json:"groups"`
}

const serviceAccountSelect = `SELECT p.id, p.name, p.groups_json, p.disabled_at IS NOT NULL, a.owner, a.revision,
	COALESCE(p.primary_billing_group_id, '')
	FROM service_accounts a JOIN principals p ON p.id = a.id`

const hasDelegatedOwner = `EXISTS (SELECT 1 FROM service_account_owner_delegations d WHERE d.account_id = a.id AND d.owner = a.owner)`

func scanServiceAccount(scan func(...any) error) (ServiceAccount, error) {
	a := ServiceAccount{Kind: PrincipalKindService, Keys: []ServiceKey{}}
	var groups string
	if err := scan(&a.ID, &a.Name, &groups, &a.Disabled, &a.Owner, &a.Revision, &a.BillingGroupID); err != nil {
		return a, err
	}
	err := json.Unmarshal([]byte(groups), &a.Groups)
	return a, err
}

func (s *Service) ServiceAccounts(ctx context.Context) ([]ServiceAccount, error) {
	return s.serviceAccounts(ctx, "")
}

// OwnedServiceAccounts returns only accounts the active member can manage.
func (s *Service) OwnedServiceAccounts(ctx context.Context, user string) ([]ServiceAccount, error) {
	if user == "" {
		return nil, ErrNotFound
	}
	return s.serviceAccounts(ctx, user)
}

func (s *Service) serviceAccounts(ctx context.Context, owner string) ([]ServiceAccount, error) {
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrNoStore
	}
	accounts := []ServiceAccount{}
	err := st.WithReadTx(ctx, func(tx *sql.Tx) error {
		var scope string
		var args []any
		if owner != "" {
			active, admin, err := s.serviceOwnerMembershipTx(ctx, tx, owner)
			if err != nil || !active {
				return err
			}
			scope = ` AND a.owner = ?`
			args = append(args, owner)
			if !admin {
				scope += ` AND ` + hasDelegatedOwner
			}
		}
		rows, err := tx.QueryContext(ctx, serviceAccountSelect+` WHERE 1 = 1`+scope+` ORDER BY p.id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		index := map[string]int{}
		for rows.Next() {
			a, err := scanServiceAccount(rows.Scan)
			if err != nil {
				return err
			}
			index[a.ID] = len(accounts)
			accounts = append(accounts, a)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		keys, err := tx.QueryContext(ctx, `SELECT k.user_id, k.id, k.name, k.prefix FROM api_keys k
			JOIN service_accounts a ON a.id = k.user_id
			WHERE k.principal_kind = 'service' AND k.revoked_at IS NULL`+scope+` ORDER BY k.created_at, k.id`, args...)
		if err != nil {
			return err
		}
		defer keys.Close()
		for keys.Next() {
			var id string
			var k ServiceKey
			if err := keys.Scan(&id, &k.ID, &k.Name, &k.Prefix); err != nil {
				return err
			}
			if i, ok := index[id]; ok {
				accounts[i].Keys = append(accounts[i].Keys, k)
			}
		}
		return keys.Err()
	})
	return accounts, err
}

type ServiceOwnerPending struct {
	NeedsDelegation bool   `json:"-"`
	OwnerUnknown    bool   `json:"owner_unknown,omitempty"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	Owner           string `json:"owner"`
}

// Read the same owner facts for the pending list and inside the transfer.
// Provisioned groups replace the configuration, as in activePrincipal.
const ownerFields = `(owner.disabled_at IS NOT NULL OR COALESCE(owner.principal_kind = 'service', FALSE)),
	CASE WHEN owner.provisioned = 1 AND owner.principal_kind <> 'service' THEN owner.groups_json END,
	claims.claims_json`
const ownerJoin = ` LEFT JOIN principals owner ON owner.id = a.owner
	LEFT JOIN oidc_group_claims claims ON claims.user_id = a.owner`

func (s *Service) serviceOwnerMembership(user string, disabled bool, manual, claims sql.NullString) (active, admin bool, err error) {
	u, configured := s.cfg.Users[user]
	if user == "" || disabled || (!configured && !manual.Valid) {
		return false, false, nil
	}
	if manual.Valid {
		u.Groups = nil
		if err := json.Unmarshal([]byte(manual.String), &u.Groups); err != nil {
			return false, false, unreadable("owner groups", err)
		}
	}
	var asserted []string
	if claims.Valid && s.cfg.OIDC != nil && s.cfg.OIDC.GroupsClaim != "" {
		if err := json.Unmarshal([]byte(claims.String), &asserted); err != nil {
			return false, false, unreadable("owner sign-in groups", err)
		}
	}
	m := s.resolveMembership(u.Groups, asserted)
	return true, s.memberAdmin(user, m.groups(), m.admin), nil
}

func (s *Service) serviceOwnerMembershipTx(ctx context.Context, tx *sql.Tx, user string) (active, admin bool, err error) {
	var disabled bool
	var manual, claims sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT `+ownerFields+` FROM (SELECT CAST(? AS TEXT) AS owner) a`+ownerJoin, user).
		Scan(&disabled, &manual, &claims); err != nil {
		return false, false, err
	}
	return s.serviceOwnerMembership(user, disabled, manual, claims)
}

// ServiceAccountsWithOffboardedOwners includes owners who lost management access.
func (s *Service) ServiceAccountsWithOffboardedOwners(ctx context.Context) ([]ServiceOwnerPending, error) {
	return s.ServiceOwnerReviews(ctx, false)
}

// ServiceOwnerReviews optionally includes stopped jobs so the directory can
// delegate one without activating its keys. Only active jobs belong in the inbox.
func (s *Service) ServiceOwnerReviews(ctx context.Context, includeDisabled bool) ([]ServiceOwnerPending, error) {
	out := []ServiceOwnerPending{}
	st := s.SQLiteStore()
	if st == nil {
		return out, nil
	}
	filter := " WHERE p.disabled_at IS NULL"
	if includeDisabled {
		filter = ""
	}
	rows, err := st.readDB().QueryContext(ctx, `SELECT p.id, p.name, a.owner, `+ownerFields+`, `+hasDelegatedOwner+`
		FROM service_accounts a JOIN principals p ON p.id = a.id`+ownerJoin+filter+` ORDER BY p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item ServiceOwnerPending
		var disabled, delegated bool
		var manual, claims sql.NullString
		if err := rows.Scan(&item.ID, &item.Name, &item.Owner, &disabled, &manual, &claims, &delegated); err != nil {
			return nil, err
		}
		active, admin, err := s.serviceOwnerMembership(item.Owner, disabled, manual, claims)
		// Unreadable membership needs review. Other accounts and their disable
		// controls must stay available. A transfer still requires a positive check.
		item.OwnerUnknown = err != nil
		item.NeedsDelegation = active && !admin && !delegated
		if item.OwnerUnknown || !active || item.NeedsDelegation {
			out = append(out, item)
		}
	}
	return out, rows.Err()
}

// ServiceAccountsNeedingOwner returns the IDs of the same accounts for pending work.
func (s *Service) ServiceAccountsNeedingOwner(ctx context.Context) ([]string, error) {
	accounts, err := s.ServiceAccountsWithOffboardedOwners(ctx)
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(accounts))
	for i, a := range accounts {
		ids[i] = a.ID
	}
	return ids, nil
}

func (s *Service) servicePrincipal(key StoredKey) (*Principal, error) {
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrUnauthenticated
	}
	p := &Principal{User: key.User, KeyName: key.Name, Kind: PrincipalKindService}
	var groups string
	err := st.readDB().QueryRow(`SELECT p.name, p.groups_json FROM principals p
		JOIN api_keys k ON k.user_id = p.id
		WHERE k.id = ? AND k.revoked_at IS NULL AND p.id = ? AND p.principal_kind = 'service' AND p.disabled_at IS NULL`, key.ID, key.User).Scan(&p.Name, &groups)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, unreadable("service account", err)
	}
	if err != nil {
		return nil, ErrUnauthenticated
	}
	if err := json.Unmarshal([]byte(groups), &p.Groups); err != nil {
		return nil, unreadable("groups of a service account", err)
	}
	return p, nil
}

func (s *Service) validateServiceGroupsTx(ctx context.Context, st *SQLiteStore, tx *sql.Tx, groups []string) ([]byte, error) {
	groups = append([]string{}, groups...)
	sort.Strings(groups)
	for i, group := range groups {
		known, err := s.isKnownGroupTx(ctx, st, tx, group)
		if err != nil {
			return nil, err
		}
		if !known || (i > 0 && groups[i-1] == group) {
			return nil, ErrInvalidServiceAccount
		}
	}
	return json.Marshal(groups)
}

func insertServiceAccountTx(ctx context.Context, tx *sql.Tx, id, name, owner, groups, now string) error {
	if _, err := tx.ExecContext(ctx, `INSERT INTO principals (id,name,groups_json,source,provisioned,principal_kind,created_at,updated_at) VALUES (?, ?, ?, 'service', 0, 'service', ?, ?)`, id, name, groups, now, now); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO service_accounts (id, owner, revision) VALUES (?, ?, 1)`, id, owner)
	return err
}

// SaveServiceAccount creates an account at revision 0 or replaces its metadata at the supplied revision.
func (s *Service) SaveServiceAccount(ctx context.Context, id string, in ServiceAccountChange, ev AuditEvent) (ServiceAccount, error) {
	create := id == ""
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || len(in.Name) > 128 {
		return ServiceAccount{}, ErrInvalidServiceAccount
	}
	if in.Owner == "" || (create && in.Owner != ev.Actor) {
		return ServiceAccount{}, ErrInvalidServiceAccount
	}
	ev.Action, ev.ChangedFields = "service_account.update", []string{"name", "groups", "owner", "revision"}
	if create {
		ev.Action = "service_account.create"
	}
	return s.changeServiceAccount(ctx, id, in.Revision, ev, nil, func(st *SQLiteStore, tx *sql.Tx, id, now string) error {
		active, admin, err := s.serviceOwnerMembershipTx(ctx, tx, in.Owner)
		if err != nil {
			return err
		}
		var delegated bool
		if active && !admin && !create {
			err := tx.QueryRowContext(ctx, `SELECT `+hasDelegatedOwner+` FROM service_accounts a WHERE a.id = ? AND a.owner = ?`, id, in.Owner).Scan(&delegated)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		if !active || (!admin && !delegated) {
			return ErrInvalidServiceAccount
		}
		groups, err := s.validateServiceGroupsTx(ctx, st, tx, in.Groups)
		if err != nil {
			return err
		}
		if create {
			return insertServiceAccountTx(ctx, tx, id, in.Name, in.Owner, string(groups), now)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE service_accounts SET owner = ? WHERE id = ?`, in.Owner, id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM service_account_owner_delegations WHERE account_id = ? AND owner <> ?`, id, in.Owner); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE principals SET name = ?, groups_json = ?, updated_at = ? WHERE id = ?`, in.Name, string(groups), now, id)
		return err
	})
}

func (s *Service) SetServiceAccountDisabled(ctx context.Context, id string, rev *uint64, disabled bool, ev AuditEvent) (ServiceAccount, error) {
	ev.Action, ev.ChangedFields = "service_account.enable", []string{"disabled_at", "revision"}
	if disabled {
		ev.Action = "service_account.disable"
		_ = s.flushAllKeyUse(ctx)
	}
	return s.changeServiceAccount(ctx, id, rev, ev, nil, func(_ *SQLiteStore, tx *sql.Tx, id, now string) error {
		var at any
		if disabled {
			at = now
		}
		_, err := tx.ExecContext(ctx, `UPDATE principals SET disabled_at = ?, updated_at = ? WHERE id = ?`, at, now, id)
		return err
	})
}

func (s *Service) IssueServiceKey(ctx context.Context, id string, in ServiceAccountChange, ev AuditEvent) (uint64, ServiceKey, string, error) {
	return s.issueServiceKey(ctx, id, in, ev, nil)
}

func (s *Service) IssueOwnedServiceKey(ctx context.Context, id string, in ServiceAccountChange, ev AuditEvent) (uint64, ServiceKey, string, error) {
	return s.issueServiceKey(ctx, id, in, ev, func(tx *sql.Tx) error {
		return s.requireServiceOwnerTx(ctx, tx, id, ev.Actor, true)
	})
}

func (s *Service) issueServiceKey(ctx context.Context, id string, in ServiceAccountChange, ev AuditEvent, authorize func(*sql.Tx) error) (uint64, ServiceKey, string, error) {
	name := strings.TrimSpace(in.Name)
	if name == "" || len(name) > 128 {
		return 0, ServiceKey{}, "", ErrInvalidServiceAccount
	}
	plain, prefix, err := GeneratePersonalKey()
	if err != nil {
		return 0, ServiceKey{}, "", err
	}
	k := ServiceKey{ID: newID(), Name: name, Prefix: prefix}
	ev.Action, ev.ChangedFields, ev.Summary = "service_account.key.issue", []string{"keys", "revision"}, k.ID
	ev.Changes = []AuditChange{{Field: "key_created", To: SafeKeyLabel(name, prefix)}}
	a, err := s.changeServiceAccount(ctx, id, in.Revision, ev, authorize, func(_ *SQLiteStore, tx *sql.Tx, id, now string) error {
		key := StoredKey{ID: k.ID, User: id, Name: k.Name, Prefix: k.Prefix, Hash: hashKey(plain)}
		return insertAPIKeyTx(ctx, tx, key, PrincipalKindService, now)
	})
	if err != nil {
		return 0, ServiceKey{}, "", err
	}
	return a.Revision, k, plain, nil
}

func (s *Service) RevokeServiceKey(ctx context.Context, id, key string, rev *uint64, ev AuditEvent) (uint64, error) {
	return s.revokeServiceKey(ctx, id, key, rev, ev, nil)
}

func (s *Service) RevokeOwnedServiceKey(ctx context.Context, id, key string, rev *uint64, ev AuditEvent) (uint64, error) {
	return s.revokeServiceKey(ctx, id, key, rev, ev, func(tx *sql.Tx) error {
		return s.requireServiceOwnerTx(ctx, tx, id, ev.Actor, false)
	})
}

func (s *Service) revokeServiceKey(ctx context.Context, id, key string, rev *uint64, ev AuditEvent, authorize func(*sql.Tx) error) (uint64, error) {
	ev.Action, ev.ChangedFields, ev.Summary = "service_account.key.revoke", []string{"keys", "revision"}, key
	ev.Changes = []AuditChange{{Field: "key_revoked"}}
	a, err := s.changeServiceAccount(ctx, id, rev, ev, authorize, func(_ *SQLiteStore, tx *sql.Tx, id, now string) error {
		var name, prefix string
		err := tx.QueryRowContext(ctx, `UPDATE api_keys SET revoked_at = ? WHERE id = ? AND user_id = ? AND principal_kind = 'service' AND revoked_at IS NULL
			RETURNING COALESCE(name, ''), COALESCE(prefix, '')`, now, key, id).Scan(&name, &prefix)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		ev.Changes[0].To = SafeKeyLabel(name, prefix) // the record is written after this
		return err
	})
	return a.Revision, err
}

func (s *Service) newServiceAccountID() (string, error) {
	id := serviceAccountPrefix + randomHexID(16)
	if _, exists := s.cfg.Users[id]; exists {
		return "", ErrServiceRevision
	}
	for _, key := range s.cfg.Keys {
		if key.User == id {
			return "", ErrServiceRevision
		}
	}
	return id, nil
}

func (s *Service) changeServiceAccount(ctx context.Context, id string, rev *uint64, ev AuditEvent, authorize func(*sql.Tx) error, apply func(*SQLiteStore, *sql.Tx, string, string) error) (ServiceAccount, error) {
	create := id == "" && ev.Action == "service_account.create"
	if rev == nil || (*rev == 0) != create {
		return ServiceAccount{}, ErrInvalidServiceAccount
	}
	st := s.SQLiteStore()
	if st == nil {
		return ServiceAccount{}, ErrNoStore
	}
	if create {
		var err error
		id, err = s.newServiceAccountID()
		if err != nil {
			return ServiceAccount{}, err
		}
	}
	ev.TargetKind, ev.TargetID = "service_account", id
	var a, before ServiceAccount
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if authorize != nil {
			if err := authorize(tx); err != nil {
				return err
			}
		}
		if !create {
			err := tx.QueryRowContext(ctx, `UPDATE service_accounts SET revision = revision + 1 WHERE id = ? AND revision = ? RETURNING revision`, id, *rev).Scan(new(uint64))
			if errors.Is(err, sql.ErrNoRows) {
				if err := tx.QueryRowContext(ctx, `SELECT revision FROM service_accounts WHERE id = ?`, id).Scan(new(uint64)); errors.Is(err, sql.ErrNoRows) {
					return ErrNotFound
				} else if err != nil {
					return err
				}
				return ErrServiceRevision
			}
			if err != nil {
				return err
			}
			if before, err = scanServiceAccount(tx.QueryRowContext(ctx, serviceAccountSelect+` WHERE p.id = ?`, id).Scan); err != nil {
				return err
			}
		}
		if err := apply(st, tx, id, formatTimeRFC3339Nano(time.Now())); err != nil {
			return err
		}
		var err error
		a, err = scanServiceAccount(tx.QueryRowContext(ctx, serviceAccountSelect+` WHERE p.id = ?`, id).Scan)
		if err != nil {
			return err
		}
		ev.TargetName = a.Name
		if ev.Action == "service_account.create" || ev.Action == "service_account.update" || ev.Action == "service_account.transfer" {
			var changes AuditChanges
			changes.Add("", "name", before.Name, a.Name)
			from, err := s.memberLabelTx(ctx, st, tx, before.Owner)
			if err != nil {
				return err
			}
			to, err := s.memberLabelTx(ctx, st, tx, a.Owner)
			if err != nil {
				return err
			}
			if before.Owner != a.Owner {
				changes.AddNames("owner", from, to)
			}
			if ev.Action == "service_account.transfer" {
				changes.Add("", "owner_management", "", "true")
			}
			changes.Add("", "groups", strings.Join(before.Groups, ", "), strings.Join(a.Groups, ", "))
			ev.Changes, ev.ChangedFields = changes.List, changes.Fields()
		}
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return ServiceAccount{}, err
	}
	return a, nil
}
