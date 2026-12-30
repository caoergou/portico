package guardrails

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

var kindSamples = map[string]string{
	"PRIVATE_KEY":    "-----BEGIN " + "PRIVATE KEY-----\nfixture\n-----END PRIVATE KEY-----",
	"AWS_ACCESS_KEY": "AKIA" + strings.Repeat("Q", 16),
	"GITHUB_TOKEN":   "ghp_" + strings.Repeat("Q", 36),
	"AI_KEY":         "sk-proj-" + strings.Repeat("a1B2", 8),
	"GOOGLE_KEY":     "AIza" + strings.Repeat("f", 35),
	"SLACK_TOKEN":    "xoxb-" + strings.Repeat("m3", 14),
	"STRIPE_KEY":     "sk_test_" + strings.Repeat("k4", 12),
	"TOLLARCH_KEY":   "tla_" + strings.Repeat("p5", 16),
	"DATABASE_URL":   "postgres://" + "demo:fixture@db/app",
	"EMAIL":          "a@example.com",
	"CN_PHONE":       "139" + strings.Repeat("0", 8),
	"INTL_PHONE":     "+44 20 7946 0958",
	"US_PHONE":       "(415) 555-0123",
	"CN_ID":          "110000" + "20000229" + "018X",
	"US_SSN":         "123-45-6789",
	"BANK_CARD":      "4" + strings.Repeat("1", 15),
	"IBAN":           "DE89 3704 0044 0532 0130 00",
}

func allKinds(off ...string) Policy {
	return Policy{Action: ActionAudit, EnableSecrets: true, EnablePII: true, OffKinds: off}
}

func kindsIn(t *testing.T, p Policy, text string) []string {
	t.Helper()
	r, err := NewRedactor(p, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, _, res, err := r.Redact("u", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return res.RuleCategories
}

// Every kind can be off by itself, and only that one stops being found.
func TestEachKindTurnsOffAlone(t *testing.T) {
	if got := len(allKinds().Rules()); got != len(kindSamples) {
		t.Fatalf("%d kinds, %d samples", got, len(kindSamples))
	}
	for _, rule := range allKinds().Rules() {
		if !rule.CanTurnOff {
			continue
		}
		p := allKinds(rule.Category)
		for kind, text := range kindSamples {
			got := kindsIn(t, p, text)
			if kind == rule.Category && len(got) != 0 || kind != rule.Category && !slices.Equal(got, []string{kind}) {
				t.Errorf("%s off: %s found as %v", rule.Category, kind, got)
			}
			_, hit := p.SecretScanner().Scan(text, Block, 0)
			if personal := slices.Contains(personalCategories, kind); (hit.Count > 0) != (kind != rule.Category && !personal) {
				t.Errorf("%s off: scanner found %s %d times", rule.Category, kind, hit.Count)
			}
		}
		if !slices.Equal(p.Unchecked(), []string{rule.Category}) {
			t.Errorf("%s off: unchecked %v", rule.Category, p.Unchecked())
		}
	}
}

// A text that two kinds match stays protected by the kind that is on.
func TestOverlappingKindsProtectEachOther(t *testing.T) {
	token := kindSamples["GITHUB_TOKEN"]
	key, _ := DeriveGuardrailKey([]byte(strings.Repeat("k", 32)))
	for _, tc := range []struct {
		text, off, on, hidden string
	}{
		{"postgres://" + "app:" + token + "@db/app", "DATABASE_URL", "GITHUB_TOKEN", token},
		{"postgres://" + "app:" + token + "@db/app", "GITHUB_TOKEN", "DATABASE_URL", token},
		{"postgres://" + "app:fixture@db.example.com/app", "DATABASE_URL", "EMAIL", "fixture@db.example.com"},
		{"-----BEGIN " + "PRIVATE KEY-----\n" + token + "\n-----END PRIVATE KEY-----", "PRIVATE_KEY", "GITHUB_TOKEN", token},
		{"-----BEGIN " + "PRIVATE KEY-----\n" + token + "\n-----END PRIVATE KEY-----", "GITHUB_TOKEN", "PRIVATE_KEY", token},
		{"call +86" + "139" + strings.Repeat("0", 8), "CN_PHONE", "INTL_PHONE", "13900000000"},
		{"call +86" + "139" + strings.Repeat("0", 8), "INTL_PHONE", "CN_PHONE", "13900000000"},
		{"+1-415-555-0123", "INTL_PHONE", "US_PHONE", "+1-415-555-0123"},
		{"+1-415-555-0123", "US_PHONE", "INTL_PHONE", "+1-415-555-0123"},
	} {
		p := allKinds(tc.off)
		p.Action = ActionRedactOnly
		r, err := NewRedactor(p, key)
		if err != nil {
			t.Fatal(err)
		}
		out, _, res, err := r.Redact("u", []byte(tc.text))
		if err != nil || strings.Contains(string(out), tc.hidden) || !slices.Contains(res.RuleCategories, tc.on) || slices.Contains(res.RuleCategories, tc.off) {
			t.Errorf("%s off: %s %v %v", tc.off, out, res.RuleCategories, err)
		}
	}
}

func TestPolicyRefusesUnknownAndRequiredKinds(t *testing.T) {
	for _, kind := range []string{"TOLLARCH_KEY", "CUSTOM", "SCAN_LIMIT", "stripe_key", ""} {
		if err := allKinds(kind).Validate(); !errors.Is(err, ErrInvalidKind) {
			t.Errorf("%q: %v", kind, err)
		}
		// Even a policy that was never validated keeps looking for gateway keys.
		if _, hit := allKinds(kind).SecretScanner().Scan(kindSamples["TOLLARCH_KEY"], Block, 0); hit.Category != "TOLLARCH_KEY" {
			t.Errorf("%q turned the Tollarch key off", kind)
		}
	}
}

// The policy names what is off, so a kind it does not name is on.
func TestOldPoliciesKeepTheirMeaning(t *testing.T) {
	for _, tc := range []struct {
		secrets, pii bool
		want         int
	}{{true, false, 9}, {true, true, 17}, {false, true, 8}, {false, false, 0}} {
		p := Policy{Action: ActionBlock, EnableSecrets: tc.secrets, EnablePII: tc.pii}
		if got := checked(p); len(got) != tc.want || p.Checks() != (tc.want > 0) {
			t.Errorf("%+v checks %v", p, got)
		}
		found := 0
		for _, text := range kindSamples {
			found += len(kindsIn(t, p, text))
		}
		if found != tc.want {
			t.Errorf("%+v finds %d kinds", p, found)
		}
	}
	if (Policy{Action: ActionBlock, EnablePII: true, OffKinds: personalCategories}).Checks() {
		t.Error("the last kind is off, but the policy still claims to check something")
	}
	// The choice survives turning the guardrail off.
	for _, r := range (Policy{Action: ActionOff, OffKinds: []string{"STRIPE_KEY"}}).Rules() {
		if r.Checked || r.Selected != (!r.Personal && r.Category != "STRIPE_KEY") {
			t.Errorf("while off: %+v", r)
		}
	}
	if got := DefaultPolicy().Unchecked(); got != nil {
		t.Errorf("default policy reports %v", got)
	}
}
