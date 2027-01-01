package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

const limitsEveryone = "/admin/api/limits/everyone"

// groupless signs in a person who is in no group and lets them call managed/pg-fixture.
func groupless(t *testing.T, e *env, user string) (key string) {
	t.Helper()
	if ok, err := e.g.Access.EnsureUser(user, "", "", []string{"eng"}); !ok || err != nil {
		t.Fatalf("sign in %s: %v, %v", user, ok, err)
	}
	limitsRequest(t, e, "PUT", "/admin/api/groups/eng/members", "alice", "", `{"members":["bob"]}`, 200)
	request, err := e.g.Access.RequestAccess(user, "model:managed/pg-fixture", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decideAccess(e, request.ID, true, "alice", ""); err != nil {
		t.Fatal(err)
	}
	if key, _, err = e.g.Access.CreateKey(user, "laptop"); err != nil {
		t.Fatal(err)
	}
	return key
}

func readEffect(t *testing.T, e *env, limits string) everyoneEffect {
	t.Helper()
	path := limitsEveryone + "/preview"
	if limits != "" {
		path += "?limits=" + url.QueryEscape(limits)
	}
	var out everyoneEffect
	if err := json.Unmarshal(limitsRequest(t, e, "GET", path, "alice", "", "", 200).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func fixtureCall(e *env, key string) *httptest.ResponseRecorder {
	return limitsResponse(e, "POST", "/v1/chat/completions", "", key, `{"model":"pg-fixture","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`)
}

// parallelCall leaves the event bus alone, which only one goroutine may wait for.
func parallelCall(e *env, key string) int {
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(`{"model":"pg-fixture","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`))
	r.Header.Set("Authorization", "Bearer "+key)
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	return w.Code
}

func monthly(revision int, micros int64) string {
	return fmt.Sprintf(`{"revision":%d,"limits":[{"period":"monthly","currency":"USD","amount":%d}]}`, revision, micros)
}

func TestDefaultForEveryone(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		var hits atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
		}))
		defer up.Close()
		postgresChannel(t, e, up.URL)
		erin := groupless(t, e, "erin")

		// An upgrade sets nothing: no document, no limit.
		if body := limitsRequest(t, e, "GET", limitsEveryone, "alice", "", "", 200).Body.String(); !strings.Contains(body, `"revision": 0`) || !strings.Contains(body, `"limits": []`) {
			t.Fatalf("a default exists before anyone set one: %s", body)
		}
		if w := fixtureCall(e, erin); w.Code != 200 {
			t.Fatalf("no default yet: %d %s", w.Code, w.Body)
		}
		before := readEffect(t, e, "")
		if before.Affected != 0 || before.WithoutLimit == 0 {
			t.Fatalf("current state: %+v", before)
		}

		// The preview changes nothing and names who is already over.
		seedLimitSpend(t, e, "erin", time.Now(), 500)
		low := readEffect(t, e, `[{"period":"monthly","currency":"USD","amount":50}]`)
		if low.Refused != 1 || low.NewlyRefused != 1 || low.Affected != before.WithoutLimit || low.Members[0].User != "erin" || !low.Members[0].Refused || *low.Members[0].Used < 500 {
			t.Fatalf("preview: %+v", low)
		}
		if w := fixtureCall(e, erin); w.Code != 200 {
			t.Fatalf("a preview limited a member: %d", w.Code)
		}

		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 50), 200)
		hits.Store(0)
		// A person who signs in only now is covered on their first request.
		frank := groupless(t, e, "frank")
		if reason := readActionable(t, fixtureCall(e, erin), 402, "budget_exhausted"); reason["limit_source"] != "everyone.month" {
			t.Fatalf("refusal names %v", reason["limit_source"])
		}
		if w := fixtureCall(e, frank); w.Code != 402 || hits.Load() != 0 {
			t.Fatalf("new member's first request: %d, %d calls", w.Code, hits.Load())
		}

		// A personal limit wins, higher or by choosing none; clearing it brings the default back.
		erinPath := limitsMember + "erin"
		limitsRequest(t, e, "PUT", erinPath, "alice", "", monthly(0, 100_000_000), 200)
		if w := fixtureCall(e, erin); w.Code != 200 {
			t.Fatalf("higher personal limit: %d", w.Code)
		}
		limitsRequest(t, e, "PUT", erinPath, "alice", "", `{"revision":1,"limits":[{"period":"monthly","unlimited":true}]}`, 200)
		if body := limitsRequest(t, e, "GET", erinPath, "alice", "", "", 200).Body.String(); !strings.Contains(body, `"unlimited": true`) {
			t.Fatalf("the choice was not kept: %s", body)
		}
		if w := fixtureCall(e, erin); w.Code != 200 {
			t.Fatalf("no personal limit chosen: %d", w.Code)
		}
		limitsRequest(t, e, "PUT", erinPath, "alice", "", `{"revision":2,"limits":[]}`, 200)
		if w := fixtureCall(e, erin); w.Code != 402 {
			t.Fatalf("personal limit cleared: %d", w.Code)
		}

		// Removing the default lifts it again, and the preview says so.
		if gone := readEffect(t, e, `[]`); gone.Affected == 0 || gone.Unlimited != gone.Affected || gone.Refused != 0 {
			t.Fatalf("removal preview: %+v", gone)
		}
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", `{"revision":1,"limits":[]}`, 200)
		if w := fixtureCall(e, frank); w.Code != 200 {
			t.Fatalf("default removed: %d", w.Code)
		}

		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetKind: quotaEveryone})
		if err != nil || len(events) != 2 {
			t.Fatalf("audit: %d events, %v", len(events), err)
		}
		if c := events[1].Changes; len(c) != 1 || c[0].Field != "limit_monthly" || c[0].From != "" || c[0].To != "USD 0.00005" {
			t.Fatalf("audit change: %+v", c)
		}
	})
}

// Concurrent first requests of one member cannot pass the default together.
func TestDefaultForEveryoneHoldsUnderConcurrency(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		var hits atomic.Int32
		release := make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			<-release
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
		}))
		defer up.Close()
		postgresChannel(t, e, up.URL)
		key := groupless(t, e, "erin")
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 100_000), 200)
		// Measure one hold, then leave room for exactly one.
		done := make(chan int, 1)
		go func() { done <- parallelCall(e, key) }()
		var one int64
		for deadline := time.Now().Add(10 * time.Second); one == 0; time.Sleep(5 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal("no hold")
			}
			// One statement: the call may be placing its hold right now.
			if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COALESCE(SUM(amount),0) FROM quota_reservations WHERE user_id='erin'`).Scan(&one); err != nil {
				t.Fatal(err)
			}
		}
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(1, 2*one), 200)
		const calls = 12
		codes := make(chan int, calls)
		var wg sync.WaitGroup
		for range calls {
			wg.Add(1)
			go func() { defer wg.Done(); codes <- parallelCall(e, key) }()
		}
		refused := 0
		for refused < calls-1 {
			select {
			case code := <-codes:
				if code != 402 {
					t.Fatalf("status %d", code)
				}
				refused++
			case <-time.After(30 * time.Second):
				t.Fatalf("only %d of %d refused", refused, calls-1)
			}
		}
		close(release)
		wg.Wait()
		if code := <-codes; code != 200 || <-done != 200 || hits.Load() != 2 {
			t.Fatalf("admitted %d calls, last status %d", hits.Load(), code)
		}
	})
}

func TestDefaultForEveryoneBoundaries(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	postgresChannel(t, e, "http://127.0.0.1:1")
	key := groupless(t, e, "erin")
	rev := uint64(0)
	service, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Name: "CI", Owner: "alice", Groups: []string{"eng"}, Revision: &rev},
		access.AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "r"})
	if err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 0), 200)
	policy, err := e.g.effectiveQuota(t.Context(), &access.Principal{User: service.ID, Groups: service.Groups, Kind: access.PrincipalKindService})
	if err != nil || len(policy.limits) != 0 {
		t.Fatalf("the default reached a service account: %+v %v", policy.limits, err)
	}
	if got := readEffect(t, e, "").ServiceAccounts; len(got) != 1 || got[0].Name != "CI" {
		t.Fatalf("service accounts without a limit: %+v", got)
	}

	for _, body := range []string{
		`{"revision":1,"limits":[{"period":"monthly","unlimited":true}]}`,
		`{"revision":1,"limits":[{"period":"monthly","currency":"EUR","amount":5}]}`,
		`{"revision":1,"limits":[{"period":"yearly","currency":"USD","amount":5}]}`,
	} {
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", body, 400)
	}
	limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 5), 409)
	for _, body := range []string{
		`{"revision":0,"limits":[{"period":"monthly","unlimited":true},{"period":"monthly","currency":"USD","amount":5}]}`,
		`{"revision":0,"limits":[{"period":"monthly","unlimited":true,"amount":5}]}`,
		`{"revision":0,"limits":[{"period":"monthly","unlimited":true},{"period":"monthly","unlimited":true}]}`,
	} {
		limitsRequest(t, e, "PUT", limitsMember+"erin", "alice", "", body, 400)
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"monthly","unlimited":true}]}`, 400)
	for _, path := range []string{limitsEveryone, limitsEveryone + "/preview"} {
		limitsRequest(t, e, "GET", path, "", "", "", 401)
		limitsRequest(t, e, "GET", path, "bob", "", "", 403)
		limitsRequest(t, e, "GET", path, "", "ka", "", 403)
	}
	limitsRequest(t, e, "GET", limitsEveryone+"/preview?limits=x", "alice", "", "", 400)

	// A default that cannot be read refuses the request. It is never "no limit".
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE quota_settings SET value='{' WHERE kind='everyone'`); err != nil {
		t.Fatal(err)
	}
	readActionable(t, fixtureCall(e, key), 503, "ledger_unavailable")
	limitsRequest(t, e, "GET", limitsEveryone+"/preview", "alice", "", "", 503)
}

func readGroupEffect(t *testing.T, e *env, limits string) limitEffect {
	t.Helper()
	var out limitEffect
	path := limitsGroup + "eng/preview?limits=" + url.QueryEscape(limits)
	if err := json.Unmarshal(limitsRequest(t, e, "GET", path, "alice", "", "", 200).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGroupLimitPreview(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		usd := func(micros int64) string {
			return fmt.Sprintf(`[{"period":"monthly","currency":"USD","amount":%d}]`, micros)
		}
		limitsRequest(t, e, "PUT", "/admin/api/groups/eng/members", "alice", "", `{"members":["bob","erin"]}`, 200)
		if ok, err := e.g.Access.EnsureUser("erin", "", "", []string{"eng"}); !ok || err != nil {
			t.Fatalf("sign in erin: %v, %v", ok, err)
		}
		rev := uint64(0)
		service, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Name: "CI", Owner: "alice", Groups: []string{"eng"}, Revision: &rev},
			access.AuditEvent{Actor: "alice", AuthMethod: "session", RequestID: "r"})
		if err != nil {
			t.Fatal(err)
		}
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", monthly(0, 100_000), 200)
		seedLimitSpend(t, e, "bob", time.Now(), 500)
		seedLimitSpend(t, e, service.ID, time.Now(), 60)

		low := readGroupEffect(t, e, usd(50))
		all := low.Affected
		if low.Refused != 2 || low.NewlyRefused != 2 || low.Unlimited != 0 || all < 3 {
			t.Fatalf("lower limit: %+v", low)
		}
		if m := low.Members; m[0].User != "bob" && m[1].User != "bob" || !m[0].Refused || !m[1].Refused || m[2].Refused {
			t.Fatalf("members: %+v", m)
		}
		if same := readGroupEffect(t, e, usd(100_000)); same.Affected != 0 {
			t.Fatalf("the saved limits affect somebody: %+v", same)
		}
		// Bob has another amount, so the group decides nothing for him.
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 400), 200)
		if got := readGroupEffect(t, e, usd(50)); got.Affected != all-1 || got.Refused != 1 {
			t.Fatalf("personal limit: %+v", got)
		}
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[]}`, 200)

		// Without the limit of the group, the default for everyone applies, but not to the service account.
		limitsRequest(t, e, "PUT", limitsEveryone, "alice", "", monthly(0, 500), 200)
		if got := readGroupEffect(t, e, `[]`); got.Affected != all || got.Refused != 1 || got.Unlimited != 1 {
			t.Fatalf("removal: %+v", got)
		}
		// Whoever is refused already is not refused anew by a higher limit.
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", monthly(1, 50), 200)
		if got := readGroupEffect(t, e, usd(400)); got.Refused != 1 || got.NewlyRefused != 0 {
			t.Fatalf("raise: %+v", got)
		}
		daily := `[{"period":"monthly","currency":"USD","amount":400},{"period":"daily","currency":"USD","amount":400}]`
		if got := readGroupEffect(t, e, daily); got.Refused != 1 || got.NewlyRefused != 0 {
			t.Fatalf("another period: %+v", got)
		}
		// A shared limit that is used up refuses the whole group already.
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", monthly(2, 100_000), 200)
		pool := func(monthly int) {
			limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", fmt.Sprintf(`{"shared_pool_enabled":true,"shared_pool_monthly_micros":%d}`, monthly), 200)
		}
		pool(500)
		if got := readGroupEffect(t, e, usd(50)); got.Refused != 2 || got.NewlyRefused != 0 {
			t.Fatalf("full shared limit: %+v", got)
		}
		pool(100_000)
		if got := readGroupEffect(t, e, usd(50)); got.NewlyRefused != 2 {
			t.Fatalf("shared limit with room: %+v", got)
		}
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", monthly(3, 50), 200)
		// A preview saves nothing.
		if body := limitsRequest(t, e, "GET", limitsGroup+"eng", "alice", "", "", 200).Body.String(); !strings.Contains(body, `"revision": 4`) || !strings.Contains(body, `"amount": 50`) {
			t.Fatalf("saved limits: %s", body)
		}
		// While spending is paused, other limits change nothing now.
		limitsRequest(t, e, "PUT", limitsGroup+"eng/pause", "alice", "", `{"revision":4,"paused":true}`, 200)
		if got := readGroupEffect(t, e, usd(400)); got.Affected != 0 {
			t.Fatalf("paused: %+v", got)
		}
	})
}

func TestGroupLimitPreviewRefusals(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	path := limitsGroup + "eng/preview"
	ok := "?limits=" + url.QueryEscape(`[]`)
	limitsRequest(t, e, "GET", path+ok, "", "", "", 401)
	limitsRequest(t, e, "GET", path+ok, "bob", "", "", 403)
	limitsRequest(t, e, "GET", path+ok, "", "ka", "", 403)
	limitsRequest(t, e, "GET", limitsGroup+"nobody/preview"+ok, "alice", "", "", 404)
	limitsRequest(t, e, "GET", path, "alice", "", "", 400)
	for _, limits := range []string{`x`, `null`, `[{"period":"monthly","unlimited":true}]`, `[{"period":"monthly","currency":"ZZZ","amount":5}]`} {
		limitsRequest(t, e, "GET", path+"?limits="+url.QueryEscape(limits), "alice", "", "", 400)
	}
	if _, err := e.g.Access.SQLiteStore().DB().Exec(`INSERT INTO quota_settings(kind,target,value,revision) VALUES('everyone','everyone','{',1)`); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "GET", path+ok, "alice", "", "", 503)
}

func TestSharedLimitPreview(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const path = "/admin/api/budget-pools/eng"
		read := func(pool string) (out budgetPoolPreview) {
			t.Helper()
			if err := json.Unmarshal(limitsRequest(t, e, "GET", path+"/preview?pool="+url.QueryEscape(pool), "alice", "", "", 200).Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		limitsRequest(t, e, "PUT", limitsSettings, "alice", "", `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.125}}}`, 200)
		seedLimitSpend(t, e, "bob", time.Now(), 900)

		// A first limit, in the currency that was typed: 900 USD are 7200 CNY.
		if got := read(`{"shared_pool_enabled":true,"shared_pool_currency":"CNY","shared_pool_daily_micros":5000}`); !got.Blocks || got.DailyState != limitReached || got.SpentDailyMicros == nil || *got.SpentDailyMicros != 7200 {
			t.Fatalf("first limit: %+v", got)
		}
		if got := read(`{"shared_pool_enabled":true,"shared_pool_currency":"CNY","shared_pool_daily_micros":10000}`); got.Blocks || got.DailyState != limitOK {
			t.Fatalf("room: %+v", got)
		}
		if got := read(`{"shared_pool_enabled":false,"shared_pool_daily_micros":5}`); got.Blocks {
			t.Fatalf("turned off: %+v", got)
		}
		limitsRequest(t, e, "GET", path, "alice", "", "", 404)

		limitsRequest(t, e, "PUT", path, "alice", "", `{"shared_pool_enabled":true,"shared_pool_daily_micros":500,"shared_pool_monthly_micros":5000}`, 200)
		if got := read(`{"shared_pool_monthly_micros":600}`); got.Blocks || got.MonthlyState != limitReached {
			t.Fatalf("the day is used up already: %+v", got)
		}
		for query, want := range map[string]int{"": 400, "?pool=x": 400, "?pool=" + url.QueryEscape(`{"shared_pool_daily_micros":-1}`): 400, "?pool=" + url.QueryEscape(`{"shared_pool_currency":"EUR"}`): 400} {
			limitsRequest(t, e, "GET", path+"/preview"+query, "alice", "", "", want)
		}
		limitsRequest(t, e, "GET", path+"/preview?pool=%7B%7D", "", "", "", 401)
		limitsRequest(t, e, "GET", path+"/preview?pool=%7B%7D", "bob", "", "", 403)
	})
}

func TestSharedLimitRevision(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const path = "/admin/api/budget-pools/eng"
		put := func(body string, want int) (out access.GroupSharedPool) {
			t.Helper()
			w := limitsRequest(t, e, "PUT", path, "alice", "", body, want)
			if want == 409 {
				readActionable(t, w, 409, "conflict")
				events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
				if err != nil || len(events) != 0 {
					t.Fatalf("a refused write was recorded: %+v, %v", events, err)
				}
				return out
			}
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		put(`{"revision":7,"shared_pool_daily_micros":1}`, 409)
		limitsRequest(t, e, "GET", path, "alice", "", "", 404)

		first := put(`{"revision":0,"shared_pool_enabled":true,"shared_pool_daily_micros":100}`, 200)
		if first.Revision <= 0 || first.Revision >= 1<<53 {
			t.Fatalf("revision %d", first.Revision)
		}
		put(`{"revision":0,"shared_pool_daily_micros":200}`, 409)
		second := put(fmt.Sprintf(`{"revision":%d,"shared_pool_weekly_micros":300}`, first.Revision), 200)
		if second.Revision <= first.Revision || second.SharedPoolDailyMicros != 100 {
			t.Fatalf("second write: %+v after %+v", second, first)
		}
		stale := fmt.Sprintf(`{"revision":%d,"shared_pool_enabled":true,"shared_pool_daily_micros":1}`, first.Revision)
		put(stale, 409)
		limitsRequest(t, e, "GET", path+"/preview?pool="+url.QueryEscape(stale), "alice", "", "", 409)
		var listed struct {
			Pools []access.GroupSharedPool `json:"pools"`
		}
		readAsAdmin(t, e, "budget-pools", &listed)
		if len(listed.Pools) != 1 || listed.Pools[0].Revision != second.Revision || listed.Pools[0].SharedPoolDailyMicros != 100 {
			t.Fatalf("listed: %+v", listed.Pools)
		}

		// An API client that names no revision writes as before.
		if last := put(`{"shared_pool_daily_micros":400}`, 200); last.Revision <= second.Revision || last.SharedPoolWeeklyMicros != 300 {
			t.Fatalf("without a revision: %+v", last)
		}
	})
}

// Of several writes that start from the same revision, one is saved.
func TestSharedLimitRevisionRace(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		for _, group := range []string{"eng", "design"} {
			var expected int64
			if group == "design" {
				if err := e.g.Access.UpsertGroupSharedPool(t.Context(), access.GroupSharedPool{GroupID: group}); err != nil {
					t.Fatal(err)
				}
				saved, err := e.g.Access.GetGroupSharedPool(t.Context(), group)
				if err != nil {
					t.Fatal(err)
				}
				expected = saved.Revision
			}
			answers := make(chan error)
			for i := range 8 {
				go func() {
					answers <- e.g.Access.SaveGroupSharedPool(t.Context(), access.GroupSharedPool{GroupID: group, SharedPoolDailyMicros: int64(i + 1)}, &expected)
				}()
			}
			saved := 0
			for range 8 {
				if err := <-answers; err == nil {
					saved++
				} else if !errors.Is(err, access.ErrQuotaSettingsConflict) {
					t.Error(err)
				}
			}
			if saved != 1 {
				t.Errorf("%s: %d writes were saved", group, saved)
			}
		}
	})
}
