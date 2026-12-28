package mcp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
)

type countingTools struct{ calls int }

func (*countingTools) ListTools(context.Context) ([]Tool, error) { return nil, nil }

func (c *countingTools) CallTool(context.Context, string, map[string]any) (Result, error) {
	c.calls++
	return TextResult("ok", false), nil
}

// A tool runs only when the whole request arrived, also at the size limit.
func TestIncompleteCallDoesNotRunTheTool(t *testing.T) {
	const call = `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"t","arguments":{}}}`
	atLimit := call + strings.Repeat(" ", maxRequestBytes-len(call))
	missing := iotest.ErrReader(io.ErrUnexpectedEOF)
	for name, tc := range map[string]struct {
		body   io.Reader
		status int
		calls  int
	}{
		"complete":              {strings.NewReader(call), http.StatusOK, 1},
		"complete at the limit": {strings.NewReader(atLimit), http.StatusOK, 1},
		"rest missing":          {io.MultiReader(strings.NewReader(call), missing), http.StatusRequestTimeout, 0},
		"rest missing at limit": {io.MultiReader(strings.NewReader(atLimit), missing), http.StatusRequestTimeout, 0},
		"larger than the limit": {strings.NewReader(atLimit + " "), http.StatusRequestEntityTooLarge, 0},
	} {
		t.Run(name, func(t *testing.T) {
			tools := &countingTools{}
			w := httptest.NewRecorder()
			(&Server{Provider: tools}).ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/mcp", tc.body))
			if w.Code != tc.status || tools.calls != tc.calls {
				t.Fatalf("%d after %d calls: %s", w.Code, tools.calls, w.Body)
			}
		})
	}
}
