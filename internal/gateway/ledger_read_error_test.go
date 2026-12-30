package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestLedgerReadErrorVisibleAcrossEndpoints(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	g, router, admin, member := newSelfhostSecurityEnv(t, "https://portal.example.test")
	defer g.Access.Close()

	group := g.Cfg.Groups["eng"]
	group.Budget = map[string]float64{"USD": 10}
	g.Cfg.Groups["eng"] = group

	st := g.Access.SQLiteStore()
	db := st.DB()
	if err := g.Ledger.AttachStore(st); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	first := time.Date(now.Year(), now.Month(), 1, 1, 0, 0, 0, time.UTC)
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")

	oneUSD := int64(1_000_000)
	g.Ledger.Record(meter.Row{
		Time:         first,
		RequestID:    "req-spend1c-mem",
		User:         "bob",
		Capability:   "tool:sample",
		Status:       "ok",
		Microdollars: &oneUSD,
		Currency:     "USD",
		PriceSource:  "rate_card",
	})
	if _, err := db.ExecContext(ctx, `
		INSERT INTO ledger_events (
			id, request_id, user_id, capability, status, microdollars, currency,
			price_source, cost_pending, latency_ms, dims_json, created_at
		) VALUES (
			'spend1c-db-only', 'req-spend1c-db', 'bob', 'tool:sample', 'ok', 8000000, 'USD',
			'rate_card', 0, 12, '[]', ?
		)
	`, first.Add(time.Minute).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	if _, err := g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{
		ID:         "spend1c-pending",
		RequestID:  "req-spend1c-pending",
		UserID:     "bob",
		Capability: "tool:sample",
		CreatedAt:  first.Add(2 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}

	doReq := func(path string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil)
		switch {
		case strings.HasPrefix(path, "/admin/"):
			r.AddCookie(admin)
		case strings.HasPrefix(path, "/portal/"):
			r.AddCookie(member)
		default:
			r.Header.Set("Authorization", "Bearer "+g.Cfg.Keys[1].Key)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}

	assertUnavailable := func(t *testing.T, path string) {
		t.Helper()
		w := doReq(path)
		if w.Code != http.StatusServiceUnavailable {
			t.Fatalf("GET %s = %d, want 503; body=%s", path, w.Code, w.Body.String())
		}
		if w.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("GET %s missing X-Tollarch-Request-Id", path)
		}
		if ct := w.Header().Get("Content-Type"); strings.Contains(ct, "text/csv") {
			t.Fatalf("GET %s returned CSV content-type on error: %q", path, ct)
		}
		body := w.Body.String()
		if !strings.Contains(body, "ledger_unavailable") {
			t.Fatalf("GET %s missing ledger_unavailable in body: %s", path, body)
		}
		for _, leak := range []string{"ledger_events_broken", "no such table", "converting driver.Value"} {
			if strings.Contains(body, leak) {
				t.Fatalf("GET %s leaked storage detail %q: %s", path, leak, body)
			}
		}
	}

	assertDegraded200 := func(t *testing.T, path, nullField, flagField string) {
		t.Helper()
		w := doReq(path)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d, want 200 degraded; body=%s", path, w.Code, w.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("GET %s invalid JSON: %v", path, err)
		}
		if body[nullField] != nil {
			t.Fatalf("GET %s %s = %v, want null on ledger failure", path, nullField, body[nullField])
		}
		if unavailable, _ := body[flagField].(bool); !unavailable {
			t.Fatalf("GET %s %s = %v, want true", path, flagField, body[flagField])
		}
	}

	// Healthy baseline check.
	if w := doReq("/v1/me/limits"); w.Code != http.StatusOK {
		t.Fatalf("healthy /v1/me/limits = %d: %s", w.Code, w.Body.String())
	}
	if w := doReq("/admin/api/audit.csv"); w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("healthy /admin/api/audit.csv = %d ct=%q", w.Code, w.Header().Get("Content-Type"))
	}

	scanEndpoints := []string{
		"/v1/me/limits",
		"/portal/api/usage?n=1",
		"/portal/api/usage/daily",
		"/admin/api/usage",
		"/admin/api/overview?from=" + tomorrow + "&to=" + tomorrow,
		"/admin/api/audit",
		"/admin/api/audit.csv",
		"/admin/api/people",
	}

	// Fault 1: mid-scan failure on the first row.
	if _, err := db.ExecContext(ctx, `UPDATE ledger_events SET latency_ms = 'bad' WHERE request_id = 'req-spend1c-mem'`); err != nil {
		t.Fatal(err)
	}
	for _, ep := range scanEndpoints {
		assertUnavailable(t, ep)
	}
	assertDegraded200(t, "/portal/api/me", "budgets", "budgets_unavailable")
	assertDegraded200(t, "/portal/api/models", "soft_budget", "soft_budget_unavailable")

	// Fault 2: table missing (also verify /v1/me/limits without group budget still fails closed).
	if _, err := db.ExecContext(ctx, `UPDATE ledger_events SET latency_ms = 5 WHERE request_id = 'req-spend1c-mem'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `ALTER TABLE ledger_events RENAME TO ledger_events_broken`); err != nil {
		t.Fatal(err)
	}
	// With group budget still present, /portal/api/me/limits also fails closed on missing table.
	assertUnavailable(t, "/portal/api/me/limits")
	group.Budget = nil
	g.Cfg.Groups["eng"] = group
	for _, ep := range scanEndpoints {
		assertUnavailable(t, ep)
	}
	assertDegraded200(t, "/portal/api/me", "budgets", "budgets_unavailable")
	{
		w := doReq("/admin/api/channels")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /admin/api/channels = %d, want 200 degraded; body=%s", w.Code, w.Body.String())
		}
		var chBody struct {
			Stats30d adminModelsOverview30d `json:"stats_30d"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &chBody); err != nil {
			t.Fatalf("GET /admin/api/channels invalid JSON: %v", err)
		}
		if chBody.Stats30d.Available || chBody.Stats30d.Requests != nil {
			t.Fatalf("GET /admin/api/channels stats_30d = %+v, want unavailable degraded overview", chBody.Stats30d)
		}
	}

	// Recovery: restore table and verify all 3 rows and $9 return cleanly.
	if _, err := db.ExecContext(ctx, `ALTER TABLE ledger_events_broken RENAME TO ledger_events`); err != nil {
		t.Fatal(err)
	}
	group.Budget = map[string]float64{"USD": 10}
	g.Cfg.Groups["eng"] = group

	w := doReq("/v1/me/limits")
	if w.Code != http.StatusOK {
		t.Fatalf("recovered /v1/me/limits = %d: %s", w.Code, w.Body.String())
	}
	var limitsResp struct {
		SpentMicrodollars int64 `json:"spent_microdollars"`
		PendingCostRows   int   `json:"pending_cost_rows"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &limitsResp); err != nil {
		t.Fatal(err)
	}
	if limitsResp.SpentMicrodollars != 9_000_000 || limitsResp.PendingCostRows != 1 {
		t.Fatalf("recovered /v1/me/limits = %+v, want spent=9000000 pending=1", limitsResp)
	}

	meW := doReq("/portal/api/me")
	if meW.Code != http.StatusOK {
		t.Fatalf("recovered /portal/api/me = %d: %s", meW.Code, meW.Body.String())
	}
	var meBody map[string]any
	if err := json.Unmarshal(meW.Body.Bytes(), &meBody); err != nil {
		t.Fatal(err)
	}
	if _, exists := meBody["budgets_unavailable"]; exists {
		t.Fatalf("recovered /portal/api/me should omit budgets_unavailable: %v", meBody)
	}
}
