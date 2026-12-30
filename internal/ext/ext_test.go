package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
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
		InputTokens:  100,
		OutputTokens: 25,
		Currency:     "USD",
		CostMicros:   1234,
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
