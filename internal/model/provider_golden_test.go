// Golden tests over recorded provider streams and completions (Moonshot,
// Alibaba Cloud Model Studio, DeepSeek).
//
// Fixture provenance and Apache-2.0 licence notice:
//
//	https://github.com/vercel/ai/tree/79d95b1053bb2bead60a96c13a6d04ad849f217d/packages
//	Copyright 2023 Vercel, Inc. Licensed under the Apache License, Version 2.0.
//	See internal/model/testdata/README.md and ACKNOWLEDGMENTS.md.
//
// Golden update switch (.agents/rules/protocol.md P5):
//
//	go test ./internal/model -run TestProviderRecordedGoldenFixtures -update-golden
//
// Never edit testdata/golden/*.golden.json by hand.
package model

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

var updateGolden = flag.Bool("update-golden", false, "regenerate golden snapshots under testdata/golden/")

var (
	reTollarchRespID = regexp.MustCompile(`"resp_tollarch_[0-9]+"`)
	reTollarchMsgID  = regexp.MustCompile(`"msg_tollarch_[0-9]+"`)
	reCreatedAt      = regexp.MustCompile(`"created_at":\s*[0-9]+`)
)

type goldenSnapshot struct {
	Fixture             string         `json:"fixture"`
	Stream              bool           `json:"stream"`
	MeteredUsage        pricing.Usage  `json:"metered_usage"`
	ResponsesStatus     string         `json:"responses_status,omitempty"`
	ResponsesReasoning  string         `json:"responses_reasoning,omitempty"`
	ResponsesText       string         `json:"responses_text,omitempty"`
	ResponsesToolCalls  []string       `json:"responses_tool_calls,omitempty"`
	ResponsesWireUsage  map[string]any `json:"responses_wire_usage,omitempty"`
	MessagesStopReason  string         `json:"messages_stop_reason,omitempty"`
	MessagesText        string         `json:"messages_text,omitempty"`
	MessagesToolCalls   []string       `json:"messages_tool_calls,omitempty"`
	MessagesWireUsage   map[string]any `json:"messages_wire_usage,omitempty"`
	GeminiWireUsage     map[string]any `json:"gemini_wire_usage,omitempty"`
	CatalogProvider     string         `json:"catalog_provider,omitempty"`
	CatalogModel        string         `json:"catalog_model,omitempty"`
	SettledMicrodollars *int64         `json:"settled_microdollars,omitempty"`
	CostPending         bool           `json:"cost_pending"`
}

func TestProviderRecordedGoldenFixtures(t *testing.T) {
	cat := catalog.NewEmbedded()

	int64Ptr := func(v int64) *int64 { return &v }

	cases := []struct {
		name            string
		fixture         string
		stream          bool
		catalogProvider string
		catalogModel    string
		wantUsage       pricing.Usage
		wantReasoning   string
		wantText        string
		wantTools       []string
		wantMicros      *int64
		wantPending     bool
	}{
		{
			name:            "moonshot_text_completion",
			fixture:         "moonshot/text.json",
			stream:          false,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k3",
			wantUsage:       pricing.Usage{"input_tokens": 9, "output_tokens": 5},
			wantText:        "Hello, world!",
			// kimi-k3: input $3/1M, output $15/1M -> 9*3 + 5*15 = 102 µ$
			wantMicros:  int64Ptr(102),
			wantPending: false,
		},
		{
			name:            "moonshot_reasoning_top_level_cached_tokens",
			fixture:         "moonshot/reasoning_cached.json",
			stream:          false,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k2.6",
			wantUsage:       pricing.Usage{"input_tokens": 10, "cache_read_tokens": 10, "output_tokens": 30},
			wantReasoning:   "Let me count the letters carefully.",
			wantText:        "There are three.",
			// kimi-k2.6: input $0.95/1M, cache_read $0.16/1M, output $4/1M
			// (10*950_000 + 10*160_000 + 30*4_000_000) / 1e6 = 131.1 µ$ -> 131 µ$
			// (Unfixed plain-input pricing would wrongly charge 20*0.95 + 30*4 = 139 µ$)
			wantMicros:  int64Ptr(131),
			wantPending: false,
		},
		{
			name:            "moonshot_stream_reasoning",
			fixture:         "moonshot/stream_reasoning.sse",
			stream:          true,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k3",
			wantUsage:       pricing.Usage{"input_tokens": 9, "output_tokens": 12},
			wantReasoning:   "Thinking aloud. ",
			wantText:        "Hello!",
			// kimi-k3: 9*3 + 12*15 = 207 µ$
			wantMicros:  int64Ptr(207),
			wantPending: false,
		},
		{
			name:            "moonshot_stream_choice_usage",
			fixture:         "moonshot/stream_choice_usage.sse",
			stream:          true,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k2.6",
			wantUsage:       pricing.Usage{"input_tokens": 12, "output_tokens": 5},
			wantText:        "OK.",
			// kimi-k2.6: (12*950_000 + 5*4_000_000)/1e6 = 31.4 µ$ -> 31 µ$
			wantMicros:  int64Ptr(31),
			wantPending: false,
		},
		{
			name:            "moonshot_stream_usage_precedence",
			fixture:         "moonshot/stream_usage_precedence.sse",
			stream:          true,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k2.6",
			wantUsage:       pricing.Usage{"input_tokens": 99, "output_tokens": 33},
			wantText:        "OK",
			// kimi-k2.6: (99*950_000 + 33*4_000_000)/1e6 = 226.05 µ$ -> 226 µ$
			wantMicros:  int64Ptr(226),
			wantPending: false,
		},
		{
			name:            "moonshot_stream_tool_call",
			fixture:         "moonshot/stream_tool_call.sse",
			stream:          true,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k3",
			wantUsage:       pricing.Usage{"input_tokens": 30, "output_tokens": 12},
			wantTools:       []string{`call_abc123:get_weather:{"city":"Paris"}`},
			// kimi-k3: 30*3 + 12*15 = 270 µ$
			wantMicros:  int64Ptr(270),
			wantPending: false,
		},
		{
			name:            "moonshot_stream_without_usage_stays_unknown",
			fixture:         "moonshot/stream_no_usage.sse",
			stream:          true,
			catalogProvider: "moonshotai",
			catalogModel:    "kimi-k2.6",
			wantUsage:       nil,
			wantText:        "OK.",
			wantMicros:      nil,
			wantPending:     true,
		},
		{
			name:            "alibaba_stream_reasoning",
			fixture:         "alibaba/stream_reasoning.sse",
			stream:          true,
			catalogProvider: "alibaba",
			catalogModel:    "qwen3.8-max",
			wantUsage:       pricing.Usage{"input_tokens": 24, "cache_read_tokens": 0, "output_tokens": 1355},
			wantReasoning:   `We are asked: "How many`,
			wantText:        `The word **"strawberry"**3**`,
			// qwen3.8-max: input $2/1M, cache_read $0.25/1M, output $6/1M -> 24*2 + 1355*6 = 8178 µ$
			wantMicros:  int64Ptr(8178),
			wantPending: false,
		},
		{
			name:            "alibaba_stream_tool_call",
			fixture:         "alibaba/stream_tool_call.sse",
			stream:          true,
			catalogProvider: "alibaba",
			catalogModel:    "qwen-plus",
			wantUsage:       pricing.Usage{"input_tokens": 295, "cache_read_tokens": 0, "output_tokens": 22},
			wantTools:       []string{`call_eee11723464a4b9eb8cee71d:weather:{"location": "San Francisco"}`},
			// qwen-plus: input $0.40/1M, output $1.20/1M -> (295*400_000 + 22*1_200_000)/1e6 = 144.4 µ$ -> 144 µ$
			wantMicros:  int64Ptr(144),
			wantPending: false,
		},
		{
			name:            "alibaba_explicit_cache_write",
			fixture:         "alibaba/explicit_cache_write.json",
			stream:          false,
			catalogProvider: "alibaba",
			catalogModel:    "qwen-plus",
			wantUsage: pricing.Usage{
				"input_tokens":       256,
				"cache_read_tokens":  0,
				"cache_write_tokens": 2048,
				"output_tokens":      128,
			},
			wantText: "Summary ready.",
			// qwen-plus: input $0.40/1M, cache_read $0.08/1M, cache_write $0.50/1M, output $1.20/1M
			// (256*400_000 + 0*80_000 + 2048*500_000 + 128*1_200_000)/1e6
			// = (102_400_000 + 1_024_000_000 + 153_600_000)/1e6 = 1280 µ$
			// (Unfixed plain-input pricing would wrongly charge (2304*0.40 + 128*1.20) = 1075.2 -> 1075 µ$)
			wantMicros:  int64Ptr(1280),
			wantPending: false,
		},
		{
			name:            "alibaba_qwen4_stream_explicit_cache_dual_fields",
			fixture:         "alibaba/stream_explicit_cache_qwen4.sse",
			stream:          true,
			catalogProvider: "alibaba",
			catalogModel:    "qwen4-max",
			wantUsage: pricing.Usage{
				"input_tokens":       256,
				"cache_read_tokens":  256,
				"cache_write_tokens": 2048,
				"output_tokens":      64,
			},
			wantReasoning: "Checking cached prefix.",
			wantText:      "Done.",
			// qwen4-max: input $1.413/1M, cache_read $0.071/1M, cache_write $1.767/1M, output $4.24/1M
			// (256*1_413_000 + 256*71_000 + 2048*1_767_000 + 64*4_240_000)/1e6
			// = (361_728_000 + 18_176_000 + 3_618_816_000 + 271_360_000)/1e6 = 4270.08 -> 4270 µ$
			wantMicros:  int64Ptr(4270),
			wantPending: false,
		},
		{
			name:            "alibaba_implicit_cache_hit_keeps_cache_write_absent",
			fixture:         "alibaba/implicit_cache_hit.json",
			stream:          false,
			catalogProvider: "alibaba",
			catalogModel:    "qwen-plus",
			wantUsage: pricing.Usage{
				"input_tokens":      971,
				"cache_read_tokens": 2048,
				"output_tokens":     104,
			},
			wantText: "I am a large-scale language model developed by Alibaba Cloud. My name is Qwen.",
			// qwen-plus: (971*400_000 + 2048*80_000 + 104*1_200_000)/1e6
			// = (388_400_000 + 163_840_000 + 124_800_000)/1e6 = 677.04 -> 677 µ$
			wantMicros:  int64Ptr(677),
			wantPending: false,
		},
		{
			name:            "deepseek_reasoning_completion",
			fixture:         "deepseek/reasoning.json",
			stream:          false,
			catalogProvider: "deepseek",
			catalogModel:    "deepseek-flash",
			wantUsage: pricing.Usage{
				"input_tokens":      18,
				"cache_read_tokens": 0,
				"output_tokens":     345,
			},
			wantText: `The word "strawberry" contains three instances of the letter "r": one after the "t" and two before the "y".`,
			// deepseek-flash: peak price: input $0.30/1M, cache_read $0.006/1M, output $1.20/1M
			// (18*300_000 + 345*1_200_000)/1e6 = 419.4 -> 419 µ$
			wantMicros:  int64Ptr(419),
			wantPending: false,
		},
		{
			name:            "deepseek_reasoning_tool_cached_completion",
			fixture:         "deepseek/reasoning_tool_cached.json",
			stream:          false,
			catalogProvider: "deepseek",
			catalogModel:    "deepseek-flash",
			wantUsage: pricing.Usage{
				"input_tokens":      19,
				"cache_read_tokens": 320,
				"output_tokens":     92,
			},
			wantTools: []string{`call_00_9V0vrf86Pc9aelHCJMZqnJBo:weather:{"location": "San Francisco"}`},
			// deepseek-flash: (19*300_000 + 320*6_000 + 92*1_200_000)/1e6
			// = (5_700_000 + 1_920_000 + 110_400_000)/1e6 = 118.02 -> 118 µ$
			wantMicros:  int64Ptr(118),
			wantPending: false,
		},
		{
			name:            "deepseek_stream_reasoning_tool_cached",
			fixture:         "deepseek/stream_reasoning_tool_cached.sse",
			stream:          true,
			catalogProvider: "deepseek",
			catalogModel:    "deepseek-flash",
			wantUsage: pricing.Usage{
				"input_tokens":      19,
				"cache_read_tokens": 320,
				"output_tokens":     83,
			},
			wantReasoning: `The user is asking for the weather in San Francisco. I need to use the weather tool to get this information. Let me invoke the weather tool with the location parameter set to "San Francisco".`,
			wantTools:     []string{`call_00_ioIn7yN9p1ZOMNpDLwd4MgAF:weather:{"location": "San Francisco"}`},
			// deepseek-flash: (19*300_000 + 320*6_000 + 83*1_200_000)/1e6
			// = (5_700_000 + 1_920_000 + 99_600_000)/1e6 = 107.22 -> 107 µ$
			wantMicros:  int64Ptr(107),
			wantPending: false,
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
			contentType := "application/json"
			if tc.stream {
				contentType = "text/event-stream"
			}
			channelRequest = func(_ *manifest.Manifest, _ *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {contentType}},
					Body:       io.NopCloser(bytes.NewReader(rawBytes)),
				}, nil
			}

			m := &manifest.Manifest{
				Kind:     manifest.KindModel,
				ID:       "model-golden-test",
				Catalog:  &manifest.Catalog{Source: "models.dev", Provider: tc.catalogProvider},
				Upstream: manifest.Upstream{Protocol: "openai-chat", URL: "https://provider.example/v1"},
				Meter:    []manifest.MeterDim{{Dim: "tokens", Price: manifest.Price{From: "catalog"}}},
			}

			// 1. Native Chat Proxy metering & passthrough.
			chatRec := httptest.NewRecorder()
			gotUsage, status, err := Proxy(context.Background(), m, tc.catalogModel, map[string]any{
				"stream":   tc.stream,
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}, chatRec, true)
			if err != nil || status != http.StatusOK {
				t.Fatalf("Proxy status=%d err=%v", status, err)
			}
			if !maps.Equal(gotUsage, tc.wantUsage) || (gotUsage == nil) != (tc.wantUsage == nil) {
				t.Fatalf("metered usage = %v (nil=%v), want %v (nil=%v)", gotUsage, gotUsage == nil, tc.wantUsage, tc.wantUsage == nil)
			}

			// 2. Responses translation (verifies reasoning_content, tool_calls, and usage projection).
			respRec := httptest.NewRecorder()
			respUsage, respStatus, err := ProxyResponsesViaChat(
				context.Background(),
				m,
				tc.catalogModel,
				map[string]any{"stream": tc.stream, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
				map[string]any{"model": "public/" + tc.catalogModel, "stream": tc.stream},
				respRec,
			)
			if err != nil || respStatus != http.StatusOK {
				t.Fatalf("ProxyResponsesViaChat status=%d err=%v", respStatus, err)
			}
			if !maps.Equal(respUsage, tc.wantUsage) || (respUsage == nil) != (tc.wantUsage == nil) {
				t.Fatalf("Responses metered usage = %v, want %v", respUsage, tc.wantUsage)
			}

			// 3. Anthropic Messages translation (SSETranslator / OpenAIToAnthropic).
			msgRec := httptest.NewRecorder()
			if tc.stream {
				tw := NewSSETranslator(msgRec, "public/"+tc.catalogModel)
				_, _, pErr := Proxy(context.Background(), m, tc.catalogModel, map[string]any{
					"stream":   true,
					"messages": []any{map[string]any{"role": "user", "content": "hi"}},
				}, tw, true)
				if fErr := tw.Finish(pErr); fErr != nil {
					t.Fatalf("SSETranslator.Finish: %v", fErr)
				}
			} else {
				translated, tErr := OpenAIToAnthropic(rawBytes, "public/"+tc.catalogModel)
				if tErr != nil {
					t.Fatalf("OpenAIToAnthropic: %v", tErr)
				}
				_, _ = msgRec.Write(translated)
			}

			// 3b. Gemini translation (ProxyGeminiViaChat) exercises the fourth Chat stream/completion reader.
			gemRec := httptest.NewRecorder()
			gemUsage, gemStatus, gErr := ProxyGeminiViaChat(
				context.Background(),
				m,
				tc.catalogModel,
				map[string]any{"stream": tc.stream, "messages": []any{map[string]any{"role": "user", "content": "hi"}}},
				"public/"+tc.catalogModel,
				tc.stream,
				gemRec,
			)
			if gErr != nil || gemStatus != http.StatusOK {
				t.Fatalf("ProxyGeminiViaChat status=%d err=%v", gemStatus, gErr)
			}
			if !maps.Equal(gemUsage, tc.wantUsage) || (gemUsage == nil) != (tc.wantUsage == nil) {
				t.Fatalf("Gemini metered usage = %v, want %v", gemUsage, tc.wantUsage)
			}

			// 4. Managed RateCard/Catalog pricing & settlement check (INV-03).
			rates := pricing.ResolveModelRates(nil, cat, tc.catalogProvider, tc.catalogModel)
			var mic *int64
			var pending bool
			if len(gotUsage) == 0 {
				pending = true
			} else {
				mic, _, pending = pricing.ComputeMicrodollars(rates, gotUsage)
			}
			if pending != tc.wantPending {
				t.Fatalf("costPending = %v, want %v (rates=%+v usage=%v)", pending, tc.wantPending, rates, gotUsage)
			}
			if (mic == nil) != (tc.wantMicros == nil) || (mic != nil && *mic != *tc.wantMicros) {
				var gotVal, wantVal any
				if mic != nil {
					gotVal = *mic
				}
				if tc.wantMicros != nil {
					wantVal = *tc.wantMicros
				}
				t.Fatalf("settled microdollars = %v, want %v", gotVal, wantVal)
			}

			// Static manifest pricing must also price every reported dimension when the catalog has a rate.
			if len(gotUsage) > 0 {
				staticDims := pricing.Price(m, cat, tc.catalogModel, gotUsage)
				if len(staticDims) != len(gotUsage) {
					t.Fatalf("static dims len = %d (%+v), want %d (%v)", len(staticDims), staticDims, len(gotUsage), gotUsage)
				}
				for _, d := range staticDims {
					if d.PriceStatus != "known" {
						t.Fatalf("static dim %s remained %s on catalog model %s/%s: %+v", d.Dim, d.PriceStatus, tc.catalogProvider, tc.catalogModel, d)
					}
				}
			}

			snap := buildGoldenSnapshot(t, tc.fixture, tc.stream, gotUsage, respRec.Body.Bytes(), msgRec.Body.Bytes(), gemRec.Body.Bytes(), tc.catalogProvider, tc.catalogModel, mic, pending)
			if tc.wantReasoning != "" && !strings.HasPrefix(snap.ResponsesReasoning, tc.wantReasoning) {
				t.Fatalf("Responses reasoning = %q, want prefix %q", snap.ResponsesReasoning, tc.wantReasoning)
			}
			if tc.wantText != "" && snap.ResponsesText != tc.wantText {
				t.Fatalf("Responses text = %q, want %q", snap.ResponsesText, tc.wantText)
			}
			if len(tc.wantTools) > 0 && strings.Join(snap.ResponsesToolCalls, "|") != strings.Join(tc.wantTools, "|") {
				t.Fatalf("Responses tool calls = %v, want %v", snap.ResponsesToolCalls, tc.wantTools)
			}

			goldenPath := filepath.Join("testdata", "golden", tc.name+".golden.json")
			encoded, err := json.MarshalIndent(snap, "", "  ")
			if err != nil {
				t.Fatalf("marshal golden snapshot: %v", err)
			}
			encoded = append(encoded, '\n')
			if *updateGolden {
				if err := os.WriteFile(goldenPath, encoded, 0o644); err != nil {
					t.Fatalf("write golden %s: %v", goldenPath, err)
				}
				return
			}
			wantGolden, err := os.ReadFile(goldenPath)
			if err != nil {
				t.Fatalf("read golden %s (run with -update-golden to generate): %v", goldenPath, err)
			}
			if !bytes.Equal(encoded, wantGolden) {
				t.Fatalf("golden snapshot mismatch for %s:\ngot:\n%s\nwant:\n%s", goldenPath, encoded, wantGolden)
			}
		})
	}
}

func buildGoldenSnapshot(
	t *testing.T,
	fixture string,
	stream bool,
	metered pricing.Usage,
	responsesRaw []byte,
	messagesRaw []byte,
	geminiRaw []byte,
	catProvider, catModel string,
	mic *int64,
	pending bool,
) goldenSnapshot {
	t.Helper()
	responsesNorm := reCreatedAt.ReplaceAll(reTollarchRespID.ReplaceAll(responsesRaw, []byte(`"resp_tollarch_0"`)), []byte(`"created_at":0`))
	messagesNorm := reTollarchMsgID.ReplaceAll(messagesRaw, []byte(`"msg_tollarch_0"`))

	snap := goldenSnapshot{
		Fixture:             fixture,
		Stream:              stream,
		MeteredUsage:        metered,
		CatalogProvider:     catProvider,
		CatalogModel:        catModel,
		SettledMicrodollars: mic,
		CostPending:         pending,
	}

	// Extract Responses terminal object (either direct JSON or final SSE terminal event).
	var respObj map[string]any
	if !stream {
		if err := json.Unmarshal(responsesNorm, &respObj); err != nil {
			t.Fatalf("decode Responses JSON: %v", err)
		}
	} else {
		for line := range strings.SplitSeq(string(responsesNorm), "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var ev map[string]any
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatalf("decode Responses SSE frame: %v", err)
			}
			typ, _ := ev["type"].(string)
			if typ == "response.completed" || typ == "response.incomplete" || typ == "response.failed" {
				respObj, _ = ev["response"].(map[string]any)
			}
		}
		if respObj == nil {
			t.Fatalf("missing Responses terminal event in:\n%s", responsesNorm)
		}
	}
	snap.ResponsesStatus, _ = respObj["status"].(string)
	snap.ResponsesWireUsage, _ = respObj["usage"].(map[string]any)
	if outputs, ok := respObj["output"].([]any); ok {
		for _, rawItem := range outputs {
			item, _ := rawItem.(map[string]any)
			switch item["type"] {
			case "reasoning":
				for _, rawPart := range item["summary"].([]any) {
					part, _ := rawPart.(map[string]any)
					s, _ := part["text"].(string)
					snap.ResponsesReasoning += s
				}
			case "message":
				for _, rawPart := range item["content"].([]any) {
					part, _ := rawPart.(map[string]any)
					s, _ := part["text"].(string)
					snap.ResponsesText += s
				}
			case "function_call":
				callID, _ := item["call_id"].(string)
				name, _ := item["name"].(string)
				args, _ := item["arguments"].(string)
				snap.ResponsesToolCalls = append(snap.ResponsesToolCalls, callID+":"+name+":"+args)
			}
		}
	}

	// Extract Anthropic Messages summary (either direct JSON or SSE frames).
	if !stream {
		var msgObj map[string]any
		if err := json.Unmarshal(messagesNorm, &msgObj); err != nil {
			t.Fatalf("decode Messages JSON: %v", err)
		}
		snap.MessagesStopReason, _ = msgObj["stop_reason"].(string)
		snap.MessagesWireUsage, _ = msgObj["usage"].(map[string]any)
		if content, ok := msgObj["content"].([]any); ok {
			for _, rawBlk := range content {
				blk, _ := rawBlk.(map[string]any)
				switch blk["type"] {
				case "text":
					s, _ := blk["text"].(string)
					snap.MessagesText += s
				case "tool_use":
					id, _ := blk["id"].(string)
					name, _ := blk["name"].(string)
					inBytes, _ := json.Marshal(blk["input"])
					snap.MessagesToolCalls = append(snap.MessagesToolCalls, id+":"+name+":"+string(inBytes))
				}
			}
		}
	} else {
		toolIDs := map[int]string{}
		toolNames := map[int]string{}
		toolArgs := map[int]string{}
		var toolIndices []int
		for line := range strings.SplitSeq(string(messagesNorm), "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var ev map[string]any
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatalf("decode Messages SSE frame: %v", err)
			}
			switch ev["type"] {
			case "content_block_start":
				idx := int(ev["index"].(float64))
				blk, _ := ev["content_block"].(map[string]any)
				if blk["type"] == "tool_use" {
					toolIDs[idx], _ = blk["id"].(string)
					toolNames[idx], _ = blk["name"].(string)
					toolIndices = append(toolIndices, idx)
				}
			case "content_block_delta":
				idx := int(ev["index"].(float64))
				delta, _ := ev["delta"].(map[string]any)
				switch delta["type"] {
				case "text_delta":
					s, _ := delta["text"].(string)
					snap.MessagesText += s
				case "input_json_delta":
					s, _ := delta["partial_json"].(string)
					toolArgs[idx] += s
				}
			case "message_delta":
				delta, _ := ev["delta"].(map[string]any)
				snap.MessagesStopReason, _ = delta["stop_reason"].(string)
				snap.MessagesWireUsage, _ = ev["usage"].(map[string]any)
			}
		}
		for _, idx := range toolIndices {
			snap.MessagesToolCalls = append(snap.MessagesToolCalls, toolIDs[idx]+":"+toolNames[idx]+":"+toolArgs[idx])
		}
	}

	// Extract Gemini usageMetadata (never fabricated when unknown, INV-03).
	if !stream {
		var gemObj map[string]any
		if err := json.Unmarshal(geminiRaw, &gemObj); err != nil {
			t.Fatalf("decode Gemini JSON: %v", err)
		}
		snap.GeminiWireUsage, _ = gemObj["usageMetadata"].(map[string]any)
	} else {
		for line := range strings.SplitSeq(string(geminiRaw), "\n") {
			data, ok := strings.CutPrefix(line, "data: ")
			if !ok {
				continue
			}
			var ev map[string]any
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				t.Fatalf("decode Gemini SSE frame: %v", err)
			}
			if um, ok := ev["usageMetadata"].(map[string]any); ok {
				snap.GeminiWireUsage = um
			}
		}
	}

	return snap
}
