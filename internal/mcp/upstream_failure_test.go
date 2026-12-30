package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/model"
)

// Whether a failed call can have run decides what it costs, so each failure is
// exactly one of: not sent, refused, or not known.
func TestUpstreamSaysHowACallFailed(t *testing.T) {
	kinds := []error{ErrNotReached, ErrNotOpened, ErrRefused, model.ErrAcceptanceUnknown}
	drop := func(w http.ResponseWriter) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		conn.Close()
	}
	reply := func(status int, contentType, body string) func(http.ResponseWriter, Request) {
		return func(w http.ResponseWriter, req Request) {
			w.Header().Set("Content-Type", contentType)
			w.WriteHeader(status)
			_, _ = io.WriteString(w, strings.ReplaceAll(body, "$ID", string(req.ID)))
		}
	}
	const jsonType = "application/json"
	for name, tc := range map[string]struct {
		method string // where the server fails
		answer func(http.ResponseWriter, Request)
		want   error
		text   string
	}{
		"open: connection lost": {"initialize", func(w http.ResponseWriter, _ Request) { drop(w) }, ErrNotOpened, "EOF"},
		"open: not JSON":        {"initialize", reply(200, jsonType, "<html>"), ErrNotOpened, "not one to this call"},
		"open: other ID":        {"initialize", reply(200, jsonType, `{"id":99,"result":{}}`), ErrNotOpened, "not one to this call"},
		"open: HTTP 401":        {"initialize", reply(401, jsonType, "who are you"), ErrNotOpened, "HTTP 401: who are you"},
		"open: HTTP 500":        {"initialize", reply(500, jsonType, ""), ErrNotOpened, "HTTP 500"},
		"open: JSON-RPC error":  {"initialize", reply(200, jsonType, `{"id":$ID,"error":{"code":-32600,"message":"old version"}}`), ErrNotOpened, "JSON-RPC error -32600: old version"},

		"HTTP 400":              {"tools/call", reply(400, jsonType, "bad call"), ErrRefused, "HTTP 400: bad call"},
		"HTTP 401 without body": {"tools/call", reply(401, jsonType, ""), ErrRefused, "HTTP 401"},
		"HTTP 429 as JSON":      {"tools/call", reply(429, jsonType, `{"error":"slow down"}`), ErrRefused, "slow down"},
		"HTTP 400 cut off":      {"tools/call", reply(400, jsonType, `{"error":"slow`), model.ErrAcceptanceUnknown, "HTTP 400"},
		"HTTP 400 too long":     {"tools/call", reply(400, jsonType, strings.Repeat("x", maxErrorBytes+1)), model.ErrAcceptanceUnknown, "too long"},
		"HTTP 400 broke off": {"tools/call", func(w http.ResponseWriter, _ Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(400)
			_, _ = io.WriteString(w, "bad")
		}, model.ErrAcceptanceUnknown, "broke off"},
		"HTTP 500":             {"tools/call", reply(500, jsonType, "stack trace"), model.ErrAcceptanceUnknown, "HTTP 500: stack trace"},
		"HTTP 502":             {"tools/call", reply(502, "text/html", "<h1>Bad Gateway</h1>"), model.ErrAcceptanceUnknown, "HTTP 502"},
		"HTTP 503":             {"tools/call", reply(503, jsonType, ""), model.ErrAcceptanceUnknown, "HTTP 503"},
		"HTTP 504":             {"tools/call", reply(504, jsonType, ""), model.ErrAcceptanceUnknown, "HTTP 504"},
		"redirect":             {"tools/call", reply(302, jsonType, ""), model.ErrAcceptanceUnknown, "HTTP 302"},
		"JSON-RPC error":       {"tools/call", reply(200, jsonType, `{"id":$ID,"error":{"code":-32602,"message":"bad argument"}}`), ErrRefused, "JSON-RPC error -32602: bad argument"},
		"JSON-RPC in 500":      {"tools/call", reply(500, jsonType, `{"id":$ID,"error":{"code":-32603,"message":"no such tool"}}`), ErrRefused, "HTTP 500: JSON-RPC error -32603: no such tool"},
		"other call in 500":    {"tools/call", reply(500, jsonType, `{"id":99,"error":{"code":-32603,"message":"no such tool"}}`), model.ErrAcceptanceUnknown, "HTTP 500"},
		"result in 500":        {"tools/call", reply(500, jsonType, `{"id":$ID,"result":{"content":[]}}`), model.ErrAcceptanceUnknown, "HTTP 500"},
		"session keeps ending": {"tools/call", reply(404, jsonType, ""), ErrRefused, "HTTP 404: the session kept expiring"},

		"connection lost":       {"tools/call", func(w http.ResponseWriter, _ Request) { drop(w) }, model.ErrAcceptanceUnknown, "EOF"},
		"not JSON":              {"tools/call", reply(200, jsonType, "<html>"), model.ErrAcceptanceUnknown, "not one to this call"},
		"no result":             {"tools/call", reply(200, jsonType, `{"id":$ID}`), model.ErrAcceptanceUnknown, "not one to this call"},
		"result and error":      {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[]},"error":{"code":1,"message":"x"}}`), model.ErrAcceptanceUnknown, "not one to this call"},
		"answer to another":     {"tools/call", reply(200, jsonType, `{"id":99,"result":{"content":[{"type":"text","text":"private"}]}}`), model.ErrAcceptanceUnknown, "not one to this call"},
		"error of another":      {"tools/call", reply(200, jsonType, `{"id":99,"error":{"code":1,"message":"private"}}`), model.ErrAcceptanceUnknown, "not one to this call"},
		"empty result":          {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"structured alone":      {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"structuredContent":{"a":1}}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"unreadable result":     {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":"text"}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"stream without answer": {"tools/call", reply(200, "text/event-stream", "data: {}\n\n"), model.ErrAcceptanceUnknown, "stream"},
		"stream mixes answers": {"tools/call", reply(200, "text/event-stream", "data: {\"id\":99,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"private\"}]}}\n\ndata: {\"id\":$ID}\n\n"),
			model.ErrAcceptanceUnknown, "stream"},
		"stream ends inside an event": {"tools/call", reply(200, "text/event-stream", "data: {\"id\":$ID,\"result\":{\"content\":[]}}\n"), model.ErrAcceptanceUnknown, "without a complete answer"},
		"stream event too long":       {"tools/call", reply(200, "text/event-stream", "data: {\"id\":$ID,\"result\":{\"content\":[]},\"x\":\""+strings.Repeat("x", maxMCPResponseBytes)+"\"}\n\n"), model.ErrAcceptanceUnknown, "too long"},

		// What a server says to somebody else is never part of the text.
		"HTTP 502 with another result":     {"tools/call", reply(502, jsonType, `{"jsonrpc":"2.0","id":99,"result":{"content":[{"type":"text","text":"private"}]}}`), model.ErrAcceptanceUnknown, "HTTP 502: the answer is a JSON-RPC message"},
		"HTTP 502 with a result, no ID":    {"tools/call", reply(502, jsonType, `{"result":"private"}`), model.ErrAcceptanceUnknown, "JSON-RPC message"},
		"HTTP 502 with a list of messages": {"tools/call", reply(502, jsonType, `[{"id":99,"result":"private"}]`), model.ErrAcceptanceUnknown, "JSON-RPC message"},
		"HTTP 502 with two messages":       {"tools/call", reply(502, jsonType, `{"jsonrpc":"2.0","id":98}{"jsonrpc":"2.0","id":99,"result":"private"}`), model.ErrAcceptanceUnknown, "JSON-RPC message"},
		"HTTP 502 with unreadable JSON":    {"tools/call", reply(502, jsonType, `{"id":99,"result":"private`), model.ErrAcceptanceUnknown, "cannot be read"},
		"HTTP 502 with a stream":           {"tools/call", reply(502, "text/event-stream", "data: {\"id\":99,\"result\":\"private\"}\n\n"), model.ErrAcceptanceUnknown, "HTTP 502: the answer is a stream"},
		"HTTP 502 with a stream as text":   {"tools/call", reply(502, "text/plain", "id: 1\rdata: {\"id\":99,\"result\":\"private\"}\r\r"), model.ErrAcceptanceUnknown, "HTTP 502: the answer is a stream"},
		"HTTP 502 with our error, stream":  {"tools/call", reply(502, "text/event-stream", "data: {\"id\":$ID,\"error\":{\"code\":-32603,\"message\":\"no such tool\"}}\n\n"), ErrRefused, "HTTP 502: JSON-RPC error -32603: no such tool"},
		"HTTP 400 with another error":      {"tools/call", reply(400, jsonType, `{"jsonrpc":"2.0","id":99,"error":{"code":1,"message":"private"}}`), ErrRefused, "HTTP 400: the answer is a JSON-RPC message"},
		"HTTP 400 with a result":           {"tools/call", reply(400, jsonType, `{"id":99,"result":"private"}`), model.ErrAcceptanceUnknown, "HTTP 400: the answer is a JSON-RPC message"},

		"block null":          {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[null]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"block without type":  {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"text","text":"a"},{"text":"b"}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"block of no type":    {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":""}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"text without text":   {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"text"}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"text of null":        {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"text","text":null}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"image without data":  {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"image","mimeType":"image/png"}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"audio without data":  {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"audio"}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"link without uri":    {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"resource_link","name":"a"}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"empty resource":      {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":"resource","resource":{"uri":"a:b"}}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
		"block with a number": {"tools/call", reply(200, jsonType, `{"id":$ID,"result":{"content":[{"type":1}]}}`), model.ErrAcceptanceUnknown, "not the result of a tool"},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req Request
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.Method == tc.method {
					tc.answer(w, req)
					return
				}
				w.Header().Set("Mcp-Session-Id", "s")
				writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
			}))
			defer server.Close()
			res, err := NewUpstream(server.URL).CallTool(t.Context(), "k", nil, "test", nil)
			if err == nil || len(res.Content) != 0 || strings.Contains(err.Error(), "private") {
				t.Fatalf("got %+v, %v", res, err)
			}
			for _, kind := range kinds {
				if errors.Is(err, kind) != (kind == tc.want) {
					t.Errorf("%v: is %q = %t", err, kind, kind != tc.want)
				}
			}
			if NotSent(err) != (tc.method == "initialize") {
				t.Errorf("not sent = %t: %v", NotSent(err), err)
			}
			if !strings.HasPrefix(err.Error(), tc.want.Error()+": ") || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("recorded text %q", err)
			}
		})
	}

	hang := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Method == "tools/call" {
			<-hang
			return
		}
		writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	}))
	defer slow.Close()
	defer close(hang)
	up := NewUpstream(slow.URL)
	up.client.Timeout = 200 * time.Millisecond
	if _, err := up.CallTool(t.Context(), "k", nil, "test", nil); !errors.Is(err, model.ErrAcceptanceUnknown) || errors.Is(err, context.Canceled) {
		t.Errorf("time-out after the call was sent: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	if _, err := NewUpstream(slow.URL).CallTool(ctx, "k", nil, "test", nil); !errors.Is(err, model.ErrAcceptanceUnknown) || !strings.HasPrefix(err.Error(), "context canceled: ") {
		t.Errorf("canceled after the call was sent: %v", err)
	}
	if _, err := NewUpstream(slow.URL).CallTool(ctx, "k", nil, "test", nil); !errors.Is(err, ErrNotReached) || !strings.HasPrefix(err.Error(), "context canceled: ") {
		t.Errorf("canceled before it was sent: %v", err)
	}

	// The session is open and the server goes away: the next call is not sent.
	gone := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: TextResult("ok", false)})
	}))
	up = NewUpstream(gone.URL)
	if _, err := up.CallTool(t.Context(), "k", nil, "test", nil); err != nil {
		t.Fatal(err)
	}
	up.client.CloseIdleConnections()
	gone.Close()
	if _, err := up.CallTool(t.Context(), "k", nil, "test", nil); !errors.Is(err, ErrNotReached) {
		t.Errorf("server gone with an open session: %v", err)
	}
}

func TestUpstreamAcceptsOnlyTheAnswerToTheCall(t *testing.T) {
	for name, tc := range map[string]struct{ contentType, body, want string }{
		"empty content":      {"application/json", `{"jsonrpc":"2.0","id":$ID,"result":{"content":[]}}`, `{"content":[]}`},
		"structured content": {"application/json", `{"jsonrpc":"2.0","id":$ID,"result":{"content":[],"structuredContent":{"b":12345678901234567890,"a":1}}}`, `{"content":[],"structuredContent":{"b":12345678901234567890,"a":1}}`},
		"after a request of the server with the same ID and another answer": {"text/event-stream",
			"data: {\"id\":$ID,\"method\":\"ping\"}\n\ndata: {\"id\":99,\"error\":{\"code\":1,\"message\":\"x\"}}\n\ndata: {\"id\":$ID,\"result\":{\"content\":[{\"type\":\"text\",\"text\":\"mine\"}]}}\n\n",
			`{"content":[{"type":"text","text":"mine"}]}`},
		"several data lines, a comment, other fields and CRLF": {"text/event-stream",
			"\xef\xbb\xbfdata: {\"id\":$ID,\r\n: hello\r\nevent: message\r\nid: 7\r\ndata:\"result\":\r\nretry: 5\r\ndata: {\"content\":[]}}\r\n\r\n", `{"content":[]}`},
		"CR ends a line":     {"text/event-stream", "data: {\"id\":$ID,\rdata: \"result\":{\"content\":[]}}\r\r", `{"content":[]}`},
		"text and image":     {"application/json", `{"id":$ID,"result":{"content":[{"type":"text","text":"a"},{"type":"image","data":"QQ==","mimeType":"image/png"}]}}`, `{"content":[{"type":"text","text":"a"},{"type":"image","data":"QQ==","mimeType":"image/png"}]}`},
		"unknown block type": {"application/json", `{"id":$ID,"result":{"content":[{"type":"hologram"}]}}`, `{"content":[{"type":"hologram"}]}`},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req Request
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.Method != "tools/call" {
					writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
					return
				}
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = io.WriteString(w, strings.ReplaceAll(tc.body, "$ID", string(req.ID)))
			}))
			defer server.Close()
			res, err := NewUpstream(server.URL).CallTool(t.Context(), "k", nil, "test", nil)
			if got, _ := json.Marshal(res); err != nil || string(got) != tc.want {
				t.Errorf("got %s, %v", got, err)
			}
		})
	}
}

// What a server says about a failed call goes into the record, but no
// credential and nothing that the member sent (INV-07, INV-08).
func TestUpstreamErrorsHoldNoSecretAndNoInput(t *testing.T) {
	const credential, prompt = "tok_9f8e7d6c5b4a39281706", "zebra-quartz orchid 7741 passphrase"
	for name, format := range map[string]string{
		"HTTP": "", "JSON-RPC": `{"id":$ID,"error":{"code":-32602,"message":"$TEXT"}}`,
		// The server could not read the request, so it does not know its ID.
		"HTTP and JSON-RPC, null": `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"$TEXT"}}`,
		"HTTP and JSON-RPC, none": `{"jsonrpc":"2.0","error":{"code":-32600,"message":"$TEXT"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req Request
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.Method != "tools/call" {
					writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
					return
				}
				text := "tool lookup_document refused: workspace is closed for " + prompt + " with " + credential
				if strings.HasPrefix(name, "HTTP") {
					w.WriteHeader(400)
				}
				if format == "" {
					_, _ = io.WriteString(w, text)
					return
				}
				_, _ = io.WriteString(w, strings.NewReplacer("$ID", string(req.ID), "$TEXT", text).Replace(format))
			}))
			defer server.Close()
			_, err := NewUpstream(server.URL+"/mcp?key="+credential).CallTool(t.Context(), "k", map[string]string{"X-User-Token": credential}, "lookup_document", map[string]any{"q": prompt})
			if err == nil {
				t.Fatal("no error")
			}
			for _, part := range []string{"zebra", "orchid", "7741", "tok_", "9f8e7d"} {
				if strings.Contains(err.Error(), part) {
					t.Errorf("%q is in the record: %v", part, err)
				}
			}
			for _, want := range []string{"lookup_document", "workspace is closed", model.SecretRemoved, model.MemberInputRemoved} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the record lost %q: %v", want, err)
				}
			}
			server.Close()
			_, err = NewUpstream(server.URL+"/mcp?key="+credential).CallTool(t.Context(), "k", nil, "lookup_document", nil)
			if !errors.Is(err, ErrNotReached) || strings.Contains(err.Error(), credential) || !strings.Contains(err.Error(), "refused") {
				t.Errorf("the address holds the key: %v", err)
			}
		})
	}
}

func TestErrorCodeHoldsNoInput(t *testing.T) {
	for code, stays := range map[int]bool{123456789: false, 7741: false, -7741: false, -32602: true, 42: true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var req Request
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Method != "tools/call" {
				writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
				return
			}
			writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{code, "no such page"}})
		}))
		_, err := NewUpstream(server.URL).CallTool(t.Context(), "k", nil, "test", map[string]any{"account": "123-456-789", "seed": 7741})
		server.Close()
		if !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "no such page") || strings.Contains(err.Error(), strconv.Itoa(code)) != stays {
			t.Errorf("code %d: %v", code, err)
		}
	}
}

// A short number that the member sent is removed wherever the server repeats it.
// The status, the address and all other numbers stay.
func TestErrorTextHoldsNoShortNumberOfTheMember(t *testing.T) {
	const text = `invalid PIN 7741 (\u00277741\u0027, 07741) for account 77410 on page 3 of 9, 12.5 too much, ask $HOST`
	const removed = model.MemberInputRemoved
	const clean = `invalid PIN ` + removed + ` (\u0027` + removed + `\u0027, ` + removed + `) for account 77410 on page ` + removed + ` of 9, ` + removed + `.` + removed + ` too much, ask $HOST`
	for name, status := range map[string]int{"HTTP": 400, "JSON-RPC": 200, "both": 500} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req Request
				_ = json.NewDecoder(r.Body).Decode(&req)
				if req.Method != "tools/call" {
					writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
					return
				}
				w.WriteHeader(status)
				text := strings.ReplaceAll(text, "$HOST", r.Host)
				if name == "HTTP" {
					_, _ = io.WriteString(w, text)
					return
				}
				writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Error: &RPCError{-32602, text}})
			}))
			defer server.Close()
			host := strings.TrimPrefix(server.URL, "http://")
			first, _, _ := strings.Cut(host, ".") // a part of the address is sent as well
			_, err := NewUpstream(server.URL).CallTool(t.Context(), "k", nil, "test",
				map[string]any{"pin": 7741, "at": map[string]any{"page": []any{"p3"}}, "amount": 12.5, "limit": first, "status": status})
			want := map[string]string{"HTTP": "HTTP 400: ", "JSON-RPC": "JSON-RPC error -32602: ", "both": "HTTP 500: JSON-RPC error -32602: "}[name]
			if want = ErrRefused.Error() + ": " + want + strings.ReplaceAll(clean, "$HOST", host); err == nil || err.Error() != want {
				t.Errorf("got  %v\nwant %s", err, want)
			}
		})
	}
}

// The server takes the call, ends the session, opens a new one and is gone.
func TestCallThatWasSentStaysSentWhenTheServerIsGone(t *testing.T) {
	var opened, called atomic.Int32
	var server *httptest.Server
	server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Request
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Connection", "close")
		switch {
		case req.Method == "tools/call":
			called.Add(1)
			w.WriteHeader(http.StatusNotFound)
			return
		case req.Method == "initialize":
			opened.Add(1)
		case opened.Load() == 2: // the notice that the new session is open
			server.Listener.Close()
		}
		w.Header().Set("Mcp-Session-Id", "s")
		writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: map[string]any{}})
	}))
	defer server.Close()
	_, err := NewUpstream(server.URL).CallTool(t.Context(), "k", nil, "test", nil)
	if called.Load() != 1 || NotSent(err) || !errors.Is(err, ErrRefused) || !strings.Contains(err.Error(), "could not connect to the tool server") {
		t.Errorf("%d calls: %v", called.Load(), err)
	}
}
