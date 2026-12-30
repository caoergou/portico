package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestSessionLiveSnapshot(t *testing.T) {
	e := limitsFixture(t)
	start := time.Now().UTC().Add(-time.Hour)
	const member = "/portal/api/sessions/live"
	const admin = "/admin/api/sessions/live"
	for _, path := range []string{member, admin} {
		limitsRequest(t, e, "GET", path, "", "", "", 401)
		limitsRequest(t, e, "GET", path, "", "kb", "", 403)
	}
	limitsRequest(t, e, "GET", admin, "bob", "", "", 403)
	limitsRequest(t, e, "GET", member+"?infer=1", "bob", "", "", 400)
	amounts := []int64{12, 23, 34, 45}
	hash := func(key string) string { return strings.Repeat(key, 64) }
	for i, key := range []string{"a", "b", "a", "c"} {
		at := start.Add(time.Duration(i) * time.Minute)
		if i == 2 {
			at = time.Now().UTC().Add(-2 * time.Minute)
		}
		row := meter.Row{RequestID: "req-" + key, Time: at, User: "bob", Capability: "model:managed/private-target", Client: "codex", RequestedModel: "tollarch/old", SlotRevision: 1, SessionSource: "header", SessionKeyHash: hash(key), Status: "ok", Microdollars: &amounts[i], Currency: "USD", PriceSource: "rate_card"}
		if i < 3 {
			quantity := float64(amounts[i] - 1)
			row.Dims = []meter.Dim{
				{Dim: "input_tokens", Quantity: quantity, Currency: "USD", UnitPrice: 0.000001, Cost: quantity / 1_000_000},
				{Dim: "output_tokens", Quantity: 1, Currency: "USD", UnitPrice: 0.000001, Cost: 0.000001},
			}
		}
		if i == 2 {
			row.RequestID = "recent"
			row.Client = "cursor"
			row.RequestedModel = "tollarch/coding"
		}
		if i == 3 {
			row.CostPending = true
			row.Status = "unknown"
			row.Microdollars = nil
		}
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	seedPendingSlot(t, e, "tollarch/testing")
	id, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: "long-stream", UserID: "bob", CreatedAt: start.Add(30 * time.Minute), Client: "codex", Capability: "model:managed/private-target", SessionKeyHash: hash("b"), SessionSource: "header", RequestedModel: "tollarch/testing", SlotRevision: 1})
	if err != nil {
		t.Fatal(err)
	}
	type item struct {
		ID, Client, Model, State string
		Requests                 int
		CostPending              bool             `json:"cost_pending"`
		InFlight                 int              `json:"in_flight"`
		Cost                     map[string]int64 `json:"cost_microdollars"`
	}
	get := func(path, user string, want int) []item {
		t.Helper()
		w := limitsRequest(t, e, "GET", path, user, "", "", 200)
		var body struct {
			Sessions []item
			Total    int
		}
		if strings.Contains(w.Body.String(), "private-target") || json.Unmarshal(w.Body.Bytes(), &body) != nil || body.Total != want || body.Sessions == nil {
			t.Fatalf("wrong live snapshot %s", w.Body)
		}
		for _, s := range body.Sessions {
			if s.State != "passive_observed" {
				t.Fatalf("state %q", s.State)
			}
		}
		return body.Sessions
	}
	get(member, "carol", 0)
	get(admin, "alice", 2)
	rows := get(member, "bob", 2)
	if len(rows) != 2 || rows[0].ID != hash("a") || rows[0].Model != "tollarch/coding" || rows[0].Client != "cursor" || rows[0].Requests != 2 || rows[0].Cost["USD"] != 46 || rows[0].CostPending {
		t.Fatalf("recent task %+v", rows)
	}
	if rows[1].ID != hash("b") || rows[1].Requests != 2 || rows[1].InFlight != 1 || !rows[1].CostPending || rows[1].Cost["USD"] != 23 {
		t.Fatalf("streaming task %+v", rows)
	}
	if err := e.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: id, Status: "unknown", CostPending: true}); err != nil {
		t.Fatal(err)
	}
	get(member, "bob", 1)
}
