package model

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/provider"
)

func TestRelayAccountsForIncompleteStream(t *testing.T) {
	usage := "data:{\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":3}}\n\n"
	for _, tc := range []struct {
		name    string
		end     string
		wantErr error
	}{
		{"completed", "data: [DONE]\n\n", nil},
		{"closed before done", "", io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := httptest.NewRecorder()
			got, err := relay(strings.NewReader(usage+tc.end), out)
			if !errors.Is(err, tc.wantErr) || got["input_tokens"] != 7 || got["output_tokens"] != 3 || out.Body.String() != usage+tc.end {
				t.Fatalf("usage=%v err=%v body=%q", got, err, out.Body.String())
			}
		})
	}
}

func TestChatEventsRequireACompleteFrame(t *testing.T) {
	const frame = "data: {\"choices\":[],\r\ndata: \"usage\":{\"prompt_tokens\":0}}\r\n\r\n"
	for _, tc := range []struct {
		name, end string
		want      error
	}{
		{"terminated", "data: [DONE]\n\n", nil},
		{"terminal without separator", "data: [DONE]\n", io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := httptest.NewRecorder()
			u, err := relay(strings.NewReader(frame+tc.end), out)
			n, reported := u["input_tokens"]
			if !errors.Is(err, tc.want) || !reported || n != 0 || len(u) != 1 {
				t.Fatalf("usage=%v err=%v", u, err)
			}
			if strings.Contains(out.Body.String(), "[DONE]") != (tc.want == nil) {
				t.Fatalf("unexpected terminal in %q", out.Body)
			}
		})
	}
}

func TestMessagesToChatPreservesFunctionRoundTrip(t *testing.T) {
	const input = `{
		"system": [{"type":"text","text":"Answer briefly."}],
		"messages":[
			{"role":"user","content":"look up x"},
			{"role":"assistant","content":[{"type":"text","text":"Checking"},{"type":"tool_use","id":"call-1","name":"lookup","input":{"q":"x"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"call-1","content":[{"type":"text","text":"42"}]},{"type":"text","text":"continue"}]}
		],
		"tools":[{"name":"lookup","description":"look up a value","input_schema":{"type":"object"}}],
		"tool_choice":{"type":"tool","name":"lookup","disable_parallel_tool_use":true}, "max_tokens":32, "stream":true
	}`
	const expected = `{
		"messages":[
			{"role":"system","content":"Answer briefly."},
			{"role":"user","content":"look up x"},
			{"role":"assistant","content":"Checking","tool_calls":[{"id":"call-1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"x\"}"}}]},
			{"role":"tool","tool_call_id":"call-1","content":"42"},
			{"role":"user","content":"continue"}
		],
		"tools":[{"type":"function","function":{"name":"lookup","description":"look up a value","parameters":{"type":"object"}}}],
		"tool_choice":{"type":"function","function":{"name":"lookup"}},"parallel_tool_calls":false,"max_tokens":32,"stream":true
	}`
	var in, want map[string]any
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(expected), &want); err != nil {
		t.Fatal(err)
	}
	got, err := AnthropicToOpenAI(in)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("translated request: %#v, err=%v", got, err)
	}
}

func TestThinkingStreamRejectsMismatchedDeltas(t *testing.T) {
	for _, delta := range []string{`{"type":"text_delta","text":"must-not-escape"}`, `{"type":"unknown_delta","text":"must-not-escape"}`} {
		input := "data: " + `{"type":"message_start","message":{"id":"m"}}` + "\n\n" +
			"data: " + `{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}` + "\n\n" +
			"data: " + `{"type":"content_block_delta","index":0,"delta":` + delta + "}}\n\n"
		w := httptest.NewRecorder()
		_, _, err := streamChatMessages(strings.NewReader(input), w, "alias", false)
		if err == nil || !strings.Contains(w.Body.String(), `"error"`) || strings.Contains(w.Body.String(), "must-not-escape") ||
			strings.Contains(w.Body.String(), "[DONE]") {
			t.Fatalf("malformed private block delta: %v %s", err, w.Body.String())
		}
	}
}

func TestChatUsageAccumulatesAcrossEventsIncludingError(t *testing.T) {
	const frames = "data: {\"usage\":{\"prompt_tokens\":11}}\n\n" +
		"data: {\"usage\":{\"prompt_tokens_details\":{\"cached_tokens\":7}}}\n\n" +
		"data: {\"error\":{\"message\":\"interrupted\"},\"usage\":{\"completion_tokens\":2}}\n\n"
	u, err := relay(strings.NewReader(frames), httptest.NewRecorder())
	if err == nil || len(u) != 3 || u["input_tokens"] != 4 || u["cache_read_tokens"] != 7 || u["output_tokens"] != 2 {
		t.Fatalf("reported counts after stream error: %v, %v", u, err)
	}
}

func TestParallelToolArgumentsStayWithinTheirMessagesBlock(t *testing.T) {
	out := httptest.NewRecorder()
	translator := NewSSETranslator(out, "public")
	send := func(data string) {
		t.Helper()
		if _, err := translator.Write([]byte("data: " + data + "\n\n")); err != nil {
			t.Fatal(err)
		}
	}
	send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"a","function":{"name":"one","arguments":"{\"n\":"}},{"index":1,"id":"b","function":{"name":"two","arguments":"{\"n\":"}}]}}],"usage":{"prompt_tokens":8}}`)
	if !strings.Contains(out.Body.String(), "input_json_delta") {
		t.Fatal("first tool was not streamed")
	}
	send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"1}"}},{"index":1,"function":{"arguments":"2}"}}]}}],"usage":{"prompt_tokens_details":{"cached_tokens":6}}}`)
	send(`{"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"completion_tokens":0}}`)
	if err := translator.Finish(nil); err != nil {
		t.Fatal(err)
	}
	open := -1
	got := map[string]string{}
	ids := map[int]string{}
	for line := range strings.SplitSeq(out.Body.String(), "\n") {
		data, ok := strings.CutPrefix(line, "data: ")
		if !ok {
			continue
		}
		var frame struct {
			Type  string
			Index int
			Block struct{ ID string } `json:"content_block"`
			Delta struct {
				Partial string `json:"partial_json"`
			}
			Usage map[string]int
		}
		if err := json.Unmarshal([]byte(data), &frame); err != nil {
			t.Fatal(err)
		}
		switch frame.Type {
		case "content_block_start":
			if open >= 0 {
				t.Fatalf("new block %d while %d open", frame.Index, open)
			}
			open = frame.Index
			ids[open] = frame.Block.ID
		case "content_block_delta":
			if open != frame.Index {
				t.Fatalf("delta for %d while %d open", frame.Index, open)
			}
			got[ids[open]] += frame.Delta.Partial
		case "content_block_stop":
			if open != frame.Index {
				t.Fatalf("stop for %d while %d open", frame.Index, open)
			}
			open = -1
		case "message_delta":
			want := map[string]int{"input_tokens": 2, "cache_read_input_tokens": 6, "output_tokens": 0}
			if !reflect.DeepEqual(frame.Usage, want) {
				t.Fatalf("client usage %v", frame.Usage)
			}
		}
	}
	if open != -1 || got["a"] != `{"n":1}` || got["b"] != `{"n":2}` {
		t.Fatalf("tools: %v (open %d)", got, open)
	}
}

func TestProxyUsesAPIKeyHeaderForAzureEndpoints(t *testing.T) {
	const completionJSON = `{"id":"chatcmpl-1","object":"chat.completion","model":"gpt-5.2","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":3,"completion_tokens":2}}`

	for _, tc := range []struct {
		name     string
		baseURL  string
		wantURL  string
		key      string
		wantAPI  string
		wantAuth string
	}{
		{
			name:     "azure openai uses api-key",
			baseURL:  "https://my-res.openai.azure.com/openai/v1",
			wantURL:  "https://my-res.openai.azure.com/openai/v1/chat/completions",
			key:      "azure-chat-secret",
			wantAPI:  "azure-chat-secret",
			wantAuth: "",
		},
		{
			name:     "non-azure endpoint uses bearer",
			baseURL:  "https://custom.example/v1",
			wantURL:  "https://custom.example/v1/chat/completions",
			key:      "openai-chat-secret",
			wantAPI:  "",
			wantAuth: "Bearer openai-chat-secret",
		},
		{
			name:     "spoofed suffix host uses bearer",
			baseURL:  "https://evilopenai.azure.com/openai/v1",
			wantURL:  "https://evilopenai.azure.com/openai/v1/chat/completions",
			key:      "spoof-1",
			wantAPI:  "",
			wantAuth: "Bearer spoof-1",
		},
		{
			name:     "spoofed parent domain uses bearer",
			baseURL:  "https://openai.azure.com.evil.test/openai/v1",
			wantURL:  "https://openai.azure.com.evil.test/openai/v1/chat/completions",
			key:      "spoof-2",
			wantAPI:  "",
			wantAuth: "Bearer spoof-2",
		},
		{
			name:     "plain http azure host uses bearer",
			baseURL:  "http://my-res.openai.azure.com/openai/v1",
			wantURL:  "http://my-res.openai.azure.com/openai/v1/chat/completions",
			key:      "http-key",
			wantAPI:  "",
			wantAuth: "Bearer http-key",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := channelRequest
			t.Cleanup(func() { channelRequest = orig })

			var captured *http.Request
			channelRequest = func(_ *manifest.Manifest, req *http.Request) (*http.Response, error) {
				captured = req.Clone(req.Context())
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/json"}},
					Body:       io.NopCloser(strings.NewReader(completionJSON)),
				}, nil
			}

			m := &manifest.Manifest{
				Upstream: manifest.Upstream{Protocol: "openai-chat", URL: tc.baseURL},
				SecretFunc: func(field string) string {
					if field == "api_key" {
						return tc.key
					}
					return ""
				},
			}
			w := httptest.NewRecorder()
			_, status, err := Proxy(context.Background(), m, "gpt-5.2", map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			}, w, false)
			if err != nil || status != http.StatusOK {
				t.Fatalf("Proxy failed: status=%d err=%v body=%s", status, err, w.Body.String())
			}
			if captured == nil || captured.Method != http.MethodPost || captured.URL.String() != tc.wantURL {
				t.Fatalf("unexpected request: %v", captured)
			}
			if captured.Header.Get("api-key") != tc.wantAPI || captured.Header.Get("Authorization") != tc.wantAuth || captured.Header.Get("X-Api-Key") != "" {
				t.Fatalf("unexpected auth headers: api-key=%q Authorization=%q X-Api-Key=%q",
					captured.Header.Get("api-key"), captured.Header.Get("Authorization"), captured.Header.Get("X-Api-Key"))
			}
		})
	}
}

func TestDoChannelRequestRejectsSharedAzureEnvBeforeEgress(t *testing.T) {
	const sharedEnv = "TOLLARCH_CHANNEL_KEY_AZURE"
	t.Setenv(sharedEnv, "forbidden-shared-azure-key")

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	env := sharedEnv
	for _, targetURL := range []string{
		srv.URL + "/openai/v1/chat/completions",
		"https://my-res.openai.azure.com/openai/v1/chat/completions",
	} {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, targetURL, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		m := &manifest.Manifest{
			Upstream:  manifest.Upstream{Protocol: "openai-chat", URL: strings.TrimSuffix(targetURL, "/chat/completions")},
			APIKeyEnv: &env,
		}
		resp, err := DoChannelRequest(m, req)
		if resp != nil {
			resp.Body.Close()
		}
		if !errors.Is(err, provider.ErrCredentialOrigin) {
			t.Fatalf("target %s: got err=%v; want ErrCredentialOrigin", targetURL, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("mock upstream was hit %d times; want 0", hits.Load())
	}
}
