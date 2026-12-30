package gateway

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestSubscriptionReconciliation(t *testing.T) {
	testSubscriptionReconciliation(t, newConsentEnv(t))
}
func TestPostgresSubscriptionReconciliation(t *testing.T) {
	testSubscriptionReconciliation(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

func testSubscriptionReconciliation(t *testing.T, e *consentEnv) {
	a, b := "sub_"+strings.Repeat("1", 32), "sub_"+strings.Repeat("2", 32)
	attempt := func(id string, q float64) meter.Attempt {
		return meter.Attempt{ID: id, Status: "ok", Funding: &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: id, Label: "Research"}, Dims: []meter.Dim{{Dim: "input_tokens", Quantity: q, UnitPrice: .001, Currency: "USD", Cost: q * .001}}}
	}
	first, second := attempt(a, 3), attempt(b, 5)
	first.Status = "error"
	first.DeploymentID, second.DeploymentID = "east", "west"
	row := meter.Row{Time: time.Now(), User: "bob", Capability: "model:managed/studio", RequestedModel: "studio", RequestID: "two", Status: "ok", PriceSource: "rate_card", Microdollars: new(int64(8000)), Currency: "USD", Attempts: []meter.Attempt{first, second}, Dims: []meter.Dim{first.Dims[0], second.Dims[0]}}
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	row.RequestID = "damaged"
	row.Microdollars = new(int64(5000))
	row.Attempts = []meter.Attempt{second}
	row.Dims = second.Dims
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(row.Attempts)
	edited := strings.Replace(string(raw), `"subscription_id":"`+b+`"`, `"subscription_id":42`, 1)
	e.exec("UPDATE ledger_events SET attempts_json='" + edited + "' WHERE request_id='damaged'")
	for _, tc := range []struct {
		q, req, mode string
		units        float64
	}{
		{"funding=mixed", "two", "mixed", 8},
		{"subscription=" + a, "two", "mixed", 3},
		{"subscription=" + b, "two", "mixed", 5},
		{"funding=unknown", "damaged", "unknown", 5},
		{"request_id=damaged", "damaged", "unknown", 5},
	} {
		func() {
			query := "?user=bob&" + tc.q
			var audit struct {
				Matched int            `json:"matched"`
				Funding []fundingTotal `json:"funding"`
				Rows    []meter.Row    `json:"rows"`
			}
			if err := json.Unmarshal(e.admin("GET", "/admin/api/audit"+query, nil, 200), &audit); err != nil || audit.Matched != 1 || len(audit.Funding) != 1 || len(audit.Rows) != 1 || audit.Rows[0].RequestID != tc.req || audit.Rows[0].Funding().Mode != tc.mode {
				t.Fatalf("audit mismatch: %v %+v", err, audit.Funding)
			}
			check := func(f fundingTotal) {
				t.Helper()
				if f.Calls != 1 || f.Mode != tc.mode || f.Quantities["input_tokens"] != tc.units || f.Cost["USD"] != tc.units*.001 || f.PendingCostRows != 0 || len(f.SubscriptionEstimate) > 0 {
					t.Fatalf("wrong source measures %+v", f)
				}
			}
			check(audit.Funding[0])
			var usage struct {
				Totals []fundingTotal `json:"by_user_funding"`
			}
			if err := json.Unmarshal(e.admin("GET", "/admin/api/usage"+query, nil, 200), &usage); err != nil || len(usage.Totals) != 1 {
				t.Fatalf("usage mismatch %v %+v", err, usage.Totals)
			}
			check(usage.Totals[0])
			var billing struct {
				Requests []struct {
					Cost int64  `json:"cost_micros"`
					ID   string `json:"request_id"`
				} `json:"requests"`
			}
			if err := json.Unmarshal(e.admin("GET", "/admin/api/usage/billing"+query+"&month="+row.Time.UTC().Format("2006-01"), nil, 200), &billing); err != nil || len(billing.Requests) != 1 || billing.Requests[0].Cost != int64(tc.units*1000) || billing.Requests[0].ID != tc.req {
				t.Fatalf("billing mismatch %v %+v", err, billing)
			}
			for _, exp := range []struct{ path, prefix, amount string }{{"audit.csv", "", "cost_USD"}, {"usage/export.csv", "x_tollarch_", "BilledCost"}} {
				data := e.admin("GET", "/admin/api/"+exp.path+query, nil, 200)
				records, err := csv.NewReader(strings.NewReader(string(data))).ReadAll()
				if err != nil || len(records) != 2 {
					t.Fatalf("%s %d %v", exp.path, len(records), err)
				}
				cell := func(field string) string {
					i := slices.Index(records[0], field)
					if i < 0 {
						t.Fatalf("missing %s in %s", field, exp.path)
					}
					return records[1][i]
				}
				ref := ""
				if tc.req == "two" {
					ref = fmt.Sprintf("%s %s", a, b)
				}
				selected, _ := strings.CutPrefix(tc.q, "subscription=")
				if !strings.HasPrefix(tc.q, "subscription=") {
					selected = ""
				}
				if cell(exp.prefix+"selected_subscription_id") != selected || cell(exp.prefix+"selected_deployment_ids") != map[string]string{a: "east", b: "west"}[selected] {
					t.Fatalf("ambiguous export %s for %s", exp.path, tc.q)
				}
				cost, err := strconv.ParseFloat(cell(exp.amount), 64)
				if err != nil || cost != tc.units*.001 || cell(exp.prefix+"request_id") != tc.req || cell(exp.prefix+"funding_mode") != tc.mode || cell(exp.prefix+"subscription_ids") != ref {
					t.Fatalf("export mismatch %s %q", exp.path, records[1])
				}
			}
		}()
	}
	row.RequestID = "pending"
	row.Attempts = []meter.Attempt{first, second}
	row.CostPending = true
	row.Microdollars = nil
	row.Dims = []meter.Dim{first.Dims[0], second.Dims[0]}
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	var p struct {
		Funding []fundingTotal `json:"funding"`
	}
	data := e.admin("GET", "/admin/api/audit?request_id=pending&subscription="+a, nil, 200)
	if err := json.Unmarshal(data, &p); err != nil || len(p.Funding) != 1 || p.Funding[0].PendingCostRows != 1 || p.Funding[0].Quantities["input_tokens"] != 3 {
		t.Fatalf("pending settlement was lost: %v %+v", err, p.Funding)
	}
	if len(p.Funding[0].Cost) != 0 {
		t.Fatalf("unsettled cost leaked: %v", p.Funding[0].Cost)
	}
	// A converted or discounted whole receipt never authorizes splitting
	// the raw attempt amounts across two subscription histories.
	row.RequestID = "discount"
	row.CostPending = false
	row.Microdollars = new(int64(5000))
	row.NativeCostMicros, row.NativeCurrency, row.FXRateBps = 8000, "EUR", 6250
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"discount", "pending"} {
		for _, part := range []string{a, b} {
			filter := "?request_id=" + id + "&subscription=" + part
			for _, export := range []struct {
				path string
				hide []string
			}{
				{"usage/export.csv", []string{"BilledCost", "x_tollarch_fx_rate", "x_tollarch_native_cost"}},
				{"audit.csv", []string{"cost_EUR", "cost_USD"}},
			} {
				data := e.admin("GET", "/admin/api/"+export.path+filter, nil, 200)
				csvRows, err := csv.NewReader(strings.NewReader(string(data))).ReadAll()
				if err != nil || len(csvRows) != 2 {
					t.Fatalf("export %s %v", export.path, err)
				}
				for _, col := range export.hide {
					if i := slices.Index(csvRows[0], col); i >= 0 && csvRows[1][i] != "" {
						t.Fatalf("%s inferred a %s", id, col)
					}
				}
			}
			billing := string(e.admin("GET", "/admin/api/usage/billing"+filter+"&month="+row.Time.UTC().Format("2006-01"), nil, 200))
			if strings.Contains(billing, `"cost_micros"`) || !strings.Contains(billing, `"request_id": "`+id+`"`) && !strings.Contains(billing, `"request_id":"`+id+`"`) {
				t.Fatalf("incorrect partial bill: %s", billing)
			}
		}
	}
	row.RequestID = "partial"
	row.NativeCostMicros, row.NativeCurrency, row.FXRateBps = 0, "", 0
	row.Microdollars = new(int64(8000))
	row.Attempts[1].Funding = nil
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	p.Funding = nil
	data = e.admin("GET", "/admin/api/audit?request_id=partial&funding=unknown&subscription="+a, nil, 200)
	if err := json.Unmarshal(data, &p); err != nil || len(p.Funding) != 1 || p.Funding[0].Cost["USD"] != .003 || p.Funding[0].Quantities["input_tokens"] != 3 {
		t.Fatalf("partial attribution: %v %+v", err, p.Funding)
	}

	// A, A, B cost 0.4, 0.4, 0.6 micros respectively. Rounding attempts
	// happens to fit the whole receipt, but rounding by source would double it.
	row.RequestID = "rounding"
	row.Microdollars = nil
	row.PriceSource = ""
	row.Dims = nil
	row.Attempts = nil
	for i, id := range []string{a, a, b} {
		step := attempt(id, 1)
		step.ID = fmt.Sprintf("step-%d", i)
		step.Dims[0].Cost = []float64{.0000004, .0000004, .0000006}[i]
		step.Dims[0].UnitPrice = step.Dims[0].Cost
		step.Dims = append(step.Dims, meter.Dim{Dim: "output_tokens", Currency: "USD"})
		row.Attempts = append(row.Attempts, step)
		row.Dims = append(row.Dims, step.Dims...)
	}
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", a, b} {
		p.Funding = nil
		data = e.admin("GET", "/admin/api/audit?request_id=rounding&subscription="+id, nil, 200)
		if err := json.Unmarshal(data, &p); err != nil || len(p.Funding) != 1 {
			t.Fatalf("rounded group: %v %+v", err, p.Funding)
		}
		f := p.Funding[0]
		if id == "" && f.Cost["USD"] != .000001 || id != "" && (len(f.Cost) != 0 || f.PendingCostRows != 1) {
			t.Fatalf("fabricated rounding: %+v", f)
		}
	}
}

func TestSubscriptionHistoryMissingNames(t *testing.T) {
	names := map[string]string{"reused": "Today"}
	for _, f := range []*meter.FundingSource{nil, {Mode: "unknown"}, {Mode: "subscription_quota"}} {
		a := meter.Attempt{ConnectionID: "reused", Funding: f}
		if attemptAccountName(a, names) != "" {
			t.Fatalf("current account leaked into history: %+v", f)
		}
		a.AccountName = "Then"
		if attemptAccountName(a, names) != "Then" {
			t.Fatal("lost original name")
		}
	}
}

func TestSubscriptionLegacyDimensionPrecision(t *testing.T) {
	charge := func(n float64) meter.Dim {
		return meter.Dim{Dim: "input_tokens", Currency: "USD", Cost: n, Quantity: 1}
	}
	row := meter.Row{Status: "ok", PriceSource: "dims", Currency: "USD", Microdollars: new(int64(500000)), Attempts: []meter.Attempt{
		{Status: "ok", Funding: &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "a"}, Dims: []meter.Dim{charge(.1), charge(.2)}},
		{Status: "ok", Funding: &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "b"}, Dims: []meter.Dim{charge(.2)}},
	}}
	for id, want := range map[string]int64{"a": 300000, "b": 200000} {
		r := subscriptionMeasures(row, id)
		got, code, ok := r.SettledAmount()
		if !ok || code != "USD" || got != want || strconv.FormatFloat(r.CostSummary().Cost[code], 'f', -1, 64) != map[string]string{"a": "0.3", "b": "0.2"}[id] {
			t.Fatalf("%s %v %+v", id, got, r.CostSummary())
		}
	}
}

func TestSubscriptionDimensionCurrencyMatchesLedger(t *testing.T) {
	row := meter.Row{Status: "ok", PriceSource: "rate_card", Currency: "USD", Microdollars: new(int64(300000)), Attempts: []meter.Attempt{
		{Status: "ok", Funding: &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "a"}, Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: .1}}},
		{Status: "ok", Funding: &meter.FundingSource{Mode: "paygo"}, Dims: []meter.Dim{{Dim: "output_tokens", Currency: "USD", Cost: .2}}},
	}}
	for _, code := range []string{"USD", " usd ", "Usd", "", "US$", "EUR", "USD\t"} {
		row.Attempts[0].Dims[0].Currency = code
		got, currency, ok := attemptSubtotal(row, "a")
		want := code == "USD" || code == " usd " || code == "Usd"
		if ok != want || ok && (got != 100000 || currency != "USD") {
			t.Errorf("dimension %q gave (%d, %q, %t), want exact USD subtotal=%t", code, got, currency, ok, want)
		}
	}
}
