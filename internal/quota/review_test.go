package quota_test

import (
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
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestLimitedStaticFailoverMatchesUnlimited(t *testing.T) {
	var primaryHits, standbyHits atomic.Int64
	primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		primaryHits.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprint(w, `{"error":{"message":"unavailable"}}`)
	}))
	defer primary.Close()
	standby := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		standbyHits.Add(1)
		fmt.Fprint(w, reply)
	}))
	defer standby.Close()
	for _, budget := range []int{0, 1000} {
		g := gatewayFor(t, budget, catalog.New(), plugin("primary", primary.URL, 1, 2), plugin("standby", standby.URL, 2, 1))
		rec := send(g.Handler(), request, ctx)
		if rec.Code != 200 || rec.Header().Get("X-Tollarch-Provider") != "standby" {
			t.Errorf("budget=%d status=%d provider=%s body=%s", budget, rec.Code, rec.Header().Get("X-Tollarch-Provider"), rec.Body)
		}
	}
	if primaryHits.Load() != 2 || standbyHits.Load() != 2 {
		t.Fatalf("primary=%d standby=%d", primaryHits.Load(), standbyHits.Load())
	}
}

func TestPendingCostIsNeverCountedWithItsHold(t *testing.T) {
	for _, viaMeter := range []bool{false, true} {
		t.Run(fmt.Sprintf("meter=%t", viaMeter), func(t *testing.T) {
			st := storeFor(t)
			led, err := meter.NewWithStore(st)
			if err != nil {
				t.Fatal(err)
			}
			defer led.Close()
			at := time.Now()
			lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Monthly, Amount: 20}
			if err := reserve(st, "pending", 10, at, time.UTC, lim); err != nil {
				t.Fatal(err)
			}
			id, err := st.InsertAttemptIntent(ctx, access.AttemptIntent{RequestID: "pending", UserID: "alice", CreatedAt: at})
			if err != nil {
				t.Fatal(err)
			}
			amount := int64(7)
			if viaMeter {
				err = led.SettleAttempt(ctx, meter.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &amount, CostPending: true})
			} else {
				err = st.SettleAttempt(ctx, access.AttemptSettlement{ID: id, Status: "ok", Currency: "USD", Microdollars: &amount, CostPending: true})
			}
			if err != nil {
				t.Fatal(err)
			}
			var nullAmount, pending bool
			if err := st.DB().QueryRow(`SELECT microdollars IS NULL,cost_pending FROM ledger_events WHERE id=?`, id).Scan(&nullAmount, &pending); err != nil || !nullAmount || !pending {
				t.Fatalf("NULL amount=%t pending=%t err=%v", nullAmount, pending, err)
			}
			if err := reserve(st, "fits", 10, at, time.UTC, lim); err != nil {
				t.Fatal(err)
			}
			if err := reserve(st, "does not fit", 1, at, time.UTC, lim); !errors.Is(err, access.ErrBudget) {
				t.Fatalf("expected budget refusal, got %v", err)
			}
		})
	}
}

func TestAnthropicToolSystemPromptFitsReservation(t *testing.T) {
	for _, tc := range []struct{ name, path, tool string }{
		{"messages", "/v1/messages", `{"name":"a","input_schema":{"type":"object"}}`},
		{"translated chat", "/v1/chat/completions", `{"type":"function","function":{"name":"a","parameters":{"type":"object"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) { checkAnthropicToolReservation(t, tc.path, tc.tool) })
	}
}

func checkAnthropicToolReservation(t *testing.T, path, tool string) {
	t.Helper()
	var g *gateway.Gateway
	held := make(chan int64, 1)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var amount int64
		if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT amount FROM quota_reservations`).Scan(&amount); err != nil {
			t.Error(err)
		}
		held <- amount
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"msg_1","type":"message","role":"assistant","model":"echo","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":360,"output_tokens":1}}`)
	}))
	defer up.Close()
	p := plugin("primary", up.URL, 1, 1)
	p.Upstream.Protocol = "anthropic"
	g = gatewayFor(t, 2000, catalog.New(), p)
	body := `{"model":"echo","max_tokens":1,"tools":[` + tool + `],"messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+fixtureKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	g.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body)
	}
	var settled int64
	if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT microdollars FROM ledger_events`).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	if amount := <-held; settled != 361 || amount < settled {
		t.Fatalf("settled=%d reserved=%d", settled, amount)
	}
}

func TestDSTCalendarWindows(t *testing.T) {
	for _, tc := range []struct {
		zone  string
		month time.Month
		day   int
	}{
		{"America/Santiago", time.September, 6}, {"America/Havana", time.March, 8},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			at := time.Date(2026, tc.month, tc.day, 23, 30, 0, 0, loc)
			midnight := time.Date(2026, tc.month, tc.day, 1, 0, 0, 0, loc)
			nextDay := time.Date(2026, tc.month, tc.day+1, 0, 0, 0, 0, loc)
			for _, cell := range []struct {
				p          quota.Period
				start, end time.Time
			}{
				{quota.Daily, midnight, nextDay},
				{quota.Weekly, time.Date(2026, tc.month, tc.day-6, 0, 0, 0, 0, loc), nextDay},
				{quota.Monthly, time.Date(2026, tc.month, 1, 0, 0, 0, 0, loc), time.Date(2026, tc.month+1, 1, 0, 0, 0, 0, loc)},
			} {
				start, end := quota.Window(at, loc, cell.p)
				if !start.Equal(cell.start) || !end.Equal(cell.end) {
					t.Errorf("%s start/end = %s / %s; want %s / %s", cell.p, start, end, cell.start, cell.end)
				}
				_, previousEnd := quota.Window(cell.start.Add(-time.Nanosecond), loc, cell.p)
				if !previousEnd.Equal(cell.start) {
					t.Errorf("%s previous reset = %s; want %s", cell.p, previousEnd, cell.start)
				}
			}
			st := storeFor(t)
			lim := quota.Limit{Layer: "person", Currency: "USD", Period: quota.Daily, Amount: 10}
			if err := reserve(st, "first", 10, at, loc, lim); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 4; i++ {
				detail(t, reserve(st, fmt.Sprint("extra", i), 10, at, loc, lim), "person", quota.Daily, 0, nextDay)
			}
		})
	}
}

func TestNoUsageClientRefusalsReleaseOnlyConfirmedHolds(t *testing.T) {
	for _, status := range []int{400, 402, 413, 422, 408, 409} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var hits atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if hits.Add(1) == 1 {
					w.WriteHeader(status)
					fmt.Fprint(w, `{"error":{"message":"request rejected"}}`)
					return
				}
				fmt.Fprint(w, reply)
			}))
			defer up.Close()
			g := gatewayFor(t, bound(t, request, 20), catalog.New(), plugin("primary", up.URL, 1, 1))
			h := g.Handler()
			first := send(h, request, ctx)
			if first.Code != status {
				t.Fatalf("first status=%d want %d", first.Code, status)
			}
			next := send(h, request, ctx)
			wantCode, wantHits := 200, int64(2)
			if status == 408 || status == 409 {
				wantCode, wantHits = 402, 1
			}
			if next.Code != wantCode || hits.Load() != wantHits {
				t.Fatalf("retry status=%d (want %d), upstream hits=%d (want %d)", next.Code, wantCode, hits.Load(), wantHits)
			}
		})
	}
}

func TestToolBudgetCountsLiveModelHolds(t *testing.T) {
	g := gatewayFor(t, 1000, catalog.New())
	g.Cfg.ExchangeRates = map[string]float64{"CNY": 0.14}
	p, err := g.Access.PrincipalFor("alice")
	if err != nil {
		t.Fatal(err)
	}
	call := &gateway.Call{Principal: p, Capability: "tool:web-search"}
	check := func() error { return g.Bus.Serial(ctx, hooks.QuotaReserve, call) }
	now := time.Now()
	store := g.Access.SQLiteStore()
	for _, tc := range []struct {
		currency   string
		amount     int64
		wantDenied bool
	}{{"CNY", 1000, false}, {"CNY", 7140, true}, {"USD", 999, false}, {"USD", 1000, true}} {
		lim := quota.Limit{Currency: tc.currency, Period: quota.Monthly, Amount: tc.amount}
		if err := quota.Reserve(ctx, store, "live", "alice", tc.currency, tc.amount, now, time.UTC, []quota.Limit{lim}); err != nil {
			t.Fatal(err)
		}
		if err := check(); errors.Is(err, access.ErrBudget) != tc.wantDenied || !tc.wantDenied && err != nil {
			t.Errorf("currency=%s amount=%d tool check: %v; want denial=%t", tc.currency, tc.amount, err, tc.wantDenied)
		}
		if err := quota.Release(ctx, store, "live"); err != nil {
			t.Fatal(err)
		}
	}
	if err := check(); err != nil {
		t.Fatalf("tool check after releasing hold: %v", err)
	}
}
