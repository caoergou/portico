package gateway

import (
	"strings"
	"testing"
)

func TestHostPresetReviewDependencies(t *testing.T) {
	x := presetLab(t)
	o := x.activate(t)
	inventory := x.read()
	raw := inventory["catalog"].(presetData)["offers"].([]any)[0].(presetData)
	preset, ok := raw["host_preset"].(presetData)
	if !ok || preset["endpoint"] != "https://tokenhub.tencentmaas.com/plan/v3" {
		t.Errorf("catalog missing the approved target")
	}
	dependencies, _ := inventory["dependencies"].(presetData)
	review, _ := dependencies[presetAddress].(presetData)
	connections, _ := review["connections"].([]any)
	proof, _ := review["preview"].(string)
	if len(connections) != 1 || connections[0].(presetData)["name"] != "primary" || len(proof) != 64 {
		t.Fatalf("cannot review the impact of stopping this package")
	}
	x.change("remove", o, nil, 409)
	x.change("disable", o, presetData{"preview": strings.Repeat("0", 64)}, 409)
	x.e.revoke("primary")
	x.change("disable", o, presetData{"preview": proof}, 409)
	x.change("remove", o, nil, 200)
}
