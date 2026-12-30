package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/mcp"
)

type demoUpstreamServer struct {
	BaseURL string
	ln      net.Listener
	srv     *http.Server
}

func (u *demoUpstreamServer) Close() error {
	if u == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = u.srv.Shutdown(ctx)
	return u.ln.Close()
}

func startDemoUpstream() (*demoUpstreamServer, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mcpMock := &mcp.MockUpstream{}
	mux.Handle("/mcp", mcpMock.Handler("X-Demo-User-Token"))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/", handleDemoModelUpstream)

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() {
		_ = srv.Serve(ln)
	}()
	return &demoUpstreamServer{
		BaseURL: "http://" + ln.Addr().String(),
		ln:      ln,
		srv:     srv,
	}, nil
}

func handleDemoModelUpstream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		http.Error(w, `{"error":{"message":"invalid body"}}`, http.StatusBadRequest)
		return
	}
	_ = r.Body.Close()

	var payload map[string]any
	_ = json.Unmarshal(rawBody, &payload)

	path := r.URL.Path
	tier := "primary"
	switch {
	case strings.HasPrefix(path, "/primary/"):
		tier = "primary"
		path = strings.TrimPrefix(path, "/primary")
	case strings.HasPrefix(path, "/backup/"):
		tier = "backup"
		path = strings.TrimPrefix(path, "/backup")
	}

	failoverTriggered := r.Header.Get("X-Tollarch-Demo-Failover") == "429" ||
		bytes.Contains(rawBody, []byte("[TRIGGER_429]")) ||
		bytes.Contains(rawBody, []byte("TRIGGER_429"))

	if tier == "primary" && failoverTriggered {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"type":"error","error":{"type":"rate_limit_error","message":"Simulated answer of the demo: too many requests."}}`)
		return
	}

	modelName, _ := payload["model"].(string)
	if modelName == "" {
		modelName = "demo-model"
	}
	stream, _ := payload["stream"].(bool)

	reply := fmt.Sprintf("This is a simulated answer of the Tollarch demo. No real model was called. (%s)", modelName)
	if tier == "backup" && failoverTriggered {
		reply = "The first provider answered 429, so Tollarch sent the request to the second one. " + reply
	}

	switch {
	case path == "/v1/chat/completions" || path == "/chat/completions":
		serveDemoOpenAIChat(w, modelName, reply, stream)
	case path == "/v1/messages" || path == "/messages":
		serveDemoAnthropicMessages(w, modelName, reply, stream)
	case path == "/v1/responses" || path == "/responses":
		serveDemoOpenAIResponses(w, modelName, reply, stream)
	case strings.HasPrefix(path, "/v1beta/models/"):
		isStream := stream || strings.Contains(path, ":streamGenerateContent")
		serveDemoGemini(w, reply, isStream)
	default:
		http.NotFound(w, r)
	}
}

func serveDemoOpenAIChat(w http.ResponseWriter, modelName, reply string, stream bool) {
	now := time.Now().Unix()
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":      "chatcmpl-tollarch-demo",
			"object":  "chat.completion",
			"created": now,
			"model":   modelName,
			"choices": []map[string]any{
				{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": reply},
					"finish_reason": "stop",
				},
			},
			"usage": map[string]any{
				"prompt_tokens":     120,
				"completion_tokens": 28,
				"total_tokens":      148,
				"prompt_tokens_details": map[string]any{
					"cached_tokens": 64,
				},
			},
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	chunks := splitDemoTokens(reply)
	for i, tok := range chunks {
		delta := map[string]any{"content": tok}
		if i == 0 {
			delta["role"] = "assistant"
		}
		var finish any
		if i == len(chunks)-1 {
			finish = "stop"
		}
		frame, _ := json.Marshal(map[string]any{
			"id":      "chatcmpl-tollarch-demo",
			"object":  "chat.completion.chunk",
			"created": now,
			"model":   modelName,
			"choices": []map[string]any{
				{"index": 0, "delta": delta, "finish_reason": finish},
			},
		})
		_, _ = fmt.Fprintf(w, "data: %s\n\n", frame)
		if flusher != nil {
			flusher.Flush()
		}
	}
	usageFrame, _ := json.Marshal(map[string]any{
		"id":      "chatcmpl-tollarch-demo",
		"object":  "chat.completion.chunk",
		"created": now,
		"model":   modelName,
		"choices": []any{},
		"usage": map[string]any{
			"prompt_tokens":     120,
			"completion_tokens": 28,
			"total_tokens":      148,
			"prompt_tokens_details": map[string]any{
				"cached_tokens": 64,
			},
		},
	})
	_, _ = fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", usageFrame)
	if flusher != nil {
		flusher.Flush()
	}
}

func serveDemoAnthropicMessages(w http.ResponseWriter, modelName, reply string, stream bool) {
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_tollarch_demo",
			"type":        "message",
			"role":        "assistant",
			"model":       modelName,
			"content":     []map[string]any{{"type": "text", "text": reply}},
			"stop_reason": "end_turn",
			"usage": map[string]any{
				"input_tokens":                56,
				"output_tokens":               28,
				"cache_read_input_tokens":     64,
				"cache_creation_input_tokens": 0,
			},
		})
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	writeSSE := func(event string, data any) {
		b, _ := json.Marshal(data)
		_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	writeSSE("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": "msg_tollarch_demo", "type": "message", "role": "assistant", "model": modelName,
			"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
			"usage": map[string]any{
				"input_tokens": 56, "output_tokens": 1,
				"cache_read_input_tokens": 64, "cache_creation_input_tokens": 0,
			},
		},
	})
	writeSSE("content_block_start", map[string]any{
		"type": "content_block_start", "index": 0,
		"content_block": map[string]any{"type": "text", "text": ""},
	})
	for _, tok := range splitDemoTokens(reply) {
		writeSSE("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": tok},
		})
	}
	writeSSE("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	writeSSE("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
		"usage": map[string]any{"output_tokens": 28},
	})
	writeSSE("message_stop", map[string]any{"type": "message_stop"})
}

func serveDemoOpenAIResponses(w http.ResponseWriter, modelName, reply string, stream bool) {
	completedObj := map[string]any{
		"id":     "resp_tollarch_demo",
		"object": "response",
		"status": "completed",
		"model":  modelName,
		"output": []map[string]any{
			{
				"id":     "msg_demo_out_1",
				"type":   "message",
				"role":   "assistant",
				"status": "completed",
				"content": []map[string]any{
					{"type": "output_text", "text": reply, "annotations": []any{}},
				},
			},
		},
		"usage": map[string]any{
			"input_tokens": 120,
			"input_tokens_details": map[string]any{
				"cached_tokens": 64,
			},
			"output_tokens": 28,
			"total_tokens":  148,
		},
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(completedObj)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)

	createdBytes, _ := json.Marshal(map[string]any{
		"type": "response.created",
		"response": map[string]any{
			"id": "resp_tollarch_demo", "object": "response", "status": "in_progress", "model": modelName,
		},
	})
	_, _ = fmt.Fprintf(w, "event: response.created\ndata: %s\n\n", createdBytes)
	for _, tok := range splitDemoTokens(reply) {
		deltaBytes, _ := json.Marshal(map[string]any{
			"type": "response.output_text.delta", "delta": tok, "output_index": 0, "content_index": 0,
		})
		_, _ = fmt.Fprintf(w, "event: response.output_text.delta\ndata: %s\n\n", deltaBytes)
	}
	doneBytes, _ := json.Marshal(map[string]any{
		"type":     "response.completed",
		"response": completedObj,
	})
	_, _ = fmt.Fprintf(w, "event: response.completed\ndata: %s\n\n", doneBytes)
	if flusher != nil {
		flusher.Flush()
	}
}

func serveDemoGemini(w http.ResponseWriter, reply string, stream bool) {
	obj := map[string]any{
		"candidates": []map[string]any{
			{
				"content": map[string]any{
					"role":  "model",
					"parts": []map[string]any{{"text": reply}},
				},
				"finishReason": "STOP",
			},
		},
		"usageMetadata": map[string]any{
			"promptTokenCount":        120,
			"candidatesTokenCount":    28,
			"cachedContentTokenCount": 64,
		},
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(obj)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	b, _ := json.Marshal(obj)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func splitDemoTokens(s string) []string {
	words := strings.SplitAfter(s, " ")
	if len(words) <= 3 {
		return words
	}
	mid := len(words) / 2
	return []string{
		strings.Join(words[:mid/2+1], ""),
		strings.Join(words[mid/2+1:mid+1], ""),
		strings.Join(words[mid+1:], ""),
	}
}
