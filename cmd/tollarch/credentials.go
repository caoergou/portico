package main

import (
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/clientcfg"
)

type storedCredentials struct {
	GatewayURL     string   `json:"gateway_url"`
	Key            string   `json:"key"`
	DefaultModel   string   `json:"default_model,omitempty"`
	ModelNamed     bool     `json:"model_named,omitempty"` // the member chose it with --model
	ManagedClients []string `json:"managed_clients,omitempty"`
	AllowHTTP      bool     `json:"allow_http,omitempty"`
}

func resolveTollarchConfigDir(homeDir string) string {
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "tollarch")
	}
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(homeDir, "Library", "Application Support", "tollarch")
	case "windows":
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			return filepath.Join(appData, "tollarch")
		}
		return filepath.Join(homeDir, "AppData", "Roaming", "tollarch")
	default:
		return filepath.Join(homeDir, ".config", "tollarch")
	}
}

func credentialsFilePath(homeDir string) string {
	return filepath.Join(resolveTollarchConfigDir(homeDir), "credentials.json")
}

func resolveHarnessBackupRoot(homeDir string) string {
	xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if xdg == "" {
		xdg = filepath.Join(homeDir, ".config")
	}
	return filepath.Join(xdg, "tollarch", "backups")
}

func loadCredentials(homeDir string) (*storedCredentials, error) {
	dir := resolveTollarchConfigDir(homeDir)
	if dInfo, err := os.Lstat(dir); err == nil {
		if dInfo.Mode()&os.ModeSymlink != 0 || !dInfo.IsDir() {
			return nil, setupError{msg: "Tollarch config directory is a symlink or not a directory."}
		}
	}
	p := filepath.Join(dir, "credentials.json")
	info, err := os.Lstat(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, setupError{msg: "Could not inspect Tollarch credentials file."}
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, setupError{msg: "Tollarch credentials file must be a regular file, not a symlink."}
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return nil, setupError{msg: "Tollarch credentials file permissions are too open; run chmod 600 " + p + " or run tollarch login."}
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, setupError{msg: "Could not read Tollarch credentials file."}
	}
	var cred storedCredentials
	if err := json.Unmarshal(raw, &cred); err != nil {
		return nil, setupError{msg: "Tollarch credentials file is unreadable; run tollarch login."}
	}
	cred.GatewayURL = strings.TrimRight(strings.TrimSpace(cred.GatewayURL), "/")
	if cred.GatewayURL == "" || !keyPattern.MatchString(cred.Key) {
		return nil, setupError{msg: "Stored Tollarch credentials are invalid; run tollarch login."}
	}
	if _, ok := canonicalOrigin(cred.GatewayURL); !ok {
		return nil, setupError{msg: "Stored Tollarch gateway URL is invalid; run tollarch login."}
	}
	return &cred, nil
}

func saveCredentials(homeDir string, cred *storedCredentials) error {
	if cred == nil || !keyPattern.MatchString(cred.Key) {
		return setupError{msg: "Cannot save invalid Tollarch credentials."}
	}
	cred.GatewayURL = strings.TrimRight(strings.TrimSpace(cred.GatewayURL), "/")
	if _, ok := canonicalOrigin(cred.GatewayURL); !ok {
		return setupError{msg: "Cannot save invalid Tollarch gateway URL."}
	}
	dir := resolveTollarchConfigDir(homeDir)
	if dInfo, err := os.Lstat(dir); err == nil {
		if dInfo.Mode()&os.ModeSymlink != 0 || !dInfo.IsDir() {
			return setupError{msg: "Tollarch config directory is a symlink or not a directory."}
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return setupError{msg: "Could not create Tollarch config directory."}
	}
	if runtime.GOOS != "windows" {
		_ = os.Chmod(dir, 0o700)
	}
	p := filepath.Join(dir, "credentials.json")
	if info, err := os.Lstat(p); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular()) {
		return setupError{msg: "Tollarch credentials path is not a regular file."}
	}
	slices.Sort(cred.ManagedClients)
	cred.ManagedClients = slices.Compact(cred.ManagedClients)
	raw, err := encodeJSONIndent(cred)
	if err != nil {
		return setupError{msg: "Could not encode Tollarch credentials."}
	}
	if err := atomicWriteFileWithMode(dir, p, raw, 0o600); err != nil {
		return setupError{msg: "Could not save Tollarch credentials."}
	}
	return nil
}

func removeCredentials(homeDir string) error {
	p := credentialsFilePath(homeDir)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return setupError{msg: "Could not remove Tollarch credentials file."}
	}
	_ = os.Remove(gatewayHintPath(homeDir))
	return nil
}

func recordClientManaged(cred *storedCredentials, clients ...string) {
	if cred == nil {
		return
	}
	for _, c := range clients {
		c = strings.TrimSpace(c)
		if c == "" || c == "all" {
			continue
		}
		if !slices.Contains(cred.ManagedClients, c) {
			cred.ManagedClients = append(cred.ManagedClients, c)
		}
	}
	slices.Sort(cred.ManagedClients)
}

func unrecordClientManaged(cred *storedCredentials, clients ...string) {
	if cred == nil {
		return
	}
	removeSet := make(map[string]bool, len(clients))
	for _, c := range clients {
		removeSet[strings.TrimSpace(c)] = true
	}
	filtered := make([]string, 0, len(cred.ManagedClients))
	for _, existing := range cred.ManagedClients {
		if !removeSet[existing] {
			filtered = append(filtered, existing)
		}
	}
	cred.ManagedClients = filtered
}

func detectManagedClientsOnDisk(homeDir string, cred *storedCredentials) []string {
	seen := map[string]bool{}
	if cred != nil {
		for _, c := range cred.ManagedClients {
			if c != "" {
				seen[c] = true
			}
		}
	}
	backups := harnessOptions(homeDir)
	for client, harness := range map[string]string{"claude": "claude-code", "codex": "codex"} {
		info, err := os.Lstat(filepath.Join(homeDir, "."+client, ".tollarch-connect.json"))
		// Older versions of 'tollarch setup all' left a backup and no record.
		fromAll := seen[harness] && clientcfg.HasBackup(backups, harness)
		delete(seen, harness)
		delete(seen, client)
		if err == nil && info.Mode().IsRegular() || fromAll {
			seen[client] = true
		}
	}
	for _, harness := range []string{"opencode", "pi", "gemini-cli", "dsh"} {
		if seen[harness] && !clientcfg.HasBackup(backups, harness) {
			delete(seen, harness)
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return "", false
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host), true
}

func sameGatewayOrigin(a, b string) bool {
	oa, oka := canonicalOrigin(a)
	ob, okb := canonicalOrigin(b)
	return oka && okb && oa == ob
}
