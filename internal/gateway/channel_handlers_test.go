package gateway

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestAdminChannelsOverlayCooldownAndCredentialPaused(t *testing.T) {
	e := setup(t)
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-w3a-overlay-key-0001")
	saved := make(map[string]Channel)
	for _, ch := range []Channel{
		{
			ID: "ch-cool", Name: "Cooling", Protocol: "openai-chat",
			BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			PublicModel: "gpt-4o", UpstreamModel: "gpt-4o", Enabled: true,
		},
		{
			ID: "ch-paused", Name: "Paused", Protocol: "openai-chat",
			BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			PublicModel: "gpt-4o", UpstreamModel: "gpt-4o", Enabled: true,
		},
		{
			ID: "ch-off", Name: "Disabled", Protocol: "openai-chat",
			BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			PublicModel: "gpt-4o", UpstreamModel: "gpt-4o", Enabled: false,
		},
	} {
		out, err := e.g.saveChannel(ch, true)
		if err != nil {
			t.Fatalf("saveChannel %s: %v", ch.ID, err)
		}
		saved[ch.ID] = out
	}

	rs := e.g.router()
	rs.mu.Lock()
	rs.health["ch-cool"] = &healthEntry{
		revision:      saved["ch-cool"].Revision,
		runtimeTag:    e.g.channelRuntimeTag(saved["ch-cool"]),
		state:         HealthCooldown,
		cooldownUntil: now.Add(30 * time.Second),
	}
	rs.health["ch-paused"] = &healthEntry{
		revision:      saved["ch-paused"].Revision,
		runtimeTag:    e.g.channelRuntimeTag(saved["ch-paused"]),
		state:         HealthCredentialPaused,
		cooldownUntil: now.Add(5 * time.Minute),
		reason:        "credential_paused",
	}
	rs.mu.Unlock()

	code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels: %d %s", code, raw)
	}
	var resp struct {
		ChannelStatus map[string]struct {
			State         string `json:"state"`
			Reason        string `json:"reason"`
			CooldownUntil string `json:"cooldown_until"`
		} `json:"channel_status"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode channels: %v", err)
	}
	cool := resp.ChannelStatus["ch-cool"]
	if cool.State != "cooldown" || cool.CooldownUntil != now.Add(30*time.Second).Format(time.RFC3339) {
		t.Fatalf("expected cooldown status with RFC3339 cooldown_until, got %+v", cool)
	}
	paused := resp.ChannelStatus["ch-paused"]
	if paused.State != "failed" || paused.Reason != "credential_paused" {
		t.Fatalf("expected failed/credential_paused status, got %+v", paused)
	}
	off := resp.ChannelStatus["ch-off"]
	if off.State != "disabled" {
		t.Fatalf("expected disabled status, got %+v", off)
	}
}

func TestAdminChannelsAndConnectionsWeightAndRateCard(t *testing.T) {
	e := setup(t)
	code, _, raw := e.do("POST", "/admin/api/connections", "ka", map[string]any{
		"id":       "weighted-conn",
		"name":     "Weighted",
		"base_url": "https://api.openai.com/v1",
		"proxy":    "direct",
		"weight":   3,
		"deployments": []map[string]any{
			{
				"id":             "dep-weighted",
				"name":           "Weighted Dep",
				"protocol":       "openai-chat",
				"public_model":   "gpt-4o",
				"upstream_model": "gpt-4o",
				"weight":         5,
				"rate_card": map[string]any{
					"currency":                   "USD",
					"input_microdollars_per_1m":  250000,
					"output_microdollars_per_1m": 1000000,
				},
			},
			{
				"id":             "dep-default",
				"name":           "Default Dep",
				"protocol":       "openai-chat",
				"public_model":   "gpt-4o-mini",
				"upstream_model": "gpt-4o-mini",
			},
		},
	})
	if code != http.StatusCreated {
		t.Fatalf("create weighted connection failed: %d %s", code, raw)
	}

	listCode, _, listRaw := e.do("GET", "/admin/api/connections", "ka", nil)
	if listCode != http.StatusOK {
		t.Fatalf("list connections failed: %d %s", listCode, listRaw)
	}
	var listResp struct {
		Connections []connectionView `json:"connections"`
	}
	if err := json.Unmarshal([]byte(listRaw), &listResp); err != nil {
		t.Fatalf("decode connections: %v", err)
	}
	if len(listResp.Connections) != 1 || listResp.Connections[0].Weight != 3 {
		t.Fatalf("expected connection weight 3, got %+v", listResp.Connections)
	}
	deps := listResp.Connections[0].Deployments
	if len(deps) != 2 || deps[0].Weight != 5 || deps[1].Weight != 1 {
		t.Fatalf("expected deployment weights [5, 1], got %+v", deps)
	}
	if deps[0].RateCard == nil || deps[0].RateCard.InputMicrodollarsPer1M == nil || *deps[0].RateCard.InputMicrodollarsPer1M != 250000 {
		t.Fatalf("expected saved rate_card, got %+v", deps[0].RateCard)
	}

	// Negative weight or rate_card must fail with 400.
	badCode, _, _ := e.do("POST", "/admin/api/connections", "ka", map[string]any{
		"id":       "bad-weight",
		"name":     "Bad",
		"base_url": "https://api.openai.com/v1",
		"weight":   -1,
		"deployments": []map[string]any{
			{"id": "dep-bad", "name": "Bad", "protocol": "openai-chat", "public_model": "gpt-4o", "upstream_model": "gpt-4o"},
		},
	})
	if badCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for negative weight, got %d", badCode)
	}
}

func TestAdminChannelsModelSummariesGroupsSpeedAndMixedUpstreams(t *testing.T) {
	e := setup(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-model-summary-openai-key-0001")
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENROUTER", "test-model-summary-openrouter-key-0002")

	// 建立两个供应商账号：同一对外模型挂不同供应商模型，另建一个未定价模型。
	createConn := func(payload map[string]any) {
		t.Helper()
		code, _, raw := e.do("POST", "/admin/api/connections", "ka", payload)
		if code != http.StatusCreated {
			t.Fatalf("create connection failed: %d %s", code, raw)
		}
	}
	createConn(map[string]any{
		"id":             "openai-primary",
		"name":           "OpenAI Primary",
		"base_url":       "https://api.openai.com/v1",
		"credential_env": "TOLLARCH_CHANNEL_KEY_OPENAI",
		"proxy":          "direct",
		"deployments": []map[string]any{
			{
				"id":             "dep-gpt-primary",
				"name":           "GPT 5.1 Primary",
				"protocol":       "openai-chat",
				"public_model":   "gpt-5.1",
				"upstream_model": "gpt-5.1",
				"priority":       10,
				"rate_card": map[string]any{
					"currency":                   "USD",
					"input_microdollars_per_1m":  1250000,
					"output_microdollars_per_1m": 10000000,
				},
			},
			{
				"id":             "dep-unpriced",
				"name":           "Custom Unpriced",
				"protocol":       "openai-chat",
				"public_model":   "custom-unpriced",
				"upstream_model": "custom-internal-v1",
				"priority":       0,
			},
		},
	})
	createConn(map[string]any{
		"id":             "openrouter-backup",
		"name":           "OpenRouter Backup",
		"base_url":       "https://openrouter.ai/api/v1",
		"credential_env": "TOLLARCH_CHANNEL_KEY_OPENROUTER",
		"proxy":          "direct",
		"deployments": []map[string]any{
			{
				"id":             "dep-gpt-backup",
				"name":           "GPT 5.1 Backup",
				"protocol":       "openai-chat",
				"public_model":   "gpt-5.1",
				"upstream_model": "openai/gpt-5.1",
				"priority":       1,
			},
		},
	})

	// 启用全部三条路由以便验证供应商列表与状态汇总。
	for _, id := range []string{"dep-gpt-primary", "dep-gpt-backup", "dep-unpriced"} {
		rows := e.g.channels.snapshot()
		var target Channel
		for _, r := range rows {
			if r.ID == id {
				target = r
				break
			}
		}
		target.Enabled = true
		code, _, raw := e.do("PUT", "/admin/api/channels/"+id, "ka", target)
		if code != http.StatusOK {
			t.Fatalf("enable channel %s: %d %s", id, code, raw)
		}
	}

	// 将 gpt-5.1 授权给全部非管理员组，custom-unpriced 仅授权给其中一个组。
	nonAdmin := []string{}
	for _, grp := range e.g.Access.GroupList() {
		if !grp.Admin {
			nonAdmin = append(nonAdmin, grp.Name)
		}
	}
	if len(nonAdmin) == 0 {
		t.Fatalf("expected at least one non-admin group in test fixture")
	}
	setGroups := func(model string, groups []string) {
		t.Helper()
		policy := e.g.Access.ModelGroups("model:managed/" + model)
		code, _, raw := e.do("PUT", "/admin/api/model-access/"+model, "ka", map[string]any{
			"groups":   groups,
			"revision": policy.Revision,
		})
		if code != http.StatusOK {
			t.Fatalf("set model groups %s: %d %s", model, code, raw)
		}
	}
	setGroups("gpt-5.1", nonAdmin)

	// 写入近 30 日流式速度样本与一笔待核对成本记录。
	streamTrue := true
	ttft := int64(400)
	e.g.Ledger.Record(meter.Row{
		Time:       now.Add(-2 * time.Hour),
		RequestID:  "req-speed-1",
		User:       "alice",
		Capability: "model:managed/gpt-5.1",
		Status:     "ok",
		Attempts: []meter.Attempt{
			{
				ID:            "att-1",
				ConnectionID:  "openai-primary",
				DeploymentID:  "dep-gpt-primary",
				Plugin:        "channel-dep-gpt-primary",
				UpstreamModel: "gpt-5.1",
				Protocol:      "openai-chat",
				Status:        "ok",
				HTTPStatus:    200,
				Stream:        &streamTrue,
				FirstByteMS:   &ttft,
				LatencyMS:     1400,
				Dims: []meter.Dim{
					{Dim: "input_tokens", Quantity: 1000, Cost: 0.00125, Currency: "USD"},
					{Dim: "output_tokens", Quantity: 200, Cost: 0.002, Currency: "USD"},
				},
			},
		},
	})
	e.g.Ledger.Record(meter.Row{
		Time:        now.Add(-time.Hour),
		RequestID:   "req-unpriced-1",
		User:        "alice",
		Capability:  "model:managed/custom-unpriced",
		Status:      "ok",
		CostPending: true,
		Attempts: []meter.Attempt{
			{
				ID:            "att-2",
				ConnectionID:  "openai-primary",
				DeploymentID:  "dep-unpriced",
				Plugin:        "channel-dep-unpriced",
				UpstreamModel: "custom-internal-v1",
				Protocol:      "openai-chat",
				Status:        "ok",
				HTTPStatus:    200,
				LatencyMS:     500,
				Dims: []meter.Dim{
					{Dim: "input_tokens", Quantity: 100, PriceStatus: "unknown"},
					{Dim: "output_tokens", Quantity: 50, PriceStatus: "unknown"},
				},
			},
		},
	})

	code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels: %d %s", code, raw)
	}
	var resp struct {
		ChannelStatus  map[string]channelStatusEntry `json:"channel_status"`
		ModelSummaries map[string]adminModelSummary  `json:"model_summaries"`
		RouteStats     map[string]adminRouteStats    `json:"route_stats"`
		Stats30d       adminModelsOverview30d        `json:"stats_30d"`
		Groups         []adminGroupBrief             `json:"groups"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode channels response: %v", err)
	}

	gpt, ok := resp.ModelSummaries["gpt-5.1"]
	if !ok {
		t.Fatalf("missing model_summaries[gpt-5.1]: %+v", resp.ModelSummaries)
	}
	if gpt.Status != "ready" || !gpt.MixedUpstreams || !gpt.AllMembers {
		t.Fatalf("unexpected gpt-5.1 summary flags: %+v", gpt)
	}
	if !slices.Equal(gpt.Providers, []string{"openai", "openrouter"}) {
		t.Fatalf("expected providers [openai openrouter], got %v", gpt.Providers)
	}
	if gpt.Price == nil || gpt.Price.Input == nil || *gpt.Price.Input != 1.25 || gpt.Price.Output == nil || *gpt.Price.Output != 10 {
		t.Fatalf("expected resolved rate_card price 1.25/10, got %+v", gpt.Price)
	}
	if gpt.TTFTP50 == nil || *gpt.TTFTP50 != 400 || gpt.OutputTPSP50 == nil || *gpt.OutputTPSP50 != 200 {
		t.Fatalf("expected speed TTFT=400ms TPS=200, got %+v", gpt.statsSpeed)
	}
	if resp.ChannelStatus["dep-gpt-primary"].ProviderID != "openai" || resp.ChannelStatus["dep-gpt-backup"].ProviderID != "openrouter" {
		t.Fatalf("expected provider_id on channel_status, got %+v", resp.ChannelStatus)
	}
	if rs := resp.RouteStats["dep-gpt-primary"]; rs.Requests == nil || *rs.Requests != 1 || rs.TTFTP50 == nil || *rs.TTFTP50 != 400 {
		t.Fatalf("expected route_stats for dep-gpt-primary, got %+v", rs)
	}
	if rsBackup := resp.RouteStats["dep-gpt-backup"]; rsBackup.Requests == nil || *rsBackup.Requests != 0 {
		t.Fatalf("expected zero-traffic route to have explicit 0 when ledger available, got %+v", rsBackup)
	}

	unpriced, ok := resp.ModelSummaries["custom-unpriced"]
	if !ok {
		t.Fatalf("missing model_summaries[custom-unpriced]")
	}
	if !unpriced.Unpriced || unpriced.Price != nil || unpriced.CapabilitiesKnown || unpriced.TTFTP50 != nil {
		t.Fatalf("unknown price/caps/speed must stay nil/unknown, got %+v", unpriced)
	}
	if !resp.Stats30d.Available || resp.Stats30d.Requests == nil || *resp.Stats30d.Requests != 2 ||
		resp.Stats30d.PendingCostRows == nil || *resp.Stats30d.PendingCostRows != 1 || resp.Stats30d.Cost["USD"] <= 0 {
		t.Fatalf("expected 30d overview to preserve known cost alongside pending rows, got %+v", resp.Stats30d)
	}
}

func TestAdminChannelsLedgerUnavailableAndMidStreamError(t *testing.T) {
	t.Run("nil_ledger", func(t *testing.T) {
		e := setup(t)
		now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-nil-ledger-key-0001")
		if _, err := e.g.saveChannel(Channel{
			ID: "dep-nil", Name: "Primary", Protocol: "openai-chat",
			BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			PublicModel: "gpt-nil", UpstreamModel: "gpt-5.1", Enabled: true,
		}, true); err != nil {
			t.Fatal(err)
		}
		e.g.Ledger = nil

		code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /admin/api/channels: %d %s", code, raw)
		}
		var resp struct {
			ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
			RouteStats     map[string]adminRouteStats   `json:"route_stats"`
			Stats30d       adminModelsOverview30d       `json:"stats_30d"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Stats30d.Available || resp.Stats30d.Requests != nil || resp.Stats30d.Failovers != nil || resp.Stats30d.PendingCostRows != nil {
			t.Fatalf("expected unavailable stats_30d with nil counts, got %+v", resp.Stats30d)
		}
		if m := resp.ModelSummaries["gpt-nil"]; m.Requests30d != nil || m.Failovers30d != nil || m.PendingCostRows30d != nil || m.SuccessRate30d != nil {
			t.Fatalf("expected nil 30d model stats when ledger unavailable, got %+v", m)
		}
		if rs := resp.RouteStats["dep-nil"]; rs.Requests != nil || rs.SuccessRate != nil {
			t.Fatalf("expected nil route stats when ledger unavailable, got %+v", rs)
		}
	})

	t.Run("mid_stream_error_discards_partial_values", func(t *testing.T) {
		e := setup(t)
		now := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
		e.g.SetRouterClock(func() time.Time { return now })
		if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
			t.Fatal(err)
		}
		store := e.g.Access.Store()
		if err := e.g.Ledger.AttachStore(store); err != nil {
			t.Fatal(err)
		}
		t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-mid-err-key-0001")
		if _, err := e.g.saveChannel(Channel{
			ID: "dep-mid", Name: "Primary", Protocol: "openai-chat",
			BaseURL: "https://api.openai.com/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
			PublicModel: "gpt-mid", UpstreamModel: "gpt-5.1", Enabled: true,
		}, true); err != nil {
			t.Fatal(err)
		}
		// VisitAttempts 按时间倒序扫描：较新的正常记录会先进入回调，随后较旧的损坏记录触发错误。
		streamTrue := true
		ttft := int64(320)
		if err := e.g.Ledger.Record(meter.Row{
			Time: now.Add(-time.Minute), RequestID: "req-good-before-err", User: "alice",
			Capability: "model:managed/gpt-mid", Status: "ok",
			Attempts: []meter.Attempt{{
				ID: "att-good", DeploymentID: "dep-mid", Plugin: "channel-dep-mid",
				UpstreamModel: "gpt-5.1", Protocol: "openai-chat", Status: "ok", HTTPStatus: 200,
				Stream: &streamTrue, FirstByteMS: &ttft, LatencyMS: 1320,
				Dims: []meter.Dim{
					{Dim: "input_tokens", Quantity: 1000, Cost: 0.01, Currency: "USD"},
					{Dim: "output_tokens", Quantity: 200, Cost: 0.02, Currency: "USD"},
				},
			}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := e.g.Ledger.Record(meter.Row{
			Time: now.Add(-2 * time.Minute), RequestID: "req-corrupt-after", User: "alice",
			Capability: "model:managed/gpt-mid", Status: "ok",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE ledger_events SET attempts_json = 'NOT_VALID_JSON' WHERE request_id = 'req-corrupt-after'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /admin/api/channels: %d %s", code, raw)
		}
		var resp struct {
			ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
			RouteStats     map[string]adminRouteStats   `json:"route_stats"`
			Stats30d       adminModelsOverview30d       `json:"stats_30d"`
		}
		if err := json.Unmarshal([]byte(raw), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if resp.Stats30d.Available || resp.Stats30d.Requests != nil || len(resp.Stats30d.Cost) != 0 {
			t.Fatalf("mid-stream error must discard partial overview stats, got %+v", resp.Stats30d)
		}
		if m := resp.ModelSummaries["gpt-mid"]; m.Requests30d != nil || m.TTFTP50 != nil || len(m.Cost30d) != 0 {
			t.Fatalf("mid-stream error must discard partial model stats, got %+v", m)
		}
		if rs := resp.RouteStats["dep-mid"]; rs.Requests != nil || rs.TTFTP50 != nil {
			t.Fatalf("mid-stream error must discard partial route stats, got %+v", rs)
		}
	})
}

func TestAdminChannelsFailoverRequestCountingAndNoChargeAttempts(t *testing.T) {
	e := setup(t)
	now := time.Date(2026, 12, 5, 11, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-fo-openai-key-0001")
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENROUTER", "test-fo-or-key-0001")

	if _, err := e.g.saveChannel(Channel{
		ID: "dep-fo-primary", ConnectionID: "conn-openai",
		Name: "OpenAI", Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1",
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI", PublicModel: "gpt-fo", UpstreamModel: "gpt-5.1", Enabled: true, Priority: 10,
	}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.saveChannel(Channel{
		ID: "dep-fo-backup", ConnectionID: "conn-openrouter",
		Name: "OpenRouter", Protocol: "openai-chat", BaseURL: "https://openrouter.ai/api/v1",
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENROUTER", PublicModel: "gpt-fo", UpstreamModel: "openai/gpt-5.1", Enabled: true, Priority: 5,
	}, true); err != nil {
		t.Fatal(err)
	}

	// 请求 1：主路返回 429（明确未计费，无 dims），故障转移至备路返回 200 且已定价。
	if err := e.g.Ledger.Record(meter.Row{
		Time: now.Add(-30 * time.Minute), RequestID: "req-fo-429-ok", User: "alice",
		Capability: "model:managed/gpt-fo", Status: "ok",
		Attempts: []meter.Attempt{
			{
				ID: "att-429", ConnectionID: "conn-openai", DeploymentID: "dep-fo-primary",
				Plugin: "channel-dep-fo-primary", UpstreamModel: "gpt-5.1", Protocol: "openai-chat",
				Status: "error", HTTPStatus: http.StatusTooManyRequests, LatencyMS: 80,
			},
			{
				ID: "att-200", ConnectionID: "conn-openrouter", DeploymentID: "dep-fo-backup",
				Plugin: "channel-dep-fo-backup", UpstreamModel: "openai/gpt-5.1", Protocol: "openai-chat",
				Status: "ok", HTTPStatus: http.StatusOK, LatencyMS: 600,
				Dims: []meter.Dim{
					{Dim: "input_tokens", Quantity: 1000, Cost: 0.002, Currency: "USD"},
					{Dim: "output_tokens", Quantity: 100, Cost: 0.001, Currency: "USD"},
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels: %d %s", code, raw)
	}
	var resp struct {
		ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
		RouteStats     map[string]adminRouteStats   `json:"route_stats"`
		Stats30d       adminModelsOverview30d       `json:"stats_30d"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !resp.Stats30d.Available || resp.Stats30d.Requests == nil || *resp.Stats30d.Requests != 1 {
		t.Fatalf("expected 1 deduplicated request in overview, got %+v", resp.Stats30d)
	}
	if resp.Stats30d.SuccessRate == nil || *resp.Stats30d.SuccessRate != 1.0 {
		t.Fatalf("expected 100%% request success rate after failover recovery, got %+v", resp.Stats30d.SuccessRate)
	}
	if resp.Stats30d.Failovers == nil || *resp.Stats30d.Failovers != 1 {
		t.Fatalf("expected 1 failover, got %+v", resp.Stats30d.Failovers)
	}
	if resp.Stats30d.PendingCostRows == nil || *resp.Stats30d.PendingCostRows != 0 {
		t.Fatalf("429 no-charge attempt must not mark pending cost rows, got %+v", resp.Stats30d.PendingCostRows)
	}
	m := resp.ModelSummaries["gpt-fo"]
	if m.Requests30d == nil || *m.Requests30d != 1 || m.SuccessRate30d == nil || *m.SuccessRate30d != 1.0 ||
		m.Failovers30d == nil || *m.Failovers30d != 1 || m.PendingCostRows30d == nil || *m.PendingCostRows30d != 0 {
		t.Fatalf("expected deduplicated model 30d stats with 0 pending rows, got %+v", m)
	}
	if r1 := resp.RouteStats["dep-fo-primary"]; r1.Requests == nil || *r1.Requests != 1 || r1.SuccessRate == nil || *r1.SuccessRate != 0 {
		t.Fatalf("expected primary route to record 1 failed attempt, got %+v", r1)
	}
	if r2 := resp.RouteStats["dep-fo-backup"]; r2.Requests == nil || *r2.Requests != 1 || r2.SuccessRate == nil || *r2.SuccessRate != 1.0 {
		t.Fatalf("expected backup route to record 1 succeeded attempt, got %+v", r2)
	}

	// 请求 2：主路返回 500 且无 dims（计费不确定），必须保留 pending_cost_rows == 1（INV-03）。
	if err := e.g.Ledger.Record(meter.Row{
		Time: now.Add(-10 * time.Minute), RequestID: "req-500-unknown-cost", User: "alice",
		Capability: "model:managed/gpt-fo", Status: "error",
		Attempts: []meter.Attempt{{
			ID: "att-500", ConnectionID: "conn-openai", DeploymentID: "dep-fo-primary",
			Plugin: "channel-dep-fo-primary", UpstreamModel: "gpt-5.1", Protocol: "openai-chat",
			Status: "error", HTTPStatus: http.StatusInternalServerError, LatencyMS: 300,
		}},
	}); err != nil {
		t.Fatal(err)
	}
	code, _, raw = e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels after 500: %d %s", code, raw)
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode after 500: %v", err)
	}
	if resp.Stats30d.Requests == nil || *resp.Stats30d.Requests != 2 || resp.Stats30d.PendingCostRows == nil || *resp.Stats30d.PendingCostRows != 1 {
		t.Fatalf("500 with empty dims must increment pending_cost_rows to 1, got %+v", resp.Stats30d)
	}
}

func TestAdminChannelsProvidersAddressingRule(t *testing.T) {
	e := setup(t)
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-addr-openai-0001")
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENROUTER", "test-addr-or-0001")
	for _, ch := range []Channel{
		// providerID 稍后与静态插件限定名 "openai/gpt-addr" 冲突，不得出现在 summary.Providers。
		{
			ID: "dep-conflict", ConnectionID: "c1", Name: "Conflict",
			Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1",
			CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI", PublicModel: "gpt-addr", UpstreamModel: "gpt-5.1", Enabled: true,
		},
		// 模拟存量空 providerID 渠道（尽管 BaseURL 可识别为 openai），不得回退用 SupplierID 伪造寻址项。
		{
			ID: "dep-no-pid", Name: "Legacy No ProviderID",
			Protocol: "openai-chat", BaseURL: "https://api.openai.com/v1",
			CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI", PublicModel: "gpt-addr", UpstreamModel: "gpt-5.1", Enabled: true,
		},
		// 有效 providerID 且无冲突，应出现在 summary.Providers。
		{
			ID: "dep-valid", ConnectionID: "c2", Name: "Valid OpenRouter",
			Protocol: "openai-chat", BaseURL: "https://openrouter.ai/api/v1",
			CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENROUTER", PublicModel: "gpt-addr", UpstreamModel: "openai/gpt-5.1", Enabled: true,
		},
	} {
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
	}
	// 清空 dep-no-pid 的 providerID 以覆盖无 providerID 的存量记录场景，同时注册冲突静态插件。
	e.g.channels.mu.Lock()
	for i := range e.g.channels.rows {
		if e.g.channels.rows[i].ID == "dep-no-pid" {
			e.g.channels.rows[i].providerID = ""
		}
	}
	e.g.channels.mu.Unlock()
	e.g.SetPlugins([]*manifest.Manifest{{
		ID:       "static-openai-conflict",
		Kind:     manifest.KindModel,
		Catalog:  &manifest.Catalog{Provider: "openai"},
		Models:   []string{"gpt-addr"},
		Upstream: manifest.Upstream{Protocol: "mock"},
	}})

	code, _, raw := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels: %d %s", code, raw)
	}
	var resp struct {
		ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
	}
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	got := resp.ModelSummaries["gpt-addr"].Providers
	if !slices.Equal(got, []string{"openrouter"}) {
		t.Fatalf("expected only routable non-conflicting provider [openrouter], got %v", got)
	}
}

func TestAdminChannelsSelfhostIdentityMatrix(t *testing.T) {
	cfg := &config.Config{
		Profile:   "selfhost",
		PublicURL: "http://example.test",
		Groups: map[string]config.Group{
			"admins":  {Admin: true, Allow: []string{"*"}},
			"members": {Allow: []string{"model:*"}},
		},
		Users: map[string]config.User{
			"admin-u":  {Groups: []string{"admins"}},
			"member-u": {Groups: []string{"members"}},
		},
		Keys: []config.Key{
			{Key: "admin-personal-key", User: "admin-u"},
			{Key: "member-personal-key", User: "member-u"},
		},
	}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	if err := g.Access.UseStore(""); err != nil {
		t.Fatal(err)
	}
	mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://example.test"})
	if err != nil {
		t.Fatal(err)
	}
	g.Auth = mgr
	cookieFor := func(user string) *http.Cookie {
		w := httptest.NewRecorder()
		setSession(g, w, user, time.Hour)
		return w.Result().Cookies()[0]
	}
	adminCookie := cookieFor("admin-u")
	memberCookie := cookieFor("member-u")
	h := g.Handler()

	cases := []struct {
		name   string
		cookie *http.Cookie
		bearer string
		want   int
	}{
		{name: "anonymous", want: http.StatusUnauthorized},
		{name: "member_session", cookie: memberCookie, want: http.StatusForbidden},
		{name: "member_key", bearer: "member-personal-key", want: http.StatusForbidden},
		{name: "admin_key", bearer: "admin-personal-key", want: http.StatusForbidden},
		{name: "admin_session", cookie: adminCookie, want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/admin/api/channels", nil)
			if tc.cookie != nil {
				r.AddCookie(tc.cookie)
			}
			if tc.bearer != "" {
				r.Header.Set("Authorization", "Bearer "+tc.bearer)
			}
			h.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("%s: got %d, want %d (body: %s)", tc.name, w.Code, tc.want, w.Body.String())
			}
			// The shell follows the same decision as this real admin endpoint.
			// Self-hosted installations forbid all bearer credentials here.
			r = r.Clone(t.Context())
			r.URL.Path = "/portal/api/me"
			r.RequestURI = r.URL.Path
			me := httptest.NewRecorder()
			h.ServeHTTP(me, r)
			if tc.want == http.StatusUnauthorized {
				if me.Code != http.StatusUnauthorized {
					t.Fatalf("anonymous me status %d", me.Code)
				}
				return
			}
			if tc.bearer != "" {
				if me.Code != http.StatusForbidden {
					t.Fatalf("selfhost bearer status %d", me.Code)
				}
				return
			}
			checkPortalAdmin(t, me, tc.want == http.StatusOK)
		})
	}
}

func checkPortalAdmin(t *testing.T, me *httptest.ResponseRecorder, want bool) {
	t.Helper()
	var session struct {
		CanAdminister *bool `json:"can_administer"`
	}
	if me.Code != http.StatusOK || json.Unmarshal(me.Body.Bytes(), &session) != nil || session.CanAdminister == nil || *session.CanAdminister != want {
		t.Fatalf("me authorization disagrees with administrator route, status %d", me.Code)
	}
}

func TestPortalRoleForPersonalCredentials(t *testing.T) {
	e := limitsFixture(t)
	key, _, err := e.g.Access.CreateKey("alice", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	checkPortalAdmin(t, limitsResponse(e, "GET", "/portal/api/me", "", "ka", ""), true)
	me := limitsResponse(e, "GET", "/portal/api/me", "", key, "")
	checkPortalAdmin(t, me, false)
	var out struct {
		Principal struct {
			Admin bool `json:"admin"`
		} `json:"principal"`
	}
	if json.Unmarshal(me.Body.Bytes(), &out) != nil || !out.Principal.Admin {
		t.Fatal("personal key lost its underlying role")
	}
	limitsRequest(t, e, "GET", "/admin/api/channels", "", key, "", http.StatusForbidden)
}
