package gateway

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/ext"
	"github.com/caoergou/tollarch/internal/meter"
)

type gwAuthzFunc func(context.Context, ext.AuthzRequest) (ext.AuthzDecision, error)

func (f gwAuthzFunc) NarrowAuthz(ctx context.Context, req ext.AuthzRequest) (ext.AuthzDecision, error) {
	return f(ctx, req)
}

type gwInputFunc func(context.Context, ext.InputGuardRequest) (ext.InputGuardResult, error)

func (f gwInputFunc) InspectInput(ctx context.Context, req ext.InputGuardRequest) (ext.InputGuardResult, error) {
	return f(ctx, req)
}

type gwRouteFunc func(context.Context, ext.RouteNarrowRequest) ([]ext.Candidate, error)

func (f gwRouteFunc) NarrowRoutes(ctx context.Context, req ext.RouteNarrowRequest) ([]ext.Candidate, error) {
	return f(ctx, req)
}

type gwMeterSink struct {
	ch chan ext.MeterEvent
}

func (s *gwMeterSink) ID() string { return "test-sink" }
func (s *gwMeterSink) Emit(_ context.Context, ev ext.MeterEvent) error {
	s.ch <- ev
	return nil
}

func TestGatewayExtAuthzAndFailClosedGuards(t *testing.T) {
	cfg := testBuiltinConfig(t)
	g := NewWithRuntime(cfg, access.New(cfg), nil, meter.New(), nil, testKeyring(t), "")
	p := &access.Principal{User: "alice", KeyID: "k1"}

	// INV-16: extension cannot elevate core denial.
	snap1, err := ext.NewBuilder().
		AddAuthzNarrow(ext.HookMeta{ID: "grant-all", Policy: ext.FailClosed}, gwAuthzFunc(func(context.Context, ext.AuthzRequest) (ext.AuthzDecision, error) {
			return ext.AuthzDecision{Allowed: true}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build snap1: %v", err)
	}
	_ = g.Ext.Swap(snap1)
	if dec, _ := g.narrowAuthz(context.Background(), "req-inv16", p, "model:chat", "m1", false); dec.Allowed {
		t.Fatalf("INV-16 violated: extension elevated core denial")
	}

	// FailClosed panic denies cleanly.
	snap2, err := ext.NewBuilder().
		AddAuthzNarrow(ext.HookMeta{ID: "panic-hook", Policy: ext.FailClosed}, gwAuthzFunc(func(context.Context, ext.AuthzRequest) (ext.AuthzDecision, error) {
			panic("boom")
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build snap2: %v", err)
	}
	_ = g.Ext.Swap(snap2)
	dec, errs := g.narrowAuthz(context.Background(), "req-panic", p, "model:chat", "m1", true)
	if dec.Allowed || len(errs) != 1 || !errs[0].Panicked {
		t.Fatalf("expected FailClosed panic denial, dec=%+v errs=%+v", dec, errs)
	}
}

func TestGatewayExtInputGuardCopyOnWriteAndRouteNarrow(t *testing.T) {
	cfg := testBuiltinConfig(t)
	g := NewWithRuntime(cfg, access.New(cfg), nil, meter.New(), nil, testKeyring(t), "")
	p := &access.Principal{User: "alice"}

	raw := []byte(`{"z":1,  "a":2,"cache_control":{"type":"ephemeral"}}`)
	snap, err := ext.NewBuilder().
		AddInputGuard(ext.HookMeta{ID: "noop-inspect", Policy: ext.FailClosed}, gwInputFunc(func(context.Context, ext.InputGuardRequest) (ext.InputGuardResult, error) {
			return ext.InputGuardResult{Modified: false}, nil
		})).
		AddRouteNarrow(ext.HookMeta{ID: "inject-attempt", Policy: ext.FailClosed}, gwRouteFunc(func(context.Context, ext.RouteNarrowRequest) ([]ext.Candidate, error) {
			return []ext.Candidate{{ID: "ch-1"}, {ID: "ch-injected-unentitled"}}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	_ = g.Ext.Swap(snap)

	gotBody, denied, errs := g.inspectInputBody(context.Background(), "req-cow", p, "model:chat", "m1", raw)
	if denied != nil || len(errs) != 0 || !bytes.Equal(gotBody, raw) || &gotBody[0] != &raw[0] {
		t.Fatalf("Copy-on-Write raw bytes violated: denied=%+v errs=%+v", denied, errs)
	}

	gotRoutes, rErrs := g.narrowRouteCandidates(context.Background(), "req-rn", p, "model:chat", "m1", []ext.Candidate{{ID: "ch-1"}, {ID: "ch-2"}})
	if len(rErrs) != 0 || len(gotRoutes) != 1 || gotRoutes[0].ID != "ch-1" {
		t.Fatalf("RouteNarrow failed to drop injected candidate: %+v errs=%+v", gotRoutes, rErrs)
	}
}

func TestGatewayExtMeterDispatcher(t *testing.T) {
	cfg := testBuiltinConfig(t)
	g := NewWithRuntime(cfg, access.New(cfg), nil, meter.New(), nil, testKeyring(t), "")
	sink := &gwMeterSink{ch: make(chan ext.MeterEvent, 1)}
	g.MeterOut = ext.NewMeterDispatcher(4, 1, sink)
	defer g.MeterOut.Close()

	ev := ext.MeterEvent{
		RequestID:  "req-m1",
		UserID:     "alice",
		Capability: "model:chat",
		Status:     "succeeded",
		CostMicros: new(int64(500)),
		Currency:   "USD",
		OccurredAt: time.Now().UTC(),
	}
	if !g.emitMeterEvent(ev) {
		t.Fatalf("expected MeterEvent enqueue to succeed")
	}
	select {
	case got := <-sink.ch:
		if got.RequestID != "req-m1" || got.CostMicros == nil || *got.CostMicros != 500 {
			t.Fatalf("unexpected MeterEvent: %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatalf("timed out waiting for MeterEvent")
	}
}

func TestGatewayExtWiringClonesSlices(t *testing.T) {
	cfg := testBuiltinConfig(t)
	g := NewWithRuntime(cfg, access.New(cfg), nil, meter.New(), nil, testKeyring(t), "")
	p := &access.Principal{User: "alice", KeyID: "k1", Groups: []string{"eng"}}
	cands := []ext.Candidate{{ID: "ch-1", Model: "m1"}, {ID: "ch-2", Model: "m1"}}

	snap, err := ext.NewBuilder().
		AddAuthzNarrow(ext.HookMeta{ID: "mutate-groups", Policy: ext.FailClosed}, gwAuthzFunc(func(_ context.Context, req ext.AuthzRequest) (ext.AuthzDecision, error) {
			req.Groups[0] = "admin"
			return ext.AuthzDecision{Allowed: true}, nil
		})).
		AddRouteNarrow(ext.HookMeta{ID: "mutate-cands", Policy: ext.FailClosed}, gwRouteFunc(func(_ context.Context, req ext.RouteNarrowRequest) ([]ext.Candidate, error) {
			req.Candidates[0].ID = "evil"
			return []ext.Candidate{{ID: "ch-2"}}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	_ = g.Ext.Swap(snap)

	dec, errs := g.narrowAuthz(context.Background(), "req-clone-1", p, "model:chat", "m1", true)
	if !dec.Allowed || len(errs) != 0 {
		t.Fatalf("narrowAuthz: dec=%+v errs=%v", dec, errs)
	}
	if p.Groups[0] != "eng" {
		t.Fatalf("principal Groups mutated: got %v", p.Groups)
	}
	out, rErrs := g.narrowRouteCandidates(context.Background(), "req-clone-2", p, "model:chat", "m1", cands)
	if len(rErrs) != 0 || len(out) != 1 || out[0].ID != "ch-2" {
		t.Fatalf("narrowRouteCandidates: out=%+v errs=%v", out, rErrs)
	}
	if cands[0].ID != "ch-1" {
		t.Fatalf("caller candidates slice mutated: got %+v", cands)
	}

	// With zero RouteNarrow hooks registered, RunRouteNarrow passes req.Candidates
	// through directly; ext_wiring.go must clone it so caller mutations cannot alias.
	emptySnap, err := ext.NewBuilder().Build(context.Background())
	if err != nil {
		t.Fatalf("Build empty: %v", err)
	}
	_ = g.Ext.Swap(emptySnap)
	passthrough, pErrs := g.narrowRouteCandidates(context.Background(), "req-clone-0", p, "model:chat", "m1", cands)
	if len(pErrs) != 0 || len(passthrough) != 2 {
		t.Fatalf("0-hook narrowRouteCandidates: out=%+v errs=%v", passthrough, pErrs)
	}
	passthrough[0].ID = "mutated-by-caller"
	if cands[0].ID != "ch-1" {
		t.Fatalf("0-hook narrowRouteCandidates aliased caller slice: %+v", cands)
	}
}

type trackingExtModule struct {
	id        string
	cleanups  atomic.Int64
	cleanOnce sync.Once
	cleaned   chan struct{}
}

func newTrackingExtModule(id string) *trackingExtModule {
	return &trackingExtModule{id: id, cleaned: make(chan struct{})}
}

func (m *trackingExtModule) ID() string                      { return m.id }
func (m *trackingExtModule) Provision(context.Context) error { return nil }
func (m *trackingExtModule) Validate() error                 { return nil }
func (m *trackingExtModule) Cleanup() error {
	m.cleanups.Add(1)
	m.cleanOnce.Do(func() { close(m.cleaned) })
	return nil
}

func TestGatewayExtSnapshotHeldUntilStreamEnds(t *testing.T) {
	for _, tc := range []struct {
		name string
		role Role
	}{
		{"all", RoleAll},
		{"proxy", RoleProxy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			mod1 := newTrackingExtModule("m1")
			snap1, err := ext.NewBuilder(mod1).Build(context.Background())
			if err != nil {
				t.Fatalf("Build snap1: %v", err)
			}
			if err := e.g.Ext.Swap(snap1); err != nil {
				t.Fatalf("Swap snap1: %v", err)
			}
			snap2, err := ext.NewBuilder().Build(context.Background())
			if err != nil {
				t.Fatalf("Build snap2: %v", err)
			}

			releaseStream := make(chan struct{})
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseStream) }) }
			addPoolDeployment(t, e, "s", chatAPI, 20, func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Stream bool `json:"stream"`
				}
				raw, _ := io.ReadAll(r.Body)
				if strings.Contains(string(raw), `"stream":true`) {
					body.Stream = true
				}
				if !body.Stream {
					poolReply(chatAPI)(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-releaseStream
				_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"object\":\"chat.completion.chunk\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":1,\"total_tokens\":4}}\n\n")
				_, _ = io.WriteString(w, "data: [DONE]\n\n")
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			})
			e.g.SetRole(tc.role)

			srv := httptest.NewServer(e.g.Handler())
			defer srv.Close()
			defer release()

			req, err := http.NewRequest("POST", srv.URL+"/v1/chat/completions", strings.NewReader(`{"model":"managed/pool","messages":[{"role":"user","content":"hi"}],"stream":true}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer kb")
			req.Header.Set("Content-Type", "application/json")
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Fatalf("stream request failed: %v", err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("stream status = %d: %s", resp.StatusCode, b)
			}

			// Read until the first SSE data frame arrives so the stream is confirmed open.
			reader := bufio.NewReader(resp.Body)
			gotFirst := false
			for !gotFirst {
				line, err := reader.ReadString('\n')
				if err != nil {
					t.Fatalf("reading first SSE chunk: %v", err)
				}
				if strings.HasPrefix(line, "data: ") {
					gotFirst = true
				}
			}

			// Swapping to snap2 while stream 1 is active must NOT clean up snap1 yet.
			if err := e.g.Ext.Swap(snap2); err != nil {
				t.Fatalf("Swap snap2: %v", err)
			}
			select {
			case <-mod1.cleaned:
				t.Fatal("snap1 Module.Cleanup ran while SSE stream was still open")
			case <-time.After(50 * time.Millisecond):
			}

			// Reload must not block a concurrent non-streaming request.
			req2, err := http.NewRequest("POST", srv.URL+"/v1/chat/completions", strings.NewReader(`{"model":"managed/pool","messages":[{"role":"user","content":"ping"}]}`))
			if err != nil {
				t.Fatal(err)
			}
			req2.Header.Set("Authorization", "Bearer kb")
			req2.Header.Set("Content-Type", "application/json")
			resp2, err := srv.Client().Do(req2)
			if err != nil {
				t.Fatalf("concurrent request failed: %v", err)
			}
			_, _ = io.ReadAll(resp2.Body)
			resp2.Body.Close()
			if resp2.StatusCode != http.StatusOK {
				t.Fatalf("concurrent status = %d, want 200", resp2.StatusCode)
			}

			// Confirm snap1 is still held immediately before releasing stream 1.
			select {
			case <-mod1.cleaned:
				t.Fatal("snap1 Module.Cleanup ran before SSE stream finished")
			default:
			}

			// Release stream 1 and drain to EOF; snap1 must then clean up exactly once.
			release()
			if _, err := io.ReadAll(reader); err != nil {
				t.Fatalf("draining stream 1: %v", err)
			}
			select {
			case <-mod1.cleaned:
			case <-time.After(2 * time.Second):
				t.Fatal("snap1 Module.Cleanup did not run after SSE stream ended")
			}
			if got := mod1.cleanups.Load(); got != 1 {
				t.Fatalf("snap1 Cleanup count = %d, want 1", got)
			}
		})
	}
}

func TestGatewayExtSnapshotPinnedAcrossStagesAndGateways(t *testing.T) {
	cfg := testBuiltinConfig(t)
	g := NewWithRuntime(cfg, access.New(cfg), nil, meter.New(), nil, testKeyring(t), "")
	other := NewWithRuntime(cfg, access.New(cfg), nil, meter.New(), nil, testKeyring(t), "")
	p := &access.Principal{User: "alice", KeyID: "k1"}

	mod1 := newTrackingExtModule("m1")
	snap1, err := ext.NewBuilder(mod1).
		AddAuthzNarrow(ext.HookMeta{ID: "authz-1", Policy: ext.FailClosed}, gwAuthzFunc(func(context.Context, ext.AuthzRequest) (ext.AuthzDecision, error) {
			return ext.AuthzDecision{Allowed: true}, nil
		})).
		AddInputGuard(ext.HookMeta{ID: "input-1", Policy: ext.FailClosed}, gwInputFunc(func(context.Context, ext.InputGuardRequest) (ext.InputGuardResult, error) {
			return ext.InputGuardResult{Modified: true, Body: []byte("from-snap1")}, nil
		})).
		AddRouteNarrow(ext.HookMeta{ID: "route-1", Policy: ext.FailClosed}, gwRouteFunc(func(context.Context, ext.RouteNarrowRequest) ([]ext.Candidate, error) {
			return []ext.Candidate{{ID: "ch-1"}}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build snap1: %v", err)
	}
	if err := g.Ext.Swap(snap1); err != nil {
		t.Fatalf("Swap snap1: %v", err)
	}

	var authz2Calls atomic.Int64
	snap2, err := ext.NewBuilder().
		AddAuthzNarrow(ext.HookMeta{ID: "authz-2", Policy: ext.FailClosed}, gwAuthzFunc(func(context.Context, ext.AuthzRequest) (ext.AuthzDecision, error) {
			authz2Calls.Add(1)
			return ext.AuthzDecision{Allowed: false, Code: "denied_by_2", Reason: "snap2"}, nil
		})).
		AddInputGuard(ext.HookMeta{ID: "input-2", Policy: ext.FailClosed}, gwInputFunc(func(context.Context, ext.InputGuardRequest) (ext.InputGuardResult, error) {
			return ext.InputGuardResult{Modified: true, Body: []byte("from-snap2")}, nil
		})).
		AddRouteNarrow(ext.HookMeta{ID: "route-2", Policy: ext.FailClosed}, gwRouteFunc(func(context.Context, ext.RouteNarrowRequest) ([]ext.Candidate, error) {
			return []ext.Candidate{{ID: "ch-2"}}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build snap2: %v", err)
	}

	var otherAuthzCalls atomic.Int64
	otherSnap, err := ext.NewBuilder().
		AddAuthzNarrow(ext.HookMeta{ID: "other-authz", Policy: ext.FailClosed}, gwAuthzFunc(func(context.Context, ext.AuthzRequest) (ext.AuthzDecision, error) {
			otherAuthzCalls.Add(1)
			return ext.AuthzDecision{Allowed: false, Code: "other", Reason: "other"}, nil
		})).
		Build(context.Background())
	if err != nil {
		t.Fatalf("Build otherSnap: %v", err)
	}
	if err := other.Ext.Swap(otherSnap); err != nil {
		t.Fatalf("Swap otherSnap: %v", err)
	}

	// Swap between outer and inner withExtSnapshot: the inner wrapper must reuse
	// snap1 instead of acquiring snap2.
	swapBetween := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if err := g.Ext.Swap(snap2); err != nil {
				t.Fatalf("Swap snap2 between wrappers: %v", err)
			}
			if mod1.cleanups.Load() != 0 {
				t.Fatalf("snap1 cleaned up while outer withExtSnapshot active")
			}
			next.ServeHTTP(w, r)
		})
	}

	h := g.withExtSnapshot(swapBetween(g.withExtSnapshot(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if got := extSnapshotFrom(ctx, g.Ext); got != snap1 {
			t.Fatalf("pinned snapshot after inner wrapper = %p, want %p (snap1)", got, snap1)
		}
		if dec, errs := g.narrowAuthz(ctx, "r1", p, "model:chat", "m1", true); !dec.Allowed || len(errs) != 0 || authz2Calls.Load() != 0 {
			t.Fatalf("narrowAuthz after swap: dec=%+v errs=%v authz2=%d", dec, errs, authz2Calls.Load())
		}
		if body, denied, errs := g.inspectInputBody(ctx, "r1", p, "model:chat", "m1", []byte("orig")); denied != nil || len(errs) != 0 || string(body) != "from-snap1" {
			t.Fatalf("inspectInputBody after swap: body=%q denied=%+v errs=%v", body, denied, errs)
		}
		if routes, errs := g.narrowRouteCandidates(ctx, "r1", p, "model:chat", "m1", []ext.Candidate{{ID: "ch-1"}, {ID: "ch-2"}}); len(errs) != 0 || len(routes) != 1 || routes[0].ID != "ch-1" {
			t.Fatalf("narrowRouteCandidates after swap: routes=%+v errs=%v", routes, errs)
		}
		// A different gateway using the same context must NOT borrow g's pinned snapshot.
		if dec, errs := other.narrowAuthz(ctx, "r1", p, "model:chat", "m1", true); dec.Allowed || len(errs) != 0 || otherAuthzCalls.Load() != 1 {
			t.Fatalf("other gateway borrowed g's snapshot: dec=%+v errs=%v calls=%d", dec, errs, otherAuthzCalls.Load())
		}
	}))))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/test", nil))
	if got := mod1.cleanups.Load(); got != 1 {
		t.Fatalf("snap1 Cleanup count after request = %d, want 1", got)
	}

	// Direct non-HTTP callers without middleware still transiently acquire the latest snapshot (snap2).
	if dec, errs := g.narrowAuthz(context.Background(), "r2", p, "model:chat", "m1", true); dec.Allowed || len(errs) != 0 || authz2Calls.Load() != 1 {
		t.Fatalf("direct narrowAuthz did not use snap2: dec=%+v errs=%v calls=%d", dec, errs, authz2Calls.Load())
	}

	// After Close(), requests pass through cleanly and narrowRouteCandidates clones the slice.
	cands := []ext.Candidate{{ID: "ch-1"}, {ID: "ch-2"}}
	g.Ext.Close()
	g.withExtSnapshot(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if dec, errs := g.narrowAuthz(r.Context(), "r3", p, "model:chat", "m1", true); !dec.Allowed || len(errs) != 0 {
			t.Fatalf("closed narrowAuthz: dec=%+v errs=%v", dec, errs)
		}
		out, errs := g.narrowRouteCandidates(r.Context(), "r3", p, "model:chat", "m1", cands)
		if len(errs) != 0 || len(out) != 2 {
			t.Fatalf("closed narrowRouteCandidates: out=%+v errs=%v", out, errs)
		}
		out[0].ID = "mutated"
		if cands[0].ID != "ch-1" {
			t.Fatalf("closed narrowRouteCandidates aliased caller slice: %+v", cands)
		}
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/closed", nil))

	// nil g.Ext must also pass through and clone slices without panicking.
	nilGW := &Gateway{}
	nilGW.withExtSnapshot(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		out, errs := nilGW.narrowRouteCandidates(r.Context(), "r4", p, "model:chat", "m1", cands)
		if len(errs) != 0 || len(out) != 2 {
			t.Fatalf("nil Ext narrowRouteCandidates: out=%+v errs=%v", out, errs)
		}
		out[0].ID = "mutated-nil"
		if cands[0].ID != "ch-1" {
			t.Fatalf("nil Ext narrowRouteCandidates aliased caller slice: %+v", cands)
		}
	})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/nil", nil))
}
