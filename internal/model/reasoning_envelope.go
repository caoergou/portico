// Layer 1: Authenticated Reasoning-State Envelope (tollarch:rs1:<base64url(payload_json || hmac_sha256)>).
// Cryptographic HKDF-SHA256 key derivation, HMAC-SHA256 sealing/verification,
// and outbound client carrier embedding helpers.
package model

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

const (
	// ReasoningEnvelopePrefix prefixes all Tollarch authenticated reasoning envelopes.
	ReasoningEnvelopePrefix = "tollarch:rs1:"
	// ReasoningEnvelopeDomainInfo is the HKDF-SHA256 domain separation string.
	ReasoningEnvelopeDomainInfo = "portico-reasoning-envelope-v1"
	// WarnStrippedForeignReasoningEnvelope is emitted when foreign or mismatched
	// reasoning ciphertext/signatures are stripped before forwarding upstream.
	WarnStrippedForeignReasoningEnvelope = "stripped_foreign_reasoning_envelope"
)

// EnvelopeAction records how an inbound reasoning envelope was handled for observability.
type EnvelopeAction string

const (
	EnvelopeActionNone      EnvelopeAction = "none"
	EnvelopeActionUnwrapped EnvelopeAction = "unwrapped"
	EnvelopeActionStripped  EnvelopeAction = "stripped_on_switch"
)

// ReasoningKind identifies the upstream provider's native reasoning representation.
type ReasoningKind string

const (
	ReasoningKindAnthropicThinking    ReasoningKind = "anthropic_thinking"
	ReasoningKindAnthropicRedacted    ReasoningKind = "anthropic_redacted_thinking"
	ReasoningKindOpenAIEncrypted      ReasoningKind = "openai_encrypted_content"
	ReasoningKindGeminiThoughtSig     ReasoningKind = "gemini_thought_signature"
	ReasoningKindChatReasoningContent ReasoningKind = "chat_reasoning_content"
)

// ReasoningScope binds a sealed reasoning envelope to the calling principal
// and upstream route/account so one member cannot replay another member's
// envelope on a shared upstream account.
type ReasoningScope struct {
	PrincipalID  string
	ConnectionID string
	DeploymentID string
}

type reasoningScopeCtxKey struct{}

// WithReasoningScope attaches scope to ctx for sealing and opening tollarch:rs1 envelopes.
func WithReasoningScope(ctx context.Context, scope ReasoningScope) context.Context {
	return context.WithValue(ctx, reasoningScopeCtxKey{}, scope)
}

// ReasoningScopeFromContext returns the ReasoningScope attached to ctx, or the zero value.
func ReasoningScopeFromContext(ctx context.Context) ReasoningScope {
	if ctx == nil {
		return ReasoningScope{}
	}
	scope, _ := ctx.Value(reasoningScopeCtxKey{}).(ReasoningScope)
	return scope
}

func (s ReasoningScope) canonicalAAD() []byte {
	var b strings.Builder
	b.WriteString(ReasoningEnvelopeDomainInfo)
	b.WriteByte(0)
	b.WriteString(s.PrincipalID)
	b.WriteByte(0)
	b.WriteString(s.ConnectionID)
	b.WriteByte(0)
	b.WriteString(s.DeploymentID)
	return []byte(b.String())
}

// ReasoningEnvelopePayload is the authenticated JSON payload sealed inside tollarch:rs1:.
type ReasoningEnvelopePayload struct {
	ProviderFamily string        `json:"provider_family"`
	ModelID        string        `json:"model_id"`
	PrincipalID    string        `json:"principal_id,omitempty"`
	ConnectionID   string        `json:"connection_id,omitempty"`
	DeploymentID   string        `json:"deployment_id,omitempty"`
	Kind           ReasoningKind `json:"kind"`
	RawData        string        `json:"raw_data"`
	PartRef        string        `json:"part_ref,omitempty"`
	Thinking       string        `json:"thinking,omitempty"`
	// Byte offsets of newlines inserted between Responses summary parts.
	// Absent on older envelopes and single-part summaries.
	SummaryBreaks *[]int `json:"summary_breaks,omitempty"`
}

func (p ReasoningEnvelopePayload) scope() ReasoningScope {
	return ReasoningScope{
		PrincipalID:  p.PrincipalID,
		ConnectionID: p.ConnectionID,
		DeploymentID: p.DeploymentID,
	}
}

func writeEnvelopeMAC(macKey, aad, payloadJSON []byte) []byte {
	mac := hmac.New(sha256.New, macKey)
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(aad)))
	mac.Write(lenBuf[:])
	mac.Write(aad)
	mac.Write(payloadJSON)
	return mac.Sum(nil)
}

var (
	reasoningKeyMu sync.RWMutex
	reasoningKeys  [][]byte
)

func init() {
	ResetReasoningEnvelopeKey()
}

// SetReasoningEnvelopeKey configures a single 32-byte master sealing key used by
// SealReasoningEnvelope and OpenReasoningEnvelope.
func SetReasoningEnvelopeKey(key []byte) error {
	return SetReasoningEnvelopeKeys(key)
}

// SetReasoningEnvelopeKeys configures an ordered ring of 32-byte sealing keys.
// The primary key (index 0) seals all new envelopes; retired keys (indices 1..)
// remain valid for opening envelopes during key rotation.
func SetReasoningEnvelopeKeys(keys ...[]byte) error {
	if len(keys) == 0 {
		return errors.New("at least one reasoning envelope key is required")
	}
	ring := make([][]byte, 0, len(keys))
	for _, key := range keys {
		if len(key) != 32 {
			return fmt.Errorf("reasoning envelope key must be 32 bytes, got %d", len(key))
		}
		ring = append(ring, slices.Clone(key))
	}
	reasoningKeyMu.Lock()
	reasoningKeys = ring
	reasoningKeyMu.Unlock()
	return nil
}

// ResetReasoningEnvelopeKey generates a fresh random 32-byte master sealing key.
func ResetReasoningEnvelopeKey() {
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		for i := range fresh {
			fresh[i] = byte(i + 1)
		}
	}
	reasoningKeyMu.Lock()
	reasoningKeys = [][]byte{fresh}
	reasoningKeyMu.Unlock()
}

func currentReasoningEnvelopeKey() []byte {
	reasoningKeyMu.RLock()
	var k []byte
	if len(reasoningKeys) > 0 {
		k = slices.Clone(reasoningKeys[0])
	}
	reasoningKeyMu.RUnlock()
	return k
}

func currentReasoningEnvelopeKeys() [][]byte {
	reasoningKeyMu.RLock()
	ring := make([][]byte, len(reasoningKeys))
	for i, k := range reasoningKeys {
		ring[i] = slices.Clone(k)
	}
	reasoningKeyMu.RUnlock()
	return ring
}

func deriveReasoningMACKey(masterKey []byte) ([]byte, error) {
	if len(masterKey) != 32 {
		return nil, fmt.Errorf("reasoning envelope key must be 32 bytes, got %d", len(masterKey))
	}
	return hkdf.Key(sha256.New, masterKey, nil, ReasoningEnvelopeDomainInfo, 32)
}

// IsReasoningEnvelope reports whether s has the tollarch:rs1: envelope prefix.
func IsReasoningEnvelope(s string) bool {
	return strings.HasPrefix(s, ReasoningEnvelopePrefix) || strings.HasPrefix(s, "portico:rs1:")
}

// SealReasoningEnvelope seals p using the active 32-byte reasoning envelope key.
func SealReasoningEnvelope(p ReasoningEnvelopePayload) (string, error) {
	return SealReasoningEnvelopeWithKey(currentReasoningEnvelopeKey(), p)
}

// SealReasoningEnvelopeWithScope seals p bound to scope using the active key.
func SealReasoningEnvelopeWithScope(p ReasoningEnvelopePayload, scope ReasoningScope) (string, error) {
	p.PrincipalID = scope.PrincipalID
	p.ConnectionID = scope.ConnectionID
	p.DeploymentID = scope.DeploymentID
	return SealReasoningEnvelopeWithKey(currentReasoningEnvelopeKey(), p)
}

// SealReasoningEnvelopeWithKey statelessly seals p into tollarch:rs1:<base64url(payload_json || hmac_sha256)>.
func SealReasoningEnvelopeWithKey(key []byte, p ReasoningEnvelopePayload) (string, error) {
	if p.ProviderFamily == "" {
		return "", errors.New("reasoning envelope requires provider_family")
	}
	if p.Kind == "" {
		return "", errors.New("reasoning envelope requires kind")
	}
	macKey, err := deriveReasoningMACKey(key)
	if err != nil {
		return "", err
	}
	payloadJSON, err := CanonicalMarshal(p)
	if err != nil {
		return "", err
	}
	sum := writeEnvelopeMAC(macKey, p.scope().canonicalAAD(), payloadJSON)

	combined := make([]byte, len(payloadJSON)+len(sum))
	copy(combined, payloadJSON)
	copy(combined[len(payloadJSON):], sum)
	return ReasoningEnvelopePrefix + base64.RawURLEncoding.EncodeToString(combined), nil
}

// OpenReasoningEnvelope verifies and unwraps token for (targetProviderFamily, targetModelID)
// using the active reasoning envelope keyring.
func OpenReasoningEnvelope(token, targetProviderFamily, targetModelID string) (*ReasoningEnvelopePayload, EnvelopeAction, error) {
	return OpenReasoningEnvelopeWithScope(token, targetProviderFamily, targetModelID, ReasoningScope{})
}

// OpenReasoningEnvelopeWithScope verifies and unwraps token bound to scope
// across the active reasoning envelope keyring (primary key first, then retired keys).
func OpenReasoningEnvelopeWithScope(token, targetProviderFamily, targetModelID string, scope ReasoningScope) (*ReasoningEnvelopePayload, EnvelopeAction, error) {
	keys := currentReasoningEnvelopeKeys()
	if len(keys) == 0 {
		return OpenReasoningEnvelopeWithKeyAndScope(nil, token, targetProviderFamily, targetModelID, scope)
	}
	var firstErr error
	for _, key := range keys {
		p, action, err := OpenReasoningEnvelopeWithKeyAndScope(key, token, targetProviderFamily, targetModelID, scope)
		if err == nil {
			return p, action, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return nil, EnvelopeActionStripped, firstErr
}

// OpenReasoningEnvelopeWithKey statelessly verifies token's HMAC-SHA256 and checks
// compatibility with (targetProviderFamily, targetModelID). Any HMAC failure, format
// corruption, or provider/model mismatch returns EnvelopeActionStripped.
func OpenReasoningEnvelopeWithKey(key []byte, token, targetProviderFamily, targetModelID string) (*ReasoningEnvelopePayload, EnvelopeAction, error) {
	return OpenReasoningEnvelopeWithKeyAndScope(key, token, targetProviderFamily, targetModelID, ReasoningScope{})
}

// OpenReasoningEnvelopeWithKeyAndScope statelessly verifies token's HMAC-SHA256
// bound to scope's AAD and checks provider/model/scope compatibility.
func OpenReasoningEnvelopeWithKeyAndScope(key []byte, token, targetProviderFamily, targetModelID string, scope ReasoningScope) (*ReasoningEnvelopePayload, EnvelopeAction, error) {
	if !IsReasoningEnvelope(token) {
		return nil, EnvelopeActionStripped, errors.New("not a tollarch:rs1 reasoning envelope")
	}
	macKey, err := deriveReasoningMACKey(key)
	if err != nil {
		return nil, EnvelopeActionStripped, err
	}
	encoded, current := strings.CutPrefix(token, ReasoningEnvelopePrefix)
	if !current {
		encoded = strings.TrimPrefix(token, "portico:rs1:")
	}
	combined, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		combined, err = base64.URLEncoding.DecodeString(encoded)
		if err != nil {
			return nil, EnvelopeActionStripped, errors.New("invalid base64url in reasoning envelope")
		}
	}
	if len(combined) <= sha256.Size {
		return nil, EnvelopeActionStripped, errors.New("truncated reasoning envelope")
	}
	split := len(combined) - sha256.Size
	payloadJSON := combined[:split]
	gotMAC := combined[split:]

	expectedMAC := writeEnvelopeMAC(macKey, scope.canonicalAAD(), payloadJSON)
	if !hmac.Equal(gotMAC, expectedMAC) {
		return nil, EnvelopeActionStripped, errors.New("reasoning envelope HMAC verification failed")
	}

	var p ReasoningEnvelopePayload
	if err := json.Unmarshal(payloadJSON, &p); err != nil {
		return nil, EnvelopeActionStripped, errors.New("invalid reasoning envelope JSON payload")
	}
	if p.PrincipalID != scope.PrincipalID || p.ConnectionID != scope.ConnectionID || p.DeploymentID != scope.DeploymentID {
		return nil, EnvelopeActionStripped, errors.New("reasoning envelope scope mismatch")
	}
	if !reasoningTargetMatches(p.ProviderFamily, p.ModelID, targetProviderFamily, targetModelID) {
		return nil, EnvelopeActionStripped, fmt.Errorf("reasoning envelope bound to (%s, %s), target is (%s, %s)",
			p.ProviderFamily, p.ModelID, targetProviderFamily, targetModelID)
	}
	return &p, EnvelopeActionUnwrapped, nil
}

func reasoningTargetMatches(envProvider, envModel, targetProvider, targetModel string) bool {
	if targetProvider != "" && !strings.EqualFold(normalizeProviderFamily(envProvider), normalizeProviderFamily(targetProvider)) {
		return false
	}
	if envModel != "" && targetModel != "" && envModel != targetModel {
		return false
	}
	return true
}

func normalizeProviderFamily(family string) string {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "anthropic", "messages", "claude":
		return "anthropic"
	case "openai", "openai-responses", "openai-chat", "responses":
		return "openai"
	case "gemini", "google", "google-gemini":
		return "gemini"
	default:
		return strings.ToLower(strings.TrimSpace(family))
	}
}

// EmbedReasoningInResponses embeds a sealed envelope in a Responses reasoning item's encrypted_content.
func EmbedReasoningInResponses(id, summaryText, envelope string) map[string]any {
	return reasoningItemWithEncrypted(id, summaryText, envelope)
}

// EmbedReasoningInMessages embeds a sealed envelope in an Anthropic Messages thinking or redacted_thinking block.
func EmbedReasoningInMessages(summaryText, envelope string, redacted bool) map[string]any {
	if redacted {
		return map[string]any{"type": "redacted_thinking", "data": envelope}
	}
	return map[string]any{"type": "thinking", "thinking": summaryText, "signature": envelope}
}

// EmbedReasoningInChat embeds a sealed envelope in an OpenAI Chat reasoning_details slice.
func EmbedReasoningInChat(summaryText, envelope string) []any {
	var details []any
	if summaryText != "" {
		details = append(details, map[string]any{"type": "reasoning.summary", "summary": summaryText})
	}
	if envelope != "" {
		details = append(details, map[string]any{"type": "reasoning.encrypted", "data": envelope})
	}
	return details
}

// EmbedReasoningInGeminiPart embeds a sealed envelope into a Gemini Part's thoughtSignature.
func EmbedReasoningInGeminiPart(part map[string]any, envelope string) {
	if part != nil && envelope != "" {
		part["thoughtSignature"] = envelope
	}
}

func appendUniqueWarning(warnings []string, w string) []string {
	if w == "" || slices.Contains(warnings, w) {
		return warnings
	}
	return append(warnings, w)
}
