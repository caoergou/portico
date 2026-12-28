package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/caoergou/portico/internal/access"
)

type integrationTokenCtxKey struct{}

func integrationTokenFrom(ctx context.Context) *access.IntegrationToken {
	tok, _ := ctx.Value(integrationTokenCtxKey{}).(*access.IntegrationToken)
	return tok
}

type mgmtV1Route struct {
	Method string
	Path   string
}

// mgmtV1Routes lists every registered /api/v1/ route. Contract tests verify
// each entry appears in the merged OpenAPI 3.1 document.
var mgmtV1Routes = []mgmtV1Route{
	{Method: http.MethodGet, Path: "/api/v1/openapi.json"},
	{Method: http.MethodGet, Path: "/api/v1/integration-tokens"},
	{Method: http.MethodPost, Path: "/api/v1/integration-tokens"},
	{Method: http.MethodGet, Path: "/api/v1/integration-tokens/{id}"},
	{Method: http.MethodPost, Path: "/api/v1/integration-tokens/{id}/rotate"},
	{Method: http.MethodDelete, Path: "/api/v1/integration-tokens/{id}"},
	{Method: http.MethodGet, Path: "/api/v1/service-principals"},
	{Method: http.MethodPost, Path: "/api/v1/service-principals"},
	{Method: http.MethodGet, Path: "/api/v1/service-principals/{id}"},
	{Method: http.MethodPut, Path: "/api/v1/service-principals/{id}"},
	{Method: http.MethodPost, Path: "/api/v1/service-principals/{id}/disable"},
	{Method: http.MethodPost, Path: "/api/v1/service-principals/{id}/enable"},
	{Method: http.MethodGet, Path: "/api/v1/requests"},
	{Method: http.MethodGet, Path: "/api/v1/usage"},
}

func (g *Gateway) registerMgmtV1Routes(mux gatewayMux) {
	mux.HandleFunc("GET /api/v1/openapi.json", g.handleMgmtV1OpenAPI)

	mux.HandleFunc("GET /api/v1/integration-tokens", g.mgmtAdminOnly(g.handleListIntegrationTokens))
	mux.HandleFunc("POST /api/v1/integration-tokens", g.mgmtAdminOnly(g.handleCreateIntegrationToken))
	mux.HandleFunc("GET /api/v1/integration-tokens/{id}", g.mgmtAdminOnly(g.handleGetIntegrationToken))
	mux.HandleFunc("POST /api/v1/integration-tokens/{id}/rotate", g.mgmtAdminOnly(g.handleRotateIntegrationToken))
	mux.HandleFunc("DELETE /api/v1/integration-tokens/{id}", g.mgmtAdminOnly(g.handleRevokeIntegrationToken))

	readScopes := []string{"service-principals:read", "principals:read"}
	writeScopes := []string{"service-principals:write"}
	mux.HandleFunc("GET /api/v1/service-principals", g.mgmtScoped(readScopes, g.handleMgmtListServicePrincipals))
	mux.HandleFunc("POST /api/v1/service-principals", g.mgmtScoped(writeScopes, g.handleMgmtCreateServicePrincipal))
	mux.HandleFunc("GET /api/v1/service-principals/{id}", g.mgmtScoped(readScopes, g.handleMgmtGetServicePrincipal))
	mux.HandleFunc("PUT /api/v1/service-principals/{id}", g.mgmtScoped(writeScopes, g.handleMgmtUpdateServicePrincipal))
	mux.HandleFunc("POST /api/v1/service-principals/{id}/disable", g.mgmtScoped(writeScopes, g.handleMgmtSetServicePrincipalDisabled(true)))
	mux.HandleFunc("POST /api/v1/service-principals/{id}/enable", g.mgmtScoped(writeScopes, g.handleMgmtSetServicePrincipalDisabled(false)))

	mux.HandleFunc("GET /api/v1/requests", g.mgmtScoped([]string{"usage:read", "requests:read"}, g.handleMgmtListRequests))
	mux.HandleFunc("GET /api/v1/usage", g.mgmtScoped([]string{"usage:read"}, g.handleMgmtGetUsage))

	for _, m := range []string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		mux.HandleFunc(m+" /api/v1/", g.mgmtScoped(nil, func(w http.ResponseWriter, _ *http.Request) {
			writeMgmtV1Error(w, http.StatusNotFound, "not_found", "Management API endpoint not found.")
		}))
	}
}

func (g *Gateway) mgmtAdminOnly(next http.HandlerFunc) http.HandlerFunc {
	check := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		if hasKeyHeader(r) {
			raw := access.BearerKey(r)
			if access.HasIntegrationTokenPrefix(raw) {
				if _, err := g.Access.AuthenticateIntegrationToken(r.Context(), raw); err != nil {
					writeMgmtAuthError(w, err, "Invalid or expired integration token.")
					return
				}
				writeMgmtV1Error(w, http.StatusForbidden, "permission_error", "Administrator session required to manage integration tokens.")
				return
			}
			if _, err := g.Access.RevalidateRequest(r); err != nil {
				writeMgmtAuthError(w, err, "Authentication required.")
				return
			}
			writeMgmtV1Error(w, http.StatusForbidden, "permission_error", "Personal or service keys cannot access management API routes.")
			return
		}
		check(w, r)
	}
}

func (g *Gateway) mgmtScoped(requiredScopes []string, next http.HandlerFunc) http.HandlerFunc {
	check := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		ensureRequestID(w)
		if hasKeyHeader(r) {
			raw := access.BearerKey(r)
			if access.HasIntegrationTokenPrefix(raw) {
				tok, err := g.Access.AuthenticateIntegrationToken(r.Context(), raw)
				if err != nil {
					writeMgmtAuthError(w, err, "Invalid or expired integration token.")
					return
				}
				if len(requiredScopes) > 0 && !hasAnyIntegrationScope(tok, requiredScopes) {
					writeMgmtV1Error(w, http.StatusForbidden, "permission_error", "Integration token lacks required scope.")
					return
				}
				ctx := context.WithValue(r.Context(), integrationTokenCtxKey{}, tok)
				next(w, r.WithContext(ctx))
				return
			}
			if _, err := g.Access.RevalidateRequest(r); err != nil {
				writeMgmtAuthError(w, err, "Authentication required.")
				return
			}
			writeMgmtV1Error(w, http.StatusForbidden, "permission_error", "Personal or service keys cannot access management API routes.")
			return
		}
		check(w, r)
	}
}

func hasAnyIntegrationScope(tok *access.IntegrationToken, required []string) bool {
	for _, s := range required {
		if tok.HasScope(s) {
			return true
		}
	}
	return false
}

func integrationActor(id string) string { return "integration:" + id }

func (g *Gateway) mgmtAuditEvent(w http.ResponseWriter, r *http.Request) access.AuditEvent {
	if tok := integrationTokenFrom(r.Context()); tok != nil {
		ensureRequestID(w)
		return access.AuditEvent{
			Actor:      integrationActor(tok.ID),
			AuthMethod: "integration_token",
			RequestID:  strings.TrimSpace(w.Header().Get("X-Portico-Request-Id")),
		}
	}
	actor := g.auditActor(w, r)
	return access.AuditEvent{
		Actor:      actor.actor,
		AuthMethod: actor.authMethod,
		RequestID:  actor.requestID,
	}
}

func writeMgmtV1Error(w http.ResponseWriter, status int, code, message string) {
	ensureRequestID(w)
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"type":       code,
			"message":    message,
			"request_id": w.Header().Get("X-Portico-Request-Id"),
		},
	})
}

// writeMgmtAuthError refuses a caller. A credential that cannot be checked is not called invalid.
func writeMgmtAuthError(w http.ResponseWriter, err error, invalid string) {
	if errors.Is(err, access.ErrStoreUnreadable) {
		writeMgmtV1Error(w, http.StatusServiceUnavailable, "store_unavailable", "Saved credentials cannot be read at the moment. Try again shortly.")
		return
	}
	writeMgmtV1Error(w, http.StatusUnauthorized, "unauthenticated", invalid)
}

func writeMgmtTokenError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, access.ErrInvalidIntegrationToken):
		writeMgmtV1Error(w, http.StatusBadRequest, "invalid_request", "Invalid integration token parameters.")
	case errors.Is(err, access.ErrIntegrationRevision):
		writeMgmtV1Error(w, http.StatusConflict, "conflict", "The integration token revision is stale.")
	case errors.Is(err, access.ErrNotFound):
		writeMgmtV1Error(w, http.StatusNotFound, "not_found", "Integration token not found.")
	case errors.Is(err, access.ErrNoStore):
		writeMgmtV1Error(w, http.StatusServiceUnavailable, "store_unavailable", "Integration token storage is unavailable.")
	default:
		writeMgmtV1Error(w, http.StatusInternalServerError, "internal_error", "Failed to process integration token request.")
	}
}

func writeMgmtServicePrincipalError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, access.ErrInvalidServiceAccount):
		writeMgmtV1Error(w, http.StatusBadRequest, "invalid_request", "Invalid service principal fields or missing revision.")
	case errors.Is(err, access.ErrServiceRevision):
		writeMgmtV1Error(w, http.StatusConflict, "conflict", "The service principal revision is stale.")
	case errors.Is(err, access.ErrNotFound):
		writeMgmtV1Error(w, http.StatusNotFound, "not_found", "Service principal not found.")
	case errors.Is(err, access.ErrNoStore):
		writeMgmtV1Error(w, http.StatusServiceUnavailable, "store_unavailable", "Service principal storage is unavailable.")
	default:
		writeMgmtV1Error(w, http.StatusInternalServerError, "internal_error", "Failed to process service principal request.")
	}
}

func decodeOptionalJSON(r io.Reader, dst any) error {
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}

func (g *Gateway) handleListIntegrationTokens(w http.ResponseWriter, r *http.Request) {
	tokens, err := g.Access.ListIntegrationTokens(r.Context())
	if err != nil {
		writeMgmtTokenError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"integration_tokens": tokens})
}

func (g *Gateway) handleGetIntegrationToken(w http.ResponseWriter, r *http.Request) {
	tok, err := g.Access.GetIntegrationToken(r.Context(), r.PathValue("id"))
	if err != nil {
		writeMgmtTokenError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

func (g *Gateway) handleCreateIntegrationToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in access.CreateIntegrationTokenInput
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), &in); err != nil {
		writeMgmtTokenError(w, access.ErrInvalidIntegrationToken)
		return
	}
	ev := g.mgmtAuditEvent(w, r)
	tok, plain, err := g.Access.CreateIntegrationToken(r.Context(), in, ev)
	if err != nil {
		writeMgmtTokenError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"token":             plain,
		"integration_token": tok,
	})
}

func (g *Gateway) handleRotateIntegrationToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in struct {
		GraceSeconds     int     `json:"grace_seconds"`
		ExpectedRevision *uint64 `json:"expected_revision,omitempty"`
	}
	if err := decodeOptionalJSON(http.MaxBytesReader(w, r.Body, 4<<10), &in); err != nil {
		writeMgmtTokenError(w, access.ErrInvalidIntegrationToken)
		return
	}
	ev := g.mgmtAuditEvent(w, r)
	tok, plain, err := g.Access.RotateIntegrationTokenWithRevision(r.Context(), r.PathValue("id"), in.GraceSeconds, in.ExpectedRevision, ev)
	if err != nil {
		writeMgmtTokenError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"token":             plain,
		"integration_token": tok,
	})
}

func (g *Gateway) handleRevokeIntegrationToken(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ev := g.mgmtAuditEvent(w, r)
	tok, err := g.Access.RevokeIntegrationToken(r.Context(), r.PathValue("id"), ev)
	if err != nil {
		writeMgmtTokenError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tok)
}

func (g *Gateway) handleMgmtListServicePrincipals(w http.ResponseWriter, r *http.Request) {
	accounts, err := g.Access.ServiceAccounts(r.Context())
	if err != nil {
		writeMgmtServicePrincipalError(w, err)
		return
	}
	if tok := integrationTokenFrom(r.Context()); tok != nil && !tok.AllowsAllPrincipals() {
		filtered := make([]access.ServiceAccount, 0, len(accounts))
		for _, a := range accounts {
			if tok.AllowsPrincipal(a.ID) {
				filtered = append(filtered, a)
			}
		}
		accounts = filtered
	}
	writeJSON(w, http.StatusOK, map[string]any{"service_principals": accounts})
}

func (g *Gateway) handleMgmtGetServicePrincipal(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if tok := integrationTokenFrom(r.Context()); tok != nil && !tok.AllowsPrincipal(id) {
		writeMgmtV1Error(w, http.StatusNotFound, "not_found", "Service principal not found.")
		return
	}
	acct, err := g.Access.GetServiceAccount(r.Context(), id)
	if err != nil {
		writeMgmtServicePrincipalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, acct)
}

func (g *Gateway) handleMgmtCreateServicePrincipal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var in access.ServiceAccountChange
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), &in); err != nil {
		writeMgmtServicePrincipalError(w, access.ErrInvalidServiceAccount)
		return
	}
	ev := g.mgmtAuditEvent(w, r)
	if tok := integrationTokenFrom(r.Context()); tok != nil {
		if !tok.AllowsAllPrincipals() {
			writeMgmtV1Error(w, http.StatusForbidden, "permission_error", "Integration token cannot create service principals outside its grant.")
			return
		}
		acct, err := g.Access.CreateServiceAccountForIntegration(r.Context(), in, ev)
		if err != nil {
			writeMgmtServicePrincipalError(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, acct)
		return
	}
	zero := uint64(0)
	if in.Revision == nil {
		in.Revision = &zero
	}
	if in.Owner == "" {
		in.Owner = ev.Actor
	}
	acct, err := g.Access.SaveServiceAccount(r.Context(), "", in, ev)
	if err != nil {
		writeMgmtServicePrincipalError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, acct)
}

func (g *Gateway) handleMgmtUpdateServicePrincipal(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	if tok := integrationTokenFrom(r.Context()); tok != nil && !tok.AllowsPrincipal(id) {
		writeMgmtV1Error(w, http.StatusNotFound, "not_found", "Service principal not found.")
		return
	}
	var in access.ServiceAccountChange
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 16<<10), &in); err != nil || in.Revision == nil {
		writeMgmtServicePrincipalError(w, access.ErrInvalidServiceAccount)
		return
	}
	ev := g.mgmtAuditEvent(w, r)
	acct, err := g.Access.SaveServiceAccount(r.Context(), id, in, ev)
	if err != nil {
		writeMgmtServicePrincipalError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, acct)
}

func (g *Gateway) handleMgmtSetServicePrincipalDisabled(disabled bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		id := r.PathValue("id")
		if tok := integrationTokenFrom(r.Context()); tok != nil && !tok.AllowsPrincipal(id) {
			writeMgmtV1Error(w, http.StatusNotFound, "not_found", "Service principal not found.")
			return
		}
		var in struct {
			Revision *uint64 `json:"revision"`
		}
		if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 4<<10), &in); err != nil || in.Revision == nil {
			writeMgmtServicePrincipalError(w, access.ErrInvalidServiceAccount)
			return
		}
		ev := g.mgmtAuditEvent(w, r)
		acct, err := g.Access.SetServiceAccountDisabled(r.Context(), id, in.Revision, disabled, ev)
		if err != nil {
			writeMgmtServicePrincipalError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, acct)
	}
}
