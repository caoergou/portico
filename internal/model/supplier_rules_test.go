package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestResponsesToChatReasoningEnvelopeRoundTripAndTamperFallback(t *testing.T) {
	ResetReasoningEnvelopeKey()

	// 1. ProxyResponsesViaChat seals reasoning_content into encrypted_content (non-streaming & streaming).
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
					fmt.Fprint(w, `data: {"id":"c1","choices":[{"index":0,"delta":{"reasoning_content":"need to check weather first"}}],"usage":null}`+"\n\n")
					fmt.Fprint(w, `data: {"id":"c1","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"get_weather","arguments":"{\"city\":\"SG\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":10,"completion_tokens":8}}`+"\n\n")
					fmt.Fprint(w, "data: [DONE]\n\n")
					return
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"id":"c1","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"","reasoning_content":"need to check weather first","tool_calls":[{"id":"call_1","type":"function","function":{"name":"get_weather","arguments":"{\"city\":\"SG\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":8}}`)
			}))
			defer srv.Close()

			dsManifest := &manifest.Manifest{
				ID:         "channel-ds",
				Kind:       manifest.KindModel,
				SupplierID: "deepseek",
				Upstream:   manifest.Upstream{Protocol: "openai-chat", URL: srv.URL},
			}
			orig := map[string]any{
				"model":  "pool",
				"stream": stream,
				"tools":  []any{map[string]any{"type": "function", "name": "get_weather", "parameters": map[string]any{"type": "object"}}},
				"input":  "Weather in SG?",
			}
			chatTurn1, _, _, err := PrepareResponsesToChat(orig, dsManifest, "deepseek-reasoner")
			if err != nil {
				t.Fatalf("PrepareResponsesToChat turn 1: %v", err)
			}
			rec := httptest.NewRecorder()
			if _, status, err := ProxyResponsesViaChat(context.Background(), dsManifest, "deepseek-reasoner", chatTurn1, orig, rec); err != nil || status != http.StatusOK {
				t.Fatalf("ProxyResponsesViaChat failed: status=%d err=%v body=%s", status, err, rec.Body.String())
			}

			var reasoningObj, callObj map[string]any
			if !stream {
				var resp map[string]any
				if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
					t.Fatal(err)
				}
				for _, item := range resp["output"].([]any) {
					m := item.(map[string]any)
					switch m["type"] {
					case "reasoning":
						reasoningObj = m
					case "function_call":
						callObj = m
					}
				}
			} else {
				for _, block := range strings.Split(rec.Body.String(), "\n\n") {
					if !strings.Contains(block, "event: response.completed") {
						continue
					}
					for _, line := range strings.Split(block, "\n") {
						if after, ok := strings.CutPrefix(line, "data: "); ok {
							var ev map[string]any
							_ = json.Unmarshal([]byte(after), &ev)
							resp := ev["response"].(map[string]any)
							for _, item := range resp["output"].([]any) {
								m := item.(map[string]any)
								switch m["type"] {
								case "reasoning":
									reasoningObj = m
								case "function_call":
									callObj = m
								}
							}
						}
					}
				}
			}
			if reasoningObj == nil || callObj == nil {
				t.Fatalf("expected reasoning + function_call in output, got reasoning=%v call=%v raw=%s", reasoningObj, callObj, rec.Body.String())
			}
			enc, _ := reasoningObj["encrypted_content"].(string)
			if !IsReasoningEnvelope(enc) {
				t.Fatalf("expected tollarch:rs1 encrypted_content on reasoning item, got %q", enc)
			}

			// Turn 2: valid envelope restores exact reasoning_content on DeepSeek.
			turn2 := map[string]any{
				"model": "pool",
				"tools": orig["tools"],
				"input": []any{
					map[string]any{"type": "message", "role": "user", "content": "Weather in SG?"},
					reasoningObj,
					callObj,
					map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "30C sunny"},
				},
			}
			chatTurn2, _, compatWarns, err := PrepareResponsesToChat(turn2, dsManifest, "deepseek-reasoner")
			if err != nil {
				t.Fatalf("PrepareResponsesToChat turn 2 failed: %v", err)
			}
			if len(compatWarns) != 0 {
				t.Fatalf("unexpected compatWarns: %v", compatWarns)
			}
			msgs := chatTurn2["messages"].([]any)
			assistantMsg := msgs[1].(map[string]any)
			if assistantMsg["reasoning_content"] != "need to check weather first" {
				t.Fatalf("expected restored reasoning_content, got %#v", assistantMsg)
			}

			// Negative 1: Tampered envelope on thinking-only deepseek-reasoner -> ErrThinkingToolHistory, NEVER placeholder!
			tamperedReasoning := map[string]any{
				"type":              "reasoning",
				"id":                "rs_0",
				"encrypted_content": enc[:len(enc)-4] + "XXXX",
				"summary":           []any{map[string]any{"type": "summary_text", "text": "untrusted client summary"}},
			}
			turn2Tampered := map[string]any{
				"model": "pool",
				"tools": orig["tools"],
				"input": []any{
					map[string]any{"type": "message", "role": "user", "content": "Weather in SG?"},
					tamperedReasoning,
					callObj,
					map[string]any{"type": "function_call_output", "call_id": "call_1", "output": "30C sunny"},
				},
			}
			if _, _, _, err := PrepareResponsesToChat(turn2Tampered, dsManifest, "deepseek-reasoner"); !errors.Is(err, ErrThinkingToolHistory) {
				t.Fatalf("expected ErrThinkingToolHistory on tampered envelope for deepseek-reasoner, got %v", err)
			}

			// Negative 2: Tampered/missing envelope on hybrid kimi-k2.5 -> disables thinking with visible warning and NO placeholder reasoning_content!
			kimiManifest := &manifest.Manifest{
				ID:         "channel-kimi",
				Kind:       manifest.KindModel,
				SupplierID: "moonshotai-cn",
				Upstream:   manifest.Upstream{Protocol: "openai-chat", URL: srv.URL},
			}
			chatFallback, supWarns, compatWarns, err := PrepareResponsesToChat(turn2Tampered, kimiManifest, "kimi-k2.5")
			if err != nil {
				t.Fatalf("expected hybrid kimi-k2.5 to disable thinking with warning, got err=%v", err)
			}
			if len(supWarns) == 0 || !strings.Contains(strings.Join(compatWarns, ","), WarnStrippedForeignReasoningEnvelope) {
				t.Fatalf("expected supplier warning + stripped envelope compat warning, got supWarns=%v compatWarns=%v", supWarns, compatWarns)
			}
			if chatFallback["thinking"].(map[string]any)["type"] != "disabled" {
				t.Fatalf("expected thinking.type=disabled on fallback, got %#v", chatFallback["thinking"])
			}
			fallbackAssistant := chatFallback["messages"].([]any)[1].(map[string]any)
			if _, present := fallbackAssistant["reasoning_content"]; present {
				t.Fatalf("MUST NOT invent or copy unauthenticated summary into reasoning_content: %#v", fallbackAssistant)
			}
		})
	}
}

func TestProxyNormalizesZhipuFinishReasonAndDetectsMiniMaxStatus200Error(t *testing.T) {
	// 1. Zhipu finish_reason="sensitive" normalized to "content_filter" on non-stream & stream.
	zhipuSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		if stream, _ := req["stream"].(bool); stream {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, `data: {"id":"z1","choices":[{"index":0,"delta":{"content":"partial"},"finish_reason":"sensitive"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`+"\n\n")
			io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"z1","choices":[{"index":0,"finish_reason":"sensitive","message":{"role":"assistant","content":"blocked"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	defer zhipuSrv.Close()

	zm := &manifest.Manifest{
		ID:         "channel-zhipu",
		Kind:       manifest.KindModel,
		SupplierID: "zhipuai",
		Upstream:   manifest.Upstream{Protocol: "openai-chat", URL: zhipuSrv.URL},
	}
	rec := httptest.NewRecorder()
	_, status, err := Proxy(context.Background(), zm, "glm-5.3", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}}, rec, true)
	if err != nil || status != http.StatusOK || !strings.Contains(rec.Body.String(), `"content_filter"`) {
		t.Fatalf("expected non-stream finish_reason normalized to content_filter, status=%d err=%v body=%s", status, err, rec.Body.String())
	}

	recStream := httptest.NewRecorder()
	_, status, err = Proxy(context.Background(), zm, "glm-5.3", map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, recStream, true)
	if err != nil || status != http.StatusOK || !strings.Contains(recStream.Body.String(), `"content_filter"`) {
		t.Fatalf("expected stream finish_reason normalized to content_filter, status=%d err=%v body=%s", status, err, recStream.Body.String())
	}

	// 2. MiniMax HTTP 200 with base_resp.status_code != 0 is caught before writing 200 to caller.
	mmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"base_resp":{"status_code":1002,"status_msg":"rate limit marker DO_NOT_LEAK"}}`)
	}))
	defer mmSrv.Close()

	mm := &manifest.Manifest{
		ID:         "channel-mm",
		Kind:       manifest.KindModel,
		SupplierID: "minimax-cn",
		Upstream:   manifest.Upstream{Protocol: "openai-chat", URL: mmSrv.URL},
	}
	mmRec := httptest.NewRecorder()
	_, mmStatus, mmErr := Proxy(context.Background(), mm, "MiniMax-M3.1-Flash", map[string]any{"messages": []any{map[string]any{"role": "user", "content": "hi"}}}, mmRec, true)
	var pe *ProviderError
	if mmErr == nil || !errors.As(mmErr, &pe) || pe.BaseCode != 1002 || mmStatus != http.StatusOK || mmRec.Body.Len() != 0 {
		t.Fatalf("expected ProviderError(base_code=1002) and empty omitted body on MiniMax embedded 1002 error, got status=%d err=%v pe=%+v body=%q", mmStatus, mmErr, pe, mmRec.Body.String())
	}
}
