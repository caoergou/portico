package access

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTaskStepsIncludeMarkedToolsAndSkills(t *testing.T) {
	onBothTestStores(t, func(t *testing.T, svc *Service) {
		st := svc.SQLiteStore()
		now := time.Now().UTC()
		hash := strings.Repeat("c", 64)
		for i, capability := range []string{"model:chat", "tool:image-generation", "mcp:docs", "skill:guide", "skill:", "mcp:", "model:", "tool:unknown", "skill:unmarked", "mcp:other"} {
			row := AttemptIntent{RequestID: fmt.Sprintf("step-%d", i), CreatedAt: now.Add(time.Duration(i) * time.Second), SessionKeyHash: hash, SessionSource: "header", UserID: "bob", Capability: capability}
			switch i {
			case 8:
				row.SessionKeyHash, row.SessionSource = "", ""
			case 9:
				row.UserID = "other"
				row.SessionKeyHash = strings.Repeat("d", 64)
			}
			id, err := st.InsertAttemptIntent(t.Context(), row)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.SettleAttempt(t.Context(), AttemptSettlement{ID: id, Status: "ok", SettledAt: row.CreatedAt}); err != nil {
				t.Fatal(err)
			}
		}
		// Only the skill is recent. Its task still includes the earlier steps.
		for _, live := range []bool{false, true} {
			for _, user := range []string{"bob", ""} {
				f := UsageFilter{UserID: user, To: now.Add(time.Minute)}
				if live {
					f.ActiveSince = now.Add(3 * time.Second)
				}
				var got []string
				err := st.VisitSessionRows(t.Context(), f, "", !live, func(row LedgerEvent) error {
					got = append(got, row.RequestID)
					return nil
				})
				want := []string{"step-0", "step-1", "step-2", "step-3"}
				if user == "" {
					want = append(want, "step-9")
				}
				if err != nil || !slices.Equal(got, want) {
					t.Errorf("live=%t user=%q: got %v, %v, want %v", live, user, got, err, want)
				}
			}
		}
	})
}
