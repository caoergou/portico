// Package hold is the single rule for how long reserved money counts against a
// limit. A hold is live until its stored expires_at; every total, listing and
// cleanup compares that column and nothing derives an expiry from the start.
package hold

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

const (
	// Duration bounds a hold whose request never reports a cost, counted from its start.
	Duration = 24 * time.Hour
	// CanceledDuration is what remains after a client cancels without reported
	// usage, counted from the end of the request.
	CanceledDuration = 2 * time.Minute
	// RenewEvery and RenewFor keep the hold of a request that outlives Duration.
	RenewEvery = time.Hour
	RenewFor   = 2 * time.Hour

	// Live and Expired take the current time as their one argument.
	Live    = `expires_at > ?`
	Expired = `expires_at <= ?`
	// DeleteExpired removes holds that no longer count.
	DeleteExpired = `DELETE FROM quota_reservations WHERE ` + Expired
	// DeleteExpiredOf does the same for the member that follows it. Transactions of
	// two members that each removed the holds of everybody could wait for each other.
	DeleteExpiredOf = DeleteExpired + ` AND user_id = `

	layout = "2006-01-02T15:04:05.000000000Z"
)

// Timestamp formats t for comparison with stored times.
func Timestamp(t time.Time) string { return t.UTC().Format(layout) }

// End applies the outcome that the same transaction just recorded for a ledger
// row: a known charge removes its hold, a client cancellation without usage
// shortens it, and every other unknown outcome leaves it unchanged.
func End(ctx context.Context, tx *sql.Tx, rebind func(string) string, attemptID string) error {
	if _, err := tx.ExecContext(ctx, rebind(`DELETE FROM quota_reservations WHERE request_id = (
		SELECT request_id FROM ledger_events WHERE id = ? AND microdollars IS NOT NULL
		AND cost_pending = 0 AND price_source <> 'unknown' AND status NOT IN ('unknown','pending')
	)`), attemptID); err != nil {
		return err
	}
	var requestID, settled string
	err := tx.QueryRowContext(ctx, rebind(`SELECT request_id, settled_at FROM ledger_events
		WHERE id = ? AND status = 'aborted' AND cost_pending = 1 AND settled_at IS NOT NULL
		AND input_tokens IS NULL AND output_tokens IS NULL AND COALESCE(dims_json,'[]') IN ('','[]')`), attemptID).Scan(&requestID, &settled)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	ended, err := time.Parse(time.RFC3339Nano, settled)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, rebind(`UPDATE quota_reservations SET expires_at = ? WHERE request_id = ?`),
		Timestamp(ended.Add(CanceledDuration)), requestID)
	return err
}

// SettledOutcome describes the final state of a ledger row that just settled,
// allowing callers that already obtained these fields via UPDATE ... RETURNING
// to finalize quota holds without re-reading ledger_events.
type SettledOutcome struct {
	RequestID       string
	UserID          string
	Status          string
	PriceSource     string
	HasMicros       bool
	CostPending     bool
	HasInputTokens  bool
	HasOutputTokens bool
	HasDims         bool
	SettledAt       time.Time
}

// ClearsHold reports whether the settled outcome establishes a known final
// charge so the pre-egress hold can be deleted immediately.
func (o SettledOutcome) ClearsHold() bool {
	return o.HasMicros && !o.CostPending && o.PriceSource != "unknown" && o.Status != "unknown" && o.Status != "pending"
}

// ShortensHold reports whether a client cancellation left no reported usage,
// shortening the hold to CanceledDuration past SettledAt.
func (o SettledOutcome) ShortensHold() bool {
	return o.Status == "aborted" && o.CostPending && !o.SettledAt.IsZero() && !o.HasInputTokens && !o.HasOutputTokens && !o.HasDims
}

// EndSettled prunes expired holds and applies o in 1-2 SQL statements using
// predicates matching End. When memberScoped is true (PostgreSQL concurrent
// member-lock mode), expiration cleanup is restricted to o.UserID.
func EndSettled(ctx context.Context, tx *sql.Tx, rebind func(string) string, memberScoped bool, now time.Time, o SettledOutcome) error {
	exp := Timestamp(now)
	switch {
	case o.ClearsHold() && o.RequestID != "":
		if memberScoped {
			_, err := tx.ExecContext(ctx, rebind(`DELETE FROM quota_reservations WHERE request_id = ? OR (expires_at <= ? AND user_id = ?)`),
				o.RequestID, exp, o.UserID)
			return err
		}
		_, err := tx.ExecContext(ctx, rebind(`DELETE FROM quota_reservations WHERE request_id = ? OR expires_at <= ?`),
			o.RequestID, exp)
		return err
	case o.ShortensHold() && o.RequestID != "":
		until := Timestamp(o.SettledAt.Add(CanceledDuration))
		if memberScoped {
			_, err := tx.ExecContext(ctx, rebind(`
				WITH expired AS (
					DELETE FROM quota_reservations WHERE expires_at <= ? AND user_id = ?
				)
				UPDATE quota_reservations SET expires_at = ? WHERE request_id = ? AND expires_at > ?
			`), exp, o.UserID, until, o.RequestID, exp)
			return err
		}
		if _, err := tx.ExecContext(ctx, rebind(DeleteExpired), exp); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, rebind(`UPDATE quota_reservations SET expires_at = ? WHERE request_id = ?`),
			until, o.RequestID)
		return err
	default:
		if memberScoped {
			_, err := tx.ExecContext(ctx, rebind(DeleteExpired+` AND user_id = ?`), exp, o.UserID)
			return err
		}
		_, err := tx.ExecContext(ctx, rebind(DeleteExpired), exp)
		return err
	}
}

// Renew keeps the hold of a request that is still running at now.
func Renew(ctx context.Context, tx *sql.Tx, rebind func(string) string, requestID string, now time.Time) error {
	until := Timestamp(now.Add(RenewFor))
	_, err := tx.ExecContext(ctx, rebind(`UPDATE quota_reservations SET expires_at = ? WHERE request_id = ? AND expires_at < ?
		AND EXISTS(SELECT 1 FROM ledger_events WHERE request_id = ? AND status = 'pending')`), until, requestID, until, requestID)
	return err
}
