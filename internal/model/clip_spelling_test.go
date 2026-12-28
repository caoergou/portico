package model

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// Files as a supplier would recognize them: by their first bytes.
var (
	mp4File  = base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x18ftypmp42\x00\x00\x00\x00mp42isom"))
	webmFile = base64.StdEncoding.EncodeToString([]byte("\x1aE\xdf\xa3\x01\x00\x00\x00\x00\x00\x00\x1fB\x86\x81\x01B\xf7"))
	pngFile  = base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR"))
	heicFile = base64.StdEncoding.EncodeToString([]byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"))
	noFile   = base64.StdEncoding.EncodeToString([]byte("these bytes are of no known file"))
)

// videoAddresses are spellings of a video that some reader of addresses takes.
var videoAddresses = map[string]string{
	"capitals":                     "DATA:video/mp4;base64," + mp4File,
	"a comma in the type":          "data:video/webm;codecs=vp9,opus;base64," + webmFile,
	"a space before":               " data:video/mp4;base64," + mp4File,
	"a wide space before":          "\u3000data:video/mp4;base64," + mp4File,
	"a tab in the scheme":          "da\tta:video/mp4;base64," + mp4File,
	"many line breaks":             "da" + strings.Repeat("\r\n", 2000) + "ta:video/mp4;base64," + mp4File,
	"a line break in the type":     "data:vid\neo/mp4;base64," + mp4File,
	"a space before base64":        "data:video/mp4; base64," + mp4File,
	"the type percent-encoded":     "data:%76ideo%2Fmp4;base64," + mp4File,
	"all of it percent-encoded":    "data%3Avideo%2Fmp4%3Bbase64%2C" + mp4File,
	"no base64":                    "data:video/mp4,%00%00%00%18ftypmp42",
	"any video type":               "data:video/*;base64," + mp4File,
	"the bytes of MP4, no type":    "data:;base64," + mp4File,
	"the bytes of MP4, as PNG":     "data:image/png;base64," + mp4File,
	"the bytes of WebM, as PNG":    "data:image/png;base64," + webmFile,
	"the bytes of WebM, as bytes":  "data:application/octet-stream;base64," + webmFile,
	"the bytes of MPEG-TS, as PNG": "data:image/png;base64," + base64.StdEncoding.EncodeToString([]byte(strings.Repeat("G"+strings.Repeat("\x00", 187), 2))),
	"MP4 as PNG, no base64":        "data:image/png,%00%00%00%18ftypmp42",
	"MP4 as PNG, no word base64":   "data:image/png," + mp4File,
	"MP4 as PNG, a stray sign":     "data:image/png;base64,!" + mp4File,
	"MP4 without an address":       mp4File,
	"MP4 inside an SVG":            "data:image/svg+xml;utf8,<svg>;base64," + mp4File,
	"MP4 inside a long SVG":        "data:image/svg+xml;utf8,<svg>" + strings.Repeat("<g/>", 300) + ";base64," + mp4File,
}

// unclearAddresses could be a video, and nothing says that they are a picture.
var unclearAddresses = map[string]string{
	"no type, unknown bytes":       "data:;base64," + noFile,
	"a type for any bytes":         "data:application/octet-stream;base64," + noFile,
	"data in the type":             "data:image/png,x;base64," + pngFile,
	"percent signs in the base64":  "data:image/png;base64,%69VBORw0KGgo",
	"no base64 after all":          "data:image/png;base64,{}",
	"a very long type":             "data:image/png;x=" + strings.Repeat("a", 600) + ";base64," + mp4File,
	"data just behind the window":  "data:image/png;x=" + strings.Repeat("a", 482) + ";base64," + mp4File,
	"a long type with a comma":     "data:image/png;x=a," + strings.Repeat("a", 600) + ";base64," + mp4File,
	"percent signs in a long type": "data:image/png;x=" + strings.Repeat("%61", 300) + ";base64," + mp4File,
	"long base64 without a type":   strings.Repeat(noFile, 10),
	"no type at all, not base64":   "data:,hello",
	"a type that is not one":       "data:picture;base64," + noFile,
	"an application type of video": "data:application/x-mpegurl;base64," + noFile,
}

// pictureAddresses stay pictures.
var pictureAddresses = map[string]string{
	"PNG":                  "data:image/png;base64," + pngFile,
	"PNG in capitals":      "DATA:IMAGE/PNG;BASE64," + pngFile,
	"PNG with line breaks": "data:image/png;base64," + pngFile[:8] + "\r\n" + pngFile[8:],
	"PNG without a type":   "data:;base64," + pngFile,
	"HEIC":                 "data:image/heic;base64," + heicFile,
	"other bytes as JPEG":  "data:image/jpeg;base64," + noFile,
	"SVG as text":          "data:image/svg+xml,%3Csvg%20xmlns='http://www.w3.org/2000/svg'/%3E",
	"SVG with a picture":   "data:image/svg+xml;utf8,<svg><image href='data:image/png;base64," + pngFile + "'/></svg>",
	"a long SVG":           "data:image/svg+xml;utf8,<svg>" + strings.Repeat("<g/>", 300) + "<image href='data:image/png;base64," + pngFile + "'/></svg>",
	"PNG, encoded padding": "data:image/png;base64," + strings.Repeat(pngFile, 4) + "%3D",
	"PDF":                  "data:application/pdf;base64," + noFile,
	"a link":               "https://example.com/p.png",
	"a reference":          "file-1",
	"base64 without type":  pngFile,
}

// pictureParts puts an address into the field of a picture in every format.
var pictureParts = map[string]struct {
	protocol Protocol
	body     func(address string) string
}{
	"Chat, image_url":       {ProtocolChat, func(a string) string { return chatWith(`{"type":"image_url","image_url":{"url":` + quoted(a) + `}}`) }},
	"Chat, no object":       {ProtocolChat, func(a string) string { return chatWith(`{"type":"image_url","image_url":` + quoted(a) + `}`) }},
	"Chat, a list":          {ProtocolChat, func(a string) string { return chatWith(`{"type":"image_url","image_url":[{"url":` + quoted(a) + `}]}`) }},
	"Chat, no type":         {ProtocolChat, func(a string) string { return chatWith(`{"image_url":{"url":` + quoted(a) + `}}`) }},
	"Chat, image":           {ProtocolChat, func(a string) string { return chatWith(`{"type":"image","image":` + quoted(a) + `}`) }},
	"Chat, image as object": {ProtocolChat, func(a string) string { return chatWith(`{"type":"image","image":{"url":` + quoted(a) + `}}`) }},
	"Chat, beside text": {ProtocolChat, func(a string) string {
		return chatWith(`{"type":"text","text":"t","image_url":{"url":` + quoted(a) + `}}`)
	}},
	"Chat, beside a string": {ProtocolChat, func(a string) string {
		return `{"messages":[{"role":"user","content":["t",{"type":"image_url","image_url":{"url":` + quoted(a) + `}}]}]}`
	}},
	"Messages, url source": {ProtocolMessages, func(a string) string {
		return messagesWith(`{"type":"image","source":{"type":"url","url":` + quoted(a) + `}}`)
	}},
	"Messages, base64 source": {ProtocolMessages, func(a string) string {
		return messagesWith(`{"type":"image","source":{"type":"base64","media_type":"image/png","data":` + quoted(a) + `}}`)
	}},
	"Messages, in a result": {ProtocolMessages, func(a string) string {
		return messagesWith(`{"type":"tool_result","tool_use_id":"c","content":[{"type":"image","source":{"type":"url","url":` + quoted(a) + `}}]}`)
	}},
	"Responses, input_image": {ProtocolResponses, func(a string) string { return responsesWith(`{"type":"input_image","image_url":` + quoted(a) + `}`) }},
	"Responses, as object": {ProtocolResponses, func(a string) string {
		return responsesWith(`{"type":"input_image","image_url":{"url":` + quoted(a) + `}}`)
	}},
	"Responses, in a result": {ProtocolResponses, func(a string) string {
		return `{"store":false,"input":[{"type":"function_call_output","call_id":"c","output":[{"type":"input_image","image_url":` + quoted(a) + `}]}]}`
	}},
	"Gemini, inlineData": {ProtocolGemini, func(a string) string {
		return geminiWith(`{"inlineData":{"mimeType":"image/png","data":` + quoted(a) + `}}`)
	}},
}

func quoted(s string) string { return string(must(json.Marshal(s))) }

func responsesWith(part string) string {
	return `{"model":"m","store":false,"input":[{"role":"user","content":[{"type":"input_text","text":"What happens?"},` + part + `]}]}`
}

// The permission and the hold read a video in the field of a picture, however
// its address is written and whichever format carries it.
func TestVideoIsFoundInEverySpelling(t *testing.T) {
	noVideo := []string{"text", "image"}
	for field, in := range pictureParts {
		for name, address := range videoAddresses {
			body := parseBody(t, in.body(address))
			if err := CheckBodyClips(body, noVideo); !errors.Is(err, ErrIRVideoInputDisabled) {
				t.Errorf("%s, %s: %v, want video to be off", field, name, err)
			}
			if !HasClip(body) {
				t.Errorf("%s, %s: not counted as video", field, name)
			}
		}
		for name, address := range unclearAddresses {
			if field == "Gemini, inlineData" || field == "Messages, base64 source" && !strings.HasPrefix(address, "data:") {
				continue // the type stands beside the data
			}
			body := parseBody(t, in.body(address))
			if err := CheckBodyClips(body, noVideo); !errors.Is(err, ErrIRPictureUnclear) || !errors.Is(err, ErrIRChannelInput) {
				t.Errorf("%s, %s: %v, want a refusal", field, name, err)
			}
			if !HasClip(body) {
				t.Errorf("%s, %s: held as a picture", field, name)
			}
			if err := CheckBodyClips(body, nil); err != nil {
				t.Errorf("%s, %s, no policy: %v", field, name, err)
			}
		}
		for name, address := range pictureAddresses {
			body := parseBody(t, in.body(address))
			if err := CheckBodyClips(body, noVideo); err != nil || HasClip(body) {
				t.Errorf("%s, %s: a picture counts as video: %v", field, name, err)
			}
		}
	}
}

// The canonical request gives the same answer as the body.
func TestVideoIsFoundInTheCanonicalRequest(t *testing.T) {
	for field, in := range pictureParts {
		check := func(name, address string) error {
			ir, err := DecodeCanonicalRequest(in.protocol, parseBody(t, in.body(address)), nil, IRDecodeOptions{})
			if err != nil || strings.Contains(field, "object") || strings.Contains(field, "list") || strings.Contains(field, "beside") {
				return errSkipped // goes on as a body, or the decoder has no place for it
			}
			return CheckIRClips(ir, []string{"text", "image"})
		}
		for name, address := range videoAddresses {
			if err := check(name, address); !errors.Is(err, errSkipped) && !errors.Is(err, ErrIRVideoInputDisabled) {
				t.Errorf("%s, %s: %v, want video to be off", field, name, err)
			}
		}
		for name, address := range pictureAddresses {
			if err := check(name, address); err != nil && !errors.Is(err, errSkipped) {
				t.Errorf("%s, %s: a picture counts as video: %v", field, name, err)
			}
		}
	}
}

var errSkipped = errors.New("skipped")

// Other parts can name a video as well.
func TestVideoIsFoundInOtherParts(t *testing.T) {
	for name, body := range map[string]string{
		"Chat, media":                       chatWith(`{"type":"media","mime_type":"video/mp4","data":"` + mp4File + `"}`),
		"Chat, media without a type":        chatWith(`{"type":"media","data":"` + noFile + `"}`),
		"Chat, a type beside the picture":   chatWith(`{"type":"image_url","image_url":{"url":"https://example.com/v","format":"video/mp4"}}`),
		"Chat, another name of the type":    chatWith(`{"type":"image","mediaType":"Video/MP4","data":"` + noFile + `"}`),
		"Chat, video beside text":           chatWith(`{"type":"text","text":"see https://example.com","video":"https://example.com/v.mp4"}`),
		"Chat, file":                        chatWith(`{"type":"file","file":{"file_data":"data:video/mp4;base64,` + mp4File + `"}}`),
		"Chat, audio with a video type":     chatWith(`{"type":"input_audio","input_audio":{"data":"data:video/mp4;base64,` + mp4File + `","format":"mp4"}}`),
		"Messages, base64 without a type":   messagesWith(`{"type":"image","source":{"type":"base64","data":"` + mp4File + `"}}`),
		"Messages, two types":               messagesWith(`{"type":"image","source":{"type":"base64","media_type":"image/png","mimeType":"video/mp4","data":"` + noFile + `"}}`),
		"Messages, document":                messagesWith(`{"type":"document","source":{"type":"base64","media_type":"video/mp4","data":"` + mp4File + `"}}`),
		"Messages, picture in a document":   messagesWith(`{"type":"document","source":{"type":"content","content":[{"type":"image","source":{"type":"url","url":"DATA:video/mp4;base64,` + mp4File + `"}}]}}`),
		"Gemini, two types":                 geminiWith(`{"inlineData":{"mimeType":"image/png","mime_type":"video/mp4","data":"` + noFile + `"}}`),
		"Gemini, two files":                 geminiWith(`{"inlineData":{"mimeType":"image/png","data":"` + pngFile + `"},"inline_data":{"mimeType":"video/mp4","data":"` + mp4File + `"}}`),
		"Gemini, a type of an application":  geminiWith(`{"inlineData":{"mimeType":"application/mp4","data":"` + mp4File + `"}}`),
		"Gemini, any video type":            geminiWith(`{"inlineData":{"mimeType":"video/*","data":"` + mp4File + `"}}`),
		"Gemini, a file beside the picture": geminiWith(`{"inlineData":{"mimeType":"image/png","data":"` + pngFile + `"},"fileData":{"mimeType":"video/mp4","fileUri":"https://example.com/v.mp4"}}`),
		"Gemini, in a result":               geminiWith(`{"functionResponse":{"name":"f","response":{},"parts":[{"inlineData":{"mimeType":"image/png","data":"` + mp4File + `"}}]}}`),
	} {
		parsed := parseBody(t, body)
		if err := CheckBodyClips(parsed, []string{"text", "image", "pdf", "audio"}); !errors.Is(err, ErrIRChannelInput) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
		if !HasClip(parsed) {
			t.Errorf("%s: not counted as video", name)
		}
	}
	for name, body := range map[string]string{
		"sound in an MP4 file":     chatWith(`{"type":"input_audio","input_audio":{"data":"` + mp4File + `","format":"m4a"}}`),
		"text about a video":       chatWith(`{"type":"text","text":"data:video/mp4;base64,` + mp4File + `"}`),
		"hidden thoughts":          messagesWith(`{"type":"redacted_thinking","data":"` + noFile + `"}`),
		"arguments of a tool":      messagesWith(`{"type":"tool_use","id":"c","name":"f","input":{"mime_type":"video/mp4","url":"data:video/mp4;base64,` + mp4File + `"}}`),
		"a document":               messagesWith(`{"type":"document","source":{"type":"text","media_type":"text/plain","data":"` + strings.Repeat("a long text ", 40) + `"}}`),
		"text with a colon":        messagesWith(`{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Data: video usage per region, and more"}}`),
		"output of a program":      messagesWith(`{"type":"code_execution_tool_result","tool_use_id":"c","content":{"type":"code_execution_result","stdout":"data:video/mp4;base64,` + mp4File + `","stderr":"Data: video usage, x","return_code":0}}`),
		"code, Gemini":             geminiWith(`{"executableCode":{"language":"PYTHON","code":"data:video/mp4;base64,` + mp4File + `"}}`),
		"arguments, Gemini":        geminiWith(`{"functionCall":{"name":"f","args":{"mimeType":"video/mp4"}}}`),
		"the result, Gemini":       geminiWith(`{"functionResponse":{"name":"f","response":{"inlineData":{"mimeType":"video/mp4","data":"v"}}}}`),
		"a message with a type":    `{"messages":[{"role":"user","content":"t","attachments":[{"mime_type":"video/mp4","name":"v"}]}]}`,
		"a reference to a picture": chatWith(`{"type":"image_url","image_url":{"file_id":"file-1"}}`),
	} {
		parsed := parseBody(t, body)
		if err := errors.Join(CheckBodyClips(parsed, []string{"text"}), CheckBodyClips(parsed, nil)); err != nil || HasClip(parsed) {
			t.Errorf("%s: counts as video: %v", name, err)
		}
	}
}

// Sound comes in the same files as video. Its type says what a supplier makes of
// it, but not in the field of a picture.
func TestSoundIsNoVideo(t *testing.T) {
	oggFile := base64.StdEncoding.EncodeToString([]byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00"))
	for name, body := range map[string]string{
		"Gemini, Ogg":           geminiWith(`{"inlineData":{"mimeType":"audio/ogg","data":"` + oggFile + `"}}`),
		"Gemini, MP4":           geminiWith(`{"inline_data":{"mime_type":"audio/mp4","data":"` + mp4File + `"}}`),
		"Chat, audio_url":       chatWith(`{"type":"audio_url","audio_url":{"url":"data:audio/ogg;base64,` + oggFile + `"}}`),
		"Chat, file":            chatWith(`{"type":"file","file":{"filename":"a.ogg","file_data":"data:audio/ogg;base64,` + oggFile + `"}}`),
		"Responses, input_file": responsesWith(`{"type":"input_file","filename":"a.m4a","file_data":"data:audio/x-m4a;base64,` + mp4File + `"}`),
	} {
		parsed := parseBody(t, body)
		if err := errors.Join(CheckBodyClips(parsed, []string{"text", "audio"}), CheckBodyClips(parsed, nil)); err != nil || HasClip(parsed) {
			t.Errorf("%s: counts as video: %v", name, err)
		}
	}
	for name, body := range map[string]string{
		"the picture of Chat":   chatWith(`{"type":"image_url","image_url":{"url":"data:audio/mp4;base64,` + mp4File + `"}}`),
		"a file of any bytes":   chatWith(`{"type":"file","file":{"file_data":"data:application/octet-stream;base64,` + mp4File + `"}}`),
		"two types, one video":  geminiWith(`{"inlineData":{"mimeType":"audio/mp4","mime_type":"video/mp4","data":"` + mp4File + `"}}`),
		"a video type, in Chat": chatWith(`{"type":"audio_url","audio_url":{"url":"data:video/mp4;base64,` + mp4File + `"}}`),
	} {
		if parsed := parseBody(t, body); !HasClip(parsed) {
			t.Errorf("%s: not counted as video", name)
		}
	}
}

// What could be a video obeys its size as well.
func TestUnclearPictureObeysTheSize(t *testing.T) {
	large := strings.Repeat(noFile[:40], MaxVideoInlineBytes/30+2)
	for field, in := range pictureParts {
		if in.protocol == ProtocolGemini {
			continue // names the type beside the data
		}
		for name, address := range map[string]string{
			"any bytes":   "data:application/octet-stream;base64," + large,
			"a long type": "data:image/png;x=" + strings.Repeat("a", 600) + ";base64," + large,
		} {
			for _, policy := range [][]string{nil, {"text", "image", "video"}} {
				if err := CheckBodyClips(withAddress(parseBody(t, in.body("@")), address).(map[string]any), policy); !errors.Is(err, ErrIRVideoTooLarge) {
					t.Errorf("%s, %s, policy %v: %v, want it to be too large", field, name, policy, err)
				}
			}
		}
	}
}

// A video in the field of a picture obeys the rules of a clip that a supplier
// cannot change: the size, and data that it can read.
func TestVideoInAPictureObeysTheSize(t *testing.T) {
	large := "AAAAGGZ0eXBtcDQy" + strings.Repeat("A", (MaxVideoInlineBytes+2)/3*4)
	exact := large[:MaxVideoInlineBytes/3*4]
	for field, in := range pictureParts {
		for _, policy := range [][]string{nil, {"text", "image", "video"}} {
			for name, tc := range map[string]struct {
				address string
				want    error
			}{
				"too large":             {"data:video/mp4;base64," + large, ErrIRVideoTooLarge},
				"too large, capitals":   {" DATA:video/webm;codecs=vp9,opus;base64," + large, ErrIRVideoTooLarge},
				"too large, as PNG":     {"data:image/png;base64," + large, ErrIRVideoTooLarge},
				"as large as it can be": {"data:video/mp4;base64," + exact, nil},
				"no base64":             {"data:video/mp4,%00%00", ErrIRVideoType},
				"percent-encoded":       {"data:video%2Fmp4;base64," + mp4File, ErrIRVideoType},
			} {
				if err := CheckBodyClips(withAddress(parseBody(t, in.body("@")), tc.address).(map[string]any), policy); !errors.Is(err, tc.want) {
					t.Errorf("%s, %s, policy %v: %v, want %v", field, name, policy, err, tc.want)
				}
			}
		}
	}
}

// withAddress puts address in the place of the mark @.
func withAddress(v any, address string) any {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			v[k] = withAddress(item, address)
		}
	case []any:
		for i, item := range v {
			v[i] = withAddress(item, address)
		}
	case string:
		if v == "@" {
			return address
		}
	}
	return v
}
