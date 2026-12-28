package gateway

import (
	"slices"
	"strings"
	"testing"
)

func TestSlotRetiredPrimaryAccess(t *testing.T) {
	for _, name := range []string{"matching", "route edit", "extra person", "extra group", "missing evidence"} {
		t.Run(name, func(t *testing.T) {
			e := replacementFixture(t)
			approve := func(user, model string) {
				t.Helper()
				req, err := e.g.Access.RequestAccess(user, "model:managed/"+model, "")
				if err != nil {
					t.Fatal(err)
				}
				limitsRequest(t, e, "POST", "/admin/api/requests/"+req.ID, "alice", "", `{"approve":true}`, 200)
			}
			key := "kc"
			if name == "missing evidence" {
				key = "kb" // inherited permission alone cannot prove that nobody else lost access
			} else {
				approve("carol", "alpha")
				approve("carol", "beta")
			}
			call := func() { limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 200) }
			call()
			db := e.g.Access.SQLiteStore().DB()
			if name == "route edit" {
				route, _ := e.g.findChannel("alpha")
				route.PublicModel = "other"
				if _, err := e.g.saveChannel(route, false); err != nil {
					t.Fatal(err)
				}
			} else {
				limitsRequest(t, e, "POST", "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"alpha","revision":1}]}`, 200)
				var raw string
				if err := db.QueryRow("SELECT summary FROM audit_events WHERE action='channel.archive'").Scan(&raw); err != nil || strings.Contains(strings.ToLower(raw), "carol") {
					t.Fatalf("archive audit missing or disclosed a grant holder: %v", err)
				}
			}
			switch name {
			case "extra person":
				approve("dan", "b*")
			case "extra group":
				limitsRequest(t, e, "PUT", "/admin/api/model-access/beta", "alice", "", `{"groups":["design"],"revision":0}`, 200)
			case "missing evidence":
				if _, err := db.Exec("DELETE FROM audit_events WHERE action='channel.archive'"); err != nil {
					t.Fatal(err)
				}
			}
			review := getSlotDecision(t, e, updateCoding)
			if name == "matching" || name == "route edit" {
				if !review.Allowed || review.Checks["access"] != "verified" {
					t.Fatalf("matching personal approvals blocked: %v %v", review.Checks, review.Reasons)
				}
				saveReviewedSlot(t, e, updateCoding, review, 200)
				call()
				return
			}
			if review.Allowed || !slices.Contains(review.Reasons, "access") {
				t.Fatalf("unsafe replacement allowed: %v %v", review.Checks, review.Reasons)
			}
			saveReviewedSlot(t, e, updateCoding, review, 409)
		})
	}
}
