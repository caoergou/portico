package model

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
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

func (ex *Exchange) markSearchIncomplete() {
	if ex == nil {
		return
	}
	ex.mu.Lock()
	ex.searches.incomplete = true
	ex.mu.Unlock()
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

func containsFoldASCII(b []byte, lowerNeedle string) bool {
	n := len(lowerNeedle)
	if n == 0 || len(b) < n {
		return false
	}
	for i := 0; i <= len(b)-n; i++ {
		matched := true
		for j := 0; j < n; j++ {
			c := b[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerNeedle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// walkJSONObject visits every member in wire order while flagging syntax errors,
// trailing bytes, and exact or ASCII case-folded duplicate keys.
func walkJSONObject(raw []byte, visit func(name string, value json.RawMessage)) bool {
	trimmed := bytes.TrimSpace(raw)
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		return false
	}
	clean := true
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || dec.Decode(&value) != nil {
			return false
		}
		folded := strings.ToLower(name)
		if seen[folded] {
			clean = false
		}
		seen[folded] = true
		visit(name, value)
	}
	tok, err = dec.Token()
	if err != nil || tok != json.Delim('}') || dec.InputOffset() != int64(len(trimmed)) {
		return false
	}
	return clean
}

// Gemini reports grounding queries under candidates[].groundingMetadata.webSearchQueries.
// Only hashed (candidate, index, query) keys are retained so query text never stays in memory
// beyond parsing (INV-08). A finishReason proves zero queries on an ungrounded response.
// Token-walking catches exact and case-folded duplicate keys that encoding/json would overwrite.
// https://ai.google.dev/gemini-api/docs/pricing (2026-12-30)
func (ex *Exchange) observeGeminiSearch(raw []byte) {
	if ex == nil || (!containsFoldASCII(raw, "candidates") && !containsFoldASCII(raw, "groundingmetadata") &&
		!containsFoldASCII(raw, "grounding_metadata") && !containsFoldASCII(raw, "finishreason") &&
		!containsFoldASCII(raw, "finish_reason") && !bytes.Contains(raw, []byte(`\u`))) {
		return
	}
	present := func(val json.RawMessage) (json.RawMessage, bool) {
		trimmed := bytes.TrimSpace(val)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			return nil, false
		}
		return trimmed, true
	}

	ex.mu.Lock()
	defer ex.mu.Unlock()
	r := &ex.searches
	sawFinish := false
	var candidateArrays []json.RawMessage
	topClean := walkJSONObject(raw, func(name string, value json.RawMessage) {
		if strings.EqualFold(name, "candidates") {
			if name != "candidates" {
				r.incomplete = true
				return
			}
			if arr, ok := present(value); ok {
				candidateArrays = append(candidateArrays, arr)
			}
		}
	})
	if !topClean {
		r.incomplete = true
	}
	for _, rawCands := range candidateArrays {
		var cands []json.RawMessage
		if json.Unmarshal(rawCands, &cands) != nil {
			r.incomplete = true
			continue
		}
		for ci, rawCand := range cands {
			candIdx := ci
			var hasExplicitIndex bool
			var badIndex bool
			var hasFinishCamel, hasFinishSnake bool
			var hasGMCamel, hasGMSnake bool
			var gmCamel, gmSnake []json.RawMessage
			candClean := walkJSONObject(rawCand, func(name string, value json.RawMessage) {
				switch {
				case strings.EqualFold(name, "index"):
					if name != "index" {
						r.incomplete = true
						badIndex = true
						return
					}
					var idx *int
					if json.Unmarshal(value, &idx) != nil {
						r.incomplete = true
						badIndex = true
						return
					}
					if idx != nil && !hasExplicitIndex {
						candIdx = *idx
						hasExplicitIndex = true
					}
				case strings.EqualFold(name, "finishReason"), strings.EqualFold(name, "finish_reason"):
					if name != "finishReason" && name != "finish_reason" {
						r.incomplete = true
						return
					}
					if name == "finishReason" {
						hasFinishCamel = true
					} else {
						hasFinishSnake = true
					}
					if v, ok := present(value); ok {
						var reason string
						if json.Unmarshal(v, &reason) != nil {
							r.incomplete = true
							return
						}
						if strings.TrimSpace(reason) != "" {
							sawFinish = true
						}
					}
				case strings.EqualFold(name, "groundingMetadata"):
					if name != "groundingMetadata" {
						r.incomplete = true
						return
					}
					hasGMCamel = true
					if v, ok := present(value); ok {
						gmCamel = append(gmCamel, v)
					}
				case strings.EqualFold(name, "grounding_metadata"):
					if name != "grounding_metadata" {
						r.incomplete = true
						return
					}
					hasGMSnake = true
					if v, ok := present(value); ok {
						gmSnake = append(gmSnake, v)
					}
				}
			})
			if !candClean {
				r.incomplete = true
			}
			if hasFinishCamel && hasFinishSnake {
				r.incomplete = true
			}
			if badIndex {
				continue
			}
			if hasGMCamel && hasGMSnake {
				r.incomplete = true
				if len(gmCamel) > 0 && len(gmSnake) > 0 {
					continue
				}
			}
			rawGMs := gmCamel
			if len(rawGMs) == 0 {
				rawGMs = gmSnake
			}
			for _, rawGM := range rawGMs {
				var hasQCamel, hasQSnake bool
				var qCamel, qSnake []json.RawMessage
				gmClean := walkJSONObject(rawGM, func(name string, value json.RawMessage) {
					switch {
					case strings.EqualFold(name, "webSearchQueries"):
						if name != "webSearchQueries" {
							r.incomplete = true
							return
						}
						hasQCamel = true
						if v, ok := present(value); ok {
							qCamel = append(qCamel, v)
						}
					case strings.EqualFold(name, "web_search_queries"):
						if name != "web_search_queries" {
							r.incomplete = true
							return
						}
						hasQSnake = true
						if v, ok := present(value); ok {
							qSnake = append(qSnake, v)
						}
					}
				})
				if !gmClean {
					r.incomplete = true
				}
				if hasQCamel && hasQSnake {
					r.incomplete = true
					if len(qCamel) > 0 && len(qSnake) > 0 {
						continue
					}
				}
				rawQs := qCamel
				if len(rawQs) == 0 {
					rawQs = qSnake
				}
				for _, trimmedQ := range rawQs {
					var items []json.RawMessage
					if json.Unmarshal(trimmedQ, &items) != nil {
						r.incomplete = true
						continue
					}
					for qi, rawQ := range items {
						var q string
						if json.Unmarshal(rawQ, &q) != nil || strings.TrimSpace(q) == "" {
							r.incomplete = true
							continue
						}
						if r.seen == nil {
							r.seen = make(map[string]struct{})
						}
						sum := sha256.Sum256([]byte(q))
						key := fmt.Sprintf("g:%d:%d:%x", candIdx, qi, sum[:8])
						r.seen[key] = struct{}{}
						if n := int64(len(r.seen)); n > r.count {
							r.count = n
						}
						r.reported = true
					}
				}
			}
		}
	}
	if sawFinish && !r.incomplete {
		r.reported = true
	}
}
