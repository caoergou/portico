package gateway

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"runtime/debug"
	runtimemetrics "runtime/metrics"
	"strings"
	"testing"
	"time"
)

// Opening the overview once held every request of the period in memory, once
// for each read of the page, and ended the process. Serial: it watches the heap
// of the whole process.
func TestPageReadsHoldNoPeriodInMemory(t *testing.T) {
	const requests, text = 400, 128 << 10
	pages := []struct{ user, path string }{
		{"alice", "/admin/api/overview"}, {"alice", "/admin/api/stats/flows"}, {"alice", "/admin/api/people"}, {"alice", "/admin/api/stats/model?model=m"}, {"bob", "/portal/api/usage/daily"},
	}
	check := func(t *testing.T, e *env, series string) {
		// The weight is in the name of the key: every row has one, and it costs no decoding.
		if err := e.g.Access.Store().WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(fmt.Sprintf(`INSERT INTO ledger_events (id, request_id, user_id, key_name, capability, status, created_at, microdollars, currency, price_source)
				SELECT 'r' || n, 'r' || n, 'bob', '%s', 'model:m', 'ok', '%s', 1, 'USD', 'rate_card' FROM %s`,
				strings.Repeat("x", text), time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), series))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range pages {
			t.Run(strings.ReplaceAll(strings.Trim(tc.path, "/"), "/", "-"), func(t *testing.T) {
				var w *httptest.ResponseRecorder
				grown := liveHeapGrowth(func() { w = limitsResponse(e, http.MethodGet, tc.path, tc.user, "", "") })
				if w.Code != http.StatusOK || tc.path == "/admin/api/overview" && !strings.Contains(w.Body.String(), fmt.Sprintf(`"calls": %d`, requests)) {
					t.Fatalf("the page did not read the %d requests: HTTP %d %s", requests, w.Code, w.Body)
				}
				t.Logf("live heap grew by %d MiB", grown>>20)
				if grown > requests*text/2 {
					t.Errorf("live heap grew by %d MiB while reading %d MiB", grown>>20, requests*text>>20)
				}
			})
		}
	}
	t.Run("sqlite", func(t *testing.T) {
		e := setup(t)
		statsSession(t, e)
		if err := e.g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = e.g.Access.Close() })
		if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		check(t, e, fmt.Sprintf(`(WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < %d) SELECT n FROM seq)`, requests))
		// The last row cannot be read. A page that has added up the rows before
		// it must not show that sum.
		if err := e.g.Access.Store().WithTx(context.Background(), func(tx *sql.Tx) error {
			_, err := tx.Exec(`UPDATE ledger_events SET latency_ms = 'damaged' WHERE id = 'r99'`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, tc := range pages {
			if w := limitsResponse(e, http.MethodGet, tc.path, tc.user, "", ""); w.Code != http.StatusServiceUnavailable {
				t.Errorf("%s with a damaged row: HTTP %d %s", tc.path, w.Code, w.Body)
			}
		}
	})
	t.Run("postgres", func(t *testing.T) {
		check(t, postgresFixture(t, postgresTestDSN(t)), fmt.Sprintf("generate_series(1, %d) AS seq(n)", requests))
	})
}

// liveHeapGrowth is the largest amount by which the objects in use exceeded, during
// run, what was in use before. Garbage does not count.
func liveHeapGrowth(run func()) int64 {
	defer debug.SetGCPercent(debug.SetGCPercent(20)) // collect often, so that no peak is missed
	live := func() int64 {
		s := []runtimemetrics.Sample{{Name: "/gc/heap/live:bytes"}}
		runtimemetrics.Read(s)
		return int64(s[0].Value.Uint64())
	}
	runtime.GC()
	before, peak := live(), int64(0)
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			peak = max(peak, live())
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
			}
		}
	}()
	run()
	close(stop)
	<-stopped
	return peak - before
}

// The number of requests with an unknown cost beside a limit has no bound, so
// counting them must not keep them either. Serial, like the test above.
func TestMissingCostsHoldNoRequestInMemory(t *testing.T) {
	const requests, text = 400, 128 << 10
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", monthly(0, 90_000_000), 200)
	if err := e.g.Access.Store().WithTx(context.Background(), func(tx *sql.Tx) error {
		_, err := tx.Exec(fmt.Sprintf(`INSERT INTO ledger_events (id, request_id, user_id, capability, status, created_at, cost_pending, price_source)
			SELECT 'r' || n, 'r' || n || '%s', 'bob', 'model:m', 'ok', '%s', 1, 'unknown' FROM (WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n < %d) SELECT n FROM seq)`,
			strings.Repeat("x", text), time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"), requests))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for path, user := range map[string]string{"/admin/api/people": "alice", portalLimitsPath: "bob"} {
		var w *httptest.ResponseRecorder
		grown := liveHeapGrowth(func() { w = limitsResponse(e, http.MethodGet, path, user, "", "") })
		if want := fmt.Sprintf(`"unpriced_requests": %d`, requests); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("%s did not count the %d requests: HTTP %d %s", path, requests, w.Code, w.Body)
		}
		if grown > requests*text/2 {
			t.Errorf("%s: live heap grew by %d MiB while reading %d MiB", path, grown>>20, requests*text>>20)
		}
	}
}
