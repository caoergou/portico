package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/provider"
)

// The public name, the host's deployment and the maker's model are distinct.
// Only the maker has a catalog entry. The host supplies its own prices.
func TestHostedDeploymentUsesBaseCapabilitiesAndAccountPrices(t *testing.T) {
	const chat = `{"model":"pool","max_tokens":100,"temperature":0.7,"top_p":0.9,
		"messages":[{"role":"user","content":"Check the weather"}],
		"tools":[{"type":"function","function":{"name":"weather","parameters":{"type":"object","properties":{"city":{"type":"string"}}}}}]}`
	var want map[string]any
	if err := json.Unmarshal([]byte(chat), &want); err != nil {
		t.Fatal(err)
	}
	var hits atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.Method != "POST" || r.URL.Path != "/v1/chat/completions" || body["model"] != "ep-hosted" {
			t.Errorf("host got %s %s for model %v", r.Method, r.URL.Path, body["model"])
		}
		if hits.Add(1) > 1 { // The first call is the publish probe.
			for _, key := range []string{"messages", "tools"} {
				if !reflect.DeepEqual(body[key], want[key]) {
					t.Errorf("host received changed %s", key)
				}
			}
			for _, key := range []string{"temperature", "top_p"} {
				if _, ok := body[key]; ok {
					t.Errorf("host received disabled parameter %s", key)
				}
			}
		}
		cachedReply(w, r)
	}))
	defer host.Close()

	catalogTestSealKey(t)
	base, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	e := priceEnv{base}
	maker := priced("maker-strict", 91, 99)
	maker.Cache = new(9.0)
	maker.Context, maker.MaxOutput = 131072, 32768
	maker.Reasoning, maker.ToolCall = new(true), new(true)
	maker.WireConstraints = &catalog.WireConstraints{DisabledParams: []string{"temperature", "top_p"}}
	maker.OffPeak = &catalog.OffPeakSchedule{InputBps: 1000, OutputBps: 1000,
		Peak: []catalog.PeakHours{{Days: []string{"mon"}, StartMinuteUTC: 0, EndMinuteUTC: 60}}}
	e.g.Catalog.SetModels("maker", maker)
	noon := time.Now().UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	e.g.SetRouterClock(func() time.Time { return noon }) // Always off-peak for the maker.

	createSyncTestConnection(t, base, admin, "a", host.URL+"/v1", "test-hosted", nil, nil)
	limitsRequest(t, base, "POST", "/admin/api/connections/a/publish", "alice", "", `{
		"revision":1,"probe":true,"groups":["eng"],"models":[{"upstream_model":"ep-hosted",
		"public_model":"pool","base_model":"maker-strict","protocols":["openai-chat"]}]}`, 200)
	if hits.Load() != 1 {
		t.Fatalf("expected one publish probe, got %d", hits.Load())
	}

	check := func(source, currency string, input, output, cached float64, cost int64) {
		t.Helper()
		if err := e.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		if deps := e.conn().Deployments; len(deps) != 1 || deps[0].BaseModel != maker.ID {
			t.Fatal("lost the selected base model on reload")
		}
		s := e.directory().Models["pool"]
		if s.Context != 131072 || s.MaxOutput != 32768 || s.Reasoning == nil || !*s.Reasoning || s.ToolCall == nil || !*s.ToolCall {
			t.Fatalf("missing base capabilities: %+v", s)
		}
		p := s.Price
		if s.OffPeak != nil || p == nil || p.Source != source || p.Currency != currency ||
			p.Input == nil || *p.Input != input || p.Output == nil || *p.Output != output || p.CacheRead == nil || *p.CacheRead != cached {
			t.Fatalf("expected host price from %s in %s, got %+v with schedule %+v", source, currency, p, s.OffPeak)
		}
		before := hits.Load()
		row := limitsLedgerEvent(t, base, limitsRequest(t, base, "POST", "/v1/chat/completions", "", "kb", chat, 200))
		if hits.Load() != before+1 || row.UserID != "bob" || row.Status != "ok" ||
			row.RequestedModel != "pool" || row.UpstreamModel != "ep-hosted" || row.PriceSource != source ||
			row.InputTokens == nil || *row.InputTokens != 1000 || row.CacheReadTokens == nil || *row.CacheReadTokens != 4000 ||
			row.OutputTokens == nil || *row.OutputTokens != 100 {
			t.Fatalf("unexpected dispatch or usage for %s: %+v", source, row)
		}
		checkSettled(t, row, currency, cost, currency, cost, 10000)
	}
	e.readList(map[string]provider.ModelCard{"ep-hosted": {Price: quoteUSD(2_000_000, 10_000_000, 500_000), PriceStated: true}})
	check("provider", "USD", 2, 10, 0.5, 2_000+1_000+2_000)
	e.save(`{"rate_card":{"currency":"CNY","input_microdollars_per_1m":6000000,"output_microdollars_per_1m":24000000,"cache_read_microdollars_per_1m":1000000}}`, 200)
	check("rate_card", "CNY", 6, 24, 1, 6_000+2_400+4_000)

	// An incomplete override must not borrow prices from either list.
	e.save(`{"rate_card":{"currency":"USD","input_microdollars_per_1m":3000000}}`, 200)
	e.limitEng()
	if s := e.directory().Models["pool"]; s.Price != nil || !s.Unpriced || s.UnpricedEffect != unpricedRefused {
		t.Fatalf("expected an unpriced deployment: %+v", s)
	}
	before := hits.Load()
	readActionable(t, limitsResponse(base, "POST", "/v1/chat/completions", "", "kb", chat), 503, "unpriced_model")
	if hits.Load() != before {
		t.Fatal("the refused request reached the host")
	}
}
