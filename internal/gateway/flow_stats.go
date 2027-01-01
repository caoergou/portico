package gateway

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/provider"
)

// Flow statistics feed the overview Sankey: who asked (group, person, client),
// which model, and which supplier account finally answered. Alerts list the
// deployments routing is currently avoiding and whether a standby still serves
// the same model.

var flowWindows = map[string]time.Duration{"24h": 24 * time.Hour, "7d": 7 * 24 * time.Hour, "30d": 30 * 24 * time.Hour}

// flowRecent is how far back an alert counts member requests that failed.
const flowRecent = 15 * time.Minute

// flowWindowStart resolves a window name; "month" is the UTC calendar month the
// overview's spend card uses, so the two agree.
func flowWindowStart(name string, now time.Time) (time.Time, bool) {
	if name == "month" {
		return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC), true
	}
	span, ok := flowWindows[name]
	return now.Add(-span), ok
}

type flowKey struct {
	Group, User, Client, Model, Connection, Outcome, Cause string
}

type flowRow struct {
	Group      string  `json:"group"`
	User       string  `json:"user"`
	Client     string  `json:"client"`
	Model      string  `json:"model"`
	Connection string  `json:"connection"`      // empty when the request never reached a supplier
	Outcome    string  `json:"outcome"`         // ok | error | unsent | running
	Cause      string  `json:"cause,omitempty"` // why a request was never sent
	Calls      int     `json:"calls"`
	USD        float64 `json:"usd"`
	// GroupUnknown separates "groups could not be read" from "in no group".
	GroupUnknown bool `json:"group_unknown,omitempty"`
	// ServiceAccount names the sender when it is a service account.
	ServiceAccount *callerAccount `json:"service_account,omitempty"`
}

type flowFailover struct {
	Model string `json:"model"`
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}

type flowAccount struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// flowProvider is a provider that answered requests in the range. The overview
// draws the flow chart only when two or more did.
type flowProvider struct {
	Name  string `json:"name"`
	Calls int    `json:"calls"`
}

// servedBy groups the requests a provider answered across its accounts. A
// request that still runs or has no known account is left out.
func servedBy(flows []flowRow, conns []Connection) []flowProvider {
	type entry struct {
		name  string
		calls int
	}
	key := map[string]string{}
	byKey := map[string]*entry{}
	for _, c := range conns {
		k, name := "account:"+c.ID, c.Name
		if c.ProviderID != nil && *c.ProviderID != "" {
			k = "provider:" + *c.ProviderID
			if def, ok := provider.Lookup(*c.ProviderID); ok && def.Name != "" {
				name = def.Name
			}
		}
		key[c.ID] = k
		if byKey[k] == nil {
			byKey[k] = &entry{name: name}
		}
	}
	for _, f := range flows {
		if f.Outcome == "unsent" || f.Outcome == "running" {
			continue
		}
		if k, ok := key[f.Connection]; ok {
			byKey[k].calls += f.Calls
		}
	}
	out := []flowProvider{}
	for _, e := range byKey {
		if e.calls > 0 {
			out = append(out, flowProvider{e.name, e.calls})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Calls > out[j].Calls || (out[i].Calls == out[j].Calls && out[i].Name < out[j].Name)
	})
	return out
}

type flowBackup struct {
	Connection string `json:"connection"`
	Name       string `json:"name"`
}

type flowAlert struct {
	Connection       string       `json:"connection"`
	Name             string       `json:"name"`
	Deployment       string       `json:"deployment"`
	Model            string       `json:"model"`
	State            HealthState  `json:"state"`
	Reason           string       `json:"reason,omitempty"`
	DisabledAt       *time.Time   `json:"disabled_at,omitempty"` // when this model became off on this account
	LastHTTPStatus   int          `json:"last_http_status,omitempty"`
	RemainingSeconds int64        `json:"remaining_seconds"`
	RecentFailures   int          `json:"recent_failures"` // member requests for the model that failed in the last 15 minutes
	Backups          []flowBackup `json:"backups"`
	// Direct calls to the model fail now, and how each fixed model name that
	// uses it fares; MembersAffected is true when either fails.
	DirectFails     bool             `json:"direct_fails"`
	FixedNames      []fixedNameReach `json:"fixed_names"`
	MembersAffected bool             `json:"members_affected"`
	NeedsAdmin      bool             `json:"needs_admin"`
}

// flowGroup picks one group per caller so each request belongs to at most one
// group: the first non-admin group, else the first group, else none.
func flowGroup(groups []string, admin map[string]bool) string {
	for _, g := range groups {
		if !admin[g] {
			return g
		}
	}
	if len(groups) > 0 {
		return groups[0]
	}
	return ""
}

// callerGroupLookup resolves the group for a request: the recorded billing
// group when present, otherwise the caller's current group from the directory.
// Members and service accounts share flowGroup (INV-13); unknown separates
// unreadable groups from callers without a group (INV-03).
type callerGroupLookup struct {
	memberGroup    map[string]string
	memberUnknown  map[string]bool
	serviceGroup   map[string]string
	serviceUnknown bool
}

func (g *Gateway) callerGroups(ctx context.Context) callerGroupLookup {
	if g.Access == nil {
		return callerGroupLookup{}
	}
	people := g.Access.People()
	return g.callerGroupsOf(ctx, people, g.Access.GroupListOf(people))
}

func (g *Gateway) callerGroupsOf(ctx context.Context, people []access.Person, groupList []access.GroupInfo) callerGroupLookup {
	out := callerGroupLookup{
		memberGroup:   make(map[string]string, len(people)),
		memberUnknown: make(map[string]bool, len(people)),
		serviceGroup:  map[string]string{},
	}
	admin := make(map[string]bool, len(groupList))
	for _, gi := range groupList {
		admin[gi.Name] = gi.Admin
	}
	for _, p := range people {
		// A readable subset cannot establish which group takes precedence.
		if p.GroupsUnknown {
			out.memberUnknown[p.User] = true
			continue
		}
		out.memberGroup[p.User] = flowGroup(p.Groups, admin)
	}
	if g.Access == nil {
		return out
	}
	accounts, err := g.Access.ServiceAccounts(ctx)
	if err != nil {
		if !errors.Is(err, access.ErrNoStore) {
			out.serviceUnknown = true
		}
		return out
	}
	for _, a := range accounts {
		out.serviceGroup[a.ID] = flowGroup(a.Groups, admin)
	}
	return out
}

func (l callerGroupLookup) groupFor(recorded string, kind *string, user string) (group string, unknown bool) {
	if recorded != "" {
		return recorded, false
	}
	if usagePrincipalKind(kind, user) == access.PrincipalKindService {
		if l.serviceUnknown {
			return "", true
		}
		return l.serviceGroup[user], false
	}
	return l.memberGroup[user], l.memberUnknown[user]
}

// requestFailed is the overview's definition of a failed request, used by the
// spend block, the live block and the flow map alike.
func requestFailed(row meter.Row) bool {
	return row.Status == "error" || row.Status == "unknown"
}

// flowOutcome sorts a request into what the map can show. Anything that never
// reached a supplier is "unsent", whatever the reason. A request that a crash
// interrupted has no call on record either, but the supplier may have it.
// Failures follow the overview's definition.
func flowOutcome(row meter.Row) string {
	switch {
	case auditOutcome(row.Status) == "pending":
		return "running"
	case len(row.Attempts) == 0 && auditOutcome(row.Status) != "ok" && row.Status != "unknown" && !toolFailed(row):
		return "unsent"
	case requestFailed(row):
		return "error"
	default:
		return "ok"
	}
}

func (g *Gateway) handleFlowStats(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	now := g.router().nowTime().UTC()
	// A window and an explicit range are two ways to say the same thing; the
	// page sends the range it shows, older callers keep their window.
	name := query.Get("window")
	var from, to time.Time
	// A window ends when the request starts, so a row recorded while the request
	// runs still belongs to it; an explicit range closes at midnight after its
	// last day.
	closesAtEnd := true
	if query.Get("from") != "" || query.Get("to") != "" {
		span, ok := parseDayRange(query, now)
		if name != "" || !ok {
			setupError(w, http.StatusBadRequest, "invalid_range",
				"Use either window, or from and to as YYYY-MM-DD with from on or before to and at most five years apart.")
			return
		}
		from, to = span.From, span.To
	} else {
		if name == "" {
			name = "month"
		}
		var ok bool
		from, ok = flowWindowStart(name, now)
		if !ok {
			setupError(w, http.StatusBadRequest, "invalid_window", "Use window=month, 24h, 7d or 30d.")
			return
		}
		to = now
		closesAtEnd = false
	}
	inRange := func(t time.Time) bool { return !t.Before(from) && (!closesAtEnd || t.Before(to)) }
	// Alerts look at the last few minutes even when the chosen window is shorter.
	scanFrom := from
	if recent := now.Add(-flowRecent); recent.Before(scanFrom) {
		scanFrom = recent
	}
	recentFailed := map[string]int{}
	probes := 0 // admin route tests count in the overview total but are not member traffic

	// Aggregate as rows stream by; group lookups take the access lock, so they wait.
	conns, rows := g.routingSnapshot()
	depToConn := connectionDeploymentMap(conns)
	knownConns := knownConnectionSet(conns)
	agg := map[flowKey]*flowRow{}
	kinds := map[string]*string{}
	failovers := map[[3]string]int{}
	err := g.Ledger.EachSince(r.Context(), scanFrom, func(row meter.Row) {
		if !strings.HasPrefix(row.Capability, "model:") {
			if meter.IsProbe(row.Capability) && inRange(row.Time) {
				probes++
			}
			return
		}
		model := row.RequestedModel
		if model == "" {
			model = strings.TrimPrefix(row.Capability, "model:")
		}
		outcome := flowOutcome(row)
		if len(row.Attempts) > 0 && outcome == "error" && !row.Time.Before(now.Add(-flowRecent)) {
			recentFailed[model]++
		}
		if !inRange(row.Time) {
			return
		}
		conn := ""
		if n := len(row.Attempts); n > 0 {
			conn = resolveAttemptConnectionID(row.Attempts[n-1], depToConn)
			for i, a := range row.Attempts {
				id := resolveAttemptConnectionID(a, depToConn)
				if to := resolveAttemptFailoverTo(row.Attempts, i, id, depToConn); to != "" {
					failovers[[3]string{model, id, to}]++
				}
			}
		} else {
			conn = resolveConnID(row.DeploymentID, row.Plugin, row.ChannelID, depToConn, knownConns)
		}
		k := flowKey{Group: derefString(row.BillingGroupID), User: row.User, Client: row.Client, Model: model, Connection: conn, Outcome: outcome}
		if k.Outcome == "unsent" {
			k.Cause = rowCause(row)
		}
		f := agg[k]
		if f == nil {
			f = &flowRow{User: k.User, Client: k.Client, Model: k.Model, Connection: k.Connection, Outcome: k.Outcome, Cause: k.Cause}
			agg[k] = f
		}
		if row.PrincipalKind != nil && *row.PrincipalKind != "" {
			kinds[row.User] = row.PrincipalKind
		}
		f.Calls++
		f.USD += row.CostSummary().Cost["USD"]
	})
	if err != nil {
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read request flows.")
		return
	}

	lookup := g.callerGroups(r.Context())
	senders := g.callerAccounts(r.Context())
	type resolvedKey struct {
		flowKey
		GroupUnknown bool
	}
	merged := make(map[resolvedKey]*flowRow, len(agg))
	for k, f := range agg {
		f.Group, f.GroupUnknown = lookup.groupFor(k.Group, kinds[f.User], f.User)
		rk := resolvedKey{
			flowKey: flowKey{
				Group: f.Group, User: f.User, Client: f.Client,
				Model: f.Model, Connection: f.Connection, Outcome: f.Outcome, Cause: f.Cause,
			},
			GroupUnknown: f.GroupUnknown,
		}
		if dst := merged[rk]; dst != nil {
			dst.Calls += f.Calls
			dst.USD += f.USD
			continue
		}
		f.ServiceAccount = senders(kinds[f.User], f.User)
		merged[rk] = f
	}
	flows := make([]flowRow, 0, len(merged))
	for _, f := range merged {
		flows = append(flows, *f)
	}
	sort.Slice(flows, func(i, j int) bool { return flows[i].Calls > flows[j].Calls })
	fo := make([]flowFailover, 0, len(failovers))
	for k, n := range failovers {
		fo = append(fo, flowFailover{k[0], k[1], k[2], n})
	}
	sort.Slice(fo, func(i, j int) bool { return fo[i].Count > fo[j].Count })

	accounts := make([]flowAccount, 0, len(conns))
	for _, c := range conns {
		accounts = append(accounts, flowAccount{c.ID, c.Name})
	}
	alerts := g.flowAlerts(conns, rows, now, recentFailed)
	out := map[string]any{
		"from": from, "to": to,
		"flows": flows, "failovers": fo, "accounts": accounts, "probes": probes,
		"served_by": servedBy(flows, conns),
		"alerts":    alerts,
		// About the present, whatever the range is.
		"health_verdict": g.currentHealth(conns, rows, g.recentCalls(r.Context(), rows, now), now, len(alerts)),
	}
	if name != "" {
		out["window"] = name
	}
	if alert := g.GuardrailAlert(r.Context()); alert != nil {
		out["guardrail_alert"] = alert
	}
	writeJSON(w, http.StatusOK, out)
}

// flowAlerts reports, per account and public model, the worst state that keeps
// routing away from a route, and which member requests fail because of it.
func (g *Gateway) flowAlerts(conns []Connection, rows []Channel, now time.Time, recentFailed map[string]int) []flowAlert {
	accounts := map[string]*Connection{}
	names := map[string]string{}
	for i := range conns {
		c := &conns[i]
		accounts[c.ID] = c
		names[c.ID] = c.Name
	}
	reach := newRouteReach(channelRoutes(rows), g.routerHealth(rows, true), g.slotList())
	reach.permitted = g.routeAvailability(context.Background(), rows)
	alerts := buildFlowAlerts(reach, names, now, recentFailed)
	for i, a := range alerts {
		if account := accounts[a.Connection]; account != nil && a.State == "disabled" {
			// A continuously disabled legacy model can lose its oldest
			// route to an archive or rename. Its start is still unknown.
			alerts[i].DisabledAt = account.disabledAt(a.Model)
		}
	}
	return alerts
}

// alertSeverity orders the states an alert can report so it names the worst.
func alertSeverity(state, reason string) int {
	switch {
	case state == "failed" && reason == "credential_paused":
		return 3
	case state == "cooldown":
		return 2
	case state == "ready" || state == "disabled":
		return 0
	}
	return 4 // a configuration problem stops the route until an administrator fixes it
}

func buildFlowAlerts(reach *routeReach, names map[string]string, now time.Time, recentFailed map[string]int) []flowAlert {
	byModel := map[string][]reachRoute{}
	allByModel := map[string][]reachRoute{}
	accountTotal := map[string]int{}
	accountEnabled := map[string]int{}
	var models []string
	for _, x := range reach.routes {
		if x.Account != "" {
			accountTotal[x.Account]++
			if x.Enabled {
				accountEnabled[x.Account]++
			}
		}
		if x.Model == "" {
			continue
		}
		if allByModel[x.Model] == nil {
			models = append(models, x.Model)
		}
		allByModel[x.Model] = append(allByModel[x.Model], x)
		if x.Enabled {
			byModel[x.Model] = append(byModel[x.Model], x)
		}
	}
	alerts := []flowAlert{}
	for _, model := range models {
		routes := byModel[model]
		worst := map[string]*flowAlert{}
		rank := map[string]int{}
		var order []string
		var direct bool
		var fixed []fixedNameReach
		for _, x := range routes {
			state, reason := reach.state(x)
			deployment := x.ID
			h, tracked := reach.health[deployment]
			// A shared key can stop another model without a request to it.
			// Report that impact only if the model lost service, and keep
			// the rejection and countdown on the route that saw them.
			if state == "failed" && reason == "credential_paused" {
				if h.State != HealthCredentialPaused {
					if fixed == nil {
						direct, fixed = reach.impact(model)
					}
					if !membersAffected(direct, fixed) {
						continue
					}
				}
				deployment = reach.pausedBy[x.Account]
				h, tracked = reach.health[deployment]
			}
			severity := alertSeverity(state, reason)
			if severity == 0 {
				continue
			}
			a := worst[x.Account]
			if a == nil {
				name := names[x.Account]
				if name == "" {
					name = x.Name
				}
				a = &flowAlert{Connection: x.Account, Name: name, Model: model, Backups: []flowBackup{}, RecentFailures: recentFailed[model]}
				worst[x.Account] = a
				order = append(order, x.Account)
			} else if severity <= rank[x.Account] {
				continue
			}
			rank[x.Account] = severity
			var left int64
			if d := h.CooldownUntil.Sub(now); tracked && d > 0 {
				left = int64((d-1)/time.Second) + 1
			}
			a.Deployment, a.Reason, a.LastHTTPStatus, a.RemainingSeconds = deployment, h.Reason, h.LastHTTPStatus, left
			a.State = h.State
			if severity == 4 {
				a.State, a.Reason, a.LastHTTPStatus, a.RemainingSeconds = HealthState(state), "", 0, 0
			}
			a.NeedsAdmin = severity >= 3
		}
		modelDisabled := len(routes) == 0
		for _, x := range allByModel[model] {
			if x.Enabled || worst[x.Account] != nil {
				continue
			}
			pausedProvider := x.Account != "" && accountTotal[x.Account] > 0 && accountEnabled[x.Account] == 0
			if !pausedProvider && !modelDisabled {
				continue
			}
			name := names[x.Account]
			if name == "" {
				name = x.Name
			}
			var accountRoutes []reachRoute
			for _, y := range allByModel[model] {
				if y.Account == x.Account {
					accountRoutes = append(accountRoutes, y)
				}
			}
			worst[x.Account] = &flowAlert{
				Connection:     x.Account,
				Name:           name,
				Model:          model,
				Deployment:     x.ID,
				State:          "disabled",
				DisabledAt:     routesDisabledSince(accountRoutes),
				NeedsAdmin:     true,
				Backups:        []flowBackup{},
				RecentFailures: recentFailed[model],
			}
			order = append(order, x.Account)
		}
		if len(order) == 0 {
			continue
		}
		if fixed == nil {
			direct, fixed = reach.impact(model)
		}
		for _, id := range order {
			a := worst[id]
			for _, y := range routes {
				if reach.canAnswer(y) && !slices.ContainsFunc(a.Backups, func(b flowBackup) bool { return b.Connection == y.Account }) {
					// Same account, another endpoint: the portal words it, so no protocol name leaks.
					name := names[y.Account]
					if name == "" {
						name = y.Name
					}
					a.Backups = append(a.Backups, flowBackup{y.Account, name})
				}
			}
			a.DirectFails, a.FixedNames = direct, fixed
			a.MembersAffected = membersAffected(direct, fixed)
			alerts = append(alerts, *a)
		}
	}
	sort.Slice(alerts, func(i, j int) bool {
		if alerts[i].MembersAffected != alerts[j].MembersAffected {
			return alerts[i].MembersAffected
		}
		return alerts[i].Name+alerts[i].Model < alerts[j].Name+alerts[j].Model
	})
	return alerts
}
