package db

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"
)

type recordedExec struct {
	query string
	args  []any
}

type fakeTxExecer struct {
	mu      sync.Mutex
	calls   []recordedExec
	failAt  int // 1-based call index to fail; 0 means never fail
	failErr error
}

func (f *fakeTxExecer) ExecContext(_ context.Context, query string, args ...any) (sql.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	copied := append([]any(nil), args...)
	f.calls = append(f.calls, recordedExec{query: query, args: copied})
	if f.failAt > 0 && len(f.calls) == f.failAt {
		return nil, f.failErr
	}
	return fakeSQLResult{}, nil
}

type fakeSQLResult struct{}

func (fakeSQLResult) LastInsertId() (int64, error) { return 0, nil }
func (fakeSQLResult) RowsAffected() (int64, error) { return 1, nil }

func TestPGPoolConfigDefaultsAndValidation(t *testing.T) {
	def := DefaultPGPoolConfig()
	if def.MaxOpenConns != 25 || def.MaxIdleConns != 10 ||
		def.ConnMaxLifetime != 30*time.Minute || def.ConnMaxIdleTime != 5*time.Minute {
		t.Fatalf("unexpected defaults: %+v", def)
	}

	// Zero config fills all defaults.
	norm, err := (PGPoolConfig{}).Normalized()
	if err != nil {
		t.Fatalf("Normalized zero config: %v", err)
	}
	if norm != def {
		t.Fatalf("Normalized zero config = %+v, want %+v", norm, def)
	}

	// MaxIdleConns is clamped when it exceeds MaxOpenConns.
	clamped, err := (PGPoolConfig{MaxOpenConns: 4, MaxIdleConns: 12}).Normalized()
	if err != nil {
		t.Fatalf("Normalized clamped config: %v", err)
	}
	if clamped.MaxOpenConns != 4 || clamped.MaxIdleConns != 4 {
		t.Fatalf("expected MaxIdleConns clamped to 4, got %+v", clamped)
	}

	// Reject any negative field.
	badCases := []struct {
		name string
		cfg  PGPoolConfig
	}{
		{"negative_open", PGPoolConfig{MaxOpenConns: -1}},
		{"negative_idle", PGPoolConfig{MaxIdleConns: -1}},
		{"negative_lifetime", PGPoolConfig{ConnMaxLifetime: -time.Second}},
		{"negative_idle_time", PGPoolConfig{ConnMaxIdleTime: -time.Second}},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.cfg.Validate(); !errors.Is(err, ErrInvalidPoolConfig) {
				t.Fatalf("Validate(%+v) = %v, want ErrInvalidPoolConfig", tc.cfg, err)
			}
			if _, err := tc.cfg.Normalized(); !errors.Is(err, ErrInvalidPoolConfig) {
				t.Fatalf("Normalized(%+v) = %v, want ErrInvalidPoolConfig", tc.cfg, err)
			}
		})
	}
}

func TestApplyPGPoolConfig(t *testing.T) {
	if err := ApplyPGPoolConfig(nil, DefaultPGPoolConfig()); !errors.Is(err, ErrNilDB) {
		t.Fatalf("ApplyPGPoolConfig(nil) = %v, want ErrNilDB", err)
	}

	pool, err := OpenSQLiteWriter("")
	if err != nil {
		t.Fatalf("OpenSQLiteWriter: %v", err)
	}
	defer pool.Close()

	if err := ApplyPGPoolConfig(pool, PGPoolConfig{MaxOpenConns: -5}); !errors.Is(err, ErrInvalidPoolConfig) {
		t.Fatalf("ApplyPGPoolConfig(negative) = %v, want ErrInvalidPoolConfig", err)
	}

	cfg := PGPoolConfig{
		MaxOpenConns:    16,
		MaxIdleConns:    8,
		ConnMaxLifetime: 15 * time.Minute,
		ConnMaxIdleTime: 2 * time.Minute,
	}
	if err := ApplyPGPoolConfig(pool, cfg); err != nil {
		t.Fatalf("ApplyPGPoolConfig(valid): %v", err)
	}
	if got := pool.Stats().MaxOpenConnections; got != 16 {
		t.Fatalf("pool.Stats().MaxOpenConnections = %d, want 16", got)
	}
}

func TestWithAdvisoryXactLocksOrderingDedupAndSQLiteNoop(t *testing.T) {
	keysA := []LockKey{
		{Namespace: "dept_pool", Resource: "d1"},
		{Namespace: "personal", Resource: "u1"},
		{Namespace: "org_pool", Resource: "o1"},
		{Namespace: "personal", Resource: "u1"},  // duplicate
		{Namespace: "dept_pool", Resource: "d1"}, // duplicate
	}
	keysB := []LockKey{
		{Namespace: "org_pool", Resource: "o1"},
		{Namespace: "personal", Resource: "u1"},
		{Namespace: "dept_pool", Resource: "d1"},
	}

	wantIDs := []int64{
		AdvisoryLockKey("personal", "u1"),
		AdvisoryLockKey("dept_pool", "d1"),
		AdvisoryLockKey("org_pool", "o1"),
	}
	slices.Sort(wantIDs)
	wantIDs = slices.Compact(wantIDs)

	// Postgres: strictly ascending, deduplicated, identical order regardless of input permutation.
	for name, keys := range map[string][]LockKey{"orderA": keysA, "orderB": keysB} {
		t.Run("postgres_"+name, func(t *testing.T) {
			fake := &fakeTxExecer{}
			called := false
			err := WithAdvisoryXactLocks(context.Background(), DialectPostgres, fake, keys, func(ctx context.Context) error {
				called = true
				return nil
			})
			if err != nil {
				t.Fatalf("WithAdvisoryXactLocks: %v", err)
			}
			if !called {
				t.Fatalf("expected callback to be invoked")
			}
			if len(fake.calls) != len(wantIDs) {
				t.Fatalf("exec calls = %d, want %d", len(fake.calls), len(wantIDs))
			}
			for i, call := range fake.calls {
				if call.query != advisoryXactLockSQL {
					t.Fatalf("call[%d].query = %q, want %q", i, call.query, advisoryXactLockSQL)
				}
				if len(call.args) != 1 || call.args[0] != wantIDs[i] {
					t.Fatalf("call[%d].args = %v, want [%d]", i, call.args, wantIDs[i])
				}
			}
		})
	}

	// SQLite: zero SQL calls, even with nil execer, callback still executes.
	t.Run("sqlite_noop", func(t *testing.T) {
		fake := &fakeTxExecer{}
		called := false
		if err := WithAdvisoryXactLocks(context.Background(), DialectSQLite, fake, keysA, func(ctx context.Context) error {
			called = true
			return nil
		}); err != nil {
			t.Fatalf("WithAdvisoryXactLocks(sqlite): %v", err)
		}
		if !called {
			t.Fatalf("expected callback to be invoked under sqlite")
		}
		if len(fake.calls) != 0 {
			t.Fatalf("expected 0 SQL calls under sqlite, got %d", len(fake.calls))
		}
		if err := WithAdvisoryXactLocks(context.Background(), DialectSQLite, nil, keysB, func(ctx context.Context) error {
			return nil
		}); err != nil {
			t.Fatalf("WithAdvisoryXactLocks(sqlite, nil exec): %v", err)
		}
	})
}

func TestWithAdvisoryXactLocksErrorsAndValidation(t *testing.T) {
	keys := []LockKey{
		{Namespace: "personal", Resource: "u1"},
		{Namespace: "dept_pool", Resource: "d1"},
		{Namespace: "org_pool", Resource: "o1"},
	}

	// Abort immediately when a lock acquisition fails.
	boom := errors.New("lock timeout")
	fake := &fakeTxExecer{failAt: 2, failErr: boom}
	called := false
	err := WithAdvisoryXactLocks(context.Background(), DialectPostgres, fake, keys, func(ctx context.Context) error {
		called = true
		return nil
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected wrapped boom error, got %v", err)
	}
	if called {
		t.Fatalf("callback must not run when lock acquisition fails")
	}
	if len(fake.calls) != 2 {
		t.Fatalf("expected execution to stop at failing call 2, got %d calls", len(fake.calls))
	}

	// Propagate callback error.
	cbErr := errors.New("insufficient budget")
	err = WithAdvisoryXactLocks(context.Background(), DialectPostgres, &fakeTxExecer{}, keys[:1], func(ctx context.Context) error {
		return cbErr
	})
	if !errors.Is(err, cbErr) {
		t.Fatalf("expected callback error, got %v", err)
	}

	// Input validation checks.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	noopFn := func(context.Context) error { return nil }
	//nolint:staticcheck // intentionally testing nil context guard.
	if err := WithAdvisoryXactLocks(nil, DialectPostgres, &fakeTxExecer{}, keys, noopFn); !errors.Is(err, ErrNilContext) {
		t.Fatalf("nil ctx = %v, want ErrNilContext", err)
	}
	if err := WithAdvisoryXactLocks(canceledCtx, DialectPostgres, &fakeTxExecer{}, keys, noopFn); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx = %v, want context.Canceled", err)
	}
	if err := WithAdvisoryXactLocks(context.Background(), Dialect("mysql"), &fakeTxExecer{}, keys, noopFn); err == nil {
		t.Fatalf("expected error for unsupported dialect")
	}
	if err := WithAdvisoryXactLocks(context.Background(), DialectPostgres, &fakeTxExecer{}, keys, nil); !errors.Is(err, ErrNilCallback) {
		t.Fatalf("nil fn = %v, want ErrNilCallback", err)
	}
	if err := WithAdvisoryXactLocks(context.Background(), DialectPostgres, nil, keys, noopFn); !errors.Is(err, ErrNilExecer) {
		t.Fatalf("nil exec under postgres = %v, want ErrNilExecer", err)
	}
	if err := WithAdvisoryXactLocks(context.Background(), DialectSQLite, nil, nil, noopFn); !errors.Is(err, ErrEmptyLockKeys) {
		t.Fatalf("empty keys = %v, want ErrEmptyLockKeys", err)
	}
	for _, badKey := range []LockKey{
		{Namespace: "", Resource: "u1"},
		{Namespace: "   ", Resource: "u1"},
		{Namespace: "personal", Resource: ""},
		{Namespace: "personal", Resource: "\t"},
	} {
		if err := WithAdvisoryXactLocks(context.Background(), DialectSQLite, nil, []LockKey{badKey}, noopFn); !errors.Is(err, ErrInvalidLockKey) {
			t.Fatalf("bad key %+v = %v, want ErrInvalidLockKey", badKey, err)
		}
	}
}

// Two callers that name the same members in another order, with other modes, must
// ask for the locks in the same order.
func TestMemberLocksHaveOneOrder(t *testing.T) {
	key := func(id string) LockKey { return LockKey{Namespace: "member", Resource: id} }
	orders := [][]int64{}
	for _, keys := range [][2][]LockKey{
		{{key("a")}, {key("c"), key("a"), key("b"), key("b")}},
		{{key("b")}, {key("b"), key("a"), key("c")}},
	} {
		var exec fakeTxExecer
		if err := AcquireMemberLocks(t.Context(), DialectPostgres, &exec, keys[0], keys[1]); err != nil {
			t.Fatal(err)
		}
		if len(exec.calls) != 1 {
			t.Fatalf("%d statements", len(exec.calls))
		}
		ids, modes := exec.calls[0].args[0].([]int64), exec.calls[0].args[1].([]bool)
		if len(ids) != 3 || !slices.IsSorted(ids) {
			t.Fatalf("locks %v", ids)
		}
		for i, id := range ids {
			if modes[i] != (id == keys[0][0].Key()) {
				t.Errorf("lock %d is exclusive: %t", id, modes[i])
			}
		}
		orders = append(orders, ids)
	}
	if !slices.Equal(orders[0], orders[1]) {
		t.Errorf("other orders: %v", orders)
	}
	var exec fakeTxExecer
	if err := AcquireMemberLocks(t.Context(), DialectSQLite, &exec, []LockKey{key("a")}, nil); err != nil || len(exec.calls) != 0 {
		t.Errorf("SQLite: %v, %d statements", err, len(exec.calls))
	}
	if err := AcquireMemberLocks(t.Context(), DialectSQLite, &exec, nil, []LockKey{{}}); !errors.Is(err, ErrInvalidLockKey) {
		t.Errorf("no key: %v", err)
	}
}
