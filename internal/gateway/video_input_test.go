package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
)

func TestVideoChannelPolicyValidation(t *testing.T) {
	base := Channel{
		ID:            "vid-ch",
		Name:          "Video Channel",
		Protocol:      "openai-chat",
		BaseURL:       "https://api.example.com/v1",
		PublicModel:   "video-model",
		UpstreamModel: "video-model",
		Enabled:       true,
	}
	for _, valid := range [][]string{
		nil,
		{"text"},
		{"text", "image"},
		{"text", "video"},
		{"text", "image", "video"},
	} {
		c := base
		c.InputModalities = valid
		if err := c.validate(); err != nil {
			t.Fatalf("expected input_modalities %v to be valid, got %v", valid, err)
		}
	}
	for _, invalid := range [][]string{
		{},
		{"video"},
		{"text", "video", "video"},
		{"text", "hologram"},
	} {
		c := base
		c.InputModalities = invalid
		if err := c.validate(); err == nil {
			t.Fatalf("expected input_modalities %v to be invalid, got nil", invalid)
		}
	}
}

// The supplier of this test sees the clip and answers with its colors, as they
// follow each other. The answers of a model that sees nothing must not pass.
func TestVideoFeatureProbe(t *testing.T) {
	var answer func(colors string) string
	var sent [][]byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		clip := clipIn(t, raw)
		sent = append(sent, clip)
		text := answer(colorsOf(t, clip))
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "generateContent") {
			_ = json.NewEncoder(w).Encode(map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"parts": []any{map[string]any{"text": text}}}}}})
			return
		}
		if strings.HasSuffix(r.URL.Path, "/messages") {
			_ = json.NewEncoder(w).Encode(map[string]any{"type": "message", "role": "assistant", "content": []any{map[string]any{"type": "text", "text": text}}, "stop_reason": "end_turn"})
			return
		}
		replyProbeChat(w, map[string]any{"content": text})
	}))
	defer srv.Close()
	e := setup(t)
	ctx := featureProbeContext(t, e.g)
	for _, protocol := range []string{"openai-chat", "anthropic", "gemini"} {
		ch := testChannel(srv.URL)
		ch.ID, ch.PublicModel, ch.UpstreamModel = "vid-"+protocol, "vid-"+protocol, "vid-"+protocol
		ch.Protocol, ch.InputModalities = protocol, []string{"text", "video"}
		if protocol == "anthropic" {
			ch.BaseURL = srv.URL
		}
		ch = savedProbeChannel(t, e.g, ch)
		for _, tc := range []struct {
			answer         func(string) string
			status, detail string
		}{
			{func(colors string) string { return colors }, "passed", "video_answer_ok"},
			{func(colors string) string { return " " + strings.ToUpper(colors[:1]) + colors[1:] + ".\n" }, "passed", "video_answer_ok"},
			{func(string) string { return "I cannot see any video in this message." }, "failed", "video_answer_mismatch"},
			{func(string) string { return "red green blue" }, "failed", "video_answer_mismatch"},
			{func(colors string) string { a, b, _ := strings.Cut(colors, " "); return b + " " + a }, "failed", "video_answer_mismatch"},
			{func(string) string { return "" }, "failed", "video_answer_mismatch"},
		} {
			answer = tc.answer
			before := len(sent)
			status, detail, ids := e.g.runFeatureProbe(ctx, ch, protocol, "video")
			if status != tc.status || detail != tc.detail || len(ids) != 1 || len(sent) != before+1 {
				t.Errorf("%s: %s/%s, %d requests, want %s/%s: the clip shows %s", protocol, status, detail, len(sent)-before, tc.status, tc.detail, colorsOf(t, sent[len(sent)-1]))
			}
		}
	}
	// A format without video is refused before anything is sent.
	ch := testChannel(srv.URL)
	ch.ID, ch.Protocol = "vid-responses", "openai-responses"
	before := len(sent)
	if status, detail, ids := e.g.runFeatureProbe(ctx, savedProbeChannel(t, e.g, ch), "openai-responses", "video"); status != "unsupported" || detail != "protocol_unsupported" || len(ids)+len(sent) != before {
		t.Fatalf("Responses: %s/%s/%v, %d requests", status, detail, ids, len(sent)-before)
	}
}

// clipIn finds the clip in a request, whatever format carries it.
func clipIn(t *testing.T, body []byte) []byte {
	t.Helper()
	m := regexp.MustCompile(`"(?:data:video/mp4;base64,)?(AAAA[A-Za-z0-9+/]{400,}=*)"`).FindSubmatch(body)
	if m == nil {
		t.Fatalf("no clip in the request: %.300s", body)
	}
	clip, err := base64.StdEncoding.DecodeString(string(m[1]))
	if err != nil {
		t.Fatal(err)
	}
	return clip
}

// colorsOf reads which clip was sent. The request must not say it elsewhere.
func colorsOf(t *testing.T, clip []byte) string {
	t.Helper()
	files, _ := probeClips.ReadDir("probe_clips")
	for _, f := range files {
		if raw, _ := probeClips.ReadFile("probe_clips/" + f.Name()); bytes.Equal(raw, clip) {
			return strings.ReplaceAll(strings.TrimSuffix(f.Name(), ".mp4"), "-", " ")
		}
	}
	t.Fatal("the request carries a clip of its own")
	return ""
}

// Every clip is a file that a decoder accepts and shows what its name says.
func TestProbeClips(t *testing.T) {
	files, err := probeClips.ReadDir("probe_clips")
	if err != nil || len(files) < 4 {
		t.Fatalf("%d clips: %v", len(files), err)
	}
	decoder, noDecoder := exec.LookPath("ffmpeg")
	total := 0
	for _, f := range files {
		raw, err := probeClips.ReadFile("probe_clips/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		total += len(raw)
		colors := strings.Split(strings.TrimSuffix(f.Name(), ".mp4"), "-")
		if len(colors) != 3 || colors[0] == colors[1] || colors[1] == colors[2] || colors[0] == colors[2] || strings.Join(colors, " ") == "red green blue" {
			t.Errorf("%s: want three different colors in an order that nobody would guess", f.Name())
		}
		// An MP4 file with an H.264 track of thirty frames, and the index before the frames.
		index, frames := bytes.Index(raw, []byte("moov")), bytes.Index(raw, []byte("mdat"))
		if string(raw[4:8]) != "ftyp" || index < 0 || frames < index || !bytes.Contains(raw, []byte("avc1")) || !bytes.Contains(raw, []byte("vide")) {
			t.Errorf("%s is no H.264 video in an MP4 file", f.Name())
		}
		if i := bytes.Index(raw, []byte("stsz")); i < 0 || binary.BigEndian.Uint32(raw[i+12:]) != 30 {
			t.Errorf("%s does not hold thirty frames", f.Name())
		}
		if noDecoder != nil {
			continue
		}
		for i, want := range colors {
			cmd := exec.Command(decoder, "-v", "error", "-ss", fmt.Sprint(2*i+1), "-i", "pipe:0", "-frames:v", "1", "-vf", "scale=1:1", "-f", "rawvideo", "-pix_fmt", "rgb24", "pipe:1")
			cmd.Stdin = bytes.NewReader(raw)
			pixel, err := cmd.Output()
			if err != nil || len(pixel) != 3 {
				t.Fatalf("%s: the decoder refused it: %v", f.Name(), err)
			}
			got := ""
			for _, c := range probeColors {
				if near(pixel[0], c.rgb.R) && near(pixel[1], c.rgb.G) && near(pixel[2], c.rgb.B) {
					got = c.name
				}
			}
			if got != want {
				t.Errorf("%s shows %q (%v) in second %d", f.Name(), got, pixel, 2*i+1)
			}
		}
	}
	if total >= 20_000 {
		t.Errorf("the clips take %d bytes", total)
	}
}

func near(a, b byte) bool { return max(a, b)-min(a, b) < 16 }

func TestVideoPortalModelMetadata(t *testing.T) {
	e := setup(t)
	card := portalModelCard{
		ID:         "vid-model",
		Name:       "vid-model",
		Modalities: &catalog.Modalities{Input: []string{"text", "image", "video", "audio"}, Output: []string{"text"}},
	}
	route := Channel{
		ID:              "vid-route",
		Name:            "Video Route",
		Protocol:        "gemini",
		BaseURL:         "https://example.com/v1beta",
		PublicModel:     "vid-model",
		UpstreamModel:   "vid-model",
		InputModalities: []string{"text", "video"},
		Enabled:         true,
		Revision:        1,
	}
	v := videoCapability(&card, e.g.videoRoutes([]Channel{route}))
	if v == nil {
		t.Fatal("expected non-nil video capability")
	}
	if !v.CatalogSupported || !v.RouteAllowed {
		t.Fatalf("expected catalog+route allowed, got %+v", v)
	}
	if v.AudioTrack == nil || !*v.AudioTrack {
		t.Fatalf("expected audio_track=true, got %+v", v.AudioTrack)
	}
	if v.ProbeStatus != "unknown" {
		t.Fatalf("expected unknown probe status before probing, got %s", v.ProbeStatus)
	}
	if len(v.APIFormats) != 1 || v.APIFormats[0] != "gemini" {
		t.Fatalf("expected [gemini] formats, got %v", v.APIFormats)
	}
}

func TestVideoInputChecksRejectUnsupported(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, 64))
	textOnly := candidate{
		revision:        1,
		inputModalities: []string{"text"},
	}
	body := map[string]any{
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "watch"},
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + b64}},
				},
			},
		},
	}
	if err := textOnly.checkInputs(body); err == nil {
		t.Fatal("expected text-only route to reject video_url")
	}

	videoAllowed := candidate{
		revision:        1,
		inputModalities: []string{"text", "video"},
	}
	if err := videoAllowed.checkInputs(body); err != nil {
		t.Fatalf("expected video-enabled route to accept inline video_url, got %v", err)
	}

	remoteBody := map[string]any{
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": "ms://file-1"}},
				},
			},
		},
	}
	if err := videoAllowed.checkInputs(remoteBody); err == nil {
		t.Fatal("expected a file of the supplier to be rejected")
	}

	oversized := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x11}, model.MaxVideoInlineBytes+1))
	hugeBody := map[string]any{
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + oversized}},
				},
			},
		},
	}
	if err := videoAllowed.checkInputs(hugeBody); err == nil {
		t.Fatal("expected oversized inline video to be rejected")
	}
}

func TestVideoEndToEndChatForwarding(t *testing.T) {
	b64 := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0x22}, 48))
	dataURL := "data:video/mp4;base64," + b64

	var receivedURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req map[string]any
		_ = json.NewDecoder(r.Body).Decode(&req)
		msgs, _ := req["messages"].([]any)
		if len(msgs) > 0 {
			parts, _ := msgs[0].(map[string]any)["content"].([]any)
			for _, p := range parts {
				pm, _ := p.(map[string]any)
				if pm["type"] == "video_url" {
					vu, _ := pm["video_url"].(map[string]any)
					receivedURL, _ = vu["url"].(string)
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-vid","model":"vid-e2e","choices":[{"message":{"role":"assistant","content":"saw video"}}],"usage":{"prompt_tokens":1200,"completion_tokens":10,"total_tokens":1210}}`))
	}))
	defer srv.Close()

	e := setup(t)
	ch := testChannel(srv.URL)
	ch.ID = "vid-e2e"
	ch.PublicModel = "vid-e2e"
	ch.UpstreamModel = "vid-e2e"
	ch.Protocol = "openai-chat"
	ch.InputModalities = []string{"text", "video"}
	savedProbeChannel(t, e.g, ch)

	payload := `{"model":"vid-e2e","max_tokens":64,"messages":[{"role":"user","content":[{"type":"text","text":"What is in this video?"},{"type":"video_url","video_url":{"url":"` + dataURL + `"}}]}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(payload))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer ka")
	rec := httptest.NewRecorder()
	e.srv.Config.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	if receivedURL != dataURL {
		t.Fatalf("upstream did not receive intact video_url data URL: got %q", receivedURL)
	}
}

// A model from the configuration file has no input policy, and pictures by link
// or file ID pass there. A clip follows the same rules as everywhere.
func TestVideoRulesOfAStaticModel(t *testing.T) {
	const inline = `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAAGGZ0eXBtcDQy"},"fps":2}`
	const link = `{"type":"input_video","video_url":"https://example.com/v.mp4"}`
	const file = `{"type":"input_video","file_id":"file-1"}`
	const picture = `{"type":"image_url","image_url":{"file_id":"file-1"}}`
	static := candidate{id: "p/m", upstream: "m", m: &manifest.Manifest{ID: "p", Kind: manifest.KindModel, Upstream: manifest.Upstream{Protocol: "openai-chat", URL: "https://example.invalid"}}}
	for part, want := range map[string]error{inline: nil, link: nil, file: model.ErrIRVideoAddress, picture: nil} {
		var body map[string]any
		if err := json.Unmarshal([]byte(`{"model":"m","messages":[{"role":"user","content":[`+part+`]}]}`), &body); err != nil {
			t.Fatal(err)
		}
		if err := static.checkInputs(body); !errors.Is(err, want) {
			t.Errorf("count of tokens, %s: %v", part, err)
		}
		q := modelRequest{api: chatAPI, body: body}
		if err := q.check(static); !errors.Is(err, want) {
			t.Errorf("request, %s: %v", part, err)
		}
	}
}

// Every refusal says what is wrong with the clip: in the answer, in the
// member's usage and in the administrator's record.
func TestVideoRefusalsNameTheReason(t *testing.T) {
	t.Parallel()
	const small = "AAAAGGZ0eXBtcDQy"
	large := base64.StdEncoding.EncodeToString(make([]byte, model.MaxVideoInlineBytes+1))
	chat := func(url string) string {
		return `{"model":"pool","messages":[{"role":"user","content":[{"type":"video_url","video_url":{"url":"` + url + `"}}]}]}`
	}
	messages := func(source string) string {
		return `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":[{"type":"video","source":` + source + `}]}]}`
	}
	gemini := func(part string) string { return `{"contents":[{"role":"user","parts":[` + part + `]}]}` }
	clips := map[string]map[string]string{ // by code, then by format
		"video_link_unsupported": {
			"openai-chat": chat("https://bob:secret@example.com/v.mp4"),
			"anthropic":   messages(`{"type":"file","file_id":"example.com"}`),
			"gemini":      gemini(`{"fileData":{"mimeType":"video/mp4","fileUri":"gs://example.com/v.mp4"}}`),
		},
		"video_type_unsupported": {
			"openai-chat": chat("data:application/pdf;base64," + small),
			"anthropic":   messages(`{"type":"base64","media_type":"text/plain","data":"` + small + `"}`),
			"gemini":      gemini(`{"inlineData":{"mimeType":"video/mp4","data":"{}"}}`),
		},
		"video_too_large": {
			"openai-chat": chat("data:video/mp4;base64," + large),
			"anthropic":   messages(`{"type":"base64","media_type":"video/mp4","data":"` + large + `"}`),
			"gemini":      gemini(`{"inlineData":{"mimeType":"video/mp4","data":"` + large + `"}}`),
		},
		"video_input_disabled": {
			"openai-chat": chat("data:video/mp4;base64," + small),
			"anthropic":   messages(`{"type":"base64","media_type":"video/mp4","data":"` + small + `"}`),
			"gemini":      gemini(`{"inlineData":{"mimeType":"video/mp4","data":"` + small + `"}}`),
		},
	}
	says := map[string][2]string{
		"video_link_unsupported": {"link", "链接"}, "video_type_unsupported": {"base64", "base64"},
		"video_too_large": {"8 MiB", "8 MiB"}, "video_input_disabled": {"turned off", "未开启"},
	}
	paths := map[string][]string{ // the request, and the count of its tokens
		"openai-chat": {"/v1/chat/completions"},
		"anthropic":   {"/v1/messages", "/v1/messages/count_tokens"},
		"gemini":      {"/v1beta/models/pool:generateContent", "/v1beta/models/pool:countTokens"},
	}
	for protocol := range paths {
		t.Run(protocol, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			// The first route refuses video. Its reason must not hide what the second one says.
			first, _ := addPoolDeployment(t, e, "a", modelAPI(protocol), 20, clipReply(protocol))
			second, hits := addPoolDeployment(t, e, "b", modelAPI(protocol), 10, clipReply(protocol))
			allow := func(ch *Channel, policy ...string) {
				ch.InputModalities = policy
				if code, _, raw := e.do("PUT", "/admin/api/channels/"+ch.ID, "ka", *ch); code != 200 {
					t.Fatalf("%d %s", code, raw)
				}
				ch.Revision++
			}
			allow(&first, "text")
			for _, code := range []string{"video_link_unsupported", "video_type_unsupported", "video_too_large", "video_input_disabled"} {
				if code == "video_input_disabled" {
					allow(&second, "text", "image")
				}
				status := 400
				if code == "video_too_large" {
					status = 413
				}
				for i, path := range paths[protocol] {
					for lang, word := range map[string]string{"en": says[code][0], "zh-CN": says[code][1]} {
						req := httptest.NewRequest("POST", path, strings.NewReader(clips[code][protocol]))
						req.Header.Set("Authorization", "Bearer kb")
						req.Header.Set("Accept-Language", lang)
						w := httptest.NewRecorder()
						e.requestHandler().ServeHTTP(w, req)
						got := readActionable(t, w, status, code)
						if text, _ := got["message"].(string); !strings.Contains(text, word) {
							t.Errorf("%s, %s, %s: %q does not say %q", path, code, lang, text, word)
						}
						if i > 0 || lang != "en" {
							continue
						}
						row := waitForAuditRow(t, e, w.Header().Get("X-Tollarch-Request-Id"))
						if cause, reason := failureCause(row.Status, row.Error, false), memberReason(row.Status, row.Error, false); cause != code || reason != code {
							t.Errorf("%s, %s: the record says %q, cause %q, reason %q", path, code, row.Error, cause, reason)
						}
						if charge := memberCharge(row); charge != chargeNotBilled {
							t.Errorf("%s, %s: the charge is %q, and nothing was sent", path, code, charge)
						}
						if strings.Contains(row.Error, "example.com") || strings.Contains(row.Error, small) {
							t.Errorf("the record repeats the request: %q", row.Error)
						}
					}
				}
			}
			if hits.Load() != 0 {
				t.Errorf("%d refused clips reached the supplier", hits.Load())
			}
		})
	}
}

// A clip in the format of another route is refused with that reason.
func TestVideoInAnotherFormatIsExplained(t *testing.T) {
	t.Parallel()
	for _, protocol := range []string{"openai-chat", "anthropic", "gemini", "openai-responses"} {
		e := limitsFixture(t)
		_, hits := addPoolDeployment(t, e, "a", modelAPI(protocol), 10, clipReply(protocol))
		for format := range clipRequests {
			if format == clipFormat(protocol) {
				continue
			}
			req := clipRequests[format]
			w := limitsResponse(e, "POST", req.path, "", "kb", fmt.Sprintf(req.body, "AAAAGGZ0eXBtcDQy"))
			if text := fmt.Sprint(readActionable(t, w, 400, "unsupported_request_format")["message"]); !strings.Contains(text, "video") || !strings.Contains(text, "Models & limits") {
				t.Errorf("%s to %s: %q", format, protocol, text)
			}
		}
		w := limitsResponse(e, "POST", "/v1/responses", "", "kb", `{"model":"pool","store":false,"max_output_tokens":10,"input":[{"role":"user","content":[{"type":"input_video","video_url":"data:video/mp4;base64,AAAAGGZ0eXBtcDQy"}]}]}`)
		if text := fmt.Sprint(readActionable(t, w, 400, "unsupported_request_format")["message"]); !strings.Contains(text, "video") {
			t.Errorf("Responses to %s: %q", protocol, text)
		}
		if hits.Load() != 0 {
			t.Errorf("%s: a clip was sent", protocol)
		}
	}
}

// A video in the field of a picture needs the permission for video on every way
// to a supplier.
func TestVideoInTheFieldOfAPictureNeedsPermission(t *testing.T) {
	t.Parallel()
	const small = "AAAAGGZ0eXBtcDQy"
	requests := map[string][2]string{
		"openai-chat":      {"/v1/chat/completions", `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":[{"type":"image_url","image_url":{"url":"data:video/mp4;base64,` + small + `"}}]}]}`},
		"openai-responses": {"/v1/responses", `{"model":"pool","store":false,"max_output_tokens":10,"input":[{"role":"user","content":[{"type":"input_image","image_url":"data:video/mp4;base64,` + small + `"}]}]}`},
		"anthropic":        {"/v1/messages", `{"model":"pool","max_tokens":10,"messages":[{"role":"user","content":[{"type":"image","source":{"type":"base64","media_type":"video/mp4","data":"` + small + `"}}]}]}`},
	}
	for _, supplier := range []string{"openai-chat", "openai-responses", "anthropic", "gemini"} {
		e := limitsFixture(t)
		ch, hits := addPoolDeployment(t, e, "a", modelAPI(supplier), 10, clipReply(supplier))
		ch.InputModalities = []string{"text", "image"}
		if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		for format, req := range requests {
			if w := limitsResponse(e, "POST", req[0], "", "kb", req[1]); w.Code != 400 || hits.Load() != 0 {
				t.Errorf("%s to %s: %d, %d requests sent: %s", format, supplier, w.Code, hits.Load(), w.Body)
			}
		}
	}
}
