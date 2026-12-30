package meter

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/db"
)

// clientRequestsSQL starts at the origins, on idx_request_origins_origin, so
// that records of trials, of tests and from before origins are not read.
// CROSS JOIN keeps SQLite to that order.
const clientRequestsSQL = `SELECT e.request_id, e.capability, e.status, e.error_code, e.attempts_json, e.created_at
	FROM request_origins AS o CROSS JOIN ledger_events AS e
	WHERE e.request_id = o.request_id AND o.origin = ? AND e.capability LIKE 'model:%'`

// mayBeAnswered leaves out records that no rule can read as answered: one needs
// a successful status, or a call that succeeded.
const mayBeAnswered = ` AND (e.status IN ('ok', 'succeeded', 'success') OR e.attempts_json LIKE '%"status":"ok"%')`

const clientRequestsOrder = ` ORDER BY o.created_at DESC, o.request_id DESC LIMIT ? OFFSET ?`

// FindClientRequest visits the model requests of clients, newest first, until
// visit returns true. Rows have what EachOutline gives without evidence. With
// answerable it leaves out records that cannot be answered.
func (l *Ledger) FindClientRequest(ctx context.Context, answerable bool, visit func(Row) bool) error {
	wanted := func(r Row) bool { return r.Origin == OriginClient && strings.HasPrefix(r.Capability, "model:") }
	st := l.attachedStore()
	if st == nil {
		var rows []Row
		if err := l.Each(func(r Row) {
			if wanted(r) {
				rows = append(rows, r)
			}
		}); err != nil {
			return err
		}
		slices.SortStableFunc(rows, func(a, b Row) int { return a.Time.Compare(b.Time) })
		for _, r := range slices.Backward(rows) {
			if visit(r) {
				break
			}
		}
		return nil
	}
	query := clientRequestsSQL
	if answerable {
		query += mayBeAnswered
	}
	query = db.Rebind(storeDialect(st), query+clientRequestsOrder)
	// Most searches end at the first record; ask for more only while none does.
	for limit, offset := 1, 0; ; limit, offset = min(limit*8, 4096), offset+limit {
		var read int
		var done bool
		err := readStore(ctx, st, query, []any{OriginClient, limit, offset}, func(rows *sql.Rows) error {
			for !done && rows.Next() {
				var r Row
				var attempts sql.RawBytes
				var created string
				if err := rows.Scan(&r.RequestID, &r.Capability, &r.Status, &r.Error, &attempts, &created); err != nil {
					return err
				}
				at, err := parseTimeFlexible(created)
				if err != nil {
					return err
				}
				r.Time, r.Origin, r.Attempts = at.UTC(), OriginClient, outlineAttempts(attempts)
				read++
				done = visit(r)
			}
			return rows.Err()
		})
		if err != nil || done || read < limit {
			return err
		}
	}
}

// HasLegacyAnswer checks records from before the gateway recorded origins.
// They close the guide but do not count as known client requests.
func (l *Ledger) HasLegacyAnswer(ctx context.Context, answered func(Row) bool) (bool, error) {
	st := l.attachedStore()
	found := false
	if st == nil {
		err := l.Each(func(r Row) {
			if !found && r.Origin == "" && strings.HasPrefix(r.Capability, "model:") {
				found = answered(r)
			}
		})
		return found, err
	}
	const query = `SELECT e.status,e.error_code,e.attempts_json FROM ledger_events AS e
 LEFT JOIN request_origins AS o ON o.request_id=e.request_id
 WHERE COALESCE(o.origin,'')='' AND e.capability LIKE 'model:%'` + mayBeAnswered
	err := readStore(ctx, st, query, nil, func(rows *sql.Rows) error {
		for !found && rows.Next() {
			var r Row
			var attempts sql.RawBytes
			if err := rows.Scan(&r.Status, &r.Error, &attempts); err != nil {
				return err
			}
			r.Attempts = outlineAttempts(attempts)
			found = answered(r)
		}
		return rows.Err()
	})
	return found, err
}
