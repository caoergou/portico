package guardrails

import "slices"

// RuleInfo names one kind of content the policy can look for. It never carries
// pattern text.
type RuleInfo struct {
	Category string `json:"category"`
	Personal bool   `json:"personal,omitempty"`
	Group    string `json:"group,omitempty"`
	Checked  bool   `json:"checked"`
	// Selected is the choice itself. It holds while the guardrail is off.
	Selected   bool `json:"selected"`
	CanTurnOff bool `json:"can_turn_off"`
}

// tollarchKey is always checked: no provider has a use for a gateway key.
const tollarchKey = "TOLLARCH_KEY"

// 个人信息在控制台按数据类型归为四个分组，由后端下发，避免前端维护独立映射（INV-13）。
const (
	GroupEmail       = "email"
	GroupPhone       = "phone"
	GroupIDNumber    = "id_number"
	GroupBankAccount = "bank_account"
)

// CurrentKindsVersion 标记内置个人信息类别的代次：1（或缺失的 0）仅含原有四类，2 新增国际/北美电话、美国 SSN 与 IBAN。
// 后续新增内置个人信息类别时，必须将新类别的 since 设为 CurrentKindsVersion+1 并同步递增本常量，不得改写旧代次类别。
const CurrentKindsVersion = 2

type personalKind struct {
	category string
	group    string
	since    int
}

var personalKinds = []personalKind{
	{email.category, GroupEmail, 1},
	{"CN_PHONE", GroupPhone, 1},
	{"INTL_PHONE", GroupPhone, 2},
	{"US_PHONE", GroupPhone, 2},
	{"CN_ID", GroupIDNumber, 1},
	{"US_SSN", GroupIDNumber, 2},
	{"BANK_CARD", GroupBankAccount, 1},
	{"IBAN", GroupBankAccount, 2},
}

var personalCategories = func() []string {
	out := make([]string, len(personalKinds))
	for i, k := range personalKinds {
		out[i] = k.category
	}
	return out
}()

// PersonalKindsSince 返回在 version 之后新增的内置个人信息类别；0 按初始代次 1 处理。
func PersonalKindsSince(version int) []string {
	if version < 1 {
		version = 1
	}
	var out []string
	for _, k := range personalKinds {
		if k.since > version {
			out = append(out, k.category)
		}
	}
	return out
}

// offKinds is the one place that decides which kinds a scan leaves out. Rules
// of an off kind never run, so a text they share with another kind stays
// covered by the other one.
type offKinds map[string]bool

func (off offKinds) findSecrets(text string, hits []span) []span {
	for _, r := range secrets {
		if !off[r.category] {
			hits = r.find(text, hits)
		}
	}
	return hits
}

// off ignores a kind that must stay on, whatever the policy says.
func (p Policy) off() offKinds {
	out := offKinds{}
	for _, kind := range p.OffKinds {
		if CanTurnOff(kind) {
			out[kind] = true
		}
	}
	return out
}

// CanTurnOff reports whether category is a built-in kind that may be off.
func CanTurnOff(category string) bool {
	return category != tollarchKey && (slices.Contains(personalCategories, category) ||
		slices.ContainsFunc(secrets, func(r rule) bool { return r.category == category }))
}

// SecretScanner looks for the kinds of keys that the policy has not turned off.
// Whether to scan at all is up to the caller.
func (p Policy) SecretScanner() Scanner { return Scanner{off: p.off()} }

// Rules lists every built-in kind, checked or not, and custom patterns when set.
func (p Policy) Rules() []RuleInfo {
	on, off := p.Action != ActionOff, p.off()
	var out []RuleInfo
	add := func(category, group string, personal, enabled bool) {
		selected := enabled && !off[category]
		out = append(out, RuleInfo{Category: category, Personal: personal, Group: group, Checked: on && selected, Selected: selected, CanTurnOff: CanTurnOff(category)})
	}
	for _, r := range secrets {
		if !slices.ContainsFunc(out, func(have RuleInfo) bool { return have.Category == r.category }) {
			// A policy saved as off used to clear EnableSecrets too. That says
			// nothing about the kinds to check once it is on again.
			add(r.category, "", false, p.EnableSecrets || !on)
		}
	}
	for _, k := range personalKinds {
		add(k.category, k.group, true, p.EnablePII)
	}
	if len(p.CustomPatterns) > 0 {
		add("CUSTOM", "", false, true)
	}
	return out
}

// Checks reports whether the policy looks for anything at all.
func (p Policy) Checks() bool {
	return slices.ContainsFunc(p.Rules(), func(r RuleInfo) bool { return r.Checked })
}

// Unchecked lists the kinds a request is not checked for. Personal data is
// left out while all of it is off, which is the default.
func (p Policy) Unchecked() []string {
	var out []string
	for _, r := range p.Rules() {
		if !r.Checked && (!r.Personal || p.EnablePII) {
			out = append(out, r.Category)
		}
	}
	return out
}
