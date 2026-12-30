package main

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPreviousSetupStopsBeforeKeyExchange(t *testing.T) {
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	dir := filepath.Join(home, ".codex")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(dir, ".portico-connect.json")
	if err := os.WriteFile(f, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, client := range []string{"codex", "all"} {
		err := executeSetupOrRestore("", client, "apply", true, false, home, nil, "", "", nil, strings.NewReader(""), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "portico reset codex") {
			t.Fatalf("expected recovery instructions, got %v", err)
		}
	}
	if b, err := os.ReadFile(f); err != nil || string(b) != "old" {
		t.Fatal("old settings changed")
	}
}
