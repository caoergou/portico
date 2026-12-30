package gateway

import (
	"encoding/json"
	"strings"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

// Only the standard tools on their own provider endpoints have a known list
// price. A relay can speak the same protocol and charge a different amount.
type hostedSearch struct {
	requested, priced bool
	unitMicros        int64
}

// An alias may hide the actual search model on a managed deployment.
func searchModel(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if strings.HasSuffix(name, ":online") {
		return true
	}
	if base, _, _ := strings.Cut(name, ":"); base == "openrouter/fusion" || strings.HasPrefix(base, "openrouter/fusion-") {
		return true
	}
	name = name[strings.LastIndexByte(name, '/')+1:]
	name, _, _ = strings.Cut(name, ":")
	return strings.Contains(name, "-search-api") || strings.Contains(name, "-search-preview") ||
		name == "gpt-4o-search" || name == "gpt-4o-mini-search" || name == "sonar" || strings.HasPrefix(name, "sonar-")
}

const automaticSearchKind = "automatic"

// searchKind is shared by admission, replay and settlement. A mixed or
// vendor-specific declaration has no single standard search price.
func (q *modelRequest) searchKind() string {
	body := q.body
	const other = "other"
	parameters, _ := body["search_parameters"].(map[string]any)
	name, _ := body["model"].(string)
	plugins, _ := body["plugins"].([]any)
	for _, raw := range plugins {
		plugin, _ := raw.(map[string]any)
		if plugin["id"] == "web" && plugin["enabled"] != false {
			return other
		}
	}
	switch body["enable_search"] {
	case true, "true", float64(1), 1, json.Number("1"):
		return other
	}
	if searchModel(name) {
		return automaticSearchKind
	}
	if body["web_search_options"] != nil || parameters != nil && parameters["mode"] != "off" {
		return other
	}
	tools, _ := body["tools"].([]any)
	var found string
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		for _, key := range []string{"googleSearch", "google_search", "googleSearchRetrieval", "google_search_retrieval"} {
			if tool[key] != nil {
				return other
			}
		}
		kind, _ := tool["type"].(string)
		switch kind {
		case "openrouter:web_search", "openrouter:fusion", "live_search", "x_search", "browser_search":
			return other
		case "web_search":
			options, _ := tool["web_search"].(map[string]any)
			if q.api == chatAPI && (options["enable"] == false || options["enable"] == "False") {
				continue
			}
		}
		function, _ := tool["function"].(map[string]any)
		if kind == "builtin_function" && function["name"] == "$web_search" {
			return other
		}
		if kind == "web_search" || strings.HasPrefix(kind, "web_search_") {
			if found != "" {
				return other
			}
			found = kind
		}
	}
	return found
}

func (q *modelRequest) searchTerms(c candidate) hostedSearch {
	kind := q.searchKind()
	if searchModel(c.upstream) {
		return hostedSearch{requested: true}
	}
	if kind == "" {
		return hostedSearch{}
	}
	terms := hostedSearch{requested: true}
	supplier, _ := provider.IdentifyEndpoint(c.m.Upstream.URL)
	if c.providerID != "" && supplier != c.providerID || c.m.Upstream.Protocol != string(q.api) {
		return terms
	}
	terms.priced = q.api == messagesAPI && supplier == "anthropic" && (kind == "web_search_20250305" || kind == "web_search_20260209") ||
		q.api == responsesAPI && supplier == "openai" && kind == "web_search"
	// $0.01 is 10,000 micros, exactly one micro per basis point.
	const listMicros = 10000
	terms.unitMicros = listMicros * c.billingPolicy.EffectiveFactorBPS() / pricing.DefaultCostFactorBPS
	return terms
}

// A partial receipt can include both billable actions and an unknown fee.
func (s hostedSearch) settleReceipt(dims []meter.Dim, amount *int64, currency string, count int64, complete bool) ([]meter.Dim, *int64) {
	if count > 0 && !complete {
		if s.priced && (currency == "" || currency == "USD") {
			dims, amount = s.settle(dims, amount, currency, count, true)
		}
		s.requested = true
	}
	return s.settle(dims, amount, currency, count, complete)
}

func (s hostedSearch) settle(dims []meter.Dim, amount *int64, currency string, count int64, reported bool) ([]meter.Dim, *int64) {
	// Only direct priced standard tools prove zero billable searches from an
	// empty output list or zero counter; automatic/unpriced searches (such as
	// openrouter/fusion) may run vendor searches hidden from that receipt.
	if count == 0 && (!s.requested || reported && s.priced) {
		return dims, amount
	}
	if !reported || !s.priced || currency != "" && currency != "USD" {
		// One excluded fee, not an invented quantity of searches.
		return append(dims, meter.Dim{Dim: meter.UnpricedSearchFee, Quantity: 1, PriceStatus: "unknown"}), amount
	}
	fee := quota.WithSearchFee(0, count, s.unitMicros)
	if amount != nil {
		total := quota.WithSearchFee(*amount, count, s.unitMicros)
		amount = &total
	}
	return append(dims, meter.Dim{Dim: "web_search_requests", Quantity: float64(count), Currency: "USD", UnitPrice: float64(s.unitMicros) / 1e6, Cost: float64(fee) / 1e6, PriceStatus: "known"}), amount
}
