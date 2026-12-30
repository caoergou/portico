package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAgentGuideCLIFlowNoSecretsAndByteForByteReset(t *testing.T) {
	const (
		testCode   = "ABCD-EFGH"
		testSecret = "S234567890123456789012345678901234567890123"
		testKey    = "tla_secret_key_must_never_appear_in_output"
	)

	origOpen := openBrowserFn
	origUnit := loginPollUnit
	t.Cleanup(func() {
		openBrowserFn = origOpen
		loginPollUnit = origUnit
	})
	openBrowserFn = func(string) {}
	loginPollUnit = time.Millisecond

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/connect/login":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code":       testCode,
				"secret":     testSecret,
				"expires_in": 300,
				"interval":   1,
			})
		case "/connect/login/poll":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status":  "approved",
				"key":     testKey,
				"account": "alice@example.com",
			})
		case "/portal/api/models":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{
						"id":               "claude-sonnet-4",
						"availability":     "ready",
						"client_protocols": []string{"anthropic"},
						"claude_code":      true,
					},
				},
			})
		case "/portal/api/slots":
			_ = json.NewEncoder(w).Encode(map[string]any{"slots": []any{}})
		case "/portal/api/me":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"principal": map[string]any{"user": "alice", "name": "Alice"},
				"currency":  map[string]any{"display": "USD", "rates": map[string]float64{}},
			})
		case "/portal/api/me/limits":
			_ = json.NewEncoder(w).Encode(map[string]any{"limits": []any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))

	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	settingsPath := filepath.Join(claudeDir, "settings.json")
	original := []byte("{\n  \"theme\": \"dark\",\n  \"env\": {\n    \"KEEP_ME\": \"1\"\n  }\n}\n")
	if err := os.WriteFile(settingsPath, original, 0o600); err != nil {
		t.Fatal(err)
	}

	assertNoSecret := func(step, stdout, stderr string) {
		t.Helper()
		for _, leak := range []string{testKey, testSecret} {
			if strings.Contains(stdout, leak) || strings.Contains(stderr, leak) {
				t.Fatalf("%s leaked secret to output:\nstdout: %s\nstderr: %s", step, stdout, stderr)
			}
		}
	}

	// Step 2: login --base <url> --allow-http --no-browser
	var out, errBuf bytes.Buffer
	if err := run([]string{"login", "--base", srv.URL, "--allow-http", "--no-browser"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("login failed: %v (stderr: %s)", err, errBuf.String())
	}
	assertNoSecret("login", out.String(), errBuf.String())
	if !strings.Contains(out.String(), srv.URL+"/cli/login?code="+testCode) {
		t.Fatalf("login output missing browser approval link:\n%s", out.String())
	}

	// Step 3a: setup claude --dry-run (no files modified)
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"setup", "claude", "--dry-run"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("setup --dry-run failed: %v (stderr: %s)", err, errBuf.String())
	}
	assertNoSecret("setup --dry-run", out.String(), errBuf.String())
	afterDry, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterDry, original) {
		t.Fatalf("setup --dry-run modified settings.json:\ngot: %s", afterDry)
	}

	// Step 3b: setup claude (backs up and updates)
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"setup", "claude"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("setup failed: %v (stderr: %s)", err, errBuf.String())
	}
	assertNoSecret("setup", out.String(), errBuf.String())
	if !strings.Contains(out.String(), "Backup:") || !strings.Contains(out.String(), "Updated:") {
		t.Fatalf("setup output missing Backup:/Updated: lines:\n%s", out.String())
	}

	// Step 4: status (safe verification check)
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"status"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("status failed: %v (stderr: %s)", err, errBuf.String())
	}
	assertNoSecret("status", out.String(), errBuf.String())

	// Undo: reset claude restores original file byte-for-byte and removes stored credentials
	out.Reset()
	errBuf.Reset()
	if err := run([]string{"reset", "claude"}, strings.NewReader(""), &out, &errBuf); err != nil {
		t.Fatalf("reset failed: %v (stderr: %s)", err, errBuf.String())
	}
	assertNoSecret("reset", out.String(), errBuf.String())
	restored, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, original) {
		t.Fatalf("reset did not restore settings.json byte-for-byte:\nwant: %q\ngot:  %q", original, restored)
	}
	if cred, err := loadCredentials(home); err != nil || cred != nil {
		t.Fatalf("expected credentials removed after reset, got cred=%v err=%v", cred, err)
	}
}
