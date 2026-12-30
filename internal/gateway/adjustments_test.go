package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func TestRowAdjustmentsStayWithTheirCall(t *testing.T) {
	first := []string{"renamed max_tokens to max_completion_tokens", " compat:auto_stripped_disabled_param:temperature ", "compat:auto_stripped_disabled_param:top_p",
		"something new", "compat:auto_stripped_vendor_param:context_management", "guardrail:off:0"}
	row := meter.Row{Attempts: []meter.Attempt{
		{AccountName: "East", Warnings: first}, {AccountName: "East", Warnings: first},
		{AccountName: "West", Warnings: []string{"compat:stripped_unsupported_cache_control"}},
		{AccountName: "Native", Warnings: []string{"guardrail:off:0"}},
	}}
	want := []callAdjustments{
		{"East", []adjustment{
			{"history_trimming", effectCost, []string{"context_management"}, []string{"auto_stripped_vendor_param:context_management"}},
			{"unsupported_setting", effectAnswer, []string{"temperature", "top_p"}, []string{"auto_stripped_disabled_param:temperature", "auto_stripped_disabled_param:top_p"}},
			{"other", effectUnknown, nil, []string{"something new"}},
			{"renamed", effectNone, []string{"max_tokens → max_completion_tokens"}, []string{"renamed max_tokens to max_completion_tokens"}},
		}},
		{"West", []adjustment{{"cache_markers", effectCost, nil, []string{"stripped_unsupported_cache_control"}}}},
	}
	if got := rowAdjustments(row); !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

// adjustmentCases has every text the gateway can record, with values filled in.
var adjustmentCases = map[string][3]string{
	"stripped_unsupported_cache_control":                                                                            {"cache_markers", effectCost, ""},
	"stripped_unsupported_cache_ttl":                                                                                {"cache_lifetime", effectCost, ""},
	"auto_stripped_sampling_params_for_thinking":                                                                    {"sampling_thinking", effectAnswer, ""},
	"stripped_foreign_reasoning_envelope":                                                                           {"earlier_thinking", effectAnswer, ""},
	"downgraded_incompatible_strict_schema":                                                                         {"strict_schema", effectAnswer, ""},
	"auto_stripped_vendor_param:anthropic-beta":                                                                     {"beta_header", effectNone, "anthropic-beta"},
	"auto_stripped_vendor_param:context_management":                                                                 {"history_trimming", effectCost, "context_management"},
	"auto_stripped_vendor_param:trace_tag":                                                                          {"unsupported_setting", effectAnswer, "trace_tag"},
	"auto_stripped_disabled_param:temperature":                                                                      {"unsupported_setting", effectAnswer, "temperature"},
	"renamed max_tokens to max_completion_tokens":                                                                   {"renamed", effectNone, "max_tokens → max_completion_tokens"},
	"renamed max_completion_tokens to max_tokens":                                                                   {"renamed", effectNone, "max_completion_tokens → max_tokens"},
	"stripped redundant tool_choice=auto on Responses endpoint":                                                     {"redundant", effectNone, "tool_choice=auto"},
	"stripped unsupported parallel_tool_calls on Responses endpoint":                                                {"unsupported_setting", effectAnswer, "parallel_tool_calls"},
	"stripped non-1.0 temperature (thinking model requires fixed temperature=1.0)":                                  {"sampling_thinking", effectAnswer, "temperature"},
	"stripped unsupported thinking token budget":                                                                    {"thinking_budget", effectAnswer, ""},
	"stripped unsupported thinking/budget parameters":                                                               {"thinking_unsupported", effectAnswer, ""},
	"stripped unsupported reasoning_effort, thinking (model always thinks without effort levels)":                   {"thinking_unsupported", effectAnswer, ""},
	"stripped unsupported reasoning_effort, thinking (model always thinks without effort or token budget controls)": {"thinking_unsupported", effectAnswer, ""},
	"enabled reasoning_split=true and stripped unsupported reasoning_effort":                                        {"thinking_unsupported", effectAnswer, ""},
	"enabled reasoning_split=true for separated reasoning_details output":                                           {"thinking_separate", effectNone, ""},
	"enabled reasoning_split=true and rewrote reasoning_effort=minimal to low":                                      {"thinking_translated", effectAnswer, "minimal → low"},
	"disabled thinking because prior assistant reasoning_content could not be restored":                             {"thinking_off", effectAnswer, ""},
	// Off stays off, and the same budget or level stays the same.
	"rewrote reasoning controls to thinking.type=disabled":                                                    {"thinking_same", effectNone, ""},
	"rewrote reasoning controls to enable_thinking=false":                                                     {"thinking_same", effectNone, ""},
	"rewrote reasoning controls to enable_thinking=true, thinking_budget=4096":                                {"thinking_same", effectNone, ""},
	"normalized reasoning controls to reasoning_effort=high":                                                  {"thinking_same", effectNone, ""},
	"rewrote reasoning_effort=low to enable_thinking=true, reasoning_effort=low":                              {"thinking_same", effectNone, "low"},
	"rewrote reasoning_effort=high to thinking.type=enabled, reasoning_effort=high":                           {"thinking_same", effectNone, "high"},
	"rewrote reasoning_effort=xhigh to thinking.type=enabled, reasoning_effort=max":                           {"thinking_translated", effectAnswer, "xhigh → max"},
	"rewrote reasoning_effort=medium to high":                                                                 {"thinking_translated", effectAnswer, "medium → high"},
	"rewrote reasoning_effort=high to enable_thinking=true, thinking_budget=8192":                             {"thinking_translated", effectAnswer, "high → thinking_budget=8192"},
	"rewrote reasoning_effort=low to enable_thinking=true (omitted thinking_budget=2048 >= token limit 1500)": {"thinking_translated", effectAnswer, "low → enable_thinking=true"},
	"rewrote reasoning_effort=minimal to thinking.type=disabled":                                              {"thinking_too_low", effectAnswer, "minimal"},
	"rewrote reasoning controls to thinking.type=enabled":                                                     {"thinking_translated", effectAnswer, ""},
	"rewrote reasoning controls to enable_thinking=true":                                                      {"thinking_translated", effectAnswer, ""},
}

func TestClassifyAdjustment(t *testing.T) {
	for text, want := range adjustmentCases {
		kind, name := classifyAdjustment(text)
		if got := [3]string{kind, adjustmentEffects[kind], name}; got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
		// The texts travel in response headers before they are recorded.
		hdr := http.Header{}
		if strings.Contains(text, " ") {
			model.AddSupplierWarnings(hdr, text)
		} else {
			model.AddCompatWarnings(hdr, text)
		}
		if got := slices.Concat(model.ExtractSupplierWarnings(hdr), model.ExtractCompatWarnings(hdr)); !slices.Equal(got, []string{text}) {
			t.Errorf("%q changed on the way through the headers: %q", text, got)
		}
	}
	for _, text := range []string{"stripped unsupported seed", "rewrote reasoning controls to something else", "clamped max_tokens"} {
		if kind, _ := classifyAdjustment(text); kind != "other" {
			t.Errorf("%q was taken for %s", text, kind)
		}
	}
}

// Every text is read from the source, so a new one fails here until it has a
// case above.
func TestEveryAdjustmentTextHasACase(t *testing.T) {
	verb := regexp.MustCompile(`%[sdv]`)
	found := 0
	collect := func(pattern, glob string) {
		re, before := regexp.MustCompile(pattern), found
		files, _ := filepath.Glob(glob)
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range re.FindAllStringSubmatch(string(raw), -1) {
				found++
				parts := verb.Split(m[1], -1)
				for i := range parts {
					parts[i] = regexp.QuoteMeta(parts[i])
				}
				shape := "^" + strings.Join(parts, ".+")
				if !strings.HasSuffix(m[1], ":") {
					shape += "$"
				}
				covered := false
				for text := range adjustmentCases {
					covered = covered || regexp.MustCompile(shape).MatchString(text)
				}
				if !covered {
					t.Errorf("%s records %q, which has no case", filepath.Base(file), m[1])
				}
			}
		}
		if found == before {
			t.Errorf("no text found by %s", pattern)
		}
	}
	collect(`(?m)^\s*Warn\w+\s*=\s*"([^"]+)"`, "../model/*.go")
	collect(`appendWarn\(\w+, (?:fmt\.Sprintf\()?"([^"]+)"`, "../provider/*.go")
	collect(`strippedBudgetNote = "([^"]+)"`, "../provider/*.go")
	collect(`return \[\]string\{"([^"]+)"\}, nil`, "../provider/*.go")
	collect(`return "([^"]+)", true\n`, "../provider/*.go")
	// Provider rules add notes only in the ways read above.
	files, _ := filepath.Glob("../provider/*.go")
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(file, "_test.go") && regexp.MustCompile(`warnings = append\(`).Match(raw) {
			t.Errorf("%s adds a note without appendWarn", filepath.Base(file))
		}
	}
}

func TestEveryAdjustmentIsExplained(t *testing.T) {
	raw, err := os.ReadFile("../../web/src/i18n/adjustments.ts")
	if err != nil {
		t.Fatal(err)
	}
	english, chinese, ok := strings.Cut(string(raw), "export const zhCN")
	if !ok {
		t.Fatal("adjustments.ts has no Chinese section")
	}
	for kind, effect := range adjustmentEffects {
		for _, key := range []string{"adjust." + kind, "adjust." + kind + ".why", "adjust.effect." + effect} {
			line := regexp.MustCompile(`(?m)^\s*"` + regexp.QuoteMeta(key) + `": "[^"]+`)
			for language, text := range map[string]string{"English": english, "Chinese": chinese} {
				if !line.MatchString(text) {
					t.Errorf("%s has no %s text", key, language)
				}
			}
		}
	}
}

func TestRequestRecordCarriesAdjustmentsAndSaving(t *testing.T) {
	e := limitsFixture(t)
	dims := []meter.Dim{{Dim: "input_tokens", Quantity: 10, UnitPrice: 3e-6, Currency: "USD", Cost: 3e-5}, {Dim: "cache_read_tokens", Quantity: 100, UnitPrice: 3e-7, Currency: "USD", Cost: 3e-5}}
	cost := int64(60)
	if err := e.g.Ledger.Record(meter.Row{Time: time.Now().UTC(), RequestID: "0123456789abcdef", User: "bob", Capability: "model:pool", RequestedModel: "pool", Status: "ok", Microdollars: &cost, PriceSource: "rate_card", Dims: dims,
		Attempts: []meter.Attempt{{ID: "a", Status: "ok", AccountName: "East", Dims: dims, Warnings: []string{"compat:stripped_unsupported_cache_control"}}}}); err != nil {
		t.Fatal(err)
	}
	w := limitsResponse(e, http.MethodGet, "/admin/api/audit?request_id=0123456789abcdef", "alice", "", "")
	var compact bytes.Buffer
	_ = json.Compact(&compact, w.Body.Bytes())
	if body := compact.String(); !strings.Contains(body, `"adjustments":[{"account":"East","items":[{"kind":"cache_markers","effect":"cost","codes":["stripped_unsupported_cache_control"]}]}]`) || !strings.Contains(body, `"cache_saved":{"USD":0.00027}`) {
		t.Fatalf("request record: %d %s", w.Code, body)
	}
}

func TestAttemptCompatWarningsAllLines(t *testing.T) {
	const key = "X-Tollarch-Compat-Warnings"
	src := http.Header{key: {" third, first ", "Fourth, fourth,,third"}}
	dst := http.Header{key: {" first, ", "second, first"}}
	model.AddSupplierWarnings(src, "enabled reasoning_split=true, other changes")
	src.Set("X-Tollarch-Provider", "private")
	src.Set("X-Tollarch-Request-Id", "request")
	before := src.Clone()
	copyAttemptResponseHeaders(nil, src, false)
	copyAttemptResponseHeaders(dst, src, false)
	if got := dst.Values(key); !slices.Equal(got, []string{"first,second,third,Fourth,fourth"}) {
		t.Errorf("compat warnings = %q", got)
	}
	if got := model.ExtractSupplierWarnings(dst); !slices.Equal(got, []string{"enabled separated reasoning output, other changes"}) {
		t.Errorf("supplier warnings = %q", got)
	}
	if dst.Get("X-Tollarch-Provider") != "" || dst.Get("X-Tollarch-Request-Id") != "request" || !reflect.DeepEqual(src, before) {
		t.Error("copy changed the source, exposed the provider or lost the request ID")
	}
}
