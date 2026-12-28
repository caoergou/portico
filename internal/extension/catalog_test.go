package extension

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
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
		if err := os.WriteFile(filepath.Join(dir, "example.portico.json"), env, 0600); err != nil {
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
	if c, _ := Load(dir, key); c.Rejected != 1 || len(c.Offers) > 0 {
		t.Fatal("tamper accepted")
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
