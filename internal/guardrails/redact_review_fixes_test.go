package guardrails

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestRedactJSON_NestedObjectKeySecret(t *testing.T) {
	key, err := DeriveGuardrailKey([]byte("test-sealing-key-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("DeriveGuardrailKey: %v", err)
	}

	// Build payload with escaped nested JSON whose object key is an AWS access key.
	inner := `{"AKIAIOSFODNN7EXAMPLE": "prod-account"}`
	payload, err := json.Marshal(map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]string{
			{"role": "user", "content": inner},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	t.Run("redact_restore", func(t *testing.T) {
		r, err := NewRedactor(Policy{Action: ActionRedactRestore, EnableSecrets: true}, key)
		if err != nil {
			t.Fatalf("NewRedactor: %v", err)
		}
		out, rmap, res, err := r.RedactJSON("user-1", payload)
		if err != nil {
			t.Fatalf("RedactJSON: %v", err)
		}
		if res.RedactedCount != 1 {
			t.Fatalf("expected RedactedCount=1, got %d", res.RedactedCount)
		}
		if bytes.Contains(out, []byte("AKIAIOSFODNN7EXAMPLE")) {
			t.Fatalf("nested object key secret leaked in output: %s", out)
		}
		if !json.Valid(out) {
			t.Fatalf("output is not valid JSON: %s", out)
		}
		// Verify nested content is still valid JSON and restores cleanly.
		var parsed struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal out: %v", err)
		}
		if !json.Valid([]byte(parsed.Messages[0].Content)) {
			t.Fatalf("nested content is not valid JSON: %s", parsed.Messages[0].Content)
		}
		restored := NewStreamRestorer(rmap).RestoreString(parsed.Messages[0].Content)
		if restored != inner {
			t.Fatalf("restored mismatch:\ngot:  %s\nwant: %s", restored, inner)
		}
	})

	t.Run("block", func(t *testing.T) {
		r, err := NewRedactor(Policy{Action: ActionBlock, EnableSecrets: true}, nil)
		if err != nil {
			t.Fatalf("NewRedactor: %v", err)
		}
		out, _, res, err := r.RedactJSON("user-1", payload)
		if err != nil {
			t.Fatalf("RedactJSON: %v", err)
		}
		if !res.Blocked || out != nil || res.RedactedCount != 1 {
			t.Fatalf("expected block on nested object key secret, got blocked=%v count=%d out=%s", res.Blocked, res.RedactedCount, out)
		}
	})
}

func TestRedactJSON_NestedNumericPII(t *testing.T) {
	key, err := DeriveGuardrailKey([]byte("test-sealing-key-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("DeriveGuardrailKey: %v", err)
	}

	inner := `{"phone": 13912345678, "ok": 42}`
	payload, err := json.Marshal(map[string]any{
		"max_tokens": 13912345678, // top-level numeric field must NOT be touched
		"messages": []map[string]string{
			{"role": "user", "content": inner},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	t.Run("redact_restore", func(t *testing.T) {
		r, err := NewRedactor(Policy{Action: ActionRedactRestore, EnablePII: true}, key)
		if err != nil {
			t.Fatalf("NewRedactor: %v", err)
		}
		out, rmap, res, err := r.RedactJSON("user-1", payload)
		if err != nil {
			t.Fatalf("RedactJSON: %v", err)
		}
		if res.RedactedCount != 1 {
			t.Fatalf("expected RedactedCount=1 (nested phone only, not top-level max_tokens), got %d", res.RedactedCount)
		}
		if !json.Valid(out) {
			t.Fatalf("output is not valid JSON: %s", out)
		}
		var parsed struct {
			MaxTokens int64 `json:"max_tokens"`
			Messages  []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.Unmarshal(out, &parsed); err != nil {
			t.Fatalf("unmarshal out: %v", err)
		}
		if parsed.MaxTokens != 13912345678 {
			t.Fatalf("top-level max_tokens was unexpectedly modified: %d", parsed.MaxTokens)
		}
		if strings.Contains(parsed.Messages[0].Content, "13912345678") {
			t.Fatalf("nested numeric PII leaked: %s", parsed.Messages[0].Content)
		}
		if !json.Valid([]byte(parsed.Messages[0].Content)) {
			t.Fatalf("nested content is not valid JSON: %s", parsed.Messages[0].Content)
		}
		restored := NewStreamRestorer(rmap).RestoreString(parsed.Messages[0].Content)
		if !strings.Contains(restored, "13912345678") {
			t.Fatalf("expected restored content to contain original phone, got %s", restored)
		}
	})

	t.Run("block_and_audit", func(t *testing.T) {
		rb, err := NewRedactor(Policy{Action: ActionBlock, EnablePII: true}, nil)
		if err != nil {
			t.Fatalf("NewRedactor block: %v", err)
		}
		_, _, resB, err := rb.RedactJSON("user-1", payload)
		if err != nil || !resB.Blocked || resB.RedactedCount != 1 {
			t.Fatalf("expected block on nested numeric PII, got err=%v res=%+v", err, resB)
		}

		ra, err := NewRedactor(Policy{Action: ActionAudit, EnablePII: true}, nil)
		if err != nil {
			t.Fatalf("NewRedactor audit: %v", err)
		}
		outA, _, resA, err := ra.RedactJSON("user-1", payload)
		if err != nil || resA.Blocked || resA.RedactedCount != 1 || !bytes.Equal(outA, payload) {
			t.Fatalf("expected audit count=1 with unmodified payload, got err=%v res=%+v", err, resA)
		}
	})
}

func TestFormatPlaceholder_TypeLengthCappedForStreamRestorer(t *testing.T) {
	key, err := DeriveGuardrailKey([]byte("test-sealing-key-32-bytes-long!!"))
	if err != nil {
		t.Fatalf("DeriveGuardrailKey: %v", err)
	}
	longType := strings.Repeat("custom_rule_", 30) // 360 chars
	ph, err := FormatPlaceholder(key, "u1", longType, "super-secret-value")
	if err != nil {
		t.Fatalf("FormatPlaceholder: %v", err)
	}
	// Prefix (17) + max 64 + '_' (1) + 8 hex + ">>" (2) = 92 <= 512
	if len(ph) > 96 {
		t.Fatalf("placeholder unexpectedly long (%d): %s", len(ph), ph)
	}

	rmap := RestoreMap{ph: "super-secret-value"}
	sr := NewStreamRestorer(rmap)
	var out strings.Builder
	for i := 0; i < len(ph); i += 7 {
		end := i + 7
		if end > len(ph) {
			end = len(ph)
		}
		out.Write(sr.Process([]byte(ph[i:end])))
	}
	out.Write(sr.Flush())
	if out.String() != "super-secret-value" {
		t.Fatalf("StreamRestorer failed on capped placeholder: got %q", out.String())
	}
}
