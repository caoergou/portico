package seal

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestEnvelopeBindsCredentialsToTheirScopeAndKey(t *testing.T) {
	oldKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{17}, 32))
	newKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{51}, 32))
	scope := []byte("proxy-a:https://example.test:443")
	credential := []byte("fixture-credential")
	first, err := Encrypt(oldKey, credential, scope)
	if err != nil {
		t.Fatal(err)
	}
	second, err := Encrypt(oldKey, credential, scope)
	if err != nil || first == second || strings.Contains(first, string(credential)) {
		t.Fatalf("expected distinct sealed envelopes, error=%v", err)
	}
	if !strings.HasPrefix(first, "v2:") {
		t.Fatalf("expected v2 envelope prefix, got %q", first)
	}
	plain, err := Decrypt(first, scope, newKey, oldKey)
	if err != nil || !bytes.Equal(plain, credential) {
		t.Fatal("previous key must open the envelope during rotation")
	}
	if _, err := Decrypt(first, scope, newKey); !errors.Is(err, ErrOpen) {
		t.Fatal("a new key alone must not open the old envelope")
	}
	if _, err := Decrypt(first, []byte("proxy-b:https://example.test:443"), oldKey); !errors.Is(err, ErrOpen) {
		t.Fatal("moving an envelope to another profile must fail")
	}
}

func TestKeyringV2MultiVersionResealAndOriginBinding(t *testing.T) {
	k1 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32))
	k2 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{22}, 32))
	kWrong := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{99}, 32))

	t.Setenv(EnvSealKeys, "k1:"+k1)
	kr1, err := NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	const secret = "tla_test_secret_marker_999"
	cred, err := kr1.SealOriginSecret(KindChannel, "east", "https://API.Example.COM/v1", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	if cred.KeyVersion != "k1" || KeyVersion(cred.Envelope) != "k1" || strings.Contains(cred.Envelope, secret) {
		t.Fatalf("unexpected sealed credential metadata: %+v", cred)
	}
	// Default port and path normalization on the same origin must open.
	plain, err := kr1.OpenOriginSecret(KindChannel, "east", "https://api.example.com:443/v2/extra", cred.Envelope)
	if err != nil || string(plain) != secret {
		t.Fatalf("canonical same-origin open failed: %v %q", err, plain)
	}

	// Origin changes (different object ID, kind, host, port, or scheme) must be rejected.
	for _, tc := range []struct {
		name, kind, id, url string
		want                error
	}{
		{"wrong_channel_id", KindChannel, "west", "https://api.example.com/v1", ErrScopeMismatch},
		{"wrong_kind", KindProxy, "east", "https://api.example.com:443", ErrOpen},
		{"wrong_host", KindChannel, "east", "https://evil.example.com/v1", ErrScopeMismatch},
		{"wrong_port", KindChannel, "east", "https://api.example.com:8443/v1", ErrScopeMismatch},
		{"wrong_scheme", KindChannel, "east", "http://api.example.com/v1", ErrScopeMismatch},
	} {
		if _, err := kr1.OpenOriginSecret(tc.kind, tc.id, tc.url, cred.Envelope); !errors.Is(err, tc.want) || !errors.Is(err, ErrOpen) {
			t.Fatalf("%s: expected %v, got %v", tc.name, tc.want, err)
		}
	}

	// Rotating keyring to k2,k1 reads k1 and reseals cleanly to k2.
	t.Setenv(EnvSealKeys, "k2:"+k2+",k1:"+k1)
	kr2, err := NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if !kr2.NeedsReseal(cred.Envelope) || kr2.PrimaryVersion() != "k2" {
		t.Fatalf("expected NeedsReseal=true with primary k2")
	}
	resealed, changed, err := kr2.ResealOriginSecret(KindChannel, "east", "https://api.example.com/v1", cred.Envelope)
	if err != nil || !changed || resealed.KeyVersion != "k2" || kr2.NeedsReseal(resealed.Envelope) {
		t.Fatalf("reseal failed: %+v changed=%v err=%v", resealed, changed, err)
	}

	// Dropping k1 leaves resealed k2 readable and rejects the old k1 envelope with ErrKeyNotInRing.
	t.Setenv(EnvSealKeys, "k2:"+k2)
	krOnly2, err := NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := krOnly2.OpenOriginSecret(KindChannel, "east", "https://api.example.com/v1", resealed.Envelope); err != nil || string(plain) != secret {
		t.Fatalf("resealed k2 open failed: %v", err)
	}
	if _, err := krOnly2.OpenOriginSecret(KindChannel, "east", "https://api.example.com/v1", cred.Envelope); !errors.Is(err, ErrKeyNotInRing) {
		t.Fatalf("expected ErrKeyNotInRing for retired k1, got %v", err)
	}

	// Wrong key bytes claiming k1 must fail with ErrOpen (not ErrScopeMismatch).
	t.Setenv(EnvSealKeys, "k1:"+kWrong)
	krWrong, err := NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := krWrong.OpenOriginSecret(KindChannel, "east", "https://api.example.com/v1", cred.Envelope); !errors.Is(err, ErrOpen) || errors.Is(err, ErrScopeMismatch) {
		t.Fatalf("expected ErrOpen (not scope mismatch) for wrong key bytes, got %v", err)
	}

	// Retired v1 envelopes are rejected while EnvSealKey + EnvPreviousSealKey v2 rotation still reseals.
	t.Setenv(EnvSealKeys, "")
	t.Setenv(EnvSealKey, k1)
	krOldSingle, err := NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	oldSingleCred, err := krOldSingle.SealOriginSecret(KindChannel, "east", "https://api.example.com/v1", []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvSealKey, k2)
	t.Setenv(EnvPreviousSealKey, k1)
	krEnvFallback, err := NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if KeyVersion("v1:dGVzdA==") != "" {
		t.Fatalf("retired v1 prefix must not report a key version, got %q", KeyVersion("v1:dGVzdA=="))
	}
	if _, err := krEnvFallback.OpenOriginSecret(KindChannel, "east", "https://api.example.com/v1", "v1:dGVzdA=="); !errors.Is(err, ErrOpen) {
		t.Fatalf("expected ErrOpen for retired v1 envelope, got %v", err)
	}
	v2Rotated, changed, err := krEnvFallback.ResealOriginSecret(KindChannel, "east", "https://api.example.com/v1", oldSingleCred.Envelope)
	if err != nil || !changed || !strings.HasPrefix(v2Rotated.Envelope, "v2:") {
		t.Fatalf("EnvPreviousSealKey v2 reseal failed: %+v changed=%v err=%v", v2Rotated, changed, err)
	}

	// Missing primary key fails closed with ErrUnavailable.
	t.Setenv(EnvSealKey, "")
	if _, err := NewKeyringFromEnv(); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable when sealing key missing, got %v", err)
	}
}

func TestParseKeyringValidationAndMaskSecret(t *testing.T) {
	k := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	for _, bad := range []string{"", "k1", "k1:not-base64", "k1:" + k + ",k1:" + k, ":bad", "k:1:" + k} {
		if _, err := ParseKeyring(bad); !errors.Is(err, ErrUnavailable) {
			t.Fatalf("expected ErrUnavailable for %q, got %v", bad, err)
		}
	}

	for _, sec := range []string{"", "a", "abc", "12345678", "123456789", "short-12char", "sk-proj-1234567890abcdef", "tla_test_secret_marker_999"} {
		masked := MaskSecret(sec)
		if sec == "" {
			if masked != "" {
				t.Fatalf("expected empty mask for empty secret, got %q", masked)
			}
			continue
		}
		if strings.Contains(masked, sec) || !strings.Contains(masked, "***") {
			t.Fatalf("unsafe mask for %q -> %q", sec, masked)
		}
	}
	if got := MaskSecret("sk-proj-abcdef1234"); got != "sk-***1234" {
		t.Fatalf("unexpected mask hint %q", got)
	}
	if got := MaskSecret("tla_test_secret_marker_999"); got != "tla_***_999" {
		t.Fatalf("unexpected mask hint %q", got)
	}
}

func TestConsoleSealKeyMessagesMatchEnvSealKey(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "i18n", "vendors.ts"))
	if err != nil {
		t.Fatal(err)
	}
	entryRe := regexp.MustCompile(`"(vendors\.encryption(?:Banner)?)":\s*"([^"]+)"`)
	envRe := regexp.MustCompile(`\bTOLLARCH_[A-Z0-9_]+\b`)
	matches := entryRe.FindAllStringSubmatch(string(raw), -1)
	counts := map[string]int{}
	for _, m := range matches {
		key, msg := m[1], m[2]
		counts[key]++
		envs := envRe.FindAllString(msg, -1)
		if !slices.Equal(envs, []string{EnvSealKey}) {
			t.Errorf("%s names %v, want [%s]: %q", key, envs, EnvSealKey, msg)
		}
	}
	for _, key := range []string{"vendors.encryption", "vendors.encryptionBanner"} {
		if counts[key] != 2 {
			t.Errorf("expected 2 locale entries for %s, got %d", key, counts[key])
		}
	}
	for _, root := range []string{
		filepath.Join("..", "..", "web", "src", "i18n"),
		filepath.Join("..", "..", "docs"),
	} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "site-docs") {
				return filepath.SkipDir
			}
			if d.IsDir() {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if strings.Contains(string(b), "TOLLARCH_SEAL_KEY") {
				t.Errorf("%s still references TOLLARCH_SEAL_KEY instead of %s", path, EnvSealKey)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
