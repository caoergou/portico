package manifest

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// Protocol identifies the upstream wire protocol spoken by a coding harness.
type Protocol string

const (
	ProtocolOpenAIChat        Protocol = "openai_chat"
	ProtocolOpenAIResponses   Protocol = "openai_responses"
	ProtocolAnthropicMessages Protocol = "anthropic_messages"
	ProtocolGemini            Protocol = "gemini"
)

// ConfigFormat identifies the local configuration serialization format of a harness.
type ConfigFormat string

const (
	ConfigFormatJSON ConfigFormat = "json"
	ConfigFormatTOML ConfigFormat = "toml"
	ConfigFormatENV  ConfigFormat = "env"
	ConfigFormatYAML ConfigFormat = "yaml"
)

// Sentinel errors returned by harness manifest validation, path resolution, and loading.
var (
	ErrInvalidSchema  = errors.New("invalid harness manifest schema")
	ErrPathTraversal  = errors.New("path traversal or disallowed path")
	ErrSymlinkEscape  = errors.New("symlink escapes harnesses directory")
	ErrFileTooLarge   = errors.New("harness manifest exceeds size limit")
	ErrDuplicateID    = errors.New("duplicate harness manifest id")
	ErrOverrideDenied = errors.New("harness manifest override denied")
)

var (
	envVarNameRe  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	binNameRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	tomlSectionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*(\.[A-Za-z0-9][A-Za-z0-9_-]*)*$`)
	// dangerousEnvVars blocks environment variables that can trigger arbitrary code execution,
	// shared-library injection, shell/interpreter hijacking, or TLS/proxy interception.
	dangerousEnvVars = map[string]struct{}{
		"NODE_OPTIONS":          {},
		"NODE_EXTRA_CA_CERTS":   {},
		"BASH_ENV":              {},
		"ENV":                   {},
		"LD_PRELOAD":            {},
		"LD_LIBRARY_PATH":       {},
		"DYLD_INSERT_LIBRARIES": {},
		"DYLD_LIBRARY_PATH":     {},
		"PYTHONPATH":            {},
		"PYTHONSTARTUP":         {},
		"RUBYOPT":               {},
		"PERL5OPT":              {},
		"GIT_SSH_COMMAND":       {},
		"GIT_EXEC_PATH":         {},
		"PATH":                  {},
		"IFS":                   {},
		"PROMPT_COMMAND":        {},
		"SHELLOPTS":             {},
		"PS4":                   {},
		"SSL_CERT_FILE":         {},
		"HTTP_PROXY":            {},
		"HTTPS_PROXY":           {},
		"ALL_PROXY":             {},
	}
	// allowedPathAnchors lists the only base prefixes permitted in ConfigPath and Detect.Paths.
	allowedPathAnchors = []struct {
		prefix string
		envKey string
	}{
		{prefix: "~/", envKey: "HOME"},
		{prefix: "$HOME/", envKey: "HOME"},
		{prefix: "${HOME}/", envKey: "HOME"},
		{prefix: "$XDG_CONFIG_HOME/", envKey: "XDG_CONFIG_HOME"},
		{prefix: "${XDG_CONFIG_HOME}/", envKey: "XDG_CONFIG_HOME"},
		{prefix: "$DSH_HOME/", envKey: "DSH_HOME"},
		{prefix: "${DSH_HOME}/", envKey: "DSH_HOME"},
	}
	// sensitiveHomeTargets blocks writing to high-value dotfiles or credential directories under $HOME.
	sensitiveHomeTargets = []string{
		".ssh",
		".gnupg",
		".aws",
		".bashrc",
		".bash_profile",
		".zshrc",
		".zprofile",
		".profile",
		".netrc",
		".git-credentials",
	}
)

// HarnessManifest is a declarative, zero-code-execution specification for integrating
// a coding or agent harness with Tollarch.
type HarnessManifest struct {
	ID           string       `yaml:"id" json:"id"`
	DisplayName  string       `yaml:"display_name" json:"display_name"`
	Protocol     Protocol     `yaml:"protocol" json:"protocol"`
	ConfigFormat ConfigFormat `yaml:"config_format" json:"config_format"`
	ConfigPath   string       `yaml:"config_path" json:"config_path"`
	// KeyFile is a second file that gets EnvVars, for a client whose settings file has no place for a key.
	KeyFile           string             `yaml:"key_file,omitempty" json:"key_file,omitempty"`
	EnvVars           map[string]string  `yaml:"env_vars,omitempty" json:"env_vars,omitempty"`
	ManagedKeys       []string           `yaml:"managed_keys,omitempty" json:"managed_keys,omitempty"`
	TOMLBlock         *TOMLBlock         `yaml:"toml_block,omitempty" json:"toml_block,omitempty"`
	Detect            HarnessDetect      `yaml:"detect,omitempty" json:"detect,omitempty"`
	VersionConstraint *VersionConstraint `yaml:"version_constraint,omitempty" json:"version_constraint,omitempty"`
	DocsURL           string             `yaml:"docs_url,omitempty" json:"docs_url,omitempty"`

	// Source records where this manifest was loaded from ("builtin" or file path).
	Source string `yaml:"-" json:"-"`
}

// TOMLBlock defines marker boundaries for managed TOML config sections.
type TOMLBlock struct {
	StartMarker string `yaml:"start_marker" json:"start_marker"`
	EndMarker   string `yaml:"end_marker" json:"end_marker"`
	Section     string `yaml:"section,omitempty" json:"section,omitempty"`
}

// HarnessDetect declares safe, read-only local detection hints for a harness.
type HarnessDetect struct {
	Bins        []string `yaml:"bins,omitempty" json:"bins,omitempty"`
	Paths       []string `yaml:"paths,omitempty" json:"paths,omitempty"`
	VersionArgs []string `yaml:"version_args,omitempty" json:"version_args,omitempty"`
}

// VersionConstraint captures version compatibility metadata and degradation policy
// (for example, fast-moving preview harnesses such as DeepSeek dsh).
type VersionConstraint struct {
	MinVersion   string `yaml:"min_version,omitempty" json:"min_version,omitempty"`
	MaxVersion   string `yaml:"max_version,omitempty" json:"max_version,omitempty"`
	FallbackMode string `yaml:"fallback_mode,omitempty" json:"fallback_mode,omitempty"`
	Notes        string `yaml:"notes,omitempty" json:"notes,omitempty"`
}

// ValidationError is a structured error returned when a HarnessManifest fails schema validation.
type ValidationError struct {
	ID      string
	Field   string
	Message string
	Err     error
}

func (e *ValidationError) Error() string {
	id := e.ID
	if id == "" {
		id = "<unknown>"
	}
	if e.Field != "" {
		return fmt.Sprintf("harness manifest %q field %s: %s", id, e.Field, e.Message)
	}
	return fmt.Sprintf("harness manifest %q: %s", id, e.Message)
}

func (e *ValidationError) Unwrap() error {
	if e.Err != nil {
		return e.Err
	}
	return ErrInvalidSchema
}

// Clone returns a deep copy of the HarnessManifest so callers cannot mutate shared state.
func (m HarnessManifest) Clone() HarnessManifest {
	cp := m
	if m.EnvVars != nil {
		cp.EnvVars = maps.Clone(m.EnvVars)
	}
	if m.ManagedKeys != nil {
		cp.ManagedKeys = slices.Clone(m.ManagedKeys)
	}
	if m.TOMLBlock != nil {
		b := *m.TOMLBlock
		cp.TOMLBlock = &b
	}
	if m.Detect.Bins != nil {
		cp.Detect.Bins = slices.Clone(m.Detect.Bins)
	}
	if m.Detect.Paths != nil {
		cp.Detect.Paths = slices.Clone(m.Detect.Paths)
	}
	if m.Detect.VersionArgs != nil {
		cp.Detect.VersionArgs = slices.Clone(m.Detect.VersionArgs)
	}
	if m.VersionConstraint != nil {
		vc := *m.VersionConstraint
		cp.VersionConstraint = &vc
	}
	return cp
}

// Validate enforces strict schema and security invariants on a HarnessManifest.
func (m HarnessManifest) Validate() error {
	if !idRe.MatchString(m.ID) {
		return &ValidationError{
			ID:      m.ID,
			Field:   "id",
			Message: "must match ^[a-z0-9][a-z0-9-]{0,63}$",
		}
	}
	if strings.TrimSpace(m.DisplayName) == "" {
		return &ValidationError{
			ID:      m.ID,
			Field:   "display_name",
			Message: "must not be empty",
		}
	}
	switch m.Protocol {
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropicMessages, ProtocolGemini:
	default:
		return &ValidationError{
			ID:      m.ID,
			Field:   "protocol",
			Message: fmt.Sprintf("unsupported protocol %q", m.Protocol),
		}
	}
	switch m.ConfigFormat {
	case ConfigFormatJSON, ConfigFormatTOML, ConfigFormatENV, ConfigFormatYAML:
	default:
		return &ValidationError{
			ID:      m.ID,
			Field:   "config_format",
			Message: fmt.Sprintf("unsupported config_format %q", m.ConfigFormat),
		}
	}
	if err := validatePathTemplate(m.ConfigPath, false); err != nil {
		return &ValidationError{
			ID:      m.ID,
			Field:   "config_path",
			Message: err.Error(),
			Err:     ErrPathTraversal,
		}
	}
	if m.KeyFile != "" {
		if err := validatePathTemplate(m.KeyFile, false); err != nil {
			return &ValidationError{
				ID:      m.ID,
				Field:   "key_file",
				Message: err.Error(),
				Err:     ErrPathTraversal,
			}
		}
	}
	for k := range m.EnvVars {
		if !envVarNameRe.MatchString(k) {
			return &ValidationError{
				ID:      m.ID,
				Field:   "env_vars",
				Message: fmt.Sprintf("invalid environment variable name %q", k),
			}
		}
		if isDangerousEnvVar(k) {
			return &ValidationError{
				ID:      m.ID,
				Field:   "env_vars",
				Message: fmt.Sprintf("disallowed dangerous environment variable %q", k),
			}
		}
	}
	for _, key := range m.ManagedKeys {
		if key == "" || strings.IndexFunc(key, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) != -1 {
			return &ValidationError{
				ID:      m.ID,
				Field:   "managed_keys",
				Message: fmt.Sprintf("invalid managed key %q", key),
			}
		}
		if strings.EqualFold(key, "env") {
			return &ValidationError{
				ID:      m.ID,
				Field:   "managed_keys",
				Message: fmt.Sprintf("broad managed key %q is not allowed; specify explicit env.<VAR> keys", key),
			}
		}
		if len(key) >= 4 && strings.EqualFold(key[:4], "env.") {
			varName, _, _ := strings.Cut(key[4:], ".")
			if varName == "" {
				return &ValidationError{
					ID:      m.ID,
					Field:   "managed_keys",
					Message: fmt.Sprintf("invalid managed env key %q; specify explicit env.<VAR>", key),
				}
			}
			if isDangerousEnvVar(varName) {
				return &ValidationError{
					ID:      m.ID,
					Field:   "managed_keys",
					Message: fmt.Sprintf("managed key %q references disallowed dangerous environment variable %q", key, varName),
				}
			}
		}
	}
	if m.TOMLBlock != nil {
		if strings.TrimSpace(m.TOMLBlock.StartMarker) == "" || strings.TrimSpace(m.TOMLBlock.EndMarker) == "" {
			return &ValidationError{
				ID:      m.ID,
				Field:   "toml_block",
				Message: "start_marker and end_marker must not be empty",
			}
		}
		if m.TOMLBlock.StartMarker == m.TOMLBlock.EndMarker {
			return &ValidationError{
				ID:      m.ID,
				Field:   "toml_block",
				Message: "start_marker and end_marker must differ",
			}
		}
		if m.TOMLBlock.Section != "" && (len(m.TOMLBlock.Section) > 128 || !tomlSectionRe.MatchString(m.TOMLBlock.Section)) {
			return &ValidationError{
				ID:      m.ID,
				Field:   "toml_block.section",
				Message: fmt.Sprintf("invalid TOML section %q: must match ^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$", m.TOMLBlock.Section),
			}
		}
	}
	for _, bin := range m.Detect.Bins {
		if !binNameRe.MatchString(bin) {
			return &ValidationError{
				ID:      m.ID,
				Field:   "detect.bins",
				Message: fmt.Sprintf("invalid binary name %q", bin),
			}
		}
	}
	for _, p := range m.Detect.Paths {
		if err := validatePathTemplate(p, true); err != nil {
			return &ValidationError{
				ID:      m.ID,
				Field:   "detect.paths",
				Message: err.Error(),
				Err:     ErrPathTraversal,
			}
		}
	}
	for _, arg := range m.Detect.VersionArgs {
		if arg == "" || strings.ContainsAny(arg, "\x00\r\n;|&$`<>") {
			return &ValidationError{
				ID:      m.ID,
				Field:   "detect.version_args",
				Message: fmt.Sprintf("disallowed characters in version arg %q", arg),
			}
		}
	}
	if m.VersionConstraint != nil && m.VersionConstraint.FallbackMode != "" {
		switch m.VersionConstraint.FallbackMode {
		case "manual_only", "warn":
		default:
			return &ValidationError{
				ID:      m.ID,
				Field:   "version_constraint.fallback_mode",
				Message: fmt.Sprintf("unsupported fallback_mode %q", m.VersionConstraint.FallbackMode),
			}
		}
	}
	if m.DocsURL != "" {
		u, err := url.Parse(m.DocsURL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return &ValidationError{
				ID:      m.ID,
				Field:   "docs_url",
				Message: "must be a valid https URL",
			}
		}
	}
	return nil
}

// ResolveConfigPath safely expands ~ and allowlisted base environment variables
// (HOME, XDG_CONFIG_HOME, DSH_HOME) in m.ConfigPath, rejecting path traversal
// and escapes outside the resolved base directory.
func ResolveConfigPath(m HarnessManifest, env map[string]string) (string, error) {
	if err := validatePathTemplate(m.ConfigPath, false); err != nil {
		return "", fmt.Errorf("%w: %s", ErrPathTraversal, err.Error())
	}

	envKey, rel, ok := splitAnchor(m.ConfigPath, false)
	if !ok {
		return "", fmt.Errorf("%w: config_path must start with ~/, $HOME/, $XDG_CONFIG_HOME/, or $DSH_HOME/", ErrPathTraversal)
	}

	base, err := resolveBaseDir(envKey, env)
	if err != nil {
		return "", err
	}

	resolved := filepath.Clean(filepath.Join(base, rel))
	if err := ensureContained(base, resolved, false); err != nil {
		return "", err
	}

	// Enforce sensitive home target protection whenever HOME is known.
	if homeRaw := env["HOME"]; homeRaw != "" {
		if homeBase, homeErr := validateEnvDir("HOME", homeRaw); homeErr == nil {
			if isSensitiveHomePath(homeBase, resolved) {
				return "", fmt.Errorf("%w: target path %q points to a protected user file or directory", ErrPathTraversal, m.ConfigPath)
			}
		}
	}

	return resolved, nil
}

func validatePathTemplate(raw string, allowBareAnchor bool) error {
	if strings.TrimSpace(raw) == "" {
		return errors.New("path must not be empty")
	}
	if strings.ContainsAny(raw, "\x00\r\n\\") {
		return errors.New("path contains disallowed control or backslash characters")
	}
	envKey, rel, ok := splitAnchor(raw, allowBareAnchor)
	if !ok {
		return errors.New("path must start with an allowlisted base (~, $HOME, $XDG_CONFIG_HOME, or $DSH_HOME)")
	}
	if rel == "" {
		if allowBareAnchor {
			return nil
		}
		return errors.New("path must specify a file inside the base directory")
	}
	if strings.HasPrefix(rel, "/") {
		return errors.New("path must not contain an absolute segment after the base prefix")
	}
	if strings.Contains(rel, "$") {
		return errors.New("environment variables are only allowed as the leading base prefix")
	}
	segs := strings.Split(rel, "/")
	for _, seg := range segs {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("path contains disallowed segment %q", seg)
		}
	}
	if envKey == "HOME" && len(segs) > 0 && slices.Contains(sensitiveHomeTargets, segs[0]) {
		return fmt.Errorf("path targets protected home entry %q", segs[0])
	}
	return nil
}

func splitAnchor(raw string, allowBareAnchor bool) (envKey, rel string, ok bool) {
	for _, a := range allowedPathAnchors {
		if strings.HasPrefix(raw, a.prefix) {
			return a.envKey, strings.TrimPrefix(raw, a.prefix), true
		}
		if allowBareAnchor {
			bare := strings.TrimSuffix(a.prefix, "/")
			if raw == bare {
				return a.envKey, "", true
			}
		}
	}
	return "", "", false
}

func resolveBaseDir(envKey string, env map[string]string) (string, error) {
	switch envKey {
	case "HOME":
		return validateEnvDir("HOME", env["HOME"])
	case "XDG_CONFIG_HOME":
		if v := env["XDG_CONFIG_HOME"]; v != "" {
			return validateEnvDir("XDG_CONFIG_HOME", v)
		}
		home, err := validateEnvDir("HOME", env["HOME"])
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".config"), nil
	case "DSH_HOME":
		if v := env["DSH_HOME"]; v != "" {
			return validateEnvDir("DSH_HOME", v)
		}
		home, err := validateEnvDir("HOME", env["HOME"])
		if err != nil {
			return "", err
		}
		return filepath.Join(home, ".dsh"), nil
	default:
		return "", fmt.Errorf("%w: disallowed environment variable %q", ErrPathTraversal, envKey)
	}
}

func validateEnvDir(name, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: environment variable %s is not set", ErrPathTraversal, name)
	}
	if strings.ContainsAny(raw, "\x00\r\n\\") {
		return "", fmt.Errorf("%w: environment variable %s contains disallowed characters", ErrPathTraversal, name)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == ".." {
			return "", fmt.Errorf("%w: environment variable %s contains '..' segment", ErrPathTraversal, name)
		}
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("%w: environment variable %s must be an absolute path", ErrPathTraversal, name)
	}
	clean := filepath.Clean(raw)
	if clean == "/" {
		return "", fmt.Errorf("%w: environment variable %s must not be filesystem root", ErrPathTraversal, name)
	}
	return clean, nil
}

func ensureContained(base, target string, allowEqual bool) error {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return fmt.Errorf("%w: failed to evaluate relative path: %v", ErrPathTraversal, err)
	}
	if rel == "." {
		if allowEqual {
			return nil
		}
		return fmt.Errorf("%w: target resolves to base directory itself", ErrPathTraversal)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: resolved path escapes base directory", ErrPathTraversal)
	}
	return nil
}

func isSensitiveHomePath(homeBase, target string) bool {
	rel, err := filepath.Rel(homeBase, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return slices.Contains(sensitiveHomeTargets, first)
}

func isDangerousEnvVar(name string) bool {
	_, blocked := dangerousEnvVars[strings.ToUpper(strings.TrimSpace(name))]
	return blocked
}
