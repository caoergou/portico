// Package guardrails scans decoded text before model egress.
package guardrails

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type Action string

const (
	Block  Action = "block"
	Redact Action = "redact"
	Audit  Action = "audit"
)

// Result contains only the first fixed category and the number of disjoint
// matches. Text, expressions, and matched values never enter this metadata.
type Result struct {
	Category string
	Count    int
}

type rule struct {
	category, hint string
	re             *regexp.Regexp
}

// Go's \b treats underscores as word characters, including Markdown emphasis.
const secretBoundary = `(?:\b|_)`
const databaseScheme = `(?i)` + secretBoundary + `(?:postgres(?:ql)?|mysql|rediss?|mongodb(?:\+srv)?)://`

var secrets = []rule{
	{"PRIVATE_KEY", "", regexp.MustCompile(`(?s)-----BEGIN (?:[A-Z0-9]+ )*PRIVATE KEY-----.*?-----END (?:[A-Z0-9]+ )*PRIVATE KEY-----`)},
	{"AWS_ACCESS_KEY", "AKIA", regexp.MustCompile(`AKIA[A-Z0-9]{16}` + secretBoundary)},
	{"AWS_ACCESS_KEY", "ASIA", regexp.MustCompile(`ASIA[A-Z0-9]{16}` + secretBoundary)},
	{"GITHUB_TOKEN", "ghp_", regexp.MustCompile(`ghp_[A-Za-z0-9]{36,}`)},
	{"GITHUB_TOKEN", "github_pat_", regexp.MustCompile(`github_pat_[A-Za-z0-9_]{36,}`)},
	{"AI_KEY", "sk-", regexp.MustCompile(secretBoundary + `sk-(?:[A-Za-z0-9]{20,}[\w-]*|(?:proj|ant|svcacct|admin|or-v1)-[\w-]{16,})`)},
	{"GOOGLE_KEY", "AIza", regexp.MustCompile(secretBoundary + `AIza[\w-]{35}`)},
	{"SLACK_TOKEN", "xox", regexp.MustCompile(`xox[baprs]-[A-Za-z0-9-]{20,}`)},
	{"STRIPE_KEY", "k_live_", regexp.MustCompile(`[sr]k_live_[A-Za-z0-9]{20,}`)},
	{"STRIPE_KEY", "k_test_", regexp.MustCompile(`[sr]k_test_[A-Za-z0-9]{20,}`)},
	{"TOLLARCH_KEY", "ptc_", regexp.MustCompile(`ptc_[A-Za-z0-9]{24,}`)},
	{"TOLLARCH_KEY", "tla_", regexp.MustCompile(`tla_[A-Za-z0-9]{24,}`)},
	{"DATABASE_URL", "@", regexp.MustCompile(databaseScheme + `[^\s:/?#@]*:[^\s/?#@]+@[\pL\pN._:/?&=+%#@~\[\]-]+`)},
	{"DATABASE_URL", "?", regexp.MustCompile(databaseScheme + `[^\s?#]*\?(?:[^\s#]*&)?password=[\pL\pN!$'()*+,;=:@/?%._~\[\]-]+`)},
}

// Scanner is safe to share. Its zero value detects built-in secrets only.
type Scanner struct {
	pii   bool
	off   offKinds
	extra []rule
}

// New enables optional PII checks and precompiles caller-supplied Go regexps.
func New(pii bool, custom ...string) (*Scanner, error) {
	s := &Scanner{pii: pii}
	if pii {
		s.extra = append(s.extra, email)
	}
	for _, expr := range custom {
		re, err := regexp.Compile(expr)
		if err != nil || re.MatchString("") {
			return nil, errors.New("invalid or empty guardrail pattern")
		}
		s.extra = append(s.extra, rule{"CUSTOM", "", re})
	}
	return s, nil
}

type span struct {
	start, end int
	category   string
}

// Bound intermediate storage even for a custom regexp matching every byte.
// Overflow treats the entire fragment as one sensitive value.
const maxSpans = 4096

// Scan applies action to one fragment. Offset counts prior matches in this
// request for placeholder numbering. Unknown actions behave like Block.
func (s Scanner) Scan(text string, action Action, offset int) (string, Result) {
	hits := s.off.findSecrets(text, nil)
	for _, r := range s.extra {
		hits = r.find(text, hits)
	}
	if s.pii {
		hits = personalData(text, s.off, hits)
	}
	if len(hits) > maxSpans {
		hits = []span{{0, len(text), "SCAN_LIMIT"}}
	}
	hits = slices.DeleteFunc(hits, func(h span) bool { return h.start == h.end })
	if len(hits) == 0 {
		return text, Result{}
	}
	slices.SortStableFunc(hits, func(a, b span) int {
		return cmp.Compare(a.start, b.start)
	})
	result := Result{Category: hits[0].category}
	var out strings.Builder
	end := 0
	for _, h := range hits {
		// Union overlapping spans so neither rule can expose the other's tail.
		if h.start >= end {
			result.Count++
			if action == Redact {
				out.WriteString(text[end:h.start])
				out.WriteString("[REDACTED:" + h.category + "#" + strconv.Itoa(offset+result.Count) + "]")
			}
		}
		end = max(end, h.end)
	}
	switch action {
	case Redact:
		out.WriteString(text[end:])
		return out.String(), result
	case Audit:
		return text, result
	default:
		return "", result
	}
}

// Single-token rules supply a literal hint. Only run their regexps on
// whitespace-delimited words containing that hint. PEM and custom rules
// can span several lines and always see the original fragment.
func (r rule) find(text string, hits []span) []span {
	for pos := 0; pos < len(text) && len(hits) <= maxSpans; {
		start, end := 0, len(text)
		if r.hint != "" {
			i := strings.Index(text[pos:], r.hint)
			if i < 0 {
				break
			}
			start, end = pos+i, pos+i+len(r.hint)
			for start > pos && text[start-1] > ' ' {
				start--
			}
			for end < len(text) && text[end] > ' ' {
				end++
			}
		}
		for _, m := range r.re.FindAllStringIndex(text[start:end], maxSpans+1-len(hits)) {
			if r.category == "AWS_ACCESS_KEY" && text[start+m[1]-1] == '_' {
				m[1]--
			}
			hits = append(hits, span{start + m[0], start + m[1], r.category})
		}
		pos = end
	}
	return hits
}
