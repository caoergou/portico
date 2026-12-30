package provider

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestSanitizeEndpointBaseURL(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"https://api.relay.example/v1/chat/completions", "https://api.relay.example/v1"},
		{"https://api.relay.example/chat/completions/", "https://api.relay.example"},
		{"https://dashscope.aliyuncs.com/compatible-mode/v1/chat/completions", "https://dashscope.aliyuncs.com/compatible-mode/v1"},
		{"https://dashscope.aliyuncs.com/apps/anthropic/v1/messages", "https://dashscope.aliyuncs.com/apps/anthropic"},
		{"https://api.anthropic.com/v1/messages", "https://api.anthropic.com"},
		{"https://api.openai.com/v1/responses", "https://api.openai.com/v1"},
		{"https://api.relay.example/v1/models", "https://api.relay.example/v1"},
		{"https://api.relay.example/v1/decisions", "https://api.relay.example/v1"},
		{"https://{workspace}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/", "https://{workspace}.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"},
		{"https://api.relay.example/v1?foo=bar", "https://api.relay.example/v1?foo=bar"},
	}
	for _, tc := range cases {
		if got := SanitizeEndpointBaseURL(tc.in); got != tc.want {
			t.Errorf("SanitizeEndpointBaseURL(%q) = %q; want %q", tc.in, got, tc.want)
		}
	}
}

func TestBailianPublicAndCodingPlanRegionsAndVolcengineCodingPlan(t *testing.T) {
	cases := []struct {
		id, base, wantSupplier, wantCatalog string
	}{
		{"qwen", "https://dashscope.aliyuncs.com/compatible-mode/v1", "qwen", "alibaba-cn"},
		{"qwen", "https://dashscope.aliyuncs.com/apps/anthropic", "qwen", "alibaba-cn"},
		{"qwen", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", "qwen", "alibaba"},
		{"qwen", "https://coding.dashscope.aliyuncs.com/v1", "qwen", "alibaba-coding-plan-cn"},
		{"qwen", "https://coding-intl.dashscope.aliyuncs.com/v1", "qwen", "alibaba-coding-plan"},
		{"volcengine", "https://ark.cn-beijing.volces.com/api/coding/v3", "volcengine", "volcengine-coding-plan"},
		{"volcengine", "https://ark.cn-beijing.volces.com/api/v3", "volcengine", "volcengine"},
	}
	for _, tc := range cases {
		gotSupplier, gotCat := IdentifyEndpoint(tc.base)
		if gotSupplier != tc.wantSupplier || gotCat != tc.wantCatalog {
			t.Errorf("IdentifyEndpoint(%q) = (%q, %q); want (%q, %q)", tc.base, gotSupplier, gotCat, tc.wantSupplier, tc.wantCatalog)
		}
		ids := CatalogIDs(tc.id, tc.base)
		if len(ids) == 0 || ids[0] != tc.wantCatalog {
			t.Errorf("CatalogIDs(%q, %q) = %v; want first=%q", tc.id, tc.base, ids, tc.wantCatalog)
		}
	}

	// Public Bailian /compatible-mode/v1/models uses standard compatibleDirectory listing
	list, err := ListModelsWithCredential(context.Background(), "qwen", "direct", "bailian-key", "https://dashscope.aliyuncs.com/compatible-mode/v1", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://dashscope.aliyuncs.com/compatible-mode/v1/models" || r.Header.Get("Authorization") != "Bearer bailian-key" {
			t.Fatalf("unexpected public Bailian catalog request: %s", r.URL)
		}
		return catalogResponse(http.StatusOK, `{"data":[{"id":"qwen-plus-latest"},{"id":"deepseek-v4.1-flash-1214"}]}`), nil
	})
	if err != nil || !slices.Equal(list.Models, []string{"qwen-plus-latest", "deepseek-v4.1-flash-1214"}) {
		t.Fatalf("public Bailian list failed: %+v, err=%v", list, err)
	}
}

func TestDeepDiscoveryAnthropicPaginationGeminiCardsAndRelayProbers(t *testing.T) {
	// 1. Anthropic multi-page after_id cursor pagination + display_name extraction
	pages := 0
	anthList, err := ListModelsWithCredential(context.Background(), "anthropic", "direct", "anth-key", "", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		pages++
		after := r.URL.Query().Get("after_id")
		if pages == 1 && after == "" {
			return catalogResponse(http.StatusOK, `{"data":[{"id":"claude-sonnet-5-5","display_name":"Claude Sonnet 5.5"}],"has_more":true,"last_id":"claude-sonnet-5-5"}`), nil
		}
		if pages == 2 && after == "claude-sonnet-5-5" {
			return catalogResponse(http.StatusOK, `{"data":[{"id":"claude-haiku-4-5","display_name":"Claude Haiku 4.5"}],"has_more":false,"last_id":"claude-haiku-4-5"}`), nil
		}
		t.Fatalf("unexpected anthropic page=%d after_id=%q", pages, after)
		return nil, nil
	})
	if err != nil || pages != 2 || len(anthList.Models) != 2 || anthList.Truncated || anthList.Cards["claude-sonnet-5-5"].Name != "Claude Sonnet 5.5" {
		t.Fatalf("anthropic multi-page discovery mismatch: pages=%d list=%+v err=%v", pages, anthList, err)
	}

	// 2. Gemini /v1beta/models native token limits & thinking flag extraction
	gemList, err := ListModelsWithCredential(context.Background(), "gemini", "direct", "gem-key", geminiNativeBase, func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
		return catalogResponse(http.StatusOK, `{"models":[{"name":"models/gemini-2.5-pro","displayName":"Gemini 2.5 Pro","inputTokenLimit":1048576,"outputTokenLimit":65536,"thinking":true,"supportedGenerationMethods":["generateContent"]}]}`), nil
	})
	if err != nil || gemList.Cards["gemini-2.5-pro"].Context != 1048576 || gemList.Cards["gemini-2.5-pro"].MaxOutput != 65536 || gemList.Cards["gemini-2.5-pro"].Reasoning == nil || !*gemList.Cards["gemini-2.5-pro"].Reasoning {
		t.Fatalf("gemini native card metadata missing: %+v err=%v", gemList, err)
	}

	// 3. New-API relay dialect prober (triggered by supported_endpoint_types, zero extra calls otherwise)
	newAPICalls := 0
	relayList, err := ListModelsWithCredential(context.Background(), "custom-newapi", "direct", "relay-key", "https://relay.example/v1/chat/completions", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		newAPICalls++
		switch r.URL.Path {
		case "/v1/models":
			return catalogResponse(http.StatusOK, `{"data":[{"id":"[特价]claude-sonnet-5-5","max_model_len":200000,"supported_endpoint_types":["openai","anthropic"]}]}`), nil
		case "/api/pricing":
			return catalogResponse(http.StatusOK, `{"data":[{"model_name":"[特价]claude-sonnet-5-5","quota_type":0,"model_ratio":1.5,"completion_ratio":5.0}]}`), nil
		default:
			t.Fatalf("unexpected New-API probe path: %s", r.URL.Path)
			return nil, nil
		}
	})
	if err != nil || newAPICalls != 2 {
		t.Fatalf("New-API discovery failed: calls=%d err=%v", newAPICalls, err)
	}
	rc := relayList.Cards["[特价]claude-sonnet-5-5"]
	if rc.Context != 200000 || rc.SuggestedInputMicrosPer1M == nil || *rc.SuggestedInputMicrosPer1M != 3_000_000 || rc.SuggestedOutputMicrosPer1M == nil || *rc.SuggestedOutputMicrosPer1M != 15_000_000 {
		t.Fatalf("unexpected New-API sniffed card: %+v", rc)
	}

	// 4. LiteLLM dialect prober (triggered by x-litellm-version header)
	liteList, err := ListModelsWithCredential(context.Background(), "custom-litellm", "direct", "lite-key", "https://litellm.example/v1", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/models":
			resp := catalogResponse(http.StatusOK, `{"data":[{"id":"bedrock-claude"}]}`)
			resp.Header = http.Header{"X-Litellm-Version": []string{"1.65.0"}}
			return resp, nil
		case "/v1/model/info":
			return catalogResponse(http.StatusOK, `{"data":[{"model_name":"bedrock-claude","model_info":{"max_input_tokens":200000,"max_output_tokens":16384,"input_cost_per_token":0.000003,"output_cost_per_token":0.000015,"supports_function_calling":true,"supports_reasoning":true}}]}`), nil
		default:
			t.Fatalf("unexpected LiteLLM path: %s", r.URL.Path)
			return nil, nil
		}
	})
	if err != nil {
		t.Fatalf("LiteLLM discovery failed: %v", err)
	}
	lc := liteList.Cards["bedrock-claude"]
	if lc.Context != 200000 || lc.MaxOutput != 16384 || lc.ToolCall == nil || !*lc.ToolCall || lc.SuggestedInputMicrosPer1M == nil || *lc.SuggestedInputMicrosPer1M != 3_000_000 {
		t.Fatalf("unexpected LiteLLM sniffed card: %+v", lc)
	}

	// 5. Ollama local engine prober (triggered by owned_by="library")
	ollamaList, err := ListModelsWithCredential(context.Background(), "custom-ollama", "direct", "", "http://127.0.0.1:11434/v1", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/v1/models":
			return catalogResponse(http.StatusOK, `{"data":[{"id":"qwen3:32b","owned_by":"library"}]}`), nil
		case "/api/show":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), "qwen3:32b") {
				t.Fatalf("unexpected /api/show body: %s", string(body))
			}
			return catalogResponse(http.StatusOK, `{"model_info":{"qwen3.context_length":131072},"capabilities":["completion","tools","thinking"]}`), nil
		default:
			t.Fatalf("unexpected Ollama path: %s", r.URL.Path)
			return nil, nil
		}
	})
	if err != nil {
		t.Fatalf("Ollama discovery failed: %v", err)
	}
	oc := ollamaList.Cards["qwen3:32b"]
	if oc.Context != 131072 || oc.ToolCall == nil || !*oc.ToolCall || oc.Reasoning == nil || !*oc.Reasoning {
		t.Fatalf("unexpected Ollama sniffed card: %+v", oc)
	}
}
