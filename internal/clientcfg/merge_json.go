package clientcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

// ErrInvalidJSON indicates that the existing JSON document is malformed or not a JSON object.
var ErrInvalidJSON = errors.New("invalid JSON configuration")

// MergeJSON recursively merges managed keys into an existing JSON object document.
// Empty or whitespace-only input initializes from "{}". Unrelated top-level fields,
// nested objects, and arrays are preserved unchanged. Output is deterministically
// formatted with 2-space indentation and a trailing newline.
func MergeJSON(existing []byte, managed map[string]any) ([]byte, error) {
	return mergeJSON(existing, managed, nil)
}

func mergeJSON(existing []byte, managed map[string]any, prune func(map[string]any)) ([]byte, error) {
	doc := map[string]any{}
	trimmed := bytes.TrimSpace(existing)
	if len(trimmed) > 0 {
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		var raw any
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("%w: failed to parse JSON object", ErrInvalidJSON)
		}
		var trailing any
		if err := dec.Decode(&trailing); err != io.EOF {
			return nil, fmt.Errorf("%w: unexpected trailing tokens", ErrInvalidJSON)
		}
		obj, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%w: root value must be a JSON object", ErrInvalidJSON)
		}
		doc = obj
	}

	if prune != nil {
		prune(doc)
	}
	mergeJSONObject(doc, managed)

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		return nil, fmt.Errorf("%w: failed to encode merged JSON", ErrInvalidJSON)
	}
	return buf.Bytes(), nil
}

func mergeJSONObject(dst, src map[string]any) {
	for k, v := range src {
		if srcMap, ok := asStringAnyMap(v); ok {
			if dstMap, exists := dst[k].(map[string]any); exists {
				mergeJSONObject(dstMap, srcMap)
				continue
			}
			next := make(map[string]any, len(srcMap))
			mergeJSONObject(next, srcMap)
			dst[k] = next
			continue
		}
		dst[k] = cloneJSONValue(v)
	}
}

func asStringAnyMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[string]string:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out, true
	default:
		return nil, false
	}
}

func cloneJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = cloneJSONValue(val)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = val
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = cloneJSONValue(item)
		}
		return out
	case []string:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = item
		}
		return out
	default:
		return v
	}
}
