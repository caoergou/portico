package access

import (
	"crypto/rand"
	"fmt"
	"hash/crc32"
	"strconv"
	"strings"
)

const (
	// KeyPrefix identifies self-service personal keys with an offline CRC32 checksum.
	KeyPrefix = "tla_"

	personalKeyBodyLen     = 32
	personalKeyChecksumLen = 8
	minPersonalKeyBodyLen  = 16
	maxPersonalKeyBodyLen  = 64
	base62Alphabet         = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

// GeneratePersonalKey issues a new personal API key formatted as
// tla_<32-char base62><8-char lowercase hex CRC32> along with its masked display prefix.
func GeneratePersonalKey() (plain string, displayPrefix string, err error) {
	body, err := randomBase62(personalKeyBodyLen)
	if err != nil {
		return "", "", fmt.Errorf("generate personal key: %w", err)
	}
	payload := KeyPrefix + body
	sum := crc32.ChecksumIEEE([]byte(payload))
	plain = fmt.Sprintf("%s%08x", payload, sum)
	return plain, plain[:12] + "…", nil
}

// GenerateNamedDemoKey issues an offline-verifiable CRC32 personal API key for
// ephemeral demo sandboxes formatted as tla_demo_<tag>_<base62><8-hex-crc32>.
func GenerateNamedDemoKey(tag string) (plain string, displayPrefix string, err error) {
	clean := strings.TrimSpace(strings.ToLower(tag))
	for i := 0; i < len(clean); i++ {
		if !isBase62(clean[i]) {
			return "", "", fmt.Errorf("invalid demo key tag %q", tag)
		}
	}
	if clean == "" {
		clean = "user"
	}
	suffix, err := randomBase62(18)
	if err != nil {
		return "", "", fmt.Errorf("generate demo key: %w", err)
	}
	body := "demo_" + clean + "_" + suffix
	payload := KeyPrefix + body
	sum := crc32.ChecksumIEEE([]byte(payload))
	plain = fmt.Sprintf("%s%08x", payload, sum)
	prefixLen := min(len(KeyPrefix+"demo_"+clean+"_"), len(plain))
	return plain, plain[:prefixLen] + "…", nil
}

// HasPersonalKeyPrefix reports whether key carries a current or pre-rename personal key prefix.
func HasPersonalKeyPrefix(key string) bool {
	return strings.HasPrefix(key, KeyPrefix) || strings.HasPrefix(key, "ptc_")
}

// ValidateKeyFormat performs an offline zero-DB check on tla_ keys by verifying
// prefix, character set, length bounds, and the trailing 8-hex IEEE CRC32 checksum.
func ValidateKeyFormat(key string) bool {
	if !HasPersonalKeyPrefix(key) {
		return false
	}
	rest := key[len(KeyPrefix):]
	if len(rest) < minPersonalKeyBodyLen+personalKeyChecksumLen || len(rest) > maxPersonalKeyBodyLen+personalKeyChecksumLen {
		return false
	}
	body := rest[:len(rest)-personalKeyChecksumLen]
	crcHex := rest[len(rest)-personalKeyChecksumLen:]
	allowDemoUnderscore := strings.HasPrefix(body, "demo_")
	for i := 0; i < len(body); i++ {
		if !isBase62(body[i]) && !(allowDemoUnderscore && body[i] == '_') {
			return false
		}
	}
	for i := 0; i < len(crcHex); i++ {
		if !isLowerHex(crcHex[i]) {
			return false
		}
	}
	want, err := strconv.ParseUint(crcHex, 16, 32)
	if err != nil {
		return false
	}
	got := crc32.ChecksumIEEE([]byte(key[:len(key)-personalKeyChecksumLen]))
	return uint32(want) == got
}

func randomBase62(n int) (string, error) {
	out := make([]byte, 0, n)
	buf := make([]byte, n*2)
	const limit = 248 // largest multiple of 62 <= 256 to avoid modulo bias
	for len(out) < n {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		for _, b := range buf {
			if b < limit {
				out = append(out, base62Alphabet[b%62])
				if len(out) == n {
					break
				}
			}
		}
	}
	return string(out), nil
}

func isBase62(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z')
}

func isLowerHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
}
