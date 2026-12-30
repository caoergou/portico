package gateway

import (
	"bytes"
	"context"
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
