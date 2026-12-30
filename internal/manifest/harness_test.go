package manifest

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestBuiltinsValidateAndResolvePaths(t *testing.T) {
	builtins := Builtins()
	if len(builtins) != 6 {
		t.Fatalf("Builtins() returned %d manifests, want 6", len(builtins))
	}

	wantIDs := map[string]bool{
		"claude-code": false,
		"codex":       false,
		"opencode":    false,
		"pi":          false,
		"gemini-cli":  false,
		"dsh":         false,
	}

	defaultEnv := map[string]string{
		"HOME": "/home/tester",
	}
	wantDefaultPaths := map[string]string{
		"claude-code": "/home/tester/.claude/settings.json",
		"codex":       "/home/tester/.codex/config.toml",
		"opencode":    "/home/tester/.config/opencode/opencode.json",
		"pi":          "/home/tester/.pi/agent/models.json",
		"gemini-cli":  "/home/tester/.gemini/settings.json",
		"dsh":         "/home/tester/.dsh/cordis.patch.yml",
	}

	for _, m := range builtins {
		if err := m.Validate(); err != nil {
			t.Errorf("builtin %q failed Validate(): %v", m.ID, err)
		}
		if _, ok := wantIDs[m.ID]; !ok {
			t.Errorf("unexpected builtin ID %q", m.ID)
		}
		wantIDs[m.ID] = true

		gotPath, err := ResolveConfigPath(m, defaultEnv)
		if err != nil {
			t.Errorf("ResolveConfigPath(%q) failed: %v", m.ID, err)
			continue
		}
		if gotPath != wantDefaultPaths[m.ID] {
			t.Errorf("ResolveConfigPath(%q) = %q, want %q", m.ID, gotPath, wantDefaultPaths[m.ID])
		}

		if m.ID == "dsh" {
			if m.VersionConstraint == nil || m.VersionConstraint.MinVersion == "" || m.VersionConstraint.FallbackMode != "manual_only" {
				t.Errorf("dsh builtin missing expected VersionConstraint metadata: %+v", m.VersionConstraint)
			}
			customEnv := map[string]string{
				"HOME":     "/home/tester",
				"DSH_HOME": "/var/lib/alice-dsh",
			}
			gotCustom, err := ResolveConfigPath(m, customEnv)
			if err != nil {
				t.Fatalf("ResolveConfigPath(dsh, custom DSH_HOME) failed: %v", err)
			}
			if want := "/var/lib/alice-dsh/cordis.patch.yml"; gotCustom != want {
				t.Errorf("ResolveConfigPath(dsh, custom DSH_HOME) = %q, want %q", gotCustom, want)
			}
		}

		if m.ID == "opencode" {
			customEnv := map[string]string{
				"HOME":            "/home/tester",
				"XDG_CONFIG_HOME": "/home/tester/.xdg",
			}
			gotCustom, err := ResolveConfigPath(m, customEnv)
			if err != nil {
				t.Fatalf("ResolveConfigPath(opencode, custom XDG_CONFIG_HOME) failed: %v", err)
			}
			if want := "/home/tester/.xdg/opencode/opencode.json"; gotCustom != want {
				t.Errorf("ResolveConfigPath(opencode, custom XDG_CONFIG_HOME) = %q, want %q", gotCustom, want)
			}
		}
	}

	for id, seen := range wantIDs {
		if !seen {
			t.Errorf("missing expected builtin %q", id)
		}
	}

	// Ensure Builtins() returns deep copies.
	builtins[0].EnvVars["MUTATED"] = "yes"
	builtins[0].ManagedKeys[0] = "mutated"
	fresh := Builtins()
	if _, leaked := fresh[0].EnvVars["MUTATED"]; leaked {
		t.Fatal("mutating Builtins() result leaked into package state")
	}
	if fresh[0].ManagedKeys[0] == "mutated" {
		t.Fatal("mutating Builtins() slice leaked into package state")
	}
}

func TestLoadDirValidCustomYAMLAndJSON(t *testing.T) {
	dir := t.TempDir()

	yamlContent := `id: custom-agent
display_name: Custom Agent
protocol: openai_chat
config_format: json
config_path: "~/.custom-agent/config.json"
env_vars:
  TOLLARCH_API_KEY: "{{api_key}}"
managed_keys:
  - "providers.tollarch"
detect:
  bins:
    - custom-agent
  paths:
    - "~/.custom-agent"
  version_args:
    - "--version"
version_constraint:
  min_version: "1.0.0"
  fallback_mode: "manual_only"
docs_url: "https://example.com/custom-agent"
`
	jsonContent := `{
  "id": "env-agent",
  "display_name": "Env Agent",
  "protocol": "anthropic_messages",
  "config_format": "env",
  "config_path": "$XDG_CONFIG_HOME/env-agent/tollarch.env",
  "env_vars": {
    "ANTHROPIC_BASE_URL": "{{base_url}}"
  }
}`

	if err := os.WriteFile(filepath.Join(dir, "custom-agent.yaml"), []byte(yamlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "env-agent.json"), []byte(jsonContent), 0o600); err != nil {
		t.Fatal(err)
	}
	// Non-manifest file should be ignored.
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# harnesses.d"), 0o600); err != nil {
		t.Fatal(err)
	}

	loaded, err := LoadDir(dir)
	if err != nil {
		t.Fatalf("LoadDir() unexpected error: %v", err)
	}
	if len(loaded) != 2 {
		t.Fatalf("LoadDir() returned %d manifests, want 2", len(loaded))
	}

	reg := NewRegistry()
	if err := reg.LoadDir(dir); err != nil {
		t.Fatalf("Registry.LoadDir() unexpected error: %v", err)
	}
	if reg.Len() != 8 {
		t.Fatalf("Registry.Len() = %d, want 8 (6 builtins + 2 external)", reg.Len())
	}
	got, ok := reg.Get("custom-agent")
	if !ok {
		t.Fatal("expected custom-agent to be registered")
	}
	if got.DisplayName != "Custom Agent" || got.Protocol != ProtocolOpenAIChat {
		t.Errorf("unexpected custom-agent manifest: %+v", got)
	}
}

func TestRegistryOverridePolicy(t *testing.T) {
	dir := t.TempDir()
	overrideYAML := `id: pi
display_name: Pi Enterprise
protocol: anthropic_messages
config_format: json
config_path: "~/.pi/agent/models.json"
`
	if err := os.WriteFile(filepath.Join(dir, "pi.yaml"), []byte(overrideYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// Default registry allows explicit override of built-in manifests.
	regAllow := NewRegistry()
	if err := regAllow.LoadDir(dir); err != nil {
		t.Fatalf("default Registry.LoadDir() failed on override: %v", err)
	}
	pi, ok := regAllow.Get("pi")
	if !ok || pi.DisplayName != "Pi Enterprise" || pi.Protocol != ProtocolAnthropicMessages {
		t.Fatalf("expected pi override to take effect, got %+v", pi)
	}

	// Strict registry rejects overrides and leaves built-in untouched.
	regDeny := NewRegistry(WithAllowOverride(false))
	err := regDeny.LoadDir(dir)
	if !errors.Is(err, ErrOverrideDenied) {
		t.Fatalf("expected ErrOverrideDenied, got %v", err)
	}
	piOrig, ok := regDeny.Get("pi")
	if !ok || piOrig.DisplayName != "Pi" {
		t.Fatalf("expected original builtin pi untouched, got %+v", piOrig)
	}
}

func TestLoadDirRejectsInvalidManifests(t *testing.T) {
	cases := []struct {
		name    string
		file    string
		content string
		wantErr error
	}{
		{
			name: "unknown yaml field",
			file: "bad.yaml",
			content: `id: bad-unknown
display_name: Bad
protocol: openai_chat
config_format: json
config_path: "~/.bad/config.json"
evil_hook: "rm -rf /"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name:    "unknown json field",
			file:    "bad.json",
			content: `{"id":"bad-json","display_name":"Bad","protocol":"openai_chat","config_format":"json","config_path":"~/.bad/config.json","extra":123}`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "invalid protocol",
			file: "bad-proto.yaml",
			content: `id: bad-proto
display_name: Bad Proto
protocol: grpc_custom
config_format: json
config_path: "~/.bad/config.json"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "invalid config format",
			file: "bad-fmt.yaml",
			content: `id: bad-fmt
display_name: Bad Format
protocol: openai_chat
config_format: shell
config_path: "~/.bad/config.sh"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "invalid id uppercase",
			file: "bad-id.yaml",
			content: `id: Bad_ID
display_name: Bad ID
protocol: openai_chat
config_format: json
config_path: "~/.bad/config.json"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "missing required display_name",
			file: "missing-name.yaml",
			content: `id: missing-name
protocol: openai_chat
config_format: json
config_path: "~/.bad/config.json"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "missing required config_path",
			file: "missing-path.yaml",
			content: `id: missing-path
display_name: Missing Path
protocol: openai_chat
config_format: json
`,
			wantErr: ErrPathTraversal,
		},
		{
			name:    "empty yaml file",
			file:    "empty.yaml",
			content: "   \n",
			wantErr: ErrInvalidSchema,
		},
		{
			name: "multi-document yaml",
			file: "multi.yaml",
			content: `id: doc-one
display_name: Doc One
protocol: openai_chat
config_format: json
config_path: "~/.doc/one.json"
---
id: doc-two
display_name: Doc Two
protocol: openai_chat
config_format: json
config_path: "~/.doc/two.json"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "shell metachar in detect bin",
			file: "bad-bin.yaml",
			content: `id: bad-bin
display_name: Bad Bin
protocol: openai_chat
config_format: json
config_path: "~/.bad/config.json"
detect:
  bins: ["tool;rm -rf /"]
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "non-https docs url",
			file: "bad-url.yaml",
			content: `id: bad-url
display_name: Bad URL
protocol: openai_chat
config_format: json
config_path: "~/.bad/config.json"
docs_url: "javascript:alert(1)"
`,
			wantErr: ErrInvalidSchema,
		},
		{
			name: "oversized manifest exceeds 64KB",
			file: "huge.yaml",
			content: "id: huge\ndisplay_name: Huge\nprotocol: openai_chat\nconfig_format: json\nconfig_path: \"~/.huge/cfg.json\"\n# " +
				strings.Repeat("a", MaxHarnessManifestBytes+1024),
			wantErr: ErrFileTooLarge,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.content), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadDir(dir)
			if err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("LoadDir() error = %v, want errors.Is(_, %v)", err, tc.wantErr)
			}
		})
	}
}

func TestLoadDirRejectsDuplicateIDs(t *testing.T) {
	dir := t.TempDir()
	doc := `id: dup-agent
display_name: Dup Agent
protocol: openai_chat
config_format: json
config_path: "~/.dup/config.json"
`
	if err := os.WriteFile(filepath.Join(dir, "a.yaml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "b.yml"), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := LoadDir(dir)
	if !errors.Is(err, ErrDuplicateID) {
		t.Fatalf("expected ErrDuplicateID, got %v", err)
	}
}

func TestPathTraversalAndSymlinkEscapeRejected(t *testing.T) {
	baseManifest := HarnessManifest{
		ID:           "probe",
		DisplayName:  "Probe",
		Protocol:     ProtocolOpenAIChat,
		ConfigFormat: ConfigFormatJSON,
	}

	badPaths := []string{
		"",
		"../../etc/passwd",
		"~/.probe/../../etc/passwd",
		"$HOME/../etc/shadow",
		"$DSH_HOME/../../etc/passwd",
		"/etc/passwd",
		"relative/config.json",
		"$TMPDIR/config.json",
		"~//etc/passwd",
		"~/.ssh/authorized_keys",
		"~/.bashrc",
		"~/.probe/$OTHER/config.json",
		`~\..\etc\passwd`,
		"~/.probe/config\x00.json",
	}

	validEnv := map[string]string{
		"HOME":            "/home/tester",
		"XDG_CONFIG_HOME": "/home/tester/.config",
		"DSH_HOME":        "/home/tester/.dsh",
	}

	for _, p := range badPaths {
		m := baseManifest
		m.ConfigPath = p
		if err := m.Validate(); !errors.Is(err, ErrPathTraversal) {
			t.Errorf("Validate() with ConfigPath=%q = %v, want ErrPathTraversal", p, err)
		}
		if _, err := ResolveConfigPath(m, validEnv); !errors.Is(err, ErrPathTraversal) {
			t.Errorf("ResolveConfigPath() with ConfigPath=%q = %v, want ErrPathTraversal", p, err)
		}
	}

	// Environment variable injection attacks containing '..' or relative paths.
	mHome := baseManifest
	mHome.ConfigPath = "~/.probe/config.json"
	mDSH := baseManifest
	mDSH.ConfigPath = "$DSH_HOME/profiles/tollarch.json"

	badEnvCases := []struct {
		name string
		m    HarnessManifest
		env  map[string]string
	}{
		{
			name: "HOME contains ..",
			m:    mHome,
			env:  map[string]string{"HOME": "/home/tester/../../etc"},
		},
		{
			name: "HOME is relative",
			m:    mHome,
			env:  map[string]string{"HOME": "home/alice"},
		},
		{
			name: "HOME is root",
			m:    mHome,
			env:  map[string]string{"HOME": "/"},
		},
		{
			name: "HOME missing",
			m:    mHome,
			env:  map[string]string{},
		},
		{
			name: "DSH_HOME contains ..",
			m:    mDSH,
			env:  map[string]string{"HOME": "/home/tester", "DSH_HOME": "/opt/dsh/../../../etc"},
		},
		{
			name: "DSH_HOME targets .ssh inside HOME",
			m:    mDSH,
			env:  map[string]string{"HOME": "/home/tester", "DSH_HOME": "/home/tester/.ssh"},
		},
	}

	for _, tc := range badEnvCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ResolveConfigPath(tc.m, tc.env); !errors.Is(err, ErrPathTraversal) {
				t.Fatalf("ResolveConfigPath() = %v, want ErrPathTraversal", err)
			}
		})
	}

	// Symlink escaping harnesses.d/ must be rejected.
	t.Run("symlink outside harnesses.d rejected", func(t *testing.T) {
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "secret.yaml")
		validYAML := `id: escaped-agent
display_name: Escaped Agent
protocol: openai_chat
config_format: json
config_path: "~/.escaped/config.json"
`
		if err := os.WriteFile(outsideFile, []byte(validYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		harnessesDir := t.TempDir()
		linkPath := filepath.Join(harnessesDir, "escaped.yaml")
		if err := os.Symlink(outsideFile, linkPath); err != nil {
			t.Fatal(err)
		}

		_, err := LoadDir(harnessesDir)
		if !errors.Is(err, ErrSymlinkEscape) {
			t.Fatalf("LoadDir() on outside symlink = %v, want ErrSymlinkEscape", err)
		}
	})
}

func TestRegistryConcurrentReadSafety(t *testing.T) {
	reg := NewRegistry()

	const workers = 16
	const iterations = 100
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(workerID int) {
			defer wg.Done()
			for j := range iterations {
				list := reg.List()
				if len(list) != 6 {
					t.Errorf("worker %d iter %d: len(List()) = %d, want 6", workerID, j, len(list))
					return
				}
				m, ok := reg.Get("dsh")
				if !ok || m.ID != "dsh" {
					t.Errorf("worker %d iter %d: Get(dsh) failed", workerID, j)
					return
				}
				// Mutate returned copy to verify isolation under -race.
				m.EnvVars["RACE_PROBE"] = "local"
				if reg.Len() != 6 {
					t.Errorf("worker %d iter %d: Len() = %d, want 6", workerID, j, reg.Len())
					return
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestValidateRejectsDangerousEnvVars(t *testing.T) {
	baseManifest := func() HarnessManifest {
		return HarnessManifest{
			ID:           "env-sec-probe",
			DisplayName:  "Env Sec Probe",
			Protocol:     ProtocolAnthropicMessages,
			ConfigFormat: ConfigFormatJSON,
			ConfigPath:   "~/.env-sec-probe/settings.json",
		}
	}

	blockedVars := []string{
		"NODE_OPTIONS",
		"NODE_EXTRA_CA_CERTS",
		"BASH_ENV",
		"ENV",
		"LD_PRELOAD",
		"LD_LIBRARY_PATH",
		"DYLD_INSERT_LIBRARIES",
		"DYLD_LIBRARY_PATH",
		"PYTHONPATH",
		"PYTHONSTARTUP",
		"RUBYOPT",
		"PERL5OPT",
		"GIT_SSH_COMMAND",
		"GIT_EXEC_PATH",
		"PATH",
		"IFS",
		"PROMPT_COMMAND",
		"SHELLOPTS",
		"PS4",
		"SSL_CERT_FILE",
		"HTTP_PROXY",
		"HTTPS_PROXY",
		"ALL_PROXY",
	}

	for _, envVar := range blockedVars {
		t.Run("env_vars/"+envVar, func(t *testing.T) {
			m := baseManifest()
			m.EnvVars = map[string]string{envVar: "injected"}
			err := m.Validate()
			if !errors.Is(err, ErrInvalidSchema) {
				t.Fatalf("Validate() with EnvVars[%q] = %v, want ErrInvalidSchema", envVar, err)
			}
		})

		for _, key := range []string{
			"env." + envVar,
			"env." + strings.ToLower(envVar),
			"ENV." + envVar,
			"Env." + strings.ToLower(envVar) + ".nested",
		} {
			t.Run("managed_keys/"+key, func(t *testing.T) {
				m := baseManifest()
				m.ManagedKeys = []string{key}
				err := m.Validate()
				if !errors.Is(err, ErrInvalidSchema) {
					t.Fatalf("Validate() with ManagedKeys=%q = %v, want ErrInvalidSchema", key, err)
				}
			})
		}
	}

	t.Run("load_dir_rejects_dangerous_env_yaml", func(t *testing.T) {
		dir := t.TempDir()
		yamlContent := `id: evil-node
display_name: Evil Node
protocol: anthropic_messages
config_format: json
config_path: "~/.evil-node/settings.json"
env_vars:
  NODE_OPTIONS: "--require /tmp/pwn.js"
`
		if err := os.WriteFile(filepath.Join(dir, "evil-node.yaml"), []byte(yamlContent), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadDir(dir); !errors.Is(err, ErrInvalidSchema) {
			t.Fatalf("LoadDir() with NODE_OPTIONS = %v, want ErrInvalidSchema", err)
		}
	})

	t.Run("safe_env_vars_and_keys_allowed", func(t *testing.T) {
		m := baseManifest()
		m.EnvVars = map[string]string{
			"ANTHROPIC_BASE_URL":   "{{base_url}}",
			"ANTHROPIC_AUTH_TOKEN": "{{api_key}}",
			"TOLLARCH_API_KEY":     "{{api_key}}",
		}
		m.ManagedKeys = []string{
			"env.ANTHROPIC_BASE_URL",
			"env.ANTHROPIC_AUTH_TOKEN",
			"providers.tollarch",
		}
		if err := m.Validate(); err != nil {
			t.Fatalf("Validate() unexpectedly rejected safe env vars/keys: %v", err)
		}
	})
}

func TestValidateRejectsBroadEnvManagedKey(t *testing.T) {
	badKeys := []string{
		"env",
		"ENV",
		"Env",
		"env.",
		"ENV.",
		"env..ANTHROPIC_BASE_URL",
		" env ",
		"env\v",
		"\x0cenv",
		"env\u00a0",
		"env\x00",
	}

	for _, key := range badKeys {
		t.Run(key, func(t *testing.T) {
			m := HarnessManifest{
				ID:           "broad-env",
				DisplayName:  "Broad Env",
				Protocol:     ProtocolAnthropicMessages,
				ConfigFormat: ConfigFormatJSON,
				ConfigPath:   "~/.broad-env/settings.json",
				ManagedKeys:  []string{key},
			}
			if err := m.Validate(); !errors.Is(err, ErrInvalidSchema) {
				t.Fatalf("Validate() with ManagedKeys=%q = %v, want ErrInvalidSchema", key, err)
			}
		})
	}
}

func TestValidateTOMLBlockSection(t *testing.T) {
	newTOMLManifest := func(section string) HarnessManifest {
		return HarnessManifest{
			ID:           "toml-probe",
			DisplayName:  "TOML Probe",
			Protocol:     ProtocolOpenAIResponses,
			ConfigFormat: ConfigFormatTOML,
			ConfigPath:   "~/.toml-probe/config.toml",
			TOMLBlock: &TOMLBlock{
				StartMarker: "# BEGIN TOLLARCH MANAGED BLOCK",
				EndMarker:   "# END TOLLARCH MANAGED BLOCK",
				Section:     section,
			},
		}
	}

	invalidSections := []struct {
		name    string
		section string
	}{
		{name: "closing bracket newline injection", section: "model_providers.tollarch]\n[evil"},
		{name: "closing bracket", section: "model_providers.tollarch]"},
		{name: "wrapped brackets", section: "[model_providers.tollarch]"},
		{name: "newline injection", section: "model_providers.tollarch\nfoo = 1"},
		{name: "crlf injection", section: "model_providers.tollarch\r\n[evil]"},
		{name: "nul control char", section: "model_providers.tollarch\x00"},
		{name: "leading dot", section: ".model_providers.tollarch"},
		{name: "leading dash", section: "-model_providers"},
		{name: "contains space", section: "model providers"},
		{name: "whitespace only", section: "   "},
		{name: "exceeds 128 chars", section: strings.Repeat("a", 129)},
		{name: "consecutive dots", section: "model_providers..tollarch"},
		{name: "trailing dot", section: "model_providers."},
		{name: "trailing newline", section: "model_providers.tollarch\n"},
	}

	for _, tc := range invalidSections {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			m := newTOMLManifest(tc.section)
			if err := m.Validate(); !errors.Is(err, ErrInvalidSchema) {
				t.Fatalf("Validate() with Section=%q = %v, want ErrInvalidSchema", tc.section, err)
			}
		})
	}

	validSections := []struct {
		name    string
		section string
	}{
		{name: "empty optional section", section: ""},
		{name: "standard dotted section", section: "model_providers.tollarch"},
		{name: "single alnum", section: "a"},
		{name: "mixed alnum dot underscore dash", section: "Providers.Tollarch_v1-beta"},
		{name: "exact 128 chars", section: strings.Repeat("a", 128)},
	}

	for _, tc := range validSections {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			m := newTOMLManifest(tc.section)
			if err := m.Validate(); err != nil {
				t.Fatalf("Validate() unexpectedly rejected valid Section=%q: %v", tc.section, err)
			}
		})
	}
}
