package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"
)

// DefaultBulkheadRetryAfter is the fallback Retry-After duration reported in
// BulkheadSaturatedError when BulkheadConfig.RetryAfter is not set.
const DefaultBulkheadRetryAfter = time.Second

// BulkheadScope identifies which concurrency dimension reached saturation.
type BulkheadScope string

const (
	BulkheadScopeGlobal   BulkheadScope = "global"
	BulkheadScopeProvider BulkheadScope = "provider"
	BulkheadScopeTenant   BulkheadScope = "tenant"
)

// ErrBulkheadSaturated is the sentinel error matched via errors.Is when any
// bulkhead concurrency dimension is saturated.
var ErrBulkheadSaturated = errors.New("gateway bulkhead saturated")

// BulkheadSaturatedError describes a rejected Acquire call due to concurrency
// saturation on a specific dimension.
type BulkheadSaturatedError struct {
	Scope      BulkheadScope
	Key        string
	Limit      int
	Active     int
	RetryAfter time.Duration
}

func (e *BulkheadSaturatedError) Error() string {
	if e == nil {
		return ErrBulkheadSaturated.Error()
	}
	if e.Key == "" {
		return fmt.Sprintf("%s: scope=%s active=%d limit=%d", ErrBulkheadSaturated.Error(), e.Scope, e.Active, e.Limit)
	}
	return fmt.Sprintf("%s: scope=%s key=%q active=%d limit=%d", ErrBulkheadSaturated.Error(), e.Scope, e.Key, e.Active, e.Limit)
}

func (e *BulkheadSaturatedError) Unwrap() error {
	return ErrBulkheadSaturated
}

// BulkheadConfig configures multi-dimensional concurrency limits for Bulkhead.
// Any limit <= 0 disables enforcement for that dimension while still tracking
// active counts.
type BulkheadConfig struct {
	MaxGlobal      int
	MaxPerProvider int
	MaxPerTenant   int

	// ProviderLimits optionally overrides MaxPerProvider for specific provider keys.
	// A value <= 0 disables the limit for that provider.
	ProviderLimits map[string]int
	// TenantLimits optionally overrides MaxPerTenant for specific tenant keys.
	// A value <= 0 disables the limit for that tenant.
	TenantLimits map[string]int

	// AcquireTimeout bounds how long Acquire waits for a saturated dimension.
	// A value <= 0 fails fast without waiting.
	AcquireTimeout time.Duration

	// RetryAfter is surfaced in BulkheadSaturatedError for HTTP 429 responses.
	// Defaults to DefaultBulkheadRetryAfter when <= 0.
	RetryAfter time.Duration
}

// BulkheadSnapshot is a point-in-time, concurrency-safe view of bulkhead state.
type BulkheadSnapshot struct {
	GlobalActive   int
	ProviderActive map[string]int
	TenantActive   map[string]int
	TotalAcquired  int64
	TotalRejected  int64
}

// Bulkhead enforces three-tier concurrency isolation (Global -> Provider -> Tenant)
// with all-or-nothing acquisition, idempotent release, and lazy cleanup of idle keys.
type Bulkhead struct {
	maxGlobal      int
	maxPerProvider int
	maxPerTenant   int
	providerLimits map[string]int
	tenantLimits   map[string]int
	acquireTimeout time.Duration
	retryAfter     time.Duration

	global    singleLimiter
	providers keyedLimiter
	tenants   keyedLimiter

	totalAcquired atomic.Int64
	totalRejected atomic.Int64
}

// NewBulkhead constructs a Bulkhead from cfg, defensively copying override maps.
func NewBulkhead(cfg BulkheadConfig) *Bulkhead {
	retryAfter := cfg.RetryAfter
	if retryAfter <= 0 {
		retryAfter = DefaultBulkheadRetryAfter
	}
	var providerLimits map[string]int
	if len(cfg.ProviderLimits) > 0 {
		providerLimits = make(map[string]int, len(cfg.ProviderLimits))
		for k, v := range cfg.ProviderLimits {
			providerLimits[k] = v
		}
	}
	var tenantLimits map[string]int
	if len(cfg.TenantLimits) > 0 {
		tenantLimits = make(map[string]int, len(cfg.TenantLimits))
		for k, v := range cfg.TenantLimits {
			tenantLimits[k] = v
		}
	}
	return &Bulkhead{
		maxGlobal:      cfg.MaxGlobal,
		maxPerProvider: cfg.MaxPerProvider,
		maxPerTenant:   cfg.MaxPerTenant,
		providerLimits: providerLimits,
		tenantLimits:   tenantLimits,
		acquireTimeout: cfg.AcquireTimeout,
		retryAfter:     retryAfter,
	}
}

// Acquire reserves one concurrency slot across Global, Provider (when non-empty),
// and Tenant (when non-empty) in strict Global -> Provider -> Tenant order.
//
// Acquisition is all-or-nothing: if any dimension is saturated, times out, or
// ctx is canceled, all previously acquired dimensions are immediately released.
// The returned release function is idempotent and safe to call multiple times
// or concurrently.
func (b *Bulkhead) Acquire(ctx context.Context, provider, tenant string) (func(), error) {
	if b == nil {
		return func() {}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var hasDeadline bool
	var deadline time.Time
	if b.acquireTimeout > 0 {
		hasDeadline = true
		deadline = time.Now().Add(b.acquireTimeout)
	}

	// 1. Global slot
	ok, active, err := b.global.acquire(ctx, b.maxGlobal, hasDeadline, deadline)
	if err != nil {
		return nil, err
	}
	if !ok {
		b.totalRejected.Add(1)
		return nil, &BulkheadSaturatedError{
			Scope:      BulkheadScopeGlobal,
			Limit:      b.maxGlobal,
			Active:     active,
			RetryAfter: b.retryAfter,
		}
	}

	// 2. Provider slot
	acquiredProvider := false
	if provider != "" {
		limit := b.providerLimit(provider)
		ok, active, err = b.providers.acquire(ctx, provider, limit, hasDeadline, deadline)
		if err != nil {
			b.global.release()
			return nil, err
		}
		if !ok {
			b.global.release()
			b.totalRejected.Add(1)
			return nil, &BulkheadSaturatedError{
				Scope:      BulkheadScopeProvider,
				Key:        provider,
				Limit:      limit,
				Active:     active,
				RetryAfter: b.retryAfter,
			}
		}
		acquiredProvider = true
	}

	// 3. Tenant slot
	acquiredTenant := false
	if tenant != "" {
		limit := b.tenantLimit(tenant)
		ok, active, err = b.tenants.acquire(ctx, tenant, limit, hasDeadline, deadline)
		if err != nil {
			if acquiredProvider {
				b.providers.release(provider)
			}
			b.global.release()
			return nil, err
		}
		if !ok {
			if acquiredProvider {
				b.providers.release(provider)
			}
			b.global.release()
			b.totalRejected.Add(1)
			return nil, &BulkheadSaturatedError{
				Scope:      BulkheadScopeTenant,
				Key:        tenant,
				Limit:      limit,
				Active:     active,
				RetryAfter: b.retryAfter,
			}
		}
		acquiredTenant = true
	}

	b.totalAcquired.Add(1)

	var once sync.Once
	release := func() {
		once.Do(func() {
			if acquiredTenant {
				b.tenants.release(tenant)
			}
			if acquiredProvider {
				b.providers.release(provider)
			}
			b.global.release()
		})
	}
	return release, nil
}

// Snapshot returns a concurrency-safe copy of current active counts and totals.
func (b *Bulkhead) Snapshot() BulkheadSnapshot {
	if b == nil {
		return BulkheadSnapshot{
			ProviderActive: map[string]int{},
			TenantActive:   map[string]int{},
		}
	}
	return BulkheadSnapshot{
		GlobalActive:   b.global.activeCount(),
		ProviderActive: b.providers.snapshot(),
		TenantActive:   b.tenants.snapshot(),
		TotalAcquired:  b.totalAcquired.Load(),
		TotalRejected:  b.totalRejected.Load(),
	}
}

func (b *Bulkhead) providerLimit(provider string) int {
	if b.providerLimits != nil {
		if v, ok := b.providerLimits[provider]; ok {
			return v
		}
	}
	return b.maxPerProvider
}

func (b *Bulkhead) tenantLimit(tenant string) int {
	if b.tenantLimits != nil {
		if v, ok := b.tenantLimits[tenant]; ok {
			return v
		}
	}
	return b.maxPerTenant
}

type slotWaiter struct {
	ch       chan struct{}
	granted  bool
	canceled bool
}

type slotBucket struct {
	active  int
	waiters []*slotWaiter
}

func (sb *slotBucket) removeWaiter(w *slotWaiter) {
	for i, cur := range sb.waiters {
		if cur == w {
			copy(sb.waiters[i:], sb.waiters[i+1:])
			sb.waiters[len(sb.waiters)-1] = nil
			sb.waiters = sb.waiters[:len(sb.waiters)-1]
			break
		}
	}
	if len(sb.waiters) == 0 {
		sb.waiters = nil
	}
}

func (sb *slotBucket) releaseLocked() {
	if sb.active <= 0 {
		return
	}
	for len(sb.waiters) > 0 {
		w := sb.waiters[0]
		sb.waiters[0] = nil
		sb.waiters = sb.waiters[1:]
		if len(sb.waiters) == 0 {
			sb.waiters = nil
		}
		if w.canceled {
			continue
		}
		// Transfer slot ownership directly to waiter; active remains unchanged.
		w.granted = true
		w.ch <- struct{}{}
		return
	}
	sb.active--
}

func (sb *slotBucket) idle() bool {
	return sb.active == 0 && len(sb.waiters) == 0
}

// singleLimiter manages a single slotBucket (used for the Global dimension).
type singleLimiter struct {
	mu     sync.Mutex
	bucket slotBucket
}

func (l *singleLimiter) acquire(ctx context.Context, limit int, hasDeadline bool, deadline time.Time) (bool, int, error) {
	l.mu.Lock()
	if limit <= 0 || l.bucket.active < limit {
		l.bucket.active++
		l.mu.Unlock()
		return true, 0, nil
	}
	if !hasDeadline {
		active := l.bucket.active
		l.mu.Unlock()
		return false, active, nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		active := l.bucket.active
		l.mu.Unlock()
		return false, active, nil
	}

	w := &slotWaiter{ch: make(chan struct{}, 1)}
	l.bucket.waiters = append(l.bucket.waiters, w)
	l.mu.Unlock()

	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case <-w.ch:
		return true, 0, nil
	case <-ctx.Done():
		return l.cancelWaiter(w, ctx.Err())
	case <-timer.C:
		return l.cancelWaiter(w, nil)
	}
}

func (l *singleLimiter) cancelWaiter(w *slotWaiter, ctxErr error) (bool, int, error) {
	l.mu.Lock()
	if w.granted {
		// Slot was transferred to us right as we gave up waiting; return it.
		l.bucket.releaseLocked()
	} else {
		w.canceled = true
		l.bucket.removeWaiter(w)
	}
	active := l.bucket.active
	l.mu.Unlock()
	return false, active, ctxErr
}

func (l *singleLimiter) release() {
	l.mu.Lock()
	l.bucket.releaseLocked()
	l.mu.Unlock()
}

func (l *singleLimiter) activeCount() int {
	l.mu.Lock()
	n := l.bucket.active
	l.mu.Unlock()
	return n
}

// keyedLimiter manages dynamically created slotBuckets keyed by provider or tenant,
// lazily deleting idle buckets when active == 0 and waiters == 0.
type keyedLimiter struct {
	mu      sync.Mutex
	buckets map[string]*slotBucket
}

func (l *keyedLimiter) acquire(ctx context.Context, key string, limit int, hasDeadline bool, deadline time.Time) (bool, int, error) {
	l.mu.Lock()
	if l.buckets == nil {
		l.buckets = make(map[string]*slotBucket)
	}
	sb := l.buckets[key]
	if sb == nil {
		sb = &slotBucket{}
		l.buckets[key] = sb
	}
	if limit <= 0 || sb.active < limit {
		sb.active++
		l.mu.Unlock()
		return true, 0, nil
	}
	if !hasDeadline {
		active := sb.active
		l.mu.Unlock()
		return false, active, nil
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		active := sb.active
		l.mu.Unlock()
		return false, active, nil
	}

	w := &slotWaiter{ch: make(chan struct{}, 1)}
	sb.waiters = append(sb.waiters, w)
	l.mu.Unlock()

	timer := time.NewTimer(remaining)
	defer timer.Stop()

	select {
	case <-w.ch:
		return true, 0, nil
	case <-ctx.Done():
		return l.cancelWaiter(key, w, ctx.Err())
	case <-timer.C:
		return l.cancelWaiter(key, w, nil)
	}
}

func (l *keyedLimiter) cancelWaiter(key string, w *slotWaiter, ctxErr error) (bool, int, error) {
	l.mu.Lock()
	sb := l.buckets[key]
	active := 0
	if sb != nil {
		if w.granted {
			sb.releaseLocked()
		} else {
			w.canceled = true
			sb.removeWaiter(w)
		}
		active = sb.active
		if sb.idle() {
			delete(l.buckets, key)
		}
	}
	l.mu.Unlock()
	return false, active, ctxErr
}

func (l *keyedLimiter) release(key string) {
	l.mu.Lock()
	if sb := l.buckets[key]; sb != nil {
		sb.releaseLocked()
		if sb.idle() {
			delete(l.buckets, key)
		}
	}
	l.mu.Unlock()
}

func (l *keyedLimiter) snapshot() map[string]int {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]int, len(l.buckets))
	for k, sb := range l.buckets {
		if sb.active > 0 {
			out[k] = sb.active
		}
	}
	return out
}

func (l *keyedLimiter) bucketCount() int {
	l.mu.Lock()
	n := len(l.buckets)
	l.mu.Unlock()
	return n
}
