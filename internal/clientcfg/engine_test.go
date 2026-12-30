package clientcfg

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestMergeJSONPreservesUnrelatedAndIdempotent(t *testing.T) {
	existing := []byte(`{
  "theme": "dark",
  "hooks": ["pre-commit", "post-save"],
  "custom": {
    "nested": true,
    "count": 42,
    "items": [1, "two", {"three": 3}]
  },
  "env": {
    "USER_CUSTOM_FLAG": "keep-me",
    "ANTHROPIC_BASE_URL": "https://old.example"
  }
}
`)
	managed := map[string]any{
		"env": map[string]any{
			"ANTHROPIC_BASE_URL":   "https://gateway.example",
			"ANTHROPIC_AUTH_TOKEN": "tla_test_marker_json_001",
			"ANTHROPIC_MODEL":      "claude-sonnet-4",
		},
	}

	first, err := MergeJSON(existing, managed)
	if err != nil {
		t.Fatalf("first MergeJSON failed: %v", err)
	}
	if !bytes.HasSuffix(first, []byte("\n")) {
		t.Fatalf("expected trailing newline in merged JSON")
	}
	if !strings.Contains(string(first), "\n  \"env\": {\n") {
		t.Fatalf("expected 2-space indentation, got:\n%s", first)
	}

	var parsed map[string]any
	if err := json.Unmarshal(first, &parsed); err != nil {
		t.Fatalf("merged output is not valid JSON: %v", err)
	}
	if parsed["theme"] != "dark" {
		t.Fatalf("unrelated top-level field lost: %v", parsed["theme"])
	}
	hooks, ok := parsed["hooks"].([]any)
	if !ok || len(hooks) != 2 || hooks[0] != "pre-commit" || hooks[1] != "post-save" {
		t.Fatalf("unrelated array modified: %#v", parsed["hooks"])
	}
	custom, ok := parsed["custom"].(map[string]any)
	if !ok || custom["nested"] != true || custom["count"] != float64(42) {
		t.Fatalf("unrelated nested object modified: %#v", parsed["custom"])
	}
	env, ok := parsed["env"].(map[string]any)
	if !ok {
		t.Fatalf("env object missing")
	}
	if env["USER_CUSTOM_FLAG"] != "keep-me" {
		t.Fatalf("unrelated nested env key lost: %#v", env)
	}
	if env["ANTHROPIC_BASE_URL"] != "https://gateway.example" || env["ANTHROPIC_MODEL"] != "claude-sonnet-4" {
		t.Fatalf("managed keys not updated: %#v", env)
	}

	// Second run must be strictly byte-identical (idempotent).
	second, err := MergeJSON(first, managed)
	if err != nil {
		t.Fatalf("second MergeJSON failed: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("MergeJSON is not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestMergeJSONEmptyAndInvalidInputs(t *testing.T) {
	managed := map[string]any{"env": map[string]string{"ANTHROPIC_MODEL": "claude-sonnet-4"}}

	for _, empty := range [][]byte{nil, {}, []byte("   \n\t  ")} {
		out, err := MergeJSON(empty, managed)
		if err != nil {
			t.Fatalf("MergeJSON(%q) failed: %v", empty, err)
		}
		if !strings.Contains(string(out), `"ANTHROPIC_MODEL": "claude-sonnet-4"`) {
			t.Fatalf("unexpected output for empty input:\n%s", out)
		}
	}

	invalidCases := []struct {
		name  string
		input string
	}{
		{"syntax_error", `{"env": {`},
		{"array_root", `["a", "b"]`},
		{"scalar_root", `"hello"`},
		{"trailing_tokens", `{"a": 1} {"b": 2}`},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := MergeJSON([]byte(tc.input), managed); !errors.Is(err, ErrInvalidJSON) {
				t.Fatalf("expected ErrInvalidJSON, got %v", err)
			}
		})
	}
}

func TestMergeTOMLManagedBlockPreservesUserContentAndDetectsDrift(t *testing.T) {
	existing := []byte(`# User global Codex settings
approval_policy = "on-request"

# Custom enterprise provider — must stay untouched
[model_providers.custom_corp]
base_url = "https://corp.internal/v1"
env_key = "CORP_API_KEY"
wire_api = "responses"
`)
	managedV1 := `model = "gpt-5"
model_provider = "tollarch"

[model_providers.tollarch]
base_url = "https://gateway.example/v1"
env_key = "TOLLARCH_API_KEY"
wire_api = "responses"
`
	first, err := MergeTOMLManagedBlock(existing, managedV1, false)
	if err != nil {
		t.Fatalf("initial MergeTOMLManagedBlock failed: %v", err)
	}
	firstStr := string(first)
	if !strings.Contains(firstStr, "# User global Codex settings") || !strings.Contains(firstStr, "[model_providers.custom_corp]") {
		t.Fatalf("user comments or other provider block lost:\n%s", firstStr)
	}
	if !strings.Contains(firstStr, ManagedBlockStart) || !strings.Contains(firstStr, ManagedBlockEnd) {
		t.Fatalf("managed markers missing:\n%s", firstStr)
	}

	// Idempotent second run.
	second, err := MergeTOMLManagedBlock(first, managedV1, false)
	if err != nil {
		t.Fatalf("second MergeTOMLManagedBlock failed: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("MergeTOMLManagedBlock not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
	}

	// Clean Tollarch-driven update (no manual edits) succeeds without force.
	managedV2 := strings.ReplaceAll(managedV1, `"gpt-5"`, `"gpt-5.2"`)
	updated, err := MergeTOMLManagedBlock(first, managedV2, false)
	if err != nil {
		t.Fatalf("clean managed update failed: %v", err)
	}
	if !strings.Contains(string(updated), `model = "gpt-5.2"`) || !strings.Contains(string(updated), "[model_providers.custom_corp]") {
		t.Fatalf("updated TOML missing expected content:\n%s", updated)
	}

	// Simulate manual user edit inside the managed block.
	manuallyEdited := bytes.Replace(updated, []byte(`model = "gpt-5.2"`), []byte(`model = "user-hand-edited"`), 1)
	if _, err := MergeTOMLManagedBlock(manuallyEdited, managedV2, false); !errors.Is(err, ErrManagedBlockModified) {
		t.Fatalf("expected ErrManagedBlockModified without force, got %v", err)
	}

	// With force=true, overwrite is allowed and user content outside block stays intact.
	forced, err := MergeTOMLManagedBlock(manuallyEdited, managedV2, true)
	if err != nil {
		t.Fatalf("forced MergeTOMLManagedBlock failed: %v", err)
	}
	if !strings.Contains(string(forced), `model = "gpt-5.2"`) || !strings.Contains(string(forced), "[model_providers.custom_corp]") {
		t.Fatalf("forced update corrupted content:\n%s", forced)
	}
}

func TestMergeTOMLManagedBlockMalformedMarkers(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{"missing_end", ManagedBlockStart + "\nmodel = \"x\"\n"},
		{"missing_start", "model = \"x\"\n" + ManagedBlockEnd + "\n"},
		{"reversed", ManagedBlockEnd + "\nmodel = \"x\"\n" + ManagedBlockStart + "\n"},
		{"duplicate_start", ManagedBlockStart + "\n" + ManagedBlockStart + "\n" + ManagedBlockEnd + "\n"},
		{"duplicate_end", ManagedBlockStart + "\n" + ManagedBlockEnd + "\n" + ManagedBlockEnd + "\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := MergeTOMLManagedBlock([]byte(tc.src), `model = "gpt-5"`, true); !errors.Is(err, ErrManagedBlockMalformed) {
				t.Fatalf("expected ErrManagedBlockMalformed, got %v", err)
			}
		})
	}
}

func TestDryRunZeroWrites(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "settings.json")
	backupRoot := filepath.Join(dir, "backups")

	secretKey := "tla_test_marker_9f8e7d6c5b4a3210"
	bearerTok := "eyJhbGciOiJIUzI1NiJ9.test_bearer_marker"

	opts := ApplyOptions{
		TargetPath: target,
		BackupRoot: backupRoot,
		Format:     FormatJSON,
		ManagedJSON: map[string]any{
			"env": map[string]any{
				"ANTHROPIC_BASE_URL":   "https://gateway.example",
				"ANTHROPIC_AUTH_TOKEN": secretKey,
				"EXTRA_AUTH_HEADER":    "Bearer " + bearerTok,
			},
		},
		DryRun:         true,
		HasCredentials: true,
	}

	res, err := Apply(opts)
	if err != nil {
		t.Fatalf("DryRun Apply failed: %v", err)
	}
	if res.Applied {
		t.Fatalf("expected Applied=false on DryRun")
	}
	if !res.Plan.Changed {
		t.Fatalf("expected Plan.Changed=true")
	}

	// Strictly zero disk writes: neither target, its parent dir, nor backupRoot may exist.
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DryRun created target file unexpectedly: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(target)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DryRun created target parent directory unexpectedly: %v", err)
	}
	if _, err := os.Stat(backupRoot); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("DryRun created backup directory unexpectedly: %v", err)
	}

	if got := RedactSecrets(string(res.Plan.NewContent)); strings.Contains(got, secretKey) || strings.Contains(got, bearerTok) || !strings.Contains(got, "Bearer ****") {
		t.Fatalf("plaintext secret after redaction:\n%s", got)
	}

	// Verify placeholders and env_key names are not clobbered by redaction.
	tomlSample := "env_key = \"TOLLARCH_API_KEY\"\nANTHROPIC_AUTH_TOKEN = \"<TOLLARCH_API_KEY>\"\n"
	if got := RedactSecrets(tomlSample); got != tomlSample {
		t.Fatalf("RedactSecrets unexpectedly altered placeholders/env_key:\ngot:  %q\nwant: %q", got, tomlSample)
	}
}

func TestApplyPermissionsAtomicAndRestoreByteExact(t *testing.T) {
	dir := t.TempDir()
	backupRoot := filepath.Join(dir, "backups")

	// Case 1: Existing file with credentials.
	claudePath := filepath.Join(dir, "claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(claudePath), 0o700); err != nil {
		t.Fatal(err)
	}
	origBytes := []byte("{\n  \"theme\": \"solarized\",\n  \"env\": {\n    \"KEEP\": \"yes\"\n  }\n}\n")
	if err := os.WriteFile(claudePath, origBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	applyRes, err := Apply(ApplyOptions{
		TargetPath: claudePath,
		BackupRoot: backupRoot,
		Format:     FormatJSON,
		ManagedJSON: map[string]any{
			"env": map[string]any{
				"ANTHROPIC_AUTH_TOKEN": "tla_test_marker_apply_secret",
			},
		},
		HasCredentials: true,
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !applyRes.Applied || applyRes.BackupPath == "" {
		t.Fatalf("expected Applied=true and non-empty BackupPath, got %+v", applyRes)
	}

	// Verify permissions: 0600 on target and backup file, 0700 on backup directories.
	targetInfo, err := os.Stat(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if got := targetInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected target file mode 0600, got %04o", got)
	}
	backupInfo, err := os.Stat(applyRes.BackupPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := backupInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected backup file mode 0600, got %04o", got)
	}
	backupRootInfo, err := os.Stat(backupRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := backupRootInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("expected backupRoot mode 0700, got %04o", got)
	}

	// Case 2: Newly created file (did not exist before Apply).
	codexPath := filepath.Join(dir, "codex", "config.toml")
	codexRes, err := Apply(ApplyOptions{
		TargetPath:  codexPath,
		BackupRoot:  backupRoot,
		Format:      FormatTOMLManagedBlock,
		ManagedTOML: "model = \"gpt-5\"\n",
	})
	if err != nil {
		t.Fatalf("Apply new TOML file failed: %v", err)
	}
	if !codexRes.Applied {
		t.Fatalf("expected codex Apply to write file")
	}
	codexDirInfo, err := os.Stat(filepath.Dir(codexPath))
	if err != nil {
		t.Fatal(err)
	}
	if got := codexDirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("expected newly created target dir mode 0700, got %04o", got)
	}

	// Ensure no stray temp files left behind.
	entries, err := os.ReadDir(filepath.Dir(claudePath))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".tollarch-tmp-") {
			t.Fatalf("stray temp file left behind: %s", e.Name())
		}
	}

	// Restore single existing file: must be byte-exact to pre-sync content.
	restoredClaude, err := Restore(backupRoot, claudePath)
	if err != nil {
		t.Fatalf("Restore claudePath failed: %v", err)
	}
	if !restoredClaude.Restored || restoredClaude.Removed {
		t.Fatalf("unexpected RestoreResult: %+v", restoredClaude)
	}
	afterRestore, err := os.ReadFile(claudePath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterRestore, origBytes) {
		t.Fatalf("restored bytes differ from original:\ngot:  %q\nwant: %q", afterRestore, origBytes)
	}

	// Restore newly created file: must be removed cleanly.
	restoredCodex, err := Restore(backupRoot, codexPath)
	if err != nil {
		t.Fatalf("Restore codexPath failed: %v", err)
	}
	if !restoredCodex.Restored || !restoredCodex.Removed {
		t.Fatalf("expected Removed=true for newly created file, got %+v", restoredCodex)
	}
	if _, err := os.Stat(codexPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected codexPath to be removed after Restore, got err=%v", err)
	}
}

func TestApplyFailureLeavesOriginalIntact(t *testing.T) {
	dir := t.TempDir()
	backupRoot := filepath.Join(dir, "backups")

	badJSON := filepath.Join(dir, "broken.json")
	orig := []byte(`{"broken": `)
	if err := os.WriteFile(badJSON, orig, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ApplyOptions{
		TargetPath:  badJSON,
		BackupRoot:  backupRoot,
		Format:      FormatJSON,
		ManagedJSON: map[string]any{"a": 1},
	}); !errors.Is(err, ErrInvalidJSON) {
		t.Fatalf("expected ErrInvalidJSON, got %v", err)
	}
	got, err := os.ReadFile(badJSON)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, orig) {
		t.Fatalf("failed Apply altered original file")
	}

	// TOML manual drift failure must also leave original intact without creating backup.
	tomlPath := filepath.Join(dir, "config.toml")
	initial, err := MergeTOMLManagedBlock(nil, "model = \"gpt-5\"\n", false)
	if err != nil {
		t.Fatal(err)
	}
	drifted := bytes.Replace(initial, []byte("gpt-5"), []byte("manual-edit"), 1)
	if err := os.WriteFile(tomlPath, drifted, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Apply(ApplyOptions{
		TargetPath:  tomlPath,
		BackupRoot:  backupRoot,
		Format:      FormatTOMLManagedBlock,
		ManagedTOML: "model = \"gpt-5.2\"\n",
		Force:       false,
	}); !errors.Is(err, ErrManagedBlockModified) {
		t.Fatalf("expected ErrManagedBlockModified, got %v", err)
	}
	gotToml, err := os.ReadFile(tomlPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotToml, drifted) {
		t.Fatalf("refused TOML Apply altered original file")
	}
}

func TestPathTraversalProtection(t *testing.T) {
	dir := t.TempDir()
	backupRoot := filepath.Join(dir, "backups")
	snapDir := filepath.Join(backupRoot, "20261213T000000.000000000Z-000001")
	if err := os.MkdirAll(snapDir, 0o700); err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(dir, "target.json")
	traversalRelPaths := []string{
		"../../etc/passwd",
		"../escape.json",
		"/etc/passwd",
	}

	for _, badRel := range traversalRelPaths {
		manifest := BackupManifest{
			Version:    1,
			SnapshotID: "20261213T000000.000000000Z-000001",
			CreatedAt:  "2026-12-13T00:00:00Z",
			Entries: []BackupEntry{{
				TargetPath: target,
				BackupRel:  badRel,
				Existed:    true,
			}},
		}
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(snapDir, manifestFileName), raw, 0o600); err != nil {
			t.Fatal(err)
		}

		if _, err := Restore(backupRoot, target); !errors.Is(err, ErrPathTraversal) {
			t.Fatalf("expected ErrPathTraversal for backup_rel=%q, got %v", badRel, err)
		}
	}

	// Verify sanitizeBackupRelPath never yields ".." or path separators.
	sanitized, err := sanitizeBackupRelPath("/tmp/a/../b/../../etc/passwd")
	if err != nil {
		t.Fatalf("sanitizeBackupRelPath failed: %v", err)
	}
	if strings.Contains(sanitized, "..") || strings.Contains(sanitized, "/") || strings.Contains(sanitized, "\\") {
		t.Fatalf("unsafe sanitized backup path: %q", sanitized)
	}
}

func TestConcurrentPlanApplyAndRestoreRaceSafe(t *testing.T) {
	dir := t.TempDir()
	backupRoot := filepath.Join(dir, "backups")

	const workers = 8
	var wg sync.WaitGroup
	errCh := make(chan error, workers*3)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			target := filepath.Join(dir, "worker", "cfg-"+string(rune('a'+idx))+".json")
			opts := ApplyOptions{
				TargetPath: target,
				BackupRoot: backupRoot,
				Format:     FormatJSON,
				ManagedJSON: map[string]any{
					"env": map[string]any{
						"ANTHROPIC_AUTH_TOKEN": "tla_test_marker_concurrent_key",
						"WORKER":               idx,
					},
				},
				HasCredentials: true,
			}
			if _, err := Plan(opts); err != nil {
				errCh <- err
				return
			}
			if _, err := Apply(opts); err != nil {
				errCh <- err
				return
			}
			if _, err := Restore(backupRoot, target); err != nil {
				errCh <- err
				return
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent operation failed: %v", err)
	}
}
