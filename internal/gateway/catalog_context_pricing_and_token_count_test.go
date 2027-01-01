package gateway

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestIssue291EndToEndTieredContextSettlement(t *testing.T) {
	e := setup(t)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.json")); err != nil {
		t.Fatal(err)
	}
	ledger, err := meter.NewWithStore(e.g.Access.SQLiteStore())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ledger.Close() })
	e.g.Ledger = ledger

	f64 := func(v float64) *float64 { return &v }
	i64 := func(v int64) *int64 { return &v }
	cat := catalog.New()
	cat.SetModels("google", catalog.Model{
		ID: "gemini-3.1-pro-preview", Name: "Gemini 3.1 Pro Preview",
		ModelPrice: catalog.ModelPrice{Input: f64(2), Output: f64(12), Cache: f64(0.2), Tiers: []catalog.CostTier{
			{AboveTokens: 200_000, Input: f64(4), Output: f64(18), Cache: f64(0.4)},
		}}, Context: 1_048_576, MaxOutput: 65_536,
	})
	cat.SetModels("alibaba", catalog.Model{
		ID: "qwen-plus", Name: "Qwen Plus",
		ModelPrice: catalog.ModelPrice{Input: f64(0.4), Output: f64(1.2), Cache: f64(0.08), CacheWrite: f64(0.5), Tiers: []catalog.CostTier{
			{AboveTokens: 128_000, Input: f64(0.8), Output: f64(2.4), Cache: f64(0.16), CacheWrite: f64(1.0)},
			{AboveTokens: 256_000, Input: f64(1.2), Output: f64(3.6), Cache: f64(0.24), CacheWrite: f64(1.5)},
		}}, Context: 1_000_000, MaxOutput: 32_768,
	})
	e.g.Catalog = cat

	// Verify official provider destination resolves tiered catalog rates automatically without any manual RateCard.
	gemDest := e.g.describeDestination("https://generativelanguage.googleapis.com/v1beta", "gemini-3.1-pro-preview")
	gemCand := candidate{
		m:        (&Channel{ID: "gem-official", Revision: 1, Protocol: string(geminiAPI), BaseURL: "https://generativelanguage.googleapis.com/v1beta", UpstreamModel: "gemini-3.1-pro-preview"}).manifest(),
		upstream: "gemini-3.1-pro-preview",
		revision: 1,
	}
	gemRates := e.g.resolveAttemptRates(gemCand, gemDest.CatalogID)
	if gemRates.managed.Source != pricing.SourceCatalog || len(gemRates.managed.Tiers) != 1 || gemRates.managed.Tiers[0].AboveTokens != 200_000 {
		t.Fatalf("expected official gemini destination to resolve 200K catalog tier, got %+v", gemRates.managed)
	}

	var promptTokens, cachedTokens, completionTokens atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		pTok := promptTokens.Load()
		cTok := cachedTokens.Load()
		oTok := completionTokens.Load()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"chatcmpl-291","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":%d,"completion_tokens":%d,"total_tokens":%d,"prompt_tokens_details":{"cached_tokens":%d}}}`,
			pTok, oTok, pTok+oTok, cTok)
	}))
	t.Cleanup(srv.Close)

	// Wire loopback channels mirroring the resolved catalog tiers for Gemini (200K), Qwen (128K/256K), and a flat custom RateCard override.
	qwenCatRates := pricing.ResolveModelRates(nil, cat, "alibaba", "qwen-plus")
	for _, ch := range []Channel{
		{
			ID: "gem-tiered", Name: "gem-acct", Protocol: string(chatAPI), BaseURL: srv.URL + "/v1",
			PublicModel: "gem-pro", UpstreamModel: "gemini-3.1-pro-preview", Priority: 10, Enabled: true,
			RateCard: &pricing.RateCard{
				Currency:                   "USD",
				InputMicrodollarsPer1M:     gemRates.managed.InputMicrodollarsPer1M,
				OutputMicrodollarsPer1M:    gemRates.managed.OutputMicrodollarsPer1M,
				CacheReadMicrodollarsPer1M: gemRates.managed.CacheReadMicrodollarsPer1M,
				Tiers:                      gemRates.managed.Tiers,
			},
		},
		{
			ID: "qwen-tiered", Name: "qwen-acct", Protocol: string(chatAPI), BaseURL: srv.URL + "/v1",
			PublicModel: "qwen-plus", UpstreamModel: "qwen-plus", Priority: 10, Enabled: true,
			RateCard: &pricing.RateCard{
				Currency:                    "USD",
				InputMicrodollarsPer1M:      qwenCatRates.InputMicrodollarsPer1M,
				OutputMicrodollarsPer1M:     qwenCatRates.OutputMicrodollarsPer1M,
				CacheReadMicrodollarsPer1M:  qwenCatRates.CacheReadMicrodollarsPer1M,
				CacheWriteMicrodollarsPer1M: qwenCatRates.CacheWriteMicrodollarsPer1M,
				Tiers:                       qwenCatRates.Tiers,
			},
		},
		{
			ID: "gem-flat-override", Name: "gem-flat", Protocol: string(chatAPI), BaseURL: srv.URL + "/v1",
			PublicModel: "gem-flat", UpstreamModel: "gemini-3.1-pro-preview", Priority: 10, Enabled: true,
			RateCard: &pricing.RateCard{
				Currency:                "USD",
				InputMicrodollarsPer1M:  i64(1_000_000),
				OutputMicrodollarsPer1M: i64(5_000_000),
			},
		},
	} {
		if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
			t.Fatalf("create channel %s: %d %s", ch.ID, code, raw)
		}
	}

	callChat := func(modelName string, pTok, cTok, oTok int64) meter.Row {
		t.Helper()
		promptTokens.Store(pTok)
		cachedTokens.Store(cTok)
		completionTokens.Store(oTok)
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(fmt.Sprintf(`{"model":%q,"max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`, modelName)))
		req.Header.Set("Authorization", "Bearer ka")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("chat %s status=%d body=%s", modelName, w.Code, w.Body.String())
		}
		reqID := w.Header().Get("X-Tollarch-Request-Id")
		rows, err := e.g.Ledger.Recent("", 20)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			if row.RequestID == reqID {
				return row
			}
		}
		t.Fatalf("ledger row for request_id %q not found", reqID)
		return meter.Row{}
	}

	// 1. Below 200K (100,000 input + 1,000 output): base tier ($2/1M in, $12/1M out -> 212,000 µ$), ContextTierApplied == 0.
	below := callChat("gem-pro", 100_000, 0, 1_000)
	if below.Microdollars == nil || *below.Microdollars != 212_000 || below.ContextTierApplied != 0 {
		t.Fatalf("below 200K settlement mismatch: micro=%v tier=%d row=%+v", below.Microdollars, below.ContextTierApplied, below)
	}

	// 2. Above 200K via uncached + cached prompt tokens (prompt_tokens=210,000, cached_tokens=30,000 -> input=180,000, cache_read=30,000, total=210,000 > 200,000):
	// 200K tier: 180,000 * $4/1M (720,000) + 30,000 * $0.40/1M (12,000) + 1,000 * $18/1M (18,000) = 750,000 µ$, ContextTierApplied == 200000.
	above200k := callChat("gem-pro", 210_000, 30_000, 1_000)
	if above200k.Microdollars == nil || *above200k.Microdollars != 750_000 || above200k.ContextTierApplied != 200_000 {
		t.Fatalf("above 200K settlement mismatch: micro=%v tier=%d row=%+v", above200k.Microdollars, above200k.ContextTierApplied, above200k)
	}

	// 3. Above 256K on multi-tier Qwen (260,000 input + 1,000 output -> 256K tier: 260,000*$1.2/1M + 1,000*$3.6/1M = 315,600 µ$), ContextTierApplied == 256000.
	above256k := callChat("qwen-plus", 260_000, 0, 1_000)
	if above256k.Microdollars == nil || *above256k.Microdollars != 315_600 || above256k.ContextTierApplied != 256_000 {
		t.Fatalf("above 256K settlement mismatch: micro=%v tier=%d row=%+v", above256k.Microdollars, above256k.ContextTierApplied, above256k)
	}

	// 4. Flat custom RateCard override ignores tiers even at 250,000 tokens (250,000*$1/1M + 1,000*$5/1M = 255,000 µ$), ContextTierApplied == 0.
	flat := callChat("gem-flat", 250_000, 0, 1_000)
	if flat.Microdollars == nil || *flat.Microdollars != 255_000 || flat.ContextTierApplied != 0 {
		t.Fatalf("flat override settlement mismatch: micro=%v tier=%d row=%+v", flat.Microdollars, flat.ContextTierApplied, flat)
	}
}

func TestIssue291RetiredCatalogModelsMarkedAcrossAPIs(t *testing.T) {
	e := setup(t)
	f64 := func(v float64) *float64 { return &v }
	cat := catalog.New()
	cat.SetModels("anthropic",
		catalog.Model{
			ID: "claude-opus-4-5", Name: "Claude Opus 4.5", Family: "claude-opus",
			Status: "deprecated", Retired: true,
			ModelPrice: catalog.ModelPrice{Input: f64(5), Output: f64(25)}, Context: 200_000, MaxOutput: 64_000,
		},
		catalog.Model{
			ID: "claude-sonnet-5-5", Name: "Claude Sonnet 5.5", Family: "claude-sonnet",
			Status:     "beta",
			ModelPrice: catalog.ModelPrice{Input: f64(2), Output: f64(10)}, Context: 1_000_000, MaxOutput: 128_000,
		},
	)
	e.g.Catalog = cat

	// 1. GET /admin/api/model-catalog marks deprecated model as retired.
	code, _, rawCat := e.do("GET", "/admin/api/model-catalog?provider=anthropic", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/model-catalog: %d %s", code, rawCat)
	}
	var searchRes catalog.SearchResult
	if err := json.Unmarshal([]byte(rawCat), &searchRes); err != nil {
		t.Fatal(err)
	}
	foundDeprecated := false
	for _, entry := range searchRes.Models {
		if entry.Model.ID == "claude-opus-4-5" {
			foundDeprecated = true
			if entry.Model.Status != "deprecated" || !entry.Model.Retired {
				t.Fatalf("expected retired deprecated entry in model-catalog, got %+v", entry.Model)
			}
		}
		if entry.Model.ID == "claude-sonnet-5-5" && entry.Model.Retired {
			t.Fatalf("beta model must not be marked retired: %+v", entry.Model)
		}
	}
	if !foundDeprecated {
		t.Fatalf("claude-opus-4-5 missing from /admin/api/model-catalog: %s", rawCat)
	}

	// 2. POST /admin/api/provider-models/anthropic preserves catalog retired status even when live upstream /v1/models lists the model without a retired flag.
	upstreamModels := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":[{"id":"claude-opus-4-5","display_name":"Claude Opus 4.5"},{"id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5"}]}`)
	}))
	t.Cleanup(upstreamModels.Close)
	code, _, rawPM := e.do("POST", "/admin/api/provider-models/anthropic", "ka", map[string]any{
		"proxy":    "direct",
		"api_key":  "sk-ant-probe-291",
		"base_url": upstreamModels.URL,
	})
	if code != http.StatusOK {
		t.Fatalf("POST /admin/api/provider-models/anthropic: %d %s", code, rawPM)
	}
	var pmResp struct {
		ModelCards []providerModelCard `json:"model_cards"`
	}
	if err := json.Unmarshal([]byte(rawPM), &pmResp); err != nil {
		t.Fatal(err)
	}
	if len(pmResp.ModelCards) != 2 || !pmResp.ModelCards[0].Retired || pmResp.ModelCards[0].CatalogStatus != "deprecated" ||
		pmResp.ModelCards[1].Retired || pmResp.ModelCards[1].CatalogStatus != "beta" {
		t.Fatalf("unexpected provider-models retired flags: %+v", pmResp.ModelCards)
	}

	// 3. Publish a channel for claude-opus-4-5 and verify both /admin/api/channels (admin directory) and /portal/api/models surface retired: true.
	ch := Channel{
		ID: "ant-opus-retired", Name: "ant-acct", Protocol: string(messagesAPI),
		BaseURL: "https://api.anthropic.com", PublicModel: "claude-opus-4-5", UpstreamModel: "claude-opus-4-5",
		Priority: 10, Enabled: true,
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create channel: %d %s", code, raw)
	}

	code, _, rawAdmin := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels: %d %s", code, rawAdmin)
	}
	var adminDir struct {
		ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
	}
	if err := json.Unmarshal([]byte(rawAdmin), &adminDir); err != nil {
		t.Fatal(err)
	}
	sum, ok := adminDir.ModelSummaries["claude-opus-4-5"]
	if !ok || !sum.Retired || sum.CatalogStatus != "deprecated" {
		t.Fatalf("expected retired=true and catalog_status=deprecated in adminModelSummary, got %+v (ok=%v)", sum, ok)
	}

	code, _, rawPortal := e.do("GET", "/portal/api/models", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /portal/api/models: %d %s", code, rawPortal)
	}
	var portalDir struct {
		Models []portalModelCard `json:"models"`
	}
	if err := json.Unmarshal([]byte(rawPortal), &portalDir); err != nil {
		t.Fatal(err)
	}
	foundPortal := false
	for _, card := range portalDir.Models {
		if card.ID == "claude-opus-4-5" {
			foundPortal = true
			if !card.Retired || card.Status != "deprecated" {
				t.Fatalf("expected retired=true and status=deprecated in portalModelCard, got %+v", card)
			}
		}
	}
	if !foundPortal {
		t.Fatalf("claude-opus-4-5 missing from /portal/api/models: %s", rawPortal)
	}
}

func TestIssue291CountTokensForwardsToProviderOrMarksEstimate(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_TEST_ANTH_KEY", "sk-ant-secret-291")

	var anthHits, relay404Hits, chatHits atomic.Int32
	var gotPath, gotAPIKey, gotVersion, gotBeta string
	var gotBody map[string]any

	anthUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		anthHits.Add(1)
		gotPath = r.URL.Path
		gotAPIKey = r.Header.Get("x-api-key")
		gotVersion = r.Header.Get("anthropic-version")
		gotBeta = r.Header.Get("anthropic-beta")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"input_tokens":4321}`)
	}))
	t.Cleanup(anthUpstream.Close)

	relay404Upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		relay404Hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":{"type":"not_found_error","message":"count_tokens not implemented"}}`)
	}))
	t.Cleanup(relay404Upstream.Close)

	chatUpstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		chatHits.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(chatUpstream.Close)

	e.g.SetPlugins(append(e.g.Plugins(),
		&manifest.Manifest{
			ID: "anth-native", Kind: manifest.KindModel, Name: "Anthropic Native",
			Catalog:    &manifest.Catalog{Provider: "anthropic"},
			Models:     []string{"claude-native"},
			SecretFunc: func(string) string { return "sk-ant-secret-291" },
			Upstream:   manifest.Upstream{URL: anthUpstream.URL, Protocol: "anthropic"},
		},
		&manifest.Manifest{
			ID: "anth-relay-404", Kind: manifest.KindModel, Name: "Anthropic Relay No Count",
			Catalog:  &manifest.Catalog{Provider: "relay"},
			Models:   []string{"claude-relay"},
			Upstream: manifest.Upstream{URL: relay404Upstream.URL + "/v1", Protocol: "anthropic"},
		},
		&manifest.Manifest{
			ID: "chat-only", Kind: manifest.KindModel, Name: "Chat Only",
			Catalog:  &manifest.Catalog{Provider: "openai"},
			Models:   []string{"gpt-chat"},
			Upstream: manifest.Upstream{URL: chatUpstream.URL + "/v1", Protocol: "openai-chat"},
		},
	))

	postCount := func(apiKey, beta, payload string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(payload))
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		if beta != "" {
			req.Header.Set("anthropic-beta", beta)
		}
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		return w
	}

	// 1. Native Anthropic upstream receives forwarded /v1/messages/count_tokens via egress with provider stripped.
	beforeLedger := len(mustLedgerRecent(t, e.g.Ledger, "", 50))
	rec := postCount("ka", "token-counting-2024-11-01", `{"model":"anthropic/claude-native","messages":[{"role":"user","content":"hello world"}],"provider":{"only":["anthropic"]}}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("native count_tokens status=%d body=%s", rec.Code, rec.Body.String())
	}
	if anthHits.Load() != 1 || gotPath != "/v1/messages/count_tokens" || gotAPIKey != "sk-ant-secret-291" ||
		gotVersion != "2023-06-01" || gotBeta != "token-counting-2024-11-01" {
		t.Fatalf("unexpected upstream request: hits=%d path=%q key=%q ver=%q beta=%q", anthHits.Load(), gotPath, gotAPIKey, gotVersion, gotBeta)
	}
	if _, hasProvider := gotBody["provider"]; hasProvider || gotBody["model"] != "claude-native" {
		t.Fatalf("forwarded body must rewrite model and strip provider, got %+v", gotBody)
	}
	if src := rec.Header().Get("X-Tollarch-Token-Count-Source"); src != "provider" {
		t.Fatalf("X-Tollarch-Token-Count-Source = %q, want provider", src)
	}
	if warn := rec.Header().Get("Warning"); warn != "" {
		t.Fatalf("provider token count must not set estimate Warning header, got %q", warn)
	}
	if rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatal("missing X-Tollarch-Request-Id header")
	}
	var out struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.InputTokens != 4321 {
		t.Fatalf("expected exact upstream input_tokens=4321, got %+v (err=%v, body=%s)", out, err, rec.Body.String())
	}
	if afterLedger := len(mustLedgerRecent(t, e.g.Ledger, "", 50)); afterLedger != beforeLedger {
		t.Fatalf("count_tokens must not pollute billable inference ledger: %d -> %d", beforeLedger, afterLedger)
	}

	// 2. Third-party Anthropic relay returning 404 on /v1/messages/count_tokens falls back to estimate with explicit headers.
	relayRec := postCount("ka", "", `{"model":"claude-relay","messages":[{"role":"user","content":"hello from relay fallback"}]}`)
	if relayRec.Code != http.StatusOK || relay404Hits.Load() != 1 {
		t.Fatalf("relay 404 fallback status=%d hits=%d body=%s", relayRec.Code, relay404Hits.Load(), relayRec.Body.String())
	}
	if relayRec.Header().Get("X-Tollarch-Token-Count-Source") != "estimate" ||
		!strings.Contains(relayRec.Header().Get("Warning"), "estimate") {
		t.Fatalf("relay fallback must mark estimate headers, got %v", relayRec.Header())
	}

	// 3. Chat-only upstream never sends /v1/messages/count_tokens upstream and marks response as estimate.
	shortChat := postCount("ka", "", `{"model":"gpt-chat","messages":[{"role":"user","content":"hi"}]}`)
	longChat := postCount("ka", "", `{"model":"gpt-chat","system":"You are helpful.","messages":[{"role":"user","content":"`+strings.Repeat("word ", 200)+`"}]}`)
	if shortChat.Code != http.StatusOK || longChat.Code != http.StatusOK || chatHits.Load() != 0 {
		t.Fatalf("chat estimate failed: short=%d long=%d hits=%d", shortChat.Code, longChat.Code, chatHits.Load())
	}
	if shortChat.Header().Get("X-Tollarch-Token-Count-Source") != "estimate" ||
		!strings.Contains(shortChat.Header().Get("Warning"), `299 tollarch "token count is an estimate"`) {
		t.Fatalf("chat fallback missing estimate headers: %v", shortChat.Header())
	}
	var shortCount, longCount struct {
		InputTokens int `json:"input_tokens"`
	}
	if err := json.Unmarshal(shortChat.Body.Bytes(), &shortCount); err != nil || shortCount.InputTokens <= 0 {
		t.Fatalf("invalid short estimate body: %s", shortChat.Body.String())
	}
	if err := json.Unmarshal(longChat.Body.Bytes(), &longCount); err != nil || longCount.InputTokens <= shortCount.InputTokens+100 {
		t.Fatalf("long prompt estimate (%d) did not scale above short prompt (%d)", longCount.InputTokens, shortCount.InputTokens)
	}

	// 4. Unentitled user ("kc" only has tool:image-generation in setup) cannot probe restricted models via count_tokens.
	prevAnthHits := anthHits.Load()
	denied := postCount("kc", "", `{"model":"anthropic/claude-native","messages":[{"role":"user","content":"hi"}]}`)
	if denied.Code != http.StatusForbidden || anthHits.Load() != prevAnthHits {
		t.Fatalf("unentitled count_tokens must return 403 with 0 upstream hits: code=%d hits=%d->%d body=%s",
			denied.Code, prevAnthHits, anthHits.Load(), denied.Body.String())
	}
}

func TestIssue291CountTokensHardeningAndStaticTierBound(t *testing.T) {
	e := setup(t)
	var gotBeta string
	var gotBody map[string]any
	var return429 atomic.Bool

	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/messages/count_tokens" {
			gotBeta = r.Header.Get("anthropic-beta")
			gotBody = nil
			_ = json.NewDecoder(r.Body).Decode(&gotBody)
			if return429.Load() {
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = io.WriteString(w, `{"error":{"type":"rate_limit_error","message":"count_tokens limited"}}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"input_tokens":123}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":5,"output_tokens":1}}`)
	}))
	t.Cleanup(anthSrv.Close)

	ch := Channel{
		ID: "anth-ct-iso", Name: "anth-ct", Protocol: string(messagesAPI),
		BaseURL: anthSrv.URL, PublicModel: "claude-ct", UpstreamModel: "claude-test",
		Priority: 10, Enabled: true,
	}
	if code, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); code != http.StatusCreated {
		t.Fatalf("create channel: %d %s", code, raw)
	}

	postCount := func(apiKey, beta, payload string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(payload))
		req.Header.Set("x-api-key", apiKey)
		req.Header.Set("anthropic-version", "2023-06-01")
		if beta != "" {
			req.Header.Set("anthropic-beta", beta)
		}
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		return w
	}

	// 1. Model-less count_tokens with zero entitled models ("kc") returns 403.
	noModelDenied := postCount("kc", "", `{"messages":[{"role":"user","content":"hi"}]}`)
	if noModelDenied.Code != http.StatusForbidden {
		t.Fatalf("model-less count_tokens for zero-entitlement key: got %d, want 403 (%s)", noModelDenied.Code, noModelDenied.Body.String())
	}

	// 2. Model-less count_tokens containing an obvious secret is blocked.
	secretBlocked := postCount("ka", "", `{"messages":[{"role":"user","content":"my key is sk-proj-1234567890abcdefghijklmnopqrstuvwxyz1234"}]}`)
	if secretBlocked.Code != http.StatusBadRequest {
		t.Fatalf("model-less count_tokens with secret: got %d, want 400 (%s)", secretBlocked.Code, secretBlocked.Body.String())
	}

	// 3. Field allowlist and anthropic-beta header filtering strip shared-state fields and betas.
	rec := postCount(
		"ka",
		"token-counting-2024-11-01, files-api-2025-04-14, mcp-client-2025-04-04, code-execution-2025-05-22",
		`{"model":"claude-ct","messages":[{"role":"user","content":"hi"}],"container":"ctr_1","mcp_servers":[{"type":"url"}],"provider":{"only":["anth-ct"]}}`,
	)
	if rec.Code != http.StatusOK {
		t.Fatalf("count_tokens status=%d body=%s", rec.Code, rec.Body.String())
	}
	if gotBeta != "token-counting-2024-11-01" {
		t.Fatalf("anthropic-beta was not filtered: got %q", gotBeta)
	}
	for _, forbidden := range []string{"container", "mcp_servers", "provider"} {
		if _, exists := gotBody[forbidden]; exists {
			t.Fatalf("forbidden field %q leaked in count_tokens wire body: %+v", forbidden, gotBody)
		}
	}

	// 4. Repeated count_tokens 429s do NOT put the deployment into cooldown or block /v1/messages.
	return429.Store(true)
	for i := 0; i < 4; i++ {
		lim := postCount("ka", "", `{"model":"claude-ct","messages":[{"role":"user","content":"hi"}]}`)
		if lim.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 from count_tokens, got %d (%s)", lim.Code, lim.Body.String())
		}
	}
	msgReq := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(`{"model":"claude-ct","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`))
	msgReq.Header.Set("x-api-key", "ka")
	msgReq.Header.Set("anthropic-version", "2023-06-01")
	msgReq.Header.Set("Content-Type", "application/json")
	msgRec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(msgRec, msgReq)
	if msgRec.Code != http.StatusOK {
		t.Fatalf("/v1/messages failed after count_tokens 429s (circuit breaker not isolated): %d %s", msgRec.Code, msgRec.Body.String())
	}

	// 5. Static manifest with from: catalog and context tiers reserves at max reachable tier rate.
	f64 := func(v float64) *float64 { return &v }
	cat := catalog.New()
	cat.SetModels("tieredstatic", catalog.Model{
		ID: "long-model", ModelPrice: catalog.ModelPrice{Input: f64(1), Output: f64(2), Tiers: []catalog.CostTier{{AboveTokens: 10_000, Input: f64(5), Output: f64(10)}}}, Context: 400_000, MaxOutput: 100,
	})
	m := &manifest.Manifest{
		ID: "static-tiered", Kind: manifest.KindModel,
		Catalog:  &manifest.Catalog{Source: "models.dev", Provider: "tieredstatic"},
		Models:   []string{"long-model"},
		Upstream: manifest.Upstream{Protocol: "openai-chat"},
		Meter:    []manifest.MeterDim{{Price: manifest.Price{From: "catalog"}}},
	}
	lowRates := pricing.ModelBoundRates(m, cat, "long-model", 1_000)
	highRates := pricing.ModelBoundRates(m, cat, "long-model", 20_000)
	if lowRates["input_tokens"] != 1 || lowRates["output_tokens"] != 2 {
		t.Fatalf("below-tier static bound rates mismatch: %+v", lowRates)
	}
	if highRates["input_tokens"] != 5 || highRates["output_tokens"] != 10 {
		t.Fatalf("above-tier static bound rates mismatch: %+v", highRates)
	}
}
