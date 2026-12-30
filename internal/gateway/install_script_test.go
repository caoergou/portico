//go:build unix

package gateway

import (
	"bufio"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Runs a command on a terminal of its own and types the given answers to the
// questions of tollarch, then "n".
const ptyRunner = `
import os, pty, sys
pid, fd = pty.fork()
if pid == 0:
    os.execvp("sh", ["sh", "-c", sys.argv[1]])
answers, seen = sys.argv[2:], b""
while True:
    try:
        data = os.read(fd, 4096)
    except OSError:
        break
    if not data:
        break
    os.write(1, data)
    seen += data
    while b"[y/N] " in seen:
        seen = seen.split(b"[y/N] ", 1)[1]
        answer = (answers.pop(0) if answers else "n").encode()
        os.write(fd, answer if answer == b"\x03" else answer + b"\n")
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
`

type installEnv struct {
	t       *testing.T
	gateway *Gateway
	handler http.Handler
	base    string
	bob     *http.Cookie
	path    string
	// broken replaces the answer to a path of /connect/bin/.
	broken atomic.Value
}

// newInstallEnv serves the real installer, the real tollarch and the real sign-in.
func newInstallEnv(t *testing.T) *installEnv {
	t.Helper()
	e := &installEnv{t: t}
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	e.gateway, e.handler, e.bob = g, h, bob
	g.ConnectBinDir = t.TempDir()
	bin := filepath.Join(g.ConnectBinDir, "tollarch-"+runtime.GOOS+"-"+runtime.GOARCH)
	if out, err := exec.Command("go", "build", "-o", bin, "../../cmd/tollarch").CombinedOutput(); err != nil {
		t.Fatalf("build tollarch: %v: %s", err, out)
	}
	e.broken.Store(http.HandlerFunc(nil))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if broken := e.broken.Load().(http.HandlerFunc); broken != nil && strings.HasPrefix(r.URL.Path, "/connect/bin/") && !strings.Contains(r.URL.Path, "json") {
			broken(w, r)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	g.Cfg.PublicURL, e.base = srv.URL, srv.URL

	// Only the basic tools and two clients: a clean computer.
	e.path = t.TempDir()
	for _, tool := range []string{"sh", "bash", "curl", "sha256sum", "shasum", "awk", "tr", "grep", "mktemp", "chmod", "rm", "uname", "dirname", "mkdir", "cp", "mv", "cat"} {
		if p, err := exec.LookPath(tool); err == nil {
			_ = os.Symlink(p, filepath.Join(e.path, tool))
		}
	}
	e.program("claude", "exit 0")
	e.program("codex", "exit 0")
	return e
}

func (e *installEnv) program(name, body string) {
	e.t.Helper()
	path := filepath.Join(e.path, name)
	_ = os.Remove(path)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		e.t.Fatal(err)
	}
}

func (e *installEnv) line(flags string) string {
	return strings.TrimSpace("curl -fsS " + e.base + "/install.sh | sh -s -- --allow-http " + flags)
}

func (e *installEnv) env(home, shell string) []string {
	return []string{"HOME=" + home, "SHELL=" + shell, "PATH=" + e.path}
}

// pipe runs the line without any terminal and fails when it does not end soon.
func (e *installEnv) pipe(line string, env []string) (string, error) {
	e.t.Helper()
	cmd := exec.Command("sh", "-c", line)
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	timer := time.AfterFunc(60*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// terminal runs the line on a terminal and decides the sign-in when its link appears.
func (e *installEnv) terminal(line string, env []string, decision string, answers ...string) (string, error) {
	e.t.Helper()
	python, err := exec.LookPath("python3")
	if err != nil {
		e.t.Fatal(err)
	}
	cmd := exec.Command(python, append([]string{"-I", "-c", ptyRunner, line}, answers...)...)
	cmd.Env = env
	out, err := cmd.StdoutPipe()
	if err != nil {
		e.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		e.t.Fatal(err)
	}
	timer := time.AfterFunc(60*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	var printed strings.Builder
	for lines := bufio.NewScanner(out); lines.Scan(); {
		text := strings.TrimRight(lines.Text(), "\r")
		printed.WriteString(text + "\n")
		if code, ok := strings.CutPrefix(text, e.base+"/cli/login?code="); ok {
			w := cliLoginCall(e.handler, "/portal/api/cli-login/"+decision, "192.0.2.50", codeBody(code), func(r *http.Request) {
				r.Header.Set("Origin", e.base)
				r.AddCookie(e.bob)
			})
			if w.Code != http.StatusNoContent {
				e.t.Errorf("%s: %d %s", decision, w.Code, w.Body)
			}
		}
	}
	return printed.String(), cmd.Wait()
}

func wantLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q in:\n%s", line, out)
		}
	}
}

func readText(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestInstallLineInstallsSignsInAndOffersClients(t *testing.T) {
	e := newInstallEnv(t)
	home := t.TempDir()
	profile := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(profile, []byte("alias ll='ls -l'"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := e.terminal(e.line(""), e.env(home, "/bin/bash"), "allow", "y", "")
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	const added = "export PATH=\"$HOME/.local/bin:$PATH\""
	wantLines(t, out, "Installed: "+home+"/.local/bin/tollarch\n", "Added to PATH in "+profile+"\n", "Signed in as Bob.",
		"Set up Claude Code now? [y/N] ", "Set up Codex now? [y/N] ", "New terminals find tollarch. To use it in this one, run:\n  "+added)
	if want := "alias ll='ls -l'\n# Added by the tollarch installer\n" + added + "\n"; readText(t, profile) != want {
		t.Fatalf("profile:\n%s", readText(t, profile))
	}
	// Only the client that got a yes has new settings, and no secret was shown.
	settings := readText(t, filepath.Join(home, ".claude", "settings.json"))
	keys := e.gateway.Access.ListKeys("bob")
	if len(keys) != 1 || !strings.Contains(settings, strings.TrimSuffix(keys[0].Prefix, "…")) {
		t.Fatalf("Claude Code is not set up with the new key: %d keys", len(keys))
	}
	if _, err := os.Stat(filepath.Join(home, ".codex")); !os.IsNotExist(err) {
		t.Fatal("Codex was changed without a yes")
	}
	if strings.Contains(out, "tla_") {
		t.Fatal("the installer printed a key")
	}

	// A new terminal finds tollarch and is signed in.
	for shell, file := range map[string]string{"bash": ".bashrc", "zsh": ".zshrc"} {
		program, err := exec.LookPath(shell)
		if err != nil {
			t.Logf("%s is not installed", shell)
			continue
		}
		if shell == "zsh" {
			if out, err := e.pipe(e.line(""), e.env(home, program)); err != nil || !strings.Contains(out, filepath.Join(home, file)) {
				t.Fatalf("zsh: %v\n%s", err, out)
			}
		}
		if out, err := e.pipe(program+" -ic 'tollarch status'", e.env(home, program)); err != nil || !strings.Contains(out, "Account: Bob (bob)") {
			t.Fatalf("status in a new %s: %v\n%s", shell, err, out)
		}
	}

	// So does a login shell, as over SSH.
	if out, err := e.pipe("/bin/bash -lc 'tollarch status'", e.env(home, "/bin/bash")); err != nil || !strings.Contains(out, "Account: Bob (bob)") {
		t.Fatalf("status in a login shell: %v\n%s", err, out)
	}

	// Running the line again updates tollarch and changes nothing else.
	before := readText(t, profile)
	out, err = e.terminal(e.line(""), e.env(home, "/bin/bash"), "allow", "y", "y")
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	wantLines(t, out, "Already added to PATH in "+profile, "Already signed in.\nNext: tollarch setup claude")
	if strings.Contains(out, "[y/N]") || strings.Contains(out, "/cli/login") || readText(t, profile) != before || len(e.gateway.Access.ListKeys("bob")) != 1 {
		t.Fatalf("the second run asked or changed something:\n%s", out)
	}
}

// Ctrl-C at the question about a client comes after the sign-in.
func TestInstallLineInterruptedAtAClient(t *testing.T) {
	e := newInstallEnv(t)
	home := t.TempDir()
	// The shell around the line gets Ctrl-C too; an interactive one goes on.
	out, err := e.terminal("trap : INT; "+e.line(""), e.env(home, "/bin/bash"), "allow", "\x03")
	if err != nil || strings.Contains(out, "To sign in, run") || strings.Count(out, "[y/N]") != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
	wantLines(t, out, "Signed in as Bob.", "Next: tollarch setup claude", "New terminals find tollarch")
	if _, err := os.Stat(filepath.Join(home, ".claude")); !os.IsNotExist(err) {
		t.Fatal("changed a client")
	}
}

func TestInstallLineEndsWithANextStep(t *testing.T) {
	e := newInstallEnv(t)
	noChange := func(home string) {
		t.Helper()
		if _, err := os.Stat(filepath.Join(home, ".bashrc")); !os.IsNotExist(err) {
			t.Fatal("changed the profile")
		}
	}
	t.Run("without a terminal", func(t *testing.T) {
		home := t.TempDir()
		out, err := e.pipe(e.line(""), e.env(home, "/bin/bash"))
		if err != nil || !strings.HasSuffix(out, "\nNext: tollarch login\n") || strings.Contains(out, "/cli/login") {
			t.Fatalf("%v\n%s", err, out)
		}
		readText(t, filepath.Join(home, ".bashrc"))
	})
	t.Run("output to a file", func(t *testing.T) {
		out, err := e.terminal(e.line("")+` >"$HOME/out"; cat "$HOME/out"`, e.env(t.TempDir(), "/bin/bash"), "allow")
		if err != nil || !strings.HasSuffix(out, "\nNext: tollarch login\n") || strings.Contains(out, "/cli/login") {
			t.Fatalf("waited for a link nobody sees: %v\n%s", err, out)
		}
	})
	t.Run("no login and no profile", func(t *testing.T) {
		home := t.TempDir()
		out, err := e.terminal(e.line("--no-login --no-modify-path"), e.env(home, "/bin/bash"), "allow")
		if err != nil || !strings.HasSuffix(out, "\nNext: tollarch login\n") || strings.Contains(out, "/cli/login") {
			t.Fatalf("%v\n%s", err, out)
		}
		wantLines(t, out, "tollarch is not on your PATH", "  export PATH=\"$HOME/.local/bin:$PATH\"")
		noChange(home)
	})
	t.Run("denied", func(t *testing.T) {
		home := t.TempDir()
		out, err := e.terminal(e.line(""), e.env(home, "/bin/bash"), "deny")
		if err == nil {
			t.Fatalf("a denied sign-in succeeded:\n%s", out)
		}
		wantLines(t, out, "Sign-in denied. No key was saved.", "tollarch is installed. To sign in, run: tollarch login")
	})
	t.Run("already on PATH", func(t *testing.T) {
		home := t.TempDir()
		env := e.env(home, "/bin/bash")
		env[2] += ":" + home + "/.local/bin"
		out, err := e.pipe(e.line(""), env)
		if err != nil || strings.Contains(out, "export PATH") {
			t.Fatalf("%v\n%s", err, out)
		}
		noChange(home)
	})
}

// Serve the correct hashes under retired names. Neither installer should
// request a binary without a checksum for its current name.
func (e *installEnv) retiredChecksums(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/connect/bin/SHA256SUMS" {
		e.t.Errorf("unexpected download with only retired checksums: %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	sums := httptest.NewRecorder()
	e.handler.ServeHTTP(sums, r)
	if sums.Code != http.StatusOK || !strings.Contains(sums.Body.String(), "  tollarch-") {
		e.t.Errorf("missing checksums: %d %s", sums.Code, sums.Body)
	}
	_, _ = io.WriteString(w, strings.ReplaceAll(sums.Body.String(), "  tollarch-", "  tollarch-connect-"))
}

func TestInstallLineRefusals(t *testing.T) {
	e := newInstallEnv(t)
	for name, tc := range map[string]struct {
		line   string
		broken http.HandlerFunc
		want   string
	}{
		"plain HTTP":       {"curl -fsS " + e.base + "/install.sh | sh", nil, "--allow-http"},
		"unknown option":   {e.line("--client claude"), nil, "Use --allow-http, --no-login or --no-modify-path."},
		"retired checksum": {e.line(""), e.retiredChecksums, "Native tollarch binary is unavailable"},
		"wrong checksum": {e.line(""), func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
				e.handler.ServeHTTP(w, r)
				return
			}
			_, _ = io.WriteString(w, "another program")
		}, "SHA-256 checksum verification failed"},
		"redirect": {e.line(""), func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/elsewhere"+r.URL.Path, http.StatusFound)
		}, "Native tollarch binary is unavailable"},
	} {
		t.Run(name, func(t *testing.T) {
			e.broken.Store(tc.broken)
			defer e.broken.Store(http.HandlerFunc(nil))
			home := t.TempDir()
			out, err := e.pipe(tc.line, e.env(home, "/bin/bash"))
			if err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("%v\n%s", err, out)
			}
			if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
				t.Fatalf("a refused installation left %v", files)
			}
		})
	}
}

func TestInstallLineChoosesTheProfile(t *testing.T) {
	e := newInstallEnv(t)
	const line = "export PATH=\"$HOME/.local/bin:$PATH\"\n"
	for name, tc := range map[string]struct {
		shell, existing, content, want, text string
		env                                  []string
		mac                                  bool
	}{
		"zsh":                 {shell: "/bin/zsh", want: ".zshrc", text: line},
		"zsh folder":          {shell: "/bin/zsh", want: "z/.zshrc", text: line, env: []string{"ZDOTDIR=$HOME/z"}},
		"fish":                {shell: "/usr/bin/fish", want: ".config/fish/config.fish", text: "set -gx PATH \"$HOME/.local/bin\" $PATH\n"},
		"sh":                  {shell: "/bin/sh", want: ".profile", text: line},
		"macOS bash":          {shell: "/bin/bash", want: ".bash_profile", text: line, mac: true},
		"macOS bash, profile": {shell: "/bin/bash", existing: ".profile", want: ".profile", text: line, mac: true},
		"bash":                {shell: "/bin/bash", want: ".bashrc,.profile", text: line},
		"bash, linked":        {shell: "/bin/bash", existing: ".profile", content: ". ~/.bashrc\n", want: ".bashrc", text: line},
		"bash, own login":     {shell: "/bin/bash", existing: ".bash_profile", want: ".bash_profile,.bashrc", text: line},
		"own folder":          {shell: "/bin/bash", want: ".bashrc,.profile", text: "export PATH=\"$HOME/my tools/bin:$PATH\"\n", env: []string{"TOLLARCH_INSTALL_DIR=$HOME/my tools/bin"}},
		"unsafe folder":       {shell: "/bin/bash", env: []string{"TOLLARCH_INSTALL_DIR=$HOME/$(x)/bin"}},
		"unknown shell":       {shell: "/usr/bin/nu"},
		"no shell":            {},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			env := e.env(home, tc.shell)
			for _, item := range tc.env {
				env = append(env, strings.Replace(item, "$HOME", home, 1))
			}
			if tc.existing != "" {
				if err := os.WriteFile(filepath.Join(home, tc.existing), []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.mac {
				// macOS downloads another build; the bytes do not matter without a sign-in.
				e.program("uname", `[ "$1" = -m ] && echo arm64 || echo Darwin`)
				defer func() { _ = os.Remove(filepath.Join(e.path, "uname")) }()
				mac := filepath.Join(e.gateway.ConnectBinDir, "tollarch-darwin-arm64")
				if err := os.WriteFile(mac, []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			} else if real, err := exec.LookPath("uname"); err == nil {
				_ = os.Remove(filepath.Join(e.path, "uname"))
				_ = os.Symlink(real, filepath.Join(e.path, "uname"))
			}
			for range 2 {
				if out, err := e.pipe(e.line(""), env); err != nil || (tc.want == "") != strings.Contains(out, "tollarch is not on your PATH") {
					t.Fatalf("%v\n%s", err, out)
				}
			}
			var changed []string
			_ = filepath.WalkDir(home, func(path string, d os.DirEntry, err error) error {
				if err == nil && d.Type().IsRegular() && strings.Contains(readText(t, path), "tollarch installer") && filepath.Base(path) != "tollarch" {
					changed = append(changed, strings.TrimPrefix(path, home+"/"))
				}
				return nil
			})
			if strings.Join(changed, ",") != tc.want {
				t.Fatalf("changed %v, want %q", changed, tc.want)
			}
			for _, file := range changed {
				if got := readText(t, filepath.Join(home, file)); got != "# Added by the tollarch installer\n"+tc.text {
					t.Fatalf("%s:\n%s", file, got)
				}
			}
		})
	}
}

func TestInstallScriptIsTheConnectScript(t *testing.T) {
	g, h, _, _ := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 || w.Header().Get("Cache-Control") != "no-store" || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
			w.Header().Get("X-Tollarch-Request-Id") == "" || strings.Contains(w.Body.String(), "@@TOLLARCH") {
			t.Fatalf("GET %s = %d %v", path, w.Code, w.Header())
		}
		return w.Body.String()
	}
	for path, entry := range map[string]string{"sh": "entry='%s'", "ps1": "$entry = '%s'"} {
		install, connect := get("/install."+path), get("/connect."+path)
		if strings.Contains(install, "tollarch-connect-") || strings.Contains(connect, "tollarch-connect-") {
			t.Errorf("the %s scripts still name retired binaries", path)
		}
		as := func(name string) string { return strings.Replace(entry, "%s", name, 1) }
		if !strings.Contains(install, as("install")) || !strings.HasPrefix(connect, strings.Replace(install, as("install"), as("connect"), 1)) {
			t.Fatalf("/install.%s and /connect.%s are not one script", path, path)
		}
	}
	// Setting up a client without the binary is not part of installing. The rest
	// fits into a pipe, so curl does not wait for the sign-in and then fail.
	if install := get("/install.sh"); strings.Contains(install, "python3") || len(install) >= 16<<10 {
		t.Fatalf("/install.sh has %d bytes", len(install))
	}
	g.Cfg.PublicURL = ""
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/install.sh", nil))
	if w.Code != 400 {
		t.Fatalf("without a public address: %d", w.Code)
	}
}

// PowerShell runs on Linux too. A Linux build stands in for the Windows one, so
// this covers the script, not Windows itself.
func usablePowerShell(t *testing.T) (string, bool) {
	t.Helper()
	program, err := exec.LookPath("pwsh")
	if err != nil {
		t.Log("pwsh is not installed")
		return "", false
	}
	probe := exec.Command(program, "-NoProfile", "-NonInteractive", "-Command", "$PSVersionTable.PSVersion.Major")
	if out, err := probe.CombinedOutput(); err != nil {
		t.Skipf("pwsh is installed (%s) but cannot start in this environment: %v (%s)", program, err, strings.TrimSpace(string(out)))
		return "", false
	}
	return program, true
}

func TestInstallPowerShell(t *testing.T) {
	program, ok := usablePowerShell(t)
	if !ok {
		return
	}
	e := newInstallEnv(t)
	dir := e.gateway.ConnectBinDir
	for _, arch := range []string{"amd64", "arm64"} {
		if err := os.WriteFile(filepath.Join(dir, "tollarch-windows-"+arch+".exe"), []byte(readText(t, filepath.Join(dir, "tollarch-"+runtime.GOOS+"-"+runtime.GOARCH))), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Marks the file as a program, which Windows does not need.
	const unblock = `function global:Unblock-File { param($Path, $ErrorAction) & /bin/chmod +x $Path }; `
	run := func(home, command string) (string, error) {
		t.Helper()
		cmd := exec.Command(program, "-NoProfile", "-NonInteractive", "-Command",
			unblock+command)
		cmd.Env = append(os.Environ(), "HOME="+home, "XDG_CONFIG_HOME=", "LOCALAPPDATA="+home, "TOLLARCH_INSTALL_DIR="+home+"/bin")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	home := t.TempDir()
	if out, err := run(home, "irm "+e.base+"/install.ps1 | iex"); err == nil || !strings.Contains(out, "-AllowHttp") {
		t.Fatalf("plain HTTP: %v\n%s", err, out)
	}
	create := "& ([scriptblock]::Create((irm " + e.base + "/install.ps1))) -AllowHttp"
	if out, err := run(home, create+" -Client claude"); err == nil || !strings.Contains(out, "Use -AllowHttp, -NoLogin or -NoModifyPath.") {
		t.Fatalf("client option: %v\n%s", err, out)
	}
	if _, err := os.Stat(home + "/bin"); !os.IsNotExist(err) {
		t.Fatal("a refused installation left a file")
	}
	out, err := run(home, create)
	if err != nil {
		t.Fatalf("install: %v\n%s", err, out)
	}
	wantLines(t, out, "Installed: "+home+"/bin", "Next: tollarch login")
	if hint := readText(t, home+"/.config/tollarch/gateway.json"); !strings.Contains(hint, e.base) {
		t.Fatalf("saved address: %s", hint)
	}
	// On a terminal it signs in, and the question about a client reaches the person.
	env := []string{"HOME=" + home, "TERM=dumb", "LOCALAPPDATA=" + home, "TOLLARCH_INSTALL_DIR=" + home + "/bin", "PATH=" + e.path + ":" + os.Getenv("PATH")}
	out, err = e.terminal(program+" -NoProfile -Command '"+unblock+create+"'", env, "allow", "y")
	if err != nil {
		t.Fatalf("sign-in: %v\n%s", err, out)
	}
	wantLines(t, out, "Signed in as Bob.", "Set up Claude Code now? [y/N] ")
	readText(t, home+"/.claude/settings.json")
	if out, err = run(home, create); err != nil || !strings.Contains(out, "Already signed in.\nNext: tollarch setup claude") {
		t.Fatalf("second run: %v\n%s", err, out)
	}

	e.broken.Store(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
			e.handler.ServeHTTP(w, r)
			return
		}
		_, _ = io.WriteString(w, "another program")
	}))
	if out, err := run(t.TempDir(), create); err == nil || !strings.Contains(out, "SHA-256 checksum verification failed") {
		t.Fatalf("wrong checksum: %v\n%s", err, out)
	}
	e.broken.Store(http.HandlerFunc(e.retiredChecksums))
	if out, err := run(t.TempDir(), create); err == nil || !strings.Contains(out, "Native tollarch binary is unavailable") {
		t.Fatalf("retired checksum: %v\n%s", err, out)
	}
}

func TestInstallPowerShellSkipsWhenPwshCannotStart(t *testing.T) {
	binDir := t.TempDir()
	fakePwsh := filepath.Join(binDir, "pwsh")
	if err := os.WriteFile(fakePwsh, []byte("#!/bin/sh\necho 'snap-confine has elevated permissions and is not confined but should be' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	skipped := false
	t.Run("probe", func(t *testing.T) {
		defer func() {
			if t.Skipped() {
				skipped = true
			}
		}()
		usablePowerShell(t)
		t.Fatal("expected broken pwsh startup to skip")
	})
	if !skipped {
		t.Fatal("broken pwsh did not skip cleanly")
	}
}
