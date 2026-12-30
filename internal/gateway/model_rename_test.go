package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
)

func saveTestSlot(t *testing.T, e *env, slot modelSlot) {
	t.Helper()
	if _, conflicts, err := e.g.saveModelSlot(t.Context(), e.g.configRepo(), slot, e.g.defaultAuditActor()); err != nil {
		t.Fatalf("save %s: %v %v", slot.Name, conflicts, err)
	}
}

// renameMovesAccess renames model-a of the account "rows" and checks that
// exactly its own access reaches the new name.
func renameMovesAccess(t *testing.T, e *env) {
	t.Helper()
	const oldCap, newCap = "model:managed/model-a", "model:managed/renamed"
	grant := func(user, capability string) {
		req, err := e.g.Access.RequestAccess(user, capability, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := decideAccess(e, req.ID, true, "alice", ""); err != nil {
			t.Fatal(err)
		}
	}
	groups := func(capability string, names ...string) {
		if _, err := e.g.Access.SetModelGroups(capability, e.g.Access.ModelGroups(capability).Revision, names); err != nil {
			t.Fatal(err)
		}
	}
	groups(oldCap, "design")
	groups(newCap, "eng") // left from a removed model
	grant("carol", oldCap)
	grant("bob", newCap)
	pending, err := e.g.Access.RequestAccess("bob", oldCap, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := e.g.Access.CreateScopedKey(t.Context(), "carol", "limited", access.ScopedKeyOptions{AllowedModels: []string{"model-a", "other"}}); err != nil {
		t.Fatal(err)
	}

	audits := auditCount(t, e, "model.rename")
	if err := e.g.renameModel(modelRenameRequest{Model: "model-a", Name: "renamed", Routes: refsOf(t, e, "rows", "model-a")}, e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	if n := auditCount(t, e, "model.rename"); n != audits+1 {
		t.Fatalf("one rename left %d audit records", n-audits)
	}
	if len(liveDeployments(t, e, "rows", "model-a")) != 0 || len(liveDeployments(t, e, "rows", "renamed")) != 2 {
		t.Fatal("the rename did not reach every format")
	}
	if got := e.g.Access.ModelGroups(newCap).Groups; !slices.Equal(got, []string{"design"}) {
		t.Fatalf("groups of the new name: %v", got)
	}
	if got := e.g.Access.ModelGroups(oldCap).Groups; len(got) != 0 {
		t.Fatalf("groups left on the old name: %v", got)
	}
	holders := []string{}
	for user, grants := range e.g.Access.Grants() {
		for _, g := range grants {
			if g.Capability == newCap || g.Capability == oldCap {
				holders = append(holders, user+" "+g.Capability)
			}
		}
	}
	if !slices.Equal(holders, []string{"carol " + newCap}) {
		t.Fatalf("personal access after the rename: %v", holders)
	}
	for _, r := range e.g.Access.Requests("bob", "pending") {
		if r.ID == pending.ID && r.Capability != newCap {
			t.Fatalf("pending request still asks for %s", r.Capability)
		}
	}
	keys := e.g.Access.ListKeys("carol")
	if len(keys) != 1 || !slices.Equal(keys[0].AllowedModels, []string{"other", "renamed"}) {
		t.Fatalf("limited key: %+v", keys)
	}
}

func TestRenamingAModelMovesItsAccess(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	rowAccount(t, e, admin, "rows", newSupplierUpstream(t).URL+"/v1")
	renameMovesAccess(t, e)
}

func TestRenamingChangesEverySupplierOrNone(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, member := newVaultTestEnv(t, dir, true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "first", up.URL+"/v1")
	rowAccount(t, e, admin, "second", up.URL+"/v2")
	saveTestSlot(t, e, modelSlot{Name: "team/fast", PrimaryModel: "model-a", FallbackModels: []string{"model-b"}})
	saveTestSlot(t, e, modelSlot{Name: "team/slow", PrimaryModel: "model-b", FallbackModels: []string{"model-a"}})
	refs := func(model string) []map[string]any {
		return append(routeRefs(t, e, "first", model), routeRefs(t, e, "second", model)...)
	}
	const path = "/admin/api/models/rename"
	rename := func(cookie *http.Cookie, want int, body map[string]any) string {
		t.Helper()
		code, _, raw := e.doAdminCookie(http.MethodPost, path, cookie, body)
		if code != want {
			t.Fatalf("rename: %d, want %d: %s", code, want, raw)
		}
		return raw
	}
	rename(member, http.StatusForbidden, map[string]any{"model": "model-a", "name": "x", "routes": refs("model-a")})
	rename(admin, http.StatusConflict, map[string]any{"model": "model-a", "name": "x", "routes": refs("model-a")[:3]})
	for _, name := range []string{"", "has space", "model-a", "team/fast"} {
		rename(admin, http.StatusBadRequest, map[string]any{"model": "model-a", "name": name, "routes": refs("model-a")})
	}
	if len(refs("model-a")) != 4 {
		t.Fatal("a refused rename changed some routes")
	}

	rename(admin, http.StatusOK, map[string]any{"model": "model-a", "name": "x", "routes": refs("model-a"), "update_fixed_names": true, "fixed_names": []string{"team/slow", "team/fast"}})
	if len(refs("model-a")) != 0 || len(refs("x")) != 4 {
		t.Fatal("the rename missed a supplier")
	}
	fast, _ := e.g.lookupSlot("team/fast")
	slow, _ := e.g.lookupSlot("team/slow")
	if fast.PrimaryModel != "x" || !slices.Equal(slow.FallbackModels, []string{"x"}) || fast.Revision != 2 {
		t.Fatalf("fixed names: %+v %+v", fast, slow)
	}

	// Joining an existing model needs a confirmation. One provider cannot supply
	// the same provider model twice under one name.
	if err := e.g.archiveRoutes(refsOf(t, e, "first", "x"), e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	if err := e.g.archiveRoutes(refsOf(t, e, "second", "model-b"), e.g.defaultAuditActor()); err != nil {
		t.Fatal(err)
	}
	if raw := rename(admin, http.StatusConflict, map[string]any{"model": "x", "name": "model-b", "routes": refs("x")}); !strings.Contains(raw, "model_name_taken") {
		t.Fatalf("no merge code: %s", raw)
	}
	if _, err := e.g.Access.SetModelGroups("model:managed/x", 0+e.g.Access.ModelGroups("model:managed/x").Revision, []string{"design"}); err != nil {
		t.Fatal(err)
	}
	rename(admin, http.StatusOK, map[string]any{"model": "x", "name": "model-b", "routes": refs("x"), "merge": true, "update_fixed_names": true, "fixed_names": []string{"team/slow", "team/fast"}})
	if got := e.g.Access.ModelGroups("model:managed/model-b").Groups; len(got) != 0 {
		t.Fatalf("a merge widened the access of the existing model: %v", got)
	}
	first, second := liveDeployments(t, e, "first", "model-b"), liveDeployments(t, e, "second", "model-b")
	if len(first) != 1 || len(second) != 2 || second[0].Priority >= first[0].Priority || second[0].Priority != second[1].Priority {
		t.Fatalf("merged order: %+v %+v", first, second)
	}
	fast, _ = e.g.lookupSlot("team/fast")
	if fast.PrimaryModel != "model-b" || len(fast.FallbackModels) != 0 {
		t.Fatalf("a chain names one model twice: %+v", fast)
	}

	// A restart reads the same names.
	if err := e.g.Access.Close(); err != nil {
		t.Fatal(err)
	}
	restarted, _, _ := newVaultTestEnv(t, dir, true)
	if got, _ := restarted.g.lookupSlot("team/fast"); got.PrimaryModel != "model-b" || got.Revision != fast.Revision {
		t.Fatalf("after restart: %+v", got)
	}
}

func TestRenamingChecksTheReviewedNames(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	rowAccount(t, e, admin, "rows", newSupplierUpstream(t).URL+"/v1")
	saveTestSlot(t, e, modelSlot{Name: "first", PrimaryModel: "model-a"})
	body := map[string]any{"model": "model-a", "name": "next", "routes": routeRefs(t, e, "rows", "model-a")}
	saveTestSlot(t, e, modelSlot{Name: "later", PrimaryModel: "model-b", FallbackModels: []string{"model-a"}})
	before := auditCount(t, e, "model.rename")
	post := func() (int, string) {
		code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/models/rename", admin, body)
		return code, raw
	}
	for _, update := range []bool{true, false} {
		body["update_fixed_names"] = update
		for _, names := range [][]string{{"first"}, {"first", "gone"}, {"later", "later"}, {}, nil} {
			if names == nil {
				delete(body, "fixed_names")
			} else {
				body["fixed_names"] = names
			}
			code, raw := post()
			var result struct {
				Error struct {
					RequestID string `json:"request_id"`
					Code      string
					Names     []string `json:"fixed_names"`
				}
			}
			if code != 409 || json.Unmarshal([]byte(raw), &result) != nil || result.Error.RequestID == "" || result.Error.Code != "fixed_names_changed" || !slices.Equal(result.Error.Names, []string{"first", "later"}) {
				t.Fatalf("reviewed %v, update %t: %d %s", names, update, code, raw)
			}
			if auditCount(t, e, "model.rename") != before || len(liveDeployments(t, e, "rows", "model-a")) != 2 {
				t.Fatal("a conflict changed routes or history")
			}
			for _, slot := range e.g.slotList() {
				if slot.Revision != 1 {
					t.Fatal("changed", slot.Name)
				}
			}
		}
	}
	body["fixed_names"] = []string{"first", "later"}
	if code, raw := post(); code != 200 {
		t.Fatalf("opt out: %d %s", code, raw)
	}
	for _, slot := range e.g.slotList() {
		if slot.Revision != 1 {
			t.Fatal("opt out changed", slot.Name)
		}
	}
}
