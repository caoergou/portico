package quota

import (
	"encoding/json"
	"errors"
	"testing"
)

// A provider bills a clip by its length. One hour of a still picture is a small
// file, so its size in bytes gives no upper bound. The window of the model does.
func TestVideoIsBoundByTheWindow(t *testing.T) {
	const clip = "AAAAGGZ0eXBtcDQy"
	chat := func(part map[string]any) map[string]any {
		return map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "text", "text": "Describe the clip."}, part,
		}}}}
	}
	gemini := func(part map[string]any) map[string]any {
		return map[string]any{"contents": []any{map[string]any{"parts": []any{part}}}}
	}
	for name, tc := range map[string]struct {
		protocol string
		body     map[string]any
	}{
		"chat clip":       {"openai-chat", chat(map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + clip}})},
		"chat link":       {"openai-chat", chat(map[string]any{"type": "video_url", "video_url": map[string]any{"url": "https://example.com/v.mp4"}})},
		"gemini clip":     {"gemini", gemini(map[string]any{"inlineData": map[string]any{"mimeType": "video/mp4", "data": clip}})},
		"gemini clip, _":  {"gemini", gemini(map[string]any{"inline_data": map[string]any{"mime_type": "video/webm", "data": clip}})},
		"gemini file URI": {"gemini", gemini(map[string]any{"fileData": map[string]any{"mimeType": "video/mp4", "fileUri": "https://example.com/v.mp4"}})},
	} {
		if n, err := InputForProtocol(tc.body, tc.protocol); !errors.Is(err, ErrNoBound) {
			t.Errorf("%s: bound %d, error %v, want ErrNoBound", name, n, err)
		}
		if n, err := InputWithin(tc.body, tc.protocol, 1_000_000); n != 1_000_000 || err != nil {
			t.Errorf("%s: bound %d, error %v, want the window", name, n, err)
		}
	}
	// The window says nothing about what the provider holds or does by itself.
	for name, body := range map[string]map[string]any{
		"sound":          gemini(map[string]any{"inlineData": map[string]any{"mimeType": "audio/mp3", "data": clip}}),
		"cached content": {"contents": []any{}, "cachedContent": "cachedContents/1"},
		"hosted tool":    {"contents": []any{}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}},
	} {
		if n, err := InputWithin(body, "gemini", 1_000_000); !errors.Is(err, ErrNoBound) {
			t.Errorf("%s: bound %d, error %v, want ErrNoBound", name, n, err)
		}
	}
}

// What tools take and return is data of the caller. Its size is counted, and
// what it looks like does not matter.
func TestToolDataIsNoMedium(t *testing.T) {
	data := []any{
		map[string]any{"fileData": map[string]any{"fileUri": "https://www.youtube.com/watch?v=1"}},
		map[string]any{"clip": map[string]any{"inlineData": map[string]any{"mimeType": "video/mp4", "data": "v.mp4"}}},
		map[string]any{"rows": []any{map[string]any{"type": "video"}, map[string]any{"type": "file"}, map[string]any{"type": "document"}}},
		map[string]any{"executableCode": map[string]any{"code": "1"}},
	}
	gemini := func(part map[string]any) map[string]any {
		return map[string]any{"contents": []any{map[string]any{"parts": []any{part}}}}
	}
	for _, value := range data {
		for name, tc := range map[string]struct {
			protocol string
			body     map[string]any
		}{
			"result":           {"gemini", gemini(map[string]any{"functionResponse": map[string]any{"name": "f", "response": value}})},
			"result, _":        {"gemini", gemini(map[string]any{"function_response": map[string]any{"name": "f", "response": value}})},
			"arguments":        {"gemini", gemini(map[string]any{"functionCall": map[string]any{"name": "f", "args": value}})},
			"arguments, _":     {"gemini", gemini(map[string]any{"function_call": map[string]any{"name": "f", "args": value}})},
			"Messages, a call": {"anthropic", map[string]any{"messages": []any{map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "1", "name": "f", "input": value}}}}}},
		} {
			n, err := InputForProtocol(tc.body, tc.protocol)
			if raw, _ := json.Marshal(tc.body); err != nil || n != int64(len(raw)) {
				t.Errorf("%s of a tool, %v: bound %d, error %v, want its size of %d", name, value, n, err, len(raw))
			}
		}
	}
	// A schema can name a parameter like a field for media.
	for name, body := range map[string]map[string]any{
		"openai-chat": {"tools": []any{map[string]any{"type": "function", "function": map[string]any{"name": "f", "parameters": map[string]any{"type": "object", "properties": map[string]any{"file_data": map[string]any{"type": "string"}}}}}}},
		"anthropic":   {"tools": []any{map[string]any{"name": "f", "input_schema": map[string]any{"type": "object", "properties": map[string]any{"type": map[string]any{"type": "string"}, "inline_data": map[string]any{"type": "string"}}}}}},
	} {
		raw, _ := json.Marshal(body)
		if n, err := InputForProtocol(body, name); err != nil || n < int64(len(raw)) || body["tools"] == nil {
			t.Errorf("%s, a schema: bound %d, error %v, body %v", name, n, err, body)
		}
	}
	// The media beside the result are none of its data.
	for mime, clip := range map[string]bool{"video/mp4": true, "audio/mp3": false} {
		body := gemini(map[string]any{"functionResponse": map[string]any{"name": "f", "response": map[string]any{}, "parts": []any{
			map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": "AAAA"}}}}})
		if _, err := InputForProtocol(body, "gemini"); !errors.Is(err, ErrNoBound) {
			t.Errorf("%s in the parts of a result: %v, want ErrNoBound", mime, err)
		}
		if _, err := InputWithin(body, "gemini", 1000); (err == nil) != clip {
			t.Errorf("%s in the parts of a result, with a window: %v", mime, err)
		}
	}
}
