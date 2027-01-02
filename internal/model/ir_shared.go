package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"

	"github.com/caoergou/tollarch/internal/pricing"
)

// ErrRequestTranslation 表示请求在触达上游前因跨协议语义不兼容而被拒绝。
var ErrRequestTranslation = errors.New("request cannot be represented on the selected model protocol")

// ErrThinkingToolHistory 表示携带提供商私有思考历史的工具调用无法在当前目标协议上安全续轮。
var ErrThinkingToolHistory = errors.New("tool call requires thinking history; use the native Anthropic Messages endpoint to continue")

const maxMessagesSSEFrameBytes = 8 << 20

// customInputSchema 用于将 Responses 自由文本 custom tool 编码为标准单字段 input 函数工具。
var customInputSchema = map[string]any{
	"type":       "object",
	"properties": map[string]any{"input": map[string]any{"type": "string"}},
	"required":   []any{"input"},
}

// ResponsesToMessagesOptions 配置 Responses -> Messages 请求编码选项。
type ResponsesToMessagesOptions struct {
	FallbackMaxTokens    int
	AutoCacheBreakpoints *bool
	UpstreamVendor       string
	Warnings             *[]string
	NamespaceCodec       **NamespaceToolCodec
	ToolIDCodec          **ToolIDCodec
}

// ResponsesTranslationError 表示涉及 OpenAI Responses 协议时的结构化 400 转换错误。
type ResponsesTranslationError struct {
	StatusCode int
	Code       string
	Field      string
	Message    string
}

func (e *ResponsesTranslationError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("%s (%s): %s", e.Code, e.Field, e.Message)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *ResponsesTranslationError) Unwrap() error { return ErrRequestTranslation }

// ToResponsesErrorBody 按 OpenAI Responses 标准错误信封序列化该错误。
func (e *ResponsesTranslationError) ToResponsesErrorBody() []byte {
	var param any
	if e.Field != "" {
		param = e.Field
	}
	b, _ := marshalNoEscape(map[string]any{
		"error": map[string]any{
			"type":    "invalid_request_error",
			"code":    e.Code,
			"message": e.Message,
			"param":   param,
		},
	})
	return b
}

func responsesMessagesErr(code, field, msg string) *ResponsesTranslationError {
	return &ResponsesTranslationError{
		StatusCode: http.StatusBadRequest,
		Code:       code,
		Field:      field,
		Message:    msg,
	}
}

func marshalNoEscape(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	b := buf.Bytes()
	if len(b) > 0 && b[len(b)-1] == '\n' {
		b = b[:len(b)-1]
	}
	return b, nil
}

func parsePositiveInt(v any) (int, error) {
	switch n := v.(type) {
	case int:
		if n <= 0 {
			return 0, errors.New("must be a positive integer")
		}
		return n, nil
	case int64:
		if n <= 0 {
			return 0, errors.New("must be a positive integer")
		}
		return int(n), nil
	case float64:
		if math.IsNaN(n) || math.IsInf(n, 0) || n <= 0 || math.Trunc(n) != n {
			return 0, errors.New("must be a positive integer")
		}
		return int(n), nil
	case json.Number:
		i, err := n.Int64()
		if err != nil || i <= 0 {
			return 0, errors.New("must be a positive integer")
		}
		return int(i), nil
	default:
		return 0, errors.New("must be a positive integer")
	}
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

// ChatReasoningField 检测 Chat 消息中携带的提供商私有推理字段名。
func ChatReasoningField(message map[string]any) string {
	for _, field := range []string{"reasoning", "reasoning_content", "reasoning_details", "thinking_blocks"} {
		// Empty text is a placeholder. A structured value can still bind history.
		if (field == "reasoning" || field == "reasoning_content") && message[field] == "" {
			continue
		}
		if message[field] != nil {
			return field
		}
	}
	return ""
}

// Keep the original spelling of the scheme, media type and base64 marker
// on the native route. Other protocols need a plain MIME type and base64 data.
func decodeImageURL(u string, origin Protocol) IRPart {
	p := IRPart{Kind: PartMedia, Modality: ModalityImage, SourceKind: MediaSourceURL, URL: u}
	const scheme, marker = "data:", ";base64"
	if len(u) < len(scheme) || !strings.EqualFold(u[:len(scheme)], scheme) {
		return p
	}
	meta, data, found := strings.Cut(u[len(scheme):], ",")
	end := len(meta) - len(marker)
	if !found || end < 0 || !strings.EqualFold(meta[end:], marker) {
		return p
	}
	mediaType, err := url.PathUnescape(meta[:end])
	if err != nil || strings.ContainsAny(mediaType, " \t\r\n\x00;,") {
		// A parameterized URL cannot be reduced to a plain image type. Keep
		// it as a URL for encoders that can send the original address.
		return p
	}
	fields := map[string]any{"_data_header": u[:len(u)-len(data)]}
	if strings.Contains(data, "%") {
		// QueryUnescape would replace a literal '+' in the data with a space.
		decoded, err := url.PathUnescape(data)
		if err != nil || !cleanBase64(decoded) || strings.ContainsAny(decoded, " \t\r\n,") {
			return p
		}
		fields["_escaped_data"] = data
		data = decoded
	}
	p.SourceKind, p.MIMEType, p.Data, p.URL = MediaSourceBase64, mediaType, data, ""
	p.Ext = DialectExt{Origin: origin, SafeFields: fields}
	return p
}

func (p IRPart) dataURL(target Protocol) string {
	if header, ok := p.Ext.SafeFields["_data_header"].(string); ok && p.Ext.Origin == target {
		if escaped, ok := p.Ext.SafeFields["_escaped_data"].(string); ok {
			return header + escaped
		}
		return header + p.Data
	}
	return "data:" + p.MIMEType + ";base64," + p.Data
}

// A Chat file and a Responses input_file carry the same fields. The MIME type
// determines channel permissions. Only the native encoder needs the container.
func decodeInlineFile(file map[string]any, origin Protocol) IRPart {
	data, _ := file["file_data"].(string)
	p := decodeImageURL(data, origin)
	p.Title, _ = file["filename"].(string)
	// Consult the same tolerant address reader as the video policy. A supplier
	// may recognize an escaped image type even when a strict reader does not.
	address, _ := readDataAddress(data)
	image := strings.HasPrefix(address.kind, "image/") || strings.HasPrefix(strings.ToLower(strings.TrimSpace(p.MIMEType)), "image/")
	if p.SourceKind == MediaSourceBase64 {
		p.Ext.SafeFields["_file"] = true
		if !image {
			p.Modality = ModalityDocument
		}
	} else if image {
		// Non-base64 data URLs still declare an image. Keep the URL intact.
		p.Ext = DialectExt{Origin: origin, SafeFields: map[string]any{"_file": true}}
	} else {
		p.Modality, p.SourceKind = ModalityDocument, MediaSourceBase64
		p.MIMEType, p.Data, p.URL = "application/pdf", data, ""
	}
	return p
}

func (p IRPart) fileBlockModality(target Protocol) IRModality {
	if p.Ext.Origin == target && p.Ext.SafeFields["_file"] == true {
		return ModalityDocument
	}
	return p.Modality
}

func encodeInlineFile(p IRPart) map[string]any {
	data := p.Data
	if p.SourceKind == MediaSourceURL {
		data = p.URL
	} else if p.Ext.SafeFields["_file"] == true {
		data = p.dataURL(p.Ext.Origin)
	}
	file := map[string]any{"file_data": data}
	if p.Title != "" {
		file["filename"] = p.Title
	}
	return file
}

func validImageMediaType(mediaType string) bool {
	return len(mediaType) > len("image/") &&
		strings.EqualFold(mediaType[:len("image/")], "image/") &&
		!strings.ContainsAny(mediaType, " \t\r\n;,")
}

func validHTTPImageURL(rawURL string) bool {
	if rawURL == "" || strings.TrimSpace(rawURL) != rawURL || strings.ContainsAny(rawURL, " \t\r\n") {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

func geminiPartInline(part map[string]any) (geminiBlob, bool) {
	raw, ok := part["inlineData"].(map[string]any)
	if !ok {
		raw, ok = part["inline_data"].(map[string]any)
	}
	if !ok {
		return geminiBlob{}, false
	}
	mime, _ := raw["mimeType"].(string)
	if mime == "" {
		mime, _ = raw["mime_type"].(string)
	}
	data, _ := raw["data"].(string)
	return geminiBlob{MimeType: mime, Data: data}, true
}

type anthropicThinkingEnvelope struct {
	V         int    `json:"v"`
	Provider  string `json:"provider"`
	Type      string `json:"type"`
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
	Data      string `json:"data,omitempty"`
}

func decodeThinkingEnvelopeForTarget(encoded, targetModel string) (*anthropicThinkingEnvelope, EnvelopeAction, bool) {
	if encoded == "" {
		return nil, EnvelopeActionNone, false
	}
	if IsReasoningEnvelope(encoded) {
		p, act, err := OpenReasoningEnvelope(encoded, "anthropic", targetModel)
		if err != nil || act != EnvelopeActionUnwrapped || p == nil {
			return nil, EnvelopeActionStripped, false
		}
		switch p.Kind {
		case ReasoningKindAnthropicThinking:
			if p.RawData == "" {
				return nil, EnvelopeActionStripped, false
			}
			return &anthropicThinkingEnvelope{
				V:         1,
				Provider:  "anthropic",
				Type:      "thinking",
				Thinking:  p.Thinking,
				Signature: p.RawData,
			}, EnvelopeActionUnwrapped, true
		case ReasoningKindAnthropicRedacted:
			if p.RawData == "" {
				return nil, EnvelopeActionStripped, false
			}
			return &anthropicThinkingEnvelope{
				V:        1,
				Provider: "anthropic",
				Type:     "redacted_thinking",
				Data:     p.RawData,
			}, EnvelopeActionUnwrapped, true
		default:
			return nil, EnvelopeActionStripped, false
		}
	}
	return nil, EnvelopeActionStripped, false
}

func decodeThinkingEnvelope(encoded string) (*anthropicThinkingEnvelope, bool) {
	env, _, ok := decodeThinkingEnvelopeForTarget(encoded, "")
	return env, ok
}

func reasoningEffortToBudget(effort string, maxTokens int) int {
	if maxTokens <= 1024 {
		return 0
	}
	var desired int
	switch effort {
	case "low":
		desired = 2048
	case "medium":
		desired = 8192
	case "high":
		desired = 16384
	default:
		return 0
	}
	if desired >= maxTokens {
		desired = maxTokens - 1
	}
	if desired < 1024 {
		return 0
	}
	return desired
}

// applyAutoCacheBreakpoints 在 Responses -> Messages 转换时向最多 3 个稳定前缀边界插入 ephemeral 缓存断点。
func applyAutoCacheBreakpoints(tools, systemBlocks, turns []map[string]any) {
	ephemeral := func() map[string]any {
		return map[string]any{"type": "ephemeral"}
	}
	if len(tools) > 0 {
		tools[len(tools)-1]["cache_control"] = ephemeral()
	}
	if len(systemBlocks) > 0 {
		systemBlocks[len(systemBlocks)-1]["cache_control"] = ephemeral()
	}
	var userIndices []int
	for i, turn := range turns {
		if turn["role"] == "user" {
			userIndices = append(userIndices, i)
		}
	}
	if len(userIndices) == 0 {
		return
	}
	targetIdx := userIndices[len(userIndices)-1]
	if len(userIndices) >= 2 {
		targetIdx = userIndices[len(userIndices)-2]
	}
	if blocks, ok := turns[targetIdx]["content"].([]map[string]any); ok && len(blocks) > 0 {
		blocks[len(blocks)-1]["cache_control"] = ephemeral()
	}
}

func reasoningItemWithEncrypted(id, summaryText, encrypted string) map[string]any {
	summary := []any{}
	if summaryText != "" {
		summary = append(summary, map[string]any{"type": "summary_text", "text": summaryText})
	}
	item := map[string]any{
		"type":    "reasoning",
		"id":      id,
		"summary": summary,
	}
	if encrypted != "" {
		item["encrypted_content"] = encrypted
	}
	return item
}

func toolCallItem(id, callID, name, args string, custom map[string]bool) map[string]any {
	if custom[name] {
		var v struct {
			Input string `json:"input"`
		}
		if json.Unmarshal([]byte(args), &v) == nil {
			return map[string]any{
				"type":    "custom_tool_call",
				"id":      id,
				"status":  "completed",
				"call_id": callID,
				"name":    name,
				"input":   v.Input,
			}
		}
	}
	return map[string]any{
		"type":      "function_call",
		"id":        id,
		"status":    "completed",
		"call_id":   callID,
		"name":      name,
		"arguments": args,
	}
}

type anthropicRespBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type anthropicRespMessage struct {
	ID         string               `json:"id"`
	Type       string               `json:"type"`
	Role       string               `json:"role"`
	Model      string               `json:"model"`
	Content    []anthropicRespBlock `json:"content"`
	StopReason string               `json:"stop_reason"`
	Usage      *anthropicUsage      `json:"usage"`
}

type anthropicSSEEvent struct {
	Type    string               `json:"type"`
	Message anthropicRespMessage `json:"message"`
	Index   int                  `json:"index"`
	Block   anthropicRespBlock   `json:"content_block"`
	Delta   struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		Thinking    string `json:"thinking"`
		Signature   string `json:"signature"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage *anthropicUsage `json:"usage"`
	Error *struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

type responsesFullUsage struct {
	InputTokens  *float64 `json:"input_tokens"`
	InputDetails struct {
		Cached             *float64 `json:"cached_tokens"`
		CacheWrite         *float64 `json:"cache_write_tokens"`
		CacheCreationInput *float64 `json:"cache_creation_input_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens  *float64 `json:"output_tokens"`
	OutputDetails struct {
		Reasoning *float64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

func (u *responsesFullUsage) update(next *responsesFullUsage) {
	if next == nil {
		return
	}
	mergeUsageField(&u.InputTokens, next.InputTokens)
	mergeUsageField(&u.InputDetails.Cached, next.InputDetails.Cached)
	mergeUsageField(&u.InputDetails.CacheWrite, next.InputDetails.CacheWrite)
	mergeUsageField(&u.InputDetails.CacheCreationInput, next.InputDetails.CacheCreationInput)
	mergeUsageField(&u.OutputTokens, next.OutputTokens)
	mergeUsageField(&u.OutputDetails.Reasoning, next.OutputDetails.Reasoning)
}

func (u *responsesFullUsage) toPricingUsage() pricing.Usage {
	if u == nil {
		return nil
	}
	ru := &responsesUsage{
		InputTokens:  u.InputTokens,
		OutputTokens: u.OutputTokens,
	}
	ru.InputDetails.Cached = u.InputDetails.Cached
	ru.InputDetails.CacheWrite = u.InputDetails.CacheWrite
	ru.InputDetails.CacheCreationInput = u.InputDetails.CacheCreationInput
	return ru.quantities()
}

type responsesWireReply struct {
	ID                string          `json:"id"`
	Status            string          `json:"status"`
	Model             string          `json:"model"`
	Error             json.RawMessage `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Output []struct {
		Type             string `json:"type"`
		ID               string `json:"id"`
		EncryptedContent string `json:"encrypted_content"`
		Summary          []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"summary"`
		Content []struct {
			Type    string `json:"type"`
			Text    string `json:"text"`
			Refusal string `json:"refusal"`
		} `json:"content"`
		CallID    string `json:"call_id"`
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Input     string `json:"input"`
	} `json:"output"`
	Usage *responsesFullUsage `json:"usage"`
}
