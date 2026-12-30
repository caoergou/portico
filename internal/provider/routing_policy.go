package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
)

const maxRoutingEntries = 32

// Provider IDs use the same format as the supplier ID stored on an account.
var routingTargetPattern = regexp.MustCompile(`^[a-z0-9-]{2,32}$`)

// RoutingPolicy represents the OpenRouter-compatible "provider" routing preferences
// subset accepted on inference requests and consumed by the model router.
type RoutingPolicy struct {
	Order          []string `json:"order,omitempty"`
	Only           []string `json:"only,omitempty"`
	Ignore         []string `json:"ignore,omitempty"`
	AllowFallbacks *bool    `json:"allow_fallbacks,omitempty"`
}

// RoutingPolicyError provides structured 400 validation details for invalid "provider" objects.
type RoutingPolicyError struct {
	Code    string `json:"code"`
	Field   string `json:"field,omitempty"`
	Message string `json:"message"`
}

func (e *RoutingPolicyError) Error() string {
	if e == nil {
		return ""
	}
	if e.Field != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// ExtractRoutingPolicy removes any "provider" routing object from a decoded request body
// and parses/validates it. Returning false means the field was absent.
func ExtractRoutingPolicy(body map[string]any) (RoutingPolicy, bool, error) {
	if body == nil {
		return RoutingPolicy{}, false, nil
	}
	rawVal, ok := body["provider"]
	if !ok {
		return RoutingPolicy{}, false, nil
	}
	delete(body, "provider") // Tollarch control field; never forward upstream.
	raw, err := json.Marshal(rawVal)
	if err != nil {
		return RoutingPolicy{}, true, &RoutingPolicyError{
			Code: "invalid_provider_field_type", Field: "provider", Message: "provider must be a JSON object",
		}
	}
	policy, err := ParseRoutingPolicyJSON(raw)
	return policy, true, err
}

// ParseRoutingPolicyJSON strictly parses and validates an OpenRouter-compatible "provider" JSON object.
func ParseRoutingPolicyJSON(raw []byte) (RoutingPolicy, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return RoutingPolicy{}, &RoutingPolicyError{
			Code: "invalid_provider_field_type", Field: "provider", Message: "provider must be a JSON object",
		}
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	var fields map[string]json.RawMessage
	if err := dec.Decode(&fields); err != nil || fields == nil {
		return RoutingPolicy{}, &RoutingPolicyError{
			Code: "invalid_provider_field_type", Field: "provider", Message: "provider must be a JSON object",
		}
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return RoutingPolicy{}, &RoutingPolicyError{
			Code: "invalid_provider_field_type", Field: "provider", Message: "provider must contain a single JSON object",
		}
	}

	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var policy RoutingPolicy
	for _, k := range keys {
		val := bytes.TrimSpace(fields[k])
		switch k {
		case "order", "only", "ignore":
			list, err := parseTargetList("provider."+k, val)
			if err != nil {
				return RoutingPolicy{}, err
			}
			switch k {
			case "order":
				policy.Order = list
			case "only":
				policy.Only = list
			case "ignore":
				policy.Ignore = list
			}
		case "allow_fallbacks":
			if bytes.Equal(val, []byte("null")) {
				return RoutingPolicy{}, &RoutingPolicyError{
					Code: "empty_provider_field", Field: "provider.allow_fallbacks", Message: "allow_fallbacks must not be null",
				}
			}
			var allow bool
			if err := json.Unmarshal(val, &allow); err != nil {
				return RoutingPolicy{}, &RoutingPolicyError{
					Code: "invalid_provider_field_type", Field: "provider.allow_fallbacks", Message: "allow_fallbacks must be a boolean",
				}
			}
			policy.AllowFallbacks = &allow
		default:
			return RoutingPolicy{}, &RoutingPolicyError{
				Code: "unknown_provider_field", Field: "provider." + k, Message: fmt.Sprintf("unsupported provider routing field %q", k),
			}
		}
	}
	if err := policy.Validate(); err != nil {
		return RoutingPolicy{}, err
	}
	return policy, nil
}

func parseTargetList(field string, val []byte) ([]string, error) {
	if bytes.Equal(val, []byte("null")) {
		return nil, &RoutingPolicyError{
			Code: "empty_provider_field", Field: field, Message: field + " must not be null",
		}
	}
	var rawItems []json.RawMessage
	if err := json.Unmarshal(val, &rawItems); err != nil || rawItems == nil {
		return nil, &RoutingPolicyError{
			Code: "invalid_provider_field_type", Field: field, Message: field + " must be an array of strings",
		}
	}
	if len(rawItems) == 0 {
		return nil, &RoutingPolicyError{
			Code: "empty_provider_field", Field: field, Message: field + " must contain at least one entry when set",
		}
	}
	if len(rawItems) > maxRoutingEntries {
		return nil, &RoutingPolicyError{
			Code: "too_many_provider_entries", Field: field, Message: fmt.Sprintf("%s exceeds maximum of %d entries", field, maxRoutingEntries),
		}
	}
	out := make([]string, 0, len(rawItems))
	for _, rawItem := range rawItems {
		item := bytes.TrimSpace(rawItem)
		if bytes.Equal(item, []byte("null")) {
			return nil, &RoutingPolicyError{
				Code: "invalid_provider_field_type", Field: field, Message: field + " entries must be strings",
			}
		}
		var s string
		if err := json.Unmarshal(item, &s); err != nil {
			return nil, &RoutingPolicyError{
				Code: "invalid_provider_field_type", Field: field, Message: field + " entries must be strings",
			}
		}
		out = append(out, s)
	}
	return out, nil
}

// Validate checks target identifier formatting, duplicates, and cross-field conflicts.
func (p RoutingPolicy) Validate() error {
	for _, list := range []struct {
		field string
		items []string
	}{
		{"provider.order", p.Order},
		{"provider.only", p.Only},
		{"provider.ignore", p.Ignore},
	} {
		if err := validateTargetSlice(list.field, list.items); err != nil {
			return err
		}
	}
	if len(p.Only) > 0 && len(p.Ignore) > 0 {
		return &RoutingPolicyError{
			Code: "conflicting_provider_filters", Field: "provider.only", Message: "only and ignore are mutually exclusive",
		}
	}
	for _, id := range p.Order {
		if slices.Contains(p.Ignore, id) {
			return &RoutingPolicyError{
				Code: "conflicting_provider_filters", Field: "provider.order", Message: "an ordered provider cannot also appear in ignore",
			}
		}
		if len(p.Only) > 0 && !slices.Contains(p.Only, id) {
			return &RoutingPolicyError{
				Code: "conflicting_provider_filters", Field: "provider.order", Message: "an ordered provider is excluded by only",
			}
		}
	}
	return nil
}

func validateTargetSlice(field string, items []string) error {
	if items == nil {
		return nil
	}
	if len(items) == 0 {
		return &RoutingPolicyError{
			Code: "empty_provider_field", Field: field, Message: field + " must contain at least one entry when set",
		}
	}
	if len(items) > maxRoutingEntries {
		return &RoutingPolicyError{
			Code: "too_many_provider_entries", Field: field, Message: fmt.Sprintf("%s exceeds maximum of %d entries", field, maxRoutingEntries),
		}
	}
	seen := make(map[string]struct{}, len(items))
	for _, id := range items {
		if !routingTargetPattern.MatchString(id) {
			return &RoutingPolicyError{
				Code: "invalid_provider_id", Field: field, Message: field + " entries must be provider IDs of 2 to 32 lowercase letters, digits or hyphens",
			}
		}
		if _, dup := seen[id]; dup {
			return &RoutingPolicyError{
				Code: "duplicate_provider_entry", Field: field, Message: "duplicate provider ID",
			}
		}
		seen[id] = struct{}{}
	}
	return nil
}

// IsZero reports whether no routing preferences were supplied.
func (p RoutingPolicy) IsZero() bool {
	return len(p.Order) == 0 && len(p.Only) == 0 && len(p.Ignore) == 0 && p.AllowFallbacks == nil
}

// Allows reports whether id passes the policy's only/ignore filter.
func (p RoutingPolicy) Allows(id string) bool {
	if len(p.Only) > 0 {
		return slices.Contains(p.Only, id)
	}
	if len(p.Ignore) > 0 {
		return !slices.Contains(p.Ignore, id)
	}
	return true
}

// ConstrainSupplier intersects the request filters with a supplier named in
// the model reference. The existing Allows method remains the only filter.
func (p RoutingPolicy) ConstrainSupplier(supplier string) (RoutingPolicy, error) {
	if supplier == "" {
		return p, nil
	}
	if !p.Allows(supplier) {
		return p, &RoutingPolicyError{
			Code: "provider_conflict", Message: "the supplier named in the model conflicts with the provider routing policy",
		}
	}
	p.Only = []string{supplier}
	return p, nil
}

// FallbacksAllowed reports whether fallback attempts are permitted (defaults to true).
func (p RoutingPolicy) FallbacksAllowed() bool {
	return p.AllowFallbacks == nil || *p.AllowFallbacks
}

// OrderRank returns the 0-based preference index for id, or len(Order) when unlisted.
func (p RoutingPolicy) OrderRank(id string) int {
	if idx := slices.Index(p.Order, id); idx >= 0 {
		return idx
	}
	return len(p.Order)
}

// CheckPinnedProvider checks that the supplier of a pinned deployment is allowed.
func (p RoutingPolicy) CheckPinnedProvider(id string) error {
	if !p.Allows(id) {
		return &RoutingPolicyError{
			Code: "conflicting_provider_filters", Field: "X-Tollarch-Channel", Message: "the pinned deployment conflicts with the provider routing filter",
		}
	}
	return nil
}
