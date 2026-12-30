package gateway

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/caoergou/tollarch/internal/access"
)

func (g *Gateway) handleSubscriptionControls(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	if g.PublicDemo != nil {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			writeJSON(w, 200, map[string]any{"controls": []any{}, "revision": 0})
		} else {
			writeErr(w, access.ErrNotEntitled)
		}
		return
	}
	ctx := r.Context()
	repo := g.configRepo()
	if repo == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	stamp, err := repo.ConfigRevisionWatermark(ctx)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	stops, rev, err := g.readSubscriptionStops(ctx)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	rows, err := g.subscriptionControls(ctx, stops, stamp)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		writeJSON(w, 200, map[string]any{"controls": rows, "revision": rev})
		return
	}
	var in subscriptionSwitch
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<20), &in); err != nil || in.Revision == nil || in.Paused == nil || in.Preview == "" {
		writeErr(w, errBadRequest)
		return
	}
	for _, c := range rows {
		if in.Kind != c.Kind || in.ID != c.ID {
			continue
		}
		if *in.Revision != rev || in.Preview != c.Preview || *in.Paused == c.Paused || c.Paused && !c.CanResume {
			break
		}
		var changes access.AuditChanges
		changes.Add(c.ID, c.Kind+"_paused", strconv.FormatBool(c.Paused), strconv.FormatBool(!c.Paused))
		action := "subscription.pause"
		if c.Paused {
			action = "subscription.resume"
		}
		ev := routeAudit(g.auditActor(w, r), action, "gateway", subscriptionControlSetting, c.ID, c.Kind, changes)
		next, err := access.CommitReviewedSetting(ctx, repo, stamp, rev, stops.changed(c), ev)
		if err != nil && !errors.Is(err, access.ErrQuotaSettingsConflict) {
			err = errLedgerUnavailable
		}
		writeExtensionResult(w, next, err)
		return
	}
	writeErr(w, access.ErrQuotaSettingsConflict)
}
