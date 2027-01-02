package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

var errProbeCanceled = errors.New("The probe was canceled.")

var errProbeMissingCompletion = errors.New("The provider did not return an assistant text completion within the probe's 64-token limit.")

// A probe tests the saved deployment, including staged (disabled) channels,
// without publishing it or accepting arbitrary prompts from the caller.
func (g *Gateway) handleProbeChannel(w http.ResponseWriter, r *http.Request) {
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
		writeJSON(w, http.StatusUnsupportedMediaType, map[string]any{"error": map[string]string{"type": "invalid_request", "message": "Send the probe as application/json."}})
		return
	}
	// The body holds nothing that is used, but a test costs money.
	if err := readToEnd(r.Body); err != nil {
		g.failBody(w, r, "", badRequestCause("Send a valid JSON request body.", err), writeErr)
		return
	}
	for _, channel := range g.channels.snapshot() {
		if channel.ID != r.PathValue("id") {
			continue
		}
		if err := provider.CheckCredentialOrigin(channel.CredentialEnv, channel.BaseURL); err != nil {
			writeErr(w, badRequestCause("Use an endpoint that matches the configured credential.", err))
			return
		}
		if err := channel.checkProxy(); err != nil {
			writeErr(w, badRequestCause("Select a proxy that is ready to use.", err))
			return
		}
		if !channel.configured() {
			writeErr(w, badRequestHint("Configure the provider credential before testing."))
			return
		}
		if g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		g.probeChannel(w, r, channel)
		return
	}
	writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"type": "not_found", "message": "Channel not found."}})
}

// newProbeCall starts the record of an administrator's test of a route.
func newProbeCall(ctx context.Context, c Channel) *Call {
	return &Call{
		RequestID: newID(), Principal: principalFrom(ctx), Client: recordedClient(ctx), Started: time.Now(),
		RequestedModel: c.PublicModel, Capability: meter.ProbeCapability + c.ID,
		tested: meter.TestedRoute,
	}
}

func (g *Gateway) probeChannel(w http.ResponseWriter, r *http.Request, channel Channel) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	call := newProbeCall(ctx, channel)
	w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
	// The admin role authorizes the probe even before the model is published.
	// Organization quotas and budgets still apply to this inference request.
	if err := g.Bus.Serial(ctx, hooks.QuotaReserve, call); err != nil {
		call.Status, call.Err = "denied", err.Error()
		g.Bus.Emit(ctx, hooks.MeterRecord, call)
		writeErr(w, err)
		return
	}
	result, code, err := g.runProbe(ctx, channel, call, false)
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, code, result)
}

// Connectivity probes check only the shape of the reply. Feature probes keep
// the restore map until their local verifier has received the answer.
func (g *Gateway) guardProbe(ctx context.Context, q *modelRequest, c candidate) (*modelRequest, []string, error) {
	out, restore, guard, err := g.guardModelAttempt(ctx, principalFrom(ctx), q, c)
	ClearRestoreMap(&restore)
	return out, combineAttemptWarnings(nil, guard), err
}

// A local refusal is evidence about the request, never the provider.
func (g *Gateway) denyProbe(ctx context.Context, call *Call, err error) error {
	call.Status, call.Err = "denied", err.Error()
	call.microdollars, call.priceSource = new(int64), priceNoEgress
	if g.finishProbeCall(ctx, call) != nil {
		return errLedgerUnavailable
	}
	return err
}

// priceProbe prices a test request with the resolver used for routed traffic.
func (g *Gateway) priceProbe(ctx context.Context, call *Call, channel Channel, usage pricing.Usage) {
	c := candidate{
		m:               channel.manifest(),
		upstream:        channel.UpstreamModel,
		baseModel:       channel.BaseModel,
		revision:        max(channel.Revision, 1),
		rateCard:        channel.RateCard,
		accountRateCard: channel.accountPrice,
		listed:          channel.listed,
		billingPolicy:   channel.billingPolicy,
		officialPrice:   channel.OfficialPrice,
		priceOpen:       channel.priceOpen,
	}
	call.Plugin, call.UpstreamModel = c.m.ID, channel.UpstreamModel
	if usage == nil {
		return
	}
	rates := g.resolveAttemptRates(c, g.describeChannelDestination(channel).CatalogID)
	call.Dims, call.microdollars, call.currency, call.priceSource, call.costPending = priceAttempt(c, rates.at(g.router().nowTime()), usage)
	call.Dims, call.microdollars, call.currency = g.settleCurrency(ctx, call, call.Dims, call.microdollars, call.currency)
}

// runProbe executes one bounded modality-aware probe and records it. It never
// writes an HTTP response, so batch publishing can run several probes in
// parallel and collect independent results. A draft carries settings that are
// not saved, so its outcome says nothing about the saved route's health.
func (g *Gateway) runProbe(ctx context.Context, channel Channel, call *Call, draft bool) (map[string]any, int, error) {
	// An explicit administrator test can precede distribution approval,
	// but cannot override a provider restriction on this endpoint.
	if restrictedEndpoint(channel) || !g.allowsPresetProbe(ctx, channel) {
		return nil, 0, g.denyProbe(ctx, call, access.ErrNotEntitled)
	}
	spec := g.resolveModalityProbe(channel)
	sendCtx, exchange := model.ObserveExchange(ctx, true) // every probe sends a fixed prompt
	outcome := spec.Probe(sendCtx, g, channel)
	if outcome.guardErr != nil {
		return nil, 0, g.denyProbe(ctx, call, outcome.guardErr)
	}
	usage, status, err := outcome.Usage, outcome.Status, outcome.Err
	sent := time.Since(call.Started)

	rawStatus, rawErr := status, err
	addressBlocked := errors.Is(err, model.ErrBlockedAddress)
	code := http.StatusOK
	if errors.Is(err, errProbeMissingCompletion) {
		code = http.StatusBadGateway
	} else if err != nil {
		code, err = probeFailure(ctx, status, err)
	}
	if channel.Enabled && !addressBlocked && !draft {
		probeStatus := rawStatus
		if code != http.StatusOK && probeStatus >= 200 && probeStatus < 300 {
			probeStatus = http.StatusBadGateway
		}
		g.router().finishAttempt(g, channel.ConnectionID, channel.ID, channel.Revision, g.channelRuntimeTag(channel), false, probeStatus, rawErr, "", errors.Is(ctx.Err(), context.Canceled), healthTrigger{requestID: call.RequestID})
	}
	// Store the sanitized result. Headers and transport errors may contain
	// credentials or deployment details; the provider's message is cleaned.
	g.priceProbe(ctx, call, channel, usage)
	g.recordProbeAttempt(ctx, call, channel, exchange, outcome, err != nil, sent)
	// The status shown next reads this record, so wait for it.
	ack := make(chan error, 1)
	call.ledgerAck = ack
	g.finish(ctx, call, nil, "", nil, err)
	<-ack
	result := map[string]any{
		"request_id": call.RequestID, "channel_id": channel.ID, "revision": channel.Revision,
		"protocol": channel.Protocol, "upstream_model": channel.UpstreamModel,
		"modality": spec.Modality, "probe_mode": outcome.ProbeMode,
		"elapsed_ms": time.Since(call.Started).Milliseconds(), "usage": usage,
	}
	if err != nil {
		errType := "probe_failed"
		if addressBlocked {
			errType = "egress_address_blocked"
		}
		result["error"] = map[string]string{"type": errType, "message": err.Error()}
		if answered := providerHTTPStatus(ctx, rawStatus, rawErr); answered != 0 {
			result["http_status"] = answered
		}
	}
	return result, code, nil
}

// recordProbeAttempt keeps what happened on the wire, so a failed test can be
// explained from its record. A test that needed no call records no attempt.
func (g *Gateway) recordProbeAttempt(ctx context.Context, call *Call, channel Channel, exchange *model.Exchange, outcome ModalityProbeOutcome, failed bool, sent time.Duration) {
	status, err := outcome.Status, outcome.Err
	facts := exchange.Facts()
	if !failed && facts.Endpoint == "" {
		return
	}
	m := channel.manifest()
	cand := candidate{m: m, upstream: channel.UpstreamModel, baseModel: channel.BaseModel, revision: channel.Revision,
		connectionID: channel.ConnectionID, deploymentID: channel.ID, providerID: channel.providerID}
	supplierID, supplierName := g.describeChannelDestination(channel).recordedSupplier(cand)
	egress := channel.Proxy
	if egress == "" {
		egress = "system"
	}
	attempt := meter.Attempt{
		ID: newID(), SupplierID: supplierID, SupplierName: supplierName, ConnectionID: channel.ConnectionID, DeploymentID: channel.ID,
		Revision: channel.Revision, Plugin: m.ID, UpstreamModel: channel.UpstreamModel, Protocol: channel.Protocol, Egress: egress,
		Status: "ok", HTTPStatus: facts.Status, LatencyMS: sent.Milliseconds(), Dims: call.Dims, Test: true,
		Warnings: outcome.warnings,
	}
	if failed {
		attempt.Status = "error"
		if errors.Is(err, model.ErrAcceptanceUnknown) || facts.Status >= 500 {
			attempt.Status = "unknown"
		}
		if errors.Is(err, model.ErrProxyNotReached) {
			attempt.EgressFailure = "proxy_unreachable"
		}
		var answer *model.ProviderError
		if !errors.As(err, &answer) {
			if pe := exchange.ProviderError(); pe != nil {
				err = pe
			}
		}
		attempt.FailureClass = string(classifyAttemptFailure(channel.providerID, status, err))
		attempt.ProviderMessage = cleanProviderMessage(exchange.ProviderMessage(), m.Secret("api_key"))
	}
	g.addAttempt(call, attempt, exchange, err, errors.Is(ctx.Err(), context.Canceled))
}

// providerHTTPStatus returns the status the provider answered with, or 0 when it
// gave none. The model client also uses 502 for its own failures.
func providerHTTPStatus(ctx context.Context, status int, err error) int {
	var answer *model.ProviderError
	if errors.As(err, &answer) {
		return answer.Status
	}
	var netErr net.Error
	if ctx.Err() != nil || errors.As(err, &netErr) || errors.Is(err, errProbeRetired) || errors.Is(err, model.ErrBlockedAddress) ||
		errors.Is(err, model.ErrProviderNotReached) || errors.Is(err, model.ErrAcceptanceUnknown) || status == http.StatusBadGateway {
		return 0
	}
	return status
}

func probeHasText(protocol string, raw []byte) bool {
	var response struct {
		Role    string
		Type    string
		Content []struct{ Type, Text string }
		Output  []struct {
			Type, Role string
			Content    []struct{ Type, Text string }
		}
		Choices []struct {
			Message struct{ Role, Content string }
		}
	}
	if json.Unmarshal(raw, &response) != nil {
		return false
	}
	if protocol == "openai-responses" {
		for _, item := range response.Output {
			if item.Type == "message" && item.Role == "assistant" {
				for _, block := range item.Content {
					if block.Type == "output_text" && strings.TrimSpace(block.Text) != "" {
						return true
					}
				}
			}
		}
		return false
	}
	if protocol == "anthropic" {
		if response.Role == "assistant" && response.Type == "message" {
			for _, block := range response.Content {
				if block.Type == "text" && strings.TrimSpace(block.Text) != "" {
					return true
				}
			}
		}
		return false
	}
	if protocol == "gemini" {
		var geminiResp struct {
			Candidates []struct {
				Content struct {
					Parts []struct {
						Text    string `json:"text"`
						Thought bool   `json:"thought"`
					} `json:"parts"`
				} `json:"content"`
			} `json:"candidates"`
		}
		if json.Unmarshal(raw, &geminiResp) != nil {
			return false
		}
		for _, cand := range geminiResp.Candidates {
			for _, part := range cand.Content.Parts {
				if !part.Thought && strings.TrimSpace(part.Text) != "" {
					return true
				}
			}
		}
		return false
	}
	return len(response.Choices) > 0 && response.Choices[0].Message.Role == "assistant" && strings.TrimSpace(response.Choices[0].Message.Content) != ""
}

func probeFailure(ctx context.Context, status int, err error) (int, error) {
	var netErr net.Error
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return http.StatusGatewayTimeout, errors.New("The provider did not finish the probe within 30 seconds.")
	case errors.Is(ctx.Err(), context.Canceled):
		return http.StatusBadGateway, errProbeCanceled
	case errors.Is(err, model.ErrBlockedAddress):
		return http.StatusBadGateway, errors.New("Outbound rules block private addresses by default.")
	case errors.Is(err, model.ErrAcceptanceUnknown):
		return http.StatusBadGateway, errors.New("The connection closed before the provider confirmed the result. Check provider activity before testing again.")
	case errors.Is(err, model.ErrProviderNotReached), errors.As(err, &netErr):
		return http.StatusBadGateway, errors.New("Could not connect to the provider. Check the channel address and network connection.")
	case status == http.StatusBadGateway || (status >= 200 && status < 300):
		return http.StatusBadGateway, errors.New("No valid completion received. Check the provider's response and configured protocol.")
	default:
		return http.StatusBadGateway, fmt.Errorf("The provider rejected the test with HTTP %d.", status)
	}
}
