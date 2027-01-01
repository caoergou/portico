// Native Responses requests keep their structured inputs, tools and output events.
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

type responsesUsage struct {
	InputTokens  *float64 `json:"input_tokens"`
	InputDetails struct {
		Cached             *float64 `json:"cached_tokens"`
		CacheWrite         *float64 `json:"cache_write_tokens"`
		CacheCreationInput *float64 `json:"cache_creation_input_tokens"`
	} `json:"input_tokens_details"`
	OutputTokens *float64 `json:"output_tokens"`
}

func (u *responsesUsage) quantities() pricing.Usage {
	if u == nil {
		return nil
	}
	usage := openAIUsage{PromptTokens: u.InputTokens, CompletionTokens: u.OutputTokens}
	usage.PromptTokensDetails.CachedTokens = u.InputDetails.Cached
	usage.PromptTokensDetails.CacheWriteTokens = u.InputDetails.CacheWrite
	usage.PromptTokensDetails.CacheCreationInputTokens = u.InputDetails.CacheCreationInput
	return usage.toUsage()
}

func (u *responsesUsage) update(next *responsesUsage) {
	if next == nil {
		return
	}
	mergeUsageField(&u.InputTokens, next.InputTokens)
	mergeUsageField(&u.InputDetails.Cached, next.InputDetails.Cached)
	mergeUsageField(&u.InputDetails.CacheWrite, next.InputDetails.CacheWrite)
	mergeUsageField(&u.InputDetails.CacheCreationInput, next.InputDetails.CacheCreationInput)
	mergeUsageField(&u.OutputTokens, next.OutputTokens)
}

type responseObject struct {
	ID     string          `json:"id"`
	Status string          `json:"status"`
	Error  json.RawMessage `json:"error"`
	Usage  *responsesUsage `json:"usage"`
}

func (r responseObject) terminalError() error {
	if r.Status != "completed" || (len(r.Error) != 0 && string(r.Error) != "null") {
		return errors.New("provider did not complete the Responses request")
	}
	return nil
}

// ProxyResponses posts to the upstream's native /responses endpoint. A terminal
// incomplete or failed response is delivered as such and reported to the ledger.
func ProxyResponses(ctx context.Context, m *manifest.Manifest, upstreamModel string, body map[string]any, in http.Header, w http.ResponseWriter, omitFailureResponse bool) (pricing.Usage, int, error) {
	body["model"] = upstreamModel
	if _, ok := body["store"]; !ok {
		body["store"] = false
	}
	rwWarns, rwErr := ApplySupplierRequestRules(m, "openai-responses", upstreamModel, body)
	if rwErr != nil {
		return nil, http.StatusBadRequest, fmt.Errorf("%w: %w", ErrRequestTranslation, rwErr)
	}
	AddSupplierWarnings(w.Header(), rwWarns...)
	data, err := json.Marshal(body)
	if err != nil {
		return nil, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(m.Upstream.URL, "/")+"/responses", bytes.NewReader(data))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	stream, _ := body["stream"].(bool)
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	} else {
		req.Header.Set("Accept", "application/json")
	}
	if beta := in.Get("OpenAI-Beta"); beta != "" {
		req.Header.Set("OpenAI-Beta", beta)
	}
	setOpenAIUpstreamAuth(req, m)
	resp, err := channelRequest(m, req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	captureRequestID(w.Header(), resp.Header)
	if resp.StatusCode >= 300 || (stream && prepareStreamBody(resp)) {
		if !omitFailureResponse {
			w.Header().Set("Content-Type", "application/json")
		}
		return providerFailure(resp, w, omitFailureResponse, (*responsesUsage).quantities)
	}
	if stream {
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(resp.StatusCode)
		usage, err := relayResponsesWithHooks(searchReport(ctx), resp.Body, w, omitFailureResponse, m, upstreamModel)
		return usage, resp.StatusCode, err
	}
	raw, err := readCompletion(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	normRaw, embStatus, embErr := ApplySupplierStatus200Hooks(m, "openai-responses", upstreamModel, raw)
	if embErr != nil {
		writeEmbeddedStatusError(w, embStatus, omitFailureResponse)
		return nil, embStatus, embErr
	}
	raw = normRaw
	searchReport(ctx).observeResponsesSearch(raw)
	var object responseObject
	if err := json.Unmarshal(raw, &object); err != nil || object.ID == "" {
		if pe := inlineProviderError(resp.StatusCode, raw); pe != nil {
			return object.Usage.quantities(), resp.StatusCode, pe
		}
		return nil, resp.StatusCode, errors.New("invalid Responses object")
	}
	switch object.Status {
	case "completed", "incomplete", "failed", "cancelled":
	default:
		return object.Usage.quantities(), resp.StatusCode, errors.New("missing Responses terminal status")
	}
	err = object.terminalError()
	if err != nil && object.Status == "completed" {
		return object.Usage.quantities(), resp.StatusCode, err
	}
	if omitFailureResponse && object.Status == "failed" {
		raw, _ = json.Marshal(safeFailedResponse(object))
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	if _, writeErr := w.Write(raw); writeErr != nil {
		err = writeErr
	}
	return object.Usage.quantities(), resp.StatusCode, err
}

const responseErrorMessage = "The model provider could not complete the request."

func safeFailedResponse(r responseObject) map[string]any {
	return map[string]any{
		"id": r.ID, "object": "response", "status": "failed", "output": []any{},
		"error": map[string]string{"code": "server_error", "message": responseErrorMessage}, "usage": r.Usage,
	}
}

func responseErrorFrame(sequence int64) []byte {
	body, _ := json.Marshal(map[string]any{
		"type": "error", "sequence_number": sequence, "code": "server_error", "message": responseErrorMessage, "param": nil,
	})
	return []byte(fmt.Sprintf("event: error\ndata: %s\n\n", body))
}

func relayResponses(r io.Reader, w http.ResponseWriter, scrub bool) (pricing.Usage, error) {
	return relayResponsesWithHooks(nil, r, w, scrub, nil, "")
}

func relayResponsesWithHooks(report *Exchange, r io.Reader, w http.ResponseWriter, scrub bool, m *manifest.Manifest, upstreamModel string) (pricing.Usage, error) {
	var usage responsesUsage
	var nextSequence int64
	var sentTerminal bool
	fl, _ := w.(http.Flusher)
	send := func(frame []byte) error {
		_, err := w.Write(frame)
		if err == nil && fl != nil {
			fl.Flush()
		}
		return err
	}
	err := readSSE(r, 32<<20, func(data, frame []byte) (bool, error) {
		report.observeStreamReceipt(ProtocolResponses, data)
		if len(data) == 0 {
			return false, send(frame) // SSE comments and heartbeat frames
		}
		report.observeResponsesSearch(data)
		normData, normFrame, hookErr := ApplySupplierStreamFrameHooks(m, "openai-responses", upstreamModel, data, frame)
		if hookErr != nil {
			var event struct {
				Response responseObject `json:"response"`
			}
			if json.Unmarshal(data, &event) == nil {
				usage.update(event.Response.Usage)
			}
			return false, hookErr
		}
		data, frame = normData, normFrame
		var event struct {
			Type     string         `json:"type"`
			Sequence int64          `json:"sequence_number"`
			Response responseObject `json:"response"`
		}
		if json.Unmarshal(data, &event) != nil || event.Type == "" {
			return false, errors.New("invalid Responses event")
		}
		nextSequence = event.Sequence + 1
		for line := range bytes.SplitSeq(frame, []byte("\n")) {
			if name, ok := bytes.CutPrefix(line, []byte("event:")); ok && string(bytes.TrimSpace(name)) != event.Type {
				return false, errors.New("mismatched Responses event name")
			}
		}
		usage.update(event.Response.Usage)
		var terminalErr error
		switch event.Type {
		case "error":
			sentTerminal = true
			terminalErr = errors.New("provider returned a Responses stream error")
			if scrub {
				frame = responseErrorFrame(event.Sequence)
			}
		case "response.completed", "response.failed", "response.incomplete", "response.cancelled":
			if event.Response.ID == "" || event.Type != "response."+event.Response.Status {
				return false, errors.New("invalid Responses terminal event")
			}
			terminalErr = event.Response.terminalError()
			if terminalErr != nil && event.Response.Status == "completed" {
				return false, terminalErr
			}
			sentTerminal = true
			if scrub && event.Type == "response.failed" {
				b, _ := json.Marshal(map[string]any{
					"type": event.Type, "sequence_number": event.Sequence, "response": safeFailedResponse(event.Response),
				})
				frame = []byte(fmt.Sprintf("event: response.failed\ndata: %s\n\n", b))
			}
		}
		if err := send(frame); err != nil {
			return false, err
		}
		return sentTerminal, terminalErr
	})
	if err != nil && !sentTerminal {
		_ = send(responseErrorFrame(nextSequence))
	}
	return usage.quantities(), err
}
