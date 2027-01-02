package gateway

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestHostedSearchBound(t *testing.T) {
	e := limitsFixture(t)
	c := reserveCandidate(e, "USD")
	c.m.Upstream.URL = "https://api.anthropic.com"
	c.m.Upstream.Protocol = string(messagesAPI)
	d := channelDestination{CatalogModel: &catalog.Model{Context: 100000}}
	rates := e.g.resolveAttemptRates(c, "")

	makeReq := func(tool map[string]any) *modelRequest {
		return &modelRequest{g: e.g, api: messagesAPI, body: map[string]any{
			"model":      "sized",
			"max_tokens": 10,
			"messages":   []any{map[string]any{"role": "user", "content": "test"}},
			"tools":      []any{tool},
		}}
	}
	boundWith := func(maxUses any, include bool) (int64, hostedSearchBoundPlan, error) {
		tool := map[string]any{"type": "web_search_20250305", "name": "web_search"}
		if include {
			tool["max_uses"] = maxUses
		}
		return modelAttemptBoundWithPlan(makeReq(tool), c, rates, d)
	}
	got2, plan2, err2 := boundWith(2, true)
	if err2 != nil || got2 <= 0 || !plan2.active || plan2.searchCap != 2 || plan2.injectCap != 0 {
		t.Fatalf("max_uses=2: got=%d plan=%+v err=%v", got2, plan2, err2)
	}
	gotNil, planNil, errNil := boundWith(nil, true)
	if errNil != nil || gotNil <= got2 || !planNil.active || planNil.searchCap != 8 || planNil.injectCap != 8 {
		t.Fatalf("max_uses=nil: got=%d (want >%d) plan=%+v err=%v", gotNil, got2, planNil, errNil)
	}
	gotOmit, planOmit, errOmit := boundWith(nil, false)
	if errOmit != nil || gotOmit != gotNil || planOmit.searchCap != 8 || planOmit.injectCap != 8 {
		t.Fatalf("max_uses omitted: got=%d (want %d) plan=%+v err=%v", gotOmit, gotNil, planOmit, errOmit)
	}
	// Exact formula check: tokenHold(baseInput + N_cap*8192, 10, 1) + N_cap*10000.
	q2 := makeReq(map[string]any{"type": "web_search_20250305", "name": "web_search", "max_uses": 2})
	baseIn2, err := quota.InputWithin(q2.body, string(messagesAPI), 0)
	if err != nil {
		t.Fatal(err)
	}
	wantTok2, err := rates.bound(c, baseIn2+2*8192, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	if want2 := quota.WithSearchFee(wantTok2, 2, 10000); got2 != want2 {
		t.Fatalf("max_uses=2 hold=%d, want %d (baseIn=%d tok=%d)", got2, want2, baseIn2, wantTok2)
	}

	for _, bad := range []any{-1, 0, 1.5, "3", true, 21} {
		got, _, err := boundWith(bad, true)
		if !errors.Is(err, errProviderTool) || !errors.Is(err, quota.ErrNoBound) || got != 0 {
			t.Errorf("max_uses %v: %d %v", bad, got, err)
		}
	}
	for _, toolType := range []string{"web_search_20250305", "web_search_20260209", "web_search_20260318"} {
		q := modelRequest{api: messagesAPI, body: map[string]any{"tools": []any{map[string]any{"type": toolType, "name": "web_search"}}}}
		if terms := q.searchTerms(c); !terms.priced || terms.unitMicros != 10000 || terms.currency != "USD" {
			t.Errorf("%s: got %+v, want priced USD 10000", toolType, terms)
		}
	}
	for _, toolType := range []string{"web_search_20990101", "web_search_preview"} {
		q := modelRequest{api: messagesAPI, body: map[string]any{"tools": []any{map[string]any{"type": toolType, "name": "web_search"}}}}
		if q.searchTerms(c).priced {
			t.Errorf("unknown tool version %s priced", toolType)
		}
	}
	ds := reserveCandidate(e, "USD")
	ds.m.Upstream.URL = "https://api.deepseek.com"
	ds.m.Upstream.Protocol = string(responsesAPI)
	qDS := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
	dsTerms := qDS.searchTerms(ds)
	if !dsTerms.priced || dsTerms.unitMicros != 0 {
		t.Errorf("deepseek web_search: got %+v, want priced=true unitMicros=0", dsTerms)
	}
	gem := reserveCandidate(e, "USD")
	gem.m.Upstream.URL = "https://generativelanguage.googleapis.com/v1beta"
	gem.m.Upstream.Protocol = string(geminiAPI)
	qGem := modelRequest{api: geminiAPI, body: map[string]any{"tools": []any{map[string]any{"googleSearch": map[string]any{}}}}}
	gemTerms := qGem.searchTerms(gem)
	if !gemTerms.priced || gemTerms.unitMicros != 14000 || gemTerms.currency != "USD" {
		t.Errorf("gemini googleSearch: got %+v, want priced=true USD 14000", gemTerms)
	}
	relay := c
	m := *c.m
	relay.m = &m
	relay.m.Upstream.URL = "https://relay.example"
	for _, fields := range []string{
		`{"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":2}]}`,
		`{"tools":[{"type":"web_search_20260318","name":"web_search","max_uses":2}]}`,
		`{"tools":[{"type":"web_search"}]}`,
		`{"tools":[{"googleSearch":{}}]}`, `{"tools":[{"google_search":{}}]}`,
		`{"tools":[{"googleSearchRetrieval":{}}]}`, `{"tools":[{"google_search_retrieval":{}}]}`,
		`{"tools":[{"type":"builtin_function","function":{"name":"$web_search"}}]}`,
		`{"plugins":[{"id":"web"}]}`, `{"tools":[{"type":"openrouter:web_search"}]}`,
		`{"tools":[{"type":"openrouter:fusion"}]}`,
		`{"model":"openai/gpt-4o:online"}`, `{"web_search_options":{}}`,
		`{"enable_search":"true"}`, `{"enable_search":1}`,
		`{"tools":[{"type":"live_search"}]}`, `{"tools":[{"type":"x_search"}]}`, `{"tools":[{"type":"browser_search"}]}`,
		`{"enable_search":true}`, `{"search_parameters":{"mode":"auto"}}`,
	} {
		for _, api := range []modelAPI{chatAPI, messagesAPI, responsesAPI, geminiAPI} {
			q := &modelRequest{g: e.g, api: api}
			if err := json.Unmarshal([]byte(fields), &q.body); err != nil {
				t.Fatal(err)
			}
			terms := q.searchTerms(relay)
			dims, _ := terms.settle(nil, nil, "USD", 0, false)
			if !(meter.Row{Dims: dims}).HasUnpricedSearch() || q.replayable() {
				t.Errorf("%s %s: %+v", api, fields, terms)
			}
			if _, err := modelAttemptBound(q, relay, rates, d); !errors.Is(err, errProviderTool) {
				t.Errorf("%s %s: %v", api, fields, err)
			}
		}
	}
}

func TestSearchAccountPolicy(t *testing.T) {
	e := limitsFixture(t)
	c := reserveCandidate(e, "USD")
	c.m.Upstream.URL = "https://api.anthropic.com"
	c.m.Upstream.Protocol = string(messagesAPI)
	q := modelRequest{api: messagesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}}}
	for _, factor := range []int64{0, 5000, 10000, 20000} {
		c.billingPolicy = pricing.AccountBillingPolicy{CostFactorBPS: &factor}
		tokens := int64(20)
		dims, total := q.searchTerms(c).settle(nil, &tokens, "USD", 2, true)
		if *total != 20+2*factor || len(dims) != 1 || dims[0].Cost != float64(2*factor)/1e6 {
			t.Errorf("factor %d: %v %d", factor, dims, *total)
		}
	}
	for _, mode := range []pricing.BillingMode{pricing.BillingSubscriptionQuota, pricing.BillingFreePool} {
		c.billingPolicy = pricing.AccountBillingPolicy{Mode: mode}
		tokens := int64(0)
		dims, total := q.searchTerms(c).settle(nil, &tokens, "USD", 2, true)
		if *total != 0 || len(dims) != 1 || dims[0].PriceStatus != "known" {
			t.Errorf("mode %s: %+v", mode, dims)
		}
	}
}

func TestHostedSearchAccounting(t *testing.T) {
	e := limitsFixture(t)
	c := reserveCandidate(e, "USD")
	c.m.Upstream.URL = "https://api.openai.com/v1"
	c.m.Upstream.Protocol = string(responsesAPI)
	q := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
	tokens := int64(101)
	terms := q.searchTerms(c)
	dims, total := terms.settle(nil, &tokens, "USD", 2, true)
	if *total != 20101 || len(dims) != 1 || dims[0].Quantity != 2 {
		t.Fatal(dims, total)
	}
	_, zero := terms.settle(nil, &tokens, "USD", 0, true)
	if *zero != tokens {
		t.Fatal(zero)
	}
	for _, reported := range []bool{false, true} {
		if reported {
			c.m.Upstream.URL = "https://relay.example"
		}
		dims, total = q.searchTerms(c).settle([]meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: 0.000101}, {Dim: "output_tokens", Currency: "USD"}}, &tokens, "USD", 2, reported)
		id := newID()
		r := meter.Row{RequestID: id, User: "bob", Time: time.Now(), Capability: "model:managed/sized", Status: "ok", Dims: dims, Microdollars: total, Currency: "USD", PriceSource: "rate_card"}
		if err := e.g.Ledger.RecordDurable(r); err != nil {
			t.Fatal(err)
		}
		rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: id})
		if err != nil || len(rows) != 1 {
			t.Fatal(err, rows)
		}
		ev := rows[0]
		if ev.CostPending || ev.Microdollars == nil || *ev.Microdollars != 101 || costVerdict(meter.EventRow(ev)) != chargeSearchFee {
			t.Fatal(ev)
		}
		if q, unit := deriveFOCUSQuantity(meter.LedgerEvent{DimsJSON: `[{"dim":"unpriced_search_fee","quantity":1,"price_status":"unknown"}]`}); q != "" || unit != "" {
			t.Fatalf("a missing fee exported as %s %s", q, unit)
		}
		csv := strings.Join(formatFOCUSRow(ev), ",")
		if !strings.Contains(csv, "0.000101") || !strings.Contains(csv, chargeSearchFee) {
			t.Fatal(csv)
		}
	}
	for _, check := range []struct{ path, user, want string }{
		{"/admin/api/usage/export.csv", "alice", chargeSearchFee},
		{"/admin/api/audit?cost=unpriced_search_fee", "alice", `"cost_status":"unpriced_search_fee"`},
		{"/portal/api/usage?limit=50", "bob", `"charge":"unpriced_search_fee"`},
		{"/admin/api/overview", "alice", `"pending_cost_rows":2`},
		{"/admin/api/usage/billing?month=" + time.Now().UTC().Format("2006-01"), "alice", `"USD":202`},
		{"/admin/api/usage/billing?month=" + time.Now().UTC().Format("2006-01"), "alice", `"unpriced_search_fee":2`},
	} {
		w := limitsResponse(e, "GET", check.path, check.user, "", "")
		raw := strings.ReplaceAll(w.Body.String(), ": ", ":")
		if w.Code != 200 || !strings.Contains(raw, check.want) {
			t.Errorf("%s missing %s in %.800s", check.path, check.want, raw)
		}
	}
	// The mark stands with the cost, never among what the provider counted.
	for path, user := range map[string]string{"/admin/api/audit.csv": "alice", "/admin/api/usage": "alice", "/portal/api/usage": "bob"} {
		raw := limitsResponse(e, "GET", path, user, "", "").Body.String()
		if !strings.Contains(raw, "input_tokens") || regexp.MustCompile(`unpriced_search_fee(=|":)`).MatchString(raw) {
			t.Errorf("%s counts the missing fee: %.800s", path, raw)
		}
	}
	if q := pricing.Quantities(dims); q["input_tokens"] != 0 || len(q) != 4 {
		t.Errorf("quota counts %v", q)
	}
	a := meter.Attempt{Status: "ok", Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD"}, {Dim: "output_tokens", Currency: "USD"}, {Dim: meter.UnpricedSearchFee, PriceStatus: "unknown"}}}
	if attemptCost(a, true).PendingCostRows != 1 {
		t.Error("free tokens hide the missing search fee")
	}
	if modelCostSample(meter.Row{Status: "ok", Attempts: []meter.Attempt{a}, Dims: dims, Microdollars: total, Currency: "USD", PriceSource: "rate_card"}) {
		t.Error("incomplete fee used as a complete cost sample")
	}
	now := time.Now().UTC()
	spend, err := e.g.Ledger.UserMonthlyMicrodollars(t.Context(), "bob", now.Format("2006-01"))
	if err != nil || spend.SpentMicrodollars != 202 || spend.PendingCostRows != 2 {
		t.Fatal(spend, err)
	}
}

func TestHostedSearchExemption(t *testing.T) {
	e := limitsFixture(t)
	hits, holds := limitsModelUpstream(t, e, true)
	body := strings.TrimSuffix(limitsChat, "}") + `,"enable_search":true}`
	run := func(status int) meter.LedgerEvent {
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, status)
		e.g.Bus.Wait()
		return limitsLedgerEvent(t, e, w)
	}
	if ev := run(200); ev.QuotaExempt || !meter.EventRow(ev).HasUnpricedSearch() {
		t.Fatal("unlimited search missing its fee marker")
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
	if ev := run(400); ev.ErrorCode != quota.ErrNoBound.Error() || hits.Load() != 1 {
		t.Fatal("limited search reached the provider or wrong refusal", ev.ErrorCode)
	}
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	if ev := run(200); !ev.QuotaExempt || !meter.EventRow(ev).HasUnpricedSearch() || hits.Load() != 2 || holds.Load() != 0 {
		t.Fatal("exempt search was reserved or unmarked")
	}
}

func TestSearchPriceRequiresDirectUSD(t *testing.T) {
	e := limitsFixture(t)
	for _, tc := range []struct{ protocol, provider, currency string }{
		{string(chatAPI), "openai", "USD"}, {string(responsesAPI), "other", "USD"}, {string(responsesAPI), "openai", "CNY"},
	} {
		c := reserveCandidate(e, "USD")
		c.m.Upstream.URL = "https://api.openai.com/v1"
		c.m.Upstream.Protocol = tc.protocol
		c.providerID = tc.provider
		q := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
		tokens := int64(7)
		dims, total := q.searchTerms(c).settle(nil, &tokens, tc.currency, 1, true)
		if *total != 7 || len(dims) != 1 || dims[0].Dim != meter.UnpricedSearchFee {
			t.Errorf("%+v: %v, %d", tc, dims, *total)
		}
	}
}

func TestSearchAutomaticModel(t *testing.T) {
	e := limitsFixture(t)
	c := reserveCandidate(e, "USD")
	q := modelRequest{g: e.g, api: chatAPI}
	if err := json.Unmarshal([]byte(limitsChat), &q.body); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"gpt-5-search-api", "openai/gpt-4o-mini-search-preview", "openai/gpt-4o:online", "perplexity/sonar-pro-search",
		"openrouter/fusion", "openrouter/fusion-flash", "openrouter/fusion:free", "openrouter/fusion-flash:free", "OPENROUTER/FUSION-Flash:free",
	} {
		c.upstream = name
		if _, err := modelAttemptBound(&q, c, e.g.resolveAttemptRates(c, ""), channelDestination{}); !errors.Is(err, errAutomaticSearch) || !q.searchTerms(c).requested {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range []string{"orcarouter/fusion", "openrouter/fusionist", "digitalocean/stable-diffusion-3.5-large", "openai/gpt-4o"} {
		c.upstream = name
		if searchModel(name) || q.searchTerms(c).requested {
			t.Errorf("%s unexpectedly treated as automatic search model", name)
		}
	}
}

func TestSearchDisabledGLM(t *testing.T) {
	e := limitsFixture(t)
	hits, _ := limitsModelUpstream(t, e, true)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
	for _, disabled := range []string{`false`, `"False"`} {
		body := strings.TrimSuffix(limitsChat, "}") + `,"tools":[{"type":"web_search","web_search":{"enable":` + disabled + `}}]}`
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 200)
		e.g.Bus.Wait()
		if meter.EventRow(limitsLedgerEvent(t, e, w)).HasUnpricedSearch() {
			t.Errorf("disabled tool counted as a search: %s", disabled)
		}
	}
	if hits.Load() != 2 {
		t.Errorf("sent %d requests", hits.Load())
	}
}

func TestPartialSearchReceipt(t *testing.T) {
	tokens := int64(7)
	for _, priced := range []bool{true, false} {
		terms := hostedSearch{requested: true, priced: priced, unitMicros: 10000}
		dims, total := terms.settleReceipt(nil, &tokens, "USD", 1, false)
		if !(meter.Row{Dims: dims}).HasUnpricedSearch() || (priced && (*total != 10007 || len(dims) != 2 || dims[0].Dim != "web_search_requests")) || (!priced && (*total != 7 || len(dims) != 1)) {
			t.Errorf("priced=%v, %v %v", priced, dims, *total)
		}
	}
}

func TestManagedOpenRouterSearch(t *testing.T) {
	e := limitsFixture(t)
	hits := pricedPoolDeployment(t, e, "a", 20, poolReply(chatAPI))
	base := strings.TrimSuffix(strings.Replace(limitsChat, "mock/echo", "managed/pool", 1), "}")
	for _, limited := range []bool{false, true} {
		want := 200
		if limited {
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
			want = 400
		}
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", base+`,"plugins":[{"id":"web","enabled":false}]}`, 200)
		e.g.Bus.Wait()
		if meter.EventRow(limitsLedgerEvent(t, e, w)).HasUnpricedSearch() {
			t.Errorf("disabled plugin counted as a search, limited=%v", limited)
		}
		for _, fields := range []string{`"plugins":[{"id":"web"}]`, `"tools":[{"type":"openrouter:web_search"}]`} {
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", base+","+fields+"}", want)
			e.g.Bus.Wait()
			ev := limitsLedgerEvent(t, e, w)
			if limited && ev.ErrorCode != quota.ErrNoBound.Error() || !limited && !meter.EventRow(ev).HasUnpricedSearch() {
				t.Errorf("%s: %v %v", fields, ev.ErrorCode, meter.EventRow(ev).Dims)
			}
		}
	}
	if hits.Load() != 4 {
		t.Errorf("sent %d requests", hits.Load())
	}
}

func TestDisabledPluginOnline(t *testing.T) {
	q := modelRequest{api: chatAPI}
	if err := json.Unmarshal([]byte(`{"model":"openai/gpt-4o:online","plugins":[{"id":"web","enabled":false}]}`), &q.body); err != nil {
		t.Fatal(err)
	}
	if q.searchKind() == "" {
		t.Fatal(":online still requests search")
	}
}

func TestSearchModelFallback(t *testing.T) {
	for _, tc := range []struct {
		primary, backup string
		want, second    int
	}{
		{"sonar", "b", 429, 0},
		{"a", "sonar", 200, 1},
	} {
		t.Run(tc.primary, func(t *testing.T) {
			e := limitsFixture(t)
			_, first := addPoolDeployment(t, e, tc.primary, chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
			_, second := addPoolDeployment(t, e, tc.backup, chatAPI, 5, poolReply(chatAPI))
			body := strings.TrimSuffix(strings.Replace(limitsChat, "mock/echo", "managed/pool", 1), "}") + `,"plugins":[{"id":"web","enabled":false}]}`
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, tc.want)
			if first.Load() != 1 || int(second.Load()) != tc.second {
				t.Errorf("attempts: %d/%d", first.Load(), second.Load())
			}
		})
	}
}

func TestOpenRouterFusionSearch(t *testing.T) {
	t.Run("server tool on chat enforces bounds, marks unpriced search fee, and stops replay on 429", func(t *testing.T) {
		e := limitsFixture(t)
		ch, hits := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
		million := int64(1_000_000)
		ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
		if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
			t.Fatalf("price a: %d %s", code, raw)
		}
		body := `{"model":"managed/pool","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"openrouter:fusion"}]}`

		// Unlimited call succeeds and flags unpriced search fee.
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 200)
		e.g.Bus.Wait()
		if row := meter.EventRow(limitsLedgerEvent(t, e, w)); !row.HasUnpricedSearch() {
			t.Fatalf("unlimited chat missing unpriced_search_fee: %+v", row.Dims)
		}

		// Under spending limit, refused before reaching upstream.
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
		w = limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 400)
		e.g.Bus.Wait()
		if ev := limitsLedgerEvent(t, e, w); ev.ErrorCode != quota.ErrNoBound.Error() {
			t.Fatalf("limited chat error code = %q, want %q", ev.ErrorCode, quota.ErrNoBound.Error())
		}
		if hits.Load() != 1 {
			t.Fatalf("limited chat reached upstream: hits=%d", hits.Load())
		}

		// Exempt model allows the request and still flags unpriced search fee.
		limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
		w = limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 200)
		e.g.Bus.Wait()
		if ev := limitsLedgerEvent(t, e, w); !meter.EventRow(ev).HasUnpricedSearch() {
			t.Fatalf("exempt chat missing unpriced_search_fee: %+v", meter.EventRow(ev).Dims)
		}
		if hits.Load() != 2 {
			t.Fatalf("exempt chat hits=%d, want 2", hits.Load())
		}

		// HTTP 429 on a separate pool stops fallback (SlotNeeds.Hosted for fixed-name slots is verified in TestSlotDeclaredToolsOnly).
		e429 := limitsFixture(t)
		_, first := addPoolDeployment(t, e429, "p", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
		_, second := addPoolDeployment(t, e429, "b", chatAPI, 5, poolReply(chatAPI))
		limitsRequest(t, e429, "POST", "/v1/chat/completions", "", "kb", body, 429)
		e429.g.Bus.Wait()
		if first.Load() != 1 || second.Load() != 0 {
			t.Fatalf("429 chat replayed: first=%d second=%d", first.Load(), second.Load())
		}
	})

	t.Run("server tool on responses is refused by shared-state guard without reaching upstream", func(t *testing.T) {
		e := limitsFixture(t)
		ch, hits := addPoolDeployment(t, e, "a", responsesAPI, 20, poolReply(responsesAPI))
		million := int64(1_000_000)
		ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
		if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
			t.Fatalf("price a: %d %s", code, raw)
		}
		body := `{"model":"managed/pool","input":"hi","tools":[{"type":"openrouter:fusion"}]}`
		readActionable(t, limitsResponse(e, "POST", "/v1/responses", "", "kb", body), 400, "unsupported_model_input")
		if hits.Load() != 0 {
			t.Fatalf("responses openrouter:fusion reached upstream: hits=%d", hits.Load())
		}
	})

	t.Run("managed openrouter/fusion upstream slugs skip under limit, block without backup, and stay pending on 429", func(t *testing.T) {
		for _, proto := range []struct {
			name, path, body string
			api              modelAPI
		}{
			{"chat", "/v1/chat/completions", strings.Replace(limitsChat, "mock/echo", "managed/pool", 1), chatAPI},
			{"responses", "/v1/responses", `{"model":"managed/pool","input":"hi","max_output_tokens":16}`, responsesAPI},
		} {
			for _, slug := range []string{"openrouter/fusion", "openrouter/fusion-flash"} {
				t.Run(proto.name+"/"+slug, func(t *testing.T) {
					e := limitsFixture(t)
					ch, fusionHits := addPoolDeployment(t, e, "f", proto.api, 20, poolReply(proto.api))
					million := int64(1_000_000)
					ch.UpstreamModel = slug
					ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
					if code, _, raw := e.do("PUT", "/admin/api/channels/f", "ka", ch); code != 200 {
						t.Fatalf("update f: %d %s", code, raw)
					}

					// Unlimited call runs fusion route and marks unpriced search fee.
					w := limitsRequest(t, e, "POST", proto.path, "", "kb", proto.body, 200)
					e.g.Bus.Wait()
					if ev := limitsLedgerEvent(t, e, w); !meter.EventRow(ev).HasUnpricedSearch() {
						t.Fatalf("unlimited %s %s missing unpriced_search_fee: %+v", proto.name, slug, meter.EventRow(ev).Dims)
					}
					if fusionHits.Load() != 1 {
						t.Fatalf("unlimited %s %s hits=%d, want 1", proto.name, slug, fusionHits.Load())
					}

					// Under spending limit with no regular backup -> refused with 400.
					limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
					w = limitsRequest(t, e, "POST", proto.path, "", "kb", proto.body, 400)
					e.g.Bus.Wait()
					if ev := limitsLedgerEvent(t, e, w); ev.ErrorCode != quota.ErrNoBound.Error() {
						t.Fatalf("limited %s %s no-backup error = %q, want %q", proto.name, slug, ev.ErrorCode, quota.ErrNoBound.Error())
					}
					if fusionHits.Load() != 1 {
						t.Fatalf("limited %s %s no-backup reached upstream: hits=%d", proto.name, slug, fusionHits.Load())
					}

					// Adding a regular backup lets limited callers skip the fusion route and succeed.
					regCh, regHits := addPoolDeployment(t, e, "r", proto.api, 5, poolReply(proto.api))
					regCh.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
					if code, _, raw := e.do("PUT", "/admin/api/channels/r", "ka", regCh); code != 200 {
						t.Fatalf("price r: %d %s", code, raw)
					}
					limitsRequest(t, e, "POST", proto.path, "", "kb", proto.body, 200)
					e.g.Bus.Wait()
					if fusionHits.Load() != 1 || regHits.Load() != 1 {
						t.Fatalf("limited %s %s with backup hits fusion=%d regular=%d, want 1/1", proto.name, slug, fusionHits.Load(), regHits.Load())
					}

					// HTTP 429 on fusion upstream stops fallback and stays pending.
					e429 := limitsFixture(t)
					fc, first := addPoolDeployment(t, e429, "f", proto.api, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
					fc.UpstreamModel = slug
					if code, _, raw := e429.do("PUT", "/admin/api/channels/f", "ka", fc); code != 200 {
						t.Fatalf("update f 429: %d %s", code, raw)
					}
					_, second := addPoolDeployment(t, e429, "b", proto.api, 5, poolReply(proto.api))
					w = limitsRequest(t, e429, "POST", proto.path, "", "kb", proto.body, 429)
					e429.g.Bus.Wait()
					if first.Load() != 1 || second.Load() != 0 {
						t.Fatalf("429 %s %s replayed: first=%d second=%d", proto.name, slug, first.Load(), second.Load())
					}
					if got := memberCharge(meter.EventRow(limitsLedgerEvent(t, e429, w))); got != chargePending {
						t.Fatalf("429 %s %s memberCharge = %q, want %q", proto.name, slug, got, chargePending)
					}
				})
			}
		}
	})

	t.Run("standalone fusion plugin is not search and disabled web plugin does not disable fusion model", func(t *testing.T) {
		e := limitsFixture(t)
		hits := pricedPoolDeployment(t, e, "a", 20, poolReply(chatAPI))
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":160000}]}`, 200)
		body := strings.TrimSuffix(strings.Replace(limitsChat, "mock/echo", "managed/pool", 1), "}") + `,"plugins":[{"id":"fusion","preset":"general-fast"}]}`
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", body, 200)
		e.g.Bus.Wait()
		row := meter.EventRow(limitsLedgerEvent(t, e, w))
		if row.HasUnpricedSearch() {
			t.Fatalf("standalone fusion plugin flagged as unpriced search: %+v", row.Dims)
		}
		if hits.Load() != 1 {
			t.Fatalf("standalone fusion plugin hits=%d, want 1", hits.Load())
		}

		q := modelRequest{api: chatAPI}
		if err := json.Unmarshal([]byte(`{"model":"openrouter/fusion","plugins":[{"id":"web","enabled":false}]}`), &q.body); err != nil {
			t.Fatal(err)
		}
		if q.searchKind() != automaticSearchKind {
			t.Fatalf("openrouter/fusion with disabled web plugin: searchKind() = %q, want %q", q.searchKind(), automaticSearchKind)
		}
	})
}

func TestCatalogHostedSearchFreeAndRegionalCNY(t *testing.T) {
	e := limitsFixture(t)

	// DeepSeek Responses web_search has explicit $0 invocation fee: never marks unpriced_search_fee even without receipt.
	ds := reserveCandidate(e, "USD")
	ds.m.Upstream.URL = "https://api.deepseek.com"
	ds.m.Upstream.Protocol = string(responsesAPI)
	qDS := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
	dsTerms := qDS.searchTerms(ds)
	if !dsTerms.priced || dsTerms.unitMicros != 0 {
		t.Fatalf("deepseek terms = %+v, want priced=true unitMicros=0", dsTerms)
	}
	for _, tc := range []struct {
		count    int64
		reported bool
		currency string
	}{
		{0, false, "USD"},
		{0, true, "USD"},
		{2, true, "USD"},
		{2, false, "CNY"},
	} {
		tokens := int64(50)
		dims, total := dsTerms.settleReceipt(nil, &tokens, tc.currency, tc.count, tc.reported)
		if (meter.Row{Dims: dims}).HasUnpricedSearch() || *total != 50 {
			t.Errorf("deepseek %+v: dims=%+v total=%d", tc, dims, *total)
		}
		if tc.count > 0 && (len(dims) != 1 || dims[0].Dim != "web_search_requests" || dims[0].PriceStatus != "known" || dims[0].Cost != 0 || dims[0].Currency != "USD") {
			t.Errorf("deepseek %+v: unexpected dims=%+v", tc, dims)
		}
	}
	zeroFee := int64(0)
	cnyZero := hostedSearch{requested: true, priced: true, receiptProvesZero: true, currency: "CNY", unitMicros: zeroFee}
	toksUSD := int64(50)
	dimsCNYZero, totalCNYZero := cnyZero.settleReceipt(nil, &toksUSD, "USD", 2, true)
	if (meter.Row{Dims: dimsCNYZero}).HasUnpricedSearch() || *totalCNYZero != 50 || len(dimsCNYZero) != 1 || dimsCNYZero[0].Currency != "CNY" || dimsCNYZero[0].Cost != 0 || dimsCNYZero[0].PriceStatus != "known" {
		t.Errorf("usd tokens with cny zero search override: dims=%+v total=%d", dimsCNYZero, *totalCNYZero)
	}

	// Alibaba Cloud Bailian China resolves enable_search to CNY 4000 micros/call; Global stays unpriced.
	qBailian := modelRequest{api: chatAPI, body: map[string]any{"enable_search": true}}
	cn := reserveCandidate(e, "CNY")
	cn.m.Upstream.URL = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	cn.m.Upstream.Protocol = string(chatAPI)
	cnTerms := qBailian.searchTerms(cn)
	if !cnTerms.priced || cnTerms.currency != "CNY" || cnTerms.unitMicros != 4000 {
		t.Fatalf("bailian cn terms = %+v, want priced CNY 4000", cnTerms)
	}
	tokens := int64(100)
	dimsCNY, totalCNY := cnTerms.settleReceipt(nil, &tokens, "CNY", 2, true)
	if *totalCNY != 8100 || len(dimsCNY) != 1 || dimsCNY[0].Currency != "CNY" || dimsCNY[0].Cost != 0.008 {
		t.Fatalf("bailian cny settle: dims=%+v total=%d", dimsCNY, *totalCNY)
	}
	// Currency mismatch must never mix USD tokens with CNY search fee (B5).
	dimsMismatch, totalMismatch := cnTerms.settleReceipt(nil, &tokens, "USD", 2, true)
	if *totalMismatch != 100 || !(meter.Row{Dims: dimsMismatch}).HasUnpricedSearch() {
		t.Fatalf("bailian currency mismatch mixed: dims=%+v total=%d", dimsMismatch, *totalMismatch)
	}
	// Coding Plan China scales fee to 0.
	planCN := cn
	planCN.billingPolicy = pricing.AccountBillingPolicy{Mode: pricing.BillingSubscriptionQuota}
	if planTerms := qBailian.searchTerms(planCN); !planTerms.priced || planTerms.unitMicros != 0 {
		t.Fatalf("bailian coding plan terms = %+v, want priced=true unitMicros=0", planTerms)
	}
	// Global endpoint stays unpriced.
	global := cn
	mGlobal := *cn.m
	mGlobal.Upstream.URL = "https://dashscope-intl.aliyuncs.com/compatible-mode/v1"
	global.m = &mGlobal
	if gTerms := qBailian.searchTerms(global); gTerms.priced {
		t.Fatalf("bailian global unexpectedly priced: %+v", gTerms)
	}

	// Mixed triggers collapse to "other" and stay unpriced without an explicit override.
	qMixed := modelRequest{api: chatAPI, body: map[string]any{"enable_search": true, "tools": []any{map[string]any{"type": "web_search"}}}}
	if qMixed.searchKind() != "other" || qMixed.searchTerms(cn).priced {
		t.Fatalf("mixed triggers should collapse to other and stay unpriced: kind=%q terms=%+v", qMixed.searchKind(), qMixed.searchTerms(cn))
	}
}

func TestRateCardSearchFeeOverrideAndPersistence(t *testing.T) {
	e := limitsFixture(t)
	zero := int64(0)
	fee := int64(5000)
	neg := int64(-1)
	inRate := int64(1_000_000)
	outRate := int64(2_000_000)

	// Negative search fee must be rejected with 400.
	chBad, _ := addPoolDeployment(t, e, "bad", chatAPI, 10, poolReply(chatAPI))
	chBad.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &neg}
	if code, _, raw := e.do("PUT", "/admin/api/channels/bad", "ka", chBad); code != http.StatusBadRequest {
		t.Fatalf("negative search fee status=%d raw=%s, want 400", code, raw)
	}

	// Account-level and deployment-level search fee overrides round-trip via PUT/GET,
	// and a search-only deployment RateCard preserves account/catalog token pricing.
	ch, _ := addPoolDeployment(t, e, "relay", chatAPI, 20, poolReply(chatAPI))
	ch.RateCard = &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee}
	if code, _, raw := e.do("PUT", "/admin/api/channels/relay", "ka", ch); code != http.StatusOK {
		t.Fatalf("save search-only rate card: %d %s", code, raw)
	}
	code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET channels status=%d raw=%s", code, raw)
	}
	var resp struct {
		Channels []Channel `json:"channels"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode GET channels: %v", err)
	}
	var found bool
	for _, got := range resp.Channels {
		if got.ID == "relay" {
			found = true
			if got.RateCard == nil || got.RateCard.Currency != "CNY" || got.RateCard.SearchPerCallMicrodollars == nil || *got.RateCard.SearchPerCallMicrodollars != 5000 {
				t.Fatalf("relay rate_card = %+v, want CNY search_per_call_microdollars=5000", got.RateCard)
			}
		}
	}
	if !found {
		t.Fatalf("GET channels missing relay channel: %s", raw)
	}

	// Candidate lookup honors deployment override over account override, and never double-applies CostFactorBPS.
	half := int64(5000)
	c := reserveCandidate(e, "CNY")
	c.m.Upstream.URL = "https://relay.example/v1"
	c.m.Upstream.Protocol = string(chatAPI)
	c.billingPolicy = pricing.AccountBillingPolicy{CostFactorBPS: &half}
	c.accountRateCard = &pricing.RateCard{Currency: "CNY", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate, SearchPerCallMicrodollars: &zero}
	c.rateCard = &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee}
	q := modelRequest{api: chatAPI, body: map[string]any{"enable_search": true}}
	terms := q.searchTerms(c)
	if !terms.priced || terms.currency != "CNY" || terms.unitMicros != 5000 {
		t.Fatalf("override terms = %+v, want priced CNY 5000 (not scaled by CostFactorBPS)", terms)
	}
	// Token priceQuery inherits account token prices because deployment card is search-only.
	if pq := c.priceQuery(""); pq.own == nil || !pq.own.HasOwnTokenPrice() || *pq.own.InputMicrodollarsPer1M != inRate {
		t.Fatalf("search-only deployment card failed to inherit account token prices: %+v", pq.own)
	}
	// Subscription mode zeroes even an explicit override.
	c.billingPolicy = pricing.AccountBillingPolicy{Mode: pricing.BillingSubscriptionQuota}
	if sub := q.searchTerms(c); !sub.priced || sub.unitMicros != 0 {
		t.Fatalf("subscription override = %+v, want 0", sub)
	}
	// Without deployment search fee, account override applies.
	c.billingPolicy = pricing.AccountBillingPolicy{}
	c.rateCard = &pricing.RateCard{Currency: "CNY", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate}
	if acct := q.searchTerms(c); !acct.priced || acct.currency != "CNY" || acct.unitMicros != 0 {
		t.Fatalf("account override fallback = %+v, want priced CNY 0", acct)
	}

	// DB reload keeps OfficialPrice for search-only cards and drops it when token pricing is present.
	searchOnlyJSON := `{"currency":"CNY","search_per_call_microdollars":5000}`
	tokenCardJSON := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":5000}`
	connSearch := persistedConnection(access.ChannelRecord{
		ID: "c-reload", BaseURL: "https://relay.example/v1",
		Deployments: []access.DeploymentRecord{{
			ID: "d-search", Protocol: string(chatAPI), PublicModel: "m", UpstreamModel: "m",
			OfficialList: "anthropic", OfficialModel: "claude-sonnet-4", RateCardID: &searchOnlyJSON,
		}},
	}, laterValues{})
	if connSearch.Deployments[0].OfficialPrice == nil {
		t.Fatal("persistedConnection dropped OfficialPrice on search-only RateCard")
	}
	connToken := persistedConnection(access.ChannelRecord{
		ID: "c-reload", BaseURL: "https://relay.example/v1",
		Deployments: []access.DeploymentRecord{{
			ID: "d-token", Protocol: string(chatAPI), PublicModel: "m", UpstreamModel: "m",
			OfficialList: "anthropic", OfficialModel: "claude-sonnet-4", RateCardID: &tokenCardJSON,
		}},
	}, laterValues{})
	if connToken.Deployments[0].OfficialPrice != nil {
		t.Fatalf("persistedConnection kept OfficialPrice with token RateCard: %+v", connToken.Deployments[0].OfficialPrice)
	}

	// Non-zero relay overrides never prove zero billable searches for automatic/other tools,
	// while standard responses web_search does and explicit $0 overrides never mark unpriced.
	relay := reserveCandidate(e, "USD")
	relay.m.Upstream.URL = "https://relay.example/v1"
	relay.m.Upstream.Protocol = string(responsesAPI)
	relay.rateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee}
	tokens := int64(50)
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"openrouter/fusion", map[string]any{"model": "openrouter/fusion"}},
		{"web plugin", map[string]any{"plugins": []any{map[string]any{"id": "web"}}}},
	} {
		qOther := modelRequest{api: responsesAPI, body: tc.body}
		otherTerms := qOther.searchTerms(relay)
		dims, _ := otherTerms.settleReceipt(nil, &tokens, "USD", 0, true)
		if !(meter.Row{Dims: dims}).HasUnpricedSearch() {
			t.Fatalf("%s with non-zero override treated count=0 as proven zero: terms=%+v dims=%+v", tc.name, otherTerms, dims)
		}
	}
	qStd := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
	stdTerms := qStd.searchTerms(relay)
	dimsStd, totalStd := stdTerms.settleReceipt(nil, &tokens, "USD", 0, true)
	if (meter.Row{Dims: dimsStd}).HasUnpricedSearch() || *totalStd != 50 {
		t.Fatalf("standard web_search override count=0 failed: terms=%+v dims=%+v total=%d", stdTerms, dimsStd, *totalStd)
	}
	relay.rateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &zero}
	qFusion := modelRequest{api: responsesAPI, body: map[string]any{"model": "openrouter/fusion"}}
	dimsZero, totalZero := qFusion.searchTerms(relay).settleReceipt(nil, &tokens, "USD", 0, true)
	if (meter.Row{Dims: dimsZero}).HasUnpricedSearch() || *totalZero != 50 {
		t.Fatalf("explicit $0 fusion override marked unpriced: dims=%+v total=%d", dimsZero, *totalZero)
	}
}

func TestGeminiHostedSearchEndToEndReceipt(t *testing.T) {
	e := limitsFixture(t)
	var grounded atomic.Bool
	grounded.Store(true)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + `{"candidates":[{"content":{"parts":[{"text":"a"}]},"groundingMetadata":{"webSearchQueries":["s1"]}}]}` + "\n\n"))
			_, _ = w.Write([]byte("data: " + `{"candidates":[{"content":{"parts":[{"text":"b"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["s1","s2"]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}` + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if grounded.Load() {
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
			return
		}
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
	}))
	t.Cleanup(up.Close)

	ch := Channel{
		ID: "gem-search", Name: "Gemini Search", Protocol: string(geminiAPI),
		BaseURL: up.URL + "/v1beta", PublicModel: "gem-search", UpstreamModel: "gemini-2.5-flash",
		Enabled: true,
		RateCard: &pricing.RateCard{
			Currency:                  "USD",
			InputMicrodollarsPer1M:    new(int64(1_000_000)),
			OutputMicrodollarsPer1M:   new(int64(1_000_000)),
			SearchPerCallMicrodollars: new(int64(14_000)),
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create gem-search: %d %s", code, raw)
	}
	body := `{"contents":[{"role":"user","parts":[{"text":"news"}]}],"tools":[{"googleSearch":{}}]}`
	w := limitsRequest(t, e, "POST", "/v1beta/models/gem-search:generateContent", "", "kb", body, http.StatusOK)
	e.g.Bus.Wait()
	ev := limitsLedgerEvent(t, e, w)
	// 10 in + 5 out at $1/1M = 15 micros + 2 queries * 14,000 micros = 28,015 micros.
	if ev.Microdollars == nil || *ev.Microdollars != 28_015 || meter.EventRow(ev).HasUnpricedSearch() {
		t.Fatalf("grounded gemini settlement: micros=%v dims=%s", ev.Microdollars, ev.DimsJSON)
	}
	grounded.Store(false)
	w0 := limitsRequest(t, e, "POST", "/v1beta/models/gem-search:generateContent", "", "kb", body, http.StatusOK)
	e.g.Bus.Wait()
	ev0 := limitsLedgerEvent(t, e, w0)
	if ev0.Microdollars == nil || *ev0.Microdollars != 15 || meter.EventRow(ev0).HasUnpricedSearch() {
		t.Fatalf("ungrounded complete gemini settlement: micros=%v dims=%s", ev0.Microdollars, ev0.DimsJSON)
	}
	wSSE := limitsRequest(t, e, "POST", "/v1beta/models/gem-search:streamGenerateContent?alt=sse", "", "kb", body, http.StatusOK)
	e.g.Bus.Wait()
	evSSE := limitsLedgerEvent(t, e, wSSE)
	if evSSE.Microdollars == nil || *evSSE.Microdollars != 28_015 || meter.EventRow(evSSE).HasUnpricedSearch() {
		t.Fatalf("streaming gemini settlement: micros=%v dims=%s", evSSE.Microdollars, evSSE.DimsJSON)
	}
}

func TestSearchOnlyCardSiblingsAndAudit(t *testing.T) {
	e := limitsFixture(t)
	inRate := int64(1_000_000)
	outRate := int64(2_000_000)
	fee := int64(5_000)
	neg := int64(-1)

	// 1. supplierSettings.apply keeps OfficialPrice on search-only RateCard and drops it for token rates.
	official := &pricing.OfficialLink{List: "anthropic", Model: "claude-sonnet-4"}
	dSup := Deployment{ID: "d-sup", OfficialPrice: official}
	if err := (supplierSettings{RateCard: &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee}}).apply(&dSup); err != nil {
		t.Fatal(err)
	}
	if dSup.OfficialPrice == nil {
		t.Fatal("supplierSettings.apply cleared OfficialPrice on search-only RateCard")
	}
	if err := (supplierSettings{RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate}}).apply(&dSup); err != nil {
		t.Fatal(err)
	}
	if dSup.OfficialPrice != nil {
		t.Fatalf("supplierSettings.apply kept OfficialPrice with token RateCard: %+v", dSup.OfficialPrice)
	}

	// 2. priceProbe and Channel.priceQuery both inherit accountPrice for search-only deployment cards.
	acctCard := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate}
	searchOnly := &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee}
	chProbe := Channel{
		ID: "p-route", ConnectionID: "p-conn", Protocol: string(chatAPI), BaseURL: "https://relay.example/v1",
		PublicModel: "m", UpstreamModel: "m", RateCard: searchOnly, accountPrice: acctCard,
	}
	if pq := chProbe.priceQuery(""); pq.own == nil || !pq.own.HasOwnTokenPrice() || *pq.own.InputMicrodollarsPer1M != inRate {
		t.Fatalf("Channel.priceQuery dropped account token price: %+v", pq.own)
	}
	probeCall := &Call{RequestID: "probe-req"}
	e.g.priceProbe(t.Context(), probeCall, chProbe, pricing.Usage{"input_tokens": 10, "output_tokens": 5})
	if probeCall.costPending || probeCall.microdollars == nil || *probeCall.microdollars != 20 {
		t.Fatalf("priceProbe costPending=%t micros=%v, want 20", probeCall.costPending, probeCall.microdollars)
	}
	// offerPrice does not treat a search-only card as blocking an undated price offer.
	offerEnv := limitsFixture(t)
	offerEnv.g.Catalog = catalog.New()
	offerEnv.g.Catalog.SetModels("anthropic", priced("claude-sonnet-4", 3, 15))
	datedCh := Channel{
		ID: "p-dated", ConnectionID: "p-conn", Protocol: string(chatAPI), BaseURL: "https://relay.example/v1",
		PublicModel: "m", UpstreamModel: "claude-sonnet-4-20250514", RateCard: searchOnly,
	}
	if got := offerEnv.g.offerPrice(datedCh, "anthropic"); got == nil || got.Model != "claude-sonnet-4" {
		t.Fatalf("offerPrice blocked by search-only RateCard: %+v", got)
	}

	// 3. Connections API rejects negative search_per_call_microdollars.
	connBad := Connection{
		ID: "conn-neg", Name: "Neg", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &neg},
		Deployments: []Deployment{{ID: "conn-neg-d", Name: "d", Protocol: string(chatAPI), PublicModel: "m", UpstreamModel: "m", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", connBad); code != http.StatusBadRequest || !strings.Contains(raw, "non-negative") {
		t.Fatalf("POST /admin/api/connections negative search fee: %d %s, want 400 non-negative", code, raw)
	}

	// 4. Detaching a deployment with a search-only card keeps both account token pricing and deployment search fee.
	shared := Connection{
		ID: "conn-shared", Name: "Shared", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: acctCard,
		Deployments: []Deployment{
			{ID: "sh-1", Name: "s1", Protocol: string(chatAPI), PublicModel: "m1", UpstreamModel: "m1", Enabled: false, RateCard: searchOnly},
			{ID: "sh-2", Name: "s2", Protocol: string(chatAPI), PublicModel: "m2", UpstreamModel: "m2", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", shared); code != http.StatusCreated {
		t.Fatalf("create shared connection: %d %s", code, raw)
	}
	detachBody := Channel{
		ID: "sh-1", Name: "s1", Protocol: string(chatAPI), BaseURL: "https://relay.example/v1", Proxy: "system",
		PublicModel: "m1", UpstreamModel: "m1", Enabled: false, Revision: 1,
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/sh-1", "ka", detachBody); code != http.StatusOK {
		t.Fatalf("detach sh-1: %d %s", code, raw)
	}
	rows := e.g.channels.snapshot()
	var detached Channel
	for _, r := range rows {
		if r.ID == "sh-1" {
			detached = r
		}
	}
	if detached.ID != "sh-1" || detached.ConnectionID == "conn-shared" {
		t.Fatalf("expected sh-1 detached from conn-shared, got %+v", detached)
	}
	if detached.RateCard == nil || detached.RateCard.SearchPerCallMicrodollars == nil || *detached.RateCard.SearchPerCallMicrodollars != fee {
		t.Fatalf("detached sh-1 lost search fee override: %+v", detached.RateCard)
	}
	if detached.accountPrice == nil || !detached.accountPrice.HasOwnTokenPrice() || *detached.accountPrice.InputMicrodollarsPer1M != inRate {
		t.Fatalf("detached sh-1 lost account token pricing: %+v", detached.accountPrice)
	}

	// 5. BillingFreePool zeroes an explicit override; invalid override fails closed instead of falling through to DeepSeek $0.
	ds := reserveCandidate(e, "USD")
	ds.m.Upstream.URL = "https://api.deepseek.com"
	ds.m.Upstream.Protocol = string(responsesAPI)
	qDS := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
	ds.rateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee}
	ds.billingPolicy = pricing.AccountBillingPolicy{Mode: pricing.BillingFreePool}
	if free := qDS.searchTerms(ds); !free.priced || free.unitMicros != 0 {
		t.Fatalf("BillingFreePool override = %+v, want priced 0", free)
	}
	ds.billingPolicy = pricing.AccountBillingPolicy{}
	ds.rateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &neg}
	if inv := qDS.searchTerms(ds); inv.priced {
		t.Fatalf("negative override fell through to catalog rule: %+v", inv)
	}

	// 6. auditPrice emits search_per_call_microdollars diff when only the search fee changes.
	beforeJSON := `{"currency":"USD","search_per_call_microdollars":5000}`
	afterJSON := `{"currency":"USD","search_per_call_microdollars":14000}`
	var changes access.AuditChanges
	auditPrice(&changes, "route:sh-1", &beforeJSON, &afterJSON)
	if !strings.Contains(strings.Join(changes.Fields(), ","), "search_per_call_microdollars") {
		t.Fatalf("auditPrice omitted search_per_call_microdollars: %v", changes.Fields())
	}
}

func TestSearchOnlyCardOfficialPricePreservation(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10))
	official := &pricing.OfficialLink{List: "openai", Model: "gpt-x"}
	searchOnlyJSON := `{"currency":"CNY","search_per_call_microdollars":4000}`
	tokenCardJSON := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":4000}`

	// 1. Deployment-level search-only card survives OfficialPrice assignment.
	dSearch := Deployment{ID: "d-search", Protocol: string(chatAPI), PublicModel: "gpt-x", UpstreamModel: "gpt-x", Enabled: true, rateCardID: &searchOnlyJSON}
	if err := (supplierSettings{OfficialPrice: official}).apply(&dSearch); err != nil {
		t.Fatal(err)
	}
	if dSearch.OfficialPrice == nil || dSearch.rateCardID == nil || *dSearch.rateCardID != searchOnlyJSON {
		t.Fatalf("OfficialPrice assignment cleared deployment search-only rateCardID: official=%+v card=%v", dSearch.OfficialPrice, dSearch.rateCardID)
	}

	// Explicit ClearRateCard still clears a search-only card.
	if err := (supplierSettings{ClearRateCard: true}).apply(&dSearch); err != nil {
		t.Fatal(err)
	}
	if dSearch.rateCardID != nil {
		t.Fatalf("explicit ClearRateCard did not clear search-only card: %v", *dSearch.rateCardID)
	}

	// Token-priced card is still replaced when assigning OfficialPrice.
	dToken := Deployment{ID: "d-token", Protocol: string(chatAPI), PublicModel: "gpt-x", UpstreamModel: "gpt-x", Enabled: true, rateCardID: &tokenCardJSON}
	if err := (supplierSettings{OfficialPrice: official}).apply(&dToken); err != nil {
		t.Fatal(err)
	}
	if dToken.OfficialPrice == nil || dToken.rateCardID != nil {
		t.Fatalf("OfficialPrice assignment did not clear token rateCardID: official=%+v card=%v", dToken.OfficialPrice, dToken.rateCardID)
	}

	// 2. Single-route account-level search-only default survives applySettings with OfficialPrice.
	connSearch := Connection{
		ID: "c-search", BaseURL: "https://relay.example/v1", rateCardID: cloneStrPtr(&searchOnlyJSON),
		Deployments: []Deployment{{ID: "d1", Protocol: string(chatAPI), PublicModel: "gpt-x", UpstreamModel: "gpt-x", Enabled: true}},
	}
	routesSearch := []*Deployment{&connSearch.Deployments[0]}
	if err := e.g.applySettings(&connSearch, connSearch.Deployments[0], routesSearch, supplierSettings{OfficialPrice: official}); err != nil {
		t.Fatal(err)
	}
	if connSearch.rateCardID == nil || *connSearch.rateCardID != searchOnlyJSON {
		t.Fatalf("OfficialPrice assignment cleared account search-only default: %v", connSearch.rateCardID)
	}

	// Single-route account-level token default is still cleared when assigning OfficialPrice.
	connToken := Connection{
		ID: "c-token", BaseURL: "https://relay.example/v1", rateCardID: cloneStrPtr(&tokenCardJSON),
		Deployments: []Deployment{{ID: "d2", Protocol: string(chatAPI), PublicModel: "gpt-x", UpstreamModel: "gpt-x", Enabled: true}},
	}
	routesToken := []*Deployment{&connToken.Deployments[0]}
	if err := e.g.applySettings(&connToken, connToken.Deployments[0], routesToken, supplierSettings{OfficialPrice: official}); err != nil {
		t.Fatal(err)
	}
	if connToken.rateCardID != nil {
		t.Fatalf("OfficialPrice assignment did not clear account token default: %v", *connToken.rateCardID)
	}

	// Explicit ClearRateCard on single-route account still clears search-only default.
	if err := e.g.applySettings(&connSearch, connSearch.Deployments[0], routesSearch, supplierSettings{ClearRateCard: true}); err != nil {
		t.Fatal(err)
	}
	if connSearch.rateCardID != nil {
		t.Fatalf("explicit ClearRateCard did not clear account search-only default: %v", *connSearch.rateCardID)
	}
}

func TestSingleRouteReplacementAndUnverifiedToolOverride(t *testing.T) {
	e := limitsFixture(t)
	inRate := int64(1_000_000)
	outRate := int64(2_000_000)
	inEight := int64(8_000_000)
	outNine := int64(9_000_000)
	fee5 := int64(5_000)
	fee4 := int64(4_000)
	fee10 := int64(10_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}

	// 1a. PUT /admin/api/channels/{id}: replacing RateCard on a single-route channel clears stale duplicated conn.rateCardID search fee.
	anthCh := Channel{
		ID: "sr-anth", Name: "Anthropic", Protocol: string(messagesAPI),
		BaseURL: "https://api.anthropic.com", PublicModel: "sr-anth", UpstreamModel: "claude-sonnet-4",
		Enabled: false,
		RateCard: &pricing.RateCard{
			Currency: "USD", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate,
			SearchPerCallMicrodollars: &fee5,
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", anthCh); code != http.StatusCreated {
		t.Fatalf("create sr-anth: %d %s", code, raw)
	}
	anthUpd := anthCh
	anthUpd.Revision = 1
	anthUpd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inRate, OutputMicrodollarsPer1M: &outRate}
	if code, _, raw := e.do("PUT", "/admin/api/channels/sr-anth", "ka", anthUpd); code != http.StatusOK {
		t.Fatalf("update sr-anth: %d %s", code, raw)
	}
	anthSaved := findChan("sr-anth")
	anthCand := anthSaved.candidate(anthSaved.PublicModel)
	qAnth := modelRequest{api: messagesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}}}
	if terms := qAnth.searchTerms(anthCand); anthCand.accountRateCard != nil || !terms.priced || terms.currency != "USD" || terms.unitMicros != 10_000 {
		t.Errorf("sr-anth after channel replace: accountRateCard=%+v terms=%+v, want nil accountRateCard and catalog USD 10000", anthCand.accountRateCard, terms)
	}

	// 1b. PUT /admin/api/suppliers: replacing a search-only single-route card with token card clears stale CNY search fee.
	dsCh := Channel{
		ID: "sr-ds", Name: "DeepSeek", Protocol: string(responsesAPI),
		BaseURL: "https://api.deepseek.com", PublicModel: "sr-ds", UpstreamModel: "deepseek-chat",
		Enabled: false,
		RateCard: &pricing.RateCard{
			Currency: "CNY", SearchPerCallMicrodollars: &fee4,
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", dsCh); code != http.StatusCreated {
		t.Fatalf("create sr-ds: %d %s", code, raw)
	}
	supBody := map[string]any{
		"routes": []routeRef{{ID: "sr-ds", Revision: 1}},
		"settings": map[string]any{
			"rate_card": map[string]any{
				"currency":                   "USD",
				"input_microdollars_per_1m":  inRate,
				"output_microdollars_per_1m": outRate,
			},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", supBody); code != http.StatusOK {
		t.Fatalf("update sr-ds via suppliers: %d %s", code, raw)
	}
	dsSaved := findChan("sr-ds")
	dsCand := dsSaved.candidate(dsSaved.PublicModel)
	qDS := modelRequest{api: responsesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}}
	if terms := qDS.searchTerms(dsCand); dsCand.accountRateCard != nil || !terms.priced || terms.currency != "USD" || terms.unitMicros != 0 {
		t.Errorf("sr-ds after supplier replace: accountRateCard=%+v terms=%+v, want nil accountRateCard and catalog USD 0", dsCand.accountRateCard, terms)
	}

	// 1c. Preservation: single-route Connection with account token default keeps token default when route adds search-only override.
	connKeep := Connection{
		ID: "conn-keep", Name: "Keep", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inEight, OutputMicrodollarsPer1M: &outNine},
		Deployments: []Deployment{{ID: "d-keep", Name: "d-keep", Protocol: string(chatAPI), PublicModel: "m-keep", UpstreamModel: "m-keep", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", connKeep); code != http.StatusCreated {
		t.Fatalf("create conn-keep: %d %s", code, raw)
	}
	keepUpd := Channel{
		ID: "d-keep", Name: "d-keep", Protocol: string(chatAPI), BaseURL: "https://relay.example/v1",
		PublicModel: "m-keep", UpstreamModel: "m-keep", Enabled: false, Revision: 1,
		RateCard: &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee5},
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/d-keep", "ka", keepUpd); code != http.StatusOK {
		t.Fatalf("update d-keep with search-only card: %d %s", code, raw)
	}
	keepSaved := findChan("d-keep")
	if keepSaved.accountPrice == nil || keepSaved.accountPrice.InputMicrodollarsPer1M == nil || *keepSaved.accountPrice.InputMicrodollarsPer1M != inEight {
		t.Errorf("d-keep lost account token default: %+v", keepSaved.accountPrice)
	}
	if keepSaved.RateCard == nil || keepSaved.RateCard.SearchPerCallMicrodollars == nil || *keepSaved.RateCard.SearchPerCallMicrodollars != fee5 {
		t.Errorf("d-keep lost deployment search fee: %+v", keepSaved.RateCard)
	}

	// 2. Unverified web_search_* versions under non-zero override must NOT prove zero billable searches.
	tokens := int64(50)
	for _, tc := range []struct {
		name      string
		api       modelAPI
		toolType  string
		wantProve bool
	}{
		{"messages unverified 20990101", messagesAPI, "web_search_20990101", false},
		{"messages preview", messagesAPI, "web_search_preview", false},
		{"responses preview", responsesAPI, "web_search_preview", false},
		{"responses unverified 20990101", responsesAPI, "web_search_20990101", false},
		{"messages 20260318", messagesAPI, "web_search_20260318", true},
		{"responses web_search", responsesAPI, "web_search", true},
	} {
		cand := reserveCandidate(e, "USD")
		cand.m.Upstream.URL = "https://relay.example/v1"
		cand.m.Upstream.Protocol = string(tc.api)
		cand.rateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee10}
		q := modelRequest{api: tc.api, body: map[string]any{"tools": []any{map[string]any{"type": tc.toolType, "name": "web_search"}}}}
		terms := q.searchTerms(cand)
		dims, _ := terms.settleReceipt(nil, &tokens, "USD", 0, true)
		hasUnpriced := (meter.Row{Dims: dims}).HasUnpricedSearch()
		if terms.receiptProvesZero != tc.wantProve || hasUnpriced == tc.wantProve {
			t.Errorf("%s: receiptProvesZero=%t hasUnpriced=%t, want prove=%t", tc.name, terms.receiptProvesZero, hasUnpriced, tc.wantProve)
		}
	}
}

func TestSingleRouteSearchOnlyReplaceAndOfficialDetach(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10))
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	fee5 := int64(5_000)
	fee9 := int64(9_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}

	// Case A1: POST /admin/api/channels duplicates token+search card; replacing with search-only via PUT /channels clears stale token duplicate.
	tokCh := Channel{
		ID: "sr-tok", Name: "RelayTok", Protocol: string(chatAPI),
		BaseURL: "https://relay.example/v1", PublicModel: "sr-tok", UpstreamModel: "m",
		Enabled: false,
		RateCard: &pricing.RateCard{
			Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2,
			SearchPerCallMicrodollars: &fee5,
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", tokCh); code != http.StatusCreated {
		t.Fatalf("create sr-tok: %d %s", code, raw)
	}
	tokUpd := tokCh
	tokUpd.Revision = 1
	tokUpd.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee9}
	if code, _, raw := e.do("PUT", "/admin/api/channels/sr-tok", "ka", tokUpd); code != http.StatusOK {
		t.Fatalf("update sr-tok: %d %s", code, raw)
	}
	savedTok := findChan("sr-tok")
	resolvedTok := e.g.resolvePrice(savedTok.priceQuery(""))
	if savedTok.accountPrice != nil || savedTok.RateCard == nil || savedTok.RateCard.SearchPerCallMicrodollars == nil || *savedTok.RateCard.SearchPerCallMicrodollars != fee9 || resolvedTok.Source != pricing.SourceUnknown {
		t.Errorf("sr-tok after search-only replace: accountPrice=%+v rateCard=%+v resolved=%+v, want nil accountPrice, search=9000, source=unknown", savedTok.accountPrice, savedTok.RateCard, resolvedTok)
	}

	// Case A2: Same replacement via PUT /admin/api/suppliers.
	tokSup := Channel{
		ID: "sr-tok-sup", Name: "RelayTokSup", Protocol: string(chatAPI),
		BaseURL: "https://relay.example/v1", PublicModel: "sr-tok-sup", UpstreamModel: "m",
		Enabled: false,
		RateCard: &pricing.RateCard{
			Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2,
			SearchPerCallMicrodollars: &fee5,
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", tokSup); code != http.StatusCreated {
		t.Fatalf("create sr-tok-sup: %d %s", code, raw)
	}
	supBody := map[string]any{
		"routes": []routeRef{{ID: "sr-tok-sup", Revision: 1}},
		"settings": map[string]any{
			"rate_card": map[string]any{
				"currency":                     "USD",
				"search_per_call_microdollars": fee9,
			},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", supBody); code != http.StatusOK {
		t.Fatalf("update sr-tok-sup via suppliers: %d %s", code, raw)
	}
	savedSup := findChan("sr-tok-sup")
	if savedSup.accountPrice != nil || savedSup.RateCard == nil || savedSup.RateCard.SearchPerCallMicrodollars == nil || *savedSup.RateCard.SearchPerCallMicrodollars != fee9 {
		t.Errorf("sr-tok-sup after supplier search-only replace: accountPrice=%+v rateCard=%+v, want nil accountPrice and search=9000", savedSup.accountPrice, savedSup.RateCard)
	}

	// Case B1: Detaching a route with OfficialPrice != nil and d.rateCardID == nil preserves account SearchPerCallMicrodollars without resurrecting token rates.
	offConn := Connection{
		ID: "conn-off-det", Name: "OffDet", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{
			{ID: "off-1", Name: "off-1", Protocol: string(chatAPI), PublicModel: "off-1", UpstreamModel: "gpt-x", Enabled: false},
			{ID: "off-2", Name: "off-2", Protocol: string(chatAPI), PublicModel: "off-2", UpstreamModel: "m2", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", offConn); code != http.StatusCreated {
		t.Fatalf("create conn-off-det: %d %s", code, raw)
	}
	// Seed OfficialPrice directly because the account default is already token-priced.
	e.g.channels.mu.Lock()
	connsOff := make([]Connection, len(e.g.channels.connections))
	for i, c := range e.g.channels.connections {
		connsOff[i] = c.clone()
		if connsOff[i].ID == "conn-off-det" {
			connsOff[i].Deployments[0].OfficialPrice = &pricing.OfficialLink{List: "openai", Model: "gpt-x"}
		}
	}
	e.g.channels.mu.Unlock()
	if err := e.g.commitRoutingWithAudit(connsOff, e.g.channels.proxies, nil); err != nil {
		t.Fatalf("seed OfficialPrice on off-1: %v", err)
	}
	offDetach := Channel{
		ID: "off-1", Name: "off-1", Protocol: string(chatAPI), BaseURL: "https://relay.example/v1", Proxy: "system",
		PublicModel: "off-1", UpstreamModel: "gpt-x", Enabled: false, Revision: findChan("off-1").Revision,
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/off-1", "ka", offDetach); code != http.StatusOK {
		t.Fatalf("detach off-1: %d %s", code, raw)
	}
	savedOff := findChan("off-1")
	if savedOff.OfficialPrice == nil || savedOff.RateCard != nil || savedOff.accountPrice == nil || savedOff.accountPrice.HasOwnTokenPrice() || savedOff.accountPrice.SearchPerCallMicrodollars == nil || *savedOff.accountPrice.SearchPerCallMicrodollars != fee5 {
		t.Errorf("detached off-1: official=%+v accountPrice=%+v rateCard=%+v, want official!=nil, rateCard=nil, search-only accountPrice=5000", savedOff.OfficialPrice, savedOff.accountPrice, savedOff.RateCard)
	}
	offTokenUpd := savedOff
	offTokenUpd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/off-1", "ka", offTokenUpd); code != http.StatusOK {
		t.Fatalf("token-only update on detached off-1: %d %s", code, raw)
	}
	afterOffToken := findChan("off-1")
	if afterOffToken.OfficialPrice != nil || afterOffToken.RateCard == nil || afterOffToken.RateCard.InputMicrodollarsPer1M == nil || *afterOffToken.RateCard.InputMicrodollarsPer1M != in3 || afterOffToken.accountPrice == nil || afterOffToken.accountPrice.SearchPerCallMicrodollars == nil || *afterOffToken.accountPrice.SearchPerCallMicrodollars != fee5 {
		t.Errorf("detached off-1 after token-only PUT: official=%+v accountPrice=%+v rateCard=%+v", afterOffToken.OfficialPrice, afterOffToken.accountPrice, afterOffToken.RateCard)
	}

	// Case B2: Detaching a route with its own token-only RateCard preserves account SearchPerCallMicrodollars via search-only accountPrice.
	tokConn := Connection{
		ID: "conn-tok-det", Name: "TokDet", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{
			{ID: "tok-1", Name: "tok-1", Protocol: string(chatAPI), PublicModel: "tok-1", UpstreamModel: "m1", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
			{ID: "tok-2", Name: "tok-2", Protocol: string(chatAPI), PublicModel: "tok-2", UpstreamModel: "m2", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", tokConn); code != http.StatusCreated {
		t.Fatalf("create conn-tok-det: %d %s", code, raw)
	}
	tokDetach := Channel{
		ID: "tok-1", Name: "tok-1", Protocol: string(chatAPI), BaseURL: "https://relay.example/v1", Proxy: "system",
		PublicModel: "tok-1", UpstreamModel: "m1", Enabled: false, Revision: 1,
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/tok-1", "ka", tokDetach); code != http.StatusOK {
		t.Fatalf("detach tok-1: %d %s", code, raw)
	}
	savedTokDet := findChan("tok-1")
	tokDetCand := savedTokDet.candidate(savedTokDet.PublicModel)
	qSearch := modelRequest{api: chatAPI, body: map[string]any{"enable_search": true}}
	if savedTokDet.RateCard == nil || savedTokDet.RateCard.InputMicrodollarsPer1M == nil || *savedTokDet.RateCard.InputMicrodollarsPer1M != in3 {
		t.Errorf("detached tok-1 lost own token card: %+v", savedTokDet.RateCard)
	}
	if terms := qSearch.searchTerms(tokDetCand); !terms.priced || terms.unitMicros != fee5 {
		t.Errorf("detached tok-1 lost account search fee override: accountRateCard=%+v terms=%+v", tokDetCand.accountRateCard, terms)
	}
}

func TestSingleRouteDistinctDefaultRoundTripAndDetachEcho(t *testing.T) {
	e := limitsFixture(t)
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	fee4 := int64(4_000)
	fee5 := int64(5_000)
	fee9 := int64(9_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}

	// 1. Detach Case B2 while echoing the route's token-only RateCard from GET /admin/api/channels.
	tokConn := Connection{
		ID: "conn-echo-det", Name: "EchoDet", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{
			{ID: "echo-1", Name: "echo-1", Protocol: string(chatAPI), PublicModel: "echo-1", UpstreamModel: "m1", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
			{ID: "echo-2", Name: "echo-2", Protocol: string(chatAPI), PublicModel: "echo-2", UpstreamModel: "m2", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", tokConn); code != http.StatusCreated {
		t.Fatalf("create conn-echo-det: %d %s", code, raw)
	}
	echoBefore := findChan("echo-1")
	echoDetach := echoBefore
	echoDetach.Proxy = "system"
	echoDetach.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/echo-1", "ka", echoDetach); code != http.StatusOK {
		t.Fatalf("detach echo-1: %d %s", code, raw)
	}
	echoDetached := findChan("echo-1")
	if echoDetached.accountPrice == nil || echoDetached.accountPrice.SearchPerCallMicrodollars == nil || *echoDetached.accountPrice.SearchPerCallMicrodollars != fee5 || echoDetached.accountPrice.HasOwnTokenPrice() {
		t.Errorf("detach echo-1 echoing token-only card lost search-only account default: %+v", echoDetached.accountPrice)
	}

	// 2. Benign round-trip PUT /admin/api/channels/{id} echoing the token-only RateCard must keep search-only account default.
	echoRename := echoDetached
	echoRename.Name = "echo-1-renamed"
	echoRename.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/echo-1", "ka", echoRename); code != http.StatusOK {
		t.Fatalf("rename echo-1: %d %s", code, raw)
	}
	echoAfterChan := findChan("echo-1")
	if echoAfterChan.accountPrice == nil || echoAfterChan.accountPrice.SearchPerCallMicrodollars == nil || *echoAfterChan.accountPrice.SearchPerCallMicrodollars != fee5 {
		t.Errorf("round-trip PUT /admin/api/channels/echo-1 wiped search-only account default: %+v", echoAfterChan.accountPrice)
	}

	// 3. Independent PUT /admin/api/suppliers round-trip with a real token-rate mutation (so changeSuppliers commits) must keep CNY search-only account default,
	// and a subsequent token+search replacement must clear the old search-only default.
	in4 := int64(4_000_000)
	out8 := int64(8_000_000)
	supConn := Connection{
		ID: "conn-sup-rt", Name: "SupRT", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
		Deployments: []Deployment{{ID: "sup-rt-1", Name: "sup-rt-1", Protocol: string(chatAPI), PublicModel: "sup-rt-1", UpstreamModel: "m", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", supConn); code != http.StatusCreated {
		t.Fatalf("create conn-sup-rt: %d %s", code, raw)
	}
	supKeep := map[string]any{
		"routes": []routeRef{{ID: "sup-rt-1", Revision: 1}},
		"settings": map[string]any{
			"rate_card": map[string]any{
				"currency":                   "USD",
				"input_microdollars_per_1m":  in4,
				"output_microdollars_per_1m": out8,
			},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", supKeep); code != http.StatusOK {
		t.Fatalf("supplier update sup-rt-1: %d %s", code, raw)
	}
	supAfter := findChan("sup-rt-1")
	if supAfter.Revision != 2 || supAfter.RateCard == nil || supAfter.RateCard.InputMicrodollarsPer1M == nil || *supAfter.RateCard.InputMicrodollarsPer1M != in4 {
		t.Errorf("supplier update sup-rt-1 did not commit token mutation: rev=%d card=%+v", supAfter.Revision, supAfter.RateCard)
	}
	if supAfter.accountPrice == nil || supAfter.accountPrice.Currency != "CNY" || supAfter.accountPrice.SearchPerCallMicrodollars == nil || *supAfter.accountPrice.SearchPerCallMicrodollars != fee4 {
		t.Errorf("supplier update sup-rt-1 wiped CNY search-only account default: %+v", supAfter.accountPrice)
	}
	supReplace := map[string]any{
		"routes": []routeRef{{ID: "sup-rt-1", Revision: supAfter.Revision}},
		"settings": map[string]any{
			"rate_card": map[string]any{
				"currency":                     "USD",
				"input_microdollars_per_1m":    in4,
				"output_microdollars_per_1m":   out8,
				"search_per_call_microdollars": fee9,
			},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", supReplace); code != http.StatusOK {
		t.Fatalf("supplier token+search replace sup-rt-1: %d %s", code, raw)
	}
	supReplaced := findChan("sup-rt-1")
	if supReplaced.accountPrice != nil || supReplaced.RateCard == nil || supReplaced.RateCard.SearchPerCallMicrodollars == nil || *supReplaced.RateCard.SearchPerCallMicrodollars != fee9 {
		t.Errorf("supplier token+search replace sup-rt-1 did not clear old search-only default: account=%+v card=%+v", supReplaced.accountPrice, supReplaced.RateCard)
	}

	// 4. Cross-currency single-route connection (USD token-only deployment, CNY search-only account default) survives rename round-trip.
	xcurConn := Connection{
		ID: "conn-xcur-rt", Name: "XCurRT", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
		Deployments: []Deployment{{ID: "xcur-1", Name: "xcur-1", Protocol: string(chatAPI), PublicModel: "xcur-1", UpstreamModel: "m", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", xcurConn); code != http.StatusCreated {
		t.Fatalf("create conn-xcur-rt: %d %s", code, raw)
	}
	xcurRename := findChan("xcur-1")
	xcurRename.Name = "xcur-1-renamed"
	xcurRename.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/xcur-1", "ka", xcurRename); code != http.StatusOK {
		t.Fatalf("rename xcur-1: %d %s", code, raw)
	}
	xcurAfter := findChan("xcur-1")
	if xcurAfter.accountPrice == nil || xcurAfter.accountPrice.Currency != "CNY" || xcurAfter.accountPrice.SearchPerCallMicrodollars == nil || *xcurAfter.accountPrice.SearchPerCallMicrodollars != fee4 {
		t.Errorf("round-trip PUT /admin/api/channels/xcur-1 wiped CNY search-only account default: %+v", xcurAfter.accountPrice)
	}

	// 5. Distinct token-only route under token+search account default survives token-only round-trip PUT.
	tsConn := Connection{
		ID: "conn-ts-rt", Name: "TSRT", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "ts-1", Name: "ts-1", Protocol: string(chatAPI), PublicModel: "ts-1", UpstreamModel: "m", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", tsConn); code != http.StatusCreated {
		t.Fatalf("create conn-ts-rt: %d %s", code, raw)
	}
	tsRename := findChan("ts-1")
	tsRename.Name = "ts-1-renamed"
	tsRename.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/ts-1", "ka", tsRename); code != http.StatusOK {
		t.Fatalf("rename ts-1: %d %s", code, raw)
	}
	tsAfter := findChan("ts-1")
	if tsAfter.accountPrice == nil || tsAfter.accountPrice.SearchPerCallMicrodollars == nil || *tsAfter.accountPrice.SearchPerCallMicrodollars != fee5 {
		t.Errorf("round-trip PUT /admin/api/channels/ts-1 wiped token+search account default: %+v", tsAfter.accountPrice)
	}

	// 6. Explicit token+search write on echo-1 supersedes and clears the search-only account default.
	echoReplace := echoAfterChan
	echoReplace.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}
	if code, _, raw := e.do("PUT", "/admin/api/channels/echo-1", "ka", echoReplace); code != http.StatusOK {
		t.Fatalf("replace echo-1 with token+search: %d %s", code, raw)
	}
	echoReplaced := findChan("echo-1")
	if echoReplaced.accountPrice != nil || echoReplaced.RateCard == nil || echoReplaced.RateCard.SearchPerCallMicrodollars == nil || *echoReplaced.RateCard.SearchPerCallMicrodollars != fee9 {
		t.Errorf("explicit token+search write on echo-1 did not clear old search-only default: account=%+v card=%+v", echoReplaced.accountPrice, echoReplaced.RateCard)
	}

	// 7. Negative detach check: explicitly stripping a route's own search fee during detach must NOT resurrect the account search fee.
	stripConn := Connection{
		ID: "conn-strip-det", Name: "StripDet", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{
			{ID: "strip-1", Name: "strip-1", Protocol: string(chatAPI), PublicModel: "strip-1", UpstreamModel: "m1", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}},
			{ID: "strip-2", Name: "strip-2", Protocol: string(chatAPI), PublicModel: "strip-2", UpstreamModel: "m2", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", stripConn); code != http.StatusCreated {
		t.Fatalf("create conn-strip-det: %d %s", code, raw)
	}
	stripDetach := findChan("strip-1")
	stripDetach.Proxy = "system"
	stripDetach.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/strip-1", "ka", stripDetach); code != http.StatusOK {
		t.Fatalf("detach strip-1: %d %s", code, raw)
	}
	stripAfter := findChan("strip-1")
	if (stripAfter.accountPrice != nil && stripAfter.accountPrice.SearchPerCallMicrodollars != nil) || (stripAfter.RateCard != nil && stripAfter.RateCard.SearchPerCallMicrodollars != nil) {
		t.Errorf("detach strip-1 resurrected account search fee after explicit removal: account=%+v card=%+v", stripAfter.accountPrice, stripAfter.RateCard)
	}
}

func TestSingleRouteSearchStripAndOfficialTokenOverride(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10))
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	fee4 := int64(4_000)
	fee5 := int64(5_000)
	fee9 := int64(9_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}

	// A1: non-detach PUT /admin/api/channels/{id} explicitly stripping a route's own search fee must not resurrect hidden account search default.
	for _, tc := range []struct {
		connID, chID string
		acctCard     *pricing.RateCard
	}{
		{"conn-strip-usd", "strip-usd-1", &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5}},
		{"conn-strip-cny", "strip-cny-1", &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4}},
	} {
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1",
			RateCard:    tc.acctCard,
			Deployments: []Deployment{{ID: tc.chID, Name: tc.chID, Protocol: string(chatAPI), PublicModel: tc.chID, UpstreamModel: "m", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}}},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		upd := findChan(tc.chID)
		upd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.chID, "ka", upd); code != http.StatusOK {
			t.Fatalf("strip search on %s: %d %s", tc.chID, code, raw)
		}
		got := findChan(tc.chID)
		if got.accountPrice != nil || (got.RateCard != nil && got.RateCard.SearchPerCallMicrodollars != nil) {
			t.Errorf("A1 %s resurrected account search fee: account=%+v card=%+v", tc.chID, got.accountPrice, got.RateCard)
		}
	}

	// A2: non-detach PUT /admin/api/suppliers explicitly stripping a route's own search fee must not resurrect hidden CNY search default.
	supStripConn := Connection{
		ID: "conn-sup-strip", Name: "SupStrip", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
		Deployments: []Deployment{{ID: "sup-strip-1", Name: "sup-strip-1", Protocol: string(chatAPI), PublicModel: "sup-strip-1", UpstreamModel: "m", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", supStripConn); code != http.StatusCreated {
		t.Fatalf("create conn-sup-strip: %d %s", code, raw)
	}
	supStripBody := map[string]any{
		"routes": []routeRef{{ID: "sup-strip-1", Revision: 1}},
		"settings": map[string]any{
			"rate_card": map[string]any{
				"currency":                   "USD",
				"input_microdollars_per_1m":  in3,
				"output_microdollars_per_1m": out6,
			},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", supStripBody); code != http.StatusOK {
		t.Fatalf("supplier strip sup-strip-1: %d %s", code, raw)
	}
	gotSupStrip := findChan("sup-strip-1")
	if gotSupStrip.Revision != 2 || gotSupStrip.accountPrice != nil || (gotSupStrip.RateCard != nil && gotSupStrip.RateCard.SearchPerCallMicrodollars != nil) {
		t.Errorf("A2 sup-strip-1 resurrected search fee: rev=%d account=%+v card=%+v", gotSupStrip.Revision, gotSupStrip.accountPrice, gotSupStrip.RateCard)
	}

	// B1: non-detach OfficialPrice route (d.rateCardID == nil) writing token-only RateCard must keep hidden account search default.
	for _, tc := range []struct {
		connID, chID string
		viaSupplier  bool
	}{
		{"conn-off-tok-ch", "off-tok-ch", false},
		{"conn-off-tok-sup", "off-tok-sup", true},
	} {
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1",
			RateCard:    &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
			Deployments: []Deployment{{ID: tc.chID, Name: tc.chID, Protocol: string(chatAPI), PublicModel: tc.chID, UpstreamModel: "gpt-x", Enabled: false}},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		assignOff := map[string]any{
			"routes":   []routeRef{{ID: tc.chID, Revision: 1}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", assignOff); code != http.StatusOK {
			t.Fatalf("assign official %s: %d %s", tc.chID, code, raw)
		}
		if tc.viaSupplier {
			body := map[string]any{
				"routes": []routeRef{{ID: tc.chID, Revision: findChan(tc.chID).Revision}},
				"settings": map[string]any{
					"rate_card": map[string]any{
						"currency":                   "USD",
						"input_microdollars_per_1m":  in3,
						"output_microdollars_per_1m": out6,
					},
				},
			}
			if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
				t.Fatalf("supplier token override %s: %d %s", tc.chID, code, raw)
			}
		} else {
			upd := findChan(tc.chID)
			upd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
			if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.chID, "ka", upd); code != http.StatusOK {
				t.Fatalf("channel token override %s: %d %s", tc.chID, code, raw)
			}
		}
		got := findChan(tc.chID)
		if got.OfficialPrice != nil || got.RateCard == nil || got.RateCard.InputMicrodollarsPer1M == nil || *got.RateCard.InputMicrodollarsPer1M != in3 {
			t.Errorf("B1 %s token override mismatch: official=%+v card=%+v", tc.chID, got.OfficialPrice, got.RateCard)
		}
		if got.accountPrice == nil || got.accountPrice.Currency != "CNY" || got.accountPrice.SearchPerCallMicrodollars == nil || *got.accountPrice.SearchPerCallMicrodollars != fee4 {
			t.Errorf("B1 %s wiped hidden CNY search-only default: %+v", tc.chID, got.accountPrice)
		}
	}

	// B1 (token+search default + seeded OfficialPrice): PUT /admin/api/channels/{id} token-only preserves search fee while resolving new token rate.
	tsOffConn := Connection{
		ID: "conn-tsoff-ch", Name: "TSOffCh", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "tsoff-ch", Name: "tsoff-ch", Protocol: string(chatAPI), PublicModel: "tsoff-ch", UpstreamModel: "gpt-x", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", tsOffConn); code != http.StatusCreated {
		t.Fatalf("create conn-tsoff-ch: %d %s", code, raw)
	}
	e.g.channels.mu.Lock()
	connsSeed := make([]Connection, len(e.g.channels.connections))
	for i, c := range e.g.channels.connections {
		connsSeed[i] = c.clone()
		if connsSeed[i].ID == "conn-tsoff-ch" {
			connsSeed[i].Deployments[0].OfficialPrice = &pricing.OfficialLink{List: "openai", Model: "gpt-x"}
		}
	}
	e.g.channels.mu.Unlock()
	if err := e.g.commitRoutingWithAudit(connsSeed, e.g.channels.proxies, nil); err != nil {
		t.Fatalf("seed OfficialPrice on tsoff-ch: %v", err)
	}
	tsOffUpd := findChan("tsoff-ch")
	tsOffUpd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/tsoff-ch", "ka", tsOffUpd); code != http.StatusOK {
		t.Fatalf("channel token override tsoff-ch: %d %s", code, raw)
	}
	gotTSOff := findChan("tsoff-ch")
	resolvedTSOff := e.g.resolvePrice(gotTSOff.priceQuery(""))
	if gotTSOff.accountPrice == nil || gotTSOff.accountPrice.SearchPerCallMicrodollars == nil || *gotTSOff.accountPrice.SearchPerCallMicrodollars != fee5 || resolvedTSOff.InputMicrodollarsPer1M == nil || *resolvedTSOff.InputMicrodollarsPer1M != in3 {
		t.Errorf("B1 tsoff-ch lost search default or wrong token rate: account=%+v resolved=%+v", gotTSOff.accountPrice, resolvedTSOff)
	}

	// B2: detach OfficialPrice route (d.rateCardID == nil) while setting token-only RateCard must preserve hidden search fee.
	for _, tc := range []struct {
		connID, ch1, ch2 string
		acctCard         *pricing.RateCard
		wantCur          string
		wantFee          int64
		seedOfficial     bool
	}{
		{"conn-detoff-cny", "detoff-cny-1", "detoff-cny-2", &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4}, "CNY", fee4, false},
		{"conn-detoff-usd", "detoff-usd-1", "detoff-usd-2", &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5}, "USD", fee5, true},
	} {
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
			RateCard: tc.acctCard,
			Deployments: []Deployment{
				{ID: tc.ch1, Name: tc.ch1, Protocol: string(chatAPI), PublicModel: tc.ch1, UpstreamModel: "gpt-x", Enabled: false},
				{ID: tc.ch2, Name: tc.ch2, Protocol: string(chatAPI), PublicModel: tc.ch2, UpstreamModel: "m2", Enabled: false},
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		if tc.seedOfficial {
			e.g.channels.mu.Lock()
			conns := make([]Connection, len(e.g.channels.connections))
			for i, c := range e.g.channels.connections {
				conns[i] = c.clone()
				if conns[i].ID == tc.connID {
					conns[i].Deployments[0].OfficialPrice = &pricing.OfficialLink{List: "openai", Model: "gpt-x"}
				}
			}
			e.g.channels.mu.Unlock()
			if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
				t.Fatalf("seed OfficialPrice on %s: %v", tc.ch1, err)
			}
		} else {
			assignOff := map[string]any{
				"routes":   []routeRef{{ID: tc.ch1, Revision: 1}},
				"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
			}
			if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", assignOff); code != http.StatusOK {
				t.Fatalf("assign official %s: %d %s", tc.ch1, code, raw)
			}
		}
		det := findChan(tc.ch1)
		det.Proxy = "system"
		det.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.ch1, "ka", det); code != http.StatusOK {
			t.Fatalf("detach %s: %d %s", tc.ch1, code, raw)
		}
		got := findChan(tc.ch1)
		if got.OfficialPrice != nil || got.RateCard == nil || got.RateCard.InputMicrodollarsPer1M == nil || *got.RateCard.InputMicrodollarsPer1M != in3 {
			t.Errorf("B2 %s detach card mismatch: official=%+v card=%+v", tc.ch1, got.OfficialPrice, got.RateCard)
		}
		if got.accountPrice == nil || got.accountPrice.Currency != tc.wantCur || got.accountPrice.SearchPerCallMicrodollars == nil || *got.accountPrice.SearchPerCallMicrodollars != tc.wantFee || got.accountPrice.HasOwnTokenPrice() {
			t.Errorf("B2 %s lost search-only account default on detach: %+v", tc.ch1, got.accountPrice)
		}
	}
}

func TestSingleRouteOfficialPriceAndMixedSuppliers(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10), priced("gpt-y", 3, 12))
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	in4 := int64(4_000_000)
	out8 := int64(8_000_000)
	fee4 := int64(4_000)
	fee5 := int64(5_000)
	fee9 := int64(9_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	seedOfficial := func(connID string, depIdx int, model string) {
		t.Helper()
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == connID {
				conns[i].Deployments[depIdx].OfficialPrice = &pricing.OfficialLink{List: "openai", Model: model}
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("seed OfficialPrice on %s[%d]: %v", connID, depIdx, err)
		}
	}

	// Finding 1a: single-route token+search default + seeded OfficialPrice (d.rateCardID == nil) switching to gpt-y narrows accountPrice to search-only.
	c1a := Connection{
		ID: "conn-f1a", Name: "F1a", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "f1a-1", Name: "f1a-1", Protocol: string(chatAPI), PublicModel: "f1a-1", UpstreamModel: "gpt-x", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c1a); code != http.StatusCreated {
		t.Fatalf("create conn-f1a: %d %s", code, raw)
	}
	seedOfficial("conn-f1a", 0, "gpt-x")
	body1a := map[string]any{
		"routes":   []routeRef{{ID: "f1a-1", Revision: findChan("f1a-1").Revision}},
		"settings": map[string]any{"upstream_model": "gpt-y", "official_price": map[string]any{"list": "openai", "model": "gpt-y"}},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body1a); code != http.StatusOK {
		t.Fatalf("switch f1a-1 official_price: %d %s", code, raw)
	}
	got1a := findChan("f1a-1")
	if got1a.OfficialPrice == nil || got1a.OfficialPrice.Model != "gpt-y" || got1a.RateCard != nil {
		t.Errorf("Finding 1a route mismatch: official=%+v card=%+v", got1a.OfficialPrice, got1a.RateCard)
	}
	if got1a.accountPrice == nil || got1a.accountPrice.HasOwnTokenPrice() || got1a.accountPrice.Currency != "USD" || got1a.accountPrice.SearchPerCallMicrodollars == nil || *got1a.accountPrice.SearchPerCallMicrodollars != fee5 {
		t.Errorf("Finding 1a accountPrice=%+v, want search-only USD 5000", got1a.accountPrice)
	}

	// Finding 1b: single-route token+search default + distinct token-only route card setting official_price narrows accountPrice to search-only.
	c1b := Connection{
		ID: "conn-f1b", Name: "F1b", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "f1b-1", Name: "f1b-1", Protocol: string(chatAPI), PublicModel: "f1b-1", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c1b); code != http.StatusCreated {
		t.Fatalf("create conn-f1b: %d %s", code, raw)
	}
	body1b := map[string]any{
		"routes":   []routeRef{{ID: "f1b-1", Revision: 1}},
		"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body1b); code != http.StatusOK {
		t.Fatalf("set f1b-1 official_price: %d %s", code, raw)
	}
	got1b := findChan("f1b-1")
	if got1b.OfficialPrice == nil || got1b.OfficialPrice.Model != "gpt-x" || got1b.RateCard != nil {
		t.Errorf("Finding 1b route mismatch: official=%+v card=%+v", got1b.OfficialPrice, got1b.RateCard)
	}
	if got1b.accountPrice == nil || got1b.accountPrice.HasOwnTokenPrice() || got1b.accountPrice.Currency != "USD" || got1b.accountPrice.SearchPerCallMicrodollars == nil || *got1b.accountPrice.SearchPerCallMicrodollars != fee5 {
		t.Errorf("Finding 1b accountPrice=%+v, want search-only USD 5000", got1b.accountPrice)
	}

	// Finding 2: search-only CNY default + route with own USD token+search card setting official_price clears accountPrice instead of flipping onto CNY 4000.
	c2 := Connection{
		ID: "conn-f2", Name: "F2", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
		Deployments: []Deployment{{ID: "f2-1", Name: "f2-1", Protocol: string(chatAPI), PublicModel: "f2-1", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c2); code != http.StatusCreated {
		t.Fatalf("create conn-f2: %d %s", code, raw)
	}
	body2 := map[string]any{
		"routes":   []routeRef{{ID: "f2-1", Revision: 1}},
		"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body2); code != http.StatusOK {
		t.Fatalf("set f2-1 official_price: %d %s", code, raw)
	}
	got2 := findChan("f2-1")
	if got2.OfficialPrice == nil || got2.OfficialPrice.Model != "gpt-x" || got2.RateCard != nil || got2.accountPrice != nil {
		t.Errorf("Finding 2 unexpected flip onto hidden search default: official=%+v card=%+v account=%+v", got2.OfficialPrice, got2.RateCard, got2.accountPrice)
	}

	// Finding 3a & 3b: mixed multi-route PUT /admin/api/suppliers must refuse ambiguous token-only or official_price writes without mutating routes or accountPrice.
	c3 := Connection{
		ID: "conn-f3", Name: "F3", BaseURL: "https://relay.example/v1",
		RateCard: &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
		Deployments: []Deployment{
			{ID: "mix-1", Name: "mix-1", Protocol: string(chatAPI), PublicModel: "mix-m", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}},
			{ID: "mix-2", Name: "mix-2", Protocol: string(responsesAPI), PublicModel: "mix-m", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c3); code != http.StatusCreated {
		t.Fatalf("create conn-f3: %d %s", code, raw)
	}
	body3a := map[string]any{
		"routes": []routeRef{{ID: "mix-1", Revision: 1}, {ID: "mix-2", Revision: 1}},
		"settings": map[string]any{
			"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": in4, "output_microdollars_per_1m": out8},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body3a); code != http.StatusBadRequest {
		t.Errorf("Finding 3a mixed token-only rate_card: got %d %s, want 400", code, raw)
	}
	body3b := map[string]any{
		"routes":   []routeRef{{ID: "mix-1", Revision: 1}, {ID: "mix-2", Revision: 1}},
		"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body3b); code != http.StatusBadRequest {
		t.Errorf("Finding 3b mixed official_price: got %d %s, want 400", code, raw)
	}
	m1, m2 := findChan("mix-1"), findChan("mix-2")
	if m1.Revision != 1 || m2.Revision != 1 || m1.accountPrice == nil || m1.accountPrice.Currency != "CNY" || m1.RateCard == nil || m1.RateCard.SearchPerCallMicrodollars == nil || *m1.RateCard.SearchPerCallMicrodollars != fee9 || m2.RateCard == nil || m2.RateCard.SearchPerCallMicrodollars != nil {
		t.Errorf("Finding 3a/3b mutated state after refusal: mix1=%+v/%+v mix2=%+v", m1.accountPrice, m1.RateCard, m2.RateCard)
	}

	// Finding 3c: same mixed refusal when mix-2 hides default behind OfficialPrice (d.rateCardID == nil).
	c3c := Connection{
		ID: "conn-mix-off", Name: "MixOff", BaseURL: "https://relay.example/v1",
		RateCard: &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: &fee4},
		Deployments: []Deployment{
			{ID: "mixo-1", Name: "mixo-1", Protocol: string(chatAPI), PublicModel: "mixo-m", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}},
			{ID: "mixo-2", Name: "mixo-2", Protocol: string(responsesAPI), PublicModel: "mixo-m", UpstreamModel: "gpt-x", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c3c); code != http.StatusCreated {
		t.Fatalf("create conn-mix-off: %d %s", code, raw)
	}
	seedOfficial("conn-mix-off", 1, "gpt-x")
	body3c := map[string]any{
		"routes": []routeRef{{ID: "mixo-1", Revision: findChan("mixo-1").Revision}, {ID: "mixo-2", Revision: findChan("mixo-2").Revision}},
		"settings": map[string]any{
			"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": in4, "output_microdollars_per_1m": out8},
		},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body3c); code != http.StatusBadRequest {
		t.Errorf("Finding 3c mixed official+stripped token-only rate_card: got %d %s, want 400", code, raw)
	}
	mo1, mo2 := findChan("mixo-1"), findChan("mixo-2")
	if mo1.accountPrice == nil || mo1.accountPrice.Currency != "CNY" || mo1.RateCard == nil || mo1.RateCard.SearchPerCallMicrodollars == nil || *mo1.RateCard.SearchPerCallMicrodollars != fee9 || mo2.OfficialPrice == nil {
		t.Errorf("Finding 3c mutated state after refusal: mixo1=%+v/%+v mixo2.official=%+v", mo1.accountPrice, mo1.RateCard, mo2.OfficialPrice)
	}

	// B-guard 1: detaching a token-priced route under a token-priced shared account while replacing its card with search-only does not resurrect account tokens.
	cb1 := Connection{
		ID: "conn-bg1", Name: "BG1", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2},
		Deployments: []Deployment{
			{ID: "bg1-1", Name: "bg1-1", Protocol: string(chatAPI), PublicModel: "bg1-1", UpstreamModel: "m1", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
			{ID: "bg1-2", Name: "bg1-2", Protocol: string(chatAPI), PublicModel: "bg1-2", UpstreamModel: "m2", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", cb1); code != http.StatusCreated {
		t.Fatalf("create conn-bg1: %d %s", code, raw)
	}
	det1 := findChan("bg1-1")
	det1.Proxy = "system"
	det1.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee9}
	if code, _, raw := e.do("PUT", "/admin/api/channels/bg1-1", "ka", det1); code != http.StatusOK {
		t.Fatalf("detach bg1-1: %d %s", code, raw)
	}
	gotB1 := findChan("bg1-1")
	if gotB1.accountPrice.HasOwnTokenPrice() || gotB1.RateCard == nil || gotB1.RateCard.SearchPerCallMicrodollars == nil || *gotB1.RateCard.SearchPerCallMicrodollars != fee9 {
		t.Errorf("B-guard 1 resurrected account tokens on detach: account=%+v card=%+v", gotB1.accountPrice, gotB1.RateCard)
	}

	// B-guard 2: single-route account with defaultHasTokens && d.rateCardID == nil && d.OfficialPrice != nil writing search-only RateCard clears stale token+search default.
	cb2 := Connection{
		ID: "conn-bg2", Name: "BG2", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "bg2-1", Name: "bg2-1", Protocol: string(chatAPI), PublicModel: "bg2-1", UpstreamModel: "gpt-x", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", cb2); code != http.StatusCreated {
		t.Fatalf("create conn-bg2: %d %s", code, raw)
	}
	seedOfficial("conn-bg2", 0, "gpt-x")
	updB2 := findChan("bg2-1")
	updB2.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee9}
	if code, _, raw := e.do("PUT", "/admin/api/channels/bg2-1", "ka", updB2); code != http.StatusOK {
		t.Fatalf("update bg2-1 search-only: %d %s", code, raw)
	}
	gotB2 := findChan("bg2-1")
	if gotB2.accountPrice != nil || gotB2.OfficialPrice == nil || gotB2.RateCard == nil || gotB2.RateCard.SearchPerCallMicrodollars == nil || *gotB2.RateCard.SearchPerCallMicrodollars != fee9 {
		t.Errorf("B-guard 2 kept stale account default on search-only write: account=%+v official=%+v card=%+v", gotB2.accountPrice, gotB2.OfficialPrice, gotB2.RateCard)
	}

	// B-guard 3: detaching an inherited route (d.rateCardID == nil && d.OfficialPrice == nil) under a token+search shared account while setting a token-only RateCard does not resurrect search fee.
	cb3 := Connection{
		ID: "conn-bg3", Name: "BG3", BaseURL: "https://relay.example/v1", Proxy: "direct",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{
			{ID: "bg3-1", Name: "bg3-1", Protocol: string(chatAPI), PublicModel: "bg3-1", UpstreamModel: "m1", Enabled: false},
			{ID: "bg3-2", Name: "bg3-2", Protocol: string(chatAPI), PublicModel: "bg3-2", UpstreamModel: "m2", Enabled: false},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", cb3); code != http.StatusCreated {
		t.Fatalf("create conn-bg3: %d %s", code, raw)
	}
	det3 := findChan("bg3-1")
	det3.Proxy = "system"
	det3.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
	if code, _, raw := e.do("PUT", "/admin/api/channels/bg3-1", "ka", det3); code != http.StatusOK {
		t.Fatalf("detach bg3-1: %d %s", code, raw)
	}
	gotB3 := findChan("bg3-1")
	if (gotB3.accountPrice != nil && gotB3.accountPrice.SearchPerCallMicrodollars != nil) || (gotB3.RateCard != nil && gotB3.RateCard.SearchPerCallMicrodollars != nil) {
		t.Errorf("B-guard 3 resurrected account search fee on inherited detach: account=%+v card=%+v", gotB3.accountPrice, gotB3.RateCard)
	}
}

func TestEmptyAndWhitespaceRateCardNormalizedParity(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10))
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	fee5 := int64(5_000)
	fee9 := int64(9_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	findConn := func(id string) Connection {
		t.Helper()
		e.g.channels.mu.Lock()
		defer e.g.channels.mu.Unlock()
		for _, c := range e.g.channels.connections {
			if c.ID == id {
				return c.clone()
			}
		}
		t.Fatalf("connection %s not found", id)
		return Connection{}
	}
	assignOfficial := func(chID string) {
		t.Helper()
		body := map[string]any{
			"routes":   []routeRef{{ID: chID, Revision: findChan(chID).Revision}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
			t.Fatalf("assign official %s: %d %s", chID, code, raw)
		}
	}

	// 1a: PUT /admin/api/channels/{id} with {} or whitespace-only currency clears OfficialPrice immediately and persists USD.
	for _, tc := range []struct {
		connID, chID string
		card         *pricing.RateCard
	}{
		{"conn-emp-1a-e", "emp-1a-e", &pricing.RateCard{}},
		{"conn-emp-1a-w", "emp-1a-w", &pricing.RateCard{Currency: "   "}},
	} {
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1",
			Deployments: []Deployment{{ID: tc.chID, Name: tc.chID, Protocol: string(chatAPI), PublicModel: tc.chID, UpstreamModel: "gpt-x", Enabled: false}},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		assignOfficial(tc.chID)
		upd := findChan(tc.chID)
		upd.RateCard = tc.card
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.chID, "ka", upd); code != http.StatusOK {
			t.Fatalf("update %s: %d %s", tc.chID, code, raw)
		}
		got := findChan(tc.chID)
		if got.OfficialPrice != nil || got.RateCard == nil || got.RateCard.Currency != "USD" {
			t.Errorf("1a %s: official=%+v card=%+v, want official=nil and currency=USD", tc.chID, got.OfficialPrice, got.RateCard)
		}
	}

	// 1b: PUT /admin/api/suppliers with {} or whitespace-only currency clears OfficialPrice immediately.
	for _, tc := range []struct {
		connID, chID string
		rawCard      map[string]any
	}{
		{"conn-emp-1b-e", "emp-1b-e", map[string]any{}},
		{"conn-emp-1b-w", "emp-1b-w", map[string]any{"currency": "   "}},
	} {
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1",
			Deployments: []Deployment{{ID: tc.chID, Name: tc.chID, Protocol: string(chatAPI), PublicModel: tc.chID, UpstreamModel: "gpt-x", Enabled: false}},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		assignOfficial(tc.chID)
		body := map[string]any{
			"routes":   []routeRef{{ID: tc.chID, Revision: findChan(tc.chID).Revision}},
			"settings": map[string]any{"rate_card": tc.rawCard},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
			t.Fatalf("supplier update %s: %d %s", tc.chID, code, raw)
		}
		got := findChan(tc.chID)
		if got.OfficialPrice != nil || got.RateCard == nil || got.RateCard.Currency != "USD" {
			t.Errorf("1b %s: official=%+v card=%+v, want official=nil and currency=USD", tc.chID, got.OfficialPrice, got.RateCard)
		}
	}

	// 1c: PUT /admin/api/connections/{id} with {} clears OfficialPrice immediately.
	c1c := Connection{
		ID: "conn-emp-1c", Name: "Emp1c", BaseURL: "https://relay.example/v1",
		Deployments: []Deployment{{ID: "emp-1c", Name: "emp-1c", Protocol: string(chatAPI), PublicModel: "emp-1c", UpstreamModel: "gpt-x", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c1c); code != http.StatusCreated {
		t.Fatalf("create conn-emp-1c: %d %s", code, raw)
	}
	assignOfficial("emp-1c")
	upd1c := findConn("conn-emp-1c")
	upd1c.Deployments[0].RateCard = &pricing.RateCard{}
	if code, _, raw := e.do("PUT", "/admin/api/connections/conn-emp-1c", "ka", upd1c); code != http.StatusOK {
		t.Fatalf("update conn-emp-1c: %d %s", code, raw)
	}
	got1c := findChan("emp-1c")
	if got1c.OfficialPrice != nil || got1c.RateCard == nil || got1c.RateCard.Currency != "USD" {
		t.Errorf("1c emp-1c: official=%+v card=%+v, want official=nil and currency=USD", got1c.OfficialPrice, got1c.RateCard)
	}

	// 2: single-route token+search default is cleared by {} via channels and {"currency":"   "} via suppliers (matching {"currency":"USD"}).
	c2ch := Connection{
		ID: "conn-emp-2-ch", Name: "Emp2ch", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "emp-2-ch", Name: "emp-2-ch", Protocol: string(chatAPI), PublicModel: "emp-2-ch", UpstreamModel: "m", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c2ch); code != http.StatusCreated {
		t.Fatalf("create conn-emp-2-ch: %d %s", code, raw)
	}
	upd2ch := findChan("emp-2-ch")
	upd2ch.RateCard = &pricing.RateCard{}
	if code, _, raw := e.do("PUT", "/admin/api/channels/emp-2-ch", "ka", upd2ch); code != http.StatusOK {
		t.Fatalf("update emp-2-ch: %d %s", code, raw)
	}
	if got := findChan("emp-2-ch"); got.accountPrice != nil {
		t.Errorf("2 channel {}: accountPrice=%+v, want nil", got.accountPrice)
	}

	c2sup := Connection{
		ID: "conn-emp-2-sup", Name: "Emp2sup", BaseURL: "https://relay.example/v1",
		RateCard:    &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{{ID: "emp-2-sup", Name: "emp-2-sup", Protocol: string(chatAPI), PublicModel: "emp-2-sup", UpstreamModel: "m", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c2sup); code != http.StatusCreated {
		t.Fatalf("create conn-emp-2-sup: %d %s", code, raw)
	}
	body2sup := map[string]any{
		"routes":   []routeRef{{ID: "emp-2-sup", Revision: 1}},
		"settings": map[string]any{"rate_card": map[string]any{"currency": "   "}},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body2sup); code != http.StatusOK {
		t.Fatalf("supplier update emp-2-sup: %d %s", code, raw)
	}
	if got := findChan("emp-2-sup"); got.accountPrice != nil {
		t.Errorf("2 supplier whitespace currency: accountPrice=%+v, want nil", got.accountPrice)
	}

	// 3: multi-route supplier with d1 inherited and d2 token+search returns 200 and clears accountPrice on rate_card: {} (matching {"currency":"USD"}).
	c3 := Connection{
		ID: "conn-emp-3", Name: "Emp3", BaseURL: "https://relay.example/v1",
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5},
		Deployments: []Deployment{
			{ID: "emp-3-1", Name: "emp-3-1", Protocol: string(chatAPI), PublicModel: "emp-3-m", UpstreamModel: "m", Enabled: false},
			{ID: "emp-3-2", Name: "emp-3-2", Protocol: string(responsesAPI), PublicModel: "emp-3-m", UpstreamModel: "m", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6, SearchPerCallMicrodollars: &fee9}},
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", c3); code != http.StatusCreated {
		t.Fatalf("create conn-emp-3: %d %s", code, raw)
	}
	body3 := map[string]any{
		"routes":   []routeRef{{ID: "emp-3-1", Revision: 1}, {ID: "emp-3-2", Revision: 1}},
		"settings": map[string]any{"rate_card": map[string]any{}},
	}
	if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body3); code != http.StatusOK {
		t.Errorf("3 mixed supplier rate_card {}: got %d %s, want 200", code, raw)
	} else if got := findChan("emp-3-1"); got.accountPrice != nil {
		t.Errorf("3 mixed supplier rate_card {}: accountPrice=%+v, want nil", got.accountPrice)
	}

	// Finding 2: corrupted negative default search fee under setOfficial must fail closed with an error instead of silently leaving un-narrowed default.
	badDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":-1}`
	badConn := Connection{
		ID: "conn-bad-def", BaseURL: "https://relay.example/v1", rateCardID: &badDefault,
		Deployments: []Deployment{{ID: "bad-d", Protocol: string(chatAPI), PublicModel: "m", UpstreamModel: "m", Enabled: true}},
	}
	if err := clearSingleRouteDefault(&badConn, 1, false, true, nil, []routePriorState{{hidden: true, hasTokens: true, hasSearch: false}}); err == nil {
		t.Errorf("Finding 2: expected error when narrowing corrupted negative default card under setOfficial, got nil (rateCardID=%v)", badConn.rateCardID)
	}
}

func TestNarrowingAndDetachFailClosedOnCorruptedDefaults(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10))
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	in4 := int64(4_000_000)
	out8 := int64(8_000_000)
	fee5 := int64(5_000)
	fee9 := int64(9_000)

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	findConn := func(id string) Connection {
		t.Helper()
		e.g.channels.mu.Lock()
		defer e.g.channels.mu.Unlock()
		for _, c := range e.g.channels.connections {
			if c.ID == id {
				return c.clone()
			}
		}
		t.Fatalf("connection %s not found", id)
		return Connection{}
	}
	assignOfficial := func(chID string) {
		t.Helper()
		body := map[string]any{
			"routes":   []routeRef{{ID: chID, Revision: findChan(chID).Revision}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
			t.Fatalf("assign official %s: %d %s", chID, code, raw)
		}
	}

	// Finding 2a: hadOfficial single-route connection given a token+search account default later via PUT /connections,
	// then updated with token-only rate_card via PUT /channels or PUT /suppliers narrows accountPrice to search-only.
	for _, tc := range []struct {
		connID, chID string
		viaSupplier  bool
	}{
		{"conn-n2a-ch", "n2a-ch", false},
		{"conn-n2a-sup", "n2a-sup", true},
	} {
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1",
			Deployments: []Deployment{{ID: tc.chID, Name: tc.chID, Protocol: string(chatAPI), PublicModel: tc.chID, UpstreamModel: "gpt-x", Enabled: false}},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		assignOfficial(tc.chID)
		updConn := findConn(tc.connID)
		updConn.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5}
		if code, _, raw := e.do("PUT", "/admin/api/connections/"+tc.connID, "ka", updConn); code != http.StatusOK {
			t.Fatalf("add default card on %s: %d %s", tc.connID, code, raw)
		}
		if tc.viaSupplier {
			body := map[string]any{
				"routes": []routeRef{{ID: tc.chID, Revision: findChan(tc.chID).Revision}},
				"settings": map[string]any{
					"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": in4, "output_microdollars_per_1m": out8},
				},
			}
			if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
				t.Fatalf("supplier token update %s: %d %s", tc.chID, code, raw)
			}
		} else {
			upd := findChan(tc.chID)
			upd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in4, OutputMicrodollarsPer1M: &out8}
			if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.chID, "ka", upd); code != http.StatusOK {
				t.Fatalf("channel token update %s: %d %s", tc.chID, code, raw)
			}
		}
		got := findChan(tc.chID)
		if got.OfficialPrice != nil || got.RateCard == nil || got.RateCard.InputMicrodollarsPer1M == nil || *got.RateCard.InputMicrodollarsPer1M != in4 {
			t.Errorf("Finding 2a %s route mismatch: official=%+v card=%+v", tc.chID, got.OfficialPrice, got.RateCard)
		}
		if got.accountPrice == nil || got.accountPrice.HasOwnTokenPrice() || got.accountPrice.SearchPerCallMicrodollars == nil || *got.accountPrice.SearchPerCallMicrodollars != fee5 {
			t.Errorf("Finding 2a %s accountPrice=%+v, want search-only USD 5000", tc.chID, got.accountPrice)
		}
	}

	// Finding 2b: corrupted default search fee under newCard != nil with hadOfficial must fail closed with error.
	badDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":-1}`
	badConn := Connection{
		ID: "conn-n2b", BaseURL: "https://relay.example/v1", rateCardID: &badDefault,
		Deployments: []Deployment{{ID: "n2b-d", Protocol: string(chatAPI), PublicModel: "m", UpstreamModel: "m", Enabled: true}},
	}
	newTok := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in4, OutputMicrodollarsPer1M: &out8}
	if err := clearSingleRouteDefault(&badConn, 1, false, false, newTok, []routePriorState{{hidden: true, hadOfficial: true}}); err == nil {
		t.Errorf("Finding 2b: expected error narrowing corrupted negative default card under newCard != nil, got nil (rateCardID=%v)", badConn.rateCardID)
	}

	// Finding 3: detach with corrupted shared account search fee must fail closed with 400 instead of silently dropping the override.
	for _, tc := range []struct {
		connID, ch1, ch2 string
		official         bool
	}{
		{"conn-det-bad-tok", "det-bad-tok-1", "det-bad-tok-2", false},
		{"conn-det-bad-off", "det-bad-off-1", "det-bad-off-2", true},
	} {
		d1 := Deployment{ID: tc.ch1, Name: tc.ch1, Protocol: string(chatAPI), PublicModel: tc.ch1, UpstreamModel: "gpt-x", Enabled: false}
		if !tc.official {
			d1.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}
		}
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
			Deployments: []Deployment{
				d1,
				{ID: tc.ch2, Name: tc.ch2, Protocol: string(chatAPI), PublicModel: tc.ch2, UpstreamModel: "m2", Enabled: false},
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", tc.connID, code, raw)
		}
		if tc.official {
			assignOfficial(tc.ch1)
		}
		corrupt := badDefault
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == tc.connID {
				conns[i].rateCardID = &corrupt
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("inject corrupted default on %s: %v", tc.connID, err)
		}
		det := findChan(tc.ch1)
		det.Proxy = "system"
		det.RateCard = nil
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.ch1, "ka", det); code != http.StatusBadRequest {
			t.Errorf("Finding 3 %s: detach with corrupted default got %d %s, want 400", tc.ch1, code, raw)
		}
	}

	// Bonus guard: PUT /admin/api/connections/{id} with a search-only RateCard preserves OfficialPrice.
	cConnSearch := Connection{
		ID: "conn-so-put", Name: "SOPut", BaseURL: "https://relay.example/v1",
		Deployments: []Deployment{{ID: "so-put-1", Name: "so-put-1", Protocol: string(chatAPI), PublicModel: "so-put-1", UpstreamModel: "gpt-x", Enabled: false}},
	}
	if code, _, raw := e.do("POST", "/admin/api/connections", "ka", cConnSearch); code != http.StatusCreated {
		t.Fatalf("create conn-so-put: %d %s", code, raw)
	}
	assignOfficial("so-put-1")
	updSO := findConn("conn-so-put")
	updSO.Deployments[0].RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee9}
	if code, _, raw := e.do("PUT", "/admin/api/connections/conn-so-put", "ka", updSO); code != http.StatusOK {
		t.Fatalf("update conn-so-put search-only: %d %s", code, raw)
	}
	gotSO := findChan("so-put-1")
	if gotSO.OfficialPrice == nil || gotSO.RateCard == nil || gotSO.RateCard.SearchPerCallMicrodollars == nil || *gotSO.RateCard.SearchPerCallMicrodollars != fee9 {
		t.Errorf("PUT /admin/api/connections search-only dropped OfficialPrice or search fee: official=%+v card=%+v", gotSO.OfficialPrice, gotSO.RateCard)
	}
}

func TestChannelUpstreamModelChangePreservesPriorOfficialState(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10), priced("gpt-y", 3, 12))
	in4 := int64(4_000_000)
	out8 := int64(8_000_000)
	fee5 := int64(5_000)
	badDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":-1}`

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	assignOfficial := func(chID string) {
		t.Helper()
		body := map[string]any{
			"routes":   []routeRef{{ID: chID, Revision: findChan(chID).Revision}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
			t.Fatalf("assign official %s: %d %s", chID, code, raw)
		}
	}
	seedConnCard := func(connID, rawCard string) {
		t.Helper()
		card := rawCard
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == connID {
				conns[i].rateCardID = &card
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("seed rateCardID on %s: %v", connID, err)
		}
	}

	validDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":5000}`
	for _, tc := range []struct {
		name     string
		connID   string
		ch1, ch2 string
		detach   bool
		corrupt  bool
	}{
		{"1a single valid", "conn-um-1a", "um-1a", "", false, false},
		{"1b single corrupt", "conn-um-1b", "um-1b", "", false, true},
		{"1c detach valid", "conn-um-1c", "um-1c-1", "um-1c-2", true, false},
		{"1d detach corrupt", "conn-um-1d", "um-1d-1", "um-1d-2", true, true},
	} {
		deps := []Deployment{{ID: tc.ch1, Name: tc.ch1, Protocol: string(chatAPI), PublicModel: tc.ch1, UpstreamModel: "gpt-x", Enabled: false}}
		if tc.detach {
			deps = append(deps, Deployment{ID: tc.ch2, Name: tc.ch2, Protocol: string(chatAPI), PublicModel: tc.ch2, UpstreamModel: "m2", Enabled: false})
		}
		conn := Connection{
			ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
			Deployments: deps,
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("%s create: %d %s", tc.name, code, raw)
		}
		assignOfficial(tc.ch1)
		if tc.corrupt {
			seedConnCard(tc.connID, badDefault)
		} else {
			seedConnCard(tc.connID, validDefault)
		}
		upd := findChan(tc.ch1)
		upd.UpstreamModel = "gpt-y"
		upd.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in4, OutputMicrodollarsPer1M: &out8}
		if tc.detach {
			upd.Proxy = "system"
		}
		code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.ch1, "ka", upd)
		if tc.corrupt {
			if code != http.StatusBadRequest {
				t.Errorf("%s: got %d %s, want 400", tc.name, code, raw)
			}
			continue
		}
		if code != http.StatusOK {
			t.Fatalf("%s: got %d %s, want 200", tc.name, code, raw)
		}
		got := findChan(tc.ch1)
		if got.UpstreamModel != "gpt-y" || got.OfficialPrice != nil {
			t.Errorf("%s: upstream=%q official=%+v, want gpt-y and nil", tc.name, got.UpstreamModel, got.OfficialPrice)
		}
		if got.accountPrice == nil || got.accountPrice.HasOwnTokenPrice() || got.accountPrice.SearchPerCallMicrodollars == nil || *got.accountPrice.SearchPerCallMicrodollars != fee5 {
			t.Errorf("%s: accountPrice=%+v, want search-only USD 5000", tc.name, got.accountPrice)
		}
	}
}

func TestChannelUpstreamModelChangeSearchOnlyDoesNotReviveTokens(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10), priced("gpt-y", 3, 12))
	fee7 := int64(7_000)
	fee8 := int64(8_000)
	validDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":5000}`
	badDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":-1}`

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	assignOfficial := func(chID string) {
		t.Helper()
		body := map[string]any{
			"routes":   []routeRef{{ID: chID, Revision: findChan(chID).Revision}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
			t.Fatalf("assign official %s: %d %s", chID, code, raw)
		}
	}
	seedConnCard := func(connID, rawCard string) {
		t.Helper()
		card := rawCard
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == connID {
				conns[i].rateCardID = &card
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("seed rateCardID on %s: %v", connID, err)
		}
	}

	for _, tc := range []struct {
		name       string
		connID     string
		ch1, ch2   string
		detach     bool
		corrupt    bool
		keepSearch bool
	}{
		{"2a single valid", "conn-umso-2a", "umso-2a", "", false, false, false},
		{"2b single corrupt", "conn-umso-2b", "umso-2b", "", false, true, false},
		{"2c detach valid", "conn-umso-2c", "umso-2c-1", "umso-2c-2", true, false, false},
		{"2d detach corrupt", "conn-umso-2d", "umso-2d-1", "umso-2d-2", true, true, false},
		{"2e detach official+search-only keep search", "conn-umso-2e", "umso-2e-1", "umso-2e-2", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps := []Deployment{{ID: tc.ch1, Name: tc.ch1, Protocol: string(chatAPI), PublicModel: tc.ch1, UpstreamModel: "gpt-x", Enabled: false}}
			if tc.detach {
				deps = append(deps, Deployment{ID: tc.ch2, Name: tc.ch2, Protocol: string(chatAPI), PublicModel: tc.ch2, UpstreamModel: "m2", Enabled: false})
			}
			conn := Connection{
				ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
				Deployments: deps,
			}
			if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, raw)
			}
			assignOfficial(tc.ch1)
			if tc.keepSearch {
				seed := findChan(tc.ch1)
				seed.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee7}
				if code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.ch1, "ka", seed); code != http.StatusOK {
					t.Fatalf("seed search-only card: %d %s", code, raw)
				}
			}
			if tc.corrupt {
				seedConnCard(tc.connID, badDefault)
			} else {
				seedConnCard(tc.connID, validDefault)
			}
			upd := findChan(tc.ch1)
			upd.UpstreamModel = "gpt-y"
			if tc.keepSearch {
				upd.RateCard = nil
			} else {
				upd.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee8}
			}
			if tc.detach {
				upd.Proxy = "system"
			}
			code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.ch1, "ka", upd)
			if code != http.StatusOK {
				t.Fatalf("update: got %d %s, want 200", code, raw)
			}
			wantFee := fee8
			if tc.keepSearch {
				wantFee = fee7
			}
			got := findChan(tc.ch1)
			if got.UpstreamModel != "gpt-y" || got.OfficialPrice != nil {
				t.Errorf("upstream=%q official=%+v, want gpt-y and nil", got.UpstreamModel, got.OfficialPrice)
			}
			if got.RateCard == nil || got.RateCard.HasOwnTokenPrice() || got.RateCard.Currency != "USD" || got.RateCard.SearchPerCallMicrodollars == nil || *got.RateCard.SearchPerCallMicrodollars != wantFee {
				t.Errorf("rateCard=%+v, want search-only USD %d", got.RateCard, wantFee)
			}
			if !tc.detach {
				if got.accountPrice != nil {
					t.Errorf("accountPrice=%+v, want nil", got.accountPrice)
				}
			} else {
				if got.accountPrice == nil || got.accountPrice.HasOwnTokenPrice() || got.accountPrice.Currency != "USD" || got.accountPrice.SearchPerCallMicrodollars == nil || *got.accountPrice.SearchPerCallMicrodollars != wantFee {
					t.Errorf("accountPrice=%+v, want search-only USD %d", got.accountPrice, wantFee)
				}
			}
			resolved := e.g.resolvePrice(got.priceQuery(""))
			if resolved.InputMicrodollarsPer1M != nil || resolved.OutputMicrodollarsPer1M != nil || resolved.Source != pricing.SourceUnknown {
				t.Errorf("resolved=%+v, want nil input/output token rates and source=%q", resolved, pricing.SourceUnknown)
			}
		})
	}
}

func TestDroppedOfficialWithSearchOnlyCardClearsOrNarrowsDefault(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10), priced("gpt-y", 3, 12))
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	fee5 := int64(5_000)
	fee7 := int64(7_000)
	validDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":5000}`
	badDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":-1}`

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	seedConnCard := func(connID, rawCard string) {
		t.Helper()
		card := rawCard
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == connID {
				conns[i].rateCardID = &card
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("seed rateCardID on %s: %v", connID, err)
		}
	}
	seedOfficialAndSearch := func(connID string, depIdx int, fee int64) {
		t.Helper()
		b, err := json.Marshal(&pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee})
		if err != nil {
			t.Fatalf("marshal search card: %v", err)
		}
		raw := string(b)
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == connID {
				conns[i].Deployments[depIdx].OfficialPrice = &pricing.OfficialLink{List: "openai", Model: "gpt-x"}
				conns[i].Deployments[depIdx].rateCardID = &raw
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("seed official+search on %s[%d]: %v", connID, depIdx, err)
		}
	}

	// 1a & 1b: single-route channel PUT and supplier PUT (upstream_model / clear_official_price) under valid and corrupt defaults.
	for _, tc := range []struct {
		name     string
		connID   string
		chID     string
		viaSup   bool
		clearOff bool
		corrupt  bool
	}{
		{"1a channel valid", "conn-do-1av", "do-1av", false, false, false},
		{"1a channel corrupt", "conn-do-1ac", "do-1ac", false, false, true},
		{"1b supplier upstream valid", "conn-do-1buv", "do-1buv", true, false, false},
		{"1b supplier upstream corrupt", "conn-do-1buc", "do-1buc", true, false, true},
		{"1b supplier clear valid", "conn-do-1bcv", "do-1bcv", true, true, false},
		{"1b supplier clear corrupt", "conn-do-1bcc", "do-1bcc", true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := Connection{
				ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
				Deployments: []Deployment{{ID: tc.chID, Name: tc.chID, Protocol: string(chatAPI), PublicModel: tc.chID, UpstreamModel: "gpt-x", Enabled: false}},
			}
			if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, raw)
			}
			seedOfficialAndSearch(tc.connID, 0, fee7)
			if tc.corrupt {
				seedConnCard(tc.connID, badDefault)
			} else {
				seedConnCard(tc.connID, validDefault)
			}
			var code int
			var raw string
			if tc.viaSup {
				settings := map[string]any{"upstream_model": "gpt-y"}
				if tc.clearOff {
					settings = map[string]any{"clear_official_price": true}
				}
				body := map[string]any{
					"routes":   []routeRef{{ID: tc.chID, Revision: findChan(tc.chID).Revision}},
					"settings": settings,
				}
				code, _, raw = e.do("PUT", "/admin/api/suppliers", "ka", body)
			} else {
				upd := findChan(tc.chID)
				upd.UpstreamModel = "gpt-y"
				upd.RateCard = nil
				code, _, raw = e.do("PUT", "/admin/api/channels/"+tc.chID, "ka", upd)
			}
			if code != http.StatusOK {
				t.Fatalf("update: got %d %s, want 200", code, raw)
			}
			got := findChan(tc.chID)
			if got.OfficialPrice != nil || got.accountPrice != nil {
				t.Errorf("official=%+v accountPrice=%+v, want both nil", got.OfficialPrice, got.accountPrice)
			}
			if got.RateCard == nil || got.RateCard.HasOwnTokenPrice() || got.RateCard.Currency != "USD" || got.RateCard.SearchPerCallMicrodollars == nil || *got.RateCard.SearchPerCallMicrodollars != fee7 {
				t.Errorf("rateCard=%+v, want search-only USD %d", got.RateCard, fee7)
			}
			resolved := e.g.resolvePrice(got.priceQuery(""))
			if resolved.InputMicrodollarsPer1M != nil || resolved.OutputMicrodollarsPer1M != nil || resolved.Source != pricing.SourceUnknown {
				t.Errorf("resolved=%+v, want nil input/output and source=%q", resolved, pricing.SourceUnknown)
			}
		})
	}

	// 1c: multi-route supplier mixed conflict (d1 official+search-only, d2 inheriting validDefault) must refuse with 400.
	for _, tc := range []struct {
		name     string
		connID   string
		d1, d2   string
		clearOff bool
	}{
		{"1c mixed upstream_model", "conn-do-1cu", "do-1cu-1", "do-1cu-2", false},
		{"1c mixed clear_official_price", "conn-do-1cc", "do-1cc-1", "do-1cc-2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := Connection{
				ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
				Deployments: []Deployment{
					{ID: tc.d1, Name: tc.d1, Protocol: string(chatAPI), PublicModel: tc.connID + "-m", UpstreamModel: "gpt-x", Enabled: false},
					{ID: tc.d2, Name: tc.d2, Protocol: string(responsesAPI), PublicModel: tc.connID + "-m", UpstreamModel: "gpt-x", Enabled: false},
				},
			}
			if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, raw)
			}
			seedOfficialAndSearch(tc.connID, 0, fee7)
			seedConnCard(tc.connID, validDefault)
			before1, before2 := findChan(tc.d1), findChan(tc.d2)
			settings := map[string]any{"upstream_model": "gpt-y"}
			if tc.clearOff {
				settings = map[string]any{"clear_official_price": true}
			}
			body := map[string]any{
				"routes":   []routeRef{{ID: tc.d1, Revision: before1.Revision}, {ID: tc.d2, Revision: before2.Revision}},
				"settings": settings,
			}
			if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusBadRequest {
				t.Errorf("got %d %s, want 400", code, raw)
			}
			after1, after2 := findChan(tc.d1), findChan(tc.d2)
			if after1.Revision != before1.Revision || after2.Revision != before2.Revision || after1.OfficialPrice == nil || after1.accountPrice == nil || !after1.accountPrice.HasOwnTokenPrice() {
				t.Errorf("state mutated after refusal: d1 rev %d->%d official=%+v account=%+v, d2 rev %d->%d", before1.Revision, after1.Revision, after1.OfficialPrice, after1.accountPrice, before2.Revision, after2.Revision)
			}
		})
	}

	// 1d: multi-route supplier where d1 drops official (keeping search-only 7000) and d2 has token-only 3M/6M.
	for _, tc := range []struct {
		name    string
		connID  string
		d1, d2  string
		corrupt bool
	}{
		{"1d sibling needs search only valid", "conn-do-1dv", "do-1dv-1", "do-1dv-2", false},
		{"1d sibling needs search only corrupt", "conn-do-1dc", "do-1dc-1", "do-1dc-2", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := Connection{
				ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
				Deployments: []Deployment{
					{ID: tc.d1, Name: tc.d1, Protocol: string(chatAPI), PublicModel: tc.connID + "-m", UpstreamModel: "gpt-x", Enabled: false},
					{ID: tc.d2, Name: tc.d2, Protocol: string(responsesAPI), PublicModel: tc.connID + "-m", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
				},
			}
			if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, raw)
			}
			seedOfficialAndSearch(tc.connID, 0, fee7)
			if tc.corrupt {
				seedConnCard(tc.connID, badDefault)
			} else {
				seedConnCard(tc.connID, validDefault)
			}
			before1, before2 := findChan(tc.d1), findChan(tc.d2)
			body := map[string]any{
				"routes":   []routeRef{{ID: tc.d1, Revision: before1.Revision}, {ID: tc.d2, Revision: before2.Revision}},
				"settings": map[string]any{"upstream_model": "gpt-y"},
			}
			code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body)
			if tc.corrupt {
				if code != http.StatusBadRequest {
					t.Errorf("got %d %s, want 400", code, raw)
				}
				after1, after2 := findChan(tc.d1), findChan(tc.d2)
				if after1.Revision != before1.Revision || after2.Revision != before2.Revision || after1.OfficialPrice == nil {
					t.Errorf("state mutated after corrupt refusal: d1 rev %d->%d official=%+v, d2 rev %d->%d", before1.Revision, after1.Revision, after1.OfficialPrice, before2.Revision, after2.Revision)
				}
				return
			}
			if code != http.StatusOK {
				t.Fatalf("got %d %s, want 200", code, raw)
			}
			after1, after2 := findChan(tc.d1), findChan(tc.d2)
			if after1.accountPrice == nil || after1.accountPrice.HasOwnTokenPrice() || after1.accountPrice.Currency != "USD" || after1.accountPrice.SearchPerCallMicrodollars == nil || *after1.accountPrice.SearchPerCallMicrodollars != fee5 {
				t.Errorf("accountPrice=%+v, want search-only USD %d", after1.accountPrice, fee5)
			}
			r1 := e.g.resolvePrice(after1.priceQuery(""))
			if r1.InputMicrodollarsPer1M != nil || r1.OutputMicrodollarsPer1M != nil || r1.Source != pricing.SourceUnknown {
				t.Errorf("d1 resolved=%+v, want unknown tokens", r1)
			}
			r2 := e.g.resolvePrice(after2.priceQuery(""))
			if r2.InputMicrodollarsPer1M == nil || *r2.InputMicrodollarsPer1M != in3 || r2.OutputMicrodollarsPer1M == nil || *r2.OutputMicrodollarsPer1M != out6 {
				t.Errorf("d2 resolved=%+v, want 3M/6M", r2)
			}
			if after2.accountPrice == nil || after2.accountPrice.SearchPerCallMicrodollars == nil || *after2.accountPrice.SearchPerCallMicrodollars != fee5 {
				t.Errorf("d2 accountPrice=%+v, want inherited search %d", after2.accountPrice, fee5)
			}
		})
	}
}

func TestCorruptStoredRouteCardDetachParity(t *testing.T) {
	e := limitsFixture(t)
	in4 := int64(4_000_000)
	out8 := int64(8_000_000)
	fee4 := int64(4_000)
	fee5 := int64(5_000)
	validDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":5000}`
	badDefault := `{"currency":"USD","input_microdollars_per_1m":1000000,"output_microdollars_per_1m":2000000,"search_per_call_microdollars":-1}`
	cnySearchDefault := `{"currency":"CNY","search_per_call_microdollars":4000}`

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	seedConnAndCorruptRoute := func(connID, defaultRaw string) {
		t.Helper()
		def := defaultRaw
		corrupt := "corrupt-not-json"
		e.g.channels.mu.Lock()
		conns := make([]Connection, len(e.g.channels.connections))
		for i, c := range e.g.channels.connections {
			conns[i] = c.clone()
			if conns[i].ID == connID {
				conns[i].rateCardID = &def
				conns[i].Deployments[0].rateCardID = &corrupt
			}
		}
		e.g.channels.mu.Unlock()
		if err := e.g.commitRoutingWithAudit(conns, e.g.channels.proxies, nil); err != nil {
			t.Fatalf("seed corrupt route on %s: %v", connID, err)
		}
	}

	for _, tc := range []struct {
		name       string
		connID     string
		ch1, ch2   string
		defaultRaw string
		sendCard   *pricing.RateCard
		wantCode   int
		wantCur    string
		wantFee    int64
		wantTokens bool
	}{
		{"2a token-only valid default", "conn-cor-2a", "cor-2a-1", "cor-2a-2", validDefault, &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in4, OutputMicrodollarsPer1M: &out8}, http.StatusOK, "USD", fee5, false},
		{"2b token-only corrupt default", "conn-cor-2b", "cor-2b-1", "cor-2b-2", badDefault, &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in4, OutputMicrodollarsPer1M: &out8}, http.StatusBadRequest, "", 0, false},
		{"2c nil card valid default", "conn-cor-2c", "cor-2c-1", "cor-2c-2", validDefault, nil, http.StatusOK, "USD", fee5, true},
		{"2d nil card search-only CNY default", "conn-cor-2d", "cor-2d-1", "cor-2d-2", cnySearchDefault, nil, http.StatusOK, "CNY", fee4, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := Connection{
				ID: tc.connID, Name: tc.connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
				Deployments: []Deployment{
					{ID: tc.ch1, Name: tc.ch1, Protocol: string(chatAPI), PublicModel: tc.ch1, UpstreamModel: "m1", Enabled: false},
					{ID: tc.ch2, Name: tc.ch2, Protocol: string(chatAPI), PublicModel: tc.ch2, UpstreamModel: "m2", Enabled: false},
				},
			}
			if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
				t.Fatalf("create: %d %s", code, raw)
			}
			seedConnAndCorruptRoute(tc.connID, tc.defaultRaw)
			det := findChan(tc.ch1)
			det.Proxy = "system"
			det.RateCard = tc.sendCard
			code, _, raw := e.do("PUT", "/admin/api/channels/"+tc.ch1, "ka", det)
			if code != tc.wantCode {
				t.Fatalf("got %d %s, want %d", code, raw, tc.wantCode)
			}
			if tc.wantCode != http.StatusOK {
				return
			}
			got := findChan(tc.ch1)
			if got.accountPrice == nil || got.accountPrice.Currency != tc.wantCur || got.accountPrice.SearchPerCallMicrodollars == nil || *got.accountPrice.SearchPerCallMicrodollars != tc.wantFee || got.accountPrice.HasOwnTokenPrice() != tc.wantTokens {
				t.Errorf("accountPrice=%+v, want cur=%s fee=%d hasTokens=%v", got.accountPrice, tc.wantCur, tc.wantFee, tc.wantTokens)
			}
		})
	}
}

func TestMultiRouteMixedSupplierDroppedOfficialAndInheritedRefusal(t *testing.T) {
	e := limitsFixture(t)
	e.g.Catalog = catalog.New()
	e.g.Catalog.SetModels("openai", priced("gpt-x", 2, 10), priced("gpt-y", 3, 12))
	in1 := int64(1_000_000)
	out2 := int64(2_000_000)
	in3 := int64(3_000_000)
	out6 := int64(6_000_000)
	in4 := int64(4_000_000)
	out8 := int64(8_000_000)
	fee5 := int64(5_000)
	fee7 := int64(7_000)
	fee8 := int64(8_000)
	defaultTS := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in1, OutputMicrodollarsPer1M: &out2, SearchPerCallMicrodollars: &fee5}

	findChan := func(id string) Channel {
		t.Helper()
		for _, r := range e.g.channels.snapshot() {
			if r.ID == id {
				return r
			}
		}
		t.Fatalf("channel %s not found", id)
		return Channel{}
	}
	findConn := func(id string) Connection {
		t.Helper()
		e.g.channels.mu.Lock()
		defer e.g.channels.mu.Unlock()
		for _, c := range e.g.channels.connections {
			if c.ID == id {
				return c.clone()
			}
		}
		t.Fatalf("connection %s not found", id)
		return Connection{}
	}
	setupMixedOfficialAndInherited := func(t *testing.T, connID, d1, d2 string, addSearchOnD1 bool) {
		t.Helper()
		conn := Connection{
			ID: connID, Name: connID, BaseURL: "https://relay.example/v1", Proxy: "direct",
			RateCard: defaultTS,
			Deployments: []Deployment{
				{ID: d1, Name: d1, Protocol: string(chatAPI), PublicModel: connID + "-m", UpstreamModel: "gpt-x", Enabled: false},
				{ID: d2, Name: d2, Protocol: string(responsesAPI), PublicModel: connID + "-m", UpstreamModel: "gpt-y", Enabled: false},
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", connID, code, raw)
		}
		off := map[string]any{
			"routes":   []routeRef{{ID: d1, Revision: findChan(d1).Revision}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", off); code != http.StatusOK {
			t.Fatalf("set official on %s: %d %s", d1, code, raw)
		}
		if addSearchOnD1 {
			upd1 := findChan(d1)
			upd1.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee7}
			if code, _, raw := e.do("PUT", "/admin/api/channels/"+d1, "ka", upd1); code != http.StatusOK {
				t.Fatalf("set search-only on %s: %d %s", d1, code, raw)
			}
		}
		upd2 := findChan(d2)
		upd2.UpstreamModel = "gpt-x"
		upd2.RateCard = nil
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+d2, "ka", upd2); code != http.StatusOK {
			t.Fatalf("align %s to gpt-x: %d %s", d2, code, raw)
		}
	}

	t.Run("1a_dropped_official_upstream_model_plus_search_only_mixed", func(t *testing.T) {
		setupMixedOfficialAndInherited(t, "conn-mm-1a", "mm-1a-1", "mm-1a-2", false)
		b1, b2 := findChan("mm-1a-1"), findChan("mm-1a-2")
		body := map[string]any{
			"routes": []routeRef{{ID: b1.ID, Revision: b1.Revision}, {ID: b2.ID, Revision: b2.Revision}},
			"settings": map[string]any{
				"upstream_model": "gpt-y",
				"rate_card":      map[string]any{"currency": "USD", "search_per_call_microdollars": fee8},
			},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusBadRequest {
			t.Errorf("got %d %s, want 400", code, raw)
		}
		a1, a2 := findChan("mm-1a-1"), findChan("mm-1a-2")
		if a1.Revision != b1.Revision || a2.Revision != b2.Revision || a1.OfficialPrice == nil || a1.accountPrice == nil || !a1.accountPrice.HasOwnTokenPrice() {
			t.Errorf("state mutated: d1 rev %d->%d official=%+v account=%+v, d2 rev %d->%d", b1.Revision, a1.Revision, a1.OfficialPrice, a1.accountPrice, b2.Revision, a2.Revision)
		}
	})

	t.Run("1b_dropped_official_clear_plus_search_only_mixed", func(t *testing.T) {
		setupMixedOfficialAndInherited(t, "conn-mm-1b", "mm-1b-1", "mm-1b-2", true)
		b1, b2 := findChan("mm-1b-1"), findChan("mm-1b-2")
		body := map[string]any{
			"routes": []routeRef{{ID: b1.ID, Revision: b1.Revision}, {ID: b2.ID, Revision: b2.Revision}},
			"settings": map[string]any{
				"clear_official_price": true,
				"rate_card":            map[string]any{"currency": "USD", "search_per_call_microdollars": fee8},
			},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusBadRequest {
			t.Errorf("got %d %s, want 400", code, raw)
		}
		a1, a2 := findChan("mm-1b-1"), findChan("mm-1b-2")
		if a1.Revision != b1.Revision || a2.Revision != b2.Revision || a1.OfficialPrice == nil || a1.accountPrice == nil || !a1.accountPrice.HasOwnTokenPrice() {
			t.Errorf("state mutated: d1 rev %d->%d official=%+v account=%+v, d2 rev %d->%d", b1.Revision, a1.Revision, a1.OfficialPrice, a1.accountPrice, b2.Revision, a2.Revision)
		}
	})

	t.Run("1c_both_official_dropped_plus_search_only_succeeds", func(t *testing.T) {
		conn := Connection{
			ID: "conn-mm-1c", Name: "conn-mm-1c", BaseURL: "https://relay.example/v1", Proxy: "direct",
			RateCard: defaultTS,
			Deployments: []Deployment{
				{ID: "mm-1c-1", Name: "mm-1c-1", Protocol: string(chatAPI), PublicModel: "mm-1c-m", UpstreamModel: "gpt-x", Enabled: false},
				{ID: "mm-1c-2", Name: "mm-1c-2", Protocol: string(responsesAPI), PublicModel: "mm-1c-m", UpstreamModel: "gpt-x", Enabled: false},
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create conn-mm-1c: %d %s", code, raw)
		}
		off := map[string]any{
			"routes":   []routeRef{{ID: "mm-1c-1", Revision: 1}, {ID: "mm-1c-2", Revision: 1}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", off); code != http.StatusOK {
			t.Fatalf("set official: %d %s", code, raw)
		}
		upd2 := findChan("mm-1c-2")
		upd2.RateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: &fee7}
		if code, _, raw := e.do("PUT", "/admin/api/channels/mm-1c-2", "ka", upd2); code != http.StatusOK {
			t.Fatalf("set search-only on mm-1c-2: %d %s", code, raw)
		}
		updConn := findConn("conn-mm-1c")
		updConn.RateCard = defaultTS
		if code, _, raw := e.do("PUT", "/admin/api/connections/conn-mm-1c", "ka", updConn); code != http.StatusOK {
			t.Fatalf("reapply default card: %d %s", code, raw)
		}
		b1, b2 := findChan("mm-1c-1"), findChan("mm-1c-2")
		body := map[string]any{
			"routes": []routeRef{{ID: b1.ID, Revision: b1.Revision}, {ID: b2.ID, Revision: b2.Revision}},
			"settings": map[string]any{
				"upstream_model": "gpt-y",
				"rate_card":      map[string]any{"currency": "USD", "search_per_call_microdollars": fee8},
			},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusOK {
			t.Fatalf("got %d %s, want 200", code, raw)
		}
		for _, id := range []string{"mm-1c-1", "mm-1c-2"} {
			got := findChan(id)
			if got.OfficialPrice != nil || got.accountPrice != nil {
				t.Errorf("%s: official=%+v accountPrice=%+v, want both nil", id, got.OfficialPrice, got.accountPrice)
			}
			if got.RateCard == nil || got.RateCard.HasOwnTokenPrice() || got.RateCard.SearchPerCallMicrodollars == nil || *got.RateCard.SearchPerCallMicrodollars != fee8 {
				t.Errorf("%s: rateCard=%+v, want search-only %d", id, got.RateCard, fee8)
			}
			r := e.g.resolvePrice(got.priceQuery(""))
			if r.InputMicrodollarsPer1M != nil || r.OutputMicrodollarsPer1M != nil || r.Source != pricing.SourceUnknown {
				t.Errorf("%s: resolved=%+v, want source=%q", id, r, pricing.SourceUnknown)
			}
		}
	})

	t.Run("2a_token_only_mixed_hidden_official_and_inherited", func(t *testing.T) {
		setupMixedOfficialAndInherited(t, "conn-mm-2a", "mm-2a-1", "mm-2a-2", false)
		b1, b2 := findChan("mm-2a-1"), findChan("mm-2a-2")
		body := map[string]any{
			"routes": []routeRef{{ID: b1.ID, Revision: b1.Revision}, {ID: b2.ID, Revision: b2.Revision}},
			"settings": map[string]any{
				"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": in4, "output_microdollars_per_1m": out8},
			},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusBadRequest {
			t.Errorf("got %d %s, want 400", code, raw)
		}
		a1, a2 := findChan("mm-2a-1"), findChan("mm-2a-2")
		if a1.Revision != b1.Revision || a2.Revision != b2.Revision || a1.OfficialPrice == nil || a1.accountPrice == nil || !a1.accountPrice.HasOwnTokenPrice() {
			t.Errorf("state mutated: d1 rev %d->%d official=%+v account=%+v, d2 rev %d->%d", b1.Revision, a1.Revision, a1.OfficialPrice, a1.accountPrice, b2.Revision, a2.Revision)
		}
	})

	t.Run("2b_set_official_mixed_hidden_token_only_and_inherited", func(t *testing.T) {
		conn := Connection{
			ID: "conn-mm-2b", Name: "conn-mm-2b", BaseURL: "https://relay.example/v1", Proxy: "direct",
			RateCard: defaultTS,
			Deployments: []Deployment{
				{ID: "mm-2b-1", Name: "mm-2b-1", Protocol: string(chatAPI), PublicModel: "mm-2b-m", UpstreamModel: "gpt-x", Enabled: false, RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in3, OutputMicrodollarsPer1M: &out6}},
				{ID: "mm-2b-2", Name: "mm-2b-2", Protocol: string(responsesAPI), PublicModel: "mm-2b-m", UpstreamModel: "gpt-x", Enabled: false},
			},
		}
		if code, _, raw := e.do("POST", "/admin/api/connections", "ka", conn); code != http.StatusCreated {
			t.Fatalf("create conn-mm-2b: %d %s", code, raw)
		}
		b1, b2 := findChan("mm-2b-1"), findChan("mm-2b-2")
		body := map[string]any{
			"routes":   []routeRef{{ID: b1.ID, Revision: b1.Revision}, {ID: b2.ID, Revision: b2.Revision}},
			"settings": map[string]any{"official_price": map[string]any{"list": "openai", "model": "gpt-x"}},
		}
		if code, _, raw := e.do("PUT", "/admin/api/suppliers", "ka", body); code != http.StatusBadRequest {
			t.Errorf("got %d %s, want 400", code, raw)
		}
		a1, a2 := findChan("mm-2b-1"), findChan("mm-2b-2")
		if a1.Revision != b1.Revision || a2.Revision != b2.Revision || a1.accountPrice == nil || !a1.accountPrice.HasOwnTokenPrice() || a1.OfficialPrice != nil || a2.OfficialPrice != nil {
			t.Errorf("state mutated: d1 rev %d->%d official=%+v account=%+v, d2 rev %d->%d official=%+v", b1.Revision, a1.Revision, a1.OfficialPrice, a1.accountPrice, b2.Revision, a2.Revision, a2.OfficialPrice)
		}
	})
}

func TestHostedSearchAnthropicWireCapInjectionE2E(t *testing.T) {
	e := limitsFixture(t)
	var mu sync.Mutex
	var lastBody map[string]any
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		mu.Lock()
		lastBody = decoded
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_1","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":1}}}`))
	}))
	t.Cleanup(up.Close)

	ch := Channel{
		ID: "anth-search", Name: "Anthropic Search", Protocol: string(messagesAPI),
		BaseURL: up.URL, PublicModel: "anth-search", UpstreamModel: "claude-sonnet-4-6",
		Enabled: true,
		RateCard: &pricing.RateCard{
			Currency:                  "USD",
			InputMicrodollarsPer1M:    new(int64(1_000_000)),
			OutputMicrodollarsPer1M:   new(int64(1_000_000)),
			SearchPerCallMicrodollars: new(int64(10_000)),
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create anth-search: %d %s", code, raw)
	}
	getTool := func() map[string]any {
		mu.Lock()
		defer mu.Unlock()
		tools, _ := lastBody["tools"].([]any)
		if len(tools) != 1 {
			t.Fatalf("upstream tools=%v, want 1", lastBody["tools"])
		}
		tool, _ := tools[0].(map[string]any)
		return tool
	}

	reqOmitted := `{"model":"anth-search","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	reqNull := `{"model":"anth-search","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20260318","name":"web_search","max_uses":null}]}`
	reqExplicit := `{"model":"anth-search","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":3}]}`

	// Unlimited caller: MUST NOT inject max_uses.
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", reqOmitted, http.StatusOK)
	if _, exists := getTool()["max_uses"]; exists {
		t.Fatalf("unlimited call unexpectedly injected max_uses: %+v", getTool())
	}

	// Enable daily spending limit covering pessimistic hold for 8 searches (~145k micros).
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":200000}]}`, http.StatusOK)

	// Limited caller with omitted max_uses -> injects max_uses: 8, settles 1 search (10,015 micros).
	w1 := limitsRequest(t, e, "POST", "/v1/messages", "", "kb", reqOmitted, http.StatusOK)
	e.g.Bus.Wait()
	if got := getTool()["max_uses"]; got != float64(8) {
		t.Fatalf("limited omitted max_uses=%v, want 8", got)
	}
	ev1 := limitsLedgerEvent(t, e, w1)
	if ev1.Microdollars == nil || *ev1.Microdollars != 10_015 || meter.EventRow(ev1).HasUnpricedSearch() {
		t.Fatalf("anth settlement=%v dims=%s, want 10015", ev1.Microdollars, ev1.DimsJSON)
	}

	// Limited caller with explicit null max_uses -> injects max_uses: 8 (excess from call 1 was released so 200000-10015=189985 still fits!).
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", reqNull, http.StatusOK)
	e.g.Bus.Wait()
	if got := getTool()["max_uses"]; got != float64(8) {
		t.Fatalf("limited null max_uses=%v, want 8", got)
	}

	// Limited caller with explicit max_uses: 3 -> preserved verbatim.
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", reqExplicit, http.StatusOK)
	e.g.Bus.Wait()
	if got := getTool()["max_uses"]; got != float64(3) {
		t.Fatalf("limited explicit max_uses=%v, want 3", got)
	}

	// Malformed or out-of-range max_uses -> 400 before egress.
	before := hits.Load()
	for _, bad := range []string{`0`, `-1`, `1.5`, `"3"`, `true`, `21`} {
		badBody := `{"model":"anth-search","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20250305","name":"web_search","max_uses":` + bad + `}]}`
		w := limitsRequest(t, e, "POST", "/v1/messages", "", "kb", badBody, http.StatusBadRequest)
		e.g.Bus.Wait()
		if ev := limitsLedgerEvent(t, e, w); ev.ErrorCode != quota.ErrNoBound.Error() {
			t.Errorf("max_uses=%s error_code=%q, want %q", bad, ev.ErrorCode, quota.ErrNoBound.Error())
		}
	}
	if hits.Load() != before {
		t.Fatalf("malformed/out-of-range max_uses reached upstream: before=%d after=%d", before, hits.Load())
	}

	// quota_exempt model under spend limit -> MUST NOT inject max_uses.
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/anth-search", "alice", "", `{"revision":0,"quota_exempt":true}`, http.StatusOK)
	wEx := limitsRequest(t, e, "POST", "/v1/messages", "", "kb", reqOmitted, http.StatusOK)
	e.g.Bus.Wait()
	if _, exists := getTool()["max_uses"]; exists {
		t.Fatalf("quota_exempt call unexpectedly injected max_uses: %+v", getTool())
	}
	if ev := limitsLedgerEvent(t, e, wEx); !ev.QuotaExempt {
		t.Fatalf("expected quota_exempt ledger event: %+v", ev)
	}

	// Direct unit check: withInjectedSearchCap must not mutate original q.body or q.ir.
	qOrig := &modelRequest{
		g: e.g, api: messagesAPI,
		body: map[string]any{"model": "anth-search", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}},
	}
	qOrig.ensureDefaultIR()
	c := reserveCandidate(e, "USD")
	c.m.Upstream.URL = "https://api.anthropic.com"
	c.m.Upstream.Protocol = string(messagesAPI)
	qInj := qOrig.withInjectedSearchCap(c, hostedSearchBoundPlan{active: true, kind: "web_search_20250305", wireCapField: "max_uses", toolIndex: 0, searchCap: 8, injectCap: 8})
	if origTool := qOrig.body["tools"].([]any)[0].(map[string]any); origTool["max_uses"] != nil {
		t.Fatalf("qOrig.body mutated: %+v", origTool)
	}
	if qOrig.ir != nil && qOrig.ir.Tools[0].Ext.SafeFields["max_uses"] != nil {
		t.Fatalf("qOrig.ir mutated: %+v", qOrig.ir.Tools[0].Ext.SafeFields)
	}
	if injTool := qInj.body["tools"].([]any)[0].(map[string]any); injTool["max_uses"] != int64(8) {
		t.Fatalf("qInj.body missing max_uses=8: %+v", injTool)
	}
}

func TestHostedSearchResponsesWireCapAndDeepSeekZeroFee(t *testing.T) {
	e := limitsFixture(t)
	var mu sync.Mutex
	var lastBody map[string]any
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		mu.Lock()
		lastBody = decoded
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_1","object":"response","status":"completed","model":"gpt-4.1","output":[{"type":"web_search_call","id":"ws_1","status":"completed"},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(up.Close)

	ch := Channel{
		ID: "resp-search", Name: "Responses Search", Protocol: string(responsesAPI),
		BaseURL: up.URL + "/v1", PublicModel: "resp-search", UpstreamModel: "gpt-4.1",
		Enabled: true,
		RateCard: &pricing.RateCard{
			Currency:                  "USD",
			InputMicrodollarsPer1M:    new(int64(1_000_000)),
			OutputMicrodollarsPer1M:   new(int64(1_000_000)),
			SearchPerCallMicrodollars: new(int64(10_000)),
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create resp-search: %d %s", code, raw)
	}
	getMaxToolCalls := func() (any, bool) {
		mu.Lock()
		defer mu.Unlock()
		v, ok := lastBody["max_tool_calls"]
		return v, ok
	}

	reqOmit := `{"model":"resp-search","max_output_tokens":10,"input":"news","tools":[{"type":"web_search"}]}`
	reqNull := `{"model":"resp-search","max_output_tokens":10,"input":"news","max_tool_calls":null,"tools":[{"type":"web_search"}]}`
	reqExplicit := `{"model":"resp-search","max_output_tokens":10,"input":"news","max_tool_calls":2,"tools":[{"type":"web_search"}]}`

	// Unlimited caller: no max_tool_calls injected.
	limitsRequest(t, e, "POST", "/v1/responses", "", "kb", reqOmit, http.StatusOK)
	if v, ok := getMaxToolCalls(); ok {
		t.Fatalf("unlimited responses call injected max_tool_calls=%v", v)
	}

	// Limited caller: injects 8 when omitted or null, preserves 2 when explicit, rejects invalid values.
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":200000}]}`, http.StatusOK)
	limitsRequest(t, e, "POST", "/v1/responses", "", "kb", reqOmit, http.StatusOK)
	if v, ok := getMaxToolCalls(); !ok || v != float64(8) {
		t.Fatalf("limited omitted max_tool_calls=(%v,%t), want (8,true)", v, ok)
	}
	limitsRequest(t, e, "POST", "/v1/responses", "", "kb", reqNull, http.StatusOK)
	if v, ok := getMaxToolCalls(); !ok || v != float64(8) {
		t.Fatalf("limited null max_tool_calls=(%v,%t), want (8,true)", v, ok)
	}
	limitsRequest(t, e, "POST", "/v1/responses", "", "kb", reqExplicit, http.StatusOK)
	if v, ok := getMaxToolCalls(); !ok || v != float64(2) {
		t.Fatalf("limited explicit max_tool_calls=(%v,%t), want (2,true)", v, ok)
	}
	before := hits.Load()
	for _, bad := range []string{`0`, `25`, `1.5`} {
		badBody := `{"model":"resp-search","max_output_tokens":10,"input":"news","max_tool_calls":` + bad + `,"tools":[{"type":"web_search"}]}`
		limitsRequest(t, e, "POST", "/v1/responses", "", "kb", badBody, http.StatusBadRequest)
	}
	if hits.Load() != before {
		t.Fatalf("invalid max_tool_calls reached upstream")
	}

	// DeepSeek Responses direct catalog rule ($0 search fee) still holds context buffer + injects max_tool_calls=8.
	ds := reserveCandidate(e, "USD")
	ds.m.Upstream.URL = "https://api.deepseek.com"
	ds.m.Upstream.Protocol = string(responsesAPI)
	qDS := &modelRequest{g: e.g, api: responsesAPI, body: map[string]any{"model": "sized", "max_output_tokens": 10, "input": "news", "tools": []any{map[string]any{"type": "web_search"}}}}
	d := channelDestination{CatalogModel: &catalog.Model{Context: 100000}}
	rates := e.g.resolveAttemptRates(ds, "")
	gotDS, planDS, errDS := modelAttemptBoundWithPlan(qDS, ds, rates, d)
	if errDS != nil || !planDS.active || planDS.searchCap != 8 || planDS.injectCap != 8 || planDS.unitMicros != 0 {
		t.Fatalf("deepseek bound: got=%d plan=%+v err=%v", gotDS, planDS, errDS)
	}
	wireDS := map[string]any{"model": ds.upstream, "store": false, "max_output_tokens": 10, "input": "news", "tools": []any{map[string]any{"type": "web_search"}}, "max_tool_calls": int64(8)}
	baseInDS, err := quota.InputWithin(wireDS, string(responsesAPI), 0)
	if err != nil {
		t.Fatal(err)
	}
	wantDS, err := rates.bound(ds, baseInDS+8*8192, 10, 1)
	if err != nil {
		t.Fatal(err)
	}
	if gotDS != wantDS {
		t.Fatalf("deepseek hold=%d, want %d (search fee 0 + context buffer)", gotDS, wantDS)
	}
}

func TestHostedSearchNonWireCappedAndStrictZeroOverdraft(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.ExchangeRates = map[string]float64{"CNY": 0.14}
	var mu sync.Mutex
	var lastGemBody map[string]any
	var gemHits atomic.Int64
	gemUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gemHits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		mu.Lock()
		lastGemBody = decoded
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1"]}}],"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5}}`))
	}))
	t.Cleanup(gemUp.Close)
	gemCh := Channel{
		ID: "gem-bound", Name: "Gemini Bound", Protocol: string(geminiAPI),
		BaseURL: gemUp.URL + "/v1beta", PublicModel: "gem-bound", UpstreamModel: "gemini-2.5-flash",
		Enabled: true,
		RateCard: &pricing.RateCard{
			Currency:                  "USD",
			InputMicrodollarsPer1M:    new(int64(1_000_000)),
			OutputMicrodollarsPer1M:   new(int64(1_000_000)),
			SearchPerCallMicrodollars: new(int64(14_000)),
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", gemCh); code != http.StatusCreated {
		t.Fatalf("create gem-bound: %d %s", code, raw)
	}

	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_s","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":1}}}`))
	}))
	t.Cleanup(anthUp.Close)
	anthCh := Channel{
		ID: "anth-strict", Name: "Anthropic Strict", Protocol: string(messagesAPI),
		BaseURL: anthUp.URL, PublicModel: "anth-strict", UpstreamModel: "claude-sonnet-4-6",
		Enabled: true,
		RateCard: &pricing.RateCard{
			Currency:                  "USD",
			InputMicrodollarsPer1M:    new(int64(1_000_000)),
			OutputMicrodollarsPer1M:   new(int64(1_000_000)),
			SearchPerCallMicrodollars: new(int64(10_000)),
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", anthCh); code != http.StatusCreated {
		t.Fatalf("create anth-strict: %d %s", code, raw)
	}

	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":500000}]}`, http.StatusOK)
	gemBody := `{"contents":[{"role":"user","parts":[{"text":"news"}]}],"generationConfig":{"maxOutputTokens":10},"tools":[{"googleSearch":{}}]}`

	// Default strict_zero_overdraft=false: Gemini succeeds, no fabricated wire cap field, settles 1 query (14,015 micros).
	wGem := limitsRequest(t, e, "POST", "/v1beta/models/gem-bound:generateContent", "", "kb", gemBody, http.StatusOK)
	e.g.Bus.Wait()
	mu.Lock()
	_, hasMaxUses := lastGemBody["max_uses"]
	_, hasMaxToolCalls := lastGemBody["max_tool_calls"]
	mu.Unlock()
	if hasMaxUses || hasMaxToolCalls {
		t.Fatalf("gemini request got fabricated wire cap: %+v", lastGemBody)
	}
	evGem := limitsLedgerEvent(t, e, wGem)
	if evGem.Microdollars == nil || *evGem.Microdollars != 14_015 {
		t.Fatalf("gemini settlement=%v, want 14015", evGem.Microdollars)
	}

	// Bailian China enable_search (CNY tokens + CNY search fee) bounded at default_cap=10 under strict_zero_overdraft=false.
	cn := reserveCandidate(e, "CNY")
	cn.m.Upstream.URL = "https://dashscope.aliyuncs.com/compatible-mode/v1"
	cn.m.Upstream.Protocol = string(chatAPI)
	qBailian := &modelRequest{g: e.g, api: chatAPI, body: map[string]any{"model": "sized", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "enable_search": true}}
	d := channelDestination{CatalogModel: &catalog.Model{Context: 100000}}
	gotCN, planCN, errCN := modelAttemptBoundWithPlan(qBailian, cn, e.g.resolveAttemptRates(cn, ""), d)
	if errCN != nil || !planCN.active || planCN.searchCap != 10 || planCN.injectCap != 0 || planCN.currency != "CNY" || planCN.unitMicros != 4000 || gotCN <= 0 {
		t.Fatalf("bailian cn bound: got=%d plan=%+v err=%v", gotCN, planCN, errCN)
	}

	// strict_zero_overdraft=true: non-wire-capped Gemini & Bailian refused 400 before egress, while wire-capped Anthropic STILL succeeds.
	e.g.Cfg.HostedSearch = &config.HostedSearchConfig{StrictZeroOverdraft: true}
	beforeGem := gemHits.Load()
	wGemRef := limitsRequest(t, e, "POST", "/v1beta/models/gem-bound:generateContent", "", "kb", gemBody, http.StatusBadRequest)
	e.g.Bus.Wait()
	if gemHits.Load() != beforeGem {
		t.Fatalf("strict_zero_overdraft Gemini reached upstream")
	}
	if ev := limitsLedgerEvent(t, e, wGemRef); ev.ErrorCode != quota.ErrNoBound.Error() {
		t.Fatalf("strict_zero_overdraft Gemini error=%q", ev.ErrorCode)
	}
	if _, _, err := modelAttemptBoundWithPlan(qBailian, cn, e.g.resolveAttemptRates(cn, ""), d); !errors.Is(err, errProviderTool) {
		t.Fatalf("strict_zero_overdraft Bailian err=%v, want errProviderTool", err)
	}
	anthBody := `{"model":"anth-strict","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", anthBody, http.StatusOK)
}

func TestHostedSearchCurrencyMismatchAndUnsafeRejections(t *testing.T) {
	e := limitsFixture(t)
	d := channelDestination{CatalogModel: &catalog.Model{Context: 100000}}

	// B5: non-zero CNY search override on USD tokens refused; zero CNY override allowed.
	cUSD := reserveCandidate(e, "USD")
	cUSD.m.Upstream.URL = "https://relay.example"
	cUSD.m.Upstream.Protocol = string(messagesAPI)
	qAnth := &modelRequest{g: e.g, api: messagesAPI, body: map[string]any{"model": "sized", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search", "max_uses": 2}}}}
	cMismatch := cUSD
	cMismatch.accountRateCard = cUSD.rateCard
	cMismatch.rateCard = &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: new(int64(5000))}
	if _, _, err := modelAttemptBoundWithPlan(qAnth, cMismatch, e.g.resolveAttemptRates(cMismatch, ""), d); !errors.Is(err, errProviderTool) {
		t.Fatalf("B5 currency mismatch err=%v, want errProviderTool", err)
	}
	cZeroCNY := cUSD
	cZeroCNY.accountRateCard = cUSD.rateCard
	cZeroCNY.rateCard = &pricing.RateCard{Currency: "CNY", SearchPerCallMicrodollars: new(int64(0))}
	if got, plan, err := modelAttemptBoundWithPlan(qAnth, cZeroCNY, e.g.resolveAttemptRates(cZeroCNY, ""), d); err != nil || !plan.active || plan.unitMicros != 0 || got <= 0 {
		t.Fatalf("zero CNY search override on USD tokens: got=%d plan=%+v err=%v", got, plan, err)
	}

	// Mixed/unsafe requests MUST stay refused with errProviderTool.
	cAnth := reserveCandidate(e, "USD")
	cAnth.m.Upstream.URL = "https://api.anthropic.com"
	cAnth.m.Upstream.Protocol = string(messagesAPI)
	cResp := reserveCandidate(e, "USD")
	cResp.m.Upstream.URL = "https://api.openai.com/v1"
	cResp.m.Upstream.Protocol = string(responsesAPI)
	cGem := reserveCandidate(e, "USD")
	cGem.m.Upstream.URL = "https://generativelanguage.googleapis.com/v1beta"
	cGem.m.Upstream.Protocol = string(geminiAPI)

	cases := []struct {
		name string
		api  modelAPI
		c    candidate
		body map[string]any
	}{
		{"anth_mcp_servers", messagesAPI, cAnth, map[string]any{"model": "sized", "max_tokens": 10, "mcp_servers": []any{map[string]any{"name": "s"}}, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search", "max_uses": 1}}}},
		{"anth_code_exec", messagesAPI, cAnth, map[string]any{"model": "sized", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}, map[string]any{"type": "code_execution_20250522", "name": "code_exec"}}}},
		{"anth_dup_search", messagesAPI, cAnth, map[string]any{"model": "sized", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search_20250305", "name": "s1"}, map[string]any{"type": "web_search_20250305", "name": "s2"}}}},
		{"resp_code_interp", responsesAPI, cResp, map[string]any{"model": "sized", "max_output_tokens": 10, "input": "hi", "tools": []any{map[string]any{"type": "web_search"}, map[string]any{"type": "code_interpreter"}}}},
		{"resp_prev_id", responsesAPI, cResp, map[string]any{"model": "sized", "max_output_tokens": 10, "previous_response_id": "resp_0", "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}}},
		{"resp_conversation", responsesAPI, cResp, map[string]any{"model": "sized", "max_output_tokens": 10, "conversation": "conv_0", "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}}},
		{"resp_context_mgmt", responsesAPI, cResp, map[string]any{"model": "sized", "max_output_tokens": 10, "context_management": []any{}, "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}}},
		{"resp_store_true", responsesAPI, cResp, map[string]any{"model": "sized", "max_output_tokens": 10, "store": true, "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}}},
		{"resp_nested_ns", responsesAPI, cResp, map[string]any{"model": "sized", "max_output_tokens": 10, "input": "hi", "tools": []any{map[string]any{"type": "namespace", "name": "ns", "tools": []any{map[string]any{"type": "web_search"}}}}}},
		{"gem_code_exec", geminiAPI, cGem, map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}, map[string]any{"codeExecution": map[string]any{}}}}},
		{"gem_url_context", geminiAPI, cGem, map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}, map[string]any{"urlContext": map[string]any{}}}}},
		{"gem_cached_content", geminiAPI, cGem, map[string]any{"cachedContent": "cachedContents/1", "contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}},
		{"gem_bool_googleSearch", geminiAPI, cGem, map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}}, "tools": []any{map[string]any{"googleSearch": true}}}},
		{"cross_proto_anth_on_chat", chatAPI, cAnth, map[string]any{"model": "sized", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "hi"}}, "tools": []any{map[string]any{"type": "web_search_20250305", "name": "web_search"}}}},
	}
	cAutoOverride := cResp
	cAutoOverride.upstream = "gpt-5-search-api"
	cAutoOverride.accountRateCard = cResp.rateCard
	cAutoOverride.rateCard = &pricing.RateCard{Currency: "USD", SearchPerCallMicrodollars: new(int64(10_000))}
	cases = append(cases, struct {
		name string
		api  modelAPI
		c    candidate
		body map[string]any
	}{"auto_model_with_override_and_explicit_tool", responsesAPI, cAutoOverride, map[string]any{"model": "sized", "max_output_tokens": 10, "input": "hi", "tools": []any{map[string]any{"type": "web_search"}}}})
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			q := &modelRequest{g: e.g, api: tc.api, body: tc.body}
			if _, _, err := modelAttemptBoundWithPlan(q, tc.c, e.g.resolveAttemptRates(tc.c, ""), d); !errors.Is(err, errProviderTool) {
				t.Fatalf("%s: err=%v, want errProviderTool", tc.name, err)
			}
		})
	}
}

func TestHostedSearchBudgetExhaustionAndCopiesMultiplier(t *testing.T) {
	e := limitsFixture(t)
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_b","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":1}}}`))
	}))
	t.Cleanup(up.Close)

	ch := Channel{
		ID: "anth-budget", Name: "Anthropic Budget", Protocol: string(messagesAPI),
		BaseURL: up.URL, PublicModel: "anth-budget", UpstreamModel: "claude-sonnet-4-6",
		Enabled: true,
		RateCard: &pricing.RateCard{
			Currency:                  "USD",
			InputMicrodollarsPer1M:    new(int64(1_000_000)),
			OutputMicrodollarsPer1M:   new(int64(1_000_000)),
			SearchPerCallMicrodollars: new(int64(10_000)),
		},
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create anth-budget: %d %s", code, raw)
	}
	// Limit covers base tokens (~200 micros) but NOT 8*8192 buffer + 8*10000 search fee (~145k micros).
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":50000}]}`, http.StatusOK)
	req := `{"model":"anth-budget","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", req, http.StatusPaymentRequired)
	e.g.Bus.Wait()
	if hits.Load() != 0 {
		t.Fatalf("budget-exhausted hosted search reached upstream: hits=%d", hits.Load())
	}

	// Raise limit to cover one pessimistic hold (150k), run two requests sequentially:
	// first settles to 10,015 and releases excess hold so the second also fits!
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":170000}]}`, http.StatusOK)
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", req, http.StatusOK)
	e.g.Bus.Wait()
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", req, http.StatusOK)
	e.g.Bus.Wait()
	if hits.Load() != 2 {
		t.Fatalf("expected 2 requests after releasing excess hold, got %d", hits.Load())
	}

	// copies > 1 multiplies both search count and token hold.
	gem := reserveCandidate(e, "USD")
	gem.m.Upstream.URL = "https://generativelanguage.googleapis.com/v1beta"
	gem.m.Upstream.Protocol = string(geminiAPI)
	d := channelDestination{CatalogModel: &catalog.Model{Context: 100000}}
	rates := e.g.resolveAttemptRates(gem, "")
	q1 := &modelRequest{g: e.g, api: geminiAPI, body: map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"maxOutputTokens": 10}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}}
	q2 := &modelRequest{g: e.g, api: geminiAPI, body: map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}}, "generationConfig": map[string]any{"maxOutputTokens": 10, "candidateCount": 2}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}}
	b1, _, err1 := modelAttemptBoundWithPlan(q1, gem, rates, d)
	b2, _, err2 := modelAttemptBoundWithPlan(q2, gem, rates, d)
	if err1 != nil || err2 != nil || b2 < b1*2 {
		t.Fatalf("gemini copies=2 did not double hold: b1=%d (err=%v) b2=%d (err=%v)", b1, err1, b2, err2)
	}
}

func TestHostedSearchGuardrailRedactionAndNoFailover(t *testing.T) {
	e := limitsFixture(t)
	secret := "sk-proj-1234567890abcdefghijklmnop"

	var mu sync.Mutex
	var lastAnthRaw, lastRespRaw string
	anthUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastAnthRaw = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg_g","type":"message","role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"output_tokens":5,"server_tool_use":{"web_search_requests":1}}}`))
	}))
	t.Cleanup(anthUp.Close)
	respUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		mu.Lock()
		lastRespRaw = string(raw)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"resp_g","object":"response","status":"completed","model":"gpt-4.1","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}],"usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}`))
	}))
	t.Cleanup(respUp.Close)

	for _, ch := range []Channel{
		{
			ID: "anth-guard", Name: "Anth Guard", Protocol: string(messagesAPI),
			BaseURL: anthUp.URL, PublicModel: "anth-guard", UpstreamModel: "claude-sonnet-4-6", Enabled: true,
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(1_000_000)), SearchPerCallMicrodollars: new(int64(10_000))},
		},
		{
			ID: "resp-guard", Name: "Resp Guard", Protocol: string(responsesAPI),
			BaseURL: respUp.URL + "/v1", PublicModel: "resp-guard", UpstreamModel: "gpt-4.1", Enabled: true,
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(1_000_000)), SearchPerCallMicrodollars: new(int64(10_000))},
		},
	} {
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", ch.ID, code, raw)
		}
	}

	limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", `{"action":"redact_restore","enable_secrets":true,"exempt_private_channel":false,"revision":0}`, http.StatusOK)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":500000}]}`, http.StatusOK)

	anthReq := `{"model":"anth-guard","max_tokens":10,"messages":[{"role":"user","content":"search for ` + secret + `"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	wAnth := limitsRequest(t, e, "POST", "/v1/messages", "", "kb", anthReq, http.StatusOK)
	respReq := `{"model":"resp-guard","max_output_tokens":10,"input":"search for ` + secret + `","tools":[{"type":"web_search"}]}`
	wResp := limitsRequest(t, e, "POST", "/v1/responses", "", "kb", respReq, http.StatusOK)

	mu.Lock()
	anthBody, respBody := lastAnthRaw, lastRespRaw
	mu.Unlock()
	if wAnth.Header().Get(GuardrailActionHeader) != "redact_restore" || strings.Contains(anthBody, secret) || !strings.Contains(anthBody, `"max_uses":8`) {
		t.Fatalf("anthropic guardrail+cap failed: hdr=%q body=%s", wAnth.Header().Get(GuardrailActionHeader), anthBody)
	}
	if wResp.Header().Get(GuardrailActionHeader) != "redact_restore" || strings.Contains(respBody, secret) || !strings.Contains(respBody, `"max_tool_calls":8`) {
		t.Fatalf("responses guardrail+cap failed: hdr=%q body=%s", wResp.Header().Get(GuardrailActionHeader), respBody)
	}

	// INV-02: bounded hosted search NEVER replays to backup candidate after 429/500.
	ch1, first := addPoolDeployment(t, e, "hs-p1", messagesAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) })
	ch2, second := addPoolDeployment(t, e, "hs-p2", messagesAPI, 10, poolReply(messagesAPI))
	for _, ch := range []Channel{ch1, ch2} {
		ch.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(1_000_000)), SearchPerCallMicrodollars: new(int64(10_000))}
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+ch.ID, "ka", ch); code != http.StatusOK {
			t.Fatalf("price %s: %d %s", ch.ID, code, raw)
		}
	}
	poolReq := `{"model":"managed/pool","max_tokens":10,"messages":[{"role":"user","content":"news"}],"tools":[{"type":"web_search_20250305","name":"web_search"}]}`
	limitsRequest(t, e, "POST", "/v1/messages", "", "kb", poolReq, http.StatusTooManyRequests)
	if first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("bounded hosted search replayed across pool: first=%d second=%d", first.Load(), second.Load())
	}
}
