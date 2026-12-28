// Command portico is the lasting member CLI for Portico.
//
//	portico login            sign in with a browser link and save a personal key
//	portico setup [client]   set up or update a client (reuses stored personal key after first run)
//	portico reset [client]   restore client settings and remove stored key when no clients remain
//	portico status           show account, gateway, spending limits, what stops you first, and default model
//	portico usage            show this month's bill and recent requests in the display currency
//	portico models           list fixed model names and available models with status and prices
//	portico update           verify SHA-256 and update portico from the configured gateway
//	portico version          print portico CLI version
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/clientcfg"
)

// Version is injected at build time via -ldflags "-X main.Version=...".
var Version = "dev"

var (
	codePattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{43}$`)
	keyPattern   = regexp.MustCompile(`^ptc_[A-Za-z0-9_-]+$`)
	modelPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,254}$`)
	hostCleanRe  = regexp.MustCompile(`[^A-Za-z0-9.-]`)
	backupRe     = regexp.MustCompile(`^\.portico-backup-\d+$`)
	tomlHeaderRe = regexp.MustCompile(`^\[\s*([\w.-]+)\s*\]\s*(?:#.*)?$`)
	tomlAssignRe = regexp.MustCompile(`^(\s*)([\w.-]+)(\s*=\s*)("(?:[^"\\]|\\.)*"|'[^']*'|\[(?:[^\]"']|"(?:[^"\\]|\\.)*"|'[^']*')*\]|\d+)(\s*(?:#.*)?)$`)
	tomlQuoteRe  = regexp.MustCompile(`"(?:[^"\\]|\\.)*"|'[^']*'|#.*`)
)

var claudeManagedKeys = map[string]bool{
	"ANTHROPIC_BASE_URL":             true,
	"ANTHROPIC_AUTH_TOKEN":           true,
	"ANTHROPIC_MODEL":                true,
	"ANTHROPIC_DEFAULT_OPUS_MODEL":   true,
	"ANTHROPIC_DEFAULT_SONNET_MODEL": true,
	"ANTHROPIC_DEFAULT_HAIKU_MODEL":  true,
	"CLAUDE_CODE_SUBAGENT_MODEL":     true,
}

type setupError struct {
	msg string
}

func (e setupError) Error() string { return e.msg }

// noModelError tells 'portico setup all' to go on with the next client.
type noModelError string

func (e noModelError) Error() string { return string(e) }

type connectModel = clientcfg.Model

type connectConfig struct {
	Path    string            `json:"path"`
	Snippet string            `json:"snippet,omitempty"`
	Omitted map[string]string `json:"omitted,omitempty"`
}

type exchangeResponse struct {
	Key      string            `json:"key"`
	Models   []clientcfg.Model `json:"models"`
	Claude   connectConfig     `json:"claude"`
	Codex    connectConfig     `json:"codex"`
	Warnings []string          `json:"warnings,omitempty"`
}

type connectRecord struct {
	Suffix  string            `json:"suffix"`
	Existed map[string]bool   `json:"existed"`
	Written map[string]string `json:"written"`
	Managed map[string]string `json:"managed"`
	Dirty   bool              `json:"dirty,omitempty"`
}

type configBundle struct {
	configPath string
	envPath    string
	statePath  string
	files      []string
	marker     string
	windows    bool
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		var sErr setupError
		if errors.As(err, &sErr) {
			fmt.Fprintln(os.Stderr, redactCredentialHint(sErr.msg))
		} else {
			fmt.Fprintln(os.Stderr, redactCredentialHint(err.Error()))
		}
		os.Exit(1)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: portico <command> [options]

Commands:
  login            Sign in with your browser and save a personal key
  setup [client]   Set up or update a client (claude, codex, opencode, pi, gemini-cli, dsh, cursor, all)
  reset [client]   Restore client settings changed by portico (--all resets every managed client)
  status           Show account, gateway, spending limits, what stops you first, and default model
  usage            Show this month's bill and recent requests
  models           List fixed model names and available models with status and prices
  update           Update portico from your configured gateway
  version          Print portico version`)
}

func rejectSecretArguments(args []string) error {
	for _, a := range args {
		trimmed := strings.TrimSpace(a)
		if keyPattern.MatchString(trimmed) || codePattern.MatchString(trimmed) {
			return setupError{msg: "Do not pass a personal key or connect code as an argument."}
		}
		if strings.HasPrefix(trimmed, "--key=") || strings.HasPrefix(trimmed, "-key=") ||
			trimmed == "--key" || trimmed == "-key" ||
			strings.HasPrefix(trimmed, "--api-key=") || strings.HasPrefix(trimmed, "-api-key=") ||
			trimmed == "--api-key" || trimmed == "-api-key" {
			return setupError{msg: "Personal keys cannot be passed on the command line. Run 'portico login' instead."}
		}
	}
	return nil
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if err := rejectSecretArguments(args); err != nil {
		return err
	}
	if len(args) == 0 {
		// Preserve 0-arg legacy behavior only when PORTICO_BASE_URL or PORTICO_CONNECT_CODE is set;
		// otherwise print subcommand usage help.
		if strings.TrimSpace(os.Getenv("PORTICO_BASE_URL")) != "" || strings.TrimSpace(os.Getenv("PORTICO_CONNECT_CODE")) != "" {
			return runLegacyFlags(args, stdin, stdout, stderr)
		}
		printUsage(stdout)
		return nil
	}

	first := args[0]
	if first == "-h" || first == "--help" || first == "-help" || first == "help" {
		printUsage(stdout)
		return nil
	}
	if first == "version" || first == "--version" || first == "-version" {
		fmt.Fprintln(stdout, Version)
		return nil
	}
	if strings.HasPrefix(first, "-") {
		return runLegacyFlags(args, stdin, stdout, stderr)
	}

	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return setupError{msg: "Could not resolve home directory."}
	}

	sub, rest := first, args[1:]
	switch sub {
	case "login":
		return runLoginCommand(rest, homeDir, stdin, stdout, stderr)
	case "setup":
		return runSetupCommand(rest, homeDir, stdin, stdout, stderr)
	case "reset":
		return runResetCommand(rest, homeDir, stdout, stderr)
	case "status":
		return runStatusCommand(rest, homeDir, stdout)
	case "usage":
		return runUsageCommand(rest, homeDir, stdout)
	case "models":
		return runModelsCommand(rest, homeDir, stdout)
	case "update":
		return runUpdateCommand(rest, homeDir, stdout)
	default:
		return setupError{msg: fmt.Sprintf("Unknown command %q. Run 'portico help' for usage.", sub)}
	}
}

func extractPositionalClient(args []string) (string, []string, error) {
	var positional string
	var flagArgs []string
	takesValue := map[string]bool{
		"-base": true, "--base": true,
		"-client": true, "--client": true,
		"-model": true, "--model": true,
		"-opus-model": true, "--opus-model": true,
		"-sonnet-model": true, "--sonnet-model": true,
		"-haiku-model": true, "--haiku-model": true,
		"-subagent-model": true, "--subagent-model": true,
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flagArgs = append(flagArgs, a)
			if takesValue[a] && !strings.Contains(a, "=") && i+1 < len(args) {
				i++
				flagArgs = append(flagArgs, args[i])
			}
			continue
		}
		if positional != "" {
			return "", nil, setupError{msg: "Specify at most one client. Do not pass a connect code as an argument."}
		}
		positional = a
	}
	return positional, flagArgs, nil
}

func canonicalClientName(raw string) string {
	c := strings.ToLower(strings.TrimSpace(raw))
	switch c {
	case "claude-code":
		return "claude"
	case "gemini":
		return "gemini-cli"
	default:
		return c
	}
}

func runSetupCommand(args []string, homeDir string, stdin io.Reader, stdout, stderr io.Writer) error {
	posClient, flagArgs, err := extractPositionalClient(args)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("portico setup", flag.ContinueOnError)
	var flagBuf bytes.Buffer
	fs.SetOutput(&flagBuf)

	baseFlag := fs.String("base", "", "Portico gateway base URL")
	clientFlag := fs.String("client", "", "target client (claude|codex|opencode|pi|gemini-cli|dsh|cursor|all)")
	modelFlag := fs.String("model", "", "default model ID")
	opusFlag := fs.String("opus-model", "", "Claude Code Opus tier model override")
	sonnetFlag := fs.String("sonnet-model", "", "Claude Code Sonnet tier model override")
	haikuFlag := fs.String("haiku-model", "", "Claude Code Haiku tier model override")
	subagentFlag := fs.String("subagent-model", "", "Claude Code Subagent model override")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing files")
	force := fs.Bool("force", false, "overwrite manual changes to managed fields")
	allowHTTP := fs.Bool("allow-http", false, "allow plain HTTP gateway connections on trusted networks")

	if err := fs.Parse(normalizeFlags(flagArgs)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stdout, flagBuf.String())
			return nil
		}
		return setupError{msg: strings.TrimSpace(flagBuf.String())}
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Specify at most one client. Do not pass a connect code as an argument."}
	}

	client := canonicalClientName(*clientFlag)
	if posClient != "" {
		if client != "" && client != canonicalClientName(posClient) {
			return setupError{msg: "Conflicting client names passed via argument and --client."}
		}
		client = canonicalClientName(posClient)
	}

	mode := "apply"
	if *dryRun {
		mode = "preview"
	}

	var cred *storedCredentials
	if mode == "apply" {
		cred, err = loadCredentials(homeDir)
		if err != nil {
			return err
		}
	} else {
		cred, _ = loadCredentials(homeDir)
	}

	base := strings.TrimRight(strings.TrimSpace(*baseFlag), "/")
	explicitBase := base != ""
	if base == "" && cred != nil {
		base = cred.GatewayURL
	}
	hintedHTTP := false
	if base == "" {
		hint := loadGatewayHint(homeDir)
		base, hintedHTTP = hint.GatewayURL, hint.AllowHTTP
	}
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("PORTICO_BASE_URL")), "/")
	}
	if base == "" {
		return setupError{msg: "Add your gateway address with --base https://your-gateway, or run 'portico login' first."}
	}
	trustedHTTP := *allowHTTP || hintedHTTP || (!explicitBase && cred != nil && cred.AllowHTTP && cred.GatewayURL == base)
	if mode == "apply" && strings.HasPrefix(strings.ToLower(base), "http://") && !trustedHTTP {
		return setupError{msg: "Use an HTTPS gateway, or rerun with --allow-http on a trusted network."}
	}

	envCode := popEnv("PORTICO_CONNECT_CODE")
	preferredModel := strings.TrimSpace(*modelFlag)
	if envModel := popEnv("PORTICO_CONNECT_MODEL"); preferredModel == "" {
		preferredModel = envModel
	}
	customSlots := map[string]string{
		"opus_model":     firstNonEmpty(strings.TrimSpace(*opusFlag), popEnv("PORTICO_CONNECT_OPUS_MODEL")),
		"sonnet_model":   firstNonEmpty(strings.TrimSpace(*sonnetFlag), popEnv("PORTICO_CONNECT_SONNET_MODEL")),
		"haiku_model":    firstNonEmpty(strings.TrimSpace(*haikuFlag), popEnv("PORTICO_CONNECT_HAIKU_MODEL")),
		"subagent_model": firstNonEmpty(strings.TrimSpace(*subagentFlag), popEnv("PORTICO_CONNECT_SUBAGENT_MODEL")),
	}

	if client == "" {
		detected, dErr := detectInstalledClient()
		if dErr != nil {
			return dErr
		}
		client = detected
	}

	return executeSetupOrRestore(base, client, mode, *force, trustedHTTP, homeDir, cred, envCode, preferredModel, customSlots, stdin, stdout, stderr)
}

func runResetCommand(args []string, homeDir string, stdout, stderr io.Writer) error {
	posClient, flagArgs, err := extractPositionalClient(args)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("portico reset", flag.ContinueOnError)
	var flagBuf bytes.Buffer
	fs.SetOutput(&flagBuf)

	clientFlag := fs.String("client", "", "client to reset (claude|codex|opencode|pi|gemini-cli|dsh)")
	allFlag := fs.Bool("all", false, "reset all managed clients and remove stored personal key")
	force := fs.Bool("force", false, "restore original backup even if non-Portico edits were made later")

	if err := fs.Parse(normalizeFlags(flagArgs)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stdout, flagBuf.String())
			return nil
		}
		return setupError{msg: strings.TrimSpace(flagBuf.String())}
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Usage: portico reset [client] [--all] [--force]"}
	}

	cred, _ := loadCredentials(homeDir)
	client := canonicalClientName(*clientFlag)
	if posClient != "" {
		client = canonicalClientName(posClient)
	}
	if *allFlag || client == "all" {
		managed := detectManagedClientsOnDisk(homeDir, cred)
		for _, c := range managed {
			if rErr := restoreClient(c, *force, homeDir, stdout, stderr); rErr != nil {
				return rErr
			}
		}
		if err := removeCredentials(homeDir); err != nil {
			return err
		}
		fmt.Fprintln(stdout, "Removed stored Portico credentials.")
		return nil
	}

	if client == "" {
		managed := detectManagedClientsOnDisk(homeDir, cred)
		if len(managed) == 1 {
			client = managed[0]
		} else {
			detected, dErr := detectInstalledClient()
			if dErr != nil {
				return setupError{msg: "Specify which client to reset (e.g. 'portico reset claude') or pass --all."}
			}
			client = detected
		}
	}

	if err := restoreClient(client, *force, homeDir, stdout, stderr); err != nil {
		return err
	}

	if cred != nil {
		unrecordClientManaged(cred, client)
		remaining := detectManagedClientsOnDisk(homeDir, cred)
		if len(remaining) == 0 {
			if err := removeCredentials(homeDir); err != nil {
				return err
			}
			fmt.Fprintln(stdout, "Removed stored Portico credentials.")
		} else {
			cred.ManagedClients = remaining
			_ = saveCredentials(homeDir, cred)
		}
	}
	return nil
}

func restoreClient(client string, force bool, homeDir string, stdout, stderr io.Writer) error {
	switch client {
	case "claude", "codex":
		return runNativeClient("", client, "restore", force, false, homeDir, nil, "", "", nil, strings.NewReader(""), stdout, stderr)
	case "opencode", "pi", "gemini-cli", "dsh":
		opts := harnessOptions(homeDir)
		opts.Force = force
		restored, err := clientcfg.RestoreHarness(opts, client)
		for _, file := range restored {
			if file.Removed {
				fmt.Fprintln(stdout, "Removed:", file.TargetPath)
			} else {
				fmt.Fprintln(stdout, "Restored:", file.TargetPath)
			}
		}
		var unrecorded clientcfg.UnrecordedError
		switch {
		case errors.Is(err, clientcfg.ErrBackupNotFound):
			return setupError{msg: "No Portico backup found under " + opts.BackupRoot + "."}
		case errors.Is(err, clientcfg.ErrEditedSinceSetup):
			return setupError{msg: "Changes made after the first setup would be lost. Save them first, or rerun with --force to restore the original files anyway. " + strings.TrimPrefix(err.Error(), clientcfg.ErrEditedSinceSetup.Error()+": ")}
		case errors.As(err, &unrecorded):
			return setupError{msg: "An older version of portico did not record what it wrote, so changes that you made before the last setup can be lost. Save them from " + unrecorded.Backup + ", or rerun with --force to restore the original files anyway."}
		case err != nil:
			return settingsError(err)
		}
		return nil
	}
	return setupError{msg: "Unsupported client for reset. Use claude, codex, opencode, pi, gemini-cli, dsh, or --all."}
}

// settingsError says what to do about a backup that cannot be read. Without it,
// portico would restore too little or take its own settings for the original.
func settingsError(err error) error {
	if errors.Is(err, clientcfg.ErrBackupUnreadable) {
		return setupError{msg: "No setting was changed, because " + err.Error() + ". Repair this backup or move its folder away, then run the command again."}
	}
	return setupError{msg: err.Error()}
}

// runLegacyFlags preserves compatibility for one release when portico is invoked
// without a subcommand using the historical portico-connect flags.
func runLegacyFlags(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("portico", flag.ContinueOnError)
	var flagBuf bytes.Buffer
	fs.SetOutput(&flagBuf)

	baseFlag := fs.String("base", "", "Portico gateway base URL")
	clientFlag := fs.String("client", "", "target client (claude|codex|opencode|pi|gemini-cli|dsh|all)")
	modelFlag := fs.String("model", "", "default model ID")
	dryRun := fs.Bool("dry-run", false, "preview changes without writing files")
	restore := fs.Bool("restore", false, "restore configuration files from the original Portico backup")
	force := fs.Bool("force", false, "overwrite manual changes to managed fields or force restore")
	allowHTTP := fs.Bool("allow-http", false, "allow plain HTTP gateway connections on trusted networks")
	showVer := fs.Bool("version", false, "print client version")

	if err := fs.Parse(normalizeFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return nil
		}
		return setupError{msg: strings.TrimSpace(flagBuf.String())}
	}
	if *showVer {
		fmt.Fprintln(stdout, Version)
		return nil
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Pass 'portico setup <client>' or '--client claude|codex|opencode|pi|gemini-cli|dsh|all'. Do not pass a connect code as an argument."}
	}
	if *dryRun && *restore {
		return setupError{msg: "Choose either --dry-run or --restore."}
	}

	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return setupError{msg: "Could not resolve home directory."}
	}

	if *restore {
		resetArgs := []string{}
		if *clientFlag != "" {
			resetArgs = append(resetArgs, "--client", *clientFlag)
		}
		if *force {
			resetArgs = append(resetArgs, "--force")
		}
		return runResetCommand(resetArgs, homeDir, stdout, stderr)
	}

	cred, err := loadCredentials(homeDir)
	if err != nil && !*dryRun {
		return err
	}
	base := strings.TrimRight(strings.TrimSpace(*baseFlag), "/")
	explicitBase := base != ""
	if base == "" && cred != nil {
		base = cred.GatewayURL
	}
	if base == "" {
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("PORTICO_BASE_URL")), "/")
	}
	mode := "apply"
	if *dryRun {
		mode = "preview"
	}
	if base == "" {
		return setupError{msg: "Specify --base https://your-gateway or set PORTICO_BASE_URL."}
	}
	trustedHTTP := *allowHTTP || (!explicitBase && cred != nil && cred.AllowHTTP && cred.GatewayURL == base)
	if mode == "apply" && strings.HasPrefix(strings.ToLower(base), "http://") && !trustedHTTP {
		return setupError{msg: "Use an HTTPS gateway, or rerun with --allow-http on a trusted network."}
	}

	client := canonicalClientName(*clientFlag)
	if client == "" {
		detected, dErr := detectInstalledClient()
		if dErr != nil {
			return dErr
		}
		client = detected
	}

	envCode := popEnv("PORTICO_CONNECT_CODE")
	preferredModel := firstNonEmpty(strings.TrimSpace(*modelFlag), popEnv("PORTICO_CONNECT_MODEL"))
	customSlots := map[string]string{
		"opus_model":     popEnv("PORTICO_CONNECT_OPUS_MODEL"),
		"sonnet_model":   popEnv("PORTICO_CONNECT_SONNET_MODEL"),
		"haiku_model":    popEnv("PORTICO_CONNECT_HAIKU_MODEL"),
		"subagent_model": popEnv("PORTICO_CONNECT_SUBAGENT_MODEL"),
	}
	return executeSetupOrRestore(base, client, mode, *force, trustedHTTP, homeDir, cred, envCode, preferredModel, customSlots, stdin, stdout, stderr)
}

func executeSetupOrRestore(
	base, client, mode string,
	force, allowHTTP bool,
	homeDir string,
	cred *storedCredentials,
	envCode, preferredModel string,
	customSlots map[string]string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) error {
	// Sign in first when this computer has no key for the gateway. A piped code
	// or PORTICO_CONNECT_CODE still works for scripts.
	if mode == "apply" && envCode == "" && !hasKeyFor(cred, base) && isTerminal(stdin) {
		var err error
		if cred, err = signIn(base, allowHTTP, homeDir, cred, true, stdout, stderr); err != nil {
			return err
		}
	}
	switch client {
	case "claude", "codex":
		return runNativeClient(base, client, mode, force, allowHTTP, homeDir, cred, envCode, preferredModel, customSlots, stdin, stdout, stderr)
	case "opencode", "pi", "gemini-cli", "dsh":
		return runHarnessClient(base, client, mode, force, allowHTTP, homeDir, cred, envCode, preferredModel, stdin, stdout, stderr)
	case "all":
		return setupEveryClient(base, mode, force, allowHTTP, homeDir, cred, envCode, preferredModel, customSlots, stdin, stdout, stderr)
	case "cursor", "cherry-studio", "open-webui", "dify":
		return runReadOnlyGuiSnippet(base, client, mode, allowHTTP, homeDir, cred, envCode, preferredModel, stdin, stdout, stderr)
	default:
		return setupError{msg: "Unsupported client. Use claude, codex, opencode, pi, gemini-cli, dsh, cursor, or all."}
	}
}

// setupEveryClient sets up each client the way 'portico setup <client>' does.
func setupEveryClient(
	base, mode string,
	force, allowHTTP bool,
	homeDir string,
	cred *storedCredentials,
	envCode, preferredModel string,
	customSlots map[string]string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) error {
	if mode == "apply" && (envCode != "" || !hasKeyFor(cred, base)) {
		// A one-time code gives one key, so save that key for all clients first.
		key, _, err := obtainKeyAndModels(base, "api", "", nil, cred, envCode, stdin, stderr)
		if err != nil {
			return err
		}
		next := &storedCredentials{GatewayURL: base, Key: key, AllowHTTP: allowHTTP && strings.HasPrefix(strings.ToLower(base), "http://")}
		if cred != nil && sameGatewayOrigin(cred.GatewayURL, base) {
			next.ManagedClients, next.DefaultModel, next.ModelNamed = slices.Clone(cred.ManagedClients), cred.DefaultModel, cred.ModelNamed
		}
		if err := saveCredentials(homeDir, next); err != nil {
			return err
		}
		cred = next
		checkGatewayKey(base, key, stdout, stderr)
	}
	done := 0
	var failed []string
	for _, c := range clientPrograms {
		fmt.Fprintf(stdout, "\n%s\n", c.name)
		err := executeSetupOrRestore(base, c.client, mode, force, allowHTTP, homeDir, cred, "", preferredModel, customSlots, strings.NewReader(""), stdout, stderr)
		var noModel noModelError
		switch {
		case errors.As(err, &noModel):
			fmt.Fprintln(stdout, "Skipped:", noModel)
			continue
		case err != nil:
			fmt.Fprintln(stderr, redactCredentialHint(err.Error()))
			failed = append(failed, c.name)
			continue
		}
		done++
		if saved, err := loadCredentials(homeDir); err == nil && saved != nil {
			cred = saved
		}
	}
	if len(failed) > 0 {
		return setupError{msg: "Not set up: " + strings.Join(failed, ", ") + ". See the messages above."}
	}
	if done == 0 && preferredModel != "" {
		return setupError{msg: fmt.Sprintf("No client was set up, because model %q is not available for any of them. Run 'portico models' to see your models.", preferredModel)}
	}
	if done == 0 {
		return setupError{msg: "None of your models works with these clients. Ask your administrator for access."}
	}
	return nil
}

func hasKeyFor(cred *storedCredentials, base string) bool {
	return cred != nil && sameGatewayOrigin(cred.GatewayURL, base) && keyPattern.MatchString(cred.Key)
}

func runReadOnlyGuiSnippet(
	base, client, mode string,
	allowHTTP bool,
	homeDir string,
	cred *storedCredentials,
	envCode, preferredModel string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) error {
	preview := mode == "preview"
	key, model := "", firstNonEmpty(preferredModel, "<granted-model>")
	signedIn := hasKeyFor(cred, base)
	if !preview || signedIn {
		if preview {
			envCode = "" // it is for the setup itself
		}
		var models []clientcfg.Model
		var err error
		if key, models, err = obtainKeyAndModels(base, "api", "", nil, cred, envCode, stdin, stderr); err != nil {
			return err
		}
		if model, err = chooseModel(client, preferredModel, cred, models); err != nil {
			return err
		}
	}
	snip, err := clientcfg.GenerateClientSnippet(client, base, key, model)
	if err != nil {
		return setupError{msg: err.Error()}
	}
	if preview {
		fmt.Fprintf(stdout, "%s manual settings (no files changed):\n", snip.DisplayName)
		for _, line := range snip.Instructions {
			fmt.Fprintln(stdout, "  - "+line)
		}
		if !signedIn {
			printModel("", "", stdout)
		}
		return nil
	}
	if err := saveSetup(homeDir, base, key, "", snip.Model, preferredModel != "", allowHTTP, cred); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s settings (paste your personal key from the portal; key is never printed):\n", snip.DisplayName)
	for _, line := range snip.Instructions {
		fmt.Fprintln(stdout, "  - "+line)
	}
	return nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func normalizeFlags(args []string) []string {
	out := make([]string, 0, len(args))
	for _, a := range args {
		if strings.HasPrefix(a, "--") && len(a) > 2 {
			out = append(out, "-"+strings.TrimPrefix(a, "--"))
		} else {
			out = append(out, a)
		}
	}
	return out
}

func popEnv(name string) string {
	val := strings.TrimSpace(os.Getenv(name))
	_ = os.Unsetenv(name)
	return val
}

func detectInstalledClient() (string, error) {
	_, hasClaude := exec.LookPath("claude")
	_, hasCodex := exec.LookPath("codex")
	switch {
	case hasClaude == nil && hasCodex == nil:
		return "", setupError{msg: "Both claude and codex are installed. Run 'portico setup claude' or 'portico setup codex'."}
	case hasClaude == nil:
		return "claude", nil
	case hasCodex == nil:
		return "codex", nil
	default:
		return "", setupError{msg: "No client detected. Run 'portico setup claude|codex|opencode|pi|gemini-cli|dsh'."}
	}
}

// fetchModelsWithPersonalKey queries granted models using a stored personal key
// so re-running `portico setup` never needs a new one-time connect code.
func fetchModelsWithPersonalKey(base, key string) ([]clientcfg.Model, error) {
	var payload portalModelsPayload
	if err := portalGetJSON(base, key, "/portal/api/models", &payload); err == nil {
		var slots portalSlotsPayload
		_ = portalGetJSON(base, key, "/portal/api/slots", &slots)

		var out []clientcfg.Model
		seen := map[string]bool{}
		var readyAnthropic, readyAny []string
		var claudeNative bool
		for _, m := range payload.Models {
			if m.Availability != "ready" || len(m.ClientProtocols) == 0 {
				continue
			}
			protos := slices.Clone(m.ClientProtocols)
			slices.Sort(protos)
			if len(readyAny) == 0 {
				readyAny = protos
			}
			if slices.Contains(protos, "anthropic") && len(readyAnthropic) == 0 {
				readyAnthropic = protos
			}
			if m.ClaudeCode {
				claudeNative = true
			}
			seen[m.ID] = true
			out = append(out, clientcfg.Model{
				ID:         m.ID,
				Protocols:  protos,
				ClaudeCode: m.ClaudeCode,
				Fixed:      m.FixedName,
			})
		}
		// Prepend visible fixed model names (slots) so e.g. portico/coding can be chosen cleanly.
		if len(slots.Slots) > 0 && len(readyAny) > 0 {
			slotProtos := readyAny
			if len(readyAnthropic) > 0 {
				slotProtos = readyAnthropic
			}
			var slotModels []clientcfg.Model
			for _, s := range slots.Slots {
				if s.Name != "" && !seen[s.Name] {
					seen[s.Name] = true
					slotModels = append(slotModels, clientcfg.Model{
						ID:         s.Name,
						Protocols:  slotProtos,
						ClaudeCode: claudeNative,
						Fixed:      true,
					})
				} else if i := slices.IndexFunc(out, func(m clientcfg.Model) bool { return m.ID == s.Name }); i >= 0 {
					out[i].Fixed = true
				}
			}
			out = append(slotModels, out...)
		}
		if len(out) > 0 {
			return out, nil
		}
	}

	// Fallback to data-plane /v1/models if /portal/api/models had no entries (e.g. lightweight test mocks).
	var v1 struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := portalGetJSON(base, key, "/v1/models", &v1); err != nil {
		return nil, err
	}
	out := make([]clientcfg.Model, 0, len(v1.Data))
	for _, m := range v1.Data {
		if m.ID != "" {
			out = append(out, clientcfg.Model{
				ID:         m.ID,
				Protocols:  []string{"anthropic", "gemini", "openai-chat", "openai-responses"},
				ClaudeCode: true,
			})
		}
	}
	return out, nil
}

func obtainKeyAndModels(
	base, exchangeClient, preferredModel string,
	customSlots map[string]string,
	cred *storedCredentials,
	envCode string,
	stdin io.Reader,
	stderr io.Writer,
) (string, []clientcfg.Model, error) {
	if envCode == "" && hasKeyFor(cred, base) {
		models, err := fetchModelsWithPersonalKey(base, cred.Key)
		if err != nil {
			return "", nil, err
		}
		return cred.Key, models, nil
	}
	code, err := resolveConnectCode(envCode, stdin)
	if err != nil {
		return "", nil, err
	}
	if !codePattern.MatchString(code) {
		return "", nil, setupError{msg: "Not signed in. Run 'portico login' first."}
	}
	reply, err := exchangeCode(base, code, exchangeClient, preferredModel, customSlots)
	if err != nil {
		return "", nil, err
	}
	if len(reply.Warnings) > 0 {
		fmt.Fprintln(stderr, "Warning: use HTTPS before connecting over an untrusted network.")
	}
	if !keyPattern.MatchString(reply.Key) {
		return "", nil, setupError{msg: "No usable config returned. Check model grants and revoke the unused key in the portal."}
	}
	return reply.Key, reply.Models, nil
}

// clientProtocol is the protocol that the settings of each client use.
var clientProtocol = map[string]string{
	"claude":        "anthropic",
	"codex":         "openai-responses",
	"opencode":      "openai-chat",
	"dsh":           "openai-chat",
	"cursor":        "openai-chat",
	"cherry-studio": "openai-chat",
	"open-webui":    "openai-chat",
	"dify":          "openai-chat",
	"pi":            "openai-responses",
	"gemini-cli":    "gemini",
}

func modelsFor(client string, models []clientcfg.Model) []clientcfg.Model {
	return clientcfg.WithProtocol(models, clientProtocol[client])
}

// chooseModel returns the model that the member named now or, if this client can
// use it, before. Otherwise it recommends one.
func chooseModel(client, named string, cred *storedCredentials, models []clientcfg.Model) (string, error) {
	models = modelsFor(client, models)
	works := func(id string) bool {
		return slices.ContainsFunc(models, func(m clientcfg.Model) bool { return m.ID == id })
	}
	switch {
	case named != "" && !works(named):
		return "", noModelError(fmt.Sprintf("Model %q is not available for %s.", named, client))
	case named != "":
		return named, nil
	case cred != nil && cred.ModelNamed && works(cred.DefaultModel):
		return cred.DefaultModel, nil
	case len(models) == 0:
		return "", noModelError("None of your models works with " + client + ". Ask your administrator for one.")
	}
	return clientcfg.DefaultModel(client, models), nil
}

// saveSetup remembers the key, the client and the model. A model that the member
// named stays the default when another client gets a different one.
func saveSetup(homeDir, base, key, client, model string, named, allowHTTP bool, cred *storedCredentials) error {
	next := &storedCredentials{
		GatewayURL:   base,
		Key:          key,
		DefaultModel: model,
		ModelNamed:   named,
		AllowHTTP:    allowHTTP && strings.HasPrefix(strings.ToLower(base), "http://"),
	}
	if cred != nil && sameGatewayOrigin(cred.GatewayURL, base) {
		next.ManagedClients = slices.Clone(cred.ManagedClients)
		if model == "" || !named && cred.ModelNamed {
			next.DefaultModel, next.ModelNamed = cred.DefaultModel, cred.ModelNamed
		}
	}
	if client == "claude" {
		unrecordClientManaged(next, "claude-code") // the name 'setup all' of older versions used
	}
	recordClientManaged(next, client)
	return saveCredentials(homeDir, next)
}

func buildLocalNativeSnippet(base, client, model string, customSlots map[string]string, models []clientcfg.Model) (string, error) {
	models = modelsFor(client, models)
	if client == "codex" {
		return clientcfg.CodexTOML(base, model, runtime.GOOS == "windows"), nil
	}
	slots := clientcfg.ClaudeSlots{
		Model:    model,
		Opus:     customSlots["opus_model"],
		Sonnet:   customSlots["sonnet_model"],
		Haiku:    customSlots["haiku_model"],
		Subagent: customSlots["subagent_model"],
	}
	for _, tier := range []string{slots.Opus, slots.Sonnet, slots.Haiku, slots.Subagent} {
		if tier != "" && !slices.ContainsFunc(models, func(m clientcfg.Model) bool { return m.ID == tier }) {
			return "", setupError{msg: fmt.Sprintf("Tier model %q is not available for Claude Code.", tier)}
		}
	}
	return clientcfg.ClaudeWithSlots(base, models, clientcfg.DefaultTiers(models, slots)).Snippet, nil
}

const previewOnly = "Preview only; no files changed. Existing values are hidden because they may contain secrets."

func runNativeClient(
	base, client, mode string,
	force, allowHTTP bool,
	homeDir string,
	cred *storedCredentials,
	envCode, preferredModel string,
	customSlots map[string]string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) error {
	dirName := ".claude"
	cfgName := "settings.json"
	if client == "codex" {
		dirName = ".codex"
		cfgName = "config.toml"
	}
	root := filepath.Join(homeDir, dirName)
	if info, err := os.Lstat(root); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return setupError{msg: "The client config directory is a symlink; configure manually."}
		}
	}

	isWindows := runtime.GOOS == "windows"
	b := configBundle{
		configPath: filepath.Join(root, cfgName),
		envPath:    filepath.Join(root, "portico.env"),
		statePath:  filepath.Join(root, ".portico-connect.json"),
		marker:     fmt.Sprintf("# portico: written by Portico; undo with portico reset %s\n", client),
		windows:    isWindows,
	}
	if client == "claude" {
		b.files = []string{b.configPath}
	} else {
		b.files = []string{b.configPath, b.envPath}
	}

	oldBytes := make(map[string][]byte, len(b.files)+1)
	for _, p := range append(slices.Clone(b.files), b.statePath) {
		data, err := readRegularFile(p)
		if err != nil {
			return err
		}
		oldBytes[p] = data
	}

	var rec connectRecord
	hasRecord := false
	if rawState := oldBytes[b.statePath]; rawState != nil {
		if err := json.Unmarshal(rawState, &rec); err != nil {
			return setupError{msg: "Could not read Portico connect state; configure manually or pass --force."}
		}
		hasRecord = true
	}

	// 'portico setup all' of older versions wrote the same file and kept a backup
	// of its own. Unless that came after this record, it holds the original.
	backupRoot := resolveHarnessBackupRoot(homeDir)
	original, _, err := clientcfg.Original(backupRoot, b.configPath)
	if err != nil && !errors.Is(err, clientcfg.ErrBackupNotFound) {
		return settingsError(err)
	}
	allRan := err == nil
	allFirst := allRan && (!hasRecord || digestHex(original) != rec.Written[cfgName])

	changed := false
	if hasRecord && (!allRan || allFirst) {
		for _, p := range b.files {
			if digestHex(oldBytes[p]) != rec.Written[filepath.Base(p)] {
				changed = true
				break
			}
		}
	}

	if mode == "restore" {
		if !allFirst && !hasRecord || hasRecord && !backupRe.MatchString(rec.Suffix) {
			return setupError{msg: "No Portico backup found. Restore a saved config manually."}
		}
		if !force && (rec.Dirty || changed) {
			return setupError{msg: "Changes made after the first connect would be lost. Save them first, or rerun with --force to restore the original files anyway."}
		}
		restored := make(map[string][]byte, len(b.files)+1)
		for _, p := range b.files {
			baseName := filepath.Base(p)
			if p == b.configPath && allFirst {
				restored[p] = original
			} else if !hasRecord {
				continue
			} else if rec.Existed[baseName] {
				bakData, err := readRegularFile(p + rec.Suffix)
				if err != nil {
					return err
				}
				if bakData == nil {
					return setupError{msg: "A backup is missing. Restore a saved config manually."}
				}
				restored[p] = bakData
			} else {
				restored[p] = nil
			}
		}
		restored[b.statePath] = nil
		if err := writeGroup(root, restored, oldBytes); err != nil {
			return err
		}
		if err := clientcfg.Forget(backupRoot, b.configPath); err != nil {
			return setupError{msg: err.Error()}
		}
		for _, p := range b.files {
			if _, ok := restored[p]; ok {
				fmt.Fprintln(stdout, "Restored:", p)
			}
		}
		return nil
	}

	current := oldBytes[b.configPath]
	if client == "codex" && current != nil {
		current = clientcfg.WithoutManagedBlock(current)
	}
	template := previewTemplate(base, client, preferredModel, customSlots)
	_, observed, _, err := mergeClientSnippet(client, b.marker, current, template, "<PORTICO_API_KEY>")
	if err != nil {
		return err
	}
	if !hasRecord && client == "codex" && oldBytes[b.envPath] != nil && !porticoKeyFileRe.Match(oldBytes[b.envPath]) && mode == "apply" && !force {
		return setupError{msg: "An unmanaged portico.env exists. Back it up or rerun with --force."}
	}
	seen := snapshotManaged(client, observed, oldBytes[b.envPath])
	for key := range observed {
		// Older versions did not write these, so adding one by hand is a repair.
		if _, ok := rec.Managed[key]; !ok && codexKeysSinceRepair[key] {
			delete(seen, key)
		}
	}
	if hasRecord && (!allRan || allFirst) && !equalManagedMaps(seen, rec.Managed) && !force {
		return setupError{msg: "Portico settings changed by hand. Save your changes or rerun with --force."}
	}

	var (
		personalKey string
		rawSnippet  string
		chosenModel string
		reusedKey   bool
	)
	if hasKeyFor(cred, base) && (envCode == "" || mode == "preview") {
		models, mErr := fetchModelsWithPersonalKey(base, cred.Key)
		if mErr != nil {
			return mErr
		}
		chosen, cErr := chooseModel(client, preferredModel, cred, models)
		if cErr != nil {
			return cErr
		}
		snip, sErr := buildLocalNativeSnippet(base, client, chosen, customSlots, models)
		if sErr != nil {
			return sErr
		}
		personalKey = cred.Key
		rawSnippet = snip
		chosenModel = chosen
		reusedKey = true
		if mode == "preview" {
			template = strings.TrimSpace(snip)
		}
	}
	ownSearch := client == "codex" && keepsWebSearch(current)
	note := clientcfg.SetupNote(client, ownSearch)
	if mode == "preview" {
		if ownSearch {
			template = strings.Replace(template, clientcfg.CodexWebSearchOff, "", 1)
		}
		fmt.Fprintln(stdout, previewOnly)
		fmt.Fprintln(stdout, "Merge into", b.configPath)
		fmt.Fprintln(stdout, template)
		if client == "codex" {
			fmt.Fprintln(stdout, "Save the key in", b.envPath)
		}
		printModel(chosenModel, note, stdout)
		return nil
	}
	if !reusedKey {
		code, cErr := resolveConnectCode(envCode, stdin)
		if cErr != nil {
			return cErr
		}
		if !codePattern.MatchString(code) {
			return setupError{msg: "Not signed in. Run 'portico login' first."}
		}
		reply, xErr := exchangeCode(base, code, client, preferredModel, customSlots)
		if xErr != nil {
			return xErr
		}
		if len(reply.Warnings) > 0 {
			fmt.Fprintln(stderr, "Warning: use HTTPS before connecting over an untrusted network.")
		}
		if !keyPattern.MatchString(reply.Key) {
			return setupError{msg: "No usable config returned. Check model grants and revoke the unused key in the portal."}
		}
		cfgReply := reply.Claude
		if client == "codex" {
			cfgReply = reply.Codex
		}
		if strings.TrimSpace(cfgReply.Snippet) == "" {
			return setupError{msg: "No usable config returned. Check model grants and revoke the unused key in the portal."}
		}
		personalKey = reply.Key
		rawSnippet = cfgReply.Snippet
		chosenModel = preferredModel
	}

	validated, err := validateSnippet(base, client, rawSnippet)
	if err != nil {
		return err
	}
	if chosenModel == "" {
		chosenModel = extractModelFromValidatedSnippet(client, validated)
	}
	merged, _, managed, err := mergeClientSnippet(client, b.marker, current, validated, personalKey)
	if err != nil {
		return err
	}

	changes := map[string][]byte{b.configPath: merged}
	if client == "codex" {
		var envText string
		if b.windows {
			envText = personalKey + "\n"
		} else {
			envText = b.marker + "export PORTICO_API_KEY=" + personalKey + "\n"
		}
		changes[b.envPath] = []byte(envText)
	}

	for _, p := range append(slices.Clone(b.files), b.statePath) {
		nowBytes, rErr := readRegularFile(p)
		if rErr != nil {
			return rErr
		}
		if !bytes.Equal(nowBytes, oldBytes[p]) {
			return setupError{msg: "Config changed during setup. Revoke the unused key, then retry."}
		}
	}

	if err := os.MkdirAll(root, 0o700); err != nil {
		return setupError{msg: "Could not create client config directory."}
	}

	if !hasRecord || allFirst {
		if !hasRecord {
			rec = connectRecord{Suffix: ".portico-backup-" + strconv.FormatInt(time.Now().UnixNano(), 10), Existed: map[string]bool{}}
		}
		for _, p := range b.files {
			before := oldBytes[p]
			if p == b.configPath && allFirst {
				before = original
			} else if hasRecord {
				continue
			}
			rec.Existed[filepath.Base(p)] = before != nil
			if err := atomicWriteFile(root, p+rec.Suffix, before); err != nil {
				return err
			}
			if before != nil {
				fmt.Fprintln(stdout, "Backup:", p+rec.Suffix)
			}
		}
	}
	if changed || allRan { // 'setup all' of older versions did not record what it wrote
		rec.Dirty = true
	}
	rec.Written = make(map[string]string, len(b.files))
	for _, p := range b.files {
		rec.Written[filepath.Base(p)] = digestHex(changes[p])
	}
	rec.Managed = snapshotManaged(client, managed, changes[b.envPath])
	stateBytes, err := encodeJSONIndent(rec)
	if err != nil {
		return setupError{msg: "Could not encode Portico connect state."}
	}
	changes[b.statePath] = stateBytes

	if err := writeGroup(root, changes, oldBytes); err != nil {
		return err
	}
	if err := clientcfg.Forget(backupRoot, b.configPath); err != nil {
		return setupError{msg: err.Error()}
	}

	if err := saveSetup(homeDir, base, personalKey, client, chosenModel, preferredModel != "", allowHTTP, cred); err != nil {
		return err
	}

	for _, p := range b.files {
		fmt.Fprintln(stdout, "Updated:", p)
	}
	if reusedKey {
		fmt.Fprintln(stdout, "Reused saved personal key.")
	} else {
		checkGatewayKey(base, personalKey, stdout, stderr)
	}
	printTry(client, chosenModel, note, stdout)
	return nil
}

// printTry names the model, what to know before using the client, and the
// command that sends one request from it.
func printTry(client, model, note string, stdout io.Writer) {
	printModel(model, note, stdout)
	fmt.Fprintln(stdout, "Verify:", clientcfg.VerifyCommand(client, model))
}

func extractModelFromValidatedSnippet(client, snippet string) string {
	if client == "claude" {
		var doc struct {
			Env map[string]string `json:"env"`
		}
		if json.Unmarshal([]byte(snippet), &doc) == nil {
			return doc.Env["ANTHROPIC_MODEL"]
		}
		return ""
	}
	_, found, err := locateTOML(splitLinesPreserveEnd(snippet))
	if err != nil {
		return ""
	}
	if item, ok := found[tomlKey{section: "", name: "model"}]; ok {
		v, _ := decodeTOMLString(item.match[4])
		return v
	}
	return ""
}

func printModel(model, note string, stdout io.Writer) {
	if model == "" {
		fmt.Fprintln(stdout, "Not signed in, so the model is not chosen yet. Run 'portico login' to see the real values.")
		return
	}
	fmt.Fprintln(stdout, "Model:", model)
	if note != "" {
		fmt.Fprintln(stdout, "Note:", note)
	}
}

func harnessOptions(homeDir string) clientcfg.SyncOptions {
	xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if xdg == "" {
		xdg = filepath.Join(homeDir, ".config")
	}
	return clientcfg.SyncOptions{
		HomeDir:       homeDir,
		XDGConfigHome: xdg,
		DSHHome:       os.Getenv("DSH_HOME"),
		BackupRoot:    resolveHarnessBackupRoot(homeDir),
	}
}

func runHarnessClient(
	base, client, mode string,
	force, allowHTTP bool,
	homeDir string,
	cred *storedCredentials,
	envCode, preferredModel string,
	stdin io.Reader,
	stdout, stderr io.Writer,
) error {
	opts := harnessOptions(homeDir)
	opts.BaseURL, opts.HarnessIDs, opts.Force = base, []string{client}, force

	opts.DryRun = mode == "preview"
	reusing := hasKeyFor(cred, base) && (envCode == "" || opts.DryRun)
	var personalKey, chosenModel string
	if opts.DryRun && !reusing {
		opts.Model = firstNonEmpty(preferredModel, "<granted-model>")
	} else {
		var models []clientcfg.Model
		var err error
		if opts.DryRun {
			models, err = fetchModelsWithPersonalKey(base, cred.Key)
		} else {
			personalKey, models, err = obtainKeyAndModels(base, "api", "", nil, cred, envCode, stdin, stderr)
		}
		if err != nil {
			return err
		}
		if chosenModel, err = chooseModel(client, preferredModel, cred, models); err != nil {
			return err
		}
		opts.Model = chosenModel
		for _, m := range modelsFor(client, models) {
			opts.Models = append(opts.Models, m.ID)
		}
	}
	opts.APIKey = firstNonEmpty(personalKey, "<PORTICO_API_KEY>")
	report, err := clientcfg.SyncAll(opts)
	if err != nil {
		return settingsError(err)
	}
	if opts.DryRun {
		fmt.Fprintln(stdout, previewOnly)
		for _, res := range report.Results {
			fmt.Fprintf(stdout, "Merge into %s\n%s\n", res.TargetPath, res.Preview)
		}
		printModel(chosenModel, clientcfg.SetupNote(client, false), stdout)
		return nil
	}
	for _, res := range report.Results {
		if res.BackupPath != "" {
			fmt.Fprintln(stdout, "Backup:", res.BackupPath)
		}
		fmt.Fprintln(stdout, "Updated:", res.TargetPath)
	}

	if err := saveSetup(homeDir, base, personalKey, client, chosenModel, preferredModel != "", allowHTTP, cred); err != nil {
		return err
	}
	if reusing {
		fmt.Fprintln(stdout, "Reused saved personal key.")
	} else {
		checkGatewayKey(base, personalKey, stdout, stderr)
	}
	printTry(client, chosenModel, clientcfg.SetupNote(client, false), stdout)
	return nil
}

func previewTemplate(base, client, preferredModel string, customSlots map[string]string) string {
	validModel := func(s string) (string, bool) {
		s = strings.TrimSpace(s)
		return s, modelPattern.MatchString(s)
	}
	if client == "claude" {
		model := "<granted-model>"
		hasExplicit := false
		if m, ok := validModel(preferredModel); ok {
			model = m
			hasExplicit = true
		}
		env := map[string]string{
			"ANTHROPIC_BASE_URL":   base,
			"ANTHROPIC_AUTH_TOKEN": "<PORTICO_API_KEY>",
			"ANTHROPIC_MODEL":      model,
		}
		for _, key := range []string{"opus_model", "sonnet_model", "haiku_model", "subagent_model"} {
			if _, ok := validModel(customSlots[key]); ok {
				hasExplicit = true
			}
		}
		if hasExplicit {
			pick := func(slotKey, fallback string) string {
				if m, ok := validModel(customSlots[slotKey]); ok {
					return m
				}
				return fallback
			}
			haiku := pick("haiku_model", model)
			env["ANTHROPIC_DEFAULT_OPUS_MODEL"] = pick("opus_model", model)
			env["ANTHROPIC_DEFAULT_SONNET_MODEL"] = pick("sonnet_model", model)
			env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = haiku
			env["CLAUDE_CODE_SUBAGENT_MODEL"] = pick("subagent_model", haiku)
		}
		b, err := encodeJSONIndent(map[string]any{"env": env})
		if err != nil {
			b, _ = json.Marshal(map[string]any{"env": env})
		}
		return strings.TrimRight(string(b), "\n")
	}
	model := "<granted-responses-model>"
	if m, ok := validModel(preferredModel); ok {
		model = m
	}
	return strings.TrimSuffix(clientcfg.CodexTOML(base, model, runtime.GOOS == "windows"), "\n")
}

// resolveConnectCode reads a code for scripts: from the environment, or piped in.
func resolveConnectCode(envCode string, stdin io.Reader) (string, error) {
	if envCode != "" || isTerminal(stdin) {
		return envCode, nil
	}
	line, _ := bufio.NewReaderSize(stdin, 128).ReadString('\n')
	return strings.TrimRight(line, "\r\n"), nil
}

func newHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: http.ProxyFromEnvironment,
			DialContext: (&net.Dialer{
				Timeout: 10 * time.Second,
			}).DialContext,
		},
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func safeHostname() string {
	h, _ := os.Hostname()
	cleaned := hostCleanRe.ReplaceAllString(h, "-")
	if len(cleaned) > 63 {
		cleaned = cleaned[:63]
	}
	cleaned = strings.TrimLeft(cleaned, ".-")
	if cleaned == "" {
		return "localhost"
	}
	return cleaned
}

func exchangeCode(base, code, client, preferredModel string, customSlots map[string]string) (*exchangeResponse, error) {
	payload := map[string]string{
		"code":     code,
		"hostname": safeHostname(),
		"client":   client,
	}
	if preferredModel != "" {
		payload["model"] = preferredModel
	}
	if client == "claude" {
		for k, v := range customSlots {
			if v != "" {
				payload[k] = v
			}
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, setupError{msg: "Could not encode connect request."}
	}

	req, err := http.NewRequest(http.MethodPost, base+"/connect/exchange", bytes.NewReader(body))
	if err != nil {
		return nil, setupError{msg: "Could not reach Portico. Check the gateway URL and network."}
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := newHTTPClient(20 * time.Second).Do(req)
	if err != nil {
		return nil, setupError{msg: "Could not reach Portico. Check the gateway URL and network."}
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return nil, setupError{msg: fmt.Sprintf("Exchange failed (HTTP %d). Redirects are refused; check the gateway URL.", res.StatusCode)}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, setupError{msg: fmt.Sprintf("Exchange failed (HTTP %d). Check the gateway and get a fresh code in the portal.", res.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1024*1024))
	if err != nil {
		return nil, setupError{msg: "Could not read connect response from Portico."}
	}
	var out exchangeResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, setupError{msg: "Portico returned malformed connect metadata."}
	}
	return &out, nil
}

func validateSnippet(base, client, snippet string) (string, error) {
	if client == "claude" {
		var doc struct {
			Env map[string]string `json:"env"`
		}
		if err := json.Unmarshal([]byte(snippet), &doc); err != nil || doc.Env == nil {
			return "", setupError{msg: "Gateway returned unsafe client settings. No files changed; revoke the unused key in the portal."}
		}
		if doc.Env["ANTHROPIC_BASE_URL"] != base || !modelPattern.MatchString(doc.Env["ANTHROPIC_MODEL"]) {
			return "", setupError{msg: "Gateway returned unsafe client settings. No files changed; revoke the unused key in the portal."}
		}
		for k, v := range doc.Env {
			if k == "ANTHROPIC_BASE_URL" || k == "ANTHROPIC_AUTH_TOKEN" {
				continue
			}
			if claudeManagedKeys[k] && !modelPattern.MatchString(v) {
				return "", setupError{msg: "Gateway returned unsafe client settings. No files changed; revoke the unused key in the portal."}
			}
		}
		return snippet, nil
	}

	lines := splitLinesPreserveEnd(snippet)
	_, found, err := locateTOML(lines)
	if err != nil {
		return "", setupError{msg: "Gateway returned unsafe client settings. No files changed; revoke the unused key in the portal."}
	}
	vals := map[string]string{}
	for _, key := range []tomlKey{{"", "model"}, {"", "model_provider"}, {"model_providers.portico", "base_url"}, {"model_providers.portico", "wire_api"}} {
		if item, ok := found[key]; ok {
			vals[key.name], _ = decodeTOMLString(item.match[4])
		}
	}
	if vals["base_url"] != base+"/v1" || vals["model_provider"] != "portico" || vals["wire_api"] != "responses" || !modelPattern.MatchString(vals["model"]) {
		return "", setupError{msg: "Gateway returned unsafe client settings. No files changed; revoke the unused key in the portal."}
	}
	// Only the model comes from the gateway, so its TOML never reaches the file.
	return clientcfg.CodexTOML(base, vals["model"], runtime.GOOS == "windows"), nil
}

func mergeClientSnippet(client, marker string, raw []byte, snippet, key string) ([]byte, map[string]string, map[string]string, error) {
	if client == "claude" {
		return mergeClaudeJSON(raw, snippet, key)
	}
	return mergeCodexTOML(marker, raw, snippet)
}

func mergeClaudeJSON(raw []byte, snippet, key string) ([]byte, map[string]string, map[string]string, error) {
	doc := map[string]any{}
	if len(bytes.TrimSpace(raw)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		if err := dec.Decode(&doc); err != nil {
			return nil, nil, nil, setupError{msg: "Could not parse existing ~/.claude/settings.json; configure manually."}
		}
	}
	current, ok := doc["env"].(map[string]any)
	if !ok {
		if doc["env"] != nil {
			return nil, nil, nil, setupError{msg: "Unsupported env structure in ~/.claude/settings.json; configure manually."}
		}
		current = map[string]any{}
		doc["env"] = current
	}

	oldManaged := make(map[string]string)
	for k, v := range current {
		if claudeManagedKeys[k] {
			if s, ok := v.(string); ok {
				oldManaged[k] = s
			}
		}
	}

	var parsed struct {
		Env map[string]string `json:"env"`
	}
	if err := json.Unmarshal([]byte(snippet), &parsed); err != nil {
		return nil, nil, nil, setupError{msg: "Could not parse generated Claude snippet."}
	}

	nextManaged := make(map[string]string, len(oldManaged)+len(parsed.Env))
	for k, v := range oldManaged {
		nextManaged[k] = v
	}
	for k, v := range parsed.Env {
		if !claudeManagedKeys[k] {
			continue
		}
		val := v
		if k == "ANTHROPIC_AUTH_TOKEN" {
			val = key
		}
		current[k] = val
		nextManaged[k] = val
	}
	if _, ok := parsed.Env["ANTHROPIC_AUTH_TOKEN"]; !ok {
		current["ANTHROPIC_AUTH_TOKEN"] = key
		nextManaged["ANTHROPIC_AUTH_TOKEN"] = key
	}

	outBytes, err := encodeJSONIndent(doc)
	if err != nil {
		return nil, nil, nil, setupError{msg: "Could not serialize ~/.claude/settings.json."}
	}
	return outBytes, oldManaged, nextManaged, nil
}

type tomlKey struct {
	section string
	name    string
}

type tomlFound struct {
	lineIdx int
	match   []string
}

var tomlScope = map[string]map[string]bool{
	"":                             {"model": true, "model_provider": true},
	"model_providers.portico":      {"name": true, "base_url": true, "env_key": true, "wire_api": true},
	"model_providers.portico.auth": {"command": true, "args": true, "timeout_ms": true},
}

// codexWebSearch stands for the member's choice about web search: the setting, or
// one of the older switches that Codex still reads when the setting is missing.
// It is written once and never compared, so the member can change it at any time.
var codexWebSearch = tomlKey{"", "web_search"}

var codexWebSearchRe = regexp.MustCompile(`^(?:web_search\s*=|features\.web_search(?:_cached|_request)?\s*=\s*true\b)`)

// codexKeysSinceRepair are the settings that older versions of portico left out.
var codexKeysSinceRepair = map[string]bool{
	"model_providers.portico.name":            true,
	"model_providers.portico.auth.command":    true,
	"model_providers.portico.auth.args":       true,
	"model_providers.portico.auth.timeout_ms": true,
}

// codexOtherAuthRe finds another way to sign in, which Codex refuses next to an auth command.
var codexOtherAuthRe = regexp.MustCompile(`^(?:auth\s*[.=]|experimental_bearer_token\s*=|requires_openai_auth\s*=\s*true)`)

// porticoKeyFileRe matches ~/.codex/portico.env as portico and the Client setup page write it.
var porticoKeyFileRe = regexp.MustCompile(`^(?:# portico:[^\n]*\n)?(?:export PORTICO_API_KEY=)?ptc_[A-Za-z0-9_-]+\s*$`)

func splitLinesPreserveEnd(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, s[start:i+1])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

func locateTOML(lines []string) (map[string]int, map[tomlKey]tomlFound, error) {
	section := ""
	starts := map[string]int{"": 0}
	seenSections := map[string]bool{}
	found := make(map[tomlKey]tomlFound)
	depth := 0
	triple := ""

	for i, line := range lines {
		if triple != "" {
			if strings.Contains(line, triple) {
				triple = ""
			}
			continue
		}
		text := strings.TrimLeft(line, " \t")
		if depth == 0 && strings.HasPrefix(text, "[") {
			trimmed := strings.TrimRight(text, "\r\n")
			header := tomlHeaderRe.FindStringSubmatch(trimmed)
			if header == nil {
				section = "?"
			} else {
				section = header[1]
			}
			if (section == "?" && (strings.Contains(text, "model_providers") || strings.Contains(text, "portico"))) ||
				(seenSections[section] && tomlScope[section] != nil) {
				return nil, nil, setupError{msg: "Unsupported Portico TOML table; configure manually."}
			}
			seenSections[section] = true
			starts[section] = i + 1
			continue
		}
		if depth == 0 && !strings.HasPrefix(text, "#") && strings.Contains(text, "=") {
			lhs := strings.TrimSpace(strings.SplitN(text, "=", 2)[0])
			key := strings.Trim(lhs, `"'`)
			if codexWebSearchRe.MatchString(strings.TrimPrefix(section+".", ".") + key + text[strings.Index(text, "="):]) {
				found[codexWebSearch] = tomlFound{lineIdx: i, match: tomlAssignRe.FindStringSubmatch(strings.TrimRight(line, "\r\n"))}
			} else if tomlScope[section][key] {
				noNL := strings.TrimRight(line, "\r\n")
				m := tomlAssignRe.FindStringSubmatch(noNL)
				tk := tomlKey{section: section, name: key}
				if m == nil {
					return nil, nil, setupError{msg: "Unsupported Portico TOML key syntax; configure manually."}
				}
				if _, dup := found[tk]; dup {
					return nil, nil, setupError{msg: "Unsupported Portico TOML key syntax; configure manually."}
				}
				found[tk] = tomlFound{lineIdx: i, match: m}
			} else if (section == "" || section == "model_providers") && (strings.Contains(lhs, "model_providers") || strings.Contains(lhs, "portico")) {
				return nil, nil, setupError{msg: "Unsupported provider TOML assignment; configure manually."}
			} else if section == "model_providers.portico" && codexOtherAuthRe.MatchString(text) {
				return nil, nil, setupError{msg: "Remove " + key + " from [model_providers.portico] in ~/.codex/config.toml, then run setup again. Codex does not accept it together with the settings of portico."}
			}
		}
		if !strings.HasPrefix(text, "#") {
			for _, delim := range []string{`"""`, `'''`} {
				if strings.Count(line, delim)%2 == 1 {
					triple = delim
					break
				}
			}
		}
		if triple == "" {
			syntax := tomlQuoteRe.ReplaceAllString(line, "")
			depth += strings.Count(syntax, "[") + strings.Count(syntax, "{") - strings.Count(syntax, "]") - strings.Count(syntax, "}")
		}
	}
	if triple != "" || depth != 0 {
		return nil, nil, setupError{msg: "Could not locate TOML settings safely; configure manually."}
	}
	return starts, found, nil
}

func mergeCodexTOML(marker string, raw []byte, snippet string) ([]byte, map[string]string, map[string]string, error) {
	lines := splitLinesPreserveEnd(string(raw))
	starts, found, err := locateTOML(lines)
	if err != nil {
		return nil, nil, nil, err
	}
	_, wanted, err := locateTOML(splitLinesPreserveEnd(snippet))
	if err != nil {
		return nil, nil, nil, err
	}
	if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") {
		lines[len(lines)-1] += "\n"
	}

	orderedKeys := []tomlKey{
		{"", "model"},
		{"", "model_provider"},
		codexWebSearch,
		{"model_providers.portico", "name"},
		{"model_providers.portico", "base_url"},
		{"model_providers.portico", "wire_api"},
		{"model_providers.portico.auth", "command"},
		{"model_providers.portico.auth", "args"},
		{"model_providers.portico.auth", "timeout_ms"},
	}
	// Codex refuses env_key next to an auth command, and it needs a variable that
	// a new terminal does not have.
	if old, ok := found[tomlKey{"model_providers.portico", "env_key"}]; ok {
		lines[old.lineIdx] = ""
		if old.lineIdx > 0 && strings.HasPrefix(lines[old.lineIdx-1], "# portico: written by Portico") {
			lines[old.lineIdx-1] = ""
		}
	}

	inserts := make(map[string][]string)
	for _, k := range orderedKeys {
		newItem, ok := wanted[k]
		if !ok {
			continue
		}
		if oldItem, exists := found[k]; exists {
			if k == codexWebSearch {
				continue
			}
			prefix := ""
			if oldItem.lineIdx == 0 || !strings.HasPrefix(lines[oldItem.lineIdx-1], "# portico: written by Portico") {
				prefix = marker
			}
			nl := "\n"
			if strings.HasSuffix(lines[oldItem.lineIdx], "\r\n") {
				nl = "\r\n"
			}
			lines[oldItem.lineIdx] = prefix + oldItem.match[1] + k.name + oldItem.match[3] + newItem.match[4] + oldItem.match[5] + nl
		} else {
			inserts[k.section] = append(inserts[k.section], marker+k.name+" = "+newItem.match[4]+"\n")
		}
	}

	// Work from the end of the file to its start, so that the positions stay
	// right. New tables go to the end, after the keys of the last table.
	end := len(lines)
	position := func(section string) int {
		if start, ok := starts[section]; ok {
			return start
		}
		return end + 1
	}
	for _, section := range slices.SortedFunc(maps.Keys(inserts), func(a, b string) int {
		return cmp.Or(position(b)-position(a), strings.Compare(a, b))
	}) {
		text := strings.Join(inserts[section], "")
		if start, ok := starts[section]; ok {
			lines = slices.Insert(lines, start, text)
		} else {
			lines = append(lines, "\n"+marker+"["+section+"]\n"+text)
		}
	}

	delete(found, codexWebSearch)
	delete(wanted, codexWebSearch)
	oldVals := make(map[string]string, len(found))
	for k, item := range found {
		oldVals[k.section+"."+k.name] = item.match[4]
	}
	newVals := make(map[string]string, len(wanted))
	for k, item := range wanted {
		newVals[k.section+"."+k.name] = item.match[4]
	}
	return []byte(strings.Join(lines, "")), oldVals, newVals, nil
}

// keepsWebSearch reports whether config.toml has another choice about web search
// than the one that setup would write.
func keepsWebSearch(raw []byte) bool {
	_, found, err := locateTOML(splitLinesPreserveEnd(string(raw)))
	item, ok := found[codexWebSearch]
	if err != nil || !ok {
		return false
	}
	if item.match == nil {
		return true
	}
	value, _ := decodeTOMLString(item.match[4])
	return value != "disabled"
}

func decodeTOMLString(raw string) (string, error) {
	if len(raw) >= 2 && raw[0] == '\'' && raw[len(raw)-1] == '\'' {
		return raw[1 : len(raw)-1], nil
	}
	var out string
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return "", err
	}
	return out, nil
}

func snapshotManaged(client string, values map[string]string, envBytes []byte) map[string]string {
	out := make(map[string]string, len(values)+1)
	for k, v := range values {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		out[k] = digestHex(buf.Bytes())
	}
	if client == "codex" {
		out["portico.env"] = digestHex(envBytes)
	}
	return out
}

func equalManagedMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func digestHex(data []byte) string {
	if data == nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func encodeJSONIndent(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func readRegularFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, setupError{msg: "Could not inspect configuration file; configure manually."}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, setupError{msg: "Config or backup is not a regular file; configure manually."}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, setupError{msg: "Could not read configuration file; check permissions."}
	}
	return data, nil
}

func atomicWriteFile(dir, target string, data []byte) error {
	return atomicWriteFileWithMode(dir, target, data, 0o600)
}

func atomicWriteFileWithMode(dir, target string, data []byte, perm os.FileMode) error {
	if data == nil {
		if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".portico-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(perm); err != nil {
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
	if err := os.Rename(tmpName, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func writeGroup(dir string, changes map[string][]byte, before map[string][]byte) error {
	written := make([]string, 0, len(changes))
	for p, data := range changes {
		written = append(written, p)
		if err := atomicWriteFile(dir, p, data); err != nil {
			for i := len(written) - 1; i >= 0; i-- {
				wp := written[i]
				_ = atomicWriteFile(dir, wp, before[wp])
			}
			return setupError{msg: "Could not write client configuration files; restored prior state."}
		}
	}
	return nil
}

func checkGatewayKey(base, key string, stdout, stderr io.Writer) {
	req, err := http.NewRequest(http.MethodGet, base+"/v1/models", nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+key)
	res, err := newHTTPClient(10 * time.Second).Do(req)
	if err != nil {
		fmt.Fprintln(stderr, "Could not verify the key with Portico. Check the gateway before running the client.")
		return
	}
	_ = res.Body.Close()
	if res.StatusCode >= 200 && res.StatusCode < 300 {
		fmt.Fprintln(stdout, "Portico accepted the personal key.")
	} else {
		fmt.Fprintln(stderr, "Could not verify the key with Portico. Check the gateway before running the client.")
	}
}

func redactCredentialHint(msg string) string {
	return keyPattern.ReplaceAllString(msg, "ptc_****")
}
