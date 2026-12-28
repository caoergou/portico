package access

import (
	"context"
	"database/sql"
	"time"
)

// RouteHealthChange captures routing metadata only. RequestID is empty for unmetered operations.
type RouteHealthChange struct {
	ID           int64
	Time         time.Time
	ConnectionID string
	PublicModel  string
	State        string
	RequestID    string
}

// RecordRouteHealth appends a batch outside the billing and configuration transactions.
// Removing old rows only on write keeps every statistics read side-effect free.
func (s *SQLiteStore) RecordRouteHealth(ctx context.Context, batch []RouteHealthChange) error {
	if s == nil {
		return ErrNoStore
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var latest time.Time
		for _, e := range batch {
			if _, err := tx.ExecContext(ctx, `INSERT INTO route_health_history
				(occurred_at, connection_id, public_model, state, request_id) VALUES (?, ?, ?, ?, NULLIF(?, ''))`,
				formatTimeRFC3339Nano(e.Time), e.ConnectionID, e.PublicModel, e.State, e.RequestID); err != nil {
				return err
			}
			if e.Time.After(latest) {
				latest = e.Time
			}
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM route_health_history WHERE occurred_at < ?`,
			formatTimeRFC3339Nano(latest.Add(-24*time.Hour)))
		return err
	})
}

// RecentRouteHealth reads one bounded snapshot. One extra row tells us about truncation.
func (s *SQLiteStore) RecentRouteHealth(ctx context.Context, now time.Time) ([]RouteHealthChange, bool, error) {
	if s == nil {
		return nil, false, ErrNoStore
	}
	const limit = 100
	rows, err := s.readDB().QueryContext(ctx, `SELECT id, occurred_at, connection_id, public_model, state, COALESCE(request_id, '')
		FROM route_health_history WHERE occurred_at BETWEEN ? AND ? ORDER BY occurred_at DESC, id DESC LIMIT ?`,
		formatTimeRFC3339Nano(now.Add(-24*time.Hour)), formatTimeRFC3339Nano(now), limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var events []RouteHealthChange
	for rows.Next() {
		if len(events) == limit {
			return events, true, nil
		}
		var e RouteHealthChange
		var stamp string
		if err := rows.Scan(&e.ID, &stamp, &e.ConnectionID, &e.PublicModel, &e.State, &e.RequestID); err != nil {
			return nil, false, err
		}
		if e.Time, err = parseTimeFlexible(stamp); err != nil {
			return nil, false, err
		}
		events = append(events, e)
	}
	return events, false, rows.Err()
}
