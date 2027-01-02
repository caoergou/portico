package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestMemberChargeNamesWhyACostIsNotKnown(t *testing.T) {
	cents := int64(12_000)
	free := int64(0)
	sent := []meter.Attempt{{Status: "error", HTTPStatus: 500}}
	counted := []meter.Dim{{Dim: "input_tokens", Quantity: 3, PriceStatus: "unknown"}, {Dim: "output_tokens", Quantity: 1, PriceStatus: "unknown"}}
	for _, tc := range []struct {
		name string
		row  meter.Row
		want string
	}{
		{"search without token prices", meter.Row{Status: "ok", PriceSource: "unknown", Dims: append(counted, meter.Dim{Dim: meter.UnpricedSearchFee, PriceStatus: "unknown"})}, chargeUnpriced},
		{"search interrupted before usage", meter.Row{Status: "error", CostPending: true, PriceSource: "unknown", Dims: []meter.Dim{{Dim: meter.UnpricedSearchFee, PriceStatus: "unknown"}}}, chargePending},
		{"search counted before the tokens", meter.Row{Status: "error", CostPending: true, PriceSource: "unknown", Dims: []meter.Dim{{Dim: "web_search_requests", Quantity: 1, Currency: "USD", Cost: 0.01, PriceStatus: "known"}}}, chargePending},
		{"older usage without a price", meter.Row{Status: "ok", CostPending: true, PriceSource: "unknown", Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1}}}, chargeUnpriced},
		{"older failed search", meter.Row{Capability: access.WebSearch, Status: "error", PriceSource: "unknown", CostPending: true}, chargePending},
		{"format failure never sent", meter.Row{Capability: "model:m", Status: "error", Error: model.ErrRequestTranslation.Error(), PriceSource: "unknown", CostPending: true}, chargeNotBilled},
		{"cooldown skip never sent", meter.Row{Capability: "model:m", Status: "error", Error: "route_cooling_down", PriceSource: "unknown", CostPending: true}, chargeNotBilled},
		{"cooldown skip from skipped channels", meter.Row{Capability: "model:m", Status: "error", Error: errModelFailure.Error(), Skipped: []meter.SkippedChannel{{DeploymentID: "dep-1", Reason: "rate_limited"}}, PriceSource: "unknown", CostPending: true}, chargeNotBilled},
		{"zero-token 429 upstream rejection", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429}}, CostPending: true}, chargeNotBilled},
		{"429 on searching model sonar stays pending", meter.Row{Capability: "model:managed/sonar", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, UpstreamModel: "perplexity/sonar-pro"}}, CostPending: true}, chargePending},
		{"429 on openrouter/fusion requested model stays pending", meter.Row{Capability: "model:managed/pool", RequestedModel: "openrouter/fusion", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, UpstreamModel: "gpt-4o"}}, CostPending: true}, chargePending},
		{"429 on openrouter/fusion-flash:free upstream model stays pending", meter.Row{Capability: "model:managed/pool", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, UpstreamModel: "openrouter/fusion-flash:free"}}, CostPending: true}, chargePending},
		{"429 on orcarouter/fusion model is not billed", meter.Row{Capability: "model:managed/pool", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, UpstreamModel: "orcarouter/fusion"}}, CostPending: true}, chargeNotBilled},
		{"429 on :online requested model stays pending", meter.Row{Capability: "model:managed/pool", RequestedModel: "openai/gpt-4o:online", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, UpstreamModel: "gpt-4o"}}, CostPending: true}, chargePending},
		{"429 on hosted-tool attempt stays pending", meter.Row{Capability: "model:managed/pool", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, UpstreamModel: "gpt-5", SlotNeeds: &meter.SlotNeeds{Hosted: true}}}, CostPending: true}, chargePending},
		{"401 on searching model before execution is not billed", meter.Row{Capability: "model:managed/sonar", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 401, UpstreamModel: "perplexity/sonar-pro"}}, CostPending: true}, chargeNotBilled},
		{"zero-token confirmed 503 rejection", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 503, FailureClass: "overloaded"}}, CostPending: true}, chargeNotBilled},
		{"503 that no provider documents", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 503}}, CostPending: true}, chargePending},
		{"529 that no provider documents", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 529}}, CostPending: true}, chargePending},
		{"refusal inside a 200", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 200, FailureClass: "overloaded"}}, CostPending: true}, chargeNotBilled},
		{"error inside a stream after content", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 200, FailureClass: "overloaded", FirstByteMS: &free}}, CostPending: true}, chargePending},
		{"429 with a text", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429, ReplyFormat: "json", ReplyBytes: 120}}, CostPending: true}, chargeNotBilled},
		{"refusal", meter.Row{Capability: "model:m", Status: "denied", Error: quota.ErrUnpriced.Error(), CostPending: true, Dims: counted}, chargeNotBilled},
		{"refusal without egress", meter.Row{Capability: "model:m", Status: "denied", PriceSource: priceNoEgress, Microdollars: &free}, chargeNotBilled},
		{"sent failure with unknown usage", meter.Row{Capability: "model:m", Status: "error", Attempts: sent, CostPending: true}, chargePending},
		{"acceptance unknown", meter.Row{Capability: "model:m", Status: "unknown", Attempts: []meter.Attempt{{Status: "unknown"}}, CostPending: true}, chargePending},
		{"still running", meter.Row{Capability: "model:m", Status: "pending"}, chargePending},
		{"unknown failure without attempts", meter.Row{Capability: "model:m", Status: "error", Error: "something new", CostPending: true}, chargePending},
		{"cancel without attempts", meter.Row{Capability: "model:m", Status: "error", Error: "context canceled", CostPending: true}, chargePending},
		{"unreachable without attempts", meter.Row{Capability: "model:m", Status: "error", Error: model.ErrProviderNotReached.Error(), CostPending: true}, chargePending},
		{"released hold", meter.Row{Capability: "model:m", Status: "error", Error: quota.ErrReservationReleased.Error(), CostPending: true}, chargePending},
		{"no price", meter.Row{Capability: "model:m", Status: "ok", Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200, Dims: counted}}, Dims: counted, PriceSource: "unknown", CostPending: true}, chargeUnpriced},
		{"success without usage", meter.Row{Capability: "model:m", Status: "ok", Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200}}, CostPending: true}, chargePending},
		{"never connected", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", FailureStage: model.StageConnect}}, CostPending: true}, chargeNotBilled},
		{"canceled before a connection", meter.Row{Capability: "model:m", Status: "aborted", Attempts: []meter.Attempt{{Status: "error", FailureStage: model.StageTLS}}, CostPending: true}, chargeNotBilled},
		{"canceled after sending", meter.Row{Capability: "model:m", Status: "aborted", Attempts: []meter.Attempt{{Status: "error", FailureStage: model.StageNoReply, EndedBy: meter.EndedByClient}}, CostPending: true}, chargePending},
		{"canceled while the reply came", meter.Row{Capability: "model:m", Status: "aborted", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 200, FailureStage: model.StageReading, EndedBy: meter.EndedByClient}}, CostPending: true}, chargePending},
		{"canceled during an error in the reply", meter.Row{Capability: "model:m", Status: "aborted", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 200, FailureClass: "overloaded", EndedBy: meter.EndedByClient}}, CostPending: true}, chargePending},
		{"refused by one provider, no connection to the next", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429}, {Status: "error", FailureStage: model.StageDNS}}, CostPending: true}, chargeNotBilled},
		{"refused by one provider, lost at the next", meter.Row{Capability: "model:m", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 429}, {Status: "unknown", FailureStage: model.StageConnect}}, CostPending: true}, chargePending},
		{"refused test", meter.Row{Capability: meter.ProbeCapability + "d", Status: "error", Attempts: []meter.Attempt{{Status: "error", HTTPStatus: 401, Test: true}}, CostPending: true}, chargeNotBilled},
		{"failed test without a recorded call", meter.Row{Capability: meter.ProbeCapability + "d", Status: "error", CostPending: true}, chargePending},
		{"skill file", meter.Row{Capability: "skill:notes", Status: "ok", Dims: []meter.Dim{{Dim: "read", Quantity: 1, PriceStatus: "unknown"}}, CostPending: true}, chargeNotBilled},
		{"skill file without a pending cost", meter.Row{Capability: "skill:notes", Status: "ok", Dims: []meter.Dim{{Dim: "read", Quantity: 1}}}, chargeNotBilled},
		{"skill file with an amount", meter.Row{Capability: "skill:notes", Status: "ok", Microdollars: &cents, Currency: "USD", PriceSource: "rate"}, ""},
		{"refused MCP tool", meter.Row{Capability: "mcp:docs", Status: "error", Error: access.ErrNotEntitled.Error() + ": tool create on docs", CostPending: true}, chargeNotBilled},
		{"MCP tool that failed at the provider", meter.Row{Capability: "mcp:docs", Status: "error", Error: "forbidden", Dims: []meter.Dim{{Dim: "call", Quantity: 1}}, CostPending: true}, chargePending},
		{"MCP tool without a price that failed at the provider", meter.Row{Capability: "mcp:docs", Status: "error", Error: "forbidden", Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}, CostPending: true}, chargeUnpriced},
		{"MCP tool whose result is not confirmed", meter.Row{Capability: "mcp:docs", Status: "unknown", CostPending: true}, chargePending},
		{"tool without a price", meter.Row{Capability: "mcp:docs", Status: "ok", Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}, CostPending: true}, chargeUnpriced},
		{"priced success", meter.Row{Capability: "model:m", Status: "ok", Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200}}, Microdollars: &cents, Currency: "USD", PriceSource: "rate"}, ""},
		// Tool and search calls record no attempts: a failure there is not proof that nothing was sent.
		{"failed tool call", meter.Row{Capability: "tool:search", Status: "error", PriceSource: "unknown", CostPending: true}, chargePending},
		{"tool success without attempts", meter.Row{Capability: "tool:search", Status: "ok", Microdollars: &cents, Currency: "USD", PriceSource: "rate"}, ""},
	} {
		if got := memberCharge(tc.row); got != tc.want {
			t.Errorf("%s: charge %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A request that never reached a provider reads "not billed" in the row and
// adds nothing pending to the member's totals.
func TestMemberUsageMarksUnsentRequestsNotBilled(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC().Add(-time.Minute)
	rows := []meter.Row{
		{Time: now, RequestID: "unsent", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "error", Error: model.ErrRequestTranslation.Error(), PriceSource: "unknown", CostPending: true},
		{Time: now, RequestID: "unpriced", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "ok", PriceSource: "unknown", CostPending: true,
			Attempts: []meter.Attempt{{Status: "ok", HTTPStatus: 200}},
			Dims:     []meter.Dim{{Dim: "input_tokens", Quantity: 3, PriceStatus: "unknown"}, {Dim: "output_tokens", Quantity: 1, PriceStatus: "unknown"}}},
		{Time: now, RequestID: "lost", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "unknown", Error: model.ErrAcceptanceUnknown.Error(), CostPending: true,
			Attempts: []meter.Attempt{{Status: "unknown"}}},
	}
	for _, row := range rows {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	var usage struct {
		Recent []map[string]any `json:"recent"`
	}
	if w := limitsResponse(e, http.MethodGet, "/portal/api/usage", "bob", "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &usage) != nil {
		t.Fatalf("usage: %d %s", w.Code, w.Body)
	}
	got := map[string]map[string]any{}
	for _, r := range usage.Recent {
		got[r["request_id"].(string)] = r
	}
	if r := got["unsent"]; r["charge"] != chargeNotBilled || r["cost_pending"] != nil || r["cost"] != nil {
		t.Fatalf("unsent: %+v", r)
	}
	if r := got["unpriced"]; r["charge"] != chargeUnpriced {
		t.Fatalf("unpriced: %+v", r)
	}
	if r := got["lost"]; r["charge"] != chargePending || r["cost_pending"] != true {
		t.Fatalf("lost: %+v", r)
	}

	var daily struct {
		Daily        []dayTotal `json:"daily"`
		ByCapability []capTotal `json:"by_capability"`
	}
	if w := limitsResponse(e, http.MethodGet, "/portal/api/usage/daily", "bob", "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &daily) != nil {
		t.Fatalf("daily: %d %s", w.Code, w.Body)
	}
	today := daily.Daily[len(daily.Daily)-1]
	if today.Calls != 3 || today.PendingCostRows != 1 || today.UnpricedRows != 1 {
		t.Fatalf("today: %+v", today)
	}
	if len(daily.ByCapability) != 1 || daily.ByCapability[0].PendingCostRows != 1 || daily.ByCapability[0].UnpricedRows != 1 {
		t.Fatalf("month: %+v", daily.ByCapability)
	}
}

func TestCooldownAndKeyLimitDiagnosticsSettleWithoutPendingNoise(t *testing.T) {
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)
	now := time.Now().UTC().Add(-time.Minute)

	keyErr := fmt.Sprintf("%v: scoped key sub-budget exhausted", access.ErrBudget)
	if got := failureCause("denied", keyErr, false); got != "key_limit" {
		t.Fatalf("key sub-budget cause = %q, want key_limit", got)
	}
	if got := memberReason("denied", keyErr, false); got != "key_budget_exceeded" {
		t.Fatalf("key sub-budget member reason = %q, want key_budget_exceeded", got)
	}

	cooldownRow := meter.Row{
		Time: now, RequestID: "cool-skip", User: "bob", Capability: "model:pool", RequestedModel: "pool",
		Status: "error", Error: "route_cooling_down", CostPending: true,
		Skipped: []meter.SkippedChannel{{ConnectionID: "conn-1", DeploymentID: "dep-1", Reason: "rate_limited"}},
	}
	rate429Row := meter.Row{
		Time: now, RequestID: "rate-429", User: "bob", Capability: "model:pool", RequestedModel: "pool",
		Status: "error", Error: errModelFailure.Error(), CostPending: true,
		Attempts: []meter.Attempt{{Status: "error", HTTPStatus: http.StatusTooManyRequests}},
	}
	keyDenyRow := meter.Row{
		Time: now, RequestID: "key-cap", User: "bob", Key: "test-key", KeyID: "k1", Capability: "model:pool", RequestedModel: "pool",
		Status: "denied", Error: keyErr,
	}
	probeRow := meter.Row{
		Time: now, RequestID: "admin-probe", User: "alice", Capability: meter.ProbeCapability + "dep-1",
		Status: "unknown", CostPending: true,
	}
	for _, r := range []meter.Row{cooldownRow, rate429Row, keyDenyRow, probeRow} {
		if err := e.g.Ledger.RecordDurable(r); err != nil {
			t.Fatal(err)
		}
	}

	if got := rowCause(cooldownRow); got != "cooldown" {
		t.Fatalf("cooldown rowCause = %q, want cooldown", got)
	}

	// Admin's personal daily rollup must exclude provider probes (0 personal calls).
	var aliceDaily struct {
		ByCapability []capTotal `json:"by_capability"`
	}
	if w := limitsResponse(e, http.MethodGet, "/portal/api/usage/daily", "alice", "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &aliceDaily) != nil {
		t.Fatalf("alice daily: %d %s", w.Code, w.Body)
	}
	if len(aliceDaily.ByCapability) != 0 {
		t.Fatalf("probe leaked into admin personal monthly spend: %+v", aliceDaily.ByCapability)
	}

	// Bob's daily rollup and spend limits must report 0 pending and 0 unpriced for 0-token 429 + cooldown skip + key cap denial.
	var bobDaily struct {
		ByCapability []capTotal `json:"by_capability"`
	}
	if w := limitsResponse(e, http.MethodGet, "/portal/api/usage/daily", "bob", "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &bobDaily) != nil {
		t.Fatalf("bob daily: %d %s", w.Code, w.Body)
	}
	if len(bobDaily.ByCapability) != 1 || bobDaily.ByCapability[0].PendingCostRows != 0 || bobDaily.ByCapability[0].UnpricedRows != 0 {
		t.Fatalf("bob daily kept pending/unpriced noise: %+v", bobDaily.ByCapability)
	}
	lim := readLimitsMember(t, e, "kb", "").Limits[0]
	if lim.Unpriced != 0 {
		t.Fatalf("bob portal limits counted 0-token failures as unpriced: %+v", lim)
	}

	// Status events must mark both cooldown skip and 0-token 429 as unbilled without pending flags.
	var events requestEvents
	if w := limitsResponse(e, http.MethodGet, "/admin/api/stats/events", "alice", "", ""); w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &events) != nil {
		t.Fatalf("events: %d %s", w.Code, w.Body)
	}
	byID := map[string]requestEvent{}
	for _, ev := range events.Events {
		byID[ev.RequestID] = ev
	}
	if ev := byID["cool-skip"]; ev.Cause != "cooldown" || !ev.Unbilled || ev.Pending {
		t.Fatalf("cool-skip event: %+v", ev)
	}
	if ev := byID["rate-429"]; !ev.Unbilled || ev.Pending {
		t.Fatalf("rate-429 event: %+v", ev)
	}
	if ev := byID["key-cap"]; ev.Cause != "key_limit" || ev.Kind != "quota" || !ev.Unbilled {
		t.Fatalf("key-cap event: %+v", ev)
	}
}
