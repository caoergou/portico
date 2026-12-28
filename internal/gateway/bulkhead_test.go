package gateway

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func recordPeak(peak *atomic.Int64, current int64) {
	for {
		old := peak.Load()
		if current <= old {
			return
		}
		if peak.CompareAndSwap(old, current) {
			return
		}
	}
}

func TestBulkheadHighConcurrencyStress(t *testing.T) {
	const (
		maxGlobal      = 80
		maxPerProvider = 25
		maxPerTenant   = 15
		vipProvLimit   = 40
		vipTenantLimit = 30

		numGoroutines = 1200
	)

	bh := NewBulkhead(BulkheadConfig{
		MaxGlobal:      maxGlobal,
		MaxPerProvider: maxPerProvider,
		MaxPerTenant:   maxPerTenant,
		ProviderLimits: map[string]int{
			"prov-vip": vipProvLimit,
		},
		TenantLimits: map[string]int{
			"tenant-vip": vipTenantLimit,
		},
		AcquireTimeout: 15 * time.Millisecond,
		RetryAfter:     2 * time.Second,
	})

	providers := []string{"prov-a", "prov-b", "prov-c", "prov-vip"}
	tenants := []string{"tenant-1", "tenant-2", "tenant-3", "tenant-4", "tenant-vip"}

	var globalActive, globalPeak atomic.Int64
	provActive := make(map[string]*atomic.Int64, len(providers))
	provPeak := make(map[string]*atomic.Int64, len(providers))
	for _, p := range providers {
		provActive[p] = &atomic.Int64{}
		provPeak[p] = &atomic.Int64{}
	}
	tenantActive := make(map[string]*atomic.Int64, len(tenants))
	tenantPeak := make(map[string]*atomic.Int64, len(tenants))
	for _, tn := range tenants {
		tenantActive[tn] = &atomic.Int64{}
		tenantPeak[tn] = &atomic.Int64{}
	}

	var acquiredCount, rejectedCount atomic.Int64
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(numGoroutines)

	for i := 0; i < numGoroutines; i++ {
		p := providers[i%len(providers)]
		tn := tenants[i%len(tenants)]
		go func(provider, tenant string) {
			defer wg.Done()
			<-start

			release, err := bh.Acquire(context.Background(), provider, tenant)
			if err != nil {
				if !errors.Is(err, ErrBulkheadSaturated) {
					t.Errorf("unexpected error type: %v", err)
					return
				}
				var satErr *BulkheadSaturatedError
				if !errors.As(err, &satErr) {
					t.Errorf("expected *BulkheadSaturatedError, got %T", err)
					return
				}
				if satErr.RetryAfter != 2*time.Second {
					t.Errorf("expected RetryAfter=2s, got %v", satErr.RetryAfter)
				}
				rejectedCount.Add(1)
				return
			}
			acquiredCount.Add(1)

			gCur := globalActive.Add(1)
			recordPeak(&globalPeak, gCur)

			pCur := provActive[provider].Add(1)
			recordPeak(provPeak[provider], pCur)

			tCur := tenantActive[tenant].Add(1)
			recordPeak(tenantPeak[tenant], tCur)

			// Simulate brief in-flight SSE stream work.
			time.Sleep(2 * time.Millisecond)

			tenantActive[tenant].Add(-1)
			provActive[provider].Add(-1)
			globalActive.Add(-1)
			release()
		}(p, tn)
	}

	close(start)
	wg.Wait()

	if got := globalPeak.Load(); got > maxGlobal {
		t.Fatalf("global peak %d exceeded limit %d", got, maxGlobal)
	}
	if globalPeak.Load() == 0 {
		t.Fatal("expected non-zero global peak")
	}

	for _, p := range providers {
		limit := int64(maxPerProvider)
		if p == "prov-vip" {
			limit = vipProvLimit
		}
		if got := provPeak[p].Load(); got > limit {
			t.Fatalf("provider %s peak %d exceeded limit %d", p, got, limit)
		}
	}

	for _, tn := range tenants {
		limit := int64(maxPerTenant)
		if tn == "tenant-vip" {
			limit = vipTenantLimit
		}
		if got := tenantPeak[tn].Load(); got > limit {
			t.Fatalf("tenant %s peak %d exceeded limit %d", tn, got, limit)
		}
	}

	snap := bh.Snapshot()
	if snap.GlobalActive != 0 {
		t.Fatalf("expected GlobalActive=0 after stress, got %d", snap.GlobalActive)
	}
	if len(snap.ProviderActive) != 0 {
		t.Fatalf("expected ProviderActive empty after stress, got %v", snap.ProviderActive)
	}
	if len(snap.TenantActive) != 0 {
		t.Fatalf("expected TenantActive empty after stress, got %v", snap.TenantActive)
	}
	if snap.TotalAcquired != acquiredCount.Load() {
		t.Fatalf("TotalAcquired mismatch: snap=%d test=%d", snap.TotalAcquired, acquiredCount.Load())
	}
	if snap.TotalRejected != rejectedCount.Load() {
		t.Fatalf("TotalRejected mismatch: snap=%d test=%d", snap.TotalRejected, rejectedCount.Load())
	}
	if snap.TotalAcquired+snap.TotalRejected != numGoroutines {
		t.Fatalf("expected total=%d, got acquired=%d rejected=%d", numGoroutines, snap.TotalAcquired, snap.TotalRejected)
	}
	if bh.providers.bucketCount() != 0 || bh.tenants.bucketCount() != 0 {
		t.Fatalf("expected internal buckets cleaned up, got providers=%d tenants=%d",
			bh.providers.bucketCount(), bh.tenants.bucketCount())
	}
}

func TestBulkheadProviderFaultIsolation(t *testing.T) {
	bh := NewBulkhead(BulkheadConfig{
		MaxGlobal:      100,
		MaxPerProvider: 5,
		MaxPerTenant:   50,
		AcquireTimeout: 0, // fail fast
	})

	// Slow/stalled Provider A consumes 100% of its per-provider quota.
	releasesA := make([]func(), 0, 5)
	for i := 0; i < 5; i++ {
		rel, err := bh.Acquire(context.Background(), "provider-a", fmt.Sprintf("tenant-%d", i))
		if err != nil {
			t.Fatalf("provider-a slot %d acquire failed: %v", i, err)
		}
		releasesA = append(releasesA, rel)
	}
	defer func() {
		for _, rel := range releasesA {
			rel()
		}
	}()

	// Additional request to Provider A must fail fast with structured error.
	_, err := bh.Acquire(context.Background(), "provider-a", "tenant-extra")
	if !errors.Is(err, ErrBulkheadSaturated) {
		t.Fatalf("expected ErrBulkheadSaturated for provider-a, got %v", err)
	}
	var satErr *BulkheadSaturatedError
	if !errors.As(err, &satErr) {
		t.Fatalf("expected *BulkheadSaturatedError, got %T", err)
	}
	if satErr.Scope != BulkheadScopeProvider || satErr.Key != "provider-a" || satErr.Limit != 5 || satErr.Active != 5 {
		t.Fatalf("unexpected BulkheadSaturatedError fields: %+v", satErr)
	}
	if satErr.RetryAfter != DefaultBulkheadRetryAfter {
		t.Fatalf("expected default RetryAfter=%v, got %v", DefaultBulkheadRetryAfter, satErr.RetryAfter)
	}

	// Meanwhile, Provider B must pass 100% of requests swiftly without interference.
	const healthyRequests = 50
	for i := 0; i < healthyRequests; i++ {
		rel, err := bh.Acquire(context.Background(), "provider-b", "tenant-healthy")
		if err != nil {
			t.Fatalf("provider-b request %d unexpectedly failed: %v", i, err)
		}
		rel()
	}

	snap := bh.Snapshot()
	if snap.GlobalActive != 5 {
		t.Fatalf("expected GlobalActive=5 (only provider-a held), got %d", snap.GlobalActive)
	}
	if snap.ProviderActive["provider-a"] != 5 {
		t.Fatalf("expected provider-a active=5, got %d", snap.ProviderActive["provider-a"])
	}
	if _, exists := snap.ProviderActive["provider-b"]; exists {
		t.Fatalf("expected provider-b evicted after release, got %v", snap.ProviderActive)
	}
}

func TestBulkheadAllOrNothingRollback(t *testing.T) {
	t.Run("provider saturated rolls back global", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      10,
			MaxPerProvider: 2,
			MaxPerTenant:   10,
		})

		rel1, err := bh.Acquire(context.Background(), "prov-1", "t-1")
		if err != nil {
			t.Fatal(err)
		}
		defer rel1()
		rel2, err := bh.Acquire(context.Background(), "prov-1", "t-2")
		if err != nil {
			t.Fatal(err)
		}
		defer rel2()

		// 5 failed attempts on saturated prov-1 must NOT leak any global slots.
		for i := 0; i < 5; i++ {
			_, err := bh.Acquire(context.Background(), "prov-1", "t-3")
			var satErr *BulkheadSaturatedError
			if !errors.As(err, &satErr) || satErr.Scope != BulkheadScopeProvider {
				t.Fatalf("expected provider saturation, got %v", err)
			}
		}

		snap := bh.Snapshot()
		if snap.GlobalActive != 2 {
			t.Fatalf("global slot leaked: expected GlobalActive=2, got %d", snap.GlobalActive)
		}
		if snap.ProviderActive["prov-1"] != 2 {
			t.Fatalf("expected prov-1 active=2, got %d", snap.ProviderActive["prov-1"])
		}
		if _, exists := snap.TenantActive["t-3"]; exists {
			t.Fatalf("expected t-3 not recorded, got %v", snap.TenantActive)
		}
	})

	t.Run("tenant saturated rolls back global and provider", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      10,
			MaxPerProvider: 5,
			MaxPerTenant:   2,
		})

		rel1, err := bh.Acquire(context.Background(), "prov-a", "noisy-tenant")
		if err != nil {
			t.Fatal(err)
		}
		defer rel1()
		rel2, err := bh.Acquire(context.Background(), "prov-a", "noisy-tenant")
		if err != nil {
			t.Fatal(err)
		}
		defer rel2()

		// Attempts on prov-b with noisy-tenant fail at tenant stage; both global and prov-b must roll back.
		for i := 0; i < 5; i++ {
			_, err := bh.Acquire(context.Background(), "prov-b", "noisy-tenant")
			var satErr *BulkheadSaturatedError
			if !errors.As(err, &satErr) || satErr.Scope != BulkheadScopeTenant || satErr.Key != "noisy-tenant" {
				t.Fatalf("expected tenant saturation, got %v", err)
			}
		}

		snap := bh.Snapshot()
		if snap.GlobalActive != 2 {
			t.Fatalf("global slot leaked: expected 2, got %d", snap.GlobalActive)
		}
		if snap.ProviderActive["prov-a"] != 2 {
			t.Fatalf("expected prov-a active=2, got %d", snap.ProviderActive["prov-a"])
		}
		if _, exists := snap.ProviderActive["prov-b"]; exists {
			t.Fatalf("prov-b slot leaked: %v", snap.ProviderActive)
		}
		if snap.TenantActive["noisy-tenant"] != 2 {
			t.Fatalf("expected noisy-tenant active=2, got %d", snap.TenantActive["noisy-tenant"])
		}
	})

	t.Run("ctx cancel while waiting on tenant rolls back global and provider", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      10,
			MaxPerProvider: 5,
			MaxPerTenant:   1,
			AcquireTimeout: time.Second,
		})

		rel1, err := bh.Acquire(context.Background(), "prov-a", "tenant-x")
		if err != nil {
			t.Fatal(err)
		}
		defer rel1()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		_, err = bh.Acquire(ctx, "prov-b", "tenant-x")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}

		snap := bh.Snapshot()
		if snap.GlobalActive != 1 {
			t.Fatalf("expected GlobalActive=1 after rollback, got %d", snap.GlobalActive)
		}
		if _, exists := snap.ProviderActive["prov-b"]; exists {
			t.Fatalf("expected prov-b rolled back, got %v", snap.ProviderActive)
		}
	})
}

func TestBulkheadOverridesAndUnlimited(t *testing.T) {
	provOverrides := map[string]int{
		"prov-small":     1,
		"prov-unlimited": 0,
	}
	tenantOverrides := map[string]int{
		"tenant-vip": 0,
	}

	bh := NewBulkhead(BulkheadConfig{
		MaxGlobal:      0, // unlimited
		MaxPerProvider: 2,
		MaxPerTenant:   1,
		ProviderLimits: provOverrides,
		TenantLimits:   tenantOverrides,
	})

	// Mutating original maps after NewBulkhead must have no effect.
	provOverrides["prov-small"] = 999
	tenantOverrides["tenant-vip"] = 1

	// prov-small is capped at 1 despite default MaxPerProvider=2.
	relSmall, err := bh.Acquire(context.Background(), "prov-small", "tenant-vip")
	if err != nil {
		t.Fatal(err)
	}
	defer relSmall()

	_, err = bh.Acquire(context.Background(), "prov-small", "tenant-vip")
	var satErr *BulkheadSaturatedError
	if !errors.As(err, &satErr) || satErr.Scope != BulkheadScopeProvider || satErr.Limit != 1 {
		t.Fatalf("expected prov-small capped at 1, got %v", err)
	}

	// prov-unlimited + tenant-vip + MaxGlobal=0 allows unbounded concurrency.
	releases := make([]func(), 0, 20)
	for i := 0; i < 20; i++ {
		rel, err := bh.Acquire(context.Background(), "prov-unlimited", "tenant-vip")
		if err != nil {
			t.Fatalf("unexpected error for unlimited dimensions at %d: %v", i, err)
		}
		releases = append(releases, rel)
	}
	snap := bh.Snapshot()
	if snap.GlobalActive != 21 || snap.ProviderActive["prov-unlimited"] != 20 || snap.TenantActive["tenant-vip"] != 21 {
		t.Fatalf("unexpected active counts for unlimited dimensions: %+v", snap)
	}
	for _, rel := range releases {
		rel()
	}
}

func TestBulkheadWaitTimeoutAndContextCancel(t *testing.T) {
	t.Run("wait succeeds when slot released before timeout", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      1,
			AcquireTimeout: 200 * time.Millisecond,
		})

		rel1, err := bh.Acquire(context.Background(), "p1", "t1")
		if err != nil {
			t.Fatal(err)
		}

		go func() {
			time.Sleep(20 * time.Millisecond)
			rel1()
		}()

		rel2, err := bh.Acquire(context.Background(), "p1", "t1")
		if err != nil {
			t.Fatalf("expected acquire to succeed after release, got %v", err)
		}
		rel2()

		if snap := bh.Snapshot(); snap.GlobalActive != 0 || snap.TotalAcquired != 2 || snap.TotalRejected != 0 {
			t.Fatalf("unexpected snapshot: %+v", snap)
		}
	})

	t.Run("wait times out with BulkheadSaturatedError", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      1,
			AcquireTimeout: 25 * time.Millisecond,
			RetryAfter:     3 * time.Second,
		})

		rel1, err := bh.Acquire(context.Background(), "p1", "t1")
		if err != nil {
			t.Fatal(err)
		}
		defer rel1()

		start := time.Now()
		_, err = bh.Acquire(context.Background(), "p1", "t1")
		elapsed := time.Since(start)

		var satErr *BulkheadSaturatedError
		if !errors.As(err, &satErr) || !errors.Is(err, ErrBulkheadSaturated) {
			t.Fatalf("expected BulkheadSaturatedError, got %v", err)
		}
		if satErr.Scope != BulkheadScopeGlobal || satErr.Limit != 1 || satErr.Active != 1 || satErr.RetryAfter != 3*time.Second {
			t.Fatalf("unexpected saturated error: %+v", satErr)
		}
		if elapsed < 20*time.Millisecond {
			t.Fatalf("returned too early: %v", elapsed)
		}
	})

	t.Run("pre-canceled context fails immediately", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      10,
			AcquireTimeout: time.Second,
		})
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := bh.Acquire(ctx, "p1", "t1")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
		if snap := bh.Snapshot(); snap.GlobalActive != 0 || snap.TotalAcquired != 0 {
			t.Fatalf("unexpected snapshot after pre-canceled acquire: %+v", snap)
		}
	})

	t.Run("concurrent handoff vs cancel race leaks zero slots", func(t *testing.T) {
		bh := NewBulkhead(BulkheadConfig{
			MaxGlobal:      4,
			MaxPerProvider: 2,
			MaxPerTenant:   2,
			AcquireTimeout: 30 * time.Millisecond,
		})

		var wg sync.WaitGroup
		for i := 0; i < 300; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), time.Duration(1+idx%5)*time.Millisecond)
				defer cancel()
				rel, err := bh.Acquire(ctx, "prov-hot", "tenant-hot")
				if err != nil {
					return
				}
				time.Sleep(time.Millisecond)
				rel()
			}(i)
		}
		wg.Wait()

		snap := bh.Snapshot()
		if snap.GlobalActive != 0 || len(snap.ProviderActive) != 0 || len(snap.TenantActive) != 0 {
			t.Fatalf("slot leaked under handoff/cancel race: %+v", snap)
		}
		if bh.providers.bucketCount() != 0 || bh.tenants.bucketCount() != 0 {
			t.Fatalf("idle buckets leaked: providers=%d tenants=%d",
				bh.providers.bucketCount(), bh.tenants.bucketCount())
		}
	})
}

func TestBulkheadReleaseIdempotent(t *testing.T) {
	bh := NewBulkhead(BulkheadConfig{
		MaxGlobal:      10,
		MaxPerProvider: 10,
		MaxPerTenant:   10,
	})

	rel1, err := bh.Acquire(context.Background(), "prov-1", "tenant-1")
	if err != nil {
		t.Fatal(err)
	}
	rel2, err := bh.Acquire(context.Background(), "prov-1", "tenant-1")
	if err != nil {
		t.Fatal(err)
	}

	// Call rel1 concurrently 20 times; it must decrement only once.
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel1()
		}()
	}
	wg.Wait()
	rel1()

	snap := bh.Snapshot()
	if snap.GlobalActive != 1 || snap.ProviderActive["prov-1"] != 1 || snap.TenantActive["tenant-1"] != 1 {
		t.Fatalf("duplicate release disturbed active count: %+v", snap)
	}

	// Release second slot multiple times; active counts must land cleanly at 0 without underflow.
	rel2()
	rel2()
	rel2()

	snap = bh.Snapshot()
	if snap.GlobalActive != 0 || len(snap.ProviderActive) != 0 || len(snap.TenantActive) != 0 {
		t.Fatalf("expected all active counts 0, got %+v", snap)
	}
}

func TestBulkheadDynamicKeyCleanup(t *testing.T) {
	bh := NewBulkhead(BulkheadConfig{
		MaxGlobal:      100,
		MaxPerProvider: 2,
		MaxPerTenant:   2,
		AcquireTimeout: 10 * time.Millisecond,
	})

	const numKeys = 500
	for i := 0; i < numKeys; i++ {
		p := fmt.Sprintf("ephemeral-prov-%d", i)
		tn := fmt.Sprintf("ephemeral-tenant-%d", i)
		rel, err := bh.Acquire(context.Background(), p, tn)
		if err != nil {
			t.Fatalf("acquire %d failed: %v", i, err)
		}
		rel()
	}

	// Also verify cleanup after a waiter times out on an ephemeral key.
	rel, err := bh.Acquire(context.Background(), "ephemeral-wait-prov", "ephemeral-wait-tenant")
	if err != nil {
		t.Fatal(err)
	}
	rel2, err := bh.Acquire(context.Background(), "ephemeral-wait-prov", "ephemeral-wait-tenant")
	if err != nil {
		t.Fatal(err)
	}
	_, err = bh.Acquire(context.Background(), "ephemeral-wait-prov", "ephemeral-wait-tenant")
	if !errors.Is(err, ErrBulkheadSaturated) {
		t.Fatalf("expected saturation, got %v", err)
	}
	rel()
	rel2()

	snap := bh.Snapshot()
	if snap.GlobalActive != 0 || len(snap.ProviderActive) != 0 || len(snap.TenantActive) != 0 {
		t.Fatalf("expected empty active snapshot, got %+v", snap)
	}
	if got := bh.providers.bucketCount(); got != 0 {
		t.Fatalf("expected 0 provider buckets after cleanup, got %d", got)
	}
	if got := bh.tenants.bucketCount(); got != 0 {
		t.Fatalf("expected 0 tenant buckets after cleanup, got %d", got)
	}
}

func TestBulkheadNilSafe(t *testing.T) {
	var bh *Bulkhead
	rel, err := bh.Acquire(context.Background(), "p", "t")
	if err != nil {
		t.Fatalf("nil bulkhead acquire failed: %v", err)
	}
	rel()
	snap := bh.Snapshot()
	if snap.GlobalActive != 0 || snap.TotalAcquired != 0 || snap.TotalRejected != 0 {
		t.Fatalf("unexpected nil bulkhead snapshot: %+v", snap)
	}
}
