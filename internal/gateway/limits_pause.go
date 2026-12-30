package gateway

import (
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota"
)

// storedLimit is one entry of a stored limits document. A paused document holds
// zero amounts, which refuse every request they apply to, and its first entry
// keeps the limits from before the pause. Versions that do not know this field
// ignore it and enforce the amounts.
type storedLimit struct {
	quota.Limit
	BeforePause *[]quota.Limit `json:"before_pause,omitempty"`
}

// quotaFromConfig marks the revision of a group document that follows the
// configuration file. The document itself holds a copy of the amounts, in the
// form that every version reads.
const quotaFromConfig = "group_from_config"

// limitsDoc is a limits document as it is enforced and as an administrator edits it.
type limitsDoc struct {
	enforced []quota.Limit
	// limits apply while spending is not paused. They are nil when spending was
	// blocked by an amount of zero without keeping them.
	limits     []quota.Limit
	paused     bool
	fromConfig bool
}

// newLimitsDoc is the document that a list of limits makes. An amount of zero
// in the limits of a member or a group is a pause that did not keep the limits.
func newLimitsDoc(kind string, limits []quota.Limit) limitsDoc {
	doc := limitsDoc{enforced: limits, limits: limits}
	if kind != quotaEveryone && slices.ContainsFunc(limits, isZeroLimit) {
		doc.limits, doc.paused = nil, true
	}
	return doc
}

func isZeroLimit(l quota.Limit) bool { return !l.Unlimited && l.Amount == 0 }

// pause refuses by zero amounts: one for every amount that was set, so that no
// other level or group becomes the wider answer, and a monthly one in any case.
// That one is in USD, which needs no exchange rate.
func (d limitsDoc) pause() limitsDoc {
	d.paused, d.enforced = true, nil
	for _, l := range append(slices.Clone(d.limits), quota.Limit{Period: quota.Monthly, Currency: "USD"}) {
		zero := quota.Limit{Period: l.Period, Currency: l.Currency}
		if !l.Unlimited && !slices.Contains(d.enforced, zero) {
			d.enforced = append(d.enforced, zero)
		}
	}
	return d
}

func (d limitsDoc) resume() (limitsDoc, error) {
	if d.limits == nil {
		return d, badRequestHint("The limits from before the pause are not known. Save the limits that should apply, then resume spending.")
	}
	d.paused, d.enforced = false, d.limits
	return d, nil
}

// save replaces the limits and never resumes spending.
func (d limitsDoc) save(kind string, limits []quota.Limit, rates map[string]float64) (limitsDoc, error) {
	if err := checkLimitRates(limits, rates); err != nil {
		return d, err
	}
	next := newLimitsDoc(kind, limits)
	if !d.paused {
		return next, nil
	}
	if next.paused {
		return d, badRequestHint("Spending is already paused. Send the limits that apply after it resumes, without an amount of 0.")
	}
	return next.pause(), nil
}

func (d limitsDoc) encode() []storedLimit {
	out := make([]storedLimit, len(d.enforced))
	for i, l := range d.enforced {
		out[i] = storedLimit{Limit: l}
	}
	if d.paused && d.limits != nil {
		out[0].BeforePause = &d.limits
	}
	return out
}

func (g *Gateway) readLimitsDoc(ctx context.Context, tx access.QuotaTx, kind, target string) (limitsDoc, int64, error) {
	var stored []storedLimit
	var revision int64
	if tx != nil {
		var err error
		if revision, err = tx.ReadSetting(ctx, kind, target, &stored); err != nil {
			return limitsDoc{}, 0, err
		}
	}
	limits := make([]quota.Limit, len(stored))
	for i, l := range stored {
		limits[i] = l.Limit
	}
	kept := len(stored) > 0 && stored[0].BeforePause != nil
	fromConfig := kind == quotaGroup && revision == 0
	if kind == quotaGroup && revision > 0 {
		var mark bool
		marked, err := tx.ReadSetting(ctx, quotaFromConfig, target, &mark)
		if err != nil {
			return limitsDoc{}, 0, err
		}
		fromConfig = marked == revision
	}
	var own []quota.Limit
	switch {
	case fromConfig:
		own = quota.LegacyMonthly(g.Cfg.Groups[target].Budget)
	case kept:
		own = nonNil(*stored[0].BeforePause)
	default:
		own = limits
	}
	doc := newLimitsDoc(kind, own)
	if doc.fromConfig = fromConfig; kept {
		doc.paused, doc.enforced = true, limits
	}
	return doc, revision, nil
}

func limitsAnswer(revision int64, doc limitsDoc) map[string]any {
	return map[string]any{"revision": revision, "limits": doc.limits, "paused": doc.paused}
}

// handleQuotaPause pauses or resumes spending and leaves the limits as they are.
func (g *Gateway) handleQuotaPause(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, target := r.Context(), r.PathValue("target")
		var in struct {
			Revision *int64 `json:"revision"`
			Paused   *bool  `json:"paused"`
		}
		if decodeChannelJSON(http.MaxBytesReader(w, r.Body, 1<<10), &in) != nil || in.Revision == nil || *in.Revision < 0 || in.Paused == nil {
			writeErr(w, errBadRequest)
			return
		}
		store := g.quotaRepo()
		if store == nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		pause, action := *in.Paused, "quota.spending.resume"
		if pause {
			action = "quota.spending.pause"
		}
		actor := g.auditActor(w, r)
		event := access.AuditEvent{Action: action, TargetKind: kind, TargetID: target,
			Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID, ChangedFields: []string{"spending_paused"},
			Changes: []access.AuditChange{{Field: "spending_paused", From: strconv.FormatBool(!pause), To: strconv.FormatBool(pause)}}}
		var doc limitsDoc
		var revision int64
		err := store.WithQuotaTx(ctx, func(tx access.QuotaTx) error {
			err := quotaTargetExists(ctx, tx, kind, target)
			if err != nil {
				return err
			}
			if doc, revision, err = g.readLimitsDoc(ctx, tx, kind, target); err != nil {
				return err
			}
			if revision != *in.Revision {
				return access.ErrQuotaSettingsConflict
			}
			if doc.paused == pause {
				return nil // nothing changes, so nothing is recorded
			}
			if pause {
				doc = doc.pause()
			} else if doc, err = doc.resume(); err != nil {
				return err
			}
			if revision, err = tx.WriteSetting(ctx, revision, doc.encode(), event); err != nil || !doc.fromConfig {
				return err
			}
			return tx.MarkSetting(ctx, quotaFromConfig, target, revision)
		})
		if err != nil {
			writeQuotaErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, limitsAnswer(revision, doc))
	}
}
