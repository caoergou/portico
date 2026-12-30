package meter

import (
	"context"
	"database/sql"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/db"
)

// Upload says how long the client took to send a request body, and its size. A
// row's latency starts after that, so without it a slow connection is invisible.
type Upload struct {
	Bytes int64 `json:"bytes"`
	MS    int64 `json:"ms"`
}

// UploadMeter measures one request body while the gateway reads it.
type UploadMeter struct {
	mu            sync.Mutex
	started, last time.Time
	bytes         int64
	err           error
}

// NewUploadMeter starts when the request headers have arrived.
func NewUploadMeter(now time.Time) *UploadMeter { return &UploadMeter{started: now, last: now} }

// Add counts bytes that arrived at now.
func (m *UploadMeter) Add(n int, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.bytes += int64(n)
	m.last = now
}

// Fail records why the rest of the body never arrived.
func (m *UploadMeter) Fail(err error, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.err, m.last = err, now
}

// Err returns the error of Fail.
func (m *UploadMeter) Err() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.err
}

// Upload returns what arrived so far, or nil when there was no body.
func (m *UploadMeter) Upload() *Upload {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.bytes == 0 && m.err == nil {
		return nil
	}
	return &Upload{Bytes: m.bytes, MS: m.last.Sub(m.started).Milliseconds()}
}

type uploadKey struct{}

// WithUploadMeter lets the ledger rows written under ctx carry the upload.
func WithUploadMeter(ctx context.Context, m *UploadMeter) context.Context {
	return context.WithValue(ctx, uploadKey{}, m)
}

// UploadMeterFrom returns the meter of ctx, or nil.
func UploadMeterFrom(ctx context.Context) *UploadMeter {
	m, _ := ctx.Value(uploadKey{}).(*UploadMeter)
	return m
}

// UploadFrom returns the upload measured for ctx, or nil.
func UploadFrom(ctx context.Context) *Upload { return UploadMeterFrom(ctx).Upload() }

func insertUploadTx(ctx context.Context, d db.Dialect, tx *sql.Tx, ev LedgerEvent, u *Upload) error {
	if u == nil || ev.RequestID == "" {
		return nil
	}
	_, err := tx.ExecContext(ctx, db.Rebind(d, `INSERT INTO request_uploads (request_id, body_bytes, body_ms, created_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(request_id) DO NOTHING`), ev.RequestID, u.Bytes, u.MS, formatTimeRFC3339Nano(ev.CreatedAt))
	return err
}

// AddUploads fills in the uploads of rows read from the store.
func (l *Ledger) AddUploads(ctx context.Context, rows []Row) error {
	st := l.attachedStore()
	if st == nil {
		l.mu.RLock()
		defer l.mu.RUnlock()
		kept := make(map[string]*Upload, len(l.rows))
		for _, r := range l.rows {
			kept[r.RequestID] = r.Upload
		}
		for i, r := range rows {
			if r.Upload != nil {
				continue
			}
			if rows[i].Upload = l.memUploads[r.RequestID]; rows[i].Upload == nil {
				rows[i].Upload = kept[r.RequestID]
			}
		}
		return nil
	}
	return addByRequest(ctx, st, rows, "body_bytes, body_ms FROM request_uploads", func(found *sql.Rows) (string, func(*Row), error) {
		var id string
		var u Upload
		err := found.Scan(&id, &u.Bytes, &u.MS)
		return id, func(r *Row) { r.Upload = &u }, err
	})
}
