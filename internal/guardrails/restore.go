package guardrails

import "bytes"

const (
	defaultMaxPlaceholderLen = 128
	hardMaxPlaceholderLen    = 512
	placeholderCoreTag       = "TOLLARCH_SECRET_"
)

var (
	placeholderPrefixBytes = []byte(PlaceholderPrefix)
	placeholderSuffixBytes = []byte(PlaceholderSuffix)
	placeholderCoreBytes   = []byte(placeholderCoreTag)
)

// StreamOption configures a StreamRestorer.
type StreamOption func(*StreamRestorer)

// WithJSONStringSafe controls whether restored secrets are escaped for safe
// embedding inside JSON string fields (e.g. SSE delta.content / text / tool arguments).
func WithJSONStringSafe(enabled bool) StreamOption {
	return func(r *StreamRestorer) {
		r.jsonStringSafe = enabled
	}
}

// jsonRestoreCtx tracks lightweight JSON lexer context across streamed chunks
// so placeholders inside stringified tool-call JSON arguments ("arguments",
// "partial_json", Responses function_call_arguments.delta, or "{...}" strings)
// receive double JSON-string escaping.
type jsonRestoreCtx struct {
	containers       []byte
	inStr            bool
	strEsc           bool
	strSawNonSpace   bool
	strStartsJSON    bool
	nestedQuote      bool
	nestedEsc        bool
	afterObjKeyStart bool
	capturingKey     bool
	awaitingColon    bool
	capturingTypeVal bool
	inArgsDeltaObj   bool
	keyBuf           [32]byte
	keyLen           int
	valBuf           [48]byte
	valLen           int
	lastKey          string
	activeFieldKey   string
}

func (jc *jsonRestoreCtx) resetLine() {
	jc.containers = jc.containers[:0]
	jc.inStr = false
	jc.strEsc = false
	jc.strSawNonSpace = false
	jc.strStartsJSON = false
	jc.nestedQuote = false
	jc.nestedEsc = false
	jc.afterObjKeyStart = false
	jc.capturingKey = false
	jc.awaitingColon = false
	jc.capturingTypeVal = false
	jc.inArgsDeltaObj = false
	jc.keyLen = 0
	jc.valLen = 0
	jc.lastKey = ""
	jc.activeFieldKey = ""
}

func (jc *jsonRestoreCtx) inObject() bool {
	return len(jc.containers) > 0 && jc.containers[len(jc.containers)-1] == '{'
}

func (jc *jsonRestoreCtx) doubleEscaped() bool {
	if !jc.inStr {
		return false
	}
	switch jc.activeFieldKey {
	case "arguments", "partial_json":
		return true
	case "delta":
		if jc.inArgsDeltaObj {
			return true
		}
	}
	return jc.strStartsJSON && jc.nestedQuote
}

func (jc *jsonRestoreCtx) advanceSlice(data []byte) {
	for _, b := range data {
		jc.advance(b)
	}
}

func (jc *jsonRestoreCtx) advance(b byte) {
	if jc.inStr {
		if b == '\n' || b == '\r' {
			jc.resetLine()
			return
		}
		if jc.strEsc {
			jc.strEsc = false
			if !jc.capturingKey {
				switch b {
				case '"':
					if !jc.nestedQuote {
						jc.nestedQuote = true
						jc.nestedEsc = false
					} else if jc.nestedEsc {
						jc.nestedEsc = false
					} else {
						jc.nestedQuote = false
					}
				case '\\':
					if jc.nestedQuote {
						jc.nestedEsc = !jc.nestedEsc
					}
				default:
					if jc.nestedQuote {
						jc.nestedEsc = false
					}
				}
			}
			return
		}
		if b == '\\' {
			jc.strEsc = true
			return
		}
		if b == '"' {
			jc.inStr = false
			jc.nestedQuote = false
			jc.nestedEsc = false
			if jc.capturingKey {
				jc.lastKey = string(jc.keyBuf[:jc.keyLen])
				jc.capturingKey = false
				jc.awaitingColon = true
			} else {
				if jc.capturingTypeVal {
					if string(jc.valBuf[:jc.valLen]) == "response.function_call_arguments.delta" {
						jc.inArgsDeltaObj = true
					}
					jc.capturingTypeVal = false
				}
				jc.activeFieldKey = ""
			}
			return
		}
		if jc.capturingKey {
			if jc.keyLen < len(jc.keyBuf) {
				jc.keyBuf[jc.keyLen] = b
				jc.keyLen++
			}
			return
		}
		if jc.capturingTypeVal && jc.valLen < len(jc.valBuf) {
			jc.valBuf[jc.valLen] = b
			jc.valLen++
		}
		if !jc.strSawNonSpace && b != ' ' && b != '\t' {
			jc.strSawNonSpace = true
			jc.strStartsJSON = b == '{' || b == '['
		}
		if jc.nestedQuote {
			jc.nestedEsc = false
		}
		return
	}

	switch b {
	case '\n', '\r':
		if len(jc.containers) == 0 {
			jc.resetLine()
		}
	case '{':
		if len(jc.containers) < 128 {
			jc.containers = append(jc.containers, '{')
		}
		jc.afterObjKeyStart = true
		jc.awaitingColon = false
		jc.activeFieldKey = ""
	case '[':
		if len(jc.containers) < 128 {
			jc.containers = append(jc.containers, '[')
		}
		jc.afterObjKeyStart = false
		jc.awaitingColon = false
		jc.activeFieldKey = ""
	case '}', ']':
		if len(jc.containers) > 0 {
			jc.containers = jc.containers[:len(jc.containers)-1]
		}
		jc.afterObjKeyStart = false
		jc.awaitingColon = false
		jc.activeFieldKey = ""
	case ',':
		jc.afterObjKeyStart = jc.inObject()
		jc.awaitingColon = false
		jc.activeFieldKey = ""
	case ':':
		if jc.awaitingColon {
			jc.activeFieldKey = jc.lastKey
			jc.awaitingColon = false
			jc.lastKey = ""
		}
	case '"':
		jc.inStr = true
		jc.strEsc = false
		jc.strSawNonSpace = false
		jc.strStartsJSON = false
		jc.nestedQuote = false
		jc.nestedEsc = false
		if jc.afterObjKeyStart {
			jc.capturingKey = true
			jc.keyLen = 0
			jc.afterObjKeyStart = false
		} else {
			jc.capturingKey = false
			if jc.activeFieldKey == "type" {
				jc.capturingTypeVal = true
				jc.valLen = 0
			}
		}
	}
}

// StreamRestorer restores deterministic placeholders back to raw secrets for a
// single in-flight HTTP response or SSE stream. It is not safe for concurrent
// calls on the same instance; create one StreamRestorer per response stream.
type StreamRestorer struct {
	restoreMap     RestoreMap
	jsonStringSafe bool
	maxBodyLen     int
	buf            []byte
	jctx           jsonRestoreCtx
	prevByte       byte
	hasPrev        bool
}

// NewStreamRestorer creates a streaming restorer backed by restoreMap.
// When restoreMap is empty, Process passes chunks through with zero buffering
// and zero allocation.
func NewStreamRestorer(restoreMap RestoreMap, opts ...StreamOption) *StreamRestorer {
	r := &StreamRestorer{
		restoreMap: restoreMap,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(r)
		}
	}
	maxLen := 0
	for k := range restoreMap {
		if len(k) > maxLen {
			maxLen = len(k)
		}
	}
	if maxLen > 0 {
		if maxLen < len(placeholderPrefixBytes)+len(placeholderSuffixBytes)+1 {
			maxLen = defaultMaxPlaceholderLen
		}
		if maxLen > hardMaxPlaceholderLen {
			maxLen = hardMaxPlaceholderLen
		}
		bodyLen := maxLen - len(placeholderPrefixBytes) - len(placeholderSuffixBytes)
		if bodyLen < 1 {
			bodyLen = defaultMaxPlaceholderLen
		}
		r.maxBodyLen = bodyLen
	}
	return r
}

// Process feeds one chunk into the restorer and returns all bytes ready to
// forward immediately. Chunks that contain no placeholder start byte ('<' or '\')
// are passed through with zero buffering delay.
func (r *StreamRestorer) Process(chunk []byte) []byte {
	if r == nil || len(r.restoreMap) == 0 || len(chunk) == 0 {
		return chunk
	}

	// Fast path: no buffered tail and no placeholder start byte ('<', '\', or placeholderCoreBytes[0]) in this chunk.
	if len(r.buf) == 0 && bytes.IndexByte(chunk, '<') < 0 && bytes.IndexByte(chunk, '\\') < 0 && bytes.IndexByte(chunk, placeholderCoreBytes[0]) < 0 {
		if r.jsonStringSafe {
			r.jctx.advanceSlice(chunk)
		}
		r.prevByte = chunk[len(chunk)-1]
		r.hasPrev = true
		return chunk
	}

	var data []byte
	if len(r.buf) == 0 {
		data = chunk
	} else {
		data = make([]byte, len(r.buf)+len(chunk))
		copy(data, r.buf)
		copy(data[len(r.buf):], chunk)
		r.buf = r.buf[:0]
	}

	out := make([]byte, 0, len(data))
	pos := 0
	for pos < len(data) {
		idx := indexPlaceholderLead(data[pos:])
		if idx < 0 {
			tail := data[pos:]
			if r.jsonStringSafe {
				r.jctx.advanceSlice(tail)
			}
			if len(tail) > 0 {
				r.prevByte = tail[len(tail)-1]
				r.hasPrev = true
			}
			out = append(out, tail...)
			break
		}
		if idx > 0 {
			span := data[pos : pos+idx]
			if r.jsonStringSafe {
				r.jctx.advanceSlice(span)
			}
			r.prevByte = span[len(span)-1]
			r.hasPrev = true
			out = append(out, span...)
			pos += idx
		}

		rem := data[pos:]
		var (
			wireLen        int
			canonicalKey   string
			doubleAngleEsc bool
			incomplete     bool
			ok             bool
		)
		if rem[0] == placeholderCoreBytes[0] {
			// 仅当 placeholderCoreBytes[0] 前一字节不是占位符正文字符时尝试裸占位符匹配，防止误伤子串。
			if !(r.hasPrev && isPlaceholderBodyByte(r.prevByte)) {
				wireLen, canonicalKey, incomplete, ok = matchBarePlaceholder(rem, r.maxBodyLen)
			}
		} else {
			wireLen, canonicalKey, doubleAngleEsc, incomplete, ok = matchWirePlaceholder(rem, r.maxBodyLen)
		}
		if incomplete {
			r.buf = append(r.buf[:0], rem...)
			break
		}
		if ok {
			if rawSecret, found := r.restoreMap[canonicalKey]; found {
				if !r.jsonStringSafe {
					out = append(out, rawSecret...)
				} else if doubleAngleEsc || r.jctx.doubleEscaped() {
					inner := appendJSONStringContent(nil, rawSecret)
					out = appendJSONStringContent(out, string(inner))
				} else {
					out = appendJSONStringContent(out, rawSecret)
				}
				r.hasPrev = false
				pos += wireLen
				continue
			}
		}

		// Not a placeholder start: emit 1 byte, advance lexer state, and continue.
		b := data[pos]
		if r.jsonStringSafe {
			r.jctx.advance(b)
		}
		r.prevByte = b
		r.hasPrev = true
		out = append(out, b)
		pos++
	}

	return out
}

func indexPlaceholderLead(b []byte) int {
	for i, c := range b {
		if c == '<' || c == '\\' || c == placeholderCoreBytes[0] {
			return i
		}
	}
	return -1
}

// matchBarePlaceholder 匹配被模型剥离了尖括号的裸占位符（TOLLARCH_SECRET_<BODY>），
// 仅在后续遇到非占位符正文字符时结束，避免误匹配更长标识符的前缀。
func matchBarePlaceholder(rem []byte, maxBodyLen int) (wireLen int, canonicalKey string, incomplete bool, ok bool) {
	if len(rem) < len(placeholderCoreBytes) {
		if bytes.HasPrefix(placeholderCoreBytes, rem) {
			return 0, "", true, false
		}
		return 0, "", false, false
	}
	if !bytes.HasPrefix(rem, placeholderCoreBytes) {
		return 0, "", false, false
	}

	bodyStart := len(placeholderCoreBytes)
	i := bodyStart
	for i < len(rem) && (i-bodyStart) < maxBodyLen && isPlaceholderBodyByte(rem[i]) {
		i++
	}
	bodyLen := i - bodyStart
	if i == len(rem) {
		return 0, "", true, false
	}
	if bodyLen == 0 || isPlaceholderBodyByte(rem[i]) {
		return 0, "", false, false
	}
	canonical := PlaceholderPrefix + string(rem[bodyStart:i]) + PlaceholderSuffix
	return i, canonical, false, true
}

// matchAngleToken matches a single '<' or '>' token in literal ('<' / '>'),
// JSON Unicode-escaped ('\u003c' / '\u003e'), or doubly JSON-escaped
// ('\\u003c' / '\\u003e') wire form.
func matchAngleToken(rem []byte, hexLower, hexUpper, literal byte) (consumed int, doubleEsc bool, incomplete bool, ok bool) {
	if len(rem) == 0 {
		return 0, false, true, false
	}
	if rem[0] == literal {
		return 1, false, false, true
	}
	if rem[0] != '\\' {
		return 0, false, false, false
	}
	if len(rem) == 1 {
		return 0, false, true, false
	}
	// Doubly-escaped \\u003c or \\u003e (7 bytes).
	if rem[1] == '\\' {
		const prefix = `\u003`
		for i := 0; i < len(prefix); i++ {
			if 1+i >= len(rem) {
				return 0, true, true, false
			}
			if rem[1+i] != prefix[i] {
				return 0, false, false, false
			}
		}
		if len(rem) < 7 {
			return 0, true, true, false
		}
		if rem[6] == hexLower || rem[6] == hexUpper {
			return 7, true, false, true
		}
		return 0, false, false, false
	}
	// Single-escaped \u003c or \u003e (6 bytes).
	const prefix = `u003`
	for i := 0; i < len(prefix); i++ {
		if 1+i >= len(rem) {
			return 0, false, true, false
		}
		if rem[1+i] != prefix[i] {
			return 0, false, false, false
		}
	}
	if len(rem) < 6 {
		return 0, false, true, false
	}
	if rem[5] == hexLower || rem[5] == hexUpper {
		return 6, false, false, true
	}
	return 0, false, false, false
}

func matchWirePlaceholder(rem []byte, maxBodyLen int) (wireLen int, canonicalKey string, doubleAngleEsc bool, incomplete bool, ok bool) {
	n1, d1, inc1, ok1 := matchAngleToken(rem, 'c', 'C', '<')
	if inc1 {
		return 0, "", false, true, false
	}
	if !ok1 {
		return 0, "", false, false, false
	}

	n2, d2, inc2, ok2 := matchAngleToken(rem[n1:], 'c', 'C', '<')
	if inc2 {
		return 0, "", false, true, false
	}
	if !ok2 {
		return 0, "", false, false, false
	}

	openLen := n1 + n2
	afterOpen := rem[openLen:]
	if len(afterOpen) < len(placeholderCoreBytes) {
		if bytes.HasPrefix(placeholderCoreBytes, afterOpen) {
			return 0, "", false, true, false
		}
		return 0, "", false, false, false
	}
	if !bytes.HasPrefix(afterOpen, placeholderCoreBytes) {
		return 0, "", false, false, false
	}

	bodyStart := openLen + len(placeholderCoreBytes)
	i := bodyStart
	for i < len(rem) && (i-bodyStart) < maxBodyLen && isPlaceholderBodyByte(rem[i]) {
		i++
	}
	bodyLen := i - bodyStart
	if i == len(rem) {
		if bodyLen < maxBodyLen {
			return 0, "", false, true, false
		}
		// Could still close right at maxBodyLen on next chunk.
		return 0, "", false, true, false
	}
	if bodyLen == 0 {
		return 0, "", false, false, false
	}

	c1, d3, inc3, ok3 := matchAngleToken(rem[i:], 'e', 'E', '>')
	if inc3 {
		return 0, "", false, true, false
	}
	if !ok3 {
		return 0, "", false, false, false
	}

	c2, d4, inc4, ok4 := matchAngleToken(rem[i+c1:], 'e', 'E', '>')
	if inc4 {
		return 0, "", false, true, false
	}
	if !ok4 {
		return 0, "", false, false, false
	}

	canonical := PlaceholderPrefix + string(rem[bodyStart:i]) + PlaceholderSuffix
	return i + c1 + c2, canonical, d1 || d2 || d3 || d4, false, true
}

// Flush emits any remaining buffered partial prefix at end-of-stream so no
// bytes are ever dropped.
func (r *StreamRestorer) Flush() []byte {
	if r == nil || len(r.buf) == 0 {
		return nil
	}
	out := make([]byte, len(r.buf))
	copy(out, r.buf)
	r.buf = r.buf[:0]
	return out
}

// RestoreBytes restores all placeholders in a complete non-streaming payload.
func (r *StreamRestorer) RestoreBytes(data []byte) []byte {
	if r == nil || len(r.restoreMap) == 0 || len(data) == 0 {
		return data
	}
	head := r.Process(data)
	tail := r.Flush()
	if len(tail) == 0 {
		return head
	}
	out := make([]byte, len(head)+len(tail))
	copy(out, head)
	copy(out[len(head):], tail)
	return out
}

// RestoreString restores all placeholders in a complete non-streaming string.
func (r *StreamRestorer) RestoreString(text string) string {
	if r == nil || len(r.restoreMap) == 0 || text == "" {
		return text
	}
	return string(r.RestoreBytes([]byte(text)))
}

func isPlaceholderBodyByte(c byte) bool {
	return (c >= 'A' && c <= 'Z') ||
		(c >= 'a' && c <= 'z') ||
		(c >= '0' && c <= '9') ||
		c == '_'
}
