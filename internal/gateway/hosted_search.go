package gateway

import (
	"cmp"
	"encoding/json"
	"math"
	"math/big"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

// hostedSearch holds the resolved fee policy for one request's provider-hosted
// search tool. Rules come from catalog overlays on verified direct supplier
// endpoints or from an explicit deployment/account RateCard override.
type hostedSearch struct {
	requested         bool
	priced            bool
	receiptProvesZero bool
	unitMicros        int64
	currency          string
	unit              string
	rule              *catalog.HostedSearchRule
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
	name, _ := body["model"].(string)
	if searchModel(name) {
		return automaticSearchKind
	}
	plugins, _ := body["plugins"].([]any)
	for _, raw := range plugins {
		plugin, _ := raw.(map[string]any)
		if plugin["id"] == "web" && plugin["enabled"] != false {
			return other
		}
	}
	parameters, _ := body["search_parameters"].(map[string]any)
	if body["web_search_options"] != nil || parameters != nil && parameters["mode"] != "off" {
		return other
	}
	var found string
	record := func(k string) {
		if found == "" {
			found = k
		} else {
			found = other
		}
	}
	switch body["enable_search"] {
	case true, "true", float64(1), 1, json.Number("1"):
		record("enable_search")
	}
	tools, _ := body["tools"].([]any)
	for _, raw := range tools {
		tool, _ := raw.(map[string]any)
		for _, key := range []string{"googleSearch", "google_search"} {
			if tool[key] != nil {
				record("google_search")
			}
		}
		for _, key := range []string{"googleSearchRetrieval", "google_search_retrieval"} {
			if tool[key] != nil {
				record(other)
			}
		}
		kind, _ := tool["type"].(string)
		switch kind {
		case "openrouter:web_search", "openrouter:fusion", "live_search", "x_search", "browser_search":
			record(other)
		case "web_search":
			options, _ := tool["web_search"].(map[string]any)
			if q.api == chatAPI && (options["enable"] == false || options["enable"] == "False") {
				continue
			}
		}
		function, _ := tool["function"].(map[string]any)
		if kind == "builtin_function" && function["name"] == "$web_search" {
			record("$web_search")
		}
		if kind == "web_search" || strings.HasPrefix(kind, "web_search_") {
			record(kind)
		}
	}
	return found
}

func searchRateOverride(c candidate) *pricing.RateCard {
	if c.rateCard != nil && c.rateCard.SearchPerCallMicrodollars != nil {
		return c.rateCard
	}
	if c.accountRateCard != nil && c.accountRateCard.SearchPerCallMicrodollars != nil {
		return c.accountRateCard
	}
	return nil
}

func scaleSearchMicros(unitMicros, factorBPS int64) int64 {
	if unitMicros <= 0 || factorBPS <= 0 {
		return 0
	}
	if factorBPS == pricing.DefaultCostFactorBPS {
		return unitMicros
	}
	prod := new(big.Int).Mul(big.NewInt(unitMicros), big.NewInt(factorBPS))
	prod.Add(prod, big.NewInt(pricing.DefaultCostFactorBPS/2))
	prod.Quo(prod, big.NewInt(pricing.DefaultCostFactorBPS))
	if !prod.IsInt64() {
		return math.MaxInt64
	}
	return prod.Int64()
}

func standardSearchReceipt(api modelAPI, kind string) bool {
	switch api {
	case messagesAPI, responsesAPI, geminiAPI:
		return catalog.HasRecognizedHostedSearchTool(string(api), kind)
	default:
		return false
	}
}

func (q *modelRequest) searchTerms(c candidate) hostedSearch {
	kind := q.searchKind()
	if searchModel(c.upstream) {
		kind = automaticSearchKind
	}
	if kind == "" {
		return hostedSearch{}
	}
	directProto := c.m != nil && c.m.Upstream.Protocol == string(q.api)
	provesZero := directProto && standardSearchReceipt(q.api, kind)
	terms := hostedSearch{requested: true}
	if override := searchRateOverride(c); override != nil {
		cur := strings.ToUpper(strings.TrimSpace(override.Currency))
		if cur == "" {
			cur = "USD"
		}
		if *override.SearchPerCallMicrodollars < 0 || !pricing.ValidCurrency(cur) {
			return terms
		}
		terms.priced = true
		terms.receiptProvesZero = provesZero
		terms.currency = cur
		terms.unit = "per_call"
		if q.api == geminiAPI && kind == "google_search" {
			terms.unit = "per_query"
		}
		if c.billingPolicy.Mode == pricing.BillingSubscriptionQuota || c.billingPolicy.Mode == pricing.BillingFreePool {
			terms.unitMicros = 0
		} else {
			terms.unitMicros = *override.SearchPerCallMicrodollars
		}
		return terms
	}
	if c.m == nil {
		return terms
	}
	supplier, catalogID := provider.IdentifyEndpoint(c.m.Upstream.URL)
	if c.providerID != "" && supplier != c.providerID || !directProto {
		return terms
	}
	if rule, ok := catalog.LookupHostedSearchRule(supplier, catalogID, string(q.api), kind); ok {
		terms.priced = true
		terms.receiptProvesZero = provesZero
		terms.currency = rule.Currency
		terms.unit = rule.Unit
		terms.rule = &rule
		terms.unitMicros = scaleSearchMicros(*rule.UnitMicros, c.billingPolicy.EffectiveFactorBPS())
	}
	return terms
}

// A partial receipt can include both billable actions and an unknown fee.
func (s hostedSearch) settleReceipt(dims []meter.Dim, amount *int64, currency string, count int64, complete bool) ([]meter.Dim, *int64) {
	if s.priced && s.unitMicros == 0 {
		return s.settle(dims, amount, currency, count, complete)
	}
	searchCur := cmp.Or(s.currency, "USD")
	if count > 0 && !complete {
		if s.priced && (currency == "" || currency == searchCur) {
			dims, amount = s.settle(dims, amount, currency, count, true)
		}
		s.requested = true
	}
	return s.settle(dims, amount, currency, count, complete)
}

func (s hostedSearch) settle(dims []meter.Dim, amount *int64, currency string, count int64, reported bool) ([]meter.Dim, *int64) {
	if s.priced && s.unitMicros == 0 {
		if count > 0 {
			cur := cmp.Or(s.currency, "USD")
			dims = append(dims, meter.Dim{Dim: "web_search_requests", Quantity: float64(count), Currency: cur, UnitPrice: 0, Cost: 0, PriceStatus: "known"})
		}
		return dims, amount
	}
	// Only direct priced standard tools prove zero billable searches from an
	// empty output list or zero counter; automatic/unpriced searches (such as
	// openrouter/fusion) may run vendor searches hidden from that receipt.
	if count == 0 && (!s.requested || reported && s.priced && s.receiptProvesZero) {
		return dims, amount
	}
	searchCur := cmp.Or(s.currency, "USD")
	if !reported || !s.priced || (count == 0 && !s.receiptProvesZero) || currency != "" && currency != searchCur {
		// One excluded fee, not an invented quantity of searches.
		return append(dims, meter.Dim{Dim: meter.UnpricedSearchFee, Quantity: 1, PriceStatus: "unknown"}), amount
	}
	fee := quota.WithSearchFee(0, count, s.unitMicros)
	if amount != nil {
		total := quota.WithSearchFee(*amount, count, s.unitMicros)
		amount = &total
	}
	return append(dims, meter.Dim{Dim: "web_search_requests", Quantity: float64(count), Currency: searchCur, UnitPrice: float64(s.unitMicros) / 1e6, Cost: float64(fee) / 1e6, PriceStatus: "known"}), amount
}
