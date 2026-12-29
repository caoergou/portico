package gateway

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/pricing"
	"github.com/caoergou/portico/internal/provider"
)

// onEachStore runs a test on SQLite and on PostgreSQL.
func onEachStore(t *testing.T, run func(t *testing.T, dsn string)) {
	t.Helper()
	t.Run("sqlite", func(t *testing.T) { run(t, filepath.Join(t.TempDir(), "portico.db")) })
	t.Run("postgres", func(t *testing.T) { run(t, postgresTestDSN(t)) })
}

// official opens a gateway with the catalog on a database.
func official(t *testing.T, dsn string, cat *catalog.Catalog) priceEnv {
	t.Helper()
	e := priceEnv{postgresFixture(t, dsn)} // opens either database
	e.g.Catalog = cat
	return e
}

// stop closes the database, which SQLite opens for one process only.
func (e priceEnv) stop() {
	e.t.Helper()
	e.g.Bus.Wait()
	if err := e.g.Access.Close(); err != nil {
		e.t.Fatal(err)
	}
}

// asEarlierVersion leaves the database as an earlier version does, which has no
// table for official prices.
func (e priceEnv) asEarlierVersion() {
	e.t.Helper()
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`DROP TABLE deployment_official_prices`); err != nil {
		e.t.Fatal(err)
	}
	e.stop()
}

type upgradeRoute struct {
	id, upstream  string
	base          string // an address of its own that the catalog does not know, when empty
	account       func(*Connection)
	list          *catalog.CardCurrencyPrice // stated by the provider for the model
	before, after string
}

// upgradeRoutes lists each kind of route with the price that the earlier version
// gave it and the one after the upgrade. Only the name of the source may differ.
func upgradeRoutes() []upgradeRoute {
	own := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(2_000_000))}
	half := new(int64(5_000))
	return []upgradeRoute{
		{id: "prefixed", upstream: "openai/gpt-x",
			before: "catalog USD 3 4 cache 0.3 above 200000: 6 8", after: "official:openai USD 3 4 cache 0.3 above 200000: 6 8"},
		{id: "site-china", upstream: "zhipuai/glm-9", before: "catalog USD 0.5 1", after: "official:zhipuai USD 0.5 1"},
		{id: "site-global", upstream: "zai/glm-9", before: "catalog USD 0.6 2.2", after: "official:zai USD 0.6 2.2"},
		{id: "reseller-list", upstream: "azure/gpt-x", before: "catalog USD 7 8", after: "catalog:azure USD 7 8"},
		{id: "factor", upstream: "openai/gpt-x", account: func(c *Connection) { c.CostFactorBPS = half },
			before: "rate_card USD 1.5 2 cache 0.15 above 200000: 3 4 of catalog", after: "official:openai USD 1.5 2 cache 0.15 above 200000: 3 4 of official:openai"},
		{id: "currency", upstream: "openai/gpt-y", account: func(c *Connection) { c.PreferredCurrency = "CNY" },
			before: "catalog CNY 7 14 cache 1", after: "official:openai CNY 7 14 cache 1"},
		{id: "currency-missing", upstream: "azure/gpt-x", account: func(c *Connection) { c.PreferredCurrency = "CNY" },
			before: "catalog USD 7 8", after: "catalog:azure USD 7 8"},
		{id: "currency-before-list", upstream: "openai/gpt-y", list: quoteUSD(5_000_000, 6_000_000, 0),
			account: func(c *Connection) { c.PreferredCurrency = "CNY" }, before: "catalog CNY 7 14 cache 1", after: "official:openai CNY 7 14 cache 1"},
		{id: "base-model", upstream: "ep-1", account: func(c *Connection) { c.Deployments[0].BaseModel = "openai/gpt-x" },
			before: "base_model USD 3 4 cache 0.3 above 200000: 6 8", after: "official:openai USD 3 4 cache 0.3 above 200000: 6 8"},
		// These have their price from elsewhere, or none, and stay as they are.
		{id: "plain", upstream: "gpt-x", before: "none", after: "none"},
		{id: "plain-base-model", upstream: "ep-1", account: func(c *Connection) { c.Deployments[0].BaseModel = "gpt-x" }, before: "none", after: "none"},
		{id: "unlisted", upstream: "openai/gpt-z", before: "none", after: "none"},
		{id: "own", upstream: "openai/gpt-x", account: func(c *Connection) { c.Deployments[0].RateCard = own },
			before: "rate_card USD 1 2", after: "rate_card USD 1 2"},
		{id: "account-default", upstream: "openai/gpt-x", account: func(c *Connection) { c.RateCard = own },
			before: "rate_card USD 1 2", after: "rate_card USD 1 2"},
		{id: "plan", upstream: "openai/gpt-x", account: func(c *Connection) { c.BillingMode = string(pricing.BillingSubscriptionQuota) },
			before: "rate_card USD 0 0 cache 0", after: "rate_card USD 0 0 cache 0"},
		{id: "list", upstream: "openai/gpt-x", list: quoteUSD(5_000_000, 6_000_000, 500_000),
			before: "provider USD 5 6 cache 0.5", after: "provider USD 5 6 cache 0.5"},
		{id: "own-catalog", base: "https://openrouter.ai/api/v1", upstream: "openai/gpt-x", before: "catalog USD 9 10", after: "catalog USD 9 10"},
	}
}

func (e priceEnv) addUpgradeRoutes(routes []upgradeRoute) {
	e.t.Helper()
	for _, r := range routes {
		ch := Channel{ID: r.id, Name: r.id, Protocol: string(chatAPI), BaseURL: cmp.Or(r.base, "https://"+r.id+".example.com/v1"), PublicModel: "m-" + r.id, UpstreamModel: r.upstream, Enabled: true}
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
			e.t.Fatalf("create %s: %d %s", r.id, code, raw)
		}
		if r.account != nil {
			conn, _ := e.g.findConnection(r.id)
			r.account(&conn)
			if code, _, raw := e.do("PUT", "/admin/api/connections/"+r.id, "ka", conn); code != http.StatusOK {
				e.t.Fatalf("account %s: %d %s", r.id, code, raw)
			}
		}
		if r.list != nil {
			e.readListOf(r.id, map[string]provider.ModelCard{r.upstream: {Price: r.list, PriceStated: true}})
		}
	}
}

// billed renders the price that a request of a route gets, and checks that the
// console shows the same amounts.
func (e priceEnv) billed(id string) string {
	e.t.Helper()
	row, ok := e.g.findChannel(id)
	if !ok {
		e.t.Fatalf("route %s missing", id)
	}
	c := candidate{m: row.manifest(), revision: row.Revision, upstream: row.UpstreamModel, baseModel: row.BaseModel, rateCard: row.RateCard, listed: row.listed,
		billingPolicy: row.billingPolicy, officialPrice: row.OfficialPrice, priceOpen: row.priceOpen}
	r := e.g.resolveAttemptRates(c, e.g.describeDestination(row.BaseURL, row.UpstreamModel).CatalogID).managed
	shown := e.directory().Routes[id].Price
	if r.Source == pricing.SourceUnknown {
		if shown != nil {
			e.t.Errorf("%s: the console shows %+v for a route without a price", id, shown)
		}
		return "none"
	}
	if shown == nil || shown.Currency != r.Currency || !reflect.DeepEqual(shown.Input, perMillion(r.InputMicrodollarsPer1M)) ||
		!reflect.DeepEqual(shown.Output, perMillion(r.OutputMicrodollarsPer1M)) || !reflect.DeepEqual(shown.CacheRead, perMillion(r.CacheReadMicrodollarsPer1M)) {
		e.t.Errorf("%s: the console shows %+v, a request costs %+v", id, shown, r)
	}
	out := fmt.Sprintf("%s %s %v %v", r.Source, r.Currency, *perMillion(r.InputMicrodollarsPer1M), *perMillion(r.OutputMicrodollarsPer1M))
	if hit := perMillion(r.CacheReadMicrodollarsPer1M); hit != nil {
		out += fmt.Sprintf(" cache %v", *hit)
	}
	for _, tier := range r.Tiers {
		out += fmt.Sprintf(" above %d: %v %v", tier.AboveTokens, *perMillion(tier.InputMicrodollarsPer1M), *perMillion(tier.OutputMicrodollarsPer1M))
	}
	if r.FactoredSource != "" {
		out += " of " + string(r.FactoredSource)
	}
	return out
}

func (e priceEnv) settle() {
	e.t.Helper()
	if err := e.g.SettleOfficialPrices(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

// settled returns the stored decisions, one line for each route.
func (e priceEnv) settled() []string {
	e.t.Helper()
	rows, err := e.g.Access.SQLiteStore().DB().Query(`SELECT deployment_id || '|' || list || '|' || model || '|' || upstream_model || '|' || base_model FROM deployment_official_prices`)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, line)
	}
	slices.Sort(out)
	return out
}

func (e priceEnv) watermark() access.ConfigRevisionWatermark {
	e.t.Helper()
	m, err := e.g.Access.SQLiteStore().ConfigRevisionWatermark(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	return m
}

func TestUpgradeKeepsThePriceOfEveryRoute(t *testing.T) {
	routes := upgradeRoutes()
	onEachStore(t, func(t *testing.T, dsn string) {
		old := official(t, dsn, upgradeCatalog())
		old.addUpgradeRoutes(routes)
		old.asEarlierVersion()

		e := official(t, dsn, upgradeCatalog())
		for _, r := range routes {
			if got := e.billed(r.id); got != r.before {
				t.Errorf("%s before the decision: %q, want %q", r.id, got, r.before)
			}
		}
		e.settle()
		var links int
		for _, r := range routes {
			if got := e.billed(r.id); got != r.after {
				t.Errorf("%s after the upgrade: %q, want %q", r.id, got, r.after)
			}
			if r.before != r.after {
				links++
			}
		}

		// Each account with a kept price has one record that names it.
		events := e.audits("supplier.official_price.keep")
		if len(events) != links {
			t.Errorf("%d records, want %d", len(events), links)
		}
		named := map[string]string{}
		for _, ev := range events {
			if ev.Actor != "system" || ev.TargetKind != "connection" || len(ev.Changes) != 1 || ev.Changes[0].From != "" {
				t.Errorf("record: %+v", ev)
				continue
			}
			named[ev.TargetID] = ev.Changes[0].Field + " " + ev.Changes[0].To
		}
		for id, want := range map[string]string{"prefixed": "official_price OpenAI · gpt-x", "site-china": "official_price Zhipu AI (China) · glm-9",
			"site-global": "official_price Z.AI (Global) · glm-9", "reseller-list": "catalog_price azure · gpt-x", "base-model": "official_price OpenAI · gpt-x"} {
			if named[id] != want {
				t.Errorf("record of %s: %q, want %q", id, named[id], want)
			}
		}

		// Running it again, here or after a restart, changes nothing.
		rows, mark := e.settled(), e.watermark()
		if len(rows) != len(routes) {
			t.Errorf("%d decisions for %d routes: %v", len(rows), len(routes), rows)
		}
		e.settle()
		e.stop()
		again := official(t, dsn, upgradeCatalog())
		again.settle()
		if !slices.Equal(again.settled(), rows) || again.watermark() != mark || len(again.audits("supplier.official_price.keep")) != links {
			t.Errorf("the second run wrote again")
		}
		for _, r := range routes {
			if got := again.billed(r.id); got != r.after {
				t.Errorf("%s after a restart: %q, want %q", r.id, got, r.after)
			}
		}
	})
}

// Replicas that start together settle each route once.
func TestReplicasSettleOfficialPricesOnce(t *testing.T) {
	onEachStore(t, func(t *testing.T, dsn string) {
		old := official(t, dsn, upgradeCatalog())
		old.addUpgradeRoutes(upgradeRoutes())
		old.asEarlierVersion()
		var replicas []priceEnv
		for i := range 3 {
			if i > 0 && strings.HasSuffix(dsn, ".db") { // only one process opens SQLite
				replicas = append(replicas, replicas[0])
				continue
			}
			replicas = append(replicas, official(t, dsn, upgradeCatalog()))
		}
		before := replicas[0].watermark()
		var wg sync.WaitGroup
		errs := make([]error, len(replicas))
		for i, e := range replicas {
			wg.Go(func() { errs[i] = e.g.SettleOfficialPrices(context.Background()) })
		}
		wg.Wait()
		if err := slices.IndexFunc(errs, func(err error) bool { return err != nil }); err >= 0 {
			t.Fatal(errs[err])
		}
		if after := replicas[0].watermark(); after.Sequence != before.Sequence+1 {
			t.Errorf("the configuration changed %d times, want once", after.Sequence-before.Sequence)
		}
		if n := len(replicas[0].audits("supplier.official_price.keep")); n != 9 {
			t.Errorf("%d records, want one for each of the 9 accounts", n)
		}
		for i, e := range replicas {
			if got := e.billed("prefixed"); !strings.HasPrefix(got, "official:openai USD 3 4") {
				t.Errorf("replica %d: %s", i, got)
			}
		}
	})
}

// The bundled catalog and the configured one can differ, so the decision waits
// for the configured one. Until then the old rule gives the price.
func TestOfficialPricesWaitForTheConfiguredCatalog(t *testing.T) {
	dsn := filepath.Join(t.TempDir(), "portico.db")
	old := official(t, dsn, upgradeCatalog())
	old.addUpgradeRoutes([]upgradeRoute{{id: "prefixed", upstream: "openai/gpt-x"}})
	old.asEarlierVersion()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"openai":{"models":{"gpt-x":{"cost":{"input":5,"output":6}}}}}`)
	}))
	defer server.Close()
	cat := upgradeCatalog()
	e := official(t, dsn, cat)
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // sets the address; the read itself fails
	cat.StartSync(ctx, server.URL, time.Hour)
	e.settle()
	if n := len(e.settled()); n != 0 {
		t.Fatalf("decided with the bundled catalog: %v", e.settled())
	}
	if got := e.billed("prefixed"); !strings.HasPrefix(got, "catalog USD 3 4") {
		t.Fatalf("price while the catalog is missing: %s", got)
	}
	// A change of the account keeps the price as well.
	conn, _ := e.g.findConnection("prefixed")
	conn.Name = "Renamed"
	if code, _, raw := e.do("PUT", "/admin/api/connections/prefixed", "ka", conn); code != http.StatusOK {
		t.Fatalf("rename: %d %s", code, raw)
	}
	if got := e.billed("prefixed"); !strings.HasPrefix(got, "catalog USD 3 4") {
		t.Fatalf("price after a rename: %s", got)
	}

	cat.AfterSync(func() { _ = e.g.SettleOfficialPrices(context.Background()) })
	if err := cat.Load(context.Background(), server.URL); err != nil {
		t.Fatal(err)
	}
	if got := e.billed("prefixed"); got != "official:openai USD 5 6" {
		t.Fatalf("price with the configured catalog: %s", got)
	}
}

// Without a catalog address the bundled catalog decides, at the first start.
func TestOfficialPricesFromTheBundledCatalog(t *testing.T) {
	const name = "google/gemini-2.5-pro"
	dsn := filepath.Join(t.TempDir(), "portico.db")
	old := official(t, dsn, catalog.NewEmbedded())
	old.addUpgradeRoutes([]upgradeRoute{{id: "gemini", upstream: name}})
	old.asEarlierVersion()
	cat := catalog.NewEmbedded()
	cat.StartSync(context.Background(), "off", time.Hour)
	card, ok := cat.LookupCard("google", "gemini-2.5-pro")
	if !ok || card.InputMicrodollarsPer1M == nil {
		t.Fatal("the test needs a bundled price")
	}
	e := official(t, dsn, cat)
	want := e.billed("gemini")
	if !strings.HasPrefix(want, fmt.Sprintf("catalog USD %v ", *perMillion(card.InputMicrodollarsPer1M))) {
		t.Fatalf("before: %s", want)
	}
	e.settle()
	if got := e.billed("gemini"); got != strings.Replace(want, "catalog", "official:google", 1) {
		t.Fatalf("after: %s, want %s", got, want)
	}
}

// While both versions run, the earlier one writes routes without the table.
func TestWritesOfAnEarlierVersion(t *testing.T) {
	onEachStore(t, func(t *testing.T, dsn string) {
		e := official(t, dsn, upgradeCatalog())
		ids := []string{"renamed", "unlisted", "own", "kept"}
		for _, id := range ids {
			e.addUpgradeRoutes([]upgradeRoute{{id: id, upstream: "gpt-x"}})
			refs, _ := json.Marshal(routeRefs(t, e.env, id, "m-"+id))
			limitsRequest(t, e.env, "PUT", "/admin/api/suppliers", "alice", "", fmt.Sprintf(`{%s"routes":%s,"settings":{"official_price":{"list":"openai","model":"gpt-x"}}}`, offerRevision(t, e.env, id, `"official_price"`), refs), 200)
		}
		db := e.g.Access.SQLiteStore().DB()
		card := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000}`
		for _, q := range []string{
			`UPDATE deployments SET upstream_model = 'azure/gpt-x' WHERE id = 'renamed'`,
			`UPDATE deployments SET upstream_model = 'something-else' WHERE id = 'unlisted'`,
			`UPDATE deployments SET rate_card_id = '` + card + `' WHERE id = 'own'`,
			`UPDATE deployments SET weight = 3 WHERE id = 'kept'`,
		} {
			if _, err := db.Exec(q); err != nil {
				t.Fatal(err)
			}
		}
		e.stop()
		e = official(t, dsn, upgradeCatalog())
		e.settle()
		for id, want := range map[string]string{
			"renamed":  "catalog:azure USD 7 8", // what the earlier version charged for the new name
			"unlisted": "none",
			"own":      "rate_card USD 1 2",
			"kept":     "official:openai USD 3 4 cache 0.3 above 200000: 6 8",
		} {
			if got := e.billed(id); got != want {
				t.Errorf("%s: %q, want %q", id, got, want)
			}
		}
		// The next write by this version drops a link that an own price replaced.
		conn, _ := e.g.findConnection("own")
		conn.Name = "Renamed"
		if code, _, raw := e.do("PUT", "/admin/api/connections/own", "ka", conn); code != http.StatusOK {
			t.Fatalf("rename: %d %s", code, raw)
		}
		if rows := e.settled(); !slices.Contains(rows, "own|||gpt-x|") {
			t.Errorf("decisions: %v", rows)
		}
	})
}

// A route that a replica of the earlier version adds gets its decision too.
func TestPostgresRouteOfAnEarlierReplicaIsSettled(t *testing.T) {
	dsn := postgresTestDSN(t)
	e, replica := official(t, dsn, upgradeCatalog()), official(t, dsn, upgradeCatalog())
	seen, _, err := e.g.RefreshIfChanged(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	replica.addUpgradeRoutes([]upgradeRoute{{id: "late", upstream: "openai/gpt-x"}})
	if _, err := replica.g.Access.SQLiteStore().DB().Exec(`DELETE FROM deployment_official_prices`); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := e.g.RefreshIfChanged(context.Background(), &seen); err != nil || !changed {
		t.Fatalf("refresh: %t %v", changed, err)
	}
	if got := e.billed("late"); !strings.HasPrefix(got, "official:openai USD 3 4") {
		t.Errorf("price: %s", got)
	}
}

// A kept list of a reseller is not called official, neither to an administrator
// nor to members.
func TestAKeptListOfAResellerIsNotOfficial(t *testing.T) {
	e := newOfficialEnv(t)
	e.addUpgradeRoutes([]upgradeRoute{{id: "resold", upstream: "azure/gpt-x"}})
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`DELETE FROM deployment_official_prices WHERE deployment_id = 'resold'`); err != nil {
		t.Fatal(err)
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	e.settle()
	if p := e.directory().of(t, "resold", "m-resold").OfficialPrice; p == nil || p.List.Official || p.Price.Source != "catalog" || p.List.ID != "azure" {
		t.Fatalf("kept price: %+v", p)
	}
	want := map[string]any{"currency": "USD", "input": 7.0, "output": 8.0, "cache_read": nil, "cache_write": nil}
	if got := portalPriceTestCard(t, e.env, "ka", "m-resold")["price"]; !reflect.DeepEqual(got, want) {
		t.Errorf("for members: %v, want %v", got, want)
	}
}
