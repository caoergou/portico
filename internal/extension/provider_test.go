package extension

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const signedProvider = `{"id":"usage","kind":"provider","subtype":"subscription","contract":1,"name":"Example","vendor":"example","product":"team","regions":["global"],"terms":"https://example.org/usage","reviewed":"2026-12-01","capabilities":{"usage.read":{"driver":"local-report-v1","source":"export"}}}`

func TestProviderPackage(t *testing.T) {
	dir := t.TempDir()
	pub, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	write := func(entries ...string) Catalog {
		data := []byte(`{"schema":2,"id":"example","publisher":"Test","version":"1.0.0","entries":[` + strings.Join(entries, ",") + `]}`)
		raw, _ := json.Marshal(map[string][]byte{"payload": data, "signature": ed25519.Sign(private, data)})
		if err := os.WriteFile(filepath.Join(dir, "example.tollarch.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(dir, base64.StdEncoding.EncodeToString(der))
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	second := strings.Replace(signedProvider, `"id":"usage"`, `"id":"daily"`, 1)
	c := write(signedProvider, second)
	if c.Rejected != 0 || len(c.Offers) != 2 {
		t.Fatalf("signed multi-entry package rejected: %+v", c)
	}
	if c.Offers[0].ID != "example.usage" || c.Offers[1].ID != "example.daily" || c.Offers[0].Kind != "provider" || c.Offers[1].Digest != c.Offers[0].Digest {
		t.Fatal("lost package identity or type")
	}
	for _, swap := range [][2]string{{"provider", "subscription"}, {"subscription", "unknown"}, {`"contract":1`, `"contract":2`}, {"usage.read", "inference"}, {"local-report-v1", "network"}, {"export", "script"}, {`["global"]`, `[]`}, {`"vendor":"example"`, `"vendor":""`}, {`"daily"`, `"usage"`}, {`"contract":1`, `"contract":2,"contract":1`}, {`"contract":1`, `"Contract":1`}, {`"source":"export"`, `"source":"export","token":"untrusted"`}} {
		candidate := strings.Replace(second, swap[0], swap[1], 1)
		if rejected := write(signedProvider, candidate); rejected.Rejected != 1 || len(rejected.Offers) > 0 {
			t.Errorf("invalid entry accepted for %s", swap[1])
		}
	}
}
