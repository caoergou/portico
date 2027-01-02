package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func (g *Gateway) serviceAccountAdmin(next http.HandlerFunc) http.HandlerFunc {
	check := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		g.auditActor(w, r)
		if hasKeyHeader(r) {
			_, err := g.Access.RevalidateRequest(r)
			if errors.Is(err, access.ErrUnauthenticated) {
				_, _, err = g.sessionPrincipal(r)
			}
			if err == nil {
				err = access.ErrNotEntitled
			}
			writeErr(w, err)
			return
		}
		check(w, r)
	}
}

// callerAccount says which service account an ID in an answer to an administrator
// belongs to now. The zero value means that the names could not be read.
type callerAccount struct {
	Name    string `json:"name,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

// serviceAccountNames has the present names by ID. It is nil when they cannot be read.
func (g *Gateway) serviceAccountNames(ctx context.Context) map[string]string {
	accounts, err := g.Access.ServiceAccounts(ctx)
	if err != nil {
		return nil
	}
	names := make(map[string]string, len(accounts))
	for _, a := range accounts {
		names[a.ID] = a.Name
	}
	return names
}

// callerAccounts names the service accounts of one answer; for a person it returns
// nil. The names are read once, when the first is asked for: after the records, so
// that an account of a record that was just written is not taken for a deleted one.
func (g *Gateway) callerAccounts(ctx context.Context) func(kind *string, id string) *callerAccount {
	read := sync.OnceValue(func() map[string]string { return g.serviceAccountNames(ctx) })
	return func(kind *string, id string) *callerAccount {
		if usagePrincipalKind(kind, id) != access.PrincipalKindService {
			return nil
		}
		names := read()
		if names == nil {
			return &callerAccount{}
		}
		name, ok := names[id]
		return &callerAccount{Name: name, Deleted: !ok}
	}
}

type serviceAccountReview struct {
	MonthStart    time.Time          `json:"month_start"`
	MonthEnd      time.Time          `json:"month_end"`
	LastRequestAt time.Time          `json:"last_request_at,omitzero"`
	LastRefusal   *lastRefusal       `json:"last_refusal,omitempty"` // for a known or unverifiable limit refusal
	Calls         int                `json:"calls"`
	Spent         map[string]float64 `json:"spent"`
	UnknownCosts  int                `json:"unknown_costs"`
	Limits        []memberLimitRow   `json:"limits"`
	LimitState    string             `json:"limit_state"`
	BillingGroup  *namedID           `json:"billing_group,omitempty"`
}

// Review is optional so that a ledger outage never presents zero usage or
// prevents emergency disablement. Last request spans all retained history.
func (g *Gateway) serviceAccountReviews(ctx context.Context, accounts []access.ServiceAccount) map[string]*serviceAccountReview {
	if len(accounts) == 0 || g.Ledger == nil || !g.Ledger.HasStore() || g.Ledger.WriteError() != nil {
		return nil
	}
	ids := make([]string, len(accounts))
	people := make([]access.Person, len(accounts))
	for i, a := range accounts {
		ids[i] = a.ID
		people[i] = access.Person{User: a.ID, Groups: a.Groups}
	}
	last, err := g.Ledger.LastRequests(ctx, ids)
	if err != nil {
		return nil
	}
	now := g.router().nowTime()
	month := g.spendMonthAt(ctx, now)
	months, err := g.principalMonths(ctx, people, month, now, access.PrincipalKindService)
	if err != nil {
		return nil
	}
	names := sync.OnceValue(func() map[string]string {
		out := map[string]string{}
		groups, _ := g.Access.ListGroupSharedPools(ctx)
		for _, group := range groups {
			out[group.GroupID] = strings.TrimSpace(group.Name)
		}
		return out
	})
	out := make(map[string]*serviceAccountReview, len(accounts))
	for _, a := range accounts {
		m := months[a.ID]
		review := &serviceAccountReview{
			MonthStart: month.From, MonthEnd: month.To, LastRequestAt: last[a.ID].Time, LastRefusal: refusedByLimit(last[a.ID]),
			Calls: m.spend.Calls, Spent: m.spend.Spent.Cost(), UnknownCosts: m.unknown,
			Limits: nonNil(m.limits.rows), LimitState: m.limits.state,
		}
		if id := a.BillingGroupID; id != "" {
			review.BillingGroup = &namedID{ID: id, Name: firstNonEmptyStr(names()[id], id)}
		}
		out[a.ID] = review
	}
	return out
}

func (g *Gateway) handleServiceAccounts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	accounts, err := g.Access.ServiceAccounts(r.Context())
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	pending, err := g.Access.ServiceOwnerReviews(r.Context(), true)
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	owners := make(map[string]access.ServiceOwnerPending, len(pending))
	for _, a := range pending {
		owners[a.ID] = a
	}
	type view struct {
		access.ServiceAccount
		NeedsDelegation bool                  `json:"needs_delegation,omitempty"`
		OwnerUnknown    bool                  `json:"owner_unknown,omitempty"`
		NeedsOwner      bool                  `json:"needs_owner,omitempty"`
		Review          *serviceAccountReview `json:"review,omitempty"`
	}
	reviews := g.serviceAccountReviews(r.Context(), accounts)
	views := make([]view, len(accounts))
	for i, a := range accounts {
		owner, needsOwner := owners[a.ID]
		views[i] = view{ServiceAccount: a, NeedsOwner: needsOwner && !a.Disabled, OwnerUnknown: owner.OwnerUnknown,
			NeedsDelegation: owner.NeedsDelegation, Review: reviews[a.ID]}
	}
	// Keep the emergency controls available when only the queue is unreadable.
	// An empty array means there is nothing to approve. Null means unknown.
	requests, err := g.Access.ServiceAccountRequests(r.Context(), "")
	if err != nil {
		requests = nil
	} else {
		requests = nonNil(requests)
	}
	writeJSON(w, http.StatusOK, map[string]any{"service_accounts": views, "requests": requests})
}

func (g *Gateway) handleServiceAccountWrite(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var in access.ServiceAccountChange
		if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), &in); err != nil || in.Revision == nil {
			writeServiceAccountError(w, access.ErrInvalidServiceAccount)
			return
		}
		ctx, id := r.Context(), r.PathValue("id")
		ev := g.serviceAudit(w, r)
		var body any
		var err error
		status := http.StatusOK
		switch action {
		case "create", "update":
			body, err = g.Access.SaveServiceAccount(ctx, id, in, ev)
			if action == "create" {
				status = http.StatusCreated
			}
		case "disable", "enable":
			body, err = g.Access.SetServiceAccountDisabled(ctx, id, in.Revision, action == "disable", ev)
		case "issue":
			if g.demoKeysFull(w, r) {
				return
			}
			var key access.ServiceKey
			var plain string
			var rev uint64
			rev, key, plain, err = g.Access.IssueServiceKey(ctx, id, in, ev)
			body = map[string]any{"key": plain, "meta": key, "revision": rev}
			status = http.StatusCreated
		case "revoke":
			var rev uint64
			rev, err = g.Access.RevokeServiceKey(ctx, id, r.PathValue("key"), in.Revision, ev)
			body = map[string]uint64{"revision": rev}
		}
		if err != nil {
			writeServiceAccountError(w, err)
			return
		}
		writeJSON(w, status, body)
	}
}

func writeServiceAccountError(w http.ResponseWriter, err error) {
	status, typ, message := http.StatusServiceUnavailable, "store_unavailable", "Service account storage is unavailable."
	switch {
	case errors.Is(err, access.ErrInvalidServiceAccount):
		status, typ, message = http.StatusBadRequest, "invalid_request", "Invalid service account fields or missing revision."
	case errors.Is(err, access.ErrServiceRevision):
		status, typ, message = http.StatusConflict, "conflict", "The service account revision is stale."
	case errors.Is(err, access.ErrNotFound):
		status, typ, message = http.StatusNotFound, "not_found", "Service account or key not found."
	}
	writeJSON(w, status, map[string]any{"error": map[string]string{"type": typ, "message": message}})
}
