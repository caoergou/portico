package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

const (
	yourPause  = "Your spending is paused. Ask an administrator to resume it."
	groupPause = "Spending is paused for your group. Ask an administrator to resume it."
)

// checkPaused reads one refusal of a paused member the way a client, the member
// and an administrator do.
func checkPaused(t *testing.T, e *env, w *httptest.ResponseRecorder, source, message string) {
	t.Helper()
	body := readActionable(t, w, 402, "budget_exhausted")
	if _, reset := body["resets_at"]; reset || body["reason"] != "paused" || body["limit_source"] != source || body["message"] != message {
		t.Errorf("the refusal does not name the pause: %s", w.Body)
	}
	if h := w.Header(); h.Get("Retry-After") != "" || h.Get("X-Should-Retry") != "false" {
		t.Errorf("the refusal invites a retry: %v", h)
	}
	id := w.Header().Get("X-Tollarch-Request-Id")
	var record struct {
		Rows []auditedRow `json:"rows"`
	}
	if err := json.Unmarshal(limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "").Body.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if len(record.Rows) != 1 || record.Rows[0].Cause != "spending_paused" || record.Rows[0].Status != "denied" {
		t.Errorf("the record does not name the pause: %+v", record.Rows)
	}
}

func TestPausedSpendingIsNamed(t *testing.T) {
	const month = `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":1000000}]}`
	onBothStores(t, func(t *testing.T, e *env) {
		addPoolDeployment(t, e, "unpriced", chatAPI, 5, poolReply(chatAPI))
		chat := func(key, model string) *httptest.ResponseRecorder {
			return limitsResponse(e, "POST", "/v1/chat/completions", "", key, strings.Replace(limitsChat, "mock/echo", model, 1))
		}

		setPause(t, e, limitsMember+"bob", 0, true)
		checkPaused(t, e, chat("kb", "mock/echo"), "person.month", yourPause)
		checkPaused(t, e, limitsResponse(e, "POST", "/v1/messages", "", "kb", limitsChat), "person.month", yourPause)
		checkPaused(t, e, limitsResponse(e, "POST", "/v1/search", "", "kb", `{"query":"test"}`), "person.month", yourPause)

		zh := readActionable(t, actionableRequest(e.requestHandler(), "/v1/messages", "kb", "zh-CN", limitsChat), 402, "budget_exhausted")
		if zh["message"] != "你的消费已暂停。请联系管理员恢复。" || zh["reason"] != "paused" {
			t.Errorf("in Chinese: %v", zh)
		}
		tool, _ := json.Marshal(e.mcpCall("kb", "tools/call", map[string]any{"name": "web_search", "arguments": map[string]any{"query": "test"}}))
		if !strings.Contains(string(tool), yourPause) {
			t.Errorf("a tool answers %s", tool)
		}
		e.g.Bus.Wait()

		var usage struct {
			Recent []map[string]any `json:"recent"`
		}
		if err := json.Unmarshal(limitsRequest(t, e, "GET", "/portal/api/usage", "bob", "", "", 200).Body.Bytes(), &usage); err != nil || len(usage.Recent) != 5 {
			t.Fatalf("usage of the member: %+v, %v", usage.Recent, err)
		}
		for _, row := range usage.Recent {
			if row["reason"] != "spending_paused" || row["charge"] != chargeNotBilled {
				t.Errorf("My usage does not name the pause: %+v", row)
			}
		}

		// Nothing else hides the pause: a model without a price, a limit that is
		// used up as well, or an exchange rate that is missing.
		checkPaused(t, e, chat("kb", "pool"), "person.month", yourPause)
		now := time.Now()
		seedLimitSpend(t, e, "bob", now, 1000)
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":100}]}`, 200)
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_daily_micros":100}`, 200)
		key, _ := cappedKey(t, e, "bob", "used up", 0)
		for _, bearer := range []string{"kb", key} {
			checkPaused(t, e, chat(bearer, "mock/echo"), "person.month", yourPause)
			checkPaused(t, e, limitsResponse(e, "POST", "/v1/search", "", bearer, `{"query":"test"}`), "person.month", yourPause)
		}
		amount := int64(5)
		if err := e.g.Ledger.RecordDurable(meter.Row{Time: now, User: "bob", RequestID: newID(), Status: "ok", Currency: "EUR", Microdollars: &amount}); err != nil {
			t.Fatal(err)
		}
		checkPaused(t, e, chat("kb", "mock/echo"), "person.month", yourPause)

		// The members of a paused group read that it is the group.
		limitsRequest(t, e, "PUT", limitsGroup+"frugal", "alice", "", month, 200)
		setPause(t, e, limitsGroup+"frugal", 1, true)
		checkPaused(t, e, chat("kd", "mock/echo"), "group.month", groupPause)

		// Once it is resumed, a limit that is used up reads as before.
		setPause(t, e, limitsGroup+"frugal", 2, false)
		seedLimitSpend(t, e, "dan", now, 1_000_000)
		used := chat("kd", "mock/echo")
		body := readActionable(t, used, 402, "budget_exhausted")
		if _, reason := body["reason"]; reason || body["limit_source"] != "group.month" || body["resets_at"] == nil ||
			!strings.HasPrefix(body["message"].(string), "The monthly group budget is exhausted (1.00 USD / 1.00 USD) and resets at ") {
			t.Errorf("a limit that is used up reads %s", used.Body)
		}
	})
}

func TestPauseWithUnreadableSharedLimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 0), 200)
		chat := func() *httptest.ResponseRecorder {
			return limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", limitsChat)
		}
		checkPaused(t, e, chat(), "everyone.month", "The default spending limit for everyone is zero. Ask an administrator to change the default or set a limit for you.")
		zh := readActionable(t, actionableRequest(e.requestHandler(), "/v1/messages", "kb", "zh-CN", limitsChat), 402, "budget_exhausted")
		if zh["message"] != "全员默认花费上限为零。请联系管理员调整默认上限，或为你单独设置上限。" || zh["reason"] != "paused" || zh["limit_source"] != "everyone.month" {
			t.Errorf("everyone zero in Chinese: %v", zh)
		}
		setPause(t, e, limitsMember+"bob", 0, true)
		recordRequests(t, e, meter.Row{Time: time.Now(), User: "bob", RequestID: newID(), Status: "ok", PriceSource: "unknown"})
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":1000000}`, 200)
		id, _ := serviceAccountIn(t, e, "Job", "eng")
		if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE principals SET groups_json='{' WHERE id=?`), id); err != nil {
			t.Fatal(err)
		}
		checkPaused(t, e, chat(), "person.month", yourPause)
		w := limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 200)
		var page struct{ Limits []portalSpendLimit }
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || len(page.Limits) != 1 || page.Limits[0].Layer != "person" || page.Limits[0].Limit != 0 {
			t.Errorf("pause: %s", w.Body)
		} else if l := page.Limits[0]; l.Unpriced != 1 || !l.LowerBound {
			t.Errorf("the unknown cost beside the pause: %s", w.Body)
		}
	})
}
