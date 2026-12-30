// Replay tests over sanitized SSE wire fixtures for StepFun, Cerebras, and
// Fireworks AI (Issue #402). Guards usage extraction, reasoning/content
// assembly, finish reason propagation, and INV-03 unknown-usage preservation.
package model

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestSSEProviderFixtures(t *testing.T) {
	cases := []struct {
		name              string
		fixture           string
		provider          string
		model             string
		wantUsage         pricing.Usage
		wantReasoning     string
		wantText          string
		wantStatus        string
		wantStopReason    string
		wantReasoningToks *float64
		wantNoUsage       bool
	}{
		{
			name:              "stepfun_step3_reasoning_cached",
			fixture:           "sse/stepfun/stream_reasoning_cached.sse",
			provider:          "stepfun",
			model:             "step-3",
			wantUsage:         pricing.Usage{"input_tokens": 56, "cache_read_tokens": 64, "output_tokens": 45},
			wantReasoning:     "Let me solve this step by step.",
			wantText:          "The answer is 42.",
			wantStatus:        "completed",
			wantStopReason:    "end_turn",
			wantReasoningToks: float64Ptr(28),
		},
		{
			name:           "cerebras_llama33_cached_time_info",
			fixture:        "sse/cerebras/stream_cached_time_info.sse",
			provider:       "cerebras",
			model:          "llama-3.3-70b",
			wantUsage:      pricing.Usage{"input_tokens": 48, "cache_read_tokens": 32, "output_tokens": 12},
			wantText:       "Fast inference ready.",
			wantStatus:     "completed",
			wantStopReason: "end_turn",
		},
		{
			name:              "fireworks_deepseek_v3_reasoning_cached",
			fixture:           "sse/fireworks/stream_reasoning_deepseek_v3.sse",
			provider:          "fireworks",
			model:             "accounts/fireworks/models/deepseek-v3",
			wantUsage:         pricing.Usage{"input_tokens": 50, "cache_read_tokens": 150, "output_tokens": 60},
			wantReasoning:     "Checking the input carefully.",
			wantText:          "All checks passed.",
			wantStatus:        "completed",
			wantStopReason:    "end_turn",
			wantReasoningToks: float64Ptr(22),
		},
		{
			name:           "fireworks_deepseek_v3_no_usage_stays_unknown",
			fixture:        "sse/fireworks/stream_no_usage.sse",
			provider:       "fireworks",
			model:          "accounts/fireworks/models/deepseek-v3",
			wantUsage:      nil,
			wantReasoning:  "Partial thought.",
			wantText:       "Done.",
			wantStatus:     "completed",
			wantStopReason: "end_turn",
			wantNoUsage:    true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rawBytes, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(tc.fixture)))
			if err != nil {
				t.Fatalf("read fixture %s: %v", tc.fixture, err)
			}

			origReq := channelRequest
			t.Cleanup(func() { channelRequest = origReq })
			channelRequest = func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"text/event-stream"}},
					Body:       io.NopCloser(bytes.NewReader(rawBytes)),
				}, nil
			}

			m := &manifest.Manifest{
				Kind:     manifest.KindModel,
				ID:       "model-sse-fixture-test",
				Catalog:  &manifest.Catalog{Source: "models.dev", Provider: tc.provider},
				Upstream: manifest.Upstream{Protocol: "openai-chat", URL: "https://provider.example/v1"},
				Meter:    []manifest.MeterDim{{Dim: "tokens", Price: manifest.Price{From: "catalog"}}},
			}

			// 1. Native Chat Proxy metering & passthrough.
			chatRec := httptest.NewRecorder()
			gotUsage, status, err := Proxy(context.Background(), m, tc.model, map[string]any{
				"stream":   true,
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}, chatRec, true)
			if err != nil || status != http.StatusOK {
				t.Fatalf("Proxy status=%d err=%v", status, err)
			}
			if !maps.Equal(gotUsage, tc.wantUsage) || (gotUsage == nil) != (tc.wantUsage == nil) {
				t.Fatalf("Proxy usage = %v (nil=%v), want %v (nil=%v)", gotUsage, gotUsage == nil, tc.wantUsage, tc.wantUsage == nil)
			}

			// 2. Responses translation (verifies reasoning, text, finish status, usage, and reasoning_tokens).
			respRec := httptest.NewRecorder()
			respUsage, respStatus, err := ProxyResponsesViaChat(
				context.Background(),
				m,
				tc.model,
				map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
				map[string]any{"model": "public/" + tc.model, "stream": true},
				respRec,
			)
			if err != nil || respStatus != http.StatusOK {
				t.Fatalf("ProxyResponsesViaChat status=%d err=%v", respStatus, err)
			}
			if !maps.Equal(respUsage, tc.wantUsage) || (respUsage == nil) != (tc.wantUsage == nil) {
				t.Fatalf("Responses usage = %v (nil=%v), want %v (nil=%v)", respUsage, respUsage == nil, tc.wantUsage, tc.wantUsage == nil)
			}

			var respObj map[string]any
			for line := range strings.SplitSeq(respRec.Body.String(), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var ev map[string]any
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatalf("decode Responses SSE frame: %v", err)
				}
				if typ, _ := ev["type"].(string); typ == "response.completed" || typ == "response.incomplete" || typ == "response.failed" {
					respObj, _ = ev["response"].(map[string]any)
				}
			}
			if respObj == nil {
				t.Fatalf("missing Responses terminal event in:\n%s", respRec.Body.String())
			}
			if gotStatus, _ := respObj["status"].(string); gotStatus != tc.wantStatus {
				t.Fatalf("Responses status = %q, want %q", gotStatus, tc.wantStatus)
			}
			var gotReasoning, gotText string
			if outputs, ok := respObj["output"].([]any); ok {
				for _, rawItem := range outputs {
					item, _ := rawItem.(map[string]any)
					switch item["type"] {
					case "reasoning":
						for _, rawPart := range item["summary"].([]any) {
							part, _ := rawPart.(map[string]any)
							s, _ := part["text"].(string)
							gotReasoning += s
						}
					case "message":
						for _, rawPart := range item["content"].([]any) {
							part, _ := rawPart.(map[string]any)
							s, _ := part["text"].(string)
							gotText += s
						}
					}
				}
			}
			if gotReasoning != tc.wantReasoning {
				t.Fatalf("Responses reasoning = %q, want %q", gotReasoning, tc.wantReasoning)
			}
			if gotText != tc.wantText {
				t.Fatalf("Responses text = %q, want %q", gotText, tc.wantText)
			}
			respWireUsage, hasRespUsage := respObj["usage"].(map[string]any)
			if tc.wantNoUsage {
				if hasRespUsage && len(respWireUsage) > 0 {
					t.Fatalf("INV-03 violated: expected absent Responses usage, got %v", respWireUsage)
				}
			} else {
				if !hasRespUsage {
					t.Fatalf("expected Responses wire usage, got none in %v", respObj)
				}
				if tc.wantReasoningToks != nil {
					details, _ := respWireUsage["output_tokens_details"].(map[string]any)
					if got, ok := details["reasoning_tokens"].(float64); !ok || got != *tc.wantReasoningToks {
						t.Fatalf("Responses reasoning_tokens = %v (ok=%v), want %v", details["reasoning_tokens"], ok, *tc.wantReasoningToks)
					}
				}
			}

			// 3. Anthropic Messages SSE translation.
			msgRec := httptest.NewRecorder()
			tw := NewSSETranslator(msgRec, "public/"+tc.model)
			_, _, pErr := Proxy(context.Background(), m, tc.model, map[string]any{
				"stream":   true,
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}, tw, true)
			if fErr := tw.Finish(pErr); fErr != nil {
				t.Fatalf("SSETranslator.Finish: %v", fErr)
			}
			var gotMsgText, gotStopReason string
			for line := range strings.SplitSeq(msgRec.Body.String(), "\n") {
				data, ok := strings.CutPrefix(line, "data: ")
				if !ok {
					continue
				}
				var ev map[string]any
				if err := json.Unmarshal([]byte(data), &ev); err != nil {
					t.Fatalf("decode Messages SSE frame: %v", err)
				}
				switch ev["type"] {
				case "content_block_delta":
					delta, _ := ev["delta"].(map[string]any)
					if delta["type"] == "text_delta" {
						s, _ := delta["text"].(string)
						gotMsgText += s
					}
				case "message_delta":
					delta, _ := ev["delta"].(map[string]any)
					gotStopReason, _ = delta["stop_reason"].(string)
				}
			}
			if gotMsgText != tc.wantText {
				t.Fatalf("Messages text = %q, want %q", gotMsgText, tc.wantText)
			}
			if gotStopReason != tc.wantStopReason {
				t.Fatalf("Messages stop_reason = %q, want %q", gotStopReason, tc.wantStopReason)
			}

			// 4. Gemini translation (fourth SSE reader).
			gemRec := httptest.NewRecorder()
			gemUsage, gemStatus, gErr := ProxyGeminiViaChat(
				context.Background(),
				m,
				tc.model,
				map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
				"public/"+tc.model,
				true,
				gemRec,
			)
			if gErr != nil || gemStatus != http.StatusOK {
				t.Fatalf("ProxyGeminiViaChat status=%d err=%v", gemStatus, gErr)
			}
			if !maps.Equal(gemUsage, tc.wantUsage) || (gemUsage == nil) != (tc.wantUsage == nil) {
				t.Fatalf("Gemini usage = %v (nil=%v), want %v (nil=%v)", gemUsage, gemUsage == nil, tc.wantUsage, tc.wantUsage == nil)
			}
			if tc.wantNoUsage {
				for line := range strings.SplitSeq(gemRec.Body.String(), "\n") {
					data, ok := strings.CutPrefix(line, "data: ")
					if !ok {
						continue
					}
					var ev map[string]any
					if err := json.Unmarshal([]byte(data), &ev); err != nil {
						t.Fatalf("decode Gemini SSE frame: %v", err)
					}
					if um, ok := ev["usageMetadata"].(map[string]any); ok && len(um) > 0 {
						t.Fatalf("INV-03 violated: expected absent Gemini usageMetadata, got %v", um)
					}
				}
			}
		})
	}
}

func float64Ptr(v float64) *float64 { return &v }
