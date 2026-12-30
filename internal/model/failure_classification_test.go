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
	"github.com/caoergou/tollarch/internal/provider"
)

func TestProviderErrorExtractsSignalsWithoutRetainingRawMessage(t *testing.T) {
	t.Parallel()
	const marker = "secret-prompt-echo-never-store-9911"
	cases := []struct {
		name     string
		status   int
		body     string
		wantCode string
		wantBase int
		wantPhr  provider.FailurePhrase
	}{
		{
			name:    "anthropic credit balance phrase",
			status:  400,
			body:    `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low. ` + marker + `"}}`,
			wantPhr: provider.PhraseCreditBalanceLow,
		},
		{
			name:     "google rpc details reason",
			status:   400,
			body:     `{"error":{"code":400,"message":"API key not valid ` + marker + `","status":"INVALID_ARGUMENT","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"API_KEY_INVALID"}]}}`,
			wantCode: "API_KEY_INVALID",
			wantPhr:  provider.PhraseInvalidAPIKey,
		},
		{
			name:     "numeric provider error code different from status",
			status:   429,
			body:     `{"error":{"code":1113,"message":"账户余额不足 ` + marker + `"}}`,
			wantCode: "1113",
			wantPhr:  provider.PhraseCreditBalanceLow,
		},
		{
			name:     "minimax base_resp envelope",
			status:   200,
			body:     `{"choices":null,"base_resp":{"status_code":1008,"status_msg":"insufficient balance ` + marker + `"}}`,
			wantBase: 1008,
			wantPhr:  provider.PhraseCreditBalanceLow,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pe := newProviderError(tc.status, []byte(tc.body))
			if strings.Contains(pe.Error(), marker) {
				t.Fatalf("ProviderError.Error() leaked raw message: %q", pe.Error())
			}
			if pe.Code != tc.wantCode || pe.BaseCode != tc.wantBase || pe.Phrase != tc.wantPhr {
				t.Fatalf("got Code=%q BaseCode=%d Phrase=%q, want Code=%q BaseCode=%d Phrase=%q",
					pe.Code, pe.BaseCode, pe.Phrase, tc.wantCode, tc.wantBase, tc.wantPhr)
			}
		})
	}
}

func TestMiniMaxHTTP200InlineBaseRespRecognizedWithoutBreakingSuccess(t *testing.T) {
	t.Parallel()
	const marker = "minimax-secret-status-msg-7788"

	for _, tc := range []struct {
		name     string
		protocol string
		stream   bool
		payload  string
		wantBase int
		wantOK   bool
	}{
		{
			name:     "chat 200 base_resp 1008 null choices",
			protocol: "openai-chat",
			payload:  `{"id":"01","choices":null,"base_resp":{"status_code":1008,"status_msg":"insufficient balance ` + marker + `"}}`,
			wantBase: 1008,
		},
		{
			name:     "chat 200 base_resp 1027 empty assistant choice",
			protocol: "openai-chat",
			payload:  `{"id":"02","choices":[{"finish_reason":"sensitive","message":{"role":"assistant","content":""}}],"base_resp":{"status_code":1027,"status_msg":"output sensitive ` + marker + `"}}`,
			wantBase: 1027,
		},
		{
			name:     "chat stream=true returning 200 application/json base_resp 1039",
			protocol: "openai-chat",
			stream:   true,
			payload:  `{"base_resp":{"status_code":1039,"status_msg":"token limit ` + marker + `"}}`,
			wantBase: 1039,
		},
		{
			name:     "chat 200 base_resp 0 valid completion succeeds",
			protocol: "openai-chat",
			payload:  `{"id":"03","choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hello world"}}],"usage":{"prompt_tokens":4,"completion_tokens":2},"base_resp":{"status_code":0,"status_msg":"success"}}`,
			wantOK:   true,
		},
		{
			name:     "messages 200 base_resp 2049",
			protocol: "anthropic",
			payload:  `{"base_resp":{"status_code":2049,"status_msg":"invalid api key ` + marker + `"}}`,
			wantBase: 2049,
		},
		{
			name:     "messages stream=true returning 200 application/json base_resp 1008",
			protocol: "anthropic",
			stream:   true,
			payload:  `{"base_resp":{"status_code":1008,"status_msg":"insufficient balance ` + marker + `"}}`,
			wantBase: 1008,
		},
		{
			name:     "responses 200 base_resp 1008",
			protocol: "openai-responses",
			payload:  `{"base_resp":{"status_code":1008,"status_msg":"insufficient balance ` + marker + `"}}`,
			wantBase: 1008,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.payload)
			}))
			defer srv.Close()

			m := &manifest.Manifest{Upstream: manifest.Upstream{Protocol: tc.protocol, URL: srv.URL}}
			rec := NewRecorder()
			var err error
			switch tc.protocol {
			case "anthropic":
				_, _, err = ProxyAnthropic(context.Background(), m, "MiniMax-M3.1-Flash", map[string]any{"stream": tc.stream, "messages": []any{}}, http.Header{}, rec, true)
			case "openai-responses":
				_, _, err = ProxyResponses(context.Background(), m, "MiniMax-M3.1-Flash", map[string]any{"stream": tc.stream, "input": "hi"}, http.Header{}, rec, true)
			default:
				_, _, err = Proxy(context.Background(), m, "MiniMax-M3.1-Flash", map[string]any{"stream": tc.stream, "messages": []any{}}, rec, true)
			}
			if tc.wantOK {
				if err != nil || !strings.Contains(rec.Body.String(), "hello world") {
					t.Fatalf("valid base_resp=0 completion failed: err=%v body=%s", err, rec.Body.String())
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error for inline base_resp failure, got nil (body=%s)", rec.Body.String())
			}
			if strings.Contains(err.Error(), marker) || rec.Body.Len() != 0 {
				t.Fatalf("leaked raw error or committed bytes: err=%v body=%q", err, rec.Body.String())
			}
			var pe *ProviderError
			if !errors.As(err, &pe) || pe.BaseCode != tc.wantBase {
				t.Fatalf("expected *ProviderError with BaseCode=%d, got %T (%+v)", tc.wantBase, err, err)
			}
		})
	}
}
