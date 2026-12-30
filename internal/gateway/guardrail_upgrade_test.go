package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/guardrails"
)

func getGuardrails(t *testing.T, e *env) guardrailPolicyResponse {
	t.Helper()
	w := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", http.StatusOK)
	var out guardrailPolicyResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func dryRunGuardrails(t *testing.T, e *env, body string) struct {
	Count             int      `json:"count"`
	MatchedCategories []string `json:"matched_categories"`
	Preview           string   `json:"preview"`
	Blocked           bool     `json:"blocked"`
} {
	t.Helper()
	w := limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", body, http.StatusOK)
	var out struct {
		Count             int      `json:"count"`
		MatchedCategories []string `json:"matched_categories"`
		Preview           string   `json:"preview"`
		Blocked           bool     `json:"blocked"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// 升级前已开启个人信息的旧策略：读取时不写库，只检查旧有四类，dry-run 与部分 PUT 均保持新增四类关闭。
func TestGuardrailUpgradePreservesPreUpgradePolicyWithPIIOn(t *testing.T) {
	e, sent := kindsEnv(t)
	const preUpgrade = `{"action":"block","enable_secrets":true,"enable_pii":true,"exempt_private_channel":true}`
	saveOldPolicy(t, e, preUpgrade)

	// 读取不得触发写库（适合 PostgreSQL 多副本共读同一条策略）。
	var storedRaw json.RawMessage
	revBefore, err := e.g.configRepo().ReadSetting(context.Background(), guardrailsSettingKind, guardrailsSettingTarget, &storedRaw)
	if err != nil {
		t.Fatal(err)
	}
	got := getGuardrails(t, e)
	wantNewOff := []string{"IBAN", "INTL_PHONE", "US_PHONE", "US_SSN"}
	if !slices.Equal(got.OffKinds, wantNewOff) {
		t.Fatalf("GET off_kinds = %v, want %v", got.OffKinds, wantNewOff)
	}
	var storedAfter json.RawMessage
	revAfter, err := e.g.configRepo().ReadSetting(context.Background(), guardrailsSettingKind, guardrailsSettingTarget, &storedAfter)
	if err != nil || revAfter != revBefore || string(storedAfter) != string(storedRaw) {
		t.Fatalf("read modified stored policy: rev %d->%d raw=%s", revBefore, revAfter, storedAfter)
	}

	// 验证 rules 中的选中状态、分组字段和未记录关闭人。
	for _, cat := range []string{"EMAIL", "CN_PHONE", "CN_ID", "BANK_CARD"} {
		r := ruleOf(t, got, cat)
		if !r.Checked || !r.Selected || r.Group == "" {
			t.Errorf("legacy kind %s: %+v", cat, r)
		}
	}
	for _, cat := range wantNewOff {
		r := ruleOf(t, got, cat)
		if r.Checked || r.Selected || r.TurnedOffBy != "" || r.Group == "" {
			t.Errorf("new kind %s should start off without turned_off_by: %+v", cat, r)
		}
	}

	// 运行时执行：旧四类仍被拦截，新四类原样放行。
	for _, oldText := range []string{"alice@example.com", "13900000000", "11000020000229018X", "4111 1111 1111 1111"} {
		if code := sendChatText(e, oldText); code != http.StatusBadRequest || sent() != "" {
			t.Errorf("legacy sample %q: HTTP %d", oldText, code)
		}
	}
	for _, newText := range []string{"+44 20 7946 0958", "(415) 555-0123", "123-45-6789", "DE89 3704 0044 0532 0130 00"} {
		if code := sendChatText(e, newText); code != http.StatusOK || !strings.Contains(sent(), newText) {
			t.Errorf("new sample %q should pass on pre-upgrade policy: HTTP %d", newText, code)
		}
	}

	// dry-run 同样沿用升级规则：不传 policy 或部分覆盖都保持新四类关闭；显式传 off_kinds:[] 才开启。
	dryAll := dryRunGuardrails(t, e, `{"text":"alice@example.com 123-45-6789 DE89 3704 0044 0532 0130 00"}`)
	if dryAll.Count != 1 || !slices.Equal(dryAll.MatchedCategories, []string{"EMAIL"}) {
		t.Fatalf("dry-run without override = %+v", dryAll)
	}
	dryPartial := dryRunGuardrails(t, e, `{"text":"alice@example.com 123-45-6789","policy":{"action":"redact_restore"}}`)
	if dryPartial.Count != 1 || !slices.Equal(dryPartial.MatchedCategories, []string{"EMAIL"}) {
		t.Fatalf("dry-run partial override = %+v", dryPartial)
	}
	dryOn := dryRunGuardrails(t, e, `{"text":"123-45-6789","policy":{"off_kinds":[]}}`)
	if dryOn.Count != 1 || !slices.Equal(dryOn.MatchedCategories, []string{"US_SSN"}) {
		t.Fatalf("dry-run explicit off_kinds:[] = %+v", dryOn)
	}

	// 部分 PUT 只改 action：新四类写入 off_kinds 且代次升至最新，审计只记 guardrail_action。
	putOut := putGuardrails(t, e, "alice", `{"action":"audit"}`, http.StatusOK)
	if !slices.Equal(putOut.OffKinds, wantNewOff) {
		t.Fatalf("partial PUT off_kinds = %v, want %v", putOut.OffKinds, wantNewOff)
	}
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: guardrailsAuditAction, Limit: 1})
	if err != nil || len(events) != 1 || !slices.Equal(events[0].ChangedFields, []string{"guardrail_action"}) {
		t.Fatalf("partial PUT audit = %+v %v", events, err)
	}
	var savedDoc savedGuardrailPolicy
	if _, err := e.g.configRepo().ReadSetting(context.Background(), guardrailsSettingKind, guardrailsSettingTarget, &savedDoc); err != nil {
		t.Fatal(err)
	}
	if savedDoc.KindsVersion != guardrails.CurrentKindsVersion || !slices.Equal(savedDoc.OffKinds, wantNewOff) {
		t.Fatalf("stored after partial PUT = %+v", savedDoc)
	}

	// 显式清空 off_kinds 后，新四类生效。
	putGuardrails(t, e, "alice", `{"action":"block","off_kinds":[]}`, http.StatusOK)
	for _, newText := range []string{"+44 20 7946 0958", "(415) 555-0123", "123-45-6789", "DE89 3704 0044 0532 0130 00"} {
		if code := sendChatText(e, newText); code != http.StatusBadRequest || sent() != "" {
			t.Errorf("after enabling, %q was not blocked: HTTP %d", newText, code)
		}
	}
}

// 升级前已关闭部分类别的旧策略：保留原有 off_kinds 并叠加新四类。
func TestGuardrailUpgradePreservesPartialOffKinds(t *testing.T) {
	e, sent := kindsEnv(t)
	saveOldPolicy(t, e, `{"action":"redact_restore","enable_secrets":true,"enable_pii":true,"off_kinds":["STRIPE_KEY","CN_PHONE"],"exempt_private_channel":true}`)

	wantOff := []string{"CN_PHONE", "IBAN", "INTL_PHONE", "STRIPE_KEY", "US_PHONE", "US_SSN"}
	got := getGuardrails(t, e)
	if !slices.Equal(got.OffKinds, wantOff) {
		t.Fatalf("off_kinds = %v, want %v", got.OffKinds, wantOff)
	}
	if code := sendChatText(e, "13900000000 123-45-6789"); code != http.StatusOK {
		t.Fatalf("HTTP %d", code)
	}
	if body := sent(); !strings.Contains(body, "13900000000") || !strings.Contains(body, "123-45-6789") {
		t.Fatalf("off kinds were redacted: %s", body)
	}
	if code := sendChatText(e, "alice@example.com"); code != http.StatusOK {
		t.Fatalf("HTTP %d", code)
	}
	if body := sent(); strings.Contains(body, "alice@example.com") || !strings.Contains(body, "TOLLARCH_SECRET_EMAIL") {
		t.Fatalf("EMAIL should still be redacted: %s", body)
	}
	putOut := putGuardrails(t, e, "alice", `{"action":"redact_only"}`, http.StatusOK)
	if !slices.Equal(putOut.OffKinds, wantOff) {
		t.Fatalf("after partial PUT off_kinds = %v, want %v", putOut.OffKinds, wantOff)
	}
}

// 升级前 enable_pii 为 false 的旧策略：升级后开启个人信息时，新四类同步开启（含 dry-run）。
func TestGuardrailUpgradeWithPIIOffTurnsNewKindsOnLater(t *testing.T) {
	e, sent := kindsEnv(t)
	saveOldPolicy(t, e, `{"action":"redact_restore","enable_secrets":true,"enable_pii":false,"exempt_private_channel":true}`)

	got := getGuardrails(t, e)
	if len(got.OffKinds) != 0 {
		t.Fatalf("off_kinds = %v, want empty", got.OffKinds)
	}
	dry := dryRunGuardrails(t, e, `{"text":"+44 20 7946 0958 (415) 555-0123 123-45-6789 DE89 3704 0044 0532 0130 00","policy":{"enable_pii":true}}`)
	wantNew := []string{"IBAN", "INTL_PHONE", "US_PHONE", "US_SSN"}
	if dry.Count != 4 || !slices.Equal(dry.MatchedCategories, wantNew) {
		t.Fatalf("dry-run turning enable_pii on = %+v", dry)
	}

	putOut := putGuardrails(t, e, "alice", `{"action":"redact_restore","enable_pii":true}`, http.StatusOK)
	if len(putOut.OffKinds) != 0 {
		t.Fatalf("enabling PII after upgrade left off_kinds=%v", putOut.OffKinds)
	}
	for _, r := range putOut.Rules {
		if r.Personal && (!r.Checked || !r.Selected) {
			t.Errorf("personal rule %s should be on: %+v", r.Category, r)
		}
	}
	if code := sendChatText(e, "123-45-6789 DE89 3704 0044 0532 0130 00"); code != http.StatusOK {
		t.Fatalf("HTTP %d", code)
	}
	body := sent()
	if strings.Contains(body, "123-45-6789") || strings.Contains(body, "DE89 3704 0044 0532 0130 00") ||
		!strings.Contains(body, "TOLLARCH_SECRET_US_SSN") || !strings.Contains(body, "TOLLARCH_SECRET_IBAN") {
		t.Fatalf("new kinds not redacted after enabling PII: %s", body)
	}
}

// 升级前 enable_pii 为 true 的旧策略，首次写入就会把新四类持久化进 off_kinds 并升代次；
// 无论先关掉 enable_pii 再重开，还是 GET 全量回传再 PUT，新四类都保持关闭直到管理员主动开启。
func TestGuardrailUpgradeDisablePIIThenReenable(t *testing.T) {
	wantNewOff := []string{"IBAN", "INTL_PHONE", "US_PHONE", "US_SSN"}

	t.Run("partial_put_off_then_on", func(t *testing.T) {
		e, _ := kindsEnv(t)
		saveOldPolicy(t, e, `{"action":"block","enable_secrets":true,"enable_pii":true,"exempt_private_channel":true}`)
		putGuardrails(t, e, "alice", `{"action":"block","enable_pii":false}`, http.StatusOK)
		got := putGuardrails(t, e, "alice", `{"action":"block","enable_pii":true}`, http.StatusOK)
		if !slices.Equal(got.OffKinds, wantNewOff) {
			t.Fatalf("off_kinds = %v, want %v", got.OffKinds, wantNewOff)
		}
		for _, cat := range wantNewOff {
			if ruleOf(t, got, cat).Checked {
				t.Errorf("%s should stay off until explicitly enabled", cat)
			}
		}
	})

	t.Run("get_then_put_whole_doc_off_then_on", func(t *testing.T) {
		e, _ := kindsEnv(t)
		saveOldPolicy(t, e, `{"action":"block","enable_secrets":true,"enable_pii":true,"exempt_private_channel":true}`)
		cur := getGuardrails(t, e)
		if !slices.Equal(cur.OffKinds, wantNewOff) {
			t.Fatalf("GET off_kinds = %v, want %v", cur.OffKinds, wantNewOff)
		}
		// 客户端按 GET 结果只改 enable_pii=false 并回传完整 off_kinds。
		putGuardrails(t, e, "alice", `{"action":"block","enable_pii":false,"off_kinds":["IBAN","INTL_PHONE","US_PHONE","US_SSN"]}`, http.StatusOK)
		got := putGuardrails(t, e, "alice", `{"action":"block","enable_pii":true}`, http.StatusOK)
		if !slices.Equal(got.OffKinds, wantNewOff) {
			t.Fatalf("after GET/PUT round-trip off_kinds = %v, want %v", got.OffKinds, wantNewOff)
		}
		for _, cat := range wantNewOff {
			if ruleOf(t, got, cat).Checked {
				t.Errorf("%s should stay off after round-trip", cat)
			}
		}
	})
}

// kinds_version 为内部字段：GET 不返回，PUT 与 dry-run 均以 400 拒绝。
func TestGuardrailKindsVersionIsInternal(t *testing.T) {
	e, _ := kindsEnv(t)
	w := limitsRequest(t, e, "GET", "/admin/api/guardrails", "alice", "", "", http.StatusOK)
	if strings.Contains(w.Body.String(), "kinds_version") {
		t.Fatalf("GET /admin/api/guardrails exposed internal kinds_version: %s", w.Body.String())
	}
	limitsRequest(t, e, "PUT", "/admin/api/guardrails", "alice", "", `{"action":"block","kinds_version":1}`, http.StatusBadRequest)
	limitsRequest(t, e, "POST", "/admin/api/guardrails/dry-run", "alice", "", `{"text":"hi","policy":{"kinds_version":1}}`, http.StatusBadRequest)
}
