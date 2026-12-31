package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
)

func publishTestUpstream(t *testing.T, failModels map[string]bool) (*httptest.Server, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var probes, active, maxActive atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected probe path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		probes.Add(1)
		cur := active.Add(1)
		for {
			old := maxActive.Load()
			if cur <= old || maxActive.CompareAndSwap(old, cur) {
				break
			}
		}
		defer active.Add(-1)
		time.Sleep(20 * time.Millisecond)
		var request struct{ Model string }
		_ = json.NewDecoder(r.Body).Decode(&request)
		if failModels[request.Model] {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":"upstream-marker-sentence"}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`)
	}))
	t.Cleanup(srv.Close)
	return srv, &probes, &maxActive
}

func (e *env) publishBody(id string, models any, extra map[string]any) map[string]any {
	e.t.Helper()
	body := map[string]any{"models": models, "revision": mustConnection(e.t, e, id).Revision}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

func TestPublishProbesEnablesAndGrantsNewModels(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, probes, _ := publishTestUpstream(t, map[string]bool{"model-b": true})
	createSyncTestConnection(t, e, admin, "pub-relay", srv.URL+"/v1", "test-p1u4-7b29-5", nil, nil)
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/pub-relay", admin, map[string]any{
		"id": "pub-relay", "name": "Sync pub-relay", "base_url": srv.URL + "/v1", "revision": 1,
		"deployments": []any{}, "default_groups": []string{"eng"},
	})
	if code != http.StatusOK {
		t.Fatalf("set default groups: %d %s", code, raw)
	}

	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-relay/publish", admin,
		e.publishBody("pub-relay", []string{"model-a", "model-b"}, map[string]any{"groups": "inherit"}))
	if code != http.StatusOK {
		t.Fatalf("publish: %d %s", code, raw)
	}
	if probes.Load() != 2 {
		t.Fatalf("each new deployment must be probed exactly once: %d", probes.Load())
	}
	if strings.Contains(raw, "upstream-marker-sentence") || strings.Contains(raw, "test-p1u4-7b29-5") {
		t.Fatalf("publish response leaked upstream text or secret: %s", raw)
	}
	results, _ := data["results"].([]any)
	if len(results) != 2 {
		t.Fatalf("per-model results: %s", raw)
	}
	statuses := map[string]string{}
	requestIDs := map[string]bool{}
	for _, item := range results {
		result, _ := item.(map[string]any)
		deps, _ := result["deployments"].([]any)
		if len(deps) != 1 {
			t.Fatalf("custom compatible defaults to one openai-chat deployment: %s", raw)
		}
		dep, _ := deps[0].(map[string]any)
		statuses[result["upstream_model"].(string)], _ = dep["status"].(string)
		if dep["protocol"] != "openai-chat" {
			t.Fatalf("protocol: %v", dep["protocol"])
		}
		if id, _ := dep["request_id"].(string); id != "" {
			requestIDs[id] = true
		}
		// The provider's own status is shown beside a failed test, and only there.
		if want := map[string]any{"model-a": nil, "model-b": float64(500)}[result["upstream_model"].(string)]; dep["http_status"] != want {
			t.Fatalf("http_status for %v: got %v, want %v", result["upstream_model"], dep["http_status"], want)
		}
		if result["upstream_model"] == "model-a" {
			if result["groups_status"] != "applied" {
				t.Fatalf("inherit must apply default groups: %s", raw)
			}
			groups, _ := result["groups"].([]any)
			if len(groups) != 1 || groups[0] != "eng" {
				t.Fatalf("granted groups: %s", raw)
			}
		}
	}
	if statuses["model-a"] != "enabled" || statuses["model-b"] != "probe_failed" {
		t.Fatalf("probe verdicts: %v", statuses)
	}
	if len(requestIDs) != 2 {
		t.Fatalf("each probe needs its own request ID: %v", requestIDs)
	}
	conn, _ := e.g.findConnection("pub-relay")
	for _, d := range conn.Deployments {
		if d.UpstreamModel == "model-a" && (!d.Enabled || d.Revision != 2) {
			t.Fatalf("passed deployment must be enabled with a new revision: %+v", d)
		}
		if d.UpstreamModel == "model-b" && (d.Enabled || d.Revision != 1) {
			t.Fatalf("failed probe must stay disabled at its staged revision: %+v", d)
		}
	}
	if policy := e.g.Access.ModelGroups("model:managed/model-a"); !slices.Equal(policy.Groups, []string{"eng"}) {
		t.Fatalf("persisted grant: %+v", policy)
	}
	if policy := e.g.Access.ModelGroups("model:managed/model-b"); len(policy.Groups) != 0 {
		t.Fatalf("failed model must not be granted: %+v", policy)
	}
	events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		TargetID: "pub-relay", Action: "connection.publish", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 20,
	})
	if err != nil || len(events) != 2 {
		t.Fatalf("staging and enabling each leave one audit: %+v %v", events, err)
	}
	grantEvents, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		Action: "model.groups.update", TargetID: "model:managed/model-a", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 20,
	})
	if err != nil || len(grantEvents) != 1 {
		t.Fatalf("grant write leaves one audit: %+v %v", grantEvents, err)
	}
}

func TestPublishBoundsParallelProbes(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, probes, maxActive := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "pub-parallel", srv.URL+"/v1", "test-p9a2-1r84-3", nil, nil)
	models := []string{"m1", "m2", "m3", "m4", "m5", "m6"}
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-parallel/publish", admin, e.publishBody("pub-parallel", models, nil))
	if code != http.StatusOK {
		t.Fatalf("publish: %d %s", code, raw)
	}
	if probes.Load() != 6 {
		t.Fatalf("probes: %d", probes.Load())
	}
	if maxActive.Load() > publishProbeConcurrency {
		t.Fatalf("parallel probes exceeded the cap: %d", maxActive.Load())
	}
}

func TestPublishExplicitGroupsAndExistingNamesKeepGrants(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, _, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "pub-groups", srv.URL+"/v1", "test-g3r8-2o51-9", nil, []string{"model-a"})
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/model-access/model-a", admin, map[string]any{
		"groups": []string{"design"}, "revision": 0,
	})
	if code != http.StatusOK {
		t.Fatalf("seed existing grant: %d %s", code, raw)
	}
	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-groups/publish", admin,
		e.publishBody("pub-groups", []string{"model-a", "model-c"}, map[string]any{"groups": []string{"eng"}}))
	if code != http.StatusOK {
		t.Fatalf("publish: %d %s", code, raw)
	}
	results, _ := data["results"].([]any)
	for _, item := range results {
		result, _ := item.(map[string]any)
		switch result["upstream_model"] {
		case "model-a":
			if result["groups_status"] != "unchanged" {
				t.Fatalf("existing public name must keep its grants: %s", raw)
			}
			groups, _ := result["groups"].([]any)
			if len(groups) != 1 || groups[0] != "design" {
				t.Fatalf("existing grants were rewritten: %s", raw)
			}
			deps, _ := result["deployments"].([]any)
			dep, _ := deps[0].(map[string]any)
			// The fixture's deployment exists but was never enabled, so publishing
			// enables it for the first time instead of recreating it.
			if len(deps) != 1 || dep["status"] != "enabled" {
				t.Fatalf("existing deployment must be enabled, not recreated: %s", raw)
			}
		case "model-c":
			if result["groups_status"] != "applied" {
				t.Fatalf("explicit groups: %s", raw)
			}
			groups, _ := result["groups"].([]any)
			if len(groups) != 1 || groups[0] != "eng" {
				t.Fatalf("explicit groups must win over defaults: %s", raw)
			}
		}
	}
	if policy := e.g.Access.ModelGroups("model:managed/model-a"); !slices.Equal(policy.Groups, []string{"design"}) || policy.Revision != 1 {
		t.Fatalf("existing policy touched: %+v", policy)
	}
}

func TestPublishProbeFalseStagesDisabledWithoutGrants(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv, probes, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "pub-stage", srv.URL+"/v1", "test-s7t2-4a18-6", nil, nil)
	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-stage/publish", admin,
		e.publishBody("pub-stage", []string{"model-a"}, map[string]any{"probe": false}))
	if code != http.StatusOK {
		t.Fatalf("stage: %d %s", code, raw)
	}
	if probes.Load() != 0 {
		t.Fatalf("probe=false must not call inference: %d", probes.Load())
	}
	results, _ := data["results"].([]any)
	result, _ := results[0].(map[string]any)
	deps, _ := result["deployments"].([]any)
	dep, _ := deps[0].(map[string]any)
	if dep["status"] != "staged" || result["groups_status"] != "skipped" {
		t.Fatalf("staged result: %s", raw)
	}
	conn, _ := e.g.findConnection("pub-stage")
	if len(conn.Deployments) != 1 || conn.Deployments[0].Enabled {
		t.Fatalf("staged deployment must stay disabled: %+v", conn.Deployments)
	}
}

func TestPublishRequiresCurrentRevision(t *testing.T) {
	for _, tc := range []struct {
		name   string
		fields map[string]any
		status int
		kind   string
	}{
		{"stale", map[string]any{"revision": 1}, http.StatusConflict, "conflict"},
		{"zero", map[string]any{"revision": 0}, http.StatusConflict, "conflict"},
		{"missing", map[string]any{}, http.StatusBadRequest, "invalid_request"},
		{"null", map[string]any{"revision": nil}, http.StatusBadRequest, "invalid_request"},
		{"stage without revision", map[string]any{"probe": false}, http.StatusBadRequest, "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalogTestSealKey(t)
			e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
			srv, probes, _ := publishTestUpstream(t, nil)
			createSyncTestConnection(t, e, admin, "pub-revision", srv.URL+"/v1", "test-p1u4-7b29-5", nil, nil)
			// A second administrator changes the groups after the caller reads revision 1.
			conn := mustConnection(t, e, "pub-revision")
			conn.DefaultGroups = []string{"eng"}
			current, err := e.g.saveConnection(conn, false)
			if err != nil {
				t.Fatal(err)
			}

			tc.fields["models"] = []string{"model-a"}
			body, err := json.Marshal(tc.fields)
			if err != nil {
				t.Fatal(err)
			}
			resp := limitsResponse(e, http.MethodPost, "/admin/api/connections/pub-revision/publish", "alice", "", string(body))
			if resp.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Error("publish rejection has no request ID")
			}
			var data map[string]any
			if err := json.Unmarshal(resp.Body.Bytes(), &data); err != nil {
				t.Fatal(err)
			}
			code := resp.Code
			failure, _ := data["error"].(map[string]any)
			if code != tc.status || failure["type"] != tc.kind {
				t.Errorf("publish returned %d %v, want %d %s", code, failure["type"], tc.status, tc.kind)
			}
			if got := mustConnection(t, e, conn.ID); got.Revision != current.Revision || len(got.Deployments) != 0 {
				t.Errorf("publish changed the account to revision %d with %d deployments", got.Revision, len(got.Deployments))
			}
			if n := probes.Load(); n != 0 {
				t.Errorf("publish made %d probes", n)
			}
			if policy := e.g.Access.ModelGroups("model:managed/model-a"); policy.Revision != 0 || len(policy.Groups) != 0 {
				t.Errorf("publish changed grants: %+v", policy)
			}
			if auditCount(t, e, "connection.publish") != 0 || auditCount(t, e, "model.groups.update") != 0 {
				t.Error("publish recorded a write")
			}
		})
	}
}

func TestPublishStaleRevisionAndAdminSurface(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	srv, probes, _ := publishTestUpstream(t, nil)
	createSyncTestConnection(t, e, admin, "pub-guard", srv.URL+"/v1", "test-g8u2-9a47-2", nil, nil)
	const path = "/admin/api/connections/pub-guard/publish"
	if code, _, _ := e.do(http.MethodPost, path, "", e.publishBody("pub-guard", []string{"m"}, nil)); code != http.StatusUnauthorized {
		t.Fatalf("anonymous publish: %d", code)
	}
	if code, _, _ := e.do(http.MethodPost, path, "kb", e.publishBody("pub-guard", []string{"m"}, nil)); code != http.StatusForbidden {
		t.Fatalf("personal key publish: %d", code)
	}
	if code, _, _ := e.doAdminCookie(http.MethodPost, path, member, e.publishBody("pub-guard", []string{"m"}, nil)); code != http.StatusForbidden {
		t.Fatalf("member publish: %d", code)
	}
	code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, e.publishBody("pub-guard", []string{"m"}, map[string]any{"revision": 99}))
	if code != http.StatusConflict || probes.Load() != 0 {
		t.Fatalf("stale revision must refuse before any probe: %d %s", code, raw)
	}
	code, _, raw = e.doAdminCookie(http.MethodPost, path, admin, e.publishBody("pub-guard", nil, nil))
	if code != http.StatusBadRequest {
		t.Fatalf("empty selection: %d %s", code, raw)
	}
	code, _, raw = e.doAdminCookie(http.MethodPost, path, admin, e.publishBody("pub-guard", []string{"m"}, map[string]any{"groups": []string{"no-such-group"}}))
	if code != http.StatusBadRequest {
		t.Fatalf("unknown group: %d %s", code, raw)
	}
}

func TestNativeProtocolCompletionAcrossSuppliers(t *testing.T) {
	catalogTestSealKey(t)
	e, _, _ := newVaultTestEnv(t, t.TempDir(), true)
	for _, tc := range []struct {
		name, provider, base string
		want                 map[string]string
	}{
		{"zhipu-standard", "zhipuai", "https://open.bigmodel.cn/api/paas/v4", map[string]string{"openai-chat": "", "anthropic": "/api/anthropic", "openai-responses": "/api/v1"}},
		{"zhipu-coding", "zhipuai", "https://open.bigmodel.cn/api/coding/paas/v4", map[string]string{"openai-chat": "", "anthropic": "/api/anthropic", "openai-responses": "/api/v1"}},
		{"qwen-beijing", "qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", map[string]string{"openai-chat": "", "anthropic": "/apps/anthropic"}},
		{"qwen-singapore", "qwen", "https://ws-demo.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", map[string]string{"openai-chat": "", "anthropic": "/apps/anthropic"}},
		{"qwen-messages-base", "qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com/apps/anthropic", map[string]string{"openai-chat": "/compatible-mode/v1", "anthropic": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := Connection{ID: "native-" + tc.name, ProviderID: strPtrOrNil(tc.provider), BaseURL: tc.base}
			bases := connectionProtocolBases(conn)
			if len(bases) != len(tc.want) {
				t.Fatalf("bases: %v; want %v", bases, tc.want)
			}
			for protocol, path := range tc.want {
				if bases[protocol] != path {
					t.Fatalf("%s base path = %q; want %q", protocol, bases[protocol], path)
				}
			}
			created, err := e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: "demo-model"}})
			if err != nil || len(created) != len(tc.want) {
				t.Fatalf("expansion: %+v %v", created, err)
			}
			for _, d := range created {
				if d.Enabled || d.PublicModel != "demo-model" || d.UpstreamModel != "demo-model" {
					t.Fatalf("native deployment must stage disabled with the upstream public name: %+v", d)
				}
				if d.BasePath != tc.want[d.Protocol] {
					t.Fatalf("deployment base path: %+v", d)
				}
			}
		})
	}
	t.Run("custom_defaults_to_chat", func(t *testing.T) {
		conn := Connection{ID: "native-custom", ProviderID: strPtrOrNil("custom-relay"), BaseURL: "https://relay.example.test/v1"}
		created, err := e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: "relay-model"}})
		if err != nil || len(created) != 1 || created[0].Protocol != "openai-chat" || created[0].BasePath != "" {
			t.Fatalf("custom expansion: %+v %v", created, err)
		}
	})
	t.Run("custom_follows_the_formats_in_use", func(t *testing.T) {
		conn := Connection{ID: "native-custom", ProviderID: strPtrOrNil("custom-relay"), BaseURL: "https://relay.example.test/v1", Deployments: []Deployment{
			{ID: "off", Protocol: "openai-chat", PublicModel: "a", UpstreamModel: "a"},
			{ID: "on", Protocol: "anthropic", PublicModel: "a", UpstreamModel: "a", BasePath: "/messages", Enabled: true},
		}}
		created, err := e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: "relay-model"}})
		if err != nil || len(created) != 1 || created[0].Protocol != "anthropic" || created[0].BasePath != "/messages" {
			t.Fatalf("custom expansion: %+v %v", created, err)
		}
	})
	t.Run("protocol_filter_and_existing_skip", func(t *testing.T) {
		conn := Connection{ID: "native-filter", ProviderID: strPtrOrNil("zhipuai"), BaseURL: "https://open.bigmodel.cn/api/paas/v4",
			Deployments: []Deployment{{ID: "existing-chat", Protocol: "openai-chat", PublicModel: "glm-5.3", UpstreamModel: "glm-5.3", Enabled: true, Revision: 2}}}
		created, err := e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: "glm-5.3", Protocols: []string{"anthropic"}}})
		if err != nil || len(created) != 1 || created[0].Protocol != "anthropic" {
			t.Fatalf("filtered expansion: %+v %v", created, err)
		}
		created, err = e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: "glm-5.3"}})
		if err != nil || len(created) != 2 {
			t.Fatalf("existing chat deployment must be skipped, missing ones added: %+v %v", created, err)
		}
		if _, err = e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: "glm-5.3", Protocols: []string{"gemini"}}}); err == nil {
			t.Fatal("unsupported protocol must be refused")
		}
	})
}

func TestPublicModelForUpstream(t *testing.T) {
	for _, tc := range []struct{ upstream, want string }{
		{"qwen-plus", "qwen-plus"},
		{"glm-5.3", "glm-5.3"},
		{"anthropic/claude-sonnet-4-6", "anthropic:claude-sonnet-4-6"},
		{"models/gemini-2.5-pro", "models:gemini-2.5-pro"},
	} {
		if got := publicModelForUpstream(tc.upstream); got != tc.want {
			t.Errorf("publicModelForUpstream(%q) = %q; want %q", tc.upstream, got, tc.want)
		}
	}
	long := strings.Repeat("x", 300)
	got := publicModelForUpstream(long)
	if len(got) > 128 || !channelModel.MatchString(got) {
		t.Fatalf("long upstream must bound to a valid identifier: %q", got)
	}
	unicodeID := "模型/测试"
	got = publicModelForUpstream(unicodeID)
	if !channelModel.MatchString(got) {
		t.Fatalf("unicode upstream must sanitize to a valid identifier: %q", got)
	}
}

// TestPublishEnableReconcilesSyncStateVerdicts guards the directory snapshot
// after a batch publish: an enabled model must flip from "new" to "configured"
// in the same audited write, so the overview pending badge and the directory
// row clear without a manual re-sync, while a failed probe stays publishable.
func TestPublishEnableReconcilesSyncStateVerdicts(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"data":[{"id":"model-a"},{"id":"model-b"}]}`)
		case "/v1/chat/completions":
			var request struct{ Model string }
			_ = json.NewDecoder(r.Body).Decode(&request)
			if request.Model == "model-b" {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `{"error":"upstream-marker-sentence"}`)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	createSyncTestConnection(t, e, admin, "pub-snap", srv.URL+"/v1", "test-p1u4-7b29-5", nil, nil)
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/pub-snap", admin, map[string]any{
		"id": "pub-snap", "name": "Sync pub-snap", "base_url": srv.URL + "/v1", "revision": 1,
		"deployments": []any{}, "default_groups": []string{"eng"},
	})
	if code != http.StatusOK {
		t.Fatalf("set default groups: %d %s", code, raw)
	}
	code, _, raw = e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-snap/sync", admin, map[string]any{})
	if code != http.StatusOK {
		t.Fatalf("sync: %d %s", code, raw)
	}
	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/pub-snap/publish", admin,
		e.publishBody("pub-snap", []string{"model-a", "model-b"}, map[string]any{"groups": "inherit"}))
	if code != http.StatusOK {
		t.Fatalf("publish: %d %s", code, raw)
	}
	connView, _ := data["connection"].(map[string]any)
	state, _ := connView["sync_state"].(map[string]any)
	upstream, _ := state["upstream"].([]any)
	statuses := map[string]string{}
	for _, item := range upstream {
		entry, _ := item.(map[string]any)
		statuses[entry["id"].(string)], _ = entry["status"].(string)
	}
	if statuses["model-a"] != "configured" || statuses["model-b"] != "new" {
		t.Fatalf("enabled model must flip to configured, failed probe stays new: %v", statuses)
	}
	conn, _ := e.g.findConnection("pub-snap")
	if conn.SyncState == nil {
		t.Fatalf("persisted snapshot missing after publish")
	}
	persisted := map[string]string{}
	for _, entry := range conn.SyncState.Upstream {
		persisted[entry.ID] = entry.Status
	}
	if persisted["model-a"] != "configured" || persisted["model-b"] != "new" {
		t.Fatalf("persisted snapshot not reconciled: %v", persisted)
	}
	events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		TargetID: "pub-snap", Action: "connection.publish", From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 20,
	})
	if err != nil || len(events) != 2 {
		t.Fatalf("staging and enabling each leave one audit: %+v %v", events, err)
	}
	var enableEv access.AuditEvent
	for _, ev := range events {
		if strings.Contains(ev.Summary, "enabled") {
			enableEv = ev
		}
	}
	if !slices.Contains(enableEv.ChangedFields, "deployments") || !slices.Contains(enableEv.ChangedFields, "sync_state") {
		t.Fatalf("enable audit must record deployments and sync_state: %+v", enableEv.ChangedFields)
	}
}

// A new model accepts text and each other kind that the provider's list or the
// catalog names. Video follows the rule for pictures.
func TestNewModelInputsFollowTheDirectory(t *testing.T) {
	catalogTestSealKey(t)
	e, _, _ := newVaultTestEnv(t, t.TempDir(), true)
	conn := Connection{ID: "native", ProviderID: strPtrOrNil("custom-relay"), BaseURL: "https://relay.example.test/v1"}
	for model, tc := range map[string]struct{ listed, want []string }{
		"text-only":  {[]string{"text"}, []string{"text"}},
		"pictures":   {[]string{"text", "image"}, []string{"text", "image"}},
		"everything": {[]string{"text", "image", "audio", "video", "pdf"}, []string{"text", "image", "video"}},
		"clips":      {[]string{"text", "video"}, []string{"text", "video"}},
		"only-clips": {[]string{"video"}, []string{"text", "video"}},
		"no-inputs":  {nil, nil},
	} {
		if tc.listed != nil {
			e.g.Catalog.SetModels("", catalog.Model{ID: model, Name: model, Modalities: &catalog.Modalities{Input: tc.listed}})
		}
		created, err := e.g.expandNativeDeployments(conn, []modelSelection{{UpstreamModel: model}})
		if err != nil || len(created) != 1 {
			t.Fatalf("%s: %+v %v", model, created, err)
		}
		if got := created[0].InputModalities; !slices.Equal(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Errorf("%s: %v, want %v", model, got, tc.want)
		}
	}
}
