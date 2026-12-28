package gateway

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/catalog"
	"github.com/caoergou/portico/internal/config"
	"github.com/caoergou/portico/internal/manifest"
	"github.com/caoergou/portico/internal/meter"
)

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
