package gateway

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestServiceAccountAdminUsageAndCSV(t *testing.T) {
	t.Parallel()
	f := newSvcFixture(t)
	if err := f.g.Ledger.AttachStore(f.g.Access.SQLiteStore()); err != nil {
		t.Fatal(err)
	}
	id, key, _ := f.createIssue("eng")
	f.call("kb", "mock/echo", 200)
	f.call(key.Key, "mock/echo", 200)
	overview := svcJSON[struct {
		ActivePeople int `json:"active_people"`
	}](t, f.req("GET", "/admin/api/overview", "", "", f.admin, 200))
	if overview.ActivePeople != 1 {
		t.Fatalf("active people = %d, want 1", overview.ActivePeople)
	}
	usage := svcJSON[map[string][]struct {
		meter.Total
		Kind string `json:"principal_kind"`
	}](t, f.req("GET", "/admin/api/usage", "", "", f.admin, 200))
	for field, want := range map[string][2]string{
		"by_user": {"bob", "human"}, "by_user_capability": {"bob", "human"},
		"by_service_account": {id, "service"}, "by_service_account_capability": {id, "service"},
	} {
		rows := usage[field]
		if len(rows) != 1 || rows[0].User != want[0] || rows[0].Kind != want[1] || rows[0].Calls != 1 || (strings.HasSuffix(field, "capability") && rows[0].Capability != "model:mock/echo") {
			t.Fatalf("incorrect totals for %s: %+v", field, rows)
		}
	}
	w := f.req("GET", "/admin/api/usage/export.csv", "", "", f.admin, 200)
	rows, err := csv.NewReader(w.Body).ReadAll()
	if err != nil || len(rows) != 3 {
		t.Fatalf("expected header and two CSV rows: %v", err)
	}
	cols := indexCSVColumns(rows[0])
	kinds := map[string]string{}
	for _, row := range rows[1:] {
		kinds[row[cols["x_tollarch_user_id"]]] = row[cols["x_tollarch_principal_kind"]]
	}
	if !maps.Equal(kinds, map[string]string{"bob": "human", id: "service"}) {
		t.Fatalf("CSV attribution: %v", kinds)
	}
}

// Tests of a provider stand beside what a member spent, as on Overview and Members.
func TestAdminUsageKeepsProviderTestsApart(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		record := func(id, user, capability string, micros *int64) {
			t.Helper()
			row := meter.Row{Time: time.Now(), RequestID: id, User: user, Capability: capability, Status: "ok", CostPending: micros == nil}
			if micros != nil {
				row.Microdollars, row.Currency, row.PriceSource = micros, "USD", "rate_card"
				row.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", Cost: float64(*micros) / 1e6, PriceStatus: "known"}}
			}
			if err := e.g.Ledger.Record(row); err != nil {
				t.Fatal(err)
			}
		}
		micros := func(n int64) *int64 { return &n }
		record("model", "alice", "model:mock/echo", micros(1_250_000))
		record("model-unknown", "alice", "model:mock/echo", nil)
		record("test", "alice", meter.ProbeCapability+"dep", micros(500_000))
		record("test-unknown", "alice", meter.ProbeCapability+"dep", nil)
		record("only-test", "carol", meter.ProbeCapability+"dep", micros(250_000))
		// 0.1 and 0.2 are not 0.3 when they are added as fractions.
		for i, capability := range []string{"model:mock/echo", meter.ProbeCapability + "dep"} {
			record(fmt.Sprint("tenth-", i), "dave", capability, micros(100_000))
			record(fmt.Sprint("fifth-", i), "dave", capability, micros(200_000))
		}

		w := limitsResponse(e, "GET", "/admin/api/usage", "alice", "", "")
		var usage map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &usage); w.Code != http.StatusOK || err != nil {
			t.Fatalf("%d %s (%v)", w.Code, w.Body, err)
		}
		for field, want := range map[string]string{
			"by_user": `[{"calls":4,"cost":{"USD":1.25},"pending_cost_rows":1,"principal_kind":"human","quantities":{"input_tokens":20},"test_cost":{"USD":0.5},"user":"alice"},` +
				`{"calls":1,"cost":{},"pending_cost_rows":0,"principal_kind":"human","quantities":{"input_tokens":10},"test_cost":{"USD":0.25},"user":"carol"},` +
				`{"calls":4,"cost":{"USD":0.3},"pending_cost_rows":0,"principal_kind":"human","quantities":{"input_tokens":40},"test_cost":{"USD":0.3},"user":"dave"}]`,
			"by_user_capability": `[{"calls":2,"capability":"channel:probe/dep","cost":{"USD":0.5},"pending_cost_rows":1,"principal_kind":"human","quantities":{"input_tokens":10},"user":"alice"},` +
				`{"calls":2,"capability":"model:mock/echo","cost":{"USD":1.25},"pending_cost_rows":1,"principal_kind":"human","quantities":{"input_tokens":10},"user":"alice"},` +
				`{"calls":1,"capability":"channel:probe/dep","cost":{"USD":0.25},"pending_cost_rows":0,"principal_kind":"human","quantities":{"input_tokens":10},"user":"carol"},` +
				`{"calls":2,"capability":"channel:probe/dep","cost":{"USD":0.3},"pending_cost_rows":0,"principal_kind":"human","quantities":{"input_tokens":20},"user":"dave"},` +
				`{"calls":2,"capability":"model:mock/echo","cost":{"USD":0.3},"pending_cost_rows":0,"principal_kind":"human","quantities":{"input_tokens":20},"user":"dave"}]`,
		} {
			var rows []map[string]any
			if err := json.Unmarshal(usage[field], &rows); err != nil {
				t.Fatal(err)
			}
			if got, _ := json.Marshal(rows); string(got) != want {
				t.Errorf("%s:\n got %s\nwant %s", field, got, want)
			}
		}

		limit := int64(1_500_000)
		if soft, err := e.g.Ledger.CheckSoftBudget(t.Context(), meter.SpendScope{UserID: "alice"}, &limit); err != nil ||
			soft.State != meter.BudgetWarning80 || soft.SpentMicrodollars != 1_250_000 || soft.PendingCostRows != 1 {
			t.Errorf("soft budget with tests beside it: %+v, %v", soft, err)
		}
	})
}

func indexCSVColumns(header []string) map[string]int {
	idx := make(map[string]int, len(header))
	for i, col := range header {
		idx[col] = i
	}
	return idx
}

func TestW2C_FocusCSVExportColumnsTruthAndFormulaGuard(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.g.Cfg.Profile = "selfhost"
	e.g.Cfg.Keys = append(e.g.Cfg.Keys, config.Key{Key: "pk-admin-key-TEST_ONLY_MARKER", User: "alice", Name: "alice-cli"})
	e.g.Access = access.New(e.g.Cfg)
	attachTempSQLiteStore(t, e, true)
	statsSession(t, e)

	// 1. S6 admin identity matrix + 405 enforcement (INV-10).
	for _, route := range []struct{ method, path string }{
		{"GET", "/admin/api/usage/export.csv"},
		{"GET", "/admin/api/usage/billing?month=2026-12"},
		{"GET", "/admin/api/billing-groups/bob"},
		{"PUT", "/admin/api/billing-groups/bob"},
	} {
		for _, caller := range []struct {
			user, key string
			want      int
		}{
			{want: http.StatusUnauthorized},
			{user: "bob", want: http.StatusForbidden},
			{key: "kb", want: http.StatusForbidden},
			{key: "pk-admin-key-TEST_ONLY_MARKER", want: http.StatusForbidden},
		} {
			w := limitsRequest(t, e, route.method, route.path, caller.user, caller.key, "{}", caller.want)
			if got := w.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("%s %s (%d): Cache-Control = %q, want no-store", route.method, route.path, w.Code, got)
			}
		}
	}

	// Non-GET returns 405.
	postReq := httptest.NewRequest(http.MethodPost, "/admin/api/usage/export.csv", nil)
	postRec := httptest.NewRecorder()
	e.g.handleUsageExportFOCUS(postRec, postReq)
	if postRec.Code != http.StatusMethodNotAllowed || postRec.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("POST FOCUS export = %d, want 405", postRec.Code)
	}

	// Bad filter query parameters return 400 with X-Tollarch-Request-Id.
	aliceCookie := issueSessionCookie(t, e.g, "alice", time.Hour)
	for _, badURL := range []string{
		"/admin/api/usage/export.csv?month=not-a-month",
		"/admin/api/usage/export.csv?limit=0",
		"/admin/api/usage/export.csv?from=invalid-date",
		"/admin/api/usage/export.csv?unallocated=1",
		"/admin/api/usage/export.csv?unallocated=treu",
		"/admin/api/usage/export.csv?team_id=eng",
		"/admin/api/usage/billing?month=2026-12&team_id=eng",
		"/admin/api/usage?team_id=eng",
	} {
		badReq := httptest.NewRequest(http.MethodGet, badURL, nil)
		badReq.AddCookie(aliceCookie)
		badRec := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(badRec, badReq)
		if badRec.Code != http.StatusBadRequest || badRec.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("%s = %d, want 400 with request id", badURL, badRec.Code)
		}
	}

	// 2. Seed paid, explicit $0 free, unknown-cost, and formula-injection rows into SQLite Store.
	ctx := context.Background()
	st := e.g.Access.Store()
	baseTime := time.Date(2026, 12, 3, 14, 0, 0, 0, time.UTC)
	kindHuman := "human"
	groupMal := "=CMD|' /C calc'!A0"
	runMal := "\t=IMPORTXML(\"https://example.com\",\"//a\")"

	// Paid rate_card row: 1,234,567 microdollars -> "1.234567"
	attPaid, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{
		RequestID:      "req-w2c-focus-paid",
		UserID:         "+SUM(1,2)",
		KeyID:          "tla_secret_should_mask_TEST_ONLY_MARKER_1234",
		Capability:     "model:managed/pro",
		Plugin:         "channel-openai",
		ChannelID:      "ch-openai",
		DeploymentID:   "-dep-evil",
		RequestedModel: " =HYPERLINK(\"http://bad\")",
		UpstreamModel:  "gpt-4o",
		Protocol:       "openai-chat",
		PrincipalKind:  &kindHuman,
		BillingGroupID: &groupMal,
		RunID:          &runMal,
		CreatedAt:      baseTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	inPaid, outPaid, paidMicro := int64(1000), int64(500), int64(1_234_567)
	http200 := 200
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID:           attPaid,
		Status:       "succeeded",
		HTTPStatus:   &http200,
		InputTokens:  &inPaid,
		OutputTokens: &outPaid,
		Microdollars: &paidMicro,
		Currency:     "USD",
		PriceSource:  "rate_card",
		LatencyMS:    220,
		SettledAt:    baseTime.Add(220 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// Explicit $0 free rate_card row -> "0.000000"
	attFree, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{
		RequestID:      "req-w2c-focus-free",
		UserID:         "@admin",
		KeyID:          "key_bob_1",
		Capability:     "model:managed/free",
		Plugin:         "channel-openrouter",
		DeploymentID:   "dep-free",
		RequestedModel: "llama-free",
		UpstreamModel:  "meta-llama/llama-3.3-70b-instruct:free",
		Protocol:       "openai-chat",
		CreatedAt:      baseTime.Add(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	freeMicro := int64(0)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID:           attFree,
		Status:       "succeeded",
		HTTPStatus:   &http200,
		InputTokens:  &inPaid,
		OutputTokens: &outPaid,
		Microdollars: &freeMicro,
		Currency:     "USD",
		PriceSource:  "rate_card",
		LatencyMS:    90,
		SettledAt:    baseTime.Add(1090 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// Unknown-price row -> empty EffectiveCost/BilledCost/ListCost/BillingCurrency (NEVER "0", INV-14).
	attUnk, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{
		RequestID:      "req-w2c-focus-unknown",
		UserID:         "carol",
		KeyID:          "key_carol_1",
		Capability:     "model:managed/mystery",
		Plugin:         "channel-custom",
		DeploymentID:   "dep-mystery",
		RequestedModel: "mystery-model",
		UpstreamModel:  "mystery-v1",
		Protocol:       "openai-chat",
		CreatedAt:      baseTime.Add(2 * time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID:           attUnk,
		Status:       "succeeded",
		HTTPStatus:   &http200,
		InputTokens:  &inPaid,
		OutputTokens: &outPaid,
		Microdollars: nil,
		PriceSource:  "unknown",
		CostPending:  true,
		LatencyMS:    120,
		SettledAt:    baseTime.Add(2120 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Admin OIDC cookie downloads FOCUS CSV cleanly.
	aliceCookieRec := httptest.NewRecorder()
	setSession(e.g, aliceCookieRec, "alice", time.Hour)
	expReq := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv?month=2026-12", nil)
	for _, ck := range aliceCookieRec.Result().Cookies() {
		expReq.AddCookie(ck)
	}
	expRec := httptest.NewRecorder()
	e.g.handleUsageExportFOCUS(expRec, expReq)
	if expRec.Code != http.StatusOK || !strings.Contains(expRec.Header().Get("Content-Type"), "text/csv") {
		t.Fatalf("admin FOCUS export failed: %d %s", expRec.Code, expRec.Body.String())
	}
	if strings.Contains(expRec.Body.String(), "tla_secret_should_mask_TEST_ONLY_MARKER_1234") {
		t.Fatalf("FOCUS CSV leaked raw API key string")
	}

	records, err := csv.NewReader(strings.NewReader(expRec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse FOCUS CSV: %v", err)
	}
	if len(records) != 4 {
		t.Fatalf("expected header + 3 rows, got %d rows: %+v", len(records), records)
	}
	last := []string{"x_tollarch_charge", "x_tollarch_admin_test", "x_tollarch_quota_exempt", "x_tollarch_cost_estimated"}
	if !slices.Equal(records[0][len(records[0])-len(last):], last) {
		t.Fatalf("FOCUS column order: %v", records[0])
	}
	cols := indexCSVColumns(records[0])
	if _, ok := cols["x_tollarch_team_id"]; ok {
		t.Fatalf("FOCUS CSV still exports the old billing group column: %v", records[0])
	}
	for _, required := range []string{
		"BillingPeriodStart", "BillingPeriodEnd", "ChargePeriodStart", "ChargePeriodEnd",
		"ChargeCategory", "ServiceCategory", "ServiceName", "ProviderName", "PublisherName",
		"ResourceId", "ResourceName", "ConsumedQuantity", "ConsumedUnit", "PricingQuantity", "PricingUnit",
		"ListCost", "BilledCost", "EffectiveCost", "BillingCurrency",
		"x_tollarch_request_id", "x_tollarch_user_id", "x_tollarch_key_id", "x_tollarch_deployment_id",
		"x_tollarch_status", "x_tollarch_price_source", "x_tollarch_cost_pending",
		"x_tollarch_principal_kind", "x_tollarch_billing_group_id", "x_tollarch_run_id",
		"x_tollarch_native_cost", "x_tollarch_native_currency", "x_tollarch_fx_rate",
	} {
		if _, ok := cols[required]; !ok {
			t.Fatalf("missing FOCUS CSV column %q in header %v", required, records[0])
		}
	}

	byReq := map[string][]string{}
	for _, rec := range records[1:] {
		byReq[rec[cols["x_tollarch_request_id"]]] = rec
	}

	// Verify paid row, formula neutralization, and exact 6-decimal USD formatting.
	paidRow := byReq["req-w2c-focus-paid"]
	if paidRow[cols["EffectiveCost"]] != "1.234567" || paidRow[cols["BilledCost"]] != "1.234567" ||
		paidRow[cols["ListCost"]] != "1.234567" || paidRow[cols["BillingCurrency"]] != "USD" ||
		paidRow[cols["ConsumedQuantity"]] != "1500" || paidRow[cols["ConsumedUnit"]] != "Tokens" ||
		paidRow[cols["x_tollarch_price_source"]] != "rate_card" || paidRow[cols["x_tollarch_cost_pending"]] != "false" ||
		paidRow[cols["x_tollarch_principal_kind"]] != "human" {
		t.Fatalf("unexpected paid FOCUS row: %v", paidRow)
	}
	for _, injected := range []struct {
		col, wantPrefix string
	}{
		{"x_tollarch_user_id", "'+SUM(1,2)"},
		{"x_tollarch_deployment_id", "'-dep-evil"},
		{"ResourceName", "' =HYPERLINK"},
		{"x_tollarch_billing_group_id", "'=CMD|"},
		{"x_tollarch_run_id", "'\t=IMPORTXML"},
	} {
		got := paidRow[cols[injected.col]]
		if !strings.HasPrefix(got, injected.wantPrefix) {
			t.Fatalf("formula injection not neutralized for %s: got %q, want prefix %q", injected.col, got, injected.wantPrefix)
		}
	}

	// Verify explicit $0 free row.
	freeRow := byReq["req-w2c-focus-free"]
	if freeRow[cols["EffectiveCost"]] != "0.000000" || freeRow[cols["BillingCurrency"]] != "USD" ||
		freeRow[cols["x_tollarch_cost_pending"]] != "false" || !strings.HasPrefix(freeRow[cols["x_tollarch_user_id"]], "'@admin") {
		t.Fatalf("unexpected explicit free FOCUS row: %v", freeRow)
	}

	// Verify unknown-cost row never outputs 0 or "0.000000".
	unkRow := byReq["req-w2c-focus-unknown"]
	if unkRow[cols["EffectiveCost"]] != "" || unkRow[cols["BilledCost"]] != "" ||
		unkRow[cols["ListCost"]] != "" || unkRow[cols["BillingCurrency"]] != "" ||
		unkRow[cols["x_tollarch_price_source"]] != "unknown" || unkRow[cols["x_tollarch_cost_pending"]] != "true" {
		t.Fatalf("unknown-cost row leaked numeric zero or non-pending: %v", unkRow)
	}

	// 4. Verify g.Ledger fallback path when g.Access.Store() == nil (demo/memory mode).
	eFallback := setup(t)
	eFallback.g.Cfg.Profile = "demo"
	eFallback.g.Access = access.New(eFallback.g.Cfg)
	fallbackMicro := int64(45)
	if err := eFallback.g.Ledger.Record(meter.Row{
		Time:           baseTime,
		RequestID:      "req-w2c-fallback",
		User:           "alice",
		Capability:     "model:mock/echo",
		RequestedModel: "echo",
		Status:         "ok",
		Microdollars:   &fallbackMicro,
		Currency:       "USD",
		PriceSource:    "catalog",
		Dims: []meter.Dim{
			{Dim: "input_tokens", Quantity: 45, Currency: "USD", Cost: 0.000045, PriceStatus: "known"},
			{Dim: "output_tokens", Quantity: 0, Currency: "USD", Cost: 0, PriceStatus: "known"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := eFallback.g.Ledger.Record(meter.Row{
		Time: baseTime.Add(time.Second), RequestID: "req-w2c-fallback-later", User: "alice", Status: "ok",
	}); err != nil {
		t.Fatal(err)
	}
	fbReq := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv?limit=1", nil)
	fbReq.Header.Set("Authorization", "Bearer ka")
	fbRec := httptest.NewRecorder()
	eFallback.g.handleUsageExportFOCUS(fbRec, fbReq)
	if fbRec.Code != http.StatusOK || !strings.Contains(fbRec.Body.String(), "req-w2c-fallback") || !strings.Contains(fbRec.Body.String(), "0.000045") {
		t.Fatalf("Ledger fallback FOCUS export failed: %d %s", fbRec.Code, fbRec.Body.String())
	}
	if !strings.Contains(fbRec.Body.String(), "req-w2c-fallback-later") {
		t.Fatal("Ledger fallback FOCUS export omitted the newer row")
	}
}

func TestFOCUSExportCompleteWindow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, month, query string
		count              int
	}{
		{"explicit_limit", "2026-11", "&limit=2", 3},
		{"above_old_default", "2026-12", "", 100_001},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &config.Config{
				Profile: "selfhost",
				Users:   map[string]config.User{"alice": {Groups: []string{"admins"}}},
				Groups:  map[string]config.Group{"admins": {Admin: true}},
			}
			acc := access.New(cfg)
			if err := acc.UseStore(filepath.Join(t.TempDir(), "state.json")); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = acc.Close() })
			ledger, err := meter.NewWithStore(acc.Store())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = ledger.Close() })
			g := New(cfg, nil, ledger, catalog.NewEmbedded())
			g.Access = acc
			g.Auth, err = auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://tollarch.test"})
			if err != nil {
				t.Fatal(err)
			}

			start, err := time.Parse("2006-01", tc.month)
			if err != nil {
				t.Fatal(err)
			}
			end := start.AddDate(0, 1, 0)
			wantTotals := seedFOCUSWindow(t, acc.Store(), start, end, tc.count)
			session := httptest.NewRecorder()
			setSession(g, session, "alice", time.Hour)
			req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv?month="+tc.month+tc.query, nil)
			for _, cookie := range session.Result().Cookies() {
				req.AddCookie(cookie)
			}
			rec := httptest.NewRecorder()
			g.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("FOCUS export = %d: %s", rec.Code, rec.Body.String())
			}

			reader := csv.NewReader(rec.Body)
			reader.ReuseRecord = true
			header, err := reader.Read()
			if err != nil {
				t.Fatal(err)
			}
			cols := indexCSVColumns(header)
			totals := map[string]int64{}
			count := 0
			for ; ; count++ {
				row, err := reader.Read()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if got, want := row[cols["x_tollarch_request_id"]], fmt.Sprintf("req-%06d", tc.count-count); got != want {
					t.Fatalf("row %d request ID = %q, want %q", count, got, want)
				}
				if row[cols["BillingPeriodStart"]] != start.Format(time.RFC3339) || row[cols["BillingPeriodEnd"]] != end.Format(time.RFC3339) {
					t.Fatalf("row %d has wrong billing period: %v", count, row)
				}
				micros, err := parseBilledMicrodollars(row[cols["BilledCost"]])
				if err != nil {
					t.Fatalf("row %d has invalid billed cost: %v (%v)", count, row, err)
				}
				totals[row[cols["BillingCurrency"]]] += micros
			}
			if count != tc.count {
				t.Fatalf("FOCUS exported %d of %d rows; CSV totals %v, ledger totals %v", count, tc.count, totals, wantTotals)
			}
			if !maps.Equal(totals, wantTotals) {
				t.Fatalf("FOCUS totals %v differ from ledger totals %v", totals, wantTotals)
			}
			t.Logf("FOCUS exported %d rows for %s in stable order; reconciled microdollars %v", count, tc.month, totals)
		})
	}
}

// parseBilledMicrodollars 精确解析 6 位小数的美元金额为微美元，避免大批量校验时 fmt.Sscanf 的反射开销。
func parseBilledMicrodollars(raw string) (int64, error) {
	wholeStr, fracStr, ok := strings.Cut(raw, ".")
	if !ok || len(wholeStr) == 0 || len(fracStr) != 6 || !isASCIIDigits(wholeStr) || !isASCIIDigits(fracStr) {
		return 0, fmt.Errorf("invalid microdollar format %q", raw)
	}
	whole, err := strconv.ParseUint(wholeStr, 10, 63)
	if err != nil {
		return 0, fmt.Errorf("invalid whole part %q", raw)
	}
	fraction, err := strconv.ParseUint(fracStr, 10, 63)
	if err != nil {
		return 0, fmt.Errorf("invalid fraction part %q", raw)
	}
	return int64(whole)*1_000_000 + int64(fraction), nil
}

func isASCIIDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func seedFOCUSWindow(t *testing.T, store access.Store, start, end time.Time, count int) map[string]int64 {
	t.Helper()
	const layout = "2006-01-02T15:04:05.000000000Z"
	totals := map[string]int64{}
	err := store.WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(`WITH RECURSIVE fixture(n) AS (
			SELECT 1 UNION ALL SELECT n+1 FROM fixture WHERE n < ?
		)
		INSERT INTO ledger_events (id, request_id, status, microdollars, currency, price_source, created_at, settled_at)
		SELECT printf('%06d', n), printf('req-%06d', n), 'succeeded',
			CASE WHEN n = 1 THEN 9007199254740993 ELSE n % 13 + 1 END,
			CASE WHEN n % 2 = 0 THEN 'EUR' ELSE 'USD' END, 'rate_card', ?, ?
		FROM fixture
		UNION ALL SELECT 'prior', 'req-prior', 'succeeded', 500, 'USD', 'rate_card', ?, ?
		UNION ALL SELECT 'next', 'req-next', 'succeeded', 500, 'EUR', 'rate_card', ?, ?`,
			count, start.Format(layout), start.Format(layout),
			start.Add(-time.Nanosecond).Format(layout), start.Add(-time.Nanosecond).Format(layout), end.Format(layout), end.Format(layout))
		if err != nil {
			return err
		}
		rows, err := tx.Query(`SELECT currency, SUM(microdollars) FROM ledger_events
			WHERE created_at >= ? AND created_at < ? AND settled_at IS NOT NULL
			GROUP BY currency`, start.Format(layout), end.Format(layout))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var currency string
			var amount int64
			if err := rows.Scan(&currency, &amount); err != nil {
				return err
			}
			totals[currency] = amount
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return totals
}

func TestW2C_MeterWithAccessSQLiteStoreIntegration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "tollarch.db")

	cfg := &config.Config{
		Profile:  "selfhost",
		Database: dbPath,
		Users:    map[string]config.User{"alice": {Name: "Alice", Groups: []string{"admins"}}},
		Groups:   map[string]config.Group{"admins": {Admin: true, Allow: []string{"*"}}},
	}
	acc := access.New(cfg)
	if err := acc.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}

	led, err := meter.NewWithStore(acc.Store())
	if err != nil {
		t.Fatal(err)
	}

	cat := catalog.NewEmbedded()
	inRate, outRate := int64(2_000_000), int64(8_000_000)
	rates := pricing.ResolveModelRates(&pricing.RateCard{
		Currency:                "USD",
		InputMicrodollarsPer1M:  &inRate,
		OutputMicrodollarsPer1M: &outRate,
	}, cat, "openai", "gpt-4o")
	micro, dims, pending := pricing.ComputeMicrodollars(rates, pricing.Usage{"input_tokens": 500, "output_tokens": 250})
	if pending || micro == nil || *micro != 3000 {
		t.Fatalf("unexpected computed microdollars: %v pending=%v", micro, pending)
	}

	now := time.Now().UTC()
	attID, err := led.BeginAttempt(ctx, meter.AttemptIntent{
		RequestID:      "req-w2c-integ-1",
		UserID:         "alice",
		Capability:     "model:managed/gpt-4o",
		DeploymentID:   "dep-gpt4o",
		RequestedModel: "gpt-4o",
		UpstreamModel:  "gpt-4o",
		Protocol:       "openai-chat",
		CreatedAt:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	inTok, outTok := int64(500), int64(250)
	http200 := 200
	if err := led.SettleAttempt(ctx, meter.AttemptSettlement{
		ID:           attID,
		Status:       "succeeded",
		HTTPStatus:   &http200,
		InputTokens:  &inTok,
		OutputTokens: &outTok,
		Microdollars: micro,
		Currency:     "USD",
		PriceSource:  string(rates.Source),
		Dims:         dims,
		SettledAt:    now.Add(150 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// Simulate gateway restart by reopening Access + Ledger from disk.
	_ = led.Close()
	_ = acc.Close()

	acc2 := access.New(cfg)
	if err := acc2.UseStore(dbPath); err != nil {
		t.Fatal(err)
	}
	defer acc2.Close()

	led2, err := meter.NewWithStore(acc2.Store())
	if err != nil {
		t.Fatal(err)
	}
	defer led2.Close()

	g2 := New(cfg, nil, led2, cat)
	g2.Access = acc2
	mgr2, err := auth.New(ctx, auth.Config{Issuer: "mock", PublicURL: "http://tollarch.test"})
	if err != nil {
		t.Fatal(err)
	}
	g2.Auth = mgr2

	spend, err := g2.Ledger.UserMonthlyMicrodollars(ctx, "alice", now.Format("2006-01"))
	if err != nil || spend.SpentMicrodollars != 3000 {
		t.Fatalf("unexpected restarted microdollar spend: %+v err=%v", spend, err)
	}

	ckRec := httptest.NewRecorder()
	setSession(g2, ckRec, "alice", time.Hour)
	req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv", nil)
	for _, ck := range ckRec.Result().Cookies() {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	g2.handleUsageExportFOCUS(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "req-w2c-integ-1") || !strings.Contains(rec.Body.String(), "0.003000") {
		t.Fatalf("restarted FOCUS export failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestUsageExportFOCUSLedgerReadFailure(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Profile = "selfhost"
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(), `ALTER TABLE ledger_events RENAME TO unavailable_ledger`); err != nil {
		t.Fatal(err)
	}
	w := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv", "alice", "", "", http.StatusServiceUnavailable)
	var response struct {
		Error struct {
			Type    string
			Message string
		}
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode export failure: %v (%s)", err, w.Body)
	}
	if response.Error.Type != "ledger_unavailable" || response.Error.Message != "Could not read usage export." {
		t.Errorf("export error = %+v", response.Error)
	}
	if w.Header().Get("Content-Disposition") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("export failure headers = %v", w.Header())
	}

	w = limitsRequest(t, e, "GET", "/admin/api/usage/billing?month=2026-12", "alice", "", "", http.StatusServiceUnavailable)
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("billing failure Cache-Control = %q, want no-store", got)
	}
	// Leave config authentication available while the billing group store is absent.
	state := e.g.Access
	e.g.Access = access.New(e.g.Cfg)
	defer func() { e.g.Access = state }()
	for _, method := range []string{"GET", "PUT"} {
		w := limitsRequest(t, e, method, "/admin/api/billing-groups/bob", "alice", "",
			`{"primary_billing_group_id":"eng","revision":""}`, http.StatusServiceUnavailable)
		if got := w.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("%s billing group failure Cache-Control = %q, want no-store", method, got)
		}
	}
}

type brokenExportWriter struct{ *httptest.ResponseRecorder }

func (brokenExportWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

func TestFOCUSAbortsIncompleteResponse(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.g.Cfg.Profile = "demo"
	req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv", nil)
	req.Header.Set("Authorization", "Bearer ka")
	defer func() {
		if got := recover(); got != http.ErrAbortHandler {
			t.Fatalf("incomplete download returned %v, want transport abort", got)
		}
	}()
	e.g.handleUsageExportFOCUS(brokenExportWriter{httptest.NewRecorder()}, req)
}

func TestFOCUS_FailoverExportAttributesStandbyDeploymentAndProvider(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"message":"primary rate limited"}}`))
	}))
	defer primarySrv.Close()
	standbySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"msg-focus-b","type":"message","role":"assistant","content":[{"type":"text","text":"standby ok"}],"stop_reason":"end_turn","usage":{"input_tokens":100,"output_tokens":50}}`))
	}))
	defer standbySrv.Close()

	inA, outA, inB, outB := int64(1_000_000), int64(2_000_000), int64(3_000_000), int64(15_000_000)
	channels := []Channel{
		{ID: "dep-primary", Name: "Primary", ConnectionID: "conn-alpha", providerID: "vendor-alpha", BaseURL: primarySrv.URL + "/v1", Proxy: "direct",
			PublicModel: "focus-failover", UpstreamModel: "gpt-4o-mini", Protocol: string(chatAPI),
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inA, OutputMicrodollarsPer1M: &outA}, Priority: 20, Enabled: true, Revision: 1},
		{ID: "dep-standby", Name: "Standby", ConnectionID: "conn-beta", providerID: "vendor-beta", BaseURL: standbySrv.URL, Proxy: "direct",
			PublicModel: "focus-failover", UpstreamModel: "claude-sonnet-4-5", Protocol: string(messagesAPI),
			RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &inB, OutputMicrodollarsPer1M: &outB}, Priority: 10, Enabled: true, Revision: 1},
	}

	statePath := filepath.Join(t.TempDir(), "state.json")
	var current *reconciliationGateway
	t.Cleanup(func() {
		if current != nil {
			current.Bus.Wait()
			_ = current.Ledger.Close()
			_ = current.Access.Close()
		}
	})
	g := newFailureReconciliationGateway(t, statePath, channels)
	current = g
	memberKey, _, err := g.Access.CreateKey("alice", "focus-failover-key")
	if err != nil {
		t.Fatal(err)
	}
	reqID := callFailureReconciliationModel(t, g, memberKey, "managed/focus-failover", http.StatusOK)
	month := time.Now().UTC().Format("2006-01")

	assertExport := func(gw *reconciliationGateway, stage string) {
		t.Helper()
		rows, cols := failureReconciliationFOCUSCSV(t, gw, month)
		row, ok := rows[reqID]
		if !ok || len(rows) != 1 ||
			row[cols["ProviderName"]] != "channel-dep-standby" ||
			row[cols["ResourceId"]] != "dep-standby" ||
			row[cols["x_tollarch_deployment_id"]] != "dep-standby" ||
			row[cols["ResourceName"]] != "managed/focus-failover" ||
			row[cols["ConsumedQuantity"]] != "150" || row[cols["ConsumedUnit"]] != "Tokens" ||
			row[cols["ListCost"]] != "0.001050" || row[cols["BilledCost"]] != "0.001050" || row[cols["EffectiveCost"]] != "0.001050" ||
			row[cols["BillingCurrency"]] != "USD" || row[cols["x_tollarch_price_source"]] != "rate_card" ||
			row[cols["x_tollarch_cost_pending"]] != "false" || row[cols["x_tollarch_status"]] != "ok" {
			t.Fatalf("%s: FOCUS row misattributed after failover: %v", stage, rows)
		}
	}

	assertExport(g, "before_restart")
	g.Bus.Wait()
	_ = g.Ledger.Close()
	_ = g.Access.Close()
	current = nil
	g2 := newFailureReconciliationGateway(t, statePath, channels)
	current = g2
	assertExport(g2, "after_restart")
}

func TestBillingGroupRequestSnapshot(t *testing.T) {
	e := limitsFixture(t)
	if err := e.g.Access.SetPrimaryBillingGroup(t.Context(), "bob", "eng"); err != nil {
		t.Fatal(err)
	}
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(slotChat))
	r.Header.Set("Authorization", "Bearer kb")
	r.Header.Set("X-Tollarch-Run-Id", "fixture-task")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("model request: %d %s", w.Code, w.Body)
	}
	event := limitsLedgerEvent(t, e, w)
	if derefString(event.BillingGroupID) != "eng" || event.SessionKeyHash == "" || derefString(event.RunID) != event.SessionKeyHash {
		t.Fatalf("recorded billing_group=%q run=%q, want eng and the task correlation ID", derefString(event.BillingGroupID), derefString(event.RunID))
	}
}

// Each call gets a fresh wall-clock start. Choose one zone for the entire
// fixture, keeping its daily pool at least four hours from either midnight.
func reconciliationTimezone(at time.Time) string {
	if hour := at.UTC().Hour(); hour < 4 || hour >= 20 {
		return "Asia/Shanghai"
	}
	return "UTC"
}

func TestReconciliationTimezone(t *testing.T) {
	for hour := range 24 {
		first := time.Date(2026, time.December, 31, hour, 0, 0, 0, time.UTC)
		for _, at := range []time.Time{first, first.Add(time.Hour - time.Nanosecond)} {
			loc, err := config.BudgetLocation(reconciliationTimezone(at))
			if err != nil {
				t.Fatal(err)
			}
			start, end := quota.Window(at, loc, quota.Daily)
			if at.Sub(start) < 4*time.Hour || end.Sub(at) < 4*time.Hour {
				t.Fatalf("start %s too close to a daily reset in %s: %s to %s", at, loc, start, end)
			}
		}
	}
}

func TestBillingGroupReconcilesGatewayAndFOCUS(t *testing.T) {
	e := limitsFixture(t)
	ctx := t.Context()
	read := func(w *httptest.ResponseRecorder, target any) {
		t.Helper()
		if err := json.Unmarshal(w.Body.Bytes(), target); err != nil {
			t.Fatal(err)
		}
	}
	e.g.Cfg.Timezone = reconciliationTimezone(time.Now())
	setRatesInZone(t, e, 0, `{"CNY":0.125}`, "USD", e.g.Cfg.Timezone)
	agent, key := serviceAccountIn(t, e, "Runner", "eng", "design")
	for group, cap := range map[string]int64{"eng": 100_000_000, "design": 200_000_000} {
		if err := e.g.Access.UpsertGroupSharedPool(ctx, access.GroupSharedPool{
			GroupID: group, SharedPoolEnabled: true, SharedPoolDailyMicros: cap,
		}); err != nil {
			t.Fatal(err)
		}
	}
	assign := func(id, group string) {
		t.Helper()
		path := "/admin/api/billing-groups/" + id
		var state access.BillingGroup
		read(limitsRequest(t, e, "GET", path, "alice", "", "", 200), &state)
		body := fmt.Sprintf(`{"primary_billing_group_id":%q,"revision":%q}`, group, state.Revision)
		write := limitsRequest(t, e, "PUT", path, "alice", "", body, 200)
		audit, err := e.g.Access.QueryAuditEvents(ctx, access.AuditQuery{RequestID: write.Header().Get("X-Tollarch-Request-Id")})
		if err != nil || len(audit) != 1 || audit[0].Action != "billing_group.update" || audit[0].TargetID != id {
			t.Fatalf("assignment audit: %+v %v", audit, err)
		}
		limitsRequest(t, e, "PUT", path, "alice", "", body, 409)
	}
	assign(agent, "eng")
	assign("bob", "design")
	assign("bob", "")
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan *httptest.ResponseRecorder, 1)
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	reply := func(w http.ResponseWriter, output int) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":%d}}`, output)
	}
	var refuseHits atomic.Int32
	for _, model := range []struct {
		name, currency string
		micros         int64
	}{
		{"run", "USD", 4_800_000}, {"tasks", "CNY", 673_600_000}, {"ungrouped", "USD", 1_000_000},
		{"held", "USD", 8_000_000}, {"refused", "USD", 3_000_000}, {"free", "USD", 0}, {"unpriced", "USD", 0},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			switch model.name {
			case "held":
				close(entered)
				<-release
				reply(w, 0)
			case "refused":
				refuseHits.Add(1)
				reply(w, 1)
			default:
				reply(w, 1)
			}
		}))
		t.Cleanup(srv.Close)
		ch := slotChannel(model.name)
		ch.BaseURL = srv.URL + "/v1"
		if model.name != "unpriced" {
			ch.RateCard = &pricing.RateCard{Currency: model.currency, InputMicrodollarsPer1M: new(int64), OutputMicrodollarsPer1M: new(model.micros * 1_000_000)}
		}
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
	}
	send := func(model, apiKey, task string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"test"}]}`, model)
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+apiKey)
		if task != "" {
			r.Header.Set("X-Tollarch-Run-Id", task)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		return w
	}
	event := func(model, apiKey, task string, status int) meter.LedgerEvent {
		t.Helper()
		w := send(model, apiKey, task)
		if w.Code != status {
			t.Fatalf("%s: %d %s", model, w.Code, w.Body)
		}
		e.g.Bus.Wait()
		return limitsLedgerEvent(t, e, w)
	}
	start := time.Now().UTC()
	first := event("run", key, "spanning-task", 200)
	var before adminBudgetPoolView
	read(limitsRequest(t, e, "GET", "/admin/api/budget-pools/design", "alice", "", "", 200), &before)
	if before.SpentDailyMicros == nil || *before.SpentDailyMicros != 4_800_000 {
		t.Fatalf("overlapping pool spend: %+v", before)
	}
	assign(agent, "design")
	second := event("tasks", key, "spanning-task", 200)
	third := event("ungrouped", "kb", "", 200)
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/free", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	free := event("free", "kb", "", 200)
	unpriced := event("unpriced", "ka", "", 200)
	probe := limitsRequest(t, e, "POST", "/admin/api/channels/free/probe", "alice", "", `{}`, 200)
	probeID := probe.Header().Get("X-Tollarch-Request-Id")
	go func() { done <- send("held", "kb", "") }()
	select {
	case <-entered:
	case early := <-done:
		t.Fatalf("hold returned before reaching provider: %d %s", early.Code, early.Body)
	case <-time.After(5 * time.Second):
		t.Fatal("hold did not reach provider")
	}
	var pool adminBudgetPoolView
	read(limitsRequest(t, e, "GET", "/admin/api/budget-pools/eng", "alice", "", "", 200), &pool)
	if pool.SpentDailyMicros == nil || *pool.SpentDailyMicros != 90_000_000 ||
		pool.HeldDailyMicros == nil || *pool.HeldDailyMicros != 8_000_000 ||
		pool.AvailableDailyMicros == nil || *pool.AvailableDailyMicros != 2_000_000 {
		t.Fatalf("eng limit: %+v", pool)
	}
	refused := event("refused", "kb", "", 402)
	if refuseHits.Load() != 0 {
		t.Fatal("refusal reached upstream")
	}

	window := func(from, to time.Time) string {
		return "?from=" + url.QueryEscape(from.Format(time.RFC3339Nano)) + "&to=" + url.QueryEscape(to.Format(time.RFC3339Nano))
	}
	reconcile := func(query string, expected int64, requests int) map[string][]string {
		t.Helper()
		var report struct {
			Totals  billingTotals            `json:"totals"`
			ByGroup map[string]billingTotals `json:"by_group"`
			Count   int                      `json:"count"`
		}
		read(limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", 200), &report)
		if report.Totals.SettledMicros["USD"] != expected || report.Count != requests {
			t.Fatalf("billing report %s: %+v", query, report)
		}
		if requests == 8 && (len(report.ByGroup) != 3 ||
			report.ByGroup["eng"].SettledMicros["USD"] != 4_800_000 ||
			report.ByGroup["design"].SettledMicros["USD"] != 84_200_000 ||
			report.ByGroup[""].SettledMicros["USD"] != 1_000_000) {
			t.Fatalf("billing group totals: %+v", report.ByGroup)
		}
		if requests == 8 && (report.Totals.Requests["running"] != 1 || report.Totals.Requests["zero"] != 2 || report.Totals.Requests[chargeUnpriced] != 1 || report.Totals.Requests[chargeNotBilled] != 1) {
			t.Fatalf("billing report states: %+v", report.Totals.Requests)
		}
		raw := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query, "alice", "", "", 200).Body.Bytes()
		path := filepath.Join(t.TempDir(), "billing.csv")
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		data, err := csv.NewReader(file).ReadAll()
		if err != nil || len(data) != requests+1 {
			t.Fatalf("CSV: %d records %v", len(data), err)
		}
		var sum int64
		cols := indexCSVColumns(data[0])
		byID := map[string][]string{}
		for _, row := range data[1:] {
			byID[row[cols["x_tollarch_request_id"]]] = row
			if amount := row[cols["BilledCost"]]; amount != "" && row[cols["BillingCurrency"]] == "USD" {
				micros, err := strconv.ParseInt(strings.Replace(amount, ".", "", 1), 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				sum += micros
			}
		}
		if sum != expected {
			t.Fatalf("CSV billed %d, want %d", sum, expected)
		}
		if row := byID[second.RequestID]; row != nil && (row[cols["x_tollarch_native_cost"]] != "673.600000" || row[cols["x_tollarch_fx_rate"]] != "0.1250") {
			t.Fatalf("native cost snapshot: %v", row)
		}
		if row := byID[refused.RequestID]; row != nil && row[cols["x_tollarch_charge"]] != chargeNotBilled {
			t.Fatalf("refusal: %v", row)
		}
		return byID
	}
	end := time.Now().UTC()
	all := window(start, end)
	byID := reconcile(all, 90_000_000, 8)
	cols := indexCSVColumns(focusCSVColumns)
	if byID[free.RequestID][cols["x_tollarch_quota_exempt"]] != "true" ||
		byID[probeID][cols["x_tollarch_admin_test"]] != "true" ||
		byID[unpriced.RequestID][cols["BilledCost"]] != "" {
		t.Fatalf("CSV exemption, test or unknown cost missing: %v", byID)
	}
	reconcile(all+"&tests=exclude", 90_000_000, 7)
	if byID[third.RequestID] == nil || derefString(first.BillingGroupID) != "eng" || derefString(second.BillingGroupID) != "design" ||
		derefString(first.RunID) == "" || derefString(first.RunID) != derefString(second.RunID) {
		t.Fatalf("attribution did not survive transfer: %v", byID)
	}
	selection := "&user=" + url.QueryEscape(agent) + "&run_id=" + derefString(first.RunID)
	reconcile(window(start, second.CreatedAt)+selection+"&billing_group_id=eng", 4_800_000, 1)
	reconcile(window(second.CreatedAt, end)+selection+"&billing_group_id=design", 84_200_000, 1)
	reconcile(all+"&unallocated=true", 1_000_000, 6)
	assign("bob", "eng")
	close(release)
	released = true
	settled := <-done
	if settled.Code != 200 || derefString(limitsLedgerEvent(t, e, settled).BillingGroupID) != "" {
		t.Fatalf("in-flight request changed billing group: %d %s", settled.Code, settled.Body)
	}
	for _, path := range []string{"/admin/api/usage/billing" + all, "/admin/api/billing-groups/" + agent} {
		limitsRequest(t, e, "GET", path, "bob", "", "", 403)
		limitsRequest(t, e, "GET", path, "", "", "", 401)
	}
}

func TestBillingGroupKeepsConfigUserMembership(t *testing.T) {
	e := limitsFixture(t)
	ctx := t.Context()
	const path = "/admin/api/billing-groups/bob"
	limitsRequest(t, e, "PUT", path, "alice", "", `{"primary_billing_group_id":"eng","revision":""}`, 200)
	e.g.Cfg.Users["bob"] = config.User{Groups: []string{"design"}}
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Groups, []string{"design"}) {
		t.Errorf("configured groups after billing assignment = %v, want [design]", p.Groups)
	}
	group, err := e.g.Access.GetPrimaryBillingGroup(ctx, "bob")
	if err != nil || group != "eng" {
		t.Errorf("billing group after membership change = %q, %v, want eng", group, err)
	}
	delete(e.g.Cfg.Users, "bob")
	if _, err := e.g.Access.PrincipalFor("bob"); !errors.Is(err, access.ErrUnauthenticated) {
		t.Errorf("removed config user authentication = %v, want unauthenticated", err)
	}
}

func TestBillingGroupPreservesConfigGroupsOnMembershipUpdate(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Groups["ops"] = config.Group{}
	e.g.Cfg.Users["bob"] = config.User{Groups: []string{"design"}}
	limitsRequest(t, e, "PUT", "/admin/api/billing-groups/bob", "alice", "",
		`{"primary_billing_group_id":"eng","revision":""}`, 200)
	limitsRequest(t, e, "PUT", "/admin/api/groups/ops/members", "alice", "", `{"members":["bob"]}`, 200)
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(p.Groups, "design") || !slices.Contains(p.Groups, "ops") {
		t.Errorf("groups after the ops membership update = %v, want design and ops", p.Groups)
	}
	if group, err := e.g.Access.GetPrimaryBillingGroup(t.Context(), "bob"); err != nil || group != "eng" {
		t.Errorf("billing group after the ops membership update = %q, %v, want eng", group, err)
	}
}

func TestBillingGroupIgnoresConfigPlaceholderOnMembershipRemoval(t *testing.T) {
	e := limitsFixture(t)
	ctx := t.Context()
	const user = "carol2"
	const path = "/admin/api/billing-groups/" + user
	e.g.Cfg.Users[user] = config.User{Groups: []string{"eng", "admins"}}
	admins := func() []string {
		t.Helper()
		members, err := e.g.Access.GroupMembers(ctx, "admins")
		if err != nil {
			t.Fatal(err)
		}
		return members
	}
	before := admins()
	w := limitsRequest(t, e, "PUT", path, "alice", "", `{"primary_billing_group_id":"eng","revision":""}`, 200)
	assigned := svcJSON[access.BillingGroup](t, w)
	if assigned.GroupID != "eng" || assigned.Revision == "" {
		t.Fatalf("billing assignment = %+v, want eng and a revision", assigned)
	}

	for _, group := range []string{"eng", "admins", "eng"} {
		w := limitsRequest(t, e, "PUT", "/admin/api/groups/"+group+"/members", "alice", "", `{"members":[]}`, 200)
		events, err := e.g.Access.QueryAuditEvents(ctx, access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
		if err != nil || len(events) != 1 || events[0].Action != "group.members.update" || events[0].TargetID != group {
			t.Fatalf("%s save: membership audit = %+v, error = %v", group, events, err)
		}
		for _, change := range events[0].Changes {
			if change.Field == "members_removed" && strings.Contains(change.To, user) {
				t.Errorf("%s save: unexpected audit removal %q", group, change.To)
			}
		}
		if got := admins(); !slices.Equal(got, before) {
			t.Errorf("%s save: stored admins = %v, want %v", group, got, before)
		}
		p, err := e.g.Access.PrincipalFor(user)
		if err != nil {
			t.Fatal(err)
		}
		if !p.Admin || len(p.Groups) != 2 || !slices.Contains(p.Groups, "eng") || !slices.Contains(p.Groups, "admins") {
			t.Errorf("%s save: effective groups = %v, admin = %t, want eng and admins with admin access", group, p.Groups, p.Admin)
		}
		current := svcJSON[access.BillingGroup](t, limitsRequest(t, e, "GET", path, "alice", "", "", 200))
		if current != assigned {
			t.Errorf("%s save: billing assignment or revision changed from %+v to %+v", group, assigned, current)
		}
	}
}

func TestBillingRunIDOnNonChatRequests(t *testing.T) {
	e := limitsFixture(t)
	var hits atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/embeddings":
			fmt.Fprint(w, `{"object":"list","data":[{"index":0,"embedding":[0.5]}],"usage":{"prompt_tokens":1,"total_tokens":1}}`)
		case "/v1/rerank":
			fmt.Fprint(w, `{"results":[{"index":0,"relevance_score":0.9}],"usage":{"total_tokens":1}}`)
		case "/v1/decisions":
			fmt.Fprint(w, `{"decision":true,"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
		case "/v1/audio/speech":
			w.Header().Set("Content-Type", "audio/mpeg")
			fmt.Fprint(w, "audio fixture")
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(up.Close)
	ch := slotChannel("fixture-model")
	ch.BaseURL = up.URL + "/v1"
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	decision := slotChannel("fixture-decision")
	decision.Protocol, decision.BaseURL = catalog.ProtocolDecision, ch.BaseURL
	if _, err := e.g.saveChannel(decision, true); err != nil {
		t.Fatal(err)
	}
	requests := []struct{ path, body string }{
		{"/v1/decisions", `{"model":"fixture-decision","input":"example","mode":"boolean"}`},
		{"/v1/embeddings", `{"model":"fixture-model","input":"example"}`},
		{"/v1/rerank", `{"model":"fixture-model","query":"example","documents":["example"]}`},
		{"/v1/audio/speech", `{"model":"fixture-model","input":"example","voice":"alloy"}`},
		{"/v1/search", `{"query":"example"}`},
	}
	searchServer(t, e, func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"results":[],"usage":{"credits":1}}`)
	})
	send := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer kb")
		r.Header.Set("X-Tollarch-Run-Id", "fixture-run")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		return w
	}
	var taskID string
	for _, tc := range requests {
		t.Run(tc.path, func(t *testing.T) {
			w := send(tc.path, tc.body)
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", w.Code, w.Body)
			}
			ev := limitsLedgerEvent(t, e, w)
			run := derefString(ev.RunID)
			if run == "" || run != ev.SessionKeyHash || (taskID != "" && run != taskID) {
				t.Errorf("stored run_id = %q, task ID = %q, want the same non-empty ID across routes", run, ev.SessionKeyHash)
			}
			taskID = run
		})
	}
	if taskID == "" {
		return // The subtests already reported the missing attribution.
	}
	limitsRequest(t, e, "POST", "/admin/api/sessions/"+taskID+"/pause", "alice", "", `{"revision":0,"minutes":1}`, 200)
	for _, tc := range requests {
		if w := send(tc.path, tc.body); w.Code != http.StatusTooManyRequests || !strings.Contains(w.Body.String(), pauseCode) {
			t.Errorf("%s: paused request = %d %s, want session_paused", tc.path, w.Code, w.Body)
		}
	}
	rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{SessionKeyHash: taskID, Status: "denied"})
	if err != nil || len(rows) != len(requests) {
		t.Errorf("paused receipts = %d, want one per request (%d), error = %v", len(rows), len(requests), err)
	}
	if got := hits.Load(); got != int32(len(requests)) {
		t.Errorf("upstream requests = %d, want %d (paused requests must stop before egress)", got, len(requests))
	}
}

func TestBillingGroupOnPaidMCPCall(t *testing.T) {
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", "/admin/api/billing-groups/carol", "alice", "", `{"primary_billing_group_id":"design","revision":""}`, 200)
	searchServer(t, e, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"results":[],"usage":{"credits":1}}`)
	})
	for tool, arguments := range map[string]string{"generate_image": `{"prompt":"example"}`, "web_search": `{"query":"example"}`} {
		r := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(
			`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+arguments+`}}`))
		r.Header.Set("Authorization", "Bearer kc")
		r.Header.Set("X-Tollarch-Run-Id", "mcp-run")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		ev := limitsLedgerEvent(t, e, w)
		if w.Code != http.StatusOK || ev.Status != "ok" || ev.Microdollars == nil || *ev.Microdollars <= 0 {
			t.Fatalf("%s did not settle a charge: %d %s, event %+v", tool, w.Code, w.Body, ev)
		}
		if group, run := derefString(ev.BillingGroupID), derefString(ev.RunID); group != "design" || run == "" || run != ev.SessionKeyHash {
			t.Errorf("paid %s billing_group_id = %q, run_id = %q, want design and a task ID", tool, group, run)
		}
	}
}

func TestBillingGroupOnPaidSkillGET(t *testing.T) {
	e := limitsFixture(t)
	group := e.g.Cfg.Groups["eng"]
	group.Allow = append(group.Allow, "skill:skill-demo")
	e.g.Cfg.Groups["eng"] = group
	price := manifest.Price{Currency: "USD", PerUnit: 0.01}
	e.g.plugin("skill-demo").Meter = []manifest.MeterDim{
		{Dim: "read", Price: price},
		{Dim: "pull", Price: price},
	}
	service, key := serviceAccountIn(t, e, "Skill reader", "eng")
	routes := []struct {
		path   string
		portal bool
	}{
		{"/v1/skills/skill-demo", false},
		{"/v1/skills/demo-skill/files/notes.md", false},
		{"/v1/skills.tar.gz", false},
		{"/portal/api/skills/skill-demo", true},
		{"/portal/api/skills/demo-skill/files/notes.md", true},
	}
	send := func(method, path string, portal bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, nil)
		r.Header.Set("X-Tollarch-Run-Id", "run-1")
		if portal {
			cookie := httptest.NewRecorder()
			setSession(e.g, cookie, "bob", time.Hour)
			r.AddCookie(cookie.Result().Cookies()[0])
		} else {
			r.Header.Set("Authorization", "Bearer "+key)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		return w
	}
	assertCharge := func(t *testing.T, w *httptest.ResponseRecorder, user, kind, wantGroup string) {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("skill request = %d, headers %v", w.Code, w.Header())
		}
		const charge = 10_000 // USD 0.01 in micro-units
		row := limitsLedgerEvent(t, e, w)
		if row.UserID != user || usagePrincipalKind(row.PrincipalKind, row.UserID) != kind || row.Capability != "skill:skill-demo" ||
			row.Status != "ok" || row.Currency != "USD" || row.Microdollars == nil || *row.Microdollars != charge {
			t.Fatalf("expected a charged skill request for %s, got %+v", user, row)
		}
		groupID, runID := derefString(row.BillingGroupID), derefString(row.RunID)
		if groupID != wantGroup || runID == "" || runID != row.SessionKeyHash || row.SessionSource != "header" {
			t.Errorf("ledger billing_group_id = %q, run_id = %q, want billing_group_id %q and a task ID from the header", groupID, runID, wantGroup)
		}
		query := "?month=" + row.CreatedAt.UTC().Format("2006-01") + "&request_id=" + url.QueryEscape(row.RequestID)
		report := svcJSON[struct {
			ByGroup map[string]billingTotals `json:"by_group"`
		}](t, limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", 200))
		if len(report.ByGroup) != 1 || report.ByGroup[wantGroup].SettledMicros["USD"] != charge {
			t.Errorf("billing by_group = %+v, want %d USD micro-units under %q", report.ByGroup, charge, wantGroup)
		}
		export := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query, "alice", "", "", 200)
		records, err := csv.NewReader(export.Body).ReadAll()
		if err != nil || len(records) != 2 {
			t.Fatalf("CSV has %d records, want header and one row, error = %v", len(records), err)
		}
		cols := indexCSVColumns(records[0])
		values := records[1]
		if group, run := values[cols["x_tollarch_billing_group_id"]], values[cols["x_tollarch_run_id"]]; values[cols["x_tollarch_request_id"]] != row.RequestID || group != wantGroup || run == "" || run != runID {
			t.Errorf("CSV billing_group_id = %q, run_id = %q, want %q and the ledger task ID for %s", group, run, wantGroup, row.RequestID)
		}
	}
	t.Run("unallocated", func(t *testing.T) {
		assertCharge(t, send(http.MethodGet, routes[0].path, false), service, "service", "")
	})
	for _, user := range []string{service, "bob"} {
		if err := e.g.Access.SetPrimaryBillingGroup(t.Context(), user, "eng"); err != nil {
			t.Fatal(err)
		}
	}
	for _, route := range routes {
		t.Run(route.path, func(t *testing.T) {
			user, kind := service, "service"
			if route.portal {
				user, kind = "bob", "human"
			}
			assertCharge(t, send(http.MethodGet, route.path, route.portal), user, kind, "eng")
		})
	}
	t.Run("implicit HEAD", func(t *testing.T) {
		assertCharge(t, send(http.MethodHead, routes[0].path, false), service, "service", "eng")
	})

	// Break only the assignment query so authentication and the ledger still work.
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
		"ALTER TABLE principals RENAME COLUMN primary_billing_group_id TO unavailable_billing_group"); err != nil {
		t.Fatal(err)
	}
	for _, route := range routes {
		t.Run("unavailable"+route.path, func(t *testing.T) {
			w := send(http.MethodGet, route.path, route.portal)
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("expected HTTP 503 for an unreadable billing group, got %d", w.Code)
			}
			body := readActionable(t, w, http.StatusServiceUnavailable, "ledger_unavailable")
			if body["type"] != "ledger_unavailable" || w.Header().Get("Content-Type") != "application/json" ||
				w.Header().Get("X-Should-Retry") != "true" || !slices.Contains(w.Header().Values("Vary"), "Accept-Language") {
				t.Errorf("unexpected error response: headers %v, body %v", w.Header(), body)
			}
			rows, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
			if err != nil || len(rows) != 0 {
				t.Errorf("refused skill request wrote %d ledger rows, error = %v", len(rows), err)
			}
		})
	}
	for _, path := range []string{"/v1/skills", "/v1/models", "/v1/me/limits", "/.well-known/agent-skills/index.json", "/v1/skills/pull.sh"} {
		t.Run("unmetered"+path, func(t *testing.T) {
			if w := send(http.MethodGet, path, false); w.Code != http.StatusOK {
				t.Errorf("unmetered request = %d with assignment query unavailable: %s", w.Code, w.Body)
			}
		})
	}
}

func TestBillingNativeCostKnownAmountsOnly(t *testing.T) {
	e := limitsFixture(t)
	created := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, row := range []meter.Row{
		{RequestID: "free", Status: "ok", PriceSource: "rate_card", Microdollars: new(int64), Currency: "USD", NativeCurrency: "CNY", FXRateBps: 1250},
		{RequestID: "legacy", Status: "ok", PriceSource: "rate_card", Microdollars: new(int64(4_800_000)), Currency: "CNY"},
		{RequestID: "unpriced", Status: "ok", PriceSource: "unknown", Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, PriceStatus: "unknown"}}},
		{RequestID: "mixed", Status: "ok", Dims: []meter.Dim{
			{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 0.01, PriceStatus: "known"},
			{Dim: "output_tokens", Quantity: 1, Currency: "CNY", Cost: 0.02, PriceStatus: "known"},
		}},
		{RequestID: "pending", Status: "pending"},
		{RequestID: "unknown", Status: "unknown"},
		{RequestID: "refused", Status: "denied", PriceSource: priceNoEgress, Microdollars: new(int64), Currency: "USD"},
	} {
		row.Time, row.User, row.Capability = created, "bob", "model:fixture"
		if row.PriceSource == "rate_card" {
			row.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: row.Currency, PriceStatus: "known"}}
		}
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(), `
		UPDATE ledger_events SET native_currency = 'USD', native_cost_micros = 0, fx_rate_bps = 10000 WHERE request_id = 'legacy'
	`); err != nil {
		t.Fatal(err)
	}
	// Model a stored row whose dimensions were priced individually without a single settled amount.
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(), `
		UPDATE ledger_events SET price_source = 'dims', cost_pending = FALSE WHERE request_id = 'mixed'
	`); err != nil {
		t.Fatal(err)
	}
	const query = "?month=2026-12"
	response := limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", 200)
	var report struct {
		Requests []map[string]json.RawMessage `json:"requests"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"free": "0", "legacy": "4800000", "unpriced": "", "mixed": "", "pending": "", "unknown": "", "refused": "0"}
	for _, row := range report.Requests {
		id, err := strconv.Unquote(string(row["request_id"]))
		expected, exists := want[id]
		if err != nil || !exists {
			t.Fatalf("unexpected request in report: %v", row)
		}
		if got := string(row["native_cost_micros"]); got != expected {
			t.Errorf("%s native_cost_micros = %q, want %q (empty means omitted)", id, got, expected)
		}
		if id == "mixed" && (string(row["state"]) != `"pending"` || len(row["cost_micros"]) != 0) {
			t.Errorf("mixed-currency state and cost = %s,%s, want pending and omitted cost", row["state"], row["cost_micros"])
		}
		if id == "free" {
			if code, rate := string(row["native_currency"]), string(row["fx_rate_bps"]); code != `"CNY"` || rate != "1250" {
				t.Errorf("free native currency and FX rate = %s,%s, want CNY,1250", code, rate)
			}
		}
		delete(want, id)
	}
	if len(want) != 0 {
		t.Errorf("requests missing from report: %v", want)
	}
	csvResponse := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query+"&request_id=legacy", "alice", "", "", 200)
	rows, err := csv.NewReader(strings.NewReader(csvResponse.Body.String())).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("legacy CSV = %q, %v", csvResponse.Body, err)
	}
	cols := indexCSVColumns(rows[0])
	if a, c := rows[1][cols["x_tollarch_native_cost"]], rows[1][cols["x_tollarch_native_currency"]]; a != "4.800000" || c != "CNY" {
		t.Errorf("legacy CSV native amount = %s,%s, want 4.800000,CNY", a, c)
	}
	csvResponse = limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query+"&request_id=free", "alice", "", "", 200)
	rows, err = csv.NewReader(strings.NewReader(csvResponse.Body.String())).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("free CSV = %q, %v", csvResponse.Body, err)
	}
	got := []string{rows[1][cols["x_tollarch_native_cost"]], rows[1][cols["x_tollarch_native_currency"]], rows[1][cols["x_tollarch_fx_rate"]]}
	if want := []string{"0.000000", "CNY", "0.1250"}; !slices.Equal(got, want) {
		t.Errorf("free CSV native amount, currency and FX rate = %v, want %v", got, want)
	}

	csvResponse = limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query+"&request_id=mixed", "alice", "", "", 200)
	rows, err = csv.NewReader(csvResponse.Body).ReadAll()
	if err != nil || len(rows) != 2 {
		t.Fatalf("mixed CSV: got %d rows, want 2, error = %v", len(rows), err)
	}
	cols = indexCSVColumns(rows[0])
	if row := rows[1]; row[cols["x_tollarch_charge"]] != "pending" || row[cols["ListCost"]] != "" ||
		row[cols["BilledCost"]] != "" || row[cols["EffectiveCost"]] != "" || row[cols["x_tollarch_native_cost"]] != "" {
		t.Errorf("mixed CSV: want pending charge and empty amounts, got %v", row)
	}
}

func TestSanitizeCSVCellIsInjective(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in, want string
	}{
		{"-a", "'-a"},
		{"'-a", "''-a"},
		{"''-a", "'''-a"},
		{"'a", "''a"},
		{" =1", "' =1"},
		{"' =1", "'' =1"},
		{"a", "a"},
		{"", ""},
	}
	seen := make(map[string]string, len(cases))
	for _, tc := range cases {
		got := sanitizeCSVCell(tc.in)
		if got != tc.want {
			t.Errorf("sanitizeCSVCell(%q) = %q, want %q", tc.in, got, tc.want)
		}
		if prev, dup := seen[got]; dup {
			t.Errorf("collision: sanitizeCSVCell(%q) == sanitizeCSVCell(%q) == %q", prev, tc.in, got)
		}
		seen[got] = tc.in
		if restored := strings.TrimPrefix(got, "'"); restored != tc.in {
			t.Errorf("TrimPrefix(sanitizeCSVCell(%q), \"'\") = %q, want %q", tc.in, restored, tc.in)
		}
	}
}

func TestFOCUSCSVDistinguishesFormulaAndQuotedBillingGroups(t *testing.T) {
	e := limitsFixture(t)
	created := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		id, group string
	}{
		{"req-dash-sales", "-sales"},
		{"req-quote-dash-sales", "'-sales"},
	} {
		g := tc.group
		micros := int64(100_000)
		if err := e.g.Ledger.RecordDurable(meter.Row{
			Time:           created,
			RequestID:      tc.id,
			User:           "bob",
			Capability:     "model:fixture",
			Status:         "ok",
			PriceSource:    "rate_card",
			Microdollars:   &micros,
			Currency:       "USD",
			BillingGroupID: &g,
			Dims:           []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD", PriceStatus: "known"}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	resp := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv?month=2026-12", "alice", "", "", http.StatusOK)
	rows, err := csv.NewReader(resp.Body).ReadAll()
	if err != nil || len(rows) != 3 {
		t.Fatalf("export CSV = %d rows, err = %v", len(rows), err)
	}
	cols := indexCSVColumns(rows[0])
	got := map[string]string{}
	for _, row := range rows[1:] {
		got[row[cols["x_tollarch_request_id"]]] = row[cols["x_tollarch_billing_group_id"]]
	}
	if got["req-dash-sales"] != "'-sales" || got["req-quote-dash-sales"] != "''-sales" {
		t.Fatalf("exported x_tollarch_billing_group_id = %v, want req-dash-sales=%q and req-quote-dash-sales=%q", got, "'-sales", "''-sales")
	}
	if got["req-dash-sales"] == got["req-quote-dash-sales"] {
		t.Fatalf("collision in x_tollarch_billing_group_id: both exported %q", got["req-dash-sales"])
	}
	if strings.TrimPrefix(got["req-dash-sales"], "'") != "-sales" || strings.TrimPrefix(got["req-quote-dash-sales"], "'") != "'-sales" {
		t.Fatalf("restoring leading apostrophe failed: %v", got)
	}
}

func TestFOCUSAndBillingExportPreEgressRefusalsAsKnownZero(t *testing.T) {
	e := limitsFixture(t)
	if _, err := e.g.SetGuardrailPolicy(guardrails.Policy{Action: guardrails.ActionBlock, EnableSecrets: true}); err != nil {
		t.Fatal(err)
	}

	var upstreamHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		upstreamHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// Return 200 without usage so the request reaches the provider with unknown cost.
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	for _, name := range []string{"open", "restricted", "expensive"} {
		ch := slotChannel(name)
		ch.BaseURL = srv.URL + "/v1"
		outRate := int64(1_000_000)
		if name == "expensive" {
			outRate = 5_000_000_000_000
		}
		ch.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64), OutputMicrodollarsPer1M: &outRate}
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
	}
	// Restrict "restricted" to admins only so bob gets denied by missing access.
	limitsRequest(t, e, "PUT", "/admin/api/model-access/restricted", "alice", "", `{"groups":["admins"],"revision":0}`, http.StatusOK)
	// Give bob a tiny $0.01 daily limit so "expensive" is refused with 402 budget_exhausted.
	limitsRequest(t, e, "PUT", "/admin/api/limits/members/bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":10000}]}`, http.StatusOK)

	send := func(apiKey, model, prompt string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":%q}]}`, model, prompt)
		r := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+apiKey)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		e.g.Bus.Wait()
		return w
	}

	start := time.Now().UTC()

	// 1. Refused before provider by guardrail.
	guardResp := send("kb", "open", "AKIA"+strings.Repeat("Q", 16))
	if guardResp.Code != http.StatusBadRequest {
		t.Fatalf("guardrail refusal = %d %s", guardResp.Code, guardResp.Body.String())
	}
	guardID := guardResp.Header().Get("X-Tollarch-Request-Id")

	// 2. Refused before provider by missing access (carol's group has no model:* grant).
	accessResp := send("kc", "restricted", "hello")
	if accessResp.Code != http.StatusForbidden {
		t.Fatalf("access refusal = %d %s", accessResp.Code, accessResp.Body.String())
	}
	accessID := accessResp.Header().Get("X-Tollarch-Request-Id")

	// 3. Refused before provider by exhausted limit.
	limitResp := send("kb", "expensive", "hello")
	if limitResp.Code != http.StatusPaymentRequired {
		t.Fatalf("limit refusal = %d %s", limitResp.Code, limitResp.Body.String())
	}
	limitID := limitResp.Header().Get("X-Tollarch-Request-Id")

	if got := upstreamHits.Load(); got != 0 {
		t.Fatalf("pre-egress refusals reached provider %d times, want 0", got)
	}

	// 4. Reached provider, returned 200 with missing usage -> genuinely unknown cost.
	unknownResp := send("kb", "open", "hello")
	if unknownResp.Code != http.StatusOK {
		t.Fatalf("provider call without usage = %d %s", unknownResp.Code, unknownResp.Body.String())
	}
	unknownID := unknownResp.Header().Get("X-Tollarch-Request-Id")
	if got := upstreamHits.Load(); got != 1 {
		t.Fatalf("provider hits = %d, want 1", got)
	}

	// 5. Still-running pending attempt -> genuinely unknown cost.
	pendingID := "req-still-pending"
	if err := e.g.Ledger.RecordDurable(meter.Row{
		Time:       time.Now().UTC(),
		RequestID:  pendingID,
		User:       "bob",
		Capability: "model:managed/open",
		Status:     "pending",
	}); err != nil {
		t.Fatal(err)
	}

	end := time.Now().UTC().Add(time.Second)
	query := "?from=" + url.QueryEscape(start.Format(time.RFC3339Nano)) + "&to=" + url.QueryEscape(end.Format(time.RFC3339Nano))

	csvResp := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query, "alice", "", "", http.StatusOK)
	records, err := csv.NewReader(csvResp.Body).ReadAll()
	if err != nil || len(records) != 6 {
		t.Fatalf("CSV = %d rows, err = %v", len(records), err)
	}
	cols := indexCSVColumns(records[0])
	byID := map[string][]string{}
	for _, row := range records[1:] {
		byID[row[cols["x_tollarch_request_id"]]] = row
	}

	for name, id := range map[string]string{
		"guardrail": guardID,
		"access":    accessID,
		"limit":     limitID,
	} {
		row := byID[id]
		if row == nil {
			t.Fatalf("missing %s refusal row %s in CSV", name, id)
		}
		if row[cols["ListCost"]] != "0.000000" || row[cols["BilledCost"]] != "0.000000" ||
			row[cols["EffectiveCost"]] != "0.000000" || row[cols["BillingCurrency"]] != "USD" ||
			row[cols["x_tollarch_cost_pending"]] != "false" || row[cols["x_tollarch_charge"]] != chargeNotBilled {
			t.Errorf("%s refusal CSV = ListCost=%q BilledCost=%q EffectiveCost=%q Currency=%q cost_pending=%q charge=%q, want 0.000000/USD/false/not_billed",
				name, row[cols["ListCost"]], row[cols["BilledCost"]], row[cols["EffectiveCost"]],
				row[cols["BillingCurrency"]], row[cols["x_tollarch_cost_pending"]], row[cols["x_tollarch_charge"]])
		}
	}

	for name, id := range map[string]string{
		"missing_usage": unknownID,
		"pending":       pendingID,
	} {
		row := byID[id]
		if row == nil {
			t.Fatalf("missing %s row %s in CSV", name, id)
		}
		if row[cols["ListCost"]] != "" || row[cols["BilledCost"]] != "" ||
			row[cols["EffectiveCost"]] != "" || row[cols["BillingCurrency"]] != "" ||
			row[cols["x_tollarch_cost_pending"]] != "true" || row[cols["x_tollarch_charge"]] != chargePending {
			t.Errorf("%s unknown CSV = BilledCost=%q Currency=%q cost_pending=%q charge=%q, want empty/empty/true/pending",
				name, row[cols["BilledCost"]], row[cols["BillingCurrency"]], row[cols["x_tollarch_cost_pending"]], row[cols["x_tollarch_charge"]])
		}
	}

	// Billing reconciliation API must agree with the CSV for all 5 rows.
	billResp := limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", http.StatusOK)
	var report struct {
		Totals   billingTotals            `json:"totals"`
		ByGroup  map[string]billingTotals `json:"by_group"`
		Count    int                      `json:"count"`
		Requests []struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
			Cost      *int64 `json:"cost_micros"`
			Currency  string `json:"currency"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(billResp.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	// A refusal settles nothing, so no currency may appear, not even with zero.
	for group, totals := range report.ByGroup {
		if len(totals.SettledMicros) != 0 {
			t.Errorf("by_group[%q].settled_micros = %v, want no entry", group, totals.SettledMicros)
		}
	}
	if report.Count != 5 || len(report.Totals.SettledMicros) != 0 || len(report.ByGroup) == 0 ||
		report.Totals.Requests[chargeNotBilled] != 3 ||
		report.Totals.Requests[chargePending] != 1 ||
		report.Totals.Requests["running"] != 1 ||
		report.Totals.Requests[chargeUnpriced] != 0 {
		t.Fatalf("billing report mismatch: count=%d totals=%+v", report.Count, report.Totals)
	}
	reqByID := map[string]struct {
		State    string
		Cost     *int64
		Currency string
	}{}
	for _, r := range report.Requests {
		reqByID[r.RequestID] = struct {
			State    string
			Cost     *int64
			Currency string
		}{r.State, r.Cost, r.Currency}
	}
	for name, id := range map[string]string{"guardrail": guardID, "access": accessID, "limit": limitID} {
		r := reqByID[id]
		if r.State != chargeNotBilled || r.Cost == nil || *r.Cost != 0 || r.Currency != "USD" {
			t.Errorf("billing entry %s (%s) = state=%q cost=%v currency=%q, want not_billed/0/USD", name, id, r.State, r.Cost, r.Currency)
		}
	}
	for name, id := range map[string]string{"missing_usage": unknownID, "pending": pendingID} {
		r := reqByID[id]
		wantState := chargePending
		if name == "pending" {
			wantState = "running"
		}
		if r.State != wantState || r.Cost != nil || r.Currency != "" {
			t.Errorf("billing entry %s (%s) = state=%q cost=%v currency=%q, want %s/nil/empty", name, id, r.State, r.Cost, r.Currency, wantState)
		}
	}
}

// A refusal or unpriced skill read has a known cost of zero but is no settled
// charge: it adds neither a currency nor a zero to the totals of the period and
// of its billing group.
func TestBillingTotalsLeaveOutRefusals(t *testing.T) {
	e := limitsFixture(t)
	created := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	for _, row := range []meter.Row{
		{RequestID: "charged", Capability: "model:managed/demo", Status: "ok", PriceSource: "rate_card", Microdollars: new(int64(4_800_000)), Currency: "CNY", BillingGroupID: new("eng"),
			Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "CNY", PriceStatus: "known"}}},
		{RequestID: "refused-beside", Capability: "model:managed/demo", Status: "denied", Error: "budget exhausted", PriceSource: "unknown", CostPending: true, BillingGroupID: new("eng")},
		{RequestID: "provider-429-beside", Capability: "model:managed/demo", Status: "error", Error: errModelFailure.Error(), PriceSource: "unknown", CostPending: true, BillingGroupID: new("eng"),
			Attempts: []meter.Attempt{{Status: "error", HTTPStatus: http.StatusTooManyRequests}}},
		{RequestID: "skill-beside", Capability: "skill:notes", Status: "ok", CostPending: true, BillingGroupID: new("eng"),
			Dims: []meter.Dim{{Dim: "read", Quantity: 1, PriceStatus: "unknown"}}},
		{RequestID: "refused-alone", Capability: "model:managed/demo", Status: "denied", PriceSource: priceNoEgress, Microdollars: new(int64), Currency: "USD", BillingGroupID: new("ops")},
		{RequestID: "provider-503-alone", Capability: "model:managed/demo", Status: "error", Error: errModelFailure.Error(), PriceSource: "unknown", CostPending: true, BillingGroupID: new("ops"),
			Attempts: []meter.Attempt{{Status: "error", HTTPStatus: http.StatusServiceUnavailable, FailureClass: "overloaded"}}},
	} {
		row.Time, row.User = created, "bob"
		if err := e.g.Ledger.RecordDurable(row); err != nil {
			t.Fatal(err)
		}
	}
	w := limitsRequest(t, e, "GET", "/admin/api/usage/billing?month=2026-12", "alice", "", "", http.StatusOK)
	var report struct {
		Totals   billingTotals            `json:"totals"`
		ByGroup  map[string]billingTotals `json:"by_group"`
		Requests []struct {
			RequestID string `json:"request_id"`
			State     string `json:"state"`
			Cost      *int64 `json:"cost_micros"`
			Currency  string `json:"currency"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	cny := map[string]int64{"CNY": 4_800_000}
	if got := report.Totals.SettledMicros; !maps.Equal(got, cny) {
		t.Errorf("totals.settled_micros = %v, want %v", got, cny)
	}
	if got := report.ByGroup["eng"].SettledMicros; !maps.Equal(got, cny) {
		t.Errorf("by_group.eng.settled_micros = %v, want %v", got, cny)
	}
	if got := report.ByGroup["ops"]; len(got.SettledMicros) != 0 || got.Requests[chargeNotBilled] != 2 {
		t.Errorf("by_group.ops = %+v, want two refusals and no settled currency", got)
	}
	for _, row := range report.Requests {
		want := map[string]int64{"charged": 4_800_000}[row.RequestID]
		wantState := chargeNotBilled
		wantCur := "USD"
		if row.RequestID == "charged" {
			wantState, wantCur = "settled", "CNY"
		}
		if row.State != wantState || row.Cost == nil || *row.Cost != want || row.Currency != wantCur {
			t.Errorf("%s = state=%q cost=%v currency=%q, want %s/%d/%s", row.RequestID, row.State, row.Cost, row.Currency, wantState, want, wantCur)
		}
	}
}

// A list that cannot be read says nothing about what was sent, and a refusal with
// an amount or with usage contradicts itself (INV-03).
func TestBillingExportKeepsDamagedRowsUnknown(t *testing.T) {
	e := limitsFixture(t)
	created := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	refusal := meter.Row{Capability: "model:managed/demo", Status: "denied", Error: "budget exhausted", PriceSource: "unknown", CostPending: true}
	unsent := meter.Row{Capability: "model:managed/demo", Status: "error", Error: "route_cooling_down", PriceSource: "unknown", CostPending: true}
	zero := meter.Row{Capability: "model:managed/demo", Status: "denied", Error: "budget exhausted", PriceSource: priceNoEgress, Microdollars: new(int64), Currency: "USD"}
	provider429 := meter.Row{Capability: "model:managed/demo", Status: "error", Error: errModelFailure.Error(), PriceSource: "unknown", CostPending: true,
		Attempts: []meter.Attempt{{Status: "error", HTTPStatus: http.StatusTooManyRequests}}}
	skillRead := meter.Row{Capability: "skill:notes", Status: "ok", CostPending: true,
		Dims: []meter.Dim{{Dim: "read", Quantity: 1, PriceStatus: "unknown"}}}
	for id, tc := range map[string]struct {
		row        meter.Row
		damage     string // SET clause
		known      bool
		wantCharge string // defaults to chargeNotBilled
	}{
		"readable":                        {refusal, `attempts_json = '[]'`, true, ""},
		"readable-unsent":                 {unsent, `input_tokens = 0`, true, ""},
		"readable-zero":                   {zero, `native_cost_micros = 0`, true, ""},
		"readable-provider-429":           {provider429, `input_tokens = 0`, true, ""},
		"readable-skill":                  {skillRead, `input_tokens = 0`, true, ""},
		"null-attempts":                   {refusal, `attempts_json = 'null'`, false, ""},
		"truncated-attempts":              {refusal, `attempts_json = '[{"status":"error","http_status":500}'`, false, ""},
		"object-attempts":                 {unsent, `attempts_json = '{"oops":1}'`, false, ""},
		"provider-429-corrupt-field":      {provider429, `attempts_json = '[{"status":"error","http_status":429,"latency_ms":"oops"}]'`, false, ""},
		"provider-429-truncated-attempts": {provider429, `attempts_json = '[{"status":"error","http_status":429}'`, false, chargePending},
		"provider-429-tokens":             {provider429, `input_tokens = 7`, false, ""},
		"provider-429-settled-cost":       {provider429, `settled_cost_micros = 700`, false, ""},
		"provider-429-native-amount":      {provider429, `native_currency = 'USD', native_cost_micros = 700`, false, ""},
		"provider-429-zero-pending":       {provider429, `microdollars = 0, cost_pending = 1`, false, ""},
		"provider-429-bad-currency":       {provider429, `currency = '?'`, false, ""},
		"skill-with-attempts":             {skillRead, `attempts_json = '[{"status":"ok","http_status":200}]'`, false, ""},
		"skill-with-token-dim":            {skillRead, `dims_json = '[{"dim":"input_tokens","quantity":5}]'`, false, ""},
		"skill-with-tokens":               {skillRead, `input_tokens = 5`, false, ""},
		"skill-truncated-dims":            {skillRead, `dims_json = '[{"dim":"read"'`, false, ""},
		"truncated-dims":                  {refusal, `dims_json = '[{"dim":"input_tokens","quantity":7'`, false, ""},
		"dims-of-texts":                   {refusal, `dims_json = '["x"]'`, false, ""},
		"dims-with-usage":                 {refusal, `dims_json = '[{"dim":"input_tokens","quantity":7}]'`, false, ""},
		"amount-pending":                  {refusal, `microdollars = 700`, false, ""},
		"settled-cost-refusal":            {refusal, `settled_cost_micros = 700`, false, ""},
		"zero-pending":                    {zero, `cost_pending = 1`, false, ""},
		"zero-unknown-source":             {zero, `price_source = 'unknown'`, false, ""},
		"negative-amount":                 {zero, `microdollars = -700`, false, ""},
		"amount-no-currency":              {zero, `microdollars = 700, currency = '?'`, false, ""},
		"zero-no-currency":                {zero, `currency = '?'`, false, ""},
		"native-amount":                   {zero, `native_currency = 'USD', native_cost_micros = 700`, false, ""},
		"native-negative":                 {zero, `native_currency = 'USD', native_cost_micros = -700`, false, ""},
		"tokens-unsent":                   {unsent, `input_tokens = 7`, false, ""},
		"tokens-refused":                  {refusal, `cache_write_tokens = 7`, false, ""},
	} {
		t.Run(id, func(t *testing.T) {
			tc.row.Time, tc.row.RequestID, tc.row.User = created, id, "bob"
			if err := e.g.Ledger.RecordDurable(tc.row); err != nil {
				t.Fatal(err)
			}
			if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
				`UPDATE ledger_events SET `+tc.damage+` WHERE request_id = ?`, id); err != nil {
				t.Fatal(err)
			}
			wantCharge := cmp.Or(tc.wantCharge, chargeNotBilled)
			want, wantCost := []string{"", "", "", "", "", "true", wantCharge}, ""
			if tc.known {
				want, wantCost = knownZeroCells, "0"
			}
			if got, cost := billingExportOf(t, e, "?month=2026-12&request_id="+id); !slices.Equal(got, want) || cost != wantCost {
				t.Errorf("CSV amounts, currency, pending and charge = %q, want %q; report cost_micros = %q, want %q", got, want, cost, wantCost)
			}
		})
	}
}

func TestRecordedNothingRejectsAttemptDimsAndNullLists(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ev   meter.LedgerEvent
	}{
		{"attempt_with_dims", meter.LedgerEvent{
			Status:       "error",
			Capability:   "model:managed/demo",
			AttemptsJSON: `[{"status":"error","http_status":429,"dims":[{"dim":"input_tokens","quantity":7}]}]`,
			DimsJSON:     `[]`,
		}},
		{"null_attempts_json", meter.LedgerEvent{
			Status:       "denied",
			Capability:   "model:managed/demo",
			AttemptsJSON: `null`,
			DimsJSON:     `[]`,
		}},
		{"settled_cost_micros_nonzero", meter.LedgerEvent{
			Status:            "error",
			Capability:        "model:managed/demo",
			AttemptsJSON:      `[{"status":"error","http_status":429}]`,
			DimsJSON:          `[]`,
			SettledCostMicros: 700,
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := meter.VerdictRow(tc.ev, true)
			if cur, ok := recordedNothing(tc.ev, row); ok {
				t.Errorf("recordedNothing(%s) = (%q, true), want unknown (false)", tc.name, cur)
			}
		})
	}
}

func TestBillingExportByRecordKind(t *testing.T) {
	e := limitsFixture(t)
	created := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	firstByte := int64(42)
	unknown := func(charge string) []string { return []string{"", "", "", "", "", "true", charge} }
	modelErr := func(attempts ...meter.Attempt) meter.Row {
		return meter.Row{Capability: "model:managed/demo", Status: "error", Error: errModelFailure.Error(), CostPending: true, Attempts: attempts}
	}
	for _, tc := range []struct {
		id, damage, wantState, wantCost, wantCurrency string
		row                                           meter.Row
		wantCells                                     []string
	}{
		{"never-sent", "", chargeNotBilled, "0", `"USD"`, meter.Row{Capability: "model:managed/demo", Status: "denied", Error: access.ErrBudget.Error(), PriceSource: "unknown", CostPending: true}, knownZeroCells},
		{"never-connected", "", chargeNotBilled, "0", `"USD"`, modelErr(meter.Attempt{Status: "error", FailureStage: model.StageConnect}), knownZeroCells},
		{"provider-429", "", chargeNotBilled, "0", `"USD"`, modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusTooManyRequests}), knownZeroCells},
		{"provider-503-overloaded", "", chargeNotBilled, "0", `"USD"`, modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusServiceUnavailable, FailureClass: "overloaded"}), knownZeroCells},
		{"provider-503-unclassified", "", chargePending, "", "", modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusServiceUnavailable}), unknown(chargePending)},
		{"http-200-inline-error", "", chargeNotBilled, "0", `"USD"`, modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusOK, FailureClass: "overloaded"}), knownZeroCells},
		{"first-byte-then-error", "", chargePending, "", "", modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusOK, FailureClass: "overloaded", FirstByteMS: &firstByte}), unknown(chargePending)},
		{"client-left", "", chargePending, "", "", meter.Row{Capability: "model:managed/demo", Status: "aborted", Error: context.Canceled.Error(), CostPending: true, Attempts: []meter.Attempt{{Status: "error", HTTPStatus: http.StatusOK, FailureClass: "overloaded", EndedBy: meter.EndedByClient}}}, unknown(chargePending)},
		{"damaged-attempts", `attempts_json = '[{"status":"error","http_status":429,"latency_ms":"oops"}]'`, chargeNotBilled, "", "", modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusTooManyRequests}), unknown(chargeNotBilled)},
		{"token-count-present", `input_tokens = 7`, chargeNotBilled, "", "", modelErr(meter.Attempt{Status: "error", HTTPStatus: http.StatusTooManyRequests}), unknown(chargeNotBilled)},
		{"skill-read", "", chargeNotBilled, "0", `"USD"`, meter.Row{Capability: "skill:notes", Status: "ok", CostPending: true, Dims: []meter.Dim{{Dim: "read", Quantity: 1, PriceStatus: "unknown"}}}, knownZeroCells},
		{"mcp-tool-failed", "", chargeNotBilled, "", "", meter.Row{Capability: "mcp:docs", Status: "error", Error: mcp.ErrRefused.Error() + ": HTTP 404", CostPending: true}, unknown(chargeNotBilled)},
		{"mcp-not-reached", "", chargeNotBilled, "0", `"USD"`, meter.Row{Capability: "mcp:docs", Status: "error", Error: mcp.ErrNotReached.Error(), CostPending: true}, knownZeroCells},
		{"status-unknown", "", chargePending, "", "", meter.Row{Capability: "model:managed/demo", Status: "unknown", Error: model.ErrAcceptanceUnknown.Error(), CostPending: true, Attempts: []meter.Attempt{{Status: "unknown"}}}, unknown(chargePending)},
		{"status-pending", "", "running", "", "", meter.Row{Capability: "model:managed/demo", Status: "pending"}, unknown(chargePending)},
	} {
		t.Run(tc.id, func(t *testing.T) {
			tc.row.Time, tc.row.RequestID, tc.row.User = created, tc.id, "bob"
			if err := e.g.Ledger.RecordDurable(tc.row); err != nil {
				t.Fatal(err)
			}
			if tc.damage != "" {
				if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
					`UPDATE ledger_events SET `+tc.damage+` WHERE request_id = ?`, tc.id); err != nil {
					t.Fatal(err)
				}
			}
			query := "?month=2026-12&request_id=" + tc.id
			records, err := csv.NewReader(limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query, "alice", "", "", http.StatusOK).Body).ReadAll()
			if err != nil || len(records) != 2 {
				t.Fatalf("CSV = %v, %v", records, err)
			}
			cols := indexCSVColumns(records[0])
			var gotCells []string
			for _, name := range []string{"ListCost", "BilledCost", "EffectiveCost", "x_tollarch_native_cost", "BillingCurrency", "x_tollarch_cost_pending", "x_tollarch_charge"} {
				gotCells = append(gotCells, records[1][cols[name]])
			}
			if !slices.Equal(gotCells, tc.wantCells) {
				t.Errorf("CSV cells = %q, want %q", gotCells, tc.wantCells)
			}
			var report struct {
				Requests []map[string]json.RawMessage `json:"requests"`
			}
			w := limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", http.StatusOK)
			if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || len(report.Requests) != 1 {
				t.Fatalf("report = %s, %v", w.Body, err)
			}
			r := report.Requests[0]
			if gotState := string(r["state"]); gotState != strconv.Quote(tc.wantState) {
				t.Errorf("report state = %s, want %q", gotState, tc.wantState)
			}
			if gotCost := string(r["cost_micros"]); gotCost != tc.wantCost {
				t.Errorf("report cost_micros = %q, want %q", gotCost, tc.wantCost)
			}
			if gotCur := string(r["currency"]); gotCur != tc.wantCurrency {
				t.Errorf("report currency = %q, want %q", gotCur, tc.wantCurrency)
			}
		})
	}
}

var knownZeroCells = []string{"0.000000", "0.000000", "0.000000", "0.000000", "USD", "false", chargeNotBilled}

// billingExportOf reads the one request that query selects: the amounts, the
// currency, pending and the charge of the CSV, and cost_micros of the report,
// which is empty when the report leaves it out.
func billingExportOf(t *testing.T, e *env, query string) (cells []string, cost string) {
	t.Helper()
	records, err := csv.NewReader(limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query, "alice", "", "", http.StatusOK).Body).ReadAll()
	if err != nil || len(records) != 2 {
		t.Fatalf("CSV = %v, %v", records, err)
	}
	cols := indexCSVColumns(records[0])
	for _, name := range []string{"ListCost", "BilledCost", "EffectiveCost", "x_tollarch_native_cost", "BillingCurrency", "x_tollarch_cost_pending", "x_tollarch_charge"} {
		cells = append(cells, records[1][cols[name]])
	}
	var report struct {
		Requests []map[string]json.RawMessage `json:"requests"`
	}
	w := limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", http.StatusOK)
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil || len(report.Requests) != 1 {
		t.Fatalf("report = %s, %v", w.Body, err)
	}
	return cells, string(report.Requests[0]["cost_micros"])
}

// An MCP call costs a known zero only when it provably did not reach the server.
// Each record here is the one that the call itself wrote.
func TestBillingExportKeepsMCPCallsThatReachedTheServerUnknown(t *testing.T) {
	refused := mcp.ErrRefused.Error() + ": HTTP 404: "
	for name, tc := range map[string]struct {
		base     string // the server at /closed opens no session
		running  bool
		reopen   func(w http.ResponseWriter, r *http.Request, leave func()) // the second session
		recorded string
		sent     bool
	}{
		"the client left while the session was opened again": {base: "/own", running: true, recorded: "context canceled: " + refused, sent: true,
			reopen: func(_ http.ResponseWriter, r *http.Request, leave func()) {
				leave()
				<-r.Context().Done()
			}},
		"the session could not be opened again": {base: "/own", running: true, recorded: refused, sent: true,
			reopen: func(w http.ResponseWriter, _ *http.Request, _ func()) { w.WriteHeader(http.StatusUnauthorized) }},
		"not reached": {recorded: mcp.ErrNotReached.Error()},
		"not opened":  {base: "/closed", running: true, recorded: mcp.ErrNotOpened.Error()},
	} {
		t.Run(name, func(t *testing.T) {
			e := limitsFixture(t)
			p, err := e.g.Access.PrincipalFor("bob")
			if err != nil {
				t.Fatal(err)
			}
			ctx, leave := context.WithCancel(context.WithValue(t.Context(), ctxKey{}, p))
			defer leave()
			var opened, called atomic.Int32
			answer := func(w http.ResponseWriter, r *http.Request, req mcp.Request) {
				switch {
				case req.Method == "tools/call":
					called.Add(1)
					w.WriteHeader(http.StatusNotFound)
				case req.Method == "initialize" && opened.Add(1) > 1:
					tc.reopen(w, r, leave)
				default:
					w.Header().Set("Mcp-Session-Id", "first")
					fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{}}`, cmp.Or(string(req.ID), "null"))
				}
			}
			if !tc.running {
				answer = nil
			}
			pricedTool(t, e, "docs", tc.base, answer)
			if res, err := (mcpProvider{g: e.g}).CallTool(ctx, "docs__lookup", nil); err != nil || !res.IsError {
				t.Fatalf("result = %+v, %v", res, err)
			}
			e.g.Bus.Wait()

			rows := listRequests(t, e, "type=mcp&limit=1").Rows
			if len(rows) != 1 || rows[0].Status != "error" || !strings.HasPrefix(rows[0].Error, tc.recorded) || (called.Load() == 1) != tc.sent {
				t.Fatalf("calls = %d, record = %+v, want an error that starts with %q", called.Load(), rows, tc.recorded)
			}
			want, wantCost := knownZeroCells, "0"
			if tc.sent {
				want, wantCost = []string{"", "", "", "", "", "true", chargeNotBilled}, ""
			}
			if got, cost := billingExportOf(t, e, "?request_id="+rows[0].RequestID+"&month="+rows[0].Time.UTC().Format("2006-01")); !slices.Equal(got, want) || cost != wantCost {
				t.Errorf("CSV amounts, currency, pending and charge = %q, want %q; report cost_micros = %q, want %q", got, want, cost, wantCost)
			}
			// My usage and the map of the overview read the same rule.
			if sent, outcome := usageFacts(rows[0].Row, chargeNotBilled).Sent, flowOutcome(rows[0].Row); sent != tc.sent || (outcome == "unsent") == tc.sent {
				t.Errorf("sent = %t, outcome = %q, want sent = %t", sent, outcome, tc.sent)
			}
		})
	}
}

type capturedSlogRecord struct {
	level     slog.Level
	message   string
	requestID string
	attrs     string
}

type captureSlogHandler struct {
	mu      sync.Mutex
	records []capturedSlogRecord
}

func (h *captureSlogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	rec := capturedSlogRecord{level: r.Level, message: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "request_id" {
			rec.requestID = a.Value.String()
		}
		rec.attrs += a.String() + " "
		return true
	})
	h.mu.Lock()
	h.records = append(h.records, rec)
	h.mu.Unlock()
	return nil
}
func (h *captureSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(string) slog.Handler      { return h }

func (h *captureSlogHandler) snapshot() []capturedSlogRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.records)
}

func (h *captureSlogHandler) reset() {
	h.mu.Lock()
	h.records = nil
	h.mu.Unlock()
}

type cancelAfterNBytesWriter struct {
	*httptest.ResponseRecorder
	limit   int
	written int
	cancel  context.CancelFunc
	fail    bool
}

func (w *cancelAfterNBytesWriter) Write(p []byte) (int, error) {
	if w.written >= w.limit {
		w.cancel()
		if w.fail {
			return 0, io.ErrClosedPipe
		}
	}
	if w.written+len(p) > w.limit {
		keep := max(0, w.limit-w.written)
		if keep > 0 {
			n, _ := w.ResponseRecorder.Write(p[:keep])
			w.written += n
		}
		w.cancel()
		if w.fail {
			return keep, io.ErrClosedPipe
		}
		n, err := w.ResponseRecorder.Write(p[keep:])
		w.written += n
		return keep + n, err
	}
	n, err := w.ResponseRecorder.Write(p)
	w.written += n
	return n, err
}

func TestFOCUSExportLogsClientCancelAtInfoAndReadFailureAtError(t *testing.T) {
	e := limitsFixture(t)
	created := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	micros := int64(1000)
	// Seed enough rows to exceed csv.Writer's 4 KiB buffer so bytes flush to ResponseWriter mid-download.
	for i := range 60 {
		if err := e.g.Ledger.RecordDurable(meter.Row{
			Time:         created.Add(time.Duration(i) * time.Second),
			RequestID:    fmt.Sprintf("req-cancel-%03d", i),
			User:         "bob",
			Capability:   "model:managed/demo",
			Status:       "ok",
			PriceSource:  "rate_card",
			Microdollars: &micros,
			Currency:     "USD",
			Dims:         []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", PriceStatus: "known"}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	handler := &captureSlogHandler{}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(prevLogger)

	adminCookie := issueSessionCookie(t, e.g, "alice", time.Hour)

	for _, tc := range []struct {
		name string
		fail bool
	}{
		{name: "write_error_after_cancel", fail: true},
		{name: "context_canceled_mid_stream", fail: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler.reset()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv?month=2026-12", nil).WithContext(ctx)
			req.AddCookie(adminCookie)
			rec := httptest.NewRecorder()
			writer := &cancelAfterNBytesWriter{
				ResponseRecorder: rec,
				limit:            512,
				cancel:           cancel,
				fail:             tc.fail,
			}

			var panicked any
			func() {
				defer func() { panicked = recover() }()
				e.g.handleUsageExportFOCUS(writer, req)
			}()
			if panicked != http.ErrAbortHandler {
				t.Fatalf("expected http.ErrAbortHandler panic, got %v", panicked)
			}
			if rec.Body.Len() == 0 {
				t.Fatalf("expected partial CSV bytes written before disconnect")
			}
			if strings.Contains(rec.Body.String(), `"error"`) || strings.Contains(rec.Body.String(), "ledger_unavailable") {
				t.Fatalf("wrote JSON error body after CSV bytes were sent: %q", rec.Body.String())
			}

			reqID := rec.Header().Get("X-Tollarch-Request-Id")
			if reqID == "" {
				t.Fatal("missing X-Tollarch-Request-Id")
			}
			var infoCount, errorCount int
			for _, entry := range handler.snapshot() {
				if entry.level >= slog.LevelError {
					errorCount++
				}
				if entry.level == slog.LevelInfo && entry.requestID == reqID {
					infoCount++
				}
			}
			if errorCount != 0 {
				t.Errorf("got %d Error-level logs for client-canceled download, want 0 (records=%+v)", errorCount, handler.snapshot())
			}
			if infoCount != 1 {
				t.Errorf("got %d Info-level logs with request_id %q, want 1 (records=%+v)", infoCount, reqID, handler.snapshot())
			}
		})
	}

	// Real ledger read failure must still log at Error level.
	t.Run("real_ledger_read_failure", func(t *testing.T) {
		handler.reset()
		if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(), `ALTER TABLE ledger_events RENAME TO unavailable_ledger`); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv?month=2026-12", nil)
		req.AddCookie(adminCookie)
		rec := httptest.NewRecorder()
		e.g.handleUsageExportFOCUS(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("status = %d, want 503", rec.Code)
		}
		reqID := rec.Header().Get("X-Tollarch-Request-Id")
		var errorCount int
		for _, entry := range handler.snapshot() {
			if entry.level >= slog.LevelError && entry.requestID == reqID {
				errorCount++
			}
		}
		if errorCount != 1 {
			t.Errorf("got %d Error-level logs for real ledger read failure with request_id %q, want 1 (records=%+v)", errorCount, reqID, handler.snapshot())
		}
	})
}

// leavingClient is the context of a request whose client leaves. Err reports it
// at once. Done never closes: database/sql watches it on its own goroutine and
// would end the read before or after the next row, as it happens.
type leavingClient struct {
	context.Context
	gone atomic.Bool
}

func (c *leavingClient) Err() error {
	if c.gone.Load() {
		return context.Canceled
	}
	return nil
}

// A stored value that cannot be read is a fault of the ledger, also when the
// client leaves at that moment, and the value stays out of the log (INV-07).
func TestUsageReadFaultWhileTheClientLeaves(t *testing.T) {
	const secret = "SECRET-STORED-VALUE"
	e := limitsFixture(t)
	created := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	for i := range 60 {
		if err := e.g.Ledger.RecordDurable(meter.Row{Time: created.Add(time.Duration(i) * time.Second), RequestID: fmt.Sprintf("req-fault-%03d", i),
			User: "bob", Capability: "model:managed/demo", Status: "ok", PriceSource: "rate_card", Microdollars: new(int64(1000)), Currency: "USD",
			Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", PriceStatus: "known"}}}); err != nil {
			t.Fatal(err)
		}
	}
	const month = "?month=2026-12"
	// The CSV reaches the client in pieces of 4096 bytes. The client leaves during
	// the first one, which goes out while the row that crosses its end is written.
	// The next row is the damaged one.
	whole := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+month, "alice", "", "", http.StatusOK).Body.String()
	lines := strings.Split(whole, "\n")
	next := lines[strings.Count(whole[:4096], "\n")+1]
	damaged := next[strings.Index(next, "req-fault-"):][:len("req-fault-000")]
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(),
		`UPDATE ledger_events SET latency_ms = ? WHERE request_id = ?`, secret, damaged); err != nil {
		t.Fatal(err)
	}

	handler := &captureSlogHandler{}
	previous := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(previous)
	check := func(t *testing.T, requestID string) {
		t.Helper()
		var levels []slog.Level
		for _, entry := range handler.snapshot() {
			if entry.requestID == requestID {
				levels = append(levels, entry.level)
			}
			if strings.Contains(entry.message+entry.attrs, secret) {
				t.Errorf("the log has the stored value: %+v", entry)
			}
		}
		if !slices.Equal(levels, []slog.Level{slog.LevelError}) {
			t.Errorf("levels = %v, want one Error (records=%+v)", levels, handler.snapshot())
		}
	}

	t.Run("export", func(t *testing.T) {
		handler.reset()
		ctx := &leavingClient{Context: t.Context()}
		req := httptest.NewRequest(http.MethodGet, "/admin/api/usage/export.csv"+month, nil).WithContext(ctx)
		req.AddCookie(issueSessionCookie(t, e.g, "alice", time.Hour))
		w := &cancelAfterNBytesWriter{ResponseRecorder: httptest.NewRecorder(), limit: 512, cancel: func() { ctx.gone.Store(true) }}
		func() {
			defer func() {
				if got := recover(); got != http.ErrAbortHandler {
					t.Errorf("panic = %v, want http.ErrAbortHandler", got)
				}
			}()
			e.g.handleUsageExportFOCUS(w, req)
		}()
		if !ctx.gone.Load() {
			t.Fatal("the client never left")
		}
		check(t, w.Header().Get("X-Tollarch-Request-Id"))
	})
	t.Run("reconciliation", func(t *testing.T) {
		handler.reset()
		ctx := &leavingClient{Context: t.Context()}
		ctx.gone.Store(true)
		w := httptest.NewRecorder()
		e.g.handleBillingReconciliation(w, httptest.NewRequest(http.MethodGet, "/admin/api/usage/billing"+month, nil).WithContext(ctx))
		check(t, w.Header().Get("X-Tollarch-Request-Id"))
	})
}

// endedRead is the context of a request that ends while the ledger is read:
// database/sql asks for Done when the query starts, and no row has been read.
type endedRead struct {
	context.Context
	end func()
}

func (c endedRead) Done() <-chan struct{} {
	c.end()
	return c.Context.Done()
}

// A shutdown cancels the request of a client that still waits, so the client gets
// an error and the log has one. Without the client nothing is written, and the
// connection is aborted: an empty 200 could pass for a complete answer.
func TestUsageReadEndedByShutdownIsNoClientDisconnect(t *testing.T) {
	e := limitsFixture(t)
	if err := e.g.Ledger.RecordDurable(meter.Row{Time: time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC), RequestID: "req-stopped", User: "bob",
		Capability: "model:managed/demo", Status: "ok", PriceSource: "rate_card", Microdollars: new(int64(1000)), Currency: "USD"}); err != nil {
		t.Fatal(err)
	}
	admin, err := e.g.Access.PrincipalFor("alice")
	if err != nil {
		t.Fatal(err)
	}
	handler := &captureSlogHandler{}
	previous := slog.Default()
	slog.SetDefault(slog.New(handler))
	defer slog.SetDefault(previous)

	for path, handle := range map[string]http.HandlerFunc{
		"/admin/api/usage/export.csv": e.g.handleUsageExportFOCUS,
		"/admin/api/usage/billing":    e.g.handleBillingReconciliation,
	} {
		for _, tc := range []struct {
			name  string
			cause error
			level slog.Level
		}{
			{"shutdown", ErrServerStopping, slog.LevelError},
			{"client left", nil, slog.LevelInfo},
		} {
			t.Run(path+" "+tc.name, func(t *testing.T) {
				handler.reset()
				ctx, cancel := context.WithCancelCause(context.WithValue(t.Context(), ctxKey{}, admin))
				defer cancel(nil)
				req := httptest.NewRequest(http.MethodGet, path+"?month=2026-12", nil).
					WithContext(endedRead{ctx, func() { cancel(tc.cause) }})
				w := httptest.NewRecorder()
				var panicked any
				func() {
					defer func() { panicked = recover() }()
					handle(w, req)
				}()
				if ctx.Err() == nil {
					t.Fatal("the request never ended")
				}

				records := handler.snapshot()
				if len(records) != 1 || records[0].level != tc.level || records[0].requestID != w.Header().Get("X-Tollarch-Request-Id") ||
					strings.Contains(records[0].message, "canceled by client") != (tc.cause == nil) {
					t.Errorf("log = %+v, want one record at %v", records, tc.level)
				}
				if tc.cause == nil {
					if panicked != http.ErrAbortHandler || w.Body.Len() != 0 {
						t.Errorf("panic = %v, body = %q, want an aborted connection and no body", panicked, w.Body)
					}
					return
				}
				var answer struct{ Error struct{ Type string } }
				if err := json.Unmarshal(w.Body.Bytes(), &answer); panicked != nil || w.Code != http.StatusServiceUnavailable || err != nil || answer.Error.Type != "ledger_unavailable" {
					t.Errorf("answer = %d %q (panic %v), want 503 ledger_unavailable", w.Code, w.Body, panicked)
				}
			})
		}
	}
}

func TestBillingGroupAuditRecordsPrincipalKind(t *testing.T) {
	e := limitsFixture(t)
	serviceID, _ := serviceAccountIn(t, e, "Report Runner", "eng")

	update := func(id, group string) string {
		t.Helper()
		var state access.BillingGroup
		getResp := limitsRequest(t, e, "GET", "/admin/api/billing-groups/"+id, "alice", "", "", http.StatusOK)
		if err := json.Unmarshal(getResp.Body.Bytes(), &state); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`{"primary_billing_group_id":%q,"revision":%q}`, group, state.Revision)
		putResp := limitsRequest(t, e, "PUT", "/admin/api/billing-groups/"+id, "alice", "", body, http.StatusOK)
		return putResp.Header().Get("X-Tollarch-Request-Id")
	}

	personReqID := update("bob", "eng")
	svcReqID := update(serviceID, "eng")

	for _, tc := range []struct {
		name     string
		reqID    string
		wantKind string
		wantName string
	}{
		{"person", personReqID, "person", ""},
		{"service_account", svcReqID, "service_account", "Report Runner"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := readHistory(t, e, url.Values{"request_id": {tc.reqID}})
			if len(page.Events) != 1 {
				t.Fatalf("expected 1 audit event for %s, got %+v", tc.name, page.Events)
			}
			ev := page.Events[0]
			if ev.Action != "billing_group.update" || ev.TargetKind != tc.wantKind {
				t.Fatalf("%s audit = action=%q target_kind=%q, want billing_group.update / %q", tc.name, ev.Action, ev.TargetKind, tc.wantKind)
			}
			if tc.wantName != "" && ev.TargetName != tc.wantName {
				t.Fatalf("%s target_name = %q, want %q", tc.name, ev.TargetName, tc.wantName)
			}
		})
	}
}

func TestBatchGroupMembersRejectsPaddedIDsAndProvisionsNewMembers(t *testing.T) {
	e := limitsFixture(t)
	ctx := t.Context()

	limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", `{"members":["bob"]}`, http.StatusOK)
	before, err := e.g.Access.GroupMembers(ctx, "eng")
	if err != nil || !slices.Equal(before, []string{"bob"}) {
		t.Fatalf("initial eng members = %v, %v", before, err)
	}

	// Leading or trailing whitespace must return 400 and leave all memberships unchanged,
	// even when valid IDs appear in the same batch.
	for _, body := range []string{
		`{"members":["bob "]}`,
		`{"members":[" bob"]}`,
		`{"members":["bob","bob "]}`,
		`{"members":["carol"," bob"]}`,
	} {
		w := limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", body, http.StatusBadRequest)
		var respErr struct {
			Error struct {
				Type string `json:"type"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &respErr); err != nil || respErr.Error.Type != "invalid_request" {
			t.Fatalf("padded batch %s response = %s (%v), want invalid_request", body, w.Body.String(), err)
		}
		after, err := e.g.Access.GroupMembers(ctx, "eng")
		if err != nil || !slices.Equal(after, []string{"bob"}) {
			t.Fatalf("after rejected batch %s: eng members = %v, want [bob] (%v)", body, after, err)
		}
		for _, badID := range []string{"bob ", " bob"} {
			if _, err := e.g.Access.PrimaryBilling(ctx, badID); !errors.Is(err, access.ErrNotFound) {
				t.Fatalf("rejected batch %s created %q: PrimaryBilling err = %v", body, badID, err)
			}
		}
		audit, err := e.g.Access.QueryAuditEvents(ctx, access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
		if err != nil || len(audit) != 0 {
			t.Fatalf("rejected batch %s wrote audit events: %+v (%v)", body, audit, err)
		}
	}

	// Direct store/service callers must also reject padded IDs.
	for _, bad := range [][]string{{"bob "}, {" bob"}} {
		if err := e.g.Access.SetGroupMembersBatch(ctx, "eng", bad); err == nil {
			t.Fatalf("SetGroupMembersBatch(%v) succeeded, want error", bad)
		}
	}

	// A well-formed unknown ID is provisioned so OIDC sign-in without default groups succeeds.
	limitsRequest(t, e, http.MethodPut, "/admin/api/groups/eng/members", "alice", "", `{"members":["bob","newcomer"]}`, http.StatusOK)
	after, err := e.g.Access.GroupMembers(ctx, "eng")
	if err != nil || !slices.Equal(after, []string{"bob", "newcomer"}) {
		t.Fatalf("after provisioning newcomer: eng members = %v, %v", after, err)
	}
	if ok, err := e.g.Access.EnsureUser("newcomer", "New Comer", "newcomer@example.com", nil); !ok || err != nil {
		t.Fatalf("EnsureUser(newcomer) without default groups = (%v, %v), want (true, nil)", ok, err)
	}
}

func TestBillingReconciliationAcrossPeriodBoundaryAndCSVAgreement(t *testing.T) {
	e := limitsFixture(t)
	setRates(t, e, 0, `{"CNY":0.125}`, "USD")
	agent, key := serviceAccountIn(t, e, "Boundary runner", "eng", "design")

	assign := func(id, group string) {
		t.Helper()
		path := "/admin/api/billing-groups/" + id
		cur := svcJSON[access.BillingGroup](t, limitsRequest(t, e, "GET", path, "alice", "", "", 200))
		body := fmt.Sprintf(`{"primary_billing_group_id":%q,"revision":%q}`, group, cur.Revision)
		limitsRequest(t, e, "PUT", path, "alice", "", body, 200)
	}
	assign(agent, "eng")
	assign("bob", "")

	// Request 1 starts before the period boundary and settles after it.
	req1Entered := make(chan struct{})
	req1Release := make(chan struct{})
	reply := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}
	for _, spec := range []struct {
		name, currency string
		micros         int64
		hold           bool
	}{
		{"cny-boundary", "CNY", 8_000_000, true}, // 8.000000 CNY -> 1.000000 USD at 0.1250
		{"usd-after", "USD", 2_500_000, false},   // 2.500000 USD
		{"eur-exempt", "EUR", 3_250_000, false},  // 3.250000 EUR (unrated, stays EUR)
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if spec.hold {
				close(req1Entered)
				<-req1Release
			}
			reply(w)
		}))
		t.Cleanup(srv.Close)
		ch := slotChannel(spec.name)
		ch.BaseURL = srv.URL + "/v1"
		ch.RateCard = &pricing.RateCard{
			Currency:                spec.currency,
			InputMicrodollarsPer1M:  new(int64),
			OutputMicrodollarsPer1M: new(spec.micros * 1_000_000),
		}
		if _, err := e.g.saveChannel(ch, true); err != nil {
			t.Fatal(err)
		}
	}
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/eur-exempt", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)

	send := func(model, apiKey, task string) *httptest.ResponseRecorder {
		body := fmt.Sprintf(`{"model":%q,"max_tokens":1,"messages":[{"role":"user","content":"boundary"}]}`, model)
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+apiKey)
		if task != "" {
			r.Header.Set("X-Tollarch-Run-Id", task)
		}
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		return w
	}

	tz := time.FixedZone("UTC+8", 8*3600)
	req1Done := make(chan *httptest.ResponseRecorder, 1)
	go func() { req1Done <- send("cny-boundary", key, "cross-boundary-task") }()
	select {
	case <-req1Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not reach provider")
	}
	time.Sleep(5 * time.Millisecond)
	boundary := time.Now().In(tz)
	time.Sleep(5 * time.Millisecond)
	close(req1Release)
	req1Resp := <-req1Done
	if req1Resp.Code != http.StatusOK {
		t.Fatalf("req1: %d %s", req1Resp.Code, req1Resp.Body)
	}
	e.g.Bus.Wait()
	ev1 := limitsLedgerEvent(t, e, req1Resp)
	if !ev1.CreatedAt.Before(boundary) || ev1.SettledAt == nil || ev1.SettledAt.Before(boundary) {
		t.Fatalf("req1 did not span boundary %v: created=%v settled=%v", boundary, ev1.CreatedAt, ev1.SettledAt)
	}

	// Reassign the service account after the boundary, then send step 2 of the same task,
	// a quota-exempt EUR request, and an administrator test probe.
	assign(agent, "design")
	req2Resp := send("usd-after", key, "cross-boundary-task")
	if req2Resp.Code != http.StatusOK {
		t.Fatalf("req2: %d %s", req2Resp.Code, req2Resp.Body)
	}
	req3Resp := send("eur-exempt", "kb", "")
	if req3Resp.Code != http.StatusOK {
		t.Fatalf("req3: %d %s", req3Resp.Code, req3Resp.Body)
	}
	probeResp := limitsRequest(t, e, "POST", "/admin/api/channels/usd-after/probe", "alice", "", `{}`, 200)
	e.g.Bus.Wait()
	ev2 := limitsLedgerEvent(t, e, req2Resp)
	ev3 := limitsLedgerEvent(t, e, req3Resp)
	if derefString(ev1.RunID) == "" || derefString(ev1.RunID) != derefString(ev2.RunID) {
		t.Fatalf("spanning task run IDs mismatch: %q vs %q", derefString(ev1.RunID), derefString(ev2.RunID))
	}
	// Anchor the real gateway rows across a real +08:00 calendar boundary (2026-12-01T00:00:00+08:00,
	// which is 2026-11-30T16:00:00Z). req1 and req2 are 1 second apart on the same UTC day (Nov 30 UTC)
	// yet fall into different +08:00 months; req1 starts before local midnight and settles after it.
	const sqlLayout = "2006-01-02T15:04:05.000000000Z"
	novStart := time.Date(2026, 11, 1, 0, 0, 0, 0, tz)
	localMidnight := time.Date(2026, 12, 1, 0, 0, 0, 0, tz)
	decEnd := time.Date(2027, 1, 1, 0, 0, 0, 0, tz)
	probeID := probeResp.Header().Get("X-Tollarch-Request-Id")
	db := e.g.Access.SQLiteStore().DB()
	for _, ts := range []struct {
		id               string
		created, settled time.Time
	}{
		{ev1.RequestID, localMidnight.Add(-time.Second), localMidnight.Add(time.Second)},
		{ev2.RequestID, localMidnight, localMidnight.Add(2 * time.Second)},
		{ev3.RequestID, localMidnight.Add(5 * time.Minute), localMidnight.Add(5*time.Minute + time.Second)},
		{probeID, localMidnight.Add(10 * time.Minute), localMidnight.Add(10*time.Minute + time.Second)},
	} {
		if _, err := db.Exec(`UPDATE ledger_events SET created_at = ?, settled_at = ? WHERE request_id = ?`,
			ts.created.UTC().Format(sqlLayout), ts.settled.UTC().Format(sqlLayout), ts.id); err != nil {
			t.Fatalf("update timestamps for %s: %v", ts.id, err)
		}
	}

	checkSlice := func(name, query string, wantTotals map[string]int64, wantByGroup map[string]map[string]int64, wantCount int) {
		t.Helper()
		var report struct {
			Totals   billingTotals            `json:"totals"`
			ByGroup  map[string]billingTotals `json:"by_group"`
			Requests []struct {
				RequestID   string `json:"request_id"`
				AdminTest   bool   `json:"admin_test"`
				QuotaExempt bool   `json:"quota_exempt"`
			} `json:"requests"`
			Count int `json:"count"`
		}
		w := limitsRequest(t, e, "GET", "/admin/api/usage/billing"+query, "alice", "", "", 200)
		if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if report.Count != wantCount || !maps.Equal(report.Totals.SettledMicros, wantTotals) {
			t.Fatalf("%s: report = %+v, want count=%d totals=%v", name, report, wantCount, wantTotals)
		}
		if len(report.ByGroup) != len(wantByGroup) {
			t.Fatalf("%s: by_group = %+v, want %v", name, report.ByGroup, wantByGroup)
		}
		for g, wantCur := range wantByGroup {
			if !maps.Equal(report.ByGroup[g].SettledMicros, wantCur) {
				t.Fatalf("%s: group %q settled = %v, want %v", name, g, report.ByGroup[g].SettledMicros, wantCur)
			}
		}
		for _, entry := range report.Requests {
			switch entry.RequestID {
			case ev1.RequestID, ev2.RequestID:
				if entry.QuotaExempt {
					t.Errorf("%s: %s quota_exempt = true, want false", name, entry.RequestID)
				}
				if entry.AdminTest {
					t.Errorf("%s: %s admin_test = true, want false", name, entry.RequestID)
				}
			case ev3.RequestID:
				if !entry.QuotaExempt {
					t.Errorf("%s: %s quota_exempt = false, want true", name, entry.RequestID)
				}
			case probeID:
				if !entry.AdminTest {
					t.Errorf("%s: probe admin_test = false, want true", name)
				}
			}
		}

		csvW := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv"+query, "alice", "", "", 200)
		rows, err := csv.NewReader(csvW.Body).ReadAll()
		if err != nil || len(rows) != wantCount+1 {
			t.Fatalf("%s: CSV rows = %d, want %d (err=%v)", name, len(rows), wantCount+1, err)
		}
		cols := indexCSVColumns(rows[0])
		csvTotals := map[string]int64{}
		csvByGroup := map[string]map[string]int64{}
		for _, row := range rows[1:] {
			g := row[cols["x_tollarch_billing_group_id"]]
			if csvByGroup[g] == nil {
				csvByGroup[g] = map[string]int64{}
			}
			if raw := row[cols["BilledCost"]]; raw != "" {
				micros, err := parseBilledMicrodollars(raw)
				if err != nil {
					t.Fatal(err)
				}
				cur := row[cols["BillingCurrency"]]
				csvTotals[cur] += micros
				csvByGroup[g][cur] += micros
			}
			switch row[cols["x_tollarch_request_id"]] {
			case ev1.RequestID:
				if row[cols["x_tollarch_native_cost"]] != "8.000000" || row[cols["x_tollarch_native_currency"]] != "CNY" || row[cols["x_tollarch_fx_rate"]] != "0.1250" {
					t.Errorf("%s: req1 native conversion = %v", name, row)
				}
				if row[cols["x_tollarch_quota_exempt"]] != "false" || row[cols["x_tollarch_admin_test"]] != "false" {
					t.Errorf("%s: req1 flags = exempt:%q test:%q, want false/false", name, row[cols["x_tollarch_quota_exempt"]], row[cols["x_tollarch_admin_test"]])
				}
			case ev2.RequestID:
				if row[cols["x_tollarch_quota_exempt"]] != "false" || row[cols["x_tollarch_admin_test"]] != "false" {
					t.Errorf("%s: req2 flags = exempt:%q test:%q, want false/false", name, row[cols["x_tollarch_quota_exempt"]], row[cols["x_tollarch_admin_test"]])
				}
			case ev3.RequestID:
				if row[cols["x_tollarch_quota_exempt"]] != "true" {
					t.Errorf("%s: req3 missing quota_exempt=true: %v", name, row)
				}
			case probeID:
				if row[cols["x_tollarch_admin_test"]] != "true" {
					t.Errorf("%s: probe missing admin_test=true: %v", name, row)
				}
			}
		}
		if !maps.Equal(csvTotals, report.Totals.SettledMicros) {
			t.Fatalf("%s: CSV totals %v != report totals %v", name, csvTotals, report.Totals.SettledMicros)
		}
		for g, curMap := range report.ByGroup {
			if !maps.Equal(csvByGroup[g], curMap.SettledMicros) {
				t.Fatalf("%s: CSV group %q = %v != report %v", name, g, csvByGroup[g], curMap.SettledMicros)
			}
		}
	}

	bounds := func(from, to time.Time, extra string) string {
		return "?from=" + url.QueryEscape(from.Format(time.RFC3339)) + "&to=" + url.QueryEscape(to.Format(time.RFC3339)) + extra
	}
	taskFilter := "&run_id=" + url.QueryEscape(derefString(ev1.RunID))
	// +08:00 November gets req1 (23:59:59+08:00, settled after local midnight) under eng only.
	checkSlice("plus8-nov-task", bounds(novStart, localMidnight, taskFilter),
		map[string]int64{"USD": 1_000_000},
		map[string]map[string]int64{"eng": {"USD": 1_000_000}}, 1)
	// +08:00 December gets req2 (00:00:00+08:00, 1s later) under design only.
	checkSlice("plus8-dec-task", bounds(localMidnight, decEnd, taskFilter),
		map[string]int64{"USD": 2_500_000},
		map[string]map[string]int64{"design": {"USD": 2_500_000}}, 1)
	// UTC November (?month=2026-11) gets BOTH req1 (15:59:59Z) and req2 (16:00:00Z) on UTC Nov 30.
	checkSlice("utc-nov-task", "?month=2026-11"+taskFilter,
		map[string]int64{"USD": 3_500_000},
		map[string]map[string]int64{"eng": {"USD": 1_000_000}, "design": {"USD": 2_500_000}}, 2)
	// Combined period with default (tests=include) includes probe (2.50 USD, Unallocated) and exempt EUR (3.25 EUR, Unallocated).
	checkSlice("combined-all", bounds(novStart, decEnd, ""),
		map[string]int64{"USD": 6_000_000, "EUR": 3_250_000},
		map[string]map[string]int64{
			"eng":    {"USD": 1_000_000},
			"design": {"USD": 2_500_000},
			"":       {"USD": 2_500_000, "EUR": 3_250_000},
		}, 4)
	// Excluding admin tests drops the probe while keeping quota-exempt EUR traffic.
	checkSlice("combined-no-tests", bounds(novStart, decEnd, "&tests=exclude"),
		map[string]int64{"USD": 3_500_000, "EUR": 3_250_000},
		map[string]map[string]int64{
			"eng":    {"USD": 1_000_000},
			"design": {"USD": 2_500_000},
			"":       {"EUR": 3_250_000},
		}, 3)
}

func TestSubscriptionRefusalsSettleAtZeroWithoutEnteringSubscriptionEstimate(t *testing.T) {
	e := newConsentEnv(t)
	e.account("research", "subscription_quota", "studio", 0)
	e.mustEnable("research", map[string]any{
		"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": 2000000, "output_microdollars_per_1m": 5000000},
	})
	// 1. Local unsent refusal before approval (never sent, mode=unsent).
	code, _ := doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
		"model": "studio", "messages": []map[string]string{{"role": "user", "content": "unsent"}},
	})
	if code == http.StatusOK {
		t.Fatal("expected local refusal before subscription approval")
	}
	// 2. Approved successful subscription request ($0.000007 metered equivalent).
	e.approve("research")
	e.call(consentBob, "studio", "research", http.StatusOK, 1)
	// 3. Upstream 429 refusal from the subscription provider (no usage).
	e.onCall["research"] = func() bool { return true }
	code, _ = doWaveBJSON(t, e.srv, http.MethodPost, "/v1/chat/completions", consentBob, map[string]any{
		"model": "studio", "messages": []map[string]string{{"role": "user", "content": "429"}},
	})
	if code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 refusal, got %d", code)
	}
	e.g.Bus.Wait()

	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 3)
	if len(rows) != 3 {
		t.Fatalf("expected 3 ledger rows, got %d", len(rows))
	}
	month := rows[0].Time.UTC().Format("2006-01")
	var bill struct {
		Totals struct {
			Settled map[string]int64 `json:"settled_micros"`
			Plans   int              `json:"subscription_zero_requests"`
			Reqs    map[string]int64 `json:"requests"`
		} `json:"totals"`
		Requests []struct {
			ID       string        `json:"request_id"`
			State    string        `json:"state"`
			Cost     *int64        `json:"cost_micros"`
			Currency string        `json:"currency"`
			Estimate meter.Amounts `json:"subscription_estimate_micros"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(e.admin("GET", "/admin/api/usage/billing?user=bob&month="+month, nil, 200), &bill); err != nil {
		t.Fatal(err)
	}
	if len(bill.Totals.Settled) != 1 || bill.Totals.Settled["USD"] != 0 || bill.Totals.Plans != 1 || bill.Totals.Reqs["zero"] != 1 || bill.Totals.Reqs["not_billed"] != 2 {
		t.Fatalf("unexpected billing totals: %+v", bill.Totals)
	}
	for _, r := range rows {
		if r.Status != "ok" {
			var onlyRefusal struct {
				Totals struct {
					Settled  map[string]int64 `json:"settled_micros"`
					Estimate meter.Amounts    `json:"subscription_estimate_micros"`
					Plans    int              `json:"subscription_zero_requests"`
				} `json:"totals"`
			}
			if err := json.Unmarshal(e.admin("GET", "/admin/api/usage/billing?request_id="+r.RequestID+"&month="+month, nil, 200), &onlyRefusal); err != nil {
				t.Fatal(err)
			}
			if len(onlyRefusal.Totals.Settled) != 0 || len(onlyRefusal.Totals.Estimate) != 0 || onlyRefusal.Totals.Plans != 0 {
				t.Fatalf("refusal-only totals leaked currency or subscription estimate: %+v", onlyRefusal.Totals)
			}
		}
	}
	notBilled := 0
	for _, req := range bill.Requests {
		if req.State == "not_billed" {
			notBilled++
			if req.Cost == nil || *req.Cost != 0 || req.Currency != "USD" || len(req.Estimate) != 0 {
				t.Fatalf("refusal row must settle at 0 USD without subscription estimate: %+v", req)
			}
		}
	}
	if notBilled != 2 {
		t.Fatalf("expected 2 not_billed rows, got %d", notBilled)
	}

	rawCSV := e.admin("GET", "/admin/api/usage/export.csv?user=bob&month="+month, nil, 200)
	records, err := csv.NewReader(strings.NewReader(string(rawCSV))).ReadAll()
	if err != nil || len(records) != 4 {
		t.Fatalf("CSV rows = %d, err = %v", len(records), err)
	}
	cols := indexCSVColumns(records[0])
	csvRefusals := 0
	for _, r := range records[1:] {
		if r[cols["x_tollarch_charge"]] == "not_billed" {
			csvRefusals++
			if r[cols["BilledCost"]] != "0.000000" || r[cols["BillingCurrency"]] != "USD" || r[cols["x_tollarch_cost_pending"]] != "false" ||
				r[cols["x_tollarch_subscription_estimate"]] != "" || r[cols["x_tollarch_subscription_estimate_currency"]] != "" {
				t.Fatalf("CSV refusal row leaked pending or subscription estimate: %v", r)
			}
		}
	}
	if csvRefusals != 2 {
		t.Fatalf("expected 2 CSV not_billed rows, got %d", csvRefusals)
	}

	// The zero state includes the plan. The No charge count below the total excludes it.
	for _, tc := range []struct {
		filter       string
		count, plans int
	}{
		{"zero", 1, 1}, {"zero&subscription_zeros=exclude", 0, 0}, {"not_billed", 2, 0},
	} {
		q := "?range=all&user=bob&billing_state=" + tc.filter
		var filtered struct {
			Count  int           `json:"count"`
			Totals billingTotals `json:"totals"`
		}
		if err := json.Unmarshal(e.admin("GET", "/admin/api/usage/billing"+q, nil, 200), &filtered); err != nil {
			t.Fatal(err)
		}
		raw := e.admin("GET", "/admin/api/usage/export.csv"+q, nil, 200)
		records, err := csv.NewReader(strings.NewReader(string(raw))).ReadAll()
		if err != nil || len(records) != tc.count+1 || filtered.Count != tc.count || filtered.Totals.SubscriptionZeroRequests != int64(tc.plans) {
			t.Errorf("%s: report=%+v CSV rows=%d err=%v", tc.filter, filtered, len(records)-1, err)
		}
	}
}

func TestBillingStateFilterAndCSVAgreement(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.g.Cfg.Profile = "selfhost"
	e.g.Access = access.New(e.g.Cfg)
	attachTempSQLiteStore(t, e, true)
	statsSession(t, e)

	ctx := context.Background()
	st := e.g.Access.Store()
	baseTime := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	http200, http429 := 200, 429
	paidMicro, zeroMicro, searchMicro := int64(500_000), int64(0), int64(101)
	inTok, outTok := int64(100), int64(50)

	insertAttempt := func(reqID string, offset time.Duration) string {
		t.Helper()
		id, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{
			RequestID:      reqID,
			UserID:         "bob",
			Capability:     "model:managed/pro",
			RequestedModel: "gpt-4o",
			UpstreamModel:  "gpt-4o",
			Protocol:       "openai-chat",
			CreatedAt:      baseTime.Add(offset),
		})
		if err != nil {
			t.Fatalf("insert %s: %v", reqID, err)
		}
		return id
	}

	// 1. settled
	attSettled := insertAttempt("req-state-settled", 1*time.Second)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID: attSettled, Status: "succeeded", HTTPStatus: &http200,
		InputTokens: &inTok, OutputTokens: &outTok,
		Microdollars: &paidMicro, Currency: "USD", PriceSource: "rate_card",
		LatencyMS: 10, SettledAt: baseTime.Add(1100 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 2. zero
	attZero := insertAttempt("req-state-zero", 2*time.Second)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID: attZero, Status: "succeeded", HTTPStatus: &http200,
		InputTokens: &inTok, OutputTokens: &outTok,
		Microdollars: &zeroMicro, Currency: "USD", PriceSource: "rate_card",
		LatencyMS: 10, SettledAt: baseTime.Add(2100 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 3. not_billed (denied with no usage)
	attNotBilled := insertAttempt("req-state-not-billed", 3*time.Second)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID: attNotBilled, Status: "denied", HTTPStatus: &http429,
		LatencyMS: 5, SettledAt: baseTime.Add(3050 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 4. unpriced (succeeded with tokens but no rate card price)
	attUnpriced := insertAttempt("req-state-unpriced", 4*time.Second)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID: attUnpriced, Status: "succeeded", HTTPStatus: &http200,
		InputTokens: &inTok, OutputTokens: &outTok,
		CostPending: true, PriceSource: "unknown",
		DimsJSON:  `[{"dim":"input_tokens","quantity":100,"price_status":"unknown"}]`,
		LatencyMS: 10, SettledAt: baseTime.Add(4100 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 5. unpriced_search_fee (token cost settled, search fee dim unknown)
	attSearch := insertAttempt("req-state-search-fee", 5*time.Second)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID: attSearch, Status: "succeeded", HTTPStatus: &http200,
		InputTokens: &inTok, OutputTokens: &outTok,
		Microdollars: &searchMicro, Currency: "USD", PriceSource: "rate_card",
		DimsJSON:  `[{"dim":"unpriced_search_fee","quantity":1,"price_status":"unknown"}]`,
		LatencyMS: 10, SettledAt: baseTime.Add(5100 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 6. pending (settled error / cost pending without tokens or price)
	attPending := insertAttempt("req-state-pending", 6*time.Second)
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{
		ID: attPending, Status: "error",
		CostPending: true,
		LatencyMS:   10, SettledAt: baseTime.Add(6100 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 7. running (still pending in-flight intent)
	_ = insertAttempt("req-state-running", 7*time.Second)

	aliceCookie := issueSessionCookie(t, e.g, "alice", time.Hour)
	doGet := func(rawURL string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, rawURL, nil)
		req.AddCookie(aliceCookie)
		rec := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(rec, req)
		return rec
	}

	// The usage summary shares the period filters, but has no billing state.
	for _, query := range []string{"billing_state=bogus", "subscription_zeros=exclude"} {
		if got := doGet("/admin/api/usage?month=2026-12&" + query); got.Code != http.StatusOK {
			t.Errorf("billing-only query %q changed usage summary status to %d", query, got.Code)
		}
	}

	// Invalid billing_state returns 400 on both report and CSV.
	for _, endpoint := range []string{"billing", "export.csv"} {
		for _, bad := range []string{"bogus", "SETTLED", "zero&billing_state=bogus", "zero&subscription_zeros=bogus", "pending&subscription_zeros=exclude"} {
			path := "/admin/api/usage/" + endpoint + "?month=2026-12&billing_state=" + bad
			rec := doGet(path)
			if rec.Code != http.StatusBadRequest || rec.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Errorf("GET %s = %d, want 400 with a request ID", path, rec.Code)
			}
		}
	}

	// Unfiltered report must contain all 7 states.
	wantByState := map[string]string{
		"settled":             "req-state-settled",
		"zero":                "req-state-zero",
		"not_billed":          "req-state-not-billed",
		"unpriced":            "req-state-unpriced",
		"unpriced_search_fee": "req-state-search-fee",
		"pending":             "req-state-pending",
		"running":             "req-state-running",
	}
	allRec := doGet("/admin/api/usage/billing?month=2026-12")
	if allRec.Code != http.StatusOK {
		t.Fatalf("unfiltered billing = %d (%s)", allRec.Code, allRec.Body.String())
	}
	var allReport struct {
		Count  int `json:"count"`
		Totals struct {
			Requests map[string]int64 `json:"requests"`
		} `json:"totals"`
	}
	if err := json.Unmarshal(allRec.Body.Bytes(), &allReport); err != nil {
		t.Fatal(err)
	}
	if allReport.Count != 7 {
		t.Fatalf("unfiltered count = %d, want 7 (requests=%v)", allReport.Count, allReport.Totals.Requests)
	}

	// The console excludes subscription zeros only. It must still find this ordinary zero.
	for _, endpoint := range []string{"billing", "export.csv"} {
		rec := doGet("/admin/api/usage/" + endpoint + "?month=2026-12&billing_state=zero&subscription_zeros=exclude&user=bob&tests=exclude")
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "req-state-zero") || strings.Count(rec.Body.String(), "req-state-") != 1 {
			t.Errorf("ordinary zero missing or mixed with other requests in %s: %s", endpoint, rec.Body.String())
		}
	}

	// Each billing_state filter returns the exact same single request in both JSON report and CSV.
	for state, wantID := range wantByState {
		t.Run(state, func(t *testing.T) {
			repRec := doGet("/admin/api/usage/billing?month=2026-12&billing_state=" + url.QueryEscape(state))
			if repRec.Code != http.StatusOK {
				t.Fatalf("billing?billing_state=%s = %d (%s)", state, repRec.Code, repRec.Body.String())
			}
			var report struct {
				Count    int `json:"count"`
				Requests []struct {
					RequestID string `json:"request_id"`
					State     string `json:"state"`
				} `json:"requests"`
				Totals billingTotals            `json:"totals"`
				Groups map[string]billingTotals `json:"by_group"`
			}
			if err := json.Unmarshal(repRec.Body.Bytes(), &report); err != nil {
				t.Fatal(err)
			}
			if report.Count != 1 || len(report.Requests) != 1 || report.Requests[0].RequestID != wantID || report.Requests[0].State != state {
				t.Fatalf("report for %s = count:%d reqs:%+v totals:%v, want %s", state, report.Count, report.Requests, report.Totals.Requests, wantID)
			}

			wantCounts := map[string]int64{state: 1}
			if allReport.Totals.Requests[state] != 1 || !maps.Equal(report.Totals.Requests, wantCounts) || len(report.Groups) != 1 || !maps.Equal(report.Groups[""].Requests, wantCounts) {
				t.Fatalf("totals for %s: all=%v report=%+v groups=%+v", state, allReport.Totals.Requests, report.Totals, report.Groups)
			}
			// An offset skips matching rows only, without changing their totals.
			page := doGet("/admin/api/usage/billing?month=2026-12&offset=1&billing_state=" + url.QueryEscape(state))
			var paged struct {
				Count    int               `json:"count"`
				Requests []json.RawMessage `json:"requests"`
				Totals   billingTotals     `json:"totals"`
			}
			if page.Code != http.StatusOK || json.Unmarshal(page.Body.Bytes(), &paged) != nil || paged.Count != 1 || len(paged.Requests) != 0 || !maps.Equal(paged.Totals.Requests, wantCounts) {
				t.Errorf("offset for %s: HTTP %d, count %d, page size %d, totals %v", state, page.Code, paged.Count, len(paged.Requests), paged.Totals.Requests)
			}
			wantAmount := map[string]map[string]int64{
				"settled": {"USD": paidMicro}, "zero": {"USD": 0}, "unpriced_search_fee": {"USD": searchMicro},
			}[state]
			if !maps.Equal(report.Totals.SettledMicros, wantAmount) || !maps.Equal(report.Groups[""].SettledMicros, wantAmount) {
				t.Fatalf("amounts for %s: report=%+v groups=%+v", state, report.Totals, report.Groups)
			}

			csvRec := doGet("/admin/api/usage/export.csv?month=2026-12&billing_state=" + url.QueryEscape(state))
			if csvRec.Code != http.StatusOK {
				t.Fatalf("export.csv?billing_state=%s = %d (%s)", state, csvRec.Code, csvRec.Body.String())
			}
			rows, err := csv.NewReader(csvRec.Body).ReadAll()
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 {
				t.Fatalf("CSV rows for %s = %d, want header + 1 row (%v)", state, len(rows), rows)
			}
			cols := indexCSVColumns(rows[0])
			id, ok := cols["x_tollarch_request_id"]
			if !ok {
				t.Fatal("CSV missing x_tollarch_request_id")
			}
			if gotID := rows[1][id]; gotID != wantID {
				t.Fatalf("CSV request_id for %s = %q, want %q", state, gotID, wantID)
			}
		})
	}
}

func TestUsageExportCSVUsesRouterClock(t *testing.T) {
	e := limitsFixture(t)
	// 2025-03-14 22:30:00 UTC-5 == 2025-03-15 03:30:00 UTC.
	fixed := time.Date(2025, 3, 14, 22, 30, 0, 0, time.FixedZone("UTC-5", -5*3600))
	e.g.SetRouterClock(func() time.Time { return fixed })
	wantDisposition := `attachment; filename="tollarch-focus-usage-20250315.csv"`

	t.Run("empty export", func(t *testing.T) {
		w := limitsRequest(t, e, http.MethodGet, "/admin/api/usage/export.csv?month=2025-03", "alice", "", "", http.StatusOK)
		if got := w.Header().Get("Content-Disposition"); got != wantDisposition {
			t.Fatalf("Content-Disposition = %q, want %q", got, wantDisposition)
		}
	})

	t.Run("populated export", func(t *testing.T) {
		if err := e.g.Ledger.Record(meter.Row{
			Time:       time.Date(2025, 3, 15, 1, 0, 0, 0, time.UTC),
			RequestID:  "req-focus-clock",
			User:       "bob",
			Key:        "k-bob",
			Capability: "model:chat",
			Status:     "ok",
			Dims:       []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", Cost: 0.01}},
		}); err != nil {
			t.Fatal(err)
		}
		w := limitsRequest(t, e, http.MethodGet, "/admin/api/usage/export.csv?month=2025-03", "alice", "", "", http.StatusOK)
		if got := w.Header().Get("Content-Disposition"); got != wantDisposition {
			t.Fatalf("Content-Disposition = %q, want %q", got, wantDisposition)
		}
		records, err := csv.NewReader(w.Body).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		cols := indexCSVColumns(records[0])
		if len(records) != 2 || records[1][cols["x_tollarch_request_id"]] != "req-focus-clock" {
			t.Fatalf("expected req-focus-clock row, got %v", records)
		}
		if got := records[1][cols["ChargePeriodStart"]]; got != "2025-03-15T01:00:00Z" {
			t.Fatalf("non-zero CreatedAt altered: ChargePeriodStart = %q, want 2025-03-15T01:00:00Z", got)
		}
	})

	t.Run("zero CreatedAt fallback uses router clock over HTTP and preserves formatFOCUSRow", func(t *testing.T) {
		if _, err := e.g.Access.SQLiteStore().DB().Exec(
			`INSERT INTO ledger_events (id, request_id, status, microdollars, currency, price_source, created_at, settled_at) VALUES ('ev-zero-created', 'r-zero-http', 'succeeded', 0, 'USD', 'rate_card', '', NULL)`,
		); err != nil {
			t.Fatal(err)
		}
		w := limitsRequest(t, e, http.MethodGet, "/admin/api/usage/export.csv", "alice", "", "", http.StatusOK)
		if got := w.Header().Get("Content-Disposition"); got != wantDisposition {
			t.Fatalf("Content-Disposition = %q, want %q", got, wantDisposition)
		}
		records, err := csv.NewReader(w.Body).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		cols := indexCSVColumns(records[0])
		var found []string
		for _, rec := range records[1:] {
			if rec[cols["x_tollarch_request_id"]] == "r-zero-http" {
				found = rec
				break
			}
		}
		if found == nil {
			t.Fatalf("zero-CreatedAt row r-zero-http missing from CSV: %v", records)
		}
		if got := found[cols["BillingPeriodStart"]]; got != "2025-03-01T00:00:00Z" {
			t.Fatalf("BillingPeriodStart = %q, want 2025-03-01T00:00:00Z", got)
		}
		if got := found[cols["BillingPeriodEnd"]]; got != "2025-04-01T00:00:00Z" {
			t.Fatalf("BillingPeriodEnd = %q, want 2025-04-01T00:00:00Z", got)
		}
		if got := found[cols["ChargePeriodStart"]]; got != "2025-03-15T03:30:00Z" {
			t.Fatalf("ChargePeriodStart = %q, want 2025-03-15T03:30:00Z", got)
		}
		if got := found[cols["ChargePeriodEnd"]]; got != "2025-03-15T03:30:00Z" {
			t.Fatalf("ChargePeriodEnd = %q, want 2025-03-15T03:30:00Z", got)
		}

		// formatFOCUSRow stays compatible with wall-clock fallback when no clock is supplied.
		before := time.Now().UTC().Add(-time.Second)
		row := formatFOCUSRow(meter.LedgerEvent{RequestID: "r-zero", Status: "ok"})
		after := time.Now().UTC().Add(time.Second)
		ts, err := time.Parse(time.RFC3339Nano, row[cols["ChargePeriodStart"]])
		if err != nil {
			t.Fatalf("parse ChargePeriodStart %q: %v", row[cols["ChargePeriodStart"]], err)
		}
		if ts.Before(before) || ts.After(after) {
			t.Fatalf("formatFOCUSRow fallback timestamp %s outside [%s, %s]", ts, before, after)
		}
	})
}
