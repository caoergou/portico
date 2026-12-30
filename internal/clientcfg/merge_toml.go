package clientcfg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	// ManagedBlockStart marks the start of a Tollarch-managed block in TOML files.
	ManagedBlockStart = "# >>> tollarch managed >>>"
	// ManagedBlockEnd marks the end of a Tollarch-managed block in TOML files.
	ManagedBlockEnd = "# <<< tollarch managed <<<"

	managedChecksumPrefix = "# tollarch-sha256: "
)

var (
	// ErrManagedBlockModified is returned when an existing Tollarch managed block
	// was modified manually and force is false.
	ErrManagedBlockModified = errors.New("tollarch managed block was modified manually; pass --force to overwrite")
	// ErrManagedBlockMalformed is returned when managed block markers are unpaired,
	// reversed, or duplicated.
	ErrManagedBlockMalformed = errors.New("tollarch managed block markers are malformed")
	// ErrNotYAMLList is returned when a YAML file is not a list with one item per line.
	ErrNotYAMLList = errors.New("the settings file is not a YAML list that tollarch can extend; add the provider by hand")
)

type lineSpan struct {
	start int // byte offset of line start
	end   int // byte offset right after '\n' (or len(src) for last line)
	text  string
}

// MergeTOMLManagedBlock updates or appends the Tollarch managed block inside a TOML file.
// Comments and other tables outside the managed block are preserved verbatim.
// If an existing managed block has a checksum mismatch (manual edit) and force is false,
// ErrManagedBlockModified is returned without modifying the document.
func MergeTOMLManagedBlock(existing []byte, managedContent string, force bool) ([]byte, error) {
	return mergeManagedBlock(existing, managedContent, force, hasLeadingRootKeys(managedContent))
}

// mergeYAMLManagedBlock adds the block to the end of a YAML list. A file that is
// not a list, or would not be one afterwards, stays as it is.
func mergeYAMLManagedBlock(existing []byte, managedContent string, force bool) ([]byte, error) {
	merged, err := mergeManagedBlock(existing, managedContent, force, false)
	if err != nil {
		return nil, err
	}
	// The first document can be a list while the block after it is not part of it.
	var doc, next yaml.Node
	reader := yaml.NewDecoder(bytes.NewReader(merged))
	if err := reader.Decode(&doc); err != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.SequenceNode || reader.Decode(&next) != io.EOF {
		return nil, ErrNotYAMLList
	}
	return merged, nil
}

// WithoutManagedBlock removes a block that nobody changed since it was written.
func WithoutManagedBlock(existing []byte) []byte {
	src := string(existing)
	spans := scanLineSpans(src)
	start := slices.IndexFunc(spans, func(sp lineSpan) bool { return strings.TrimSpace(sp.text) == ManagedBlockStart })
	end := slices.IndexFunc(spans, func(sp lineSpan) bool { return strings.TrimSpace(sp.text) == ManagedBlockEnd })
	if start < 0 || end <= start || verifyManagedBlockIntegrity(spans[start+1:end]) != nil {
		return existing
	}
	return []byte(src[:spans[start].start] + src[spans[end].end:])
}

// mergeManagedBlock replaces the block, or adds it: before the first TOML table
// when it starts with keys that belong to none, otherwise at the end.
func mergeManagedBlock(existing []byte, managedContent string, force, beforeTables bool) ([]byte, error) {
	if containsManagedMarkers(managedContent) {
		return nil, fmt.Errorf("%w: managed content must not contain managed block markers", ErrManagedBlockMalformed)
	}
	src := string(existing)
	spans := scanLineSpans(src)

	var starts, ends []int
	for i, sp := range spans {
		trimmed := strings.TrimSpace(sp.text)
		switch trimmed {
		case ManagedBlockStart:
			starts = append(starts, i)
		case ManagedBlockEnd:
			ends = append(ends, i)
		}
	}

	block := renderManagedBlock(managedContent)

	if len(starts) == 0 && len(ends) == 0 {
		return insertManagedBlock(src, spans, block, beforeTables), nil
	}
	if len(starts) != 1 || len(ends) != 1 || starts[0] >= ends[0] {
		return nil, fmt.Errorf("%w: found %d start marker(s) and %d end marker(s)", ErrManagedBlockMalformed, len(starts), len(ends))
	}

	startIdx := starts[0]
	endIdx := ends[0]
	if !force {
		if err := verifyManagedBlockIntegrity(spans[startIdx+1 : endIdx]); err != nil {
			return nil, err
		}
	}

	prefix := src[:spans[startIdx].start]
	suffix := src[spans[endIdx].end:]

	var b strings.Builder
	b.Grow(len(prefix) + len(block) + len(suffix) + 1)
	b.WriteString(prefix)
	b.WriteString(block)
	if len(suffix) == 0 {
		b.WriteByte('\n')
	} else {
		b.WriteByte('\n')
		b.WriteString(suffix)
		if !strings.HasSuffix(suffix, "\n") {
			b.WriteByte('\n')
		}
	}
	return []byte(b.String()), nil
}

func renderManagedBlock(managedContent string) string {
	normalized := normalizeManagedBody(managedContent)
	sum := sha256Hex(normalized)

	var b strings.Builder
	b.WriteString(ManagedBlockStart)
	b.WriteByte('\n')
	b.WriteString(managedChecksumPrefix)
	b.WriteString(sum)
	if normalized != "" {
		b.WriteByte('\n')
		b.WriteString(normalized)
	}
	b.WriteByte('\n')
	b.WriteString(ManagedBlockEnd)
	return b.String()
}

func containsManagedMarkers(content string) bool {
	for _, sp := range scanLineSpans(content) {
		trimmed := strings.TrimSpace(sp.text)
		if trimmed == ManagedBlockStart || trimmed == ManagedBlockEnd {
			return true
		}
	}
	return false
}

func hasLeadingRootKeys(managedContent string) bool {
	for _, sp := range scanLineSpans(managedContent) {
		trimmed := strings.TrimSpace(sp.text)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		return !strings.HasPrefix(trimmed, "[")
	}
	return false
}

func firstTableLineOffset(spans []lineSpan) (int, bool) {
	for _, sp := range spans {
		trimmed := strings.TrimSpace(sp.text)
		if strings.HasPrefix(trimmed, "[") {
			return sp.start, true
		}
	}
	return 0, false
}

func insertManagedBlock(src string, spans []lineSpan, block string, beforeTables bool) []byte {
	if len(src) == 0 {
		return []byte(block + "\n")
	}
	if beforeTables {
		if offset, ok := firstTableLineOffset(spans); ok {
			prefix := src[:offset]
			suffix := src[offset:]
			var b strings.Builder
			b.Grow(len(src) + len(block) + 4)
			b.WriteString(prefix)
			if len(prefix) > 0 && !strings.HasSuffix(prefix, "\n") {
				b.WriteByte('\n')
			}
			if strings.TrimSpace(prefix) != "" && !strings.HasSuffix(prefix, "\n\n") {
				b.WriteByte('\n')
			}
			b.WriteString(block)
			b.WriteString("\n\n")
			b.WriteString(suffix)
			if !strings.HasSuffix(suffix, "\n") {
				b.WriteByte('\n')
			}
			return []byte(b.String())
		}
	}
	var b strings.Builder
	b.Grow(len(src) + len(block) + 3)
	b.WriteString(src)
	if !strings.HasSuffix(src, "\n") {
		b.WriteByte('\n')
	}
	if strings.TrimSpace(src) != "" && !strings.HasSuffix(src, "\n\n") {
		b.WriteByte('\n')
	}
	b.WriteString(block)
	b.WriteByte('\n')
	return []byte(b.String())
}

func verifyManagedBlockIntegrity(inner []lineSpan) error {
	if len(inner) == 0 {
		return ErrManagedBlockModified
	}
	firstLine := strings.TrimRight(inner[0].text, "\r")
	if !strings.HasPrefix(firstLine, managedChecksumPrefix) {
		return ErrManagedBlockModified
	}
	recorded := strings.TrimSpace(strings.TrimPrefix(firstLine, managedChecksumPrefix))
	if len(recorded) != 64 {
		return ErrManagedBlockModified
	}

	bodyLines := make([]string, 0, len(inner)-1)
	for _, sp := range inner[1:] {
		bodyLines = append(bodyLines, strings.TrimRight(sp.text, "\r"))
	}
	actual := sha256Hex(strings.Join(bodyLines, "\n"))
	if actual != recorded {
		return ErrManagedBlockModified
	}
	return nil
}

func normalizeManagedBody(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Trim(s, "\n")
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func scanLineSpans(src string) []lineSpan {
	if src == "" {
		return nil
	}
	var spans []lineSpan
	start := 0
	for i := 0; i < len(src); i++ {
		if src[i] == '\n' {
			spans = append(spans, lineSpan{
				start: start,
				end:   i + 1,
				text:  strings.TrimRight(src[start:i], "\r"),
			})
			start = i + 1
		}
	}
	if start < len(src) {
		spans = append(spans, lineSpan{
			start: start,
			end:   len(src),
			text:  strings.TrimRight(src[start:], "\r"),
		})
	}
	return spans
}
