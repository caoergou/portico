package model

import (
	"encoding/json"
	"maps"
	"testing"

	"github.com/caoergou/portico/internal/pricing"
)

func TestInvalidProviderCountsNeverReduceBillableDimensions(t *testing.T) {
	for _, tc := range []struct {
		name, data string
		want       pricing.Usage
	}{
		{"unknown cache", `{"input_tokens":6,"output_tokens":1}`, pricing.Usage{"input_tokens": 6, "output_tokens": 1}},
		{"reported zero cache", `{"input_tokens":6,"input_tokens_details":{"cached_tokens":0}}`, pricing.Usage{"input_tokens": 6, "cache_read_tokens": 0}},
		{"cache exceeds input", `{"input_tokens":3,"input_tokens_details":{"cached_tokens":5},"output_tokens":1}`, pricing.Usage{"output_tokens": 1}},
		{"negative cache", `{"input_tokens":2,"input_tokens_details":{"cached_tokens":-1}}`, nil},
		{"invalid output", `{"input_tokens":8,"input_tokens_details":{"cached_tokens":2},"output_tokens":-1}`, pricing.Usage{"input_tokens": 6, "cache_read_tokens": 2}},
		{"only cache known", `{"input_tokens_details":{"cached_tokens":3},"output_tokens":0.75}`, pricing.Usage{"cache_read_tokens": 3}},
		{"inexact integer", `{"input_tokens":9007199254740992}`, nil},
	} {
		var u responsesUsage
		if err := json.Unmarshal([]byte(tc.data), &u); err != nil {
			t.Fatal(err)
		}
		if got := u.quantities(); !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	var msg anthropicUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":3,"output_tokens":2,"cache_creation_input_tokens":-1,"cache_read_input_tokens":0}`), &msg); err != nil {
		t.Fatal(err)
	}
	if got := msg.toUsage(); !maps.Equal(got, pricing.Usage{"input_tokens": 3, "cache_read_tokens": 0, "output_tokens": 2}) {
		t.Fatalf("an invalid cache creation count must drop only itself: %v", got)
	}
	msg = anthropicUsage{}
	if err := json.Unmarshal([]byte(`{"input_tokens":6,"output_tokens":2,"cache_creation_input_tokens":4096,"cache_read_input_tokens":8192}`), &msg); err != nil {
		t.Fatal(err)
	}
	if got := msg.toUsage(); !maps.Equal(got, pricing.Usage{"input_tokens": 6, "cache_write_tokens": 4096, "cache_read_tokens": 8192, "output_tokens": 2}) {
		t.Fatalf("Messages counts were merged: %v", got)
	}

	for _, tc := range []struct {
		name, data string
		want       pricing.Usage
	}{
		{"moonshot top-level cached_tokens", `{"prompt_tokens":20,"cached_tokens":10,"completion_tokens":5}`, pricing.Usage{"input_tokens": 10, "cache_read_tokens": 10, "output_tokens": 5}},
		{"moonshot dual cached_tokens not doubled", `{"prompt_tokens":20,"cached_tokens":10,"prompt_tokens_details":{"cached_tokens":10},"completion_tokens":5}`, pricing.Usage{"input_tokens": 10, "cache_read_tokens": 10, "output_tokens": 5}},
		{"invalid top-level cached_tokens taints split", `{"prompt_tokens":20,"cached_tokens":-1,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens":5}`, pricing.Usage{"output_tokens": 5}},
		{"alibaba cache_creation_input_tokens and ephemeral breakdown", `{"prompt_tokens":2304,"completion_tokens":128,"prompt_tokens_details":{"cached_tokens":0,"cache_creation_input_tokens":2048,"cache_type":"ephemeral","cache_creation":{"ephemeral_5m_input_tokens":2048,"ephemeral_1h_input_tokens":0}}}`, pricing.Usage{"input_tokens": 256, "cache_read_tokens": 0, "cache_write_tokens": 2048, "output_tokens": 128}},
		{"alibaba ephemeral breakdown only", `{"prompt_tokens":1200,"prompt_tokens_details":{"cache_creation":{"ephemeral_5m_input_tokens":400,"ephemeral_1h_input_tokens":600}}}`, pricing.Usage{"input_tokens": 200, "cache_write_tokens": 1000}},
		{"cache read plus write exceeds prompt", `{"prompt_tokens":100,"prompt_tokens_details":{"cached_tokens":60,"cache_creation_input_tokens":50},"completion_tokens":9}`, pricing.Usage{"output_tokens": 9}},
		{"negative cache_creation_input_tokens", `{"prompt_tokens":100,"prompt_tokens_details":{"cache_creation_input_tokens":-1},"completion_tokens":9}`, pricing.Usage{"output_tokens": 9}},
		{"negative ephemeral_1h_input_tokens", `{"prompt_tokens":100,"prompt_tokens_details":{"cache_creation_input_tokens":20,"cache_creation":{"ephemeral_5m_input_tokens":20,"ephemeral_1h_input_tokens":-1}},"completion_tokens":9}`, pricing.Usage{"output_tokens": 9}},
	} {
		var cu openAIUsage
		if err := json.Unmarshal([]byte(tc.data), &cu); err != nil {
			t.Fatal(err)
		}
		if got := cu.toUsage(); !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}

	// Responses input_tokens_details.cache_write_tokens normalizes identically.
	var ru responsesFullUsage
	if err := json.Unmarshal([]byte(`{"input_tokens":500,"input_tokens_details":{"cached_tokens":100,"cache_write_tokens":300},"output_tokens":40}`), &ru); err != nil {
		t.Fatal(err)
	}
	if got := ru.toPricingUsage(); !maps.Equal(got, pricing.Usage{"input_tokens": 100, "cache_read_tokens": 100, "cache_write_tokens": 300, "output_tokens": 40}) {
		t.Fatalf("responses cache_write_tokens = %v", got)
	}

	// Monotonic stream merging (INV-04): smaller later frames never lower known usage, and equal choice + top-level usage never double-counts.
	var acc openAIUsage
	for _, raw := range []string{
		`{"prompt_tokens":20,"cached_tokens":8,"completion_tokens":10}`,
		`{"prompt_tokens":20,"completion_tokens":4}`,
	} {
		var frame openAIUsage
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		acc.update(&frame)
	}
	if got := acc.toUsage(); !maps.Equal(got, pricing.Usage{"input_tokens": 12, "cache_read_tokens": 8, "output_tokens": 10}) {
		t.Fatalf("monotonic merge dropped or lowered usage: %v", got)
	}
}
