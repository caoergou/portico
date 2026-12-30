package gateway

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/pricing"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// PostgreSQL runs only when TOLLARCH_TEST_POSTGRES_URL names a server the test may create databases on.
func postgresTestDSN(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("TOLLARCH_TEST_POSTGRES_URL")
	if admin == "" {
		t.Skip("set TOLLARCH_TEST_POSTGRES_URL to run PostgreSQL integration tests")
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "tollarch_t_" + hex.EncodeToString(b[:])
	db, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if db, err := sql.Open("pgx", admin); err == nil {
			_, _ = db.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			_ = db.Close()
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

func postgresFixture(t *testing.T, dsn string) *env {
	t.Helper()
	e := setup(t)
	if err := e.g.Access.UseStore(dsn); err != nil {
		t.Fatalf("open PostgreSQL store: %v", err)
	}
	statsSession(t, e)
	t.Cleanup(func() {
		e.g.Bus.Wait()
		_ = e.g.Access.Close()
	})
	if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	if err := e.g.LoadChannels(); err != nil {
		t.Fatalf("load channels: %v", err)
	}
	return e
}

func postgresChannel(t *testing.T, e *env, base string) {
	t.Helper()
	rate := int64(1_000_000)
	ch := Channel{ID: "pg-fixture", Name: "PG fixture", Protocol: string(chatAPI), BaseURL: base + "/v1",
		PublicModel: "pg-fixture", UpstreamModel: "custom-pg-fixture", Enabled: true,
		RateCard: &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}}
	if status, _, raw := e.do("POST", "/admin/api/channels", "ka", ch); status != 201 {
		t.Fatalf("create model: %d %s", status, raw)
	}
}

const pgChat = `{"model":"pg-fixture","max_tokens":64,"messages":[{"role":"user","content":"hi"}]}`

// The main path on PostgreSQL: model setup, a priced call that settles, a cap that refuses, and state that survives a restart.
func TestPostgresMainPathSettlesLimitsAndRestarts(t *testing.T) {
	dsn := postgresTestDSN(t)
	e := postgresFixture(t, dsn)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, e, upstream.URL)
	personal, _, err := e.g.Access.CreateKey("bob", "pg-personal")
	if err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)

	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", personal, pgChat, 200)
	row := limitsLedgerEvent(t, e, w)
	if hits.Load() != 1 || row.Status != "ok" || row.CostPending || row.Microdollars == nil || *row.Microdollars != 18 {
		t.Fatalf("priced call did not settle on PostgreSQL: hits=%d row=%+v", hits.Load(), row)
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":1,"limits":[{"period":"daily","currency":"USD","amount":1}]}`, 200)
	readActionable(t, limitsResponse(e, "POST", "/v1/chat/completions", "", personal, pgChat), 402, "budget_exhausted")
	if hits.Load() != 1 {
		t.Fatalf("over-cap request reached the upstream: hits=%d", hits.Load())
	}

	restarted := postgresFixture(t, dsn)
	limitsRequest(t, restarted, "PUT", limitsGroup+"eng", "alice", "", `{"revision":2,"limits":[]}`, 200)
	w = limitsRequest(t, restarted, "POST", "/v1/chat/completions", "", personal, pgChat, 200)
	if hits.Load() != 2 {
		t.Fatalf("personal key or model did not survive a restart: hits=%d", hits.Load())
	}
	if row := limitsLedgerEvent(t, restarted, w); row.Microdollars == nil || *row.Microdollars != 18 {
		t.Fatalf("ledger after restart: %+v", row)
	}
}

// Two gateways on one database share reservations: with room for one call, twenty concurrent calls release one.
func TestPostgresConcurrentReservationsAcrossReplicas(t *testing.T) {
	dsn := postgresTestDSN(t)
	a := postgresFixture(t, dsn)
	var hits, ok, refused atomic.Int32
	// Hold the admitted call open until every other call is decided, so settlement cannot free room mid-race.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		deadline := time.Now().Add(20 * time.Second)
		for refused.Load()+hits.Load() < 20 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, a, upstream.URL)
	b := postgresFixture(t, dsn)
	// One bounded call reserves about 150 microdollars (body bytes plus 64 output tokens); 200 leaves room for one.
	limitsRequest(t, a, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":200}]}`, 200)

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(e *env) {
			defer wg.Done()
			w := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", pgChat)
			switch {
			case w.Code == 200:
				ok.Add(1)
			case w.Code == 402 && strings.Contains(w.Body.String(), "budget_exhausted"):
				refused.Add(1)
			default:
				t.Errorf("unexpected response %d %s", w.Code, w.Body)
			}
		}(map[bool]*env{true: a, false: b}[i%2 == 0])
	}
	wg.Wait()
	if ok.Load() != 1 || refused.Load() != 19 || hits.Load() != 1 {
		t.Fatalf("shared cap over-released: ok=%d refused=%d hits=%d", ok.Load(), refused.Load(), hits.Load())
	}
}

// A personal key created on one replica authenticates on another without a restart.
func TestPostgresPersonalKeySharedAcrossReplicas(t *testing.T) {
	dsn := postgresTestDSN(t)
	a := postgresFixture(t, dsn)
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, a, upstream.URL)
	b := postgresFixture(t, dsn)
	personal, _, err := a.g.Access.CreateKey("bob", "shared-personal")
	if err != nil {
		t.Fatal(err)
	}
	w := limitsResponse(b, "POST", "/v1/chat/completions", "", personal, pgChat)
	if w.Code != 200 || hits.Load() != 1 {
		t.Fatalf("key created on replica A rejected on replica B: %d %s hits=%d", w.Code, w.Body, hits.Load())
	}
}

// A replica starting while another has an in-flight request must not reset that request's
// pending ledger row to unknown (which would break its settlement and lose the spend).
func TestPostgresStartupDoesNotClobberInFlightPending(t *testing.T) {
	dsn := postgresTestDSN(t)
	a := postgresFixture(t, dsn)
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	var hits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		reached <- struct{}{}
		<-release
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, a, upstream.URL)

	var resp *httptest.ResponseRecorder
	finished := make(chan struct{})
	go func() { resp = limitsResponse(a, "POST", "/v1/chat/completions", "", "kb", pgChat); close(finished) }()
	// LIFO: unblock and drain the goroutine before a's cleanup closes the store / drops the database,
	// so a failed assertion (e.g. replica B's fixture) never races settlement against teardown.
	t.Cleanup(func() { unblock(); <-finished })
	select {
	case <-reached: // the pending intent row now exists and the upstream call is in flight
	case <-finished:
		t.Fatalf("request finished before reaching upstream: %d %s", resp.Code, resp.Body)
	case <-time.After(15 * time.Second):
		t.Fatal("request never reached upstream")
	}

	// Replica B attaches to the same database while A's request is still pending.
	b := postgresFixture(t, dsn)
	_ = b
	unblock()
	<-finished
	if resp.Code != 200 {
		t.Fatalf("in-flight request failed after a second replica attached: %d %s", resp.Code, resp.Body)
	}
	if hits.Load() != 1 {
		t.Fatalf("upstream hits = %d, want 1", hits.Load())
	}
	row := limitsLedgerEvent(t, a, resp)
	if row.Status != "ok" || row.CostPending || row.Microdollars == nil || *row.Microdollars != 18 {
		t.Fatalf("second replica's startup clobbered the in-flight settlement: %+v", row)
	}
}

// A stale pending row (older than the hold duration, e.g. orphaned by a crashed replica) is
// reaped to unknown on PostgreSQL startup; the in-flight regression above proves fresh rows are not.
func TestPostgresStartupReapsStalePendingOnly(t *testing.T) {
	dsn := postgresTestDSN(t)
	a := postgresFixture(t, dsn)
	reached := make(chan struct{}, 1)
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached <- struct{}{}
		<-release
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(upstream.Close)
	postgresChannel(t, a, upstream.URL)
	var resp *httptest.ResponseRecorder
	finished := make(chan struct{})
	go func() { resp = limitsResponse(a, "POST", "/v1/chat/completions", "", "kb", pgChat); close(finished) }()
	// LIFO: unblock and drain the goroutine before a's cleanup closes the store / drops the database.
	t.Cleanup(func() { unblock(); <-finished })
	select {
	case <-reached:
	case <-finished:
		t.Fatalf("request finished before reaching upstream: %d %s", resp.Code, resp.Body)
	case <-time.After(15 * time.Second):
		t.Fatal("request never reached upstream")
	}
	st := a.g.Access.SQLiteStore()
	const layout = "2006-01-02T15:04:05.000000000Z"
	ctx := context.Background()
	// Age the pending row past the hold duration, simulating a crashed replica's orphan.
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE ledger_events SET created_at=? WHERE status='pending'`, time.Now().Add(-25*time.Hour).UTC().Format(layout))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A new replica attaching must reap the stale row to unknown.
	_ = postgresFixture(t, dsn)
	var status string
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT status FROM ledger_events LIMIT 1`).Scan(&status)
	}); err != nil {
		t.Fatal(err)
	}
	if status != "unknown" {
		t.Fatalf("stale pending row not reaped on startup: status=%s", status)
	}
}
