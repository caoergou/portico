package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func newWaveBTestGateway(t *testing.T, cat *catalog.Catalog) (*Gateway, *httptest.Server) {
	t.Helper()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	cfg := &config.Config{
		Listen: ":0",
		Users: map[string]config.User{
			"admin": {Name: "Admin", Groups: []string{"admins"}},
			"alice": {Name: "Alice", Groups: []string{"eng"}},
		},
		Keys: []config.Key{
			{Key: "admin-key-wave-b", User: "admin", Name: "admin"},
			{Key: "alice-key-wave-b", User: "alice", Name: "alice"},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*"}},
		},
	}
	if cat == nil {
		cat = catalog.New()
	}
	dbPath := filepath.Join(t.TempDir(), "wave-b.db")
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })
	g := New(cfg, nil, ledger, cat)
	if err := g.Access.UseStore(dbPath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	if err := g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels: %v", err)
	}
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	return g, srv
}

func doWaveBJSON(t *testing.T, srv *httptest.Server, method, path, key string, body any) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, srv.URL+path, rdr)
	if err != nil {
		t.Fatalf("new req: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, out
}

func TestWaveB_DirectoryExportsSSOTMetadataAndNewPlatforms(t *testing.T) {
	_, srv := newWaveBTestGateway(t, nil)
	code, raw := doWaveBJSON(t, srv, http.MethodGet, "/admin/api/channels", "admin-key-wave-b", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels = %d: %s", code, raw)
	}
	var dir struct {
		Presets []struct {
			ID              string            `json:"id"`
			DisplayNames    map[string]string `json:"display_names"`
			Aliases         []string          `json:"aliases"`
			FirstPartyStems []string          `json:"first_party_stems"`
			Regions         []struct {
				Name               string            `json:"name"`
				DisplayNames       map[string]string `json:"display_names"`
				DefaultBillingMode string            `json:"default_billing_mode"`
			} `json:"regions"`
		} `json:"presets"`
	}
	if err := json.Unmarshal(raw, &dir); err != nil {
		t.Fatalf("unmarshal directory: %v", err)
	}
	byID := map[string]int{}
	for i, p := range dir.Presets {
		byID[p.ID] = i
		if p.DisplayNames["en"] == "" || p.DisplayNames["zh-CN"] == "" {
			t.Errorf("preset %s missing display_names: %+v", p.ID, p.DisplayNames)
		}
	}
	for _, wantID := range []string{"modelscope", "infiniai", "stepfun", "nvidia", "fireworks-ai", "cerebras", "cohere"} {
		if _, ok := byID[wantID]; !ok {
			t.Errorf("expected new platform preset %q in /admin/api/channels", wantID)
		}
	}
	step := dir.Presets[byID["stepfun"]]
	if step.DisplayNames["zh-CN"] != "阶跃星辰 StepFun" || !slices.Contains(step.FirstPartyStems, "step") {
		t.Fatalf("unexpected stepfun SSOT metadata: %+v", step)
	}
	foundSubPlan := false
	for _, r := range step.Regions {
		if r.Name == "Step Plan China" && r.DefaultBillingMode == "subscription_quota" {
			foundSubPlan = true
		}
	}
	if !foundSubPlan {
		t.Fatalf("expected Step Plan China region to export default_billing_mode=subscription_quota, got: %+v", step.Regions)
	}
}

func TestWaveB_BaseModelDecouplingPersistenceCapabilitiesAndWireHygiene(t *testing.T) {
	var mu sync.Mutex
	var seenUpstreamBody map[string]any
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var b map[string]any
		_ = json.Unmarshal(raw, &b)
		mu.Lock()
		seenUpstreamBody = b
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"OK"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":2,"total_tokens":12}}`))
	}))
	defer upstream.Close()

	cat := catalog.New()
	inCost, outCost := 0.5, 2.0
	reasoningTrue, toolsTrue := true, true
	cat.SetModels("custom-ark", catalog.Model{
		ID:          "deepseek-reasoner-strict",
		Name:        "DeepSeek Reasoner Strict",
		CanonicalID: "deepseek/deepseek-reasoner-strict",
		Context:     131072,
		MaxOutput:   32768,
		Reasoning:   &reasoningTrue,
		ToolCall:    &toolsTrue,
		ModelPrice:  catalog.ModelPrice{Input: &inCost, Output: &outCost},
		Description: "Custom reasoning base model.",
		WireConstraints: &catalog.WireConstraints{
			DisabledParams: []string{"temperature", "top_p"},
		},
	})

	g, srv := newWaveBTestGateway(t, cat)

	// 1. Create custom connection and publish opaque endpoint ID ep-20261220-ark bound to base_model deepseek-reasoner-strict.
	code, raw := doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections", "admin-key-wave-b", map[string]any{
		"id":             "ark-custom",
		"name":           "Ark Custom Endpoint",
		"provider":       "custom-ark",
		"base_url":       upstream.URL + "/v1",
		"proxy":          "direct",
		"api_key":        "sk-ark-test",
		"default_groups": []string{"eng"},
		"deployments":    []any{},
	})
	if code != http.StatusCreated {
		t.Fatalf("create connection = %d: %s", code, raw)
	}

	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections/ark-custom/publish", "admin-key-wave-b", map[string]any{
		"revision": 1,
		"probe":    true,
		"groups":   "inherit",
		"models": []map[string]any{
			{"upstream_model": "ep-20261220-ark", "base_model": "deepseek-reasoner-strict"},
		},
	})
	if code != http.StatusOK {
		t.Fatalf("publish with base_model = %d: %s", code, raw)
	}

	// 2. Reload channels from SQLite store to verify deployment_base_models persistence.
	if err := g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels reload: %v", err)
	}
	conns := g.listConnections()
	if len(conns) != 1 || len(conns[0].Deployments) != 1 || conns[0].Deployments[0].BaseModel != "deepseek-reasoner-strict" {
		t.Fatalf("expected persisted BaseModel=deepseek-reasoner-strict, got: %+v", conns)
	}

	// 3. Verify directory summary inherits Context, MaxOutput, Description, and WireConstraints from base_model.
	code, raw = doWaveBJSON(t, srv, http.MethodGet, "/admin/api/channels", "admin-key-wave-b", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels = %d", code)
	}
	var dir struct {
		Summaries map[string]struct {
			Context         int                      `json:"context"`
			MaxOutput       int                      `json:"max_output"`
			Description     string                   `json:"description"`
			WireConstraints *catalog.WireConstraints `json:"wire_constraints"`
		} `json:"model_summaries"`
	}
	if err := json.Unmarshal(raw, &dir); err != nil {
		t.Fatalf("unmarshal summaries: %v", err)
	}
	sum := dir.Summaries["ep-20261220-ark"]
	if sum.Context != 131072 || sum.MaxOutput != 32768 || sum.Description != "Custom reasoning base model." || sum.WireConstraints == nil {
		t.Fatalf("expected ep-20261220-ark summary to inherit base_model capabilities & wire constraints, got: %+v", sum)
	}

	// 4. Call /v1/chat/completions with temperature & top_p: WireConstraints from base_model must strip them,
	// while upstream wire "model" remains ep-20261220-ark!
	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/v1/chat/completions", "alice-key-wave-b", map[string]any{
		"model":       "ep-20261220-ark",
		"temperature": 0.7,
		"top_p":       0.9,
		"messages":    []map[string]any{{"role": "user", "content": "hi"}},
	})
	if code != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d: %s", code, raw)
	}
	mu.Lock()
	gotUpstreamModel, _ := seenUpstreamBody["model"].(string)
	_, hadTemp := seenUpstreamBody["temperature"]
	_, hadTopP := seenUpstreamBody["top_p"]
	mu.Unlock()
	if gotUpstreamModel != "ep-20261220-ark" {
		t.Fatalf("expected upstream wire model=ep-20261220-ark, got %q", gotUpstreamModel)
	}
	if hadTemp || hadTopP {
		t.Fatalf("expected base_model WireConstraints to strip temperature & top_p before egress, got: %+v", seenUpstreamBody)
	}
}

func TestWaveB_ModalitySpecProbesEmbeddingRerankImageAndAudioWithoutChat400(t *testing.T) {
	var mu sync.Mutex
	seenPaths := map[string]int{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenPaths[r.Method+" "+r.URL.Path]++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
			// Simulate strict non-chat upstream rejecting chat probes with 400!
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"model does not support chat completions"}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/embeddings":
			_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.12,-0.34,0.56]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/rerank":
			_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.99}],"usage":{"total_tokens":4}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			if r.Header.Get("Authorization") != "Bearer sk-multi-modality" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"bge-m3-embed"},{"id":"bge-reranker-v2-m3"},{"id":"flux.1-dev"},{"id":"whisper-large-v3"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	_, srv := newWaveBTestGateway(t, nil)

	code, raw := doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections", "admin-key-wave-b", map[string]any{
		"id":             "multi-mod",
		"name":           "Multi Modality Engine",
		"provider":       "multi-mod",
		"base_url":       upstream.URL + "/v1",
		"proxy":          "direct",
		"api_key":        "sk-multi-modality",
		"default_groups": []string{"eng"},
		"deployments":    []any{},
	})
	if code != http.StatusCreated {
		t.Fatalf("create connection = %d: %s", code, raw)
	}

	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections/multi-mod/publish", "admin-key-wave-b", map[string]any{
		"revision": 1,
		"probe":    true,
		"groups":   "inherit",
		"models":   []string{"bge-m3-embed", "bge-reranker-v2-m3", "flux.1-dev", "whisper-large-v3"},
	})
	if code != http.StatusOK {
		t.Fatalf("publish multi-modality models = %d: %s", code, raw)
	}

	var pub struct {
		Results []struct {
			UpstreamModel string `json:"upstream_model"`
			Deployments   []struct {
				Status string `json:"status"`
			} `json:"deployments"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &pub); err != nil {
		t.Fatalf("unmarshal publish response: %v", err)
	}
	for _, row := range pub.Results {
		if len(row.Deployments) != 1 || row.Deployments[0].Status != "enabled" {
			t.Fatalf("expected %s to pass modality probe and become enabled, got: %+v", row.UpstreamModel, row)
		}
	}

	mu.Lock()
	chatCalls := seenPaths["POST /v1/chat/completions"]
	embedCalls := seenPaths["POST /v1/embeddings"]
	rerankCalls := seenPaths["POST /v1/rerank"]
	modelsCalls := seenPaths["GET /v1/models"]
	mu.Unlock()

	if chatCalls != 0 {
		t.Fatalf("expected 0 chat completion probes for non-chat models, got %d", chatCalls)
	}
	if embedCalls != 1 || rerankCalls != 1 || modelsCalls != 2 {
		t.Fatalf("unexpected modality probe dispatch counts: embed=%d rerank=%d models=%d", embedCalls, rerankCalls, modelsCalls)
	}
}
