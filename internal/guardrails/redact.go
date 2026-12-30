package guardrails

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
)

// RestoreMap holds the single-request in-memory reverse mapping from
// deterministic placeholder to raw secret. It must never be persisted to disk,
// databases, or logs.
type RestoreMap map[string]string

// RedactResult contains zero-plaintext metadata about a guardrail pass.
// Raw secret values, matched substrings, and custom patterns never enter it.
type RedactResult struct {
	Action         Action
	RedactedCount  int
	RuleCategories []string
	// CategoryCounts splits RedactedCount by category.
	CategoryCounts map[string]int
	// Unchecked lists the kinds that were off for this request.
	Unchecked []string
	Blocked   bool
}

// Redactor applies a Policy and one or more Detectors to outbound plain text
// or JSON payloads. It is immutable after creation and safe for concurrent use.
type Redactor struct {
	policy    Policy
	key       []byte
	detectors []Detector
}

// NewRedactor constructs a concurrent-safe Redactor.
// When policy.Action is ActionRedactRestore or ActionRedactOnly, derivedKey
// must be a non-empty, non-zero key (typically produced by DeriveGuardrailKey).
func NewRedactor(policy Policy, derivedKey []byte, extraDetectors ...Detector) (*Redactor, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	needsKey := policy.Action == ActionRedactRestore || policy.Action == ActionRedactOnly
	if needsKey && isZeroKey(derivedKey) {
		return nil, ErrInvalidGuardrailKey
	}
	if len(derivedKey) > 0 && isZeroKey(derivedKey) {
		return nil, ErrInvalidGuardrailKey
	}

	var keyCopy []byte
	if len(derivedKey) > 0 {
		keyCopy = append([]byte(nil), derivedKey...)
	}

	var detectors []Detector
	if policy.Action != ActionOff {
		detectors = make([]Detector, 0, 1+len(extraDetectors))
		if policy.EnableSecrets || policy.EnablePII || len(policy.CustomPatterns) > 0 {
			rd, err := NewRuleDetector(policy)
			if err != nil {
				return nil, err
			}
			detectors = append(detectors, rd)
		}
		for _, d := range extraDetectors {
			if d != nil {
				detectors = append(detectors, d)
			}
		}
	}

	return &Redactor{
		policy:    policy,
		key:       keyCopy,
		detectors: detectors,
	}, nil
}

// Policy returns a copy of the configured policy.
func (r *Redactor) Policy() Policy {
	p := r.policy
	p.OffKinds = slices.Clone(p.OffKinds)
	p.CustomPatterns = slices.Clone(p.CustomPatterns)
	return p
}

// Redact scans and applies the configured policy to a plain-text UTF-8 payload.
func (r *Redactor) Redact(principalID string, input []byte) ([]byte, RestoreMap, RedactResult, error) {
	res := RedactResult{Action: r.policy.Action}
	if r.policy.Action == ActionOff || len(input) == 0 || len(r.detectors) == 0 {
		return input, nil, res, nil
	}

	text := string(input)
	spans := r.detectMerged(text)
	if len(spans) == 0 {
		return input, nil, res, nil
	}

	var categories []string
	var restoreMap RestoreMap
	if r.policy.Action == ActionRedactRestore {
		restoreMap = make(RestoreMap, len(spans))
	}

	var out bytes.Buffer
	if r.policy.Action == ActionRedactRestore || r.policy.Action == ActionRedactOnly {
		out.Grow(len(input) + len(spans)*16)
	}

	cursor := 0
	for _, sp := range spans {
		categories = append(categories, sp.Category)
		res.RedactedCount++
		if r.policy.Action == ActionRedactRestore || r.policy.Action == ActionRedactOnly {
			out.WriteString(text[cursor:sp.Start])
			rawSecret := text[sp.Start:sp.End]
			placeholder, err := FormatPlaceholder(r.key, principalID, sp.Category, rawSecret)
			if err != nil {
				return nil, nil, RedactResult{Action: r.policy.Action}, err
			}
			out.WriteString(placeholder)
			if restoreMap != nil {
				restoreMap[placeholder] = rawSecret
			}
			cursor = sp.End
		}
	}

	res.CategoryCounts = countEach(categories) // before uniqueSorted, which reuses the slice
	res.RuleCategories = uniqueSorted(categories)

	switch r.policy.Action {
	case ActionRedactRestore:
		out.WriteString(text[cursor:])
		return out.Bytes(), restoreMap, res, nil
	case ActionRedactOnly:
		out.WriteString(text[cursor:])
		return out.Bytes(), nil, res, nil
	case ActionAudit:
		return input, nil, res, nil
	case ActionBlock:
		res.Blocked = true
		return nil, nil, res, nil
	default:
		return nil, nil, RedactResult{Action: r.policy.Action}, ErrInvalidAction
	}
}

// RedactJSON scans and redacts sensitive fragments strictly inside JSON string
// values while preserving JSON structure, field order, numbers, and validity.
// Escaped sequences (such as \n or \" inside multi-line PEM keys) are decoded
// prior to detection and re-encoded cleanly as valid JSON strings.
func (r *Redactor) RedactJSON(principalID string, rawJSON []byte) ([]byte, RestoreMap, RedactResult, error) {
	if !json.Valid(rawJSON) {
		return nil, nil, RedactResult{Action: r.policy.Action}, ErrInvalidJSON
	}
	res := RedactResult{Action: r.policy.Action}
	if r.policy.Action == ActionOff || len(r.detectors) == 0 {
		return rawJSON, nil, res, nil
	}

	var restoreMap RestoreMap
	if r.policy.Action == ActionRedactRestore {
		restoreMap = make(RestoreMap)
	}
	var categories []string
	count := 0

	out, changed, err := r.redactJSONBytes(principalID, rawJSON, 0, &restoreMap, &categories, &count)
	if err != nil {
		return nil, nil, RedactResult{Action: r.policy.Action}, err
	}
	if count == 0 {
		return rawJSON, nil, res, nil
	}

	res.RedactedCount = count
	res.CategoryCounts = countEach(categories) // before uniqueSorted, which reuses the slice
	res.RuleCategories = uniqueSorted(categories)

	switch r.policy.Action {
	case ActionRedactRestore:
		if !changed {
			return rawJSON, nil, res, nil
		}
		return out, restoreMap, res, nil
	case ActionRedactOnly:
		if !changed {
			return rawJSON, nil, res, nil
		}
		return out, nil, res, nil
	case ActionAudit:
		return rawJSON, nil, res, nil
	case ActionBlock:
		res.Blocked = true
		return nil, nil, res, nil
	default:
		return nil, nil, RedactResult{Action: r.policy.Action}, ErrInvalidAction
	}
}

func (r *Redactor) redactJSONBytes(
	principalID string,
	rawJSON []byte,
	depth int,
	restoreMap *RestoreMap,
	categories *[]string,
	count *int,
) ([]byte, bool, error) {
	const maxNestedJSONDepth = 1

	var out bytes.Buffer
	copied := 0
	changed := false
	shouldReplace := r.policy.Action == ActionRedactRestore || r.policy.Action == ActionRedactOnly

	for i := 0; i < len(rawJSON); {
		if rawJSON[i] != '"' {
			// Inside nested user JSON (depth > 0), also scan unquoted numeric tokens
			// (e.g. {"phone": 13912345678}) so numeric PII cannot bypass detection.
			if depth > 0 && ((rawJSON[i] >= '0' && rawJSON[i] <= '9') || rawJSON[i] == '-') {
				numStart := i
				numEnd := scanJSONNumberEnd(rawJSON, numStart)
				i = numEnd
				numStr := string(rawJSON[numStart:numEnd])
				spans := r.detectMerged(numStr)
				if len(spans) == 0 {
					continue
				}
				var replaced strings.Builder
				if shouldReplace {
					replaced.Grow(len(numStr) + len(spans)*16)
				}
				cursor := 0
				for _, sp := range spans {
					*categories = append(*categories, sp.Category)
					*count++
					if shouldReplace {
						replaced.WriteString(numStr[cursor:sp.Start])
						rawSecret := numStr[sp.Start:sp.End]
						placeholder, err := FormatPlaceholder(r.key, principalID, sp.Category, rawSecret)
						if err != nil {
							return nil, false, err
						}
						replaced.WriteString(placeholder)
						if *restoreMap != nil {
							(*restoreMap)[placeholder] = rawSecret
						}
						cursor = sp.End
					}
				}
				if shouldReplace {
					replaced.WriteString(numStr[cursor:])
					if !changed {
						out.Grow(len(rawJSON) + 64)
						changed = true
					}
					out.Write(rawJSON[copied:numStart])
					out.Write(appendJSONString(nil, replaced.String()))
					copied = numEnd
				}
				continue
			}
			i++
			continue
		}
		strStart := i
		strEnd := scanJSONStringEnd(rawJSON, strStart)
		i = strEnd

		// Skip top-level protocol object keys (depth == 0), but still scan object keys
		// inside nested user JSON payloads (depth > 0).
		if depth == 0 && isJSONObjectKey(rawJSON, strEnd) {
			continue
		}

		rawToken := rawJSON[strStart:strEnd]
		inner := rawToken[1 : len(rawToken)-1]
		hasEscape := bytes.IndexByte(inner, '\\') >= 0

		var decoded string
		if !hasEscape {
			decoded = string(inner)
		} else {
			if err := json.Unmarshal(rawToken, &decoded); err != nil {
				return nil, false, ErrInvalidJSON
			}
		}

		if decoded == "" {
			continue
		}

		// Handle one layer of JSON encoded inside a JSON string (e.g., tool call arguments).
		if depth < maxNestedJSONDepth && hasEscape {
			trimmed := strings.TrimSpace(decoded)
			if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(decoded)) {
				nestedOut, nestedChanged, err := r.redactJSONBytes(principalID, []byte(decoded), depth+1, restoreMap, categories, count)
				if err != nil {
					return nil, false, err
				}
				if nestedChanged && shouldReplace {
					if !changed {
						out.Grow(len(rawJSON) + 64)
						changed = true
					}
					out.Write(rawJSON[copied:strStart])
					out.Write(appendJSONString(nil, string(nestedOut)))
					copied = strEnd
				}
				continue
			}
		}

		spans := r.detectMerged(decoded)
		if len(spans) == 0 {
			continue
		}

		var replaced strings.Builder
		if shouldReplace {
			replaced.Grow(len(decoded) + len(spans)*16)
		}
		cursor := 0
		for _, sp := range spans {
			*categories = append(*categories, sp.Category)
			*count++
			if shouldReplace {
				replaced.WriteString(decoded[cursor:sp.Start])
				rawSecret := decoded[sp.Start:sp.End]
				placeholder, err := FormatPlaceholder(r.key, principalID, sp.Category, rawSecret)
				if err != nil {
					return nil, false, err
				}
				replaced.WriteString(placeholder)
				if *restoreMap != nil {
					(*restoreMap)[placeholder] = rawSecret
				}
				cursor = sp.End
			}
		}
		if shouldReplace {
			replaced.WriteString(decoded[cursor:])
			if !changed {
				out.Grow(len(rawJSON) + 64)
				changed = true
			}
			out.Write(rawJSON[copied:strStart])
			out.Write(appendJSONString(nil, replaced.String()))
			copied = strEnd
		}
	}

	if !changed {
		return rawJSON, false, nil
	}
	out.Write(rawJSON[copied:])
	return out.Bytes(), true, nil
}

func (r *Redactor) detectMerged(text string) []Span {
	var all []Span
	for _, d := range r.detectors {
		if hits := d.Detect(text); len(hits) > 0 {
			all = append(all, hits...)
		}
	}
	return mergeSpans(all, len(text), r.policy.MinScore)
}

func countEach(items []string) map[string]int {
	if len(items) == 0 {
		return nil
	}
	out := map[string]int{}
	for _, item := range items {
		out[item]++
	}
	return out
}

func uniqueSorted(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	slices.Sort(items)
	return slices.Compact(items)
}

// scanJSONStringEnd returns the index immediately after the closing '"' of a
// valid JSON string starting at start.
func scanJSONStringEnd(data []byte, start int) int {
	for i := start + 1; i < len(data); i++ {
		switch data[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return len(data)
}

func isJSONObjectKey(data []byte, afterString int) bool {
	for i := afterString; i < len(data); i++ {
		switch data[i] {
		case ' ', '\t', '\r', '\n':
			continue
		case ':':
			return true
		default:
			return false
		}
	}
	return false
}

// appendJSONString encodes s as an RFC 8259 JSON string literal without HTML-escaping
// '<', '>', or '&', so placeholders like <<TOLLARCH_SECRET_...>> remain literal.
func appendJSONString(dst []byte, s string) []byte {
	dst = append(dst, '"')
	dst = appendJSONStringContent(dst, s)
	dst = append(dst, '"')
	return dst
}

// appendJSONStringContent appends s escaped for placement inside a JSON string
// literal (without surrounding quotes).
func appendJSONStringContent(dst []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		if start < i {
			dst = append(dst, s[start:i]...)
		}
		switch c {
		case '"':
			dst = append(dst, '\\', '"')
		case '\\':
			dst = append(dst, '\\', '\\')
		case '\b':
			dst = append(dst, '\\', 'b')
		case '\f':
			dst = append(dst, '\\', 'f')
		case '\n':
			dst = append(dst, '\\', 'n')
		case '\r':
			dst = append(dst, '\\', 'r')
		case '\t':
			dst = append(dst, '\\', 't')
		default:
			dst = append(dst, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0x0f])
		}
		start = i + 1
	}
	if start < len(s) {
		dst = append(dst, s[start:]...)
	}
	return dst
}

// scanJSONNumberEnd returns the index immediately after a JSON number token starting at start.
func scanJSONNumberEnd(data []byte, start int) int {
	i := start
	for i < len(data) {
		c := data[i]
		if (c >= '0' && c <= '9') || c == '-' || c == '+' || c == '.' || c == 'e' || c == 'E' {
			i++
			continue
		}
		break
	}
	return i
}
