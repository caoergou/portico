package meter

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

// WireText is one side of a call as an administrator may read it. The gateway
// cleans it before it gets here (model.Exchange.Evidence).
type WireText struct {
	Start   string   `json:"start"`             // status line or request line
	Headers []string `json:"headers,omitempty"` // "name: value"
	Body    string   `json:"body,omitempty"`
	Bytes   int64    `json:"bytes"`             // size of the original body
	Cut     bool     `json:"cut,omitempty"`     // the body is longer than what is kept
	Omitted string   `json:"omitted,omitempty"` // why there is no body
}

// AttemptExchange is the text of one failed call.
type AttemptExchange struct {
	Reply   *WireText `json:"reply,omitempty"`
	Request *WireText `json:"request,omitempty"` // only for the fixed request of a test
}

type storedExchange struct {
	requestID, attemptID string
	exchange             AttemptExchange
}

// maxMemoryExchanges bounds the text held without a store.
const maxMemoryExchanges = 200

func (l *Ledger) keepExchanges(requestID string, attempts []Attempt) {
	for _, a := range attempts {
		if a.Exchange != nil {
			l.exchanges = append(l.exchanges, storedExchange{requestID, a.ID, *a.Exchange})
		}
	}
	if n := len(l.exchanges) - maxMemoryExchanges; n > 0 {
		l.exchanges = append([]storedExchange(nil), l.exchanges[n:]...)
	}
}

// dropExchanges forgets the text of rows that left the memory. l.mu is held.
func (l *Ledger) dropExchanges(evicted []Row) {
	if len(l.exchanges) == 0 {
		return
	}
	for _, row := range evicted {
		same := func(r Row) bool { return r.RequestID == row.RequestID }
		if slices.ContainsFunc(l.exchanges, func(e storedExchange) bool { return e.requestID == row.RequestID }) && !slices.ContainsFunc(l.rows, same) {
			l.exchanges = slices.DeleteFunc(l.exchanges, func(e storedExchange) bool { return e.requestID == row.RequestID })
		}
	}
}

// exchangeWriteLimit is how long the text of a failed call may hold up its request.
const exchangeWriteLimit = time.Second

// storeExchanges stores the text of failed calls after their row is committed.
// The text explains a failure and the row carries the money, so an error here is
// logged and nothing else: the record then says that no reply was recorded.
func (l *Ledger) storeExchanges(st LedgerStore, eventID, requestID string, attempts []Attempt) {
	if !slices.ContainsFunc(attempts, func(a Attempt) bool { return a.Exchange != nil }) {
		return
	}
	// The request may be canceled already. That must not cost the record its text.
	ctx, cancel := context.WithTimeout(context.Background(), exchangeWriteLimit)
	done := make(chan error, 1)
	go func() {
		defer cancel()
		// A store may wait for its write lock without looking at ctx.
		done <- st.WithTx(ctx, func(tx *sql.Tx) error {
			return insertExchangesTx(ctx, storeDialect(st), tx, eventID, attempts)
		})
	}()
	var err error
	select {
	case err = <-done:
	case <-ctx.Done():
		select {
		case err = <-done:
		default:
			err = ctx.Err()
		}
	}
	if err != nil {
		slog.Warn("the provider reply of a failed call was not stored", "request_id", requestID, "err", err)
	}
}

// insertExchangesTx stores the text of failed calls that belong to a ledger row.
func insertExchangesTx(ctx context.Context, d db.Dialect, tx *sql.Tx, eventID string, attempts []Attempt) error {
	for _, a := range attempts {
		if a.Exchange == nil {
			continue
		}
		raw, err := json.Marshal(a.Exchange)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, db.Rebind(d, `
			INSERT INTO attempt_exchanges (attempt_id, request_id, exchange_json, created_at)
			SELECT CAST(? AS TEXT), request_id, CAST(? AS TEXT), created_at FROM ledger_events WHERE id = ?
			ON CONFLICT(attempt_id) DO NOTHING
		`), a.ID, string(raw), eventID); err != nil {
			return err
		}
	}
	return nil
}

// AttemptExchanges returns the text of a request's failed calls by attempt ID.
// Only an administrator's view of one request may use it (INV-08, INV-11).
func (l *Ledger) AttemptExchanges(ctx context.Context, requestID string) (map[string]AttemptExchange, error) {
	out := map[string]AttemptExchange{}
	st := l.attachedStore()
	if st == nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
		for _, e := range l.exchanges {
			if e.requestID == requestID {
				out[e.attemptID] = e.exchange
			}
		}
		return out, nil
	}
	read := func(rows *sql.Rows, err error) error {
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, raw string
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			var e AttemptExchange
			if err := json.Unmarshal([]byte(raw), &e); err != nil {
				return err
			}
			out[id] = e
		}
		return rows.Err()
	}
	query := db.Rebind(storeDialect(st), `SELECT attempt_id, exchange_json FROM attempt_exchanges WHERE request_id = ?`)
	var err error
	if rs, ok := st.(interface{ ReadDB() *sql.DB }); ok && rs.ReadDB() != nil {
		err = read(rs.ReadDB().QueryContext(ctx, query, requestID))
	} else {
		err = st.WithTx(ctx, func(tx *sql.Tx) error { return read(tx.QueryContext(ctx, query, requestID)) })
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
