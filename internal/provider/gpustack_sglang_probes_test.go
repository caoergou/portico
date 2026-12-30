package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestGPUStackAndSGLangDialectProbersUnderSandbox(t *testing.T) {
	t.Run("GPUStack enriches categories and context within scoped prefix", func(t *testing.T) {
		const secret = "gpustack-cluster-token"
		var sawModelSetsAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Gpustack-Version", "0.6.1")
			switch r.URL.Path {
			case "/v1/models":
				_, _ = w.Write([]byte(`{"object":"list","data":[
					{"id":"bge-m3","owned_by":"gpustack","categories":["embedding"],"meta":{"n_ctx":8192}},
					{"id":"bge-reranker-v2","owned_by":"gpustack"}
				]}`))
			case "/v1/model-sets":
				sawModelSetsAuth = r.Header.Get("Authorization")
				_, _ = w.Write([]byte(`{"items":[
					{"name":"bge-reranker-v2","categories":["reranker"],"meta":{"max_model_len":4096}}
				]}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		do := func(_ *manifest.Manifest, req *http.Request) (*http.Response, error) {
			u, _ := url.Parse(srv.URL + req.URL.RequestURI())
			clone := req.Clone(req.Context())
			clone.URL = u
			return srv.Client().Do(clone)
		}

		list, err := ListModelsWithCredential(context.Background(), "custom", "direct", secret, "https://gpustack.internal/v1", do)
		if err != nil {
			t.Fatalf("ListModelsWithCredential error: %v", err)
		}
		if sawModelSetsAuth != "Bearer "+secret {
			t.Fatalf("expected scoped auth header on /v1/model-sets, got %q", sawModelSetsAuth)
		}
		embedCard := list.Cards["bge-m3"]
		if embedCard.ModelType != "embedding" || embedCard.Context != 8192 {
			t.Fatalf("unexpected bge-m3 card: %+v", embedCard)
		}
		rerankCard := list.Cards["bge-reranker-v2"]
		if rerankCard.ModelType != "rerank" || rerankCard.Context != 4096 {
			t.Fatalf("unexpected bge-reranker-v2 card: %+v", rerankCard)
		}
	})

	t.Run("SGLang probes public /get_model_info with zero credential leakage", func(t *testing.T) {
		const secret = "sglang-worker-secret"
		var leakedAuthOnPublic string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/models":
				_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"Qwen3-Embedding-8B","owned_by":"sglang"}]}`))
			case "/get_model_info":
				leakedAuthOnPublic = r.Header.Get("Authorization")
				_, _ = w.Write([]byte(`{"model_path":"/models/Qwen3-Embedding-8B","is_generation":false,"context_length":32768}`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		do := func(_ *manifest.Manifest, req *http.Request) (*http.Response, error) {
			u, _ := url.Parse(srv.URL + req.URL.RequestURI())
			clone := req.Clone(req.Context())
			clone.URL = u
			return srv.Client().Do(clone)
		}

		list, err := ListModelsWithCredential(context.Background(), "custom", "direct", secret, "https://sglang.internal/v1", do)
		if err != nil {
			t.Fatalf("ListModelsWithCredential error: %v", err)
		}
		if leakedAuthOnPublic != "" {
			t.Fatalf("SGLang public /get_model_info leaked Authorization header: %q", leakedAuthOnPublic)
		}
		card := list.Cards["Qwen3-Embedding-8B"]
		if card.ModelType != "embedding" || card.Context != 32768 {
			t.Fatalf("unexpected SGLang card: %+v", card)
		}
	})
}
