package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

func testCLIKey(seed byte) string {
	return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{seed}, 32))
}

func TestResealCommandEndToEnd(t *testing.T) {
	const (
		publicURL  = "https://tollarch.example"
		connSecret = "tla_test_cli_reseal_secret_1"
	)
	k1 := testCLIKey(51)
	k2 := testCLIKey(52)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")
	cfg := &config.Config{
		Profile:   "selfhost",
		PublicURL: publicURL,
		Database:  dbPath,
		Users:     map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}},
		Groups:    map[string]config.Group{"admins": {Admin: true}},
	}
	accessSvc := access.New(cfg)
	if err := accessSvc.UseStore(cfg.Database, access.UpgradeOptions{ProgramVersion: "test"}); err != nil {
		t.Fatal(err)
	}
	kr1, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	sessSecret := strings.Repeat("s", 32)
	g := gateway.NewWithRuntime(cfg, accessSvc, nil, meter.New(), nil, kr1, sessSecret)
	t.Cleanup(func() {
		g.Bus.Wait()
		_ = accessSvc.Close()
	})
	mgr, err := auth.New(context.Background(), auth.Config{
		Issuer:        "mock",
		UserClaim:     "preferred_username",
		PublicURL:     publicURL,
		SessionSecret: sessSecret,
	})
	if err != nil {
		t.Fatal(err)
	}
	g.Auth = mgr
	h := g.Handler()

	// Seed a real sealed provider connection via the admin HTTP API under k1.
	cw := httptest.NewRecorder()
	mgr.IssueSession(cw, auth.Session{User: "alice", ExpiresAt: time.Now().Add(time.Hour)})
	cookies := cw.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("missing admin session cookie")
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/api/connections", strings.NewReader(`{"id":"cli-conn","name":"CLI Conn","base_url":"https://cli-conn.example/v1","api_key":"`+connSecret+`","deployments":[]}`))
	req.Header.Set("Origin", publicURL)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookies[0])
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create connection got %d: %s", rec.Code, rec.Body.String())
	}

	sockPath := filepath.Join(dir, "operator.sock")
	stop, err := g.StartOperatorSocket(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)

	// 1. Rotate k1 -> k2 and reseal via runReseal.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	var stdout, stderr bytes.Buffer
	if err := runReseal([]string{"-socket", sockPath}, &stdout, &stderr); err != nil {
		t.Fatalf("runReseal human output: %v (stderr=%s)", err, stderr.String())
	}
	if !strings.Contains(stdout.String(), "resealed 1 credential(s) to key version k2") || strings.Contains(stdout.String(), connSecret) {
		t.Fatalf("unexpected human output: %q", stdout.String())
	}

	// 2. Second run via -json is idempotent (resealed=0).
	stdout.Reset()
	stderr.Reset()
	if err := runReseal([]string{"-socket", sockPath, "-json"}, &stdout, &stderr); err != nil {
		t.Fatalf("runReseal -json: %v", err)
	}
	var parsed gateway.OperatorResealResponse
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil || parsed.KeyVersion != "k2" || parsed.Resealed != 0 || parsed.RequestID == "" {
		t.Fatalf("unexpected JSON output: %q err=%v", stdout.String(), err)
	}

	// 3. Verify dispatchOperatorCommand routes "reseal".
	if err := dispatchOperatorCommand([]string{"reseal", "-socket", sockPath, "-json"}); err != nil {
		t.Fatalf("dispatchOperatorCommand reseal: %v", err)
	}

	// 4. Drop k1 from keyring: persisted SQLite credential must still open under k2 alone.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	krOnlyK2, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	var envelope string
	if err := accessSvc.SQLiteStore().DB().QueryRow(`SELECT sealed_secret FROM channels WHERE id = 'cli-conn'`).Scan(&envelope); err != nil {
		t.Fatalf("query persisted sealed_secret: %v", err)
	}
	plain, err := krOnlyK2.OpenOriginSecret(seal.KindChannel, "cli-conn", "https://cli-conn.example/v1", envelope)
	if err != nil || string(plain) != connSecret {
		t.Fatalf("persisted connection failed to open with k2 alone: err=%v match=%v", err, string(plain) == connSecret)
	}
}

func TestResealCommandOutputAndErrors(t *testing.T) {
	path := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/vault/reseal" {
			http.Error(w, "unexpected", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"resealed":2,"key_version":"k2","request_id":"req_abc"}`))
	})
	var stdout, stderr bytes.Buffer
	if err := runReseal([]string{"-socket", path}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); got != "resealed 2 credential(s) to key version k2 (request req_abc)\n" {
		t.Fatalf("unexpected reseal stdout: %q", got)
	}

	zeroPath := fakeOperatorSocket(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/vault/reseal" {
			http.Error(w, "unexpected", http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"resealed":0,"key_version":"k2","request_id":"req_zero"}`))
	})
	stdout.Reset()
	stderr.Reset()
	if err := runReseal([]string{"-socket", zeroPath}, &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	if got := stdout.String(); got != "all credentials already sealed with key version k2 (request req_zero)\n" {
		t.Fatalf("unexpected zero-reseal stdout: %q", got)
	}

	stdout.Reset()
	stderr.Reset()
	if err := runReseal([]string{"-help"}, &stdout, &stderr); err != nil {
		t.Fatalf("-help should return nil, got %v", err)
	}
	if !strings.Contains(stderr.String(), "tollarch-server reseal") {
		t.Fatalf("-help missing usage: %q", stderr.String())
	}

	errPath := fakeOperatorSocket(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"message":"verify previous sealing keys are configured"}}`))
	})
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"extra_arg":    {[]string{"-socket", path, "extra"}, "unexpected argument"},
		"no_socket":    {[]string{"-socket", filepath.Join(t.TempDir(), "missing.sock")}, "operator socket"},
		"server_409":   {[]string{"-socket", errPath}, "previous sealing keys"},
		"unknown_flag": {[]string{"-bogus"}, "flag provided"},
	} {
		var out bytes.Buffer
		err := runReseal(tc.args, &out, &out)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want substring %q", name, err, tc.want)
		}
	}
}
