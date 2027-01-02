package gateway

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/clientcfg"
	"github.com/caoergou/tollarch/internal/config"
)

func TestConnectScriptMergeRestoreAndSecrets(t *testing.T) {
	const code = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	const key = "tla_fixture_only"
	for _, tc := range []struct{ client, dir, name, original, kept, changed string }{
		{"claude", ".claude", "settings.json", `{"other":true,"env":{"KEEP":"yes","ANTHROPIC_MODEL":"old"}}`, `"KEEP": "yes"`, `"ANTHROPIC_MODEL": "claude-sonnet"`},
		{"codex", ".codex", "config.toml", "# head\nmodel = 'old' # keep this\n\n[model_providers.other]\nbase_url = 'https://other' # keep\n", "base_url = 'https://other' # keep", `model = "gpt-test" # keep this`},
	} {
		t.Run(tc.client, func(t *testing.T) {
			calls := 0
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var in connectExchangeInput
				if r.URL.Path != "/connect/exchange" || json.NewDecoder(r.Body).Decode(&in) != nil || in.Code != code || in.Client != tc.client {
					w.WriteHeader(400)
					return
				}
				calls++
				ms := []clientcfg.Model{{ID: "claude-sonnet", Protocols: []string{"anthropic"}, ClaudeCode: true}, {ID: "gpt-test", Protocols: []string{"openai-responses"}}}
				writeJSON(w, 201, connectExchangeResponse{Key: key, Claude: clientcfg.Claude(srv.URL, ms), Codex: clientcfg.Codex(srv.URL, ms)})
			}))
			defer srv.Close()
			home := t.TempDir()
			dir := filepath.Join(home, tc.dir)
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, tc.name)
			if err := os.WriteFile(path, []byte(tc.original), 0644); err != nil {
				t.Fatal(err)
			}
			script := filepath.Join(home, "connect.sh")
			if err := os.WriteFile(script, []byte(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1)), 0600); err != nil {
				t.Fatal(err)
			}
			run := func(fromEnv bool, options ...string) (string, error) {
				t.Helper()
				cmd := exec.Command("sh", append([]string{"-x", script, "--allow-http", "--client", tc.client}, options...)...)
				cmd.Env = append(os.Environ(), "HOME="+home, "TOLLARCH_CONNECT_CODE=")
				if fromEnv {
					cmd.Env = append(cmd.Env, "TOLLARCH_CONNECT_CODE="+code)
				} else {
					cmd.Stdin = strings.NewReader(code + "\n")
				}
				b, err := cmd.CombinedOutput()
				if strings.Contains(string(b), key) || strings.Contains(string(b), code) {
					t.Fatal("script echoed a credential")
				}
				return string(b), err
			}
			read := func(path string) string {
				t.Helper()
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return string(b)
			}
			out, err := run(false)
			merged := read(path)
			if err != nil || !strings.Contains(out, "Backup:") || !strings.Contains(out, "Verify:") || !strings.Contains(merged, tc.kept) || !strings.Contains(merged, tc.changed) {
				t.Fatalf("setup failed: %v: %s", err, out)
			}
			if tc.client == "codex" {
				if note := "Note: " + clientcfg.SetupNote("codex", false) + "\n"; !strings.Contains(out, note) {
					t.Errorf("setup without the tollarch program does not print %q:\n%s", note, out)
				}
				if !strings.Contains(merged, "# tollarch: written by Tollarch") || !strings.Contains(read(filepath.Join(dir, "tollarch.env")), "export TOLLARCH_API_KEY="+key) {
					t.Fatal("missing TOML markers or Codex credential")
				}
				for line := range strings.Lines(clientcfg.CodexTOML(srv.URL, "gpt-test", false)) {
					if !strings.Contains(merged, strings.TrimSpace(line)) {
						t.Errorf("setup without the tollarch program leaves out %q:\n%s", line, merged)
					}
				}
			} else if !strings.Contains(merged, key) {
				t.Fatal("Claude token missing")
			}
			prefix := tc.name + ".tollarch-backup-"
			backups, err := filepath.Glob(filepath.Join(dir, prefix+"*"))
			if err != nil || len(backups) != 1 || read(backups[0]) != tc.original {
				t.Fatal("original not backed up")
			}
			entries, _ := os.ReadDir(dir)
			for _, e := range entries {
				info, err := e.Info()
				if err != nil || info.Mode().Perm() != 0600 {
					t.Fatalf("%s must be mode 0600", e.Name())
				}
			}
			if _, err := run(true); err != nil || read(path) != merged {
				t.Fatalf("second run not idempotent: %v", err)
			}
			edited := strings.Replace(merged, tc.changed, strings.Replace(tc.changed, "\"", "\"manual-", 1), 1)
			if err := os.WriteFile(path, []byte(edited), 0600); err != nil {
				t.Fatal(err)
			}
			if out, err := run(true); err == nil || !strings.Contains(out, "changed by hand") {
				t.Fatalf("expected drift refusal: %v %s", err, out)
			}
			if _, err := run(true, "--force"); err != nil {
				t.Fatalf("forced merge: %v", err)
			}
			if _, err := run(false, "--restore", "--force"); err != nil || read(path) != tc.original {
				t.Fatalf("restore did not return to original bytes: %v", err)
			}
			backups, _ = filepath.Glob(filepath.Join(dir, prefix+"*"))
			if len(backups) != 1 {
				t.Fatal("reruns must retain only the original backup")
			}
			if tc.client == "codex" {
				if _, err := os.Stat(filepath.Join(dir, "tollarch.env")); !os.IsNotExist(err) {
					t.Fatal("restore retained a newly created key file")
				}
			}
			if calls != 3 {
				t.Fatalf("expected 3 exchanges, got %d", calls)
			}
			if tc.client == "codex" {
				if err := os.WriteFile(path, []byte("web_search = \"live\"\n"), 0600); err != nil {
					t.Fatal(err)
				}
				if out, err := run(false); err != nil || !strings.Contains(out, "Note: "+clientcfg.SetupNote("codex", true)+"\n") {
					t.Errorf("the note does not fit a web search of the member: %v\n%s", err, out)
				}
			}
		})
	}
}

func TestConnectScriptNoPythonFallback(t *testing.T) {
	home := t.TempDir()
	cmd := exec.Command("sh", "-s", "--", "--client", "claude")
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+home, "TOLLARCH_CONNECT_CODE=")
	cmd.Stdin = strings.NewReader(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", connectTestURL, 1))
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "ANTHROPIC_BASE_URL") || !strings.Contains(string(out), "Install Python 3") {
		t.Fatalf("fallback: %v %s", err, out)
	}
	if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
		t.Fatal("fallback changed files")
	}
}

func TestConnectExplicitPublicURL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("listen: ':8080'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil || cfg.PublicURL == "" || cfg.ExplicitPublicURL() != "" {
		t.Fatalf("expected display default but no explicit URL: %v", err)
	}
	g := &Gateway{Cfg: cfg}
	w := httptest.NewRecorder()
	g.handleConnectScript(w, httptest.NewRequest("GET", "https://request.example/connect.sh", nil))
	if w.Code == 200 {
		t.Fatal("served script from implicit URL")
	}
	g2, h, _, bob := newSelfhostSecurityEnv(t, "http://localhost:8080")
	t.Cleanup(func() { _ = g2.Access.Close() })
	issued := issueConnectForTest(h, bob, "http://localhost:8080", "application/json", "")
	var data struct{ Code, Command string }
	if issued.Code != 201 || json.Unmarshal(issued.Body.Bytes(), &data) != nil || data.Command != "" {
		t.Fatal("HTTP setup command must be omitted")
	}
	g2.Cfg.PublicURL = ""
	if w := exchangeConnectForTest(h, data.Code, "bad peer", nil); w.Code != 400 {
		t.Fatalf("unset exchange status %d", w.Code)
	}
	g2.Cfg.PublicURL = "http://localhost:8080"
	w = exchangeConnectForTest(h, data.Code, "bad peer", nil)
	var reply connectExchangeResponse
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &reply) != nil || len(reply.Warnings) != 1 {
		t.Fatal("missing HTTP warning")
	}
	g2.Cfg.PublicURL = connectTestURL
	peer := "192.0.2.124"
	t.Cleanup(func() { connectAttempts.Lock(); defer connectAttempts.Unlock(); delete(connectAttempts.peers, peer) })
	for range connectAttemptsPerMinute + 1 {
		issued := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
		if issued.Code != 201 || json.Unmarshal(issued.Body.Bytes(), &data) != nil {
			t.Fatal("could not issue code")
		}
		if w := exchangeConnectForTest(h, data.Code, peer+":42", nil); w.Code != 201 {
			t.Fatalf("successful exchange counted against rate limit: %d", w.Code)
		}
	}
	if g2.connectCommand() != "curl --proto '=https' -fsS '"+connectTestURL+"/connect.sh' | sh -s 3</dev/tty" {
		t.Fatal("unexpected setup command")
	}
}

func TestConnectFailureBuckets(t *testing.T) {
	p := requestPeer("[2001:db8:1:2::1]:42")
	if p == "" || p != requestPeer("[2001:db8:1:2::2]:43") || p == requestPeer("[2001:db8:1:3::1]:42") {
		t.Fatal("wrong IPv6 bucket")
	}
	connectAttempts.Lock()
	saved := connectAttempts.peers
	connectAttempts.peers = make(map[string]connectWindow)
	connectAttempts.Unlock()
	t.Cleanup(func() { connectAttempts.Lock(); defer connectAttempts.Unlock(); connectAttempts.peers = saved })
	now := time.Now()
	for range 5000 {
		recordConnectFailure(requestPeer("no address"), now)
	}
	if !allowConnectAttempt("", now) || len(connectAttempts.peers) != 0 {
		t.Fatal("unparsable peers share a bucket")
	}
	recordConnectFailure(p, now)
	for i := 1; i < 4096; i++ {
		recordConnectFailure(strings.Repeat("x", i), now.Add(time.Second))
	}
	recordConnectFailure("new", now.Add(time.Second))
	if _, exists := connectAttempts.peers[p]; exists || len(connectAttempts.peers) != 4096 || connectAttempts.peers["new"].count != 1 {
		t.Fatal("oldest peer was not replaced")
	}
}

func TestConnectScriptRejectsUnsafeSnippets(t *testing.T) {
	for _, tc := range []struct{ client, from, to string }{
		{"codex", "TOLLARCH_API_KEY", "OPENAI_API_KEY"},
		{"codex", "tollarch\"", "other\""},
		{"codex", "responses", "unsupported"},
		{"codex", "fixture-model", "bad model"},
		{"claude", "fixture-model", "bad model"},
		{"claude", `"fixture-model"`, "123"},
		{"claude", "BASE_URL", "BASE_URL_UNUSED"},
		{"claude", "<base>", "https://foreign.example"},
		{"codex", "<base>", "https://foreign.example"},
	} {
		t.Run(tc.client+"/"+tc.from, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				models := []clientcfg.Model{{ID: "fixture-model", ClaudeCode: true, Protocols: []string{"anthropic", "openai-responses"}}}
				cfg := clientcfg.Codex(srv.URL, models)
				if tc.client == "claude" {
					cfg = clientcfg.Claude(srv.URL, models)
				}
				from := tc.from
				if from == "<base>" {
					from = srv.URL
				}
				cfg.Snippet = strings.ReplaceAll(cfg.Snippet, from, tc.to)
				writeJSON(w, 201, map[string]any{"key": "tla_fixture_only", tc.client: cfg})
			}))
			defer srv.Close()
			home := t.TempDir()
			cmd := exec.Command("sh", "-s", "--", "--allow-http", "--client", tc.client)
			cmd.Env = append(os.Environ(), "HOME="+home, "TOLLARCH_CONNECT_CODE="+strings.Repeat("C", 43))
			cmd.Stdin = strings.NewReader(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1))
			if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "unsafe client settings") {
				t.Fatalf("accepted invalid snippet: %v %s", err, out)
			}
			if files, err := os.ReadDir(home); err != nil || len(files) != 0 {
				t.Fatal("invalid snippet changed files")
			}
		})
	}
}

func TestConnectScriptHTTPConsentAndPipedCode(t *testing.T) {
	var calls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/models" && r.Header.Get("Authorization") == "Bearer tla_fixture_only" {
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
			return
		}
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/connect/bin/") {
			http.NotFound(w, r)
			return
		}
		calls.Add(1)
		var in connectExchangeInput
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Code != strings.Repeat("C", 43) {
			w.WriteHeader(400)
			return
		}
		cfg := clientcfg.Codex(srv.URL, []clientcfg.Model{{ID: "fixture-model", Protocols: []string{"openai-responses"}}})
		writeJSON(w, 201, connectExchangeResponse{Key: "tla_fixture_only", Codex: cfg})
	}))
	defer srv.Close()
	home := t.TempDir()
	// 文件名刻意为 sh：凭 $0 决定输入来源会误将管道当终端。
	script := filepath.Join(home, "sh")
	body := strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1)
	if err := os.WriteFile(script, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(flags ...string) ([]byte, error) {
		cmd := exec.Command("sh", append([]string{script, "--client", "codex"}, flags...)...)
		cmd.Env = append(os.Environ(), "HOME="+home, "TOLLARCH_CONNECT_CODE=")
		cmd.Stdin = strings.NewReader(strings.Repeat("C", 43) + "\n")
		return cmd.CombinedOutput()
	}
	if out, err := run(); err == nil || !strings.Contains(string(out), "--allow-http") || calls.Load() != 0 {
		t.Fatalf("HTTP consent not enforced: %v %s", err, out)
	}
	if out, err := run("--allow-http"); err != nil || calls.Load() != 1 {
		t.Fatalf("piped code not sent: %v %s", err, out)
	}
	if zsh, err := exec.LookPath("zsh"); err == nil {
		cmd := exec.Command(zsh, "-f", "-s", "--", "--allow-http", "--client", "codex")
		cmd.Env = append(os.Environ(), "HOME="+home, "TOLLARCH_CONNECT_CODE=")
		cmd.Stdin = strings.NewReader(body)
		if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "Generate a connect code") || calls.Load() != 1 {
			t.Fatalf("zsh consumed script as code: %v %s", err, out)
		}
	} else {
		t.Log("zsh unavailable; shell input regression still covered with sh")
	}
}

// Without the tollarch program, the Python part writes the settings.
func TestConnectScriptWritesTheSameCodexSettings(t *testing.T) {
	_, program, ok := strings.Cut(connectScript, "4<<'TOLLARCH_PY'\n")
	program, _, end := strings.Cut(program, "\ntry:\n    main()")
	if !ok || !end {
		t.Fatal("embedded Python not found")
	}
	for _, system := range []string{"pipe", "windows"} {
		for _, keep := range []bool{false, true} {
			pyKeep := "False"
			if keep {
				pyKeep = "True"
			}
			out, err := exec.Command("python3", "-I", "-c", program+"\nprint(codex_toml('tollarch/coding', "+pyKeep+"), end='')\n", connectTestURL, "codex", "apply", "no", "-", system).CombinedOutput()
			if want := clientcfg.CodexTOMLWithWebSearch(connectTestURL, "tollarch/coding", system == "windows", keep); err != nil || string(out) != want {
				t.Errorf("%s keep=%t: %v\n%s\nwant:\n%s", system, keep, err, out, want)
			}
		}
	}
	// A choice of the member about web search stays, and the preview leaves the line out.
	for before, kept := range map[string]bool{
		"": false,
		"[features]\nweb_search_request = false\n": false,
		"[profiles.a]\nweb_search = \"live\"\n":    false,
		"web_search = \"live\" # mine\n":           true,
		"[features]\nweb_search_request = true\n":  true,
	} {
		home := t.TempDir()
		path := filepath.Join(home, ".codex", "config.toml")
		if err := os.Mkdir(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(before), 0o600); err != nil {
			t.Fatal(err)
		}
		step := "\nmain()\nmerged, seen, managed = toml_merge(read(config), codex_toml('m'))\nassert not [k for k in {**seen, **managed} if 'web_search' in k]\nprint('=====')\nprint(merged.decode(), end='')\n"
		cmd := exec.Command("python3", "-I", "-c", program+step, connectTestURL, "codex", "preview", "no", "-", "pipe")
		cmd.Env = append(os.Environ(), "HOME="+home)
		out, err := cmd.CombinedOutput()
		preview, merged, _ := strings.Cut(string(out), "=====\n")
		if err != nil || strings.Contains(preview, clientcfg.CodexWebSearchOff) == kept || strings.Contains(merged, clientcfg.CodexWebSearchOff) == kept || !strings.Contains(merged, before) {
			t.Errorf("before %q: %v\n%s", before, err, out)
		}
	}
	// An empty provider table at the end of the file gets its own settings, not those of the table after it.
	const provider = "name = \"Tollarch\"\n"
	for before, after := range map[string]string{
		"[model_providers.tollarch]\n":      "[model_providers.tollarch]\n" + provider,
		"[model_providers.tollarch]":        "[model_providers.tollarch]\n" + provider,
		"[model_providers.tollarch.auth]\n": "[model_providers.tollarch.auth]\ncommand = ",
	} {
		step := "\nmerged, _, _ = toml_merge(" + strconv.Quote(before) + ".encode(), codex_toml('m'))\nprint(merged.decode().replace(marker, ''), end='')\n"
		out, err := exec.Command("python3", "-I", "-c", program+step, connectTestURL, "codex", "apply", "no", "-", "pipe").CombinedOutput()
		if err != nil || !strings.Contains(string(out), after) || strings.Count(string(out), "[model_providers.tollarch]\n"+provider) != 1 {
			t.Errorf("before %q: %v\n%s", before, err, out)
		}
	}
	// Without Python, the script prints the settings to copy.
	cmd := exec.Command("sh", "-s", "--", "--client", "codex")
	home := t.TempDir()
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+home)
	cmd.Stdin = strings.NewReader(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", connectTestURL, 1))
	out, err := cmd.CombinedOutput()
	if want := clientcfg.CodexTOML(connectTestURL, "<granted-responses-model>", false); err == nil || !strings.HasPrefix(string(out), want) || !strings.Contains(string(out), "tollarch.env") {
		t.Errorf("%v\n%s\nwant:\n%s", err, out, want)
	}
}

func TestConnectScriptRollsBackAfterRename(t *testing.T) {
	_, program, ok := strings.Cut(connectScript, "4<<'TOLLARCH_PY'\n")
	program, _, end := strings.Cut(program, "\ntry:\n    main()")
	if !ok || !end {
		t.Fatal("embedded Python not found")
	}
	program += `
root.mkdir()
config.write_bytes(b'original')
before = {config: b'original', envfile: None, state: None}
changes = {config: b'new', envfile: b'key', state: b'record'}
real_atomic = atomic
for failure in (KeyboardInterrupt, RuntimeError):
    hit = False
    def atomic(path, data):
        global hit
        real_atomic(path, data)
        if path == envfile and not hit:
            hit = True
            raise failure()
    try:
        write_group(changes, before)
    except failure:
        assert config.read_bytes() == b'original'
        assert not envfile.exists() and not state.exists()
    else:
        raise AssertionError('write_group suppressed the error')
`
	cmd := exec.Command("python3", "-I", "-", "https://gateway.example", "codex", "apply", "no", "", "pipe")
	cmd.Env = append(os.Environ(), "HOME="+t.TempDir())
	cmd.Stdin = strings.NewReader(program)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("rollback failed: %v %s", err, out)
	}
}

func TestConnectScriptRestoreProtectsEditsAcrossReruns(t *testing.T) {
	for _, client := range []string{"claude", "codex"} {
		t.Run(client, func(t *testing.T) {
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				models := []clientcfg.Model{{ID: "fixture-model", ClaudeCode: true, Protocols: []string{"anthropic", "openai-responses"}}}
				writeJSON(w, 201, connectExchangeResponse{Key: "tla_fixture_only", Claude: clientcfg.Claude(srv.URL, models), Codex: clientcfg.Codex(srv.URL, models)})
			}))
			defer srv.Close()
			home := t.TempDir()
			dir, name := filepath.Join(home, ".claude"), "settings.json"
			const original = "# original\nmodel = 'original'\n"
			if client == "codex" {
				dir, name = filepath.Join(home, ".codex"), "config.toml"
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, name), []byte(original), 0600); err != nil {
					t.Fatal(err)
				}
			}
			path := filepath.Join(dir, name)
			run := func(flags ...string) (string, error) {
				t.Helper()
				cmd := exec.Command("sh", append([]string{"-s", "--", "--allow-http", "--client", client}, flags...)...)
				cmd.Env = append(os.Environ(), "HOME="+home, "TOLLARCH_CONNECT_CODE="+strings.Repeat("C", 43))
				cmd.Stdin = strings.NewReader(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1))
				out, err := cmd.CombinedOutput()
				return string(out), err
			}
			read := func(path string) []byte {
				t.Helper()
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			apply := func() {
				t.Helper()
				if out, err := run(); err != nil {
					t.Fatalf("connect: %v: %s", err, out)
				}
			}
			apply()
			apply()
			if out, err := run("--restore"); err != nil {
				t.Fatalf("clean restore: %v: %s", err, out)
			}
			if client == "claude" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("clean restore retained Claude settings")
				}
			} else if string(read(path)) != original {
				t.Fatal("clean restore changed original Codex bytes")
			}
			apply()
			data := read(path)
			var edit string
			if client == "claude" {
				edit = `"permissions"`
				data = append([]byte(`{"permissions":{"allow":["fixture"]},"hooks":{},`), data[1:]...)
			} else {
				edit = `trust_level = "trusted"`
				data = append(data, []byte("\n[projects.\"/work/repo\"]\n"+edit+"\n")...)
			}
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			apply()
			apply() // 没有新改动的重跑也必须保留 dirty。
			if !strings.Contains(string(read(path)), edit) {
				t.Fatal("rerun lost the unrelated edit")
			}
			before := map[string]string{}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range entries {
				before[entry.Name()] = string(read(filepath.Join(dir, entry.Name())))
			}
			if out, err := run("--restore"); err == nil || !strings.Contains(out, "after the first connect would be lost") || !strings.Contains(out, "--force") {
				t.Fatalf("restore did not refuse to discard edits: %v: %s", err, out)
			}
			entries, err = os.ReadDir(dir)
			if err != nil || len(entries) != len(before) {
				t.Fatal("refused restore changed the file list")
			}
			for _, entry := range entries {
				if want, ok := before[entry.Name()]; !ok || string(read(filepath.Join(dir, entry.Name()))) != want {
					t.Fatalf("refused restore changed %s", entry.Name())
				}
			}
			if out, err := run("--restore", "--force"); err != nil {
				t.Fatalf("forced restore: %v: %s", err, out)
			}
			if client == "claude" {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("forced restore should remove newly created Claude settings")
				}
			} else if string(read(path)) != original {
				t.Fatal("forced restore did not restore original Codex bytes")
			}
		})
	}
}

func TestConnectScriptRunsNativeBinaryWithoutPython(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux binary download test runs on linux")
	}
	const code = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	const key = "tla_fixture_native_only"

	// 为测试现场编译原生 tollarch 成员 CLI 二进制，确保运行期完全不依赖 python3。
	binDir := t.TempDir()
	binName := fmt.Sprintf("tollarch-%s-%s", runtime.GOOS, runtime.GOARCH)
	binPath := filepath.Join(binDir, binName)
	buildCmd := exec.Command("go", "build", "-o", binPath, "../../cmd/tollarch")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build tollarch: %v: %s", err, out)
	}
	binBytes, err := os.ReadFile(binPath)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(binBytes)
	validSHA := hex.EncodeToString(sum[:])

	loginGateway, loginHandler, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = loginGateway.Access.Close() })
	var tamper atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/connect/bin/SHA256SUMS":
			if tamper.Load() {
				_, _ = w.Write([]byte(strings.Repeat("0", 64) + "  " + binName + "\n"))
			} else {
				_, _ = w.Write([]byte(validSHA + "  " + binName + "\n"))
			}
		case "/connect/bin/" + runtime.GOOS + "/" + runtime.GOARCH:
			_, _ = w.Write(binBytes)
		case "/connect/exchange":
			var in connectExchangeInput
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Code != code {
				w.WriteHeader(400)
				return
			}
			ms := []clientcfg.Model{{ID: "claude-sonnet", Protocols: []string{"anthropic"}, ClaudeCode: true}}
			writeJSON(w, 201, connectExchangeResponse{Key: key, Claude: clientcfg.Claude(srv.URL, ms), Codex: clientcfg.Codex(srv.URL, ms)})
		case "/portal/api/models": // the preview shows the model that setup would choose
			writeJSON(w, http.StatusOK, map[string]any{"models": []any{map[string]any{"id": "chat-model", "availability": "ready", "client_protocols": []string{"openai-chat"}}}})
		case "/v1/models":
			writeJSON(w, http.StatusOK, map[string]any{"data": []any{}})
		case "/connect/login", "/connect/login/poll", "/connect/login/cancel":
			loginHandler.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 构造完全不包含 python3 的纯净 PATH（仅软链接必要的基础 POSIX 工具）。
	cleanPath := t.TempDir()
	for _, tool := range []string{"curl", "sha256sum", "awk", "tr", "grep", "mktemp", "chmod", "rm", "uname", "dirname", "mkdir", "cp", "mv"} {
		if p, err := exec.LookPath(tool); err == nil {
			_ = os.Symlink(p, filepath.Join(cleanPath, tool))
		}
	}

	home := t.TempDir()
	scriptBody := strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1)

	// 1) SHA-256 校验通过：在完全没有 python3 的环境直接用原生二进制完成 Claude 配置与还原。
	cmd := exec.Command("sh", "-s", "--", "--allow-http", "--client", "claude")
	cmd.Env = []string{"HOME=" + home, "PATH=" + cleanPath, "TOLLARCH_CONNECT_CODE=" + code}
	cmd.Stdin = strings.NewReader(scriptBody)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("native binary apply failed without python3: %v: %s", err, out)
	}
	if strings.Contains(string(out), key) || strings.Contains(string(out), code) {
		t.Fatal("native binary echoed a credential")
	}
	settingsBytes, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil || !strings.Contains(string(settingsBytes), key) || !strings.Contains(string(settingsBytes), `"claude-sonnet"`) {
		t.Fatalf("settings.json missing native config: %v: %s", err, string(settingsBytes))
	}
	installedBin := filepath.Join(home, ".local", "bin", "tollarch")
	instInfo, instErr := os.Stat(installedBin)
	if instErr != nil || instInfo.Mode().Perm() != 0o755 {
		t.Fatalf("expected tollarch installed at %s with mode 0755, got err=%v info=%v", installedBin, instErr, instInfo)
	}
	if !strings.Contains(string(out), "Add to PATH:") {
		t.Fatalf("expected PATH tip when ~/.local/bin is not on PATH, got:\n%s", string(out))
	}

	// 1b) --install-only installs ~/.local/bin/tollarch without touching client configs, and omits PATH tip when ~/.local/bin is already on PATH.
	homeInstallOnly := t.TempDir()
	localBinOnPath := filepath.Join(homeInstallOnly, ".local", "bin") + ":" + cleanPath
	cmdInst := exec.Command("sh", "-s", "--", "--install-only", "--allow-http")
	cmdInst.Env = []string{"HOME=" + homeInstallOnly, "PATH=" + localBinOnPath}
	cmdInst.Stdin = strings.NewReader(scriptBody)
	outInst, err := cmdInst.CombinedOutput()
	if err != nil {
		t.Fatalf("--install-only failed: %v: %s", err, outInst)
	}
	if _, err := os.Stat(filepath.Join(homeInstallOnly, ".local", "bin", "tollarch")); err != nil {
		t.Fatalf("--install-only did not install tollarch binary: %v", err)
	}
	if strings.Contains(string(outInst), "Add to PATH:") {
		t.Fatalf("PATH tip should be omitted when ~/.local/bin is already on PATH:\n%s", string(outInst))
	}
	if _, err := os.Stat(filepath.Join(homeInstallOnly, ".claude")); !os.IsNotExist(err) {
		t.Fatal("--install-only modified client config directory")
	}

	// 1c) 安装时记下网关地址，之后不带参数的 tollarch login 走完整流程：打印链接、网页允许、保存密钥。
	login := exec.Command(filepath.Join(homeInstallOnly, ".local", "bin", "tollarch"), "login")
	login.Env = []string{"HOME=" + homeInstallOnly, "PATH=" + cleanPath}
	var loginErr strings.Builder
	login.Stderr = &loginErr
	pipe, err := login.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := login.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = login.Process.Kill() })
	var printed strings.Builder
	allowed := false
	for lines := bufio.NewScanner(pipe); lines.Scan(); {
		printed.WriteString(lines.Text() + "\n")
		if linkCode, ok := strings.CutPrefix(lines.Text(), srv.URL+"/cli/login?code="); ok {
			allowed = cliLoginCall(loginHandler, "/portal/api/cli-login/allow", "192.0.2.50", codeBody(linkCode), asSession(bob)).Code == http.StatusNoContent
		}
	}
	if err := login.Wait(); err != nil || !allowed || !strings.Contains(printed.String(), "Signed in as Bob.") {
		t.Fatalf("tollarch login: %v allowed=%t\n%s%s", err, allowed, printed.String(), loginErr.String())
	}
	saved, _ := filepath.Glob(filepath.Join(homeInstallOnly, "*", "*", "tollarch", "credentials.json"))
	if runtime.GOOS == "linux" {
		saved, _ = filepath.Glob(filepath.Join(homeInstallOnly, ".config", "tollarch", "credentials.json"))
	}
	if len(saved) != 1 {
		t.Fatalf("credentials saved at %v", saved)
	}
	var stored struct{ Key string }
	raw, err := os.ReadFile(saved[0])
	if err != nil || json.Unmarshal(raw, &stored) != nil || !strings.HasPrefix(stored.Key, "tla_") || strings.Contains(printed.String()+loginErr.String(), stored.Key) {
		t.Fatalf("saved key: %v", err)
	}
	if p, err := loginGateway.Access.Authenticate(stored.Key); err != nil || p.User != "bob" {
		t.Fatalf("saved key does not work: %v", err)
	}

	// 验证支持扩展客户端（例如 opencode）也无需 python3。
	cmdOC := exec.Command("sh", "-s", "--", "--allow-http", "--client", "opencode", "--dry-run")
	cmdOC.Env = []string{"HOME=" + home, "PATH=" + cleanPath}
	cmdOC.Stdin = strings.NewReader(scriptBody)
	outOC, err := cmdOC.CombinedOutput()
	if err != nil || !strings.Contains(string(outOC), "opencode.json") || !strings.Contains(string(outOC), "Model: chat-model\n") {
		t.Fatalf("opencode dry-run failed without python3: %v: %s", err, outOC)
	}

	// 2) SHA-256 被篡改时必须硬中止，严禁降级到 Python 3（即使系统有 Python）。
	tamper.Store(true)
	cmdTamper := exec.Command("sh", "-s", "--", "--allow-http", "--client", "claude")
	cmdTamper.Env = append(os.Environ(), "HOME="+t.TempDir(), "TOLLARCH_CONNECT_CODE="+code)
	cmdTamper.Stdin = strings.NewReader(scriptBody)
	outTamper, err := cmdTamper.CombinedOutput()
	if err == nil || !strings.Contains(string(outTamper), "SHA-256 checksum verification failed") {
		t.Fatalf("expected hard abort on SHA-256 mismatch, got err=%v out=%s", err, outTamper)
	}
}

func TestConnectScriptForwardsCustomClaudeSlots(t *testing.T) {
	const code = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	var got connectExchangeInput
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/connect/bin/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/connect/exchange" || json.NewDecoder(r.Body).Decode(&got) != nil {
			w.WriteHeader(400)
			return
		}
		ms := []clientcfg.Model{
			{ID: "claude-sonnet-4", Protocols: []string{"anthropic"}, ClaudeCode: true},
			{ID: "claude-opus-4", Protocols: []string{"anthropic"}, ClaudeCode: true},
			{ID: "claude-haiku-4", Protocols: []string{"anthropic"}, ClaudeCode: true},
		}
		slots := clientcfg.ClaudeSlots{Opus: got.OpusModel, Sonnet: got.SonnetModel, Haiku: got.HaikuModel, Subagent: got.SubagentModel}
		writeJSON(w, 201, connectExchangeResponse{
			Key:    "tla_fixture_slots",
			Claude: clientcfg.ClaudeWithSlots(srv.URL, ms, slots),
			Codex:  clientcfg.Codex(srv.URL, ms),
		})
	}))
	defer srv.Close()

	home := t.TempDir()
	cmd := exec.Command("sh", "-s", "--", "--allow-http", "--client", "claude")
	cmd.Env = append(os.Environ(),
		"HOME="+home,
		"TOLLARCH_CONNECT_CODE="+code,
		"TOLLARCH_CONNECT_MODEL=claude-sonnet-4",
		"TOLLARCH_CONNECT_OPUS_MODEL=claude-opus-4",
		"TOLLARCH_CONNECT_SUBAGENT_MODEL=claude-sonnet-4",
	)
	cmd.Stdin = strings.NewReader(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("connect.sh failed: %v\n%s", err, out)
	}
	if got.OpusModel != "claude-opus-4" || got.SubagentModel != "claude-sonnet-4" {
		t.Fatalf("expected custom slots forwarded in /connect/exchange, got: %+v", got)
	}
	written, err := os.ReadFile(filepath.Join(home, ".claude", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(written), `"CLAUDE_CODE_SUBAGENT_MODEL": "claude-sonnet-4"`) {
		t.Fatalf("expected custom subagent slot written to settings.json, got:\n%s", written)
	}
}

func TestConnectScriptCodexBoundedWebSearch(t *testing.T) {
	const code = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	var srv *httptest.Server
	bounded := true
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/connect/bin/") {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/connect/exchange" {
			w.WriteHeader(400)
			return
		}
		ms := []clientcfg.Model{
			{ID: "gpt-5.4", Protocols: []string{"openai-responses"}, CodexWebSearch: bounded},
		}
		writeJSON(w, 201, connectExchangeResponse{
			Key:    "tla_fixture_codex_search",
			Models: ms,
			Codex:  clientcfg.Codex(srv.URL, ms),
		})
	}))
	defer srv.Close()

	runScript := func(home string) (string, error) {
		cmd := exec.Command("sh", "-s", "--", "--allow-http", "--client", "codex")
		cmd.Env = append(os.Environ(), "HOME="+home, "TOLLARCH_CONNECT_CODE="+code)
		cmd.Stdin = strings.NewReader(strings.Replace(connectScript, "@@TOLLARCH_BASE_URL@@", srv.URL, 1))
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// 1. Fresh bounded model omits web_search = "disabled" and prints bounded note.
	home := t.TempDir()
	out, err := runScript(home)
	if err != nil || !strings.Contains(out, "Note: "+clientcfg.SetupNoteForCodex(false, true)+"\n") {
		t.Fatalf("bounded connect.sh unexpected: err=%v\n%s", err, out)
	}
	cfgPath := filepath.Join(home, ".codex", "config.toml")
	raw, _ := os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "web_search") {
		t.Fatalf("bounded connect.sh should omit web_search:\n%s", raw)
	}

	// 2. Non-bounded writes Tollarch-marked disabled line; switching back to bounded removes it.
	bounded = false
	out, err = runScript(home)
	if err != nil || !strings.Contains(out, "Note: "+clientcfg.SetupNoteForCodex(false, false)+"\n") {
		t.Fatalf("non-bounded connect.sh unexpected: err=%v\n%s", err, out)
	}
	raw, _ = os.ReadFile(cfgPath)
	if !strings.Contains(string(raw), "# tollarch: written by Tollarch; undo with tollarch reset codex\nweb_search = \"disabled\"\n") {
		t.Fatalf("non-bounded connect.sh must write marked disabled line:\n%s", raw)
	}

	bounded = true
	out, err = runScript(home)
	if err != nil || !strings.Contains(out, "Note: "+clientcfg.SetupNoteForCodex(false, true)+"\n") {
		t.Fatalf("switching back to bounded failed: err=%v\n%s", err, out)
	}
	raw, _ = os.ReadFile(cfgPath)
	if strings.Contains(string(raw), "web_search") {
		t.Fatalf("Tollarch-marked disabled line was not removed:\n%s", raw)
	}

	// 3. Manual web_search = "disabled" (no Tollarch marker) stays untouched.
	manualHome := t.TempDir()
	manualCfg := filepath.Join(manualHome, ".codex", "config.toml")
	if err := os.MkdirAll(filepath.Dir(manualCfg), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manualCfg, []byte("web_search = \"disabled\" # manual\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err = runScript(manualHome)
	if err != nil || strings.Contains(out, "Native web search stays enabled") {
		t.Fatalf("manual disabled connect.sh unexpected: err=%v\n%s", err, out)
	}
	raw, _ = os.ReadFile(manualCfg)
	if !strings.Contains(string(raw), `web_search = "disabled" # manual`) {
		t.Fatalf("manual web_search = \"disabled\" altered:\n%s", raw)
	}
}
