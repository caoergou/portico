package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestCatalogModelIntelligenceWhatsNewSuccessorAndRelayJoin(t *testing.T) {
	c := modelCardsCatalog(t)

	// 1. Latest dated snapshot prioritized + deterministic WhatsNew diff on alibaba-cn
	flash1214, ok := c.LookupCard("alibaba-cn", "deepseek-v4.1-flash-1214")
	if !ok {
		t.Fatal("expected alibaba-cn/deepseek-v4.1-flash-1214 in embedded catalog")
	}
	if !flash1214.IsLatestSnapshot || flash1214.ComparedTo != "deepseek-v4.1-flash" ||
		!slices.Equal(flash1214.WhatsNew, []string{"Max output 64K → 128K"}) ||
		!slices.Equal(flash1214.WhatsNewZH, []string{"最大输出 64K → 128K"}) {
		t.Fatalf("expected latest snapshot + deterministic WhatsNew diff, got: %+v", flash1214)
	}
	if flash1214.Description == "" || flash1214.DescriptionZH == "" {
		t.Fatalf("expected bilingual description on card, got: %+v", flash1214)
	}
	// Exact official CNY list price (¥2.00 / ¥8.00 per 1M) without USD FX float drift
	cny, hasCNY := flash1214.Prices["CNY"]
	if !hasCNY || cny.InputMicrosPer1M == nil || *cny.InputMicrosPer1M != 2_000_000 || cny.OutputMicrosPer1M == nil || *cny.OutputMicrosPer1M != 8_000_000 {
		t.Fatalf("expected exact CNY 2.00/8.00 price on alibaba-cn card, got: %+v", flash1214.Prices)
	}

	// 2. Deprecated model automatically points to latest active family successor
	opus45, ok := c.LookupCard("anthropic", "claude-opus-4-5")
	if !ok || !opus45.Retired || opus45.SuccessorModel != "claude-opus-4-6" {
		t.Fatalf("expected retired claude-opus-4-5 to resolve active family successor, got: %+v", opus45)
	}

	// 3. Off-peak UTC schedule & wire constraints
	dsPro, ok := c.LookupCard("deepseek", "deepseek-v4-pro")
	if !ok || dsPro.OffPeak == nil {
		t.Fatal("expected a DeepSeek off-peak schedule")
	}
	if dsPro.WireConstraints == nil || !dsPro.WireConstraints.DisableSamplingWhenReasoning {
		t.Fatalf("expected hybrid reasoning wire constraints on deepseek-v4-pro, got: %+v", dsPro.WireConstraints)
	}

	// 4. Mangled 3rd-party relay ID canonical lookup preserves card intelligence without inventing prices
	relayCard, ok := c.LookupCardCanonical("custom-relay", "[特价] Pro/claude-sonnet-5-5:thinking")
	if !ok || !relayCard.Reasoning || !relayCard.ToolCall || relayCard.ContextWindow < 200000 || relayCard.DescriptionZH == "" {
		t.Fatalf("expected mangled relay ID to inherit canonical specs, got: %+v (ok=%v)", relayCard, ok)
	}
	if relayCard.PriceSource != PriceSourceUnknown || relayCard.InputMicrodollarsPer1M != nil {
		t.Fatalf("cross-provider relay lookup must not claim official list price without sniffing/override: %+v", relayCard)
	}

	// 5. Decision model type & protocol classification
	if InferModelType("decision-rubric-v1", nil) != ModelTypeDecision || InferProtocolHint("openai", "decision-rubric-v1", "") != ProtocolDecision {
		t.Fatal("expected decision model type and tollarch-decision protocol hint")
	}

	// 6. Proxy-injected HTTP client provider works cleanly without internal imports
	var customClientUsed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Via-Proxy-Test") == "1" {
			customClientUsed = true
		}
		_, _ = w.Write([]byte(`{"openai":{"name":"OpenAI","api":"https://api.openai.com/v1","models":{"o3":{"name":"o3","reasoning":true,"cost":{"input":2,"output":8},"limit":{"context":200000,"output":100000}}}}}`))
	}))
	defer srv.Close()

	rt := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		clone := req.Clone(req.Context())
		clone.Header.Set("X-Via-Proxy-Test", "1")
		return http.DefaultTransport.RoundTrip(clone)
	})
	customCat := New()
	customCat.SetHTTPClientProvider(func() *http.Client {
		return &http.Client{Transport: rt}
	})
	if err := customCat.Sync(context.Background(), srv.URL+"/api.json"); err != nil {
		t.Fatalf("Sync via custom client failed: %v", err)
	}
	if !customClientUsed {
		t.Fatal("expected SetHTTPClientProvider transport to be used during catalog Sync")
	}
	o3Card, ok := customCat.LookupCard("openai", "o3")
	if !ok || o3Card.WireConstraints == nil || !strings.Contains(strings.Join(o3Card.WireConstraints.DisabledParams, ","), "temperature") {
		t.Fatalf("expected strict reasoning DisabledParams on o3 after sync, got: %+v", o3Card)
	}
}

func TestCatalogOCPDeclarativeOverlaysAndZeroHardcodedModelLiterals(t *testing.T) {
	// 1. Guard: Go code in enrichment.go and cards.go must remain closed to modification
	// when new model families or regional price sheets are added.
	for _, file := range []string{"enrichment.go", "cards.go"} {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		text := string(raw)
		for _, forbidden := range []string{`"gpt-5"`, `"claude-opus"`, `"deepseek-v4"`, `"alibaba-cn/deepseek"`} {
			if strings.Contains(text, forbidden) {
				t.Errorf("%s contains hardcoded model literal %s; keep model family rules in catalog_overlays.json", file, forbidden)
			}
		}
	}

	// 2. Upstream Catalog JSON native fields take top precedence over overlay rules without Go edits.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{
			"acme-cloud": {
				"name": "Acme Cloud",
				"api": "https://api.acme.example/v1",
				"models": {
					"acme-judge-v2": {
						"name": "Acme Judge v2",
						"model_type": "decision",
						"description": "Upstream custom English description",
						"description_zh": "上游远端热下发的中文定位描述",
						"wire_constraints": {"disabled_params": ["top_k", "seed"]},
						"off_peak": {"peak": [{"days": ["thu"], "start_minute_utc": 60, "end_minute_utc": 180}], "input_bps": 4000, "output_bps": 4000},
						"prices": {"CNY": {"currency": "CNY", "input_microdollars_per_1m": 1500000, "output_microdollars_per_1m": 4500000}},
						"cost": {"input": 0.25, "output": 0.75},
						"limit": {"context": 128000, "output": 16384}
					}
				}
			}
		}`))
	}))
	defer srv.Close()

	c := New()
	if err := c.Load(context.Background(), srv.URL); err != nil {
		t.Fatalf("Load upstream JSON: %v", err)
	}
	card, ok := c.LookupCard("acme-cloud", "acme-judge-v2")
	if !ok {
		t.Fatal("missing acme-judge-v2")
	}
	if card.ModelType != ModelTypeDecision || card.DescriptionZH != "上游远端热下发的中文定位描述" {
		t.Fatalf("upstream JSON fields did not take precedence: %+v", card)
	}
	if card.WireConstraints == nil || len(card.WireConstraints.DisabledParams) != 2 || card.WireConstraints.DisabledParams[0] != "top_k" {
		t.Fatalf("upstream wire_constraints lost: %+v", card.WireConstraints)
	}
	if card.OffPeak == nil || card.OffPeak.ActiveAt(utc("2026-12-24 02:00")) || !card.OffPeak.ActiveAt(utc("2026-12-24 03:00")) || card.Prices["CNY"].InputMicrosPer1M == nil || *card.Prices["CNY"].InputMicrosPer1M != 1_500_000 {
		t.Fatalf("upstream off_peak or CNY price lost: offPeak=%+v prices=%+v", card.OffPeak, card.Prices)
	}

	// 3. Runtime ApplyOverlaysJSON extends brand-new model families without recompiling Go.
	c.SetModels("future-lab", Model{ID: "quantum-9-pro", Name: "Quantum 9 Pro", Context: 2_000_000})
	err := c.ApplyOverlaysJSON([]byte(`{
		"schema_version": 1,
		"wire_rules": [{"prefixes_any": ["quantum-9"], "wire_constraints": {"disabled_params": ["temperature"]}}],
		"description_rules": [{"prefixes_any": ["quantum-9"], "description": "Quantum frontier model", "description_zh": "量子级下一代推理模型"}]
	}`))
	if err != nil {
		t.Fatalf("ApplyOverlaysJSON: %v", err)
	}
	qCard, ok := c.LookupCard("future-lab", "quantum-9-pro")
	if !ok || qCard.DescriptionZH != "量子级下一代推理模型" || qCard.WireConstraints == nil || len(qCard.WireConstraints.DisabledParams) != 1 {
		t.Fatalf("runtime overlay rules did not enrich future model family: %+v", qCard)
	}
}
