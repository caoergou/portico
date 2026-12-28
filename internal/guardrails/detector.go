package guardrails

import (
	"cmp"
	"regexp"
	"slices"
)

// Span marks a detected sensitive byte range [Start, End) in UTF-8 text.
type Span struct {
	Start    int
	End      int
	Category string
	Score    float64
	Source   string
}

// Match is an alias for Span for callers using match terminology.
type Match = Span

// Detector scans UTF-8 text and returns detected sensitive spans.
// Implementations must be safe for concurrent use by multiple goroutines.
type Detector interface {
	Name() string
	Detect(text string) []Span
}

// RuleDetector is the built-in zero-dependency rule detector covering high-confidence
// secrets, optional validated PII (CN ID, Luhn bank card, CN phone, email), and
// admin-supplied Go RE2 regular expressions.
type RuleDetector struct {
	enableSecrets bool
	enablePII     bool
	off           offKinds
	extra         []rule
}

// NewRuleDetector builds a concurrent-safe RuleDetector from policy.
func NewRuleDetector(policy Policy) (*RuleDetector, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	d := &RuleDetector{
		enableSecrets: policy.EnableSecrets,
		enablePII:     policy.EnablePII,
		off:           policy.off(),
	}
	if policy.EnablePII && !d.off[email.category] {
		d.extra = append(d.extra, email)
	}
	for _, expr := range policy.CustomPatterns {
		re, err := regexp.Compile(expr)
		if err != nil || re.MatchString("") {
			return nil, ErrInvalidPattern
		}
		d.extra = append(d.extra, rule{category: "CUSTOM", re: re})
	}
	return d, nil
}

// DefaultDetector returns a built-in detector with high-confidence secrets enabled
// and PII disabled.
func DefaultDetector() Detector {
	return &RuleDetector{enableSecrets: true}
}

// Name identifies the built-in rule detector.
func (d *RuleDetector) Name() string {
	return "rules"
}

// Detect scans text and returns unmerged spans with confidence 1.0.
func (d *RuleDetector) Detect(text string) []Span {
	if d == nil || text == "" {
		return nil
	}
	var raw []span
	if d.enableSecrets {
		raw = d.off.findSecrets(text, raw)
	}
	for _, r := range d.extra {
		raw = r.find(text, raw)
	}
	if d.enablePII {
		raw = personalData(text, d.off, raw)
	}
	if len(raw) == 0 {
		return nil
	}
	out := make([]Span, 0, len(raw))
	for _, h := range raw {
		if h.start == h.end {
			continue
		}
		out = append(out, Span{
			Start:    h.start,
			End:      h.end,
			Category: h.category,
			Score:    1.0,
			Source:   "rules",
		})
	}
	return out
}

// mergeSpans filters, bounds, sorts, and unions overlapping spans so no rule
// can expose another overlapping match's tail.
func mergeSpans(spans []Span, textLen int, minScore float64) []Span {
	if len(spans) == 0 || textLen <= 0 {
		return nil
	}
	filtered := spans[:0]
	for _, sp := range spans {
		if sp.Start < 0 || sp.End <= sp.Start || sp.End > textLen {
			continue
		}
		if minScore > 0 && sp.Score < minScore {
			continue
		}
		if sp.Category == "" {
			sp.Category = "SECRET"
		}
		filtered = append(filtered, sp)
	}
	if len(filtered) == 0 {
		return nil
	}
	if len(filtered) > maxSpans {
		return []Span{{
			Start:    0,
			End:      textLen,
			Category: "SCAN_LIMIT",
			Score:    1.0,
			Source:   "rules",
		}}
	}
	slices.SortStableFunc(filtered, func(a, b Span) int {
		if c := cmp.Compare(a.Start, b.Start); c != 0 {
			return c
		}
		return cmp.Compare(b.End, a.End)
	})
	merged := filtered[:0]
	for _, sp := range filtered {
		if len(merged) == 0 || sp.Start >= merged[len(merged)-1].End {
			merged = append(merged, sp)
			continue
		}
		if sp.End > merged[len(merged)-1].End {
			merged[len(merged)-1].End = sp.End
		}
	}
	return merged
}
