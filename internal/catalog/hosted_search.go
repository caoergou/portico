package catalog

import (
	"slices"
	"strings"
)

// HostedSearchRule declares the published per-call or per-query fee for one
// provider-hosted search tool on a verified direct supplier endpoint.
// UnitMicros == nil means unknown; *UnitMicros == 0 is an explicit free rate.
type HostedSearchRule struct {
	Provider     string   `json:"provider"`
	CatalogIDs   []string `json:"catalog_ids,omitempty"`
	Protocol     string   `json:"protocol"`
	Tools        []string `json:"tools"`
	Unit         string   `json:"unit"`
	Currency     string   `json:"currency"`
	UnitMicros   *int64   `json:"unit_micros"`
	WireCapField string   `json:"wire_cap_field,omitempty"`
	DefaultCap   int64    `json:"default_cap,omitempty"`
	SourceURL    string   `json:"source_url,omitempty"`
	ReadOn       string   `json:"read_on,omitempty"`
}

func cloneHostedSearchRule(r HostedSearchRule) HostedSearchRule {
	r.CatalogIDs = slices.Clone(r.CatalogIDs)
	r.Tools = slices.Clone(r.Tools)
	r.UnitMicros = cloneInt64Ptr(r.UnitMicros)
	return r
}

func validSearchCurrency(code string) bool {
	if len(code) != 3 {
		return false
	}
	for i := 0; i < 3; i++ {
		if code[i] < 'A' || code[i] > 'Z' {
			return false
		}
	}
	return true
}

func validHostedSearchRule(r HostedSearchRule) bool {
	if strings.TrimSpace(r.Provider) == "" || strings.TrimSpace(r.Protocol) == "" || len(r.Tools) == 0 {
		return false
	}
	if r.Unit != "per_call" && r.Unit != "per_query" {
		return false
	}
	if !validSearchCurrency(r.Currency) {
		return false
	}
	if r.WireCapField != "" && r.WireCapField != "max_uses" && r.WireCapField != "max_tool_calls" {
		return false
	}
	if r.DefaultCap < 0 {
		return false
	}
	return r.UnitMicros != nil && *r.UnitMicros >= 0
}

// AllHostedSearchRules returns deep copies of every built-in hosted search
// pricing rule so callers cannot mutate the shared overlay singleton.
func AllHostedSearchRules() []HostedSearchRule {
	rules := builtinOverlays().HostedSearchRules
	if len(rules) == 0 {
		return nil
	}
	out := make([]HostedSearchRule, len(rules))
	for i, r := range rules {
		out[i] = cloneHostedSearchRule(r)
	}
	return out
}

// LookupHostedSearchRule finds the declared pricing rule for a built-in search
// tool on a verified direct supplier endpoint. A rule naming specific
// catalog_ids takes precedence over a generic rule without catalog_ids.
func LookupHostedSearchRule(providerID, catalogID, protocol, tool string) (HostedSearchRule, bool) {
	providerID = strings.TrimSpace(providerID)
	catalogID = strings.TrimSpace(catalogID)
	protocol = strings.TrimSpace(protocol)
	tool = strings.TrimSpace(tool)
	if providerID == "" || protocol == "" || tool == "" {
		return HostedSearchRule{}, false
	}
	var fallback *HostedSearchRule
	rules := builtinOverlays().HostedSearchRules
	for i := range rules {
		r := &rules[i]
		if !validHostedSearchRule(*r) {
			continue
		}
		if r.Provider != providerID || r.Protocol != protocol || !slices.Contains(r.Tools, tool) {
			continue
		}
		if len(r.CatalogIDs) > 0 {
			if catalogID != "" && slices.Contains(r.CatalogIDs, catalogID) {
				return cloneHostedSearchRule(*r), true
			}
			continue
		}
		if fallback == nil {
			fallback = r
		}
	}
	if fallback == nil {
		return HostedSearchRule{}, false
	}
	return cloneHostedSearchRule(*fallback), true
}

// HostedSearchCapSpec returns the wire cap field and default cap for a
// recognized built-in hosted search tool on protocol.
func HostedSearchCapSpec(protocol, tool string) (wireCapField string, defaultCap int64, ok bool) {
	protocol = strings.TrimSpace(protocol)
	tool = strings.TrimSpace(tool)
	if protocol == "" || tool == "" {
		return "", 0, false
	}
	for _, r := range builtinOverlays().HostedSearchRules {
		if validHostedSearchRule(r) && r.Protocol == protocol && slices.Contains(r.Tools, tool) {
			return r.WireCapField, r.DefaultCap, true
		}
	}
	return "", 0, false
}

// HasRecognizedHostedSearchTool reports whether protocol and tool match at
// least one valid built-in hosted search pricing rule.
func HasRecognizedHostedSearchTool(protocol, tool string) bool {
	_, _, ok := HostedSearchCapSpec(protocol, tool)
	return ok
}
