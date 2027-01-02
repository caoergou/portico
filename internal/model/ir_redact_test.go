package model

import (
	"reflect"
	"strings"
	"testing"
)

func redactWord(ir *CanonicalRequest, word string) (*CanonicalRequest, int, error) {
	out, count, _, err := RedactIRStrings(ir, func(s string) (string, bool, bool, error) {
		next := strings.ReplaceAll(s, word, "X")
		return next, next != s, false, nil
	})
	return out, count, err
}

func assistantPart(fields map[string]any) *CanonicalRequest {
	return &CanonicalRequest{Turns: []IRTurn{{Role: RoleAssistant, Parts: []IRPart{{Kind: PartToolCall, Ext: DialectExt{SafeFields: fields}}}}}}
}

// Identifiers, signatures, ciphertext and file bytes stay as they are, even when
// a rule matches them.
func TestRedactIRStringsKeepsProtocolFields(t *testing.T) {
	fields := func() map[string]any {
		return map[string]any{
			"type": "Ab3", "id": "Ab3", "call_id": "Ab3", "status": "Ab3", "name": "Ab3", "_mark": "Ab3",
			"signature": "tollarch:rs1:Ab3.x", "encrypted_content": "Ab3\nAb3", "tools": []any{map[string]any{"name": "Ab3"}},
			"source":  map[string]any{"type": "base64", "media_type": "image/gif", "data": "Ab3="},
			"content": []any{map[string]any{"type": "Ab3", "encrypted_content": "Ab3", "index": 13.0}, map[string]any{"type": "redacted_thinking", "data": "Ab3"}},
			"parts":   []any{map[string]any{"inlineData": map[string]any{"data": "Ab3"}}},
		}
	}
	out, count, err := redactWord(assistantPart(fields()), "Ab3")
	if err != nil || count != 0 || !reflect.DeepEqual(out.Turns[0].Parts[0].Ext.SafeFields, fields()) {
		t.Fatalf("count=%d err=%v fields=%v", count, err, out.Turns[0].Parts[0].Ext.SafeFields)
	}
}

// Inside the caller's content no field name is special, however long the value.
func TestRedactIRStringsChecksEveryContentField(t *testing.T) {
	key := "Ab3" + strings.Repeat("k", 120)
	ir := assistantPart(map[string]any{
		"input":   map[string]any{"data": key, "signature": key, "id": key, "type": key, "Ab3": 1.0, "n": 713.0},
		"content": []any{map[string]any{"type": "text", "text": key}, map[string]any{"type": "other", "data": key}},
		"source":  map[string]any{"type": "text", "data": key},
	})
	out, count, err := redactWord(ir, "Ab3")
	got := out.Turns[0].Parts[0].Ext.SafeFields
	if err != nil || count != 8 {
		t.Fatalf("count=%d err=%v fields=%v", count, err, got)
	}
	if input := got["input"].(map[string]any); input["X"] != 1.0 || input["n"] != 713.0 || strings.Contains(input["data"].(string), "Ab3") {
		t.Fatalf("input=%v", input)
	}
	if ir.Turns[0].Parts[0].Ext.SafeFields["input"].(map[string]any)["data"] != key {
		t.Fatal("the source request was changed")
	}
}
