package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/caoergou/tollarch/internal/access"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestIssue527_AdminOnlyPublishBlocksMemberUntilExplicitGroupGrant(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"chatcmpl-527","object":"chat.completion","model":"finance-private","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`)
	}))
	t.Cleanup(upstream.Close)

	cfg := &config.Config{
		Listen: ":0",
		OIDC: &config.OIDC{
			DefaultGroups: []string{"eng"},
		},
		Users: map[string]config.User{
			"alice": {Name: "Alice Admin", Groups: []string{"admins", "eng"}},
			"bob":   {Name: "Bob Member", Groups: []string{"eng"}},
		},
		Keys: []config.Key{
			{Key: "alice-admin-527", User: "alice", Name: "alice"},
			{Key: "bob-member-527", User: "bob", Name: "bob"},
		},
		Groups: map[string]config.Group{
			"admins": {Admin: true, Allow: []string{"*"}},
			"eng":    {},
		},
	}

	dbPath := filepath.Join(t.TempDir(), "issue-527.db")
	ledger := meter.New()
	t.Cleanup(func() { _ = ledger.Close() })
	g := New(cfg, nil, ledger, catalog.NewEmbedded())
	if err := g.Access.UseStore(dbPath); err != nil {
		t.Fatalf("UseStore: %v", err)
	}
	t.Cleanup(func() { _ = g.Access.Close() })
	if err := g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels: %v", err)
	}
	srv := httptest.NewServer(g.Handler())
	t.Cleanup(srv.Close)

	// 1. Create a custom provider with explicit empty default_groups: [] (Admins only)
	code, raw := doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections", "alice-admin-527", map[string]any{
		"id":             "custom-finance",
		"name":           "Finance Private Relay",
		"base_url":       upstream.URL + "/v1",
		"proxy":          "direct",
		"default_groups": []string{},
		"auto_sync":      false,
		"weight":         1,
		"revision":       0,
		"deployments":    []any{},
	})
	if code != http.StatusOK && code != http.StatusCreated {
		t.Fatalf("POST /admin/api/connections = %d: %s", code, raw)
	}
	var created struct {
		ID       string `json:"id"`
		Revision int64  `json:"revision"`
	}
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}

	// 2. Publish finance-private inheriting connection's empty default_groups
	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections/"+created.ID+"/publish", "alice-admin-527", map[string]any{
		"models":   []string{"finance-private"},
		"groups":   "inherit",
		"revision": created.Revision,
		"probe":    true,
	})
	if code != http.StatusOK {
		t.Fatalf("POST /publish = %d: %s", code, raw)
	}

	// 3. Alice (admin) can list and call finance-private; Bob (eng) cannot list or call it.
	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/v1/chat/completions", "alice-admin-527", map[string]any{
		"model":    "finance-private",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if code != http.StatusOK {
		t.Fatalf("expected Alice (admin) to call finance-private (200), got %d: %s", code, raw)
	}

	code, raw = doWaveBJSON(t, srv, http.MethodGet, "/v1/models", "bob-member-527", nil)
	if code != http.StatusOK {
		t.Fatalf("Bob GET /v1/models = %d: %s", code, raw)
	}
	var bobModels struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(raw, &bobModels)
	for _, m := range bobModels.Data {
		if m.ID == "finance-private" {
			t.Fatalf("expected finance-private to be hidden from Bob before group grant, got models=%+v", bobModels.Data)
		}
	}

	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/v1/chat/completions", "bob-member-527", map[string]any{
		"model":    "finance-private",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if code != http.StatusForbidden {
		t.Fatalf("expected Bob call to admin-only finance-private to return 403, got %d: %s", code, raw)
	}

	// 4. Explicitly granting eng makes finance-private visible and callable for Bob.
	code, raw = doWaveBJSON(t, srv, http.MethodGet, "/admin/api/model-access/finance-private", "alice-admin-527", nil)
	if code != http.StatusOK {
		t.Fatalf("GET /admin/api/model-access/finance-private = %d: %s", code, raw)
	}
	var accessState struct {
		Revision int64 `json:"revision"`
	}
	_ = json.Unmarshal(raw, &accessState)

	code, raw = doWaveBJSON(t, srv, http.MethodPut, "/admin/api/model-access/finance-private", "alice-admin-527", map[string]any{
		"revision": accessState.Revision,
		"groups":   []string{"eng"},
	})
	if code != http.StatusOK {
		t.Fatalf("PUT /admin/api/model-access/finance-private = %d: %s", code, raw)
	}

	code, raw = doWaveBJSON(t, srv, http.MethodGet, "/v1/models", "bob-member-527", nil)
	if code != http.StatusOK {
		t.Fatalf("Bob GET /v1/models after grant = %d: %s", code, raw)
	}
	bobModels.Data = nil
	_ = json.Unmarshal(raw, &bobModels)
	var ids []string
	for _, m := range bobModels.Data {
		ids = append(ids, m.ID)
	}
	if !slices.Contains(ids, "finance-private") {
		t.Fatalf("expected finance-private in Bob's /v1/models after grant, got %v", ids)
	}

	code, raw = doWaveBJSON(t, srv, http.MethodPost, "/v1/chat/completions", "bob-member-527", map[string]any{
		"model":    "finance-private",
		"messages": []map[string]string{{"role": "user", "content": "hi"}},
	})
	if code != http.StatusOK {
		t.Fatalf("expected Bob call after explicit eng grant to succeed (200), got %d: %s", code, raw)
	}
}

func TestIssue529_IdenticalUsageFixtureSettlementInSubscriptionQuotaVsPaygo(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_CREDENTIAL_SEAL_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")

	cat := catalog.NewEmbedded()
	usageFixture := pricing.Usage{"input_tokens": 10000, "output_tokens": 2000}

	// Part A: Official Bailian Coding Plan vs Bailian Public connection persistence & catalog rate settlement
	{
		g, srv := newWaveBTestGateway(t, cat)
		code, raw := doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections", "admin-key-wave-b", map[string]any{
			"id":             "bailian-coding-plan",
			"name":           "Bailian Coding Plan",
			"provider":       "qwen",
			"base_url":       "https://coding.dashscope.aliyuncs.com/v1",
			"api_key":        "sk-local-demo-only",
			"billing_mode":   "subscription_quota",
			"default_groups": []string{},
			"deployments": []map[string]any{{
				"id":             "coding-qwen-plus",
				"name":           "qwen-plus",
				"protocol":       "openai-chat",
				"public_model":   "coding-qwen-plus",
				"upstream_model": "qwen-plus",
				"enabled":        false,
			}},
		})
		if code != http.StatusCreated {
			t.Fatalf("save Bailian Coding Plan = %d: %s", code, raw)
		}

		code, raw = doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections", "admin-key-wave-b", map[string]any{
			"id":             "bailian-public",
			"name":           "Bailian Public",
			"provider":       "qwen",
			"base_url":       "https://dashscope.aliyuncs.com/compatible-mode/v1",
			"api_key":        "sk-local-demo-only",
			"default_groups": []string{},
			"deployments": []map[string]any{{
				"id":             "public-qwen-plus",
				"name":           "qwen-plus",
				"protocol":       "openai-chat",
				"public_model":   "public-qwen-plus",
				"upstream_model": "qwen-plus",
				"enabled":        false,
			}},
		})
		if code != http.StatusCreated {
			t.Fatalf("save Bailian Public = %d: %s", code, raw)
		}

		conns := g.listConnections()
		byID := map[string]string{}
		for _, c := range conns {
			byID[c.ID] = c.BillingMode
		}
		if byID["bailian-coding-plan"] != "subscription_quota" || byID["bailian-public"] != "" {
			t.Fatalf("unexpected persisted billing modes: %+v", byID)
		}

		codingRates := pricing.Resolve(pricing.Request{Catalog: cat, CatalogID: "alibaba-cn", Model: "qwen-plus",
			Policy: pricing.AccountBillingPolicy{Mode: pricing.BillingSubscriptionQuota}})
		publicRates := pricing.Resolve(pricing.Request{Catalog: cat, CatalogID: "alibaba-cn", Model: "qwen-plus",
			Policy: pricing.AccountBillingPolicy{Mode: pricing.BillingPayGo}})

		codingMicros, codingDims, codingPending := pricing.ComputeMicrodollars(codingRates, usageFixture)
		publicMicros, publicDims, publicPending := pricing.ComputeMicrodollars(publicRates, usageFixture)
		if codingPending || codingMicros == nil || *codingMicros != 0 || len(codingDims) != 2 {
			t.Fatalf("expected Coding Plan to settle 0 marginal cost on qwen-plus: micros=%v pending=%v dims=%+v", codingMicros, codingPending, codingDims)
		}
		if publicPending || publicMicros == nil || *publicMicros <= 0 || len(publicDims) != 2 {
			t.Fatalf("expected Bailian Public paygo to settle positive cost on qwen-plus: micros=%v pending=%v dims=%+v", publicMicros, publicPending, publicDims)
		}
	}

	// Part B: End-to-end gateway /v1/chat/completions ledger settlement on identical usage response
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":"chatcmpl-529","object":"chat.completion","model":"qwen-plus","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10000,"completion_tokens":2000,"total_tokens":12000}}`)
	}))
	t.Cleanup(upstream.Close)

	runEndToEnd := func(t *testing.T, billingMode string) meter.Row {
		t.Helper()
		cfg := &config.Config{
			Listen: ":0",
			Users: map[string]config.User{
				"alice": {Name: "Alice Admin", Groups: []string{"admins"}},
			},
			Keys: []config.Key{
				{Key: "alice-admin-529", User: "alice", Name: "alice"},
			},
			Groups: map[string]config.Group{
				"admins": {Admin: true, Allow: []string{"*"}},
			},
		}
		dbPath := filepath.Join(t.TempDir(), "issue-529.db")
		ledger := meter.New()
		t.Cleanup(func() { _ = ledger.Close() })
		g := New(cfg, nil, ledger, cat)
		if err := g.Access.UseStore(dbPath); err != nil {
			t.Fatalf("UseStore: %v", err)
		}
		t.Cleanup(func() { _ = g.Access.Close() })
		if err := g.LoadChannels(); err != nil {
			t.Fatalf("LoadChannels: %v", err)
		}
		srv := httptest.NewServer(g.Handler())
		t.Cleanup(srv.Close)

		payload := map[string]any{
			"id":             "local-bailian-sim",
			"name":           "Local Bailian Sim",
			"base_url":       upstream.URL + "/v1",
			"api_key":        "sk-local-demo-only",
			"proxy":          "direct",
			"default_groups": []string{},
			"auto_sync":      false,
			"weight":         1,
			"revision":       0,
			"rate_card": map[string]any{
				"currency":                   "CNY",
				"input_microdollars_per_1m":  800000,
				"output_microdollars_per_1m": 2000000,
			},
			"deployments": []any{},
		}
		if billingMode != "" {
			payload["billing_mode"] = billingMode
		}

		code, raw := doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections", "alice-admin-529", payload)
		if code != http.StatusOK && code != http.StatusCreated {
			t.Fatalf("POST /admin/api/connections (%s) = %d: %s", billingMode, code, raw)
		}
		var created struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		}
		_ = json.Unmarshal(raw, &created)
		code, raw = doWaveBJSON(t, srv, http.MethodPost, "/admin/api/connections/"+created.ID+"/publish", "alice-admin-529", map[string]any{
			"models":   []string{"qwen-plus"},
			"groups":   "inherit",
			"revision": created.Revision,
			"probe":    true,
		})
		if code != http.StatusOK {
			t.Fatalf("POST /publish (%s) = %d: %s", billingMode, code, raw)
		}

		if billingMode == "subscription_quota" {
			// An administrator too is served only when the approval names them.
			approveSubscriptionFor(t, g, created.ID, "alice")
		}
		code, raw = doWaveBJSON(t, srv, http.MethodPost, "/v1/chat/completions", "alice-admin-529", map[string]any{
			"model":    "qwen-plus",
			"messages": []map[string]string{{"role": "user", "content": "benchmark"}},
		})
		if code != http.StatusOK {
			t.Fatalf("POST /v1/chat/completions (%s) = %d: %s", billingMode, code, raw)
		}
		g.Bus.Wait()
		rows, err := ledger.Recent("", 10)
		if err != nil || len(rows) == 0 {
			t.Fatalf("ledger.Recent (%s): err=%v len=%d", billingMode, err, len(rows))
		}
		return rows[len(rows)-1]
	}

	subRec := runEndToEnd(t, "subscription_quota")
	paygoRec := runEndToEnd(t, "")

	dimQty := func(row meter.Row, name string) float64 {
		for _, d := range row.Dims {
			if d.Dim == name {
				return d.Quantity
			}
		}
		return 0
	}

	if dimQty(subRec, "input_tokens") != 10000 || dimQty(subRec, "output_tokens") != 2000 {
		t.Fatalf("subscription_quota expected 10000/2000 tokens, got dims=%+v", subRec.Dims)
	}
	if subRec.CostPending || subRec.Microdollars == nil || *subRec.Microdollars != 0 {
		t.Fatalf("subscription_quota expected 0 marginal cost with CostPending=false, got micro=%v pending=%v", subRec.Microdollars, subRec.CostPending)
	}

	if dimQty(paygoRec, "input_tokens") != 10000 || dimQty(paygoRec, "output_tokens") != 2000 {
		t.Fatalf("paygo expected 10000/2000 tokens, got dims=%+v", paygoRec.Dims)
	}
	// 10,000 * 0.8 + 2,000 * 2.0 = 8,000 + 4,000 = 12,000 micro-CNY
	if paygoRec.CostPending || paygoRec.Microdollars == nil || *paygoRec.Microdollars != 12000 {
		t.Fatalf("paygo expected 12000 micro-CNY with CostPending=false, got micro=%v pending=%v", paygoRec.Microdollars, paygoRec.CostPending)
	}
}

// approveSubscriptionFor verifies the callers are covered by model grants, for tests
// about something else than the approval itself.
func approveSubscriptionFor(t *testing.T, g *Gateway, id string, members ...string) {
	t.Helper()
	// These price fixtures represent a verified local subscription.
	g.agreements = simulatedAgreement
	c, ok := g.findConnection(id)
	if !ok {
		t.Fatalf("no connection %q", id)
	}
	current, err := g.subscriptionConsent(id, c.subscriptionPlan())
	if err != nil {
		t.Fatal(err)
	}
	next := access.SubscriptionConsent{Plan: c.subscriptionPlan(), Revision: current.Revision}
	preview, err := g.reviewSubscription(t.Context(), c, current, &next, g.channels.snapshot())
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range members {
		found := false
		for _, person := range preview.Eligible {
			if person.ID == member {
				found = true
			}
		}
		if !found {
			t.Fatalf("model grant missing for %s", member)
		}
	}
	in := subscriptionDecision{Action: "approve", Revision: current.Revision, Preview: preview.Preview, Automation: preview.Automation, Authorized: true, HardStop: true, AcknowledgeRisk: true, NoticeSHA256: subscriptionNoticeSHA256()}
	if _, err := g.decideSubscription(context.Background(), id, c.Revision, in, g.defaultAuditActor()); err != nil {
		t.Fatalf("approve %s: %v", id, err)
	}
}
