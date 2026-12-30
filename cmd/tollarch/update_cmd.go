package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

var (
	sha256HexRe      = regexp.MustCompile(`^[0-9a-f]{64}$`)
	executablePathFn = os.Executable
)

type updateManifest struct {
	Available bool `json:"available"`
	Targets   []struct {
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		Filename string `json:"filename"`
		URL      string `json:"url"`
		SHA256   string `json:"sha256"`
	} `json:"targets"`
}

func runUpdateCommand(args []string, homeDir string, stdout io.Writer) error {
	fs := flag.NewFlagSet("tollarch update", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	baseFlag := fs.String("base", "", "Tollarch gateway base URL")
	allowHTTP := fs.Bool("allow-http", false, "allow plain HTTP gateway connections on trusted networks")
	if err := fs.Parse(normalizeFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprintln(stdout, "Usage: tollarch update [--base URL] [--allow-http]")
			return nil
		}
		return setupError{msg: strings.TrimSpace(buf.String())}
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Usage: tollarch update [--base URL] [--allow-http]"}
	}

	cred, err := loadCredentials(homeDir)
	if err != nil {
		return err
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
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("TOLLARCH_BASE_URL")), "/")
	}
	if base == "" {
		return setupError{msg: "Specify --base https://your-gateway or run 'tollarch login' first."}
	}
	trustedHTTP := *allowHTTP || hintedHTTP || (!explicitBase && cred != nil && cred.AllowHTTP && cred.GatewayURL == base)
	if strings.HasPrefix(strings.ToLower(base), "http://") && !trustedHTTP {
		return setupError{msg: "Use an HTTPS gateway, or rerun with --allow-http on a trusted network."}
	}

	execRaw, err := executablePathFn()
	if err != nil || strings.TrimSpace(execRaw) == "" {
		return setupError{msg: "Could not locate installed tollarch binary path."}
	}
	execPath, err := filepath.EvalSymlinks(execRaw)
	if err != nil {
		execPath = execRaw
	}

	client := newHTTPClient(60 * time.Second)
	manBytes, err := fetchPublicBytes(client, base+"/connect/bin/manifest.json", 1024*1024)
	if err != nil {
		return err
	}
	var man updateManifest
	if err := json.Unmarshal(manBytes, &man); err != nil {
		return setupError{msg: "Gateway returned malformed binary manifest."}
	}
	if !man.Available {
		return setupError{msg: "This gateway does not publish tollarch binaries for self-update."}
	}

	var targetURL, targetFilename, manifestSHA string
	for _, t := range man.Targets {
		if t.OS == runtime.GOOS && t.Arch == runtime.GOARCH {
			targetURL = t.URL
			targetFilename = t.Filename
			manifestSHA = strings.ToLower(strings.TrimSpace(t.SHA256))
			break
		}
	}
	if targetFilename == "" || !sha256HexRe.MatchString(manifestSHA) {
		return setupError{msg: fmt.Sprintf("No tollarch binary published for %s/%s.", runtime.GOOS, runtime.GOARCH)}
	}
	if !strings.HasPrefix(targetURL, "/connect/bin/") {
		return setupError{msg: "Gateway binary manifest returned an invalid download path."}
	}

	sumsBytes, err := fetchPublicBytes(client, base+"/connect/bin/SHA256SUMS", 1024*1024)
	if err != nil {
		return err
	}
	sumsSHA := parseSHA256Sums(string(sumsBytes), targetFilename)
	if !sha256HexRe.MatchString(sumsSHA) || sumsSHA != manifestSHA {
		return setupError{msg: "Gateway SHA256SUMS did not match manifest.json; aborting update."}
	}

	if curBytes, rErr := os.ReadFile(execPath); rErr == nil {
		if digestHex(curBytes) == manifestSHA {
			fmt.Fprintf(stdout, "tollarch is already up to date (%s, sha256:%s).\n", Version, manifestSHA[:12])
			return nil
		}
	}

	dlBytes, err := fetchPublicBytes(client, base+targetURL, 128*1024*1024)
	if err != nil {
		return err
	}
	actualSHA := digestHex(dlBytes)
	if actualSHA != manifestSHA {
		return setupError{msg: fmt.Sprintf("SHA-256 checksum verification failed for %s; aborting update.", targetFilename)}
	}

	if err := atomicReplaceExecutable(execPath, dlBytes); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Updated tollarch at %s (sha256:%s).\n", execPath, actualSHA[:12])
	return nil
}

func fetchPublicBytes(client *http.Client, urlStr string, limit int64) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, urlStr, nil)
	if err != nil {
		return nil, setupError{msg: "Could not build update request."}
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, setupError{msg: "Could not reach Tollarch gateway for update."}
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 && res.StatusCode < 400 {
		return nil, setupError{msg: fmt.Sprintf("Update failed (HTTP %d). Redirects are refused.", res.StatusCode)}
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, setupError{msg: fmt.Sprintf("Update download failed (HTTP %d).", res.StatusCode)}
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return nil, setupError{msg: "Could not read update payload from gateway."}
	}
	return raw, nil
}

func parseSHA256Sums(content, filename string) string {
	for _, line := range strings.Split(content, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && strings.TrimPrefix(fields[1], "*") == filename {
			return strings.ToLower(fields[0])
		}
	}
	return ""
}

func atomicReplaceExecutable(targetPath string, data []byte) error {
	dir := filepath.Dir(targetPath)
	tmp, err := os.CreateTemp(dir, ".tollarch-update-*")
	if err != nil {
		return setupError{msg: "Could not write update in " + dir + " (check directory permissions)."}
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o755); err != nil {
		_ = tmp.Close()
		return setupError{msg: "Could not set executable permissions on updated tollarch binary."}
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return setupError{msg: "Could not write updated tollarch binary."}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return setupError{msg: "Could not flush updated tollarch binary."}
	}
	if err := tmp.Close(); err != nil {
		return setupError{msg: "Could not finalize updated tollarch binary."}
	}

	if runtime.GOOS == "windows" {
		oldPath := targetPath + ".old"
		_ = os.Remove(oldPath)
		if _, statErr := os.Stat(targetPath); statErr == nil {
			if err := os.Rename(targetPath, oldPath); err != nil {
				return setupError{msg: "Could not move running tollarch.exe aside for update."}
			}
			if err := os.Rename(tmpName, targetPath); err != nil {
				_ = os.Rename(oldPath, targetPath)
				return setupError{msg: "Could not replace tollarch.exe during update."}
			}
			cleanup = false
			_ = os.Remove(oldPath)
			return nil
		}
	}
	if err := os.Rename(tmpName, targetPath); err != nil {
		return setupError{msg: "Could not replace tollarch binary in " + dir + "."}
	}
	cleanup = false
	return nil
}
