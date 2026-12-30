package gateway

import (
	"encoding/csv"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestSubscriptionAttributionAcrossViews(t *testing.T) {
	e := newConsentEnv(t)
	var ids []string
	for i, id := range []string{"first", "second"} {
		e.account(id, "subscription_quota", "studio", 10*(i+1))
		e.mustEnable(id, map[string]any{"name": "Research"})
		e.approve(id)
		e.call(consentBob, "studio", id, 200, 1)
		e.g.Bus.Wait()
		row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
		src := row.Funding()
		if src.SubscriptionID == "" || src.Label != "Research" {
			t.Fatalf("missing subscription %+v", src)
		}
		ids = append(ids, src.SubscriptionID)
		e.mustEnable(id, map[string]any{"name": "Renamed"})
	}
	if ids[0] == ids[1] {
		t.Fatal("different accounts with the same label collapsed")
	}
	e.start()
	var agg struct {
		Totals []fundingTotal `json:"by_user_funding"`
	}
	if err := json.Unmarshal(e.admin("GET", "/admin/api/usage", nil, 200), &agg); err != nil || len(agg.Totals) != 2 {
		t.Fatalf("user totals: %v %+v", err, agg)
	}
	for _, item := range agg.Totals {
		if item.User != "bob" || item.Calls != 1 || item.Label != "Research" || item.SubscriptionID == "" || len(item.Quantities) == 0 {
			t.Fatalf("wrong totals %+v", item)
		}
	}
	for _, id := range ids {
		filter := "?user=bob&funding=" + id
		var list struct {
			Rows    []meter.Row    `json:"rows"`
			Matched int            `json:"matched"`
			Totals  []fundingTotal `json:"funding"`
		}
		if err := json.Unmarshal(e.admin("GET", "/admin/api/audit"+filter, nil, 200), &list); err != nil || list.Matched != 1 || len(list.Rows) != 1 || len(list.Totals) != 1 || list.Totals[0].SubscriptionID != id {
			t.Fatalf("request filter %v %+v", err, list)
		}
		row := list.Rows[0]
		if row.Funding().SubscriptionID != id || row.Funding().Label != "Research" {
			t.Fatal("history changed on rename")
		}
		detail := string(e.admin("GET", "/admin/api/audit?request_id="+row.RequestID, nil, 200))
		if !strings.Contains(detail, id) {
			t.Fatal("detail lost the subscription")
		}
		raw := e.admin("GET", "/admin/api/audit.csv"+filter, nil, 200)
		records, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
		if err != nil || len(records) != 2 || !strings.Contains(string(raw), id) || !strings.Contains(string(raw), row.RequestID) {
			t.Fatalf("csv %v: %s", err, raw)
		}
		billing := e.admin("GET", "/admin/api/usage/export.csv?request_id="+row.RequestID, nil, 200)
		exported, err := csv.NewReader(strings.NewReader(string(billing))).ReadAll()
		if err != nil || len(exported) != 2 {
			t.Fatalf("billing export %v: %s", err, billing)
		}
		for name, expected := range map[string]string{"x_tollarch_subscription_id": id, "x_tollarch_subscription_label": "Research", "x_tollarch_request_id": row.RequestID} {
			if index := slices.Index(exported[0], name); index == -1 || exported[1][index] != expected {
				t.Fatalf("billing %s mismatched: %v", name, exported)
			}
		}
		code, mine := doWaveBJSON(t, e.srv, http.MethodGet, "/portal/api/usage?request_id="+row.RequestID, consentBob, nil)
		if code != 200 || strings.Contains(string(mine), id) || strings.Contains(string(mine), "Research") {
			t.Fatal("member detail disclosed funding")
		}
	}
}

func TestFundingEvidence(t *testing.T) {
	plan := &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "s"}
	for _, tc := range []struct {
		want string
		row  meter.Row
	}{
		{"unknown", meter.Row{Status: "denied"}},
		{"unknown", meter.Row{Status: "denied", PriceSource: "unknown", CostPending: true}},
		{"unknown", meter.Row{Status: "denied", Error: "session_paused", Attempts: []meter.Attempt{{}}}},
		{"unsent", meter.Row{Status: "denied", PriceSource: "no_egress", Microdollars: new(int64)}},
		{"unknown", meter.Row{Status: "ok"}},
		{"unknown", meter.Row{Attempts: []meter.Attempt{{}}}},
		{"unsent", meter.Row{Attempts: []meter.Attempt{{FailureStage: "not_sent", Funding: plan}}}},
		{"s", meter.Row{Status: "unknown", CostPending: true, Attempts: []meter.Attempt{{Funding: plan}}}},
		{"mixed", meter.Row{Attempts: []meter.Attempt{{Funding: &meter.FundingSource{Mode: "paygo"}}, {Funding: plan}}}},
	} {
		if got := requestFunding(tc.row).Key(); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}

func TestFundingCanceledBeforeFirstSend(t *testing.T) {
	row := meter.Row{Status: "aborted", Capability: "model:studio", Error: "context canceled",
		PriceSource: priceNoEgress, Microdollars: new(int64)}
	totals := fundingTotals{}
	totals.add(row, false)
	if len(totals) > 0 || row.Funding().Mode != "unsent" {
		t.Errorf("canceled before sending counted as a source: %s", row.Funding().Mode)
	}
	if charge := memberCharge(row); charge != chargeNotBilled {
		t.Errorf("local cancellation rendered as a settled payment: %q", charge)
	}
	event := meter.LedgerEvent{Status: row.Status, Capability: row.Capability, ErrorCode: row.Error,
		PriceSource: row.PriceSource, Microdollars: row.Microdollars, Currency: "USD"}
	if amount, currency, known, charge := billingExportAmount(event); amount != 0 || currency != "USD" || !known || charge != chargeNotBilled {
		t.Errorf("export of local cancellation: %d %s, known=%t charge=%q", amount, currency, known, charge)
	}
	row.PriceSource = ""
	if got := row.Funding().Mode; got != "unknown" {
		t.Errorf("cancellation alone was used as proof of no egress: %s", got)
	}
	row.PriceSource, row.CostPending = priceNoEgress, true
	if got := row.Funding().Mode; got != "unknown" {
		t.Errorf("pending request shown as a local cancellation: %s", got)
	}
}

func TestSubscriptionMixedRequestInAccountHistory(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "plan-m", 0)
	e.account("paid", "paygo", "paid-m", 0)
	e.mustEnable("plan", nil)
	e.mustEnable("paid", nil)
	if _, _, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), modelSlot{Name: "team/high", PrimaryModel: "paid-m", FallbackModels: []string{"plan-m"}}, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.onCall["paid"] = func() bool { return true }
	e.approve("plan")
	e.call(consentBob, "team/high", "plan", 200, 1)
	e.g.Bus.Wait()
	row := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
	if row.Funding().Mode != "mixed" || len(row.Attempts) != 2 || row.Attempts[1].Funding == nil {
		t.Fatalf("mixed evidence: %+v", row.Attempts)
	}
	id := row.Attempts[1].Funding.SubscriptionID
	if id == "" {
		t.Fatal("missing subscription")
	}
	e.revoke("plan")
	for filter, want := range map[string]int{"funding=mixed": 1, "funding=" + id: 0, "subscription=" + id: 1, "subscription=" + id + "&funding=mixed": 1, "subscription=sub_missing": 0} {
		var page struct {
			Matched int            `json:"matched"`
			Totals  []fundingTotal `json:"funding"`
		}
		raw := e.admin("GET", "/admin/api/audit?user=bob&"+filter, nil, 200)
		if err := json.Unmarshal(raw, &page); err != nil || page.Matched != want || len(page.Totals) != want || want == 1 && (page.Totals[0].Mode != "mixed" || page.Totals[0].Calls != 1 || !strings.Contains(string(raw), id)) {
			t.Errorf("%s: %v %+v", filter, err, page)
		}
	}
}

func TestSubscriptionPriceComparison(t *testing.T) {
	e := newConsentEnv(t)
	e.account("plan", "subscription_quota", "studio", 0)
	e.mustEnable("plan", map[string]any{"rate_card": map[string]any{
		"currency": "USD", "input_microdollars_per_1m": 2000000, "output_microdollars_per_1m": 5000000,
	}})
	e.call(consentBob, "studio", "plan", 403, 0)
	e.approve("plan")
	for range 2 {
		e.call(consentBob, "studio", "plan", 200, 1)
	}
	e.g.Bus.Wait()
	e.revoke("plan")
	e.start()
	var audit struct {
		Rows    []meter.Row    `json:"rows"`
		Totals  []fundingTotal `json:"funding"`
		Matched int            `json:"matched"`
	}
	raw := e.admin("GET", "/admin/api/audit?user=bob&model=studio", nil, 200)
	if err := json.Unmarshal(raw, &audit); err != nil || audit.Matched != 3 || len(audit.Totals) != 1 || audit.Totals[0].Calls != 2 {
		t.Fatalf("keep a refusal in the log only: %v, matched %d, groups %+v", err, audit.Matched, audit.Totals)
	}
	sum := audit.Totals[0]
	if sum.MeteredEquivalent["USD"] != 0.000014 || sum.Cost["USD"] != 0 || sum.PendingCostRows != 0 {
		t.Fatalf("reference amount changed settlement: %+v", sum)
	}
	for _, row := range audit.Rows {
		if row.Funding().Mode == "unsent" {
			continue
		}
		if row.Microdollars == nil || *row.Microdollars != 0 || row.Funding().MeteredEquivalent["USD"] != 0.000007 {
			t.Fatalf("expected settled zero and a separate comparison: %+v", row.Funding())
		}
		_, mine := doWaveBJSON(t, e.srv, http.MethodGet, "/portal/api/usage?request_id="+row.RequestID, consentBob, nil)
		if strings.Contains(string(mine), "metered_equivalent") {
			t.Fatal("member saw administrative reference cost")
		}
	}
}

func TestSubscriptionComparisonRequiresCompleteCoverage(t *testing.T) {
	totals := fundingTotals{}
	source := meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "s", MeteredEquivalent: map[string]float64{"CNY": 0.12}}
	row := meter.Row{Capability: "model:studio", Attempts: []meter.Attempt{{Funding: &source}}}
	totals.add(row, true)
	source.MeteredEquivalent = nil
	totals.add(row, true)
	if got := totals.list(); len(got) != 1 || got[0].Calls != 2 || len(got[0].MeteredEquivalent) != 0 {
		t.Fatalf("partial reference displayed as total: %+v", got)
	}
}

func TestSubscriptionComparisonRequiresActualRates(t *testing.T) {
	source := &meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "plan"}
	in, out, cache := int64(2000000), int64(6000000), int64(500000)
	rates := pricing.ResolvedRates{Source: pricing.SourceRateCard, Currency: "CNY", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out}
	u := pricing.Usage{"input_tokens": 1, "output_tokens": 2, "cache_read_tokens": 2}
	if referenceFunding(source, &rates, u) != source {
		t.Fatal("missing cache rate should leave comparison unavailable")
	}
	rates.CacheReadMicrodollarsPer1M = &cache
	got := referenceFunding(source, &rates, u)
	if got.MeteredEquivalent["CNY"] != 0.000015 || source.MeteredEquivalent != nil {
		t.Fatalf("comparison: %+v", got)
	}
}

func TestFundingFilterUsesChartScopeIncludingWhenShowingTests(t *testing.T) {
	e := newConsentEnv(t)
	for _, row := range []meter.Row{
		{RequestID: "historical", Capability: "model:managed/studio"},
		{RequestID: "probe", Capability: meter.ProbeCapability + "studio"},
		{RequestID: "admin-test", Capability: "model:managed/studio", Origin: meter.OriginTest},
	} {
		row.Time, row.Status, row.User = time.Now(), "ok", "bob"
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	for filter, want := range map[string]int{"?origin=all": 3, "?origin=all&funding=unknown": 1} {
		var result struct {
			Matched int            `json:"matched"`
			Groups  []fundingTotal `json:"funding"`
		}
		if err := json.Unmarshal(e.admin("GET", "/admin/api/audit"+filter, nil, 200), &result); err != nil {
			t.Fatal(err)
		}
		csvRows, err := csv.NewReader(strings.NewReader(string(e.admin("GET", "/admin/api/audit.csv"+filter, nil, 200)))).ReadAll()
		if err != nil || result.Matched != want || len(csvRows) != want+1 || len(result.Groups) != 1 || result.Groups[0].Calls != 1 {
			t.Errorf("%s: matched=%d, exported=%d, groups=%+v, err=%v", filter, result.Matched, len(csvRows)-1, result.Groups, err)
		}
	}
}

func TestSubscriptionEstimatedSettlementSurvivesRepricing(t *testing.T) {
	e := newConsentEnv(t)
	e.account("research", "subscription_quota", "studio", 0)
	card := func(input int) map[string]any {
		return map[string]any{"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": input, "output_microdollars_per_1m": 5000000}}
	}
	e.mustEnable("research", card(2000000))
	e.approve("research")
	for range 2 {
		e.call(consentBob, "studio", "research", http.StatusOK, 1)
	}
	e.g.Bus.Wait()
	first := mustLedgerRecent(t, e.g.Ledger, "bob", 1)[0]
	e.revoke("research")
	e.mustEnable("research", card(10000000))
	e.start()
	var audit struct {
		Rows []struct {
			Amount map[string]float64 `json:"subscription_estimate"`
		} `json:"rows"`
		Sources []struct {
			Amount map[string]float64 `json:"subscription_estimate"`
		} `json:"funding"`
		Total map[string]float64 `json:"subscription_estimate"`
	}
	if err := json.Unmarshal(e.admin("GET", "/admin/api/audit?user=bob&limit=1", nil, 200), &audit); err != nil {
		t.Fatal(err)
	}
	if len(audit.Rows) != 1 || len(audit.Sources) != 1 || audit.Rows[0].Amount["USD"] != .000007 || audit.Sources[0].Amount["USD"] != .000014 || audit.Total["USD"] != .000014 {
		t.Errorf("estimate per request and before pagination: %+v", audit)
	}
	if first.Microdollars == nil || *first.Microdollars != 0 {
		t.Error("a subscription estimate changed real debits")
	}
	type estimate struct {
		Billed map[string]int64 `json:"settled_micros"`
		Value  map[string]int64 `json:"subscription_estimate_micros"`
		Plans  int              `json:"subscription_zero_requests"`
	}
	var bill struct {
		Totals estimate            `json:"totals"`
		Groups map[string]estimate `json:"by_group"`
		Rows   []struct {
			Src  meter.FundingSource `json:"funding"`
			Cost *int64              `json:"cost_micros"`
			estimate
		} `json:"requests"`
	}
	path := "/admin/api/usage/billing?month=" + first.Time.UTC().Format("2006-01") + "&offset=1"
	if err := json.Unmarshal(e.admin("GET", path, nil, 200), &bill); err != nil {
		t.Fatal(err)
	}
	if bill.Totals.Value["USD"] != 14 || bill.Totals.Plans != 2 || bill.Totals.Billed["USD"] != 0 || len(bill.Groups) != 1 {
		t.Errorf("subscription estimate lost or charged in billing totals: %+v", bill.Totals)
	}
	for _, group := range bill.Groups {
		if group.Value["USD"] != 14 || group.Billed["USD"] != 0 || group.Plans != 2 {
			t.Errorf("group estimates disagree: %+v", group)
		}
	}
	if len(bill.Rows) != 1 || bill.Rows[0].Cost == nil || *bill.Rows[0].Cost != 0 || bill.Rows[0].Value["USD"] != 7 ||
		bill.Rows[0].Src.SubscriptionID != first.Funding().SubscriptionID {
		t.Error("paged billing record lost its subscription, real zero or original estimate")
	}
	for _, export := range []struct{ path, prefix string }{{"audit.csv", ""}, {"usage/export.csv", "x_tollarch_"}} {
		raw := e.admin("GET", "/admin/api/"+export.path+"?request_id="+first.RequestID, nil, 200)
		rows, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
		if err != nil || len(rows) != 2 {
			t.Fatalf("export: %v, %d rows", err, len(rows))
		}
		for key, want := range map[string]string{"subscription_estimate": "0.000007", "subscription_estimate_currency": "USD"} {
			if pos := slices.Index(rows[0], export.prefix+key); pos < 0 || rows[1][pos] != want {
				t.Errorf("%s missing %s = %s", export.path, key, want)
			}
		}
	}
	_, mine := doWaveBJSON(t, e.srv, http.MethodGet, "/portal/api/usage?request_id="+first.RequestID, consentBob, nil)
	if strings.Contains(string(mine), "subscription_estimate") {
		t.Fatal("member received the administrator's subscription valuation")
	}
}

func TestSubscriptionEstimateNeverTreatsAnUnknownOrAPIPaymentAsPlanSpend(t *testing.T) {
	src := meter.FundingSource{Mode: "subscription_quota", SubscriptionID: "one", MeteredEquivalent: map[string]float64{"CNY": .12}}
	row := meter.Row{Status: "ok", Capability: "model:studio", Currency: "CNY", Microdollars: new(int64), PriceSource: "rate_card", Attempts: []meter.Attempt{{Funding: &src}}}
	paid := row
	n := int64(5000)
	paid.Microdollars = &n
	pending := row
	pending.CostPending = true
	probe := row
	probe.Origin = meter.OriginTest
	for _, r := range []meter.Row{paid, pending, probe} {
		if got := subscriptionEstimate(r, src); got != nil {
			t.Errorf("estimated twice or without evidence: %v", got)
		}
	}
	groups := fundingTotals{}
	groups.add(row, false)
	src.Mode, src.SubscriptionID, src.MeteredEquivalent = "paygo", "", nil
	groups.add(paid, false)
	src.Mode, src.SubscriptionID, src.MeteredEquivalent = "subscription_quota", "two", map[string]float64{"USD": .000004}
	groups.add(row, false)
	if got := subscriptionSubtotal(groups.list()); len(got) != 2 || got["CNY"] != .12 || got["USD"] != .000004 {
		t.Errorf("wrong mixed currencies: %v", got)
	}
	duplicate := row
	duplicate.Attempts = []meter.Attempt{{Funding: &src}, {Funding: &src}}
	if got := subscriptionEstimate(duplicate, duplicate.Funding()); got != nil {
		t.Errorf("last attempt used as the whole request: %v", got)
	}
	duplicate.Attempts[0].FailureStage = "not_sent"
	if got := subscriptionEstimate(duplicate, duplicate.Funding()); got["USD"] != .000004 {
		t.Errorf("local refusal masked the only sent attempt: %v", got)
	}
	mixed := row
	mixed.Attempts = []meter.Attempt{{Funding: &src}, {Funding: &meter.FundingSource{Mode: "paygo"}}}
	groups.add(mixed, false)
	if got := subscriptionSubtotal(groups.list()); got != nil {
		t.Errorf("mixed subscription omitted from subtotal: %v", got)
	}
	delete(groups, fundingKey{id: "mixed"})
	src.MeteredEquivalent = nil
	groups.add(row, false)
	if got := subscriptionSubtotal(groups.list()); got != nil {
		t.Errorf("partial coverage reported as total: %v", got)
	}
}

func TestSubscriptionBillingWithholdsIncompleteTotalsIndependently(t *testing.T) {
	var all, first, second billingTotals
	for _, totals := range []*billingTotals{&all, &first} {
		totals.addPlan(meter.Amounts{"USD": 284}, true)
		totals.addPlan(meter.Amounts{"CNY": 5}, true)
	}
	for _, totals := range []*billingTotals{&all, &second} {
		totals.addPlan(nil, true)
		totals.addPlan(meter.Amounts{"USD": 284}, true)
	}
	if all.SubscriptionEstimate != nil || second.SubscriptionEstimate != nil || all.SubscriptionZeroRequests != 4 {
		t.Fatal("partial plan estimate escaped into a total or the call count was lost")
	}
	if first.SubscriptionEstimate["USD"] != 284 || first.SubscriptionEstimate["CNY"] != 5 {
		t.Fatal("an incomplete group suppressed an independent group or mixed currencies")
	}
}
