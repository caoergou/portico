package gateway

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestConnectAgentGuideUnauthenticatedAndOriginSafe(t *testing.T) {
	cfg := &config.Config{PublicURL: "https://ai.example.com"}
	g := &Gateway{Cfg: cfg}

	req := httptest.NewRequest(http.MethodGet, "https://evil.example/connect/agent.md", nil)
	req.Host = "evil.example"
	req.Header.Set("X-Forwarded-Host", "attacker.example")
	w := httptest.NewRecorder()
	g.handleConnectAgentGuide(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body: %s)", w.Code, w.Body.String())
	}
	if ct := w.Header().Get("Content-Type"); ct != "text/markdown; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	if xcto := w.Header().Get("X-Content-Type-Options"); xcto != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", xcto)
	}

	body := w.Body.String()
	if !strings.Contains(body, "https://ai.example.com") {
		t.Fatal("missing configured public URL")
	}
	if strings.Contains(body, "{{") {
		t.Fatalf("agent.md has an unfilled placeholder:\n%s", body)
	}
	if strings.Contains(body, "evil.example") || strings.Contains(body, "attacker.example") {
		t.Fatalf("untrusted host header leaked into agent.md:\n%s", body)
	}
	if strings.Contains(body, "tla_") {
		t.Fatal("agent.md must not contain any key prefix or secret")
	}
	if regexp.MustCompile(`[A-Za-z0-9_-]{43}`).MatchString(body) {
		t.Fatal("agent.md must not contain any connect code")
	}
	for _, want := range []string{
		"## Rules",
		"## Step 1",
		"## Step 2",
		"--no-browser",
		"## Step 3",
		"--dry-run",
		"## Step 4",
		"tollarch status",
		"## Undo",
		"tollarch reset <client>",
		"tollarch reset --all",
		"https://ai.example.com/install.sh",
		"https://ai.example.com/install.ps1",
		// The choices of the page reach both commands.
		"Add every option that the member's message names",
		"tollarch setup <client> [options] --dry-run",
		"tollarch setup <client> [options]\n",
		// A test request from the client itself.
		"`Verify:`",
		// The link of a sign-in that waits.
		"while the command still runs",
		"in the background",
		`Start-Process tollarch "login --base https://ai.example.com --no-browser" -WindowStyle Hidden`,
		// What the installer adds, and what undo leaves.
		"--no-modify-path",
		"# Added by the tollarch installer",
		"https://ai.example.com/keys",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("agent.md missing %q", want)
		}
	}
}

func TestConnectAgentGuideHTTPAndImplicitURLRejected(t *testing.T) {
	// Implicit public URL must be refused (no Host-header injection).
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("listen: ':8080'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	g := &Gateway{Cfg: cfg}
	w := httptest.NewRecorder()
	g.handleConnectAgentGuide(w, httptest.NewRequest(http.MethodGet, "https://request.example/connect/agent.md", nil))
	if w.Code == http.StatusOK {
		t.Fatal("must not serve agent.md from implicit public URL")
	}

	// Explicit HTTP gateway includes --allow-http / -AllowHttp.
	gHTTP := &Gateway{Cfg: &config.Config{PublicURL: "http://127.0.0.1:8080"}}
	wHTTP := httptest.NewRecorder()
	gHTTP.handleConnectAgentGuide(wHTTP, httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8080/connect/agent.md", nil))
	if wHTTP.Code != http.StatusOK {
		t.Fatalf("HTTP status = %d", wHTTP.Code)
	}
	body := wHTTP.Body.String()
	for _, want := range []string{"--allow-http", "-AllowHttp"} {
		if !strings.Contains(body, want) {
			t.Fatalf("HTTP agent.md missing %q", want)
		}
	}
}

func TestConnectAgentGuideCommandsExistInCLI(t *testing.T) {
	body := buildConnectAgentGuide("https://ai.example.com")
	cliMain, err := os.ReadFile(filepath.Join("..", "..", "cmd", "tollarch", "main.go"))
	if err != nil {
		t.Fatal(err)
	}
	cliLogin, err := os.ReadFile(filepath.Join("..", "..", "cmd", "tollarch", "login_cmd.go"))
	if err != nil {
		t.Fatal(err)
	}
	cliPortal, err := os.ReadFile(filepath.Join("..", "..", "cmd", "tollarch", "portal_cmds.go"))
	if err != nil {
		t.Fatal(err)
	}
	allCLI := string(cliMain) + "\n" + string(cliLogin) + "\n" + string(cliPortal)

	cmdRe := regexp.MustCompile("(?m)^tollarch\\s+([a-z]+)(.*)$")
	flagRe := regexp.MustCompile(`--([a-z][a-z-]*)`)
	found := 0
	for _, m := range cmdRe.FindAllStringSubmatch(body, -1) {
		found++
		sub := m[1]
		if !strings.Contains(allCLI, `case "`+sub+`":`) {
			t.Fatalf("agent.md references unknown subcommand %q", sub)
		}
		for _, fm := range flagRe.FindAllStringSubmatch(m[2], -1) {
			flagName := fm[1]
			if !strings.Contains(allCLI, `"`+flagName+`"`) {
				t.Fatalf("agent.md references unknown flag --%s for tollarch %s", flagName, sub)
			}
		}
	}
	if found < 4 {
		t.Fatalf("expected at least 4 tollarch commands in agent.md, found %d", found)
	}
}
