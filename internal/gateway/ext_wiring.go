package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/ext"
	"github.com/caoergou/tollarch/internal/meter"
)

type extSnapshotCtxKey struct{}

// extSnapshotBinding ties a pinned Snapshot to the Pipeline it came from so a
// context passed between two Gateway instances cannot borrow the wrong snapshot.
type extSnapshotBinding struct {
	pipe *ext.Pipeline
	snap *ext.Snapshot
}

func contextWithExtSnapshot(ctx context.Context, pipe *ext.Pipeline, snap *ext.Snapshot) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, extSnapshotCtxKey{}, extSnapshotBinding{pipe: pipe, snap: snap})
}

func extSnapshotFrom(ctx context.Context, pipe *ext.Pipeline) *ext.Snapshot {
	if ctx == nil || pipe == nil {
		return nil
	}
	b, ok := ctx.Value(extSnapshotCtxKey{}).(extSnapshotBinding)
	if !ok || b.pipe != pipe {
		return nil
	}
	return b.snap
}

// withExtSnapshot acquires one ext.Snapshot reference for the lifetime of an
// HTTP request (including streaming responses) so Pipeline.Swap waits until the
// request finishes before calling Module.Cleanup on the previous snapshot.
func (g *Gateway) withExtSnapshot(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if g == nil || g.Ext == nil || extSnapshotFrom(r.Context(), g.Ext) != nil {
			next.ServeHTTP(w, r)
			return
		}
		snap, release := g.Ext.Acquire()
		defer release()
		if snap != nil {
			r = r.WithContext(contextWithExtSnapshot(r.Context(), g.Ext, snap))
		}
		next.ServeHTTP(w, r)
	})
}

func (g *Gateway) acquireExtSnapshot(ctx context.Context) (*ext.Snapshot, func()) {
	if g == nil || g.Ext == nil {
		return nil, func() {}
	}
	if snap := extSnapshotFrom(ctx, g.Ext); snap != nil {
		return snap, func() {}
	}
	return g.Ext.Acquire()
}

// narrowAuthz runs Stage 1 AuthzNarrow hooks after core INV-09 authorization.
// When coreAllowed is false, extensions are never allowed to elevate access
// (INV-16).
func (g *Gateway) narrowAuthz(ctx context.Context, reqID string, p *access.Principal, capability, model string, coreAllowed bool) (ext.AuthzDecision, []*ext.HookError) {
	if !coreAllowed {
		return ext.AuthzDecision{Allowed: false, Code: "core_denied", Reason: "denied by core authorization"}, nil
	}
	if g == nil || g.Ext == nil {
		return ext.AuthzDecision{Allowed: true}, nil
	}
	snap, release := g.acquireExtSnapshot(ctx)
	defer release()
	var userID, keyID string
	var groups []string
	if p != nil {
		userID = p.User
		keyID = p.KeyID
		groups = slices.Clone(p.Groups)
	}
	return snap.RunAuthzNarrow(ctx, ext.AuthzRequest{
		RequestID:   reqID,
		UserID:      userID,
		KeyID:       keyID,
		Groups:      groups,
		Capability:  capability,
		Model:       model,
		CoreAllowed: coreAllowed,
	})
}

// inspectInputBody runs Stage 2 InputGuard hooks with Copy-on-Write raw-byte
// preservation (untouched requests keep the exact original byte slice).
func (g *Gateway) inspectInputBody(ctx context.Context, reqID string, p *access.Principal, capability, model string, raw []byte) ([]byte, *ext.AuthzDecision, []*ext.HookError) {
	if g == nil || g.Ext == nil {
		return raw, nil, nil
	}
	snap, release := g.acquireExtSnapshot(ctx)
	defer release()
	var userID string
	if p != nil {
		userID = p.User
	}
	return snap.RunInputGuard(ctx, ext.InputGuardRequest{
		RequestID:  reqID,
		UserID:     userID,
		Capability: capability,
		Model:      model,
		RawBody:    raw,
	})
}

// narrowRouteCandidates runs Stage 4 RouteNarrow hooks over already-entitled
// candidates. Any injected unknown candidate ID is dropped by internal/ext.
func (g *Gateway) narrowRouteCandidates(ctx context.Context, reqID string, p *access.Principal, capability, model string, candidates []ext.Candidate) ([]ext.Candidate, []*ext.HookError) {
	if g == nil || g.Ext == nil {
		return slices.Clone(candidates), nil
	}
	snap, release := g.acquireExtSnapshot(ctx)
	defer release()
	if snap == nil {
		return slices.Clone(candidates), nil
	}
	var userID string
	if p != nil {
		userID = p.User
	}
	return snap.RunRouteNarrow(ctx, ext.RouteNarrowRequest{
		RequestID:  reqID,
		UserID:     userID,
		Capability: capability,
		Model:      model,
		Candidates: slices.Clone(candidates),
	})
}

// beginIntent opens the ledger record of a call. With a sink it keeps the
// intent: the event repeats what the record took from it. After an error the
// record can be there all the same, and no event will tell of it.
func (g *Gateway) beginIntent(ctx context.Context, c *Call, intent meter.AttemptIntent) error {
	var err error
	c.ledgerIntentID, err = g.Ledger.BeginAttempt(ctx, intent)
	switch {
	case !g.MeterOut.HasSinks():
	case err == nil:
		kept := intent
		c.intent = &kept
	case !errors.Is(err, access.ErrSlotConflict): // a conflict is an answer: nothing was written
		meterEventLeftOut(c, "unacknowledged")
	}
	return err
}

func (g *Gateway) canFoldIntent() bool {
	return g != nil && g.Ledger != nil && g.Access != nil && g.Ledger.HasStore() && g.Ledger.SharesStore(g.Access.SQLiteStore())
}

func (g *Gateway) recordFoldedIntent(c *Call, id string, intent meter.AttemptIntent) {
	c.ledgerIntentID = id
	if g.MeterOut.HasSinks() {
		kept := intent
		c.intent = &kept
	}
}

func (g *Gateway) noteFoldedIntentErr(c *Call, err error) {
	if g.MeterOut.HasSinks() && !errors.Is(err, access.ErrSlotConflict) {
		meterEventLeftOut(c, "unacknowledged")
	}
}

// meterEventLeftOut logs a record that has no event, or can have none. The reason
// is a fixed word: an error of the store can repeat a stored value.
func meterEventLeftOut(c *Call, reason string) {
	slog.Error("meter event left out", "request_id", c.RequestID, "reason", reason)
}

// callMeterEvent describes the ledger record of a finished call with the values
// that the ledger stored; row is the one just written for a call without an
// intent, and writeErr the answer to that write. It returns false when the ledger
// did not acknowledge the record, or when the record is gone or cannot be read. The
// requested model name, the error text, the client address and the task stay out:
// they can hold what a member sent (INV-08).
func (g *Gateway) callMeterEvent(ctx context.Context, c *Call, row meter.Row, writeErr error) (ext.MeterEvent, bool) {
	var rec meter.LedgerEvent
	dims := c.Dims
	switch {
	case writeErr != nil:
		meterEventLeftOut(c, "unacknowledged")
		return ext.MeterEvent{}, false
	case c.ledgerIntentID == "":
		rec = meter.RecordedRow(row)
	case c.settled != nil:
		rec = *c.settled
	default:
		// This call did not settle its record, or did not learn that it had. The
		// record can still be open, be settled all the same or be gone.
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		stored, err := g.Ledger.QueryHistory(ctx, meter.UsageFilter{EventIDs: []string{c.ledgerIntentID}})
		reason := ""
		switch {
		case errors.Is(err, context.DeadlineExceeded) || err != nil && ctx.Err() != nil:
			reason = "timeout"
		case err != nil:
			reason = "read_failed"
		case len(stored) == 0:
			reason = "missing"
		}
		if reason != "" {
			meterEventLeftOut(c, reason)
			return ext.MeterEvent{}, false
		}
		rec = stored[0]
		dims = meter.EventRow(rec).Dims
	}
	ev := ext.MeterEvent{
		RequestID: c.RequestID, UserID: c.Principal.User, KeyID: c.Principal.KeyID,
		Capability: rec.Capability, Model: resolvedModel(rec.Capability, c.RequestedModel, c.managedRoute), ChannelID: rec.ChannelID, Status: rec.Status,
		InputTokens: rec.InputTokens, OutputTokens: rec.OutputTokens,
		CacheRead: rec.CacheReadTokens, CacheWrite: rec.CacheWriteTokens,
		Currency: rec.Currency, CostMicros: rec.Microdollars,
		CostIncomplete: rec.Microdollars != nil && meter.Row{Dims: dims}.HasUnpricedSearch(),
		LatencyMS:      rec.LatencyMS, OccurredAt: c.Started,
	}
	if rec.HTTPStatus != nil {
		ev.HTTPStatus = *rec.HTTPStatus
	}
	return ev, true
}

// resolvedModel is the model of a record by its name in the configuration, or
// empty. A wildcard alias accepts any text behind its prefix, so the requested
// name can be whatever the caller wrote. The capability names what it led to: a
// managed deployment by its public name, and a model of a static provider with the
// provider, which can itself be named "managed".
func resolvedModel(capability, requested string, managed bool) string {
	if meter.IsProbe(capability) { // an administrator tests a route: the name is its own
		return requested
	}
	id, ok := strings.CutPrefix(capability, "model:")
	if !ok {
		return ""
	}
	if managed {
		return strings.TrimPrefix(id, "managed/")
	}
	return id
}

// FinishBackground ends the work behind requests that are over: the ledger rows
// with their events, then the event sinks, then the extensions. Call it once the
// HTTP server has drained. After the rows it waits at most finishLimit, whatever a
// sink or an extension does. Its own log writes come on top: they are synchronous,
// like every other one, and last, so that a slow log holds up neither the sinks nor
// the cleanup.
//
// The wait for the last sink call is here because only the gateway knows that the
// extensions can own the sinks. The dispatcher closes them after its last worker, so
// a sink never runs on closed extensions, however late it returns.
func (g *Gateway) FinishBackground() {
	g.Bus.Wait()
	limit := time.NewTimer(finishLimit)
	defer limit.Stop()
	givenUp := g.MeterOut.Close()
	returned, closed := make(chan struct{}), make(chan struct{})
	// Without a worker AfterWorkers runs the function itself, and a cleanup can
	// block: only this goroutine may be left with it.
	go g.MeterOut.AfterWorkers(func() {
		defer close(closed)
		close(returned)
		g.Ext.Close()
	})
	unfinished := ""
	select {
	case <-closed:
	case <-limit.C:
		select {
		case <-returned:
			unfinished = "extensions still closing: their cleanup did not finish in time"
		default:
			unfinished = "extensions left open: a meter sink has not returned"
		}
	}
	if givenUp > 0 {
		slog.Warn("meter events given up: the sinks did not finish in time", "events", givenUp)
	}
	if unfinished != "" {
		slog.Warn(unfinished)
	}
}

// finishLimit is how long FinishBackground waits for the sinks and the extensions
// together: the time of the sinks and one second for the last call to return and
// the extensions to close. What the sinks do not use is left for the extensions. The
// time that the log takes for the warnings of FinishBackground is not in it.
const finishLimit = ext.MeterCloseTimeout + time.Second

// emitMeterEvent dispatches an immutable, content-free MeterEvent into the
// gateway's bounded MeterDispatcher (Stage 7, FailOpen).
func (g *Gateway) emitMeterEvent(ev ext.MeterEvent) bool {
	if g == nil || g.MeterOut == nil {
		return false
	}
	return g.MeterOut.Emit(ev)
}
