package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/seal"
)

func operatorTestClient(path string) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}}
}

func operatorDo(t *testing.T, c *http.Client, method, path, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://operator"+path, strings.NewReader(body))
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

// An operator creates a scoped, expiring key for a member over the socket, the
// key calls the gateway at once, both writes are audited, and revoking it stops it.
func TestOperatorSocketCreatesUsableAuditedKey(t *testing.T) {
	e := setup(t)
	path := filepath.Join(t.TempDir(), "operator.sock")
	stop, err := e.g.StartOperatorSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("socket mode: %v %v", fi, err)
	}
	c := operatorTestClient(path)

	status, out := operatorDo(t, c, "POST", "/v1/keys", `{"user":"bob","expires_in":"2h","allowed_models":["*"],"sub_budget_micros":1000000}`)
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	key, _ := out["key"].(string)
	meta, _ := out["meta"].(map[string]any)
	id, _ := meta["id"].(string)
	if key == "" || id == "" || meta["expires_at"] == nil || meta["sub_budget_micros"] == nil {
		t.Fatalf("create returned %v", out)
	}
	if _, leaked := meta["hash"]; leaked {
		t.Fatalf("key hash leaked: %v", meta)
	}
	if s, _, raw := e.do("GET", "/v1/models", key, nil); s != http.StatusOK {
		t.Fatalf("new key cannot call the gateway: %d %s", s, raw)
	}

	if status, out = operatorDo(t, c, "GET", "/v1/keys?user=bob", ""); status != http.StatusOK || !strings.Contains(mustJSON(out), id) {
		t.Fatalf("list: %d %v", status, out)
	}
	if status, out = operatorDo(t, c, "DELETE", "/v1/keys/"+id+"?user=bob", ""); status != http.StatusOK {
		t.Fatalf("revoke: %d %v", status, out)
	}
	if s, _, _ := e.do("GET", "/v1/models", key, nil); s != http.StatusUnauthorized {
		t.Fatalf("revoked key still works: %d", s)
	}

	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, ev := range events {
		if ev.Actor == operatorActor && ev.AuthMethod == operatorAuthMethod && ev.TargetID == "bob" && strings.Contains(ev.Summary, "key_id="+id) {
			seen[ev.Action] = true
		}
	}
	if !seen["person.key.create"] || !seen["person.key.revoke"] {
		t.Fatalf("operator writes not audited: %v", seen)
	}
}

func TestOperatorSocketRejectsBadRequests(t *testing.T) {
	e := setup(t)
	path := filepath.Join(t.TempDir(), "operator.sock")
	stop, err := e.g.StartOperatorSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	c := operatorTestClient(path)
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"no user":       {`{}`, http.StatusBadRequest},
		"unknown user":  {`{"user":"nobody"}`, http.StatusNotFound},
		"too long":      {`{"user":"bob","expires_in":"721h"}`, http.StatusBadRequest},
		"bad duration":  {`{"user":"bob","expires_in":"soon"}`, http.StatusBadRequest},
		"negative cap":  {`{"user":"bob","sub_budget_micros":-1}`, http.StatusBadRequest},
		"not json body": {`user=bob`, http.StatusBadRequest},
	} {
		if status, out := operatorDo(t, c, "POST", "/v1/keys", tc.body); status != tc.want {
			t.Errorf("%s: %d %v, want %d", name, status, out, tc.want)
		}
	}
	if status, _ := operatorDo(t, c, "DELETE", "/v1/keys/nope?user=bob", ""); status != http.StatusNotFound {
		t.Errorf("revoke unknown key: %d", status)
	}
}

// A leftover regular file at the socket path is never deleted; a stale socket is replaced.
func TestOperatorSocketPathHandling(t *testing.T) {
	e := setup(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "operator.sock")
	if err := os.WriteFile(file, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.StartOperatorSocket(file); err == nil {
		t.Fatal("must refuse to replace a regular file")
	}
	if b, _ := os.ReadFile(file); !bytes.Equal(b, []byte("data")) {
		t.Fatal("regular file was touched")
	}
	stale := filepath.Join(dir, "stale.sock")
	l, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()
	stop, err := e.g.StartOperatorSocket(stale)
	if err != nil {
		t.Fatalf("stale socket not replaced: %v", err)
	}
	stop()
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatal("socket not removed on stop")
	}
}

func operatorDoRaw(t *testing.T, c *http.Client, method, path, body string) (int, http.Header, string, map[string]any) {
	t.Helper()
	req, err := http.NewRequest(method, "http://operator"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	raw := buf.String()
	var out map[string]any
	_ = json.Unmarshal(buf.Bytes(), &out)
	return resp.StatusCode, resp.Header, raw, out
}

func TestOperatorSocketResealAllCredentials(t *testing.T) {
	const (
		connSecret  = "tla_test_conn_secret_op_1"
		proxySecret = "tla_test_proxy_secret_op_1"
	)
	k1 := testSealKey(41)
	k2 := testSealKey(42)
	k3 := testSealKey(43)
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	e := setup(t)
	apiKey := connSecret
	if _, err := e.g.saveConnectionWithSecretAndAudit(Connection{
		ID:          "op-reseal-conn",
		Name:        "Op Reseal",
		BaseURL:     "https://op-reseal.example/v1",
		Deployments: []Deployment{},
	}, true, secretUpdate{apiKey: &apiKey}, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.saveProxy("proxy-op", proxyInput{
		proxySpec: proxySpec{Name: "Op Proxy", Scheme: "http", Address: "proxy-op.example:8080"},
		Auth:      &proxyAuth{Username: "u", Password: proxySecret},
	}, true); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "operator.sock")
	stop, err := e.g.StartOperatorSocket(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	c := operatorTestClient(path)

	// 1. Rotate k1 -> k2, reseal via real Unix socket.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	status, hdr, raw, out := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
	reqID := hdr.Get("X-Tollarch-Request-Id")
	if status != http.StatusOK || reqID == "" || out["request_id"] != reqID ||
		out["resealed"] != float64(2) || out["key_version"] != "k2" || hdr.Get("Cache-Control") != "no-store" {
		t.Fatalf("POST /v1/vault/reseal got status=%d reqID=%q hdr=%v raw=%s", status, reqID, hdr, raw)
	}
	if strings.Contains(raw, connSecret) || strings.Contains(raw, proxySecret) || strings.Contains(raw, k1) || strings.Contains(raw, k2) {
		t.Fatalf("reseal response leaked secret material: %s", raw)
	}

	// 2. Verify exactly one vault.keyring.reseal audit event with operator attribution.
	resealEvents := func() []access.AuditEvent {
		t.Helper()
		all, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "vault.keyring.reseal"})
		if err != nil {
			t.Fatal(err)
		}
		return all
	}
	evs := resealEvents()
	if len(evs) != 1 || evs[0].Actor != operatorActor || evs[0].AuthMethod != operatorAuthMethod ||
		evs[0].RequestID != reqID || evs[0].TargetID != "k2" {
		t.Fatalf("unexpected vault.keyring.reseal audit events: %+v", evs)
	}
	if strings.Contains(evs[0].Summary, connSecret) || strings.Contains(evs[0].Summary, proxySecret) {
		t.Fatalf("secret leaked in audit summary: %s", evs[0].Summary)
	}

	// 3. Second reseal is idempotent and writes no extra audit event.
	status2, hdr2, raw2, out2 := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "{}")
	if status2 != http.StatusOK || out2["resealed"] != float64(0) || out2["key_version"] != "k2" ||
		hdr2.Get("X-Tollarch-Request-Id") == "" || out2["request_id"] != hdr2.Get("X-Tollarch-Request-Id") {
		t.Fatalf("idempotent reseal got status=%d raw=%s", status2, raw2)
	}
	if len(resealEvents()) != 1 {
		t.Fatalf("idempotent reseal wrote duplicate audit event: %+v", resealEvents())
	}

	// 4. Drop k1 entirely: both channel and proxy must still open under k2 alone.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	krOnlyK2, err := seal.NewKeyringFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	e.g.channels.mu.Lock()
	var ch Connection
	for _, item := range e.g.channels.connections {
		if item.ID == "op-reseal-conn" {
			ch = item.clone()
		}
	}
	px := e.g.channels.proxies["proxy-op"]
	e.g.channels.mu.Unlock()
	chPlain, err := krOnlyK2.OpenOriginSecret(seal.KindChannel, ch.ID, ch.BaseURL, ch.sealedSecret)
	if err != nil || string(chPlain) != connSecret {
		t.Fatalf("channel failed to open with k2 only: err=%v match=%v", err, string(chPlain) == connSecret)
	}
	clear(chPlain)
	pxAuth, err := px.open("proxy-op")
	if err != nil || pxAuth.Password != proxySecret || px.url == nil {
		t.Fatalf("proxy failed to open with k2 only: err=%v urlNil=%v", err, px.url == nil)
	}

	// 5. Validation errors: bad JSON, unknown field, trailing tokens, oversized body.
	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"malformed":     {`not-json`, http.StatusBadRequest},
		"null_body":     {`null`, http.StatusBadRequest},
		"unknown_field": {`{"force":true}`, http.StatusBadRequest},
		"trailing":      {`{} {}`, http.StatusBadRequest},
		"oversized":     {`{"x":"` + strings.Repeat("a", 5<<10) + `"}`, http.StatusRequestEntityTooLarge},
	} {
		st, h, r, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", tc.body)
		if st != tc.want || h.Get("X-Tollarch-Request-Id") == "" {
			t.Errorf("%s: got status=%d reqID=%q body=%s, want %d", name, st, h.Get("X-Tollarch-Request-Id"), r, tc.want)
		}
	}

	// 6. Missing keyring -> 503.
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")
	st503, h503, raw503, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
	if st503 != http.StatusServiceUnavailable || h503.Get("X-Tollarch-Request-Id") == "" || strings.Contains(raw503, k2) {
		t.Fatalf("missing keyring got status=%d reqID=%q body=%s", st503, h503.Get("X-Tollarch-Request-Id"), raw503)
	}

	// 7. Keyring missing retired k2 -> 409 with zero partial mutation or secret leak.
	t.Setenv(seal.EnvSealKeys, "k3:"+k3)
	st409, h409, raw409, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
	if st409 != http.StatusConflict || h409.Get("X-Tollarch-Request-Id") == "" ||
		strings.Contains(raw409, connSecret) || strings.Contains(raw409, proxySecret) || strings.Contains(raw409, k2) || strings.Contains(raw409, k3) {
		t.Fatalf("missing old key got status=%d reqID=%q body=%s", st409, h409.Get("X-Tollarch-Request-Id"), raw409)
	}
	e.g.channels.mu.Lock()
	unchangedPx := e.g.channels.proxies["proxy-op"]
	var unchangedConn Connection
	for _, item := range e.g.channels.connections {
		if item.ID == "op-reseal-conn" {
			unchangedConn = item.clone()
		}
	}
	e.g.channels.mu.Unlock()
	if unchangedPx.Secret != px.Secret || unchangedPx.Revision != px.Revision {
		t.Fatalf("failed reseal mutated proxy state")
	}
	if unchangedConn.sealedSecret != ch.sealedSecret || unchangedConn.Revision != ch.Revision {
		t.Fatalf("failed reseal mutated connection state")
	}
	if len(resealEvents()) != 1 {
		t.Fatalf("failed reseal wrote extra audit event: %+v", resealEvents())
	}

	// 8. RoleProxy and PublicDemo refuse reseal with 403; RoleAdmin succeeds with 200.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	e.g.SetRole(RoleProxy)
	stProxy, hProxy, _, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
	if stProxy != http.StatusForbidden || hProxy.Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("RoleProxy got status=%d reqID=%q, want 403", stProxy, hProxy.Get("X-Tollarch-Request-Id"))
	}
	e.g.SetRole(RoleAll)
	e.g.PublicDemo = &PublicDemo{}
	stDemo, hDemo, _, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
	if stDemo != http.StatusForbidden || hDemo.Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("PublicDemo got status=%d reqID=%q, want 403", stDemo, hDemo.Get("X-Tollarch-Request-Id"))
	}
	e.g.PublicDemo = nil
	e.g.SetRole(RoleAdmin)
	stAdmin, hAdmin, rawAdmin, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
	if stAdmin != http.StatusOK || hAdmin.Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("RoleAdmin got status=%d reqID=%q body=%s, want 200", stAdmin, hAdmin.Get("X-Tollarch-Request-Id"), rawAdmin)
	}
}

func TestOperatorSocketResealProxyRecoveryAndMissingProxyKey(t *testing.T) {
	seedEnabledConn := func(t *testing.T, e *env, connID, baseURL, proxyID, depID, publicModel, apiKey string) {
		t.Helper()
		conn := Connection{
			ID:      connID,
			Name:    connID,
			BaseURL: baseURL,
			Proxy:   proxyID,
			Deployments: []Deployment{{
				ID:            depID,
				Name:          publicModel,
				PublicModel:   publicModel,
				UpstreamModel: "gpt-4o-mini",
				Protocol:      "openai-chat",
				Enabled:       false,
			}},
		}
		saved, err := e.g.saveConnectionWithSecretAndAudit(conn, true, secretUpdate{apiKey: &apiKey}, e.g.defaultAuditActor())
		if err != nil {
			t.Fatalf("create disabled connection %s: %v", connID, err)
		}
		saved.Deployments[0].Enabled = true
		if _, err := e.g.saveConnectionWithSecretAndAudit(saved, false, secretUpdate{}, e.g.defaultAuditActor()); err != nil {
			t.Fatalf("enable connection %s: %v", connID, err)
		}
	}

	t.Run("recover_nil_proxy_url_with_enabled_channel", func(t *testing.T) {
		const (
			connSecret  = "tla_test_conn_rec_secret_1"
			proxySecret = "tla_test_proxy_rec_secret_1"
		)
		k1 := testSealKey(61)
		k2 := testSealKey(62)
		t.Setenv(seal.EnvSealKeys, "k1:"+k1)
		t.Setenv(seal.EnvSealKey, "")
		t.Setenv(seal.EnvPreviousSealKey, "")

		e := setup(t)
		if _, err := e.g.saveProxy("proxy-rec", proxyInput{
			proxySpec: proxySpec{Name: "Rec Proxy", Scheme: "http", Address: "proxy-rec.example:8080"},
			Auth:      &proxyAuth{Username: "u", Password: proxySecret},
		}, true); err != nil {
			t.Fatal(err)
		}
		seedEnabledConn(t, e, "conn-rec", "https://op-rec.example/v1", "proxy-rec", "rec-dep", "rec-model", connSecret)

		path := filepath.Join(t.TempDir(), "operator.sock")
		stop, err := e.g.StartOperatorSocket(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		c := operatorTestClient(path)

		// Simulate startup when the proxy key was unavailable (p.url == nil).
		e.g.channels.mu.Lock()
		p := e.g.channels.proxies["proxy-rec"]
		p.url = nil
		e.g.channels.proxies["proxy-rec"] = p
		e.g.channels.mu.Unlock()

		t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
		status, hdr, raw, out := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
		reqID := hdr.Get("X-Tollarch-Request-Id")
		if status != http.StatusOK || reqID == "" || out["request_id"] != reqID ||
			out["resealed"] != float64(2) || out["key_version"] != "k2" || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("reseal with nil proxy url got status=%d reqID=%q hdr=%v raw=%s, want 200 resealed=2", status, reqID, hdr, raw)
		}
		evs, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "vault.keyring.reseal"})
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 1 || evs[0].RequestID != reqID || evs[0].TargetID != "k2" {
			t.Fatalf("unexpected audit events: %+v", evs)
		}

		e.g.channels.mu.Lock()
		recPx := e.g.channels.proxies["proxy-rec"]
		var recRow *Channel
		for i := range e.g.channels.rows {
			if e.g.channels.rows[i].PublicModel == "rec-model" {
				row := e.g.channels.rows[i]
				recRow = &row
			}
		}
		e.g.channels.mu.Unlock()
		if recPx.url == nil {
			t.Fatalf("expected recovered proxy url to be non-nil")
		}
		if recRow == nil || recRow.proxyURL == nil {
			t.Fatalf("expected projected channel row rec-model to have non-nil proxyURL, got %+v", recRow)
		}

		// Drop k1: both persisted SQLite envelopes must open under k2 alone.
		t.Setenv(seal.EnvSealKeys, "k2:"+k2)
		krOnlyK2, err := seal.NewKeyringFromEnv()
		if err != nil {
			t.Fatal(err)
		}
		db := e.g.Access.SQLiteStore().DB()
		var connEnv, proxyEnv string
		if err := db.QueryRow(`SELECT sealed_secret FROM channels WHERE id = 'conn-rec'`).Scan(&connEnv); err != nil {
			t.Fatalf("query channel sealed_secret: %v", err)
		}
		if err := db.QueryRow(`SELECT sealed_secret FROM proxies WHERE id = 'proxy-rec'`).Scan(&proxyEnv); err != nil {
			t.Fatalf("query proxy sealed_secret: %v", err)
		}
		plainConn, err := krOnlyK2.OpenOriginSecret(seal.KindChannel, "conn-rec", "https://op-rec.example/v1", connEnv)
		if err != nil || string(plainConn) != connSecret {
			t.Fatalf("persisted channel failed to open under k2 only: err=%v match=%v", err, string(plainConn) == connSecret)
		}
		clear(plainConn)
		plainPx, err := krOnlyK2.OpenOriginSecret(seal.KindProxy, "proxy-rec", "http://proxy-rec.example:8080", proxyEnv)
		if err != nil || !strings.Contains(string(plainPx), proxySecret) {
			t.Fatalf("persisted proxy failed to open under k2 only: err=%v match=%v", err, strings.Contains(string(plainPx), proxySecret))
		}
		clear(plainPx)
	})

	t.Run("missing_retired_proxy_key_returns_409_not_500", func(t *testing.T) {
		const (
			connSecret  = "tla_test_conn_k1_secret_1"
			proxySecret = "tla_test_proxy_k0_secret_1"
		)
		k0 := testSealKey(70)
		k1 := testSealKey(71)
		k2 := testSealKey(72)
		t.Setenv(seal.EnvSealKeys, "k0:"+k0)
		t.Setenv(seal.EnvSealKey, "")
		t.Setenv(seal.EnvPreviousSealKey, "")

		e := setup(t)
		if _, err := e.g.saveProxy("proxy-k0", proxyInput{
			proxySpec: proxySpec{Name: "K0 Proxy", Scheme: "http", Address: "proxy-k0.example:8080"},
			Auth:      &proxyAuth{Username: "u", Password: proxySecret},
		}, true); err != nil {
			t.Fatal(err)
		}
		// Switch to k1,k0 and seed enabled channel using proxy-k0.
		t.Setenv(seal.EnvSealKeys, "k1:"+k1+",k0:"+k0)
		seedEnabledConn(t, e, "conn-k1", "https://op-k1.example/v1", "proxy-k0", "k1-dep", "k1-model", connSecret)

		path := filepath.Join(t.TempDir(), "operator.sock")
		stop, err := e.g.StartOperatorSocket(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(stop)
		c := operatorTestClient(path)

		e.g.channels.mu.Lock()
		p := e.g.channels.proxies["proxy-k0"]
		p.url = nil
		e.g.channels.proxies["proxy-k0"] = p
		origPx := p
		var origConn Connection
		for _, item := range e.g.channels.connections {
			if item.ID == "conn-k1" {
				origConn = item.clone()
			}
		}
		e.g.channels.mu.Unlock()

		// Simulate restart with k2,k1 omitting retired k0.
		t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
		status, hdr, raw, _ := operatorDoRaw(t, c, http.MethodPost, "/v1/vault/reseal", "")
		if status != http.StatusConflict || hdr.Get("X-Tollarch-Request-Id") == "" ||
			!strings.Contains(raw, "previous sealing keys") {
			t.Fatalf("missing retired proxy key got status=%d reqID=%q body=%s, want 409 mentioning previous sealing keys", status, hdr.Get("X-Tollarch-Request-Id"), raw)
		}
		for _, secret := range []string{connSecret, proxySecret, k0, k1, k2} {
			if strings.Contains(raw, secret) {
				t.Fatalf("409 response leaked secret material: %s", raw)
			}
		}

		e.g.channels.mu.Lock()
		afterPx := e.g.channels.proxies["proxy-k0"]
		var afterConn Connection
		for _, item := range e.g.channels.connections {
			if item.ID == "conn-k1" {
				afterConn = item.clone()
			}
		}
		e.g.channels.mu.Unlock()
		if afterConn.sealedSecret != origConn.sealedSecret || afterConn.Revision != origConn.Revision {
			t.Fatalf("failed reseal mutated connection state")
		}
		if afterPx.Secret != origPx.Secret || afterPx.Revision != origPx.Revision || afterPx.url != nil {
			t.Fatalf("failed reseal mutated proxy state: urlNil=%v", afterPx.url == nil)
		}
		evs, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{Action: "vault.keyring.reseal"})
		if err != nil {
			t.Fatal(err)
		}
		if len(evs) != 0 {
			t.Fatalf("failed reseal wrote audit events: %+v", evs)
		}
	})
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
