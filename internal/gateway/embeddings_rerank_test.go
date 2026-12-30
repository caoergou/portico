package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

type retrievalTestEnv struct {
	t        *testing.T
	srv      *httptest.Server
	g        *Gateway
	ledger   *meter.Ledger
	aliceKey string
	bobKey   string
}

func newRetrievalTestEnv(t *testing.T, plugins []*manifest.Manifest) *retrievalTestEnv {
	t.Helper()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_TEST_EMBED_KEY", "test-embed-upstream-secret")
	t.Setenv("TOLLARCH_TEST_RERANK_KEY", "test-rerank-upstream-secret")

	cfg := &config.Config{
		Listen: ":0",
		Users: map[string]config.User{
			"alice": {Name: "Alice", Groups: []string{"retrieval"}},
			"bob":   {Name: "Bob", Groups: []string{"other"}},
		},
		Keys: []config.Key{
			{Key: "ka-embed-alice", User: "alice", Name: "alice-default"},
			{Key: "kb-embed-bob", User: "bob", Name: "bob-default"},
		},
		Groups: map[string]config.Group{
			"retrieval": {
				Allow: []string{"model:embed-primary/*", "model:embed-backup/*", "model:rerank-primary/*"},
			},
			"other": {
				Allow: []string{"model:other/*"},
			},
		},
	}
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })

	g := New(cfg, plugins, ledger, catalog.New())
	g.Access.UseStore("")
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)
	return &retrievalTestEnv{
		t:        t,
		srv:      srv,
		g:        g,
		ledger:   ledger,
		aliceKey: "ka-embed-alice",
		bobKey:   "kb-embed-bob",
	}
}

func (e *retrievalTestEnv) postJSON(path, apiKey string, body any) (*http.Response, []byte) {
	e.t.Helper()
	var payload []byte
	switch b := body.(type) {
	case string:
		payload = []byte(b)
	default:
		var err error
		payload, err = json.Marshal(b)
		if err != nil {
			e.t.Fatalf("marshal request: %v", err)
		}
	}
	req, err := http.NewRequest(http.MethodPost, e.srv.URL+path, bytes.NewReader(payload))
	if err != nil {
		e.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("do request %s: %v", path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatalf("read response %s: %v", path, err)
	}
	e.g.Bus.Wait()
	return resp, raw
}

func TestEmbeddings_SingleAndBatchOpenAIShape(t *testing.T) {
	var mu sync.Mutex
	var seenBodies []map[string]any
	var seenPaths []string
	var seenAuth []string

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		seenPaths = append(seenPaths, r.URL.Path)
		seenBodies = append(seenBodies, body)
		seenAuth = append(seenAuth, r.Header.Get("Authorization"))
		mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		if _, isBatch := body["input"].([]any); isBatch {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"object": "list",
				"model":  "text-embed-3",
				"data": []map[string]any{
					{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2}},
					{"object": "embedding", "index": 1, "embedding": []float64{0.3, 0.4}},
				},
				"usage": map[string]any{"prompt_tokens": 11, "total_tokens": 11},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"model":  "text-embed-3",
			"data": []map[string]any{
				{"object": "embedding", "index": 0, "embedding": []float64{0.5, -0.25, 0.75}},
			},
			"usage": map[string]any{"prompt_tokens": 4, "total_tokens": 4},
		})
	}))
	t.Cleanup(up.Close)

	envKey := "TOLLARCH_TEST_EMBED_KEY"
	plugins := []*manifest.Manifest{
		{
			ID:        "embed-primary",
			Kind:      "model",
			Name:      "Embed Primary",
			Catalog:   &manifest.Catalog{Provider: "embed-primary"},
			Models:    []string{"text-embed-3"},
			APIKeyEnv: &envKey,
			Upstream:  manifest.Upstream{URL: up.URL + "/v1", Protocol: "openai-chat"},
		},
	}
	e := newRetrievalTestEnv(t, plugins)

	// 1. Single input with dimensions, encoding_format, and user.
	resp, raw := e.postJSON("/v1/embeddings", e.aliceKey, map[string]any{
		"model":           "embed-primary/text-embed-3",
		"input":           "hello world",
		"dimensions":      3,
		"encoding_format": "float",
		"user":            "user-42",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("single embeddings status=%d body=%s", resp.StatusCode, string(raw))
	}
	var single struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
			TotalTokens  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &single); err != nil {
		t.Fatalf("unmarshal single response: %v", err)
	}
	if len(single.Data) != 1 || !reflect.DeepEqual(single.Data[0].Embedding, []float64{0.5, -0.25, 0.75}) {
		t.Fatalf("unexpected single vector: %+v", single.Data)
	}
	if single.Usage.PromptTokens != 4 || single.Usage.TotalTokens != 4 {
		t.Fatalf("unexpected single usage: %+v", single.Usage)
	}

	// 2. Batch input.
	resp2, raw2 := e.postJSON("/v1/embeddings", e.aliceKey, map[string]any{
		"model": "embed-primary/text-embed-3",
		"input": []string{"first doc", "second doc"},
	})
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("batch embeddings status=%d body=%s", resp2.StatusCode, string(raw2))
	}
	var batch struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
		Usage struct {
			PromptTokens int `json:"prompt_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw2, &batch); err != nil {
		t.Fatalf("unmarshal batch response: %v", err)
	}
	if len(batch.Data) != 2 || !reflect.DeepEqual(batch.Data[1].Embedding, []float64{0.3, 0.4}) {
		t.Fatalf("unexpected batch vectors: %+v", batch.Data)
	}
	if batch.Usage.PromptTokens != 11 {
		t.Fatalf("unexpected batch usage: %+v", batch.Usage)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seenPaths) != 2 || seenPaths[0] != "/v1/embeddings" || seenPaths[1] != "/v1/embeddings" {
		t.Fatalf("unexpected upstream paths: %+v", seenPaths)
	}
	if seenBodies[0]["dimensions"] != float64(3) || seenBodies[0]["encoding_format"] != "float" || seenBodies[0]["user"] != "user-42" {
		t.Fatalf("expected passthrough fields on single request, got %+v", seenBodies[0])
	}
	if seenBodies[0]["model"] != "text-embed-3" {
		t.Fatalf("expected stripped upstream model name, got %v", seenBodies[0]["model"])
	}
	if seenAuth[0] != "Bearer test-embed-upstream-secret" {
		t.Fatalf("expected upstream bearer secret, got %q", seenAuth[0])
	}

	// Verify ledger recorded input_tokens for both requests.
	rows, err := e.ledger.Recent("alice", 10)
	if err != nil {
		t.Fatalf("ledger.Recent: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 ledger rows, got %d", len(rows))
	}
	var totalIn float64
	for _, row := range rows {
		for _, d := range row.Dims {
			if d.Dim == "input_tokens" {
				totalIn += d.Quantity
			}
		}
	}
	if totalIn != 15 {
		t.Fatalf("expected 15 total input_tokens metered, got %v", totalIn)
	}
}

func TestRerank_CohereJinaShapeAndUsage(t *testing.T) {
	var seen map[string]any
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/rerank" {
			http.NotFound(w, r)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &seen)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "rk-123",
			"results": []map[string]any{
				{"index": 2, "relevance_score": 0.94, "document": map[string]any{"text": "doc two"}},
				{"index": 0, "relevance_score": 0.61, "document": map[string]any{"text": "doc zero"}},
			},
			"meta": map[string]any{
				"billed_units": map[string]any{"search_units": 1},
				"tokens":       map[string]any{"input_tokens": 27},
			},
		})
	}))
	t.Cleanup(up.Close)

	envKey := "TOLLARCH_TEST_RERANK_KEY"
	plugins := []*manifest.Manifest{
		{
			ID:        "rerank-primary",
			Kind:      "model",
			Name:      "Rerank Primary",
			Catalog:   &manifest.Catalog{Provider: "rerank-primary"},
			Models:    []string{"rerank-3"},
			APIKeyEnv: &envKey,
			Upstream:  manifest.Upstream{URL: up.URL + "/v1", Protocol: "openai-chat"},
		},
	}
	e := newRetrievalTestEnv(t, plugins)

	resp, raw := e.postJSON("/v1/rerank", e.aliceKey, map[string]any{
		"model":            "rerank-primary/rerank-3",
		"query":            "best gateway",
		"documents":        []string{"doc zero", "doc one", "doc two"},
		"top_n":            2,
		"return_documents": false,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("rerank status=%d body=%s", resp.StatusCode, string(raw))
	}

	var parsed struct {
		ID      string           `json:"id"`
		Results []map[string]any `json:"results"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("unmarshal rerank response: %v", err)
	}
	if len(parsed.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(parsed.Results))
	}
	if parsed.Results[0]["index"] != float64(2) || parsed.Results[0]["relevance_score"] != 0.94 {
		t.Fatalf("unexpected first result: %+v", parsed.Results[0])
	}
	if _, hasDoc := parsed.Results[0]["document"]; hasDoc {
		t.Fatalf("expected document field stripped when return_documents=false, got %+v", parsed.Results[0])
	}
	if seen["top_n"] != float64(2) || seen["query"] != "best gateway" || seen["model"] != "rerank-3" {
		t.Fatalf("unexpected upstream rerank body: %+v", seen)
	}

	rows, err := e.ledger.Recent("alice", 10)
	if err != nil {
		t.Fatalf("ledger.Recent: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 ledger row, got %d", len(rows))
	}
	dims := map[string]float64{}
	for _, d := range rows[0].Dims {
		dims[d.Dim] = d.Quantity
	}
	if dims["input_tokens"] != 27 {
		t.Fatalf("expected input_tokens=27, got %+v", dims)
	}
	if dims["search_units"] != 1 {
		t.Fatalf("expected search_units=1, got %+v", dims)
	}
}

func TestEmbeddingsAndRerank_AuthAndGrants(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Fatalf("upstream must not be called for unauthorized request: %s", r.URL.Path)
	}))
	t.Cleanup(up.Close)

	envEmbed := "TOLLARCH_TEST_EMBED_KEY"
	envRerank := "TOLLARCH_TEST_RERANK_KEY"
	plugins := []*manifest.Manifest{
		{
			ID:        "embed-primary",
			Kind:      "model",
			Catalog:   &manifest.Catalog{Provider: "embed-primary"},
			Models:    []string{"text-embed-3"},
			APIKeyEnv: &envEmbed,
			Upstream:  manifest.Upstream{URL: up.URL + "/v1", Protocol: "openai-chat"},
		},
		{
			ID:        "rerank-primary",
			Kind:      "model",
			Catalog:   &manifest.Catalog{Provider: "rerank-primary"},
			Models:    []string{"rerank-3"},
			APIKeyEnv: &envRerank,
			Upstream:  manifest.Upstream{URL: up.URL + "/v1", Protocol: "openai-chat"},
		},
	}
	e := newRetrievalTestEnv(t, plugins)

	embedBody := map[string]any{"model": "embed-primary/text-embed-3", "input": "hi"}
	rerankBody := map[string]any{"model": "rerank-primary/rerank-3", "query": "q", "documents": []string{"d"}}

	cases := []struct {
		name string
		path string
		key  string
		body any
		want int
	}{
		{"embeddings missing key", "/v1/embeddings", "", embedBody, http.StatusUnauthorized},
		{"embeddings invalid key", "/v1/embeddings", "bad-key", embedBody, http.StatusUnauthorized},
		{"embeddings ungranted member", "/v1/embeddings", e.bobKey, embedBody, http.StatusForbidden},
		{"rerank missing key", "/v1/rerank", "", rerankBody, http.StatusUnauthorized},
		{"rerank invalid key", "/v1/rerank", "bad-key", rerankBody, http.StatusUnauthorized},
		{"rerank ungranted member", "/v1/rerank", e.bobKey, rerankBody, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, raw := e.postJSON(tc.path, tc.key, tc.body)
			if resp.StatusCode != tc.want {
				t.Fatalf("got status %d, want %d (body=%s)", resp.StatusCode, tc.want, string(raw))
			}
		})
	}
}

func TestEmbeddingsAndRerank_Failover(t *testing.T) {
	primaryHits, whileWaiting := 0, func() {}
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits++
		whileWaiting()
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"message":"down"}}`))
	}))
	t.Cleanup(primary.Close)

	secondaryHits := 0
	secondary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondaryHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list",
			"model":  "text-embed-3",
			"data":   []map[string]any{{"object": "embedding", "index": 0, "embedding": []float64{1, 2}}},
			"usage":  map[string]any{"prompt_tokens": 5, "total_tokens": 5},
		})
	}))
	t.Cleanup(secondary.Close)

	envKey := "TOLLARCH_TEST_EMBED_KEY"
	plugins := []*manifest.Manifest{
		{
			ID:        "embed-primary",
			Kind:      "model",
			Catalog:   &manifest.Catalog{Provider: "embed-primary"},
			Models:    []string{"text-embed-3"},
			Priority:  10,
			APIKeyEnv: &envKey,
			Upstream:  manifest.Upstream{URL: primary.URL + "/v1", Protocol: "openai-chat"},
		},
		{
			ID:        "embed-backup",
			Kind:      "model",
			Catalog:   &manifest.Catalog{Provider: "embed-primary"},
			Models:    []string{"text-embed-3"},
			Priority:  1,
			APIKeyEnv: &envKey,
			Upstream:  manifest.Upstream{URL: secondary.URL + "/v1", Protocol: "openai-chat"},
		},
	}

	e := newRetrievalTestEnv(t, plugins)
	resp, raw := e.postJSON("/v1/embeddings", e.aliceKey, map[string]any{
		"model": "text-embed-3",
		"input": "failover",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected failover 200, got %d body=%s", resp.StatusCode, string(raw))
	}
	if primaryHits != 1 || secondaryHits != 1 {
		t.Fatalf("expected primary=1 secondary=1, got primary=%d secondary=%d", primaryHits, secondaryHits)
	}
	rows, err := e.ledger.Recent("alice", 10)
	if err != nil {
		t.Fatalf("ledger.Recent: %v", err)
	}
	if len(rows) != 1 || len(rows[0].Attempts) != 2 {
		t.Fatalf("expected 1 ledger row with 2 attempts, got %+v", rows)
	}

	// A member who loses access during the first attempt gets no second one.
	whileWaiting = func() { e.g.Cfg.Groups["retrieval"] = config.Group{} }
	resp, raw = e.postJSON("/v1/embeddings", e.aliceKey, map[string]any{"model": "text-embed-3", "input": "failover"})
	if resp.StatusCode != http.StatusForbidden || primaryHits != 2 || secondaryHits != 1 {
		t.Errorf("lost access: %d, primary=%d secondary=%d: %s", resp.StatusCode, primaryHits, secondaryHits, raw)
	}
}

func TestEmbeddings_UpstreamAuthRedaction(t *testing.T) {
	const leak = "SUPER-SECRET-UPSTREAM-DETAIL-999"
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"message":"` + leak + `"}}`))
	}))
	t.Cleanup(up.Close)

	envKey := "TOLLARCH_TEST_EMBED_KEY"
	plugins := []*manifest.Manifest{
		{
			ID:        "embed-primary",
			Kind:      "model",
			Catalog:   &manifest.Catalog{Provider: "embed-primary"},
			Models:    []string{"text-embed-3"},
			APIKeyEnv: &envKey,
			Upstream:  manifest.Upstream{URL: up.URL + "/v1", Protocol: "openai-chat"},
		},
	}
	e := newRetrievalTestEnv(t, plugins)

	resp, raw := e.postJSON("/v1/embeddings", e.aliceKey, map[string]any{
		"model": "embed-primary/text-embed-3",
		"input": "hello",
	})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 for upstream 401, got %d body=%s", resp.StatusCode, string(raw))
	}
	if strings.Contains(string(raw), leak) {
		t.Fatalf("response leaked upstream secret detail: %s", string(raw))
	}
}

func TestEmbeddings_RequestIDAndManagedNo5xxReplay(t *testing.T) {
	primaryHits := 0
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		primaryHits++
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"ambiguous 500"}}`))
	}))
	t.Cleanup(primary.Close)

	backupHits := 0
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"object":"list","data":[{"object":"embedding","index":0,"embedding":[0.1]}],"usage":{"prompt_tokens":0,"total_tokens":0}}`))
	}))
	t.Cleanup(backup.Close)

	e := limitsFixture(t)
	ch1 := geminiPairChannel(string(chatAPI), primary.URL, "managed-embed", "up-embed-1")
	ch1.ID = "m-embed-1"
	ch1.Name = "m-embed-1"
	ch1.Priority = 20
	if _, err := e.g.saveChannel(ch1, true); err != nil {
		t.Fatal(err)
	}
	ch2 := geminiPairChannel(string(chatAPI), backup.URL, "managed-embed", "up-embed-2")
	ch2.ID = "m-embed-2"
	ch2.Name = "m-embed-2"
	ch2.Priority = 10
	if _, err := e.g.saveChannel(ch2, true); err != nil {
		t.Fatal(err)
	}

	// Managed 500 must NOT replay onto backup deployment (INV-02), and must mint
	// its own X-Tollarch-Request-Id ignoring caller X-Request-Id (INV-01).
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", strings.NewReader(`{"model":"managed-embed","input":"hello"}`))
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Request-Id", "caller-forged-id")
	w := httptest.NewRecorder()
	e.g.Handler().ServeHTTP(w, req)
	e.g.Bus.Wait()

	if w.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on managed 500 without replay, got %d body=%s", w.Code, w.Body.String())
	}
	if primaryHits != 1 || backupHits != 0 {
		t.Fatalf("managed 500 replayed! primary=%d backup=%d", primaryHits, backupHits)
	}
	tollarchReqID := w.Header().Get("X-Tollarch-Request-Id")
	if tollarchReqID == "" || tollarchReqID == "caller-forged-id" {
		t.Fatalf("expected gateway-minted X-Tollarch-Request-Id, got %q", tollarchReqID)
	}
	rows, err := e.g.Ledger.Recent("bob", 5)
	if err != nil || len(rows) == 0 {
		t.Fatalf("expected ledger row, err=%v rows=%+v", err, rows)
	}
	if rows[0].RequestID != tollarchReqID {
		t.Fatalf("ledger RequestID=%q != header %q", rows[0].RequestID, tollarchReqID)
	}
}

func TestEmbeddings_ExplicitZeroPromptTokensPreserved(t *testing.T) {
	u := parseEmbeddingsUsage([]byte(`{"usage":{"prompt_tokens":0,"total_tokens":0}}`))
	if v, ok := u["input_tokens"]; !ok || v != 0 {
		t.Fatalf("expected explicit 0 input_tokens to be preserved, got %+v", u)
	}
}
