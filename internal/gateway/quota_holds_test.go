package gateway

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

func onBothStores(t *testing.T, run func(*testing.T, *env)) {
	t.Run("sqlite", func(t *testing.T) { run(t, limitsFixture(t)) })
	t.Run("postgres", func(t *testing.T) { run(t, postgresFixture(t, postgresTestDSN(t))) })
}

func rebindFor(e *env, q string) string { return db.Rebind(e.g.Access.SQLiteStore().Dialect(), q) }

func holdExpiry(t *testing.T, e *env, id string) time.Time {
	t.Helper()
	var raw string
	if err := e.g.Access.SQLiteStore().DB().QueryRow(rebindFor(e, `SELECT expires_at FROM quota_reservations WHERE request_id=?`), id).Scan(&raw); err != nil {
		t.Fatalf("hold %s: %v", id, err)
	}
	at, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// heldEverywhere reads the held amount from every total and from the list.
func heldEverywhere(t *testing.T, e *env, user string, now time.Time) int64 {
	t.Helper()
	ctx, seen := context.Background(), map[string]int64{}
	start, end := now.Add(-48*time.Hour), now.Add(48*time.Hour)
	if err := e.g.quotaRepo().WithQuotaTx(ctx, func(tx access.QuotaTx) error {
		holds, err := quota.ListHoldsInTx(ctx, tx, user, now)
		if err != nil {
			return err
		}
		for _, h := range holds {
			seen["list"] += h.Amount
			if !h.HeldUntil.After(now) {
				t.Errorf("listed a hold that ended at %s", h.HeldUntil)
			}
		}
		if _, seen["key"], err = quota.SumKeySpendAndHoldsInTx(ctx, tx, "k", user, "", now, "USD", nil); err != nil {
			return err
		}
		if _, seen["pool"], err = quota.SumMembersWindowSpendAndHoldsInTx(ctx, tx, []string{user}, "", start, end, now, "USD", nil); err != nil {
			return err
		}
		_, seen["rollup"], err = quota.RollupTotals(ctx, tx.SQLTx(), user, "USD", "", start, end, now, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lim := quota.Limit{Currency: "USD", Period: quota.Monthly, Amount: 1 << 40}
	calendar := quota.Calendar{Location: time.UTC, Previous: time.UTC, ChangedAt: now, CarryStarts: map[quota.Period]time.Time{quota.Monthly: start}}
	spend, err := quota.ReadSpend(ctx, e.g.quotaRepo(), user, now, calendar, []quota.Limit{lim}, nil)
	if err != nil {
		t.Fatal(err)
	}
	seen["limit"] = *spend[0].Held
	for name, held := range seen {
		if held != seen["list"] {
			t.Fatalf("%s holds %d, the list shows %d", name, held, seen["list"])
		}
	}
	return seen["list"]
}

func beginHeld(t *testing.T, e *env, id string, at time.Time) string {
	t.Helper()
	ctx := context.Background()
	if err := quota.Reserve(ctx, e.g.quotaRepo(), id, "bob", "USD", 100, at, time.UTC, nil); err != nil {
		t.Fatal(err)
	}
	row, err := e.g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{RequestID: id, UserID: "bob", KeyID: "k", Capability: "model:echo", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestHoldEndsByOutcome(t *testing.T) {
	tokens, amount := int64(5), int64(40)
	for _, tc := range []struct {
		name  string
		s     meter.AttemptSettlement
		after time.Duration // since the end; negative: 24 hours since the start; zero: at once
	}{
		{"canceled", meter.AttemptSettlement{Status: "aborted", CostPending: true}, hold.CanceledDuration},
		{"canceled with known cost", meter.AttemptSettlement{Status: "aborted", Microdollars: &amount, Currency: "USD", PriceSource: "rate_card"}, 0},
		{"canceled with unpriced usage", meter.AttemptSettlement{Status: "aborted", CostPending: true, InputTokens: &tokens}, -1},
		{"ambiguous", meter.AttemptSettlement{Status: "unknown", CostPending: true}, -1},
		{"error", meter.AttemptSettlement{Status: "error", CostPending: true}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {
				// The request ran for ten minutes before it ended.
				ended := time.Now().UTC().Truncate(time.Second)
				started := ended.Add(-10 * time.Minute)
				row := beginHeld(t, e, "held", started)
				if got := heldEverywhere(t, e, "bob", ended); got != 100 {
					t.Fatalf("a running request holds %d", got)
				}
				s := tc.s
				s.ID, s.SettledAt = row, ended
				if err := e.g.Ledger.SettleAttempt(context.Background(), s); err != nil {
					t.Fatal(err)
				}
				if tc.after == 0 {
					if got := heldEverywhere(t, e, "bob", ended); got != 0 {
						t.Fatalf("a settled request still holds %d", got)
					}
					return
				}
				release := ended.Add(tc.after)
				if tc.after < 0 {
					release = started.Add(hold.Duration)
				}
				if got := holdExpiry(t, e, "held"); !got.Equal(release) {
					t.Fatalf("released at %s, want %s", got, release)
				}
				if before, at := heldEverywhere(t, e, "bob", release.Add(-time.Second)), heldEverywhere(t, e, "bob", release); before != 100 || at != 0 {
					t.Fatalf("held one second before release: %d, at release: %d", before, at)
				}
			})
		})
	}
}

// A hold written by an earlier version keeps the release time stored with it.
func TestHoldFromEarlierVersionKeepsItsRelease(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		started := time.Now().UTC().Truncate(time.Second).Add(-23 * time.Hour)
		beginHeld(t, e, "old", started)
		if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		release := started.Add(24 * time.Hour)
		if !holdExpiry(t, e, "old").Equal(release) || heldEverywhere(t, e, "bob", release.Add(-time.Second)) != 100 || heldEverywhere(t, e, "bob", release) != 0 {
			t.Fatal("a restart changed the release time of an existing hold")
		}
	})
}

func TestRunningRequestKeepsHoldPastADay(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
		started := now.Add(-hold.Duration - 30*time.Minute)
		row := beginHeld(t, e, "long", started)
		if heldEverywhere(t, e, "bob", now) != 0 {
			t.Fatal("fixture hold is still live without a renewal")
		}
		stop := e.g.keepQuotaHold("long", holdRenewal{time.Millisecond, time.Hour})
		defer stop()
		deadline := time.Now().Add(5 * time.Second)
		for !holdExpiry(t, e, "long").After(now) {
			if time.Now().After(deadline) {
				t.Fatal("the hold was not renewed")
			}
			time.Sleep(5 * time.Millisecond)
		}
		if heldEverywhere(t, e, "bob", now.Add(time.Hour)) != 100 {
			t.Fatal("a running request lost its hold")
		}
		// Another replica starting now must not take this request for a leftover.
		if e.g.Access.SQLiteStore().Dialect() == db.DialectPostgres {
			if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
				t.Fatal(err)
			}
		}
		if err := e.g.Ledger.SettleAttempt(ctx, meter.AttemptSettlement{ID: row, Status: "aborted", CostPending: true, SettledAt: now}); err != nil {
			t.Fatal(err)
		}
		if got := holdExpiry(t, e, "long"); !got.Equal(now.Add(hold.CanceledDuration)) {
			t.Fatalf("canceled long request released at %s", got)
		}
		// A late renewal must not revive the hold of a finished request.
		if err := e.g.quotaRepo().WithTx(ctx, func(tx *sql.Tx) error {
			return hold.Renew(ctx, tx, func(q string) string { return rebindFor(e, q) }, "long", now)
		}); err != nil {
			t.Fatal(err)
		}
		if got := holdExpiry(t, e, "long"); !got.Equal(now.Add(hold.CanceledDuration)) {
			t.Fatal("a finished request renewed its hold")
		}
	})
}

// Who ended the request decides how long the hold stays.
func TestCanceledRequestHoldByCause(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cause    error
		answer   int
		canceled bool
	}{
		{"client", nil, 0, true},
		{"shutdown", ErrServerStopping, 0, false},
		{"client during a 5xx", nil, 502, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			onBothStores(t, func(t *testing.T, e *env) {
				ctx, cancel := context.WithCancelCause(context.Background())
				defer cancel(nil)
				var hits atomic.Int64
				release := make(chan struct{})
				up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					_, _ = io.Copy(io.Discard, r.Body)
					if tc.answer != 0 {
						w.WriteHeader(tc.answer)
						fmt.Fprint(w, `{"error":{"message":"bad gateway"`)
						w.(http.Flusher).Flush()
						time.Sleep(50 * time.Millisecond) // let the status reach the gateway first
					}
					cancel(tc.cause)
					<-release
				}))
				defer up.Close()
				defer close(release)
				postgresChannel(t, e, up.URL)
				limit := `{"revision":0,"limits":[{"period":"monthly","currency":"USD","amount":100000000}]}`
				limitsRequest(t, e, "PUT", "/admin/api/limits/members/bob", "alice", "", limit, 200)
				req := httptest.NewRequestWithContext(ctx, "POST", "/v1/chat/completions", strings.NewReader(`{"model":"pg-fixture","max_tokens":10,"messages":[{"role":"user","content":"hi"}]}`))
				req.Header.Set("Authorization", "Bearer kb")
				req.Header.Set("Content-Type", "application/json")
				rec := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(rec, req)
				if hits.Load() != 1 {
					t.Fatalf("hits=%d status=%d %s", hits.Load(), rec.Code, rec.Body)
				}
				id := rec.Header().Get("X-Tollarch-Request-Id")
				var status, created, settled string
				var pending int
				if err := e.g.Access.SQLiteStore().DB().QueryRow(rebindFor(e, `SELECT status,cost_pending,created_at,settled_at FROM ledger_events WHERE request_id=?`), id).Scan(&status, &pending, &created, &settled); err != nil {
					t.Fatal(err)
				}
				start, _ := time.Parse(time.RFC3339Nano, created)
				end, _ := time.Parse(time.RFC3339Nano, settled)
				want, wantStatus := start.Add(hold.Duration), "unknown"
				if tc.canceled {
					want, wantStatus = end.Add(hold.CanceledDuration), "aborted"
				}
				if got := holdExpiry(t, e, id); status != wantStatus || pending != 1 || !got.Equal(want) {
					t.Fatalf("status=%s pending=%d release=%s want %s", status, pending, got, want)
				}
			})
		})
	}
}

// Twenty running requests are listed as running; one whose cost never arrived is not.
func TestHoldListTellsRunningFromUnconfirmed(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		ended := time.Now().UTC().Truncate(time.Second)
		started := ended.Add(-time.Minute)
		rows := make([]string, 20)
		for i := range rows {
			rows[i] = beginHeld(t, e, fmt.Sprintf("run-%02d", i), started)
		}
		lost := beginHeld(t, e, "lost", started)
		if err := e.g.Ledger.SettleAttempt(context.Background(), meter.AttemptSettlement{ID: lost, Status: "unknown", CostPending: true, SettledAt: ended}); err != nil {
			t.Fatal(err)
		}
		list := func() (running int, unconfirmed []map[string]any) {
			for _, h := range readHolds(t, e) {
				if h["state"] == quota.HoldRunning {
					if h["ended_at"] != nil {
						t.Fatalf("a running request ended: %+v", h)
					}
					running++
				} else {
					unconfirmed = append(unconfirmed, h)
				}
			}
			return running, unconfirmed
		}
		running, unconfirmed := list()
		if running != 20 || len(unconfirmed) != 1 {
			t.Fatalf("%d running, unconfirmed %+v", running, unconfirmed)
		}
		if h := unconfirmed[0]; h["request_id"] != "lost" || h["state"] != quota.HoldUnconfirmed || h["model"] != "echo" ||
			h["started_at"] != started.Format(time.RFC3339) || h["ended_at"] != ended.Format(time.RFC3339) ||
			h["held_until"] != started.Add(hold.Duration).Format(time.RFC3339) {
			t.Fatalf("unconfirmed hold: %+v", h)
		}
		amount := int64(40)
		for _, id := range rows {
			if err := e.g.Ledger.SettleAttempt(context.Background(), meter.AttemptSettlement{ID: id, Status: "ok", Microdollars: &amount, Currency: "USD", PriceSource: "rate_card", SettledAt: ended}); err != nil {
				t.Fatal(err)
			}
		}
		if running, unconfirmed = list(); running != 0 || len(unconfirmed) != 1 {
			t.Fatalf("after settlement: %d running, %d unconfirmed", running, len(unconfirmed))
		}
		limitsRequest(t, e, "DELETE", limitsHolds+"/lost", "alice", "", "", 200)
		if left := readHolds(t, e); len(left) != 0 {
			t.Fatalf("after release: %+v", left)
		}
	})
}
