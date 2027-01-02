package gateway

import (
	"encoding/json"
	"testing"
)

func TestEstimatedCostOpenAPI(t *testing.T) {
	data, err := json.Marshal(buildMgmtV1OpenAPI())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]struct{ Type string }
			}
		}
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ schema, field, kind string }{
		{"RequestRecord", "cost_estimated", "boolean"},
		{"UsageSummary", "estimated_requests", "integer"},
	} {
		if got := doc.Components.Schemas[tc.schema].Properties[tc.field].Type; got != tc.kind {
			t.Errorf("%s.%s type = %q, want %s", tc.schema, tc.field, got, tc.kind)
		}
	}
}
