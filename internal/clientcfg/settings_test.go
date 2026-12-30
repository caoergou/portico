package clientcfg

import (
	"flag"
	"os"
	"path/filepath"
	"testing"
)

var writeGolden = flag.Bool("write-golden", false, "write testdata/settings again")

// The Client setup page shows the same text; its test reads these files too.
func TestSettingsText(t *testing.T) {
	const base, model = "https://ai.example.com", "tollarch/coding"
	for name, got := range map[string]string{
		"codex.toml":         CodexTOML(base, model, false),
		"codex.windows.toml": CodexTOML(base, model, true),
		"dsh.yml":            dshPatch(base+"/v1", model, []string{model, "gpt-5"}),
	} {
		path := filepath.Join("testdata", "settings", name)
		if *writeGolden {
			if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if want, err := os.ReadFile(path); err != nil || got != string(want) {
			t.Errorf("%s: %v\n%s", name, err, got)
		}
	}
}
