package extension

import (
	"slices"

	"github.com/caoergou/tollarch/internal/provider"
)

// A host preset has one reviewed provider, region, protocol and billing
// policy. Only these host-owned fields can supply the connection form or be
// matched against a deployment. An entry never supplies a URL to dispatch.
type HostPreset struct {
	Plan     string `json:"plan"`
	Protocol string `json:"protocol"`
	Endpoint string `json:"endpoint"`
}

const Inference = "inference"

func (e Entry) HostPreset() (HostPreset, bool) {
	c := e.Capabilities[Inference]
	if len(e.Capabilities) != 1 || c.Driver != "host-preset" || c.Source != "" || e.Kind != ProviderKind || e.Subtype != SubscriptionSubtype || e.Contract != 1 {
		return HostPreset{}, false
	}
	// A match on the vendor alone is insufficient. For example, the enterprise
	// plan and metered API share a hostname and use different paths.
	var vendor, product, region, name, protocol string
	switch c.Preset {
	case "tencent-token-plan":
		vendor, product, region, name, protocol = "tencent-tokenhub", "enterprise", "china", "Guangzhou Token Plan", "openai-chat"
	default:
		return HostPreset{}, false
	}
	if e.Vendor != vendor || e.Product != product || !slices.Equal(e.Regions, []string{region}) {
		return HostPreset{}, false
	}
	def, ok := provider.Lookup(vendor)
	if !ok {
		return HostPreset{}, false
	}
	for _, r := range def.Regions {
		if r.Name == name && !r.Restricted && r.DefaultBillingMode == "subscription_quota" &&
			e.Terms != "" && e.Terms == r.SubscriptionTerms && r.Endpoints[protocol] != "" {
			return HostPreset{Plan: def.ID + "/" + r.Name, Protocol: protocol, Endpoint: r.Endpoints[protocol]}, true
		}
	}
	return HostPreset{}, false
}
