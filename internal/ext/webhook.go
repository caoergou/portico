package ext

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// DefaultMaxWebhookResponseBytes bounds how many bytes a Ring 3 webhook adapter
// may read from an extension server response.
const DefaultMaxWebhookResponseBytes = 1 << 20 // 1 MiB

// ErrCircuitOpen is returned when a webhook endpoint's circuit breaker is open.
var ErrCircuitOpen = errors.New("ext: webhook circuit breaker open")

// WebhookConfig configures an egress-governed out-of-process HTTP/JSON adapter.
// Client MUST be supplied from Tollarch's INV-12 egress choke point; nil is
// rejected so Ring 3 adapters never fall back to http.DefaultClient.
type WebhookConfig struct {
	ID               string
	Endpoint         string
	Client           *http.Client
	Timeout          time.Duration
	Policy           FailurePolicy
	MaxResponseBytes int64
	FailureThreshold int
	Cooldown         time.Duration
	Headers          map[string]string
}

var forbiddenOutboundHeaders = map[string]struct{}{
	"authorization":       {},
	"x-api-key":           {},
	"x-goog-api-key":      {},
	"proxy-authorization": {},
}

func validateWebhookConfig(cfg WebhookConfig, defaultPolicy FailurePolicy) (WebhookConfig, *http.Client, error) {
	if cfg.ID == "" {
		return cfg, nil, errors.New("ext: webhook ID is required")
	}
	if cfg.Client == nil {
		return cfg, nil, fmt.Errorf("ext: webhook %q requires an injected egress *http.Client (INV-12)", cfg.ID)
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return cfg, nil, fmt.Errorf("ext: webhook %q has invalid endpoint URL %q", cfg.ID, cfg.Endpoint)
	}
	for k := range cfg.Headers {
		if _, banned := forbiddenOutboundHeaders[strings.ToLower(strings.TrimSpace(k))]; banned {
			return cfg, nil, fmt.Errorf("ext: webhook %q may not configure secret auth header %q (INV-07)", cfg.ID, k)
		}
	}
	cfg.Headers = maps.Clone(cfg.Headers)
	if cfg.Policy == "" {
		cfg.Policy = defaultPolicy
	}
	if !cfg.Policy.Valid() {
		return cfg, nil, fmt.Errorf("ext: webhook %q has invalid failure policy %q", cfg.ID, cfg.Policy)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = DefaultSyncTimeout
	}
	if cfg.Timeout < 0 || cfg.Timeout > MaxSyncTimeout {
		return cfg, nil, fmt.Errorf("ext: webhook %q timeout %s must be within (0, %s]", cfg.ID, cfg.Timeout, MaxSyncTimeout)
	}
	if cfg.MaxResponseBytes <= 0 {
		cfg.MaxResponseBytes = DefaultMaxWebhookResponseBytes
	}
	if cfg.FailureThreshold <= 0 {
		cfg.FailureThreshold = 5
	}
	if cfg.Cooldown <= 0 {
		cfg.Cooldown = 30 * time.Second
	}
	// Clone the http.Client struct to enforce redirect denial without mutating
	// the caller's shared egress client.
	safeClient := *cfg.Client
	safeClient.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	return cfg, &safeClient, nil
}

type circuitBreaker struct {
	mu        sync.Mutex
	failures  int
	threshold int
	cooldown  time.Duration
	openUntil time.Time
	now       func() time.Time
}

func newCircuitBreaker(threshold int, cooldown time.Duration) *circuitBreaker {
	return &circuitBreaker{
		threshold: threshold,
		cooldown:  cooldown,
		now:       time.Now,
	}
}

func (c *circuitBreaker) allow() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.openUntil.IsZero() {
		return true
	}
	if !c.now().Before(c.openUntil) {
		c.openUntil = time.Time{}
		return true
	}
	return false
}

func (c *circuitBreaker) record(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.failures = 0
		c.openUntil = time.Time{}
		return
	}
	c.failures++
	if c.failures >= c.threshold {
		c.openUntil = c.now().Add(c.cooldown)
	}
}

type webhookClient struct {
	cfg     WebhookConfig
	client  *http.Client
	breaker *circuitBreaker
}

func newWebhookClient(cfg WebhookConfig, defaultPolicy FailurePolicy) (*webhookClient, error) {
	validated, safeClient, err := validateWebhookConfig(cfg, defaultPolicy)
	if err != nil {
		return nil, err
	}
	return &webhookClient{
		cfg:     validated,
		client:  safeClient,
		breaker: newCircuitBreaker(validated.FailureThreshold, validated.Cooldown),
	}, nil
}

func (w *webhookClient) postJSON(ctx context.Context, payload any, out any) error {
	if !w.breaker.allow() {
		return ErrCircuitOpen
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("ext: marshal webhook payload: %w", err)
	}
	reqCtx, cancel := context.WithTimeout(ctx, w.cfg.Timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, w.cfg.Endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("ext: build webhook request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range w.cfg.Headers {
		req.Header.Set(k, v)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		w.breaker.record(err)
		return fmt.Errorf("ext: webhook %q request failed: %w", w.cfg.ID, err)
	}
	defer resp.Body.Close()

	limited := io.LimitReader(resp.Body, w.cfg.MaxResponseBytes+1)
	raw, readErr := io.ReadAll(limited)
	if readErr != nil {
		w.breaker.record(readErr)
		return fmt.Errorf("ext: webhook %q read body: %w", w.cfg.ID, readErr)
	}
	if int64(len(raw)) > w.cfg.MaxResponseBytes {
		err := fmt.Errorf("ext: webhook %q response exceeded %d bytes", w.cfg.ID, w.cfg.MaxResponseBytes)
		w.breaker.record(err)
		return err
	}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		err := fmt.Errorf("ext: webhook %q redirect blocked (status %d)", w.cfg.ID, resp.StatusCode)
		w.breaker.record(err)
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		err := fmt.Errorf("ext: webhook %q returned HTTP %d", w.cfg.ID, resp.StatusCode)
		w.breaker.record(err)
		return err
	}
	w.breaker.record(nil)
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("ext: webhook %q decode response: %w", w.cfg.ID, err)
		}
	}
	return nil
}

// WebhookAuthzNarrow implements Stage 1 AuthzNarrow over HTTP/JSON.
type WebhookAuthzNarrow struct {
	wc *webhookClient
}

// NewWebhookAuthzNarrow creates a validated WebhookAuthzNarrow adapter.
func NewWebhookAuthzNarrow(cfg WebhookConfig) (*WebhookAuthzNarrow, error) {
	wc, err := newWebhookClient(cfg, FailClosed)
	if err != nil {
		return nil, err
	}
	return &WebhookAuthzNarrow{wc: wc}, nil
}

// HookMeta returns the adapter's mandatory metadata.
func (w *WebhookAuthzNarrow) HookMeta() HookMeta {
	return HookMeta{ID: w.wc.cfg.ID, Policy: w.wc.cfg.Policy, Timeout: w.wc.cfg.Timeout}
}

// NarrowAuthz sends non-secret authorization context to the external policy server.
func (w *WebhookAuthzNarrow) NarrowAuthz(ctx context.Context, req AuthzRequest) (AuthzDecision, error) {
	var dec AuthzDecision
	if err := w.wc.postJSON(ctx, req, &dec); err != nil {
		return AuthzDecision{Allowed: false}, err
	}
	return dec, nil
}

// WebhookInputGuard implements Stage 2 InputGuard over HTTP/JSON with
// Copy-on-Write raw byte preservation.
type WebhookInputGuard struct {
	wc *webhookClient
}

// NewWebhookInputGuard creates a validated WebhookInputGuard adapter.
func NewWebhookInputGuard(cfg WebhookConfig) (*WebhookInputGuard, error) {
	wc, err := newWebhookClient(cfg, FailClosed)
	if err != nil {
		return nil, err
	}
	return &WebhookInputGuard{wc: wc}, nil
}

// HookMeta returns the adapter's mandatory metadata.
func (w *WebhookInputGuard) HookMeta() HookMeta {
	return HookMeta{ID: w.wc.cfg.ID, Policy: w.wc.cfg.Policy, Timeout: w.wc.cfg.Timeout}
}

type webhookInputGuardPayload struct {
	RequestID  string          `json:"request_id"`
	UserID     string          `json:"user_id"`
	Capability string          `json:"capability"`
	Model      string          `json:"model,omitempty"`
	Body       json.RawMessage `json:"body"`
}

// InspectInput posts the request to the external guardrail service. If the
// response sets modified=false, the caller keeps its untouched RawBody slice.
func (w *WebhookInputGuard) InspectInput(ctx context.Context, req InputGuardRequest) (InputGuardResult, error) {
	var res InputGuardResult
	payload := webhookInputGuardPayload{
		RequestID:  req.RequestID,
		UserID:     req.UserID,
		Capability: req.Capability,
		Model:      req.Model,
		Body:       json.RawMessage(req.RawBody),
	}
	if err := w.wc.postJSON(ctx, payload, &res); err != nil {
		return InputGuardResult{}, err
	}
	if !res.Modified {
		res.Body = nil
	}
	return res, nil
}

// WebhookMeterSink implements Stage 7 MeterSink over HTTP/JSON (always FailOpen).
type WebhookMeterSink struct {
	wc *webhookClient
}

// NewWebhookMeterSink creates a validated WebhookMeterSink adapter.
func NewWebhookMeterSink(cfg WebhookConfig) (*WebhookMeterSink, error) {
	cfg.Policy = FailOpen
	wc, err := newWebhookClient(cfg, FailOpen)
	if err != nil {
		return nil, err
	}
	return &WebhookMeterSink{wc: wc}, nil
}

// ID returns the sink identifier.
func (w *WebhookMeterSink) ID() string { return w.wc.cfg.ID }

// Emit posts a single content-free MeterEvent to the external webhook endpoint.
func (w *WebhookMeterSink) Emit(ctx context.Context, ev MeterEvent) error {
	return w.wc.postJSON(ctx, ev, nil)
}
