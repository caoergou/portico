package access

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSessionPauseWithRelatedCalls(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, svc *Service) {
		st := svc.SQLiteStore()
		now := time.Now().UTC()
		hash := strings.Repeat("d", 64)
		row := AttemptIntent{UserID: "alice", SessionKeyHash: hash, SessionSource: "header"}
		add := func(cap string) {
			row.RequestID, row.Capability = cap, cap
			pauseIntent(t, st, row)
		}
		change := func(rev int64, until time.Time) (SessionPause, error) {
			return st.ChangeSessionPause(t.Context(), hash, "alice", rev, until, now, pauseAudit("alice", "event"))
		}
		add("tool:image-generation")
		if _, err := change(0, now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("tool alone must not start a pause: %v", err)
		}
		add("model:chat")
		add("mcp:docs")
		paused, err := change(0, now.Add(time.Hour))
		if err != nil || paused.Revision != 1 {
			t.Fatalf("pause with tools: %v", err)
		}
		add("skill:guide")
		if resumed, err := change(1, time.Time{}); err != nil || resumed.Revision != 2 || !resumed.PausedUntil.IsZero() {
			t.Fatalf("resume after a skill read: %v", err)
		}
		row.UserID = "bob"
		add("mcp:other")
		if _, err := change(2, now.Add(time.Hour)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("conflicting owner on a related call: %v", err)
		}
	})
}
