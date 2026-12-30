package gateway

import (
	"net/http"
	"testing"

	"github.com/caoergou/tollarch/internal/seal"
)

func TestConnectionSyncFieldsDefaultsAndPreservation(t *testing.T) {
	t.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(11))
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	const list = "/admin/api/connections"

	create := func(id string, extra map[string]any) (int, map[string]any, string) {
		body := map[string]any{"id": id, "name": "Supplier " + id, "base_url": "https://api.example.test/v1"}
		for k, v := range extra {
			body[k] = v
		}
		return e.doAdminCookie(http.MethodPost, list, admin, body)
	}

	code, out, raw := create("cred-account", map[string]any{"api_key": "sk-test-marker-1"})
	if code != http.StatusCreated {
		t.Fatalf("create with credential: %d %s", code, raw)
	}
	if out["auto_sync"] != true {
		t.Fatalf("credential account must default auto_sync to true: %s", raw)
	}
	groups, ok := out["default_groups"].([]any)
	if !ok || len(groups) != 0 {
		t.Fatalf("default_groups must serialize as an empty list: %s", raw)
	}
	if _, present := out["sync_state"]; present {
		t.Fatalf("a fresh account has no sync snapshot yet: %s", raw)
	}

	code, out, raw = create("bare-account", nil)
	if code != http.StatusCreated || out["auto_sync"] != false {
		t.Fatalf("account without credential must default auto_sync to false: %d %s", code, raw)
	}

	code, out, raw = create("opt-out", map[string]any{"api_key": "sk-test-marker-2", "auto_sync": false})
	if code != http.StatusCreated || out["auto_sync"] != false {
		t.Fatalf("explicit auto_sync=false must win over the credential default: %d %s", code, raw)
	}

	update := func(id string, rev int, extra map[string]any) (int, map[string]any, string) {
		body := map[string]any{"id": id, "name": "Supplier " + id, "base_url": "https://api.example.test/v1", "revision": rev, "deployments": []any{}}
		for k, v := range extra {
			body[k] = v
		}
		return e.doAdminCookie(http.MethodPut, list+"/"+id, admin, body)
	}

	code, out, raw = update("cred-account", 1, map[string]any{
		"default_groups": []string{"eng", "design", "eng"},
		"sync_state":     map[string]any{"upstream": []any{map[string]any{"id": "injected", "status": "new"}}},
	})
	if code != http.StatusOK {
		t.Fatalf("update default groups: %d %s", code, raw)
	}
	if out["auto_sync"] != true {
		t.Fatalf("omitted auto_sync must keep the stored value: %s", raw)
	}
	groups, _ = out["default_groups"].([]any)
	if len(groups) != 2 || groups[0] != "design" || groups[1] != "eng" {
		t.Fatalf("default groups must normalize, dedupe and sort: %s", raw)
	}
	if _, present := out["sync_state"]; present {
		t.Fatalf("client-supplied sync_state must be ignored on configuration writes: %s", raw)
	}

	code, out, raw = update("cred-account", 2, map[string]any{"auto_sync": false})
	if code != http.StatusOK || out["auto_sync"] != false {
		t.Fatalf("explicit auto_sync=false on update: %d %s", code, raw)
	}
	code, _, raw = update("cred-account", 3, map[string]any{"default_groups": []string{"no-such-group"}})
	if code != http.StatusBadRequest {
		t.Fatalf("unknown default group must be refused: %d %s", code, raw)
	}

	code, out, raw = e.doAdminCookie(http.MethodGet, list, admin, nil)
	if code != http.StatusOK {
		t.Fatalf("list connections: %d %s", code, raw)
	}
	conns, _ := out["connections"].([]any)
	if len(conns) != 3 {
		t.Fatalf("expected three accounts: %s", raw)
	}
	for _, item := range conns {
		conn, _ := item.(map[string]any)
		if _, present := conn["auto_sync"]; !present {
			t.Fatalf("list view must expose auto_sync: %s", raw)
		}
		if _, present := conn["default_groups"]; !present {
			t.Fatalf("list view must expose default_groups: %s", raw)
		}
	}
}
