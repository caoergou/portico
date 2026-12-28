package skills

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSkillArchive(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "source")
	write := func(name string, data []byte, mode fs.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	manifest := []byte("---\nname: sample\ndescription: Test skill\n---\nInstructions\n")
	write("SKILL.md", manifest, 0o600)
	write(".git/config", []byte("ignored"), 0o600)
	write("node_modules/lib.js", []byte("ignored"), 0o600)
	write("../outside.txt", []byte("outside"), 0o600)
	limit := bytes.Repeat([]byte("x"), 1<<20)
	write("limit.bin", limit, 0o600)
	write("large.bin", append(limit, 'x'), 0o600)
	script := []byte("#!/bin/sh\nexit 0\n")
	path := write("bin/run", script, 0o700)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	runMode := int64(0o644)
	if info.Mode()&0o100 != 0 { // Some filesystems don't support executable bits.
		runMode = 0o755
	}

	s, err := Load("plugin-id", dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.ID != "plugin-id" || s.Name != "sample" || s.Description != "Test skill" {
		t.Fatalf("unexpected skill metadata: %+v", s)
	}
	if !slices.Equal(s.Files, []string{"SKILL.md", "bin/run", "large.bin", "limit.bin"}) {
		t.Fatalf("unexpected file list: %q", s.Files)
	}
	write("late.txt", []byte("created after Load"), 0o600)
	for _, name := range []string{"late.txt", ".git/config", "../outside.txt", "bin/../SKILL.md"} {
		if b, err := s.ReadFile(name); !errors.Is(err, fs.ErrNotExist) || len(b) != 0 {
			t.Errorf("unlisted %q returned %d bytes, err = %v", name, len(b), err)
		}
	}
	if b, err := s.ReadFile("large.bin"); err == nil || len(b) != 0 {
		t.Errorf("oversized file returned %d bytes, err = %v", len(b), err)
	}
	if b, err := s.ReadFile("limit.bin"); err != nil || !bytes.Equal(b, limit) {
		t.Errorf("file at limit returned %d bytes, err = %v", len(b), err)
	}

	packed, err := Archive([]*Skill{s})
	if err != nil {
		t.Fatal(err)
	}
	gz, err := gzip.NewReader(bytes.NewReader(packed))
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	want := map[string]struct {
		data []byte
		mode int64
	}{
		"sample/SKILL.md":  {manifest, 0o644},
		"sample/bin/run":   {script, runMode},
		"sample/limit.bin": {limit, 0o644},
	}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		file, ok := want[h.Name]
		if !ok {
			t.Fatalf("unexpected or duplicate entry %q", h.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil || !bytes.Equal(data, file.data) || h.Mode != file.mode || h.Typeflag != tar.TypeReg {
			t.Errorf("%q: type %q, mode %o, size %d, err = %v", h.Name, h.Typeflag, h.Mode, len(data), err)
		}
		delete(want, h.Name)
	}
	for name := range want {
		t.Errorf("missing entry %q", name)
	}
}
