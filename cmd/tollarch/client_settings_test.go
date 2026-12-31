package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

type clientSettings struct {
	Base    string          `json:"base"`
	Key     string          `json:"key"`
	Model   string          `json:"model"`
	Models  json.RawMessage `json:"models"`
	Clients map[string]struct {
		Try   string         `json:"try"`
		Files map[string]any `json:"files"`
	} `json:"clients"`
}

func recordedSettings(t *testing.T) clientSettings {
	t.Helper()
	raw, err := os.ReadFile("../../internal/clientcfg/testdata/client-settings.json")
	var want clientSettings
	if err == nil {
		err = json.Unmarshal(raw, &want)
	}
	if err != nil {
		t.Fatal(err)
	}
	return want
}

// setupHome is a signed-in temporary home and a gateway that grants the recorded models.
func setupHome(t *testing.T, want clientSettings) (home, base string, command func(args ...string) (string, error)) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Header.Get("Authorization") != "Bearer "+want.Key:
			w.WriteHeader(http.StatusUnauthorized)
		case r.URL.Path == "/portal/api/models":
			_, _ = w.Write([]byte(`{"models":` + strings.ReplaceAll(string(want.Models), `"client_protocols"`, `"availability":"ready","client_protocols"`) + `}`))
		case r.URL.Path == "/portal/api/me":
			_, _ = w.Write([]byte(`{"principal":{"user":"bob"}}`))
		case r.URL.Path == "/portal/api/slots":
			_, _ = w.Write([]byte(`{"slots":[{"name":"tollarch/coding"}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	home, _ = loginHome(t)
	t.Setenv("DSH_HOME", "")
	if err := saveCredentials(home, &storedCredentials{GatewayURL: srv.URL, Key: want.Key, AllowHTTP: true}); err != nil {
		t.Fatal(err)
	}
	return home, srv.URL, func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(args, strings.NewReader(""), &out, &out)
		if strings.Contains(out.String(), want.Key) {
			t.Fatalf("tollarch %v printed the key:\n%s", args, out.String())
		}
		return out.String(), err
	}
}

// parseSettings reads the small part of each format that tollarch writes.
func parseSettings(t *testing.T, path string, raw []byte) any {
	t.Helper()
	var out any
	var err error
	switch filepath.Ext(path) {
	case ".json":
		err = json.Unmarshal(raw, &out)
	case ".yml":
		if err = yaml.Unmarshal(raw, &out); err == nil {
			raw, err = json.Marshal(out)
			_ = json.Unmarshal(raw, &out)
		}
	default:
		doc := map[string]any{}
		section := doc
		for line := range strings.Lines(string(raw)) {
			line = strings.TrimPrefix(strings.TrimSpace(line), "export ")
			if name, ok := strings.CutPrefix(line, "["); ok {
				section = doc
				for part := range strings.SplitSeq(strings.TrimSuffix(name, "]"), ".") {
					if section[part] == nil {
						section[part] = map[string]any{}
					}
					section = section[part].(map[string]any)
				}
			} else if name, value, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(line, "#") {
				name, value = strings.TrimSpace(name), strings.TrimSpace(value)
				if _, twice := section[name]; twice {
					t.Fatalf("%s sets %s twice:\n%s", path, name, raw)
				}
				var parsed any = value
				if json.NewDecoder(strings.NewReader(value)).Decode(&parsed) != nil { // stops before a comment
					parsed = value
				}
				section[name] = parsed
			}
		}
		out = doc
	}
	if err != nil {
		t.Fatalf("%s: %v\n%s", path, err, raw)
	}
	return out
}

func checkSettings(t *testing.T, home, base string, want clientSettings, client string, equal func(got, want any) bool) {
	t.Helper()
	for path, settings := range want.Clients[client].Files {
		raw, err := os.ReadFile(strings.Replace(path, "~", home, 1))
		if err != nil {
			t.Errorf("%s: %v", client, err)
			continue
		}
		got := parseSettings(t, path, bytes.ReplaceAll(raw, []byte(base), []byte(want.Base)))
		if !equal(got, settings) {
			shown, _ := json.MarshalIndent(got, "", "  ")
			t.Errorf("%s does not get the settings it was tried with. %s has:\n%s", client, path, shown)
		}
	}
}

// Each client gets exactly the settings that its real program was tried with.
func TestSetupWritesTheSettingsEachClientWasTriedWith(t *testing.T) {
	want := recordedSettings(t)
	if len(want.Clients) != len(clientPrograms) {
		t.Errorf("%d clients are recorded, tollarch sets up %d", len(want.Clients), len(clientPrograms))
	}
	for _, c := range clientPrograms {
		t.Run(c.client, func(t *testing.T) {
			home, base, command := setupHome(t, want)
			before := homeFiles(t, home)
			preview, err := command("setup", c.client, "--dry-run")
			if err != nil {
				t.Fatalf("%v\n%s", err, preview)
			}
			if after := homeFiles(t, home); !maps.Equal(before, after) {
				t.Errorf("--dry-run changed a file")
			}
			for _, part := range []string{want.Model, "Model: " + want.Model + "\n", base} {
				if !strings.Contains(preview, part) || strings.Contains(preview, "granted") {
					t.Errorf("--dry-run does not show %q:\n%s", part, preview)
				}
			}
			for path := range want.Clients[c.client].Files {
				if !strings.Contains(preview, strings.Replace(path, "~", home, 1)) {
					t.Errorf("--dry-run does not name %s:\n%s", path, preview)
				}
			}
			out, err := command("setup", c.client)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			checkSettings(t, home, base, want, c.client, reflect.DeepEqual)
			if !strings.Contains(out, "Verify: "+want.Clients[c.client].Try+"\n") {
				t.Errorf("setup does not name the command that tries %s:\n%s", c.name, out)
			}
			if out, err := command("reset", c.client); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for path := range homeFiles(t, home) {
				if _, ok := before[path]; !ok && !strings.HasPrefix(path, ".config/tollarch/") {
					t.Errorf("reset left %s", path)
				}
			}
		})
	}
}

// homeFiles reads every file below home, by relative path.
func homeFiles(t *testing.T, home string) map[string]string {
	t.Helper()
	files := map[string]string{}
	err := filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		rel, _ := filepath.Rel(home, path)
		files[filepath.ToSlash(rel)] = string(raw)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// includes reports whether got has all of want next to the settings of the member.
func includes(got, want any) bool {
	switch want := want.(type) {
	case map[string]any:
		got, _ := got.(map[string]any)
		for name, value := range want {
			if !includes(got[name], value) {
				return false
			}
		}
		return got != nil
	case []any:
		got, _ := got.([]any)
		return len(got) >= len(want) && reflect.DeepEqual(got[len(got)-len(want):], want)
	}
	return reflect.DeepEqual(got, want)
}

// oldSettings are the files that older versions left, and what was there before them.
type oldSettings struct {
	Mine  map[string]string            `json:"mine"`
	Homes map[string]map[string]string `json:"homes"`
}

func readOldSettings(t *testing.T) (old oldSettings) {
	t.Helper()
	raw, err := os.ReadFile("testdata/old-settings.json")
	if err == nil {
		err = json.Unmarshal(raw, &old)
	}
	if err != nil {
		t.Fatal(err)
	}
	return old
}

func writeOldHome(t *testing.T, home, base string, files map[string]string) {
	t.Helper()
	for path, text := range files {
		path = filepath.Join(home, path)
		text = strings.ReplaceAll(text, "@HOME@", filepath.ToSlash(home))
		if filepath.Base(path) == "credentials.json" { // the other files have checksums
			text = strings.ReplaceAll(text, "http://127.0.0.1:18999", base)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// Whoever has the settings of an older version gets working ones from the same
// command, and reset still returns the files from before the first setup.
func TestSetupRepairsTheSettingsOfOlderVersions(t *testing.T) {
	want, old := recordedSettings(t), readOldSettings(t)
	nameByHand := func(files map[string]string) {
		config := files[".codex/config.toml"]
		files[".codex/config.toml"] = strings.Replace(config, "base_url = ", "name = \"Mine\"\nbase_url = ", 1)
	}
	type repair struct {
		name, home string
		all        bool
		change     func(map[string]string)
	}
	repairs := []repair{{"each client, name added by hand", "each client", false, nameByHand}}
	for home := range old.Homes {
		repairs = append(repairs, repair{home, home, false, nil}, repair{home + ", repaired with all", home, true, nil})
	}
	for _, c := range repairs {
		t.Run(c.name, func(t *testing.T) {
			home, base, command := setupHome(t, want)
			files := maps.Clone(old.Homes[c.home])
			mine := map[string]string{}
			for path := range files {
				if text, ok := old.Mine[path]; ok {
					mine[path] = text
				}
			}
			if c.change != nil {
				c.change(files)
			}
			writeOldHome(t, home, base, files)
			var clients []string
			for _, p := range clientPrograms {
				if _, ok := files[map[string]string{
					"claude": ".claude/settings.json", "codex": ".codex/config.toml", "opencode": ".config/opencode/opencode.json",
					"pi": ".pi/agent/models.json", "gemini-cli": ".gemini/settings.json", "dsh": ".dsh/.env",
				}[p.client]]; ok {
					clients = append(clients, p.client)
				}
			}
			for range 2 {
				targets := clients
				if c.all {
					targets = []string{"all"}
				}
				for _, client := range targets {
					if out, err := command("setup", client, "--model", want.Model); err != nil {
						t.Fatalf("setup %s: %v\n%s", client, err, out)
					}
				}
				for _, client := range clients {
					checkSettings(t, home, base, want, client, includes)
				}
			}
			now := homeFiles(t, home)
			for _, path := range []string{".dsh/profiles/tollarch.json", ".gemini/settings.json", ".codex/config.toml"} {
				if strings.Contains(now[path], want.Key) || strings.Contains(now[path], "env_key") {
					t.Errorf("%s keeps settings of the older version:\n%s", path, now[path])
				}
			}
			// The older version did not record what it wrote, so there can be later changes.
			if out, err := command("reset", "--all"); err == nil || !strings.Contains(err.Error(), "--force") {
				t.Errorf("reset loses changes without a question: %v\n%s", err, out)
			}
			if out, err := command("reset", "--all", "--force"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			after := homeFiles(t, home)
			for path, text := range mine {
				if after[path] != text {
					t.Errorf("reset did not return %s:\n%s", path, after[path])
				}
			}
			for path := range after {
				if _, ok := mine[path]; !ok && !strings.HasPrefix(path, ".config/tollarch/backups/") && !strings.Contains(path, ".tollarch-backup-") {
					t.Errorf("reset left %s", path)
				}
			}
		})
	}
}

// A reset must not throw away what a member changed after the setup.
func TestResetAsksBeforeItLosesLaterChanges(t *testing.T) {
	want := recordedSettings(t)
	for _, c := range clientPrograms {
		t.Run(c.client, func(t *testing.T) {
			home, _, command := setupHome(t, want)
			setup := func() {
				if out, err := command("setup", c.client, "--model", want.Model); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			setup()
			var changed string
			for path := range want.Clients[c.client].Files {
				if filepath.Ext(path) != ".env" {
					changed = strings.Replace(path, "~", home, 1)
				}
			}
			raw, err := os.ReadFile(changed)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(changed, append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, step := range []string{"after one setup", "after a second setup"} {
				out, err := command("reset", c.client)
				if err == nil || !strings.Contains(err.Error(), "--force") {
					t.Errorf("reset %s: %v\n%s", step, err, out)
				}
				if _, err := os.Stat(changed); err != nil {
					t.Fatal(err)
				}
				setup()
			}
			if out, err := command("reset", c.client, "--force"); err != nil {
				t.Errorf("reset --force: %v\n%s", err, out)
			}
			if _, err := os.Stat(changed); err == nil {
				t.Errorf("%s is still there", changed)
			}
		})
	}
}

// dsh reads one YAML list. Setup refuses a file that would not be one afterwards.
func TestSetupKeepsAPatchFileThatItCannotExtend(t *testing.T) {
	want := recordedSettings(t)
	for before, ok := range map[string]bool{
		"":                                       true,
		"# nothing yet\n":                        true,
		"---\n- id: mine":                        true,
		"[]\n":                                   false,
		"[{id: mine}]\n":                         false,
		"  - id: mine\n":                         false,
		"- id: mine\n---\n- id: other\n":         false,
		"- id: mine\n...\n":                      false,
		"id: mine\n":                             false,
		"- id: mine\n  config: {open: [\n":       false,
		"- insert:\n    - id: mine\n---\nnull\n": false,
	} {
		t.Run(before, func(t *testing.T) {
			home, _, command := setupHome(t, want)
			path := filepath.Join(home, ".dsh", "cordis.patch.yml")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			files := homeFiles(t, home)
			out, err := command("setup", "dsh")
			if !ok {
				if err == nil || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "by hand") {
					t.Errorf("setup does not refuse the file: %v\n%s", err, out)
				}
				if after := homeFiles(t, home); !maps.Equal(files, after) {
					t.Errorf("setup changed a file:\n%s", after[".dsh/cordis.patch.yml"])
				}
				return
			}
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			raw, _ := os.ReadFile(path)
			var list []any
			reader := yaml.NewDecoder(bytes.NewReader(raw))
			if err := reader.Decode(&list); err != nil || reader.Decode(&list) != io.EOF {
				t.Errorf("dsh cannot read this: %v\n%s", err, raw)
			}
		})
	}
}

// What a member changed between the setup of an older version and the repair is
// in the backup of the repair. Reset names it instead of dropping it.
func TestResetNamesTheChangesFromBeforeTheRepair(t *testing.T) {
	want, old := recordedSettings(t), readOldSettings(t)
	const added = "\n\n"
	for client, path := range map[string]string{
		"claude": ".claude/settings.json", "codex": ".codex/config.toml", "opencode": ".config/opencode/opencode.json",
		"pi": ".pi/agent/models.json", "gemini-cli": ".gemini/settings.json",
	} {
		t.Run(client, func(t *testing.T) {
			home, base, command := setupHome(t, want)
			files := maps.Clone(old.Homes["setup all"])
			files[path] += added
			writeOldHome(t, home, base, files)
			for range 2 {
				if out, err := command("setup", client); err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			repaired := homeFiles(t, home)
			out, err := command("reset", client)
			if err == nil || !strings.Contains(err.Error(), "--force") {
				t.Fatalf("reset loses a change without a question: %v\n%s", err, out)
			}
			if after := homeFiles(t, home); !maps.Equal(repaired, after) {
				t.Errorf("reset changed files before the answer")
			}
			if client != "claude" && client != "codex" { // their settings files still have the changes
				_, copied, _ := strings.Cut(err.Error(), "Save them from ")
				copied, _, _ = strings.Cut(copied, ", or")
				if raw, readErr := os.ReadFile(copied); readErr != nil || !strings.HasSuffix(string(raw), added) {
					t.Errorf("reset does not name the backup with the change: %v", err)
				}
			}
			if out, err := command("reset", client, "--force"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if after := homeFiles(t, home); after[path] != old.Mine[path] {
				t.Errorf("reset did not return %s:\n%s", path, after[path])
			}
		})
	}
}

// A backup that cannot be read is not the same as no backup.
func TestNothingChangesWhenABackupCannotBeRead(t *testing.T) {
	want, old := recordedSettings(t), readOldSettings(t)
	for _, c := range clientPrograms {
		for _, broken := range []string{"manifest.json", "copy"} {
			if c.client == "dsh" && broken == "copy" {
				continue // the older version backed up nothing for dsh
			}
			t.Run(c.client+", "+broken, func(t *testing.T) {
				home, base, command := setupHome(t, want)
				writeOldHome(t, home, base, old.Homes["setup all"])
				var folder string
				for path, text := range homeFiles(t, home) {
					if strings.HasSuffix(path, "/manifest.json") && strings.Contains(text, map[string]string{
						"claude": ".claude/", "codex": ".codex/", "opencode": "/opencode/", "pi": ".pi/", "gemini-cli": ".gemini/", "dsh": ".dsh/",
					}[c.client]) {
						folder = filepath.Join(home, filepath.Dir(path))
					}
				}
				entries, err := os.ReadDir(folder)
				if err != nil {
					t.Fatal(err)
				}
				for _, entry := range entries {
					if (entry.Name() == "manifest.json") == (broken == "manifest.json") {
						if err := os.WriteFile(filepath.Join(folder, entry.Name()), []byte("{"), 0o600); err != nil {
							t.Fatal(err)
						}
					}
				}
				before := homeFiles(t, home)
				commands := [][]string{{"reset", c.client}, {"reset", c.client, "--force"}}
				if broken == "manifest.json" || c.client == "claude" || c.client == "codex" {
					// The other clients leave the older backup where it is.
					commands = append(commands, []string{"setup", c.client}, []string{"setup", c.client, "--force"})
				}
				for _, args := range commands {
					out, err := command(args...)
					if err == nil || !strings.Contains(err.Error(), folder) {
						t.Errorf("tollarch %v does not name the backup: %v\n%s", args, err, out)
					}
					if after := homeFiles(t, home); !maps.Equal(before, after) {
						t.Fatalf("tollarch %v changed files", args)
					}
				}
				if out, err := command("reset", "--all"); err == nil || strings.Contains(out, "Removed stored") {
					t.Errorf("reset --all reports success: %v\n%s", err, out)
				}
			})
		}
	}
}

// Setup turns web search off in Codex, but a choice of the member stays.
func TestSetupKeepsTheWebSearchOfTheMember(t *testing.T) {
	want := recordedSettings(t)
	const off = `web_search = "disabled"`
	for _, tc := range []struct {
		name, before string
		kept         string // the line that decides, or empty when setup writes its own
	}{
		{"no settings", "", ""},
		{"other settings", "approval_policy = \"on-request\"\n\n[tools.web_search]\ncontext_size = \"low\"\n", ""},
		{"a profile of its own", "[profiles.search]\nweb_search = \"live\"\n", ""},
		{"an older switch that is off", "[features]\nweb_search_request = false\n", ""},
		{"in a comment", "# web_search = \"live\"\n", ""},
		{"live", "web_search = \"live\" # I need it\n\n[mcp_servers.docs]\nurl = \"https://docs.example.com\"\n", "web_search = \"live\" # I need it\n"},
		{"off already", "web_search = 'disabled'\n", "web_search = 'disabled'\n"},
		{"an older switch", "[features]\nweb_search_request = true\n", "web_search_request = true\n"},
		{"an older switch, dotted", "features.web_search_cached = true\n", "features.web_search_cached = true\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, _, command := setupHome(t, want)
			path := filepath.Join(home, ".codex", "config.toml")
			if tc.before != "" {
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			preview, err := command("setup", "codex", "--dry-run")
			if err != nil || strings.Contains(preview, off) != (tc.kept == "" || strings.Contains(tc.kept, "disabled")) {
				t.Errorf("the preview is wrong about web search: %v\n%s", err, preview)
			}
			for range 2 {
				out, err := command("setup", "codex")
				if err != nil {
					t.Fatalf("%v\n%s", err, out)
				}
				for _, text := range []string{preview, out} {
					if strings.Contains(text, "Web search is off") != (tc.kept == "" || strings.Contains(tc.kept, "disabled")) {
						t.Errorf("the note is wrong about web search:\n%s", text)
					}
				}
				raw, _ := os.ReadFile(path)
				text := string(raw)
				if tc.kept == "" {
					if parseSettings(t, path, raw).(map[string]any)["web_search"] != "disabled" {
						t.Errorf("web search is not off:\n%s", text)
					}
				} else if !strings.Contains(text, tc.kept) || strings.Contains(text, off) {
					t.Errorf("setup changed the choice of the member:\n%s", text)
				}
			}
			if out, err := command("reset", "codex"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if after, _ := os.ReadFile(path); string(after) != tc.before {
				t.Errorf("reset returned:\n%s", after)
			}
		})
	}
}

// An empty provider table at the end of config.toml gets its own settings, not those of the table after it.
func TestSetupFillsAnEmptyProviderTable(t *testing.T) {
	want := recordedSettings(t)
	for _, before := range []string{
		"[model_providers.tollarch]\n",
		"approval_policy = \"on-request\"\n\n[model_providers.tollarch]",
		"[model_providers.tollarch]\n# mine\n\n",
		"[model_providers.tollarch.auth]\n",
		"[model_providers.tollarch]\n[model_providers.tollarch.auth]\n",
	} {
		t.Run(before, func(t *testing.T) {
			home, base, command := setupHome(t, want)
			path := filepath.Join(home, ".codex", "config.toml")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			if out, err := command("setup", "codex"); err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			checkSettings(t, home, base, want, "codex", includes)
		})
	}
}

// A member who turns web search on again keeps it, without --force.
func TestSetupKeepsWebSearchThatWasTurnedOnAgain(t *testing.T) {
	home, _, command := setupHome(t, recordedSettings(t))
	path := filepath.Join(home, ".codex", "config.toml")
	out, err := command("setup", "codex")
	if err != nil || !strings.Contains(out, `web_search = "live"`) {
		t.Fatalf("setup does not say how to turn web search on: %v\n%s", err, out)
	}
	raw, _ := os.ReadFile(path)
	on := strings.Replace(string(raw), `web_search = "disabled"`, `web_search = "live"`, 1)
	if err := os.WriteFile(path, []byte(on), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"tollarch/coding", "gpt-5"} {
		if out, err := command("setup", "codex", "--model", model); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		raw, _ := os.ReadFile(path)
		if got := parseSettings(t, path, raw).(map[string]any); got["web_search"] != "live" || got["model"] != model {
			t.Errorf("web_search = %v, model = %v", got["web_search"], got["model"])
		}
	}
}

// Without --model, setup recommends a model, except where the member named one before.
func TestSetupKeepsTheModelThatTheMemberNamed(t *testing.T) {
	want := recordedSettings(t)
	home, _, command := setupHome(t, want)
	cred, _ := loadCredentials(home)
	cred.DefaultModel = "claude-opus-4-5" // the first model of the list, chosen by an older version
	if err := saveCredentials(home, cred); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"claude"}, "tollarch/coding"},
		{[]string{"claude", "--model", "gpt-5"}, ""},
		{[]string{"claude", "--model", "claude-sonnet-4-5"}, "claude-sonnet-4-5"},
		{[]string{"claude"}, "claude-sonnet-4-5"},
		{[]string{"codex"}, "tollarch/coding"}, // Codex cannot use it
		{[]string{"claude", "--dry-run"}, "claude-sonnet-4-5"},
		{[]string{"opencode", "--model", "gpt-5"}, "gpt-5"},
		{[]string{"pi"}, "gpt-5"},
	} {
		out, err := command(append([]string{"setup"}, step.args...)...)
		if step.want == "" {
			if err == nil {
				t.Errorf("setup %v accepts a model that does not work:\n%s", step.args, out)
			}
			continue
		}
		if err != nil || !strings.Contains(out, "Model: "+step.want+"\n") {
			t.Errorf("setup %v: %v, want the model %s:\n%s", step.args, err, step.want, out)
		}
	}
}

// An assistant repeats the preview in its chat, so it shows nothing that the
// member keeps in the same files, before the first setup and after it.
func TestPreviewShowsNothingOfTheMember(t *testing.T) {
	want := recordedSettings(t)
	const mine = "kept-out-of-the-chat"
	foreign := map[string]string{
		".json": `{"model": "MINE", "env": {"GITHUB_TOKEN": "MINE"}, "provider": {"mine": {"options": {"apiKey": "MINE"}}}, "providers": {"mine": {"apiKey": "MINE"}}, "mcpServers": {"docs": {"headers": {"X-Auth": "MINE"}}}}`,
		".toml": "model = \"MINE\"\n\n[mcp_servers.docs.env]\nDOCS = \"MINE\"\n",
		".env":  "GITHUB_TOKEN=MINE\nDEEPSEEK_API_KEY=MINE\n",
		".yml":  "- id: mine\n  config:\n    apiKey: MINE\n",
	}
	for _, c := range clientPrograms {
		t.Run(c.client, func(t *testing.T) {
			home, _, command := setupHome(t, want)
			for path := range want.Clients[c.client].Files {
				path = strings.Replace(path, "~", home, 1)
				text, ok := foreign[filepath.Ext(path)]
				if !ok {
					t.Fatalf("no settings of the member for %s", path)
				}
				if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.ReplaceAll(text, "MINE", mine)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for _, step := range []string{"before the first setup", "after it"} {
				out, err := command("setup", c.client, "--dry-run")
				if err != nil || strings.Contains(out, mine) || !strings.Contains(out, want.Model) {
					t.Errorf("%s: %v\n%s", step, err, out)
				}
				if out, err := command("setup", c.client, "--force"); err != nil || strings.Contains(out, mine) {
					t.Fatalf("%v\n%s", err, out)
				}
			}
		})
	}
}

// Without a sign-in, the preview says what it cannot know yet.
func TestPreviewWithoutASignIn(t *testing.T) {
	home, _ := loginHome(t)
	t.Setenv("DSH_HOME", "")
	for _, c := range clientPrograms {
		var out bytes.Buffer
		if err := run([]string{"setup", c.client, "--base", "https://ai.example.com", "--dry-run"}, strings.NewReader(""), &out, &out); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "tollarch login") || strings.Contains(out.String(), "Model:") {
			t.Errorf("%s:\n%s", c.client, out.String())
		}
	}
	if files := homeFiles(t, home); len(files) != 0 {
		t.Errorf("the preview wrote %v", files)
	}
}

// Cursor is set up by hand, so tollarch names a model that Cursor can really use.
func TestSetupNamesARealModelForCursor(t *testing.T) {
	want := recordedSettings(t)
	_, _, command := setupHome(t, want)
	for _, args := range [][]string{{"--dry-run"}, {}, {"--model", "gpt-5", "--dry-run"}, {"--model", "gpt-5"}} {
		model := want.Model
		if len(args) > 1 {
			model = "gpt-5"
		}
		out, err := command(append([]string{"setup", "cursor"}, args...)...)
		if err != nil || !strings.Contains(out, `Add custom model "`+model+`"`) {
			t.Errorf("setup cursor %v: %v\n%s", args, err, out)
		}
	}
	if out, err := command("setup", "cursor", "--model", "typo"); err == nil || !strings.Contains(err.Error(), `"typo" is not available`) {
		t.Errorf("a wrong name: %v\n%s", err, out)
	}
	none := want
	none.Models = json.RawMessage(`[{"id": "claude-only", "client_protocols": ["anthropic"]}]`)
	_, _, command = setupHome(t, none)
	for _, args := range [][]string{{"setup", "cursor"}, {"setup", "cursor", "--dry-run"}} {
		if out, err := command(args...); err == nil || !strings.Contains(err.Error(), "None of your models works with cursor") {
			t.Errorf("without a model, tollarch %v: %v\n%s", args, err, out)
		}
	}
	loginHome(t) // without a sign-in
	var out bytes.Buffer
	err := run([]string{"setup", "cursor", "--base", "https://ai.example.com", "--dry-run"}, strings.NewReader(""), &out, &out)
	if err != nil || strings.Contains(out.String(), "tollarch-default") || !strings.Contains(out.String(), "tollarch login") {
		t.Errorf("without a sign-in: %v\n%s", err, out.String())
	}
}

// 'setup all' says that the named model is the problem, not all of them.
func TestSetupAllNamesAWrongModel(t *testing.T) {
	_, _, command := setupHome(t, recordedSettings(t))
	out, err := command("setup", "all", "--model", "typo")
	if err == nil || !strings.Contains(err.Error(), `"typo"`) || !strings.Contains(err.Error(), "tollarch models") || strings.Contains(err.Error(), "None of your models") {
		t.Errorf("%v\n%s", err, out)
	}
}

// A fixed name stands once in the list, with its own price.
func TestModelsListsEachNameOnce(t *testing.T) {
	want := recordedSettings(t)
	for _, marked := range []bool{true, false} { // older gateways do not mark fixed names
		list := string(want.Models)
		if !marked {
			list = strings.ReplaceAll(list, `"fixed_name"`, `"other"`)
		}
		want := want
		want.Models = json.RawMessage(strings.Replace(list, `"id": "tollarch/coding",`, `"id": "tollarch/coding", "price": {"currency": "USD", "input": 3, "output": 15},`, 1))
		_, _, command := setupHome(t, want)
		out, err := command("models")
		fixed, models, ok := strings.Cut(out, "Your models (4 of 4 available):\n")
		if err != nil || !ok || strings.Count(out, "tollarch/coding") != 1 || !strings.Contains(fixed, "Fixed model names:\n  tollarch/coding") || !strings.Contains(fixed, "3.00") || strings.Count(models, "\n") != 4 {
			t.Errorf("marked %t: %v\n%s", marked, err, out)
		}
	}
	only := want
	only.Models = json.RawMessage(`[{"id": "tollarch/coding", "client_protocols": ["anthropic"], "fixed_name": true}]`)
	_, _, command := setupHome(t, only)
	if out, err := command("models"); err != nil || !strings.Contains(out, "tollarch/coding") || strings.Contains(out, "Your models") {
		t.Errorf("only a fixed name: %v\n%s", err, out)
	}
}

func TestSetupCodexBoundedWebSearch(t *testing.T) {
	want := recordedSettings(t)
	modelsJSON := `[
		{"id": "gpt-5.4", "availability": "ready", "client_protocols": ["openai-responses"], "codex_web_search": true},
		{"id": "claude-sonnet-4-5", "availability": "ready", "client_protocols": ["anthropic", "openai-responses"], "claude_code": true}
	]`
	const code = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/portal/api/models":
			if r.Header.Get("Authorization") != "Bearer "+want.Key {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"models":` + modelsJSON + `}`))
		case "/portal/api/slots":
			_, _ = w.Write([]byte(`{"slots":[]}`))
		case "/v1/models":
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"},{"id":"claude-sonnet-4-5"}]}`))
		case "/connect/exchange":
			var in map[string]string
			if json.NewDecoder(r.Body).Decode(&in) != nil || in["code"] != code {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"key": want.Key,
				"models": []map[string]any{
					{"id": "gpt-5.4", "protocols": []string{"openai-responses"}, "codex_web_search": true},
					{"id": "claude-sonnet-4-5", "protocols": []string{"anthropic", "openai-responses"}, "claude_code": true},
				},
				"codex": map[string]any{
					"path":    "~/.codex/config.toml",
					"snippet": "model = \"gpt-5.4\"\nmodel_provider = \"tollarch\"\n\n[model_providers.tollarch]\nname = \"Tollarch\"\nbase_url = \"" + srv.URL + "/v1\"\nenv_key = \"TOLLARCH_API_KEY\"\nwire_api = \"responses\"\n",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	home, _ := loginHome(t)
	if err := saveCredentials(home, &storedCredentials{GatewayURL: srv.URL, Key: want.Key, AllowHTTP: true}); err != nil {
		t.Fatal(err)
	}
	runCmd := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := run(args, strings.NewReader(""), &out, &out)
		return out.String(), err
	}
	cfgPath := filepath.Join(home, ".codex", "config.toml")

	// Fresh bounded model: preview & apply omit web_search = "disabled" and print bounded note.
	preview, err := runCmd("setup", "codex", "--model", "gpt-5.4", "--dry-run")
	if err != nil || strings.Contains(preview, `web_search = "disabled"`) || !strings.Contains(preview, "Native web search stays enabled") {
		t.Fatalf("bounded preview unexpected: err=%v\n%s", err, preview)
	}
	out, err := runCmd("setup", "codex", "--model", "gpt-5.4")
	if err != nil || !strings.Contains(out, "Native web search stays enabled") {
		t.Fatalf("bounded apply unexpected: err=%v\n%s", err, out)
	}
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "web_search") {
		t.Fatalf("bounded apply should omit web_search:\n%s", raw)
	}

	// Switch to non-bounded model without --force -> restores web_search = "disabled".
	out, err = runCmd("setup", "codex", "--model", "claude-sonnet-4-5")
	if err != nil || !strings.Contains(out, "cross-protocol or unpriced") {
		t.Fatalf("switch to non-bounded failed: err=%v\n%s", err, out)
	}
	raw, _ = os.ReadFile(cfgPath)
	if !strings.Contains(string(raw), "# tollarch: written by Tollarch; undo with tollarch reset codex\nweb_search = \"disabled\"\n") {
		t.Fatalf("non-bounded model must write marked web_search = \"disabled\":\n%s", raw)
	}

	// Switch back to bounded model without --force -> removes ONLY Tollarch-marked web_search = "disabled" and marker.
	out, err = runCmd("setup", "codex", "--model", "gpt-5.4")
	if err != nil || !strings.Contains(out, "Native web search stays enabled") {
		t.Fatalf("switch back to bounded failed: err=%v\n%s", err, out)
	}
	raw, _ = os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "web_search") {
		t.Fatalf("Tollarch-marked web_search = \"disabled\" should be removed for bounded model:\n%s", raw)
	}

	// Manual web_search = "disabled" (and single-quoted 'disabled', no Tollarch marker) must stay untouched and note must NOT say enabled.
	for _, manualLine := range []string{`web_search = "disabled" # keep off` + "\n", `web_search = 'disabled'` + "\n"} {
		manualHome, _ := loginHome(t)
		if err := saveCredentials(manualHome, &storedCredentials{GatewayURL: srv.URL, Key: want.Key, AllowHTTP: true}); err != nil {
			t.Fatal(err)
		}
		manualCfg := filepath.Join(manualHome, ".codex", "config.toml")
		if err := os.MkdirAll(filepath.Dir(manualCfg), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(manualCfg, []byte(manualLine), 0o600); err != nil {
			t.Fatal(err)
		}
		prev, err := runCmd("setup", "codex", "--model", "gpt-5.4", "--dry-run")
		if err != nil || strings.Contains(prev, "Native web search stays enabled") {
			t.Fatalf("manual disabled preview unexpected for %q: err=%v\n%s", manualLine, err, prev)
		}
		out, err = runCmd("setup", "codex", "--model", "gpt-5.4")
		if err != nil || strings.Contains(out, "Native web search stays enabled") {
			t.Fatalf("manual disabled note unexpected for %q: err=%v\n%s", manualLine, err, out)
		}
		raw, _ = os.ReadFile(manualCfg)
		if !strings.Contains(string(raw), manualLine) {
			t.Fatalf("manual line %q was altered:\n%s", manualLine, raw)
		}
	}

	// Connect-code exchange path (!reusedKey) with codex_web_search: true.
	codeHome, _ := loginHome(t)
	t.Setenv("TOLLARCH_CONNECT_CODE", code)
	out, err = runCmd("setup", "codex", "--base", srv.URL, "--allow-http", "--model", "gpt-5.4")
	if err != nil || !strings.Contains(out, "Native web search stays enabled") {
		t.Fatalf("connect-code bounded setup unexpected: err=%v\n%s", err, out)
	}
	raw, _ = os.ReadFile(filepath.Join(codeHome, ".codex", "config.toml"))
	if strings.Contains(string(raw), "web_search") {
		t.Fatalf("connect-code bounded setup should omit web_search:\n%s", raw)
	}
}
