package access

import (
	"context"
	"testing"
	"time"
)

func TestRouteHealthV1RetentionAndRestart(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	open := func() *SQLiteStore {
		t.Helper()
		s, err := OpenSQLiteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	}
	old := open()
	if _, err := old.db.Exec(`DROP TABLE route_health_history;
		INSERT INTO api_keys(id, user_id, key_hash, created_at) VALUES ('key', 'alice', 'old-hash', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s := open()
	now := time.Date(2026, 12, 12, 0, 0, 0, 20, time.UTC)
	start := now.Add(-24 * time.Hour)
	change := func(at time.Time) RouteHealthChange {
		return RouteHealthChange{Time: at, ConnectionID: "account", PublicModel: "model", State: "cooldown"}
	}
	write := func(events ...RouteHealthChange) {
		t.Helper()
		if err := s.RecordRouteHealth(ctx, events); err != nil {
			t.Fatal(err)
		}
	}
	write(change(start.Add(-time.Nanosecond)))
	write(change(start), change(now))
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRouteHealth(ctx, []RouteHealthChange{change(now)}); err == nil {
		t.Fatal("write to closed store succeeded")
	}
	s = open()
	var keys, count int
	ver, err := s.SchemaVersion()
	if err != nil || ver != TargetSchemaVersion() {
		t.Fatalf("version %d: %v", ver, err)
	}
	if err := s.db.QueryRow(`SELECT (SELECT COUNT(*) FROM api_keys WHERE user_id='alice'), COUNT(*) FROM route_health_history WHERE request_id IS NULL`).Scan(&keys, &count); err != nil || keys != 1 || count != 2 {
		t.Fatalf("keys=%d events=%d error=%v", keys, count, err)
	}
	check := func(at time.Time, n int, truncated bool) []RouteHealthChange {
		t.Helper()
		rows, cut, err := s.RecentRouteHealth(ctx, at)
		if err != nil || len(rows) != n || cut != truncated {
			t.Fatalf("got %d events, truncated=%t: %v", len(rows), cut, err)
		}
		return rows
	}
	check(now.Add(-time.Nanosecond), 1, false)
	check(now.Add(time.Nanosecond), 1, false)
	if rows := check(now, 2, false); !rows[1].Time.Equal(start) || rows[1].ConnectionID != "account" || rows[1].PublicModel != "model" || rows[1].RequestID != "" {
		t.Fatalf("reopened history: %+v", rows)
	}
	more := make([]RouteHealthChange, 98)
	for i := range more {
		more[i] = change(now)
	}
	write(more...)
	check(now, 100, false)
	write(change(now))
	rows := check(now, 100, true)
	for i := 1; i < len(rows); i++ {
		if rows[i].ID >= rows[i-1].ID || !rows[i].Time.Equal(now) {
			t.Fatal("unstable newest-first order")
		}
	}
}
