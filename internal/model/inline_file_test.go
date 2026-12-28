package model

import (
	"errors"
	"reflect"
	"testing"
)

func TestInlineFileModalities(t *testing.T) {
	for _, tc := range []struct {
		name, data, allowed string
		modality            IRModality
	}{
		{"image", "data:image/png;base64," + pngFile, "image", ModalityImage},
		{"mixed case", "data:Image/PNG;base64," + pngFile, "image", ModalityImage},
		{"upper scheme", "DATA:image/png;base64," + pngFile, "image", ModalityImage},
		{"mixed marker", "data:image/png;BaSe64," + pngFile, "image", ModalityImage},
		{"escaped type", "data:%69mage/png;base64," + pngFile, "image", ModalityImage},
		{"upper PDF", "DATA:application/pdf;BASE64,JVBERi0=", "pdf", ModalityDocument},
		{"PDF", "data:application/pdf;base64,JVBERi0=", "pdf", ModalityDocument},
		{"bare file", "JVBERi0=", "pdf", ModalityDocument},
	} {
		for _, proto := range []Protocol{ProtocolChat, ProtocolResponses} {
			t.Run(string(proto)+"/"+tc.name, func(t *testing.T) {
				file := `"filename":"part.bin","file_data":"` + tc.data + `"`
				raw := chatWith(`{"type":"file","file":{` + file + `},"cache_control":{"type":"ephemeral"}}`)
				key := "messages"
				if proto == ProtocolResponses {
					raw = responsesWith(`{"type":"input_file",` + file + `}`)
					key = "input"
				}
				body := parseBody(t, raw)
				ir := decodeFieldRequest(t, proto, body)
				media := ir.Turns[0].Parts[1]
				if media.Modality != tc.modality || media.SourceKind != MediaSourceBase64 || media.Title != "part.bin" {
					t.Errorf("decoded %s as %s, want %s with its filename", tc.name, media.Modality, tc.modality)
				}
				if err := ValidateIRS7AndModalities(ir, []string{"text", tc.allowed}); err != nil {
					t.Errorf("allowed %s: %v", tc.allowed, err)
				}
				if tc.modality == ModalityImage {
					if err := ValidateIRS7AndModalities(ir, []string{"text", "pdf", "document"}); !errors.Is(err, ErrIRImageInputDisabled) {
						t.Errorf("an image passed as a document: %v", err)
					}
				}
				sent, err := sameFormat(t, proto, body, nil)
				if err != nil {
					t.Fatal(err)
				}
				block := func(b map[string]any) any {
					return b[key].([]any)[0].(map[string]any)["content"].([]any)[1]
				}
				if !reflect.DeepEqual(block(sent), block(body)) {
					t.Error("file shape changed on its native route")
				}
			})
		}
	}
}

func TestChatInlineFileImageTranslation(t *testing.T) {
	body := parseBody(t, chatWith(`{"type":"file","file":{"file_data":"data:image/png;base64,`+pngFile+`"}}`))
	ir := decodeFieldRequest(t, ProtocolChat, body)
	plan, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(ProtocolGemini), ir, IRExecuteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := normalizeJSONCompatMap(plan.Body)
	if err != nil {
		t.Fatal(err)
	}
	want := parseBody(t, `{"inlineData":{"mimeType":"image/png","data":"`+pngFile+`"}}`)
	if !reflect.DeepEqual(contentOf(t, ProtocolGemini, sent), want) {
		t.Error("Gemini should receive the inline image")
	}
}

func TestInlineImageCannotUseSharedFileID(t *testing.T) {
	for proto, raw := range map[Protocol]string{
		ProtocolChat:      chatWith(`{"type":"file","file":{"file_id":"f","file_data":"data:image/png;base64,` + pngFile + `"}}`),
		ProtocolResponses: responsesWith(`{"type":"input_file","file_id":"f","file_data":"data:image/png;base64,` + pngFile + `"}`),
	} {
		ir := decodeFieldRequest(t, proto, parseBody(t, raw))
		if err := ValidateIRS7AndModalities(ir, nil); !errors.Is(err, ErrIRChannelInput) {
			t.Errorf("%s: accepted a file ID, err = %v", proto, err)
		}
	}
}

func TestResponsesInlineFileImageToChat(t *testing.T) {
	body := parseBody(t, responsesWith(`{"type":"input_file","file_data":"data:Image/PNG;base64,`+pngFile+`"}`))
	ir := decodeFieldRequest(t, ProtocolResponses, body)
	plan, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(ProtocolChat), ir, IRExecuteOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := parseBody(t, `{"type":"image_url","image_url":{"url":"data:Image/PNG;base64,`+pngFile+`"}}`)
	if !reflect.DeepEqual(contentOf(t, ProtocolChat, plan.Body), want) {
		t.Error("Chat should receive the declared image with its original data")
	}
}

func TestImageDataAddressForms(t *testing.T) {
	for _, tc := range []struct {
		protocol Protocol
		raw, key string
	}{
		{ProtocolChat, chatWith(`{"type":"image_url","image_url":{"url":"DATA:Image/PNG;BASE64,` + pngFile + `"}}`), "messages"},
		{ProtocolResponses, responsesWith(`{"type":"input_image","image_url":"Data:image/png;Base64,` + pngFile + `"}`), "input"},
		{ProtocolChat, chatWith(`{"type":"file","file":{"file_data":"data:image/svg+xml,%3Csvg/%3E"}}`), "messages"},
		{ProtocolResponses, responsesWith(`{"type":"input_file","file_data":"data:image/svg+xml,%3Csvg/%3E"}`), "input"},
	} {
		body := parseBody(t, tc.raw)
		if _, err := sameFormat(t, tc.protocol, body, []string{"text", "pdf"}); !errors.Is(err, ErrIRImageInputDisabled) {
			t.Errorf("%s: PDF-only channel accepted an image, err = %v", tc.protocol, err)
		}
		got, err := sameFormat(t, tc.protocol, body, []string{"text", "image"})
		block := func(b map[string]any) any {
			return b[tc.key].([]any)[0].(map[string]any)["content"].([]any)[1]
		}
		if err != nil || !reflect.DeepEqual(block(got), block(body)) {
			t.Errorf("%s: native image shape or address changed, err = %v", tc.protocol, err)
		}
	}
}

func TestEscapedImageTranslation(t *testing.T) {
	// Decode only the URI escaping. A literal '+' remains a base64 character.
	payload := pngFile[:len(pngFile)-2] + "+/"
	escaped := "DATA:%69mage%2Fpng;Base64,%69" + payload[1:len(payload)-1] + "%2F"
	canonical := "data:image/png;base64," + payload
	for _, origin := range []Protocol{ProtocolChat, ProtocolResponses} {
		raw := chatWith(`{"type":"file","file":{"file_data":"` + escaped + `"}}`)
		key := "messages"
		if origin == ProtocolResponses {
			raw = responsesWith(`{"type":"input_file","file_data":"` + escaped + `"}`)
			key = "input"
		}
		body := parseBody(t, raw)
		ir := decodeFieldRequest(t, origin, body)
		p := ir.Turns[0].Parts[1]
		if p.MIMEType != "image/png" || p.Data != payload {
			t.Errorf("%s: image type or payload still URI escaped", origin)
		}
		native, err := sameFormat(t, origin, body, nil)
		block := func(b map[string]any) any {
			return b[key].([]any)[0].(map[string]any)["content"].([]any)[1]
		}
		if err != nil || !reflect.DeepEqual(block(native), block(body)) {
			t.Errorf("%s: native file spelling changed, err = %v", origin, err)
		}
		for target, want := range map[Protocol]string{
			ProtocolGemini:    `{"inlineData":{"mimeType":"image/png","data":"` + payload + `"}}`,
			ProtocolChat:      `{"type":"image_url","image_url":{"url":"` + canonical + `"}}`,
			ProtocolResponses: `{"type":"input_image","image_url":"` + canonical + `"}`,
			ProtocolMessages:  `{"type":"image","cache_control":{"type":"ephemeral"},"source":{"type":"base64","media_type":"image/png","data":"` + payload + `"}}`,
		} {
			if origin == target {
				continue
			}
			plan, _, err := PrepareCanonicalPlan(t.Context(), testManifestFor(target), ir, IRExecuteOptions{FallbackMaxTokens: 32})
			if origin == ProtocolChat && target == ProtocolMessages {
				if !errors.Is(err, ErrRequestTranslation) {
					t.Error("Chat to Messages should still reject non-text content")
				}
				continue
			}
			if err != nil {
				t.Errorf("%s to %s: %v", origin, target, err)
				continue
			}
			sent, err := normalizeJSONCompatMap(plan.Body)
			if err != nil {
				t.Fatal(err)
			}
			var got any
			if target == ProtocolResponses {
				got = sent["input"].([]any)[0].(map[string]any)["content"].([]any)[1]
			} else {
				got = contentOf(t, target, sent)
			}
			if !reflect.DeepEqual(got, parseBody(t, want)) {
				t.Errorf("%s to %s: did not send the decoded type and base64 payload", origin, target)
			}
		}
	}
}

func TestNativeChatImageWithMIMEParameters(t *testing.T) {
	body := parseBody(t, chatWith(`{"type":"image_url","image_url":{"url":"DATA:image/png;name=photo.png;BASE64,`+pngFile+`","detail":"low"}}`))
	sent, err := sameFormat(t, ProtocolChat, body, []string{"text", "image"})
	if err != nil || !reflect.DeepEqual(contentOf(t, ProtocolChat, sent), contentOf(t, ProtocolChat, body)) {
		t.Errorf("native Chat image or MIME parameters changed, err = %v", err)
	}
}
