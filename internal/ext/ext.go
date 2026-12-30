// Package ext implements Tollarch's Three-Ring typed extension pipeline v2.
//
// Extensions run in compile-time registered Go modules (Ring 1), declarative
// packs (Ring 2), or egress-governed out-of-process HTTP webhooks / OTLP sinks
// (Ring 3). Every stage has a typed signature, mandatory FailurePolicy,
// per-hook timeout, and panic containment.
package ext

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// MaxSyncTimeout caps the deadline allowed on any synchronous request-path hook.
const MaxSyncTimeout = 3000 * time.Millisecond

// DefaultSyncTimeout is applied when a registration omits an explicit timeout.
const DefaultSyncTimeout = 1000 * time.Millisecond

// FailurePolicy declares what the pipeline does when a hook errors, times out,
// or panics. There is no implicit zero value; Validate rejects unset policies.
type FailurePolicy string

const (
	// FailClosed stops the stage and denies/aborts the request.
	FailClosed FailurePolicy = "fail_closed"
	// FailOpen logs/records the hook failure and lets the stage continue.
	FailOpen FailurePolicy = "fail_open"
)

// Valid reports whether p is a recognized FailurePolicy.
func (p FailurePolicy) Valid() bool {
	return p == FailClosed || p == FailOpen
}

// Module is the Caddy-style lifecycle interface for Ring 1 compile-time Go
// modules. On config reload, the host provisions and validates a new Snapshot
// before swapping it atomically; the previous Snapshot's modules are cleaned
// up only after all in-flight requests release their reference.
type Module interface {
	ID() string
	Provision(ctx context.Context) error
	Validate() error
	Cleanup() error
}

// HookMeta carries mandatory metadata for every registered extension hook.
type HookMeta struct {
	ID      string
	Policy  FailurePolicy
	Timeout time.Duration
}

func (m HookMeta) validate(defaultPolicy FailurePolicy) (HookMeta, error) {
	if m.ID == "" {
		return m, errors.New("ext: hook ID is required")
	}
	if m.Policy == "" {
		m.Policy = defaultPolicy
	}
	if !m.Policy.Valid() {
		return m, fmt.Errorf("ext: hook %q has invalid failure policy %q", m.ID, m.Policy)
	}
	if m.Timeout < 0 {
		return m, fmt.Errorf("ext: hook %q has negative timeout %s", m.ID, m.Timeout)
	}
	if m.Timeout == 0 {
		m.Timeout = DefaultSyncTimeout
	}
	if m.Timeout > MaxSyncTimeout {
		return m, fmt.Errorf("ext: hook %q timeout %s exceeds max %s", m.ID, m.Timeout, MaxSyncTimeout)
	}
	return m, nil
}

// HookError wraps a hook failure, timeout, or recovered panic with its
// identity and FailurePolicy so callers can respond deterministically.
type HookError struct {
	Stage    string
	HookID   string
	Policy   FailurePolicy
	Panicked bool
	TimedOut bool
	Err      error
}

func (e *HookError) Error() string {
	kind := "error"
	if e.Panicked {
		kind = "panic"
	} else if e.TimedOut {
		kind = "timeout"
	}
	return fmt.Sprintf("ext: stage %s hook %q (%s) %s: %v", e.Stage, e.HookID, e.Policy, kind, e.Err)
}

func (e *HookError) Unwrap() error { return e.Err }

// runHook executes fn with a bounded timeout and panic recovery.
func runHook[T any](ctx context.Context, stage string, meta HookMeta, fn func(context.Context) (T, error)) (out T, hErr *HookError) {
	if ctx == nil {
		ctx = context.Background()
	}
	hctx, cancel := context.WithTimeout(ctx, meta.Timeout)
	defer cancel()

	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				hErr = &HookError{
					Stage:    stage,
					HookID:   meta.ID,
					Policy:   meta.Policy,
					Panicked: true,
					Err:      fmt.Errorf("%v", r),
				}
			}
		}()
		out, err = fn(hctx)
	}()
	if hErr != nil {
		return out, hErr
	}
	if err != nil {
		return out, &HookError{
			Stage:    stage,
			HookID:   meta.ID,
			Policy:   meta.Policy,
			TimedOut: errors.Is(err, context.DeadlineExceeded) || errors.Is(hctx.Err(), context.DeadlineExceeded),
			Err:      err,
		}
	}
	return out, nil
}

// Snapshot is an immutable, reference-counted extension pipeline configuration.
// In-flight requests hold a reference via Acquire/Release so config reloads
// never invoke Module.Cleanup while a 3-minute SSE stream is still running.
type Snapshot struct {
	authzNarrow     []authzEntry
	inputGuards     []inputGuardEntry
	routeNarrowers  []routeNarrowEntry
	attemptPrepares []attemptPrepareEntry
	responseHeaders []responseHeaderEntry
	streamObservers []streamObserverEntry
	streamXforms    []streamTransformEntry
	modules         []Module

	refs        atomic.Int64
	cleanupOnce sync.Once
	cleanupErr  error
	onCleanup   func(error)
}

func newSnapshot(modules []Module) *Snapshot {
	s := &Snapshot{modules: append([]Module(nil), modules...)}
	s.refs.Store(1) // owned by Pipeline until replaced
	return s
}

// Acquire increments the snapshot reference count and returns a Release func.
func (s *Snapshot) Acquire() func() {
	if s == nil {
		return func() {}
	}
	s.refs.Add(1)
	var once sync.Once
	return func() {
		once.Do(s.release)
	}
}

func (s *Snapshot) release() {
	if s == nil {
		return
	}
	if s.refs.Add(-1) == 0 {
		s.cleanupOnce.Do(func() {
			var errs []error
			for i := len(s.modules) - 1; i >= 0; i-- {
				if err := s.modules[i].Cleanup(); err != nil {
					errs = append(errs, err)
				}
			}
			s.cleanupErr = errors.Join(errs...)
			if s.onCleanup != nil {
				s.onCleanup(s.cleanupErr)
			}
		})
	}
}

// Pipeline holds the active immutable Snapshot and supports atomic reload.
type Pipeline struct {
	cur atomic.Pointer[Snapshot]
}

// NewPipeline creates a Pipeline initialized with an empty Snapshot.
func NewPipeline() *Pipeline {
	p := &Pipeline{}
	p.cur.Store(newSnapshot(nil))
	return p
}

// Acquire returns the current Snapshot and a release function that must be
// called when the request finishes.
func (p *Pipeline) Acquire() (*Snapshot, func()) {
	if p == nil {
		return nil, func() {}
	}
	for {
		s := p.cur.Load()
		if s == nil {
			return nil, func() {}
		}
		if s.refs.Load() <= 0 {
			continue
		}
		if s.refs.Add(1) > 1 {
			var once sync.Once
			return s, func() { once.Do(s.release) }
		}
		s.refs.Add(-1)
	}
}

// Swap atomically replaces the active Snapshot. The previous Snapshot's modules
// are cleaned up only after its last in-flight reference is released.
func (p *Pipeline) Swap(next *Snapshot) error {
	if p == nil {
		return errors.New("ext: nil pipeline")
	}
	if next == nil {
		next = newSnapshot(nil)
	}
	prev := p.cur.Swap(next)
	if prev != nil {
		prev.release()
	}
	return nil
}

// Close releases the pipeline's ownership reference on the active Snapshot.
func (p *Pipeline) Close() {
	if p == nil {
		return
	}
	if prev := p.cur.Swap(nil); prev != nil {
		prev.release()
	}
}
