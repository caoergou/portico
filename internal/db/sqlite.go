// Package db configures database connection pools for Tollarch.
package db

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"

	_ "modernc.org/sqlite"
)

var memStoreSeq atomic.Uint64

// OpenSQLiteWriter returns the single-connection pool for a prepared database
// file. An empty path gives the caller its own in-memory database.
func OpenSQLiteWriter(path string) (*sql.DB, error) {
	var dsn string
	if path != "" {
		u := url.URL{Scheme: "file", Path: filepath.ToSlash(path)}
		dsn = u.String() + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	} else {
		seq := memStoreSeq.Add(1)
		dsn = fmt.Sprintf("file:tollarch_mem_%d?mode=memory&cache=shared&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)", seq)
	}

	pool, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	pool.SetMaxOpenConns(1)
	// Closing the last connection would discard an in-memory database.
	pool.SetMaxIdleConns(1)
	return pool, nil
}

// OpenSQLiteReader returns a dedicated read-only connection pool for an existing
// file-backed WAL SQLite database. Empty or in-memory paths are rejected.
func OpenSQLiteReader(path string) (*sql.DB, error) {
	if isInvalidReaderSQLitePath(path) {
		return nil, errors.New("sqlite read-only pool requires a file-backed database path")
	}
	u := url.URL{
		Scheme:   "file",
		Path:     filepath.ToSlash(path),
		RawQuery: "mode=ro&_pragma=busy_timeout(5000)&_pragma=query_only(ON)",
	}
	pool, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	maxConns := max(4, runtime.NumCPU())
	pool.SetMaxOpenConns(maxConns)
	pool.SetMaxIdleConns(maxConns)
	if err := pool.Ping(); err != nil {
		_ = pool.Close()
		return nil, err
	}
	return pool, nil
}

func isInvalidReaderSQLitePath(path string) bool {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || strings.EqualFold(trimmed, ":memory:") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(trimmed), "file:")
}
