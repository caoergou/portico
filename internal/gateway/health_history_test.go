package gateway

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func readHealthHistory(t *testing.T, e *env, n int) []healthHistoryEvent {
	t.Helper()
	e.g.Bus.Wait()
	var out struct {
		AsOf   time.Time `json:"as_of"`
		Events []healthHistoryEvent
	}
	getStats(t, e, "health-history", "alice", "", 200, &out)
	if out.AsOf.IsZero() || out.Events == nil || len(out.Events) != n {
		t.Fatalf("want %d changes, got %+v", n, out)
	}
	return out.Events
}

func TestHealthHistoryIsolation(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	for _, profile := range []string{"demo", "selfhost"} {
		e.g.Cfg.Profile = profile
		getStats(t, e, "health-history", "", "", 401, nil)
		getStats(t, e, "health-history", "bob", "", 403, nil)
		getStats(t, e, "health-history", "", "kb", 403, nil)
		getStats(t, e, "health-history", "", "ka", 403, nil)
		getStats(t, e, "health-history", "alice", "ka", 403, nil)
		readHealthHistory(t, e, 0)
	}
	e.g.Cfg.Profile = "demo"
	_, primary := addPoolDeployment(t, e, "a", chatAPI, 20, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) })
	backup := pricedPoolDeployment(t, e, "b", 5, poolReply(chatAPI))
	if _, err := e.g.Access.SQLiteStore().DB().Exec("DROP TABLE route_health_history"); err != nil {
		t.Fatal(err)
	}
	getStats(t, e, "health-history", "alice", "", 503, nil)
	id, _ := protocolRequest(t, e, string(chatAPI), "pool", "kb", false)
	rows := mustLedgerRecent(t, e.g.Ledger, "bob", 10)
	if primary.Load() != 1 || backup.Load() != 1 || len(rows) != 1 ||
		len(rows[0].Attempts) != 2 || rows[0].RequestID != id || rows[0].Status != "ok" ||
		math.Abs(rows[0].CostSummary().Cost["USD"]-0.000018) > 1e-12 || e.g.RouterHealth()["a"].State != HealthCooldown {
		t.Fatalf("history failure changed failover or billing: %+v", rows)
	}
}

func TestHealthHistoryTransitions(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	clock := newHealthClock(e)
	var status atomic.Int32
	status.Store(429)
	hits := statusPool(t, e, "a", &status)
	send := func(code int) string {
		t.Helper()
		w := pinnedChatRequest(t, e, "a")
		if w.Code != code {
			t.Fatalf("HTTP %d: %s", w.Code, w.Body)
		}
		return w.Header().Get("X-Tollarch-Request-Id")
	}
	first := send(429)
	clock.advance(40 * time.Second)
	if h := e.g.RouterHealth()["a"]; h.State != HealthHalfOpen {
		t.Fatal(h)
	}
	for range 2 {
		ev := readHealthHistory(t, e, 1)[0]
		if ev.State != "cooldown" || ev.RequestID != first || first == "" || ev.Name != "provider-a" || ev.Model != "pool" || !ev.Time.Equal(clock.at().Add(-40*time.Second)) {
			t.Fatal(ev)
		}
	}
	status.Store(401)
	second := send(502)
	clock.advance(DefaultCredentialPause)
	status.Store(200)
	third := send(200)
	send(200)
	rows := readHealthHistory(t, e, 3)
	if rows[0].State != "healthy" || rows[0].RequestID != third || rows[1].State != "credential_paused" || rows[1].RequestID != second || hits.Load() != 4 {
		t.Fatal(rows)
	}
}

func TestHealthHistoryNoTrace(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(403)
		fmt.Fprint(w, `{"error":{"message":"PRIVATE_STATS_MARKER"}}`)
	}))
	defer up.Close()
	if _, err := e.g.saveChannel(newGeminiTestChannel("gem", "team", "private", up.URL, 10), true); err != nil {
		t.Fatal(err)
	}
	res := doGeminiReq(t, e.requestHandler(), "POST", "/v1beta/models/team:countTokens", map[string]string{"X-Goog-Api-Key": "kb"}, `{"contents":[{"role":"user","parts":[{"text":"PRIVATE_STATS_MARKER"}]}]}`)
	if res.Code != 502 {
		t.Fatal(res.Code, res.Body.String())
	}
	ev := readHealthHistory(t, e, 1)[0]
	if ev.State != "credential_paused" || ev.Model != "team" || ev.RequestID != "" || len(mustLedgerRecent(t, e.g.Ledger, "", 10)) != 0 {
		t.Fatal(ev)
	}
}

func TestHealthHistoryOwnership(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	clock := newHealthClock(e)
	ch, _ := addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	acquire := func() func(int, error, string, bool) {
		t.Helper()
		finish, skip := e.g.router().acquireAttempt(e.g, candidate{m: ch.manifest(), deploymentID: ch.ID, revision: ch.Revision})
		if skip != nil {
			t.Fatal(skip)
		}
		return finish
	}
	first, repeat, late := acquire(), acquire(), acquire()
	first(429, nil, "1", false)
	repeat(429, nil, "1", false)
	clock.advance(time.Second)
	late(200, nil, "", false)
	acquire()(0, context.Canceled, "", true)
	stale := acquire()
	if _, err := e.g.saveChannel(ch, false); err != nil {
		t.Fatal(err)
	}
	stale(200, nil, "", false)
	if got := readHealthHistory(t, e, 1)[0]; got.State != "cooldown" {
		t.Fatal(got)
	}
}

func TestHealthHistoryBoundedWriter(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	rs := e.g.router()
	store := e.g.Access.SQLiteStore()
	addPoolDeployment(t, e, "a", chatAPI, 20, poolReply(chatAPI))
	// The writer's two-second deadline starts while we hold the database.
	// Keep host scheduling delays off that clock. The routing watchdog
	// and the timestamps used by the subsequent HTTP read stay real.
	at, blocked := time.Now(), time.After(3*time.Second)
	enqueue := func(_ *sql.Tx) error {
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := range healthQueueLimit + 1 {
				ch := &Channel{ID: "a", PublicModel: "pool"}
				if i%2 == 0 {
					ch.ConnectionID = "missing"
				}
				rs.mu.Lock()
				rs.recordHealthLocked(e.g, ch, at, HealthCooldown, "")
				rs.mu.Unlock()
			}
		}()
		select {
		case <-done:
		case <-blocked:
			return fmt.Errorf("writer blocked routing")
		}
		rs.mu.Lock()
		defer rs.mu.Unlock()
		if len(rs.history.pending) != healthQueueLimit || rs.history.dropped != 1 {
			return fmt.Errorf("unbounded history queue")
		}
		return nil
	}
	synctest.Test(t, func(t *testing.T) {
		if err := store.WithTx(t.Context(), enqueue); err != nil {
			t.Fatal(err)
		}
		e.g.Bus.Wait() // The healthWake listener drains all accepted batches.
	})
	for _, ev := range readHealthHistory(t, e, 100) {
		if ev.Name != "" {
			t.Fatalf("unknown account exposed an ID or matched an unrelated deployment: %q", ev.Name)
		}
	}
	var count int
	if err := store.DB().QueryRow("SELECT COUNT(*) FROM route_health_history").Scan(&count); err != nil || count != healthQueueLimit {
		t.Fatalf("count=%d: %v", count, err)
	}
}
