package access

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/config"
)

// onBothTestStores runs a test on SQLite and, when a server is named, on PostgreSQL.
func onBothTestStores(t *testing.T, run func(*testing.T, *Service)) {
	t.Run("sqlite", func(t *testing.T) {
		run(t, openIdentityTestStore(t, &config.Config{}, filepath.Join(t.TempDir(), "access.db")))
	})
	t.Run("postgres", func(t *testing.T) {
		run(t, openIdentityTestStore(t, &config.Config{}, postgresAccessTestDSN(t)))
	})
}

func TestToolVersionReadsReportErrors(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		for _, hash := range []string{"v1", "v2"} {
			if err := s.CheckPin(t.Context(), "docs/search", hash, hash, time.Now(), time.Now()); err != nil {
				t.Fatalf("%s: %v", hash, err)
			}
		}
		ended, cancel := context.WithCancel(t.Context())
		cancel()
		if got, err := s.Drifted(ended); got != nil || !errors.Is(err, ErrStoreUnreadable) {
			t.Errorf("list for a request that ended: %v %v", got, err)
		}
		if _, _, err := s.ToolPin(ended, "docs/search"); !errors.Is(err, ErrStoreUnreadable) {
			t.Errorf("one tool for a request that ended: %v", err)
		}
		if reviewed, pending, err := s.ToolPin(t.Context(), "docs/new"); reviewed+pending != "" || err != nil {
			t.Errorf("a tool that was never listed: %q %q %v", reviewed, pending, err)
		}

		// A row that cannot be read is not left out of the list.
		if _, err := s.SQLiteStore().DB().Exec(`ALTER TABLE tool_pins RENAME TO saved`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SQLiteStore().DB().Exec(`CREATE VIEW tool_pins AS SELECT pin_key, NULL AS hash, description, pending_hash, pending_description, pending_at, pinned_at FROM saved`); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Drifted(t.Context()); got != nil || !errors.Is(err, ErrStoreUnreadable) {
			t.Errorf("list with a damaged row: %v %v", got, err)
		}
	})
}

// The upstream took its change back. As long as that is not saved, the tool stays hidden.
func TestCheckPinReportsUnsavedResult(t *testing.T) {
	s := openIdentityTestStore(t, &config.Config{}, filepath.Join(t.TempDir(), "access.db"))
	for _, hash := range []string{"v1", "v2"} {
		if err := s.CheckPin(t.Context(), "docs/search", hash, hash, time.Now(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SQLiteStore().DB().Exec(`CREATE TRIGGER no_update BEFORE UPDATE ON tool_pins BEGIN SELECT RAISE(ABORT, 'read only'); END`); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPin(t.Context(), "docs/search", "v1", "v1", time.Now(), time.Now()); !errors.Is(err, ErrStoreUnreadable) {
		t.Errorf("not saved: %v", err)
	}
	if _, err := s.SQLiteStore().DB().Exec(`DROP TRIGGER no_update`); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckPin(t.Context(), "docs/search", "v1", "v1", time.Now(), time.Now()); err != nil {
		t.Errorf("saved: %v", err)
	}
	if _, pending, err := s.ToolPin(t.Context(), "docs/search"); pending != "" || err != nil {
		t.Errorf("still waiting for review: %q %v", pending, err)
	}
}

// Only a list that was asked for after the answer with a change can replace or clear it.
func TestCheckPinIgnoresOlderLists(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		start := time.Now()
		check := func(hash string, asked, answered int, pending string) {
			t.Helper()
			at := func(seconds int) time.Time { return start.Add(time.Duration(seconds) * time.Second) }
			err := s.CheckPin(t.Context(), "docs/search", hash, hash, at(asked), at(answered))
			reviewed, saved, readErr := s.ToolPin(t.Context(), "docs/search")
			if err != nil || readErr != nil || reviewed != "v1" || saved != pending {
				t.Errorf("%s: %v, reviewed %q, pending %q (%v), want %q", hash, err, reviewed, saved, readErr, pending)
			}
		}
		check("v1", 0, 1, "")
		check("v2", 10, 20, "v2")
		for _, asked := range []int{5, 15, 20} { // before, during and at the answer
			check("v1", asked, 30, "v2")
			check("v3", asked, 30, "v2")
		}
		check("v2", 40, 50, "v2") // the server still has it
		check("v1", 30, 60, "v2")
		check("v3", 51, 60, "v3")
		check("v1", 61, 70, "")
	})
}

func TestApprovePin(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, s *Service) {
		const key = "docs/search"
		event := AuditEvent{Actor: "admin", Action: "tool.approve", TargetKind: "tool", TargetID: key}
		expect := func(when, reviewed, pending string, records int) {
			t.Helper()
			gotReviewed, gotPending, err := s.ToolPin(t.Context(), key)
			count, countErr := s.CountAuditEvents(t.Context(), AuditQuery{})
			if err != nil || countErr != nil || gotReviewed != reviewed || gotPending != pending || count != records {
				t.Errorf("%s: reviewed %q, pending %q, %d records (%v, %v)", when, gotReviewed, gotPending, count, err, countErr)
			}
		}
		for _, hash := range []string{"v1", "v2"} {
			if err := s.ApprovePin(t.Context(), key, hash, event); !errors.Is(err, ErrNotFound) {
				t.Errorf("nothing waits: %v", err)
			}
			if err := s.CheckPin(t.Context(), key, hash, "with a \x00 byte", time.Now(), time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		for _, other := range []string{"", "v1", "v3"} { // the administrator has read something else
			if err := s.ApprovePin(t.Context(), key, other, event); !errors.Is(err, ErrPinChanged) {
				t.Errorf("accepted %q: %v", other, err)
			}
		}
		if _, err := s.SQLiteStore().DB().Exec(`ALTER TABLE audit_events RENAME TO gone`); err != nil {
			t.Fatal(err)
		}
		if err := s.ApprovePin(t.Context(), key, "v2", event); err == nil {
			t.Error("accepted without a record")
		}
		if _, err := s.SQLiteStore().DB().Exec(`ALTER TABLE gone RENAME TO audit_events`); err != nil {
			t.Fatal(err)
		}
		expect("not recorded", "v1", "v2", 0)
		if err := s.ApprovePin(t.Context(), key, "v2", event); err != nil {
			t.Error(err)
		}
		expect("accepted", "v2", "", 1)
	})
}
