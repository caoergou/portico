package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

func geminiManifest(baseURL, key string) *manifest.Manifest {
	return &manifest.Manifest{
		Upstream: manifest.Upstream{Protocol: "gemini", URL: baseURL},
		SecretFunc: func(field string) string {
			if field == "api_key" {
				return key
			}
			return ""
		},
	}
}

func TestGeminiUsageMonotonicAndInvalidCounts(t *testing.T) {
	for _, tc := range []struct {
		name   string
		frames []string
		want   pricing.Usage
	}{
		{
			name:   "full breakdown with tool use cache and thoughts",
			frames: []string{`{"promptTokenCount":100,"toolUsePromptTokenCount":20,"cachedContentTokenCount":30,"candidatesTokenCount":40,"thoughtsTokenCount":15}`},
			want:   pricing.Usage{"input_tokens": 90, "cache_read_tokens": 30, "output_tokens": 55},
		},
		{
			name:   "absent counts remain unknown not zero",
			frames: []string{`{}`},
			want:   nil,
		},
		{
			name:   "explicit zero counts preserved",
			frames: []string{`{"promptTokenCount":0,"candidatesTokenCount":0,"cachedContentTokenCount":0}`},
			want:   pricing.Usage{"input_tokens": 0, "cache_read_tokens": 0, "output_tokens": 0},
		},
		{
			name:   "thoughts only preserved when candidates missing",
			frames: []string{`{"promptTokenCount":12,"thoughtsTokenCount":27}`},
			want:   pricing.Usage{"input_tokens": 12, "output_tokens": 27},
		},
		{
			name:   "cached exceeds prompt plus toolUse drops input and cache",
			frames: []string{`{"promptTokenCount":10,"toolUsePromptTokenCount":5,"cachedContentTokenCount":20,"candidatesTokenCount":4}`},
			want:   pricing.Usage{"output_tokens": 4},
		},
		{
			name:   "negative cached drops input and cache but keeps output",
			frames: []string{`{"promptTokenCount":10,"cachedContentTokenCount":-1,"candidatesTokenCount":3,"thoughtsTokenCount":2}`},
			want:   pricing.Usage{"output_tokens": 5},
		},
		{
			name:   "invalid thoughts marks output unknown while keeping input",
			frames: []string{`{"promptTokenCount":8,"candidatesTokenCount":6,"thoughtsTokenCount":-3}`},
			want:   pricing.Usage{"input_tokens": 8},
		},
		{
			name:   "invalid candidates marks output unknown while keeping input",
			frames: []string{`{"promptTokenCount":8,"candidatesTokenCount":-1,"thoughtsTokenCount":6}`},
			want:   pricing.Usage{"input_tokens": 8},
		},
		{
			name:   "output sum overflow marks output unknown",
			frames: []string{`{"promptTokenCount":8,"candidatesTokenCount":9007199254740991,"thoughtsTokenCount":1}`},
			want:   pricing.Usage{"input_tokens": 8},
		},
		{
			name: "later invalid count marks dimension unknown across frames",
			frames: []string{
				`{"promptTokenCount":10,"candidatesTokenCount":6,"thoughtsTokenCount":4}`,
				`{"thoughtsTokenCount":-2}`,
			},
			want: pricing.Usage{"input_tokens": 10},
		},
		{
			name: "earlier invalid count cannot be cleared by later valid frame",
			frames: []string{
				`{"promptTokenCount":10,"thoughtsTokenCount":-2}`,
				`{"candidatesTokenCount":3,"thoughtsTokenCount":5}`,
			},
			want: pricing.Usage{"input_tokens": 10},
		},
		{
			name:   "inexact integer dropped",
			frames: []string{`{"promptTokenCount":9007199254740992,"candidatesTokenCount":1.5}`},
			want:   nil,
		},
		{
			name: "monotonic across frames never shrinks or drops",
			frames: []string{
				`{"promptTokenCount":20,"thoughtsTokenCount":11}`,
				`{"promptTokenCount":15,"cachedContentTokenCount":5,"thoughtsTokenCount":7}`,
				`{"candidatesTokenCount":9,"thoughtsTokenCount":14}`,
			},
			want: pricing.Usage{"input_tokens": 15, "cache_read_tokens": 5, "output_tokens": 23},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var acc geminiUsage
			for _, raw := range tc.frames {
				var next geminiUsage
				if err := json.Unmarshal([]byte(raw), &next); err != nil {
					t.Fatal(err)
				}
				acc.update(&next)
			}
			got := acc.toUsage()
			if !maps.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
				t.Fatalf("got %v; want %v", got, tc.want)
			}
		})
	}
}

// TestProxyGeminiContractCases 覆盖 .agents/rules/protocol.md P4 全部 14 项合约用例及零密钥泄露断言。
func TestProxyGeminiContractCases(t *testing.T) {
	const (
		secretMarker   = "GEMINI_SECRET_MARKER_987654"
		upstreamSecret = "UPSTREAM_PRIVATE_DETAIL_MARKER"
		sampleReq      = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	)

	assertNoLeaks := func(t *testing.T, w *httptest.ResponseRecorder, err error) {
		t.Helper()
		if strings.Contains(w.Body.String(), secretMarker) {
			t.Fatalf("response body leaked upstream secret marker: %s", w.Body.String())
		}
		if err != nil && strings.Contains(err.Error(), secretMarker) {
			t.Fatalf("error leaked upstream secret marker: %v", err)
		}
		for k, vals := range w.Header() {
			for _, v := range vals {
				if strings.Contains(v, secretMarker) {
					t.Fatalf("response header %s leaked secret marker", k)
				}
			}
		}
	}

	// 1. completion（含完整用量与 promptFeedback.blockReason 合法 200）
	t.Run("1_completion", func(t *testing.T) {
		const replyJSON = `{"candidates":[{"content":{"role":"model","parts":[{"text":"hi"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"toolUsePromptTokenCount":3,"cachedContentTokenCount":5,"candidatesTokenCount":7,"thoughtsTokenCount":4}}`
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.RequestURI() != "/v1beta/models/gemini-2.5-pro:generateContent" {
				t.Errorf("unexpected request: %s %s", r.Method, r.URL.RequestURI())
			}
			if r.Header.Get("x-goog-api-key") != secretMarker || r.Header.Get("Authorization") != "" || r.URL.Query().Has("key") {
				t.Errorf("unexpected auth: header=%q auth=%q query=%q", r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization"), r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Request-Id", "gem-req-1")
			io.WriteString(w, replyJSON)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL+"/v1beta/", secretMarker), "models/gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantUsage := pricing.Usage{"input_tokens": 10, "cache_read_tokens": 5, "output_tokens": 11}
		if err != nil || status != 200 || w.Code != 200 || w.Body.String() != replyJSON || w.Header().Get("X-Request-Id") != "gem-req-1" || !maps.Equal(u, wantUsage) {
			t.Fatalf("status=%d err=%v usage=%v body=%s", status, err, u, w.Body.String())
		}
	})

	t.Run("1b_completion_prompt_blocked_valid", func(t *testing.T) {
		const replyJSON = `{"promptFeedback":{"blockReason":"SAFETY"},"usageMetadata":{"promptTokenCount":9}}`
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, replyJSON)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if err != nil || status != 200 || w.Body.String() != replyJSON || !maps.Equal(u, pricing.Usage{"input_tokens": 9}) {
			t.Fatalf("status=%d err=%v usage=%v body=%s", status, err, u, w.Body.String())
		}
	})

	// 2. completion without usage
	t.Run("2_completion_without_usage", func(t *testing.T) {
		const replyJSON = `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, replyJSON)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if err != nil || status != 200 || u != nil || w.Body.String() != replyJSON {
			t.Fatalf("status=%d err=%v usage=%v body=%s", status, err, u, w.Body.String())
		}
	})

	// 3. stream
	t.Run("3_stream", func(t *testing.T) {
		frames := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello \"}]}}],\"usageMetadata\":{\"promptTokenCount\":10}}\n\n" +
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":6}}\n\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RequestURI() != "/v1beta/models/gemini-2.5-pro:streamGenerateContent?alt=sse" || r.Header.Get("Accept") != "text/event-stream" {
				t.Errorf("unexpected stream request: %s accept=%q", r.URL.RequestURI(), r.Header.Get("Accept"))
			}
			if r.Header.Get("x-goog-api-key") != secretMarker || r.URL.Query().Has("key") {
				t.Errorf("unexpected stream auth: %q query=%q", r.Header.Get("x-goog-api-key"), r.URL.RawQuery)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, frames)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL+"/v1beta", secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantBody := strings.ReplaceAll(frames, "\r\n", "\n")
		wantUsage := pricing.Usage{"input_tokens": 10, "output_tokens": 6}
		if err != nil || status != 200 || w.Body.String() != wantBody || !maps.Equal(u, wantUsage) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	// 3b. CRLF 分隔、尾部完整注释帧与多行空行不能被流式追踪器误判为截断。
	t.Run("3b_stream_crlf_trailing_keepalive_and_blank_lines", func(t *testing.T) {
		frames := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hello \"}]}}],\"usageMetadata\":{\"promptTokenCount\":10}}\r\n\r\n" +
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"world\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":6}}\r\n\r\n" +
			": keepalive\r\n\r\n\r\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, frames)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL+"/v1beta", secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantBody := strings.ReplaceAll(frames, "\r\n", "\n")
		wantUsage := pricing.Usage{"input_tokens": 10, "output_tokens": 6}
		if err != nil || status != 200 || w.Body.String() != wantBody || !maps.Equal(u, wantUsage) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	// 4. stream without usage
	t.Run("4_stream_without_usage", func(t *testing.T) {
		frames := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]},\"finishReason\":\"STOP\"}]}\n\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, frames)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if err != nil || status != 200 || u != nil || w.Body.String() != frames {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	// 5. stream with cached tokens + thoughts mid-stream interrupt
	t.Run("5_stream_with_cached_and_thoughts", func(t *testing.T) {
		frames := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"thinking\",\"thought\":true}]}}],\"usageMetadata\":{\"promptTokenCount\":40,\"toolUsePromptTokenCount\":10,\"cachedContentTokenCount\":15,\"thoughtsTokenCount\":22}}\n\n" +
			"data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"answer\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"candidatesTokenCount\":8,\"thoughtsTokenCount\":25}}\n\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, frames)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantUsage := pricing.Usage{"input_tokens": 35, "cache_read_tokens": 15, "output_tokens": 33}
		if err != nil || status != 200 || !maps.Equal(u, wantUsage) {
			t.Fatalf("status=%d err=%v usage=%v", status, err, u)
		}
	})

	// 6. interrupted（包括思考中途断流、无 finishReason EOF、截断末帧、中段 error 帧、空闲超时）
	t.Run("6_interrupted_eof_during_thinking", func(t *testing.T) {
		frames := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"thought\",\"thought\":true}]}}],\"usageMetadata\":{\"promptTokenCount\":20,\"thoughtsTokenCount\":19}}\n\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, frames)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantUsage := pricing.Usage{"input_tokens": 20, "output_tokens": 19}
		if !errors.Is(err, io.ErrUnexpectedEOF) || status != 200 || !maps.Equal(u, wantUsage) || !strings.HasSuffix(w.Body.String(), geminiStreamError) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	t.Run("6b_interrupted_truncated_terminal_frame", func(t *testing.T) {
		first := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part1\"}]}}],\"usageMetadata\":{\"promptTokenCount\":7}}\n\n"
		// 缺少帧尾空行，不得交付给客户端也不得视为完成。
		truncated := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"part2\"}]},\"finishReason\":\"STOP\"}]}\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, first+truncated)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if !errors.Is(err, io.ErrUnexpectedEOF) || status != 200 || u["input_tokens"] != 7 || strings.Contains(w.Body.String(), "part2") || !strings.HasSuffix(w.Body.String(), geminiStreamError) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	t.Run("6c_interrupted_midstream_error_frame_redacted", func(t *testing.T) {
		frames := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"ok\"}]}}],\"usageMetadata\":{\"promptTokenCount\":14}}\n\n" +
			fmt.Sprintf("data: {\"error\":{\"code\":500,\"message\":%q},\"usageMetadata\":{\"thoughtsTokenCount\":6}}\n\n", upstreamSecret)
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, frames)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if err == nil || status != 200 || u["input_tokens"] != 14 || u["output_tokens"] != 6 ||
			strings.Contains(w.Body.String(), upstreamSecret) || strings.Contains(err.Error(), upstreamSecret) ||
			!strings.HasSuffix(w.Body.String(), geminiStreamError) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	t.Run("6d_interrupted_stream_idle_timeout", func(t *testing.T) {
		prevIdle := SetStreamIdleTimeout(50 * time.Millisecond)
		t.Cleanup(func() { SetStreamIdleTimeout(prevIdle) })
		release := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fl, _ := w.(http.Flusher)
			io.WriteString(w, "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"hi\"}]}}],\"usageMetadata\":{\"promptTokenCount\":5}}\n\n")
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer up.Close()
		defer close(release)
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if !errors.Is(err, ErrStreamIdleTimeout) || status != 200 || u["input_tokens"] != 5 || !strings.HasSuffix(w.Body.String(), geminiStreamError) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	t.Run("6e_interrupted_truncated_tail_frame_after_finish_reason", func(t *testing.T) {
		finishFrame := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":9,\"candidatesTokenCount\":3}}\n\n"
		for _, tc := range []struct {
			name string
			tail string
		}{
			{"truncated_usage_frame_missing_blank_line", "data: {\"usageMetadata\":{\"candidatesTokenCount\":99}}\n"},
			{"truncated_error_frame_no_newline", "data: {\"error\":{\"code\":500,\"message\":\"boom\"}}"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, finishFrame+tc.tail)
				}))
				defer up.Close()
				w := httptest.NewRecorder()
				u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
				assertNoLeaks(t, w, err)
				wantUsage := pricing.Usage{"input_tokens": 9, "output_tokens": 3}
				if !errors.Is(err, io.ErrUnexpectedEOF) || status != 200 || !maps.Equal(u, wantUsage) || !strings.HasSuffix(w.Body.String(), geminiStreamError) {
					t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
				}
			})
		}
	})

	t.Run("6f_interrupted_chunked_raw_disconnect_after_finish_reason", func(t *testing.T) {
		frame := "data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"done\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":11,\"candidatesTokenCount\":4}}\n\n"
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("hijack unsupported")
				return
			}
			conn, rw, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack failed: %v", err)
				return
			}
			defer conn.Close()
			// 发送带 finishReason 的完整 chunk 后直接裸断连，故意不发送 chunked 终止块 0\r\n\r\n。
			fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", len(frame), frame)
			_ = rw.Flush()
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantUsage := pricing.Usage{"input_tokens": 11, "output_tokens": 4}
		if !errors.Is(err, io.ErrUnexpectedEOF) || status != 200 || !maps.Equal(u, wantUsage) || !strings.HasSuffix(w.Body.String(), geminiStreamError) {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	// 7. interrupted before content（空流 EOF 与首帧 error 均不得写任何客户端字节）
	t.Run("7_interrupted_before_content", func(t *testing.T) {
		for _, sub := range []struct {
			name    string
			payload string
			wantIn  float64
		}{
			{"empty_eof", "", 0},
			{"comment_then_eof", ": keepalive\n\n", 0},
			{"first_frame_error", fmt.Sprintf("data: {\"error\":{\"code\":500,\"message\":%q},\"usageMetadata\":{\"promptTokenCount\":4}}\n\n", upstreamSecret), 4},
		} {
			t.Run(sub.name, func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, sub.payload)
				}))
				defer up.Close()
				w := httptest.NewRecorder()
				u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
				assertNoLeaks(t, w, err)
				if err == nil || status != 200 || w.Body.Len() != 0 || u["input_tokens"] != sub.wantIn || strings.Contains(err.Error(), upstreamSecret) {
					t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
				}
			})
		}
	})

	// 8. error with usage（429 带 usageMetadata 保留计费并阻断重放）
	t.Run("8_error_with_usage", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "12")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `{"error":{"code":429,"message":%q},"usageMetadata":{"promptTokenCount":18,"thoughtsTokenCount":5}}`, upstreamSecret)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		wantUsage := pricing.Usage{"input_tokens": 18, "output_tokens": 5}
		if err == nil || errors.Is(err, ErrAcceptanceUnknown) || status != 429 || !maps.Equal(u, wantUsage) || w.Header().Get("Retry-After") != "12" || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v retry=%q body=%q", status, err, u, w.Header().Get("Retry-After"), w.Body.String())
		}
	})

	// 9. 429 without usage（无用量且非未知受理，允许上层调度切备）
	t.Run("9_429_without_usage", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `{"error":{"code":429,"message":%q}}`, upstreamSecret)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if err == nil || errors.Is(err, ErrAcceptanceUnknown) || status != 429 || len(u) != 0 || w.Header().Get("Retry-After") != "7" || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})

	// 10. connection refused -> ErrProviderNotReached
	t.Run("10_connection_refused", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := ln.Addr().String()
		ln.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest("http://"+addr, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if !errors.Is(err, ErrProviderNotReached) || status != 0 || len(u) != 0 {
			t.Fatalf("status=%d err=%v usage=%v; want ErrProviderNotReached", status, err, u)
		}
	})

	// 11. disconnect after the request was sent -> ErrAcceptanceUnknown
	t.Run("11_disconnect_after_request_sent", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Error("hijack unsupported")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				return
			}
			conn.Close()
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if !errors.Is(err, ErrAcceptanceUnknown) || status != 0 || len(u) != 0 {
			t.Fatalf("status=%d err=%v usage=%v; want ErrAcceptanceUnknown", status, err, u)
		}
	})

	// 12. truncated error body / unknown usage units -> ErrAcceptanceUnknown
	t.Run("12_truncated_error_body", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			body string
		}{
			{"truncated_json", `{"error":{"code":429},"usageMetadata":`},
			{"unknown_usage_units", `{"error":{"code":429},"usageMetadata":{"totalTokenCount":9}}`},
			{"oversized_error", strings.Repeat(" ", 1<<20+1)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusTooManyRequests)
					io.WriteString(w, tc.body)
				}))
				defer up.Close()
				w := httptest.NewRecorder()
				u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
				assertNoLeaks(t, w, err)
				if !errors.Is(err, ErrAcceptanceUnknown) || status != 429 || len(u) != 0 || w.Body.Len() != 0 {
					t.Fatalf("status=%d err=%v usage=%v bodyLen=%d; want ErrAcceptanceUnknown", status, err, u, w.Body.Len())
				}
			})
		}
	})

	// 13. 200 with an embedded error / empty candidates
	t.Run("13_200_with_embedded_error", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			payload string
			wantOut float64
		}{
			{"embedded_error_with_usage", fmt.Sprintf(`{"error":{"code":500,"message":%q},"usageMetadata":{"candidatesTokenCount":3}}`, upstreamSecret), 3},
			{"empty_candidates_no_block", `{"candidates":[]}`, 0},
			{"null_json", `null`, 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					io.WriteString(w, tc.payload)
				}))
				defer up.Close()
				w := httptest.NewRecorder()
				u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
				assertNoLeaks(t, w, err)
				if err == nil || status != 200 || w.Body.Len() != 0 || u["output_tokens"] != tc.wantOut || strings.Contains(err.Error(), upstreamSecret) {
					t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
				}
			})
		}
	})

	// 14. client cancel
	t.Run("14_client_cancel", func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			close(started)
			select {
			case <-release:
			case <-r.Context().Done():
			}
		}))
		defer up.Close()
		defer close(release)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-started
			cancel()
		}()
		w := httptest.NewRecorder()
		_, _, err := ProxyGemini(ctx, geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", false, []byte(sampleReq), w, true)
		assertNoLeaks(t, w, err)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v; want context.Canceled", err)
		}
	})
}

func TestProxyGeminiCountTokensAndMockAndOrigin(t *testing.T) {
	const secretMarker = "GEMINI_COUNT_SECRET_MARKER"

	t.Run("countTokens success and embedded error", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.RequestURI() != "/v1beta/models/gemini-2.5-flash:countTokens" || r.Header.Get("x-goog-api-key") != secretMarker || r.URL.Query().Has("key") {
				t.Errorf("unexpected countTokens request: %s header=%q", r.URL.RequestURI(), r.Header.Get("x-goog-api-key"))
			}
			io.WriteString(w, `{"totalTokens":42}`)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		_, status, err := ProxyGeminiCountTokens(context.Background(), geminiManifest(up.URL+"/v1beta", secretMarker), "models/gemini-2.5-flash", []byte(`{"contents":[{"parts":[{"text":"hi"}]}]}`), w, true)
		if err != nil || status != 200 || w.Body.String() != `{"totalTokens":42}` {
			t.Fatalf("status=%d err=%v body=%s", status, err, w.Body.String())
		}

		badUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			io.WriteString(w, `{"error":{"code":400,"message":"private"}}`)
		}))
		defer badUp.Close()
		wBad := httptest.NewRecorder()
		_, status, err = ProxyGeminiCountTokens(context.Background(), geminiManifest(badUp.URL, secretMarker), "gemini-2.5-flash", []byte(`{}`), wBad, true)
		if err == nil || status != 200 || wBad.Body.Len() != 0 {
			t.Fatalf("embedded error countTokens: status=%d err=%v body=%q", status, err, wBad.Body.String())
		}
	})

	t.Run("mock deterministic and #down fixture", func(t *testing.T) {
		m := &manifest.Manifest{ID: "gemini-primary", Upstream: manifest.Upstream{Protocol: "mock"}}
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), m, "gemini-mock", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hello world"}]}]}`), w, true)
		if err != nil || status != 200 || u["input_tokens"] <= 0 || u["output_tokens"] <= 0 || !strings.Contains(w.Body.String(), "hello world") {
			t.Fatalf("mock non-stream: status=%d err=%v usage=%v body=%s", status, err, u, w.Body.String())
		}

		wStream := httptest.NewRecorder()
		u, status, err = ProxyGemini(context.Background(), m, "gemini-mock", true, []byte(`{"contents":[{"role":"user","parts":[{"text":"stream hi"}]}]}`), wStream, true)
		if err != nil || status != 200 || u["output_tokens"] <= 0 || !strings.Contains(wStream.Body.String(), `"finishReason":"STOP"`) {
			t.Fatalf("mock stream: status=%d err=%v usage=%v body=%s", status, err, u, wStream.Body.String())
		}

		wDown := httptest.NewRecorder()
		_, status, err = ProxyGemini(context.Background(), m, "gemini-mock", false, []byte(`{"contents":[{"parts":[{"text":"#down:gemini-primary"}]}]}`), wDown, true)
		if err == nil || status != http.StatusServiceUnavailable || wDown.Body.Len() != 0 {
			t.Fatalf("mock #down: status=%d err=%v body=%q", status, err, wDown.Body.String())
		}

		wCount := httptest.NewRecorder()
		_, status, err = ProxyGeminiCountTokens(context.Background(), m, "gemini-mock", []byte(`{"contents":[{"parts":[{"text":"two words"}]}]}`), wCount, true)
		if err != nil || status != 200 || !strings.Contains(wCount.Body.String(), `"totalTokens":10`) {
			t.Fatalf("mock countTokens: status=%d err=%v body=%s", status, err, wCount.Body.String())
		}
	})

	t.Run("official URL path escaping and origin check", func(t *testing.T) {
		orig := channelRequest
		t.Cleanup(func() { channelRequest = orig })
		var captured *http.Request
		channelRequest = func(_ *manifest.Manifest, req *http.Request) (*http.Response, error) {
			captured = req.Clone(req.Context())
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"finishReason":"STOP"}]}`)),
			}, nil
		}
		m := geminiManifest("https://generativelanguage.googleapis.com/v1beta", secretMarker)
		_, status, err := ProxyGemini(context.Background(), m, "models/gemini/2.5?x=1", false, []byte(`{}`), httptest.NewRecorder(), true)
		if err != nil || status != 200 {
			t.Fatalf("ProxyGemini failed: status=%d err=%v", status, err)
		}
		wantURL := "https://generativelanguage.googleapis.com/v1beta/models/gemini%2F2.5%3Fx=1:generateContent"
		if captured == nil || captured.URL.String() != wantURL || captured.Header.Get("x-goog-api-key") != secretMarker || captured.Header.Get("Authorization") != "" {
			t.Fatalf("unexpected captured request: url=%v x-goog=%q auth=%q", captured.URL, captured.Header.Get("x-goog-api-key"), captured.Header.Get("Authorization"))
		}

		// 恢复真实 DoChannelRequest，校验 TOLLARCH_CHANNEL_KEY_GEMINI 严禁向非官方主机出站（INV-17）。
		channelRequest = orig
		env := "TOLLARCH_CHANNEL_KEY_GEMINI"
		t.Setenv(env, secretMarker)
		var hits atomic.Int32
		rogue := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			hits.Add(1)
			w.WriteHeader(http.StatusOK)
		}))
		defer rogue.Close()
		rogueManifest := &manifest.Manifest{
			Upstream:  manifest.Upstream{Protocol: "gemini", URL: rogue.URL + "/v1beta"},
			APIKeyEnv: &env,
		}
		_, _, err = ProxyGemini(context.Background(), rogueManifest, "gemini-2.5-pro", false, []byte(`{}`), httptest.NewRecorder(), true)
		if !errors.Is(err, provider.ErrCredentialOrigin) || hits.Load() != 0 {
			t.Fatalf("expected ErrCredentialOrigin with 0 hits, got err=%v hits=%d", err, hits.Load())
		}
	})
}

func TestProxyGeminiArrayErrorBodies(t *testing.T) {
	const (
		secretMarker   = "GEMINI_ARR_SECRET_MARKER"
		upstreamSecret = "UPSTREAM_ARR_PRIVATE_DETAIL"
		sampleReq      = `{"contents":[{"role":"user","parts":[{"text":"hello"}]}]}`
	)

	t.Run("array error truncated returns ErrAcceptanceUnknown", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `[{"error":{"code":429},"usageMetadata":`)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		if !errors.Is(err, ErrAcceptanceUnknown) || status != 429 || len(u) != 0 || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v bodyLen=%d; want ErrAcceptanceUnknown", status, err, u, w.Body.Len())
		}
	})

	t.Run("array error with unknown usage units returns ErrAcceptanceUnknown", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `[{"error":{"code":429},"usageMetadata":{"totalTokenCount":9}}]`)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		if !errors.Is(err, ErrAcceptanceUnknown) || status != 429 || len(u) != 0 || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v bodyLen=%d; want ErrAcceptanceUnknown", status, err, u, w.Body.Len())
		}
	})

	t.Run("array 429 with usage preserves usage without ErrAcceptanceUnknown", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "9")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `[{"error":{"code":429,"message":%q},"usageMetadata":{"promptTokenCount":18,"thoughtsTokenCount":5}}]`, upstreamSecret)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		wantUsage := pricing.Usage{"input_tokens": 18, "output_tokens": 5}
		if err == nil || errors.Is(err, ErrAcceptanceUnknown) || status != 429 || !maps.Equal(u, wantUsage) || w.Header().Get("Retry-After") != "9" || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v retry=%q body=%q", status, err, u, w.Header().Get("Retry-After"), w.Body.String())
		}
	})

	t.Run("plain array 429 without usage stays replayable status error", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(http.StatusTooManyRequests)
			fmt.Fprintf(w, `[{"error":{"code":429,"message":%q,"status":"RESOURCE_EXHAUSTED"}}]`, upstreamSecret)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		if err == nil || errors.Is(err, ErrAcceptanceUnknown) || status != 429 || len(u) != 0 || w.Header().Get("Retry-After") != "5" || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v retry=%q body=%q", status, err, u, w.Header().Get("Retry-After"), w.Body.String())
		}
	})

	t.Run("multi-element array 429 aggregates monotonic usage", func(t *testing.T) {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusTooManyRequests)
			io.WriteString(w, `[{"usageMetadata":{"promptTokenCount":12}},{"error":{"code":429,"message":"quota"},"usageMetadata":{"promptTokenCount":20,"thoughtsTokenCount":7}}]`)
		}))
		defer up.Close()
		w := httptest.NewRecorder()
		u, status, err := ProxyGemini(context.Background(), geminiManifest(up.URL, secretMarker), "gemini-2.5-pro", true, []byte(sampleReq), w, true)
		wantUsage := pricing.Usage{"input_tokens": 20, "output_tokens": 7}
		if err == nil || errors.Is(err, ErrAcceptanceUnknown) || status != 429 || !maps.Equal(u, wantUsage) || w.Body.Len() != 0 {
			t.Fatalf("status=%d err=%v usage=%v body=%q", status, err, u, w.Body.String())
		}
	})
}

func TestEgressSanitizesXGoogAPIKey(t *testing.T) {
	var gotHeader []string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = append([]string(nil), r.Header.Values("X-Goog-Api-Key")...)
		io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	// 1. 无通道凭证时，必须剥离调用方携带的 x-goog-api-key。
	req1, _ := http.NewRequest(http.MethodPost, upstream.URL, nil)
	req1.Header.Set("x-goog-api-key", "pk-caller-gemini-marker")
	resp1, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req1)
	if err != nil {
		t.Fatal(err)
	}
	resp1.Body.Close()
	if len(gotHeader) != 0 {
		t.Fatalf("x-goog-api-key leaked without channel credential: %v", gotHeader)
	}

	// 2. 有通道凭证但不匹配时，必须剥离。
	envName := "TOLLARCH_TEST_GEMINI_EGRESS_KEY"
	t.Setenv(envName, "upstream-gemini-secret")
	req2, _ := http.NewRequest(http.MethodPost, upstream.URL, nil)
	req2.Header.Set("x-goog-api-key", "pk-caller-gemini-marker")
	resp2, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct", APIKeyEnv: &envName}, req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if len(gotHeader) != 0 {
		t.Fatalf("mismatched x-goog-api-key leaked upstream: %v", gotHeader)
	}

	// 3. 多值头必须剥离，防止夹带第二份密钥。
	req3, _ := http.NewRequest(http.MethodPost, upstream.URL, nil)
	req3.Header.Add("x-goog-api-key", "upstream-gemini-secret")
	req3.Header.Add("x-goog-api-key", "pk-caller-gemini-marker")
	resp3, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct", APIKeyEnv: &envName}, req3)
	if err != nil {
		t.Fatal(err)
	}
	resp3.Body.Close()
	if len(gotHeader) != 0 {
		t.Fatalf("multi-value x-goog-api-key leaked upstream: %v", gotHeader)
	}

	// 4. 单值且与通道凭证完全匹配时正常放行。
	req4, _ := http.NewRequest(http.MethodPost, upstream.URL, nil)
	req4.Header.Set("x-goog-api-key", "upstream-gemini-secret")
	resp4, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct", APIKeyEnv: &envName}, req4)
	if err != nil {
		t.Fatal(err)
	}
	resp4.Body.Close()
	if len(gotHeader) != 1 || gotHeader[0] != "upstream-gemini-secret" {
		t.Fatalf("matched x-goog-api-key was not forwarded: %v", gotHeader)
	}
}
