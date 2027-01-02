package mcp

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestServerBoundsMethodAndToolNames(t *testing.T) {
	post := func(body string) (*countingTools, *httptest.ResponseRecorder, Response) {
		t.Helper()
		tools := &countingTools{}
		w := httptest.NewRecorder()
		(&Server{Provider: tools}).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body)))
		var resp Response
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("invalid JSON-RPC response: %v (body=%q)", err, w.Body.String())
		}
		return tools, w, resp
	}

	atLimit := strings.Repeat("a", MaxToolNameBytes)
	overLimit := strings.Repeat("a", MaxToolNameBytes+1)
	hugeName := strings.Repeat("x", 100_000)

	t.Run("tools/call at exact limit", func(t *testing.T) {
		tools, w, resp := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + atLimit + `","arguments":{}}}`)
		if w.Code != http.StatusOK || resp.Error != nil || tools.calls != 1 {
			t.Fatalf("HTTP %d, err=%+v, calls=%d", w.Code, resp.Error, tools.calls)
		}
	})

	for name, tc := range map[string]string{
		"tools/call 257 bytes":  `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + overLimit + `","arguments":{}}}`,
		"tools/call 100KB":      `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + hugeName + `","arguments":{}}}`,
		"tools/call empty name": `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"","arguments":{}}}`,
		"call_tool 257 bytes":   `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"` + overLimit + `","arguments":{}}}}`,
		"call_tool 100KB":       `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"` + hugeName + `","arguments":{}}}}`,
		"call_tool empty name":  `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"","arguments":{}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			tools, w, resp := post(tc)
			if tools.calls != 0 || resp.Error == nil || resp.Error.Code != -32602 {
				t.Fatalf("want -32602 with 0 calls, got HTTP %d calls=%d err=%+v body=%q", w.Code, tools.calls, resp.Error, w.Body.String())
			}
			if w.Body.Len() >= 256 || strings.Contains(w.Body.String(), overLimit) || strings.Contains(w.Body.String(), "xxxx") {
				t.Fatalf("response body unbounded or echoes tool name (%d bytes): %q", w.Body.Len(), w.Body.String())
			}
		})
	}

	for name, method := range map[string]string{
		"unknown method 129 bytes": strings.Repeat("m", 129),
		"unknown method 100KB":     strings.Repeat("m", 100_000),
	} {
		t.Run(name, func(t *testing.T) {
			tools, w, resp := post(`{"jsonrpc":"2.0","id":1,"method":"` + method + `"}`)
			if tools.calls != 0 || resp.Error == nil || resp.Error.Code != -32601 || resp.Error.Message != "method not found" {
				t.Fatalf("want -32601 method not found, got calls=%d err=%+v", tools.calls, resp.Error)
			}
			if w.Body.Len() >= 256 || strings.Contains(w.Body.String(), "mmmm") {
				t.Fatalf("response body unbounded or echoes method (%d bytes): %q", w.Body.Len(), w.Body.String())
			}
		})
	}

	t.Run("short unknown method preserves message", func(t *testing.T) {
		tools, _, resp := post(`{"jsonrpc":"2.0","id":1,"method":"foo/bar"}`)
		if tools.calls != 0 || resp.Error == nil || resp.Error.Code != -32601 || resp.Error.Message != "method not found: foo/bar" {
			t.Fatalf("got calls=%d err=%+v", tools.calls, resp.Error)
		}
	})

	t.Run("find_tools oversized query", func(t *testing.T) {
		hugeQuery := strings.Repeat("q", 1025)
		tools, w, resp := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"` + hugeQuery + `"}}}`)
		var res Result
		raw, _ := json.Marshal(resp.Result)
		if tools.calls != 0 || resp.Error != nil || json.Unmarshal(raw, &res) != nil || !res.IsError {
			t.Fatalf("want IsError result with 0 calls, got err=%+v result=%s", resp.Error, raw)
		}
		if w.Body.Len() >= 256 || strings.Contains(w.Body.String(), "qqqq") {
			t.Fatalf("find_tools response unbounded or echoes query (%d bytes): %q", w.Body.Len(), w.Body.String())
		}
	})

	t.Run("find_tools normal query still works", func(t *testing.T) {
		tools, _, resp := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"ok"}}}`)
		var res Result
		raw, _ := json.Marshal(resp.Result)
		if tools.calls != 0 || resp.Error != nil || json.Unmarshal(raw, &res) != nil || res.IsError {
			t.Fatalf("unexpected find_tools error: err=%+v result=%s", resp.Error, raw)
		}
	})

	t.Run("exact positive boundaries", func(t *testing.T) {
		tools, w, resp := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"` + atLimit + `","arguments":"{}"}}}`)
		if w.Code != http.StatusOK || resp.Error != nil || tools.calls != 1 {
			t.Fatalf("call_tool at 256 bytes failed: HTTP %d err=%+v calls=%d", w.Code, resp.Error, tools.calls)
		}
		method128 := strings.Repeat("m", maxMethodBytes)
		tools, _, resp = post(`{"jsonrpc":"2.0","id":1,"method":"` + method128 + `"}`)
		if tools.calls != 0 || resp.Error == nil || resp.Error.Code != -32601 || resp.Error.Message != "method not found: "+method128 {
			t.Fatalf("method at 128 bytes: calls=%d err=%+v", tools.calls, resp.Error)
		}
		query1024 := strings.Repeat("q", maxFindQueryBytes)
		tools, _, resp = post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"` + query1024 + `"}}}`)
		var res Result
		raw, _ := json.Marshal(resp.Result)
		if tools.calls != 0 || resp.Error != nil || json.Unmarshal(raw, &res) != nil || res.IsError {
			t.Fatalf("find_tools at 1024 bytes failed: err=%+v result=%s", resp.Error, raw)
		}
	})

	t.Run("params null rejected", func(t *testing.T) {
		tools, _, resp := post(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":null}`)
		if tools.calls != 0 || resp.Error == nil || resp.Error.Code != -32602 {
			t.Fatalf("params null: want -32602 with 0 calls, got calls=%d err=%+v", tools.calls, resp.Error)
		}
	})
}
