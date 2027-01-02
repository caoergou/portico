package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

func TestProxyResponsesKeepsNativeToolsAndUsage(t *testing.T) {
	const raw = `{"id":"response-1","model":"deployment","object":"response","status":"completed","output":[{"type":"function_call","id":"fc1","name":"read","arguments":"{}","call_id":"c"}],"usage":{"input_tokens":15,"input_tokens_details":{"cached_tokens":10},"output_tokens":4,"output_tokens_details":{"reasoning_tokens":1}}}`
	const request = `{"model":"published","input":[{"type":"function_call_output","call_id":"c","output":"return text"}],"tools":[{"type":"function","name":"read","parameters":{"type":"object"}}],"reasoning":{"effort":"low"},"include":["reasoning.encrypted_content"]}`
	var original map[string]any
	if err := json.Unmarshal([]byte(request), &original); err != nil {
		t.Fatal(err)
	}
	const keyEnv = "TOLLARCH_RESPONSES_TEST_CREDENTIAL"
	t.Setenv(keyEnv, "upstream-test-token")
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/v1/responses" || r.Header.Get("Authorization") != "Bearer upstream-test-token" ||
			r.Header.Get("OpenAI-Organization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("OpenAI-Beta") != "fixture-beta" {
			t.Error("incorrect Responses endpoint or credentials")
		}
		var got, expected map[string]any
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(request), &expected); err != nil {
			t.Fatal(err)
		}
		expected["model"], expected["store"] = "deployment", false
		if !reflect.DeepEqual(expected, got) {
			t.Errorf("expected %v, got %v", expected, got)
		}
		w.Header().Set("X-Request-Id", "provider-id")
		io.WriteString(w, raw)
	}))
	defer up.Close()
	env := keyEnv
	m := &manifest.Manifest{Upstream: manifest.Upstream{URL: up.URL + "/v1/"}, APIKeyEnv: &env}
	w := httptest.NewRecorder()
	headers := http.Header{"Authorization": {"Bearer member-key"}, "Cookie": {"member cookie"}, "Openai-Organization": {"member supplied org"}, "Openai-Beta": {"fixture-beta"}}
	u, status, err := ProxyResponses(context.Background(), m, "deployment", original, headers, w, true)
	if err != nil || status != 200 || w.Body.String() != raw || w.Header().Get("X-Request-Id") != "provider-id" ||
		!reflect.DeepEqual(u, pricing.Usage{"input_tokens": 5, "cache_read_tokens": 10, "output_tokens": 4}) {
		t.Fatalf("status=%d err=%v usage=%v body=%s", status, err, u, w.Body)
	}
}

func TestResponsesStreamTerminals(t *testing.T) {
	const initial = "event: response.created\ndata: " + `{"type":"response.created","sequence_number":0,"response":{"id":"r","status":"in_progress","usage":{"input_tokens":6}}}` + "\n\n"
	const tool = "event: response.output_item.done\ndata: " + `{"type":"response.output_item.done","sequence_number":1,"item":{"type":"function_call","name":"read","call_id":"c","arguments":"{}"}}` + "\n\n"
	event := func(kind, state string) string {
		return fmt.Sprintf("event: response.%s\ndata: {\"type\":\"response.%s\",\"sequence_number\":2,\"response\":{\"id\":\"r\",\"status\":%q,\"usage\":{\"input_tokens\":10,\"input_tokens_details\":{\"cached_tokens\":3},\"output_tokens\":2}}}\n\n", kind, kind, state)
	}
	const failed = "event: response.failed\ndata: " + `{"type":"response.failed","sequence_number":2,"response":{"id":"r","status":"failed","error":{"message":"credential details"},"usage":{"output_tokens":2}}}` + "\n\n"
	const directError = "event: error\ndata: " + `{"type":"error","sequence_number":2,"message":"credential details"}` + "\n\n"
	for _, tc := range []struct {
		name, tail, expect string
		hasErr, early      bool
		in, out            float64
	}{
		{"success", event("completed", "completed"), "event: response.completed", false, false, 7, 2},
		{"incomplete", event("incomplete", "incomplete"), "event: response.incomplete", true, false, 7, 2},
		{"failed", failed, "event: response.failed", true, false, 6, 2},
		{"error", directError, "event: error", true, false, 6, 0},
		{"truncated", "", "event: error", true, true, 6, 0},
		{"no final frame separator", strings.TrimSuffix(event("completed", "completed"), "\n"), "event: error", true, true, 6, 0},
		{"chat done is not terminal", "data: [DONE]\n\n", "event: error", true, false, 6, 0},
		{"contradictory status", event("completed", "failed"), "event: error", true, false, 7, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			u, err := relayResponses(strings.NewReader(initial+tool+tc.tail), w, true)
			body := w.Body.String()
			if (err != nil) != tc.hasErr || errors.Is(err, io.ErrUnexpectedEOF) != tc.early ||
				!strings.HasPrefix(body, initial+tool) || !strings.Contains(body, tc.expect) || strings.Contains(body, "credential details") ||
				(tc.hasErr && strings.Contains(body, "event: response.completed")) || u["input_tokens"] != tc.in || u["output_tokens"] != tc.out {
				t.Fatalf("err=%v usage=%v stream=%s", err, u, body)
			}
		})
	}
}

func TestProxyResponsesNativeFailure(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
		output     float64
	}{
		{429, `{"error":"credential details"}`, "", 0},
		{200, `{"id":"r","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"usage":{"output_tokens":7}}`, "max_output_tokens", 7},
		{200, `{"id":"r","status":"failed","error":{"message":"credential details"},"usage":{"output_tokens":2}}`, "server_error", 2},
		{200, `{"error":"credential details"}`, "", 0},
		{200, `{"id":"r","status":"in_progress"}`, "", 0},
	} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "13")
			w.WriteHeader(tc.status)
			io.WriteString(w, tc.body)
		}))
		w := httptest.NewRecorder()
		u, st, err := ProxyResponses(context.Background(), &manifest.Manifest{Upstream: manifest.Upstream{URL: up.URL}}, "deployment", map[string]any{"input": "test"}, nil, w, true)
		up.Close()
		if st != tc.status || err == nil || u["output_tokens"] != tc.output || strings.Contains(w.Body.String(), "credential details") ||
			(tc.want == "" && w.Body.Len() != 0) || (tc.want != "" && !strings.Contains(w.Body.String(), tc.want)) ||
			(tc.status == 429 && w.Header().Get("Retry-After") != "13") {
			t.Fatalf("status=%d err=%v usage=%v body=%v", st, err, u, w.Body)
		}
	}
}

func TestProxyResponsesUsesAPIKeyHeaderForAzureEndpoints(t *testing.T) {
	const responseJSON = `{"id":"resp-1","object":"response","status":"completed","output":[],"usage":{"input_tokens":5,"output_tokens":2}}`

	for _, tc := range []struct {
		name     string
		baseURL  string
		wantURL  string
		key      string
		wantAPI  string
		wantAuth string
	}{
		{
			name:     "azure openai responses uses api-key",
			baseURL:  "https://my-res.openai.azure.com/openai/v1",
			wantURL:  "https://my-res.openai.azure.com/openai/v1/responses",
			key:      "azure-responses-secret",
			wantAPI:  "azure-responses-secret",
			wantAuth: "",
		},
		{
			name:     "non-azure responses uses bearer",
			baseURL:  "https://custom.example/v1",
			wantURL:  "https://custom.example/v1/responses",
			key:      "openai-responses-secret",
			wantAPI:  "",
			wantAuth: "Bearer openai-responses-secret",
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
					Body:       io.NopCloser(strings.NewReader(responseJSON)),
				}, nil
			}

			m := &manifest.Manifest{
				Upstream: manifest.Upstream{Protocol: "openai-responses", URL: tc.baseURL},
				SecretFunc: func(field string) string {
					if field == "api_key" {
						return tc.key
					}
					return ""
				},
			}
			w := httptest.NewRecorder()
			_, status, err := ProxyResponses(context.Background(), m, "gpt-5.2", map[string]any{"input": "hello"}, http.Header{}, w, false)
			if err != nil || status != http.StatusOK {
				t.Fatalf("ProxyResponses failed: status=%d err=%v body=%s", status, err, w.Body.String())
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

	// 即使显式设置 TOLLARCH_CHANNEL_KEY_AZURE，ProxyResponses 也必须在出站前返回 ErrCredentialOrigin 且零命中上游。
	const sharedEnv = "TOLLARCH_CHANNEL_KEY_AZURE"
	t.Setenv(sharedEnv, "forbidden-shared-azure-key")
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	env := sharedEnv
	m := &manifest.Manifest{
		Upstream:  manifest.Upstream{Protocol: "openai-responses", URL: srv.URL + "/openai/v1"},
		APIKeyEnv: &env,
	}
	_, _, err := ProxyResponses(context.Background(), m, "gpt-5.2", map[string]any{"input": "hello"}, http.Header{}, httptest.NewRecorder(), true)
	if !errors.Is(err, provider.ErrCredentialOrigin) {
		t.Fatalf("ProxyResponses with %s: got err=%v; want ErrCredentialOrigin", sharedEnv, err)
	}
	if hits.Load() != 0 {
		t.Fatalf("mock upstream was hit %d times; want 0", hits.Load())
	}
}
