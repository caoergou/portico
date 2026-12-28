package access

import (
	"context"
	"database/sql"
	"errors"
)

var ErrSubscriptionDraftName = errors.New("subscription draft conflicts with an existing funding path")

// Even a disabled subscription reserves its public name against automatic
// metered fallback. A new draft may add another account to a subscription,
// but must not reserve an API name or demote a fixed name's paid backup.
// The routing transaction also checks every account's revision, including
// accounts on another replica that the writer has never seen.
func checkSubscriptionDrafts(ctx context.Context, tx *sql.Tx, channels []ChannelRecord) error {
	slots, err := readModelSlots(ctx, tx)
	if err != nil {
		return err
	}
	occupied := map[string]bool{}
	plans := map[string]bool{}
	for _, c := range channels {
		if c.ArchivedAt != nil || c.PrepareSubscription {
			continue
		}
		for _, d := range c.Deployments {
			if d.ArchivedAt != nil {
				continue
			}
			if c.BillingMode == billingSubscription {
				plans[d.PublicModel] = true
			} else {
				occupied[d.PublicModel] = true
			}
		}
	}
	for _, slot := range slots {
		occupied[slot.Name] = true
		// Only the earlier entries can demote a subsequent paid route.
		chain := append([]string{slot.PrimaryModel}, slot.FallbackModels...)
		for _, name := range chain[:len(chain)-1] {
			if !plans[name] {
				occupied[name] = true
			}
		}
	}
	for _, c := range channels {
		if !c.PrepareSubscription {
			continue
		}
		for _, d := range c.Deployments {
			if occupied[d.PublicModel] {
				return ErrSubscriptionDraftName
			}
		}
	}
	return nil
}
