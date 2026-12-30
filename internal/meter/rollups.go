package meter

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/quota/cost"
)

// RollupBucketStart truncates t to its UTC hour bucket formatted identically
// to ledger_events.created_at (RFC3339Nano UTC).
func RollupBucketStart(t time.Time) string {
	return t.UTC().Truncate(time.Hour).Format("2006-01-02T15:04:05.000000000Z")
}

// shouldRollupSettlement matches quota.totals eligibility so rollup rows stay
// exact with settled ledger_events spend.
func shouldRollupSettlement(userID, capability, status, priceSource string, costPending, quotaExempt bool, micro *int64) bool {
	if userID == "" || micro == nil || costPending || quotaExempt {
		return false
	}
	if priceSource == "unknown" {
		return false
	}
	if status == "denied" || status == "unknown" || status == "pending" {
		return false
	}
	if strings.HasPrefix(capability, "channel:probe/") {
		return false
	}
	return true
}

// upsertUsageRollupTx atomically adds one settled attempt's cost and request
// count into usage_window_rollups inside the caller's settlement transaction.
func upsertUsageRollupTx(ctx context.Context, d db.Dialect, tx *sql.Tx, scopeKind, scopeID string, createdAt time.Time, currency string, micros int64) error {
	if scopeKind == "" || scopeID == "" || currency == "" || createdAt.IsZero() {
		return nil
	}
	bucket := RollupBucketStart(createdAt)
	_, err := tx.ExecContext(ctx, db.Rebind(d, `
		INSERT INTO usage_window_rollups (scope_kind, scope_id, bucket_start, currency, settled_micros, request_count)
		VALUES (?, ?, ?, ?, ?, 1)
		ON CONFLICT (scope_kind, scope_id, bucket_start, currency) DO UPDATE SET
			settled_micros = CASE WHEN usage_window_rollups.settled_micros < 0 OR usage_window_rollups.settled_micros <> CAST(usage_window_rollups.settled_micros AS BIGINT)
				THEN usage_window_rollups.settled_micros -- a damaged total must stay visible
				ELSE usage_window_rollups.settled_micros + excluded.settled_micros END,
			request_count = usage_window_rollups.request_count + 1
	`), scopeKind, scopeID, bucket, currency, micros)
	return err
}

// PruneLedgerEvents deletes settled raw ledger_events rows older than
// retentionDays before now, with the stored text of their calls, while leaving
// usage_window_rollups permanently intact.
// Returns 0, nil if retentionDays <= 0 or no store is attached.
func (l *Ledger) PruneLedgerEvents(ctx context.Context, retentionDays int, now time.Time) (int64, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	st := l.attachedStore()
	if st == nil {
		return 0, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cutoff := formatTimeRFC3339Nano(now.UTC().AddDate(0, 0, -retentionDays))
	d := storeDialect(st)
	var deleted int64
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, db.Rebind(d, `
			DELETE FROM ledger_events
			WHERE status <> 'pending' AND created_at < ?
		`), cutoff)
		if err != nil {
			return err
		}
		if n, affErr := res.RowsAffected(); affErr == nil {
			deleted = n
		}
		for _, table := range []string{"attempt_exchanges", "request_uploads", "request_sources", "request_origins"} {
			if _, err := tx.ExecContext(ctx, db.Rebind(d, `DELETE FROM `+table+` WHERE created_at < ?`), cutoff); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return deleted, nil
}

// ReadRollupTotals sums usage_window_rollups for (scopeKind, scopeID) across
// [start, end) per currency without scanning raw ledger_events.
func ReadRollupTotals(ctx context.Context, st LedgerStore, scopeKind, scopeID string, start, end time.Time) (map[string]int64, int64, error) {
	if isNilStore(st) {
		return nil, 0, errors.New("meter: nil ledger store")
	}
	d := storeDialect(st)
	totals := map[string]int64{}
	var reqCount int64
	err := st.WithTx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, db.Rebind(d, `
			SELECT currency, SUM(settled_micros), SUM(request_count)
			FROM usage_window_rollups
			WHERE scope_kind = ? AND scope_id = ? AND bucket_start >= ? AND bucket_start < ?
			  AND NOT `+cost.InvalidCurrencySQL+`
			GROUP BY currency
		`), scopeKind, scopeID, RollupBucketStart(start), RollupBucketStart(end))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cur string
			var sumMicros, cnt int64
			if err := rows.Scan(&cur, &sumMicros, &cnt); err != nil {
				return err
			}
			cur = cost.SettlementCurrency(cur)
			if cur == "" {
				continue
			}
			if sumMicros < 0 {
				return errors.New("meter: negative hourly cost total")
			}
			totals[cur] = saturatingAddInt64(totals[cur], sumMicros)
			reqCount += cnt
		}
		return rows.Err()
	})
	return totals, reqCount, err
}
