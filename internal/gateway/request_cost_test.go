package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

// costRows has a request for every verdict, named after it.
func costRows(at time.Time) []meter.Row {
	cents := int64(20_000)
	counted := []meter.Dim{{Dim: "input_tokens", Quantity: 3, PriceStatus: "unknown"}, {Dim: "output_tokens", Quantity: 1, PriceStatus: "unknown"}}
	priced := []meter.Dim{{Dim: "input_tokens", Quantity: 3, Currency: "USD", Cost: 0.01, PriceStatus: "known"}, {Dim: "output_tokens", Quantity: 1, Currency: "USD", Cost: 0.01, PriceStatus: "known"}}
	call := func(a meter.Attempt) []meter.Attempt {
		a.ID, a.ConnectionID, a.AccountName = "a", "west", "West contract"
		return []meter.Attempt{a}
	}
	rows := []meter.Row{
		{RequestID: "known-1", Status: "ok", Microdollars: &cents, Currency: "USD", PriceSource: "rate_card", Dims: priced, Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: priced})},
		{RequestID: "unpriced-1", Status: "ok", RequestedModel: "team/coding", Dims: counted, Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200, Dims: counted})},
		{RequestID: "unpriced-2", Status: "ok", Capability: "mcp:docs", Dims: []meter.Dim{{Dim: "call", Quantity: 1, PriceStatus: "unknown"}}},
		{RequestID: "no_usage-1", Status: "ok", Attempts: call(meter.Attempt{Status: "ok", HTTPStatus: 200})},
		{RequestID: "ended-1", Status: "unknown", Error: model.ErrAcceptanceUnknown.Error(), Attempts: call(meter.Attempt{Status: "unknown", FailureStage: model.StageNoReply})},
		{RequestID: "ended-2", Status: "aborted", Error: "context canceled", Attempts: call(meter.Attempt{Status: "error", FailureStage: model.StageReading, HTTPStatus: 200, EndedBy: meter.EndedByClient})},
		{RequestID: "running-1", Status: "pending"},
		{RequestID: "not_billed-1", Status: "denied", Error: "quota exceeded"},
		{RequestID: "not_billed-2", Status: "error", Error: errModelFailure.Error(), Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 429})},
		{RequestID: "not_billed-3", Status: "aborted", Error: "context canceled", Attempts: call(meter.Attempt{Status: "error", FailureStage: model.StageConnect})},
		{RequestID: "not_billed-5", Capability: "mcp:docs", Status: "error", Error: "forbidden"},
		{RequestID: "not_billed-4", Capability: meter.ProbeCapability + "d", RequestedModel: "echo", Status: "error", Attempts: call(meter.Attempt{Status: "error", HTTPStatus: 401, Test: true})},
	}
	for i := range rows {
		rows[i].Time, rows[i].User = at.Add(time.Duration(i)*time.Second), "bob"
		if rows[i].Capability == "" {
			rows[i].Capability = "model:managed/echo"
		}
		// As the ledger stores what has no amount.
		rows[i].CostPending = rows[i].Microdollars == nil
	}
	return rows
}

func TestRequestsByCost(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		rows := costRows(at)
		recordRequests(t, e, rows...)
		with := func(prefixes ...string) []string {
			ids := []string{}
			for _, r := range slices.Backward(rows) {
				if slices.ContainsFunc(prefixes, func(p string) bool { return strings.HasPrefix(r.RequestID, p+"-") }) {
					ids = append(ids, r.RequestID)
				}
			}
			return ids
		}
		for query, want := range map[string][]string{
			"cost=known":                    with("known"),
			"cost=not_billed":               with("not_billed"),
			"cost=unknown":                  with(unknownCosts...),
			"cost=uncounted":                with("unpriced", "no_usage", "ended"),
			"cost=unpriced":                 with("unpriced"),
			"cost=no_usage":                 with("no_usage"),
			"cost=ended":                    with("ended"),
			"cost=running":                  with("running"),
			"cost=unknown&status=ok":        with("unpriced", "no_usage"),
			"cost=unknown&account=west":     {"ended-2", "ended-1", "no_usage-1", "unpriced-1"},
			"cost=unknown&user=carol":       {},
			"cost=unknown&model=echo":       with("no_usage", "ended", "running"),
			"cost=unknown&from=2026-12-02":  {},
			"cost=not_billed&status=denied": {"not_billed-1"},
		} {
			query += "&origin=all" // one of the rows is a test
			got := listRequests(t, e, query)
			if ids := requestIDs(got.Rows); !slices.Equal(ids, want) || got.Matched != len(want) || got.Summary.Calls != len(want) {
				t.Errorf("%s = %v, matched %d, want %v", query, ids, got.Matched, want)
			}
			for _, r := range got.Rows {
				if !strings.HasPrefix(r.RequestID, r.CostStatus+"-") {
					t.Errorf("%s: %s has cost_status %q", query, r.RequestID, r.CostStatus)
				}
			}
			_, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if err != nil || len(lines) == 0 {
				t.Fatalf("CSV %s: %v %s", query, err, raw)
			}
			id, status := slices.Index(lines[0], "request_id"), slices.Index(lines[0], "cost_status")
			exported := []string{}
			for _, line := range lines[1:] {
				exported = append(exported, line[id])
				if !strings.HasPrefix(line[id], line[status]+"-") {
					t.Errorf("CSV %s: %s has cost_status %q", query, line[id], line[status])
				}
			}
			if !slices.Equal(exported, want) {
				t.Errorf("CSV %s = %v, want %v", query, exported, want)
			}
		}

		if code, _, raw := e.do("GET", "/admin/api/audit?cost=free", "ka", nil); code != http.StatusBadRequest || !strings.Contains(raw, `"param": "cost"`) {
			t.Errorf("cost=free: %d %s", code, raw)
		}
		if got := listRequests(t, e, ""); got.CostReasons == nil || len(got.CostReasons) != 0 {
			t.Errorf("reasons without a cost filter: %+v", got.CostReasons)
		}
	})
}

// The reasons add up to the count, and one selected reason does not hide the others.
func TestUnknownCostReasons(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		recordRequests(t, e, costRows(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC))...)
		all := listRequests(t, e, "cost=unknown")
		counts, sum := map[string]int{}, 0
		for _, r := range all.CostReasons {
			counts[r.Reason] = r.Requests
			sum += r.Requests
			items := 0
			for _, item := range r.Items {
				items += item.Requests
			}
			if items != r.Requests || r.Held == nil || *r.Held != 0 {
				t.Errorf("%s: %+v", r.Reason, r)
			}
		}
		if want := map[string]int{costUnpriced: 2, costNoUsage: 1, costEnded: 2, costRunning: 1}; !maps.Equal(counts, want) || sum != all.Matched {
			t.Errorf("reasons = %v, sum %d, matched %d", counts, sum, all.Matched)
		}
		// The price belongs to the model that answered, not to the fixed name.
		if items := all.CostReasons[0].Items; !slices.Equal(items, []costGroup{{Type: "model", Model: "echo", Requests: 1}, {Type: "mcp", Model: "mcp:docs", Requests: 1}}) {
			t.Errorf("without a price: %+v", items)
		}
		if items := all.CostReasons[1].Items; !slices.Equal(items, []costGroup{{Type: "model", Model: "echo", Account: "West contract", Requests: 1}}) {
			t.Errorf("without usage: %+v", items)
		}
		one := listRequests(t, e, "cost=ended")
		if a, b := fmt.Sprint(jsonText(t, one.CostReasons)), fmt.Sprint(jsonText(t, all.CostReasons)); a != b || one.Matched != 2 {
			t.Errorf("one reason: matched %d\n%s\n%s", one.Matched, a, b)
		}
		if got := listRequests(t, e, "cost=known"); len(got.CostReasons) != 0 {
			t.Errorf("reasons of known costs: %+v", got.CostReasons)
		}
		// The CSV has no place for them and does not collect them.
		f, err := parseAudit(httptest.NewRequest("GET", "/admin/api/audit.csv?cost=unknown", nil), 50)
		if err != nil {
			t.Fatal(err)
		}
		if page, err := e.g.audit(t.Context(), f); err != nil || page.matched != all.Matched || len(page.costReasons) != 0 {
			t.Errorf("CSV: %v, matched %d, reasons %+v", err, page.matched, page.costReasons)
		}
	})
}

// The reasons are about the requests that are listed: they add up to the list for
// every origin, and Show adds exactly the tests that the default leaves out.
func TestUnknownCostReasonsFollowTheOrigin(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		at := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		for i, origin := range []string{"", meter.OriginClient, meter.OriginTrial, meter.OriginTest} {
			rows := costRows(at.Add(time.Duration(i) * time.Minute))
			for j := range rows {
				rows[j].RequestID, rows[j].Origin = fmt.Sprint(rows[j].RequestID, "-", i), origin
				if origin == meter.OriginTest {
					rows[j].Capability = meter.ProbeCapability + "dep-7f3a"
				}
			}
			recordRequests(t, e, rows...)
		}
		type page struct {
			listedRequests
			HiddenTests   int `json:"hidden_tests"`
			UnknownOrigin int `json:"unknown_origin"`
		}
		read := func(query string) (got page, sum int) {
			t.Helper()
			code, _, raw := e.do("GET", "/admin/api/audit?"+query, "ka", nil)
			if err := json.Unmarshal([]byte(raw), &got); code != http.StatusOK || err != nil {
				t.Fatalf("%s: %d %v %s", query, code, err, raw)
			}
			for _, r := range got.CostReasons {
				sum += r.Requests
			}
			// An old test has no model, and the ID of its route is no name for one.
			if strings.Contains(jsonText(t, got.CostReasons), "dep-7f3a") {
				t.Errorf("%s names a route: %s", query, jsonText(t, got.CostReasons))
			}
			return got, sum
		}
		for query, want := range map[string]struct{ matched, hidden, unknown int }{
			"":                            {18, 6, 0},
			"&origin=all":                 {24, 0, 0},
			"&origin=client":              {6, 0, 6},
			"&origin=trial":               {6, 0, 6},
			"&origin=test":                {6, 0, 0},
			"&user=carol":                 {0, 0, 0},
			"&from=2026-12-02":            {0, 0, 0},
			"&until=2026-12-01T08:03:00Z": {18, 0, 0}, // this bar of the chart ends before the tests
		} {
			all, sum := read("cost=unknown" + query)
			if all.Matched != want.matched || sum != want.matched || all.HiddenTests != want.hidden || all.UnknownOrigin != want.unknown {
				t.Errorf("%q: matched %d, reasons %d, %d tests hidden, %d without origin, want %+v", query, all.Matched, sum, all.HiddenTests, all.UnknownOrigin, want)
			}
			// One reason keeps the others beside it, and has a third of the requests.
			if one, beside := read("cost=ended" + query); beside != sum || one.Matched*3 != want.matched || one.HiddenTests*3 != want.hidden {
				t.Errorf("%q, one reason: matched %d, reasons %d, %d tests hidden", query, one.Matched, beside, one.HiddenTests)
			}
		}
	})
}

// A tool that the member may not use is refused here, whatever the text says.
func TestRefusedMCPToolIsNotBilled(t *testing.T) {
	e := setup(t)
	if code, _, raw := e.do("PUT", "/portal/api/vault/mcp-demo-docs", "kb", map[string]string{"token": "bob-token"}); code != http.StatusOK {
		t.Fatalf("connect: %d %s", code, raw)
	}
	res := e.mcpCall("kb", "tools/call", map[string]any{"name": "mcp-demo-docs__create-doc", "arguments": map[string]any{"title": "x"}})
	if res["isError"] != true {
		t.Fatalf("bob must not write: %v", res)
	}
	got := listRequests(t, e, "capability=mcp:&status=failure")
	if len(got.Rows) != 1 || got.Rows[0].Status != "error" || got.Rows[0].Cause != causeAccess || got.Rows[0].CostStatus != costNotBilled {
		t.Fatalf("refused tool: %+v", got.Rows)
	}
	if got := listRequests(t, e, "cost=unknown"); got.Matched != 0 {
		t.Errorf("unknown costs: %+v", got.Rows)
	}
	// One that ran and failed may cost something.
	recordRequests(t, e, meter.Row{RequestID: "ran", Time: time.Now().UTC(), User: "bob", Capability: "mcp:mcp-demo-docs", Status: "error",
		Error: "forbidden", Dims: []meter.Dim{{Dim: "call", Quantity: 1}}, CostPending: true})
	if got := listRequests(t, e, "cost=unknown"); !slices.Equal(requestIDs(got.Rows), []string{"ran"}) {
		t.Errorf("failed tool: %+v", got.Rows)
	}
}

func jsonText(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestUnknownCostReasonsSayWhatIsHeldAndCanBePriced(t *testing.T) {
	e := limitsFixture(t)
	pricedPoolDeployment(t, e, "a", 20, poolReply(chatAPI))
	at := time.Now().UTC().Add(-time.Minute)
	rows := costRows(at)
	for i := range rows {
		rows[i].Capability = strings.Replace(rows[i].Capability, "managed/echo", "managed/pool", 1)
	}
	recordRequests(t, e, rows...)
	db := e.g.Access.SQLiteStore().DB()
	for id, until := range map[string]time.Time{"ended-1": at.Add(time.Hour), "ended-2": at} { // the second one is over
		if _, err := db.Exec(`INSERT INTO quota_reservations(request_id,user_id,currency,amount,created_at,expires_at) VALUES(?,?,?,?,?,?)`,
			id, "bob", "USD", 5, hold.Timestamp(at), hold.Timestamp(until)); err != nil {
			t.Fatal(err)
		}
	}
	read := func() map[string]costReason {
		var got listedRequests
		w := limitsResponse(e, "GET", "/admin/api/audit?cost=unknown", "alice", "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		out := map[string]costReason{}
		for _, r := range got.CostReasons {
			out[r.Reason] = r
		}
		return out
	}
	got := read()
	if ended := got[costEnded]; ended.Held == nil || *ended.Held != 1 || ended.Requests != 2 {
		t.Errorf("ended: %+v", ended)
	}
	for _, item := range got[costUnpriced].Items {
		if item.CanSetPrice != (item.Model == "pool") {
			t.Errorf("unpriced: %+v", item)
		}
	}
	// Holds that cannot be read are unknown, not zero.
	if _, err := db.Exec("DROP TABLE quota_reservations"); err != nil {
		t.Fatal(err)
	}
	if ended := read()[costEnded]; ended.Held != nil || ended.Requests != 2 {
		t.Errorf("unreadable holds: %+v", ended)
	}
}

// Every number of the overview opens a list with that many requests. The
// queries are those of the links in web/src/pages/overview.
func TestOverviewNumbersMatchTheirLists(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		now := time.Now().UTC().Truncate(time.Second)
		statuses := []string{"ok", "succeeded", "error", "failed", "aborted", "unknown", "denied", "pending"}
		capabilities := []string{"model:managed/echo", "tool:web-search", meter.ProbeCapability + "d", "mcp:docs", "skill:notes"}
		var rows []meter.Row
		for i := range 600 { // more than one answer lists
			row := meter.Row{Time: now.Add(-time.Duration(i) * time.Second), RequestID: fmt.Sprint("r", i), User: "bob", CostPending: true,
				Status: statuses[i%len(statuses)], Capability: capabilities[i%len(capabilities)]}
			if i%3 == 0 {
				row.Attempts = []meter.Attempt{{ID: "a", ConnectionID: "west", Status: "error", HTTPStatus: 429}}
			}
			rows = append(rows, row)
		}
		// Outside the period, on both sides of its first midnight.
		from := now.AddDate(0, 0, -1).Truncate(24 * time.Hour)
		for i, at := range []time.Time{from.Add(-time.Second), from} {
			rows = append(rows, meter.Row{Time: at, RequestID: fmt.Sprint("edge", i), User: "bob", Capability: "model:managed/echo", Status: "unknown", CostPending: true})
		}
		recordRequests(t, e, append(rows, costRows(from.Add(time.Hour))...)...)

		day := url.Values{"from": {from.Format(time.DateOnly)}, "to": {now.Format(time.DateOnly)}}.Encode()
		var overview struct {
			Calls   int `json:"calls"`
			Errors  int `json:"errors"`
			Unknown int `json:"pending_cost_rows"`
		}
		read := func(path string, into any) {
			t.Helper()
			code, _, raw := e.do("GET", path, "ka", nil)
			if err := json.Unmarshal([]byte(raw), into); code != http.StatusOK || err != nil {
				t.Fatalf("GET %s = %d %v %s", path, code, err, raw)
			}
		}
		read("/admin/api/overview?"+day, &overview)
		for query, want := range map[string]int{"&origin=all": overview.Calls, "&origin=all&status=failure": overview.Errors, "&cost=unknown": overview.Unknown} {
			got := listRequests(t, e, "limit=50&"+day+query)
			if got.Matched != want || got.Summary.Calls != want || want == 0 {
				t.Errorf("%q lists %d, the overview says %d", query, got.Matched, want)
			}
			reasons := 0
			for _, r := range got.CostReasons {
				reasons += r.Requests
			}
			if strings.Contains(query, "cost") && reasons != want {
				t.Errorf("the reasons add up to %d, not %d", reasons, want)
			}
		}
		if overview.Calls <= 500 {
			t.Errorf("%d requests, want more than one answer lists", overview.Calls)
		}
	})
}

// The live figures open the requests of the same hour.
func TestLiveNumbersMatchTheirLists(t *testing.T) {
	e := limitsFixture(t)
	at := time.Now().UTC().Add(-30 * time.Minute)
	var rows []meter.Row
	for i, status := range []string{"ok", "error", "unknown", "aborted", "denied"} {
		rows = append(rows, meter.Row{Time: at, RequestID: status, User: "bob", Capability: "model:managed/echo", Status: status},
			meter.Row{Time: at, RequestID: "test-" + status, User: "alice", Capability: meter.ProbeCapability + "d", Status: status},
			meter.Row{Time: at.Add(-time.Hour), RequestID: fmt.Sprint("old", i), User: "bob", Capability: "model:managed/echo", Status: status})
	}
	recordRequests(t, e, rows...)
	var live struct {
		From     string        `json:"from"`
		To       string        `json:"to"`
		Requests []statsBucket `json:"requests"`
	}
	getStats(t, e, "upstreams?window=1h&bucket=1m", "alice", "", 200, &live)
	requests, failed := 0, 0
	for _, b := range live.Requests {
		requests, failed = requests+b.Requests, failed+b.Errors
	}
	for query, want := range map[string]int{"": requests, "status=failure&": failed} {
		var got listedRequests
		w := limitsResponse(e, "GET", "/admin/api/audit?"+query+url.Values{"from": {live.From}, "to": {live.To}, "origin": {"all"}}.Encode(), "alice", "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Matched != want || want == 0 {
			t.Errorf("%q lists %d, the live strip says %d (%v)", query, got.Matched, want, err)
		}
	}
}

// Members reads the same verdict as the overview.
func TestMembersCountUnknownCostsLikeTheOverview(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	recordRequests(t, e, costRows(now)...)
	var got struct {
		People []struct {
			User    string `json:"user"`
			Unknown int    `json:"pending_cost_rows"`
			Shown   int    `json:"unpriced_requests"` // beside the amount on the page
		} `json:"people"`
	}
	w := limitsRequest(t, e, "GET", "/admin/api/people", "alice", "", "", 200)
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, p := range got.People {
		if want := map[string]int{"bob": 6}[p.User]; p.Unknown != want || p.Shown != want {
			t.Errorf("%s has %d requests with unknown cost and shows %d, want %d", p.User, p.Unknown, p.Shown, want)
		}
	}
}

// The overview should still point at the same member request after an
// administrator tests ten unpriced routes, even when both use the same model.
func TestUnpricedProbesStayOutOfMemberCostCount(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		at := time.Now().UTC().Add(-time.Hour).Truncate(time.Hour)
		day := "from=" + at.Format(time.DateOnly) + "&to=" + at.Format(time.DateOnly)
		overview := func(wantTests float64) {
			t.Helper()
			var got struct {
				Unknown int                `json:"pending_cost_rows"`
				Tests   map[string]float64 `json:"test_cost"`
			}
			code, _, raw := e.do("GET", "/admin/api/overview?"+day, "ka", nil)
			if err := json.Unmarshal([]byte(raw), &got); err != nil || code != http.StatusOK {
				t.Fatalf("overview: HTTP %d, %v", code, err)
			}
			if got.Unknown != 1 || got.Tests["USD"] != wantTests {
				t.Errorf("overview: %d unknown and %v test cost, want 1 unknown and USD %v", got.Unknown, got.Tests, wantTests)
			}
		}
		rows := costRows(at)
		priced, member := rows[0], rows[1]
		member.Origin = meter.OriginClient
		member.Attempts[0].DeploymentID = "east-0"
		recordRequests(t, e, member)
		overview(0)

		var probes []string
		for i := range 10 {
			probe := member
			probe.Time = at.Add(time.Duration(i+2) * time.Second)
			probe.RequestID, probe.User = fmt.Sprint("probe-", i), "alice"
			probe.Origin, probe.Tested = meter.OriginTest, "route"
			deployment := fmt.Sprint("east-", i)
			probe.Capability = meter.ProbeCapability + deployment
			probe.Attempts = slices.Clone(member.Attempts)
			probe.Attempts[0].DeploymentID, probe.Attempts[0].Test = deployment, true
			recordRequests(t, e, probe)
			probes = append(probes, probe.RequestID)
		}
		slices.Reverse(probes)
		overview(0)
		priced.Capability, priced.Origin, priced.User = meter.ProbeCapability+"paid", meter.OriginTest, "alice"
		priced.Attempts[0].Test = true
		recordRequests(t, e, priced)
		overview(0.02)

		for filter, want := range map[string][]string{
			"cost=unknown":             {member.RequestID},
			"cost=unknown&origin=all":  append(slices.Clone(probes), member.RequestID),
			"cost=unknown&origin=test": probes,
			"cost=known&origin=test":   {priced.RequestID},
		} {
			query := day + "&" + filter
			page := listRequests(t, e, query)
			bars := 0
			for _, b := range page.Summary.Buckets {
				bars += b.Calls
			}
			if ids := requestIDs(page.Rows); !slices.Equal(ids, want) || page.Matched != len(want) || page.Summary.Calls != len(want) || bars != len(want) {
				t.Errorf("%s lists %v, matched %d, summary %d, chart %d, want %v", filter, ids, page.Matched, page.Summary.Calls, bars, want)
			}
			code, _, raw := e.do("GET", "/admin/api/audit.csv?"+query, "ka", nil)
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if err != nil || code != http.StatusOK || len(lines) == 0 {
				t.Fatalf("%s CSV: HTTP %d, %v", filter, code, err)
			}
			id := slices.Index(lines[0], "request_id")
			if id < 0 {
				t.Fatal("missing request_id column")
			}
			var exported []string
			for _, line := range lines[1:] {
				exported = append(exported, line[id])
			}
			if !slices.Equal(exported, want) {
				t.Errorf("%s exports %v, want %v", filter, exported, want)
			}
		}
	})
}
