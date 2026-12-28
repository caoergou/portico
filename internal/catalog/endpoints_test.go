package catalog

import (
	"fmt"
	"slices"
	"testing"
)

func TestEndpointKindsForBuiltInProviders(t *testing.T) {
	both := []string{"text", "audio"}
	for _, tc := range []struct {
		provider string
		model    ModelTraits
		want     string
	}{
		{"qwen", ModelTraits{ID: "qwen3.8-omni-flash-realtime"}, EndpointRealtime},
		{"qwen", ModelTraits{ID: "qwen3.5-omni-plus-realtime-2026-03-15", Output: both}, EndpointRealtime},
		{"qwen", ModelTraits{ID: "qwen3-livetranslate-flash", Output: both}, EndpointRealtime},
		{"qwen", ModelTraits{ID: "gummy-realtime-v1"}, EndpointRealtime},
		{"qwen", ModelTraits{ID: "qwen3-tts-flash-realtime", Output: []string{"audio"}}, EndpointRealtime},
		{"openai", ModelTraits{ID: "gpt-realtime-2.1", Output: both}, EndpointRealtime},
		{"openai", ModelTraits{ID: "gpt-4o-mini-realtime-preview", Output: both}, EndpointRealtime},
		{"azure", ModelTraits{ID: "gpt-live-1", Output: both}, EndpointRealtime},
		{"gemini", ModelTraits{ID: "gemini-3.1-flash-live-preview", Output: both}, EndpointRealtime},
		{"gemini", ModelTraits{ID: "gemini-3.5-live-translate-preview", Output: both}, EndpointRealtime},
		{"google-vertex", ModelTraits{ID: "google/gemini-live-2.5-flash-native-audio"}, EndpointRealtime},
		{"openrouter", ModelTraits{ID: "google/gemini-3.8-live", Output: both}, EndpointRealtime},
		{"zhipuai", ModelTraits{ID: "glm-realtime-flash"}, EndpointRealtime},
		{"volcengine", ModelTraits{ID: "doubao-seed-realtime-260915"}, EndpointRealtime},
		{"amazon-bedrock", ModelTraits{ID: "amazon.nova-2-sonic-v1:0"}, EndpointRealtime},
		{"mistral", ModelTraits{ID: "voxtral-mini-transcribe-realtime-2602"}, EndpointRealtime},
		{"xai", ModelTraits{ID: "grok-voice-fast"}, EndpointRealtime},

		{"qwen", ModelTraits{ID: "qwen3.8-omni-flash", Output: []string{"text"}}, EndpointText},
		{"qwen", ModelTraits{ID: "qwen-vl-ocr", Output: []string{"text"}}, EndpointText},
		{"qwen", ModelTraits{ID: "text-embedding-v4", ModelType: "embedding", Output: []string{"text"}}, EndpointEmbeddings},
		{"qwen", ModelTraits{ID: "gte-rerank-v2"}, EndpointRerank},
		{"qwen", ModelTraits{ID: "qwen-image-2.0-pro"}, EndpointImages},
		{"qwen", ModelTraits{ID: "wan2.5-t2v-preview"}, EndpointVideo},
		{"openai", ModelTraits{ID: "gpt-image-1.5", Output: []string{"text", "image"}}, EndpointImages},
		{"openai", ModelTraits{ID: "sora-2"}, EndpointVideo},
		{"openai", ModelTraits{ID: "tts-1"}, EndpointAudio},
		{"openai", ModelTraits{ID: "gpt-5.5", Output: []string{"text"}}, EndpointText},
		{"gemini", ModelTraits{ID: "gemini-3-pro-image", ModelType: "image", Output: []string{"text", "image"}}, EndpointText},
		{"openrouter", ModelTraits{ID: "openai/gpt-5.4-image-2", Output: []string{"image", "text"}}, EndpointText},
		{"xai", ModelTraits{ID: "grok-imagine-video-1.5", Output: []string{"video"}}, EndpointVideo},
		{"relay", ModelTraits{ID: "house-painter", Declared: []string{"image-generation"}}, EndpointImages},
		{"relay", ModelTraits{ID: "house-model", Declared: []string{"openai"}}, EndpointText},
		{"relay", ModelTraits{ID: "unknown"}, EndpointText},
	} {
		if got := New().EndpointKinds(tc.model); !slices.Contains(got, tc.want) {
			t.Errorf("%s %s: got %v, want %s", tc.provider, tc.model.ID, got, tc.want)
		}
	}
}

func TestEndpointRulesSurviveAnOverlayWithoutThem(t *testing.T) {
	c := New()
	if err := c.ApplyOverlaysJSON([]byte(`{"schema_version":1}`)); err != nil {
		t.Fatal(err)
	}
	if got := c.EndpointKinds(ModelTraits{ID: "gpt-realtime"}); !slices.Equal(got, []string{EndpointRealtime}) {
		t.Fatalf("got %v", got)
	}
}

func TestBrowseReturnsTheWholeDirectory(t *testing.T) {
	c := New()
	models := map[string]apiModel{}
	for i := range 126 {
		models[fmt.Sprintf("m-%03d", i)] = apiModel{}
	}
	c.Set("mirror", map[string]apiProvider{"lab": {Name: "Lab", Models: models}, "other": {Models: map[string]apiModel{"x": {}}}})
	if got := c.Browse("lab"); len(got.Models) != 126 || got.Truncated || !got.Available {
		t.Fatalf("got %d models, truncated %v", len(got.Models), got.Truncated)
	}
	if got := c.Search("m-", "lab"); len(got.Models) != searchLimit || !got.Truncated {
		t.Fatalf("search returned %d models", len(got.Models))
	}
}
