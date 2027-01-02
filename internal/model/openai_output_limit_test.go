package model

import (
	"context"
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

// Every client format that sets an output limit reaches OpenAI Chat Completions
// as max_completion_tokens; any other address keeps max_tokens.
func TestOutputLimitFieldOnOpenAIChat(t *testing.T) {
	turn := []any{map[string]any{"role": "user", "content": "hi"}}
	clients := map[string]struct {
		codec ProtocolCodec
		body  map[string]any
	}{
		"chat":      {chatProtocolCodec{}, map[string]any{"model": "m", "max_tokens": float64(64), "messages": turn}},
		"messages":  {messagesProtocolCodec{}, map[string]any{"model": "m", "max_tokens": float64(64), "messages": turn}},
		"responses": {responsesProtocolCodec{}, map[string]any{"model": "m", "max_output_tokens": float64(64), "input": "hi"}},
		"gemini": {geminiProtocolCodec{}, map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hi"}}}},
			"generationConfig": map[string]any{"maxOutputTokens": float64(64)},
		}},
	}
	for _, target := range []struct{ supplier, url, field, other string }{
		{"openai", "https://api.openai.com/v1", "max_completion_tokens", "max_tokens"},
		{"openai", "https://relay.example.com/v1", "max_tokens", "max_completion_tokens"},
		{"custom-relay", "https://relay.example.com/v1", "max_tokens", "max_completion_tokens"},
	} {
		for name, client := range clients {
			ir, err := client.codec.DecodeRequest(DeepCopyBody(client.body), http.Header{})
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			m := &manifest.Manifest{SupplierID: target.supplier, Upstream: manifest.Upstream{Protocol: "openai-chat", URL: target.url}}
			plan, _, err := PrepareCanonicalPlan(context.Background(), m, ir, IRExecuteOptions{UpstreamModel: "gpt-6.1-sol"})
			if err != nil {
				t.Fatalf("%s to %s: %v", name, target.url, err)
			}
			if _, both := plan.Body[target.other]; both || plan.Body[target.field] != 64 {
				t.Errorf("%s to %s (%s): want only %s=64, body=%v", name, target.url, target.supplier, target.field, plan.Body)
			}
		}
	}
}
