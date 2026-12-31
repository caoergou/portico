package gateway

import (
	"cmp"
	"encoding/json"
	"math"
	"math/big"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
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

type hostedSearchBoundPlan struct {
	active       bool
	kind         string
	wireCapField string
	toolIndex    int
	searchCap    int64
	injectCap    int64
	unitMicros   int64
	currency     string
}

const maxExactJSONInt = 1<<53 - 1

func exactPositiveInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && n >= 1 && n <= maxExactJSONInt && n == math.Trunc(n) {
			return int64(n), true
		}
	case int:
		return int64(n), n >= 1 && int64(n) <= maxExactJSONInt
	case int64:
		return n, n >= 1 && n <= maxExactJSONInt
	case json.Number:
		i, err := n.Int64()
		return i, err == nil && i >= 1 && i <= maxExactJSONInt
	}
	return 0, false
}

func saturatingAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func saturatingMulInt64(a, b int64) int64 {
	if a > 0 && b > 0 && a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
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

func (q *modelRequest) costBoundableWithHostedSearch(c candidate, kind string) (int, bool) {
	if q.body == nil {
		return -1, false
	}
	if q.body["web_search_options"] != nil || q.body["mcp_servers"] != nil ||
		q.body["previous_response_id"] != nil || q.body["conversation"] != nil ||
		q.body["prompt"] != nil || q.body["context_management"] != nil ||
		containsServerStateItem(q.body["input"]) {
		return -1, false
	}
	for _, key := range []string{"store", "background"} {
		if val, present := q.body[key]; present && val != false {
			return -1, false
		}
	}
	if q.api == geminiAPI {
		for _, field := range []string{"generateContentRequest", "generate_content_request", "cachedContent", "cached_content"} {
			if _, present := q.body[field]; present {
				return -1, false
			}
		}
	}
	var ir *model.CanonicalRequest
	if q.irByCand != nil {
		ir = q.irByCand[candidateTranslationKey(c)]
	}
	if ir == nil {
		q.ensureDefaultIR()
		ir = q.ir
	}
	if ir != nil {
		if ir.HasServerStateItems || len(ir.ProhibitedStateRefs) > 0 {
			return -1, false
		}
		if ir.ToolChoice != nil && len(ir.ToolChoice.AllowedTools) > 0 {
			for _, allowed := range ir.ToolChoice.AllowedTools {
				switch allowed.Kind {
				case model.ToolKindFunction, model.ToolKindCustom, model.ToolKindLocalShell:
				case model.ToolKindToolSearch:
					if allowed.Execution != "client" {
						return -1, false
					}
				case model.ToolKindWebSearch:
					if allowed.Name != kind {
						return -1, false
					}
				default:
					return -1, false
				}
			}
		}
	}
	rawTools, hasTools := q.body["tools"]
	if !hasTools || rawTools == nil {
		return -1, kind == "enable_search"
	}
	tools, ok := rawTools.([]any)
	if !ok {
		return -1, false
	}
	matched := 0
	toolIdx := -1
	for i, item := range tools {
		tool, ok := item.(map[string]any)
		if !ok || tool == nil {
			return -1, false
		}
		if q.api == geminiAPI {
			if len(tool) == 0 {
				return -1, false
			}
			for k, val := range tool {
				switch k {
				case "functionDeclarations", "function_declarations":
				case "googleSearch", "google_search":
					if kind != "google_search" {
						return -1, false
					}
					if m, isMap := val.(map[string]any); !isMap || m == nil {
						return -1, false
					}
					matched++
					toolIdx = i
				default:
					return -1, false
				}
			}
			continue
		}
		typ, _ := tool["type"].(string)
		if kind != "enable_search" && typ == kind {
			matched++
			toolIdx = i
			continue
		}
		if !localModelTools(q.api, []any{item}) {
			return -1, false
		}
	}
	if kind == "enable_search" {
		if matched != 0 {
			return -1, false
		}
		return -1, true
	}
	if matched != 1 {
		return -1, false
	}
	return toolIdx, true
}

func (q *modelRequest) planHostedSearchBound(c candidate) (hostedSearchBoundPlan, error) {
	kind := q.searchKind()
	if kind == automaticSearchKind {
		return hostedSearchBoundPlan{}, errAutomaticSearch
	}
	if kind == "" {
		if searchModel(c.upstream) {
			return hostedSearchBoundPlan{}, errAutomaticSearch
		}
		return hostedSearchBoundPlan{}, nil
	}
	if searchModel(c.upstream) {
		return hostedSearchBoundPlan{}, errProviderTool
	}
	if c.m == nil || c.m.Upstream.Protocol != string(q.api) {
		return hostedSearchBoundPlan{}, errProviderTool
	}
	terms := q.searchTerms(c)
	if !terms.priced {
		return hostedSearchBoundPlan{}, errProviderTool
	}
	var wireCapField string
	var ruleDefault int64
	if terms.rule != nil {
		if !catalog.HasRecognizedHostedSearchTool(string(q.api), kind) {
			return hostedSearchBoundPlan{}, errProviderTool
		}
		wireCapField = terms.rule.WireCapField
		ruleDefault = terms.rule.DefaultCap
	} else {
		var ok bool
		wireCapField, ruleDefault, ok = catalog.HostedSearchCapSpec(string(q.api), kind)
		if !ok {
			return hostedSearchBoundPlan{}, errProviderTool
		}
	}
	toolIdx, ok := q.costBoundableWithHostedSearch(c, kind)
	if !ok {
		return hostedSearchBoundPlan{}, errProviderTool
	}
	var cfg *config.Config
	if q.g != nil {
		cfg = q.g.Cfg
	}
	policyMaxCap := cfg.HostedSearchMaxCap()
	var searchCap, injectCap int64
	switch wireCapField {
	case "max_uses":
		tools, ok := q.body["tools"].([]any)
		if !ok || toolIdx < 0 || toolIdx >= len(tools) {
			return hostedSearchBoundPlan{}, errProviderTool
		}
		tool, ok := tools[toolIdx].(map[string]any)
		if !ok || tool == nil {
			return hostedSearchBoundPlan{}, errProviderTool
		}
		raw, present := tool["max_uses"]
		if !present || raw == nil {
			searchCap = cfg.HostedSearchDefaultCap(ruleDefault, true)
			injectCap = searchCap
		} else {
			n, valid := exactPositiveInt(raw)
			if !valid || n > policyMaxCap {
				return hostedSearchBoundPlan{}, errProviderTool
			}
			searchCap = n
		}
	case "max_tool_calls":
		raw, present := q.body["max_tool_calls"]
		if !present || raw == nil {
			searchCap = cfg.HostedSearchDefaultCap(ruleDefault, true)
			injectCap = searchCap
		} else {
			n, valid := exactPositiveInt(raw)
			if !valid || n > policyMaxCap {
				return hostedSearchBoundPlan{}, errProviderTool
			}
			searchCap = n
		}
	case "":
		if cfg.HostedSearchStrictZeroOverdraft() {
			return hostedSearchBoundPlan{}, errProviderTool
		}
		searchCap = cfg.HostedSearchDefaultCap(ruleDefault, false)
	default:
		return hostedSearchBoundPlan{}, errProviderTool
	}
	return hostedSearchBoundPlan{
		active:       true,
		kind:         kind,
		wireCapField: wireCapField,
		toolIndex:    toolIdx,
		searchCap:    searchCap,
		injectCap:    injectCap,
		unitMicros:   terms.unitMicros,
		currency:     cmp.Or(strings.ToUpper(strings.TrimSpace(terms.currency)), "USD"),
	}, nil
}

func applyInjectedSearchCapToBody(body map[string]any, plan hostedSearchBoundPlan) {
	if body == nil || !plan.active || plan.injectCap <= 0 {
		return
	}
	switch plan.wireCapField {
	case "max_tool_calls":
		body["max_tool_calls"] = plan.injectCap
	case "max_uses":
		switch tools := body["tools"].(type) {
		case []any:
			if plan.toolIndex >= 0 && plan.toolIndex < len(tools) {
				if tool, ok := tools[plan.toolIndex].(map[string]any); ok && tool["type"] == plan.kind {
					tool["max_uses"] = plan.injectCap
					return
				}
			}
			for _, item := range tools {
				if tool, ok := item.(map[string]any); ok && tool["type"] == plan.kind {
					tool["max_uses"] = plan.injectCap
					return
				}
			}
		case []map[string]any:
			if plan.toolIndex >= 0 && plan.toolIndex < len(tools) && tools[plan.toolIndex]["type"] == plan.kind {
				tools[plan.toolIndex]["max_uses"] = plan.injectCap
				return
			}
			for _, tool := range tools {
				if tool["type"] == plan.kind {
					tool["max_uses"] = plan.injectCap
					return
				}
			}
		}
	}
}

// withInjectedSearchCap clones q and applies the spend-limit wire cap to both
// the deep-copied body and any already-decoded (e.g. guardrail-redacted) IR,
// clearing cached encoded plans so outbound send reflects the injected cap
// without mutating q or losing prior redactions (GUARD1b / INV-07).
func (q *modelRequest) withInjectedSearchCap(c candidate, plan hostedSearchBoundPlan) *modelRequest {
	if q == nil || !plan.active || plan.injectCap <= 0 {
		return q
	}
	out := *q
	out.body = model.DeepCopyBody(q.body)
	applyInjectedSearchCapToBody(out.body, plan)

	key := candidateTranslationKey(c)
	var baseIR *model.CanonicalRequest
	if q.irByCand != nil {
		baseIR = q.irByCand[key]
	}
	if baseIR == nil {
		baseIR = q.ir
	}
	if baseIR != nil {
		clonedIR := baseIR.Clone()
		switch plan.wireCapField {
		case "max_tool_calls":
			if clonedIR.Ext.SafeFields == nil {
				clonedIR.Ext.SafeFields = map[string]any{}
			}
			clonedIR.Ext.SafeFields["max_tool_calls"] = plan.injectCap
		case "max_uses":
			for i := range clonedIR.Tools {
				t := &clonedIR.Tools[i]
				if t.Kind == model.ToolKindWebSearch && t.Ext.SafeFields != nil && t.Ext.SafeFields["type"] == plan.kind {
					t.Ext.SafeFields["max_uses"] = plan.injectCap
					break
				}
			}
		}
		out.ir = clonedIR
		out.irByCand = map[string]*model.CanonicalRequest{key: clonedIR}
	} else {
		out.ir = nil
		out.irByCand = nil
	}
	out.plansByCand = nil
	out.translated = nil
	out.translatedByCand = nil
	out.supplierWarningsByCand = nil
	out.compatWarningsByCand = nil
	return &out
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

func resolveHostedSearchTerms(c candidate, api modelAPI, kind string) hostedSearch {
	if searchModel(c.upstream) {
		kind = automaticSearchKind
	}
	if kind == "" {
		return hostedSearch{}
	}
	directProto := c.m != nil && c.m.Upstream.Protocol == string(api)
	provesZero := directProto && standardSearchReceipt(api, kind)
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
		if api == geminiAPI && kind == "google_search" {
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
	if rule, ok := catalog.LookupHostedSearchRule(supplier, catalogID, string(api), kind); ok {
		terms.priced = true
		terms.receiptProvesZero = provesZero
		terms.currency = rule.Currency
		terms.unit = rule.Unit
		terms.rule = &rule
		terms.unitMicros = scaleSearchMicros(*rule.UnitMicros, c.billingPolicy.EffectiveFactorBPS())
	}
	return terms
}

func (q *modelRequest) searchTerms(c candidate) hostedSearch {
	return resolveHostedSearchTerms(c, q.api, q.searchKind())
}

// routeSupportsCodexWebSearch reports whether a route can accept Codex's native
// Responses web_search tool under spending limits using bounded holds.
func (g *Gateway) routeSupportsCodexWebSearch(c candidate) bool {
	publicModel := strings.TrimPrefix(strings.TrimPrefix(c.id, "model:"), "managed/")
	if c.m == nil || c.m.Upstream.Protocol != string(responsesAPI) || searchModel(c.upstream) || searchModel(publicModel) {
		return false
	}
	terms := resolveHostedSearchTerms(c, responsesAPI, "web_search")
	if !terms.priced {
		return false
	}
	catalogID := ""
	if c.revision != 0 {
		catalogID = g.describeDestination(c.m.Upstream.URL, c.upstream).CatalogID
	}
	rates := g.resolveAttemptRates(c, catalogID)
	if c.revision == 0 {
		if _, err := quota.StaticAmount(rates.static, 0, 0, 1); err != nil {
			return false
		}
	} else if rates.managed.Source == pricing.SourceUnknown {
		return false
	}
	if terms.unitMicros > 0 {
		tokenCur := cmp.Or(strings.ToUpper(strings.TrimSpace(rates.currency)), "USD")
		searchCur := cmp.Or(strings.ToUpper(strings.TrimSpace(terms.currency)), "USD")
		if tokenCur != searchCur {
			return false
		}
	}
	return true
}

func (g *Gateway) routesSupportCodexWebSearch(routes []Channel) bool {
	if len(routes) == 0 {
		return false
	}
	for _, ch := range routes {
		if !g.routeSupportsCodexWebSearch(ch.candidate("model:managed/" + ch.PublicModel)) {
			return false
		}
	}
	return true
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
