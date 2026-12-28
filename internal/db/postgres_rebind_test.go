package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"testing"
)

// recordingConn captures the SQL each driver path receives so the test can assert the
// rebind wrapper converted "?" placeholders before they reach PostgreSQL.
type recordingConn struct {
	prepare, prepareCtx, exec, query string
	beginOpts                        driver.TxOptions
	began                            bool
}

func (c *recordingConn) Prepare(q string) (driver.Stmt, error) { c.prepare = q; return fakeStmt{}, nil }
func (c *recordingConn) Close() error                          { return nil }
func (c *recordingConn) Begin() (driver.Tx, error)             { return nil, io.EOF }
func (c *recordingConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.beginOpts = opts
	c.began = true
	return nil, io.EOF
}
func (c *recordingConn) PrepareContext(_ context.Context, q string) (driver.Stmt, error) {
	c.prepareCtx = q
	return fakeStmt{}, nil
}
func (c *recordingConn) ExecContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Result, error) {
	c.exec = q
	return driver.RowsAffected(0), nil
}
func (c *recordingConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	c.query = q
	return nil, io.EOF
}

type fakeStmt struct{}

func (fakeStmt) Close() error                               { return nil }
func (fakeStmt) NumInput() int                              { return 0 }
func (fakeStmt) Exec([]driver.Value) (driver.Result, error) { return nil, io.EOF }
func (fakeStmt) Query([]driver.Value) (driver.Rows, error)  { return nil, io.EOF }

func TestRebindConnectorConvertsPlaceholdersOnEveryPath(t *testing.T) {
	t.Parallel()
	const q = `SELECT 1 FROM quota_reservations WHERE request_id = ? AND x = ?`
	const want = `SELECT 1 FROM quota_reservations WHERE request_id = $1 AND x = $2`
	inner := &recordingConn{}
	c := &rebindConn{Conn: inner}
	ctx := context.Background()

	if _, err := c.Prepare(q); err != nil || inner.prepare != want {
		t.Fatalf("Prepare: got %q err=%v, want %q", inner.prepare, err, want)
	}
	if _, err := c.PrepareContext(ctx, q); err != nil || inner.prepareCtx != want {
		t.Fatalf("PrepareContext: got %q err=%v, want %q", inner.prepareCtx, err, want)
	}
	if _, err := c.ExecContext(ctx, q, nil); err != nil || inner.exec != want {
		t.Fatalf("ExecContext: got %q err=%v, want %q", inner.exec, err, want)
	}
	if _, err := c.QueryContext(ctx, q, nil); err != io.EOF || inner.query != want {
		t.Fatalf("QueryContext: got %q err=%v, want %q", inner.query, err, want)
	}
}

func TestRebindConnectorLeavesDollarPlaceholdersAndLiterals(t *testing.T) {
	t.Parallel()
	inner := &recordingConn{}
	c := &rebindConn{Conn: inner}
	// Already-rebound SQL (no "?") must pass through untouched: call sites may rebind first.
	const already = `SELECT pg_advisory_xact_lock($1)`
	if _, err := c.ExecContext(context.Background(), already, nil); err != nil || inner.exec != already {
		t.Fatalf("already-rebound SQL changed: %q err=%v", inner.exec, err)
	}
	// A "?" inside a string literal is data, not a placeholder.
	const literal = `SELECT 'model:?*' WHERE x = ?`
	const wantLiteral = `SELECT 'model:?*' WHERE x = $1`
	if _, err := c.ExecContext(context.Background(), literal, nil); err != nil || inner.exec != wantLiteral {
		t.Fatalf("literal mishandled: %q err=%v, want %q", inner.exec, err, wantLiteral)
	}
}

func TestRebindConnectorForwardsTxOptions(t *testing.T) {
	t.Parallel()
	inner := &recordingConn{}
	c := &rebindConn{Conn: inner}
	opts := driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelReadCommitted), ReadOnly: true}
	_, _ = c.BeginTx(context.Background(), opts)
	if !inner.began || inner.beginOpts.Isolation != opts.Isolation || inner.beginOpts.ReadOnly != opts.ReadOnly {
		t.Fatalf("BeginTx did not forward options verbatim: began=%t opts=%+v", inner.began, inner.beginOpts)
	}
}
