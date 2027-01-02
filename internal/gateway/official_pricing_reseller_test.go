package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

// The administrator adds the reseller with Save and test, then sets the terms
// once on the saved account. The same group limit covers both callers.
func TestOfficialPricingResellerMemberAccess(t *testing.T) {
	catalogTestSealKey(t)
	site, _, _ := newVaultTestEnv(t, t.TempDir(), true)
	e := priceEnv{site}
	e.limitEng()
	job, jobKey := serviceAccountIn(t, site, "Build", "eng")

	var names []string
	var models []catalog.Model
	for i := range 10 {
		name := fmt.Sprintf("gpt-batch-%d", i)
		names = append(names, name)
		models = append(models, priced(name, float64(2*(i+1)), 4))
	}
	e.g.Catalog.SetModels("openai", models...)
	const unmatched = "private-chat"
	all := append(slices.Clone(names), unmatched)

	// Publish probes the models in parallel. Count each name at the reseller
	// to catch a duplicated probe, a misrouted call or a refusal that got out.
	var mu sync.Mutex
	hits := make(map[string]int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Model string }
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("expected a chat request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		hits[body.Model]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	checkHits := func(calls int) {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		if len(hits) != len(all) || hits[unmatched] != 1 {
			t.Fatalf("expected only a probe for %s, got %v", unmatched, hits)
		}
		for _, name := range names {
			if hits[name] != calls+1 {
				t.Fatalf("%s: got %d requests, want one probe and %d calls", name, hits[name], calls)
			}
		}
	}

	const accounts = "/admin/api/connections"
	create := fmt.Sprintf(`{"id":"a","name":"Reseller","provider":"custom-relay","base_url":%q,"api_key":"fixture","proxy":"direct","default_groups":["eng"],"deployments":[]}`, srv.URL+"/v1")
	limitsRequest(t, site, "POST", accounts, "alice", "", create, 201)
	batch := e.publishBody("a", all, map[string]any{"probe": true, "groups": "inherit"})
	w := limitsRequest(t, site, "POST", accounts+"/a/publish", "alice", "", mustJSON(batch), 200)
	var saved struct{ Connection Connection }
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}
	checkHits(0)

	list := func(key string, want []string) {
		t.Helper()
		var out struct{ Data []struct{ ID string } }
		if err := json.Unmarshal(e.get("/v1/models", "", key).Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, m := range out.Data {
			got = append(got, m.ID)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("listed %v, want %v", got, want)
		}
	}
	refused := func(user, key, name string) {
		t.Helper()
		w := limitsResponse(site, "POST", "/v1/chat/completions", "", key, currencyChat(name))
		readActionable(t, w, 503, "unpriced_model")
		site.g.Bus.Wait()
		ev := limitsLedgerEvent(t, site, w)
		row, charge := eventCharge(ev)
		amount, _, known, _ := billingExportAmount(ev)
		if ev.UserID != user || ev.RequestedModel != name || ev.Status != "denied" || len(row.Attempts) != 0 ||
			charge != chargeNotBilled || !known || amount != 0 || (ev.Microdollars != nil && *ev.Microdollars != 0) {
			t.Fatalf("%s: expected an unbilled local refusal for %s on %s, got %+v", ev.RequestID, user, name, ev)
		}
	}
	list("kb", nil)
	refused("bob", "kb", names[0])

	saved.Connection.CostFactorBPS = new(int64(5000))
	saved.Connection.OfficialPricing = &pricing.OfficialTerms{Currency: "USD", RateMicros: 1_000_000}
	terms := mustJSON(map[string]any{"cost_factor_bps": saved.Connection.CostFactorBPS, "official_pricing": saved.Connection.OfficialPricing})
	preview := e.preview(terms, 200)
	var matched, unknown []string
	for _, m := range preview.Models {
		if !m.Enabled || m.Before != nil || m.Model != m.UpstreamModel {
			t.Fatalf("expected an enabled, unpriced model before saving: %s", m.Model)
		}
		switch {
		case m.Result == pricingUnmatched && m.Price == nil:
			unknown = append(unknown, m.Model)
		case m.Result == pricingOfficial && m.Price != nil:
			matched = append(matched, m.Model)
		default:
			t.Fatalf("inconsistent price preview for %s: %s", m.Model, m.Result)
		}
	}
	slices.Sort(matched)
	if !slices.Equal(matched, names) || !slices.Equal(unknown, []string{unmatched}) {
		t.Fatalf("preview matched %v and left %v unpriced", matched, unknown)
	}
	refused("bob", "kb", names[0])
	checkHits(0)
	limitsRequest(t, site, "PUT", accounts+"/a", "alice", "", mustJSON(saved.Connection), 200)

	for n, caller := range []struct{ user, key string }{{"bob", "kb"}, {job, jobKey}} {
		list(caller.key, names)
		refused(caller.user, caller.key, unmatched)
		for i, name := range names {
			w := limitsRequest(t, site, "POST", "/v1/chat/completions", "", caller.key, currencyChat(name), 200)
			row := limitsLedgerEvent(t, site, w)
			// Eight input tokens and one output token, at half the maker's price.
			want := int64(8*(i+1) + 2)
			if row.UserID != caller.user || row.RequestedModel != name || row.UpstreamModel != name || row.Status != "ok" ||
				row.PriceSource != "official:openai" || row.CostPending || row.Currency != "USD" || row.Microdollars == nil || *row.Microdollars != want {
				t.Fatalf("%s: expected %s to pay %d microdollars for %s, got %s %s %s %s %d",
					row.RequestID, caller.user, want, name, row.UserID, row.UpstreamModel, row.PriceSource, row.Currency, row.NativeCostMicros)
			}
		}
		checkHits(n + 1)
	}
}
