package gateway

import (
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/subscription"
)

func TestSubscriptionLastUnit(t *testing.T) { testSubscriptionLastUnit(t, newConsentEnv(t)) }
func TestPostgresSubscriptionLastUnit(t *testing.T) {
	testSubscriptionLastUnit(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

// Both replicas see a fresh report, then an independent client consumes the
// final unit while their calls are in flight. Only the provider can enforce
// the hard stop against all three consumers.
func testSubscriptionLastUnit(t *testing.T, e *consentEnv) {
	e.account("paid", "paygo", "studio", 0)
	e.mustEnable("paid", nil)
	e.account("plan", "subscription_quota", "studio", 10)
	e.mustEnable("plan", nil)
	e.approve("plan")
	// Exercise both callers concurrently. Only PostgreSQL permits separate
	// gateway processes to write to the same database.
	other := e
	if access.SharedByReplicas(e.g.configRepo()) {
		other = e.replica()
	}
	now := time.Now().UTC()
	r := subscription.Report{Origin: "provider_api", Entitlement: "weekly", Observed: now, ValidUntil: now.Add(time.Hour), State: "ok",
		Windows: []subscription.Window{{ID: "weekly", Kind: "fixed", Start: new(now.Add(-time.Hour)), End: new(now.Add(time.Hour)), Used: new(99.), Total: new(100.), Unit: "requests"}}}
	for _, replica := range []*consentEnv{e, other} {
		views := []reportView{{claim: "shared", Source: "week", entitlement: r.Entitlement, AccountIDs: []string{"plan"}, Usage: r.Snapshot(subscription.Report{}, now), observed: now, receipt: r.AllowanceReceipt()}}
		replica.g.combineAllowances(t.Context(), views, map[string][]allowanceMember{"shared": {{Connection: "plan", Entitlement: r.Entitlement, Enabled: true, Model: "studio", Upstream: "m"}}})
		if len(views[0].Models) != 1 || views[0].Models[0].Available == nil || *views[0].Models[0].Available != 1 || *views[0].Usage.Windows[0].Remaining != 1 {
			t.Fatal("missing final unit")
		}
	}
	if e.calls("plan")+e.calls("paid") != 0 {
		t.Fatal("reading a report sent a probe")
	}
	var unit atomic.Bool
	unit.Store(true)
	arrived := make(chan struct{}, 4)
	release := make(chan struct{})
	e.onCall["plan"] = func() bool {
		select {
		case arrived <- struct{}{}:
		default:
		}
		<-release
		return !unit.CompareAndSwap(true, false)
	}
	replies := make(chan int, 2)
	for _, replica := range []*consentEnv{e, other} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, replica.srv.URL+"/v1/chat/completions", strings.NewReader(`{"model":"studio","messages":[{"role":"user","content":"ok"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+consentBob)
		go func() {
			res, err := replica.srv.Client().Do(req)
			if err != nil {
				replies <- 0
				return
			}
			_, _ = io.Copy(io.Discard, res.Body)
			res.Body.Close()
			replies <- res.StatusCode
		}()
	}
	deadline := time.After(20 * time.Second)
	for range 2 {
		select {
		case <-arrived:
		case <-deadline:
			close(release)
			t.Fatal("both replicas must reach the simulated provider")
		}
	}
	external := unit.CompareAndSwap(true, false)
	close(release)
	for range 2 {
		code := <-replies
		if code < 400 {
			t.Fatalf("provider refusal was lost: %d", code)
		}
	}
	e.g.Bus.Wait()
	other.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 3)
	if len(rows) != 2 || rows[0].RequestID == "" || rows[0].RequestID == rows[1].RequestID || rows[1].RequestID == "" {
		t.Fatalf("expected a separate settlement for both refusals, got %d rows", len(rows))
	}
	if !external || unit.Load() || e.calls("plan") != 2 || e.calls("paid") != 0 {
		t.Fatal("stale report permitted extra usage or paid fallback")
	}
}
