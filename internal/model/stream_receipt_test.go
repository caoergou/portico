package model

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
)

func TestStreamReceiptGuard(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol Protocol
		frame    string
		allow    bool
	}{
		{"absent", ProtocolChat, `{"choices":[{"delta":{"content":"ok"}}]}`, true},
		{"null", ProtocolChat, `{"choices":[],"usage":null}`, true},
		{"empty", ProtocolChat, `{"choices":[],"usage":{}}`, true},
		{"reported zero", ProtocolChat, `{"choices":[],"usage":{"prompt_tokens":0}}`, true},
		{"negative", ProtocolChat, `{"choices":[],"usage":{"completion_tokens":-1}}`, false},
		{"fraction", ProtocolChat, `{"choices":[{"usage":{"prompt_tokens":0.1}}]}`, false},
		{"unknown", ProtocolChat, `{"choices":[],"usage":{"credits":2}}`, false},
		{"mixed units", ProtocolChat, `{"choices":[],"usage":{"prompt_tokens":2,"credits":3}}`, false},
		{"escaped key", ProtocolChat, `{"\u0075sage":{"prompt_tokens":-2}}`, false},
		{"broken object", ProtocolChat, `{"usage":{"prompt_tokens":3`, false},
		{"duplicate", ProtocolChat, `{"choices":[],"usage":{"completion_tokens":-2,"completion_tokens":3}}`, false},
		{"impossible cache", ProtocolChat, `{"choices":[],"usage":{"prompt_tokens":2,"cached_tokens":3}}`, false},
		{"total below prompt", ProtocolChat, `{"choices":[],"usage":{"prompt_tokens":17,"total_tokens":0}}`, false},
		{"valid aggregate", ProtocolChat, `{"choices":[],"usage":{"total_tokens":18,"prompt_tokens":17,"cached_tokens":3}}`, true},
		{"nested total", ProtocolChat, `{"choices":[],"usage":{"prompt_tokens":17,"prompt_tokens_details":{"total_tokens":9}}}`, false},
		{"unmeasured reasoning", ProtocolChat, `{"choices":[],"usage":{"prompt_tokens":17,"completion_tokens_details":{"reasoning_tokens":9}}}`, false},
		{"total below output", ProtocolResponses, `{"type":"response.created","response":{"id":"r","status":"in_progress","usage":{"output_tokens":9,"total_tokens":8}}}`, false},
		{"total below thoughts", ProtocolGemini, `{"usageMetadata":{"totalTokenCount":8,"candidatesTokenCount":7,"thoughtsTokenCount":2}}`, false},
		{"partial message", ProtocolMessages, `{"type":"message_start","message":{"id":"m","usage":{"input_tokens":7}}}`, true},
		{"unknown message", ProtocolMessages, `{"type":"message_start","message":{"id":"m","usage":{"credits":2}}}`, false},
		{"broken string", ProtocolMessages, `{"type":"message_delta","usage":{"output_tokens":"?"}}`, false},
		{"partial response", ProtocolResponses, `{"type":"response.created","response":{"id":"r","status":"in_progress","usage":{"input_tokens":7}}}`, true},
		{"bad response", ProtocolResponses, `{"type":"response.created","response":{"usage":{"output_tokens":null}}}`, false},
		{"thoughts without candidates", ProtocolGemini, `{"usageMetadata":{"thoughtsTokenCount":0}}`, false},
		{"tools without prompt", ProtocolGemini, `{"usageMetadata":{"toolUsePromptTokenCount":3}}`, false},
		{"partial Gemini", ProtocolGemini, `{"usageMetadata":{"promptTokenCount":8}}`, true},
		{"overflow Gemini", ProtocolGemini, `{"usageMetadata":{"promptTokenCount":9007199254740992}}`, false},
		{"overflow sum", ProtocolGemini, `{"usageMetadata":{"promptTokenCount":1,"thoughtsTokenCount":1,"candidatesTokenCount":9007199254740991}}`, false},
		{"unknown Gemini", ProtocolGemini, `{"usageMetadata":{"credits":1}}`, false},
	} {
		for _, path := range []string{"relay", "codec"} {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				ctx, report := ObserveExchange(t.Context(), false)
				r := strings.NewReader("data: " + tc.frame + "\n\n")
				w := httptest.NewRecorder()
				var u pricing.Usage
				if path == "codec" {
					codec, _ := LookupProtocolCodec(tc.protocol)
					state := &IRCodecState{OriginProtocol: ProtocolChat, TargetProtocol: tc.protocol, Stream: true}
					u, _ = codec.DecodeStream(ctx, r, state, func(CanonicalStreamEvent) error { return nil })
				} else {
					switch tc.protocol {
					case ProtocolChat:
						u, _ = relayWithHooks(report, r, w, nil, string(tc.protocol), "")
					case ProtocolMessages:
						u, _ = readMessagesStreamWithReport(r, report, func(messageEvent, []byte) error { return nil })
					case ProtocolResponses:
						u, _ = relayResponsesWithHooks(report, r, w, false, nil, "")
					case ProtocolGemini:
						u, _ = relayGemini(r, w, 200, nil, report)
					}
				}
				if got := report.CanEstimateStreamUsage(u); got != tc.allow {
					t.Errorf("allow estimate=%v, want %v", got, tc.allow)
				}
			})
		}
	}
}

func TestStreamReceiptGuardUntrusted(t *testing.T) {
	ctx, report := ObserveExchange(t.Context(), false)
	codec, _ := LookupProtocolCodec(ProtocolMessages)
	state := &IRCodecState{OriginProtocol: ProtocolChat, TargetProtocol: ProtocolMessages, Stream: true}
	// The cross-protocol decoder rejects message_start without a message ID.
	r := strings.NewReader("data: " + `{"type":"message_start","message":{"usage":{"input_tokens":7}}}` + "\n\n")
	u, err := codec.DecodeStream(ctx, r, state, func(CanonicalStreamEvent) error { return nil })
	if err == nil || report.CanEstimateStreamUsage(u) {
		t.Fatal("a discarded input receipt must not be replaced by an estimate")
	}
}

func TestStreamReceiptGuardSplit(t *testing.T) {
	_, report := ObserveExchange(t.Context(), false)
	report.observeStreamReceipt(ProtocolChat, []byte(`{"usage":{"prompt_tokens":4}}`))
	report.observeStreamReceipt(ProtocolChat, []byte(`{"usage":{"cached_tokens":9}}`))
	if report.CanEstimateStreamUsage(pricing.Usage{"input_tokens": 4, "cache_read_tokens": 9}) {
		t.Fatal("an impossible cumulative cache split allowed an estimate")
	}
	report.observeStreamReceipt(ProtocolChat, []byte(`{"usage":{"prompt_tokens":10}}`))
	if report.CanEstimateStreamUsage(pricing.Usage{"input_tokens": 1, "cache_read_tokens": 9}) {
		t.Fatal("a subsequent snapshot must not re-enable estimation")
	}
}

func TestStreamReceiptLargeDelta(t *testing.T) {
	for _, tc := range []struct {
		name, first, receipt string
		allow                bool
	}{
		{"plain", "a", "", true},
		{"usage prefix", "u", "", true},
		{"reported input", "a", `,"usage":{"prompt_tokens":7}`, true},
		{"invalid input", "a", `,"usage":{"prompt_tokens":-1}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, report := ObserveExchange(t.Context(), false)
			content := tc.first + strings.Repeat("a", 1<<20)
			frame := "data: " + `{"choices":[{"index":0,"delta":{"content":"` + content + `"}}]` + tc.receipt + "}\n\n"
			w := httptest.NewRecorder()
			usage, err := relayWithHooks(report, strings.NewReader(frame), w, nil, string(ProtocolChat), "")
			if err == nil || w.Body.String() != frame {
				t.Fatal("expected the whole delta before the interruption")
			}
			count := NewStreamOutputCounter(string(ProtocolChat))
			count.Feed(w.Body.Bytes())
			if count.Tokens() != 262145 || report.CanEstimateStreamUsage(usage) != tc.allow {
				t.Fatalf("tokens=%d, allowed=%v, want 262145 and %v", count.Tokens(), report.CanEstimateStreamUsage(usage), tc.allow)
			}
		})
	}
}

func TestStreamReceiptBreakdown(t *testing.T) {
	for _, tc := range []struct {
		name          string
		protocol      Protocol
		first, second string
		usage         pricing.Usage
	}{
		{"thoughts", ProtocolGemini, `{"usageMetadata":{"thoughtsTokenCount":2}}`, `{"usageMetadata":{"candidatesTokenCount":4}}`, pricing.Usage{"output_tokens": 6}},
		{"tool input", ProtocolGemini, `{"usageMetadata":{"toolUsePromptTokenCount":3}}`, `{"usageMetadata":{"promptTokenCount":4}}`, pricing.Usage{"input_tokens": 7}},
		{"reasoning", ProtocolChat, `{"usage":{"completion_tokens_details":{"reasoning_tokens":2}}}`, `{"usage":{"completion_tokens":4}}`, pricing.Usage{"output_tokens": 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, report := ObserveExchange(t.Context(), false)
			report.observeStreamReceipt(tc.protocol, []byte(tc.first))
			if report.CanEstimateStreamUsage(tc.usage) {
				t.Error("a breakdown alone was treated as a complete count")
			}
			report.observeStreamReceipt(tc.protocol, []byte(tc.second))
			if !report.CanEstimateStreamUsage(tc.usage) {
				t.Error("a subsequent complete count should allow estimating the other dimension")
			}
		})
	}
}
