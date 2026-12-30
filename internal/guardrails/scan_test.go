package guardrails

import (
	"strings"
	"testing"
)

func TestSecretActions(t *testing.T) {
	var scanner Scanner
	for _, tc := range []struct{ category, value string }{
		{"PRIVATE_KEY", "-----BEGIN " + "PRIVATE KEY-----\nfixture\n-----END PRIVATE KEY-----"},
		{"PRIVATE_KEY", "-----BEGIN " + "RSA PRIVATE KEY-----\r\nfixture\r\n-----END RSA PRIVATE KEY-----"},
		{"AWS_ACCESS_KEY", "AKIA" + strings.Repeat("A1", 8)},
		{"AWS_ACCESS_KEY", "ASIA" + strings.Repeat("BZ", 8)},
		{"GITHUB_TOKEN", "ghp_" + strings.Repeat("g1", 18)},
		{"GITHUB_TOKEN", "github_pat_" + strings.Repeat("z_", 41)},
		{"AI_KEY", "sk-" + strings.Repeat("F2", 24)},
		{"AI_KEY", "sk-proj-" + strings.Repeat("m1", 30)},
		{"AI_KEY", "sk-ant-" + strings.Repeat("D2", 38)},
		{"GOOGLE_KEY", "AIza" + strings.Repeat("f", 35)},
		{"SLACK_TOKEN", "xoxb-" + strings.Repeat("m3", 14)},
		{"STRIPE_KEY", "sk_live_" + strings.Repeat("k4", 12)},
		{"TOLLARCH_KEY", "ptc_" + strings.Repeat("p5", 16) + "00000000"},
		{"TOLLARCH_KEY", "tla_" + strings.Repeat("p5", 16) + "00000000"},
		{"DATABASE_URL", "postgres://" + "demo:fixture@example.invalid/db"},
		{"DATABASE_URL", "mysql://" + "demo:fi%40xture@example.invalid/db"},
		{"DATABASE_URL", "redis://" + ":fixture@example.invalid"},
		{"DATABASE_URL", "POSTGRESQL://example.invalid/db?" + "user=demo&password=fixture"},
	} {
		t.Run(tc.category, func(t *testing.T) {
			t.Parallel()
			for _, mark := range []string{"_", "__"} {
				if out, hit := scanner.Scan("Use "+mark+tc.value+mark+".", Block, 0); out != "" || hit != (Result{tc.category, 1}) {
					t.Errorf("missed Markdown %q boundary", mark)
				}
			}
			input := "前（" + tc.value + "）后"
			for action, want := range map[Action]string{
				Audit: input, Redact: "前（[REDACTED:" + tc.category + "#3]）后", Block: "", "": "",
			} {
				if out, hit := scanner.Scan(input, action, 2); out != want || hit != (Result{tc.category, 1}) {
					t.Errorf("unexpected output or metadata for action %q", action)
				}
			}
		})
	}
}

func TestPIIAndNearMisses(t *testing.T) {
	scanner, err := New(true)
	if err != nil {
		t.Fatal(err)
	}
	id := "110000" + "20000229" + "018"
	card := "4" + strings.Repeat("1", 15)
	for category, value := range map[string]string{
		"CN_ID": id + "X", "BANK_CARD": card, "CN_PHONE": "139" + strings.Repeat("0", 8), "EMAIL": "fixture+note@example.invalid",
	} {
		if _, hit := (Scanner{}).Scan(value, Block, 0); hit != (Result{}) {
			t.Errorf("%s unexpectedly enabled", category)
		}
		out, hit := scanner.Scan("查"+value+"。", Redact, 0)
		if out != "查[REDACTED:"+category+"#1]。" || hit != (Result{category, 1}) {
			t.Errorf("%s failed", category)
		}
	}
	for _, value := range []string{"+86" + "139" + strings.Repeat("0", 8), "4111" + strings.Repeat(" 1111", 3), id + "x"} {
		if out, hit := scanner.Scan(value, Block, 0); out != "" || hit.Count != 1 {
			t.Error("missed formatted PII")
		}
	}
	for i, value := range []string{
		"AKIA" + strings.Repeat("Q", 17), "ASIA" + strings.Repeat("Z", 16) + "x", "_sk-implementation-documentation_",
		"sk-implementation-documentation", strings.Repeat("Q", 128) + "AIza" + strings.Repeat("Q", 128),
		id + "9", "110000" + "20010229" + "003X", card[:15] + "2", "1" + card + "0", card + card,
		"order" + card, strings.Repeat("9", 13), strings.Repeat("9", 15), strings.Repeat("5", 16),
		strings.Repeat("0", 16), "123" + strings.Repeat("1", 8), "fixture@host", "AKIA" + strings.Repeat("Q", 15),
		"ghp_" + strings.Repeat("g", 35), "tla_…", "task-" + strings.Repeat("t", 32), "redis://demo:@host",
		"4111" + strings.Repeat("-1111", 2) + "-1112", "redis://example.invalid?password=&ssl=true",
		"mysql://example.invalid:1234/db", "-----BEGIN " + "PUBLIC KEY-----\nfixture\n-----END PUBLIC KEY-----",
	} {
		if out, hit := scanner.Scan(value, Block, 0); out != value || hit != (Result{}) {
			t.Errorf("false positive for case %d", i)
		}
	}
}

func TestCustomRules(t *testing.T) {
	for _, pattern := range []string{"marker[", ".*"} {
		if _, err := New(false, pattern); err == nil || strings.Contains(err.Error(), "marker") {
			t.Fatal("invalid pattern accepted or disclosed")
		}
	}
	s, err := New(false, "示例[0-9]+", "3尾", "尾声")
	if err != nil {
		t.Fatal(err)
	}
	key := "AKIA" + strings.Repeat("Q", 16)
	input := "示例123尾声 " + key + " " + key
	want := "[REDACTED:CUSTOM#1] [REDACTED:AWS_ACCESS_KEY#2] [REDACTED:AWS_ACCESS_KEY#3]"
	if out, hit := s.Scan(input, Redact, 0); out != want || hit != (Result{"CUSTOM", 3}) {
		t.Error("incomplete union or unexpected numbering")
	}
	input = strings.Repeat("示例1", maxSpans+1) + key
	if out, hit := s.Scan(input, Redact, 0); out != "[REDACTED:SCAN_LIMIT#1]" || hit.Count != 1 {
		t.Error("dense matches should redact the entire fragment")
	}
}

func BenchmarkScan32KiB(b *testing.B) {
	sample := strings.Repeat("文本 v2.0 https://example.invalid/path some_task_id = 9\n", 1024)
	for _, tc := range []struct {
		name, suffix string
		pii          bool
	}{
		{"clean", "", false}, {"redact", " ghp_" + strings.Repeat("g", 36), false}, {"pii", " fixture@example.invalid", true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			s, err := New(tc.pii)
			if err != nil {
				b.Fatal(err)
			}
			input := sample[:(32<<10)-len(tc.suffix)] + tc.suffix
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			for b.Loop() {
				_, hit := s.Scan(input, Redact, 0)
				if (hit.Count == 0) != (tc.suffix == "") {
					b.Fatal("unexpected match count")
				}
			}
		})
	}
}
