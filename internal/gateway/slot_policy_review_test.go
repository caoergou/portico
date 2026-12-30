package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
)

func replacementFixture(t *testing.T) *env {
	t.Helper()
	e := limitsFixture(t)
	slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	return e
}

func TestSlotPolicyReview(t *testing.T) {
	for _, name := range []string{"live", "removed", "grant", "quota", "legacy", "unavailable", "reopen", "sunset", "hosted", "streaming", "combined", "context"} {
		t.Run(name, func(t *testing.T) {
			e := replacementFixture(t)
			call := func(key string) {
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, slotChat, 200)
			}
			blocked := func(reason string) {
				t.Helper()
				review := getSlotDecision(t, e, updateCoding)
				if review.Allowed || !slices.Contains(review.Reasons, reason) {
					t.Fatalf("%s not blocked: checks %v reasons %v", reason, review.Checks, review.Reasons)
				}
				saveReviewedSlot(t, e, updateCoding, review, 409)
				limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", updateCoding, 200)
			}
			switch name {
			case "live":
				call("kb")
				before := getSlotDecision(t, e, updateCoding)
				limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", updateCoding, 200)
				saveReviewedSlot(t, e, updateCoding, before, 409)
			case "removed":
				for _, m := range []string{"alpha", "beta"} {
					limitsRequest(t, e, "PUT", "/admin/api/model-access/"+m, "alice", "", `{"groups":["design"],"revision":0}`, 200)
				}
				call("kc")
				limitsRequest(t, e, "POST", "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"alpha","revision":1}]}`, 200)
				review := getSlotDecision(t, e, updateCoding)
				if !review.Allowed {
					t.Fatalf("unusable migration: %v", review.Reasons)
				}
				saveReviewedSlot(t, e, updateCoding, review, 200)
				call("kc")
			case "grant":
				call("kb")
				limitsRequest(t, e, "PUT", "/admin/api/model-access/beta", "alice", "", `{"groups":["design"],"revision":0}`, 200)
				blocked("access")
			case "quota":
				call("kb")
				group := e.g.Cfg.Groups["eng"]
				group.Quota = map[string]map[string]float64{"model:managed/alpha": {"input_tokens": 20}}
				e.g.Cfg.Groups["eng"] = group
				blocked("billing")
			case "legacy":
				row := meter.Row{Time: time.Now().UTC().Add(-time.Minute), RequestID: "old-client", Origin: meter.OriginClient, User: "bob", KeyID: "kb", Client: "codex", Capability: "model:managed/alpha", RequestedModel: "tollarch/coding", SlotRevision: 1, Status: "ok", Attempts: []meter.Attempt{{Status: "ok", DeploymentID: "alpha", Revision: 1, UpstreamModel: "alpha", ClientProtocol: string(chatAPI), Stream: new(false)}}}
				if err := e.g.Ledger.Record(row); err != nil {
					t.Fatal(err)
				}
				requireSlotConfirmation(t, e, updateCoding, "tools")
			case "unavailable":
				call("kb")
				c, _ := e.g.findChannel("beta")
				c.Enabled = false
				if _, err := e.g.saveChannel(c, false); err != nil {
					t.Fatal(err)
				}
				blocked("unavailable")
			case "reopen":
				call("kb")
				saveReviewedSlot(t, e, updateCoding, getSlotDecision(t, e, updateCoding), 200)
				w := limitsRequest(t, e, "GET", adminSlotsPath, "alice", "", "", 200)
				var list struct {
					Slots []struct {
						Revision int
						Previous struct {
							Primary string   `json:"primary_model"`
							Chain   []string `json:"fallback_models"`
						}
					}
				}
				if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list.Slots) != 1 || list.Slots[0].Revision != 2 || list.Slots[0].Previous.Primary != "alpha" || list.Slots[0].Previous.Chain == nil || len(list.Slots[0].Previous.Chain) != 0 {
					t.Fatalf("lost previous binding on refresh: %s", w.Body)
				}
			case "sunset":
				e.g.Catalog = catalog.New()
				e.g.Catalog.SetModels("openai", catalog.Model{ID: "beta", SunsetDate: "2002-01-01"})
				c := slotChannel("beta")
				c.BaseURL = "https://api.openai.com/v1"
				if !e.g.slotRouteRetired(c) {
					t.Fatal("accepted a retired model without a synchronized account")
				}
			case "hosted":
				limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", `{"web_search_options":{},"tools":[{"type":"function","function":{"name":"private_tool","parameters":{"type":"object"}}}],`+slotChat[1:], 200)
				slotToolEvidence(t, e, "beta", "passed", "tool_roundtrip_ok")
				requireSlotConfirmation(t, e, updateCoding, "tools")
			case "streaming", "combined", "context":
				a := meter.Attempt{Status: "ok", DeploymentID: "alpha", Revision: 1, UpstreamModel: "alpha", ClientProtocol: string(chatAPI), Stream: new(name != "context"), SlotNeeds: &meter.SlotNeeds{Tools: name == "combined"}, Dims: []meter.Dim{{Dim: "input_tokens", Quantity: 23}, {Dim: "cache_read_tokens", Quantity: 11}}}
				if err := e.g.Ledger.Record(meter.Row{Time: time.Now().UTC().Add(-time.Minute), RequestID: "usage", Origin: meter.OriginClient, User: "bob", KeyID: "kb", Client: "codex", Capability: "model:managed/alpha", RequestedModel: "tollarch/coding", SlotRevision: 1, Status: "ok", Attempts: []meter.Attempt{a}}); err != nil {
					t.Fatal(err)
				}
				switch name {
				case "context":
					c, _ := e.g.findChannel("beta")
					r := slotReview{Checks: map[string]string{}}
					r.Traffic.observe(a)
					e.g.slotRouteEvidence(&r, c, 33)
					if r.Checks["context"] != "incompatible" {
						t.Fatal("cached context lost")
					}
					r.Checks = map[string]string{}
					e.g.slotRouteEvidence(&r, c, 34)
					if r.Checks["context"] != "verified" {
						t.Fatal("full context not recognized")
					}
					return
				case "streaming":
					requireSlotConfirmation(t, e, updateCoding, "streaming")
					for _, detail := range []string{"invalid_stream", "missing_terminal", "no_text_delta"} {
						saveSlotProbe(t, e, "beta", "streaming", "failed", detail)
						requireSlotConfirmation(t, e, updateCoding, "streaming")
					}
				case "combined":
					slotToolEvidence(t, e, "beta", "passed", "tool_roundtrip_ok")
				}
				saveSlotProbe(t, e, "beta", "streaming", "passed", "stream_completed")
				if name == "combined" {
					requireSlotConfirmation(t, e, updateCoding, "tools")
					return
				}
				if v := getSlotDecision(t, e, updateCoding); v.Checks["streaming"] != "verified" || !v.Allowed {
					t.Fatalf("missing stream verification: %v %v", v.Checks, v.Reasons)
				}
			}
		})
	}
}

func TestSlotPendingToolBlocksReplacement(t *testing.T) {
	e := limitsFixture(t)
	started, release := make(chan struct{}), make(chan struct{})
	slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		poolReply(chatAPI)(w, r)
	})
	slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", createCoding, 200)
	review := getSlotDecision(t, e, updateCoding)
	done := make(chan int, 1)
	go func() {
		body := strings.Replace(slotChat, `"messages"`, `"tools":[{"type":"function","function":{"name":"private_tool","parameters":{"type":"object"}}}],"messages"`, 1)
		done <- limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", body).Code
	}()
	defer func() {
		close(release)
		if status := <-done; status != 200 {
			t.Errorf("in-flight call failed: %v", status)
		}
	}()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("request did not reach current target")
	}
	saveReviewedSlot(t, e, updateCoding, review, 409)
}
