package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestMCPAccountInstructions(t *testing.T) {
	checkServerLocaleKeys(t, "mcpAccountInstructions", mcpAccountInstructions)
	f := newSvcFixture(t)
	_, service, _ := f.createIssue("eng") // Both callers have read access and no saved token.
	f.g.Cfg.PublicURL = "https://gateway.example.test/"
	const link = "https://gateway.example.test/keys?open=mcp%3Amcp-demo-docs"
	const en = "Open " + link + " and add your Demo docs personal access token, then try again."
	const zh = "请打开 " + link + " 添加你的 Demo docs 个人访问令牌，然后重试。"
	const serviceEN = "Service accounts cannot add a personal access token for Demo docs in the console. Contact your administrator."
	const serviceZH = "服务账号无法在控制台为 Demo docs 添加个人访问令牌。请联系管理员。"
	const descriptionEN = "[Demo docs] Account setup is required. Call this tool for instructions."
	const descriptionZH = "[Demo docs] 账号尚未配置。请调用此工具查看操作说明。"
	for _, tc := range []struct {
		key, tool, language, want, description string
		isError                                bool
	}{
		{"kb", "connect", "en", en, descriptionEN, false},
		{"kb", "connect", "en;q=0.2, zh-Hans;q=0.9", zh, descriptionZH, false},
		{"kb", "whoami", "en", en, "", true},
		{"kb", "whoami", "zh-CN", zh, "", true},
		{"kb", "whoami", "fr", en, "", true},
		{"kb", "create-doc", "zh-CN", "", "", true}, // A token cannot grant write access.
		{service.Key, "connect", "en", serviceEN, descriptionEN, false},
		{service.Key, "connect", "zh-CN", serviceZH, descriptionZH, false},
		{service.Key, "whoami", "en", serviceEN, "", true},
		{service.Key, "whoami", "zh-CN", serviceZH, "", true},
	} {
		name := tc.tool + "/" + tc.language
		if tc.key == service.Key {
			name = "service/" + name
		}
		t.Run(name, func(t *testing.T) {
			if tc.tool == "connect" {
				checkMCPConnectDescription(t, f.env, tc.key, tc.language, tc.description)
			}
			body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"mcp-demo-docs__` + tc.tool + `","arguments":{}}}`
			w := pinCall(f.env, tc.key, "/mcp", body, map[string]string{"Content-Type": "application/json", "Accept-Language": tc.language})
			id := w.Header().Get("X-Tollarch-Request-Id")
			var reply struct {
				ID     int
				Result mcp.Result
			}
			if w.Code != http.StatusOK || id == "" || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.ID != 7 ||
				reply.Result.IsError != tc.isError || len(reply.Result.Content) != 1 || reply.Result.Content[0].Type != "text" {
				t.Fatalf("unexpected MCP reply: HTTP %d, request ID %q, body %s", w.Code, id, w.Body)
			}
			text := reply.Result.Content[0].Text
			want := tc.want
			if want == "" {
				if !strings.Contains(text, access.ErrNotEntitled.Error()) || strings.Contains(text, "/keys?") || !strings.Contains(text, "request_id: "+id) {
					t.Errorf("unexpected denial: %q", text)
				}
				return
			}
			if tc.isError {
				want += " (request_id: " + id + ")"
			}
			if text != want {
				t.Errorf("got %q, want %q", text, want)
			}
		})
	}
}

func checkMCPConnectDescription(t *testing.T, e *env, key, language, want string) {
	t.Helper()
	body := `{"jsonrpc":"2.0","id":6,"method":"tools/list"}`
	w := pinCall(e, key, "/mcp", body, map[string]string{"Content-Type": "application/json", "Accept-Language": language})
	var reply struct {
		ID     int
		Result struct{ Tools []mcp.Tool }
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &reply) != nil || reply.ID != 6 {
		t.Fatalf("unexpected tools/list reply: HTTP %d", w.Code)
	}
	for _, tool := range reply.Result.Tools {
		if tool.Name == "mcp-demo-docs__connect" {
			if tool.Description != want {
				t.Errorf("tools/list description %q, want %q", tool.Description, want)
			}
			return
		}
	}
	t.Error("missing mcp-demo-docs__connect in tools/list")
}

func TestMCPAccountInstructionsPublicURL(t *testing.T) {
	const origin = "https://gateway.example.test"
	for _, tc := range []struct{ suffix, path string }{
		{"?", ""}, {"#", ""}, {"/?", ""}, {"/?#", ""},
		{"/team%3F%23/?#", "/team%3F%23"}, // Escaped delimiters belong to the path.
	} {
		base := origin + tc.suffix
		if !config.ValidSetupURL(base) {
			t.Fatalf("not a valid self-hosted URL: %s", base)
		}
		pr := mcpProvider{g: &Gateway{Cfg: &config.Config{PublicURL: base}}}
		got := pr.accountInstructions(t.Context(), &manifest.Manifest{ID: "docs", Name: "Docs"})
		want := origin + tc.path + "/keys?open=mcp%3Adocs"
		if !strings.Contains(got, want) {
			t.Errorf("public URL %q: got %q, want a link to %q", base, got, want)
		}
	}
	for _, suffix := range []string{"?existing=value", "#section"} {
		if config.ValidSetupURL(origin + suffix) {
			t.Errorf("unexpectedly valid nonempty query or fragment %q", suffix)
		}
	}
}

func TestMCPAccountInstructionsWithoutName(t *testing.T) {
	e := setup(t)
	m := *e.g.plugin("mcp-demo-docs")
	m.Name = " "
	e.g.SetPlugins([]*manifest.Manifest{&m})
	checkMCPConnectDescription(t, e, "kb", "en", "[mcp-demo-docs] Account setup is required. Call this tool for instructions.")

	pr := mcpProvider{g: &Gateway{Cfg: &config.Config{PublicURL: "https://gateway.example.test"}}}
	got := pr.accountInstructions(t.Context(), &manifest.Manifest{ID: "docs", Name: " "})
	if got != "Open https://gateway.example.test/keys?open=mcp%3Adocs and add your docs personal access token, then try again." {
		t.Errorf("expected the plugin ID as on the keys page, got %q", got)
	}
}

func TestGitHubMCPUpstreamHeadersRejectZeroGrantedTools(t *testing.T) {
	m, err := manifest.LoadFile(filepath.Join("..", "..", "plugins", "mcp", "github.yaml"))
	if err != nil {
		t.Fatalf("load github.yaml: %v", err)
	}
	cfg := &config.Config{
		Vault: map[string]map[string]string{
			"mcp-github": {"alice": "ghu_test_token"},
		},
	}
	ledger := meter.New()
	defer ledger.Close()
	g := New(cfg, []*manifest.Manifest{m}, ledger, catalog.New())
	p := &access.Principal{User: "alice", Groups: []string{"engineering"}}

	if _, _, err := g.upstreamHeaders(p, m, map[string]bool{}); !errors.Is(err, access.ErrNotEntitled) {
		t.Fatalf("expected ErrNotEntitled when allowed tools map is empty, got %v", err)
	}

	hdrs, credKey, err := g.upstreamHeaders(p, m, map[string]bool{"get_me": true, "list_issues": true})
	if err != nil {
		t.Fatalf("unexpected error with granted tools: %v", err)
	}
	if credKey != "mcp-github|alice" {
		t.Fatalf("unexpected credKey %q", credKey)
	}
	if hdrs["Authorization"] != "Bearer ghu_test_token" {
		t.Fatalf("unexpected Authorization header %q", hdrs["Authorization"])
	}
	if hdrs["X-MCP-Tools"] != "get_me,list_issues" {
		t.Fatalf("unexpected X-MCP-Tools header %q", hdrs["X-MCP-Tools"])
	}
}

func TestMCPRejectsOversizedToolNames(t *testing.T) {
	e := setup(t)
	countRows := func() int {
		t.Helper()
		n := 0
		if err := e.g.Ledger.Each(func(meter.Row) { n++ }); err != nil {
			t.Fatalf("read ledger: %v", err)
		}
		return n
	}
	longName := "mcp-demo-docs__" + strings.Repeat("a", 4096)
	beforeRows := countRows()

	for name, body := range map[string]string{
		"direct tools/call": `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + longName + `","arguments":{}}}`,
		"via call_tool":     `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"call_tool","arguments":{"name":"` + longName + `","arguments":{}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			w := pinCall(e, "kb", "/mcp", body, map[string]string{"Content-Type": "application/json"})
			if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("HTTP %d, request ID %q, body %q", w.Code, w.Header().Get("X-Tollarch-Request-Id"), w.Body.String())
			}
			var reply mcp.Response
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil {
				t.Fatalf("invalid JSON-RPC reply: %v", err)
			}
			if reply.Error == nil || reply.Error.Code != -32602 {
				t.Fatalf("want -32602, got err=%+v body=%q", reply.Error, w.Body.String())
			}
			if w.Body.Len() >= 512 || strings.Contains(w.Body.String(), "aaaa") {
				t.Fatalf("response unbounded or echoes tool name (%d bytes): %q", w.Body.Len(), w.Body.String())
			}
		})
	}

	// Oversized unknown method and find_tools query through real HTTP /mcp.
	t.Run("oversized method", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":4,"method":"` + strings.Repeat("m", 1024) + `"}`
		w := pinCall(e, "kb", "/mcp", body, map[string]string{"Content-Type": "application/json"})
		var reply mcp.Response
		if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Request-Id") == "" || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
			reply.Error == nil || reply.Error.Code != -32601 || reply.Error.Message != "method not found" || strings.Contains(w.Body.String(), "mmmm") {
			t.Fatalf("unexpected oversized method reply: HTTP %d body=%q", w.Code, w.Body.String())
		}
	})
	t.Run("oversized find_tools query", func(t *testing.T) {
		body := `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"find_tools","arguments":{"query":"` + strings.Repeat("q", 2048) + `"}}}`
		w := pinCall(e, "kb", "/mcp", body, map[string]string{"Content-Type": "application/json"})
		var reply struct {
			Result mcp.Result
			Error  *mcp.RPCError
		}
		if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Request-Id") == "" || json.Unmarshal(w.Body.Bytes(), &reply) != nil ||
			reply.Error != nil || !reply.Result.IsError || strings.Contains(w.Body.String(), "qqqq") {
			t.Fatalf("unexpected oversized find_tools reply: HTTP %d body=%q", w.Code, w.Body.String())
		}
	})

	if afterRows := countRows(); afterRows != beforeRows {
		t.Fatalf("oversized tool name wrote ledger rows: before=%d after=%d", beforeRows, afterRows)
	}

	// Defense-in-depth directly at mcpProvider.CallTool (both empty and oversized).
	for _, directName := range []string{"", strings.Repeat("b", mcp.MaxToolNameBytes+1)} {
		res, err := (mcpProvider{g: e.g}).CallTool(t.Context(), directName, nil)
		if err != nil || !res.IsError || len(res.Content) != 1 || res.Content[0].Text != "invalid tool name" || strings.Contains(res.Content[0].Text, "bbbb") {
			t.Fatalf("direct CallTool(%d bytes) unexpected result: res=%+v err=%v", len(directName), res, err)
		}
	}

	// Control: normal valid call still succeeds.
	okBody := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"mcp-demo-docs__connect","arguments":{}}}`
	w := pinCall(e, "kb", "/mcp", okBody, map[string]string{"Content-Type": "application/json"})
	var okReply struct {
		Result mcp.Result
		Error  *mcp.RPCError
	}
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &okReply) != nil || okReply.Error != nil || okReply.Result.IsError {
		t.Fatalf("control call failed: HTTP %d body=%s", w.Code, w.Body.String())
	}
}

func TestDemoErrorTruncatesLongMessages(t *testing.T) {
	if got := demoError("short error"); got != "short error" {
		t.Fatalf("short message changed: %q", got)
	}
	atLimit := strings.Repeat("x", publicDemoErrorBytes)
	if got := demoError(atLimit); got != atLimit {
		t.Fatalf("message at limit changed: len=%d", len(got))
	}
	// Multi-byte rune straddling the 512-byte cut must be dropped cleanly.
	longUTF8 := strings.Repeat("x", publicDemoErrorBytes-1) + "中文"
	got := demoError(longUTF8)
	if !strings.HasSuffix(got, "…") || len(got) >= len(longUTF8) || strings.ContainsRune(got, '\uFFFD') {
		t.Fatalf("unexpected truncated UTF-8 message: len=%d tail=%q", len(got), got[max(0, len(got)-8):])
	}
	if got != strings.Repeat("x", publicDemoErrorBytes-1)+"…" {
		t.Fatalf("unexpected truncation output: len=%d", len(got))
	}
}
