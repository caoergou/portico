package clientcfg

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/caoergou/tollarch/internal/manifest"
)

var (
	// ErrUnknownHarness is returned when a requested harness ID is not present in the registry.
	ErrUnknownHarness = errors.New("unknown harness id")
	// ErrEditedSinceSetup is returned when a restore would lose later changes.
	ErrEditedSinceSetup = errors.New("changes made after the first setup would be lost")
	// ErrUnsupportedClient is returned when GenerateClientSnippet is called with an unknown client ID.
	ErrUnsupportedClient = errors.New("unsupported non-coding client")
)

// UnrecordedError is returned when a restore can lose changes that only this
// backup still has.
type UnrecordedError struct{ Backup string }

func (e UnrecordedError) Error() string {
	return "an older version did not record what it wrote: " + e.Backup
}

var sensitiveHomeEntries = []string{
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

// SyncOptions configures an end-to-end harness configuration sync.
type SyncOptions struct {
	BaseURL string
	APIKey  string
	Model   string
	// Models are the other names a client with a model list can switch to.
	Models           []string
	HomeDir          string
	XDGConfigHome    string
	DSHHome          string
	BackupRoot       string
	ExtraManifestDir string
	HarnessIDs       []string
	DryRun           bool
	Force            bool
}

// HarnessSyncResult reports the planned or applied sync outcome for one harness.
// It intentionally excludes raw file contents and always redacts secrets from Preview and Warning.
type HarnessSyncResult struct {
	HarnessID   string `json:"harness_id"`
	DisplayName string `json:"display_name"`
	Protocol    string `json:"protocol"`
	Format      string `json:"format"`
	TargetPath  string `json:"target_path"`
	Existed     bool   `json:"existed"`
	Changed     bool   `json:"changed"`
	Applied     bool   `json:"applied"`
	DryRun      bool   `json:"dry_run"`
	Preview     string `json:"preview,omitempty"`
	BackupPath  string `json:"backup_path,omitempty"`
	SnapshotID  string `json:"snapshot_id,omitempty"`
	Warning     string `json:"warning,omitempty"`
	Source      string `json:"source,omitempty"`
}

// SyncReport summarizes a SyncAll run across all targeted harnesses.
type SyncReport struct {
	DryRun     bool                `json:"dry_run"`
	BackupRoot string              `json:"backup_root,omitempty"`
	Results    []HarnessSyncResult `json:"results"`
}

// SyncOrchestrator coordinates manifest loading, safe path resolution,
// config payload generation, redacted planning, and atomic writes with backups.
type SyncOrchestrator struct {
	registry *manifest.Registry
}

// NewSyncOrchestrator creates a SyncOrchestrator. If reg is nil, a fresh
// registry preloaded with all built-in harnesses is created.
func NewSyncOrchestrator(reg *manifest.Registry) *SyncOrchestrator {
	if reg == nil {
		reg = manifest.NewRegistry()
	}
	return &SyncOrchestrator{registry: reg}
}

// SyncAll loads built-in harnesses (plus any ExtraManifestDir manifests) and
// runs an end-to-end plan/apply sync using a fresh SyncOrchestrator.
func SyncAll(opts SyncOptions) (SyncReport, error) {
	return NewSyncOrchestrator(nil).SyncAll(opts)
}

// SyncAll executes a deterministic, idempotent sync across all selected harnesses.
// When opts.DryRun is true, strictly zero disk writes occur.
func (o *SyncOrchestrator) SyncAll(opts SyncOptions) (SyncReport, error) {
	baseURL, err := validateBaseURL(opts.BaseURL)
	if err != nil {
		return SyncReport{}, sanitizeError(err, opts.APIKey)
	}
	apiKey, err := validateAPIKey(opts.APIKey)
	if err != nil {
		return SyncReport{}, sanitizeError(err, opts.APIKey)
	}
	model, err := normalizeModel(opts.Model)
	if err != nil {
		return SyncReport{}, sanitizeError(err, apiKey)
	}

	reg := o.registry
	if reg == nil {
		reg = manifest.NewRegistry()
	}
	if strings.TrimSpace(opts.ExtraManifestDir) != "" {
		// Clone into a fresh registry when loading per-call ExtraManifestDir so
		// repeated calls on the same orchestrator do not leak state across dirs.
		merged := manifest.NewRegistry()
		for _, existing := range reg.List() {
			if rErr := merged.Register(existing); rErr != nil {
				return SyncReport{}, sanitizeError(rErr, apiKey)
			}
		}
		if err := merged.LoadDir(opts.ExtraManifestDir); err != nil {
			return SyncReport{}, sanitizeError(err, apiKey)
		}
		reg = merged
	}

	harnesses, err := selectHarnesses(reg, opts.HarnessIDs)
	if err != nil {
		return SyncReport{}, sanitizeError(err, apiKey)
	}

	env, homeDir, err := resolveSyncEnv(opts)
	if err != nil {
		return SyncReport{}, sanitizeError(err, apiKey)
	}

	backupRoot := strings.TrimSpace(opts.BackupRoot)
	if backupRoot == "" && !opts.DryRun {
		xdg := env["XDG_CONFIG_HOME"]
		if xdg == "" {
			xdg = filepath.Join(homeDir, ".config")
		}
		backupRoot = filepath.Join(xdg, "tollarch", "backups")
	}

	// One entry per file: a client can keep its key in a second one.
	type preparedSync struct {
		manifest  manifest.HarnessManifest
		applyOpts ApplyOptions
		plan      ChangePlan
		obsolete  string
	}

	prepared := make([]preparedSync, 0, len(harnesses))
	for _, m := range harnesses {
		targets, err := harnessTargets(m, env)
		if err != nil {
			return SyncReport{}, sanitizeError(fmt.Errorf("harness %q: %w", m.ID, err), apiKey)
		}
		applyOpts, err := buildApplyOptions(m, targets.config, backupRoot, baseURL, apiKey, model, opts.Models, env, opts.DryRun, opts.Force)
		if err != nil {
			return SyncReport{}, sanitizeError(fmt.Errorf("harness %q: %w", m.ID, err), apiKey)
		}
		files := []ApplyOptions{applyOpts}
		if targets.key != "" {
			files = append(files, ApplyOptions{
				TargetPath: targets.key, BackupRoot: backupRoot, DryRun: opts.DryRun, Force: opts.Force,
				Format: FormatENVManagedBlock, ManagedTOML: buildManagedENV(m, baseURL, apiKey, model, env), HasCredentials: true,
			})
		}
		for i, file := range files {
			plan, err := Plan(file)
			if err != nil {
				return SyncReport{}, sanitizeError(fmt.Errorf("harness %q: %w", m.ID, err), apiKey)
			}
			item := preparedSync{manifest: m, applyOpts: file, plan: plan}
			if i == 0 {
				item.obsolete = targets.obsolete
			}
			prepared = append(prepared, item)
		}
	}

	report := SyncReport{
		DryRun:     opts.DryRun,
		BackupRoot: backupRoot,
		Results:    make([]HarnessSyncResult, 0, len(prepared)),
	}

	for _, item := range prepared {
		var warning string
		if item.manifest.VersionConstraint != nil && strings.TrimSpace(item.manifest.VersionConstraint.Notes) != "" {
			warning = sanitizeSecret(item.manifest.VersionConstraint.Notes, apiKey)
		}

		if opts.DryRun {
			preview, err := managedContent(item.applyOpts)
			if err != nil {
				return SyncReport{}, sanitizeError(fmt.Errorf("harness %q: %w", item.manifest.ID, err), apiKey)
			}
			report.Results = append(report.Results, HarnessSyncResult{
				HarnessID:   item.manifest.ID,
				DisplayName: item.manifest.DisplayName,
				Protocol:    string(item.manifest.Protocol),
				Format:      string(item.manifest.ConfigFormat),
				TargetPath:  item.plan.TargetPath,
				Existed:     item.plan.Existed,
				Changed:     item.plan.Changed,
				Applied:     false,
				DryRun:      true,
				Preview:     sanitizeSecret(preview, apiKey),
				Warning:     warning,
				Source:      item.manifest.Source,
			})
			continue
		}

		if item.obsolete != "" {
			if _, err := Restore(backupRoot, item.obsolete); err != nil && !errors.Is(err, ErrBackupNotFound) {
				return report, sanitizeError(fmt.Errorf("harness %q: %w", item.manifest.ID, err), apiKey)
			}
		}
		res, err := Apply(item.applyOpts)
		if err != nil {
			return report, sanitizeError(fmt.Errorf("harness %q: %w", item.manifest.ID, err), apiKey)
		}
		report.Results = append(report.Results, HarnessSyncResult{
			HarnessID:   item.manifest.ID,
			DisplayName: item.manifest.DisplayName,
			Protocol:    string(item.manifest.Protocol),
			Format:      string(item.manifest.ConfigFormat),
			TargetPath:  res.Plan.TargetPath,
			Existed:     res.Plan.Existed,
			Changed:     res.Plan.Changed,
			Applied:     res.Applied,
			DryRun:      false,
			BackupPath:  res.BackupPath,
			SnapshotID:  res.SnapshotID,
			Warning:     warning,
			Source:      item.manifest.Source,
		})
	}

	return report, nil
}

// managedContent is what tollarch writes, and nothing else of the file. The file
// can hold keys of other programs, and an assistant repeats the preview in its chat.
func managedContent(opts ApplyOptions) (string, error) {
	if opts.Format != FormatJSON {
		return normalizeManagedBody(opts.ManagedTOML), nil
	}
	raw, err := MergeJSON(nil, opts.ManagedJSON)
	return strings.TrimSuffix(string(raw), "\n"), err
}

// obsoleteFiles were written by older versions and are read by no client.
var obsoleteFiles = map[string]string{"dsh": "$DSH_HOME/profiles/tollarch.json"}

// targetFiles are the files of one harness. Only config is always set.
type targetFiles struct{ config, key, obsolete string }

func harnessTargets(m manifest.HarnessManifest, env map[string]string) (targetFiles, error) {
	var out targetFiles
	for _, file := range []struct {
		template string
		path     *string
	}{{m.ConfigPath, &out.config}, {m.KeyFile, &out.key}, {obsoleteFiles[m.ID], &out.obsolete}} {
		if file.template == "" {
			continue
		}
		m.ConfigPath = file.template
		path, err := resolveSafeTargetPath(m, env)
		if err != nil {
			return targetFiles{}, err
		}
		*file.path = path
	}
	return out, nil
}

// openHarnessBackups lists the backups of each file of a harness, by path.
func openHarnessBackups(opts SyncOptions, id string) (paths []string, backups map[string][]backupRef, err error) {
	m, ok := manifest.NewRegistry().Get(id)
	if !ok {
		return nil, nil, fmt.Errorf("%w: %q", ErrUnknownHarness, id)
	}
	env, _, err := resolveSyncEnv(opts)
	if err != nil {
		return nil, nil, err
	}
	targets, err := harnessTargets(m, env)
	if err != nil {
		return nil, nil, err
	}
	backups = map[string][]backupRef{}
	for _, path := range []string{targets.config, targets.key, targets.obsolete} {
		if path == "" {
			continue
		}
		refs, err := openBackups(opts.BackupRoot, path)
		if errors.Is(err, ErrBackupNotFound) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		paths = append(paths, path)
		backups[path] = refs
	}
	if len(paths) == 0 {
		return nil, nil, ErrBackupNotFound
	}
	return paths, backups, nil
}

// HasBackup reports whether RestoreHarness has something to restore, or a
// backup that it cannot read and has to report.
func HasBackup(opts SyncOptions, id string) bool {
	_, _, err := openHarnessBackups(opts, id)
	return !errors.Is(err, ErrBackupNotFound)
}

// RestoreHarness returns every file of a harness to its state before the first
// setup. It reads no settings, so it also works on a file the client refuses.
func RestoreHarness(opts SyncOptions, id string) ([]RestoreResult, error) {
	paths, backups, err := openHarnessBackups(opts, id)
	if err != nil {
		return nil, err
	}
	for _, path := range paths {
		if ref := originalOf(backups[path]); ref.entry().Existed {
			if _, err := readBackup(ref.dir, ref.entry()); err != nil {
				return nil, err
			}
		}
		if !opts.Force {
			if err := checkEdited(backups[path], path); err != nil {
				return nil, err
			}
		}
	}
	var results []RestoreResult
	for _, path := range paths {
		res, err := Restore(opts.BackupRoot, path)
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// ClientSnippet holds a read-only, secret-redacted configuration snippet and
// manual setup instructions for non-coding GUI or web clients.
type ClientSnippet struct {
	ClientID     string            `json:"client_id"`
	DisplayName  string            `json:"display_name"`
	Protocol     string            `json:"protocol"`
	BaseURL      string            `json:"base_url"`
	Model        string            `json:"model"`
	RedactedKey  string            `json:"redacted_key"`
	Format       string            `json:"format"`
	Snippet      string            `json:"snippet"`
	Fields       map[string]string `json:"fields,omitempty"`
	Instructions []string          `json:"instructions"`
	ReadOnly     bool              `json:"read_only"`
}

// SupportedNonCodingClients returns the sorted list of client IDs supported by GenerateClientSnippet.
func SupportedNonCodingClients() []string {
	return []string{"cherry-studio", "cursor", "dify", "open-webui"}
}

// GenerateClientSnippet builds a read-only, redacted configuration snippet and
// setup instructions for non-coding clients (cherry-studio, cursor, open-webui, dify).
// It never writes to disk and never includes plaintext API keys in its output or errors.
func GenerateClientSnippet(clientID, baseURL, apiKey, model string) (ClientSnippet, error) {
	normalizedID := strings.ToLower(strings.TrimSpace(clientID))
	cleanBase, err := validateBaseURL(baseURL)
	if err != nil {
		return ClientSnippet{}, sanitizeError(err, apiKey)
	}
	cleanModel, err := normalizeModel(model)
	if err != nil {
		return ClientSnippet{}, sanitizeError(err, apiKey)
	}
	if strings.ContainsAny(apiKey, "\x00\r\n") {
		return ClientSnippet{}, fmt.Errorf("%w: api key contains disallowed control characters", ErrInvalidOptions)
	}

	redactedKey := maskAPIKey(apiKey)
	openAIBase := endpointForProtocol(cleanBase, manifest.ProtocolOpenAIChat)

	var out ClientSnippet
	switch normalizedID {
	case "cherry-studio":
		snippetBytes, err := MergeJSON(nil, map[string]any{
			"name":    "Tollarch",
			"type":    "openai",
			"apiHost": openAIBase,
			"apiKey":  redactedKey,
			"models":  []string{cleanModel},
		})
		if err != nil {
			return ClientSnippet{}, sanitizeError(err, apiKey)
		}
		out = ClientSnippet{
			ClientID:    "cherry-studio",
			DisplayName: "Cherry Studio",
			Protocol:    string(manifest.ProtocolOpenAIChat),
			BaseURL:     openAIBase,
			Model:       cleanModel,
			RedactedKey: redactedKey,
			Format:      "json",
			Snippet:     string(snippetBytes),
			Fields: map[string]string{
				"API Host": openAIBase,
				"API Key":  redactedKey,
				"Model ID": cleanModel,
			},
			Instructions: []string{
				"Open Cherry Studio Settings -> Model Provider -> Add Custom Provider (OpenAI-compatible).",
				fmt.Sprintf("Set API Host to %s and paste your Tollarch API key (redacted above as %s).", openAIBase, redactedKey),
				fmt.Sprintf("Add model %q and click Check to verify connectivity.", cleanModel),
			},
			ReadOnly: true,
		}

	case "cursor":
		snippetBytes, err := MergeJSON(nil, map[string]any{
			"overrideOpenAIBaseURL": openAIBase,
			"openAIKey":             redactedKey,
			"model":                 cleanModel,
		})
		if err != nil {
			return ClientSnippet{}, sanitizeError(err, apiKey)
		}
		out = ClientSnippet{
			ClientID:    "cursor",
			DisplayName: "Cursor",
			Protocol:    string(manifest.ProtocolOpenAIChat),
			BaseURL:     openAIBase,
			Model:       cleanModel,
			RedactedKey: redactedKey,
			Format:      "json",
			Snippet:     string(snippetBytes),
			Fields: map[string]string{
				"Override OpenAI Base URL": openAIBase,
				"OpenAI API Key":           redactedKey,
				"Custom Model":             cleanModel,
			},
			Instructions: []string{
				"Open Cursor Settings -> Models -> OpenAI API Key.",
				fmt.Sprintf("Enable Override OpenAI Base URL, enter %s, and paste your Tollarch API key (redacted above as %s).", openAIBase, redactedKey),
				fmt.Sprintf("Add custom model %q and click Verify.", cleanModel),
			},
			ReadOnly: true,
		}

	case "open-webui":
		snippet := fmt.Sprintf("OPENAI_API_BASE_URL=%s\nOPENAI_API_KEY=%s\nDEFAULT_MODELS=%s\n", openAIBase, redactedKey, cleanModel)
		out = ClientSnippet{
			ClientID:    "open-webui",
			DisplayName: "Open WebUI",
			Protocol:    string(manifest.ProtocolOpenAIChat),
			BaseURL:     openAIBase,
			Model:       cleanModel,
			RedactedKey: redactedKey,
			Format:      "env",
			Snippet:     snippet,
			Fields: map[string]string{
				"OPENAI_API_BASE_URL": openAIBase,
				"OPENAI_API_KEY":      redactedKey,
				"DEFAULT_MODELS":      cleanModel,
			},
			Instructions: []string{
				"Open Open WebUI Admin Panel -> Settings -> Connections -> OpenAI API (or configure the environment variables above).",
				fmt.Sprintf("Set the API Base URL to %s and paste your Tollarch API key (redacted above as %s).", openAIBase, redactedKey),
				fmt.Sprintf("Save and select %q in the model selector.", cleanModel),
			},
			ReadOnly: true,
		}

	case "dify":
		snippetBytes, err := MergeJSON(nil, map[string]any{
			"provider":     "openai_api_compatible",
			"endpoint_url": openAIBase,
			"api_key":      redactedKey,
			"model_name":   cleanModel,
			"mode":         "chat",
		})
		if err != nil {
			return ClientSnippet{}, sanitizeError(err, apiKey)
		}
		out = ClientSnippet{
			ClientID:    "dify",
			DisplayName: "Dify",
			Protocol:    string(manifest.ProtocolOpenAIChat),
			BaseURL:     openAIBase,
			Model:       cleanModel,
			RedactedKey: redactedKey,
			Format:      "json",
			Snippet:     string(snippetBytes),
			Fields: map[string]string{
				"Model Provider":   "OpenAI-API-compatible",
				"API endpoint URL": openAIBase,
				"API Key":          redactedKey,
				"Model Name":       cleanModel,
			},
			Instructions: []string{
				"Open Dify Settings -> Model Provider -> OpenAI-API-compatible -> Add Model.",
				fmt.Sprintf("Set API endpoint URL to %s and paste your Tollarch API key (redacted above as %s).", openAIBase, redactedKey),
				fmt.Sprintf("Enter Model Name %q, choose Chat mode, and click Save.", cleanModel),
			},
			ReadOnly: true,
		}

	default:
		return ClientSnippet{}, fmt.Errorf("%w: %q (supported: %s)", ErrUnsupportedClient, clientID, strings.Join(SupportedNonCodingClients(), ", "))
	}

	return sanitizeClientSnippet(out, apiKey), nil
}

func sanitizeClientSnippet(s ClientSnippet, apiKey string) ClientSnippet {
	s.BaseURL = sanitizeSecret(s.BaseURL, apiKey)
	s.Model = sanitizeSecret(s.Model, apiKey)
	s.RedactedKey = sanitizeSecret(s.RedactedKey, apiKey)
	s.Snippet = sanitizeSecret(s.Snippet, apiKey)
	if s.Fields != nil {
		cleanFields := make(map[string]string, len(s.Fields))
		for k, v := range s.Fields {
			cleanFields[k] = sanitizeSecret(v, apiKey)
		}
		s.Fields = cleanFields
	}
	if len(s.Instructions) > 0 {
		cleanInst := make([]string, len(s.Instructions))
		for i, line := range s.Instructions {
			cleanInst[i] = sanitizeSecret(line, apiKey)
		}
		s.Instructions = cleanInst
	}
	return s
}

func validateBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: base URL is required", ErrInvalidOptions)
	}
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: base URL contains disallowed control characters", ErrInvalidOptions)
	}
	u, err := url.Parse(trimmed)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("%w: base URL must be a valid http or https URL", ErrInvalidOptions)
	}
	return strings.TrimRight(trimmed, "/"), nil
}

func validateAPIKey(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("%w: api key is required", ErrInvalidOptions)
	}
	if strings.ContainsAny(raw, "\x00\r\n") {
		return "", fmt.Errorf("%w: api key contains disallowed control characters", ErrInvalidOptions)
	}
	return raw, nil
}

func normalizeModel(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", fmt.Errorf("%w: model contains disallowed control characters", ErrInvalidOptions)
	}
	if trimmed == "" {
		return "", fmt.Errorf("%w: model is required", ErrInvalidOptions)
	}
	return trimmed, nil
}

func selectHarnesses(reg *manifest.Registry, ids []string) ([]manifest.HarnessManifest, error) {
	if len(ids) == 0 {
		return reg.List(), nil
	}
	seen := make(map[string]struct{}, len(ids))
	out := make([]manifest.HarnessManifest, 0, len(ids))
	for _, rawID := range ids {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		m, ok := reg.Get(id)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrUnknownHarness, id)
		}
		seen[id] = struct{}{}
		out = append(out, m)
	}
	if len(out) == 0 {
		return reg.List(), nil
	}
	return out, nil
}

func resolveSyncEnv(opts SyncOptions) (map[string]string, string, error) {
	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(h) == "" {
			return nil, "", fmt.Errorf("%w: home directory is required", ErrInvalidOptions)
		}
		home = h
	}
	homeAbs, err := filepath.Abs(filepath.Clean(home))
	if err != nil {
		return nil, "", fmt.Errorf("resolve home dir: %w", err)
	}

	env := map[string]string{
		"HOME": homeAbs,
	}
	if xdg := strings.TrimSpace(opts.XDGConfigHome); xdg != "" {
		env["XDG_CONFIG_HOME"] = xdg
	}
	if dsh := strings.TrimSpace(opts.DSHHome); dsh != "" {
		env["DSH_HOME"] = dsh
	}
	return env, homeAbs, nil
}

func resolveSafeTargetPath(m manifest.HarnessManifest, env map[string]string) (string, error) {
	resolved, err := manifest.ResolveConfigPath(m, env)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrPathTraversal, err)
	}
	baseDir, err := anchorBaseDirForManifest(m.ConfigPath, env)
	if err != nil {
		return "", err
	}
	if err := verifyNoSymlinkEscape(baseDir, resolved, env["HOME"]); err != nil {
		return "", err
	}
	return resolved, nil
}

func anchorBaseDirForManifest(configPath string, env map[string]string) (string, error) {
	switch {
	case strings.HasPrefix(configPath, "~/"),
		strings.HasPrefix(configPath, "$HOME/"),
		strings.HasPrefix(configPath, "${HOME}/"):
		return filepath.Clean(env["HOME"]), nil
	case strings.HasPrefix(configPath, "$XDG_CONFIG_HOME/"),
		strings.HasPrefix(configPath, "${XDG_CONFIG_HOME}/"):
		if v := env["XDG_CONFIG_HOME"]; v != "" {
			return filepath.Clean(v), nil
		}
		return filepath.Join(filepath.Clean(env["HOME"]), ".config"), nil
	case strings.HasPrefix(configPath, "$DSH_HOME/"),
		strings.HasPrefix(configPath, "${DSH_HOME}/"):
		if v := env["DSH_HOME"]; v != "" {
			return filepath.Clean(v), nil
		}
		return filepath.Join(filepath.Clean(env["HOME"]), ".dsh"), nil
	default:
		return "", fmt.Errorf("%w: unsupported path anchor in %q", ErrPathTraversal, configPath)
	}
}

// verifyNoSymlinkEscape walks every existing path component from baseDir down to
// targetPath and rejects any symlink that resolves outside baseDir or into a
// sensitive user directory/file under HOME.
func verifyNoSymlinkEscape(baseDir, targetPath, homeDir string) error {
	baseReal, err := resolveExistingRealPath(baseDir)
	if err != nil {
		return fmt.Errorf("%w: resolve base directory: %v", ErrPathTraversal, err)
	}
	var homeReal string
	if homeDir != "" {
		if hr, hErr := resolveExistingRealPath(homeDir); hErr == nil {
			homeReal = hr
		}
	}
	if homeReal != "" && isSensitivePathUnderHome(homeReal, baseReal) {
		return fmt.Errorf("%w: base directory %q resolves to protected home entry", ErrPathTraversal, baseDir)
	}

	rel, err := filepath.Rel(baseDir, targetPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: target %q escapes %q", ErrPathTraversal, targetPath, baseDir)
	}

	segs := strings.Split(filepath.ToSlash(rel), "/")
	cur := baseDir
	for _, seg := range segs {
		cur = filepath.Join(cur, seg)
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				break
			}
			return fmt.Errorf("inspect target path %q: %w", cur, lErr)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			realCur, sErr := filepath.EvalSymlinks(cur)
			if sErr != nil {
				return fmt.Errorf("%w: dangling or unreadable symlink %q", ErrPathTraversal, cur)
			}
			if !isWithinDir(baseReal, realCur) {
				return fmt.Errorf("%w: symlink %q resolves outside %q", ErrPathTraversal, cur, baseDir)
			}
			if homeReal != "" && isSensitivePathUnderHome(homeReal, realCur) {
				return fmt.Errorf("%w: symlink %q targets protected home entry", ErrPathTraversal, cur)
			}
		}
	}
	return nil
}

func resolveExistingRealPath(p string) (string, error) {
	clean, err := filepath.Abs(filepath.Clean(p))
	if err != nil {
		return "", err
	}
	if realPath, err := filepath.EvalSymlinks(clean); err == nil {
		return realPath, nil
	}
	// Walk upward until we find an existing ancestor, resolve its symlinks,
	// then re-append the non-existent suffix.
	var suffix []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean, nil
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if realAnc, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{realAnc}, suffix...)
			return filepath.Join(parts...), nil
		}
	}
}

func isSensitivePathUnderHome(homeBase, target string) bool {
	rel, err := filepath.Rel(homeBase, target)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	first, _, _ := strings.Cut(filepath.ToSlash(rel), "/")
	return slices.Contains(sensitiveHomeEntries, first)
}

func buildApplyOptions(
	m manifest.HarnessManifest,
	targetPath, backupRoot, baseURL, apiKey, model string,
	models []string,
	env map[string]string,
	dryRun, force bool,
) (ApplyOptions, error) {
	opts := ApplyOptions{
		TargetPath: targetPath,
		BackupRoot: backupRoot,
		DryRun:     dryRun,
		Force:      force,
	}

	switch m.ConfigFormat {
	case manifest.ConfigFormatJSON:
		managed, hasCreds := buildManagedJSON(m, baseURL, apiKey, model, models, env)
		opts.Format = FormatJSON
		opts.ManagedJSON = managed
		opts.HasCredentials = hasCreds
		if m.ID == "gemini-cli" {
			opts.PruneJSON = pruneGeminiEnv
		}
	case manifest.ConfigFormatTOML:
		opts.Format = FormatTOMLManagedBlock
		managedTOML, err := buildManagedTOML(m, baseURL, model)
		if err != nil {
			return ApplyOptions{}, err
		}
		opts.ManagedTOML = managedTOML
		opts.HasCredentials = false
	case manifest.ConfigFormatYAML:
		if m.ID != "dsh" {
			return ApplyOptions{}, fmt.Errorf("%w: tollarch has no YAML settings for %q", ErrInvalidOptions, m.ID)
		}
		opts.Format = FormatYAMLManagedBlock
		opts.ManagedTOML = dshPatch(endpointForProtocol(baseURL, m.Protocol), model, modelList(model, models))
	case manifest.ConfigFormatENV:
		opts.Format = FormatENVManagedBlock
		opts.ManagedTOML = buildManagedENV(m, baseURL, apiKey, model, env)
		opts.HasCredentials = true
	default:
		return ApplyOptions{}, fmt.Errorf("%w: unsupported manifest config format %q", ErrInvalidOptions, m.ConfigFormat)
	}
	return opts, nil
}

func buildManagedJSON(
	m manifest.HarnessManifest,
	baseURL, apiKey, model string,
	models []string,
	env map[string]string,
) (map[string]any, bool) {
	endpoint := endpointForProtocol(baseURL, m.Protocol)

	switch m.ID {
	case "claude-code":
		return map[string]any{
			"env": map[string]any{
				"ANTHROPIC_BASE_URL":             endpoint,
				"ANTHROPIC_AUTH_TOKEN":           apiKey,
				"ANTHROPIC_MODEL":                model,
				"ANTHROPIC_DEFAULT_OPUS_MODEL":   model,
				"ANTHROPIC_DEFAULT_SONNET_MODEL": model,
				"ANTHROPIC_DEFAULT_HAIKU_MODEL":  model,
				"CLAUDE_CODE_SUBAGENT_MODEL":     model,
			},
		}, true

	case "opencode":
		names := map[string]any{}
		for _, id := range modelList(model, models) {
			names[id] = map[string]any{"name": id}
		}
		return map[string]any{
			"$schema": "https://opencode.ai/config.json",
			"model":   "tollarch/" + model,
			"provider": map[string]any{
				"tollarch": map[string]any{
					"name": "Tollarch",
					"npm":  "@ai-sdk/openai-compatible",
					"options": map[string]any{
						"baseURL": endpoint,
						"apiKey":  apiKey,
					},
					"models": names,
				},
			},
		}, true

	case "pi":
		var list []any
		for _, id := range modelList(model, models) {
			list = append(list, map[string]any{"id": id, "name": id})
		}
		return map[string]any{
			"providers": map[string]any{
				"tollarch": map[string]any{
					"baseUrl": endpoint,
					"api":     "openai-responses",
					"apiKey":  apiKey,
					"models":  list,
				},
			},
		}, true

	case "gemini-cli":
		return geminiSettings(model), false
	}

	// Generic declarative JSON builder for external harnesses.d/*.yaml manifests.
	root := map[string]any{}
	providerPayload := map[string]any{
		"base_url": endpoint,
		"api_key":  apiKey,
		"protocol": string(m.Protocol),
		"model":    model,
	}

	var providerPath string
	hasEnvManagedKey := false
	for _, key := range m.ManagedKeys {
		if strings.HasPrefix(key, "env.") {
			hasEnvManagedKey = true
			continue
		}
		if providerPath == "" {
			providerPath = key
		}
	}

	if providerPath != "" {
		setNestedPath(root, providerPath, providerPayload)
	}
	if len(m.EnvVars) > 0 && (hasEnvManagedKey || providerPath == "") {
		envObj := make(map[string]any, len(m.EnvVars))
		for k, tmpl := range m.EnvVars {
			envObj[k] = expandTemplateValue(tmpl, endpoint, apiKey, model, env)
		}
		root["env"] = envObj
	}
	if len(root) == 0 {
		root["providers"] = map[string]any{
			"tollarch": providerPayload,
		}
	}
	return root, true
}

func isValidTOMLSection(section string) bool {
	if section == "" {
		return false
	}
	for i := 0; i < len(section); i++ {
		c := section[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func buildManagedTOML(m manifest.HarnessManifest, baseURL, model string) (string, error) {
	endpoint := endpointForProtocol(baseURL, m.Protocol)
	section := "model_providers.tollarch"
	if m.TOMLBlock != nil && strings.TrimSpace(m.TOMLBlock.Section) != "" {
		section = strings.TrimSpace(m.TOMLBlock.Section)
		if !isValidTOMLSection(section) {
			return "", fmt.Errorf("%w: invalid TOML section %q", ErrInvalidOptions, section)
		}
	}
	return fmt.Sprintf(`model = %s
model_provider = "tollarch"

[%s]
name = "Tollarch"
base_url = %s
env_key = "TOLLARCH_API_KEY"
wire_api = %s`,
		quoted(model),
		section,
		quoted(endpoint),
		quoted(wireAPIForProtocol(m.Protocol)),
	), nil
}

func buildManagedENV(
	m manifest.HarnessManifest,
	baseURL, apiKey, model string,
	env map[string]string,
) string {
	endpoint := endpointForProtocol(baseURL, m.Protocol)
	kv := make(map[string]string, len(m.EnvVars)+3)
	for k, tmpl := range m.EnvVars {
		kv[k] = expandTemplateValue(tmpl, endpoint, apiKey, model, env)
	}
	if len(kv) == 0 {
		kv["TOLLARCH_BASE_URL"] = endpoint
		kv["TOLLARCH_API_KEY"] = apiKey
		kv["TOLLARCH_MODEL"] = model
	}

	keys := make([]string, 0, len(kv))
	for k := range kv {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s=%s", k, quoted(kv[k]))
	}
	return b.String()
}

func expandTemplateValue(tmpl, baseURL, apiKey, model string, env map[string]string) string {
	dshHome := env["DSH_HOME"]
	if dshHome == "" && env["HOME"] != "" {
		dshHome = filepath.Join(env["HOME"], ".dsh")
	}
	replacer := strings.NewReplacer(
		"{{base_url}}", baseURL,
		"{{api_key}}", apiKey,
		"{{model}}", model,
		"{{model_opus}}", model,
		"{{model_sonnet}}", model,
		"{{model_haiku}}", model,
		"{{dsh_home}}", dshHome,
	)
	return replacer.Replace(tmpl)
}

func setNestedPath(root map[string]any, dottedPath string, val any) {
	parts := strings.Split(dottedPath, ".")
	cur := root
	for i := 0; i < len(parts)-1; i++ {
		seg := parts[i]
		next, ok := cur[seg].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[seg] = next
		}
		cur = next
	}
	cur[parts[len(parts)-1]] = val
}

func endpointForProtocol(baseURL string, proto manifest.Protocol) string {
	root := strings.TrimRight(baseURL, "/")
	rootNoV1 := strings.TrimSuffix(root, "/v1")
	switch proto {
	case manifest.ProtocolAnthropicMessages, manifest.ProtocolGemini:
		return rootNoV1
	case manifest.ProtocolOpenAIChat, manifest.ProtocolOpenAIResponses:
		return rootNoV1 + "/v1"
	default:
		return root
	}
}

func wireAPIForProtocol(proto manifest.Protocol) string {
	switch proto {
	case manifest.ProtocolOpenAIResponses:
		return "responses"
	case manifest.ProtocolOpenAIChat:
		return "chat_completions"
	case manifest.ProtocolAnthropicMessages:
		return "anthropic_messages"
	case manifest.ProtocolGemini:
		return "gemini"
	default:
		return string(proto)
	}
}

func maskAPIKey(apiKey string) string {
	trimmed := strings.TrimSpace(apiKey)
	if trimmed == "" {
		return "<TOLLARCH_API_KEY>"
	}
	switch {
	case strings.HasPrefix(trimmed, "tla_"), strings.HasPrefix(trimmed, "ptc_"):
		return "tla_****"
	case strings.HasPrefix(trimmed, "sk-"):
		return "sk-****"
	default:
		return "****"
	}
}

func sanitizeSecret(s, apiKey string) string {
	out := RedactSecrets(s)
	if apiKey != "" {
		masked := maskAPIKey(apiKey)
		out = strings.ReplaceAll(out, apiKey, masked)
		if q := quoted(apiKey); len(q) >= 2 {
			escaped := q[1 : len(q)-1]
			if escaped != "" && escaped != apiKey {
				out = strings.ReplaceAll(out, escaped, masked)
			}
		}
	}
	return out
}

type redactedError struct {
	msg   string
	cause error
}

func (e *redactedError) Error() string { return e.msg }
func (e *redactedError) Unwrap() error { return e.cause }

func sanitizeError(err error, apiKey string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	clean := sanitizeSecret(msg, apiKey)
	if clean == msg {
		return err
	}
	return &redactedError{msg: clean, cause: err}
}
