package gateway

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/seal"
)

func catalogTestSealKey(t *testing.T) {
	t.Helper()
	key := make([]byte, 32)
	for i := range key {
		key[i] = byte(i + 7)
	}
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(key))
}

func TestConnectionCatalogDiscoveryForCustomRelay(t *testing.T) {
	e := setup(t)
	catalogTestSealKey(t)
	const secret = "test-relay-catalog-secret-9"
	var hits atomic.Int32
	var gotAuth, gotPath string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		gotAuth, gotPath = r.Header.Get("Authorization"), r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"data":[{"id":"relay-model-a"},{"id":"relay-model-b"}]}`)
	}))
	defer srv.Close()

	code, _, raw := e.do("POST", "/admin/api/connections", "ka", map[string]any{
		"id": "relay-account", "name": "Team relay", "base_url": srv.URL + "/v1",
		"provider": "custom-relay", "proxy": "direct", "api_key": secret,
		"deployments": []map[string]any{},
	})
	if code != http.StatusCreated {
		t.Fatalf("create relay connection: %d %s", code, raw)
	}

	code, data, raw := e.do("POST", "/admin/api/provider-models/custom-relay", "ka", map[string]any{
		"connection_id": "relay-account", "proxy": "direct",
	})
	if code != http.StatusOK {
		t.Fatalf("stored-credential discovery: %d %s", code, raw)
	}
	models, _ := data["models"].([]any)
	if len(models) != 2 || models[0] != "relay-model-a" || hits.Load() != 1 ||
		gotAuth != "Bearer "+secret || gotPath != "/v1/models" {
		t.Fatalf("discovery did not use the stored credential at the relay catalog: hits=%d auth=%q path=%q raw=%s", hits.Load(), gotAuth, gotPath, raw)
	}
	if strings.Contains(raw, secret) {
		t.Fatal("discovery response leaked the stored secret")
	}
}

func TestQwenConnectionCatalogOriginGuard(t *testing.T) {
	e := setup(t)
	catalogTestSealKey(t)
	code, _, raw := e.do("POST", "/admin/api/connections", "ka", map[string]any{
		"id": "bailian-team", "name": "Bailian team",
		"base_url": "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1",
		"proxy":    "direct", "api_key": "test-qwen-catalog-secret-3",
		"deployments": []map[string]any{},
	})
	if code != http.StatusCreated {
		t.Fatalf("create qwen connection: %d %s", code, raw)
	}
	code, _, raw = e.do("POST", "/admin/api/provider-models/qwen", "ka", map[string]any{
		"connection_id": "bailian-team", "base_url": "https://evil.example.invalid/v1", "proxy": "direct",
	})
	if code != http.StatusBadRequest || !strings.Contains(raw, "origin") {
		t.Fatalf("workspace credential must stay on its own origin: %d %s", code, raw)
	}
	if strings.Contains(raw, "test-qwen-catalog-secret-3") {
		t.Fatal("origin guard leaked the stored secret")
	}
}
