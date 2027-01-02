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

var (
	errHookPanicked          = errors.New("hook panicked")
	errModuleCleanupPanicked = errors.New("module cleanup panicked")
	errSnapshotClosed        = errors.New("extension snapshot closed")
)

type hookResult[T any] struct {
	out      T
	err      error
	panicked bool
}

// runHook executes fn with a hard timeout, panic containment, and a retained
// snapshot reference until fn returns so Module.Cleanup never races a slow hook.
func runHook[T any](s *Snapshot, ctx context.Context, stage string, meta HookMeta, fn func(context.Context) (T, error)) (T, *HookError) {
	var zero T
	if ctx == nil {
		ctx = context.Background()
	}
	hctx, cancel := context.WithTimeout(ctx, meta.Timeout)
	defer cancel()
	if err := hctx.Err(); err != nil {
		return zero, &HookError{
			Stage:    stage,
			HookID:   meta.ID,
			Policy:   meta.Policy,
			TimedOut: errors.Is(err, context.DeadlineExceeded),
			Err:      err,
		}
	}

	release, ok := s.acquire()
	if !ok {
		return zero, &HookError{
			Stage:  stage,
			HookID: meta.ID,
			Policy: meta.Policy,
			Err:    errSnapshotClosed,
		}
	}
	done := make(chan hookResult[T], 1)
	go func() {
		var res hookResult[T]
		completed := false
		// Defer order (LIFO): recover fn panics, release snapshot ref, then notify
		// caller so non-timed-out callers observe released refs before returning.
		defer func() {
			if !completed {
				res.panicked = true
				res.err = errHookPanicked
			}
			done <- res
		}()
		defer release()
		defer func() {
			if r := recover(); r != nil {
				res.panicked = true
				res.err = errHookPanicked
			}
		}()
		res.out, res.err = fn(hctx)
		completed = true
	}()

	select {
	case res := <-done:
		if res.panicked {
			return zero, &HookError{
				Stage:    stage,
				HookID:   meta.ID,
				Policy:   meta.Policy,
				Panicked: true,
				Err:      errHookPanicked,
			}
		}
		if res.err != nil {
			return res.out, &HookError{
				Stage:    stage,
				HookID:   meta.ID,
				Policy:   meta.Policy,
				TimedOut: errors.Is(res.err, context.DeadlineExceeded) || errors.Is(hctx.Err(), context.DeadlineExceeded),
				Err:      res.err,
			}
		}
		return res.out, nil
	case <-hctx.Done():
		err := hctx.Err()
		return zero, &HookError{
			Stage:    stage,
			HookID:   meta.ID,
			Policy:   meta.Policy,
			TimedOut: errors.Is(err, context.DeadlineExceeded),
			Err:      err,
		}
	}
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

	unpublished atomic.Bool
	refs        atomic.Int64
	cleanupOnce sync.Once
	cleanupErr  error
	onCleanup   func(error)
}

func newSnapshot(modules []Module) *Snapshot {
	s := &Snapshot{modules: append([]Module(nil), modules...)}
	s.refs.Store(1) // transferred to one Pipeline on the first Swap
	s.unpublished.Store(true)
	return s
}

func (s *Snapshot) acquire() (func(), bool) {
	if s == nil {
		return func() {}, true
	}
	for {
		refs := s.refs.Load()
		if refs <= 0 {
			return func() {}, false
		}
		if s.refs.CompareAndSwap(refs, refs+1) {
			var once sync.Once
			return func() {
				once.Do(s.release)
			}, true
		}
	}
}

// Acquire increments the snapshot reference count and returns a Release func.
func (s *Snapshot) Acquire() func() {
	release, _ := s.acquire()
	return release
}

// Recover one module at a time so the others still run. A panic value can
// contain private data and must not reach the host's cleanup callback.
func cleanupModule(m Module) (err error) {
	// With GODEBUG=panicnil=1 even a recovered panic can yield nil.
	// Only a normal return from Cleanup replaces the failure.
	err = errModuleCleanupPanicked
	defer func() { _ = recover() }()
	return m.Cleanup()
}

func cleanupModules(modules []Module) error {
	var errs []error
	for i := len(modules) - 1; i >= 0; i-- {
		if modules[i] == nil {
			continue
		}
		if err := cleanupModule(modules[i]); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Snapshot) release() {
	if s == nil {
		return
	}
	if s.refs.Add(-1) == 0 {
		s.cleanupOnce.Do(func() {
			s.cleanupErr = cleanupModules(s.modules)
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
	_ = p.Swap(nil)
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
		refs := s.refs.Load()
		if refs <= 0 {
			continue
		}
		if s.refs.CompareAndSwap(refs, refs+1) {
			var once sync.Once
			return s, func() { once.Do(s.release) }
		}
	}
}

// Swap atomically replaces the active Snapshot. The previous Snapshot's modules
// are cleaned up only after its last in-flight reference is released.
// Pass a fresh snapshot from Builder.Build or nil to reset the pipeline.
// A snapshot can be installed only once, even across different pipelines.
func (p *Pipeline) Swap(next *Snapshot) error {
	if p == nil {
		return errors.New("ext: nil pipeline")
	}
	if next == nil {
		next = newSnapshot(nil)
	}
	// A retired snapshot may still have request references. They do not
	// confer ownership of the original reference on another pipeline.
	if !next.unpublished.CompareAndSwap(true, false) {
		return errors.New("ext: swap requires a fresh snapshot")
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
