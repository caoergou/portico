package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

// disguisedClips hold a video in the field of a picture, by format.
var disguisedClips = func() map[string]map[string]string {
	mp4 := base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"))
	addresses := map[string]string{
		"plain":          "data:video/mp4;base64," + mp4,
		"capitals":       "DATA:video/mp4;base64," + mp4,
		"a comma":        "data:video/webm;codecs=vp9,opus;base64," + mp4,
		"a space":        " data:video/mp4;base64," + mp4,
		"a tab":          "da\tta:video/mp4;base64," + mp4,
		"as PNG":         "data:image/png;base64," + mp4,
		"without a type": "data:;base64," + mp4,
	}
	out := map[string]map[string]string{"openai-chat": {
		"media": `{"type":"media","mime_type":"video/mp4","data":"` + mp4 + `"}`,
	}, "openai-responses": {}, "anthropic": {
		"a video type": `{"type":"image","source":{"type":"base64","media_type":"video/mp4","data":"` + mp4 + `"}}`,
		"PNG":          `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"` + mp4 + `"}}`,
	}, "gemini": {
		"PNG":       `{"inlineData":{"mimeType":"image/png","data":"` + mp4 + `"}}`,
		"two types": `{"inlineData":{"mimeType":"image/png","mime_type":"video/mp4","data":"` + mp4 + `"}}`,
	}}
	for name, address := range addresses {
		raw, _ := json.Marshal(address)
		out["openai-chat"][name] = `{"type":"image_url","image_url":{"url":` + string(raw) + `}}`
		out["openai-chat"][name+", image"] = `{"type":"image","image":` + string(raw) + `}`
		out["openai-responses"][name] = `{"type":"input_image","image_url":` + string(raw) + `}`
		out["anthropic"][name] = `{"type":"image","source":{"type":"url","url":` + string(raw) + `}}`
	}
	return out
}()

// partRequest asks about content parts, in the format that carries them.
func partRequest(format, name string, stream bool, parts string) (path, body string) {
	path, body = "/v1/chat/completions", `{"model":%q,"stream":%t,"max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"q"},%s]}]}`
	switch format {
	case "openai-responses":
		path, body = "/v1/responses", `{"model":%q,"stream":%t,"store":false,"max_output_tokens":10,"input":[{"role":"user","content":[{"type":"input_text","text":"q"},%s]}]}`
	case "anthropic":
		path = "/v1/messages"
	case "gemini":
		path = "/v1beta/models/" + name + ":generateContent"
		if stream {
			path = "/v1beta/models/" + name + ":streamGenerateContent?alt=sse"
		}
		return path, `{"generationConfig":{"maxOutputTokens":10},"contents":[{"role":"user","parts":[{"text":"q"},` + parts + `]}]}`
	}
	return path, fmt.Sprintf(body, name, stream, parts)
}

func sendPart(e *env, format, name string, stream bool, parts string) (int, string) {
	path, body := partRequest(format, name, stream, parts)
	w := limitsResponse(e, "POST", path, "", "kb", body)
	return w.Code, w.Body.String()
}

// A video in the field of a picture needs the permission for video and is held
// as video, however it is written, in every format, streaming and by a fixed name.
func TestDisguisedVideoIsVideo(t *testing.T) {
	t.Parallel()
	const window = 1_000_000
	million := int64(1_000_000)
	for format, parts := range disguisedClips {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			e := limitsFixture(t)
			var held atomic.Int64
			ch, hits := addPoolDeployment(t, e, "a", modelAPI(format), 10, func(w http.ResponseWriter, r *http.Request) {
				var sum int64
				if err := e.g.Access.SQLiteStore().DB().QueryRowContext(r.Context(), `SELECT COALESCE(SUM(amount),0) FROM quota_reservations WHERE user_id='bob'`).Scan(&sum); err != nil {
					t.Error(err)
				}
				held.Store(sum)
				clipReply(format)(w, r)
			})
			save := func(policy ...string) {
				t.Helper()
				ch.InputModalities, ch.RateCard = policy, &pricing.RateCard{InputMicrodollarsPer1M: &million, OutputMicrodollarsPer1M: &million}
				if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
					t.Fatalf("%d %s", code, raw)
				}
				ch.Revision++
			}
			e.g.Catalog.SetModels("a", catalog.Model{ID: "a-deployment", Context: window, MaxOutput: 10})
			limitsRequest(t, e, "PUT", "/admin/api/slots", "alice", "", `{"name":"fixed","primary_model":"pool","revision":0}`, 200)
			save("text", "image")
			for name, part := range parts {
				for _, stream := range []bool{false, true} {
					for _, model := range []string{"pool", "fixed"} {
						if code, body := sendPart(e, format, model, stream, part); code != 400 || !strings.Contains(body, "video_input_disabled") {
							t.Errorf("%s, %s, stream=%t: video is off, and the answer is %d %s", name, model, stream, code, body)
						}
					}
				}
			}
			if hits.Load() != 0 {
				t.Fatalf("%d videos were sent without permission", hits.Load())
			}
			save()
			limitsRequest(t, e, "PUT", limitsGroup+"eng", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":900000000}]}`, 200)
			for name, part := range parts {
				for _, stream := range []bool{false, true} {
					held.Store(0)
					before := hits.Load()
					code, body := sendPart(e, format, "pool", stream, part)
					if hits.Load() != before && held.Load() < window || hits.Load() == before && code < 400 {
						t.Errorf("%s, stream=%t: sent=%t with a hold of %d: %d %s", name, stream, hits.Load() != before, held.Load(), code, body)
					}
				}
			}
		})
	}
}

// What cannot be read is refused where video is off, with a reason about pictures.
func TestUnclearPictureIsRefusedWithoutVideo(t *testing.T) {
	t.Parallel()
	for format, part := range map[string]string{
		"openai-chat":      `{"type":"image_url","image_url":{"url":"data:;base64,dW5rbm93biBieXRlcw=="}}`,
		"openai-responses": `{"type":"input_image","image_url":"data:;base64,dW5rbm93biBieXRlcw=="}`,
		"anthropic":        `{"type":"image","source":{"type":"base64","data":"dW5rbm93biBieXRlcw=="}}`,
	} {
		e := limitsFixture(t)
		ch, hits := addPoolDeployment(t, e, "a", modelAPI(format), 10, clipReply(format))
		ch.InputModalities = []string{"text", "image"}
		if code, _, raw := e.do("PUT", "/admin/api/channels/a", "ka", ch); code != 200 {
			t.Fatalf("%d %s", code, raw)
		}
		if code, body := sendPart(e, format, "pool", false, part); code != 400 || !strings.Contains(body, "unsupported_model_input") || hits.Load() != 0 {
			t.Errorf("%s: %d %s, %d requests sent", format, code, body, hits.Load())
		}
	}
}
