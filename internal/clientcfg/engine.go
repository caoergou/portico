package clientcfg

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// MergeFormat selects how Apply/Plan merges managed content into a target file.
type MergeFormat string

const (
	// FormatJSON performs recursive key-level JSON object merging.
	FormatJSON MergeFormat = "json"
	// FormatTOMLManagedBlock performs in-place Tollarch managed block merging in TOML.
	FormatTOMLManagedBlock MergeFormat = "toml_managed_block"
	// FormatENVManagedBlock merges the same kind of block into a file of NAME="value" lines.
	FormatENVManagedBlock MergeFormat = "env_managed_block"
	// FormatYAMLManagedBlock merges the same kind of block into a YAML list.
	FormatYAMLManagedBlock MergeFormat = "yaml_managed_block"
	// FormatRaw replaces the target file content directly with RawContent.
	FormatRaw MergeFormat = "raw"

	dirModePrivate  os.FileMode = 0o700
	fileModeSecret  os.FileMode = 0o600
	fileModeDefault os.FileMode = 0o644

	manifestFileName = "manifest.json"
)

var (
	// ErrBackupNotFound is returned when no valid backup exists for the requested target.
	ErrBackupNotFound = errors.New("no valid backup found")
	// ErrBackupUnreadable is returned when a backup exists but cannot be used.
	ErrBackupUnreadable = errors.New("a Tollarch backup cannot be read")
	// ErrPathTraversal is returned when a backup path or manifest entry attempts directory traversal.
	ErrPathTraversal = errors.New("path traversal detected")
	// ErrInvalidOptions is returned when required ApplyOptions fields are missing or invalid.
	ErrInvalidOptions = errors.New("invalid apply options")
)

var (
	engineMu    sync.Mutex
	snapshotSeq atomic.Uint64
)

// ApplyOptions configures a Plan or Apply operation.
type ApplyOptions struct {
	TargetPath  string
	BackupRoot  string
	Format      MergeFormat
	ManagedJSON map[string]any
	// PruneJSON removes settings that an older version wrote, before the merge.
	PruneJSON func(map[string]any)
	// ManagedTOML is the content of the managed block, whatever the format.
	ManagedTOML    string
	RawContent     []byte
	Force          bool
	DryRun         bool
	HasCredentials bool
}

// ChangePlan describes the computed change without touching disk.
type ChangePlan struct {
	TargetPath string
	Existed    bool
	Changed    bool
	OldContent []byte
	NewContent []byte
	FileMode   os.FileMode
}

// ApplyResult reports the outcome of an Apply operation.
type ApplyResult struct {
	Plan       ChangePlan
	Applied    bool
	BackupPath string
	SnapshotID string
}

// RestoreResult reports the outcome of restoring a single target file.
type RestoreResult struct {
	TargetPath string
	Restored   bool
	Removed    bool
	SnapshotID string
}

// BackupManifest records metadata for one backup snapshot directory.
type BackupManifest struct {
	Version    int           `json:"version"`
	SnapshotID string        `json:"snapshot_id"`
	CreatedAt  string        `json:"created_at"`
	Entries    []BackupEntry `json:"entries"`
}

// BackupEntry describes one backed-up target file inside a snapshot.
type BackupEntry struct {
	TargetPath     string      `json:"target_path"`
	BackupRel      string      `json:"backup_rel,omitempty"`
	Existed        bool        `json:"existed"`
	FileMode       os.FileMode `json:"file_mode,omitempty"`
	HasCredentials bool        `json:"has_credentials,omitempty"`
	SHA256         string      `json:"sha256,omitempty"`
	// Written is the checksum of what the setup put in place. Older backups have none.
	Written string `json:"written,omitempty"`
	// FollowUp marks a file that an earlier setup had already changed.
	FollowUp bool `json:"follow_up,omitempty"`
	// Restored marks a backup whose file was restored since.
	Restored bool `json:"restored,omitempty"`
}

// Plan computes the merged target content strictly in memory with zero disk writes.
func Plan(opts ApplyOptions) (ChangePlan, error) {
	if strings.TrimSpace(opts.TargetPath) == "" {
		return ChangePlan{}, fmt.Errorf("%w: target path is required", ErrInvalidOptions)
	}
	targetAbs, err := filepath.Abs(filepath.Clean(opts.TargetPath))
	if err != nil {
		return ChangePlan{}, fmt.Errorf("resolve target path: %w", err)
	}

	var oldContent []byte
	var existingMode os.FileMode
	existed := false

	info, err := os.Stat(targetAbs)
	if err == nil {
		if info.IsDir() {
			return ChangePlan{}, fmt.Errorf("%w: target path is a directory", ErrInvalidOptions)
		}
		existed = true
		existingMode = info.Mode().Perm()
		oldContent, err = os.ReadFile(targetAbs)
		if err != nil {
			return ChangePlan{}, fmt.Errorf("read target file: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ChangePlan{}, fmt.Errorf("stat target file: %w", err)
	}

	var newContent []byte
	switch opts.Format {
	case FormatJSON:
		newContent, err = mergeJSON(oldContent, opts.ManagedJSON, opts.PruneJSON)
	case FormatTOMLManagedBlock:
		newContent, err = MergeTOMLManagedBlock(oldContent, opts.ManagedTOML, opts.Force)
	case FormatENVManagedBlock:
		newContent, err = mergeManagedBlock(oldContent, opts.ManagedTOML, opts.Force, false)
	case FormatYAMLManagedBlock:
		newContent, err = mergeYAMLManagedBlock(oldContent, opts.ManagedTOML, opts.Force)
	case FormatRaw:
		newContent = append([]byte(nil), opts.RawContent...)
	default:
		return ChangePlan{}, fmt.Errorf("%w: unsupported format %q", ErrInvalidOptions, opts.Format)
	}
	if err != nil {
		return ChangePlan{}, fmt.Errorf("%s: %w", targetAbs, err)
	}

	changed := !existed || !bytes.Equal(oldContent, newContent)
	mode := resolveFileMode(opts.HasCredentials, existed, existingMode, newContent)
	return ChangePlan{
		TargetPath: targetAbs,
		Existed:    existed,
		Changed:    changed,
		OldContent: oldContent,
		NewContent: newContent,
		FileMode:   mode,
	}, nil
}

// Apply plans and atomically applies a configuration update with optional backup.
// When opts.DryRun is true, Apply performs strictly zero disk writes.
func Apply(opts ApplyOptions) (ApplyResult, error) {
	if opts.DryRun {
		plan, err := Plan(opts)
		if err != nil {
			return ApplyResult{}, err
		}
		return ApplyResult{Plan: plan, Applied: false}, nil
	}

	engineMu.Lock()
	defer engineMu.Unlock()

	plan, err := Plan(opts)
	if err != nil {
		return ApplyResult{}, err
	}
	if !plan.Changed {
		return ApplyResult{Plan: plan, Applied: false}, nil
	}

	targetDir := filepath.Dir(plan.TargetPath)
	if err := os.MkdirAll(targetDir, dirModePrivate); err != nil {
		return ApplyResult{}, fmt.Errorf("create target directory: %w", err)
	}

	// Stage the new content in a same-directory temp file and fsync before touching backup or target.
	tmpPath, err := stageTempFile(targetDir, plan.NewContent, plan.FileMode)
	if err != nil {
		return ApplyResult{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(tmpPath)
		}
	}()

	var backupPath, snapshotID string
	if strings.TrimSpace(opts.BackupRoot) != "" {
		backupCreds := opts.HasCredentials || plan.FileMode == fileModeSecret || containsCredentials(plan.OldContent)
		snapshotID, backupPath, err = createBackupSnapshot(opts.BackupRoot, plan, backupCreds)
		if err != nil {
			return ApplyResult{}, err
		}
	}

	if err := os.Rename(tmpPath, plan.TargetPath); err != nil {
		return ApplyResult{}, fmt.Errorf("atomic replace target file: %w", err)
	}
	committed = true

	return ApplyResult{
		Plan:       plan,
		Applied:    true,
		BackupPath: backupPath,
		SnapshotID: snapshotID,
	}, nil
}

// backupRef is one entry of a snapshot.
type backupRef struct {
	dir      string
	manifest BackupManifest
	index    int
}

func (b backupRef) entry() BackupEntry { return b.manifest.Entries[b.index] }

func (b backupRef) followUp() bool {
	entry := b.entry()
	if entry.Written != "" || !entry.Existed {
		return entry.FollowUp
	}
	data, err := readBackup(b.dir, entry)
	return err == nil && writtenByTollarch(data)
}

// openBackups lists the backups of one file that were not restored yet, newest first.
func openBackups(backupRoot, targetAbs string) ([]backupRef, error) {
	snapshots, err := listSnapshotsDesc(backupRoot)
	if err != nil {
		return nil, err
	}
	var refs []backupRef
	for _, dir := range snapshots {
		manifest, err := readManifest(dir)
		if errors.Is(err, os.ErrNotExist) {
			continue // a setup that stopped before it changed the file
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrBackupUnreadable, dir, err)
		}
		for i, entry := range manifest.Entries {
			target, err := validateTargetPath(entry.TargetPath)
			if err == nil && target == targetAbs && !entry.Restored {
				refs = append(refs, backupRef{dir, manifest, i})
			}
		}
	}
	if len(refs) == 0 {
		return nil, fmt.Errorf("%w: %s", ErrBackupNotFound, targetAbs)
	}
	return refs, nil
}

// originalOf picks the file as it was before the first setup, not before the last
// one: a second setup backs up what the first one wrote.
func originalOf(refs []backupRef) backupRef {
	for _, ref := range refs {
		if !ref.followUp() {
			return ref
		}
	}
	return refs[len(refs)-1]
}

func markRestored(refs []backupRef) error {
	for _, ref := range refs {
		ref.manifest.Entries[ref.index].Restored = true
		if err := writeManifest(ref.dir, ref.manifest); err != nil {
			return err
		}
	}
	return nil
}

// Original returns a file as it was before the first setup.
func Original(backupRoot, targetPath string) (data []byte, existed bool, err error) {
	engineMu.Lock()
	defer engineMu.Unlock()
	refs, err := openBackups(backupRoot, filepath.Clean(targetPath))
	if err != nil {
		return nil, false, err
	}
	ref := originalOf(refs)
	if !ref.entry().Existed {
		return nil, false, nil
	}
	data, err = readBackup(ref.dir, ref.entry())
	return data, true, err
}

// checkEdited refuses a restore that would lose what someone changed after a
// setup. A backup of an older version does not record what its setup wrote, so
// the changes can be in the backup of the next setup, which UnrecordedError names.
func checkEdited(refs []backupRef, target string) error {
	raw, err := os.ReadFile(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read target file: %w", err)
	}
	sum := sha256.Sum256(raw)
	found := hex.EncodeToString(sum[:])
	for i, ref := range refs {
		entry := ref.entry()
		if i > 0 && entry.Written == "" {
			return UnrecordedError{filepath.Join(refs[i-1].dir, refs[i-1].entry().BackupRel)}
		}
		if entry.Written != "" && found != "" && found != entry.Written {
			return fmt.Errorf("%w: %s", ErrEditedSinceSetup, target)
		}
		if !ref.followUp() {
			break
		}
		found = entry.SHA256
	}
	return nil
}

// Forget closes the backups of a file whose original is now kept elsewhere.
func Forget(backupRoot, targetPath string) error {
	engineMu.Lock()
	defer engineMu.Unlock()
	refs, err := openBackups(backupRoot, filepath.Clean(targetPath))
	if errors.Is(err, ErrBackupNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return markRestored(refs)
}

// Restore returns targetPath to its state before the first setup. If the file
// did not exist then, Restore removes it.
func Restore(backupRoot, targetPath string) (RestoreResult, error) {
	if strings.TrimSpace(backupRoot) == "" || strings.TrimSpace(targetPath) == "" {
		return RestoreResult{}, fmt.Errorf("%w: backup root and target path are required", ErrInvalidOptions)
	}
	targetAbs, err := filepath.Abs(filepath.Clean(targetPath))
	if err != nil {
		return RestoreResult{}, fmt.Errorf("resolve target path: %w", err)
	}

	engineMu.Lock()
	defer engineMu.Unlock()

	refs, err := openBackups(backupRoot, targetAbs)
	if err != nil {
		return RestoreResult{}, err
	}
	ref := originalOf(refs)
	res, err := restoreEntry(ref.dir, ref.manifest.SnapshotID, ref.entry())
	if err != nil {
		return RestoreResult{}, err
	}
	return res, markRestored(refs)
}

func resolveFileMode(hasCredentials, existed bool, existingMode os.FileMode, content []byte) os.FileMode {
	if hasCredentials || containsCredentials(content) {
		return fileModeSecret
	}
	if existed && existingMode != 0 {
		return existingMode
	}
	return fileModeDefault
}

func containsCredentials(content []byte) bool {
	if len(content) == 0 {
		return false
	}
	s := string(content)
	if tlaKeyPattern.MatchString(s) || skKeyPattern.MatchString(s) || bearerPattern.MatchString(s) {
		return true
	}
	return RedactSecrets(s) != s
}

func stageTempFile(dir string, content []byte, mode os.FileMode) (string, error) {
	tmp, err := os.CreateTemp(dir, ".tollarch-tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return "", fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(content); err != nil {
		cleanup()
		return "", fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("close temp file: %w", err)
	}
	return tmpPath, nil
}

func atomicWriteFile(path string, content []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, dirModePrivate); err != nil {
		return fmt.Errorf("create directory: %w", err)
	}
	tmpPath, err := stageTempFile(dir, content, mode)
	if err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("atomic rename: %w", err)
	}
	return nil
}

func createBackupSnapshot(backupRoot string, plan ChangePlan, backupCreds bool) (string, string, error) {
	rootAbs, err := filepath.Abs(filepath.Clean(backupRoot))
	if err != nil {
		return "", "", fmt.Errorf("resolve backup root: %w", err)
	}
	earlier, err := openBackups(rootAbs, plan.TargetPath)
	if err != nil && !errors.Is(err, ErrBackupNotFound) {
		return "", "", err
	}
	if err := os.MkdirAll(rootAbs, dirModePrivate); err != nil {
		return "", "", fmt.Errorf("create backup root: %w", err)
	}

	seq := snapshotSeq.Add(1)
	now := time.Now().UTC()
	snapshotID := fmt.Sprintf("%s-%06d", now.Format("20060102T150405.000000000Z"), seq)
	snapDir := filepath.Join(rootAbs, snapshotID)
	if !isWithinDir(rootAbs, snapDir) {
		return "", "", ErrPathTraversal
	}
	if err := os.MkdirAll(snapDir, dirModePrivate); err != nil {
		return "", "", fmt.Errorf("create snapshot directory: %w", err)
	}

	oldHasCreds := containsCredentials(plan.OldContent)
	written := sha256.Sum256(plan.NewContent)
	entry := BackupEntry{
		TargetPath:     plan.TargetPath,
		Existed:        plan.Existed,
		FileMode:       plan.FileMode,
		HasCredentials: oldHasCreds,
		Written:        hex.EncodeToString(written[:]),
	}
	if len(earlier) > 0 {
		entry.FollowUp = earlier[0].entry().Written != "" || writtenByTollarch(plan.OldContent)
	}

	var backupPath string
	if plan.Existed {
		rel, err := sanitizeBackupRelPath(plan.TargetPath)
		if err != nil {
			return "", "", err
		}
		dest, err := safeJoin(snapDir, rel)
		if err != nil {
			return "", "", err
		}
		origMode := fileModeDefault
		if info, statErr := os.Stat(plan.TargetPath); statErr == nil {
			origMode = info.Mode().Perm()
		}
		entry.FileMode = origMode

		backupMode := fileModeSecret
		if !backupCreds && origMode != 0 {
			backupMode = origMode
		}
		if err := atomicWriteFile(dest, plan.OldContent, backupMode); err != nil {
			return "", "", fmt.Errorf("write backup file: %w", err)
		}
		sum := sha256.Sum256(plan.OldContent)
		entry.BackupRel = rel
		entry.SHA256 = hex.EncodeToString(sum[:])
		backupPath = dest
	}

	manifest := BackupManifest{
		Version:    1,
		SnapshotID: snapshotID,
		CreatedAt:  now.Format(time.RFC3339Nano),
		Entries:    []BackupEntry{entry},
	}
	if err := writeManifest(snapDir, manifest); err != nil {
		return "", "", err
	}
	return snapshotID, backupPath, nil
}

func writeManifest(snapDir string, manifest BackupManifest) error {
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal backup manifest: %w", err)
	}
	if err := atomicWriteFile(filepath.Join(snapDir, manifestFileName), append(raw, '\n'), fileModeSecret); err != nil {
		return fmt.Errorf("write backup manifest: %w", err)
	}
	return nil
}

func readBackup(snapDir string, entry BackupEntry) ([]byte, error) {
	data, err := readBackupFile(snapDir, entry)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrBackupUnreadable, snapDir, err)
	}
	return data, nil
}

func readBackupFile(snapDir string, entry BackupEntry) ([]byte, error) {
	backupFile, err := safeJoin(snapDir, entry.BackupRel)
	if err != nil {
		return nil, err
	}
	if err := validateRegularFileWithin(snapDir, backupFile); err != nil {
		return nil, err
	}
	if !isValidSHA256Hex(entry.SHA256) {
		return nil, fmt.Errorf("invalid or missing backup checksum for %s", entry.TargetPath)
	}
	data, err := os.ReadFile(backupFile)
	if err != nil {
		return nil, fmt.Errorf("read backup file: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != entry.SHA256 {
		return nil, fmt.Errorf("backup checksum mismatch for %s", entry.TargetPath)
	}
	return data, nil
}

func restoreEntry(snapDir, snapshotID string, entry BackupEntry) (RestoreResult, error) {
	targetAbs, err := validateTargetPath(entry.TargetPath)
	if err != nil {
		return RestoreResult{}, err
	}

	if !entry.Existed {
		if err := os.Remove(targetAbs); err != nil && !errors.Is(err, os.ErrNotExist) {
			return RestoreResult{}, fmt.Errorf("remove newly created file: %w", err)
		}
		return RestoreResult{
			TargetPath: targetAbs,
			Restored:   true,
			Removed:    true,
			SnapshotID: snapshotID,
		}, nil
	}

	data, err := readBackup(snapDir, entry)
	if err != nil {
		return RestoreResult{}, err
	}

	mode := entry.FileMode
	if entry.HasCredentials || containsCredentials(data) {
		mode = fileModeSecret
	} else if mode == 0 {
		mode = fileModeDefault
	}

	if err := atomicWriteFile(targetAbs, data, mode); err != nil {
		return RestoreResult{}, fmt.Errorf("restore target file: %w", err)
	}
	return RestoreResult{
		TargetPath: targetAbs,
		Restored:   true,
		Removed:    false,
		SnapshotID: snapshotID,
	}, nil
}

func listSnapshotsDesc(backupRoot string) ([]string, error) {
	rootAbs, err := filepath.Abs(filepath.Clean(backupRoot))
	if err != nil {
		return nil, fmt.Errorf("resolve backup root: %w", err)
	}
	entries, err := os.ReadDir(rootAbs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrBackupNotFound
		}
		return nil, fmt.Errorf("read backup root: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return nil, ErrBackupNotFound
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	dirs := make([]string, 0, len(names))
	for _, name := range names {
		full, err := safeJoin(rootAbs, name)
		if err != nil {
			continue
		}
		dirs = append(dirs, full)
	}
	return dirs, nil
}

func readManifest(snapDir string) (BackupManifest, error) {
	snapInfo, err := os.Lstat(snapDir)
	if err != nil {
		return BackupManifest{}, err
	}
	if snapInfo.Mode()&os.ModeSymlink != 0 || !snapInfo.IsDir() {
		return BackupManifest{}, fmt.Errorf("%w: snapshot directory %q is not a real directory", ErrPathTraversal, snapDir)
	}
	manifestPath := filepath.Join(snapDir, manifestFileName)
	if err := validateRegularFileWithin(snapDir, manifestPath); err != nil {
		return BackupManifest{}, err
	}
	data, err := os.ReadFile(manifestPath)
	if err != nil {
		return BackupManifest{}, err
	}
	var m BackupManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return BackupManifest{}, err
	}
	if m.Version != 1 || len(m.Entries) == 0 {
		return BackupManifest{}, errors.New("invalid backup manifest")
	}
	return m, nil
}

// sanitizeBackupRelPath converts an absolute target path into a safe, single-level
// relative filename free of directory separators or ".." components.
func sanitizeBackupRelPath(targetAbs string) (string, error) {
	cleaned := filepath.ToSlash(filepath.Clean(targetAbs))
	cleaned = strings.TrimPrefix(cleaned, "/")
	if cleaned == "" || cleaned == "." {
		return "", fmt.Errorf("%w: empty target path", ErrInvalidOptions)
	}
	var b strings.Builder
	for _, r := range cleaned {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteString("__")
		}
	}
	sanitized := strings.ReplaceAll(b.String(), "..", "__")
	sanitized = strings.TrimLeft(sanitized, ".")
	if sanitized == "" {
		sanitized = "file"
	}
	sum := sha256.Sum256([]byte(targetAbs))
	return fmt.Sprintf("%s-%s", sanitized, hex.EncodeToString(sum[:4])), nil
}

func safeJoin(baseDir, rel string) (string, error) {
	if strings.TrimSpace(rel) == "" {
		return "", fmt.Errorf("%w: empty relative path", ErrPathTraversal)
	}
	if filepath.IsAbs(rel) || strings.HasPrefix(rel, "/") || strings.HasPrefix(rel, "\\") {
		return "", fmt.Errorf("%w: absolute path %q not allowed", ErrPathTraversal, rel)
	}
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: parent traversal in %q", ErrPathTraversal, rel)
		}
	}
	joined := filepath.Join(baseDir, rel)
	if !isWithinDir(baseDir, joined) {
		return "", fmt.Errorf("%w: %q escapes %q", ErrPathTraversal, rel, baseDir)
	}
	return joined, nil
}

func isWithinDir(baseDir, target string) bool {
	baseAbs, err := filepath.Abs(filepath.Clean(baseDir))
	if err != nil {
		return false
	}
	targetAbs, err := filepath.Abs(filepath.Clean(target))
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(baseAbs, targetAbs)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

func validateTargetPath(targetPath string) (string, error) {
	if strings.TrimSpace(targetPath) == "" {
		return "", fmt.Errorf("%w: empty target path", ErrPathTraversal)
	}
	if !filepath.IsAbs(targetPath) {
		return "", fmt.Errorf("%w: target path %q must be absolute", ErrPathTraversal, targetPath)
	}
	for _, seg := range strings.Split(filepath.ToSlash(targetPath), "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: target path %q contains parent traversal", ErrPathTraversal, targetPath)
		}
	}
	return filepath.Clean(targetPath), nil
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func validateRegularFileWithin(baseDir, filePath string) error {
	linfo, err := os.Lstat(filePath)
	if err != nil {
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return fmt.Errorf("%w: %q is not a regular file", ErrPathTraversal, filePath)
	}
	baseReal, err := filepath.EvalSymlinks(baseDir)
	if err != nil {
		return fmt.Errorf("resolve base directory: %w", err)
	}
	fileReal, err := filepath.EvalSymlinks(filePath)
	if err != nil {
		return fmt.Errorf("resolve file path: %w", err)
	}
	if !isWithinDir(baseReal, fileReal) {
		return fmt.Errorf("%w: resolved path %q escapes %q", ErrPathTraversal, fileReal, baseReal)
	}
	return nil
}
