package catalog

import (
	"bytes"
	"encoding/json"
	"net/url"
	"testing"
	"time"
)

func TestAllHostedSearchRulesValidAndUnique(t *testing.T) {
	var file map[string]json.RawMessage
	if err := json.Unmarshal(embeddedOverlaysJSON, &file); err != nil {
		t.Fatal(err)
	}
	var strictRules []HostedSearchRule
	dec := json.NewDecoder(bytes.NewReader(file["hosted_search_rules"]))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&strictRules); err != nil {
		t.Fatalf("strict decode hosted_search_rules: %v", err)
	}
	rules := AllHostedSearchRules()
	if len(rules) == 0 || len(rules) != len(strictRules) {
		t.Fatalf("expected matching built-in hosted_search_rules, got %d vs %d", len(rules), len(strictRules))
	}
	type ruleKey struct{ provider, catalogID, protocol, tool string }
	type capSpec struct {
		wireCapField string
		defaultCap   int64
	}
	seen := map[ruleKey]bool{}
	capByTool := map[[2]string]capSpec{}
	for _, r := range rules {
		if !validHostedSearchRule(r) {
			t.Errorf("invalid hosted search rule: %+v", r)
		}
		if r.WireCapField != "" && r.WireCapField != "max_uses" && r.WireCapField != "max_tool_calls" {
			t.Errorf("unexpected wire_cap_field %q in %+v", r.WireCapField, r)
		}
		if r.DefaultCap <= 0 {
			t.Errorf("expected positive default_cap in %+v", r)
		}
		source, err := url.Parse(r.SourceURL)
		named := err == nil && source.Scheme == "https" && source.Hostname() != ""
		if _, err := time.Parse(time.DateOnly, r.ReadOn); err != nil || !named {
			t.Errorf("hosted search rule invalid provenance: source=%q read_on=%q", r.SourceURL, r.ReadOn)
		}
		cats := r.CatalogIDs
		if len(cats) == 0 {
			cats = []string{""}
		}
		for _, cat := range cats {
			for _, tool := range r.Tools {
				k := ruleKey{r.Provider, cat, r.Protocol, tool}
				if seen[k] {
					t.Errorf("duplicate hosted search rule key: %+v", k)
				}
				seen[k] = true
				tk := [2]string{r.Protocol, tool}
				spec := capSpec{wireCapField: r.WireCapField, defaultCap: r.DefaultCap}
				if prev, exists := capByTool[tk]; exists && prev != spec {
					t.Errorf("cap spec mismatch for %v: got %+v, prev %+v", tk, spec, prev)
				}
				capByTool[tk] = spec
			}
		}
	}
}

func TestLookupHostedSearchRule(t *testing.T) {
	for _, tc := range []struct {
		name      string
		provider  string
		catalogID string
		protocol  string
		tool      string
		wantOK    bool
		wantCur   string
		wantUnit  string
		wantMicro int64
		wantCap   string
	}{
		{"anthropic 20250305", "anthropic", "", "anthropic", "web_search_20250305", true, "USD", "per_call", 10000, "max_uses"},
		{"anthropic 20260209", "anthropic", "", "anthropic", "web_search_20260209", true, "USD", "per_call", 10000, "max_uses"},
		{"anthropic 20260318", "anthropic", "", "anthropic", "web_search_20260318", true, "USD", "per_call", 10000, "max_uses"},
		{"anthropic unknown", "anthropic", "", "anthropic", "web_search_20990101", false, "", "", 0, ""},
		{"anthropic preview", "anthropic", "", "anthropic", "web_search_preview", false, "", "", 0, ""},
		{"openai responses", "openai", "", "openai-responses", "web_search", true, "USD", "per_call", 10000, "max_tool_calls"},
		{"openai chat wrong protocol", "openai", "", "openai-chat", "web_search", false, "", "", 0, ""},
		{"deepseek explicit zero", "deepseek", "", "openai-responses", "web_search", true, "USD", "per_call", 0, "max_tool_calls"},
		{"gemini google_search", "gemini", "google", "gemini", "google_search", true, "USD", "per_query", 14000, ""},
		{"gemini retrieval unpriced", "gemini", "google", "gemini", "google_search_retrieval", false, "", "", 0, ""},
		{"qwen china enable_search", "qwen", "alibaba-cn", "openai-chat", "enable_search", true, "CNY", "per_call", 4000, ""},
		{"qwen coding plan china", "qwen", "alibaba-coding-plan-cn", "openai-chat", "enable_search", true, "CNY", "per_call", 4000, ""},
		{"qwen global unpriced", "qwen", "alibaba", "openai-chat", "enable_search", false, "", "", 0, ""},
		{"qwen missing catalog id", "qwen", "", "openai-chat", "enable_search", false, "", "", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := LookupHostedSearchRule(tc.provider, tc.catalogID, tc.protocol, tc.tool)
			if ok != tc.wantOK {
				t.Fatalf("ok=%t, want %t (rule=%+v)", ok, tc.wantOK, got)
			}
			if !ok {
				return
			}
			if got.Currency != tc.wantCur || got.Unit != tc.wantUnit || *got.UnitMicros != tc.wantMicro || got.WireCapField != tc.wantCap {
				t.Fatalf("got %+v (unitMicros=%d), want cur=%s unit=%s micros=%d cap=%s", got, *got.UnitMicros, tc.wantCur, tc.wantUnit, tc.wantMicro, tc.wantCap)
			}
		})
	}

	// Returned rules must be detached copies so caller mutations cannot corrupt the singleton.
	got, ok := LookupHostedSearchRule("qwen", "alibaba-cn", "openai-chat", "enable_search")
	if !ok {
		t.Fatal("expected qwen rule")
	}
	*got.UnitMicros = 999999
	got.CatalogIDs[0] = "tampered"
	got.Tools[0] = "tampered"
	again, ok := LookupHostedSearchRule("qwen", "alibaba-cn", "openai-chat", "enable_search")
	if !ok || *again.UnitMicros != 4000 || again.CatalogIDs[0] != "alibaba-cn" || again.Tools[0] != "enable_search" {
		t.Fatalf("singleton mutated: %+v", again)
	}

	for _, tc := range []struct {
		protocol string
		tool     string
		want     bool
	}{
		{"anthropic", "web_search_20260318", true},
		{"anthropic", "web_search_20990101", false},
		{"openai-responses", "web_search", true},
		{"openai-responses", "web_search_preview", false},
		{"gemini", "google_search", true},
		{"gemini", "google_search_retrieval", false},
		{"openai-chat", "enable_search", true},
	} {
		if got := HasRecognizedHostedSearchTool(tc.protocol, tc.tool); got != tc.want {
			t.Errorf("HasRecognizedHostedSearchTool(%q, %q) = %t, want %t", tc.protocol, tc.tool, got, tc.want)
		}
	}

	for _, tc := range []struct {
		protocol string
		tool     string
		wantCap  string
		wantDef  int64
		wantOK   bool
	}{
		{"anthropic", "web_search_20250305", "max_uses", 8, true},
		{"anthropic", "web_search_20260209", "max_uses", 8, true},
		{"anthropic", "web_search_20260318", "max_uses", 8, true},
		{"openai-responses", "web_search", "max_tool_calls", 8, true},
		{"gemini", "google_search", "", 10, true},
		{"openai-chat", "enable_search", "", 10, true},
		{"anthropic", "web_search_preview", "", 0, false},
		{"openai-chat", "other", "", 0, false},
		{"openai-chat", "web_search", "", 0, false},
	} {
		gotCap, gotDef, gotOK := HostedSearchCapSpec(tc.protocol, tc.tool)
		if gotCap != tc.wantCap || gotDef != tc.wantDef || gotOK != tc.wantOK {
			t.Errorf("HostedSearchCapSpec(%q, %q) = (%q, %d, %t), want (%q, %d, %t)",
				tc.protocol, tc.tool, gotCap, gotDef, gotOK, tc.wantCap, tc.wantDef, tc.wantOK)
		}
	}
}
