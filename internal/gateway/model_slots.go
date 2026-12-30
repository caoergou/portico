package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

type modelSlot = access.ModelSlot

type modelSlotState struct {
	// Slot edits only need mu. Both channel publication paths also take
	// mu after channels.mu, keeping channel names stable during slot writes.
	mu       sync.Mutex
	rows     atomic.Pointer[[]modelSlot]
	activity map[string]slotActivity
	plain    map[string]string
}

func (g *Gateway) slotList() []modelSlot {
	if rows := g.slots.rows.Load(); rows != nil {
		return slices.Clone(*rows)
	}
	return []modelSlot{}
}

func slotIndex(rows []modelSlot, name string) (int, bool) {
	return slices.BinarySearchFunc(rows, name, func(row modelSlot, key string) int {
		return strings.Compare(row.Name, key)
	})
}

func (g *Gateway) lookupSlot(name string) (modelSlot, bool) {
	if rows := g.slots.rows.Load(); rows != nil {
		if i, found := slotIndex(*rows, name); found {
			return (*rows)[i], true
		}
	}
	return modelSlot{}, false
}

var errSlotBindingChanged = routeChangedError{"binding changed"}

// A sibling replica can change a binding before the next revision poll.
// Refresh the routes and their prices together before selecting candidates.
// Authorization and all subsequent checks still run on the selected target.
func (g *Gateway) requestCandidates(r *http.Request, asked string, pp ProviderPrefs, pin string, show bool) ([]candidate, error) {
	if cached, ok := g.lookupSlot(asked); ok && access.SharedByReplicas(g.configRepo()) {
		err := g.Access.CheckSlotRevision(r.Context(), asked, cached.Revision)
		stop := false
		if errors.Is(err, access.ErrSlotConflict) {
			before := g.channels.snapshot()
			if err = g.LoadChannels(); err == nil {
				next, exists := g.lookupSlot(asked)
				stop = !exists
				if exists {
					// A client that arrived under the former approval must
					// explicitly retry when the funding boundary changes.
					models := append(slotTargets(cached), slotTargets(next)...)
					stop = hasSubscriptionTarget(before, models) || hasSubscriptionTarget(g.channels.snapshot(), models)
					if !stop {
						var boundary access.SpendingBoundary
						boundary, err = access.ReadSpendingBoundary(r.Context(), g.configRepo(), asked)
						stop = boundary.Owner != ""
					}
				}
			}
		}
		if _, found := g.lookupSlot(asked); err != nil || stop || !found {
			cause := error(errSlotBindingChanged)
			if err != nil {
				cause = errLedgerUnavailable
			} else if found && pin != "" {
				// A removed pin cannot recover on retry. Use the normal
				// pin checks on the refreshed binding for the refusal only.
				// Even a valid pin cannot cross the funding boundary.
				_, pinErr := g.candidatesForVisibility(principalFrom(r.Context()), asked, pp, pin, show)
				if errors.Is(pinErr, errInvalidSessionPin) {
					return nil, pinErr
				}
			}
			return nil, &channelRejection{publicModel: cached.PrimaryModel, requestedModel: asked, slotRevision: cached.Revision, cause: cause}
		}
	}
	return g.candidatesForVisibility(principalFrom(r.Context()), asked, pp, pin, show)
}

// The first intent lost a race with a binding change. No provider has been
// called. Leave a durable refusal at the chosen revision before advising the
// client to start a new request, which will repeat all checks.
func (g *Gateway) rejectSlotConflict(ctx context.Context, call *Call, err error, w http.ResponseWriter, fail func(http.ResponseWriter, error)) bool {
	if !errors.Is(err, access.ErrSlotConflict) || len(call.Attempts) != 0 {
		return false
	}
	g.releaseModelReservation(ctx, call)
	call.deny(errSlotBindingChanged)
	_ = g.recordDurableCall(ctx, call)
	fail(w, errSlotBindingChanged)
	return true
}

func validSlotName(name string) bool {
	first, second, qualified := strings.Cut(name, "/")
	return !strings.Contains(name, "..") && channelModel.MatchString(first) && (!qualified || first != "managed" && channelModel.MatchString(second))
}

func (g *Gateway) slotNameConflicts(name string, rows []Channel) []string {
	var conflicts []string
	if _, ok := g.Cfg.ModelAliases[name]; ok || g.resolveAlias(name) != name {
		conflicts = append(conflicts, "alias")
	}
	if g.staticModelNameConflict(name) || slices.ContainsFunc(g.Plugins(), func(m *manifest.Manifest) bool {
		return m.Kind == manifest.KindModel && slices.Contains(g.modelIDs(m), name)
	}) {
		conflicts = append(conflicts, "static")
	}
	if slices.ContainsFunc(rows, func(c Channel) bool { return c.PublicModel == name }) {
		conflicts = append(conflicts, "managed")
	}
	if slices.ContainsFunc(rows, func(c Channel) bool { return c.providerID+"/"+c.PublicModel == name }) {
		conflicts = append(conflicts, "qualified")
	}
	return conflicts
}

// Called before publishing the channel set. Never reinterpret a stored slot
// as a static model or an alias after configuration changes on restart.
func (g *Gateway) loadModelSlots(rows []Channel) error {
	repo := g.configRepo()
	if repo == nil {
		return nil
	}
	slots, err := repo.ModelSlots(context.Background())
	if err != nil {
		return err
	}
	notNested := func(name string) bool {
		_, found := slotIndex(slots, name)
		return !found
	}
	for _, slot := range slots {
		if !validSlotName(slot.Name) || !validSlotTargets(slot, notNested) || slot.Revision <= 0 || len(g.slotNameConflicts(slot.Name, rows)) > 0 {
			return fmt.Errorf("invalid or conflicting model slot %q", slot.Name)
		}
	}
	g.slots.rows.Store(&slots)
	return nil
}

// At startup only validate the stored names. A removed channel must not
// prevent the administrator from starting the gateway to repair the slot.
func validSlotTargets(slot modelSlot, allowed func(string) bool) bool {
	seen := make(map[string]bool, 1+len(slot.FallbackModels))
	for _, name := range append([]string{slot.PrimaryModel}, slot.FallbackModels...) {
		if !channelModel.MatchString(name) || seen[name] || !allowed(name) {
			return false
		}
		seen[name] = true
	}
	return true
}

func (g *Gateway) saveModelSlot(ctx context.Context, store access.ConfigRepository, slot modelSlot, actor auditActorContext) (modelSlot, []string, error) {
	return g.commitModelSlot(ctx, store, slot, actor, nil)
}

func (g *Gateway) commitModelSlot(ctx context.Context, store access.ConfigRepository, slot modelSlot, actor auditActorContext, observed *slotActivity) (modelSlot, []string, error) {
	g.slots.mu.Lock()
	defer g.slots.mu.Unlock()
	if observed != nil && g.slots.activity[slot.Name] != *observed {
		return modelSlot{}, nil, access.ErrSlotConflict
	}

	if slot.PrimaryModel != "" {
		// Renaming a channel must not make its old target name available
		// for a slot, which would turn an existing binding into a nested slot.
		for _, other := range g.slotList() {
			if other.Name != slot.Name && (other.PrimaryModel == slot.Name || slices.Contains(other.FallbackModels, slot.Name)) {
				return modelSlot{}, []string{"managed"}, access.ErrSlotConflict
			}
		}
		rows := g.channels.rows
		if conflicts := g.slotNameConflicts(slot.Name, rows); len(conflicts) > 0 {
			return modelSlot{}, conflicts, access.ErrSlotConflict
		}
		// Clients predating fallback configuration leave the list out.
		// Only an explicit empty list clears an existing chain.
		if slot.FallbackModels == nil {
			old, _ := g.lookupSlot(slot.Name)
			slot.FallbackModels = old.FallbackModels
		}
		if !validSlotTargets(slot, func(name string) bool {
			return slices.ContainsFunc(rows, func(c Channel) bool { return c.PublicModel == name })
		}) {
			return modelSlot{}, nil, errBadRequest
		}
		// No change keeps both the existing approval and rollback history.
		// Check the stored revision even for a reviewed save on a replica.
		old, found := g.lookupSlot(slot.Name)
		if found && old.Revision == slot.Revision && slices.Equal(slotTargets(old), slotTargets(slot)) {
			return old, nil, g.Access.CheckSlotRevision(ctx, slot.Name, old.Revision)
		}
	}
	saved, err := store.WriteModelSlot(ctx, slot, access.AuditEvent{
		Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID,
	})
	if err != nil {
		return modelSlot{}, nil, err
	}
	slots := g.slotList()
	i, found := slotIndex(slots, saved.Name)
	switch {
	case !found:
		slots = slices.Insert(slots, i, saved)
	case saved.PrimaryModel == "":
		slots = slices.Delete(slots, i, i+1)
		if g.slots.activity[saved.Name].pending == 0 {
			delete(g.slots.activity, saved.Name)
		}
	default:
		slots[i] = saved
	}
	g.slots.rows.Store(&slots)
	return saved, nil, nil
}

func (g *Gateway) handleAdminSlots(w http.ResponseWriter, r *http.Request) {
	store := g.configRepo()
	if store == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		type binding struct {
			Primary string   `json:"primary_model"`
			Chain   []string `json:"fallback_models"`
		}
		type reviewableSlot struct {
			Previous *binding `json:"previous,omitempty"`
			modelSlot
			ReviewSupported bool `json:"review_supported"`
		}
		current := g.slotList()
		history, err := g.Access.PreviousSlotBindings(r.Context(), current)
		if err != nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		slots := []reviewableSlot{}
		for _, slot := range current {
			item := reviewableSlot{modelSlot: slot, ReviewSupported: true}
			if prev, ok := history[slot.Name]; ok {
				item.Previous = &binding{prev.PrimaryModel, append([]string{}, prev.FallbackModels...)}
			}
			slots = append(slots, item)
		}
		// Only the administrative editor needs this hint. An approval
		// includes the exact fixed name and its revision, including backups.
		var names []string
		for _, c := range g.channels.snapshot() {
			if c.billingPolicy.Mode == pricing.BillingSubscriptionQuota {
				names = append(names, c.PublicModel)
			}
		}
		slices.Sort(names)
		out := map[string]any{"slots": slots}
		if len(names) != 0 {
			out["subscription_models"] = slices.Compact(names)
		}
		writeJSON(w, http.StatusOK, out)
		return
	}
	var in struct {
		Name               string         `json:"name"`
		PrimaryModel       string         `json:"primary_model"`
		FallbackModels     []string       `json:"fallback_models"`
		Revision           *int64         `json:"revision"`
		ReviewToken        sent[string]   `json:"review_token"`
		AcknowledgedChecks sent[[]string] `json:"acknowledged_checks"`
		Rollback           bool           `json:"rollback"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 4<<10), &in); err != nil {
		var maxErr *http.MaxBytesError
		if !errors.As(err, &maxErr) {
			err = errBadRequest
		}
		writeErr(w, err)
		return
	}
	preview := r.Method == http.MethodPost
	deleting := r.Method == http.MethodDelete
	// Direct edits remain revision-checked. A malformed confirmation
	// or a rollback must never silently become a direct edit.
	confirming := in.ReviewToken.present
	if !validSlotName(in.Name) || in.Revision == nil || *in.Revision < 0 || deleting != (in.PrimaryModel == "") ||
		deleting && (in.FallbackModels != nil || in.Rollback || confirming) ||
		confirming && (preview || in.ReviewToken.value == "") ||
		in.AcknowledgedChecks.present && (!confirming || in.AcknowledgedChecks.value == nil) ||
		in.Rollback && !preview && !confirming ||
		*in.Revision == 0 && (preview || confirming) {
		writeErr(w, errBadRequest)
		return
	}
	slot := modelSlot{Name: in.Name, PrimaryModel: in.PrimaryModel, FallbackModels: in.FallbackModels, Revision: *in.Revision}
	var observed *slotActivity
	if !deleting && slot.Revision > 0 {
		old, ok := g.lookupSlot(slot.Name)
		if !ok || old.Revision != slot.Revision {
			writeActionableError(w, http.StatusConflict, "conflict", "conflict", false, access.ErrSlotConflict)
			return
		}
		if slot.FallbackModels == nil {
			slot.FallbackModels = old.FallbackModels
		}
		if preview || confirming {
			review, err := g.reviewSlot(r.Context(), store, old, slot, in.Rollback)
			switch {
			case errors.Is(err, errBadRequest):
				writeErr(w, err)
				return
			case errors.Is(err, access.ErrSlotConflict):
				writeActionableError(w, http.StatusConflict, "conflict", "conflict", false, access.ErrSlotConflict)
				return
			case err != nil:
				writeErr(w, errLedgerUnavailable)
				return
			case preview:
				writeJSON(w, http.StatusOK, review)
				return
			}
			if !review.confirms(in.ReviewToken.value, in.AcknowledgedChecks.value) {
				writeActionableError(w, http.StatusConflict, "conflict", "conflict", false, access.ErrSlotConflict)
				return
			}
			slot.ReviewSequence = &review.sequence
			slot.ReviewUsage = &review.usage
			observed = &review.activity
		}
	}
	saved, conflicts, err := g.commitModelSlot(r.Context(), store, slot, g.auditActor(w, r), observed)
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, saved)
	case len(conflicts) > 0:
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{
			"type": "conflict", "code": "slot_name_conflict", "conflicts": conflicts,
			"message":    "Choose a different slot name. This name is already in use.",
			"request_id": w.Header().Get("X-Tollarch-Request-Id"),
		}})
	case errors.Is(err, access.ErrSlotConflict):
		writeActionableError(w, http.StatusConflict, "conflict", "conflict", false, err)
	case errors.Is(err, errBadRequest):
		writeErr(w, err)
	default:
		writeErr(w, errLedgerUnavailable)
	}
}
