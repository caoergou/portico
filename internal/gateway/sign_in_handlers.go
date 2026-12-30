package gateway

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/iplocation"
)

const (
	sessionLifetime    = 12 * time.Hour
	sessionActiveEvent = "internal/session-active"
)

type sessionActivity struct {
	id      string
	address string
	at      time.Time
}

// startSession records a sign-in and then sets its cookie. version is the session
// version that was read before or while the identity was checked. Without a
// record there is no session, except where no database could hold one.
func (g *Gateway) startSession(w http.ResponseWriter, r *http.Request, user, version, method string) error {
	browser, system := access.IdentifyBrowser(r.UserAgent())
	id, expires, err := g.Access.StartSignIn(r.Context(), access.SignIn{User: user, Version: version, Method: method,
		Browser: browser, System: system, Address: g.signInAddress(r)}, sessionLifetime)
	if errors.Is(err, access.ErrNoStore) {
		expires, err = time.Now().Add(sessionLifetime), nil
	}
	if err != nil {
		slog.Error("record a sign-in", "request_id", w.Header().Get("X-Tollarch-Request-Id"), "err", err)
		return err
	}
	g.Auth.IssueSession(w, auth.Session{User: user, ID: id, Version: version, ExpiresAt: expires})
	return nil
}

// signInAddress is empty when the address could be that of a proxy.
func (g *Gateway) signInAddress(r *http.Request) string {
	if ip, ok := g.clientAddress(r); ok {
		return ip.String()
	}
	return ""
}

// startCurrentSession is startSession for an identity that was checked without reading the session version.
func (g *Gateway) startCurrentSession(w http.ResponseWriter, r *http.Request, user, method string) error {
	version := ""
	if repo := g.Access.IdentityRepo(); repo != nil {
		var err error
		if version, err = repo.SessionVersion(r.Context(), user); err != nil {
			slog.Error("record a sign-in", "request_id", w.Header().Get("X-Tollarch-Request-Id"), "err", err)
			return err
		}
	}
	return g.startSession(w, r, user, version, method)
}

// sessionActive records the use of a session now and then in the background so
// a read request never waits for the write lock. At most one write runs per
// session at a time, and Bus.Wait drains in-flight writes before the store closes.
func (g *Gateway) sessionActive(r *http.Request, s auth.Session) {
	now := time.Now()
	if s.ID == "" || now.Sub(s.ActiveAt) < access.SignInActivityInterval || g.Bus == nil {
		return
	}
	if _, busy := g.activeSessions.LoadOrStore(s.ID, true); busy {
		return
	}
	// Private wake-up only. Bus.Wait drains this writer at shutdown.
	g.Bus.Emit(r.Context(), sessionActiveEvent, sessionActivity{id: s.ID, address: g.signInAddress(r), at: now})
}

func (g *Gateway) writeSessionActive(ctx context.Context, payload any) (any, error) {
	ev := payload.(sessionActivity)
	defer g.activeSessions.Delete(ev.id)
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := g.Access.SignInActive(writeCtx, ev.id, ev.address, ev.at); err != nil {
		slog.Warn("record the activity of a session", "err", err)
	}
	return nil, nil
}

// signInRow is what a member sees of their own sessions and an administrator of everyone's.
type signInRow struct {
	ID              string            `json:"id"`
	Browser         string            `json:"browser,omitempty"`
	System          string            `json:"system,omitempty"`
	Address         string            `json:"address,omitempty"`
	AddressLocation *iplocation.Place `json:"address_location,omitempty"`
	Method          string            `json:"method"`
	SignedInAt      time.Time         `json:"signed_in_at"`
	LastActiveAt    time.Time         `json:"last_active_at"`
	Current         bool              `json:"current,omitempty"` // the session that asks
}

type computerRow struct {
	KeyID           string            `json:"key_id"`
	Name            string            `json:"name"`
	System          string            `json:"system,omitempty"`
	Address         string            `json:"address,omitempty"`
	AddressLocation *iplocation.Place `json:"address_location,omitempty"`
	SignedInAt      time.Time         `json:"signed_in_at"`
	LastUsedAt      *time.Time        `json:"last_used_at,omitempty"`
}

type lastSignIn struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
}

type signInAnswer struct {
	Last *lastSignIn `json:"last_sign_in,omitempty"`
	// RecordedSince is set while an earlier version, which recorded none, ran within the kept period.
	RecordedSince *time.Time    `json:"recorded_since,omitempty"`
	KeptDays      int           `json:"kept_days"`
	Browsers      []signInRow   `json:"browsers"`
	Ended         []signInRow   `json:"ended"`
	Computers     []computerRow `json:"computers"`
	// The latest are listed, and there are more.
	BrowsersTruncated bool `json:"browsers_truncated"`
	EndedTruncated    bool `json:"ended_truncated"`
	// LastRequestAt is the time of the member's latest request to a model or tool.
	LastRequestAt *time.Time `json:"last_request_at,omitempty"`
}

func (g *Gateway) signIns(ctx context.Context, user, current string) (signInAnswer, error) {
	now, days := time.Now(), g.Cfg.IPRetention()
	if current != "" {
		current = access.SignInID(current)
	}
	list, err := g.Access.SignIns(ctx, user, current, now)
	if err != nil {
		return signInAnswer{}, err
	}
	// Keep cookie expiry and session checks on real time. Only the timestamps
	// displayed for the browsers that opened this demo belong to its clock.
	if !g.DemoTime.IsZero() {
		now = g.shownTime()
		for i := range list.Active {
			list.Active[i].SignedInAt, list.Active[i].ActiveAt = now, now
		}
	}
	rows := func(in []access.SignIn) []signInRow {
		out := make([]signInRow, 0, len(in))
		for _, s := range in {
			out = append(out, signInRow{s.ID, s.Browser, s.System, s.Address, iplocation.Describe(s.Address), s.Method,
				s.SignedInAt, s.ActiveAt, s.ID == current})
		}
		return out
	}
	requests, err := g.Ledger.Recent(user, 1)
	if err != nil {
		return signInAnswer{}, err
	}
	out := signInAnswer{KeptDays: days, Browsers: rows(list.Active), Ended: rows(list.Ended), Computers: make([]computerRow, 0, len(list.Computers)),
		BrowsersTruncated: list.MoreActive, EndedTruncated: list.MoreEnded}
	for _, c := range list.Computers {
		out.Computers = append(out.Computers, computerRow{c.KeyID, c.Name, c.System, c.Address, iplocation.Describe(c.Address), c.SignedInAt, c.LastUsedAt})
	}
	if len(requests) > 0 {
		out.LastRequestAt = &requests[0].Time
	}
	for _, s := range slices.Concat(list.Active, list.Ended) {
		if out.Last == nil || s.SignedInAt.After(out.Last.At) {
			out.Last = &lastSignIn{s.SignedInAt, s.Method}
		}
	}
	if list.Since.After(now.AddDate(0, 0, -days)) {
		out.RecordedSince = &list.Since
		// A later sign-in than the last one on record can be missing.
		if out.Last != nil && out.Last.At.Before(list.Since) {
			out.Last = nil
		}
	}
	return out, nil
}

func (g *Gateway) writeSignIns(w http.ResponseWriter, r *http.Request, user string) {
	asking, err := g.session(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	out, err := g.signIns(r.Context(), user, asking.ID)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, out)
	case errors.Is(err, access.ErrNotFound), errors.Is(err, access.ErrNoStore):
		writeMemberKeyStoreError(w, err, "no such person")
	default:
		slog.Error("read sign-ins", "request_id", w.Header().Get("X-Tollarch-Request-Id"), "err", err)
		writeJSON(w, http.StatusServiceUnavailable, map[string]any{
			"error": map[string]string{"type": "store_unavailable", "message": "The sign-ins could not be read. Try again."},
		})
	}
}

func (g *Gateway) endSignIn(w http.ResponseWriter, r *http.Request, user, action string) {
	id, actor := r.PathValue("id"), g.auditActor(w, r)
	err := g.Access.EndSignIn(r.Context(), user, id, access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod, Action: action})
	if err != nil {
		writeEndSessionError(w, err, "no such session")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ended": true, "id": id})
}

// writeEndSessionError answers a request that ended no session.
func writeEndSessionError(w http.ResponseWriter, err error, notFoundMsg string) {
	if errors.Is(err, access.ErrNotFound) || errors.Is(err, access.ErrUnauthenticated) || errors.Is(err, access.ErrNoStore) {
		writeMemberKeyStoreError(w, err, notFoundMsg)
		return
	}
	slog.Error("end a session", "request_id", w.Header().Get("X-Tollarch-Request-Id"), "err", err)
	writeJSON(w, http.StatusInternalServerError, map[string]any{
		"error": map[string]string{"type": "internal_error", "message": "The session could not be ended. Try again."},
	})
}

// A member reads and ends their own sessions only: the user comes from the session, never from the request.
func (g *Gateway) handleMySignIns(w http.ResponseWriter, r *http.Request) {
	g.writeSignIns(w, r, principalFrom(r.Context()).User)
}

func (g *Gateway) handleEndMySignIn(w http.ResponseWriter, r *http.Request) {
	g.endSignIn(w, r, principalFrom(r.Context()).User, "session.end")
}

func (g *Gateway) handleAdminSignIns(w http.ResponseWriter, r *http.Request) {
	g.writeSignIns(w, r, r.PathValue("user"))
}

func (g *Gateway) handleAdminEndSignIn(w http.ResponseWriter, r *http.Request) {
	g.endSignIn(w, r, r.PathValue("user"), "person.session.end")
}
