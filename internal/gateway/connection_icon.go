package gateway

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image/png"
	"regexp"
	"strings"
)

const (
	connectionIconPNG      = "data:image/png;base64,"
	maxConnectionIconBytes = 32 << 10
	maxConnectionIconSide  = 64
)

var connectionIconBrand = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9.-]{0,62}[a-z0-9])?$`)

var connectionIconShapes = map[string]bool{
	"circle": true, "square": true, "triangle": true, "diamond": true,
	"hexagon": true, "ring": true, "spark": true, "layers": true,
}
var connectionIconColors = map[string]bool{
	"slate": true, "indigo": true, "blue": true, "teal": true,
	"emerald": true, "amber": true, "coral": true, "plum": true,
}

func validateConnectionIcon(icon string) error {
	if icon == "" {
		return nil
	}
	if id, ok := strings.CutPrefix(icon, "brand:"); ok && connectionIconBrand.MatchString(id) {
		return nil
	}
	if value, ok := strings.CutPrefix(icon, "shape:"); ok {
		parts := strings.Split(value, ":")
		if len(parts) == 2 && connectionIconShapes[parts[0]] && connectionIconColors[parts[1]] {
			return nil
		}
		return errors.New("icon shape or color is not supported")
	}
	payload, ok := strings.CutPrefix(icon, connectionIconPNG)
	if !ok {
		return errors.New("icon must be a catalog brand, shape badge or a PNG data URL")
	}
	if len(payload) > base64.StdEncoding.EncodedLen(maxConnectionIconBytes) {
		return errors.New("icon PNG exceeds 32 KiB")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(payload)
	if err != nil || len(raw) > maxConnectionIconBytes || strings.ContainsAny(payload, "\r\n") {
		return errors.New("invalid icon PNG encoding")
	}
	config, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil || config.Width != config.Height || config.Width < 1 || config.Width > maxConnectionIconSide {
		return errors.New("icon must be a square PNG up to 64 by 64 pixels")
	}
	reader := bytes.NewReader(raw)
	if _, err := png.Decode(reader); err != nil || reader.Len() != 0 {
		return errors.New("invalid icon PNG content")
	}
	return nil
}
