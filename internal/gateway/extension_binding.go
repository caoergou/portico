package gateway

import (
	"context"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/extension"
	"github.com/caoergou/tollarch/internal/subscription"
)

// Destination resolution belongs to the gateway. The signed entry can name
// a supported driver but cannot supply URLs, credentials or request headers.
type presetResolver func(extension.Entry) (extension.HostPreset, bool)

func (g *Gateway) resolvePreset(e extension.Entry) (extension.HostPreset, bool) {
	if g.hostPreset != nil {
		return g.hostPreset(e)
	}
	return e.HostPreset()
}

func (i installation) receipt(id string) subscription.ProviderPlugin {
	return subscription.ProviderPlugin{ID: id, Origin: i.Origin, Digest: i.Digest, Version: i.Version, Activation: i.Activation}
}

func sameActivation(a, b *subscription.ProviderPlugin) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

type presetSelection struct {
	ID         string `json:"id"`
	Activation int64  `json:"activation"`
}

// A link can name a selection. Resolve the actual signed artifact and the
// host-owned destination again on the server before accepting any draft.
func (g *Gateway) installedPreset(id string, plan access.SubscriptionPlan) (subscription.ProviderPlugin, extension.Offer, extension.HostPreset, bool) {
	var ref subscription.ProviderPlugin
	var offer extension.Offer
	var target extension.HostPreset
	repo := g.configRepo()
	if repo == nil || !extension.ValidReference(id) {
		return ref, offer, target, false
	}
	var settings extensionSettings
	if _, err := repo.ReadSetting(context.Background(), "gateway", extensionSetting, &settings); err != nil {
		return ref, offer, target, false
	}
	installed := settings.Installed[id]
	if !installed.Enabled || installed.Permission != extension.Inference || installed.Activation <= 0 {
		return ref, offer, target, false
	}
	_, catalog, err := extensionDirectory()
	if err != nil {
		return ref, offer, target, false
	}
	offer, ok := catalog.Lookup(id, installed.Digest)
	if !ok || !installed.matches(offer) || offer.Version != installed.Version {
		return ref, offer, target, false
	}
	target, ok = g.resolvePreset(offer.Entry)
	provider, _, named := strings.Cut(target.Plan, "/")
	return installed.receipt(id), offer, target, ok && named && provider != "" && provider == plan.Provider && plan.BaseURL == target.Endpoint
}

func (g *Gateway) stagePreset(c *Connection) bool {
	ref, _, target, ok := g.installedPreset(c.preset.ID, c.subscriptionPlan())
	if !ok || ref.Activation != c.preset.Activation || c.AutoSync || c.sealedSecret == "" || len(c.Deployments) == 0 {
		return false
	}
	for _, d := range c.Deployments {
		if d.Enabled || d.Protocol != target.Protocol || d.BasePath != "" {
			return false
		}
	}
	c.presetReceipt = &ref
	c.preset = nil
	return true
}

func (g *Gateway) activePreset(a subscription.Agreement, plan access.SubscriptionPlan) bool {
	r := a.Plugin
	if r == nil || a.Instance == nil || len(a.Targets) == 0 {
		return false
	}
	ref, offer, target, ok := g.installedPreset(r.ID, plan)
	if !ok || ref != *r || offer.Vendor != a.Instance.Issuer || offer.Product != a.Product || len(offer.Regions) != 1 || offer.Regions[0] != a.Region || offer.Terms != a.TermsURL {
		return false
	}
	for _, d := range a.Targets {
		if d.Endpoint != target.Endpoint || d.Protocol != target.Protocol {
			return false
		}
	}
	return true
}

// An account created through a plugin must never fall back to a standalone
// approval because the reference was missing from the operator's file.
func (g *Gateway) reviewPreset(current access.SubscriptionConsent, next *access.SubscriptionConsent, out *subscriptionPreview) {
	// An unfinished draft has no destinations to review. Keep the saved
	// preset on the account, but only offer a form for a real binding.
	if out.Binding == nil {
		return
	}
	want := current.Plugin
	if want == nil || !current.Plan.CreatedAt.Equal(next.Plan.CreatedAt) {
		return
	}
	if next.Plugin != nil && next.Plugin.ID == want.ID && next.Plugin.Origin == want.Origin {
		return
	}
	out.Plugin = nil
	if ref, _, _, ok := g.installedPreset(want.ID, next.Plan); ok && ref.Origin == want.Origin {
		out.Plugin = &ref
	}
	if out.Blocked == "" || out.Blocked == subscription.Unverified {
		out.Blocked = "preset_unavailable"
	}
}

// A manual test is still a model call. The existing direct-account test
// policy remains independent of a host preset's permission and activation.
func (g *Gateway) allowsPresetProbe(ctx context.Context, ch Channel) bool {
	if ch.ConnectionID == "" {
		return true
	}
	consent, err := g.subscriptionConsent(ch.ConnectionID, ch.plan)
	if err != nil {
		return false
	}
	if consent.Plugin == nil {
		return true
	}
	if !consent.Active() || !ch.plan.SameAs(consent.Plan) {
		return false
	}
	c := ch.candidate("model:managed/" + ch.PublicModel)
	return g.checkSubscription(principalFrom(ctx), ch, ch.PublicModel, &c) == nil
}

// The signed inference contract includes neither directory discovery nor
// a second permission to reuse the stored credential for a catalog query.
func (g *Gateway) permitsCatalog(id string, plan access.SubscriptionPlan) bool {
	if id == "" {
		return true
	}
	consent, err := g.subscriptionConsent(id, plan)
	return err == nil && consent.Plugin == nil
}
