package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

type mgmtObsRequestsResp struct {
	Requests   []mgmtObsRequestRow `json:"requests"`
	NextCursor string              `json:"next_cursor"`
	HasMore    bool                `json:"has_more"`
}

type mgmtObsUsageResp struct {
	RequestCount     int64                           `json:"request_count"`
	SettledCount     int64                           `json:"settled_count"`
	PendingCount     int64                           `json:"pending_count"`
	CostPendingCount int64                           `json:"cost_pending_count"`
	InputTokens      int64                           `json:"input_tokens"`
	OutputTokens     int64                           `json:"output_tokens"`
	CacheReadTokens  int64                           `json:"cache_read_tokens"`
	CacheWriteTokens int64                           `json:"cache_write_tokens"`
	TotalsByCurrency map[string]mgmtObsCurrencyTotal `json:"totals_by_currency"`
	ByPrincipal      []mgmtObsUsageBucket            `json:"by_principal"`
	ByModel          []mgmtObsUsageBucket            `json:"by_model"`
	ByChannel        []mgmtObsUsageBucket            `json:"by_channel"`
}

func seedLedgerAttempt(t *testing.T, l *meter.Ledger, intent meter.AttemptIntent, settle *meter.AttemptSettlement) string {
	t.Helper()
	ctx := context.Background()
	id, err := l.BeginAttempt(ctx, intent)
	if err != nil {
		t.Fatalf("BeginAttempt(%s): %v", intent.RequestID, err)
	}
	if settle != nil {
		settle.ID = id
		if err := l.SettleAttempt(ctx, *settle); err != nil {
			t.Fatalf("SettleAttempt(%s): %v", intent.RequestID, err)
		}
	}
	return id
}

func obsInt64Ptr(v int64) *int64 { return &v }
func obsIntPtr(v int) *int       { return &v }

func TestMgmtV1ObsCursorPaginationUnderConcurrentWrites(t *testing.T) {
	f := newSvcFixture(t)
	base := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)

	expected := map[string]bool{}
	// Seed 25 rows, including intentional identical-timestamp ties to test (created_at, id) ordering.
	for i := 0; i < 25; i++ {
		reqID := fmt.Sprintf("req-init-%02d", i)
		ts := base.Add(time.Duration(i/3) * time.Second)
		seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
			RequestID:      reqID,
			UserID:         "alice",
			KeyID:          "key_a",
			ChannelID:      "ch_1",
			RequestedModel: "gpt-4o",
			CreatedAt:      ts,
		}, &meter.AttemptSettlement{
			Status:       "ok",
			HTTPStatus:   obsIntPtr(200),
			InputTokens:  obsInt64Ptr(10),
			OutputTokens: obsInt64Ptr(5),
			Microdollars: obsInt64Ptr(100),
			Currency:     "USD",
			PriceSource:  "rate_card",
			SettledAt:    ts.Add(50 * time.Millisecond),
		})
		expected[reqID] = true
	}

	seen := map[string]int{}
	cursor := ""
	insertedDuringPage := false
	pages := 0

	for {
		path := "/api/v1/requests?limit=7"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		w := f.req(http.MethodGet, path, "", "", f.admin, http.StatusOK)
		if cc := w.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("Cache-Control = %q, want no-store", cc)
		}
		var page mgmtObsRequestsResp
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode page: %v", err)
		}
		pages++
		for _, row := range page.Requests {
			seen[row.RequestID]++
		}

		// Simulate concurrent new requests arriving mid-pagination with strictly newer timestamps.
		if !insertedDuringPage && pages == 2 {
			insertedDuringPage = true
			for j := 0; j < 10; j++ {
				reqID := fmt.Sprintf("req-live-%02d", j)
				ts := base.Add(10*time.Minute + time.Duration(j)*time.Second)
				seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
					RequestID:      reqID,
					UserID:         "alice",
					KeyID:          "key_a",
					ChannelID:      "ch_1",
					RequestedModel: "gpt-4o",
					CreatedAt:      ts,
				}, &meter.AttemptSettlement{
					Status:       "ok",
					HTTPStatus:   obsIntPtr(200),
					InputTokens:  obsInt64Ptr(20),
					OutputTokens: obsInt64Ptr(10),
					Microdollars: obsInt64Ptr(200),
					Currency:     "USD",
					PriceSource:  "rate_card",
					SettledAt:    ts.Add(25 * time.Millisecond),
				})
				expected[reqID] = true
			}
		}

		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("expected empty next_cursor when has_more=false, got %q", page.NextCursor)
			}
			break
		}
		if page.NextCursor == "" {
			t.Fatal("expected non-empty next_cursor when has_more=true")
		}
		cursor = page.NextCursor
		if pages > 20 {
			t.Fatal("pagination loop exceeded expected page count")
		}
	}

	if len(seen) != len(expected) {
		t.Fatalf("got %d unique requests, want %d", len(seen), len(expected))
	}
	for reqID := range expected {
		if seen[reqID] != 1 {
			t.Errorf("request %s seen %d times, want 1", reqID, seen[reqID])
		}
	}
}

func TestMgmtV1ObsGrantScopingAndUsageAggregation(t *testing.T) {
	f := newSvcFixture(t)
	base := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)

	w1 := f.req(http.MethodPost, "/api/v1/service-principals", `{"name":"svc-alpha","groups":[]}`, "", f.admin, http.StatusCreated)
	alpha := svcJSON[access.ServiceAccount](t, w1)
	w2 := f.req(http.MethodPost, "/api/v1/service-principals", `{"name":"svc-beta","groups":[]}`, "", f.admin, http.StatusCreated)
	beta := svcJSON[access.ServiceAccount](t, w2)

	// Mint integration token strictly scoped to svc-alpha with usage:read.
	createBody := fmt.Sprintf(`{"name":"alpha-obs","scopes":["usage:read"],"principals":[%q]}`, alpha.ID)
	wTok := f.req(http.MethodPost, "/api/v1/integration-tokens", createBody, "", f.admin, http.StatusCreated)
	var tokResp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(wTok.Body.Bytes(), &tokResp); err != nil {
		t.Fatalf("decode token: %v", err)
	}

	svcKind := access.PrincipalKindService
	// Alpha settled row
	seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
		RequestID:      "req-alpha-settled",
		UserID:         alpha.ID,
		KeyID:          "key_alpha",
		ChannelID:      "ch_alpha",
		RequestedModel: "claude-sonnet-4",
		PrincipalKind:  &svcKind,
		CreatedAt:      base,
	}, &meter.AttemptSettlement{
		Status:       "ok",
		HTTPStatus:   obsIntPtr(200),
		InputTokens:  obsInt64Ptr(100),
		OutputTokens: obsInt64Ptr(50),
		Microdollars: obsInt64Ptr(1500),
		Currency:     "USD",
		PriceSource:  "rate_card",
		SettledAt:    base.Add(100 * time.Millisecond),
	})
	// Alpha pending row (no settlement yet)
	seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
		RequestID:      "req-alpha-pending",
		UserID:         alpha.ID,
		KeyID:          "key_alpha",
		ChannelID:      "ch_alpha",
		RequestedModel: "claude-sonnet-4",
		PrincipalKind:  &svcKind,
		CreatedAt:      base.Add(time.Second),
	}, nil)
	// Beta settled row (must never be visible to alpha-obs token)
	seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
		RequestID:      "req-beta-settled",
		UserID:         beta.ID,
		KeyID:          "key_beta",
		ChannelID:      "ch_beta",
		RequestedModel: "gpt-4o",
		PrincipalKind:  &svcKind,
		CreatedAt:      base.Add(2 * time.Second),
	}, &meter.AttemptSettlement{
		Status:       "ok",
		HTTPStatus:   obsIntPtr(200),
		InputTokens:  obsInt64Ptr(999),
		OutputTokens: obsInt64Ptr(999),
		Microdollars: obsInt64Ptr(999999),
		Currency:     "USD",
		PriceSource:  "rate_card",
		SettledAt:    base.Add(3 * time.Second),
	})

	// Alpha token lists only Alpha's rows, with settled vs pending clearly distinguished.
	listW := f.req(http.MethodGet, "/api/v1/requests", "", tokResp.Token, nil, http.StatusOK)
	var list mgmtObsRequestsResp
	if err := json.Unmarshal(listW.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(list.Requests) != 2 {
		t.Fatalf("expected 2 alpha rows, got %d: %+v", len(list.Requests), list.Requests)
	}
	if list.Requests[0].RequestID != "req-alpha-settled" || !list.Requests[0].Settled || list.Requests[0].SettledAt == nil {
		t.Fatalf("expected settled alpha row first, got %+v", list.Requests[0])
	}
	if list.Requests[1].RequestID != "req-alpha-pending" || list.Requests[1].Settled || list.Requests[1].SettledAt != nil || !list.Requests[1].CostPending {
		t.Fatalf("expected pending alpha row second, got %+v", list.Requests[1])
	}

	// Filtering explicitly for Beta yields empty results (strict grant intersection).
	betaFilterW := f.req(http.MethodGet, "/api/v1/requests?principal="+beta.ID, "", tokResp.Token, nil, http.StatusOK)
	var betaList mgmtObsRequestsResp
	_ = json.Unmarshal(betaFilterW.Body.Bytes(), &betaList)
	if len(betaList.Requests) != 0 {
		t.Fatalf("expected 0 rows when out-of-grant principal queried, got %d", len(betaList.Requests))
	}

	// Usage aggregation matches the same grant and excludes pending row from settled cost totals.
	usageW := f.req(http.MethodGet, "/api/v1/usage", "", tokResp.Token, nil, http.StatusOK)
	var usage mgmtObsUsageResp
	if err := json.Unmarshal(usageW.Body.Bytes(), &usage); err != nil {
		t.Fatalf("decode usage: %v", err)
	}
	if usage.RequestCount != 2 || usage.SettledCount != 1 || usage.PendingCount != 1 || usage.CostPendingCount != 1 {
		t.Fatalf("unexpected usage counts: %+v", usage)
	}
	if usage.InputTokens != 100 || usage.OutputTokens != 50 {
		t.Fatalf("unexpected usage tokens: in=%d out=%d", usage.InputTokens, usage.OutputTokens)
	}
	if got := usage.TotalsByCurrency["USD"].Microdollars; got != 1500 {
		t.Fatalf("USD microdollars = %d, want 1500", got)
	}

	// external_id filter safely narrows to empty set until KEY1 lands (never silently ignored).
	extW := f.req(http.MethodGet, "/api/v1/requests?external_id=ext-unknown", "", tokResp.Token, nil, http.StatusOK)
	var extList mgmtObsRequestsResp
	_ = json.Unmarshal(extW.Body.Bytes(), &extList)
	if len(extList.Requests) != 0 {
		t.Fatalf("expected 0 rows for unmatched external_id, got %d", len(extList.Requests))
	}

	// Admin session sees all rows and can filter by model / channel / status / time range.
	adminModelW := f.req(http.MethodGet, "/api/v1/requests?model=gpt-4o&channel=ch_beta&status=ok", "", "", f.admin, http.StatusOK)
	var adminModelList mgmtObsRequestsResp
	_ = json.Unmarshal(adminModelW.Body.Bytes(), &adminModelList)
	if len(adminModelList.Requests) != 1 || adminModelList.Requests[0].RequestID != "req-beta-settled" {
		t.Fatalf("unexpected filtered admin list: %+v", adminModelList.Requests)
	}

	// Auth boundaries: anonymous 401, member personal key 403, wrong-scope integration token 403.
	f.req(http.MethodGet, "/api/v1/requests", "", "", nil, http.StatusUnauthorized)
	f.req(http.MethodGet, "/api/v1/usage", "", "", nil, http.StatusUnauthorized)
	memberKey, _, err := f.g.Access.CreateKey("bob", "bob-key")
	if err != nil {
		t.Fatalf("CreateKey: %v", err)
	}
	f.req(http.MethodGet, "/api/v1/requests", "", memberKey, nil, http.StatusForbidden)
	f.req(http.MethodGet, "/api/v1/usage", "", memberKey, nil, http.StatusForbidden)

	wNoScope := f.req(http.MethodPost, "/api/v1/integration-tokens", `{"name":"sp-only","scopes":["service-principals:read"],"principals":["*"]}`, "", f.admin, http.StatusCreated)
	var noScopeResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(wNoScope.Body.Bytes(), &noScopeResp)
	f.req(http.MethodGet, "/api/v1/requests", "", noScopeResp.Token, nil, http.StatusForbidden)
	f.req(http.MethodGet, "/api/v1/usage", "", noScopeResp.Token, nil, http.StatusForbidden)
}

func TestMgmtV1ObsRejectsPlaintextKeyQueryParamsAndBadInputs(t *testing.T) {
	f := newSvcFixture(t)
	secretVal := "sk-tollarch-NEVER-ECHO-THIS-12345"

	for _, param := range []string{"api_key", "apikey", "key", "token", "access_token", "secret", "bearer", "x-api-key", "authorization"} {
		for _, path := range []string{"/api/v1/requests", "/api/v1/usage"} {
			w := f.req(http.MethodGet, path+"?"+param+"="+secretVal, "", "", f.admin, http.StatusBadRequest)
			if strings.Contains(w.Body.String(), secretVal) {
				t.Fatalf("response for %s?%s= echoed plaintext secret value", path, param)
			}
		}
	}

	// Malformed cursor, out-of-range limit, and inverted time range are rejected with 400.
	f.req(http.MethodGet, "/api/v1/requests?cursor=not-valid-base64!!!", "", "", f.admin, http.StatusBadRequest)
	f.req(http.MethodGet, "/api/v1/requests?limit=0", "", "", f.admin, http.StatusBadRequest)
	f.req(http.MethodGet, "/api/v1/requests?limit=501", "", "", f.admin, http.StatusBadRequest)
	f.req(http.MethodGet, "/api/v1/requests?from=2026-12-20&to=2026-12-10", "", "", f.admin, http.StatusBadRequest)
	f.req(http.MethodGet, "/api/v1/usage?from=2026-12-20&to=2026-12-10", "", "", f.admin, http.StatusBadRequest)
}

func TestMgmtV1ObsMultiCurrencySeparationAndFilterBoundCursor(t *testing.T) {
	f := newSvcFixture(t)
	base := time.Date(2026, 12, 18, 15, 0, 0, 0, time.UTC)

	// 1. Settled USD row converted from CNY native cost + unrated EUR row kept separate (B5 / #371).
	seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
		RequestID:      "req-cny-settled",
		UserID:         "alice",
		ChannelID:      "ch_cny",
		RequestedModel: "deepseek-v3",
		CreatedAt:      base,
	}, &meter.AttemptSettlement{
		Status:            "ok",
		HTTPStatus:        obsIntPtr(200),
		InputTokens:       obsInt64Ptr(1000),
		OutputTokens:      obsInt64Ptr(500),
		Microdollars:      obsInt64Ptr(1400),
		Currency:          "USD",
		NativeCurrency:    "CNY",
		NativeCostMicros:  10000,
		FXRateBps:         1400,
		SettledCostMicros: 1400,
		PriceSource:       "rate_card",
		SettledAt:         base.Add(10 * time.Millisecond),
	})
	seedLedgerAttempt(t, f.g.Ledger, meter.AttemptIntent{
		RequestID:      "req-eur-unrated",
		UserID:         "alice",
		ChannelID:      "ch_eur",
		RequestedModel: "mistral-large",
		CreatedAt:      base.Add(time.Second),
	}, &meter.AttemptSettlement{
		Status:       "ok",
		HTTPStatus:   obsIntPtr(200),
		InputTokens:  obsInt64Ptr(400),
		OutputTokens: obsInt64Ptr(200),
		Microdollars: obsInt64Ptr(3200),
		Currency:     "EUR",
		PriceSource:  "rate_card",
		SettledAt:    base.Add(1010 * time.Millisecond),
	})

	wUsage := f.req(http.MethodGet, "/api/v1/usage", "", "", f.admin, http.StatusOK)
	var usage mgmtObsUsageResp
	if err := json.Unmarshal(wUsage.Body.Bytes(), &usage); err != nil {
		t.Fatal(err)
	}
	if usage.TotalsByCurrency["USD"].Microdollars != 1400 || usage.TotalsByCurrency["EUR"].Microdollars != 3200 {
		t.Fatalf("expected isolated USD=1400 and EUR=3200 totals, got %+v", usage.TotalsByCurrency)
	}

	// Verify multi-currency snapshot fields on /api/v1/requests AND cursor filter binding.
	wPage1 := f.req(http.MethodGet, "/api/v1/requests?limit=1", "", "", f.admin, http.StatusOK)
	var page1 mgmtObsRequestsResp
	if err := json.Unmarshal(wPage1.Body.Bytes(), &page1); err != nil {
		t.Fatal(err)
	}
	if len(page1.Requests) != 1 || page1.Requests[0].NativeCurrency != "CNY" || page1.Requests[0].NativeCostMicros != 10000 || page1.Requests[0].FXRateBps != 1400 {
		t.Fatalf("expected native CNY snapshot fields on request row, got %+v", page1.Requests)
	}
	if page1.NextCursor == "" {
		t.Fatal("expected next_cursor on page 1")
	}
	// Reusing page1 cursor with changed filter (model=mistral-large) must return 400 invalid_request.
	f.req(http.MethodGet, "/api/v1/requests?limit=1&model=mistral-large&cursor="+url.QueryEscape(page1.NextCursor), "", "", f.admin, http.StatusBadRequest)
}
