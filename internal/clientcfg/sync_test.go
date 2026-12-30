package clientcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestSyncAll_BuiltinsEndToEndLifecycle(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	xdgDir := filepath.Join(tmp, "xdg")
	dshDir := filepath.Join(tmp, "dsh")
	backupRoot := filepath.Join(tmp, "backups")

	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}

	// Pre-populate Claude Code and Codex configs to verify lossless merge + byte-exact restore.
	claudePath := filepath.Join(homeDir, ".claude", "settings.json")
	origClaude := []byte("{\n  \"theme\": \"dark\",\n  \"env\": {\n    \"USER_CUSTOM_FLAG\": \"keep-me\"\n  },\n  \"mcpServers\": {\n    \"local\": {\"command\": \"echo\"}\n  }\n}\n")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o700); err != nil {
		t.Fatalf("mkdir claude dir: %v", err)
	}
	if err := os.WriteFile(claudePath, origClaude, 0o644); err != nil {
		t.Fatalf("write claude config: %v", err)
	}

	codexPath := filepath.Join(homeDir, ".codex", "config.toml")
	origCodex := []byte("# user top comment\n[model_providers.other]\nbase_url = \"https://other.example/v1\"\n")
	if err := os.MkdirAll(filepath.Dir(codexPath), 0o700); err != nil {
		t.Fatalf("mkdir codex dir: %v", err)
	}
	if err := os.WriteFile(codexPath, origCodex, 0o644); err != nil {
		t.Fatalf("write codex config: %v", err)
	}

	secretKey := "tla_super_secret_e2e_key_987654321"
	opts := SyncOptions{
		BaseURL:       "https://tollarch.example.com/",
		APIKey:        secretKey,
		Model:         "claude-sonnet-4-5",
		HomeDir:       homeDir,
		XDGConfigHome: xdgDir,
		DSHHome:       dshDir,
		BackupRoot:    backupRoot,
		DryRun:        true,
	}

	// 1. DryRun: strictly zero disk writes + redacted preview for the 8 files of the 6 built-in harnesses.
	dryReport, err := SyncAll(opts)
	if err != nil {
		t.Fatalf("DryRun SyncAll failed: %v", err)
	}
	if !dryReport.DryRun {
		t.Fatalf("expected DryRun=true in report")
	}
	if len(dryReport.Results) != 8 {
		t.Fatalf("expected 8 files of the built-in harnesses, got %d", len(dryReport.Results))
	}

	assertNoSecretInReport(t, dryReport, secretKey)

	// Verify zero disk writes during DryRun.
	gotClaude, err := os.ReadFile(claudePath)
	if err != nil || !bytes.Equal(gotClaude, origClaude) {
		t.Fatalf("DryRun modified pre-existing claude config")
	}
	gotCodex, err := os.ReadFile(codexPath)
	if err != nil || !bytes.Equal(gotCodex, origCodex) {
		t.Fatalf("DryRun modified pre-existing codex config")
	}
	if _, err := os.Stat(backupRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DryRun should not create backupRoot, stat err=%v", err)
	}

	newlyCreatedPaths := []string{
		filepath.Join(xdgDir, "opencode", "opencode.json"),
		filepath.Join(homeDir, ".pi", "agent", "models.json"),
		filepath.Join(homeDir, ".gemini", "settings.json"),
		filepath.Join(homeDir, ".gemini", ".env"),
		filepath.Join(dshDir, "cordis.patch.yml"),
		filepath.Join(dshDir, ".env"),
	}
	for _, p := range newlyCreatedPaths {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("DryRun created file %s unexpectedly (err=%v)", p, err)
		}
	}
	for _, r := range dryReport.Results {
		if !r.Changed || r.Applied || !r.DryRun {
			t.Errorf("harness %s: unexpected dry-run flags changed=%v applied=%v dryRun=%v", r.HarnessID, r.Changed, r.Applied, r.DryRun)
		}
		if r.Preview == "" {
			t.Errorf("harness %s: expected non-empty redacted preview in dry-run", r.HarnessID)
		}
	}

	// 2. Real Sync: atomic writes + backups + secret redaction + unrelated keys preserved.
	opts.DryRun = false
	applyReport, err := SyncAll(opts)
	if err != nil {
		t.Fatalf("Apply SyncAll failed: %v", err)
	}
	assertNoSecretInReport(t, applyReport, secretKey)

	seenIDs := make(map[string]HarnessSyncResult, len(applyReport.Results))
	for _, r := range applyReport.Results {
		seenIDs[r.HarnessID] = r
		if !r.Changed || !r.Applied || r.DryRun {
			t.Errorf("harness %s: unexpected apply flags changed=%v applied=%v dryRun=%v", r.HarnessID, r.Changed, r.Applied, r.DryRun)
		}
		if r.SnapshotID == "" {
			t.Errorf("harness %s: expected non-empty SnapshotID", r.HarnessID)
		}
	}
	for _, wantID := range []string{"claude-code", "codex", "dsh", "gemini-cli", "opencode", "pi"} {
		if _, ok := seenIDs[wantID]; !ok {
			t.Errorf("missing built-in harness %q in SyncReport", wantID)
		}
	}
	if seenIDs["dsh"].Warning == "" {
		t.Errorf("expected version constraint warning note for dsh")
	}

	// Verify Claude preserved user fields and set 0600 permissions.
	claudeAfter, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatalf("read synced claude config: %v", err)
	}
	var claudeDoc map[string]any
	if err := json.Unmarshal(claudeAfter, &claudeDoc); err != nil {
		t.Fatalf("unmarshal synced claude config: %v", err)
	}
	if claudeDoc["theme"] != "dark" {
		t.Errorf("expected preserved theme=dark, got %v", claudeDoc["theme"])
	}
	envMap, _ := claudeDoc["env"].(map[string]any)
	if envMap["USER_CUSTOM_FLAG"] != "keep-me" {
		t.Errorf("expected preserved USER_CUSTOM_FLAG=keep-me, got %v", envMap["USER_CUSTOM_FLAG"])
	}
	if envMap["ANTHROPIC_BASE_URL"] != "https://tollarch.example.com" {
		t.Errorf("expected Claude base URL without /v1, got %v", envMap["ANTHROPIC_BASE_URL"])
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(claudePath)
		if err != nil {
			t.Fatalf("stat claude config: %v", err)
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("expected claude config perm 0600, got %o", perm)
		}
	}

	// Verify Codex preserved comments & other provider block.
	codexAfter, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatalf("read synced codex config: %v", err)
	}
	if !strings.Contains(string(codexAfter), "# user top comment") || !strings.Contains(string(codexAfter), "[model_providers.other]") {
		t.Errorf("codex sync did not preserve existing comments/providers:\n%s", string(codexAfter))
	}
	if !strings.Contains(string(codexAfter), `base_url = "https://tollarch.example.com/v1"`) {
		t.Errorf("codex sync missing expected /v1 base_url:\n%s", string(codexAfter))
	}

	// 3. Second Sync: completely idempotent (Changed == false, Applied == false).
	secondReport, err := SyncAll(opts)
	if err != nil {
		t.Fatalf("Second SyncAll failed: %v", err)
	}
	assertNoSecretInReport(t, secondReport, secretKey)
	for _, r := range secondReport.Results {
		if r.Changed || r.Applied {
			t.Errorf("harness %s: expected idempotent no-op on second sync, got changed=%v applied=%v", r.HarnessID, r.Changed, r.Applied)
		}
		if r.SnapshotID != "" {
			t.Errorf("harness %s: expected no new snapshot on second sync, got %q", r.HarnessID, r.SnapshotID)
		}
	}

	// 4. Restore: byte-for-byte restore of pre-existing files, removal of newly created files.
	restored := 0
	for id := range seenIDs {
		results, err := RestoreHarness(opts, id)
		if err != nil {
			t.Fatalf("RestoreHarness %s failed: %v", id, err)
		}
		restored += len(results)
	}
	if restored != 8 {
		t.Fatalf("expected 8 restored targets, got %d", restored)
	}

	claudeRestored, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatalf("read restored claude config: %v", err)
	}
	if !bytes.Equal(claudeRestored, origClaude) {
		t.Errorf("claude config not restored byte-for-byte.\nwant:\n%s\ngot:\n%s", origClaude, claudeRestored)
	}

	codexRestored, err := os.ReadFile(codexPath)
	if err != nil {
		t.Fatalf("read restored codex config: %v", err)
	}
	if !bytes.Equal(codexRestored, origCodex) {
		t.Errorf("codex config not restored byte-for-byte.\nwant:\n%s\ngot:\n%s", origCodex, codexRestored)
	}

	for _, p := range newlyCreatedPaths {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("expected newly created file %s to be removed on restore, err=%v", p, err)
		}
	}
}

func TestSyncAll_ExtraManifestDirCustomYAML(t *testing.T) {
	tmp := t.TempDir()
	homeDir := filepath.Join(tmp, "home")
	extraDir := filepath.Join(tmp, "harnesses.d")
	backupRoot := filepath.Join(tmp, "backups")

	if err := os.MkdirAll(homeDir, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.MkdirAll(extraDir, 0o700); err != nil {
		t.Fatalf("mkdir extraDir: %v", err)
	}

	// Custom JSON harness + custom ENV harness + custom TOML harness.
	customJSON := `id: custom-json-agent
display_name: Custom JSON Agent
protocol: openai_chat
config_format: json
config_path: ~/.custom-json/config.json
managed_keys:
  - providers.tollarch
`
	customENV := `id: custom-env-agent
display_name: Custom ENV Agent
protocol: openai_chat
config_format: env
config_path: ~/.custom-env/tollarch.env
env_vars:
  CUSTOM_BASE_URL: "{{base_url}}"
  CUSTOM_SECRET_TOKEN: "{{api_key}}"
  CUSTOM_MODEL: "{{model}}"
`
	customTOML := `id: custom-toml-agent
display_name: Custom TOML Agent
protocol: openai_responses
config_format: toml
config_path: ~/.custom-toml/config.toml
toml_block:
  start_marker: "# BEGIN CUSTOM"
  end_marker: "# END CUSTOM"
  section: providers.tollarch
`
	for name, body := range map[string]string{
		"custom-json.yaml": customJSON,
		"custom-env.yaml":  customENV,
		"custom-toml.yaml": customTOML,
	} {
		if err := os.WriteFile(filepath.Join(extraDir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	// Pre-populate custom .env file with unrelated user line to ensure preservation.
	envPath := filepath.Join(homeDir, ".custom-env", "tollarch.env")
	origEnv := []byte("UNRELATED_VAR=\"keep\"\n")
	if err := os.MkdirAll(filepath.Dir(envPath), 0o700); err != nil {
		t.Fatalf("mkdir custom-env: %v", err)
	}
	if err := os.WriteFile(envPath, origEnv, 0o600); err != nil {
		t.Fatalf("write orig env: %v", err)
	}

	// Use a non-prefixed arbitrary secret to prove redaction works beyond tla_*/sk-* patterns.
	customSecret := "ultra_secret_custom_token_xyz_777"
	opts := SyncOptions{
		BaseURL:          "https://gateway.internal.example",
		APIKey:           customSecret,
		Model:            "gpt-5-mini",
		HomeDir:          homeDir,
		BackupRoot:       backupRoot,
		ExtraManifestDir: extraDir,
		HarnessIDs:       []string{"custom-json-agent", "custom-env-agent", "custom-toml-agent"},
		DryRun:           true,
	}

	dryRep, err := SyncAll(opts)
	if err != nil {
		t.Fatalf("DryRun custom harnesses failed: %v", err)
	}
	if len(dryRep.Results) != 3 {
		t.Fatalf("expected 3 results, got %d", len(dryRep.Results))
	}
	assertNoSecretInReport(t, dryRep, customSecret)

	opts.DryRun = false
	rep, err := SyncAll(opts)
	if err != nil {
		t.Fatalf("Apply custom harnesses failed: %v", err)
	}
	assertNoSecretInReport(t, rep, customSecret)

	envData, err := os.ReadFile(envPath)
	if err != nil {
		t.Fatalf("read custom env file: %v", err)
	}
	if !strings.Contains(string(envData), `UNRELATED_VAR="keep"`) {
		t.Errorf("custom env file lost unrelated user line:\n%s", string(envData))
	}
	if !strings.Contains(string(envData), `CUSTOM_BASE_URL="https://gateway.internal.example/v1"`) {
		t.Errorf("custom env file missing expected CUSTOM_BASE_URL:\n%s", string(envData))
	}

	// Idempotent second run.
	rep2, err := SyncAll(opts)
	if err != nil {
		t.Fatalf("Second sync custom harnesses failed: %v", err)
	}
	for _, r := range rep2.Results {
		if r.Changed || r.Applied {
			t.Errorf("custom harness %s not idempotent: changed=%v applied=%v", r.HarnessID, r.Changed, r.Applied)
		}
	}

	// Restore returns the env file byte-for-byte and removes newly created custom files.
	for _, r := range rep.Results {
		if _, err := Restore(backupRoot, r.TargetPath); err != nil {
			t.Fatalf("Restore %s failed: %v", r.TargetPath, err)
		}
	}
	restoredEnv, err := os.ReadFile(envPath)
	if err != nil || !bytes.Equal(restoredEnv, origEnv) {
		t.Errorf("custom env file not restored byte-for-byte")
	}
	if _, err := os.Stat(filepath.Join(homeDir, ".custom-json", "config.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected custom JSON file removed after Restore")
	}
}

func TestSyncAll_SecurityAndErrorHandling(t *testing.T) {
	t.Run("symlink escape rejected with zero writes", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlink test requires unix permissions")
		}
		tmp := t.TempDir()
		homeDir := filepath.Join(tmp, "home")
		outsideFile := filepath.Join(tmp, "outside.json")
		if err := os.MkdirAll(filepath.Join(homeDir, ".claude"), 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(outsideFile, []byte(`{"outside":true}`), 0o600); err != nil {
			t.Fatalf("write outside: %v", err)
		}
		if err := os.Symlink(outsideFile, filepath.Join(homeDir, ".claude", "settings.json")); err != nil {
			t.Fatalf("symlink: %v", err)
		}

		secret := "tla_symlink_test_secret_12345"
		_, err := SyncAll(SyncOptions{
			BaseURL:    "https://tollarch.example.com",
			APIKey:     secret,
			Model:      "claude-sonnet-4-5",
			HomeDir:    homeDir,
			BackupRoot: filepath.Join(tmp, "backups"),
		})
		if err == nil {
			t.Fatalf("expected error on symlink escape")
		}
		if !errors.Is(err, ErrPathTraversal) {
			t.Fatalf("expected ErrPathTraversal, got %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error message leaked plaintext API key: %v", err)
		}
		// Pre-validation must prevent other harnesses (e.g. codex) from being written.
		if _, statErr := os.Stat(filepath.Join(homeDir, ".codex", "config.toml")); !errors.Is(statErr, os.ErrNotExist) {
			t.Fatalf("expected zero writes when pre-validation fails, codex stat err=%v", statErr)
		}
	})

	t.Run("invalid extra manifest path traversal rejected", func(t *testing.T) {
		tmp := t.TempDir()
		extraDir := filepath.Join(tmp, "harnesses.d")
		if err := os.MkdirAll(extraDir, 0o700); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		badYAML := `id: evil-agent
display_name: Evil Agent
protocol: openai_chat
config_format: json
config_path: ~/.ssh/authorized_keys
`
		if err := os.WriteFile(filepath.Join(extraDir, "evil.yaml"), []byte(badYAML), 0o600); err != nil {
			t.Fatalf("write bad yaml: %v", err)
		}

		secret := "tla_evil_manifest_secret_999"
		_, err := SyncAll(SyncOptions{
			BaseURL:          "https://tollarch.example.com",
			APIKey:           secret,
			HomeDir:          filepath.Join(tmp, "home"),
			ExtraManifestDir: extraDir,
		})
		if err == nil {
			t.Fatalf("expected error for sensitive path manifest")
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked secret: %v", err)
		}
	})

	t.Run("unknown harness id rejected", func(t *testing.T) {
		tmp := t.TempDir()
		secret := "tla_unknown_harness_secret"
		_, err := SyncAll(SyncOptions{
			BaseURL:    "https://tollarch.example.com",
			APIKey:     secret,
			HomeDir:    tmp,
			Model:      "gpt-5",
			HarnessIDs: []string{"does-not-exist"},
		})
		if !errors.Is(err, ErrUnknownHarness) {
			t.Fatalf("expected ErrUnknownHarness, got %v", err)
		}
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("error leaked secret: %v", err)
		}
	})

	t.Run("manual edit to managed TOML block requires Force", func(t *testing.T) {
		tmp := t.TempDir()
		homeDir := filepath.Join(tmp, "home")
		backupRoot := filepath.Join(tmp, "backups")
		secret := "tla_force_test_secret_abc"
		opts := SyncOptions{
			BaseURL:    "https://tollarch.example.com",
			APIKey:     secret,
			Model:      "gpt-5-codex",
			HomeDir:    homeDir,
			BackupRoot: backupRoot,
			HarnessIDs: []string{"codex"},
		}
		if _, err := SyncAll(opts); err != nil {
			t.Fatalf("initial codex sync failed: %v", err)
		}

		codexPath := filepath.Join(homeDir, ".codex", "config.toml")
		raw, err := os.ReadFile(codexPath)
		if err != nil {
			t.Fatalf("read codex: %v", err)
		}
		tampered := strings.Replace(string(raw), "gpt-5-codex", "manual-override", 1)
		if err := os.WriteFile(codexPath, []byte(tampered), 0o644); err != nil {
			t.Fatalf("tamper codex: %v", err)
		}

		if _, err := SyncAll(opts); !errors.Is(err, ErrManagedBlockModified) {
			t.Fatalf("expected ErrManagedBlockModified without Force, got %v", err)
		}

		opts.Force = true
		rep, err := SyncAll(opts)
		if err != nil {
			t.Fatalf("Force sync failed: %v", err)
		}
		if !rep.Results[0].Applied {
			t.Fatalf("expected Applied=true with Force=true")
		}
	})
}

func TestGenerateClientSnippet(t *testing.T) {
	secrets := []string{
		"tla_live_secret_token_987654321",
		"sk-customprovidersecret12345678",
		"arbitrary_nonprefixed_secret_42",
	}

	for _, secret := range secrets {
		for _, clientID := range []string{"cherry-studio", "cursor", "open-webui", "dify"} {
			t.Run(clientID+"/"+secret[:6], func(t *testing.T) {
				snip, err := GenerateClientSnippet(clientID, "https://tollarch.example.com/", secret, "gpt-5")
				if err != nil {
					t.Fatalf("GenerateClientSnippet(%q) failed: %v", clientID, err)
				}
				if !snip.ReadOnly {
					t.Errorf("expected ReadOnly=true")
				}
				if snip.ClientID != clientID {
					t.Errorf("ClientID = %q, want %q", snip.ClientID, clientID)
				}
				if snip.BaseURL != "https://tollarch.example.com/v1" {
					t.Errorf("BaseURL = %q, want https://tollarch.example.com/v1", snip.BaseURL)
				}
				if snip.Model != "gpt-5" {
					t.Errorf("Model = %q, want gpt-5", snip.Model)
				}
				if snip.Snippet == "" {
					t.Errorf("expected non-empty Snippet")
				}
				if len(snip.Instructions) == 0 {
					t.Errorf("expected non-empty Instructions")
				}
				if len(snip.Fields) == 0 {
					t.Errorf("expected non-empty Fields")
				}
				if snip.Format == "json" {
					var parsed map[string]any
					if err := json.Unmarshal([]byte(snip.Snippet), &parsed); err != nil {
						t.Errorf("expected valid JSON snippet for %s: %v\n%s", clientID, err, snip.Snippet)
					}
				}
				// Verify zero plaintext API key anywhere in the returned ClientSnippet.
				encoded, err := json.Marshal(snip)
				if err != nil {
					t.Fatalf("marshal snippet: %v", err)
				}
				if strings.Contains(string(encoded), secret) {
					t.Fatalf("ClientSnippet leaked plaintext API key for %s: %s", clientID, string(encoded))
				}
			})
		}
	}

	// Case-insensitive lookup works.
	snip, err := GenerateClientSnippet("  Cherry-Studio  ", "https://tollarch.example.com", "", "gpt-5")
	if err != nil {
		t.Fatalf("case-insensitive GenerateClientSnippet failed: %v", err)
	}
	if snip.RedactedKey != "<TOLLARCH_API_KEY>" {
		t.Errorf("expected placeholder key when apiKey is empty, got %q", snip.RedactedKey)
	}

	// Without a model there is nothing to recommend, so no name is made up.
	if _, err := GenerateClientSnippet("cursor", "https://tollarch.example.com", "", ""); !errors.Is(err, ErrInvalidOptions) {
		t.Errorf("expected ErrInvalidOptions without a model, got %v", err)
	}

	// Invalid clientID returns ErrUnsupportedClient and never leaks apiKey.
	secret := "tla_invalid_client_secret_999"
	_, err = GenerateClientSnippet("unknown-gui-app", "https://tollarch.example.com", secret, "gpt-5")
	if !errors.Is(err, ErrUnsupportedClient) {
		t.Fatalf("expected ErrUnsupportedClient, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}

	// Invalid baseURL returns ErrInvalidOptions and never leaks apiKey.
	_, err = GenerateClientSnippet("cursor", "ftp://bad-scheme.example", secret, "gpt-5")
	if !errors.Is(err, ErrInvalidOptions) {
		t.Fatalf("expected ErrInvalidOptions for bad baseURL, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("error leaked secret: %v", err)
	}
}

func assertNoSecretInReport(t *testing.T, report SyncReport, secret string) {
	t.Helper()
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("SyncReport leaked plaintext API key %q:\n%s", secret, string(raw))
	}
	for _, r := range report.Results {
		if strings.Contains(r.Preview, secret) {
			t.Fatalf("harness %s Preview leaked plaintext API key:\n%s", r.HarnessID, r.Preview)
		}
		if strings.Contains(r.Warning, secret) {
			t.Fatalf("harness %s Warning leaked plaintext API key:\n%s", r.HarnessID, r.Warning)
		}
	}
}

func TestSyncAll_ReviewFixes_SensitiveSymlinkEscapedSecretAndTOMLInjection(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sshTarget := filepath.Join(sshDir, "authorized_keys")
	if err := os.WriteFile(sshTarget, []byte("ssh-ed25519 AAAA"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Important #4 (kills Mutation 3): symlink inside HOME pointing to ~/.ssh must be rejected.
	claudeDir := filepath.Join(home, ".claude")
	if err := os.MkdirAll(claudeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sshTarget, filepath.Join(claudeDir, "settings.json")); err != nil {
		t.Fatal(err)
	}
	_, err := SyncAll(SyncOptions{
		BaseURL:    "https://gateway.example.com/v1",
		APIKey:     `raw"quote\secret`,
		Model:      "gpt-4o",
		HomeDir:    home,
		BackupRoot: filepath.Join(t.TempDir(), "backups"),
		HarnessIDs: []string{"claude-code"},
		DryRun:     true,
	})
	if err == nil || !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal for symlink to ~/.ssh, got %v", err)
	}

	// Important #1: baseDir itself symlinked to ~/.ssh must be rejected.
	if err := verifyNoSymlinkEscape(sshDir, filepath.Join(sshDir, "cfg.json"), home); err == nil || !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal when baseDir is ~/.ssh, got %v", err)
	}

	// Important #2: escaped quote/backslash secret must not leak in sanitizeSecret.
	escapedKey := `my"secret\val`
	diffSample := `+"api_key": "my\"secret\\val"`
	redacted := sanitizeSecret(diffSample, escapedKey)
	if strings.Contains(redacted, `my\"secret\\val`) || strings.Contains(redacted, escapedKey) {
		t.Fatalf("escaped secret leaked in sanitizeSecret: %s", redacted)
	}

	// Important #3: malicious TOML section containing newline/brackets must be rejected.
	if _, err := buildManagedTOML(manifest.HarnessManifest{
		ID:       "bad",
		Protocol: manifest.ProtocolOpenAIResponses,
		TOMLBlock: &manifest.TOMLBlock{
			StartMarker: "# start",
			EndMarker:   "# end",
			Section:     "ok]\n[injected",
		},
	}, "https://gateway.example.com", "gpt-4o"); err == nil {
		t.Fatalf("expected error for malicious TOML section injection")
	}
}
