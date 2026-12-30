package db

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestOpenPostgresPoolDriverAndConfig(t *testing.T) {
	t.Parallel()

	if !slices.Contains(sql.Drivers(), "pgx") {
		t.Fatalf("expected pure-Go pgx driver to be registered in sql.Drivers(), got %v", sql.Drivers())
	}

	pool, err := OpenPostgresPool("postgres://tollarch:supersecret@127.0.0.1:5432/tollarch?sslmode=disable", PGPoolConfig{
		MaxOpenConns:    32,
		MaxIdleConns:    12,
		ConnMaxLifetime: 20 * time.Minute,
		ConnMaxIdleTime: 3 * time.Minute,
	})
	if err != nil {
		t.Fatalf("OpenPostgresPool valid DSN: %v", err)
	}
	defer pool.Close()

	if got := pool.Stats().MaxOpenConnections; got != 32 {
		t.Fatalf("MaxOpenConnections = %d, want 32", got)
	}

	// Reject non-postgres URLs and negative pool settings without leaking secrets.
	badDSNs := []string{
		"",
		"/tmp/tollarch.db",
		"sqlite:///tmp/tollarch.db",
		"mysql://admin:topsecret@127.0.0.1:3306/tollarch",
		"postgres://admin:topsecret@:99999/tollarch",
	}
	for _, dsn := range badDSNs {
		p, err := OpenPostgresPool(dsn, DefaultPGPoolConfig())
		if p != nil {
			_ = p.Close()
		}
		if err == nil {
			t.Fatalf("expected error for DSN %q, got nil", dsn)
		}
		if strings.Contains(err.Error(), "topsecret") {
			t.Fatalf("error leaked raw password: %v", err)
		}
	}

	if p, err := OpenPostgresPool("postgresql://u:p@localhost:5432/db", PGPoolConfig{MaxOpenConns: -1}); err == nil {
		_ = p.Close()
		t.Fatal("expected ErrInvalidPoolConfig for negative MaxOpenConns")
	}
}
