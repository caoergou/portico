package affinity

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"strings"
)

const (
	fingerprintDomainKey     = "tollarch:affinity:v1:key"
	fingerprintDomainSession = "tollarch:affinity:v1:session"
)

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

func writeLengthPrefixed(w interface{ Write([]byte) (int, error) }, s string) {
	var lenBuf [8]byte
	binary.BigEndian.PutUint64(lenBuf[:], uint64(len(s)))
	_, _ = w.Write(lenBuf[:])
	_, _ = w.Write([]byte(s))
}
