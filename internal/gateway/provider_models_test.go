package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/seal"
)

func TestAdminProviderModelsNeedsConfiguredAccount(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_CHANNEL_KEY_DEEPSEEK", "")
	path := "/admin/api/provider-models/deepseek"
	for _, tt := range []struct {
		key     string
		payload any
		code    int
		message string
	}{
		{"kb", map[string]any{}, 403, ""},
		{"ka", map[string]any{}, 400, "TOLLARCH_CHANNEL_KEY_DEEPSEEK"},
		{"ka", map[string]any{"proxy": "direct"}, 400, "TOLLARCH_CHANNEL_KEY_DEEPSEEK"},
		{"ka", map[string]any{"proxy": "MISSING_CATALOG_TEST"}, 400, "connection profile"},
		{"ka", map[string]any{"base_url": "https://example.invalid"}, 400, "TOLLARCH_CHANNEL_KEY_DEEPSEEK"},
		{"ka", map[string]any{"credential_env": "OTHER_KEY"}, 400, "JSON object"},
		{"ka", nil, 400, "JSON object"},
	} {
		code, _, raw := e.do("POST", path, tt.key, tt.payload)
		if code != tt.code || !strings.Contains(raw, tt.message) {
			t.Errorf("%s catalog: %d %s", tt.key, code, raw)
		}
	}
	if channels := e.g.channels.snapshot(); len(channels) != 0 {
		t.Fatal("catalog lookup published a channel")
	}
	if rows := mustLedgerRecent(t, e.g.Ledger, "", 10); len(rows) != 0 {
		t.Fatalf("catalog lookup created inference rows: %+v", rows)
	}
}

func TestAdminSearchesLocalModelCatalog(t *testing.T) {
	e := setup(t)
	const path = "/admin/api/model-catalog?q=model-a&provider=directory-id"
	for _, tc := range []struct {
		key  string
		code int
	}{{"", 401}, {"kb", 403}, {"ka", 200}} {
		code, data, _ := e.do("GET", path, tc.key, nil)
		if code != tc.code {
			t.Errorf("expected %d for %q, got %d", tc.code, tc.key, code)
		}
		if code == 200 && (data["available"] != false || data["truncated"] != false || len(data["models"].([]any)) != 0) {
			t.Fatalf("unexpected result without a local snapshot: %+v", data)
		}
	}
	var loads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		loads.Add(1)
		io.WriteString(w, `{"directory-id":{"name":"Example Provider","api":"https://private-api.example/v1","env":["PRIVATE_KEY_NAME"],"models":{
		    "model-a":{"name":"Model A","canonical_model_id":"family/a","family":"A","tool_call":false,"modalities":{"input":["text"]},"cost":{"input":1.2},"limit":{"context":8000}}
		}}}`)
	}))
	defer srv.Close()
	if err := e.g.Catalog.Load(context.Background(), srv.URL); err != nil {
		t.Fatal(err)
	}
	code, _, raw := e.do("GET", path, "ka", nil)
	var result catalog.SearchResult
	if err := json.Unmarshal([]byte(raw), &result); err != nil || code != 200 || !result.Available || result.Truncated || len(result.Models) != 1 {
		t.Fatalf("unexpected directory response: %d %s", code, raw)
	}
	entry := result.Models[0]
	m := entry.Model
	if entry.ProviderID != "directory-id" || entry.ProviderName != "Example Provider" || m.ID != "model-a" || m.CanonicalID != "family/a" || m.Context != 8000 || m.ToolCall == nil || *m.ToolCall || m.Modalities == nil || m.Input == nil || *m.Input != 1.2 {
		t.Fatalf("missing directory metadata: %+v", entry)
	}
	if strings.Contains(raw, "private-api") || strings.Contains(raw, "PRIVATE_KEY_NAME") || strings.Contains(raw, srv.URL) {
		t.Fatal("directory response exposed provider connection metadata")
	}
	if loads.Load() != 1 || len(e.g.channels.snapshot()) != 0 || len(mustLedgerRecent(t, e.g.Ledger, "", 1)) != 0 {
		t.Fatal("search performed more than a local metadata lookup")
	}
	e.g.Cfg.Profile = "selfhost"
	if code, _, _ := e.do("GET", path, "ka", nil); code != 403 {
		t.Errorf("selfhost accepted admin integration key: HTTP %d", code)
	}
}

func TestAdminProviderModelsTransientAPIKeyProbeAndEnrichment(t *testing.T) {
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	t.Setenv("TOLLARCH_CHANNEL_KEY_DEEPSEEK", "")

	const probeKey = "test-w3a-probe-key-0001"
	var gotAuth string
	var gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"deepseek-reasoner"},{"id":"deepseek-chat"}]}`)
	}))
	defer srv.Close()

	code, _, raw := e.do("POST", "/admin/api/provider-models/deepseek", "ka", map[string]any{
		"proxy":    "direct",
		"api_key":  probeKey,
		"base_url": srv.URL,
	})
	if code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", code, raw)
	}
	if gotAuth != "Bearer "+probeKey || gotPath != "/v1/models" {
		t.Fatalf("unexpected upstream request: auth=%q path=%q", gotAuth, gotPath)
	}
	if strings.Contains(raw, probeKey) {
		t.Fatal("response echoed transient probe api_key")
	}

	var resp struct {
		Models     []string            `json:"models"`
		Truncated  bool                `json:"truncated"`
		ModelCards []providerModelCard `json:"model_cards"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Models) != 2 || len(resp.ModelCards) != 2 || resp.Truncated {
		t.Fatalf("unexpected response shape: %+v", resp)
	}
	reasoner := resp.ModelCards[0]
	if reasoner.ID != "deepseek-reasoner" || reasoner.Context == 0 || reasoner.Reasoning == nil || !*reasoner.Reasoning {
		t.Fatalf("expected deepseek-reasoner enriched metadata, got %+v", reasoner)
	}
	if reasoner.RecommendedProtocol != "openai-chat" {
		t.Fatalf("expected openai-chat protocol, got %q", reasoner.RecommendedProtocol)
	}
	if reasoner.CatalogRateCard == nil || reasoner.CatalogRateCard.InputMicrodollarsPer1M == nil || *reasoner.CatalogRateCard.InputMicrodollarsPer1M <= 0 {
		t.Fatalf("expected catalog_rate_card microdollars, got %+v", reasoner.CatalogRateCard)
	}
	if len(e.g.channels.snapshot()) != 0 || len(mustLedgerRecent(t, e.g.Ledger, "", 10)) != 0 {
		t.Fatal("live probe persisted channels or ledger rows")
	}
}

func TestAdminProviderModelsSavedVaultConnectionProbeAndOriginGuard(t *testing.T) {
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 1)
	}
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(key))

	const vaultSecret = "test-w3a-vault-secret-0002"
	var hits atomic.Int32
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"gpt-5.4"}]}`)
	}))
	defer srv.Close()

	saveCode, _, saveRaw := e.do("POST", "/admin/api/connections", "ka", map[string]any{
		"id":       "vault-openai",
		"name":     "Vault OpenAI",
		"base_url": srv.URL + "/v1",
		"proxy":    "direct",
		"api_key":  vaultSecret,
		"deployments": []map[string]any{
			{
				"id":             "vault-openai-gpt54",
				"name":           "GPT-5.4",
				"protocol":       "openai-responses",
				"public_model":   "gpt-5.4",
				"upstream_model": "gpt-5.4",
				"enabled":        false,
			},
		},
	})
	if saveCode != http.StatusCreated {
		t.Fatalf("create connection failed: %d %s", saveCode, saveRaw)
	}

	code, _, raw := e.do("POST", "/admin/api/provider-models/openai", "ka", map[string]any{
		"connection_id": "vault-openai",
		"base_url":      srv.URL + "/v1",
		"proxy":         "direct",
	})
	if code != http.StatusOK || gotAuth != "Bearer "+vaultSecret || hits.Load() != 1 {
		t.Fatalf("saved vault probe failed: code=%d hits=%d auth=%q raw=%s", code, hits.Load(), gotAuth, raw)
	}
	if strings.Contains(raw, vaultSecret) {
		t.Fatal("vault probe leaked secret in response")
	}

	// Origin mismatch must block before contacting upstream.
	mismatchCode, _, mismatchRaw := e.do("POST", "/admin/api/provider-models/openai", "ka", map[string]any{
		"connection_id": "vault-openai",
		"base_url":      "https://evil.example.invalid/v1",
		"proxy":         "direct",
	})
	if mismatchCode != http.StatusBadRequest || !strings.Contains(mismatchRaw, "origin") || hits.Load() != 1 {
		t.Fatalf("expected origin mismatch block, got code=%d hits=%d raw=%s", mismatchCode, hits.Load(), mismatchRaw)
	}
}

func TestAdminProviderModelsCatalogFallbackWhenNoLiveEndpoint(t *testing.T) {
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	code, _, raw := e.do("POST", "/admin/api/provider-models/qwen", "ka", map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("expected 200 catalog fallback for qwen, got %d: %s", code, raw)
	}
	var resp struct {
		Models     []string            `json:"models"`
		ModelCards []providerModelCard `json:"model_cards"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode fallback response: %v", err)
	}
	if len(resp.Models) == 0 || len(resp.ModelCards) != len(resp.Models) {
		t.Fatalf("expected embedded qwen catalog cards, got %+v", resp)
	}
}

func TestProviderModelsPrivateEgressCategory(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", "")
	const address = "http://10.20.30.40:8123/v1"
	const key = "catalog-fixture-secret"
	code, data, raw := e.do("POST", "/admin/api/provider-models/custom", "ka", map[string]string{"proxy": "direct", "base_url": address, "api_key": key})
	failure, _ := data["error"].(map[string]any)
	if code != 502 || failure["type"] != "egress_address_blocked" || strings.Contains(raw, "10.20.30.40") || strings.Contains(raw, key) {
		t.Fatalf("expected redacted private-egress category; status=%d, category=%v", code, failure["type"])
	}
}

// TestNativeProtocolListForWizard guards the native auto-fill metadata the
// account wizard expands each selected model into: every native protocol the
// supplier supports on the connection origin, with its origin-relative base
// path, sorted and origin-bound exactly like batch publish.
func TestNativeProtocolListForWizard(t *testing.T) {
	for _, tc := range []struct {
		name, provider, base string
		want                 []nativeProtocolBase
	}{
		{"qwen-beijing", "qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1",
			[]nativeProtocolBase{{"anthropic", "/apps/anthropic"}, {"openai-chat", ""}}},
		{"zhipu-standard", "zhipuai", "https://open.bigmodel.cn/api/paas/v4",
			[]nativeProtocolBase{{"anthropic", "/api/anthropic"}, {"openai-chat", ""}, {"openai-responses", "/api/v1"}}},
		{"custom-relay", "custom-relay", "https://relay.example.test/v1",
			[]nativeProtocolBase{{"openai-chat", ""}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := nativeProtocolList(tc.provider, tc.base)
			if len(got) != len(tc.want) {
				t.Fatalf("native protocols: %+v; want %+v", got, tc.want)
			}
			for i, want := range tc.want {
				if got[i] != want {
					t.Fatalf("native protocol[%d] = %+v; want %+v", i, got[i], want)
				}
			}
		})
	}
}

func TestBaseModelSearchBeforeLimit(t *testing.T) {
	e := setup(t)
	const path = "/admin/api/model-catalog?sort=newest&q="
	var models []catalog.Model
	for i := range 45 {
		models = append(models, catalog.Model{ID: "item-" + string(rune('A'+i)), ReleaseDate: "2024"})
	}
	e.g.Catalog.SetModels("alpha", models...)
	check := func(q, want string) {
		t.Helper()
		code, _, raw := e.do("GET", path+q, "ka", nil)
		var result catalog.SearchResult
		if json.Unmarshal([]byte(raw), &result) != nil || code != 200 || len(result.Models) == 0 || result.Models[0].Model.ID != want {
			t.Fatalf("query %q: expected %s first, status %d, %.200s", q, want, code, raw)
		}
		if q == "" && (!result.Truncated || len(result.Models) != 40) {
			t.Fatal("missing limit")
		}
	}
	check("", "item-A")
	e.g.Catalog.SetModels("zulu", catalog.Model{ID: "item-A-new", ReleaseDate: "2026-09"})
	check("", "item-A-new")
	check("item", "item-A-new")
	check("item-A", "item-A")
	check("zulu", "item-A-new")
	check("2026-09", "item-A-new")
}

func TestAdminSearchesModelCatalogByChineseMaker(t *testing.T) {
	e := setup(t)
	e.g.Catalog = catalog.NewEmbedded()
	fetch := func(query string) catalog.SearchResult {
		t.Helper()
		code, _, raw := e.do("GET", "/admin/api/model-catalog?"+query, "ka", nil)
		if code != http.StatusOK {
			t.Fatalf("GET ?%s: HTTP %d: %.200s", query, code, raw)
		}
		var result catalog.SearchResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil {
			t.Fatalf("GET ?%s: invalid JSON: %v", query, err)
		}
		return result
	}
	newest := fetch("sort=newest&q=" + url.QueryEscape("深度求索"))
	if len(newest.Models) < 15 || newest.Models[0].ProviderID != "deepseek" {
		t.Fatalf("newest 深度求索: got %d entries (first=%+v)", len(newest.Models), newest.Models[:min(1, len(newest.Models))])
	}
	openRouterDS := fetch("provider=openrouter&q=" + url.QueryEscape("深度求索"))
	if len(openRouterDS.Models) < 15 {
		t.Fatalf("openrouter 深度求索: got %d entries, expected reseller-only DeepSeek models", len(openRouterDS.Models))
	}
	aliTruncated := fetch("sort=newest&q=" + url.QueryEscape("阿里云"))
	if !aliTruncated.Truncated || len(aliTruncated.Models) != 40 {
		t.Fatalf("newest 阿里云: got %d (truncated=%v), want 40 truncated", len(aliTruncated.Models), aliTruncated.Truncated)
	}
	if empty := fetch("sort=newest&q=" + url.QueryEscape("不存在的厂商")); len(empty.Models) != 0 || empty.Truncated {
		t.Fatalf("unknown maker: got %d (truncated=%v), want 0", len(empty.Models), empty.Truncated)
	}
}
