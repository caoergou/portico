package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/config"
	"github.com/caoergou/portico/internal/manifest"
	"github.com/caoergou/portico/internal/mcp"
	"github.com/caoergou/portico/internal/meter"
)

func TestMCPAccountInstructions(t *testing.T) {
	checkServerLocaleKeys(t, "mcpAccountInstructions", mcpAccountInstructions)
	e := setup(t) // Bob has read access but has not added his token.
	e.g.Cfg.PublicURL = "https://gateway.example.test/"
	const link = "https://gateway.example.test/keys?open=mcp%3Amcp-demo-docs"
	const en = "Open " + link + " and add your Demo docs personal access token, then try again."
	const zh = "请打开 " + link + " 添加你的 Demo docs 个人访问令牌，然后重试。"
	for _, tc := range []struct {
		tool, language, want string
		isError              bool
	}{
		{"connect", "en", en, false},
		{"connect", "en;q=0.2, zh-Hans;q=0.9", zh, false},
		{"whoami", "en", en, true},
		{"whoami", "zh-CN", zh, true},
		{"whoami", "fr", en, true},
		{"create-doc", "zh-CN", "", true}, // A token cannot grant write access.
	} {
		t.Run(tc.tool+"/"+tc.language, func(t *testing.T) {
			body := `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"mcp-demo-docs__` + tc.tool + `","arguments":{}}}`
			w := pinCall(e, "kb", "/mcp", body, map[string]string{"Content-Type": "application/json", "Accept-Language": tc.language})
			id := w.Header().Get("X-Portico-Request-Id")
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

func TestMCPAccountInstructionsWithoutName(t *testing.T) {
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
