package echo

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxLayers is how often escapes may be nested. Text with more is not compared.
const maxLayers = 16

// decoded is a reply without its escapes. from and to give the bytes of the
// reply that each byte stands for.
type decoded struct {
	text     string
	from, to []int32
}

// decode undoes escapes layer by layer: an error page can hold JSON that holds
// percent-encoded text. White space escapes stay, normalize skips them.
func decode(reply string) (decoded, bool) {
	d := decoded{text: reply, from: make([]int32, len(reply)), to: make([]int32, len(reply))}
	for i := range len(reply) {
		d.from[i], d.to[i] = int32(i), int32(i+1)
	}
	return d.plain()
}

// undo decodes text whose positions are not needed.
func undo(text string) (string, bool) {
	if !strings.ContainsAny(text, "%&") && !strings.Contains(text, `\u`) && !strings.Contains(text, `\U`) && !strings.Contains(text, `\x`) {
		return text, true
	}
	d, ok := decoded{text: text}.plain()
	return d.text, ok
}

func (d decoded) plain() (decoded, bool) {
	for range maxLayers {
		next, changed := d.layer()
		if !changed {
			return d, true
		}
		d = next
	}
	return d, false
}

func (d decoded) layer() (decoded, bool) {
	s := d.text
	if !hasEscape(s) {
		return d, false
	}
	var out decoded
	text := make([]byte, 0, len(s))
	changed := false
	put := func(b []byte, i, end int) {
		for range b {
			if d.from == nil {
				break
			}
			out.from = append(out.from, d.from[i])
			out.to = append(out.to, d.to[end-1])
		}
		text = append(text, b...)
	}
	for i := 0; i < len(s); {
		switch s[i] {
		case '\\':
			j := i
			for j < len(s) && s[j] == '\\' {
				j++
			}
			if j < len(s) && (s[j] == 'u' || s[j] == 'U') {
				if r, end, ok := unicodeEscape(s, j); ok {
					put(utf8.AppendRune(nil, r), i, end)
					i, changed = end, true
					continue
				}
			}
			if j+2 < len(s) && s[j] == 'x' {
				if v, ok := hex(s[j+1 : j+3]); ok {
					put([]byte{byte(v)}, i, j+3)
					i, changed = j+3, true
					continue
				}
			}
			for ; i < j; i++ {
				put([]byte{'\\'}, i, i+1)
			}
		case '%':
			j := i + 1
			for j+4 <= len(s) && s[j:j+2] == "25" {
				if _, ok := hex(s[j+2 : j+4]); !ok {
					break
				}
				j += 2 // a percent sign that was encoded again
			}
			if j+2 <= len(s) {
				if v, ok := hex(s[j : j+2]); ok {
					put([]byte{byte(v)}, i, j+2)
					i, changed = j+2, true
					continue
				}
			}
			put([]byte{'%'}, i, i+1)
			i++
		case '&':
			if r, end, ok := entity(s, i); ok {
				put(utf8.AppendRune(nil, r), i, end)
				i, changed = end, true
				continue
			}
			put([]byte{'&'}, i, i+1)
			i++
		default:
			put([]byte{s[i]}, i, i+1)
			i++
		}
	}
	out.text = string(text)
	return out, changed
}

func hasEscape(s string) bool { return strings.ContainsAny(s, `\%&`) }

// asWritten is normalize without undoing escapes: every letter, digit and symbol
// counts as it stands. Only escaped punctuation and line breaks are left out;
// every JSON text about code is full of them.
func asWritten(s string, emit func(r rune, start, end int, first bool)) {
	first := true
	for i := 0; i < len(s); {
		if s[i] == '\\' {
			first = true
			for i < len(s) && s[i] == '\\' {
				i++
			}
			switch {
			case i == len(s):
			case strings.IndexByte("nrt", s[i]) >= 0:
				i++
			case s[i] == 'u':
				if r, end, ok := unicodeEscape(s, i); ok && !kept(r) {
					i = end
				}
			}
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		if kept(r) {
			emit(unicode.ToLower(r), i, i+n, first)
		}
		first = !kept(r)
		i += n
	}
}
