package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestSlotMemberCatalog(t *testing.T) {
	e := limitsFixture(t)
	const path = "/portal/api/slots"
	const name = "tollarch/coding"
	ch := slotChannel("alpha")
	ch.Protocol = "openai-responses"
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	limitsRequest(t, e, "GET", path, "", "", "", 401)
	limitsRequest(t, e, "GET", path, "bob", "kb", "", 403)
	if w := limitsResponse(e, "PUT", path, "bob", "", updateCoding); w.Code != 404 {
		t.Fatalf("member slots must be read-only: %d", w.Code)
	}
	check := func(user, key string, allowed bool) {
		t.Helper()
		w := limitsRequest(t, e, "GET", path, user, "", "", 200)
		var listing struct{ Slots []map[string]string }
		if json.Unmarshal(w.Body.Bytes(), &listing) != nil || listing.Slots == nil || w.Header().Get("Cache-Control") != "no-store" ||
			allowed && (len(listing.Slots) != 1 || len(listing.Slots[0]) != 1 || listing.Slots[0]["name"] != name) ||
			!allowed && len(listing.Slots) != 0 {
			t.Fatalf("%s slot list: %s", user, w.Body)
		}
		for _, route := range []string{"/v1/models", "/v1beta/models", "/v1/me/limits", "/portal/api/models"} {
			session, token := "", key
			if route == "/portal/api/models" {
				session, token = user, ""
			}
			w := limitsResponse(e, "GET", route, session, token, "")
			if w.Code != 200 || strings.Contains(w.Body.String(), name) != allowed || !allowed && strings.Contains(w.Body.String(), ch.PublicModel) {
				t.Fatalf("%s %s: %d %s", user, route, w.Code, w.Body)
			}
		}
		p, err := e.g.Access.PrincipalFor(user)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, m := range e.g.connectModels(t.Context(), p) {
			if m.ID == name {
				found = true
				if !m.Fixed || m.ClaudeCode || !slices.Equal(m.Protocols, []string{"anthropic", "gemini", "openai-chat", "openai-responses"}) {
					t.Fatalf("wrong target protocols: %+v", m)
				}
			}
		}
		if found != allowed {
			t.Fatalf("%s connection lists slot=%t", user, found)
		}
	}
	for i, show := range []bool{true, false} {
		e.g.setVisibilityCache(e.g.Access.SQLiteStore(), show, int64(i+1))
		check("bob", "kb", true)
		check("carol", "kc", false)
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000}]}`, 200)
	check("bob", "kb", false)
}

func TestSlotUsageKeepsTargetPrivate(t *testing.T) {
	e := limitsFixture(t)
	const name = "tollarch/coding"
	for _, row := range []meter.Row{
		{RequestID: "refused", RequestedModel: name, SlotRevision: 2, Capability: "model:managed/secret-target", Status: "denied"},
		{RequestID: "via-slot", RequestedModel: name, SlotRevision: 1, Capability: "model:managed/direct", Status: "ok"},
		{RequestID: "direct", RequestedModel: "direct", Capability: "model:managed/direct", Status: "ok"},
	} {
		row.User, row.Time = "bob", time.Now()
		if row.Status == "ok" {
			row.Dims = []meter.Dim{{Dim: "input_tokens", Quantity: 1, Currency: "USD", Cost: 2}, {Dim: "output_tokens", Quantity: 1, Currency: "EUR", Cost: 3}}
		}
		if err := e.g.Ledger.Record(row); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"/portal/api/usage", "/portal/api/usage/daily"} {
		w := limitsResponse(e, "GET", path, "bob", "", "")
		var result struct {
			SlotNames []string `json:"slot_names"`
			Recent    []struct {
				IsSlot    bool   `json:"is_slot"`
				RequestID string `json:"request_id"`
			}
			Totals []meter.Total
			Caps   []meter.Total `json:"by_capability"`
			Daily  []dayTotal
		}
		if w.Code != 200 || strings.Contains(w.Body.String(), "secret-target") || json.Unmarshal(w.Body.Bytes(), &result) != nil {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if result.Daily != nil {
			if !slices.Equal(result.SlotNames, []string{name}) {
				t.Fatalf("wrong slot names: %v", result.SlotNames)
			}
			day := result.Daily[len(result.Daily)-1]
			if day.ByCapability["model:"+name] != 2 || day.ByCapability["model:managed/direct"] != 2 {
				t.Fatalf("day: %+v", day)
			}
			result.Totals = result.Caps
		} else {
			if len(result.Recent) != 3 {
				t.Fatalf("recent: %+v", result.Recent)
			}
			for _, row := range result.Recent {
				if row.IsSlot != (row.RequestID != "direct") {
					t.Fatalf("wrong slot marker: %+v", row)
				}
			}
		}
		if len(result.Totals) != 2 {
			t.Fatalf("unexpected groups: %+v", result.Totals)
		}
		for _, group := range result.Totals {
			want := map[string]int{"model:" + name: 2, "model:managed/direct": 1}
			if group.Calls != want[group.Capability] || group.Cost["USD"] != 2 || group.Cost["EUR"] != 3 {
				t.Fatalf("unexpected member totals: %+v", group)
			}
		}
	}
}

func TestSlotSurvivesCatalogRefresh(t *testing.T) {
	for _, show := range []bool{true, false} {
		e := limitsFixture(t)
		e.g.setVisibilityCache(e.g.Access.SQLiteStore(), show, 1)
		m := &manifest.Manifest{ID: "model-dynamic", Kind: manifest.KindModel, Catalog: &manifest.Catalog{Provider: "tollarch", Source: "models.dev"}, Upstream: manifest.Upstream{Protocol: "mock"}}
		e.g.SetPlugins(append(e.g.Plugins(), m))
		if _, err := e.g.saveChannel(slotChannel("alpha"), true); err != nil {
			t.Fatal(err)
		}
		limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
		// The supplier prefix only contributes to the displayed ID when visible.
		id := "coding"
		if !show {
			id = "tollarch/coding"
		}
		e.g.Catalog.SetModels("tollarch", catalog.Model{ID: id})
		group := e.g.Cfg.Groups["design"]
		group.Allow = []string{"model:tollarch/*"}
		e.g.Cfg.Groups["design"] = group
		for _, tc := range []struct {
			key, user string
			want      int
		}{{"kb", "bob", 1}, {"kc", "carol", 0}} {
			list := limitsResponse(e, "GET", "/v1/models", "", tc.key, "")
			portal := limitsResponse(e, "GET", "/portal/api/models", tc.user, "", "")
			if list.Code != 200 || portal.Code != 200 {
				t.Fatalf("catalog statuses: %d %d", list.Code, portal.Code)
			}
			for _, result := range [][]byte{list.Body.Bytes(), portal.Body.Bytes()} {
				var directory struct{ Data, Models []struct{ ID string } }
				if err := json.Unmarshal(result, &directory); err != nil {
					t.Fatal(err)
				}
				count := 0
				for _, item := range append(directory.Data, directory.Models...) {
					if item.ID == "tollarch/coding" {
						count++
					}
				}
				if count != tc.want {
					t.Errorf("show=%t user=%s got %d slots, want %d", show, tc.user, count, tc.want)
				}
			}
		}
		p, err := e.g.Access.PrincipalFor("carol")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, found := e.g.resolveMemberRequestTarget(t.Context(), p, "model:tollarch/coding", show); found {
			t.Error("offered access to a shadowed model")
		}
		if w := qualifiedChat(e, "kc", "tollarch/coding", ""); w.Code != 403 {
			t.Fatalf("bypassed authorization: %d", w.Code)
		}
	}
}

func TestSlotNameWorksInGeminiPath(t *testing.T) {
	if validSlotName("tollarch/cod..ing") {
		t.Error("accepted a slot that cannot be used in a Gemini model path")
	}
}

func TestSlotScopedPersonalKeyCatalogAndPortalModels(t *testing.T) {
	e := limitsFixture(t)
	ch := slotChannel("alpha")
	ch.Protocol = "openai-responses"
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)

	slotKey, _, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "bob-slot-only", access.ScopedKeyOptions{
		AllowedModels: []string{"tollarch/coding"},
	})
	if err != nil {
		t.Fatal(err)
	}
	otherKey, _, err := e.g.Access.CreateScopedKey(t.Context(), "bob", "bob-other-only", access.ScopedKeyOptions{
		AllowedModels: []string{"other-model"},
	})
	if err != nil {
		t.Fatal(err)
	}

	for i, show := range []bool{true, false} {
		e.g.setVisibilityCache(e.g.Access.SQLiteStore(), show, int64(i+1))

		wSlots := limitsRequest(t, e, "GET", "/portal/api/slots", "", slotKey, "", 200)
		var slotOut struct {
			Slots []struct {
				Name string `json:"name"`
			} `json:"slots"`
		}
		if err := json.Unmarshal(wSlots.Body.Bytes(), &slotOut); err != nil || len(slotOut.Slots) != 1 || slotOut.Slots[0].Name != "tollarch/coding" {
			t.Fatalf("show=%t slotKey /portal/api/slots = %s", show, wSlots.Body.String())
		}

		wPortal := limitsRequest(t, e, "GET", "/portal/api/models", "", slotKey, "", 200)
		var portalOut struct {
			Models []struct {
				ID           string `json:"id"`
				Availability string `json:"availability"`
			} `json:"models"`
		}
		if err := json.Unmarshal(wPortal.Body.Bytes(), &portalOut); err != nil {
			t.Fatal(err)
		}
		var portalIDs []string
		for _, m := range portalOut.Models {
			portalIDs = append(portalIDs, m.ID)
		}
		if !slices.Equal(portalIDs, []string{"tollarch/coding"}) || portalOut.Models[0].Availability != "ready" {
			t.Fatalf("show=%t slotKey /portal/api/models ids=%v body=%s", show, portalIDs, wPortal.Body.String())
		}

		wV1 := limitsResponse(e, "GET", "/v1/models", "", slotKey, "")
		if wV1.Code != 200 {
			t.Fatalf("show=%t slotKey /v1/models status=%d", show, wV1.Code)
		}
		var v1Out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(wV1.Body.Bytes(), &v1Out); err != nil || len(v1Out.Data) != 1 || v1Out.Data[0].ID != "tollarch/coding" {
			t.Fatalf("show=%t slotKey /v1/models = %s", show, wV1.Body.String())
		}

		// A key scoped to an unrelated model must see neither tollarch/coding nor alpha.
		wOtherSlots := limitsRequest(t, e, "GET", "/portal/api/slots", "", otherKey, "", 200)
		if err := json.Unmarshal(wOtherSlots.Body.Bytes(), &slotOut); err != nil || len(slotOut.Slots) != 0 {
			t.Fatalf("show=%t otherKey /portal/api/slots = %s", show, wOtherSlots.Body.String())
		}
		wOtherPortal := limitsRequest(t, e, "GET", "/portal/api/models", "", otherKey, "", 200)
		if err := json.Unmarshal(wOtherPortal.Body.Bytes(), &portalOut); err != nil || len(portalOut.Models) != 0 {
			t.Fatalf("show=%t otherKey /portal/api/models = %s", show, wOtherPortal.Body.String())
		}
	}
}

func TestFixedNameDirectoryFollowsServingModel(t *testing.T) {
	for _, scenario := range []string{"backup", "disabled_primary", "denied", "exhausted"} {
		t.Run(scenario, func(t *testing.T) {
			e := limitsFixture(t)
			const name = "tollarch/coding"
			e.g.setVisibilityCache(e.g.Access.SQLiteStore(), false, 1)
			cool := func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", "120")
				w.WriteHeader(http.StatusTooManyRequests)
			}
			slotRoute(t, e, "alpha", 1_000_000, cool)
			reply := poolReply(chatAPI)
			if scenario == "exhausted" {
				reply = cool
			}
			hits := slotRoute(t, e, "beta", 10_000_000, reply)
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":0}`, 200)
			user := "bob"
			if scenario == "denied" {
				// Bob's group grants all models. Carol may only use the primary.
				user = "carol"
				limitsRequest(t, e, "PUT", "/admin/api/model-access/alpha", "alice", "", `{"groups":["design"],"revision":0}`, 200)
			}
			key, _, err := e.g.Access.CreateScopedKey(t.Context(), user, "coding-only", access.ScopedKeyOptions{AllowedModels: []string{name}})
			if err != nil {
				t.Fatal(err)
			}
			check := func(available, backup bool, price float64) {
				t.Helper()
				data := limitsRequest(t, e, "GET", "/portal/api/models", "", key, "", 200).Body
				var dir struct{ Models []portalModelCard }
				if err := json.Unmarshal(data.Bytes(), &dir); err != nil {
					t.Fatal(err)
				}
				if !available {
					if len(dir.Models) != 0 {
						t.Fatalf("unavailable name returned: %s", data)
					}
					return
				}
				if len(dir.Models) != 1 || strings.Contains(data.String(), "alpha") || strings.Contains(data.String(), "beta") {
					t.Fatalf("unexpected directory: %s", data)
				}
				m := dir.Models[0]
				if m.ID != name || m.Name != name || !m.FixedName || m.ViaBackup != backup || m.Availability != "ready" || m.Price == nil || m.Price.Input == nil || *m.Price.Input != price || len(m.ClientProtocols) == 0 {
					t.Fatalf("wrong serving model: %s", data)
				}
			}
			check(true, false, 1)
			switch scenario {
			case "backup":
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 200)
				check(true, true, 10)
				limitsRequest(t, e, "POST", "/portal/api/try", "bob", "", `{"model":"tollarch/coding","protocol":"openai-chat","prompt":"hi"}`, 200)
				if hits.Load() != 2 {
					t.Fatalf("backup calls = %d", hits.Load())
				}
			case "denied":
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 403)
				check(false, false, 0)
				if hits.Load() != 0 {
					t.Fatal("called unauthorized backup")
				}
			case "disabled_primary":
				for _, ch := range e.g.channels.snapshot() {
					if ch.PublicModel == "alpha" {
						ch.Enabled = false
						if _, err := e.g.saveChannel(ch, false); err != nil {
							t.Fatal(err)
						}
					}
				}
				check(true, true, 10)
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 200)
				if hits.Load() != 1 {
					t.Fatalf("backup calls = %d", hits.Load())
				}
			case "exhausted":
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 429)
				check(false, false, 0)
			}
		})
	}
}

func TestFixedNameDeniedIntermediateBackup(t *testing.T) {
	e := limitsFixture(t)
	for _, id := range []string{"alpha", "beta"} {
		slotRoute(t, e, id, 1_000_000, poolReply(chatAPI))
	}
	hits := slotRoute(t, e, "gamma", 10_000_000, poolReply(chatAPI))
	for _, id := range []string{"alpha", "gamma"} {
		limitsRequest(t, e, "PUT", "/admin/api/model-access/"+id, "alice", "", `{"groups":["design"],"revision":0}`, 200)
	}
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
	for _, ch := range e.g.channels.snapshot() {
		if ch.PublicModel == "alpha" || ch.PublicModel == "beta" {
			ch.Enabled = false
			if _, err := e.g.saveChannel(ch, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kc", slotChat, 403)
	if hits.Load() != 0 {
		t.Fatal("sent request beyond the denied backup")
	}
	for _, path := range []string{"/portal/api/models", "/portal/api/slots"} {
		w := limitsRequest(t, e, "GET", path, "carol", "", "", 200)
		if strings.Contains(w.Body.String(), "tollarch/coding") {
			t.Errorf("%s advertised a blocked fixed name", path)
		}
	}
}
