package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
)

const connectTestURL = "https://portal.example.test"

func issueConnectForTest(h http.Handler, cookie *http.Cookie, origin, media, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/portal/api/connect-codes", strings.NewReader("{}"))
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	r.Header.Set("Content-Type", media)
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func exchangeConnectForTest(h http.Handler, code, peer string, cookie *http.Cookie) *httptest.ResponseRecorder {
	body, _ := json.Marshal(connectExchangeInput{Code: code, Hostname: "test-laptop", Client: "api"})
	r := httptest.NewRequest("POST", "/connect/exchange", bytes.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = peer
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestConnectIssueSessionAndLimit(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	const jsonType = "application/json"
	for _, tc := range []struct {
		cookie             *http.Cookie
		origin, media, key string
		status             int
	}{
		{nil, connectTestURL, jsonType, "", 401},
		{nil, connectTestURL, jsonType, "bob-data-key-marker", 403},
		{bob, connectTestURL, jsonType, "bob-data-key-marker", 403},
		{bob, "", jsonType, "", 403},
		{bob, "https://other.example", jsonType, "", 403},
		{bob, connectTestURL, "text/plain", "", 415},
		{bob, connectTestURL, jsonType, "", 201},
		{bob, connectTestURL, jsonType, "", 201},
		{bob, connectTestURL, jsonType, "", 201},
		{bob, connectTestURL, jsonType, "", 429},
		{alice, connectTestURL, jsonType, "", 201},
	} {
		w := issueConnectForTest(h, tc.cookie, tc.origin, tc.media, tc.key)
		if w.Code != tc.status || w.Header().Get("X-Tollarch-Request-Id") == "" || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("issue status=%d, want %d with request ID and no-store", w.Code, tc.status)
		}
	}
}

func TestConnectExchangeIssuesKeyOnceAndRecordsOwner(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() {
		_ = g.Access.Close()
		connectAttempts.Lock()
		defer connectAttempts.Unlock()
		delete(connectAttempts.peers, "192.0.2.31")
	})
	var logs bytes.Buffer
	oldLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLog) })
	eng := g.Cfg.Groups["eng"]
	eng.Allow = []string{"model:mock/echo", "model:mock/offline"}
	g.Cfg.Groups["eng"] = eng
	g.plugins = append(g.plugins,
		&manifest.Manifest{ID: "blocked", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "blocked"}, Models: []string{"private"}, Upstream: manifest.Upstream{Protocol: "openai-responses"}},
		&manifest.Manifest{ID: "offline", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"offline"}, ProxyProfile: "missing-proxy"})
	issue := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
	var issued struct{ Code string }
	if issue.Code != 201 || json.Unmarshal(issue.Body.Bytes(), &issued) != nil || issued.Code == "" {
		t.Fatal("code not issued")
	}
	db := g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`CREATE TRIGGER fail_connect_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'audit failure marker'); END`); err != nil {
		t.Fatal(err)
	}
	failed := exchangeConnectForTest(h, issued.Code, "192.0.2.31:42", nil)
	if failed.Code != 500 || failed.Header().Get("X-Tollarch-Request-Id") == "" || strings.Contains(failed.Body.String(), `"key"`) || strings.Contains(failed.Body.String(), "audit failure marker") {
		t.Fatal("audit failure should return a sanitized storage error without a key")
	}
	if _, err := db.Exec(`DROP TRIGGER fail_connect_audit`); err != nil {
		t.Fatal(err)
	}
	// 附带的会话不能更改接入码绑定的成员。
	reply := exchangeConnectForTest(h, issued.Code, "192.0.2.31:42", alice)
	var out connectExchangeResponse
	if reply.Code != 201 || json.Unmarshal(reply.Body.Bytes(), &out) != nil || out.Key == "" || reply.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("exchange status %d", reply.Code)
	}
	if len(out.Models) != 1 || out.Models[0].ID != "mock/echo" || out.Codex.Omitted["client"] != "" || !strings.Contains(out.Examples.Curl, "mock/echo") {
		t.Fatalf("unexpected models or snippets: %+v", out.Models)
	}
	if strings.Count(reply.Body.String(), out.Key) != 1 || strings.Contains(reply.Body.String(), issued.Code) {
		t.Fatal("exchange echoed secrets outside their allowed fields")
	}
	if replay := exchangeConnectForTest(h, issued.Code, "192.0.2.31:42", nil); replay.Code != 401 {
		t.Fatalf("replay status=%d", replay.Code)
	}
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader("{\"model\":\"mock/echo\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}"))
	r.Header.Set("Authorization", "Bearer "+out.Key)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	g.Bus.Wait()
	latest := mustLedgerRecent(t, g.Ledger, "", 1)
	if w.Code != 200 || len(latest) != 1 || latest[0].User != "bob" || latest[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") {
		t.Fatalf("model call or ledger attribution failed: status %d, rows %d", w.Code, len(latest))
	}
	if keys := g.Access.ListKeys("bob"); len(keys) != 1 || keys[0].Name != "test-laptop-api" || len(g.Access.ListKeys("alice")) != 0 {
		t.Fatal("personal key has the wrong owner or name")
	}
	var stored string
	if err := g.Access.SQLiteStore().DB().QueryRow("SELECT code_hash FROM connect_codes").Scan(&stored); err != nil || stored != fmt.Sprintf("%x", sha256.Sum256([]byte(issued.Code))) {
		t.Fatal("connect code hash was not stored")
	}
	for requestID, action := range map[string]string{issue.Header().Get("X-Tollarch-Request-Id"): "connect_code.issue", reply.Header().Get("X-Tollarch-Request-Id"): "connect_code.exchange"} {
		events, err := g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{RequestID: requestID})
		if err != nil || len(events) != 1 || events[0].Actor != "bob" || events[0].Action != action {
			t.Fatal("missing or incorrect connect audit")
		}
		b, _ := json.Marshal(events)
		assertConnectSecretsAbsent(t, b, issued.Code, out.Key)
	}
	dir := filepath.Dir(g.Cfg.Database)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		b, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		assertConnectSecretsAbsent(t, b, issued.Code, out.Key)
	}
	assertConnectSecretsAbsent(t, logs.Bytes(), issued.Code, out.Key)
}

func assertConnectSecretsAbsent(t *testing.T, data []byte, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if bytes.Contains(data, []byte(secret)) {
			t.Fatal("plaintext connect credential leaked")
		}
	}
}

func TestConnectAttemptLimit(t *testing.T) {
	g, h, _, _ := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() {
		_ = g.Access.Close()
		connectAttempts.Lock()
		defer connectAttempts.Unlock()
		delete(connectAttempts.peers, "192.0.2.32")
		delete(connectAttempts.peers, "192.0.2.33")
	})
	for i := 0; i < connectAttemptsPerMinute; i++ {
		if w := exchangeConnectForTest(h, strings.Repeat("A", 43), "192.0.2.32:42", nil); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	w := exchangeConnectForTest(h, strings.Repeat("A", 43), "192.0.2.32:43", nil)
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("rate limit status %d", w.Code)
	}
	if w := exchangeConnectForTest(h, strings.Repeat("A", 43), "192.0.2.33:42", nil); w.Code != 401 {
		t.Fatalf("another IP: %d", w.Code)
	}
}

func TestConnectScriptDryRun(t *testing.T) {
	g, h, _, _ := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/connect.sh", nil))
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "text/x-shellscript") || strings.Contains(w.Body.String(), "@@TOLLARCH") {
		t.Fatal("invalid served script")
	}
	home := t.TempDir()
	for _, args := range [][]string{{"-n"}, {"-s", "--", "--dry-run", "--client", "codex"}} {
		cmd := exec.Command("sh", args...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		cmd.Stdin = strings.NewReader(w.Body.String())
		b, err := cmd.CombinedOutput()
		if err != nil || (len(args) > 1 && (!strings.Contains(string(b), connectTestURL+"/v1") || !strings.Contains(string(b), home+"/.codex/config.toml"))) {
			t.Fatalf("script failed: %v: %s", err, b)
		}
	}
	if entries, err := os.ReadDir(home); err != nil || len(entries) != 0 {
		t.Fatal("dry-run modified HOME")
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-s", "--", "--dry-run")
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(python, filepath.Join(bin, "python3")); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "HOME="+home, "PATH="+bin)
	cmd.Stdin = strings.NewReader(w.Body.String())
	if b, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(b), home+"/.claude/settings.json") {
		t.Fatalf("script did not detect Claude Code: %v", err)
	}
	if _, err := exec.LookPath("shellcheck"); err == nil {
		cmd := exec.Command("shellcheck", "-s", "sh", "-")
		cmd.Stdin = strings.NewReader(w.Body.String())
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("shellcheck: %v: %s", err, b)
		}
	} else {
		t.Log("shellcheck not installed")
	}
	g.Cfg.PublicURL = ""
	r := httptest.NewRequest("GET", "/connect.sh", nil)
	r.Host = "bad';invalid.example"
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 || strings.Contains(w.Body.String(), "invalid.example") {
		t.Fatal("unsafe host could reach script")
	}
}

func TestConnectConcurrentIssueAndLogout(t *testing.T) {
	g, h, alice, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	results := make(chan *httptest.ResponseRecorder, 12)
	var wg sync.WaitGroup
	for range cap(results) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- issueConnectForTest(h, bob, connectTestURL, "application/json", "")
		}()
	}
	wg.Wait()
	close(results)
	var codes []string
	for w := range results {
		if w.Code == 429 {
			continue
		}
		var data struct{ Code string }
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &data) != nil || data.Code == "" {
			t.Fatalf("issue status=%d", w.Code)
		}
		codes = append(codes, data.Code)
	}
	if len(codes) != 3 {
		t.Fatalf("issued %d codes, want 3", len(codes))
	}
	other := issueConnectForTest(h, alice, connectTestURL, "application/json", "")
	var otherCode struct{ Code string }
	if other.Code != 201 || json.Unmarshal(other.Body.Bytes(), &otherCode) != nil {
		t.Fatal("other member issue failed")
	}
	req := httptest.NewRequest("POST", "/auth/logout", strings.NewReader("{}"))
	req.AddCookie(bob)
	req.Header.Set("Origin", connectTestURL)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 204 {
		t.Fatalf("logout status=%d", w.Code)
	}
	for _, code := range codes {
		if _, err := g.Access.ConnectCodePrincipal(context.Background(), code); !errors.Is(err, access.ErrConnectCodeInvalid) {
			t.Fatal("logout left an unused code active")
		}
	}
	if _, err := g.Access.ConnectCodePrincipal(context.Background(), otherCode.Code); err != nil {
		t.Fatal("logout revoked another member's code")
	}
	n, _, err := g.Access.Offboard(t.Context(), "alice", access.AuditEvent{})
	if n != 0 || err != nil {
		t.Fatalf("offboard: %d %v", n, err)
	}
	if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM connect_codes WHERE user_id='alice'`).Scan(&n); err != nil || n != 0 {
		t.Fatal("offboard left an unused code stored")
	}
}

func TestConnectIssueAuditFailure(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() { _ = g.Access.Close() })
	db := g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`CREATE TRIGGER fail_issue_audit BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'audit marker'); END`); err != nil {
		t.Fatal(err)
	}
	w := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
	if w.Code != 500 || strings.Contains(w.Body.String(), `"code"`) || strings.Contains(w.Body.String(), "audit marker") {
		t.Fatalf("unexpected issue failure response: %d", w.Code)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM connect_codes`).Scan(&n); err != nil || n != 0 {
		t.Fatal("issuance without audit did not roll back")
	}
}

// Without a named model, a connect code gives the same models as 'tollarch setup'.
func TestConnectExchangeRecommendsAModel(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() {
		_ = g.Access.Close()
		connectAttempts.Lock()
		defer connectAttempts.Unlock()
		delete(connectAttempts.peers, "192.0.2.42")
	})
	eng := g.Cfg.Groups["eng"]
	eng.Allow = []string{"model:mock/haiku-alt", "model:mock/opus-alt", "model:mock/sonnet-main", "model:mock/a-mini", "model:mock/gpt-main"}
	g.Cfg.Groups["eng"] = eng
	g.plugins = append(g.plugins,
		&manifest.Manifest{ID: "anth", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"haiku-alt", "opus-alt", "sonnet-main"}, Upstream: manifest.Upstream{Protocol: "anthropic"}},
		&manifest.Manifest{ID: "resp", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"a-mini", "gpt-main"}, Upstream: manifest.Upstream{Protocol: "openai-responses"}},
	)
	for _, tc := range []struct{ client, model, main, opus, sonnet, haiku, codex string }{
		{"claude", "", "sonnet-main", "opus-alt", "sonnet-main", "haiku-alt", ""},
		{"claude", "mock/opus-alt", "opus-alt", "opus-alt", "sonnet-main", "haiku-alt", ""},
		{"codex", "", "", "", "", "", "gpt-main"},
		{"codex", "mock/a-mini", "", "", "", "", "a-mini"},
	} {
		issue := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
		var issued struct{ Code string }
		if issue.Code != 201 || json.Unmarshal(issue.Body.Bytes(), &issued) != nil {
			t.Fatalf("issue status=%d", issue.Code)
		}
		payload, _ := json.Marshal(connectExchangeInput{Code: issued.Code, Hostname: "test-laptop", Client: tc.client, Model: tc.model})
		r := httptest.NewRequest("POST", "/connect/exchange", bytes.NewReader(payload))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = "192.0.2.42:1001"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		var out connectExchangeResponse
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("exchange status=%d body=%s", w.Code, w.Body.String())
		}
		if tc.codex != "" {
			if !strings.HasPrefix(out.Codex.Snippet, `model = "mock/`+tc.codex+`"`) {
				t.Errorf("%+v:\n%s", tc, out.Codex.Snippet)
			}
			continue
		}
		for name, want := range map[string]string{
			"ANTHROPIC_MODEL": tc.main, "ANTHROPIC_DEFAULT_OPUS_MODEL": tc.opus, "ANTHROPIC_DEFAULT_SONNET_MODEL": tc.sonnet,
			"ANTHROPIC_DEFAULT_HAIKU_MODEL": tc.haiku, "CLAUDE_CODE_SUBAGENT_MODEL": tc.haiku,
		} {
			if !strings.Contains(out.Claude.Snippet, `"`+name+`": "mock/`+want+`"`) {
				t.Errorf("%+v: %s is not %s:\n%s", tc, name, want, out.Claude.Snippet)
			}
		}
	}
}

func TestConnectExchangeClaudeSlots(t *testing.T) {
	g, h, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	t.Cleanup(func() {
		_ = g.Access.Close()
		connectAttempts.Lock()
		defer connectAttempts.Unlock()
		delete(connectAttempts.peers, "192.0.2.41")
	})
	eng := g.Cfg.Groups["eng"]
	eng.Allow = []string{"model:mock/sonnet-main", "model:mock/opus-alt", "model:mock/haiku-alt"}
	g.Cfg.Groups["eng"] = eng
	g.plugins = append(g.plugins,
		&manifest.Manifest{ID: "anth", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "mock"}, Models: []string{"sonnet-main", "opus-alt", "haiku-alt"}, Upstream: manifest.Upstream{Protocol: "anthropic"}},
	)

	// 1. 合法四档位覆盖应透传至响应 Claude.Snippet
	issue := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
	var issued struct{ Code string }
	if issue.Code != 201 || json.Unmarshal(issue.Body.Bytes(), &issued) != nil {
		t.Fatalf("issue status=%d", issue.Code)
	}
	payload, _ := json.Marshal(connectExchangeInput{
		Code:          issued.Code,
		Hostname:      "claude-box",
		Client:        "claude",
		Model:         "mock/sonnet-main",
		OpusModel:     "mock/opus-alt",
		SonnetModel:   "mock/sonnet-main",
		HaikuModel:    "mock/haiku-alt",
		SubagentModel: "mock/sonnet-main",
	})
	r := httptest.NewRequest("POST", "/connect/exchange", bytes.NewReader(payload))
	r.Header.Set("Content-Type", "application/json")
	r.RemoteAddr = "192.0.2.41:1001"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out connectExchangeResponse
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
		t.Fatalf("exchange status=%d body=%s", w.Code, w.Body.String())
	}
	for _, want := range []string{
		`"ANTHROPIC_DEFAULT_OPUS_MODEL": "mock/opus-alt"`,
		`"CLAUDE_CODE_SUBAGENT_MODEL": "mock/sonnet-main"`,
	} {
		if !strings.Contains(out.Claude.Snippet, want) {
			t.Fatalf("missing %s in Claude snippet:\n%s", want, out.Claude.Snippet)
		}
	}

	// 2. 未获授权的自定义档位模型必须拒绝（403）
	issue2 := issueConnectForTest(h, bob, connectTestURL, "application/json", "")
	var issued2 struct{ Code string }
	if issue2.Code != 201 || json.Unmarshal(issue2.Body.Bytes(), &issued2) != nil {
		t.Fatalf("issue2 status=%d", issue2.Code)
	}
	badPayload, _ := json.Marshal(connectExchangeInput{
		Code:      issued2.Code,
		Hostname:  "claude-box",
		Client:    "claude",
		OpusModel: "mock/ungranted",
	})
	r2 := httptest.NewRequest("POST", "/connect/exchange", bytes.NewReader(badPayload))
	r2.Header.Set("Content-Type", "application/json")
	r2.RemoteAddr = "192.0.2.41:1002"
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != 403 {
		t.Fatalf("expected 403 for ungranted slot model, got %d: %s", w2.Code, w2.Body.String())
	}
}
