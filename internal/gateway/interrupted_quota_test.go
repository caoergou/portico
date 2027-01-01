package gateway

import (
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestInterruptedEstimateCountsAgainstLimits(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		const capMicros = 10_000
		plain, key := cappedKey(t, e, "bob", "stream", capMicros)
		store := e.g.Access.SQLiteStore()
		var hits atomic.Int32
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			var held int
			if err := store.DB().QueryRowContext(r.Context(), `SELECT COUNT(*) FROM quota_reservations WHERE user_id='bob' AND currency='USD' AND amount>0`).Scan(&held); err != nil || held != 1 {
				t.Errorf("before output: %d holds, %v", held, err)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			for range 3 {
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"test\"}}]}\n\n")
			}
			// End before the usage receipt and [DONE].
		}))
		defer upstream.Close()
		postgresChannel(t, e, upstream.URL) // one USD micro-unit per input or output token
		const body = `{"model":"pg-fixture","stream":true,"messages":[{"role":"user","content":"ping"}],"max_tokens":64}`
		w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", plain, body, 200)
		row := limitsLedgerEvent(t, e, w)
		if hits.Load() != 1 || strings.Count(w.Body.String(), `"content":"test"`) != 3 || row.Status != "error" || row.UserID != "bob" || row.KeyID != key.KeyID {
			t.Fatalf("interrupted request: calls=%d status=%q user=%q key=%q body=%q", hits.Load(), row.Status, row.UserID, row.KeyID, w.Body.String())
		}
		if !row.CostEstimated || row.CostPending || row.Currency != "USD" || row.Microdollars == nil || *row.Microdollars != 4 {
			t.Fatalf("want one input and three output tokens charged: estimated=%t pending=%t currency=%q settled=%d", row.CostEstimated, row.CostPending, row.Currency, row.SettledCostMicros)
		}
		amount := *row.Microdollars
		checkInterruptedBill(t, e, row.RequestID, amount)
		var held int
		if err := store.DB().QueryRow(rebindFor(e, `SELECT COUNT(*) FROM quota_reservations WHERE request_id=?`), row.RequestID).Scan(&held); err != nil || held != 0 {
			t.Fatalf("after settlement: %d holds, %v", held, err)
		}
		ctx := t.Context()
		month := quota.Limit{Currency: "USD", Period: quota.Monthly, Amount: capMicros}
		spend, err := quota.ReadSpend(ctx, store, "bob", row.CreatedAt, quota.Calendar{Location: time.UTC}, []quota.Limit{month}, nil)
		if err != nil || len(spend) != 1 || spend[0].Spent == nil || *spend[0].Spent != amount || spend[0].Held == nil || *spend[0].Held != 0 {
			t.Fatalf("monthly spend: %+v, %v", spend, err)
		}
		var page struct{ Limits []portalSpendLimit }
		if err := json.Unmarshal(limitsRequest(t, e, "GET", portalLimitsPath, "", plain, "", 200).Body.Bytes(), &page); err != nil || len(page.Limits) != 1 {
			t.Fatalf("key limits: %+v, %v", page, err)
		}
		limit := page.Limits[0]
		if limit.Layer != "key" || limit.Spent == nil || *limit.Spent != amount || limit.Held == nil || *limit.Held != 0 || limit.Remaining == nil || *limit.Remaining != capMicros-amount {
			t.Fatalf("key limit after settlement: %+v", limit)
		}
		fits := func(need int64) error {
			return e.g.withQuotaPolicy(ctx, key, func(tx access.QuotaTx, policy quotaPolicy) error {
				_, err := e.g.checkScopedKeyAndSharedPoolsTx(ctx, tx, &Call{RequestID: "next", Principal: key, Started: row.CreatedAt}, "USD", func() (int64, error) { return need, nil }, policy)
				return err
			})
		}
		if err := fits(*limit.Remaining); err != nil {
			t.Errorf("remaining budget refused: %v", err)
		}
		if err := fits(*limit.Remaining + 1); !errors.Is(err, access.ErrBudget) {
			t.Errorf("one micro-unit over budget: %v", err)
		}
	})
}

func checkInterruptedBill(t *testing.T, e *env, id string, amount int64) {
	t.Helper()
	// Leave both reports unfiltered so a second, differently classified charge also fails.
	var bill struct {
		Count    int
		Totals   billingTotals
		Requests []struct {
			ID              string `json:"request_id"`
			State, Currency string
			Cost            *int64 `json:"cost_micros"`
		}
	}
	report := limitsRequest(t, e, "GET", "/admin/api/usage/billing?range=all", "alice", "", "", 200)
	if err := json.Unmarshal(report.Body.Bytes(), &bill); err != nil || bill.Count != 1 || len(bill.Requests) != 1 {
		t.Fatalf("want a single billed request: %s, %v", report.Body, err)
	}
	r := bill.Requests[0]
	if r.ID != id || r.State != "estimated" || r.Currency != "USD" || r.Cost == nil || *r.Cost != amount ||
		!maps.Equal(bill.Totals.SettledMicros, map[string]int64{"USD": amount}) ||
		!maps.Equal(bill.Totals.Requests, map[string]int64{"estimated": 1}) {
		t.Errorf("want one estimate of %d USD micros for %s: %s", amount, id, report.Body)
	}
	export := limitsRequest(t, e, "GET", "/admin/api/usage/export.csv", "alice", "", "", 200)
	lines, err := csv.NewReader(export.Body).ReadAll()
	if err != nil || len(lines) != 2 {
		t.Fatalf("want CSV header and one row: %d lines, %v", len(lines), err)
	}
	cols, row := indexCSVColumns(lines[0]), lines[1]
	if row[cols["x_tollarch_request_id"]] != id || row[cols["x_tollarch_cost_estimated"]] != "true" ||
		row[cols["x_tollarch_cost_pending"]] != "false" || row[cols["x_tollarch_status"]] != "error" ||
		row[cols["BillingCurrency"]] != "USD" || row[cols["BilledCost"]] != "0.000004" {
		t.Errorf("want matching estimate for %s in CSV: %v", id, lines)
	}
}
