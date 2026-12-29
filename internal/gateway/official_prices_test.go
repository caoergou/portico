package gateway

import (
	"encoding/csv"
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
	chooseChina = `{"official_price":{"list":"zhipuai","model":"glm-9"}}`
	ownPrice    = `{"rate_card":{"currency":"USD","input_microdollars_per_1m":3000000,"output_microdollars_per_1m":10000000}}`
)

// upgradeCatalog has two makers, one of them with two sites, and two resellers.
func upgradeCatalog() *catalog.Catalog {
	long := priced("gpt-x", 3, 4)
	long.Cache = new(0.3)
	long.Tiers = []catalog.CostTier{{AboveTokens: 200_000, Input: new(6.0), Output: new(8.0)}}
	yuan := priced("gpt-y", 1, 2)
	yuan.Prices = map[string]catalog.CardCurrencyPrice{"CNY": {Currency: "CNY",
		InputMicrosPer1M: new(int64(7_000_000)), OutputMicrosPer1M: new(int64(14_000_000)), CacheReadMicrosPer1M: new(int64(1_000_000))}}
	c := catalog.New()
	c.SetModels("openai", long, yuan)
	c.SetModels("zhipuai", priced("glm-9", 0.5, 1))
	c.SetModels("zai", priced("glm-9", 0.6, 2.2))
	c.SetModels("azure", priced("gpt-x", 7, 8))
	c.SetModels("openrouter", priced("openai/gpt-x", 9, 10))
	return c
}

// newOfficialEnv has one account of a reseller that sells a model of a maker
// with two sites.
func newOfficialEnv(t *testing.T) priceEnv {
	t.Helper()
	e := newPriceEnv(t)
	e.g.Catalog = upgradeCatalog()
	e.sells("glm-9", 0.5, 1, 0.1)
	e.limitEng()
	e.save(`{"upstream_model":"glm-9"}`, 200)
	return e
}

// sells sets the price of a model on the China list of its maker.
func (e priceEnv) sells(id string, input, output, hit float64) {
	m := priced(id, input, output)
	m.Cache = &hit
	e.g.Catalog.SetModels("zhipuai", m)
}

func (e priceEnv) supplier() supplierView {
	e.t.Helper()
	return e.directory().of(e.t, "a", "pool")
}

// audits returns the records of an action, the latest first.
func (e priceEnv) audits(action string) []access.AuditEvent {
	e.t.Helper()
	events, err := e.g.Access.QueryAuditEvents(e.t.Context(), access.AuditQuery{Action: action,
		From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 100})
	if err != nil || len(events) == 0 {
		e.t.Fatalf("records of %s: %v %v", action, events, err)
	}
	return events
}

// Nothing has a price until an administrator chooses one. Both sites are offered
// with their amounts, and the choice then counts everywhere.
func TestOfficialPriceIsOfferedAndChosen(t *testing.T) {
	e := newOfficialEnv(t)
	s := e.supplier()
	var offers []string
	for _, o := range s.OfficialOffers {
		offers = append(offers, fmt.Sprintf("%s %s %s %v/%v", o.List.Name, o.List.Site, o.Model, *o.Price.Input, *o.Price.Output))
	}
	if want := []string{"Z.AI global glm-9 0.6/2.2", "Zhipu AI china glm-9 0.5/1"}; !reflect.DeepEqual(offers, want) {
		t.Fatalf("offers %q, want %q", offers, want)
	}
	if !s.Unpriced || s.OfficialPrice != nil || e.adminPrice() != nil || s.UnpricedEffect != unpricedRefused {
		t.Fatalf("priced without a choice: %+v", s)
	}
	e.refused()

	e.save(chooseChina, 200)
	s = e.supplier()
	if p := e.adminPrice(); p == nil || p.Source != "official" || p.List == nil || p.List.ID != "zhipuai" || p.List.Site != "china" || !p.List.Official ||
		p.BaseModel != "glm-9" || *p.Input != 0.5 || *p.Output != 1 || !reflect.DeepEqual(p, s.OfficialPrice.Price) {
		t.Fatalf("price: %+v", p)
	}
	if s.Unpriced || s.PriceWithoutOwn != nil || s.UnpricedEffect != unpricedRefused || len(s.OfficialOffers) != 2 {
		t.Fatalf("supplier: %+v", s)
	}
	first := e.call() // 1,000 input, 4,000 cached and 100 output tokens
	if first.PriceSource != "official:zhipuai" || first.CostPending || *first.Microdollars != 500+400+100 {
		t.Fatalf("request: %d %+v", *first.Microdollars, first)
	}
	if ev := e.audits("supplier.update")[0]; len(ev.Changes) != 1 || ev.Changes[0].Field != "official_price" || ev.Changes[0].From != "" || ev.Changes[0].To != "Zhipu AI (China) · glm-9" {
		t.Fatalf("history: %+v", ev.Changes)
	}

	// The catalog changes the price of later requests only.
	e.sells("glm-9", 1, 2, 0.2)
	if second := e.call(); *second.Microdollars != 1_000+800+200 {
		t.Fatalf("after a change of the catalog: %d", *second.Microdollars)
	}
	rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: first.RequestID})
	if err != nil || len(rows) != 1 || *rows[0].Microdollars != *first.Microdollars || rows[0].PriceSource != "official:zhipuai" {
		t.Fatalf("a settled request changed: %+v %v", rows, err)
	}

	// The export names the list.
	table, err := csv.NewReader(e.get("/admin/api/usage/export.csv", "alice", "").Body).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	named := 0
	for _, line := range table[1:] {
		if line[slices.Index(table[0], "x_portico_price_source")] == "official:zhipuai" && line[slices.Index(table[0], "EffectiveCost")] != "" {
			named++
		}
	}
	if named != 2 {
		t.Fatalf("%d of 2 requests name the list in the export: %v", named, table)
	}

	// An entry that is gone leaves the model without a price, not with another one.
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("zai", priced("glm-9", 0.6, 2.2))
	s = e.supplier()
	if !s.Unpriced || s.OfficialPrice == nil || s.OfficialPrice.Price != nil || s.OfficialPrice.List.Name != "Zhipu AI" || len(s.OfficialOffers) != 1 {
		t.Fatalf("after the entry is gone: %+v", s)
	}
	e.refused()

	e.save(`{"clear_official_price":true}`, 200)
	if s = e.supplier(); s.OfficialPrice != nil || !s.Unpriced {
		t.Fatalf("after the removal: %+v", s)
	}
}

func TestOfficialPriceAndOwnPriceReplaceEachOther(t *testing.T) {
	e := newOfficialEnv(t)
	source := func() string {
		if p := e.adminPrice(); p != nil {
			return p.Source
		}
		return ""
	}
	e.save(ownPrice, 200)
	if s := e.supplier(); source() != "rate_card" || !s.OwnPrice || len(s.OfficialOffers) != 2 || s.OfficialPrice != nil {
		t.Fatalf("own price: %+v", s)
	}
	e.save(chooseChina, 200)
	if s := e.supplier(); source() != "official" || s.OwnPrice || s.OfficialPrice == nil {
		t.Fatalf("official price: %+v", s)
	}
	if ev := e.audits("supplier.update")[0]; len(ev.Changes) != 2 {
		t.Fatalf("the history names both: %+v", ev.Changes)
	}
	e.save(ownPrice, 200)
	if s := e.supplier(); source() != "rate_card" || s.OfficialPrice != nil {
		t.Fatalf("own price again: %+v", s)
	}
	e.save(`{"clear_rate_card":true}`, 200)
	if source() != "" {
		t.Fatalf("the earlier choice came back: %+v", e.adminPrice())
	}
	// Another provider model does not keep the choice.
	e.save(chooseChina, 200)
	e.save(`{"upstream_model":"glm-9-other"}`, 200)
	if s := e.supplier(); source() != "" || s.OfficialPrice != nil {
		t.Fatalf("another model kept the price: %+v", s)
	}
}

func TestOnlyAnOfferedOfficialPriceIsAccepted(t *testing.T) {
	e := newOfficialEnv(t)
	for name, settings := range map[string]string{
		"a list of a reseller":      `{"official_price":{"list":"azure","model":"gpt-x"}}`,
		"another model":             `{"official_price":{"list":"openai","model":"gpt-x"}}`,
		"an unknown model":          `{"official_price":{"list":"zhipuai","model":"glm-10"}}`,
		"nothing":                   `{"official_price":{"list":"","model":""}}`,
		"with an own price":         `{"official_price":{"list":"zhipuai","model":"glm-9"},` + ownPrice[1:],
		"with the removal":          `{"official_price":{"list":"zhipuai","model":"glm-9"},"clear_official_price":true}`,
		"with another model":        `{"official_price":{"list":"zhipuai","model":"glm-9"},"upstream_model":"gpt-x"}`,
		"as a base model by prefix": `{"base_model":"zhipuai/glm-9"}`,
	} {
		e.save(settings, 400)
		if p := e.adminPrice(); p != nil {
			t.Fatalf("%s: %+v", name, p)
		}
	}
	refs, _ := json.Marshal(routeRefs(t, e.env, "a", "pool"))
	amounts := `{"official_price":{"list":"zhipuai","model":"glm-9","input":0}}`
	if w := limitsResponse(e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(t, e.env, "a", amounts), refs, amounts)); w.Code != 400 {
		t.Fatalf("amounts from the page: %d %s", w.Code, w.Body)
	}
	e.save(`{"input_modalities":["text"]}`, 200)
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(t, e.env, "a", chooseChina), refs, chooseChina), 409)
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "bob", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(t, e.env, "a", chooseChina), refs, chooseChina), 403)
	if e.adminPrice() != nil {
		t.Fatal("a stale or foreign write chose a price")
	}
	// A plan costs nothing per request.
	conn := e.conn()
	conn.BillingMode = string(pricing.BillingSubscriptionQuota)
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
		t.Fatalf("plan: %d %s", code, raw)
	}
	if s := e.supplier(); s.OfficialOffers != nil {
		t.Fatalf("offers on a plan: %+v", s.OfficialOffers)
	}
	e.save(chooseChina, 400)
}

// Writes of the account and of one route carry the choice along. They cannot
// make one: only the supplier settings check that there is such a price.
func TestOtherWritesKeepTheOfficialPrice(t *testing.T) {
	e := newOfficialEnv(t)
	put := func(path string, body any, want int) {
		t.Helper()
		if code, _, raw := e.do("PUT", path, "ka", body); code != want {
			t.Fatalf("%s: %d, want %d: %s", path, code, want, raw)
		}
	}
	link := &pricing.OfficialLink{List: "zhipuai", Model: "glm-9"}
	made := e.conn()
	made.Deployments[0].OfficialPrice = link
	put("/admin/api/connections/a", made, 400)
	e.save(chooseChina, 200)
	kept := func(step string) {
		t.Helper()
		if p := e.adminPrice(); p == nil || p.Source != "official" || *p.Input != 0.5 {
			t.Fatalf("%s: %+v", step, p)
		}
	}
	conn := e.conn()
	conn.Name = "Renamed"
	put("/admin/api/connections/a", conn, 200)
	kept("account")
	conn = e.conn()
	conn.Deployments[0].OfficialPrice = nil // an older page does not send it
	put("/admin/api/connections/a", conn, 200)
	kept("account without the field")
	conn = e.conn()
	conn.Deployments[0].OfficialPrice = &pricing.OfficialLink{List: "zai", Model: "glm-9"}
	put("/admin/api/connections/a", conn, 400)
	kept("account with another price")

	row, _ := e.g.findChannel("a")
	row.Priority = 7
	put("/admin/api/channels/a", row, 200)
	kept("route")
	row, _ = e.g.findChannel("a")
	row.OfficialPrice = &pricing.OfficialLink{List: "zai", Model: "glm-9"}
	put("/admin/api/channels/a", row, 400)
	kept("route with another price")
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	kept("restart")

	// The account's default price applies to models without a price of their own.
	conn = e.conn()
	conn.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(8_000_000)), OutputMicrodollarsPer1M: new(int64(9_000_000))}
	conn.Deployments = append(conn.Deployments, Deployment{ID: "a-2", Name: "Second", Protocol: "openai-chat", PublicModel: "second", UpstreamModel: "glm-9"})
	put("/admin/api/connections/a", conn, 200)
	kept("account default")
	if p := e.supplier().PriceWithoutOwn; p == nil || *p.Input != 8 {
		t.Fatalf("without the choice the default applies: %+v", p)
	}

	row, _ = e.g.findChannel("a")
	row.UpstreamModel = "gpt-x"
	row.OfficialPrice = nil
	put("/admin/api/channels/a", row, 200)
	if p := e.adminPrice(); p == nil || p.Source != "rate_card" || *p.Input != 8 {
		t.Fatalf("another provider model: %+v", p)
	}
}

// The factor of the account applies once, in each currency, and a price that a
// limit cannot count is announced.
func TestOfficialPriceWithFactorAndCurrency(t *testing.T) {
	e := newOfficialEnv(t)
	e.save(`{"upstream_model":"gpt-y"}`, 200)
	conn := e.conn()
	conn.CostFactorBPS, conn.PreferredCurrency = new(int64(5_000)), "CNY"
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
		t.Fatalf("terms: %d %s", code, raw)
	}
	if o := e.supplier().OfficialOffers; len(o) != 1 || o[0].Price.Currency != "CNY" || *o[0].Price.Input != 3.5 || *o[0].Price.CostFactorBPS != 5_000 {
		t.Fatalf("offer: %+v", o)
	}
	e.save(`{"official_price":{"list":"openai","model":"gpt-y"}}`, 200)
	p := e.adminPrice()
	if p.Source != "official" || p.Currency != "CNY" || *p.Input != 3.5 || *p.Output != 7 || *p.CostFactorBPS != 5_000 {
		t.Fatalf("price: %+v", p)
	}
	if s := e.supplier(); s.MissingRate != "CNY" {
		t.Fatalf("the missing exchange rate is not announced: %+v", s)
	}
	limitsRequest(t, e.env, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14}}}`, 200)
	if s := e.supplier(); s.MissingRate != "" {
		t.Fatalf("with a rate: %+v", s)
	}
	if row := e.call(); row.PriceSource != "official:openai" || row.Currency != "USD" || *row.Microdollars != (3_500+2_000+700)*14/100 {
		t.Fatalf("request: %s %d %+v", row.Currency, *row.Microdollars, row)
	}
	conn = e.conn()
	conn.PreferredCurrency = "USD"
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
		t.Fatalf("terms: %d %s", code, raw)
	}
	if p := e.adminPrice(); p.Currency != "USD" || *p.Input != 0.5 {
		t.Fatalf("in USD: %+v", p)
	}
}

// A hold covers what a long request can cost, as it does without a link.
func TestOfficialPriceHoldsTheLongContextPrice(t *testing.T) {
	e := newOfficialEnv(t)
	var held int64
	hold := func(w http.ResponseWriter, _ *http.Request) {
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COALESCE(SUM(amount), 0) FROM quota_reservations WHERE user_id = 'bob'`).Scan(&held); err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":240000,"completion_tokens":100}}`)
	}
	addPoolDeployment(t, e.env, "b", chatAPI, 90, hold)
	refs, _ := json.Marshal(routeRefs(t, e.env, "b", "pool"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":{"upstream_model":"gpt-x"}}`, refs), 200)
	refs, _ = json.Marshal(routeRefs(t, e.env, "b", "pool"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":{"official_price":{"list":"openai","model":"gpt-x"}}}`, offerRevision(t, e.env, "b", `"official_price"`), refs), 200)
	body := fmt.Sprintf(`{"model":"pool","max_tokens":100,"messages":[{"role":"user","content":"%s"}]}`, strings.Repeat("word ", 240_000))
	row := limitsLedgerEvent(t, e.env, limitsRequest(t, e.env, "POST", "/v1/chat/completions", "", "kb", body, 200))
	if row.PriceSource != "official:openai" || *row.Microdollars != 240_000*6+100*8 {
		t.Fatalf("the long-context price applies: %+v", row)
	}
	if held < *row.Microdollars {
		t.Fatalf("held %d for a request that cost %d", held, *row.Microdollars)
	}
}

// A clip holds the longest input at the chosen official price, which is the peak
// price, and the entry of the maker says how long that is. The card for members,
// a limit that is too low and an answer without a maximum follow the same entry.
func TestOfficialPriceHoldsAClip(t *testing.T) {
	const window, longest = 1_000_000, 400
	e := newOfficialEnv(t)
	glm := priced("glm-9", 0.5, 1)
	glm.Context, glm.MaxOutput = window, longest
	glm.OffPeak = &catalog.OffPeakSchedule{Peak: []catalog.PeakHours{{}}, InputBps: 5_000, OutputBps: 5_000} // half the price at any hour
	e.g.Catalog.SetModels("zhipuai", glm)
	var held int64
	addPoolDeployment(t, e.env, "b", chatAPI, 90, func(w http.ResponseWriter, _ *http.Request) {
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COALESCE(SUM(amount), 0) FROM quota_reservations WHERE user_id = 'bob'`).Scan(&held); err != nil {
			t.Error(err)
		}
		writeProtocolReply(w, "openai-chat", "completion")
	})
	save := func(settings string) {
		t.Helper()
		refs, _ := json.Marshal(routeRefs(t, e.env, "b", "pool"))
		limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(t, e.env, "b", settings), refs, settings), 200)
	}
	save(`{"upstream_model":"glm-9","inputs":{"image":false}}`)
	if code, body := sendClip(t, e.env, "openai-chat", "kb"); code != 503 || !strings.Contains(body, "unpriced_model") {
		t.Fatalf("a clip without a price: %d %s", code, body)
	}

	save(`{"official_price":{"list":"zhipuai","model":"glm-9"},"inputs":{"image":true}}`)
	if v := poolCard(t, e.env, "bob").Video; v == nil || !v.Accepted {
		t.Fatalf("with the official price the card says %+v", v)
	}
	if code, body := sendClip(t, e.env, "openai-chat", "kb"); code != 200 || held != window/2+10 {
		t.Fatalf("a clip: %d, held %d, want %d: %s", code, held, window/2+10, body)
	}
	open := strings.Replace(priceChat, `"max_tokens":100,`, "", 1)
	limitsRequest(t, e.env, "POST", "/v1/chat/completions", "", "kb", open, 200)
	if held < longest || held >= window/2 {
		t.Fatalf("held %d for an answer of up to %d tokens", held, longest)
	}

	setDailyLimit(t, e.env, 1, window/2)
	if v := poolCard(t, e.env, "bob").Video; v.Accepted || v.Blocked != "spending_limit_too_low" {
		t.Fatalf("a limit below the official price of a clip: %+v", v)
	}
	if code, body := sendClip(t, e.env, "openai-chat", "kb"); code != 402 {
		t.Fatalf("a clip over the limit: %d %s", code, body)
	}
}

// The picker shows no price that the saved model would not have.
func TestPickerDoesNotPriceAModelByItsPrefix(t *testing.T) {
	e := newOfficialEnv(t)
	for _, tc := range []struct {
		provider, base, model string
		input                 float64
	}{
		{"", "https://relay.example.com/v1", "openai/gpt-x", 0},
		{"", "https://relay.example.com/v1", "gpt-x", 0},
		{"openrouter", "https://openrouter.ai/api/v1", "openai/gpt-x", 9},
		{"openrouter", "https://openrouter.ai/api/v1", "zhipuai/glm-9", 0},
	} {
		card := e.g.enrichProviderModelCard(tc.provider, tc.base, tc.model)
		if got := card.InputPerMTok; got == nil != (tc.input == 0) || got != nil && *got != tc.input {
			t.Errorf("%s at %s: %v, want %v", tc.model, tc.base, got, tc.input)
		}
	}
}

// A list price of the provider applies until an administrator chooses another one.
func TestOfficialPriceBeforeTheProvidersList(t *testing.T) {
	e := newOfficialEnv(t)
	e.readList(map[string]provider.ModelCard{"glm-9": {Price: quoteUSD(2_000_000, 3_000_000, 0), PriceStated: true}})
	if p := e.adminPrice(); p.Source != "provider" || len(e.supplier().OfficialOffers) != 2 {
		t.Fatalf("list: %+v", p)
	}
	e.save(chooseChina, 200)
	if p := e.adminPrice(); p.Source != "official" || *p.Input != 0.5 {
		t.Fatalf("choice: %+v", p)
	}
	if p := e.supplier().PriceWithoutOwn; p == nil || p.Source != "provider" || *p.Input != 2 {
		t.Fatalf("without the choice: %+v", p)
	}
}

// Members see that a price is official. They see whose only where they see
// providers, and never the account behind it.
func TestMembersSeeWhoseOfficialPriceApplies(t *testing.T) {
	e := newOfficialEnv(t)
	e.save(chooseChina, 200)
	price := func(model string) any {
		t.Helper()
		return portalPriceTestCard(t, e.env, "ka", model)["price"]
	}
	want := map[string]any{"currency": "USD", "input": 0.5, "output": 1.0, "cache_read": 0.1, "cache_write": nil, "official": true,
		"list": map[string]any{"id": "zhipuai", "name": "Zhipu AI", "display_names": map[string]any{"en": "Zhipu AI", "zh-CN": "智谱 AI"}, "site": "china", "official": true}}
	if got := price("pool"); !reflect.DeepEqual(got, want) {
		t.Errorf("with providers shown: %v, want %v", got, want)
	}

	limitsRequest(t, e.env, "PUT", "/admin/api/settings/member-visibility", "alice", "", `{"show_providers":false,"revision":0}`, 200)
	delete(want, "list")
	if got := price("pool"); !reflect.DeepEqual(got, want) {
		t.Errorf("with providers hidden: %v, want %v", got, want)
	}
	body := strings.ToLower(e.get("/portal/api/models", "", "kb").Body.String())
	for _, secret := range []string{"zhipu", "智谱", "china", "provider-a", "azure"} {
		if strings.Contains(body, secret) {
			t.Errorf("the hidden name %q is in the member's list: %s", secret, body)
		}
	}
}

// Several models of one account get their price in one write with one record.
func TestOfficialPricesForSeveralModels(t *testing.T) {
	onEachStore(t, func(t *testing.T, dsn string) {
		e := official(t, dsn, upgradeCatalog())
		conn := Connection{ID: "many", Name: "Many", BaseURL: "https://many.example.com/v1", Proxy: "direct", Deployments: []Deployment{
			{ID: "x-chat", Name: "gpt-x", Protocol: string(chatAPI), PublicModel: "x", UpstreamModel: "gpt-x"},
			{ID: "x-messages", Name: "gpt-x", Protocol: string(messagesAPI), PublicModel: "x", UpstreamModel: "gpt-x", BasePath: "/anthropic"},
			{ID: "glm", Name: "glm-9", Protocol: string(chatAPI), PublicModel: "glm", UpstreamModel: "glm-9"},
			{ID: "y", Name: "gpt-y", Protocol: string(chatAPI), PublicModel: "y", UpstreamModel: "gpt-y"},
		}}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create: %d %s", code, raw)
		}
		e.addUpgradeRoutes([]upgradeRoute{{id: "elsewhere", upstream: "gpt-x"}})
		pick := func(conn, model, list, entry string) map[string]any {
			return map[string]any{"routes": routeRefs(t, e.env, conn, model), "official_price": map[string]string{"list": list, "model": entry}}
		}
		put := func(want int, models ...map[string]any) {
			t.Helper()
			conn, _ := e.g.findConnection("many")
			body, _ := json.Marshal(map[string]any{"connection_revision": conn.Revision, "models": models})
			limitsRequest(t, e.env, "PUT", "/admin/api/suppliers/official-prices", "alice", "", string(body), want)
		}
		prices := func() (out []string) {
			for _, id := range []string{"x-chat", "x-messages", "glm", "y", "elsewhere"} {
				out = append(out, e.billed(id))
			}
			return out
		}
		none := []string{"none", "none", "none", "none", "none"}
		stale := pick("many", "glm", "zai", "glm-9")
		stale["routes"].([]map[string]any)[0]["revision"] = 7
		for name, tc := range map[string]struct {
			models []map[string]any
			want   int
		}{
			"none":                     {nil, 400},
			"a stale one":              {[]map[string]any{pick("many", "x", "openai", "gpt-x"), stale}, 409},
			"one that is not offered":  {[]map[string]any{pick("many", "x", "openai", "gpt-x"), pick("many", "glm", "openai", "gpt-x")}, 400},
			"one of another account":   {[]map[string]any{pick("many", "x", "openai", "gpt-x"), pick("elsewhere", "m-elsewhere", "openai", "gpt-x")}, 400},
			"the same one twice":       {[]map[string]any{pick("many", "glm", "zai", "glm-9"), pick("many", "glm", "zhipuai", "glm-9")}, 409},
			"half of its API formats":  {[]map[string]any{{"routes": routeRefs(t, e.env, "many", "x")[:1], "official_price": map[string]string{"list": "openai", "model": "gpt-x"}}}, 409},
			"more than an account has": {slices.Repeat([]map[string]any{pick("many", "x", "openai", "gpt-x")}, 201), 400},
		} {
			put(tc.want, tc.models...)
			if got := prices(); !slices.Equal(got, none) {
				t.Fatalf("%s: a refused write priced something: %v", name, got)
			}
		}

		before := e.watermark()
		put(200, pick("many", "x", "openai", "gpt-x"), pick("many", "glm", "zhipuai", "glm-9"))
		x := "official:openai USD 3 4 cache 0.3 above 200000: 6 8"
		if got, want := prices(), []string{x, x, "official:zhipuai USD 0.5 1", "none", "none"}; !slices.Equal(got, want) {
			t.Fatalf("prices %v, want %v", got, want)
		}
		if after := e.watermark(); after.Sequence != before.Sequence+1 {
			t.Errorf("%d writes, want one", after.Sequence-before.Sequence)
		}
		events := e.audits("supplier.official_price.choose")
		if len(events) != 1 || events[0].TargetID != "many" || len(events[0].Changes) != 3 {
			t.Fatalf("history: %+v", events)
		}
		// A price that somebody set since the page was read is not replaced.
		refs, _ := json.Marshal(routeRefs(t, e.env, "many", "y"))
		limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":%s}`, refs, ownPrice), 200)
		put(409, pick("many", "y", "openai", "gpt-y"))
		if got := e.billed("y"); got != "rate_card USD 3 10" {
			t.Fatalf("own price: %s", got)
		}
		elsewhere, _ := e.g.findConnection("elsewhere")
		body, _ := json.Marshal(map[string]any{"connection_revision": elsewhere.Revision, "models": []any{pick("elsewhere", "m-elsewhere", "openai", "gpt-x")}})
		limitsRequest(t, e.env, "PUT", "/admin/api/suppliers/official-prices", "bob", "", string(body), 403)
	})
}

// 为已有官方价的模型新增接口格式时，新路由应沿用同一供应商的官方价链接。
func TestSecondFormatInheritsOfficialPrice(t *testing.T) {
	e := newOfficialEnv(t)
	e.save(chooseChina, 200)

	// 1. 通过 PUT /admin/api/connections/{id} 为同一模型新增 Messages 格式，同时新增一个不同公开模型名的路由和一个带自定义价的路由。
	conn := e.conn()
	conn.Deployments = append(conn.Deployments,
		Deployment{ID: "a-msg", Name: "glm-9 · Claude Code", Protocol: string(messagesAPI), PublicModel: "pool", UpstreamModel: "glm-9", BasePath: "/anthropic"},
		Deployment{ID: "a-other", Name: "other", Protocol: string(chatAPI), PublicModel: "other", UpstreamModel: "glm-9"},
		Deployment{ID: "a-own", Name: "own", Protocol: string(responsesAPI), PublicModel: "pool", UpstreamModel: "glm-9",
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(2_000_000)), OutputMicrodollarsPer1M: new(int64(4_000_000))}},
	)
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
		t.Fatalf("put connection: %d %s", code, raw)
	}
	if got := e.billed("a-msg"); got != "official:zhipuai USD 0.5 1 cache 0.1" {
		t.Fatalf("new format via connection update: %s", got)
	}
	if got := e.billed("a-other"); got != "none" {
		t.Fatalf("different public model inherited official price: %s", got)
	}
	if got := e.billed("a-own"); got != "rate_card USD 2 4" {
		t.Fatalf("route with explicit rate card: %s", got)
	}

	// 2. 通过 stagePublish / expandNativeDeployments 新增接口格式时，同样沿用同一供应商的官方价链接。
	e2 := newOfficialEnv(t)
	e2.save(chooseChina, 200)
	pubConn := Connection{ID: "pub", Name: "Pub", BaseURL: "https://api.deepseek.com/v1", Proxy: "direct", Deployments: []Deployment{
		{ID: "p-chat", Name: "glm-9", Protocol: string(chatAPI), PublicModel: "glm-pub", UpstreamModel: "glm-9"},
	}}
	if code, _, raw := e2.do("POST", "/admin/api/connections", "ka", pubConn); code != http.StatusCreated {
		t.Fatalf("create pub: %d %s", code, raw)
	}
	refs, _ := json.Marshal(routeRefs(t, e2.env, "pub", "glm-pub"))
	limitsRequest(t, e2.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(t, e2.env, "pub", chooseChina), refs, chooseChina), 200)
	pubBefore, _ := e2.g.findConnection("pub")
	pubBody := fmt.Sprintf(`{"revision":%d,"probe":false,"models":[{"upstream_model":"glm-9","public_model":"glm-pub","protocols":["anthropic"]}]}`, pubBefore.Revision)
	limitsRequest(t, e2.env, "POST", "/admin/api/connections/pub/publish", "alice", "", pubBody, 200)
	pubAfter, _ := e2.g.findConnection("pub")
	var addedID string
	for _, d := range pubAfter.Deployments {
		if d.ID != "p-chat" && d.Protocol == string(messagesAPI) {
			addedID = d.ID
		}
	}
	if addedID == "" {
		t.Fatalf("publish did not add anthropic route: %+v", pubAfter.Deployments)
	}
	if got := e2.billed(addedID); got != "official:zhipuai USD 0.5 1 cache 0.1" {
		t.Fatalf("new format via publish: %s", got)
	}

	// 3. 通过 POST /admin/api/channels 挂载到已有账号的同一模型，也应沿用官方价链接。
	rowA, _ := e2.g.findChannel("a")
	ch := Channel{ID: "a-chan", Name: "a-chan", Protocol: string(responsesAPI), BaseURL: rowA.BaseURL, CredentialEnv: rowA.CredentialEnv, Proxy: rowA.Proxy,
		PublicModel: rowA.PublicModel, UpstreamModel: rowA.UpstreamModel}
	if code, _, raw := e2.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("post channel: %d %s", code, raw)
	}
	if got := e2.billed("a-chan"); got != "official:zhipuai USD 0.5 1 cache 0.1" {
		t.Fatalf("new format via post channel: %s", got)
	}
}

// 批量选用官方价时，已经拥有同一链接的路由应被跳过，仅补齐缺价路由并保存其余模型；
// 若已有路由使用不同链接，则仍返回 409 冲突。
func TestBulkOfficialPricesSkipsRoutesWithSameLink(t *testing.T) {
	onEachStore(t, func(t *testing.T, dsn string) {
		e := official(t, dsn, upgradeCatalog())
		conn := Connection{ID: "many", Name: "Many", BaseURL: "https://many.example.com/v1", Proxy: "direct", Deployments: []Deployment{
			{ID: "x-chat", Name: "gpt-x chat", Protocol: string(chatAPI), PublicModel: "x", UpstreamModel: "gpt-x"},
			{ID: "x-msg", Name: "gpt-x msg", Protocol: string(messagesAPI), PublicModel: "x", UpstreamModel: "gpt-x", BasePath: "/anthropic"},
			{ID: "glm-chat", Name: "glm chat", Protocol: string(chatAPI), PublicModel: "glm", UpstreamModel: "glm-9"},
			{ID: "glm-msg", Name: "glm msg", Protocol: string(messagesAPI), PublicModel: "glm", UpstreamModel: "glm-9", BasePath: "/anthropic"},
		}}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create: %d %s", code, raw)
		}
		// 模拟旧状态：同一模型的两条格式里只有第一条有官方价链接，第二条缺价。
		for _, q := range []string{
			`UPDATE deployment_official_prices SET list = 'openai', model = 'gpt-x' WHERE deployment_id = 'x-chat'`,
			`UPDATE deployment_official_prices SET list = 'zai', model = 'glm-9' WHERE deployment_id = 'glm-chat'`,
		} {
			if _, err := e.g.Access.SQLiteStore().DB().Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		pick := func(model, list, entry string) map[string]any {
			return map[string]any{"routes": routeRefs(t, e.env, "many", model), "official_price": map[string]string{"list": list, "model": entry}}
		}
		put := func(want int, models ...map[string]any) {
			t.Helper()
			conn, _ := e.g.findConnection("many")
			body, _ := json.Marshal(map[string]any{"connection_revision": conn.Revision, "models": models})
			limitsRequest(t, e.env, "PUT", "/admin/api/suppliers/official-prices", "alice", "", string(body), want)
		}

		// 若 glm-chat 已有 zai 链接，批量选 zhipuai（不同链接）必须返回 409 且不修改任何模型。
		put(409, pick("x", "openai", "gpt-x"), pick("glm", "zhipuai", "glm-9"))
		if got := e.billed("x-msg"); got != "none" {
			t.Fatalf("conflict should save nothing, got x-msg=%s", got)
		}

		// 选与已有路由相同的链接时，跳过已有链接的路由并补齐缺价路由。
		chatBefore, _ := e.g.findChannel("x-chat")
		put(200, pick("x", "openai", "gpt-x"), pick("glm", "zai", "glm-9"))
		wantX := "official:openai USD 3 4 cache 0.3 above 200000: 6 8"
		if got := e.billed("x-chat"); got != wantX {
			t.Fatalf("x-chat: %s", got)
		}
		if got := e.billed("x-msg"); got != wantX {
			t.Fatalf("x-msg: %s", got)
		}
		if got := e.billed("glm-msg"); got != "official:zai USD 0.6 2.2" {
			t.Fatalf("glm-msg: %s", got)
		}
		chatAfter, _ := e.g.findChannel("x-chat")
		if chatAfter.Revision != chatBefore.Revision {
			t.Fatalf("already-linked route revision changed: %d -> %d", chatBefore.Revision, chatAfter.Revision)
		}
	})
}

// 目录条目有分时价格时，网关应在 official_offers 和 official_price 上标明 peak_only；
// 没有分时价格或当前币种声明 flat 时不标明。
func TestOfficialPriceReportsPeakOnly(t *testing.T) {
	e := newOfficialEnv(t)
	ds := priced("deepseek-v4-pro", 2, 4)
	ds.OffPeak = &catalog.OffPeakSchedule{
		Peak:     []catalog.PeakHours{{Days: []string{"mon"}, StartMinuteUTC: 60, EndMinuteUTC: 240}},
		InputBps: 5_000, OutputBps: 5_000,
	}
	ds.Prices = map[string]catalog.CardCurrencyPrice{
		"CNY": {Currency: "CNY", InputMicrosPer1M: new(int64(14_000_000)), OutputMicrosPer1M: new(int64(28_000_000)), Flat: true},
	}
	e.g.Catalog.SetModels("deepseek", ds)

	type wireOffer struct {
		PeakOnly bool `json:"peak_only"`
	}
	readWire := func() (chosen *wireOffer, offers []wireOffer) {
		t.Helper()
		var body struct {
			Suppliers []struct {
				ConnectionID   string      `json:"connection_id"`
				Model          string      `json:"model"`
				OfficialPrice  *wireOffer  `json:"official_price"`
				OfficialOffers []wireOffer `json:"official_offers"`
			} `json:"suppliers"`
		}
		if err := json.NewDecoder(e.get("/admin/api/channels", "alice", "").Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		for _, s := range body.Suppliers {
			if s.ConnectionID == "a" && s.Model == "pool" {
				return s.OfficialPrice, s.OfficialOffers
			}
		}
		t.Fatal("supplier a/pool missing")
		return nil, nil
	}

	// 没有分时价格的 glm-9：peak_only 为 false。
	_, offers := readWire()
	for _, o := range offers {
		if o.PeakOnly {
			t.Fatalf("glm-9 should not be peak_only: %+v", o)
		}
	}

	// 有分时价格的 deepseek-v4-pro（USD）：offer 和已选 official_price 均为 peak_only。
	e.save(`{"upstream_model":"deepseek-v4-pro"}`, 200)
	_, offers = readWire()
	if len(offers) != 1 || !offers[0].PeakOnly {
		t.Fatalf("deepseek offer should be peak_only: %+v", offers)
	}
	e.save(`{"official_price":{"list":"deepseek","model":"deepseek-v4-pro"}}`, 200)
	if chosen, _ := readWire(); chosen == nil || !chosen.PeakOnly {
		t.Fatalf("chosen deepseek official_price should be peak_only: %+v", chosen)
	}

	// 切换到声明了 Flat 的 CNY 价格后，peak_only 为 false。
	conn := e.conn()
	conn.PreferredCurrency = "CNY"
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
		t.Fatalf("cny: %d %s", code, raw)
	}
	chosen, offers := readWire()
	if chosen == nil || chosen.PeakOnly || offers[0].PeakOnly {
		t.Fatalf("flat CNY price should not be peak_only: chosen=%+v offers=%+v", chosen, offers)
	}
}

// 账号切换为套餐后，不再把先前选过的官方价显示为 $0/$0 的 official_price；切回按量付费后恢复。
func TestPlanHidesChosenOfficialPrice(t *testing.T) {
	e := newOfficialEnv(t)
	e.save(chooseChina, 200)
	if s := e.supplier(); s.OfficialPrice == nil {
		t.Fatalf("expected official price before plan: %+v", s)
	}
	for _, mode := range []pricing.BillingMode{pricing.BillingSubscriptionQuota, pricing.BillingFreePool} {
		conn := e.conn()
		conn.BillingMode = string(mode)
		if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
			t.Fatalf("%s: %d %s", mode, code, raw)
		}
		if s := e.supplier(); s.OfficialPrice != nil || s.OfficialOffers != nil {
			t.Fatalf("%s should hide official price and offers: %+v", mode, s)
		}
		if p := e.adminPrice(); p == nil || p.Source != "plan" {
			t.Fatalf("%s admin price: %+v", mode, p)
		}
	}
	conn := e.conn()
	conn.BillingMode = string(pricing.BillingPayGo)
	if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
		t.Fatalf("paygo: %d %s", code, raw)
	}
	if s := e.supplier(); s.OfficialPrice == nil || s.OfficialPrice.Price == nil || *s.OfficialPrice.Price.Input != 0.5 {
		t.Fatalf("paygo should restore official price: %+v", s)
	}
}

// POST /admin/api/suppliers/test 必须使用与保存相同的官方价校验。
func TestSupplierTestChecksOfficialPrice(t *testing.T) {
	e := newOfficialEnv(t)
	refs, _ := json.Marshal(routeRefs(t, e.env, "a", "pool"))
	for name, settings := range map[string]string{
		"a list of a reseller": `{"official_price":{"list":"azure","model":"gpt-x"}}`,
		"another model":        `{"official_price":{"list":"openai","model":"gpt-x"}}`,
		"an unknown model":     `{"official_price":{"list":"zhipuai","model":"glm-10"}}`,
		"nothing":              `{"official_price":{"list":"","model":""}}`,
		"with an own price":    `{"official_price":{"list":"zhipuai","model":"glm-9"},` + ownPrice[1:],
	} {
		t.Run(name, func(t *testing.T) {
			limitsRequest(t, e.env, "POST", "/admin/api/suppliers/test", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":%s}`, refs, settings), 400)
		})
	}
	// 合法的官方价选项可以通过测试前校验。
	if w := limitsResponse(e.env, "POST", "/admin/api/suppliers/test", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":%s}`, refs, chooseChina)); w.Code != 200 {
		t.Fatalf("valid official_price test: %d %s", w.Code, w.Body)
	}
}
