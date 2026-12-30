package gateway

import (
	"context"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/ext"
)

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
	snap, release := g.Ext.Acquire()
	defer release()
	var userID, keyID string
	var groups []string
	if p != nil {
		userID = p.User
		keyID = p.KeyID
		groups = p.Groups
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
	snap, release := g.Ext.Acquire()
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
		return candidates, nil
	}
	snap, release := g.Ext.Acquire()
	defer release()
	var userID string
	if p != nil {
		userID = p.User
	}
	return snap.RunRouteNarrow(ctx, ext.RouteNarrowRequest{
		RequestID:  reqID,
		UserID:     userID,
		Capability: capability,
		Model:      model,
		Candidates: candidates,
	})
}

// emitMeterEvent dispatches an immutable, content-free MeterEvent into the
// gateway's bounded MeterDispatcher (Stage 7, FailOpen).
func (g *Gateway) emitMeterEvent(ev ext.MeterEvent) bool {
	if g == nil || g.MeterOut == nil {
		return false
	}
	return g.MeterOut.Emit(ev)
}
