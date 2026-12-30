package gateway

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestSubscriptionIncompleteReceipt(t *testing.T) {
	testSubscriptionIncompleteReceipt(t, newConsentEnv(t))
}
func TestPostgresSubscriptionIncompleteReceipt(t *testing.T) {
	testSubscriptionIncompleteReceipt(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

func testSubscriptionIncompleteReceipt(t *testing.T, e *consentEnv) {
	src := meter.FundingSource{SubscriptionID: "sub_" + strings.Repeat("1", 32), Mode: "subscription_quota", Label: "Studio", MeteredEquivalent: map[string]float64{"USD": .000284}}
	row := meter.Row{Time: time.Now(), User: "bob", Capability: "model:managed/studio", RequestedModel: "studio", Status: "ok", Currency: "USD", Microdollars: new(int64), PriceSource: "rate_card", Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD"}, {Dim: "output_tokens", Quantity: 1, Currency: "USD"}}}
	row.Attempts = []meter.Attempt{{ID: "sent", Funding: &src, Dims: row.Dims, Status: "ok"}}
	for _, name := range []string{"intact", "broken"} {
		row.RequestID = name
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want float64) {
		t.Helper()
		var audit struct {
			Matched  int                `json:"matched"`
			Estimate map[string]float64 `json:"subscription_estimate"`
		}
		if err := json.Unmarshal(e.admin("GET", "/admin/api/audit?user=bob&limit=1", nil, 200), &audit); err != nil || audit.Matched != 2 || audit.Estimate["USD"] != want {
			t.Errorf("wrong selection estimate: %v %+v", err, audit)
		}
		type totals struct {
			Estimate meter.Amounts `json:"subscription_estimate_micros"`
		}
		var bill struct {
			Totals totals            `json:"totals"`
			Groups map[string]totals `json:"by_group"`
			Count  int               `json:"count"`
		}
		if err := json.Unmarshal(e.admin("GET", "/admin/api/usage/billing?user=bob&month="+row.Time.UTC().Format("2006-01"), nil, 200), &bill); err != nil || bill.Count != 2 || bill.Totals.Estimate["USD"] != int64(want*1e6) || bill.Groups[""].Estimate["USD"] != int64(want*1e6) {
			t.Errorf("wrong billing estimate: %v %+v", err, bill)
		}
	}
	check(.000568)
	raw, _ := json.Marshal(row.Attempts)
	edited := strings.Replace(string(raw), `"mode":"subscription_quota"`, `"mode":"subscription_quota","allowance_refs":42`, 1)
	e.exec("UPDATE ledger_events SET attempts_json='" + edited + "' WHERE request_id='broken'")
	check(0)
}

func TestSubscriptionBillingHistory(t *testing.T) {
	e := newConsentEnv(t)
	sub := "sub_" + strings.Repeat("1", 32)
	for i, model := range []string{"studio", "studio", "other"} {
		row := meter.Row{Time: time.Date(2026, 11+time.Month(i%2), 10, 1, 0, 0, 0, time.UTC), User: "bob", RequestID: []string{"nov", "dec", "different"}[i], Capability: "model:managed/" + model, RequestedModel: model, Status: "ok", Currency: "USD", PriceSource: "rate_card", Microdollars: new(int64), Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD"}}, Attempts: []meter.Attempt{{Status: "ok", Funding: &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: sub}}}}
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	filter := "?user=bob&model=studio&subscription=" + sub
	for _, path := range []string{"usage/billing", "usage/export.csv", "audit.csv"} {
		raw := string(e.admin("GET", "/admin/api/"+path+filter+"&range=all", nil, 200))
		if !strings.Contains(raw, "nov") || !strings.Contains(raw, "dec") || strings.Contains(raw, "different") {
			t.Fatalf("%s did not keep selection", path)
		}
		raw = string(e.admin("GET", "/admin/api/"+path+filter+"&range=open&to=2026-12-01", nil, 200))
		if !strings.Contains(raw, "nov") || strings.Contains(raw, "dec") || strings.Contains(raw, "different") {
			t.Fatalf("%s did not keep open end", path)
		}
	}
	e.admin("GET", "/admin/api/usage/billing"+filter+"&range=open", nil, 400)
	e.admin("GET", "/admin/api/usage/billing"+filter+"&range=open&from=2026-11-10&to=2026-12-01", nil, 400)
	e.admin("GET", "/admin/api/usage/billing"+filter, nil, 400)
	e.admin("GET", "/admin/api/usage/billing"+filter+"&range=all&from=2026-11-10", nil, 400)
}
