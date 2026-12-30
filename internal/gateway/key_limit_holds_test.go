package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

func cappedKey(t *testing.T, e *env, user, name string, micros int64) (plain string, p *access.Principal) {
	t.Helper()
	plain, _, err := e.g.Access.CreateScopedKey(t.Context(), user, name, access.ScopedKeyOptions{SubBudgetMicros: &micros, SubBudgetCurrency: "USD"})
	if err == nil {
		p, err = e.g.Access.Authenticate(plain)
	}
	if err != nil {
		t.Fatal(err)
	}
	return plain, p
}

// The limit of a key counts what this key spent and holds, not what the member
// does with another key or in the browser.
func TestKeyLimitCountsItsOwnHolds(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		now := time.Now() // the limit of a key has no period that could end now
		plain, key := cappedKey(t, e, "bob", "capped", 1000)
		_, other := cappedKey(t, e, "bob", "other", 5000)
		held := func(id string, amount int64, record *meter.AttemptIntent) (row string) {
			t.Helper()
			if err := quota.Reserve(t.Context(), e.g.quotaRepo(), id, "bob", "USD", amount, now, time.UTC, nil); err != nil {
				t.Fatal(err)
			}
			if record != nil {
				record.RequestID, record.UserID, record.Capability, record.CreatedAt = id, "bob", "model:managed/echo", now
				var err error
				if row, err = e.g.Ledger.BeginAttempt(t.Context(), *record); err != nil {
					t.Fatal(err)
				}
			}
			return row
		}
		check := func(when string, want int64) {
			t.Helper()
			fits := func(amount int64) error {
				return e.g.withQuotaPolicy(t.Context(), key, func(tx access.QuotaTx, policy quotaPolicy) error {
					_, err := e.g.checkScopedKeyAndSharedPoolsTx(t.Context(), tx, &Call{RequestID: "next", Principal: key, Started: now}, "USD", func() (int64, error) { return amount, nil }, policy)
					return err
				})
			}
			if err := fits(1000 - want); err != nil {
				t.Errorf("%s: refused within the limit: %v", when, err)
			}
			if err := fits(1001 - want); !errors.Is(err, access.ErrBudget) {
				t.Errorf("%s: above the limit: %v", when, err)
			}
			var page struct{ Limits []portalSpendLimit }
			if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, "", plain, "", 200).Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			if len(page.Limits) != 1 || page.Limits[0].Layer != "key" || page.Limits[0].Held == nil || *page.Limits[0].Held != want || *page.Limits[0].Remaining != 1000-want {
				t.Errorf("%s: the page shows %+v, want %d held", when, page.Limits, want)
			}
		}
		check("nothing held", 0)
		row := held("other-running", 900, &meter.AttemptIntent{KeyID: other.KeyID, KeyName: other.KeyName})
		held("without-a-key", 800, &meter.AttemptIntent{})
		// Leave a real browser trial in flight while checking a different key.
		started, release := make(chan struct{}), make(chan struct{})
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(started)
			<-release
			poolReply(chatAPI)(w, r)
		}))
		defer up.Close()
		postgresChannel(t, e, up.URL)
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 1000000), 200)
		done := make(chan *httptest.ResponseRecorder, 1)
		go func() { done <- limitsResponse(e, "POST", "/portal/api/try/chat/completions", "bob", "", pgChat) }()
		select {
		case <-started:
			defer func() {
				close(release)
				if w := <-done; w.Code != 200 {
					t.Errorf("trial: %s", w.Body)
				}
			}()
		case w := <-done:
			t.Fatalf("trial: %d %s", w.Code, w.Body)
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("no trial")
		}
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":1,"limits":[]}`, 200)
		check("another key and the browser hold", 0)
		if err := e.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: row, Status: "unknown", CostPending: true, SettledAt: now}); err != nil {
			t.Fatal(err)
		}
		check("the cost of the other key is not confirmed", 0)
		row = held("own", 100, &meter.AttemptIntent{KeyID: key.KeyID, KeyName: key.KeyName})
		check("this key holds", 100)
		if err := e.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: row, Status: "unknown", CostPending: true, SettledAt: now}); err != nil {
			t.Fatal(err)
		}
		check("the cost of this key is not confirmed", 100)

		// Nothing names the key of these, so they count for every key of the member.
		held("about to be sent", 20, nil)
		check("no record yet", 120)
		held("from an earlier version", 3, &meter.AttemptIntent{KeyName: "capped"})
		check("a record that has only a name", 123)
	})
}

// Two requests of one key at the edge of its limit cannot both pass.
func TestKeyLimitHoldsUnderConcurrency(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		plain, key := cappedKey(t, e, "bob", "capped", 1)
		admitOneMore(t, e, []string{plain}, func(micros int64) {
			if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, `UPDATE api_keys SET sub_budget_micros=? WHERE id=?`), micros, key.KeyID); err != nil {
				t.Fatal(err)
			}
		})
	})
}

func TestBudgetWithoutLedger(t *testing.T) {
	demo := setup(t)
	if err := demo.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*env{demo, limitsFixture(t)} {
		e.g.Ledger = meter.New()
		p := &access.Principal{User: "bob"}
		if err := e.g.checkBudget(t.Context(), p); err != nil {
			t.Errorf("unlimited: %v", err)
		}
		p.KeyID, p.KeySubBudgetMicros = "key", new(int64)
		if err := e.g.checkBudget(t.Context(), p); !errors.Is(err, errLedgerUnavailable) {
			t.Errorf("key: %v", err)
		}
	}
}

func TestCallLimitsReadWhileWriting(t *testing.T) {
	e := postgresFixture(t, postgresTestDSN(t))
	err := e.g.quotaRepo().WithQuotaTx(t.Context(), func(access.QuotaTx) error {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		return e.g.withCallLimits(ctx, &access.Principal{User: "bob", Groups: []string{"eng"}}, func(access.QuotaTx, callLimits) error { return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
}
