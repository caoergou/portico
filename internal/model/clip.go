package model

import (
	"fmt"
	"slices"
	"strings"
)

// A clip is a video in a request. This file is the one place that finds clips
// and checks them (INV-13). No format of a clip is translated: a clip goes to a
// supplier as the caller wrote it, with every option beside it, or not at all.

// The reasons to refuse a clip, in the order in which they are checked.
var (
	ErrIRVideoInputDisabled = fmt.Errorf("%w: video input is disabled", ErrIRChannelInput)
	ErrIRVideoAddress       = fmt.Errorf("%w: a clip has to be in the request or at a public web address, file references are not supported", ErrIRChannelInput)
	ErrIRVideoType          = fmt.Errorf("%w: a clip has to be base64 data with a video type", ErrIRChannelInput)
	ErrIRVideoTooLarge      = fmt.Errorf("%w: a clip can have at most %d MiB", ErrIRChannelInput, MaxVideoInlineBytes>>20)
	ErrIRPictureUnclear     = fmt.Errorf("%w: a picture has to be a web link or base64 data that says its type", ErrIRChannelInput)
)

// MaxVideoInlineBytes is the most that one clip can have, without base64.
const MaxVideoInlineBytes = 8 << 20

// IsClip finds a clip in a content part of Chat, Messages or Responses. The
// shapes come from the suppliers: video_url (most of them), input_video
// (OpenRouter, Volcengine), video as a list of frames (Alibaba Cloud) and video
// with a source (MiniMax and Alibaba Cloud, in Messages).
func IsClip(part map[string]any) bool {
	switch part["type"] {
	case "video", "video_url", "input_video":
		return true
	}
	return part["video_url"] != nil || part["input_video"] != nil || part["video"] != nil
}

// IsGeminiClip finds a clip in a part of the Gemini format. Google documents
// YouTube addresses without a type.
func IsGeminiClip(part map[string]any) bool {
	if blob, ok := geminiPartInline(part); ok {
		return isVideoType(blob.MimeType)
	}
	for _, key := range []string{"fileData", "file_data"} {
		if file, ok := part[key].(map[string]any); ok {
			address := strings.ToLower(firstNonEmpty(stringValue(file["fileUri"]), stringValue(file["file_uri"])))
			kind := declaredType(file)
			return isVideoType(kind) || kind == "" && (strings.Contains(address, "youtube.com/") || strings.Contains(address, "youtu.be/"))
		}
	}
	return false
}

func checkVideoPolicy(policy []string) error {
	if policy != nil && !slices.Contains(policy, "video") {
		return ErrIRVideoInputDisabled
	}
	return nil
}

// CheckClip refuses a clip that policy does not allow, that is neither in the
// request nor at a public web address, that is no video or that is too large. A
// nil policy allows video. What the file holds is for the supplier to decide.
func CheckClip(part map[string]any, policy []string) error {
	return checkVideo(part, policy, false)
}

// checkOther is CheckClip for a part that is no clip by its form. A video in it
// goes on as it is, so a type for pictures does not matter.
func checkOther(part map[string]any, policy []string) error {
	switch videoSign(part) {
	case isVideo:
		return checkVideo(part, policy, true)
	case maybeVideo:
		if checkVideoPolicy(policy) != nil {
			return ErrIRPictureUnclear
		}
		if longestString(part)*3/4 > MaxVideoInlineBytes {
			return ErrIRVideoTooLarge
		}
	}
	return nil
}

func longestString(v any) (n int) {
	switch v := v.(type) {
	case map[string]any:
		for k, item := range v {
			if !slices.Contains(callerFields, k) {
				n = max(n, longestString(item))
			}
		}
	case []any:
		for _, item := range v {
			n = max(n, longestString(item))
		}
	case string:
		n = len(v)
	}
	return n
}

func checkVideo(part map[string]any, policy []string, frames bool) error {
	if err := checkVideoPolicy(policy); err != nil {
		return err
	}
	var found clipData
	found.read(part, "", "", frames)
	switch {
	case found.elsewhere:
		return ErrIRVideoAddress
	case found.wrongType:
		return ErrIRVideoType
	case found.digits == 0 && !found.linked:
		return ErrIRVideoAddress
	case found.digits*3/4 > MaxVideoInlineBytes:
		return ErrIRVideoTooLarge
	}
	return nil
}

// clipFields hold the data of a clip, or its address.
var clipFields = []string{"data", "url", "video_url", "input_video", "video"}

// dataFields are the fields where checkVideo expects data or an address. The
// frames of a clip are in the fields of pictures.
var dataFields = append([]string{"image_url", "input_image", "image", "file_data"}, clipFields...)

type clipData struct {
	digits    int  // of base64, in all frames of a clip
	linked    bool // at a public web address
	elsewhere bool // at another address, or in a file of the supplier
	wrongType bool
}

// read walks the part. kind is the type that the caller names beside the data,
// and frames is set inside a list, which can hold pictures.
func (c *clipData) read(v any, field, kind string, frames bool) {
	switch v := v.(type) {
	case map[string]any:
		kind = firstNonEmpty(declaredType(v), kind)
		for k, item := range v {
			c.read(item, k, kind, frames)
		}
	case []any:
		for _, item := range v {
			c.read(item, field, kind, true)
		}
	case string:
		v = strings.TrimSpace(v)
		_, isData := readDataAddress(v)
		switch {
		case field == "text": // beside the clip, nobody opens it
		case slices.Contains([]string{"file_id", "fileId"}, field):
			c.elsewhere = true
		case isData, slices.Contains(dataFields, field) && !isWebLink(v):
			c.readData(v, field, kind, frames)
		case slices.Contains(linkFields, field), strings.Contains(v, "://"):
			if isPublicLink(v) {
				c.linked = true
			} else {
				c.elsewhere = true
			}
		}
	}
}

func (c *clipData) readData(data, field, kind string, frames bool) {
	rest := ""
	if a, ok := readDataAddress(data); ok {
		if !a.base64 || a.encoded {
			c.wrongType = true
			return
		}
		kind, data, rest = a.kind, a.head, a.rest
	} else if field != "data" && (len(data) < 256 || strings.HasPrefix(data, "//")) {
		// Base64 without a type is as long as a clip. Everything shorter is an address.
		c.elsewhere = c.elsewhere || data != ""
		return
	}
	digits, ok := base64Digits(data)
	more, okRest := base64Digits(rest)
	digits, ok = digits+more, ok && okRest
	switch {
	case !ok && strings.Contains(data, "://"):
		c.elsewhere = true // a long address of a supplier
	case !ok, digits == 0, kind != "" && !isVideoType(kind) && !(frames && strings.HasPrefix(strings.ToLower(kind), "image/")):
		c.wrongType = true
	}
	c.digits += digits
}

func declaredType(m map[string]any) string {
	for _, key := range []string{"media_type", "mimeType", "mime_type"} {
		if s := stringValue(m[key]); s != "" {
			return s
		}
	}
	if s := stringValue(m["format"]); s != "" && !strings.Contains(s, "/") {
		return "video/" + s
	}
	return stringValue(m["format"])
}

// isVideoType takes every type below video/, because suppliers accept different
// ones and name the same one differently: video/mov and video/quicktime,
// video/avi and video/x-msvideo.
func isVideoType(kind string) bool {
	kind, _, _ = strings.Cut(strings.ToLower(strings.TrimSpace(kind)), ";")
	name, ok := strings.CutPrefix(strings.TrimSpace(kind), "video/")
	return ok && name != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789.+_-") == ""
}

// base64Alphabet has both alphabets: Google's Python library sends the one for
// addresses. Line breaks come from command-line tools, and commas stand between
// the frames that vLLM takes as video/jpeg.
var base64Alphabet = func() (t [256]int8) {
	for _, c := range []byte("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/-_") {
		t[c] = 1
	}
	for _, c := range []byte("=\r\n ,") {
		t[c] = 2
	}
	return t
}()

// base64Digits counts without decoding, so that a check needs no second copy of
// the clip.
func base64Digits(s string) (digits int, ok bool) {
	for i := range len(s) {
		switch base64Alphabet[s[i]] {
		case 0:
			return 0, false
		case 1:
			digits++
		}
	}
	return digits, true
}

// clipPart holds a clip as the caller wrote it. Its own format sends it on
// unchanged, and every other format refuses it.
func clipPart(part map[string]any, origin Protocol) IRPart {
	return IRPart{Kind: PartMedia, Modality: ModalityVideo, Clip: part, Ext: DialectExt{Origin: origin}}
}

// eachClip calls f for the clips and the other media in parts, also in the
// results of tools.
func eachClip(parts []IRPart, f func(IRPart) error) error {
	for _, p := range parts {
		if p.Clip != nil || p.Kind == PartMedia {
			if err := f(p); err != nil {
				return err
			}
		}
		if err := eachClip(p.SubParts, f); err != nil {
			return err
		}
		if err := eachClip(p.Content, f); err != nil {
			return err
		}
	}
	return nil
}

func (r *CanonicalRequest) eachClip(f func(IRPart) error) error {
	if err := eachClip(r.System, f); err != nil {
		return err
	}
	for _, turn := range r.Turns {
		if err := eachClip(turn.Parts, f); err != nil {
			return err
		}
	}
	return nil
}

// CheckIRClips checks every clip of a request.
func CheckIRClips(ir *CanonicalRequest, policy []string) error {
	return ir.eachClip(func(p IRPart) error {
		if p.Clip == nil {
			return checkOther(p.asPart(), policy)
		}
		return CheckClip(p.Clip, policy)
	})
}

// HasClip matters for the reservation: suppliers bill a clip by its length, which
// neither its size nor its address tells.
func HasClip(body map[string]any) bool {
	return CheckBodyClips(body, []string{}) != nil
}

// CheckBodyClips is CheckIRClips for a body as the caller sent it.
func CheckBodyClips(body map[string]any, policy []string) error {
	return eachBodyPart(body, func(part map[string]any, clip bool) error {
		if clip {
			return CheckClip(part, policy)
		}
		return checkOther(part, policy)
	})
}

// partVisitor looks at a content part. clip says that it is one by its form.
type partVisitor func(part map[string]any, clip bool) error

// eachBodyPart calls visit for the content parts of a body in any format, also
// for those in the results of tools and in documents.
func eachBodyPart(body map[string]any, visit partVisitor) error {
	for _, key := range []string{"system", "messages", "input"} {
		if err := eachPart(body[key], key != "system", visit, IsClip, "content", "output", "source"); err != nil {
			return err
		}
	}
	for _, key := range []string{"systemInstruction", "system_instruction", "contents"} {
		if err := eachPart(body[key], true, visit, IsGeminiClip, "parts", "functionResponse", "function_response"); err != nil {
			return err
		}
	}
	for _, key := range []string{"generateContentRequest", "generate_content_request"} {
		if nested, ok := body[key].(map[string]any); ok {
			if err := eachBodyPart(nested, visit); err != nil {
				return err
			}
		}
	}
	return nil
}

// eachPart looks at content only. The arguments and the results of tools can
// hold any JSON that looks like a clip. message is set for v that holds parts
// and is none.
func eachPart(v any, message bool, visit partVisitor, isClip func(map[string]any) bool, containers ...string) error {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if err := eachPart(item, message, visit, isClip, containers...); err != nil {
				return err
			}
		}
	case []map[string]any: // the encoder of Messages builds typed lists
		for _, item := range v {
			if err := eachPart(item, message, visit, isClip, containers...); err != nil {
				return err
			}
		}
	case map[string]any:
		if clip := isClip(v); clip || !message {
			if err := visit(v, clip); err != nil || clip {
				return err
			}
		}
		for _, key := range containers {
			if err := eachPart(v[key], false, visit, isClip, containers...); err != nil {
				return err
			}
		}
	}
	return nil
}

// redactClip checks the options beside a clip, but not the clip itself.
func redactClip(v any, field string, visit IRStringVisitor) (any, bool, error) {
	switch node := v.(type) {
	case map[string]any:
		if node == nil {
			return v, false, nil
		}
		for k, item := range node {
			if slices.Contains(protocolFields, k) {
				continue
			}
			next, blocked, err := redactClip(item, k, visit)
			if blocked || err != nil {
				return nil, blocked, err
			}
			node[k] = next
		}
		return node, false, nil
	case []any:
		for i, item := range node {
			next, blocked, err := redactClip(item, field, visit)
			if blocked || err != nil {
				return nil, blocked, err
			}
			node[i] = next
		}
		return node, false, nil
	case string:
		if slices.Contains(linkFields, field) {
			return v, false, nil // links are checked by themselves: see TakeClipLinks
		}
	}
	return RedactJSONValue(v, visit)
}
