package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"modernc.org/sqlite"
)

func openWriter(t *testing.T, path string) *sql.DB {
	t.Helper()
	pool, err := OpenSQLiteWriter(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close() })
	return pool
}

func TestSQLiteWriterSingleConnection(t *testing.T) {
	pool := openWriter(t, "")
	held, err := pool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	// A second checkout must wait for the only connection, even for a read.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- pool.PingContext(ctx) }()
	for pool.Stats().WaitCount == 0 {
		select {
		case err := <-done:
			_ = held.Close()
			t.Fatalf("ping completed while the writer was checked out: %v", err)
		case <-time.After(time.Millisecond):
		}
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("ping after returning the writer failed: %v", err)
	}
}

func TestSQLiteWriterMemoryIsolation(t *testing.T) {
	first := openWriter(t, "")
	if _, err := first.Exec("PRAGMA user_version = 37"); err != nil {
		t.Fatal(err)
	}
	second := openWriter(t, "")
	checkVersion(t, second, 0)
	checkVersion(t, first, 37)
}

func TestSQLiteWriterReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team #1.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	pool := openWriter(t, path)
	if _, err := pool.Exec("PRAGMA user_version = 37"); err != nil {
		t.Fatal(err)
	}
	if err := pool.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() == 0 {
		t.Fatalf("no data persisted at the requested path: %v", err)
	}
	reopened := openWriter(t, path)
	if got := reopened.Stats().MaxOpenConnections; got != 1 {
		t.Fatalf("file-backed connection limit = %d, want 1", got)
	}
	checkVersion(t, reopened, 37)
	var mode string
	if err := reopened.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode = %q, want wal, error = %v", mode, err)
	}
	for pragma, want := range map[string]int{"synchronous": 1, "foreign_keys": 1, "busy_timeout": 5000} {
		var got int
		if err := reopened.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %d, want %d, error = %v", pragma, got, want, err)
		}
	}
}

func TestSQLiteReaderRejectsMemoryPaths(t *testing.T) {
	for _, path := range []string{
		"",
		":memory:",
		"file::memory:",
		"file::memory:?cache=shared",
		"file:test?mode=memory&cache=shared",
		"file:/tmp/example.db?mode=ro",
	} {
		pool, err := OpenSQLiteReader(path)
		if err == nil {
			_ = pool.Close()
			t.Fatalf("OpenSQLiteReader(%q) succeeded, want error", path)
		}
	}

	// A regular filesystem path containing "mode=memory" must still be accepted.
	dir := filepath.Join(t.TempDir(), "mode=memory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "state.db")
	writer := openWriter(t, path)
	if _, err := writer.Exec("CREATE TABLE t (id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenSQLiteReader(path)
	if err != nil {
		t.Fatalf("OpenSQLiteReader(%q) failed: %v", path, err)
	}
	_ = reader.Close()
}

func TestSQLiteReaderReadOnlyAndConcurrentWithWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "team #15?100%.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	writer := openWriter(t, path)
	if _, err := writer.Exec("CREATE TABLE items (id INTEGER PRIMARY KEY, val TEXT); INSERT INTO items VALUES (1, 'v1')"); err != nil {
		t.Fatal(err)
	}

	reader, err := OpenSQLiteReader(path)
	if err != nil {
		t.Fatalf("OpenSQLiteReader: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close() })

	wantMax := max(4, runtime.NumCPU())
	if got := reader.Stats().MaxOpenConnections; got != wantMax {
		t.Fatalf("reader MaxOpenConnections = %d, want %d", got, wantMax)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Verify pragmas and read-only enforcement across 4 simultaneous connections.
	conns := make([]*sql.Conn, 4)
	for i := range conns {
		c, err := reader.Conn(ctx)
		if err != nil {
			t.Fatalf("reader.Conn[%d]: %v", i, err)
		}
		conns[i] = c
		defer c.Close()

		for pragma, want := range map[string]string{
			"journal_mode": "wal",
			"query_only":   "1",
			"busy_timeout": "5000",
		} {
			var got string
			if err := c.QueryRowContext(ctx, "PRAGMA "+pragma).Scan(&got); err != nil || got != want {
				t.Fatalf("conn[%d] PRAGMA %s = %q, want %q (err=%v)", i, pragma, got, want, err)
			}
		}

		// mode=ro must reject writes even if query_only is toggled off.
		for _, setting := range []string{"ON", "OFF"} {
			if _, err := c.ExecContext(ctx, "PRAGMA query_only="+setting); err != nil {
				t.Fatalf("PRAGMA query_only=%s: %v", setting, err)
			}
			_, err := c.ExecContext(ctx, "UPDATE items SET val='bad' WHERE id=1")
			var se *sqlite.Error
			if !errors.As(err, &se) || se.Code()&255 != 8 {
				t.Fatalf("conn[%d] write with query_only=%s: got %v, want SQLITE_READONLY (8)", i, setting, err)
			}
		}
		if _, err := c.ExecContext(ctx, "PRAGMA query_only=ON"); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range conns {
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Hold the single writer connection inside an uncommitted write transaction.
	tx, err := writer.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE items SET val='v2' WHERE id=1"); err != nil {
		t.Fatal(err)
	}

	// Reader must complete without blocking and see the committed snapshot.
	var val string
	if err := reader.QueryRowContext(ctx, "SELECT val FROM items WHERE id=1").Scan(&val); err != nil {
		t.Fatalf("reader query while writer tx held: %v", err)
	}
	if val != "v1" {
		t.Fatalf("reader saw %q during uncommitted tx, want v1", val)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := reader.QueryRowContext(ctx, "SELECT val FROM items WHERE id=1").Scan(&val); err != nil {
		t.Fatalf("reader query after commit: %v", err)
	}
	if val != "v2" {
		t.Fatalf("reader saw %q after commit, want v2", val)
	}
}

func checkVersion(t *testing.T, pool *sql.DB, want int) {
	t.Helper()
	var got int
	if err := pool.QueryRow("PRAGMA user_version").Scan(&got); err != nil || got != want {
		t.Fatalf("user_version = %d, want %d, error = %v", got, want, err)
	}
}
