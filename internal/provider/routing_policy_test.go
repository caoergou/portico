package provider

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestParseRoutingPolicyPositive(t *testing.T) {
	body := map[string]any{
		"model": "claude-sonnet-4-5",
		"provider": map[string]any{
			"order":           []string{"anthropic", "bedrock"},
			"ignore":          []string{"azure"},
			"allow_fallbacks": false,
		},
	}
	policy, present, err := ExtractRoutingPolicy(body)
	if err != nil || !present {
		t.Fatalf("unexpected error: present=%v err=%v", present, err)
	}
	if _, leaked := body["provider"]; leaked {
		t.Fatal("ExtractRoutingPolicy must strip provider before upstream dispatch")
	}
	if !reflect.DeepEqual(policy.Order, []string{"anthropic", "bedrock"}) ||
		!reflect.DeepEqual(policy.Ignore, []string{"azure"}) ||
		policy.AllowFallbacks == nil || *policy.AllowFallbacks {
		t.Fatalf("unexpected parsed policy: %+v", policy)
	}
	if policy.IsZero() || policy.FallbacksAllowed() || !policy.Allows("anthropic") || policy.Allows("azure") {
		t.Fatalf("unexpected helper evaluation: %+v", policy)
	}
	if policy.OrderRank("anthropic") != 0 || policy.OrderRank("bedrock") != 1 || policy.OrderRank("other") != 2 {
		t.Fatalf("unexpected OrderRank values for %+v", policy)
	}

	absentBody := map[string]any{"model": "gpt-4o"}
	absent, present, err := ExtractRoutingPolicy(absentBody)
	if err != nil || present || !absent.IsZero() || !absent.FallbacksAllowed() || !absent.Allows("openai") {
		t.Fatalf("unexpected absent policy: %+v (present=%v err=%v)", absent, present, err)
	}

	onlyOrder, err := ParseRoutingPolicyJSON([]byte(`{"only":["primary-a","primary-b"],"order":["primary-b"]}`))
	if err != nil || !onlyOrder.Allows("primary-a") || onlyOrder.Allows("backup-c") || onlyOrder.OrderRank("primary-b") != 0 {
		t.Fatalf("only+order subset failed: %+v (err=%v)", onlyOrder, err)
	}
	if err := onlyOrder.CheckPinnedProvider("primary-a"); err != nil || !reflect.DeepEqual(onlyOrder.Only, []string{"primary-a", "primary-b"}) || !onlyOrder.Allows("primary-b") {
		t.Fatalf("checking a pinned supplier changed the request policy: %+v (err=%v)", onlyOrder, err)
	}
	if emptyObj, err := ParseRoutingPolicyJSON([]byte(`{}`)); err != nil || !emptyObj.IsZero() {
		t.Fatalf("empty provider object should be allowed: %+v (err=%v)", emptyObj, err)
	}
}

func TestParseRoutingPolicyRejectsInvalidAndConflictingInputs(t *testing.T) {
	tooMany := `[`
	for i := 0; i < 33; i++ {
		if i > 0 {
			tooMany += ","
		}
		tooMany += fmt.Sprintf(`"p-%02d"`, i)
	}
	tooMany += `]`

	for _, tc := range []struct {
		name     string
		raw      string
		wantCode string
	}{
		{"only_and_ignore", `{"only":["alpha"],"ignore":["beta"]}`, "conflicting_provider_filters"},
		{"order_overlaps_ignore", `{"order":["alpha","beta"],"ignore":["beta"]}`, "conflicting_provider_filters"},
		{"order_outside_only", `{"only":["alpha"],"order":["beta"]}`, "conflicting_provider_filters"},
		{"empty_only_array", `{"only":[]}`, "empty_provider_field"},
		{"empty_ignore_array", `{"ignore":[]}`, "empty_provider_field"},
		{"empty_order_array", `{"order":[]}`, "empty_provider_field"},
		{"null_only", `{"only":null}`, "empty_provider_field"},
		{"null_allow_fallbacks", `{"allow_fallbacks":null}`, "empty_provider_field"},
		{"null_element_in_array", `{"only":["alpha",null]}`, "invalid_provider_field_type"},
		{"non_object_provider", `"openai"`, "invalid_provider_field_type"},
		{"null_provider", `null`, "invalid_provider_field_type"},
		{"wrong_allow_fallbacks_type", `{"allow_fallbacks":"false"}`, "invalid_provider_field_type"},
		{"wrong_order_type", `{"order":"anthropic"}`, "invalid_provider_field_type"},
		{"unknown_field_api_key", `{"api_key":"sk-nope"}`, "unknown_provider_field"},
		{"unknown_field_base_url", `{"base_url":"https://evil.test"}`, "unknown_provider_field"},
		{"unknown_field_quantizations", `{"quantizations":["fp8"]}`, "unknown_provider_field"},
		{"invalid_empty_id", `{"only":[""]}`, "invalid_provider_id"},
		{"invalid_whitespace_id", `{"only":[" openai"]}`, "invalid_provider_id"},
		{"invalid_slash_id", `{"only":["openai/gpt-4o"]}`, "invalid_provider_id"},
		{"invalid_wildcard_id", `{"ignore":["*"]}`, "invalid_provider_id"},
		{"invalid_uppercase_id", `{"only":["OpenAI"]}`, "invalid_provider_id"},
		{"invalid_dotted_id", `{"order":["api.openai"]}`, "invalid_provider_id"},
		{"invalid_underscore_id", `{"ignore":["open_ai"]}`, "invalid_provider_id"},
		{"invalid_short_id", `{"only":["x"]}`, "invalid_provider_id"},
		{"invalid_long_id", `{"only":["` + strings.Repeat("a", 33) + `"]}`, "invalid_provider_id"},
		{"duplicate_only", `{"only":["alpha","alpha"]}`, "duplicate_provider_entry"},
		{"too_many_entries", `{"order":` + tooMany + `}`, "too_many_provider_entries"},
		{"trailing_json", `{}{}`, "invalid_provider_field_type"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseRoutingPolicyJSON([]byte(tc.raw))
			var pe *RoutingPolicyError
			if !errors.As(err, &pe) || pe.Code != tc.wantCode {
				t.Fatalf("ParseRoutingPolicyJSON(%s) err = %v, want code %q", tc.raw, err, tc.wantCode)
			}
			// Errors name the field, never the submitted value.
			for _, echoed := range []string{"OpenAI", "api.openai", "open_ai", "sk-nope", "evil.test", "gpt-4o"} {
				if strings.Contains(tc.raw, echoed) && strings.Contains(pe.Message, echoed) {
					t.Fatalf("error echoes the submitted value %q: %q", echoed, pe.Message)
				}
			}
		})
	}

	base := RoutingPolicy{Only: []string{"primary"}}
	if err := base.CheckPinnedProvider("secondary"); err == nil {
		t.Fatal("CheckPinnedProvider should reject a supplier excluded by provider.only")
	}
}

func TestConstrainSupplierIntersectsExistingPolicy(t *testing.T) {
	allow := false
	base := RoutingPolicy{Only: []string{"primary", "backup"}, AllowFallbacks: &allow}
	constrained, err := base.ConstrainSupplier("primary")
	if err != nil || !constrained.Allows("primary") || constrained.Allows("backup") || constrained.FallbacksAllowed() {
		t.Fatalf("unexpected constrained policy: %+v (err=%v)", constrained, err)
	}
	if !base.Allows("backup") {
		t.Fatal("constraining a request mutated its original policy")
	}
	for _, policy := range []RoutingPolicy{{Only: []string{"backup"}}, {Ignore: []string{"primary"}}} {
		_, err := policy.ConstrainSupplier("primary")
		var policyErr *RoutingPolicyError
		if !errors.As(err, &policyErr) || policyErr.Code != "provider_conflict" {
			t.Fatalf("empty intersection error = %v", err)
		}
	}
}
