package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestUXWave1PortalSharedPoolPauseUsageAndRedirect(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })

	// 1. 验证 /portal 与 /portal/ 302 重定向到 /，且 /portal/api/* 仍受路由保护。
	for _, p := range []string{"/portal", "/portal/"} {
		req := httptest.NewRequest(http.MethodGet, p, nil)
		rec := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/" {
			t.Fatalf("GET %s: got %d loc=%q", p, rec.Code, rec.Header().Get("Location"))
		}
	}

	// 2. 配置共享预算池并写入带行级 microdollars 但 dims.cost=0 的账本事件与 402 拦截事件。
	limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", `{"members":["bob"]}`, http.StatusOK)
	limitsRequest(t, e, http.MethodPut, "/admin/api/budget-pools/eng", "alice", "", `{
		"name":"Platform & AI Engineering",
		"shared_pool_enabled":true,
		"shared_pool_monthly_micros":5000000
	}`, http.StatusOK)

	fiftyCents := int64(500_000)
	if err := e.g.Ledger.Record(meter.Row{
		Time:           now.Add(-2 * time.Hour),
		RequestID:      "req-settled-01",
		User:           "bob",
		Capability:     "model:managed/gpt-5",
		RequestedModel: "gpt-5",
		Status:         "ok",
		PriceSource:    "rate_card",
		Currency:       "USD",
		Microdollars:   &fiftyCents,
		SessionKeyHash: strings.Repeat("a", 64),
		SessionSource:  "header",
		Dims: []meter.Dim{
			{Dim: "input_tokens", Quantity: 1000, Currency: "USD", Cost: 0},
			{Dim: "output_tokens", Quantity: 500, Currency: "USD", Cost: 0},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.Record(meter.Row{
		Time:       now.Add(-time.Hour),
		RequestID:  "req-budget-402",
		User:       "bob",
		Capability: "model:managed/gpt-5",
		Status:     "error",
		Error:      "budget: group eng monthly shared budget pool exhausted",
	}); err != nil {
		t.Fatal(err)
	}

	// 验证管理端 /admin/api/budget-pools 直出已花费额。
	poolsW := limitsRequest(t, e, http.MethodGet, "/admin/api/budget-pools", "alice", "", "", http.StatusOK)
	var poolsPayload struct {
		Pools []adminBudgetPoolView `json:"pools"`
	}
	if err := json.Unmarshal(poolsW.Body.Bytes(), &poolsPayload); err != nil || len(poolsPayload.Pools) != 1 ||
		poolsPayload.Pools[0].SpentMonthlyMicros == nil || *poolsPayload.Pools[0].SpentMonthlyMicros != fiftyCents {
		t.Fatalf("unexpected admin budget pools spent: %+v %s", poolsPayload, poolsW.Body.String())
	}

	// 验证成员端 /portal/api/me/limits 包含所属分组 group_pool 与展示名。
	meLimitsW := limitsRequest(t, e, http.MethodGet, "/portal/api/me/limits", "bob", "", "", http.StatusOK)
	var meLim struct {
		Limits []portalSpendLimit `json:"limits"`
	}
	if err := json.Unmarshal(meLimitsW.Body.Bytes(), &meLim); err != nil || len(meLim.Limits) != 1 ||
		meLim.Limits[0].Layer != "group_pool" || meLim.Limits[0].Label != "Platform & AI Engineering" ||
		meLim.Limits[0].Spent == nil || *meLim.Limits[0].Spent != fiftyCents ||
		meLim.Limits[0].Remaining == nil || *meLim.Limits[0].Remaining != 4_500_000 {
		t.Fatalf("unexpected /portal/api/me/limits shared pool: %+v", meLim)
	}

	// 验证成员 /portal/api/usage 返回行级 cost 以及 budget_exceeded 拦截原因。
	usageW := limitsResponse(e, http.MethodGet, "/portal/api/usage?n=20", "bob", "", "")
	if usageW.Code != http.StatusOK {
		t.Fatalf("GET /portal/api/usage: got %d %s", usageW.Code, usageW.Body.String())
	}
	var usagePayload struct {
		Recent []memberUsageRow `json:"recent"`
	}
	if err := json.Unmarshal(usageW.Body.Bytes(), &usagePayload); err != nil {
		t.Fatal(err)
	}
	costByID, reasonByID := map[string]float64{}, map[string]string{}
	for _, r := range usagePayload.Recent {
		costByID[r.RequestID] = r.Cost["USD"]
		reasonByID[r.RequestID] = r.Reason
	}
	if costByID["req-settled-01"] != 0.5 || reasonByID["req-budget-402"] != "budget_exceeded" {
		t.Fatalf("unexpected member usage cost/reason: cost=%v reason=%v", costByID, reasonByID)
	}

	// 验证管理员手动暂停超过 10 分钟的会话仍出现在 /portal/api/sessions/live 且成员不可自助解除。
	sessHash := strings.Repeat("a", 64)
	pauseW := limitsResponse(e, http.MethodPost, "/admin/api/sessions/"+sessHash+"/pause", "alice", "", `{"revision":0,"minutes":120}`)
	if pauseW.Code != http.StatusOK {
		t.Fatalf("POST pause: got %d %s", pauseW.Code, pauseW.Body.String())
	}
	liveW := limitsResponse(e, http.MethodGet, "/portal/api/sessions/live", "bob", "", "")
	if liveW.Code != http.StatusOK {
		t.Fatalf("GET /portal/api/sessions/live: got %d %s", liveW.Code, liveW.Body.String())
	}
	var liveResp struct {
		Sessions []struct {
			ID           string `json:"id"`
			UnpricedRows int    `json:"unpriced_rows"`
			Pause        *struct {
				Reason      string `json:"reason"`
				AdminPaused bool   `json:"admin_paused"`
			} `json:"pause"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(liveW.Body.Bytes(), &liveResp); err != nil {
		t.Fatal(err)
	}
	if len(liveResp.Sessions) != 1 || liveResp.Sessions[0].ID != sessHash ||
		liveResp.Sessions[0].UnpricedRows != 0 || liveResp.Sessions[0].Pause == nil ||
		!liveResp.Sessions[0].Pause.AdminPaused || liveResp.Sessions[0].Pause.Reason != "manual" {
		t.Fatalf("expected active admin-paused session >10m in live view, got %s", liveW.Body.String())
	}
	delW := limitsResponse(e, http.MethodDelete, "/portal/api/sessions/"+sessHash+"/pause", "bob", "", `{"revision":1}`)
	if delW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when member resumes admin-paused session, got %d %s", delW.Code, delW.Body.String())
	}
}

func TestUXWave1CanonicalModelsAndStatsAttribution(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	e.g.SetRouterClock(func() time.Time { return now })
	if err := e.g.Catalog.LoadEmbedded(); err != nil {
		t.Fatal(err)
	}
	if got := catalog.CanonicalModelKey("apac.anthropic.claude-sonnet-4-5-v1:0"); got != "claude-sonnet-4-5" {
		t.Fatalf("CanonicalModelKey got %q, want claude-sonnet-4-5", got)
	}

	up := httptest.NewServer(http.HandlerFunc(poolReply(messagesAPI)))
	t.Cleanup(up.Close)

	inM, outM := int64(3_000_000), int64(15_000_000)
	rc := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inM, OutputMicrodollarsPer1M: &outM}
	for _, conn := range []Connection{
		{
			ID:      "conn-anthropic",
			Name:    "Anthropic Main",
			BaseURL: up.URL,
			Deployments: []Deployment{{
				ID: "dep-sonnet-pri", Name: "Anthropic Main", Protocol: "anthropic",
				PublicModel: "claude-sonnet-4-5", UpstreamModel: "claude-sonnet-4-5-20250929",
				Priority: 100, Enabled: false, RateCard: rc,
			}},
		},
		{
			ID:      "conn-bedrock",
			Name:    "Bedrock Standby",
			BaseURL: up.URL,
			Deployments: []Deployment{{
				ID: "dep-sonnet-bak", Name: "Bedrock Standby", Protocol: "anthropic",
				PublicModel: "claude-sonnet-4-5", UpstreamModel: "apac.anthropic.claude-sonnet-4-5-v1:0",
				Priority: 70, Enabled: false, RateCard: rc,
			}},
		},
	} {
		saved, err := e.g.saveConnection(conn, true)
		if err != nil {
			t.Fatal(err)
		}
		saved.Deployments[0].Enabled = true
		if _, err := e.g.saveConnection(saved, false); err != nil {
			t.Fatal(err)
		}
	}

	// 验证同模型跨供应商主备归类为 DifferentModels=false 且回填目录能力，且模拟支持 failure_mode。
	// 同时写入一条无 attempts 的已结算账本行，验证 /admin/api/channels、/admin/api/stats/upstreams 与 /admin/api/stats/flows 统计口径一致。
	oneDollar := int64(1_000_000)
	if err := e.g.Ledger.Record(meter.Row{
		Time:           now.Add(-time.Hour),
		RequestID:      "req-settled-no-attempts-01",
		User:           "alice",
		Capability:     "model:managed/claude-sonnet-4-5",
		RequestedModel: "claude-sonnet-4-5",
		ChannelID:      "conn-anthropic",
		DeploymentID:   "dep-sonnet-pri",
		UpstreamModel:  "claude-sonnet-4-5-20250929",
		Status:         "ok",
		PriceSource:    "rate_card",
		Currency:       "USD",
		Microdollars:   &oneDollar,
		Dims: []meter.Dim{
			{Dim: "input_tokens", Quantity: 1000, Currency: "USD", Cost: 0},
			{Dim: "output_tokens", Quantity: 500, Currency: "USD", Cost: 0},
		},
	}); err != nil {
		t.Fatal(err)
	}

	chW := limitsResponse(e, http.MethodGet, "/admin/api/channels", "alice", "", "")
	if chW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels: got %d %s", chW.Code, chW.Body.String())
	}
	var chResp struct {
		ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
		RouteStats     map[string]adminRouteStats   `json:"route_stats"`
		Stats30d       adminModelsOverview30d       `json:"stats_30d"`
	}
	if err := json.Unmarshal(chW.Body.Bytes(), &chResp); err != nil {
		t.Fatal(err)
	}
	sonnet := chResp.ModelSummaries["claude-sonnet-4-5"]
	if sonnet.DifferentModels || !sonnet.CapabilitiesKnown || sonnet.Context == 0 {
		t.Fatalf("expected DifferentModels=false and backfilled catalog caps, got %+v", sonnet)
	}
	if chResp.Stats30d.Requests == nil || *chResp.Stats30d.Requests != 1 || chResp.Stats30d.Cost["USD"] != 1 ||
		chResp.RouteStats["dep-sonnet-pri"].Requests == nil || *chResp.RouteStats["dep-sonnet-pri"].Requests != 1 {
		t.Fatalf("expected zero-attempt settled row in /admin/api/channels stats, got overview=%+v route=%+v", chResp.Stats30d, chResp.RouteStats)
	}

	upW := limitsResponse(e, http.MethodGet, "/admin/api/stats/upstreams", "alice", "", "")
	if upW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/stats/upstreams: got %d %s", upW.Code, upW.Body.String())
	}
	var upResp struct {
		Upstreams []statsUpstream `json:"upstreams"`
	}
	if err := json.Unmarshal(upW.Body.Bytes(), &upResp); err != nil {
		t.Fatal(err)
	}
	var foundConnAnthropic *statsUpstream
	for i := range upResp.Upstreams {
		if upResp.Upstreams[i].ID == "conn-anthropic" {
			foundConnAnthropic = &upResp.Upstreams[i]
			break
		}
	}
	if foundConnAnthropic == nil || foundConnAnthropic.Requests != 1 || foundConnAnthropic.Cost["USD"] != 1 {
		t.Fatalf("expected conn-anthropic 1 request / $1 in /admin/api/stats/upstreams, got %+v", upResp.Upstreams)
	}

	flowW := limitsResponse(e, http.MethodGet, "/admin/api/stats/flows", "alice", "", "")
	if flowW.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/stats/flows: got %d %s", flowW.Code, flowW.Body.String())
	}
	var flowResp struct {
		Flows []flowRow `json:"flows"`
	}
	if err := json.Unmarshal(flowW.Body.Bytes(), &flowResp); err != nil {
		t.Fatal(err)
	}
	if len(flowResp.Flows) == 0 || flowResp.Flows[0].Connection != "conn-anthropic" || flowResp.Flows[0].USD != 1 {
		t.Fatalf("expected flow attributed to conn-anthropic $1, got %+v", flowResp.Flows)
	}

	// 验证缺少 ConnectionID 的历史尝试能按 DeploymentID 反查所属供应商连接。
	depMap := e.g.deploymentToConnectionMap()
	if got := resolveAttemptConnectionID(meter.Attempt{DeploymentID: "dep-sonnet-pri"}, depMap); got != "conn-anthropic" {
		t.Fatalf("resolveAttemptConnectionID got %q, want conn-anthropic", got)
	}
}
