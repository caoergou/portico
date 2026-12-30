package gateway

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

type firstRequest struct {
	GuideOpen  bool   `json:"guide_open"`
	Preference string `json:"preference,omitempty"`
	// Answered: a model request of a client was answered, at any time.
	Answered bool           `json:"answered"`
	Latest   *latestRequest `json:"latest,omitempty"`
}

type latestRequest struct {
	RequestID string `json:"request_id"`
	Outcome   string `json:"outcome"`
	Canceled  bool   `json:"canceled"`
}

// handleFirstRequest serves GET /admin/api/first-request for the first-run
// guide. It reads records only until it can answer. A client request and an
// outcome are what they are in the request records.
func (g *Gateway) handleFirstRequest(w http.ResponseWriter, r *http.Request) {
	// The guide does not need a latest record once it has closed. Keep
	// ordinary API reads live, including the latest failure after an answer.
	if r.URL.Query().Get("guide") == "1" && (g.firstAnswered.Load() || g.legacyAnswered.Load()) {
		if g.firstAnswered.Load() {
			writeJSON(w, http.StatusOK, firstRequest{Answered: true})
		} else {
			writeJSON(w, http.StatusOK, map[string]bool{"guide_open": false})
		}
		return
	}
	if g.Ledger == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	out, err := g.clientSearch.read(r.Context(), g.findClient)
	if err == nil && !out.Answered && !g.legacyAnswered.Load() {
		err = g.checkLegacy(r.Context(), r.URL.Query().Get("guide") == "1")
	}
	if err == nil && out.Answered {
		g.firstAnswered.Store(true)
	}
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	// Limits are optional. A past answer closes setup even if a provider
	// has since gone quiet or this administrator has different grants.
	out.GuideOpen = !out.Answered && !g.firstAnswered.Load() && !g.legacyAnswered.Load()
	if p := principalFrom(r.Context()); p != nil {
		out.Preference = guidePreference(p.User)
	}
	writeJSON(w, http.StatusOK, out)
}

// Share only an in-flight read. The next caller must see a new answer.
// Preferences are added to each caller's copy after the shared read.
type clientSearch = guideRead[firstRequest]

type guideRead[T any] struct {
	mu      sync.Mutex
	pending *guideCall[T]
}

type guideCall[T any] struct {
	done   chan struct{}
	result T
	err    error
	retry  bool
}

func (s *guideRead[T]) read(ctx context.Context, find func(context.Context) (T, error)) (T, error) {
	var zero T
	for {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		s.mu.Lock()
		if call := s.pending; call != nil {
			s.mu.Unlock()
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-call.done:
				if err := ctx.Err(); err != nil {
					return zero, err
				}
				if call.retry {
					continue
				}
				return call.result, call.err
			}
		}
		call := &guideCall[T]{done: make(chan struct{}), err: errLedgerUnavailable}
		s.pending = call
		s.mu.Unlock()
		defer func() {
			s.mu.Lock()
			s.pending = nil
			close(call.done)
			s.mu.Unlock()
		}()
		call.result, call.err = find(ctx)
		// Only waiters retry when the caller that owned the read left.
		// A store error with a live owner is an error for everyone.
		call.retry = call.err != nil && ctx.Err() != nil
		return call.result, call.err
	}
}

func (g *Gateway) findClient(ctx context.Context) (firstRequest, error) {
	var out firstRequest
	err := g.Ledger.FindClientRequest(ctx, false, func(row meter.Row) bool {
		outcome, cause := outcomeOf(row, "")
		out.Latest = &latestRequest{row.RequestID, outcome, row.Status == "aborted" || cause == causeCanceled}
		out.Answered = outcome == statusAnswered || g.firstAnswered.Load()
		return true
	})
	if err == nil && !out.Answered && out.Latest != nil {
		err = g.Ledger.FindClientRequest(ctx, true, func(row meter.Row) bool {
			outcome, _ := outcomeOf(row, "")
			out.Answered = outcome == statusAnswered
			return out.Answered
		})
	}
	return out, err
}

func guidePreference(user string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("first-request:"+user)))
}

// The legacy scan has no origin index. Only guide reads can reuse a miss.
// New client answers are checked before this scan, even during that minute.
type legacySearch struct {
	guideRead[bool]
	missed time.Time
}

func (g *Gateway) checkLegacy(ctx context.Context, guide bool) error {
	s := &g.legacySearch
	s.mu.Lock()
	cached := g.legacyAnswered.Load() || (guide && time.Since(s.missed) < time.Minute)
	s.mu.Unlock()
	if cached {
		return nil
	}
	_, err := s.read(ctx, g.scanLegacy)
	return err
}

func (g *Gateway) scanLegacy(ctx context.Context) (bool, error) {
	found, err := g.Ledger.HasLegacyAnswer(ctx, func(row meter.Row) bool {
		status, _ := outcomeOf(row, "")
		return status == statusAnswered
	})
	if err == nil {
		if found {
			g.legacyAnswered.Store(true)
		} else {
			s := &g.legacySearch
			s.mu.Lock()
			s.missed = time.Now()
			s.mu.Unlock()
		}
	}
	return found, err
}
