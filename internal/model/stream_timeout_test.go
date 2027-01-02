package model

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

// The clock must advance only while both the provider and the caller wait.
// A TCP socket can block outside synctest, so run the real HTTP exchange over
// net.Pipe. This listener serves one request per subtest.
type streamListener struct{ conn net.Conn }

func (l *streamListener) Accept() (net.Conn, error) {
	c := l.conn
	if c == nil {
		return nil, net.ErrClosed
	}
	l.conn = nil
	return c, nil
}

func (l *streamListener) Close() error   { return nil }
func (l *streamListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8080} }

func streamServer(t *testing.T, handler http.Handler) string {
	// Keep the transport and its timers inside this subtest's clock.
	proxyClients.Lock()
	prev, had := proxyClients.entries["direct"]
	delete(proxyClients.entries, "direct")
	proxyClients.Unlock()
	client := clientForResolved("direct", "", nil)
	t.Cleanup(func() {
		client.CloseIdleConnections()
		proxyClients.Lock()
		defer proxyClients.Unlock()
		delete(proxyClients.entries, "direct")
		if had {
			proxyClients.entries["direct"] = prev
		}
	})

	srv := &http.Server{Handler: handler}
	t.Cleanup(func() { srv.Close() })
	client.Transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		caller, provider := net.Pipe()
		go srv.Serve(&streamListener{conn: provider})
		return caller, nil
	}
	return "http://" + (&streamListener{}).Addr().String()
}

func streamClock(check func(*testing.T)) func(*testing.T) {
	return func(t *testing.T) { synctest.Test(t, check) }
}

func TestSSELongMultiChunkStreamAndSlowTTFTAcrossProtocols(t *testing.T) {
	const idleTimeout = 60 * time.Millisecond
	prevIdle := SetStreamIdleTimeout(idleTimeout)
	prevHdr := SetResponseHeaderTimeout(500 * time.Millisecond)
	t.Cleanup(func() {
		SetStreamIdleTimeout(prevIdle)
		SetResponseHeaderTimeout(prevHdr)
	})

	for _, scenario := range []struct {
		name      string
		ttftDelay time.Duration
		chunkGap  time.Duration
		chunks    int
	}{
		// Total stream time (6 * 25ms = 150ms) exceeds 2.5x idleTimeout, while each chunk gap < idleTimeout.
		{name: "long_multi_chunk_stream", ttftDelay: 0, chunkGap: 25 * time.Millisecond, chunks: 6},
		// Pre-header TTFT (90ms) exceeds streamIdleTimeout (60ms) while staying within responseHeaderTimeout.
		{name: "slow_ttft_before_headers", ttftDelay: 90 * time.Millisecond, chunkGap: 15 * time.Millisecond, chunks: 3},
	} {
		for _, proto := range []string{"openai-chat", "anthropic", "openai-responses"} {
			t.Run(scenario.name+"/"+proto, streamClock(func(t *testing.T) {
				start := time.Now()
				url := streamServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if scenario.ttftDelay > 0 {
						select {
						case <-time.After(scenario.ttftDelay):
						case <-r.Context().Done():
							return
						}
					}
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					fl, _ := w.(http.Flusher)
					send := func(frame string) bool {
						if _, err := io.WriteString(w, frame); err != nil {
							return false
						}
						if fl != nil {
							fl.Flush()
						}
						return true
					}

					switch proto {
					case "openai-chat":
						for i := range scenario.chunks {
							if !send(fmt.Sprintf("data: {\"id\":\"c1\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"tok%d \"}}]}\n\n", i)) {
								return
							}
							select {
							case <-time.After(scenario.chunkGap):
							case <-r.Context().Done():
								return
							}
						}
						send(`data: {"id":"c1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":6}}` + "\n\n")
						send("data: [DONE]\n\n")
					case "anthropic":
						send(`event: message_start` + "\n" + `data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":10,"output_tokens":0}}}` + "\n\n")
						send(`event: content_block_start` + "\n" + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n")
						for i := range scenario.chunks {
							if !send(fmt.Sprintf("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"tok%d \"}}\n\n", i)) {
								return
							}
							select {
							case <-time.After(scenario.chunkGap):
							case <-r.Context().Done():
								return
							}
						}
						send(`event: content_block_stop` + "\n" + `data: {"type":"content_block_stop","index":0}` + "\n\n")
						send(`event: message_delta` + "\n" + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":6}}` + "\n\n")
						send(`event: message_stop` + "\n" + `data: {"type":"message_stop"}` + "\n\n")
					case "openai-responses":
						send(`event: response.created` + "\n" + `data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress","usage":{"input_tokens":10}}}` + "\n\n")
						for i := range scenario.chunks {
							if !send(fmt.Sprintf("event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":%d,\"delta\":\"tok%d \"}\n\n", i+1, i)) {
								return
							}
							select {
							case <-time.After(scenario.chunkGap):
							case <-r.Context().Done():
								return
							}
						}
						send(fmt.Sprintf("event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":%d,\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"usage\":{\"input_tokens\":10,\"output_tokens\":6}}}\n\n", scenario.chunks+1))
					}
				}))

				m := &manifest.Manifest{ProxyProfile: "direct", Upstream: manifest.Upstream{Protocol: proto, URL: url}}
				w := httptest.NewRecorder()
				var u pricing.Usage
				var status int
				var err error
				switch proto {
				case "openai-chat":
					u, status, err = Proxy(context.Background(), m, "test-model", map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, w, true)
				case "anthropic":
					u, status, err = ProxyAnthropic(context.Background(), m, "test-model", map[string]any{"stream": true, "max_tokens": 32, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, http.Header{}, w, true)
				case "openai-responses":
					u, status, err = ProxyResponses(context.Background(), m, "test-model", map[string]any{"stream": true, "input": "hi"}, http.Header{}, w, true)
				}
				if err != nil || status != http.StatusOK {
					t.Fatalf("expected clean stream completion, got status=%d err=%v body=%s", status, err, w.Body.String())
				}
				if elapsed, want := time.Since(start), scenario.ttftDelay+time.Duration(scenario.chunks)*scenario.chunkGap; elapsed != want {
					t.Fatalf("stream took %v, want %v", elapsed, want)
				}
				if u["input_tokens"] != 10 || u["output_tokens"] != 6 {
					t.Fatalf("unexpected usage: %v", u)
				}
			}))
		}
	}
}

func TestSSEIdleTimeoutTerminatesStalledStreamAcrossProtocols(t *testing.T) {
	const idleTimeout = 55 * time.Millisecond
	prevIdle := SetStreamIdleTimeout(idleTimeout)
	prevHdr := SetResponseHeaderTimeout(500 * time.Millisecond)
	t.Cleanup(func() {
		SetStreamIdleTimeout(prevIdle)
		SetResponseHeaderTimeout(prevHdr)
	})

	for _, proto := range []string{"openai-chat", "anthropic", "openai-responses"} {
		t.Run(proto, func(t *testing.T) {
			unblock := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				fl, _ := w.(http.Flusher)
				switch proto {
				case "openai-chat":
					_, _ = io.WriteString(w, `data: {"id":"c1","choices":[{"index":0,"delta":{"content":"hello"}}],"usage":{"prompt_tokens":8}}`+"\n\n")
				case "anthropic":
					_, _ = io.WriteString(w, `event: message_start`+"\n"+`data: {"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","content":[],"usage":{"input_tokens":8,"output_tokens":0}}}`+"\n\n")
					_, _ = io.WriteString(w, `event: content_block_start`+"\n"+`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}`+"\n\n")
					_, _ = io.WriteString(w, `event: content_block_delta`+"\n"+`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hello"}}`+"\n\n")
				case "openai-responses":
					_, _ = io.WriteString(w, `event: response.created`+"\n"+`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_1","status":"in_progress","usage":{"input_tokens":8}}}`+"\n\n")
					_, _ = io.WriteString(w, `event: response.output_text.delta`+"\n"+`data: {"type":"response.output_text.delta","sequence_number":1,"delta":"hello"}`+"\n\n")
				}
				if fl != nil {
					fl.Flush()
				}
				select {
				case <-unblock:
				case <-r.Context().Done():
				}
			}))
			t.Cleanup(func() {
				close(unblock)
				srv.Close()
			})

			m := &manifest.Manifest{Upstream: manifest.Upstream{Protocol: proto, URL: srv.URL}}
			w := httptest.NewRecorder()
			start := time.Now()
			var u pricing.Usage
			var status int
			var err error
			switch proto {
			case "openai-chat":
				u, status, err = Proxy(context.Background(), m, "test-model", map[string]any{"stream": true, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, w, true)
			case "anthropic":
				u, status, err = ProxyAnthropic(context.Background(), m, "test-model", map[string]any{"stream": true, "max_tokens": 32, "messages": []any{map[string]any{"role": "user", "content": "hi"}}}, http.Header{}, w, true)
			case "openai-responses":
				u, status, err = ProxyResponses(context.Background(), m, "test-model", map[string]any{"stream": true, "input": "hi"}, http.Header{}, w, true)
			}
			elapsed := time.Since(start)
			if !errors.Is(err, ErrStreamIdleTimeout) {
				t.Fatalf("expected ErrStreamIdleTimeout, got status=%d err=%v", status, err)
			}
			if elapsed > 400*time.Millisecond {
				t.Fatalf("stalled stream took too long to abort: %v", elapsed)
			}
			body := w.Body.String()
			if !strings.Contains(body, "hello") || !strings.Contains(body, `"error"`) {
				t.Fatalf("expected first chunk and error frame, got body=%q", body)
			}
			if u["input_tokens"] != 8 {
				t.Fatalf("expected partial usage input_tokens=8 preserved, got %v", u)
			}
		})
	}
}

func TestResponseHeaderTimeoutReturnsAcceptanceUnknown(t *testing.T) {
	prevHdr := SetResponseHeaderTimeout(50 * time.Millisecond)
	t.Cleanup(func() { SetResponseHeaderTimeout(prevHdr) })

	unblock := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-unblock:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(unblock)
		srv.Close()
	})

	req, err := http.NewRequest(http.MethodPost, srv.URL+"/chat/completions", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req)
	if resp != nil {
		resp.Body.Close()
	}
	if !errors.Is(err, ErrAcceptanceUnknown) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected ErrAcceptanceUnknown + DeadlineExceeded, got %v", err)
	}
}
