package guardrails

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const (
	// PlaceholderPrefix and PlaceholderSuffix delimit deterministic redaction tokens:
	// <<TOLLARCH_SECRET_<TYPE>_<8HEX>>> (e.g. <<TOLLARCH_SECRET_AWS_8f3a2c1d>>).
	PlaceholderPrefix = "<<TOLLARCH_SECRET_"
	PlaceholderSuffix = ">>"

	guardrailHKDFSalt = "tollarch:guardrails:v1"
	guardrailHKDFInfo = "tollarch:guardrails:placeholder-hmac-key:v1"

	maxPlaceholderTypeLen = 64
)

// DeriveGuardrailKey derives a 32-byte domain-separated HMAC key from the
// instance sealing key via HKDF-SHA256. Empty or all-zero sealing keys are
// explicitly rejected so production callers never silently forge zero-key digests.
func DeriveGuardrailKey(sealingKey []byte) ([]byte, error) {
	if isZeroKey(sealingKey) {
		return nil, ErrInvalidGuardrailKey
	}
	return hkdf.Key(sha256.New, sealingKey, []byte(guardrailHKDFSalt), guardrailHKDFInfo, sha256.Size)
}

// FormatPlaceholder computes a deterministic, stateless placeholder:
// <<TOLLARCH_SECRET_<TYPE>_<8HEX>>> where <8HEX> is the first 4 bytes (8 lowercase
// hex chars) of HMAC-SHA256(derivedGuardrailKey, principalID+"\x00"+ruleType+"\x00"+rawSecret).
func FormatPlaceholder(derivedKey []byte, principalID, ruleType, rawSecret string) (string, error) {
	if isZeroKey(derivedKey) {
		return "", ErrInvalidGuardrailKey
	}
	typ := sanitizePlaceholderType(ruleType)
	mac := hmac.New(sha256.New, derivedKey)
	mac.Write([]byte(principalID))
	mac.Write([]byte{0})
	mac.Write([]byte(typ))
	mac.Write([]byte{0})
	mac.Write([]byte(rawSecret))
	var sum [sha256.Size]byte
	mac.Sum(sum[:0])

	var hexBuf [8]byte
	hex.Encode(hexBuf[:], sum[:4])

	var b strings.Builder
	b.Grow(len(PlaceholderPrefix) + len(typ) + 1 + len(hexBuf) + len(PlaceholderSuffix))
	b.WriteString(PlaceholderPrefix)
	b.WriteString(typ)
	b.WriteByte('_')
	b.Write(hexBuf[:])
	b.WriteString(PlaceholderSuffix)
	return b.String(), nil
}

func sanitizePlaceholderType(ruleType string) string {
	var b strings.Builder
	b.Grow(len(ruleType))
	prevUnderscore := true
	for i := 0; i < len(ruleType); i++ {
		c := ruleType[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
			b.WriteByte(c)
			prevUnderscore = false
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - ('a' - 'A'))
			prevUnderscore = false
		case c == '_' || c == '-' || c == ' ':
			if !prevUnderscore {
				b.WriteByte('_')
				prevUnderscore = true
			}
		}
	}
	s := strings.TrimRight(b.String(), "_")
	if len(s) > maxPlaceholderTypeLen {
		s = strings.TrimRight(s[:maxPlaceholderTypeLen], "_")
	}
	if s == "" {
		return "SECRET"
	}
	return s
}

func isZeroKey(key []byte) bool {
	if len(key) == 0 {
		return true
	}
	var acc byte
	for _, b := range key {
		acc |= b
	}
	return acc == 0
}
