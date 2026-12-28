package guardrails

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func checked(p Policy) (out []string) {
	for _, r := range p.Rules() {
		if r.Checked {
			out = append(out, r.Category)
		}
	}
	return out
}

func TestRulesListWhatThePolicyFinds(t *testing.T) {
	p := DefaultPolicy()
	if got := checked(p); !slices.Contains(got, "AI_KEY") || slices.Contains(got, "EMAIL") {
		t.Fatalf("default policy checks %v", got)
	}
	// 清单里的每个个人信息类别都要真能识别。
	p.EnablePII, p.CustomPatterns = true, []string{`ACME-\d{6}`}
	d, err := NewRuleDetector(p)
	if err != nil {
		t.Fatal(err)
	}
	for category, text := range map[string]string{
		"EMAIL": "a@example.com", "CN_PHONE": "13800138000", "INTL_PHONE": "+44 20 7946 0958",
		"US_PHONE": "(415) 555-0123", "CN_ID": "11010519491231002X", "US_SSN": "123-45-6789",
		"BANK_CARD": "4111111111111111", "IBAN": "DE89 3704 0044 0532 0130 00", "CUSTOM": "ACME-123456",
	} {
		if spans := d.Detect(text); len(spans) == 0 || spans[0].Category != category {
			t.Errorf("%s: found %+v", category, spans)
		}
		if !slices.Contains(checked(p), category) {
			t.Errorf("%s is found but not listed", category)
		}
	}
	p.Action = ActionOff
	if got := checked(p); len(got) != 0 || p.Checks() {
		t.Fatalf("turned off, still lists %v", got)
	}
	if (Policy{Action: ActionAudit}).Checks() {
		t.Fatal("a policy without rules checks nothing")
	}
}

func TestRulesReportPersonalGroups(t *testing.T) {
	p := DefaultPolicy()
	p.EnablePII = true
	p.CustomPatterns = []string{`ACME-\d{6}`}
	wantGroup := map[string]string{
		"EMAIL":      GroupEmail,
		"CN_PHONE":   GroupPhone,
		"INTL_PHONE": GroupPhone,
		"US_PHONE":   GroupPhone,
		"CN_ID":      GroupIDNumber,
		"US_SSN":     GroupIDNumber,
		"BANK_CARD":  GroupBankAccount,
		"IBAN":       GroupBankAccount,
	}
	gotPersonal := map[string]string{}
	for _, r := range p.Rules() {
		if r.Personal {
			gotPersonal[r.Category] = r.Group
		} else if r.Group != "" {
			t.Errorf("non-personal rule %s unexpectedly has group %q", r.Category, r.Group)
		}
	}
	if !maps.Equal(gotPersonal, wantGroup) {
		t.Fatalf("personal rule groups = %v, want %v", gotPersonal, wantGroup)
	}
	wantNew := []string{"INTL_PHONE", "US_PHONE", "US_SSN", "IBAN"}
	if got := PersonalKindsSince(0); !slices.Equal(got, wantNew) {
		t.Fatalf("PersonalKindsSince(0) = %v, want %v", got, wantNew)
	}
	if got := PersonalKindsSince(1); !slices.Equal(got, wantNew) {
		t.Fatalf("PersonalKindsSince(1) = %v, want %v", got, wantNew)
	}
	if got := PersonalKindsSince(CurrentKindsVersion); len(got) != 0 {
		t.Fatalf("PersonalKindsSince(current) = %v, want empty", got)
	}
}

// 锁定初始代次（since == 1）恰好只包含原有四类，防止后续新增类别误标代次破坏升级兼容。
func TestPersonalKindsGenerationsPinned(t *testing.T) {
	wantGen1 := []string{"EMAIL", "CN_PHONE", "CN_ID", "BANK_CARD"}
	var gotGen1 []string
	hasCurrent := false
	for _, k := range personalKinds {
		if k.since < 1 || k.since > CurrentKindsVersion {
			t.Errorf("kind %s has invalid since=%d (valid range 1..%d)", k.category, k.since, CurrentKindsVersion)
		}
		if k.since == 1 {
			gotGen1 = append(gotGen1, k.category)
		}
		if k.since == CurrentKindsVersion {
			hasCurrent = true
		}
	}
	if !slices.Equal(gotGen1, wantGen1) {
		t.Fatalf("generation-1 kinds = %v, want %v", gotGen1, wantGen1)
	}
	if !hasCurrent {
		t.Fatalf("no personal kind has since == CurrentKindsVersion (%d)", CurrentKindsVersion)
	}
}

// 读取控制台 guardrail-rules.ts 的格式示例芯片，确认每条非省略号示例都能被对应个人信息检测器识别。
func TestConsolePersonalDataExamplesMatchDetectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "lib", "guardrail-rules.ts"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`(?m)^\s+([A-Z_]+):\s+"([^"]+)"`)
	shapes := map[string]string{}
	for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
		shapes[m[1]] = m[2]
	}
	r, err := NewRedactor(Policy{Action: ActionAudit, EnableSecrets: false, EnablePII: true}, nil)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, cat := range personalCategories {
		val, ok := shapes[cat]
		if !ok {
			t.Fatalf("RULE_SHAPE missing personal category %s", cat)
		}
		for _, chip := range strings.Split(val, "  ") {
			if strings.Contains(chip, "…") {
				t.Logf("skip ellipsis chip %s: %q", cat, chip)
				continue
			}
			checked++
			// 同时验证“作为整段文本（偏移 0）”和“嵌入句中上下文”两种场景，避免行首规则漏检裸值。
			for _, sample := range []struct{ mode, text string }{
				{"whole", chip},
				{"context", "example " + chip + " end"},
			} {
				_, _, res, err := r.Redact("u", []byte(sample.text))
				if err != nil {
					t.Fatalf("%s chip %q (%s): %v", cat, chip, sample.mode, err)
				}
				if res.RedactedCount != 1 || !slices.Equal(res.RuleCategories, []string{cat}) {
					t.Errorf("%s chip %q (%s): got count=%d cats=%v", cat, chip, sample.mode, res.RedactedCount, res.RuleCategories)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no concrete personal data example chips checked")
	}
}

func TestCategoryCountsAddUpToTheTotal(t *testing.T) {
	key, err := DeriveGuardrailKey([]byte("0123456789abcdef0123456789abcdef"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRedactor(DefaultPolicy(), key)
	if err != nil {
		t.Fatal(err)
	}
	ai := "sk-proj-" + strings.Repeat("a1B2", 8)
	text := ai + " postgres://app:pw@db.example.com/app " + strings.Replace(ai, "a", "b", 1) + " " + ai
	body, _ := json.Marshal(map[string]string{"input": text})
	_, _, plain, err1 := r.Redact("u", []byte(text))
	_, _, wire, err2 := r.RedactJSON("u", body)
	want := map[string]int{"AI_KEY": 3, "DATABASE_URL": 1}
	for name, res := range map[string]RedactResult{"text": plain, "json": wire} {
		if err1 != nil || err2 != nil || res.RedactedCount != 4 || !maps.Equal(res.CategoryCounts, want) {
			t.Errorf("%s: %+v %v %v", name, res, err1, err2)
		}
	}
}
