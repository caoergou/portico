package meter

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestAttemptSpeedMath(t *testing.T) {
	stream, ttft := true, int64(200)
	a := Attempt{
		Status: "ok", Stream: &stream, FirstByteMS: &ttft, LatencyMS: 1200,
		Dims: []Dim{
			{Dim: "input_tokens", Quantity: 500},
			{Dim: "output_tokens", Quantity: 100, PriceStatus: "unknown"},
			{Dim: "reasoning_tokens", Quantity: 40},
		},
	}
	for _, tc := range []struct {
		firstByte, latency int64
		wantTPS            float64
	}{{200, 1200, 100}, {0, 400, 250}} {
		a.FirstByteMS, a.LatencyMS = &tc.firstByte, tc.latency
		if ms, tps, ok := a.SpeedSample(); !ok || ms != tc.firstByte || tps != tc.wantTPS {
			t.Errorf("got %d ms, %g tokens/s, ok=%t; want %d ms, %g tokens/s", ms, tps, ok, tc.firstByte, tc.wantTPS)
		}
	}
}

func TestAttemptStatsDoesNotBlockLedgerWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, id := range []string{"first", "second"} {
		if err := l.Record(Row{Time: now, RequestID: id, Attempts: []Attempt{{ConnectionID: "a"}}}); err != nil {
			t.Fatal(err)
		}
	}
	started, resume := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	count := 0
	go func() {
		done <- l.VisitAttempts(ctx, now.Add(-time.Hour), now.Add(time.Hour), func(_ time.Time, _ string, _ []Attempt) {
			count++
			if count == 1 {
				close(started)
				<-resume
			}
		})
	}()
	defer func() {
		close(resume)
		if err := <-done; err != nil {
			t.Error(err)
		}
		if count != 2 {
			t.Errorf("snapshot saw %d rows, want 2", count)
		}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("history reader did not start")
	}
	written := make(chan error, 1)
	go func() {
		written <- l.Record(Row{Time: now, RequestID: "concurrent", Attempts: []Attempt{{ConnectionID: "b"}}})
	}()
	select {
	case err := <-written:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("ledger write waited for history to finish")
	}
}

func TestAttemptStatsUsesAdditiveTimeIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	open := func() *access.SQLiteStore {
		t.Helper()
		st, err := access.OpenSQLiteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		return st
	}
	st := open()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `DROP INDEX IF EXISTS idx_ledger_events_created`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = open()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		var version, indexes int
		if err := tx.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_ledger_events_created'`).Scan(&indexes); err != nil {
			return err
		}
		if version != access.TargetSchemaVersion() || indexes != 1 {
			t.Errorf("reopened database: user_version=%d, time indexes=%d; want %d, 1", version, indexes, access.TargetSchemaVersion())
		}
		now := time.Now()
		rows, err := tx.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT created_at, request_id, attempts_json FROM ledger_events
			WHERE created_at >= ? AND created_at < ? AND attempts_json NOT IN ('[]', 'null')
			ORDER BY created_at DESC, rowid DESC`, formatTimeRFC3339Nano(now.Add(-time.Hour)), formatTimeRFC3339Nano(now))
		if err != nil {
			return err
		}
		defer rows.Close()
		var indexed bool
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				return err
			}
			t.Log(detail)
			indexed = indexed || strings.Contains(detail, "SEARCH ledger_events USING INDEX idx_ledger_events_created (created_at>? AND created_at<?)")
		}
		if !indexed {
			t.Error("expected an indexed time-range search")
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
}
