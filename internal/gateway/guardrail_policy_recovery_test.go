package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/guardrails"
)

func simulateRestart(g *Gateway) {
	g.initGuardrails()
	g.guardrails.mu.Lock()
	g.guardrails.loadedStore = nil
	g.guardrails.changedStore = nil
	g.guardrails.loadedValid = false
	g.guardrails.problem = ""
	g.guardrails.problemRev = 0
	g.guardrails.mu.Unlock()
}

func sendChatText(e *env, text string) int {
	body := `{"model":"on-openai-chat","messages":[{"role":"user","content":"` + text + `"}]}`
	return pinCall(e, "kb", "/v1/chat/completions", body, nil).Code
}

func TestIssue543FirstStartWithoutStoredPolicyUsesDefault(t *testing.T) {
	e, sent := kindsEnv(t)

	// Revision 0 / no stored row: default policy is active and model requests work.
	pol, rev := e.g.GuardrailPolicy()
	if rev != 0 {
		t.Fatalf("rev = %d, want 0", rev)
	}
	if pol.Action != guardrails.DefaultPolicy().Action || !pol.EnableSecrets {
		t.Fatalf("default policy = %+v", pol)
	}
	if alert := e.g.GuardrailAlert(context.Background()); alert != nil {
		t.Fatalf("expected no alert on first start, got %+v", alert)
	}
	if code := sendChatText(e, "hello world"); code != http.StatusOK {
		t.Fatalf("chat request status = %d, want 200", code)
	}
	if !strings.Contains(sent(), "hello world") {
		t.Fatalf("expected request to reach provider on first start")
	}
}

func TestIssue543InvalidStoredPolicyAfterRestartFailsClosed(t *testing.T) {
	cases := []struct {
		name string
		raw  string
	}{
		{"damaged_json", `{"action":"block","custom_patterns":["SECRET_LEAK_TOKEN`},
		{"bad_regex", `{"action":"block","enable_secrets":true,"custom_patterns":["SECRET_LEAK_TOKEN(unclosed"]}`},
		{"unknown_action", `{"action":"future_mode_SECRET_LEAK_TOKEN","enable_secrets":true}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, sent := kindsEnv(t)
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(prev)

			// Save a valid strict policy first (with PII enabled and block mode).
			putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":true,"enable_pii":true}`, http.StatusOK)

			// Corrupt the stored row directly in SQLite.
			db := e.g.Access.SQLiteStore().DB()
			if _, err := db.Exec(`UPDATE quota_settings SET value=?, revision=revision+1 WHERE kind='guardrails_policy'`, tc.raw); err != nil {
				t.Fatal(err)
			}

			// Restart gateway so no valid policy is loaded in memory.
			simulateRestart(e.g)

			// Model requests containing PII (which the stored policy blocked) and plain text
			// must both be refused with 503 guardrail_policy_unavailable and never sent upstream.
			for _, payload := range []struct {
				path string
				body string
			}{
				{"/v1/chat/completions", `{"model":"on-openai-chat","messages":[{"role":"user","content":"alice@example.com"}]}`},
				{"/v1/messages", `{"model":"on-anthropic","max_tokens":16,"messages":[{"role":"user","content":"hello"}]}`},
				{"/v1/responses", `{"model":"on-openai-responses","input":"alice@example.com"}`},
				{"/v1beta/models/on-gemini:generateContent", `{"contents":[{"parts":[{"text":"alice@example.com"}]}]}`},
				{"/v1/messages/count_tokens", `{"model":"on-anthropic","messages":[{"role":"user","content":"alice@example.com"}]}`},
				{"/v1beta/models/on-gemini:countTokens", `{"contents":[{"parts":[{"text":"alice@example.com"}]}]}`},
			} {
				w := pinCall(e, "kb", payload.path, payload.body, nil)
				readActionable(t, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
				if strings.Contains(w.Body.String(), "SECRET_LEAK_TOKEN") {
					t.Fatalf("%s leaked policy content: %s", payload.path, w.Body.String())
				}
			}

			if got := sent(); got != "" {
				t.Fatalf("provider received data despite unusable policy after restart: %s", got)
			}
			if strings.Contains(logs.String(), "SECRET_LEAK_TOKEN") {
				t.Fatalf("logs leaked policy content: %s", logs.String())
			}

			// Alert on GET /admin/api/guardrails, /admin/api/overview, and /admin/api/stats/flows
			// names the problem without exposing policy contents.
			gw := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", http.StatusServiceUnavailable)
			if strings.Contains(gw.Body.String(), "SECRET_LEAK_TOKEN") || strings.Contains(gw.Body.String(), "rules") {
				t.Fatalf("GET /admin/api/guardrails leaked content: %s", gw.Body.String())
			}
			var gErr struct {
				Error    struct{ Code string } `json:"error"`
				Revision int64                 `json:"revision"`
				Enforced string                `json:"enforced"`
			}
			if err := json.Unmarshal(gw.Body.Bytes(), &gErr); err != nil {
				t.Fatalf("unmarshal guardrail 503: %v (%s)", err, gw.Body.String())
			}
			if gErr.Error.Code != "guardrail_policy_unusable" || gErr.Revision != 2 || gErr.Enforced != "blocked" {
				t.Fatalf("unexpected guardrail 503 payload: %+v", gErr)
			}

			ov := limitsRequest(t, e, "GET", "/admin/api/overview", "alice", "", "", http.StatusOK)
			if !strings.Contains(ov.Body.String(), "guardrail_alert") || !strings.Contains(ov.Body.String(), `"blocked"`) || strings.Contains(ov.Body.String(), "SECRET_LEAK_TOKEN") {
				t.Fatalf("overview alert missing or leaked content: %s", ov.Body.String())
			}

			fl := limitsRequest(t, e, "GET", "/admin/api/stats/flows", "alice", "", "", http.StatusOK)
			if !strings.Contains(fl.Body.String(), "guardrail_alert") || !strings.Contains(fl.Body.String(), `"blocked"`) || strings.Contains(fl.Body.String(), "SECRET_LEAK_TOKEN") {
				t.Fatalf("flows alert missing or leaked content: %s", fl.Body.String())
			}
		})
	}
}

func TestIssue543OnlyGuardrailRowReadFailsAfterRestartFailsClosed(t *testing.T) {
	e, sent := kindsEnv(t)
	putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":true,"enable_pii":true}`, http.StatusOK)

	// Fail ONLY reads of the guardrails_policy row using a SQLite query error via renaming/trigger
	// or a failing table view: replace quota_settings with a table that has a NOT NULL constraint?
	// No, simplest deterministic way in SQLite to fail reading ONLY the guardrails_policy row while
	// other rows remain readable is to store a BLOB or invalid type that breaks Scan into JSON?
	// Instead, wrap/replace via a SQLite trigger or custom view? Views don't raise on SELECT.
	// So test via a non-object / unreadable row? No, that hits syntax error.
	// We can fail ReadSetting via a sqlite driver trick: put a real invalid value column type?
	// Wait: `store.ReadSetting` scans `value` as string/bytes — putting a BLOB containing invalid UTF-8?
	// Even better: check if `e.g.Access` has a hook or if renaming `quota_settings` works for startup fail-closed
	// while other tables (`audit_events`, etc.) stay readable.
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`ALTER TABLE quota_settings RENAME TO quota_settings_away`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = db.Exec(`ALTER TABLE quota_settings_away RENAME TO quota_settings`)
	})

	simulateRestart(e.g)

	w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"on-openai-chat","messages":[{"role":"user","content":"alice@example.com"}]}`, nil)
	readActionable(t, w, http.StatusServiceUnavailable, "guardrail_policy_unavailable")
	if got := sent(); got != "" {
		t.Fatalf("provider received data when guardrail policy read failed after restart: %s", got)
	}

	alert := e.g.GuardrailAlert(context.Background())
	if alert == nil || alert.State != "unreadable" || alert.Enforced != "blocked" {
		t.Fatalf("expected unreadable/blocked alert, got %+v", alert)
	}

	// Restore table: next request automatically loads the stored valid policy and succeeds!
	if _, err := db.Exec(`ALTER TABLE quota_settings_away RENAME TO quota_settings`); err != nil {
		t.Fatal(err)
	}
	if code := sendChatText(e, "hello after recovery"); code != http.StatusOK {
		t.Fatalf("expected recovery after table restored, got %d", code)
	}
	if alert := e.g.GuardrailAlert(context.Background()); alert != nil {
		t.Fatalf("expected alert cleared after recovery, got %+v", alert)
	}
}

func TestIssue543RunningGatewayKeepsLastValidPolicyOnReloadFailure(t *testing.T) {
	e, sent := kindsEnv(t)
	// Running gateway loads a strict policy: block mode + PII enabled.
	putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":true,"enable_pii":true}`, http.StatusOK)

	// Corrupt stored policy WITHOUT restarting.
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`UPDATE quota_settings SET value=?, revision=revision+1 WHERE kind='guardrails_policy'`, `{"action":"block",SECRET_LEAK_TOKEN`); err != nil {
		t.Fatal(err)
	}
	e.g.refreshGuardrailsFromStore(context.Background())

	// Plain text request STILL works under the last valid policy in memory.
	if code := sendChatText(e, "plain message"); code != http.StatusOK {
		t.Fatalf("running gateway should keep last valid policy; got %d", code)
	}
	if !strings.Contains(sent(), "plain message") {
		t.Fatalf("expected plain message to reach provider")
	}

	// PII request is STILL blocked by the last valid policy in memory (not replaced by default).
	piiReq := `{"model":"on-openai-chat","messages":[{"role":"user","content":"alice@example.com"}]}`
	readActionable(t, pinCall(e, "kb", "/v1/chat/completions", piiReq, nil), http.StatusBadRequest, "secret_detected")

	// Alert clearly reports unusable with enforced = previous_valid and zero policy content.
	alert := e.g.GuardrailAlert(context.Background())
	if alert == nil || alert.State != "unusable" || alert.Enforced != "previous_valid" {
		t.Fatalf("expected unusable/previous_valid alert, got %+v", alert)
	}
	if strings.Contains(alert.Message, "SECRET_LEAK_TOKEN") {
		t.Fatalf("alert leaked policy content: %+v", alert)
	}
}

func TestIssue543AdminRepairReplacesDamagedPolicyAndRecordsAudit(t *testing.T) {
	e, sent := kindsEnv(t)
	putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":true,"enable_pii":true}`, http.StatusOK)

	// Store syntactically damaged JSON that normal decodePrev cannot unmarshal.
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`UPDATE quota_settings SET value=?, revision=revision+1 WHERE kind='guardrails_policy'`, `{"action":"block",CORRUPT_SECRET_PAYLOAD`); err != nil {
		t.Fatal(err)
	}
	simulateRestart(e.g)

	// Confirm fail-closed.
	readActionable(t, pinCall(e, "kb", "/v1/chat/completions", `{"model":"on-openai-chat","messages":[{"role":"user","content":"hello"}]}`, nil), http.StatusServiceUnavailable, "guardrail_policy_unavailable")
	if sent() != "" {
		t.Fatalf("provider should not receive request before repair")
	}

	// GET returns 503 with revision 2 for repair.
	gw := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", http.StatusServiceUnavailable)
	var meta struct {
		Revision int64 `json:"revision"`
	}
	if err := json.Unmarshal(gw.Body.Bytes(), &meta); err != nil || meta.Revision != 2 {
		t.Fatalf("expected revision 2, got %v %s", err, gw.Body.String())
	}

	// Admin replaces the damaged policy explicitly with replace_damaged: true at the wrong revision -> 409.
	limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", `{"action":"block","enable_secrets":true,"enable_pii":false,"off_kinds":[],"exempt_private_channel":false,"custom_patterns":[],"replace_damaged":true,"revision":1}`, http.StatusConflict)

	// Admin replaces at the right revision (2) -> 200 OK, revision advances to 3.
	repaired := putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":true,"enable_pii":false,"off_kinds":[],"exempt_private_channel":false,"custom_patterns":[],"replace_damaged":true,"revision":2}`, http.StatusOK)
	if repaired.Revision != 3 || repaired.Action != guardrails.ActionBlock || !repaired.EnableSecrets {
		t.Fatalf("unexpected repaired policy: %+v", repaired)
	}

	// Alert is cleared and model requests work again.
	if alert := e.g.GuardrailAlert(context.Background()); alert != nil {
		t.Fatalf("expected alert cleared after repair, got %+v", alert)
	}
	if code := sendChatText(e, "after repair"); code != http.StatusOK {
		t.Fatalf("expected chat request to succeed after repair, got %d", code)
	}
	if !strings.Contains(sent(), "after repair") {
		t.Fatalf("expected repaired gateway to reach provider")
	}

	// Audit / change history records the replacement without leaking damaged content.
	auditW := limitsResponse(e, "GET", "/admin/api/audit", "alice", "", "")
	if auditW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/audit = %d: %s", auditW.Code, auditW.Body.String())
	}
	if !strings.Contains(auditW.Body.String(), guardrailsAuditAction) || !strings.Contains(auditW.Body.String(), "repaired") {
		t.Fatalf("expected repair audit event in change history, got: %s", auditW.Body.String())
	}
	if strings.Contains(auditW.Body.String(), "CORRUPT_SECRET_PAYLOAD") {
		t.Fatalf("audit event leaked damaged policy content: %s", auditW.Body.String())
	}
}
