package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

const maxProbeResultBytes = 512 << 10

// An internal client of the same modelRequest as the public endpoints. A probe
// addresses exactly one saved deployment, including one staged for publication.
func (g *Gateway) runFeatureProbe(ctx context.Context, channel Channel, protocol, feature string) (status, detail string, requestIDs []string) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if feature == "video" && clipFormat(protocol) == "" {
		return "unsupported", "protocol_unsupported", nil
	}
	p := newProbeChallenge(modelAPI(protocol), feature, channel.PublicModel)
	for step := 0; step < 2; step++ {
		receipt, outcome, reason, id := g.sendProbeStep(ctx, channel, p)
		if id != "" {
			requestIDs = append(requestIDs, id)
		}
		if outcome != "" {
			return outcome, reason, requestIDs
		}
		if p.feature == "streaming" {
			if !receipt.delta {
				return "failed", "no_text_delta", requestIDs
			}
			if !receipt.terminal {
				return "failed", "missing_terminal", requestIDs
			}
			return "passed", "stream_completed", requestIDs
		}
		var reply probeResponse
		if json.Unmarshal(receipt.body.Bytes(), &reply) != nil {
			return "failed", "upstream_error", requestIDs
		}
		answer := reply.answer(p.api)
		switch feature {
		case "tool_call":
			if step == 0 {
				if !p.continueTool(&reply, receipt.body.Bytes()) {
					return "failed", "no_tool_call", requestIDs
				}
				continue
			}
			if answer == p.expected && !reply.requestsTool(p.api) {
				return "passed", "tool_roundtrip_ok", requestIDs
			}
			return "failed", "tool_result_mismatch", requestIDs
		case "structured_output":
			var values map[string]string
			if json.Unmarshal([]byte(answer), &values) == nil && len(values) == 1 && values["code"] == p.expected {
				return "passed", "schema_output_ok", requestIDs
			}
			return "failed", "schema_mismatch", requestIDs
		case "vision":
			if p.namesColors(answer) {
				return "passed", "image_answer_ok", requestIDs
			}
			return "failed", "image_answer_mismatch", requestIDs
		case "video":
			if p.namesColors(answer) {
				return "passed", "video_answer_ok", requestIDs
			}
			return "failed", "video_answer_mismatch", requestIDs
		case "reasoning":
			if reply.hasReasoning(p.api) {
				return "passed", "reasoning_observed", requestIDs
			}
			return "failed", "no_reasoning_evidence", requestIDs
		}
		break
	}
	return "failed", "upstream_error", requestIDs
}

// namesColors compares the answer with the colors that only the picture or the
// clip shows.
func (p *probeChallenge) namesColors(answer string) bool {
	words := strings.Fields(strings.ToLower(answer))
	return strings.TrimSuffix(strings.Join(words, " "), ".") == p.expected
}

func (g *Gateway) sendProbeStep(ctx context.Context, c Channel, p *probeChallenge) (*featureProbeWriter, string, string, string) {
	call := newProbeCall(ctx, c)
	call.tested = p.feature
	if g.Cfg.Profile == "selfhost" && g.Ledger.WriteError() != nil {
		return nil, "failed", "ledger_unavailable", ""
	}
	cand := c.candidate("model:managed/" + c.PublicModel)
	query := modelRequest{g: g, asked: c.PublicModel, api: p.api, body: p.body, stream: requestStreams(p.body), generate: p.api == geminiAPI && p.feature == "video"}
	skip := func(status, detail string) (*featureProbeWriter, string, string, string) {
		call.Skipped = []meter.SkippedChannel{{
			AccountName: g.accountName(c.ConnectionID, cand.m.ID), Plugin: cand.m.ID, ConnectionID: c.ConnectionID, DeploymentID: c.ID,
			Revision: c.Revision, Protocol: c.Protocol, Reason: detail,
		}}
		call.Status, call.Err = "error", detail
		if err := g.finishProbeCall(ctx, call); err != nil {
			return nil, "failed", "ledger_unavailable", call.RequestID
		}
		return nil, status, detail, call.RequestID
	}
	if ctx.Err() != nil {
		return skip("failed", probeContextReason(ctx))
	}
	if restrictedEndpoint(c) || !g.allowsPresetProbe(ctx, c) {
		if err := g.denyProbe(ctx, call, access.ErrNotEntitled); errors.Is(err, errLedgerUnavailable) {
			return nil, "failed", "ledger_unavailable", call.RequestID
		}
		return nil, "denied", "subscription_restricted", call.RequestID
	}
	if !g.currentProbeChannel(c) {
		return skip("failed", "config_changed")
	}
	if err := query.check(cand); err != nil {
		if errors.Is(err, errChannelInput) {
			return skip("unsupported", "input_blocked")
		}
		return skip("unsupported", "protocol_unsupported")
	}
	if err := g.Bus.Serial(ctx, hooks.QuotaReserve, call); err != nil {
		call.Status, call.Err = "denied", "quota_denied"
		if err := g.finishProbeCall(ctx, call); err != nil {
			return nil, "failed", "ledger_unavailable", call.RequestID
		}
		return nil, "failed", "quota_denied", call.RequestID
	}
	guarded, restore, guard, err := g.guardModelAttempt(ctx, call.Principal, &query, cand)
	if err != nil {
		ClearRestoreMap(&restore)
		err = g.denyProbe(ctx, call, err)
		switch {
		case errors.Is(err, errGuardrailPolicyUnread):
			return nil, "denied", "guardrail_policy_unread", call.RequestID
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return nil, "denied", "cancelled", call.RequestID
		}
		_, code := errStatus(nil, err)
		return nil, "denied", code, call.RequestID
	}
	// With no restoration, the only correct echo is the exact value sent.
	// continueTool appends one local tool result in every supported format.
	if guard.Action == guardrails.ActionRedactOnly && guard.RedactedCount > 0 && p.feature == "tool_call" && p.expected != "" {
		if ir := guarded.ir; ir != nil && len(ir.Turns) > 0 {
			parts := ir.Turns[len(ir.Turns)-1].Parts
			if len(parts) == 1 && parts[0].Kind == model.PartToolResult && parts[0].Text != "" {
				p.expected = parts[0].Text
			}
		}
	}
	sendCtx, stop := context.WithCancel(ctx)
	defer stop()
	w := &featureProbeWriter{header: http.Header{}, api: p.api, stream: p.feature == "streaming" || p.feature == "disconnect"}
	if p.feature == "disconnect" {
		w.disconnect = stop
	}
	exchangeCtx, exchange := model.ObserveExchange(sendCtx, true)
	request, _ := http.NewRequestWithContext(exchangeCtx, http.MethodPost, "/", nil)
	observed := newAttempt(w)
	observed.restoreMap, observed.guardResult = restore, guard
	defer observed.closeRestore()
	if !g.allowsPresetProbe(ctx, c) {
		if err := g.denyProbe(ctx, call, access.ErrNotEntitled); errors.Is(err, errLedgerUnavailable) {
			return nil, "failed", "ledger_unavailable", call.RequestID
		}
		return nil, "denied", "subscription_restricted", call.RequestID
	}
	usage, httpStatus, sendErr := guarded.send(request, cand, observed, true)
	if closeErr := observed.closeRestore(); sendErr == nil {
		sendErr = closeErr
	}
	status, reason := "", ""
	var ledgerErr error
	attemptStatus := "ok"
	switch {
	case ctx.Err() != nil:
		status, reason = "failed", probeContextReason(ctx)
		if !errors.Is(sendErr, model.ErrProviderNotReached) {
			ledgerErr = model.ErrAcceptanceUnknown
			attemptStatus = "unknown"
		}
	case w.tooLarge:
		status, reason = "failed", "response_too_large"
	case w.invalid:
		status, reason = "failed", "invalid_stream"
		if w.truncated {
			reason = "output_truncated"
		}
	case p.feature == "disconnect" && w.stopped && !w.terminal && errors.Is(sendErr, context.Canceled):
		status, reason = "passed", "client_cancelled"
		// A successful local disconnect gives no final receipt from the supplier.
		ledgerErr = model.ErrAcceptanceUnknown
		attemptStatus = "unknown"
	case p.feature == "disconnect" && w.stopped:
		status, reason = "failed", "cancel_unconfirmed"
		if sendErr != nil {
			ledgerErr = model.ErrAcceptanceUnknown
			attemptStatus = "unknown"
		}
	case sendErr != nil:
		status, reason = "failed", "upstream_error"
		if httpStatus == 0 {
			reason = "transport_error"
		}
		if w.stream && errors.Is(sendErr, io.ErrUnexpectedEOF) {
			reason = "missing_terminal"
		}
		if errors.Is(sendErr, model.ErrAcceptanceUnknown) || httpStatus >= 500 {
			ledgerErr = model.ErrAcceptanceUnknown
			attemptStatus = "unknown"
		}
	case p.feature == "disconnect":
		status, reason = "failed", "cancel_unconfirmed"
	}
	if status == "failed" && ledgerErr == nil {
		ledgerErr = errors.New(reason)
		attemptStatus = "error"
	}
	dest := g.describeDestination(c.BaseURL, c.UpstreamModel)
	supplierID, supplierName := dest.recordedSupplier(cand)
	egress := c.Proxy
	if egress == "" {
		egress = "system"
	}
	g.priceProbe(ctx, call, c, usage)
	attempt := meter.Attempt{
		ID: newID(), SupplierID: supplierID, SupplierName: supplierName,
		ConnectionID: c.ConnectionID, DeploymentID: c.ID, Revision: c.Revision,
		Plugin: cand.m.ID, UpstreamModel: c.UpstreamModel, Protocol: c.Protocol,
		Egress: egress, Status: attemptStatus, HTTPStatus: httpStatus,
		FirstByteMS: observed.firstByteMS, LatencyMS: time.Since(call.Started).Milliseconds(), Dims: call.Dims,
		Stream: streamFlag(query.stream), Test: true, Warnings: combineAttemptWarnings(nil, guard),
	}
	canceled := errors.Is(sendCtx.Err(), context.Canceled)
	if status == "passed" {
		// A passed disconnect test has an open outcome, but it is no failure.
		g.describeAttempt(&attempt, exchange, sendErr, attemptStatus != "ok", canceled)
		call.Attempts = append(call.Attempts, attempt)
	} else {
		g.addAttempt(call, attempt, exchange, sendErr, canceled)
	}
	call.Status = attemptStatus
	if ledgerErr != nil {
		call.Err = ledgerErr.Error()
	}
	if err := g.finishProbeCall(ctx, call); err != nil {
		return nil, "failed", "ledger_unavailable", call.RequestID
	}
	return w, status, reason, call.RequestID
}

func (g *Gateway) currentProbeChannel(c Channel) bool {
	for _, current := range g.channels.snapshot() {
		if current.ID == c.ID {
			return current.Revision == c.Revision && g.probeConfigHash(current) == g.probeConfigHash(c) && current.configured()
		}
	}
	return false
}

func probeContextReason(ctx context.Context) string {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "timed_out"
	}
	return "cancelled"
}

type featureProbeWriter struct {
	header http.Header
	body   bytes.Buffer
	api    modelAPI
	probeStreamState
	stream, tooLarge, stopped bool
	received                  int
	disconnect                context.CancelFunc
}

func (w *featureProbeWriter) Header() http.Header { return w.header }
func (w *featureProbeWriter) WriteHeader(int)     {}
func (w *featureProbeWriter) Flush()              {}

func (w *featureProbeWriter) Write(b []byte) (int, error) {
	if len(b) > maxProbeResultBytes-w.received {
		w.tooLarge = true
		return 0, errors.New("feature probe response too large")
	}
	w.received += len(b)
	if w.stopped {
		// The consumer has disconnected. Ignore any output already buffered by
		// the adapter; only cancellation surfaced by the HTTP read is evidence.
		return len(b), nil
	}
	if w.invalid {
		// An error frame written after the verdict must not replace it.
		return 0, errors.New("invalid probe stream")
	}
	w.body.Write(b)
	if !w.stream {
		return len(b), nil
	}
	for {
		end := bytes.Index(w.body.Bytes(), []byte("\n\n"))
		if end < 0 {
			break
		}
		w.observeFrame(w.api, w.body.Next(end+2))
		if w.invalid {
			return 0, errors.New("invalid probe stream")
		}
		if w.disconnect != nil && w.delta && !w.sawFinish && !w.terminal {
			w.stopped = true
			w.disconnect()
			break
		}
	}
	return len(b), nil
}
