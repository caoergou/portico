package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/caoergou/portico/internal/manifest"
	"github.com/caoergou/portico/internal/pricing"
)

// IRExecuteOptions 汇总一次候选上游出站调用所需的编码与协商配置。
type IRExecuteOptions struct {
	UpstreamModel           string
	UpstreamVendor          string
	PublicModelOverride     string
	AllowedParams           []string
	VendorOnlyParams        []string
	FallbackMaxTokens       int
	AutoCacheBreakpoints    *bool
	OmitFailureResponse     bool
	RestoreReasoningHistory bool
	NegotiateSpec           *NegotiationSpec
	PreEncodedPlan          *IREncodedPlan
}

// PrepareCanonicalPlan 针对特定候选部署（m, opts）完成：
//  1. portico:rs1: 推理信封按（供应商族，模型，作用域）解封或剥离；
//  2. 目标协议对称编码（含跨协议不兼容特性显式拒绝）；
//  3. 第 4 层参数协商（协议、托管商、模型卡片禁用参数与跨供应商参数剥离）；
//  4. 供应商 RewriteRequest 与 ReasoningHistory 规则（含自动关闭当前轮思考或返回 ErrThinkingToolHistory）。
func PrepareCanonicalPlan(ctx context.Context, m *manifest.Manifest, ir *CanonicalRequest, opts IRExecuteOptions) (*IREncodedPlan, []string, error) {
	if ir == nil {
		return nil, nil, NewTranslationError("nil canonical request")
	}
	upProto := ProtocolChat
	if m != nil {
		upProto = NormalizeProtocol(m.Upstream.Protocol)
	}
	isMock := upProto == ProtocolMock
	if isMock {
		upProto = ProtocolChat
	}

	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}

	beh := ManifestBehavior(m)
	restoreReasoning := opts.RestoreReasoningHistory || (upProto == ProtocolChat && beh != nil && beh.ReasoningHistory != nil)
	sealFam := resolveCanonicalSealFamily(m, upProto, opts.UpstreamVendor)
	scope := ReasoningScopeFromContext(ctx)

	work := ir
	var compatWarnings []string
	if irHasAnyReasoningCarrier(ir) {
		normIR, _, rWarns := NormalizeIRReasoningWithScope(ir, sealFam, targetModel, scope)
		work = normIR
		for _, rw := range rWarns {
			compatWarnings = appendUniqueWarning(compatWarnings, rw)
		}
	}

	upCodec, ok := LookupProtocolCodec(upProto)
	if !ok {
		return nil, nil, NewTranslationError("unsupported upstream protocol " + string(upProto))
	}

	plan, err := upCodec.EncodeRequest(work, IREncodeOptions{
		UpstreamModel:           targetModel,
		UpstreamVendor:          firstNonEmpty(opts.UpstreamVendor, sealFam),
		AllowedParams:           opts.AllowedParams,
		VendorOnlyParams:        opts.VendorOnlyParams,
		FallbackMaxTokens:       opts.FallbackMaxTokens,
		AutoCacheBreakpoints:    opts.AutoCacheBreakpoints,
		ReasoningScope:          scope,
		OmitFailureResponse:     opts.OmitFailureResponse,
		RestoreReasoningHistory: restoreReasoning,
	})
	if err != nil {
		return nil, nil, err
	}
	for _, pw := range plan.Warnings {
		compatWarnings = appendUniqueWarning(compatWarnings, pw)
	}

	if opts.NegotiateSpec != nil {
		spec := *opts.NegotiateSpec
		if spec.TargetProtocol == "" {
			spec.TargetProtocol = string(upProto)
		}
		if spec.OriginVendor == "" {
			spec.OriginVendor = ir.Ext.OriginVendor
		}
		for _, nw := range NegotiateOutbound(plan.Body, spec) {
			compatWarnings = appendUniqueWarning(compatWarnings, nw)
		}
	}

	var supplierWarnings []string
	if !isMock && m != nil {
		if !supplierRulesApplied(ctx) {
			rwWarns, rwErr := ApplySupplierRequestRules(m, string(upProto), targetModel, plan.Body)
			if rwErr != nil {
				return nil, nil, fmt.Errorf("%w: %w", ErrRequestTranslation, rwErr)
			}
			supplierWarnings = append(supplierWarnings, rwWarns...)
		}
		if upProto == ProtocolChat {
			rhWarns, rhErr := CheckChatReasoningHistory(m, "openai-chat", targetModel, plan.Body)
			if rhErr != nil {
				return nil, nil, rhErr
			}
			if len(rhWarns) > 0 {
				filtered := supplierWarnings[:0]
				for _, sw := range supplierWarnings {
					if !strings.Contains(sw, "thinking.type=enabled") {
						filtered = append(filtered, sw)
					}
				}
				supplierWarnings = filtered
				for _, rhw := range rhWarns {
					supplierWarnings = appendUniqueWarning(supplierWarnings, rhw)
				}
			}
		}
	}

	plan.Warnings = compatWarnings
	if plan.State != nil {
		plan.State.TargetVendor = sealFam
		plan.State.OmitFailureResponse = opts.OmitFailureResponse
		if opts.PublicModelOverride != "" {
			plan.State.PublicModel = opts.PublicModelOverride
		} else if ir.OriginProtocol == upProto {
			// 同协议直通默认保持上游原始响应中的 model 字段；对外模型名隐藏由外层 ResponseModelWriter 统一负责。
			plan.State.PublicModel = ""
		}
	}
	return plan, supplierWarnings, nil
}

func resolveCanonicalSealFamily(m *manifest.Manifest, upProto Protocol, vendorHint string) string {
	switch upProto {
	case ProtocolMessages:
		return "anthropic"
	case ProtocolGemini:
		return "gemini"
	case ProtocolResponses:
		return "openai"
	default:
		if m != nil {
			return ManifestSupplierFamily(m)
		}
		if vendorHint != "" {
			return vendorHint
		}
		return "openai"
	}
}

func irHasAnyReasoningCarrier(ir *CanonicalRequest) bool {
	if ir == nil {
		return false
	}
	hasEnvelope := func(p IRPart) bool {
		return IsReasoningEnvelope(p.ThoughtSignature) || (p.Kind == PartReasoning && IsReasoningEnvelope(p.SealedOrRawData))
	}
	if slices.ContainsFunc(ir.System, hasEnvelope) {
		return true
	}
	for _, turn := range ir.Turns {
		if slices.ContainsFunc(turn.Parts, hasEnvelope) {
			return true
		}
	}
	return false
}

// ExecuteCanonical 通过 Canonical IR 中心辐射架构执行任意（客户端协议 × 上游协议）生成调用，
// 统一经过 channelRequest（DoChannelRequest）出站收口点完成鉴权、代理解析、SSRF 防护、用量提取与响应编码。
func ExecuteCanonical(ctx context.Context, m *manifest.Manifest, ir *CanonicalRequest, clientProto Protocol, opts IRExecuteOptions, w http.ResponseWriter) (pricing.Usage, int, error) {
	if ir == nil || m == nil {
		return nil, http.StatusBadRequest, NewTranslationError("missing canonical request or manifest")
	}
	normClient := NormalizeProtocol(string(clientProto))
	clientCodec, ok := LookupProtocolCodec(normClient)
	if !ok {
		return nil, http.StatusBadRequest, NewTranslationError("unsupported client protocol " + string(clientProto))
	}

	rawUpProto := NormalizeProtocol(m.Upstream.Protocol)
	if rawUpProto == ProtocolMock {
		return executeCanonicalMock(ctx, m, ir, normClient, clientCodec, opts, w)
	}

	upCodec, ok := LookupProtocolCodec(rawUpProto)
	if !ok {
		return nil, http.StatusBadRequest, NewTranslationError("unsupported upstream protocol " + m.Upstream.Protocol)
	}

	plan := opts.PreEncodedPlan
	var supplierWarns []string
	if plan == nil {
		var err error
		plan, supplierWarns, err = PrepareCanonicalPlan(ctx, m, ir, opts)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
	} else if plan.State != nil {
		plan.State.OmitFailureResponse = opts.OmitFailureResponse
		if opts.PublicModelOverride != "" {
			plan.State.PublicModel = opts.PublicModelOverride
		} else if normClient == rawUpProto {
			plan.State.PublicModel = ""
		}
	}

	if len(plan.Warnings) > 0 {
		mergeHeaderWarningTokens(w.Header(), plan.Warnings...)
	}
	if len(supplierWarns) > 0 {
		AddSupplierWarnings(w.Header(), supplierWarns...)
	}

	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}
	outBody := DeepCopyBody(plan.Body)
	req, err := buildCanonicalUpstreamRequest(ctx, m, rawUpProto, targetModel, ir.Stream, outBody, plan.Headers)
	if err != nil {
		return nil, 0, err
	}

	httpResp, err := channelRequest(m, req)
	if err != nil {
		return nil, 0, err
	}
	defer httpResp.Body.Close()
	captureRequestID(w.Header(), httpResp.Header)

	if httpResp.StatusCode >= 300 || (ir.Stream && prepareStreamBody(httpResp)) {
		if rawUpProto == ProtocolResponses && !opts.OmitFailureResponse {
			w.Header().Set("Content-Type", "application/json")
		}
		return handleUpstreamHTTPFailure(rawUpProto, httpResp, w, opts.OmitFailureResponse)
	}

	if ir.Stream {
		return executeCanonicalStream(ctx, m, rawUpProto, normClient, targetModel, upCodec, clientCodec, plan.State, httpResp, opts.OmitFailureResponse, w)
	}
	return executeCanonicalNonStream(ctx, m, rawUpProto, normClient, targetModel, upCodec, clientCodec, plan.State, httpResp, opts.OmitFailureResponse, w)
}

func buildCanonicalUpstreamRequest(ctx context.Context, m *manifest.Manifest, upProto Protocol, targetModel string, stream bool, outBody map[string]any, planHeaders http.Header) (*http.Request, error) {
	switch upProto {
	case ProtocolChat:
		outBody["model"] = targetModel
		if stream {
			so, _ := outBody["stream_options"].(map[string]any)
			so = maps.Clone(so)
			if so == nil {
				so = map[string]any{}
			}
			so["include_usage"] = true
			outBody["stream_options"] = so
		}
		b, err := json.Marshal(outBody)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.Upstream.URL, "/")+"/chat/completions", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		setOpenAIUpstreamAuth(req, m)
		return req, nil

	case ProtocolResponses:
		outBody["model"] = targetModel
		if _, hasStore := outBody["store"]; !hasStore {
			outBody["store"] = false
		}
		b, err := CanonicalMarshal(outBody)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.Upstream.URL, "/")+"/responses", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if stream {
			req.Header.Set("Accept", "text/event-stream")
		} else {
			req.Header.Set("Accept", "application/json")
		}
		if planHeaders != nil {
			if beta := planHeaders.Get("OpenAI-Beta"); beta != "" {
				req.Header.Set("OpenAI-Beta", beta)
			}
		}
		setOpenAIUpstreamAuth(req, m)
		return req, nil

	case ProtocolMessages:
		outBody["model"] = targetModel
		b, err := CanonicalMarshal(outBody)
		if err != nil {
			return nil, err
		}
		base := strings.TrimSuffix(strings.TrimRight(m.Upstream.URL, "/"), "/v1")
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/messages", bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if key := m.Secret("api_key"); key != "" {
			req.Header.Set("x-api-key", key)
		}
		ver := "2023-06-01"
		var beta string
		if planHeaders != nil {
			if pv := planHeaders.Get("anthropic-version"); pv != "" {
				ver = pv
			}
			beta = planHeaders.Get("anthropic-beta")
		}
		req.Header.Set("anthropic-version", ver)
		if beta != "" {
			req.Header.Set("anthropic-beta", beta)
		}
		return req, nil

	case ProtocolGemini:
		delete(outBody, "model")
		b, err := CanonicalMarshal(outBody)
		if err != nil {
			return nil, err
		}
		action, accept := "generateContent", "application/json"
		if stream {
			action, accept = "streamGenerateContent?alt=sse", "text/event-stream"
		}
		return newGeminiRequest(ctx, m, targetModel, action, accept, b)

	default:
		return nil, NewTranslationError("unsupported upstream protocol " + string(upProto))
	}
}

func handleUpstreamHTTPFailure(upProto Protocol, httpResp *http.Response, w http.ResponseWriter, omitFailureResponse bool) (pricing.Usage, int, error) {
	switch upProto {
	case ProtocolChat:
		return providerFailure(httpResp, w, omitFailureResponse, (*openAIUsage).toUsage)
	case ProtocolResponses:
		return providerFailure(httpResp, w, omitFailureResponse, (*responsesUsage).quantities)
	case ProtocolMessages:
		return providerFailure(httpResp, w, omitFailureResponse, (*anthropicUsage).toUsage)
	case ProtocolGemini:
		return providerFailureField(httpResp, w, omitFailureResponse, "usageMetadata", (*geminiUsage).toUsage)
	default:
		return providerFailure(httpResp, w, omitFailureResponse, (*openAIUsage).toUsage)
	}
}

func executeCanonicalNonStream(
	ctx context.Context,
	m *manifest.Manifest,
	upProto, clientProto Protocol,
	targetModel string,
	upCodec, clientCodec ProtocolCodec,
	state *IRCodecState,
	httpResp *http.Response,
	omitFailureResponse bool,
	w http.ResponseWriter,
) (pricing.Usage, int, error) {
	raw, err := readCompletion(httpResp.Body)
	if err != nil {
		return nil, httpResp.StatusCode, err
	}
	normRaw, embStatus, embErr := ApplySupplierStatus200Hooks(m, string(upProto), targetModel, raw)
	if embErr != nil {
		writeEmbeddedStatusError(w, embStatus, omitFailureResponse)
		return nil, embStatus, embErr
	}
	raw = normRaw

	canonResp, decErr := upCodec.DecodeResponse(ctx, raw, state)
	if decErr != nil {
		return extractFallbackUsageOnDecodeError(upProto, raw), httpResp.StatusCode, decErr
	}

	outBytes, encErr := clientCodec.EncodeResponse(canonResp, state)
	if encErr != nil {
		return canonResp.Usage, httpResp.StatusCode, encErr
	}

	ct := "application/json"
	if upProto == clientProto {
		if upCT := httpResp.Header.Get("Content-Type"); upCT != "" {
			ct = upCT
		}
	}
	w.Header().Set("Content-Type", ct)
	forwardRetryAfter(w.Header(), httpResp.Header)
	w.WriteHeader(httpResp.StatusCode)
	_, writeErr := w.Write(outBytes)

	// 原生同协议 Responses -> Responses：incomplete / failed / cancelled 在回写响应对象的同时向账本报告未完成错误。
	if upProto == ProtocolResponses && clientProto == ProtocolResponses {
		if canonResp.StopReason == StopFailed || canonResp.StopReason == StopCancelled ||
			canonResp.StopReason == StopIncomplete ||
			((canonResp.StopReason == StopMaxTokens || canonResp.StopReason == StopContentFilter) && canonResp.IncompleteReason != "") {
			if writeErr != nil {
				return canonResp.Usage, httpResp.StatusCode, writeErr
			}
			return canonResp.Usage, httpResp.StatusCode, errors.New("provider did not complete the Responses request")
		}
	}
	return canonResp.Usage, httpResp.StatusCode, writeErr
}

func executeCanonicalStream(
	ctx context.Context,
	m *manifest.Manifest,
	upProto, clientProto Protocol,
	targetModel string,
	upCodec, clientCodec ProtocolCodec,
	state *IRCodecState,
	httpResp *http.Response,
	omitFailureResponse bool,
	w http.ResponseWriter,
) (pricing.Usage, int, error) {
	streamBody := io.Reader(httpResp.Body)
	if ManifestBehavior(m) != nil && ManifestBehavior(m).NormalizeStreamFrame != nil {
		streamBody = newSupplierStreamHookReader(httpResp.Body, m, string(upProto), targetModel)
	}

	// 同协议 Gemini 流在看到首帧业务数据前延迟提交 200 头；其他流按协议约定写入 SSE 响应头。
	headerCommitted := false
	commitSSEHeaders := func() {
		if headerCommitted {
			return
		}
		headerCommitted = true
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		forwardRetryAfter(w.Header(), httpResp.Header)
		w.WriteHeader(httpResp.StatusCode)
	}
	if upProto == clientProto && upProto != ProtocolGemini {
		commitSSEHeaders()
	}

	enc := clientCodec.NewStreamEncoder(w, state)
	usage, streamErr := upCodec.DecodeStream(ctx, streamBody, state, func(ev CanonicalStreamEvent) error {
		if !headerCommitted {
			if upProto == ProtocolGemini && clientProto == ProtocolGemini && ev.Kind == StreamEventKeepAlive {
				return nil
			}
			// 跨协议流：仅在真正产出客户端可见事件（或错误）时提交响应头，以便首字节前的上游错误保持可判定。
			if ev.Kind == StreamEventKeepAlive {
				return nil
			}
			commitSSEHeaders()
		}
		return enc.WriteEvent(ev)
	})
	closeErr := enc.Close(streamErr)
	if streamErr == nil && closeErr != nil {
		streamErr = closeErr
	}
	_ = omitFailureResponse
	return usage, httpResp.StatusCode, streamErr
}

type supplierStreamHookReader struct {
	src           io.Reader
	m             *manifest.Manifest
	protocol      string
	upstreamModel string
	outBuf        bytes.Buffer
	rawBuf        bytes.Buffer
	eof           bool
	hookErr       error
}

func newSupplierStreamHookReader(src io.Reader, m *manifest.Manifest, protocol, upstreamModel string) io.Reader {
	return &supplierStreamHookReader{
		src:           src,
		m:             m,
		protocol:      protocol,
		upstreamModel: upstreamModel,
	}
}

func (r *supplierStreamHookReader) Read(p []byte) (int, error) {
	for r.outBuf.Len() == 0 {
		if r.hookErr != nil {
			return 0, r.hookErr
		}
		end := findSSEFrameEnd(r.rawBuf.Bytes())
		if end > 0 {
			frame := slices.Clone(r.rawBuf.Bytes()[:end])
			rem := slices.Clone(r.rawBuf.Bytes()[end:])
			r.rawBuf.Reset()
			r.rawBuf.Write(rem)

			var dataBuf bytes.Buffer
			for line := range bytes.SplitSeq(frame, []byte("\n")) {
				trimmed := bytes.TrimSuffix(line, []byte("\r"))
				if len(trimmed) > 0 {
					appendSSEData(&dataBuf, trimmed)
				}
			}
			data := bytes.TrimSpace(dataBuf.Bytes())
			if len(data) > 0 && !bytes.Equal(data, []byte("[DONE]")) {
				_, normFrame, err := ApplySupplierStreamFrameHooks(r.m, r.protocol, r.upstreamModel, data, frame)
				if err != nil {
					r.hookErr = err
					return 0, err
				}
				frame = normFrame
			}
			r.outBuf.Write(frame)
			break
		}
		if r.eof {
			if r.rawBuf.Len() > 0 {
				r.outBuf.Write(r.rawBuf.Bytes())
				r.rawBuf.Reset()
				break
			}
			return 0, io.EOF
		}
		var chunk [16 << 10]byte
		n, err := r.src.Read(chunk[:])
		if n > 0 {
			r.rawBuf.Write(chunk[:n])
		}
		if err == io.EOF {
			r.eof = true
		} else if err != nil {
			r.hookErr = err
		}
	}
	return r.outBuf.Read(p)
}

func extractFallbackUsageOnDecodeError(upProto Protocol, raw []byte) pricing.Usage {
	switch upProto {
	case ProtocolChat:
		return usageFrom(raw)
	case ProtocolResponses:
		var obj responseObject
		if json.Unmarshal(raw, &obj) == nil && obj.Usage != nil {
			return obj.Usage.quantities()
		}
	case ProtocolMessages:
		var msg struct {
			Usage *anthropicUsage `json:"usage"`
		}
		if json.Unmarshal(raw, &msg) == nil && msg.Usage != nil {
			return msg.Usage.toUsage()
		}
	case ProtocolGemini:
		var gem geminiResponse
		if json.Unmarshal(raw, &gem) == nil && gem.UsageMetadata != nil {
			return gem.UsageMetadata.toUsage()
		}
	}
	return nil
}

func mergeHeaderWarningTokens(hdr http.Header, warnings ...string) {
	if hdr == nil || len(warnings) == 0 {
		return
	}
	var merged []string
	if existing := strings.TrimSpace(hdr.Get("X-Portico-Compat-Warnings")); existing != "" {
		for _, tok := range strings.Split(existing, ",") {
			if t := strings.TrimSpace(tok); t != "" && !slices.Contains(merged, t) {
				merged = append(merged, t)
			}
		}
	}
	for _, w := range warnings {
		for _, tok := range strings.Split(w, ",") {
			if t := strings.TrimSpace(tok); t != "" && !slices.Contains(merged, t) {
				merged = append(merged, t)
			}
		}
	}
	if len(merged) > 0 {
		hdr.Set("X-Portico-Compat-Warnings", strings.Join(merged, ","))
	}
}

func executeCanonicalMock(
	ctx context.Context,
	m *manifest.Manifest,
	ir *CanonicalRequest,
	clientProto Protocol,
	clientCodec ProtocolCodec,
	opts IRExecuteOptions,
	w http.ResponseWriter,
) (pricing.Usage, int, error) {
	targetModel := opts.UpstreamModel
	if targetModel == "" {
		targetModel = ir.PublicModel
	}
	if clientProto == ProtocolGemini && ir.OriginProtocol == ProtocolGemini {
		plan, _, err := PrepareCanonicalPlan(ctx, m, ir, opts)
		if err != nil {
			return nil, http.StatusBadRequest, err
		}
		rawBody, _ := json.Marshal(plan.Body)
		if mockGeminiDown(m, rawBody, w, opts.OmitFailureResponse) {
			return nil, http.StatusServiceUnavailable, fmt.Errorf("upstream 503")
		}
		return mockGemini(targetModel, rawBody, ir.Stream, w)
	}

	chatCodec, _ := LookupProtocolCodec(ProtocolChat)
	plan, _, err := PrepareCanonicalPlan(ctx, m, ir, opts)
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if len(plan.Warnings) > 0 {
		mergeHeaderWarningTokens(w.Header(), plan.Warnings...)
	}

	if clientProto == ProtocolChat {
		return Proxy(ctx, m, targetModel, DeepCopyBody(plan.Body), w, opts.OmitFailureResponse)
	}

	rec := NewRecorder()
	u, status, err := Proxy(ctx, m, targetModel, DeepCopyBody(plan.Body), rec, true)
	if err != nil || status >= 300 {
		if !opts.OmitFailureResponse && rec.Body.Len() > 0 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write(rec.Body.Bytes())
		}
		return u, status, err
	}

	if plan.State != nil && opts.PublicModelOverride != "" {
		plan.State.PublicModel = opts.PublicModelOverride
	}
	if ir.Stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		enc := clientCodec.NewStreamEncoder(w, plan.State)
		streamUsage, sErr := chatCodec.DecodeStream(ctx, bytes.NewReader(rec.Body.Bytes()), plan.State, enc.WriteEvent)
		if cErr := enc.Close(sErr); sErr == nil && cErr != nil {
			sErr = cErr
		}
		if len(streamUsage) > 0 {
			u = streamUsage
		}
		return u, http.StatusOK, sErr
	}

	canonResp, dErr := chatCodec.DecodeResponse(ctx, rec.Body.Bytes(), plan.State)
	if dErr != nil {
		return u, http.StatusBadGateway, dErr
	}
	outBytes, eErr := clientCodec.EncodeResponse(canonResp, plan.State)
	if eErr != nil {
		return u, http.StatusBadGateway, eErr
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, wErr := w.Write(outBytes)
	return canonResp.Usage, http.StatusOK, wErr
}
