package gateway

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestWave2_EndToEndVaultCooldownSettlementFOCUSAndMetrics(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEYS", "k2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=,k1:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=")

	var primaryHits, standbyHits atomic.Int32
	const primaryKey = "tla_w2_integ_primary_secret_001"
	const standbyKey = "tla_w2_integ_standby_secret_002"

	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+primaryKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"wrong primary key"}}`))
			return
		}
		primaryHits.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
	}))
	defer primarySrv.Close()

	standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+standbyKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":{"message":"wrong standby key"}}`))
			return
		}
		standbyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id":"chatcmpl-w2",
			"model":"gpt-4o",
			"choices":[{"index":0,"message":{"role":"assistant","content":"ok from standby"},"finish_reason":"stop"}],
			"usage":{"prompt_tokens":120,"completion_tokens":30}
		}`))
	}))
	defer standbySrv.Close()

	dir := t.TempDir()
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile: "selfhost", PublicURL: "https://portal.example.test",
		DatabasePath:  filepath.Join(dir, "tollarch.db"),
		Users:         map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}},
		Groups:        map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}, Budget: map[string]float64{"USD": 0.01}}},
		DefaultGroups: []string{"admins"}, SessionSecret: strings.Repeat("w", 32), AttachLedger: true,
	})
	cfg := g.Cfg
	if err := g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels: %v", err)
	}
	adminCookie := issueSessionCookie(t, g, "alice", time.Hour)

	aliceAPIKey, _, err := g.Access.CreateKey("alice", "alice-dev")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}

	h := g.Handler()

	// 1. Create two managed connections using sealed portal secrets (zero env vars).
	createConn := func(id, baseURL, apiKey, depID string, priority int32) {
		t.Helper()
		createPayload := map[string]any{
			"id":       id,
			"name":     "Conn " + id,
			"base_url": baseURL,
			"api_key":  apiKey,
			"deployments": []map[string]any{
				{
					"id":             depID,
					"name":           "Dep " + depID,
					"protocol":       "openai-chat",
					"public_model":   "w2-team-chat",
					"upstream_model": "gpt-4o",
					"rate_card": map[string]any{
						"currency": "USD", "input_microdollars_per_1m": 1_000_000, "output_microdollars_per_1m": 2_000_000,
					},
					"priority": priority,
					"enabled":  false,
				},
			},
		}
		raw, _ := json.Marshal(createPayload)
		req := httptest.NewRequest(http.MethodPost, "/admin/api/connections", strings.NewReader(string(raw)))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", cfg.PublicURL)
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("create connection %s status=%d body=%s", id, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), apiKey) {
			t.Fatalf("connection create response echoed plaintext api_key")
		}

		enablePayload := map[string]any{
			"id":       id,
			"name":     "Conn " + id,
			"base_url": baseURL,
			"revision": 1,
			"deployments": []map[string]any{
				{
					"id":             depID,
					"name":           "Dep " + depID,
					"protocol":       "openai-chat",
					"public_model":   "w2-team-chat",
					"upstream_model": "gpt-4o",
					"rate_card": map[string]any{
						"currency": "USD", "input_microdollars_per_1m": 1_000_000, "output_microdollars_per_1m": 2_000_000,
					},
					"priority": priority,
					"enabled":  true,
					"revision": 1,
				},
			},
		}
		rawEnable, _ := json.Marshal(enablePayload)
		putReq := httptest.NewRequest(http.MethodPut, "/admin/api/connections/"+id, strings.NewReader(string(rawEnable)))
		putReq.Header.Set("Content-Type", "application/json")
		putReq.Header.Set("Origin", cfg.PublicURL)
		putReq.AddCookie(adminCookie)
		putRec := httptest.NewRecorder()
		h.ServeHTTP(putRec, putReq)
		if putRec.Code != http.StatusOK {
			t.Fatalf("enable connection %s status=%d body=%s", id, putRec.Code, putRec.Body.String())
		}
		if strings.Contains(putRec.Body.String(), apiKey) || !strings.Contains(putRec.Body.String(), `"has_secret": true`) {
			t.Fatalf("unexpected enable connection body: %s", putRec.Body.String())
		}
	}
	createConn("conn-primary", primarySrv.URL, primaryKey, "dep-primary", 10)
	createConn("conn-standby", standbySrv.URL, standbyKey, "dep-standby", 5)

	// 2. Execute model request: hits primary (429 Retry-After=30), cools down primary, fails over to standby (200).
	reqBody := `{"model":"managed/w2-team-chat","max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`
	modelReq := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	modelReq.Header.Set("Content-Type", "application/json")
	modelReq.Header.Set("Authorization", "Bearer "+aliceAPIKey)
	modelRec := httptest.NewRecorder()
	h.ServeHTTP(modelRec, modelReq)
	if modelRec.Code != http.StatusOK {
		t.Fatalf("model call status=%d body=%s", modelRec.Code, modelRec.Body.String())
	}
	reqID := modelRec.Header().Get("X-Tollarch-Request-Id")
	if reqID == "" {
		t.Fatalf("missing X-Tollarch-Request-Id header")
	}

	// 3. Second call must skip cooled primary cleanly.
	modelReq2 := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(reqBody))
	modelReq2.Header.Set("Content-Type", "application/json")
	modelReq2.Header.Set("Authorization", "Bearer "+aliceAPIKey)
	modelRec2 := httptest.NewRecorder()
	h.ServeHTTP(modelRec2, modelReq2)
	if modelRec2.Code != http.StatusOK {
		t.Fatalf("second model call status=%d body=%s", modelRec2.Code, modelRec2.Body.String())
	}
	if primaryHits.Load() != 1 || standbyHits.Load() != 2 {
		t.Fatalf("expected primaryHits=1 standbyHits=2 after cooldown, got primary=%d standby=%d", primaryHits.Load(), standbyHits.Load())
	}

	// 4. SQLite ledger_events must contain exactly 1 settled row per request (no double-counting).
	rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{RequestID: reqID})
	if err != nil {
		t.Fatalf("QueryUsageHistory: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected exactly 1 ledger row for request_id=%s, got %d", reqID, len(rows))
	}
	if rows[0].Status != "ok" || rows[0].InputTokens == nil || *rows[0].InputTokens != 120 || rows[0].OutputTokens == nil || *rows[0].OutputTokens != 30 {
		t.Fatalf("unexpected settled ledger row: %+v", rows[0])
	}
	// 切备成功后，行级归属字段应指向实际应答的备选连接与部署，而非首选部署。
	if rows[0].Plugin != "channel-dep-standby" || rows[0].ChannelID != "conn-standby" ||
		rows[0].DeploymentID != "dep-standby" || rows[0].UpstreamModel != "gpt-4o" || rows[0].Protocol != "openai-chat" {
		t.Fatalf("unexpected failover row attribution: %+v", rows[0])
	}

	// 5. Mounted GET /admin/api/usage/export.csv returns FOCUS CSV columns + sanitized rows.
	exportReq := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv", nil)
	exportReq.AddCookie(adminCookie)
	exportRec := httptest.NewRecorder()
	h.ServeHTTP(exportRec, exportReq)
	if exportRec.Code != http.StatusOK {
		t.Fatalf("FOCUS export status=%d body=%s", exportRec.Code, exportRec.Body.String())
	}
	records, err := csv.NewReader(strings.NewReader(exportRec.Body.String())).ReadAll()
	if err != nil || len(records) != 3 {
		t.Fatalf("expected header + 2 FOCUS CSV rows, got len=%d err=%v body=%s", len(records), err, exportRec.Body.String())
	}
	if records[0][0] != "BillingPeriodStart" {
		t.Fatalf("unexpected FOCUS CSV header: %v", records[0])
	}

	// 6. Metrics endpoint exposes both OTel GenAI tokens and cooldown counters without secret leakage.
	mReq := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	mReq.RemoteAddr = "127.0.0.1:12345"
	mRec := httptest.NewRecorder()
	h.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("/metrics status=%d body=%s", mRec.Code, mRec.Body.String())
	}
	metricsBody := mRec.Body.String()
	for _, wantMetric := range []string{
		"tollarch_channel_cooldowns_total",
		"gen_ai_client_token_usage",
		"gen_ai_client_operation_duration_seconds",
	} {
		if !strings.Contains(metricsBody, wantMetric) {
			t.Fatalf("metrics output missing %q:\n%s", wantMetric, metricsBody)
		}
	}
	if strings.Contains(metricsBody, primaryKey) || strings.Contains(metricsBody, standbyKey) {
		t.Fatalf("metrics output leaked plaintext secret")
	}
}

func TestPricedFailureReconcilesAcrossUsageViews(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	var primaryHits, backupHits atomic.Int32
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		primaryHits.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"},"usage":{"prompt_tokens":100,"completion_tokens":50}}`))
	}))
	defer primary.Close()
	backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		backupHits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	defer backup.Close()
	partial := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"rate limited"},"usage":{"prompt_tokens":100,"completion_tokens":50,"prompt_tokens_details":{"cached_tokens":10}}}`))
	}))
	defer partial.Close()
	unknown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":{"message":"no usage receipt"}}`))
	}))
	defer unknown.Close()

	in, out := int64(500_000), int64(1_500_000)
	rateCard := &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out}
	channel := func(id, publicModel, baseURL string, priority int32) Channel {
		return Channel{ID: id, Name: id, BaseURL: baseURL + "/v1", Proxy: "direct", PublicModel: publicModel,
			UpstreamModel: "priced-model", Protocol: string(chatAPI), RateCard: rateCard, Priority: priority, Enabled: true, Revision: 1}
	}
	channels := []Channel{
		channel("full-primary", "priced-full", primary.URL, 20),
		channel("full-backup", "priced-full", backup.URL, 10),
		channel("partial", "priced-partial", partial.URL, 20),
		channel("unknown", "priced-unknown", unknown.URL, 20),
	}
	state := filepath.Join(t.TempDir(), "state.json")
	var current *reconciliationGateway
	t.Cleanup(func() {
		if current != nil {
			current.Bus.Wait()
			_ = current.Ledger.Close()
			_ = current.Access.Close()
		}
	})
	open := func() *reconciliationGateway {
		current = newFailureReconciliationGateway(t, state, channels)
		return current
	}
	restart := func() *reconciliationGateway {
		current.Bus.Wait()
		if err := current.Ledger.Close(); err != nil {
			t.Fatal(err)
		}
		if err := current.Access.Close(); err != nil {
			t.Fatal(err)
		}
		current = nil
		return open()
	}

	g := open()
	memberKey, _, err := g.Access.CreateKey("alice", "reconciliation")
	if err != nil {
		t.Fatal(err)
	}
	cookie := failureReconciliationCookie(t, g)
	rec := failureReconciliationRequest(t, g, http.MethodPut, "/admin/api/limits/groups/admins", cookie, "",
		`{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":1000000}]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("configure monthly limit: %d %s", rec.Code, rec.Body.String())
	}
	fullID := callFailureReconciliationModel(t, g, memberKey, "managed/priced-full", http.StatusTooManyRequests)
	if primaryHits.Load() != 1 || backupHits.Load() != 0 {
		t.Fatalf("priced failure replayed: primary=%d backup=%d", primaryHits.Load(), backupHits.Load())
	}
	assertFullPricedFailureViews(t, g, memberKey, fullID)

	g = restart()
	assertFullPricedFailureViews(t, g, memberKey, fullID)
	partialID := callFailureReconciliationModel(t, g, memberKey, "managed/priced-partial", http.StatusTooManyRequests)
	unknownID := callFailureReconciliationModel(t, g, memberKey, "managed/priced-unknown", http.StatusInternalServerError)
	assertPartialFailureViews(t, g, memberKey, fullID, partialID, unknownID)

	g = restart()
	assertPartialFailureViews(t, g, memberKey, fullID, partialID, unknownID)
	if primaryHits.Load() != 1 || backupHits.Load() != 0 {
		t.Fatalf("restart replayed an upstream request: primary=%d backup=%d", primaryHits.Load(), backupHits.Load())
	}
}

// Each restart creates a new gateway with its own routes.
type reconciliationGateway struct {
	*Gateway
	handler http.Handler
}

func newFailureReconciliationGateway(t *testing.T, state string, channels []Channel) *reconciliationGateway {
	t.Helper()
	g := newOIDCTestGateway(t, oidcTestGatewayOpts{
		Profile: "selfhost", PublicURL: "https://portal.example.test", DatabasePath: state,
		Users:         map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}},
		Groups:        map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}},
		DefaultGroups: []string{"admins"}, SessionSecret: strings.Repeat("r", 32), AttachLedger: true,
	})
	g.channels.rows = channels
	return &reconciliationGateway{Gateway: g, handler: g.Handler()}
}

func failureReconciliationCookie(t *testing.T, g *reconciliationGateway) *http.Cookie {
	return issueSessionCookie(t, g.Gateway, "alice", time.Hour)
}

func failureReconciliationRequest(t *testing.T, g *reconciliationGateway, method, path string, cookie *http.Cookie, bearer, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if cookie != nil {
		req.AddCookie(cookie)
		req.Header.Set("Origin", g.Cfg.PublicURL)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	g.handler.ServeHTTP(rec, req)
	g.Bus.Wait()
	return rec
}

func callFailureReconciliationModel(t *testing.T, g *reconciliationGateway, key, model string, wantStatus int) string {
	t.Helper()
	body := fmt.Sprintf(`{"model":%q,"max_tokens":64,"messages":[{"role":"user","content":"hello"}]}`, model)
	rec := failureReconciliationRequest(t, g, http.MethodPost, "/v1/chat/completions", nil, key, body)
	if rec.Code != wantStatus || rec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("%s: status=%d body=%s", model, rec.Code, rec.Body.String())
	}
	return rec.Header().Get("X-Tollarch-Request-Id")
}

func assertFullPricedFailureViews(t *testing.T, g *reconciliationGateway, key, requestID string) {
	t.Helper()
	rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{RequestID: requestID})
	if err != nil || len(rows) != 1 {
		t.Fatalf("priced failure row: %+v, %v", rows, err)
	}
	row := rows[0]
	if row.Status != "error" || row.Microdollars == nil || *row.Microdollars != 125 || row.CostPending || row.PriceSource != "rate_card" ||
		row.InputTokens == nil || *row.InputTokens != 100 || row.OutputTokens == nil || *row.OutputTokens != 50 {
		t.Fatalf("priced failure settlement: %+v", row)
	}
	month := row.CreatedAt.UTC().Format("2006-01")
	spend, err := g.Ledger.UserMonthlyMicrodollars(context.Background(), "alice", month)
	if err != nil || spend.SpentMicrodollars != 125 || spend.SettledRows != 1 || spend.PendingCostRows != 0 {
		t.Fatalf("priced failure microdollar spend: %+v, %v", spend, err)
	}
	summary := mustLedgerMonthlySpend(t, g.Ledger, "alice", month)
	if usdToMicrodollarsInt(summary.Cost["USD"]) != 125 || summary.PendingCostRows != 0 {
		t.Fatalf("priced failure cached summary: %+v", summary)
	}

	limitsRec := failureReconciliationRequest(t, g, http.MethodGet, "/v1/me/limits", nil, key, "")
	var limits meLimitsResponse
	if err := json.Unmarshal(limitsRec.Body.Bytes(), &limits); err != nil || limitsRec.Code != http.StatusOK ||
		limits.SpentMicrodollars != 125 || limits.PendingCostRows != 0 || len(limits.Limits) != 1 ||
		limits.Limits[0].Spent == nil || *limits.Limits[0].Spent != 125 || limits.Limits[0].Remaining == nil || *limits.Limits[0].Remaining != 999_875 {
		t.Fatalf("priced failure limits: %d %+v %v", limitsRec.Code, limits, err)
	}
	overviewRec := failureReconciliationRequest(t, g, http.MethodGet, "/admin/api/overview", failureReconciliationCookie(t, g), "", "")
	var overview struct {
		Calls, Errors   int
		Cost            map[string]float64
		PendingCostRows int `json:"pending_cost_rows"`
	}
	if err := json.Unmarshal(overviewRec.Body.Bytes(), &overview); err != nil || overviewRec.Code != http.StatusOK ||
		overview.Calls != 1 || overview.Errors != 1 || usdToMicrodollarsInt(overview.Cost["USD"]) != 125 || overview.PendingCostRows != 0 {
		t.Fatalf("priced failure overview: %d %+v %v", overviewRec.Code, overview, err)
	}

	auditRows, auditCols := failureReconciliationAuditCSV(t, g)
	audit := auditRows[requestID]
	if len(auditRows) != 1 || audit[auditCols["status"]] != "error" || audit[auditCols["cost_USD"]] != "0.000125" || audit[auditCols["cost_pending"]] != "false" {
		t.Fatalf("priced failure legacy CSV: %v", audit)
	}
	focusRows, focusCols := failureReconciliationFOCUSCSV(t, g, month)
	focus := focusRows[requestID]
	if len(focusRows) != 1 || focus[focusCols["x_tollarch_status"]] != "error" || focus[focusCols["x_tollarch_cost_pending"]] != "false" {
		t.Fatalf("priced failure FOCUS status: %v", focus)
	}
	for _, column := range []string{"ListCost", "BilledCost", "EffectiveCost"} {
		if focus[focusCols[column]] != "0.000125" {
			t.Fatalf("priced failure FOCUS %s: %v", column, focus)
		}
	}
}

func assertPartialFailureViews(t *testing.T, g *reconciliationGateway, key, fullID, partialID, unknownID string) {
	t.Helper()
	rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{UserID: "alice", Limit: 10})
	if err != nil || len(rows) != 3 {
		t.Fatalf("failure reconciliation rows: %+v, %v", rows, err)
	}
	byID := map[string]access.LedgerEvent{}
	for _, row := range rows {
		byID[row.RequestID] = row
	}
	full, partial, unknown := byID[fullID], byID[partialID], byID[unknownID]
	if full.Microdollars == nil || *full.Microdollars != 125 || full.CostPending || full.Status != "error" {
		t.Fatalf("full failure changed: %+v", full)
	}
	if partial.Status != "error" || partial.Microdollars != nil || !partial.CostPending || partial.PriceSource != "unknown" {
		t.Fatalf("partial price became a final amount: %+v", partial)
	}
	if unknown.Status != "unknown" || unknown.Microdollars != nil || !unknown.CostPending || unknown.PriceSource != "unknown" {
		t.Fatalf("missing usage became known: %+v", unknown)
	}
	recent := map[string]meter.Row{}
	for _, row := range mustLedgerRecent(t, g.Ledger, "alice", 10) {
		recent[row.RequestID] = row
	}
	partialSummary := recent[partialID].CostSummary()
	unknownSummary := recent[unknownID].CostSummary()
	if usdToMicrodollarsInt(partialSummary.Cost["USD"]) != 120 || partialSummary.PendingCostRows != 1 || len(unknownSummary.Cost) != 0 || unknownSummary.PendingCostRows != 1 {
		t.Fatalf("partial known subtotals: partial=%+v unknown=%+v", partialSummary, unknownSummary)
	}
	month := full.CreatedAt.UTC().Format("2006-01")
	spend, err := g.Ledger.UserMonthlyMicrodollars(context.Background(), "alice", month)
	if err != nil || spend.SpentMicrodollars != 125 || spend.SettledRows != 1 || spend.PendingCostRows != 2 {
		t.Fatalf("partial failure microdollar spend: %+v, %v", spend, err)
	}
	summary := mustLedgerMonthlySpend(t, g.Ledger, "alice", month)
	if usdToMicrodollarsInt(summary.Cost["USD"]) != 245 || summary.PendingCostRows != 2 {
		t.Fatalf("partial failure cached summary: %+v", summary)
	}

	limitsRec := failureReconciliationRequest(t, g, http.MethodGet, "/v1/me/limits", nil, key, "")
	var limits meLimitsResponse
	if err := json.Unmarshal(limitsRec.Body.Bytes(), &limits); err != nil || limitsRec.Code != http.StatusOK ||
		limits.SpentMicrodollars != 245 || limits.PendingCostRows != 2 || len(limits.Limits) != 1 || limits.Limits[0].Unpriced != 2 || limits.Limits[0].Spent == nil || limits.Limits[0].Remaining == nil {
		t.Fatalf("partial failure limits: %d %+v %v", limitsRec.Code, limits, err)
	}
	overviewRec := failureReconciliationRequest(t, g, http.MethodGet, "/admin/api/overview", failureReconciliationCookie(t, g), "", "")
	var overview struct {
		Calls, Errors   int
		Cost            map[string]float64
		PendingCostRows int `json:"pending_cost_rows"`
	}
	if err := json.Unmarshal(overviewRec.Body.Bytes(), &overview); err != nil || overviewRec.Code != http.StatusOK ||
		overview.Calls != 3 || overview.Errors != 3 || usdToMicrodollarsInt(overview.Cost["USD"]) != 245 || overview.PendingCostRows != 2 {
		t.Fatalf("partial failure overview: %d %+v %v", overviewRec.Code, overview, err)
	}

	auditRows, auditCols := failureReconciliationAuditCSV(t, g)
	partialLegacyCost := 0.0
	partialLegacyErr := json.Unmarshal([]byte(auditRows[partialID][auditCols["cost_USD"]]), &partialLegacyCost)
	if len(auditRows) != 3 || auditRows[fullID][auditCols["cost_USD"]] != "0.000125" ||
		partialLegacyErr != nil || usdToMicrodollarsInt(partialLegacyCost) != 120 || auditRows[partialID][auditCols["cost_pending"]] != "true" ||
		auditRows[unknownID][auditCols["cost_USD"]] != "" || auditRows[unknownID][auditCols["cost_pending"]] != "true" {
		t.Fatalf("partial failure legacy CSV: %v", auditRows)
	}
	focusRows, focusCols := failureReconciliationFOCUSCSV(t, g, month)
	if len(focusRows) != 3 {
		t.Fatalf("partial failure FOCUS rows: %d", len(focusRows))
	}
	for _, column := range []string{"ListCost", "BilledCost", "EffectiveCost"} {
		if focusRows[fullID][focusCols[column]] != "0.000125" || focusRows[partialID][focusCols[column]] != "" || focusRows[unknownID][focusCols[column]] != "" {
			t.Fatalf("partial failure FOCUS %s: %v", column, focusRows)
		}
	}
	for _, id := range []string{partialID, unknownID} {
		row := focusRows[id]
		if row[focusCols["x_tollarch_cost_pending"]] != "true" || row[focusCols["x_tollarch_price_source"]] != "unknown" || row[focusCols["BillingCurrency"]] != "" {
			t.Fatalf("unknown final FOCUS amount: %v", row)
		}
	}
}

func failureReconciliationAuditCSV(t *testing.T, g *reconciliationGateway) (map[string][]string, map[string]int) {
	t.Helper()
	rec := failureReconciliationRequest(t, g, http.MethodGet, "/admin/api/audit.csv", failureReconciliationCookie(t, g), "", "")
	return failureReconciliationCSVRows(t, rec, "request_id")
}

func failureReconciliationFOCUSCSV(t *testing.T, g *reconciliationGateway, month string) (map[string][]string, map[string]int) {
	t.Helper()
	rec := failureReconciliationRequest(t, g, http.MethodGet, "/admin/api/usage/export.csv?month="+month, failureReconciliationCookie(t, g), "", "")
	return failureReconciliationCSVRows(t, rec, "x_tollarch_request_id")
}

func failureReconciliationCSVRows(t *testing.T, rec *httptest.ResponseRecorder, requestColumn string) (map[string][]string, map[string]int) {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("CSV export: %d %s", rec.Code, rec.Body.String())
	}
	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil || len(records) < 2 {
		t.Fatalf("CSV records: %v, %v", records, err)
	}
	cols := indexCSVColumns(records[0])
	rows := map[string][]string{}
	for _, record := range records[1:] {
		rows[record[cols[requestColumn]]] = record
	}
	if len(rows) != len(records)-1 {
		t.Fatalf("CSV repeated a request ID: %v", records)
	}
	return rows, cols
}

const (
	ledgerCrashPhase = "TOLLARCH_TEST_LEDGER_CRASH_PHASE"
	ledgerCrashState = "TOLLARCH_TEST_LEDGER_CRASH_STATE"
	ledgerCrashURL   = "TOLLARCH_TEST_LEDGER_CRASH_URL"
	ledgerTestCost   = 25 // 11 × 1 + 7 × 2 µ$
)

type ledgerTestStore struct {
	access.Store
	before    func(int) error
	after     func(int) error
	preCommit func(context.Context, *sql.Tx) error
	calls     int
}

func (s *ledgerTestStore) WithTx(ctx context.Context, fn func(*sql.Tx) error) error {
	if s.before == nil && s.after == nil && s.preCommit == nil {
		return s.Store.WithTx(ctx, fn)
	}
	s.calls++
	if s.before != nil {
		if err := s.before(s.calls); err != nil {
			return err
		}
	}
	if err := s.Store.WithTx(ctx, func(tx *sql.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		if s.preCommit != nil {
			return s.preCommit(ctx, tx)
		}
		return nil
	}); err != nil {
		return err
	}
	if s.after != nil {
		return s.after(s.calls)
	}
	return nil
}

func newLedgerTestGateway(t *testing.T, state, upstream string, fault *ledgerTestStore) *Gateway {
	t.Helper()
	cfg := &config.Config{
		Database: state,
		Users:    map[string]config.User{"alice": {Groups: []string{"test"}}},
		Groups:   map[string]config.Group{"test": {Allow: []string{"model:*"}}},
		Keys:     []config.Key{{User: "alice", Key: "test-member-key"}},
	}
	ledger := meter.New()
	g := New(cfg, nil, ledger, catalog.New())
	t.Cleanup(func() {
		g.Bus.Wait()
		_ = ledger.Close()
		_ = g.Access.Close()
	})
	if err := g.Access.UseStore(state); err != nil {
		t.Fatal(err)
	}
	st := g.Access.Store()
	var attach meter.LedgerStore = st
	if fault != nil {
		fault.Store = st
		attach = fault
	}
	if err := ledger.AttachStore(attach); err != nil {
		t.Fatal(err)
	}
	in, out := int64(1_000_000), int64(2_000_000)
	g.channels.rows = []Channel{{
		ID: "ledger-test", Name: "ledger-test", BaseURL: upstream + "/v1", Proxy: "direct",
		PublicModel: "ledger-test", UpstreamModel: "ledger-test", Protocol: string(chatAPI),
		Enabled: true, Revision: 1,
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &in, OutputMicrodollarsPer1M: &out},
	}}
	return g
}

func ledgerTestRequest(g *Gateway) *httptest.ResponseRecorder {
	return sendLedgerTestRequest(g, g.Handler())
}

func sendLedgerTestRequest(g *Gateway, handler http.Handler) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"managed/ledger-test","messages":[{"role":"user","content":"test"}]}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-member-key")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	g.Bus.Wait()
	return rec
}

func TestLedgerCrashRecovery(t *testing.T) {
	if phase := os.Getenv(ledgerCrashPhase); phase != "" {
		fault := &ledgerTestStore{}
		g := newLedgerTestGateway(t, os.Getenv(ledgerCrashState), os.Getenv(ledgerCrashURL), fault)
		kill := func() error {
			rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{})
			if err != nil || len(rows) != 1 {
				return fmt.Errorf("crash point ledger: %d rows, %w", len(rows), err)
			}
			fmt.Printf("ledger-crash-row %s %s\n", rows[0].RequestID, rows[0].ID)
			return syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
		fault.before = func(n int) error {
			if phase == "after_upstream_acceptance" && n == 2 {
				return kill()
			}
			return nil
		}
		fault.after = func(n int) error {
			if (phase == "after_intent_commit" && n == 1) || (phase == "after_settlement_commit" && n == 2) {
				return kill()
			}
			return nil
		}
		rec := ledgerTestRequest(g)
		t.Fatalf("crash point %s was not reached: status=%d body=%s", phase, rec.Code, rec.Body.String())
	}

	for _, tc := range []struct {
		phase string
		hits  int32
		paid  bool
	}{
		{"after_intent_commit", 0, false},
		{"after_upstream_acceptance", 1, false},
		{"after_settlement_commit", 1, true},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				poolReply(chatAPI)(w, r)
			}))
			defer upstream.Close()
			state := filepath.Join(t.TempDir(), "state.json")
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLedgerCrashRecovery$")
			cmd.Env = append(os.Environ(), ledgerCrashPhase+"="+tc.phase, ledgerCrashState+"="+state,
				ledgerCrashURL+"="+upstream.URL, "TOLLARCH_ALLOW_LOOPBACK_EGRESS=1")
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			marker := strings.Fields(string(output))
			if ctx.Err() != nil || !errors.As(err, &exit) || exit.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL ||
				len(marker) != 3 || marker[0] != "ledger-crash-row" {
				t.Fatalf("expected crash marker and SIGKILL, got %v: %s", err, output)
			}
			if got := hits.Load(); got != tc.hits {
				t.Fatalf("upstream hits before restart=%d, want %d", got, tc.hits)
			}
			g := newLedgerTestGateway(t, state, upstream.URL, nil)
			rows, err := g.Access.QueryUsageHistory(ctx, access.UsageFilter{RequestID: marker[1]})
			if err != nil || len(rows) != 1 || rows[0].ID != marker[2] {
				t.Fatalf("restart did not recover the original row: %+v, %v", rows, err)
			}
			row := rows[0]
			spend, err := g.Ledger.UserMonthlyMicrodollars(ctx, "alice", row.CreatedAt.Format("2006-01"))
			if err != nil {
				t.Fatal(err)
			}
			if tc.paid {
				if row.Status != "ok" || row.CostPending || row.Microdollars == nil || *row.Microdollars != ledgerTestCost ||
					spend.SpentMicrodollars != ledgerTestCost || spend.SettledRows != 1 || spend.PendingCostRows != 0 {
					t.Fatalf("committed settlement changed after restart: %+v, spend=%+v", row, spend)
				}
			} else if row.Status != "unknown" || !row.CostPending || row.Microdollars != nil || row.ErrorCode != "settlement_interrupted" ||
				spend.SettledRows != 0 || spend.PendingCostRows != 1 || !spend.SpentIsLowerBound {
				t.Fatalf("interrupted intent not recovered as unknown: %+v, spend=%+v", row, spend)
			}
			if got := hits.Load(); got != tc.hits {
				t.Fatalf("upstream hits after restart=%d, want %d", got, tc.hits)
			}
		})
	}
}

func TestLedgerSettlementRetryKeepsOriginalRow(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	for _, failures := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d_write_failures", failures), func(t *testing.T) {
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				poolReply(chatAPI)(w, r)
			}))
			defer upstream.Close()
			fault := &ledgerTestStore{}
			g := newLedgerTestGateway(t, filepath.Join(t.TempDir(), "state.json"), upstream.URL, fault)
			var original access.LedgerEvent
			fault.after = func(n int) error {
				if n == 1 {
					rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{Status: "pending"})
					if err != nil || len(rows) != 1 {
						return fmt.Errorf("expected one committed intent: %d rows, %w", len(rows), err)
					}
					original = rows[0]
				}
				return nil
			}
			remaining := failures
			fault.preCommit = func(ctx context.Context, tx *sql.Tx) error {
				if original.ID == "" {
					return nil
				}
				var status string
				if err := tx.QueryRowContext(ctx, `SELECT status FROM ledger_events WHERE id = ?`, original.ID).Scan(&status); err != nil {
					return err
				}
				if status == "ok" && remaining > 0 {
					remaining--
					return errors.New("injected settlement write failure")
				}
				return nil
			}
			rec := ledgerTestRequest(g)
			if rec.Code != http.StatusOK || hits.Load() != 1 || original.RequestID == "" || original.RequestID != rec.Header().Get("X-Tollarch-Request-Id") {
				t.Fatalf("request did not reach the upstream once: status=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body.String())
			}
			rows, err := g.Access.QueryUsageHistory(context.Background(), access.UsageFilter{RequestID: original.RequestID})
			if err != nil || len(rows) != 1 || rows[0].ID != original.ID {
				t.Fatalf("settlement retry must keep exactly the original row: %+v, %v", rows, err)
			}
			row := rows[0]
			if failures == 1 {
				if row.Status != "ok" || row.CostPending || row.Microdollars == nil || *row.Microdollars != ledgerTestCost {
					t.Fatalf("recoverable write left the original row unsettled: %+v", row)
				}
			} else if row.Status != "pending" || !row.CostPending || row.Microdollars != nil {
				t.Fatalf("failed retry changed the unresolved intent: %+v", row)
			}
		})
	}
}

func TestWave2_ManagedFailoverCostAttributionAndRestart(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEYS", "k2:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=,k1:AQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQE=")

	for _, tc := range []struct {
		name, wantStatus        string
		standbyStatus, wantHTTP int
	}{
		{"standby_200_ok", "ok", http.StatusOK, http.StatusOK},
		{"standby_429_with_usage", "error", http.StatusTooManyRequests, http.StatusTooManyRequests},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var primaryHits, standbyHits atomic.Int32
			const primaryKey = "tla_w2_attr_primary_test_only_001"
			const standbyKey = "tla_w2_attr_standby_test_only_002"

			// 首选部署 A：OpenAI Chat 供应商，返回无用量的 429。
			primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer "+primaryKey {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				primaryHits.Add(1)
				w.Header().Set("Retry-After", "30")
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited without usage"}}`))
			}))
			defer primarySrv.Close()

			// 备选部署 B：Anthropic Messages 供应商，配置不同费率并返回 120 输入 + 30 输出 token。
			standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("x-api-key") != standbyKey {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				standbyHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if tc.standbyStatus == http.StatusTooManyRequests {
					w.WriteHeader(http.StatusTooManyRequests)
					_, _ = w.Write([]byte(`{"type":"error","error":{"type":"rate_limit_error","message":"rate limited after usage"},"usage":{"input_tokens":120,"output_tokens":30}}`))
					return
				}
				_, _ = w.Write([]byte(`{"id":"msg-w2-standby","type":"message","role":"assistant","content":[{"type":"text","text":"ok from anthropic standby"}],"stop_reason":"end_turn","usage":{"input_tokens":120,"output_tokens":30}}`))
			}))
			defer standbySrv.Close()

			statePath := filepath.Join(t.TempDir(), "state.json")
			var currentGW *reconciliationGateway
			t.Cleanup(func() {
				if currentGW != nil {
					currentGW.Bus.Wait()
					_ = currentGW.Ledger.Close()
					_ = currentGW.Access.Close()
				}
			})
			openGW := func() (*reconciliationGateway, *http.Cookie) {
				gw := newFailureReconciliationGateway(t, statePath, nil)
				if err := gw.LoadChannels(); err != nil {
					t.Fatalf("LoadChannels: %v", err)
				}
				currentGW = gw
				return gw, failureReconciliationCookie(t, gw)
			}

			g, adminCookie := openGW()
			aliceAPIKey, _, err := g.Access.CreateKey("alice", "alice-failover-attr")
			if err != nil {
				t.Fatal(err)
			}
			const monthlyLimitMicro = int64(1_000_000)
			if rec := failureReconciliationRequest(t, g, http.MethodPut, "/admin/api/limits/groups/admins", adminCookie, "",
				`{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":1000000}]}`); rec.Code != http.StatusOK {
				t.Fatalf("configure monthly limit: %d %s", rec.Code, rec.Body.String())
			}

			// 部署 A 费率 1M/2M µ$/1M（若按 A 计价为 180 µ$）；部署 B 费率 3M/15M µ$/1M（按 B 计价为 810 µ$ = 0.000810 USD）。
			createAndEnableConn := func(connID, prov, baseURL, apiKey, depID, proto, upModel string, inRate, outRate int64, prio int32) {
				t.Helper()
				dep := func(enabled bool, rev int) map[string]any {
					m := map[string]any{"id": depID, "name": "Dep " + depID, "protocol": proto, "public_model": "w2-failover-chat",
						"upstream_model": upModel, "priority": prio, "enabled": enabled,
						"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": inRate, "output_microdollars_per_1m": outRate}}
					if rev > 0 {
						m["revision"] = rev
					}
					return m
				}
				cRaw, _ := json.Marshal(map[string]any{"id": connID, "provider": prov, "name": "Conn " + connID, "base_url": baseURL, "api_key": apiKey, "deployments": []map[string]any{dep(false, 0)}})
				if rec := failureReconciliationRequest(t, g, http.MethodPost, "/admin/api/connections", adminCookie, "", string(cRaw)); rec.Code != http.StatusCreated {
					t.Fatalf("create %s: %d %s", connID, rec.Code, rec.Body.String())
				}
				eRaw, _ := json.Marshal(map[string]any{"id": connID, "provider": prov, "name": "Conn " + connID, "base_url": baseURL, "revision": 1, "deployments": []map[string]any{dep(true, 1)}})
				if rec := failureReconciliationRequest(t, g, http.MethodPut, "/admin/api/connections/"+connID, adminCookie, "", string(eRaw)); rec.Code != http.StatusOK {
					t.Fatalf("enable %s: %d %s", connID, rec.Code, rec.Body.String())
				}
			}

			createAndEnableConn("conn-openai-a", "vendor-alpha", primarySrv.URL+"/v1", primaryKey, "dep-openai-a", "openai-chat", "gpt-4o-mini", 1_000_000, 2_000_000, 20)
			createAndEnableConn("conn-anthropic-b", "vendor-beta", standbySrv.URL, standbyKey, "dep-anthropic-b", "anthropic", "claude-sonnet-4-5", 3_000_000, 15_000_000, 10)

			reqID := callFailureReconciliationModel(t, g, aliceAPIKey, "managed/w2-failover-chat", tc.wantHTTP)
			if primaryHits.Load() != 1 || standbyHits.Load() != 1 {
				t.Fatalf("expected primaryHits=1 standbyHits=1, got primary=%d standby=%d", primaryHits.Load(), standbyHits.Load())
			}

			const wantMicro, wantUSD = int64(810), "0.000810"
			verifyAllViews := func(gw *reconciliationGateway, stage string) {
				t.Helper()
				ctx := context.Background()
				allRows, err := gw.Access.QueryUsageHistory(ctx, access.UsageFilter{})
				if err != nil || len(allRows) != 1 {
					t.Fatalf("%s: expected 1 ledger row, got %+v err=%v", stage, allRows, err)
				}
				ev := allRows[0]
				if ev.RequestID != reqID || ev.Status != tc.wantStatus || ev.Plugin != "channel-dep-anthropic-b" ||
					ev.ChannelID != "conn-anthropic-b" || ev.DeploymentID != "dep-anthropic-b" ||
					ev.UpstreamModel != "claude-sonnet-4-5" || ev.Protocol != "anthropic" ||
					ev.InputTokens == nil || *ev.InputTokens != 120 || ev.OutputTokens == nil || *ev.OutputTokens != 30 ||
					ev.Microdollars == nil || *ev.Microdollars != wantMicro || ev.CostPending || ev.PriceSource != "rate_card" {
					t.Fatalf("%s: settled ledger row mismatch: %+v", stage, ev)
				}
				var attempts []meter.Attempt
				if err := json.Unmarshal([]byte(ev.AttemptsJSON), &attempts); err != nil || len(attempts) != 2 ||
					attempts[0].ConnectionID != "conn-openai-a" || attempts[0].DeploymentID != "dep-openai-a" || attempts[0].HTTPStatus != http.StatusTooManyRequests || len(attempts[0].Dims) != 0 ||
					attempts[1].ConnectionID != "conn-anthropic-b" || attempts[1].DeploymentID != "dep-anthropic-b" || attempts[1].HTTPStatus != tc.standbyStatus || len(attempts[1].Dims) != 2 {
					t.Fatalf("%s: attempts mismatch: %+v err=%v", stage, attempts, err)
				}
				recent := mustLedgerRecent(t, gw.Ledger, "alice", 10)
				if len(recent) != 1 || recent[0].DeploymentID != "dep-anthropic-b" || recent[0].ChannelID != "conn-anthropic-b" ||
					recent[0].Plugin != "channel-dep-anthropic-b" || recent[0].UpstreamModel != "claude-sonnet-4-5" || len(recent[0].Attempts) != 2 {
					t.Fatalf("%s: Ledger.Recent mismatch: %+v", stage, recent)
				}

				month := ev.CreatedAt.UTC().Format("2006-01")
				for _, chk := range []struct {
					scope meter.SpendScope
					want  int64
					rows  int
				}{
					{meter.SpendScope{Month: month, DeploymentID: "dep-openai-a"}, 0, 0},
					{meter.SpendScope{Month: month, DeploymentID: "dep-anthropic-b"}, wantMicro, 1},
					{meter.SpendScope{Month: month, ChannelID: "conn-openai-a"}, 0, 0},
					{meter.SpendScope{Month: month, ChannelID: "conn-anthropic-b"}, wantMicro, 1},
					{meter.SpendScope{Month: month, UserID: "alice"}, wantMicro, 1},
					{meter.SpendScope{Month: month}, wantMicro, 1},
				} {
					got, err := gw.Ledger.MonthlySpendMicrodollars(ctx, chk.scope)
					if err != nil || got.SpentMicrodollars != chk.want || got.SettledRows != chk.rows {
						t.Fatalf("%s: scope %+v spend=%+v err=%v, want %d/%d", stage, chk.scope, got, err, chk.want, chk.rows)
					}
				}

				frows, cols := failureReconciliationFOCUSCSV(t, gw, month)
				frow, ok := frows[reqID]
				if !ok || len(frows) != 1 ||
					frow[cols["ProviderName"]] != "channel-dep-anthropic-b" || frow[cols["ResourceId"]] != "dep-anthropic-b" ||
					frow[cols["x_tollarch_deployment_id"]] != "dep-anthropic-b" || frow[cols["ConsumedQuantity"]] != "150" ||
					frow[cols["ListCost"]] != wantUSD || frow[cols["BilledCost"]] != wantUSD || frow[cols["EffectiveCost"]] != wantUSD ||
					frow[cols["BillingCurrency"]] != "USD" || frow[cols["x_tollarch_status"]] != tc.wantStatus || frow[cols["x_tollarch_cost_pending"]] != "false" {
					t.Fatalf("%s: FOCUS row mismatch: %v", stage, frows)
				}

				// 验证 /admin/api/overview：总金额与 by_plugin 仅归属备选部署 B，不包含首选部署 A。
				wantErrors := 0
				if tc.wantStatus == "error" {
					wantErrors = 1
				}
				overviewRec := failureReconciliationRequest(t, gw, http.MethodGet, "/admin/api/overview", failureReconciliationCookie(t, gw), "", "")
				var overview struct {
					Calls           int                `json:"calls"`
					Errors          int                `json:"errors"`
					Cost            map[string]float64 `json:"cost"`
					PendingCostRows int                `json:"pending_cost_rows"`
					ByPlugin        []struct {
						Plugin string `json:"plugin"`
						Calls  int    `json:"calls"`
						Errors int    `json:"errors"`
					} `json:"by_plugin"`
				}
				if err := json.Unmarshal(overviewRec.Body.Bytes(), &overview); err != nil || overviewRec.Code != http.StatusOK ||
					overview.Calls != 1 || overview.Errors != wantErrors ||
					usdToMicrodollarsInt(overview.Cost["USD"]) != wantMicro || overview.PendingCostRows != 0 ||
					len(overview.ByPlugin) != 1 || overview.ByPlugin[0].Plugin != "channel-dep-anthropic-b" ||
					overview.ByPlugin[0].Calls != 1 || overview.ByPlugin[0].Errors != wantErrors {
					t.Fatalf("%s: /admin/api/overview mismatch: status=%d err=%v body=%+v", stage, overviewRec.Code, err, overview)
				}

				// 验证 /admin/api/audit.csv：plugin、upstream_model 与 cost_USD 全部归属备选部署 B。
				auditRows, auditCols := failureReconciliationAuditCSV(t, gw)
				arow, ok := auditRows[reqID]
				if !ok || len(auditRows) != 1 {
					t.Fatalf("%s: /admin/api/audit.csv rows mismatch: %v", stage, auditRows)
				}
				auditCostUSD, parseErr := strconv.ParseFloat(arow[auditCols["cost_USD"]], 64)
				if parseErr != nil || usdToMicrodollarsInt(auditCostUSD) != wantMicro ||
					arow[auditCols["plugin"]] != "channel-dep-anthropic-b" ||
					arow[auditCols["upstream_model"]] != "claude-sonnet-4-5" ||
					arow[auditCols["status"]] != tc.wantStatus ||
					arow[auditCols["cost_pending"]] != "false" {
					t.Fatalf("%s: /admin/api/audit.csv attribution/cost mismatch: row=%v err=%v", stage, arow, parseErr)
				}

				// 验证 /v1/me/limits：用户消费总额与月度限额扣减仅按备选部署 B 计一次，不重复计费。
				limitsRec := failureReconciliationRequest(t, gw, http.MethodGet, "/v1/me/limits", nil, aliceAPIKey, "")
				var limits meLimitsResponse
				if err := json.Unmarshal(limitsRec.Body.Bytes(), &limits); err != nil || limitsRec.Code != http.StatusOK ||
					limits.SpentMicrodollars != wantMicro || limits.PendingCostRows != 0 || len(limits.Limits) != 1 ||
					limits.Limits[0].Spent == nil || *limits.Limits[0].Spent != wantMicro ||
					limits.Limits[0].Remaining == nil || *limits.Limits[0].Remaining != monthlyLimitMicro-wantMicro {
					t.Fatalf("%s: /v1/me/limits mismatch: status=%d err=%v body=%+v", stage, limitsRec.Code, err, limits)
				}
			}

			verifyAllViews(g, "before_restart")
			g.Bus.Wait()
			_ = g.Ledger.Close()
			_ = g.Access.Close()
			currentGW = nil
			g2, _ := openGW()
			verifyAllViews(g2, "after_restart")
		})
	}
}
