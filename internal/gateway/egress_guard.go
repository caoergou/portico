package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/model"
)

const (
	secretDetected = "secret_detected"

	// GuardrailActionHeader reports the enforced GUARD1b action when a request
	// matches at least one guardrail rule (zero plaintext).
	GuardrailActionHeader = "X-Tollarch-Guardrail-Action"
	// GuardrailRedactedCountHeader reports the number of matched spans in the
	// request (zero plaintext).
	GuardrailRedactedCountHeader = "X-Tollarch-Redacted-Count"

	dryRunSandboxSeed = "tollarch:guardrails:dry-run-sandbox:v1"
)

// Only a built-in category can reach the caller, meter or hooks.
type egressSecret struct {
	category    string
	requestWide bool // the refusal does not depend on the selected deployment
}

func (s *egressSecret) Error() string { return secretDetected + ":" + s.category }

// secretInText looks for every kind of key, whatever the policy says. It is for
// model names and paths. Content is checked with the scanner of the policy.
func secretInText(text string) *egressSecret {
	return scanSecret(guardrails.Scanner{}, text)
}

func scanSecret(scanner guardrails.Scanner, text string) *egressSecret {
	if _, hit := scanner.Scan(text, guardrails.Block, 0); hit.Count != 0 {
		return &egressSecret{category: hit.Category}
	}
	return nil
}

// A wildcard alias can resolve a credential supplied as a model name. Keep
// routing and authorization on the resolved capability, even for refusals.
func recordedModelName(name string) string {
	if secretInText(name) != nil {
		return ""
	}
	return name
}

func secretInRequest(scanner guardrails.Scanner, asked string, body map[string]any) *egressSecret {
	// Gemini carries the caller's model name only in the URL.
	if hit := secretInText(asked); hit != nil {
		return hit
	}
	return secretInBody(scanner, body)
}

// secretInBody checks a link to a clip by itself: the key ID of its signer is no
// secret there.
func secretInBody(scanner guardrails.Scanner, body map[string]any) *egressSecret {
	rest, links := model.TakeClipLinks(body)
	for _, link := range links {
		if hit := scanSecret(scanner, model.WithoutSigner(link)); hit != nil {
			return hit
		}
	}
	return secretInInput(scanner, rest, true)
}

// Inspect decoded strings, including argument names and tool results. Checking
// serialized JSON alone misses escapes and can hide token boundaries.
func secretInInput(scanner guardrails.Scanner, value any, decodeJSON bool) *egressSecret {
	switch v := value.(type) {
	case string:
		if hit := scanSecret(scanner, v); hit != nil {
			return hit
		}
		// A tool can encode its arguments as JSON inside a JSON string.
		// Decode one extra layer only, without changing the forwarded value.
		if decodeJSON && strings.Contains(v, `\`) {
			text := strings.TrimSpace(v)
			if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
				var nested any
				dec := json.NewDecoder(strings.NewReader(text))
				dec.UseNumber()
				if dec.Decode(&nested) == nil {
					return secretInInput(scanner, nested, false)
				}
			}
		}
	case map[string]any:
		for name, item := range v {
			if hit := scanSecret(scanner, name); hit != nil {
				return hit
			}
			if hit := secretInInput(scanner, item, decodeJSON); hit != nil {
				return hit
			}
		}
	case []any:
		return secretInParts(scanner, v, decodeJSON)
	case []map[string]any: // Chat-to-Messages builds typed turns and blocks.
		return secretInParts(scanner, v, decodeJSON)
	}
	return nil
}

// Text blocks may be read as one string, even on a native route. Also
// check individual blocks so joining them cannot hide a token boundary.
func secretInParts[T any](scanner guardrails.Scanner, parts []T, decodeJSON bool) *egressSecret {
	var first string
	var joined strings.Builder
	for _, item := range parts {
		if hit := secretInInput(scanner, item, decodeJSON); hit != nil {
			return hit
		}
		part, _ := any(item).(map[string]any)
		text, _ := part["text"].(string)
		if text == "" {
			continue
		}
		if first == "" {
			first = text
			continue
		}
		if joined.Len() == 0 {
			joined.WriteString(first)
		}
		joined.WriteString(text)
	}
	if joined.Len() > 0 {
		return scanSecret(scanner, joined.String())
	}
	return nil
}

// Translation can join or decode fields. Check the source and every cached
// translation before the eligible pool can send its first attempt.
func (q *modelRequest) egressSecret(scanner guardrails.Scanner) *egressSecret {
	if hit := secretInRequest(scanner, q.asked, q.body); hit != nil {
		return hit
	}
	for _, body := range q.translated {
		if body != nil {
			if hit := secretInBody(scanner, body); hit != nil {
				return hit
			}
		}
	}
	return nil
}

// --- GUARD1b stateless reversible redaction & streaming restoration wiring ---

// GuardrailAuditMeta carries zero-plaintext audit metadata for request ledgers,
// traces, and structured logs. Raw secrets, placeholders, and custom pattern
// text never enter this struct.
type GuardrailAuditMeta struct {
	Action         guardrails.Action `json:"action"`
	RedactedCount  int               `json:"redacted_count"`
	RuleCategories []string          `json:"rule_categories,omitempty"`
	Blocked        bool              `json:"blocked"`
}

// BuildGuardrailAuditMeta converts a guardrails.RedactResult into an isolated,
// zero-plaintext audit payload.
func BuildGuardrailAuditMeta(res guardrails.RedactResult) GuardrailAuditMeta {
	meta := GuardrailAuditMeta{
		Action:        res.Action,
		RedactedCount: res.RedactedCount,
		Blocked:       res.Blocked,
	}
	if len(res.RuleCategories) > 0 {
		meta.RuleCategories = append([]string(nil), res.RuleCategories...)
	}
	return meta
}

// ApplyGuardrailHeaders attaches zero-plaintext guardrail response headers when
// at least one sensitive match was observed.
func ApplyGuardrailHeaders(h http.Header, res guardrails.RedactResult) {
	if h == nil || res.RedactedCount <= 0 {
		return
	}
	h.Set(GuardrailActionHeader, string(res.Action))
	h.Set(GuardrailRedactedCountHeader, strconv.Itoa(res.RedactedCount))
}

// ClearRestoreMap wipes all entries from a single-request in-memory RestoreMap
// and sets the caller's map pointer to nil so raw secrets are released promptly
// and cannot linger in memory or leak into logs.
func ClearRestoreMap(m *guardrails.RestoreMap) {
	if m == nil || *m == nil {
		return
	}
	clear(*m)
	*m = nil
}

// EgressGuard wraps GUARD1b policy enforcement (redact_restore, redact_only,
// audit, block) with HKDF-derived stateless placeholder generation for the
// gateway. It is immutable after construction and safe for concurrent use.
type EgressGuard struct {
	policy   guardrails.Policy
	redactor *guardrails.Redactor
	links    *guardrails.Redactor // for links to clips, which hold no personal data to replace
}

// NewEgressGuard constructs an EgressGuard by deriving a domain-separated
// HKDF-SHA256 guardrail key from sealingKey. For redact_restore and redact_only
// policies, sealingKey must be non-empty and non-zero.
func NewEgressGuard(
	policy guardrails.Policy,
	sealingKey []byte,
	extraDetectors ...guardrails.Detector,
) (*EgressGuard, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	needsKey := policy.Action == guardrails.ActionRedactRestore || policy.Action == guardrails.ActionRedactOnly
	var derivedKey []byte
	if needsKey || len(sealingKey) > 0 {
		var err error
		derivedKey, err = guardrails.DeriveGuardrailKey(sealingKey)
		if err != nil {
			return nil, err
		}
	}
	return NewEgressGuardWithDerivedKey(policy, derivedKey, extraDetectors...)
}

// NewEgressGuardWithDerivedKey constructs an EgressGuard using a pre-derived
// HKDF guardrail key (typically produced by guardrails.DeriveGuardrailKey).
func NewEgressGuardWithDerivedKey(
	policy guardrails.Policy,
	derivedKey []byte,
	extraDetectors ...guardrails.Detector,
) (*EgressGuard, error) {
	redactor, err := guardrails.NewRedactor(policy, derivedKey, extraDetectors...)
	if err != nil {
		return nil, err
	}
	forLinks := policy
	forLinks.Action, forLinks.EnablePII = guardrails.ActionAudit, false
	links, err := guardrails.NewRedactor(forLinks, derivedKey, extraDetectors...)
	if err != nil {
		return nil, err
	}
	return &EgressGuard{
		policy:   redactor.Policy(),
		redactor: redactor,
		links:    links,
	}, nil
}

// checkClipLinks looks for secrets in the links to clips. A link goes on as it
// was written or not at all, so a finding refuses the request, also under a
// policy that replaces secrets. Personal data in a link is left alone.
func (g *EgressGuard) checkClipLinks(principalID string, links model.ClipLinks) guardrails.RedactResult {
	found := guardrails.RedactResult{Action: g.policy.Action}
	for _, link := range links {
		_, _, res, err := g.links.Redact(principalID, []byte(model.WithoutSigner(link)))
		found = addFindings(found, res)
		found.Blocked = found.Blocked || err != nil || res.RedactedCount > 0 && g.policy.Action != guardrails.ActionAudit
	}
	return found
}

func addFindings(res, more guardrails.RedactResult) guardrails.RedactResult {
	res.RedactedCount += more.RedactedCount
	res.RuleCategories = mergeCategories(res.RuleCategories, more.RuleCategories)
	res.CategoryCounts = addCounts(res.CategoryCounts, more.CategoryCounts)
	return res
}

// secretScanner looks for the kinds of keys the active policy has not turned off.
func (g *Gateway) secretScanner() guardrails.Scanner {
	return g.EgressGuard().Policy().SecretScanner()
}

// Policy returns a copy of the active guardrail policy.
func (g *EgressGuard) Policy() guardrails.Policy {
	if g == nil || g.redactor == nil {
		return guardrails.Policy{}
	}
	return g.redactor.Policy()
}

// GuardOutboundJSON applies the configured GUARD1b policy to an outbound JSON
// request payload for principalID (e.g., tenant or member scope).
//
// When isPrivateChannel is true and policy.ExemptPrivateChannel is enabled, the
// payload is forwarded untouched without redaction or blocking.
//
// Callers receiving a non-nil restoreMap MUST keep it strictly in request
// memory and release it with ClearRestoreMap (or via EgressRestoreWriter Close)
// as soon as the response completes.
func (g *EgressGuard) GuardOutboundJSON(
	principalID string,
	rawJSON []byte,
	isPrivateChannel bool,
) ([]byte, guardrails.RestoreMap, guardrails.RedactResult, bool, error) {
	if g == nil || g.redactor == nil {
		return rawJSON, nil, guardrails.RedactResult{}, false, nil
	}
	if isPrivateChannel && g.policy.ExemptPrivateChannel {
		return rawJSON, nil, guardrails.RedactResult{Action: g.policy.Action}, false, nil
	}
	out, restoreMap, res, err := g.redactor.RedactJSON(principalID, rawJSON)
	if err != nil {
		ClearRestoreMap(&restoreMap)
		return nil, nil, res, false, err
	}
	if res.Blocked {
		ClearRestoreMap(&restoreMap)
		return nil, nil, res, true, nil
	}
	return out, restoreMap, res, false, nil
}

// GuardOutboundText applies the configured GUARD1b policy to a plain-text
// outbound payload for principalID.
func (g *EgressGuard) GuardOutboundText(
	principalID string,
	input []byte,
	isPrivateChannel bool,
) ([]byte, guardrails.RestoreMap, guardrails.RedactResult, bool, error) {
	if g == nil || g.redactor == nil {
		return input, nil, guardrails.RedactResult{}, false, nil
	}
	if isPrivateChannel && g.policy.ExemptPrivateChannel {
		return input, nil, guardrails.RedactResult{Action: g.policy.Action}, false, nil
	}
	out, restoreMap, res, err := g.redactor.Redact(principalID, input)
	if err != nil {
		ClearRestoreMap(&restoreMap)
		return nil, nil, res, false, err
	}
	if res.Blocked {
		ClearRestoreMap(&restoreMap)
		return nil, nil, res, true, nil
	}
	return out, restoreMap, res, false, nil
}

// RestoreResponseBody restores deterministic placeholders in a complete
// non-streaming response payload. Set jsonStringSafe=true for JSON payloads so
// restored multi-line or quote-containing secrets (e.g. PEM private keys)
// preserve valid JSON string syntax.
func RestoreResponseBody(body []byte, restoreMap guardrails.RestoreMap, jsonStringSafe bool) []byte {
	if len(body) == 0 || len(restoreMap) == 0 {
		return body
	}
	restorer := guardrails.NewStreamRestorer(restoreMap, guardrails.WithJSONStringSafe(jsonStringSafe))
	return restorer.RestoreBytes(body)
}

// EgressRestoreWriter wraps a downstream response/SSE io.Writer (such as
// http.ResponseWriter) and restores deterministic placeholders on the fly using
// JSON-string-safe escaping. Call Close when the stream ends to flush any
// trailing buffered bytes and securely clear the single-request RestoreMap.
type EgressRestoreWriter struct {
	dst            io.Writer
	restoreMap     guardrails.RestoreMap
	restorer       *guardrails.StreamRestorer
	sseDetected    int // 0=undecided, 1=sse, -1=non-sse
	sseLineBuf     []byte
	deltaRestorers map[string]*guardrails.StreamRestorer
	closed         bool
	mu             sync.Mutex
}

// NewEgressRestoreWriter returns a JSON-string-safe streaming restorer writer
// forwarding restored bytes into dst. When restoreMap is empty, Write passes
// through directly with zero buffering.
func NewEgressRestoreWriter(dst io.Writer, restoreMap guardrails.RestoreMap) *EgressRestoreWriter {
	w := &EgressRestoreWriter{
		dst:        dst,
		restoreMap: restoreMap,
	}
	if len(restoreMap) > 0 {
		w.restorer = guardrails.NewStreamRestorer(restoreMap, guardrails.WithJSONStringSafe(true))
	}
	return w
}

func (w *EgressRestoreWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return 0, io.ErrClosedPipe
	}
	if w.dst == nil {
		return 0, io.ErrShortWrite
	}
	if w.restorer == nil {
		return w.dst.Write(p)
	}
	if w.sseDetected == 0 {
		w.sseLineBuf = append(w.sseLineBuf, p...)
		trimmed := strings.TrimLeft(string(w.sseLineBuf), " \t\r\n")
		if len(trimmed) == 0 {
			return len(p), nil
		}
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			w.sseDetected = -1
			buf := w.sseLineBuf
			w.sseLineBuf = nil
			if err := w.writeThroughRestorerLocked(buf); err != nil {
				return 0, err
			}
			return len(p), nil
		}
		if strings.HasPrefix(trimmed, "data:") || strings.HasPrefix(trimmed, "event:") || strings.HasPrefix(trimmed, ":") {
			w.sseDetected = 1
			return len(p), w.drainSSELinesLocked(false)
		}
		if len(trimmed) >= 6 {
			w.sseDetected = -1
			buf := w.sseLineBuf
			w.sseLineBuf = nil
			if err := w.writeThroughRestorerLocked(buf); err != nil {
				return 0, err
			}
		}
		return len(p), nil
	}
	if w.sseDetected == 1 {
		w.sseLineBuf = append(w.sseLineBuf, p...)
		return len(p), w.drainSSELinesLocked(false)
	}
	if err := w.writeThroughRestorerLocked(p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *EgressRestoreWriter) writeThroughRestorerLocked(chunk []byte) error {
	out := w.restorer.Process(chunk)
	if len(out) > 0 {
		_, err := w.dst.Write(out)
		return err
	}
	return nil
}

func (w *EgressRestoreWriter) deltaSlotLocked(key string, jsonSafe bool) *guardrails.StreamRestorer {
	if w.deltaRestorers == nil {
		w.deltaRestorers = make(map[string]*guardrails.StreamRestorer)
	}
	sr := w.deltaRestorers[key]
	if sr == nil {
		sr = guardrails.NewStreamRestorer(w.restoreMap, guardrails.WithJSONStringSafe(jsonSafe))
		w.deltaRestorers[key] = sr
	}
	return sr
}

func (w *EgressRestoreWriter) drainSSELinesLocked(eof bool) error {
	for {
		nl := strings.IndexByte(string(w.sseLineBuf), '\n')
		if nl < 0 {
			if !eof || len(w.sseLineBuf) == 0 {
				return nil
			}
			line := w.sseLineBuf
			w.sseLineBuf = nil
			return w.processOneSSELineLocked(line)
		}
		line := w.sseLineBuf[:nl+1]
		w.sseLineBuf = w.sseLineBuf[nl+1:]
		if err := w.processOneSSELineLocked(line); err != nil {
			return err
		}
	}
}

func (w *EgressRestoreWriter) processOneSSELineLocked(line []byte) error {
	raw := string(line)
	if !strings.HasPrefix(raw, "data:") {
		return w.writeThroughRestorerLocked(line)
	}
	suffix := "\n"
	if strings.HasSuffix(raw, "\r\n") {
		suffix = "\r\n"
	} else if !strings.HasSuffix(raw, "\n") {
		suffix = ""
	}
	payload := strings.TrimSpace(strings.TrimPrefix(raw, "data:"))
	if payload == "" || payload == "[DONE]" || !strings.HasPrefix(payload, "{") {
		return w.writeThroughRestorerLocked(line)
	}
	if len(w.deltaRestorers) == 0 && !strings.Contains(payload, "<<") && !strings.Contains(payload, "u003c") {
		return w.writeThroughRestorerLocked(line)
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(payload), &obj); err != nil {
		return w.writeThroughRestorerLocked(line)
	}
	if w.rewriteSSEDeltaObjectLocked(obj) {
		rebuilt, err := json.Marshal(obj)
		if err == nil {
			return w.writeThroughRestorerLocked(append(append([]byte("data: "), rebuilt...), suffix...))
		}
	}
	return w.writeThroughRestorerLocked(line)
}

func (w *EgressRestoreWriter) rewriteSSEDeltaObjectLocked(obj map[string]any) bool {
	changed := false
	applySlot := func(m map[string]any, field, slot string, jsonSafe, flushNow bool) {
		val, hasStr := m[field].(string)
		if !hasStr && (!flushNow || w.deltaRestorers[slot] == nil) {
			return
		}
		sr := w.deltaSlotLocked(slot, jsonSafe)
		var out []byte
		if hasStr && val != "" {
			out = append(out, sr.Process([]byte(val))...)
		}
		if flushNow {
			out = append(out, sr.Flush()...)
			delete(w.deltaRestorers, slot)
		}
		if hasStr && string(out) != val {
			m[field] = string(out)
			changed = true
		}
	}

	// 1. OpenAI Chat Completions chunk: choices[i].delta.{content, tool_calls[j].function.arguments}
	if choices, ok := obj["choices"].([]any); ok {
		for i, item := range choices {
			cm, _ := item.(map[string]any)
			fin := cm["finish_reason"] != nil
			if delta, ok := cm["delta"].(map[string]any); ok {
				applySlot(delta, "content", "chat.c."+strconv.Itoa(i), false, fin)
				if tcs, ok := delta["tool_calls"].([]any); ok {
					for j, tc := range tcs {
						if fn, ok := tc.(map[string]any)["function"].(map[string]any); ok {
							applySlot(fn, "arguments", "chat.tc."+strconv.Itoa(i)+"."+strconv.Itoa(j), true, fin)
						}
					}
				}
			}
		}
	}
	// 2. Anthropic Messages SSE: content_block_delta / content_block_stop
	typ, _ := obj["type"].(string)
	idxKey := "0"
	if idx, ok := obj["index"].(float64); ok {
		idxKey = strconv.Itoa(int(idx))
	}
	if typ == "content_block_delta" {
		if delta, ok := obj["delta"].(map[string]any); ok {
			applySlot(delta, "text", "msg.t."+idxKey, false, false)
			applySlot(delta, "partial_json", "msg.j."+idxKey, true, false)
		}
	} else if typ == "content_block_stop" {
		delete(w.deltaRestorers, "msg.t."+idxKey)
		delete(w.deltaRestorers, "msg.j."+idxKey)
	}
	// 3. OpenAI Responses SSE: response.output_text.delta / response.function_call_arguments.delta
	if typ == "response.output_text.delta" {
		applySlot(obj, "delta", "resp.t", false, false)
	} else if typ == "response.function_call_arguments.delta" {
		applySlot(obj, "delta", "resp.a", true, false)
	}
	// 4. Gemini SSE: candidates[i].content.parts[j].text
	if cands, ok := obj["candidates"].([]any); ok {
		for i, item := range cands {
			cm, _ := item.(map[string]any)
			fin := cm["finishReason"] != nil
			if content, ok := cm["content"].(map[string]any); ok {
				if parts, ok := content["parts"].([]any); ok {
					for j, part := range parts {
						if pm, ok := part.(map[string]any); ok {
							applySlot(pm, "text", "gem.t."+strconv.Itoa(i)+"."+strconv.Itoa(j), false, fin)
						}
					}
				}
			}
		}
	}
	return changed
}

// Flush forwards a flush signal to the underlying writer if it implements
// http.Flusher. Partial placeholder prefixes remain buffered until completed or
// Close is called.
func (w *EgressRestoreWriter) Flush() {
	w.mu.Lock()
	dst := w.dst
	w.mu.Unlock()
	if f, ok := dst.(http.Flusher); ok {
		f.Flush()
	}
}

// Close flushes any remaining buffered bytes to dst and wipes the
// single-request RestoreMap from memory.
func (w *EgressRestoreWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.closed {
		return nil
	}
	w.closed = true

	var writeErr error
	if w.sseDetected == 1 && len(w.sseLineBuf) > 0 {
		writeErr = w.drainSSELinesLocked(true)
	} else if w.sseDetected == 0 && len(w.sseLineBuf) > 0 && w.restorer != nil {
		writeErr = w.writeThroughRestorerLocked(w.sseLineBuf)
		w.sseLineBuf = nil
	}
	if w.restorer != nil {
		if tail := w.restorer.Flush(); len(tail) > 0 && w.dst != nil {
			if _, err := w.dst.Write(tail); writeErr == nil {
				writeErr = err
			}
		}
	}
	if f, ok := w.dst.(http.Flusher); ok {
		f.Flush()
	}
	w.deltaRestorers = nil
	ClearRestoreMap(&w.restoreMap)
	w.restorer = nil
	return writeErr
}

// DryRunGuardrailResult is the pure in-memory preview returned to the admin
// sandbox. It never persists data, never returns a RestoreMap, and never uses
// or exposes a production sealing key.
type DryRunGuardrailResult struct {
	Preview        string            `json:"preview"`
	Action         guardrails.Action `json:"action"`
	RedactedCount  int               `json:"redacted_count"`
	RuleCategories []string          `json:"rule_categories,omitempty"`
	Blocked        bool              `json:"blocked"`
}

// DryRunEgressGuard evaluates policy against sample plain text or JSON purely
// in memory for the admin dry-run sandbox. A domain-separated ephemeral sandbox
// key is derived internally so real sealing keys are never required or leaked.
func DryRunEgressGuard(
	policy guardrails.Policy,
	principalID string,
	sample []byte,
	isJSON bool,
) (DryRunGuardrailResult, error) {
	if err := policy.Validate(); err != nil {
		return DryRunGuardrailResult{}, err
	}
	sandboxKey, err := guardrails.DeriveGuardrailKey([]byte(dryRunSandboxSeed))
	if err != nil {
		return DryRunGuardrailResult{}, err
	}
	guard, err := NewEgressGuardWithDerivedKey(policy, sandboxKey)
	if err != nil {
		return DryRunGuardrailResult{}, err
	}

	var (
		out        []byte
		restoreMap guardrails.RestoreMap
		res        guardrails.RedactResult
		blocked    bool
	)
	if isJSON {
		out, restoreMap, res, blocked, err = guard.GuardOutboundJSON(principalID, sample, false)
	} else {
		out, restoreMap, res, blocked, err = guard.GuardOutboundText(principalID, sample, false)
	}
	// Never retain or return raw secrets in dry-run output.
	ClearRestoreMap(&restoreMap)
	if err != nil {
		return DryRunGuardrailResult{}, err
	}

	meta := BuildGuardrailAuditMeta(res)
	preview := ""
	if !blocked && len(out) > 0 {
		preview = string(out)
	}
	return DryRunGuardrailResult{
		Preview:        preview,
		Action:         meta.Action,
		RedactedCount:  meta.RedactedCount,
		RuleCategories: meta.RuleCategories,
		Blocked:        blocked,
	}, nil
}
