package provider

import (
	"errors"
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestKeyHeaderFollowsTheOfficialEndpoint(t *testing.T) {
	noToken := func(*manifest.Manifest, *http.Request) (*http.Response, error) {
		t.Fatal("no token exchange expected")
		return nil, nil
	}
	const vertexPath = "/v1/projects/demo-project/locations/us-central1/endpoints/openapi/chat/completions"
	for _, tc := range []struct {
		url, key, apiKey, bearer string
		err                      error
	}{
		{url: "https://demo.openai.azure.com/openai/v1/chat/completions", key: "k", apiKey: "k"},
		{url: "https://demo.openai.azure.com.example.com/openai/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "http://demo.openai.azure.com/openai/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "https://api.sambanova.ai/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "https://api.tokenfactory.nebius.com/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "https://api.openai.com/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "https://relay.example/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "https://bedrock-runtime.us-east-2.amazonaws.com/openai/v1/chat/completions", key: "k", bearer: "Bearer k"},
		{url: "https://us-central1-aiplatform.googleapis.com" + vertexPath, key: "ya29.token", bearer: "Bearer ya29.token"},
		{url: "https://us-central1-aiplatform.googleapis.com" + vertexPath, key: `{"type":"service_account"}`, err: ErrServiceAccountCredential},
	} {
		req, err := http.NewRequest(http.MethodPost, tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		SetAPIKey(req, tc.key)
		if err := ResolveCredential(req, tc.key, nil, noToken); !errors.Is(err, tc.err) {
			t.Fatalf("%s: %v, want %v", tc.url, err, tc.err)
		}
		if tc.err == nil && (req.Header.Get("api-key") != tc.apiKey || req.Header.Get("Authorization") != tc.bearer) {
			t.Errorf("%s: api-key=%q Authorization=%q", tc.url, req.Header.Get("api-key"), req.Header.Get("Authorization"))
		}
	}
}
