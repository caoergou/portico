package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

func serviceAccountIn(t *testing.T, e *env, name string, groups ...string) (id, key string) {
	t.Helper()
	ev := access.AuditEvent{Actor: "alice"}
	a, err := e.g.Access.SaveServiceAccount(t.Context(), "", access.ServiceAccountChange{Revision: new(uint64), Name: name, Owner: "alice", Groups: groups}, ev)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, key, err = e.g.Access.IssueServiceKey(t.Context(), a.ID, access.ServiceAccountChange{Revision: &a.Revision, Name: "runner"}, ev); err != nil {
		t.Fatal(err)
	}
	return a.ID, key
}

func disableServiceAccount(t *testing.T, e *env, id string) {
	t.Helper()
	a, err := e.g.Access.GetServiceAccount(t.Context(), id)
	if err == nil {
		_, err = e.g.Access.SetServiceAccountDisabled(t.Context(), id, &a.Revision, true, access.AuditEvent{Actor: "alice"})
	}
	if err != nil {
		t.Fatal(err)
	}
}

// engSharedAmounts is spent plus held of the shared monthly limit of eng, page by page.
func engSharedAmounts(t *testing.T, e *env) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	add := func(page string, spent, held *int64) {
		if spent == nil || held == nil {
			t.Fatalf("%s does not know the amount", page)
		}
		out[page] = *spent + *held
	}
	read := func(path, user string, v any) {
		if err := json.Unmarshal(limitsRequest(t, e, "GET", path, user, "", "", 200).Body.Bytes(), v); err != nil {
			t.Fatal(err)
		}
	}
	var pools struct{ Pools []adminBudgetPoolView }
	read("/admin/api/budget-pools", "alice", &pools)
	for _, p := range pools.Pools {
		if p.GroupID == "eng" {
			add("groups", p.SpentMonthlyMicros, p.HeldMonthlyMicros)
		}
	}
	var pool adminBudgetPoolView
	read("/admin/api/budget-pools/eng", "alice", &pool)
	add("group", pool.SpentMonthlyMicros, pool.HeldMonthlyMicros)
	var own struct{ Limits []portalSpendLimit }
	read(portalLimitsPath, "bob", &own)
	people, _ := listMembers(t, e)
	rows := map[string][]memberLimitRow{"members": people["bob"].Limits, "member": readPolicy(t, e, "bob", "").Shared}
	for _, l := range own.Limits {
		rows["own page"] = append(rows["own page"], memberLimitRow{portalSpendLimit: l})
	}
	for page, limits := range rows {
		for _, l := range limits {
			if l.Layer == "group_pool" && l.Period == quota.Monthly {
				add(page, l.Spent, l.Held)
			}
		}
	}
	if len(out) != 5 {
		t.Fatalf("pages with the shared limit: %v", out)
	}
	return out
}

func TestServiceAccountsCountInTheSharedLimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":1000}`)
		put(limitsEveryone, monthly(0, 1))
		put(limitsMember+"bob", monthly(0, 1_000_000))
		job, key := serviceAccountIn(t, e, "Job", "eng")
		other, _ := serviceAccountIn(t, e, "Other job", "eng", "design")
		old, _ := serviceAccountIn(t, e, "Old job", "eng")
		outside, _ := serviceAccountIn(t, e, "Outside", "design")
		disableServiceAccount(t, e, old)

		seedLimitSpend(t, e, "bob", now, 100)
		seedLimitSpend(t, e, job, now, 200)
		seedLimitSpend(t, e, old, now, 300)
		seedLimitSpend(t, e, old, now.AddDate(0, -1, 0), 5000)
		seedLimitSpend(t, e, outside, now, 7000)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "running", other, "USD", 150, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		for page, used := range engSharedAmounts(t, e) {
			if used != 750 {
				t.Errorf("%s shows %d, want 750", page, used)
			}
		}
		bob, err := e.g.Access.PrincipalFor("bob")
		if err != nil {
			t.Fatal(err)
		}
		account, err := e.g.Access.Authenticate(key)
		if err != nil {
			t.Fatal(err)
		}
		fits := func(p *access.Principal, amount int64) error {
			return e.g.withQuotaPolicy(t.Context(), p, func(tx access.QuotaTx, policy quotaPolicy) error {
				_, err := e.g.checkScopedKeyAndSharedPoolsTx(t.Context(), tx, &Call{RequestID: "next", Principal: p, Started: now}, "USD", func() (int64, error) { return amount, nil }, policy)
				return err
			})
		}
		for name, p := range map[string]*access.Principal{"a person": bob, "a service account": account} {
			if err := fits(p, 250); err != nil {
				t.Errorf("%s within the limit: %v", name, err)
			}
			if err := fits(p, 251); !errors.Is(err, access.ErrBudget) {
				t.Errorf("%s above the limit: %v", name, err)
			}
		}
		if policy, err := e.g.effectiveQuota(t.Context(), account); err != nil || len(policy.limits) != 0 {
			t.Errorf("the default for everyone covers a service account: %+v, %v", policy.limits, err)
		}
	})
}

// A cost in the currency of the limit counts as it is. Every other one is rounded
// up on its own, whoever adds them up.
func TestASharedLimitAddsEveryCurrency(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		record := func(n int, r meter.Row) {
			t.Helper()
			for range n {
				r.Time, r.User, r.RequestID = now, "bob", newID()
				r.Status, r.PriceSource = firstNonEmptyStr(r.Status, "ok"), firstNonEmptyStr(r.PriceSource, "rate_card")
				if err := e.g.Ledger.RecordDurable(r); err != nil {
					t.Fatal(err)
				}
			}
		}
		amount := func(v int64) *int64 { return &v }
		record(3, meter.Row{Currency: "USD", Microdollars: amount(1)}) // 7.14 in CNY each
		record(2, meter.Row{Currency: "USD", Microdollars: amount(14), NativeCurrency: "CNY", NativeCostMicros: 99, FXRateBps: 1400})
		record(1, meter.Row{Currency: "CNY", Microdollars: amount(50), NativeCurrency: "CNY", NativeCostMicros: 50, FXRateBps: 10000})
		record(1, meter.Row{Currency: "USD", Microdollars: amount(7000), QuotaExempt: true})
		record(1, meter.Row{Currency: "USD", Microdollars: amount(7000), PriceSource: "unknown"})
		sum := func(currency string, rates map[string]float64) (spent int64, err error) {
			err = e.g.quotaRepo().WithQuotaTx(t.Context(), func(tx access.QuotaTx) error {
				spent, _, err = quota.SumMembersWindowSpendAndHoldsInTx(t.Context(), tx, []string{"bob"}, "", now, now.Add(time.Hour), now, currency, rates)
				return err
			})
			return spent, err
		}
		rates := map[string]float64{"CNY": 0.14}
		if got, err := sum("CNY", rates); err != nil || got != 3*8+2*99+50 {
			t.Errorf("in CNY: %d, %v", got, err)
		}
		if got, err := sum("USD", rates); err != nil || got != 3+2*14+7 {
			t.Errorf("in USD: %d, %v", got, err)
		}
		if _, err := sum("USD", nil); !errors.Is(err, quota.ErrMissingExchangeRate) {
			t.Errorf("without a rate: %v", err)
		}
	})
}

// Model reservations use the request start for the billing window and the
// router clock for hold expiry. Keep both in the month of the fixture.
func sharedLimitRequestMonth(e *env) time.Time {
	now := midMonth(e)
	e.g.Bus.On(hooks.QuotaReserve, "test/request-start", 0, func(_ context.Context, v any) (any, error) {
		v.(*Call).Started = now
		return nil, nil
	})
	return now
}

// An account that cannot be placed makes the total unknown, never smaller.
func TestSharedLimitIsUnknownWithAnAccountThatCannotBePlaced(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := sharedLimitRequestMonth(e)
		postgresChannel(t, e, "http://127.0.0.1:1")
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":900000000}`, 200)
		id, _ := serviceAccountIn(t, e, "Job", "eng")
		exec := func(query string, args ...any) {
			t.Helper()
			if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, query), args...); err != nil {
				t.Fatal(err)
			}
		}
		check := func(when string, known bool) {
			t.Helper()
			err := e.g.checkBudget(t.Context(), &access.Principal{User: "bob", Groups: []string{"eng"}})
			people, _ := listMembers(t, e)
			state, page := people["bob"].LimitState, limitsResponse(e, "GET", "/admin/api/budget-pools", "alice", "", "").Code
			if known && (err != nil || state != limitOK || page != 200) || !known && (!errors.Is(err, errLedgerUnavailable) || state != limitUnknown || page != 503) {
				t.Errorf("%s: %v, state %s, groups %d", when, err, state, page)
			}
			if !known {
				readActionable(t, fixtureCall(e, "kb"), 503, "ledger_unavailable")
			}
		}
		check("readable", true)
		exec(`UPDATE principals SET groups_json='{' WHERE id=?`, id)
		check("unreadable groups", false)

		// Tollarch deletes no account, but a record can outlive one.
		exec(`DELETE FROM service_accounts WHERE id=?`, id)
		exec(`DELETE FROM principals WHERE id=?`, id)
		check("deleted, nothing spent", true)
		seedLimitSpend(t, e, id, now.AddDate(0, -1, 0), 100)
		check("deleted, spent last month", true)
		for _, status := range []string{"denied", "pending", "unknown", "ok"} {
			cost := int64(1)
			row := meter.Row{Time: now, User: id, RequestID: newID(), Microdollars: &cost, Currency: "USD", Status: status, PriceSource: "rate_card"}
			if status == "ok" {
				row.PriceSource = "unknown"
			}
			recordRequests(t, e, row)
		}
		check("deleted, only uncounted rows", true)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "lost", id, "USD", 1, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		check("deleted, live hold", false)
		exec(`UPDATE quota_reservations SET expires_at=created_at WHERE request_id='lost'`)
		check("deleted, expired hold", true)
		seedLimitSpend(t, e, id, now, 100)
		check("deleted, spent this month", false)
	})
}

// deletedServiceAccount is a service account whose record is gone from the database.
func deletedServiceAccount(t *testing.T, e *env) string {
	t.Helper()
	id, _ := serviceAccountIn(t, e, "Job", "eng")
	for _, table := range []string{"service_accounts", "principals"} {
		if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `DELETE FROM `+table+` WHERE id=?`), id); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// The log is the only place that tells an administrator which account it is.
func TestTheLogNamesTheAccountThatCannotBePlaced(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		var logs bytes.Buffer
		old := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
		t.Cleanup(func() { slog.SetDefault(old) })
		now := sharedLimitRequestMonth(e)
		postgresChannel(t, e, "http://127.0.0.1:1")
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":900000000}`, 200)
		id := deletedServiceAccount(t, e)
		seedLimitSpend(t, e, id, now, 100)
		for what, read := range map[string]func(){
			"a request":    func() { readActionable(t, fixtureCall(e, "kb"), 503, "ledger_unavailable") },
			"the groups":   func() { limitsRequest(t, e, "GET", "/admin/api/budget-pools", "alice", "", "", 503) },
			"the members":  func() { listMembers(t, e) },
			"the own page": func() { limitsRequest(t, e, "GET", portalLimitsPath, "bob", "", "", 503) },
		} {
			logs.Reset()
			read()
			if !strings.Contains(logs.String(), id) {
				t.Errorf("%s: the log does not name %s: %s", what, id, logs.String())
			}
		}
	})
}

// Limits with different periods are checked at once: from the earliest start of
// them all, and never earlier than one of them needs.
func TestUnplacedAccountsCountInEveryPeriod(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		noon := func(month time.Month, day int) time.Time { return time.Date(2026, month, day, 12, 0, 0, 0, time.UTC) }
		id := deletedServiceAccount(t, e)
		inMonthBeforeWeek, inWeekBeforeMonth := noon(12, 16), noon(7, 1)
		seedLimitSpend(t, e, id, noon(12, 5), 100)
		seedLimitSpend(t, e, id, noon(6, 30), 100)
		byDay := access.GroupSharedPool{GroupID: "eng", SharedPoolEnabled: true, SharedPoolDailyMicros: 1000}
		byWeek := access.GroupSharedPool{GroupID: "eng", SharedPoolEnabled: true, SharedPoolWeeklyMicros: 1000}
		byMonth := access.GroupSharedPool{GroupID: "design", SharedPoolEnabled: true, SharedPoolMonthlyMicros: 1000}
		for _, tc := range []struct {
			name  string
			at    time.Time
			pools []access.GroupSharedPool
			known bool
		}{
			{"month and week, spent before the week", inMonthBeforeWeek, []access.GroupSharedPool{byWeek, byMonth}, false},
			{"the same in the other order", inMonthBeforeWeek, []access.GroupSharedPool{byMonth, byWeek}, false},
			{"only the week", inMonthBeforeWeek, []access.GroupSharedPool{byWeek}, true},
			{"only the day", inMonthBeforeWeek, []access.GroupSharedPool{byDay}, true},
			{"month and week, spent before the month", inWeekBeforeMonth, []access.GroupSharedPool{byWeek, byMonth}, false},
			{"that in the other order", inWeekBeforeMonth, []access.GroupSharedPool{byMonth, byWeek}, false},
			{"only the month", inWeekBeforeMonth, []access.GroupSharedPool{byMonth}, true},
			{"only that day", inWeekBeforeMonth, []access.GroupSharedPool{byDay}, true},
		} {
			err := e.g.quotaRepo().WithQuotaRead(t.Context(), func(tx access.QuotaTx) error {
				return quota.CheckSharedAccounts(t.Context(), tx, tc.pools, quota.Calendar{Location: time.UTC}, tc.at, tc.at)
			})
			if (err == nil) != tc.known {
				t.Errorf("%s: %v", tc.name, err)
			}
		}
	})
}

// Two accounts at the edge of a shared limit cannot both pass.
func TestServiceAccountsHoldTheSharedLimitUnderConcurrency(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		_, one := serviceAccountIn(t, e, "One", "eng")
		_, two := serviceAccountIn(t, e, "Two", "eng")
		admitOneMore(t, e, []string{one, two, "kb"}, func(micros int64) {
			limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", fmt.Sprintf(`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":%d}`, micros), 200)
		})
	})
}

func TestTwoGatewaysShareOnePostgresLimit(t *testing.T) {
	dsn := postgresTestDSN(t)
	first, second := postgresFixture(t, dsn), postgresFixture(t, dsn)
	_, job := serviceAccountIn(t, first, "Runner", "eng")
	admitOneMore(t, first, []string{job, "kb"}, func(micros int64) {
		limitsRequest(t, first, "PUT", "/admin/api/budget-pools/eng", "alice", "", fmt.Sprintf(`{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":%d}`, micros), 200)
		if err := second.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
	}, second)
}

// admitOneMore starts one request, sets the limit to exactly two of them and
// sends more at the same time, with the keys in turn. One of them may pass.
func admitOneMore(t *testing.T, e *env, keys []string, limit func(micros int64), replicas ...*env) {
	t.Helper()
	var hits atomic.Int32
	release := make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		<-release
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","object":"chat.completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":10,"completion_tokens":10}}`)
	}))
	defer up.Close()
	defer answer()
	postgresChannel(t, e, up.URL)
	limit(1_000_000)
	done := make(chan int, 1)
	go func() { done <- parallelCall(e, keys[0]) }()
	var one int64
	for deadline := time.Now().Add(10 * time.Second); one == 0; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("no hold")
		}
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COALESCE(SUM(amount),0) FROM quota_reservations`).Scan(&one); err != nil {
			t.Fatal(err)
		}
	}
	limit(2 * one)
	const calls = 12
	codes := make(chan int, calls)
	var wg sync.WaitGroup
	gateways := append([]*env{e}, replicas...)
	for i := range calls {
		gateway := gateways[i%len(gateways)]
		wg.Add(1)
		go func() { defer wg.Done(); codes <- parallelCall(gateway, keys[i%len(keys)]) }()
	}
	for refused := range calls - 1 {
		select {
		case code := <-codes:
			if code != 402 {
				t.Fatalf("status %d", code)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("only %d of %d refused", refused, calls-1)
		}
	}
	answer()
	wg.Wait()
	if code := <-codes; code != 200 || <-done != 200 || hits.Load() != 2 {
		t.Fatalf("admitted %d calls, last status %d", hits.Load(), code)
	}
}

func TestCheckBudgetFollowsTheRouterMonth(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := midMonth(e)
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 100), 200)
		seedLimitSpend(t, e, "bob", now, 100)
		p := &access.Principal{User: "bob", Groups: []string{"eng"}}
		if err := e.g.checkBudget(t.Context(), p); !errors.Is(err, access.ErrBudget) {
			t.Errorf("at the cap: got %v, want budget refusal", err)
		}
		e.g.SetRouterClock(func() time.Time { return now.AddDate(0, 1, 0) })
		if err := e.g.checkBudget(t.Context(), p); err != nil {
			t.Errorf("next month: got %v, want room to spend", err)
		}
	})
}
