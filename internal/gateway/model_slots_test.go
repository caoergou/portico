package gateway

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

const (
	adminSlotsPath = "/admin/api/slots"
	createCoding   = `{"name":"tollarch/coding","primary_model":"alpha","revision":0}`
	updateCoding   = `{"name":"tollarch/coding","primary_model":"beta","revision":1}`
)

func TestAdminModelSlotBoundaries(t *testing.T) {
	e := limitsFixture(t)
	e.g.Cfg.Profile = "selfhost"
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		for _, tc := range []struct {
			user, key string
			status    int
		}{{"", "", 401}, {"bob", "", 403}, {"", "kb", 403}, {"", "ka", 403}, {"alice", "ka", 403}} {
			w := limitsRequest(t, e, method, adminSlotsPath, tc.user, tc.key, createCoding, tc.status)
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("missing no-store on admin refusal")
			}
		}
	}
	if _, err := e.g.saveChannel(slotChannel("alpha"), true); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		`{"name":"tollarch/coding","primary_model":"alpha"}`,
		`{"name":"tollarch/coding","primary_model":"unknown","revision":0}`,
		`{"name":"tollarch/coding","primary_model":"mock/echo","revision":0}`,
		`{"name":"tollarch/coding","primary_model":"alpha","revision":0,"allow_member_override":true}`,
		createCoding + "{}",
	} {
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", body, 400)
	}
	other := slotChannel("fast")
	other.Name, other.Enabled = "tollarch", false
	if _, err := e.g.saveChannel(other, true); err != nil {
		t.Fatal(err)
	}
	e.g.Cfg.ModelAliases = map[string]string{"dev-*": "mock/echo", "tollarch/plan": "mock/echo", "echo": "mock/echo"}
	for name, want := range map[string][]string{
		"dev-code": {"alias"}, "tollarch/plan": {"alias"}, "echo": {"alias", "static"},
		"mock/echo": {"static"}, "alpha": {"managed"}, "tollarch/fast": {"qualified"},
	} {
		body := fmt.Sprintf(`{"name":%q,"primary_model":"alpha","revision":0}`, name)
		w := limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", body, 409)
		var result struct {
			Error struct {
				Code      string
				Conflicts []string
			}
		}
		if json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Error.Code != "slot_name_conflict" || !slices.Equal(result.Error.Conflicts, want) {
			t.Fatalf("wrong conflict list for %s: %s", name, w.Body)
		}
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","revision":1}`, 400)
	limitsRequest(t, e, "DELETE", adminSlotsPath, "alice", "", `{"name":"tollarch/coding"}`, 400)
}

func slotChannel(id string) Channel {
	return Channel{ID: id, Name: id, PublicModel: id, UpstreamModel: id, Protocol: "openai-chat", BaseURL: "https://" + id + ".example/v1", Enabled: true}
}

func TestAdminModelSlotCASAuditAndRestart(t *testing.T) {
	dir := t.TempDir()
	e, _, _ := newVaultTestEnv(t, dir, true)
	for _, id := range []string{"alpha", "beta"} {
		if _, err := e.g.saveChannel(slotChannel(id), true); err != nil {
			t.Fatal(err)
		}
	}
	checkWrite := func(w *httptest.ResponseRecorder, revision int64, action string) {
		t.Helper()
		id := w.Header().Get("X-Tollarch-Request-Id")
		events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{RequestID: id})
		if id == "" || err != nil || len(events) != 1 || events[0].Actor != "alice" || events[0].AuthMethod != "oidc_session" ||
			events[0].TargetID != "tollarch/coding" || events[0].Action != action || !slices.Contains(events[0].ChangedFields, "primary_model") {
			t.Fatalf("audit %q: %+v, %v", id, events, err)
		}
		var slot modelSlot
		if json.Unmarshal(w.Body.Bytes(), &slot) != nil || slot.Name != "tollarch/coding" || slot.Revision != revision {
			t.Fatalf("expected slot revision %d, got %s", revision, w.Body)
		}
	}
	checkWrite(limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200), 1, "model_slot.create")
	other := slotChannel("coding")
	other.Name, other.Enabled = "tollarch", false
	if _, err := e.g.saveChannel(other, true); !errors.Is(err, channelConflict) {
		t.Fatalf("disabled provider-qualified route overlaps a slot: %v", err)
	}
	e.g.Cfg.ModelAliases = map[string]string{"tollarch/coding": "managed/alpha"}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", updateCoding, 409)
	if err := e.g.LoadChannels(); err == nil {
		t.Fatal("accepted a persisted slot shadowing a configured alias")
	}
	e.g.Cfg.ModelAliases = nil

	results := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { results <- limitsResponse(e, "PUT", adminSlotsPath, "alice", "", updateCoding) }()
	}
	saved, stale := <-results, <-results
	if saved.Code == 409 {
		saved, stale = stale, saved
	}
	if saved.Code != 200 || stale.Code != 409 {
		t.Fatalf("concurrent writes: %d and %d", saved.Code, stale.Code)
	}
	checkWrite(saved, 2, "model_slot.update")
	const remove = `{"name":"tollarch/coding","revision":2}`
	db := e.g.Access.SQLiteStore().DB()
	if _, err := db.Exec(`CREATE TEMP TRIGGER reject_slot BEFORE INSERT ON audit_events
		BEGIN SELECT RAISE(ABORT,'audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "DELETE", adminSlotsPath, "alice", "", remove, 503)
	want := modelSlot{Name: "tollarch/coding", PrimaryModel: "beta", Revision: 2}
	if got, ok := e.g.lookupSlot(want.Name); !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("failed audit changed snapshot: %+v", got)
	}
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	e, _, _ = newVaultTestEnv(t, dir, true)
	w := limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
	var list struct{ Slots []modelSlot }
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || !reflect.DeepEqual(list.Slots, []modelSlot{want}) {
		t.Fatalf("failed to restore committed slot: %s", w.Body)
	}
	checkWrite(limitsRequest(t, e, "DELETE", adminSlotsPath, "alice", "", remove, 200), 3, "model_slot.delete")
	w = limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
	if json.Unmarshal(w.Body.Bytes(), &list) != nil || list.Slots == nil || len(list.Slots) != 0 {
		t.Fatalf("expected empty slot list after delete: %s", w.Body)
	}
	checkWrite(limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200), 4, "model_slot.create")
	limitsRequest(t, e, "DELETE", adminSlotsPath, "alice", "", remove, 409)
	events, err := e.g.Access.QueryAuditEvents(t.Context(), access.AuditQuery{TargetID: want.Name})
	if err != nil || len(events) != 4 {
		t.Fatalf("expected one audit per committed revision: %+v, %v", events, err)
	}
}
