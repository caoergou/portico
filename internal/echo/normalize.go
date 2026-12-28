package echo

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// normalize reads text the way a person compares it: letters, digits and
// symbols only, in lower case. Case, white space, punctuation and the usual
// escapes (JSON at any depth, Python and HTML escapes, percent encoding) do not
// make two texts different. emit receives each kept rune with its byte range in
// s, and whether something that is not kept stands before it.
func normalize(s string, emit func(r rune, start, end int, first bool)) {
	first := true
	keep := func(r rune, start, end int) {
		if r >= 0xFF01 && r <= 0xFF5E { // full-width forms of ASCII
			r -= 0xFEE0
		}
		if r >= 0x4E00 && r <= 0x9FFF { // the common CJK characters, without a table search
			emit(r, start, end, first)
			first = false
			return
		}
		if !kept(r) {
			// A mark belongs to the letter before it.
			first = first || !unicode.IsMark(r)
			return
		}
		emit(unicode.ToLower(r), start, end, first)
		first = false
	}
	bytes := func(b []byte, start, end int) {
		for len(b) > 0 {
			r, n := utf8.DecodeRune(b)
			if r == utf8.RuneError && n <= 1 {
				r = rune(b[0]) // not UTF-8: read it as Latin-1
				n = 1
			}
			keep(r, start, end)
			b = b[n:]
		}
	}
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			emit(rune(c), i, i+1, first)
			first = false
			i++
		case c >= 'A' && c <= 'Z':
			emit(rune(c)+'a'-'A', i, i+1, first)
			first = false
			i++
		case c == '\\':
			start := i
			for i < len(s) && s[i] == '\\' {
				i++
			}
			if i == len(s) {
				first = true
				return
			}
			switch s[i] {
			case 'u', 'U':
				if r, end, ok := unicodeEscape(s, i); ok {
					keep(r, start, end)
					i = end
				} else {
					first = true
				}
			case 'x':
				var raw []byte
				end := i
				for j := i; j+2 < len(s) && s[j] == 'x'; {
					v, ok := hex(s[j+1 : j+3])
					if !ok {
						break
					}
					raw = append(raw, byte(v))
					end = j + 3
					for j = end; j < len(s) && s[j] == '\\'; {
						j++
					}
					if j == end {
						break
					}
				}
				if len(raw) == 0 {
					first = true
				} else {
					bytes(raw, start, end)
					i = end
				}
			case 'n', 't', 'r', 'b', 'f', 'v', 'a':
				first = true
				i++
			default:
				first = true
			}
		case c == '%':
			var raw []byte
			end := i
			for end+2 < len(s) && s[end] == '%' {
				v, ok := hex(s[end+1 : end+3])
				if !ok {
					break
				}
				raw = append(raw, byte(v))
				end += 3
			}
			if len(raw) == 0 {
				first = true
				i++
				break
			}
			bytes(raw, i, end)
			i = end
		case c == '&':
			if r, end, ok := entity(s, i); ok {
				keep(r, i, end)
				i = end
			} else {
				first = true
				i++
			}
		case c < utf8.RuneSelf:
			first = true
			i++
		default:
			r, n := utf8.DecodeRuneInString(s[i:])
			keep(r, i, i+n)
			i += n
		}
	}
}

func kept(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.Is(unicode.So, r)
}

func hex(s string) (rune, bool) {
	var v rune
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			c -= '0'
		case c >= 'a' && c <= 'f':
			c -= 'a' - 10
		case c >= 'A' && c <= 'F':
			c -= 'A' - 10
		default:
			return 0, false
		}
		v = v<<4 | rune(c)
	}
	return v, true
}

// unicodeEscape reads uXXXX, a surrogate pair, or UXXXXXXXX at i.
func unicodeEscape(s string, i int) (rune, int, bool) {
	size := 4
	if s[i] == 'U' {
		size = 8
	}
	end := i + 1 + size
	if end > len(s) {
		return 0, 0, false
	}
	r, ok := hex(s[i+1 : end])
	if !ok {
		return 0, 0, false
	}
	if r < 0xD800 || r > 0xDBFF {
		return r, end, true
	}
	j := end
	for j < len(s) && s[j] == '\\' {
		j++
	}
	if j > end && j+5 <= len(s) && s[j] == 'u' {
		if low, ok := hex(s[j+1 : j+5]); ok && low >= 0xDC00 && low <= 0xDFFF {
			return (r-0xD800)<<10 + (low - 0xDC00) + 0x10000, j + 5, true
		}
	}
	return r, end, true
}

var entities = map[string]rune{"amp": '&', "lt": '<', "gt": '>', "quot": '"', "apos": '\'', "nbsp": ' '}

// entity reads one HTML character reference at i, also when it was escaped twice.
func entity(s string, i int) (rune, int, bool) {
	j := i + 1
	for strings.HasPrefix(s[j:], "amp;") {
		rest := j + len("amp;")
		if stop := strings.IndexByte(s[rest:min(len(s), rest+10)], ';'); stop <= 0 {
			return '&', rest, true
		}
		if _, ok := reference(s, rest); !ok {
			return '&', rest, true
		}
		j = rest
	}
	stop := strings.IndexByte(s[j:min(len(s), j+10)], ';')
	if stop <= 0 {
		return 0, 0, false
	}
	r, ok := reference(s, j)
	return r, j + stop + 1, ok
}

func reference(s string, j int) (rune, bool) {
	stop := strings.IndexByte(s[j:min(len(s), j+10)], ';')
	if stop <= 0 {
		return 0, false
	}
	name := s[j : j+stop]
	if r, ok := entities[name]; ok {
		return r, true
	}
	if len(name) > 2 && name[0] == '#' && (name[1] == 'x' || name[1] == 'X') {
		return hex(name[2:])
	}
	if len(name) > 1 && name[0] == '#' {
		var v rune
		for _, c := range name[1:] {
			if c < '0' || c > '9' {
				return 0, false
			}
			v = v*10 + c - '0'
		}
		return v, true
	}
	return 0, false
}
