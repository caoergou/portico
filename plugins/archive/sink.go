package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Sink persists redacted ARC0 records.
type Sink interface {
	Write(ctx context.Context, record Record) error
}

var safeSegmentRE = regexp.MustCompile(`^[A-Za-z0-9._\-:]+$`)

// ValidateSegment rejects empty, traversal, separator, and control characters.
func ValidateSegment(seg string) error {
	if seg == "" || seg == "." || seg == ".." {
		return fmt.Errorf("%w: %q", ErrInvalidPath, seg)
	}
	if strings.ContainsAny(seg, `/\`) || strings.Contains(seg, "..") {
		return fmt.Errorf("%w: %q", ErrInvalidPath, seg)
	}
	for _, r := range seg {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%w: control char in %q", ErrInvalidPath, seg)
		}
	}
	if !safeSegmentRE.MatchString(seg) {
		return fmt.Errorf("%w: unsafe chars in %q", ErrInvalidPath, seg)
	}
	return nil
}

// RecordRelPath returns p=<principal>/k=<key>/dt=<YYYY-MM-DD>/<request_id>.json.
func RecordRelPath(r Record) (string, error) {
	if err := ValidateSegment(r.Principal); err != nil {
		return "", err
	}
	if err := ValidateSegment(r.KeyID); err != nil {
		return "", err
	}
	if err := ValidateSegment(r.RequestID); err != nil {
		return "", err
	}
	ts := r.Timestamp
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	dt := ts.UTC().Format("2006-01-02")
	return filepath.Join("p="+r.Principal, "k="+r.KeyID, "dt="+dt, r.RequestID+".json"), nil
}

// LocalDirSink writes ARC0 records atomically under a root directory (0700 dirs, 0600 files).
type LocalDirSink struct {
	Root string
}

// NewLocalDirSink constructs a LocalDirSink rooted at dir.
func NewLocalDirSink(dir string) *LocalDirSink {
	return &LocalDirSink{Root: filepath.Clean(dir)}
}

// Write redacts and atomically persists record under Root.
func (s *LocalDirSink) Write(ctx context.Context, record Record) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.Root == "" {
		return fmt.Errorf("%w: empty sink root", ErrInvalidPath)
	}
	if record.SchemaVersion == "" {
		record.SchemaVersion = SchemaVersion
	}
	if record.Timestamp.IsZero() {
		record.Timestamp = time.Now().UTC()
	} else {
		record.Timestamp = record.Timestamp.UTC()
	}

	rel, err := RecordRelPath(record)
	if err != nil {
		return err
	}
	absRoot, err := filepath.Abs(s.Root)
	if err != nil {
		return err
	}
	target := filepath.Join(absRoot, rel)
	if !strings.HasPrefix(target, absRoot+string(filepath.Separator)) {
		return fmt.Errorf("%w: path escapes root", ErrInvalidPath)
	}

	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	clean := RedactRecord(record)
	data, err := json.MarshalIndent(clean, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".arc0-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// CheckSeparateDir ensures archiveDir does not overlap or sit inside protectedDir (e.g., data or keys volumes).
func CheckSeparateDir(archiveDir, protectedDir string) error {
	a, err := canonicalDir(archiveDir)
	if err != nil {
		return err
	}
	b, err := canonicalDir(protectedDir)
	if err != nil {
		return err
	}
	sep := string(filepath.Separator)
	if a == b || strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep) {
		return ErrOverlapProtected
	}
	return nil
}

func canonicalDir(p string) (string, error) {
	if strings.TrimSpace(p) == "" {
		return "", ErrInvalidPath
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	cur := abs
	var tail []string
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return filepath.Clean(resolved), nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(abs), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}
