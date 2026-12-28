package archive

import (
	"encoding/json"
	"regexp"
	"strings"
)

// RedactedValue replaces secret headers, keys, and tokens before persistence.
const RedactedValue = "[REDACTED]"

var sensitiveHeaderNames = map[string]struct{}{
	"authorization":       {},
	"proxy-authorization": {},
	"x-api-key":           {},
	"api-key":             {},
	"x-goog-api-key":      {},
	"cookie":              {},
	"set-cookie":          {},
}

var sensitiveFieldNames = map[string]struct{}{
	"api_key":       {},
	"api-key":       {},
	"apikey":        {},
	"authorization": {},
	"cookie":        {},
	"set-cookie":    {},
	"password":      {},
	"passphrase":    {},
	"secret":        {},
	"access_token":  {},
	"refresh_token": {},
	"id_token":      {},
	"auth_token":    {},
	"client_secret": {},
	"private_key":   {},
	"credential":    {},
}

var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)Bearer\s+[A-Za-z0-9._\-+/=]{8,}`),
	regexp.MustCompile(`\bptc_[A-Za-z0-9_\-]{8,}\b`),
	regexp.MustCompile(`\bpti_[A-Za-z0-9_\-]{8,}\b`),
	regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{8,}\b`),
	regexp.MustCompile(`\bsk-[A-Za-z0-9_\-]{8,}\b`),
	regexp.MustCompile(`\bpk-[A-Za-z0-9_\-]{8,}\b`),
	regexp.MustCompile(`\bghp_[A-Za-z0-9]{16,}\b`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{16,}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{10,}\b`),
	regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9\-]{10,}\b`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bASIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{20,}\b`),
	regexp.MustCompile(`(?i)\b(api_key|api-key|apikey|token|secret|password|passphrase|credential)=([^&\s"']+)`),
}

func isSensitiveHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if _, ok := sensitiveHeaderNames[lower]; ok {
		return true
	}
	return strings.Contains(lower, "secret") ||
		strings.Contains(lower, "token") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "api-key") ||
		strings.Contains(lower, "api_key") ||
		strings.Contains(lower, "apikey") ||
		strings.Contains(lower, "credential")
}

func isSensitiveField(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if _, ok := sensitiveFieldNames[lower]; ok {
		return true
	}
	return strings.Contains(lower, "secret") ||
		strings.Contains(lower, "token") ||
		strings.Contains(lower, "password") ||
		strings.Contains(lower, "passphrase") ||
		strings.Contains(lower, "api_key") ||
		strings.Contains(lower, "api-key") ||
		strings.Contains(lower, "apikey") ||
		strings.Contains(lower, "private_key") ||
		strings.Contains(lower, "credential") ||
		strings.Contains(lower, "authorization") ||
		strings.Contains(lower, "cookie")
}

// RedactHeaders returns a copy of headers with credentials and auth values stripped.
func RedactHeaders(headers map[string]string) map[string]string {
	if len(headers) == 0 {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if isSensitiveHeader(k) {
			out[k] = RedactedValue
			continue
		}
		out[k] = RedactString(v)
	}
	return out
}

// RedactString masks known API key and bearer token patterns in s.
func RedactString(s string) string {
	if s == "" {
		return ""
	}
	out := s
	for i, re := range secretPatterns {
		if i == len(secretPatterns)-1 {
			out = re.ReplaceAllString(out, "${1}="+RedactedValue)
			continue
		}
		out = re.ReplaceAllString(out, RedactedValue)
	}
	return out
}

func redactJSONOrString(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		var parsed any
		if err := json.Unmarshal([]byte(raw), &parsed); err == nil {
			redacted := RedactAny(parsed)
			if b, err := json.Marshal(redacted); err == nil {
				return string(b)
			}
		}
	}
	return RedactString(raw)
}

// RedactAny recursively redacts sensitive keys and string values in structured data.
func RedactAny(v any) any {
	switch val := v.(type) {
	case string:
		return RedactString(val)
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if isSensitiveField(k) {
				out[k] = RedactedValue
				continue
			}
			out[k] = RedactAny(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = RedactAny(item)
		}
		return out
	default:
		return v
	}
}

// RedactRecord returns a copy of r safe to write to disk or return to callers.
func RedactRecord(r Record) Record {
	out := r
	out.ExternalID = RedactString(r.ExternalID)
	out.IncompleteReason = sanitizeReason(r.IncompleteReason)
	out.RequestHeaders = RedactHeaders(r.RequestHeaders)
	out.ResponseHeaders = RedactHeaders(r.ResponseHeaders)
	out.ResponseText = redactJSONOrString(r.ResponseText)
	out.Reasoning = RedactString(r.Reasoning)
	if len(r.Messages) > 0 {
		out.Messages = make([]Message, len(r.Messages))
		for i, m := range r.Messages {
			out.Messages[i] = Message{
				Role:    m.Role,
				Content: redactJSONOrString(m.Content),
			}
		}
	}
	if len(r.ToolCalls) > 0 {
		out.ToolCalls = make([]ToolCall, len(r.ToolCalls))
		for i, tc := range r.ToolCalls {
			out.ToolCalls[i] = ToolCall{
				ID:        tc.ID,
				Name:      tc.Name,
				Arguments: redactJSONOrString(tc.Arguments),
			}
		}
	}
	if len(r.Metadata) > 0 {
		out.Metadata = RedactAny(r.Metadata).(map[string]any)
	}
	return out
}

var unixPathRE = regexp.MustCompile(`(?:/[A-Za-z0-9._\-]+){2,}`)

func sanitizeReason(s string) string {
	if s == "" {
		return ""
	}
	redacted := RedactString(s)
	return unixPathRE.ReplaceAllString(redacted, "[PATH]")
}
