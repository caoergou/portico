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
		proto   Protocol
		status  int
		stream  bool
		body    string
		count   int64
		wantOK  bool
		wantErr bool
	}{
		{ProtocolMessages, 200, false, `{"type":"message","role":"assistant","content":[],` + usage + `}`, 2, true, false},
		{ProtocolMessages, 200, true, "data: " + `{"type":"message_delta",` + usage + `}` + "\n\n", 2, true, true},
		{ProtocolMessages, 429, false, `{"error":{"type":"rate_limit_error"},` + usage + `}`, 2, true, true},
		{ProtocolResponses, 200, false, `{"id":"r","status":"completed","output":[` + searchItem + `]}`, 1, true, false},
		{ProtocolResponses, 200, true, "data: " + `{"type":"response.output_item.done","item":` + searchItem + `}` + "\n\n", 1, true, true},
		{ProtocolResponses, 429, false, `{"error":{"type":"rate_limit_error"},"response":{"output":[` + searchItem + `]}}`, 1, true, true},
		{ProtocolGemini, 200, false, `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}`, 2, true, false},
		{ProtocolGemini, 200, true, "data: " + `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\n", 1, true, false},
		{ProtocolGemini, 200, true, "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\n", 1, false, true},
		{ProtocolGemini, 429, false, `{"error":{"code":429,"message":"rate limit"},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}`, 1, false, true},
	} {
		t.Run(string(tc.proto), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				validPath := r.URL.Path == "/v1/messages" || r.URL.Path == "/v1/responses" ||
					r.URL.Path == "/v1beta/models/model:generateContent" || r.URL.Path == "/v1beta/models/model:streamGenerateContent"
				if r.Method != "POST" || !validPath {
					t.Errorf("unexpected provider request: %s %s", r.Method, r.URL.Path)
				}
				if tc.stream {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer server.Close()
			base := server.URL + "/v1"
			if tc.proto == ProtocolGemini {
				base = server.URL + "/v1beta"
			}
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: base}}
			ctx, report := ObserveExchange(context.Background(), false)
			var status int
			var err error
			switch tc.proto {
			case ProtocolMessages:
				_, status, err = ProxyAnthropic(ctx, m, "model", map[string]any{"stream": tc.stream}, nil, httptest.NewRecorder(), true)
			case ProtocolGemini:
				_, status, err = ProxyGemini(ctx, m, "model", tc.stream, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			default:
				_, status, err = ProxyResponses(ctx, m, "model", map[string]any{"stream": tc.stream}, nil, httptest.NewRecorder(), true)
			}
			if n, ok := report.Searches(); n != tc.count || ok != tc.wantOK || status != tc.status || (err != nil) != tc.wantErr {
				t.Fatalf("searches %d/%t (want %d/%t), status %d, err %v (wantErr=%t)", n, ok, tc.count, tc.wantOK, status, err, tc.wantErr)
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

func TestGeminiSearchReport(t *testing.T) {
	codec, _ := LookupProtocolCodec(ProtocolGemini)
	state := &IRCodecState{OriginProtocol: ProtocolGemini, TargetProtocol: ProtocolGemini}

	t.Run("response queries", func(t *testing.T) {
		ctx, report := ObserveExchange(context.Background(), false)
		raw := `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["go","go","rust"]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":2}}`
		if _, err := codec.DecodeResponse(ctx, []byte(raw), state); err != nil {
			t.Fatal(err)
		}
		if n, ok := report.Searches(); !ok || n != 3 {
			t.Fatalf("got %d/%t, want 3/true", n, ok)
		}
	})

	t.Run("stream growing and repeated queries", func(t *testing.T) {
		ctx, report := ObserveExchange(context.Background(), false)
		stream := strings.Join([]string{
			`data: {"candidates":[{"content":{"parts":[{"text":"a"}]},"groundingMetadata":{"webSearchQueries":["alpha"]}}]}`,
			`data: {"candidates":[{"content":{"parts":[{"text":"b"}]},"groundingMetadata":{"webSearchQueries":["alpha"]}}]}`,
			`data: {"candidates":[{"content":{"parts":[{"text":"c"}]},"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["alpha","beta"]}}],"usageMetadata":{"promptTokenCount":5,"candidatesTokenCount":3}}`,
		}, "\n\n") + "\n\n"
		if _, err := codec.DecodeStream(ctx, strings.NewReader(stream), state, func(CanonicalStreamEvent) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if n, ok := report.Searches(); !ok || n != 2 {
			t.Fatalf("got %d/%t, want 2/true", n, ok)
		}
	})

	t.Run("snake_case complete ungrounded and interrupted", func(t *testing.T) {
		ctx, report := ObserveExchange(context.Background(), false)
		raw := `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finish_reason":"STOP","grounding_metadata":{"web_search_queries":["q1"]}}]}`
		if _, err := codec.DecodeResponse(ctx, []byte(raw), state); err != nil {
			t.Fatal(err)
		}
		if n, ok := report.Searches(); !ok || n != 1 {
			t.Fatalf("snake_case got %d/%t, want 1/true", n, ok)
		}

		ctx0, report0 := ObserveExchange(context.Background(), false)
		raw0 := `{"candidates":[{"content":{"parts":[{"text":"ok"}]},"finishReason":"STOP"}]}`
		if _, err := codec.DecodeResponse(ctx0, []byte(raw0), state); err != nil {
			t.Fatal(err)
		}
		if n, ok := report0.Searches(); !ok || n != 0 {
			t.Fatalf("ungrounded complete got %d/%t, want 0/true", n, ok)
		}

		ctxI, reportI := ObserveExchange(context.Background(), false)
		streamI := `data: {"candidates":[{"content":{"parts":[{"text":"partial"}]}}]}` + "\n\n"
		_, _ = codec.DecodeStream(ctxI, strings.NewReader(streamI), state, func(CanonicalStreamEvent) error { return nil })
		if n, ok := reportI.Searches(); ok || n != 0 {
			t.Fatalf("interrupted ungrounded got %d/%t, want 0/false", n, ok)
		}
	})

	t.Run("malformed queries and error chunk", func(t *testing.T) {
		ctxM, reportM := ObserveExchange(context.Background(), false)
		rawM := `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["ok","  "]}}]}`
		if _, err := codec.DecodeResponse(ctxM, []byte(rawM), state); err != nil {
			t.Fatal(err)
		}
		if n, ok := reportM.Searches(); ok || n != 1 {
			t.Fatalf("malformed element got %d/%t, want 1/false", n, ok)
		}

		ctxE, reportE := ObserveExchange(context.Background(), false)
		streamE := strings.Join([]string{
			`data: {"candidates":[{"groundingMetadata":{"webSearchQueries":["err-q"]}}],"error":{"code":500,"message":"boom"}}`,
		}, "\n\n") + "\n\n"
		_, err := codec.DecodeStream(ctxE, strings.NewReader(streamE), state, func(CanonicalStreamEvent) error { return nil })
		if err == nil {
			t.Fatal("expected stream error")
		}
		if n, ok := reportE.Searches(); ok || n != 1 {
			t.Errorf("error chunk got %d/%t, want 1/false", n, ok)
		}
		srvE := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, streamE)
		}))
		mE := &manifest.Manifest{Upstream: manifest.Upstream{URL: srvE.URL + "/v1beta"}}
		ctxEN, reportEN := ObserveExchange(context.Background(), false)
		_, _, errEN := ProxyGemini(ctxEN, mE, "model", true, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
		srvE.Close()
		if errEN == nil {
			t.Fatal("ProxyGemini error chunk: expected stream error")
		}
		if n, ok := reportEN.Searches(); ok || n != 1 {
			t.Errorf("ProxyGemini error chunk got %d/%t, want 1/false", n, ok)
		}

		// HTTP 200 SSE errors after finishReason (5a) or after query without finishReason (5b) must mark incomplete.
		for _, tc := range []struct {
			name      string
			stream    string
			wantCount int64
		}{
			{"5a finishReason then error", "data: " + `{"candidates":[{"finishReason":"STOP"}]}` + "\n\ndata: " + `{"error":{"code":500,"message":"boom"}}` + "\n\n", 0},
			{"5b query then error", "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\ndata: " + `{"error":{"code":500,"message":"boom"}}` + "\n\n", 1},
		} {
			ctxS, repS := ObserveExchange(context.Background(), false)
			if _, err := codec.DecodeStream(ctxS, strings.NewReader(tc.stream), state, func(CanonicalStreamEvent) error { return nil }); err == nil {
				t.Errorf("DecodeStream %s: expected error", tc.name)
			}
			if n, ok := repS.Searches(); ok || n != tc.wantCount {
				t.Errorf("DecodeStream %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
			srvS := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, tc.stream)
			}))
			mS := &manifest.Manifest{Upstream: manifest.Upstream{URL: srvS.URL + "/v1beta"}}
			ctxSN, repSN := ObserveExchange(context.Background(), false)
			_, _, errSN := ProxyGemini(ctxSN, mS, "model", true, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srvS.Close()
			if errSN == nil {
				t.Errorf("ProxyGemini %s: expected error", tc.name)
			}
			if n, ok := repSN.Searches(); ok || n != tc.wantCount {
				t.Errorf("ProxyGemini %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}

		ctxG, reportG := ObserveExchange(context.Background(), false)
		streamG := strings.Join([]string{
			`data: {"candidates":[{"groundingMetadata":"bad"}]}`,
			`data: {"candidates":[{"finishReason":"STOP"}]}`,
		}, "\n\n") + "\n\n"
		if _, err := codec.DecodeStream(ctxG, strings.NewReader(streamG), state, func(CanonicalStreamEvent) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if n, ok := reportG.Searches(); ok || n != 0 {
			t.Fatalf("malformed groundingMetadata got %d/%t, want 0/false", n, ok)
		}

		// HTTP 200 inline JSON errors with queries (5e) or with finishReason (5d) must mark incomplete.
		for _, tc := range []struct {
			name      string
			raw       string
			wantCount int64
		}{
			{"inline 200 error with queries", `{"error":{"code":500,"message":"boom"},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1","q2"]}}],"usageMetadata":{"promptTokenCount":10}}`, 2},
			{"5d inline 200 error with finishReason", `{"error":{"code":500,"message":"boom"},"candidates":[{"finishReason":"STOP"}]}`, 0},
		} {
			ctx200Err, report200Err := ObserveExchange(context.Background(), false)
			if _, err := codec.DecodeResponse(ctx200Err, []byte(tc.raw), state); err == nil {
				t.Fatalf("DecodeResponse %s: expected inline 200 error", tc.name)
			}
			if n, ok := report200Err.Searches(); ok || n != tc.wantCount {
				t.Errorf("DecodeResponse %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
			srv200 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.raw)
			}))
			m200 := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv200.URL + "/v1beta"}}
			ctx200N, report200N := ObserveExchange(context.Background(), false)
			_, _, err200N := ProxyGemini(ctx200N, m200, "model", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv200.Close()
			if err200N == nil {
				t.Fatalf("ProxyGemini %s: expected inline 200 error", tc.name)
			}
			if n, ok := report200N.Searches(); ok || n != tc.wantCount {
				t.Errorf("ProxyGemini %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}

		_, reportCand := ObserveExchange(context.Background(), false)
		reportCand.observeGeminiSearch([]byte(`{"candidates":"bad"}`))
		reportCand.observeGeminiSearch([]byte(`{"candidates":[{"finishReason":"STOP"}]}`))
		if n, ok := reportCand.Searches(); ok || n != 0 {
			t.Fatalf("malformed candidates got %d/%t, want 0/false", n, ok)
		}
		ctxCandS, reportCandS := ObserveExchange(context.Background(), false)
		streamCand := strings.Join([]string{
			`data: {"candidates":"bad"}`,
			`data: {"candidates":[{"finishReason":"STOP"}]}`,
		}, "\n\n") + "\n\n"
		_, _ = codec.DecodeStream(ctxCandS, strings.NewReader(streamCand), state, func(CanonicalStreamEvent) error { return nil })
		if n, ok := reportCandS.Searches(); ok || n != 0 {
			t.Fatalf("stream malformed candidates got %d/%t, want 0/false", n, ok)
		}

		_, reportIdx := ObserveExchange(context.Background(), false)
		reportIdx.observeGeminiSearch([]byte(`{"candidates":[{"index":"x","groundingMetadata":{"webSearchQueries":["q1"]}}]}`))
		reportIdx.observeGeminiSearch([]byte(`{"candidates":[{"finishReason":"STOP"}]}`))
		if n, ok := reportIdx.Searches(); ok || n != 0 {
			t.Fatalf("malformed index got %d/%t, want 0/false", n, ok)
		}
		ctxIdxS, reportIdxS := ObserveExchange(context.Background(), false)
		streamIdx := strings.Join([]string{
			`data: {"candidates":[{"index":"x","groundingMetadata":{"webSearchQueries":["q1"]}}]}`,
			`data: {"candidates":[{"finishReason":"STOP"}]}`,
		}, "\n\n") + "\n\n"
		_, _ = codec.DecodeStream(ctxIdxS, strings.NewReader(streamIdx), state, func(CanonicalStreamEvent) error { return nil })
		if n, ok := reportIdxS.Searches(); ok || n != 0 {
			t.Fatalf("stream malformed index got %d/%t, want 0/false", n, ok)
		}

		ctxDual, reportDual := ObserveExchange(context.Background(), false)
		rawDual := `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["a"]},"grounding_metadata":{"web_search_queries":["b"]}}]}`
		if _, err := codec.DecodeResponse(ctxDual, []byte(rawDual), state); err != nil {
			t.Fatal(err)
		}
		if n, ok := reportDual.Searches(); ok || n != 0 {
			t.Fatalf("conflicting dual grounding aliases got %d/%t, want 0/false", n, ok)
		}

		// Valid chunk 1 followed by malformed chunk 2 must report (count, false), never (count, true).
		const validQ1 = `data: {"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}`
		for _, tc := range []struct {
			name       string
			chunk2     string
			wantCount  int64
			testNative bool
		}{
			{"bad candidates", `data: {"candidates":"bad"}`, 1, true},
			{"bad index", `data: {"candidates":[{"index":"x","groundingMetadata":{"webSearchQueries":["q2"]}}]}`, 1, false},
			{"bad usageMetadata", `data: {"candidates":[{"groundingMetadata":{"webSearchQueries":["q2"]}}],"usageMetadata":"bad"}`, 2, true},
			{"non-object json", `data: [1]`, 1, true},
		} {
			stream := validQ1 + "\n\n" + tc.chunk2 + "\n\n"
			ctxS, repS := ObserveExchange(context.Background(), false)
			if _, err := codec.DecodeStream(ctxS, strings.NewReader(stream), state, func(CanonicalStreamEvent) error { return nil }); err == nil {
				t.Errorf("DecodeStream %s: expected error", tc.name)
			}
			if n, ok := repS.Searches(); ok || n != tc.wantCount {
				t.Errorf("DecodeStream %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
			if tc.testNative {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "text/event-stream")
					io.WriteString(w, stream)
				}))
				m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
				ctxN, repN := ObserveExchange(context.Background(), false)
				_, _, err := ProxyGemini(ctxN, m, "model", true, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
				srv.Close()
				if err == nil {
					t.Errorf("ProxyGemini %s: expected error", tc.name)
				}
				if n, ok := repN.Searches(); ok || n != tc.wantCount {
					t.Errorf("ProxyGemini %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
				}
			}
		}

		// Non-stream DecodeResponse / ProxyGemini with valid candidates + malformed usageMetadata must mark incomplete.
		for _, tc := range []struct {
			name      string
			raw       string
			wantCount int64
		}{
			{"non-stream bad usageMetadata ungrounded", `{"candidates":[{"finishReason":"STOP"}],"usageMetadata":"bad"}`, 0},
			{"non-stream bad usageMetadata grounded", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1"]}}],"usageMetadata":"bad"}`, 1},
		} {
			ctxD, repD := ObserveExchange(context.Background(), false)
			if _, err := codec.DecodeResponse(ctxD, []byte(tc.raw), state); err == nil {
				t.Errorf("DecodeResponse %s: expected error", tc.name)
			}
			if n, ok := repD.Searches(); ok || n != tc.wantCount {
				t.Errorf("DecodeResponse %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.raw)
			}))
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
			ctxN, repN := ObserveExchange(context.Background(), false)
			_, _, err := ProxyGemini(ctxN, m, "model", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv.Close()
			if err == nil {
				t.Errorf("ProxyGemini %s: expected error", tc.name)
			}
			if n, ok := repN.Searches(); ok || n != tc.wantCount {
				t.Errorf("ProxyGemini %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}

		// Damaged non-2xx Gemini failure bodies must mark search receipt incomplete (INV-03).
		for _, tc := range []struct {
			name        string
			contentType string
			body        string
			wantCount   int64
		}{
			{"500 truncated array grounded", "application/json", `[{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]},{"candidates":[`, 1},
			{"500 truncated array finishReason", "application/json", `[{"candidates":[{"finishReason":"STOP"}]},{"error":`, 0},
			{"500 sse bad non-object frame", "text/event-stream", "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\ndata: [1]\n\n", 1},
			{"500 sse truncated trailing frame", "text/event-stream", "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\ndata: " + `{"error":`, 1},
			{"500 json bad usageMetadata finishReason", "application/json", `{"error":{"code":500},"candidates":[{"finishReason":"STOP"}],"usageMetadata":"bad"}`, 0},
			{"500 json bad usageMetadata grounded", "application/json", `{"error":{"code":500},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}],"usageMetadata":"bad"}`, 1},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, tc.body)
			}))
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
			ctxF, repF := ObserveExchange(context.Background(), false)
			_, _, _ = ProxyGemini(ctxF, m, "model", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv.Close()
			if n, ok := repF.Searches(); ok || n != tc.wantCount {
				t.Errorf("failure %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}

		// Streaming truncation, trailing lone CR, and mid-stream transport errors must mark incomplete.
		for _, tc := range []struct {
			name      string
			stream    string
			wantCount int64
		}{
			{"truncated after q1", "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\ndata: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q2"]`, 1},
			{"truncated after finishReason", "data: " + `{"candidates":[{"finishReason":"STOP"}]}` + "\n\ndata: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]`, 0},
			{"trailing lone cr after finishReason", "data: " + `{"candidates":[{"finishReason":"STOP"}]}` + "\n\n\r", 0},
		} {
			ctxS, repS := ObserveExchange(context.Background(), false)
			if _, err := codec.DecodeStream(ctxS, strings.NewReader(tc.stream), state, func(CanonicalStreamEvent) error { return nil }); err == nil {
				t.Errorf("DecodeStream %s: expected error", tc.name)
			}
			if n, ok := repS.Searches(); ok || n != tc.wantCount {
				t.Errorf("DecodeStream %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
			_, repR := ObserveExchange(context.Background(), false)
			if _, err := relayGemini(strings.NewReader(tc.stream), httptest.NewRecorder(), http.StatusOK, nil, repR); err == nil {
				t.Errorf("relayGemini %s: expected error", tc.name)
			}
			if n, ok := repR.Searches(); ok || n != tc.wantCount {
				t.Errorf("relayGemini %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}
		resetFrame := []byte("data: " + `{"candidates":[{"finishReason":"STOP"}]}` + "\n\n")
		ctxRS, repRS := ObserveExchange(context.Background(), false)
		if _, err := codec.DecodeStream(ctxRS, &failAfterReader{data: resetFrame, err: errors.New("connection reset")}, state, func(CanonicalStreamEvent) error { return nil }); err == nil {
			t.Error("DecodeStream transport reset: expected error")
		}
		if n, ok := repRS.Searches(); ok || n != 0 {
			t.Errorf("DecodeStream transport reset: got %d/%t, want 0/false", n, ok)
		}
		_, repRR := ObserveExchange(context.Background(), false)
		if _, err := relayGemini(&failAfterReader{data: resetFrame, err: errors.New("connection reset")}, httptest.NewRecorder(), http.StatusOK, nil, repRR); err == nil {
			t.Error("relayGemini transport reset: expected error")
		}
		if n, ok := repRR.Searches(); ok || n != 0 {
			t.Errorf("relayGemini transport reset: got %d/%t, want 0/false", n, ok)
		}

		// Duplicate exact keys and case-colliding keys must mark incomplete AND preserve known valid subtotals (INV-03/INV-04).
		for _, tc := range []struct {
			name      string
			raw       string
			wantCount int64
		}{
			{"dup groundingMetadata null", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"]},"groundingMetadata":null}]}`, 2},
			{"dup top-level candidates", `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1","q2"]}}],"candidates":[{"finishReason":"STOP"}]}`, 2},
			{"dup webSearchQueries empty", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"],"webSearchQueries":[]}}]}`, 2},
			{"dup groundingMetadata empty", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"]},"groundingMetadata":{}}]}`, 2},
			{"dup groundingMetadata merge", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"]},"groundingMetadata":{"webSearchQueries":["q3"]}}]}`, 3},
			{"dup webSearchQueries merge", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"],"webSearchQueries":["q3"]}}]}`, 3},
			{"dup groundingMetadata bad", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1","q2"]},"groundingMetadata":"bad"}]}`, 2},
			{"dual groundingMetadata with null snake", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1"]},"grounding_metadata":null}]}`, 1},
			{"dual webSearchQueries with null snake", `{"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1"],"web_search_queries":null}}]}`, 1},
			{"dual finishReason camel and snake", `{"candidates":[{"finishReason":"STOP","finish_reason":"MAX_TOKENS"}]}`, 0},
			{"dual finishReason with null snake", `{"candidates":[{"finishReason":"STOP","finish_reason":null}]}`, 0},
		} {
			ctxD, repD := ObserveExchange(context.Background(), false)
			_, _ = codec.DecodeResponse(ctxD, []byte(tc.raw), state)
			if n, ok := repD.Searches(); ok || n != tc.wantCount {
				t.Errorf("DecodeResponse %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, tc.raw)
			}))
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
			ctxN, repN := ObserveExchange(context.Background(), false)
			_, _, _ = ProxyGemini(ctxN, m, "model", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv.Close()
			if n, ok := repN.Searches(); ok || n != tc.wantCount {
				t.Errorf("ProxyGemini %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}
		for _, tc := range []struct {
			name      string
			raw       string
			wantCount int64
		}{
			{"500 dup groundingMetadata null", `{"error":{"code":500},"candidates":[{"finishReason":"STOP","groundingMetadata":{"webSearchQueries":["q1"]},"groundingMetadata":null}]}`, 1},
			{"500 case-colliding Candidates", `{"error":{"code":500},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}],"Candidates":[{"finishReason":"STOP"}]}`, 1},
			{"500 wrong-case Response", `{"error":{"code":500},"Response":{"candidates":[{"finishReason":"STOP"}]}}`, 0},
			{"500 wrong-case Error", `{"Error":{"code":500},"candidates":[{"finishReason":"STOP"}]}`, 0},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, tc.raw)
			}))
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
			ctxF, repF := ObserveExchange(context.Background(), false)
			_, _, _ = ProxyGemini(ctxF, m, "model", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv.Close()
			if n, ok := repF.Searches(); ok || n != tc.wantCount {
				t.Errorf("failure %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}

		// Clean-EOF interrupted grounded SSE stream without finishReason must return (1, false) and err != nil.
		interruptedGrounded := "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\n"
		ctxIG, repIG := ObserveExchange(context.Background(), false)
		if _, err := codec.DecodeStream(ctxIG, strings.NewReader(interruptedGrounded), state, func(CanonicalStreamEvent) error { return nil }); err == nil {
			t.Error("DecodeStream interrupted grounded: expected error")
		}
		if n, ok := repIG.Searches(); ok || n != 1 {
			t.Errorf("DecodeStream interrupted grounded: got %d/%t, want 1/false", n, ok)
		}
		srvIG := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, interruptedGrounded)
		}))
		mIG := &manifest.Manifest{Upstream: manifest.Upstream{URL: srvIG.URL + "/v1beta"}}
		ctxIGN, repIGN := ObserveExchange(context.Background(), false)
		_, _, errIG := ProxyGemini(ctxIGN, mIG, "model", true, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
		srvIG.Close()
		if errIG == nil {
			t.Error("ProxyGemini interrupted grounded: expected error")
		}
		if n, ok := repIGN.Searches(); ok || n != 1 {
			t.Errorf("ProxyGemini interrupted grounded: got %d/%t, want 1/false", n, ok)
		}

		// All failureReceipt paths returning ErrAcceptanceUnknown must mark Gemini searches incomplete (INV-03).
		for _, tc := range []struct {
			name        string
			contentType string
			raw         string
			wantCount   int64
		}{
			{"nested candidate error with query", "application/json", `{"error":{"code":500},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]},"error":{"code":500}}]}`, 1},
			{"nested candidate error with finishReason", "application/json", `{"error":{"code":500},"candidates":[{"finishReason":"STOP","error":{"code":500}}]}`, 0},
			{"sse non-2xx query then error", "text/event-stream", "data: " + `{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}` + "\n\ndata: " + `{"error":{"code":500}}` + "\n\n", 1},
			{"invalid usageMetadata split", "application/json", `{"error":{"code":500},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}],"usageMetadata":{"promptTokenCount":5,"cachedContentTokenCount":10}}`, 1},
			{"contradictory multi-frame usage split", "application/json", `[{"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}],"usageMetadata":{"candidatesTokenCount":9007199254740991}},{"error":{"code":500},"usageMetadata":{"thoughtsTokenCount":1}}]`, 1},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(http.StatusInternalServerError)
				io.WriteString(w, tc.raw)
			}))
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
			ctxF, repF := ObserveExchange(context.Background(), false)
			_, _, err := ProxyGemini(ctxF, m, "model", false, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv.Close()
			if !errors.Is(err, ErrAcceptanceUnknown) {
				t.Errorf("ErrAcceptanceUnknown %s: got err=%v", tc.name, err)
			}
			if n, ok := repF.Searches(); ok || n != tc.wantCount {
				t.Errorf("ErrAcceptanceUnknown %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}

		// All Gemini providerFailureField paths (including HTTP 200 stream=true JSON via prepareStreamBody and HTTP 500 object/array/SSE) must mark searches incomplete.
		for _, tc := range []struct {
			name        string
			status      int
			stream      bool
			contentType string
			raw         string
			wantCount   int64
		}{
			{"200 stream json error finishReason", http.StatusOK, true, "application/json", `{"error":{"code":500,"message":"boom"},"candidates":[{"finishReason":"STOP"}]}`, 0},
			{"200 stream json error query", http.StatusOK, true, "application/json", `{"error":{"code":500,"message":"boom"},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}`, 1},
			{"500 object finishReason", http.StatusInternalServerError, false, "application/json", `{"error":{"code":500,"message":"boom"},"candidates":[{"finishReason":"STOP"}]}`, 0},
			{"500 object query", http.StatusInternalServerError, false, "application/json", `{"error":{"code":500,"message":"boom"},"candidates":[{"groundingMetadata":{"webSearchQueries":["q1"]}}]}`, 1},
			{"500 array finishReason", http.StatusInternalServerError, false, "application/json", `[{"candidates":[{"finishReason":"STOP"}]},{"error":{"code":500,"message":"boom"}}]`, 0},
			{"500 sse finishReason", http.StatusInternalServerError, false, "text/event-stream", "data: " + `{"candidates":[{"finishReason":"STOP"}]}` + "\n\ndata: " + `{"error":{"code":500,"message":"boom"}}` + "\n\n", 0},
		} {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.raw)
			}))
			m := &manifest.Manifest{Upstream: manifest.Upstream{URL: srv.URL + "/v1beta"}}
			ctxF, repF := ObserveExchange(context.Background(), false)
			_, _, err := ProxyGemini(ctxF, m, "model", tc.stream, []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`), httptest.NewRecorder(), true)
			srv.Close()
			if err == nil {
				t.Errorf("providerFailureField %s: expected error", tc.name)
			}
			if n, ok := repF.Searches(); ok || n != tc.wantCount {
				t.Errorf("providerFailureField %s: got %d/%t, want %d/false", tc.name, n, ok, tc.wantCount)
			}
		}
	})
}

type failAfterReader struct {
	data []byte
	sent bool
	err  error
}

func (f *failAfterReader) Read(p []byte) (int, error) {
	if !f.sent {
		f.sent = true
		n := copy(p, f.data)
		return n, nil
	}
	return 0, f.err
}
