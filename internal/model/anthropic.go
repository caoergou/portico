package model

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/pricing"
)

// ProxyAnthropic passes an Anthropic Messages request through to an upstream
// that speaks the same protocol, and reads usage from the reply or stream. When
// omitFailureResponse is set, the caller renders the failure response.
func ProxyAnthropic(ctx context.Context, m *manifest.Manifest, upstreamModel string, body map[string]any, in http.Header, w http.ResponseWriter, omitFailureResponse bool) (pricing.Usage, int, error) {
	body["model"] = upstreamModel
	rwWarns, rwErr := ApplySupplierRequestRules(m, "anthropic", upstreamModel, body)
	if rwErr != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("%w: %w", ErrRequestTranslation, rwErr)
	}
	AddSupplierWarnings(w.Header(), rwWarns...)
	resp, err := postMessages(ctx, m, body, in)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	captureRequestID(w.Header(), resp.Header)
	stream, _ := body["stream"].(bool)
	if resp.StatusCode >= 300 || (stream && prepareStreamBody(resp)) {
		return providerFailure(resp, w, omitFailureResponse, (*anthropicUsage).toUsage)
	}
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	if !stream {
		raw, err := readCompletion(resp.Body)
		if err != nil {
			return nil, resp.StatusCode, err
		}
		normRaw, embStatus, embErr := ApplySupplierStatus200Hooks(m, "anthropic", upstreamModel, raw)
		if embErr != nil {
			writeEmbeddedStatusError(w, embStatus, omitFailureResponse)
			return nil, embStatus, embErr
		}
		raw = normRaw
		searchReport(ctx).observeMessagesSearch(raw)
		var v struct {
			Type, Role string
			Content    []json.RawMessage
			Error      json.RawMessage
			Usage      *anthropicUsage
		}
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, resp.StatusCode, err
		}
		if v.Type != "message" || v.Role != "assistant" || v.Content == nil || (len(v.Error) > 0 && string(v.Error) != "null") || (len(v.Content) == 0 && hasInlineBaseRespError(raw)) {
			if pe := inlineProviderError(resp.StatusCode, raw); pe != nil {
				return v.Usage.toUsage(), resp.StatusCode, pe
			}
			return v.Usage.toUsage(), resp.StatusCode, errors.New("provider did not return an assistant Messages response")
		}
		w.WriteHeader(resp.StatusCode)
		_, err = w.Write(raw)
		return v.Usage.toUsage(), resp.StatusCode, err
	}
	w.WriteHeader(resp.StatusCode)
	sentError := false
	u, err := readMessagesStreamWithReport(resp.Body, searchReport(ctx), func(event messageEvent, frame []byte) error {
		if event.Type == "error" {
			sentError = true
		}
		if sentError && omitFailureResponse {
			_, err := io.WriteString(w, anthropicStreamError)
			return err
		}
		_, err := w.Write(frame)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		return err
	})
	if err != nil && !sentError {
		_, _ = io.WriteString(w, anthropicStreamError)
	}
	return u, resp.StatusCode, err
}

type messageEvent struct {
	Type    string `json:"type"`
	Message struct {
		Usage *anthropicUsage `json:"usage"`
	} `json:"message"`
	Usage *anthropicUsage `json:"usage"`
}

func readMessagesStream(r io.Reader, emit func(messageEvent, []byte) error) (pricing.Usage, error) {
	return readMessagesStreamWithReport(r, nil, emit)
}

func readMessagesStreamWithReport(r io.Reader, report *Exchange, emit func(messageEvent, []byte) error) (pricing.Usage, error) {
	var usage anthropicUsage
	err := readSSE(r, maxMessagesSSEFrameBytes, func(data, frame []byte) (bool, error) {
		report.observeStreamReceipt(ProtocolMessages, data)
		var e messageEvent
		if len(data) > 0 {
			if err := json.Unmarshal(data, &e); err != nil || e.Type == "" {
				return false, errors.New("invalid Messages event")
			}
			report.observeMessagesSearch(data)
			switch e.Type {
			case "message_start":
				usage.update(e.Message.Usage)
			case "message_delta", "error":
				usage.update(e.Usage)
			}
		}
		if err := emit(e, frame); err != nil {
			return false, err
		}
		if e.Type == "error" {
			return false, errors.New("provider returned a stream error")
		}
		return e.Type == "message_stop", nil
	})
	return usage.toUsage(), err
}

func postMessages(ctx context.Context, m *manifest.Manifest, body map[string]any, headers http.Header) (*http.Response, error) {
	b, err := json.Marshal(body)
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
	req.Header.Set("anthropic-version", firstNonEmpty(headers.Get("anthropic-version"), "2023-06-01"))
	if beta := headers.Get("anthropic-beta"); beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	return DoChannelRequest(m, req)
}

const anthropicStreamError = "event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"api_error\",\"message\":\"The model provider could not complete the request.\"}}\n\n"

type anthropicUsage struct {
	badInput, badOutput, badRead bool
	conflictingWrites            bool
	badTotal, badFive, badHour   bool               // a correction must cover the damaged field
	priorWrites                  *float64           // includes totals inferred from earlier frames
	InputTokens                  *float64           `json:"input_tokens"`
	OutputTokens                 *float64           `json:"output_tokens"`
	CacheReadTokens              *float64           `json:"cache_read_input_tokens"`
	CacheCreationTokens          *float64           `json:"cache_creation_input_tokens"`
	CacheCreation                cacheCreationUsage `json:"cache_creation"`
}

type cacheCreationUsage struct {
	FiveMinutes *float64 `json:"ephemeral_5m_input_tokens"`
	OneHour     *float64 `json:"ephemeral_1h_input_tokens"`
}

// A malformed optional breakdown must not invalidate the answer, its
// stream or any independent count. Keep the invalid mark across frames.
func (c *cacheCreationUsage) UnmarshalJSON(data []byte) error {
	var raw struct {
		Five json.RawMessage `json:"ephemeral_5m_input_tokens"`
		Hour json.RawMessage `json:"ephemeral_1h_input_tokens"`
	}
	invalid := -1.0
	if err := json.Unmarshal(data, &raw); err != nil {
		c.FiveMinutes, c.OneHour = &invalid, &invalid
		return nil
	}
	count := func(b json.RawMessage) *float64 {
		var n *float64
		if b != nil && json.Unmarshal(b, &n) != nil {
			return &invalid
		}
		return n
	}
	c.FiveMinutes, c.OneHour = count(raw.Five), count(raw.Hour)
	return nil
}

// A total can be reported directly or derived from both durations. Once
// known it must survive a malformed or smaller total in a later frame.
func (a *anthropicUsage) writeTotal() *float64 {
	if validCount(a.CacheCreationTokens) {
		return a.CacheCreationTokens
	}
	if a.CacheCreationTokens == nil {
		return a.CacheCreation.total()
	}
	return nil
}

func (c cacheCreationUsage) total() *float64 {
	if validCount(c.FiveMinutes) && validCount(c.OneHour) && *c.FiveMinutes+*c.OneHour <= maxExactTokens {
		sum := *c.FiveMinutes + *c.OneHour
		return &sum
	}
	return nil
}

// A separate cumulative total may stop arriving before the breakdown.
// Advance it from a complete new observation, or a change to one part
// of a previously reconciled split. Never repair a same-frame conflict.
func (a *anthropicUsage) mergeWriteTotal(before, frame *anthropicUsage) {
	previous := before.writeTotal()
	mergeUsageField(&a.priorWrites, previous)
	next := frame.CacheCreation.total()
	// Component maxima from different frames can accidentally add up to
	// the reported total. Check the provider's own numbers first.
	if frame.conflicts() {
		a.conflictingWrites = true
	} else if next != nil && *frame.CacheCreation.FiveMinutes == *a.CacheCreation.FiveMinutes &&
		*frame.CacheCreation.OneHour == *a.CacheCreation.OneHour &&
		(!validCount(a.CacheCreationTokens) || *next >= *a.CacheCreationTokens) {
		a.conflictingWrites = false
	}
	if frame.CacheCreationTokens != nil || a.CacheCreationTokens == nil {
		return
	}
	if next == nil && (frame.CacheCreation.FiveMinutes != nil || frame.CacheCreation.OneHour != nil) {
		if prior := before.CacheCreation.total(); prior != nil && previous != nil && *prior == *previous {
			next = a.CacheCreation.total()
		}
	}
	if next != nil {
		mergeReceiptCount(&a.CacheCreationTokens, next)
		if *next == *a.CacheCreationTokens {
			a.badTotal = false
		}
	}
}

func (a *anthropicUsage) conflicts() bool {
	if !validCount(a.CacheCreationTokens) {
		return false
	}
	total := *a.CacheCreationTokens
	five, hour := a.CacheCreation.FiveMinutes, a.CacheCreation.OneHour
	if validCount(five) && validCount(hour) {
		return *five+*hour != total
	}
	return validCount(five) && *five > total || validCount(hour) && *hour > total
}

// Keep each maximum even through damaged frames. Only an observation
// at least as large repairs that counter.
func mergeMessagesCount(dst **float64, n *float64, bad *bool) {
	if n == nil {
		return
	}
	mergeReceiptCount(dst, n)
	*bad = !validCount(n) || *bad && *n < **dst
}

// Stream usage events contain cumulative counts and can omit unchanged fields.
func (a *anthropicUsage) update(v *anthropicUsage) {
	if v == nil {
		return
	}
	before := *a
	mergeMessagesCount(&a.InputTokens, v.InputTokens, &a.badInput)
	mergeMessagesCount(&a.OutputTokens, v.OutputTokens, &a.badOutput)
	mergeMessagesCount(&a.CacheReadTokens, v.CacheReadTokens, &a.badRead)
	mergeMessagesCount(&a.CacheCreationTokens, v.CacheCreationTokens, &a.badTotal)
	mergeMessagesCount(&a.CacheCreation.FiveMinutes, v.CacheCreation.FiveMinutes, &a.badFive)
	mergeMessagesCount(&a.CacheCreation.OneHour, v.CacheCreation.OneHour, &a.badHour)
	a.mergeWriteTotal(&before, v)
}

func (a *anthropicUsage) toUsage() pricing.Usage {
	if a == nil {
		return nil
	}
	u := pricing.Usage{}
	// input_tokens excludes cache reads and writes; each has its own price.
	if !a.badInput && validCount(a.InputTokens) {
		u["input_tokens"] = *a.InputTokens
	}
	// The aggregate counts once towards context and quotas. The breakdown
	// selects the two write prices, independently of the requested lifetime.
	five, hour := a.CacheCreation.FiveMinutes, a.CacheCreation.OneHour
	total := a.writeTotal()
	if a.badTotal || a.badFive || a.badHour || a.conflictingWrites {
		u[pricing.InvalidCacheWrite] = 1
	}
	if a.priorWrites != nil && (total == nil || *total < *a.priorWrites) {
		total = a.priorWrites
		u[pricing.InvalidCacheWrite] = 1
	}
	if total != nil {
		u["cache_write_tokens"] = *total
	} else if a.CacheCreationTokens != nil && (five != nil || hour != nil) {
		u[pricing.InvalidCacheWrite] = 1
	}
	for key, n := range map[string]*float64{pricing.Write5m: five, pricing.Write1h: hour} {
		if validCount(n) {
			u[key] = *n
		} else if n != nil {
			u[pricing.InvalidCacheWrite] = 1
		}
	}
	// Keep the last known count as a lower bound, but do not settle a
	// damaged receipt as if the optional cache read had been omitted.
	validRead := validCount(a.CacheReadTokens)
	if validRead {
		u["cache_read_tokens"] = *a.CacheReadTokens
	}
	if a.badRead || a.CacheReadTokens != nil && !validRead {
		u[pricing.InvalidCacheRead] = 1
	}
	if !a.badOutput && validCount(a.OutputTokens) {
		u["output_tokens"] = *a.OutputTokens
	}
	if len(u) == 0 {
		return nil
	}
	return u
}

// A cumulative Messages snapshot can repair reads and writes independently.
// Pricing decides whether the reported quantities suffice for this route.
func clearRepairedCacheCounts(previous, snapshot pricing.Usage) {
	repaired := func(count, marker string) {
		_, reported := snapshot[count]
		_, invalid := snapshot[marker]
		if reported && !invalid {
			delete(previous, marker)
		}
	}
	repaired("cache_read_tokens", pricing.InvalidCacheRead)
	repaired("cache_write_tokens", pricing.InvalidCacheWrite)
}

// Chat, Responses and Gemini include cache reads in their prompt count.
// A damaged read leaves only the output count safe to report.
func usageWithInvalidCacheRead(u pricing.Usage, outputField string) (map[string]any, bool) {
	if _, invalid := u[pricing.InvalidCacheRead]; !invalid {
		return nil, false
	}
	if output, ok := u["output_tokens"]; ok {
		return map[string]any{outputField: output}, true
	}
	return nil, true
}

func messageUsage(u pricing.Usage) map[string]float64 {
	usage := make(map[string]float64, len(u))
	for k, v := range u {
		switch k {
		case pricing.Write5m, pricing.Write1h, pricing.InvalidCacheWrite, pricing.InvalidCacheRead:
			continue // billing metadata, never top-level Messages fields
		case "cache_read_tokens":
			if _, invalid := u[pricing.InvalidCacheRead]; invalid {
				continue // a lower bound for accounting, not a confirmed read
			}
			k = "cache_read_input_tokens"
		case "cache_write_tokens":
			k = "cache_creation_input_tokens"
		}
		usage[k] = v
	}
	return usage
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// Recorder captures a non-stream response for translation.
type Recorder struct {
	H      http.Header
	Status int
	Body   bytes.Buffer
}

// NewRecorder returns an empty recorder.
func NewRecorder() *Recorder { return &Recorder{H: http.Header{}, Status: 200} }

// Header implements http.ResponseWriter.
func (r *Recorder) Header() http.Header { return r.H }

// Write implements http.ResponseWriter.
func (r *Recorder) Write(p []byte) (int, error) { return r.Body.Write(p) }

// WriteHeader implements http.ResponseWriter.
func (r *Recorder) WriteHeader(code int) { r.Status = code }

// ErrCountTokensUnsupported indicates an Anthropic-compatible upstream does not
// expose a native /v1/messages/count_tokens endpoint (404/405/501).
var ErrCountTokensUnsupported = errors.New("provider does not implement count_tokens")

// ErrCountTokensMissing indicates the provider accepted the request but returned no count.
var ErrCountTokensMissing = errors.New("provider accepted count_tokens without returning input_tokens")

var allowedCountTokensFields = map[string]bool{
	"model":       true,
	"system":      true,
	"messages":    true,
	"tools":       true,
	"tool_choice": true,
	"thinking":    true,
}

func filterCountTokensBetaHeader(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, ",")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		tok := strings.TrimSpace(part)
		if tok == "" {
			continue
		}
		low := strings.ToLower(tok)
		if strings.HasPrefix(low, "files-api-") || strings.HasPrefix(low, "mcp-client-") || strings.HasPrefix(low, "code-execution-") {
			continue
		}
		kept = append(kept, tok)
	}
	return strings.Join(kept, ",")
}

// ProxyAnthropicCountTokens forwards an Anthropic /v1/messages/count_tokens
// request through Tollarch's credentialed egress choke point (DoChannelRequest),
// allowlisting safe top-level fields and rewriting the target model.
// A failure's usage is evidence of acceptance, separate from the requested count.
func ProxyAnthropicCountTokens(ctx context.Context, m *manifest.Manifest, upstreamModel string, body map[string]any, headers http.Header) (int64, pricing.Usage, http.Header, int, error) {
	wire := make(map[string]any, len(allowedCountTokensFields))
	for k, v := range body {
		if !allowedCountTokensFields[k] {
			continue
		}
		wire[k] = v
	}
	wire["model"] = upstreamModel
	b, err := json.Marshal(wire)
	if err != nil {
		return 0, nil, nil, 0, err
	}
	base := strings.TrimSuffix(strings.TrimRight(m.Upstream.URL, "/"), "/v1")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/v1/messages/count_tokens", bytes.NewReader(b))
	if err != nil {
		return 0, nil, nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if key := m.Secret("api_key"); key != "" {
		req.Header.Set("x-api-key", key)
	}
	req.Header.Set("anthropic-version", firstNonEmpty(headers.Get("anthropic-version"), "2023-06-01"))
	if beta := filterCountTokensBetaHeader(headers.Get("anthropic-beta")); beta != "" {
		req.Header.Set("anthropic-beta", beta)
	}
	resp, err := DoChannelRequest(m, req)
	if err != nil {
		return 0, nil, nil, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		usage, status, err := providerFailure(resp, NewRecorder(), true, (*anthropicUsage).toUsage)
		if len(usage) == 0 && !errors.Is(err, ErrAcceptanceUnknown) {
			switch status {
			case http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusNotImplemented:
				err = ErrCountTokensUnsupported
			}
		}
		return 0, usage, resp.Header, status, err
	}
	raw, readErr := readCompletion(resp.Body)
	if readErr != nil {
		return 0, nil, resp.Header, resp.StatusCode, readErr
	}
	var parsed struct {
		Type        string          `json:"type"`
		InputTokens *float64        `json:"input_tokens"`
		Error       json.RawMessage `json:"error"`
	}
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return 0, nil, resp.Header, resp.StatusCode, err
	}
	if parsed.Type == "error" || (len(parsed.Error) > 0 && string(parsed.Error) != "null") {
		return 0, nil, resp.Header, resp.StatusCode, errors.New("provider returned an error payload on count_tokens")
	}
	if parsed.InputTokens == nil {
		return 0, nil, resp.Header, resp.StatusCode, ErrCountTokensMissing
	}
	if !validCount(parsed.InputTokens) {
		return 0, nil, resp.Header, resp.StatusCode, errors.New("provider returned an invalid input_tokens count")
	}
	return int64(*parsed.InputTokens), nil, resp.Header, http.StatusOK, nil
}
