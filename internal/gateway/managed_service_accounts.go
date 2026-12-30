package gateway

import (
	"net/http"

	"github.com/caoergou/tollarch/internal/access"
)

// Members see only their applications and the keys they may manage. A previous
// approval is a receipt, never authority over the account after a transfer.
type serviceReceipt struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Status   string `json:"status"`
	Revision uint64 `json:"revision"`
}

func receiptOf(r access.ServiceAccountRequest) serviceReceipt {
	return serviceReceipt{ID: r.ID, Name: r.Name, Status: r.Status, Revision: r.Revision}
}

func (g *Gateway) handleManagedServices(w http.ResponseWriter, r *http.Request) {
	user := principalFrom(r.Context()).User
	accounts, err := g.Access.OwnedServiceAccounts(r.Context(), user)
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	type managed struct {
		ID       string              `json:"id"`
		Name     string              `json:"name"`
		Revision uint64              `json:"revision"`
		Disabled bool                `json:"disabled"`
		Keys     []access.ServiceKey `json:"keys"`
	}
	visible := make([]managed, len(accounts))
	for i, a := range accounts {
		visible[i] = managed{ID: a.ID, Name: a.Name, Revision: a.Revision, Disabled: a.Disabled, Keys: nonNil(a.Keys)}
	}
	// A history outage cannot take away the ability to revoke a key.
	var receipts []serviceReceipt
	if requests, err := g.Access.ServiceAccountRequests(r.Context(), user); err == nil {
		receipts = make([]serviceReceipt, len(requests))
		for i, req := range requests {
			receipts[i] = receiptOf(req)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"service_accounts": visible, "requests": receipts})
}

func (g *Gateway) serviceAudit(w http.ResponseWriter, r *http.Request) access.AuditEvent {
	actor := g.auditActor(w, r)
	return access.AuditEvent{Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID}
}

// Decode a different shape per operation. The applicant cannot choose grants,
// submit an owner, or change the account using a key-management request.
func serviceInput(w http.ResponseWriter, r *http.Request, body any) bool {
	w.Header().Set("Cache-Control", "no-store")
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), body); err != nil {
		writeServiceAccountError(w, access.ErrInvalidServiceAccount)
		return false
	}
	return true
}

func (g *Gateway) handleManagedServiceWrite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string  `json:"name"`
		Revision *uint64 `json:"revision"`
	}
	if !serviceInput(w, r, &in) {
		return
	}
	ctx, id, ev := r.Context(), r.PathValue("id"), g.serviceAudit(w, r)
	if in.Revision == nil {
		writeServiceAccountError(w, access.ErrInvalidServiceAccount)
		return
	}
	change := access.ServiceAccountChange{Revision: in.Revision, Name: in.Name}
	if id == "" {
		req, err := g.Access.RequestServiceAccount(ctx, change, ev)
		if err != nil {
			writeServiceAccountError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, receiptOf(req))
		return
	}
	if g.demoKeysFull(w, r) {
		return
	}
	rev, key, plain, err := g.Access.IssueOwnedServiceKey(ctx, id, change, ev)
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"key": plain, "meta": key, "revision": rev})
}

func (g *Gateway) handleManagedRevoke(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision *uint64 `json:"revision"`
	}
	if !serviceInput(w, r, &in) {
		return
	}
	if in.Revision == nil {
		writeServiceAccountError(w, access.ErrInvalidServiceAccount)
		return
	}
	rev, err := g.Access.RevokeOwnedServiceKey(r.Context(), r.PathValue("id"), r.PathValue("key"), in.Revision, g.serviceAudit(w, r))
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]uint64{"revision": rev})
}

func (g *Gateway) handleServiceDecision(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Revision *uint64  `json:"revision"`
			Groups   []string `json:"groups"`
		}
		if !serviceInput(w, r, &in) {
			return
		}
		if in.Revision == nil || !approve && in.Groups != nil {
			writeServiceAccountError(w, access.ErrInvalidServiceAccount)
			return
		}
		req, err := g.Access.DecideServiceAccountRequest(r.Context(), r.PathValue("id"), approve, access.ServiceAccountChange{Revision: in.Revision, Groups: in.Groups}, g.serviceAudit(w, r))
		if err != nil {
			writeServiceAccountError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, req)
	}
}

func (g *Gateway) handleServiceTransfer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Revision *uint64 `json:"revision"`
		Owner    string  `json:"owner"`
	}
	if !serviceInput(w, r, &in) {
		return
	}
	if in.Revision == nil {
		writeServiceAccountError(w, access.ErrInvalidServiceAccount)
		return
	}
	a, err := g.Access.TransferServiceAccount(r.Context(), r.PathValue("id"), access.ServiceAccountChange{Revision: in.Revision, Owner: in.Owner}, g.serviceAudit(w, r))
	if err != nil {
		writeServiceAccountError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, a)
}
