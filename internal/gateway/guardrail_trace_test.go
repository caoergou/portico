package gateway

import (
	"encoding/json"
	"maps"
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestCombineAndExtractGuardrailWarning(t *testing.T) {
	t.Parallel()

	hdr := http.Header{}
	hdr.Add("X-Tollarch-Compat-Warnings", "auto_stripped_disabled_param:temperature")

	warnings := combineAttemptWarnings(hdr, guardrails.RedactResult{Action: "redact_restore", RedactedCount: 3, CategoryCounts: map[string]int{"DATABASE_URL": 1, "AI_KEY": 2}})
	if len(warnings) != 2 {
		t.Fatalf("warnings = %v, want 2 entries", warnings)
	}
	row := meter.Row{
		RequestID: "1321cc35c22ed76b",
		Attempts:  []meter.Attempt{{ID: "a1", Status: "ok", Warnings: warnings}},
	}
	act, cnt, kinds := extractRowGuardrail(row)
	if act != "redact_restore" || cnt != 3 || !maps.Equal(kinds, map[string]int{"AI_KEY": 2, "DATABASE_URL": 1}) {
		t.Fatalf("extractRowGuardrail = (%q, %d), want (redact_restore, 3)", act, cnt)
	}
	compat := extractRowCompatWarnings(row)
	if len(compat) != 1 || compat[0] != "auto_stripped_disabled_param:temperature" {
		t.Fatalf("extractRowCompatWarnings = %v", compat)
	}

	out := auditedRow{
		Row:             row,
		CompatWarnings:  compat,
		GuardrailAction: act,
		RedactedCount:   cnt,
	}
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded["guardrail_action"] != "redact_restore" || decoded["redacted_count"] != float64(3) {
		t.Fatalf("unexpected auditedRow JSON: %s", raw)
	}

	if w := combineAttemptWarnings(http.Header{}, guardrails.RedactResult{}); len(w) != 0 {
		t.Fatalf("nothing ran, got %v", w)
	}
	// 查过但没命中也要留下记录；命中的那次优先；旧记录没有类别。
	for _, c := range []struct {
		name, action string
		count        int
		attempts     [][]string
	}{
		{"checked, nothing found", "redact_restore", 0, [][]string{combineAttemptWarnings(http.Header{}, guardrails.RedactResult{Action: "redact_restore"})}},
		{"a match wins over a later skip", "redact_restore", 1, [][]string{{"guardrail:redact_restore:1:AI_KEY=1"}, {"guardrail:exempt:0"}}},
		{"old record", "audit", 3, [][]string{{"guardrail:audit:3"}}},
		{"not recorded", "", 0, [][]string{nil}},
	} {
		var row meter.Row
		for _, w := range c.attempts {
			row.Attempts = append(row.Attempts, meter.Attempt{Warnings: w})
		}
		if act, cnt, _ := extractRowGuardrail(row); act != c.action || cnt != c.count {
			t.Errorf("%s: (%q, %d)", c.name, act, cnt)
		}
	}
}
