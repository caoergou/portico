package quota

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/quota/hold"
)

// ErrReservationReleased refuses a new hold for a request whose hold an administrator released.
var ErrReservationReleased = errors.New("reservation released by an administrator")

// ErrHoldNotFound reports that the member has no live hold for the request.
var ErrHoldNotFound = errors.New("reservation hold not found")

// Hold is the administrator view of one live reservation; it carries no request content.
type Hold struct {
	RequestID string    `json:"request_id"`
	Currency  string    `json:"currency"`
	Amount    int64     `json:"amount"`
	HeldUntil time.Time `json:"held_until"`
}

// What the request behind a hold is doing.
const (
	HoldRunning     = "running"     // it has not ended
	HoldUnconfirmed = "unconfirmed" // it ended and its cost is unknown
)

// ListedHold is a hold with what an administrator needs to judge it.
type ListedHold struct {
	Hold
	State     string     `json:"state"`
	Model     string     `json:"model,omitempty"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
}

// ListHoldsTx returns the member's holds that still count against a limit at now.
// A hold without a ledger row belongs to a request that is about to be sent.
func ListHoldsTx(ctx context.Context, tx *sql.Tx, user string, now time.Time) ([]ListedHold, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.request_id,r.currency,r.amount,r.expires_at,r.created_at,
		COALESCE(l.status,'pending'),COALESCE(NULLIF(l.requested_model,''),l.capability,''),l.settled_at
		FROM quota_reservations r LEFT JOIN ledger_events l ON l.request_id=r.request_id
		WHERE r.user_id=? AND r.`+hold.Live+` ORDER BY r.created_at, r.request_id, l.created_at`, user, timestamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	holds := []ListedHold{}
	for rows.Next() {
		h := ListedHold{State: HoldUnconfirmed}
		var expires, started, status string
		var settled sql.NullString
		if err := rows.Scan(&h.RequestID, &h.Currency, &h.Amount, &expires, &started, &status, &h.Model, &settled); err != nil {
			return nil, err
		}
		if h.HeldUntil, err = time.Parse(time.RFC3339Nano, expires); err != nil {
			return nil, err
		}
		if h.StartedAt, err = time.Parse(time.RFC3339Nano, started); err != nil {
			return nil, err
		}
		if settled.Valid && settled.String != "" {
			at, err := time.Parse(time.RFC3339Nano, settled.String)
			if err != nil {
				return nil, err
			}
			h.EndedAt = &at
		}
		h.Model = strings.TrimPrefix(h.Model, "model:")
		if status == "pending" {
			h.State, h.EndedAt = HoldRunning, nil
		}
		// A request with several ledger rows runs until all of them ended.
		if n := len(holds); n > 0 && holds[n-1].RequestID == h.RequestID {
			if holds[n-1].State == HoldUnconfirmed {
				holds[n-1] = h
			}
			continue
		}
		holds = append(holds, h)
	}
	return holds, rows.Err()
}

// ReleaseHoldTx removes one live hold under the settlement transaction rules and
// records the release so later attempts of the same request cannot hold again.
func ReleaseHoldTx(ctx context.Context, tx *sql.Tx, user, requestID string, now time.Time) (Hold, error) {
	if _, err := tx.ExecContext(ctx, hold.DeleteExpired, timestamp(now)); err != nil {
		return Hold{}, err
	}
	if _, err := tx.ExecContext(ctx, deleteOldReleases, timestamp(now.Add(-HoldDuration))); err != nil {
		return Hold{}, err
	}
	var h Hold
	var expires string
	err := tx.QueryRowContext(ctx, `SELECT request_id,currency,amount,expires_at FROM quota_reservations
		WHERE request_id=? AND user_id=?`, requestID, user).Scan(&h.RequestID, &h.Currency, &h.Amount, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return Hold{}, ErrHoldNotFound
	}
	if err != nil {
		return Hold{}, err
	}
	if h.HeldUntil, err = time.Parse(time.RFC3339Nano, expires); err != nil {
		return Hold{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM quota_reservations WHERE request_id=?`, requestID); err != nil {
		return Hold{}, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO quota_released(request_id,user_id,released_at) VALUES(?,?,?)
		ON CONFLICT(request_id) DO NOTHING`, requestID, user, timestamp(now))
	return h, err
}

// deleteOldReleases removes the marks of holds that an administrator released.
const deleteOldReleases = `DELETE FROM quota_released WHERE released_at <= ?`

// releasedTx refuses a request whose hold an administrator released.
func releasedTx(ctx context.Context, tx *sql.Tx, requestID string) error {
	var released bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM quota_released WHERE request_id=?)`, requestID).Scan(&released); err != nil {
		return err
	}
	if released {
		return ErrReservationReleased
	}
	return nil
}
