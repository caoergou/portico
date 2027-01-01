package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

const (
	limitsSettings = "/admin/api/limits/settings"
	limitsGroup    = "/admin/api/limits/groups/"
	limitsMember   = "/admin/api/limits/members/"
	limitsModel    = "/admin/api/limits/models/mock/echo"
	limitsChat     = `{"model":"mock/echo","max_tokens":10,"messages":[{"role":"user","content":"hello"}]}`
)

func limitsFixture(t *testing.T) *env {
	t.Helper()
	e := setup(t)
	statsSession(t, e)
	t.Cleanup(func() {
		e.g.Bus.Wait()
		_ = e.g.Access.Close()
	})
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	return e
}

func limitsRequest(t *testing.T, e *env, method, path, user, key, body string, want int) *httptest.ResponseRecorder {
	t.Helper()
	w := limitsResponse(e, method, path, user, key, body)
	if w.Code != want || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("%s %s: got %d, want %d with request ID: %s", method, path, w.Code, want, w.Body)
	}
	return w
}

func limitsResponse(e *env, method, path, user, key, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Origin", e.g.Cfg.PublicURL)
	r.Header.Set("Content-Type", "application/json")
	if user != "" {
		c := httptest.NewRecorder()
		setSession(e.g, c, user, time.Hour)
		for _, cookie := range c.Result().Cookies() {
			r.AddCookie(cookie)
		}
	}
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	return w
}

func TestLimitsStaleRevisionDoesNotWriteOrAudit(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	for _, tc := range []struct{ path, first, stale string }{
		{limitsGroup + "eng", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":5}]}`, `{"revision":0,"limits":[]}`},
		{limitsMember + "bob", `{"revision":0,"limits":[{"period":"weekly","currency":"USD","amount":10}]}`, `{"revision":0,"limits":[]}`},
		{limitsSettings, `{"revision":0,"settings":{"timezone":"Asia/Shanghai","exchange_rates":{"CNY":0.14}}}`, `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{}}}`},
		{limitsModel, `{"revision":0,"quota_exempt":true}`, `{"revision":0,"quota_exempt":false}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			saved := limitsRequest(t, e, "PUT", tc.path, "alice", "", tc.first, 200)
			stale := limitsRequest(t, e, "PUT", tc.path, "alice", "", tc.stale, 409)
			readActionable(t, stale, 409, "conflict")
			got := limitsRequest(t, e, "GET", tc.path, "alice", "", "", 200)
			if got.Body.String() != saved.Body.String() || !strings.Contains(got.Body.String(), `"revision": 1`) {
				t.Fatalf("stale write changed settings: %s", got.Body)
			}
			for _, check := range []struct {
				response *httptest.ResponseRecorder
				count    int
			}{{saved, 1}, {stale, 0}} {
				events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{RequestID: check.response.Header().Get("X-Tollarch-Request-Id")})
				if err != nil || len(events) != check.count || len(events) == 1 &&
					(events[0].Actor != "alice" || events[0].Action != "quota.settings.update" || events[0].TargetID == "") {
					t.Fatalf("audit: %+v, %v", events, err)
				}
			}
		})
	}
}

func TestLimitsAuditFailureRollsBack(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER fail_quota_audit BEFORE INSERT ON audit_events
		WHEN new.action='quota.settings.update' BEGIN SELECT RAISE(ABORT,'test audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	before := limitsRequest(t, e, "GET", limitsGroup+"frugal", "alice", "", "", 200)
	limitsRequest(t, e, "PUT", limitsGroup+"frugal", "alice", "", `{"revision":0,"limits":[]}`, 503)
	after := limitsRequest(t, e, "GET", limitsGroup+"frugal", "alice", "", "", 200)
	if before.Body.String() != after.Body.String() {
		t.Fatalf("failed audit committed settings: %s", after.Body)
	}
}

func TestLimitsLegacyBudget(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	w := limitsRequest(t, e, "GET", limitsGroup+"frugal", "alice", "", "", 200)
	var group struct {
		Revision int64
		Limits   []quota.Limit
	}
	if err := json.Unmarshal(w.Body.Bytes(), &group); err != nil || group.Revision != 0 || len(group.Limits) != 1 ||
		group.Limits[0] != (quota.Limit{Period: quota.Monthly, Currency: "USD", Amount: 110}) {
		t.Fatalf("legacy limits: %s, %v", w.Body, err)
	}
	member := readLimitsMember(t, e, "kd", "")
	if len(member.Limits) != 1 || member.Limits[0].Source != "frugal" || member.Limits[0].Limit != 110 {
		t.Fatalf("legacy effective limits: %+v", member.Limits)
	}
}

func TestLimitsPersonalOverrideAndClear(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	e.g.Cfg.ExchangeRates = map[string]float64{"CNY": 0.14, "EUR": 1.1}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[
		{"period":"daily","currency":"USD","amount":300},{"period":"daily","currency":"CNY","amount":400},
		{"period":"weekly","currency":"USD","amount":800},{"period":"monthly","currency":"USD","amount":900}]}`, 200)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"EUR","amount":100}]}`, 200)
	limits := readLimitsMember(t, e, "kb", "").Limits
	if len(limits) != 3 || limits[0].Period != quota.Daily || limits[0].Source != "personal" || limits[0].Currency != "EUR" || limits[0].Limit != 100 ||
		limits[1].Period != quota.Monthly || limits[1].Source != "eng" || limits[1].Limit != 900 ||
		limits[2].Period != quota.Weekly || limits[2].Source != "eng" || limits[2].Limit != 800 {
		t.Fatalf("override affected the wrong periods: %+v", limits)
	}
	checkPortalLimits(t, e)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":600}]}`, 200)
	limit := readLimitsMember(t, e, "kb", "").Limits[0]
	if limit.Currency != "USD" || limit.Limit != 600 || limit.Source != "personal" {
		t.Fatalf("higher personal limit did not replace the group: %+v", limit)
	}
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":2,"limits":[]}`, 200)
	limits = readLimitsMember(t, e, "kb", "").Limits
	if len(limits) != 4 || limits[0].Source != "eng" || limits[0].Currency != "CNY" || limits[1].Source != "eng" || limits[1].Currency != "USD" {
		t.Fatalf("clear did not restore group defaults: %+v", limits)
	}
	checkPortalLimits(t, e)
}

func TestLimitsTimeZonePreservesSpendUntilNextPeriod(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[
		{"period":"daily","currency":"USD","amount":100},{"period":"weekly","currency":"USD","amount":100}]}`, 200)
	at := time.Date(2024, 1, 7, 18, 0, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return at })
	seedLimitSpend(t, e, "bob", at.Add(-3*time.Hour), 100)
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"Asia/Shanghai","exchange_rates":{}}}`, 200)
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":1,"settings":{"timezone":"Asia/Shanghai","exchange_rates":{"CNY":0.14}}}`, 200)
	p, err := e.g.Access.Authenticate("kb")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	policy, err := e.g.effectiveQuota(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	store := e.g.Access.SQLiteStore()
	spend, err := quota.ReadSpend(ctx, store, p.User, at, policy.calendar, policy.limits, policy.rates)
	if err != nil || len(spend) != 2 || spend[0].Spent == nil || spend[1].Spent == nil || *spend[0].Spent != 100 || *spend[1].Spent != 100 {
		t.Fatalf("time-zone change erased spend: %+v, %v", spend, err)
	}
	for _, l := range policy.limits {
		reset := map[quota.Period]time.Time{quota.Daily: at.Add(22 * time.Hour), quota.Weekly: at.Add(166 * time.Hour)}[l.Period]
		_, end := policy.calendar.Window(at, l.Period)
		if !end.Equal(reset) {
			t.Fatalf("%s reset: got %s, want %s", l.Period, end, reset)
		}
		reserve := func(now time.Time) error {
			return store.WithTx(ctx, func(tx *sql.Tx) error {
				return quota.ReserveTx(ctx, tx, newID(), p.User, "USD", 100, now, now, policy.calendar, []quota.Limit{l}, policy.rates)
			})
		}
		if err := reserve(at); !errors.Is(err, access.ErrBudget) {
			t.Fatalf("%s reservation at the change: %v", l.Period, err)
		}
		if err := reserve(reset.Add(-time.Millisecond)); !errors.Is(err, access.ErrBudget) {
			t.Fatalf("%s reservation before the new reset: %v", l.Period, err)
		}
		if err := reserve(reset); err != nil {
			t.Fatalf("%s reservation after the reset: %v", l.Period, err)
		}
	}
}

func TestLimitsRateChangeAppliesToNextReservation(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	e.g.Cfg.ExchangeRates = map[string]float64{"CNY": .01, "EUR": 1.1}
	for _, m := range e.g.Plugins() {
		if m.ID == "model-mock" {
			m.Meter[0].Price.Currency = "CNY"
		}
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 200)
	limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":100000}}}`, 200)
	settings := limitsRequest(t, e, "GET", limitsSettings, "alice", "", "", 200)
	if strings.Contains(settings.Body.String(), `"EUR"`) {
		t.Fatalf("runtime rates merged with YAML: %s", settings.Body)
	}
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
	readActionable(t, w, 402, "budget_exhausted")
}

func TestLimitsModelAndToolAgree(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1}]}`, 200)
	seedLimitSpend(t, e, "bob", time.Now(), 1)
	model := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 402)
	tool := limitsRequest(t, e, "POST", "/v1/search", "", "kb", `{"query":"test"}`, 402)
	a := readActionable(t, model, 402, "budget_exhausted")
	b := readActionable(t, tool, 402, "budget_exhausted")
	if a["limit_source"] != "person.day" || b["limit_source"] != a["limit_source"] || a["resets_at"] == nil || b["resets_at"] != a["resets_at"] {
		t.Fatalf("model and tool limits differ: %v / %v", a, b)
	}
}

func TestLimitsAdminAuthMatrix(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	e.g.Cfg.Profile = "selfhost"
	personal, _, err := e.g.Access.CreateKey("bob", "limits-test")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{limitsSettings, limitsGroup + "eng", limitsMember + "bob", limitsModel} {
		for _, method := range []string{"GET", "PUT"} {
			limitsRequest(t, e, method, path, "", "", "{}", 401)
			limitsRequest(t, e, method, path, "bob", "", "{}", 403)
			limitsRequest(t, e, method, path, "", personal, "{}", 403)
			limitsRequest(t, e, method, path, "", "ka", "{}", 403)
		}
		limitsRequest(t, e, "GET", path, "alice", "", "", 200)
	}
	w := limitsRequest(t, e, "GET", limitsGroup+"unknown-private-id", "alice", "", "", 404)
	readActionable(t, w, 404, "not_found")
	if strings.Contains(w.Body.String(), "unknown-private-id") {
		t.Fatalf("404 echoed the target: %s", w.Body)
	}
}

func TestLimitsMemberCannotReadAnotherMember(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"alice", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":999}]}`, 200)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":100}]}`, 200)
	now := time.Now()
	seedLimitSpend(t, e, "alice", now, 78)
	seedLimitSpend(t, e, "bob", now, 10)
	if err := quota.Reserve(context.Background(), e.g.Access.SQLiteStore(), "bob-hold", "bob", "USD", 9, now, time.UTC, nil); err != nil {
		t.Fatal(err)
	}
	returned := readLimitsMember(t, e, "kb", "?user=alice")
	if returned.User != "bob" || len(returned.Limits) != 1 {
		t.Fatalf("member response: %+v", returned)
	}
	l := returned.Limits[0]
	if l.Limit != 100 || l.Source != "personal" || l.Spent == nil || *l.Spent != 10 || l.Held == nil || *l.Held != 9 || l.Remaining == nil || *l.Remaining != 81 {
		t.Fatalf("member quota: %+v", l)
	}
	if err := e.g.Ledger.RecordDurable(meter.Row{Time: now, User: "bob", RequestID: newID(), Status: "unknown", CostPending: true}); err != nil {
		t.Fatal(err)
	}
	l = readLimitsMember(t, e, "kb", "").Limits[0]
	if l.Unpriced != 1 || l.Spent == nil || *l.Spent != 10 || l.Remaining == nil || *l.Remaining != 81 || l.Held == nil || *l.Held != 9 {
		t.Fatalf("an unpriced request must be reported beside the known amounts: %+v", l)
	}
	checkPortalLimits(t, e)
}

func readLimitsMember(t *testing.T, e *env, key, query string) meLimitsResponse {
	t.Helper()
	w := limitsRequest(t, e, "GET", "/v1/me/limits"+query, "", key, "", 200)
	var out meLimitsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func seedLimitSpend(t *testing.T, e *env, user string, at time.Time, amount int64) {
	t.Helper()
	if err := e.g.Ledger.RecordDurable(meter.Row{Time: at, User: user, RequestID: newID(), Status: "ok", Currency: "USD", Microdollars: &amount}); err != nil {
		t.Fatal(err)
	}
}

func TestLimitsRechecksStandbyAfterAdminLowersOrAddsLimit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		limited bool
	}{
		{"lower_existing", true},
		{"add_first", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			entered, release := make(chan struct{}, 1), make(chan struct{})
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				entered <- struct{}{}
				select {
				case <-release:
					w.WriteHeader(http.StatusTooManyRequests)
				case <-r.Context().Done():
				}
			}))
			defer primary.Close()
			var standbyHits atomic.Int64
			standby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				standbyHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"standby"},"finish_reason":"stop"}],"usage":{"prompt_tokens":9,"completion_tokens":3}}`)
			}))
			defer standby.Close()
			var priced *manifest.Manifest
			for _, m := range e.g.Plugins() {
				if m.ID == "model-mock" {
					priced = m
					m.Upstream.Protocol, m.Upstream.URL = "openai-chat", primary.URL+"/v1"
				}
			}
			for _, m := range e.g.Plugins() {
				if m.ID == "model-mock-b" {
					m.Meter = priced.Meter
					m.Upstream.Protocol, m.Upstream.URL = "openai-chat", standby.URL+"/v1"
				}
			}
			revision := 0
			if tc.limited {
				limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
				revision = 1
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(strings.Replace(limitsChat, "mock/echo", "echo", 1))).WithContext(ctx)
				r.Header.Set("Authorization", "Bearer kb")
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				done <- w
			}()
			select {
			case <-entered:
			case w := <-done:
				t.Fatalf("primary did not start: %d %s", w.Code, w.Body)
			case <-ctx.Done():
				t.Fatal("waiting for primary: ", ctx.Err())
			}
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", fmt.Sprintf(`{"revision":%d,"limits":[{"period":"daily","currency":"USD","amount":0}]}`, revision), 200)
			close(release)
			w := <-done
			e.g.Bus.Wait()
			if w.Code != 402 || standbyHits.Load() != 0 {
				t.Fatalf("updated limit must block standby: status=%d hits=%d body=%s", w.Code, standbyHits.Load(), w.Body)
			}
			if got := readActionable(t, w, 402, "budget_exhausted")["limit_source"]; got != "person.day" {
				t.Fatalf("unexpected limit source: %v", got)
			}
			var holds int
			if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM quota_reservations WHERE user_id='bob'`).Scan(&holds); err != nil || holds != 0 {
				t.Fatalf("rejected standby leaked hold: %d, %v", holds, err)
			}
		})
	}
}

func TestLimitsInvalidWritesDoNotEchoInput(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	limit := func(period, currency, amount string) string {
		return fmt.Sprintf(`{"period":%q,"currency":%q,"amount":%s}`, period, currency, amount)
	}
	cap := func(entries ...string) string { return `{"revision":0,"limits":[` + strings.Join(entries, ",") + `]}` }
	settings := func(zone, rates string) string {
		return fmt.Sprintf(`{"revision":0,"settings":{"timezone":%q,"exchange_rates":%s}}`, zone, rates)
	}
	for _, tc := range []struct{ name, path, body, private string }{
		{"period", limitsGroup + "eng", cap(limit("PRIVATE_PERIOD", "USD", "10")), "PRIVATE_PERIOD"},
		{"bad_currency", limitsGroup + "eng", cap(limit("daily", "U$D", "10")), "U$D"},
		{"lowercase_currency", limitsGroup + "eng", cap(limit("daily", "usd", "10")), "usd"},
		{"unknown_currency", limitsGroup + "eng", cap(limit("daily", "ZZZ", "10")), "ZZZ"},
		{"missing_rate", limitsGroup + "eng", cap(limit("daily", "EUR", "10")), "EUR"},
		{"negative_amount", limitsGroup + "eng", cap(limit("daily", "USD", "-12345")), "-12345"},
		{"huge_amount", limitsGroup + "eng", cap(limit("daily", "USD", "9007199254740992")), "9007199254740992"},
		{"duplicate_limit", limitsGroup + "eng", cap(limit("daily", "USD", "123456789012345"), limit("daily", "USD", "123456789012345")), "123456789012345"},
		{"timezone", limitsSettings, settings("PRIVATE_ZONE", `{}`), "PRIVATE_ZONE"},
		{"zero_rate", limitsSettings, settings("UTC", `{"CNY":0}`), "CNY"},
		{"negative_rate", limitsSettings, settings("UTC", `{"CNY":-0.14}`), "CNY"},
		{"nan_rate", limitsSettings, settings("UTC", `{"CNY":NaN}`), "NaN"},
		{"infinite_rate", limitsSettings, settings("UTC", `{"CNY":1e999}`), "1e999"},
		{"usd_rate", limitsSettings, settings("UTC", `{"USD":1}`), "USD"},
		{"unknown_field", limitsSettings, `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{},"PRIVATE_FIELD":true}}`, "PRIVATE_FIELD"},
		{"trailing_content", limitsSettings, settings("UTC", `{}`) + ` "PRIVATE_TRAILING"`, "PRIVATE_TRAILING"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := limitsRequest(t, e, "PUT", tc.path, "alice", "", tc.body, 400)
			readActionable(t, w, 400, "invalid_request")
			if strings.Contains(w.Body.String(), tc.private) {
				t.Fatalf("validation echoed input: %s", w.Body)
			}
			events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
			if err != nil || len(events) != 0 {
				t.Fatalf("invalid write was audited: %+v, %v", events, err)
			}
		})
	}
}

func TestLimitsAdminRefusesKeysOutsideSelfhost(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	for _, who := range []string{"alice", "bob", "invalid"} {
		t.Run(who, func(t *testing.T) {
			key := "invalid-bearer"
			if who != "invalid" {
				var err error
				key, _, err = e.g.Access.CreateKey(who, "limits-auth")
				if err != nil {
					t.Fatal(err)
				}
			}
			limitsRequest(t, e, "GET", limitsModel, "", key, "", 403)
			limitsRequest(t, e, "PUT", limitsModel, "", key, `{"revision":0,"quota_exempt":true}`, 403)
			limitsRequest(t, e, "GET", limitsSettings, "", key, "", 403)
			limitsRequest(t, e, "PUT", limitsSettings, "", key, `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{}}}`, 403)
		})
	}
}

func TestLimitsUnknownRequestBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		api        modelAPI
		path, body string
	}{
		{chatAPI, "/v1/chat/completions", `{"model":"bound-fixture","messages":[{"role":"user","content":"hi"}]}`},
		{messagesAPI, "/v1/messages", `{"model":"bound-fixture","messages":[{"role":"user","content":"hi"}]}`},
		{responsesAPI, "/v1/responses", `{"model":"bound-fixture","input":"hi"}`},
		{geminiAPI, "/v1beta/models/bound-fixture:generateContent", `{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
	} {
		t.Run(string(tc.api), func(t *testing.T) {
			e := limitsFixture(t)
			var hits atomic.Int32
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				poolReply(tc.api)(w, r)
			}))
			t.Cleanup(upstream.Close)
			base := upstream.URL
			if tc.api == geminiAPI {
				base += "/v1beta"
			} else if tc.api != messagesAPI {
				base += "/v1"
			}
			rate := int64(1_000_000)
			ch := Channel{ID: "bound-fixture", Name: "Bound fixture", Protocol: string(tc.api), BaseURL: base,
				PublicModel: "bound-fixture", UpstreamModel: "custom-bound-fixture", Enabled: true,
				RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
			if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != 201 {
				t.Fatalf("create model: %d %s", status, raw)
			}
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)

			refuse := func(body string) {
				t.Helper()
				w := limitsResponse(e, "POST", tc.path, "", "kb", body)
				out := readActionable(t, w, 400, "request_cost_unbounded")
				var envelope struct{ Type string }
				if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
					t.Fatal(err)
				}
				if tc.api == messagesAPI {
					if envelope.Type != "error" || out["type"] != "invalid_request_error" {
						t.Fatalf("incorrect Messages envelope: %s", w.Body)
					}
				} else if param, ok := out["param"]; envelope.Type != "" || out["type"] != "request_cost_unbounded" || !ok || param != nil {
					t.Fatalf("incorrect gateway error envelope: %s", w.Body)
				}
				row := limitsLedgerEvent(t, e, w)
				var attempts []meter.Attempt
				if err := json.Unmarshal([]byte(row.AttemptsJSON), &attempts); err != nil || len(attempts) != 0 ||
					row.Status != "denied" || row.ErrorCode != quota.ErrNoBound.Error() || row.Microdollars != nil || hits.Load() != 0 {
					t.Fatalf("refusal must be recorded without charge or attempts: hits=%d row=%+v err=%v", hits.Load(), row, err)
				}
				// A refusal before pricing has no recorded amount, yet it
				// also has no provider usage to include in the caller's mix.
				groups := fundingTotals{}
				groups.add(meter.EventRow(row), true)
				if len(groups) != 0 {
					t.Error("cost-bound refusal counted in caller funding")
				}
			}
			refuse(tc.body)

			if tc.api == chatAPI {
				bounded := strings.TrimSuffix(tc.body, "}") + `,"max_tokens":64}`
				refuse(strings.TrimSuffix(bounded, "}") + `,"n":0}`)
				w := limitsRequest(t, e, "POST", tc.path, "", "kb", bounded, 200)
				row := limitsLedgerEvent(t, e, w)
				if hits.Load() != 1 || row.Microdollars == nil || *row.Microdollars != 18 || row.CostPending {
					t.Fatalf("bounded call: hits=%d row=%+v", hits.Load(), row)
				}
				limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":1}]}`, 200)
				readActionable(t, limitsResponse(e, "POST", tc.path, "", "kb", bounded), 402, "budget_exhausted")
				if hits.Load() != 1 {
					t.Fatalf("over-budget request reached the upstream: hits=%d", hits.Load())
				}
				limitsRequest(t, e, "POST", tc.path, "", "ka", tc.body, 200)
				if hits.Load() != 2 {
					t.Fatalf("request without an applicable limit did not reach the upstream: hits=%d", hits.Load())
				}
			}
		})
	}
}

func TestUnpricedModelExemptionLifecycle(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	hits, holds := limitsModelUpstream(t, e, false)
	run := func(status int) *httptest.ResponseRecorder {
		return limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, status)
	}
	unlimited := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "ka", limitsChat, 200)
	row := limitsLedgerEvent(t, e, unlimited)
	if row.QuotaExempt || !row.CostPending || row.Microdollars != nil || row.InputTokens == nil {
		t.Fatalf("unlimited unpriced call must retain unknown cost and reported usage: %+v", row)
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	refused := readActionable(t, run(503), 503, "unpriced_model")
	if hits.Load() != 1 || !strings.Contains(refused["next_step"].(string), "administrator") {
		t.Fatalf("unpriced limit was not enforced before egress: hits=%d, error=%v", hits.Load(), refused)
	}
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	exempt := run(200)
	row = limitsLedgerEvent(t, e, exempt)
	if hits.Load() != 2 || holds.Load() != 0 || !row.QuotaExempt || !row.CostPending || row.Microdollars != nil || row.InputTokens == nil {
		t.Fatalf("exempt call was held, unmarked or assigned a cost: hits=%d holds=%d row=%+v", hits.Load(), holds.Load(), row)
	}
	lim := readLimitsMember(t, e, "kb", "").Limits[0]
	if lim.Spent == nil || *lim.Spent != 0 {
		t.Fatalf("exempt unknown cost contaminated spend-limit totals: %+v", lim)
	}
	shown := limitsResponse(e, "GET", "/portal/api/usage", "bob", "", "")
	if shown.Code != 200 || strings.Contains(shown.Body.String(), "quota_exempt") {
		t.Fatalf("member usage exposed the exemption flag: %s", shown.Body)
	}
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":1,"quota_exempt":false}`, 200)
	readActionable(t, run(503), 503, "unpriced_model")
	if hits.Load() != 2 || !limitsLedgerEvent(t, e, exempt).QuotaExempt {
		t.Fatal("removing the exemption must restore pre-egress refusal and preserve history")
	}
}

func TestQuotaExemptCostRemainsInLedgerAndSkipsModelAndToolBudget(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	hits, holds := limitsModelUpstream(t, e, true)
	for _, m := range e.g.Plugins() {
		if m.ID == "search-mock" {
			m.Meter = []manifest.MeterDim{{Dim: "calls", Quantity: 1, Price: manifest.Price{Currency: "USD"}}}
		}
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	modelPath, toolPath := "/v1/chat/completions", "/v1/search"
	call := limitsRequest(t, e, "POST", modelPath, "", "kb", limitsChat, 200)
	row := limitsLedgerEvent(t, e, call)
	admin := limitsResponse(e, "GET", "/admin/api/usage", "alice", "", "")
	if admin.Code != 200 || !row.QuotaExempt || row.CostPending || row.Microdollars == nil || *row.Microdollars != 1210 || holds.Load() != 0 ||
		!strings.Contains(admin.Body.String(), `"microdollars": 1210`) || !strings.Contains(admin.Body.String(), `"quota_exempt": true`) {
		t.Fatalf("exempt spend not represented correctly: holds=%d row=%+v admin=%s", holds.Load(), row, admin.Body)
	}
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":1,"quota_exempt":false}`, 200)
	if w := limitsResponse(e, "POST", toolPath, "", "kb", `{"query":"test"}`); w.Code != 200 {
		t.Fatalf("tool rejected before the non-exempt charge: %d %s", w.Code, w.Body)
	}
	limitsRequest(t, e, "POST", modelPath, "", "kb", limitsChat, 200)
	if holds.Load() != 1 {
		t.Fatalf("non-exempt model did not reserve: holds=%d", holds.Load())
	}
	readActionable(t, limitsRequest(t, e, "POST", modelPath, "", "kb", limitsChat, 402), 402, "budget_exhausted")
	readActionable(t, limitsRequest(t, e, "POST", toolPath, "", "kb", `{"query":"test"}`, 402), 402, "budget_exhausted")
	if hits.Load() != 2 {
		t.Fatalf("exhausted model request reached the upstream: hits=%d", hits.Load())
	}
	lim := readLimitsMember(t, e, "kb", "").Limits[0]
	if lim.Spent == nil || *lim.Spent != 1210 || lim.Remaining == nil || *lim.Remaining != 0 {
		t.Fatalf("budget view did not count only non-exempt cost: %+v", lim)
	}
	checkPortalLimits(t, e)
}

func TestQuotaExemptModelStillChecksDailyTokenQuota(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	hits, _ := limitsModelUpstream(t, e, false)
	group := e.g.Cfg.Groups["eng"]
	group.Quota = map[string]map[string]float64{"model:mock/echo": {"input_tokens": 1}}
	e.g.Cfg.Groups["eng"] = group
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 200)
	refusal := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 429)
	readActionable(t, refusal, 429, "quota_exhausted")
	if hits.Load() != 1 {
		t.Fatalf("daily quota did not stop egress: %d", hits.Load())
	}
}

func TestQuotaExemptFallbackDoesNotMixLedgerPolicies(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		fmt.Fprint(w, `{"error":{"message":"rate limit"}}`)
	}))
	t.Cleanup(upstream.Close)
	for _, m := range e.g.Plugins() {
		if m.ID == "model-mock" {
			m.Upstream.Protocol, m.Upstream.URL = "openai-chat", upstream.URL+"/v1"
		}
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/mockb/echo", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	request := strings.Replace(limitsChat, "mock/echo", "echo", 1)
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", request, 429)
	row := limitsLedgerEvent(t, e, w)
	if row.QuotaExempt || !strings.Contains(row.SkippedJSON, "spend exemption differs") || strings.Contains(row.AttemptsJSON, `"model-mock-b"`) {
		t.Fatalf("mixed quota policies recorded on one row: %+v", row)
	}
}

func limitsLedgerEvent(t *testing.T, e *env, response *httptest.ResponseRecorder) meter.LedgerEvent {
	t.Helper()
	rows, err := e.g.Ledger.QueryHistory(context.Background(), meter.UsageFilter{RequestID: response.Header().Get("X-Tollarch-Request-Id")})
	if err != nil || len(rows) != 1 {
		t.Fatalf("expected one ledger row: %+v, %v", rows, err)
	}
	return rows[0]
}

func limitsModelUpstream(t *testing.T, e *env, priced bool) (hits, holds *atomic.Int64) {
	t.Helper()
	hits, holds = &atomic.Int64{}, &atomic.Int64{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		var held int64
		if err := e.g.Access.SQLiteStore().DB().QueryRowContext(r.Context(), `SELECT count(*) FROM quota_reservations WHERE user_id='bob'`).Scan(&held); err != nil {
			t.Errorf("query in-flight holds: %v", err)
		}
		holds.Store(held)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1200,"completion_tokens":5}}`)
	}))
	t.Cleanup(upstream.Close)
	for _, m := range e.g.Plugins() {
		if m.ID == "model-mock" {
			m.Upstream.Protocol, m.Upstream.URL = "openai-chat", upstream.URL+"/v1"
			if !priced {
				m.Meter = nil
			}
			return hits, holds
		}
	}
	t.Fatal("missing test model")
	return nil, nil
}

func TestModelExemptionRevokedBeforeStandby(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		amount  int
		status  int
		standby int32
	}{
		{"budget_exhausted", 0, 402, 0},
		{"standby_billed", 1000, 200, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
					w.WriteHeader(429)
				case <-r.Context().Done():
				}
			})
			standby := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf(`{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":%d}]}`, tc.amount), 200)
			modelPath := "/admin/api/limits/models/managed/pool"
			limitsRequest(t, e, "PUT", modelPath, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
			done := startPoolLimitCall(t, e, entered)
			limitsRequest(t, e, "PUT", modelPath, "alice", "", `{"revision":1,"quota_exempt":false}`, 200)
			close(release)
			w := <-done
			e.g.Bus.Wait()
			if w.Code != tc.status || primary.Load() != 1 || standby.Load() != tc.standby {
				t.Fatalf("revoked exemption: status=%d, primary=%d, standby=%d: %s", w.Code, primary.Load(), standby.Load(), w.Body)
			}
			row := limitsLedgerEvent(t, e, w)
			var attempts []struct {
				QuotaExempt *bool `json:"quota_exempt"`
			}
			if err := json.Unmarshal([]byte(row.AttemptsJSON), &attempts); err != nil || len(attempts) != 1+int(tc.standby) || attempts[0].QuotaExempt == nil || !*attempts[0].QuotaExempt {
				t.Fatalf("wrong attempt flags: %s, %v", row.AttemptsJSON, err)
			}
			if tc.standby == 0 {
				readActionable(t, w, 402, "budget_exhausted")
				if !row.QuotaExempt || row.Microdollars != nil {
					t.Fatalf("refusal changed the last attempt's attribution: %+v", row)
				}
				return
			}
			lim := readLimitsMember(t, e, "kb", "").Limits[0]
			if row.QuotaExempt || attempts[1].QuotaExempt == nil || *attempts[1].QuotaExempt || row.Microdollars == nil || *row.Microdollars != 18 || lim.Spent == nil || *lim.Spent != 18 {
				t.Fatalf("standby cost not charged to the limit: row=%+v limit=%+v", row, lim)
			}
		})
	}
}

func pricedPoolDeployment(t *testing.T, e *env, id string, priority int32, reply http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	ch, hits := addPoolDeployment(t, e, id, chatAPI, priority, reply)
	million := int64(1_000_000)
	ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
	if code, _, raw := e.do("PUT", "/admin/api/channels/"+id, "ka", ch); code != 200 {
		t.Fatalf("price %s: %d %s", id, code, raw)
	}
	return hits
}

func startPoolLimitCall(t *testing.T, e *env, entered <-chan struct{}) <-chan *httptest.ResponseRecorder {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(strings.Replace(limitsChat, "mock/echo", "managed/pool", 1))).WithContext(ctx)
		r.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		done <- w
	}()
	select {
	case <-entered:
		return done
	case w := <-done:
		t.Fatalf("primary did not start: %d %s", w.Code, w.Body)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	return nil
}

func TestModelExemptionAPIRejectsUnknownTargetsAndInvalidWrites(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	const unknown = "/admin/api/limits/models/private-unknown-model"
	for _, method := range []string{"GET", "PUT"} {
		w := limitsRequest(t, e, method, unknown, "alice", "", `{"revision":0,"quota_exempt":true}`, 404)
		readActionable(t, w, 404, "not_found")
		if strings.Contains(w.Body.String(), "private-unknown-model") {
			t.Fatalf("unknown model echoed: %s", w.Body)
		}
	}
	for _, body := range []string{`{"revision":0}`, `{"revision":0,"quota_exempt":null}`, `{"revision":0,"quota_exempt":"private-field"}`, `{"revision":0,"quota_exempt":true,"private-field":true}`, `{"revision":0,"quota_exempt":true} "private-field"`, `{"revision":-1,"quota_exempt":true}`} {
		w := limitsRequest(t, e, "PUT", limitsModel, "alice", "", body, 400)
		readActionable(t, w, 400, "invalid_request")
		events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
		if strings.Contains(w.Body.String(), "private-field") || err != nil || len(events) != 0 {
			t.Fatalf("invalid write leaked input or audit: %s %+v %v", w.Body, events, err)
		}
	}
}

func TestModelExemptionAuditRecordsTargetAndValue(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	for revision, value := range []bool{true, false} {
		w := limitsRequest(t, e, "PUT", limitsModel, "alice", "", fmt.Sprintf(`{"revision":%d,"quota_exempt":%t}`, revision, value), 200)
		events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
		if err != nil || len(events) != 1 {
			t.Fatalf("expected one audit: %+v %v", events, err)
		}
		event := events[0]
		if event.TargetKind != "model" || event.TargetID != "mock/echo" || !slices.Equal(event.ChangedFields, []string{"quota_exempt"}) || event.Summary != fmt.Sprintf("quota_exempt=%t", value) {
			t.Fatalf("wrong exemption audit: %+v", event)
		}
	}
}

func TestModelExemptionFailsClosedOnUnreadablePolicyOrIntent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, sql string }{
		{"policy", `UPDATE quota_settings SET value='null' WHERE kind='model'`},
		{"intent", `CREATE TRIGGER block_test_intent BEFORE INSERT ON ledger_events WHEN new.status='pending' BEGIN SELECT RAISE(ABORT,'test intent failure'); END`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			hits, _ := limitsModelUpstream(t, e, false)
			limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
			if _, err := e.g.Access.SQLiteStore().DB().Exec(tc.sql); err != nil {
				t.Fatal(err)
			}
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 503)
			readActionable(t, w, 503, "ledger_unavailable")
			if hits.Load() != 0 {
				t.Fatalf("fail-open: hits=%d", hits.Load())
			}
			// The trigger blocks only pending intents, so the denial row is still written.
			if row := limitsLedgerEvent(t, e, w); row.Status != "denied" || row.ErrorCode != errLedgerUnavailable.Error() {
				t.Fatalf("missing denial: %+v", row)
			}
		})
	}
}

func TestModelExemptionLedgerStoragePaths(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	st := e.g.Access.SQLiteStore()
	ctx := context.Background()
	if _, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: "test-exempt-intent", QuotaExempt: true}); err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.Record(meter.Row{RequestID: "test-exempt-record", User: "bob", Status: "ok", QuotaExempt: true}); err != nil {
		t.Fatalf("record exempt row: %v", err)
	}
	for _, id := range []string{"test-exempt-intent", "test-exempt-record"} {
		rows, err := st.QueryUsageHistory(ctx, access.UsageFilter{RequestID: id})
		if err != nil || len(rows) != 1 || !rows[0].QuotaExempt {
			t.Fatalf("missing exemption for %s: %+v %v", id, rows, err)
		}
	}
	ledger := meter.New()
	e.g.Ledger = ledger
	limitsRequest(t, e, "PUT", limitsModel, "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", limitsChat, 200)
	if row := limitsLedgerEvent(t, e, w); !row.QuotaExempt {
		t.Fatalf("row without an intent lost exemption: %+v", row)
	}
}

func TestModelExemptionGrantedBeforeStandbyReleasesHold(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			w.WriteHeader(429)
		case <-r.Context().Done():
		}
	})
	var standbyHolds atomic.Int64
	standby := pricedPoolDeployment(t, e, "b", 5, func(w http.ResponseWriter, r *http.Request) {
		var held int64
		if err := e.g.Access.SQLiteStore().DB().QueryRowContext(r.Context(), `SELECT count(*) FROM quota_reservations WHERE user_id='bob'`).Scan(&held); err != nil {
			t.Errorf("query standby holds: %v", err)
		}
		standbyHolds.Store(held)
		poolReply(chatAPI)(w, r)
	})
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	done := startPoolLimitCall(t, e, entered)
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	close(release)
	w := <-done
	e.g.Bus.Wait()
	if w.Code != 200 || primary.Load() != 1 || standby.Load() != 1 || standbyHolds.Load() != 0 {
		t.Fatalf("granted exemption: status=%d primary=%d standby=%d holds=%d: %s", w.Code, primary.Load(), standby.Load(), standbyHolds.Load(), w.Body)
	}
	row := limitsLedgerEvent(t, e, w)
	var attempts []struct {
		QuotaExempt bool `json:"quota_exempt"`
	}
	if err := json.Unmarshal([]byte(row.AttemptsJSON), &attempts); err != nil || len(attempts) != 2 || attempts[0].QuotaExempt || !attempts[1].QuotaExempt || !row.QuotaExempt {
		t.Fatalf("wrong exemption attribution: row=%+v attempts=%s", row, row.AttemptsJSON)
	}
	if lim := readLimitsMember(t, e, "kb", "").Limits[0]; lim.Spent == nil || *lim.Spent != 0 || lim.Held == nil || *lim.Held != 0 {
		t.Fatalf("exempt standby counted against the limit: %+v", lim)
	}
}

func TestModelExemptionNeverSharesRowAcrossModels(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	hits := &atomic.Int64{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(429)
	}))
	t.Cleanup(upstream.Close)
	for _, m := range e.g.Plugins() {
		if m.ID == "model-mock" {
			m.Upstream.Protocol, m.Upstream.URL = "openai-chat", upstream.URL+"/v1"
		}
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000}]}`, 200)
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/mockb/echo", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	w := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", strings.Replace(limitsChat, "mock/echo", "echo", 1))
	if w.Code == 200 || hits.Load() != 1 || w.Header().Get("X-Tollarch-Request-Id") == "" {
		t.Fatalf("exempt standby of another model shared the held row: %d hits=%d %s", w.Code, hits.Load(), w.Body)
	}
	row := limitsLedgerEvent(t, e, w)
	if row.QuotaExempt || row.Capability != "model:mock/echo" || !strings.Contains(row.SkippedJSON, "spend exemption differs from prior attempt") || strings.Count(row.AttemptsJSON, `"attempt_id"`) != 1 {
		t.Fatalf("mixed exemption row: %+v", row)
	}
}

const limitsHolds = "/admin/api/limits/members/bob/holds"

func holdAuditEvents(t *testing.T, e *env) []access.AuditEvent {
	t.Helper()
	events, err := e.g.Access.QueryAuditEvents(context.Background(), access.AuditQuery{})
	if err != nil {
		t.Fatal(err)
	}
	var out []access.AuditEvent
	for _, ev := range events {
		if ev.Action == "quota.hold.release" {
			out = append(out, ev)
		}
	}
	return out
}

func readHolds(t *testing.T, e *env) []map[string]any {
	t.Helper()
	var body struct {
		Holds []map[string]any `json:"holds"`
	}
	w := limitsRequest(t, e, "GET", limitsHolds, "alice", "", "", 200)
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body.Holds == nil {
		t.Fatalf("holds body: %s %v", w.Body, err)
	}
	return body.Holds
}

func TestQuotaHoldsListAndManualRelease(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	st := e.g.Access.SQLiteStore()
	now := time.Now()
	for _, h := range []struct{ id, user string }{{"hold-bob", "bob"}, {"hold-alice", "alice"}} {
		if err := quota.Reserve(context.Background(), st, h.id, h.user, "USD", 1234, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
	}
	// Insert after the reservations above, which prune expired holds themselves.
	expired := now.Add(-quota.HoldDuration - time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := st.DB().Exec(`INSERT INTO quota_reservations(request_id,user_id,currency,amount,created_at,expires_at) VALUES('hold-bob-expired','bob','USD',1234,?,?)`, expired, expired); err != nil {
		t.Fatal(err)
	}
	holds := readHolds(t, e)
	if len(holds) != 1 || len(holds[0]) != 6 || holds[0]["state"] != quota.HoldRunning || holds[0]["started_at"] != now.UTC().Format(time.RFC3339Nano) || holds[0]["request_id"] != "hold-bob" || holds[0]["currency"] != "USD" || holds[0]["amount"] != float64(1234) ||
		holds[0]["held_until"] != now.Add(quota.HoldDuration).UTC().Format(time.RFC3339Nano) {
		t.Fatalf("list is not exactly bob's live hold: %+v", holds)
	}
	for _, path := range []string{limitsHolds + "/hold-alice", limitsHolds + "/hold-unknown", limitsHolds + "/hold-bob-expired", "/admin/api/limits/members/private-member/holds/hold-bob"} {
		w := limitsRequest(t, e, "DELETE", path, "alice", "", "", 404)
		readActionable(t, w, 404, "not_found")
		if strings.Contains(w.Body.String(), "private-member") || strings.Contains(w.Body.String(), "hold-") {
			t.Fatalf("404 echoed the target: %s", w.Body)
		}
	}
	limitsRequest(t, e, "GET", "/admin/api/limits/members/private-member/holds", "alice", "", "", 404)
	if len(holdAuditEvents(t, e)) != 0 {
		t.Fatal("refused release was audited")
	}
	cross := httptest.NewRequest("DELETE", limitsHolds+"/hold-bob", nil)
	cross.Header.Set("Origin", "https://cross-origin.example")
	cross.Header.Set("Content-Type", "application/json")
	session := httptest.NewRecorder()
	setSession(e.g, session, "alice", time.Hour)
	for _, cookie := range session.Result().Cookies() {
		cross.AddCookie(cookie)
	}
	crossed := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(crossed, cross)
	if crossed.Code != 403 || crossed.Header().Get("X-Tollarch-Request-Id") == "" || len(holdAuditEvents(t, e)) != 0 || len(readHolds(t, e)) != 1 {
		t.Fatalf("cross-origin release was not refused cleanly: %d %s", crossed.Code, crossed.Body)
	}
	w := limitsRequest(t, e, "DELETE", limitsHolds+"/hold-bob", "alice", "", "", 200)
	if !strings.Contains(w.Body.String(), `"request_id": "hold-bob"`) {
		t.Fatalf("release body: %s", w.Body)
	}
	events := holdAuditEvents(t, e)
	if len(events) != 1 || events[0].TargetKind != "member" || events[0].TargetID != "bob" || events[0].Summary != "request_id=hold-bob" ||
		events[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") || !slices.Equal(events[0].ChangedFields, []string{"holds"}) ||
		events[0].Actor != "alice" || events[0].AuthMethod != "oidc_session" {
		t.Fatalf("release audit: %+v", events)
	}
	readActionable(t, limitsRequest(t, e, "DELETE", limitsHolds+"/hold-bob", "alice", "", "", 404), 404, "not_found")
	if len(readHolds(t, e)) != 0 || len(holdAuditEvents(t, e)) != 1 {
		t.Fatal("second release changed state or audit")
	}
	var aliceHeld int
	if err := st.DB().QueryRow(`SELECT count(*) FROM quota_reservations WHERE request_id='hold-alice'`).Scan(&aliceHeld); err != nil || aliceHeld != 1 {
		t.Fatalf("another member's hold changed: %d %v", aliceHeld, err)
	}
}

func TestQuotaHoldsAdminAuthMatrix(t *testing.T) {
	t.Parallel()
	for name, profile := range map[string]string{"selfhost": "selfhost", "default": ""} {
		t.Run(name, func(t *testing.T) {
			e := limitsFixture(t)
			e.g.Cfg.Profile = profile
			personal, _, err := e.g.Access.CreateKey("bob", "holds-test")
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct{ method, path string }{{"GET", limitsHolds}, {"DELETE", limitsHolds + "/hold-bob"}} {
				limitsRequest(t, e, tc.method, tc.path, "", "", "", 401)
				limitsRequest(t, e, tc.method, tc.path, "bob", "", "", 403)
				limitsRequest(t, e, tc.method, tc.path, "", personal, "", 403)
				limitsRequest(t, e, tc.method, tc.path, "", "ka", "", 403)
				limitsRequest(t, e, tc.method, tc.path, "alice", personal, "", 403)
			}
		})
	}
}

func TestReleasedHoldStopsStandbyAndSettlesInFlightSpend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		primary func(http.ResponseWriter, *http.Request)
		status  int
	}{
		{"primary_fails", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }, 409},
		{"primary_succeeds", poolReply(chatAPI), 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			entered, release := make(chan struct{}), make(chan struct{})
			primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
				close(entered)
				select {
				case <-release:
					tc.primary(w, r)
				case <-r.Context().Done():
				}
			})
			standby := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
			done := startPoolLimitCall(t, e, entered)
			holds := readHolds(t, e)
			if len(holds) != 1 {
				t.Fatalf("in-flight hold not listed: %+v", holds)
			}
			id, _ := holds[0]["request_id"].(string)
			limitsRequest(t, e, "DELETE", limitsHolds+"/"+id, "alice", "", "", 200)
			close(release)
			w := <-done
			e.g.Bus.Wait()
			if w.Code != tc.status || w.Header().Get("X-Tollarch-Request-Id") != id || primary.Load() != 1 || standby.Load() != 0 {
				t.Fatalf("after release: status=%d id=%q primary=%d standby=%d: %s", w.Code, w.Header().Get("X-Tollarch-Request-Id"), primary.Load(), standby.Load(), w.Body)
			}
			row := limitsLedgerEvent(t, e, w)
			lim := readLimitsMember(t, e, "kb", "").Limits[0]
			if tc.status == 409 {
				readActionable(t, w, 409, "reservation_released")
				if row.ErrorCode != quota.ErrReservationReleased.Error() || row.Microdollars != nil || strings.Count(row.AttemptsJSON, `"attempt_id"`) != 1 {
					t.Fatalf("refused standby row: %+v", row)
				}
			} else if row.Microdollars == nil || *row.Microdollars != 18 || lim.Spent == nil || *lim.Spent != 18 {
				t.Fatalf("in-flight spend not recorded once: row=%+v limit=%+v", row, lim)
			}
			if lim.Held == nil || *lim.Held != 0 || len(readHolds(t, e)) != 0 || len(holdAuditEvents(t, e)) != 1 {
				t.Fatalf("hold or audit left behind: %+v", lim)
			}
		})
	}
}

func TestExemptIntentFailureAfterAttemptKeepsRecord(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	primary := pricedPoolDeployment(t, e, "a", 20, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			w.WriteHeader(429)
		case <-r.Context().Done():
		}
	})
	standby := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	// Every pending intent fails; outside selfhost the non-exempt primary goes out anyway.
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`CREATE TRIGGER block_test_intent BEFORE INSERT ON ledger_events WHEN new.status='pending' BEGIN SELECT RAISE(ABORT,'test intent failure'); END`); err != nil {
		t.Fatal(err)
	}
	done := startPoolLimitCall(t, e, entered)
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	close(release)
	w := <-done
	e.g.Bus.Wait()
	readActionable(t, w, 503, "ledger_unavailable")
	if primary.Load() != 1 || standby.Load() != 0 {
		t.Fatalf("exempt standby went out without an intent: primary=%d standby=%d", primary.Load(), standby.Load())
	}
	row := limitsLedgerEvent(t, e, w)
	// An attempt reached upstream, so the row is a failed call rather than a refusal.
	if row.Status != "error" || row.ErrorCode != errLedgerUnavailable.Error() || strings.Count(row.AttemptsJSON, `"attempt_id"`) != 1 || !strings.Contains(row.AttemptsJSON, `"http_status":429`) {
		t.Fatalf("earlier attempt lost its record: %+v", row)
	}
}

const portalLimitsPath = "/portal/api/me/limits"

// Compare both endpoints on a quiescent fixture. Compare the JSON itself so
// missing nulls or an extra field in the portal response cannot go unnoticed.
func checkPortalLimits(t *testing.T, e *env) []meSpendLimit {
	t.Helper()
	w := limitsRequest(t, e, "GET", portalLimitsPath+"?user=alice", "bob", "", "", 200)
	var envelope map[string][]map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || len(envelope) != 1 ||
		envelope["limits"] == nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("expected only a non-cacheable limits array: %v %s", err, w.Body)
	}
	api := readLimitsMember(t, e, "kb", "").Limits
	if len(envelope["limits"]) != len(api) {
		t.Fatalf("portal and key disagree: %s vs %+v", w.Body, api)
	}
	for i, row := range envelope["limits"] {
		raw, err := json.Marshal(api[i])
		var want map[string]json.RawMessage
		if err != nil || json.Unmarshal(raw, &want) != nil || api[i].Source == "" {
			t.Fatalf("invalid data-plane limit: %s", raw)
		}
		delete(want, "source")
		fields := 11
		if api[i].Layer == quota.LayerGroup {
			fields = 12 // label names the group
		}
		if api[i].NotCounted != nil {
			fields++
		}
		for name, value := range row { // the portal indents, Marshal does not
			var compact bytes.Buffer
			if err := json.Compact(&compact, value); err != nil {
				t.Fatal(err)
			}
			row[name] = compact.Bytes()
		}
		if len(row) != fields || !reflect.DeepEqual(row, want) {
			t.Fatalf("portal limit must match the data plane without source: %s vs %s", w.Body, raw)
		}
	}
	return api
}

func TestPortalLimitsSessionOnly(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	key, _, err := e.g.Access.CreateKey("bob", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", limitsMember+"alice", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":999}]}`, 200)
	for _, profile := range []string{"", "selfhost"} {
		e.g.Cfg.Profile = profile
		for _, tc := range []struct {
			user, key string
			status    int
		}{{"", "", 401}, {"", key, 200}, {"alice", key, 403}, {"", "ka", 403}} {
			w := limitsRequest(t, e, "GET", portalLimitsPath, tc.user, tc.key, "", tc.status)
			if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), key) {
				t.Fatal("credential leaked or refusal was cacheable")
			}
		}
		if len(checkPortalLimits(t, e)) != 0 {
			t.Fatal("user query exposed another member's limit")
		}
	}
}

func TestPortalLimitsHoldAndRelease(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	hits := pricedPoolDeployment(t, e, "a", 20, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":5000000}]}`, 200)
	now := time.Now()
	seedLimitSpend(t, e, "bob", now, 4_000_000)
	store := e.g.Access.SQLiteStore()
	if err := quota.Reserve(t.Context(), store, "test-hold", "bob", "USD", 1_000_000, now, time.UTC, nil); err != nil {
		t.Fatal(err)
	}
	l := checkPortalLimits(t, e)[0]
	if l.Limit != 5_000_000 || l.Layer != "person" || l.Period != quota.Daily || l.Currency != "USD" ||
		l.Spent == nil || *l.Spent != 4_000_000 || l.Held == nil || *l.Held != 1_000_000 || l.Remaining == nil || *l.Remaining != 0 {
		t.Fatalf("unexpected personal limit: %+v", l)
	}
	denied := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", poolMessages, 402)
	reason := readActionable(t, denied, 402, "budget_exhausted")
	if reason["limit_source"] != "person.day" || reason["resets_at"] != l.ResetsAt.Format(time.RFC3339) || hits.Load() != 0 {
		t.Fatalf("refusal disagrees with portal: %v, upstream calls %d", reason, hits.Load())
	}
	if err := quota.Release(t.Context(), store, "test-hold"); err != nil {
		t.Fatal(err)
	}
	if n := checkPortalLimits(t, e)[0].Remaining; n == nil || *n != 1_000_000 {
		t.Fatal("releasing the hold did not restore the remaining allowance")
	}
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", poolMessages, 200)
	if hits.Load() != 1 {
		t.Fatalf("got %d upstream calls after release", hits.Load())
	}
}

func TestPortalLimitsCalendar(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	e.g.Cfg.Timezone = "America/New_York"
	// Early Sunday before the DST transition. The next day and week both
	// start after the offset changes. The monthly boundary follows in April.
	at := time.Date(2026, 3, 8, 6, 30, 0, 0, time.UTC)
	e.g.SetRouterClock(func() time.Time { return at })
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[
		{"period":"daily","currency":"USD","amount":100},
		{"period":"weekly","currency":"USD","amount":200},
		{"period":"monthly","currency":"USD","amount":300}]}`, 200)
	expected := map[quota.Period]string{
		quota.Daily:   "2026-03-09T00:00:00-04:00",
		quota.Weekly:  "2026-03-09T00:00:00-04:00",
		quota.Monthly: "2026-04-01T00:00:00-04:00",
	}
	for _, l := range checkPortalLimits(t, e) {
		if l.ResetsAt.Format(time.RFC3339) != expected[l.Period] {
			t.Errorf("unexpected %s reset: %v", l.Period, l.ResetsAt)
		}
		delete(expected, l.Period)
	}
	if len(expected) != 0 {
		t.Errorf("missing periods: %v", expected)
	}
}

func TestPortalLimitsMissingRateAndReadFailure(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100}]}`, 200)
	amount := int64(80)
	if err := e.g.Ledger.RecordDurable(meter.Row{Time: time.Now(), User: "bob", RequestID: newID(),
		Status: "ok", Currency: "EUR", Microdollars: &amount}); err != nil {
		t.Fatal(err)
	}
	if l := checkPortalLimits(t, e)[0]; l.Spent != nil || l.Held != nil || l.Remaining != nil {
		t.Fatal("reported amounts without an exchange rate")
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec("DROP TABLE quota_settings"); err != nil {
		t.Fatal(err)
	}
	w := limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 503)
	readActionable(t, w, 503, "ledger_unavailable")
	if w.Header().Get("Cache-Control") != "no-store" || strings.Contains(w.Body.String(), "quota_settings") {
		t.Fatal("policy read error was cacheable or exposed a storage detail")
	}
	if w := limitsResponse(e, "GET", "/portal/api/me", "bob", "", ""); w.Code != 200 {
		t.Fatalf("limits failure blocked sign-in: %d", w.Code)
	}
}

func TestPeopleAndOverviewSurfaceSavedMonthlyMemberCaps(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":50000000}]}`, 200)
	spentMicros := int64(42_000_000)
	if err := e.g.Ledger.RecordDurable(meter.Row{
		Time:         time.Now().UTC(),
		User:         "bob",
		Capability:   "model:mock/echo",
		RequestID:    newID(),
		Status:       "ok",
		Currency:     "USD",
		Dims:         []meter.Dim{{Dim: "input_tokens", Quantity: 1, Cost: 42, Currency: "USD"}, {Dim: "output_tokens", Currency: "USD"}},
		Microdollars: &spentMicros,
	}); err != nil {
		t.Fatal(err)
	}

	peopleRes := limitsResponse(e, "GET", "/admin/api/people", "alice", "", "")
	if peopleRes.Code != 200 {
		t.Fatalf("GET /admin/api/people: %d %s", peopleRes.Code, peopleRes.Body)
	}
	var peoplePayload struct {
		People []struct {
			User          string             `json:"user"`
			MonthlyBudget map[string]float64 `json:"monthly_budget"`
		} `json:"people"`
	}
	if err := json.Unmarshal(peopleRes.Body.Bytes(), &peoplePayload); err != nil {
		t.Fatal(err)
	}
	var bobBudget map[string]float64
	for _, p := range peoplePayload.People {
		if p.User == "bob" {
			bobBudget = p.MonthlyBudget
		}
	}
	if bobBudget["USD"] != 50 {
		t.Fatalf("expected bob monthly_budget.USD=50 in /admin/api/people, got %+v", bobBudget)
	}

	overviewRes := limitsResponse(e, "GET", "/admin/api/overview", "alice", "", "")
	if overviewRes.Code != 200 {
		t.Fatalf("GET /admin/api/overview: %d %s", overviewRes.Code, overviewRes.Body)
	}
	var overviewPayload struct {
		Budget struct {
			NearBudget []struct {
				User  string  `json:"user"`
				Spent float64 `json:"spent"`
				Limit float64 `json:"limit"`
			} `json:"near_budget"`
		} `json:"budget"`
	}
	if err := json.Unmarshal(overviewRes.Body.Bytes(), &overviewPayload); err != nil {
		t.Fatal(err)
	}
	foundNear := false
	for _, item := range overviewPayload.Budget.NearBudget {
		if item.User == "bob" && item.Limit == 50 {
			foundNear = true
		}
	}
	if !foundNear {
		t.Fatalf("expected /admin/api/overview near_budget to surface bob's $50 SQLite cap, got %+v", overviewPayload.Budget.NearBudget)
	}

	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[{"period":"monthly","currency":"USD","amount":0}]}`, 200)
	frozenRes := limitsResponse(e, "GET", "/admin/api/people", "alice", "", "")
	if frozenRes.Code != 200 {
		t.Fatalf("GET /admin/api/people: %d %s", frozenRes.Code, frozenRes.Body)
	}
	if err := json.Unmarshal(frozenRes.Body.Bytes(), &peoplePayload); err != nil {
		t.Fatal(err)
	}
	for _, p := range peoplePayload.People {
		if p.User == "bob" {
			if lim, ok := p.MonthlyBudget["USD"]; !ok || lim != 0 {
				t.Fatalf("expected paused member monthly_budget.USD=0, got %+v", p.MonthlyBudget)
			}
		}
	}
}
