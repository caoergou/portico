package model

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestNativeCompletionRequiresSuccessEnvelope(t *testing.T) {
	for _, tc := range []struct {
		name, protocol, payload string
		output                  float64
	}{
		{"chat error", "openai-chat", `{"error":{"message":"private supplier details"},"usage":{"completion_tokens":3}}`, 3},
		{"chat empty choices", "openai-chat", `{"choices":[]}`, 0},
		{"chat missing assistant", "openai-chat", `{"choices":[{"message":{"role":"user","content":"private supplier details"}}]}`, 0},
		{"messages error", "anthropic", `{"type":"error","error":{"message":"private supplier details"},"usage":{"output_tokens":2}}`, 2},
		{"messages null", "anthropic", `null`, 0},
		{"messages missing content", "anthropic", `{"type":"message","role":"assistant"}`, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			supplier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				io.WriteString(w, tc.payload)
			}))
			defer supplier.Close()
			m := &manifest.Manifest{Upstream: manifest.Upstream{Protocol: tc.protocol, URL: supplier.URL}}
			w := NewRecorder()
			body := map[string]any{"messages": []any{}}
			u, status, err := func() (map[string]float64, int, error) {
				if tc.protocol == "anthropic" {
					return ProxyAnthropic(context.Background(), m, "deployment", body, nil, w, true)
				}
				return Proxy(context.Background(), m, "deployment", body, w, true)
			}()
			if err == nil || strings.Contains(err.Error(), "private supplier") || w.Body.Len() != 0 || status != 200 || u["output_tokens"] != tc.output {
				t.Fatalf("err=%v upstream=%d public=%s usage=%v", err, status, w.Body.String(), u)
			}
		})
	}
}

func TestErrorReceiptBoundsAndUnknownUsage(t *testing.T) {
	for _, tc := range []struct {
		name, body        string
		unknown, reported bool
	}{
		{"empty body", "", false, false}, {"no receipt", `{"error":"rate limit"}`, false, false},
		{"null receipt", `{"usage":null}`, false, false}, {"empty receipt", `{"usage":{ }}`, false, false},
		{"explicit zero", `{"usage":{"prompt_tokens":0}}`, false, true},
		{"unknown units", `{"usage":{"total_tokens":9}}`, true, false},
		{"invalid JSON", `{"error":"rate limit","usage":`, true, false},
		{"oversized", strings.Repeat(" ", 1<<20+1), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(tc.body))}
			dst := httptest.NewRecorder()
			usage, status, err := providerFailure(response, dst, true, (*openAIUsage).toUsage)
			if status != 429 || err == nil || errors.Is(err, ErrAcceptanceUnknown) != tc.unknown || (len(usage) != 0) != tc.reported || dst.Body.Len() != 0 {
				t.Fatalf("receipt classification returned status %d, usage %v, err %v, body length %d", status, usage, err, dst.Body.Len())
			}
		})
	}
}
