package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
)

// billing saves the billing settings of the account "a".
func (e priceEnv) billing(settings string) {
	e.t.Helper()
	var body map[string]any
	raw, _ := json.Marshal(e.conn())
	if err := json.Unmarshal(raw, &body); err != nil {
		e.t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(settings), &body); err != nil {
		e.t.Fatal(err)
	}
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", body); code != http.StatusOK {
		e.t.Fatalf("save billing: %d %s", code, raw)
	}
}

func (e priceEnv) rates(revision int, rates string) {
	e.t.Helper()
	limitsRequest(e.t, e.env, "PUT", limitsSettings, "alice", "", fmt.Sprintf(`{"revision":%d,"settings":{"timezone":"UTC","exchange_rates":%s}}`, revision, rates), 200)
}

// One request to a plan account in CNY used to stop every model of a group
// with a limit: neither its cost of zero nor any later sum could be converted.
func TestAPlanInACurrencyWithoutARateBlocksNothing(t *testing.T) {
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	e := newPriceEnv(t)
	e.limitEng()
	e.billing(`{"billing_mode":"subscription_quota","preferred_currency":"CNY","api_key":"fixture"}`)
	approveSubscriptionFor(t, e.g, "a", "bob")
	for range 2 {
		if row := e.call(); row.Microdollars == nil || *row.Microdollars != 0 {
			t.Fatalf("cost of a request in the plan: %+v", row.Microdollars)
		}
	}
	if s := e.directory().Models["pool"]; s.MissingRate != "" {
		t.Errorf("a plan needs a rate for %q", s.MissingRate)
	}

	// The amounts already recorded do not stop a model that has a price.
	in := subscriptionDecision{Action: "revoke", Revision: 1}
	if _, err := e.g.decideSubscription(t.Context(), "a", uint64(e.conn().Revision), in, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	e.billing(`{"billing_mode":"paygo","preferred_currency":""}`)
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"cache_read_microdollars_per_1m":100000}}`, 200)
	if row := e.call(); row.Microdollars == nil || *row.Microdollars <= 0 {
		t.Fatalf("cost of a priced request: %+v", row.Microdollars)
	}
}

func TestAPriceWithoutARateIsAnnounced(t *testing.T) {
	e := newPriceEnv(t)
	e.limitEng()
	missing := func() (string, string) {
		t.Helper()
		d := e.directory()
		return d.Models["pool"].MissingRate, d.of(t, "a", "pool").MissingRate
	}
	expect := func(when, want string) {
		t.Helper()
		if model, provider := missing(); model != want || provider != want {
			t.Errorf("%s: the model needs a rate for %q and its provider for %q, want %q", when, model, provider, want)
		}
	}
	expect("without a price", "")
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000,"cache_read_microdollars_per_1m":1500000}}`, 200)
	expect("a price in CNY without a rate", "CNY")
	if effect := e.directory().Models["pool"].UnpricedEffect; effect != "" {
		t.Errorf("a model with a price is unpriced: %q", effect)
	}
	// This is what the notice is about.
	readActionable(t, limitsResponse(e.env, "POST", "/v1/chat/completions", "", "kb", priceChat), 503, "missing_exchange_rate")

	limitsRequest(t, e.env, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	expect("outside the limits", "")
	limitsRequest(t, e.env, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":1,"quota_exempt":false}`, 200)
	expect("under the limits again", "CNY")

	refs, _ := json.Marshal(routeRefs(t, e.env, "a", "pool"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"enabled":false}`, refs), 200)
	expect("turned off", "")
	refs, _ = json.Marshal(routeRefs(t, e.env, "a", "pool"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"enabled":true}`, refs), 200)
	expect("turned on", "CNY")

	e.rates(0, `{"CNY":0.14}`)
	expect("with a rate", "")
	e.call()
}

// Without the rate only the route in CNY is refused. The upgrade guide names the
// two cases in which the model still answers.
func TestAMissingRateStopsTheRouteAndNotTheModel(t *testing.T) {
	const rateCard = `"rate_card":{"currency":%q,"input_microdollars_per_1m":2000000,"output_microdollars_per_1m":8000000,"cache_read_microdollars_per_1m":40000}`
	setUp := func(t *testing.T) priceEnv {
		e := newPriceEnv(t)
		e.limitEng()
		e.save("{"+fmt.Sprintf(rateCard, "CNY")+"}", 200)
		readActionable(t, limitsResponse(e.env, "POST", "/v1/chat/completions", "", "kb", priceChat), 503, "missing_exchange_rate")
		return e
	}
	t.Run("a model outside the limits", func(t *testing.T) {
		e := setUp(t)
		limitsRequest(t, e.env, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
		if row := e.call(); row.DeploymentID != "a" || !row.QuotaExempt {
			t.Errorf("answered by %q, exempt %t", row.DeploymentID, row.QuotaExempt)
		}
	})
	t.Run("another route needs no rate", func(t *testing.T) {
		e := setUp(t)
		_, hits := addPoolDeployment(t, e.env, "b", chatAPI, 10, cachedReply) // after a, which has 20
		refs, _ := json.Marshal(routeRefs(t, e.env, "b", "pool"))
		limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":{%s}}`, refs, fmt.Sprintf(rateCard, "USD")), 200)
		row := e.call()
		if row.DeploymentID != "b" || row.Currency != "USD" || hits.Load() != 1 || !strings.Contains(row.SkippedJSON, `"deployment_id":"a"`) {
			t.Errorf("answered by %q in %s after %d calls, skipped %s", row.DeploymentID, row.Currency, hits.Load(), row.SkippedJSON)
		}
	})
}

func TestModelListsAllMissingRatesInRouteOrder(t *testing.T) {
	e := priceEnv{limitsFixture(t)}
	e.limitEng()
	price := func(ch Channel, currency string) {
		t.Helper()
		ch.RateCard = &pricing.RateCard{Currency: currency, InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(2_000_000))}
		if _, err := e.g.saveChannel(ch, false); err != nil {
			t.Fatal(err)
		}
	}
	// Priority puts EUR first, regardless of the account names or creation order.
	a, aCalls := addPoolDeployment(t, e.env, "a", chatAPI, 20, cachedReply)
	b, bCalls := addPoolDeployment(t, e.env, "b", chatAPI, 30, cachedReply)
	_, cCalls := addPoolDeployment(t, e.env, "c", chatAPI, 10, cachedReply)
	price(a, "CNY")
	price(b, "EUR")
	limitsRequest(t, e.env, "POST", "/v1/chat/completions", "", "kb", priceChat, 503)
	if aCalls.Load()+bCalls.Load()+cCalls.Load() != 0 {
		t.Fatal("the refused request left the gateway")
	}

	check := func(want ...string) supplierDirectory {
		t.Helper()
		d := e.directory()
		m := d.Models["pool"]
		first := ""
		if len(want) > 0 {
			first = want[0]
		}
		if !slices.Equal(m.MissingRates, want) || m.MissingRate != first {
			t.Errorf("model needs rates for %q, first %q, want %q, first %q", m.MissingRates, m.MissingRate, want, first)
		}
		if m.UnpricedEffect != unpricedSkipped {
			t.Errorf("unpriced provider: got %q, want skipped", m.UnpricedEffect)
		}
		return d
	}
	d := check("EUR", "CNY")
	for id, want := range map[string]string{"a": "CNY", "b": "EUR", "c": ""} {
		if got := d.of(t, id, "pool").MissingRate; got != want {
			t.Errorf("provider %s needs %q, want %q", id, got, want)
		}
	}
	checkPending(t, e.env, "two missing rates and one unpriced route")

	extra, _ := addPoolDeployment(t, e.env, "d", chatAPI, 5, cachedReply)
	price(extra, "EUR")
	check("EUR", "CNY")
	e.rates(0, `{"EUR":1.1}`)
	check("CNY")
	e.rates(1, `{"EUR":1.1,"CNY":0.14}`)
	check()
}

// A limit in the currency of the price needs no rate. The notice, the lists of
// models and the call itself have to agree for every kind of limit.
func TestAMissingRateMattersOnlyToLimitsInAnotherCurrency(t *testing.T) {
	limit := func(currency string) string {
		return fmt.Sprintf(`{"revision":0,"limits":[{"period":"daily","currency":%q,"amount":1000000000}]}`, currency)
	}
	shared := func(currency string) string {
		return fmt.Sprintf(`{"shared_pool_enabled":true,"shared_pool_monthly_micros":1000000000,"shared_pool_currency":%q}`, currency)
	}
	key := func(currency string) string {
		return fmt.Sprintf(`{"name":"capped","sub_budget_micros":1000000000,"sub_budget_currency":%q}`, currency)
	}
	for _, tc := range []struct {
		name                       string
		everyone, group, pool, key string
		personal                   string
		refused                    bool
	}{
		{name: "no limit"},
		{name: "a limit in the same currency", group: limit("CNY")},
		{name: "a limit in USD", group: limit("USD"), refused: true},
		{name: "a default in USD", everyone: limit("USD"), refused: true},
		{name: "a limit in USD that a personal one replaces", group: limit("USD"), personal: limit("CNY")},
		{name: "a shared amount in the same currency", pool: shared("CNY")},
		{name: "a shared amount in USD", pool: shared("USD"), refused: true},
		{name: "a key with an amount in the same currency", key: key("CNY")},
		{name: "a key with an amount in USD", key: key("USD"), refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newPriceEnv(t)
			e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000,"cache_read_microdollars_per_1m":1500000}}`, 200)
			e.rates(0, `{"CNY":0.14}`)                                                                           // an amount in CNY cannot be saved without it
			limitsRequest(t, e.env, "PUT", limitsGroup+"frugal", "alice", "", `{"revision":0,"limits":[]}`, 200) // it has an amount in USD
			secret := "kb"
			for path, body := range map[string]string{
				"/admin/api/limits/everyone": tc.everyone, limitsGroup + "eng": tc.group, limitsMember + "bob": tc.personal, "/admin/api/budget-pools/eng": tc.pool,
			} {
				if body != "" {
					limitsRequest(t, e.env, "PUT", path, "alice", "", body, 200)
				}
			}
			if tc.key != "" {
				var issued struct{ Key string }
				if err := json.Unmarshal(limitsRequest(t, e.env, "POST", "/portal/api/keys", "bob", "", tc.key, 201).Body.Bytes(), &issued); err != nil {
					t.Fatal(err)
				}
				secret = issued.Key
			}
			e.rates(1, `{}`)

			call := limitsResponse(e.env, "POST", "/v1/chat/completions", "", secret, priceChat)
			if tc.refused {
				readActionable(t, call, 503, "missing_exchange_rate")
			} else if call.Code != 200 {
				t.Fatalf("the call: %d %s", call.Code, call.Body)
			}
			want := ""
			if tc.refused {
				want = "CNY"
			}
			d := e.directory()
			if model, provider := d.Models["pool"].MissingRate, d.of(t, "a", "pool").MissingRate; model != want || provider != want {
				t.Errorf("the notice names %q for the model and %q for the provider, want %q", model, provider, want)
			}
			if got := listsPool(t, e.get("/v1/models", "", secret).Body.Bytes(), "data"); got == tc.refused {
				t.Errorf("/v1/models lists the model: %t", got)
			}
			// The console shows what the member can call, not what one key can.
			if got := listsPool(t, e.get("/portal/api/models", "bob", "").Body.Bytes(), "models"); got == (tc.refused && tc.key == "") {
				t.Errorf("/portal/api/models lists the model: %t", got)
			}
		})
	}
}

// When the rates cannot be read, the answer says so. A silent answer would look
// like prices that need nothing.
func TestUnreadableRatesAreNotTakenForNone(t *testing.T) {
	e := newPriceEnv(t)
	e.limitEng()
	unknown := func() bool {
		t.Helper()
		var out struct {
			Unknown bool `json:"missing_rate_unknown"`
		}
		if err := json.Unmarshal(e.get("/admin/api/channels", "alice", "").Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Unknown
	}
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000}}`, 200)
	if unknown() {
		t.Error("the rates can be read, but the answer says otherwise")
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec("DROP TABLE quota_settings"); err != nil {
		t.Fatal(err)
	}
	if !unknown() {
		t.Error("the rates cannot be read, and the answer does not say so")
	}
}

// A member whose groups cannot be read can have a limit in any currency.
func TestUnreadableGroupsLeaveTheMissingRatesOpen(t *testing.T) {
	e := newPriceEnv(t)
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":12000000,"output_microdollars_per_1m":36000000}}`, 200)
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`INSERT INTO principals(id,name,groups_json,created_at,updated_at) VALUES('erin','Erin','{','','')`); err != nil {
		t.Fatal(err)
	}
	var out struct {
		Unknown bool `json:"missing_rate_unknown"`
	}
	if err := json.Unmarshal(e.get("/admin/api/channels", "alice", "").Body.Bytes(), &out); err != nil || !out.Unknown {
		t.Fatalf("the answer does not say that rates could be missing: %v", err)
	}
}
