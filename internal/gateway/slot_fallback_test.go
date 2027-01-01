package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
)

const slotChat = `{"model":"tollarch/coding","max_tokens":10,"messages":[{"role":"user","content":"test"}]}`

func slotRoute(t *testing.T, e *env, name string, price int64, reply http.HandlerFunc) *atomic.Int32 {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); reply(w, r) }))
	t.Cleanup(srv.Close)
	ch := slotChannel(name)
	ch.BaseURL = srv.URL + "/v1"
	ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &price, OutputMicrodollarsPer1M: &price}
	if _, err := e.g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	return &hits
}

func TestSlotFallbackChecksBeforeEgress(t *testing.T) {
	for _, tt := range []struct {
		name string
		want int
	}{
		{"success", 200}, {"budget", 402}, {"revoked", 403}, {"unknown", 503}, {"usage", 429}, {"sse-usage", 429}, {"daily", 429},
		{"confirmed", 200}, {"fallback-disabled", 429}, {"interrupted", 200}, {"incompatible", 400}, {"hosted", 429},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := limitsFixture(t)
			a := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
				if tt.name == "revoked" {
					code, _, _ := e.do("PUT", "/admin/api/model-access/beta", "ka", map[string]any{"groups": []string{}, "revision": 1})
					if code != 200 {
						t.Errorf("revoke %d", code)
					}
				}
				switch tt.name {
				case "interrupted":
					writeProtocolReply(w, string(chatAPI), "interrupted")
					return
				case "sse-usage":
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(429)
					fmt.Fprint(w, `data: {"error":{"type":"limit"},"usage":{"prompt_tokens":11,"completion_tokens":7}}`+"\n\n")
					return
				case "confirmed":
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(503)
					fmt.Fprint(w, openAIOverloaded)
					return
				}
				if tt.name == "unknown" {
					w.WriteHeader(503)
					return
				}
				w.WriteHeader(429)
				if tt.name == "usage" {
					fmt.Fprint(w, `{"error":{"type":"limit"},"usage":{"prompt_tokens":11,"completion_tokens":7}}`)
				}
			})
			b := slotRoute(t, e, "beta", 10_000_000, poolReply(chatAPI))
			c := slotRoute(t, e, "gamma", 1_000_000, poolReply(chatAPI))
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
			key, body := "kb", slotChat
			switch tt.name {
			case "daily":
				group := e.g.Cfg.Groups["eng"]
				group.Quota = map[string]map[string]float64{"model:managed/beta": {"input_tokens": 0}}
				e.g.Cfg.Groups["eng"] = group
			case "revoked":
				// This member has no wildcard grant. Remove B while A is in flight.
				key = "kc"
				for _, id := range []string{"alpha", "beta", "gamma"} {
					limitsRequest(t, e, "PUT", "/admin/api/model-access/"+id, "alice", "", `{"groups":["design"],"revision":0}`, 200)
				}
			case "confirmed":
				setRouteProvider(t, e, "alpha", "openai")
			case "fallback-disabled":
				body = `{"provider":{"allow_fallbacks":false},` + slotChat[1:]
			case "hosted":
				body = `{"web_search_options":{},` + slotChat[1:]
			case "interrupted", "sse-usage":
				body = `{"stream":true,` + slotChat[1:]
			case "incompatible":
				body = `{"logprobs":true,` + slotChat[1:]
				ch := slotChannel("beta")
				ch.Revision, ch.Protocol = 1, string(responsesAPI)
				if _, err := e.g.saveChannel(ch, false); err != nil {
					t.Fatal(err)
				}
			}
			if tt.name == "budget" {
				limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":500}]}`, 200)
			}
			w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", key, body, tt.want)
			if tt.name == "daily" {
				readActionable(t, w, 429, "quota_exhausted")
			}
			row := limitsLedgerEvent(t, e, w)
			var attempts []meter.Attempt
			n, target := 1, "alpha"
			if tt.want == 200 && tt.name != "interrupted" {
				n, target = 2, "beta"
			}
			if json.Unmarshal([]byte(row.AttemptsJSON), &attempts) != nil || len(attempts) != n || attempts[0].UpstreamModel != "alpha" || a.Load() != 1 || int(b.Load()) != n-1 || c.Load() != 0 ||
				row.Capability != "model:managed/"+target || row.RequestedModel != "tollarch/coding" || row.SlotRevision != 1 || row.UpstreamModel != target {
				t.Fatalf("calls %d/%d/%d, row %+v", a.Load(), b.Load(), c.Load(), row)
			}
			if n == 2 && (row.Microdollars == nil || *row.Microdollars != 180 || row.CostPending) {
				t.Fatalf("wrong price: %+v", row)
			}
			if tt.name == "interrupted" {
				validateProtocolResponse(t, string(chatAPI), "interrupted", w.Body.String())
			}
			if (tt.name == "usage" || tt.name == "sse-usage") && (row.Microdollars == nil || *row.Microdollars != 18 || w.Header().Get("X-Should-Retry") != "false") {
				t.Fatalf("lost billed refusal: %+v", row)
			}
			if tt.name == "budget" {
				var holds int
				if err := e.g.Access.SQLiteStore().DB().QueryRow(`SELECT count(*) FROM quota_reservations WHERE user_id='bob'`).Scan(&holds); err != nil || holds != 0 {
					t.Fatalf("left %d holds: %v", holds, err)
				}
			}
			if tt.name == "budget" || tt.name == "revoked" || tt.name == "incompatible" {
				if !row.CostPending || row.Microdollars != nil || row.Status != "error" || strings.Contains(w.Body.String(), "beta") {
					t.Fatalf("standby refusal: %+v %s", row, w.Body)
				}
			}
		})
	}
}

// The chain belongs to the captured revision, even when edited during A.
// A successful standby's signed pin must never silently replay on the primary.
func TestSlotFallbackChainAndPin(t *testing.T) {
	e := limitsFixture(t)
	a := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, r *http.Request) {
		const edit = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["gamma"],"revision":1}`
		preview := limitsResponse(e, "POST", reviewSlotURL, "alice", "", edit)
		var decision slotDecision
		if preview.Code != 200 || json.Unmarshal(preview.Body.Bytes(), &decision) != nil || !decision.Allowed || decision.Traffic.Members != 1 {
			t.Errorf("failed to include plain in-flight caller in review %d: %s", preview.Code, preview.Body)
			w.WriteHeader(500)
			return
		}
		update := limitsResponse(e, "PUT", adminSlotsPath, "alice", "", reviewedSlotRequest(edit, decision))
		if update.Code != 200 {
			t.Errorf("switch chain: %d", update.Code)
		}
		w.WriteHeader(429)
	})
	b := slotRoute(t, e, "beta", 2_000_000, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(429) })
	c := slotRoute(t, e, "gamma", 3_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
	w := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	row := limitsLedgerEvent(t, e, w)
	if a.Load() != 1 || b.Load() != 1 || c.Load() != 1 || row.SlotRevision != 1 || row.Capability != "model:managed/gamma" || row.Microdollars == nil || *row.Microdollars != 54 {
		t.Fatalf("switched mid-chain: %+v", row)
	}
	pin := w.Header().Get(sessionPinHeader)
	if pin == "" {
		t.Fatal("missing standby pin")
	}
	pinned := func(want int) {
		t.Helper()
		r := httptest.NewRequest("POST", "/v1/chat/completions", strings.NewReader(slotChat))
		r.Header.Set("Authorization", "Bearer kb")
		r.Header.Set(sessionPinHeader, pin)
		out := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(out, r)
		e.g.Bus.Wait()
		if out.Code != want {
			t.Fatalf("pin: %d %s", out.Code, out.Body)
		}
	}
	pinned(200)
	offline := slotChannel("alpha")
	offline.Revision, offline.Enabled = 1, false
	if _, err := e.g.saveChannel(offline, false); err != nil {
		t.Fatal(err)
	}
	pinned(200)
	offline.Revision, offline.Enabled = 2, true
	if _, err := e.g.saveChannel(offline, false); err != nil {
		t.Fatal(err)
	}
	const clear = `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":[],"revision":2}`
	// Check the administrator acknowledges uncertain continuity. A pin
	// cannot silently move to the primary after removing the standby.
	requireSlotConfirmation(t, e, clear, "continuation")
	if a.Load() != 1 || b.Load() != 1 || c.Load() != 3 {
		t.Fatal("review replayed a request")
	}
	pinned(200)
	plan := requireSlotConfirmation(t, e, clear, "continuation")
	pinned(200)
	saveReviewedSlot(t, e, clear, plan, 200)
	pinned(400)
	e.g.DemoTime = time.Now().Add(31 * 24 * time.Hour)
	pinned(400)
	if a.Load() != 1 || b.Load() != 1 || c.Load() != 5 {
		t.Fatalf("wrong pinned deployment: %d/%d/%d", a.Load(), b.Load(), c.Load())
	}
}

func TestSlotFallbackRejectsChangedDeployment(t *testing.T) {
	e := limitsFixture(t)
	var moved atomic.Int32
	replacement := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		moved.Add(1)
		poolReply(chatAPI)(w, r)
	}))
	t.Cleanup(replacement.Close)
	first := slotRoute(t, e, "alpha", 1_000_000, func(w http.ResponseWriter, _ *http.Request) {
		ch := slotChannel("beta")
		ch.Revision, ch.BaseURL, ch.UpstreamModel = 1, replacement.URL+"/v1", "moved-model"
		if _, err := e.g.saveChannel(ch, false); err != nil {
			t.Error(err)
		}
		w.WriteHeader(429)
	})
	second := slotRoute(t, e, "beta", 2_000_000, poolReply(chatAPI))
	third := slotRoute(t, e, "gamma", 3_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
	w := limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", slotChat)
	row := limitsLedgerEvent(t, e, w)
	if first.Load() != 1 || second.Load() != 0 || third.Load() != 0 || moved.Load() != 0 || row.Capability != "model:managed/alpha" || w.Code != 503 {
		t.Fatalf("channel changed mid-flight: status=%d primary=%d standby=%d moved=%d third=%d capability=%s", w.Code, first.Load(), second.Load(), moved.Load(), third.Load(), row.Capability)
	}
}

func TestSlotFallbackNoReplayForWrappedGeminiTools(t *testing.T) {
	for _, wrapper := range []string{"generateContentRequest", "generate_content_request"} {
		t.Run(wrapper, func(t *testing.T) {
			e := limitsFixture(t)
			var calls [3]atomic.Int32
			for i, name := range []string{"alpha", "beta", "gamma"} {
				upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls[i].Add(1)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(429)
					fmt.Fprint(w, `{"error":{"code":429,"message":"busy"}}`)
				}))
				t.Cleanup(upstream.Close)
				if _, err := e.g.saveChannel(newGeminiTestChannel(name, name, "gemini-2.5-flash", upstream.URL, 10), true); err != nil {
					t.Fatal(err)
				}
			}
			limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", slotChain, 200)
			body := fmt.Sprintf(`{%q:{"contents":[{"role":"user","parts":[{"text":"test"}]}],"tools":[{"googleSearch":{}}]}}`, wrapper)
			limitsRequest(t, e, "POST", "/v1beta/models/tollarch/coding:generateContent", "", "kb", body, 429)
			if calls[0].Load() != 1 || calls[1].Load() != 0 || calls[2].Load() != 0 {
				t.Fatalf("hosted tool replayed: %d/%d/%d", calls[0].Load(), calls[1].Load(), calls[2].Load())
			}
		})
	}
}

func TestRemovedSlotTargetFailsOverOrReportsNoVendorInsteadOf403(t *testing.T) {
	e := limitsFixture(t)
	alphaHits := slotRoute(t, e, "alpha", 1_000_000, poolReply(chatAPI))
	betaHits := slotRoute(t, e, "beta", 1_000_000, poolReply(chatAPI))
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/coding","primary_model":"alpha","fallback_models":["beta"],"revision":0}`, 200)
	limitsRequest(t, e, "PUT", adminSlotsPath, "alice", "", `{"name":"tollarch/solo","primary_model":"alpha","revision":0}`, 200)

	// Archive alpha's sole route so alpha has zero active channels.
	limitsRequest(t, e, "POST", "/admin/api/channels/archive", "alice", "", `{"routes":[{"id":"alpha","revision":1}]}`, 200)

	// 1. Entitled caller on slot with healthy fallback must fail over cleanly (200), not 403.
	wFallback := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", slotChat, 200)
	rowFallback := limitsLedgerEvent(t, e, wFallback)
	if alphaHits.Load() != 0 || betaHits.Load() != 1 || rowFallback.Capability != "model:managed/beta" {
		t.Fatalf("expected fallback to beta after primary removal, got alpha=%d beta=%d row=%+v", alphaHits.Load(), betaHits.Load(), rowFallback)
	}

	// 2. Entitled caller on slot with zero remaining target routes must get 503 no_vendor (not 403 not_entitled).
	soloBody := `{"model":"tollarch/solo","max_tokens":10,"messages":[{"role":"user","content":"test"}]}`
	wSolo := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kb", soloBody, 503)
	readActionable(t, wSolo, 503, "no_vendor")

	// 3. Unentitled caller must still receive 403 not_entitled.
	wDenied := limitsRequest(t, e, "POST", "/v1/chat/completions", "", "kc", soloBody, 403)
	readActionable(t, wDenied, 403, "not_entitled")
}
