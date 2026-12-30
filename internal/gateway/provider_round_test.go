package gateway

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

func reviewCatalog(t *testing.T) (priceEnv, Connection) {
	e := newOfficialEnv(t)
	c := e.conn()
	c.AutoSync = true
	c.BaseURL = "https://api.openai.com/v1"
	c.ProviderID = new("openai")
	return e, c
}

func TestProviderReviewRatios(t *testing.T) {
	e, c := reviewCatalog(t)
	for _, key := range []string{"cache_write_tokens", "cache_read_tokens"} {
		m := priced("glm-9", 2, 3)
		m.Cache, m.CacheWrite = new(0.1), new(3.0)
		if key == "cache_write_tokens" {
			m.CacheWrite1hBps = 30000
		} else {
			m.ExplicitCacheReadBps = 2000
		}
		e.g.Catalog.SetModels("openai", m)
		ch, err := c.channel(c.Deployments[0])
		if err != nil {
			t.Fatal(err)
		}
		p := changeImpact{connection: c.ID, providerChange: providerChange{Model: m.ID, Kind: "price", Source: "catalog", Before: quoteUSD(2, 3, 1), After: quoteUSD(4, 6, 2)}}
		p.Before.CacheWriteMicrosPer1M = new(int64(3))
		p.After.CacheWriteMicrosPer1M = new(int64(6))
		p.prepare([]Channel{ch}, e.g, nil, nil)
		p.priceAttempt([]meter.Dim{{Dim: "input_tokens", Currency: "USD", Quantity: 1000000}, {Dim: "output_tokens", Currency: "USD"}, {Dim: key, Currency: "USD", Quantity: 1000000}})
		if !p.Applies || !p.CacheUnknown || p.Estimate != nil {
			t.Errorf("%s: applied=%t unknown=%t estimate=%+v", key, p.Applies, p.CacheUnknown, p.Estimate)
		}
	}
}

// The records lack a quantity whichever price applies today, also when the
// route is gone.
func TestProviderReviewRatiosWithoutCatalogPrice(t *testing.T) {
	e, c := reviewCatalog(t)
	m := priced("glm-9", 2, 3)
	m.Cache, m.CacheWrite, m.CacheWrite1hBps = new(0.1), new(3.0), 30000
	e.g.Catalog.SetModels("openai", m)
	e.g.channels.mu.Lock()
	e.g.channels.connections = []Connection{c}
	e.g.channels.mu.Unlock()
	own, err := c.channel(c.Deployments[0])
	if err != nil {
		t.Fatal(err)
	}
	own.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1)), OutputMicrodollarsPer1M: new(int64(1))}
	for name, rows := range map[string][]Channel{"own price": {own}, "removed": nil} {
		for _, source := range []string{"catalog", "list", "openai/glm-9"} {
			p := changeImpact{connection: c.ID, providerChange: providerChange{Model: m.ID, Kind: "price", Source: source, Before: quoteUSD(2, 3, 1), After: quoteUSD(4, 6, 2)}}
			p.Before.CacheWriteMicrosPer1M, p.After.CacheWriteMicrosPer1M = new(int64(3)), new(int64(6))
			p.prepare(rows, e.g, nil, nil)
			p.priceAttempt([]meter.Dim{{Dim: "input_tokens", Currency: "USD", Quantity: 1000000}, {Dim: "output_tokens", Currency: "USD"}, {Dim: "cache_write_tokens", Currency: "USD", Quantity: 1000000}})
			if p.Applies || !p.CacheUnknown || p.Estimate != nil {
				t.Errorf("%s, %s: applied=%t unknown=%t estimate=%+v", name, source, p.Applies, p.CacheUnknown, p.Estimate)
			}
		}
	}
}

// Two models in Tollarch can lead to one model of the provider. The notice is
// settled only when both use the new price, by its source or by its amounts.
func TestProviderReviewEveryRoute(t *testing.T) {
	e, c := reviewCatalog(t)
	e.g.Catalog.SetModels("openai", priced("glm-9", 4, 6))
	route := func(name string, own *pricing.RateCard) Channel {
		ch, err := c.channel(c.Deployments[0])
		if err != nil {
			t.Fatal(err)
		}
		ch.PublicModel, ch.RateCard = name, own
		return ch
	}
	card := func(in, out int64) *pricing.RateCard {
		return &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out}
	}
	off := func(ch Channel) Channel {
		ch.Enabled = false
		return ch
	}
	after := &catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: new(int64(4000000)), OutputMicrosPer1M: new(int64(6000000))}
	for _, tc := range []struct {
		name   string
		rows   []Channel
		behind []string
	}{
		{"a route that is off has the old price", []Channel{route("alpha", nil), off(route("alpha", card(1, 2)))}, nil},
		{"the route that is off comes first", []Channel{off(route("alpha", card(1, 2))), route("alpha", nil)}, nil},
		{"every route is off", []Channel{off(route("alpha", card(1, 2)))}, []string{"alpha"}},
		{"one of two routes in use has the old price", []Channel{route("alpha", nil), route("alpha", card(1, 2))}, []string{"alpha"}},
		{"the route with the old price comes first", []Channel{route("alpha", card(1, 2)), route("alpha", nil)}, []string{"alpha"}},
		{"both follow the catalog", []Channel{route("alpha", nil), route("beta", nil)}, nil},
		{"one has another price", []Channel{route("alpha", nil), route("beta", card(1, 2))}, []string{"beta"}},
		{"one was changed by hand", []Channel{route("alpha", nil), route("beta", card(4000000, 6000000))}, nil},
		{"both have another price", []Channel{route("beta", card(1, 2)), route("alpha", card(1, 2))}, []string{"alpha", "beta"}},
	} {
		p := changeImpact{connection: c.ID, providerChange: providerChange{Model: "glm-9", Kind: "price", Source: "catalog", Before: quoteUSD(2, 3, 1), After: after}}
		p.prepare(tc.rows, e.g, nil, nil)
		if p.Applies != (len(tc.behind) == 0) || !slices.Equal(p.Behind, tc.behind) {
			t.Errorf("%s: applies=%t behind=%v", tc.name, p.Applies, p.Behind)
		}
		// The price beside the notice is the one that needs a step.
		if price := p.Effective["alpha"]; (*price.Input == 4) == slices.Contains(tc.behind, "alpha") {
			t.Errorf("%s: shown price %v", tc.name, *price.Input)
		}
	}
	p := changeImpact{connection: c.ID, providerChange: providerChange{Model: "glm-9", Kind: "price", Source: "catalog", After: after}}
	if p.prepare(nil, e.g, nil, nil); p.Applies {
		t.Error("a model without a route uses no price")
	}
}

// The same input and output prices are not yet the same price.
func TestProviderReviewSameAmounts(t *testing.T) {
	n := func(v int64) *int64 { return &v }
	tier := func(in, out int64) []catalog.CardPriceTier {
		return []catalog.CardPriceTier{{AboveTokens: 200000, InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out}}
	}
	own := func(change func(*pricing.ResolvedRates)) pricing.ResolvedRates {
		r := pricing.ResolvedRates{Currency: "USD", InputMicrodollarsPer1M: n(2), OutputMicrodollarsPer1M: n(10)}
		if change != nil {
			change(&r)
		}
		return r
	}
	quote := func(change func(*catalog.CardCurrencyPrice)) *catalog.CardCurrencyPrice {
		q := &catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: n(2), OutputMicrosPer1M: n(10)}
		if change != nil {
			change(q)
		}
		return q
	}
	hit := func(r *pricing.ResolvedRates) { r.CacheReadMicrodollarsPer1M = n(1) }
	oldTier := func(r *pricing.ResolvedRates) { r.Tiers = []pricing.PriceTier{pricing.PriceTier(tier(4, 20)[0])} }
	for name, tc := range map[string]struct {
		before, after *catalog.CardCurrencyPrice
		rates         pricing.ResolvedRates
		want          bool
	}{
		"equal": {quote(nil), quote(nil), own(nil), true},
		"higher tier": {quote(func(q *catalog.CardCurrencyPrice) { q.Tiers = tier(4, 20) }),
			quote(func(q *catalog.CardCurrencyPrice) { q.Tiers = tier(6, 30) }), own(oldTier), false},
		"same tier": {quote(nil), quote(func(q *catalog.CardCurrencyPrice) { q.Tiers = tier(4, 20) }), own(oldTier), true},
		"same tiers in another order": {quote(nil), quote(func(q *catalog.CardCurrencyPrice) {
			q.Tiers = append(tier(6, 30), tier(4, 20)...)
			q.Tiers[0].AboveTokens = 400000
		}), own(func(r *pricing.ResolvedRates) {
			oldTier(r)
			high := pricing.PriceTier(tier(6, 30)[0])
			high.AboveTokens = 400000
			r.Tiers = append(r.Tiers, high)
		}), true},
		"tier removed":        {quote(func(q *catalog.CardCurrencyPrice) { q.Tiers = tier(4, 20) }), quote(nil), own(oldTier), false},
		"tier missing":        {quote(nil), quote(func(q *catalog.CardCurrencyPrice) { q.Tiers = tier(4, 20) }), own(nil), false},
		"cache price removed": {quote(func(q *catalog.CardCurrencyPrice) { q.CacheReadMicrosPer1M = n(1) }), quote(nil), own(hit), false},
		"cache price that the provider never named": {quote(nil), quote(nil), own(hit), true},
		"one-hour cache": {quote(func(q *catalog.CardCurrencyPrice) { q.CacheWrite1hMicrosPer1M = n(5) }),
			quote(func(q *catalog.CardCurrencyPrice) { q.CacheWrite1hMicrosPer1M = n(10) }), own(nil), false},
		"explicit cache": {quote(func(q *catalog.CardCurrencyPrice) { q.ExplicitCacheReadMicrosPer1M = n(5) }),
			quote(func(q *catalog.CardCurrencyPrice) { q.ExplicitCacheReadMicrosPer1M = n(10) }), own(nil), false},
		"no price any more": {quote(nil), nil, own(nil), false},
	} {
		p := changeImpact{providerChange: providerChange{Before: tc.before, After: tc.after}}
		if got := p.sameAmounts(tc.rates); got != tc.want {
			t.Errorf("%s: %t, want %t", name, got, tc.want)
		}
	}
}

// A route can take its price from another list than the one that changed.
func TestProviderReviewOtherList(t *testing.T) {
	e, c := reviewCatalog(t)
	yuan := priced("glm-9", 4, 6)
	yuan.Prices = map[string]catalog.CardCurrencyPrice{"CNY": {Currency: "CNY", InputMicrosPer1M: new(int64(7000000)), OutputMicrosPer1M: new(int64(14000000))}}
	e.g.Catalog.SetModels("openai", yuan)
	e.g.Catalog.SetModels("reseller", priced("glm-9", 1, 2))
	after := &catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: new(int64(4000000)), OutputMicrosPer1M: new(int64(6000000))}
	impact := func(source string, change func(*Channel)) changeImpact {
		ch, err := c.channel(c.Deployments[0])
		if err != nil {
			t.Fatal(err)
		}
		change(&ch)
		p := changeImpact{connection: c.ID, providerChange: providerChange{Model: "glm-9", Kind: "price", Source: source, Before: quoteUSD(2, 3, 1), After: after}}
		p.prepare([]Channel{ch}, e.g, nil, nil)
		return p
	}
	listed := map[string]listedModel{"glm-9": {price: &pricing.ListedPrice{CardCurrencyPrice: *after}}}
	other := func(currency string) func(*Channel) {
		return func(ch *Channel) {
			ch.UpstreamModel, ch.BaseModel, ch.listed, ch.billingPolicy.PreferredCurrency = "custom", "glm-9", listed, currency
		}
	}
	for _, tc := range []struct {
		name, source string
		change       func(*Channel)
		want         bool
	}{
		{"linked to a reseller", "catalog", func(ch *Channel) { ch.OfficialPrice = &pricing.OfficialLink{List: "reseller", Model: "glm-9"} }, false},
		{"linked to the list that changed", "reseller/glm-9", func(ch *Channel) { ch.OfficialPrice = &pricing.OfficialLink{List: "reseller", Model: "glm-9"} }, true},
		{"priced as another model, from the provider", "list", other(""), true},
		{"priced as another model, in yuan from the catalog", "list", other("CNY"), false},
		{"the catalog changed", "catalog", other("CNY"), true},
	} {
		if p := impact(tc.source, tc.change); p.Applies != tc.want || len(p.Models) != 1 {
			t.Errorf("%s: applies=%t behind=%v models=%v", tc.name, p.Applies, p.Behind, p.Models)
		}
	}
}

// No price applies on a plan. Afterwards the prices of that day are the baseline.
func TestProviderChangePlanRoundTrip(t *testing.T) {
	for i := range 12 {
		mode := []pricing.BillingMode{pricing.BillingSubscriptionQuota, pricing.BillingFreePool}[i%2]
		from := []string{"catalog", "list", "openai/glm-9"}[i%3]
		// The price can also change between the last read on the plan and the first one after it.
		seen := i < 6
		t.Run(fmt.Sprintf("%s %s %t", mode, from, seen), func(t *testing.T) {
			linked, stated := strings.Contains(from, "/"), from == "list"
			e, c := reviewCatalog(t)
			c.PreferredCurrency = "EUR"
			if linked {
				c.Deployments[0].OfficialPrice = &pricing.OfficialLink{List: "openai", Model: "glm-9"}
			}
			read := func(mode pricing.BillingMode, input float64) []providerChange {
				c.BillingMode = string(mode)
				e.g.Catalog.SetModels("openai", priced("glm-9", input, 3))
				list := provider.ModelList{Models: []string{"glm-9"}}
				if stated {
					list.Cards = map[string]provider.ModelCard{"glm-9": {Price: quoteUSD(int64(input*1e6), 3000000, 1)}}
				}
				c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", time.Now())
				return c.SyncState.Changes
			}
			read(pricing.BillingPayGo, 2)
			if got := read(pricing.BillingPayGo, 4); len(got) != 1 {
				t.Fatalf("missing change: %+v", got)
			}
			if got := read(mode, 4); len(got) != 0 {
				t.Errorf("on the plan: %+v", got)
			}
			if seen {
				if got := read(mode, 5); len(got) != 0 {
					t.Errorf("another price on the plan: %+v", got)
				}
			}
			for range 2 {
				if got := read(pricing.BillingPayGo, 5); len(got) != 0 {
					t.Errorf("after the plan: %+v", got)
				}
			}
			if got := read(pricing.BillingPayGo, 6); len(got) != 1 || *got[0].Before.InputMicrosPer1M != 5000000 {
				t.Errorf("a later change is missing: %+v", got)
			}
		})
	}
}

// Nobody read the list while the plan applied, only an earlier version did, which
// does not note the plan, or an administrator by hand without automatic refresh.
func TestProviderChangePlanWithoutRead(t *testing.T) {
	for _, by := range []string{"nobody", "earlier version", "hand"} {
		t.Run(by, func(t *testing.T) {
			e := newOfficialEnv(t)
			auto := true
			read := func(input int64) []providerChange {
				t.Helper()
				c := e.conn()
				c.AutoSync = auto
				state, _ := e.g.diffUpstreamDirectory(c, provider.ModelList{Models: []string{"glm-9"},
					Cards: map[string]provider.ModelCard{"glm-9": {Price: quoteUSD(input, 9000000, 1)}}}, "", time.Now())
				if err := e.g.persistSyncState(t.Context(), c.ID, c.Revision, state, access.AuditEvent{Action: "connection.sync"}, c.SyncState); err != nil {
					t.Fatal(err)
				}
				return state.Changes
			}
			read(2000000)
			if got := read(4000000); len(got) != 1 {
				t.Fatalf("missing change: %+v", got)
			}
			before := *encodeSyncState(e.conn().SyncState)
			e.billing(`{"billing_mode":"subscription_quota"}`)
			switch by {
			case "hand":
				auto = false
				read(4500000)
				auto = true
			case "earlier version":
				if _, err := e.g.Access.SQLiteStore().DB().Exec("UPDATE channels SET sync_state_json = ?", before); err != nil {
					t.Fatal(err)
				}
				if err := e.g.LoadChannels(); err != nil {
					t.Fatal(err)
				}
			}
			e.billing(`{"billing_mode":"paygo"}`)
			if got := e.conn().SyncState; len(got.Changes) != 0 || len(got.Upstream) == 0 {
				t.Errorf("a notice from before the plan is open: %+v", got)
			}
			if got := read(5000000); len(got) != 0 {
				t.Errorf("the first read after the plan: %+v", got)
			}
			if got := read(6000000); len(got) != 1 || *got[0].Before.InputMicrosPer1M != 5000000 {
				t.Errorf("a later change is missing: %+v", got)
			}
		})
	}
}

func TestProviderChangeTierOrder(t *testing.T) {
	e, c := reviewCatalog(t)
	tier := func(above, input int64) catalog.CardPriceTier {
		return catalog.CardPriceTier{AboveTokens: above, InputMicrodollarsPer1M: &input, OutputMicrodollarsPer1M: &input}
	}
	low, high := tier(100000, 4000000), tier(200000, 6000000)
	read := func(tiers ...catalog.CardPriceTier) []providerChange {
		price := quoteUSD(2000000, 3000000, 1)
		price.Tiers = tiers
		c.SyncState, _ = e.g.diffUpstreamDirectory(c, provider.ModelList{Models: []string{"glm-9"}, Cards: map[string]provider.ModelCard{"glm-9": {Price: price}}}, "", time.Now())
		return c.SyncState.Changes
	}
	read(low, high)
	if got := read(high, low); len(got) != 0 {
		t.Errorf("the same tiers in another order are no change: %+v", got)
	}
	if got := read(tier(200000, 7000000), low); len(got) != 1 || got[0].After.Tiers[0].AboveTokens != 100000 {
		t.Errorf("a higher tier is a change: %+v", got)
	}
}

// An account on a plan pays no price per token.
func TestProviderReviewLeavesOutPlans(t *testing.T) {
	e, c := reviewCatalog(t)
	c.SyncState = &connectionSyncState{ListAddress: provider.CatalogURLForConnection("openai", c.BaseURL), Changes: []providerChange{
		{Kind: "price", Model: "glm-9", Source: "list", Before: quoteUSD(2, 3, 1), After: quoteUSD(4, 6, 2)}, {Kind: "retirement", Model: "glm-9", Source: "list", Date: "2027-01-26"}}}
	for mode, want := range map[pricing.BillingMode]int{"": 2, pricing.BillingPayGo: 2, pricing.BillingSubscriptionQuota: 1, pricing.BillingFreePool: 1} {
		c.BillingMode = string(mode)
		e.g.channels.mu.Lock()
		e.g.channels.connections = []Connection{c}
		e.g.channels.mu.Unlock()
		if items, _ := e.g.providerReviews(time.Now()); len(items) != want {
			t.Errorf("%q: %d notices, want %d", mode, len(items), want)
		}
	}
}

func TestProviderChangeCurrency(t *testing.T) {
	for _, official := range []bool{false, true} {
		e, c := reviewCatalog(t)
		list := "openai"
		if official {
			e.save(chooseChina, 200)
			c = e.conn()
			c.AutoSync = true
			list = "zhipuai"
		}
		m := priced("glm-9", 1, 2)
		m.Prices = map[string]catalog.CardCurrencyPrice{"CNY": {Currency: "CNY", InputMicrosPer1M: new(int64(7000000)), OutputMicrosPer1M: new(int64(14000000))}}
		refresh := func() {
			e.g.Catalog.SetModels(list, m)
			c.SyncState, _ = e.g.diffUpstreamDirectory(c, provider.ModelList{Models: []string{m.ID}}, "", time.Now())
		}
		refresh()
		m.Input = new(2.0)
		refresh()
		if len(c.SyncState.Changes) != 1 {
			t.Fatalf("missing initial price change: %+v", c.SyncState)
		}
		ch, err := c.channel(c.Deployments[0])
		if err != nil {
			t.Fatal(err)
		}
		p := changeImpact{connection: c.ID, providerChange: c.SyncState.Changes[0]}
		p.prepare([]Channel{ch}, e.g, nil, nil)
		if !p.Applies {
			t.Errorf("%s not marked applied", list)
		}
		c.PreferredCurrency = "CNY"
		refresh()
		if len(c.SyncState.Changes) != 0 || len(c.SyncState.Official) != 1 {
			t.Errorf("%s: currency created a change: %+v", list, c.SyncState.Changes)
		}
		for _, q := range c.SyncState.Official {
			if q == nil || q.Currency != "CNY" {
				t.Errorf("wrong baseline %+v", q)
			}
		}
	}
}

func TestProviderReviewPopulation(t *testing.T) {
	now := time.Now()
	for _, r := range []meter.Row{{Origin: meter.OriginTest}, {Capability: meter.ProbeCapability + "a"}, {Status: "denied"}} {
		if reviewAttempt(r, meter.Attempt{Status: "ok"}, now) {
			t.Errorf("included %s/%s/%s", r.Status, r.Origin, r.Capability)
		}
	}
}

func TestProviderChangeMissingLegacy(t *testing.T) {
	e, c := reviewCatalog(t)
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, provider.ModelList{Models: []string{"glm-9"}}, "", time.Now())
	c.SyncState.Upstream[0].Retired = true
	c.SyncState.Upstream[0].Status = "retired"
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, provider.ModelList{Truncated: true}, "", time.Now())
	if !c.SyncState.Upstream[0].Retired {
		t.Fatal("partial list cleared evidence")
	}
	c.SyncState.Changes = []providerChange{{Kind: "addition", Model: "glm-9"}}
	e.g.channels.connections = []Connection{c}
	if items, u := e.g.providerReviews(time.Now()); len(items) != 0 || len(u) != 1 {
		t.Errorf("configured candidate or cut list: %v %v", items, u)
	}
	var pending pendingWork
	readAsAdmin(t, e.env, "pending", &pending)
	if !slices.Contains(pending.Unknown, pendingProvider) {
		t.Error("cut list not unknown")
	}
	s, _ := e.g.diffUpstreamDirectory(c, provider.ModelList{}, "", time.Now())
	if s.Upstream[0].Retired {
		t.Error("retained legacy retirement")
	}
}

func TestProviderReviewSQLSnapshot(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, _ := syncTestUpstream(t, func() []string { return []string{"m"} }, func() int { return 200 })
	createSyncTestConnection(t, e, admin, "trial", srv.URL+"/v1", "test-p8r4-1t293-9", true, nil)
	e.g.runAutoSync(t.Context())
	c, _ := e.g.findConnection("trial")
	ev := access.AuditEvent{Actor: "alice", Action: "connection.sync", TargetKind: "connection", TargetID: c.ID, CreatedAt: time.Now().UTC()}
	other := "{}"
	ok, err := e.g.configRepo().UpdateChannelSyncState(t.Context(), c.ID, c.Revision, &other, ev, snapshotText(c.SyncState))
	if !ok || err != nil {
		t.Fatalf("other writer: %t %v", ok, err)
	}
	if err := e.g.persistSyncState(t.Context(), c.ID, c.Revision, &connectionSyncState{}, ev, c.SyncState); !errors.Is(err, channelConflict) {
		t.Fatalf("overwrote concurrent SQL update: %v", err)
	}
}

func TestProviderChangeSources(t *testing.T) {
	e, c := reviewCatalog(t)
	list := provider.ModelList{Models: []string{"glm-9"}}
	e.g.Catalog.SetModels("openai", priced("glm-9", 1, 2))
	refresh := func() { c.SyncState, _ = e.g.diffUpstreamDirectory(c, list, "", time.Now()) }
	refresh()
	ch := providerChange{Kind: "price", Model: "glm-9", Source: "list", Before: quoteUSD(1, 2, 3), After: c.SyncState.Official["glm-9\x00catalog"]}
	other := ch
	other.Source = "catalog"
	removed := ch
	removed.Source = "other/removed"
	c.SyncState.Changes = []providerChange{ch, other, removed}
	// A partial read leaves both matching proposals intact until deduplication.
	list.Truncated = true
	list.Models = nil
	refresh()
	if items := c.SyncState.Changes; len(items) != 1 || items[0].Source != "list" {
		t.Errorf("duplicate or orphan: %+v", items)
	}
	list = provider.ModelList{Models: []string{"glm-9"}}
	c.SyncState = nil
	c.Deployments[0].UpstreamModel = "custom"
	c.Deployments[0].BaseModel = "glm-9"
	refresh()
	if c.SyncState.Official["glm-9\x00catalog"] == nil {
		t.Fatal("no base baseline")
	}
	e.g.Catalog.SetModels("openai", priced("glm-9", 2, 2))
	refresh()
	e.g.Ledger = meter.New()
	if err := e.g.filterProviderChanges(t.Context(), c, c.SyncState, time.Now()); err != nil || len(c.SyncState.Changes) != 1 || c.SyncState.Changes[0].Model != "glm-9" {
		t.Fatalf("base not relevant: %v %+v", err, c.SyncState.Changes)
	}
}

func TestProviderReviewCandidateEvidence(t *testing.T) {
	e, c := reviewCatalog(t)
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, provider.ModelList{Models: []string{"glm-9"}}, "", time.Now())
	c.SyncState, _ = e.g.diffUpstreamDirectory(c, provider.ModelList{Models: []string{"glm-9", "new"}, Cards: map[string]provider.ModelCard{"new": {Price: quoteUSD(1, 2, 3)}}}, "", time.Now())
	entry := &c.SyncState.Upstream[1]
	entry.Context = 128000
	entry.Modalities = &catalog.Modalities{Input: []string{"text", "image"}}
	e.g.channels.connections = []Connection{c}
	read := func() changeImpact {
		items, _ := e.g.providerReviews(time.Now())
		if len(items) != 1 || items[0].Context != 128000 || !slices.Equal(items[0].Inputs, []string{"text", "image"}) {
			t.Fatalf("candidate facts: %+v", items)
		}
		return items[0]
	}
	if got := read(); got.After == nil || *got.After.InputMicrosPer1M != 1 {
		t.Fatal("missing list price")
	}
	entry.ListPrice = nil
	entry.CatalogRateCard = &catalogRateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(8))}
	if got := read(); got.After == nil || *got.After.InputMicrosPer1M != 8 {
		t.Fatal("missing catalog price")
	}
}

func TestProviderReviewEstimateReason(t *testing.T) {
	e := newPriceEnv(t)
	for _, reason := range []string{"write", "currency", "usage"} {
		p := changeImpact{providerChange: providerChange{Kind: "price", Before: quoteUSD(2, 3, 1), After: quoteUSD(4, 6, 2)}}
		p.prepare(nil, e.g, nil, nil)
		dims := []meter.Dim{{Dim: "input_tokens", Currency: "USD", Quantity: 100}, {Dim: "output_tokens", Currency: "USD"}, {Dim: "cache_write_tokens", Currency: "USD", Quantity: 1}}
		if reason == "currency" {
			dims[0].Currency = "CNY"
		}
		if reason == "usage" {
			dims = dims[:1]
		}
		p.priceAttempt(dims)
		if p.Estimate != nil || p.Reason != reason {
			t.Errorf("%s: got %q", reason, p.Reason)
		}
	}
}
