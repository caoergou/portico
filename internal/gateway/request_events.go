package gateway

import (
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

const maxRequestEvents = 100

type requestEvents struct {
	AsOf           time.Time             `json:"as_of"`
	Truncated      bool                  `json:"truncated"`
	Alerts         []requestAlert        `json:"alerts"`
	Events         []requestEvent        `json:"events"`
	HealthVerdict  healthVerdict         `json:"health_verdict"`
	GuardrailAlert *guardrailPolicyAlert `json:"guardrail_alert,omitempty"`
}

type requestAlert struct {
	Connection       string           `json:"connection"`
	Name             string           `json:"name"`
	Model            string           `json:"model"`
	State            HealthState      `json:"state"`
	Reason           string           `json:"reason,omitempty"`
	DisabledAt       *time.Time       `json:"disabled_at,omitempty"`
	RemainingSeconds int64            `json:"remaining_seconds"`
	Backups          []flowBackup     `json:"backups"`
	DirectFails      bool             `json:"direct_fails"`
	FixedNames       []fixedNameReach `json:"fixed_names"`
	MembersAffected  bool             `json:"members_affected"`
}

type requestEvent struct {
	RequestID string    `json:"request_id"`
	Time      time.Time `json:"time"`
	Model     string    `json:"model"`
	User      string    `json:"user,omitempty"`
	// UserName is the present name of the member. It is empty when no member has the ID any more.
	UserName       string             `json:"user_name,omitempty"`
	ServiceAccount *callerAccount     `json:"service_account,omitempty"`
	Client         string             `json:"client,omitempty"`
	Kind           string             `json:"kind"`
	Status         string             `json:"status"`
	Cost           map[string]float64 `json:"cost"`
	Pending        bool               `json:"pending"`
	CostEstimated  bool               `json:"cost_estimated,omitempty"`
	Unbilled       bool               `json:"unbilled"`
	// Charge is the verdict of memberCharge, empty when the cost is a known amount.
	// Pending and Unbilled say less and stay for older pages.
	Charge   string         `json:"charge,omitempty"`
	Cause    string         `json:"cause,omitempty"` // why a failed or refused request did not succeed
	Attempts []eventAttempt `json:"attempts"`
}

type eventAttempt struct {
	Name         string `json:"name"`
	Status       string `json:"status"`
	FailureClass string `json:"failure_class,omitempty"`
	HTTPStatus   int    `json:"http_status,omitempty"`
	LatencyMS    int64  `json:"latency_ms"`
}

func eventStatus(status string) string {
	switch status {
	case "ok", "succeeded":
		return "ok"
	case "error", "failed", "aborted":
		return "error"
	case "denied":
		return "denied"
	default:
		return "unknown"
	}
}

// Classify from the recorded attempt sequence, independently of current health.
func requestEventKind(row meter.Row, status string) string {
	if meter.IsProbe(row.Capability) && status != "ok" {
		return "probe"
	}
	if !strings.HasPrefix(row.Capability, "model:") {
		return ""
	}
	for i, a := range row.Attempts {
		if statsFailoverTo(row.Attempts, i, statsUpstreamID(a)) != "" {
			return "failover"
		}
	}
	// An earlier attempt keeps the final ledger status at error even when
	// the gateway rejects the next reservation on quota.
	if status == "denied" || status == "error" {
		if limitCause(rowCause(row)) {
			return "quota"
		}
	}
	switch status {
	case "ok":
		return ""
	case "denied":
		return "denied"
	default:
		return "failure"
	}
}

func (g *Gateway) handleRequestEvents(w http.ResponseWriter, r *http.Request) {
	now := g.router().nowTime().UTC()
	out := requestEvents{AsOf: now, Alerts: []requestAlert{}, Events: []requestEvent{}, GuardrailAlert: g.GuardrailAlert(r.Context())}
	// In-memory rows may arrive out of order. Bound the shortlist before
	// resolving account names or projecting attempts and costs.
	type match struct {
		row          meter.Row
		kind, status string
	}
	var latest []*match
	conns, routes := g.routingSnapshot()
	calls := newRecentCalls(routes, now)
	err := g.Ledger.VisitRequestEvents(r.Context(), calls.from, now, func(row meter.Row) {
		calls.add(row)
		if row.RequestID == "" || row.Status == "pending" {
			return
		}
		status := eventStatus(row.Status)
		kind := requestEventKind(row, status)
		if kind == "" {
			return
		}
		i := sort.Search(len(latest), func(i int) bool {
			other := latest[i].row
			return other.Time.Before(row.Time) || (other.Time.Equal(row.Time) && other.RequestID >= row.RequestID)
		})
		if len(latest) == maxRequestEvents {
			out.Truncated = true
			if i == maxRequestEvents {
				return
			}
			latest = latest[:maxRequestEvents-1]
		}
		latest = slices.Insert(latest, i, &match{row, kind, status})
	})
	if err != nil {
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read request events.")
		return
	}

	names := map[string]string{}
	for _, c := range conns {
		names[c.ID] = c.Name
	}
	for _, a := range g.flowAlerts(conns, routes, now, nil) {
		out.Alerts = append(out.Alerts, requestAlert{
			Connection: a.Connection, Name: a.Name, Model: a.Model, State: a.State, Reason: a.Reason,
			DisabledAt: a.DisabledAt, RemainingSeconds: a.RemainingSeconds, Backups: a.Backups,
			DirectFails: a.DirectFails, FixedNames: a.FixedNames, MembersAffected: a.MembersAffected,
		})
	}
	out.HealthVerdict = g.currentHealth(conns, routes, g.completeCalls(r.Context(), calls), now, len(out.Alerts))
	people := map[string]string{}
	if len(latest) > 0 {
		for _, p := range g.Access.People() {
			people[p.User] = p.Name
		}
	}
	accounts := g.callerAccounts(r.Context())
	for _, m := range latest {
		row := m.row
		cost := row.CostSummary()
		charge := memberCharge(row)
		unbilled := charge == chargeNotBilled
		event := requestEvent{
			RequestID: row.RequestID, Time: row.Time.UTC(), Model: row.RequestedModel,
			User: row.User, ServiceAccount: accounts(row.PrincipalKind, row.User), Client: row.Client,
			Kind: m.kind, Status: m.status,
			Unbilled: unbilled, Charge: charge, CostEstimated: row.CostEstimated && charge == "",
			Cost: cost.Cost, Pending: !unbilled && cost.PendingCostRows > 0, Attempts: []eventAttempt{},
		}
		if event.ServiceAccount == nil {
			event.UserName = people[row.User]
		}
		if m.status == "error" || m.status == "denied" {
			event.Cause = rowCause(row)
		}
		if event.Model == "" && strings.HasPrefix(row.Capability, "model:") {
			event.Model = strings.TrimPrefix(row.Capability, "model:")
		}
		for _, a := range row.Attempts {
			name := names[a.ConnectionID]
			if name == "" {
				name = a.SupplierName
			}
			event.Attempts = append(event.Attempts, eventAttempt{name, eventStatus(a.Status), a.FailureClass, a.HTTPStatus, a.LatencyMS})
		}
		out.Events = append(out.Events, event)
	}
	writeJSON(w, http.StatusOK, out)
}
