package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

const free = -1

// videoRouteOf adds a route in format that takes video. A window or a price of
// zero is unknown; price is in USD for a million tokens, and free costs nothing.
func videoRouteOf(t *testing.T, e *env, id, format string, priority int32, window int, price float64, reply http.HandlerFunc) {
	t.Helper()
	ch, _ := addPoolDeployment(t, e, id, modelAPI(format), priority, reply)
	ch.InputModalities = []string{"text", "video"}
	if price != 0 {
		micros := int64(max(price, 0) * 1e6)
		ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &micros, OutputMicrodollarsPer1M: &micros}
	}
	if code, _, raw := e.do("PUT", "/admin/api/channels/"+id, "ka", ch); code != 200 {
		t.Fatalf("%s: %d %s", id, code, raw)
	}
	e.g.Catalog.SetModels(id, catalog.Model{ID: id + "-deployment", Context: window, MaxOutput: 10})
}

func requestIn(e *env, lang, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer kb")
	req.Header.Set("Accept-Language", lang)
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, req)
	return w
}

func setDailyLimit(t *testing.T, e *env, revision int, micros int64) {
	t.Helper()
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf(`{"revision":%d,"limits":[{"period":"daily","currency":"USD","amount":%d}]}`, revision, micros), 200)
}

// Under a limit, the card lists only the formats that have a route with a known
// longest input and a price, because the gateway refuses the others (INV-14).
func TestVideoFormatsUnderALimit(t *testing.T) {
	t.Parallel()
	const known, unknown = 1_000_000, 0
	type route struct {
		format string
		window int
		price  float64
	}
	for name, tc := range map[string]struct {
		routes  []route
		formats []string
		blocked string
	}{
		"both can be counted":          {[]route{{"openai-chat", known, 1}, {"anthropic", known, 1}}, []string{"openai-chat", "anthropic"}, ""},
		"no longest input for Chat":    {[]route{{"openai-chat", unknown, 1}, {"gemini", known, 1}}, []string{"gemini"}, ""},
		"no price for Chat":            {[]route{{"openai-chat", known, 0}, {"anthropic", known, 1}}, []string{"anthropic"}, ""},
		"no price for Gemini":          {[]route{{"openai-chat", known, 1}, {"gemini", known, 0}}, []string{"openai-chat"}, ""},
		"another route of the format":  {[]route{{"openai-chat", unknown, 1}, {"openai-chat", known, 1}}, []string{"openai-chat"}, ""},
		"no longest input at all":      {[]route{{"openai-chat", unknown, 1}, {"anthropic", unknown, 1}}, nil, "spending_limit"},
		"one of the two for each":      {[]route{{"openai-chat", unknown, 1}, {"anthropic", known, 0}}, nil, "spending_limit"},
		"Chat costs more than allowed": {[]route{{"openai-chat", known, 90}, {"gemini", known, 1}}, []string{"gemini"}, ""},
		"all cost more than allowed":   {[]route{{"openai-chat", known, 90}, {"anthropic", unknown, 1}}, nil, "spending_limit_too_low"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			for i, r := range tc.routes {
				videoRouteOf(t, e, string(rune('a'+i)), r.format, int32(20-i), r.window, r.price, clipReply(r.format))
			}
			setDailyLimit(t, e, 0, 50_000_000)
			v := poolCard(t, e, "bob").Video
			if v == nil || v.Accepted != (tc.blocked == "") || v.Blocked != tc.blocked || !slices.Equal(slices.Sorted(slices.Values(v.APIFormats)), slices.Sorted(slices.Values(tc.formats))) {
				t.Fatalf("the card says %+v, want formats %v, blocked %q", v, tc.formats, tc.blocked)
			}
			for format := range clipRequests {
				if code, body := sendClip(t, e, format, "kb"); (code == 200) != slices.Contains(tc.formats, format) {
					t.Errorf("a clip in %s got %d, the card lists %v: %s", format, code, v.APIFormats, body)
				}
			}
			limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
			if v := poolCard(t, e, "bob").Video; !v.Accepted || len(v.APIFormats) == 0 {
				t.Errorf("exempt from limits, the card says %+v", v)
			}
		})
	}
}

// Waiting does not help when one video needs more than the whole limit. The card
// and the refusal say so, and say how much it needs.
func TestVideoCostsMoreThanTheWholeLimit(t *testing.T) {
	t.Parallel()
	for format := range clipRequests {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			videoRouteOf(t, e, "a", format, 10, 1_000_000, 1, clipReply(format))
			setDailyLimit(t, e, 0, 500_000)
			if v := poolCard(t, e, "bob").Video; v == nil || v.Accepted || v.Blocked != "spending_limit_too_low" || len(v.APIFormats) != 0 {
				t.Fatalf("the card says %+v", v)
			}
			req := clipRequests[format]
			body := fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy")
			for lang, words := range map[string][]string{"en": {"1.01 USD", "0.50 USD", "raise"}, "zh-CN": {"1.01 USD", "0.50 USD", "调高"}} {
				w := requestIn(e, lang, req.path, body)
				got := readActionable(t, w, 402, "budget_exhausted")
				text := fmt.Sprint(got["message"])
				for _, word := range words {
					if !strings.Contains(text, word) {
						t.Errorf("%s: %q does not say %q", lang, text, word)
					}
				}
				if strings.Contains(text, "Wait") || strings.Contains(text, "重置") || got["resets_at"] != nil || got["limit_source"] != "group.day" || w.Header().Get("Retry-After") != "" {
					t.Errorf("%s: the answer asks to wait: %q, resets_at %v", lang, text, got["resets_at"])
				}
			}
			// The limit is large enough for a video, but mostly spent: the old text.
			setDailyLimit(t, e, 1, 1_500_000)
			if v := poolCard(t, e, "bob").Video; !v.Accepted {
				t.Fatalf("a video fits into the limit, the card says %+v", v)
			}
			seedLimitSpend(t, e, "bob", e.g.router().nowTime(), 1_000_000)
			got := readActionable(t, requestIn(e, "en", req.path, body), 402, "budget_exhausted")
			if text := fmt.Sprint(got["message"]); !strings.Contains(text, "is exhausted (1.00 USD / 1.50 USD)") || got["resets_at"] == nil {
				t.Errorf("a spent limit: %q, resets_at %v", text, got["resets_at"])
			}
		})
	}
}

// A provider whose longest input costs more than the limit is passed over, as one
// without a known longest input is. The card counts the one that can take it.
func TestVideoGoesToTheRouteThatFitsTheLimit(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	videoRouteOf(t, e, "a", "openai-chat", 20, 1_000_000, 1, func(http.ResponseWriter, *http.Request) { t.Error("the video went to the route that costs too much") })
	videoRouteOf(t, e, "b", "openai-chat", 10, 100_000, 1, clipReply("openai-chat"))
	setDailyLimit(t, e, 0, 500_000)
	if v := poolCard(t, e, "bob").Video; v == nil || !v.Accepted {
		t.Fatalf("the card says %+v", v)
	}
	if code, body := sendClip(t, e, "openai-chat", "kb"); code != 200 {
		t.Errorf("%d %s", code, body)
	}
}

// A limit that is nearly spent refuses the dear route for now, and the cheap one
// takes the video, as it does when the dear one costs more than the whole limit.
func TestVideoGoesToTheRouteThatFitsWhatIsLeft(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	videoRouteOf(t, e, "a", "openai-chat", 20, 1_000_000, 1, func(http.ResponseWriter, *http.Request) { t.Error("the video went to the route that costs too much") })
	videoRouteOf(t, e, "b", "openai-chat", 10, 100_000, 1, clipReply("openai-chat"))
	seedLimitSpend(t, e, "bob", e.g.router().nowTime(), 600_000)
	for revision, limit := range []int64{900_000, 1_500_000} {
		setDailyLimit(t, e, revision, limit)
		if code, body := sendClip(t, e, "openai-chat", "kb"); code != 200 {
			t.Errorf("limit %d: %d %s", limit, code, body)
		}
	}
	// Neither fits now. Waiting helps for both, and the answer says so.
	seedLimitSpend(t, e, "bob", e.g.router().nowTime(), 850_000)
	req := clipRequests["openai-chat"]
	got := readActionable(t, requestIn(e, "en", req.path, fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy")), 402, "budget_exhausted")
	if !strings.Contains(fmt.Sprint(got["message"]), "is exhausted") || got["resets_at"] == nil {
		t.Errorf("a spent limit: %v", got)
	}
}

// When every route costs too much, the answer names the smallest amount that
// would be enough.
func TestVideoRefusalNamesTheCheapestRoute(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	for i, price := range []float64{90, 60, 70} {
		videoRouteOf(t, e, string(rune('a'+i)), "openai-chat", int32(20-i), 1_000_000, price, clipReply("openai-chat"))
	}
	setDailyLimit(t, e, 0, 50_000_000)
	req := clipRequests["openai-chat"]
	got := readActionable(t, requestIn(e, "en", req.path, fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy")), 402, "budget_exhausted")
	if text := fmt.Sprint(got["message"]); !strings.Contains(text, "60.01 USD") {
		t.Errorf("the answer says %q", text)
	}
}

// A cheap route that rests takes the video as soon as it is back.
func TestVideoWaitsForTheCheapRoute(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	videoRouteOf(t, e, "a", "openai-chat", 20, 100_000, 1, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	videoRouteOf(t, e, "b", "openai-chat", 10, 1_000_000, 1, func(http.ResponseWriter, *http.Request) { t.Error("the video went to the route that costs too much") })
	setDailyLimit(t, e, 0, 500_000)
	sendClip(t, e, "openai-chat", "kb") // a answers 429 and rests
	req := clipRequests["openai-chat"]
	w := requestIn(e, "en", req.path, fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy"))
	if after := w.Header().Get("Retry-After"); w.Code != 503 || !strings.Contains(w.Body.String(), "rate_limited") || after == "" || after == "0" {
		t.Errorf("%d, Retry-After %q: %s", w.Code, after, w.Body)
	}
}

// A limit of zero is a pause. Neither the card nor the refusal speaks of a limit
// that is too low, also for a model that costs nothing.
func TestVideoWhileSpendingIsPaused(t *testing.T) {
	t.Parallel()
	for name, price := range map[string]float64{"a price": 1, "a model for free": free} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			videoRouteOf(t, e, "a", "openai-chat", 10, 1_000_000, price, clipReply("openai-chat"))
			setDailyLimit(t, e, 0, 0)
			if v := poolCard(t, e, "bob").Video; v == nil || v.Accepted || v.Blocked != "spending_paused" || len(v.APIFormats) != 0 {
				t.Fatalf("the card says %+v", v)
			}
			req := clipRequests["openai-chat"]
			got := readActionable(t, requestIn(e, "en", req.path, fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy")), 402, "budget_exhausted")
			if text := fmt.Sprint(got["message"]); strings.Contains(text, "cheaper") || strings.Contains(text, "whole spending limit") {
				t.Errorf("the answer says %q", text)
			}
		})
	}
}

// The longest answer can be what does not fit. Then the member can help.
func TestVideoFitsWithAShorterAnswer(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	videoRouteOf(t, e, "a", "openai-chat", 10, 1_000_000, 1, clipReply("openai-chat"))
	e.g.Catalog.SetModels("a", catalog.Model{ID: "a-deployment", Context: 1_000_000, MaxOutput: 65_536})
	setDailyLimit(t, e, 0, 1_050_000)
	ask := func(limit string) *httptest.ResponseRecorder {
		return requestIn(e, "en", "/v1/chat/completions", `{"model":"pool",`+limit+`"messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAAGGZ0eXBtcDQy"}}]}]}`)
	}
	got := readActionable(t, ask(""), 402, "budget_exhausted")
	if text := fmt.Sprint(got["message"]); !strings.Contains(text, "1.07 USD") || !strings.Contains(text, "max_tokens") {
		t.Errorf("the answer says %q", text)
	}
	if w := ask(`"max_tokens":1024,`); w.Code != 200 {
		t.Errorf("with a short answer: %d %s", w.Code, w.Body)
	}
}

// Every kind of limit counts: those of the member, of the key and of a group.
func TestAmountAboveAWholeLimit(t *testing.T) {
	limits := callLimits{
		quotaPolicy: quotaPolicy{
			limits: []quota.Limit{{Currency: "USD", Period: quota.Monthly, Amount: 9_000_000}},
			rates:  map[string]float64{"CNY": 0.1},
		},
		spendAmounts: spendAmounts{key: true, keyCurrency: "CNY", keyAmount: 50_000_000, pools: []access.GroupSharedPool{{SharedPoolWeeklyMicros: 7_000_000}}},
	}
	for amount, want := range map[int64]string{5_000_000: "", 5_000_001: "50.01 CNY / 50.00 CNY", 9_500_000: "9.50 USD / 9.00 USD"} {
		over, err := limits.smallerThan(amount, "USD")
		if err != nil || (over == nil) != (want == "") || over != nil && over.need()+" / "+over.whole() != want {
			t.Errorf("%d: %+v, %v, want %q", amount, over, err, want)
		}
	}
	if over, _ := limits.smallerThan(5_000_001, "USD"); !over.key || over.source != "key.total" || failureCause("denied", over.Error(), false) != causeKeyLimit {
		t.Errorf("the amount of the key: %+v (%s)", over, over.Error())
	}
	if over, err := limits.smallerThan(7_500_000, "USD"); err != nil || over == nil || over.key || over.source != "group_pool.week" || failureCause("denied", over.Error(), false) != causeLimit {
		t.Errorf("shared limit before key: %+v, %v", over, err)
	}
	limits.key = false
	if over, err := limits.smallerThan(7_000_001, "USD"); err != nil || over == nil || over.key || over.source != "group_pool.week" || over.need()+" / "+over.whole() != "7.01 USD / 7.00 USD" {
		t.Errorf("the amount of a group: %+v, %v", over, err)
	}
	if _, err := limits.smallerThan(1, "EUR"); err == nil {
		t.Error("an amount without an exchange rate fits")
	}
	tiny := clipOverLimit{needed: 1_201, limit: 1_200, currency: "USD"}
	if got := tiny.need() + " / " + tiny.whole(); got != "0.0013 USD / 0.0012 USD" {
		t.Errorf("small amounts read %s", got)
	}
}

// A tool can return JSON that looks like a video. Under a limit it stays data.
func TestToolResultsUnderALimitAreData(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	videoRouteOf(t, e, "a", "gemini", 10, 0, 1, clipReply("gemini"))
	setDailyLimit(t, e, 0, 50_000_000)
	for _, response := range []string{
		`{"fileData":{"fileUri":"https://www.youtube.com/watch?v=abc"}}`,
		`{"clip":{"inlineData":{"mimeType":"video/mp4","data":"v.mp4"}}}`,
		`{"rows":[{"type":"video","title":"x"},{"type":"file","title":"y"}]}`,
	} {
		w := limitsResponse(e, "POST", "/v1beta/models/pool:generateContent", "", "kb", `{"generationConfig":{"maxOutputTokens":10},"contents":[
			{"role":"user","parts":[{"text":"find"}]},{"role":"model","parts":[{"functionCall":{"name":"find","args":`+response+`}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"find","response":`+response+`}}]}]}`)
		if w.Code != 200 {
			t.Errorf("%s: %d %s", response, w.Code, w.Body)
		}
	}
}

// A video follows the limits that apply to every other request: the highest one
// of several groups, the shared one with its service accounts, the one of the key
// and a pause. The refusal names the limit, and the card agrees with it.
func TestVideoFollowsEveryKindOfLimit(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		videoRouteOf(t, e, "a", "openai-chat", 10, 1_000_000, 1, clipReply("openai-chat")) // a clip holds a little more than 1 USD
		req := clipRequests["openai-chat"]
		clip := func(key string) *httptest.ResponseRecorder {
			return limitsResponse(e, "POST", req.path, "", key, fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy"))
		}
		card := func(blocked string) {
			t.Helper()
			if v := poolCard(t, e, "bob").Video; v == nil || v.Blocked != blocked || v.Accepted != (blocked == "") {
				t.Errorf("the card says %+v, want blocked %q", v, blocked)
			}
		}
		refused := func(w *httptest.ResponseRecorder, source, message string, resets bool) {
			t.Helper()
			got := readActionable(t, w, 402, "budget_exhausted")
			if got["limit_source"] != source || !strings.Contains(fmt.Sprint(got["message"]), message) || (got["resets_at"] != nil) != resets || got["reason"] != nil {
				t.Errorf("want %s, %q, a reset %v: %s", source, message, resets, w.Body)
			}
		}

		put(limitsSettings, `{"revision":0,"settings":{"timezone":"UTC","exchange_rates":{"CNY":0.125}}}`)
		put("/admin/api/groups/design/members", `{"members":["bob"]}`)
		put(limitsGroup+"design", monthly(0, 500_000))
		card("spending_limit_too_low")
		refused(clip("kb"), "group.month", "more than the whole spending limit of 0.50 USD", false)
		put(limitsGroup+"eng", `{"revision":0,"limits":[{"period":"monthly","currency":"CNY","amount":16000000}]}`) // 2 USD
		put("/admin/api/groups/eng/members", `{"members":["bob"]}`)
		card("")
		if w := clip("kb"); w.Code != 200 {
			t.Errorf("within the highest limit of the groups: %d %s", w.Code, w.Body)
		}

		pool := func(micros int) {
			put("/admin/api/budget-pools/eng", fmt.Sprintf(`{"name":"Engineering","shared_pool_enabled":%t,"shared_pool_monthly_micros":%d}`, micros > 0, micros))
		}
		pool(500_000)
		card("spending_limit_too_low")
		refused(clip("kb"), "group_pool.month", "1.01 USD, more than the whole spending limit of 0.50 USD", false)
		pool(1_500_000)
		card("")
		job, _ := serviceAccountIn(t, e, "job", "eng")
		seedLimitSpend(t, e, job, e.g.router().nowTime(), 1_230_000)
		w := clip("kb")
		refused(w, "group_pool.month", "The monthly shared group limit is exhausted and resets at", true)
		if strings.Contains(w.Body.String(), "1.23") {
			t.Errorf("the refusal shows what others spent: %s", w.Body)
		}
		pool(0)

		small, _ := cappedKey(t, e, "bob", "small", 500_000)
		refused(clip(small), "key.total", "more than the whole spending limit of 0.50 USD", false)
		none, _ := cappedKey(t, e, "bob", "none", 0)
		refused(clip(none), "key.total", "The spending limit of this key is exhausted", false)

		setPause(t, e, limitsMember+"bob", 0, true)
		card("spending_paused")
		checkPaused(t, e, clip("kb"), "person.month", yourPause)
		dropPrice(e, "a")
		checkPaused(t, e, clip("kb"), "person.month", yourPause)
	})
}

// Nobody can resume the amount of a key, so an amount of zero is not a pause. It
// refuses every video all the same, also one that costs nothing.
func TestVideoWithAKeyWithoutMoney(t *testing.T) {
	limits := callLimits{spendAmounts: spendAmounts{key: true, keyCurrency: "USD"}}
	v := &portalVideoCapability{Accepted: true, routes: []videoRoute{{protocol: "openai-chat", currency: "USD"}}}
	if v.limitFormats(limits); v.Accepted || len(v.APIFormats) != 0 || v.Blocked != "spending_limit_too_low" {
		t.Errorf("the card says %+v", v)
	}
	limits.limits = []quota.Limit{{Layer: quota.LayerPerson, Currency: "USD", Period: quota.Monthly}}
	if v.limitFormats(limits); v.Accepted || v.Blocked != "spending_paused" {
		t.Errorf("paused as well, the card says %+v", v)
	}
}

// When a clip is refused because a whole limit is too small, the HTTP answer,
// the audit record and My usage name the same limit, amount and next step.
func TestVideoRefusalAgreesWithRecords(t *testing.T) {
	onBothStores(t, func(t *testing.T, e *env) {
		put := func(path, body string) { limitsRequest(t, e, "PUT", path, "alice", "", body, 200) }
		videoRouteOf(t, e, "a", "openai-chat", 10, 1_000_000, 1, clipReply("openai-chat"))
		req := clipRequests["openai-chat"]
		body := fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy")
		check := func(name, key, wantSource, wantAmount, wantNext, wantCause, wantReason string) {
			t.Helper()
			w := limitsResponse(e, "POST", req.path, "", key, body)
			e.g.Bus.Wait()
			got := readActionable(t, w, 402, "budget_exhausted")
			msg := fmt.Sprint(got["message"])
			if got["limit_source"] != wantSource || !strings.Contains(msg, wantAmount) || !strings.Contains(msg, wantNext) {
				t.Errorf("%s answer: source=%v msg=%q (want %s, %q, %q)", name, got["limit_source"], msg, wantSource, wantAmount, wantNext)
			}
			id := w.Header().Get("X-Tollarch-Request-Id")
			var audit struct {
				Rows []auditedRow `json:"rows"`
			}
			aw := limitsResponse(e, "GET", "/admin/api/audit?request_id="+id, "alice", "", "")
			if aw.Code != 200 {
				t.Fatalf("%s audit: %d %s", name, aw.Code, aw.Body)
			}
			if err := json.Unmarshal(aw.Body.Bytes(), &audit); err != nil {
				t.Fatal(err)
			}
			if len(audit.Rows) != 1 || audit.Rows[0].Cause != wantCause {
				t.Errorf("%s audit: want cause %s, got %+v", name, wantCause, audit.Rows)
			} else if wantCause == causeLimit && strings.Contains(audit.Rows[0].Error, "scoped key") {
				t.Errorf("%s audit error names key: %q", name, audit.Rows[0].Error)
			} else if wantSource == "group.month" && strings.Contains(audit.Rows[0].Error, "shared budget pool") {
				t.Errorf("%s audit error names shared pool: %q", name, audit.Rows[0].Error)
			}
			var usage struct {
				Recent []map[string]any `json:"recent"`
			}
			if err := json.Unmarshal(limitsRequest(t, e, "GET", "/portal/api/usage?request_id="+id, "bob", "", "", 200).Body.Bytes(), &usage); err != nil {
				t.Fatal(err)
			}
			if len(usage.Recent) != 1 || usage.Recent[0]["reason"] != wantReason {
				t.Errorf("%s usage: want reason %s, got %+v", name, wantReason, usage.Recent)
			}
		}

		// Both group limit (0.50) and key limit (0.80) are smaller than the clip (1.01).
		// Key check runs first, but the group limit cannot be bypassed by switching keys.
		put(limitsGroup+"eng", monthly(0, 500_000))
		key80, _ := cappedKey(t, e, "bob", "key-80", 800_000)
		check("group and key", key80, "group.month", "0.50 USD", "raise the limit", causeLimit, "budget_exceeded")

		// Raise group limit to 2.00, add shared group limit 0.50 alongside key 0.80.
		put(limitsGroup+"eng", monthly(1, 2_000_000))
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":500000}`)
		check("shared pool and key", key80, "group_pool.month", "0.50 USD", "raise the limit", causeLimit, "budget_exceeded")

		// Raise shared group limit to 2.00; now only the key limit (0.50) is too small.
		put("/admin/api/budget-pools/eng", `{"name":"Engineering","shared_pool_enabled":true,"shared_pool_monthly_micros":2000000}`)
		key50, _ := cappedKey(t, e, "bob", "key-50", 500_000)
		check("key only", key50, "key.total", "0.50 USD", "Use a key with a higher amount", causeKeyLimit, "key_budget_exceeded")
	})
}
