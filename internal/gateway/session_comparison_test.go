package gateway

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSessionComparisonScopeAndEvidence(t *testing.T) {
	e := limitsFixture(t)
	start := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	svc := access.PrincipalKindService
	id := func(s string) string { return strings.Repeat(s, 64) }
	// Task 3 ends exactly when 7 starts. Only tasks 1 and 2 qualify for 7.
	for i, item := range []struct {
		task, user string
		kind       *string
		minute     int
	}{
		{"0", "bob", nil, -1}, {"1", "bob", nil, 1}, {"2", "bob", nil, 2},
		{"3", "bob", nil, 3}, {"4", "bob", &svc, 4}, {"5", "carol", nil, 5},
		{"6", "bob", &svc, 6}, {"7", "bob", nil, 7}, {"3", "bob", nil, 7},
		{"7", "bob", nil, 8}, {"7", "bob", nil, 9}, {"8", "bob", nil, 10},
	} {
		row := meter.Row{RequestID: string(rune('a' + i)), Time: start.Add(time.Duration(item.minute) * time.Minute),
			User: item.user, PrincipalKind: item.kind, SessionKeyHash: id(item.task), SessionSource: "header",
			Capability: "model:managed/private-route", RequestedModel: "report", SlotRevision: 1, Status: "ok"}
		if item.task == "7" && item.minute == 7 {
			row.Dims = []meter.Dim{
				{Dim: "input_tokens", Quantity: 2, Currency: "USD", UnitPrice: 0.25, Cost: 0.5},
				{Dim: "cache_read_tokens", Quantity: 1, Currency: "USD", UnitPrice: 0},
				{Dim: "output_tokens", Quantity: 1, PriceStatus: "unknown"},
				{Dim: "private-dimension", Quantity: 1, Currency: "USD", UnitPrice: 3},
			}
			row.Attempts = []meter.Attempt{{Status: "error", ProviderRequestID: "private-id"},
				{Status: "ok", UpstreamModel: "private-target", Dims: row.Dims}}
		} else if item.minute == 9 {
			row.Status, row.PriceSource, row.Microdollars = "denied", priceNoEgress, new(int64)
		}
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}

	const member, admin = "/portal/api/sessions", "/admin/api/sessions"
	const dates = "?from=2026-07-01&to=2026-07-01"
	const prev = dates + "&previous_for="
	get := func(user, path string, want int) []byte {
		t.Helper()
		w := limitsRequest(t, e, "GET", path, user, "", "", want)
		if user == "bob" {
			assertNoProviderLeaks(t, path, w, []string{"private-", "principal_kind", "attempts", "upstream_model", "provider_request_id"})
		}
		return w.Body.Bytes()
	}
	for _, tc := range []struct {
		user, path, want string
		total            int
	}{
		{"bob", member + prev + id("7") + "&limit=1", "2", 2},
		{"alice", admin + prev + id("7") + "&limit=1&offset=1", "1", 2},
		{"alice", admin + prev + id("6"), "4", 1},
	} {
		var list struct {
			Sessions []struct{ ID string }
			Total    int
		}
		raw := get(tc.user, tc.path, 200)
		if json.Unmarshal(raw, &list) != nil || list.Total != tc.total || len(list.Sessions) != 1 || list.Sessions[0].ID != id(tc.want) {
			t.Fatalf("wrong comparison candidates %s", raw)
		}
	}
	for _, anchor := range []string{"0", "5", "6", "f"} {
		get("bob", member+prev+id(anchor), 404)
	}
	for _, path := range []string{member + prev + "bad", member + prev + id("7") + "&infer=1",
		member + "/live?previous_for=" + id("7"), member + "/" + id("7") + prev + id("7")} {
		get("bob", path, 400)
	}
	var detail struct{ Steps []map[string]any }
	raw := get("bob", member+"/"+id("7")+dates, 200)
	if json.Unmarshal(raw, &detail) != nil || len(detail.Steps) != 3 {
		t.Fatalf("unexpected timeline %s", raw)
	}
	a, b, c := detail.Steps[0], detail.Steps[1], detail.Steps[2]
	if _, known := b["attempt_count"]; known || a["attempt_count"] != float64(2) || c["attempt_count"] != float64(0) {
		t.Fatalf("retry, unknown and denied attempts %s", raw)
	}
	input := map[string]any{"dim": "input_tokens", "currency": "USD", "unit_price": 0.25}
	read := map[string]any{"dim": "cache_read_tokens", "currency": "USD", "unit_price": float64(0)}
	if !reflect.DeepEqual(a["rates"], []any{input, read}) && !reflect.DeepEqual(a["rates"], []any{read, input}) {
		t.Fatalf("projected rates %v", a["rates"])
	}
}
