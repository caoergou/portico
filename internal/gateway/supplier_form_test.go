package gateway

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestServiceAccountKeyIsSavedOnlyForAProjectAddress(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	raw, _ := json.Marshal(map[string]string{"type": "service_account", "private_key": "mock-only", "client_email": "a@b.invalid"})
	key := string(raw)
	create := func(id, base string) (int, string) {
		code, _, body := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, map[string]any{
			"id": id, "name": id, "base_url": base, "proxy": "direct", "api_key": key, "deployments": []any{},
		})
		return code, body
	}
	for _, base := range []string{
		"https://relay.invalid/v1",
		"https://aiplatform.googleapis.com/v1",
		"https://us-east4-aiplatform.googleapis.com/v1/projects/demo/locations/us-west2/endpoints/openapi",
	} {
		if code, body := create("refused", base); code != http.StatusBadRequest {
			t.Fatalf("service account key saved for %s: %d %s", base, code, body)
		}
	}
	if code, body := create("vertex", "https://us-east4-aiplatform.googleapis.com/v1/projects/demo/locations/us-east4/endpoints/openapi"); code != http.StatusCreated {
		t.Fatalf("project address refused: %d %s", code, body)
	}
}
