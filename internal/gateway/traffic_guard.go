package gateway

import (
	"context"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func DefaultBulkheadConfig() BulkheadConfig {
	return BulkheadConfig{
		MaxGlobal:      512,
		MaxPerProvider: 256,
		MaxPerTenant:   64,
		RetryAfter:     time.Second,
	}
}

type trafficRuntime struct {
	mu       sync.RWMutex
	bulkhead *Bulkhead
}

func (g *Gateway) initTraffic() {
	g.traffic.bulkhead = NewBulkhead(DefaultBulkheadConfig())
}

func (g *Gateway) Bulkhead() *Bulkhead {
	if g == nil {
		return nil
	}
	g.traffic.mu.RLock()
	defer g.traffic.mu.RUnlock()
	return g.traffic.bulkhead
}

func (g *Gateway) acquireModelBulkhead(ctx context.Context, p *access.Principal, providerKey string) (func(), error) {
	bh := g.Bulkhead()
	if bh == nil {
		return func() {}, nil
	}
	return bh.Acquire(ctx, providerKey, guardrailPrincipalScope(p))
}
