package gateway

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

// portalVideoCapability says whether a member can send a clip to a model, and
// what that rests on. It names no hidden provider, route or backup.
type portalVideoCapability struct {
	// Accepted is the one verdict (INV-14): a route is allowed to take video and
	// speaks a format that carries a clip, and no spending limit is in the way.
	Accepted bool `json:"accepted"`
	// Blocked is the reason when Accepted is false: policy | format |
	// spending_paused | spending_limit | spending_limit_too_low | unknown | unavailable.
	Blocked          string     `json:"blocked,omitempty"`
	CatalogSupported bool       `json:"catalog_supported"`
	RouteAllowed     bool       `json:"route_allowed"`
	AudioTrack       *bool      `json:"audio_track,omitempty"`
	APIFormats       []string   `json:"api_formats,omitempty"` // the formats in which the member can send a clip
	ProbeStatus      string     `json:"probe_status"`          // verified | failed | unsupported | unknown
	ProbeFormat      string     `json:"probe_format,omitempty"`
	ProbeCheckedAt   *time.Time `json:"probe_checked_at,omitempty"`
	ProbeRequestID   string     `json:"probe_request_id,omitempty"`

	routes []videoRoute // those behind APIFormats
}

// clipFormat is the API format that carries a clip to a route which speaks
// protocol, or "". A clip is never translated to another format.
func clipFormat(protocol string) string {
	switch protocol {
	case "openai-chat", "mock":
		return "openai-chat"
	case "anthropic", "gemini":
		return protocol
	}
	return ""
}

// videoRoute is what counts of a route for the verdict. A nil policy passes
// every input on; probe is the current result of the video test. The candidate
// has what a clip can cost.
type videoRoute struct {
	protocol  string
	policy    []string
	probe     *featureProbeResult
	candidate candidate
	// What clipHold says, once limitVideo has asked.
	hold     int64
	currency string
	unknown  error
}

// clipHold is the least that a spending limit holds for a clip to c: the longest
// input that the model reads, and one token of the answer.
func (g *Gateway) clipHold(c candidate) (amount int64, currency string, err error) {
	destination := g.describeDestination(c.m.Upstream.URL, c.upstream)
	window := g.routeMaxInput(c, destination)
	if window == 0 {
		return 0, "", errClipUnbounded
	}
	rates := g.resolveAttemptRates(c, destination.CatalogID)
	amount, err = rates.bound(c, int64(window), 1, 1)
	return amount, rates.currency, err
}

func (g *Gateway) videoRoutes(channels []Channel) []videoRoute {
	routes := make([]videoRoute, 0, len(channels))
	for _, ch := range channels {
		route := videoRoute{protocol: ch.Protocol, policy: ch.InputModalities, candidate: ch.candidate("managed/" + ch.PublicModel)}
		for _, res := range g.featureProbeResults(ch) {
			if res.Current && res.Feature == "video" {
				route.probe = &res
			}
		}
		routes = append(routes, route)
	}
	return routes
}

// videoCapability is nil when nothing is known about video for the model.
func videoCapability(card *portalModelCard, routes []videoRoute) *portalVideoCapability {
	inputs := []string(nil)
	if card.Modalities != nil {
		inputs = card.Modalities.Input
	}
	v := &portalVideoCapability{CatalogSupported: slices.Contains(inputs, "video"), ProbeStatus: "unknown"}
	refused := false
	var probe *featureProbeResult
	for _, route := range routes {
		passed := route.probe != nil && route.probe.Status == "passed"
		switch {
		case slices.Contains(route.policy, "video"), route.policy == nil && (v.CatalogSupported || passed):
			v.RouteAllowed = true
			if format := clipFormat(route.protocol); format != "" {
				v.routes = append(v.routes, route)
				if !slices.Contains(v.APIFormats, format) {
					v.APIFormats = append(v.APIFormats, format)
				}
			}
		case route.policy != nil:
			refused = true
		}
		if p := route.probe; p != nil && (probe == nil || passed && probe.Status != "passed" ||
			p.Status == probe.Status && p.CheckedAt.After(probe.CheckedAt)) {
			probe = p
		}
	}
	if !v.CatalogSupported && !v.RouteAllowed && probe == nil {
		return nil
	}
	switch {
	case len(v.APIFormats) != 0:
		v.Accepted = true
	case v.RouteAllowed:
		v.Blocked = "format"
	case refused:
		v.Blocked = "policy"
	case len(routes) == 0:
		v.Blocked = "unavailable"
	default:
		v.Blocked = "unknown"
	}
	if v.CatalogSupported {
		audio := slices.Contains(inputs, "audio")
		v.AudioTrack = &audio
	}
	if probe != nil {
		v.ProbeStatus = probe.Status
		if probe.Status == "passed" {
			v.ProbeStatus = "verified"
		}
		v.ProbeFormat, v.ProbeCheckedAt = probe.Protocol, &probe.CheckedAt
		if len(probe.RequestIDs) > 0 {
			v.ProbeRequestID = probe.RequestIDs[0]
		}
	}
	return v
}

// limitVideo takes the formats out of the verdicts in which the spending limits
// of p refuse every clip: no route has a price and a known longest input, or a
// clip can cost more than a whole limit. reserveModelAttempt follows the same
// rules. videos is keyed by capability; two fixed names can share one.
func (g *Gateway) limitVideo(ctx context.Context, p *access.Principal, videos map[string][]*portalVideoCapability) {
	if p == nil || len(videos) == 0 {
		return
	}
	for _, same := range videos { // before the transaction, which other calls wait for
		for _, v := range same {
			for i := range v.routes {
				v.routes[i].hold, v.routes[i].currency, v.routes[i].unknown = g.clipHold(v.routes[i].candidate)
			}
		}
	}
	// A limit that cannot be read is refused at call time for another reason.
	_ = g.withCallLimits(ctx, p, func(tx access.QuotaTx, limits callLimits) error {
		if !limits.any() {
			return nil
		}
		for id, same := range videos {
			same = slices.DeleteFunc(slices.Clone(same), func(v *portalVideoCapability) bool { return !v.Accepted })
			if len(same) == 0 {
				continue
			}
			if exempt, _, err := readModelQuotaExemption(ctx, tx, strings.TrimPrefix(id, "model:")); err == nil && !exempt {
				for _, v := range same {
					v.limitFormats(limits)
				}
			}
		}
		return nil
	})
}

func (v *portalVideoCapability) limitFormats(limits callLimits) {
	if limits.refusesAll() {
		v.Accepted, v.APIFormats, v.Blocked = false, nil, "spending_limit_too_low"
		if limits.paused() {
			v.Blocked = "spending_paused"
		}
		return
	}
	v.APIFormats, v.Blocked = nil, "spending_limit"
	for _, route := range v.routes {
		if route.unknown != nil {
			continue
		}
		over, err := limits.smallerThan(route.hold, route.currency)
		switch format := clipFormat(route.protocol); {
		case err != nil: // no exchange rate
		case over != nil:
			v.Blocked = "spending_limit_too_low"
		case !slices.Contains(v.APIFormats, format):
			v.APIFormats = append(v.APIFormats, format)
		}
	}
	if v.Accepted = len(v.APIFormats) != 0; v.Accepted {
		v.Blocked = ""
	}
}
