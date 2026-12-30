package clientcfg

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRestore_RejectsSymlinkBackupAndManifest(t *testing.T) {
	tmp := t.TempDir()
	backupRoot := filepath.Join(tmp, "backups")
	target := filepath.Join(tmp, "settings.json")
	secretOutside := filepath.Join(tmp, "outside-secret.txt")
	if err := os.WriteFile(secretOutside, []byte("SENSITIVE_OUTSIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, []byte(`{"k":"old"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Apply(ApplyOptions{
		TargetPath:  target,
		BackupRoot:  backupRoot,
		Format:      FormatJSON,
		ManagedJSON: map[string]any{"k": "new"},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Replace backup payload with a symlink pointing outside snapDir.
	if err := os.Remove(res.BackupPath); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secretOutside, res.BackupPath); err != nil {
		t.Fatal(err)
	}
	// Even if attacker updates manifest SHA256 to match outside file, symlink must be rejected.
	snapDir := filepath.Dir(res.BackupPath)
	manifestPath := filepath.Join(snapDir, manifestFileName)
	rawM, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var m BackupManifest
	if err := json.Unmarshal(rawM, &m); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte("SENSITIVE_OUTSIDE"))
	m.Entries[0].SHA256 = hex.EncodeToString(sum[:])
	updatedM, _ := json.Marshal(m)
	if err := os.WriteFile(manifestPath, updatedM, 0o600); err != nil {
		t.Fatal(err)
	}

	_, err = Restore(backupRoot, target)
	if err == nil || !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal on symlinked backup payload, got %v", err)
	}

	// Also verify symlinked manifest.json is rejected.
	outsideManifest := filepath.Join(tmp, "fake-manifest.json")
	if err := os.WriteFile(outsideManifest, updatedM, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(manifestPath)
	if err := os.Symlink(outsideManifest, manifestPath); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifest(snapDir); err == nil || !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal on symlinked manifest, got %v", err)
	}
}

func TestRestore_RejectsTamperedManifestChecksumAndRelativeTarget(t *testing.T) {
	tmp := t.TempDir()
	backupRoot := filepath.Join(tmp, "backups")
	target := filepath.Join(tmp, "app.json")
	if err := os.WriteFile(target, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := Apply(ApplyOptions{
		TargetPath:  target,
		BackupRoot:  backupRoot,
		Format:      FormatJSON,
		ManagedJSON: map[string]any{"a": 2},
	})
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}

	snapDir := filepath.Dir(res.BackupPath)
	manifestPath := filepath.Join(snapDir, manifestFileName)
	rawM, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var m BackupManifest
	if err := json.Unmarshal(rawM, &m); err != nil {
		t.Fatal(err)
	}

	// (a) Empty SHA256 with Existed=true must fail.
	m.Entries[0].SHA256 = ""
	b, _ := json.Marshal(m)
	if err := os.WriteFile(manifestPath, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(backupRoot, target); err == nil {
		t.Fatalf("expected error when manifest SHA256 is empty")
	}

	// (b) Relative/traversal TargetPath with Existed=false must fail.
	m.Entries[0].Existed = false
	m.Entries[0].TargetPath = "../../victim.txt"
	if _, err := restoreEntry(snapDir, m.SnapshotID, m.Entries[0]); !errors.Is(err, ErrPathTraversal) {
		t.Fatalf("expected ErrPathTraversal on relative traversal TargetPath, got %v", err)
	}
}

func TestMergeTOMLManagedBlock_RootKeysInsertedBeforeFirstTable(t *testing.T) {
	existing := []byte("# user comment\n[existing_table]\nfoo = \"bar\"\n")
	managed := "model = \"gpt-4o\"\nmodel_provider = \"tollarch\"\n"

	out, err := MergeTOMLManagedBlock(existing, managed, false)
	if err != nil {
		t.Fatalf("MergeTOMLManagedBlock: %v", err)
	}
	got := string(out)
	idxBlock := strings.Index(got, ManagedBlockStart)
	idxTable := strings.Index(got, "[existing_table]")
	if idxBlock < 0 || idxTable < 0 || idxBlock > idxTable {
		t.Fatalf("expected managed block with root keys before [existing_table], got:\n%s", got)
	}

	// Reject managedContent containing markers.
	if _, err := MergeTOMLManagedBlock(existing, ManagedBlockEnd+"\nfoo = 1", false); !errors.Is(err, ErrManagedBlockMalformed) {
		t.Fatalf("expected ErrManagedBlockMalformed for embedded marker, got %v", err)
	}
}

func TestRedactSecrets_TOMLSingleQuotedAndPrefixedKeys(t *testing.T) {
	in := "tollarch_api_key = \"supersecret123\"\nmy_auth_token = 'singlequotedsecret'\nmax_tokens = \"4096\"\n"
	out := RedactSecrets(in)
	if strings.Contains(out, "supersecret123") || strings.Contains(out, "singlequotedsecret") {
		t.Fatalf("TOML secrets leaked: %s", out)
	}
	if !strings.Contains(out, `max_tokens = "4096"`) {
		t.Fatalf("benign max_tokens was unexpectedly redacted: %s", out)
	}
}
