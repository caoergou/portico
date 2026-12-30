package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

var (
	loginCodePattern = regexp.MustCompile(`^[2-9A-Z]{4}-[2-9A-Z]{4}$`)
	systemCleanRe    = regexp.MustCompile(`[^A-Za-z0-9 ._()+-]+`)

	// Replaced in tests.
	openBrowserFn = openBrowser
	loginPollUnit = time.Second
)

// gatewayHint is the gateway the installer came from. It holds no secret and
// lets the first 'tollarch login' run without an address.
type gatewayHint struct {
	GatewayURL string `json:"gateway_url"`
	AllowHTTP  bool   `json:"allow_http,omitempty"`
}

func gatewayHintPath(homeDir string) string {
	return filepath.Join(resolveTollarchConfigDir(homeDir), "gateway.json")
}

func loadGatewayHint(homeDir string) gatewayHint {
	raw, err := readRegularFile(gatewayHintPath(homeDir))
	var hint gatewayHint
	if err != nil || raw == nil || json.Unmarshal(raw, &hint) != nil || !validGatewayURL(hint.GatewayURL) {
		return gatewayHint{}
	}
	return hint
}

// checkConfigDir finds a problem with the key file before a key is issued.
func checkConfigDir(homeDir string) error {
	dir := resolveTollarchConfigDir(homeDir)
	if info, err := os.Lstat(dir); err == nil && (info.Mode()&os.ModeSymlink != 0 || !info.IsDir()) {
		return setupError{msg: "Tollarch config directory is a symlink or not a directory."}
	}
	if info, err := os.Lstat(credentialsFilePath(homeDir)); err == nil && !info.Mode().IsRegular() {
		return setupError{msg: "Tollarch credentials path is not a regular file."}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return setupError{msg: "Could not create Tollarch config directory."}
	}
	probe, err := os.CreateTemp(dir, ".tollarch-login-*")
	if err != nil {
		return setupError{msg: "Could not write to " + dir + "."}
	}
	_ = probe.Close()
	_ = os.Remove(probe.Name())
	return nil
}

func validGatewayURL(raw string) bool {
	if strings.ContainsFunc(raw, func(r rune) bool { return r <= ' ' || r >= 0x7f }) {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return false
	}
	_, ok := canonicalOrigin(raw)
	return ok
}

func isLoopbackHost(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

func runLoginCommand(args []string, homeDir string, stdin io.Reader, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("tollarch login", flag.ContinueOnError)
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	baseFlag := fs.String("base", "", "Tollarch gateway base URL")
	allowHTTP := fs.Bool("allow-http", false, "allow plain HTTP gateway connections on trusted networks")
	noBrowser := fs.Bool("no-browser", false, "print the link without opening a browser")
	saveGateway := fs.Bool("save-gateway", false, "save the gateway address for a later sign-in, then exit")
	if err := fs.Parse(normalizeFlags(args)); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stdout, buf.String())
			return nil
		}
		return setupError{msg: strings.TrimSpace(buf.String())}
	}
	if fs.NArg() > 0 {
		return setupError{msg: "Usage: tollarch login [--base URL] [--allow-http] [--no-browser]"}
	}

	// An unreadable key file is replaced by this sign-in.
	cred, _ := loadCredentials(homeDir)
	hint := loadGatewayHint(homeDir)
	base := strings.TrimRight(strings.TrimSpace(*baseFlag), "/")
	trusted := *allowHTTP
	switch {
	case base != "":
	case hint.GatewayURL != "":
		// A fresh install names the gateway the member is about to use.
		base, trusted = hint.GatewayURL, trusted || hint.AllowHTTP
	case cred != nil:
		base, trusted = cred.GatewayURL, trusted || cred.AllowHTTP
	default:
		base = strings.TrimRight(strings.TrimSpace(os.Getenv("TOLLARCH_BASE_URL")), "/")
	}
	if base == "" {
		return setupError{msg: "Add your gateway address: tollarch login --base https://your-gateway"}
	}
	if !validGatewayURL(base) {
		return setupError{msg: "The gateway address must be an http or https URL without a query."}
	}
	if strings.HasPrefix(strings.ToLower(base), "http://") && !trusted {
		return setupError{msg: "Use an HTTPS gateway, or rerun with --allow-http on a trusted network."}
	}
	if *saveGateway {
		if err := checkConfigDir(homeDir); err != nil {
			return err
		}
		raw, err := encodeJSONIndent(gatewayHint{GatewayURL: base, AllowHTTP: trusted})
		if err != nil {
			return setupError{msg: "Could not save the gateway address."}
		}
		if err := atomicWriteFileWithMode(resolveTollarchConfigDir(homeDir), gatewayHintPath(homeDir), raw, 0o600); err != nil {
			return setupError{msg: "Could not save the gateway address."}
		}
		return nil
	}
	next, err := signIn(base, trusted, homeDir, cred, !*noBrowser, stdout, stderr)
	if err != nil {
		return err
	}
	if out, ok := stdout.(*os.File); ok && isTerminal(stdin) && isTerminal(out) && offerSetup(next, homeDir, stdin, stdout, stderr) {
		return nil
	}
	fmt.Fprintln(stdout, "Next: tollarch setup claude (or codex, opencode, pi, gemini-cli, dsh)")
	return nil
}

// The program each client that tollarch sets up is started with.
var clientPrograms = []struct{ client, program, name string }{
	{"claude", "claude", "Claude Code"},
	{"codex", "codex", "Codex"},
	{"opencode", "opencode", "OpenCode"},
	{"pi", "pi", "Pi"},
	{"gemini-cli", "gemini", "Gemini CLI"},
	{"dsh", "dsh", "DeepSeek Harness"},
}

// offerSetup asks, for each client on this computer that tollarch has not set up
// yet, whether to run 'tollarch setup' for it. Only a typed yes changes a file.
// Ctrl-C at a question skips the rest: the member is signed in already.
// It reports whether a client was set up.
func offerSetup(cred *storedCredentials, homeDir string, stdin io.Reader, stdout, stderr io.Writer) bool {
	managed := detectManagedClientsOnDisk(homeDir, cred)
	answers := bufio.NewScanner(stdin)
	interrupted := make(chan os.Signal, 1)
	defer signal.Stop(interrupted)
	asked, done := false, false
	for _, c := range clientPrograms {
		if _, err := exec.LookPath(c.program); err != nil || slices.Contains(managed, c.client) {
			continue
		}
		// Before the question appears: a Ctrl-C that follows it at once would
		// otherwise end the program, or be lost where the shell ignores SIGINT.
		signal.Notify(interrupted, os.Interrupt, syscall.SIGTERM)
		if !asked {
			fmt.Fprintln(stdout, "\ntollarch can set up the clients on this computer. It backs up their settings; 'tollarch reset <client>' restores them.")
			asked = true
		}
		fmt.Fprintf(stdout, "Set up %s now? [y/N] ", c.name)
		answered := make(chan bool, 1)
		go func() { answered <- answers.Scan() }()
		ok := false
		select {
		case ok = <-answered:
			// Both can be ready at once; Ctrl-C wins.
			select {
			case <-interrupted:
				ok = false
			default:
			}
		case <-interrupted:
		}
		signal.Stop(interrupted) // Ctrl-C stops a running setup as usual.
		if !ok {
			fmt.Fprintln(stdout)
			break
		}
		if answer := strings.ToLower(strings.TrimSpace(answers.Text())); answer != "y" && answer != "yes" {
			continue
		}
		err := executeSetupOrRestore(cred.GatewayURL, c.client, "apply", false, cred.AllowHTTP, homeDir, cred, "", "", nil, strings.NewReader(""), stdout, stderr)
		if err != nil {
			fmt.Fprintln(stderr, redactCredentialHint(err.Error()))
			continue
		}
		done = true
		// The setup recorded the client and its model in the saved credentials.
		if saved, err := loadCredentials(homeDir); err == nil && saved != nil {
			cred = saved
		}
	}
	return done
}

type loginStart struct {
	Code      string `json:"code"`
	Secret    string `json:"secret"`
	ExpiresIn int    `json:"expires_in"`
	Interval  int    `json:"interval"`
}

type loginResult struct {
	Status  string `json:"status"`
	Key     string `json:"key"`
	Account string `json:"account"`
}

// signIn shows a link, waits for the member to allow it in a browser and saves
// the key. The secret that collects the key never leaves this process except
// in the body of a request to the same gateway.
func signIn(base string, allowHTTP bool, homeDir string, cred *storedCredentials, browser bool, stdout, stderr io.Writer) (*storedCredentials, error) {
	if !validGatewayURL(base) {
		return nil, setupError{msg: "The gateway address must be an http or https URL without a query."}
	}
	if err := checkConfigDir(homeDir); err != nil {
		return nil, err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if u, err := url.Parse(base); err == nil && strings.EqualFold(u.Scheme, "http") && !isLoopbackHost(u.Hostname()) {
		fmt.Fprintln(stderr, "Warning: this gateway uses HTTP. Anyone on the network path can read your key.")
	}
	var start loginStart
	status, _, err := loginPost(ctx, base, "/connect/login", map[string]string{"name": safeHostname(), "system": systemName()}, &start)
	switch {
	case ctx.Err() != nil:
		return nil, setupError{msg: "Sign-in cancelled. No key was saved."}
	case err != nil:
		return nil, setupError{msg: "Could not reach Tollarch at " + base + ". Check the address and your network."}
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		return nil, setupError{msg: "This gateway does not support 'tollarch login'. Ask your administrator to update Tollarch."}
	case status == http.StatusTooManyRequests:
		return nil, setupError{msg: "Too many sign-ins from this network. Try again in a few minutes."}
	case status != http.StatusCreated:
		return nil, setupError{msg: fmt.Sprintf("Could not start the sign-in (HTTP %d).", status)}
	case !loginCodePattern.MatchString(start.Code) || !codePattern.MatchString(start.Secret) || start.ExpiresIn <= 0 || start.ExpiresIn > 3600:
		return nil, setupError{msg: "Tollarch returned an unexpected sign-in response."}
	}

	// Built from the configured address; nothing the gateway sends becomes a link.
	link := base + "/cli/login?code=" + start.Code
	fmt.Fprintln(stdout, "Confirm the sign-in in your browser:")
	fmt.Fprintln(stdout, link)
	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "Code %s, valid for %d minutes\n", start.Code, max(1, start.ExpiresIn/60))
	fmt.Fprintln(stdout, "Waiting for confirmation...")
	if browser {
		openBrowserFn(link)
	}

	result, err := waitForLogin(ctx, base, start)
	if err != nil {
		return nil, err
	}
	next := &storedCredentials{GatewayURL: base, Key: result.Key,
		AllowHTTP: allowHTTP && strings.HasPrefix(strings.ToLower(base), "http://")}
	if cred != nil && sameGatewayOrigin(cred.GatewayURL, base) {
		next.ManagedClients = slices.Clone(cred.ManagedClients)
		next.DefaultModel, next.ModelNamed = cred.DefaultModel, cred.ModelNamed
	}
	if err := saveCredentials(homeDir, next); err != nil {
		return nil, setupError{msg: err.Error() + " Revoke the unused key under Personal keys, then run 'tollarch login' again."}
	}
	_ = os.Remove(gatewayHintPath(homeDir))
	fmt.Fprintf(stdout, "Signed in as %s.\n", printable(result.Account))
	if len(next.ManagedClients) > 0 {
		fmt.Fprintf(stdout, "Still using the key saved before: %s. Run tollarch setup for each to switch.\n", strings.Join(next.ManagedClients, ", "))
	}
	if cred != nil {
		fmt.Fprintln(stdout, "The key saved before was not revoked. You can revoke it under Personal keys.")
	}
	return next, nil
}

func waitForLogin(ctx context.Context, base string, start loginStart) (loginResult, error) {
	secret := map[string]string{"secret": start.Secret}
	deadline := time.Now().Add(time.Duration(start.ExpiresIn) * loginPollUnit)
	interval := time.Duration(min(max(start.Interval, 1), 30)) * loginPollUnit
	for {
		var out loginResult
		status, retryAfter, err := loginPost(ctx, base, "/connect/login/poll", secret, &out)
		if ctx.Err() != nil {
			return loginResult{}, cancelLogin(base, secret)
		}
		switch {
		case err != nil || status >= 500 || status == http.StatusTooManyRequests:
			// The gateway may be restarting. Keep asking until the link expires.
		case status == http.StatusCreated && keyPattern.MatchString(out.Key):
			return out, nil
		case status == http.StatusOK && out.Status == "pending":
		case status == http.StatusOK && out.Status == "denied":
			return loginResult{}, setupError{msg: "Sign-in denied. No key was saved."}
		case status == http.StatusOK && out.Status == "expired":
			return loginResult{}, errLoginExpired
		case status == http.StatusOK && out.Status == "cancelled":
			return loginResult{}, setupError{msg: "Sign-in cancelled. No key was saved."}
		case status == http.StatusOK && out.Status == "used":
			return loginResult{}, errLoginUsed
		default:
			return loginResult{}, setupError{msg: fmt.Sprintf("Sign-in failed (HTTP %d). No key was saved.", status)}
		}
		if !time.Now().Before(deadline) {
			return loginResult{}, errLoginExpired
		}
		wait := time.NewTimer(max(interval, time.Duration(min(retryAfter, 60))*loginPollUnit))
		select {
		case <-ctx.Done():
			wait.Stop()
			return loginResult{}, cancelLogin(base, secret)
		case <-wait.C:
		}
	}
}

var (
	errLoginExpired = setupError{msg: "The sign-in link expired. No key was saved. Run 'tollarch login' again."}
	// The answer with the key was lost on the way, or another process has it.
	errLoginUsed = setupError{msg: "This sign-in was already used. No key was saved. Revoke its key under Personal keys, then run 'tollarch login' again."}
)

// cancelLogin ends the sign-in on the gateway so the link stops working.
func cancelLogin(base string, secret map[string]string) error {
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	var out loginResult
	if status, _, err := loginPost(ctx, base, "/connect/login/cancel", secret, &out); err == nil && status == http.StatusOK && out.Status == "used" {
		return errLoginUsed
	}
	return setupError{msg: "Sign-in cancelled. No key was saved."}
}

func loginPost(ctx context.Context, base, path string, body, out any) (status, retryAfter int, err error) {
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+path, bytes.NewReader(raw))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := newHTTPClient(20 * time.Second).Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer res.Body.Close()
	retryAfter, _ = strconv.Atoi(res.Header.Get("Retry-After"))
	data, err := io.ReadAll(io.LimitReader(res.Body, 64*1024))
	if err != nil {
		return 0, 0, err
	}
	if res.StatusCode == http.StatusOK || res.StatusCode == http.StatusCreated {
		if err := json.Unmarshal(data, out); err != nil {
			return 0, 0, err
		}
	}
	return res.StatusCode, max(retryAfter, 0), nil
}

// printable drops control and formatting characters from text the gateway sent.
func printable(s string) string {
	out := []rune(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, s))
	return string(out[:min(len(out), 120)])
}

// systemName is shown on the confirmation page, for example "Ubuntu 24.04".
func systemName() string {
	name := ""
	switch runtime.GOOS {
	case "darwin":
		name = "macOS"
		if out, err := exec.Command("/usr/bin/sw_vers", "-productVersion").Output(); err == nil {
			name += " " + string(out)
		}
	case "windows":
		name = "Windows"
	default:
		if raw, err := os.ReadFile("/etc/os-release"); err == nil {
			for line := range strings.Lines(string(raw)) {
				if value, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
					name = strings.Trim(value, `"'`)
				}
			}
		}
	}
	name = strings.TrimLeft(systemCleanRe.ReplaceAllString(name, " "), " ._()+-")
	name = strings.TrimSpace(name[:min(len(name), 64)])
	if name == "" {
		return runtime.GOOS
	}
	return name
}

// openBrowser is best effort: the link is already on screen, so failure is
// silent. The link is one argument to a fixed program and never reaches a shell.
func openBrowser(link string) {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("/usr/bin/open", link)
	case "windows":
		cmd = exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", link)
	default:
		// Without a desktop xdg-open would start a text browser in this terminal.
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		cmd = exec.Command("xdg-open", link)
	}
	if cmd.Start() == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// isTerminal reports whether a person can answer on this input.
func isTerminal(stdin io.Reader) bool {
	f, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(info, null)
}
