// Canonical-IR-backed compatibility delegates for package-level request/response/proxy
// entrypoints exercised directly by unit tests. Zero pairwise O(N²) translation logic
// lives here: every call decodes into CanonicalRequest / CanonicalResponse /
// CanonicalStreamEvent and encodes through the registered symmetric ProtocolCodecs.
package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

func translateRequestViaIR(src, dst Protocol, body map[string]any, streamOverride *bool, opts IREncodeOptions) (*IREncodedPlan, error) {
	ir, err := DecodeCanonicalRequest(src, body, nil, IRDecodeOptions{})
	if err != nil {
		return nil, err
	}
	if streamOverride != nil {
		ir.Stream = *streamOverride
	}
	codec, ok := LookupProtocolCodec(dst)
	if !ok {
		return nil, NewTranslationError("missing codec for " + string(dst))
	}
	return codec.EncodeRequest(ir, opts)
}

// --- Request Compatibility Entrypoints ---

func ChatToMessages(body map[string]any, upstream string) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolChat, ProtocolMessages, body, nil, IREncodeOptions{UpstreamModel: upstream})
	if err != nil {
		return nil, err
	}
	return plan.Body, nil
}

func AnthropicToOpenAI(in map[string]any) (map[string]any, error) {
	out, _, err := AnthropicToOpenAIWithWarnings(in)
	return out, err
}

func normalizeJSONCompatMap(in map[string]any) (map[string]any, error) {
	b, err := marshalNoEscape(in)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func AnthropicToOpenAIWithWarnings(in map[string]any) (map[string]any, []string, error) {
	plan, err := translateRequestViaIR(ProtocolMessages, ProtocolChat, in, nil, IREncodeOptions{})
	if err != nil {
		return nil, nil, err
	}
	norm, err := normalizeJSONCompatMap(plan.Body)
	if err != nil {
		return nil, nil, err
	}
	return norm, plan.Warnings, nil
}

func ChatToResponses(body map[string]any) (map[string]any, []string, error) {
	plan, err := translateRequestViaIR(ProtocolChat, ProtocolResponses, body, nil, IREncodeOptions{})
	if err != nil {
		return nil, nil, err
	}
	return plan.Body, plan.Warnings, nil
}

func ResponsesToChat(body map[string]any) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolResponses, ProtocolChat, body, nil, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	return normalizeJSONCompatMap(plan.Body)
}

func TranslateResponsesToMessagesRequest(body map[string]any, upstreamModel string, opts ResponsesToMessagesOptions) (map[string]any, []byte, error) {
	if body == nil {
		return nil, nil, responsesMessagesErr("invalid_request_error", "body", "request body is required")
	}
	plan, err := translateRequestViaIR(ProtocolResponses, ProtocolMessages, body, nil, IREncodeOptions{
		UpstreamModel:        upstreamModel,
		UpstreamVendor:       opts.UpstreamVendor,
		FallbackMaxTokens:    opts.FallbackMaxTokens,
		AutoCacheBreakpoints: opts.AutoCacheBreakpoints,
	})
	if err != nil {
		return nil, nil, err
	}
	if opts.NamespaceCodec != nil && plan.State != nil {
		*opts.NamespaceCodec = plan.State.Namespaces
	}
	if opts.ToolIDCodec != nil && plan.State != nil {
		*opts.ToolIDCodec = plan.State.ToolIDs
	}
	if opts.Warnings != nil {
		*opts.Warnings = append(*opts.Warnings, plan.Warnings...)
	}
	encoded, err := CanonicalMarshal(plan.Body)
	if err != nil {
		return nil, nil, err
	}
	return plan.Body, encoded, nil
}

func MessagesToResponses(body map[string]any) (map[string]any, []string, error) {
	return TranslateMessagesToResponsesRequest(body, "")
}

func TranslateMessagesToResponsesRequest(body map[string]any, upstreamModel string) (map[string]any, []string, error) {
	if body == nil {
		return nil, nil, responsesMessagesErr("invalid_request_error", "body", "request body is required")
	}
	plan, err := translateRequestViaIR(ProtocolMessages, ProtocolResponses, body, nil, IREncodeOptions{
		UpstreamModel: upstreamModel,
	})
	if err != nil {
		return nil, nil, err
	}
	return plan.Body, plan.Warnings, nil
}

func ChatToGemini(body map[string]any) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolChat, ProtocolGemini, body, nil, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	return plan.Body, nil
}

func GeminiToChat(body map[string]any, stream bool) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolGemini, ProtocolChat, body, &stream, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	delete(plan.Body, "model")
	return normalizeJSONCompatMap(plan.Body)
}

func ResponsesToGemini(body map[string]any) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolResponses, ProtocolGemini, body, nil, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	return plan.Body, nil
}

func GeminiToResponses(body map[string]any, stream bool) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolGemini, ProtocolResponses, body, &stream, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	delete(plan.Body, "model")
	return normalizeJSONCompatMap(plan.Body)
}

func MessagesToGemini(body map[string]any) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolMessages, ProtocolGemini, body, nil, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	return plan.Body, nil
}

func GeminiToMessages(body map[string]any, stream bool) (map[string]any, error) {
	plan, err := translateRequestViaIR(ProtocolGemini, ProtocolMessages, body, &stream, IREncodeOptions{})
	if err != nil {
		return nil, err
	}
	if plan.Body["model"] == "" {
		delete(plan.Body, "model")
	}
	return normalizeJSONCompatMap(plan.Body)
}

// --- Response & Error Compatibility Entrypoints ---

func translateResponseViaIR(src, dst Protocol, raw []byte, publicModel string, state *IRCodecState) ([]byte, pricing.Usage, error) {
	srcCodec, ok := LookupProtocolCodec(src)
	if !ok {
		return nil, nil, fmt.Errorf("missing codec for %s", src)
	}
	dstCodec, ok := LookupProtocolCodec(dst)
	if !ok {
		return nil, nil, fmt.Errorf("missing codec for %s", dst)
	}
	if state == nil {
		state = &IRCodecState{}
	}
	state.OriginProtocol = dst
	state.TargetProtocol = src
	state.PublicModel = publicModel
	resp, err := srcCodec.DecodeResponse(context.Background(), raw, state)
	if err != nil {
		return nil, extractFallbackUsageOnDecodeError(src, raw), err
	}
	encoded, err := dstCodec.EncodeResponse(resp, state)
	return encoded, resp.Usage, err
}

func OpenAIToAnthropic(raw []byte, model string) ([]byte, error) {
	out, _, err := translateResponseViaIR(ProtocolChat, ProtocolMessages, raw, model, nil)
	return out, err
}

func chatCompletionToResponse(raw []byte, model string, custom map[string]bool) ([]byte, error) {
	out, _, err := translateResponseViaIR(ProtocolChat, ProtocolResponses, raw, model, &IRCodecState{CustomTools: custom})
	return out, err
}

func TranslateResponsesToChatResponse(raw []byte, model string) ([]byte, pricing.Usage, error) {
	return translateResponseViaIR(ProtocolResponses, ProtocolChat, raw, model, nil)
}

func TranslateResponsesToMessagesResponse(raw []byte, model string) ([]byte, pricing.Usage, error) {
	return translateResponseViaIR(ProtocolResponses, ProtocolMessages, raw, model, nil)
}

func TranslateMessagesToResponsesResponse(raw []byte, model string, customTools map[string]bool) ([]byte, pricing.Usage, error) {
	return TranslateMessagesToResponsesResponseWithCodec(raw, model, customTools, nil, nil)
}

func TranslateMessagesToResponsesResponseWithCodec(raw []byte, model string, customTools map[string]bool, nsCodec *NamespaceToolCodec, idCodec *ToolIDCodec) ([]byte, pricing.Usage, error) {
	return translateResponseViaIR(ProtocolMessages, ProtocolResponses, raw, model, &IRCodecState{
		CustomTools: customTools,
		Namespaces:  nsCodec,
		ToolIDs:     idCodec,
	})
}

func TranslateAnthropicErrorToResponsesError(statusCode int, raw []byte) []byte {
	var env struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &env)
	errType, errCode := "server_error", "server_error"
	switch env.Error.Type {
	case "invalid_request_error":
		errType, errCode = "invalid_request_error", "invalid_request_error"
	case "authentication_error":
		errType, errCode = "authentication_error", "invalid_api_key"
	case "permission_error":
		errType, errCode = "permission_error", "insufficient_permissions"
	case "not_found_error":
		errType, errCode = "not_found_error", "not_found"
	case "rate_limit_error":
		errType, errCode = "rate_limit_error", "rate_limit_exceeded"
	case "request_too_large":
		errType, errCode = "invalid_request_error", "context_length_exceeded"
	case "overloaded_error":
		errType, errCode = "server_error", "server_overloaded"
	default:
		if statusCode >= 400 && statusCode < 500 {
			errType, errCode = "invalid_request_error", "invalid_request_error"
		}
	}
	errMsg := env.Error.Message
	if errMsg == "" {
		errMsg = responseErrorMessage
	}
	b, _ := marshalNoEscape(map[string]any{
		"error": map[string]any{
			"type":    errType,
			"code":    errCode,
			"message": errMsg,
			"param":   nil,
		},
	})
	return b
}

func geminiCompletionToChat(reply geminiReply, model string, usage pricing.Usage) (map[string]any, error) {
	raw, _ := json.Marshal(reply)
	outBytes, _, err := translateResponseViaIR(ProtocolGemini, ProtocolChat, raw, model, nil)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(outBytes, &out); err != nil {
		return nil, err
	}
	if len(usage) > 0 && out["usage"] == nil {
		out["usage"] = pricingUsageToChatUsageMap(usage, nil)
	}
	return out, nil
}

func geminiCompletionToMessages(reply geminiReply, model string, usage pricing.Usage) (map[string]any, error) {
	raw, _ := json.Marshal(reply)
	outBytes, _, err := translateResponseViaIR(ProtocolGemini, ProtocolMessages, raw, model, nil)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(outBytes, &out); err != nil {
		return nil, err
	}
	if len(usage) > 0 && len(reply.UsageMetadata.toUsage()) == 0 {
		out["usage"] = messageUsage(usage)
	}
	return out, nil
}

func geminiCompletionToResponses(reply geminiReply, model string, usage pricing.Usage, thoughts *float64) (map[string]any, error) {
	raw, _ := json.Marshal(reply)
	outBytes, _, err := translateResponseViaIR(ProtocolGemini, ProtocolResponses, raw, model, nil)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	if err := json.Unmarshal(outBytes, &out); err != nil {
		return nil, err
	}
	if len(usage) > 0 && out["usage"] == nil {
		out["usage"] = pricingUsageToResponsesUsageMap(usage, thoughts)
	}
	return out, nil
}

// --- Streaming Compatibility Adapters ---

func streamChatMessages(r io.Reader, w http.ResponseWriter, model string, includeUsage bool) (pricing.Usage, int, error) {
	msgCodec, _ := LookupProtocolCodec(ProtocolMessages)
	chatCodec, _ := LookupProtocolCodec(ProtocolChat)
	state := &IRCodecState{
		OriginProtocol: ProtocolChat,
		TargetProtocol: ProtocolMessages,
		PublicModel:    model,
		Stream:         true,
		IncludeUsage:   includeUsage,
	}
	headerCommitted := false
	enc := chatCodec.NewStreamEncoder(w, state)
	usage, err := msgCodec.DecodeStream(context.Background(), r, state, func(ev CanonicalStreamEvent) error {
		if ev.Kind == StreamEventKeepAlive {
			return nil
		}
		if !headerCommitted {
			headerCommitted = true
			w.Header().Set("Content-Type", "text/event-stream")
			w.Header().Set("Cache-Control", "no-cache")
		}
		return enc.WriteEvent(ev)
	})
	if cErr := enc.Close(err); err == nil && cErr != nil {
		err = cErr
	}
	return usage, http.StatusOK, err
}

// syncPushPipe 将 Write(p) 推入的字节与后台 DecodeStream 协程逐帧同步，保证单次 Write 返回时所有完整帧均已写出到目标 ResponseWriter。
type syncPushPipe struct {
	mu      sync.Mutex
	cond    *sync.Cond
	pending bytes.Buffer
	idle    bool
	closed  bool
	readErr error
	doneCh  chan struct{}
}

func newSyncPushPipe() *syncPushPipe {
	p := &syncPushPipe{doneCh: make(chan struct{})}
	p.cond = sync.NewCond(&p.mu)
	return p
}

func (p *syncPushPipe) Read(dst []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for p.pending.Len() == 0 && !p.closed && p.readErr == nil {
		p.idle = true
		p.cond.Broadcast()
		p.cond.Wait()
	}
	p.idle = false
	if p.pending.Len() > 0 {
		n, err := p.pending.Read(dst)
		p.cond.Broadcast()
		return n, err
	}
	if p.readErr != nil {
		return 0, p.readErr
	}
	return 0, io.EOF
}

func (p *syncPushPipe) pushAndDrain(data []byte) {
	p.mu.Lock()
	p.idle = false
	p.pending.Write(data)
	p.cond.Broadcast()
	for (p.pending.Len() > 0 || !p.idle) && !p.closed {
		p.cond.Wait()
	}
	p.mu.Unlock()
}

func (p *syncPushPipe) closeWithError(err error) {
	p.mu.Lock()
	p.closed = true
	if err != nil && p.readErr == nil {
		p.readErr = err
	}
	p.cond.Broadcast()
	p.mu.Unlock()
}

// SSETranslator 是基于 Canonical IR 的流式写入器（Chat SSE -> Anthropic Messages SSE）。
type SSETranslator struct {
	w             http.ResponseWriter
	model         string
	status        int
	errBody       bytes.Buffer
	lineBuf       bytes.Buffer
	pipe          *syncPushPipe
	startedDecode bool
	sawDoneFrame  bool
	sawFinish     bool
	decodeErr     error
}

func NewSSETranslator(w http.ResponseWriter, model string) *SSETranslator {
	return &SSETranslator{w: w, model: model, status: http.StatusOK}
}

func (t *SSETranslator) Header() http.Header  { return t.w.Header() }
func (t *SSETranslator) WriteHeader(code int) { t.status = code }
func (t *SSETranslator) Flush() {
	if f, ok := t.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (t *SSETranslator) ensurePipeline() {
	if t.startedDecode {
		return
	}
	t.startedDecode = true
	t.pipe = newSyncPushPipe()
	chatCodec, _ := LookupProtocolCodec(ProtocolChat)
	msgCodec, _ := LookupProtocolCodec(ProtocolMessages)
	state := &IRCodecState{
		OriginProtocol: ProtocolMessages,
		TargetProtocol: ProtocolChat,
		PublicModel:    t.model,
		Stream:         true,
	}
	headerSent := false
	enc := msgCodec.NewStreamEncoder(t.w, state)
	go func() {
		defer close(t.pipe.doneCh)
		_, err := chatCodec.DecodeStream(context.Background(), t.pipe, state, func(ev CanonicalStreamEvent) error {
			if ev.Kind == StreamEventKeepAlive {
				return nil
			}
			if !headerSent {
				headerSent = true
				t.w.Header().Set("Content-Type", "text/event-stream")
				t.w.Header().Set("Cache-Control", "no-cache")
				t.w.WriteHeader(http.StatusOK)
			}
			return enc.WriteEvent(ev)
		})
		if cErr := enc.Close(err); err == nil && cErr != nil {
			err = cErr
		}
		t.decodeErr = err
		t.pipe.closeWithError(err)
	}()
}

func (t *SSETranslator) Write(p []byte) (int, error) {
	if t.status >= 300 {
		return t.errBody.Write(p)
	}
	if t.decodeErr != nil {
		return 0, t.decodeErr
	}
	t.lineBuf.Write(p)
	for {
		end := findSSEFrameEnd(t.lineBuf.Bytes())
		if end == 0 {
			break
		}
		frame := slices.Clone(t.lineBuf.Bytes()[:end])
		rem := slices.Clone(t.lineBuf.Bytes()[end:])
		t.lineBuf.Reset()
		t.lineBuf.Write(rem)

		if bytes.Contains(frame, []byte("[DONE]")) {
			t.sawDoneFrame = true
		}
		if bytes.Contains(frame, []byte(`"finish_reason":"`)) {
			t.sawFinish = true
		}
		t.ensurePipeline()
		t.pipe.pushAndDrain(frame)
		if t.decodeErr != nil {
			return 0, t.decodeErr
		}
	}
	return len(p), nil
}

func (t *SSETranslator) Finish(relayErr error) error {
	if t.status >= 300 {
		t.w.Header().Set("Content-Type", "application/json")
		t.w.WriteHeader(t.status)
		if _, err := t.w.Write(t.errBody.Bytes()); err != nil {
			return err
		}
		return relayErr
	}
	if relayErr == nil && t.sawFinish && !t.sawDoneFrame && t.startedDecode && t.decodeErr == nil {
		t.pipe.pushAndDrain([]byte("data: [DONE]\n\n"))
	}
	if t.startedDecode {
		t.pipe.closeWithError(relayErr)
		<-t.pipe.doneCh
		if relayErr != nil {
			return relayErr
		}
		return t.decodeErr
	}
	if relayErr != nil {
		t.w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(t.w, anthropicStreamError)
		t.Flush()
		return relayErr
	}
	return errors.New("missing upstream finish reason")
}

// MessagesToResponsesStream 是基于 Canonical IR 的流式适配器（Anthropic Messages SSE -> OpenAI Responses SSE）。
type MessagesToResponsesStream struct {
	w         http.ResponseWriter
	model     string
	custom    map[string]bool
	nsCodec   *NamespaceToolCodec
	status    int
	errBody   bytes.Buffer
	lineBuf   bytes.Buffer
	pipe      *syncPushPipe
	started   bool
	latestUse pricing.Usage
	streamErr error
}

func NewMessagesToResponsesStream(w http.ResponseWriter, model string, customTools map[string]bool) *MessagesToResponsesStream {
	return &MessagesToResponsesStream{
		w:      w,
		model:  model,
		custom: customTools,
		status: http.StatusOK,
	}
}

func (s *MessagesToResponsesStream) Header() http.Header                     { return s.w.Header() }
func (s *MessagesToResponsesStream) WriteHeader(code int)                    { s.status = code }
func (s *MessagesToResponsesStream) SetNamespaceCodec(c *NamespaceToolCodec) { s.nsCodec = c }
func (s *MessagesToResponsesStream) Usage() pricing.Usage                    { return s.latestUse }
func (s *MessagesToResponsesStream) Flush() {
	if f, ok := s.w.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *MessagesToResponsesStream) buildState() *IRCodecState {
	return &IRCodecState{
		OriginProtocol: ProtocolResponses,
		TargetProtocol: ProtocolMessages,
		PublicModel:    s.model,
		Stream:         true,
		CustomTools:    s.custom,
		Namespaces:     s.nsCodec,
	}
}

func (s *MessagesToResponsesStream) Consume(r io.Reader) (pricing.Usage, error) {
	msgCodec, _ := LookupProtocolCodec(ProtocolMessages)
	respCodec, _ := LookupProtocolCodec(ProtocolResponses)
	state := s.buildState()
	headerSent := false
	enc := respCodec.NewStreamEncoder(s.w, state)
	u, err := msgCodec.DecodeStream(context.Background(), r, state, func(ev CanonicalStreamEvent) error {
		if ev.Usage != nil {
			s.latestUse = ev.Usage
		}
		if ev.Kind == StreamEventKeepAlive {
			return nil
		}
		if !headerSent {
			headerSent = true
			s.w.Header().Set("Content-Type", "text/event-stream")
			s.w.Header().Set("Cache-Control", "no-cache")
			s.w.WriteHeader(http.StatusOK)
		}
		return enc.WriteEvent(ev)
	})
	if len(u) > 0 {
		s.latestUse = u
	}
	if cErr := enc.Close(err); err == nil && cErr != nil {
		err = cErr
	}
	return s.latestUse, err
}

func (s *MessagesToResponsesStream) ensurePipe() {
	if s.started {
		return
	}
	s.started = true
	s.pipe = newSyncPushPipe()
	go func() {
		defer close(s.pipe.doneCh)
		_, err := s.Consume(s.pipe)
		s.streamErr = err
		s.pipe.closeWithError(err)
	}()
}

func (s *MessagesToResponsesStream) Write(p []byte) (int, error) {
	if s.status >= 300 {
		return s.errBody.Write(p)
	}
	if s.streamErr != nil {
		return 0, s.streamErr
	}
	if s.lineBuf.Len()+len(p) > maxMessagesSSEFrameBytes {
		s.streamErr = errors.New("Anthropic Messages SSE line exceeds maximum size")
		return 0, s.streamErr
	}
	s.lineBuf.Write(p)
	for {
		end := findSSEFrameEnd(s.lineBuf.Bytes())
		if end == 0 {
			break
		}
		frame := slices.Clone(s.lineBuf.Bytes()[:end])
		rem := slices.Clone(s.lineBuf.Bytes()[end:])
		s.lineBuf.Reset()
		s.lineBuf.Write(rem)

		s.ensurePipe()
		s.pipe.pushAndDrain(frame)
		if s.streamErr != nil {
			return 0, s.streamErr
		}
	}
	return len(p), nil
}

func (s *MessagesToResponsesStream) Finish(relayErr error) error {
	if s.status >= 300 {
		s.w.Header().Set("Content-Type", "application/json")
		s.w.WriteHeader(s.status)
		_, err := s.w.Write(s.errBody.Bytes())
		if err != nil {
			return err
		}
		return relayErr
	}
	if s.started {
		s.pipe.closeWithError(relayErr)
		<-s.pipe.doneCh
		if relayErr != nil {
			return relayErr
		}
		return s.streamErr
	}
	return relayErr
}

// --- Cross-Protocol Proxy Compatibility Entrypoints ---

func executePreTranslatedViaIR(
	ctx context.Context,
	m *manifest.Manifest,
	upProto, clientProto Protocol,
	upstreamModel, askedModel string,
	stream, includeUsage bool,
	preBody map[string]any,
	originalReq map[string]any,
	headers http.Header,
	w http.ResponseWriter,
) (pricing.Usage, int, error) {
	cp := *m
	cp.Upstream.Protocol = string(upProto)

	state := &IRCodecState{
		OriginProtocol:      clientProto,
		TargetProtocol:      upProto,
		TargetVendor:        resolveCanonicalSealFamily(&cp, upProto, ""),
		PublicModel:         askedModel,
		UpstreamModel:       upstreamModel,
		Stream:              stream,
		IncludeUsage:        includeUsage,
		OmitFailureResponse: true,
	}
	if originalReq != nil {
		if ir, err := DecodeCanonicalRequest(clientProto, originalReq, headers, IRDecodeOptions{}); err == nil {
			if upCodec, ok := LookupProtocolCodec(upProto); ok {
				if plan, pErr := upCodec.EncodeRequest(ir, IREncodeOptions{UpstreamModel: upstreamModel, FallbackMaxTokens: 1024}); pErr == nil && plan.State != nil {
					state.CustomTools = plan.State.CustomTools
					state.Namespaces = plan.State.Namespaces
					state.ToolIDs = plan.State.ToolIDs
				}
			}
		}
	}

	irShell := &CanonicalRequest{
		OriginProtocol:     clientProto,
		PublicModel:        askedModel,
		Stream:             stream,
		IncludeStreamUsage: includeUsage,
	}
	plan := &IREncodedPlan{
		Body:    DeepCopyBody(preBody),
		Headers: headers,
		State:   state,
	}
	if !supplierRulesApplied(ctx) && upProto != ProtocolGemini {
		rwWarns, rwErr := ApplySupplierRequestRules(&cp, string(upProto), upstreamModel, plan.Body)
		if rwErr != nil {
			return nil, http.StatusBadRequest, fmt.Errorf("%w: %w", ErrRequestTranslation, rwErr)
		}
		AddSupplierWarnings(w.Header(), rwWarns...)
	}
	return ExecuteCanonical(WithSupplierRulesApplied(ctx), &cp, irShell, clientProto, IRExecuteOptions{
		UpstreamModel:       upstreamModel,
		PublicModelOverride: askedModel,
		OmitFailureResponse: true,
		PreEncodedPlan:      plan,
	}, w)
}

func ProxyChatViaMessages(ctx context.Context, m *manifest.Manifest, request, body map[string]any, w http.ResponseWriter) (pricing.Usage, int, error) {
	asked, _ := body["model"].(string)
	stream, _ := body["stream"].(bool)
	so, _ := body["stream_options"].(map[string]any)
	incUsage, _ := so["include_usage"].(bool)
	upModel, _ := request["model"].(string)
	return executePreTranslatedViaIR(ctx, m, ProtocolMessages, ProtocolChat, upModel, asked, stream, incUsage, request, body, nil, w)
}

func ProxyChatViaResponses(ctx context.Context, m *manifest.Manifest, upstreamModel string, original map[string]any, headers http.Header, w http.ResponseWriter) (pricing.Usage, int, error) {
	ir, err := DecodeCanonicalRequest(ProtocolChat, original, headers, IRDecodeOptions{})
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	asked, _ := original["model"].(string)
	cp := *m
	cp.Upstream.Protocol = string(ProtocolResponses)
	return ExecuteCanonical(ctx, &cp, ir, ProtocolChat, IRExecuteOptions{
		UpstreamModel:       upstreamModel,
		PublicModelOverride: asked,
		OmitFailureResponse: true,
	}, w)
}

func ProxyChatViaGemini(ctx context.Context, m *manifest.Manifest, upstream string, geminiBody, original map[string]any, w http.ResponseWriter) (pricing.Usage, int, error) {
	asked, _ := original["model"].(string)
	stream, _ := original["stream"].(bool)
	so, _ := original["stream_options"].(map[string]any)
	incUsage, _ := so["include_usage"].(bool)
	return executePreTranslatedViaIR(ctx, m, ProtocolGemini, ProtocolChat, upstream, asked, stream, incUsage, geminiBody, original, nil, w)
}

func ProxyResponsesViaChat(ctx context.Context, m *manifest.Manifest, upstream string, chat, original map[string]any, w http.ResponseWriter) (pricing.Usage, int, error) {
	asked, _ := original["model"].(string)
	stream, _ := chat["stream"].(bool)
	return executePreTranslatedViaIR(ctx, m, ProtocolChat, ProtocolResponses, upstream, asked, stream, true, chat, original, nil, w)
}

func ProxyResponsesViaMessages(ctx context.Context, m *manifest.Manifest, upstreamModel string, original map[string]any, opts ResponsesToMessagesOptions, headers http.Header, w http.ResponseWriter) (pricing.Usage, int, error) {
	ir, err := DecodeCanonicalRequest(ProtocolResponses, original, headers, IRDecodeOptions{})
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	asked, _ := original["model"].(string)
	cp := *m
	cp.Upstream.Protocol = string(ProtocolMessages)
	plan, supWarns, prepErr := PrepareCanonicalPlan(ctx, &cp, ir, IRExecuteOptions{
		UpstreamModel:        upstreamModel,
		UpstreamVendor:       opts.UpstreamVendor,
		PublicModelOverride:  asked,
		FallbackMaxTokens:    opts.FallbackMaxTokens,
		AutoCacheBreakpoints: opts.AutoCacheBreakpoints,
		OmitFailureResponse:  true,
	})
	if prepErr != nil {
		return nil, http.StatusBadRequest, prepErr
	}
	if opts.Warnings != nil {
		*opts.Warnings = append(*opts.Warnings, plan.Warnings...)
	}
	if len(supWarns) > 0 {
		AddSupplierWarnings(w.Header(), supWarns...)
	}
	return ExecuteCanonical(WithSupplierRulesApplied(ctx), &cp, ir, ProtocolResponses, IRExecuteOptions{
		UpstreamModel:       upstreamModel,
		UpstreamVendor:      opts.UpstreamVendor,
		PublicModelOverride: asked,
		OmitFailureResponse: true,
		PreEncodedPlan:      plan,
	}, w)
}

func ProxyResponsesViaGemini(ctx context.Context, m *manifest.Manifest, upstream string, geminiBody, original map[string]any, w http.ResponseWriter) (pricing.Usage, int, error) {
	asked, _ := original["model"].(string)
	stream, _ := original["stream"].(bool)
	return executePreTranslatedViaIR(ctx, m, ProtocolGemini, ProtocolResponses, upstream, asked, stream, true, geminiBody, original, nil, w)
}

func ProxyMessagesViaResponses(ctx context.Context, m *manifest.Manifest, upstreamModel string, original map[string]any, headers http.Header, w http.ResponseWriter) (pricing.Usage, int, error) {
	ir, err := DecodeCanonicalRequest(ProtocolMessages, original, headers, IRDecodeOptions{})
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	asked, _ := original["model"].(string)
	cp := *m
	cp.Upstream.Protocol = string(ProtocolResponses)
	return ExecuteCanonical(ctx, &cp, ir, ProtocolMessages, IRExecuteOptions{
		UpstreamModel:       upstreamModel,
		PublicModelOverride: asked,
		OmitFailureResponse: true,
	}, w)
}

func ProxyMessagesViaGemini(ctx context.Context, m *manifest.Manifest, upstream string, geminiBody, original map[string]any, w http.ResponseWriter) (pricing.Usage, int, error) {
	asked, _ := original["model"].(string)
	stream, _ := original["stream"].(bool)
	return executePreTranslatedViaIR(ctx, m, ProtocolGemini, ProtocolMessages, upstream, asked, stream, true, geminiBody, original, nil, w)
}

func ProxyGeminiViaChat(ctx context.Context, m *manifest.Manifest, upstream string, chatBody map[string]any, asked string, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	return executePreTranslatedViaIR(ctx, m, ProtocolChat, ProtocolGemini, upstream, asked, stream, true, chatBody, nil, nil, w)
}

func ProxyGeminiViaMessages(ctx context.Context, m *manifest.Manifest, upstream string, messagesBody map[string]any, asked string, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	return executePreTranslatedViaIR(ctx, m, ProtocolMessages, ProtocolGemini, upstream, asked, stream, true, messagesBody, nil, nil, w)
}

func ProxyGeminiViaResponses(ctx context.Context, m *manifest.Manifest, upstream string, responsesBody map[string]any, asked string, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	return executePreTranslatedViaIR(ctx, m, ProtocolResponses, ProtocolGemini, upstream, asked, stream, true, responsesBody, nil, nil, w)
}
