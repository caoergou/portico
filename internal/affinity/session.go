package affinity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strconv"
	"strings"
)

const (
	fingerprintDomainKey     = "portico:affinity:v1:key"
	fingerprintDomainSession = "portico:affinity:v1:session"
	messageHashDomain        = "portico:affinity:v1:messages"
)

// SessionSource identifies which request attribute produced the session key.
type SessionSource string

const (
	SourceNone           SessionSource = ""
	SourceHeaderOrField  SessionSource = "session_id"
	SourcePromptCacheKey SessionSource = "prompt_cache_key"
	SourceClientSession  SessionSource = "client_session"
	SourceMessageHash    SessionSource = "message_hash"
)

// SessionInput carries the candidate session signals extracted from an inbound request.
// None of these raw fields are ever persisted by the affinity store.
type SessionInput struct {
	// Priority 1: explicit session_id or x-session-id field/header.
	SessionID string
	Headers   map[string]string

	// Priority 2: prompt_cache_key.
	PromptCacheKey string

	// Priority 3: client-native session identifiers (Claude Code, Codex, etc.).
	ClientSessionID     string
	ClaudeCodeSessionID string
	CodexSessionID      string

	// Subagent discriminator: separates subagent traffic from its parent session.
	IsSubagent bool
	SubagentID string

	// Priority 4: fallback hash of the first system message and first user message.
	FirstSystemMessage string
	FirstUserMessage   string
}

// ExtractSessionKey resolves the highest-priority non-empty session identifier
// from input. When IsSubagent is true or SubagentID is non-empty, a domain-
// separated subagent discriminator is appended so subagent sessions never
// collide with the parent session.
//
// Callers must pass the returned key through Fingerprint before storing or
// logging; raw session keys must never be persisted.
func ExtractSessionKey(input SessionInput) (string, SessionSource, bool) {
	base, source := extractBaseSessionKey(input)
	if base == "" {
		return "", SourceNone, false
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

func extractBaseSessionKey(input SessionInput) (string, SessionSource) {
	// 1. Explicit session_id or x-session-id field/header.
	if v := strings.TrimSpace(input.SessionID); v != "" {
		return v, SourceHeaderOrField
	}
	if v := lookupHeader(input.Headers, "session_id", "x-session-id"); v != "" {
		return v, SourceHeaderOrField
	}

	// 2. prompt_cache_key field/header.
	if v := strings.TrimSpace(input.PromptCacheKey); v != "" {
		return v, SourcePromptCacheKey
	}
	if v := lookupHeader(input.Headers, "prompt_cache_key", "x-prompt-cache-key"); v != "" {
		return v, SourcePromptCacheKey
	}

	// 3. Client-native session identifiers (Claude Code, Codex).
	for _, candidate := range []string{
		input.ClientSessionID,
		input.ClaudeCodeSessionID,
		input.CodexSessionID,
	} {
		if v := strings.TrimSpace(candidate); v != "" {
			return v, SourceClientSession
		}
	}
	if v := lookupHeader(input.Headers, "x-claude-code-session-id", "x-codex-session-id", "x-client-session-id"); v != "" {
		return v, SourceClientSession
	}

	// 4. First system message + first user message SHA-256 digest.
	sysMsg := strings.TrimSpace(input.FirstSystemMessage)
	userMsg := strings.TrimSpace(input.FirstUserMessage)
	if sysMsg != "" || userMsg != "" {
		return hashInitialMessages(sysMsg, userMsg), SourceMessageHash
	}

	return "", SourceNone
}

func lookupHeader(headers map[string]string, names ...string) string {
	if len(headers) == 0 {
		return ""
	}
	for _, target := range names {
		for k, v := range headers {
			if strings.EqualFold(strings.TrimSpace(k), target) {
				if trimmed := strings.TrimSpace(v); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}

func hashInitialMessages(systemMsg, userMsg string) string {
	h := sha256.New()
	writeLengthPrefixed(h, messageHashDomain)
	writeLengthPrefixed(h, systemMsg)
	writeLengthPrefixed(h, userMsg)
	return hex.EncodeToString(h.Sum(nil))
}

// Fingerprint computes an irreversible, member-scoped hex digest from a stable
// caller keyID and an extracted raw session key. Different keyIDs with the same
// raw session key always produce distinct fingerprints, and neither input can
// be recovered from the output.
func Fingerprint(keyID, rawSessionKey string) string {
	keyID = strings.TrimSpace(keyID)
	if keyID == "" || rawSessionKey == "" {
		return ""
	}
	// Derive a member-scoped HMAC key with domain separation and length framing.
	kh := sha256.New()
	writeLengthPrefixed(kh, fingerprintDomainKey)
	writeLengthPrefixed(kh, keyID)
	memberKey := kh.Sum(nil)

	mac := hmac.New(sha256.New, memberKey)
	writeLengthPrefixed(mac, fingerprintDomainSession)
	writeLengthPrefixed(mac, rawSessionKey)
	return hex.EncodeToString(mac.Sum(nil))
}

// ExtractFingerprint extracts the session key from input and immediately hashes
// it with keyID into an irreversible fingerprint.
func ExtractFingerprint(keyID string, input SessionInput) (string, SessionSource, bool) {
	raw, source, ok := ExtractSessionKey(input)
	if !ok {
		return "", SourceNone, false
	}
	fp := Fingerprint(keyID, raw)
	if fp == "" {
		return "", SourceNone, false
	}
	return fp, source, true
}

func writeLengthPrefixed(w interface{ Write([]byte) (int, error) }, s string) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
	_, _ = w.Write(lenBuf[:])
	_, _ = w.Write([]byte(s))
}
