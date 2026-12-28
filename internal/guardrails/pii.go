package guardrails

import (
	"regexp"
	"strings"
	"sync"
	"time"
)

var email = rule{"EMAIL", "@", regexp.MustCompile(`[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)*\.[A-Za-z]{2,}\b`)}

var groupedCard = regexp.MustCompile(`^[2-6]\d{3}(?:[ -]\d{4}){3}\b`)

// 按完整数字串或独立格式片段扫描个人信息，避免把长订单号或标识符的局部误判为电话、证件或卡号。
func personalData(text string, off offKinds, hits []span) []span {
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
		if start > 0 && isWord(text[start-1]) || i < len(text) && isWord(text[i]) {
			continue
		}
		digits := text[start:i]
		if len(digits) == 13 && start > 0 && text[start-1] == '+' && strings.HasPrefix(digits, "86") {
			digits = digits[2:]
			start--
		}
		switch {
		case !off["CN_ID"] && validID(digits):
			hits = append(hits, span{start, i, "CN_ID"})
		case !off["BANK_CARD"] && len(digits) == 4 && groupedCard.MatchString(text[start:]):
			number := strings.ReplaceAll(strings.ReplaceAll(text[start:start+19], " ", ""), "-", "")
			if validCard(number) {
				i = start + 19
				hits = append(hits, span{start, i, "BANK_CARD"})
			}
		case !off["BANK_CARD"] && validCard(digits):
			hits = append(hits, span{start, i, "BANK_CARD"})
		case !off["CN_PHONE"] && len(digits) == 11 && digits[0] == '1' && digits[1] >= '3':
			hits = append(hits, span{start, i, "CN_PHONE"})
		}
	}
	if !off["INTL_PHONE"] && len(hits) <= maxSpans {
		hits = scanIntlPhones(text, hits)
	}
	if !off["US_PHONE"] && len(hits) <= maxSpans {
		hits = scanUSPhones(text, hits)
	}
	if !off["US_SSN"] && len(hits) <= maxSpans {
		hits = scanUSSSNs(text, hits)
	}
	if !off["IBAN"] && len(hits) <= maxSpans {
		hits = scanIBANs(text, hits)
	}
	return hits
}

func isWord(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c == '_'
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }

func isUpperAlnum(c byte) bool { return isDigit(c) || isUpper(c) }

func hasBadLeadingSep(text string, start int) bool {
	if start == 0 {
		return false
	}
	prev := text[start-1]
	if isWord(prev) || prev == '-' {
		return true
	}
	return prev == '.' && start >= 2 && isWord(text[start-2])
}

func hasBadTrailingSep(text string, end int) bool {
	if end >= len(text) {
		return false
	}
	next := text[end]
	if isWord(next) || next == '-' {
		return true
	}
	return next == '.' && end+1 < len(text) && isDigit(text[end+1])
}

func hasBadLeadingPlus(text string, start int) bool {
	if start == 0 {
		return false
	}
	prev := text[start-1]
	return isWord(prev) || prev == '+' || prev == '-' || prev == '.'
}

func validIntlEnd(text string, end int) bool {
	if end >= len(text) {
		return true
	}
	c := text[end]
	if isWord(c) {
		return false
	}
	if end+1 < len(text) {
		next := text[end+1]
		if (c == '.' || c == ':' || c == '/') && isDigit(next) {
			return false
		}
		if c == '-' && isWord(next) {
			return false
		}
	}
	return true
}

// hasDiffMarker 判断文本自身是否带 diff 标记：某行以 hunk 头、git diff 头或 ```diff 代码块开头。
func hasDiffMarker(text string) bool {
	for line := range strings.Lines(text) {
		if strings.HasPrefix(line, "@@ -") || strings.HasPrefix(line, "diff --git ") {
			return true
		}
		if rest, ok := strings.CutPrefix(line, "```diff"); ok && (rest == "" || strings.IndexByte(" \t\r\n", rest[0]) >= 0) {
			return true
		}
	}
	return false
}

// startsDate 判断 s 是否以 YYYY-MM 开头；full 要求完整的 YYYY-MM-DD。
func startsDate(s string, full bool) bool {
	if len(s) < 7 || !allDigits(s[:4]) || s[4] != '-' || !allDigits(s[5:7]) || len(s) > 7 && isDigit(s[7]) {
		return false
	}
	if s[:4] < "1900" || s[:4] > "2099" || s[5:7] < "01" || s[5:7] > "12" {
		return false
	}
	return !full || len(s) >= 10 && s[7] == '-' && allDigits(s[8:10])
}

// startsTime 判断 s 是否以 H:MM 或 HH:MM 开头。
func startsTime(s string) bool {
	colon := strings.IndexByte(s[:min(len(s), 3)], ':')
	if colon < 1 || len(s) < colon+3 || !allDigits(s[:colon]) || !allDigits(s[colon+1:colon+3]) || len(s) > colon+3 && isDigit(s[colon+3]) {
		return false
	}
	return (colon == 1 || s[:2] <= "23") && s[colon+1] <= '5'
}

func digitsEnd(text string, i int) int {
	for i < len(text) && isDigit(text[i]) {
		i++
	}
	return i
}

// intlNumber 累计一个国际号码的位数，并保留校验北美号段所需的前 7 位。
type intlNumber struct {
	head [7]byte
	n    int
}

func (p *intlNumber) add(digits string) {
	if p.n < len(p.head) {
		copy(p.head[p.n:], digits)
	}
	p.n += len(digits)
}

// limit 返回最多位数：+1 和 +7 固定 11 位，其余按 E.164 为 15 位。
func (p *intlNumber) limit() int {
	if p.head[0] == '1' || p.head[0] == '7' {
		return 11
	}
	return 15
}

func (p *intlNumber) valid() bool {
	switch p.head[0] {
	case '1':
		return p.n == 11 && validNANP(string(p.head[1:4]), string(p.head[4:7]))
	case '7':
		return p.n == 11
	}
	return p.n >= 8 && p.n <= 15
}

// scanIntlPhones 识别带 + 与国家码的国际电话号码（支持空格、连字符与区号括号，不支持点号分隔）。
// 空格或连字符后的数字段一律并入号码，只在超出位数上限或开始日期、时间时停下，避免把号码的尾段留在占位符外。
func scanIntlPhones(text string, hits []span) []span {
	inDiff := sync.OnceValue(func() bool { return hasDiffMarker(text) })
	for pos := 0; pos < len(text) && len(hits) <= maxSpans; {
		rel := strings.IndexByte(text[pos:], '+')
		if rel < 0 {
			break
		}
		start := pos + rel
		pos = start + 1
		if hasBadLeadingPlus(text, start) || pos >= len(text) || text[pos] < '1' || text[pos] > '9' {
			continue
		}
		i := digitsEnd(text, pos)
		first := text[pos:i]
		pos = i
		var num intlNumber
		num.add(first)

		// 国家码为 1 至 3 位；更长的首段是无分隔书写的号码，自身须完整。
		// 例外：不足 8 位且后接空格时，是国家码与区号连写（如 +4420 后接空格分段），交给下面按段累计。
		bare := len(first) > 3
		if bare {
			lineStart := start == 0 || text[start-1] == '\n'
			short := num.n < 8 && i < len(text) && text[i] == ' '
			if lineStart && inDiff() || !short && (!num.valid() || !validIntlEnd(text, i)) {
				continue
			}
		} else if len(first) == 1 && first != "1" && first != "7" {
			continue // 1 位国家码只有 +1 与 +7
		}

		// spaced：号码中出现过空格或括号。
		spaced := bare
		if !bare {
			open := i
			if open < len(text) && text[open] == ' ' {
				open++
			}
			if open < len(text) && text[open] == '(' {
				if after, from, to, ok := matchParenDigits(text, open); ok {
					spaced = true
					num.add(text[from:to])
					i = digitsEnd(text, after)
					num.add(text[after:i])
				}
			}
		}

		identifier := false
		for i+1 < len(text) && (text[i] == ' ' || text[i] == '-') && isDigit(text[i+1]) {
			rest := text[i+1:]
			// 不足 8 位时只认完整日期，否则 “+49 30 2026-12” 这类带分机的号码会漏检。
			if startsTime(rest) || startsDate(rest, num.n < 8) {
				break
			}
			end := digitsEnd(text, i+1)
			if num.n+end-i-1 > num.limit() {
				// 只用连字符连接且超长的数字串是编号，整体不匹配。
				identifier = text[i] == '-' && !spaced
				break
			}
			spaced = spaced || text[i] == ' '
			num.add(text[i+1 : end])
			i = end
		}
		if num.valid() && !identifier {
			hits = append(hits, span{start, i, "INTL_PHONE"})
			pos = i
		}
	}
	return hits
}

// matchParenDigits 匹配区号括号 "(digits)"，要求后接后续号码段。
func matchParenDigits(text string, openIdx int) (afterClose, dStart, dEnd int, ok bool) {
	j := openIdx + 1
	dStart = j
	for j < len(text) && isDigit(text[j]) {
		j++
	}
	dEnd = j
	if dEnd-dStart < 1 || dEnd-dStart > 5 || j >= len(text) || text[j] != ')' {
		return 0, 0, 0, false
	}
	afterClose = j + 1
	if afterClose >= len(text) {
		return 0, 0, 0, false
	}
	if isDigit(text[afterClose]) {
		return afterClose, dStart, dEnd, true
	}
	if (text[afterClose] == ' ' || text[afterClose] == '-') && afterClose+1 < len(text) && isDigit(text[afterClose+1]) {
		return afterClose, dStart, dEnd, true
	}
	return 0, 0, 0, false
}

func validNANP(area, exch string) bool {
	if len(area) != 3 || len(exch) != 3 {
		return false
	}
	if area[0] < '2' || area[0] > '9' || (area[1] == '1' && area[2] == '1') {
		return false
	}
	if exch[0] < '2' || exch[0] > '9' || (exch[1] == '1' && exch[2] == '1') {
		return false
	}
	return true
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

// scanUSPhones 识别带括号或连字符的北美电话号码（支持可选前导 +1 / 1，不匹配连续 10 位纯数字或点号分隔）。
func scanUSPhones(text string, hits []span) []span {
	for i := 0; i < len(text) && len(hits) <= maxSpans; {
		// 括号形式：(NXX) NXX-XXXX、(NXX)NXX-XXXX、(NXX) NXX XXXX，可选前缀 +1 / +1- / +1 / 1- / 1 。
		if text[i] == '(' && i+12 < len(text) {
			start := i
			hasPrefix := false
			switch {
			case i >= 3 && text[i-3] == '+' && text[i-2] == '1' && (text[i-1] == ' ' || text[i-1] == '-') && !hasBadLeadingPlus(text, i-3):
				start = i - 3
				hasPrefix = true
			case i >= 2 && text[i-2] == '+' && text[i-1] == '1' && !hasBadLeadingPlus(text, i-2):
				start = i - 2
				hasPrefix = true
			case i >= 2 && text[i-2] == '1' && (text[i-1] == ' ' || text[i-1] == '-') && !(i >= 3 && text[i-3] == '+') && !hasBadLeadingSep(text, i-2):
				start = i - 2
				hasPrefix = true
			}
			if !hasPrefix && i > 0 && isWord(text[i-1]) {
				i++
				continue
			}
			area := text[i+1 : i+4]
			if allDigits(area) && text[i+4] == ')' {
				j := i + 5
				if j < len(text) && text[j] == ' ' {
					j++
				}
				if j+8 <= len(text) && (text[j+3] == '-' || text[j+3] == ' ') {
					exch, line := text[j:j+3], text[j+4:j+8]
					end := j + 8
					if allDigits(exch) && allDigits(line) && validNANP(area, exch) && !hasBadTrailingSep(text, end) {
						hits = append(hits, span{start, end, "US_PHONE"})
						i = end
						continue
					}
				}
			}
		}
		// 连字符形式：可选前导 +1- / +1 。
		if text[i] == '+' && i+15 <= len(text) && text[i+1] == '1' && (text[i+2] == '-' || text[i+2] == ' ') && !hasBadLeadingPlus(text, i) {
			j := i + 3
			if text[j+3] == '-' && text[j+7] == '-' {
				area, exch, line := text[j:j+3], text[j+4:j+7], text[j+8:j+12]
				end := j + 12
				if allDigits(area) && allDigits(exch) && allDigits(line) && validNANP(area, exch) && !hasBadTrailingSep(text, end) {
					hits = append(hits, span{i, end, "US_PHONE"})
					i = end
					continue
				}
			}
		}
		// 连字符形式：NXX-NXX-XXXX 或 1-NXX-NXX-XXXX / 1 NXX-NXX-XXXX。
		if isDigit(text[i]) && !hasBadLeadingSep(text, i) {
			start := i
			j := i
			if text[j] == '1' && !(i > 0 && text[i-1] == '+') && j+14 <= len(text) && (text[j+1] == '-' || text[j+1] == ' ') {
				j += 2
			}
			if j+12 <= len(text) && text[j+3] == '-' && text[j+7] == '-' {
				area, exch, line := text[j:j+3], text[j+4:j+7], text[j+8:j+12]
				end := j + 12
				if allDigits(area) && allDigits(exch) && allDigits(line) && validNANP(area, exch) && !hasBadTrailingSep(text, end) {
					hits = append(hits, span{start, end, "US_PHONE"})
					i = end
					continue
				}
			}
		}
		i++
	}
	return hits
}

// scanUSSSNs 识别带连字符的美国社会安全号，排除未签发号段（区号 000/666/900-999、组号 00、序号 0000）。
func scanUSSSNs(text string, hits []span) []span {
	for pos := 0; pos < len(text) && len(hits) <= maxSpans; {
		rel := strings.IndexByte(text[pos:], '-')
		if rel < 0 {
			break
		}
		dash := pos + rel
		pos = dash + 1
		if dash < 3 || dash+7 >= len(text) || text[dash+3] != '-' {
			continue
		}
		start, end := dash-3, dash+8
		if hasBadLeadingSep(text, start) || hasBadTrailingSep(text, end) {
			continue
		}
		area, group, serial := text[start:start+3], text[dash+1:dash+3], text[dash+4:dash+8]
		if !allDigits(area) || !allDigits(group) || !allDigits(serial) {
			continue
		}
		if area == "000" || area == "666" || area[0] == '9' || group == "00" || serial == "0000" {
			continue
		}
		hits = append(hits, span{start, end, "US_SSN"})
		pos = end
	}
	return hits
}

// ISO 13616 / SWIFT IBAN 注册表定义的各国 IBAN 固定长度。
var ibanLengths = map[[2]byte]int{
	{'A', 'D'}: 24, {'A', 'E'}: 23, {'A', 'L'}: 28, {'A', 'T'}: 20, {'A', 'Z'}: 28,
	{'B', 'A'}: 20, {'B', 'E'}: 16, {'B', 'G'}: 22, {'B', 'H'}: 22, {'B', 'I'}: 27,
	{'B', 'R'}: 29, {'B', 'Y'}: 28, {'C', 'H'}: 21, {'C', 'R'}: 22, {'C', 'Y'}: 28,
	{'C', 'Z'}: 24, {'D', 'E'}: 22, {'D', 'J'}: 27, {'D', 'K'}: 18, {'D', 'O'}: 28,
	{'E', 'E'}: 20, {'E', 'G'}: 29, {'E', 'S'}: 24, {'F', 'I'}: 18,
	{'F', 'K'}: 18, {'F', 'O'}: 18, {'F', 'R'}: 27, {'G', 'B'}: 22, {'G', 'E'}: 22,
	{'G', 'I'}: 23, {'G', 'L'}: 18, {'G', 'R'}: 27, {'G', 'T'}: 28,
	{'H', 'N'}: 28, {'H', 'R'}: 21, {'H', 'U'}: 28, {'I', 'E'}: 22, {'I', 'L'}: 23, {'I', 'Q'}: 23,
	{'I', 'S'}: 26, {'I', 'T'}: 27, {'J', 'O'}: 30, {'K', 'W'}: 30, {'K', 'Z'}: 20,
	{'L', 'B'}: 28, {'L', 'C'}: 32, {'L', 'I'}: 21, {'L', 'T'}: 20, {'L', 'U'}: 20,
	{'L', 'V'}: 21, {'L', 'Y'}: 25, {'M', 'C'}: 27, {'M', 'D'}: 24, {'M', 'E'}: 22,
	{'M', 'K'}: 19, {'M', 'N'}: 20, {'M', 'R'}: 27, {'M', 'T'}: 31, {'M', 'U'}: 30,
	{'N', 'I'}: 28, {'N', 'L'}: 18, {'N', 'O'}: 15, {'O', 'M'}: 23, {'P', 'K'}: 24,
	{'P', 'L'}: 28, {'P', 'S'}: 29, {'P', 'T'}: 25, {'Q', 'A'}: 29, {'R', 'O'}: 24,
	{'R', 'S'}: 22, {'R', 'U'}: 33, {'S', 'A'}: 24, {'S', 'C'}: 31, {'S', 'D'}: 18, {'S', 'E'}: 24,
	{'S', 'I'}: 19, {'S', 'K'}: 24, {'S', 'M'}: 27, {'S', 'O'}: 23, {'S', 'T'}: 25,
	{'S', 'V'}: 28, {'T', 'L'}: 23, {'T', 'N'}: 24, {'T', 'R'}: 26, {'U', 'A'}: 29,
	{'V', 'A'}: 22, {'V', 'G'}: 24, {'X', 'K'}: 20, {'Y', 'E'}: 30,
}

// scanIBANs 识别符合国家码长度与 ISO 7064 Mod 97-10 校验位的 IBAN（支持紧凑格式及 4 字符空格/连字符分组）。
func scanIBANs(text string, hits []span) []span {
	for i := 0; i+15 <= len(text) && len(hits) <= maxSpans; i++ {
		if i > 0 && isWord(text[i-1]) || !isUpper(text[i]) || !isUpper(text[i+1]) || !isDigit(text[i+2]) || !isDigit(text[i+3]) {
			continue
		}
		wantLen, ok := ibanLengths[[2]byte{text[i], text[i+1]}]
		if !ok || text[i+2:i+4] < "02" || text[i+2:i+4] > "98" {
			continue
		}
		var buf [34]byte
		copy(buf[:4], text[i:i+4])
		n, j, bbanDigits := 4, i+4, 0
		sep := byte(0)
		if j < len(text) && (text[j] == ' ' || text[j] == '-') {
			sep = text[j]
		}
		valid := true
		for n < wantLen && valid {
			if sep != 0 {
				if j >= len(text) || text[j] != sep {
					valid = false
					break
				}
				j++
			}
			chunk := wantLen - n
			if sep != 0 && chunk > 4 {
				chunk = 4
			}
			if j+chunk > len(text) {
				valid = false
				break
			}
			for k := 0; k < chunk; k++ {
				c := text[j+k]
				if !isUpperAlnum(c) {
					valid = false
					break
				}
				if isDigit(c) {
					bbanDigits++
				}
				buf[n] = c
				n++
			}
			j += chunk
		}
		if !valid || (j < len(text) && isWord(text[j])) || (sep == '-' && j+1 < len(text) && text[j] == '-' && isWord(text[j+1])) {
			continue
		}
		if bbanDigits < 4 || !validIBANMod97(buf[:wantLen]) {
			continue
		}
		hits = append(hits, span{i, j, "IBAN"})
		i = j - 1
	}
	return hits
}

func validIBANMod97(iban []byte) bool {
	rem := 0
	feed := func(b []byte) {
		for _, c := range b {
			if isDigit(c) {
				rem = (rem*10 + int(c-'0')) % 97
			} else {
				rem = (rem*100 + int(c-'A') + 10) % 97
			}
		}
	}
	feed(iban[4:])
	feed(iban[:4])
	return rem == 1
}

func validID(s string) bool {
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

// Check common payment card lengths and issuer prefixes before Luhn.
func validCard(s string) bool {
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
