package gateway

import (
	"encoding/csv"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func estimateRows() []meter.Row {
	rows, _ := wordRows(time.Now().UTC().Truncate(time.Minute))
	marked := rows[1] // canceled after a provider answered
	marked.Microdollars, marked.Currency, marked.PriceSource = obsInt64Ptr(7_000), "EUR", "rate_card"
	marked.CostEstimated, marked.CostPending = true, false
	marked.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 2, Cost: 0.004, Currency: "EUR", PriceStatus: "known"}, {Dim: "output_tokens", Quantity: 1, Cost: 0.003, Currency: "EUR", PriceStatus: "known"}}
	marked.Attempts[0].Dims = marked.Dims
	return []meter.Row{rows[0], marked, rows[2], rows[6]}
}

type estimateRecord struct {
	ID        string `json:"request_id"`
	Estimated bool   `json:"cost_estimated"`
	Charge    string
	State     string
	Verdict   string `json:"cost_status"`
	Cost      *int64 `json:"cost_micros"`
}

type estimateCount struct {
	User      string
	Estimated int              `json:"estimated_requests"`
	Pending   int              `json:"pending_cost_rows"`
	Amounts   map[string]int64 `json:"cost_microdollars"`
}

func checkEstimateIDs(t *testing.T, path string, rows []estimateRecord, ids ...string) {
	t.Helper()
	var got []string
	for _, r := range rows {
		got = append(got, r.ID)
		if r.Estimated != (r.ID == "canceled") || r.Estimated && (r.Charge != "" || (path == "requests" || strings.Contains(path, "audit")) && r.Verdict != "estimated") {
			t.Errorf("%s: wrong cost label for %+v", path, r)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, ids) {
		t.Errorf("%s: got %v, want %v", path, got, ids)
	}
}

func TestEstimatedCostAcrossPages(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		statsSession(t, e)
		recordRequests(t, e, estimateRows()...)
		all := []string{"canceled", "known", "limit", "lost"}
		read := func(path, user string, dst any) {
			t.Helper()
			w := limitsResponse(e, "GET", path, user, "", "")
			if w.Code != 200 {
				t.Errorf("%s: HTTP %d", path, w.Code)
				return
			}
			if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
				t.Fatal(err)
			}
		}
		for _, test := range []struct{ path, user string }{
			{"/admin/api/audit", "alice"}, {"/portal/api/usage?limit=10", "bob"},
			{"/admin/api/sessions/" + taskHash, "alice"}, {"/portal/api/sessions/" + taskHash, "bob"},
		} {
			var page struct {
				Rows, Recent, Steps []estimateRecord
				Summary, Session    estimateCount
			}
			read(test.path, test.user, &page)
			checkEstimateIDs(t, test.path, slices.Concat(page.Rows, page.Recent, page.Steps), all...)
			if page.Summary.Estimated+page.Session.Estimated != 1 {
				t.Errorf("%s: wrong estimate count: %+v %+v", test.path, page.Summary, page.Session)
			}
			if len(page.Steps) > 0 && (page.Session.Pending != 1 || !maps.Equal(page.Session.Amounts, map[string]int64{"USD": 20000, "EUR": 7000})) {
				t.Errorf("%s: wrong task totals: %+v", test.path, page.Session)
			}
		}
		for path, user := range map[string]string{"/admin/api/audit?cost=estimated": "alice", "/portal/api/usage?cost=estimated&status=failed": "bob"} {
			var page struct{ Rows, Recent []estimateRecord }
			read(path, user, &page)
			checkEstimateIDs(t, path, slices.Concat(page.Rows, page.Recent), "canceled")
		}
		var people struct{ People []estimateCount }
		read("/admin/api/people", "alice", &people)
		if !slices.ContainsFunc(people.People, func(p estimateCount) bool { return p.User == "bob" && p.Estimated == 1 && p.Pending == 1 }) {
			t.Errorf("member totals %+v", people.People)
		}
		var usage struct {
			ByUser []estimateCount `json:"by_user"`
			Recent []estimateRecord
		}
		read("/admin/api/usage", "alice", &usage)
		checkEstimateIDs(t, "admin usage", usage.Recent, all...)
		if len(usage.ByUser) != 1 || usage.ByUser[0].Estimated != 1 {
			t.Errorf("usage totals %+v", usage.ByUser)
		}
		useRecordedLedgerForExport(t, e)
		const bill = "/admin/api/usage/billing?range=all"
		var summary struct {
			Totals   billingTotals
			ByGroup  map[string]billingTotals `json:"by_group"`
			Requests []estimateRecord
		}
		read(bill, "alice", &summary)
		if len(summary.Requests) != 4 || !maps.Equal(summary.Totals.SettledMicros, map[string]int64{"USD": 20000, "EUR": 7000}) ||
			!maps.Equal(summary.Totals.Requests, map[string]int64{"estimated": 1, "settled": 1, "pending": 1, "not_billed": 1}) ||
			!maps.Equal(summary.Totals.Requests, summary.ByGroup[""].Requests) {
			t.Errorf("billing: %+v", summary)
		}
		read(bill+"&billing_state=estimated", "alice", &summary)
		if len(summary.Requests) != 1 || summary.Requests[0].ID != "canceled" || summary.Requests[0].State != "estimated" || summary.Requests[0].Cost == nil || *summary.Requests[0].Cost != 7000 {
			t.Errorf("filtered bill: %+v", summary.Requests)
		}
		for path, prefix := range map[string]string{"/admin/api/usage/export.csv": "x_tollarch_", "/admin/api/audit.csv": ""} {
			response := limitsResponse(e, "GET", path, "alice", "", "")
			if response.Code != 200 {
				t.Fatalf("%s: HTTP %d", path, response.Code)
			}
			raw := response.Body.String()
			lines, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
			if err != nil || len(lines) != 5 {
				t.Fatalf("%s: %d lines, %v", path, len(lines), err)
			}
			cols := indexCSVColumns(lines[0])
			var seen []string
			for _, line := range lines[1:] {
				id := line[cols[prefix+"request_id"]]
				seen = append(seen, id)
				if line[cols[prefix+"cost_estimated"]] != strconv.FormatBool(id == "canceled") {
					t.Errorf("%s: wrong marker for %s", path, id)
				}
				if prefix != "" && (line[cols["BilledCost"]] != map[string]string{"known": "0.020000", "limit": "0.000000", "canceled": "0.007000"}[id] ||
					line[cols[prefix+"cost_pending"]] != strconv.FormatBool(id == "lost")) {
					t.Errorf("%s: wrong bill for %s", path, id)
				}
				if prefix == "" && id == "canceled" && line[cols["cost_status"]] != "estimated" {
					t.Errorf("%s: wrong status", path)
				}
			}
			slices.Sort(seen)
			if !slices.Equal(seen, all) {
				t.Errorf("%s: wrong IDs %v", path, seen)
			}
			query := "?cost=estimated"
			if prefix != "" {
				query = "?billing_state=estimated"
			}
			response = limitsResponse(e, "GET", path+query, "alice", "", "")
			selected, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
			if response.Code != 200 || err != nil || len(selected) != 2 || selected[1][indexCSVColumns(selected[0])[prefix+"request_id"]] != "canceled" {
				t.Errorf("%s%s: HTTP %d selected %v, %v", path, query, response.Code, selected, err)
			}
		}
	})
}

func TestEstimatedCostManagementAPI(t *testing.T) {
	f := newSvcFixture(t)
	for _, row := range estimateRows() {
		if err := f.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	var list struct{ Requests []estimateRecord }
	read := func(path string, dst any) {
		w := f.req("GET", path, "", "", f.admin, 200)
		if err := json.Unmarshal(w.Body.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	read("/api/v1/requests", &list)
	checkEstimateIDs(t, "requests", list.Requests, "canceled", "known", "limit", "lost")
	var usage struct {
		estimateCount
		ByPrincipal []estimateCount `json:"by_principal"`
	}
	read("/api/v1/usage", &usage)
	if usage.Estimated != 1 || len(usage.ByPrincipal) != 1 || usage.ByPrincipal[0].Estimated != 1 {
		t.Errorf("usage %+v", usage)
	}
}

// The outcome of delivery does not decide whether the marked cost is known.
func TestEstimatedCostAfterInterruption(t *testing.T) {
	for _, status := range []string{"aborted", "error", "failed"} {
		for _, amount := range []int64{0, 7000} {
			ev := meter.LedgerEvent{Status: status, Capability: "model:echo", Currency: "EUR", PriceSource: "rate_card",
				Microdollars: &amount, CostEstimated: true, AttemptsJSON: `[{"status":"error","http_status":200}]`, DimsJSON: `[{"dim":"output_tokens","quantity":1}]`}
			bill := billingRowState(ev)
			if !bill.known || bill.amount != amount || bill.currency != "EUR" || bill.state != "estimated" || bill.charge != "" || costVerdict(meter.EventRow(ev)) != "estimated" {
				t.Errorf("%s %d: wrong verdict %+v", status, amount, bill)
			}
			ev.CostPending = true
			if b := billingRowState(ev); b.known || b.state == "estimated" {
				t.Errorf("%s %d: stale marker caused charge %+v", status, amount, b)
			}
		}
	}
}

func TestEstimatedCostAccountScope(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		row := estimateRows()[1]
		row.Attempts[0].ConnectionID = "backup"
		row.Attempts = append([]meter.Attempt{{Status: "error", HTTPStatus: 429, ConnectionID: "first"}}, row.Attempts...)
		recordRequests(t, e, row)
		for _, q := range []string{"attempt_account=first", "attempt_account=first&cost=not_billed"} {
			page := listRequests(t, e, q)
			if !slices.Equal(requestIDs(page.Rows), []string{"canceled"}) || page.Summary.EstimatedRequests != 0 {
				t.Errorf("%s: filtered %v, estimates %d", q, requestIDs(page.Rows), page.Summary.EstimatedRequests)
			}
			for _, b := range page.Summary.Buckets {
				if b.EstimatedRequests != 0 {
					t.Errorf("unexpected estimate for refused attempt: %+v", b)
				}
			}
		}
		if page := listRequests(t, e, "attempt_account=first&cost=estimated"); page.Matched != 0 {
			t.Error("the refused attempt matched an estimate")
		}
		if page := listRequests(t, e, "cost=estimated"); page.Matched != 1 || page.Summary.EstimatedRequests != 1 {
			t.Error("the request lost its estimate")
		}
	})
}

func TestEstimatedCostRefusal(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		rows, _ := wordRows(time.Now().UTC().Add(-time.Minute))
		for _, row := range rows {
			if row.RequestID != "provider-429" && row.RequestID != "imported" {
				continue
			}
			if row.RequestID == "provider-429" {
				row.Microdollars, row.Currency, row.PriceSource, row.CostPending = new(int64), "USD", "rate_card", false
			}
			row.CostEstimated = true
			recordRequests(t, e, row)
		}
		if page := listRequests(t, e, "cost=not_billed"); page.Matched != 2 || page.Summary.EstimatedRequests != 0 {
			t.Errorf("not billed: matched %d, estimates %d", page.Matched, page.Summary.EstimatedRequests)
		}
		statsSession(t, e)
		useRecordedLedgerForExport(t, e)
		for path, prefix := range map[string]string{"/admin/api/usage/export.csv": "x_tollarch_", "/admin/api/audit.csv": ""} {
			response := limitsResponse(e, "GET", path, "alice", "", "")
			lines, err := csv.NewReader(strings.NewReader(response.Body.String())).ReadAll()
			if response.Code != 200 || err != nil || len(lines) != 3 {
				t.Fatalf("%s: HTTP %d, %d lines, %v", path, response.Code, len(lines), err)
			}
			col, ok := indexCSVColumns(lines[0])[prefix+"cost_estimated"]
			if !ok || lines[1][col] != "false" || lines[2][col] != "false" {
				t.Errorf("%s: expected two unmarked refusals", path)
			}
		}
		usage, err := e.g.Ledger.AggregateUsage(t.Context(), meter.UsageFilter{UserIDs: []string{"bob"}})
		if err != nil || usage.Total.RequestCount != 2 || usage.Total.EstimatedRequests != 0 {
			t.Errorf("summed %d estimates among %d refusals, %v", usage.Total.EstimatedRequests, usage.Total.RequestCount, err)
		}
	})
}

// setup gives the in-memory ledger a separate, empty access store. Detach
// that store so the export reads the same ledger as the request list.
// Session authentication still runs against the configured administrator.
func useRecordedLedgerForExport(t *testing.T, e *env) {
	t.Helper()
	if !e.g.Ledger.HasStore() {
		if err := e.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestEstimatedCostFundingByAccount(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		row := estimateRows()[1]
		row.Attempts[0].ConnectionID = "backup"
		plan := &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "sub_0123456789abcdef0123456789abcdef"}
		row.Attempts[0].Funding = plan
		first := meter.Attempt{Status: "error", HTTPStatus: 429, ConnectionID: "first", Funding: plan}
		row.Attempts = append([]meter.Attempt{first}, row.Attempts...)
		recordRequests(t, e, row)
		for _, q := range []string{"attempt_account=first", "attempt_account=first&subscription=" + plan.SubscriptionID, "attempt_account=first&subscription=" + plan.SubscriptionID + "&cost=not_billed", "subscription=" + plan.SubscriptionID + "&cost=estimated"} {
			code, _, raw := e.do("GET", "/admin/api/audit?"+q, "ka", nil)
			var got struct {
				Matched int
				Summary estimateCount
				Funding []estimateCount
				Rows    []estimateRecord
			}
			if err := json.Unmarshal([]byte(raw), &got); err != nil || code != 200 || got.Matched != 1 || len(got.Funding) != 1 || len(got.Rows) != 1 || !got.Rows[0].Estimated {
				t.Errorf("%s: HTTP %d, matched %d, funding %d, records %+v, %v", q, code, got.Matched, len(got.Funding), got.Rows, err)
				continue
			}
			want := 0
			if !strings.Contains(q, "attempt_account") {
				want = 1
			}
			if got.Summary.Estimated != want || got.Funding[0].Estimated != want {
				t.Errorf("%s: summary %d, funding %d estimates, want %d", q, got.Summary.Estimated, got.Funding[0].Estimated, want)
			}
		}
	})
}

func TestEstimatedCostMixedSubscription(t *testing.T) {
	eachLedger(t, func(t *testing.T, e *env) {
		row := estimateRows()[0]
		row.Microdollars = new(int64)
		row.Dims = []meter.Dim{
			{Dim: "input_tokens", Quantity: 2, Currency: "USD", PriceStatus: "known"},
			{Dim: "output_tokens", Quantity: 2, Currency: "USD", PriceStatus: "known"},
		}
		plan := &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "sub_0123456789abcdef0123456789abcdef", MeteredEquivalent: map[string]float64{"USD": 0.000284}}
		row.Attempts = []meter.Attempt{
			{ConnectionID: "first", HTTPStatus: 429, Status: "error", Funding: &meter.FundingSource{Mode: "paygo"}},
			{ConnectionID: "backup", HTTPStatus: 200, Status: "ok", Funding: plan, Dims: row.Dims},
		}
		recordRequests(t, e, row)
		for _, query := range []string{"", "attempt_account=backup", "attempt_account=backup&funding=mixed", "attempt_account=backup&subscription=" + plan.SubscriptionID} {
			code, _, raw := e.do("GET", "/admin/api/audit?"+query, "ka", nil)
			var got struct {
				Matched  int
				Funding  []fundingTotal
				Estimate map[string]float64 `json:"subscription_estimate"`
			}
			if err := json.Unmarshal([]byte(raw), &got); err != nil || code != 200 || got.Matched != 1 || len(got.Funding) != 1 {
				t.Fatalf("%s: HTTP %d, matched %d, funding groups %d, %v", query, code, got.Matched, len(got.Funding), err)
			}
			group := got.Funding[0]
			if group.Mode != "mixed" || got.Estimate != nil || group.SubscriptionEstimate != nil || group.EstimatedRequests != 0 {
				t.Errorf("%s: mixed request changed group or gained an estimate: %+v", query, got)
			}
		}
		if got := listRequests(t, e, "attempt_account=first&subscription="+plan.SubscriptionID); got.Matched != 0 {
			t.Error("the first account did not use the backup subscription")
		}
	})
}
