package model

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const smallClip = "AAAAGGZ0eXBtcDQyAAAAAG1wNDJpc29t"

func parseBody(t *testing.T, body string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return out
}

// sameFormat sends a body to a supplier of its own format, as the gateway does.
func sameFormat(t *testing.T, protocol Protocol, body map[string]any, policy []string) (map[string]any, error) {
	t.Helper()
	ir, err := DecodeCanonicalRequest(protocol, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if err := ValidateIRS7AndModalities(ir, policy); err != nil {
		return nil, err
	}
	plan, _, err := PrepareCanonicalPlan(context.Background(), testManifestFor(protocol), ir, IRExecuteOptions{UpstreamModel: "m"})
	if err != nil {
		return nil, err
	}
	// What the supplier receives.
	raw, err := json.Marshal(plan.Body)
	if err != nil {
		t.Fatal(err)
	}
	return parseBody(t, string(raw)), nil
}

func chatWith(part string) string {
	return `{"model":"m","messages":[{"role":"user","content":[{"type":"text","text":"What happens?"},` + part + `]}]}`
}

func messagesWith(part string) string {
	return `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[{"type":"text","text":"What happens?"},` + part + `]}]}`
}

func geminiWith(part string) string {
	return `{"contents":[{"role":"user","parts":[{"text":"What happens?"},` + part + `]}]}`
}

// contentOf is the content that follows the question.
func contentOf(t *testing.T, protocol Protocol, body map[string]any) any {
	t.Helper()
	if protocol == ProtocolGemini {
		return body["contents"].([]any)[0].(map[string]any)["parts"].([]any)[1]
	}
	return body["messages"].([]any)[0].(map[string]any)["content"].([]any)[1]
}

// A clip arrives as it was sent: the options that suppliers document are not
// dropped, and neither is the notation of the type or of the base64 data.
func TestClipArrivesAsItWasSent(t *testing.T) {
	const url = `"data:video/mp4;base64,` + smallClip + `"`
	for name, tc := range map[string]struct {
		protocol Protocol
		part     string
	}{
		"Alibaba, options beside the clip":     {ProtocolChat, `{"type":"video_url","video_url":{"url":` + url + `},"fps":2,"min_pixels":65536,"max_pixels":655360,"total_pixels":2000000}`},
		"Alibaba, frames":                      {ProtocolChat, `{"type":"video","video":["data:image/jpeg;base64,/9j/4AAQ","data:image/png;base64,iVBORw0K"],"fps":2}`},
		"Volcengine, options in the clip":      {ProtocolChat, `{"type":"video_url","video_url":{"url":` + url + `,"fps":1,"detail":"high"}}`},
		"OpenRouter, a section of the clip":    {ProtocolChat, `{"type":"video_url","video_url":{"url":` + url + `,"start_offset":"1s","end_offset":"4s","processing":"auto"}}`},
		"OpenRouter, input_video with data":    {ProtocolChat, `{"type":"input_video","input_video":{"data":"` + smallClip + `","format":"mp4"}}`},
		"OpenRouter, input_video with address": {ProtocolChat, `{"type":"input_video","video_url":{"url":` + url + `}}`},
		"vLLM, frames in one address":          {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/jpeg;base64,/9j/4AAQ,/9j/4AAR"},"uuid":"clip-1"}`},
		"a cache mark":                         {ProtocolChat, `{"type":"video_url","video_url":{"url":` + url + `},"cache_control":{"type":"ephemeral"}}`},
		"no type of the part":                  {ProtocolChat, `{"video_url":{"url":` + url + `}}`},
		"parameters of the type":               {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/webm;codecs=vp9,opus;base64,` + smallClip + `"}}`},
		"capitals":                             {ProtocolChat, `{"type":"video_url","video_url":{"url":"DATA:Video/MP4;BASE64,` + smallClip + `"}}`},
		"base64 without a type":                {ProtocolChat, `{"type":"video_url","video_url":{"url":"` + strings.Repeat("AAAB", 64) + `"}}`},
		"line breaks":                          {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAA\nGGZ0\r\nZmZm\n"}}`},
		"MiniMax, options in the source":       {ProtocolMessages, `{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"` + smallClip + `","fps":2,"detail":"low","max_long_side_pixel":504}}`},
		"Gemini, options of the clip":          {ProtocolGemini, `{"inlineData":{"mimeType":"video/mp4","data":"` + smallClip + `","displayName":"a"},"videoMetadata":{"fps":5,"startOffset":"1s","endOffset":"4s"},"mediaResolution":{"level":"MEDIA_RESOLUTION_LOW"}}`},
		"Gemini, the other spelling":           {ProtocolGemini, `{"inline_data":{"mime_type":"video/mp4","data":"` + smallClip + `"},"video_metadata":{"fps":5}}`},
		"Google's Python library":              {ProtocolGemini, `{"inlineData":{"mimeType":"video/mp4","data":"AAAA-_-_"}}`},

		"a link":                      {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://example.com/v.mp4","fps":1}}`},
		"a link, signed and long":     {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://bucket.example.com:8443/v.mp4?Expires=1&Signature=` + strings.Repeat("aB3%2F", 60) + `"}}`},
		"a link, http and capitals":   {ProtocolChat, `{"type":"video_url","video_url":{"url":"HTTP://Example.com/v.mp4"}}`},
		"a link, public number":       {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://8.8.8.8/v.mp4"}}`},
		"a link, no object":           {ProtocolChat, `{"type":"video_url","video_url":"https://example.com/v.mp4"}`},
		"a link, no type of the part": {ProtocolChat, `{"video_url":{"url":"https://example.com/v.mp4"}}`},
		"a link, input_video":         {ProtocolChat, `{"type":"input_video","video_url":"https://example.com/v.mp4"}`},
		"links to frames":             {ProtocolChat, `{"type":"video","video":["data:image/jpeg;base64,/9j/4AAQ","https://example.com/2.jpg"]}`},
		"a link, Messages":            {ProtocolMessages, `{"type":"video","source":{"type":"url","url":"https://example.com/v.mp4","fps":2}}`},
		"a link, Gemini":              {ProtocolGemini, `{"fileData":{"mimeType":"video/mp4","fileUri":"https://example.com/v.mp4"},"videoMetadata":{"fps":5}}`},
		"a link, YouTube":             {ProtocolGemini, `{"file_data":{"file_uri":"https://www.youtube.com/watch?v=1"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			body := chatWith(tc.part)
			switch tc.protocol {
			case ProtocolMessages:
				body = messagesWith(tc.part)
			case ProtocolGemini:
				body = geminiWith(tc.part)
			}
			for _, policy := range [][]string{nil, {"text", "video"}} {
				sent, err := sameFormat(t, tc.protocol, parseBody(t, body), policy)
				if err != nil {
					t.Fatalf("policy %v: %v", policy, err)
				}
				if got, want := contentOf(t, tc.protocol, sent), any(parseBody(t, tc.part)); !reflect.DeepEqual(got, want) {
					t.Fatalf("policy %v: the supplier got\n%v, want\n%v", policy, got, want)
				}
			}
			for _, policy := range [][]string{{"text"}, {"text", "image"}} {
				if _, err := sameFormat(t, tc.protocol, parseBody(t, body), policy); !errors.Is(err, ErrIRVideoInputDisabled) {
					t.Fatalf("policy %v: %v, want video to be off", policy, err)
				}
			}
		})
	}
}

// The types of https://ai.google.dev/gemini-api/docs/video-understanding, and
// other names that libraries give to the same files.
func TestClipTypes(t *testing.T) {
	for _, kind := range []string{"mp4", "mpeg", "mov", "avi", "x-flv", "mpg", "webm", "wmv", "3gpp", "quicktime", "x-msvideo", "x-ms-wmv", "x-matroska"} {
		gemini := geminiWith(`{"inlineData":{"mimeType":"video/` + kind + `","data":"` + smallClip + `"}}`)
		if _, err := sameFormat(t, ProtocolGemini, parseBody(t, gemini), nil); err != nil {
			t.Errorf("Gemini video/%s: %v", kind, err)
		}
		chat := chatWith(`{"type":"video_url","video_url":{"url":"data:video/` + kind + `;base64,` + smallClip + `"}}`)
		if _, err := sameFormat(t, ProtocolChat, parseBody(t, chat), nil); err != nil {
			t.Errorf("Chat video/%s: %v", kind, err)
		}
	}
}

func TestClipRefusals(t *testing.T) {
	large := base64.StdEncoding.EncodeToString(make([]byte, MaxVideoInlineBytes+1))
	half := base64.StdEncoding.EncodeToString(make([]byte, MaxVideoInlineBytes/2+3))
	const inline = `"data:video/mp4;base64,` + smallClip + `"`
	for name, tc := range map[string]struct {
		protocol Protocol
		part     string
		want     error
	}{
		"private address":           {ProtocolChat, `{"type":"video_url","video_url":"http://10.0.0.1/v.mp4"}`, ErrIRVideoAddress},
		"private address, IPv6":     {ProtocolChat, `{"type":"video_url","video_url":{"url":"http://[fd00::1]/v.mp4"}}`, ErrIRVideoAddress},
		"this machine":              {ProtocolChat, `{"type":"video_url","video_url":{"url":"http://localhost:8080/v.mp4"}}`, ErrIRVideoAddress},
		"address as a number":       {ProtocolChat, `{"type":"video_url","video_url":{"url":"http://2130706433/v.mp4"}}`, ErrIRVideoAddress},
		"cloud metadata":            {ProtocolChat, `{"type":"video_url","video_url":{"url":"http://169.254.169.254/latest/meta-data"}}`, ErrIRVideoAddress},
		"name without a domain":     {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://storage/v.mp4"}}`, ErrIRVideoAddress},
		"name of a private network": {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://storage.internal./v.mp4"}}`, ErrIRVideoAddress},
		"user name in the address":  {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://bob:secret@example.com/v.mp4"}}`, ErrIRVideoAddress},
		"no scheme":                 {ProtocolChat, `{"type":"video_url","video_url":{"url":"//example.com/v.mp4"}}`, ErrIRVideoAddress},
		"path":                      {ProtocolChat, `{"type":"video_url","video_url":{"url":"/etc/passwd"}}`, ErrIRVideoAddress},
		"another scheme":            {ProtocolChat, `{"type":"video_url","video_url":{"url":"ftp://example.com/v.mp4"}}`, ErrIRVideoAddress},
		"supplier file":             {ProtocolChat, `{"type":"video_url","video_url":{"url":"ms://file-1"}}`, ErrIRVideoAddress},
		"supplier file, long":       {ProtocolChat, `{"type":"video_url","video_url":{"url":"oss://` + strings.Repeat("dashscope-instant/", 20) + `v.mp4"}}`, ErrIRVideoAddress},
		"file ID":                   {ProtocolChat, `{"type":"video_url","video_url":{"file_id":"file-1"}}`, ErrIRVideoAddress},
		"file ID beside a link":     {ProtocolChat, `{"type":"video_url","video_url":{"url":"https://example.com/v.mp4","file_id":"file-1"}}`, ErrIRVideoAddress},
		"cached":                    {ProtocolChat, `{"type":"video_url","video_url":{},"uuid":"clip-1"}`, ErrIRVideoAddress},
		"private second address":    {ProtocolChat, `{"type":"video_url","video_url":{"url":` + inline + `,"fallback":"https://10.0.0.1/v.mp4"}}`, ErrIRVideoAddress},
		"one private frame":         {ProtocolChat, `{"type":"video","video":["https://example.com/1.jpg","http://192.168.1.2/2.jpg"]}`, ErrIRVideoAddress},
		"input_video, file ID":      {ProtocolChat, `{"type":"input_video","file_id":"file-1"}`, ErrIRVideoAddress},
		"input_video, data":         {ProtocolChat, `{"type":"input_video","input_video":{"data":"http://10.0.0.1/v.mp4","format":"mp4"}}`, ErrIRVideoAddress},
		"unknown field":             {ProtocolChat, `{"type":"video","video":{"uri":"http://10.0.0.1/v.mp4"}}`, ErrIRVideoAddress},
		"Messages, private address": {ProtocolMessages, `{"type":"video","source":{"type":"url","url":"http://10.0.0.1/v.mp4"}}`, ErrIRVideoAddress},
		"Messages, supplier file":   {ProtocolMessages, `{"type":"video","source":{"type":"url","url":"mm_file://1"}}`, ErrIRVideoAddress},
		"Messages, file ID":         {ProtocolMessages, `{"type":"video","source":{"type":"file","file_id":"1"}}`, ErrIRVideoAddress},
		"Messages, in a result":     {ProtocolMessages, `{"type":"document","source":{"type":"content","content":[{"type":"video","source":{"type":"url","url":"http://10.0.0.1/v.mp4"}}]}}`, ErrIRVideoAddress},
		"Gemini, bucket":            {ProtocolGemini, `{"file_data":{"mime_type":"video/mp4","file_uri":"gs://bucket/v.mp4"}}`, ErrIRVideoAddress},
		"Gemini, uploaded file":     {ProtocolGemini, `{"fileData":{"mimeType":"video/mp4","fileUri":"https://generativelanguage.googleapis.com/v1beta/files/1"}}`, ErrIRVideoAddress},
		"Gemini, beside a thought":  {ProtocolGemini, `{"thought":true,"text":"t","fileData":{"mimeType":"video/mp4","fileUri":"files/1"}}`, ErrIRVideoAddress},
		"Gemini, both":              {ProtocolGemini, `{"inlineData":{"mimeType":"video/mp4","data":"` + smallClip + `"},"fileData":{"mimeType":"video/mp4","fileUri":"files/1"}}`, ErrIRVideoAddress},

		"another type":           {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:application/pdf;base64,` + smallClip + `"}}`, ErrIRVideoType},
		"a picture":              {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:image/png;base64,` + smallClip + `"}}`, ErrIRVideoType},
		"no subtype":             {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/;base64,` + smallClip + `"}}`, ErrIRVideoType},
		"not base64":             {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/mp4,%00%00"}}`, ErrIRVideoType},
		"broken base64":          {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AA!A"}}`, ErrIRVideoType},
		"empty":                  {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,"}}`, ErrIRVideoType},
		"Messages, another type": {ProtocolMessages, `{"type":"video","source":{"type":"base64","media_type":"application/pdf","data":"` + smallClip + `"}}`, ErrIRVideoType},
		"Gemini, broken base64":  {ProtocolGemini, `{"inlineData":{"mimeType":"video/mp4","data":"{}"}}`, ErrIRVideoType},

		"too large":           {ProtocolChat, `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,` + large + `"}}`, ErrIRVideoTooLarge},
		"too large, frames":   {ProtocolChat, `{"type":"video","video":["data:image/png;base64,` + half + `","data:image/png;base64,` + half + `"]}`, ErrIRVideoTooLarge},
		"too large, Messages": {ProtocolMessages, `{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"` + large + `"}}`, ErrIRVideoTooLarge},
		"too large, Gemini":   {ProtocolGemini, `{"inlineData":{"mimeType":"video/mp4","data":"` + large + `"}}`, ErrIRVideoTooLarge},
	} {
		t.Run(name, func(t *testing.T) {
			body := chatWith(tc.part)
			switch tc.protocol {
			case ProtocolMessages:
				body = messagesWith(tc.part)
			case ProtocolGemini:
				body = geminiWith(tc.part)
			}
			for _, policy := range [][]string{nil, {"text", "image", "video"}} {
				parsed := parseBody(t, body)
				if _, err := sameFormat(t, tc.protocol, parsed, policy); !errors.Is(err, tc.want) || !errors.Is(err, ErrIRChannelInput) {
					t.Errorf("policy %v: %v, want %v", policy, err, tc.want)
				}
				// The same answer without an IR, as for a count of tokens.
				if err := CheckBodyClips(parsed, policy); !errors.Is(err, tc.want) {
					t.Errorf("policy %v, without an IR: %v, want %v", policy, err, tc.want)
				}
			}
		})
	}
	exact := base64.StdEncoding.EncodeToString(make([]byte, MaxVideoInlineBytes))
	if err := CheckClip(parseBody(t, `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,`+exact+`"}}`), nil); err != nil {
		t.Errorf("a clip of exactly the limit: %v", err)
	}
}

// Tools return and take any JSON. What only looks like a clip there is data.
func TestClipsInToolsAreData(t *testing.T) {
	const video = `{"type":"video","video":"https://example.com/v.mp4","video_url":"https://example.com/v.mp4"}`
	for name, tc := range map[string]struct {
		protocol Protocol
		body     string
	}{
		"Chat": {ProtocolChat, `{"model":"m","messages":[{"role":"user","content":"find a clip"},
			{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"find","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"c","content":` + string(must(json.Marshal(video))) + `}]}`},
		"Messages": {ProtocolMessages, `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":"find a clip"},
			{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"find","input":` + video + `}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":"found"}]}]}`},
		"Gemini": {ProtocolGemini, `{"contents":[{"role":"user","parts":[{"text":"find a clip"}]},
			{"role":"model","parts":[{"functionCall":{"name":"find","args":` + video + `}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"find","response":{"found":[` + video + `]}}}]}]}`},
	} {
		body := parseBody(t, tc.body)
		if _, err := sameFormat(t, tc.protocol, body, []string{"text"}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if err := CheckBodyClips(body, []string{"text"}); err != nil {
			t.Errorf("%s, without an IR: %v", name, err)
		}
	}
}

// The response of a tool can hold what looks like the clip of a Gemini request.
func TestGeminiResponsesAreData(t *testing.T) {
	for _, response := range []string{
		`{"fileData":{"fileUri":"https://www.youtube.com/watch?v=abc"}}`,
		`{"clip":{"inlineData":{"mimeType":"video/mp4","data":"v.mp4"}}}`,
	} {
		body := parseBody(t, `{"contents":[{"role":"user","parts":[{"text":"find a clip"}]},
			{"role":"model","parts":[{"functionCall":{"name":"find","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"find","response":`+response+`}}]}]}`)
		sent, err := sameFormat(t, ProtocolGemini, body, nil)
		if err != nil {
			t.Errorf("%s: %v", response, err)
			continue
		}
		if !reflect.DeepEqual(sent["contents"], body["contents"]) {
			t.Errorf("%s: the supplier got %v", response, sent["contents"])
		}
		if HasClip(body) {
			t.Errorf("%s: counts as a clip", response)
		}
	}
}

// Some routes take a video in the field of a picture. It needs the permission
// for video and counts as video for a limit; a route without a policy keeps it.
func TestVideoInTheFieldOfAPicture(t *testing.T) {
	const data = "data:video/mp4;base64," + smallClip
	for name, tc := range map[string]struct {
		protocol Protocol
		body     string
	}{
		"Chat":      {ProtocolChat, chatWith(`{"type":"image_url","image_url":{"url":"` + data + `"}}`)},
		"Messages":  {ProtocolMessages, messagesWith(`{"type":"image","source":{"type":"base64","media_type":"video/mp4","data":"` + smallClip + `"}}`)},
		"Responses": {ProtocolResponses, `{"model":"m","store":false,"input":[{"role":"user","content":[{"type":"input_image","image_url":"` + data + `"}]}]}`},
	} {
		body := parseBody(t, tc.body)
		if !HasClip(body) {
			t.Errorf("%s: not counted as video", name)
		}
		if err := CheckBodyClips(body, []string{"text", "image"}); !errors.Is(err, ErrIRVideoInputDisabled) {
			t.Errorf("%s, video is off, without an IR: %v", name, err)
		}
		ir, err := DecodeCanonicalRequest(tc.protocol, body, nil, IRDecodeOptions{})
		if tc.protocol == ProtocolMessages && err != nil {
			continue // goes on without an IR
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := CheckIRClips(ir, []string{"text", "image"}); !errors.Is(err, ErrIRVideoInputDisabled) {
			t.Errorf("%s, video is off: %v", name, err)
		}
		for _, policy := range [][]string{nil, {"text", "image", "video"}} {
			if err := errors.Join(CheckIRClips(ir, policy), CheckBodyClips(body, policy)); err != nil {
				t.Errorf("%s, policy %v: %v", name, policy, err)
			}
		}
	}
	if HasClip(parseBody(t, chatWith(`{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0K"}}`))) {
		t.Error("a picture counts as video")
	}
}

func must(raw []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return raw
}

// A clip that has no place in the target format is refused, never left out.
func TestClipIsNeverLeftOut(t *testing.T) {
	const url = `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,` + smallClip + `"}}`
	const source = `{"type":"video","source":{"type":"base64","media_type":"video/mp4","data":"` + smallClip + `"}}`
	for name, tc := range map[string]struct {
		protocol Protocol
		body     string
	}{
		"Chat, system":        {ProtocolChat, `{"messages":[{"role":"system","content":[{"type":"text","text":"s"},` + url + `]},{"role":"user","content":"hi"}]}`},
		"Chat, assistant":     {ProtocolChat, `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"text","text":"a"},` + url + `]},{"role":"user","content":"hi"}]}`},
		"Chat, tool":          {ProtocolChat, `{"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":null,"tool_calls":[{"id":"c","type":"function","function":{"name":"f","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c","content":[` + url + `]}]}`},
		"Messages, system":    {ProtocolMessages, `{"max_tokens":10,"system":[{"type":"text","text":"s"},` + source + `],"messages":[{"role":"user","content":"hi"}]}`},
		"Messages, assistant": {ProtocolMessages, `{"max_tokens":10,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"text","text":"a"},` + source + `]},{"role":"user","content":"hi"}]}`},
		"Messages, result": {ProtocolMessages, `{"max_tokens":10,"messages":[{"role":"user","content":"hi"},{"role":"assistant","content":[{"type":"tool_use","id":"c","name":"f","input":{}}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"c","content":[` + source + `]}]}]}`},
		"Messages, document": {ProtocolMessages, messagesWith(`{"type":"document","source":{"type":"content","content":[` + source + `]}}`)},
		"Gemini, system":     {ProtocolGemini, `{"systemInstruction":{"parts":[{"inlineData":{"mimeType":"video/mp4","data":"` + smallClip + `"}}]},"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`},
		"Gemini, result": {ProtocolGemini, `{"contents":[{"role":"user","parts":[{"text":"hi"}]},{"role":"model","parts":[{"functionCall":{"name":"f","args":{}}}]},
			{"role":"user","parts":[{"functionResponse":{"name":"f","response":{},"parts":[{"inlineData":{"mimeType":"video/mp4","data":"` + smallClip + `"}}]}}]}]}`},
	} {
		body := parseBody(t, tc.body)
		sent, err := sameFormat(t, tc.protocol, body, []string{"text", "video"})
		if err == nil {
			if raw, _ := json.Marshal(sent); !strings.Contains(string(raw), smallClip) {
				t.Errorf("%s: the supplier did not get the clip: %s", name, raw)
			}
		} else if !strings.Contains(err.Error(), "video content") {
			t.Errorf("%s: %v", name, err)
		}
		for _, target := range []Protocol{ProtocolChat, ProtocolMessages, ProtocolGemini, ProtocolResponses} {
			if target == tc.protocol {
				continue
			}
			ir, _ := DecodeCanonicalRequest(tc.protocol, body, nil, IRDecodeOptions{})
			if plan, _, err := PrepareCanonicalPlan(context.Background(), testManifestFor(target), ir, IRExecuteOptions{UpstreamModel: "m"}); err == nil {
				t.Errorf("%s to %s: sent without a complaint: %v", name, target, plan.Body)
			}
		}
	}
}

func TestClipOptionsAreInspected(t *testing.T) {
	body := parseBody(t, chatWith(`{"type":"video_url","video_url":{"url":"data:video/mp4;base64,`+smallClip+`","note":"token secret-token"},"text":"secret-token"}`))
	ir, err := DecodeCanonicalRequest(ProtocolChat, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out, _, blocked, err := RedactIRStrings(ir, func(text string) (string, bool, bool, error) {
		if strings.Contains(text, smallClip) {
			t.Fatal("the content check read the clip")
		}
		return strings.ReplaceAll(text, "secret-token", "[REDACTED]"), strings.Contains(text, "secret-token"), false, nil
	})
	if err != nil || blocked {
		t.Fatal(blocked, err)
	}
	raw, _ := json.Marshal(out.Turns[0].Parts[1].Clip)
	if strings.Contains(string(raw), "secret-token") || !strings.Contains(string(raw), smallClip) {
		t.Fatalf("after the content check: %s", raw)
	}
	if raw, _ := json.Marshal(ir.Turns[0].Parts[1].Clip); !strings.Contains(string(raw), "secret-token") {
		t.Fatal("the content check changed the request itself")
	}
	if !HasClip(body) {
		t.Fatal("the cost of a clip does not follow from its size")
	}
}
