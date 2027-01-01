package gateway

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/quota"
)

// The refusal of a shared limit or of the limit of a key says which limit it is
// and when it resets. What others spent under a shared limit stays out of it.
func TestSharedAndKeyRefusalsNameTheirLimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Now()
		calls := func(key string) []*httptest.ResponseRecorder {
			return []*httptest.ResponseRecorder{
				limitsResponse(e, "POST", "/v1/chat/completions", "", key, limitsChat),
				limitsResponse(e, "POST", "/v1/messages", "", key, limitsChat),
				limitsResponse(e, "POST", "/v1/search", "", key, `{"query":"test"}`),
			}
		}
		check := func(w *httptest.ResponseRecorder, source, message, cause string) (resets any) {
			t.Helper()
			body := readActionable(t, w, 402, "budget_exhausted")
			if text := strings.ReplaceAll(w.Body.String(), body["request_id"].(string), ""); strings.Contains(text, "123") {
				t.Errorf("the refusal shows what others spent: %s", text)
			}
			if body["limit_source"] != source || body["reason"] != nil || !strings.HasPrefix(body["message"].(string), message) {
				t.Errorf("want %s, %q: %s", source, message, w.Body)
			}
			if h := w.Header(); h.Get("Retry-After") != "" || h.Get("X-Should-Retry") != "false" {
				t.Errorf("headers of %s: %v", source, h)
			}
			var record struct {
				Rows []auditedRow `json:"rows"`
			}
			id := w.Header().Get("X-Tollarch-Request-Id")
			if err := json.Unmarshal(limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "").Body.Bytes(), &record); err != nil || len(record.Rows) != 1 || record.Rows[0].Cause != cause {
				t.Errorf("record of %s: %+v, %v", source, record.Rows, err)
			}
			return body["resets_at"]
		}

		other, _ := serviceAccountIn(t, e, "other", "eng")
		seedLimitSpend(t, e, other, now, 123_450_000)
		for i, p := range []struct {
			period     quota.Period
			unit, name string
		}{{quota.Daily, "day", "daily"}, {quota.Weekly, "week", "weekly"}, {quota.Monthly, "month", "monthly"}} {
			limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", strings.Replace(`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_daily_micros":0,"shared_pool_weekly_micros":0,"shared_pool_monthly_micros":0}`, p.name+`_micros":0`, p.name+`_micros":123450000`, 1), 200)
			_, end := quota.Window(now, time.UTC, p.period)
			for _, w := range calls("kb") {
				reset := end.Format(time.RFC3339)
				if got := check(w, "group_pool."+p.unit, "The "+p.name+" shared group limit is exhausted and resets at "+reset+". Wait for", causeLimit); got != reset {
					t.Errorf("%s resets at %v, want %s", p.name, got, reset)
				}
			}
			if i == 0 {
				zh := readActionable(t, actionableRequest(e.requestHandler(), "/v1/messages", "kb", "zh-CN", limitsChat), 402, "budget_exhausted")
				if want := "组的每日共用额度已用完，将于 " + end.Format(time.RFC3339) + " 重置。"; !strings.HasPrefix(zh["message"].(string), want) {
					t.Errorf("in Chinese: %v", zh["message"])
				}
			}
		}
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":false}`, 200)

		plain, _ := cappedKey(t, e, "bob", "capped", 0)
		for i, w := range calls(plain) {
			next := "Lower max_tokens, or use a key with a higher limit."
			if i == 2 {
				next = "Use a key with enough budget for this search or ask your administrator for help."
			}
			if reset := check(w, "key.total", "The spending limit of this key is exhausted (0.00 USD / 0.00 USD) and does not reset. "+next, causeKeyLimit); reset != nil {
				t.Errorf("the limit of a key resets at %v", reset)
			}
		}
	})
}
