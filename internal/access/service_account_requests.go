package access

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"
)

const (
	serviceRequestPending  = "pending"
	serviceRequestApproved = "approved"
	serviceRequestRejected = "rejected"
)

type ServiceAccountRequest struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Requester string `json:"requester"`
	Status    string `json:"status"`
	Revision  uint64 `json:"revision"`
	AccountID string `json:"account_id"`
}

const serviceAccountRequestSelect = `SELECT id, name, requester, status, revision, COALESCE(account_id, '') FROM service_account_requests`

func scanServiceAccountRequest(scan func(...any) error) (ServiceAccountRequest, error) {
	var r ServiceAccountRequest
	err := scan(&r.ID, &r.Name, &r.Requester, &r.Status, &r.Revision, &r.AccountID)
	return r, err
}

// ServiceAccountRequests lists a member's own requests. The authorized admin
// surface uses an empty user to select the pending queue.
func (s *Service) ServiceAccountRequests(ctx context.Context, user string) ([]ServiceAccountRequest, error) {
	st := s.SQLiteStore()
	if st == nil {
		return nil, ErrNoStore
	}
	query, arg := serviceAccountRequestSelect+` WHERE requester = ?`, user
	if user == "" {
		query, arg = serviceAccountRequestSelect+` WHERE status = ?`, serviceRequestPending
	}
	rows, err := st.readDB().QueryContext(ctx, query+` ORDER BY created_at, id`, arg)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []ServiceAccountRequest{}
	for rows.Next() {
		r, err := scanServiceAccountRequest(rows.Scan)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RequestServiceAccount records the name requested by an active member.
func (s *Service) RequestServiceAccount(ctx context.Context, in ServiceAccountChange, ev AuditEvent) (ServiceAccountRequest, error) {
	name := strings.TrimSpace(in.Name)
	if in.Revision == nil || *in.Revision != 0 || name == "" || name == "." || name == ".." || len(name) > 128 {
		return ServiceAccountRequest{}, ErrInvalidServiceAccount
	}
	st := s.SQLiteStore()
	if st == nil {
		return ServiceAccountRequest{}, ErrNoStore
	}
	r := ServiceAccountRequest{ID: randomHexID(16), Name: name, Requester: ev.Actor, Status: serviceRequestPending, Revision: 1}
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		active, _, err := s.serviceOwnerMembershipTx(ctx, tx, r.Requester)
		if err != nil {
			return err
		}
		if !active {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_account_requests (id, name, requester, status, revision, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`, r.ID, r.Name, r.Requester, r.Status, r.Revision, formatTimeRFC3339Nano(s.now())); err != nil {
			return err
		}
		ev.Action, ev.TargetKind, ev.TargetID, ev.TargetName = "service_account.request", "service_account_request", r.ID, r.Name
		ev.ChangedFields = []string{"name", "status"}
		ev.Changes = []AuditChange{{Field: "status", To: r.Status}}
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return ServiceAccountRequest{}, err
	}
	return r, nil
}

// DecideServiceAccountRequest changes a pending request at the supplied revision.
// Approval creates the account and delegates its management in the same transaction.
func (s *Service) DecideServiceAccountRequest(ctx context.Context, requestID string, approve bool, in ServiceAccountChange, ev AuditEvent) (ServiceAccountRequest, error) {
	if in.Revision == nil || *in.Revision == 0 {
		return ServiceAccountRequest{}, ErrInvalidServiceAccount
	}
	st := s.SQLiteStore()
	if st == nil {
		return ServiceAccountRequest{}, ErrNoStore
	}
	var r ServiceAccountRequest
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if err := s.requireServiceAccountAdminTx(ctx, tx, ev.Actor); err != nil {
			return err
		}
		var err error
		r, err = scanServiceAccountRequest(tx.QueryRowContext(ctx, serviceAccountRequestSelect+` WHERE id = ?`, requestID).Scan)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if r.Revision != *in.Revision || r.Status != serviceRequestPending {
			return ErrServiceRevision
		}
		if ev.Actor == r.Requester {
			return ErrInvalidServiceAccount
		}

		var accountID any
		r.Status = serviceRequestRejected
		ev.Action = "service_account.request.reject"
		if approve {
			active, _, err := s.serviceOwnerMembershipTx(ctx, tx, r.Requester)
			if err != nil {
				return err
			}
			if !active {
				return ErrInvalidServiceAccount
			}
			groups, err := s.validateServiceGroupsTx(ctx, st, tx, in.Groups)
			if err != nil {
				return err
			}
			r.AccountID, err = s.newServiceAccountID()
			if err != nil {
				return err
			}
			if err := insertServiceAccountTx(ctx, tx, r.AccountID, r.Name, r.Requester, string(groups), formatTimeRFC3339Nano(s.now())); err != nil {
				return err
			}
			if err := delegateServiceAccountOwnerTx(ctx, tx, r.AccountID, r.Requester); err != nil {
				return err
			}
			accountID = r.AccountID
			r.Status = serviceRequestApproved
			ev.Action = "service_account.request.approve"
		}

		err = tx.QueryRowContext(ctx, `UPDATE service_account_requests SET status = ?, account_id = ?, revision = revision + 1
			WHERE id = ? AND status = ? AND revision = ? RETURNING revision`,
			r.Status, accountID, requestID, serviceRequestPending, *in.Revision).Scan(&r.Revision)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrServiceRevision
		}
		if err != nil {
			return err
		}

		ev.TargetKind, ev.TargetID, ev.TargetName = "service_account_request", r.ID, r.Name
		var changes AuditChanges
		changes.Add("", "status", serviceRequestPending, r.Status)
		if approve {
			owner, err := s.memberLabelTx(ctx, st, tx, r.Requester)
			if err != nil {
				return err
			}
			changes.Add("", "account_id", "", r.AccountID)
			changes.AddNames("owner", "", owner)
			groups := slices.Clone(in.Groups)
			slices.Sort(groups)
			changes.Add("", "groups", "", strings.Join(groups, ", "))
		}
		ev.Changes, ev.ChangedFields = changes.List, changes.Fields()
		_, err = st.InsertAuditEventTx(ctx, tx, ev)
		return err
	})
	if err != nil {
		return ServiceAccountRequest{}, err
	}
	return r, nil
}

// TransferServiceAccount delegates key management to the new active owner.
func (s *Service) TransferServiceAccount(ctx context.Context, id string, in ServiceAccountChange, ev AuditEvent) (ServiceAccount, error) {
	if in.Owner == "" {
		return ServiceAccount{}, ErrInvalidServiceAccount
	}
	ev.Action = "service_account.transfer"
	return s.changeServiceAccount(ctx, id, in.Revision, ev, func(tx *sql.Tx) error {
		return s.requireServiceAccountAdminTx(ctx, tx, ev.Actor)
	}, func(_ *SQLiteStore, tx *sql.Tx, id, _ string) error {
		active, _, err := s.serviceOwnerMembershipTx(ctx, tx, in.Owner)
		if err != nil {
			return err
		}
		if !active {
			return ErrInvalidServiceAccount
		}
		if _, err := tx.ExecContext(ctx, `UPDATE service_accounts SET owner = ? WHERE id = ?`, in.Owner, id); err != nil {
			return err
		}
		return delegateServiceAccountOwnerTx(ctx, tx, id, in.Owner)
	})
}

func delegateServiceAccountOwnerTx(ctx context.Context, tx *sql.Tx, accountID, owner string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO service_account_owner_delegations (account_id, owner) VALUES (?, ?)
		ON CONFLICT (account_id) DO UPDATE SET owner = excluded.owner`, accountID, owner)
	return err
}

func (s *Service) requireServiceAccountAdminTx(ctx context.Context, tx *sql.Tx, user string) error {
	_, admin, err := s.serviceOwnerMembershipTx(ctx, tx, user)
	if err != nil {
		return err
	}
	if !admin {
		return ErrNotFound
	}
	return nil
}

func (s *Service) requireServiceOwnerTx(ctx context.Context, tx *sql.Tx, id, user string, requireEnabled bool) error {
	var disabled, delegated bool
	err := tx.QueryRowContext(ctx, `SELECT p.disabled_at IS NOT NULL, `+hasDelegatedOwner+`
		FROM service_accounts a JOIN principals p ON p.id = a.id WHERE a.id = ? AND a.owner = ?`, id, user).Scan(&disabled, &delegated)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if requireEnabled && disabled {
		return ErrNotFound
	}
	active, admin, err := s.serviceOwnerMembershipTx(ctx, tx, user)
	if err != nil {
		return err
	}
	if !active || (!admin && !delegated) {
		return ErrNotFound
	}
	return nil
}
