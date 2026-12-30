package quota_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/gateway"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

const fixtureKey = "fixture-key"
const request = `{"model":"echo","max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`
const noOutput = `{"model":"echo","messages":[{"role":"user","content":"hello"}]}`
const reply = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`

func plugin(name, endpoint string, rate float64, priority int) *manifest.Manifest {
	p := &manifest.Manifest{ID: "model-" + name, Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: name}, Models: []string{"echo"}, Upstream: manifest.Upstream{URL: endpoint, Protocol: "openai-chat"}, Priority: priority}
	if rate >= 0 {
		p.Meter = []manifest.MeterDim{{Dim: "tokens", Price: manifest.Price{Currency: "USD", InputPerMTok: &rate, OutputPerMTok: &rate}}}
	}
	return p
}

func gatewayFor(t *testing.T, budget int, cat *catalog.Catalog, plugins ...*manifest.Manifest) *gateway.Gateway {
	t.Helper()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	cfg := &config.Config{Users: map[string]config.User{"alice": {Groups: []string{"team"}}}, Keys: []config.Key{{User: "alice", Key: fixtureKey}}, Groups: map[string]config.Group{"team": {Allow: []string{"model:*"}, Budget: map[string]float64{"USD": float64(budget) / 1e6}}}}
	led := meter.New()
	g := gateway.New(cfg, plugins, led, cat)
	if err := g.Access.UseStore(""); err != nil {
		t.Fatal(err)
	}
	if err := g.Ledger.AttachStore(g.Access.Store()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.Bus.Wait(); _ = led.Close(); _ = g.Access.Close() })
	return g
}

func send(h http.Handler, body string, ctx context.Context) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+fixtureKey)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func bound(t *testing.T, body string, output int64) int {
	t.Helper()
	wire := map[string]any{"model": "echo", "messages": []any{map[string]any{"role": "user", "content": "hello"}}}
	if strings.Contains(body, "max_tokens") {
		wire["max_tokens"] = float64(20)
	}
	in, err := quota.Input(wire)
	if err != nil {
		t.Fatal(err)
	}
	return int(in + output)
}

func TestExactlyOneFitsAndInvariantSum(t *testing.T) {
	const calls = 50
	var hits atomic.Int64
	entered, release := make(chan struct{}), make(chan struct{})
	var unblock sync.Once
	stop := func() { unblock.Do(func() { close(release) }) }
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(entered)
			<-release
		}
		fmt.Fprint(w, reply)
	}))
	defer up.Close()
	defer stop()
	budget := bound(t, request, 20)
	g := gatewayFor(t, budget, catalog.New(), plugin("primary", up.URL, 1, 1))
	h := g.Handler()
	results := make(chan *httptest.ResponseRecorder, calls)
	go func() { results <- send(h, request, ctx) }()
	select {
	case <-entered:
	case rec := <-results:
		t.Fatalf("first request did not go upstream: %d %s", rec.Code, rec.Body)
	}
	for i := 1; i < calls; i++ {
		go func() { results <- send(h, request, ctx) }()
	}
	db := g.Access.SQLiteStore().DB()
	total := func() (int, int) {
		var spent, held int
		if err := db.QueryRow(`SELECT (SELECT coalesce(sum(microdollars),0) FROM ledger_events),(SELECT coalesce(sum(amount),0) FROM quota_reservations)`).Scan(&spent, &held); err != nil {
			t.Fatal(err)
		}
		if spent+held > budget {
			t.Fatalf("spent %d + reserved %d exceed %d", spent, held, budget)
		}
		return spent, held
	}
	for i := 1; i < calls; i++ {
		rec := <-results
		if rec.Code != 402 || rec.Header().Get("X-Tollarch-Request-Id") == "" {
			t.Fatalf("concurrent request: %d %s", rec.Code, rec.Body)
		}
		total()
	}
	if spent, held := total(); hits.Load() != 1 || spent != 0 || held != budget {
		t.Fatalf("hits=%d spent=%d held=%d", hits.Load(), spent, held)
	}
	stop()
	if rec := <-results; rec.Code != 200 {
		t.Fatalf("first request: %d %s", rec.Code, rec.Body)
	}
	if spent, held := total(); hits.Load() != 1 || spent != 6 || held != 0 {
		t.Fatalf("settled hits=%d spent=%d held=%d", hits.Load(), spent, held)
	}
}

func TestOutputBoundAndUnknownPricePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, body                 string
		rate                       float64
		budget, catalogMax, status int
		message                    string
	}{
		{"request bound", request, 1, 500, 0, 200, ""},
		{"catalog bound", noOutput, 1, 500, 40, 200, ""},
		{"without limit", noOutput, -1, 0, 0, 200, ""},
		{"no bound not zero", noOutput, 1, 500, 0, 400, `"code": "request_cost_unbounded"`},
		{"unpriced refusal", request, -1, 500, 0, 503, `"code": "unpriced_model"`},
		{"long input short output", strings.Replace(strings.Replace(request, "20", "1", 1), "hello", strings.Repeat("界", 500), 1), 1, 500, 0, 402, `"code": "budget_exhausted"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); fmt.Fprint(w, reply) }))
			defer up.Close()
			cat := catalog.New()
			if tc.catalogMax > 0 {
				cat.SetModels("primary", catalog.Model{ID: "echo", MaxOutput: tc.catalogMax})
			}
			g := gatewayFor(t, tc.budget, cat, plugin("primary", up.URL, tc.rate, 1))
			rec := send(g.Handler(), tc.body, ctx)
			wantHits := int64(0)
			if tc.status == 200 {
				wantHits = 1
			}
			if rec.Code != tc.status || hits.Load() != wantHits || !strings.Contains(rec.Body.String(), tc.message) || rec.Header().Get("X-Tollarch-Request-Id") == "" {
				t.Fatalf("status=%d hits=%d body=%s", rec.Code, hits.Load(), rec.Body)
			}
		})
	}
}

func TestFailoverTopUp(t *testing.T) {
	var first, second atomic.Int64
	p := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first.Add(1)
		http.Error(w, `{"error":{"message":"busy"}}`, 429)
	}))
	defer p.Close()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { second.Add(1); fmt.Fprint(w, reply) }))
	defer s.Close()
	g := gatewayFor(t, bound(t, request, 20), catalog.New(), plugin("primary", p.URL, 1, 2), plugin("standby", s.URL, 2, 1))
	rec := send(g.Handler(), request, ctx)
	if rec.Code != 402 || first.Load() != 1 || second.Load() != 0 {
		t.Fatalf("status=%d primary=%d standby=%d body=%s", rec.Code, first.Load(), second.Load(), rec.Body)
	}
	var holds int
	if err := g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM quota_reservations`).Scan(&holds); err != nil || holds != 0 {
		t.Fatalf("rejected and uncharged request held %d reservations: %v", holds, err)
	}
}

func TestCanceledCallAfterEgressKeepsReservation(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
	}))
	defer up.Close()
	defer close(release)
	g := gatewayFor(t, bound(t, request, 20), catalog.New(), plugin("primary", up.URL, 1, 1))
	h := g.Handler()
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- send(h, request, requestCtx) }()
	select {
	case <-entered:
	case rec := <-done:
		t.Fatalf("request did not reach upstream: %d %s", rec.Code, rec.Body)
	}
	cancel()
	<-done
	if rec := send(h, request, ctx); rec.Code != 402 {
		t.Fatalf("canceled request lost reservation: %d %s", rec.Code, rec.Body)
	}
}

func TestUnknownAcceptanceKeepsReservation(t *testing.T) {
	var hits atomic.Int64
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		c, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			_ = c.Close()
		}
	}))
	defer up.Close()
	g := gatewayFor(t, bound(t, request, 20), catalog.New(), plugin("primary", up.URL, 1, 1))
	h := g.Handler()
	rec := send(h, request, ctx)
	if rec.Code != 502 {
		t.Fatalf("initial status=%d body=%s", rec.Code, rec.Body)
	}
	if next := send(h, request, ctx); next.Code != 402 || hits.Load() != 1 {
		t.Fatalf("status=%d hits=%d body=%s", next.Code, hits.Load(), next.Body)
	}
}
