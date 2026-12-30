package seal

import (
	"crypto/hkdf"
	"crypto/sha256"
	"errors"
	"strings"
)

const (
	// HKDF-SHA256 subdomain purpose constants for blast-radius isolation across
	// all gateway cryptographic subsystems derived from the root sealing keyring.
	PurposeUpstreamVault     = "tollarch-upstream-vault-v1"
	PurposeUserVault         = "tollarch-user-vault-v1"
	PurposeGuardrailRedact   = "tollarch-guard1b-redact-v1"
	PurposeReasoningEnvelope = "tollarch-reasoning-envelope-v1"
	PurposeSessionPin        = "tollarch-session-pin-v1"
	PurposeTraceCorrelation  = "tollarch-task-correlation-v1"
	PurposeChannelProbe      = "tollarch-feature-probe-runtime-v1"

	purposeSubdomainSalt = "tollarch-seal-purpose-v1"
)

// ErrInvalidPurpose indicates an empty HKDF subdomain purpose string.
var ErrInvalidPurpose = errors.New("seal: hkdf purpose is required")

// DerivePurposeKey derives an isolated 256-bit (32-byte) cryptographic key from
// the keyring's active primary master key for the specified HKDF purpose subdomain.
// Derivation depends strictly on the master key bytes and purpose (not the storage
// key_version label) so re-labeling key versions never invalidates deterministic
// redaction placeholders or reasoning envelope signatures.
func (kr *Keyring) DerivePurposeKey(purpose string) ([]byte, error) {
	if kr == nil || len(kr.keys) == 0 {
		return nil, ErrUnavailable
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		return nil, ErrInvalidPurpose
	}
	return hkdf.Key(sha256.New, kr.keys[0].raw, []byte(purposeSubdomainSalt), purpose, 32)
}

// DeriveAllPurposeKeys derives the 256-bit purpose key for every key in the
// keyring in ring order (primary key at index 0, followed by retired keys).
// Callers sign/issue with keys[0] and accept any key in keys for verification
// during key rotation grace periods.
func (kr *Keyring) DeriveAllPurposeKeys(purpose string) ([][]byte, error) {
	if kr == nil || len(kr.keys) == 0 {
		return nil, ErrUnavailable
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		return nil, ErrInvalidPurpose
	}
	out := make([][]byte, 0, len(kr.keys))
	for _, entry := range kr.keys {
		k, err := hkdf.Key(sha256.New, entry.raw, []byte(purposeSubdomainSalt), purpose, 32)
		if err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, nil
}

// DerivePurposeKeyForVersion derives the 256-bit purpose key for a specific key
// version present in the keyring (useful during grace-period key rotation).
func (kr *Keyring) DerivePurposeKeyForVersion(version, purpose string) ([]byte, error) {
	if kr == nil || len(kr.keys) == 0 {
		return nil, ErrUnavailable
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		return nil, ErrInvalidPurpose
	}
	raw, ok := kr.byID[version]
	if !ok {
		return nil, ErrKeyNotInRing
	}
	return hkdf.Key(sha256.New, raw, []byte(purposeSubdomainSalt), purpose, 32)
}
