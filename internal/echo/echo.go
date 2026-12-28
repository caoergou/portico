// Package echo finds the parts of a provider's reply that repeat what a member
// sent, so that the rest of the reply can be stored (INV-08).
//
// Both sides are normalized (see normalize), then compared in runs. A run is
// member input when it is at least minRun long, when it is a short text that the
// reply sets apart (in quotes, after the last colon, a word that mixes letters
// and digits), or when it holds two words in a row that are no ordinary words of
// an error message.
//
// The comparison knows only repetition. It cannot recognize input that the
// provider reworded, translated, summarized or encoded in another way, nor a
// single word or a phrase with ordinary words that is shorter than minRun and
// stands without quotes.
package echo

import (
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// minRun is the shortest run that counts as a quote wherever it stands. An
	// ASCII letter weighs 1, a digit 2 and a CJK character or emoji 3, so it is
	// 12 letters (about two words), 6 digits or 4 CJK characters. Shorter runs
	// are mostly ordinary words: with a long prompt nearly every error message
	// contains some of them, and masking them would hide the provider's reason.
	// Longer runs would let a phone number or a short phrase through.
	minRun = 12

	glue = 3 // letters beside protocol words that do not make a run a quote

	MaxSource = 32 << 20 // request text read for one reply, both forms together
	maxQuote  = 4 << 10
	maxShort  = 2000 // short texts looked for in one reply
	maxWindow = 16   // no window or short pattern has more runes
)

// maxElapsed is short because the member is waiting for the answer. Tests that
// measure what is found, not how fast, raise it.
var maxElapsed = 500 * time.Millisecond

// ErrNotCompared reports that the reply could not be compared with everything
// the member sent. The reply must then not be stored.
var ErrNotCompared = errors.New("the reply could not be compared with the request")

// Span is a byte range [Start, End) of the reply.
type Span struct{ Start, End int }

type unit struct {
	r          rune
	start, end int32
	leaf       int32 // the JSON value or key that holds it
	first      bool
	safe       bool // part of a protocol word or a name the gateway already records
	hit        bool
	sure       bool // a hit of any length counts
}

// gap separates runs that must not be read as one text.
const gap = rune(-1)

type matcher struct {
	units    []unit
	min      int
	windows  map[uint64][]int32
	seen     [1 << 14]uint64 // Bloom filter in front of windows
	seenEnd  [1 << 10]uint64 // the same for the last rune of short
	short    map[uint64][]*pattern
	shorts   int
	pairs    map[uint64]*pattern // two words in a row, by hash
	literal  bool                // the reply has escapes, so it is also compared as written
	written  int                 // the units from here on are the reply as written
	deadline time.Time
	read     int
	failed   bool
}

type pattern struct {
	text  []rune
	units []quote
	loose bool // may start inside a word
	sure  bool
	found bool
}

func weight(r rune) int {
	switch {
	case r >= '0' && r <= '9':
		return 2
	case r >= 0x2E80:
		return 3
	}
	return 1
}

// Text is one part of a reply.
type Text struct {
	Body string
	Key  string // the field it comes from, when Body is a bare value
	ID   bool   // an identifier: every longer word in it is looked for on its own
}

// Comparable reports whether text can be compared at all.
func Comparable(text string) bool {
	return utf8.ValidString(text) && strings.IndexByte(text, 0) < 0
}

// Find returns the parts of reply that repeat text from sources, in order.
// known holds names that the gateway records anyway, such as the model ID; they
// are left in place.
func Find(reply string, known []string, sources ...Source) ([]Span, error) {
	spans, err := FindAll([]Text{{Body: reply}}, known, sources...)
	if err != nil {
		return nil, err
	}
	return spans[0], nil
}

// FindAll compares several parts of one reply. The sources are read once and
// one time limit covers everything.
func FindAll(texts []Text, known []string, sources ...Source) ([][]Span, error) {
	m := &matcher{min: minRun, deadline: time.Now().Add(maxElapsed)}
	starts := make([]int, len(texts)+1)
	var joined strings.Builder
	for i, t := range texts {
		if !Comparable(t.Body) {
			return nil, ErrNotCompared
		}
		starts[i] = joined.Len()
		joined.WriteString(t.Body)
		joined.WriteByte('\n')
	}
	starts[len(texts)] = joined.Len()
	reply := joined.String()
	var leaves []leaf
	for i, t := range texts {
		leaves = m.load(reply, starts[i], starts[i]+len(t.Body), t, leaves)
	}
	m.written = len(m.units)
	if m.literal = hasEscape(reply); m.literal {
		m.loadWritten(reply, leaves)
	}
	m.protect(reply, known)
	m.index()
	quotes := m.shortTexts(reply, leaves)
	for _, source := range sources {
		if m.failed || source(m) != nil || m.failed {
			return nil, ErrNotCompared
		}
	}
	m.widen(quotes)
	out := make([][]Span, len(texts))
	at := 0
	for _, s := range m.spans() {
		for s.Start >= starts[at+1] {
			at++
		}
		out[at] = append(out[at], Span{s.Start - starts[at], s.End - starts[at]})
	}
	return out, nil
}

// FindSecrets returns the parts of reply that repeat a secret or a piece of
// one. It is stricter than Find: eight letters of a key are enough, and the
// whole word around them is included, so a key the provider shortened itself
// ("sk-abcd****wxyz") disappears as well.
func FindSecrets(reply string, secrets []string) []Span {
	var out []Span
	m := &matcher{min: 8, deadline: time.Now().Add(time.Minute)}
	for i := range secrets {
		secret := strings.TrimSpace(secrets[i])
		if len(secret) < 4 {
			continue
		}
		for at := 0; ; {
			n := strings.Index(reply[at:], secret)
			if n < 0 {
				break
			}
			out = append(out, Span{at + n, at + n + len(secret)})
			at += n + len(secret)
		}
		if m.units == nil {
			m.whole(reply, 0)
			m.index()
		}
		read(newStream(m), secret)
	}
	if m.failed {
		return []Span{{0, len(reply)}} // nobody can tell what it holds
	}
	covered := 0
	for _, span := range m.spans() {
		if span.End <= covered {
			continue
		}
		for span.Start > 0 && !wordEnd(reply[span.Start-1]) {
			span.Start--
		}
		for span.End < len(reply) && !wordEnd(reply[span.End]) {
			span.End++
		}
		covered = span.End
		out = append(out, span)
	}
	return Merge(out)
}

func wordEnd(c byte) bool { return c <= ' ' || strings.IndexByte("\"'`,;()<>{}[]\\", c) >= 0 }

// Merge sorts spans and joins those that touch.
func Merge(spans []Span) []Span {
	slices.SortFunc(spans, func(a, b Span) int { return a.Start - b.Start })
	var out []Span
	for _, s := range spans {
		if n := len(out); n > 0 && s.Start <= out[n-1].End {
			out[n-1].End = max(out[n-1].End, s.End)
			continue
		}
		out = append(out, s)
	}
	return out
}

// Replace writes mark in place of every span. spans come from Merge.
func Replace(text string, spans []Span, mark string) string {
	var out strings.Builder
	at := 0
	for _, s := range spans {
		out.WriteString(text[at:s.Start])
		out.WriteString(mark)
		at = s.End
	}
	out.WriteString(text[at:])
	return out.String()
}

// load splits reply[from:to] into units and returns the leaves with its own
// added. JSON values come first and run into each other, so a quote split across
// fields is one run; keys follow one by one.
func (m *matcher) load(reply string, from, to int, t Text, leaves []leaf) []leaf {
	first := len(leaves)
	found, ok := scan([]byte(reply[from:to]))
	if !ok {
		found = []leaf{{end: to - from, key: t.Key, id: t.ID}}
	}
	for _, l := range found {
		l.start, l.end = l.start+from, l.end+from
		leaves = append(leaves, l)
	}
	m.cut()
	for _, key := range []bool{false, true} {
		for i, l := range leaves[first:] {
			if l.isKey != key {
				continue
			}
			if key {
				m.cut()
			}
			m.append(reply, l.start, l.end, int32(first+i))
		}
	}
	return leaves
}

// loadWritten adds the reply once more without undoing any escape. A provider
// that repeats a text exactly is then recognized whatever the text holds.
func (m *matcher) loadWritten(reply string, leaves []leaf) {
	for _, key := range []bool{false, true} {
		m.cut()
		for i, l := range leaves {
			if l.isKey != key {
				continue
			}
			if key {
				m.cut()
			}
			asWritten(reply[l.start:l.end], func(r rune, start, end int, first bool) {
				m.units = append(m.units, unit{r: r, start: int32(l.start + start), end: int32(l.start + end), leaf: int32(i), first: first})
			})
		}
	}
}

func (m *matcher) cut() { m.units = append(m.units, unit{r: gap, leaf: -1}) }

func (m *matcher) whole(reply string, id int32) { m.append(reply, 0, len(reply), id) }

func (m *matcher) append(reply string, from, to int, id int32) {
	d, ok := decode(reply[from:to])
	if !ok {
		m.failed = true
		return
	}
	normalize(d.text, func(r rune, start, end int, first bool) {
		m.units = append(m.units, unit{r: r, start: int32(from) + d.from[start], end: int32(from) + d.to[end-1], leaf: id, first: first})
	})
}

// protect marks protocol words and known names.
func (m *matcher) protect(reply string, known []string) {
	for i := 0; i < len(m.units); {
		if !isWord(m.units[i], reply) {
			i++
			continue
		}
		j := i + 1
		for j < len(m.units) && isWord(m.units[j], reply) && m.units[j].leaf == m.units[i].leaf &&
			strings.Trim(between(reply, m.units[j-1], m.units[j]), "_") == "" {
			j++
		}
		if protocolWords[runes(m.units[i:j])] {
			m.keep(i, j)
		}
		i = j
	}
	for _, name := range known {
		var want []rune
		normalize(name, func(r rune, _, _ int, _ bool) { want = append(want, r) })
		if len(want) < 2 {
			continue
		}
		for i := 0; i+len(want) <= len(m.units); i++ {
			if m.units[i].first && matches(m.units[i:], want) {
				m.keep(i, i+len(want))
			}
		}
	}
}

// between returns the reply text that separates two units.
func between(reply string, a, b unit) string {
	if a.end >= b.start {
		return ""
	}
	return reply[a.end:b.start]
}

func isWord(u unit, reply string) bool {
	return u.end == u.start+1 && reply[u.start] < utf8.RuneSelf
}

func runes(units []unit) string {
	var b strings.Builder
	for _, u := range units {
		b.WriteRune(u.r)
	}
	return b.String()
}

func matches(units []unit, want []rune) bool {
	if len(units) < len(want) {
		return false
	}
	for i, r := range want {
		if units[i].r != r {
			return false
		}
	}
	return true
}

func (m *matcher) keep(i, j int) {
	for ; i < j; i++ {
		m.units[i].safe = true
	}
}

const base = 1_099_511_628_211

var powers = func() (p [maxWindow + 1]uint64) {
	p[0] = 1
	for i := 1; i < len(p); i++ {
		p[i] = p[i-1] * base
	}
	return p
}()

func bit(h uint64) (int, uint64) {
	h ^= h >> 29
	return int(h>>6) & (1<<14 - 1), 1 << (h & 63)
}

// index records every shortest run of weight min in the reply.
func (m *matcher) index() {
	m.windows = map[uint64][]int32{}
	from, sum, hash := 0, 0, uint64(0)
	for i, u := range m.units {
		if u.r == gap {
			from, sum, hash = i+1, 0, 0
			continue
		}
		hash = hash*base + uint64(u.r)
		sum += weight(u.r)
		for sum >= m.min {
			m.windows[hash] = append(m.windows[hash], int32(from))
			slot, mask := bit(hash)
			m.seen[slot] |= mask
			hash -= uint64(m.units[from].r) * powers[i-from]
			sum -= weight(m.units[from].r)
			from++
		}
	}
}

// stream reads one sequence of request text rune by rune.
type stream struct {
	m         *matcher
	ring      [maxWindow]rune
	starts    [maxWindow]bool
	n         int // runes read
	size, sum int
	hash      uint64

	word, before uint64  // hashes of the word being read and of the one before it
	written      *stream // reads the same text without undoing escapes
}

func newStream(m *matcher) *stream {
	s := &stream{m: m}
	if m.literal {
		s.written = &stream{m: m}
	}
	return s
}

// cut ends the current text, so that no run crosses this point.
func (s *stream) cut() {
	s.size, s.sum, s.hash, s.n, s.word, s.before = 0, 0, 0, 0, 0, 0
	if s.written != nil {
		s.written.cut()
	}
}

// endWord looks for the last two words among the pairs of the reply.
func (s *stream) endWord() {
	if s.word == 0 {
		return
	}
	if p := s.m.pairs[pairHash(s.before, s.word)]; p != nil {
		p.found = true
	}
	s.before, s.word = s.word, 0
}

func pairHash(a, b uint64) uint64 { return a*31 + b }

// read compares one text in pieces, so that a large one is never held twice.
func read[T string | []byte](s *stream, text T) {
	const step = 64 << 10
	for len(text) > 0 {
		end := len(text)
		if end > step {
			end = step
			// Never split an escape or a character.
			if last := string(text[step-16 : step]); strings.ContainsAny(last, "\\%&") || strings.IndexFunc(last, func(r rune) bool { return r >= utf8.RuneSelf }) >= 0 {
				if end = strings.LastIndexAny(string(text[:step]), " ,.") + 1; end == 0 {
					end = len(text)
				}
			}
		}
		s.m.read += end
		if s.m.failed || s.m.read > MaxSource || time.Now().After(s.m.deadline) {
			s.m.failed = true
			return
		}
		piece := string(text[:end])
		if s.written != nil {
			asWritten(piece, s.written.run)
		}
		plain, ok := undo(piece)
		if !ok {
			s.m.failed = true
			return
		}
		normalize(plain, s.push)
		text = text[end:]
	}
	s.endWord()
}

func (s *stream) push(r rune, start, end int, first bool) {
	if len(s.m.pairs) > 0 {
		if first {
			s.endWord()
		}
		s.word = s.word*base + uint64(r)
	}
	s.ring[s.n%maxWindow], s.starts[s.n%maxWindow] = r, first
	if len(s.m.short) > 0 {
		s.n++
		s.shortAt()
		s.n--
	}
	s.run(r, start, end, first)
}

// run looks for long runs only.
func (s *stream) run(r rune, _, _ int, _ bool) {
	m := s.m
	s.ring[s.n%maxWindow] = r
	s.n++
	s.hash = s.hash*base + uint64(r)
	s.sum += weight(r)
	s.size++
	for s.sum >= m.min {
		if slot, mask := bit(s.hash); m.seen[slot]&mask != 0 {
			s.hit()
		}
		oldest := s.ring[(s.n-s.size)%maxWindow]
		s.size--
		s.hash -= uint64(oldest) * powers[s.size]
		s.sum -= weight(oldest)
	}
}

func (s *stream) hit() {
	m := s.m
	at, ok := m.windows[s.hash]
	if !ok {
		return
	}
	left := at[:0]
	for _, i := range at {
		same := int(i)+s.size <= len(m.units)
		for k := 0; same && k < s.size; k++ {
			same = m.units[int(i)+k].r == s.ring[(s.n-s.size+k)%maxWindow]
		}
		if !same {
			left = append(left, i)
			continue
		}
		for k := range s.size {
			m.units[int(i)+k].hit = true
		}
	}
	if len(left) == 0 {
		delete(m.windows, s.hash)
	} else {
		m.windows[s.hash] = left
	}
}

func tail(a, b rune) uint64 { return uint64(a)<<32 | uint64(b) }

// shortAt looks for short patterns that end at the last rune.
func (s *stream) shortAt() {
	last := s.ring[(s.n-1)%maxWindow]
	if s.m.seenEnd[last>>6&(1<<10-1)]&(1<<(last&63)) == 0 {
		return
	}
	before := rune(0)
	if s.n > 1 {
		before = s.ring[(s.n-2)%maxWindow]
	}
	for _, key := range [2]uint64{tail(before, last), tail(0, last)} {
		for _, p := range s.m.short[key] {
			if p.found || len(p.text) > s.n {
				continue
			}
			from := s.n - len(p.text)
			if !p.loose && !s.starts[from%maxWindow] && p.text[0] < 0x2E80 {
				continue // the middle of another word
			}
			same := true
			for k := 0; same && k < len(p.text); k++ {
				same = p.text[k] == s.ring[(from+k)%maxWindow]
			}
			p.found = same
		}
		if before == 0 {
			break
		}
	}
}

// spans turns hits into byte ranges. A run made only of protocol words and known
// names, give or take a "the", is the provider's own vocabulary and stays.
func (m *matcher) spans() []Span {
	var out []Span
	for i := 0; i < len(m.units); {
		if !m.units[i].hit {
			i++
			continue
		}
		j, own, sure := i, 0, false
		for ; j < len(m.units) && m.units[j].hit; j++ {
			if !m.units[j].safe {
				own += weight(m.units[j].r)
				sure = sure || m.units[j].sure
			}
		}
		if own > glue || sure {
			for k := i; k < j; {
				from := k
				for k < j && m.units[k].leaf == m.units[from].leaf {
					k++
				}
				out = append(out, Span{int(m.units[from].start), int(m.units[k-1].end)})
			}
		}
		i = j
	}
	return Merge(out)
}
