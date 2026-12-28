package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupKeyFilePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	if _, err := Generate(dir, "credential-key", false); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "credential-key"))
	if err != nil {
		t.Fatal(err)
	}
	if !ownedBy(info, os.Geteuid()) || ownedBy(info, os.Geteuid()+1) {
		t.Fatal("file owner check did not match the process uid")
	}
	for _, mode := range []os.FileMode{0770, 0702} {
		if err := os.Chmod(dir, mode); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(dir, "credential-key"); err == nil || !strings.Contains(err.Error(), "writable") {
			t.Fatalf("allowed insecure key directory mode %#o", mode)
		}
		if _, err := Generate(dir, "setup-token", true); err == nil {
			t.Fatalf("wrote into insecure key directory mode %#o", mode)
		}
	}
}

func TestSetupReadTokenExpiry(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	token, err := Generate(dir, "setup-token", true)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, "setup-token"))
	if err != nil {
		t.Fatal(err)
	}
	deadline := info.ModTime().Add(TokenLifetime)
	if value, err := ReadToken(dir, deadline.Add(-time.Nanosecond)); err != nil || value != token {
		t.Fatal("valid token unavailable")
	}
	if value, err := ReadToken(dir, deadline); err == nil || !strings.Contains(err.Error(), "expired") || value != "" {
		t.Fatal("expired token was readable")
	}
}
