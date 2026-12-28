package provider

import (
	"net/url"
	"strings"
)

// SanitizeEndpointBaseURL strips accidental trailing operation segments (such as
// /chat/completions, /v1/messages, /responses, /embeddings, /rerank, /decisions,
// or /models) when an operator pastes a full inference endpoint instead of an
// API base URL. Invalid URLs or URLs carrying query/fragment components are
// returned trimmed without rewriting so downstream validators report exact errors.
func SanitizeEndpointBaseURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "{") {
		return strings.TrimRight(trimmed, "/")
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return strings.TrimRight(trimmed, "/")
	}
	p := strings.TrimRight(u.Path, "/")
	lower := strings.ToLower(p)
	for _, anthropicOp := range []string{"/v1/messages/count_tokens", "/v1/messages"} {
		if strings.HasSuffix(lower, anthropicOp) {
			u.Path = p[:len(p)-len(anthropicOp)]
			return strings.TrimRight(u.String(), "/")
		}
	}
	for _, op := range []string{
		"/chat/completions",
		"/messages/count_tokens",
		"/messages",
		"/responses",
		"/embeddings",
		"/rerank",
		"/decisions",
		"/models",
	} {
		if strings.HasSuffix(lower, op) {
			u.Path = p[:len(p)-len(op)]
			return strings.TrimRight(u.String(), "/")
		}
	}
	u.Path = p
	return strings.TrimRight(u.String(), "/")
}
