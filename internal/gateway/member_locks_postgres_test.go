package gateway

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

var errUndo = errors.New("undo")

// lockReplicas opens two gateways on one database. Shared amounts apply to eng,
// with bob and gina, and later to design, with carol and fred.
func lockReplicas(t *testing.T) (a, b *env) {
	t.Helper()
	dsn := postgresTestDSN(t)
	a, b = postgresFixture(t, dsn), postgresFixture(t, dsn)
	for group, members := range map[string][]string{"eng": {"bob", "gina"}, "design": {"carol", "fred"}} {
		if err := a.g.Access.SetGroupMembersBatch(t.Context(), group, members); err != nil {
			t.Fatal(err)
		}
	}
	return a, b
}

func setShared(t *testing.T, e *env, group string, micros int64) {
	t.Helper()
	if err := e.g.Access.UpsertGroupSharedPool(t.Context(), access.GroupSharedPool{GroupID: group, SharedPoolEnabled: true, SharedPoolMonthlyMicros: micros}); err != nil {
		t.Fatal(err)
	}
}

func person(t *testing.T, e *env, user string) *access.Principal {
	t.Helper()
	p, err := e.g.Access.PrincipalFor(user)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// take reserves amount for p as a model call does. inside runs before the commit.
func take(ctx context.Context, e *env, p *access.Principal, amount int64, inside func() error) error {
	return takeAs(ctx, e, newID(), p, amount, inside)
}

func takeAs(ctx context.Context, e *env, id string, p *access.Principal, amount int64, inside func() error) error {
	now := time.Now().UTC()
	return e.g.withReservationPolicy(ctx, p, func(ctx context.Context, tx access.QuotaTx, policy quotaPolicy) error {
		bound := func() (int64, error) { return amount, nil }
		if _, err := e.g.checkScopedKeyAndSharedPoolsTx(ctx, tx, &Call{RequestID: id, Principal: p, Started: now}, "USD", bound, policy); err != nil {
			return err
		}
		if err := quota.ReserveInTx(ctx, tx, id, p.User, "USD", amount, now, now, policy.calendar, policy.limits, policy.rates); err != nil {
			return err
		}
		if inside == nil {
			return nil
		}
		return inside()
	})
}

// keepOpen runs a transaction up to its callback and leaves it there. end lets the
// callback return result and waits for the transaction.
func keepOpen(t *testing.T, run func(inside func() error) error) (end func(result error)) {
	t.Helper()
	reached, result, done := make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		done <- run(func() error { close(reached); return <-result })
	}()
	select {
	case <-reached:
	case err := <-done:
		t.Fatalf("the transaction ended early: %v", err)
	case <-time.After(20 * time.Second):
		t.Fatal("the transaction did not start")
	}
	var once sync.Once
	end = func(want error) {
		once.Do(func() {
			result <- want
			if err := <-done; !errors.Is(err, want) {
				t.Errorf("the open transaction ended with %v, want %v", err, want)
			}
		})
	}
	t.Cleanup(func() { end(errUndo) })
	return end
}

// waiting starts op and returns once PostgreSQL reports that it waits for an
// advisory lock. It fails when op ends instead.
func waiting(t *testing.T, e *env, op func() error) <-chan error {
	t.Helper()
	return waitingFor(t, e, "advisory", op)
}

// waitingFor is waiting for any kind of lock: transactionid is the row of a
// transaction that is still open.
func waitingFor(t *testing.T, e *env, lock string, op func() error) <-chan error {
	t.Helper()
	waiters := func() (n int) {
		t.Helper()
		if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = ?`, lock).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := waiters()
	done := make(chan error, 1)
	go func() { done <- op() }()
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatalf("did not wait: %v", err)
		default:
		}
		if waiters() > before {
			return done
		}
	}
	t.Fatal("neither waits nor ends")
	return nil
}

// ends fails when op cannot end while the transactions of the test stay open.
func ends(t *testing.T, op func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- op() }()
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("waits for an open transaction")
		return nil
	}
}

// useKey sends a key and fails when its last use was not recorded.
func useKey(e *env, plain string) error {
	p, err := e.g.Access.Authenticate(plain)
	if err != nil {
		return err
	}
	if err := e.g.Access.FlushKeyUse(context.Background()); err != nil {
		return err
	}
	var recorded bool
	err = e.g.Access.SQLiteStore().DB().QueryRow(`SELECT last_used_at IS NOT NULL FROM api_keys WHERE id = ?`, p.KeyID).Scan(&recorded)
	if err == nil && !recorded {
		err = errors.New("the use of the key was not recorded")
	}
	return err
}

func beginFor(t *testing.T, e *env, user string) string {
	t.Helper()
	id, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: newID(), UserID: user, Capability: "model:managed/sized", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func settle(e *env, id string, micros int64) error {
	return e.g.Ledger.SettleAttempt(context.Background(), meter.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &micros, PriceSource: "rate_card"})
}

// While one transaction stays open, every other write either ends or waits. What
// has nothing to do with the member, or with the shared amount, must end. A write
// that was not moved to member locks must wait for all of them.
func TestPostgresWhichWritesWaitForEachOther(t *testing.T) {
	a, b := lockReplicas(t)
	ctx := t.Context()
	setShared(t, a, "eng", 1_000_000)
	store := a.g.Access.SQLiteStore()
	open := map[string]func(inside func() error) error{
		"reserve bob": func(inside func() error) error { return take(ctx, a, person(t, a, "bob"), 1, inside) },
		"settle bob": func(inside func() error) error {
			return store.WithAttemptTx(ctx, beginFor(t, a, "bob"), func(context.Context, *sql.Tx) error { return inside() })
		},
		"record a start": func(inside func() error) error {
			return store.WithUnorderedTx(ctx, func(context.Context, *sql.Tx) error { return inside() })
		},
		"change a setting": func(inside func() error) error {
			return store.WithTx(ctx, func(*sql.Tx) error { return inside() })
		},
	}
	reserve := func(user string) func() error {
		return func() error { _, err := reserveDirect(b, user, reserveCandidate(b, "USD"), sizedBody(nil)); return err }
	}
	settled := func(user string) func() error {
		id := beginFor(t, b, user)
		return func() error { return settle(b, id, 1) }
	}
	control := []string{"reserve bob", "settle bob", "record a start", "change a setting"}
	only := control[3:]
	revision := 0
	for _, op := range []struct {
		name    string
		prepare func() func() error
		waits   []string
	}{
		{"reserve the same member", func() func() error { return reserve("bob") }, []string{"reserve bob", "settle bob", "change a setting"}},
		{"reserve in the same shared amount", func() func() error { return reserve("gina") }, []string{"reserve bob", "settle bob", "change a setting"}},
		{"reserve somebody else", func() func() error { return reserve("fred") }, only},
		{"settle the same member", func() func() error { return settled("bob") }, []string{"reserve bob", "settle bob", "change a setting"}},
		{"settle in the same shared amount", func() func() error { return settled("gina") }, []string{"reserve bob", "change a setting"}},
		{"settle somebody else", func() func() error { return settled("fred") }, only},
		{"record a start of the same member", func() func() error {
			return func() error {
				_, err := b.g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{RequestID: newID(), UserID: "bob", CreatedAt: time.Now()})
				return err
			}
		}, only},
		{"use a key of the same member", func() func() error {
			key, _, err := a.g.Access.CreateKey("bob", "used") // never used before
			if err != nil {
				t.Fatal(err)
			}
			return func() error { return useKey(b, key) }
		}, only},

		{"change the members of a group", func() func() error {
			return func() error { return b.g.Access.SetGroupMembersBatch(ctx, "frugal", []string{"dan"}) }
		}, control},
		{"change a shared amount", func() func() error {
			return func() error {
				return b.g.Access.UpsertGroupSharedPool(ctx, access.GroupSharedPool{GroupID: "frugal", SharedPoolMonthlyMicros: 1})
			}
		}, control},
		{"change a limit", func() func() error {
			return func() error {
				w := limitsResponse(b, "PUT", limitsMember+"dan", "alice", "", monthly(revision, 5))
				if revision++; w.Code != 200 {
					return errors.New(w.Body.String())
				}
				return nil
			}
		}, control},
		{"revoke a key", func() func() error {
			return func() error { _, err := b.g.Access.RevokeKey("dan", "none"); return err }
		}, control},
		{"record a finished request", func() func() error {
			return func() error {
				return b.g.Ledger.RecordDurable(meter.Row{Time: time.Now(), User: "dan", RequestID: newID(), Status: "ok"})
			}
		}, control},
		{"remove old records", func() func() error {
			return func() error { _, err := b.g.Ledger.PruneLedgerEvents(ctx, 365, time.Now()); return err }
		}, control},
		{"settle through the store", func() func() error {
			id, one := beginFor(t, b, "dan"), int64(1)
			return func() error {
				return b.g.Access.SQLiteStore().SettleAttempt(ctx, access.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &one, PriceSource: "rate_card"})
			}
		}, control},
		{"renew a hold", func() func() error {
			return func() error {
				return b.g.quotaRepo().WithQuotaTx(ctx, func(tx access.QuotaTx) error { return quota.RenewHoldInTx(ctx, tx, "none", time.Now()) })
			}
		}, control},
		{"release a hold", func() func() error {
			return func() error { return quota.Release(ctx, b.g.quotaRepo(), "none") }
		}, control},
		{"write an audit record", func() func() error {
			return func() error {
				_, err := b.g.Access.SQLiteStore().InsertAuditEvent(ctx, access.AuditEvent{Actor: "alice", Action: "test"})
				return err
			}
		}, control},
	} {
		for _, first := range control {
			t.Run(op.name+" during "+first, func(t *testing.T) {
				run := op.prepare()
				end := keepOpen(t, open[first])
				if !slices.Contains(op.waits, first) {
					if err := ends(t, run); err != nil {
						t.Fatal(err)
					}
					return
				}
				done := waiting(t, a, run)
				end(errUndo)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A whole request, from its key to its settlement, needs nothing that the open
// reservation of somebody else has, in the same process either.
func TestPostgresRequestEndsBesideAnOpenReservation(t *testing.T) {
	a, _ := lockReplicas(t)
	up := httptest.NewServer(poolReply(chatAPI))
	t.Cleanup(up.Close)
	postgresChannel(t, a, up.URL)
	limitsRequest(t, a, "PUT", limitsGroup+"eng", "alice", "", monthly(0, 1_000_000), 200)
	plain, _, err := a.g.Access.CreateKey("gina", "used")
	if err != nil {
		t.Fatal(err)
	}
	keepOpen(t, func(inside func() error) error { return take(t.Context(), a, person(t, a, "bob"), 1, inside) })
	if err := ends(t, func() error {
		if w := limitsResponse(a, "POST", "/v1/chat/completions", "", plain, pgChat); w.Code != 200 {
			return fmt.Errorf("%d %s", w.Code, w.Body)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var settled int
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM ledger_events WHERE user_id = 'gina' AND status = 'ok' AND microdollars > 0`).Scan(&settled); err != nil || settled != 1 {
		t.Errorf("%d settled requests, %v", settled, err)
	}
}

// The use of one key is recorded while that of another waits in the same process.
func TestPostgresUsesOfTwoKeysDoNotQueue(t *testing.T) {
	a, _ := lockReplicas(t)
	var keys, ids []string
	for _, user := range []string{"bob", "gina"} {
		plain, key, err := a.g.Access.CreateKey(user, "used")
		if err != nil {
			t.Fatal(err)
		}
		keys, ids = append(keys, plain), append(ids, key.ID)
	}
	db := a.g.Access.SQLiteStore().DB()
	row, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer row.Rollback()
	if _, err := row.Exec(`UPDATE api_keys SET last_used_ua = 'x' WHERE id = ?`, ids[0]); err != nil {
		t.Fatal(err)
	}
	first := waitingFor(t, a, "transactionid", func() error { return useKey(a, keys[0]) })
	if err := ends(t, func() error { return useKey(a, keys[1]) }); err != nil {
		t.Fatal(err)
	}
	if err := row.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
}

// The first request takes all the room and has not committed yet. The second one
// waits for it, on another replica, and is then refused.
func TestPostgresSecondRequestSeesWhatTheFirstTook(t *testing.T) {
	const room = 1000
	caller := func(user string) func(*testing.T, *env) *access.Principal {
		return func(t *testing.T, e *env) *access.Principal { return person(t, e, user) }
	}
	var plain string // of the key or service account of the running case
	withKey := func(t *testing.T, e *env) *access.Principal {
		p, err := e.g.Access.Authenticate(plain)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, a, b *env)
		first func(*testing.T, *env) *access.Principal
		then  []func(*testing.T, *env) *access.Principal
	}{
		{"one member", func(t *testing.T, a, _ *env) {
			limitsRequest(t, a, "PUT", limitsMember+"bob", "alice", "", monthly(0, room), 200)
		}, caller("bob"), []func(*testing.T, *env) *access.Principal{caller("bob")}},
		{"one key", func(t *testing.T, a, _ *env) { plain, _ = cappedKey(t, a, "bob", "capped", room) },
			withKey, []func(*testing.T, *env) *access.Principal{withKey}},
		{"one shared amount", func(t *testing.T, a, _ *env) { setShared(t, a, "eng", room) },
			caller("bob"), []func(*testing.T, *env) *access.Principal{caller("gina")}},
		{"a service account in the group", func(t *testing.T, a, _ *env) {
			setShared(t, a, "eng", room)
			_, plain = serviceAccountIn(t, a, "Job", "eng")
		}, withKey, []func(*testing.T, *env) *access.Principal{caller("gina")}},
		{"overlapping groups", func(t *testing.T, a, _ *env) {
			for group, members := range map[string][]string{"eng": {"bob", "hal"}, "design": {"fred", "hal"}} {
				if err := a.g.Access.SetGroupMembersBatch(t.Context(), group, members); err != nil {
					t.Fatal(err)
				}
				setShared(t, a, group, room)
			}
		}, caller("hal"), []func(*testing.T, *env) *access.Principal{caller("bob"), caller("fred")}},
		{"billing assignment leaves another group independent", func(t *testing.T, a, _ *env) {
			setShared(t, a, "eng", room)
			if err := a.g.Access.SetPrimaryBillingGroup(t.Context(), "fred", "eng"); err != nil {
				t.Fatal(err)
			}
		}, caller("fred"), []func(*testing.T, *env) *access.Principal{caller("gina")}},
		// Only the second replica was started with erin in the group.
		{"replicas with other configuration files", func(t *testing.T, a, b *env) {
			setShared(t, a, "eng", room)
			a.g.Cfg.Users["erin"] = config.User{Groups: []string{"design"}}
			b.g.Cfg.Users["erin"] = config.User{Groups: []string{"eng"}}
		}, caller("erin"), []func(*testing.T, *env) *access.Principal{caller("gina")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := lockReplicas(t)
			tc.setup(t, a, b)
			first := tc.first(t, a)
			end := keepOpen(t, func(inside func() error) error { return take(t.Context(), a, first, room, inside) })
			if tc.name == "billing assignment leaves another group independent" {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				err := take(ctx, b, tc.then[0](t, b), 1, nil)
				cancel()
				end(nil)
				if err != nil {
					t.Fatalf("billing assignment consumed another group's limit: %v", err)
				}
				return
			}

			var second []<-chan error
			for _, who := range tc.then {
				p := who(t, b)
				second = append(second, waiting(t, b, func() error { return take(t.Context(), b, p, 1, nil) }))
			}
			end(nil)
			for _, done := range second {
				if err := <-done; !errors.Is(err, access.ErrBudget) {
					t.Errorf("the second request got %v, want a refusal", err)
				}
			}
		})
	}
}

// Two members send the same request ID. The second one has looked for a hold and
// found none, because that of the first is not committed.
func TestPostgresHoldIsNotTakenOver(t *testing.T) {
	a, b := lockReplicas(t)
	bob, fred := person(t, a, "bob"), person(t, b, "fred")
	end := keepOpen(t, func(inside func() error) error { return takeAs(t.Context(), a, "same", bob, 7, inside) })
	second := waitingFor(t, b, "transactionid", func() error { return takeAs(t.Context(), b, "same", fred, 9999, nil) })
	end(nil)
	if err := <-second; err == nil || err.Error() != "reservation owner changed" {
		t.Errorf("the second member got %v", err)
	}
	var user string
	var amount int64
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT user_id, amount FROM quota_reservations WHERE request_id = 'same'`).Scan(&user, &amount); err != nil || user != "bob" || amount != 7 {
		t.Errorf("the hold is %d of %s, %v", amount, user, err)
	}
}

// Two replicas settle one attempt. One of them charges it.
func TestPostgresAttemptIsSettledOnce(t *testing.T) {
	a, b := lockReplicas(t)
	db := a.g.Access.SQLiteStore().DB()
	if err := takeAs(t.Context(), a, "once", person(t, a, "bob"), 50, nil); err != nil {
		t.Fatal(err)
	}
	id, err := a.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: "once", UserID: "bob", Capability: "model:managed/sized", CreatedAt: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	end := keepOpen(t, func(inside func() error) error {
		return a.g.Access.SQLiteStore().WithAttemptTx(t.Context(), id, func(context.Context, *sql.Tx) error { return inside() })
	})
	first := waiting(t, a, func() error { return settle(a, id, 30) })
	second := waiting(t, a, func() error { return settle(b, id, 40) })
	end(errUndo)
	results := []error{<-first, <-second}
	if !slices.Contains(results, nil) || !errors.Is(errors.Join(results...), meter.ErrAttemptAlreadySettled) {
		t.Errorf("settlements: %v", results)
	}
	var spent, charged, charges, holds int64
	if err := db.QueryRow(`SELECT (SELECT microdollars FROM ledger_events WHERE id = $1), (SELECT SUM(settled_micros) FROM usage_window_rollups WHERE scope_id = 'bob'),
		(SELECT SUM(request_count) FROM usage_window_rollups WHERE scope_id = 'bob'), (SELECT COUNT(*) FROM quota_reservations)`, id).Scan(&spent, &charged, &charges, &holds); err != nil {
		t.Fatal(err)
	}
	if spent != charged || charges != 1 || holds != 0 {
		t.Errorf("the row says %d, the total %d of %d charges, %d holds are left", spent, charged, charges, holds)
	}
	if err := settle(b, "none", 1); !errors.Is(err, meter.ErrAttemptNotFound) {
		t.Errorf("an attempt that does not exist: %v", err)
	}
}

// The groups of gina cannot be read, so the shared amount is unknown. Only a model
// that no limit covers goes out.
func TestUnreadableGroupsRefuseOnlyLimitedModels(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if err := e.g.Access.SetGroupMembersBatch(t.Context(), "eng", []string{"bob", "gina"}); err != nil {
			t.Fatal(err)
		}
		setShared(t, e, "eng", 1_000_000)
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`UPDATE principals SET groups_json = '{' WHERE id = 'gina'`); err != nil {
			t.Fatal(err)
		}
		reserve := func() error {
			_, err := reserveDirect(e, "bob", reserveCandidate(e, "USD"), sizedBody(nil))
			return err
		}
		if err := reserve(); !errors.Is(err, errLedgerUnavailable) {
			t.Errorf("a limited model: %v", err)
		}
		if _, err := e.g.Access.SQLiteStore().UpdateSetting(t.Context(), quotaModel, "managed/sized", func(int64, func(any) error) (int64, any, access.AuditEvent, error) {
			return 0, true, access.AuditEvent{Actor: "alice", Action: "model.exempt", TargetKind: quotaModel, TargetID: "managed/sized"}, nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := reserve(); err != nil {
			t.Errorf("an exempt model: %v", err)
		}
	})
}

// Two service accounts are deleted while each sends a request. Nobody lists them as
// members any more, so the second one must wait for the first by the store lock.
func TestPostgresDeletedAccountsSeeEachOther(t *testing.T) {
	a, b := lockReplicas(t)
	setShared(t, a, "eng", 1000)
	var accounts []*access.Principal
	for _, name := range []string{"One", "Two"} {
		id, key := serviceAccountIn(t, a, name, "eng")
		p, err := a.g.Access.Authenticate(key)
		if err != nil {
			t.Fatal(err)
		}
		accounts = append(accounts, p)
		for _, table := range []string{"service_accounts", "principals"} {
			if _, err := a.g.Access.SQLiteStore().DB().Exec(`DELETE FROM `+table+` WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	end := keepOpen(t, func(inside func() error) error { return take(t.Context(), a, accounts[0], 1000, inside) })
	second := waiting(t, b, func() error { return take(t.Context(), b, accounts[1], 1000, nil) })
	end(nil)
	if err := <-second; !errors.Is(err, errLedgerUnavailable) {
		t.Errorf("the second account got %v, want a refusal", err)
	}
}

func seedExpired(t *testing.T, e *env, users ...string) {
	t.Helper()
	for _, user := range users {
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`INSERT INTO quota_reservations(request_id,user_id,currency,amount,created_at,expires_at) VALUES(?,?,'USD',1,?,?)`,
			"old-"+newID(), user, hold.Timestamp(time.Now().Add(-48*time.Hour)), hold.Timestamp(time.Now().Add(-24*time.Hour))); err != nil {
			t.Error(err)
		}
		if _, err := e.g.Access.SQLiteStore().DB().Exec(`INSERT INTO quota_released(request_id,user_id,released_at) VALUES(?,?,?)`,
			"old-"+newID(), user, hold.Timestamp(time.Now().Add(-72*time.Hour))); err != nil {
			t.Error(err)
		}
	}
}

// Every reservation and settlement removes what is over. Two of them must not wait
// for the same rows, or they could wait for each other.
func TestPostgresCleanupStaysWithTheMember(t *testing.T) {
	a, b := lockReplicas(t)
	limitsRequest(t, a, "PUT", limitsMember+"fred", "alice", "", monthly(0, 1_000_000), 200)
	left := func(user string) (n int) {
		t.Helper()
		if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT (SELECT COUNT(*) FROM quota_reservations WHERE user_id = $1 AND request_id LIKE 'old-%')
			+ (SELECT COUNT(*) FROM quota_released WHERE user_id = $1)`, user).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	seedExpired(t, a, "bob", "fred")
	attempt := beginFor(t, a, "fred")
	end := keepOpen(t, func(inside func() error) error { return take(t.Context(), a, person(t, a, "bob"), 1, inside) })
	if err := ends(t, func() error { return take(t.Context(), b, person(t, b, "fred"), 1, nil) }); err != nil {
		t.Fatal(err)
	}
	if n := left("fred"); n != 0 {
		t.Errorf("a reservation left %d of its own old rows", n)
	}
	seedExpired(t, a, "fred")
	if err := ends(t, func() error { return settle(b, attempt, 1) }); err != nil {
		t.Fatal(err)
	}
	if n := left("fred"); n != 1 {
		t.Errorf("after a settlement %d old rows are left, want only the release", n)
	}
	if n := left("bob"); n != 2 {
		t.Errorf("others removed old rows of bob: %d left", n)
	}
	end(nil)
	if n := left("bob"); n != 0 {
		t.Errorf("%d old rows of bob are left", n)
	}
}

// A write inside a reservation would wait for the lock that the reservation holds.
func TestReservationRefusesOtherWrites(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		if err := e.g.Access.SetGroupMembersBatch(t.Context(), "eng", []string{"bob", "gina"}); err != nil {
			t.Fatal(err)
		}
		setShared(t, e, "eng", 1000)
		attempt := beginFor(t, e, "bob")
		store := e.g.Access.SQLiteStore()
		repo, bob, gina := e.g.quotaRepo(), person(t, e, "bob"), person(t, e, "gina")
		nothing := func(context.Context, access.QuotaTx) error { return nil }
		refused := func(outer string, writes map[string]func() error) {
			t.Helper()
			for name, write := range writes {
				if err := ends(t, write); err == nil {
					t.Errorf("%s was written inside %s", name, outer)
				}
			}
		}
		transactions := func(outer string) func(context.Context, *sql.Tx) error {
			return func(ctx context.Context, _ *sql.Tx) error {
				refused(outer, map[string]func() error{
					"a transaction":       func() error { return repo.WithTx(ctx, func(*sql.Tx) error { return nil }) },
					"another reservation": func() error { return repo.WithReservationTx(ctx, gina, nothing) },
					"a start":             func() error { _, err := e.g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{RequestID: "x"}); return err },
					"a settlement":        func() error { return e.g.Ledger.SettleAttempt(ctx, meter.AttemptSettlement{ID: attempt, Status: "ok"}) },
				})
				return nil
			}
		}
		if err := store.WithAttemptTx(t.Context(), attempt, transactions("a settlement")); err != nil {
			t.Fatal(err)
		}
		if err := store.WithUnorderedTx(t.Context(), transactions("a start")); err != nil {
			t.Fatal(err)
		}
		check := func(ctx context.Context, tx access.QuotaTx) error {
			_ = transactions("a reservation")(ctx, nil)
			refused("a reservation", map[string]func() error{
				"a setting":             func() error { _, err := tx.WriteSetting(ctx, 0, 1, access.AuditEvent{}); return err },
				"the mark of a setting": func() error { return tx.MarkSetting(ctx, "m", "t", 1) },
				"an audit record": func() error {
					_, err := tx.InsertAuditEvent(ctx, access.AuditEvent{Actor: "a", Action: "b"})
					return err
				},
			})
			return nil
		}
		if err := repo.WithReservationTx(t.Context(), bob, check); err != nil {
			t.Fatal(err)
		}
		// Also when the group is too large for member locks.
		many := []string{"bob"}
		for i := range 60 {
			many = append(many, fmt.Sprintf("many%d", i))
		}
		if err := e.g.Access.SetGroupMembersBatch(t.Context(), "eng", many); err != nil {
			t.Fatal(err)
		}
		if err := repo.WithReservationTx(t.Context(), bob, check); err != nil {
			t.Fatal(err)
		}
	})
}

// A large group would need more locks than PostgreSQL has room for, so its
// reservations take the lock of the store, and the shared amount still holds.
func TestPostgresLargeGroupTakesTheStoreLock(t *testing.T) {
	a, b := lockReplicas(t)
	members := []string{"bob"}
	for i := range 60 {
		members = append(members, fmt.Sprintf("many%d", i))
	}
	if err := a.g.Access.SetGroupMembersBatch(t.Context(), "eng", members); err != nil {
		t.Fatal(err)
	}
	setShared(t, a, "eng", 1000)
	end := keepOpen(t, func(inside func() error) error { return take(t.Context(), a, person(t, a, "bob"), 1000, inside) })
	same := waiting(t, b, func() error { return take(t.Context(), b, person(t, b, "many59"), 1, nil) })
	end(nil)
	if err := <-same; !errors.Is(err, access.ErrBudget) {
		t.Errorf("the second request got %v, want a refusal", err)
	}
	end = keepOpen(t, func(inside func() error) error { return take(t.Context(), a, person(t, a, "fred"), 1, inside) })
	defer end(nil)
	waits := waiting(t, b, func() error { return take(t.Context(), b, person(t, b, "bob"), 1, nil) })
	end(nil)
	<-waits
}

// Many requests of overlapping groups on two replicas, while limits, members and
// expired holds change. Nothing fails but for the limits, and they hold.
func TestPostgresSharedAmountsHoldUnderLoad(t *testing.T) {
	a, b := lockReplicas(t)
	ctx := t.Context()
	groups := map[string][]string{"eng": {"bob", "hal", "ivy"}, "design": {"fred", "ivy", "hal"}}
	for group, members := range groups {
		if err := a.g.Access.SetGroupMembersBatch(ctx, group, members); err != nil {
			t.Fatal(err)
		}
		setShared(t, a, group, 1_000_000)
	}
	const cost, fit = 100, 30
	for group := range groups {
		setShared(t, a, group, cost*fit)
	}
	stop, churn := make(chan struct{}), sync.WaitGroup{}
	churn.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			members := groups["eng"]
			if i%2 == 0 {
				members = append(slices.Clone(members), "jo")
			}
			if err := b.g.Access.SetGroupMembersBatch(ctx, "eng", members); err != nil {
				t.Error(err)
			}
			if w := limitsResponse(a, "PUT", limitsMember+"hal", "alice", "", monthly(i, int64(1_000_000+i))); w.Code != 200 {
				t.Errorf("limit: %d %s", w.Code, w.Body)
			}
			seedExpired(t, a, "fred", "hal", "bob", "ivy")
		}
	})
	var requests sync.WaitGroup
	for i := range 16 {
		e, user := []*env{a, b}[i%2], []string{"bob", "hal", "fred", "ivy"}[i/2%4]
		requests.Go(func() {
			for n := range 12 {
				p, err := e.g.Access.PrincipalFor(user)
				if err != nil {
					t.Error(err)
					return
				}
				id, now := newID(), time.Now().UTC()
				err = e.g.withReservationPolicy(ctx, p, func(ctx context.Context, tx access.QuotaTx, policy quotaPolicy) error {
					if _, err := e.g.checkScopedKeyAndSharedPoolsTx(ctx, tx, &Call{RequestID: id, Principal: p, Started: now}, "USD", func() (int64, error) { return cost, nil }, policy); err != nil {
						return err
					}
					return quota.ReserveInTx(ctx, tx, id, user, "USD", cost, now, now, policy.calendar, policy.limits, policy.rates)
				})
				if errors.Is(err, access.ErrBudget) {
					continue
				}
				if err != nil {
					t.Errorf("reserve: %v", err)
					return
				}
				if n%3 == 0 {
					continue // still running
				}
				row, err := e.g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{RequestID: id, UserID: user, Capability: "model:managed/sized", CreatedAt: now})
				if err == nil {
					err = settle(e, row, cost)
				}
				if err != nil {
					t.Errorf("settle: %v", err)
				}
			}
		})
	}
	requests.Wait()
	close(stop)
	churn.Wait()
	full := 0
	for group, members := range groups {
		var total int64
		for _, user := range members {
			var spent, held int64
			if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT (SELECT COALESCE(SUM(microdollars),0) FROM ledger_events WHERE user_id = $1),
				(SELECT COALESCE(SUM(amount),0) FROM quota_reservations WHERE user_id = $1 AND request_id NOT LIKE 'old-%')`, user).Scan(&spent, &held); err != nil {
				t.Fatal(err)
			}
			total += spent + held
		}
		if total > cost*fit {
			t.Errorf("%s spent %d of %d", group, total, cost*fit)
		}
		if total == cost*fit {
			full++
		}
	}
	if full == 0 {
		t.Error("no shared amount was used up, so the test proves nothing")
	}
}

func TestPostgresSettleAttemptWrongUserHintFallsBack(t *testing.T) {
	a, _ := lockReplicas(t)
	id := beginFor(t, a, "bob")
	micro := int64(25)
	if err := a.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{
		ID:           id,
		UserID:       "fred", // wrong hint must fall back to WithAttemptTx("bob")
		Status:       "ok",
		Currency:     "USD",
		Microdollars: &micro,
		PriceSource:  "rate_card",
	}); err != nil {
		t.Fatalf("SettleAttempt wrong hint: %v", err)
	}
	var status string
	var gotMicro int64
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT status, microdollars FROM ledger_events WHERE id = $1`, id).Scan(&status, &gotMicro); err != nil {
		t.Fatal(err)
	}
	if status != "ok" || gotMicro != 25 {
		t.Errorf("got (%q, %d), want (ok, 25)", status, gotMicro)
	}
	if err := a.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: id, UserID: "fred", Status: "ok"}); !errors.Is(err, meter.ErrAttemptAlreadySettled) {
		t.Errorf("repeat settle wrong hint = %v, want ErrAttemptAlreadySettled", err)
	}
}

func TestPostgresSettleAttemptAbortedCleanCTE(t *testing.T) {
	a, _ := lockReplicas(t)
	now := time.Now().UTC().Truncate(time.Second)
	settledAt := now.Add(5 * time.Second)
	if err := takeAs(t.Context(), a, "pg-abort-clean", person(t, a, "bob"), 50, nil); err != nil {
		t.Fatal(err)
	}
	seedExpired(t, a, "bob", "fred")
	id, err := a.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{
		RequestID:  "pg-abort-clean",
		UserID:     "bob",
		Capability: "model:managed/sized",
		CreatedAt:  now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := a.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{
		ID:          id,
		UserID:      "bob",
		Status:      "aborted",
		CostPending: true,
		SettledAt:   settledAt,
	}); err != nil {
		t.Fatalf("SettleAttempt aborted clean: %v", err)
	}
	var exp string
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT expires_at FROM quota_reservations WHERE request_id = 'pg-abort-clean'`).Scan(&exp); err != nil {
		t.Fatal(err)
	}
	want := hold.Timestamp(settledAt.Add(hold.CanceledDuration))
	if exp != want {
		t.Errorf("shortened expires_at = %q, want %q", exp, want)
	}
	var bobOld, fredOld int
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT (SELECT COUNT(*) FROM quota_reservations WHERE user_id='bob' AND request_id LIKE 'old-%'),
		(SELECT COUNT(*) FROM quota_reservations WHERE user_id='fred' AND request_id LIKE 'old-%')`).Scan(&bobOld, &fredOld); err != nil {
		t.Fatal(err)
	}
	if bobOld != 0 || fredOld != 1 {
		t.Errorf("expired cleanup bob=%d fred=%d, want 0/1", bobOld, fredOld)
	}
}

func TestPostgresBeginAttemptInTxSideTables(t *testing.T) {
	a, _ := lockReplicas(t)
	now := time.Now().UTC().Truncate(time.Second)
	um := meter.NewUploadMeter(now)
	um.Add(42, now.Add(15*time.Millisecond))
	ctx := meter.WithSource(meter.WithUploadMeter(t.Context(), um), meter.Source{
		IP:      "203.0.113.7",
		Version: "1.2.3",
		Origin:  meter.OriginClient,
	})
	if err := a.g.Access.SQLiteStore().WithTx(ctx, func(tx *sql.Tx) error {
		_, err := a.g.Ledger.BeginAttemptTx(ctx, tx, meter.AttemptIntent{
			RequestID:  "pg-side-tables",
			UserID:     "bob",
			Capability: "model:managed/sized",
			CreatedAt:  now,
		})
		return err
	}); err != nil {
		t.Fatalf("BeginAttemptTx side tables: %v", err)
	}
	var origin, ip, ver string
	var bytes, ms int64
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT
		(SELECT origin FROM request_origins WHERE request_id = 'pg-side-tables'),
		(SELECT client_ip FROM request_sources WHERE request_id = 'pg-side-tables'),
		(SELECT client_version FROM request_sources WHERE request_id = 'pg-side-tables'),
		(SELECT body_bytes FROM request_uploads WHERE request_id = 'pg-side-tables'),
		(SELECT body_ms FROM request_uploads WHERE request_id = 'pg-side-tables')`).Scan(&origin, &ip, &ver, &bytes, &ms); err != nil {
		t.Fatal(err)
	}
	if origin != meter.OriginClient || ip != "203.0.113.7" || ver != "1.2.3" || bytes != 42 || ms != 15 {
		t.Errorf("got (%q,%q,%q,%d,%d), want (%q,203.0.113.7,1.2.3,42,15)", origin, ip, ver, bytes, ms, meter.OriginClient)
	}
}

func TestPostgresOptionalReservationSharedPoolRequest(t *testing.T) {
	a, _ := lockReplicas(t)
	up := httptest.NewServer(poolReply(chatAPI))
	t.Cleanup(up.Close)
	postgresChannel(t, a, up.URL)
	setShared(t, a, "eng", 1_000_000)
	plain, _, err := a.g.Access.CreateKey("bob", "shared-pool-key")
	if err != nil {
		t.Fatal(err)
	}
	if w := limitsResponse(a, "POST", "/v1/chat/completions", "", plain, pgChat); w.Code != 200 {
		t.Fatalf("shared-pool request got %d: %s", w.Code, w.Body.String())
	}
	var settled int
	if err := a.g.Access.SQLiteStore().DB().QueryRow(`SELECT COUNT(*) FROM ledger_events WHERE user_id = 'bob' AND status = 'ok' AND microdollars > 0`).Scan(&settled); err != nil || settled != 1 {
		t.Errorf("settled = %d, err = %v; want 1, nil", settled, err)
	}
}

// Background key-use batching uses FOR UPDATE OF k SKIP LOCKED on PostgreSQL so a
// locked key row never blocks updates to other keys, revoked keys are dropped, and
// the deferred locked key is persisted once its row lock clears.
func TestPostgresBackgroundKeyUseFlushSkipsLockedRow(t *testing.T) {
	a, _ := lockReplicas(t)
	lockedKey, lockedMeta, err := a.g.Access.CreateKey("bob", "locked")
	if err != nil {
		t.Fatal(err)
	}
	freeKey, freeMeta, err := a.g.Access.CreateKey("gina", "free")
	if err != nil {
		t.Fatal(err)
	}
	revokedKey, revokedMeta, err := a.g.Access.CreateKey("bob", "revoked")
	if err != nil {
		t.Fatal(err)
	}

	db := a.g.Access.SQLiteStore().DB()
	row, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer row.Rollback()
	if _, err := row.Exec(`UPDATE api_keys SET last_used_ua = 'lock' WHERE id = $1`, lockedMeta.ID); err != nil {
		t.Fatal(err)
	}

	sendReq := func(key, ip, ua string) {
		t.Helper()
		req := httptest.NewRequest("GET", "/v1/models", nil)
		req.RemoteAddr = ip + ":1234"
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("User-Agent", ua)
		if _, err := a.g.Access.AuthenticateRequest(req); err != nil {
			t.Fatal(err)
		}
	}
	sendReq(revokedKey, "192.0.2.30", "curl/8.5.0")
	if ok, err := a.g.Access.RevokeKey("bob", revokedMeta.ID); !ok || err != nil {
		t.Fatalf("RevokeKey: ok=%v err=%v", ok, err)
	}
	sendReq(lockedKey, "192.0.2.10", "claude-code/1.9.0")
	sendReq(freeKey, "192.0.2.20", "openai/python 1.0")

	isRecorded := func(id string) bool {
		t.Helper()
		var ok bool
		if err := db.QueryRow(`SELECT last_used_at IS NOT NULL FROM api_keys WHERE id = $1`, id).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	assertClientAndIP := func(id, wantClient, wantIP string) {
		t.Helper()
		var client, ip, seenAt string
		if err := db.QueryRow(`
			SELECT c.last_client, k.last_used_ip, t.seen_at
			FROM api_keys k
			JOIN api_key_clients c ON c.key_id = k.id
			JOIN api_key_ip_times t ON t.key_id = k.id
			WHERE k.id = $1
		`, id).Scan(&client, &ip, &seenAt); err != nil {
			t.Fatalf("telemetry missing for %s: %v", id, err)
		}
		if client != wantClient || ip != wantIP || seenAt == "" {
			t.Fatalf("key %s got client=%q ip=%q seenAt=%q, want %q %q non-empty", id, client, ip, seenAt, wantClient, wantIP)
		}
	}

	// Wait for the background timer (500ms) to flush freeKey while lockedKey stays row-locked.
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && !isRecorded(freeMeta.ID) {
		time.Sleep(15 * time.Millisecond)
	}
	if !isRecorded(freeMeta.ID) {
		t.Fatalf("unlocked key %s was not flushed while %s was row-locked", freeMeta.ID, lockedMeta.ID)
	}
	if isRecorded(lockedMeta.ID) {
		t.Fatalf("row-locked key %s should not have committed while lock is held", lockedMeta.ID)
	}
	if isRecorded(revokedMeta.ID) {
		t.Fatalf("revoked key %s should not have updated last_used_at", revokedMeta.ID)
	}
	if err := row.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := a.g.Access.FlushKeyUse(t.Context()); err != nil {
		t.Fatalf("FlushKeyUse after unlock: %v", err)
	}
	if !isRecorded(lockedMeta.ID) {
		t.Fatalf("locked key %s was not persisted after lock release", lockedMeta.ID)
	}
	if isRecorded(revokedMeta.ID) {
		t.Fatalf("revoked key %s updated last_used_at after final FlushKeyUse", revokedMeta.ID)
	}
	assertClientAndIP(freeMeta.ID, "openai-sdk", "192.0.2.20")
	assertClientAndIP(lockedMeta.ID, "claude-code", "192.0.2.10")
}

func TestPostgresKeyUseBatchMonotonicityAndDisabledDrop(t *testing.T) {
	a, _ := lockReplicas(t)
	plain, meta, err := a.g.Access.CreateKey("bob", "mono")
	if err != nil {
		t.Fatal(err)
	}
	req1 := httptest.NewRequest("GET", "/v1/models", nil)
	req1.RemoteAddr = "203.0.113.9:1234"
	req1.Header.Set("Authorization", "Bearer "+plain)
	req1.Header.Set("User-Agent", "openai/python 1.0")
	if _, err := a.g.Access.AuthenticateRequest(req1); err != nil {
		t.Fatal(err)
	}
	if err := a.g.Access.FlushKeyUse(t.Context()); err != nil {
		t.Fatal(err)
	}
	db := a.g.Access.SQLiteStore().DB()
	var baseUsed, baseSeen string
	if err := db.QueryRow(`SELECT k.last_used_at, t.seen_at FROM api_keys k JOIN api_key_ip_times t ON t.key_id = k.id WHERE k.id = $1`, meta.ID).Scan(&baseUsed, &baseSeen); err != nil {
		t.Fatal(err)
	}
	// Send a newer request with empty UA and no valid IP; existing IP/UA/seen_at must remain intact.
	req2 := httptest.NewRequest("GET", "/v1/models", nil)
	req2.RemoteAddr = "not-an-ip"
	req2.Header.Set("Authorization", "Bearer "+plain)
	if _, err := a.g.Access.AuthenticateRequest(req2); err != nil {
		t.Fatal(err)
	}
	if err := a.g.Access.FlushKeyUse(t.Context()); err != nil {
		t.Fatal(err)
	}
	var gotUsed, gotIP, gotUA, gotClient, gotSeen string
	if err := db.QueryRow(`
		SELECT k.last_used_at, k.last_used_ip, k.last_used_ua, c.last_client, t.seen_at
		FROM api_keys k
		JOIN api_key_clients c ON c.key_id = k.id
		JOIN api_key_ip_times t ON t.key_id = k.id
		WHERE k.id = $1
	`, meta.ID).Scan(&gotUsed, &gotIP, &gotUA, &gotClient, &gotSeen); err != nil {
		t.Fatal(err)
	}
	if gotUsed < baseUsed || gotIP != "203.0.113.9" || gotUA != "openai-sdk" || gotClient != "none" || gotSeen != baseSeen {
		t.Fatalf("unexpected PG monotonic result: used=%s (base=%s) ip=%s ua=%s client=%s seen=%s (base=%s)", gotUsed, baseUsed, gotIP, gotUA, gotClient, gotSeen, baseSeen)
	}

	// Enqueue an authorized request before disabling bob so FlushKeyUse actually runs
	// writePostgres against a disabled principal and exercises its disabled_at guard.
	req3 := httptest.NewRequest("GET", "/v1/models", nil)
	req3.RemoteAddr = "198.51.100.7:1234"
	req3.Header.Set("Authorization", "Bearer "+plain)
	req3.Header.Set("User-Agent", "curl/8.5.0")
	if _, err := a.g.Access.AuthenticateRequest(req3); err != nil {
		t.Fatalf("pre-disable AuthenticateRequest failed: %v", err)
	}
	nowStr := time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")
	if _, err := db.Exec(`
		INSERT INTO principals (id, name, email, groups_json, source, provisioned, principal_kind, disabled_at, created_at, updated_at)
		VALUES ('bob', 'Bob', '', '["eng"]', 'config', 0, 'human', $1, $1, $1)
		ON CONFLICT(id) DO UPDATE SET disabled_at = excluded.disabled_at
	`, nowStr); err != nil {
		t.Fatal(err)
	}
	if err := a.g.Access.FlushKeyUse(t.Context()); err != nil {
		t.Fatalf("FlushKeyUse after disable: %v", err)
	}
	var afterUsed, afterIP, afterClient string
	if err := db.QueryRow(`
		SELECT k.last_used_at, k.last_used_ip, c.last_client
		FROM api_keys k
		JOIN api_key_clients c ON c.key_id = k.id
		WHERE k.id = $1
	`, meta.ID).Scan(&afterUsed, &afterIP, &afterClient); err != nil {
		t.Fatal(err)
	}
	if afterUsed != gotUsed || afterIP != "203.0.113.9" || afterClient != "none" {
		t.Fatalf("disabled bob mutated telemetry in writePostgres: used=%s ip=%s client=%s", afterUsed, afterIP, afterClient)
	}

	req4 := httptest.NewRequest("GET", "/v1/models", nil)
	req4.RemoteAddr = "198.51.100.8:1234"
	req4.Header.Set("Authorization", "Bearer "+plain)
	req4.Header.Set("User-Agent", "curl/8.5.0")
	if _, err := a.g.Access.AuthenticateRequest(req4); !errors.Is(err, access.ErrUnauthenticated) {
		t.Fatalf("disabled bob got %v, want ErrUnauthenticated", err)
	}
}
