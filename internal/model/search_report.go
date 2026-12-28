package model

import (
	"bytes"
	"context"
	"encoding/json"
)

// A search receipt stays separate from token usage. An unpriced token
// dimension would prevent settlement of the already known token cost.
type searchReceipt struct {
	count       int64
	reported    bool
	zeroPending bool
	incomplete  bool
	seen        map[string]struct{}
}

// Searches returns the count after the synchronous provider call finishes.
// A positive count with false is a known subtotal with other unresolved calls.
// A reported zero is distinct from a missing receipt.
func (ex *Exchange) Searches() (int64, bool) {
	ex.mu.Lock()
	defer ex.mu.Unlock()
	return ex.searches.count, ex.searches.reported && !ex.searches.incomplete
}

func searchReport(ctx context.Context) *Exchange {
	if ctx == nil {
		return nil
	}
	return exchangeFrom(ctx)
}

// Claude Messages reports a cumulative count. Read it independently so a
// malformed tool receipt cannot invalidate the tokens in the same reply.
// https://platform.claude.com/docs/en/agents-and-tools/tool-use/web-search-tool (2026-12-27)
func (ex *Exchange) observeMessagesSearch(raw []byte) {
	if ex == nil || (!bytes.Contains(raw, []byte("server_tool_use")) && !bytes.Contains(raw, []byte("message_stop")) && !bytes.Contains(raw, []byte(`\u`))) {
		return
	}
	type receipt struct {
		Usage struct {
			ServerToolUse json.RawMessage `json:"server_tool_use"`
		} `json:"usage"`
	}
	var frame struct {
		receipt
		Type    string  `json:"type"`
		Message receipt `json:"message"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	r := &ex.searches
	for _, tool := range []json.RawMessage{frame.Usage.ServerToolUse, frame.Message.Usage.ServerToolUse} {
		if len(tool) == 0 {
			continue
		}
		if bytes.Equal(tool, []byte("null")) {
			r.zeroPending = true
			continue
		}
		r.zeroPending = false
		var usage struct {
			Searches *int64 `json:"web_search_requests"`
		}
		if json.Unmarshal(tool, &usage) == nil {
			if n := usage.Searches; n != nil && *n >= r.count && *n <= maxExactTokens {
				r.count, r.reported = *n, *n > 0
				r.zeroPending = *n == 0
			}
		}
	}
	if r.zeroPending && (frame.Type == "message" || frame.Type == "message_stop") {
		r.reported = true
	}
}

// OpenAI charges search actions, not each query, open_page or find_in_page.
// A completed output item may appear again in the terminal response.
// https://developers.openai.com/api/docs/guides/tools-web-search (2026-12-27)
func (ex *Exchange) observeResponsesSearch(raw []byte) {
	if ex == nil || (!bytes.Contains(raw, []byte("web_search_call")) && !bytes.Contains(raw, []byte(`"output"`)) && !bytes.Contains(raw, []byte(`\u`))) {
		return
	}
	var frame struct {
		Status   string            `json:"status"`
		Type     string            `json:"type"`
		Item     json.RawMessage   `json:"item"`
		Output   []json.RawMessage `json:"output"`
		Response struct {
			Status string            `json:"status"`
			Output []json.RawMessage `json:"output"`
		} `json:"response"`
	}
	if json.Unmarshal(raw, &frame) != nil {
		return
	}
	if frame.Type == "response.output_item.done" {
		ex.observeSearchItem(frame.Item)
	}
	for _, items := range [][]json.RawMessage{frame.Output, frame.Response.Output} {
		for _, item := range items {
			ex.observeSearchItem(item)
		}
	}
	// Only a complete output list proves that no search was made.
	output := frame.Output
	if frame.Type == "response.completed" && frame.Response.Status == "completed" {
		output = frame.Response.Output
	} else if frame.Status != "completed" {
		return
	}
	if output == nil {
		return
	}
	for _, raw := range output {
		var item struct{ Type string }
		if json.Unmarshal(raw, &item) != nil || item.Type == "" {
			return
		}
	}
	ex.mu.Lock()
	ex.searches.reported = true
	ex.mu.Unlock()
}

func (ex *Exchange) observeSearchItem(raw []byte) {
	var item struct {
		Type, ID, Status string
		Action           struct{ Type string }
	}
	if json.Unmarshal(raw, &item) != nil || item.Type != "web_search_call" || item.Action.Type == "open_page" || item.Action.Type == "find_in_page" {
		return
	}
	ex.mu.Lock()
	defer ex.mu.Unlock()
	r := &ex.searches
	if item.ID == "" || item.Status != "completed" || item.Action.Type != "search" {
		r.incomplete = true
		return
	}
	if r.seen == nil {
		r.seen = make(map[string]struct{})
	}
	r.seen[item.ID] = struct{}{}
	r.count, r.reported = int64(len(r.seen)), true
}
