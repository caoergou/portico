package gateway

import (
	"cmp"
	"slices"
	"strings"
)

// A route is one account and one upstream model. Its Chat, Messages and
// Responses endpoints are formats of that route, stored as one deployment each.
// Routing picks the route first and a format inside it second, so an account
// with two formats gets one share of the traffic and a session stays on its
// route whichever format serves it.
type routeInfo struct {
	id       string // lowest deployment ID, stable while a format rests or is off
	revision uint64 // sum over the formats: any configuration change moves it
	priority int32
}

type routeIndex struct {
	byDeployment map[string]string
	routes       map[string]routeInfo
}

func indexRoutes(rows []Channel) routeIndex {
	x := routeIndex{byDeployment: make(map[string]string, len(rows)), routes: make(map[string]routeInfo, len(rows))}
	for _, ch := range rows {
		key := ch.PublicModel + "\x00" + ch.routeGroup()
		x.byDeployment[ch.ID] = key
		r, seen := x.routes[key]
		if !seen || ch.ID < r.id {
			r.id = ch.ID
		}
		if !seen || ch.Priority > r.priority {
			r.priority = ch.Priority
		}
		r.revision += ch.Revision
		x.routes[key] = r
	}
	return x
}

// indexCandidateRoutes overlays the verified consumers of this request.
// Extra credentials and native protocol variants do not give an account
// additional turns. Never persist this projection on the shared channels.
func indexCandidateRoutes(rows []Channel, candidates []candidate) routeIndex {
	x := indexRoutes(rows)
	for _, c := range candidates {
		id := c.planRoute.account
		if id == "" {
			continue
		}
		if _, exists := x.byDeployment[c.deploymentID]; !exists {
			continue
		}
		k := c.id + "\x00" + id
		x.byDeployment[c.deploymentID] = k
		r, exists := x.routes[k]
		if !exists || r.priority < c.priority {
			r.priority = c.priority
		}
		// The opaque ID includes the verified project, origin and upstream
		// model. Changing a credential alone keeps the same affinity key.
		r.id, r.revision = id, 1
		x.routes[k] = r
	}
	return x
}

// key falls back to the deployment itself when the snapshot no longer has it.
func (x routeIndex) key(deploymentID string) string {
	if k, ok := x.byDeployment[deploymentID]; ok {
		return k
	}
	return "deployment/" + deploymentID
}

// route returns what session affinity binds to for a deployment.
func (x routeIndex) route(deploymentID string, revision uint64) routeInfo {
	if r, ok := x.routes[x.key(deploymentID)]; ok {
		return r
	}
	return routeInfo{id: deploymentID, revision: revision}
}

// group collects candidates by route, routes in first-seen order.
func (x routeIndex) group(cands []candidate) [][]candidate {
	at := make(map[string]int, len(cands))
	var out [][]candidate
	for _, c := range cands {
		k := x.key(c.deploymentID)
		i, ok := at[k]
		if !ok {
			i = len(out)
			at[k] = i
			out = append(out, nil)
		}
		out[i] = append(out[i], c)
	}
	return out
}

// sortFormats orders the formats of one route for callers whose own format is
// not offered; preferNative moves the caller's format first afterwards. The
// order is fixed so a session keeps its format and its upstream prompt cache.
func sortFormats(formats []candidate) []candidate {
	rank := func(c candidate) int {
		if c.m == nil {
			return 4
		}
		switch modelAPI(c.m.Upstream.Protocol) {
		case responsesAPI:
			return 0
		case chatAPI:
			return 1
		case messagesAPI:
			return 2
		}
		return 3
	}
	out := slices.Clone(formats)
	slices.SortStableFunc(out, func(a, b candidate) int {
		return cmp.Or(cmp.Compare(rank(a), rank(b)), strings.Compare(a.deploymentID, b.deploymentID))
	})
	return out
}

// routeWeightLocked is the weight of the whole route: formats do not add up.
func (rs *routerState) routeWeightLocked(formats []candidate) int {
	w := 0
	for _, c := range formats {
		w = max(w, rs.deploymentWeightLocked(c.deploymentID))
	}
	return w
}

// orderRoutesWRRLocked runs weighted round robin over routes, then lists every
// usable format of each route in turn.
func (rs *routerState) orderRoutesWRRLocked(tierKey string, live []candidate, x routeIndex) []candidate {
	groups := x.group(live)
	if len(groups) == len(live) {
		return rs.orderTierWRRLocked(tierKey, live)
	}
	formats := make(map[string][]candidate, len(groups))
	heads := make([]candidate, 0, len(groups))
	for _, g := range groups {
		// The heaviest format stands for the route in the round robin.
		head := slices.MinFunc(g, func(a, b candidate) int {
			return cmp.Or(cmp.Compare(rs.deploymentWeightLocked(b.deploymentID), rs.deploymentWeightLocked(a.deploymentID)),
				strings.Compare(a.deploymentID, b.deploymentID))
		})
		heads = append(heads, head)
		formats[head.deploymentID] = sortFormats(g)
	}
	out := make([]candidate, 0, len(live))
	for _, head := range rs.orderTierWRRLocked(tierKey, heads) {
		out = append(out, formats[head.deploymentID]...)
	}
	return out
}
