package gateway

import (
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
)

// groupModelsChange names models as groupAccess.Models does.
type groupModelsChange struct {
	WebSearch *bool    `json:"web_search,omitempty"`
	Revision  string   `json:"revision"`
	Add       []string `json:"add"`
	Remove    []string `json:"remove"`
}

// handleGroupModels changes which models of connected providers a group may use, all or nothing.
func (g *Gateway) handleGroupModels(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	refuse := func(status int, kind, message string) {
		writeJSON(w, status, map[string]any{"error": map[string]string{"type": kind, "message": message}})
	}
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		refuse(http.StatusUnsupportedMediaType, "invalid_request_error", "Send the change as application/json.")
		return
	}
	var in groupModelsChange
	err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<20), &in)
	if err != nil || in.Revision == "" || len(in.Add)+len(in.Remove) == 0 && in.WebSearch == nil || slices.ContainsFunc(in.Add, func(id string) bool { return slices.Contains(in.Remove, id) }) {
		refuse(http.StatusBadRequest, "invalid_request_error", "Specify the revision of the group's access and the models to add or remove, each once.")
		return
	}
	group := r.PathValue("group")
	actor := g.auditActor(w, r)
	event := access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod, CreatedAt: actor.eventTime()}
	add, addErr := g.managedNames(in.Add)
	remove, removeErr := g.managedNames(in.Remove)
	var revision string
	if err = errors.Join(addErr, removeErr); err == nil {
		revision, err = g.Access.SetGroupAccessWithAudit(r.Context(), group, in.Revision, add, remove, in.WebSearch, event)
	}
	if err != nil {
		switch {
		case errors.Is(err, access.ErrGroupPolicyConflict):
			refuse(http.StatusConflict, "access_changed", "Access for this group changed. Read it again before saving.")
		case errors.Is(err, access.ErrUnknownGroup):
			refuse(http.StatusNotFound, "unknown_group", err.Error())
		case errors.Is(err, access.ErrAdminGroup):
			message := err.Error()
			if in.WebSearch != nil {
				message = localized(map[string]string{
					"en":    "You cannot change web search access for an administrator group.",
					"zh-CN": "无法在这里更改管理员组的联网搜索权限。",
				}, negotiateServerLocale(r.Header.Get("Accept-Language")))
			}
			refuse(http.StatusBadRequest, "admin_group", message)
		case errors.Is(err, access.ErrConfiguredModel):
			refuse(http.StatusBadRequest, "configured_model", err.Error())
		case errors.Is(err, access.ErrUnknownModel):
			refuse(http.StatusBadRequest, "unknown_model", err.Error())
		default:
			refuse(http.StatusInternalServerError, "internal_error", "Could not save the models of this group.")
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"revision": revision})
}

// managedNames turns "managed/<name>" into public names. The portal decides about no other models.
func (g *Gateway) managedNames(ids []string) ([]string, error) {
	_, configured := g.configuredModels()
	names := make([]string, len(ids))
	for i, id := range ids {
		name, ok := strings.CutPrefix(id, managedProvider+"/")
		if !ok && slices.ContainsFunc(configured, func(m configuredModel) bool { return m.PublicModel == id }) {
			return nil, fmt.Errorf("%w: %s", access.ErrConfiguredModel, id)
		}
		if !ok || name == "" {
			return nil, fmt.Errorf("%w: %s", access.ErrUnknownModel, id)
		}
		names[i] = name
	}
	return names, nil
}
