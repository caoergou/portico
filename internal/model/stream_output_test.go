package model

import (
	"bytes"
	"net/http/httptest"
	"os"
	"testing"
)

func TestStreamOutputEncodedDeltas(t *testing.T) {
	for _, protocol := range []Protocol{ProtocolChat, ProtocolResponses, ProtocolMessages, ProtocolGemini} {
		t.Run(string(protocol), func(t *testing.T) {
			codec, ok := LookupProtocolCodec(protocol)
			if !ok {
				t.Fatal("missing client codec")
			}
			target := ProtocolChat
			if protocol == target {
				target = ProtocolMessages
			}
			w := httptest.NewRecorder()
			encoder := codec.NewStreamEncoder(w, &IRCodecState{
				OriginProtocol: protocol, TargetProtocol: target, Stream: true, IncludeUsage: true,
			})
			c := NewStreamOutputCounter(string(protocol))
			for _, tc := range []struct {
				event CanonicalStreamEvent
				want  int
			}{
				{CanonicalStreamEvent{Kind: StreamEventStart, ID: "example"}, 0},
				{CanonicalStreamEvent{Kind: StreamEventTextDelta, Text: "a"}, 1},
				{CanonicalStreamEvent{Kind: StreamEventTextDelta, Text: "b"}, 1},
				{CanonicalStreamEvent{Kind: StreamEventTextDelta, Text: "cd汉😀"}, 3},
				{CanonicalStreamEvent{Kind: StreamEventTerminal, StopReason: StopEndTurn, Usage: map[string]float64{"output_tokens": 42}}, 3},
			} {
				before := w.Body.Len()
				if err := encoder.WriteEvent(tc.event); err != nil {
					t.Fatal(err)
				}
				c.Feed(w.Body.Bytes()[before:])
				if got := c.Tokens(); got != tc.want {
					t.Fatalf("after %s: got %d tokens, want %d", tc.event.Kind, got, tc.want)
				}
			}
			if err := encoder.Close(nil); err != nil {
				t.Fatal(err)
			}
			// A short write ending anywhere in a UTF-8 character, CRLF or
			// SSE separator must give the same total once the rest arrives.
			wire := bytes.ReplaceAll(w.Body.Bytes(), []byte("\n"), []byte("\r\n"))
			split := NewStreamOutputCounter(string(protocol))
			for _, b := range wire {
				buf := []byte{b}
				split.Feed(buf)
				clear(buf)
			}
			if got := split.Tokens(); got != 3 {
				t.Fatalf("fragmented stream: got %d tokens, want 3", got)
			}
		})
	}
}

func TestStreamOutputNative(t *testing.T) {
	wire, err := os.ReadFile("testdata/sse/stepfun/stream_reasoning_cached.sse")
	if err != nil {
		t.Fatal(err)
	}
	c := NewStreamOutputCounter("openai-chat")
	c.Feed(wire)
	if got := c.Tokens(); got != 12 {
		t.Errorf("48 ASCII bytes of reasoning and text: got %d tokens, want 12", got)
	}
	for _, tc := range []struct {
		protocol, data string
		want           int
	}{
		{"chat", `{"choices":[{"delta":{"refusal":"a"}},{"delta":{"tool_calls":[{"function":{"name":"ignored","arguments":"bcd"}}]}}]}`, 1},
		{"chat", `{"error":{},"choices":[{"delta":{"content":"fake"}}]}`, 0},
		{"chat", `{"choices":[{"delta":{"role":"assistant"}}],"usage":{"completion_tokens":95}}`, 0},
		{"messages", `{"type":"content_block_start","content_block":{"type":"text","text":"hello"}}`, 2},
		{"messages", `{"type":"content_block_delta","delta":{"type":"thinking_delta","thinking":"推理"}}`, 2},
		{"messages", `{"type":"content_block_delta","delta":{"type":"input_json_delta","partial_json":"{}"}}`, 1},
		{"messages", `{"type":"content_block_delta","delta":{"type":"signature_delta","signature":"sealed"}}`, 0},
		{"messages", `{"type":"message_delta","delta":{"type":"text_delta","text":"fake"},"usage":{"output_tokens":9}}`, 0},
		{"responses", `{"type":"response.refusal.delta","delta":"no"}`, 1},
		{"responses", `{"type":"response.function_call_arguments.delta","delta":"{}"}`, 1},
		{"responses", `{"type":"response.reasoning_summary_text.delta","delta":"think"}`, 2},
		{"responses", `{"type":"response.output_text.done","text":"replay","delta":"replay"}`, 0},
		{"responses", `{"type":"response.failed","delta":"error"}`, 0},
		{"gemini", `{"candidates":[{"content":{"parts":[{"text":"!"},{"text":"yes","thought":true,"thoughtSignature":"sealed"}]},"finishReason":"STOP"}]}`, 1},
		{"gemini", `{"candidates":[{"content":{"parts":[{"functionCall":{"name":"ignored","args":{"x":1}}}]}}]}`, 2},
		{"gemini", `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":{"candidatesTokenCount":123}}`, 0},
		{"unknown", `{"choices":[{"delta":{"content":"fake"}}]}`, 0},
	} {
		c := NewStreamOutputCounter(tc.protocol)
		c.Feed([]byte("data: " + tc.data + "\n\n"))
		if got := c.Tokens(); got != tc.want {
			t.Errorf("%s %s: got %d tokens, want %d", tc.protocol, tc.data, got, tc.want)
		}
	}
}

func TestStreamOutputOnlyDispatchedData(t *testing.T) {
	c := NewStreamOutputCounter("responses")
	const payload = "data: {\"type\":\"response.output_text.delta\",\r\ndata: \"delta\":\"test\"}\r\n"
	c.Feed([]byte(": ping\n\nevent: error\n" + payload + "\nevent: response.failed\n" + payload + "\ndata: invalid\n\n" + payload))
	if got := c.Tokens(); got != 0 {
		t.Fatalf("error, malformed data or incomplete frame counted as %d", got)
	}
	c.Feed([]byte("\r\n" + payload))
	if got := c.Tokens(); got != 1 {
		t.Fatalf("only one frame dispatched: got %d tokens, want 1", got)
	}
}

func TestStreamOutputMixedMedia(t *testing.T) {
	for _, tc := range []struct{ protocol, text, media string }{
		{"chat", `{"choices":[{"delta":{"content":"ok"}}]}`, `{"choices":[{"delta":{"audio":{"data":"YQ=="}}}]}`},
		{"chat", `{"choices":[{"delta":{"content":"ok"}}]}`, `{"choices":[{"delta":{"content":[{"type":"image_url"}]}}]}`},
		{"messages", `{"type":"content_block_delta","delta":{"type":"text_delta","text":"ok"}}`, `{"type":"content_block_start","content_block":{"type":"image"}}`},
		{"responses", `{"type":"response.output_text.delta","delta":"ok"}`, `{"type":"response.output_audio.delta","delta":"YQ=="}`},
		{"gemini", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`, `{"candidates":[{"content":{"parts":[{"inlineData":{"data":"YQ=="}}]}}]}`},
		{"gemini", `{"candidates":[{"content":{"parts":[{"text":"ok"}]}}]}`, `{"candidates":[{"content":{"parts":[{"fileData":{"mimeType":"audio/wav"}}]}}]}`},
	} {
		c := NewStreamOutputCounter(tc.protocol)
		c.Feed([]byte("data: " + tc.text + "\n\n"))
		if c.Tokens() != 1 {
			t.Errorf("%s: missing initial text", tc.protocol)
		}
		c.Feed([]byte("data: " + tc.media + "\n\ndata: " + tc.text + "\n\n"))
		if c.Tokens() != 0 {
			t.Errorf("%s: mixed media must prevent a text-only estimate", tc.protocol)
		}
	}
}

func TestStreamOutputFrameLimit(t *testing.T) {
	const delta = "data: {\"type\":\"content_block_delta\",\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n"
	c := NewStreamOutputCounter("messages")
	c.Feed([]byte(delta[:len(delta)-1]))
	c.Feed([]byte("\n"))
	if c.partial != nil || c.Tokens() != 1 {
		t.Fatal("completed split event was retained or miscounted")
	}
	c.Feed([]byte("data: "))
	c.Feed(make([]byte, maxMessagesSSEFrameBytes))
	c.Feed([]byte("\n\n" + delta))
	if c.partial != nil || c.Tokens() != 0 {
		t.Fatal("oversized event retained or estimate still available")
	}
}

func TestStreamOutputTextEstimate(t *testing.T) {
	for text, want := range map[string]int{"": 0, "abcd": 1, "abcde": 2, "汉😀a": 3} {
		if got := EstimateTextTokens(text); got != want {
			t.Errorf("got %d tokens, want %d", got, want)
		}
	}
}
