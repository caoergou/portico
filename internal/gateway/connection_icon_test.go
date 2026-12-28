package gateway

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"
)

func iconTestPNG(t *testing.T, width, height int) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes())
}

func TestConnectionIconValidation(t *testing.T) {
	square := iconTestPNG(t, 64, 64)
	raw, err := base64.StdEncoding.DecodeString(square)
	if err != nil {
		t.Fatal(err)
	}
	for _, icon := range []string{"", "brand:relay.example-1", connectionIconPNG + square} {
		if err := validateConnectionIcon(icon); err != nil {
			t.Errorf("valid icon rejected: %v", err)
		}
	}
	shapes := []string{"circle", "square", "triangle", "diamond", "hexagon", "ring", "spark", "layers"}
	colors := []string{"slate", "indigo", "blue", "teal", "emerald", "amber", "coral", "plum"}
	for _, shape := range shapes {
		for _, color := range colors {
			icon := "shape:" + shape + ":" + color
			if err := validateConnectionIcon(icon); err != nil {
				t.Errorf("valid shape rejected %q: %v", icon, err)
			}
		}
	}
	for _, icon := range []string{
		"shape:", "shape:circle", "shape:circle:red", "shape:star:blue", "shape:circle:blue:extra",
		"shape:Circle:blue", "shape:circle:Blue", "shape: circle:blue", "shape:circle:blue ", "shape:circle::blue",
		"brand:", "brand:../x", "brand:" + strings.Repeat("a", 65), "https://example.com/icon.png", "data:image/svg+xml,<svg/>",
		"javascript:alert(1)", "data:text/html,<script>", "data:image/svg+xml;base64,PHN2Zy8+", "shape:<script>:blue",
		connectionIconPNG + iconTestPNG(t, 65, 65), connectionIconPNG + iconTestPNG(t, 32, 64), connectionIconPNG + "!!!",
		connectionIconPNG + square[:4] + "\n" + square[4:],
		connectionIconPNG + base64.StdEncoding.EncodeToString(raw[:len(raw)-12]),
		connectionIconPNG + base64.StdEncoding.EncodeToString(append(raw, 'x')),
		connectionIconPNG + strings.Repeat("A", base64.StdEncoding.EncodedLen(maxConnectionIconBytes)+4),
	} {
		if err := validateConnectionIcon(icon); err == nil {
			t.Errorf("invalid icon accepted: %.45s", icon)
		}
	}
}
