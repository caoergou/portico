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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/pricing"
	"github.com/caoergou/portico/internal/provider"
)

const priceChat = `{"model":"pool","max_tokens":100,"messages":[{"role":"user","content":"hello"}]}`

// cachedReply uses 1,000 uncached and 4,000 cached input tokens and 100 output tokens.
func cachedReply(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5000,"completion_tokens":100,"prompt_tokens_details":{"cached_tokens":4000}}}`)
}

func quoteUSD(in, out, hit int64) *catalog.CardCurrencyPrice {
	return &catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: &in, OutputMicrosPer1M: &out, CacheReadMicrosPer1M: &hit}
}

type priceEnv struct{ *env }

// newPriceEnv has one account "a" whose provider lists its models. It
// sells "a-deployment" as the model "pool".
func newPriceEnv(t *testing.T) priceEnv {
	t.Helper()
	e := priceEnv{limitsFixture(t)}
	addPoolDeployment(t, e.env, "a", chatAPI, 20, cachedReply)
	return e
}

func (e priceEnv) limitEng() {
	e.t.Helper()
	limitsRequest(e.t, e.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000000}]}`, 200)
}

func (e priceEnv) conn() Connection {
	e.t.Helper()
	c, ok := e.g.findConnection("a")
	if !ok {
		e.t.Fatal("account missing")
	}
	return c
}

// readList stores one reading of the provider's list, as a refresh does.
func (e priceEnv) readList(cards map[string]provider.ModelCard) {
	e.t.Helper()
	e.readListOf("a", cards)
}

func (e priceEnv) readListOf(account string, cards map[string]provider.ModelCard) {
	e.t.Helper()
	list := provider.ModelList{Cards: cards}
	for id := range cards {
		list.Models = append(list.Models, id)
	}
	slices.Sort(list.Models)
	conn, ok := e.g.findConnection(account)
	if !ok {
		e.t.Fatalf("account %s missing", account)
	}
	state, _ := e.g.diffUpstreamDirectory(conn, list, "", time.Now().UTC())
	var changes access.AuditChanges
	auditListPrices(&changes, conn, state)
	if err := e.g.persistSyncState(context.Background(), conn.ID, conn.Revision, state, access.AuditEvent{
		Action: "connection.sync", TargetKind: "connection", TargetID: conn.ID, Changes: changes.List, CreatedAt: time.Now().UTC()}); err != nil {
		e.t.Fatal(err)
	}
}

func (e priceEnv) listed(price *catalog.CardCurrencyPrice) {
	e.t.Helper()
	e.readList(map[string]provider.ModelCard{"a-deployment": {Price: price, PriceStated: price != nil}})
}

func (e priceEnv) directory() supplierDirectory {
	e.t.Helper()
	w := e.get("/admin/api/channels", "alice", "")
	var out supplierDirectory
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		e.t.Fatal(err)
	}
	return out
}

// get reads as a user of the console or with a key.
func (e priceEnv) get(path, user, key string) *httptest.ResponseRecorder {
	e.t.Helper()
	w := limitsResponse(e.env, "GET", path, user, key, "")
	if w.Code != http.StatusOK {
		e.t.Fatalf("GET %s: %d %s", path, w.Code, w.Body)
	}
	return w
}

// adminPrice is the price that the model page shows.
func (e priceEnv) adminPrice() *adminModelPrice {
	e.t.Helper()
	return e.directory().Models["pool"].Price
}

// offerRevision is the revision of the account, as a request sends it that chooses an
// official price. It is empty for other settings.
func offerRevision(t *testing.T, e *env, account, settings string) string {
	t.Helper()
	conn, ok := e.g.findConnection(account)
	if !ok {
		t.Fatalf("account %s missing", account)
	}
	if !strings.Contains(settings, `"official_price"`) {
		return ""
	}
	return fmt.Sprintf(`"connection_revision":%d,`, conn.Revision)
}

func (e priceEnv) save(settings string, want int) string {
	e.t.Helper()
	refs, _ := json.Marshal(routeRefs(e.t, e.env, "a", "pool"))
	return limitsRequest(e.t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":%s}`, offerRevision(e.t, e.env, "a", settings), refs, settings), want).Body.String()
}

func (e priceEnv) call() meter.LedgerEvent {
	e.t.Helper()
	return limitsLedgerEvent(e.t, e.env, limitsRequest(e.t, e.env, "POST", "/v1/chat/completions", "", "kb", priceChat, 200))
}

func (e priceEnv) refused() {
	e.t.Helper()
	readActionable(e.t, limitsResponse(e.env, "POST", "/v1/chat/completions", "", "kb", priceChat), 503, "unpriced_model")
}

func TestProviderListPriceAppliesToTheNextRequest(t *testing.T) {
	e := newPriceEnv(t)
	e.limitEng()
	e.refused()
	if d := e.directory(); d.Models["pool"].UnpricedEffect != unpricedRefused || !d.of(t, "a", "pool").Unpriced || d.of(t, "a", "pool").PriceOffer != nil {
		t.Fatalf("a model without a price: %+v", d.Models["pool"])
	}

	before := time.Now().UTC().Add(-time.Second)
	e.listed(quoteUSD(2_000_000, 10_000_000, 500_000))
	d := e.directory()
	price := d.Models["pool"].Price
	if price == nil || price.Source != "provider" || *price.Input != 2 || *price.Output != 10 || *price.CacheRead != 0.5 || price.ReadAt == nil || price.ReadAt.Before(before) {
		t.Fatalf("price on the page: %+v", price)
	}
	if d.Models["pool"].UnpricedEffect != "" || d.of(t, "a", "pool").Unpriced {
		t.Fatalf("still shown as a model without a price: %+v", d.Models["pool"])
	}
	first := e.call()
	if first.Microdollars == nil || *first.Microdollars != 2_000+2_000+1_000 || first.CostPending || first.PriceSource != "provider" {
		t.Fatalf("request: %+v", first)
	}

	// A changed price is recorded and leaves settled requests alone.
	e.listed(quoteUSD(4_000_000, 10_000_000, 500_000))
	second := e.call()
	if *second.Microdollars != 4_000+2_000+1_000 {
		t.Fatalf("the next request must use the new price: %d", *second.Microdollars)
	}
	rows, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: first.RequestID})
	if err != nil || len(rows) != 1 || *rows[0].Microdollars != *first.Microdollars {
		t.Fatalf("a settled request changed: %+v %v", rows, err)
	}
	events := syncAuditEvents(t, e.env, "a")
	i := slices.IndexFunc(events, func(ev access.AuditEvent) bool {
		return slices.ContainsFunc(ev.Changes, func(c access.AuditChange) bool {
			return c.Subject == "a-deployment" && c.Field == "list_price" && strings.Contains(c.From, "2") && strings.Contains(c.To, "4")
		})
	})
	if len(events) != 2 || i < 0 {
		t.Fatalf("the change of the price is not recorded: %+v", events)
	}
}

func TestListPriceSurvivesWhatSaysNothingAboutIt(t *testing.T) {
	e := newPriceEnv(t)
	e.listed(quoteUSD(2_000_000, 10_000_000, 500_000))
	at := *e.adminPrice().ReadAt
	kept := func(step string) {
		t.Helper()
		if p := e.adminPrice(); p == nil || p.Source != "provider" || *p.Input != 2 || !p.ReadAt.Equal(at) {
			t.Fatalf("%s: the last price and its date must stay: %+v", step, p)
		}
	}
	// The upstream answers with something that is no model list.
	if _, _, err := e.g.syncConnection(context.Background(), e.conn(), auditActorContext{actor: "test"}); err == nil {
		t.Fatal("the read must fail")
	}
	if e.conn().SyncState.LastError == "" {
		t.Fatal("the failure is not recorded")
	}
	kept("failed read")
	e.listed(nil)
	kept("list without prices")
	e.readList(map[string]provider.ModelCard{"other": {}})
	kept("model gone from the list")
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	kept("restart")

	// A price that is stated and not understood is unknown, not the old one.
	e.readList(map[string]provider.ModelCard{"a-deployment": {PriceStated: true}})
	if p := e.adminPrice(); p != nil {
		t.Fatalf("an unclear price: %+v", p)
	}
}

// Another region has another price list.
func TestListPriceBelongsToOneAddress(t *testing.T) {
	e := newPriceEnv(t)
	id := "qwen"
	const beijing, singapore = "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "https://ws-demo.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1"
	conn := Connection{ID: "q", ProviderID: &id, BaseURL: beijing, Deployments: []Deployment{{ID: "q-1", Protocol: "openai-chat", PublicModel: "m", UpstreamModel: "m"}}}
	read := func(card provider.ModelCard) {
		conn.SyncState, _ = e.g.diffUpstreamDirectory(conn, provider.ModelList{Models: []string{"m"}, Cards: map[string]provider.ModelCard{"m": card}}, "", time.Now())
	}
	known := func() bool {
		row, err := conn.channel(conn.Deployments[0])
		if err != nil {
			t.Fatal(err)
		}
		return e.g.resolveAdminModelPrice(row, "alibaba") != nil
	}
	read(provider.ModelCard{Price: quoteUSD(1, 2, 3), PriceStated: true})
	if !known() {
		t.Fatal("the price of the list is missing")
	}
	conn.BaseURL = singapore
	if known() {
		t.Fatal("the price of another region was used")
	}
	read(provider.ModelCard{})
	if known() {
		t.Fatal("a list without prices brought back the price of another region")
	}
}

// Versions before this one read the stored list without the added fields.
func TestStoredListPricesAreReadableByThePreviousVersion(t *testing.T) {
	e := newPriceEnv(t)
	e.listed(quoteUSD(1, 2, 3))
	var old struct {
		LastSyncedAt *time.Time `json:"last_synced_at"`
		Upstream     []struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		} `json:"upstream"`
	}
	if err := json.Unmarshal([]byte(*encodeSyncState(e.conn().SyncState)), &old); err != nil || old.LastSyncedAt == nil || len(old.Upstream) != 1 || old.Upstream[0].ID != "a-deployment" {
		t.Fatalf("%v %+v", err, old)
	}
	// And a state stored by it has no price here.
	state := decodeSyncState(strPtrOrNil(`{"last_synced_at":"2026-12-01T00:00:00Z","upstream":[{"id":"m","status":"new"}]}`))
	if state == nil || state.listed["m"].price != nil {
		t.Fatalf("old state: %+v", state)
	}
}

func TestEveryViewUsesTheSamePriceAndSource(t *testing.T) {
	e := newPriceEnv(t)
	e.limitEng()
	e.g.Catalog.SetModels("other", priced("a-deployment", 90, 90)) // another provider's price
	for _, tc := range []struct {
		name   string
		apply  func()
		source string
		input  float64
	}{
		{"provider", func() { e.listed(quoteUSD(2_000_000, 10_000_000, 500_000)) }, "provider", 2},
		{"own", func() {
			e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":3000000,"output_microdollars_per_1m":10000000,"cache_read_microdollars_per_1m":500000}}`, 200)
		}, "rate_card", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.apply()
			page := e.adminPrice()
			if page == nil || page.Source != tc.source || *page.Input != tc.input {
				t.Fatalf("model page: %+v", page)
			}
			var member struct{ Models []map[string]any }
			w := e.get("/portal/api/models", "bob", "")
			if err := json.Unmarshal(w.Body.Bytes(), &member); err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(member.Models, func(m map[string]any) bool { return m["id"] == "pool" })
			if i < 0 || !strings.Contains(fmt.Sprint(member.Models[i]), fmt.Sprintf("input:%v", tc.input)) {
				t.Fatalf("member page: %s", w.Body)
			}
			row := e.call()
			want := int64(math.Round(tc.input*1_000)) + 2_000 + 1_000
			if row.PriceSource != tc.source || row.Microdollars == nil || *row.Microdollars != want {
				t.Fatalf("settled with %q %v, want %q %d", row.PriceSource, row.Microdollars, tc.source, want)
			}
			export := e.get("/admin/api/usage/export.csv?request_id="+row.RequestID, "alice", "")
			lines, err := csv.NewReader(strings.NewReader(strings.TrimPrefix(export.Body.String(), "\ufeff"))).ReadAll()
			if err != nil || len(lines) < 2 {
				t.Fatalf("export: %v %s", err, export.Body)
			}
			source, cost := slices.Index(lines[0], "x_portico_price_source"), slices.Index(lines[0], "BilledCost")
			if lines[1][source] != tc.source || !strings.HasPrefix(lines[1][cost], fmt.Sprintf("%g", float64(want)/1e6)) {
				t.Fatalf("export row: %v", lines[1])
			}
		})
	}
	// The hold of a limit uses it as well: 500 are left, and the answer can cost 1,000.
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e.env, "PUT", limitsGroup+"eng", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":11500}]}`, 200)
	readActionable(t, limitsResponse(e.env, "POST", "/v1/chat/completions", "", "kb", priceChat), 402, "budget_exhausted")
}

func TestOwnPriceWithCachePricesGivesAKnownCost(t *testing.T) {
	e := newPriceEnv(t)
	const own = `{"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":10000000%s}}`
	e.save(fmt.Sprintf(own, ""), 200)
	if row := e.call(); row.Microdollars != nil || !row.CostPending {
		t.Fatalf("cached tokens without a price have an unknown cost: %+v", row)
	}
	e.save(fmt.Sprintf(own, `,"cache_read_microdollars_per_1m":500000`), 200)
	if row := e.call(); row.Microdollars == nil || *row.Microdollars != 1_000+2_000+1_000 || row.CostPending {
		t.Fatalf("with a cache price: %+v", row)
	}
}

func TestOwnPriceCanBeRemoved(t *testing.T) {
	e := newPriceEnv(t)
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":1000000}}`, 200)
	if s := e.directory().of(t, "a", "pool"); !s.OwnPrice || s.PriceWithoutOwn != nil {
		t.Fatalf("without another price: %+v", s)
	}
	e.listed(quoteUSD(2_000_000, 10_000_000, 500_000))
	s := e.directory().of(t, "a", "pool")
	if !s.OwnPrice || s.PriceWithoutOwn == nil || s.PriceWithoutOwn.Source != "provider" || *s.PriceWithoutOwn.Input != 2 {
		t.Fatalf("the price that applies then: %+v", s)
	}
	if p := e.adminPrice(); p.Source != "rate_card" || *p.Input != 1 {
		t.Fatalf("the list changed the administrator's price: %+v", p)
	}
	e.save(`{"clear_rate_card":true}`, 200)
	if s := e.directory().of(t, "a", "pool"); s.OwnPrice || s.PriceWithoutOwn != nil {
		t.Fatalf("after the removal: %+v", s)
	}
	if p := e.adminPrice(); p == nil || p.Source != "provider" || *p.Input != 2 {
		t.Fatalf("after the removal: %+v", p)
	}
}

// A model of an account with a default price returns to that price, unless it is
// the only model: then the default was its own price.
func TestPriceAfterTheOwnOneFollowsTheAccountDefault(t *testing.T) {
	e := newPriceEnv(t)
	setDefault := func(more ...Deployment) {
		t.Helper()
		conn := e.conn()
		conn.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(8_000_000)), OutputMicrodollarsPer1M: new(int64(9_000_000))}
		conn.Deployments = append(conn.Deployments, more...)
		if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
			t.Fatalf("account default: %d %s", code, raw)
		}
	}
	const own = `{"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":1000000}}`
	setDefault()
	e.save(own, 200)
	if s := e.directory().of(t, "a", "pool"); !s.OwnPrice || s.PriceWithoutOwn != nil {
		t.Fatalf("as the only model: %+v", s.PriceWithoutOwn)
	}
	e.save(`{"clear_rate_card":true}`, 200)
	if p := e.adminPrice(); p != nil {
		t.Fatalf("after the removal: %+v", p)
	}

	setDefault(Deployment{ID: "a-2", Name: "Second", Protocol: "openai-chat", PublicModel: "second", UpstreamModel: "second"})
	e.save(own, 200)
	if p := e.directory().of(t, "a", "pool").PriceWithoutOwn; p == nil || *p.Input != 8 {
		t.Fatalf("with a second model: %+v", p)
	}
	e.save(`{"clear_rate_card":true}`, 200)
	if p := e.adminPrice(); p == nil || *p.Input != 8 {
		t.Fatalf("after the removal: %+v", p)
	}
}

func TestDatedVersionOffersThePriceOfItsModel(t *testing.T) {
	e := newPriceEnv(t)
	e.limitEng()
	e.save(`{"upstream_model":"model-max-0902"}`, 200)
	undated := func(card provider.ModelCard) {
		e.readList(map[string]provider.ModelCard{"model-max": card, "model-max-0902": {}})
	}
	offer := func() *priceOffer { return e.directory().of(t, "a", "pool").PriceOffer }

	if o := offer(); o != nil {
		t.Fatalf("the other model is missing: %+v", o)
	}
	undated(provider.ModelCard{})
	if o := offer(); o != nil {
		t.Fatalf("the other model has no price: %+v", o)
	}
	e.g.Catalog.SetModels("deepseek", priced("model-max", 1, 2))
	if o := offer(); o != nil {
		t.Fatalf("the other model belongs to another provider: %+v", o)
	}
	e.save(`{"base_model":"model-max"}`, 400)

	undated(provider.ModelCard{Price: quoteUSD(2_000_000, 10_000_000, 500_000), PriceStated: true})
	o := offer()
	if o == nil || o.Model != "model-max" || o.Price == nil || *o.Price.Input != 2 || *o.Price.CacheRead != 0.5 {
		t.Fatalf("offer: %+v", o)
	}
	// The administrator sees where the price comes from before accepting it.
	if o.Price.Source != "provider" || o.Price.ReadAt == nil || o.Price.BaseModel != "" {
		t.Fatalf("source of the offer: %+v", o.Price)
	}
	if p := e.adminPrice(); p != nil {
		t.Fatalf("priced before an administrator accepted: %+v", p)
	}
	e.refused()

	e.save(`{"base_model":"model-max"}`, 200)
	d := e.directory()
	if p := d.Models["pool"].Price; p == nil || p.Source != "base_model" || p.BaseModel != "model-max" || *p.Input != 2 {
		t.Fatalf("accepted price: %+v", p)
	}
	if d.of(t, "a", "pool").PriceOffer != nil || d.Models["pool"].UnpricedEffect != "" {
		t.Fatalf("after the acceptance: %+v", d.of(t, "a", "pool"))
	}
	if row := e.call(); row.PriceSource != "base_model" || row.Microdollars == nil || *row.Microdollars != 5_000 {
		t.Fatalf("request: %+v", row)
	}
	// Its own price comes first.
	e.readList(map[string]provider.ModelCard{"model-max-0902": {Price: quoteUSD(7_000_000, 7_000_000, 7_000_000), PriceStated: true}})
	if p := e.adminPrice(); p.Source != "provider" || *p.Input != 7 {
		t.Fatalf("the version's own price: %+v", p)
	}
	e.readList(map[string]provider.ModelCard{"model-max-0902": {PriceStated: true}})
	e.save(`{"base_model":""}`, 200)
	e.refused()
	// Another provider model does not keep the accepted price.
	e.save(`{"base_model":"model-max"}`, 200)
	e.save(`{"upstream_model":"unrelated"}`, 200)
	if p := e.adminPrice(); p != nil {
		t.Fatalf("another model kept the accepted price: %+v", p)
	}
}

// An offer names the source and the date of the price behind it, also when the
// account has a cost factor.
func TestOfferNamesTheSourceOfThePrice(t *testing.T) {
	e := newPriceEnv(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("alibaba-cn", priced("model-max", 2, 10))
	conn := e.conn()
	row, err := conn.channel(conn.Deployments[0])
	if err != nil {
		t.Fatal(err)
	}
	row.UpstreamModel, row.RateCard = "model-max-0902", nil
	read := time.Now().UTC().Truncate(time.Second)
	listed := map[string]listedModel{"model-max": {price: &pricing.ListedPrice{CardCurrencyPrice: *quoteUSD(4_000_000, 8_000_000, 0), ReadAt: read}}}
	for name, tc := range map[string]struct {
		listed map[string]listedModel
		factor *int64
		source string
		readAt *time.Time
		input  float64
	}{
		"catalog":               {nil, nil, "catalog", nil, 2},
		"catalog with a factor": {nil, new(int64(5_000)), "catalog", nil, 1},
		"list":                  {listed, nil, "provider", &read, 4},
		"list with a factor":    {listed, new(int64(5_000)), "provider", &read, 2},
	} {
		row.listed, row.billingPolicy.CostFactorBPS = tc.listed, tc.factor
		o := e.g.offerPrice(row, "alibaba-cn")
		if o == nil || o.Model != "model-max" || o.Price.Source != tc.source || o.Price.BaseModel != "" || *o.Price.Input != tc.input ||
			(o.Price.ReadAt == nil) != (tc.readAt == nil) || tc.readAt != nil && !o.Price.ReadAt.Equal(*tc.readAt) {
			t.Errorf("%s: %+v", name, o)
		}
	}
}

// A cost factor changes the amounts. The page still names where the price comes
// from, and the accepted price of another model can be removed again.
func TestCostFactorKeepsTheSourceOnTheModelPage(t *testing.T) {
	for _, factor := range []*int64{nil, new(int64(5_000))} {
		e := newPriceEnv(t)
		e.limitEng()
		e.save(`{"upstream_model":"model-max-0902"}`, 200)
		conn := e.conn()
		conn.CostFactorBPS = factor
		if code, _, raw := e.do("PUT", "/admin/api/connections/a", "ka", conn); code != http.StatusOK {
			t.Fatalf("factor: %d %s", code, raw)
		}
		share, settled := 1.0, func(source string) string { return source }
		if factor != nil {
			share, settled = 0.5, func(string) string { return "rate_card" }
		}
		check := func(source, base string, input float64) {
			t.Helper()
			p := e.adminPrice()
			if p == nil || p.Source != source || p.BaseModel != base || *p.Input != input*share || !reflect.DeepEqual(p.CostFactorBPS, factor) {
				t.Fatalf("%s with the factor %v: %+v", source, share, p)
			}
			if row := e.call(); row.PriceSource != settled(source) {
				t.Fatalf("%s with the factor %v settled as %q", source, share, row.PriceSource)
			}
		}
		stated := provider.ModelCard{Price: quoteUSD(2_000_000, 10_000_000, 500_000), PriceStated: true}
		e.readList(map[string]provider.ModelCard{"model-max": stated, "model-max-0902": {}})
		if o := e.directory().of(t, "a", "pool").PriceOffer; o == nil || o.Price.Source != "provider" || !reflect.DeepEqual(o.Price.CostFactorBPS, factor) {
			t.Fatalf("offer: %+v", o)
		}
		e.save(`{"base_model":"model-max"}`, 200)
		check("base_model", "model-max", 2)
		e.save(`{"base_model":""}`, 200)
		if p := e.adminPrice(); p != nil {
			t.Fatalf("after the removal: %+v", p)
		}
		e.readList(map[string]provider.ModelCard{"model-max-0902": stated})
		check("provider", "", 2)

		// A factor never changes the administrator's own price.
		e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":3000000,"output_microdollars_per_1m":10000000,"cache_read_microdollars_per_1m":500000}}`, 200)
		if p := e.adminPrice(); p.Source != "rate_card" || *p.Input != 3 || p.CostFactorBPS != nil {
			t.Fatalf("own price: %+v", p)
		}
		if p := e.directory().of(t, "a", "pool").PriceWithoutOwn; p == nil || p.Source != "provider" || !reflect.DeepEqual(p.CostFactorBPS, factor) {
			t.Fatalf("the price after the own one: %+v", p)
		}
	}
}

// The public catalog knows a custom endpoint by the models it lists there. A
// request looks for the sold model, so the check of an accepted one must too:
// otherwise it accepts a price that no request gets.
func TestAcceptedPriceIsTheOneARequestGets(t *testing.T) {
	e := newPriceEnv(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"house":{"api":"https://models.example.com/v1","models":{"model-max":{"cost":{"input":1,"output":2}}}}}`)
	}))
	defer server.Close()
	if err := e.g.Catalog.Load(context.Background(), server.URL); err != nil {
		t.Fatal(err)
	}
	const base = "https://models.example.com/v1"
	if d := e.g.describeDestination(base, "model-max"); d.CatalogID != "house" {
		t.Fatalf("the endpoint is not known: %+v", d)
	}
	ch := Channel{ID: "h", Name: "House", Protocol: "openai-chat", BaseURL: base, PublicModel: "max", UpstreamModel: "model-max-0902", Enabled: true}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}
	if o := e.directory().of(t, "h", "max").PriceOffer; o != nil {
		t.Fatalf("offer: %+v", o)
	}
	refs, _ := json.Marshal(routeRefs(t, e.env, "h", "max"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":{"base_model":"model-max"}}`, refs), 400)
}

func TestModelOfAnotherProviderComesWithoutAnyPrice(t *testing.T) {
	m := priced("model-max", 1, 2)
	m.Cache, m.CacheWrite, m.ExplicitCacheRead = new(0.1), new(1.5), new(0.2)
	m.Tiers = []catalog.CostTier{{AboveTokens: 1, Input: new(3.0)}}
	m.OffPeak = &catalog.OffPeakSchedule{InputBps: 5_000}
	m.LaterPrices = []catalog.LaterPrice{{From: "2027-01-01"}}
	m.Prices = map[string]catalog.CardCurrencyPrice{"CNY": {}}
	m.ExplicitCacheReadBps, m.CacheWrite1hBps, m.Context = 1_000, 20_000, 7
	if got, want := *withoutPrice(m), (catalog.Model{ID: m.ID, Name: m.Name, Context: 7}); !reflect.DeepEqual(got, want) {
		t.Fatalf("%+v", got)
	}
}

func TestUnpricedEffect(t *testing.T) {
	e := newPriceEnv(t)
	effect := func() string { t.Helper(); return e.directory().Models["pool"].UnpricedEffect }
	if got := effect(); got != unpricedRefused {
		t.Fatalf("no price at all: %q", got)
	}
	pricedPoolDeployment(t, e.env, "b", 5, poolReply(chatAPI))
	if got := effect(); got != unpricedSkipped {
		t.Fatalf("one of two providers has a price: %q", got)
	}
	switchOn := func(conn string, on bool) {
		t.Helper()
		refs, _ := json.Marshal(routeRefs(t, e.env, conn, "pool"))
		limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"enabled":%t}`, refs, on), 200)
	}
	switchOn("b", false)
	if got := effect(); got != unpricedRefused {
		t.Fatalf("the priced provider is off: %q", got)
	}
	limitsRequest(t, e.env, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	if got := effect(); got != unpricedUnknown {
		t.Fatalf("a model outside the limits: %q", got)
	}
	switchOn("a", false)
	if got := effect(); got != "" {
		t.Fatalf("a model that is off: %q", got)
	}
}

// The case that started this: the provider sells a dated version that the
// public catalog did not list. The currency stays USD, also with an exchange rate
// for CNY, and an administrator's own price stays in front of the bundled one.
func TestBundledDatedVersionIsPricedInBothRegions(t *testing.T) {
	const model = "qwen3.8-max-0902"
	for region, tc := range map[string]struct {
		base       string
		input, hit float64
	}{
		"Beijing":              {"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", 1.65, 0.20625},
		"Singapore":            {"https://ws-demo.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", 2, 0.25},
		"Beijing, public host": {"https://dashscope.aliyuncs.com/compatible-mode/v1", 1.65, 0.20625},
	} {
		t.Run(region, func(t *testing.T) {
			e := newPriceEnv(t)
			e.g.Catalog = catalog.NewEmbedded()
			e.limitEng()
			limitsRequest(t, e.env, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.14}}}`, 200)
			ch := Channel{ID: "q", Name: "Region", Protocol: "openai-chat", BaseURL: tc.base, PublicModel: model, UpstreamModel: model, Enabled: true}
			if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, raw)
			}
			billed := func() pricing.ResolvedRates {
				rows := e.g.channels.snapshot()
				row := rows[slices.IndexFunc(rows, func(c Channel) bool { return c.ID == "q" })]
				c := candidate{m: row.manifest(), upstream: row.UpstreamModel, revision: 1, rateCard: row.RateCard}
				return e.g.resolveAttemptRates(c, e.g.describeDestination(row.BaseURL, row.UpstreamModel).CatalogID).managed
			}
			p := e.directory().Models[model].Price
			if p == nil || p.Source != "catalog" || p.Currency != "USD" || *p.Input != tc.input || *p.CacheRead != tc.hit || p.CacheWrite == nil {
				t.Fatalf("price: %+v", p)
			}
			if day := e.g.Catalog.Status()["snapshot_captured_at"]; p.ReadAt == nil || p.ReadAt.Format(time.DateOnly) != day {
				t.Fatalf("date of the price: %v, want %v", p.ReadAt, day)
			}
			if r := billed(); r.Source != pricing.SourceCatalog || r.Currency != "USD" || float64(*r.InputMicrodollarsPer1M) != tc.input*1e6 {
				t.Fatalf("price of a request: %+v", r)
			}
			// Member lists hide what a limit would refuse.
			if w := e.get("/v1/models", "", "kb"); !strings.Contains(w.Body.String(), model) || strings.Contains(w.Body.String(), `"pool"`) {
				t.Fatalf("models of a member with a limit: %s", w.Body)
			}
			refs, _ := json.Marshal(routeRefs(t, e.env, "q", model))
			limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"settings":{"rate_card":{"currency":"USD","input_microdollars_per_1m":7000000,"output_microdollars_per_1m":8000000}}}`, refs), 200)
			if p, r := e.directory().Models[model].Price, billed(); p.Source != "rate_card" || *p.Input != 7 || r.Source != pricing.SourceRateCard || *r.InputMicrodollarsPer1M != 7_000_000 {
				t.Fatalf("own price: %+v %+v", p, r)
			}
		})
	}
}

// Some prices in CNY are bundled beside the ones in USD. They apply only to an
// account that asks for CNY; without a preference every price stays what it was.
func TestAccountGetsThePriceInTheCurrencyItAsksFor(t *testing.T) {
	e := newPriceEnv(t)
	e.g.Catalog = catalog.NewEmbedded()
	setRates(t, e.env, 0, `{"CNY":0.14}`, "USD")
	type quote struct {
		currency                  string
		input, output, hit, write float64
	}
	cny := quote{"CNY", 12, 36, 1.5, 15}
	usd := map[string]quote{
		"qwen3.8-max":            {"USD", 1.77744, 5.33231, 0.22218, 2.22179},
		"qwen3.8-max-0902":       {"USD", 1.65, 4.951, 0.20625, 2.0625},
		"qwen3.8-max-2026-09-02": {"USD", 1.65, 4.951, 0.20625, 2.0625},
	}
	conn := Connection{ID: "beijing", Name: "Beijing", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1"}
	for id := range usd {
		conn.Deployments = append(conn.Deployments, Deployment{ID: strings.ReplaceAll(id, ".", "-"), Name: id, Protocol: "openai-chat", PublicModel: id, UpstreamModel: id})
	}
	// Without a price in CNY the one in USD applies.
	conn.Deployments = append(conn.Deployments, Deployment{ID: "other", Name: "Other", Protocol: "openai-chat", PublicModel: "other", UpstreamModel: "glm-5.2"})
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}
	other := e.directory().Models["other"].Price
	for _, currency := range []string{"", "CNY", "USD", ""} {
		conn, _ := e.g.findConnection("beijing")
		conn.PreferredCurrency = currency
		if code, _, raw := e.do("PUT", "/admin/api/connections/beijing", "ka", conn); code != http.StatusOK {
			t.Fatalf("%q: %d %s", currency, code, raw)
		}
		page := e.directory()
		for id, want := range usd {
			if currency == "CNY" {
				want = cny
			}
			p := page.Models[id].Price
			if p == nil || p.Source != "catalog" || (quote{p.Currency, *p.Input, *p.Output, *p.CacheRead, *p.CacheWrite}) != want {
				t.Errorf("%s with the preference %q: %+v, want %+v", id, currency, p, want)
			}
			row, _ := e.g.findChannel(strings.ReplaceAll(id, ".", "-"))
			c := candidate{m: row.manifest(), upstream: row.UpstreamModel, revision: 1, billingPolicy: row.billingPolicy}
			r := e.g.resolveAttemptRates(c, e.g.describeDestination(row.BaseURL, row.UpstreamModel).CatalogID).managed
			if r.Currency != want.currency || *perMillion(r.InputMicrodollarsPer1M) != want.input || *perMillion(r.OutputMicrodollarsPer1M) != want.output {
				t.Errorf("a request of %s with the preference %q: %+v", id, currency, r)
			}
		}
		if p := page.Models["other"].Price; p == nil || p.Currency != "USD" || !reflect.DeepEqual(p, other) {
			t.Errorf("a model without a price in CNY: %+v, want %+v", p, other)
		}
	}
}

// The end of the response decides between the peak price and the lower one. The
// hold does not know it yet, so it uses the peak price.
func TestOffPeakPriceFollowsTheEndOfTheResponse(t *testing.T) {
	e := priceEnv{limitsFixture(t)}
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	var clock atomic.Int64
	at := func(d time.Duration) { clock.Store(noon.Add(d).UnixNano()) }
	at(0)
	e.g.router().now = func() time.Time { return time.Unix(0, clock.Load()) }
	end := time.Duration(0)
	addPoolDeployment(t, e.env, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
		at(end)
		cachedReply(w, r)
	})
	e.limitEng()
	row := e.g.channels.snapshot()[0]
	listID := e.g.describeChannelDestination(row).CatalogID
	model := priced("a-deployment", 2, 10)
	model.Cache = new(0.5)
	model.OffPeak = &catalog.OffPeakSchedule{InputBps: 5_000, OutputBps: 5_000, Label: "half at other times",
		Peak: []catalog.PeakHours{{Days: []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}, StartMinuteUTC: 0, EndMinuteUTC: 12 * 60}}}
	e.g.Catalog.SetModels(listID, model)

	const full = 2_000 + 2_000 + 1_000
	for name, tc := range map[string]struct {
		start, end time.Duration
		want       int64
	}{
		"in peak hours":         {-2 * time.Hour, -time.Hour, full},
		"from peak to off-peak": {-time.Minute, 0, full / 2},
		"off-peak":              {time.Hour, 2 * time.Hour, full / 2},
	} {
		at(tc.start)
		end = tc.end
		held := e.g.resolveAttemptRates(candidate{m: row.manifest(), upstream: row.UpstreamModel, revision: 1}, listID).managed
		if *held.InputMicrodollarsPer1M != 2_000_000 {
			t.Errorf("%s: held at %d, want the peak price", name, *held.InputMicrodollarsPer1M)
		}
		if ev := e.call(); ev.Microdollars == nil || *ev.Microdollars != tc.want || ev.PriceSource != "catalog" {
			t.Errorf("%s: %+v, want %d", name, ev.Microdollars, tc.want)
		}
	}
	if s := e.directory().Models["pool"]; *s.Price.Input != 2 || s.OffPeak == nil || s.OffPeak.Label == "" {
		t.Errorf("the model page shows the peak price and its hours: %+v", s.Price)
	}
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":3000000,"output_microdollars_per_1m":10000000,"cache_read_microdollars_per_1m":500000}}`, 200)
	if s := e.directory().Models["pool"]; s.OffPeak != nil {
		t.Errorf("an own price has no discount: %+v", s.OffPeak)
	}
}

// A replica that serves requests notices a changed list.
func TestReplicaPicksUpAChangedListPrice(t *testing.T) {
	e := newPriceEnv(t)
	mark := func() access.ConfigRevisionWatermark {
		t.Helper()
		m, err := e.g.Access.SQLiteStore().ConfigRevisionWatermark(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	before := mark()
	e.listed(quoteUSD(1, 2, 3))
	if after := mark(); after == before {
		t.Fatalf("the watermark did not change: %+v", after)
	}
}

func TestPostgresListPriceReachesAnotherReplica(t *testing.T) {
	dsn := postgresTestDSN(t)
	e := priceEnv{postgresFixture(t, dsn)}
	addPoolDeployment(t, e.env, "a", chatAPI, 20, cachedReply)
	replica := priceEnv{postgresFixture(t, dsn)}
	seen, _, err := replica.g.RefreshIfChanged(context.Background(), nil)
	if err != nil || replica.adminPrice() != nil {
		t.Fatalf("before the list was read: %v", err)
	}
	e.listed(quoteUSD(2_000_000, 10_000_000, 500_000))
	if _, changed, err := replica.g.RefreshIfChanged(context.Background(), &seen); err != nil || !changed {
		t.Fatalf("the replica did not notice the list: %t %v", changed, err)
	}
	if p := replica.adminPrice(); p == nil || p.Source != "provider" || *p.Input != 2 {
		t.Fatalf("price at the replica: %+v", p)
	}
}

// The price form says what follows when it is left empty. That depends on the
// other providers of the model and on whether limits cover it.
func TestAProviderSaysWhatFollowsWithoutAPrice(t *testing.T) {
	e := newPriceEnv(t)
	expect := func(when, want string) {
		t.Helper()
		if got := e.directory().of(t, "a", "pool").UnpricedEffect; got != want {
			t.Errorf("%s: %q, want %q", when, got, want)
		}
	}
	expect("no price, and no other provider", unpricedRefused)
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000}}`, 200)
	expect("only an own price", unpricedRefused)
	pricedPoolDeployment(t, e.env, "b", 5, poolReply(chatAPI))
	expect("another provider has a price", unpricedSkipped)
	refs, _ := json.Marshal(routeRefs(t, e.env, "b", "pool"))
	limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{"routes":%s,"enabled":false}`, refs), 200)
	expect("the other provider is off", unpricedRefused)
	limitsRequest(t, e.env, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	expect("no limit covers the model", unpricedUnknown)
	e.listed(&catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: new(int64(1)), OutputMicrosPer1M: new(int64(2))})
	expect("the price of the provider's list applies then", "")
}
