package model

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

const searchItem = `{"type":"web_search_call","id":"ws1","status":"completed","action":{"type":"search","queries":["a","b"]}}`

func TestProviderSearchReport(t *testing.T) {
	for _, tc := range []struct {
		proto Protocol
		body  string
		count int64
		known bool
	}{
		{ProtocolMessages, `{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"server_tool_use":{"web_search_requests":2}}}`, 2, true},
		{ProtocolMessages, `{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"server_tool_use":{"web_search_requests":0}}}`, 0, true},
		{ProtocolMessages, `{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"server_tool_use":{"web_search_requests":1.5}}}`, 0, false},
		{ProtocolResponses, `{"id":"r","status":"completed","usage":{"input_tokens":5},"output":[` + searchItem + `,{"type":"web_search_call","status":"completed","id":"ws2","action":{"type":"open_page"}}]}`, 1, true},
		{ProtocolResponses, `{"id":"r","status":"completed","usage":{"input_tokens":5},"output":[` + searchItem + `,{"type":"web_search_call","id":"ws2","status":"failed"}]}`, 1, false},
		{ProtocolResponses, `{"id":"r","status":"completed","usage":{"input_tokens":5},"output":[` + searchItem + `,{"type":"web_search_call","id":"ws2","status":"completed"}]}`, 1, false},
		{ProtocolResponses, `{"id":"r","status":"completed","usage":{"input_tokens":5},"output":[{"type":"web_search_call","status":"completed","id":"ws2","action":{"type":"find_in_page"}}]}`, 0, true},
		{ProtocolResponses, `{"id":"r","status":"completed","usage":{"input_tokens":5},"output":[]}`, 0, true},
		{ProtocolMessages, `{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":5,"server_tool_use":null}}`, 0, true},
		{ProtocolResponses, `{"id":"r","status":"completed","usage":{"input_tokens":5},"output":[{"type":"web_search_call","status":"failed"}]}`, 0, false},
	} {
		ctx, report := ObserveExchange(context.Background(), false)
		codec, _ := LookupProtocolCodec(tc.proto)
		reply, err := codec.DecodeResponse(ctx, []byte(tc.body), &IRCodecState{OriginProtocol: tc.proto, TargetProtocol: tc.proto})
		if err != nil || reply.Usage["input_tokens"] != 5 || len(reply.Usage) != 1 {
			t.Fatalf("%s tokens: %v %v", tc.proto, reply, err)
		}
		if n, ok := report.Searches(); n != tc.count || ok != tc.known {
			t.Errorf("%s: got %d/%t, want %d/%t", tc.proto, n, ok, tc.count, tc.known)
		}
	}
}

func TestInterruptedSearchReport(t *testing.T) {
	for _, tc := range []struct {
		proto  Protocol
		frames []string
		count  int64
	}{
		{ProtocolMessages, []string{
			`{"type":"message_start","message":{"id":"m","usage":{"server_tool_use":{"web_search_requests":3}}}}`,
			`{"type":"message_delta","usage":{"server_tool_use":{"web_search_requests":1}}}`,
			`{"type":"error","usage":{"server_tool_use":{"web_search_requests":-1}}}`}, 3},
		{ProtocolResponses, []string{
			`{"type":"response.output_item.done","item":` + searchItem + `}`,
			`{"type":"response.failed","response":{"id":"r","status":"failed","output":[` + searchItem + `,` + strings.Replace(searchItem, "ws1", "ws2", 1) + `]}}`}, 2},
		{ProtocolResponses, []string{`{"type":"response.output_item.done","item":` + searchItem + `}`}, 1},
	} {
		ctx, report := ObserveExchange(context.Background(), false)
		codec, _ := LookupProtocolCodec(tc.proto)
		stream := "data: " + strings.Join(tc.frames, "\n\ndata: ") + "\n\n"
		_, err := codec.DecodeStream(ctx, strings.NewReader(stream), &IRCodecState{OriginProtocol: tc.proto, TargetProtocol: tc.proto}, func(CanonicalStreamEvent) error { return nil })
		if n, ok := report.Searches(); err == nil || !ok || n != tc.count {
			t.Errorf("%s: got %d/%t, want %d on interruption, err=%v", tc.proto, n, ok, tc.count, err)
		}
	}
}

func TestNativeSearchReport(t *testing.T) {
	const usage = `"usage":{"input_tokens":7,"server_tool_use":{"web_search_requests":2}}`
	for _, tc := range []struct {
		proto  Protocol
		status int
		stream bool
		body   string
		count  int64
	}{
		{ProtocolMessages, 200, false, `{"type":"message","role":"assistant","content":[],` + usage + `}`, 2},
		{ProtocolMessages, 200, true, "data: " + `{"type":"message_delta",` + usage + `}` + "\n\n", 2},
		{ProtocolMessages, 429, false, `{"error":{"type":"rate_limit_error"},` + usage + `}`, 2},
		{ProtocolResponses, 200, false, `{"id":"r","status":"completed","output":[` + searchItem + `]}`, 1},
		{ProtocolResponses, 200, true, "data: " + `{"type":"response.output_item.done","item":` + searchItem + `}` + "\n\n", 1},
		{ProtocolResponses, 429, false, `{"error":{"type":"rate_limit_error"},"response":{"output":[` + searchItem + `]}}`, 1},
	} {
		t.Run(string(tc.proto), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "POST" || r.URL.Path != "/v1/messages" && r.URL.Path != "/v1/responses" {
					t.Error("unexpected provider request")
				}
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: server.URL + "/v1"}}
			ctx, report := ObserveExchange(context.Background(), false)
			send := ProxyResponses
			if tc.proto == ProtocolMessages {
				send = ProxyAnthropic
			}
			_, status, err := send(ctx, m, "model", map[string]any{"stream": tc.stream}, nil, httptest.NewRecorder(), true)
			if n, ok := report.Searches(); n != tc.count || !ok || status != tc.status || (err != nil) != (tc.stream || tc.status >= 300) {
				t.Fatalf("searches %d/%t, status %d, err %v", n, ok, status, err)
			}
		})
	}
}

func TestSearchZeroNeedsCompletion(t *testing.T) {
	for _, tc := range []struct {
		start, end string
		observe    func(*Exchange, []byte)
	}{
		{`{"type":"message_start","message":{"usage":{"server_tool_use":{"web_search_requests":0}}}}`, `{"type":"message_stop"}`, (*Exchange).observeMessagesSearch},
		{`{"type":"message_start","message":{"usage":{"server_tool_use":null}}}`, `{"type":"message_stop"}`, (*Exchange).observeMessagesSearch},
		{`{"type":"response.created","response":{"output":[]}}`, `{"type":"response.completed","response":{"status":"completed","output":[{"type":"message"}]}}`, (*Exchange).observeResponsesSearch},
	} {
		_, ex := ObserveExchange(t.Context(), false)
		tc.observe(ex, []byte(tc.start))
		if _, ok := ex.Searches(); ok {
			t.Error("unfinished stream counted as zero")
		}
		tc.observe(ex, []byte(tc.end))
		if n, ok := ex.Searches(); !ok || n != 0 {
			t.Error("completed stream did not report zero")
		}
	}
}
