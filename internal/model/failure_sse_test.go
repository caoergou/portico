package model

import (
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/caoergou/tollarch/internal/pricing"
)

func TestProviderFailureSSEUsage(t *testing.T) {
	frame := func(data string) string { return "data: " + data + "\n\n" }
	for _, tc := range []struct {
		name, protocol, body string
		want                 pricing.Usage
	}{
		{"429 error receipt", "chat", frame(`{"error":{"type":"limit"},"usage":{"prompt_tokens":11,"completion_tokens":7}}`),
			pricing.Usage{"input_tokens": 11, "output_tokens": 7}},
		{"zero is reported", "chat", frame(`{"error":{"type":"limit"},"usage":{"prompt_tokens":0}}`),
			pricing.Usage{"input_tokens": 0}},
		{"chat split cache and cumulative counts", "chat", ": heartbeat\n\n" +
			frame(`{"usage":{"prompt_tokens":11,"completion_tokens":3}}`) +
			frame(`{"usage":{"prompt_tokens_details":{"cached_tokens":4}}}`) +
			frame(`{"error":{"message":"private detail"},"usage":{"completion_tokens":2}}`) + frame("[DONE]"),
			pricing.Usage{"input_tokens": 7, "cache_read_tokens": 4, "output_tokens": 3}},
		{"responses nested multiline", "responses", "event: response.failed\r\ndata: {\"type\":\"response.failed\",\r\n" +
			`data: "response":{"status":"failed","usage":{"input_tokens":11,"output_tokens":7}}}` + "\r\n\r\n",
			pricing.Usage{"input_tokens": 11, "output_tokens": 7}},
		{"messages nested and top level", "messages", frame(`{"type":"message_start","message":{"usage":{"input_tokens":11}}}`) +
			frame(`{"type":"error","usage":{"output_tokens":7}}`),
			pricing.Usage{"input_tokens": 11, "output_tokens": 7}},
		{"messages cache creation reported separately", "messages", frame(`{"message":{"usage":{"input_tokens":8}}}`) +
			frame(`{"type":"error","usage":{"cache_creation_input_tokens":3}}`),
			pricing.Usage{"input_tokens": 8, "cache_write_tokens": 3}},
		{"gemini metadata", "gemini", frame(`{"usageMetadata":{"promptTokenCount":11,"thoughtsTokenCount":2}}`) +
			frame(`{"error":{"code":429},"usageMetadata":{"candidatesTokenCount":5}}`),
			pricing.Usage{"input_tokens": 11, "output_tokens": 7}},
		{"complete rejection", "chat", "event: error\n" + frame(`{"error":{"type":"limit"}}`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(tc.body)),
				Header: http.Header{"Content-Type": {"text/event-stream; charset=utf-8"}, "Retry-After": {"5"}}}
			w := httptest.NewRecorder()
			var usage pricing.Usage
			var status int
			var err error
			switch tc.protocol {
			case "chat":
				usage, status, err = providerFailure(resp, w, true, (*openAIUsage).toUsage)
			case "responses":
				usage, status, err = providerFailure(resp, w, true, (*responsesUsage).quantities)
			case "messages":
				usage, status, err = providerFailure(resp, w, true, (*anthropicUsage).toUsage)
			case "gemini":
				usage, status, err = providerFailureField(resp, w, true, "usageMetadata", (*geminiUsage).toUsage)
			}
			var providerErr *ProviderError
			if !errors.As(err, &providerErr) || status != 429 || !maps.Equal(usage, tc.want) || w.Body.Len() != 0 ||
				w.Header().Get("Retry-After") != "5" || strings.Contains(err.Error(), "private detail") {
				t.Fatalf("status=%d error=%v usage=%v want=%v headers=%v bodyLen=%d", status, err, usage, tc.want, w.Header(), w.Body.Len())
			}
		})
	}
}

func TestProviderFailureSSEUncertain(t *testing.T) {
	const known = "data: " + `{"usage":{"prompt_tokens":11}}` + "\n\n"
	input := pricing.Usage{"input_tokens": 11}
	for _, tc := range []struct {
		name, body string
		want       pricing.Usage
	}{
		{"empty", "", nil},
		{"heartbeat only", ": heartbeat\n\n", nil},
		{"unconfirmed success", "data: {\"choices\":[{}]}\n\n", nil},
		{"no blank line", "data: {\"error\":{}}\n", nil},
		{"uncertain units", "data: {\"error\":{},\"usage\":{\"total_tokens\":9}}\n\n", nil},
		{"malformed frame", "data: {\n\n", nil},
		{"bad field after rejection", "data: {\"error\":{}}\n\nbad data\n\n", nil},
		{"mismatched units", "data: {\"error\":{},\"usageMetadata\":{\"promptTokenCount\":2}}\n\n", nil},
		{"invalid cache after known", known + "data: {\"usage\":{\"prompt_cache_hit_tokens\":12}}\n\n", input},
		{"broken tail", known + "data: {\"usage\":", input},
		{"unknown after known", known + "data: {\"usage\":{\"units\":1}}\n\n", input},
		{"malformed before known", "data: {\n\n" + known, input},
		{"oversized", known + strings.Repeat("x", 1<<20), input},
		{"read failure", known, input},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var src io.Reader = strings.NewReader(tc.body)
			if tc.name == "read failure" {
				src = io.MultiReader(src, iotest.ErrReader(io.ErrUnexpectedEOF))
			}
			resp := &http.Response{StatusCode: 429, Body: io.NopCloser(src), Header: http.Header{"Content-Type": {"text/event-stream"}}}
			w := httptest.NewRecorder()
			got, status, err := providerFailure(resp, w, true, (*openAIUsage).toUsage)
			if status != 429 || !errors.Is(err, ErrAcceptanceUnknown) || !maps.Equal(got, tc.want) || w.Body.Len() != 0 {
				t.Fatalf("status=%d err=%v usage=%v want=%v bodyLen=%d", status, err, got, tc.want, w.Body.Len())
			}
		})
	}
}

func TestProviderFailureSSEWithoutMediaType(t *testing.T) {
	const reject = "event: error\ndata: " + `{"error":{"type":"overloaded_error","code":"UNAVAILABLE"}}` + "\n\n"
	for _, tc := range []struct {
		body string
		want pricing.Usage
	}{
		{reject, nil},
		{reject + "data: " + `{"usage":{"completion_tokens":7}}` + "\n\n", pricing.Usage{"output_tokens": 7}},
	} {
		resp := &http.Response{StatusCode: 503, Body: io.NopCloser(strings.NewReader(tc.body))}
		got, status, err := providerFailure(resp, httptest.NewRecorder(), true, (*openAIUsage).toUsage)
		// A streamed error must not become a new source of confirmed 503 rejections.
		var rejection *ProviderError
		if status != 503 || !errors.As(err, &rejection) || rejection.Type != "" || rejection.Code != "" || !maps.Equal(got, tc.want) {
			t.Fatalf("status=%d error=%v rejection=%#v usage=%v want=%v", status, err, rejection, got, tc.want)
		}
	}
}

func TestProviderFailureAmbiguousReceipt(t *testing.T) {
	both := pricing.Usage{"input_tokens": 11, "output_tokens": 7}
	for _, tc := range []struct {
		name, payload string
		want          pricing.Usage
	}{
		{"duplicate usage", `{"error":{},"usage":{"prompt_tokens":11,"completion_tokens":7},"usage":null}`, both},
		{"duplicate nested response", `{"response":{"usage":{"prompt_tokens":11}},"response":{"usage":{"completion_tokens":7}}}`, both},
		{"duplicate escaped count", `{"usage":{"prompt_tokens":11,"prompt_\u0074okens":2,"completion_tokens":7}}`, both},
		{"malformed count", `{"error":{},"usage":{"prompt_tokens":11,"completion_tokens":"invalid"}}`, pricing.Usage{"input_tokens": 11}},
		{"malformed count before valid zero", `{"usage":{"prompt_tokens":false,"completion_tokens":0}}`, pricing.Usage{"output_tokens": 0}},
		{"malformed cache split", `{"usage":{"prompt_tokens":11,"prompt_tokens_details":{"cached_tokens":"invalid"},"completion_tokens":7}}`, pricing.Usage{"output_tokens": 7}},
		{"invalid then valid nested cache", `{"usage":{"prompt_tokens":11,"prompt_tokens_details":{"cached_tokens":-1,"cached_tokens":4}}}`, pricing.Usage{"input_tokens": 7, "cache_read_tokens": 4}},
		{"negative count", `{"usage":{"prompt_tokens":11,"completion_tokens":-1}}`, pricing.Usage{"input_tokens": 11}},
		{"mis-cased usage", `{"error":{},"Usage":{"prompt_tokens":11,"completion_tokens":7}}`, both},
		{"conflicting output", `{"error":{},"choices":[{"delta":{"content":"private"}}]}`, nil},
	} {
		for _, media := range []string{"application/json", "text/event-stream"} {
			t.Run(tc.name+"/"+media, func(t *testing.T) {
				body := tc.payload
				if media == "text/event-stream" {
					body = "data: " + body + "\n\n"
				}
				resp := &http.Response{StatusCode: 429, Header: http.Header{"Content-Type": {media}}, Body: io.NopCloser(strings.NewReader(body))}
				w := httptest.NewRecorder()
				got, status, err := providerFailure(resp, w, true, (*openAIUsage).toUsage)
				if status != 429 || !errors.Is(err, ErrAcceptanceUnknown) || !maps.Equal(got, tc.want) || w.Body.Len() != 0 {
					t.Fatalf("status=%d err=%v usage=%v want=%v bodyLen=%d", status, err, got, tc.want, w.Body.Len())
				}
			})
		}
	}
}

func TestProviderFailureLaterValidCount(t *testing.T) {
	for _, body := range []string{
		`[{"error":{"code":429},"usageMetadata":{"promptTokenCount":-1}},{"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}]`,
		`[{"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}},{"usageMetadata":`,
		`[{"usageMetadata":{"promptTokenCount":3}},{"usageMetadata":{"promptTokenCount":-1}},{"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}]`,
		"data: " + `{"usageMetadata":{"promptTokenCount":-1}}` + "\n\ndata: " + `{"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}` + "\n\n",
	} {
		resp := &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(body))}
		got, status, err := providerFailureField(resp, httptest.NewRecorder(), true, "usageMetadata", (*geminiUsage).toUsage)
		if status != 429 || !errors.Is(err, ErrAcceptanceUnknown) || !maps.Equal(got, pricing.Usage{"input_tokens": 11, "output_tokens": 7}) {
			t.Errorf("status=%d err=%v usage=%v", status, err, got)
		}
	}
}

func TestProviderFailureSSELineEndings(t *testing.T) {
	const data = `data: {"error":{},"usage":{"prompt_tokens":11,"completion_tokens":7}}`
	for _, body := range []string{": heartbeat\r\r" + data + "\r\r", ": heartbeat\r" + data + "\n\n"} {
		resp := &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(body))}
		got, status, err := providerFailure(resp, httptest.NewRecorder(), true, (*openAIUsage).toUsage)
		if status != 429 || err == nil || errors.Is(err, ErrAcceptanceUnknown) || !maps.Equal(got, pricing.Usage{"input_tokens": 11, "output_tokens": 7}) {
			t.Errorf("status=%d err=%v usage=%v", status, err, got)
		}
	}
}

func TestProviderFailureInvalidCacheSplit(t *testing.T) {
	frame := func(raw string) string { return "data: " + raw + "\n\n" }
	const invalid = `{"usage":{"prompt_tokens":11,"prompt_tokens_details":{"cached_tokens":12}}}`
	known := pricing.Usage{"input_tokens": 10, "cache_read_tokens": 4, "output_tokens": 7}
	output := pricing.Usage{"output_tokens": 7}
	for _, tc := range []struct {
		name, protocol, body string
		want                 pricing.Usage
	}{
		{"chat corrected", "chat", frame(invalid) + frame(`{"error":{},"usage":{"prompt_tokens":14,"prompt_tokens_details":{"cached_tokens":4},"completion_tokens":7}}`), known},
		{"chat retain prior", "chat", frame(`{"usage":{"prompt_tokens":14,"prompt_cache_hit_tokens":4}}`) + frame(invalid) + frame(`{"usage":{"completion_tokens":7}}`), known},
		{"chat invalid only", "chat", frame(`{"error":{},"usage":{"prompt_tokens":11,"prompt_cache_hit_tokens":12,"completion_tokens":7}}`), output},
		{"chat malformed details", "chat", frame(`{"error":{},"usage":{"prompt_tokens":11,"prompt_tokens_details":"invalid","completion_tokens":7}}`), output},
		{"chat invalid cache write retains prior", "chat", frame(`{"usage":{"prompt_tokens":14,"cached_tokens":4}}`) +
			frame(`{"error":{},"usage":{"prompt_tokens":14,"cached_tokens":4,"prompt_tokens_details":{"cache_creation_input_tokens":12},"completion_tokens":7}}`), known},
		{"responses corrected", "responses", frame(`{"response":{"usage":{"input_tokens":11,"input_tokens_details":{"cached_tokens":12}}}}`) +
			frame(`{"response":{"usage":{"input_tokens":14,"input_tokens_details":{"cached_tokens":4},"output_tokens":7}}}`), known},
		{"gemini corrected", "gemini", `[{"usageMetadata":{"promptTokenCount":11,"cachedContentTokenCount":12}},{"error":{"code":429},"usageMetadata":{"promptTokenCount":11,"cachedContentTokenCount":4,"candidatesTokenCount":7}}]`,
			pricing.Usage{"input_tokens": 7, "cache_read_tokens": 4, "output_tokens": 7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(tc.body))}
			w := httptest.NewRecorder()
			var got pricing.Usage
			var err error
			switch tc.protocol {
			case "chat":
				got, _, err = providerFailure(resp, w, true, (*openAIUsage).toUsage)
			case "responses":
				got, _, err = providerFailure(resp, w, true, (*responsesUsage).quantities)
			case "gemini":
				got, _, err = providerFailureField(resp, w, true, "usageMetadata", (*geminiUsage).toUsage)
			}
			if !errors.Is(err, ErrAcceptanceUnknown) || !maps.Equal(got, tc.want) || w.Body.Len() != 0 {
				t.Fatalf("err=%v usage=%v want=%v bodyLen=%d", err, got, tc.want, w.Body.Len())
			}
		})
	}
}

func TestProviderFailureRejectionShape(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		unknown    bool
		want       pricing.Usage
	}{
		{"nested", `{"error":{"response":{"usage":{"prompt_tokens":11,"completion_tokens":7}}}}`, 429, true, pricing.Usage{"input_tokens": 11, "output_tokens": 7}},
		{"false", "data: {\"error\":false}\n\n", 429, true, nil},
		{"array", `{"error":[]}`, 429, true, nil},
		{"normal rejection", `{"error":"rate limit"}`, 429, false, nil},
		{"documented rejection", `{"error":{"type":"service_unavailable_error","code":"server_is_overloaded","message":"retry"}}`, 503, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}
			got, status, err := providerFailure(resp, httptest.NewRecorder(), true, (*openAIUsage).toUsage)
			if err == nil || errors.Is(err, ErrAcceptanceUnknown) != tc.unknown || !maps.Equal(got, tc.want) || status != tc.status {
				t.Fatalf("status=%d err=%v usage=%v want=%v", status, err, got, tc.want)
			}
			var e *ProviderError
			if tc.status == 503 && (!errors.As(err, &e) || e.Type != "service_unavailable_error" || e.Code != "server_is_overloaded") {
				t.Fatalf("lost provider identity: %#v", e)
			}
		})
	}
}
