package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestWave3_AdminOnboardingRateCardToMemberCardsTryLimitsAndSkills(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEYS", "k1:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=")

	const probeKey = "test-w3-integ-probe-secret"
	const vaultKey = "test-w3-integ-vault-secret"

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+probeKey && r.Header.Get("Authorization") != "Bearer "+vaultKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":[{"id":"deepseek-reasoner"},{"id":"deepseek-chat"}]}`))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
			if r.Header.Get("Authorization") != "Bearer "+vaultKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{
				"id":"chatcmpl-w3-integ",
				"model":"deepseek-reasoner",
				"choices":[{"index":0,"message":{"role":"assistant","content":"hello from wave3"},"finish_reason":"stop"}],
				"usage":{"prompt_tokens":100,"completion_tokens":50}
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	dir := t.TempDir()
	skillDir := filepath.Join(dir, "skills", "demo")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: Wave 3 skill.\n---\n# Demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "skill.yaml"), []byte("id: skill-demo\nkind: skill\nname: Demo skill\npath: skills/demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	plugins, err := manifest.LoadDirs([]string{dir})
	if err != nil {
		t.Fatalf("LoadDirs: %v", err)
	}

	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile: "selfhost", PublicURL: "https://portal.example.test",
		DatabasePath: filepath.Join(dir, "tollarch.db"),
		Users:        map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}, "bob": {Name: "Bob", Groups: []string{"eng"}}},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*", "skill:skill-demo"}, Budget: map[string]float64{"USD": 1.0}},
		},
		Plugins: plugins, Catalog: catalog.NewEmbedded(), SessionSecret: strings.Repeat("x", 32), AttachLedger: true,
	})
	cfg := g.Cfg
	if err := g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels: %v", err)
	}

	sessionCookie := func(user string) *http.Cookie {
		rec := httptest.NewRecorder()
		setSession(g, rec, user, time.Hour)
		return rec.Result().Cookies()[0]
	}
	adminCookie := sessionCookie("alice")
	memberCookie := sessionCookie("bob")
	h := g.Handler()

	doReq := func(method, path string, cookie *http.Cookie, bearer string, body any) (int, string, http.Header) {
		t.Helper()
		var buf bytes.Reader
		if body != nil {
			b, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			buf = *bytes.NewReader(b)
		}
		var req *http.Request
		if body != nil {
			req = httptest.NewRequest(method, cfg.PublicURL+path, &buf)
			req.Header.Set("Content-Type", "application/json")
		} else {
			req = httptest.NewRequest(method, cfg.PublicURL+path, nil)
		}
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set("Origin", cfg.PublicURL)
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String(), rec.Header()
	}

	// 1. Admin live-probes models using transient api_key and receives models.dev enrichment without echoing secret.
	probeCode, probeRaw, _ := doReq(http.MethodPost, "/admin/api/provider-models/deepseek", adminCookie, "", map[string]any{
		"proxy":    "direct",
		"api_key":  probeKey,
		"base_url": upstream.URL + "/v1",
	})
	if probeCode != http.StatusOK || strings.Contains(probeRaw, probeKey) || !strings.Contains(probeRaw, `"deepseek-reasoner"`) || !strings.Contains(probeRaw, `"catalog_rate_card"`) {
		t.Fatalf("admin live probe failed: code=%d raw=%s", probeCode, probeRaw)
	}

	// 2. Admin creates connection with Vault api_key, weight=3, and custom RateCard (500000 / 1500000 microdollars per 1M), then enables it.
	createCode, createRaw, _ := doReq(http.MethodPost, "/admin/api/connections", adminCookie, "", map[string]any{
		"id":       "conn-deepseek",
		"name":     "DeepSeek",
		"base_url": upstream.URL + "/v1",
		"proxy":    "direct",
		"api_key":  vaultKey,
		"weight":   3,
		"deployments": []map[string]any{
			{
				"id":             "dep-ds-reasoner",
				"name":           "DeepSeek Reasoner",
				"protocol":       "openai-chat",
				"public_model":   "deepseek-reasoner",
				"upstream_model": "deepseek-reasoner",
				"enabled":        false,
				"weight":         3,
				"rate_card": map[string]any{
					"currency":                   "USD",
					"input_microdollars_per_1m":  500000,
					"output_microdollars_per_1m": 1500000,
				},
			},
		},
	})
	if createCode != http.StatusCreated || strings.Contains(createRaw, vaultKey) {
		t.Fatalf("create connection failed: code=%d raw=%s", createCode, createRaw)
	}
	updateCode, updateRaw, _ := doReq(http.MethodPut, "/admin/api/connections/conn-deepseek", adminCookie, "", map[string]any{
		"id":       "conn-deepseek",
		"name":     "DeepSeek",
		"base_url": upstream.URL + "/v1",
		"proxy":    "direct",
		"revision": 1,
		"weight":   3,
		"deployments": []map[string]any{
			{
				"id":             "dep-ds-reasoner",
				"name":           "DeepSeek Reasoner",
				"protocol":       "openai-chat",
				"public_model":   "deepseek-reasoner",
				"upstream_model": "deepseek-reasoner",
				"revision":       1,
				"enabled":        true,
				"weight":         3,
				"rate_card": map[string]any{
					"currency":                   "USD",
					"input_microdollars_per_1m":  500000,
					"output_microdollars_per_1m": 1500000,
				},
			},
		},
	})
	if updateCode != http.StatusOK || strings.Contains(updateRaw, vaultKey) {
		t.Fatalf("enable deployment failed: code=%d raw=%s", updateCode, updateRaw)
	}

	// 3. Member requests GET /portal/api/models -> sees ready state & strict INV-11 redaction.
	modelsCode, modelsRaw, modelsHdr := doReq(http.MethodGet, "/portal/api/models", memberCookie, "", nil)
	if modelsCode != http.StatusOK || modelsHdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("GET /portal/api/models failed: code=%d cc=%q raw=%s", modelsCode, modelsHdr.Get("Cache-Control"), modelsRaw)
	}
	for _, secret := range []string{upstream.URL, "conn-deepseek", "dep-ds-reasoner", vaultKey, "rate_card", "500000"} {
		if strings.Contains(modelsRaw, secret) {
			t.Fatalf("INV-11 redaction violation in /portal/api/models: leaked %q in %s", secret, modelsRaw)
		}
	}
	var modelsResp struct {
		Models []struct {
			ID              string   `json:"id"`
			Availability    string   `json:"availability"`
			ClientProtocols []string `json:"client_protocols"`
		} `json:"models"`
		SoftBudget *struct {
			Status string `json:"status"`
		} `json:"soft_budget"`
	}
	if err := json.Unmarshal([]byte(modelsRaw), &modelsResp); err != nil || len(modelsResp.Models) != 1 {
		t.Fatalf("expected 1 member model, got err=%v raw=%s", err, modelsRaw)
	}
	if modelsResp.Models[0].ID != "deepseek-reasoner" || modelsResp.Models[0].Availability != "ready" {
		t.Fatalf("unexpected member model card: %+v", modelsResp.Models[0])
	}

	// 4. Member runs inline smoke test via POST /portal/api/try and settles ledger with custom RateCard.
	tryCode, tryRaw, _ := doReq(http.MethodPost, "/portal/api/try", memberCookie, "", map[string]any{
		"model":    "deepseek-reasoner",
		"protocol": "openai-chat",
		"prompt":   "hi",
	})
	var tryResp struct {
		OK        bool   `json:"ok"`
		Reply     string `json:"reply"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal([]byte(tryRaw), &tryResp); err != nil || tryCode != http.StatusOK || !tryResp.OK || !strings.Contains(tryResp.Reply, "hello from wave3") {
		t.Fatalf("POST /portal/api/try failed: code=%d err=%v raw=%s", tryCode, err, tryRaw)
	}

	// Verify SQLite settled row uses custom rate_card (100 * 500000 + 50 * 1500000) / 1e6 = 125 microdollars.
	rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{UserID: "bob", Limit: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected 1 settled usage row, got %+v err=%v", rows, err)
	}
	if rows[0].PriceSource != "rate_card" || rows[0].Microdollars == nil || *rows[0].Microdollars != 125 {
		t.Fatalf("expected custom rate_card settlement 125 microdollars, got source=%q cost=%v", rows[0].PriceSource, rows[0].Microdollars)
	}

	// 5. Member creates tla_ key and reads /.well-known/agent-skills/index.json and /v1/me/limits.
	bobKey, _, err := g.Access.CreateKey("bob", "bob-w3-key")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	skillsCode, skillsRaw, _ := doReq(http.MethodGet, "/.well-known/agent-skills/index.json", nil, bobKey, nil)
	var skillsIdx struct {
		Skills []struct {
			Name   string `json:"name"`
			Digest string `json:"digest"`
		} `json:"skills"`
	}
	if err := json.Unmarshal([]byte(skillsRaw), &skillsIdx); err != nil || skillsCode != http.StatusOK || len(skillsIdx.Skills) != 1 || skillsIdx.Skills[0].Name != "demo-skill" || !strings.HasPrefix(skillsIdx.Skills[0].Digest, "sha256:") {
		t.Fatalf("GET /.well-known/agent-skills/index.json failed: code=%d err=%v raw=%s", skillsCode, err, skillsRaw)
	}
	limCode, limRaw, _ := doReq(http.MethodGet, "/v1/me/limits", nil, bobKey, nil)
	var limResp struct {
		SpentMicrodollars int64 `json:"spent_microdollars"`
	}
	if err := json.Unmarshal([]byte(limRaw), &limResp); err != nil || limCode != http.StatusOK || limResp.SpentMicrodollars != 125 {
		t.Fatalf("GET /v1/me/limits expected spent_microdollars=125, got code=%d err=%v raw=%s", limCode, err, limRaw)
	}
}
