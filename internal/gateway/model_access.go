package gateway

import (
	"context"
	"errors"
	"mime"
	"net/http"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/subscription"
)

type modelGroupSelection struct {
	Groups   []string `json:"groups"`
	Revision *uint64  `json:"revision"`
}

func (g *Gateway) handleModelAccess(w http.ResponseWriter, r *http.Request) {
	var selection *modelGroupSelection
	if r.Method == http.MethodPut {
		if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
			writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"message": "Send the group selection as application/json."}})
			return
		}
		selection = &modelGroupSelection{}
		if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 32<<10), selection); err != nil || selection.Groups == nil || selection.Revision == nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": map[string]string{"message": "Specify groups and the current revision."}})
			return
		}
	}
	name := r.PathValue("model")
	var event access.AuditEvent
	if selection != nil {
		actor := g.auditActor(w, r)
		event = access.AuditEvent{RequestID: actor.requestID, Actor: actor.actor, AuthMethod: actor.authMethod, CreatedAt: actor.eventTime()}
	}
	stopGroups, err := g.subscriptionStopGroups(r.Context(), name)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	policy, err := g.modelGroupPolicy(name, selection, event)
	if err != nil {
		status, message := http.StatusInternalServerError, "Could not save group permissions."
		switch {
		case errors.Is(err, channelNotFound):
			status, message = http.StatusNotFound, "Unknown managed model."
		case errors.Is(err, access.ErrGroupPolicyConflict):
			status, message = http.StatusConflict, err.Error()
		case errors.Is(err, access.ErrUnknownGroup):
			status, message = http.StatusBadRequest, err.Error()
		}
		writeJSON(w, status, map[string]any{"error": map[string]string{"message": message}})
		return
	}
	writeJSON(w, http.StatusOK, struct {
		access.ModelGroupPolicy
		Inherited  []string `json:"inherited_groups"`
		StopGroups []string `json:"subscription_stop_groups,omitempty"`
	}{policy, g.Access.InheritedGroups("model:managed/" + name), stopGroups})
}

// Pin channel membership only during the local policy operation. A slow client
// reading or sending HTTP data must not prevent other administrators from editing routes.
func (g *Gateway) modelGroupPolicy(name string, selection *modelGroupSelection, event access.AuditEvent) (access.ModelGroupPolicy, error) {
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	for _, channel := range g.channels.rows {
		if channel.PublicModel == name {
			capability := "model:managed/" + name
			if selection == nil {
				return g.Access.ModelGroups(capability), nil
			}
			return g.Access.SetModelGroupsWithAudit(capability, *selection.Revision, selection.Groups, event)
		}
	}
	return access.ModelGroupPolicy{}, channelNotFound
}

// Warn the operator before a group change affects a member-only supply.
// There is still only one group policy and no list of recipients to edit.
func (g *Gateway) subscriptionStopGroups(ctx context.Context, name string) ([]string, error) {
	seen := map[string]bool{}
	for _, ch := range g.channels.snapshot() {
		if !ch.Enabled || ch.PublicModel != name || ch.billingPolicy.Mode != pricing.BillingSubscriptionQuota || seen[ch.ConnectionID] {
			continue
		}

		consent, err := g.subscriptionConsent(ch.ConnectionID, ch.plan)
		if err != nil {
			return nil, err
		}
		if !consent.Active() {
			continue
		}
		target, ok := consent.Scope[ch.ID]
		if !ok || !sameSubscriptionTarget(target, ch) {
			continue
		}
		seen[ch.ConnectionID] = true
		a, reason := g.agreement(agreementScope(ch.ConnectionID, consent), ch.plan)
		if reason != "" || a.Use != subscription.MemberAPI || a.Reference() != consent.AgreementRef {
			continue
		}
		accounts, err := g.Access.ServiceAccounts(ctx)
		if err != nil {
			return nil, err
		}
		var groups []string
		for _, sa := range accounts {
			if !sa.Disabled {
				groups = append(groups, sa.Groups...)
			}
		}
		return normalizeConnectionGroups(groups), nil
	}
	return nil, nil
}
