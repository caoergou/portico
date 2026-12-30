package gateway

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/meter"
)

func hi(model string) map[string]any {
	return map[string]any{"model": model, "messages": []map[string]any{{"role": "user", "content": "hi"}}}
}

func capByID(t *testing.T, me map[string]any, id string) map[string]any {
	t.Helper()
	for _, c := range me["capabilities"].([]any) {
		if c := c.(map[string]any); c["id"] == id {
			return c
		}
	}
	t.Fatalf("capability %s not listed", id)
	return nil
}

func TestAccessRequestApproveRejectRevoke(t *testing.T) {
	e := setup(t)
	if code, _, _ := e.do("POST", "/v1/chat/completions", "kc", hi("mock/echo")); code != 403 {
		t.Fatalf("carol should not reach models yet, got %d", code)
	}
	if code, _, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": "model:mock/echo"}); code != 400 {
		t.Fatalf("a request without a reason should be refused, got %d", code)
	}
	if code, _, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": "tool:web-search", "reason": "x"}); code != 400 {
		t.Fatalf("asking for something already granted should be refused, got %d", code)
	}
	code, req, raw := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": "model:mock/echo", "reason": "drafting copy"})
	if code != 201 || req["status"] != "pending" {
		t.Fatalf("create: %d %s", code, raw)
	}
	_, again, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": "model:mock/echo", "reason": "again"})
	if again["id"] != req["id"] {
		t.Fatal("a second request for the same capability should return the open one")
	}
	_, me, _ := e.do("GET", "/portal/api/me", "kc", nil)
	if r, _ := capByID(t, me, "model:mock/echo")["request"].(map[string]any); r == nil || r["status"] != "pending" {
		t.Fatalf("catalog should show the pending request: %v", r)
	}
	if code, _, _ := e.do("GET", "/admin/api/requests", "kb", nil); code != 403 {
		t.Fatalf("bob is not an admin, got %d", code)
	}
	_, list, _ := e.do("GET", "/admin/api/requests?status=pending", "ka", nil)
	if n := len(list["requests"].([]any)); n != 1 {
		t.Fatalf("want 1 pending request, got %d", n)
	}
	if code, d, raw := e.do("POST", "/admin/api/requests/"+req["id"].(string), "ka", map[string]any{"approve": true}); code != 200 || d["status"] != "approved" || d["decided_by"] != "alice" {
		t.Fatalf("approve: %d %s", code, raw)
	}
	if code, _, _ := e.do("POST", "/admin/api/requests/"+req["id"].(string), "ka", map[string]any{"approve": false}); code != 400 {
		t.Fatalf("deciding twice should fail, got %d", code)
	}
	if code, _, raw := e.do("POST", "/v1/chat/completions", "kc", hi("mock/echo")); code != 200 {
		t.Fatalf("approved grant should take effect at once: %d %s", code, raw)
	}
	_, ent, _ := e.do("GET", "/admin/api/entitlements", "ka", nil)
	grants := ent["grants"].([]any)
	if len(grants) != 1 || grants[0].(map[string]any)["capability"] != "model:mock/echo" || grants[0].(map[string]any)["user"] != "carol" {
		t.Fatalf("entitlements should list the grant: %v", grants)
	}

	_, r2, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": "mcp:mcp-demo-docs", "reason": "read specs"})
	e.do("POST", "/admin/api/requests/"+r2["id"].(string), "ka", map[string]any{"approve": false, "note": "use the shared drive"})
	_, me, _ = e.do("GET", "/portal/api/me", "kc", nil)
	if r, _ := capByID(t, me, "mcp:mcp-demo-docs")["request"].(map[string]any); r == nil || r["status"] != "rejected" || r["note"] != "use the shared drive" {
		t.Fatalf("rejected request with note should be visible to the requester: %v", r)
	}

	if code, _, _ := e.do("DELETE", "/admin/api/grants/carol/model:mock/echo?revision="+grants[0].(map[string]any)["revision"].(string), "ka", nil); code != 200 {
		t.Fatalf("revoke grant: %d", code)
	}
	if code, _, _ := e.do("POST", "/v1/chat/completions", "kc", hi("mock/echo")); code != 403 {
		t.Fatalf("revoked grant should stop access, got %d", code)
	}

	code, cfgAudit, cfgRaw := e.do("GET", "/admin/api/audit?kind=config", "ka", nil)
	if code != 200 || cfgAudit["matched"].(float64) < 3 {
		t.Fatalf("expected config audit events for approve/reject/revoke, got %d %s", code, cfgRaw)
	}
}

func TestCapabilityDetails(t *testing.T) {
	e := setup(t)
	_, me, _ := e.do("GET", "/portal/api/me", "kb", nil)

	echo := capByID(t, me, "model:mock/echo")
	prices := echo["prices"].([]any)
	if echo["provider"] != "mock" || echo["model"] != "echo" || len(prices) != 2 ||
		prices[0].(map[string]any)["amount"] != 1.0 || prices[1].(map[string]any)["amount"] != 2.0 || prices[0].(map[string]any)["per"] != "mtok" {
		t.Fatalf("model details: %v", echo)
	}
	if capByID(t, me, "model:mockb/echo")["model"] != "echo" {
		t.Fatal("the same model from a second provider should share the model name")
	}

	vendors := capByID(t, me, "tool:web-search")["vendors"].([]any)
	if len(vendors) != 2 || vendors[0].(map[string]any)["id"] != "search-mock" || vendors[1].(map[string]any)["available"] != false {
		t.Fatalf("vendors should list available ones first: %v", vendors)
	}

	allowed := map[string]bool{}
	for _, x := range capByID(t, me, "mcp:mcp-demo-docs")["tools"].([]any) {
		x := x.(map[string]any)
		allowed[x["name"].(string)+"/"+x["group"].(string)] = x["allowed"].(bool)
	}
	if !allowed["whoami/read"] || !allowed["search-doc/read"] || allowed["create-doc/write"] {
		t.Fatalf("bob holds read only: %v", allowed)
	}
}

func TestOffboardAndRestore(t *testing.T) {
	e := setup(t)
	_, k, _ := e.do("POST", "/portal/api/keys", "kb", map[string]any{"name": "laptop"})
	own := k["key"].(string)
	e.do("PUT", "/portal/api/vault/mcp-demo-docs", "kb", map[string]any{"token": "bob-token"})

	if code, _, _ := e.do("POST", "/admin/api/people/alice/offboard", "ka", nil); code != 400 {
		t.Fatalf("admins cannot offboard themselves, got %d", code)
	}
	code, res, raw := e.do("POST", "/admin/api/people/bob/offboard", "ka", nil)
	if code != 200 || res["keys_deleted"] != 1.0 || len(res["accounts_disconnected"].([]any)) != 1 {
		t.Fatalf("offboard: %d %s", code, raw)
	}
	for _, key := range []string{"kb", own} {
		if code, _, _ := e.do("GET", "/portal/api/me", key, nil); code != 401 {
			t.Fatalf("key %s should stop working after offboarding, got %d", key, code)
		}
	}
	_, people, _ := e.do("GET", "/admin/api/people", "ka", nil)
	for _, p := range people["people"].([]any) {
		p := p.(map[string]any)
		if p["user"] == "bob" && (p["disabled"] == nil || p["accounts"] != nil || len(p["keys"].([]any)) != 0) {
			t.Fatalf("bob should be disabled with no keys or accounts: %v", p)
		}
	}
	if code, _, _ := e.do("POST", "/admin/api/people/bob/restore", "ka", nil); code != 200 {
		t.Fatalf("restore: %d", code)
	}
	if code, _, _ := e.do("GET", "/portal/api/me", "kb", nil); code != 200 {
		t.Fatalf("config key should work again after restore, got %d", code)
	}
	if code, _, _ := e.do("GET", "/portal/api/me", own, nil); code != 401 {
		t.Fatalf("deleted keys stay deleted after restore, got %d", code)
	}

	code, cfgAudit, cfgRaw := e.do("GET", "/admin/api/audit?kind=config&target_kind=person", "ka", nil)
	if code != 200 || cfgAudit["matched"].(float64) != 3 {
		t.Fatalf("expected 3 person config audit events (key+offboard+restore), got %d %s", code, cfgRaw)
	}
}

func TestOverviewAuditAndDaily(t *testing.T) {
	e := setup(t)
	e.do("POST", "/v1/chat/completions", "kb", hi("mock/echo"))
	e.do("POST", "/v1/chat/completions", "kb", hi("mock/echo"))
	e.do("POST", "/v1/images/generations", "kc", map[string]any{"prompt": "a cat"})

	_, ov, raw := e.do("GET", "/admin/api/overview", "ka", nil)
	if ov["calls"] != 3.0 || ov["errors"] != 0.0 {
		t.Fatalf("overview totals: %s", raw)
	}
	var eng map[string]any
	for _, g := range ov["by_group"].([]any) {
		if g := g.(map[string]any); g["group"] == "eng" {
			eng = g
		}
	}
	if eng == nil || eng["calls"] != 2.0 || eng["cost"].(map[string]any)["USD"].(float64) <= 0 {
		t.Fatalf("eng group spend: %v", eng)
	}
	if code, _, _ := e.do("GET", "/admin/api/overview", "kb", nil); code != 403 {
		t.Fatalf("overview is admin only, got %d", code)
	}

	_, au, _ := e.do("GET", "/admin/api/audit?user=bob", "ka", nil)
	if au["matched"] != 2.0 || len(au["rows"].([]any)) != 2 {
		t.Fatalf("audit by user: %v", au)
	}
	_, au, _ = e.do("GET", "/admin/api/audit?capability=image", "ka", nil)
	if au["matched"] != 1.0 {
		t.Fatalf("audit by capability: %v", au["matched"])
	}
	_, au, _ = e.do("GET", "/admin/api/audit?status=error", "ka", nil)
	if au["matched"] != 0.0 {
		t.Fatalf("audit by status: %v", au["matched"])
	}
	code, _, csv := e.do("GET", "/admin/api/audit.csv", "ka", nil)
	lines := strings.Split(strings.TrimSpace(csv), "\n")
	if code != 200 || len(lines) != 4 || !strings.Contains(lines[0], "cost_CNY") || !strings.Contains(lines[0], "cost_USD") {
		t.Fatalf("csv: %d %q", code, csv)
	}

	_, d, _ := e.do("GET", "/portal/api/usage/daily", "kb", nil)
	days := d["daily"].([]any)
	if len(days) != 30 || days[29].(map[string]any)["calls"] != 2.0 {
		t.Fatalf("daily: last day %v", days[len(days)-1])
	}
	if bc := d["by_capability"].([]any); len(bc) != 1 || bc[0].(map[string]any)["capability"] != "model:mock/echo" {
		t.Fatalf("by capability: %v", bc)
	}
}

func TestOverviewDailySplitsKnownUSDByCapability(t *testing.T) {
	e := setup(t)
	now := time.Now().UTC()
	const chat, code = "model:managed/chat", "model:managed/code"
	for _, row := range []meter.Row{
		{Time: now, RequestID: "day-chat-1", User: "bob", Capability: chat, Status: "ok",
			Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: .125}, {Dim: "output_tokens", Currency: "CNY", Cost: 5}}},
		{Time: now, RequestID: "day-chat-2", User: "bob", Capability: chat, Status: "error",
			Dims: []meter.Dim{{Currency: "USD", Cost: .25}}},
		{Time: now, RequestID: "day-code", User: "bob", Capability: code, Status: "unknown", CostPending: true,
			Dims: []meter.Dim{{Currency: "USD", Cost: .5}, {PriceStatus: "unknown"}}},
		{Time: now, RequestID: "day-cny", User: "bob", Capability: "model:cny-only", Status: "ok",
			Dims: []meter.Dim{{Dim: "input_tokens", Currency: "CNY", Cost: 3}, {Dim: "output_tokens", Currency: "CNY"}}},
		{Time: now.AddDate(0, 0, -1), RequestID: "yesterday-chat", User: "bob", Capability: chat, Status: "ok",
			Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: .0625}, {Dim: "output_tokens", Currency: "USD"}}},
		{Time: now.AddDate(0, 0, -3), RequestID: "outside-window", User: "bob", Capability: chat, Status: "ok",
			Dims: []meter.Dim{{Dim: "input_tokens", Currency: "USD", Cost: 2}, {Dim: "output_tokens", Currency: "USD"}}},
	} {
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	// A range of the last three days; the daily buckets follow the range, not a
	// fixed window.
	status, overview, body := e.do("GET", "/admin/api/overview?from="+now.AddDate(0, 0, -2).Format(dayLayout)+
		"&to="+now.Format(dayLayout), "ka", nil)
	if status != 200 {
		t.Fatalf("overview: %d %s", status, body)
	}
	days := overview["daily"].([]any)
	if len(days) != 3 {
		t.Fatalf("daily response has %d days, want 3", len(days))
	}
	today := days[2].(map[string]any)
	split := today["by_capability"].(map[string]any)
	cost := today["cost"].(map[string]any)
	if len(split) != 2 || split[chat] != .375 || split[code] != .5 || cost["USD"] != .875 || cost["CNY"] != 8.0 {
		t.Fatalf("today's split or currency totals: %v", today)
	}
	if today["calls"] != 4.0 || today["errors"] != 2.0 || today["pending_cost_rows"] != 1.0 {
		t.Fatalf("today's request counters: %v", today)
	}
	yesterday := days[1].(map[string]any)["by_capability"].(map[string]any)
	if len(yesterday) != 1 || yesterday[chat] != .0625 {
		t.Fatalf("yesterday's split: %v", yesterday)
	}
	for _, day := range days[:1] {
		if d := day.(map[string]any); d["calls"] != 0.0 || d["by_capability"] != nil {
			t.Fatalf("unexpected activity on empty day: %v", d)
		}
	}
	if overview["calls"] != 5.0 {
		t.Fatalf("the row before the range must not count: %s", body)
	}
}

func TestMemberUsageProjectsPublicFieldsAndCountsPendingCosts(t *testing.T) {
	e := setup(t)
	row := meter.Row{
		Time: time.Now().UTC(), RequestID: "member-call", User: "bob", Key: "laptop", Capability: "model:managed/team-code",
		RequestedModel: "team-code", Plugin: "channel-first", UpstreamModel: "provider-model", Status: "unknown",
		Attempts: []meter.Attempt{{ID: "try", Status: "unknown", ProviderRequestID: "supplier-id", Revision: 13, Egress: "primary"}},
		Skipped:  []meter.SkippedChannel{{Plugin: "channel-second", Reason: "stale"}},
		Dims:     []meter.Dim{{Dim: "input_tokens", Quantity: 12, PriceStatus: "unknown"}},
	}
	if err := e.g.Ledger.Record(row); err != nil {
		t.Fatal(err)
	}
	code, result, _ := e.do("GET", "/portal/api/usage", "kb", nil)
	if code != 200 {
		t.Fatalf("member usage: %d", code)
	}
	member := result["recent"].([]any)[0].(map[string]any)
	for _, k := range []string{"attempts", "plugin", "upstream_model", "skipped_channels"} {
		if _, ok := member[k]; ok {
			t.Fatalf("member usage exposed %s", k)
		}
	}
	if member["cost_pending"] != true || member["request_id"] != row.RequestID || member["requested_model"] != row.RequestedModel || member["status"] != "unknown" {
		t.Fatalf("member summary %v", member)
	}
	for _, route := range []string{"/portal/api/usage/daily", "/admin/api/overview"} {
		key := "kb"
		if strings.HasPrefix(route, "/admin") {
			key = "ka"
		}
		_, data, _ := e.do("GET", route, key, nil)
		cap := data["by_capability"].([]any)[0].(map[string]any)
		if cap["pending_cost_rows"] != float64(1) {
			t.Fatalf("%s: %v", route, cap)
		}
	}
	_, data, _ := e.do("GET", "/admin/api/audit?request_id=member-call", "ka", nil)
	call := data["rows"].([]any)[0].(map[string]any)
	attempt := call["attempts"].([]any)[0].(map[string]any)
	if call["cost_pending"] != true || attempt["revision"] != float64(13) || attempt["provider_request_id"] != "supplier-id" {
		t.Fatalf("audit %v", call)
	}
}

func TestEntitlementsDefaultGroups(t *testing.T) {
	e := setup(t)
	const path = "/admin/api/entitlements"
	for _, tc := range []struct {
		key    string
		status int
	}{{"", 401}, {"kb", 403}} {
		if status, _, _ := e.do("GET", path, tc.key, nil); status != tc.status {
			t.Fatalf("expected %d, got %d", tc.status, status)
		}
	}
	for _, defaults := range [][]string{nil, {"design"}} {
		mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", DefaultGroups: defaults})
		if err != nil {
			t.Fatal(err)
		}
		e.g.Auth = mgr
		status, body, raw := e.do("GET", path, "ka", nil)
		want := make([]any, len(defaults))
		for i, name := range defaults {
			want[i] = name
		}
		if status != 200 || !reflect.DeepEqual(body["default_groups"], want) {
			t.Fatalf("entitlements: %d %s", status, raw)
		}
	}
}

func TestConnectModelGroupGrantAndAudit(t *testing.T) {
	for _, selected := range []bool{true, false} {
		name := "unchecked"
		if selected {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			e := setup(t)
			channel := testChannel("https://upstream.example")
			channel.CredentialEnv = ""
			channel.Enabled = true
			if _, err := e.g.saveChannel(channel, true); err != nil {
				t.Fatal(err)
			}
			path := "/admin/api/model-access/" + channel.PublicModel
			capability := "model:managed/" + channel.PublicModel
			query := access.AuditQuery{Action: "model.groups.update", TargetID: capability}
			status, policy, raw := e.do("GET", path, "ka", nil)
			if status != 200 {
				t.Fatalf("read policy: %d %s", status, raw)
			}
			groups := []string{}
			if selected {
				groups = append(groups, "design")
			}
			status, saved, raw := e.do("PUT", path, "ka", map[string]any{"revision": policy["revision"], "groups": groups})
			if status != 200 {
				t.Fatalf("save policy: %d %s", status, raw)
			}
			status, models, raw := e.do("GET", "/v1/models", "kc", nil)
			if status != 200 {
				t.Fatalf("list models: %d %s", status, raw)
			}
			found := false
			for _, model := range models["data"].([]any) {
				if model.(map[string]any)["id"] == channel.PublicModel {
					found = true
				}
			}
			if found != selected {
				t.Fatalf("selected=%v, models=%s", selected, raw)
			}
			rows, err := e.g.Access.QueryAuditEvents(context.Background(), query)
			if err != nil {
				t.Fatal(err)
			}
			if !selected {
				if len(rows) != 0 {
					t.Fatalf("no-op wrote %+v", rows)
				}
				return
			}
			if len(rows) != 1 || rows[0].Actor != "alice" || rows[0].RequestID == "" {
				t.Fatalf("missing or incorrect grant audit: %+v", rows)
			}
			if status, _, raw := e.do("PUT", path, "ka", map[string]any{"revision": policy["revision"], "groups": []string{}}); status != 409 {
				t.Fatalf("stale write: %d %s", status, raw)
			}
			status, after, raw := e.do("GET", path, "ka", nil)
			if status != 200 || !reflect.DeepEqual(after, saved) {
				t.Fatalf("stale write changed grants: %d %s", status, raw)
			}
			afterRows, err := e.g.Access.QueryAuditEvents(context.Background(), query)
			if err != nil || !reflect.DeepEqual(afterRows, rows) {
				t.Fatalf("stale write changed audit: %+v, %v", afterRows, err)
			}
		})
	}
}
