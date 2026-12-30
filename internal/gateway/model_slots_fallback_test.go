package gateway

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

const slotChain = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta","gamma"],"revision":0}`

func TestSlotFallbackConfiguration(t *testing.T) {
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, true)
	for _, id := range []string{"alpha", "beta", "gamma", "delta"} {
		if _, err := e.g.saveChannel(slotChannel(id), true); err != nil {
			t.Fatal(err)
		}
	}
	for _, list := range []string{`["alpha"]`, `["beta","beta"]`, `["unknown"]`, `["tollarch/coding"]`, `[""]`} {
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", strings.Replace(slotChain, `["beta","gamma"]`, list, 1), 400)
	}
	w := limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: w.Header().Get("X-Tollarch-Request-Id")})
	if err != nil || len(events) != 1 || !slices.Contains(events[0].ChangedFields, "fallback_models") {
		t.Fatalf("missing chain audit: %v %v", events, err)
	}
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e, _, _ = newVaultTestEnv(t, dir, true)
	get := func() []string {
		w := limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
		var list struct{ Slots []modelSlot }
		if json.Unmarshal(w.Body.Bytes(), &list) != nil || len(list.Slots) != 1 {
			t.Fatalf("unexpected list: %s", w.Body)
		}
		return list.Slots[0].FallbackModels
	}
	if !slices.Equal(get(), []string{"beta", "gamma"}) {
		t.Fatalf("lost ordered targets on restart: %s", get())
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 409)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", strings.Replace(updateCoding, "beta", "delta", 1), 200)
	if !slices.Equal(get(), []string{"beta", "gamma"}) {
		t.Fatalf("legacy editor erased targets: %s", get())
	}
	// A channel can be renamed while slots still reference its old name.
	ch := slotChannel("beta")
	ch.Revision, ch.PublicModel = 1, "new-beta"
	if _, err := e.g.saveChannel(ch, false); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"beta","primary_model":"alpha","revision":0}`, 409)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"delta","fallback_models":[],"revision":2}`, 200)
	events, err = e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetID: "tollarch/coding"})
	if err != nil || len(events) != 3 || !slices.Contains(events[0].ChangedFields, "fallback_models") || slices.Contains(events[0].ChangedFields, "primary_model") {
		t.Fatalf("clearing backups changed the wrong fields: %+v %v", events, err)
	}
	if len(get()) != 0 {
		t.Fatalf("stale target after clear: %s", get())
	}
}

func TestSlotFallbackLoadRejectsNestedNames(t *testing.T) {
	e := limitsFixture(t)
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`INSERT INTO model_slots(name,primary_model,fallback_models_json,revision,updated_by,updated_at)
 VALUES('nested','alpha','["nested"]',1,'alice','now')`); err != nil {
		t.Fatal(err)
	}
	if err := e.g.loadModelSlots(e.g.channels.snapshot()); err == nil {
		t.Fatal("accepted a nested slot on startup")
	}
}
