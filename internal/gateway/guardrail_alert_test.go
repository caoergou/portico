package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// alertReplica is one gateway process on a store that others use too.
func alertReplica(t *testing.T, dsn string, role Role) *env {
	t.Helper()
	e := setup(t)
	if err := e.g.Access.UseStore(dsn); err != nil {
		t.Fatal(err)
	}
	statsSession(t, e)
	t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	e.g.SetRole(role)
	// The console owns the shared deployment. A second replica must
	// load it, just as a proxy does at startup.
	if role == RoleProxy {
		if err := e.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		if conns := e.g.listConnections(); len(conns) != 1 || conns[0].ID != "a" {
			t.Fatal("proxy did not load the console's account")
		}
	} else {
		addPoolDeployment(t, e, "a", chatAPI, 0, poolReply(chatAPI))
	}
	return e
}

// shownAlert reads the alert where the console reads it, for the inbox, the
// overview and the number in the sidebar.
func shownAlert(t *testing.T, e *env) *guardrailPolicyAlert {
	t.Helper()
	var got struct {
		Alert *guardrailPolicyAlert `json:"guardrail_alert"`
	}
	w := limitsResponse(e, "GET", "/admin/api/channels", "alice", "", "")
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != 200 {
		t.Fatalf("HTTP %d: %v", w.Code, err)
	}
	if strings.Contains(w.Body.String(), "SECRET_LEAK_TOKEN") {
		t.Fatal("the alert has the text of a rule")
	}
	return got.Alert
}

const poolChat = `{"model":"pool","max_tokens":32,"messages":[{"role":"user","content":"hello"}]}`

// Several processes need PostgreSQL: a SQLite file belongs to one of them.
func TestPostgresGuardrailAlertWhenPolicyIsInvalid(t *testing.T) {
	dsn := postgresTestDSN(t)
	console := alertReplica(t, dsn, RoleAll)
	damagePolicy(t, console, `{"action":"block","custom_patterns":["SECRET_LEAK_TOKEN(unclosed"]}`)
	// A previously valid policy is not enough on a PostgreSQL replica.
	console.g.guardrails.loadedValid, console.g.guardrails.validSince = true, time.Now().Add(-time.Minute)
	if a := shownAlert(t, console); a == nil || a.State != "unusable" || a.Enforced != "blocked" || a.OtherProcess {
		t.Fatalf("before any request: %+v", a)
	}
	readActionable(t, limitsResponse(console, "POST", "/v1/chat/completions", "", "kb", poolChat), 503, "guardrail_policy_unavailable")
	proxy := alertReplica(t, dsn, RoleProxy)
	readActionable(t, limitsResponse(proxy, "POST", "/v1/chat/completions", "", "kb", poolChat), 503, "guardrail_policy_unavailable")

	// Once the policy is replaced, the refusals before it say nothing any more.
	putGuardrails(t, console, "alice", replaceStrict, 200)
	if a := shownAlert(t, console); a != nil {
		t.Fatalf("after the repair: %+v", a)
	}
	if _, _, err := proxy.g.RefreshIfChanged(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, proxy, "POST", "/v1/chat/completions", "", "kb", poolChat, 200)
}

func TestGuardrailSQLiteDamagedPolicyTokenCounting(t *testing.T) {
	e := alertReplica(t, filepath.Join(t.TempDir(), "count.db"), RoleAll)
	damagePolicy(t, e, `{"action":"block","custom_patterns":["unclosed("]}`)
	if g := e.g.EgressGuard(); g != nil {
		t.Fatal("expected no valid guardrail policy after restart")
	}
	count := func(model, text string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"messages":[{"role":"user","content":%q}]%s}`, text, model)
		return limitsResponse(e, "POST", "/v1/messages/count_tokens", "", "kb", body)
	}
	// Synthetic samples for all built-in credential categories.
	keys := map[string]string{
		"PRIVATE_KEY":    "-----BEGIN " + "PRIVATE KEY-----\nfixture\n-----END PRIVATE KEY-----",
		"AWS_ACCESS_KEY": "AKIA" + strings.Repeat("Q", 16),
		"GITHUB_TOKEN":   "ghp_" + strings.Repeat("Q", 36),
		"AI_KEY":         "sk-proj-" + strings.Repeat("a1B2", 8),
		"GOOGLE_KEY":     "AIza" + strings.Repeat("f", 35),
		"SLACK_TOKEN":    "xoxb-" + strings.Repeat("m3", 14),
		"STRIPE_KEY":     kindOff,
		"TOLLARCH_KEY":   "tla_" + strings.Repeat("p5", 16),
		"DATABASE_URL":   "postgres://" + "demo:fixture@db/app",
	}
	for _, tc := range []struct{ name, model string }{
		{"without model", ""},
		{"with locally estimated model", `,"model":"pool"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := count(tc.model, "hello")
			if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Token-Count-Source") != "estimate" {
				t.Fatalf("expected a local estimate, got HTTP %d: %s", w.Code, w.Body)
			}
			for kind, key := range keys {
				t.Run(kind, func(t *testing.T) {
					readActionable(t, count(tc.model, key), http.StatusBadRequest, "secret_detected")
				})
			}
		})
	}
}

// refuseUnread sends one request through a gateway that has just started and
// cannot read the policy. Afterwards the policy can be read again.
func refuseUnread(t *testing.T, e *env) {
	t.Helper()
	db := e.g.Access.SQLiteStore().DB()
	for _, table := range [][2]string{{"quota_settings", "away"}, {"away", "quota_settings"}} {
		if _, err := db.Exec(`ALTER TABLE ` + table[0] + ` RENAME TO ` + table[1]); err != nil {
			t.Fatal(err)
		}
		if table[1] == "away" {
			simulateRestart(e.g)
			readActionable(t, limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", poolChat), 503, "guardrail_policy_unavailable")
		}
	}
	simulateRestart(e.g)
}

// The policy is in order here, but another process could not read it.
func TestGuardrailAlertWhenOnlyAnotherProcessCannotRead(t *testing.T) {
	e := alertReplica(t, filepath.Join(t.TempDir(), "alert.db"), RoleAll)
	if a := shownAlert(t, e); a != nil {
		t.Fatalf("a new gateway has an alert: %+v", a)
	}
	// A SQLite file has one process, so this one plays the other as well.
	refuseUnread(t, e)
	if a := shownAlert(t, e); a != nil {
		t.Fatalf("a process that has just recovered itself has an alert: %+v", a)
	}
	e.g.guardrails.validSince = time.Now().Add(-time.Hour)
	if a := shownAlert(t, e); a == nil || a.State != "unreadable" || a.Enforced != "blocked" || !a.OtherProcess {
		t.Fatalf("a recent refusal has no alert: %+v", a)
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET created_at = ?`,
		time.Now().UTC().Add(-guardrailRefusalWindow-time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if a := shownAlert(t, e); a != nil {
		t.Fatalf("an old refusal still has an alert: %+v", a)
	}
}

func TestPostgresGuardrailAlertOfAProxyThatCannotRead(t *testing.T) {
	dsn := postgresTestDSN(t)
	console := alertReplica(t, dsn, RoleAll)
	if a := shownAlert(t, console); a != nil {
		t.Fatalf("a new gateway has an alert: %+v", a)
	}
	console.g.guardrails.validSince = time.Now().Add(-time.Minute)
	refuseUnread(t, alertReplica(t, dsn, RoleProxy))
	if a := shownAlert(t, console); a == nil || a.State != "unreadable" || a.Enforced != "blocked" || !a.OtherProcess {
		t.Fatalf("the proxy refuses everything, the console says %+v", a)
	}
}

// A record does not say which process refused. A process that refuses itself has
// its own records before it, so it may not blame another one.
func TestGuardrailAlertDoesNotBlameAnotherProcessForItsOwnRefusals(t *testing.T) {
	e := alertReplica(t, filepath.Join(t.TempDir(), "alert.db"), RoleAll)
	damagePolicy(t, e, `{"action":"block"`)
	readActionable(t, limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", poolChat), 503, "guardrail_policy_unavailable")
	e.g.Bus.Wait()
	if refused, err := e.g.Ledger.FailedSince(t.Context(), time.Now().Add(-time.Minute), errGuardrailPolicyUnavailable.Error()); err != nil || !refused {
		t.Fatalf("the refusal is not recorded: %v", err)
	}
	// It refuses one request after the other. The next record is already there.
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET created_at = ?`,
		time.Now().UTC().Add(time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if a := shownAlert(t, e); a == nil || a.State != "unusable" || a.Enforced != "blocked" || a.OtherProcess {
		t.Fatalf("the only process, which refuses: %+v", a)
	}
}

// slowReads refuses one request here because its time ends, while the policy is
// in order, and writes its record. The poller waits just as long and refuses nobody.
func slowReads(t *testing.T) *env {
	t.Helper()
	e := alertReplica(t, filepath.Join(t.TempDir(), "alert.db"), RoleAll)
	if a := shownAlert(t, e); a != nil {
		t.Fatalf("a new gateway has an alert: %+v", a)
	}
	row := newPolicyRow()
	release := row.hold(1)
	defer release()
	st := &e.g.guardrails
	if got := loadGuard(e.g, t.Context(), row); got.err != errGuardrailWaitOver {
		t.Fatalf("a caller whose read is held: %+v", got)
	}
	st.mu.RLock()
	stamped := !st.refusedAt.IsZero() || !st.lateAt.IsZero()
	st.mu.RUnlock()
	if a := shownAlert(t, e); stamped || a != nil {
		t.Fatalf("a caller that is no request counts as a refused one: stamped=%t alert=%+v", stamped, a)
	}
	if guard, err := e.g.guardrailsForRequest(t.Context(), row); guard != nil || err != errGuardrailPolicyUnread {
		t.Fatalf("a request whose read is held: %v", err)
	}
	if problem := guardrailProblem(e.g); problem != "" {
		t.Fatalf("the policy has the problem %q", problem)
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`INSERT INTO ledger_events (id, request_id, status, error_code, created_at) VALUES ('late', 'late', 'denied', ?, ?)`,
		errGuardrailPolicyUnread.Error(), time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	release()
	waitForReads(t)
	e.g.ensureGuardrailsLoaded(t.Context()) // from the store of the gateway again
	st.mu.Lock()
	st.validSince = time.Now().Add(-time.Hour)
	st.mu.Unlock()
	return e
}

func TestGuardrailAlertAfterARequestRanOutOfTime(t *testing.T) {
	e := slowReads(t)
	if a := shownAlert(t, e); a == nil || a.State != "unreadable" || a.Enforced != "blocked" || a.Message != guardrailsLate || a.OtherProcess {
		t.Fatalf("after a request ran out of time: %+v", a)
	}
	// Nobody ran out of time for as long as the alert speaks for the last one.
	st := &e.g.guardrails
	st.mu.Lock()
	st.lateAt, st.refusedAt = st.lateAt.Add(-guardrailLateWindow), st.refusedAt.Add(-guardrailLateWindow)
	st.mu.Unlock()
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE ledger_events SET created_at = ?`,
		time.Now().UTC().Add(-guardrailLateWindow).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if a := shownAlert(t, e); a != nil {
		t.Fatalf("the alert stays: %+v", a)
	}
}

// Three seconds after its last refusal a process no longer takes a record for its own.
func TestGuardrailAlertNamesAnotherProcessSoonAfterItsOwnRefusal(t *testing.T) {
	e := slowReads(t)
	st := &e.g.guardrails
	st.mu.Lock()
	past := 2*DefaultRevisionPollInterval + time.Second
	st.lateAt, st.refusedAt = st.lateAt.Add(-past), st.refusedAt.Add(-past)
	st.mu.Unlock()
	if a := shownAlert(t, e); a == nil || a.State != "unreadable" || a.Enforced != "blocked" || !a.OtherProcess {
		t.Fatalf("another process refuses four seconds after this one: %+v", a)
	}
}

// Nothing was found in the request: neither the record nor the member's usage
// nor the metrics may say so. A policy that is only unread comes back by itself.
func TestRefusalWithoutPolicyIsNotAFinding(t *testing.T) {
	for _, tc := range []struct{ name, advice, en, zh string }{
		{"damaged", "false", "Ask your administrator to repair or replace the guardrail policy", "请让管理员在"},
		{"unread", "true", "Try again shortly. If the problem continues, share the request ID with your administrator.", "请稍后重试"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, sent := kindsEnv(t)
			if tc.name == "damaged" {
				damagePolicy(t, e, `{"action":"block"`)
			} else {
				db := e.g.Access.SQLiteStore().DB()
				if _, err := db.Exec(`ALTER TABLE quota_settings RENAME TO quota_settings_away`); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _, _ = db.Exec(`ALTER TABLE quota_settings_away RENAME TO quota_settings`) })
				simulateRestart(e.g)
			}
			w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"on-openai-chat","messages":[{"role":"user","content":"hello"}]}`, nil)
			readActionable(t, w, 503, "guardrail_policy_unavailable")
			checkRetryHeaders(t, w, tc.advice, "")
			zh := actionableRequest(e.requestHandler(), "/v1/chat/completions", "kb", "zh", `{"model":"on-openai-chat","messages":[{"role":"user","content":"hello"}]}`)
			if !strings.Contains(w.Body.String(), tc.en) || !strings.Contains(zh.Body.String(), tc.zh) || strings.Contains(w.Body.String(), "replace") != (tc.name == "damaged") {
				t.Errorf("the next step does not fit: %s %s", w.Body, zh.Body)
			}
			row := limitsLedgerEvent(t, e, w)
			if got := failureCause(row.Status, row.ErrorCode, false); got != causeGuardrail || sent() != "" {
				t.Errorf("recorded cause %q, sent %q", got, sent())
			}
			if got := memberReason(row.Status, row.ErrorCode, false); got != "guardrail_unavailable" {
				t.Errorf("the member reads %q", got)
			}
			if row.Microdollars == nil || *row.Microdollars != 0 {
				t.Errorf("nothing was sent, but the cost is %v", row.Microdollars)
			}
			r := httptest.NewRequest("GET", "/metrics", nil)
			r.RemoteAddr = "127.0.0.1:1"
			mw := httptest.NewRecorder()
			e.requestHandler().ServeHTTP(mw, r)
			metrics := mw.Body.String()
			for _, line := range strings.Split(metrics, "\n") {
				if strings.HasPrefix(line, "tollarch_guardrail_actions_total") && !strings.Contains(line, `outcome="policy_unavailable"`) {
					t.Errorf("counted as a finding: %s", line)
				}
			}
			if !strings.Contains(metrics, `outcome="policy_unavailable"`) {
				t.Errorf("not counted at all: HTTP metrics %.200s", metrics)
			}
		})
	}
}
