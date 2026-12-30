package affinity

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	signal2026FallbackDomain = "tollarch:affinity:v2:fallback_prefix"

	// DefaultMinFallbackPrefixBytes is the minimum combined byte length of
	// (tools + system + first_user_msg_256B) required to emit a fallback prefix
	// fingerprint. Shorter prompts return no affinity key and use normal LB.
	DefaultMinFallbackPrefixBytes = 64

	// FallbackFirstUserMsgMaxBytes caps how much of the first user message is
	// hashed in the stateless fallback fingerprint.
	FallbackFirstUserMsgMaxBytes = 256

	// DefaultCacheTTL is the default upstream prompt-cache TTL used by the
	// cache-break root-cause classifier when callers do not override it.
	DefaultCacheTTL = 5 * time.Minute

	// DefaultCacheHitThreshold is the minimum cache hit ratio required to
	// classify a turn as eligible_cache_hit.
	DefaultCacheHitThreshold = 0.5
)

// SignalSource2026 identifies which tier of the 2026 client signal priority
// matrix produced the affinity key.
type SignalSource2026 string

const (
	SignalNone                     SignalSource2026 = ""
	SignalClaudeCodeHeader         SignalSource2026 = "claude_code_header"
	SignalAnthropicMetadataSession SignalSource2026 = "anthropic_metadata_session"
	SignalCodexSessionHeader       SignalSource2026 = "codex_session_header"
	SignalAgentSessionHeader       SignalSource2026 = "agent_session_header"
	SignalClientRequestID          SignalSource2026 = "client_request_id"
	SignalPromptCacheOrConv        SignalSource2026 = "prompt_cache_or_conversation"
	SignalFallbackPrefixHash       SignalSource2026 = "fallback_prefix_hash"
)

// SignalInput2026 carries inbound HTTP headers and parsed body metadata used
// by the 2026 client signal priority matrix.
//
// Strict isolation rules:
//   - PrincipalID is required for tenant/member isolation; empty PrincipalID
//     always fails closed so cross-tenant keys can never be conflated.
//   - Bare Anthropic metadata.user_id values (without embedded session_id) are
//     rejected.
//   - SDK default headers (x-stainless-*) are ignored.
//   - Full messages[] history must never be hashed; only FirstUserMessage
//     truncated to 256 bytes is used in the fallback tier.
type SignalInput2026 struct {
	// Required tenant/member isolation boundary.
	OrgID       string
	PrincipalID string
	PublicModel string

	// Inbound HTTP headers (case-insensitive matching).
	Headers map[string]string

	// Parsed body fields.
	AnthropicMetadataUserID string
	PromptCacheKey          string
	ConversationID          string

	// Explicit allowlist flag or client identifier for X-Client-Request-Id
	// (only trusted for explicit-session clients such as Pi).
	AllowClientRequestID bool
	ClientName           string

	// Subagent discriminator: isolates subagent traffic from parent session.
	IsSubagent bool
	SubagentID string

	// Fallback prefix inputs (Priority 6: Cherry Studio / Open WebUI / Dify).
	CanonicalToolsJSON    string
	CanonicalSystemPrompt string
	FirstUserMessage      string

	// Optional override for minimum fallback prefix length (defaults to DefaultMinFallbackPrefixBytes).
	MinFallbackPrefixBytes int
}

// ExtractSignal2026 resolves the highest-priority session signal according to
// the 2026 client signal priority matrix:
//  1. X-Claude-Code-Session-Id header -> "claude:<id>"
//  2. Anthropic body.metadata.user_id embedded session_id (JSON or "..._session_<id>";
//     bare user IDs like "user_123" are strictly rejected)
//  3. Session-Id / session-id / thread-id headers (Codex CLI & compatible clients)
//  4. X-Session-Id / X-Session-Affinity / x-opencode-session / x-gemini-session-id headers
//  5. X-Client-Request-Id (only for explicit-session clients like Pi) or
//     body.prompt_cache_key / body.conversation.id
//  6. Fallback prefix digest: sha256(org | principal_id | model | canonical(tools) |
//     canonical(system) | first_user_msg_256B), gated by minimum prefix length.
//
// Callers should prefer ExtractSignalFingerprint2026 so raw session keys are
// immediately bound to the tenant/principal and irreversibly hashed.
func ExtractSignal2026(input SignalInput2026) (string, SignalSource2026, bool) {
	principal := strings.TrimSpace(input.PrincipalID)
	if principal == "" {
		return "", SignalNone, false
	}

	base, source := extractBaseSignal2026(input, principal)
	if base == "" {
		return "", SignalNone, false
	}

	subKind := "main"
	subID := strings.TrimSpace(input.SubagentID)
	if subID != "" {
		subKind = "subagent_id"
	} else if input.IsSubagent {
		subKind = "subagent_anon"
	}

	var b strings.Builder
	for _, part := range []string{string(source), base, subKind, subID} {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
		b.WriteByte('|')
	}
	return b.String(), source, true
}

// ExtractSignalFingerprint2026 extracts the highest-priority 2026 client signal
// and immediately binds it to (OrgID, PrincipalID) via an irreversible HMAC-SHA256
// fingerprint. Returns ("", SignalNone, false) if PrincipalID is empty or no
// valid signal is present.
func ExtractSignalFingerprint2026(input SignalInput2026) (string, SignalSource2026, bool) {
	raw, source, ok := ExtractSignal2026(input)
	if !ok {
		return "", SignalNone, false
	}
	tenantKey := buildTenantScopeKey(input.OrgID, input.PrincipalID)
	fp := Fingerprint(tenantKey, raw)
	if fp == "" {
		return "", SignalNone, false
	}
	return fp, source, true
}

func extractBaseSignal2026(input SignalInput2026, principal string) (string, SignalSource2026) {
	// 1. X-Claude-Code-Session-Id -> claude:<id>
	if v := lookupSafeHeader(input.Headers, "x-claude-code-session-id"); v != "" {
		return "claude:" + v, SignalClaudeCodeHeader
	}

	// 2. Anthropic body.metadata.user_id embedded session_id (reject bare user_id).
	if sid, ok := extractAnthropicMetadataSessionID(input.AnthropicMetadataUserID); ok {
		return "anthropic:" + sid, SignalAnthropicMetadataSession
	}

	// 3. Codex CLI & compatible headers: Session-Id / thread-id.
	if v := lookupSafeHeader(input.Headers, "session-id", "thread-id"); v != "" {
		return v, SignalCodexSessionHeader
	}

	// 4. OpenCode, Gemini CLI & general agent headers.
	if v := lookupSafeHeader(input.Headers,
		"x-session-id",
		"x-session-affinity",
		"x-opencode-session",
		"x-gemini-session-id",
	); v != "" {
		return v, SignalAgentSessionHeader
	}

	// 5a. X-Client-Request-Id (restricted to explicit-session clients such as Pi).
	if isExplicitSessionClient(input) {
		if v := lookupSafeHeader(input.Headers, "x-client-request-id"); v != "" {
			return v, SignalClientRequestID
		}
	}

	// 5b. body.prompt_cache_key or body.conversation.id (or explicit header).
	if v := strings.TrimSpace(input.PromptCacheKey); v != "" {
		return "pck:" + v, SignalPromptCacheOrConv
	}
	if v := lookupSafeHeader(input.Headers, "prompt_cache_key", "x-prompt-cache-key"); v != "" {
		return "pck:" + v, SignalPromptCacheOrConv
	}
	if v := strings.TrimSpace(input.ConversationID); v != "" {
		return "conv:" + v, SignalPromptCacheOrConv
	}

	// 6. Fallback prefix fingerprint for stateless clients (Cherry Studio / Open WebUI / Dify).
	tools := canonicalizeJSONOrTrim(input.CanonicalToolsJSON)
	sysPrompt := strings.TrimSpace(input.CanonicalSystemPrompt)
	firstUser := truncateBytes(strings.TrimSpace(input.FirstUserMessage), FallbackFirstUserMsgMaxBytes)

	minBytes := input.MinFallbackPrefixBytes
	if minBytes <= 0 {
		minBytes = DefaultMinFallbackPrefixBytes
	}
	if len(tools)+len(sysPrompt)+len(firstUser) < minBytes {
		return "", SignalNone
	}

	h := sha256.New()
	writeLengthPrefixed(h, signal2026FallbackDomain)
	writeLengthPrefixed(h, strings.TrimSpace(input.OrgID))
	writeLengthPrefixed(h, principal)
	writeLengthPrefixed(h, strings.TrimSpace(input.PublicModel))
	writeLengthPrefixed(h, tools)
	writeLengthPrefixed(h, sysPrompt)
	writeLengthPrefixed(h, firstUser)
	return hex.EncodeToString(h.Sum(nil)), SignalFallbackPrefixHash
}

// extractAnthropicMetadataSessionID parses an embedded session ID from
// Anthropic's metadata.user_id field.
//
// Supported formats:
//   - JSON object containing a non-empty "session_id" string field
//   - Legacy delimited string containing "_session_<id>"
//
// Bare user identifiers such as "user_123" return ("", false).
func extractAnthropicMetadataSessionID(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}

	if strings.HasPrefix(s, "{") {
		var payload struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(s), &payload); err == nil {
			if sid := strings.TrimSpace(payload.SessionID); sid != "" {
				return sid, true
			}
		}
		return "", false
	}

	const marker = "_session_"
	idx := strings.LastIndex(s, marker)
	if idx < 0 {
		return "", false
	}
	sid := strings.TrimSpace(s[idx+len(marker):])
	if sid == "" {
		return "", false
	}
	return sid, true
}

func lookupSafeHeader(headers map[string]string, names ...string) string {
	if len(headers) == 0 {
		return ""
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, target := range names {
		for _, k := range keys {
			nk := strings.ToLower(strings.TrimSpace(k))
			if strings.HasPrefix(nk, "x-stainless-") {
				continue
			}
			if nk == target {
				if trimmed := strings.TrimSpace(headers[k]); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func isExplicitSessionClient(input SignalInput2026) bool {
	if input.AllowClientRequestID {
		return true
	}
	client := strings.ToLower(strings.TrimSpace(input.ClientName))
	if client == "pi" || strings.HasPrefix(client, "pi/") || strings.HasPrefix(client, "pi-") {
		return true
	}
	if ua := strings.ToLower(lookupSafeHeader(input.Headers, "user-agent")); ua != "" {
		if ua == "pi" || strings.HasPrefix(ua, "pi/") || strings.Contains(ua, " pi/") {
			return true
		}
	}
	return false
}

func buildTenantScopeKey(orgID, principalID string) string {
	org := strings.TrimSpace(orgID)
	principal := strings.TrimSpace(principalID)
	if principal == "" {
		return ""
	}
	var b strings.Builder
	for _, part := range []string{org, principal} {
		b.WriteString(strconv.Itoa(len(part)))
		b.WriteByte(':')
		b.WriteString(part)
		b.WriteByte('|')
	}
	return b.String()
}

func truncateBytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes]
}

// canonicalizeJSONOrTrim normalizes valid JSON strings with sorted object keys
// and UseNumber() to avoid float drift; non-JSON strings are trimmed verbatim.
func canonicalizeJSONOrTrim(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return s
	}
	if _, err := dec.Token(); err != io.EOF {
		return s
	}
	var buf bytes.Buffer
	if err := writeCanonicalValue(&buf, val); err != nil {
		return s
	}
	return buf.String()
}

func writeCanonicalValue(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, err := json.Marshal(k)
			if err != nil {
				return err
			}
			buf.Write(kb)
			buf.WriteByte(':')
			if err := writeCanonicalValue(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('}')
		return nil
	case []any:
		buf.WriteByte('[')
		for i, elem := range x {
			if i > 0 {
				buf.WriteByte(',')
			}
			if err := writeCanonicalValue(buf, elem); err != nil {
				return err
			}
		}
		buf.WriteByte(']')
		return nil
	case json.Number:
		buf.WriteString(x.String())
		return nil
	default:
		b, err := json.Marshal(x)
		if err != nil {
			return err
		}
		buf.Write(b)
		return nil
	}
}

// CacheBreakReason classifies why a turn achieved a cache hit or suffered a
// prompt-cache break.
type CacheBreakReason string

const (
	CacheReasonEligibleHit        CacheBreakReason = "eligible_cache_hit"
	CacheReasonColdStart          CacheBreakReason = "cold_start"
	CacheReasonDeploymentSwitched CacheBreakReason = "deployment_switched"
	CacheReasonRedactKeyRotated   CacheBreakReason = "redact_key_rotated"
	CacheReasonPrefixMutated      CacheBreakReason = "prefix_mutated"
	CacheReasonProtocolTranslated CacheBreakReason = "protocol_translated"
	CacheReasonTTLExpired         CacheBreakReason = "ttl_expired"
	CacheReasonProviderMiss       CacheBreakReason = "provider_miss"
)

// CacheObservation captures per-turn routing, prefix, redaction, timing, and
// token usage metadata for cache-break root-cause attribution.
type CacheObservation struct {
	AffinityFingerprint   string
	PublicModel           string
	SignalSource          SignalSource2026
	RoutingReason         Reason
	DeploymentID          string
	PrevDeploymentID      string
	PrefixFingerprint     string
	PrevPrefixFingerprint string
	RedactKeyVersion      string
	PrevRedactKeyVersion  string
	ProtocolTranslated    bool
	ElapsedSincePrev      time.Duration
	CacheTTL              time.Duration
	InputTokens           int
	CacheReadTokens       int
	CacheWriteTokens      int
	MinHitRatioThreshold  float64
	Timestamp             time.Time
}

// CacheTelemetryEvent is the structured, privacy-safe telemetry record emitted
// after classifying a turn's prompt-cache outcome.
type CacheTelemetryEvent struct {
	AffinityFingerprint string           `json:"affinity_fingerprint"`
	PublicModel         string           `json:"public_model"`
	SignalSource        SignalSource2026 `json:"signal_source,omitempty"`
	RoutingReason       Reason           `json:"routing_reason,omitempty"`
	DeploymentID        string           `json:"deployment_id"`
	PrevDeploymentID    string           `json:"prev_deployment_id,omitempty"`
	PrefixFingerprint   string           `json:"prefix_fingerprint,omitempty"`
	InputTokens         int              `json:"input_tokens"`
	CacheReadTokens     int              `json:"cache_read_tokens"`
	CacheWriteTokens    int              `json:"cache_write_tokens"`
	CacheHitRatio       float64          `json:"cache_hit_ratio"`
	Reason              CacheBreakReason `json:"reason"`
	CacheBroken         bool             `json:"cache_broken"`
	ElapsedSincePrevMs  int64            `json:"elapsed_since_prev_ms,omitempty"`
	Timestamp           time.Time        `json:"timestamp,omitempty"`
}

// ClassifyCacheBreak determines whether a turn achieved an eligible prompt
// cache hit, was a cold start, or suffered a cache break, attributing the
// break to the highest-specificity root cause.
//
// Attribution precedence for non-hit turns with prior state:
//  1. deployment_switched (upstream deployment changed)
//  2. redact_key_rotated  (GUARD1b tenant redaction key version rotated)
//  3. prefix_mutated      (cacheable prefix fingerprint changed)
//  4. protocol_translated (cross-protocol IR translation occurred)
//  5. ttl_expired         (elapsed time since previous turn >= CacheTTL)
//  6. provider_miss       (all gateway invariants held; upstream missed/evicted)
func ClassifyCacheBreak(obs CacheObservation) CacheTelemetryEvent {
	ratio := computeCacheHitRatio(obs.InputTokens, obs.CacheReadTokens, obs.CacheWriteTokens)
	threshold := obs.MinHitRatioThreshold
	if threshold <= 0 {
		threshold = DefaultCacheHitThreshold
	}
	ttl := obs.CacheTTL
	if ttl <= 0 {
		ttl = DefaultCacheTTL
	}

	ev := CacheTelemetryEvent{
		AffinityFingerprint: obs.AffinityFingerprint,
		PublicModel:         obs.PublicModel,
		SignalSource:        obs.SignalSource,
		RoutingReason:       obs.RoutingReason,
		DeploymentID:        obs.DeploymentID,
		PrevDeploymentID:    obs.PrevDeploymentID,
		PrefixFingerprint:   obs.PrefixFingerprint,
		InputTokens:         obs.InputTokens,
		CacheReadTokens:     obs.CacheReadTokens,
		CacheWriteTokens:    obs.CacheWriteTokens,
		CacheHitRatio:       ratio,
		ElapsedSincePrevMs:  obs.ElapsedSincePrev.Milliseconds(),
		Timestamp:           obs.Timestamp,
	}

	// Eligible cache hit.
	if obs.CacheReadTokens > 0 && ratio >= threshold {
		ev.Reason = CacheReasonEligibleHit
		ev.CacheBroken = false
		return ev
	}

	// Cold start: no prior turn state exists.
	hasPrior := obs.PrevDeploymentID != "" || obs.PrevPrefixFingerprint != "" || obs.ElapsedSincePrev > 0 || obs.PrevRedactKeyVersion != ""
	if !hasPrior {
		ev.Reason = CacheReasonColdStart
		ev.CacheBroken = false
		return ev
	}

	ev.CacheBroken = true
	switch {
	case obs.PrevDeploymentID != "" && obs.DeploymentID != "" && obs.PrevDeploymentID != obs.DeploymentID:
		ev.Reason = CacheReasonDeploymentSwitched
	case obs.PrevRedactKeyVersion != "" && obs.RedactKeyVersion != "" && obs.PrevRedactKeyVersion != obs.RedactKeyVersion:
		ev.Reason = CacheReasonRedactKeyRotated
	case obs.PrevPrefixFingerprint != "" && obs.PrefixFingerprint != "" && obs.PrevPrefixFingerprint != obs.PrefixFingerprint:
		ev.Reason = CacheReasonPrefixMutated
	case obs.ProtocolTranslated:
		ev.Reason = CacheReasonProtocolTranslated
	case obs.ElapsedSincePrev >= ttl:
		ev.Reason = CacheReasonTTLExpired
	default:
		ev.Reason = CacheReasonProviderMiss
	}
	return ev
}

func computeCacheHitRatio(inputTokens, cacheReadTokens, cacheWriteTokens int) float64 {
	if cacheReadTokens <= 0 {
		return 0
	}
	cacheTotal := cacheReadTokens
	if cacheWriteTokens > 0 {
		cacheTotal += cacheWriteTokens
	}
	denom := inputTokens
	if denom < cacheTotal {
		denom = cacheTotal
	}
	ratio := float64(cacheReadTokens) / float64(denom)
	if ratio > 1 {
		return 1
	}
	return ratio
}
