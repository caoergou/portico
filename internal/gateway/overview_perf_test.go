package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

// countingLedgerStore 包装 SQLiteStore，用于精确统计单次请求触发的账本窗口扫描次数。
type countingLedgerStore struct {
	*access.SQLiteStore
	requestEventScans atomic.Int64
	statsRowScans     atomic.Int64
	attemptRowScans   atomic.Int64
	readDBScans       atomic.Int64
	withTxScans       atomic.Int64
	failedSinceChecks atomic.Int64
}

func (c *countingLedgerStore) reset() {
	c.requestEventScans.Store(0)
	c.statsRowScans.Store(0)
	c.attemptRowScans.Store(0)
	c.readDBScans.Store(0)
	c.withTxScans.Store(0)
	c.failedSinceChecks.Store(0)
}

func (c *countingLedgerStore) totalWindowScans() int64 {
	return c.requestEventScans.Load() + c.statsRowScans.Load() + c.attemptRowScans.Load() + c.readDBScans.Load() + c.withTxScans.Load()
}

func (c *countingLedgerStore) RequestEventRows(ctx context.Context, from, through time.Time) (*sql.Rows, error) {
	c.requestEventScans.Add(1)
	return c.SQLiteStore.RequestEventRows(ctx, from, through)
}

func (c *countingLedgerStore) VisitStatsRows(
	ctx context.Context,
	from, to time.Time,
	visit func(rawTime, requestID, capability, channelID, deploymentID, plugin, upstreamModel, status string, micro *int64, currency, priceSource string, costPending bool, errorCode string, rawAttempts []byte) error,
) error {
	c.statsRowScans.Add(1)
	return c.SQLiteStore.VisitStatsRows(ctx, from, to, visit)
}

func (c *countingLedgerStore) VisitAttemptRows(ctx context.Context, from, to time.Time, visit func(string, string, []byte) error) error {
	c.attemptRowScans.Add(1)
	return c.SQLiteStore.VisitAttemptRows(ctx, from, to, visit)
}

func (c *countingLedgerStore) ReadDB() *sql.DB {
	c.readDBScans.Add(1)
	return c.SQLiteStore.ReadDB()
}

func (c *countingLedgerStore) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	c.withTxScans.Add(1)
	return c.SQLiteStore.WithTx(ctx, fn)
}

func (c *countingLedgerStore) FailedSince(ctx context.Context, since time.Time, codes ...string) (bool, error) {
	c.failedSinceChecks.Add(1)
	return c.SQLiteStore.FailedSince(ctx, since, codes...)
}

func TestOverviewStatusSecurityMatrixAndNoSecrets(t *testing.T) {
	t.Setenv(seal.EnvSealKey, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x42}, 32)))

	g, router, adminCookie, memberCookie := newSelfhostSecurityEnv(t, "https://portal.example.test")
	defer g.Access.Close()

	// 写入一个带真实加密密钥标记的供应商账号，验证 /admin/api/overview/status 永不泄漏密钥内容。
	const secretMarker = "sk-overview-secret-marker-9999"
	saveTestConnection(t, g, Connection{
		ID:      "conn-sec",
		Name:    "Security Vendor",
		BaseURL: "https://api.openai.com/v1",
		Deployments: []Deployment{{
			ID:            "dep-sec-1",
			Name:          "Primary",
			Protocol:      "openai-chat",
			PublicModel:   "gpt-sec",
			UpstreamModel: "gpt-4o",
			Enabled:       true,
		}},
	}, secretUpdate{apiKey: ptrString(secretMarker)})

	// 签发管理员与普通成员的个人密钥，验证 INV-10 五类凭证访问矩阵。
	issueKey := func(cookie *http.Cookie, name string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/portal/api/keys", strings.NewReader(`{"name":"`+name+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "https://portal.example.test")
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusCreated {
			t.Fatalf("issue key %s = %d: %s", name, w.Code, w.Body.String())
		}
		var out struct {
			Key string `json:"key"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.Key == "" {
			t.Fatalf("decode key %s: %v %s", name, err, w.Body.String())
		}
		return out.Key
	}
	adminPersonalKey := issueKey(adminCookie, "admin-key")
	memberPersonalKey := issueKey(memberCookie, "member-key")

	cases := []struct {
		name   string
		cookie *http.Cookie
		key    string
		want   int
	}{
		{"anonymous", nil, "", http.StatusUnauthorized},
		{"member_session", memberCookie, "", http.StatusForbidden},
		{"member_personal_key", nil, memberPersonalKey, http.StatusForbidden},
		{"admin_personal_key", nil, adminPersonalKey, http.StatusForbidden},
		{"admin_cookie_plus_key", adminCookie, adminPersonalKey, http.StatusForbidden},
		{"admin_session", adminCookie, "", http.StatusOK},
	}
	for _, path := range []string{"/admin/api/overview/status", "/admin/api/pending"} {
		for _, tc := range cases {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				if tc.cookie != nil {
					req.AddCookie(tc.cookie)
				}
				if tc.key != "" {
					req.Header.Set("Authorization", "Bearer "+tc.key)
				}
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if w.Code != tc.want {
					t.Fatalf("%s: got %d, want %d; body=%s", tc.name, w.Code, tc.want, w.Body.String())
				}
				if w.Header().Get("X-Tollarch-Request-Id") == "" {
					t.Fatalf("%s: missing X-Tollarch-Request-Id", tc.name)
				}
				if strings.Contains(w.Body.String(), secretMarker) {
					t.Fatalf("%s: response leaked secret marker", tc.name)
				}
				if tc.want == http.StatusOK && !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
					t.Fatalf("expected Cache-Control: no-store, got %q", w.Header().Get("Cache-Control"))
				}
			})
		}
	}
}

func TestOverviewStatusParityAndZeroLedgerScans(t *testing.T) {
	e := limitsFixture(t)
	st := e.g.Access.SQLiteStore()
	counter := &countingLedgerStore{SQLiteStore: st}
	if err := e.g.Ledger.AttachStore(counter); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })

	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-key-overview-parity")
	savedConn := saveTestConnection(t, e.g, Connection{
		ID:            "conn-main",
		Name:          "Main Vendor",
		BaseURL:       "https://api.openai.com/v1",
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
		Deployments: []Deployment{
			{ID: "dep-ready", Name: "Ready", Protocol: "openai-chat", PublicModel: "gpt-ready", UpstreamModel: "gpt-4o", Enabled: true},
			{ID: "dep-off", Name: "Off", Protocol: "openai-chat", PublicModel: "gpt-off", UpstreamModel: "gpt-4o-mini", Enabled: false},
			{ID: "dep-archived", Name: "Archived", Protocol: "openai-chat", PublicModel: "gpt-old", UpstreamModel: "gpt-3.5", Enabled: false},
		},
	}, secretUpdate{})
	var archivedRev uint64
	for _, d := range savedConn.Deployments {
		if d.ID == "dep-archived" {
			archivedRev = d.Revision
		}
	}
	limitsRequest(t, e, http.MethodPost, "/admin/api/channels/archive", "alice", "",
		`{"routes":[{"id":"dep-archived","revision":`+strconvUint64(archivedRev)+`}]}`, http.StatusOK)

	// 写入一条待审权限申请与一条账本记录，验证 overview/status 零账本扫描。
	if _, err := e.g.Access.RequestAccess("bob", "model:managed/gpt-ready", "need access"); err != nil {
		t.Fatal(err)
	}
	// 设置 bob 的个人月度限额 $120，并将 alice 设为暂停消费 ($0)，验证限额映射与全量 /people 一致。
	limitsRequest(t, e, http.MethodPut, "/admin/api/limits/members/bob", "alice", "", `{"revision":0,"limits":[{"currency":"USD","period":"monthly","amount":120000000}]}`, http.StatusOK)
	limitsRequest(t, e, http.MethodPut, "/admin/api/limits/members/alice/pause", "alice", "", `{"revision":0,"paused":true}`, http.StatusOK)

	if err := e.g.Ledger.Record(meter.Row{
		Time: now.Add(-10 * time.Minute), RequestID: "req-ov-1", User: "bob",
		Capability: "model:managed/gpt-ready", Status: "ok",
		Attempts: []meter.Attempt{{ConnectionID: "conn-main", DeploymentID: "dep-ready", UpstreamModel: "gpt-4o", Status: "ok", HTTPStatus: 200}},
	}); err != nil {
		t.Fatal(err)
	}

	counter.reset()
	wStatus := limitsResponse(e, http.MethodGet, "/admin/api/overview/status", "alice", "", "")
	if wStatus.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/overview/status = %d: %s", wStatus.Code, wStatus.Body.String())
	}
	if scans := counter.totalWindowScans(); scans != 0 {
		t.Fatalf("GET /admin/api/overview/status performed %d ledger window scans (req=%d stats=%d att=%d read=%d tx=%d), want 0",
			scans, counter.requestEventScans.Load(), counter.statsRowScans.Load(), counter.attemptRowScans.Load(), counter.readDBScans.Load(), counter.withTxScans.Load())
	}

	var status overviewStatusResponse
	if err := json.Unmarshal(wStatus.Body.Bytes(), &status); err != nil {
		t.Fatalf("decode overview/status: %v", err)
	}

	// 与全量目录接口做字段级对账：channels、channel_status、accounts、people、groups、pending_requests、drifted_count。
	var fullChannels struct {
		Channels          []Channel                     `json:"channels"`
		ChannelStatus     map[string]channelStatusEntry `json:"channel_status"`
		PresetCredentials map[string]bool               `json:"preset_credentials"`
	}
	readAsAdmin(t, e, "channels", &fullChannels)
	if len(status.Channels) != len(fullChannels.Channels) {
		t.Fatalf("channels count = %d, want %d", len(status.Channels), len(fullChannels.Channels))
	}
	for _, ch := range status.Channels {
		gotSt := status.ChannelStatus[ch.ID]
		wantSt := fullChannels.ChannelStatus[ch.ID]
		if gotSt.State != wantSt.State || gotSt.Reason != wantSt.Reason || gotSt.ConnectionID != wantSt.ConnectionID {
			t.Fatalf("channel %s status = %+v, want state=%q reason=%q conn=%q", ch.ID, gotSt, wantSt.State, wantSt.Reason, wantSt.ConnectionID)
		}
	}
	if !reflect.DeepEqual(status.PresetCredentials, fullChannels.PresetCredentials) {
		t.Fatalf("preset_credentials mismatch: got=%v want=%v", status.PresetCredentials, fullChannels.PresetCredentials)
	}

	if len(status.Accounts) != 1 || status.Accounts[0].ID != "conn-main" || len(status.Accounts[0].Deployments) != 2 {
		t.Fatalf("expected 1 account with 2 non-archived deployments, got %+v", status.Accounts)
	}
	if status.PendingRequests == nil || status.DriftedCount == nil || *status.PendingRequests != 1 || *status.DriftedCount != 0 {
		t.Fatalf("pending=%v drifted=%v, want 1 and 0", status.PendingRequests, status.DriftedCount)
	}

	var fullPeople struct {
		People []struct {
			User          string             `json:"user"`
			Groups        []string           `json:"groups"`
			MonthlyBudget map[string]float64 `json:"monthly_budget"`
		} `json:"people"`
	}
	readAsAdmin(t, e, "people", &fullPeople)
	gotPeople := map[string]overviewPerson{}
	for _, p := range status.People {
		gotPeople[p.User] = p
	}
	if len(gotPeople) != len(fullPeople.People) {
		t.Fatalf("people count = %d, want %d", len(gotPeople), len(fullPeople.People))
	}
	for _, want := range fullPeople.People {
		got, ok := gotPeople[want.User]
		if !ok {
			t.Fatalf("missing person %q in overview/status", want.User)
		}
		if !reflect.DeepEqual(got.Groups, want.Groups) || !reflect.DeepEqual(got.MonthlyBudget, want.MonthlyBudget) {
			t.Fatalf("person %q mismatch: got=%+v want=%+v", want.User, got, want)
		}
	}
	if gotPeople["bob"].MonthlyBudget["USD"] != 120 {
		t.Fatalf("expected bob monthly USD limit 120, got %+v", gotPeople["bob"].MonthlyBudget)
	}
	if v, ok := gotPeople["alice"].MonthlyBudget["USD"]; !ok || v != 0 {
		t.Fatalf("expected alice paused USD limit 0, got %+v", gotPeople["alice"].MonthlyBudget)
	}
}

func TestListChannelsSingleScanAndParity(t *testing.T) {
	e := limitsFixture(t)
	st := e.g.Access.SQLiteStore()
	counter := &countingLedgerStore{SQLiteStore: st}
	if err := e.g.Ledger.AttachStore(counter); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 14, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	t.Setenv("TOLLARCH_CHANNEL_KEY_OPENAI", "test-key-channels-single-scan")

	saveTestConnection(t, e.g, Connection{
		ID:            "conn-a",
		Name:          "Vendor A",
		BaseURL:       "https://api.openai.com/v1",
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
		Deployments: []Deployment{
			{ID: "dep-a", Name: "Primary", Protocol: "openai-chat", PublicModel: "pool", UpstreamModel: "gpt-4o", Enabled: true, Priority: 10},
		},
	}, secretUpdate{})
	saveTestConnection(t, e.g, Connection{
		ID:            "conn-b",
		Name:          "Vendor B",
		BaseURL:       "https://api.openai.com/v1",
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
		Deployments: []Deployment{
			{ID: "dep-b", Name: "Backup", Protocol: "openai-chat", PublicModel: "pool", UpstreamModel: "gpt-4o", Enabled: true, Priority: 5},
		},
	}, secretUpdate{})

	streamTrue := true
	ttft := int64(200)
	okDims := []meter.Dim{
		{Dim: "input_tokens", Quantity: 100, Cost: 0.001, Currency: "USD"},
		{Dim: "output_tokens", Quantity: 100, Cost: 0.001, Currency: "USD"},
	}
	// 写入 22 条近 7 天内成功请求（其中 15 条在近 24 小时内），用于同时覆盖 24h、7d、30d 三个重叠窗口。
	for i := range 22 {
		age := time.Duration(i+1) * time.Hour
		if i >= 15 {
			age = time.Duration(i-12) * 24 * time.Hour
		}
		micro := int64((i + 1) * 1000)
		if err := e.g.Ledger.Record(meter.Row{
			Time: now.Add(-age), RequestID: "req-ok-" + string(rune('a'+i)), User: "bob",
			Capability: "model:managed/pool", RequestedModel: "pool", Status: "ok",
			Dims: okDims, Microdollars: &micro, Currency: "USD", PriceSource: "rate_card",
			Attempts: []meter.Attempt{{
				ConnectionID: "conn-a", DeploymentID: "dep-a", UpstreamModel: "gpt-4o", Protocol: "openai-chat",
				Status: "ok", HTTPStatus: 200, Stream: &streamTrue, FirstByteMS: &ttft, LatencyMS: 1200,
				Dims: okDims,
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 写入 1 条近 24h 故障转移成功请求（dep-a 429 -> dep-b 200）、2 条未发往供应商的 denied 请求与 1 条管理员测试。
	microFO := int64(50000)
	foDims := []meter.Dim{
		{Dim: "input_tokens", Quantity: 10, Cost: 0.02, Currency: "USD"},
		{Dim: "output_tokens", Quantity: 10, Cost: 0.03, Currency: "USD"},
	}
	if err := e.g.Ledger.Record(meter.Row{
		Time: now.Add(-30 * time.Minute), RequestID: "req-fo", User: "bob",
		Capability: "model:managed/pool", RequestedModel: "pool", Status: "ok",
		Dims: foDims, Microdollars: &microFO, Currency: "USD", PriceSource: "rate_card",
		Attempts: []meter.Attempt{
			{ConnectionID: "conn-a", DeploymentID: "dep-a", UpstreamModel: "gpt-4o", Status: "error", HTTPStatus: 429},
			{ConnectionID: "conn-b", DeploymentID: "dep-b", UpstreamModel: "gpt-4o", Status: "ok", HTTPStatus: 200, LatencyMS: 300, Dims: foDims},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"req-unsent-1", "req-unsent-2"} {
		if err := e.g.Ledger.Record(meter.Row{
			Time: now.Add(-20 * time.Minute), RequestID: id, User: "bob",
			Capability: "model:managed/pool", RequestedModel: "pool", Status: "denied",
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.g.Ledger.Record(meter.Row{
		Time: now.Add(-10 * time.Minute), RequestID: "req-test-probe", User: "alice",
		Capability: meter.ProbeCapability + "dep-b", RequestedModel: "pool", Status: "ok",
		Attempts: []meter.Attempt{{ConnectionID: "conn-b", DeploymentID: "dep-b", UpstreamModel: "gpt-4o", Status: "ok", HTTPStatus: 200, Test: true}},
	}); err != nil {
		t.Fatal(err)
	}

	type channelsResp struct {
		ModelSummaries map[string]adminModelSummary `json:"model_summaries"`
		RouteStats     map[string]adminRouteStats   `json:"route_stats"`
		Stats30d       adminModelsOverview30d       `json:"stats_30d"`
		HealthVerdict  healthVerdict                `json:"health_verdict"`
	}

	// 1. 普通 GET /admin/api/channels 仅允许 1 次账本窗口扫描（优化前为 2-3 次）。
	counter.reset()
	var base channelsResp
	readAsAdmin(t, e, "channels", &base)
	if scans := counter.totalWindowScans(); scans != 1 || counter.requestEventScans.Load() != 1 {
		t.Fatalf("GET /admin/api/channels scans = %d (req=%d stats=%d), want 1", scans, counter.requestEventScans.Load(), counter.statsRowScans.Load())
	}
	if !base.Stats30d.Available || base.Stats30d.Requests == nil || *base.Stats30d.Requests != 23 || *base.Stats30d.Failovers != 1 {
		t.Fatalf("unexpected stats_30d: %+v", base.Stats30d)
	}
	if base.HealthVerdict.UnsentRequests != 2 || base.HealthVerdict.ProviderRequests != 16 {
		t.Fatalf("unexpected health_verdict: %+v", base.HealthVerdict)
	}
	if m := base.ModelSummaries["pool"]; m.SampleCount30d != nil || m.Availability7d != nil {
		t.Fatalf("expected nil model_metrics when flag is omitted, got %+v", m)
	}

	// 2. GET /admin/api/channels?model_metrics=1 同样仅允许 1 次账本窗口扫描（优化前为 3 次）。
	counter.reset()
	var withMetrics channelsResp
	readAsAdmin(t, e, "channels?model_metrics=1", &withMetrics)
	if scans := counter.totalWindowScans(); scans != 1 || counter.requestEventScans.Load() != 1 {
		t.Fatalf("GET /admin/api/channels?model_metrics=1 scans = %d (req=%d stats=%d), want 1", scans, counter.requestEventScans.Load(), counter.statsRowScans.Load())
	}
	m := withMetrics.ModelSummaries["pool"]
	// 近 7 天内共 15 (24h) + 5 (3d..7d 含边界) + 1 (req-fo) = 21 条，30 天总样本 23 条。
	if m.SampleCount30d == nil || *m.SampleCount30d != 23 || m.MedianCost30d == nil ||
		m.AvailabilityCount7d == nil || *m.AvailabilityCount7d != 21 || m.Availability7d == nil || *m.Availability7d != 1 {
		t.Fatalf("unexpected model_metrics: %+v", m)
	}
	if !reflect.DeepEqual(base.Stats30d, withMetrics.Stats30d) || !reflect.DeepEqual(base.RouteStats, withMetrics.RouteStats) || !reflect.DeepEqual(base.HealthVerdict, withMetrics.HealthVerdict) {
		t.Fatalf("parity mismatch between channels and channels?model_metrics=1")
	}
}

func TestLiveStatsSingleScanAndDenominatorParity(t *testing.T) {
	t.Parallel()

	e := limitsFixture(t)
	st := e.g.Access.SQLiteStore()
	counter := &countingLedgerStore{SQLiteStore: st}
	if err := e.g.Ledger.AttachStore(counter); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 15, 15, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return now })
	at := now.Add(-5 * time.Minute) // bucket 55

	records := []meter.Row{
		// 1. 故障转移后成功：attempts 计 2（1 err, 1 failover），requests 计 1（0 err, 1 failover）。
		{
			Time: at, RequestID: "live-fo-ok", User: "bob", Capability: "model:managed/m", Status: "ok",
			Attempts: []meter.Attempt{
				{ConnectionID: "conn-a", Status: "error", HTTPStatus: 429},
				{ConnectionID: "conn-b", Status: "ok", HTTPStatus: 200},
			},
		},
		// 2. 故障转移后仍失败：attempts 计 2（2 err, 1 failover），requests 计 1（1 err, 1 failover）。
		{
			Time: at, RequestID: "live-fo-err", User: "bob", Capability: "model:managed/m", Status: "error",
			Attempts: []meter.Attempt{
				{ConnectionID: "conn-a", Status: "error", HTTPStatus: 502},
				{ConnectionID: "conn-b", Status: "error", HTTPStatus: 503},
			},
		},
		// 3. 无尝试被拒请求：attempts 不计，requests 计 1（0 err）。
		{Time: at, RequestID: "live-denied", User: "bob", Capability: "model:managed/m", Status: "denied"},
		// 4. 无尝试失败请求：attempts 不计，requests 计 1（1 err）。
		{Time: at, RequestID: "live-unsent-err", User: "bob", Capability: "model:managed/m", Status: "error"},
		// 5. 管理员测试失败：attempts 排除（isRouteTest），requests 计 1（1 err）。
		{
			Time: at, RequestID: "live-admin-test", User: "alice", Capability: meter.ProbeCapability + "dep-a", Status: "error",
			Attempts: []meter.Attempt{{ConnectionID: "conn-a", Status: "error", HTTPStatus: 500, Test: true}},
		},
		// 6. 精确边界 now：半开区间 [first, now) 应排除。
		{
			Time: now, RequestID: "live-at-now", User: "bob", Capability: "model:managed/m", Status: "error",
			Attempts: []meter.Attempt{{ConnectionID: "conn-a", Status: "error", HTTPStatus: 500}},
		},
	}
	for _, r := range records {
		if err := e.g.Ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}

	counter.reset()
	var got struct {
		statsRange
		BucketSeconds int64          `json:"bucket_seconds"`
		Overall       []statsBucket  `json:"overall"`
		Requests      []statsBucket  `json:"requests"`
		Upstreams     []liveUpstream `json:"upstreams"`
	}
	readAsAdmin(t, e, "stats/upstreams?window=1h&bucket=1m", &got)
	if scans := counter.totalWindowScans(); scans != 1 || counter.requestEventScans.Load() != 1 {
		t.Fatalf("GET /admin/api/stats/upstreams?window=1h&bucket=1m scans = %d (req=%d att=%d read=%d tx=%d), want 1",
			scans, counter.requestEventScans.Load(), counter.attemptRowScans.Load(), counter.readDBScans.Load(), counter.withTxScans.Load())
	}
	if len(got.Overall) != 60 || len(got.Requests) != 60 {
		t.Fatalf("bucket lengths: overall=%d requests=%d", len(got.Overall), len(got.Requests))
	}
	const idx = 55
	wantOverall := statsBucket{Requests: 4, Errors: 3, Failovers: 2}
	wantRequests := statsBucket{Requests: 5, Errors: 3, Failovers: 2}
	if got.Overall[idx] != wantOverall {
		t.Fatalf("overall[%d] = %+v, want %+v", idx, got.Overall[idx], wantOverall)
	}
	if got.Requests[idx] != wantRequests {
		t.Fatalf("requests[%d] = %+v, want %+v", idx, got.Requests[idx], wantRequests)
	}
	byConn := map[string]statsBucket{}
	for _, u := range got.Upstreams {
		byConn[u.ID] = u.Buckets[idx]
	}
	if byConn["conn-a"] != (statsBucket{Requests: 2, Errors: 2, Failovers: 2}) {
		t.Fatalf("conn-a[%d] = %+v", idx, byConn["conn-a"])
	}
	if byConn["conn-b"] != (statsBucket{Requests: 2, Errors: 1, Failovers: 0}) {
		t.Fatalf("conn-b[%d] = %+v", idx, byConn["conn-b"])
	}
}

func ptrString(s string) *string { return &s }

func strconvUint64(v uint64) string {
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}

// saveTestConnection 先以禁用态创建连接，再按需启用目标部署，符合路由创建先禁用再启用的领域约束。
func saveTestConnection(t *testing.T, g *Gateway, conn Connection, upd secretUpdate) Connection {
	t.Helper()
	wantEnabled := make(map[string]bool, len(conn.Deployments))
	needEnable := false
	createConn := conn
	createConn.Deployments = append([]Deployment(nil), conn.Deployments...)
	for i := range createConn.Deployments {
		if createConn.Deployments[i].Enabled {
			wantEnabled[createConn.Deployments[i].ID] = true
			createConn.Deployments[i].Enabled = false
			needEnable = true
		}
	}
	saved, err := g.saveConnectionWithSecretAndAudit(createConn, true, upd, g.defaultAuditActor())
	if err != nil {
		t.Fatalf("create connection %s: %v", conn.ID, err)
	}
	if !needEnable {
		return saved
	}
	updateConn := saved
	updateConn.Deployments = append([]Deployment(nil), saved.Deployments...)
	for i := range updateConn.Deployments {
		if wantEnabled[updateConn.Deployments[i].ID] {
			updateConn.Deployments[i].Enabled = true
		}
	}
	saved, err = g.saveConnectionWithSecretAndAudit(updateConn, false, secretUpdate{}, g.defaultAuditActor())
	if err != nil {
		t.Fatalf("enable connection %s: %v", conn.ID, err)
	}
	return saved
}
