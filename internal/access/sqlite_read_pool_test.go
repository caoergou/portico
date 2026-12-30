package access

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
	"modernc.org/sqlite"
)

func TestSQLiteReadPoolConfiguration(t *testing.T) {
	svc := New(&config.Config{})
	path := filepath.Join(t.TempDir(), "team #15?100%.db")
	if err := svc.UseStore(path); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })

	s := svc.SQLiteStore()
	if s.roDB == nil || s.roDB == s.db {
		t.Fatalf("expected distinct read-only pool on file-backed store (roDB=%p, db=%p)", s.roDB, s.db)
	}
	if s.readDB() != s.roDB {
		t.Fatalf("readDB() did not return dedicated read-only pool")
	}
	if got := s.db.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("writer MaxOpenConnections = %d, want 1", got)
	}
	wantReadMax := max(4, runtime.NumCPU())
	if got := s.roDB.Stats().MaxOpenConnections; got != wantReadMax || got < 4 {
		t.Fatalf("reader MaxOpenConnections = %d, want %d (>= 4)", got, wantReadMax)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	for pragma, want := range map[string]string{
		"journal_mode": "wal",
		"query_only":   "1",
		"busy_timeout": "5000",
	} {
		var got string
		if err := s.roDB.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
			t.Fatalf("PRAGMA %s = %q, want %q (err=%v)", pragma, got, want, err)
		}
	}

	// Read-only pool must reject writes with SQLITE_READONLY.
	_, err := s.roDB.ExecContext(ctx, `INSERT INTO session_versions (subject, version) VALUES ('bad', '1')`)
	var se *sqlite.Error
	if !errors.As(err, &se) || se.Code()&255 != 8 {
		t.Fatalf("write on read-only pool returned %v, want SQLITE_READONLY (8)", err)
	}
}

func TestSQLiteReadPoolDoesNotBlockBehindWriter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	s, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	// Seed baseline rows across tables read by standalone read-only methods.
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := formatTimeRFC3339Nano(time.Now().UTC())
		if _, err := tx.ExecContext(ctx, `INSERT INTO principals (id, name, created_at, updated_at) VALUES ('alice', 'Alice', ?, ?)`, now, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO session_versions (subject, version) VALUES ('alice', 'v1')`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed principals/session_versions: %v", err)
	}
	if _, err := s.InsertAttemptIntent(ctx, AttemptIntent{
		RequestID:      "req-read-pool-1",
		UserID:         "alice",
		Capability:     "model:test",
		RequestedModel: "test-model",
	}); err != nil {
		t.Fatalf("InsertAttemptIntent: %v", err)
	}
	if _, err := s.InsertAuditEvent(ctx, AuditEvent{
		Actor:  "admin",
		Action: "test.seed",
	}); err != nil {
		t.Fatalf("InsertAuditEvent: %v", err)
	}
	if err := s.UpsertChannel(ctx, ChannelRecord{
		ID:      "ch-1",
		Name:    "Primary",
		BaseURL: "https://example.invalid",
		Deployments: []DeploymentRecord{{
			ID:            "dep-1",
			Name:          "Primary Dep",
			Protocol:      "openai",
			PublicModel:   "gpt-test",
			UpstreamModel: "gpt-test",
			Enabled:       true,
		}},
	}); err != nil {
		t.Fatalf("UpsertChannel: %v", err)
	}
	if err := s.UpsertProxy(ctx, ProxyRecord{
		ID:      "px-1",
		Name:    "Proxy 1",
		Scheme:  "http",
		Address: "127.0.0.1:8080",
	}); err != nil {
		t.Fatalf("UpsertProxy: %v", err)
	}

	// Hold the single writer connection (and s.mu) inside an uncommitted write transaction.
	txEntered := make(chan struct{})
	releaseTx := make(chan struct{})
	txDone := make(chan error, 1)
	go func() {
		txDone <- s.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `UPDATE session_versions SET version = 'v2' WHERE subject = 'alice'`); err != nil {
				return err
			}
			// Verify read-your-own-writes inside the write transaction still sees v2.
			var inside string
			if err := tx.QueryRowContext(ctx, `SELECT version FROM session_versions WHERE subject = 'alice'`).Scan(&inside); err != nil {
				return err
			}
			if inside != "v2" {
				return fmt.Errorf("inside tx saw %q, want v2", inside)
			}
			close(txEntered)
			<-releaseTx
			return nil
		})
	}()

	select {
	case <-txEntered:
	case err := <-txDone:
		t.Fatalf("writer tx exited early: %v", err)
	case <-ctx.Done():
		t.Fatalf("timed out waiting for writer tx to start: %v", ctx.Err())
	}

	writerWaitsBefore := s.db.Stats().WaitCount

	// Every read-only method must complete concurrently without waiting on the writer.
	var wg sync.WaitGroup
	errCh := make(chan error, 7)
	runRead := func(name string, fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := fn(); err != nil {
				errCh <- fmt.Errorf("%s: %w", name, err)
			}
		}()
	}

	runRead("SessionVersion", func() error {
		v, err := s.SessionVersion(ctx, "alice")
		if err != nil {
			return err
		}
		if v != "v1" {
			return fmt.Errorf("got %q during uncommitted write, want v1", v)
		}
		return nil
	})
	runRead("QueryUsageHistory", func() error {
		rows, err := s.QueryUsageHistory(ctx, UsageFilter{RequestID: "req-read-pool-1"})
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return fmt.Errorf("got %d rows, want 1", len(rows))
		}
		return nil
	})
	runRead("QueryAuditEvents", func() error {
		rows, err := s.QueryAuditEvents(ctx, AuditQuery{Actor: "admin"})
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return fmt.Errorf("got %d rows, want 1", len(rows))
		}
		return nil
	})
	runRead("ListChannels", func() error {
		chs, err := s.ListChannels(ctx)
		if err != nil {
			return err
		}
		if len(chs) != 1 || len(chs[0].Deployments) != 1 {
			return fmt.Errorf("unexpected channels: %+v", chs)
		}
		return nil
	})
	runRead("ListProxies", func() error {
		pxs, err := s.ListProxies(ctx)
		if err != nil {
			return err
		}
		if len(pxs) != 1 {
			return fmt.Errorf("got %d proxies, want 1", len(pxs))
		}
		return nil
	})
	runRead("FailedSince", func() error {
		for _, codes := range [][]string{nil, {"one"}, {"one", "two"}} {
			if found, err := s.FailedSince(ctx, time.Now().Add(-time.Minute), codes...); err != nil || found {
				return fmt.Errorf("%v: found %t, %v", codes, found, err)
			}
		}
		return nil
	})
	runRead("SchemaVersion", func() error {
		ver, err := s.SchemaVersion()
		if err != nil {
			return err
		}
		if ver <= 0 {
			return fmt.Errorf("unexpected schema version %d", ver)
		}
		return nil
	})

	readsDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(readsDone)
	}()

	select {
	case <-readsDone:
	case <-time.After(3 * time.Second):
		close(releaseTx)
		t.Fatal("read-only queries blocked while write transaction held the writer connection")
	}
	close(errCh)
	for err := range errCh {
		close(releaseTx)
		t.Fatal(err)
	}

	if delta := s.db.Stats().WaitCount - writerWaitsBefore; delta != 0 {
		close(releaseTx)
		t.Fatalf("writer pool WaitCount increased by %d during read-only queries, want 0", delta)
	}

	// Commit the write transaction and verify the read pool immediately observes v2.
	close(releaseTx)
	if err := <-txDone; err != nil {
		t.Fatalf("writer tx commit: %v", err)
	}
	v, err := s.SessionVersion(ctx, "alice")
	if err != nil || v != "v2" {
		t.Fatalf("SessionVersion after commit = (%q, %v), want (v2, nil)", v, err)
	}

	// Disabling the principal must be immediately reflected by SessionVersion.
	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE principals SET disabled_at = ? WHERE id = 'alice'`, formatTimeRFC3339Nano(time.Now().UTC()))
		return err
	}); err != nil {
		t.Fatalf("disable principal: %v", err)
	}
	if _, err := s.SessionVersion(ctx, "alice"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("SessionVersion for disabled principal = %v, want ErrUnauthenticated", err)
	}
}

func TestSQLiteReadPoolMixedConcurrentReadsAndWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	s, err := OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenSQLiteStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	if err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO session_versions (subject, version) VALUES ('member', '0')`)
		return err
	}); err != nil {
		t.Fatalf("seed session_versions: %v", err)
	}

	const (
		readerWorkers = 6
		rounds        = 60
	)
	start := make(chan struct{})
	errCh := make(chan error, readerWorkers+2)
	var wg sync.WaitGroup

	// Concurrent SessionVersion readers verifying monotonic visibility and zero SQLITE_BUSY.
	for i := range 4 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			<-start
			prev := 0
			for range rounds {
				v, err := s.SessionVersion(ctx, "member")
				if err != nil {
					errCh <- fmt.Errorf("session reader %d: %w", worker, err)
					return
				}
				n, err := strconv.Atoi(v)
				if err != nil || n < prev || n > rounds {
					errCh <- fmt.Errorf("session reader %d: non-monotonic version %q (prev=%d)", worker, v, prev)
					return
				}
				prev = n
			}
		}(i)
	}

	// Concurrent store metadata & history readers.
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for range rounds {
			if _, err := s.QueryAuditEvents(ctx, AuditQuery{Limit: 10}); err != nil {
				errCh <- fmt.Errorf("QueryAuditEvents: %w", err)
				return
			}
			if _, err := s.QueryUsageHistory(ctx, UsageFilter{Limit: 10}); err != nil {
				errCh <- fmt.Errorf("QueryUsageHistory: %w", err)
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for range rounds {
			if _, err := s.ListChannels(ctx); err != nil {
				errCh <- fmt.Errorf("ListChannels: %w", err)
				return
			}
			if _, err := s.ListProxies(ctx); err != nil {
				errCh <- fmt.Errorf("ListProxies: %w", err)
				return
			}
		}
	}()

	// Concurrent writer mutating session_versions, audit_events, and proxies.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 1; i <= rounds; i++ {
			if err := s.WithTx(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `UPDATE session_versions SET version = ? WHERE subject = 'member'`, strconv.Itoa(i)); err != nil {
					return err
				}
				_, err := s.InsertAuditEventTx(ctx, tx, AuditEvent{
					Actor:  "admin",
					Action: "session.rotate",
				})
				return err
			}); err != nil {
				errCh <- fmt.Errorf("writer round %d: %w", i, err)
				return
			}
			if i%10 == 0 {
				if err := s.UpsertProxy(ctx, ProxyRecord{
					ID:       fmt.Sprintf("px-%d", i),
					Name:     fmt.Sprintf("Proxy %d", i),
					Scheme:   "http",
					Address:  "127.0.0.1:8080",
					Revision: uint64(i),
				}); err != nil {
					errCh <- fmt.Errorf("UpsertProxy round %d: %w", i, err)
					return
				}
			}
		}
	}()

	close(start)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	got, err := s.SessionVersion(ctx, "member")
	if err != nil || got != strconv.Itoa(rounds) {
		t.Fatalf("final SessionVersion = (%q, %v), want (%d, nil)", got, err, rounds)
	}
}

func TestSQLiteReadPoolInMemoryFallbackAndClose(t *testing.T) {
	ctx := context.Background()

	// In-memory store falls back cleanly to s.db and stays isolated from other in-memory stores.
	mem1, err := OpenSQLiteStore("")
	if err != nil {
		t.Fatalf("OpenSQLiteStore(mem1): %v", err)
	}
	defer mem1.Close()
	mem2, err := OpenSQLiteStore("")
	if err != nil {
		t.Fatalf("OpenSQLiteStore(mem2): %v", err)
	}
	defer mem2.Close()

	if mem1.roDB != nil || mem1.readDB() != mem1.db {
		t.Fatalf("in-memory store should fall back to main db (roDB=%p, db=%p)", mem1.roDB, mem1.db)
	}
	if err := mem1.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO session_versions (subject, version) VALUES ('alice', 'mem-v1')`)
		return err
	}); err != nil {
		t.Fatalf("insert mem1: %v", err)
	}
	if v, err := mem1.SessionVersion(ctx, "alice"); err != nil || v != "mem-v1" {
		t.Fatalf("mem1 SessionVersion = (%q, %v), want (mem-v1, nil)", v, err)
	}
	if v, err := mem2.SessionVersion(ctx, "alice"); err != nil || v != "" {
		t.Fatalf("mem2 SessionVersion = (%q, %v), want ('', nil)", v, err)
	}
	if err := mem1.Close(); err != nil {
		t.Fatalf("mem1.Close: %v", err)
	}

	// File-backed Close() closes both roDB and db, fails subsequent reads closed, and releases lock.
	dir := t.TempDir()
	s, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatalf("OpenSQLiteStore(dir): %v", err)
	}
	ro := s.roDB
	rw := s.db
	if ro == nil || rw == nil || ro == rw {
		t.Fatalf("expected distinct pools before Close")
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	// Idempotent second Close().
	if err := s.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	if err := ro.Ping(); err == nil {
		t.Fatal("read-only pool still open after Close()")
	}
	if err := rw.Ping(); err == nil {
		t.Fatal("writer pool still open after Close()")
	}
	if _, err := s.SessionVersion(ctx, "alice"); err == nil {
		t.Fatal("SessionVersion succeeded after Close()")
	}
	if _, err := s.QueryUsageHistory(ctx, UsageFilter{}); err == nil {
		t.Fatal("QueryUsageHistory succeeded after Close()")
	}
	if _, err := s.QueryAuditEvents(ctx, AuditQuery{}); err == nil {
		t.Fatal("QueryAuditEvents succeeded after Close()")
	}
	if _, err := s.ListChannels(ctx); err == nil {
		t.Fatal("ListChannels succeeded after Close()")
	}
	if _, err := s.ListProxies(ctx); err == nil {
		t.Fatal("ListProxies succeeded after Close()")
	}

	// Reopening the same directory proves the exclusive lock was released after closing pools.
	reopened, err := OpenSQLiteStore(dir)
	if err != nil {
		t.Fatalf("reopen after Close: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("reopened.Close: %v", err)
	}
}
