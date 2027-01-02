package model

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
)

func TestMessagesStreamFinalCounts(t *testing.T) {
	rates := pricing.ResolvedRates{
		Source:                      pricing.SourceRateCard,
		InputMicrodollarsPer1M:      new(int64(3_000_000)),
		OutputMicrodollarsPer1M:     new(int64(15_000_000)),
		CacheReadMicrodollarsPer1M:  new(int64(1_000_000)),
		CacheWriteMicrodollarsPer1M: new(int64(2_000_000)),
	}
	start := func(counts string) string {
		return `data: {"type":"message_start","message":{"id":"msg_mock","usage":{` + counts + `}}}` + "\n\n"
	}
	end := func(counts string) string {
		return `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{` + counts + `}}` + "\n\n" +
			`data: {"type":"message_stop"}` + "\n\n"
	}
	initial := start(`"input_tokens":8,"output_tokens":100`)
	const damaged = `data: {"type":"message_delta","delta":{},"usage":{"output_tokens":-1}}` + "\n\n"
	const failure = `data: {"type":"error","error":{"type":"overloaded_error"},"usage":{"output_tokens":-1}}` + "\n\n"
	full := pricing.Usage{"input_tokens": 8, "output_tokens": 100}
	inputOnly := pricing.Usage{"input_tokens": 8}
	for _, tc := range []struct {
		name, wire string
		want       pricing.Usage
		micros     *int64
		failed     bool
	}{
		{"invalid final", initial + end(`"output_tokens":-1`), inputOnly, nil, false},
		{"omitted", initial + end(""), full, new(int64(1524)), false},
		{"explicit zero", start(`"input_tokens":8`) + end(`"output_tokens":0`), pricing.Usage{"input_tokens": 8, "output_tokens": 0}, new(int64(24)), false},
		{"smaller", initial + end(`"output_tokens":4`), full, new(int64(1524)), false},
		{"too small to repair", initial + damaged + end(`"output_tokens":99`), inputOnly, nil, false},
		{"corrected", initial + damaged + end(`"output_tokens":100`), full, new(int64(1524)), false},
		{"fractional input", initial + end(`"input_tokens":0.5,"output_tokens":101`), pricing.Usage{"output_tokens": 101}, nil, false},
		{"independent caches", initial + end(`"output_tokens":-1,"cache_read_input_tokens":2,"cache_creation_input_tokens":3`),
			pricing.Usage{"input_tokens": 8, "cache_read_tokens": 2, "cache_write_tokens": 3}, nil, false},
		{"all invalid", initial + end(`"input_tokens":-1,"output_tokens":-1`), nil, nil, false},
		{"error frame", initial + failure, inputOnly, nil, true},
		{"missing stop", initial, full, new(int64(1524)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			check := func(path string, got pricing.Usage, err error) {
				t.Helper()
				if (err != nil) != tc.failed || !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
					t.Errorf("%s: usage %v, err %v, want %v, failed=%v", path, got, err, tc.want, tc.failed)
				}
				cost, _, pending := pricing.ComputeMicrodollars(rates, got)
				if cost != nil && tc.micros == nil {
					t.Errorf("%s: settled %d microdollars from incomplete usage", path, *cost)
				} else if pending != (tc.micros == nil) || tc.micros != nil && (cost == nil || *cost != *tc.micros) {
					t.Errorf("%s: unexpected settlement for %v, pending=%v", path, got, pending)
				}
			}
			u, err := readMessagesStream(strings.NewReader(tc.wire), func(messageEvent, []byte) error { return nil })
			check("direct", u, err)
			for _, origin := range []Protocol{ProtocolMessages, ProtocolResponses} {
				state := &IRCodecState{OriginProtocol: origin, TargetProtocol: ProtocolMessages}
				var frames strings.Builder
				u, err := (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(tc.wire), state, func(ev CanonicalStreamEvent) error {
					frames.Write(ev.RawFrame)
					return nil
				})
				check(string(origin), u, err)
				if frames.String() != tc.wire {
					t.Errorf("%s: changed Messages frames", origin)
				}
			}
		})
	}
}

func TestMessagesRejectedDeltaKeepsAcceptedCounts(t *testing.T) {
	const start = `data: {"type":"message_start","message":{"id":"msg_mock","usage":{"input_tokens":8,"output_tokens":100}}}` + "\n\n"
	const damaged = `data: {"type":"message_delta","delta":{},"usage":{"output_tokens":-1}}` + "\n\n"
	for _, tc := range []struct {
		before, rejected string
		want             pricing.Usage
	}{
		{start, `"input_tokens":-1,"output_tokens":-1`, pricing.Usage{"input_tokens": 8, "output_tokens": 100}},
		{start + damaged, `"input_tokens":9,"output_tokens":101`, pricing.Usage{"input_tokens": 8}},
	} {
		wire := tc.before + `data: {"type":"message_delta","delta":{"stop_reason":"unsupported"},"usage":{` + tc.rejected + `}}` + "\n\n"
		state := &IRCodecState{OriginProtocol: ProtocolResponses, TargetProtocol: ProtocolMessages}
		got, err := (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(wire), state, func(CanonicalStreamEvent) error { return nil })
		if err == nil || !maps.Equal(got, tc.want) {
			t.Errorf("rejected delta: got %v, err %v, want %v and a stream failure", got, err, tc.want)
		}
	}
}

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
