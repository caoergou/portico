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

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
