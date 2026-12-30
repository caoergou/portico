package gateway

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"unicode"

	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

// addAttempt records one outbound call with the facts seen at the egress choke
// point. ProviderRequestID always comes from there, cleaned. A failed one also gets its cleaned text and one log line. err is the
// failure before it was reduced to an acceptance state.
func (g *Gateway) addAttempt(c *Call, a meter.Attempt, ex *model.Exchange, err error, clientCanceled bool) {
	failed := a.Status != "ok"
	g.describeAttempt(&a, ex, err, failed, clientCanceled)
	c.Attempts = append(c.Attempts, a)
	if !failed {
		return
	}
	if g.PublicDemo != nil { // visitors choose these names
		a.DeploymentID, a.UpstreamModel, a.Endpoint = "", "", ""
	}
	// Identifiers and facts only: the message text can echo request content.
	slog.Warn("model attempt failed", "request_id", c.RequestID, "deployment_id", a.DeploymentID,
		"upstream_model", a.UpstreamModel, "protocol", a.Protocol, "http_status", a.HTTPStatus,
		"result", a.Status, "failure_class", a.FailureClass, "client_canceled", clientCanceled, "ended_by", a.EndedBy,
		"provider_request_id", a.ProviderRequestID, "ms", a.LatencyMS,
		"provider_error_type", a.ErrorType, "provider_error_code", a.ErrorCode, "provider_error_param", a.ErrorParam,
		"failure_stage", a.FailureStage, "timed_out", a.TimedOut, "reply_format", a.ReplyFormat, "reply_bytes", a.ReplyBytes,
		"endpoint", a.Endpoint, "test", a.Test)
}

// describeAttempt fills in what the egress choke point saw, and drops the text
// that it held.
func (g *Gateway) describeAttempt(a *meter.Attempt, ex *model.Exchange, err error, failed, clientCanceled bool) {
	defer ex.Release()
	f := ex.Facts()
	a.RequestLine, a.ConnectedMS, a.SentMS, a.RepliedMS = f.RequestLine, f.ConnectedMS, f.SentMS, f.RepliedMS
	if a.AccountName == "" {
		a.AccountName = g.accountName(a.ConnectionID, a.Plugin)
	}
	if !failed {
		a.ProviderRequestID = ex.RequestID()
		return
	}
	a.Endpoint, a.FailureStage, a.TimedOut = f.Endpoint, f.Stage, f.TimedOut
	a.ReplyFormat, a.ReplyBytes = f.ReplyFormat, f.ReplyBytes
	a.EndedBy = endedBy(f, err, clientCanceled)
	text := ex.Evidence(err)
	a.ProviderRequestID = text.RequestID
	// The identifiers come from the cleaned reply. Free text in these fields
	// can still be the provider's explanation, so only identifiers pass.
	a.ErrorType, a.ErrorCode, a.ErrorParam = logIdentifier(text.Type, 64), logIdentifier(text.Code, 64), logIdentifier(text.Param, 128)
	if a.ErrorParam == "" {
		a.ErrorParam = text.NamedFields // fixed names of request fields, never the provider's text
	}
	if text.Reply != nil || text.Request != nil {
		a.Exchange = &meter.AttemptExchange{Reply: (*meter.WireText)(text.Reply), Request: (*meter.WireText)(text.Request)}
	}
}

// endedBy names who broke off a call. It is empty when nobody did: the provider
// answered in full, or no connection was made.
func endedBy(f model.ExchangeFacts, err error, clientCanceled bool) string {
	switch {
	case clientCanceled:
		return meter.EndedByClient
	case f.TimedOut, errors.Is(err, model.ErrStreamIdleTimeout), errors.Is(err, context.DeadlineExceeded):
		return meter.EndedByGateway
	case f.Stage == model.StageNoReply, f.Stage == model.StageReading, errors.Is(err, io.ErrUnexpectedEOF):
		return meter.EndedByProvider
	case f.Stage == "" && f.Status == 0:
		return meter.EndedUnknown
	}
	return ""
}

// accountName is the name that administrators gave the provider account.
func (g *Gateway) accountName(connectionID, plugin string) string {
	if connectionID != "" {
		g.channels.mu.RLock()
		defer g.channels.mu.RUnlock()
		for _, c := range g.channels.connections {
			if c.ID == connectionID {
				return c.Name
			}
		}
		return ""
	}
	if m := g.plugin(plugin); m != nil {
		return m.Name
	}
	return ""
}

// otherAccount reports whether a request could have gone to a provider account
// that it has not tried.
func otherAccount(offered []candidate, tried []meter.Attempt) bool {
	return slices.ContainsFunc(offered, func(c candidate) bool {
		return !slices.ContainsFunc(tried, func(a meter.Attempt) bool {
			return a.ConnectionID == c.connectionID && (c.connectionID != "" || a.Plugin == c.m.ID)
		})
	})
}

// notSwitched names why a failed request does not go on to another provider.
// It follows the conditions of mayFailoverAttempt.
func notSwitched(allowFallback, answered bool, usage int, err, ctxErr error) string {
	switch {
	case ctxErr != nil:
		return meter.NotSwitchedClientGone
	case answered:
		return meter.NotSwitchedOutputSent
	case usage > 0:
		return meter.NotSwitchedUsage
	case !allowFallback:
		return meter.NotSwitchedFixedChoice
	case errors.Is(err, model.ErrAcceptanceUnknown), errors.Is(err, model.ErrStreamIdleTimeout):
		return meter.NotSwitchedMayRun
	}
	return meter.NotSwitchedSameAnswer
}

const (
	providerMessageLimit = 600
	removedSecret        = "[removed]"
)

// cleanProviderMessage prepares a provider's explanation of a test for the
// request record: known and recognizable secrets out, one line, bounded.
func cleanProviderMessage(text string, secrets ...string) string {
	for _, secret := range secrets {
		if secret = strings.TrimSpace(secret); secret != "" {
			text = strings.ReplaceAll(text, secret, removedSecret)
		}
	}
	var out strings.Builder
	end := 0
	spans := guardrails.DefaultDetector().Detect(text)
	for {
		next := -1
		for i, s := range spans {
			if s.Start >= end && (next < 0 || s.Start < spans[next].Start) {
				next = i
			}
		}
		if next < 0 {
			break
		}
		stop := spans[next].End
		for _, s := range spans {
			if s.Start < stop && s.End > stop {
				stop = s.End
			}
		}
		out.WriteString(text[end:spans[next].Start])
		out.WriteString(removedSecret)
		end = stop
	}
	out.WriteString(text[end:])
	line := strings.Join(strings.FieldsFunc(out.String(), func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if runes := []rune(line); len(runes) > providerMessageLimit {
		line = string(runes[:providerMessageLimit]) + "…"
	}
	return line
}

func logIdentifier(s string, limit int) string {
	if len(s) > limit {
		return ""
	}
	for _, r := range s {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.' || r == ':' || r == '[' || r == ']'
		if !ok {
			return ""
		}
	}
	return s
}
