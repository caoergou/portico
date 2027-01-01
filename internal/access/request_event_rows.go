package access

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

// RequestEventRows returns the fields needed to classify, price and name request events.
// The skipped providers can hold the only proof that nothing was sent.
// The caller must close the snapshot. Pages wait for these rows, so they come from
// the concurrent readers: neither a settlement nor a running export delays them.
func (s *SQLiteStore) RequestEventRows(ctx context.Context, from, through time.Time) (*sql.Rows, error) {
	orderTie := "rowid DESC"
	if s.Dialect() == db.DialectPostgres {
		orderTie = "id DESC"
	}
	return s.readDB().QueryContext(ctx, s.rebind(`
		SELECT created_at, request_id, user_id, principal_kind, COALESCE(client, '') AS client, capability, requested_model, status, error_code,
			   microdollars, currency, price_source, cost_pending, cost_estimated, deployment_id, plugin, dims_json, attempts_json, skipped_json
		FROM ledger_events
		WHERE created_at >= ? AND created_at <= ?
		ORDER BY created_at DESC, `+orderTie), formatTimeRFC3339Nano(from), formatTimeRFC3339Nano(through))
}

// FailedSince looks for a request with one of these errors at or after since.
// The console asks with every page, so it does not wait for the writer.
func (s *SQLiteStore) FailedSince(ctx context.Context, since time.Time, codes ...string) (found bool, err error) {
	args := []any{formatTimeRFC3339Nano(since)}
	for _, code := range codes {
		args = append(args, code)
	}
	err = s.readDB().QueryRowContext(ctx, s.rebind(`SELECT EXISTS(SELECT 1 FROM ledger_events WHERE created_at >= ? AND error_code IN (NULL`+
		strings.Repeat(",?", len(codes))+`))`), args...).Scan(&found)
	return found, err
}
