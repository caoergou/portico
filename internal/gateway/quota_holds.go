package gateway

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

// ErrServerStopping is the cancellation cause of requests cut off by a shutdown.
// Their outcome is unknown; the client did not cancel them.
var ErrServerStopping = errors.New("the gateway stopped before the request finished")

// clientLeft reports whether the caller, and not a shutdown, ended the request.
func clientLeft(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(context.Cause(ctx), ErrServerStopping)
}

// holdRenewal is when a running request first renews its hold, and how often after that.
type holdRenewal struct{ first, every time.Duration }

var defaultHoldRenewal = holdRenewal{hold.Duration - hold.RenewEvery, hold.RenewEvery}

// keepQuotaHold renews the hold of a request that runs longer than a hold lasts.
// The returned function ends the renewal.
func (g *Gateway) keepQuotaHold(requestID string, every holdRenewal) (stop func()) {
	store := g.quotaRepo()
	if store == nil {
		return func() {}
	}
	var mu sync.Mutex
	stopped := false
	var timer *time.Timer
	mu.Lock()
	defer mu.Unlock()
	timer = time.AfterFunc(every.first, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := store.WithQuotaTx(ctx, func(tx access.QuotaTx) error {
			return quota.RenewHoldInTx(ctx, tx, requestID, g.router().nowTime())
		}); err != nil {
			slog.Error("quota hold renewal failed", "request_id", requestID)
		}
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			timer.Reset(every.every)
		}
	})
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		timer.Stop()
	}
}
