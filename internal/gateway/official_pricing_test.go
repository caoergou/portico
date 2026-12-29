package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/pricing"
	"github.com/caoergou/portico/internal/provider"
)

const (
	yuanTerms   = `{"cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`
	previewPage = "/admin/api/connections/a/official-pricing/preview"
)

// newTermsEnv has one account of a reseller that sells a model of a maker. A
// limit and an exchange rate are in force.
func newTermsEnv(t *testing.T) priceEnv {
	t.Helper()
	e := newOfficialEnv(t)
	e.rates(0, `{"CNY":0.14}`)
	e.save(`{"upstream_model":"gpt-x"}`, 200)
	return e
}

// newTermsEnvWith has the answers of reply in place of cachedReply.
func newTermsEnvWith(t *testing.T, reply http.HandlerFunc) priceEnv {
	t.Helper()
	e := priceEnv{limitsFixture(t)}
	addPoolDeployment(t, e.env, "a", chatAPI, 20, reply)
	e.g.Catalog = upgradeCatalog()
	e.limitEng()
	e.rates(0, `{"CNY":0.14}`)
	e.save(`{"upstream_model":"gpt-x"}`, 200)
	return e
}

func (e priceEnv) preview(body string, want int) officialPricingPreview {
	e.t.Helper()
	body = strings.Replace(body, "{", fmt.Sprintf(`{"revision":%d,`, e.conn().Revision), 1)
	w := limitsRequest(e.t, e.env, "POST", previewPage, "alice", "", body, want)
	var out officialPricingPreview
	if want == 200 {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			e.t.Fatal(err)
		}
	}
	return out
}

func (e priceEnv) native(row meter.LedgerEvent, source string, micros int64) {
	e.t.Helper()
	if row.CostPending || row.PriceSource != source || row.NativeCurrency != "CNY" || row.NativeCostMicros != micros {
		e.t.Fatalf("request: %+v", row)
	}
}

// Off, an account has the prices, the sources and the refusals it always had.
func TestOfficialPricingIsOffByDefault(t *testing.T) {
	e := newTermsEnv(t)
	e.billing(`{"cost_factor_bps":9000}`)
	if s := e.supplier(); !s.Unpriced || s.UnpricedEffect != unpricedRefused || len(s.OfficialOffers) != 1 || e.adminPrice() != nil {
		t.Fatalf("priced without the setting: %+v", s)
	}
	e.refused()
	if body := e.get("/admin/api/connections", "alice", "").Body.String(); strings.Contains(body, "official_pricing") {
		t.Fatalf("an account without the setting names it: %s", body)
	}
	e.confirm(e.supplier().ConnectionRevision, routeRefs(t, e.env, "a", "pool"), 200)
	if row := e.call(); row.PriceSource != "official:openai" || row.NativeCurrency == "CNY" || *row.Microdollars != 2_700+1_080+360 {
		t.Fatalf("a chosen official price changed: %+v", row)
	}
}

func TestOfficialPricingPricesAMatchedModel(t *testing.T) {
	e := newTermsEnv(t)
	p := e.preview(yuanTerms, 200)
	if len(p.Models) != 1 || p.Models[0].Result != pricingOfficial || p.Models[0].Before != nil || *p.Models[0].Price.Input != 19.44 || p.MissingRate != "" {
		t.Fatalf("preview: %+v", p)
	}
	e.refused() // a preview saves nothing

	e.billing(yuanTerms)
	price := e.adminPrice()
	if price == nil || price.Source != "official" || price.List.ID != "openai" || price.BaseModel != "gpt-x" || price.Currency != "CNY" ||
		*price.OfficialPricing.ListPrice.Input != 3 || *price.OfficialPricing.ListPrice.Output != 4 || *price.OfficialPricing.ListPrice.CacheRead != 0.3 || price.OfficialPricing.From != "USD" ||
		*price.Input != 19.44 || *price.Output != 25.92 || *price.CacheRead != 1.944 || *price.CostFactorBPS != 9000 || price.OfficialPricing.RateMicros != 7_200_000 {
		t.Fatalf("price: %+v", price)
	}
	if got, _ := json.Marshal(p.Models[0].Price); string(got) != func() string { b, _ := json.Marshal(price); return string(b) }() {
		t.Fatalf("the preview showed %s", got)
	}
	// 1,000 input, 4,000 cached and 100 output tokens
	row := e.call()
	e.native(row, "official:openai", 19_440+7_776+2_592)
	if *row.Microdollars != 4_173 {
		t.Fatalf("in USD: %d", *row.Microdollars)
	}
	// A member sees the amounts of the account, not a claim that the maker publishes them.
	if card := portalPriceTestCard(t, e.env, "ka", "pool")["price"].(map[string]any); card["currency"] != "CNY" || card["input"] != 19.44 || card["official"] != nil || card["list"] != nil {
		t.Fatalf("member price: %+v", card)
	}

	// Off again, nothing of it stays.
	e.billing(`{"official_pricing":null}`)
	if e.adminPrice() != nil {
		t.Fatal("the price outlived the setting")
	}
	e.refused()
}

func TestOfficialPricingUsesTheLongContextPrice(t *testing.T) {
	e := newTermsEnv(t)
	long := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":240000,"completion_tokens":100}}`)
	}
	addPoolDeployment(t, e.env, "b", chatAPI, 90, long)
	refs, _ := json.Marshal(routeRefs(t, e.env, "b", "pool"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":{"upstream_model":"gpt-x"}}`, refs), 200)
	c, _ := e.g.findConnection("b")
	c.CostFactorBPS, c.OfficialPricing = new(int64(10_000)), &pricing.OfficialTerms{Currency: "CNY", RateMicros: 7_000_000}
	if _, err := e.g.saveConnection(c, false); err != nil {
		t.Fatal(err)
	}
	e.native(e.call(), "official:openai", 240_000*42+100*56)
}

func TestOfficialPricingIgnoresTheHours(t *testing.T) {
	e := newTermsEnv(t)
	m := priced("deepseek-v9", 2, 4)
	m.Cache = new(0.2)
	now := time.Now().UTC()
	// Peak hours are on another day, so every call of this test is off-peak.
	m.OffPeak = &catalog.OffPeakSchedule{InputBps: 5_000, OutputBps: 2_500,
		Peak: []catalog.PeakHours{{Days: []string{strings.ToLower(now.AddDate(0, 0, 3).Format("Mon"))}, StartMinuteUTC: 60, EndMinuteUTC: 120}}}
	e.g.Catalog.SetModels("deepseek", m)
	e.save(`{"upstream_model":"deepseek-v9"}`, 200)
	e.billing(`{"cost_factor_bps":10000,"official_pricing":{"currency":"CNY","rate_micros":7000000}}`)
	if p := e.adminPrice(); *p.Input != 14 || *p.Output != 28 {
		t.Fatalf("the page shows the peak price: %+v", p)
	}
	e.native(e.call(), "official:deepseek", 1_000*14+4_000*14/10+100*28)
	if s := e.supplier(); !s.OfficialOffers[0].PeakOnly {
		t.Fatal("an offer does not say that the hours do not count")
	}
}

// The preview and the save build the account in one place. Whatever the draft changes,
// the prices shown are the prices saved.
func TestOfficialPricingPreviewIsWhatIsSaved(t *testing.T) {
	e := newTermsEnv(t)
	shown := func(body string) (string, officialPricingModel) {
		t.Helper()
		m := e.preview(body, 200).Models[0]
		raw, _ := json.Marshal(m.Price)
		return string(raw), m
	}
	for _, tc := range []struct{ saved, draft, result string }{
		{`{"billing_mode":"free_pool"}`, `{"billing_mode":"paygo","cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`, pricingOfficial},
		{`{"billing_mode":"paygo"}`, `{"billing_mode":"free_pool","cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`, pricingOther},
		{`{"billing_mode":"paygo","official_pricing":null,"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":1000000}}`,
			`{"cost_factor_bps":8000,"official_pricing":{"currency":"CNY","rate_micros":7000000}}`, pricingOfficial},
		{`{}`, `{"cost_factor_bps":7000}`, pricingOfficial}, // the saved terms stay
	} {
		e.billing(tc.saved)
		price, m := shown(tc.draft)
		if m.Result != tc.result {
			t.Errorf("%s: %+v", tc.draft, m)
		}
		if tc.result == pricingOther && (m.Price.Source != "plan" || *m.Price.Input != 0) {
			t.Errorf("a plan: %+v", m.Price)
		}
		e.billing(tc.draft)
		if saved, _ := json.Marshal(e.adminPrice()); string(saved) != price {
			t.Errorf("%s: showed %s, saved %s", tc.draft, price, saved)
		}
	}
	// A provider that is left out follows the address, as in a save.
	e.preview(`{"base_url":"https://api.openai.com/v1",`+yuanTerms[1:], 200)
	// What a save refuses, the preview refuses.
	e.preview(`{"billing_mode":"other",`+yuanTerms[1:], 400)
	e.preview(`{"base_url":"nonsense",`+yuanTerms[1:], 400)
}

// A model that is not saved yet has the price that it gets once it is added.
func TestOfficialPricingPreviewOfAModelToAdd(t *testing.T) {
	e := newTermsEnv(t)
	e.billing(yuanTerms)
	p := e.preview(`{"models":["gpt-x-1017","gpt-y",{"upstream_model":"ep-1","base_model":"openai/gpt-x"},"house-model"]}`, 200)
	var got []string
	for _, m := range p.Models {
		row := m.Model + " " + m.Result
		if m.Price != nil {
			row += fmt.Sprint(" ", *m.Price.Input, " ", m.Price.Currency, " from ", m.Price.OfficialPricing.From)
		}
		got = append(got, row)
	}
	if want := []string{"gpt-x-1017 confirm", "gpt-y official 6.3 CNY from CNY", "ep-1 official 19.44 CNY from USD", "house-model unmatched"}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if n := len(e.conn().Deployments); n != 1 {
		t.Fatalf("a preview added models: %d", n)
	}
	e.preview(`{"models":["a b"]}`, 400)
	e.save(`{"upstream_model":"gpt-y"}`, 200)
	if price := e.adminPrice(); *price.Input != 6.3 || price.OfficialPricing.From != "CNY" {
		t.Fatalf("saved: %+v", price)
	}
	// 1,000 input, 4,000 cached and 100 output tokens at 7, 1 and 14 CNY, times 0.9
	e.native(e.call(), "official:openai", 6_300+3_600+1_260)
}

// Two formats of one model can have two prices. The preview has a line for each route
// that a save writes, with the price that this route then has.
func TestOfficialPricingPreviewHasALineForEachRoute(t *testing.T) {
	e := newTermsEnv(t)
	c := e.conn()
	c.Deployments = append(c.Deployments, Deployment{ID: "a-messages", Name: "a", Protocol: string(messagesAPI), PublicModel: "pool", UpstreamModel: "gpt-x", BasePath: "/anthropic"})
	c, err := e.g.saveConnection(c, false)
	if err != nil {
		t.Fatal(err)
	}
	c.Deployments[0].RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(33_000_000)), OutputMicrodollarsPer1M: new(int64(44_000_000))}
	if _, err := e.g.saveConnection(c, false); err != nil {
		t.Fatal(err)
	}
	line := func(protocol, result string, p *adminModelPrice) string {
		return fmt.Sprint(protocol, " ", result, " ", *p.Input, " ", p.Currency)
	}
	var shown, saved []string
	for _, m := range e.preview(yuanTerms, 200).Models {
		shown = append(shown, m.RouteID+" "+line(m.Protocol, m.Result, m.Price))
	}
	if want := []string{"a openai-chat own 33 USD", "a-messages anthropic official 19.44 CNY"}; !slices.Equal(shown, want) {
		t.Fatalf("preview %q, want %q", shown, want)
	}
	e.billing(yuanTerms)
	for _, id := range []string{"a", "a-messages"} {
		ch, _ := e.g.findChannel(id)
		p, result := e.g.resolveAdminModelPrice(ch, ""), pricingOfficial
		if p.Source == "rate_card" {
			result = pricingOwn
		}
		saved = append(saved, id+" "+line(ch.Protocol, result, p))
	}
	if !slices.Equal(shown, saved) {
		t.Fatalf("saved %q, shown %q", saved, shown)
	}
}

// Without a match an account has the price that it had, and the preview says whose.
func TestOfficialPricingShowsOtherSources(t *testing.T) {
	e := newTermsEnv(t)
	e.save(`{"upstream_model":"house-model"}`, 200)
	e.billing(`{"cost_factor_bps":9000}`)
	quote := quoteUSD(2_000_000, 10_000_000, 500_000)
	e.readList(map[string]provider.ModelCard{"house-model": {Price: quote, PriceStated: true}})
	before, off := e.call(), e.adminPrice()
	m := e.preview(yuanTerms, 200).Models[0]
	if m.Result != pricingOther || m.Price.Source != "provider" || m.Price.Currency != "USD" || *m.Price.Input != 1.8 || *m.Price.CostFactorBPS != 9000 || m.Price.OfficialPricing != nil || *m.Before.Input != 1.8 {
		t.Fatalf("preview: %+v %+v", m, m.Price)
	}
	e.billing(yuanTerms)
	after, on := e.call(), e.adminPrice()
	if after.PriceSource != before.PriceSource || after.NativeCurrency != before.NativeCurrency || after.NativeCostMicros != before.NativeCostMicros || *after.Microdollars != *before.Microdollars || *on.Input != *off.Input {
		t.Fatalf("with the setting %+v, without %+v", after, before)
	}
}

func TestOfficialPricingLeavesAnUncertainModelUnpriced(t *testing.T) {
	e := newTermsEnv(t)
	e.billing(yuanTerms)
	for upstream, tc := range map[string]struct {
		result string
		offers []string
	}{
		"house-model":  {pricingUnmatched, nil},
		"gpt-x-high":   {pricingUnmatched, nil},
		"gpt-x-1017":   {pricingConfirm, []string{"openai gpt-x 19.44"}},
		"gpt-x-v2:0":   {pricingConfirm, []string{"openai gpt-x 19.44"}},
		"vip/gpt-x:12": {pricingConfirm, []string{"openai gpt-x 19.44"}},
	} {
		e.save(fmt.Sprintf(`{"upstream_model":%q}`, upstream), 200)
		m := e.preview(yuanTerms, 200).Models[0]
		var offers []string
		for _, o := range m.Offers {
			offers = append(offers, fmt.Sprint(o.List.ID, " ", o.Model, " ", *o.Price.Input))
		}
		if m.Result != tc.result || m.Price != nil || !slices.Equal(offers, tc.offers) {
			t.Errorf("%s: %+v", upstream, m)
		}
		if s := e.supplier(); !s.Unpriced || s.UnpricedEffect != unpricedRefused {
			t.Errorf("%s: %+v", upstream, s)
		}
		e.refused()
	}
	// A maker without a price in USD has no offer for an account in USD.
	e.g.Catalog.SetModels("volcengine", catalog.Model{ID: "doubao-9", Prices: map[string]catalog.CardCurrencyPrice{"CNY": {Currency: "CNY", InputMicrosPer1M: new(int64(1)), OutputMicrosPer1M: new(int64(1))}}})
	e.save(`{"upstream_model":"doubao-9"}`, 200)
	if m := e.preview(`{"cost_factor_bps":9000,"official_pricing":{"currency":"USD","rate_micros":1000000}}`, 200).Models[0]; m.Result != pricingUnmatched || m.Offers != nil || !slices.Equal(m.PublishedIn, []string{"CNY"}) {
		t.Errorf("a price in CNY only: %+v", m)
	}
	// The maker of another one publishes in EUR only. It has an offer for a contract in EUR.
	e.g.Catalog.SetModels("volcengine", catalog.Model{ID: "doubao-9", Prices: map[string]catalog.CardCurrencyPrice{"EUR": {Currency: "EUR", InputMicrosPer1M: new(int64(12_000_000)), OutputMicrosPer1M: new(int64(20_000_000))}}})
	if m := e.preview(`{"cost_factor_bps":9000,"official_pricing":{"currency":"USD","rate_micros":1000000}}`, 200).Models[0]; m.Result != pricingUnmatched || m.Offers != nil || !slices.Equal(m.PublishedIn, []string{"EUR"}) {
		t.Errorf("a price in EUR only: %+v", m)
	}
	euros := `{"cost_factor_bps":9000,"official_pricing":{"currency":"EUR","rate_micros":900000}}`
	if m := e.preview(euros, 200).Models[0]; m.Price == nil || m.Price.Source != "official" || m.Price.List.ID != "volcengine" || *m.Price.Input != 10.8 || m.PublishedIn != nil {
		t.Errorf("a contract in EUR: %+v %+v", m, m.Price)
	}
	e.save(`{"upstream_model":"doubao-9-1017"}`, 200)
	if m := e.preview(euros, 200).Models[0]; m.Result != pricingConfirm || len(m.Offers) != 1 || *m.Offers[0].Price.Input != 10.8 {
		t.Errorf("a dated name with a contract in EUR: %+v", m)
	}
	// The administrator confirms the match. The price has the terms of the account.
	e.save(`{"upstream_model":"gpt-x-1017"}`, 200)
	e.confirm(e.supplier().ConnectionRevision, routeRefs(t, e.env, "a", "pool"), 200)
	e.native(e.call(), "official:openai", 29_808)
}

// At an account that charges official prices, a candidate can be confirmed for a model
// that another source prices, or a person did. Elsewhere such a model is a conflict.
func TestOfficialPricesReplaceAnotherPriceOnlyWithTheTerms(t *testing.T) {
	e := newTermsEnv(t)
	e.save(`{"upstream_model":"gpt-x-1017"}`, 200)
	e.readList(map[string]provider.ModelCard{"gpt-x-1017": {Price: quoteUSD(2_000_000, 10_000_000, 500_000), PriceStated: true}})
	choose := func(refs []map[string]any, want int) {
		t.Helper()
		e.choose(e.supplier().ConnectionRevision, refs, want)
	}
	choose(routeRefs(t, e.env, "a", "pool"), 409)

	if m := e.preview(yuanTerms, 200).Models[0]; m.Result != pricingOther || m.Price.Currency != "USD" || len(m.Offers) != 1 || *m.Offers[0].Price.Input != 19.44 {
		t.Fatalf("preview: %+v", m)
	}
	e.billing(yuanTerms)
	if p := e.adminPrice(); p.Source != "provider" || *p.Input != 1.8 {
		t.Fatalf("before: %+v", p)
	}
	stale := routeRefs(t, e.env, "a", "pool")
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":2000000,"output_microdollars_per_1m":8000000,"cache_read_microdollars_per_1m":1000000}}`, 200)
	e.native(e.call(), "rate_card", 2_000+4_000+800) // the amounts typed are the ones charged, in their currency
	choose(stale, 409)
	choose(routeRefs(t, e.env, "a", "pool"), 200)
	e.native(e.call(), "official:openai", 29_808)
	choose(routeRefs(t, e.env, "a", "pool"), 200) // chosen already
}

// confirm chooses the price of one model, as its settings do.
func (e priceEnv) confirm(account uint64, refs []map[string]any, want int) {
	e.t.Helper()
	e.put("/admin/api/suppliers", account, map[string]any{"routes": refs, "settings": map[string]any{"official_price": map[string]string{"list": "openai", "model": "gpt-x"}}}, want)
}

// choose sends it as the list of several models does.
func (e priceEnv) choose(account uint64, refs []map[string]any, want int) {
	e.t.Helper()
	e.put("/admin/api/suppliers/official-prices", account, map[string]any{"models": []any{map[string]any{"routes": refs, "official_price": map[string]string{"list": "openai", "model": "gpt-x"}}}}, want)
}

// One API format of a model has the official price and the other has none. Saving the
// model with the same choice gives it to both.
func TestTheSameOfficialPriceReachesTheOtherFormat(t *testing.T) {
	onEachStore(t, func(t *testing.T, dsn string) {
		e := official(t, dsn, upgradeCatalog())
		conn := Connection{ID: "two", Name: "Two", BaseURL: "https://two.example.test/v1", Proxy: "direct", Deployments: []Deployment{
			{ID: "x-chat", Name: "gpt-x", Protocol: string(chatAPI), PublicModel: "x", UpstreamModel: "gpt-x"},
			{ID: "x-messages", Name: "gpt-x", Protocol: string(messagesAPI), PublicModel: "x", UpstreamModel: "gpt-x", BasePath: "/anthropic"},
		}}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create: %d %s", code, raw)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE deployment_official_prices SET list = 'openai', model = 'gpt-x' WHERE deployment_id = 'x-chat'`); err != nil {
			t.Fatal(err)
		}
		if err := e.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		if a, b := e.billed("x-chat"), e.billed("x-messages"); a == "none" || b != "none" {
			t.Fatalf("the test needs one format without a price: %s, %s", a, b)
		}
		const same = `{"official_price":{"list":"openai","model":"gpt-x"}}`
		refs, _ := json.Marshal(routeRefs(t, e.env, "two", "x"))
		limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(t, e.env, "two", same), refs, same), 200)
		if a, b := e.billed("x-chat"), e.billed("x-messages"); a != b || a == "none" {
			t.Fatalf("after the save: %s, %s", a, b)
		}
	})
}

func (e priceEnv) put(path string, account uint64, body map[string]any, want int) {
	e.t.Helper()
	if account != 0 {
		body["connection_revision"] = account
	}
	raw, _ := json.Marshal(body)
	limitsRequest(e.t, e.env, "PUT", path, "alice", "", string(raw), want)
}

// The amounts of an offer come from the terms of the account and from the route. A
// confirmation of what one of them made different saves nothing, for one model and for several.
func TestOfficialPricesAreConfirmedAtTheTermsThatWereRead(t *testing.T) {
	for name, write := range map[string]func(e priceEnv, account uint64, refs []map[string]any, want int){"one model": priceEnv.confirm, "several models": priceEnv.choose} {
		t.Run(name, func(t *testing.T) {
			e := newTermsEnv(t)
			routes := func() []map[string]any { return routeRefs(t, e.env, "a", "pool") }
			e.save(`{"upstream_model":"gpt-x-1017"}`, 200)
			e.billing(yuanTerms)
			read, old := e.supplier(), routes()
			if len(read.OfficialOffers) != 1 || *read.OfficialOffers[0].Price.Input != 19.44 || read.ConnectionRevision != e.conn().Revision {
				t.Fatalf("read: %+v", read)
			}
			e.billing(`{"official_pricing":{"currency":"CNY","rate_micros":14400000}}`)
			if !reflect.DeepEqual(old, routes()) {
				t.Fatal("the routes have new revisions too, so this shows nothing")
			}
			write(e, read.ConnectionRevision, old, 409)
			write(e, 0, old, 400)
			now := e.supplier()
			if !now.Unpriced || now.OfficialPrice != nil || *now.OfficialOffers[0].Price.Input != 38.88 {
				t.Fatalf("after the refusal: %+v", now)
			}
			e.refused()

			// The revision of the route alone refuses it as well.
			e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":1,"output_microdollars_per_1m":1}}`, 200)
			write(e, e.supplier().ConnectionRevision, old, 409)
			write(e, 0, old, 400)
			e.save(`{"clear_rate_card":true}`, 200)

			// At the terms that were read, the price is the one that was shown.
			write(e, e.supplier().ConnectionRevision, routes(), 200)
			e.native(e.call(), "official:openai", 2*29_808)
			e.billing(yuanTerms)
			e.native(e.call(), "official:openai", 29_808)
		})
		// The settings of the account decide the amounts with the terms, without them, and
		// when they begin or end. The routes keep their revisions in each case.
		for change, tc := range map[string]struct {
			before, after string
			read, now     float64
		}{
			"the terms end":                  {yuanTerms, `{"official_pricing":null}`, 19.44, 2.7},
			"the terms begin":                {`{"cost_factor_bps":9000}`, yuanTerms, 2.7, 19.44},
			"a multiplier without the terms": {`{"cost_factor_bps":9000}`, `{"cost_factor_bps":5000}`, 2.7, 1.5},
		} {
			t.Run(name+", "+change, func(t *testing.T) {
				e := newTermsEnv(t)
				e.save(`{"upstream_model":"gpt-x-1017"}`, 200)
				e.billing(tc.before)
				read, routes := e.supplier(), routeRefs(t, e.env, "a", "pool")
				if *read.OfficialOffers[0].Price.Input != tc.read {
					t.Fatalf("read: %+v", read.OfficialOffers[0].Price)
				}
				e.billing(tc.after)
				if !reflect.DeepEqual(routes, routeRefs(t, e.env, "a", "pool")) {
					t.Fatal("the routes have new revisions too, so this shows nothing")
				}
				for revision, want := range map[uint64]int{read.ConnectionRevision: 409, 0: 400} {
					write(e, revision, routes, want)
					if now := e.supplier(); !now.Unpriced || now.OfficialPrice != nil || *now.OfficialOffers[0].Price.Input != tc.now {
						t.Fatalf("after %d: %+v", want, now)
					}
					e.refused() // no request is charged as official:openai
				}
				write(e, e.supplier().ConnectionRevision, routes, 200)
				if row := e.call(); row.PriceSource != "official:openai" {
					t.Fatalf("chosen at the terms that apply: %+v", row)
				}
			})
		}
	}
	// Other settings of a model do not depend on the terms.
	e := newTermsEnv(t)
	e.billing(yuanTerms)
	e.put("/admin/api/suppliers", 1, map[string]any{"routes": routeRefs(t, e.env, "a", "pool"), "settings": map[string]any{"inputs": map[string]bool{"image": true}}}, 400)
	e.save(`{"inputs":{"image":true}}`, 200)
}

func TestOwnPriceWinsOverOfficialPricing(t *testing.T) {
	e := newTermsEnv(t)
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":3000000,"output_microdollars_per_1m":10000000,"cache_read_microdollars_per_1m":100000}}`, 200)
	e.billing(yuanTerms)
	if m := e.preview(yuanTerms, 200).Models[0]; m.Result != pricingOwn || *m.Price.Input != 3 || m.Price.Currency != "USD" {
		t.Fatalf("preview: %+v", m)
	}
	if row := e.call(); row.PriceSource != "rate_card" || row.NativeCurrency != "USD" || *row.Microdollars != 3_000+400+1_000 {
		t.Fatalf("request: %+v", row)
	}
	if s := e.supplier(); s.PriceWithoutOwn == nil || s.PriceWithoutOwn.Currency != "CNY" {
		t.Fatalf("without the own price: %+v", s.PriceWithoutOwn)
	}
	e.save(`{"clear_rate_card":true}`, 200)
	e.native(e.call(), "official:openai", 29_808)
}

// A later catalog changes later requests only, and the history of the account and
// the Inbox name what the maker changed.
func TestOfficialPricingFollowsTheCatalog(t *testing.T) {
	e := newTermsEnv(t)
	e.billing(yuanTerms)
	c := e.conn()
	c.AutoSync, c.autoSyncSet = true, true
	if _, err := e.g.saveConnection(c, false); err != nil {
		t.Fatal(err)
	}
	e.listed(nil)
	first := e.call()

	raised := priced("gpt-x", 6, 8)
	raised.Cache = new(0.6)
	e.g.Catalog.SetModels("openai", raised)
	e.native(e.call(), "official:openai", 2*29_808)
	rows, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: first.RequestID})
	if err != nil || len(rows) != 1 || *rows[0].Microdollars != *first.Microdollars {
		t.Fatalf("a settled request changed: %+v %v", rows, err)
	}

	e.listed(nil)
	var got []access.AuditChange
	for _, ev := range syncAuditEvents(t, e.env, "a") {
		got = append(got, ev.Changes...)
	}
	want := []access.AuditChange{{Subject: "gpt-x", Field: "official_list_price", From: "USD 3 / 4, USD 6 / 8 (> 200000)", To: "USD 6 / 8"},
		{Subject: "gpt-x", Field: "official_list_cache_price", From: "USD 0.3 / —", To: "USD 0.6 / —"}}
	if !slices.Equal(got, want) {
		t.Fatalf("history: %+v", got)
	}
	open := e.conn().SyncState.Changes
	if len(open) != 1 || open[0].Kind != "price" || open[0].Source != "openai/gpt-x" || *open[0].After.InputMicrosPer1M != 6_000_000 {
		t.Fatalf("Inbox: %+v", open)
	}
	if body := e.get("/admin/api/provider-changes", "alice", "").Body.String(); !strings.Contains(body, `"applies": true`) {
		t.Fatalf("the Inbox does not say that the price applies: %s", body)
	}
}

// An entry that leaves the catalog takes its price along. A model that matched it goes on
// with the next source, and one for which somebody chose the entry has no price.
func TestOfficialPricingWhenTheEntryLeavesTheCatalog(t *testing.T) {
	e := newTermsEnv(t)
	e.readList(map[string]provider.ModelCard{"gpt-x": {Price: quoteUSD(2_000_000, 10_000_000, 500_000), PriceStated: true}})
	e.billing(yuanTerms)
	c := e.conn()
	c.AutoSync, c.autoSyncSet = true, true
	if _, err := e.g.saveConnection(c, false); err != nil {
		t.Fatal(err)
	}
	list := quoteUSD(2_000_000, 10_000_000, 500_000)
	refresh := func() { e.readList(map[string]provider.ModelCard{"gpt-x": {Price: list, PriceStated: true}}) }
	refresh()
	if p := e.adminPrice(); p.Source != "official" || *p.Input != 19.44 {
		t.Fatalf("before: %+v", p)
	}
	e.g.Catalog = catalog.New()
	if p := e.adminPrice(); p == nil || p.Source != "provider" || p.Currency != "USD" || *p.Input != 1.8 {
		t.Fatalf("matched: %+v", p)
	}
	refresh()

	e.g.Catalog = upgradeCatalog()
	e.confirm(e.supplier().ConnectionRevision, routeRefs(t, e.env, "a", "pool"), 200)
	e.g.Catalog = catalog.New()
	if p, s := e.adminPrice(), e.supplier(); p != nil || !s.Unpriced || s.OfficialPrice == nil || s.OfficialPrice.Price != nil {
		t.Fatalf("chosen: %+v %+v", p, s)
	}
	e.refused()
}

// Nothing that the terms leave out is guessed.
func TestOfficialPricingRefusesIncompleteTerms(t *testing.T) {
	e := newTermsEnv(t)
	e.billing(`{"cost_factor_bps":9000}`)
	before := e.conn().Revision
	for name, body := range map[string]string{
		"no multiplier":             `{"cost_factor_bps":null,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`,
		"a multiplier of zero":      `{"cost_factor_bps":0,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`,
		"a negative multiplier":     `{"cost_factor_bps":-1,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`,
		"a multiplier out of range": `{"cost_factor_bps":1000001,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`,
		"a fraction":                `{"cost_factor_bps":0.9,"official_pricing":{"currency":"CNY","rate_micros":7200000}}`,
		"no currency":               `{"cost_factor_bps":9000,"official_pricing":{"rate_micros":7200000}}`,
		"a malformed currency":      `{"cost_factor_bps":9000,"official_pricing":{"currency":"RMB¥","rate_micros":7200000}}`,
		"no rate":                   `{"cost_factor_bps":9000,"official_pricing":{"currency":"CNY"}}`,
		"a rate of zero":            `{"cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":0}}`,
		"a negative rate":           `{"cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":-7}}`,
		"a rate as a fraction":      `{"cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":7.2}}`,
		"a rate out of range":       `{"cost_factor_bps":9000,"official_pricing":{"currency":"CNY","rate_micros":1000000000001}}`,
		"no rate for USD":           `{"cost_factor_bps":9000,"official_pricing":{"currency":"USD"}}`,
		"another rate for USD":      `{"cost_factor_bps":9000,"official_pricing":{"currency":"USD","rate_micros":7200000}}`,
		"an empty setting":          `{"cost_factor_bps":9000,"official_pricing":{}}`,
	} {
		e.preview(body, 400)
		var write map[string]any
		raw, _ := json.Marshal(e.conn())
		_ = json.Unmarshal(raw, &write)
		if err := json.Unmarshal([]byte(body), &write); err != nil {
			t.Fatal(err)
		}
		if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", write); code != 400 {
			t.Errorf("%s: saved: %d %s", name, code, raw)
		}
	}
	write := func(body string, want int) {
		t.Helper()
		c := e.conn()
		routes, _ := json.Marshal(c.Deployments)
		full := fmt.Sprintf(`{"id":"a","revision":%d,"name":%q,"base_url":%q,"deployments":%s,%s}`, c.Revision, c.Name, c.BaseURL, routes, body)
		if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", json.RawMessage(full)); code != want {
			t.Fatalf("%s: got %d, want %d: %s", body, code, want, raw)
		}
	}
	// The saved multiplier was stated for something else.
	write(`"official_pricing":{"currency":"CNY","rate_micros":7200000}`, 400)
	if now := e.conn(); now.Revision != before || now.OfficialPricing != nil {
		t.Fatalf("a refused write changed the account: %+v", now)
	}

	write(`"cost_factor_bps":9000,"official_pricing":{"currency":"cny","rate_micros":7200000}`, 200)
	write(`"weight":2`, 200) // a write that omits the terms keeps them
	if terms := e.conn().OfficialPricing; terms == nil || *terms != (pricing.OfficialTerms{Currency: "CNY", RateMicros: 7_200_000}) {
		t.Fatalf("terms: %+v", terms)
	}
	write(`"cost_factor_bps":null`, 400)  // it would become 1 without a word
	write(`"official_pricing":null`, 200) // turning it off takes no number
}

const defaultPrice = `"rate_card":{"currency":"USD","input_microdollars_per_1m":33000000,"output_microdollars_per_1m":44000000}`

// Nothing stops a write that leaves an account with both. The default price of the
// account just does not count while official prices do.
func TestOfficialPricingReplacesTheDefaultPrice(t *testing.T) {
	e := newTermsEnv(t)
	e.save(`{"upstream_model":"house-model"}`, 200)
	e.billing("{" + defaultPrice + "}")
	if p := e.adminPrice(); p == nil || *p.Input != 33 {
		t.Fatalf("the default price: %+v", p)
	}
	if m := e.preview(yuanTerms, 200).Models[0]; m.Result != pricingUnmatched || m.Price != nil || *m.Before.Input != 33 {
		t.Fatalf("preview: %+v", m)
	}
	e.billing(yuanTerms)
	if p := e.adminPrice(); p != nil {
		t.Fatalf("billed at %+v", p)
	}
	e.refused()
	if ch, _ := e.g.findChannel("a"); ch.RateCard != nil {
		t.Fatalf("the page offers the default price as the one of the route: %+v", ch.RateCard)
	}
	e.save(`{"upstream_model":"gpt-x-1017"}`, 200)
	e.confirm(e.supplier().ConnectionRevision, routeRefs(t, e.env, "a", "pool"), 200)
	e.save(`{"clear_official_price":true}`, 200)
	if p := e.adminPrice(); p != nil {
		t.Fatalf("after a choice was taken back: %+v", p)
	}
	e.billing(`{"official_pricing":null,"cost_factor_bps":10000}`)
	if p := e.adminPrice(); p == nil || *p.Input != 33 || p.Currency != "USD" {
		t.Fatalf("the default price did not come back: %+v", p)
	}
}

// A route that moves to an account of its own takes the terms along, and its typed
// price becomes the default price there. That account holds both.
func TestOfficialPricingOfARouteSplitOff(t *testing.T) {
	for _, tc := range []struct {
		name, typed string // the price typed for the route
		price       any
	}{{"a typed price", "{" + defaultPrice + "}", 33.0}, {"no price of its own", "", 6.3}} {
		t.Run(tc.name, func(t *testing.T) {
			e := newTermsEnv(t)
			e.save(`{"upstream_model":"gpt-y"}`, 200)
			c := e.conn()
			c.Deployments = append(c.Deployments, Deployment{ID: "b", Name: "b", Protocol: string(chatAPI), PublicModel: "pool-b", UpstreamModel: "gpt-x"})
			if _, err := e.g.saveConnection(c, false); err != nil {
				t.Fatal(err)
			}
			if tc.typed == "" {
				e.billing("{" + defaultPrice + "}")
			} else {
				e.save(tc.typed, 200)
			}
			e.billing(yuanTerms)

			row, _ := e.g.findChannel("a")
			row.Proxy = "direct"
			if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", row); code != 200 {
				t.Fatalf("split off: %d %s", code, raw)
			}
			moved, _ := e.g.findChannel("a")
			own, _ := e.g.findConnection(moved.ConnectionID)
			if own.ID == "a" || own.OfficialPricing == nil || own.rateCardID == nil {
				t.Fatalf("the account of its own: %+v", own)
			}
			resolve := func() *adminModelPrice {
				ch, _ := e.g.findChannel("a")
				return e.g.resolveAdminModelPrice(ch, "")
			}
			if p := resolve(); p == nil || *p.Input != tc.price {
				t.Fatalf("the price changed with the proxy: %+v", p)
			}
			refs, _ := json.Marshal(routeRefs(t, e.env, own.ID, "pool"))
			limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":{"upstream_model":"house-model","clear_rate_card":true}}`, refs), 200)
			own, _ = e.g.findConnection(own.ID)
			if p := resolve(); p != nil {
				t.Fatalf("a model without a match is billed at the default price: %+v", p)
			}
			p, err := e.g.previewOfficialPricing(t.Context(), own.ID, pricingDraft{Revision: own.Revision})
			if err != nil || len(p.Models) != 1 || p.Models[0].Result != pricingUnmatched || p.Models[0].Price != nil {
				t.Fatalf("preview: %+v %v", p, err)
			}
			own.OfficialPricing = nil
			if _, err := e.g.saveConnection(own, false); err != nil {
				t.Fatal(err)
			}
			if p := resolve(); p == nil || *p.Input != 33 {
				t.Fatalf("the default price did not come back: %+v", p)
			}
		})
	}
}

// One revisioned write, one record, and the other replica prices the next request.
func TestOfficialPricingWriteAndSecondReplica(t *testing.T) {
	replicaStores(t, func(t *testing.T, admin, replica *env) {
		a, b := priceEnv{admin}, priceEnv{replica}
		a.g.Catalog, b.g.Catalog = upgradeCatalog(), upgradeCatalog()
		addPoolDeployment(t, admin, "a", chatAPI, 20, cachedReply)
		a.rates(0, `{"CNY":0.14}`)
		a.save(`{"upstream_model":"gpt-x"}`, 200)
		mark, _, err := b.g.RefreshIfChanged(t.Context(), nil)
		if err != nil || b.adminPrice() != nil {
			t.Fatalf("before: %v", err)
		}
		stale := a.conn()
		a.billing(yuanTerms)
		if a.conn().Revision != stale.Revision+1 {
			t.Fatalf("revision %d after %d", a.conn().Revision, stale.Revision)
		}
		events := a.audits("connection.update")
		if len(events) != 1 {
			t.Fatalf("%d records for one write", len(events))
		}
		wantChanges(t, events[0], access.AuditChange{Field: "cost_factor_bps", From: "10000", To: "9000"}, access.AuditChange{Field: "official_pricing", To: "CNY 7.2"})

		if _, changed, err := b.g.RefreshIfChanged(t.Context(), &mark); err != nil || !changed {
			t.Fatalf("poll: %v %v", changed, err)
		}
		if p := b.adminPrice(); p == nil || *p.Input != 19.44 || p.Currency != "CNY" {
			t.Fatalf("the other replica: %+v", p)
		}
		b.native(b.call(), "official:openai", 29_808)

		stale.CostFactorBPS, stale.OfficialPricing = new(int64(5_000)), &pricing.OfficialTerms{Currency: "CNY", RateMicros: 1}
		if code, _, raw := b.do("PUT", "/admin/api/connections/a", "ka", stale); code != http.StatusConflict {
			t.Fatalf("a stale write: %d %s", code, raw)
		}
		if n := len(a.audits("connection.update")); n != 1 {
			t.Fatalf("a refused write left a record: %d", n)
		}
	})
}

// A replica that has not read the newest settings writes its whole snapshot. It must
// not take the terms of another account with it, nor bring back what was cleared.
func TestSavingAnotherAccountKeepsOfficialPricing(t *testing.T) {
	replicaStores(t, func(t *testing.T, admin, replica *env) {
		a, b := priceEnv{admin}, priceEnv{replica}
		a.g.Catalog, b.g.Catalog = upgradeCatalog(), upgradeCatalog()
		addPoolDeployment(t, admin, "a", chatAPI, 20, cachedReply)
		addPoolDeployment(t, admin, "other", chatAPI, 10, cachedReply)
		a.save(`{"upstream_model":"gpt-x"}`, 200)
		mark, _, err := b.g.RefreshIfChanged(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		stored := func() (out access.ChannelRecord) {
			t.Helper()
			list, err := a.g.Access.SQLiteStore().ListChannels(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			for _, c := range list {
				if c.ID == "a" {
					out = c
				}
			}
			return out
		}
		for _, body := range []string{yuanTerms, `{"cost_factor_bps":8000,"official_pricing":{"currency":"EUR","rate_micros":900000}}`, `{"official_pricing":null}`} {
			a.billing(body)
			want := stored()
			other, _ := b.g.findConnection("other")
			other.Weight = 3
			if code, _, raw := b.do("PUT", "/admin/api/connections/other", "ka", other); code != http.StatusConflict {
				t.Errorf("%s: a stale replica saved: %d %s", body, code, raw)
			}
			if got := stored(); got.Revision != want.Revision || got.OfficialCurrency != want.OfficialCurrency || got.OfficialRateMicros != want.OfficialRateMicros || *got.CostFactorBPS != *want.CostFactorBPS {
				t.Fatalf("%s: revision %d %q %d became %d %q %d", body, want.Revision, want.OfficialCurrency, want.OfficialRateMicros, got.Revision, got.OfficialCurrency, got.OfficialRateMicros)
			}
			var changed bool
			if mark, changed, err = b.g.RefreshIfChanged(t.Context(), &mark); err != nil || !changed {
				t.Fatalf("poll: %v %v", changed, err)
			}
			if code, _, raw := b.do("PUT", "/admin/api/connections/other", "ka", other); code != 200 {
				t.Fatalf("%s: after a refresh: %d %s", body, code, raw)
			}
			if got := stored(); got.Revision != want.Revision || got.OfficialCurrency != want.OfficialCurrency {
				t.Fatalf("%s: a save of the other account changed this one: %+v", body, got)
			}
			if err := a.g.LoadChannels(); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// The rate of the contract turns the maker's price into the one of the account. The
// rate of the settings then turns the charge into USD. A request keeps both as they
// were when it reserved its money.
func TestOfficialPricingKeepsBothRatesOfARequest(t *testing.T) {
	var e priceEnv
	change := func() {}
	e = newTermsEnvWith(t, func(w http.ResponseWriter, r *http.Request) {
		change()
		cachedReply(w, r)
	})
	e.billing(yuanTerms)
	change = func() {
		change = func() {}
		e.billing(`{"official_pricing":{"currency":"CNY","rate_micros":14400000}}`)
		e.rates(1, `{"CNY":0.28}`)
	}
	checkSettled(t, e.call(), "USD", 4_173, "CNY", 29_808, 1_400)    // 29,808 x 0.14
	checkSettled(t, e.call(), "USD", 16_692, "CNY", 2*29_808, 2_800) // 59,616 x 0.28
}

// Embeddings and rerank reserve and settle at the price that a chat request has.
func TestOfficialPricingOfEmbeddingsAndRerank(t *testing.T) {
	const typed = `{"rate_card":{"currency":"CNY","input_microdollars_per_1m":2000000,"output_microdollars_per_1m":8000000}}`
	for _, tc := range []struct {
		name, path, body, upstream, settings string
		confirm                              bool
		source                               string
		price                                int64 // millionths of CNY for a million tokens
	}{
		{"embeddings", "/v1/embeddings", `{"model":"pool","input":"hello"}`, "gpt-x", "", false, "official:openai", 19_440_000},
		{"rerank", "/v1/rerank", `{"model":"pool","query":"hello","documents":["a"]}`, "gpt-x", "", false, "official:openai", 19_440_000},
		{"a typed price", "/v1/embeddings", `{"model":"pool","input":"hello"}`, "gpt-x", typed, false, "rate_card", 2_000_000},
		{"a confirmed price", "/v1/embeddings", `{"model":"pool","input":"hello"}`, "gpt-x-1017", "", true, "official:openai", 19_440_000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var e priceEnv
			e = newTermsEnvWith(t, func(w http.ResponseWriter, r *http.Request) {
				var held int64
				var currency string
				if err := e.g.Access.SQLiteStore().DB().QueryRowContext(r.Context(), `SELECT amount, currency FROM quota_reservations WHERE user_id='bob'`).Scan(&held, &currency); err != nil {
					t.Error(err)
				}
				if want := (r.ContentLength*tc.price + 999_999) / 1_000_000; held != want || currency != "CNY" {
					t.Errorf("held %d %s, want %d CNY", held, currency, want)
				}
				e.billing(`{"official_pricing":{"currency":"CNY","rate_micros":14400000}}`) // for the next request
				fmt.Fprint(w, `{"data":[],"results":[],"usage":{"prompt_tokens":1000}}`)
			})
			e.save(fmt.Sprintf(`{"upstream_model":%q}`, tc.upstream), 200)
			e.billing(yuanTerms)
			if tc.settings != "" {
				e.save(tc.settings, 200)
			}
			if tc.confirm {
				e.confirm(e.supplier().ConnectionRevision, routeRefs(t, e.env, "a", "pool"), 200)
			}
			e.native(limitsLedgerEvent(t, e.env, limitsRequest(t, e.env, "POST", tc.path, "", "kb", tc.body, 200)), tc.source, tc.price/1_000)
		})
	}
}

// A replica that has not read the newest terms shows the price at the old ones, with
// the revision that belongs to it. The write finds the newer account in the store.
func TestAStaleReplicaConfirmsNoOfficialPrice(t *testing.T) {
	replicaStores(t, func(t *testing.T, admin, replica *env) {
		a, b := priceEnv{admin}, priceEnv{replica}
		a.g.Catalog, b.g.Catalog = upgradeCatalog(), upgradeCatalog()
		addPoolDeployment(t, admin, "a", chatAPI, 20, cachedReply)
		a.rates(0, `{"CNY":0.14}`)
		a.save(`{"upstream_model":"gpt-x-1017"}`, 200)
		a.billing(yuanTerms)
		mark, _, err := b.g.RefreshIfChanged(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		a.billing(`{"official_pricing":{"currency":"CNY","rate_micros":14400000}}`)
		read := b.supplier()
		if *read.OfficialOffers[0].Price.Input != 19.44 {
			t.Fatalf("the replica knows the new terms, so this shows nothing: %+v", read)
		}
		b.confirm(read.ConnectionRevision, routeRefs(t, replica, "a", "pool"), 409)
		b.choose(read.ConnectionRevision, routeRefs(t, replica, "a", "pool"), 409)
		if _, changed, err := b.g.RefreshIfChanged(t.Context(), &mark); err != nil || !changed {
			t.Fatalf("poll: %v %v", changed, err)
		}
		if s := b.supplier(); s.OfficialPrice != nil || !s.Unpriced {
			t.Fatalf("saved: %+v", s)
		}
		b.choose(b.supplier().ConnectionRevision, routeRefs(t, replica, "a", "pool"), 200)
		b.native(b.call(), "official:openai", 2*29_808)
	})
}

func TestOfficialPricingPreviewIsForAdministrators(t *testing.T) {
	e := newTermsEnv(t)
	body := fmt.Sprintf(`{"revision":%d,%s`, e.conn().Revision, yuanTerms[1:])
	limitsRequest(t, e.env, "POST", previewPage, "", "", body, 401)
	limitsRequest(t, e.env, "POST", previewPage, "bob", "", body, 403)
	limitsRequest(t, e.env, "POST", previewPage, "alice", "", strings.Replace(body, ":", ":9", 1), 409)
	limitsRequest(t, e.env, "POST", "/admin/api/connections/none/official-pricing/preview", "alice", "", body, 404)
	// Without a rate for the currency, a limit in USD would refuse the model.
	e.rates(1, "{}")
	if p := e.preview(yuanTerms, 200); p.MissingRate != "CNY" {
		t.Fatalf("missing rate: %+v", p)
	}
}
