package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

const geminiStreamError = "data: {\"error\":{\"code\":502,\"message\":\"upstream stream interrupted\",\"status\":\"UNAVAILABLE\"}}\n\n"

type geminiUsage struct {
	PromptTokenCount        *float64 `json:"promptTokenCount"`
	CandidatesTokenCount    *float64 `json:"candidatesTokenCount"`
	CachedContentTokenCount *float64 `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      *float64 `json:"thoughtsTokenCount"`
	ToolUsePromptTokenCount *float64 `json:"toolUsePromptTokenCount"`
}

// mergeUsageField 按单调不减原则合并单个 token 计数字段（INV-04 / B1）。
// 若任一帧显式传入非法计数值，则保留非法标记，使对应维度在 toUsage 中保持未知（INV-03）。
func mergeUsageField(dst **float64, next *float64) {
	if next == nil {
		return
	}
	if !validCount(next) {
		*dst = next
		return
	}
	if *dst != nil && !validCount(*dst) {
		return
	}
	if *dst == nil || *next >= **dst {
		*dst = next
	}
}

// update 逐帧合并累计用量，后帧缺省字段保持先前已知值不丢失。
func (a *geminiUsage) update(v *geminiUsage) {
	if v == nil {
		return
	}
	mergeUsageField(&a.PromptTokenCount, v.PromptTokenCount)
	mergeUsageField(&a.CandidatesTokenCount, v.CandidatesTokenCount)
	mergeUsageField(&a.CachedContentTokenCount, v.CachedContentTokenCount)
	mergeUsageField(&a.ThoughtsTokenCount, v.ThoughtsTokenCount)
	mergeUsageField(&a.ToolUsePromptTokenCount, v.ToolUsePromptTokenCount)
}

func (a *geminiUsage) toUsage() pricing.Usage {
	if a == nil {
		return nil
	}
	u := pricing.Usage{}
	promptOK := a.PromptTokenCount == nil || validCount(a.PromptTokenCount)
	toolOK := a.ToolUsePromptTokenCount == nil || validCount(a.ToolUsePromptTokenCount)
	cachedOK := a.CachedContentTokenCount == nil || validCount(a.CachedContentTokenCount)
	// 输入与缓存拆分任一字段非法或 cached > inputTotal 时，同时舍弃输入与缓存维度（B1）。
	if promptOK && toolOK && cachedOK {
		hasInput := a.PromptTokenCount != nil || a.ToolUsePromptTokenCount != nil
		var inputTotal float64
		if a.PromptTokenCount != nil {
			inputTotal += *a.PromptTokenCount
		}
		if a.ToolUsePromptTokenCount != nil {
			inputTotal += *a.ToolUsePromptTokenCount
		}
		if inputTotal <= maxExactTokens {
			if a.CachedContentTokenCount != nil {
				if !hasInput {
					u["cache_read_tokens"] = *a.CachedContentTokenCount
				} else if *a.CachedContentTokenCount <= inputTotal {
					u["cache_read_tokens"] = *a.CachedContentTokenCount
					u["input_tokens"] = inputTotal - *a.CachedContentTokenCount
				}
			} else if hasInput {
				u["input_tokens"] = inputTotal
			}
		}
	}
	// 输出计费包含候选输出与思考 token；仅当两项均合法（或未提供）且至少一项存在时才产生已知输出，
	// 任一字段显式非法或相加溢出均令输出保持未知（INV-03）；思考中途断流未返回 candidatesTokenCount 时仍保留 thoughtsTokenCount。
	candOK := a.CandidatesTokenCount == nil || validCount(a.CandidatesTokenCount)
	thoughtOK := a.ThoughtsTokenCount == nil || validCount(a.ThoughtsTokenCount)
	if candOK && thoughtOK && (a.CandidatesTokenCount != nil || a.ThoughtsTokenCount != nil) {
		var out float64
		if a.CandidatesTokenCount != nil {
			out += *a.CandidatesTokenCount
		}
		if a.ThoughtsTokenCount != nil {
			out += *a.ThoughtsTokenCount
		}
		if out <= maxExactTokens {
			u["output_tokens"] = out
		}
	}
	if len(u) == 0 {
		return nil
	}
	return u
}

type geminiResponse struct {
	Error      json.RawMessage `json:"error"`
	Candidates []struct {
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *geminiUsage `json:"usageMetadata"`
}

func hasJSONError(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func geminiEndpointURL(baseURL, upstreamModel, action string) string {
	modelID := strings.TrimPrefix(strings.TrimSpace(upstreamModel), "models/")
	return strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/models/" + url.PathEscape(modelID) + ":" + action
}

func newGeminiRequest(ctx context.Context, m *manifest.Manifest, upstreamModel, action, accept string, rawBody []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, geminiEndpointURL(m.Upstream.URL, upstreamModel, action), bytes.NewReader(rawBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", accept)
	// 上游密钥仅通过 x-goog-api-key 请求头传递，严禁拼接到 URL ?key=（INV-07 / S1）。
	if key := m.Secret("api_key"); key != "" {
		req.Header.Set("x-goog-api-key", key)
	}
	return req, nil
}

func mockGeminiDown(m *manifest.Manifest, rawBody []byte, w http.ResponseWriter, omitFailureResponse bool) bool {
	if !strings.Contains(string(rawBody), "#down:"+m.Provider()) {
		return false
	}
	if !omitFailureResponse {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":503,"message":"mock provider ` + m.Provider() + ` is down","status":"UNAVAILABLE"}}`))
	}
	return true
}

// ProxyGemini 经统一出站通道转发原生 Gemini generateContent 或 streamGenerateContent 请求并提取 usageMetadata。
func ProxyGemini(ctx context.Context, m *manifest.Manifest, upstreamModel string, stream bool, rawBody []byte, w http.ResponseWriter, omitFailureResponse bool) (pricing.Usage, int, error) {
	if m.Upstream.Protocol == "mock" {
		if mockGeminiDown(m, rawBody, w, omitFailureResponse) {
			return nil, http.StatusServiceUnavailable, fmt.Errorf("upstream 503")
		}
		return mockGemini(upstreamModel, rawBody, stream, w)
	}
	action, accept := "generateContent", "application/json"
	if stream {
		action, accept = "streamGenerateContent?alt=sse", "text/event-stream"
	}
	req, err := newGeminiRequest(ctx, m, upstreamModel, action, accept, rawBody)
	if err != nil {
		return nil, 0, err
	}
	resp, err := channelRequest(m, req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	captureRequestID(w.Header(), resp.Header)
	if resp.StatusCode >= 300 || (stream && prepareStreamBody(resp)) {
		return providerFailureField(resp, w, omitFailureResponse, "usageMetadata", (*geminiUsage).toUsage)
	}
	if !stream {
		raw, err := readCompletion(resp.Body)
		if err != nil {
			return nil, resp.StatusCode, err
		}
		searchReport(ctx).observeGeminiSearch(raw)
		usage, err := geminiCompletionUsage(raw)
		if err != nil {
			searchReport(ctx).markSearchIncomplete()
			return usage, resp.StatusCode, err
		}
		w.Header().Set("Content-Type", firstNonEmpty(resp.Header.Get("Content-Type"), "application/json"))
		forwardRetryAfter(w.Header(), resp.Header)
		w.WriteHeader(resp.StatusCode)
		_, err = w.Write(raw)
		return usage, resp.StatusCode, err
	}
	usage, err := relayGemini(resp.Body, w, resp.StatusCode, resp.Header, searchReport(ctx))
	return usage, resp.StatusCode, err
}

// ProxyGeminiCountTokens 经统一出站通道转发原生 Gemini countTokens 请求并校验返回体。
func ProxyGeminiCountTokens(ctx context.Context, m *manifest.Manifest, upstreamModel string, rawBody []byte, w http.ResponseWriter, omitFailureResponse bool) (pricing.Usage, int, error) {
	if m.Upstream.Protocol == "mock" {
		if mockGeminiDown(m, rawBody, w, omitFailureResponse) {
			return nil, http.StatusServiceUnavailable, fmt.Errorf("upstream 503")
		}
		last := extractGeminiLastText(rawBody)
		total := len(strings.Fields(last)) + 8
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"totalTokens": total})
		return nil, http.StatusOK, nil
	}
	req, err := newGeminiRequest(ctx, m, upstreamModel, "countTokens", "application/json", rawBody)
	if err != nil {
		return nil, 0, err
	}
	resp, err := channelRequest(m, req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	captureRequestID(w.Header(), resp.Header)
	if resp.StatusCode >= 300 {
		return providerFailureField(resp, w, omitFailureResponse, "usageMetadata", (*geminiUsage).toUsage)
	}
	raw, err := readCompletion(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	var reply struct {
		Error       json.RawMessage `json:"error"`
		TotalTokens *float64        `json:"totalTokens"`
	}
	if json.Unmarshal(raw, &reply) != nil || hasJSONError(reply.Error) || !validCount(reply.TotalTokens) {
		return nil, resp.StatusCode, errors.New("provider did not return a Gemini token count")
	}
	w.Header().Set("Content-Type", firstNonEmpty(resp.Header.Get("Content-Type"), "application/json"))
	forwardRetryAfter(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, err = w.Write(raw)
	return nil, resp.StatusCode, err
}

// geminiCompletionUsage 校验非流式 200 响应无内嵌 error 且包含有效候选或安全拦截原因（P2）。
func geminiCompletionUsage(raw []byte) (pricing.Usage, error) {
	var reply geminiResponse
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, errors.New("invalid Gemini completion")
	}
	usage := reply.UsageMetadata.toUsage()
	blocked := reply.PromptFeedback != nil && reply.PromptFeedback.BlockReason != ""
	if hasJSONError(reply.Error) || (len(reply.Candidates) == 0 && !blocked) {
		if pe := inlineProviderError(http.StatusOK, raw); pe != nil {
			return usage, pe
		}
		return usage, errors.New("provider did not return a Gemini completion")
	}
	return usage, nil
}

// geminiSSETracker 包装上游 SSE 字节流，区分底层正常 io.EOF 与 chunked 裸断连，
// 并按字节追踪空行帧边界，防止截断尾帧被误判为流正常结束。
type geminiSSETracker struct {
	r              io.Reader
	cleanEOF       bool
	inFrame        bool
	lineHasContent bool
	pendingCR      bool
}

func (t *geminiSSETracker) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	for _, b := range p[:n] {
		switch b {
		case '\n':
			if t.lineHasContent {
				t.inFrame = true
			} else {
				t.inFrame = false
			}
			t.lineHasContent = false
			t.pendingCR = false
		case '\r':
			if !t.lineHasContent && !t.pendingCR {
				t.pendingCR = true
			} else {
				t.lineHasContent = true
				t.inFrame = true
				t.pendingCR = false
			}
		default:
			t.lineHasContent = true
			t.inFrame = true
			t.pendingCR = false
		}
	}
	if err == io.EOF {
		t.cleanEOF = true
	} else if err != nil {
		t.cleanEOF = false
	}
	return n, err
}

// relayGemini 透传 Gemini SSE 流并按帧单调累加 usageMetadata。
// 仅当收到带非空 finishReason 的完整帧、底层明确返回 io.EOF 且无未闭合尾帧字节时视为成功；
// 若已向客户端写出流数据后发生错误、截断或断连，则补写标准 Gemini SSE 错误帧。
func relayGemini(r io.Reader, w http.ResponseWriter, statusCode int, srcHeader http.Header, report *Exchange) (pricing.Usage, error) {
	fl, _ := w.(http.Flusher)
	var usage geminiUsage
	var wroteClient bool
	var sawFinishReason bool
	tracker := &geminiSSETracker{r: r}
	startStream := func() {
		if wroteClient {
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		forwardRetryAfter(w.Header(), srcHeader)
		w.WriteHeader(statusCode)
		wroteClient = true
	}
	send := func(frame []byte) error {
		startStream()
		_, err := w.Write(frame)
		if err == nil && fl != nil {
			fl.Flush()
		}
		return err
	}
	err := readSSE(tracker, 32<<20, func(data, frame []byte) (bool, error) {
		report.observeStreamReceipt(ProtocolGemini, data)
		if len(data) == 0 {
			// 首字节前不透传空注释帧，确保首帧前断流不提前向客户端提交 200 状态码。
			if !wroteClient {
				return false, nil
			}
			return false, send(frame)
		}
		trimmed := bytes.TrimSpace(data)
		if !bytes.HasPrefix(trimmed, []byte("{")) {
			report.markSearchIncomplete()
			return false, errors.New("invalid JSON in Gemini stream")
		}
		report.observeGeminiSearch(trimmed)
		var chunk geminiResponse
		if err := json.Unmarshal(trimmed, &chunk); err != nil {
			report.markSearchIncomplete()
			return false, errors.New("invalid JSON in Gemini stream")
		}
		usage.update(chunk.UsageMetadata)
		if hasJSONError(chunk.Error) {
			return false, errors.New("provider returned a Gemini stream error")
		}
		for _, c := range chunk.Candidates {
			if c.FinishReason != "" {
				sawFinishReason = true
				break
			}
		}
		if err := send(frame); err != nil {
			return false, err
		}
		return false, nil
	})
	completeStream := errors.Is(err, io.ErrUnexpectedEOF) && sawFinishReason && tracker.cleanEOF && !tracker.inFrame && !tracker.pendingCR
	if !completeStream {
		report.markSearchIncomplete()
	}
	if completeStream {
		err = nil
	}
	if err != nil && wroteClient {
		_, _ = io.WriteString(w, geminiStreamError)
		if fl != nil {
			fl.Flush()
		}
	}
	return usage.toUsage(), err
}

func extractGeminiLastText(rawBody []byte) string {
	var body struct {
		Contents []struct {
			Parts []struct {
				Text string `json:"text"`
			} `json:"parts"`
		} `json:"contents"`
	}
	if json.Unmarshal(rawBody, &body) != nil || len(body.Contents) == 0 {
		return ""
	}
	var out strings.Builder
	for _, p := range body.Contents[len(body.Contents)-1].Parts {
		out.WriteString(p.Text)
	}
	return out.String()
}

func mockGemini(upstreamModel string, rawBody []byte, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	last := extractGeminiLastText(rawBody)
	reply := fmt.Sprintf("[mock %s] You said: %s", upstreamModel, last)
	in := float64(len(strings.Fields(last)) + 8)
	out := float64(len(strings.Fields(reply)))
	u := pricing.Usage{"input_tokens": in, "output_tokens": out}
	usageMeta := map[string]any{
		"promptTokenCount":     in,
		"candidatesTokenCount": out,
		"totalTokenCount":      in + out,
	}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{map[string]any{
				"index":        0,
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": reply}}},
			}},
			"usageMetadata": usageMeta,
			"modelVersion":  upstreamModel,
		})
		return u, http.StatusOK, nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	fl, _ := w.(http.Flusher)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	for _, word := range strings.SplitAfter(reply, " ") {
		send(map[string]any{
			"candidates": []any{map[string]any{
				"index":   0,
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": word}}},
			}},
		})
	}
	send(map[string]any{
		"candidates": []any{map[string]any{
			"index":        0,
			"finishReason": "STOP",
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": ""}}},
		}},
		"usageMetadata": usageMeta,
		"modelVersion":  upstreamModel,
	})
	return u, http.StatusOK, nil
}
