package gateway

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
)

func newExperimentalFlagEnv(t *testing.T, profile string) (*Gateway, http.Handler, *atomic.Int32) {
	t.Helper()
	var upstreamHits atomic.Int32
	up := &mcp.MockUpstream{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		up.Handler("X-Demo-User-Token").ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)

	dir := t.TempDir()
	write(t, dir, "model.yaml", `id: model-mock
kind: model
name: Mock
catalog: { provider: mock }
models: [echo]
upstream: { protocol: mock }
meter:
  - dim: tokens
    price: { currency: USD, input_per_mtok: 1, output_per_mtok: 2 }
`)
	write(t, dir, "search.yaml", "id: search-mock\nkind: tool\ncategory: web-search@1\nadapter: mock-search\n")
	write(t, dir, "image.yaml", `id: image-mock
kind: tool
category: image-generation@1
adapter: mock-image
meter:
  - dim: output_image
    price: { currency: CNY, tiers: [ { max_pixels: 2.61e6, per_unit: 0.13 } ] }
`)
	write(t, dir, "mcp.yaml", `id: mcp-demo-docs
kind: mcp
name: Demo docs
upstream: { url: "`+upstream.URL+`/mcp" }
credential: per_user_oauth
oauth: { provider: demo, inject: { header: X-Demo-User-Token } }
tools:
  read: [whoami, search-doc]
  write: [create-doc]
meter:
  - dim: call
    quantity: 1
    price: { currency: CNY, per_unit: 0 }
`)
	plugins, err := manifest.LoadDirs([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Profile:   profile,
		PublicURL: "http://tollarch.test",
		Users: map[string]config.User{
			"alice": {Groups: []string{"admins"}},
			"bob":   {Groups: []string{"eng"}},
		},
		Keys: []config.Key{
			{Key: "ka", User: "alice"},
			{Key: "kb", User: "bob"},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}, Tools: map[string][]string{"mcp-demo-docs": {"read", "write"}}},
			"eng":    {Allow: []string{"*"}, Tools: map[string][]string{"mcp-demo-docs": {"read"}}},
		},
		Vault: map[string]map[string]string{
			"mcp-demo-docs": {"alice": "alice-token"},
		},
	}
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })
	g := New(cfg, plugins, ledger, catalog.New())
	if err := g.Access.UseStore(""); err != nil {
		t.Fatal(err)
	}
	return g, g.Handler(), &upstreamHits
}

func assertExperimentalDisabledResponse(t *testing.T, w *httptest.ResponseRecorder, label string) {
	t.Helper()
	if w.Code != http.StatusNotFound {
		t.Fatalf("%s: status = %d, want 404 (body=%s)", label, w.Code, w.Body.String())
	}
	var payload struct {
		Error struct {
			Type    string `json:"type"`
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("%s: invalid JSON body %q: %v", label, w.Body.String(), err)
	}
	if payload.Error.Type != "not_found" {
		t.Fatalf("%s: error.type = %q, want %q", label, payload.Error.Type, "not_found")
	}
	if payload.Error.Code != errCodeExperimentalCapabilityHubDisabled {
		t.Fatalf("%s: error.code = %q, want %q", label, payload.Error.Code, errCodeExperimentalCapabilityHubDisabled)
	}
	if strings.TrimSpace(payload.Error.Message) == "" {
		t.Fatalf("%s: error.message must be non-empty", label)
	}
}

func doRecordedRequest(h http.Handler, g *Gateway, method, path, bearer, body string, headers map[string]string) *httptest.ResponseRecorder {
	var r io.Reader
	if body != "" {
		r = bytes.NewBufferString(body)
	}
	req := httptest.NewRequest(method, path, r)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	g.Bus.Wait()
	return w
}

func TestExperimentalCapabilityHubEnabledFromEnv(t *testing.T) {
	cases := []struct {
		name  string
		value string
		unset bool
		want  bool
	}{
		{name: "unset", unset: true, want: false},
		{name: "empty", value: "", want: false},
		{name: "spaces", value: "   ", want: false},
		{name: "false_lower", value: "false", want: false},
		{name: "false_upper", value: "FALSE", want: false},
		{name: "zero", value: "0", want: false},
		{name: "no", value: "no", want: false},
		{name: "off", value: "off", want: false},
		{name: "invalid", value: "enabled", want: false},
		{name: "two", value: "2", want: false},
		{name: "one", value: "1", want: true},
		{name: "true_lower", value: "true", want: true},
		{name: "true_upper", value: "TRUE", want: true},
		{name: "true_mixed_spaces", value: "  True \t", want: true},
		{name: "yes_lower", value: "yes", want: true},
		{name: "yes_upper", value: "YES", want: true},
		{name: "on_lower", value: "on", want: true},
		{name: "on_upper", value: "ON", want: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unset {
				t.Setenv(EnvExperimentalCapabilityHub, "")
				_ = os.Unsetenv(EnvExperimentalCapabilityHub)
				// Unset explicitly via empty string and also verify os.Unsetenv behavior via t.Setenv cleanup.
			} else {
				t.Setenv(EnvExperimentalCapabilityHub, tc.value)
			}
			if got := ExperimentalCapabilityHubEnabledFromEnv(); got != tc.want {
				t.Fatalf("ExperimentalCapabilityHubEnabledFromEnv(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestExperimentalCapabilityHubDisabledByDefault(t *testing.T) {
	for _, envVal := range []string{"", "false"} {
		name := "unset"
		if envVal != "" {
			name = "explicit_" + envVal
		}
		t.Run(name, func(t *testing.T) {
			t.Setenv(EnvExperimentalCapabilityHub, envVal)
			g, h, upstreamHits := newExperimentalFlagEnv(t, "")
			if g.ExperimentalCapabilityHubEnabled() {
				t.Fatal("expected ExperimentalCapabilityHubEnabled() to default to false")
			}

			cases := []struct {
				method string
				path   string
				key    string
				body   string
			}{
				{http.MethodPost, "/v1/images/generations", "ka", `{"prompt":"a tollarch","size":"1K"}`},
				{http.MethodPost, "/mcp", "ka", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`},
				{http.MethodPost, "/mcp", "ka", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mcp-demo-docs__whoami","arguments":{}}}`},
				{http.MethodGet, "/mcp", "ka", ""},
				{http.MethodDelete, "/mcp", "ka", ""},
				{http.MethodGet, "/mcp/foo", "ka", ""},
				{http.MethodPut, "/portal/api/vault/mcp-demo-docs", "kb", `{"token":"bob-secret-token"}`},
				{http.MethodDelete, "/portal/api/vault/mcp-demo-docs", "ka", ""},
				{http.MethodPost, "/portal/api/try/images/generations", "ka", `{"prompt":"a tollarch","size":"1K"}`},
			}
			for _, tc := range cases {
				w := doRecordedRequest(h, g, tc.method, tc.path, tc.key, tc.body, nil)
				assertExperimentalDisabledResponse(t, w, tc.method+" "+tc.path)
			}

			if hits := upstreamHits.Load(); hits != 0 {
				t.Fatalf("expected 0 upstream MCP requests while disabled, got %d", hits)
			}
			if got := g.Access.VaultToken("mcp-demo-docs", "bob"); got != "" {
				t.Fatalf("expected disabled PUT /portal/api/vault not to write demo vault, got %q", got)
			}
			if got := g.Access.VaultToken("mcp-demo-docs", "alice"); got != "alice-token" {
				t.Fatalf("expected disabled DELETE /portal/api/vault not to mutate demo vault, got %q", got)
			}
			if rows := mustLedgerRecent(t, g.Ledger, "", 20); len(rows) != 0 {
				t.Fatalf("expected 0 ledger rows for disabled experimental routes, got %d (%+v)", len(rows), rows)
			}

			for _, path := range []string{"/v1/search", "/portal/api/try/search"} {
				if w := doRecordedRequest(h, g, http.MethodPost, path, "ka", `{"query":"tollarch"}`, nil); w.Code != 200 {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body)
				}
			}
			// Auth and origin boundaries remain enforced even when experimental routes are disabled.
			if w := doRecordedRequest(h, g, http.MethodPost, "/v1/search", "", `{"query":"tollarch"}`, nil); w.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated /v1/search = %d, want 401", w.Code)
			}
			if w := doRecordedRequest(h, g, http.MethodPost, "/mcp", "", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, nil); w.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated /mcp = %d, want 401", w.Code)
			}
			if w := doRecordedRequest(h, g, http.MethodPost, "/mcp", "ka", `{"jsonrpc":"2.0","id":1,"method":"initialize"}`, map[string]string{"Origin": "https://evil.example"}); w.Code != http.StatusForbidden {
				t.Fatalf("cross-origin /mcp = %d, want 403", w.Code)
			}
			if w := doRecordedRequest(h, g, http.MethodPut, "/portal/api/vault/mcp-demo-docs", "", `{"token":"x"}`, nil); w.Code != http.StatusUnauthorized {
				t.Fatalf("unauthenticated /portal/api/vault = %d, want 401", w.Code)
			}
		})
	}
}

func TestExperimentalCapabilityHubSelfhostVaultPlaneSplitWhenDisabled(t *testing.T) {
	t.Setenv(EnvExperimentalCapabilityHub, "false")
	g, h, _ := newExperimentalFlagEnv(t, "selfhost")

	// In selfhost mode, data-plane API keys must still be rejected on portal routes with 403.
	w := doRecordedRequest(h, g, http.MethodPut, "/portal/api/vault/mcp-demo-docs", "kb", `{"token":"x"}`, nil)
	if w.Code != http.StatusForbidden {
		t.Fatalf("selfhost API key on disabled /portal/api/vault = %d, want 403 (body=%s)", w.Code, w.Body.String())
	}
	if got := g.Access.VaultToken("mcp-demo-docs", "bob"); got != "" {
		t.Fatalf("expected no vault write on rejected selfhost request, got %q", got)
	}
}

func TestExperimentalCapabilityHubEnabledViaEnv(t *testing.T) {
	t.Setenv(EnvExperimentalCapabilityHub, "true")
	g, h, upstreamHits := newExperimentalFlagEnv(t, "")
	if !g.ExperimentalCapabilityHubEnabled() {
		t.Fatal("expected ExperimentalCapabilityHubEnabled() to be true when env=true")
	}

	if w := doRecordedRequest(h, g, http.MethodPost, "/v1/search", "ka", `{"query":"tollarch"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /v1/search enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/v1/images/generations", "ka", `{"prompt":"a tollarch","size":"1K"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /v1/images/generations enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/mcp", "ka", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25"}}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /mcp initialize enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/mcp", "ka", `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"mcp-demo-docs__whoami","arguments":{}}}`, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "alice-token") {
		t.Fatalf("POST /mcp tools/call enabled = %d (%s)", w.Code, w.Body.String())
	}
	if upstreamHits.Load() == 0 {
		t.Fatal("expected upstream MCP server to be called when enabled")
	}
	if w := doRecordedRequest(h, g, http.MethodPut, "/portal/api/vault/mcp-demo-docs", "kb", `{"token":"bob-token"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("PUT /portal/api/vault enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if got := g.Access.VaultToken("mcp-demo-docs", "bob"); got != "bob-token" {
		t.Fatalf("vault token after enabled PUT = %q, want %q", got, "bob-token")
	}
	if w := doRecordedRequest(h, g, http.MethodDelete, "/portal/api/vault/mcp-demo-docs", "kb", "", nil); w.Code != http.StatusOK {
		t.Fatalf("DELETE /portal/api/vault enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if got := g.Access.VaultToken("mcp-demo-docs", "bob"); got != "" {
		t.Fatalf("vault token after enabled DELETE = %q, want empty", got)
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/portal/api/try/search", "ka", `{"query":"tollarch"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /portal/api/try/search enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/portal/api/try/images/generations", "ka", `{"prompt":"a tollarch","size":"1K"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /portal/api/try/images/generations enabled = %d, want 200 (%s)", w.Code, w.Body.String())
	}
}

func TestCoreRoutesUnaffectedWhenExperimentalCapabilityHubDisabled(t *testing.T) {
	t.Setenv(EnvExperimentalCapabilityHub, "")
	g, h, _ := newExperimentalFlagEnv(t, "")
	if g.ExperimentalCapabilityHubEnabled() {
		t.Fatal("expected experimental capability hub disabled by default")
	}

	if w := doRecordedRequest(h, g, http.MethodGet, "/healthz", "", "", nil); w.Code != http.StatusOK || w.Body.String() != "ok" {
		t.Fatalf("GET /healthz = %d %q, want 200 ok", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodGet, "/readyz", "", "", nil); w.Code != http.StatusOK || w.Body.String() != "ready" {
		t.Fatalf("GET /readyz = %d %q, want 200 ready", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodGet, "/v1/models", "kb", "", nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "mock/echo") {
		t.Fatalf("GET /v1/models = %d %s", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/v1/chat/completions", "kb", `{"model":"mock/echo","messages":[{"role":"user","content":"hi core"}]}`, nil); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "You said: hi core") {
		t.Fatalf("POST /v1/chat/completions = %d %s", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/v1/responses", "kb", `{"model":"mock/echo","input":"hi responses"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /v1/responses = %d %s", w.Code, w.Body.String())
	}
	if w := doRecordedRequest(h, g, http.MethodPost, "/v1/messages", "kb", `{"model":"mock/echo","max_tokens":16,"messages":[{"role":"user","content":"hi messages"}]}`, nil); w.Code != http.StatusOK {
		t.Fatalf("POST /v1/messages = %d %s", w.Code, w.Body.String())
	}
}

// The console hides the tools, MCP and skills tab unless /portal/api/me says
// this installation serves them.
func TestPortalMeReportsCapabilityHub(t *testing.T) {
	t.Setenv(EnvExperimentalCapabilityHub, "")
	g, h, _ := newExperimentalFlagEnv(t, "")
	for _, enabled := range []bool{false, true} {
		g.SetExperimentalCapabilityHubEnabled(enabled)
		w := doRecordedRequest(h, g, http.MethodGet, "/portal/api/me", "kb", "", nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /portal/api/me = %d %s", w.Code, w.Body.String())
		}
		var me struct {
			CapabilityHub *bool `json:"capability_hub"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &me); err != nil || me.CapabilityHub == nil || *me.CapabilityHub != enabled {
			t.Fatalf("capability_hub = %v (err %v), want %v: %s", me.CapabilityHub, err, enabled, w.Body.String())
		}
	}
}
