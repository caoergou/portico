// Package seal encrypts managed credentials at rest with a versioned HKDF-SHA256 keyring.
package seal

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// EnvSealKeys configures a comma-separated keyring of "<key_id>:<base64-32B>".
	// The first entry is the active primary key used to seal new credentials.
	EnvSealKeys = "TOLLARCH_CREDENTIAL_SEAL_KEYS"
	// EnvSealKey configures a single primary 32-byte base64 sealing key.
	EnvSealKey = "TOLLARCH_CREDENTIAL_SEAL_KEY"
	// EnvPreviousSealKey configures a retired 32-byte base64 sealing key accepted for decryption.
	EnvPreviousSealKey = "TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY"

	PurposeChannel = "channel"
	PurposeProxy   = "proxy"
	PurposeDefault = "default"

	KindChannel = "channel"
	KindProxy   = "proxy"
)

var (
	ErrUnavailable   = errors.New("credential sealing key is missing or invalid")
	ErrOpen          = errors.New("credential cannot be opened with the configured sealing keys")
	ErrKeyNotInRing  = fmt.Errorf("%w: key version not in keyring", ErrOpen)
	ErrScopeMismatch = fmt.Errorf("%w: credential origin or target scope mismatch", ErrOpen)
)

var keyIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// SealedCredential holds an encrypted secret envelope and its redacted metadata.
type SealedCredential struct {
	Envelope   string
	MaskedHint string
	KeyVersion string
	UpdatedAt  time.Time
}

// SecretResolver opens origin-bound sealed credentials.
type SecretResolver interface {
	OpenOriginSecret(kind, objectID, rawURL, envelope string) ([]byte, error)
}

// Vault seals, opens, and re-wraps origin-bound credentials across keyring versions.
type Vault interface {
	SecretResolver
	PrimaryVersion() string
	HasKey(version string) bool
	SealOriginSecret(kind, objectID, rawURL string, plaintext []byte) (SealedCredential, error)
	ResealOriginSecret(kind, objectID, rawURL, envelope string) (SealedCredential, bool, error)
}

type ringKey struct {
	id  string
	raw []byte
}

// Keyring manages versioned 256-bit master sealing keys with HKDF-SHA256 subkey derivation.
type Keyring struct {
	keys []ringKey
	byID map[string][]byte
}

var (
	_ Vault          = (*Keyring)(nil)
	_ SecretResolver = (*Keyring)(nil)
)

func decodeRawKey(b64 string) ([]byte, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(b64))
	if err != nil || len(raw) != 32 {
		return nil, ErrUnavailable
	}
	return raw, nil
}

func deriveKeyID(raw []byte) string {
	fp, err := hkdf.Key(sha256.New, raw, []byte("tollarch-seal-key-id-v2"), "key-id", 4)
	if err != nil {
		sum := sha256.Sum256(raw)
		return "k_" + hex.EncodeToString(sum[:4])
	}
	return "k_" + hex.EncodeToString(fp)
}

func deriveSubkeys(master []byte, purpose, keyID string) (encKey, macKey []byte, err error) {
	if purpose == "" {
		purpose = PurposeDefault
	}
	salt := []byte("tollarch-seal-subkey-v2")
	encKey, err = hkdf.Key(sha256.New, master, salt, "enc\x00"+purpose+"\x00"+keyID, 32)
	if err != nil {
		return nil, nil, err
	}
	macKey, err = hkdf.Key(sha256.New, master, salt, "kcommit\x00"+purpose+"\x00"+keyID, 32)
	if err != nil {
		return nil, nil, err
	}
	return encKey, macKey, nil
}

func computeKeyCommitment(macKey, gcmOut []byte) []byte {
	mac := hmac.New(sha256.New, macKey)
	mac.Write(gcmOut)
	return mac.Sum(nil)[:8]
}

// ParseKeyring parses a comma-separated list of "<key_id>:<base64-32B>" entries.
// The first entry becomes the active primary key used for sealing.
func ParseKeyring(spec string) (*Keyring, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return nil, ErrUnavailable
	}
	parts := strings.Split(spec, ",")
	kr := &Keyring{
		keys: make([]ringKey, 0, len(parts)),
		byID: make(map[string][]byte, len(parts)),
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return nil, ErrUnavailable
		}
		kid, b64, ok := strings.Cut(part, ":")
		kid = strings.TrimSpace(kid)
		b64 = strings.TrimSpace(b64)
		if !ok || !keyIDRe.MatchString(kid) || b64 == "" {
			return nil, ErrUnavailable
		}
		if _, dup := kr.byID[kid]; dup {
			return nil, ErrUnavailable
		}
		raw, err := decodeRawKey(b64)
		if err != nil {
			return nil, ErrUnavailable
		}
		kr.keys = append(kr.keys, ringKey{id: kid, raw: raw})
		kr.byID[kid] = raw
	}
	if len(kr.keys) == 0 {
		return nil, ErrUnavailable
	}
	return kr, nil
}

// NewKeyringFromRawKeys builds a keyring from unnamed base64-encoded 32-byte keys,
// ignoring empty entries and assigning deterministic non-reversible key IDs.
func NewKeyringFromRawKeys(keys ...string) (*Keyring, error) {
	kr := &Keyring{
		keys: make([]ringKey, 0, len(keys)),
		byID: make(map[string][]byte, len(keys)),
	}
	for _, k := range keys {
		trimmed := strings.TrimSpace(k)
		if trimmed == "" {
			continue
		}
		raw, err := decodeRawKey(trimmed)
		if err != nil {
			return nil, ErrUnavailable
		}
		kid := deriveKeyID(raw)
		if _, exists := kr.byID[kid]; exists {
			continue
		}
		kr.keys = append(kr.keys, ringKey{id: kid, raw: raw})
		kr.byID[kid] = raw
	}
	if len(kr.keys) == 0 {
		return nil, ErrUnavailable
	}
	return kr, nil
}

func readEffectiveEnvKeyring() (useMulti bool, keys, primary, prev string) {
	if spec := strings.TrimSpace(os.Getenv(EnvSealKeys)); spec != "" {
		return true, spec, "", ""
	}
	primary = strings.TrimSpace(os.Getenv(EnvSealKey))
	if primary == "" {
		return false, "", "", ""
	}
	return false, "", primary, strings.TrimSpace(os.Getenv(EnvPreviousSealKey))
}

func fingerprintEffectiveEnvKeyring(useMulti bool, keys, primary, prev string) [sha256.Size]byte {
	var stackBuf [512]byte
	if useMulti {
		if 1+binary.MaxVarintLen64+len(keys) <= len(stackBuf) {
			b := append(stackBuf[:0], 'M')
			b = binary.AppendUvarint(b, uint64(len(keys)))
			b = append(b, keys...)
			sum := sha256.Sum256(b)
			clear(b)
			return sum
		}
		h := sha256.New()
		var lenBuf [1 + binary.MaxVarintLen64]byte
		lenBuf[0] = 'M'
		n := 1 + binary.PutUvarint(lenBuf[1:], uint64(len(keys)))
		h.Write(lenBuf[:n])
		_, _ = io.WriteString(h, keys)
		var sum [sha256.Size]byte
		h.Sum(sum[:0])
		return sum
	}
	if primary == "" {
		var emptyTag = [1]byte{'E'}
		return sha256.Sum256(emptyTag[:])
	}
	if 1+2*binary.MaxVarintLen64+len(primary)+len(prev) <= len(stackBuf) {
		b := append(stackBuf[:0], 'S')
		b = binary.AppendUvarint(b, uint64(len(primary)))
		b = append(b, primary...)
		b = binary.AppendUvarint(b, uint64(len(prev)))
		b = append(b, prev...)
		sum := sha256.Sum256(b)
		clear(b)
		return sum
	}
	h := sha256.New()
	var tag = [1]byte{'S'}
	var lenBuf [binary.MaxVarintLen64]byte
	h.Write(tag[:])
	for _, v := range [2]string{primary, prev} {
		n := binary.PutUvarint(lenBuf[:], uint64(len(v)))
		h.Write(lenBuf[:n])
		_, _ = io.WriteString(h, v)
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

func keyringFromEffectiveEnv(useMulti bool, keys, primary, prev string) (*Keyring, error) {
	if useMulti {
		return ParseKeyring(keys)
	}
	if primary == "" {
		return nil, ErrUnavailable
	}
	return NewKeyringFromRawKeys(primary, prev)
}

// EnvFingerprint 返回当前密封密钥环环境变量的 SHA-256 指纹，不暴露也不保留原始主密钥材料。
func EnvFingerprint() [sha256.Size]byte {
	useMulti, keys, primary, prev := readEffectiveEnvKeyring()
	return fingerprintEffectiveEnvKeyring(useMulti, keys, primary, prev)
}

// NewKeyringFromEnv loads the configured sealing keyring from TOLLARCH_CREDENTIAL_SEAL_KEYS
// or falls back to TOLLARCH_CREDENTIAL_SEAL_KEY (+ optional TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY).
func NewKeyringFromEnv() (*Keyring, error) {
	useMulti, keys, primary, prev := readEffectiveEnvKeyring()
	return keyringFromEffectiveEnv(useMulti, keys, primary, prev)
}

// NewKeyringFromEnvWithFingerprint 从同一份环境变量快照加载密封密钥环并返回对应的环境指纹。
func NewKeyringFromEnvWithFingerprint() (*Keyring, [sha256.Size]byte, error) {
	useMulti, keys, primary, prev := readEffectiveEnvKeyring()
	fp := fingerprintEffectiveEnvKeyring(useMulti, keys, primary, prev)
	kr, err := keyringFromEffectiveEnv(useMulti, keys, primary, prev)
	return kr, fp, err
}

// PrimaryVersion returns the key ID used to seal new envelopes.
func (kr *Keyring) PrimaryVersion() string {
	if kr == nil || len(kr.keys) == 0 {
		return ""
	}
	return kr.keys[0].id
}

// HasKey reports whether version is present in the keyring.
func (kr *Keyring) HasKey(version string) bool {
	if kr == nil || version == "" {
		return false
	}
	_, ok := kr.byID[version]
	return ok
}

// Seal encrypts plaintext under the primary key using HKDF-derived subkeys and AES-256-GCM,
// returning a "v2:<key_id>:<base64>" envelope and the key version.
func (kr *Keyring) Seal(purpose string, plaintext, scope []byte) (string, string, error) {
	if kr == nil || len(kr.keys) == 0 {
		return "", "", ErrUnavailable
	}
	primary := kr.keys[0]
	encKey, macKey, err := deriveSubkeys(primary.raw, purpose, primary.id)
	if err != nil {
		return "", "", err
	}
	block, err := aes.NewCipher(encKey)
	if err != nil {
		return "", "", err
	}
	box, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	nonce := make([]byte, box.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", "", err
	}
	gcmOut := box.Seal(nonce, nonce, plaintext, scope)
	tag := computeKeyCommitment(macKey, gcmOut)
	payload := append(gcmOut, tag...)
	return "v2:" + primary.id + ":" + base64.StdEncoding.EncodeToString(payload), primary.id, nil
}

// Open decrypts a v2 or legacy v1 envelope and verifies its bound AAD scope.
func (kr *Keyring) Open(purpose, envelope string, scope []byte) ([]byte, error) {
	if kr == nil || len(kr.keys) == 0 {
		return nil, ErrUnavailable
	}
	if rest, ok := strings.CutPrefix(envelope, "v2:"); ok {
		kid, b64, hasSep := strings.Cut(rest, ":")
		if !hasSep || !keyIDRe.MatchString(kid) || b64 == "" || strings.Contains(b64, ":") {
			return nil, ErrOpen
		}
		master, found := kr.byID[kid]
		if !found {
			return nil, ErrKeyNotInRing
		}
		raw, err := base64.StdEncoding.DecodeString(b64)
		if err != nil {
			return nil, ErrOpen
		}
		encKey, macKey, err := deriveSubkeys(master, purpose, kid)
		if err != nil {
			return nil, err
		}
		block, err := aes.NewCipher(encKey)
		if err != nil {
			return nil, err
		}
		box, err := cipher.NewGCM(block)
		if err != nil {
			return nil, err
		}
		const commitLen = 8
		minLen := box.NonceSize() + box.Overhead() + commitLen
		if len(raw) < minLen {
			return nil, ErrOpen
		}
		gcmOut, gotTag := raw[:len(raw)-commitLen], raw[len(raw)-commitLen:]
		expectedTag := computeKeyCommitment(macKey, gcmOut)
		if subtle.ConstantTimeCompare(expectedTag, gotTag) != 1 {
			return nil, ErrOpen
		}
		nonce, ct := gcmOut[:box.NonceSize()], gcmOut[box.NonceSize():]
		plaintext, err := box.Open(nil, nonce, ct, scope)
		if err != nil {
			return nil, ErrScopeMismatch
		}
		return plaintext, nil
	}
	return nil, ErrOpen
}

// NeedsReseal reports whether envelope is sealed with an older format or non-primary key.
func (kr *Keyring) NeedsReseal(envelope string) bool {
	if kr == nil || len(kr.keys) == 0 {
		return false
	}
	ver := KeyVersion(envelope)
	return ver == "" || ver != kr.PrimaryVersion()
}

// Reseal decrypts envelope with any configured key and re-encrypts it under the primary key.
func (kr *Keyring) Reseal(purpose, envelope string, scope []byte) (string, string, error) {
	plain, err := kr.Open(purpose, envelope, scope)
	if err != nil {
		return "", "", err
	}
	defer clear(plain)
	return kr.Seal(purpose, plain, scope)
}

func purposeForKind(kind string) string {
	switch kind {
	case KindChannel:
		return PurposeChannel
	case KindProxy:
		return PurposeProxy
	default:
		return kind
	}
}

// SealOriginSecret binds plaintext to (kind, objectID, origin(rawURL)) and seals it under the primary key.
func (kr *Keyring) SealOriginSecret(kind, objectID, rawURL string, plaintext []byte) (SealedCredential, error) {
	scope, err := OriginScope(kind, objectID, rawURL)
	if err != nil {
		return SealedCredential{}, err
	}
	env, ver, err := kr.Seal(purposeForKind(kind), plaintext, scope)
	if err != nil {
		return SealedCredential{}, err
	}
	return SealedCredential{
		Envelope:   env,
		MaskedHint: MaskSecret(string(plaintext)),
		KeyVersion: ver,
		UpdatedAt:  time.Now().UTC(),
	}, nil
}

// OpenOriginSecret verifies the bound (kind, objectID, origin(rawURL)) scope and decrypts envelope.
func (kr *Keyring) OpenOriginSecret(kind, objectID, rawURL, envelope string) ([]byte, error) {
	scope, err := OriginScope(kind, objectID, rawURL)
	if err != nil {
		return nil, err
	}
	return kr.Open(purposeForKind(kind), envelope, scope)
}

// ResealOriginSecret re-wraps an origin-bound envelope under the active primary key if needed.
func (kr *Keyring) ResealOriginSecret(kind, objectID, rawURL, envelope string) (SealedCredential, bool, error) {
	if !kr.NeedsReseal(envelope) {
		plain, err := kr.OpenOriginSecret(kind, objectID, rawURL, envelope)
		if err != nil {
			return SealedCredential{}, false, err
		}
		hint := MaskSecret(string(plain))
		clear(plain)
		return SealedCredential{
			Envelope:   envelope,
			MaskedHint: hint,
			KeyVersion: KeyVersion(envelope),
		}, false, nil
	}
	plain, err := kr.OpenOriginSecret(kind, objectID, rawURL, envelope)
	if err != nil {
		return SealedCredential{}, false, err
	}
	defer clear(plain)
	cred, err := kr.SealOriginSecret(kind, objectID, rawURL, plain)
	if err != nil {
		return SealedCredential{}, false, err
	}
	return cred, true, nil
}

// KeyVersion returns the key identifier embedded in a v2 envelope,
// or "" if envelope is not a recognized v2 sealed envelope.
func KeyVersion(envelope string) string {
	if rest, ok := strings.CutPrefix(envelope, "v2:"); ok {
		kid, b64, hasSep := strings.Cut(rest, ":")
		if hasSep && keyIDRe.MatchString(kid) && b64 != "" && !strings.Contains(b64, ":") {
			return kid
		}
	}
	return ""
}

// OriginScope builds the canonical AAD scope binding a credential to its kind, object ID,
// and normalized destination origin (scheme, host, effective port).
func OriginScope(kind, objectID, rawURL string) ([]byte, error) {
	badToken := func(s string) bool {
		return s == "" || strings.Contains(s, ":") || strings.ContainsFunc(s, func(r rune) bool {
			return unicode.IsSpace(r) || unicode.IsControl(r)
		})
	}
	if badToken(kind) || badToken(objectID) {
		return nil, errors.New("invalid credential scope identifier")
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" || strings.Contains(trimmed, "#") {
		return nil, errors.New("invalid credential origin URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User != nil || u.Hostname() == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("invalid credential origin URL")
	}
	scheme := strings.ToLower(u.Scheme)
	var defaultPort string
	switch scheme {
	case "http":
		defaultPort = "80"
	case "https":
		defaultPort = "443"
	case "socks5", "socks5h":
		if u.Port() == "" {
			return nil, errors.New("proxy origin URL requires an explicit port")
		}
	default:
		return nil, errors.New("unsupported credential origin URL scheme")
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" || strings.ContainsAny(host, "@/\\?#%") || strings.ContainsFunc(host, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsControl(r)
	}) {
		return nil, errors.New("invalid credential origin host")
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	} else {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil || p == 0 {
			return nil, errors.New("invalid credential origin port")
		}
		port = strconv.FormatUint(p, 10)
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return []byte("tollarch:v2:" + kind + ":" + objectID + ":" + scheme + "://" + host + ":" + port), nil
}

// MaskSecret returns a safe redacted hint for UI display without exposing full or middle bytes.
func MaskSecret(secret string) string {
	if secret == "" {
		return ""
	}
	runes := []rune(secret)
	n := len(runes)
	if n <= 8 {
		return "***"
	}
	if n <= 12 {
		return string(runes[:2]) + "***" + string(runes[n-2:])
	}
	prefix := string(runes[:3])
	for i := 1; i <= 3 && i < n; i++ {
		if runes[i] == '-' || runes[i] == '_' {
			prefix = string(runes[:i+1])
			break
		}
	}
	return prefix + "***" + string(runes[n-4:])
}

// Encrypt seals plaintext using the v2 HKDF-SHA256 format under PurposeDefault.
func Encrypt(key string, plaintext, scope []byte) (string, error) {
	kr, err := NewKeyringFromRawKeys(key)
	if err != nil {
		return "", err
	}
	env, _, err := kr.Seal(PurposeDefault, plaintext, scope)
	return env, err
}

// Decrypt opens a v2 or legacy v1 envelope using any valid 32-byte base64 key in keys.
func Decrypt(envelope string, scope []byte, keys ...string) ([]byte, error) {
	valid := make([]string, 0, len(keys))
	for _, k := range keys {
		if _, err := decodeRawKey(k); err == nil {
			valid = append(valid, k)
		}
	}
	if len(valid) == 0 {
		return nil, ErrOpen
	}
	kr, err := NewKeyringFromRawKeys(valid...)
	if err != nil {
		return nil, ErrOpen
	}
	return kr.Open(PurposeDefault, envelope, scope)
}
