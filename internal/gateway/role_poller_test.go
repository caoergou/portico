package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

func testBuiltinConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Builtin()
	if err != nil {
		t.Fatalf("config.Builtin: %v", err)
	}
	return cfg
}

func testKeyring(t *testing.T) *seal.Keyring {
	t.Helper()
	b := make([]byte, 32)
	b[0] = 7
	kr, err := seal.NewKeyringFromRawKeys(base64.StdEncoding.EncodeToString(b))
	if err != nil {
		t.Fatalf("seal.NewKeyringFromRawKeys: %v", err)
	}
	return kr
}

func TestRoleRouteIsolation(t *testing.T) {
	cfg := testBuiltinConfig(t)
	acc := access.New(cfg)
	ledger := meter.New()
	kr := testKeyring(t)

	proxy := NewWithRuntime(cfg, acc, nil, ledger, nil, kr, "")
	proxy.SetRole(RoleProxy)
	ph := proxy.Handler()

	// Proxy serves data-plane + health/metrics and rejects admin/setup.
	for _, tc := range []struct {
		method, path string
		wantNot404   bool
	}{
		{"GET", "/healthz", true},
		{"GET", "/readyz", true},
		{"GET", "/metrics", true},
		{"GET", "/setup", false},
		{"POST", "/admin/api/invites", false},
	} {
		rec := httptest.NewRecorder()
		ph.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		notMounted := rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed
		if tc.wantNot404 && notMounted {
			t.Errorf("proxy %s %s unexpectedly returned %d", tc.method, tc.path, rec.Code)
		}
		if !tc.wantNot404 && !notMounted {
			t.Errorf("proxy %s %s expected 404/405, got %d", tc.method, tc.path, rec.Code)
		}
	}

	admin := NewWithRuntime(cfg, acc, nil, ledger, nil, kr, "")
	admin.SetRole(RoleAdmin)
	ah := admin.Handler()

	// Admin serves health/auth/admin and rejects inference endpoints.
	for _, tc := range []struct {
		method, path string
		wantNot404   bool
	}{
		{"GET", "/healthz", true},
		{"GET", "/auth/info", true},
		{"POST", "/admin/api/invites", true},
		{"POST", "/v1/chat/completions", false},
		{"POST", "/v1/messages", false},
	} {
		rec := httptest.NewRecorder()
		ah.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		notMounted := rec.Code == http.StatusNotFound || rec.Code == http.StatusMethodNotAllowed
		if tc.wantNot404 && notMounted {
			t.Errorf("admin %s %s unexpectedly returned %d", tc.method, tc.path, rec.Code)
		}
		if !tc.wantNot404 && !notMounted {
			t.Errorf("admin %s %s expected 404/405, got %d", tc.method, tc.path, rec.Code)
		}
	}
}

func TestParseRoleAndDefaultDrainTimeout(t *testing.T) {
	if r, err := ParseRole(""); err != nil || r != RoleAll {
		t.Fatalf("empty role: got %q, %v", r, err)
	}
	if r, err := ParseRole("PROXY"); err != nil || r != RoleProxy {
		t.Fatalf("PROXY role: got %q, %v", r, err)
	}
	if r, err := ParseRole("admin"); err != nil || r != RoleAdmin {
		t.Fatalf("admin role: got %q, %v", r, err)
	}
	if _, err := ParseRole("worker"); err == nil {
		t.Fatalf("expected invalid role error")
	}
	if DefaultDrainTimeout(RoleProxy) != 180*time.Second {
		t.Fatalf("unexpected proxy drain timeout: %s", DefaultDrainTimeout(RoleProxy))
	}
	if DefaultDrainTimeout(RoleAdmin) != 10*time.Second {
		t.Fatalf("unexpected admin drain timeout: %s", DefaultDrainTimeout(RoleAdmin))
	}
}

func TestMultiReplicaRevisionPollerPropagatesMutations(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dbPath := filepath.Join(t.TempDir(), "shared.db")
	sharedCfg := testBuiltinConfig(t)
	sharedCfg.Database = dbPath
	sharedAcc := access.New(sharedCfg)
	if err := sharedAcc.UseStore(dbPath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = sharedAcc.Close() })
	sharedLedger, err := meter.NewWithStore(sharedAcc.SQLiteStore())
	if err != nil {
		t.Fatalf("NewWithStore: %v", err)
	}

	makeReplica := func(role Role) *Gateway {
		g := NewWithRuntime(sharedCfg, sharedAcc, nil, sharedLedger, nil, testKeyring(t), "")
		g.SetRole(role)
		return g
	}

	admin := makeReplica(RoleAdmin)
	proxy1 := makeReplica(RoleProxy)
	proxy2 := makeReplica(RoleProxy)

	proxy1.StartRevisionPoller(ctx, 25*time.Millisecond)
	proxy2.StartRevisionPoller(ctx, 25*time.Millisecond)

	// Admin writes a session pause into the shared store; both proxy replicas
	// must observe it within the poll window without a restart.
	sum := sha256.Sum256([]byte("test-session-1"))
	hash := hex.EncodeToString(sum[:])
	now := time.Now().UTC()
	// The store reads exactly nine fractional digits; RFC3339Nano drops trailing zeros.
	const storedTime = "2006-01-02T15:04:05.000000000Z"
	if _, err := admin.Access.SQLiteStore().DB().Exec(
		`INSERT INTO session_pauses (session_key_hash, scope_user_id, principal_kind, session_label, paused_until, reason, created_by, created_at, revision)
		 VALUES (?, 'alice', 'human', 'header', ?, 'manual', 'admin', ?, 1)`,
		hash, now.Add(time.Hour).Format(storedTime), now.Format(storedTime),
	); err != nil {
		t.Fatalf("insert session_pause: %v", err)
	}

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if hasPause(proxy1, hash) && hasPause(proxy2, hash) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("session pause did not propagate to both proxy replicas (p1=%v, p2=%v)",
		hasPause(proxy1, hash), hasPause(proxy2, hash))
}

func hasPause(g *Gateway, hash string) bool {
	g.pauses.mu.Lock()
	defer g.pauses.mu.Unlock()
	_, ok := g.pauses.current[hash]
	return ok
}
