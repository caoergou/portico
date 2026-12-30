package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
)

// damagePolicy stores raw as the policy and starts the gateway again.
func damagePolicy(t *testing.T, e *env, raw string) {
	t.Helper()
	putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":true,"enable_pii":true}`, 200)
	if err := e.g.Access.Store().WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE quota_settings SET value=?, revision=revision+1 WHERE kind='guardrails_policy'`, raw)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	simulateRestart(e.g)
}

// damagedPolicy is what the settings page learns about the damaged policy.
func damagedPolicy(t *testing.T, e *env) (saved map[string]any) {
	t.Helper()
	w := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", 503)
	for _, content := range []string{"ACME", "SECRET_LEAK_TOKEN"} {
		if strings.Contains(w.Body.String(), content) {
			t.Fatalf("the answer has the text of a rule: %s", w.Body)
		}
	}
	var got struct{ Saved map[string]any }
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got.Saved
}

// lastGuardrailChange returns the newest change of the history as "subject field: from -> to".
func lastGuardrailChange(t *testing.T, e *env) string {
	t.Helper()
	var got struct {
		Events []struct {
			Action  string
			Changes []struct{ Subject, Field, From, To string }
		} `json:"config_events"`
	}
	w := limitsResponse(e, "GET", "/admin/api/audit?kind=config", "alice", "", "")
	if strings.Contains(w.Body.String(), "SECRET_LEAK_TOKEN") {
		t.Fatalf("the history has the text of a rule: %s", w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got.Events) == 0 || got.Events[0].Action != guardrailsAuditAction {
		t.Fatalf("no guardrail change in the history: %v %s", err, w.Body)
	}
	var lines []string
	for _, c := range got.Events[0].Changes {
		lines = append(lines, strings.TrimSpace(c.Subject+" "+c.Field+": "+c.From+" -> "+c.To))
	}
	return strings.Join(lines, "\n")
}

const replaceStrict = `{"action":"block","enable_secrets":true,"enable_pii":true,"off_kinds":[],"exempt_private_channel":false,"replace_damaged":true,"revision":2}`

func TestRepairKeepsAndNamesWhatCanBeRead(t *testing.T) {
	for _, tc := range []struct {
		name, stored, saved, history string
		patterns                     []string
	}{
		{"one damaged rule",
			`{"action":"block","enable_secrets":true,"enable_pii":true,"kinds_version":2,"exempt_private_channel":true,"off_kinds":["STRIPE_KEY","KIND_OF_TOMORROW"],"custom_patterns":["ACME-[0-9]{4}","SECRET_LEAK_TOKEN(unclosed"]}`,
			`{"action":"block","enable_pii":true,"enable_secrets":true,"exempt_private_channel":true,"min_score":0,"off_kinds":["STRIPE_KEY"],"patterns_damaged":[2],"patterns_kept":1}`,
			"STRIPE_KEY guardrail_kind: false -> true\nexempt_private_channel: true -> false\ncustom_patterns: 2 -> 1", []string{"ACME-[0-9]{4}"}},
		{"pre-upgrade damaged rule keeps new kinds off in remains",
			`{"action":"block","enable_secrets":true,"enable_pii":true,"exempt_private_channel":true,"off_kinds":["STRIPE_KEY"],"custom_patterns":["ACME-[0-9]{4}","SECRET_LEAK_TOKEN(unclosed"]}`,
			`{"action":"block","enable_pii":true,"enable_secrets":true,"exempt_private_channel":true,"min_score":0,"off_kinds":["IBAN","INTL_PHONE","STRIPE_KEY","US_PHONE","US_SSN"],"patterns_damaged":[2],"patterns_kept":1}`,
			"STRIPE_KEY guardrail_kind: false -> true\nINTL_PHONE guardrail_kind: false -> true\nUS_PHONE guardrail_kind: false -> true\nUS_SSN guardrail_kind: false -> true\nIBAN guardrail_kind: false -> true\nexempt_private_channel: true -> false\ncustom_patterns: 2 -> 1", []string{"ACME-[0-9]{4}"}},
		{"unknown mode, personal data off",
			`{"action":"future_SECRET_LEAK_TOKEN","enable_secrets":true}`,
			`{"enable_pii":false,"enable_secrets":true,"exempt_private_channel":false,"min_score":0,"off_kinds":[],"patterns_kept":0}`,
			"guardrail_action: unknown -> block\nEMAIL guardrail_kind: false -> true\nCN_PHONE guardrail_kind: false -> true\nINTL_PHONE guardrail_kind: false -> true\nUS_PHONE guardrail_kind: false -> true\nCN_ID guardrail_kind: false -> true\nUS_SSN guardrail_kind: false -> true\nBANK_CARD guardrail_kind: false -> true\nIBAN guardrail_kind: false -> true", nil},
		{"one field of a wrong type",
			`{"action":"audit","enable_secrets":true,"enable_pii":"SECRET_LEAK_TOKEN","custom_patterns":["ACME-[0-9]{4}"]}`,
			`{"action":"audit","enable_secrets":true,"exempt_private_channel":false,"min_score":0,"off_kinds":[],"patterns_kept":1}`,
			"guardrail_action: audit -> block\nenable_pii: unknown -> true", []string{"ACME-[0-9]{4}"}},
		{"only the score out of range",
			`{"action":"block","enable_secrets":true,"enable_pii":true,"kinds_version":2,"min_score":7}`,
			`{"action":"block","enable_pii":true,"enable_secrets":true,"exempt_private_channel":false,"off_kinds":[],"patterns_kept":0}`,
			"min_score: unknown -> 0", nil},
		{"a score that is lost",
			`{"action":"block","enable_secrets":true,"enable_pii":true,"kinds_version":2,"min_score":0.8,"custom_patterns":["SECRET_LEAK_TOKEN(unclosed"]}`,
			`{"action":"block","enable_pii":true,"enable_secrets":true,"exempt_private_channel":false,"min_score":0.8,"off_kinds":[],"patterns_damaged":[1],"patterns_kept":0}`,
			"custom_patterns: 1 -> 0\nmin_score: 0.8 -> 0", nil},
		{"nothing readable",
			`{"action":"block","custom_patterns":["SECRET_LEAK_TOKEN`, `null`,
			"guardrail_action: unknown -> block\nenable_secrets: unknown -> true\nenable_pii: unknown -> true\nexempt_private_channel: unknown -> false\ncustom_patterns: unknown -> 0\nmin_score: unknown -> 0", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sent := kindsEnv(t)
			damagePolicy(t, e, tc.stored)
			if got, _ := json.Marshal(damagedPolicy(t, e)); string(got) != tc.saved {
				t.Errorf("the page learns %s, want %s", got, tc.saved)
			}

			p := putGuardrails(t, e, "alice", replaceStrict, 200)
			if p.Action != guardrails.ActionBlock || !p.EnablePII || p.ExemptPrivateChannel || strings.Join(p.CustomPatterns, "|") != strings.Join(tc.patterns, "|") {
				t.Errorf("the new policy: %+v", p)
			}
			for _, r := range p.Rules {
				if !r.Checked {
					t.Errorf("%s is off", r.Category)
				}
			}
			if got := lastGuardrailChange(t, e); got != tc.history {
				t.Errorf("history:\n%s\nwant:\n%s", got, tc.history)
			}
			texts := []string{"alice@example.com"}
			if tc.patterns != nil {
				texts = append(texts, "order ACME-1234")
			}
			for _, text := range texts {
				if code := sendChatText(e, text); code != http.StatusBadRequest || sent() != "" {
					t.Errorf("%q: HTTP %d, sent %q", text, code, sent())
				}
			}
		})
	}
}

// A short request to the API cannot lose protection by what it leaves out.
func TestRepairFillsMissingFieldsStrictly(t *testing.T) {
	e, _ := kindsEnv(t)
	damagePolicy(t, e, `{"action":"block","min_score":7,"custom_patterns":["ACME-[0-9]{4}"]}`)
	p := putGuardrails(t, e, "alice", `{"action":"redact_restore","replace_damaged":true,"revision":2}`, 200)
	if p.Action != guardrails.ActionRedactRestore || !p.EnableSecrets || !p.EnablePII || p.ExemptPrivateChannel || len(p.OffKinds) != 0 || len(p.CustomPatterns) != 1 {
		t.Fatalf("the new policy: %+v", p)
	}
	// The same words for a policy that is in order change only what they name.
	putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["STRIPE_KEY"],"revision":3}`, 200)
	p = putGuardrails(t, e, "alice", `{"action":"audit","replace_damaged":true,"revision":4}`, 200)
	if len(p.OffKinds) != 1 || p.Action != guardrails.ActionAudit || lastGuardrailChange(t, e) != "guardrail_action: block -> audit" {
		t.Fatalf("a valid policy was replaced: %+v", p)
	}
}

func TestPostgresRepairKeepsReadableRules(t *testing.T) {
	e := postgresFixture(t, postgresTestDSN(t))
	damagePolicy(t, e, `{"action":"block","enable_secrets":true,"enable_pii":true,"kinds_version":2,"custom_patterns":["SECRET_LEAK_TOKEN(unclosed","ACME-[0-9]{4}"]}`)
	if got, _ := json.Marshal(damagedPolicy(t, e)["patterns_damaged"]); string(got) != "[1]" {
		t.Fatalf("damaged rules: %s", got)
	}
	p := putGuardrails(t, e, "alice", replaceStrict, 200)
	if len(p.CustomPatterns) != 1 || !p.EnablePII || lastGuardrailChange(t, e) != "custom_patterns: 2 -> 1" {
		t.Fatalf("the new policy: %+v", p)
	}
}
