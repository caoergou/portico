package gateway

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

// One reply costs 2 + 4 = 6 units at the prices of currencyRoute.
const millionTokens = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1000000,"completion_tokens":500000}}`

func currencyRoute(t *testing.T, e *env, name, currency string) *atomic.Int32 {
	t.Helper()
	hits := slotRoute(t, e, name, 1, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, millionTokens) })
	for _, ch := range e.g.channels.snapshot() {
		if ch.ID == name {
			ch.RateCard = &pricing.RateCard{Currency: currency, InputMicrodollarsPer1M: new(int64(2_000_000)), OutputMicrodollarsPer1M: new(int64(8_000_000))}
			if _, err := e.g.saveChannel(ch, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	return hits
}

func currencyChat(model string) string {
	return `{"model":"` + model + `","max_tokens":10,"messages":[{"role":"user","content":"test"}]}`
}

func setRates(t *testing.T, e *env, revision int, rates, display string) {
	t.Helper()
	setRatesInZone(t, e, revision, rates, display, "UTC")
}

func setRatesInZone(t *testing.T, e *env, revision int, rates, display, zone string) {
	t.Helper()
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", fmt.Sprintf(`{"revision":%d,"settings":{"timezone":%q,"exchange_rates":%s,"display_currency":%q}}`, revision, zone, rates, display), 200)
}

func checkSettled(t *testing.T, ev meter.LedgerEvent, currency string, micros int64, native string, nativeMicros, bps int64) {
	t.Helper()
	if ev.CostPending || ev.Microdollars == nil || *ev.Microdollars != micros || ev.Currency != currency || ev.SettledCostMicros != micros ||
		ev.NativeCurrency != native || ev.NativeCostMicros != nativeMicros || ev.FXRateBps != bps {
		t.Fatalf("settled %v %s (%d), native %d %s at %d, pending %t", ev.Microdollars, ev.Currency, ev.SettledCostMicros, ev.NativeCostMicros, ev.NativeCurrency, ev.FXRateBps, ev.CostPending)
	}
}

func TestCNYPriceKeepsItsAmountAndTheRateInForce(t *testing.T) {
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, true)
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	currencyRoute(t, e, "alpha", "CNY")
	key, _, err := e.g.Access.CreateKey("bob", "currency")
	if err != nil {
		t.Fatal(err)
	}
	// Five decimals: the recorded rate rounds to four, the settled amount must not.
	setRates(t, e, 0, `{"CNY":0.13895}`, "CNY")
	first := limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, currencyChat("alpha"), 200)
	before := limitsLedgerEvent(t, e, first)
	checkSettled(t, before, "USD", 833_700, "CNY", 6_000_000, 1390)
	var dims []meter.Dim
	if err := json.Unmarshal([]byte(before.DimsJSON), &dims); err != nil || len(dims) != 2 {
		t.Fatalf("dims: %s %v", before.DimsJSON, err)
	}
	var sum float64
	for _, d := range dims {
		if d.Currency != "USD" {
			t.Fatalf("a dimension kept another currency than the total: %+v", d)
		}
		sum += d.Cost
	}
	if math.Abs(sum-0.8337) > 1e-9 {
		t.Fatalf("dimensions add up to %v", sum)
	}

	setRates(t, e, 1, `{"CNY":0.2}`, "CNY")
	second := limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, currencyChat("alpha"), 200)
	checkSettled(t, limitsLedgerEvent(t, e, second), "USD", 1_200_000, "CNY", 6_000_000, 2000)
	if after := limitsLedgerEvent(t, e, first); !reflect.DeepEqual(after, before) {
		t.Fatalf("a new rate changed a settled row:\n%+v\n%+v", before, after)
	}

	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, _, _ := newVaultTestEnv(t, dir, true)
	if err := restarted.g.Ledger.AttachStore(restarted.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	if after := limitsLedgerEvent(t, restarted, first); !reflect.DeepEqual(after, before) {
		t.Fatalf("restart changed a settled row:\n%+v\n%+v", before, after)
	}
	got := limitsRequest(t, restarted, "GET", limitsSettings, "alice", "", "", 200).Body.String()
	if !strings.Contains(got, `"CNY": 0.2`) || !strings.Contains(got, `"display_currency": "CNY"`) {
		t.Fatalf("restart lost the settings: %s", got)
	}
}

func TestCNYPriceWithoutARate(t *testing.T) {
	e := limitsFixture(t)
	hits := currencyRoute(t, e, "alpha", "CNY")
	// No limit: the amount is known in its own currency only.
	open := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 200)
	checkSettled(t, limitsLedgerEvent(t, e, open), "CNY", 6_000_000, "CNY", 6_000_000, 10000)

	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":100000000}]}`, 200)
	refused := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 503)
	readActionable(t, refused, 503, "missing_exchange_rate")
	if hits.Load() != 1 {
		t.Fatalf("a refused request reached the supplier: %d", hits.Load())
	}
}

func TestCNYLimitCountsTheOriginalAmount(t *testing.T) {
	e := limitsFixture(t)
	currencyRoute(t, e, "alpha", "CNY")
	setRates(t, e, 0, `{"CNY":0.14}`, "USD")
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"CNY","amount":11000000}]}`, 200)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 200)
	// Converting 0.84 USD back at the new rate would count 0.84 CNY instead of 6.
	setRates(t, e, 1, `{"CNY":1}`, "USD")
	if m := readLimitsMember(t, e, "kb", ""); len(m.Limits) != 1 || m.Limits[0].Spent == nil || *m.Limits[0].Spent != 6_000_000 {
		t.Fatalf("spent: %+v", m.Limits)
	}
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 200)
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 402)
	readActionable(t, w, 402, "budget_exhausted")
}

func TestMixedCurrenciesAreNeverSummed(t *testing.T) {
	e := limitsFixture(t)
	currencyRoute(t, e, "alpha", "CNY")
	currencyRoute(t, e, "beta", "USD")
	send := func(model string) {
		t.Helper()
		limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat(model), 200)
	}
	check := func(want map[string]float64) {
		t.Helper()
		got, err := e.g.Ledger.MonthlySpend("bob", time.Now().UTC().Format("2006-01"))
		if err != nil || len(got.Cost) != len(want) {
			t.Fatalf("cost %+v, want %v (%v)", got, want, err)
		}
		for currency, amount := range want {
			if math.Abs(got.Cost[currency]-amount) > 1e-9 {
				t.Fatalf("cost %+v, want %v", got, want)
			}
		}
	}
	send("alpha")
	send("beta")
	check(map[string]float64{"CNY": 6, "USD": 6})
	setRates(t, e, 0, `{"CNY":0.5}`, "USD")
	send("alpha")
	check(map[string]float64{"CNY": 6, "USD": 9})
}

func TestExportShowsOriginalAndSettledCurrency(t *testing.T) {
	e := limitsFixture(t)
	currencyRoute(t, e, "alpha", "CNY")
	currencyRoute(t, e, "beta", "USD")
	unconverted := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 200)
	setRates(t, e, 0, `{"CNY":0.14}`, "CNY")
	cny := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 200)
	usd := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("beta"), 200)
	raw := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv", "alice", "", "", 200).Body.String()
	records, err := csv.NewReader(strings.NewReader(raw)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	cols := indexCSVColumns(records[0])
	for id, want := range map[string][5]string{
		unconverted.Header().Get("X-Tollarch-Request-Id"): {"6.000000", "CNY", "6.000000", "CNY", "1.0000"},
		cny.Header().Get("X-Tollarch-Request-Id"):         {"0.840000", "USD", "6.000000", "CNY", "0.1400"},
		usd.Header().Get("X-Tollarch-Request-Id"):         {"6.000000", "USD", "6.000000", "USD", "1.0000"},
	} {
		var got [5]string
		for _, r := range records[1:] {
			if r[cols["x_tollarch_request_id"]] == id {
				got = [5]string{r[cols["BilledCost"]], r[cols["BillingCurrency"]], r[cols["x_tollarch_native_cost"]], r[cols["x_tollarch_native_currency"]], r[cols["x_tollarch_fx_rate"]]}
			}
		}
		if got != want {
			t.Errorf("%s: got %v, want %v", id, got, want)
		}
	}
}

func TestDisplayCurrencySetting(t *testing.T) {
	e := limitsFixture(t)
	me := func() displayCurrency {
		t.Helper()
		var body struct{ Currency displayCurrency }
		w := limitsResponse(e, "GET", "/portal/api/me", "bob", "", "")
		if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != 200 || err != nil {
			t.Fatal(err)
		}
		return body.Currency
	}
	if got := me(); got.Display != "USD" || len(got.Rates) != 0 {
		t.Fatalf("default: %+v", got)
	}
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{},"display_currency":"CNY"}}`, 400)
	saved := limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14},"display_currency":"CNY"}}`, 200)
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: saved.Header().Get("X-Tollarch-Request-Id")})
	if err != nil || len(events) != 1 || !reflect.DeepEqual(events[0].Changes, []access.AuditChange{
		{Field: "exchange_rates", To: "CNY 0.14"}, {Field: "display_currency", From: "USD", To: "CNY"}}) {
		t.Fatalf("audit: %+v %v", events, err)
	}
	if got := me(); got.Display != "CNY" || got.Rates["CNY"] != 0.14 {
		t.Fatalf("saved: %+v", got)
	}
	// A client that does not know the field keeps the saved value.
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":1,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.15}}}`, 200)
	if got := me(); got.Display != "CNY" || got.Rates["CNY"] != 0.15 {
		t.Fatalf("kept: %+v", got)
	}
}

func TestToolAndSharedPoolNativeCurrency(t *testing.T) {
	e := limitsFixture(t)
	e.g.experimentalCapabilityHub.Store(true)
	currencyRoute(t, e, "alpha", "CNY")
	setRates(t, e, 0, `{"CNY":0.14}`, "CNY")

	// 1. Save a 13.50 CNY shared group pool on eng (bob's group); change rate to 0.125 and verify it still reads 13.50 CNY.
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "",
		`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":13500000,"shared_pool_currency":"CNY"}`, 200)
	setRates(t, e, 1, `{"CNY":0.125}`, "CNY")

	poolRec := limitsRequest(t, e, "GET", "/admin/api/budget-pools/eng", "alice", "", "", 200)
	var pool struct {
		SharedPoolMonthlyMicros int64  `json:"shared_pool_monthly_micros"`
		SharedPoolCurrency      string `json:"shared_pool_currency"`
		SpentMonthlyMicros      *int64 `json:"spent_monthly_micros"`
	}
	if err := json.Unmarshal(poolRec.Body.Bytes(), &pool); err != nil {
		t.Fatal(err)
	}
	if pool.SharedPoolMonthlyMicros != 13_500_000 || pool.SharedPoolCurrency != "CNY" {
		t.Fatalf("shared pool after rate change = %+v, want 13500000 CNY", pool)
	}

	// 2. Create a personal key with a 5.50 CNY sub-limit. First call (small pre-egress bound, settles 6 CNY @ 0.125 = 0.75 USD) succeeds.
	// Changing CNY rate to 0.50 would make 0.75 USD look like 1.50 CNY if converted back; keeping native 6.00 CNY exhausts 5.50 CNY -> 402!
	var keyResp struct {
		Key string `json:"key"`
	}
	wKey := limitsRequest(t, e, "POST", "/portal/api/keys", "bob", "",
		`{"name":"cny-cap","sub_budget_micros":5500000,"sub_budget_currency":"CNY"}`, 201)
	if err := json.Unmarshal(wKey.Body.Bytes(), &keyResp); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", keyResp.Key, currencyChat("alpha"), 200)
	setRates(t, e, 2, `{"CNY":0.5}`, "CNY")
	wKeyExhausted := limitsRequest(t, e, "POST", "/v1/chat/completions", "", keyResp.Key, currencyChat("alpha"), 402)
	readActionable(t, wKeyExhausted, 402, "budget_exhausted")

	// 3. Price a foreign-currency tool call via g.finish: settles to USD at active rate (0.5) while keeping native 2 CNY cost & rate.
	toolManifest := &manifest.Manifest{
		ID:   "image-cny",
		Kind: manifest.KindTool,
		Name: "CNY Image Tool",
		Meter: []manifest.MeterDim{{
			Dim:   "output_image",
			Price: manifest.Price{Currency: "CNY", PerUnit: 2.0},
		}},
	}
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	call := &Call{RequestID: "req-cny-tool-1", Principal: p, Capability: "tool:image-generation", Started: time.Now().UTC()}
	e.g.finish(context.Background(), call, toolManifest, "", map[string]float64{"output_image": 1}, nil)
	e.g.Bus.Wait()

	events, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: "req-cny-tool-1"})
	if err != nil || len(events) != 1 {
		t.Fatalf("QueryHistory tool row = (%+v, %v)", events, err)
	}
	ev := events[0]
	checkSettled(t, ev, "USD", 1_000_000, "CNY", 2_000_000, 5000)

	// Shared group pool now has 6 CNY (model) + 2 CNY (tool) = 8,000,000 CNY micros spent out of 13,500,000 CNY!
	poolRec2 := limitsRequest(t, e, "GET", "/admin/api/budget-pools/eng", "alice", "", "", 200)
	if err := json.Unmarshal(poolRec2.Body.Bytes(), &pool); err != nil {
		t.Fatal(err)
	}
	if pool.SpentMonthlyMicros == nil || *pool.SpentMonthlyMicros != 8_000_000 {
		t.Fatalf("shared pool spent_monthly_micros = %v, want 8000000 CNY micros", pool.SpentMonthlyMicros)
	}
	var portalLimits struct {
		Limits []portalSpendLimit `json:"limits"`
	}
	wPortal := limitsRequest(t, e, "GET", "/portal/api/me/limits", "bob", "", "", 200)
	if err := json.Unmarshal(wPortal.Body.Bytes(), &portalLimits); err != nil {
		t.Fatal(err)
	}
	if len(portalLimits.Limits) != 1 || portalLimits.Limits[0].Layer != "group_pool" || portalLimits.Limits[0].Currency != "CNY" ||
		portalLimits.Limits[0].Spent == nil || *portalLimits.Limits[0].Spent != 8_000_000 {
		t.Fatalf("portal group_pool limit = %+v", portalLimits.Limits)
	}

	// One more 6 CNY model call on unrestricted key kb pushes shared pool to 14 CNY >= 13.50 CNY, so the next call returns 402!
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 200)
	wPoolExhausted := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"), 402)
	readActionable(t, wPoolExhausted, 402, "budget_exhausted")

	// Raising shared pool to 30 CNY and removing CNY rate while calling a USD route fails closed with 503 missing_exchange_rate.
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "",
		`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":30000000,"shared_pool_currency":"CNY"}`, 200)
	currencyRoute(t, e, "beta", "USD")
	setRates(t, e, 3, `{}`, "USD")
	wMissingRate := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", currencyChat("beta"), 503)
	readActionable(t, wMissingRate, 503, "missing_exchange_rate")

	// Unconfigured foreign-currency tool call stays in its own native currency (EUR) without a rate.
	eurTool := &manifest.Manifest{
		ID:   "search-eur",
		Kind: manifest.KindTool,
		Name: "EUR Search Tool",
		Meter: []manifest.MeterDim{{
			Dim:   "call",
			Price: manifest.Price{Currency: "EUR", PerUnit: 0.25},
		}},
	}
	callEUR := &Call{RequestID: "req-eur-tool-1", Principal: p, Capability: "tool:web-search", Started: time.Now().UTC()}
	e.g.finish(context.Background(), callEUR, eurTool, "", map[string]float64{"call": 1}, nil)
	e.g.Bus.Wait()
	eurEvents, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: "req-eur-tool-1"})
	if err != nil || len(eurEvents) != 1 {
		t.Fatalf("QueryHistory EUR tool row = (%+v, %v)", eurEvents, err)
	}
	checkSettled(t, eurEvents[0], "EUR", 250_000, "EUR", 250_000, 10000)
}

func TestFullPortalCNYDisplayCurrencyAcceptance(t *testing.T) {
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, true)
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	setRates(t, e, 0, `{"CNY":0.14}`, "CNY")

	// 1. Configure a provider account whose default rate_card uses CNY, with a route inheriting it (no per-route RateCard).
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, millionTokens) }))
	t.Cleanup(up.Close)
	t.Setenv("TOLLARCH_CHANNEL_KEY_QWEN_CN", "sk-test-cny-123456")
	makeConn := func(rev, depRev int, enabled bool) string {
		return fmt.Sprintf(`{
			"id":"qwen-cn","revision":%d,"name":"Qwen CN","provider":"custom","base_url":%q,"credential_env":"TOLLARCH_CHANNEL_KEY_QWEN_CN",
			"default_groups":["eng"],"weight":1,
			"rate_card":{"currency":"CNY","input_microdollars_per_1m":2000000,"output_microdollars_per_1m":8000000},
			"deployments":[{"id":"qwen-plus-chat","revision":%d,"name":"Qwen Plus","protocol":"openai-chat","public_model":"qwen-plus","upstream_model":"qwen-plus","priority":10,"enabled":%t}]
		}`, rev, up.URL, depRev, enabled)
	}
	limitsRequest(t, e, "POST", "/admin/api/connections", "alice", "", makeConn(0, 0, false), 201)
	limitsRequest(t, e, "PUT", "/admin/api/connections/qwen-cn", "alice", "", makeConn(1, 1, true), 200)

	// 2. Enter limits in CNY across all three layers: member (300 CNY), shared group pool (2000 CNY), and personal key (300 CNY).
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "",
		`{"revision":0,"limits":[{"period":"monthly","currency":"CNY","amount":300000000}]}`, 200)
	limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "",
		`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":2000000000,"shared_pool_currency":"CNY"}`, 200)
	var issued struct {
		ID  string `json:"id"`
		Key string `json:"key"`
	}
	wKey := limitsRequest(t, e, "POST", "/portal/api/keys", "bob", "",
		`{"name":"ci-cny-bot","sub_budget_micros":300000000,"sub_budget_currency":"CNY"}`, 201)
	if err := json.Unmarshal(wKey.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}

	// 3. Dispatch a model request (6 CNY @ 0.14 = 0.84 USD) and a CNY image tool call (2 CNY @ 0.14 = 0.28 USD).
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", issued.Key, currencyChat("qwen-plus"), 200)
	imgTool := &manifest.Manifest{
		ID:   "wanx-img",
		Kind: manifest.KindTool,
		Name: "Wanx Image",
		Meter: []manifest.MeterDim{{
			Dim:   "output_image",
			Price: manifest.Price{Currency: "CNY", PerUnit: 2.0},
		}},
	}
	principal, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	e.g.finish(context.Background(), &Call{
		RequestID:  "req-cny-acceptance-img",
		Principal:  principal,
		Capability: "tool:wanx-img",
		Started:    time.Now().UTC(),
	}, imgTool, "", map[string]float64{"output_image": 1}, nil)
	e.g.Bus.Wait()

	// 4. Change the exchange rate from 0.14 to 0.125: every CNY limit must still read 300 CNY / 2000 CNY, and spent meters must count 8 CNY!
	setRates(t, e, 1, `{"CNY":0.125}`, "CNY")

	// Verify /portal/api/me
	var me struct {
		Currency displayCurrency `json:"currency"`
	}
	wMe := limitsResponse(e, "GET", "/portal/api/me", "bob", "", "")
	if wMe.Code != 200 {
		t.Fatalf("GET /portal/api/me: %d %s", wMe.Code, wMe.Body.String())
	}
	if err := json.Unmarshal(wMe.Body.Bytes(), &me); err != nil {
		t.Fatal(err)
	}
	if me.Currency.Display != "CNY" || me.Currency.Rates["CNY"] != 0.125 {
		t.Fatalf("/portal/api/me currency = %+v", me.Currency)
	}

	// Verify /portal/api/keys keeps 300 CNY after FX change
	var keysResp struct {
		Keys []struct {
			Name              string `json:"name"`
			SubBudgetMicros   *int64 `json:"sub_budget_micros"`
			SubBudgetCurrency string `json:"sub_budget_currency"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(limitsRequest(t, e, "GET", "/portal/api/keys", "bob", "", "", 200).Body.Bytes(), &keysResp); err != nil {
		t.Fatal(err)
	}
	foundKey := false
	for _, k := range keysResp.Keys {
		if k.Name == "ci-cny-bot" {
			foundKey = true
			if k.SubBudgetMicros == nil || *k.SubBudgetMicros != 300_000_000 || k.SubBudgetCurrency != "CNY" {
				t.Fatalf("personal key drifted after FX change: %+v", k)
			}
		}
	}
	if !foundKey {
		t.Fatalf("ci-cny-bot missing from /portal/api/keys: %+v", keysResp.Keys)
	}

	// Verify /portal/api/me/limits & /admin/api/budget-pools keep 300 CNY and 2000 CNY with 8 CNY spent
	var myLimits struct {
		Limits []portalSpendLimit `json:"limits"`
	}
	if err := json.Unmarshal(limitsRequest(t, e, "GET", "/portal/api/me/limits", "bob", "", "", 200).Body.Bytes(), &myLimits); err != nil {
		t.Fatal(err)
	}
	if len(myLimits.Limits) < 2 {
		t.Fatalf("expected person + group_pool limits, got %+v", myLimits.Limits)
	}
	for _, lim := range myLimits.Limits {
		if lim.Currency != "CNY" || lim.Spent == nil || *lim.Spent != 8_000_000 {
			t.Fatalf("limit %+v did not preserve CNY currency and 8 CNY spend", lim)
		}
		if lim.Layer == "person" && lim.Limit != 300_000_000 {
			t.Fatalf("person limit drifted: %+v", lim)
		}
		if lim.Layer == "group_pool" && lim.Limit != 2_000_000_000 {
			t.Fatalf("group_pool limit drifted: %+v", lim)
		}
	}

	// Verify /admin/api/connections & /admin/api/channels preserve CNY account default price inheritance
	var chResp struct {
		RouteStats map[string]struct {
			Price *struct {
				Currency string  `json:"currency"`
				Source   string  `json:"source"`
				Input    float64 `json:"input"`
				Output   float64 `json:"output"`
			} `json:"price"`
		} `json:"route_stats"`
	}
	wCh := limitsResponse(e, "GET", "/admin/api/channels", "alice", "", "")
	if wCh.Code != 200 {
		t.Fatalf("GET /admin/api/channels: %d %s", wCh.Code, wCh.Body.String())
	}
	if err := json.Unmarshal(wCh.Body.Bytes(), &chResp); err != nil {
		t.Fatal(err)
	}
	rp := chResp.RouteStats["qwen-plus-chat"].Price
	if rp == nil || rp.Currency != "CNY" || rp.Input != 2 || rp.Output != 8 {
		t.Fatalf("route did not inherit CNY account default rate_card: %+v", rp)
	}

	// Verify /admin/api/overview & /portal/api/usage/daily include settled model + CNY tool spend (0.84 + 0.28 = 1.12 USD -> 8.96 CNY at 0.125) with no unconverted currency remainder
	var ov struct {
		Cost map[string]float64 `json:"cost"`
	}
	wOv := limitsResponse(e, "GET", "/admin/api/overview", "alice", "", "")
	if wOv.Code != 200 {
		t.Fatalf("GET /admin/api/overview: %d %s", wOv.Code, wOv.Body.String())
	}
	if err := json.Unmarshal(wOv.Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Cost) != 1 || math.Abs(ov.Cost["USD"]-1.12) > 1e-9 {
		t.Fatalf("overview cost = %+v, want {USD: 1.12} (including settled CNY tool call)", ov.Cost)
	}
}

func TestHeldAttemptKeepsExchangeRate(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		first, next         int64
	}{
		{"rise", "0.14", "0.28", 840_000, 1_680_000},
		{"fall", "0.28", "0.14", 1_680_000, 840_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			started, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			slotRoute(t, e, "alpha", 1, func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					close(started)
					select {
					case <-release:
					case <-r.Context().Done():
						return
					}
				}
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":10}}`)
			})
			// Ten output tokens at the requested cap cost exactly six CNY.
			var ch Channel
			for _, c := range e.g.channels.snapshot() {
				if c.ID == "alpha" {
					ch = c
				}
			}
			ch.RateCard = &pricing.RateCard{Currency: "CNY", InputMicrodollarsPer1M: new(int64), OutputMicrodollarsPer1M: new(int64(600_000_000_000))}
			if _, err := e.g.saveChannel(ch, false); err != nil {
				t.Fatal(err)
			}
			setRates(t, e, 0, `{"CNY":`+tc.before+`}`, "USD")
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":2000000}]}`, 200)
			result := make(chan *httptest.ResponseRecorder, 1)
			send := func() *httptest.ResponseRecorder {
				return limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", currencyChat("alpha"))
			}
			go func() { result <- send() }()
			func() {
				defer close(release)
				select {
				case <-started:
				case w := <-result:
					t.Fatalf("no provider call: status %d", w.Code)
				case <-time.After(10 * time.Second):
					t.Fatal("provider was not reached")
				}
				checkHold := func() {
					t.Helper()
					if l := readLimitsMember(t, e, "kb", "").Limits[0]; l.Held == nil || *l.Held != tc.first {
						if l.Held == nil {
							t.Fatal("missing held amount")
						}
						t.Fatalf("want %d USD micros held, got %d", tc.first, *l.Held)
					}
				}
				checkHold()
				setRates(t, e, 1, `{"CNY":`+tc.after+`}`, "USD")
				checkHold()
				if w := send(); w.Code != 402 || calls.Load() != 1 {
					t.Fatalf("overlapping call: status %d, calls %d", w.Code, calls.Load())
				}
			}()
			w := <-result
			checkSettled(t, limitsLedgerEvent(t, e, w), "USD", tc.first, "CNY", 6_000_000, tc.first/600)
			if l := readLimitsMember(t, e, "kb", "").Limits[0]; l.Spent == nil || *l.Spent != tc.first || l.Held == nil || *l.Held != 0 {
				t.Fatalf("unexpected USD limit after settlement: %+v", l)
			}
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":3000000}]}`, 200)
			checkSettled(t, limitsLedgerEvent(t, e, send()), "USD", tc.next, "CNY", 6_000_000, tc.next/600)
		})
	}
}
