package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

// clipRequests sends the same small clip in each format that has one.
var clipRequests = map[string]struct{ path, body string }{
	"openai-chat": {"/v1/chat/completions", `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":[
		{"type":"text","text":"What happens?"},{"type":"video_url","video_url":{"url":"data:video/mp4;base64,%s"}}]}]}`},
	"anthropic": {"/v1/messages", `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":[
		{"type":"text","text":"What happens?"},{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"%s"}}]}]}`},
	"gemini": {"/v1beta/models/pool:generateContent", `{"contents":[{"role":"user","parts":[
		{"text":"What happens?"},{"inlineData":{"mimeType":"video/mp4","data":"%s"}}]}]}`},
}

func sendClip(t *testing.T, e *env, format, key string) (int, string) {
	t.Helper()
	req := clipRequests[format]
	w := limitsResponse(e, "POST", req.path, "", key, fmt.Sprintf(req.body, base64.StdEncoding.EncodeToString([]byte("a small clip"))))
	return w.Code, w.Body.String()
}

func poolCard(t *testing.T, e *env, user string) portalModelCard {
	t.Helper()
	w := limitsRequest(t, e, "GET", "/portal/api/models", user, "", "", 200)
	var out struct {
		Models []portalModelCard `json:"models"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	for _, m := range out.Models {
		if m.ID == "pool" {
			return m
		}
	}
	t.Fatalf("no card for the model: %s", w.Body)
	return portalModelCard{}
}

func clipReply(protocol string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if protocol == "gemini" {
			_, _ = w.Write([]byte(`{"candidates":[{"content":{"role":"model","parts":[{"text":"A clip."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":11,"candidatesTokenCount":7}}`))
			return
		}
		writeProtocolReply(w, protocol, "completion")
	}
}

// The card promises exactly what the gateway then does with a clip (INV-14).
func TestVideoVerdictMatchesTheGateway(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		protocol string
		policy   []string
		catalog  bool
		formats  []string
		blocked  string
	}{
		{"openai-chat", nil, true, []string{"openai-chat"}, ""},
		{"openai-chat", []string{"text", "image"}, true, nil, "policy"},
		{"openai-chat", []string{"text", "video"}, false, []string{"openai-chat"}, ""},
		{"gemini", nil, true, []string{"gemini"}, ""},
		{"gemini", []string{"text"}, true, nil, "policy"},
		{"gemini", []string{"text", "image", "video"}, true, []string{"gemini"}, ""},
		{"anthropic", nil, true, []string{"anthropic"}, ""},
		{"anthropic", []string{"text", "image"}, true, nil, "policy"},
		{"anthropic", []string{"text", "video"}, false, []string{"anthropic"}, ""},
		{"openai-responses", []string{"text", "video"}, true, nil, "format"},
		{"openai-responses", nil, true, nil, "format"},
	} {
		t.Run(fmt.Sprint(tc.protocol, tc.policy, tc.catalog), func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			ch, _ := addPoolDeployment(t, e, "a", modelAPI(tc.protocol), 10, clipReply(tc.protocol))
			if tc.policy != nil {
				ch.InputModalities = tc.policy
				if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
					t.Fatalf("set the policy: %d %s", code, raw)
				}
			}
			if tc.catalog {
				e.g.Catalog.SetModels("", catalog.Model{ID: "a-deployment", Name: "Pool", Modalities: &catalog.Modalities{Input: []string{"text", "image", "video"}, Output: []string{"text"}}})
			}
			v := poolCard(t, e, "bob").Video
			if v == nil {
				t.Fatal("the card says nothing about video")
			}
			if v.Accepted != (tc.formats != nil) || v.Blocked != tc.blocked || !slices.Equal(v.APIFormats, tc.formats) {
				t.Fatalf("accepted=%t blocked=%q formats=%v, want formats %v, blocked %q", v.Accepted, v.Blocked, v.APIFormats, tc.formats, tc.blocked)
			}
			for format := range clipRequests {
				code, body := sendClip(t, e, format, "kb")
				if want := slices.Contains(tc.formats, format); (code == 200) != want || !want && code != 400 {
					t.Errorf("a clip in %s got %d, the card says accepted=%t: %s", format, code, want, body)
				}
			}
		})
	}
}

// The gateway passes a clip on a route without an input policy, but nothing
// says that the model can read it. A failed test does not change that.
func TestVideoVerdictWithoutInformation(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	ch, _ := addPoolDeployment(t, e, "a", chatAPI, 10, clipReply("openai-chat"))
	if v := poolCard(t, e, "bob").Video; v != nil {
		t.Fatalf("nothing is known about video, the card says %+v", v)
	}
	card := portalModelCard{ID: "pool"}
	for status, want := range map[string]string{"failed": "unknown", "passed": ""} {
		v := videoCapability(&card, []videoRoute{{protocol: ch.Protocol, probe: &featureProbeResult{Status: status, Feature: "video", Current: true}}})
		if v == nil || v.Blocked != want || v.Accepted != (want == "") {
			t.Errorf("after a %s test: %+v, want blocked %q", status, v, want)
		}
	}
}

// Two routes serve the model: one refuses video, the other takes it.
func TestVideoVerdictOfSeveralRoutes(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	for id, policy := range map[string][]string{"a": {"text", "image"}, "b": {"text", "video"}} {
		ch, _ := addPoolDeployment(t, e, id, chatAPI, 10, clipReply("openai-chat"))
		ch.InputModalities = policy
		if code, _, raw := e.do("PUT", "/admin/api/channels/"+id, "ka", ch); code != 200 {
			t.Fatalf("set the policy of %s: %d %s", id, code, raw)
		}
	}
	if v := poolCard(t, e, "bob").Video; v == nil || !v.Accepted {
		t.Fatalf("one route takes video, the card says %+v", v)
	}
	if code, body := sendClip(t, e, "openai-chat", "kb"); code != 200 {
		t.Fatalf("the route that takes video was not used: %d %s", code, body)
	}
}

// Without the longest input of the model, the cost of a clip has no upper bound,
// so a limit refuses it. The card says so before the member sends one.
func TestVideoVerdictUnderASpendingLimit(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	pricedPoolDeployment(t, e, "a", 10, clipReply("openai-chat"))
	e.g.Catalog.SetModels("", catalog.Model{ID: "a-deployment", Name: "Pool", Modalities: &catalog.Modalities{Input: []string{"text", "video"}, Output: []string{"text"}}})
	check := func(step string, accepted bool, blocked string) {
		t.Helper()
		if v := poolCard(t, e, "bob").Video; v == nil || v.Accepted != accepted || v.Blocked != blocked || !v.RouteAllowed {
			t.Fatalf("%s: %+v, want accepted=%t blocked=%q", step, v, accepted, blocked)
		}
		code, body := sendClip(t, e, "openai-chat", "kb")
		if (code == 200) != accepted || !accepted && (!strings.Contains(body, "request_cost_unbounded") || !strings.Contains(body, "longest input of the model")) {
			t.Fatalf("%s: the clip got %d %s", step, code, body)
		}
	}
	check("no limit", true, "")
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":100000000}]}`, 200)
	check("a limit applies", false, "spending_limit")
	limitsRequest(t, e, "PUT", "/admin/api/limits/models/managed/pool", "alice", "", `{"revision":0,"quota_exempt":true}`, 200)
	check("the model is exempt from limits", true, "")
}

// Under a limit, a clip holds the cost of the longest input that the model reads,
// and the member pays what the provider counted.
func TestVideoHoldsTheLongestInput(t *testing.T) {
	t.Parallel()
	const window, hold = 1_000_000, 1_000_010 // one micro-dollar a token, and up to 10 tokens of answer
	e := limitsFixture(t)
	var held atomic.Int64
	first := pricedPoolDeployment(t, e, "a", 20, clipReply("openai-chat"))
	second := pricedPoolDeployment(t, e, "b", 10, func(w http.ResponseWriter, r *http.Request) {
		var sum int64
		if err := e.g.Access.SQLiteStore().DB().QueryRowContext(r.Context(), `SELECT COALESCE(SUM(amount),0) FROM quota_reservations WHERE user_id='bob'`).Scan(&sum); err != nil {
			t.Error(err)
		}
		held.Store(sum)
		clipReply("openai-chat")(w, r)
	})
	// Only the second route has a known longest input. The first one is passed over.
	e.g.Catalog.SetModels("", catalog.Model{ID: "a-deployment", Name: "Pool", Modalities: &catalog.Modalities{Input: []string{"text", "video"}, Output: []string{"text"}}})
	e.g.Catalog.SetModels("b", catalog.Model{ID: "b-deployment", Context: window})
	setLimit := func(revision, amount int) {
		t.Helper()
		limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", fmt.Sprintf(`{"revision":%d,"limits":[{"period":"daily","currency":"USD","amount":%d}]}`, revision, amount), 200)
	}
	setLimit(0, 100*hold)
	if v := poolCard(t, e, "bob").Video; v == nil || !v.Accepted {
		t.Fatalf("the card says %+v", v)
	}
	send := func(content string) *httptest.ResponseRecorder {
		held.Store(0)
		return limitsResponse(e, "POST", "/v1/chat/completions", "", "kb", `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":`+content+`}]}`)
	}
	const data = "data:video/mp4;base64,AAAAGGZ0eXBtcDQy"
	const link = `[{"type":"text","text":"What happens?"},{"type":"video_url","video_url":{"url":"https://example.com/v.mp4?token=secret"}}]`
	spent := int64(0)
	for name, content := range map[string]string{
		"a link":                         link,
		"in the request":                 `[{"type":"video_url","video_url":{"url":"` + data + `"}}]`,
		"no type, beside a plain string": `["What happens?",{"video_url":{"url":"` + data + `"}}]`,
	} {
		w := send(content)
		if w.Code != 200 || held.Load() != hold {
			t.Errorf("%s: %d, held %d, want %d: %s", name, w.Code, held.Load(), hold, w.Body)
			continue
		}
		row := limitsLedgerEvent(t, e, w)
		if row.Microdollars == nil || *row.Microdollars <= 0 || *row.Microdollars >= window {
			t.Errorf("%s: the member pays %v", name, row.Microdollars)
			continue
		}
		spent += *row.Microdollars
		if raw, _ := json.Marshal(row); strings.Contains(string(raw), "example.com") {
			t.Errorf("the record holds the address: %s", raw)
		}
	}
	if lim := readLimitsMember(t, e, "kb", "").Limits[0]; lim.Spent == nil || *lim.Spent != spent {
		t.Errorf("the limit counts %+v, want %d", lim, spent)
	}
	if w := send(`"no clip"`); w.Code != 200 || first.Load() != 1 {
		t.Errorf("text: %d, %d requests at the first route", w.Code, first.Load())
	}
	before := second.Load()
	setLimit(1, hold/2)
	readActionable(t, send(link), 402, "budget_exhausted")
	if second.Load() != before || first.Load() != 1 {
		t.Error("a clip that can cost more than the limit was sent")
	}
}

// Responses suppliers take a video in the field of a picture. A limit counts it
// as the video that it is.
func TestVideoInTheFieldOfAPictureIsHeldAsVideo(t *testing.T) {
	t.Parallel()
	e := limitsFixture(t)
	ch, hits := addPoolDeployment(t, e, "a", responsesAPI, 10, clipReply("openai-responses"))
	million := int64(1_000_000)
	ch.RateCard = &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
	if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
		t.Fatalf("%d %s", code, raw)
	}
	limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":999999}]}`, 200)
	send := func() *httptest.ResponseRecorder {
		return limitsResponse(e, "POST", "/v1/responses", "", "kb", `{"model":"pool","store":false,"max_output_tokens":10,"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:video/mp4;base64,AAAAGGZ0eXBtcDQy"}]}]}`)
	}
	readActionable(t, send(), 400, "request_cost_unbounded")
	e.g.Catalog.SetModels("a", catalog.Model{ID: "a-deployment", Context: 1_000_000})
	readActionable(t, send(), 402, "budget_exhausted")
	if hits.Load() != 0 {
		t.Error("a video that can cost more than the limit was sent")
	}
}
