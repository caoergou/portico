package guardrails

import (
	"fmt"
	"math/rand"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// 以下 legacy* 实现原样复制自 origin/main:internal/guardrails/pii.go，
// 用作防回归差分基准：关闭新增四类时，旧四类行为必须与升级前完全一致。
var (
	legacyEmail       = rule{"EMAIL", "@", regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)}
	legacyGroupedCard = regexp.MustCompile(`^[2-6]\d{3}(?:[ -]\d{4}){3}\b`)
)

func legacyPersonalData(text string, hits []span) []span {
	for i := 0; i < len(text) && len(hits) <= maxSpans; {
		start := i
		for i < len(text) && text[i] >= '0' && text[i] <= '9' {
			i++
		}
		if i == start {
			i++
			continue
		}
		if i-start == 17 && i < len(text) && (text[i] == 'x' || text[i] == 'X') {
			i++
		}
		if start > 0 && legacyIsWord(text[start-1]) || i < len(text) && legacyIsWord(text[i]) {
			continue
		}
		digits := text[start:i]
		if len(digits) == 13 && start > 0 && text[start-1] == '+' && strings.HasPrefix(digits, "86") {
			digits = digits[2:]
			start--
		}
		switch {
		case legacyValidID(digits):
			hits = append(hits, span{start, i, "CN_ID"})
		case len(digits) == 4 && legacyGroupedCard.MatchString(text[start:]):
			number := strings.ReplaceAll(strings.ReplaceAll(text[start:start+19], " ", ""), "-", "")
			if legacyValidCard(number) {
				i = start + 19
				hits = append(hits, span{start, i, "BANK_CARD"})
			}
		case legacyValidCard(digits):
			hits = append(hits, span{start, i, "BANK_CARD"})
		case len(digits) == 11 && digits[0] == '1' && digits[1] >= '3':
			hits = append(hits, span{start, i, "CN_PHONE"})
		}
	}
	return hits
}

func legacyIsWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_'
}

func legacyValidID(s string) bool {
	if len(s) != 18 || s[0] == '0' || s[6:10] < "1800" || s[6:10] > "2099" {
		return false
	}
	if _, err := time.Parse("20060102", s[6:14]); err != nil {
		return false
	}
	sum := 0
	for i, w := range [...]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
		sum += int(s[i]-'0') * w
	}
	check := "10X98765432"[sum%11]
	return s[17] == check || check == 'X' && s[17] == 'x'
}

func legacyValidCard(s string) bool {
	switch len(s) {
	case 13:
		if s[0] != '4' {
			return false
		}
	case 15:
		if s[:2] != "34" && s[:2] != "37" {
			return false
		}
	case 16, 19:
		if s[0] < '2' || s[0] > '6' {
			return false
		}
	default:
		return false
	}
	sum := 0
	for i := len(s) - 1; i >= 0; i-- {
		d := int(s[i] - '0')
		if (len(s)-i)%2 == 0 {
			d *= 2
			if d > 9 {
				d -= 9
			}
		}
		sum += d
	}
	return sum%10 == 0
}

func legacyDetectMerged(text string) []Span {
	var raw []span
	raw = legacyEmail.find(text, raw)
	raw = legacyPersonalData(text, raw)
	if len(raw) == 0 {
		return nil
	}
	out := make([]Span, 0, len(raw))
	for _, h := range raw {
		if h.start == h.end {
			continue
		}
		out = append(out, Span{Start: h.start, End: h.end, Category: h.category, Score: 1.0, Source: "rules"})
	}
	return mergeSpans(out, len(text), 0)
}

func spansEqual(a, b []Span) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Start != b[i].Start || a[i].End != b[i].End || a[i].Category != b[i].Category {
			return false
		}
	}
	return true
}

// 验证关闭新增四类后，EMAIL/CN_PHONE/CN_ID/BANK_CARD 与 origin/main 逐字符完全一致。
func TestLegacyPersonalDataDifferential(t *testing.T) {
	t.Parallel()
	pol := Policy{
		Action:        ActionAudit,
		EnableSecrets: false,
		EnablePII:     true,
		OffKinds:      []string{"INTL_PHONE", "US_PHONE", "US_SSN", "IBAN"},
	}
	rd, err := NewRuleDetector(pol)
	if err != nil {
		t.Fatal(err)
	}
	detectNew := func(text string) []Span {
		return mergeSpans(rd.Detect(text), len(text), 0)
	}

	// (a) 显式回归用例（含 diff、URL、运算符与分隔符边界）
	explicit := []string{
		"@@ -1,2 +1,3 @@\n id,phone\n+13800138000,alice",
		"+11010519491231002X",
		"+4111111111111111,12/29",
		"+4111 1111 1111 1111",
		"q=card+4111111111111111",
		"\n+13800138000",
		"+8613800138000",
		"++13800138000",
		"tel:+13800138000",
		"?q=name+11000020000229018X",
		"foo+alice@example.invalid",
		"4111-1111-1111-1111",
		"+4111-1111-1111-1111",
	}

	// (b) 固定种子生成的确定性语料（>= 20000 条）
	prefixes := []string{"", "+", "++", "\n+", ")+", "1+", "x+", "tel:+", "?q=name+", "+86", "+86 ", "86", "0086", "(", "-", "a", "Z"}
	suffixes := []string{"", ",", " ", "x", "-1", "\n"}
	seeds := []string{
		"13800138000",
		"13912345678",
		"14155550123",
		"11010519491231002X",
		"11000020000229018x",
		"4111111111111111",
		"4111 1111 1111 1111",
		"4111-1111-1111-1111",
		"378282246310005",
		"4111111111111",
		"alice+tag@example.invalid",
	}

	inputs := make([]string, 0, len(explicit)+22000)
	inputs = append(inputs, explicit...)

	// 覆盖全组合的结构化样本
	for _, p := range prefixes {
		for _, body := range seeds {
			for _, s := range suffixes {
				inputs = append(inputs, p+body+s)
			}
		}
	}

	// 补足至超过 20000 条（含长度 6-20 的随机数字串与 Luhn/ID/手机号变体）
	rng := rand.New(rand.NewSource(760))
	for len(inputs) < 22000 {
		p := prefixes[rng.Intn(len(prefixes))]
		s := suffixes[rng.Intn(len(suffixes))]
		var body string
		switch rng.Intn(5) {
		case 0:
			// 合法大陆手机号变体
			body = fmt.Sprintf("1%d%09d", 3+rng.Intn(7), rng.Intn(1_000_000_000))
		case 1:
			// 合法 Luhn 16 位卡号
			var b [16]byte
			b[0] = byte('2' + rng.Intn(5))
			for k := 1; k < 15; k++ {
				b[k] = byte('0' + rng.Intn(10))
			}
			for check := byte('0'); check <= '9'; check++ {
				b[15] = check
				if legacyValidCard(string(b[:])) {
					break
				}
			}
			if rng.Intn(3) == 0 {
				sep := " "
				if rng.Intn(2) == 0 {
					sep = "-"
				}
				body = string(b[0:4]) + sep + string(b[4:8]) + sep + string(b[8:12]) + sep + string(b[12:16])
			} else {
				body = string(b[:])
			}
		case 2:
			// 合法 18 位大陆身份证号
			var b [18]byte
			b[0] = byte('1' + rng.Intn(6))
			for k := 1; k < 6; k++ {
				b[k] = byte('0' + rng.Intn(10))
			}
			copy(b[6:14], fmt.Sprintf("%04d%02d%02d", 1950+rng.Intn(60), 1+rng.Intn(12), 1+rng.Intn(28)))
			copy(b[14:17], fmt.Sprintf("%03d", rng.Intn(1000)))
			sum := 0
			for i, w := range [...]int{7, 9, 10, 5, 8, 4, 2, 1, 6, 3, 7, 9, 10, 5, 8, 4, 2} {
				sum += int(b[i]-'0') * w
			}
			b[17] = "10X98765432"[sum%11]
			body = string(b[:])
		default:
			// 长度 6-20 随机数字串
			n := 6 + rng.Intn(15)
			buf := make([]byte, n)
			for k := range buf {
				buf[k] = byte('0' + rng.Intn(10))
			}
			body = string(buf)
		}
		inputs = append(inputs, p+body+s)
	}

	diffs := 0
	var sampleDiff string
	for _, in := range inputs {
		want := legacyDetectMerged(in)
		got := detectNew(in)
		if !spansEqual(want, got) {
			diffs++
			if sampleDiff == "" {
				sampleDiff = fmt.Sprintf("input=%q legacy=%+v got=%+v", in, want, got)
			}
		}
	}
	if diffs > 0 {
		t.Fatalf("legacy differential mismatch: %d of %d inputs differed (first: %s)", diffs, len(inputs), sampleDiff)
	}
	// 同时确认随机样本确实覆盖了全部旧四类命中。
	seen := map[string]bool{}
	for _, in := range inputs[:len(explicit)+len(prefixes)*len(seeds)*len(suffixes)] {
		for _, sp := range detectNew(in) {
			seen[sp.Category] = true
		}
	}
	wantCats := []string{"BANK_CARD", "CN_ID", "CN_PHONE", "EMAIL"}
	var gotCats []string
	for c := range seen {
		gotCats = append(gotCats, c)
	}
	slices.Sort(gotCats)
	if !slices.Equal(gotCats, wantCats) {
		t.Fatalf("differential corpus covered categories %v, want %v", gotCats, wantCats)
	}
	t.Logf("legacy differential checked %d inputs with 0 differences", len(inputs))
}
