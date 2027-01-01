package gateway

import (
	"github.com/caoergou/tollarch/internal/meter"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSessionQueryUsesActualLedger(t *testing.T) {
	e := setup(t)
	statsSession(t, e)
	defer e.g.Access.Close()
	if e.g.Ledger.HasStore() || e.g.Access.SQLiteStore() == nil {
		t.Fatal("expected separate access and usage storage")
	}
	row := meter.Row{Time: time.Now(), RequestID: "offline-row", Status: "denied", User: "bob", KeyID: "offline", Client: "codex", Capability: "model:mock/echo", RequestedModel: "echo", SessionSource: "header", SessionKeyHash: strings.Repeat("d", 64)}
	if err := e.g.Ledger.RecordDurable(row); err != nil {
		t.Fatal(err)
	}
	path := "/portal/api/sessions/" + row.SessionKeyHash
	if w := limitsRequest(t, e, "GET", path, "bob", "", "", 200); !strings.Contains(w.Body.String(), "offline-row") {
		t.Fatal("missing JSONL history")
	}
}

func TestSessionQueryDoesNotInferConflictingHeaders(t *testing.T) {
	e := limitsFixture(t)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 200)
	r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(slotChat))
	r.Header.Set("Authorization", "Bearer kb")
	r.Header.Set("X-Tollarch-Run-Id", "one")
	r.Header.Set("X-Tollarch-Session-Id", "two")
	r.Header.Set("User-Agent", "codex")
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	row := limitsLedgerEvent(t, e, w)
	if w.Code != 200 || row.SessionKeyHash != "" || row.Client == "" || row.KeyID == "" {
		t.Fatal("expected an uncorrelated inference call")
	}
	out := limitsRequest(t, e, "GET", "/portal/api/sessions?infer=1", "bob", "", "", 200)
	if strings.Contains(out.Body.String(), "inferred") {
		t.Fatal("conflicting task identifiers must not be grouped")
	}
}

func TestSessionQueryPartialCosts(t *testing.T) {
	var s sessionTotals
	const dims = `[{"dim":"input_tokens","quantity":5,"currency":"USD","cost":0.000005,"unit_price":0.000001},{"dim":"output_tokens","quantity":3,"price_status":"unknown"}]`
	step := addSessionEvent(t, &s, meter.LedgerEvent{RequestID: "partial", Status: "unknown", PriceSource: "unknown", CostPending: true, DimsJSON: dims, AttemptsJSON: `[{"dims":` + dims + `}]`})
	if !step.CostPending || step.Microdollars != nil {
		t.Fatal("invented a final charge")
	}
	addSessionEvent(t, &s, meter.LedgerEvent{RequestID: "pending", Status: "pending", CostPending: true, DimsJSON: dims})
	amount := int64(8)
	addSessionEvent(t, &s, meter.LedgerEvent{RequestID: "settled", Status: "error", PriceSource: "rate_card", Microdollars: &amount, Currency: "USD", DimsJSON: dims})
	s.finish()
	if s.PendingCostRows != 2 || s.CostMicrodollars["USD"] != 13 || s.MostExpensiveRequestID["USD"] != "settled" {
		t.Fatalf("lost or duplicated partial evidence %+v", s)
	}
}

func TestSessionQueryInvalidClock(t *testing.T) {
	e := limitsFixture(t)
	hash := strings.Repeat("a", 64)
	now := time.Now().UTC()
	if err := e.g.Ledger.RecordDurable(meter.Row{Time: now, RequestID: "bad-clock", User: "bob", Capability: "model:mock/echo", Status: "denied", SessionSource: "header", SessionKeyHash: hash}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.g.Access.SQLiteStore().DB().ExecContext(t.Context(), "UPDATE ledger_events SET created_at=? WHERE request_id='bad-clock'", now.Format(dayLayout)+"Tbad"); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "GET", "/portal/api/sessions", "bob", "", "", 503)
}
