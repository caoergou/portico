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
	}{
		{"empty", map[string]any{"tools": []any{}}, false},
		{"selector only", map[string]any{"tool_choice": "auto"}, false},
		{"optional search settings", map[string]any{"web_search_options": map[string]any{}}, false},
		{"hosted declaration", map[string]any{"tools": []any{map[string]any{"type": "web_search"}}}, true},
		{"non function declaration", map[string]any{"tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			q := modelRequest{body: tc.body, ir: &model.CanonicalRequest{}}
			if n := q.slotNeeds(1, "", ProviderPrefs{}, false); n == nil || n.Tools != tc.declared {
				t.Fatalf("declared tools = %t, recorded %+v", tc.declared, n)
			}
			if q.slotNeeds(0, "", ProviderPrefs{}, false) != nil {
				t.Fatal("a direct request changed the fixed name's usage")
			}
		})
	}
}
