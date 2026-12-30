package extension

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestCatalogTrustAndPin(t *testing.T) {
	dir := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	key := base64.StdEncoding.EncodeToString(der)
	var entry Entry
	if err := json.Unmarshal([]byte(signedProvider), &entry); err != nil {
		t.Fatal(err)
	}
	offer := Manifest{Schema: 2, ID: "example", Publisher: "Test", Version: "1.0.0", Entries: []Entry{entry}}
	write := func(change bool) {
		data, err := json.Marshal(offer)
		if err != nil {
			t.Fatal(err)
		}
		sig := ed25519.Sign(priv, data)
		if change {
			data = append(data, ' ')
		}
		env, _ := json.Marshal(map[string][]byte{"payload": data, "signature": sig})
		if err := os.WriteFile(filepath.Join(dir, "example.tollarch.json"), env, 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(false)
	c, err := Load(dir, key)
	if err != nil || len(c.Offers) != 1 || c.Rejected != 0 {
		t.Fatalf("valid: %+v %v", c, err)
	}
	first := c.Offers[0]
	if _, ok := c.Lookup("other", first.Digest); ok {
		t.Fatal("wrong ID accepted")
	}
	write(true)
	if c, _ := Load(dir, key); c.BadSignature != 1 || c.Rejected != 0 || len(c.Offers) > 0 {
		t.Fatalf("tamper accepted or misclassified: %+v", c)
	}
	offer.Version = "1.1.0"
	write(false)
	c, err = Load(dir, key)
	if err != nil || len(c.Offers) != 1 {
		t.Fatal("missing upgrade")
	}
	if _, ok := c.Lookup("example.usage", first.Digest); ok {
		t.Fatal("silent upgrade")
	}
	offer.Entries[0].Kind = "unknown"
	write(false)
	if c, _ := Load(dir, key); c.Rejected != 1 {
		t.Fatal("unknown kind accepted")
	}
	offer.Entries[0].Kind = ProviderKind
	for _, kind := range []string{"network", "invoke", "script"} {
		offer.Entries[0].Capabilities = map[string]Capability{kind: {Driver: "local-report-v1", Source: "api"}}
		write(false)
		if c, _ := Load(dir, key); c.Rejected != 1 {
			t.Fatal("executable declaration accepted")
		}
	}
	if _, err := Load(dir, ""); err == nil {
		t.Fatal("missing key")
	}
	if c, err := Load("", ""); err != nil || c.Configured {
		t.Fatal("not disabled by default")
	}
}

func makeTestEd25519Key(t *testing.T) (string, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(der), priv
}

func writeTestSignedEnvelope(t *testing.T, dir, pkgID string, priv ed25519.PrivateKey, payloadJSON string) {
	t.Helper()
	payload := []byte(payloadJSON)
	sig := ed25519.Sign(priv, payload)
	envBytes, err := json.Marshal(map[string][]byte{
		"payload":   payload,
		"signature": sig,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, pkgID+".tollarch.json"), envBytes, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestCatalogLoadErrorReasons(t *testing.T) {
	pubB64, priv := makeTestEd25519Key(t)

	// 1. Empty configured directory
	emptyDir := t.TempDir()
	c, err := Load(emptyDir, pubB64)
	if err != nil || !c.Configured || c.LoadError != "" || c.Unreadable != 0 || c.BadSignature != 0 || c.Rejected != 0 || len(c.Offers) != 0 {
		t.Fatalf("empty dir: err=%v catalog=%+v", err, c)
	}

	// 2. Malformed base64 public key and base64-encoded PEM public key
	pemFake := base64.StdEncoding.EncodeToString([]byte("-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEA\n-----END PUBLIC KEY-----\n"))
	for _, badKey := range []string{"not-valid-base64!!!", pemFake, base64.StdEncoding.EncodeToString([]byte("short"))} {
		c, err := Load(emptyDir, badKey)
		if !errors.Is(err, ErrInvalidPublicKey) || c.LoadError != LoadErrorInvalidKey {
			t.Fatalf("bad key %q: err=%v load_error=%q", badKey, err, c.LoadError)
		}
	}

	// 3. Unreadable / missing directory
	c, err = Load(filepath.Join(t.TempDir(), "does-not-exist"), pubB64)
	if !errors.Is(err, ErrDirectoryUnreadable) || c.LoadError != LoadErrorUnreadableDir {
		t.Fatalf("missing dir: err=%v load_error=%q", err, c.LoadError)
	}

	// 4. Mixed directory: 1 valid, 1 unreadable, 1 wrong signer, 1 invalid manifest signed by trusted key
	mixedDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(mixedDir, "unreadable.tollarch.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestSignedEnvelope(t, mixedDir, "valid", priv, `{"schema":2,"id":"valid","publisher":"Example","version":"1.0.0","entries":[`+signedProvider+`]}`)
	_, otherPriv := makeTestEd25519Key(t)
	writeTestSignedEnvelope(t, mixedDir, "wrongsig", otherPriv, `{"schema":2,"id":"wrongsig","publisher":"Example","version":"1.0.0","entries":[`+signedProvider+`]}`)
	writeTestSignedEnvelope(t, mixedDir, "badsch", priv, `{"schema":999,"id":"badsch","publisher":"Example","version":"1.0.0","entries":[]}`)

	c, err = Load(mixedDir, pubB64)
	if err != nil || c.LoadError != "" || c.Unreadable != 1 || c.BadSignature != 1 || c.Rejected != 1 || len(c.Offers) != 1 {
		t.Fatalf("mixed dir: err=%v catalog=%+v", err, c)
	}
}
