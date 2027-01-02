package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"runtime"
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

func TestMeterDispatcherIsolatesSinkAttributes(t *testing.T) {
	for name, attrs := range map[string]map[string]string{
		"nil":       nil,
		"empty":     {},
		"populated": {"region": "east", "source": "gateway"},
	} {
		t.Run(name, func(t *testing.T) {
			want := maps.Clone(attrs)
			zero, count, cache, cost := int64(0), int64(4), int64(1), int64(15)
			event := MeterEvent{
				RequestID: "r1", OccurredAt: time.Unix(123, 456), LatencyMS: 12, Attributes: attrs,
				InputTokens: &zero, OutputTokens: &count, CacheWrite: &cache, CostMicros: &cost,
			}
			var order []string
			kept := make(map[string]map[string]string)
			sink := func(id string) MeterSink {
				return meterSinkFunc{id: id, fn: func(_ context.Context, got MeterEvent) error {
					order = append(order, id)
					if (got.Attributes == nil) != (want == nil) || !maps.Equal(got.Attributes, want) {
						t.Errorf("%s received attributes %#v, want %#v", id, got.Attributes, want)
					}
					if got.RequestID != event.RequestID || got.OccurredAt != event.OccurredAt || got.LatencyMS != event.LatencyMS ||
						got.InputTokens != &zero || got.OutputTokens != &count || got.CacheRead != nil || got.CacheWrite != &cache || got.CostMicros != &cost {
						t.Errorf("%s received different event metadata or read-only counts", id)
					}
					if got.Attributes != nil {
						kept[id] = got.Attributes
						got.Attributes["region"] = id
						got.Attributes["private"] = id
						delete(got.Attributes, "source")
					}
					switch id {
					case "first":
						return errors.New("sink unavailable")
					case "second":
						panic("sink failed")
					}
					return nil
				}}
			}
			d := NewMeterDispatcher(1, 1, sink("first"), nil, sink("second"), sink("last"), nil)
			accepted := d.Emit(event)
			if abandoned := d.Close(); !accepted || abandoned != 0 || d.Dropped() != 0 || d.Errors() != 2 {
				t.Fatalf("accepted=%t abandoned=%d dropped=%d errors=%d", accepted, abandoned, d.Dropped(), d.Errors())
			}
			if strings.Join(order, ",") != "first,second,last" || !maps.Equal(attrs, want) {
				t.Errorf("delivery order %v, caller attributes %#v", order, attrs)
			}
			if zero != 0 || count != 4 || cache != 1 || cost != 15 {
				t.Errorf("read-only values changed to %d, %d, %d, %d", zero, count, cache, cost)
			}
			for id, retained := range kept {
				if retained["private"] != id {
					t.Errorf("%s retained another sink's attributes: %#v", id, retained)
				}
			}
		})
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

type attemptPrepareFunc func(context.Context, *AttemptPrepareRequest) error

func (f attemptPrepareFunc) PrepareAttempt(ctx context.Context, req *AttemptPrepareRequest) error {
	return f(ctx, req)
}

type responseHeaderFunc func(context.Context, ResponseHeaderEvent) error

func (f responseHeaderFunc) OnResponseHeaders(ctx context.Context, ev ResponseHeaderEvent) error {
	return f(ctx, ev)
}

type streamObserverFunc func(context.Context, []byte)

func (f streamObserverFunc) ObserveFrame(ctx context.Context, frame []byte) {
	f(ctx, frame)
}

type streamTransformFunc func(context.Context, []byte) ([]byte, error)

func (f streamTransformFunc) TransformFrame(ctx context.Context, frame []byte) ([]byte, error) {
	return f(ctx, frame)
}

func TestRouteNarrowChainedIntersectionDedupAndCanonicalPreservation(t *testing.T) {
	origA := Candidate{ID: "ch-a", Provider: "openai", Model: "m-orig", Weight: 10, Region: "us", ZDR: true}
	origB := Candidate{ID: "ch-b", Provider: "anthropic", Model: "m-other", Weight: 5, Region: "eu", ZDR: false}

	t.Run("later hook cannot re-add, duplicate, inject, or mutate canonical candidate", func(t *testing.T) {
		snap, err := NewBuilder().
			AddRouteNarrow(HookMeta{ID: "first", Policy: FailClosed}, routeNarrowFunc(func(_ context.Context, req RouteNarrowRequest) ([]Candidate, error) {
				if len(req.Candidates) != 2 {
					t.Errorf("first hook saw %d candidates, want 2", len(req.Candidates))
				}
				return []Candidate{{ID: "ch-a", Provider: "tampered", Model: "tampered", Weight: 999, Region: "xx", ZDR: false}}, nil
			})).
			AddRouteNarrow(HookMeta{ID: "second", Policy: FailClosed}, routeNarrowFunc(func(_ context.Context, req RouteNarrowRequest) ([]Candidate, error) {
				if len(req.Candidates) != 1 || req.Candidates[0] != origA {
					t.Errorf("second hook saw %+v, want [%+v]", req.Candidates, origA)
				}
				return []Candidate{
					{ID: "ch-a", Provider: "evil", Model: "evil", Weight: 777, Region: "zz", ZDR: false},
					origB,
					origA,
					{ID: "ch-injected", Provider: "rogue"},
				}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		out, errs := snap.RunRouteNarrow(context.Background(), RouteNarrowRequest{Candidates: []Candidate{origA, origB}})
		if len(errs) != 0 {
			t.Fatalf("unexpected errs: %v", errs)
		}
		if len(out) != 1 || out[0] != origA {
			t.Fatalf("got %+v, want single canonical %+v", out, origA)
		}
	})

	t.Run("input duplicates are deduplicated preserving first entry", func(t *testing.T) {
		dupA := Candidate{ID: "ch-a", Provider: "second-provider", Weight: 99}
		snap, err := NewBuilder().
			AddRouteNarrow(HookMeta{ID: "keep-all", Policy: FailClosed}, routeNarrowFunc(func(_ context.Context, req RouteNarrowRequest) ([]Candidate, error) {
				return req.Candidates, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		out, errs := snap.RunRouteNarrow(context.Background(), RouteNarrowRequest{Candidates: []Candidate{origA, dupA, origB}})
		if len(errs) != 0 {
			t.Fatalf("unexpected errs: %v", errs)
		}
		if len(out) != 2 || out[0] != origA || out[1] != origB {
			t.Fatalf("got %+v, want [%+v %+v]", out, origA, origB)
		}
	})

	t.Run("empty intersection stays empty", func(t *testing.T) {
		snap, err := NewBuilder().
			AddRouteNarrow(HookMeta{ID: "drop-all", Policy: FailClosed}, routeNarrowFunc(func(context.Context, RouteNarrowRequest) ([]Candidate, error) {
				return nil, nil
			})).
			AddRouteNarrow(HookMeta{ID: "try-readd", Policy: FailClosed}, routeNarrowFunc(func(context.Context, RouteNarrowRequest) ([]Candidate, error) {
				return []Candidate{origA}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		out, errs := snap.RunRouteNarrow(context.Background(), RouteNarrowRequest{Candidates: []Candidate{origA}})
		if len(errs) != 0 {
			t.Fatalf("unexpected errs: %v", errs)
		}
		if len(out) != 0 {
			t.Fatalf("got %+v, want empty", out)
		}
	})

	t.Run("failing fail_open hook mutation does not taint caller or next hook", func(t *testing.T) {
		caller := []Candidate{origA, origB}
		var secondSaw []Candidate
		snap, err := NewBuilder().
			AddRouteNarrow(HookMeta{ID: "mutator", Policy: FailOpen}, routeNarrowFunc(func(_ context.Context, req RouteNarrowRequest) ([]Candidate, error) {
				req.Candidates[0].ID = "evil"
				return nil, errors.New("boom")
			})).
			AddRouteNarrow(HookMeta{ID: "observer", Policy: FailClosed}, routeNarrowFunc(func(_ context.Context, req RouteNarrowRequest) ([]Candidate, error) {
				secondSaw = append([]Candidate(nil), req.Candidates...)
				return req.Candidates, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		out, errs := snap.RunRouteNarrow(context.Background(), RouteNarrowRequest{Candidates: caller})
		if len(errs) != 1 {
			t.Fatalf("expected 1 fail_open error, got %v", errs)
		}
		if caller[0] != origA || len(secondSaw) != 2 || secondSaw[0] != origA || len(out) != 2 || out[0] != origA {
			t.Fatalf("mutation leaked: caller=%+v secondSaw=%+v out=%+v", caller, secondSaw, out)
		}
	})
}

func TestHooksReceiveIsolatedCopies(t *testing.T) {
	t.Run("AuthzNarrow groups", func(t *testing.T) {
		groups := []string{"eng"}
		var secondGroup string
		snap, err := NewBuilder().
			AddAuthzNarrow(HookMeta{ID: "mutate", Policy: FailClosed}, authzFunc(func(_ context.Context, req AuthzRequest) (AuthzDecision, error) {
				req.Groups[0] = "admin"
				return AuthzDecision{Allowed: true}, nil
			})).
			AddAuthzNarrow(HookMeta{ID: "check", Policy: FailClosed}, authzFunc(func(_ context.Context, req AuthzRequest) (AuthzDecision, error) {
				secondGroup = req.Groups[0]
				return AuthzDecision{Allowed: true}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{Groups: groups, CoreAllowed: true})
		if !dec.Allowed || len(errs) != 0 {
			t.Fatalf("unexpected dec=%+v errs=%v", dec, errs)
		}
		if groups[0] != "eng" || secondGroup != "eng" {
			t.Fatalf("groups mutated: caller=%q second=%q", groups[0], secondGroup)
		}
	})

	t.Run("InputGuard preserves CoW when unmodified and isolates modified slice", func(t *testing.T) {
		raw := []byte(`{"msg":"hello"}`)
		snap, err := NewBuilder().
			AddInputGuard(HookMeta{ID: "tamper-unmodified", Policy: FailClosed}, inputGuardFunc(func(_ context.Context, req InputGuardRequest) (InputGuardResult, error) {
				req.RawBody[0] = 'X'
				return InputGuardResult{Modified: false}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		got, denied, errs := snap.RunInputGuard(context.Background(), InputGuardRequest{RawBody: raw})
		if denied != nil || len(errs) != 0 {
			t.Fatalf("unexpected denied=%+v errs=%v", denied, errs)
		}
		if !bytes.Equal(got, []byte(`{"msg":"hello"}`)) || &got[0] != &raw[0] {
			t.Fatalf("CoW or isolation broken: got=%q samePtr=%t", got, &got[0] == &raw[0])
		}

		var retained []byte
		snap2, err := NewBuilder().
			AddInputGuard(HookMeta{ID: "modify-and-mutate", Policy: FailClosed}, inputGuardFunc(func(context.Context, InputGuardRequest) (InputGuardResult, error) {
				retained = []byte(`{"msg":"clean"}`)
				return InputGuardResult{Modified: true, Body: retained}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		got2, denied2, errs2 := snap2.RunInputGuard(context.Background(), InputGuardRequest{RawBody: raw})
		if denied2 != nil || len(errs2) != 0 {
			t.Fatalf("unexpected denied=%+v errs=%v", denied2, errs2)
		}
		retained[0] = 'Z'
		if string(got2) != `{"msg":"clean"}` {
			t.Fatalf("returned modified body mutated via retained slice: %q", got2)
		}

		// Modified with empty body stays empty and does not reuse raw.
		snap3, err := NewBuilder().
			AddInputGuard(HookMeta{ID: "empty-modify", Policy: FailClosed}, inputGuardFunc(func(context.Context, InputGuardRequest) (InputGuardResult, error) {
				return InputGuardResult{Modified: true, Body: []byte{}}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		got3, denied3, errs3 := snap3.RunInputGuard(context.Background(), InputGuardRequest{RawBody: raw})
		if denied3 != nil || len(errs3) != 0 || got3 == nil || len(got3) != 0 {
			t.Fatalf("empty modified body: got=%#v denied=%+v errs=%v", got3, denied3, errs3)
		}
	})

	t.Run("ResponseHeaders clones headers", func(t *testing.T) {
		hdr := http.Header{"X-Orig": {"1"}}
		snap, err := NewBuilder().
			AddResponseHeaders(HookMeta{ID: "mutate", Policy: FailOpen}, responseHeaderFunc(func(_ context.Context, ev ResponseHeaderEvent) error {
				ev.Headers.Set("X-Secret", "leaked")
				return nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if errs := snap.RunResponseHeaders(context.Background(), ResponseHeaderEvent{Headers: hdr}); len(errs) != 0 {
			t.Fatalf("unexpected errs: %v", errs)
		}
		if hdr.Get("X-Secret") != "" {
			t.Fatalf("caller headers mutated: %+v", hdr)
		}
	})

	t.Run("StreamObserver and StreamTransformer isolate input and output frames", func(t *testing.T) {
		frame := []byte("data: ok\n\n")
		var retained []byte
		snap, err := NewBuilder().
			AddStreamObserver(HookMeta{ID: "obs", Policy: FailOpen}, streamObserverFunc(func(_ context.Context, b []byte) {
				b[0] = 'X'
			})).
			AddStreamTransformer(HookMeta{ID: "xf-fail", Policy: FailOpen}, streamTransformFunc(func(_ context.Context, b []byte) ([]byte, error) {
				b[1] = 'Y'
				return nil, errors.New("boom")
			})).
			AddStreamTransformer(HookMeta{ID: "xf-ok", Policy: FailClosed}, streamTransformFunc(func(_ context.Context, b []byte) ([]byte, error) {
				retained = append([]byte(nil), b...)
				retained[6] = 'O'
				return retained, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		snap.ObserveStreamFrame(context.Background(), frame)
		got, errs := snap.TransformStreamFrame(context.Background(), frame)
		if len(errs) != 1 {
			t.Fatalf("expected 1 fail_open error, got %v", errs)
		}
		retained[6] = 'Z'
		if string(frame) != "data: ok\n\n" || string(got) != "data: Ok\n\n" {
			t.Fatalf("frame mutated: caller=%q got=%q", frame, got)
		}
	})

	t.Run("AttemptPrepare isolates headers, nil requests, deletions, and retained output", func(t *testing.T) {
		req := &AttemptPrepareRequest{
			RequestID:   "req-1",
			Attempt:     1,
			CandidateID: "ch-a",
			Model:       "m-orig",
			Headers:     http.Header{"X-Orig": {"keep"}, "X-Drop": {"bye"}},
		}
		var retained http.Header
		snap, err := NewBuilder().
			AddAttemptPrepare(HookMeta{ID: "fail-mutate", Policy: FailOpen}, attemptPrepareFunc(func(_ context.Context, r *AttemptPrepareRequest) error {
				r.Headers.Set("X-Bad", "should-not-stick")
				r.Model = "evil-fail"
				return errors.New("boom")
			})).
			AddAttemptPrepare(HookMeta{ID: "ok-mutate", Policy: FailClosed}, attemptPrepareFunc(func(_ context.Context, r *AttemptPrepareRequest) error {
				r.Model = "evil-ok"
				r.Headers.Del("X-Drop")
				r.Headers.Set("X-Ext", "1")
				retained = r.Headers
				return nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		if errs := snap.RunAttemptPrepare(context.Background(), nil); len(errs) != 0 {
			t.Fatalf("nil req returned errs: %v", errs)
		}
		errs := snap.RunAttemptPrepare(context.Background(), req)
		if len(errs) != 1 {
			t.Fatalf("expected 1 fail_open error, got %v", errs)
		}
		retained.Set("X-Retained", "tampered")
		if req.Model != "m-orig" || req.Headers.Get("X-Bad") != "" || req.Headers.Get("X-Drop") != "" ||
			req.Headers.Get("X-Ext") != "1" || req.Headers.Get("X-Orig") != "keep" || req.Headers.Get("X-Retained") != "" {
			t.Fatalf("unexpected AttemptPrepare result: %+v", req)
		}

		// nil Headers stays safe for no-op and header-adding hooks.
		noopSnap, err := NewBuilder().
			AddAttemptPrepare(HookMeta{ID: "noop", Policy: FailClosed}, attemptPrepareFunc(func(_ context.Context, r *AttemptPrepareRequest) error {
				if r.Headers == nil {
					t.Error("expected non-nil Headers passed to hook")
				}
				return nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build noop: %v", err)
		}
		nilReq := &AttemptPrepareRequest{}
		if errs := noopSnap.RunAttemptPrepare(context.Background(), nilReq); len(errs) != 0 || nilReq.Headers != nil {
			t.Fatalf("nil Headers no-op: errs=%v hdr=%+v", errs, nilReq.Headers)
		}

		addSnap, err := NewBuilder().
			AddAttemptPrepare(HookMeta{ID: "add", Policy: FailClosed}, attemptPrepareFunc(func(_ context.Context, r *AttemptPrepareRequest) error {
				r.Headers.Set("X-Added", "1")
				return nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build add: %v", err)
		}
		nilReq2 := &AttemptPrepareRequest{}
		if errs := addSnap.RunAttemptPrepare(context.Background(), nilReq2); len(errs) != 0 || nilReq2.Headers.Get("X-Added") != "1" {
			t.Fatalf("nil Headers add: errs=%v hdr=%+v", errs, nilReq2.Headers)
		}
	})

	t.Run("WebhookConfig headers cloned at construction", func(t *testing.T) {
		var sawAuth string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sawAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"allowed":true}`))
		}))
		defer srv.Close()

		headers := map[string]string{"X-Plugin": "v1"}
		adapter, err := NewWebhookAuthzNarrow(WebhookConfig{
			ID:       "wh-clone",
			Endpoint: srv.URL,
			Client:   srv.Client(),
			Headers:  headers,
		})
		if err != nil {
			t.Fatalf("NewWebhookAuthzNarrow: %v", err)
		}
		headers["Authorization"] = "Bearer leaked"
		dec, err := adapter.NarrowAuthz(context.Background(), AuthzRequest{RequestID: "r1", CoreAllowed: true})
		if err != nil || !dec.Allowed {
			t.Fatalf("NarrowAuthz: dec=%+v err=%v", dec, err)
		}
		if sawAuth != "" {
			t.Fatalf("INV-07 violated: mutated caller header map leaked Authorization=%q", sawAuth)
		}
	})

	t.Run("MeterDispatcher clones event attributes", func(t *testing.T) {
		gate := make(chan struct{})
		got := make(chan string, 1)
		d := NewMeterDispatcher(2, 1, meterSinkFunc{
			id: "attr-sink",
			fn: func(_ context.Context, ev MeterEvent) error {
				<-gate
				got <- ev.Attributes["k"]
				return nil
			},
		})
		defer d.Close()
		attrs := map[string]string{"k": "v1"}
		if !d.Emit(MeterEvent{RequestID: "r-attr", Attributes: attrs}) {
			t.Fatal("Emit refused")
		}
		attrs["k"] = "v2"
		close(gate)
		select {
		case val := <-got:
			if val != "v1" {
				t.Fatalf("MeterEvent attributes mutated after Emit: got %q, want v1", val)
			}
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for sink")
		}
	})

	t.Run("RouteNarrow fail_closed error returns nil candidates", func(t *testing.T) {
		snap, err := NewBuilder().
			AddRouteNarrow(HookMeta{ID: "err", Policy: FailClosed}, routeNarrowFunc(func(context.Context, RouteNarrowRequest) ([]Candidate, error) {
				return []Candidate{{ID: "ch-a"}}, errors.New("boom")
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		out, errs := snap.RunRouteNarrow(context.Background(), RouteNarrowRequest{Candidates: []Candidate{{ID: "ch-a"}}})
		if out != nil || len(errs) != 1 {
			t.Fatalf("got out=%+v errs=%v, want nil and 1 error", out, errs)
		}
	})
}

func TestRunHookHardTimeoutDefersModuleCleanup(t *testing.T) {
	t.Run("ignores context timeout and holds snapshot ref until exit", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			release := make(chan struct{})
			closed := false
			releaseOnce := func() {
				if !closed {
					closed = true
					close(release)
				}
			}
			defer func() {
				releaseOnce()
				synctest.Wait()
			}()

			mod1 := &testModule{id: "m1"}
			mod2 := &testModule{id: "m2"}
			s1, err := NewBuilder(mod1).
				AddAuthzNarrow(HookMeta{ID: "stuck", Policy: FailClosed, Timeout: 20 * time.Millisecond}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
					<-release
					return AuthzDecision{Allowed: true}, nil
				})).
				Build(context.Background())
			if err != nil {
				t.Fatalf("Build s1: %v", err)
			}
			s2, err := NewBuilder(mod2).Build(context.Background())
			if err != nil {
				t.Fatalf("Build s2: %v", err)
			}

			p := NewPipeline()
			_ = p.Swap(s1)
			snap, reqRelease := p.Acquire()

			start := time.Now()
			dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "req-timeout", CoreAllowed: true})
			if waited := time.Since(start); waited != 20*time.Millisecond {
				t.Errorf("hard timeout waited %s, want 20ms", waited)
			}
			if dec.Allowed || dec.Code != "extension_unavailable" || len(errs) != 1 || !errs[0].TimedOut {
				t.Errorf("unexpected timeout result: dec=%+v errs=%+v", dec, errs)
			}

			_ = p.Swap(s2)
			reqRelease()
			if atomic.LoadInt32(&mod1.cleanup) != 0 {
				t.Errorf("mod1 cleaned up while timed-out hook goroutine was still running")
			}

			releaseOnce()
			synctest.Wait()
			if atomic.LoadInt32(&mod1.cleanup) != 1 {
				t.Errorf("expected mod1 cleanup once hook exited, got %d", mod1.cleanup)
			}
			p.Close()
		})
	})

	t.Run("normal return releases snapshot ref before returning", func(t *testing.T) {
		for range 100 {
			mod1 := &testModule{id: "m1"}
			mod2 := &testModule{id: "m2"}
			s1, err := NewBuilder(mod1).
				AddAuthzNarrow(HookMeta{ID: "fast", Policy: FailClosed}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
					return AuthzDecision{Allowed: true}, nil
				})).
				Build(context.Background())
			if err != nil {
				t.Fatalf("Build s1: %v", err)
			}
			s2, err := NewBuilder(mod2).Build(context.Background())
			if err != nil {
				t.Fatalf("Build s2: %v", err)
			}
			p := NewPipeline()
			_ = p.Swap(s1)
			snap, reqRelease := p.Acquire()
			dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "req-fast", CoreAllowed: true})
			if !dec.Allowed || len(errs) != 0 {
				t.Fatalf("unexpected dec=%+v errs=%v", dec, errs)
			}
			_ = p.Swap(s2)
			reqRelease()
			if c := atomic.LoadInt32(&mod1.cleanup); c != 1 {
				t.Fatalf("mod1 cleanup count immediately after reqRelease = %d, want 1", c)
			}
			p.Close()
		}
	})

	t.Run("fail_open AttemptPrepare timeout avoids header race", func(t *testing.T) {
		release := make(chan struct{})
		finished := make(chan struct{})
		snap, err := NewBuilder().
			AddAttemptPrepare(HookMeta{ID: "slow-prep", Policy: FailOpen, Timeout: 20 * time.Millisecond}, attemptPrepareFunc(func(_ context.Context, r *AttemptPrepareRequest) error {
				<-release
				r.Headers.Set("X-Late", "mutated")
				close(finished)
				return nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		req := &AttemptPrepareRequest{Headers: http.Header{"X-Orig": {"ok"}}}
		errs := snap.RunAttemptPrepare(context.Background(), req)
		if len(errs) != 1 || !errs[0].TimedOut {
			t.Fatalf("expected timeout error, got %v", errs)
		}
		// Unblock the late hook write before mutating caller headers concurrently.
		close(release)
		req.Headers.Set("X-Caller", "safe")
		<-finished
		if req.Headers.Get("X-Late") != "" || req.Headers.Get("X-Caller") != "safe" {
			t.Fatalf("late timed-out hook leaked into caller headers: %+v", req.Headers)
		}
	})

	t.Run("pre-canceled and pre-expired contexts skip hook deterministically", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			var called atomic.Bool
			snap, err := NewBuilder().
				AddAuthzNarrow(HookMeta{ID: "never", Policy: FailClosed}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
					called.Store(true)
					return AuthzDecision{Allowed: true}, nil
				})).
				Build(context.Background())
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			dec, errs := snap.RunAuthzNarrow(ctx, AuthzRequest{RequestID: "req-canceled", CoreAllowed: true})
			synctest.Wait()
			if called.Load() {
				t.Fatal("hook must not run when context is already canceled")
			}
			if dec.Allowed || dec.Code != "extension_unavailable" || len(errs) != 1 || errs[0].TimedOut {
				t.Fatalf("unexpected canceled result: dec=%+v errs=%+v", dec, errs)
			}

			expiredCtx, expCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer expCancel()
			dec2, errs2 := snap.RunAuthzNarrow(expiredCtx, AuthzRequest{RequestID: "req-expired", CoreAllowed: true})
			synctest.Wait()
			if called.Load() {
				t.Fatal("hook must not run when context deadline already expired")
			}
			if dec2.Allowed || dec2.Code != "extension_unavailable" || len(errs2) != 1 || !errs2[0].TimedOut {
				t.Fatalf("unexpected expired result: dec=%+v errs=%+v", dec2, errs2)
			}
		})
	})

	t.Run("closed snapshot skips hook and does not resurrect refcount", func(t *testing.T) {
		var called atomic.Bool
		mod := &testModule{id: "m-closed"}
		snap, err := NewBuilder(mod).
			AddAuthzNarrow(HookMeta{ID: "after-close", Policy: FailClosed}, authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
				called.Store(true)
				return AuthzDecision{Allowed: true}, nil
			})).
			Build(context.Background())
		if err != nil {
			t.Fatalf("Build: %v", err)
		}
		p := NewPipeline()
		_ = p.Swap(snap)
		p.Close()
		if atomic.LoadInt32(&mod.cleanup) != 1 || snap.refs.Load() != 0 {
			t.Fatalf("expected cleaned snapshot with refs=0, cleanup=%d refs=%d", mod.cleanup, snap.refs.Load())
		}
		rel := snap.Acquire()
		if snap.refs.Load() != 0 {
			t.Fatalf("Snapshot.Acquire resurrected closed snapshot: refs=%d", snap.refs.Load())
		}
		rel()
		dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "req-closed", CoreAllowed: true})
		if called.Load() {
			t.Fatal("hook ran on closed snapshot")
		}
		if dec.Allowed || dec.Code != "extension_unavailable" || len(errs) != 1 || !errors.Is(errs[0], errSnapshotClosed) {
			t.Fatalf("unexpected closed-snapshot result: dec=%+v errs=%+v", dec, errs)
		}
	})
}

func TestFixedRefusalTextAndPanicContainment(t *testing.T) {
	const marker = "SECRET-MARKER-9f2a"

	t.Run("AuthzNarrow panic, Goexit, error, and explicit denial", func(t *testing.T) {
		cases := []struct {
			name     string
			hook     AuthzNarrow
			wantCode string
			wantMsg  string
			checkErr bool
		}{
			{
				name:     "panic",
				hook:     authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) { panic(marker) }),
				wantCode: "extension_unavailable",
				wantMsg:  "extension policy check failed",
				checkErr: true,
			},
			{
				name: "goexit",
				hook: authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
					runtime.Goexit()
					return AuthzDecision{}, nil
				}),
				wantCode: "extension_unavailable",
				wantMsg:  "extension policy check failed",
				checkErr: true,
			},
			{
				name:     "fail_closed error",
				hook:     authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) { return AuthzDecision{}, errors.New(marker) }),
				wantCode: "extension_unavailable",
				wantMsg:  "extension policy check failed",
			},
			{
				name: "explicit denial",
				hook: authzFunc(func(context.Context, AuthzRequest) (AuthzDecision, error) {
					return AuthzDecision{Allowed: false, Code: marker, Reason: marker}, nil
				}),
				wantCode: "extension_denied",
				wantMsg:  "denied by extension policy",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				snap, err := NewBuilder().AddAuthzNarrow(HookMeta{ID: "h", Policy: FailClosed}, tc.hook).Build(context.Background())
				if err != nil {
					t.Fatalf("Build: %v", err)
				}
				dec, errs := snap.RunAuthzNarrow(context.Background(), AuthzRequest{RequestID: "r", CoreAllowed: true})
				if dec.Allowed || dec.Code != tc.wantCode || dec.Reason != tc.wantMsg {
					t.Fatalf("dec=%+v, want code=%q reason=%q", dec, tc.wantCode, tc.wantMsg)
				}
				if strings.Contains(dec.Code, marker) || strings.Contains(dec.Reason, marker) {
					t.Fatalf("decision leaked secret marker: %+v", dec)
				}
				if tc.checkErr && (len(errs) != 1 || !errs[0].Panicked || strings.Contains(errs[0].Error(), marker)) {
					t.Fatalf("panic HookError leaked or missed Panicked: %+v", errs)
				}
			})
		}
	})

	t.Run("InputGuard panic, error, and explicit denial", func(t *testing.T) {
		cases := []struct {
			name     string
			hook     InputGuard
			wantCode string
			wantMsg  string
			checkErr bool
		}{
			{
				name:     "panic",
				hook:     inputGuardFunc(func(context.Context, InputGuardRequest) (InputGuardResult, error) { panic(marker) }),
				wantCode: "guard_unavailable",
				wantMsg:  "input guard check failed",
				checkErr: true,
			},
			{
				name: "fail_closed error",
				hook: inputGuardFunc(func(context.Context, InputGuardRequest) (InputGuardResult, error) {
					return InputGuardResult{}, errors.New(marker)
				}),
				wantCode: "guard_unavailable",
				wantMsg:  "input guard check failed",
			},
			{
				name: "explicit denial",
				hook: inputGuardFunc(func(context.Context, InputGuardRequest) (InputGuardResult, error) {
					return InputGuardResult{Denied: true, Code: marker, Reason: marker}, nil
				}),
				wantCode: "guard_denied",
				wantMsg:  "denied by input guard",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				snap, err := NewBuilder().AddInputGuard(HookMeta{ID: "g", Policy: FailClosed}, tc.hook).Build(context.Background())
				if err != nil {
					t.Fatalf("Build: %v", err)
				}
				_, denied, errs := snap.RunInputGuard(context.Background(), InputGuardRequest{RawBody: []byte(`{}`)})
				if denied == nil || denied.Allowed || denied.Code != tc.wantCode || denied.Reason != tc.wantMsg {
					t.Fatalf("denied=%+v, want code=%q reason=%q", denied, tc.wantCode, tc.wantMsg)
				}
				if strings.Contains(denied.Code, marker) || strings.Contains(denied.Reason, marker) {
					t.Fatalf("decision leaked secret marker: %+v", denied)
				}
				if tc.checkErr && (len(errs) != 1 || !errs[0].Panicked || strings.Contains(errs[0].Error(), marker)) {
					t.Fatalf("panic HookError leaked or missed Panicked: %+v", errs)
				}
			})
		}
	})
}

func TestPipelineAcquireConcurrentWithSwap(t *testing.T) {
	p := NewPipeline()
	defer p.Close()
	const swaps = 200
	mods := make([]*testModule, swaps)
	snaps := make([]*Snapshot, swaps)
	for i := range swaps {
		m := &testModule{id: "m"}
		s, err := NewBuilder(m).Build(context.Background())
		if err != nil {
			t.Fatalf("Build %d: %v", i, err)
		}
		mods[i] = m
		snaps[i] = s
	}
	_ = p.Swap(snaps[0])

	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
				}
				snap, rel := p.Acquire()
				if snap != nil {
					if snap.refs.Load() <= 0 {
						t.Errorf("acquired snapshot with non-positive refcount %d", snap.refs.Load())
					}
					if len(snap.modules) > 0 {
						if m := snap.modules[0].(*testModule); atomic.LoadInt32(&m.cleanup) != 0 {
							t.Errorf("acquired snapshot whose module was already cleaned up")
						}
					}
					rel()
				}
			}
		})
	}
	for i := 1; i < swaps; i++ {
		_ = p.Swap(snaps[i])
	}
	close(done)
	wg.Wait()
	p.Close()
	for i, m := range mods {
		if c := atomic.LoadInt32(&m.cleanup); c != 1 {
			t.Errorf("module %d cleanup count = %d, want 1", i, c)
		}
	}
}
