package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestMemberUsageServerFilterSortAndIsolation(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC().Truncate(time.Hour)
	micros := func(v int64) *int64 { return &v }

	aliceKey := createMemberKey(t, e, "alice", `{"name":"alice-shared"}`)
	bobKey1 := createMemberKey(t, e, "bob", `{"name":"laptop"}`)
	bobKey2 := createMemberKey(t, e, "bob", `{"name":"laptop-2"}`)

	// Seed 650 records for bob across 7 days (140 failed, 510 ok).
	// Put the MOST EXPENSIVE ($9.50) and SLOWEST (99_000 ms) request at the very oldest slot
	// (index 649), far outside the newest 500 rows.
	const totalBob = 650
	const failedBob = 140
	var oldestExpensiveID, oldestSlowID string
	for i := range totalBob {
		at := now.Add(-time.Duration(i*5) * time.Minute)
		status := "ok"
		if i < failedBob {
			status = "error"
		}
		keyID := bobKey1
		model := "mock/echo"
		client := "codex"
		latency := int64(100 + (i % 50))
		cost := int64(1_000) // $0.001
		reqID := fmt.Sprintf("bob-req-%04d", i)
		if i%3 == 0 {
			keyID = bobKey2
			model = "mock/fast"
			client = "claude-code"
		}
		if i == totalBob-1 {
			cost = 9_500_000 // $9.50
			status = "ok"
			oldestExpensiveID = reqID
		}
		if i == totalBob-2 {
			latency = 99_000
			status = "ok"
			oldestSlowID = reqID
		}
		row := meter.Row{
			Time:           at,
			RequestID:      reqID,
			User:           "bob",
			Key:            "laptop",
			KeyID:          keyID,
			Client:         client,
			Capability:     "model:" + model,
			RequestedModel: model,
			Status:         status,
			LatencyMS:      latency,
			Microdollars:   micros(cost),
			Currency:       "USD",
			PriceSource:    "rate_card",
			Dims:           []meter.Dim{{Dim: "input_tokens", Quantity: 100, Currency: "USD", Cost: float64(cost) / 1e6}},
		}
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}

	// Seed an ultra-expensive request for alice with a distinct model and client.
	aliceReqID := "alice-secret-req-9999"
	if err := e.g.Ledger.Record(meter.Row{
		Time:           now.Add(-time.Minute),
		RequestID:      aliceReqID,
		User:           "alice",
		Key:            "alice-shared",
		KeyID:          aliceKey,
		Client:         "alice-private-cli",
		Capability:     "model:mock/alice-only",
		RequestedModel: "mock/alice-only",
		Status:         "error",
		LatencyMS:      500_000,
		Microdollars:   micros(99_000_000),
		Currency:       "USD",
		PriceSource:    "rate_card",
		Dims:           []meter.Dim{{Dim: "input_tokens", Quantity: 1000, Currency: "USD", Cost: 99}},
	}); err != nil {
		t.Fatal(err)
	}

	type resp struct {
		Recent        []memberUsageRow    `json:"recent"`
		Matched       int                 `json:"matched"`
		Summary       memberUsageSummary  `json:"summary"`
		Buckets       []memberUsageBucket `json:"buckets"`
		Choices       memberUsageChoices  `json:"choices"`
		MostExpensive *memberUsageRow     `json:"most_expensive"`
	}
	get := func(user, query string) resp {
		t.Helper()
		w := limitsResponse(e, http.MethodGet, "/portal/api/usage?"+query, user, "", "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: HTTP %d %s", user, query, w.Code, w.Body.String())
		}
		var out resp
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal %s: %v", w.Body.String(), err)
		}
		return out
	}

	from := now.Add(-7 * 24 * time.Hour).Format(time.RFC3339)
	to := now.Add(time.Hour).Format(time.RFC3339)

	// 1. Unfiltered query covers all 650 rows, with exact failed count = 140 and most_expensive outside newest 500.
	all := get("bob", fmt.Sprintf("from=%s&to=%s&limit=50&offset=0", from, to))
	if all.Matched != totalBob || all.Summary.Calls != totalBob || all.Summary.Unsuccessful != failedBob {
		t.Fatalf("unfiltered mismatch: matched=%d summary=%+v", all.Matched, all.Summary)
	}
	if len(all.Recent) != 50 {
		t.Fatalf("expected 50 rows on page 1, got %d", len(all.Recent))
	}
	if all.MostExpensive == nil || all.MostExpensive.RequestID != oldestExpensiveID {
		t.Fatalf("expected most_expensive=%s, got %+v", oldestExpensiveID, all.MostExpensive)
	}
	bucketCalls := 0
	for _, b := range all.Buckets {
		bucketCalls += b.Calls
	}
	if bucketCalls != totalBob {
		t.Fatalf("bucket sum=%d != matched=%d", bucketCalls, totalBob)
	}

	// 2. Filtering by failed=1 returns ALL 140 failed rows (not truncated at 500 window).
	failed := get("bob", fmt.Sprintf("from=%s&to=%s&failed=1&limit=50", from, to))
	if failed.Matched != failedBob || failed.Summary.Calls != failedBob || failed.Summary.Unsuccessful != failedBob {
		t.Fatalf("failed filter mismatch: matched=%d summary=%+v", failed.Matched, failed.Summary)
	}
	// Choices still include both models and clients from the period.
	if len(failed.Choices.Models) < 2 || len(failed.Choices.Clients) < 2 || len(failed.Choices.Keys) < 2 {
		t.Fatalf("expected full choices before secondary filters, got %+v", failed.Choices)
	}

	// 3. Sorting by cost desc across ALL 650 rows puts oldestExpensiveID first on page 1.
	byCost := get("bob", fmt.Sprintf("from=%s&to=%s&sort=cost&dir=desc&limit=50", from, to))
	if len(byCost.Recent) == 0 || byCost.Recent[0].RequestID != oldestExpensiveID {
		t.Fatalf("sort=cost desc first=%v, want %s", byCost.Recent[0].RequestID, oldestExpensiveID)
	}

	// 4. Sorting by duration desc across ALL 650 rows puts oldestSlowID first on page 1.
	byDuration := get("bob", fmt.Sprintf("from=%s&to=%s&sort=duration&dir=desc&limit=50", from, to))
	if len(byDuration.Recent) == 0 || byDuration.Recent[0].RequestID != oldestSlowID {
		t.Fatalf("sort=duration desc first=%v, want %s", byDuration.Recent[0].RequestID, oldestSlowID)
	}

	// 5. Key disambiguation: filtering by bobKey2 returns only bobKey2 rows.
	byKey := get("bob", fmt.Sprintf("from=%s&to=%s&key=%s&limit=50", from, to, bobKey2))
	if byKey.Matched == 0 || byKey.Matched == totalBob {
		t.Fatalf("expected subset for bobKey2, got matched=%d", byKey.Matched)
	}
	for _, r := range byKey.Recent {
		if r.KeyID != bobKey2 {
			t.Fatalf("key filter leaked wrong key: %+v", r)
		}
	}

	// 6. Strict tenant isolation across every parameter.
	for _, attack := range []string{
		"user=alice&from=" + from + "&to=" + to,
		"key=" + aliceKey + "&from=" + from + "&to=" + to,
		"q=" + aliceReqID + "&from=" + from + "&to=" + to,
		"model=mock/alice-only&from=" + from + "&to=" + to,
		"client=alice-private-cli&from=" + from + "&to=" + to,
	} {
		res := get("bob", attack)
		for _, r := range res.Recent {
			if r.User != "bob" || r.RequestID == aliceReqID {
				t.Fatalf("tenant isolation breach on %s: %+v", attack, r)
			}
		}
		if res.MostExpensive != nil && res.MostExpensive.RequestID == aliceReqID {
			t.Fatalf("most_expensive tenant breach on %s", attack)
		}
		for _, c := range res.Choices.Clients {
			if c == "alice-private-cli" {
				t.Fatalf("choices leaked alice client on %s", attack)
			}
		}
	}

	// 7. Validation errors return 400.
	for _, bad := range []string{"status=bogus", "sort=bogus", "dir=sideways", "from=not-a-date"} {
		w := limitsResponse(e, http.MethodGet, "/portal/api/usage?"+bad, "bob", "", "")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for %s, got %d %s", bad, w.Code, w.Body.String())
		}
	}
}

func TestMemberUsageExactRecord(t *testing.T) {
	e := limitsFixture(t)
	ev := access.AuditEvent{Actor: "alice", AuthMethod: "oidc"}
	svc, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{
		Name: "CI", Owner: "alice", Groups: []string{"eng"}, Revision: new(uint64),
	}, ev)
	if err != nil {
		t.Fatal(err)
	}
	_, _, key, err := e.g.Access.IssueServiceKey(t.Context(), svc.ID, access.ServiceAccountChange{Name: "runner", Revision: &svc.Revision}, ev)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []meter.Row{
		{RequestID: "a+b/c", User: "bob", Capability: "model:shared"},
		{RequestID: "a+b/c2", User: "bob", Capability: "model:prefix"},
		{RequestID: "probe", User: "bob", Capability: meter.ProbeCapability + "hidden"},
		{RequestID: "foreign", User: "alice", Capability: "model:hidden"},
		{RequestID: "ci-run", User: svc.ID, Capability: "model:hidden"},
	} {
		r.Time, r.Status = time.Now().UTC(), "ok"
		if err := e.g.Ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}

	const path = "/portal/api/usage?request_id="
	const id = "a%2Bb%2Fc"
	check := func(query string, want int) {
		t.Helper()
		w := limitsRequest(t, e, "GET", path+query, "bob", "", "", 200)
		var page struct {
			Recent  []memberUsageRow
			Matched int
			Summary memberUsageSummary
			Choices memberUsageChoices
			Most    *memberUsageRow `json:"most_expensive"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Matched != want || len(page.Recent) != want || page.Summary.Calls != want ||
			(want == 1 && page.Recent[0].RequestID != "a+b/c") ||
			(want == 0 && (len(page.Choices.Models) != 0 || page.Most != nil)) ||
			strings.Contains(w.Body.String(), "hidden") || strings.Contains(w.Body.String(), "prefix") {
			t.Fatalf("wrong scope for %s: %s", query, w.Body)
		}
	}
	check(id, 1)
	for _, query := range []string{"a%2Bb", "A%2Bb%2Fc", "foreign&user=alice", "probe", "ci-run", "missing", id + "&to=2020-01-01"} {
		check(query, 0)
	}
	for _, query := range []string{"", "%20", id + "&request_id=foreign"} {
		limitsRequest(t, e, "GET", path+query, "bob", "", "", 400)
	}
	// A secondary filter or page still applies to an exact selection.
	for _, q := range []string{"&offset=1", "&failed=1", "&model=other"} {
		w := limitsRequest(t, e, "GET", path+id+q, "bob", "", "", 200)
		var page struct {
			Recent  []memberUsageRow
			Matched int
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Recent) != 0 || (page.Matched == 1) != (q == "&offset=1") {
			t.Fatalf("ignored %s: %s", q, w.Body)
		}
	}
	e.g.Cfg.Profile = "selfhost"
	limitsRequest(t, e, "GET", path+id, "", key, "", 403)
	limitsRequest(t, e, "GET", path+id, "bob", key, "", 403)
}
