package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

// Argon2id v19: 19 MiB, 2 iterations, 1 lane, 16-byte salt and 32-byte output.
const passwordPrefix = "$argon2id$v=19$m=19456,t=2,p=1$"

func ValidPassword(password string) bool {
	return len(password) <= 1024 && utf8.ValidString(password) && utf8.RuneCountInString(password) >= 10
}

func passwordKey(password string, salt []byte) []byte {
	return argon2.IDKey([]byte(password), salt, 2, 19456, 1, 32)
}

func HashPassword(password string) string {
	salt := make([]byte, 16)
	rand.Read(salt)
	enc := base64.RawStdEncoding
	return passwordPrefix + enc.EncodeToString(salt) + "$" + enc.EncodeToString(passwordKey(password, salt))
}

func VerifyPassword(password, hash string) bool {
	body, prefixed := strings.CutPrefix(hash, passwordPrefix)
	a, b, ok := strings.Cut(body, "$")
	salt, saltErr := base64.RawStdEncoding.DecodeString(a)
	want, keyErr := base64.RawStdEncoding.DecodeString(b)
	valid := prefixed && ok && saltErr == nil && keyErr == nil && len(salt) == 16 && len(want) == 32
	if !valid {
		salt, want = make([]byte, 16), make([]byte, 32)
	}
	match := subtle.ConstantTimeCompare(passwordKey(password, salt), want) == 1
	return valid && match
}

func NewLocalSession(publicURL, secret string) *Manager {
	return &Manager{cfg: Config{PublicURL: publicURL}, secret: []byte(secret)}
}
