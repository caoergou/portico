package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
)

type presetConnection struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Approval int64  `json:"approval"`
}

type presetImpact struct {
	Connections []presetConnection `json:"connections"`
	Preview     string             `json:"preview"`
}

// Include outstanding approvals even if their pinned package is missing
// or disabled. The administrator can still see which approvals to withdraw.
func (g *Gateway) presetImpacts(ctx context.Context, s extensionSettings) (map[string]*presetImpact, error) {
	result := make(map[string]*presetImpact)
	for id, i := range s.Installed {
		if i.Permission == extension.Inference {
			result[id] = &presetImpact{Connections: []presetConnection{}}
		}
	}
	if len(result) == 0 {
		return result, nil
	}
	repo := g.configRepo()
	records, err := repo.ListChannels(ctx)
	if err != nil {
		return nil, err
	}
	for _, record := range records {
		c := persistedConnection(record, laterValues{})
		if !c.onSubscription() {
			continue
		}
		grant, err := access.ReadSubscriptionConsent(ctx, repo, c.ID, c.subscriptionPlan())
		if err != nil {
			return nil, err
		}
		if !grant.Active() || grant.Plugin == nil {
			continue
		}
		if d := result[grant.Plugin.ID]; d != nil {
			d.Connections = append(d.Connections, presetConnection{ID: c.ID, Name: c.Name, Approval: grant.Revision})
		}
	}
	for id, d := range result {
		slices.SortFunc(d.Connections, func(a, b presetConnection) int { return strings.Compare(a.ID, b.ID) })
		data, err := json.Marshal(struct {
			Activation  int64
			ID          string
			Connections []presetConnection
		}{s.Installed[id].Activation, id, d.Connections})
		if err != nil {
			return nil, err
		}
		d.Preview = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return result, nil
}

func (g *Gateway) changeExtension(ctx context.Context, in extensionChange, catalog extension.Catalog, actor auditActorContext) (int64, error) {
	repo := g.configRepo()
	stamp, err := repo.ConfigRevisionWatermark(ctx)
	if err != nil {
		return 0, err
	}
	var s extensionSettings
	cur, err := repo.ReadSetting(ctx, "gateway", extensionSetting, &s)
	if err != nil || cur > 0 && s.Installed == nil {
		return 0, errLedgerUnavailable
	}
	if cur != *in.Revision {
		return 0, access.ErrQuotaSettingsConflict
	}
	if s.Installed[in.Plugin].Permission == extension.Inference {
		impacts, err := g.presetImpacts(ctx, s)
		if err != nil {
			return 0, err
		}
		d := impacts[in.Plugin]
		if d == nil || d.Preview != in.Preview || in.Action == "remove" && len(d.Connections) > 0 {
			return 0, access.ErrQuotaSettingsConflict
		}
	}
	var changes access.AuditChanges
	if err := in.apply(&s, catalog, &changes); err != nil {
		return 0, err
	}
	ev := routeAudit(actor, "extension."+in.Action, "gateway", extensionSetting, in.Plugin, "", changes)
	return access.CommitReviewedSetting(ctx, repo, stamp, cur, s, ev)
}
