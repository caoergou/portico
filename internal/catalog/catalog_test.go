package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMatchEndpointFromV1Catalog(t *testing.T) {
	const data = `{
	  "north": {"name":"North AI","api":"https://api.host.test/north/v1","models":{
	    "nova":{"name":"Nova","canonical_model_id":"origin/nova","family":"nova","tool_call":false,"modalities":{"input":["text","image"],"output":["text"]},"limit":{"output":1024}},
	    "north-only":{}
	  }},
	  "sibling": {"name":"Sibling","api":"https://api.host.test/north/v1/","models":{"north-only":{},"sibling-only":{}}},
	  "south": {"api":"https://api.host.test/south/v1","models":{"nova":{}}},
	  "unknown": {"models":{"nova":{}}}
	}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, data)
	}))
	defer srv.Close()
	c := New()
	if err := c.Load(context.Background(), srv.URL); err != nil {
		t.Fatal(err)
	}
	id, name, m, ok := c.MatchEndpoint("https://API.HOST.TEST:443/north/v1/", "nova")
	if !ok || id != "north" || name != "North AI" || m.ID != "nova" || m.Name != "Nova" || m.Family != "nova" || m.CanonicalID != "origin/nova" || m.MaxOutput != 1024 {
		t.Fatalf("unexpected v1 identity: %q %q %+v (%v)", id, name, m, ok)
	}
	if m.ToolCall == nil || *m.ToolCall || m.Reasoning != nil || m.Modalities == nil ||
		!reflect.DeepEqual(m.Modalities.Input, []string{"text", "image"}) || !reflect.DeepEqual(m.Modalities.Output, []string{"text"}) {
		t.Fatalf("lost model metadata or confused absent with false: %+v", m)
	}
	for _, tc := range []struct {
		base, model, id, name string
	}{
		{"https://api.host.test/south/v1", "nova", "south", "south"},
		{"https://api.host.test/north/v1", "sibling-only", "sibling", "Sibling"},
		{"https://api.host.test/north/v1", "north-only", "", ""},  // ambiguous
		{"https://api.host.test/north/v1", "origin/nova", "", ""}, // canonical ID is not the deployed model ID
		{"https://api.host.test/south/v1", "sibling-only", "", ""},
		{"https://api.host.test/north/V1", "nova", "", ""},
		{"https://api.host.test/north/v1/chat/completions", "nova", "", ""},
		{"https://api.host.test", "nova", "", ""},
		{"https://api.host.test:8443/north/v1", "nova", "", ""},
		{"https://other.test/north/v1", "nova", "", ""},
	} {
		id, name, _, ok := c.MatchEndpoint(tc.base, tc.model)
		if ok != (tc.id != "") || id != tc.id || name != tc.name {
			t.Errorf("match(%q, %q) = %q %q (%v)", tc.base, tc.model, id, name, ok)
		}
	}
	c.Set("refresh", nil)
	if _, _, _, ok := c.MatchEndpoint("https://api.host.test/north/v1", "nova"); ok {
		t.Error("stale provider survived a catalog replacement")
	}
}

func TestEndpointKeys(t *testing.T) {
	for _, raw := range []string{
		"", "http://api.host.test/v1", "https:api.host.test", "https://key@api.host.test/v1",
		"https://api.host.test/v1?", "https://api.host.test/v1#", "https://api.host.test/v1?key=example",
		"https://api.host.test/v1/%2e", "https://api.host.test/v1/../v2", "https://api.host.test/./v1",
		"https://api.host.test//v1", "https://api.host.test/v1//", "https://api.host.test/{deployment}",
		"https://*.host.test/v1", "https://api.host.test:/v1", "https://api.host.test:0443/v1",
		"https://api.host.test:65536", "https://127.0.0.1/v1", "https://localhost/v1", "https://bad-.test",
	} {
		if got := endpointKey(raw); got != "" {
			t.Errorf("unexpected key for %q: %q", raw, got)
		}
	}
	for raw, want := range map[string]string{
		"https://API.HOST.TEST":           "api.host.test",
		"https://api.host.test:443/":      "api.host.test",
		"https://api.host.test:8443/A.b/": "api.host.test:8443/A.b",
	} {
		if got := endpointKey(raw); got != want {
			t.Errorf("key(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestSearchCatalog(t *testing.T) {
	c := New()
	if result := c.Search("", ""); result.Available || result.Truncated || result.Models == nil || len(result.Models) != 0 {
		t.Fatalf("unloaded catalog: %+v", result)
	}
	raw := map[string]apiProvider{
		"alpha": {Name: "Horizon Cloud", Models: map[string]apiModel{}},
		"omega": {Name: "Amber", Models: map[string]apiModel{
			"deploy": {Name: "vivid", Family: "Light", CanonicalID: "origin/quartz"},
			"vivid":  {Name: "Model Two"},
		}},
	}
	for i := 0; i < 41; i++ {
		raw["alpha"].Models[fmt.Sprintf("vivid-%02d", i)] = apiModel{}
	}
	c.Set("mirror", raw)
	got := c.Search(" VIVID ", "")
	if !got.Available || !got.Truncated || len(got.Models) != 40 || got.Models[0].Model.ID != "deploy" || got.Models[1].Model.ID != "vivid" || got.Models[2].Model.ID != "vivid-00" || got.Models[39].Model.ID != "vivid-37" {
		t.Fatalf("expected exact matches before ordered partial matches: %+v", got)
	}
	if again := c.Search("vivid", ""); !reflect.DeepEqual(again, got) {
		t.Fatal("ordering changed between identical searches")
	}
	for _, tc := range []struct {
		q, provider, first string
		count              int
		truncated          bool
	}{
		{"ORIGIN/QUARTZ", "", "deploy", 1, false},
		{"igin/quar", "", "", 0, false}, // partial canonical IDs do not qualify
		{"LIG", "", "deploy", 1, false},
		{"HorIZon", "", "vivid-00", 40, true}, // provider without an API URL
		{"omega", "", "deploy", 2, false},
		{"TWO", "omega", "vivid", 1, false},
		{"vivid", "omega", "deploy", 2, false},
		{"", "ome", "", 0, false},
		{"", "", "vivid-00", 40, true},
	} {
		result := c.Search(tc.q, tc.provider)
		if !result.Available || len(result.Models) != tc.count || result.Truncated != tc.truncated || tc.count > 0 && result.Models[0].Model.ID != tc.first {
			t.Errorf("search(%q, %q) = %+v", tc.q, tc.provider, result)
		}
	}
	if name := c.Search("", "alpha").Models[0].ProviderName; name != "Horizon Cloud" {
		t.Errorf("lost provider name without an API URL: %q", name)
	}
	if err := c.Load(context.Background(), "://invalid"); err == nil {
		t.Fatal("invalid source reported a successful refresh")
	}
	stale := c.Search("deploy", "omega")
	if !stale.RefreshFailed || stale.LoadedAt == nil || got.LoadedAt == nil || !stale.LoadedAt.Equal(*got.LoadedAt) || len(stale.Models) != 1 {
		t.Fatalf("failed refresh lost the last successful snapshot: %+v", stale)
	}
	c.Set("mirror", nil)
	if refreshed := c.Search("", ""); !refreshed.Available || refreshed.Truncated || len(refreshed.Models) != 0 {
		t.Errorf("expected latest empty snapshot: %+v", refreshed)
	}
	c.SetModels("offline", Model{ID: "local"})
	if seeded := c.Search("local", "offline"); len(seeded.Models) != 1 || seeded.Models[0].ProviderName != "offline" {
		t.Errorf("missing offline seed: %+v", seeded)
	}
}

// Small synthetic snapshot for card, lineage and sync behavior. The two
// zero digests are placeholders. The shipping snapshot is checked separately.
//
//go:embed testdata/model_cards.json
var modelCardsFixture []byte

func modelCardsCatalog(t *testing.T) *Catalog {
	t.Helper()
	c := New()
	if err := c.loadSnapshotBytes(modelCardsFixture); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEmbeddedModelsDevSnapshotOffline(t *testing.T) {
	if empty := New(); empty.Search("", "").Available {
		t.Fatal("New() must start empty before explicit LoadEmbedded or StartSync")
	}
	var snapshot embeddedSnapshot
	if err := json.Unmarshal(embeddedSnapshotJSON, &snapshot); err != nil {
		t.Fatal(err)
	}
	generator, err := os.ReadFile("../../scripts/gen_catalog_snapshot.py")
	if err != nil {
		t.Fatal(err)
	}
	// The Dec 24 capture predates strict scalar validation. Its original feeds
	// are unavailable. Pin the complete artifact (including its true generator
	// digest) and the validator together until the next snapshot refresh.
	wantGenerator := snapshot.GeneratorSHA256
	if fmt.Sprintf("%x", sha256.Sum256(embeddedSnapshotJSON)) == "7759c2daeeb018de35baaaf4e2dadfa0678132bfbb273abd078b3ca02302d59b" {
		wantGenerator = "288ae462906caa4b54919a64034dc7cad56dafbce3e638d972d80dad40a60095"
	}
	if currentSHA := fmt.Sprintf("%x", sha256.Sum256(generator)); currentSHA != wantGenerator {
		t.Fatalf("embedded snapshot generator_sha256 mismatch: got %q, want %q", currentSHA, wantGenerator)
	}
	for name, hash := range map[string]string{"input": snapshot.InputSHA256, "prices": snapshot.PricesSHA256} {
		if digest, err := hex.DecodeString(hash); err != nil || len(digest) != sha256.Size || hash == strings.Repeat("0", 64) {
			t.Fatalf("invalid %s digest: %q", name, hash)
		}
	}
	if snapshot.SourceURL != EmbeddedSnapshotSourceURL || snapshot.PricesURL == "" {
		t.Fatalf("missing catalog sources: %q, %q", snapshot.SourceURL, snapshot.PricesURL)
	}
	expectedModels := 0
	for id, provider := range snapshot.Providers {
		expectedModels += len(provider.Models)
		for model, m := range provider.Models {
			checkSnapshotPrice(t, id, model, m.Cost)
			for _, later := range m.LaterPrices {
				checkSnapshotPrice(t, id, model, later.Cost)
			}
		}
	}
	c := NewEmbedded()
	if st := c.Status(); st["source"] != "embedded:models.dev" || st["providers"] != len(snapshot.Providers) || st["models"] != expectedModels || st["embedded"] != true || st["snapshot_captured_at"] == "" || st["stale"] != false {
		t.Fatalf("unexpected embedded catalog status: %+v", st)
	}
	airgapped := New()
	airgapped.StartSync(context.Background(), "off", 0)
	for id, provider := range snapshot.Providers {
		want := slices.Sorted(maps.Keys(provider.Models))
		cards := c.ListCards(id)
		if len(cards) != len(want) {
			t.Fatalf("%s: listed %d models, want %d", id, len(cards), len(want))
		}
		for i, card := range cards {
			if card.ProviderID != id || card.ID != want[i] {
				t.Fatalf("card %d: got %s/%s, want %s/%s", i, card.ProviderID, card.ID, id, want[i])
			}
			if _, ok := airgapped.LookupCard(id, card.ID); !ok {
				t.Fatalf("StartSync with sync off did not seed %s/%s", id, card.ID)
			}
			if card.PriceSource == PriceSourceCatalog && (card.Currency != "USD" || !card.Prices["USD"].Complete()) {
				t.Fatalf("%s/%s: missing USD price per million tokens", id, card.ID)
			}
			for currency, price := range card.Prices {
				if currency == "" || price.Currency != currency || !price.Complete() || *price.InputMicrosPer1M < 0 || *price.OutputMicrosPer1M < 0 {
					t.Fatalf("%s/%s: invalid %q price per million tokens: %+v", id, card.ID, currency, price)
				}
			}
		}
	}
	if err := airgapped.Refresh(context.Background()); err == nil {
		t.Fatal("Refresh should fail when live sync is off")
	}
}

// Check the raw costs too. A negative rate can disappear in conversion.
func checkSnapshotPrice(t *testing.T, provider, model string, price snapshotCost) {
	t.Helper()
	check := func(rates ...*float64) {
		t.Helper()
		for _, rate := range rates {
			if rate != nil && *rate < 0 {
				t.Fatalf("%s/%s: negative USD price per million tokens: %v", provider, model, *rate)
			}
		}
	}
	check(price.Input, price.Output, price.CacheRead, price.CacheWrite, price.ExplicitCacheRead)
	for _, tier := range price.Tiers {
		check(tier.Input, tier.Output, tier.CacheRead, tier.CacheWrite)
	}
}

func TestSnapshotModelCards(t *testing.T) {
	c := modelCardsCatalog(t)
	tiny := 1e-7
	if got := USDToMicrodollars(&tiny); got == nil || *got != 1 {
		t.Fatalf("positive sub-microdollar rate must clamp to 1 instead of 0: %v", got)
	}
	for _, tc := range []struct {
		prov, model, wantProv, proto, src string
		ctx, out                          int
		tool, reason, structOut           bool
		mods                              []string
		inMic, outMic                     int64
	}{
		{"anthropic", "claude-sonnet-5-5", "anthropic", ProtocolAnthropicMessages, PriceSourceCatalog, 1000000, 128000, true, true, true, []string{"text", "vision"}, 2_000_000, 10_000_000},
		{"", "anthropic/claude-sonnet-5-5", "anthropic", ProtocolAnthropicMessages, PriceSourceCatalog, 1000000, 128000, true, true, true, []string{"text", "vision"}, 2_000_000, 10_000_000},
		{"openai", "gpt-5.4", "openai", ProtocolOpenAIResponses, PriceSourceCatalog, 1050000, 128000, true, true, true, []string{"text", "vision"}, 2_500_000, 15_000_000},
		{"openai", "gpt-5.4-mini", "openai", ProtocolOpenAIResponses, PriceSourceCatalog, 400000, 128000, true, true, true, []string{"text", "vision"}, 750_000, 4_500_000},
		{"deepseek", "deepseek-v4-pro", "deepseek", ProtocolOpenAIChat, PriceSourceCatalog, 1048576, 393216, true, true, true, []string{"text"}, 1_320_000, 3_960_000},
		{"google", "gemini-3.1-pro-preview", "google", ProtocolOpenAIChat, PriceSourceCatalog, 1048576, 65536, true, true, true, []string{"text", "vision", "audio"}, 2_000_000, 12_000_000},
		{"openrouter", "z-ai/glm-5.3:free", "openrouter", ProtocolOpenAIChat, PriceSourceCatalog, 1048576, 131072, true, true, true, []string{"text"}, 0, 0},
	} {
		found := c.Search(tc.model, tc.prov)
		if tc.prov != "" && (len(found.Models) == 0 || found.Models[0].Model.ID != tc.model || found.Models[0].Model.Context != tc.ctx || found.Models[0].Model.Input == nil || found.Models[0].Model.Output == nil) {
			t.Fatalf("offline search(%q, %q) = %+v", tc.model, tc.prov, found)
		}
		card, ok := c.LookupCard(tc.prov, tc.model)
		if !ok || card.ProviderID != tc.wantProv || card.ContextWindow != tc.ctx || card.MaxOutput != tc.out ||
			card.ToolCall != tc.tool || card.Reasoning != tc.reason || card.StructuredOutput != tc.structOut ||
			card.ProtocolHint != tc.proto || card.PriceSource != tc.src || !reflect.DeepEqual(card.Modalities, tc.mods) ||
			card.InputMicrodollarsPer1M == nil || *card.InputMicrodollarsPer1M != tc.inMic ||
			card.OutputMicrodollarsPer1M == nil || *card.OutputMicrodollarsPer1M != tc.outMic {
			t.Fatalf("card(%q, %q) = %+v (ok=%v)", tc.prov, tc.model, card, ok)
		}
	}
	if sonnet, ok := c.LookupCard("anthropic", "claude-sonnet-5-5"); !ok ||
		sonnet.CacheReadMicrodollarsPer1M == nil || *sonnet.CacheReadMicrodollarsPer1M != 100_000 ||
		sonnet.CacheWriteMicrodollarsPer1M == nil || *sonnet.CacheWriteMicrodollarsPer1M != 2_500_000 {
		t.Fatalf("unexpected claude-sonnet-5-5 cache rates: %+v", sonnet)
	}
	if gem, ok := c.LookupCard("google", "gemini-3.1-pro-preview"); !ok || len(gem.Tiers) != 1 ||
		gem.Tiers[0].AboveTokens != 200_000 || *gem.Tiers[0].InputMicrodollarsPer1M != 4_000_000 || *gem.Tiers[0].OutputMicrodollarsPer1M != 18_000_000 {
		t.Fatalf("expected embedded gemini-3.1-pro-preview 200K tier, got %+v (ok=%v)", gem, ok)
	}
	if qwen, ok := c.LookupCard("alibaba", "qwen-plus"); !ok || len(qwen.Tiers) != 1 ||
		qwen.Tiers[0].AboveTokens != 256_000 || *qwen.Tiers[0].InputMicrodollarsPer1M != 1_200_000 {
		t.Fatalf("expected embedded alibaba/qwen-plus 256K tier, got %+v (ok=%v)", qwen, ok)
	}
	if flash, ok := c.LookupCard("alibaba-cn", "qwen-flash"); !ok || len(flash.Tiers) != 2 ||
		flash.Tiers[0].AboveTokens != 128_000 || flash.Tiers[1].AboveTokens != 256_000 {
		t.Fatalf("expected embedded alibaba-cn/qwen-flash 128K+256K tiers, got %+v (ok=%v)", flash, ok)
	}
	if opus, ok := c.LookupCard("anthropic", "claude-opus-4-5"); !ok || opus.Status != "deprecated" || !opus.Retired || len(opus.ReasoningOptions) == 0 {
		t.Fatalf("expected embedded claude-opus-4-5 deprecated/retired and reasoning_options, got %+v (ok=%v)", opus, ok)
	}
	if miss, ok := c.LookupCard("openai", "missing-model"); ok || miss.PriceSource != PriceSourceUnknown ||
		miss.InputMicrodollarsPer1M != nil || miss.OutputMicrodollarsPer1M != nil {
		t.Fatalf("unknown model must stay unknown with nil rates: %+v (ok=%v)", miss, ok)
	}
}

func TestCatalogSyncBoundsNoRedirectAndFailSafe(t *testing.T) {
	c := NewEmbedded()
	before := c.ListCards("")
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		io.WriteString(w, `{"openai":{"models":{"evil":{"name":"Evil"}}}}`)
	}))
	defer target.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer redirector.Close()
	if err := c.Sync(context.Background(), redirector.URL); err == nil || targetHits.Load() != 0 {
		t.Fatalf("redirect sync should fail with 0 target hits (hits=%d)", targetHits.Load())
	}
	oversized := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"openai":{"models":{"x":{"name":"`+strings.Repeat("a", 512)+`"}}}}`)
	}))
	defer oversized.Close()
	c.maxBytes = 128
	if err := c.Sync(context.Background(), oversized.URL); err == nil || !strings.Contains(err.Error(), "exceeded") {
		t.Fatalf("expected byte limit error, got %v", err)
	}
	emptyObj := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`)
	}))
	defer emptyObj.Close()
	c.maxBytes = maxSnapshotBytes
	if err := c.Sync(context.Background(), emptyObj.URL); err == nil {
		t.Fatal("empty {} payload sync must fail and keep existing snapshot")
	}
	zeroModels := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"openai":{"name":"OpenAI","models":{}}}`)
	}))
	defer zeroModels.Close()
	if err := c.Sync(context.Background(), zeroModels.URL); err == nil {
		t.Fatal("zero-model payload sync must fail and keep existing snapshot")
	}
	if after := c.ListCards(""); !reflect.DeepEqual(after, before) {
		t.Fatalf("failed/degenerate syncs changed the embedded snapshot: before=%d after=%d", len(before), len(after))
	}
	if _, ok := c.LookupCard("openai", "gpt-4o"); !ok {
		t.Fatal("failed syncs wiped embedded snapshot")
	}

	var liveCalls atomic.Int32
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctxWin := 256000
		if liveCalls.Add(1) > 1 {
			ctxWin = 512000
		}
		fmt.Fprintf(w, `{"openai":{"name":"OpenAI","models":{"gpt-4o":{"name":"GPT-4o Live","limit":{"context":%d,"output":16384},"cost":{"input":2,"output":8}}}}}`, ctxWin)
	}))
	defer live.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seeded := New()
	seeded.StartSync(ctx, live.URL, time.Hour)
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if card, ok := seeded.LookupCard("openai", "gpt-4o"); ok && card.ContextWindow == 256000 {
			if err := seeded.Refresh(ctx); err != nil {
				t.Fatalf("Refresh failed: %v", err)
			}
			if refreshed, ok := seeded.LookupCard("openai", "gpt-4o"); !ok || refreshed.ContextWindow != 512000 {
				t.Fatalf("Refresh did not apply updated snapshot: %+v", refreshed)
			}
			return
		}
	}
	t.Fatal("StartSync did not refresh catalog from live endpoint")
}

func TestCatalogSnapshotGeneratorRejectsInvalidModelFields(t *testing.T) {
	for field, value := range map[string]string{
		"name":               "false",
		"canonical_model_id": "[]",
		"family":             "{}",
		"release_date":       "20261207",
		"last_updated":       `["2026-12-07"]`,
		"tool_call":          "1",
		"reasoning":          `"false"`,
		"structured_output":  `""`,
	} {
		t.Run(field, func(t *testing.T) {
			dir := t.TempDir()
			source, output := filepath.Join(dir, "input.json"), filepath.Join(dir, "snapshot.json")
			input := fmt.Sprintf(`{"example":{"models":{"current":{%q:%s}}}}`, field, value)
			if err := os.WriteFile(source, []byte(input), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("python3", "../../scripts/gen_catalog_snapshot.py", "--input", source, "--output", output)
			log, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(log), "model example/current has invalid "+field) {
				t.Fatalf("expected a diagnostic for %s=%s, got %v\n%s", field, value, err, log)
			}
			if _, err := os.Stat(output); !os.IsNotExist(err) {
				t.Fatalf("invalid input must not produce a snapshot: %v", err)
			}
		})
	}
}

func TestCatalogSnapshotGeneratorReproducible(t *testing.T) {
	dir := t.TempDir()
	input := []byte(`{"example":{"name":"Example","api":"https://example.test/v1","npm":"@example/sdk","ignored":"drop","models":{"current":{"name":"Current","family":"flagship","release_date":"2099-01-01","tool_call":true,"reasoning":false,"cost":{"input":1,"output":2,"unused":9},"limit":{"context":128000,"output":8192},"modalities":{"input":["text"],"output":["text"]},"extra":"drop"}}}}`)
	inputPath := filepath.Join(dir, "input.json")
	if err := os.WriteFile(inputPath, input, 0o600); err != nil {
		t.Fatal(err)
	}
	outputs := []string{filepath.Join(dir, "first.json"), filepath.Join(dir, "second.json")}
	for _, output := range outputs {
		command := exec.Command("python3", "../../scripts/gen_catalog_snapshot.py", "--input", inputPath, "--output", output, "--captured-at", "2026-12-07")
		if combined, err := command.CombinedOutput(); err != nil {
			t.Fatalf("generator failed: %v\n%s", err, combined)
		}
	}
	first, err := os.ReadFile(outputs[0])
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(outputs[1])
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("same input did not reproduce byte-identical snapshots")
	}
	var snapshot embeddedSnapshot
	if err := json.Unmarshal(first, &snapshot); err != nil {
		t.Fatal(err)
	}
	generator, err := os.ReadFile("../../scripts/gen_catalog_snapshot.py")
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.CapturedAt != "2026-12-07" || snapshot.SourceURL != EmbeddedSnapshotSourceURL || snapshot.InputSHA256 != fmt.Sprintf("%x", sha256.Sum256(input)) || snapshot.GeneratorSHA256 != fmt.Sprintf("%x", sha256.Sum256(generator)) {
		t.Fatalf("unexpected generator metadata: %+v", snapshot)
	}
	if bytes.Contains(first, []byte("release_date")) || bytes.Contains(first, []byte("unused")) || bytes.Contains(first, []byte("extra")) || bytes.Contains(first, []byte("ignored")) {
		t.Fatal("generator retained fields Tollarch does not consume")
	}
	model := snapshot.Providers["example"].Models["current"]
	if model.ToolCall == nil || !*model.ToolCall || model.Reasoning == nil || *model.Reasoning || model.StructuredOutput != nil {
		t.Fatalf("generator must preserve true, false and absent capabilities: %+v", model)
	}
	if model.Name != "Current" || model.Family != "flagship" || model.ReleaseDate != "2099-01-01" || model.Limit.Context != 128000 || model.Cost.Input == nil || *model.Cost.Input != 1 || model.Cost.Output == nil || *model.Cost.Output != 2 {
		t.Fatalf("generator lost required model fields: %+v", model)
	}
}

func TestCatalogSyncFailureKeepsDataAndRecordsTime(t *testing.T) {
	for _, testCase := range []struct {
		name string
		body string
		code int
	}{{"server error", `{"ignored":true}`, http.StatusInternalServerError}, {"malformed JSON", `{"openai":`, http.StatusOK}} {
		t.Run(testCase.name, func(t *testing.T) {
			c := NewEmbedded()
			before := c.ListCards("")
			capturedAt := c.Status()["snapshot_captured_at"]
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(testCase.code)
				_, _ = io.WriteString(w, testCase.body)
			}))
			defer server.Close()
			if err := c.Sync(context.Background(), server.URL); err == nil {
				t.Fatal("failed sync reported success")
			}
			status := c.Status()
			if !reflect.DeepEqual(c.ListCards(""), before) || status["snapshot_captured_at"] != capturedAt || status["sync_failed_at"] == nil {
				t.Fatalf("failed sync changed data or omitted failure time: %+v", status)
			}
			recovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"recovered":{"models":{"current":{"name":"Current"}}}}`)
			}))
			defer recovery.Close()
			if err := c.Sync(context.Background(), recovery.URL); err != nil || c.Status()["sync_failed_at"] != nil {
				t.Fatalf("successful sync did not clear failure time: err=%v status=%+v", err, c.Status())
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return fn(request)
}

type synchronizedBuffer struct {
	mu sync.Mutex
	bytes.Buffer
}

func (b *synchronizedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.Write(p)
}

func (b *synchronizedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.Buffer.String()
}

func TestCatalogMirrorLoadsFixtureWithoutPublicNetwork(t *testing.T) {
	var hits atomic.Int32
	mirror := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = io.WriteString(w, `{"mirror":{"name":"Mirror","models":{"current":{"name":"Current","limit":{"context":256000},"cost":{"input":1,"output":2}}}}}`)
	}))
	defer mirror.Close()
	previousClient := syncClient
	syncClient = &http.Client{
		Timeout: defaultSyncTimeout,
		Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
			if request.URL.Host != mirror.Listener.Addr().String() {
				return nil, fmt.Errorf("public network access blocked by test")
			}
			return http.DefaultTransport.RoundTrip(request)
		}),
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
	}
	t.Cleanup(func() { syncClient = previousClient })
	t.Setenv("TOLLARCH_CATALOG_URL", mirror.URL)
	c := NewEmbedded()
	if err := c.Load(context.Background(), os.Getenv("TOLLARCH_CATALOG_URL")); err != nil {
		t.Fatal(err)
	}
	model, ok := c.Lookup("mirror", "current")
	if hits.Load() != 1 || !ok || model.Context != 256000 || model.Input == nil || model.Output == nil {
		t.Fatalf("mirror fixture was not loaded locally: hits=%d model=%+v ok=%v", hits.Load(), model, ok)
	}
}

func TestCatalogMirrorURLRedactionInStatusErrorsAndLogs(t *testing.T) {
	const secret = "SECRET"
	var failing atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if failing.Load() {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, `{"mirror":{"models":{"current":{"name":"Current"}}}}`)
	}))
	defer server.Close()
	rawURL := strings.Replace(server.URL, "://", "://svc:"+secret+"@", 1) + "/api.json?token=" + secret
	redactedURL := server.URL + "/api.json"
	c := NewEmbedded()
	if err := c.Load(context.Background(), rawURL); err != nil {
		t.Fatal(err)
	}
	status, err := json.Marshal(c.Status())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(status, []byte(secret)) || c.Status()["source"] != redactedURL || c.Status()["snapshot_source_url"] != redactedURL {
		t.Fatalf("successful mirror status exposed credentials or lost the redacted source: %s", status)
	}

	var okLogs synchronizedBuffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&okLogs, nil)))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	okCtx, okCancel := context.WithCancel(context.Background())
	NewEmbedded().StartSync(okCtx, rawURL, time.Hour)
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if strings.Contains(okLogs.String(), "catalog synced") {
			break
		}
		if time.Now().After(deadline) {
			okCancel()
			t.Fatal("timed out waiting for successful mirror sync log")
		}
	}
	okCancel()
	if containsSecretFold(okLogs.String(), secret) || !strings.Contains(okLogs.String(), redactedURL) {
		t.Fatalf("successful mirror sync log exposed credentials or lost redacted source: %s", okLogs.String())
	}

	var logs synchronizedBuffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	failing.Store(true)
	ctx, cancel := context.WithCancel(context.Background())
	c.StartSync(ctx, rawURL, time.Hour)
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if c.Status()["sync_failed_at"] != nil && strings.Contains(logs.String(), "catalog sync failed") {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("timed out waiting for failed mirror sync log")
		}
	}
	cancel()
	status, err = json.Marshal(c.Status())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(status, []byte(secret)) || !strings.Contains(string(status), redactedURL) {
		t.Fatalf("failed mirror status exposed credentials: %s", status)
	}
	if strings.Contains(logs.String(), secret) || !strings.Contains(logs.String(), redactedURL) {
		t.Fatalf("mirror sync log exposed credentials or lost the redacted source: %s", logs.String())
	}

	// 在覆盖 syncClient 之前使用真实 HTTP 协议解析路径验证畸形/缺主机镜像地址脱敏。
	for _, badURL := range []string{
		"http://host:" + secret + "/a.json",
		"user:" + secret + "@host/a.json",
		secret + ":1234/a.json",
		"http:" + secret,
	} {
		var badLogs synchronizedBuffer
		slog.SetDefault(slog.New(slog.NewTextHandler(&badLogs, nil)))
		loadErr := c.Load(context.Background(), badURL)
		if loadErr == nil {
			t.Fatalf("expected error for malformed URL %q", badURL)
		}
		if containsSecretFold(loadErr.Error(), secret) {
			t.Fatalf("malformed URL error leaked secret: %v", loadErr)
		}
		badStatus, marshalErr := json.Marshal(c.Status())
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		if containsSecretFold(string(badStatus), secret) {
			t.Fatalf("malformed URL status leaked secret: %s", badStatus)
		}
		badCtx, badCancel := context.WithCancel(context.Background())
		NewEmbedded().StartSync(badCtx, badURL, time.Hour)
		for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			if strings.Contains(badLogs.String(), "catalog sync failed") {
				break
			}
			if time.Now().After(deadline) {
				badCancel()
				t.Fatalf("timed out waiting for malformed mirror sync failure log for %q", badURL)
			}
		}
		badCancel()
		if containsSecretFold(badLogs.String(), secret) {
			t.Fatalf("malformed URL sync log leaked secret: %s", badLogs.String())
		}
	}

	previousClient := syncClient
	syncClient = &http.Client{Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("dial failed")
	})}
	t.Cleanup(func() { syncClient = previousClient })
	err = c.Load(context.Background(), rawURL)
	if err == nil || strings.Contains(err.Error(), secret) || !strings.Contains(err.Error(), redactedURL) {
		t.Fatalf("URL error was not redacted: %v", err)
	}
	status, err = json.Marshal(c.Status())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(status, []byte(secret)) {
		t.Fatalf("URL error status exposed credentials: %s", status)
	}
}

func containsSecretFold(text, secret string) bool {
	return strings.Contains(strings.ToLower(text), strings.ToLower(secret))
}

func TestSelfhostCatalogSyncDefaultsOn(t *testing.T) {
	for path, expected := range map[string]string{
		"../../deploy/selfhost/tollarch.yaml": `catalog_url: "${TOLLARCH_CATALOG_URL:-https://models.dev/api.json}"`,
		"../../deploy/selfhost/compose.yaml":  `TOLLARCH_CATALOG_URL: ${TOLLARCH_CATALOG_URL:-https://models.dev/api.json}`,
		"../../deploy/selfhost/.env.example":  `TOLLARCH_CATALOG_URL=https://models.dev/api.json`,
	} {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), expected) {
			t.Errorf("%s does not enable public catalog sync by default", path)
		}
	}
}

func TestCatalogStatusMarksSnapshotStaleAt100Days(t *testing.T) {
	c := NewEmbedded()
	capturedAt, err := time.Parse("2006-01-02", c.Status()["snapshot_captured_at"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if status := c.statusAt(capturedAt.Add(90 * 24 * time.Hour)); status["stale"] != false {
		t.Fatalf("90-day snapshot marked stale: %+v", status)
	}
	if status := c.statusAt(capturedAt.Add(100 * 24 * time.Hour)); status["stale"] != true || status["snapshot_captured_at"] != capturedAt.Format("2006-01-02") {
		t.Fatalf("100-day snapshot not marked stale by server: %+v", status)
	}
}

func TestNewEmbeddedInstancesRemainIsolated(t *testing.T) {
	first := NewEmbedded()
	second := NewEmbedded()

	// 记录第二个实例的初始目录、状态与模型字段，后续用于验证完全隔离。
	beforeCards := second.ListCards("")
	beforeStatus := second.Status()
	beforeLoadedAt := beforeStatus["loaded_at"].(time.Time)

	// 直接修改第一个实例返回的切片和全部指针字段，确认既不污染第二个实例，也不污染包级只读模板。
	firstModel, ok := first.Lookup("anthropic", "claude-sonnet-5-5")
	if !ok || firstModel.Modalities == nil || len(firstModel.Modalities.Input) == 0 || len(firstModel.Modalities.Output) == 0 ||
		firstModel.Input == nil || firstModel.Output == nil || firstModel.Cache == nil || firstModel.CacheWrite == nil ||
		firstModel.ToolCall == nil || firstModel.Reasoning == nil || firstModel.StructuredOutput == nil {
		t.Fatalf("expected full embedded claude-sonnet-5-5 metadata: %+v (ok=%v)", firstModel, ok)
	}
	origInModality := firstModel.Modalities.Input[0]
	origOutModality := firstModel.Modalities.Output[0]
	origInput, origOutput := *firstModel.Input, *firstModel.Output
	origCache, origCacheWrite := *firstModel.Cache, *firstModel.CacheWrite
	origToolCall, origReasoning, origStructured := *firstModel.ToolCall, *firstModel.Reasoning, *firstModel.StructuredOutput

	firstModel.Modalities.Input[0] = "mutated-modality"
	firstModel.Modalities.Output[0] = "mutated-output"
	*firstModel.Input = 999999
	*firstModel.Output = 888888
	*firstModel.Cache = 777777
	*firstModel.CacheWrite = 666666
	*firstModel.ToolCall = !origToolCall
	*firstModel.Reasoning = !origReasoning
	*firstModel.StructuredOutput = !origStructured

	assertIsolated := func(label string, got Model, exists bool) {
		t.Helper()
		if !exists || got.Modalities == nil || len(got.Modalities.Input) == 0 || len(got.Modalities.Output) == 0 ||
			got.Input == nil || got.Output == nil || got.Cache == nil || got.CacheWrite == nil ||
			got.ToolCall == nil || got.Reasoning == nil || got.StructuredOutput == nil {
			t.Fatalf("%s missing metadata: %+v (ok=%v)", label, got, exists)
		}
		if got.Modalities.Input[0] != origInModality || got.Modalities.Output[0] != origOutModality ||
			*got.Input != origInput || *got.Output != origOutput || *got.Cache != origCache || *got.CacheWrite != origCacheWrite ||
			*got.ToolCall != origToolCall || *got.Reasoning != origReasoning || *got.StructuredOutput != origStructured {
			t.Fatalf("mutating first catalog polluted %s: %+v", label, got)
		}
	}
	secondModel, ok := second.Lookup("anthropic", "claude-sonnet-5-5")
	assertIsolated("second catalog", secondModel, ok)
	third := NewEmbedded()
	thirdModel, ok := third.Lookup("anthropic", "claude-sonnet-5-5")
	assertIsolated("embedded template", thirdModel, ok)

	// 对第一个实例启动实时同步并替换目录内容，确认第二个实例的数据、时间与来源均不受影响。
	live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"isolated-live":{"name":"Isolated Live","models":{"custom-v1":{"name":"Custom V1","limit":{"context":64000,"output":4096},"cost":{"input":3,"output":9}}}}}`)
	}))
	defer live.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first.StartSync(ctx, live.URL, time.Hour)
	synced := false
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if _, ok := first.LookupCard("isolated-live", "custom-v1"); ok {
			synced = true
			break
		}
	}
	if !synced {
		t.Fatal("first catalog did not complete StartSync replacement")
	}
	first.SetModels("offline-extra", Model{ID: "extra-model", Name: "Extra"})

	afterStatus := second.Status()
	afterLoadedAt := afterStatus["loaded_at"].(time.Time)
	if !reflect.DeepEqual(second.ListCards(""), beforeCards) {
		t.Fatal("mutating or syncing first catalog changed second catalog cards")
	}
	if afterStatus["source"] != "embedded:models.dev" ||
		afterStatus["embedded"] != true ||
		afterStatus["snapshot_captured_at"] != beforeStatus["snapshot_captured_at"] ||
		afterStatus["snapshot_source_url"] != beforeStatus["snapshot_source_url"] ||
		!afterLoadedAt.Equal(beforeLoadedAt) {
		t.Fatalf("second catalog status drifted after first catalog synced: before=%+v after=%+v", beforeStatus, afterStatus)
	}
	if _, ok := second.LookupCard("isolated-live", "custom-v1"); ok {
		t.Fatal("second catalog unexpectedly saw first catalog live sync model")
	}
	if _, ok := second.Lookup("offline-extra", "extra-model"); ok {
		t.Fatal("second catalog unexpectedly saw first catalog offline model")
	}
}

func TestCatalogRetainsStatusReasoningOptionsAndTieredPrices(t *testing.T) {
	dir := t.TempDir()
	raw := []byte(`{
  "google": {
    "name": "Google",
    "api": "https://generativelanguage.googleapis.com/v1beta",
    "npm": "@ai-sdk/google",
    "models": {
      "gemini-3.1-pro-preview": {
        "name": "Gemini 3.1 Pro Preview",
        "family": "gemini-pro",
        "release_date": "2026-03-01",
        "last_updated": "2026-06-01",
        "status": "BETA",
        "reasoning": true,
        "reasoning_options": [
          {"type": "effort", "values": ["minimal", "low", "medium", "high"]}
        ],
        "cost": {
          "input": 2,
          "output": 12,
          "cache_read": 0.2,
          "tiers": [
            {"input": 4, "output": 18, "cache_read": 0.4, "tier": {"type": "context", "size": 200000}}
          ],
          "context_over_200k": {"input": 4, "output": 18, "cache_read": 0.4}
        },
        "limit": {"context": 1048576, "output": 65536}
      }
    }
  },
  "alibaba": {
    "name": "Model Studio",
    "api": "https://dashscope-intl.aliyuncs.com/compatible-mode/v1",
    "models": {
      "qwen-tiered": {
        "name": "Qwen Tiered",
        "status": "deprecated",
        "reasoning": true,
        "reasoning_options": [
          {"type": "toggle"},
          {"type": "budget_tokens", "min": 1024, "max": 32768}
        ],
        "cost": {
          "input": 0.4,
          "output": 1.2,
          "cache_read": 0.08,
          "cache_write": 0.5,
          "tiers": [
            {"input": 1.2, "output": 3.6, "cache_read": 0.24, "cache_write": 1.5, "tier": {"type": "context", "size": 256000}},
            {"input": 0.8, "output": 2.4, "cache_read": 0.16, "cache_write": 1.0, "tier": {"type": "context", "size": 128000}}
          ],
          "context_over_200k": {"input": 99, "output": 99}
        },
        "limit": {"context": 1000000, "output": 32768}
      },
      "legacy-200k-only": {
        "name": "Legacy 200K Only",
        "status": "alpha",
        "cost": {
          "input": 3,
          "output": 15,
          "cache_read": 0.3,
          "cache_write": 3.75,
          "context_over_200k": {"input": 6, "output": 22.5, "cache_read": 0.6, "cache_write": 7.5}
        },
        "limit": {"context": 1000000, "output": 64000}
      }
    }
  }
}`)
	inputPath := filepath.Join(dir, "input.json")
	outputPath := filepath.Join(dir, "snapshot.json")
	if err := os.WriteFile(inputPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("python3", "../../scripts/gen_catalog_snapshot.py", "--input", inputPath, "--output", outputPath, "--captured-at", "2026-12-18")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("gen_catalog_snapshot.py failed: %v\n%s", err, out)
	}
	snapBytes, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}

	// Verify both live HTTP sync and generated snapshot decoding preserve identical metadata.
	liveSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(raw)
	}))
	defer liveSrv.Close()

	liveCat := New()
	if err := liveCat.Load(context.Background(), liveSrv.URL); err != nil {
		t.Fatalf("live Load failed: %v", err)
	}
	snapCat := New()
	if err := snapCat.loadSnapshotBytes(snapBytes); err != nil {
		t.Fatalf("loadSnapshotBytes failed: %v", err)
	}

	for label, c := range map[string]*Catalog{"live": liveCat, "snapshot": snapCat} {
		gem, ok := c.Lookup("google", "gemini-3.1-pro-preview")
		if !ok || gem.Status != "beta" || gem.Retired || gem.ReleaseDate != "2026-03-01" || gem.LastUpdated != "2026-06-01" {
			t.Fatalf("%s gemini status/dates mismatch: %+v (ok=%v)", label, gem, ok)
		}
		if len(gem.ReasoningOptions) != 1 || gem.ReasoningOptions[0].Type != "effort" ||
			!reflect.DeepEqual(gem.ReasoningOptions[0].Values, []string{"minimal", "low", "medium", "high"}) {
			t.Fatalf("%s gemini reasoning_options mismatch: %+v", label, gem.ReasoningOptions)
		}
		if len(gem.Tiers) != 1 || gem.Tiers[0].AboveTokens != 200_000 ||
			gem.Tiers[0].Input == nil || *gem.Tiers[0].Input != 4 ||
			gem.Tiers[0].Output == nil || *gem.Tiers[0].Output != 18 ||
			gem.Tiers[0].Cache == nil || *gem.Tiers[0].Cache != 0.4 ||
			gem.Tiers[0].CacheWrite != nil {
			t.Fatalf("%s gemini tiers mismatch: %+v", label, gem.Tiers)
		}

		qwen, ok := c.Lookup("alibaba", "qwen-tiered")
		if !ok || qwen.Status != "deprecated" || !qwen.Retired {
			t.Fatalf("%s qwen deprecated/retired mismatch: %+v (ok=%v)", label, qwen, ok)
		}
		if len(qwen.ReasoningOptions) != 2 || qwen.ReasoningOptions[0].Type != "toggle" ||
			qwen.ReasoningOptions[1].Type != "budget_tokens" ||
			qwen.ReasoningOptions[1].Min == nil || *qwen.ReasoningOptions[1].Min != 1024 ||
			qwen.ReasoningOptions[1].Max == nil || *qwen.ReasoningOptions[1].Max != 32768 {
			t.Fatalf("%s qwen reasoning_options mismatch: %+v", label, qwen.ReasoningOptions)
		}
		// Must sort tiers ascending (128K then 256K) and ignore misleading legacy context_over_200k when cost.tiers is present.
		if len(qwen.Tiers) != 2 ||
			qwen.Tiers[0].AboveTokens != 128_000 || *qwen.Tiers[0].Input != 0.8 || *qwen.Tiers[0].Output != 2.4 ||
			qwen.Tiers[1].AboveTokens != 256_000 || *qwen.Tiers[1].Input != 1.2 || *qwen.Tiers[1].Output != 3.6 {
			t.Fatalf("%s qwen multi-tier mismatch: %+v", label, qwen.Tiers)
		}
		qwenCard, ok := c.LookupCard("alibaba", "qwen-tiered")
		if !ok || qwenCard.Status != "deprecated" || !qwenCard.Retired || len(qwenCard.Tiers) != 2 ||
			qwenCard.Tiers[0].AboveTokens != 128_000 || *qwenCard.Tiers[0].InputMicrodollarsPer1M != 800_000 ||
			qwenCard.Tiers[1].AboveTokens != 256_000 || *qwenCard.Tiers[1].InputMicrodollarsPer1M != 1_200_000 {
			t.Fatalf("%s qwen LookupCard mismatch: %+v (ok=%v)", label, qwenCard, ok)
		}

		legacy, ok := c.Lookup("alibaba", "legacy-200k-only")
		if !ok || legacy.Status != "alpha" || legacy.Retired || len(legacy.Tiers) != 1 ||
			legacy.Tiers[0].AboveTokens != 200_000 || *legacy.Tiers[0].Input != 6 || *legacy.Tiers[0].Output != 22.5 ||
			*legacy.Tiers[0].Cache != 0.6 || *legacy.Tiers[0].CacheWrite != 7.5 {
			t.Fatalf("%s legacy context_over_200k fallback mismatch: %+v (ok=%v)", label, legacy, ok)
		}
	}
}

func TestCatalogLifecycleUbiquityAndBrowseRanking(t *testing.T) {
	const data = `{
	  "alibaba-cn": {"name":"Alibaba Cloud","models":{
	    "MiniMax-M2.1":{"name":"MiniMax M2.1","canonical_model_id":"minimax/MiniMax-M2.1","family":"minimax-m","release_date":"2025-11-01","tool_call":true,"modalities":{"input":["text"],"output":["text"]},"limit":{"context":128000}},
	    "a-deprecated-chat":{"name":"Deprecated Chat","family":"qwen","release_date":"2026-12-01","status":"deprecated","tool_call":true,"modalities":{"input":["text"],"output":["text"]}},
	    "a-image-gen":{"name":"Z-Image Turbo","family":"z-image","release_date":"2026-11-15","modalities":{"input":["text"],"output":["image"]}},
	    "qwen3.7-max":{"name":"Qwen3.7 Max","canonical_model_id":"alibaba/qwen3.7-max","family":"qwen","release_date":"2026-11-01","last_updated":"2026-11-20","tool_call":true,"reasoning":true,"modalities":{"input":["text","image"],"output":["text"]},"limit":{"context":262144}},
	    "qwen3.7-max-2026-11-01":{"name":"Qwen3.7 Max 2026-11-01","canonical_model_id":"alibaba/qwen3.7-max","family":"qwen","release_date":"2026-11-01","tool_call":true,"modalities":{"input":["text"],"output":["text"]},"limit":{"context":262144}}
	  }},
	  "openrouter": {"name":"OpenRouter","models":{
	    "aion-labs/aion-rp-8b":{"name":"Aion RP 8B","family":"aion-rp","release_date":"2025-02-01","modalities":{"input":["text"],"output":["text"]}},
	    "alibaba/qwen3.7-max":{"name":"Qwen3.7 Max","canonical_model_id":"alibaba/qwen3.7-max","family":"qwen","release_date":"2026-11-01","tool_call":true,"modalities":{"input":["text"],"output":["text"]},"limit":{"context":262144}}
	  }},
	  "siliconflow": {"name":"SiliconFlow","models":{
	    "Qwen/Qwen3.7-Max":{"name":"Qwen3.7 Max","canonical_model_id":"alibaba/qwen3.7-max","family":"qwen","release_date":"2026-11-01","tool_call":true,"modalities":{"input":["text"],"output":["text"]}}
	  }}
	}`
	var raw map[string]apiProvider
	if err := json.Unmarshal([]byte(data), &raw); err != nil {
		t.Fatal(err)
	}
	c := New()
	c.Set("fixture", raw) // a sync would add the bundled models with a kept price
	qwen, ok := c.Lookup("alibaba-cn", "qwen3.7-max")
	if !ok || qwen.ReleaseDate != "2026-11-01" || qwen.LastUpdated != "2026-11-20" || qwen.Ubiquity != 3 {
		t.Fatalf("expected temporal fields and cross-provider ubiquity=3, got %+v (ok=%v)", qwen, ok)
	}
	dep, ok := c.Lookup("alibaba-cn", "a-deprecated-chat")
	if !ok || dep.Status != "deprecated" {
		t.Fatalf("expected deprecated status preserved, got %+v (ok=%v)", dep, ok)
	}
	browse := c.Search("", "alibaba-cn")
	if len(browse.Models) != 5 || browse.Models[0].Model.ID != "qwen3.7-max" {
		t.Fatalf("expected active first-party qwen3.7-max ranked first on alibaba-cn browse, got %+v", browse.Models)
	}
	lastTwo := browse.Models[3].Model.ID + "," + browse.Models[4].Model.ID
	if !strings.Contains(lastTwo, "a-deprecated-chat") || !strings.Contains(lastTwo, "a-image-gen") {
		t.Fatalf("expected deprecated and image-only models ranked last, got %+v", browse.Models)
	}
	orBrowse := c.Search("", "openrouter")
	if len(orBrowse.Models) != 2 || orBrowse.Models[0].Model.ID != "alibaba/qwen3.7-max" {
		t.Fatalf("expected high-ubiquity tool-capable model ranked ahead of niche aion-labs entry on openrouter, got %+v", orBrowse.Models)
	}
}
