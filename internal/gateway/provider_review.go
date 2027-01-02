package gateway

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

const pendingProvider = "provider_change"

// onPlan reports an account that pays no price per token.
func (c Connection) onPlan() bool {
	mode := c.billingPolicy().Mode
	return mode == pricing.BillingSubscriptionQuota || mode == pricing.BillingFreePool
}

func (g *Gateway) providerReviews(now time.Time) ([]changeImpact, []string) {
	items := []changeImpact{}
	unchecked := []string{}
	g.channels.mu.RLock()
	defer g.channels.mu.RUnlock()
	for _, c := range g.channels.connections {
		s := c.SyncState
		if !c.AutoSync || s == nil {
			continue
		}
		if s.ListAddress != provider.CatalogURLForConnection(derefStr(c.ProviderID), c.BaseURL) {
			unchecked = append(unchecked, c.Name)
			continue
		}
		if s.LastError != "" || s.Unchecked {
			unchecked = append(unchecked, c.Name)
		}
		for _, p := range s.Changes {
			if p.Kind == "price" && c.onPlan() {
				continue
			}
			if p.Kind == "addition" && slices.ContainsFunc(c.Deployments, func(d Deployment) bool { return d.archivedAt == nil && d.UpstreamModel == p.Model }) {
				continue
			}
			item := changeImpact{providerChange: p, ID: p.id(c), Account: c.Name, connection: c.ID, Checked: s.LastSyncedAt, Deferred: p.Later != nil && now.Before(*p.Later)}
			if p.Kind == "addition" {
				if idx, ok := slices.BinarySearchFunc(s.Upstream, p.Model, func(e upstreamModelEntry, id string) int { return strings.Compare(e.ID, id) }); ok {
					entry := s.Upstream[idx]
					item.Context = entry.Context
					if entry.Modalities != nil {
						item.Inputs = entry.Modalities.Input
					}
					item.After = entry.ListPrice
					if q := entry.CatalogRateCard; q != nil && item.After == nil {
						item.After = &catalog.CardCurrencyPrice{Currency: q.Currency, InputMicrosPer1M: q.InputMicrodollarsPer1M, OutputMicrosPer1M: q.OutputMicrodollarsPer1M}
					}
				}
			}
			items = append(items, item)
		}
	}
	return items, unchecked
}

func (g *Gateway) handleProviderChanges(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	now := g.shownTime()
	items, unchecked := g.providerReviews(now)
	if len(items) > 0 {
		rows := g.channels.snapshot()
		reach, err := g.Access.GroupReach()
		if err != nil {
			writeChannelSaveResult(w, false, nil, err)
			return
		}
		groups := map[string]string{}
		admins := map[string]bool{}
		for name, group := range g.Cfg.Groups {
			admins[name] = group.Admin
			groups[name] = name
		}
		pools, err := g.Access.ListGroupSharedPools(r.Context())
		if err != nil {
			writeChannelSaveResult(w, false, nil, err)
			return
		}
		for _, pool := range pools {
			groups[pool.GroupID] = firstNonEmptyStr(pool.Name, pool.GroupID)
		}
		members := map[string]string{}
		for _, id := range memberModelGroups(slices.Collect(maps.Keys(groups)), admins) {
			members[id] = groups[id]
		}
		for i := range items {
			items[i].prepare(rows, g, members, reach)
		}
		if err := g.loadReviewUsage(r.Context(), items, now); err != nil {
			writeChannelSaveResult(w, false, nil, err)
			return
		}
	}
	if model := r.URL.Query().Get("model"); model != "" {
		items = slices.DeleteFunc(items, func(p changeImpact) bool { return !slices.Contains(p.Models, model) })
	}
	writeJSON(w, 200, map[string]any{"items": items, "unchecked": unchecked})
}

func (g *Gateway) handleProviderReview(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	var body struct {
		ID       string `json:"id"`
		Decision string `json:"decision"`
	}
	if !readSupplierJSON(w, r, 8192, &body) {
		return
	}
	if body.ID == "" || body.Decision != "accept" && body.Decision != "later" {
		writeSyncError(w, 400, "invalid_request", "Choose a change and a decision.")
		return
	}
	now := g.shownTime()
	items, _ := g.providerReviews(now)
	for _, item := range items {
		if item.ID != body.ID {
			continue
		}
		c, ok := g.findConnection(item.connection)
		if !ok || c.SyncState == nil {
			break
		}
		s := c.SyncState.clone()
		i := slices.IndexFunc(s.Changes, func(p providerChange) bool { return p.id(c) == body.ID })
		if i < 0 {
			break
		}
		if body.Decision == "accept" {
			s.Changes = slices.Delete(s.Changes, i, i+1)
		} else {
			until := now.Add(24 * time.Hour)
			s.Changes[i].Later = &until
		}
		actor := g.auditActor(w, r)
		ev := access.AuditEvent{Actor: actor.actor, RequestID: actor.requestID, AuthMethod: actor.authMethod,
			Action: "provider_change." + body.Decision, TargetKind: "connection", TargetID: c.ID, TargetName: c.Name,
			ChangedFields: []string{"sync_state"}, CreatedAt: now,
			Summary: fmt.Sprintf("%s %s %s (%s, %s)", body.Decision, item.Kind, item.Model, item.Observed.Format(time.RFC3339), item.ID)}
		err := g.persistSyncState(r.Context(), c.ID, c.Revision, s, ev, c.SyncState)
		writeChannelSaveResult(w, false, map[string]bool{"ok": true}, err)
		return
	}
	writeChannelSaveResult(w, false, nil, channelConflict)
}

// Cache only the ledger result. Access, prices and the end of a deferral
// are evaluated for each request, including reads of one model.
type reviewUsageCache struct {
	until time.Time
	items []changeImpact
}

func (g *Gateway) loadReviewUsage(ctx context.Context, items []changeImpact, reportTime time.Time) error {
	// The demo can freeze the reporting window. Cache age still follows elapsed time.
	now := time.Now()
	cached := g.reviewUsage.Load()
	if cached != nil && now.Before(cached.until) && slices.EqualFunc(items, cached.items, func(a, b changeImpact) bool {
		return a.ID == b.ID && a.hourRatio == b.hourRatio && a.explicitRatio == b.explicitRatio && slices.Equal(a.upstream, b.upstream) && sameCheckTime(a.Checked, b.Checked)
	}) {
		for i, c := range cached.items {
			items[i].Reason = c.Reason
			items[i].Callers, items[i].Estimate, items[i].Excluded, items[i].CacheUnknown = c.Callers, c.Estimate, c.Excluded, c.CacheUnknown
		}
		return nil
	}
	if err := g.addChangeUsage(ctx, items, reportTime); err != nil {
		return err
	}
	g.reviewUsage.Store(&reviewUsageCache{until: now.Add(30 * time.Second), items: slices.Clone(items)})
	return nil
}

func sameCheckTime(a, b *time.Time) bool { return a == b || a != nil && b != nil && a.Equal(*b) }
