// Package provider describes official endpoints and operations that depend on
// a supplier. Inference protocols and organization routing live outside it.
package provider

import (
	"net/url"
	"slices"
	"strings"
)

const (
	groupVendor     = "vendor"
	groupCloud      = "cloud"
	groupAggregator = "aggregator"
)

type Definition struct {
	catalogIDPrefix string
	catalogDisabled bool
	catalogArray    bool
	probeRelays     bool
	ID              string            `json:"id"`
	Name            string            `json:"name"`
	DisplayNames    map[string]string `json:"display_names,omitempty"`
	Aliases         []string          `json:"aliases,omitempty"`
	FirstPartyStems []string          `json:"first_party_stems,omitempty"`
	Group           string            `json:"group"`
	KeysURL         string            `json:"keys_url,omitempty"`
	Regions         []Region          `json:"regions,omitempty"`
	Deployments     []Deployment      `json:"deployments"`
	ModelCatalog    bool              `json:"model_catalog"`
	Form            *Form             `json:"form,omitempty"`
	CatalogURL      string            `json:"-"`
	CatalogAuth     string            `json:"-"`
	CredentialEnv   string            `json:"-"`
	endpoints       map[string]string
	balance         *accountBalance
	directory       directory        // nil reads a compatible /models endpoint
	priceLists      []priceList      // empty when the price catalog uses ID
	keyHeader       string           // API key header of OpenAI-style requests; empty sends a Bearer token
	credential      credentialHeader // nil keeps the header the API format set
	failures        []failureRule    // documented failure classifications specific to this supplier
	behavior        *Behavior        // optional supplier request/response rules
	// listPrice reads the documented pricing field of a compatible directory.
	// nil means that the list states no price Tollarch can use.
	listPrice func(item compatibleModelItem) listPrice
}

// priceList is one entry of the price catalog for a supplier whose entry is not
// named after its ID. An entry with an origin applies to that address only.
type priceList struct{ catalogID, origin string }

// reportSource is the reviewed mapping from a read-only report to a
// particular product and regional API preset. An absent mapping permits
// standalone reports only.
type reportSource struct{ vendor, product, region string }

type Region struct {
	report             *reportSource
	SubscriptionTerms  string            `json:"subscription_terms,omitempty"`
	Restricted         bool              `json:"restricted,omitempty"`
	Name               string            `json:"name"`
	DisplayNames       map[string]string `json:"display_names,omitempty"`
	DefaultBillingMode string            `json:"default_billing_mode,omitempty"`
	CredentialEnv      string            `json:"credential_env"`
	KeysURL            string            `json:"keys_url,omitempty"`
	Endpoints          map[string]string `json:"endpoints"`
	catalogURL         string
	catalogID          string
}

func compatibleEndpoints(openAI, messages string) map[string]string {
	result := chatMessagesEndpoints(openAI, messages)
	result["openai-responses"] = openAI
	return result
}

func chatMessagesEndpoints(chat, messages string) map[string]string {
	result := map[string]string{"openai-chat": chat}
	if messages != "" {
		result["anthropic"] = messages
	}
	return result
}

func (r Region) matchesBase(base string) bool {
	for _, endpoint := range r.Endpoints {
		if endpoint == base {
			return true
		}
		candidate, err := url.Parse(base)
		registered, registeredErr := url.Parse(endpoint)
		if err == nil && registeredErr == nil && candidate.EscapedPath() == registered.EscapedPath() &&
			!candidate.ForceQuery && candidate.RawQuery == "" && candidate.Fragment == "" && matchesHTTPSOrigin(base, endpoint) {
			return true
		}
	}
	return false
}

func (d Definition) regionForBase(baseURL string) *Region {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	for i := range d.Regions {
		if d.Regions[i].matchesBase(base) {
			return &d.Regions[i]
		}
	}
	return nil
}

// MatchesReport determines which accounts an administrator can associate
// with a report. It does not prove that accounts share an allowance.
func MatchesReport(id, base, vendor, product string, regions []string) bool {
	d, ok := Lookup(id)
	if !ok || strings.TrimSpace(base) == "" {
		return false
	}
	r := d.regionForBase(base)
	return r != nil && r.report != nil && r.report.vendor == vendor && r.report.product == product && slices.Contains(regions, r.report.region)
}

type Deployment struct {
	Model         string `json:"model"`
	Label         string `json:"label"`
	Protocol      string `json:"protocol"`
	BaseURL       string `json:"base_url"`
	PublicModel   string `json:"public_model"`
	Name          string `json:"name"`
	ChannelID     string `json:"channel_id"`
	CredentialEnv string `json:"credential_env"`
}

type Endpoint struct {
	Provider string `json:"provider"`
	BaseURL  string `json:"base_url"`
}

// Presets returns the built-in catalog in display order. Treat its contents as read-only.
func Presets() []Definition { return slices.Clone(definitions) }

func Lookup(id string) (*Definition, bool) {
	for i := range definitions {
		if definitions[i].ID == id {
			return &definitions[i], true
		}
	}
	return nil, false
}

func Endpoints(protocol string) []Endpoint {
	endpoints := []Endpoint{}
	for _, vendor := range definitions {
		if base := vendor.endpoints[protocol]; base != "" {
			endpoints = append(endpoints, Endpoint{vendor.Name, base})
		}
	}
	return endpoints
}

func suggested(vendor, model, label, protocol, baseURL string) Deployment {
	client, suffix := "API", "chat"
	switch protocol {
	case "openai-responses":
		client, suffix = "Codex", "responses"
	case "anthropic":
		client, suffix = "Claude Code", "messages"
	}
	slug := strings.NewReplacer(".", "-", "/", "-", "_", "-").Replace(strings.ToLower(model))
	return Deployment{Model: model, Label: label + " · " + client, Protocol: protocol, BaseURL: baseURL,
		PublicModel: strings.ReplaceAll(model, "/", ":"), Name: label + " · " + client, ChannelID: slug + "-" + suffix,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_" + strings.ToUpper(vendor)}
}

func balanceVendor(rawURL string) *Definition {
	base, err := url.Parse(rawURL)
	if err != nil || base.Scheme != "https" || base.User != nil || base.RawQuery != "" || base.ForceQuery || base.Fragment != "" || (base.Port() != "" && base.Port() != "443") {
		return nil
	}
	for i := range definitions {
		p := &definitions[i]
		if p.balance != nil && strings.EqualFold(base.Hostname(), p.balance.host) {
			return p
		}
	}
	return nil
}

func SupportsBalance(baseURL string) bool { return balanceVendor(baseURL) != nil }

// SubscriptionPolicy reports reviewed distribution restrictions by endpoint.
// Empty means unclassified; the operator must check their own agreement.
// An ordinary API may share an exact endpoint with a restricted plan.
// A metered label alone cannot unlock an endpoint exclusive to a plan.
func SubscriptionPolicy(base string, metered bool) (restrictedProvider, terms string) {
	base = strings.TrimRight(strings.TrimSpace(base), "/")
	for _, d := range definitions {
		for _, region := range d.Regions {
			if region.DefaultBillingMode != "subscription_quota" || !region.matchesBase(base) {
				continue
			}
			if metered && slices.ContainsFunc(d.Regions, func(r Region) bool {
				return r.DefaultBillingMode == "paygo" && r.SubscriptionTerms == "" && r.matchesBase(base)
			}) {
				continue
			}
			if region.Restricted || metered {
				return d.ID, region.SubscriptionTerms
			}
			return "", region.SubscriptionTerms
		}
	}
	return "", ""
}
