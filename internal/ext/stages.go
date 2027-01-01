package ext

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// AuthzRequest carries non-secret authorization context to AuthzNarrow hooks.
// Core INV-09 authorization MUST already have run before calling this stage.
type AuthzRequest struct {
	RequestID  string
	UserID     string
	KeyID      string
	Groups     []string
	Capability string
	Model      string
	// CoreAllowed reflects the core INV-09 decision. AuthzNarrow can never
	// elevate CoreAllowed=false to true (INV-16).
	CoreAllowed bool
}

// AuthzDecision is the restrictive-only return type of AuthzNarrow.
type AuthzDecision struct {
	Allowed bool
	Code    string
	Reason  string
}

// AuthzNarrow is Stage 1 (Per-Request, default FailClosed). It can only narrow
// access after core INV-09 authorization.
type AuthzNarrow interface {
	NarrowAuthz(ctx context.Context, req AuthzRequest) (AuthzDecision, error)
}

type authzEntry struct {
	meta HookMeta
	hook AuthzNarrow
}

// InputGuardRequest carries raw request bytes for Stage 2 inspection or redaction.
type InputGuardRequest struct {
	RequestID  string
	UserID     string
	Capability string
	Model      string
	RawBody    []byte
}

// InputGuardResult uses Copy-on-Write semantics. When Modified is false, the
// pipeline preserves the exact original RawBody slice byte-for-byte (protecting
// Prompt Cache prefixes, cache_control, and thinking.signature).
type InputGuardResult struct {
	Modified bool
	Body     []byte
	Denied   bool
	Code     string
	Reason   string
	Action   string
}

// InputGuard is Stage 2 (Per-Request, default FailClosed).
type InputGuard interface {
	InspectInput(ctx context.Context, req InputGuardRequest) (InputGuardResult, error)
}

type inputGuardEntry struct {
	meta HookMeta
	hook InputGuard
}

// Candidate summarizes one already-entitled routing candidate for Stage 4.
type Candidate struct {
	ID       string
	Provider string
	Model    string
	Weight   int
	Region   string
	ZDR      bool
}

// RouteNarrowRequest carries the entitled candidate pool from a single INV-15
// routing snapshot.
type RouteNarrowRequest struct {
	RequestID  string
	UserID     string
	Capability string
	Model      string
	Candidates []Candidate
}

// RouteNarrow is Stage 4 (Per-Request, default FailClosed). It may filter or
// reorder already-entitled candidates; canonical candidate fields (including
// Weight) are preserved by the runner, and any unknown or duplicate candidate
// ID is dropped.
type RouteNarrow interface {
	NarrowRoutes(ctx context.Context, req RouteNarrowRequest) ([]Candidate, error)
}

type routeNarrowEntry struct {
	meta HookMeta
	hook RouteNarrow
}

// AttemptPrepareRequest carries mutable per-attempt data BEFORE the immutable
// credential/SigV4 signing seal executes. No hook runs after signing.
type AttemptPrepareRequest struct {
	RequestID   string
	Attempt     int
	CandidateID string
	Model       string
	Headers     http.Header
}

// AttemptPrepare is Stage 5 (Per-Upstream-Attempt, default FailClosed).
type AttemptPrepare interface {
	PrepareAttempt(ctx context.Context, req *AttemptPrepareRequest) error
}

type attemptPrepareEntry struct {
	meta HookMeta
	hook AttemptPrepare
}

// ResponseHeaderEvent is the final pre-commit checkpoint before SSE headers flush.
type ResponseHeaderEvent struct {
	RequestID   string
	Attempt     int
	CandidateID string
	StatusCode  int
	Headers     http.Header
}

// ResponseHeadersHook is Stage 6a (Per-Upstream-Attempt, default FailOpen).
type ResponseHeadersHook interface {
	OnResponseHeaders(ctx context.Context, ev ResponseHeaderEvent) error
}

type responseHeaderEntry struct {
	meta HookMeta
	hook ResponseHeadersHook
}

// StreamObserver is Stage 6b (read-only SSE frame observer; receives a cloned
// copy of each frame so observers cannot mutate caller bytes).
type StreamObserver interface {
	ObserveFrame(ctx context.Context, frame []byte)
}

type streamObserverEntry struct {
	meta HookMeta
	hook StreamObserver
}

// StreamTransformer is Stage 6c (opt-in sliding-window frame rewriter, e.g.
// active token restoration such as GUARD1b).
type StreamTransformer interface {
	TransformFrame(ctx context.Context, frame []byte) ([]byte, error)
}

type streamTransformEntry struct {
	meta HookMeta
	hook StreamTransformer
}

// MeterEvent is the immutable, content-free post-settlement event emitted in
// Stage 7 (INV-08 NO-CONTENT-AT-REST: never contains prompt/reply text or secrets).
//
// A nil token count or cost is unknown and is left out of what a sink sends. A
// pointer to 0 is a known zero (INV-03). Sinks share the pointers: never write
// through them. Model is a name from the configuration, never the requested one:
// with a wildcard alias the caller writes part of that.
type MeterEvent struct {
	RequestID    string `json:"request_id"`
	UserID       string `json:"user_id"`
	KeyID        string `json:"key_id,omitempty"`
	Capability   string `json:"capability"`
	Model        string `json:"model,omitempty"`
	ChannelID    string `json:"channel_id,omitempty"`
	Status       string `json:"status"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	InputTokens  *int64 `json:"input_tokens,omitempty"`
	OutputTokens *int64 `json:"output_tokens,omitempty"`
	CacheRead    *int64 `json:"cache_read_tokens,omitempty"`
	CacheWrite   *int64 `json:"cache_write_tokens,omitempty"`
	Currency     string `json:"currency,omitempty"`
	CostMicros   *int64 `json:"cost_micros,omitempty"` // millionths of Currency
	// CostIncomplete: CostMicros leaves out a fee whose price is unknown.
	CostIncomplete bool              `json:"cost_incomplete,omitempty"`
	LatencyMS      int64             `json:"latency_ms,omitempty"`
	OccurredAt     time.Time         `json:"occurred_at"`
	Attributes     map[string]string `json:"attributes,omitempty"`
}

// MeterSink receives post-settlement MeterEvents in Stage 7 via a bounded
// worker pool. Sinks are always FailOpen so telemetry outages never block or
// abort client traffic.
type MeterSink interface {
	ID() string
	Emit(ctx context.Context, ev MeterEvent) error
}

// Builder constructs an immutable Snapshot and validates all registered hooks
// and Ring 1 modules before swapping into a Pipeline.
type Builder struct {
	snap    *Snapshot
	errList []error
}

// NewBuilder returns a new Snapshot Builder.
func NewBuilder(modules ...Module) *Builder {
	return &Builder{snap: newSnapshot(modules)}
}

// OnCleanup attaches an optional callback invoked after all refs drop and
// Cleanup finishes.
func (b *Builder) OnCleanup(fn func(error)) *Builder {
	b.snap.onCleanup = fn
	return b
}

// AddAuthzNarrow registers a Stage 1 AuthzNarrow hook (default FailClosed).
func (b *Builder) AddAuthzNarrow(meta HookMeta, h AuthzNarrow) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: authz hook %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailClosed)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.authzNarrow = append(b.snap.authzNarrow, authzEntry{meta: m, hook: h})
	return b
}

// AddInputGuard registers a Stage 2 InputGuard hook (default FailClosed).
func (b *Builder) AddInputGuard(meta HookMeta, h InputGuard) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: input guard %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailClosed)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.inputGuards = append(b.snap.inputGuards, inputGuardEntry{meta: m, hook: h})
	return b
}

// AddRouteNarrow registers a Stage 4 RouteNarrow hook (default FailClosed).
func (b *Builder) AddRouteNarrow(meta HookMeta, h RouteNarrow) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: route narrow hook %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailClosed)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.routeNarrowers = append(b.snap.routeNarrowers, routeNarrowEntry{meta: m, hook: h})
	return b
}

// AddAttemptPrepare registers a Stage 5 AttemptPrepare hook (default FailClosed).
func (b *Builder) AddAttemptPrepare(meta HookMeta, h AttemptPrepare) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: attempt prepare hook %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailClosed)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.attemptPrepares = append(b.snap.attemptPrepares, attemptPrepareEntry{meta: m, hook: h})
	return b
}

// AddResponseHeaders registers a Stage 6a ResponseHeadersHook (default FailOpen).
func (b *Builder) AddResponseHeaders(meta HookMeta, h ResponseHeadersHook) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: response headers hook %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailOpen)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.responseHeaders = append(b.snap.responseHeaders, responseHeaderEntry{meta: m, hook: h})
	return b
}

// AddStreamObserver registers a Stage 6b read-only StreamObserver (default FailOpen).
func (b *Builder) AddStreamObserver(meta HookMeta, h StreamObserver) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: stream observer %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailOpen)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.streamObservers = append(b.snap.streamObservers, streamObserverEntry{meta: m, hook: h})
	return b
}

// AddStreamTransformer registers a Stage 6c StreamTransformer (default FailClosed).
func (b *Builder) AddStreamTransformer(meta HookMeta, h StreamTransformer) *Builder {
	if h == nil {
		b.errList = append(b.errList, fmt.Errorf("ext: stream transformer %q is nil", meta.ID))
		return b
	}
	m, err := meta.validate(FailClosed)
	if err != nil {
		b.errList = append(b.errList, err)
		return b
	}
	b.snap.streamXforms = append(b.snap.streamXforms, streamTransformEntry{meta: m, hook: h})
	return b
}

// Build provisions and validates all Ring 1 modules and returns the immutable
// Snapshot. On failure, already-provisioned modules are cleaned up.
func (b *Builder) Build(ctx context.Context) (*Snapshot, error) {
	if len(b.errList) > 0 {
		return nil, errors.Join(b.errList...)
	}
	var provisioned []Module
	for _, m := range b.snap.modules {
		if m == nil {
			continue
		}
		if err := m.Provision(ctx); err != nil {
			for i := len(provisioned) - 1; i >= 0; i-- {
				_ = provisioned[i].Cleanup()
			}
			return nil, fmt.Errorf("ext: provision module %q: %w", m.ID(), err)
		}
		provisioned = append(provisioned, m)
		if err := m.Validate(); err != nil {
			for i := len(provisioned) - 1; i >= 0; i-- {
				_ = provisioned[i].Cleanup()
			}
			return nil, fmt.Errorf("ext: validate module %q: %w", m.ID(), err)
		}
	}
	return b.snap, nil
}

// RunAuthzNarrow executes Stage 1. It strictly enforces INV-16: if CoreAllowed
// is false, no hook can elevate it to true, and hooks are not even allowed to
// override a core denial.
func (s *Snapshot) RunAuthzNarrow(ctx context.Context, req AuthzRequest) (AuthzDecision, []*HookError) {
	if !req.CoreAllowed {
		return AuthzDecision{Allowed: false, Code: "core_denied", Reason: "denied by core authorization"}, nil
	}
	if s == nil || len(s.authzNarrow) == 0 {
		return AuthzDecision{Allowed: true}, nil
	}
	var nonFatal []*HookError
	for _, e := range s.authzNarrow {
		hookReq := req
		hookReq.Groups = slices.Clone(req.Groups)
		dec, hErr := runHook(s, ctx, "authz_narrow", e.meta, func(hctx context.Context) (AuthzDecision, error) {
			return e.hook.NarrowAuthz(hctx, hookReq)
		})
		if hErr != nil {
			if e.meta.Policy == FailClosed {
				return AuthzDecision{Allowed: false, Code: "extension_unavailable", Reason: "extension policy check failed"}, append(nonFatal, hErr)
			}
			nonFatal = append(nonFatal, hErr)
			continue
		}
		if !dec.Allowed {
			return AuthzDecision{Allowed: false, Code: "extension_denied", Reason: "denied by extension policy"}, nonFatal
		}
	}
	return AuthzDecision{Allowed: true}, nonFatal
}

// RunInputGuard executes Stage 2 with Copy-on-Write raw byte preservation.
// When no guard modifies the body, the exact original RawBody slice is returned.
func (s *Snapshot) RunInputGuard(ctx context.Context, req InputGuardRequest) (body []byte, denied *AuthzDecision, errs []*HookError) {
	body = req.RawBody
	if s == nil || len(s.inputGuards) == 0 {
		return body, nil, nil
	}
	cur := req
	for _, e := range s.inputGuards {
		hookReq := cur
		hookReq.RawBody = bytes.Clone(cur.RawBody)
		res, hErr := runHook(s, ctx, "input_guard", e.meta, func(hctx context.Context) (InputGuardResult, error) {
			return e.hook.InspectInput(hctx, hookReq)
		})
		if hErr != nil {
			if e.meta.Policy == FailClosed {
				d := AuthzDecision{Allowed: false, Code: "guard_unavailable", Reason: "input guard check failed"}
				return nil, &d, append(errs, hErr)
			}
			errs = append(errs, hErr)
			continue
		}
		if res.Denied {
			d := AuthzDecision{Allowed: false, Code: "guard_denied", Reason: "denied by input guard"}
			return nil, &d, errs
		}
		if res.Modified {
			cloned := bytes.Clone(res.Body)
			body = cloned
			cur.RawBody = cloned
		}
	}
	return body, nil, errs
}

// RunRouteNarrow executes Stage 4. Chained hooks strictly intersect the
// deduplicated entitled pool, drop unknown or duplicate IDs, and preserve
// canonical candidate fields (INV-16).
func (s *Snapshot) RunRouteNarrow(ctx context.Context, req RouteNarrowRequest) ([]Candidate, []*HookError) {
	if s == nil || len(s.routeNarrowers) == 0 {
		return req.Candidates, nil
	}
	allowed := make(map[string]Candidate, len(req.Candidates))
	initial := make([]Candidate, 0, len(req.Candidates))
	for _, c := range req.Candidates {
		if _, dup := allowed[c.ID]; dup {
			continue
		}
		allowed[c.ID] = c
		initial = append(initial, c)
	}
	cur := req
	cur.Candidates = initial
	var errs []*HookError
	for _, e := range s.routeNarrowers {
		hookReq := cur
		hookReq.Candidates = slices.Clone(cur.Candidates)
		next, hErr := runHook(s, ctx, "route_narrow", e.meta, func(hctx context.Context) ([]Candidate, error) {
			return e.hook.NarrowRoutes(hctx, hookReq)
		})
		if hErr != nil {
			if e.meta.Policy == FailClosed {
				return nil, append(errs, hErr)
			}
			errs = append(errs, hErr)
			continue
		}
		filtered := make([]Candidate, 0, min(len(next), len(allowed)))
		nextAllowed := make(map[string]Candidate, min(len(next), len(allowed)))
		for _, c := range next {
			orig, ok := allowed[c.ID]
			if !ok {
				continue
			}
			if _, dup := nextAllowed[c.ID]; dup {
				continue
			}
			nextAllowed[c.ID] = orig
			filtered = append(filtered, orig)
		}
		allowed = nextAllowed
		cur.Candidates = filtered
	}
	return cur.Candidates, errs
}

// RunAttemptPrepare executes Stage 5 before credential/SigV4 signing.
func (s *Snapshot) RunAttemptPrepare(ctx context.Context, req *AttemptPrepareRequest) []*HookError {
	if s == nil || req == nil || len(s.attemptPrepares) == 0 {
		return nil
	}
	var errs []*HookError
	for _, e := range s.attemptPrepares {
		hookReq := *req
		if req.Headers != nil {
			hookReq.Headers = req.Headers.Clone()
		} else {
			hookReq.Headers = make(http.Header)
		}
		prepared, hErr := runHook(s, ctx, "attempt_prepare", e.meta, func(hctx context.Context) (http.Header, error) {
			if err := e.hook.PrepareAttempt(hctx, &hookReq); err != nil {
				return nil, err
			}
			return hookReq.Headers.Clone(), nil
		})
		if hErr != nil {
			errs = append(errs, hErr)
			if e.meta.Policy == FailClosed {
				return errs
			}
			continue
		}
		if req.Headers == nil {
			if len(prepared) > 0 {
				req.Headers = prepared.Clone()
			}
		} else {
			clear(req.Headers)
			for k, vals := range prepared {
				req.Headers[k] = slices.Clone(vals)
			}
		}
	}
	return errs
}

// RunResponseHeaders executes Stage 6a (pre-commit failover checkpoint).
func (s *Snapshot) RunResponseHeaders(ctx context.Context, ev ResponseHeaderEvent) []*HookError {
	if s == nil || len(s.responseHeaders) == 0 {
		return nil
	}
	var errs []*HookError
	for _, e := range s.responseHeaders {
		hookEv := ev
		hookEv.Headers = ev.Headers.Clone()
		_, hErr := runHook(s, ctx, "response_headers", e.meta, func(hctx context.Context) (struct{}, error) {
			return struct{}{}, e.hook.OnResponseHeaders(hctx, hookEv)
		})
		if hErr != nil {
			errs = append(errs, hErr)
			if e.meta.Policy == FailClosed {
				return errs
			}
		}
	}
	return errs
}

// ObserveStreamFrame invokes all Stage 6b read-only observers with a cloned
// copy of frame so observers cannot mutate caller bytes.
func (s *Snapshot) ObserveStreamFrame(ctx context.Context, frame []byte) {
	if s == nil || len(s.streamObservers) == 0 {
		return
	}
	for _, e := range s.streamObservers {
		frameCopy := bytes.Clone(frame)
		_, _ = runHook(s, ctx, "stream_observer", e.meta, func(hctx context.Context) (struct{}, error) {
			e.hook.ObserveFrame(hctx, frameCopy)
			return struct{}{}, nil
		})
	}
}

// HasStreamTransformers reports whether any active Stage 6c transformer is
// registered. When false, callers stream directly with zero extra buffering.
func (s *Snapshot) HasStreamTransformers() bool {
	return s != nil && len(s.streamXforms) > 0
}

// TransformStreamFrame invokes registered Stage 6c transformers in order.
func (s *Snapshot) TransformStreamFrame(ctx context.Context, frame []byte) ([]byte, []*HookError) {
	if s == nil || len(s.streamXforms) == 0 {
		return frame, nil
	}
	cur := frame
	var errs []*HookError
	for _, e := range s.streamXforms {
		frameCopy := bytes.Clone(cur)
		out, hErr := runHook(s, ctx, "stream_transform", e.meta, func(hctx context.Context) ([]byte, error) {
			return e.hook.TransformFrame(hctx, frameCopy)
		})
		if hErr != nil {
			errs = append(errs, hErr)
			if e.meta.Policy == FailClosed {
				return nil, errs
			}
			continue
		}
		cur = bytes.Clone(out)
	}
	return cur, errs
}

// MeterCloseTimeout is how long MeterDispatcher.Close waits for the sinks. A sink
// that honors its context fits three attempts of MaxSyncTimeout into it.
const MeterCloseTimeout = 10 * time.Second

// MeterDispatcher fans out immutable Stage 7 MeterEvents to registered sinks
// using a bounded queue and fixed worker pool (never unbounded goroutines).
type MeterDispatcher struct {
	sinks   []MeterSink
	queue   chan MeterEvent
	dropped atomic.Int64
	errs    atomic.Int64

	work     context.Context // of every sink call; ends when Close gives up
	giveUp   context.CancelFunc
	workers  atomic.Int64  // still running
	drained  chan struct{} // closed by the last worker
	accepted atomic.Int64  // events in the queue or in a sink

	once      sync.Once
	abandoned int64 // by Close

	mu     sync.RWMutex // held for reading while sending: Close must not close the queue then
	closed bool
	ended  bool     // no worker is left
	after  []func() // for the last worker to run
}

// NewMeterDispatcher starts workers draining a bounded queue to sinks.
func NewMeterDispatcher(bufferSize, workers int, sinks ...MeterSink) *MeterDispatcher {
	if bufferSize <= 0 {
		bufferSize = 1024
	}
	if workers <= 0 {
		workers = 2
	}
	d := &MeterDispatcher{
		sinks: append([]MeterSink(nil), sinks...),
		queue: make(chan MeterEvent, bufferSize), drained: make(chan struct{}),
	}
	d.work, d.giveUp = context.WithCancel(context.Background())
	d.workers.Store(int64(workers))
	for i := 0; i < workers; i++ {
		go d.worker()
	}
	return d
}

// HasSinks reports whether the gateway needs to collect an event. The sink
// list is fixed at construction, including for an empty dispatcher.
func (d *MeterDispatcher) HasSinks() bool {
	return d != nil && len(d.sinks) != 0
}

func (d *MeterDispatcher) worker() {
	defer func() {
		if d.workers.Add(-1) == 0 {
			d.mu.Lock()
			d.ended = true
			after := d.after
			d.after = nil
			d.mu.Unlock()
			close(d.drained)
			for _, f := range after {
				contained(f)
			}
		}
	}()
	// Emit already detached the attributes from the caller. The last sink
	// can use that snapshot, but each earlier sink needs its own copy.
	last := len(d.sinks) - 1
	for last >= 0 && d.sinks[last] == nil {
		last--
	}
	for ev := range d.queue {
		for i, sink := range d.sinks {
			if sink != nil && !d.call(sink, ev, i < last) {
				return // Close has counted this event as dropped
			}
		}
		d.accepted.Add(-1)
	}
}

// call gives ev to sink. It returns false without a call when Close has given up.
func (d *MeterDispatcher) call(sink MeterSink, ev MeterEvent, cloneAttributes bool) (called bool) {
	defer func() {
		if recover() != nil {
			d.errs.Add(1)
		}
	}()
	if cloneAttributes && ev.Attributes != nil {
		ev.Attributes = maps.Clone(ev.Attributes)
	}
	ctx, cancel := context.WithTimeout(d.work, MaxSyncTimeout)
	defer cancel()
	// Nothing may come between this check and the call. A worker that is stopped
	// right here still calls the sink, with a context that has ended: from outside
	// it cannot be told from one that is in the sink.
	if d.work.Err() != nil {
		return false
	}
	called = true
	if err := sink.Emit(ctx, ev); err != nil {
		d.errs.Add(1)
	}
	return called
}

// contained runs f and survives its panic. The value of the panic can hold
// anything, so the log does not repeat it.
func contained(f func()) {
	defer func() {
		if recover() != nil {
			slog.Error("panic in a function that waited for the meter sinks")
		}
	}()
	f()
}

// Emit enqueues ev without blocking. If the queue is full or closed, the drop
// counter increments and the caller returns immediately (FailOpen).
func (d *MeterDispatcher) Emit(ev MeterEvent) bool {
	if d == nil {
		return false
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.closed {
		d.dropped.Add(1)
		return false
	}
	if ev.Attributes != nil {
		ev.Attributes = maps.Clone(ev.Attributes)
	}
	d.accepted.Add(1) // before a worker can take it
	select {
	case d.queue <- ev:
		return true
	default:
		d.accepted.Add(-1)
		d.dropped.Add(1)
		return false
	}
}

// Dropped returns the number of events dropped due to saturation or closure,
// with those that Close gave up.
func (d *MeterDispatcher) Dropped() int64 {
	if d == nil {
		return 0
	}
	return d.dropped.Load()
}

// Errors returns the number of sink emit errors or recovered panics.
func (d *MeterDispatcher) Errors() int64 {
	if d == nil {
		return 0
	}
	return d.errs.Load()
}

// Close drains queued events and waits for all workers to exit, at most for
// MeterCloseTimeout. Then it gives up what is left, counts it as dropped and
// returns that number: a sink that ignores its context cannot hold up the end of
// the process. The context of every call in progress ends, the queue is emptied,
// and each worker ends when its sink returns. A worker that was about to call a sink
// at that moment can still do so once, with a context that has ended. So a dropped
// event may have reached some of the sinks. What a sink needs has to stay until the
// last worker has ended: see AfterWorkers. An Emit that runs at the same time is
// delivered or returns false.
func (d *MeterDispatcher) Close() int64 {
	if d == nil {
		return 0
	}
	d.once.Do(func() {
		d.mu.Lock()
		d.closed = true
		close(d.queue)
		d.mu.Unlock() // before the wait: a slow sink must not hold up Emit
		limit := time.NewTimer(MeterCloseTimeout)
		defer limit.Stop()
		select {
		case <-d.drained:
			return
		case <-limit.C:
		}
		d.abandoned = d.accepted.Load() // before a sink that is told to stop returns
		d.dropped.Add(d.abandoned)
		d.giveUp()
		for range d.queue { // a stuck worker must not keep what nobody will deliver
		}
	})
	return d.abandoned
}

// AfterWorkers runs f once Close was called and no sink is at work any more: now
// if that is so, otherwise in the last worker when it ends. It never waits for a
// sink, and a stuck one leaves no second goroutine behind. A panic of f is logged.
func (d *MeterDispatcher) AfterWorkers(f func()) {
	if d != nil {
		d.mu.Lock()
		if !d.ended {
			d.after = append(d.after, f)
			d.mu.Unlock()
			return
		}
		d.mu.Unlock()
	}
	contained(f)
}
