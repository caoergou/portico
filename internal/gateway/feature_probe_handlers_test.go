package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestFeatureProbeAdminAPIBindsDeploymentAndSanitizesEvidence(t *testing.T) {
	e := setup(t)
	const private = "fixture-only-private-output"
	hits := atomic.Int32{}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, private, http.StatusInternalServerError)
	}))
	defer up.Close()
	c := testChannel(up.URL)
	c.CredentialEnv, c.Enabled, c.InputModalities = "", false, []string{"text"}
	c, err := e.g.saveChannel(c, true)
	if err != nil {
		t.Fatal(err)
	}
	const path = "/admin/api/channels/east/feature-probes"
	for _, method := range []string{"POST", "GET"} {
		if code, _, _ := e.do(method, path, "kb", nil); code != 403 {
			t.Fatalf("member %s access: %d", method, code)
		}
	}
	req := func(proto, feat string, revision uint64) map[string]any {
		return map[string]any{"revision": revision, "protocol": proto, "feature": feat}
	}
	for _, tc := range []struct {
		body any
		want int
	}{
		{req("openai-chat", "unknown", 1), 400},
		{req("other", "vision", 1), 400},
		{req("gemini", "vision", 1), 200},
		{req("openai-chat", "vision", 2), 409},
		{map[string]any{"feature": "vision", "protocol": "openai-chat", "revision": 1, "input": private}, 400},
	} {
		if code, _, _ := e.do("POST", path, "ka", tc.body); code != tc.want {
			t.Fatalf("invalid probe %v: %d", tc.body, code)
		}
	}
	code, _, fresh := e.do("GET", path, "ka", nil)
	var empty struct{ Results []featureProbeResult }
	if code != 200 || json.Unmarshal([]byte(fresh), &empty) != nil || empty.Results == nil || len(empty.Results) != 1 {
		t.Fatalf("fresh evidence %d: %s", code, fresh)
	}
	readResult := func(feature, status string) featureProbeResult {
		t.Helper()
		code, _, raw := e.do("POST", path, "ka", req("openai-chat", feature, c.Revision))
		var body struct{ Result featureProbeResult }
		if code != 200 || strings.Contains(raw, private) || json.Unmarshal([]byte(raw), &body) != nil {
			t.Fatalf("%s returned %d: %s", feature, code, raw)
		}
		result := body.Result
		if result.Status != status || !result.Current || len(result.RequestIDs) != 1 || result.CheckedAt.IsZero() || result.Revision != c.Revision {
			t.Fatalf("invalid %s evidence: %+v", feature, result)
		}
		return result
	}
	blocked := readResult("vision", "unsupported")
	if hits.Load() != 0 || blocked.Detail != "input_blocked" {
		t.Fatal("text-only gate did not stop the image request before egress")
	}
	readResult("streaming", "failed")
	var persistedProbes string
	if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT probes_json FROM channel_feature_probes WHERE deployment_id = ?`, c.ID).Scan(&persistedProbes); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 1 || strings.Contains(persistedProbes, private) {
		t.Fatal("upstream body reached storage or unexpectedly retried")
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	found := e.g.featureProbeResults(c)
	if len(found) != 3 || found[0].Feature != "streaming" || found[1].RequestIDs[0] != blocked.RequestIDs[0] {
		t.Fatalf("persisted results: %+v", found)
	}
}
