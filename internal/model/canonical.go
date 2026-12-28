package model

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// CanonicalMarshal serializes v into deterministic, compact JSON suitable for
// prompt-cache prefix stability and content hashing.
//
// Properties guaranteed by CanonicalMarshal:
//   - All JSON object keys are recursively sorted in lexicographical UTF-8 byte order.
//   - All JSON array element orders (e.g. tools[], messages[]) are strictly preserved.
//   - Numeric literals are preserved via json.Decoder.UseNumber (no float64 precision loss).
//   - HTML escaping is disabled (SetEscapeHTML(false)) so '<', '>', '&' remain literal.
//   - Output is compact JSON with no trailing newline.
//   - Concurrency-safe with zero global mutable state.
func CanonicalMarshal(v any) ([]byte, error) {
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("canonical marshal: %w", err)
	}
	if sortedByEncoder(v) {
		// Reading it back would only make two more copies of every picture and clip.
		return bytes.TrimSuffix(raw.Bytes(), []byte("\n")), nil
	}
	return CanonicalizeJSON(raw.Bytes())
}

// sortedByEncoder reports whether v holds only maps, lists and plain values. The
// encoder sorts the keys of maps, but writes the fields of a struct in their
// own order.
func sortedByEncoder(v any) bool {
	switch v := v.(type) {
	case nil, bool, string, float64, int, int64, json.Number:
		return true
	case map[string]any:
		for _, item := range v {
			if !sortedByEncoder(item) {
				return false
			}
		}
		return true
	case []any:
		return !slices.ContainsFunc(v, func(item any) bool { return !sortedByEncoder(item) })
	case []map[string]any:
		return !slices.ContainsFunc(v, func(item map[string]any) bool { return !sortedByEncoder(item) })
	}
	return false
}

// CanonicalizeJSON parses raw JSON and re-emits it in deterministic, compact
// canonical form. It rejects malformed JSON, empty inputs, and any trailing
// non-whitespace tokens.
// Duplicate object keys follow Go encoding/json last-key-wins semantics.
// Numeric literals are preserved verbatim via json.UseNumber (no RFC 8785 JCS float normalization).
func CanonicalizeJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	var val any
	if err := dec.Decode(&val); err != nil {
		return nil, fmt.Errorf("canonicalize json: %w", err)
	}

	// Reject any trailing tokens or garbage bytes after the first JSON value.
	if _, err := dec.Token(); err != io.EOF {
		if err == nil {
			return nil, errors.New("canonicalize json: unexpected trailing token")
		}
		return nil, fmt.Errorf("canonicalize json: trailing data: %w", err)
	}

	var buf bytes.Buffer
	buf.Grow(len(raw))
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)

	if err := writeCanonicalValue(&buf, enc, val); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// CanonicalSHA256 returns the lowercase hex-encoded SHA-256 digest of the
// canonical JSON encoding of v.
func CanonicalSHA256(v any) (string, error) {
	b, err := CanonicalMarshal(v)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func writeCanonicalValue(buf *bytes.Buffer, enc *json.Encoder, v any) error {
	switch val := v.(type) {
	case nil:
		buf.WriteString("null")
		return nil
	case bool:
		if val {
			buf.WriteString("true")
		} else {
			buf.WriteString("false")
		}
		return nil
	case json.Number:
		buf.WriteString(string(val))
		return nil
	case string:
		return writeCanonicalString(buf, enc, val)
	case []any:
		buf.WriteByte('[')
		for i, elem := range val {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalValue(buf, enc, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	case map[string]any:
		buf.WriteByte('{')
		if len(val) > 0 {
			keys := make([]string, 0, len(val))
			for k := range val {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for i, k := range keys {
				if i > 0 {
					buf.WriteByte(',')
				}
				if err := writeCanonicalString(buf, enc, k); err != nil {
					return err
				}
				buf.WriteByte(':')
				if err := writeCanonicalValue(buf, enc, val[k]); err != nil {
					return err
				}
			}
		}
		buf.WriteByte('}')
		return nil
	default:
		return fmt.Errorf("canonicalize json: unsupported value type %T", v)
	}
}

func writeCanonicalString(buf *bytes.Buffer, enc *json.Encoder, s string) error {
	if err := enc.Encode(s); err != nil {
		return fmt.Errorf("canonicalize json: encode string: %w", err)
	}
	// json.Encoder.Encode always appends a trailing '\n'; strip it for compact JSON.
	if b := buf.Bytes(); len(b) > 0 && b[len(b)-1] == '\n' {
		buf.Truncate(len(b) - 1)
	}
	return nil
}
