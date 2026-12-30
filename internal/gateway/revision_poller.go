package gateway

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// DefaultRevisionPollInterval is the default polling cadence for stateless
// proxy replicas synchronizing control-plane state without Redis.
const DefaultRevisionPollInterval = 1500 * time.Millisecond

// RefreshIfChanged compares the store's lightweight ConfigRevisionWatermark
// against last and reloads channels, model slots, quota settings (guardrails &
// visibility), and session pauses whenever any revision advances.
func (g *Gateway) RefreshIfChanged(ctx context.Context, last *access.ConfigRevisionWatermark) (access.ConfigRevisionWatermark, bool, error) {
	if g == nil || g.Access == nil {
		return access.ConfigRevisionWatermark{}, false, nil
	}
	st := g.configRepo()
	if st == nil {
		return access.ConfigRevisionWatermark{}, false, nil
	}
	cur, err := st.ConfigRevisionWatermark(ctx)
	if err != nil {
		return access.ConfigRevisionWatermark{}, false, err
	}
	if last != nil && *last == cur {
		return cur, false, nil
	}
	if err := g.LoadChannels(); err != nil {
		return cur, false, err
	}
	if err := g.refreshModelSlots(ctx, st); err != nil {
		return cur, false, err
	}
	if err := g.refreshSessionPauses(ctx, st); err != nil {
		return cur, false, err
	}
	if _, err := g.currentQuotaSettings(ctx); err != nil {
		return cur, false, err
	}
	g.refreshGuardrailsFromStore(ctx)
	_, _, _ = g.readMemberVisibility(ctx)
	// A replica of an earlier version can have added a route.
	if err := g.SettleOfficialPrices(ctx); err != nil {
		return cur, false, err
	}
	return cur, true, nil
}

func (g *Gateway) refreshModelSlots(ctx context.Context, st access.ConfigRepository) error {
	rows, err := st.ModelSlots(ctx)
	if err != nil {
		return err
	}
	list := make([]modelSlot, 0, len(rows))
	for _, r := range rows {
		list = append(list, modelSlot{
			Name:           r.Name,
			PrimaryModel:   r.PrimaryModel,
			FallbackModels: slices.Clone(r.FallbackModels),
			Revision:       r.Revision,
		})
	}
	g.slots.mu.Lock()
	g.slots.rows.Store(&list)
	g.slots.mu.Unlock()
	return nil
}

func (g *Gateway) refreshSessionPauses(ctx context.Context, st access.ConfigRepository) error {
	g.pauses.mu.Lock()
	defer g.pauses.mu.Unlock()
	g.pauses.store = nil
	return g.pauses.refresh(ctx, st, time.Now().UTC())
}

// StartRevisionPoller runs a lightweight background loop polling
// ConfigRevisionWatermark so sibling proxy replicas pick up admin mutations
// within the poll window without requiring Redis.
func (g *Gateway) StartRevisionPoller(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = DefaultRevisionPollInterval
	}
	if g.configRepo() == nil {
		return
	}
	last, _, err := g.RefreshIfChanged(ctx, nil)
	if err != nil {
		slog.Warn("revision poller initial sync failed", "err", err)
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				next, changed, err := g.RefreshIfChanged(ctx, &last)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					slog.Warn("revision poller sync failed", "err", err)
					continue
				}
				if changed {
					last = next
				}
			}
		}
	}()
}
