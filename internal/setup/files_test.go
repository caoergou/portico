package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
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

func TestSetupReadTokenDuringStartup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var token string
		done := make(chan struct{})
		go func() {
			defer close(done)
			time.Sleep(2 * time.Second)
			var err error
			token, err = Generate(dir, "setup-token", true)
			if err != nil {
				t.Error(err)
			}
		}()
		value, err := ReadToken(dir, start)
		elapsed := time.Since(start)
		<-done
		if err != nil || value == "" || value != token || elapsed > 2500*time.Millisecond {
			t.Fatalf("expected the new token as soon as it was written, got error %v after %v", err, elapsed)
		}
	})
}

func TestSetupReadTokenNoServer(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "keys")
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		value, err := ReadToken(dir, start)
		if value != "" || err == nil || !strings.Contains(err.Error(), "starting") ||
			!strings.Contains(err.Error(), "expired") || time.Since(start) != 10*time.Second {
			t.Fatalf("missing token should report possible causes after ten seconds, got %v after %v", err, time.Since(start))
		}
	})
}

func TestSetupReadTokenInvalidFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("missing", filepath.Join(dir, "setup-token")); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if value, err := ReadToken(dir, start); value != "" || err == nil || time.Since(start) != 0 {
			t.Fatal("an invalid token file should fail without waiting")
		}
	})
}

func TestSetupReadTokenAfterCompletion(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	MarkComplete(dir)
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		value, err := ReadToken(dir, start)
		if value != "" || err == nil || !strings.HasPrefix(err.Error(), "setup is complete") || time.Since(start) != 0 {
			t.Fatal("completed setup should fail immediately")
		}
	})
	token, err := GenerateToken(dir)
	if err != nil || complete(dir) {
		t.Fatal("new setup retained an old completion marker")
	}
	if value, err := ReadToken(dir, time.Now()); err != nil || value != token {
		t.Fatal("new setup token unavailable")
	}
}
