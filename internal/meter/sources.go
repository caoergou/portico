package meter

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

// Source says where a request came from. IP is personal data: it is stored
// apart from the row, so it can be removed while the row stays, and it is never
// part of the row's JSON.
type Source struct {
	IP      string
	Client  string // a fixed name, see access.IdentifyClient
	Version string // of the client, when it reports one
	Origin  string // Origin*, decided by the route that the request came in on
}

// Why a request was made. The gateway decides it; no field or header of a
// request does.
const (
	OriginClient = "client"
	OriginTrial  = "trial" // a member tried a model in the console
	OriginTest   = "test"  // an administrator's provider test
)

// TestedRoute says that a test was about the route itself, not a feature.
const TestedRoute = "route"

// originOf reads the stored origin. A test is also known by its capability, so
// records from before origins were stored need no guess. Others stay empty.
func originOf(capability, stored string) string {
	if IsProbe(capability) {
		return OriginTest
	}
	return stored
}

type sourceKey struct{}

// WithSource lets the ledger rows written under ctx carry their source.
func WithSource(ctx context.Context, s Source) context.Context {
	return context.WithValue(ctx, sourceKey{}, s)
}

// SourceFrom returns the source of ctx. It is empty for work no client asked for.
func SourceFrom(ctx context.Context) Source {
	s, _ := ctx.Value(sourceKey{}).(Source)
	return s
}

type memorySource struct {
	Source
	at time.Time
}

// keepSource is called with l.mu held.
func (l *Ledger) keepSource(requestID string, s Source, at time.Time) {
	if requestID == "" || s == (Source{}) {
		return
	}
	if l.memSources == nil {
		l.memSources = map[string]memorySource{}
	}
	if _, ok := l.memSources[requestID]; !ok {
		l.memSources[requestID] = memorySource{s, at}
	}
}

// insertSourceTx writes the origin to a table of its own: a version without
// origins can run beside this one and read and write the same database.
func insertSourceTx(ctx context.Context, d db.Dialect, tx *sql.Tx, ev LedgerEvent, s Source, tested string) error {
	if ev.RequestID == "" {
		return nil
	}
	at := formatTimeRFC3339Nano(ev.CreatedAt)
	if s.Origin != "" {
		if _, err := tx.ExecContext(ctx, db.Rebind(d, `INSERT INTO request_origins (request_id, origin, tested, created_at)
			VALUES (?, ?, ?, ?) ON CONFLICT(request_id) DO NOTHING`), ev.RequestID, s.Origin, tested, at); err != nil {
			return err
		}
	}
	if s.IP == "" && s.Version == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, db.Rebind(d, `INSERT INTO request_sources (request_id, client_ip, client_version, created_at)
		VALUES (?, NULLIF(?, ''), ?, ?) ON CONFLICT(request_id) DO NOTHING`), ev.RequestID, s.IP, s.Version, at)
	return err
}

// AddSources fills in the address, the client version and the origin of rows.
// Only a view for administrators may use it.
func (l *Ledger) AddSources(ctx context.Context, rows []Row) error {
	st := l.attachedStore()
	if st == nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
		for i := range rows {
			s := l.memSources[rows[i].RequestID]
			rows[i].ClientIP, rows[i].ClientVersion = s.IP, s.Version
		}
		return nil
	}
	if err := addByRequest(ctx, st, rows, "origin, tested FROM request_origins", func(found *sql.Rows) (string, func(*Row), error) {
		var id, origin, tested string
		err := found.Scan(&id, &origin, &tested)
		return id, func(r *Row) { r.Origin, r.Tested = originOf(r.Capability, origin), tested }, err
	}); err != nil {
		return err
	}
	return addByRequest(ctx, st, rows, "client_ip, client_version FROM request_sources", func(found *sql.Rows) (string, func(*Row), error) {
		var id, version string
		var ip sql.NullString
		err := found.Scan(&id, &ip, &version)
		return id, func(r *Row) { r.ClientIP, r.ClientVersion = ip.String, version }, err
	})
}

// addByRequest reads a side table for rows, some hundred at a time. columns
// follow the request ID.
func addByRequest(ctx context.Context, st LedgerStore, rows []Row, columns string, scan func(*sql.Rows) (string, func(*Row), error)) error {
	const batch = 500
	for ; len(rows) > 0; rows = rows[min(batch, len(rows)):] {
		part := rows[:min(batch, len(rows))]
		byID := make(map[string][]int, len(part))
		args := make([]any, 0, len(part))
		for i, r := range part {
			if byID[r.RequestID] == nil {
				args = append(args, r.RequestID)
			}
			byID[r.RequestID] = append(byID[r.RequestID], i)
		}
		query := db.Rebind(storeDialect(st), `SELECT request_id, `+columns+` WHERE request_id IN (?`+strings.Repeat(",?", len(args)-1)+`)`)
		if err := readStore(ctx, st, query, args, func(found *sql.Rows) error {
			for found.Next() {
				id, set, err := scan(found)
				if err != nil {
					return err
				}
				for _, i := range byID[id] {
					set(&part[i])
				}
			}
			return found.Err()
		}); err != nil {
			return err
		}
	}
	return nil
}

// RequestsFrom returns the IDs of the requests recorded with exactly this
// address. A zero from or to leaves that side open.
func (l *Ledger) RequestsFrom(ctx context.Context, ip string, from, to time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	st := l.attachedStore()
	if st == nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
		for id, s := range l.memSources {
			if s.IP == ip {
				out[id] = true
			}
		}
		return out, nil
	}
	conds, args := buildUsageFilterWhere(UsageFilter{From: from, To: to})
	query := `SELECT request_id FROM request_sources WHERE ` + strings.Join(append([]string{"client_ip = ?"}, conds...), " AND ")
	err := readStore(ctx, st, db.Rebind(storeDialect(st), query), append([]any{ip}, args...), func(rows *sql.Rows) error {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out[id] = true
		}
		return rows.Err()
	})
	return out, err
}

// A store has one writer at a time, so a long statement holds up every request.
const forgetBatch = 500

// ForgetIPs removes the addresses of requests from before the given time, some
// at a time. The request records and the client versions stay.
func (l *Ledger) ForgetIPs(ctx context.Context, before time.Time) error {
	st := l.attachedStore()
	if st == nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		for id, s := range l.memSources {
			if s.at.Before(before) {
				s.IP = ""
				l.memSources[id] = s
			}
		}
		return nil
	}
	query := db.Rebind(storeDialect(st), `UPDATE request_sources SET client_ip = NULL WHERE request_id IN (
		SELECT request_id FROM request_sources WHERE client_ip IS NOT NULL AND created_at < ? ORDER BY created_at LIMIT ?)`)
	for {
		var changed int64
		if err := st.WithTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, query, formatTimeRFC3339Nano(before), forgetBatch)
			if err != nil {
				return err
			}
			changed, err = res.RowsAffected()
			return err
		}); err != nil {
			return err
		}
		if changed < forgetBatch {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}
