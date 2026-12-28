package echo

import (
	"slices"
	"strings"
	"unicode"
)

// codeFields name an error rather than explain it. A short number there is the
// provider's own code, whatever numbers the request holds.
var codeFields = map[string]bool{"type": true, "code": true, "status": true, "param": true, "reason": true, "object": true}

type quote struct{ from, to int } // unit range [from, to)

// shortTexts registers the texts that the reply sets apart and that are too
// short for a window. It returns the quoted ranges of any length.
func (m *matcher) shortTexts(reply string, leaves []leaf) []quote {
	m.short = map[uint64][]*pattern{}
	var quotes []quote
	from, end := 0, m.written
	for i := 0; i <= end; i++ {
		if i < end && m.units[i].leaf == m.units[from].leaf {
			continue
		}
		if from < end && m.units[from].leaf >= 0 {
			l := leaves[m.units[from].leaf]
			if number := strings.Trim(reply[l.start:l.end], "0123456789") == ""; !codeFields[l.key] || !number || i-from > 5 {
				quotes = append(quotes, m.inLeaf(reply, l, from, i)...)
			}
		}
		from = i
		if from == end {
			break
		}
	}
	return quotes
}

// wordPairs registers every two words in a row that a provider would not say on
// its own. In an identifier every word of five letters counts alone.
func (m *matcher) wordPairs(reply string, l leaf, from, to int) {
	if m.pairs == nil {
		m.pairs = map[uint64]*pattern{}
	}
	var last uint64 // zero after an ordinary word
	start := from
	for i := from; i < to; {
		j, hash, sum, letters := i, uint64(0), 0, true
		for ; j < to && (j == i || !m.units[j].first); j++ {
			hash = hash*base + uint64(m.units[j].r)
			sum += weight(m.units[j].r)
			letters = letters && unicode.IsLetter(m.units[j].r) && m.units[j].r < 0x2E80
		}
		if l.id && letters && j-i >= 5 && !ordinaryWords[runes(m.units[i:j])] {
			m.add(i, j, false, true)
		}
		switch {
		case !letters || j-i < 2 || m.units[i].safe || ordinaryWords[runes(m.units[i:j])]:
			last = 0
		default:
			if last != 0 {
				key := pairHash(last, hash)
				if m.pairs[key] == nil {
					m.pairs[key] = &pattern{}
				}
				m.pairs[key].units = append(m.pairs[key].units, quote{start, j})
			}
			last, start = hash, i
		}
		i = j
	}
}

func (m *matcher) inLeaf(reply string, l leaf, from, to int) []quote {
	text := reply[l.start:l.end]
	// at finds the first unit of this leaf that starts at or after a byte.
	at := func(offset int) int {
		lo, hi := from, to
		for lo < hi {
			mid := (lo + hi) / 2
			if int(m.units[mid].start) < l.start+offset {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		return lo
	}
	m.add(from, to, false, false)
	m.wordPairs(reply, l, from, to)
	var quotes []quote
	for _, s := range quotedParts(text) {
		if q := (quote{at(s.Start), at(s.End)}); q.from < q.to {
			quotes = append(quotes, q)
			m.add(q.from, q.to, false, true)
		}
	}
	if i := strings.LastIndex(text, ":"); i >= 0 {
		m.add(at(i), to, false, false)
	}
	// An ellipsis stands where a quote was shortened, with or without marks.
	for _, dots := range []string{"...", "…"} {
		for i := strings.Index(text, dots); i >= 0; {
			for a, sum := at(i), 0; a > from && sum < m.min; {
				a--
				if sum += weight(m.units[a].r); m.units[a].first {
					m.add(a, at(i), false, false)
				}
			}
			for b, sum := at(i), 0; b < to && sum < m.min; {
				sum += weight(m.units[b].r)
				if b++; sum >= 4 && (b == to || m.units[b].first) {
					m.add(at(i), b, true, false)
				}
			}
			next := strings.Index(text[i+len(dots):], dots)
			if next < 0 {
				break
			}
			i += len(dots) + next
		}
	}
	for i := from; i < to; {
		j, letters, digits := i, false, false
		for j < to && (j == i || strings.IndexFunc(between(reply, m.units[j-1], m.units[j]), unicode.IsSpace) < 0) {
			digits = digits || unicode.IsDigit(m.units[j].r)
			letters = letters || unicode.IsLetter(m.units[j].r)
			j++
		}
		if letters && digits || j > i && strings.Contains(reply[m.units[i].start:m.units[j-1].end], "@") {
			m.add(i, j, false, false)
		}
		i = j
	}
	return quotes
}

// add registers units [from, to) when they are too short for a window and say
// more than a protocol word. sure keeps a match of two or three letters, which is
// otherwise too little to tell from chance; one CJK character is always enough.
func (m *matcher) add(from, to int, loose, sure bool) {
	sum, own := 0, true
	for i := from; i < to && sum < m.min; i++ {
		sum += weight(m.units[i].r)
		own = own && m.units[i].safe
		sure = sure || m.units[i].r >= 0x2E80
	}
	if sum < 2 || sum >= m.min || own {
		return
	}
	p := &pattern{units: []quote{{from, to}}, loose: loose, sure: sure}
	for _, u := range m.units[from:to] {
		p.text = append(p.text, u.r)
	}
	before := rune(0)
	if len(p.text) > 1 {
		before = p.text[len(p.text)-2]
	}
	last := p.text[len(p.text)-1]
	key := tail(before, last)
	for _, same := range m.short[key] {
		if same.loose == loose && slices.Equal(same.text, p.text) {
			same.units = append(same.units, p.units...)
			same.sure = same.sure || sure
			return
		}
	}
	if m.shorts++; m.shorts > maxShort {
		m.failed = true
		return
	}
	m.short[key] = append(m.short[key], p)
	m.seenEnd[last>>6&(1<<10-1)] |= 1 << (last & 63)
}

var closing = map[rune]rune{'"': '"', '\'': '\'', '`': '`', '“': '”', '‘': '’', '«': '»', '「': '」', '『': '』', '《': '》'}

// quoteEntities keeps the length of the text.
var quoteEntities = strings.NewReplacer("&quot;", `"     `, "&#39;", `'    `, "&#34;", `"    `, "&#x27;", `'     `, "&apos;", `'     `)

// quotedParts finds quoted text. A quote mark opens after anything but a letter
// or digit and closes before anything but one, so an apostrophe does neither.
// Text without spaces between words, such as Chinese, has no such rule.
func quotedParts(text string) []Span {
	text = quoteEntities.Replace(text)
	var out []Span
	open := map[rune]int{} // closing mark to the byte after its opening mark
	word := func(r rune) bool { return r < 0x2E80 && (unicode.IsLetter(r) || unicode.IsDigit(r)) }
	before := ' '
	for i, r := range text {
		size := len(string(r))
		next := ' '
		for _, n := range text[i+size:] {
			next = n
			break
		}
		if start, ok := open[r]; ok && !word(next) && i > start {
			if i-start <= maxQuote {
				out = append(out, Span{start, i})
			}
			delete(open, r)
		} else if end, ok := closing[r]; ok && !word(before) {
			open[end] = i + size
		}
		before = r
	}
	// A quote that never closes was cut by the provider.
	for _, start := range open {
		if start < len(text) && len(text)-start <= maxQuote {
			out = append(out, Span{start, len(text)})
		}
	}
	return out
}

// widen completes what the runs found: a short text that the request holds, the
// whole of a quote of which some part is a hit, and a few characters between
// two hits.
func (m *matcher) widen(quotes []quote) {
	apply := func(p *pattern) {
		for _, q := range p.units {
			for i := q.from; p.found && i < q.to; i++ {
				m.units[i].hit, m.units[i].sure = true, m.units[i].sure || p.sure
			}
		}
	}
	for _, list := range m.short {
		for _, p := range list {
			apply(p)
		}
	}
	for _, p := range m.pairs {
		apply(p)
	}
	for _, q := range quotes {
		hit := false
		for i := q.from; i < q.to; i++ {
			hit = hit || m.units[i].hit && !m.units[i].safe
		}
		for i := q.from; hit && i < q.to; i++ {
			m.units[i].hit = true
		}
	}
	last, sum := -1, 0
	for i := range m.units {
		u := &m.units[i]
		if last >= 0 && u.leaf != m.units[last].leaf {
			last = -1
		}
		if !u.hit {
			sum += weight(u.r)
			continue
		}
		if last >= 0 && sum <= 4 && !u.safe && !m.units[last].safe {
			for k := last + 1; k < i; k++ {
				m.units[k].hit = true
			}
		}
		last, sum = i, 0
	}
}
