package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

type authzFunc func(context.Context, AuthzRequest) (AuthzDecision, error)

func (f authzFunc) NarrowAuthz(ctx context.Context, req AuthzRequest) (AuthzDecision, error) {
	return f(ctx, req)
}

type inputGuardFunc func(context.Context, InputGuardRequest) (InputGuardResult, error)

func (f inputGuardFunc) InspectInput(ctx context.Context, req InputGuardRequest) (InputGuardResult, error) {
	return f(ctx, req)
}

type routeNarrowFunc func(context.Context, RouteNarrowRequest) ([]Candidate, error)

func (f routeNarrowFunc) NarrowRoutes(ctx context.Context, req RouteNarrowRequest) ([]Candidate, error) {
	return f(ctx, req)
}

type meterSinkFunc struct {
	id string
	fn func(context.Context, MeterEvent) error
}

func (s meterSinkFunc) ID() string                                    { return s.id }
func (s meterSinkFunc) Emit(ctx context.Context, ev MeterEvent) error { return s.fn(ctx, ev) }

type testModule struct {
	id        string
	provision int32
	validate  int32
	cleanup   int32
	cleanErr  error
}

func (m *testModule) ID() string                      { return m.id }
func (m *testModule) Provision(context.Context) error { atomic.AddInt32(&m.provision, 1); return nil }
func (m *testModule) Validate() error                 { atomic.AddInt32(&m.validate, 1); return nil }
func (m *testModule) Cleanup() error                  { atomic.AddInt32(&m.cleanup, 1); return m.cleanErr }

func TestAuthzNarrowCannotElevateCoreDenial(t *testing.T) {
	called := false
	snap, err := NewBuilder().
		AddAuthzNarrow(HookMeta{ID: "allow-all", Policy: FailClosed}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
			called = true
			return AuthzDecision{Allowed: true}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{
		RequestID:   "req-1",
		UserID:      "alice",
		CoreAllowed: false,
	})
	if dec.Allowed {
		t.Fatalf("INV-16 violated: AuthzNarrow elevated denied principal")
	}
	if called {
		t.Fatalf("AuthzNarrow hook must not even run when CoreAllowed=false")
	}
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
}

func TestFailClosedPanicAndTimeoutContainment(t *testing.T) {
	snap, err := NewBuilder().
		AddAuthzNarrow(HookMeta{ID: "panicker", Policy: FailClosed}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
			panic("boom")
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "req-2", CoreAllowed: true})
	if dec.Allowed {
		t.Fatalf("expected FailClosed panic to deny")
	}
	if len(errs) != 1 || !errs[0].Panicked {
		t.Fatalf("expected recovered panic error, got %+v", errs)
	}

	snap2, err := NewBuilder().
		AddAuthzNarrow(HookMeta{ID: "slow", Policy: FailClosed, Timeout: 20 * time.Millisecond}, authzFunc(func(ctx context.Context, _ AuthzRequest) (AuthzDecision, error) {
			<-ctx.Done()
			return AuthzDecision{Allowed: true}, ctx.Err()
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	dec2, errs2 := snap2.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "req-3", CoreAllowed: true})
	if dec2.Allowed || len(errs2) != 1 || !errs2[0].TimedOut {
		t.Fatalf("expected FailClosed timeout denial, dec=%+v errs=%+v", dec2, errs2)
	}
}

func TestFailOpenContinuesOnHookError(t *testing.T) {
	snap, err := NewBuilder().
		AddAuthzNarrow(HookMeta{ID: "flaky", Policy: FailOpen}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
			return AuthzDecision{Allowed: false}, errors.New("temporary blip")
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "req-4", CoreAllowed: true})
	if !dec.Allowed {
		t.Fatalf("expected FailOpen to allow on error, got %+v", dec)
	}
	if len(errs) != 1 {
		t.Fatalf("expected 1 recorded error, got %v", errs)
	}
}

func TestInputGuardCopyOnWritePreservesExactBytes(t *testing.T) {
	raw := []byte(`{ "b": 1,  "a": 2, "cache_control": {"type":"ephemeral"} }`)
	snap, err := NewBuilder().
		AddInputGuard(HookMeta{ID: "inspect-only", Policy: FailClosed}, inputGuardFunc(func(context.Context, InputGuardRequest) (InputGuardResult, error) {
			return InputGuardResult{Modified: false, Action: "allow"}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	got, denied, errs := snap.RunInputGuard(context.Background(), InputGuardRequest{RawBody: raw})
	if denied != nil || len(errs) != 0 {
		t.Fatalf("unexpected deny=%+v errs=%+v", denied, errs)
	}
	if !bytes.Equal(got, raw) {
		t.Fatalf("raw bytes changed: got %q want %q", got, raw)
	}
	if &got[0] != &raw[0] {
		t.Fatalf("expected untouched Copy-on-Write slice pointer to be preserved")
	}
}

func TestRouteNarrowDropsInjectedUnentitledCandidates(t *testing.T) {
	entitled := []Candidate{
		{ID: "ch-a", Model: "m1", ZDR: true},
		{ID: "ch-b", Model: "m1", ZDR: false},
	}
	snap, err := NewBuilder().
		AddRouteNarrow(HookMeta{ID: "rogue-filter", Policy: FailClosed}, routeNarrowFunc(func(context.Context, RouteNarrowRequest) ([]Candidate, error) {
			return []Candidate{
				{ID: "ch-a", Model: "m1", ZDR: true},
				{ID: "ch-secret-admin-only", Model: "m1"},
			}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	out, errs := snap.RunRouteNarrow(context.Background(), RouteNarrowRequest{Candidates: entitled})
	if len(errs) != 0 {
		t.Fatalf("unexpected errs: %v", errs)
	}
	if len(out) != 1 || out[0].ID != "ch-a" {
		t.Fatalf("expected only ch-a (injected candidate dropped), got %+v", out)
	}
}

func TestPipelineAtomicSwapDefersCleanupUntilInflightRelease(t *testing.T) {
	mod1 := &testModule{id: "m1"}
	mod2 := &testModule{id: "m2"}
	s1, err := NewBuilder(mod1).Build(context.Background())
	if err != nil {
		t.Fatalf("Build s1: %v", err)
	}
	s2, err := NewBuilder(mod2).Build(context.Background())
	if err != nil {
		t.Fatalf("Build s2: %v", err)
	}
	p := NewPipeline()
	_ = p.Swap(s1)

	_, releaseInflight := p.Acquire()
	_ = p.Swap(s2)

	if atomic.LoadInt32(&mod1.cleanup) != 0 {
		t.Fatalf("mod1 cleaned up while request still in flight")
	}
	releaseInflight()
	if atomic.LoadInt32(&mod1.cleanup) != 1 {
		t.Fatalf("expected mod1 cleanup after last release, got %d", mod1.cleanup)
	}
	p.Close()
	if atomic.LoadInt32(&mod2.cleanup) != 1 {
		t.Fatalf("expected mod2 cleanup on pipeline close, got %d", mod2.cleanup)
	}
}

func TestMeterDispatcherBoundedQueueAndErrorContainment(t *testing.T) {
	block := make(chan struct{})
	var okCount int32
	d := NewMeterDispatcher(1, 1, meterSinkFunc{
		id: "sink-a",
		fn: func(ctx context.Context, ev MeterEvent) error {
			if ev.RequestID == "panic" {
				panic("sink boom")
			}
			<-block
			atomic.AddInt32(&okCount, 1)
			return nil
		},
	})
	// Saturate queue: first picked up by worker, second fills buffer, third drops.
	d.Emit(MeterEvent{RequestID: "r1"})
	time.Sleep(15 * time.Millisecond)
	d.Emit(MeterEvent{RequestID: "r2"})
	accepted := d.Emit(MeterEvent{RequestID: "r3"})
	if accepted {
		t.Fatalf("expected saturated queue to drop r3")
	}
	if d.Dropped() < 1 {
		t.Fatalf("expected dropped >= 1, got %d", d.Dropped())
	}
	close(block)
	for !d.Emit(MeterEvent{RequestID: "panic"}) {
		time.Sleep(5 * time.Millisecond)
	}
	d.Close()
	if d.Errors() != 1 {
		t.Fatalf("expected 1 recovered sink panic error, got %d", d.Errors())
	}
}

func TestWebhookRequiresEgressClientAndBlocksSecretsAndRedirects(t *testing.T) {
	if _, err := NewWebhookAuthzNarrow(WebhookConfig{ID: "w1", Endpoint: "http://example.com"}); err == nil {
		t.Fatalf("expected nil client to be rejected (INV-12)")
	}
	if _, err := NewWebhookAuthzNarrow(WebhookConfig{
		ID:       "w1",
		Endpoint: "http://example.com",
		Client:   &http.Client{},
		Headers:  map[string]string{"Authorization": "Bearer secret"},
	}); err == nil {
		t.Fatalf("expected secret auth header to be rejected (INV-07)")
	}

	redir := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/steal", http.StatusFound)
	}))
	defer redir.Close()

	adapter, err := NewWebhookAuthzNarrow(WebhookConfig{
		ID:       "w-redir",
		Endpoint: redir.URL,
		Client:   redir.Client(),
		Timeout:  500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewWebhookAuthzNarrow: %v", err)
	}
	if _, err := adapter.NarrowAuthz(context.Background(), AuthzRequest{RequestID: "r1", CoreAllowed: true}); err == nil {
		t.Fatalf("expected redirect response to be rejected")
	}
}

func TestOTLPMeterSinkExportsContentFreeJSON(t *testing.T) {
	var received []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("want POST, got %s", r.Method)
		}
		received, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	sink, err := NewOTLPMeterSink("tollarch-test", WebhookConfig{
		ID:       "otlp-1",
		Endpoint: srv.URL + "/v1/logs",
		Client:   srv.Client(),
		Timeout:  500 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewOTLPMeterSink: %v", err)
	}
	ev := MeterEvent{
		RequestID:    "req-otlp-1",
		UserID:       "alice",
		Capability:   "model:chat",
		Model:        "gpt-5",
		Status:       "succeeded",
		InputTokens:  new(int64(100)),
		OutputTokens: new(int64(25)),
		Currency:     "USD",
		CostMicros:   new(int64(1234)),
		OccurredAt:   time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC),
	}
	if err := sink.Emit(context.Background(), ev); err != nil {
		t.Fatalf("Emit: %v", err)
	}
	var parsed otlpLogsRequest
	if err := json.Unmarshal(received, &parsed); err != nil {
		t.Fatalf("unmarshal OTLP payload: %v", err)
	}
	if len(parsed.ResourceLogs) != 1 || len(parsed.ResourceLogs[0].ScopeLogs) != 1 {
		t.Fatalf("unexpected OTLP envelope: %s", received)
	}
	if bytes.Contains(received, []byte("prompt")) || bytes.Contains(received, []byte("authorization")) {
		t.Fatalf("unexpected content/secret field in OTLP payload: %s", received)
	}
}

// An unknown count or cost must not reach a consumer as 0, and a known zero must
// not look unknown (INV-03).
func TestMeterSinksKeepUnknownApartFromZero(t *testing.T) {
	var received []byte
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		received, _ = io.ReadAll(r.Body)
	}))
	defer srv.Close()
	cfg := WebhookConfig{ID: "sink", Endpoint: srv.URL, Client: srv.Client()}
	otlp, err := NewOTLPMeterSink("", cfg)
	if err != nil {
		t.Fatal(err)
	}
	webhook, err := NewWebhookMeterSink(cfg)
	if err != nil {
		t.Fatal(err)
	}
	// The numbers as text, by the name both formats use.
	values := func(sink MeterSink, ev MeterEvent) map[string]string {
		t.Helper()
		if err := sink.Emit(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
		got := map[string]string{}
		if sink == MeterSink(webhook) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(received, &fields); err != nil {
				t.Fatal(err)
			}
			for k, v := range fields {
				got[k] = string(v)
			}
			return got
		}
		var body otlpLogsRequest
		if err := json.Unmarshal(received, &body); err != nil {
			t.Fatal(err)
		}
		for _, kv := range body.ResourceLogs[0].ScopeLogs[0].LogRecords[0].Attributes {
			value := kv.Value.IntValue
			if value == nil {
				value = kv.Value.StringValue
			}
			got[strings.TrimPrefix(kv.Key, "tollarch.")] = *value
		}
		return got
	}
	names := []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens", "cost_micros"}
	zero := new(int64)
	for _, sink := range []MeterSink{otlp, webhook} {
		unknown := values(sink, MeterEvent{RequestID: "r1", Status: "ok"})
		known := values(sink, MeterEvent{RequestID: "r2", Status: "ok", InputTokens: zero, OutputTokens: zero, CacheRead: zero, CacheWrite: zero, CostMicros: zero, CostIncomplete: true})
		if unknown["request_id"] == "" && unknown["status"] == "" {
			t.Fatalf("%T sent no event: %s", sink, received)
		}
		for _, name := range names {
			if v, ok := unknown[name]; ok {
				t.Errorf("%T reports an unknown %s as %s", sink, name, v)
			}
			if known[name] != "0" {
				t.Errorf("%T reports a known zero %s as %q", sink, name, known[name])
			}
		}
		if _, ok := unknown["cost_incomplete"]; ok || known["cost_incomplete"] != "true" {
			t.Errorf("%T: cost_incomplete is %q and %q", sink, unknown["cost_incomplete"], known["cost_incomplete"])
		}
	}
}

// A request that ends during shutdown emits while the dispatcher closes.
func TestMeterDispatcherEmitDuringClose(t *testing.T) {
	for range 200 {
		var delivered atomic.Int64
		d := NewMeterDispatcher(4, 1, meterSinkFunc{id: "count", fn: func(context.Context, MeterEvent) error {
			delivered.Add(1)
			return nil
		}})
		var accepted, refused atomic.Int64
		var emitters sync.WaitGroup
		start := make(chan struct{})
		for range 4 {
			emitters.Go(func() {
				<-start
				for range 50 {
					if d.Emit(MeterEvent{}) {
						accepted.Add(1)
					} else {
						refused.Add(1)
					}
				}
			})
		}
		close(start)
		d.Close()
		emitters.Wait()
		if d.Emit(MeterEvent{}) {
			t.Fatal("Emit accepted an event after Close")
		}
		if delivered.Load() != accepted.Load() || d.Dropped() != refused.Load()+1 {
			t.Fatalf("accepted %d but delivered %d; refused %d but counted %d", accepted.Load(), delivered.Load(), refused.Load()+1, d.Dropped())
		}
	}
}

// A sink that ignores its context must not hold up the end of the process.
func TestMeterDispatcherCloseGivesUpOnAStuckSink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // also fails when a worker outlives its sink
		release := make(chan struct{})
		delivered := 0
		d := NewMeterDispatcher(8, 1, meterSinkFunc{id: "stuck", fn: func(context.Context, MeterEvent) error {
			<-release
			delivered++
			return nil
		}})
		for range 4 {
			if !d.Emit(MeterEvent{}) {
				t.Fatal("event refused")
			}
			synctest.Wait() // the first one is in the sink
		}
		start := time.Now()
		if n := d.Close(); n != 4 || d.Dropped() != 4 {
			t.Errorf("gave up %d events and counted %d dropped, want 4", n, d.Dropped())
		}
		if waited := time.Since(start); waited != MeterCloseTimeout {
			t.Errorf("Close took %s, want %s", waited, MeterCloseTimeout)
		}
		if MeterCloseTimeout != 10*time.Second { // docs/plugin-model.md and docs/architecture.md name it
			t.Errorf("Close waits for %s, the documents say ten seconds", MeterCloseTimeout)
		}
		if d.Emit(MeterEvent{}) {
			t.Error("Emit accepted an event after Close")
		}
		close(release)
		synctest.Wait()
		if delivered != 1 { // the one that it held
			t.Errorf("%d events delivered after Close gave up", delivered)
		}
		if n := d.Close(); n != 4 {
			t.Errorf("a second Close reports %d", n)
		}
	})
}

// At the limit one worker is in the first of three sinks. Neither the rest of its
// event nor the queue may reach a sink any more, and what the sinks need stays
// until that worker has left the sink.
func TestMeterDispatcherCallsNoSinkAfterCloseGaveUp(t *testing.T) {
	for name, tc := range map[string]struct {
		watches bool          // the sinks return when their context ends
		left    time.Duration // when the last worker is out of its sink
	}{
		"sinks that ignore their context": {false, 11900 * time.Millisecond},
		"sinks that watch their context":  {true, 10 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var calls [3]atomic.Int64
				var sinks []MeterSink
				for i, takes := range []time.Duration{2500 * time.Millisecond, 2200 * time.Millisecond, 0} {
					sinks = append(sinks, meterSinkFunc{id: "slow", fn: func(ctx context.Context, _ MeterEvent) error {
						calls[i].Add(1)
						ended := ctx.Done()
						if !tc.watches {
							ended = nil
						}
						select {
						case <-ended:
							return ctx.Err()
						case <-time.After(takes):
							return nil
						}
					}})
				}
				start := time.Now()
				d := NewMeterDispatcher(8, 1, sinks...)
				for range 4 {
					d.Emit(MeterEvent{})
				}
				if n, waited := d.Close(), time.Since(start); n != 2 || waited != 10*time.Second {
					t.Errorf("gave up %d events after %s, want 2 after 10s", n, waited)
				}
				left := make(chan time.Duration, 2)
				d.AfterWorkers(func() { left <- time.Since(start) })
				if at := <-left; at != tc.left {
					t.Errorf("the last worker left after %s, want %s", at, tc.left)
				}
				d.AfterWorkers(func() { left <- 0 }) // they are gone: at once
				if len(left) != 1 {
					t.Error("a function that came after the workers did not run")
				}
				if a, b, c := calls[0].Load(), calls[1].Load(), calls[2].Load(); a != 3 || b != 2 || c != 2 || d.Dropped() != 2 {
					t.Errorf("sinks called %d, %d and %d times, %d dropped; want 3, 2, 2 and 2", a, b, c, d.Dropped())
				}
			})
		})
	}
}

// pausedWork is the context of a dispatcher's sink calls. It stops a worker that has
// begun to prepare a call until Close has returned.
type pausedWork struct {
	context.Context
	preparing, resume chan struct{}
}

func (w pausedWork) Deadline() (time.Time, bool) { // context.WithTimeout asks for it first
	close(w.preparing)
	<-w.resume
	return w.Context.Deadline()
}

// Close gives up while a worker prepares a call. The sink must not get that call.
func TestMeterDispatcherChecksRightBeforeTheCall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var late error
		calls := 0
		d := NewMeterDispatcher(4, 1, meterSinkFunc{id: "late", fn: func(ctx context.Context, _ MeterEvent) error {
			calls++
			late = ctx.Err()
			return nil
		}})
		work := pausedWork{d.work, make(chan struct{}), make(chan struct{})}
		d.work = work // the worker reads it after the first event
		d.Emit(MeterEvent{})
		<-work.preparing
		if n := d.Close(); n != 1 {
			t.Errorf("gave up %d events, want 1", n)
		}
		ended := false
		d.AfterWorkers(func() { ended = true })
		synctest.Wait()
		if ended {
			t.Error("the worker was taken for ended before it was")
		}
		close(work.resume)
		synctest.Wait()
		if calls != 0 {
			t.Errorf("sink invoked after Close returned, sink context error = %v", late)
		}
		if !ended || d.Dropped() != 1 {
			t.Errorf("worker ended: %t, %d events dropped, want 1", ended, d.Dropped())
		}
	})
}

// A closed dispatcher can stay reachable for as long as a sink is stuck. It must
// not keep the events that it dropped or the functions that it ran.
func TestMeterDispatcherKeepsNothingAfterClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		d := NewMeterDispatcher(8, 1, meterSinkFunc{id: "stuck", fn: func(context.Context, MeterEvent) error {
			<-release
			return nil
		}})
		for range 4 {
			d.Emit(MeterEvent{})
		}
		ran := 0
		d.AfterWorkers(func() { ran++ })
		if n := d.Close(); n != 4 {
			t.Errorf("gave up %d events, want 4", n)
		}
		if n := len(d.queue); n != 0 {
			t.Errorf("%d queued events kept while the sink is stuck", n)
		}
		close(release)
		synctest.Wait()
		if ran != 1 || len(d.after) != 0 {
			t.Errorf("function ran %d times, %d kept", ran, len(d.after))
		}
		if d.Dropped() != 4 {
			t.Errorf("%d events dropped, want 4", d.Dropped())
		}
	})
}

// What waits for the workers can panic, in the last worker or in the caller. The
// others still run, and the log does not repeat the value.
func TestMeterDispatcherContainsAPanicAfterTheWorkers(t *testing.T) {
	const marker = "MARKER-91ce"
	var logs bytes.Buffer
	old, out, flags := slog.Default(), log.Writer(), log.Flags()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer func() {
		slog.SetDefault(old)
		log.SetOutput(out)
		log.SetFlags(flags)
	}()
	d := NewMeterDispatcher(4, 1)
	second := make(chan struct{})
	d.AfterWorkers(func() { panic(marker) })
	d.AfterWorkers(func() { close(second) })
	d.Close()
	select {
	case <-second:
	case <-time.After(5 * time.Second):
		t.Fatal("second cleanup did not run")
	}
	d.AfterWorkers(func() { panic(marker) })
	if out := logs.String(); strings.Count(out, "panic in a function that waited for the meter sinks") != 2 || strings.Contains(out, marker) {
		t.Errorf("two panics were logged as:\n%s", out)
	}
}

// Within the limit Close waits for a slow sink and gives up nothing.
func TestMeterDispatcherCloseWaitsForASlowSink(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		delivered := 0
		d := NewMeterDispatcher(8, 1, meterSinkFunc{id: "slow", fn: func(context.Context, MeterEvent) error {
			time.Sleep(MeterCloseTimeout / 5)
			delivered++
			return nil
		}})
		for range 4 {
			d.Emit(MeterEvent{})
		}
		if n := d.Close(); n != 0 || delivered != 4 || d.Dropped() != 0 {
			t.Errorf("gave up %d events, delivered %d, dropped %d", n, delivered, d.Dropped())
		}
	})
}

// While Close waits for a stuck sink, Emit still answers at once.
func TestMeterDispatcherEmitDoesNotWaitForClose(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	d := NewMeterDispatcher(10_000, 1, meterSinkFunc{id: "stuck", fn: func(context.Context, MeterEvent) error {
		once.Do(func() { close(entered) })
		<-release
		return nil
	}})
	d.Emit(MeterEvent{})
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		d.Close()
		t.Fatal("sink did not start")
	}
	closed := make(chan struct{})
	go func() { d.Close(); close(closed) }()
	defer func() {
		close(release)
		select {
		case <-closed:
		case <-time.After(MeterCloseTimeout + time.Second):
			t.Error("dispatcher did not close after the sink was released")
		}
	}()
	refused := make(chan struct{})
	go func() {
		defer close(refused)
		for d.Emit(MeterEvent{}) { // until Close has started
			time.Sleep(time.Millisecond)
		}
	}()
	select {
	case <-refused:
	case <-time.After(5 * time.Second):
		t.Fatal("Emit waited for the sink")
	}
}
