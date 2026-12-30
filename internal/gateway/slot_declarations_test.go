package gateway

import (
	"testing"

	"github.com/caoergou/tollarch/internal/model"
)

func TestSlotDeclaredToolsOnly(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     map[string]any
		declared bool
		hosted   bool
	}{
		{"empty", map[string]any{"tools": []any{}}, false, false},
		{"selector only", map[string]any{"tool_choice": "auto"}, false, false},
		{"optional search settings", map[string]any{"web_search_options": map[string]any{}}, false, true},
		{"hosted declaration", map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}, true, true},
		{"openrouter fusion tool", map[string]any{"tools": []any{map[string]any{"type": "openrouter:fusion"}}}, true, true},
		{"openrouter web plugin", map[string]any{"plugins": []any{map[string]any{"id": "web"}}}, false, true},
		{"standalone fusion plugin", map[string]any{"plugins": []any{map[string]any{"id": "fusion", "preset": "general-fast"}}}, false, false},
		{"non function declaration", map[string]any{"tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := modelRequest{body: tc.body, ir: &model.CanonicalRequest{}}
			n := q.slotNeeds(1, "", ProviderPrefs{}, false)
			if n == nil || n.Tools != tc.declared || n.Hosted != tc.hosted {
				t.Fatalf("want tools=%t hosted=%t, recorded %+v", tc.declared, tc.hosted, n)
			}
			if q.slotNeeds(0, "", ProviderPrefs{}, false) != nil {
				t.Fatal("a direct request changed the fixed name's usage")
			}
		})
	}
}
