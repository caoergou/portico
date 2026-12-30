package gateway

import (
	"context"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/quota"
)

// What the gateway observed about a request, for the headline of its record.
// Each kind has a sentence in web/src/i18n/request.ts; a test there checks it.
// None of them is a guess about the cause.
const (
	observedOK             = "ok"
	observedRunning        = "running"
	observedNotSent        = "not_sent"
	observedHTTPError      = "http_error"
	observedErrorInReply   = "error_in_reply" // HTTP 2xx whose body reports an error
	observedUnusableReply  = "unusable_reply" // HTTP 2xx without a usable answer
	observedClientCanceled = "client_canceled"
	observedProviderClosed = "provider_closed"
	observedGatewayTimeout = "gateway_timeout"
	observedNotConnected   = "not_connected"
	observedToolFailed     = "tool_failed" // an MCP server or its tool answered with an error
	observedNotRecorded    = "not_recorded"
)

type observation struct {
	Kind       string `json:"kind"`
	Account    string `json:"account,omitempty"` // the provider account it concerns
	HTTPStatus int    `json:"http_status,omitempty"`
	Stage      string `json:"stage,omitempty"` // where the call stopped (model.Stage*)
	AfterMS    *int64 `json:"after_ms,omitempty"`
}

func observe(row meter.Row) observation {
	if row.Status == "pending" {
		return observation{Kind: observedRunning}
	}
	if len(row.Attempts) == 0 {
		switch {
		case eventStatus(row.Status) == "ok":
			return observation{Kind: observedOK}
		case rowCause(row) == causeCanceled:
			return observation{Kind: observedClientCanceled, AfterMS: &row.LatencyMS}
		case toolFailed(row):
			return observation{Kind: observedToolFailed}
		case neverSent(row), len(row.Skipped) > 0:
			return observation{Kind: observedNotSent}
		}
		return observation{Kind: observedNotRecorded}
	}
	a := row.Attempts[len(row.Attempts)-1]
	seen := observation{Account: a.AccountName, HTTPStatus: a.HTTPStatus, Stage: a.FailureStage, AfterMS: &a.LatencyMS}
	switch {
	case eventStatus(row.Status) == "ok":
		seen.Kind = observedOK
	// Older records name no one, but their status tells a client's cancellation.
	case a.EndedBy == meter.EndedByClient, a.EndedBy == "" && row.Status == "aborted":
		seen.Kind = observedClientCanceled
	case a.HTTPStatus >= 300:
		seen.Kind = observedHTTPError
	case a.EndedBy == meter.EndedByGateway:
		seen.Kind = observedGatewayTimeout
	case a.EndedBy == meter.EndedByProvider:
		seen.Kind = observedProviderClosed
	case a.HTTPStatus >= 200 && a.ErrorType+a.ErrorCode != "":
		seen.Kind = observedErrorInReply
	case a.HTTPStatus >= 200:
		seen.Kind = observedUnusableReply
	case a.FailureStage == model.StageNotSent:
		seen.Kind = observedNotSent
	case a.FailureStage != "":
		seen.Kind = observedNotConnected
	default:
		seen.Kind = observedNotRecorded
	}
	return seen
}

// nameAccounts fills in the current account name for records that did not save
// one. An account that is gone stays without a name; an internal ID is no name.
func nameAccounts(row *meter.Row, names map[string]string) {
	attempts := append([]meter.Attempt(nil), row.Attempts...)
	for i, a := range attempts {
		attempts[i].AccountName = attemptAccountName(a, names)
	}
	row.Attempts = attempts
	skipped := append([]meter.SkippedChannel(nil), row.Skipped...)
	for i, s := range skipped {
		skipped[i].AccountName = firstNonEmptyStr(s.AccountName, names[s.ConnectionID], names[s.DeploymentID])
	}
	row.Skipped = skipped
}

// Only a known nonsubscription route may fall back to a current account name.
func attemptAccountName(a meter.Attempt, names map[string]string) string {
	// A reused connection ID may point to a different subscription today.
	if a.Funding != nil && (a.Funding.Mode == "subscription_quota" || a.Funding.Mode == "unknown") {
		return a.AccountName
	}
	supplier := a.SupplierName
	if supplier == a.Plugin || strings.HasPrefix(supplier, "channel-") {
		supplier = "" // old records used the plugin ID here
	}
	if a.Funding == nil {
		return firstNonEmptyStr(a.AccountName, supplier)
	}
	return firstNonEmptyStr(a.AccountName, names[a.ConnectionID], names[a.DeploymentID], supplier)
}

// requestHold is the amount still held against the member's limit for one
// request. It is nil when there is none.
func (g *Gateway) requestHold(ctx context.Context, row meter.Row) *quota.Hold {
	store := g.quotaRepo()
	if store == nil || !row.CostPending || row.User == "" {
		return nil
	}
	var found *quota.Hold
	err := store.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		holds, err := quota.ListHoldsInTx(ctx, tx, row.User, g.router().nowTime())
		for _, h := range holds {
			if h.RequestID == row.RequestID {
				found = &quota.Hold{RequestID: h.RequestID, Currency: h.Currency, Amount: h.Amount, HeldUntil: h.HeldUntil}
			}
		}
		return err
	})
	if err != nil {
		return nil
	}
	return found
}
