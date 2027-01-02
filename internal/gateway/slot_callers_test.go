package gateway

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSlotCallersAcrossTargets(t *testing.T) {
	e := limitsFixture(t)
	now := time.Now().UTC()
	slot := modelSlot{Name: "tollarch/coding", PrimaryModel: "alpha", FallbackModels: []string{"beta"}, Revision: 3}
	rows := []Channel{slotChannel("alpha"), slotChannel("beta"), slotChannel("previous")}
	for i := range rows {
		rows[i].Revision = 7
	}
	record := func(id string, r meter.Row) {
		t.Helper()
		r.RequestID = id
		if err := e.g.Ledger.Record(r); err != nil {
			t.Fatal(err)
		}
	}
	a := meter.Attempt{Status: "ok", DeploymentID: "alpha", Revision: 7, UpstreamModel: "alpha", ClientProtocol: string(chatAPI),
		SlotNeeds: &meter.SlotNeeds{}, Stream: new(false), Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 9}}}
	fixed := meter.Row{Time: now.Add(-time.Hour), Origin: meter.OriginClient, User: "bob", KeyID: "private-key", Client: "codex",
		Capability: "model:managed/alpha", RequestedModel: slot.Name, SlotRevision: 3, Status: "ok", Attempts: []meter.Attempt{a}}
	record("current", fixed)
	old := fixed
	old.SlotRevision, old.Capability = 2, "model:managed/previous"
	previous := a
	previous.DeploymentID, previous.UpstreamModel = "previous", "previous"
	previous.SlotNeeds, previous.Stream, previous.ClientProtocol = &meter.SlotNeeds{Tools: true, Bound: true, Restricted: true}, new(true), string(messagesAPI)
	previous.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 10}, {Dim: "cache_read_tokens", Quantity: 15}, {Dim: "cache_write_tokens", Quantity: 8}, {Dim: "output_tokens", Quantity: 20}}
	retry := previous
	retry.Status = "error"
	old.Attempts = []meter.Attempt{retry, previous}
	record("old", old)
	raw := fixed
	raw.User, raw.SlotRevision, raw.RequestedModel, raw.Client = "alice", 0, "alpha", "curl"
	record("bare", raw)
	raw.Capability, raw.RequestedModel = "model:managed/beta", "provider/beta"
	raw.Attempts = []meter.Attempt{{Status: "ok", DeploymentID: "beta", Revision: 6, SupplierID: "provider", UpstreamModel: "beta"}}
	record("qualified", raw)
	raw.RequestedModel = "some-alias"
	record("alias", raw)
	excluded := fixed
	excluded.User, excluded.Client = "carol", "private-agent"
	excluded.Origin = meter.OriginTrial
	record("trial", excluded)
	excluded.Origin = meter.OriginTest
	record("test", excluded)
	excluded.Origin, excluded.RequestedModel = meter.OriginClient, "coding"
	record("other", excluded)
	excluded.RequestedModel, excluded.Time = slot.Name, now.Add(-31*24*time.Hour)
	record("expired", excluded)
	excluded.Time = now.Add(time.Hour)
	record("future", excluded)
	failed := fixed
	failed.Status, failed.Time = "unknown", now.Add(-time.Minute)
	a.Status = "unknown"
	failed.Attempts = []meter.Attempt{a}
	record("lost", failed)
	failed.Status, failed.Attempts, failed.Time = "denied", nil, now
	record("blocked", failed)
	failed.SlotRevision = 2
	record("earlier", failed)
	got, err := e.g.slotCallers(t.Context(), slot, rows)
	if err != nil {
		t.Fatal(err)
	}
	if got.Members != 1 || got.Services != 0 || len(got.Callers) != 3 || got.Callers[0].Requests != 3 || got.Callers[0].Client != "codex" ||
		got.Callers[1].Raw != "alpha" || got.Callers[2].Raw != "provider/beta" || got.Failures != 2 || got.LastFailure != "blocked" {
		t.Fatalf("incorrect callers or failures: %+v, failures %d %q", got.Callers, got.Failures, got.LastFailure)
	}
	if !slices.Equal(got.protocols, []string{string(messagesAPI), string(chatAPI)}) || !got.tools || !got.stream || !got.bound || !got.restricted || got.unknown ||
		!got.toolProtocols[string(messagesAPI)] || got.streamProtocols[string(chatAPI)] || got.maxInput != 33 || got.inputUnknown {
		t.Fatal("lost protocol, feature or context evidence")
	}
	if len(got.successes) != 1 || got.successes["previous"] != 7 {
		t.Fatal("incorrect rollback evidence", got.successes)
	}
	a.Status, a.SlotNeeds, a.Stream, a.Dims = "ok", nil, nil, nil
	fixed.Attempts = []meter.Attempt{a}
	record("legacy", fixed)
	got, err = e.g.slotCallers(t.Context(), slot, rows)
	if err != nil || !got.unknown || !got.inputUnknown || got.maxInput != 33 {
		t.Fatal("legacy traffic erased unknowns or known usage", err)
	}
}

func TestSlotCallerAccessUsesOriginalKeys(t *testing.T) {
	e := limitsFixture(t)
	ctx := t.Context()
	old := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	next := slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	slot, _ := e.g.lookupSlot("tollarch/coding")
	rows := e.g.channels.snapshot()
	read := func() slotTraffic {
		t.Helper()
		r, err := e.g.slotCallers(ctx, slot, rows)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	check := func(r slotTraffic, want string) {
		t.Helper()
		if got, err := e.g.slotCallerAccess(ctx, r, rows, "beta"); err != nil || got != want {
			t.Fatalf("access: got %q, want %q, err %v", got, want, err)
		}
	}
	check(read(), "unknown")
	send := func(key, client string) {
		t.Helper()
		req := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(slotChat))
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("User-Agent", client+"/1.2 private-marker")
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, req)
		e.g.Bus.Wait()
		if w.Code != 200 {
			t.Fatal("fixture call", w.Code)
		}
	}
	agent := func(name string) (string, string) {
		t.Helper()
		ev := access.AuditEvent{Actor: "alice"}
		account, err := e.g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{Revision: new(uint64), Name: name, Owner: "alice", Groups: []string{"eng"}}, ev)
		if err != nil {
			t.Fatal(err)
		}
		_, _, secret, err := e.g.Access.IssueServiceKey(ctx, account.ID, access.ServiceAccountChange{Revision: &account.Revision, Name: "private-job"}, ev)
		if err != nil {
			t.Fatal(err)
		}
		send(secret, "OpenAI")
		return account.ID, secret
	}
	id, secret := agent("Summarizer")
	key, meta, err := e.g.Access.CreateScopedKey(ctx, "bob", "private-fix", access.ScopedKeyOptions{AllowedModels: []string{slot.Name}, IPAllowlistCIDR: "192.0.2.0/24", SubBudgetMicros: new(int64(1_000_000))})
	if err != nil {
		t.Fatal(err)
	}
	send(key, "Codex")
	r := read()
	if r.Members != 1 || r.Services != 1 || len(r.Callers) != 2 || r.Callers[0].Client != "codex" || r.Callers[1].Name != "Summarizer" || r.Callers[1].Client != "openai-sdk" {
		t.Fatal("missing caller identity", r.Callers)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"192.0.2.", "private-", meta.ID, key, secret, id, "slot_needs"} {
		if strings.Contains(string(data), private) {
			t.Fatal("private evidence exposed")
		}
	}
	check(r, "verified")
	r.restricted = true
	check(r, "unknown")
	r.restricted = false
	unpriced := slices.Clone(rows)
	for i := range unpriced {
		if unpriced[i].PublicModel == "beta" {
			unpriced[i].RateCard = nil
		}
	}
	if got, err := e.g.slotCallerAccess(ctx, r, unpriced, "beta"); err != nil || got != "incompatible" {
		t.Fatal("accepted an unknown price under a key limit", got, err)
	}
	agent("Translator")
	for i := range 7 {
		user := fmt.Sprintf("tester-%d", i)
		e.g.Cfg.Users[user] = e.g.Cfg.Users["bob"]
		plain, _, err := e.g.Access.CreateKey(user, "private-client")
		if err != nil {
			t.Fatal(err)
		}
		send(plain, "Codex")
	}
	all := read()
	if all.Members != 8 || all.Services != 2 || len(all.Callers) != 10 {
		t.Fatal("expected eight members and two service accounts", all.Callers)
	}
	check(all, "verified")
	direct, _, err := e.g.Access.CreateScopedKey(ctx, "bob", "private-direct", access.ScopedKeyOptions{AllowedModels: []string{"alpha"}})
	if err != nil {
		t.Fatal(err)
	}
	send(direct, "Codex")
	both := read()
	if both.Members != 8 || both.Services != 2 || len(both.Callers) != 11 {
		t.Fatal("keys and distinct members were conflated")
	}
	check(both, "incompatible")
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/beta", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	check(r, "incompatible")
	if old.Load() != 11 || next.Load() != 0 {
		t.Fatal("review made an extra call")
	}
}
