package model

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func syntheticMP4Base64() string {
	clip := []byte{
		0x00, 0x00, 0x00, 0x14, 'f', 't', 'y', 'p',
		'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00,
		'i', 's', 'o', 'm',
		0x00, 0x00, 0x00, 0x08, 'm', 'o', 'o', 'v',
		0x00, 0x00, 0x00, 0x08, 'm', 'd', 'a', 't',
	}
	return base64.StdEncoding.EncodeToString(clip)
}

func testManifestFor(proto Protocol) *manifest.Manifest {
	return &manifest.Manifest{
		ID:       "test-" + string(proto),
		Kind:     manifest.KindModel,
		Upstream: manifest.Upstream{Protocol: string(proto), URL: "https://example.invalid"},
	}
}

func TestVideoChatRoundtrip(t *testing.T) {
	b64 := syntheticMP4Base64()
	dataURL := "data:video/mp4;base64," + b64
	body := map[string]any{
		"model": "demo-video",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Describe this clip"},
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": dataURL}},
				},
			},
		},
	}
	ir, err := DecodeCanonicalRequest(ProtocolChat, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeCanonicalRequest(Chat) failed: %v", err)
	}
	if err := ValidateIRS7AndModalities(ir, []string{"text", "video"}); err != nil {
		t.Fatalf("ValidateIRS7AndModalities failed: %v", err)
	}
	plan, _, err := PrepareCanonicalPlan(context.Background(), testManifestFor(ProtocolChat), ir, IRExecuteOptions{UpstreamModel: "demo-video"})
	if err != nil {
		t.Fatalf("PrepareCanonicalPlan(Chat) failed: %v", err)
	}
	msgs, _ := plan.Body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("expected 1 message, got %d", len(msgs))
	}
	parts, _ := msgs[0].(map[string]any)["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("expected 2 content parts, got %d", len(parts))
	}
	vu, _ := parts[1].(map[string]any)["video_url"].(map[string]any)
	if vu["url"] != dataURL {
		t.Fatalf("expected video_url %q, got %v", dataURL, vu["url"])
	}
}

func TestVideoGeminiRoundtrip(t *testing.T) {
	b64 := syntheticMP4Base64()
	for _, mime := range []string{"video/mp4", "video/webm", "video/quicktime"} {
		t.Run(mime, func(t *testing.T) {
			body := map[string]any{
				"contents": []any{
					map[string]any{
						"role": "user",
						"parts": []any{
							map[string]any{"text": "What happens?"},
							map[string]any{"inlineData": map[string]any{"mimeType": mime, "data": b64}},
						},
					},
				},
			}
			ir, err := DecodeCanonicalRequest(ProtocolGemini, body, nil, IRDecodeOptions{})
			if err != nil {
				t.Fatalf("DecodeCanonicalRequest(Gemini) failed: %v", err)
			}
			if err := ValidateIRS7AndModalities(ir, []string{"text", "video"}); err != nil {
				t.Fatalf("ValidateIRS7AndModalities failed: %v", err)
			}
			plan, _, err := PrepareCanonicalPlan(context.Background(), testManifestFor(ProtocolGemini), ir, IRExecuteOptions{UpstreamModel: "gemini-video"})
			if err != nil {
				t.Fatalf("PrepareCanonicalPlan(Gemini) failed: %v", err)
			}
			contents, _ := plan.Body["contents"].([]any)
			parts, _ := contents[0].(map[string]any)["parts"].([]any)
			if len(parts) != 2 {
				t.Fatalf("expected 2 parts, got %d", len(parts))
			}
			inline, _ := parts[1].(map[string]any)["inlineData"].(map[string]any)
			if inline["mimeType"] != mime || inline["data"] != b64 {
				t.Fatalf("unexpected inlineData: %#v", inline)
			}
		})
	}
}

func TestVideoRejectsAFileOfTheSupplier(t *testing.T) {
	body := map[string]any{
		"model": "demo-video",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Analyze"},
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": "ms://file-1"}},
				},
			},
		},
	}
	ir, err := DecodeCanonicalRequest(ProtocolChat, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeCanonicalRequest failed: %v", err)
	}
	err = ValidateIRS7AndModalities(ir, []string{"text", "video"})
	if !errors.Is(err, ErrIRVideoAddress) {
		t.Fatalf("expected ErrIRVideoAddress, got %v", err)
	}
}

func TestVideoRejectsCrossProtocolConversion(t *testing.T) {
	b64 := syntheticMP4Base64()
	chatBody := map[string]any{
		"model": "demo-video",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "Watch"},
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + b64}},
				},
			},
		},
	}
	chatIR, err := DecodeCanonicalRequest(ProtocolChat, chatBody, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeCanonicalRequest(Chat) failed: %v", err)
	}
	for _, target := range []Protocol{ProtocolMessages, ProtocolResponses, ProtocolGemini} {
		if _, _, err := PrepareCanonicalPlan(context.Background(), testManifestFor(target), chatIR, IRExecuteOptions{UpstreamModel: "m"}); err == nil {
			t.Fatalf("expected error translating Chat video to %s, got nil", target)
		}
	}

	geminiBody := map[string]any{
		"contents": []any{
			map[string]any{
				"role": "user",
				"parts": []any{
					map[string]any{"text": "Watch"},
					map[string]any{"inlineData": map[string]any{"mimeType": "video/mp4", "data": b64}},
				},
			},
		},
	}
	geminiIR, err := DecodeCanonicalRequest(ProtocolGemini, geminiBody, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("DecodeCanonicalRequest(Gemini) failed: %v", err)
	}
	for _, target := range []Protocol{ProtocolChat, ProtocolMessages, ProtocolResponses} {
		if _, _, err := PrepareCanonicalPlan(context.Background(), testManifestFor(target), geminiIR, IRExecuteOptions{UpstreamModel: "m"}); err == nil {
			t.Fatalf("expected error translating Gemini video to %s, got nil", target)
		}
	}
}

func TestVideoGuardrailRedactionSkipsBase64(t *testing.T) {
	b64 := syntheticMP4Base64()
	body := map[string]any{
		"model": "demo-video",
		"messages": []any{
			map[string]any{
				"role": "user",
				"content": []any{
					map[string]any{"type": "text", "text": "secret-token in prompt"},
					map[string]any{"type": "video_url", "video_url": map[string]any{"url": "data:video/mp4;base64," + b64}},
				},
			},
		},
	}
	ir, err := DecodeCanonicalRequest(ProtocolChat, body, nil, IRDecodeOptions{})
	if err != nil {
		t.Fatalf("decode failed: %v", err)
	}
	var visited []string
	redacted, count, blocked, err := RedactIRStrings(ir, func(text string) (string, bool, bool, error) {
		visited = append(visited, text)
		if strings.Contains(text, "secret-token") {
			return strings.ReplaceAll(text, "secret-token", "[REDACTED]"), true, false, nil
		}
		return text, false, false, nil
	})
	if err != nil || blocked || count != 1 {
		t.Fatalf("unexpected redaction result: count=%d blocked=%v err=%v", count, blocked, err)
	}
	for _, v := range visited {
		if strings.Contains(v, b64) {
			t.Fatalf("guardrail visitor must not inspect video base64 payload")
		}
	}
	if got := redacted.Turns[0].Parts[1].Clip["video_url"].(map[string]any)["url"]; got != "data:video/mp4;base64,"+b64 {
		t.Fatalf("video base64 payload was modified")
	}
}
