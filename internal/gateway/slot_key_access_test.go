package gateway

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func TestSlotUnusedKeyAccess(t *testing.T) {
	for _, tc := range []struct {
		name, user    string
		models        []string
		before, after int
	}{
		{"gain", "bob", []string{"beta"}, 403, 200},
		{"loss", "bob", []string{"al*"}, 200, 403},
		{"fixed", "bob", []string{"tollarch/*", "beta"}, 200, 200},
		{"both", "bob", []string{"alpha", "beta"}, 200, 200},
		{"neither", "bob", []string{"other"}, 403, 403},
		{"no base grant", "carol", []string{"beta"}, 403, 403},
		{"service", "service", []string{"alpha"}, 200, 403},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			a, b := cutoverRoutes(t, e)
			ctx := t.Context()
			var raw, id string
			if tc.user == "service" {
				ev := access.AuditEvent{Actor: "alice"}
				account, err := e.g.Access.SaveServiceAccount(ctx, "", access.ServiceAccountChange{Revision: new(uint64), Name: "Worker", Owner: "alice", Groups: []string{"eng"}}, ev)
				if err != nil {
					t.Fatal(err)
				}
				_, key, secret, err := e.g.Access.IssueServiceKey(ctx, account.ID, access.ServiceAccountChange{Revision: &account.Revision, Name: "private_worker"}, ev)
				if err != nil {
					t.Fatal(err)
				}
				// The service UI issues unscoped keys. Scope an existing row
				// to exercise the same stored restrictions used at dispatch.
				models, err := json.Marshal(tc.models)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := e.g.Access.SQLiteStore().DB().ExecContext(ctx, "UPDATE api_keys SET allowed_models_json=? WHERE id=?", string(models), key.ID); err != nil {
					t.Fatal(err)
				}
				raw, id = secret, key.ID
			} else {
				secret, key, err := e.g.Access.CreateScopedKey(ctx, tc.user, "private_member", access.ScopedKeyOptions{AllowedModels: tc.models})
				if err != nil {
					t.Fatal(err)
				}
				raw, id = secret, key.ID
			}
			response := limitsRequest(t, e, "POST", reviewSlotURL, "alice", "", updateCoding, 200)
			var review slotDecision
			if err := json.Unmarshal(response.Body.Bytes(), &review); err != nil || len(review.Traffic.Callers) != 0 || a.Load()+b.Load() != 0 {
				t.Fatal("review recorded a caller or made a request")
			}
			for _, marker := range []string{raw, id, "private_"} {
				if strings.Contains(response.Body.String(), marker) {
					t.Fatal("review disclosed a key")
				}
			}
			if tc.before != tc.after {
				if review.Allowed || !slices.Contains(review.Reasons, "access") {
					t.Errorf("unused key changed access: %v %v", review.Checks, review.Reasons)
				}
				saveReviewedSlot(t, e, updateCoding, review, 409)
			} else if !review.Allowed {
				t.Errorf("unchanged access blocked: %v", review.Reasons)
			}
			// Only now use the key. Compare dispatch on the live fixed name
			// with the proposed target, including a denial before egress.
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", raw, slotChat, tc.before)
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", raw, strings.Replace(slotChat, "tollarch/coding", "beta", 1), tc.after)
			if (a.Load() == 1) != (tc.before == 200) || (b.Load() == 1) != (tc.after == 200) {
				t.Fatal("dispatch did not enforce the key scope before egress")
			}
		})
	}
}

func TestSlotUnusedKeyStandby(t *testing.T) {
	e := limitsFixture(t)
	for _, name := range []string{"alpha", "beta", "gamma"} {
		slotRoute(t, e, name, 1_000_000, poolReply(chatAPI))
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma"],"revision":0}`, 200)
	_, meta, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "private_unused", access.ScopedKeyOptions{AllowedModels: []string{"alpha", "beta"}})
	if err != nil {
		t.Fatal(err)
	}
	if r := getSlotDecision(t, e, updateCoding); !r.Allowed {
		t.Fatalf("unchanged standby blocked an equivalent primary: %v", r.Reasons)
	}
	const edit = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":1}`
	if r := getSlotDecision(t, e, edit); r.Allowed || !slices.Contains(r.Reasons, "access") {
		t.Error("unused key gained standby access")
	}
	if ok, err := e.g.Access.RevokeKey("bob", meta.ID); err != nil || !ok {
		t.Fatal("could not revoke key")
	}
	// This key cannot get past the primary. Replacing a standby
	// cannot grant this key access to the fixed name.
	if _, _, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "unrelated", access.ScopedKeyOptions{AllowedModels: []string{"beta"}}); err != nil {
		t.Fatal(err)
	}
	if r := getSlotDecision(t, e, edit); !r.Allowed {
		t.Errorf("revoked or unrelated key blocked replacement: %v", r.Reasons)
	}
}

func TestSlotUnusedKeyOrderedStandbys(t *testing.T) {
	checkOrderedStandbys(t, false)
}

func TestSlotUsedKeyOrderedStandbys(t *testing.T) {
	checkOrderedStandbys(t, true)
}

func checkOrderedStandbys(t *testing.T, used bool) {
	t.Helper()
	const start = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma","delta"],"revision":0}`
	const edit = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma","beta"],"revision":1}`
	for _, tc := range []struct {
		name, user string
		models     []string
		reachable  bool
	}{
		{"blocked gain", "bob", []string{"alpha", "beta"}, false},
		{"blocked loss", "bob", []string{"alpha", "delta"}, false},
		{"no grant on first standby", "carol", []string{"alpha", "gamma", "beta"}, false},
		{"reachable gain", "bob", []string{"alpha", "gamma", "beta"}, true},
		{"reachable loss", "bob", []string{"alpha", "gamma", "delta"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			reject := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }
			var called atomic.Bool
			primary := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
				if used && !called.Swap(true) {
					poolReply(chatAPI)(w, r)
					return
				}
				reject(w, r)
			})
			first := slotRoute(t, e, "gamma", 1_000_000, reject)
			old := slotRoute(t, e, "delta", 1_000_000, poolReply(chatAPI))
			next := slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
			if tc.user == "carol" {
				for _, name := range []string{"alpha", "delta", "beta"} {
					limitsRequest(t, e, "PUT", "/admin/api/model-access/"+name, "alice", "", `{"groups":["design"],"revision":0}`, 200)
				}
			}
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", start, 200)
			key, _, err := e.g.Access.CreateScopedKey(t.Context(), tc.user, "ordered", access.ScopedKeyOptions{AllowedModels: tc.models})
			if err != nil {
				t.Fatal(err)
			}
			if used {
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 200)
				if primary.Swap(0) != 1 {
					t.Fatal("expected one successful call on the primary before review")
				}
			}
			review := getSlotDecision(t, e, edit)
			if used && (review.Traffic.Members != 1 || len(review.Traffic.Callers) != 1) {
				t.Fatal("review missed the existing caller")
			}
			if tc.reachable {
				if review.Allowed || !slices.Contains(review.Reasons, "access") {
					t.Fatal("review ignored a change in reachable standby access")
				}
				saveReviewedSlot(t, e, edit, review, 409)
				return
			}
			if !review.Allowed {
				t.Errorf("an unreachable standby blocked the replacement: %v", review.Reasons)
			} else {
				saveReviewedSlot(t, e, edit, review, 200)
			}
			limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 403)
			if primary.Load() != 1 || first.Load()+old.Load()+next.Load() != 0 {
				t.Fatal("dispatch continued past a forbidden standby")
			}
		})
	}
}

func TestSlotKeyReviewRace(t *testing.T) {
	for _, during := range []string{"issue", "provision"} {
		t.Run(during, func(t *testing.T) {
			e := replacementFixture(t)
			ctx := t.Context()
			st := e.g.Access.SQLiteStore()
			if during == "provision" {
				if _, _, err := e.g.Access.CreateScopedKey(ctx, "new-person", "new", access.ScopedKeyOptions{AllowedModels: []string{"beta"}}); err != nil {
					t.Fatal(err)
				}
			}
			guard, err := e.g.Access.SlotUsageSnapshot(ctx, "tollarch/coding", time.Now().Add(-time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			sequence, err := st.ConfigRevisionWatermark(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if during == "provision" {
				if ok, err := e.g.Access.EnsureUser("new-person", "New", "", []string{"eng"}); err != nil || !ok {
					t.Fatal("provisioning failed")
				}
			} else if _, _, err := e.g.Access.CreateScopedKey(ctx, "bob", "new", access.ScopedKeyOptions{AllowedModels: []string{"beta"}}); err != nil {
				t.Fatal(err)
			}
			next := access.ModelSlot{Name: "tollarch/coding", Revision: 1, PrimaryModel: "beta", ReviewUsage: &guard, ReviewSequence: &sequence.Sequence}
			if _, err := st.WriteModelSlot(ctx, next, access.AuditEvent{Actor: "alice"}); !errors.Is(err, access.ErrSlotConflict) {
				t.Errorf("accepted an access change during review: %v", err)
			}
		})
	}
}

func TestSlotUnusedKeyRetiredPrimary(t *testing.T) {
	e := replacementFixture(t)
	limitsRequest(t, e, "POST", "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"alpha","revision":1}]}`, 200)
	expired := time.Now().Add(-time.Hour)
	if _, _, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "expired", access.ScopedKeyOptions{AllowedModels: []string{"alpha"}, ExpiresAt: &expired}); err != nil {
		t.Fatal(err)
	}
	if r := getSlotDecision(t, e, updateCoding); !r.Allowed {
		t.Fatalf("expired scope blocked replacement: %v", r.Reasons)
	}
	if _, _, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "current", access.ScopedKeyOptions{AllowedModels: []string{"alpha"}, IPAllowlistCIDR: "192.0.2.0/24"}); err != nil {
		t.Fatal(err)
	}
	if r := getSlotDecision(t, e, updateCoding); r.Allowed || !slices.Contains(r.Reasons, "access") {
		t.Error("retiring a model erased a scoped key's restriction")
	}
}
