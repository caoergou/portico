package model

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/provider"
)

// ProviderError is a complete, parseable error answer from a provider (either a
// non-2xx HTTP status or a documented HTTP 200 inline error envelope). It
// carries only structured error identity and fixed classification tokens so the
// gateway can classify the failure. The raw message text is never kept: it may
// echo request content (INV-07, INV-11).
type ProviderError struct {
	Status int
	// Type is error.type (OpenAI, Anthropic, Kimi style) or, when absent,
	// error.status (Google RPC style, for example "UNAVAILABLE").
	Type string
	// Code is error.code when it is a string or provider integer code, a Google
	// RPC ErrorInfo reason, or a top-level string "code" (DashScope native style).
	// A code equal to the HTTP status, as a number or a string, repeats the status
	// line and is ignored.
	Code string
	// Param is error.param (OpenAI style, e.g. "model", "max_tokens", "max_completion_tokens").
	Param string
	// NamedFields lists the known request fields an unsupported_parameter message
	// names when Param is empty. It is for logs only and never affects classification.
	NamedFields string
	// BaseCode is base_resp.status_code when non-zero (MiniMax inline envelope).
	BaseCode int
	// Phrase is a fixed documented phrase token matched transiently before the
	// upstream message text is discarded.
	Phrase provider.FailurePhrase
}

func (e *ProviderError) Error() string { return fmt.Sprintf("upstream %d", e.Status) }

// Signal returns the non-echoing classification inputs for provider.ClassifyFailure.
func (e *ProviderError) Signal() provider.FailureSignal {
	if e == nil {
		return provider.FailureSignal{}
	}
	return provider.FailureSignal{
		Status:   e.Status,
		Type:     e.Type,
		Code:     e.Code,
		Param:    e.Param,
		BaseCode: e.BaseCode,
		Phrase:   e.Phrase,
	}
}

// knownFields are the public request fields an unsupported_parameter message may
// name. Only these fixed values are ever kept from the message.
var knownFields = strings.Fields(`
	background context_management conversation frequency_penalty include input instructions
	logit_bias logprobs max_completion_tokens max_output_tokens max_tokens max_tool_calls messages
	metadata modalities model moderation n parallel_tool_calls prediction presence_penalty
	previous_response_id prompt prompt_cache_key prompt_cache_options prompt_cache_retention
	reasoning reasoning.context reasoning.effort reasoning.generate_summary reasoning.mode
	reasoning.summary reasoning_effort response_format safety_identifier seed service_tier stop
	store stream stream_options temperature text text.format text.verbosity tool_choice tools
	top_logprobs top_p truncation user verbosity`)

// fieldMention matches a quoted name, or the name that follows "parameter:".
var fieldMention = regexp.MustCompile("['\"`]([a-z][a-z0-9_.]*)['\"`]|parameters?: ([a-z][a-z0-9_.]*)")

// knownFieldsIn returns the known request fields named in msg, in order and
// joined by commas: a message may name the refused field and its replacement.
// It returns the listed constants, so no part of msg stays referenced.
func knownFieldsIn(msg string) string {
	var names []string
	for _, m := range fieldMention.FindAllStringSubmatch(msg, -1) {
		i := slices.Index(knownFields, strings.TrimRight(m[1]+m[2], "."))
		if i >= 0 && !slices.Contains(names, knownFields[i]) {
			names = append(names, knownFields[i])
		}
	}
	return strings.Join(names, ",")
}

// newProviderError reads the error identity from a failure body. A body that is
// not JSON, or an array whose first element names no error, gives empty fields.
func newProviderError(status int, body []byte) *ProviderError {
	e := &ProviderError{Status: status}
	envelope, ok := decodeFailureEnvelope(body)
	if !ok {
		return e
	}
	var inner map[string]json.RawMessage
	_ = json.Unmarshal(envelope["error"], &inner)
	e.Type = jsonString(inner["type"], status)
	if e.Type == "" {
		e.Type = jsonString(inner["status"], status)
	}
	e.Param = jsonString(inner["param"], status)
	e.Code = jsonCode(inner["code"], status)
	if e.Code == "" && inner != nil {
		e.Code = googleRPCReason(inner["details"], status)
	}
	if e.Code == "" && inner == nil {
		e.Code = jsonCode(envelope["code"], status)
	}

	var baseResp struct {
		StatusCode int    `json:"status_code"`
		StatusMsg  string `json:"status_msg"`
	}
	if rawBase, hasBase := envelope["base_resp"]; hasBase && json.Unmarshal(rawBase, &baseResp) == nil && baseResp.StatusCode != 0 {
		e.BaseCode = baseResp.StatusCode
	}

	// Transiently inspect message strings to extract a fixed FailurePhrase enum,
	// then discard the raw strings so they never leave this stack frame.
	for _, candidate := range []json.RawMessage{inner["message"], envelope["message"], envelope["error"]} {
		var msg string
		if len(candidate) > 0 && json.Unmarshal(candidate, &msg) == nil && msg != "" {
			if e.Param == "" && e.NamedFields == "" && e.Code == "unsupported_parameter" {
				e.NamedFields = knownFieldsIn(msg)
			}
			if phr := provider.ExtractFailurePhrase(msg); phr != provider.PhraseNone {
				e.Phrase = phr
				break
			}
		}
	}
	if e.Phrase == provider.PhraseNone && baseResp.StatusMsg != "" {
		e.Phrase = provider.ExtractFailurePhrase(baseResp.StatusMsg)
	}
	return e
}

func decodeFailureEnvelope(body []byte) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, []byte("\xef\xbb\xbf")))
	if len(trimmed) == 0 {
		return nil, false
	}
	var envelope map[string]json.RawMessage
	if json.Unmarshal(trimmed, &envelope) == nil && envelope != nil {
		return envelope, true
	}
	var list []map[string]json.RawMessage
	if json.Unmarshal(trimmed, &list) == nil && len(list) > 0 && list[0] != nil {
		return list[0], true
	}
	return nil, false
}

func googleRPCReason(raw json.RawMessage, status int) string {
	if len(raw) == 0 {
		return ""
	}
	var details []struct {
		Reason string `json:"reason"`
	}
	if json.Unmarshal(raw, &details) != nil {
		return ""
	}
	for _, d := range details {
		if d.Reason != "" && d.Reason != strconv.Itoa(status) {
			return d.Reason
		}
	}
	return ""
}

// jsonString reads a JSON string. A string equal to the answer's HTTP status
// ("503" on a 503) names nothing beyond the status line and reads as empty; any
// other value, digits included, is kept.
func jsonString(raw json.RawMessage, status int) string {
	var s string
	if json.Unmarshal(raw, &s) != nil || s == strconv.Itoa(status) {
		return ""
	}
	return s
}

// jsonCode reads a JSON string or integer error code when it differs from the
// HTTP status code.
func jsonCode(raw json.RawMessage, status int) string {
	if s := jsonString(raw, status); s != "" {
		return s
	}
	var n int64
	if len(raw) > 0 && raw[0] != '"' && json.Unmarshal(raw, &n) == nil {
		s := strconv.FormatInt(n, 10)
		if s != strconv.Itoa(status) {
			return s
		}
	}
	return ""
}

// hasInlineBaseRespError reports whether an HTTP 200 JSON body carries a
// non-zero base_resp.status_code (MiniMax inline failure envelope).
func hasInlineBaseRespError(raw []byte) bool {
	var env struct {
		BaseResp *struct {
			StatusCode int `json:"status_code"`
		} `json:"base_resp"`
	}
	return json.Unmarshal(raw, &env) == nil && env.BaseResp != nil && env.BaseResp.StatusCode != 0
}

// inlineProviderError extracts a *ProviderError from an HTTP 200 JSON payload
// when the payload explicitly carries an inline error envelope (error,
// type:"error", or non-zero base_resp.status_code). Plain malformed or empty
// completions return nil so they keep their generic completion error.
func inlineProviderError(status int, raw []byte) *ProviderError {
	var env struct {
		Type     string          `json:"type"`
		Error    json.RawMessage `json:"error"`
		BaseResp *struct {
			StatusCode int `json:"status_code"`
		} `json:"base_resp"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return nil
	}
	hasErr := (len(env.Error) > 0 && string(bytes.TrimSpace(env.Error)) != "null") ||
		env.Type == "error" ||
		(env.BaseResp != nil && env.BaseResp.StatusCode != 0)
	if !hasErr {
		return nil
	}
	return newProviderError(status, raw)
}

func isJSONMediaType(contentType string) bool {
	media, _, _ := strings.Cut(contentType, ";")
	media = strings.TrimSpace(strings.ToLower(media))
	return media == "application/json" || strings.HasSuffix(media, "+json")
}

// prepareStreamBody checks whether a 2xx response to a streaming request is
// actually an inline application/json body (for example MiniMax returning
// {"base_resp":{"status_code":1008,...}} with HTTP 200 instead of SSE frames)
// without consuming any bytes from resp.Body.
func prepareStreamBody(resp *http.Response) bool {
	if resp == nil || resp.Body == nil || !isJSONMediaType(resp.Header.Get("Content-Type")) {
		return false
	}
	br := bufio.NewReaderSize(resp.Body, 4096)
	orig := resp.Body
	resp.Body = struct {
		io.Reader
		io.Closer
	}{Reader: br, Closer: orig}
	peek, _ := br.Peek(64)
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(peek, []byte("\xef\xbb\xbf")))
	return len(trimmed) > 0 && trimmed[0] == '{'
}
