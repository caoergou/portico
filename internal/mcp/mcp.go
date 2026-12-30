// Package mcp serves Tollarch's aggregated MCP endpoint (Streamable HTTP,
// JSON responses) and talks to upstream MCP servers.
package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strings"
)

// ProtocolVersion is the version Tollarch answers with.
const ProtocolVersion = "2025-11-25"

// Request is a JSON-RPC request or notification.
type Request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// Response is a JSON-RPC response.
type Response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// UnmarshalJSON leaves the result as it was sent. Read as numbers of Go, a long ID
// in it would change. Only bytes that are no UTF-8, and so no JSON, are replaced.
func (r *Response) UnmarshalJSON(raw []byte) error {
	var in struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  json.RawMessage `json:"result"`
		Error   *RPCError       `json:"error"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return err
	}
	*r = Response{JSONRPC: in.JSONRPC, ID: in.ID, Error: in.Error}
	if in.Result != nil && string(in.Result) != "null" {
		r.Result = json.RawMessage(bytes.ToValidUTF8(in.Result, []byte("\uFFFD")))
	}
	return nil
}

// RPCError is a JSON-RPC error.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Tool is an MCP tool definition.
type Tool struct {
	Name        string         `json:"name"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// Content is one result block.
type Content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`

	received string // the block as a server sent it, with the fields that are not above
}

// UnmarshalJSON keeps the whole block. A field above that is no string there
// belongs to a type that this gateway does not know, and stays empty here.
func (c *Content) UnmarshalJSON(raw []byte) error {
	var block map[string]any // not a struct, which would take "Text" for "text"
	if err := json.Unmarshal(raw, &block); err != nil {
		return err
	}
	*c = Content{received: string(raw)}
	c.Type, _ = block["type"].(string)
	c.Text, _ = block["text"].(string)
	c.Data, _ = block["data"].(string)
	c.MimeType, _ = block["mimeType"].(string)
	return nil
}

// MarshalJSON gives a received block back as it came. Only its text can have
// changed, by a request ID that the gateway added.
func (c Content) MarshalJSON() ([]byte, error) {
	type plain Content
	if c.received == "" {
		return json.Marshal(plain(c))
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(c.received), &fields); err != nil {
		return nil, err
	}
	var sent string
	if json.Unmarshal(fields["text"], &sent) != nil || sent == c.Text {
		return []byte(c.received), nil
	}
	text, err := json.Marshal(c.Text)
	if err != nil {
		return nil, err
	}
	fields["text"] = text
	return json.Marshal(fields)
}

// Result is a tools/call result.
type Result struct {
	Content           []Content `json:"content"`
	StructuredContent any       `json:"structuredContent,omitempty"`
	IsError           bool      `json:"isError,omitempty"`
}

// TextResult is a convenience constructor.
func TextResult(text string, isErr bool) Result {
	return Result{Content: []Content{{Type: "text", Text: text}}, IsError: isErr}
}

// Provider supplies tools for the caller in ctx.
type Provider interface {
	ListTools(ctx context.Context) ([]Tool, error)
	CallTool(ctx context.Context, name string, args map[string]any) (Result, error)
}

// Server is an MCP endpoint over a Provider.
type Server struct {
	Name         string
	Version      string
	Instructions func(ctx context.Context, tools []Tool) string
	OnDemandOver int // past this many tools, offer find_tools/call_tool instead
	Provider     Provider
	// WriteToolError can handle provider errors that need an HTTP response.
	// Returning false keeps the standard MCP tool error result.
	WriteToolError func(http.ResponseWriter, error) bool
}

const (
	maxRequestBytes = 4 << 20
	// MaxToolNameBytes bounds caller-supplied tool names on /mcp and in gateway dispatch.
	MaxToolNameBytes  = 256
	maxMethodBytes    = 128
	maxFindQueryBytes = 1024
)

func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ServeHTTP handles POST JSON-RPC. GET (server-initiated streams) is not offered.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "use POST", http.StatusMethodNotAllowed)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		http.Error(w, "the request is larger than 4 MiB", http.StatusRequestEntityTooLarge)
		return
	case err != nil: // the part that arrived can be a complete call
		http.Error(w, "the request body did not arrive completely", http.StatusRequestTimeout)
		return
	}
	var req Request
	if err := json.Unmarshal(raw, &req); err != nil {
		writeJSON(w, Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &RPCError{-32700, "parse error"}})
		return
	}
	if len(req.ID) == 0 { // notification
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if req.Method == "initialize" {
		w.Header().Set("Mcp-Session-Id", newSessionID())
	}
	result, rpcErr := s.handle(r.Context(), req)
	if err, ok := result.(error); ok {
		if s.WriteToolError != nil && s.WriteToolError(w, err) {
			return
		}
		result = TextResult(err.Error(), true)
	}
	writeJSON(w, Response{JSONRPC: "2.0", ID: req.ID, Result: result, Error: rpcErr})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) handle(ctx context.Context, req Request) (any, *RPCError) {
	switch req.Method {
	case "initialize":
		tools, _ := s.Provider.ListTools(ctx)
		instr := ""
		if s.Instructions != nil {
			instr = s.Instructions(ctx, tools)
		}
		return map[string]any{
			"protocolVersion": ProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]any{"name": s.Name, "version": s.Version},
			"instructions":    instr,
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		tools, err := s.Provider.ListTools(ctx)
		if err != nil {
			return nil, &RPCError{-32603, err.Error()}
		}
		if s.OnDemandOver > 0 && len(tools) > s.OnDemandOver {
			tools = onDemandTools()
		}
		return map[string]any{"tools": tools}, nil
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return nil, &RPCError{-32602, "invalid params"}
		}
		if p.Name == "" || len(p.Name) > MaxToolNameBytes {
			return nil, &RPCError{-32602, "invalid tool name"}
		}
		switch p.Name {
		case "find_tools":
			return s.findTools(ctx, p.Arguments), nil
		case "call_tool":
			name, _ := p.Arguments["name"].(string)
			if name == "" || len(name) > MaxToolNameBytes {
				return nil, &RPCError{-32602, "invalid tool name"}
			}
			args, _ := p.Arguments["arguments"].(map[string]any)
			if s, ok := p.Arguments["arguments"].(string); ok {
				_ = json.Unmarshal([]byte(s), &args)
			}
			p.Name, p.Arguments = name, args
		}
		res, err := s.Provider.CallTool(ctx, p.Name, p.Arguments)
		if err != nil {
			return err, nil
		}
		return res, nil
	default:
		if len(req.Method) > maxMethodBytes {
			return nil, &RPCError{-32601, "method not found"}
		}
		return nil, &RPCError{-32601, "method not found: " + req.Method}
	}
}

func onDemandTools() []Tool {
	return []Tool{
		{Name: "find_tools", Description: "Search the tools you are allowed to use. Returns matching tool names, descriptions and input schemas.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}}},
		{Name: "call_tool", Description: "Call a tool found with find_tools by its exact name.",
			InputSchema: map[string]any{"type": "object", "required": []string{"name"}, "properties": map[string]any{
				"name": map[string]any{"type": "string"}, "arguments": map[string]any{"type": "object"}}}},
	}
}

func (s *Server) findTools(ctx context.Context, args map[string]any) Result {
	q, _ := args["query"].(string)
	if len(q) > maxFindQueryBytes {
		return TextResult("search query is too long", true)
	}
	tools, err := s.Provider.ListTools(ctx)
	if err != nil {
		return TextResult(err.Error(), true)
	}
	words := strings.Fields(strings.ToLower(q))
	type hit struct {
		t     Tool
		score int
	}
	var hits []hit
	for _, t := range tools {
		hay := strings.ToLower(t.Name + " " + t.Description)
		score := 0
		for _, w := range words {
			if strings.Contains(strings.ToLower(t.Name), w) {
				score += 3
			} else if strings.Contains(hay, w) {
				score++
			}
		}
		if len(words) == 0 || score > 0 {
			hits = append(hits, hit{t, score})
		}
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].score > hits[j].score })
	if len(hits) > 10 {
		hits = hits[:10]
	}
	out := make([]Tool, len(hits))
	for i, h := range hits {
		out[i] = h.t
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	if len(out) == 0 {
		return TextResult("No tool matched. Call find_tools with an empty query to list every tool you may use.", false)
	}
	return Result{Content: []Content{{Type: "text", Text: string(b)}}, StructuredContent: map[string]any{"tools": out}}
}
