package gateway

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

const (
	healthWake       = "internal/flush-route-health"
	healthQueueLimit = 256
)

type healthQueue struct {
	pending []access.RouteHealthChange
	dropped int
}

// The first entry starts a single writer. Leave its batch at the head until
// commit so concurrent completions append in transition order, even at equal timestamps.
func (rs *routerState) recordHealthLocked(g *Gateway, ch *Channel, at time.Time, state HealthState, requestID string) {
	q := &rs.history
	if len(q.pending) >= healthQueueLimit {
		q.dropped++
		return
	}
	q.pending = append(q.pending, access.RouteHealthChange{
		Time: at.UTC(), ConnectionID: ch.ConnectionID, PublicModel: ch.PublicModel, State: string(state), RequestID: requestID,
	})
	if len(q.pending) == 1 {
		// Private wake-up only. Bus.Wait drains this writer at shutdown.
		g.Bus.Emit(context.Background(), healthWake, nil)
	}
}

func (g *Gateway) flushRouteHealth(ctx context.Context, _ any) (any, error) {
	rs := g.router()
	q := &rs.history
	rs.mu.Lock()
	for len(q.pending) > 0 {
		batch := q.pending
		rs.mu.Unlock()
		writeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		var err error
		if repo := g.Access.TelemetryRepo(); repo != nil {
			err = repo.RecordRouteHealth(writeCtx, batch)
		}
		cancel()
		rs.mu.Lock()
		if err != nil {
			q.dropped += len(batch)
		}
		q.pending = q.pending[len(batch):]
	}
	dropped := q.dropped
	*q = healthQueue{}
	rs.mu.Unlock()
	if dropped != 0 {
		slog.Warn("route health changes not recorded", "count", dropped)
	}
	return nil, nil
}

type healthHistoryEvent struct {
	ID        int64     `json:"id"`
	Time      time.Time `json:"time"`
	Name      string    `json:"name"`
	Model     string    `json:"model"`
	State     string    `json:"state"`
	RequestID string    `json:"request_id,omitempty"`
}

func (g *Gateway) handleHealthHistory(w http.ResponseWriter, r *http.Request) {
	rs := g.router()
	rs.mu.Lock()
	now := rs.nowTime().UTC()
	rs.mu.Unlock()
	repo := g.Access.TelemetryRepo()
	if repo == nil {
		setupError(w, http.StatusServiceUnavailable, "health_history_unavailable", "Could not read health history. Try again.")
		return
	}
	rows, truncated, err := repo.RecentRouteHealth(r.Context(), now)
	if err != nil {
		setupError(w, http.StatusServiceUnavailable, "health_history_unavailable", "Could not read health history. Try again.")
		return
	}
	names := map[string]string{}
	for _, c := range g.listConnections() {
		names[c.ID] = c.Name
	}
	events := make([]healthHistoryEvent, 0, len(rows))
	for _, row := range rows {
		events = append(events, healthHistoryEvent{row.ID, row.Time.UTC(), names[row.ConnectionID], row.PublicModel, row.State, row.RequestID})
	}
	writeJSON(w, http.StatusOK, map[string]any{"as_of": now, "truncated": truncated, "events": events})
}
