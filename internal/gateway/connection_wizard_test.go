package gateway

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestWizardModelsStageNativeDeployments(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	body := map[string]any{
		"id": "wizard-zhipu", "name": "Wizard Zhipu", "provider": "zhipuai",
		"base_url": "https://open.bigmodel.cn/api/paas/v4", "proxy": "direct",
		"api_key": "test-w1z4-7b29-5",
		"models": []any{
			"glm-4.6",
			map[string]any{"upstream_model": "glm-4-air", "protocols": []string{"anthropic"}},
		},
	}
	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, body)
	if code != http.StatusCreated {
		t.Fatalf("wizard create: %d %s", code, raw)
	}
	if strings.Contains(raw, "test-w1z4-7b29-5") {
		t.Fatal("wizard response leaked the plaintext credential")
	}
	deps, _ := data["deployments"].([]any)
	if len(deps) != 4 {
		t.Fatalf("expected 3 native deployments for glm-4.6 plus 1 filtered: %s", raw)
	}
	protocols := map[string]bool{}
	for _, rawDep := range deps {
		d := rawDep.(map[string]any)
		if d["enabled"] != false || d["revision"] != 1.0 {
			t.Fatalf("wizard deployments must stage disabled at revision 1: %v", d)
		}
		if d["public_model"] != d["upstream_model"] {
			t.Fatalf("wizard public name must mirror the upstream id: %v", d)
		}
		protocols[d["upstream_model"].(string)+"\x00"+d["protocol"].(string)] = true
	}
	for _, want := range []string{"glm-4.6\x00openai-chat", "glm-4.6\x00anthropic", "glm-4.6\x00openai-responses", "glm-4-air\x00anthropic"} {
		if !protocols[want] {
			t.Fatalf("missing staged deployment %q", want)
		}
	}
	events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		TargetID: "wizard-zhipu", Action: "connection.create",
		From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 10,
	})
	if err != nil || len(events) != 1 {
		t.Fatalf("wizard create must write exactly one audit: %v %v", events, err)
	}

	for label, bad := range map[string]map[string]any{
		"models_and_deployments": {
			"id": "wizard-both", "name": "Both", "provider": "custom-relay",
			"base_url": "https://relay.example.test/v1", "proxy": "direct",
			"models": []any{"m"},
			"deployments": []any{map[string]any{
				"id": "wizard-both-dep", "name": "Explicit", "protocol": "openai-chat",
				"public_model": "m", "upstream_model": "m", "enabled": false,
			}},
		},
		"unsupported_protocol": {
			"id": "wizard-badproto", "name": "Bad proto", "provider": "zhipuai",
			"base_url": "https://open.bigmodel.cn/api/paas/v4", "proxy": "direct",
			"models": []any{map[string]any{"upstream_model": "glm-4.6", "protocols": []string{"gemini"}}},
		},
		"blank_model": {
			"id": "wizard-blank", "name": "Blank", "provider": "custom-relay",
			"base_url": "https://relay.example.test/v1", "proxy": "direct",
			"models": []any{"  "},
		},
	} {
		t.Run(label, func(t *testing.T) {
			if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, bad); code != http.StatusBadRequest {
				t.Fatalf("%s: %d %s", label, code, raw)
			}
		})
	}

	update := map[string]any{
		"id": "wizard-zhipu", "name": "Wizard Zhipu", "provider": "zhipuai",
		"base_url": "https://open.bigmodel.cn/api/paas/v4", "proxy": "direct",
		"revision": 1, "deployments": deps, "models": []any{"glm-4.7"},
	}
	if code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/connections/wizard-zhipu", admin, update); code != http.StatusBadRequest {
		t.Fatalf("models on update must be refused: %d %s", code, raw)
	}
}

func TestLegacyChannelCreateAttachesToMatchingAccount(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	createSyncTestConnection(t, e, admin, "att-relay", "https://relay.example.test/v1", "test-9x4k-2m77-q", nil, nil)

	channelBody := map[string]any{
		"id": "extra-route", "name": "Extra route", "protocol": "openai-chat",
		"base_url": "https://relay.example.test/v1", "proxy": "direct",
		"public_model": "extra-model", "upstream_model": "extra-up", "enabled": false,
	}
	code, data, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels", admin, channelBody)
	if code != http.StatusCreated {
		t.Fatalf("legacy create: %d %s", code, raw)
	}
	if data["revision"] != 1.0 {
		t.Fatalf("attached channel view: %s", raw)
	}
	if data["has_secret"] != true || strings.Contains(raw, "test-9x4k-2m77-q") {
		t.Fatalf("attached channel must inherit the sealed secret without leaking it: %s", raw)
	}

	code, list, raw := e.doAdminCookie(http.MethodGet, "/admin/api/connections", admin, nil)
	if code != http.StatusOK {
		t.Fatalf("list connections: %d %s", code, raw)
	}
	conns, _ := list["connections"].([]any)
	if len(conns) != 1 {
		t.Fatalf("attachment must not create a second account: %s", raw)
	}
	conn := conns[0].(map[string]any)
	if conn["revision"] != 2.0 {
		t.Fatalf("account revision must bump on attachment: %v", conn["revision"])
	}
	deps, _ := conn["deployments"].([]any)
	if len(deps) != 1 || deps[0].(map[string]any)["id"] != "extra-route" {
		t.Fatalf("deployment must live on the matching account: %v", conn["deployments"])
	}

	events, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		TargetID: "extra-route", Action: "channel.create",
		From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 10,
	})
	if err != nil || len(events) != 1 || !strings.Contains(events[0].Summary, "connection=att-relay") {
		t.Fatalf("attachment must write exactly one channel.create audit on the account: %v %v", events, err)
	}
	rotations, err := e.g.Access.SQLiteStore().QueryAuditEvents(context.Background(), access.AuditQuery{
		From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour), Limit: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range rotations {
		if strings.Contains(ev.Action, "rotate") || strings.Contains(ev.Action, "reseal") {
			t.Fatalf("attachment must not rotate or reseal: %+v", ev)
		}
	}

	withKey := map[string]any{
		"id": "keyed-route", "name": "Keyed route", "protocol": "openai-chat",
		"base_url": "https://relay.example.test/v1", "proxy": "direct",
		"public_model": "keyed-model", "upstream_model": "keyed-up", "enabled": false,
		"api_key": "test-5t8w-1n33-z",
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels", admin, withKey); code != http.StatusCreated {
		t.Fatalf("explicit key create: %d %s", code, raw)
	}
	otherBase := map[string]any{
		"id": "other-route", "name": "Other route", "protocol": "openai-chat",
		"base_url": "https://other.example.test/v1", "proxy": "direct",
		"public_model": "other-model", "upstream_model": "other-up", "enabled": false,
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/channels", admin, otherBase); code != http.StatusCreated {
		t.Fatalf("different base create: %d %s", code, raw)
	}
	code, list, raw = e.doAdminCookie(http.MethodGet, "/admin/api/connections", admin, nil)
	if code != http.StatusOK {
		t.Fatalf("list after negatives: %d %s", code, raw)
	}
	conns, _ = list["connections"].([]any)
	if len(conns) != 3 {
		t.Fatalf("explicit key or different base must keep the legacy separate-account path: %s", raw)
	}
}
