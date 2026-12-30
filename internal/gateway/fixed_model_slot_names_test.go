package gateway

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestIssue531CoexistingExactFixedNamesAndCAS(t *testing.T) {
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, true)
	for _, id := range []string{"alpha", "beta", "gamma", "delta"} {
		if _, err := e.g.saveChannel(slotChannel(id), true); err != nil {
			t.Fatal(err)
		}
	}

	// Create both bare "coding" and qualified "tollarch/coding" independently.
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "",
		`{"name":"coding","primary_model":"alpha","fallback_models":["gamma"],"revision":0}`, 200)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "",
		`{"name":"tollarch/coding","primary_model":"beta","fallback_models":["gamma","delta"],"revision":0}`, 200)

	listSlots := func() []modelSlot {
		t.Helper()
		w := limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
		var resp struct{ Slots []modelSlot }
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode slots: %v (%s)", err, w.Body)
		}
		return resp.Slots
	}

	slots := listSlots()
	if len(slots) != 2 {
		t.Fatalf("expected 2 distinct fixed names, got %+v", slots)
	}
	if _, ok := e.g.lookupSlot("coding"); !ok {
		t.Fatal("missing bare coding slot")
	}
	if _, ok := e.g.lookupSlot("tollarch/coding"); !ok {
		t.Fatal("missing tollarch/coding slot")
	}

	// Updating "coding" must not mutate "tollarch/coding" or drop its fallbacks.
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "",
		`{"name":"coding","primary_model":"delta","revision":1}`, 200)
	gotBare, _ := e.g.lookupSlot("coding")
	gotQual, _ := e.g.lookupSlot("tollarch/coding")
	if gotBare.PrimaryModel != "delta" || !slices.Equal(gotBare.FallbackModels, []string{"gamma"}) || gotBare.Revision != 2 {
		t.Fatalf("unexpected bare coding after update: %+v", gotBare)
	}
	if gotQual.PrimaryModel != "beta" || !slices.Equal(gotQual.FallbackModels, []string{"gamma", "delta"}) || gotQual.Revision != 1 {
		t.Fatalf("updating bare coding mutated tollarch/coding: %+v", gotQual)
	}

	// Stale revision on tollarch/coding is rejected with 409.
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "",
		`{"name":"tollarch/coding","primary_model":"alpha","revision":0}`, 409)
}
