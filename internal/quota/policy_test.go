package quota_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestForeignCurrencyQuotaRoundsUpAtBoundary(t *testing.T) {
	for _, settled := range []bool{false, true} {
		t.Run(fmt.Sprintf("settled=%t", settled), func(t *testing.T) {
			st := storeFor(t)
			at := time.Now()
			limits := []quota.Limit{{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 2}}
			rates := map[string]float64{"CNY": 0.01}
			for _, id := range []string{"a", "b"} {
				if err := quota.Reserve(ctx, st, id, "alice", "CNY", 1, at, time.UTC, limits, rates); err != nil {
					t.Fatal(err)
				}
				if settled {
					attempt, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: id, UserID: "alice", CreatedAt: at})
					if err != nil {
						t.Fatal(err)
					}
					amount := int64(1)
					if err := st.SettleAttempt(ctx, access.AttemptSettlement{ID: attempt, Currency: "CNY", Status: "ok", Microdollars: &amount}); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := quota.Reserve(ctx, st, "new", "alice", "CNY", 1, at, time.UTC, limits, rates); !errors.Is(err, access.ErrBudget) {
				t.Fatalf("expected two sub-micro charges to occupy 2 USD microunits: %v", err)
			}
		})
	}
}

func TestUncertainHoldExpiresAtTwentyFourHours(t *testing.T) {
	st := storeFor(t)
	at := time.Date(2036, 6, 5, 12, 0, 0, 0, time.UTC)
	lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 10}
	if err := reserve(st, "unknown", 10, at, time.UTC, lim); err != nil {
		t.Fatal(err)
	}
	id, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: "unknown", UserID: "alice", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SettleAttempt(ctx, access.AttemptSettlement{ID: id, Status: "unknown", CostPending: true}); err != nil {
		t.Fatal(err)
	}
	_, end := quota.Window(at, time.UTC, quota.Monthly)
	detail(t, reserve(st, "early", 1, at.Add(23*time.Hour+59*time.Minute), time.UTC, lim), "person", quota.Monthly, 0, end)
	if err := reserve(st, "on-time", 10, at.Add(24*time.Hour), time.UTC, lim); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := st.DB().QueryRow(`SELECT count(*) FROM quota_reservations WHERE request_id='unknown'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("expired rows=%d, error=%v", count, err)
	}
}

func TestExpiredHoldCleanupOnStartupAndSettlement(t *testing.T) {
	for _, startup := range []bool{true, false} {
		t.Run(fmt.Sprintf("startup=%t", startup), func(t *testing.T) {
			dir := t.TempDir()
			st, err := access.OpenSQLiteStore(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			at := time.Now().Add(-25 * time.Hour)
			if err := reserve(st, "expired", 10, at, time.UTC); err != nil {
				t.Fatal(err)
			}
			if startup {
				if err := st.Close(); err != nil {
					t.Fatal(err)
				}
				st, err = access.OpenSQLiteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				charge(t, st, "other", time.Now(), 1)
			}
			var holds int
			if err := st.DB().QueryRow(`SELECT count(*) FROM quota_reservations`).Scan(&holds); err != nil || holds != 0 {
				t.Fatalf("holds=%d err=%v", holds, err)
			}
		})
	}
}

func TestRemovedExchangeRateRefusesWithoutEchoingLedgerDetails(t *testing.T) {
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1); fmt.Fprint(w, reply) }))
	defer up.Close()
	p := plugin("primary", up.URL, 1, 1)
	p.Meter[0].Price.Currency = "CNY"
	g := gatewayFor(t, 1000, catalog.New(), p)
	g.Cfg.ExchangeRates = map[string]float64{"CNY": 0.14}
	h := g.Handler()
	first := send(h, request, ctx)
	if first.Code != 200 {
		t.Fatalf("seed: %d %s", first.Code, first.Body)
	}
	delete(g.Cfg.ExchangeRates, "CNY")
	// The seed settled at the rate in force and keeps it, so history needs no current rate.
	p.Meter[0].Price.Currency = "USD"
	if usd := send(h, request, ctx); usd.Code != 200 || hits.Load() != 2 {
		t.Fatalf("settled history needed a removed rate: %d hits=%d %s", usd.Code, hits.Load(), usd.Body)
	}
	// A new request whose own price needs the removed rate is refused before it is sent.
	p.Meter[0].Price.Currency = "CNY"
	next := send(h, request, ctx)
	if seed := first.Header().Get("X-Tollarch-Request-Id"); seed == "" || strings.Contains(next.Body.String(), seed) {
		t.Fatalf("refusal echoed ledger details: %s", next.Body)
	}
	var body struct {
		Error struct {
			Code, Message string
			Next          string `json:"next_step"`
			RequestID     string `json:"request_id"`
		}
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(next.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if next.Code != 503 || hits.Load() != 2 || body.Error.Code != "missing_exchange_rate" || body.Error.Next != "Ask your administrator to add the rate in Settings." || !strings.HasPrefix(body.Error.Message, "The exchange rate for CNY is missing.") || body.RequestID == "" || body.RequestID != body.Error.RequestID || body.RequestID != next.Header().Get("X-Tollarch-Request-Id") {
		t.Fatalf("unexpected refusal: %d hits=%d %s", next.Code, hits.Load(), next.Body)
	}
}

func TestForeignCurrencyModelChecksUSDLimit(t *testing.T) {
	for _, tc := range []struct {
		name, currency string
		rate           float64
		first, second  int
		hits           int64
	}{
		{"converted", "CNY", .14, 200, 402, 1}, {"missing rate", "CNY", 0, 503, 503, 0}, {"same currency", "USD", 0, 200, 402, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				hits.Add(1)
				fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":50,"completion_tokens":1}}`)
			}))
			defer up.Close()
			p := plugin("primary", up.URL, 1, 1)
			p.Meter[0].Price.Currency = tc.currency
			budget := bound(t, request, 20)
			if tc.rate != 0 {
				budget = 14
			}
			g := gatewayFor(t, budget, catalog.New(), p)
			if tc.rate != 0 {
				g.Cfg.ExchangeRates = map[string]float64{"CNY": tc.rate}
			}
			h := g.Handler()
			first, second := send(h, request, ctx), send(h, request, ctx)
			if first.Code != tc.first || second.Code != tc.second || hits.Load() != tc.hits {
				t.Fatalf("first=%d %s second=%d %s hits=%d", first.Code, first.Body, second.Code, second.Body, hits.Load())
			}
			if tc.hits == 1 {
				// 51 CNY micros at 0.14 settle as 7 USD micros; the row keeps all three.
				wantAmount, wantRate := int64(51), int64(10000)
				if tc.rate != 0 {
					wantAmount, wantRate = 7, 1400
				}
				var cur, native string
				var amt, nativeAmount, rate int64
				var holds int
				err := g.Access.SQLiteStore().DB().QueryRow(`SELECT currency,microdollars,native_currency,native_cost_micros,fx_rate_bps,(SELECT count(*) FROM quota_reservations) FROM ledger_events WHERE microdollars IS NOT NULL`).Scan(&cur, &amt, &native, &nativeAmount, &rate, &holds)
				if err != nil || cur != "USD" || amt != wantAmount || native != tc.currency || nativeAmount != 51 || rate != wantRate || holds != 0 {
					t.Fatalf("ledger %d %s from %d %s at %d, holds=%d err=%v", amt, cur, nativeAmount, native, rate, holds, err)
				}
			} else if !strings.Contains(first.Body.String(), `"code": "missing_exchange_rate"`) || !strings.Contains(first.Body.String(), "CNY") || !strings.Contains(first.Body.String(), "Settings") {
				t.Fatalf("missing-rate response: %s", first.Body)
			}
		})
	}
}

func TestLiveHoldKeepsItsUSDValueWhenRateFalls(t *testing.T) {
	st := storeFor(t)
	at := time.Now()
	limits := []quota.Limit{{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 1_000_000}}
	reserve := func(id, currency string, amount int64, rate float64) error {
		return quota.Reserve(ctx, st, id, "alice", currency, amount, at, time.UTC, limits, map[string]float64{"CNY": rate})
	}
	if err := reserve("a", "CNY", 6_000_000, 0.14); err != nil {
		t.Fatal(err)
	}
	// A is still at the provider and can settle at 840,000. Revaluing it
	// at the lower rate would let B spend money that A was promised.
	if err := reserve("b", "USD", 500_000, 0.07); !errors.Is(err, access.ErrBudget) {
		t.Fatalf("second request at lower rate: got %v, want budget refusal", err)
	}
	if err := reserve("b", "USD", 160_000, 0.28); err != nil {
		t.Fatalf("the remaining 160,000 should still fit: %v", err)
	}
}

func TestLiveHoldRoundsOnceForThirdCurrency(t *testing.T) {
	st := storeFor(t)
	at := time.Now()
	limits := []quota.Limit{{Layer: "person", Currency: "INR", Period: quota.Monthly, Amount: 160}}
	reserve := func(id, currency string, amount int64, rate float64) error {
		return quota.Reserve(ctx, st, id, "alice", currency, amount, at, time.UTC, limits, map[string]float64{"CNY": rate, "INR": 0.01})
	}
	// 10 × 0.14 ÷ 0.01 = 140. Rounding the intermediate USD amount
	// up to 2 would make the hold 200 and refuse the remaining 20.
	if err := reserve("a", "CNY", 10, 0.14); err != nil {
		t.Fatal(err)
	}
	if err := reserve("b", "INR", 21, 0.07); !errors.Is(err, access.ErrBudget) {
		t.Fatalf("expected a budget refusal, got %v", err)
	}
	if err := reserve("b", "INR", 20, 0.14); err != nil {
		t.Fatalf("the remaining 20 should fit: %v", err)
	}
}
