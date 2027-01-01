package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func captureLogsForTest(t *testing.T) *lockedLogBuffer {
	t.Helper()
	var buf lockedLogBuffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})
	return &buf
}

func testSealKey(seed byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{seed}, 32))
}

func newVaultTestEnv(t *testing.T, dir string, selfhost bool) (*env, *http.Cookie, *http.Cookie) {
	t.Helper()
	if dir == "" {
		dir = t.TempDir()
	}
	profile := ""
	var oidcCfg *config.OIDC
	if selfhost {
		profile = "selfhost"
		oidcCfg = &config.OIDC{
			Issuer:        "mock",
			ClientID:      "tollarch",
			ClientSecret:  "mock",
			UserClaim:     "sub",
			AdminSubject:  "alice",
			DefaultGroups: []string{"eng"},
			SessionSecret: strings.Repeat("v", 32),
		}
	}
	cfg := &config.Config{
		Profile:   profile,
		PublicURL: "https://portal.example.test",
		Database:  filepath.Join(dir, "tollarch.db"),
		Users: map[string]config.User{
			"alice": {Name: "Alice", Groups: []string{"admins", "eng"}},
			"bob":   {Name: "Bob", Groups: []string{"eng"}},
			"carol": {Name: "Carol", Groups: []string{"design"}},
		},
		Keys: []config.Key{
			{Key: "ka", User: "alice", Name: "alice-key"},
			{Key: "kb", User: "bob", Name: "bob-key"},
			{Key: "kc", User: "carol", Name: "carol-key"},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {Allow: []string{"model:*", "tool:*", "mcp:*"}},
			"design": {Allow: []string{"tool:image-generation"}},
		},
		OIDC: oidcCfg,
	}
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })

	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(cfg.Database); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	if err := ledger.AttachStore(g.Access.Store()); err != nil {
		t.Fatal(err)
	}

	var aliceCookie, bobCookie *http.Cookie
	if selfhost {
		mgr, err := auth.New(context.Background(), auth.Config{
			Issuer:        "mock",
			PublicURL:     cfg.PublicURL,
			UserClaim:     "sub",
			SessionSecret: strings.Repeat("v", 32),
			DefaultGroups: []string{"eng"},
		})
		if err != nil {
			t.Fatal(err)
		}
		g.Auth = mgr
		issue := func(user string) *http.Cookie {
			w := httptest.NewRecorder()
			setSession(g, w, user, time.Hour)
			return w.Result().Cookies()[0]
		}
		aliceCookie = issue("alice")
		bobCookie = issue("bob")
	}

	if err := g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, g: g}
	e.srv = httptest.NewServer(e.requestHandler())
	t.Cleanup(e.srv.Close)
	return e, aliceCookie, bobCookie
}

func (e *env) doAdminCookie(method, path string, cookie *http.Cookie, body any) (int, map[string]any, string) {
	e.t.Helper()
	code, out, raw := e.doAdminCookieNoWait(method, path, cookie, body)
	e.g.Bus.Wait()
	return code, out, raw
}

// doAdminCookieNoWait 供并发请求区间使用，只执行请求并解析响应，不等待异步 hook。
func (e *env) doAdminCookieNoWait(method, path string, cookie *http.Cookie, body any) (int, map[string]any, string) {
	e.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			e.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, e.srv.URL+path, &buf)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", e.g.Cfg.PublicURL)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw bytes.Buffer
	_, _ = raw.ReadFrom(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw.Bytes(), &out)
	return resp.StatusCode, out, raw.String()
}

func TestW2B_KeyringV2OriginBinding(t *testing.T) {
	logs := captureLogsForTest(t)
	k1, k2 := testSealKey(11), testSealKey(22)
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const secretMarker = "tla_test_secret_marker_999"
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, false)

	var hitsA, hitsB atomic.Int32
	upA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+secretMarker {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeProtocolReply(w, "openai-chat", "from-a")
	}))
	defer upA.Close()

	upB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		writeProtocolReply(w, "openai-chat", "from-b")
	}))
	defer upB.Close()

	createPayload := map[string]any{
		"id":             "east",
		"name":           "East",
		"protocol":       "openai-chat",
		"base_url":       upA.URL + "/v1",
		"public_model":   "team-vault",
		"upstream_model": "up-v1",
		"enabled":        true,
		"api_key":        secretMarker,
	}
	code, saved, raw := e.do("POST", "/admin/api/channels", "ka", createPayload)
	if code != http.StatusCreated || saved["has_secret"] != true || saved["key_version"] != "k2" {
		t.Fatalf("create failed: %d %s", code, raw)
	}
	if strings.Contains(raw, secretMarker) {
		t.Fatalf("create echoed secret marker: %s", raw)
	}

	// Positive: call succeeds against upstream A using the unsealed secret in memory.
	resp := postModelRequest(t, e, "team-vault")
	if resp.Code != http.StatusOK || hitsA.Load() != 1 {
		t.Fatalf("expected 200 on upstream A, got %d hitsA=%d body=%s", resp.Code, hitsA.Load(), resp.Body.String())
	}

	// Attack 1: changing BaseURL origin via admin API without re-entering api_key is rejected (INV-17).
	editPayload := map[string]any{
		"id":             "east",
		"name":           "East",
		"protocol":       "openai-chat",
		"base_url":       upB.URL + "/v1",
		"public_model":   "team-vault",
		"upstream_model": "up-v1",
		"enabled":        true,
		"revision":       1,
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/east", "ka", editPayload); code != http.StatusBadRequest {
		t.Fatalf("expected 400 on origin change without re-entering api_key, got %d %s", code, raw)
	}
	if hitsB.Load() != 0 {
		t.Fatalf("upstream B unexpectedly contacted: %d", hitsB.Load())
	}

	// Same-origin path update without re-entering api_key succeeds.
	sameOriginEdit := map[string]any{
		"id":             "east",
		"name":           "East",
		"protocol":       "openai-chat",
		"base_url":       upA.URL + "/v2",
		"public_model":   "team-vault",
		"upstream_model": "up-v1",
		"enabled":        true,
		"revision":       1,
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/east", "ka", sameOriginEdit); code != http.StatusOK {
		t.Fatalf("same-origin path edit should succeed, got %d %s", code, raw)
	}

	// Attack 2: migrate east's ciphertext in SQLite to channel 'west' (different channel ID).
	sqlStore := e.g.Access.SQLiteStore()
	var sealedEast string
	err := sqlStore.WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT sealed_secret FROM channels WHERE id = 'east'`).Scan(&sealedEast)
	})
	if err != nil || !strings.HasPrefix(sealedEast, "v2:k2:") {
		t.Fatalf("unexpected sealed_secret in SQLite: %q err=%v", sealedEast, err)
	}
	now := time.Now().UTC()
	hint := seal.MaskSecret(secretMarker)
	ver := "k2"
	if err := sqlStore.UpsertChannel(context.Background(), access.ChannelRecord{
		ID:               "west",
		Name:             "West",
		BaseURL:          upB.URL + "/v1",
		SealedSecret:     &sealedEast,
		SecretMaskedHint: &hint,
		SecretKeyVersion: &ver,
		SecretUpdatedAt:  &now,
		Weight:           1,
		Revision:         1,
		CreatedAt:        now,
		UpdatedAt:        now,
		Deployments: []access.DeploymentRecord{{
			ID:            "west",
			ChannelID:     "west",
			Name:          "West",
			Protocol:      "openai-chat",
			PublicModel:   "team-west",
			UpstreamModel: "up-v1",
			Weight:        1,
			Enabled:       true,
			Revision:      1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}},
	}); err != nil {
		t.Fatal(err)
	}

	// Attack 3: tamper east's base_url host/port directly in SQLite to upstream B.
	if err := sqlStore.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE channels SET base_url = ? WHERE id = 'east'`, upB.URL+"/v1")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := e.g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels should fail closed per channel, got err=%v", err)
	}
	for _, ch := range e.g.channels.snapshot() {
		if ch.configured() || ch.configurationProblem() != "credential_origin_mismatch" {
			t.Fatalf("expected credential_origin_mismatch for %s, got problem=%q", ch.ID, ch.configurationProblem())
		}
	}

	for _, modelName := range []string{"team-vault", "team-west"} {
		r := postModelRequest(t, e, modelName)
		if r.Code != http.StatusServiceUnavailable {
			t.Fatalf("expected 503 for mismatched model %s, got %d %s", modelName, r.Code, r.Body.String())
		}
	}
	if hitsB.Load() != 0 {
		t.Fatalf("mismatched target upstream B received %d hits, want 0", hitsB.Load())
	}
	logOut := logs.String()
	if !strings.Contains(logOut, "credential_origin_mismatch") || !strings.Contains(logOut, "east") || !strings.Contains(logOut, "west") {
		t.Fatalf("expected logs to identify east/west and credential_origin_mismatch, got: %s", logOut)
	}
	if strings.Contains(logOut, secretMarker) {
		t.Fatalf("secret marker leaked in logs")
	}
}

func TestW2B_MissingOrWrongMasterKeyFailClosed(t *testing.T) {
	logs := captureLogsForTest(t)
	k1 := testSealKey(31)
	kWrong := testSealKey(99)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const secretMarker = "tla_test_secret_marker_999"
	dir := t.TempDir()
	var upHits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upHits.Add(1)
		writeProtocolReply(w, "openai-chat", "ok")
	}))
	defer up.Close()

	e1, _, _ := newVaultTestEnv(t, dir, false)
	code, _, raw := e1.do("POST", "/admin/api/channels", "ka", map[string]any{
		"id":             "east",
		"name":           "East",
		"protocol":       "openai-chat",
		"base_url":       up.URL + "/v1",
		"public_model":   "team-failclosed",
		"upstream_model": "up-v1",
		"enabled":        true,
		"api_key":        secretMarker,
	})
	if code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", code, raw)
	}
	if err := e1.g.Access.Close(); err != nil {
		t.Fatal(err)
	}

	// Case A: remove all sealing keys and restart gateway against the same SQLite directory.
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	eMissing, _, _ := newVaultTestEnv(t, dir, false)
	chMissing := eMissing.g.channels.snapshot()
	if len(chMissing) != 1 || chMissing[0].configured() || chMissing[0].configurationProblem() != "missing_seal_key" {
		t.Fatalf("expected missing_seal_key on restart, got %+v", chMissing)
	}
	code, listBody, listRaw := eMissing.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("list channels failed: %d %s", code, listRaw)
	}
	st := listBody["channel_status"].(map[string]any)["east"].(map[string]any)
	if st["state"] != "missing_seal_key" {
		t.Fatalf("expected channel_status.east.state=missing_seal_key, got %v", st)
	}
	callResp := postModelRequest(t, eMissing, "team-failclosed")
	if callResp.Code != http.StatusServiceUnavailable || callResp.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("expected 503 with request ID when seal key missing, got %d %s", callResp.Code, callResp.Body.String())
	}
	if err := eMissing.g.Access.Close(); err != nil {
		t.Fatal(err)
	}

	// Case B: wrong master key (both different key_id and wrong bytes claiming k1).
	for _, spec := range []string{"k9:" + kWrong, "k1:" + kWrong} {
		t.Setenv(seal.EnvSealKeys, spec)
		eWrong, _, _ := newVaultTestEnv(t, dir, false)
		chWrong := eWrong.g.channels.snapshot()
		if len(chWrong) != 1 || chWrong[0].configured() || chWrong[0].configurationProblem() != "unopenable_credential" {
			t.Fatalf("spec %q: expected unopenable_credential, got %+v", spec, chWrong)
		}
		resp := postModelRequest(t, eWrong, "team-failclosed")
		if resp.Code != http.StatusServiceUnavailable {
			t.Fatalf("spec %q: expected 503, got %d %s", spec, resp.Code, resp.Body.String())
		}
		if err := eWrong.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
	}

	if upHits.Load() != 0 {
		t.Fatalf("upstream unexpectedly hit %d times while fail-closed", upHits.Load())
	}
	logOut := logs.String()
	if !strings.Contains(logOut, "east") || !strings.Contains(logOut, "missing_seal_key") || !strings.Contains(logOut, "unopenable_credential") {
		t.Fatalf("expected logs to name channel east and failure categories, got: %s", logOut)
	}
	if strings.Contains(logOut, secretMarker) {
		t.Fatalf("secret marker leaked in logs")
	}
}

func TestW2B_PortalSecretNeverEchoed(t *testing.T) {
	logs := captureLogsForTest(t)
	k1 := testSealKey(41)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const secretMarker = "tla_test_secret_marker_999"
	const proxyMarker = "tla_test_proxy_secret_777"

	dir := t.TempDir()
	e, aliceCookie, bobCookie := newVaultTestEnv(t, dir, true)

	// Upstream returns 200 on first call and 401 on second call so error paths are also scanned.
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		if n == 2 {
			http.Error(w, "upstream auth failed", http.StatusUnauthorized)
			return
		}
		writeProtocolReply(w, "openai-chat", "ok")
	}))
	defer up.Close()

	var capturedResponses []string
	recordResp := func(label string, code int, raw string) {
		capturedResponses = append(capturedResponses, fmt.Sprintf("%s (%d): %s", label, code, raw))
	}

	// Create managed proxy with secret password.
	code, _, raw := e.doAdminCookie("POST", "/admin/api/proxies", aliceCookie, map[string]any{
		"name":    "Vault Proxy",
		"scheme":  "http",
		"address": "proxy.example.test:8080",
		"auth":    map[string]any{"username": "vaultuser", "password": proxyMarker},
	})
	recordResp("POST /admin/api/proxies", code, raw)
	if code != http.StatusCreated {
		t.Fatalf("create proxy failed: %d %s", code, raw)
	}

	// Create channel with secret marker (using direct proxy for local httptest upstream).
	code, chObj, raw := e.doAdminCookie("POST", "/admin/api/channels", aliceCookie, map[string]any{
		"id":             "east",
		"name":           "East",
		"protocol":       "openai-chat",
		"base_url":       up.URL + "/v1",
		"public_model":   "team-echo-test",
		"upstream_model": "up-v1",
		"proxy":          "direct",
		"enabled":        true,
		"api_key":        secretMarker,
	})
	recordResp("POST /admin/api/channels", code, raw)
	if code != http.StatusCreated {
		t.Fatalf("create channel failed: %d %s", code, raw)
	}
	if chObj["has_secret"] != true || chObj["masked_hint"] != "tla_***_999" || chObj["key_version"] != "k1" || chObj["secret_updated_at"] == nil {
		t.Fatalf("unexpected redacted metadata on save: %v", chObj)
	}
	for _, forbidden := range []string{"api_key", "sealed_secret", "v2:", "v1:"} {
		if strings.Contains(raw, forbidden) {
			t.Fatalf("response contained forbidden field/envelope %q: %s", forbidden, raw)
		}
	}

	// Exercise successful call and failing upstream 401 call.
	r1 := postModelRequest(t, e, "team-echo-test")
	recordResp("POST /v1/chat/completions ok", r1.Code, r1.Body.String())
	if r1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d %s", r1.Code, r1.Body.String())
	}
	r2 := postModelRequest(t, e, "team-echo-test")
	recordResp("POST /v1/chat/completions 401", r2.Code, r2.Body.String())
	e.g.Bus.Wait()

	// Exercise probe and balance endpoints.
	code, _, raw = e.doAdminCookie("POST", "/admin/api/channels/east/probe", aliceCookie, map[string]any{})
	recordResp("POST /admin/api/channels/east/probe", code, raw)
	code, _, raw = e.doAdminCookie("POST", "/admin/api/channels/east/balance", aliceCookie, map[string]any{})
	recordResp("POST /admin/api/channels/east/balance", code, raw)

	// Fetch all admin & member list/trace/export endpoints.
	for _, ep := range []struct {
		path   string
		cookie *http.Cookie
	}{
		{"/admin/api/channels", aliceCookie},
		{"/admin/api/connections", aliceCookie},
		{"/admin/api/proxies", aliceCookie},
		{"/admin/api/audit", aliceCookie},
		{"/admin/api/audit?kind=config", aliceCookie},
		{"/admin/api/audit.csv", aliceCookie},
		{"/admin/api/usage", aliceCookie},
		{"/admin/api/overview", aliceCookie},
		{"/portal/api/me", bobCookie},
		{"/portal/api/usage", bobCookie},
	} {
		code, _, raw := e.doAdminCookie("GET", ep.path, ep.cookie, nil)
		recordResp("GET "+ep.path, code, raw)
		if code != http.StatusOK {
			t.Fatalf("GET %s failed: %d %s", ep.path, code, raw)
		}
		if ep.path == "/admin/api/channels" || ep.path == "/admin/api/connections" {
			for _, forbidden := range []string{"api_key", "sealed_secret", "v2:", "v1:"} {
				if strings.Contains(raw, forbidden) {
					t.Fatalf("%s leaked %q: %s", ep.path, forbidden, raw)
				}
			}
			if !strings.Contains(raw, `"has_secret": true`) || !strings.Contains(raw, `"masked_hint": "tla_***_999"`) {
				t.Fatalf("%s missing redacted secret summary: %s", ep.path, raw)
			}
		}
	}
	code, _, raw = e.do("GET", "/v1/models", "kb", nil)
	recordResp("GET /v1/models", code, raw)

	// Verify selfhost plane-split holds on vault/secret endpoints (INV-10).
	for _, route := range []struct{ method, path string }{
		{"GET", "/admin/api/channels"},
		{"GET", "/admin/api/connections"},
		{"PUT", "/admin/api/channels/east"},
		{"PUT", "/admin/api/connections/east"},
	} {
		if code, _, _ := e.do(route.method, route.path, "", map[string]any{"revision": 1}); code != http.StatusUnauthorized {
			t.Fatalf("%s %s anonymous = %d, want 401", route.method, route.path, code)
		}
		if code, _, _ := e.do(route.method, route.path, "ka", map[string]any{"revision": 1}); code != http.StatusForbidden {
			t.Fatalf("%s %s admin key in selfhost = %d, want 403", route.method, route.path, code)
		}
		if code, _, _ := e.doAdminCookie(route.method, route.path, bobCookie, map[string]any{"revision": 1}); code != http.StatusForbidden {
			t.Fatalf("%s %s member cookie = %d, want 403", route.method, route.path, code)
		}
	}

	// Verify zero occurrences across all responses, logs, process env, and disk artifacts.
	for _, respText := range capturedResponses {
		for _, marker := range []string{secretMarker, proxyMarker} {
			if strings.Contains(respText, marker) {
				t.Fatalf("marker %q leaked in response: %s", marker, respText)
			}
		}
	}
	logText := logs.String()
	for _, marker := range []string{secretMarker, proxyMarker} {
		if strings.Contains(logText, marker) {
			t.Fatalf("marker %q leaked in logs: %s", marker, logText)
		}
	}
	for _, kv := range os.Environ() {
		for _, marker := range []string{secretMarker, proxyMarker} {
			if strings.Contains(kv, marker) {
				t.Fatalf("marker %q leaked into process env: %s", marker, kv)
			}
		}
	}
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	for _, fname := range []string{"tollarch.db", "tollarch.db-wal"} {
		b, err := os.ReadFile(filepath.Join(dir, fname))
		if err != nil {
			continue
		}
		for _, marker := range []string{secretMarker, proxyMarker} {
			if bytes.Contains(b, []byte(marker)) {
				t.Fatalf("marker %q persisted in plaintext inside %s", marker, fname)
			}
		}
	}
}

func TestW2B_AtomicKeyRotationAndAudit(t *testing.T) {
	k1, k2 := testSealKey(51), testSealKey(62)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const key1 = "tla_test_secret_marker_999"
	const key2 = "tla_test_secret_rotated_888"

	dir := t.TempDir()
	e, aliceCookie, _ := newVaultTestEnv(t, dir, true)

	var seenAuthMu sync.Mutex
	var seenAuths []string
	var activeExpected atomic.Value
	activeExpected.Store(key1)

	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		seenAuthMu.Lock()
		seenAuths = append(seenAuths, got)
		seenAuthMu.Unlock()
		if got != key1 && got != key2 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"chatcmpl-1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok-%s"}}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`, got[len(got)-3:])
	}))
	defer up.Close()

	// Create channel with key1.
	code, _, raw := e.doAdminCookie("POST", "/admin/api/channels", aliceCookie, map[string]any{
		"id":             "east",
		"name":           "East",
		"protocol":       "openai-chat",
		"base_url":       up.URL + "/v1",
		"public_model":   "team-rotate",
		"upstream_model": "up-v1",
		"enabled":        true,
		"api_key":        key1,
	})
	if code != http.StatusCreated {
		t.Fatalf("create failed: %d %s", code, raw)
	}

	preResp := postModelRequest(t, e, "team-rotate")
	if preResp.Code != http.StatusOK || !strings.Contains(preResp.Body.String(), "ok-999") {
		t.Fatalf("pre-rotation call failed: %d %s", preResp.Code, preResp.Body.String())
	}

	sqlStore := e.g.Access.SQLiteStore()
	var oldEnvelope string
	if err := sqlStore.WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT sealed_secret FROM channels WHERE id = 'east'`).Scan(&oldEnvelope)
	}); err != nil {
		t.Fatal(err)
	}

	// Atomically rotate upstream API key to key2.
	code, rotated, raw := e.doAdminCookie("PUT", "/admin/api/channels/east", aliceCookie, map[string]any{
		"id":         "east",
		"revision":   1,
		"rotate_key": true,
		"api_key":    key2,
	})
	if code != http.StatusOK || rotated["revision"] != 2.0 || rotated["masked_hint"] != "tla_***_888" {
		t.Fatalf("rotate failed: %d %s", code, raw)
	}
	if strings.Contains(raw, key1) || strings.Contains(raw, key2) {
		t.Fatalf("rotate response leaked plaintext keys: %s", raw)
	}

	postResp := postModelRequest(t, e, "team-rotate")
	if postResp.Code != http.StatusOK || !strings.Contains(postResp.Body.String(), "ok-888") {
		t.Fatalf("post-rotation call failed: %d %s", postResp.Code, postResp.Body.String())
	}

	// Verify old ciphertext is superseded and decrypting it with wrong key fails.
	var newEnvelope string
	if err := sqlStore.WithTx(context.Background(), func(tx *sql.Tx) error {
		return tx.QueryRow(`SELECT sealed_secret FROM channels WHERE id = 'east'`).Scan(&newEnvelope)
	}); err != nil {
		t.Fatal(err)
	}
	if newEnvelope == "" || newEnvelope == oldEnvelope {
		t.Fatal("expected sealed_secret to rotate in SQLite")
	}
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	krOnlyK2, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := krOnlyK2.OpenOriginSecret(seal.KindChannel, "east", up.URL+"/v1", oldEnvelope); !errors.Is(err, seal.ErrOpen) {
		t.Fatalf("old k1 envelope must fail when k1 is retired, got %v", err)
	}

	// Switch to dual keyring k2,k1, re-seal to k2, then drop k1 and restart gateway.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	if rDuring := postModelRequest(t, e, "team-rotate"); rDuring.Code != http.StatusOK {
		t.Fatalf("call during dual keyring failed: %d %s", rDuring.Code, rDuring.Body.String())
	}
	code, resealed, raw := e.doAdminCookie("PUT", "/admin/api/channels/east", aliceCookie, map[string]any{
		"id":       "east",
		"revision": 2,
		"reseal":   true,
	})
	if code != http.StatusOK || resealed["key_version"] != "k2" || resealed["revision"] != 3.0 {
		t.Fatalf("reseal failed: %d %s", code, raw)
	}

	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	eRestarted, alice2, _ := newVaultTestEnv(t, dir, true)
	afterRestart := postModelRequest(t, eRestarted, "team-rotate")
	if afterRestart.Code != http.StatusOK || !strings.Contains(afterRestart.Body.String(), "ok-888") {
		t.Fatalf("post-reseal restart call failed: %d %s", afterRestart.Code, afterRestart.Body.String())
	}

	// Verify SQLite audit_events recorded create, secret.rotate, and secret.reseal cleanly without leaks.
	code, auditResp, auditRaw := eRestarted.doAdminCookie("GET", "/admin/api/audit?kind=config&target_id=east", alice2, nil)
	if code != http.StatusOK {
		t.Fatalf("audit query failed: %d %s", code, auditRaw)
	}
	events := auditResp["config_events"].([]any)
	if len(events) != 3 {
		t.Fatalf("expected 3 config audit events for east, got %d: %s", len(events), auditRaw)
	}
	actions := []string{
		events[0].(map[string]any)["action"].(string),
		events[1].(map[string]any)["action"].(string),
		events[2].(map[string]any)["action"].(string),
	}
	if actions[0] != "channel.secret.reseal" || actions[1] != "channel.secret.rotate" || actions[2] != "channel.create" {
		t.Fatalf("unexpected audit action sequence: %v", actions)
	}
	for _, marker := range []string{key1, key2} {
		if strings.Contains(auditRaw, marker) {
			t.Fatalf("audit endpoint leaked secret marker %q: %s", marker, auditRaw)
		}
	}
	if ev0 := events[0].(map[string]any); ev0["actor"] != "alice" || ev0["auth_method"] != "oidc_session" || ev0["request_id"] == "" {
		t.Fatalf("unexpected actor metadata on audit event: %v", ev0)
	}
	seenAuthMu.Lock()
	gotAuths := append([]string(nil), seenAuths...)
	seenAuthMu.Unlock()
	if len(gotAuths) != 4 || gotAuths[0] != key1 || gotAuths[1] != key2 || gotAuths[2] != key2 || gotAuths[3] != key2 {
		t.Fatalf("unexpected upstream authorization sequence across rotation/reseal: %v", gotAuths)
	}

	// Verify retired v1 envelope stored in SQLite fails closed on load.
	if err := eRestarted.g.Access.SQLiteStore().WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`UPDATE channels SET sealed_secret = ?, secret_key_version = ? WHERE id = 'east'`, "v1:dGVzdA==", "v1")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	if err := eRestarted.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	if v1Call := postModelRequest(t, eRestarted, "team-rotate"); v1Call.Code == http.StatusOK {
		t.Fatalf("expected retired v1 envelope to fail closed, got 200")
	}
}

func TestW2B_SQLiteCutoverAndAtomicAuditFailure(t *testing.T) {
	dir := t.TempDir()
	k1 := testSealKey(71)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)

	e, aliceCookie, _ := newVaultTestEnv(t, dir, true)
	// 1. Seed initial connection directly in SQLite before key rotation & audit checks.
	if _, err := e.g.saveConnection(Connection{
		ID: "legacy-conn", Name: "Legacy", BaseURL: "https://legacy.example/v1",
		Deployments: []Deployment{{
			ID: "legacy-dep", Name: "Legacy Dep", Protocol: "openai-chat",
			PublicModel: "legacy-model", UpstreamModel: "up-legacy", Enabled: false,
		}},
	}, true); err != nil {
		t.Fatal(err)
	}
	conns := e.g.listConnections()
	if len(conns) != 1 || conns[0].ID != "legacy-conn" || len(conns[0].Deployments) != 1 {
		t.Fatalf("cutover import failed: %+v", conns)
	}

	// 2. Test resealAllCredentials across channels + proxies and proxy delete audit.
	createdProxy, err := e.g.saveProxy("proxy-vault", proxyInput{
		proxySpec: proxySpec{Name: "P", Scheme: "http", Address: "proxy.example:8080"},
		Auth:      &proxyAuth{Username: "u", Password: "tla_test_proxy_secret_777"},
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	k2 := testSealKey(72)
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	if code, _, raw := e.doAdminCookie("PUT", "/admin/api/connections/legacy-conn", aliceCookie, map[string]any{
		"id": "legacy-conn", "name": "Legacy", "base_url": "https://legacy.example/v1",
		"revision": conns[0].Revision, "api_key": "tla_test_secret_marker_999",
		"deployments": conns[0].Deployments,
	}); code != http.StatusOK {
		t.Fatalf("connection secret set failed: %d %s", code, raw)
	}
	t.Setenv(seal.EnvSealKeys, "k3:"+testSealKey(73)+",k2:"+k2+",k1:"+k1)
	n, _, err := e.g.resealAllCredentials(context.Background(), auditActorContext{requestID: "req-reseal-all", actor: "alice", authMethod: "oidc_session"})
	if err != nil || n != 2 {
		t.Fatalf("resealAllCredentials got n=%d err=%v", n, err)
	}
	if code, _, raw := e.doAdminCookie("DELETE", "/admin/api/proxies/proxy-vault", aliceCookie, map[string]any{
		"revision": createdProxy.Revision + 1,
	}); code != http.StatusOK {
		t.Fatalf("proxy delete failed: %d %s", code, raw)
	}
	code, proxyAud, proxyAudRaw := e.doAdminCookie("GET", "/admin/api/audit?kind=config&target_kind=proxy", aliceCookie, nil)
	if code != http.StatusOK || proxyAud["matched"].(float64) < 2 {
		t.Fatalf("expected proxy audit events, got %d %s", code, proxyAudRaw)
	}
	if strings.Contains(proxyAudRaw, "tla_test_proxy_secret_777") {
		t.Fatalf("proxy secret leaked in audit output: %s", proxyAudRaw)
	}

	// 3. Test fail-closed transactional audit: if SQLite store is closed, saveConnection refuses and keeps in-memory state unchanged.
	before := e.g.listConnections()
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.saveConnection(Connection{
		ID: "after-close", Name: "Blocked", BaseURL: "https://blocked.example/v1", Deployments: []Deployment{},
	}, true); err == nil {
		t.Fatal("expected error when SQLite store is closed")
	}
	if len(e.g.listConnections()) != len(before) {
		t.Fatal("failed SQLite commit mutated in-memory connections")
	}
}

func TestW2B_ConnectionDetachClearAndConcurrentRotation(t *testing.T) {
	k1 := testSealKey(81)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	const key1 = "tla_test_secret_marker_999"
	const key2 = "tla_test_secret_rotated_888"

	up1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if got != key1 && got != key2 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeProtocolReply(w, "openai-chat", "ok")
	}))
	defer up1.Close()

	up2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+key2 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		writeProtocolReply(w, "openai-chat", "ok-detached")
	}))
	defer up2.Close()

	e, aliceCookie, _ := newVaultTestEnv(t, t.TempDir(), true)

	// Reject whitespace-only or control-char api_key.
	for _, badKey := range []string{"   ", "bad\nkey"} {
		if code, _, _ := e.doAdminCookie("POST", "/admin/api/connections", aliceCookie, map[string]any{
			"id": "bad", "name": "Bad", "base_url": up1.URL + "/v1", "api_key": badKey,
			"deployments": []Deployment{},
		}); code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad api_key %q, got %d", badKey, code)
		}
	}

	// Create shared connection with 2 deployments + api_key, then enable both.
	code, savedConn, raw := e.doAdminCookie("POST", "/admin/api/connections", aliceCookie, map[string]any{
		"id": "shared", "name": "Shared", "base_url": up1.URL + "/v1", "api_key": key1,
		"deployments": []map[string]any{
			{"id": "dep-a", "name": "A", "protocol": "openai-chat", "public_model": "shared-a", "upstream_model": "up-a"},
			{"id": "dep-b", "name": "B", "protocol": "openai-chat", "public_model": "shared-b", "upstream_model": "up-b"},
		},
	})
	if code != http.StatusCreated || savedConn["has_secret"] != true {
		t.Fatalf("create shared connection failed: %d %s", code, raw)
	}
	deps := savedConn["deployments"].([]any)
	for _, item := range deps {
		item.(map[string]any)["enabled"] = true
	}
	code, savedConn, raw = e.doAdminCookie("PUT", "/admin/api/connections/shared", aliceCookie, savedConn)
	if code != http.StatusOK || savedConn["has_secret"] != true {
		t.Fatalf("enable shared connection failed: %d %s", code, raw)
	}

	// Detaching dep-a to up2 without re-entering api_key must fail closed (INV-17).
	if code, _, raw := e.doAdminCookie("PUT", "/admin/api/channels/dep-a", aliceCookie, map[string]any{
		"id": "dep-a", "name": "A", "protocol": "openai-chat", "base_url": up2.URL + "/v1",
		"public_model": "shared-a", "upstream_model": "up-a", "enabled": true, "revision": 2,
	}); code != http.StatusBadRequest {
		t.Fatalf("expected 400 detaching without api_key, got %d %s", code, raw)
	}

	// Detaching dep-a to up2 WITH key2 isolates dep-a while shared retains key1.
	if code, detached, raw := e.doAdminCookie("PUT", "/admin/api/channels/dep-a", aliceCookie, map[string]any{
		"id": "dep-a", "name": "A", "protocol": "openai-chat", "base_url": up2.URL + "/v1",
		"public_model": "shared-a", "upstream_model": "up-a", "enabled": true, "revision": 2, "api_key": key2,
	}); code != http.StatusOK || detached["masked_hint"] != "tla_***_888" {
		t.Fatalf("detach with new key failed: %d %s", code, raw)
	}
	if r := postModelRequest(t, e, "shared-a"); r.Code != http.StatusOK {
		t.Fatalf("detached shared-a call failed: %d %s", r.Code, r.Body.String())
	}
	if r := postModelRequest(t, e, "shared-b"); r.Code != http.StatusOK {
		t.Fatalf("remaining shared-b call failed: %d %s", r.Code, r.Body.String())
	}

	// Concurrent reads + model calls while rotating shared connection key1 -> key2.
	var wg sync.WaitGroup
	var errCount atomic.Int32
	stop := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if c, _, _ := e.doAdminCookieNoWait("GET", "/admin/api/connections", aliceCookie, nil); c != http.StatusOK {
						errCount.Add(1)
					}
					r := postModelRequest(t, e, "shared-b")
					if r.Code != http.StatusOK && r.Code != http.StatusServiceUnavailable {
						errCount.Add(1)
					}
				}
			}
		}()
	}
	code, _, raw = e.doAdminCookieNoWait("PUT", "/admin/api/connections/shared", aliceCookie, map[string]any{
		"id": "shared", "revision": 3, "rotate_key": true, "api_key": key2,
	})
	close(stop)
	wg.Wait()
	// 所有并发生产者退出后再统一排空异步 hook，避免 Wait 与后续 Add 并发。
	e.g.Bus.Wait()
	if code != http.StatusOK || errCount.Load() != 0 {
		t.Fatalf("concurrent connection rotation failed: code=%d errCount=%d raw=%s", code, errCount.Load(), raw)
	}
	if r := postModelRequest(t, e, "shared-b"); r.Code != http.StatusOK {
		t.Fatalf("post-rotation shared-b call failed: %d %s", r.Code, r.Body.String())
	}

	// Clearing api_key removes secret metadata and records connection.secret.clear.
	if code, cleared, raw := e.doAdminCookie("PUT", "/admin/api/connections/shared", aliceCookie, map[string]any{
		"id": "shared", "name": "Shared", "base_url": up1.URL + "/v1", "revision": 4, "api_key": "",
		"deployments": []map[string]any{
			{"id": "dep-b", "name": "B", "protocol": "openai-chat", "public_model": "shared-b", "upstream_model": "up-b", "enabled": true, "revision": 3},
		},
	}); code != http.StatusOK || cleared["has_secret"] != false {
		t.Fatalf("clear api_key failed: %d %s", code, raw)
	}
}
