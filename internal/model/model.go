// Package model proxies OpenAI-compatible chat completions to model plugins.
package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

// channelRequest 指向统一出站函数，仅允许包内单测替换以断言对官方外部地址构造的请求头。
var channelRequest = DoChannelRequest

// setOpenAIUpstreamAuth 按上游端点归属设置 OpenAI 兼容鉴权头，默认 Authorization: Bearer。
func setOpenAIUpstreamAuth(req *http.Request, m *manifest.Manifest) {
	if m == nil {
		return
	}
	key := m.Secret("api_key")
	if key == "" {
		return
	}
	provider.SetAPIKey(req, key)
}

// Split turns "provider/model" into its parts.
func Split(id string) (provider, model string, ok bool) {
	provider, model, ok = strings.Cut(id, "/")
	return provider, model, ok && provider != "" && model != ""
}

// Proxy forwards one chat completion. It writes the response to w and returns
// token usage for metering. For streams it asks the upstream to include usage
// in the last chunk and reads it while relaying. When omitFailureResponse is
// set, the caller renders the failure response using the returned status.
func Proxy(ctx context.Context, m *manifest.Manifest, upstreamModel string, body map[string]any, w http.ResponseWriter, omitFailureResponse bool) (pricing.Usage, int, error) {
	if m.Upstream.Protocol == "anthropic" {
		return proxyChatMessages(ctx, m, upstreamModel, body, w)
	}
	body["model"] = upstreamModel
	stream, _ := body["stream"].(bool)
	if m.Upstream.Protocol == "mock" {
		if b, _ := json.Marshal(body["messages"]); strings.Contains(string(b), "#down:"+m.Provider()) {
			if !omitFailureResponse {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"error":{"type":"overloaded","message":"mock provider ` + m.Provider() + ` is down"}}`))
			}
			return nil, http.StatusServiceUnavailable, fmt.Errorf("upstream 503")
		}
		return mock(upstreamModel, body, stream, w)
	}
	if stream {
		opts, _ := body["stream_options"].(map[string]any)
		opts = maps.Clone(opts)
		if opts == nil {
			opts = map[string]any{}
		}
		opts["include_usage"] = true
		body["stream_options"] = opts
	}
	if !supplierRulesApplied(ctx) {
		rwWarns, rwErr := ApplySupplierRequestRules(m, "openai-chat", upstreamModel, body)
		if rwErr != nil {
			return nil, http.StatusBadRequest, fmt.Errorf("%w: %w", ErrRequestTranslation, rwErr)
		}
		AddSupplierWarnings(w.Header(), rwWarns...)
	}
	b, _ := json.Marshal(body)
	url := strings.TrimRight(m.Upstream.URL, "/") + "/chat/completions"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	setOpenAIUpstreamAuth(req, m)
	resp, err := channelRequest(m, req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	captureRequestID(w.Header(), resp.Header)
	if resp.StatusCode >= 300 || (stream && prepareStreamBody(resp)) {
		return providerFailure(resp, w, omitFailureResponse, (*openAIUsage).toUsage)
	}
	for _, h := range []string{"Content-Type", "Retry-After"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	if !stream {
		raw, err := readCompletion(resp.Body)
		if err != nil {
			return nil, resp.StatusCode, err
		}
		normRaw, embStatus, embErr := ApplySupplierStatus200Hooks(m, "openai-chat", upstreamModel, raw)
		if embErr != nil {
			writeEmbeddedStatusError(w, embStatus, omitFailureResponse)
			return usageFrom(raw), embStatus, embErr
		}
		raw = normRaw
		usage, err := chatCompletionUsage(raw)
		if err != nil {
			return usage, resp.StatusCode, err
		}
		w.WriteHeader(resp.StatusCode)
		_, err = w.Write(raw)
		return usage, resp.StatusCode, err
	}
	w.WriteHeader(resp.StatusCode)
	usage, err := relayWithHooks(searchReport(ctx), resp.Body, w, m, "openai-chat", upstreamModel)
	if err != nil {
		_, _ = io.WriteString(w, chatStreamError)
	}
	return usage, resp.StatusCode, err
}

func proxyChatMessages(ctx context.Context, m *manifest.Manifest, upstream string, body map[string]any, w http.ResponseWriter) (pricing.Usage, int, error) {
	ir, err := DecodeCanonicalRequest(ProtocolChat, body, nil, IRDecodeOptions{})
	if err != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("%w: %w", ErrRequestTranslation, err)
	}
	asked, _ := body["model"].(string)
	cp := *m
	cp.Upstream.Protocol = string(ProtocolMessages)
	return ExecuteCanonical(ctx, &cp, ir, ProtocolChat, IRExecuteOptions{
		UpstreamModel:       upstream,
		PublicModelOverride: asked,
		OmitFailureResponse: true,
	}, w)
}

// Some compatible servers return an error envelope with HTTP 200. The
// response bytes are public only after checking for actual assistant choices.
func chatCompletionUsage(raw []byte) (pricing.Usage, error) {
	var reply struct {
		Error   json.RawMessage `json:"error"`
		Usage   *openAIUsage    `json:"usage"`
		Choices []struct {
			Usage   *openAIUsage `json:"usage"`
			Message struct {
				Role             string          `json:"role"`
				Content          string          `json:"content"`
				ReasoningContent string          `json:"reasoning_content"`
				ToolCalls        json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, errors.New("invalid chat completion")
	}
	var merged openAIUsage
	for _, c := range reply.Choices {
		merged.update(c.Usage)
	}
	merged.update(reply.Usage)
	usage := merged.toUsage()
	if (len(reply.Error) > 0 && string(reply.Error) != "null") || len(reply.Choices) == 0 {
		if pe := inlineProviderError(http.StatusOK, raw); pe != nil {
			return usage, pe
		}
		return usage, errors.New("provider did not return a chat completion")
	}
	hasAssistantPayload := false
	for _, choice := range reply.Choices {
		if choice.Message.Role != "assistant" {
			return usage, errors.New("missing assistant message in chat completion")
		}
		tcalls := bytes.TrimSpace(choice.Message.ToolCalls)
		if choice.Message.Content != "" || choice.Message.ReasoningContent != "" ||
			(len(tcalls) > 0 && !bytes.Equal(tcalls, []byte("null")) && !bytes.Equal(tcalls, []byte("[]"))) {
			hasAssistantPayload = true
		}
	}
	if !hasAssistantPayload && hasInlineBaseRespError(raw) {
		return usage, newProviderError(http.StatusOK, raw)
	}
	return usage, nil
}

func readCompletion(r io.Reader) ([]byte, error) {
	const limit = 32 << 20
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > limit || !json.Valid(raw) {
		return nil, fmt.Errorf("upstream returned an oversized or invalid JSON completion")
	}
	return raw, nil
}

// A receipt can split cumulative counters across frames. Merge the wire
// counts before the adapter splits out cached tokens or adds thought tokens.
type failureCounts interface {
	openAIUsage | responsesUsage | anthropicUsage | geminiUsage
}

// An error response can carry a usage receipt. Preserve it before the
// dispatcher decides whether another deployment may receive the request.
func providerFailure[T failureCounts](resp *http.Response, w http.ResponseWriter, omit bool, quantities func(*T) pricing.Usage) (pricing.Usage, int, error) {
	return providerFailureField(resp, w, omit, "usage", quantities)
}

type failureReceipt[T failureCounts] struct {
	search     *Exchange
	field      string
	quantities func(*T) pricing.Usage
	total      T
	usage      pricing.Usage
	unknown    bool

	// Nested and repeated usage objects belong to the same receipt.
	damagedReadInEnvelope bool
	requireKnownUnits     bool
}

// Visit every member in wire order. Decoding straight into a map would
// allow a repeated key (including a JSON escape) to erase a receipt.
func (r *failureReceipt[T]) object(raw []byte, visit func(string, json.RawMessage)) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		r.unknown = true
		return
	}
	seen := make(map[string]bool)
	for dec.More() {
		key, err := dec.Token()
		name, ok := key.(string)
		var value json.RawMessage
		if err != nil || !ok || dec.Decode(&value) != nil {
			r.unknown = true
			return
		}
		if seen[name] {
			r.unknown = true
		}
		seen[name] = true
		visit(name, value)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || dec.InputOffset() != int64(len(raw)) {
		r.unknown = true
	}
}

// Keep an invalid split unknown until there is a valid observation. An
// invalid cache count, for example, cannot imply a fully uncached prompt.
func mergeReceiptCount(slot **float64, n *float64) {
	if !validCount(n) {
		if *slot == nil {
			invalid := -1.0
			*slot = &invalid
		}
		return
	}
	if !validCount(*slot) {
		*slot = nil
	}
	mergeUsageField(slot, n)
}

// Decode one counter at a time using the adapter's JSON tags. Keep the
// frame separate so a larger prior prompt cannot hide an impossible split.
func (r *failureReceipt[T]) counts(raw json.RawMessage, frame, total reflect.Value) (found, nonempty, badDetails bool) {
	var aggregate *float64
	r.object(raw, func(name string, value json.RawMessage) {
		nonempty = true
		for i := 0; i < frame.NumField(); i++ {
			key := frame.Type().Field(i).Tag.Get("json")
			if key == "" || !strings.EqualFold(name, key) {
				continue
			}
			if key != name {
				r.unknown = true
			}
			field := frame.Field(i)
			if field.Kind() == reflect.Struct {
				if _, split := field.Interface().(cacheCreationUsage); split && bytes.Equal(value, []byte("null")) {
					return // optional Messages write breakdown
				}
				if !bytes.HasPrefix(value, []byte("{")) {
					r.unknown, badDetails = true, true
					return
				}
				child, _, bad := r.counts(value, field, total.Field(i))
				found, badDetails = found || child, badDetails || bad
				return
			}
			found = true
			var n *float64
			if json.Unmarshal(value, &n) != nil || !validCount(n) {
				r.unknown = true
				n = nil
			}
			mergeReceiptCount(field.Addr().Interface().(**float64), n)
			if a, ok := any(&r.total).(*anthropicUsage); ok && key == "cache_read_input_tokens" {
				// Null supplies no count. Any other rejected value, including
				// a quoted number, makes the read price uncertain until repaired.
				if n == nil && !bytes.Equal(value, []byte("null")) {
					n = new(-1.0)
					r.damagedReadInEnvelope = true
				}
				mergeMessagesCount(&a.CacheReadTokens, n, &a.badRead)
				// A duplicate can raise the lower bound, but only a later
				// receipt can confirm the count after an invalid value.
				if r.damagedReadInEnvelope {
					a.badRead = true
				}
				return
			}
			mergeReceiptCount(total.Field(i).Addr().Interface().(**float64), n)
			return
		}
		if r.requireKnownUnits {
			// Only a top-level receipt may carry an aggregate. It is a
			// consistency check, never a replacement for a missing count.
			if !streamTotalKey(frame.Addr().Interface(), name) || json.Unmarshal(value, &aggregate) != nil || !validCount(aggregate) {
				r.unknown = true
			}
		}
	})
	if aggregate != nil {
		// Check this snapshot, not the cumulative counts from other frames.
		known := r.quantities(frame.Addr().Interface().(*T))
		if known["input_tokens"]+known["cache_read_tokens"]+known["cache_write_tokens"]+known["output_tokens"] > *aggregate {
			r.unknown = true
		}
	}
	return found, nonempty, badDetails
}

// These adapters report a total that includes cache reads. Messages reports
// cache reads independently, so its input counts need no split validation.
func receiptInputFields(v any) []**float64 {
	switch u := v.(type) {
	case *openAIUsage:
		return []**float64{
			&u.PromptTokens,
			&u.CachedTokens,
			&u.PromptTokensDetails.CachedTokens,
			&u.PromptTokensDetails.CacheCreationInputTokens,
			&u.PromptTokensDetails.CacheWriteTokens,
			&u.PromptTokensDetails.CacheCreation.Ephemeral5mInputTokens,
			&u.PromptTokensDetails.CacheCreation.Ephemeral1hInputTokens,
			&u.PromptCacheHitTokens,
			&u.CacheCreationInputTokens,
		}
	case *responsesUsage:
		return []**float64{&u.InputTokens, &u.InputDetails.Cached, &u.InputDetails.CacheWrite, &u.InputDetails.CacheCreationInput}
	case *geminiUsage:
		return []**float64{&u.PromptTokenCount, &u.ToolUsePromptTokenCount, &u.CachedContentTokenCount}
	}
	return nil
}

func (r *failureReceipt[T]) invalidSplit(v *T) bool {
	known := r.quantities(v)
	_, input := known["input_tokens"]
	_, cache := known["cache_read_tokens"]
	_, write := known["cache_write_tokens"]
	if !input && !cache && !write {
		for _, field := range receiptInputFields(v) {
			if *field != nil {
				return true
			}
		}
	}
	return false
}

func (r *failureReceipt[T]) add(raw json.RawMessage) {
	if !hasJSONError(raw) {
		return
	}
	before := r.total
	var frame T
	found, nonempty, badDetails := r.counts(raw, reflect.ValueOf(&frame).Elem(), reflect.ValueOf(&r.total).Elem())
	if !found {
		// Only null and {} report no usage.
		if nonempty {
			r.unknown = true
		}
		return
	}
	if a, ok := any(&r.total).(*anthropicUsage); ok {
		a.mergeWriteTotal(any(&before).(*anthropicUsage), any(&frame).(*anthropicUsage))
	}
	if badDetails || r.invalidSplit(&frame) || r.invalidSplit(&r.total) {
		// Roll back only the invalid input split. Output in the same
		// receipt remains billable, and later frames can correct the split.
		r.unknown = true
		prior := receiptInputFields(&before)
		for i, field := range receiptInputFields(&r.total) {
			*field = *prior[i]
		}
	}
	known := r.quantities(&r.total)
	if len(known) == 1 && known[pricing.InvalidCacheRead] != 0 {
		// Damage alone isn't a quantity. Keep it in total for later frames.
		known = nil
	}
	clearRepairedCacheCounts(r.usage, known)
	for k := range r.usage {
		if _, ok := known[k]; !ok {
			// A contradictory later split cannot erase a previous receipt.
			r.unknown = true
		}
	}
	if r.usage == nil {
		r.usage = known
	} else {
		maps.Copy(r.usage, known)
	}
}

func (r *failureReceipt[T]) envelope(raw []byte, depth int) bool {
	if depth == 0 {
		r.damagedReadInEnvelope = false
	}
	if r.search != nil {
		switch any(&r.total).(type) {
		case *responsesUsage:
			r.search.observeResponsesSearch(raw)
		case *anthropicUsage:
			r.search.observeMessagesSearch(raw)
		case *geminiUsage:
			r.search.observeGeminiSearch(raw)
		}
	}
	var sawError bool
	r.object(raw, func(name string, value json.RawMessage) {
		switch {
		case strings.EqualFold(name, r.field):
			if name != r.field {
				r.unknown = true
			}
			r.add(value)
		case strings.EqualFold(name, "usage"), strings.EqualFold(name, "usageMetadata"):
			if hasJSONError(value) {
				r.unknown = true
			}
		case strings.EqualFold(name, "error"), strings.EqualFold(name, "message"), strings.EqualFold(name, "response"):
			if name != strings.ToLower(name) {
				r.unknown = true
			}
			object := bytes.HasPrefix(value, []byte("{"))
			if name == "error" {
				if object || (bytes.HasPrefix(value, []byte(`"`)) && len(value) > 2) {
					sawError = true
				} else {
					r.unknown = true
				}
			}
			if object {
				// An extra wrapper is ambiguous. Retain its known usage
				// within a fixed depth without trusting it as a rejection.
				if depth > 0 {
					r.unknown = true
				}
				if depth < 3 {
					r.envelope(value, depth+1)
				}
			} else if bytes.HasPrefix(value, []byte("[")) {
				r.unknown = true
			}
		case name == "type" && string(value) == `"error"`:
			sawError = true
		case name == "choices", name == "candidates", name == "output", name == "content":
			if hasJSONError(value) && string(value) != "[]" {
				r.unknown = true
			}
		}
	})
	return sawError
}

const failureBodyLimit = 1 << 20

func (r *failureReceipt[T]) stream(raw []byte) {
	tracker := &geminiSSETracker{r: bytes.NewReader(raw)}
	sawError := false
	err := readSSE(tracker, failureBodyLimit, func(data, frame []byte) (bool, error) {
		data = bytes.TrimSpace(data)
		for line := range bytes.SplitSeq(frame, []byte("\n")) {
			if len(line) == 0 || line[0] == ':' {
				continue
			}
			field, _, ok := bytes.Cut(line, []byte(":"))
			switch string(field) {
			case "data", "event":
				if !ok || len(data) == 0 {
					r.unknown = true
				}
			case "id", "retry":
			default:
				r.unknown = true
			}
		}
		if len(data) == 0 || bytes.Equal(data, []byte("[DONE]")) {
			return false, nil
		}
		if r.envelope(data, 0) {
			sawError = true
		} else if len(r.usage) == 0 {
			r.unknown = true
		}
		return false, nil
	})
	// readSSE returns io.ErrUnexpectedEOF when the visitor consumes all
	// frames. A complete non-2xx error event needs no success terminator.
	if !errors.Is(err, io.ErrUnexpectedEOF) || !tracker.cleanEOF || tracker.inFrame || tracker.pendingCR || (!sawError && len(r.usage) == 0) {
		r.unknown = true
	}
}

// providerFailureField 解析指定用量字段（如 usage 或 usageMetadata）的失败响应收据，
// 确保所有协议共用同一套响应上限、未知用量判定与 Retry-After 透传规则（INV-13 / B3）。
func providerFailureField[T failureCounts](resp *http.Response, w http.ResponseWriter, omit bool, field string, quantities func(*T) pricing.Usage) (pricing.Usage, int, error) {
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, failureBodyLimit+1))
	r := failureReceipt[T]{field: field, quantities: quantities, unknown: readErr != nil || len(raw) > failureBodyLimit}
	if resp.Request != nil {
		r.search = searchReport(resp.Request.Context())
	}
	raw = raw[:min(len(raw), failureBodyLimit)]
	body := bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	trimmed := bytes.TrimSpace(body)
	mediaType, _, _ := strings.Cut(resp.Header.Get("Content-Type"), ";")
	switch {
	case bytes.HasPrefix(trimmed, []byte("[")):
		// Read completed elements even if the final receipt is cut short.
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		_, _ = dec.Token() // opening [
		for dec.More() {
			var env json.RawMessage
			if dec.Decode(&env) != nil {
				r.unknown = true
				break
			}
			r.envelope(env, 0)
		}
		if tok, err := dec.Token(); err != nil || tok != json.Delim(']') || dec.InputOffset() != int64(len(trimmed)) {
			r.unknown = true
		}
	case bytes.HasPrefix(trimmed, []byte("{")):
		r.envelope(trimmed, 0)
	case strings.EqualFold(strings.TrimSpace(mediaType), "text/event-stream") ||
		bytes.HasPrefix(trimmed, []byte("data:")) || bytes.HasPrefix(trimmed, []byte("event:")) ||
		bytes.Contains(body, []byte("\ndata:")) || bytes.Contains(body, []byte("\rdata:")):
		// SSE permits CR, LF and CRLF as line endings.
		body = bytes.ReplaceAll(body, []byte("\r\n"), []byte("\n"))
		r.stream(bytes.ReplaceAll(body, []byte("\r"), []byte("\n")))
	}
	if _, ok := any(&r.total).(*geminiUsage); ok {
		r.search.markSearchIncomplete()
	}
	var err error
	var empty T
	if r.unknown || (r.total != empty && len(r.usage) == 0) {
		err = ErrAcceptanceUnknown
	} else {
		// Only the original JSON body can identify a documented rejection.
		err = newProviderError(resp.StatusCode, bytes.TrimSpace(raw))
	}

	forwardRetryAfter(w.Header(), resp.Header)
	if !omit {
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(raw)
	}
	return r.usage, resp.StatusCode, err
}

func forwardRetryAfter(dst, src http.Header) {
	if retry := RetryAfter(src); retry != "" {
		dst.Set("Retry-After", retry)
	}
}

// RetryAfter returns only a delay in seconds or an HTTP date from the provider.
func RetryAfter(src http.Header) string {
	retry := src.Get("Retry-After")
	if retry != "" {
		_, delayErr := strconv.ParseUint(retry, 10, 64)
		_, dateErr := http.ParseTime(retry)
		if delayErr == nil || dateErr == nil {
			return retry
		}
	}
	return ""
}

const chatStreamError = "data: {\"error\":{\"type\":\"upstream_error\",\"message\":\"The model provider could not complete the request.\"}}\n\n"

// relay copies an SSE stream and captures the usage object from any chunk.
func relay(r io.Reader, w http.ResponseWriter) (pricing.Usage, error) {
	return relayWithHooks(nil, r, w, nil, "", "")
}

func relayWithHooks(report *Exchange, r io.Reader, w http.ResponseWriter, m *manifest.Manifest, protocol, upstreamModel string) (pricing.Usage, error) {
	fl, _ := w.(http.Flusher)
	var usage openAIUsage
	err := readSSE(r, 4<<20, func(data, frame []byte) (bool, error) {
		report.observeStreamReceipt(ProtocolChat, data)
		done := bytes.Equal(bytes.TrimSpace(data), []byte("[DONE]"))
		if len(data) > 0 && !done {
			normData, normFrame, hookErr := ApplySupplierStreamFrameHooks(m, protocol, upstreamModel, data, frame)
			if hookErr != nil {
				var chunk struct {
					Usage   *openAIUsage `json:"usage"`
					Choices []struct {
						Usage *openAIUsage `json:"usage"`
					} `json:"choices"`
				}
				if json.Unmarshal(data, &chunk) == nil {
					for _, c := range chunk.Choices {
						usage.update(c.Usage)
					}
					usage.update(chunk.Usage)
				}
				return false, hookErr
			}
			data, frame = normData, normFrame
			var chunk struct {
				Error   json.RawMessage `json:"error"`
				Usage   *openAIUsage    `json:"usage"`
				Choices []struct {
					Usage *openAIUsage `json:"usage"`
				} `json:"choices"`
			}
			if err := json.Unmarshal(data, &chunk); err != nil {
				return false, errors.New("invalid JSON in chat stream")
			}
			for _, c := range chunk.Choices {
				usage.update(c.Usage)
			}
			usage.update(chunk.Usage)
			if len(chunk.Error) > 0 && !bytes.Equal(chunk.Error, []byte("null")) {
				return false, errors.New("provider returned a stream error")
			}
		}
		if _, err := w.Write(frame); err != nil {
			return false, err
		}
		if fl != nil {
			fl.Flush()
		}
		return done, nil
	})
	return usage.toUsage(), err
}

type openAIUsage struct {
	PromptTokens        *float64 `json:"prompt_tokens"`
	CompletionTokens    *float64 `json:"completion_tokens"`
	CachedTokens        *float64 `json:"cached_tokens"`
	PromptTokensDetails struct {
		CachedTokens             *float64 `json:"cached_tokens"`
		CacheCreationInputTokens *float64 `json:"cache_creation_input_tokens"`
		CacheWriteTokens         *float64 `json:"cache_write_tokens"`
		CacheCreation            struct {
			Ephemeral5mInputTokens *float64 `json:"ephemeral_5m_input_tokens"`
			Ephemeral1hInputTokens *float64 `json:"ephemeral_1h_input_tokens"`
		} `json:"cache_creation"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails struct {
		ReasoningTokens *float64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
	PromptCacheHitTokens     *float64 `json:"prompt_cache_hit_tokens"`
	CacheCreationInputTokens *float64 `json:"cache_creation_input_tokens"`
}

// A stream can report cumulative counts across different frames. Merge the
// raw fields monotonically (INV-04) before subtracting cache reads and writes
// from the prompt total.
func (a *openAIUsage) update(v *openAIUsage) {
	if v == nil {
		return
	}
	mergeUsageField(&a.PromptTokens, v.PromptTokens)
	mergeUsageField(&a.CompletionTokens, v.CompletionTokens)
	mergeUsageField(&a.CachedTokens, v.CachedTokens)
	mergeUsageField(&a.PromptTokensDetails.CachedTokens, v.PromptTokensDetails.CachedTokens)
	mergeUsageField(&a.PromptTokensDetails.CacheCreationInputTokens, v.PromptTokensDetails.CacheCreationInputTokens)
	mergeUsageField(&a.PromptTokensDetails.CacheWriteTokens, v.PromptTokensDetails.CacheWriteTokens)
	mergeUsageField(&a.PromptTokensDetails.CacheCreation.Ephemeral5mInputTokens, v.PromptTokensDetails.CacheCreation.Ephemeral5mInputTokens)
	mergeUsageField(&a.PromptTokensDetails.CacheCreation.Ephemeral1hInputTokens, v.PromptTokensDetails.CacheCreation.Ephemeral1hInputTokens)
	mergeUsageField(&a.CompletionTokensDetails.ReasoningTokens, v.CompletionTokensDetails.ReasoningTokens)
	mergeUsageField(&a.PromptCacheHitTokens, v.PromptCacheHitTokens)
	mergeUsageField(&a.CacheCreationInputTokens, v.CacheCreationInputTokens)
}

// Meter dimensions use float64. Token counts must be nonnegative integers in
// its exact integer range. An absent or invalid field is never billed as zero.
const maxExactTokens = 1<<53 - 1

func validCount(n *float64) bool {
	return n != nil && *n >= 0 && *n <= maxExactTokens && math.Trunc(*n) == *n
}

func (a *openAIUsage) cacheRead() (val float64, present, ok bool) {
	for _, f := range []*float64{a.PromptTokensDetails.CachedTokens, a.CachedTokens, a.PromptCacheHitTokens} {
		if f == nil {
			continue
		}
		if !validCount(f) {
			return 0, true, false
		}
		if !present || *f > val {
			val = *f
		}
		present = true
	}
	return val, present, true
}

func (a *openAIUsage) cacheWrite() (val float64, present, ok bool) {
	for _, f := range []*float64{
		a.PromptTokensDetails.CacheCreationInputTokens,
		a.PromptTokensDetails.CacheWriteTokens,
		a.CacheCreationInputTokens,
	} {
		if f == nil {
			continue
		}
		if !validCount(f) {
			return 0, true, false
		}
		if !present || *f > val {
			val = *f
		}
		present = true
	}
	e5 := a.PromptTokensDetails.CacheCreation.Ephemeral5mInputTokens
	e1h := a.PromptTokensDetails.CacheCreation.Ephemeral1hInputTokens
	if e5 != nil || e1h != nil {
		if (e5 != nil && !validCount(e5)) || (e1h != nil && !validCount(e1h)) {
			return 0, true, false
		}
		var sum float64
		if e5 != nil {
			sum += *e5
		}
		if e1h != nil {
			sum += *e1h
		}
		if sum > maxExactTokens {
			return 0, true, false
		}
		if !present || sum > val {
			val = sum
		}
		present = true
	}
	return val, present, true
}

func (a *openAIUsage) toUsage() pricing.Usage {
	if a == nil {
		return nil
	}
	u := pricing.Usage{}
	readVal, hasRead, readOK := a.cacheRead()
	writeVal, hasWrite, writeOK := a.cacheWrite()
	promptOK := a.PromptTokens == nil || validCount(a.PromptTokens)
	cacheSum := readVal + writeVal
	// An explicitly invalid split gives no reliable charge for any prompt part.
	if readOK && writeOK && promptOK && cacheSum <= maxExactTokens &&
		(a.PromptTokens == nil || cacheSum <= *a.PromptTokens) {
		if hasRead {
			u["cache_read_tokens"] = readVal
		}
		if hasWrite {
			u["cache_write_tokens"] = writeVal
		}
		if a.PromptTokens != nil {
			u["input_tokens"] = *a.PromptTokens - cacheSum
		}
	}
	if validCount(a.CompletionTokens) {
		u["output_tokens"] = *a.CompletionTokens
	}
	if len(u) == 0 {
		return nil
	}
	return u
}

func usageFrom(raw []byte) pricing.Usage {
	var v struct {
		Usage   *openAIUsage `json:"usage"`
		Choices []struct {
			Usage *openAIUsage `json:"usage"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	var merged openAIUsage
	for _, c := range v.Choices {
		merged.update(c.Usage)
	}
	merged.update(v.Usage)
	return merged.toUsage()
}

// mock answers without any upstream, echoing the last user message.
func mock(model string, body map[string]any, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	last := ""
	if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
		if m, ok := msgs[len(msgs)-1].(map[string]any); ok {
			switch c := m["content"].(type) {
			case string:
				last = c
			case []any:
				for _, part := range c {
					if p, ok := part.(map[string]any); ok && p["type"] == "text" {
						last += fmt.Sprint(p["text"])
					}
				}
			}
		}
	}
	if strings.Contains(last, "#tool") {
		if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
			return mockToolCall(model, tools[0], stream, w)
		}
	}
	reply := fmt.Sprintf("[mock %s] You said: %s", model, last)
	in, out := float64(len(strings.Fields(last))+8), float64(len(strings.Fields(reply)))
	u := pricing.Usage{"input_tokens": in, "output_tokens": out}
	id := fmt.Sprintf("chatcmpl-mock-%d", time.Now().UnixNano())
	usage := map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": id, "object": "chat.completion", "created": time.Now().Unix(), "model": model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": reply}}},
			"usage":   usage,
		})
		return u, 200, nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	fl, _ := w.(http.Flusher)
	send := func(v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if fl != nil {
			fl.Flush()
		}
	}
	for _, word := range strings.SplitAfter(reply, " ") {
		send(map[string]any{"id": id, "object": "chat.completion.chunk", "model": model,
			"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": word}}}})
	}
	send(map[string]any{"id": id, "object": "chat.completion.chunk", "model": model,
		"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}, "usage": usage})
	fmt.Fprint(w, "data: [DONE]\n\n")
	if fl != nil {
		fl.Flush()
	}
	return u, 200, nil
}

// mockToolCall answers with a call to the first offered tool, to exercise tool translation.
func mockToolCall(model string, tool any, stream bool, w http.ResponseWriter) (pricing.Usage, int, error) {
	fn, _ := tool.(map[string]any)["function"].(map[string]any)
	name := fmt.Sprint(fn["name"])
	args := `{"query":"from mock"}`
	u := pricing.Usage{"input_tokens": 12, "output_tokens": 5}
	usage := map[string]any{"prompt_tokens": 12, "completion_tokens": 5, "total_tokens": 17}
	call := map[string]any{"index": 0, "id": "call_mock_1", "type": "function", "function": map[string]any{"name": name, "arguments": args}}
	if !stream {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": "chatcmpl-mocktool", "object": "chat.completion", "model": model,
			"choices": []any{map[string]any{"index": 0, "finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{call}}}},
			"usage":   usage})
		return u, 200, nil
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, chunk := range []map[string]any{
		{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "id": "call_mock_1", "function": map[string]any{"name": name, "arguments": ""}}}}}}},
		{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": args}}}}}}},
		{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}, "usage": usage},
	} {
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	return u, 200, nil
}
