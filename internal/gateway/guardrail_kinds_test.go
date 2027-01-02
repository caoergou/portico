package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/meter"
)

var (
	kindOff = "sk_test_" + strings.Repeat("k4", 12)
	kindOn  = "ghp_" + strings.Repeat("Q", 36)
)

func stripeOff(action guardrails.Action) guardrails.Policy {
	return guardrails.Policy{Action: action, EnableSecrets: true, OffKinds: []string{"STRIPE_KEY"}}
}

// kindsEnv serves the model "on-<format>" from a provider of each API format.
func kindsEnv(t *testing.T) (*env, func() string) {
	t.Helper()
	e := setup(t)
	if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "kinds.db")); err != nil {
		t.Fatal(err)
	}
	statsSession(t, e)
	t.Cleanup(func() { e.g.Bus.Wait(); _ = e.g.Access.Close() })
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var bodies []string
	for _, api := range []modelAPI{chatAPI, messagesAPI, responsesAPI, geminiAPI} {
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			bodies = append(bodies, string(raw))
			mu.Unlock()
			switch {
			case strings.HasSuffix(r.URL.Path, "/count_tokens"):
				fmt.Fprint(w, `{"input_tokens":42}`)
				return
			case strings.HasSuffix(r.URL.Path, ":countTokens"):
				fmt.Fprint(w, `{"totalTokens":42}`)
				return
			}
			mode := "completion"
			if strings.Contains(string(raw), `"stream":true`) || r.URL.Query().Get("alt") == "sse" {
				mode = "stream"
			}
			writeGeminiPairReply(w, string(api), mode)
		}))
		t.Cleanup(up.Close)
		if _, err := e.g.saveChannel(geminiPairChannel(string(api), up.URL, "on-"+string(api), "fixture"), true); err != nil {
			t.Fatal(err)
		}
	}
	return e, func() string {
		mu.Lock()
		defer mu.Unlock()
		out := strings.Join(bodies, "\n")
		bodies = nil
		return out
	}
}

func setKinds(t *testing.T, e *env, p guardrails.Policy) {
	t.Helper()
	if _, err := e.g.SetGuardrailPolicy(p); err != nil {
		t.Fatal(err)
	}
}

func kindsCall(e *env, client modelAPI, model, text string, stream bool) *httptest.ResponseRecorder {
	content, _ := json.Marshal(text)
	path, body := "/v1/chat/completions", `{"model":%q,"max_tokens":50,"messages":[{"role":"user","content":%s}]}`
	switch client {
	case messagesAPI:
		path = "/v1/messages"
	case responsesAPI:
		path, body = "/v1/responses", `{"model":%q,"max_output_tokens":50,"input":%s}`
	case geminiAPI:
		action := ":generateContent"
		if stream {
			action = ":streamGenerateContent?alt=sse"
		}
		return pinCall(e, "kb", "/v1beta/models/"+model+action, `{"contents":[{"role":"user","parts":[{"text":`+string(content)+`}]}]}`, nil)
	}
	body = fmt.Sprintf(body, model, content)
	if stream {
		body = `{"stream":true,` + body[1:]
	}
	return pinCall(e, "kb", path, body, nil)
}

// One kind is off in every mode, client format, provider format and with and
// without streaming. It leaves as it is, and the other kind is still handled.
func TestGuardrailOffKindInEveryModeAndFormat(t *testing.T) {
	e, sent := kindsEnv(t)
	formats := []modelAPI{chatAPI, messagesAPI, responsesAPI, geminiAPI}
	for _, action := range []guardrails.Action{guardrails.ActionRedactRestore, guardrails.ActionRedactOnly, guardrails.ActionBlock, guardrails.ActionAudit, guardrails.ActionOff} {
		setKinds(t, e, stripeOff(action))
		for _, client := range formats {
			for _, provider := range formats {
				for _, stream := range []bool{false, true} {
					t.Run(fmt.Sprintf("%s/%s-to-%s/stream=%t", action, client, provider, stream), func(t *testing.T) {
						model := "on-" + string(provider)
						w := kindsCall(e, client, model, "use "+kindOff, stream)
						if body := sent(); w.Code != http.StatusOK || !strings.Contains(body, kindOff) || w.Header().Get(GuardrailActionHeader) != "" {
							t.Fatalf("a kind that is off was handled: HTTP %d %v sent=%s", w.Code, w.Header(), body)
						}
						w = kindsCall(e, client, model, "use "+kindOff+" and "+kindOn, stream)
						body, count := sent(), w.Header().Get(GuardrailRedactedCountHeader)
						switch action {
						case guardrails.ActionBlock:
							if got := readActionable(t, w, http.StatusBadRequest, "secret_detected"); body != "" || got["rule_category"] != "GITHUB_TOKEN" {
								t.Fatalf("not blocked for the other kind: %v sent=%s", got, body)
							}
						case guardrails.ActionAudit, guardrails.ActionOff:
							want := map[guardrails.Action]string{guardrails.ActionAudit: "1"}[action]
							if w.Code != http.StatusOK || !strings.Contains(body, kindOff) || !strings.Contains(body, kindOn) || count != want {
								t.Fatalf("HTTP %d count=%q sent=%s", w.Code, count, body)
							}
						default:
							if w.Code != http.StatusOK || !strings.Contains(body, kindOff) || strings.Contains(body, kindOn) || !strings.Contains(body, "TOLLARCH_SECRET_GITHUB_TOKEN") || count != "1" {
								t.Fatalf("HTTP %d count=%q sent=%s", w.Code, count, body)
							}
						}
					})
				}
			}
		}
	}
}

// Two parts can form a key only after they are joined. The check of the joined
// text follows the same choice.
func TestGuardrailOffKindInJoinedText(t *testing.T) {
	e, sent := kindsEnv(t)
	joined := func(key string) *httptest.ResponseRecorder {
		return pinCall(e, "kb", "/v1/responses", fmt.Sprintf(`{"model":"on-openai-chat","input":[{"role":"assistant","content":%q},{"role":"assistant","content":%q},{"role":"user","content":"go"}]}`, key[:6], key[6:]), nil)
	}
	for _, action := range []guardrails.Action{guardrails.ActionRedactRestore, guardrails.ActionRedactOnly, guardrails.ActionBlock} {
		setKinds(t, e, stripeOff(action))
		if w := joined(kindOff); w.Code != http.StatusOK || !strings.Contains(sent(), kindOff) {
			t.Errorf("%s: a joined key that is off was refused: %d %s", action, w.Code, w.Body)
		}
		readActionable(t, joined(kindOn), http.StatusBadRequest, "secret_detected")
		p := stripeOff(action)
		p.OffKinds = nil
		setKinds(t, e, p)
		readActionable(t, joined(kindOff), http.StatusBadRequest, "secret_detected")
		if body := sent(); body != "" {
			t.Errorf("%s: a refused request was sent: %s", action, body)
		}
	}
}

func TestGuardrailOffKindInTokenCounting(t *testing.T) {
	e, sent := kindsEnv(t)
	for _, action := range []guardrails.Action{guardrails.ActionRedactRestore, guardrails.ActionBlock, guardrails.ActionAudit} {
		setKinds(t, e, stripeOff(action))
		for path, body := range map[string]string{
			"/v1/messages/count_tokens":               `{"model":"on-anthropic","messages":[{"role":"user","content":"use %s"}]}`,
			"/v1beta/models/on-gemini:countTokens":    `{"contents":[{"role":"user","parts":[{"text":"use %s"}]}]}`,
			"/v1/messages/count_tokens?without-model": `{"messages":[{"role":"user","content":"use %s"}]}`,
		} {
			w := pinCall(e, "kb", path, fmt.Sprintf(body, kindOff), nil)
			if got := sent(); w.Code != http.StatusOK || strings.Contains(path, "?") == strings.Contains(got, kindOff) {
				t.Errorf("%s %s: HTTP %d %s sent=%s", action, path, w.Code, w.Body, got)
			}
			readActionable(t, pinCall(e, "kb", path, fmt.Sprintf(body, kindOn), nil), http.StatusBadRequest, "secret_detected")
		}
	}
}

// A model name is not content. It is checked for every kind, as before.
func TestGuardrailOffKindInModelName(t *testing.T) {
	e, _ := kindsEnv(t)
	setKinds(t, e, stripeOff(guardrails.ActionRedactRestore))
	e.g.Cfg.ModelAliases = map[string]string{"alias-*": "on-openai-chat"}
	w := kindsCall(e, chatAPI, "alias-"+kindOff, "hi", false)
	readActionable(t, w, http.StatusBadRequest, "secret_detected")
}

// Request details keep the kinds that were off then, whatever the policy says now.
func TestGuardrailOffKindIsRecordedWithTheRequest(t *testing.T) {
	e, _ := kindsEnv(t)
	record := func(text string) auditedRow {
		t.Helper()
		w := kindsCall(e, chatAPI, "on-anthropic", text, false)
		// The policy changes before anyone opens the record.
		setKinds(t, e, guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true, OffKinds: []string{"AI_KEY"}})
		got := limitsResponse(e, "GET", "/admin/api/audit?request_id="+w.Header().Get("X-Tollarch-Request-Id"), "alice", "", "")
		var page struct{ Rows []auditedRow }
		if err := json.Unmarshal(got.Body.Bytes(), &page); err != nil || len(page.Rows) != 1 {
			t.Fatalf("%v %s", err, got.Body)
		}
		if strings.Contains(got.Body.String(), kindOff) || strings.Contains(got.Body.String(), kindOn) {
			t.Fatalf("a matched value was stored: %s", got.Body)
		}
		return page.Rows[0]
	}
	setKinds(t, e, stripeOff(guardrails.ActionRedactRestore))
	row := record("use " + kindOff + " and " + kindOn)
	if !slices.Equal(row.GuardrailUnchecked, []string{"STRIPE_KEY"}) || row.RedactedCount != 1 || len(row.GuardrailMatches) != 1 || row.GuardrailMatches["GITHUB_TOKEN"] != 1 || len(row.Adjustments) != 0 {
		t.Fatalf("recorded %+v", row)
	}
	setKinds(t, e, stripeOff(guardrails.ActionAudit))
	if row = record("use " + kindOff); !slices.Equal(row.GuardrailUnchecked, []string{"STRIPE_KEY"}) || row.RedactedCount != 0 {
		t.Fatalf("recorded %+v", row)
	}
	setKinds(t, e, guardrails.DefaultPolicy())
	if row = record("hi"); row.GuardrailAction != "redact_restore" || row.GuardrailUnchecked != nil {
		t.Fatalf("default policy recorded %+v", row)
	}
}

func putGuardrails(t *testing.T, e *env, user, body string, status int) guardrailPolicyResponse {
	t.Helper()
	w := limitsRequest(t, e, "PUT", "/admin/api/guardrails", user, "", body, status)
	var out guardrailPolicyResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func ruleOf(t *testing.T, p guardrailPolicyResponse, category string) guardrailRule {
	t.Helper()
	i := slices.IndexFunc(p.Rules, func(r guardrailRule) bool { return r.Category == category })
	if i < 0 {
		t.Fatalf("no rule %s", category)
	}
	return p.Rules[i]
}

func TestGuardrailKindsAPI(t *testing.T) {
	e, _ := kindsEnv(t)
	for name, body := range map[string]string{
		"unknown kind":             `{"action":"block","off_kinds":["NEW_KIND"]}`,
		"Tollarch key":             `{"action":"block","off_kinds":["TOLLARCH_KEY"]}`,
		"Tollarch key while off":   `{"action":"off","off_kinds":["TOLLARCH_KEY"]}`,
		"Tollarch key by the flag": `{"action":"block","enable_secrets":false}`,
	} {
		w := limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", body, http.StatusBadRequest)
		if _, rev := e.g.GuardrailPolicy(); rev != 0 || !strings.Contains(w.Body.String(), "off_kinds") {
			t.Errorf("%s: revision %d %s", name, rev, w.Body)
		}
	}
	got := putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["STRIPE_KEY","AI_KEY","STRIPE_KEY"]}`, http.StatusOK)
	if !slices.Equal(got.OffKinds, []string{"AI_KEY", "STRIPE_KEY"}) || ruleOf(t, got, "STRIPE_KEY").Checked || !ruleOf(t, got, "GITHUB_TOKEN").Checked {
		t.Fatalf("saved %+v", got)
	}
	if r := ruleOf(t, got, "TOLLARCH_KEY"); r.CanTurnOff || !r.Checked {
		t.Fatalf("Tollarch key %+v", r)
	}
	// A client that does not know off_kinds keeps the choice.
	if got = putGuardrails(t, e, "alice", `{"action":"audit","enable_secrets":true}`, http.StatusOK); len(got.OffKinds) != 2 {
		t.Fatalf("lost the choice: %+v", got)
	}
	// So does turning the guardrail off and on, also the way older consoles do.
	putGuardrails(t, e, "alice", `{"action":"off","enable_secrets":false}`, http.StatusOK)
	if got = putGuardrails(t, e, "alice", `{"action":"block"}`, http.StatusOK); len(got.OffKinds) != 2 || !ruleOf(t, got, "TOLLARCH_KEY").Checked {
		t.Fatalf("after off and on: %+v", got)
	}
	if got = putGuardrails(t, e, "alice", `{"action":"block","off_kinds":[]}`, http.StatusOK); len(got.OffKinds) != 0 || !ruleOf(t, got, "STRIPE_KEY").Checked {
		t.Fatalf("not turned on again: %+v", got)
	}

	// The trial uses the choice it is given and changes nothing.
	dry := func(policy string, status int) string {
		text := fmt.Sprintf(`{"text":"%s %s","policy":%s}`, kindOff, kindOn, policy)
		return limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", text, status).Body.String()
	}
	if out := dry(`{"action":"redact_restore","off_kinds":["STRIPE_KEY"]}`, http.StatusOK); !strings.Contains(out, kindOff) || strings.Contains(out, kindOn) || !strings.Contains(out, `"count": 1`) {
		t.Fatalf("trial %s", out)
	}
	dry(`{"off_kinds":["TOLLARCH_KEY"]}`, http.StatusBadRequest)
	if p, _ := e.g.GuardrailPolicy(); len(p.OffKinds) != 0 {
		t.Fatal("the trial changed the policy")
	}
}

func TestGuardrailHistoryNamesEachKind(t *testing.T) {
	e, _ := kindsEnv(t)
	last := func() (map[string]string, access.AuditEvent) {
		t.Helper()
		events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: guardrailsAuditAction})
		if err != nil || len(events) == 0 {
			t.Fatalf("%v %v", events, err)
		}
		kinds := map[string]string{}
		for _, c := range events[0].Changes {
			if c.Field == guardrailKindField {
				kinds[c.Subject] = c.From + ">" + c.To
			}
		}
		return kinds, events[0]
	}
	got := putGuardrails(t, e, "alice", `{"action":"redact_restore","enable_pii":true,"off_kinds":["STRIPE_KEY","CN_ID","CN_PHONE","BANK_CARD","INTL_PHONE","US_PHONE","US_SSN","IBAN"]}`, http.StatusOK)
	kinds, ev := last()
	if !slices.Equal(ev.ChangedFields, []string{guardrailKindField}) {
		t.Fatalf("a kind is named twice: %v", ev.ChangedFields)
	}
	if len(kinds) != 2 || kinds["STRIPE_KEY"] != "true>false" || kinds["EMAIL"] != "false>true" || ev.Actor != "alice" {
		t.Fatalf("%s: %v", ev.Actor, kinds)
	}
	if r := ruleOf(t, got, "STRIPE_KEY"); r.TurnedOffBy == "" || r.TurnedOffAt == nil || !r.TurnedOffAt.Equal(ev.CreatedAt) {
		t.Fatalf("who turned it off: %+v", r)
	}
	if r := ruleOf(t, got, "CN_ID"); r.TurnedOffBy != "" {
		t.Fatalf("nobody turned this kind off: %+v", r)
	}
	// Turning everything off is one change of the mode, not of the kinds.
	putGuardrails(t, e, "alice", `{"action":"off","enable_secrets":false}`, http.StatusOK)
	if _, ev = last(); !slices.Equal(ev.ChangedFields, []string{"guardrail_action"}) {
		t.Fatalf("turned off: %v", ev.ChangedFields)
	}
	// Nor is turning it on again, from what an older console left.
	putGuardrails(t, e, "alice", `{"action":"block"}`, http.StatusOK)
	if _, ev = last(); !slices.Equal(ev.ChangedFields, []string{"guardrail_action"}) {
		t.Fatalf("turned on: %v", ev.ChangedFields)
	}
	got = putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["CN_ID","CN_PHONE","BANK_CARD","INTL_PHONE","US_PHONE","US_SSN","IBAN"]}`, http.StatusOK)
	if kinds, _ = last(); len(kinds) != 1 || kinds["STRIPE_KEY"] != "false>true" {
		t.Fatalf("turned on again: %v", kinds)
	}
	putGuardrails(t, e, "alice", `{"action":"block","enable_pii":false}`, http.StatusOK)
	if kinds, ev = last(); len(kinds) != 1 || kinds["EMAIL"] != "true>false" || slices.Contains(ev.ChangedFields, "enable_pii") {
		t.Fatalf("last personal kind: %v %v", kinds, ev.ChangedFields)
	}
	// No kind changes when all of them are off anyway, so the flag stays.
	putGuardrails(t, e, "alice", `{"action":"block","enable_pii":true,"off_kinds":["EMAIL","CN_ID","CN_PHONE","BANK_CARD","INTL_PHONE","US_PHONE","US_SSN","IBAN"]}`, http.StatusOK)
	if kinds, ev = last(); len(kinds) != 0 || !slices.Contains(ev.ChangedFields, "enable_pii") {
		t.Fatalf("uncovered change: %v %v", kinds, ev.ChangedFields)
	}
	if r := ruleOf(t, got, "STRIPE_KEY"); r.TurnedOffBy != "" {
		t.Fatalf("still says who turned it off: %+v", r)
	}
}

// saveOldPolicy stores doc without any check, as an earlier version left it.
func saveOldPolicy(t *testing.T, e *env, doc string) {
	t.Helper()
	if _, err := e.g.configRepo().UpdateSetting(context.Background(), guardrailsSettingKind, guardrailsSettingTarget, func(rev int64, _ func(any) error) (int64, any, access.AuditEvent, error) {
		return rev, json.RawMessage(doc), access.AuditEvent{Action: guardrailsAuditAction, TargetKind: guardrailsSettingKind, TargetID: guardrailsSettingTarget, Actor: "test"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	e.g.refreshGuardrailsFromStore(context.Background())
}

// Policies as earlier versions stored them, read from the store.
func TestGuardrailOldSavedPolicies(t *testing.T) {
	e, sent := kindsEnv(t)
	save := func(doc string) { t.Helper(); saveOldPolicy(t, e, doc) }
	const text = guardedEmail + " "
	for _, tc := range []struct {
		doc                   string
		refused, email, token bool // what reaches the provider
	}{
		{`{"action":"block","enable_secrets":true,"enable_pii":false,"exempt_private_channel":true}`, true, false, false},
		{`{"action":"redact_only","enable_secrets":true,"enable_pii":false,"exempt_private_channel":true}`, false, true, false},
		{`{"action":"redact_only","enable_secrets":false,"enable_pii":true,"exempt_private_channel":true}`, false, false, true},
		{`{"action":"redact_only","enable_secrets":true,"enable_pii":true,"exempt_private_channel":true}`, false, false, false},
		{`{"action":"off","enable_secrets":false,"enable_pii":false,"exempt_private_channel":true}`, false, true, true},
		// A field that is not there was always off.
		{`{"action":"redact_only"}`, false, true, true},
		{`{"action":"redact_only","enable_pii":true}`, false, false, true},
		{`{"action":"redact_only","enable_secrets":true}`, false, true, false},
		// Written by a later version: an unknown kind is ignored, the rest holds.
		{`{"action":"redact_only","enable_secrets":true,"enable_pii":true,"off_kinds":["LATER_KIND","TOLLARCH_KEY","EMAIL"]}`, false, true, false},
	} {
		save(tc.doc)
		w := kindsCall(e, chatAPI, "on-openai-chat", text+kindOn, false)
		body := sent()
		if tc.refused != (w.Code == http.StatusBadRequest) || tc.refused != (body == "") || tc.email != strings.Contains(body, guardedEmail) || tc.token != strings.Contains(body, kindOn) {
			t.Errorf("%s: HTTP %d sent=%s", tc.doc, w.Code, body)
		}
	}
	// A change reads the same policy: what is not there is off, not the default.
	save(`{"action":"redact_only"}`)
	if got := putGuardrails(t, e, "alice", `{"action":"audit"}`, http.StatusOK); got.EnableSecrets || got.EnablePII || got.ExemptPrivateChannel {
		t.Fatalf("a change filled in fields: %+v", got)
	}
	// A policy that never checked keys can still be saved as it is.
	save(`{"action":"audit","enable_secrets":false,"enable_pii":true,"exempt_private_channel":true}`)
	if got := putGuardrails(t, e, "alice", `{"action":"block","enable_secrets":false,"enable_pii":true}`, http.StatusOK); ruleOf(t, got, "TOLLARCH_KEY").Checked || !ruleOf(t, got, "EMAIL").Checked {
		t.Fatalf("old policy changed its meaning: %+v", got)
	}
	putGuardrails(t, e, "alice", `{"action":"off"}`, http.StatusOK)
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: guardrailsAuditAction, Limit: 1})
	if err != nil || len(events) != 1 || slices.Contains(events[0].ChangedFields, guardrailKindField) {
		t.Fatalf("turning the guardrail off named kinds: %+v %v", events, err)
	}
}

// One rule for every way to change or try a policy.
func TestTollarchKeyRuleHoldsForEveryCaller(t *testing.T) {
	e, _ := kindsEnv(t)
	noKeys := guardrails.Policy{Action: guardrails.ActionBlock, EnablePII: true}
	if _, err := e.g.SetGuardrailPolicy(noKeys); !errors.Is(err, guardrails.ErrRequiredKind) {
		t.Fatalf("SetGuardrailPolicy: %v", err)
	}
	const body = `{"text":"hi","policy":{"action":"block","enable_secrets":false,"enable_pii":true}}`
	limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", body, http.StatusBadRequest)
	limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", `{"action":"block","enable_secrets":false}`, http.StatusBadRequest)
	if _, rev := e.g.GuardrailPolicy(); rev != 0 {
		t.Fatalf("a refused policy was saved as revision %d", rev)
	}
	// Without a store the same rule holds.
	bare := &Gateway{}
	bare.initGuardrails()
	if _, err := bare.SetGuardrailPolicy(noKeys); !errors.Is(err, guardrails.ErrRequiredKind) {
		t.Fatalf("without a store: %v", err)
	}
	// A policy from an earlier version can be tried and saved as it is.
	saveOldPolicy(t, e, `{"action":"audit","enable_secrets":false,"enable_pii":true}`)
	limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", body, http.StatusOK)
	setKinds(t, e, noKeys)
}

// Token counting never looked at enable_secrets. Only a kind that is off passes.
func TestTokenCountingWithAnOldPolicyWithoutKeys(t *testing.T) {
	e, sent := kindsEnv(t)
	count := func(key string) *httptest.ResponseRecorder {
		return pinCall(e, "kb", "/v1/messages/count_tokens", `{"model":"on-anthropic","messages":[{"role":"user","content":"use `+key+`"}]}`, nil)
	}
	for _, action := range []string{"audit", "off"} {
		saveOldPolicy(t, e, `{"action":"`+action+`","enable_secrets":false,"enable_pii":true}`)
		readActionable(t, count(kindOn), http.StatusBadRequest, "secret_detected")
		readActionable(t, count(kindOff), http.StatusBadRequest, "secret_detected")
		saveOldPolicy(t, e, `{"action":"`+action+`","enable_secrets":false,"enable_pii":true,"off_kinds":["STRIPE_KEY"]}`)
		if w := count(kindOff); w.Code != http.StatusOK || !strings.Contains(sent(), kindOff) {
			t.Fatalf("%s: HTTP %d %s", action, w.Code, w.Body)
		}
	}
}

func TestGuardrailChangeUsesRouterClock(t *testing.T) {
	e, _ := kindsEnv(t)
	check := func(p guardrailPolicyResponse, kind string, want time.Time) {
		t.Helper()
		// Check the UTC representation as well as the instant.
		if at := ruleOf(t, p, kind).TurnedOffAt; at == nil || *at != want.UTC() {
			t.Errorf("%s turned off at %v, want %v", kind, at, want.UTC())
		}
	}
	first := time.Date(2031, time.January, 1, 1, 2, 3, 456000000, time.FixedZone("UTC+8", 8*60*60))
	e.g.SetRouterClock(func() time.Time { return first })
	got := putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["STRIPE_KEY"],"revision":0}`, http.StatusOK)
	check(got, "STRIPE_KEY", first)

	second := first.Add(time.Hour)
	e.g.SetRouterClock(func() time.Time { return second })
	putGuardrails(t, e, "alice", `{"action":"off","revision":0}`, http.StatusConflict)
	got = putGuardrails(t, e, "alice", `{"action":"audit","off_kinds":["STRIPE_KEY","AI_KEY"],"revision":1}`, http.StatusOK)
	check(got, "STRIPE_KEY", first)
	check(got, "AI_KEY", second)
	e.g.initGuardrails()
	e.g.refreshGuardrailsFromStore(t.Context())
	saved := getGuardrails(t, e)
	check(saved, "STRIPE_KEY", first)
	check(saved, "AI_KEY", second)

	w := limitsResponse(e, "GET", "/admin/api/audit?kind=config&action="+guardrailsAuditAction, "alice", "", "")
	if w.Code != http.StatusOK {
		t.Fatalf("guardrail history: HTTP %d", w.Code)
	}
	var history struct{ Events []access.AuditEvent }
	if err := json.Unmarshal(w.Body.Bytes(), &history); err != nil || len(history.Events) != 2 {
		t.Fatalf("got %d guardrail changes, want two successful writes: %v", len(history.Events), err)
	}
	for i, want := range []time.Time{second.UTC(), first.UTC()} {
		if ev := history.Events[i]; ev.RequestID == "" || ev.Actor != "alice" || ev.CreatedAt != want {
			t.Errorf("change %q by %s at %v, want a request by alice at %v", ev.RequestID, ev.Actor, ev.CreatedAt, want)
		}
	}
}

func TestWhoTurnedAKindOff(t *testing.T) {
	e, _ := kindsEnv(t)
	putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["STRIPE_KEY"]}`, http.StatusOK)
	// Later changes of other settings keep who and when, also after a restart.
	putGuardrails(t, e, "alice", `{"action":"audit","off_kinds":["AI_KEY","STRIPE_KEY"]}`, http.StatusOK)
	first := e.g.guardrails.turnedOff["STRIPE_KEY"].At
	if first.IsZero() || !first.Before(e.g.guardrails.turnedOff["AI_KEY"].At) {
		t.Fatalf("turned off at %v", e.g.guardrails.turnedOff)
	}
	e.g.initGuardrails()
	e.g.refreshGuardrailsFromStore(context.Background())
	get := func() guardrailPolicyResponse {
		t.Helper()
		var out guardrailPolicyResponse
		w := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", http.StatusOK)
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if r := ruleOf(t, get(), "STRIPE_KEY"); r.TurnedOffBy == "" || r.TurnedOffAt == nil || !r.TurnedOffAt.Equal(first) {
		t.Fatalf("lost who turned it off: %+v", r)
	}
	// The page needs the policy only, however long the history is.
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`ALTER TABLE audit_events RENAME TO audit_events_away`); err != nil {
		t.Fatal(err)
	}
	if r := ruleOf(t, get(), "STRIPE_KEY"); r.TurnedOffBy == "" {
		t.Fatalf("reads the change history: %+v", r)
	}
}

// A stored policy that could not be read, or cannot be used, is not known. No
// answer shows the one in memory instead, which stays in force.
func TestUnknownGuardrailPolicyIsNotShown(t *testing.T) {
	e, _ := kindsEnv(t)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(prev)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := e.g.Access.SQLiteStore().DB().Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	ask := func(status int) {
		t.Helper()
		for range 2 {
			w := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", status)
			dry := limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", `{"text":"hi"}`, status)
			if status != http.StatusOK && (strings.Contains(w.Body.String(), "rules") || strings.Contains(dry.Body.String(), "preview")) {
				t.Fatalf("shows a policy that is not known: %s %s", w.Body, dry.Body)
			}
		}
	}
	const away, back = `ALTER TABLE quota_settings RENAME TO away`, `ALTER TABLE away RENAME TO quota_settings`
	const write = `UPDATE quota_settings SET value=?, revision=revision+1 WHERE kind='guardrails_policy'`
	const valid = `{"action":"block","enable_secrets":true,"off_kinds":["STRIPE_KEY"]}`
	unusable := []string{`{"action":"later-mode","enable_secrets":true}`, `{"action":"block","enable_secrets":true,"custom_patterns":["fixture-(content"]}`,
		`{"action":"block","enable_secrets":"fixture-content"}`, `{"action":"block",fixture-content`}
	for _, restarted := range []bool{false, true} {
		for i, doc := range append([]string{""}, unusable...) {
			putGuardrails(t, e, "alice", valid, http.StatusOK)
			ask(http.StatusOK)
			want := guardrails.ActionBlock
			logs.Reset()
			if doc == "" {
				exec(away)
			} else {
				exec(write, doc)
			}
			if restarted {
				e.g.initGuardrails()
				e.g.guardrails.loadedStore, e.g.guardrails.changedStore, e.g.guardrails.loadedValid, e.g.guardrails.problem, e.g.guardrails.problemRev = nil, nil, false, "", 0
			}
			e.g.refreshGuardrailsFromStore(context.Background())
			e.g.refreshGuardrailsFromStore(context.Background())
			ask(http.StatusServiceUnavailable)
			if restarted {
				if got := e.g.EgressGuard(); got != nil {
					t.Errorf("%d restarted=true: expected nil EgressGuard (fail closed), got %+v", i, got.Policy())
				}
				if alert := e.g.GuardrailAlert(context.Background()); alert == nil || alert.Enforced != "blocked" {
					t.Errorf("%d restarted=true: expected blocked alert, got %+v", i, alert)
				}
			} else if got := e.g.EgressGuard().Policy(); got.Action != want || !got.EnableSecrets {
				t.Errorf("%d restarted=false: in force %+v", i, got)
			}
			if n := strings.Count(logs.String(), "guardrail policy"); n != 1 || strings.Contains(logs.String(), "fixture") {
				t.Errorf("%d restarted=%t: logged %d times: %s", i, restarted, n, &logs)
			}
			if doc == "" {
				exec(back)
				ask(http.StatusOK) // the next request reads it
			} else {
				exec(write, valid)
				e.g.refreshGuardrailsFromStore(context.Background())
				ask(http.StatusOK)
			}
		}
	}
	// A change that makes the policy valid again is a known policy at once. What
	// was not in force does not end the check for Tollarch keys.
	saveOldPolicy(t, e, `{"action":"later-mode","enable_secrets":false,"enable_pii":true}`)
	ask(http.StatusServiceUnavailable)
	if got := putGuardrails(t, e, "alice", `{"action":"block"}`, http.StatusOK); !got.EnablePII || !ruleOf(t, got, "TOLLARCH_KEY").Checked {
		t.Fatalf("saved %+v", got)
	}
	ask(http.StatusOK)
	// So is one that was saved after a failed read.
	exec(away)
	e.g.refreshGuardrailsFromStore(context.Background())
	exec(back)
	putGuardrails(t, e, "alice", valid, http.StatusOK)
	if e.g.guardrails.problem != "" {
		t.Fatal("a saved policy counts as not read")
	}
}

// A field that a request leaves out keeps its stored value, not the one that
// this replica read some time ago.
func TestPartialGuardrailChangeUsesTheStoredPolicy(t *testing.T) {
	e, _ := kindsEnv(t)
	putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["AI_KEY"]}`, http.StatusOK)
	// Another replica writes. This one has not noticed yet.
	if _, err := e.g.configRepo().UpdateSetting(context.Background(), guardrailsSettingKind, guardrailsSettingTarget, func(rev int64, _ func(any) error) (int64, any, access.AuditEvent, error) {
		return rev, stripeOff(guardrails.ActionBlock), access.AuditEvent{Action: guardrailsAuditAction, TargetKind: guardrailsSettingKind, TargetID: guardrailsSettingTarget, Actor: "bob"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := putGuardrails(t, e, "alice", `{"action":"audit"}`, http.StatusOK); !slices.Equal(got.OffKinds, []string{"STRIPE_KEY"}) {
		t.Fatalf("old kinds came back: %v", got.OffKinds)
	}
	// Two changes at once both last.
	for range 20 {
		putGuardrails(t, e, "alice", `{"action":"block","off_kinds":[]}`, http.StatusOK)
		var wg sync.WaitGroup
		for _, body := range []string{`{"action":"block","off_kinds":["STRIPE_KEY"]}`, `{"action":"block","enable_pii":true}`, `{"action":"block","exempt_private_channel":false}`} {
			wg.Go(func() { limitsResponse(e, "PUT", "/admin/api/guardrails", "alice", "", body) })
		}
		wg.Wait()
		var stored guardrails.Policy
		rev, err := e.g.configRepo().ReadSetting(context.Background(), guardrailsSettingKind, guardrailsSettingTarget, &stored)
		inForce, inForceRev := e.g.GuardrailPolicy()
		if err != nil || !stored.EnablePII || stored.ExemptPrivateChannel || !slices.Equal(stored.OffKinds, []string{"STRIPE_KEY"}) {
			t.Fatalf("a change was lost: %+v %v", stored, err)
		}
		if inForceRev != rev || !reflect.DeepEqual(inForce, stored) {
			t.Fatalf("revision %d in force, %d stored: %+v", inForceRev, rev, inForce)
		}
		putGuardrails(t, e, "alice", `{"action":"block","enable_pii":false,"exempt_private_channel":true}`, http.StatusOK)
	}
}

// A slow write or read that finishes late does not replace a newer policy.
func TestGuardrailRevisionNeverGoesBack(t *testing.T) {
	e, _ := kindsEnv(t)
	putGuardrails(t, e, "alice", `{"action":"block"}`, http.StatusOK)
	got := putGuardrails(t, e, "alice", `{"action":"block","off_kinds":["STRIPE_KEY"]}`, http.StatusOK)
	store := e.g.configRepo()
	late := func(from access.ConfigRepository) (guardrails.Policy, int64) {
		e.g.guardrails.mu.Lock()
		err := e.g.activateGuardrailsLocked(from, savedGuardrailPolicy{Policy: guardrails.DefaultPolicy()}, got.Revision-1)
		p, rev := e.g.guardrails.guard.Policy(), e.g.guardrails.revision
		e.g.guardrails.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		return p, rev
	}
	if p, rev := late(store); rev != got.Revision || p.Action != guardrails.ActionBlock || len(p.OffKinds) != 1 {
		t.Fatalf("revision %d replaced %d: %+v", rev, got.Revision, p)
	}
}

// The note about kinds that were off is not a result, whatever a kind is called.
func TestUncheckedNoteIsNotAResult(t *testing.T) {
	row := meter.Row{Attempts: []meter.Attempt{{Warnings: []string{"guardrail:audit:0", guardrailUnchecked + "5:KIND=2"}}}}
	if action, count, matches := extractRowGuardrail(row); action != "audit" || count != 0 || matches != nil {
		t.Fatalf("read as a result: %s %d %v", action, count, matches)
	}
	if items := attemptAdjustments(row.Attempts[0].Warnings); len(items) != 0 {
		t.Fatalf("read as an adjustment: %+v", items)
	}
}

func TestGuardrailSQLiteCountTokensRetryTightening(t *testing.T) {
	testCountTokensRetryTightening(t, func(t *testing.T) (*env, *env) {
		e := alertReplica(t, filepath.Join(t.TempDir(), "count-retry.db"), RoleAll)
		return e, e
	})
}

func testCountTokensRetryTightening(t *testing.T, setupGateways func(*testing.T) (admin, caller *env)) {
	t.Helper()
	const old = `{"action":"audit","enable_secrets":false,"off_kinds":["STRIPE_KEY"]}`
	const tightened = `{"action":"audit","enable_secrets":false,"off_kinds":[]}`
	for _, tc := range []struct {
		protocol modelAPI
		path     string
		body     string
		reply    string
	}{
		{messagesAPI, "/v1/messages/count_tokens", fmt.Sprintf(`{"model":"pool","messages":[{"role":"user","content":%q}]}`, kindOff), `{"input_tokens":11}`},
		{geminiAPI, "/v1beta/models/pool:countTokens", fmt.Sprintf(`{"contents":[{"role":"user","parts":[{"text":%q}]}]}`, kindOff), `{"totalTokens":11}`},
	} {
		t.Run(string(tc.protocol), func(t *testing.T) {
			admin, caller := setupGateways(t)
			saveOldPolicy(t, admin, old)
			_, first := addPoolDeployment(t, admin, "count-primary", tc.protocol, 20, func(w http.ResponseWriter, _ *http.Request) {
				// Save the new policy before the 429 lets the caller retry.
				got := limitsResponse(admin, "PUT", "/admin/api/guardrails", "alice", "", tightened)
				if got.Code != http.StatusOK {
					t.Errorf("tighten policy: HTTP %d", got.Code)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Retry-After", "7")
				w.WriteHeader(http.StatusTooManyRequests)
				fmt.Fprint(w, `{"error":{"message":"rate limited"}}`)
			})
			_, second := addPoolDeployment(t, admin, "count-standby", tc.protocol, 1, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, tc.reply)
			})
			if caller != admin {
				if err := caller.g.LoadChannels(); err != nil {
					t.Fatal(err)
				}
			}

			got := limitsResponse(caller, "POST", tc.path, "", "kb", tc.body)
			if first.Load() != 1 || second.Load() != 0 {
				t.Fatalf("after tightening: primary calls=%d, standby calls=%d; want primary=1, standby=0", first.Load(), second.Load())
			}
			readActionable(t, got, http.StatusBadRequest, "secret_detected")
			checkRetryHeaders(t, got, "false", "")
		})
	}
}

func TestGuardrailChangeDuringClockReplacement(t *testing.T) {
	g := &Gateway{}
	g.initGuardrails()
	before := time.Date(2031, 1, 1, 1, 0, 0, 0, time.UTC)
	after := before.Add(time.Hour)
	g.SetRouterClock(func() time.Time { return before })
	// Neither operation waits for the other. The race detector checks that
	// the policy update takes a synchronized snapshot of the clock.
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.SetRouterClock(func() time.Time { return after })
	}()
	rev, err := g.SetGuardrailPolicy(stripeOff(guardrails.ActionBlock))
	<-done
	if err != nil || rev != 1 {
		t.Fatalf("change with concurrent clock update: revision %d, error %v", rev, err)
	}
	if at := g.guardrails.turnedOff["STRIPE_KEY"].At; at != before && at != after {
		t.Errorf("change at %v, want %v or %v", at, before, after)
	}
}
