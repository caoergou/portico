package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestPublicDemoBoundsGuardrailCustomPatterns(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	e.g.PublicDemo = &PublicDemo{}

	putBody := func(patterns []string) string {
		b, _ := json.Marshal(map[string]any{
			"action":          "redact_restore",
			"enable_secrets":  true,
			"custom_patterns": patterns,
		})
		return string(b)
	}
	dryRunBody := func(patterns []string) string {
		b, _ := json.Marshal(map[string]any{
			"text": "sample text",
			"policy": map[string]any{
				"action":          "redact_restore",
				"enable_secrets":  true,
				"custom_patterns": patterns,
			},
		})
		return string(b)
	}

	// 超过 20 条自定义规则应被拒绝。
	tooMany := make([]string, 21)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("TOK_%d_[0-9]+", i)
	}
	limitsRequest(t, e, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody(tooMany), http.StatusBadRequest)
	limitsRequest(t, e, http.MethodPost, "/admin/api/guardrails/dry-run", "alice", "", dryRunBody(tooMany), http.StatusBadRequest)

	// 单条规则超过 256 字符应被拒绝。
	tooLong := []string{"KEY_" + strings.Repeat("a", 253)}
	limitsRequest(t, e, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody(tooLong), http.StatusBadRequest)
	limitsRequest(t, e, http.MethodPost, "/admin/api/guardrails/dry-run", "alice", "", dryRunBody(tooLong), http.StatusBadRequest)

	// 嵌套重复量词（含会放大 NFA 的重复嵌套）应被拒绝。
	for _, nested := range []string{"(a+)+", "(a{50}){50}", "((a{10}){10}){10}"} {
		limitsRequest(t, e, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody([]string{nested}), http.StatusBadRequest)
		limitsRequest(t, e, http.MethodPost, "/admin/api/guardrails/dry-run", "alice", "", dryRunBody([]string{nested}), http.StatusBadRequest)
	}

	// 合法的 20 条规则（单条 <= 256 字符、无嵌套重复）应允许保存与试跑。
	okPatterns := make([]string, 20)
	for i := range okPatterns {
		okPatterns[i] = fmt.Sprintf("DEMO_%d_[A-Z0-9]{8,16}", i)
	}
	limitsRequest(t, e, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody(okPatterns), http.StatusOK)
	limitsRequest(t, e, http.MethodPost, "/admin/api/guardrails/dry-run", "alice", "", dryRunBody(okPatterns), http.StatusOK)

	// 非公开演示环境保持原行为，不额外拦截上述规则。
	normal := setup(t)
	statsSession(t, normal)
	limitsRequest(t, normal, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody(tooMany), http.StatusOK)
	limitsRequest(t, normal, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody(tooLong), http.StatusOK)
	limitsRequest(t, normal, http.MethodPut, "/admin/api/guardrails", "alice", "", putBody([]string{"(a+)+"}), http.StatusOK)
}
func TestPublicDemoCapsProvidersAndModels(t *testing.T) {
	g := connectionTestGateway(t)
	g.PublicDemo = &PublicDemo{}

	for i := range publicDemoMaxProviders {
		id := fmt.Sprintf("prov-%d", i)
		if _, err := g.saveConnection(Connection{
			ID:      id,
			Name:    id,
			BaseURL: "https://api.example.test/v1",
			Proxy:   "direct",
		}, true); err != nil {
			t.Fatalf("provider %d: %v", i, err)
		}
	}
	if _, err := g.saveConnection(Connection{
		ID:      "prov-overflow",
		Name:    "Overflow",
		BaseURL: "https://api.example.test/v1",
		Proxy:   "direct",
	}, true); err == nil {
		t.Error("expected 11th provider to be refused in public demo")
	}

	conns := g.listConnections()
	target := conns[0]
	for i := range publicDemoMaxModels {
		target.Deployments = append(target.Deployments, Deployment{
			ID:            fmt.Sprintf("dep-%02d", i),
			Name:          fmt.Sprintf("Model %02d", i),
			Protocol:      "openai-chat",
			PublicModel:   fmt.Sprintf("m-%02d", i),
			UpstreamModel: fmt.Sprintf("u-%02d", i),
			Enabled:       false,
		})
	}
	saved, err := g.saveConnection(target, false)
	if err != nil {
		t.Fatalf("save %d models: %v", publicDemoMaxModels, err)
	}
	saved.Deployments = append(saved.Deployments, Deployment{
		ID:            "dep-overflow",
		Name:          "Overflow",
		Protocol:      "openai-chat",
		PublicModel:   "m-overflow",
		UpstreamModel: "u-overflow",
		Enabled:       false,
	})
	if _, err := g.saveConnection(saved, false); err == nil {
		t.Error("expected 41st model to be refused in public demo")
	}

	normal := connectionTestGateway(t)
	for i := range publicDemoMaxProviders + 2 {
		id := fmt.Sprintf("normal-prov-%d", i)
		if _, err := normal.saveConnection(Connection{
			ID:      id,
			Name:    id,
			BaseURL: "https://api.example.test/v1",
			Proxy:   "direct",
		}, true); err != nil {
			t.Fatalf("normal provider %d failed: %v", i, err)
		}
	}
}
