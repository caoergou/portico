package gateway

import (
	"fmt"
	"mime"
	"net/http"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
)

// The console shows the routes of one account and model as one row. These writes
// cover a whole row or a whole model, so they apply completely or not at all.

type routeRef struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Priority int32  `json:"priority"`
}

func (c Connection) liveRoutes() int {
	n := 0
	for _, d := range c.Deployments {
		if d.archivedAt == nil {
			n++
		}
	}
	return n
}

var errRoutesChanged = fmt.Errorf("%w: the routes changed, reload before saving", channelConflict)

// matchRoutes requires refs to name exactly the live routes that match. A route
// added, removed or edited since the page was read refuses the write.
func matchRoutes(conns []Connection, refs []routeRef, match func(Connection, Deployment) bool) (map[string]routeRef, error) {
	if len(refs) == 0 {
		return nil, badRequestHint("Select at least one route.")
	}
	want := make(map[string]routeRef, len(refs))
	for _, ref := range refs {
		want[ref.ID] = ref
	}
	if len(want) != len(refs) {
		return nil, badRequestHint("List each route once.")
	}
	found := 0
	for _, c := range conns {
		for _, d := range c.Deployments {
			if d.archivedAt != nil || !match(c, d) {
				continue
			}
			if ref, ok := want[d.ID]; !ok || ref.Revision != d.Revision {
				return nil, errRoutesChanged
			}
			found++
		}
	}
	if found != len(refs) {
		return nil, errRoutesChanged
	}
	return want, nil
}

// matchSupplier finds the supplier that refs name: every live route of one
// account and provider model behind one public model.
func matchSupplier(conns []Connection, refs []routeRef) (ci int, first Deployment, want map[string]routeRef, err error) {
	if len(refs) == 0 {
		return 0, Deployment{}, nil, badRequestHint("Select at least one route.")
	}
	ci = -1
	for i, c := range conns {
		if j := slices.IndexFunc(c.Deployments, func(d Deployment) bool { return d.ID == refs[0].ID && d.archivedAt == nil }); j >= 0 {
			ci, first = i, c.Deployments[j]
			break
		}
	}
	if ci < 0 {
		return 0, Deployment{}, nil, errRoutesChanged
	}
	want, err = matchRoutes(conns, refs, func(c Connection, d Deployment) bool {
		return c.ID == conns[ci].ID && d.PublicModel == first.PublicModel && d.UpstreamModel == first.UpstreamModel
	})
	return ci, first, want, err
}

func routeAudit(actor auditActorContext, action, kind, id, name, summary string, changes access.AuditChanges) access.AuditEvent {
	return withAuditChanges(access.AuditEvent{
		RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod,
		Action: action, TargetKind: kind, TargetID: id, Summary: summary, CreatedAt: actor.eventTime(),
	}, name, changes)
}

// archiveRoutes removes one model from one account. It disables the routes in the
// same write: an older version that ignores archivedAt must not serve them again.
func (g *Gateway) archiveRoutes(refs []routeRef, actor auditActorContext) error {
	return g.archiveConfirmedRoutes(refs, actor, nil)
}

func removalGroups(granted, inherited []string) []string {
	groups := []string{}
	for _, group := range granted {
		if !slices.Contains(inherited, group) {
			groups = append(groups, group)
		}
	}
	return groups
}

func (g *Gateway) archiveConfirmedRoutes(refs []routeRef, actor auditActorContext, confirmed []string) error {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	if g.configRepo() == nil {
		return badRequestHint("Configure SQLite storage before removing a model.")
	}
	conns := slices.Clone(g.channels.connections)
	ci, model, want, err := matchSupplier(conns, refs)
	if err != nil {
		return err
	}
	// The console echoes the preview. Older API clients send routes alone.
	// Recheck while both route and group edits are excluded.
	if confirmed != nil {
		var affected []string
		last := !slices.ContainsFunc(g.channels.rows, func(row Channel) bool {
			_, removing := want[row.ID]
			return row.PublicModel == model.PublicModel && !removing
		})
		if last {
			capability := "model:managed/" + model.PublicModel
			groups := g.Access.ModelGroups(capability).Groups
			groups = slices.DeleteFunc(groups, func(group string) bool {
				return g.Cfg.Groups[group].Admin || !g.Access.IsKnownGroup(group)
			})
			affected = removalGroups(groups, g.Access.InheritedGroups(capability))
		}
		if !slices.Equal(affected, confirmed) {
			return errRoutesChanged
		}
	}
	previous := conns[ci]
	c := previous.clone()
	now := g.clockUTC()
	var changes access.AuditChanges
	for i := range c.Deployments {
		d := &c.Deployments[i]
		if _, ok := want[d.ID]; !ok {
			continue
		}
		d.Enabled, d.archivedAt = false, &now
		stampDisabledAt(d, &previous.Deployments[i], now)
		if d.Revision, err = nextRevision(d.Revision); err != nil {
			return err
		}
		auditDeployment(&changes, d.Name, previous.Deployments[i], *d)
	}
	c.releaseUnrouted()
	if c.Revision, err = nextRevision(c.Revision); err != nil {
		return err
	}
	conns[ci] = c
	actor.now = now
	ev := routeAudit(actor, "channel.archive", "connection", c.ID, c.Name+" · "+model.PublicModel,
		fmt.Sprintf("channel.archive %s model=%s (rev=%d, routes=%d)", c.ID, model.PublicModel, c.Revision, len(refs)), changes)
	return g.commitRoutingWithAudit(conns, g.channels.proxies, &ev)
}

// orderRoutes sets the priority of every route of one model. The order spans
// accounts, so all of them change in one write.
func (g *Gateway) orderRoutes(model string, refs []routeRef, actor auditActorContext) error {
	g.channels.mu.Lock()
	defer g.channels.mu.Unlock()
	before := slices.Clone(g.channels.connections)
	conns := slices.Clone(before)
	want, err := matchRoutes(conns, refs, func(_ Connection, d Deployment) bool { return d.PublicModel == model })
	if err != nil {
		return err
	}
	anyChanged := false
	for ci := range conns {
		previous := conns[ci]
		c := previous.clone()
		changed := false
		for i := range c.Deployments {
			d := &c.Deployments[i]
			ref, ok := want[d.ID]
			if !ok || d.Priority == ref.Priority {
				continue
			}
			d.Priority, changed, anyChanged = ref.Priority, true, true
			if d.Revision, err = nextRevision(d.Revision); err != nil {
				return err
			}
		}
		if !changed {
			continue
		}
		if c.Revision, err = nextRevision(c.Revision); err != nil {
			return err
		}
		conns[ci] = c
	}
	if !anyChanged {
		return nil
	}
	changes := auditModelOrder(model, before, conns)
	ev := routeAudit(actor, "model.order.update", "model", model, model,
		fmt.Sprintf("model.order.update %s (routes=%d)", model, len(refs)), changes)
	return g.commitRoutingWithAudit(conns, g.channels.proxies, &ev)
}

func (g *Gateway) handleArchiveRoutes(w http.ResponseWriter, r *http.Request) {
	g.handleRouteRows(w, r, func(_ string, refs []routeRef, groups []string) error {
		return g.archiveConfirmedRoutes(refs, g.auditActor(w, r), groups)
	})
}

func (g *Gateway) handleOrderRoutes(w http.ResponseWriter, r *http.Request) {
	g.handleRouteRows(w, r, func(model string, refs []routeRef, _ []string) error {
		return g.orderRoutes(model, refs, g.auditActor(w, r))
	})
}

func (g *Gateway) handleRouteRows(w http.ResponseWriter, r *http.Request, write func(string, []routeRef, []string) error) {
	w.Header().Set("Cache-Control", "no-store")
	if media, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); media != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the routes as application/json."}})
		return
	}
	var body struct {
		Model         string     `json:"model"`
		Routes        []routeRef `json:"routes"`
		RemovalGroups []string   `json:"removal_groups"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<20), &body); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Invalid route JSON or unknown field."}})
		return
	}
	err := write(body.Model, body.Routes, body.RemovalGroups)
	writeChannelSaveResult(w, false, map[string]any{"ok": true}, err)
}
