package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/provider"
)

func TestConnectionAccountBillingPolicyPersistsAndScalesRates(t *testing.T) {
	g := connectionTestGateway(t)
	// A known output increase makes the summary independent of whether the
	// current public catalog distinguishes these versions. Both currencies
	// are present so that ignoring the account's preference fails the test.
	g.Catalog = catalog.New()
	g.Catalog.SetModels("alibaba-cn",
		catalog.Model{ID: "deepseek-v4.1-flash", MaxOutput: 65_536},
		catalog.Model{
			ID: "deepseek-v4.1-flash-1214", MaxOutput: 131_072,
			ModelPrice: catalog.ModelPrice{Input: new(0.3), Output: new(1.2)},
			Prices: map[string]catalog.CardCurrencyPrice{
				"CNY": {Currency: "CNY", InputMicrosPer1M: new(int64(2_000_000)), OutputMicrosPer1M: new(int64(8_000_000))},
			},
		})
	t.Setenv("TOLLARCH_CHANNEL_KEY_ALIBABA_CN", "sk-bailian-test")

	body := `{
		"id": "bailian-ent",
		"name": "Bailian Enterprise 80%",
		"base_url": "https://dashscope.aliyuncs.com/compatible-mode/v1",
		"credential_env": "TOLLARCH_CHANNEL_KEY_ALIBABA_CN",
		"billing_mode": "paygo",
		"cost_factor_bps": 8000,
		"preferred_currency": "CNY",
		"deployments": [{
			"id": "ds-1214",
			"name": "DeepSeek V4.1 Flash 1214",
			"protocol": "openai-chat",
			"public_model": "ds-flash-latest",
			"upstream_model": "deepseek-v4.1-flash-1214",
			"enabled": false
		}]
	}`
	req := httptest.NewRequest(http.MethodPost, "/admin/api/connections", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	g.handleSaveConnection(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /admin/api/connections status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Reload from persistent database store to prove round-trip durability.
	if err := g.LoadChannels(); err != nil {
		t.Fatalf("LoadChannels: %v", err)
	}
	conns := g.listConnections()
	if len(conns) != 1 || conns[0].BillingMode != "paygo" || conns[0].CostFactorBPS == nil || *conns[0].CostFactorBPS != 8000 || conns[0].PreferredCurrency != "CNY" {
		t.Fatalf("unexpected persisted billing policy: %+v", conns)
	}

	// Verify /admin/api/channels surfaces discounted CNY price (CNY 2.00 * 0.80 = 1.60 / 6.40) and live model intelligence.
	chReq := httptest.NewRequest(http.MethodGet, "/admin/api/channels", nil)
	chRec := httptest.NewRecorder()
	g.handleListChannels(chRec, chReq)
	if chRec.Code != http.StatusOK {
		t.Fatalf("GET /admin/api/channels status=%d body=%s", chRec.Code, chRec.Body.String())
	}
	var payload struct {
		Models map[string]struct {
			DescriptionZH    string   `json:"description_zh"`
			IsLatestSnapshot bool     `json:"is_latest_snapshot"`
			WhatsNewZH       []string `json:"whats_new_zh"`
			Price            *struct {
				Currency string   `json:"currency"`
				Input    *float64 `json:"input"`
				Output   *float64 `json:"output"`
			} `json:"price"`
		} `json:"model_summaries"`
	}
	if err := json.Unmarshal(chRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /admin/api/channels: %v", err)
	}
	m := payload.Models["ds-flash-latest"]
	if m.Price == nil || m.Price.Currency != "CNY" || m.Price.Input == nil || *m.Price.Input != 1.6 || m.Price.Output == nil || *m.Price.Output != 6.4 {
		t.Fatalf("expected discounted CNY 1.6/6.4 price on ds-flash-latest, got %+v", m.Price)
	}
	if m.DescriptionZH == "" || !m.IsLatestSnapshot || !slices.Equal(m.WhatsNewZH, []string{"最大输出 64K → 128K"}) {
		t.Fatalf("expected rich model intelligence on /admin/api/channels summary, got %+v", m)
	}
}

// An account write that leaves a billing setting out keeps the saved one, and
// the change history names each setting that did change (#529).
func TestAccountWriteKeepsTheBillingSettingsItLeavesOut(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	const path = "/admin/api/connections"
	account := func(extra map[string]any) map[string]any {
		body := map[string]any{"id": "plan", "name": "Plan", "base_url": "https://plan.example.test/v1"}
		maps.Copy(body, extra)
		return body
	}
	write := func(extra map[string]any) access.AuditEvent {
		t.Helper()
		saved, _ := e.g.findConnection("plan")
		body := account(extra)
		body["revision"], body["deployments"] = saved.Revision, []any{}
		if code, _, raw := e.doAdminCookie(http.MethodPut, path+"/plan", admin, body); code != http.StatusOK {
			t.Fatalf("write %v: %d %s", extra, code, raw)
		}
		return lastAudit(t, e, "connection.update", "plan")
	}
	stored := func() string {
		t.Helper()
		if err := e.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		c, _ := e.g.findConnection("plan")
		factor := "unset"
		if c.CostFactorBPS != nil {
			factor = strconv.FormatInt(*c.CostFactorBPS, 10)
		}
		return strings.Join([]string{c.BillingMode, factor, c.PreferredCurrency}, "/")
	}
	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, account(map[string]any{
		"billing_mode": "subscription_quota", "cost_factor_bps": 8000, "preferred_currency": "CNY"})); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}

	renamed := write(map[string]any{"name": "Plan B"})
	if got := stored(); got != "subscription_quota/8000/CNY" {
		t.Fatalf("a write without billing settings left %s", got)
	}
	wantChanges(t, renamed, access.AuditChange{Field: "name", From: "Plan", To: "Plan B"})

	for _, tc := range []struct {
		name   string
		send   map[string]any
		stored string
		want   []access.AuditChange
	}{
		{"one setting", map[string]any{"name": "Plan B", "cost_factor_bps": 5000}, "subscription_quota/5000/CNY",
			[]access.AuditChange{{Field: "cost_factor_bps", From: "8000", To: "5000"}}},
		{"free", map[string]any{"name": "Plan B", "cost_factor_bps": 0}, "subscription_quota/0/CNY",
			[]access.AuditChange{{Field: "cost_factor_bps", From: "5000", To: "0"}}},
		{"cleared", map[string]any{"name": "Plan B", "billing_mode": "paygo", "cost_factor_bps": 10000, "preferred_currency": ""}, "paygo/10000/",
			[]access.AuditChange{{Field: "billing_mode", From: "subscription_quota", To: "paygo"},
				{Field: "cost_factor_bps", From: "0", To: "10000"}, {Field: "preferred_currency", From: "CNY"}}},
		{"set again", map[string]any{"name": "Plan B", "billing_mode": "free_pool", "cost_factor_bps": 2500, "preferred_currency": "usd"}, "free_pool/2500/USD",
			[]access.AuditChange{{Field: "billing_mode", From: "paygo", To: "free_pool"},
				{Field: "cost_factor_bps", From: "10000", To: "2500"}, {Field: "preferred_currency", To: "USD"}}},
		{"null clears too", map[string]any{"name": "Plan B", "billing_mode": nil, "cost_factor_bps": nil, "preferred_currency": nil}, "/unset/",
			[]access.AuditChange{{Field: "billing_mode", From: "free_pool", To: "paygo"},
				{Field: "cost_factor_bps", From: "2500", To: "10000"}, {Field: "preferred_currency", From: "USD"}}},
		{"the defaults by name", map[string]any{"name": "Plan B", "billing_mode": "paygo", "cost_factor_bps": 10000}, "paygo/10000/", nil},
	} {
		ev := write(tc.send)
		if got := stored(); got != tc.stored {
			t.Fatalf("%s: stored %s, want %s", tc.name, got, tc.stored)
		}
		if !reflect.DeepEqual(ev.Changes, tc.want) {
			t.Fatalf("%s: recorded %+v, want %+v", tc.name, ev.Changes, tc.want)
		}
	}

	tiered := map[string]any{"currency": "USD", "input_microdollars_per_1m": 1_000_000, "output_microdollars_per_1m": 2_000_000}
	write(map[string]any{"name": "Plan B", "rate_card": tiered})
	tiered["tiers"] = []map[string]any{{"above_tokens": 200_000, "input_microdollars_per_1m": 2_000_000, "output_microdollars_per_1m": 4_000_000}}
	wantChanges(t, write(map[string]any{"name": "Plan B", "rate_card": tiered}),
		access.AuditChange{Field: "rate_card_tiers", To: "> 200000: USD 2 / 4 / — / —"})
	delete(tiered, "tiers")
	tiered["context_threshold_tokens"] = 272_000
	wantChanges(t, write(map[string]any{"name": "Plan B", "rate_card": tiered}),
		access.AuditChange{Field: "rate_card_tiers", From: "> 200000: USD 2 / 4 / — / —"},
		access.AuditChange{Field: "context_threshold_tokens", To: "272000"})
}

// docs/api.md says what an account write needs and what becomes empty.
func TestAccountWriteNeedsNameAddressAndEveryRoute(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	const path = "/admin/api/connections"
	route := map[string]any{"id": "one", "name": "One", "protocol": "openai-chat", "public_model": "m", "upstream_model": "m", "priority": 7, "weight": 3}
	if code, _, raw := e.doAdminCookie(http.MethodPost, path, admin, map[string]any{"id": "lab", "name": "Lab", "base_url": "https://lab.example.test/v1",
		"proxy": "direct", "credential_env": "TOLLARCH_CHANNEL_KEY_LAB", "default_groups": []string{"eng"}, "deployments": []any{route}}); code != http.StatusCreated {
		t.Fatalf("create: %d %s", code, raw)
	}
	write := func(leaveOut string) int {
		t.Helper()
		body := map[string]any{"id": "lab", "revision": 1, "name": "Lab", "base_url": "https://lab.example.test/v1",
			"deployments": []any{map[string]any{"id": "one", "revision": 1, "name": "One", "protocol": "openai-chat", "public_model": "m", "upstream_model": "m"}}}
		delete(body, leaveOut)
		code, _, _ := e.doAdminCookie(http.MethodPut, path+"/lab", admin, body)
		return code
	}
	for _, field := range []string{"id", "name", "base_url", "deployments"} {
		if code := write(field); code != http.StatusBadRequest {
			t.Errorf("without %s: %d", field, code)
		}
	}
	if code := write("revision"); code != http.StatusConflict {
		t.Errorf("without revision: %d", code)
	}
	if code := write(""); code != http.StatusOK {
		t.Fatalf("a write with what is needed: %d", code)
	}
	c, _ := e.g.findConnection("lab")
	if c.Proxy != "" || c.CredentialEnv != "" || len(c.DefaultGroups) != 0 {
		t.Errorf("a field left out was kept: %q %q %v", c.Proxy, c.CredentialEnv, c.DefaultGroups)
	}
	if d := c.Deployments[0]; d.Priority != 0 || d.Enabled || d.weight != 3 {
		t.Errorf("the route has priority %d, share %d, on %t", d.Priority, d.weight, d.Enabled)
	}
}

// A route that moves to its own account keeps the settings of the shared one
// while the address stays the same. Another address is another agreement: the
// free calls of a subscription would otherwise continue at a paid address.
func TestRouteSplitOffKeepsTheAccountSettingsOfTheSameAddress(t *testing.T) {
	const address = "https://openrouter.ai/api/v1"
	for _, tc := range []struct {
		name string
		edit func(*Channel)
		kept bool
		want []access.AuditChange
	}{
		{"another proxy", func(c *Channel) { c.Proxy = "direct" }, true, []access.AuditChange{{Field: "proxy", To: "direct"}}},
		{"another credential", func(c *Channel) { c.CredentialEnv = "TOLLARCH_CHANNEL_KEY_OTHER" }, true,
			[]access.AuditChange{{Field: "credential_env", From: "TOLLARCH_CHANNEL_KEY_LAB", To: "TOLLARCH_CHANNEL_KEY_OTHER"}}},
		{"another address", func(c *Channel) { c.BaseURL = "https://independent.example/api" }, false, []access.AuditChange{
			{Field: "base_path", From: "/api"},
			{Field: "base_url", From: address, To: "https://independent.example/api"},
			{Field: "provider", From: "openrouter", To: "one"},
			{Field: "auto_sync", From: "true", To: "false"},
			{Field: "default_groups", From: "engineering"},
			{Field: "billing_mode", From: "subscription_quota", To: "paygo"},
			{Field: "cost_factor_bps", From: "8000", To: "10000"},
			{Field: "preferred_currency", From: "CNY"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := connectionTestGateway(t)
			t.Setenv("TOLLARCH_CHANNEL_KEY_LAB", "sk-one")
			t.Setenv("TOLLARCH_CHANNEL_KEY_OTHER", "sk-two")
			factor, read := int64(8000), time.Now().UTC().Truncate(time.Second)
			if _, err := g.saveConnection(Connection{ID: "lab", Name: "Lab", BaseURL: address, CredentialEnv: "TOLLARCH_CHANNEL_KEY_LAB",
				BillingMode: "subscription_quota", CostFactorBPS: &factor, PreferredCurrency: "CNY",
				Deployments: []Deployment{
					{ID: "one", Name: "One", Protocol: "anthropic", PublicModel: "team-a", UpstreamModel: "m1", BasePath: "/api", Weight: 5},
					{ID: "two", Name: "Two", Protocol: "openai-chat", PublicModel: "team-b", UpstreamModel: "m2"},
				}}, true); err != nil {
				t.Fatal(err)
			}
			listed := &catalog.CardCurrencyPrice{Currency: "USD", InputMicrosPer1M: new(int64(1_000_000)), OutputMicrosPer1M: new(int64(2_000_000))}
			state := &connectionSyncState{LastSyncedAt: &read, ListAddress: provider.CatalogURLForConnection("openrouter", address)}
			for _, id := range []string{"m1", "m2"} {
				entry := upstreamModelEntry{Status: "configured", ListPrice: listed, ListPriceAt: &read}
				entry.ID = id
				state.Upstream = append(state.Upstream, entry)
			}
			state.index()
			g.channels.mu.Lock()
			conns := slices.Clone(g.channels.connections)
			conns[0].SyncState, conns[0].DefaultGroups = state, []string{"engineering"}
			err := g.commitRoutingWithAudit(conns, g.channels.proxies, nil)
			g.channels.mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}

			row, _ := g.findChannel("one")
			row.RateCard, row.Weight = nil, 0
			tc.edit(&row)
			moved, err := g.saveChannel(row, false)
			if err != nil || moved.ConnectionID == "lab" {
				t.Fatalf("the route did not move: %+v %v", moved, err)
			}
			if err := g.LoadChannels(); err != nil {
				t.Fatal(err)
			}
			settings := func(id string) string {
				c, _ := g.findConnection(id)
				status := []string{}
				if c.SyncState != nil {
					for _, entry := range c.SyncState.Upstream {
						status = append(status, entry.ID+" "+entry.Status)
					}
				}
				return fmt.Sprint(c.BillingMode, "/", c.billingPolicy().CostFactorBPS != nil, "/", c.PreferredCurrency, " sync=", c.AutoSync, " groups=", c.DefaultGroups, " list=", status, " prices=", len(c.listedModels()))
			}
			if got, want := settings("lab"), "subscription_quota/true/CNY sync=true groups=[engineering] list=[m1 new m2 configured] prices=2"; got != want {
				t.Errorf("the shared account:\n%s\nwant\n%s", got, want)
			}
			want := "/false/ sync=false groups=[] list=[] prices=0"
			if tc.kept {
				want = "subscription_quota/true/CNY sync=true groups=[engineering] list=[m1 configured m2 new] prices=2"
			}
			if got := settings(moved.ConnectionID); got != want {
				t.Errorf("the account of its own:\n%s\nwant\n%s", got, want)
			}
			after, _ := g.findChannel("one")
			if effectiveWeight(after.weight) != 5 {
				t.Errorf("the moved route has share %d", after.weight)
			}
			if after.BaseURL != row.BaseURL {
				t.Errorf("the route calls %s, want %s", after.BaseURL, row.BaseURL)
			}
			events, err := g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{Action: "channel.update", Limit: 2})
			if err != nil || len(events) != 1 {
				t.Fatalf("history: %+v %v", events, err)
			}
			wantChanges(t, events[0], tc.want...)
		})
	}
}

// The only route of an account moves with the account. A plan of the address
// before does not cover the new one, where each request would count as free.
func TestTheOnlyRouteAtAnotherAddressStartsAsPayAsYouGo(t *testing.T) {
	g := connectionTestGateway(t)
	t.Setenv("TOLLARCH_CHANNEL_KEY_LAB", "sk-one")
	factor := int64(8000)
	if _, err := g.saveConnection(Connection{ID: "lab", Name: "Lab", BaseURL: "https://plan.example/v1", CredentialEnv: "TOLLARCH_CHANNEL_KEY_LAB",
		BillingMode: "subscription_quota", CostFactorBPS: &factor, PreferredCurrency: "CNY",
		Deployments: []Deployment{{ID: "one", Name: "One", Protocol: "openai-chat", PublicModel: "team-a", UpstreamModel: "m1"}}}, true); err != nil {
		t.Fatal(err)
	}
	save := func(address string) Connection {
		t.Helper()
		row, _ := g.findChannel("one")
		row.RateCard, row.Weight, row.BaseURL = nil, 0, address
		if _, err := g.saveChannel(row, false); err != nil {
			t.Fatal(err)
		}
		c, _ := g.findConnection("lab")
		return c
	}
	if c := save("https://plan.example/v1"); c.BillingMode != "subscription_quota" || c.CostFactorBPS == nil || c.PreferredCurrency != "CNY" {
		t.Fatalf("the same address lost the billing settings: %+v", c.billingPolicy())
	}
	if c := save("https://metered.example/v1"); c.BillingMode == "subscription_quota" || c.CostFactorBPS != nil || c.PreferredCurrency != "" {
		t.Fatalf("another address kept the billing settings: %+v", c.billingPolicy())
	}
}
