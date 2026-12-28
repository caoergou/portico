package access

import (
	"crypto/sha256"
	"testing"
	"time"
)

func TestObservationWatermark(t *testing.T) {
	testObservationWatermark(t, t.TempDir()+"/state.db")
}

func TestPostgresObservationWatermark(t *testing.T) {
	testObservationWatermark(t, postgresAccessTestDSN(t))
}

func testObservationWatermark(t *testing.T, dir string) {
	now := time.Now().UTC()
	key := sha256.Sum256([]byte("resource"))
	read := func(s ConfigRepository, at time.Time, content string, want bool) {
		t.Helper()
		got, err := AcceptObservation(t.Context(), s, key, at, sha256.Sum256([]byte(content)))
		if err != nil || got != want {
			t.Fatalf("accepted = %t, want %t, err=%v", got, want, err)
		}
	}
	open := func() *Service {
		s := New(readOnlyTestConfig())
		if err := s.UseStore(dir); err != nil {
			t.Fatal(err)
		}
		return s
	}
	a := open()
	read(a.ConfigRepo(), now, "full", true)
	read(a.ConfigRepo(), now, "full", true)
	read(a.ConfigRepo(), now, "spent", false)
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	b := open()
	defer b.Close()
	read(b.ConfigRepo(), now, "full", false)
	read(b.ConfigRepo(), now.Add(-time.Nanosecond), "full", false)
	read(b.ConfigRepo(), now.Add(time.Nanosecond), "spent", true)
	read(b.ConfigRepo(), now, "full", false)
}

func TestObservationSnapshot(t *testing.T) {
	testObservationSnapshotAcrossReplicas(t, t.TempDir()+"/state.db", false)
}

func TestPostgresObservationSnapshotAcrossReplicas(t *testing.T) {
	testObservationSnapshotAcrossReplicas(t, postgresAccessTestDSN(t), true)
}

func testObservationSnapshotAcrossReplicas(t *testing.T, dir string, replicated bool) {
	open := func() *Service {
		r := New(readOnlyTestConfig())
		if err := r.UseStore(dir); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { r.Close() })
		return r
	}
	first := open()
	// SQLite deliberately permits only one process on its data directory.
	second := first
	if replicated {
		second = open()
	}
	now := time.Now().UTC()
	put := func(replica *Service, ref, state string, at time.Time) Observation {
		o := Observation{sha256.Sum256([]byte(ref)), at, sha256.Sum256([]byte(state))}
		if ok, err := AcceptObservation(t.Context(), replica.ConfigRepo(), o.Key, o.At, o.Digest); err != nil || !ok {
			t.Fatalf("unexpected observation rejection %v", err)
		}
		return o
	}
	put(first, "week", "blocked", now)
	old := put(first, "short", "ready", now)
	updated := put(second, "short", "blocked", now.Add(time.Second))
	next := put(second, "week", "ready", now.Add(2*time.Second))
	for _, v := range []Observation{old, updated} {
		current, err := CurrentObservations(t.Context(), first.ConfigRepo(), []Observation{v, next})
		if err != nil || !current[next.Key] || current[v.Key] != (v == updated) {
			t.Fatalf("inconsistent receipt snapshot %v", err)
		}
	}
}
