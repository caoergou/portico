package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
)

const maxProjectedBodyBytes = 32 << 20

// ResponseModelWriter 在不缓冲整条流、不改写正文和工具参数的前提下，
// 将 2xx 普通 JSON 与流式 SSE 的标准协议模型元数据投影为对外公开模型名。
type ResponseModelWriter struct {
	w                        http.ResponseWriter
	protocol, publicModel    string
	status                   int
	stream, headerSent, pass bool
	jsonDone                 bool
	buf                      bytes.Buffer
}

// NewResponseModelWriter 创建成员响应协议元数据投影写入器。
func NewResponseModelWriter(w http.ResponseWriter, protocol, publicModel string, stream bool) *ResponseModelWriter {
	return &ResponseModelWriter{w: w, protocol: protocol, publicModel: publicModel, stream: stream}
}

// Header 透传底层响应头，保留上游 X-Request-Id 给管理追踪提取。
func (p *ResponseModelWriter) Header() http.Header { return p.w.Header() }

// WriteHeader 仅对 2xx 响应启用元数据投影，非 2xx 响应原样透传以保持重试与脱敏界线不变。
func (p *ResponseModelWriter) WriteHeader(code int) {
	if p.status != 0 {
		return
	}
	p.status = code
	p.pass = p.publicModel == "" || code < 200 || code >= 300
	if !p.pass {
		p.Header().Del("Content-Length")
		// The adapter selects the wire format from the request; upstream MIME headers may be wrong.
		if !p.stream {
			p.Header().Set("Content-Type", "application/json")
			return
		}
		p.Header().Set("Content-Type", "text/event-stream")
	}
	p.headerSent = true
	p.w.WriteHeader(code)
}

// Write 对 SSE 逐帧投影并立即刷出，对普通 JSON 在对象完整后立即投影写出。
func (p *ResponseModelWriter) Write(b []byte) (int, error) {
	if p.status == 0 {
		p.WriteHeader(http.StatusOK)
	}
	if p.pass {
		return p.w.Write(b)
	}
	if p.stream {
		return p.writeSSE(b)
	}
	if p.jsonDone {
		if len(bytes.TrimSpace(b)) == 0 {
			return len(b), nil
		}
		return 0, fmt.Errorf("%w: unexpected trailing data after JSON response", ErrAcceptanceUnknown)
	}
	if len(b) > maxProjectedBodyBytes-p.buf.Len() {
		p.buf.Reset()
		return 0, fmt.Errorf("%w: oversized projected response body", ErrAcceptanceUnknown)
	}
	raw := b
	if p.buf.Len() != 0 || !json.Valid(b) {
		p.buf.Write(b)
		raw = p.buf.Bytes()
		if !json.Valid(raw) {
			return len(b), nil
		}
	}
	out := ProjectResponseJSON(raw, p.protocol, p.publicModel)
	p.buf.Reset()
	p.headerSent = true
	p.w.WriteHeader(p.status)
	p.jsonDone = true
	if err := writeAllBytes(p.w, out); err != nil {
		return 0, err
	}
	return len(b), nil
}

// Flush 转发底层刷新能力，保持流式实时性。
func (p *ResponseModelWriter) Flush() {
	if !p.headerSent {
		return
	}
	if f, ok := p.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Close 校核未刷出的残留缓冲：截断或非法普通 JSON 以及未闭合 SSE 尾帧一律丢弃并返回受理未知错误，
// 绝不向客户端回显原始未投影字节，也不生成伪成功终止（P1/P2）。
func (p *ResponseModelWriter) Close() error {
	if p.pass {
		return nil
	}
	rem := bytes.TrimSpace(p.buf.Bytes())
	p.buf.Reset()
	if len(rem) == 0 {
		return nil
	}
	if p.stream {
		return fmt.Errorf("%w: truncated SSE event", ErrAcceptanceUnknown)
	}
	return fmt.Errorf("%w: truncated or invalid JSON response", ErrAcceptanceUnknown)
}

func (p *ResponseModelWriter) writeSSE(b []byte) (int, error) {
	if len(b) == 0 {
		return 0, nil
	}
	if p.buf.Len()+len(b) > maxProjectedBodyBytes {
		p.buf.Reset()
		return 0, fmt.Errorf("%w: oversized projected SSE event", ErrAcceptanceUnknown)
	}
	fromBuf := p.buf.Len() > 0
	src := b
	if fromBuf {
		_, _ = p.buf.Write(b)
		src = p.buf.Bytes()
	}
	fl, _ := p.w.(http.Flusher)
	for len(src) > 0 {
		end := findSSEFrameEnd(src)
		if end == 0 {
			break
		}
		out, err := projectSSEFrame(src[:end], p.protocol, p.publicModel)
		if err != nil {
			p.buf.Reset()
			return 0, err
		}
		if err := writeAllBytes(p.w, out); err != nil {
			p.buf.Reset()
			return 0, err
		}
		if fl != nil {
			fl.Flush()
		}
		src = src[end:]
	}
	if fromBuf {
		rem := append([]byte(nil), src...)
		p.buf.Reset()
		_, _ = p.buf.Write(rem)
	} else if len(src) > 0 {
		_, _ = p.buf.Write(src)
	}
	return len(b), nil
}

func writeAllBytes(w http.ResponseWriter, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n <= 0 {
			return errors.New("short write on projected response")
		}
		b = b[n:]
	}
	return nil
}

func findSSEFrameEnd(b []byte) int {
	for i := 0; i < len(b); i++ {
		if b[i] != '\n' {
			continue
		}
		if i+1 < len(b) && b[i+1] == '\n' {
			return i + 2
		}
		if i+2 < len(b) && b[i+1] == '\r' && b[i+2] == '\n' {
			return i + 3
		}
	}
	return 0
}

// ProjectResponseJSON 仅改写标准协议模型元数据字符串字段，保留未改动字段的值，绝不碰用户正文与工具参数。
func ProjectResponseJSON(raw []byte, protocol, publicModel string) []byte {
	out, changed := projectResponseJSONChanged(raw, protocol, publicModel)
	if !changed {
		return raw
	}
	if len(raw) > 0 && raw[len(raw)-1] == '\n' {
		out = append(out, '\n')
	}
	return out
}

// ProjectSSEFrame 仅投影单条 SSE 帧中的标准协议模型元数据字段，保留原有 event/id/注释行。
// 非 [DONE] 且无法解析为合法 JSON 的 data 帧返回 nil，避免回显未投影元数据。
func ProjectSSEFrame(frame []byte, protocol, publicModel string) []byte {
	out, err := projectSSEFrame(frame, protocol, publicModel)
	if err != nil {
		return nil
	}
	return out
}

func projectSSEFrame(frame []byte, protocol, publicModel string) ([]byte, error) {
	if publicModel == "" || len(frame) == 0 {
		return frame, nil
	}
	var data bytes.Buffer
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		if trimmed := bytes.TrimSuffix(line, []byte("\r")); len(trimmed) > 0 {
			appendSSEData(&data, trimmed)
		}
	}
	payload := bytes.TrimSpace(data.Bytes())
	if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
		return frame, nil
	}
	if !json.Valid(payload) {
		return nil, fmt.Errorf("%w: invalid JSON in SSE event", ErrAcceptanceUnknown)
	}
	projected, changed := projectResponseJSONChanged(payload, protocol, publicModel)
	if !changed {
		return frame, nil
	}
	var out bytes.Buffer
	out.Grow(len(frame) + len(publicModel))
	wroteData := false
	for line := range bytes.SplitSeq(frame, []byte("\n")) {
		trimmed := bytes.TrimSuffix(line, []byte("\r"))
		if len(trimmed) == 0 {
			continue
		}
		if bytes.HasPrefix(trimmed, []byte("data:")) {
			if !wroteData {
				out.WriteString("data: ")
				out.Write(projected)
				out.WriteByte('\n')
				wroteData = true
			}
			continue
		}
		out.Write(trimmed)
		out.WriteByte('\n')
	}
	if !wroteData {
		return frame, nil
	}
	out.WriteByte('\n')
	return out.Bytes(), nil
}

func projectResponseJSONChanged(raw []byte, protocol, publicModel string) ([]byte, bool) {
	trimmed := bytes.TrimSpace(raw)
	if publicModel == "" || len(trimmed) == 0 || trimmed[0] != '{' {
		return raw, false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &obj); err != nil || obj == nil {
		return raw, false
	}
	encoded, err := json.Marshal(publicModel)
	if err != nil {
		return raw, false
	}
	changed := false
	switch protocol {
	case "openai-chat":
		changed = replaceJSONString(obj, "model", encoded)
	case "anthropic":
		changed = replaceJSONString(obj, "model", encoded)
		changed = replaceNestedJSONString(obj, "message", "model", encoded) || changed
	case "openai-responses":
		changed = replaceJSONString(obj, "model", encoded)
		changed = replaceNestedJSONString(obj, "response", "model", encoded) || changed
	case "gemini":
		changed = replaceJSONString(obj, "modelVersion", encoded)
	default:
		return raw, false
	}
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw, false
	}
	return out, true
}

func replaceJSONString(obj map[string]json.RawMessage, field string, encoded json.RawMessage) bool {
	trimmed := bytes.TrimSpace(obj[field])
	if len(trimmed) == 0 || trimmed[0] != '"' || bytes.Equal(trimmed, encoded) {
		return false
	}
	obj[field] = encoded
	return true
}

func replaceNestedJSONString(obj map[string]json.RawMessage, parent, field string, encoded json.RawMessage) bool {
	trimmed := bytes.TrimSpace(obj[parent])
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	var nested map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &nested); err != nil || nested == nil || !replaceJSONString(nested, field, encoded) {
		return false
	}
	rebuilt, err := json.Marshal(nested)
	if err != nil {
		return false
	}
	obj[parent] = rebuilt
	return true
}
