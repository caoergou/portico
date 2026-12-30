package gateway

import (
	"context"
	"slices"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/pricing"
)

// Removal clears portal grants. Keep inherited groups in the comparison
// without restoring any retired model's permissions.
func (g *Gateway) previousSlotGroups(ctx context.Context, current slotReviewTarget) (access.SlotGrants, error) {
	if len(current.Routes) > 0 {
		return access.SlotGrants{Groups: current.Groups}, nil
	}
	prior, err := g.Access.RetiredSlotGrants(ctx, current.Model)
	if err != nil {
		return prior, err
	}
	prior.Groups = append(slices.Clone(current.Groups), prior.Groups...)
	slices.Sort(prior.Groups)
	prior.Groups = slices.Compact(prior.Groups)
	return prior, nil
}

func (g *Gateway) reviewSlotPolicy(ctx context.Context, r *slotReview, current slotReviewTarget, prior access.SlotGrants, proposed slotReviewTarget, compareGrants bool, earlier []string) error {
	old, newCap := "model:managed/"+current.Model, "model:managed/"+proposed.Model
	if compareGrants && old != newCap {
		same, err := g.Access.SamePersonalGrants(ctx, old, newCap, prior)
		if err != nil {
			return err
		}
		same = same && slices.Equal(prior.Groups, proposed.Groups)
		if same {
			// Earlier replacements have already passed the same comparison,
			// or the review is already blocked. Use their live grants.
			same, err = g.Access.SameSlotKeyAccess(ctx, r.Name, old, newCap, earlier)
			if err != nil {
				return err
			}
		}
		if !same {
			r.check("access", "incompatible")
		}
	}
	// Runtime still enforces each personal key, grant and budget. Also
	// prevent a change in the primary or standby from evading a group quota.
	for _, group := range prior.Groups {
		if !g.Access.KeepsDailyQuotas(&access.Principal{Groups: []string{group}}, old, newCap) {
			r.block("billing")
		}
	}
	if !current.Exempt && proposed.Exempt {
		r.block("billing")
	}
	return nil
}

// A subscription approval names exact slot revisions. It cannot move with
// a replacement, even when the same subscription serves the public name.
// Only routes eligible at the new revision may prove a replacement safe.
func excludedSlotRoutes(ctx context.Context, repo access.ConfigRepository, next modelSlot, rows []Channel) (map[string]bool, error) {
	alias, err := access.ReadSpendingBoundary(ctx, repo, next.Name)
	if err != nil {
		return nil, err
	}
	excluded := map[string]bool{}
	for _, name := range slotTargets(next) {
		direct, err := access.ReadSpendingBoundary(ctx, repo, name)
		if err != nil {
			return nil, err
		}
		earlier := priorTargets(next, name)
		for _, c := range rows {
			if c.PublicModel != name {
				continue
			}
			if c.billingPolicy.Mode == pricing.BillingSubscriptionQuota || restrictedEndpoint(c) ||
				meteredStandby(rows, c, earlier) ||
				meteredRoute(c) && (!permitsPaid(direct, c, 0) || !permitsPaid(alias, c, next.Revision+1)) {
				excluded[c.ID] = true
			}
		}
	}
	return excluded, nil
}
