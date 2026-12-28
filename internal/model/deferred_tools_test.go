package model

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// The shapes Claude Code sends when it searches for tools: a placeholder that is
// never loaded, then the found tool together with a reference to it.
func toolSearchBody(t *testing.T, found bool) map[string]any {
	t.Helper()
	body := `{"model":"m","max_tokens":64,"tools":[
		{"name":"ToolSearch","description":"d","input_schema":{"type":"object"}},
		{"name":"Placeholder","description":"d","input_schema":{"type":"object"},"defer_loading":true}FOUND],
		"messages":[{"role":"user","content":"hi"}HISTORY]}`
	tool, history := "", ""
	if found {
		tool = `,{"name":"mcp__t__seven","description":"d","input_schema":{"type":"object"},"defer_loading":true}`
		history = `,{"role":"assistant","content":[{"type":"tool_use","id":"toolu_A","name":"ToolSearch","input":{"query":"seven"}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_A","content":[{"type":"tool_reference","tool_name":"mcp__t__seven"}]}]}`
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(strings.NewReplacer("FOUND", tool, "HISTORY", history).Replace(body)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func encodeToolSearch(t *testing.T, body map[string]any, target Protocol) (string, error) {
	t.Helper()
	ir, err := DecodeCanonicalRequest(ProtocolMessages, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	codec, _ := LookupProtocolCodec(target)
	plan, err := codec.EncodeRequest(ir, IREncodeOptions{UpstreamModel: "up", FallbackMaxTokens: 64})
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(plan.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), nil
}

func TestDeferredToolsReachOtherProtocolsOnlyOnceFound(t *testing.T) {
	for _, target := range []Protocol{ProtocolChat, ProtocolResponses, ProtocolGemini} {
		t.Run(string(target), func(t *testing.T) {
			first, err := encodeToolSearch(t, toolSearchBody(t, false), target)
			if err != nil {
				t.Fatal(err)
			}
			second, err := encodeToolSearch(t, toolSearchBody(t, true), target)
			if err != nil {
				t.Fatal(err)
			}
			for name, wire := range map[string]string{"first": first, "second": second} {
				if !strings.Contains(wire, `"ToolSearch"`) || strings.Contains(wire, "Placeholder") || strings.Contains(wire, "defer_loading") {
					t.Fatalf("%s request offers the wrong tools: %s", name, wire)
				}
			}
			if strings.Contains(first, "seven") {
				t.Fatalf("a tool was offered before it was found: %s", first)
			}
			if !strings.Contains(second, `"name":"mcp__t__seven"`) || !strings.Contains(second, "Tool mcp__t__seven is now available.") {
				t.Fatalf("the found tool or its reference is missing: %s", second)
			}
		})
	}
}

func TestDeferredToolsStayUnchangedForAnthropic(t *testing.T) {
	wire, err := encodeToolSearch(t, toolSearchBody(t, true), ProtocolMessages)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(wire, `"defer_loading":true`) != 2 || !strings.Contains(wire, `{"tool_name":"mcp__t__seven","type":"tool_reference"}`) {
		t.Fatalf("tool search changed on the way to Anthropic: %s", wire)
	}
}

func TestDeferredToolBoundaries(t *testing.T) {
	forced := toolSearchBody(t, false)
	forced["tool_choice"] = map[string]any{"type": "tool", "name": "Placeholder"}
	if wire, err := encodeToolSearch(t, forced, ProtocolChat); err != nil || strings.Count(wire, `"Placeholder"`) != 2 {
		t.Fatalf("a forced tool must be offered: %s %v", wire, err)
	}
	hidden := toolSearchBody(t, false)
	hidden["tools"] = hidden["tools"].([]any)[1:]
	if _, err := encodeToolSearch(t, hidden, ProtocolChat); !errors.Is(err, ErrRequestTranslation) {
		t.Fatalf("a request whose tools are all deferred must be refused, got %v", err)
	}
	invalid := toolSearchBody(t, false)
	invalid["tools"].([]any)[1].(map[string]any)["defer_loading"] = "yes"
	if _, err := DecodeCanonicalRequest(ProtocolMessages, invalid, nil, IRDecodeOptions{}); !errors.Is(err, ErrRequestTranslation) {
		t.Fatalf("defer_loading must be a boolean, got %v", err)
	}
}
