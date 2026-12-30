package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestHostedSearchDispatch(t *testing.T) {
	e := limitsFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["web_search_options"] == nil {
			t.Error("missing search options")
		}
		const reply = `{"id":"c","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":5}}`
		if body["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", strings.Replace(reply, "message", "delta", 1))
			return
		}
		fmt.Fprint(w, reply)
	}))
	defer server.Close()
	for _, m := range e.g.Plugins() {
		if m.ID == "model-mock" {
			m.Upstream.Protocol, m.Upstream.URL = string(chatAPI), server.URL+"/v1"
		}
	}
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprint(stream), func(t *testing.T) {
			body := fmt.Sprintf(`%s,"stream":%t,"web_search_options":{}}`, strings.TrimSuffix(limitsChat, "}"), stream)
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 200)
			e.g.Bus.Wait()
			ev := limitsLedgerEvent(t, e, w)
			row := meter.EventRow(ev)
			if ev.Status != "ok" || ev.CostPending || ev.Microdollars == nil || *ev.Microdollars != 1210 || !row.HasUnpricedSearch() || len(row.Attempts) != 1 || attemptCost(row.Attempts[0], true).PendingCostRows != 1 {
				t.Errorf("dispatch: %s %v %v", ev.Status, ev.Microdollars, row.Dims)
			}
		})
	}
}

func TestHostedSearchTotals(t *testing.T) {
	eachStore(t, func(t *testing.T, e *env) {
		l := e.g.Ledger
		amount := int64(101)
		r := meter.Row{Time: time.Now().UTC(), RequestID: newID(), User: "bob", Capability: "model:managed/sized", Status: "ok", Currency: "USD", PriceSource: "rate_card", Microdollars: &amount, Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 101, Currency: "USD", Cost: .000101}, {Dim: meter.UnpricedSearchFee, PriceStatus: "unknown", Quantity: 1}}}
		if err := l.RecordDurable(r); err != nil {
			t.Fatal(err)
		}
		ctx := t.Context()
		summary, err := l.AggregateUsage(ctx, meter.UsageFilter{})
		if err != nil || summary.Total.CostPendingCount != 1 || summary.Total.MicrosByCurrency["USD"] != amount {
			t.Errorf("usage: %+v %v", summary.Total, err)
		}
		for _, ledger := range []*meter.Ledger{l, meter.New()} {
			if ledger != l {
				if err := ledger.Record(r); err != nil {
					t.Fatal(err)
				}
			}
			month, err := ledger.MonthlySpend("bob", r.Time.Format("2006-01"))
			if err != nil || month.PendingCostRows != 1 || month.Cost["USD"] != .000101 {
				t.Errorf("spend: %+v %v", month, err)
			}
			n := 0
			err = ledger.EachCost(ctx, meter.UsageFilter{Unsettled: true}, false, func(row meter.Row) {
				if row.HasUnpricedSearch() {
					n++
				}
			})
			if err != nil || n != 1 {
				t.Errorf("incomplete rows (store=%t): %d %v", ledger == l, n, err)
			}
		}
		rows, err := l.QueryHistory(ctx, meter.UsageFilter{CostPending: true})
		if err != nil || len(rows) != 1 {
			t.Errorf("beside limit: %d %v", len(rows), err)
		}
		rows, err = l.QueryHistory(ctx, meter.UsageFilter{RequestID: r.RequestID})
		if err != nil || len(rows) != 1 {
			t.Fatal(err)
		}
		var session sessionTotals
		step, err := session.add(rows[0])
		if err != nil || session.PendingCostRows != 1 || session.CostMicrodollars["USD"] != amount || step.Charge != chargeSearchFee {
			t.Errorf("session: %+v %v", session, err)
		}
		raw, _ := json.Marshal(ledgerEventToMgmtObsRow(rows[0]))
		if !strings.Contains(string(raw), `"cost_status":"unpriced_search_fee"`) || !strings.Contains(string(raw), `"cost_pending":false`) || !strings.Contains(string(raw), `"microdollars":101`) {
			t.Errorf("management: %s", raw)
		}
		schema, _ := json.Marshal(openAPIObsModule().Schemas["RequestRecord"])
		if !strings.Contains(string(schema), "cost_status") || !strings.Contains(string(schema), chargeSearchFee) {
			t.Error("missing OpenAPI cost status")
		}
		type member struct {
			User    string
			Pending int `json:"pending_cost_rows"`
			Spent   map[string]float64
		}
		for _, path := range []string{"/admin/api/people", "/admin/api/overview"} {
			var out struct {
				People []member
				Budget struct{ Members []member }
			}
			w := limitsRequest(t, e, "GET", path, "alice", "", "", 200)
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			found := false
			for _, m := range append(out.People, out.Budget.Members...) {
				if m.User == "bob" {
					found = m.Pending == 1 && m.Spent["USD"] == .000101
				}
			}
			if !found {
				t.Errorf("%s missing member fee: %+v", path, out)
			}
		}
	})
}

func TestHostedSearchUnbilledRefusal(t *testing.T) {
	e := limitsFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(429)
		fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
	}))
	defer server.Close()
	for _, m := range e.g.Plugins() {
		if m.ID == "model-mock" {
			m.Upstream.Protocol, m.Upstream.URL = string(chatAPI), server.URL+"/v1"
		}
	}
	w := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", strings.TrimSuffix(limitsChat, "}")+`,"web_search_options":{}}`)
	e.g.Bus.Wait()
	row := meter.EventRow(limitsLedgerEvent(t, e, w))
	if len(row.Attempts) != 1 || row.Attempts[0].HTTPStatus != 429 || row.HasUnpricedSearch() || memberCharge(row) != chargeNotBilled {
		t.Errorf("status=%d attempts=%d dims=%v charge=%s", w.Code, len(row.Attempts), row.Dims, memberCharge(row))
	}
}

func TestSearchUsageSummary(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	amount := int64(101)
	row := meter.Row{Time: now, RequestID: newID(), User: "bob", Capability: "model:managed/sized", Status: "ok", Currency: "USD", PriceSource: "rate_card", Microdollars: &amount, Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 101, Currency: "USD", Cost: .000101}, {Dim: meter.UnpricedSearchFee, PriceStatus: "unknown", Quantity: 1}}}
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	path := "/portal/api/usage?from=" + now.Add(-time.Hour).Format(time.RFC3339) + "&to=" + now.Add(time.Hour).Format(time.RFC3339)
	w := limitsRequest(t, e, "GET", path, "bob", "", "", 200)
	var out struct {
		Summary memberUsageSummary
		Buckets []memberUsageBucket
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	fees := 0
	for _, b := range out.Buckets {
		fees += b.UnknownSearchFees
	}
	if fees != 1 || out.Summary.UnknownSearchFees != 1 || out.Summary.PendingCostRows != 1 {
		t.Fatalf("fees=%d summary=%+v", fees, out.Summary)
	}
	_, err := parseAudit(httptest.NewRequest("GET", "/admin/api/audit?cost=invalid", nil), 100)
	if err == nil || !strings.Contains(err.Error(), chargeSearchFee) {
		t.Error(err)
	}
}
