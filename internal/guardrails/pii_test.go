package guardrails

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// 验证新增的四类个人信息格式（国际电话、北美电话、美国 SSN、IBAN）的正例与近错反例。
func TestNewPersonalDataFormatsAndNearMisses(t *testing.T) {
	t.Parallel()
	p := Policy{Action: ActionAudit, EnableSecrets: false, EnablePII: true}
	r, err := NewRedactor(p, nil)
	if err != nil {
		t.Fatal(err)
	}

	positives := []struct {
		category string
		input    string
		want     string
	}{
		// 国际电话（E.164 及常见分隔符）
		{"INTL_PHONE", "Call +44 20 7946 0958 for support.", "+44 20 7946 0958"},
		{"INTL_PHONE", "Office: +1-415-555-0123.", "+1-415-555-0123"},
		{"INTL_PHONE", "Reach (+1 (415) 555-0123) anytime", "+1 (415) 555-0123"},
		{"INTL_PHONE", "Direct +14155550123", "+14155550123"},
		{"INTL_PHONE", "Berlin +49 30 901820!", "+49 30 901820"},
		{"INTL_PHONE", "Tokyo +81 3-5555-0199", "+81 3-5555-0199"},
		{"INTL_PHONE", "UK +44 (0) 20 7946 0958", "+44 (0) 20 7946 0958"},
		{"INTL_PHONE", "CN +86 139 0000 0000", "+86 139 0000 0000"},
		{"INTL_PHONE", "联系+44 20 7946 0958。", "+44 20 7946 0958"},
		// S1：右括号后紧接数字
		{"INTL_PHONE", "Call +44(0)2079460958 now", "+44(0)2079460958"},
		{"INTL_PHONE", "Berlin +49(0)30901820.", "+49(0)30901820"},
		{"INTL_PHONE", "US +1(415)555-0123", "+1(415)555-0123"},
		// 无 diff 标记时，行首无分隔 E.164 号码同样匹配；行中无分隔符匹配
		{"INTL_PHONE", "+44 20 7946 0958", "+44 20 7946 0958"},
		{"INTL_PHONE", "header\n+44 20 7946 0958", "+44 20 7946 0958"},
		{"INTL_PHONE", "+442079460958", "+442079460958"},
		{"INTL_PHONE", "Call +442079460958", "+442079460958"},
		// 末尾数字段后接任何字符都整体纳入，不得把尾段漏在占位符外；日期与时间停在前面，+1/+7 停在 11 位
		{"INTL_PHONE", "+44 20 7946 0958 2026-12-28", "+44 20 7946 0958"},
		{"INTL_PHONE", "+49 30 901820 2026-12-28", "+49 30 901820"},
		{"INTL_PHONE", "+44 20 7946 0958 24/7", "+44 20 7946 0958 24"},
		{"INTL_PHONE", "+44 20 7946 0958 10:00", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44 20 7946 0958 9:30", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44 20 7946 0958ext5", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44 20 7946 0958-abc", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44-20-7946-0958-abc", "+44-20-7946-0958"},
		{"INTL_PHONE", "+44 20 7946 0958/90", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44 20 7946 5678/79", "+44 20 7946 5678"},
		{"INTL_PHONE", "+44 20 7946 0958:8080", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44 20 7946 0958_a", "+44 20 7946 0958"},
		{"INTL_PHONE", "+44 20 7946 0958.5", "+44 20 7946 0958"},
		{"INTL_PHONE", "+1 415 555 0123 200", "+1 415 555 0123"},
		{"INTL_PHONE", "+7 495 555 0123 200", "+7 495 555 0123"},
		// 无分隔书写的号码后接短数字时不得漏检；不足 8 位时 YYYY-MM 可能是分机；连字符后的日期不属于号码
		{"INTL_PHONE", "Call +442079460958 24/7", "+442079460958 24"},
		{"INTL_PHONE", "Call +442079460958 2026-12-28", "+442079460958"},
		{"INTL_PHONE", "Berlin +49 30 2026-12", "+49 30 2026-12"},
		{"INTL_PHONE", "+44 20 7946 0958-2026-12-28", "+44 20 7946 0958"},
		{"INTL_PHONE", "+1 415 555 0123-99", "+1 415 555 0123"},
		// 北美电话（需括号或连字符）
		{"US_PHONE", "Call (415) 555-0123 now", "(415) 555-0123"},
		{"US_PHONE", "Call (415)555-0123 now", "(415)555-0123"},
		{"US_PHONE", "Desk 415-555-0123.", "415-555-0123"},
		{"US_PHONE", "Toll free 1-800-555-0199", "1-800-555-0199"},
		{"US_PHONE", "Toll free 1 (415) 555-0123", "1 (415) 555-0123"},
		{"US_PHONE", "Toll free 1 415-555-0123", "1 415-555-0123"},
		{"US_PHONE", "电话(415) 555-0123。", "(415) 555-0123"},
		// 美国社会安全号（需连字符且排除未签发号段）
		{"US_SSN", "SSN: 123-45-6789.", "123-45-6789"},
		{"US_SSN", "Tax ID (555-01-0123)", "555-01-0123"},
		{"US_SSN", "ssn=899-99-9999", "899-99-9999"},
		// IBAN（合法校验位且长度符合国家代码）
		{"IBAN", "Account DE89 3704 0044 0532 0130 00 EUR", "DE89 3704 0044 0532 0130 00"},
		{"IBAN", "iban=DE89370400440532013000", "DE89370400440532013000"},
		{"IBAN", "GB82 WEST 1234 5698 7654 32", "GB82 WEST 1234 5698 7654 32"},
		{"IBAN", "FR76 3000 6000 0112 3456 7890 189", "FR76 3000 6000 0112 3456 7890 189"},
		{"IBAN", "NL91 ABNA 0417 1643 00.", "NL91 ABNA 0417 1643 00"},
		{"IBAN", "DE89-3704-0044-0532-0130-00", "DE89-3704-0044-0532-0130-00"},
		{"IBAN", "Wire RU29 0000 0000 0000 0000 0000 0000 0000 1", "RU29 0000 0000 0000 0000 0000 0000 0000 1"},
		{"IBAN", "Wire HN80 TEST 0000 0000 0000 0000 0001", "HN80 TEST 0000 0000 0000 0000 0001"},
	}

	key := testDerivedKey(t, "new-pii-formats-key")
	pRedact := Policy{Action: ActionRedactRestore, EnableSecrets: false, EnablePII: true}
	redactor, err := NewRedactor(pRedact, key)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range positives {
		out, rmap, res, err := redactor.Redact("u1", []byte(tc.input))
		if err != nil {
			t.Fatalf("%s (%q): err=%v", tc.category, tc.input, err)
		}
		if res.RedactedCount != 1 || !slices.Equal(res.RuleCategories, []string{tc.category}) {
			t.Errorf("%s (%q): got count=%d cats=%v", tc.category, tc.input, res.RedactedCount, res.RuleCategories)
			continue
		}
		if strings.Contains(string(out), tc.want) {
			t.Errorf("%s (%q): raw value not redacted: %q", tc.category, tc.input, out)
		}
		if len(rmap) != 1 {
			t.Errorf("%s (%q): restore map len=%d", tc.category, tc.input, len(rmap))
		}
		for _, raw := range rmap {
			if raw != tc.want {
				t.Errorf("%s (%q): matched %q, want %q", tc.category, tc.input, raw, tc.want)
			}
		}
		if restored := NewStreamRestorer(rmap).RestoreString(string(out)); restored != tc.input {
			t.Errorf("%s (%q): restore mismatch: %q", tc.category, tc.input, restored)
		}
	}

	negatives := []struct {
		name  string
		input string
	}{
		// 国际电话反例
		{"intl_too_few_digits", "+44 20 794"},
		{"intl_too_many_digits", "call +4420794609581234"},
		{"intl_too_many_digits_hyphen", "+44-20-7946-0958-12345"},
		{"intl_leading_zero", "+0800 555 0123"},
		{"intl_hunk_diff_csv", "@@ -1,2 +1,3 @@\n+20261228,INFO,started"},
		{"intl_git_diff_int32", "diff --git a/x.sql b/x.sql\n+2147483647,"},
		{"intl_fence_diff_ms", "```diff\n+86400000,\n```"},
		{"intl_hunk_diff_uint32", "@@ -10,1 +10,2 @@\n+4294967295"},
		{"intl_inside_semver", "v1.2.3+2026122801"},
		{"intl_inside_word", "ref+442079460958"},
		{"intl_trailing_word", "+442079460958ext"},
		{"intl_float_plus", "+44207946.0958"},
		{"intl_diff_date", "+2026-12-28"},
		{"intl_plus_1_timestamp_10", "+1700000000"},
		{"intl_plus_1_timestamp_13", "+1700000000000"},
		{"intl_plus_1_date", "+1 2026-12-28"},
		{"intl_bad_1digit_cc", "+4 123 456 789"},
		{"intl_dated_offset", "+10 2026-12-28T10:00:00"},
		{"intl_uuid_line", "+55012345-1234-4abc-8def-000000000000"},
		{"intl_diff_bare_then_digits", "@@ -1 +1 @@\n+2147483647 12"},
		{"intl_dotted_ipv4", "+192.168.100.10"},
		// 北美电话反例
		{"us_bare_10_digits", "4155550123"},
		{"us_dotted", "415.555.0123"},
		{"us_area_starts_1", "123-555-0123"},
		{"us_area_starts_0", "015-555-0123"},
		{"us_area_n11", "911-555-0123"},
		{"us_exch_starts_1", "415-155-0123"},
		{"us_exch_n11", "415-411-0123"},
		{"us_inside_order", "ORDER-415-555-0123"},
		{"us_trailing_token", "415-555-0123-99"},
		{"us_long_suffix", "415-555-01234"},
		{"us_func_call", "fn(415) 555-0123"},
		// SSN 反例
		{"ssn_area_000", "000-45-6789"},
		{"ssn_area_666", "666-45-6789"},
		{"ssn_area_900", "900-45-6789"},
		{"ssn_area_999", "999-45-6789"},
		{"ssn_group_00", "123-00-6789"},
		{"ssn_serial_0000", "123-45-0000"},
		{"ssn_bare_digits", "123456789"},
		{"ssn_spaces", "123 45 6789"},
		{"ssn_inside_id", "item-123-45-6789"},
		{"ssn_trailing_id", "123-45-6789-01"},
		{"ssn_inside_version", "v1.2.123-45-6789"},
		{"ssn_longer_digits", "0123-45-6789"},
		// IBAN 反例
		{"iban_bad_checksum", "DE88 3704 0044 0532 0130 00"},
		{"iban_bad_check_00", "DE00 3704 0044 0532 0130 00"},
		{"iban_bad_check_99", "DE99 3704 0044 0532 0130 00"},
		{"iban_wrong_country", "XX89 3704 0044 0532 0130 00"},
		{"iban_non_registry_dz", "DZ43 0000 0000 0000 0000 0000 01"},
		{"iban_too_short", "DE89 3704 0044 0532 0130"},
		{"iban_too_long", "DE89 3704 0044 0532 0130 001"},
		{"iban_lowercase", "de89370400440532013000"},
		{"iban_embedded_prefix", "idDE89370400440532013000"},
		{"iban_embedded_suffix", "DE89370400440532013000X"},
	}

	for _, tc := range negatives {
		_, _, res, err := r.Redact("u1", []byte(tc.input))
		if err != nil {
			t.Fatalf("%s (%q): err=%v", tc.name, tc.input, err)
		}
		if res.RedactedCount != 0 {
			t.Errorf("false positive %s (%q): matched %v", tc.name, tc.input, res.RuleCategories)
		}
	}

	// 相邻的国际号码与括号北美号码应各自独立匹配。
	_, _, both, err := r.Redact("u1", []byte("+44 20 7946 0958 (415) 555-0123"))
	if err != nil || both.RedactedCount != 2 || !slices.Equal(both.RuleCategories, []string{"INTL_PHONE", "US_PHONE"}) {
		t.Errorf("adjacent intl + us phone: err=%v res=%+v", err, both)
	}

	// 关闭 INTL_PHONE 时，US_PHONE 应将前导 +1 / 1 及空格或连字符一并纳入脱敏范围。
	pUSOnly := Policy{Action: ActionRedactRestore, EnableSecrets: false, EnablePII: true, OffKinds: []string{"INTL_PHONE"}}
	rUSOnly, err := NewRedactor(pUSOnly, key)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ input, want string }{
		{"Call +1 (415) 555-0123 now", "+1 (415) 555-0123"},
		{"Call 1 (415) 555-0123 now", "1 (415) 555-0123"},
		{"Call +1-415-555-0123 now", "+1-415-555-0123"},
		{"Call +1 415-555-0123 now", "+1 415-555-0123"},
		{"Call 1 415-555-0123 now", "1 415-555-0123"},
		{"Call +1(415)555-0123 now", "+1(415)555-0123"},
	} {
		out, rmap, res, err := rUSOnly.Redact("u1", []byte(tc.input))
		if err != nil || res.RedactedCount != 1 || !slices.Equal(res.RuleCategories, []string{"US_PHONE"}) {
			t.Errorf("US_PHONE prefix (%q): err=%v res=%+v", tc.input, err, res)
			continue
		}
		if strings.Contains(string(out), tc.want) {
			t.Errorf("US_PHONE prefix (%q) leaked into %q", tc.input, out)
		}
		for _, raw := range rmap {
			if raw != tc.want {
				t.Errorf("US_PHONE prefix (%q): matched %q, want %q", tc.input, raw, tc.want)
			}
		}
	}
}

// 面向编码工具网关流量的误报实测：扫描多语言代码、日志、UUID、版本、订单号、IP、哈希、
// 浮点数、日期与嵌入式长标识符，任何非预埋真值的命中都会使测试失败。
func TestPersonalDataFalseMatchCorpus(t *testing.T) {
	t.Parallel()
	p := Policy{Action: ActionAudit, EnableSecrets: false, EnablePII: true}
	r, err := NewRedactor(p, nil)
	if err != nil {
		t.Fatal(err)
	}

	var lines []string
	add := func(block string) {
		for _, line := range strings.Split(strings.TrimSpace(block), "\n") {
			lines = append(lines, line)
		}
	}

	// Go 源码片段
	add(`
package gateway
import (
	"context"
	"fmt"
	"net/http"
	"time"
)
const defaultTimeoutMs = 90000
const maxBodyBytes = 4194304
const buildSerial = 2026122801
func handleRequest(ctx context.Context, reqID string, retryCount int) error {
	start := time.Unix(1735344000, 123456789)
	ratio := 0.999456789 + 1.23456789e+12
	delta := total + 100000000
	offset := +1700000000
	_ = fmt.Sprintf("req=%s elapsed=%dms ratio=%.6f delta=%d offset=%d", reqID, time.Since(start).Milliseconds(), ratio, delta, offset)
	return nil
}
`)

	// TypeScript / React 源码片段
	add(`
export interface MetricPoint {
  timestampMs: number
  p50LatencyMs: number
  p99LatencyMs: number
  requestHash: string
}
export const SNAPSHOT_ID = "snap_20261228_4155550123_v2"
export const FALLBACK_PORTS = [8080, 8443, 10443, 4155550123]
export function formatScore(value: number): string {
  const scaled = (value * 1000000) / 3.141592653589793
  return scaled.toFixed(6)
}
const route = "/api/v2/models/415-555-01230/runs/123-45-67890"
const callSite = fn(415) 555-0123
`)

	// Python 源码与 SQL / YAML 配置片段
	add(`
import hashlib
from decimal import Decimal
BATCH_SIZE = 100000000
RETRY_SEED = 4155550123
PRICE_USD = Decimal("0.0000123456789")
def compute_digest(payload: bytes) -> str:
    return hashlib.sha256(payload).hexdigest()
-- SQL migration
SELECT id, created_at, total_micros FROM ledger_rows WHERE id = 987654321012 AND cost_micros > 100000000;
INSERT INTO invoices (order_no, amount) VALUES ('ORD-2026-415-555-0123', 12345.6789);
# YAML config
server:
  listen: 0.0.0.0:8080
  version: 2.14.3+2026122801
  build_tag: v1.2.123-45-6789
  cidr: 192.168.100.10/24
  ipv6_a: 2001:0db8:85a3:0000:0000:8a2e:0370:7334
  ipv6_b: fe80::1ff:fe23:4567:890a
`)

	// 服务端日志、时间戳、请求 ID、UUID、版本号、订单号、IP、哈希、浮点数、日期与 git diff
	for i := range 30 {
		lines = append(lines,
			fmt.Sprintf(`2026-12-%02dT08:%02d:15.123456Z INFO gateway req_id=req_20261228_%06d trace=550e8400-e29b-41d4-a716-44665544%04d status=200 latency_ms=%d.%03d client_ip=192.168.%d.%d`,
				(i%28)+1, i%60, 100000+i, i, 120+i*7, i*31%1000, (i%250)+1, (i*13%250)+1),
			fmt.Sprintf(`{"ts":1735344%03d,"ts_ms":1735344000%03d,"order":"ORD-%04d-555-%04d","sku":"SKU-415-555-%04d","part":"item-123-45-%04d","semver":"1.%d.0+20261228%02d"}`,
				i, i, 2000+i, 1000+i, 1000+i, 1000+i, i, i),
			fmt.Sprintf(`sha256=e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852%04x md5=DE89ABCDEF0123456789ABCDEF01%04x sha1=BE1234567890ABCDEF1234567890ABCDEF12%04x`,
				i, i, i),
			fmt.Sprintf(`diff_add: +2026-12-%02d +192.168.100.%02d +0800 +1234567 +17000000%02d bare10=415555%04d bare9=12345%04d id_embed=user_1390000%04d_end`,
				(i%28)+1, (i%90)+10, i, 1000+i, 1000+i, 1000+i),
		)
	}

	// 带 diff 标记的多行块（@@ -、diff --git、```diff）中行首 + 紧跟无分隔数字不误报。
	diffBlocks := []string{
		"@@ -1,2 +1,6 @@\n+20261228,INFO,started\n+2147483647,\n+86400000,\n+4294967295\n+9876543210,row_inserted\n+314159265358979",
		"diff --git a/data.csv b/data.csv\n+2147483647,\n+86400000,",
		"```diff\n+2147483647,\n+86400000,\n```",
	}

	// 预埋的真值样本（每类 1 条）
	planted := []struct {
		category string
		line     string
	}{
		{"EMAIL", "contact: dev.team@example.invalid"},
		{"CN_PHONE", "backup mobile: 13900000000"},
		{"INTL_PHONE", "uk desk: +44 20 7946 0958"},
		{"US_PHONE", "us desk: (415) 555-0123"},
		{"CN_ID", "resident ref: 11000020000229018X"},
		{"US_SSN", "tax ref: 123-45-6789"},
		{"BANK_CARD", "card ref: 4111 1111 1111 1111"},
		{"IBAN", "wire ref: DE89 3704 0044 0532 0130 00"},
	}

	cleanLines := len(lines)
	falseMatches := 0
	for idx, line := range lines {
		_, _, res, err := r.Redact("corpus", []byte(line))
		if err != nil {
			t.Fatalf("clean line %d: %v", idx+1, err)
		}
		if res.RedactedCount > 0 {
			falseMatches += res.RedactedCount
			t.Errorf("false match on clean line %d (%v): %q", idx+1, res.RuleCategories, line)
		}
	}
	for idx, block := range diffBlocks {
		cleanLines += strings.Count(block, "\n") + 1
		_, _, res, err := r.Redact("corpus", []byte(block))
		if err != nil {
			t.Fatalf("diff block %d: %v", idx+1, err)
		}
		if res.RedactedCount > 0 {
			falseMatches += res.RedactedCount
			t.Errorf("false match on diff block %d (%v): %q", idx+1, res.RuleCategories, block)
		}
	}

	trueMatches := 0
	for _, tc := range planted {
		_, _, res, err := r.Redact("corpus", []byte(tc.line))
		if err != nil {
			t.Fatalf("planted %s: %v", tc.category, err)
		}
		if res.RedactedCount != 1 || !slices.Equal(res.RuleCategories, []string{tc.category}) {
			t.Errorf("planted %s missed or misclassified: count=%d cats=%v line=%q", tc.category, res.RedactedCount, res.RuleCategories, tc.line)
			continue
		}
		trueMatches += res.RedactedCount
	}

	totalLines := cleanLines + len(planted)
	t.Logf("corpus scanned_lines=%d clean_lines=%d planted_lines=%d true_matches=%d false_matches=%d",
		totalLines, cleanLines, len(planted), trueMatches, falseMatches)
}

// 最坏输入线性时间守护：1 MiB 退化输入下每类扫描须保持线性（测试阈值 2s，预期远低于 200ms）。
func TestPersonalDataWorstCaseTiming(t *testing.T) {
	t.Parallel()
	const size = 1 << 20
	cases := []struct {
		name  string
		input string
	}{
		{"plus_repeated", strings.Repeat("+", size)},
		{"long_digit_run", "+" + strings.Repeat("9", size-1)},
		{"open_parens", strings.Repeat("(", size)},
		{"plus1_digit_groups", "+1 " + strings.Repeat("12 ", size/3)},
		{"plus44_digit_groups", "+44 " + strings.Repeat("12 ", size/3)},
		{"intl_14digits_then_group", strings.Repeat("+44 20 7946 0958 12 3456 ", size/25)},
		{"intl_hyphens_then_group", strings.Repeat("+44-20-7946-0958-12-3456 ", size/25)},
		{"intl_bare_then_group", strings.Repeat("+44207946095812 3456 ", size/21)},
		{"intl_groups_then_ext", strings.Repeat("+1 415 555 01 23 45 ext ", size/24)},
		{"plus1_groups_ext", "+1 " + strings.Repeat("12 ", (size-6)/3) + "ext"},
		{"intl_plus_lines_no_diff", strings.Repeat("+1234567\n", size/9)},
		{"iban_prefix_noise", strings.Repeat("DE89 ", size/5)},
	}
	allPersonal := []string{"INTL_PHONE", "US_PHONE", "US_SSN", "IBAN"}
	for _, kind := range allPersonal {
		off := make([]string, 0, len(allPersonal)-1)
		for _, other := range allPersonal {
			if other != kind {
				off = append(off, other)
			}
		}
		off = append(off, "EMAIL", "CN_PHONE", "CN_ID", "BANK_CARD")
		rd, err := NewRuleDetector(Policy{Action: ActionAudit, EnableSecrets: false, EnablePII: true, OffKinds: off})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range cases {
			start := time.Now()
			_ = rd.Detect(tc.input)
			elapsed := time.Since(start)
			t.Logf("timing kind=%s case=%s elapsed=%v", kind, tc.name, elapsed)
			if elapsed > 2*time.Second {
				t.Errorf("kind=%s case=%s took %v (> 2s)", kind, tc.name, elapsed)
			}
		}
	}
}

// RedactJSON 在裸值、工具调用参数与多行列表下捕获行首无分隔 E.164 号码，且在三类 diff 标记下跳过无分隔新增数字行。
func TestIntlPhoneJSONAndDiffContext(t *testing.T) {
	t.Parallel()
	key := testDerivedKey(t, "intl-json-diff-key")
	r, err := NewRedactor(Policy{Action: ActionRedactRestore, EnableSecrets: false, EnablePII: true}, key)
	if err != nil {
		t.Fatal(err)
	}

	jsonPositives := []struct {
		name      string
		payload   string
		wantCount int
		wantRaw   []string
	}{
		{"nested_field", `{"input":{"phone":"+447911123456"}}`, 1, []string{"+447911123456"}},
		{"tool_arg", `{"to":"+447911123456"}`, 1, []string{"+447911123456"}},
		{"whole_message", `{"messages":[{"role":"user","content":"+447911123456"}]}`, 1, []string{"+447911123456"}},
		{"nested_tool_arguments_json", `{"messages":[{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"sms","arguments":"{\"to\":\"+447911123456\"}"}}]}]}`, 1, []string{"+447911123456"}},
		{"e164_per_line", `{"content":"+447911123456\n+4930901820\n+14155550123"}`, 3, []string{"+447911123456", "+4930901820", "+14155550123"}},
		{"csv_first_column", `{"content":"+447911123456,alice\n+4930901820,bob"}`, 2, []string{"+447911123456", "+4930901820"}},
	}
	for _, tc := range jsonPositives {
		t.Run(tc.name, func(t *testing.T) {
			out, rmap, res, err := r.RedactJSON("u1", []byte(tc.payload))
			if err != nil {
				t.Fatalf("RedactJSON err=%v", err)
			}
			if res.RedactedCount != tc.wantCount || !slices.Equal(res.RuleCategories, []string{"INTL_PHONE"}) {
				t.Fatalf("got count=%d cats=%v out=%s", res.RedactedCount, res.RuleCategories, out)
			}
			for _, raw := range tc.wantRaw {
				if strings.Contains(string(out), raw) {
					t.Errorf("raw %q leaked in %s", raw, out)
				}
			}
			if restored := NewStreamRestorer(rmap).RestoreString(string(out)); restored != tc.payload {
				t.Errorf("restore mismatch: got %s", restored)
			}
		})
	}

	diffPayloads := []struct {
		name    string
		payload string
	}{
		{"hunk_header", `{"content":"@@ -1,2 +1,4 @@\n+2147483647,\n+86400000,"}`},
		{"git_diff_header", `{"content":"diff --git a/a.csv b/a.csv\n+2147483647,\n+86400000,"}`},
		{"fenced_diff", `{"content":"` + "```" + `diff\n+2147483647,\n+86400000,\n` + "```" + `"}`},
	}
	for _, tc := range diffPayloads {
		t.Run(tc.name, func(t *testing.T) {
			_, _, res, err := r.RedactJSON("u1", []byte(tc.payload))
			if err != nil {
				t.Fatalf("RedactJSON err=%v", err)
			}
			if res.RedactedCount != 0 {
				t.Errorf("diff lines falsely matched: count=%d cats=%v", res.RedactedCount, res.RuleCategories)
			}
		})
	}

	// diff 中行首的 +中国大陆手机号仍由 CN_PHONE 捕获。
	_, _, cnRes, err := r.RedactJSON("u1", []byte(`{"content":"@@ -1,1 +1,2 @@\n+13800138000,alice"}`))
	if err != nil || cnRes.RedactedCount != 1 || !slices.Equal(cnRes.RuleCategories, []string{"CN_PHONE"}) {
		t.Fatalf("diff CN_PHONE: err=%v res=%+v", err, cnRes)
	}
}

// 性质：INTL_PHONE 命中后，属于同一号码的数字不得留在占位符外；号码后接空格与任何尾巴时不得漏检。
// 例外仅有三种：下一数字段使总位数超过上限（15 位，+1 与 +7 为 11 位）、下一段开始日期、下一段开始时间。
func TestIntlPhoneNeverLeavesItsOwnDigitsOutside(t *testing.T) {
	t.Parallel()
	rd, err := NewRuleDetector(Policy{
		Action:    ActionAudit,
		EnablePII: true,
		OffKinds:  []string{"EMAIL", "CN_PHONE", "US_PHONE", "CN_ID", "US_SSN", "BANK_CARD", "IBAN"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bases := []string{
		"+44 20 7946", "+44 20 7946 0958", "+44-20-7946-0958", "+44 (0) 20 7946 0958", "+49 30 901820",
		"+33 1 23 45 67 89", "+1 415 555 0123", "+1 (415)555-0123", "+7 495 123 45 67",
		"+442079460958", "+4930901820", "+14155550123",
	}
	tails := []string{
		"", "ext5", "x12", "-abc", "/90", ":8080", "_a", ".5", "5", "200 OK", "24x7", "24/7", "12-34", "12 34-56",
		"0958ext5", "0958-abc", "5678/79", "0958:8080", "0958_a", "0958.5", "0958", "123456", "1234567890",
		"10:00", "9:30", "24:00", "2026-12-28", "2026-12-28T10:00:00Z", "2026-12", "2026-1234",
	}
	next := regexp.MustCompile(`^[ -]([0-9]+)`)
	dateOrTime := regexp.MustCompile(`^[ -](?:(?:19|20)[0-9]{2}-(?:0[1-9]|1[0-2])(?:[^0-9]|$)|(?:[01]?[0-9]|2[0-3]):[0-5][0-9](?:[^0-9]|$))`)
	digits := regexp.MustCompile(`[0-9]`)
	for _, base := range bases {
		for _, sep := range []string{"", " "} {
			for _, tail := range tails {
				input := base + sep + tail
				spans := rd.Detect(input)
				if sep == " " && (len(spans) != 1 || spans[0].Start != 0 || spans[0].End < len(base)) {
					t.Errorf("%q: number not covered, spans=%v", input, spans)
				}
				for _, sp := range spans {
					rest := input[sp.End:]
					if rest != "" && isDigit(rest[0]) {
						t.Errorf("%q: %q is followed by a digit", input, input[:sp.End])
					}
					group := next.FindStringSubmatch(rest)
					if group == nil || dateOrTime.MatchString(rest) {
						continue
					}
					limit := 15
					if input[1] == '1' || input[1] == '7' {
						limit = 11
					}
					if n := len(digits.FindAllString(input[:sp.End], -1)); n+len(group[1]) <= limit {
						t.Errorf("%q: %q leaves %q outside", input, input[:sp.End], rest)
					}
				}
			}
		}
	}
}

// 国家码与区号连写、后面用空格分段的号码要整体匹配；首段不足 8 位时不能当成不完整的无分隔号码丢掉。
func TestIntlPhoneCountryCodeJoinedToAreaCode(t *testing.T) {
	t.Parallel()
	redactor, err := NewRedactor(Policy{Action: ActionRedactRestore, EnableSecrets: false, EnablePII: true}, testDerivedKey(t, "intl-joined-key"))
	if err != nil {
		t.Fatal(err)
	}
	placeholder := regexp.MustCompile(`<<TOLLARCH_SECRET_[A-Z0-9_]+_[0-9a-f]{8}>>`)
	// 分段拼接，避免源码里出现完整号码。
	numbers := []string{
		"+44" + "7946" + " " + "095812",             // 英国手机
		"+44" + "20" + " " + "7946" + " " + "0958",  // 英国座机
		"+86" + "139" + " " + "0000" + " " + "0000", // 中国大陆手机，CN_PHONE 不认这种分段
		"+1" + "415" + " " + "555" + " " + "0123",   // 北美
		"+33" + "6" + "12" + " 34 56 78",            // 法国
		"+44" + "2079" + " " + "460958",             // 与 +44207946 0958 同一号码的另一种分段
	}
	for _, number := range numbers {
		for _, input := range []string{number, "Call " + number + " today.", "first line\n" + number} {
			out, rmap, res, err := redactor.Redact("u1", []byte(input))
			if err != nil {
				t.Fatalf("%q: err=%v", input, err)
			}
			if res.RedactedCount != 1 || !slices.Equal(res.RuleCategories, []string{"INTL_PHONE"}) {
				t.Errorf("%q: got count=%d cats=%v, want one INTL_PHONE", input, res.RedactedCount, res.RuleCategories)
				continue
			}
			for _, raw := range rmap {
				if raw != number {
					t.Errorf("%q: matched %q, want %q", input, raw, number)
				}
			}
			if rest := placeholder.ReplaceAllString(string(out), ""); strings.ContainsAny(rest, "0123456789") {
				t.Errorf("%q: digits left outside the placeholder: %q", input, out)
			}
		}
	}

	// 带 diff 标记的文本里，行首这样书写的数字仍按新增行处理；首段不足 8 位、后面没有可并入的数字段时也不匹配。
	for _, input := range []string{
		"@@ -1,2 +1,3 @@\n+" + "2147483" + " " + "64712",
		"offset +" + "2147" + " and more",
		"+" + "4420" + " ",
	} {
		_, _, res, err := redactor.Redact("u1", []byte(input))
		if err != nil {
			t.Fatalf("%q: err=%v", input, err)
		}
		if res.RedactedCount != 0 {
			t.Errorf("%q: matched %v, want no match", input, res.RuleCategories)
		}
	}
}
