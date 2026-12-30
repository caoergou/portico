package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// Exercise a real denial through both stores. The user only has a small amount
// left because another call is in flight. Releasing it must not rewrite history.
func TestBudgetRecordSurvivesPolicyChange(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		hits, _ := limitsModelUpstream(t, e, true)
		now := time.Now()
		seedLimitSpend(t, e, "bob", now, 18400000)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "held-call", "bob", "USD", 1200000, now, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		pool := access.GroupSharedPool{GroupID: "eng", Name: "Research", SharedPoolEnabled: true, SharedPoolMonthlyMicros: 19600001}
		if err := e.g.Access.UpsertGroupSharedPool(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		const marker = "request-content-must-stay-out"
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(strings.Replace(limitsChat, "hello", marker, 1)))
		req.Header.Set("Authorization", "Bearer kb")
		w := httptest.NewRecorder()
		e.g.Handler().ServeHTTP(w, req)
		// Immediately follow the ID, without waiting for background listeners.
		if !limitsLedgerEvent(t, e, w).Refusal.Valid() {
			t.Fatal("missing decision when the 402 was returned")
		}
		caller := readActionable(t, w, 402, "budget_exhausted")
		if hits.Load() != 0 || caller["limit_source"] != "group_pool.month" || strings.Contains(w.Body.String(), "Research") {
			t.Fatalf("wrong refusal %s, hits=%d", w.Body, hits.Load())
		}
		if err := quota.Release(t.Context(), e.g.quotaRepo(), "held-call"); err != nil {
			t.Fatal(err)
		}
		pool.Name, pool.SharedPoolMonthlyMicros = "New group name", 40000000
		if err := e.g.Access.UpsertGroupSharedPool(t.Context(), pool); err != nil {
			t.Fatal(err)
		}
		ev := limitsLedgerEvent(t, e, w)
		if ev.Status != "denied" {
			t.Fatalf("status %q", ev.Status)
		}
		var raw string
		if err := e.g.Access.SQLiteStore().DB().QueryRow(rebindFor(e, "SELECT raw_json FROM ledger_events WHERE request_id=?"), ev.RequestID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		snapshot, err := json.Marshal(ev.Refusal)
		if err != nil || raw != `{"tollarch_budget_refusal_v1":`+string(snapshot)+"}" || strings.Contains(raw, marker) {
			t.Fatal("expected only a refusal snapshot on the ledger row")
		}
		r := meter.EventRow(ev).Refusal
		if !r.Valid() || r.Layer != "group_pool" || r.OwnerID != "eng" || r.OwnerName != "Research" ||
			r.Period != "month" || r.Currency != "USD" || r.SpentMicros == nil || *r.SpentMicros != 18400000 ||
			r.HeldMicros == nil || *r.HeldMicros != 1200000 || *r.LimitMicros != 19600001 ||
			r.NeededMicros == nil || *r.NeededMicros <= 1 || r.ResetsAt.UTC().Format(time.RFC3339Nano) != caller["resets_at"] {
			t.Fatalf("wrong snapshot %s", snapshot)
		}
		bad := strings.Replace(raw, `"layer"`, `"prompt":"unexpected","layer"`, 1)
		if _, err := e.g.Access.SQLiteStore().DB().Exec(rebindFor(e, "UPDATE ledger_events SET raw_json=? WHERE request_id=?"), bad, ev.RequestID); err != nil {
			t.Fatal(err)
		}
		if limitsLedgerEvent(t, e, w).Refusal != nil {
			t.Fatal("accepted an unrecognized record")
		}
	})
}

func TestBudgetRecordOwnLimits(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		hits, _ := limitsModelUpstream(t, e, true)
		call := func(key string) meter.LedgerEvent {
			t.Helper()
			return limitsLedgerEvent(t, e, limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, limitsChat, 402))
		}
		token, key := cappedKey(t, e, "bob", "capped", 1)
		r := call(token).Refusal
		if !r.Valid() || r.Layer != "key" || r.OwnerID != key.KeyID || r.OwnerName != key.KeyName ||
			r.Period != "total" || !r.ResetsAt.IsZero() || r.NeededMicros == nil || *r.NeededMicros <= 1 {
			t.Fatalf("key refusal %+v", r)
		}
		limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 1), 200)
		r = call("kb").Refusal
		if !r.Valid() || r.Layer != "person" || r.OwnerID != "bob" || r.Period != "month" ||
			r.ResetsAt.IsZero() || r.SpentMicros == nil || *r.SpentMicros != 0 ||
			r.HeldMicros == nil || *r.HeldMicros != 0 || r.NeededMicros == nil || *r.NeededMicros <= 1 {
			t.Fatalf("personal refusal %+v", r)
		}
		setPause(t, e, limitsMember+"bob", 1, true)
		r = call("kb").Refusal
		if !r.Valid() || !r.Paused || r.NeededMicros != nil || !r.ResetsAt.IsZero() || hits.Load() != 0 {
			t.Fatalf("pause %+v, hits %d", r, hits.Load())
		}
		// When a standby is refused after the first attempt, settle that intent.
		id, err := e.g.Ledger.BeginAttempt(t.Context(), meter.AttemptIntent{UserID: "bob", RequestID: "standby", Capability: "model:echo"})
		if err != nil {
			t.Fatal(err)
		}
		if err := e.g.Ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: id, Status: "error", ErrorCode: access.ErrBudget.Error(), Refusal: r}); err != nil {
			t.Fatal(err)
		}
		events, err := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: "standby"})
		if err != nil || len(events) != 1 || !events[0].Refusal.Valid() || !events[0].Refusal.Paused {
			t.Fatalf("lost the final refusal: %+v, %v", events, err)
		}
	})
}

// The key check comes first, but a higher-priority group limit also makes the
// video impossible. Record the group window the 402 chose, including its holds.
func TestBudgetRecordWholeLimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		videoRouteOf(t, e, "a", "openai-chat", 10, 1_000_000, 1, clipReply("openai-chat"))
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", monthly(0, 500000), 200)
		plain, _ := cappedKey(t, e, "bob", "key-80", 800000)
		at := time.Now()
		seedLimitSpend(t, e, "bob", at, 100000)
		if err := quota.Reserve(t.Context(), e.g.quotaRepo(), "other", "bob", "USD", 200000, at, time.UTC, nil); err != nil {
			t.Fatal(err)
		}
		req := clipRequests["openai-chat"]
		w := limitsRequest(t, e, "POST", req.path, "", plain, fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy"), 402)
		r := limitsLedgerEvent(t, e, w).Refusal
		if readActionable(t, w, 402, "budget_exhausted")["limit_source"] != "group.month" || !r.Valid() ||
			r.Layer != "group" || r.OwnerID != "eng" || r.SpentMicros == nil || *r.SpentMicros != 100000 || r.HeldMicros == nil ||
			*r.HeldMicros != 200000 || r.ResetsAt.IsZero() || *r.LimitMicros != 500000 || r.NeededMicros == nil || *r.NeededMicros <= 800000 {
			t.Fatalf("missing group totals for video: %+v", r)
		}
	})
}
