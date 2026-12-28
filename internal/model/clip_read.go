package model

import (
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"slices"
	"strings"
)

// Some suppliers take a video in the field of a picture, and all of them read
// addresses more or less tolerantly. This file is the one reader (INV-13) for
// the permission, the hold and the size, so it takes every spelling that one of
// them could take. What it cannot read for sure is no picture either.

// dataAddress is what a tolerant reader takes from data:<type>;base64,<data>.
type dataAddress struct {
	kind    string // in small letters, without parameters
	base64  bool
	encoded bool   // has percent signs in its type or first bytes, which readers treat differently
	comma   bool   // in the type, where other readers already see data
	head    string // the start of the data, without spaces
	rest    string // the data after head, as it was written
}

const (
	dataAddressHead = 512
	fileStart       = 64 // base64 signs that tell what a file is
)

func readDataAddress(s string) (a dataAddress, ok bool) {
	s = strings.TrimLeftFunc(s, func(r rune) bool { return r <= ' ' || r >= 0x7f })
	if s == "" || !strings.ContainsRune("dD%", rune(s[0])) {
		return a, false
	}
	// Readers drop line breaks and tabs, also inside the word data.
	seen, i := make([]byte, 0, dataAddressHead), 0
	for ; i < len(s) && len(seen) < dataAddressHead; i++ {
		if s[i] > ' ' && s[i] != 0x7f {
			seen = append(seen, s[i])
		}
	}
	text := percentDecoded(string(seen))
	if len(text) < len("data:") || !strings.EqualFold(text[:len("data:")], "data:") {
		return a, false
	}
	text = text[len("data:"):]
	small := lowerASCII(text)
	const mark = ";base64,"
	if at := strings.Index(small, mark); at >= 0 {
		a.base64, a.kind, a.head = true, small[:at], text[at+len(mark):]
	} else if at := strings.IndexByte(small, ','); at >= 0 {
		a.kind, a.head = small[:at], text[at+1:]
	} else {
		a.kind = small
	}
	start := len(seen)
	if at := strings.Index(lowerASCII(string(seen)), mark); at >= 0 {
		start = min(start, at+len(mark)+fileStart)
	}
	a.encoded = strings.Contains(string(seen[:start]), "%")
	a.comma = strings.Contains(a.kind, ",")
	if at := strings.IndexAny(a.kind, ";,"); at >= 0 {
		a.kind = a.kind[:at]
	}
	a.rest = s[i:]
	return a, true
}

// lowerASCII keeps the length, also of bytes that are no text.
func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

func percentDecoded(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) {
			if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
				out = append(out, b[0])
				i += 2
				continue
			}
		}
		out = append(out, s[i])
	}
	return string(out)
}

// mediaSign says what a part holds that is no clip by its form.
type mediaSign int

const (
	noVideo mediaSign = iota
	maybeVideo
	isVideo
)

func (a dataAddress) sign() mediaSign {
	file := looseBase64(a.head)
	switch {
	case namesVideo(a.kind), isVideoFile(file), !a.base64 && isVideoFile([]byte(a.head)):
		return isVideo
	case a.kind == "image/svg+xml" && (a.comma || !a.base64): // text, with pictures of its own
		if holdsVideoFile(a.head + a.rest) {
			return isVideo
		}
		return noVideo
	case a.rest != "" && len(a.head) < fileStart: // a type so long that it hides the data
		return maybeVideo
	case a.base64 && (a.encoded || a.comma || !cleanBase64(a.head)):
		return maybeVideo
	case !a.base64 && strings.HasPrefix(a.kind, "image/") && !isPictureFile([]byte(a.head)):
		return maybeVideo
	case namesOther(a.kind), isPictureFile(file):
		return noVideo
	}
	return maybeVideo
}

// holdsVideoFile looks at every piece of base64 in a text.
func holdsVideoFile(s string) bool {
	for _, piece := range strings.Split(s, "base64,")[1:] {
		if isVideoFile(looseBase64(piece[:min(len(piece), fileStart)])) {
			return true
		}
	}
	return false
}

func cleanBase64(s string) bool {
	_, ok := base64Digits(s)
	return ok
}

// looseBase64 decodes the start of s and skips strange signs, as some libraries do.
func looseBase64(s string) []byte {
	digits := make([]byte, 0, dataAddressHead)
	for i := 0; i < len(s) && len(digits) < dataAddressHead; i++ {
		switch c := s[i]; {
		case base64Alphabet[c] != 1:
		case c == '-':
			digits = append(digits, '+')
		case c == '_':
			digits = append(digits, '/')
		default:
			digits = append(digits, c)
		}
	}
	out := make([]byte, len(digits))
	n, _ := base64.RawStdEncoding.Decode(out, digits[:len(digits)/4*4])
	return out[:n]
}

func namesVideo(kind string) bool { return strings.Contains(strings.ToLower(kind), "video") }

// namesOther finds a type that is no video. A type for any bytes says nothing.
func namesOther(kind string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	return strings.HasPrefix(kind, "image/") || strings.HasPrefix(kind, "audio/") || strings.HasPrefix(kind, "text/") || kind == "application/pdf"
}

func isPictureFile(b []byte) bool {
	kind := http.DetectContentType(b)
	return strings.HasPrefix(kind, "image/") || kind == "application/pdf" || pictureBrand(b)
}

// pictureBrand finds HEIC and AVIF, which share the form of MP4.
func pictureBrand(b []byte) bool {
	return len(b) >= 12 && string(b[4:8]) == "ftyp" &&
		slices.Contains([]string{"heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "avif", "avis"}, string(b[8:12]))
}

// isVideoFile knows the first bytes of the files that suppliers accept as video.
func isVideoFile(b []byte) bool {
	if len(b) < 8 {
		return false
	}
	switch string(b[4:8]) {
	case "ftyp":
		return !pictureBrand(b)
	case "moov", "moof", "mdat", "styp", "wide", "free", "skip": // older MP4 and QuickTime
		return true
	}
	for _, start := range []string{"\x1aE\xdf\xa3", "\x00\x00\x01\xba", "\x00\x00\x01\xb3", "FLV\x01", "\x30\x26\xb2\x75", "OggS"} { // WebM, MPEG, Flash, WMV, Ogg
		if strings.HasPrefix(string(b), start) {
			return true
		}
	}
	const packet = 188 // bytes in MPEG-TS, each packet starting with G
	return len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "AVI " ||
		len(b) > packet && b[0] == 'G' && b[packet] == 'G'
}

// callerFields hold text, more parts, or what a tool takes and returns. Nothing
// in them is the medium of the part itself.
var callerFields = []string{
	"text", "thinking", "reasoning", "reasoning_content", "refusal", "title", "context", "citations", "encrypted_content",
	"content", "output", "parts", "functionResponse", "function_response",
	"input", "arguments", "args", "response", "tool_calls", "function_call", "functionCall",
	"code", "stdout", "stderr",
}

// typeFields are the names that clients give to the type of a file, without _.
var typeFields = []string{"mediatype", "mimetype", "contenttype", "mime", "format"}

// videoSign looks for a video in a part that is no clip by its form: in the
// field of a picture, a file or any other.
func videoSign(part map[string]any) mediaSign {
	kind := strings.ToLower(stringValue(part["type"]))
	r := signReader{
		sound: kind == "audio" || kind == "input_audio",
		picture: strings.Contains(kind, "image") || kind == "media" ||
			part["image_url"] != nil || part["input_image"] != nil || part["image"] != nil,
	}
	return r.read(part, "", "")
}

type signReader struct {
	sound   bool // MP4 and WebM hold sound as well
	picture bool // only a picture has to say what it is
}

// read returns the strongest sign in v. kind is the type beside it.
func (r signReader) read(v any, field, kind string) (sign mediaSign) {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			if s := stringValue(item); s != "" && slices.Contains(typeFields, strings.ReplaceAll(strings.ToLower(k), "_", "")) {
				if namesVideo(s) {
					return isVideo
				}
				kind = s
			}
		}
		for k, item := range v {
			if !slices.Contains(callerFields, k) && !(k == "data" && v["type"] == "text") {
				sign = max(sign, r.read(item, k, kind))
			}
		}
	case []any:
		for _, item := range v {
			sign = max(sign, r.read(item, field, kind))
		}
	case string:
		sign = r.readString(v, field, kind)
	}
	return sign
}

func (r signReader) readString(s, field, kind string) mediaSign {
	a, isData := readDataAddress(s)
	s = strings.TrimSpace(s)
	if isData {
		kind = a.kind
	}
	switch {
	case r.sound, !r.picture && strings.HasPrefix(strings.ToLower(kind), "audio/"):
		if isData && namesVideo(a.kind) {
			return isVideo
		}
	case isData:
		if sign := a.sign(); sign == isVideo || r.picture {
			return sign
		}
	case isWebLink(s): // what is there is for the supplier to see
	case isVideoFile(looseBase64(s)):
		return isVideo
	case r.picture && isBareData(s, field) && !namesOther(kind) && !isPictureFile(looseBase64(s)):
		return maybeVideo
	}
	return noVideo
}

// isBareData finds base64 without a type. It is as long as a file, and
// everything shorter is an address.
func isBareData(s, field string) bool {
	switch field {
	case "data":
		return s != ""
	case "url", "image_url", "image", "input_image", "file_data":
		return len(s) >= 256 && !strings.HasPrefix(s, "//") && !strings.Contains(s, "://")
	}
	return false
}

// asPart writes a medium of a canonical request as a part for videoSign.
func (p IRPart) asPart() map[string]any {
	part := map[string]any{"type": "document", "media_type": p.MIMEType, "url": p.URL}
	switch p.Modality {
	case ModalityImage:
		part["type"] = "image"
	case ModalityAudio:
		part["type"] = "input_audio"
	}
	if p.SourceKind != MediaSourceText {
		part["data"] = p.Data
	}
	if p.Ext.Origin == ProtocolChat && p.MIMEType == "" && p.Data == "" && p.URL == "" {
		return p.Ext.SafeFields // a part that the decoder does not know
	}
	return part
}
