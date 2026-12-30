package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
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
	for _, maxUses := range []any{2, nil, -1, 0, 1.5} {
		tool := map[string]any{"type": "web_search_20250305", "name": "web_search", "max_uses": maxUses}
		q := &modelRequest{g: e.g, api: messagesAPI, body: map[string]any{"model": "sized", "max_tokens": 10, "messages": []any{map[string]any{"role": "user", "content": "test"}}, "tools": []any{tool}}}
		got, err := modelAttemptBound(q, c, rates, d)
		if !errors.Is(err, errProviderTool) || !errors.Is(err, quota.ErrNoBound) || got != 0 {
			t.Errorf("max_uses %v: %d %v", maxUses, got, err)
		}
	}
	q := modelRequest{api: messagesAPI, body: map[string]any{"tools": []any{map[string]any{"type": "web_search_20260318", "name": "web_search"}}}}
	if q.searchTerms(c).priced {
		t.Error("unknown tool version priced")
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
