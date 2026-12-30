package guardrails

import (
	"errors"
	"math"
	"regexp"
	"strings"
)

// Guardrail actions for GUARD1b egress protection.
// Block and Audit are declared in scan.go and aliased here for clarity.
const (
	ActionOff           Action = "off"
	ActionRedactRestore Action = "redact_restore"
	ActionRedactOnly    Action = "redact_only"
	ActionBlock         Action = Block
	ActionAudit         Action = Audit
)

var (
	ErrInvalidAction       = errors.New("invalid guardrail action")
	ErrInvalidPolicy       = errors.New("invalid guardrail policy")
	ErrInvalidKind         = errors.New("unknown guardrail kind, or one that is always checked")
	ErrRequiredKind        = errors.New("the guardrail cannot be on without the check for Tollarch keys")
	ErrInvalidPattern      = errors.New("invalid or empty guardrail pattern")
	ErrInvalidGuardrailKey = errors.New("guardrail key must be non-empty and non-zero")
	ErrInvalidJSON         = errors.New("invalid JSON payload")
)

// ParseAction parses a canonical GUARD1b action string.
func ParseAction(raw string) (Action, error) {
	a := Action(strings.ToLower(strings.TrimSpace(raw)))
	if !a.Valid() {
		return "", ErrInvalidAction
	}
	return a, nil
}

// Valid reports whether a is one of the canonical GUARD1b/c actions.
func (a Action) Valid() bool {
	switch a {
	case ActionOff, ActionRedactRestore, ActionRedactOnly, ActionBlock, ActionAudit:
		return true
	default:
		return false
	}
}

// Policy configures outbound guardrail detection and enforcement.
type Policy struct {
	Action        Action `json:"action"`
	EnableSecrets bool   `json:"enable_secrets"`
	EnablePII     bool   `json:"enable_pii"`
	// OffKinds 记录关闭检查的类别：新增的密钥类别默认开启，而新增的个人信息类别对升级前已开启 enable_pii 的旧策略默认关闭。
	OffKinds             []string `json:"off_kinds,omitempty"`
	CustomPatterns       []string `json:"custom_patterns,omitempty"`
	ExemptPrivateChannel bool     `json:"exempt_private_channel"`
	// MinScore filters spans from pluggable detectors (e.g. semantic classifiers).
	// Zero disables score filtering; valid range is [0, 1].
	MinScore float64 `json:"min_score,omitempty"`
}

// DefaultPolicy returns the recommended GUARD1b policy:
// deterministic redaction with in-memory streaming restoration, built-in secrets
// enabled, PII disabled by default, and private/intranet channels exempted.
func DefaultPolicy() Policy {
	return Policy{
		Action:               ActionRedactRestore,
		EnableSecrets:        true,
		EnablePII:            false,
		ExemptPrivateChannel: true,
	}
}

// ValidateChange checks next as the successor of p. While the guardrail is on,
// no change may end the check for Tollarch keys. A policy that was saved without
// it by an earlier version keeps working and can be saved again.
func (p Policy) ValidateChange(next Policy) error {
	if err := next.Validate(); err != nil {
		return err
	}
	if next.Action != ActionOff && !next.EnableSecrets && (p.EnableSecrets || p.Action == ActionOff) {
		return ErrRequiredKind
	}
	return nil
}

// Validate checks that the policy action, score threshold, kinds, and custom RE2
// patterns are well-formed. Error messages never include raw pattern text.
func (p Policy) Validate() error {
	if !p.Action.Valid() {
		return ErrInvalidAction
	}
	if math.IsNaN(p.MinScore) || math.IsInf(p.MinScore, 0) || p.MinScore < 0 || p.MinScore > 1 {
		return ErrInvalidPolicy
	}
	for _, kind := range p.OffKinds {
		if !CanTurnOff(kind) {
			return ErrInvalidKind
		}
	}
	for _, expr := range p.CustomPatterns {
		re, err := regexp.Compile(expr)
		if err != nil || re.MatchString("") {
			return ErrInvalidPattern
		}
	}
	return nil
}
