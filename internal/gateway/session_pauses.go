package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// The database is authoritative. Serialize expiry and manual changes through
// the same lock and publish only committed revisions to request admission.
type pauseCache struct {
	mu      sync.Mutex
	store   access.ConfigRepository
	current map[string]access.SessionPause
	next    time.Time
}

func (c *pauseCache) publish(p access.SessionPause) {
	c.current[p.Hash] = p
	if !p.PausedUntil.IsZero() && (c.next.IsZero() || p.PausedUntil.Before(c.next)) {
		c.next = p.PausedUntil
	}
}

func (c *pauseCache) refresh(ctx context.Context, st access.ConfigRepository, now time.Time) error {
	if c.store != st {
		rows, err := st.SessionPauses(ctx)
		if err != nil {
			return err
		}
		c.store, c.current, c.next = st, make(map[string]access.SessionPause, len(rows)), time.Time{}
		for _, p := range rows {
			c.publish(p)
		}
	}
	if c.next.IsZero() || c.next.After(now) {
		return nil
	}
	expired, err := st.ExpireSessionPauses(ctx, now)
	if err != nil {
		return err
	}
	for _, p := range expired {
		c.current[p.Hash] = p
	}
	c.next = time.Time{}
	for _, p := range c.current {
		if !p.PausedUntil.IsZero() && (c.next.IsZero() || p.PausedUntil.Before(c.next)) {
			c.next = p.PausedUntil
		}
	}
	return nil
}

func (g *Gateway) pauseStore() access.ConfigRepository {
	if !g.Ledger.HasStore() {
		return nil
	}
	return g.configRepo()
}

// StartSessionPauses restores durable state before the listener opens. Reads
// and writes also check expiry, so a late sweep never extends a pause.
func (g *Gateway) StartSessionPauses(ctx context.Context) error {
	st := g.pauseStore()
	if st == nil {
		return nil
	}
	sweep := func() error {
		c := &g.pauses
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.refresh(ctx, st, g.router().nowTime().UTC())
	}
	if err := sweep(); err != nil {
		return err
	}
	go func() {
		timer := time.NewTicker(time.Minute)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				if err := sweep(); err != nil && ctx.Err() == nil {
					slog.Error("session pause expiry failed")
				}
			}
		}
	}()
	return nil
}

type pauseStatus struct {
	Revision    int64      `json:"revision"`
	PausedUntil *time.Time `json:"paused_until,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	AdminPaused bool       `json:"admin_paused,omitempty"`
}

func pauseProjection(p access.SessionPause) *pauseStatus {
	out := &pauseStatus{Revision: p.Revision}
	if !p.PausedUntil.IsZero() {
		out.PausedUntil = &p.PausedUntil
		out.Reason = p.Reason
		if p.CreatedBy != "" && p.CreatedBy != p.UserID {
			out.AdminPaused = true
		}
	}
	return out
}

// activePausedSessions 返回当前仍处于暂停生效期内的会话快照（成员视图仅限本人）。
func (g *Gateway) activePausedSessions(ctx context.Context, admin bool, user string, now time.Time) ([]access.SessionPause, error) {
	st := g.pauseStore()
	if st == nil {
		return nil, nil
	}
	c := &g.pauses
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.refresh(ctx, st, now); err != nil {
		return nil, err
	}
	var out []access.SessionPause
	for _, p := range c.current {
		if p.PausedUntil.IsZero() || !p.PausedUntil.After(now) {
			continue
		}
		if !admin && (p.UserID != user || (p.PrincipalKind != "" && p.PrincipalKind != "human")) {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (g *Gateway) attachPauseStatus(ctx context.Context, items ...*taskSummary) error {
	st := g.pauseStore()
	if st == nil || len(items) == 0 {
		return nil
	}
	c := &g.pauses
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.refresh(ctx, st, g.router().nowTime().UTC()); err != nil {
		return err
	}
	for _, s := range items {
		if s.Source == "inferred" {
			continue
		}
		p := c.current[s.ID]
		if p.Revision != 0 && (p.UserID != s.User || p.PrincipalKind != s.owner || p.Source != s.Source) {
			return access.ErrNotFound
		}
		s.Pause = pauseProjection(p)
	}
	return nil
}

func (g *Gateway) changePause(admin bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		st := g.pauseStore()
		if st == nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		id := r.PathValue("id")
		if !validTaskDigest(id) {
			writeMemberKeyStoreError(w, access.ErrNotFound, "Session not found.")
			return
		}
		var body struct {
			Revision *int64 `json:"revision"`
			Minutes  *int   `json:"minutes"`
		}
		if decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1024), &body) != nil || body.Revision == nil || *body.Revision < 0 ||
			(r.Method == http.MethodPost) != (body.Minutes != nil) || body.Minutes != nil && (*body.Minutes < 1 || *body.Minutes > 1440) {
			writeErr(w, errBadRequest)
			return
		}
		actor := g.auditActor(w, r)
		member := ""
		if !admin {
			p := principalFrom(r.Context())
			if p == nil || p.User == "" || p.Kind == access.PrincipalKindService {
				writeErr(w, access.ErrNotEntitled)
				return
			}
			member = p.User
			// 若当前有效暂停是由管理员施加的手动锁定，成员不得绕过管理员自助恢复。
			if r.Method == http.MethodDelete {
				c := &g.pauses
				c.mu.Lock()
				err := c.refresh(r.Context(), st, g.router().nowTime().UTC())
				cur := c.current[id]
				c.mu.Unlock()
				if err != nil {
					writeErr(w, errLedgerUnavailable)
					return
				}
				if !cur.PausedUntil.IsZero() && cur.PausedUntil.After(g.router().nowTime().UTC()) &&
					cur.UserID == member && cur.CreatedBy != "" && cur.CreatedBy != member {
					writeErr(w, access.ErrNotEntitled)
					return
				}
			}
		}
		ev := access.AuditEvent{Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID}
		saved, err := g.savePause(r.Context(), st, id, member, *body.Revision, body.Minutes, ev)
		switch {
		case err == nil:
			writeJSON(w, 200, pauseProjection(saved))
		case errors.Is(err, access.ErrNotFound):
			writeMemberKeyStoreError(w, err, "Session not found.")
		case errors.Is(err, access.ErrSessionPauseConflict):
			writeActionableError(w, http.StatusConflict, "conflict", "conflict", false, err)
		default:
			writeErr(w, errLedgerUnavailable)
		}
	}
}

func (g *Gateway) savePause(ctx context.Context, st access.ConfigRepository, id, member string, revision int64, minutes *int, ev access.AuditEvent) (access.SessionPause, error) {
	c := &g.pauses
	c.mu.Lock()
	defer c.mu.Unlock()
	now := g.router().nowTime().UTC()
	if err := c.refresh(ctx, st, now); err != nil {
		return access.SessionPause{}, err
	}
	var until time.Time
	if minutes != nil {
		until = now.Add(time.Duration(*minutes) * time.Minute)
	}
	saved, err := st.ChangeSessionPause(ctx, id, member, revision, until, now, ev)
	if err == nil {
		c.publish(saved)
	}
	return saved, err
}

func (g *Gateway) withTask(r *http.Request, body map[string]any) *http.Request {
	// The decoded body can change or clear a client marker read at ingress.
	task := g.traceKey.requestTask(principalFrom(r.Context()), r.Header, body)
	if task == taskFromContext(r.Context()) {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), taskContextKey{}, task))
}

const pauseCode = "session_paused"

type pausedSession struct {
	until  time.Time
	wait   time.Duration // until then, by the clock that checked the pause
	reason string
}

func (*pausedSession) Error() string { return pauseCode }

// Admission runs once for the original request, not on stream chunks or
// standby attempts. A subsequent pause cannot interrupt a billable stream.
func (g *Gateway) rejectPausedSession(w http.ResponseWriter, r *http.Request, first candidate, asked string, api modelAPI, fail func(http.ResponseWriter, error)) bool {
	principal := principalFrom(r.Context())
	pause, err := g.taskPause(r.Context(), principal)
	if err != nil {
		fail(w, err)
		return true
	}
	if pause == nil {
		return false
	}
	// A denied static model has no channelRejection. Keep the normal access
	// result and receipt, without disclosing the task's pause or deadline.
	call := &Call{RequestID: newID(), Started: time.Now(), Principal: principal, Client: recordedClient(r.Context()),
		Capability: "model:" + first.id, RequestedModel: asked, slotRevision: first.slotRevision,
		managedRoute: first.revision != 0 && g.MeterOut.HasSinks(),
		Status:       "denied", Err: pauseCode}
	// The authenticated owner can be revoked while the body is being read.
	// In that case the receipt still belongs to the owner seen at ingress.
	current, accessErr := g.currentModelPrincipal(r)
	if accessErr == nil {
		call.Principal = current
		accessErr = g.checkCallEntitlement(r.Context(), call)
	}
	if accessErr != nil {
		call.Err = accessErr.Error()
	} else {
		call.sessionPaused = true
	}
	w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
	// A deferred attribution failure must leave the pause response intact.
	ctx, _ := withDeferredBillingGroup(r.Context())
	if err := g.recordDurableCall(ctx, call); err != nil {
		fail(w, errLedgerUnavailable)
		return true
	}
	if accessErr != nil {
		fail(w, accessErr)
		return true
	}
	writeActionableError(w, 429, pauseCode, "rate_limit_error", api == messagesAPI, pause)
	return true
}

func (g *Gateway) taskPause(ctx context.Context, p *access.Principal) (*pausedSession, error) {
	task := taskFromContext(ctx)
	if task.hash == "" {
		return nil, nil
	}
	item := taskSummary{ID: task.hash, Source: task.source, User: p.User, owner: ownerKind(p.LedgerKind())}
	if g.attachPauseStatus(ctx, &item) != nil {
		return nil, errLedgerUnavailable
	}
	now := g.router().nowTime().UTC()
	if item.Pause != nil && item.Pause.PausedUntil != nil && item.Pause.PausedUntil.After(now) {
		until := *item.Pause.PausedUntil
		return &pausedSession{until: until, wait: until.Sub(now), reason: "manual"}, nil
	}
	return nil, nil
}
