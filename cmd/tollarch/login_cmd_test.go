package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const (
	loginTestSecret = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	loginTestKey    = "tla_login_fixture_key"
)

// loginGateway answers polls with the given bodies in turn, repeating the last one.
type loginGateway struct {
	*httptest.Server
	polls     atomic.Int32
	cancelled atomic.Bool
}

func newLoginGateway(t *testing.T, startBody string, polls ...string) *loginGateway {
	t.Helper()
	g := &loginGateway{}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]string
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		if r.URL.Path != "/connect/login" && in["secret"] != loginTestSecret {
			t.Errorf("%s without the secret", r.URL.Path)
		}
		switch r.URL.Path {
		case "/connect/login":
			if in["name"] == "" || in["system"] == "" {
				t.Errorf("missing computer or system: %v", in)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(startBody))
		case "/connect/login/poll":
			body := polls[min(int(g.polls.Add(1))-1, len(polls)-1)]
			status := http.StatusOK
			switch {
			case body == "down":
				status = http.StatusBadGateway
			case strings.Contains(body, `"key"`):
				status = http.StatusCreated
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		case "/connect/login/cancel":
			g.cancelled.Store(true)
			_, _ = w.Write([]byte(`{"status":"cancelled"}`))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	t.Cleanup(g.Close)
	return g
}

const loginStartBody = `{"code":"K7QF-29XM","secret":"` + loginTestSecret + `","expires_in":600,"interval":2}`

func loginHome(t *testing.T) (home string, opened *[]string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("TOLLARCH_BASE_URL", "")
	opened = &[]string{}
	oldOpen, oldUnit := openBrowserFn, loginPollUnit
	openBrowserFn = func(link string) { *opened = append(*opened, link) }
	loginPollUnit = time.Millisecond
	t.Cleanup(func() { openBrowserFn, loginPollUnit = oldOpen, oldUnit })
	return home, opened
}

func runLogin(args ...string) (string, error) {
	var out bytes.Buffer
	err := run(append([]string{"login"}, args...), strings.NewReader(""), &out, &out)
	return out.String(), err
}

func TestLoginSavesTheKeyWithoutPrintingIt(t *testing.T) {
	home, opened := loginHome(t)
	g := newLoginGateway(t, loginStartBody, `{"status":"pending"}`, "down",
		`{"status":"approved","key":"`+loginTestKey+`","account":"erin@example.com\u001b[2J\u202e"}`)
	out, err := runLogin("--base", g.URL+"/", "--allow-http")
	if err != nil {
		t.Fatalf("login failed: %v\n%s", err, out)
	}
	link := g.URL + "/cli/login?code=K7QF-29XM"
	for _, want := range []string{"Confirm the sign-in in your browser:\n" + link + "\n", "Code K7QF-29XM, valid for 10 minutes\n", "Waiting for confirmation...", "Signed in as erin@example.com[2J.\n"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, loginTestKey) || strings.Contains(out, loginTestSecret) {
		t.Fatal("login printed a secret")
	}
	if len(*opened) != 1 || (*opened)[0] != link {
		t.Fatalf("opened %q", *opened)
	}
	path := credentialsFilePath(home)
	info, err := os.Stat(path)
	if err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials file: %v %v", info, err)
	}
	cred, err := loadCredentials(home)
	if err != nil || cred.Key != loginTestKey || cred.GatewayURL != g.URL || !cred.AllowHTTP {
		t.Fatalf("saved credentials: %v", err)
	}
}

func TestLoginOutcomesWithoutAKeySaveNothing(t *testing.T) {
	for name, tc := range map[string]struct {
		start, poll, want string
	}{
		"denied":         {loginStartBody, `{"status":"denied"}`, "Sign-in denied. No key was saved."},
		"expired":        {loginStartBody, `{"status":"expired"}`, "link expired. No key was saved."},
		"used":           {loginStartBody, `{"status":"used"}`, "already used. No key was saved."},
		"local deadline": {strings.Replace(loginStartBody, "600", "5", 1), `{"status":"pending"}`, "link expired. No key was saved."},
		"foreign link":   {`{"code":"x&u=//evil.example","secret":"` + loginTestSecret + `","expires_in":600}`, "", "unexpected sign-in response"},
		"malformed key":  {loginStartBody, `{"status":"approved","key":"not a key"}`, "No key was saved."},
	} {
		t.Run(name, func(t *testing.T) {
			home, opened := loginHome(t)
			g := newLoginGateway(t, tc.start, tc.poll)
			out, err := runLogin("--base", g.URL, "--allow-http")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q\n%s", err, tc.want, out)
			}
			if cred, _ := loadCredentials(home); cred != nil {
				t.Fatal("saved a key")
			}
			if name == "foreign link" && len(*opened) != 0 {
				t.Fatalf("opened %q", *opened)
			}
		})
	}
}

func TestLoginInterruptCancelsTheLinkAndSavesNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		return // A process cannot interrupt itself on Windows.
	}
	home, _ := loginHome(t)
	loginPollUnit = 20 * time.Millisecond
	g := newLoginGateway(t, loginStartBody, `{"status":"pending"}`)
	go func() {
		for g.polls.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		if p, err := os.FindProcess(os.Getpid()); err == nil {
			_ = p.Signal(os.Interrupt)
		}
	}()
	out, err := runLogin("--base", g.URL, "--allow-http")
	if err == nil || !strings.Contains(err.Error(), "Sign-in cancelled. No key was saved.") || !g.cancelled.Load() {
		t.Fatalf("interrupt: %v cancelled=%t\n%s", err, g.cancelled.Load(), out)
	}
	if cred, _ := loadCredentials(home); cred != nil {
		t.Fatal("saved a key after an interrupt")
	}
}

func TestLoginGatewayAddress(t *testing.T) {
	home, _ := loginHome(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "--base https://your-gateway"},
		{[]string{"--base", "http://gateway.example"}, "--allow-http"},
		{[]string{"--base", "file:///etc/passwd"}, "http or https"},
		{[]string{"--base", "https://user:pw@gateway.example"}, "http or https"},
		{[]string{"--base", "https://gateway.example?x=1"}, "http or https"},
		{[]string{"--base", "https://gateway.example/\x1b[2J"}, "http or https"},
	} {
		if _, err := runLogin(tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("login %v: %v, want %q", tc.args, err, tc.want)
		}
	}

	// The installer saves the address, so the first sign-in needs no argument.
	g := newLoginGateway(t, loginStartBody, `{"status":"approved","key":"`+loginTestKey+`","account":"Erin"}`)
	if out, err := runLogin("--save-gateway", "--base", g.URL, "--allow-http"); err != nil || out != "" {
		t.Fatalf("save gateway: %v %q", err, out)
	}
	if out, err := runLogin(); err != nil || !strings.Contains(out, g.URL+"/cli/login") {
		t.Fatalf("login after install: %v\n%s", err, out)
	}
	if _, err := os.Stat(gatewayHintPath(home)); !os.IsNotExist(err) {
		t.Fatal("the saved address outlived the sign-in")
	}
	// Later sign-ins reuse the stored gateway and keep what this computer had set up.
	cred, _ := loadCredentials(home)
	cred.ManagedClients, cred.DefaultModel = []string{"claude"}, "team/model"
	if err := saveCredentials(home, cred); err != nil {
		t.Fatal(err)
	}
	out, err := runLogin("--no-browser")
	if err != nil || !strings.Contains(out, "was not revoked") || !strings.Contains(out, "claude") {
		t.Fatalf("second login: %v\n%s", err, out)
	}
	if cred, _ = loadCredentials(home); cred.DefaultModel != "team/model" || len(cred.ManagedClients) != 1 {
		t.Fatalf("second login lost local settings: %+v", cred.ManagedClients)
	}
}

func TestLoginOnAnOlderGateway(t *testing.T) {
	home, _ := loginHome(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	if _, err := runLogin("--base", srv.URL, "--allow-http"); err == nil || !strings.Contains(err.Error(), "does not support") {
		t.Fatalf("older gateway: %v", err)
	}
	var out bytes.Buffer
	if err := run([]string{"setup", "claude", "--base", srv.URL, "--allow-http"}, strings.NewReader(""), &out, &out); err == nil || !strings.Contains(err.Error(), "tollarch login") {
		t.Fatalf("setup without a key: %v", err)
	}
	if cred, _ := loadCredentials(home); cred != nil {
		t.Fatal("saved a key")
	}
}

func TestLoginOffersOnlyFoundClientsAndChangesNothingWithoutAYes(t *testing.T) {
	home, _ := loginHome(t)
	programs := t.TempDir()
	t.Setenv("PATH", programs)
	for _, name := range []string{"claude", "codex", "gemini"} {
		file := name
		if runtime.GOOS == "windows" {
			file += ".exe"
		}
		if err := os.WriteFile(filepath.Join(programs, file), nil, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/portal/api/models":
			_, _ = w.Write([]byte(`{"models":[{"id":"claude-sonnet-4-5","availability":"ready","claude_code":true,"client_protocols":["anthropic"]}]}`))
		case "/portal/api/slots":
			_, _ = w.Write([]byte(`{"slots":[]}`))
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	cred := &storedCredentials{GatewayURL: srv.URL, Key: loginTestKey, AllowHTTP: true}
	if err := saveCredentials(home, cred); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(home, ".claude", "settings.json")
	if err := os.MkdirAll(filepath.Dir(settings), 0o700); err != nil {
		t.Fatal(err)
	}
	const original = `{"theme":"dark"}`
	if err := os.WriteFile(settings, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	offer := func(answers string) (string, bool) {
		t.Helper()
		var out bytes.Buffer
		current, err := loadCredentials(home)
		if err != nil {
			t.Fatal(err)
		}
		done := offerSetup(current, home, strings.NewReader(answers), &out, &out)
		return out.String(), done
	}
	for _, answers := range []string{"", "\n\n\n", "n\nno\nmaybe\n"} {
		out, done := offer(answers)
		if raw, err := os.ReadFile(settings); done || err != nil || string(raw) != original {
			t.Fatalf("%q changed a client:\n%s", answers, out)
		}
		if strings.Contains(out, "OpenCode") || !strings.Contains(out, "Set up Claude Code now? [y/N] ") {
			t.Fatalf("wrong clients:\n%s", out)
		}
	}
	// A client that cannot be set up is named and does not stop the others.
	out, done := offer("Y\nyes\nn\n")
	raw, err := os.ReadFile(settings)
	if !done || err != nil || !strings.Contains(string(raw), loginTestKey) || !strings.Contains(string(raw), "dark") {
		t.Fatalf("Claude Code was not set up: %v\n%s", err, out)
	}
	if !strings.Contains(out, "Backup: "+settings) || !strings.Contains(out, "Set up Gemini CLI now? [y/N] ") || strings.Contains(out, loginTestKey) {
		t.Fatalf("output:\n%s", out)
	}
	if out, _ = offer("y\n"); strings.Contains(out, "Claude Code") {
		t.Fatalf("asked again for a client that is set up:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(home, ".codex", "config.toml")); !os.IsNotExist(err) {
		t.Fatal("Codex was changed although no model fits it")
	}
}

// interruptAtQuestion presses Ctrl-C while the question is being printed.
type interruptAtQuestion struct {
	t         *testing.T
	delivered chan os.Signal
}

func (w *interruptAtQuestion) Write(b []byte) (int, error) {
	if bytes.Contains(b, []byte("[y/N]")) {
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			err = self.Signal(os.Interrupt)
		}
		if err != nil {
			w.t.Error(err)
			return len(b), nil
		}
		<-w.delivered // whoever listens has it now
	}
	return len(b), nil
}

func TestLoginQuestionTakesAnImmediateInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		return // A process cannot interrupt itself on Windows.
	}
	w := &interruptAtQuestion{t: t, delivered: make(chan os.Signal, 1)}
	signal.Notify(w.delivered, os.Interrupt)
	defer signal.Stop(w.delivered)
	home, bin := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	stdin, typing := io.Pipe() // nobody answers
	defer typing.Close()
	done := make(chan bool, 1)
	go func() {
		done <- offerSetup(&storedCredentials{GatewayURL: "https://tollarch.example.invalid"}, home, stdin, w, w)
	}()
	select {
	case set := <-done:
		if set {
			t.Fatal("an interrupt set up a client")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the question waits on after Ctrl-C")
	}
}
