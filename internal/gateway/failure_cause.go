package gateway

import (
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/iplocation"
	"github.com/caoergou/tollarch/internal/mcp"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

// Causes of a request that did not succeed. The overview, the request record
// and the member's usage all read this one verdict. Each cause has an English
// and a Chinese explanation in web/src/i18n/causes.ts.
const (
	causeLimit            = "limit"
	causeKeyLimit         = "key_limit"
	causeSpendingPaused   = "spending_paused"
	causePrice            = "price"
	causeBound            = "bound" // no maximum charge can be computed under a limit
	causeRate             = "rate"  // a limit needs an exchange rate that is not set
	causeAccess           = "access"
	causePolicy           = "policy"
	causeGuardrail        = "guardrail" // the guardrail policy could not be loaded, nothing was checked
	causePaused           = "paused"
	causeFormat           = "format" // the request cannot be converted to the provider's API format
	causeInput            = "input"
	causeVideoOff         = "video_input_disabled" // these four are codes of inputRefusal
	causeVideoLink        = "video_link_unsupported"
	causeVideoType        = "video_type_unsupported"
	causeVideoSize        = "video_too_large"
	causeHistory          = "history" // signed history belongs to another provider
	causeCredential       = "credential"
	causeCooldown         = "cooldown"
	causeNoRoute          = "no_route"
	causeBusy             = "busy"
	causeCanceled         = "canceled"
	causeReleased         = "released" // an administrator released the amount held for the request
	causeUnreachable      = "unreachable"
	causeUncertain        = "uncertain"
	causeProvider         = "provider"
	causeBalanceExhausted = "balance_exhausted"
	causeKeyInvalid       = "key_invalid"
	causeModelNotFound    = "model_not_found"
	causeRegionRefused    = "region_refused"
	causeOverloaded       = "overloaded"
	causeRateLimited      = "rate_limited"
	causeContextTooLong   = "context_too_long"
	causeContentRefused   = "content_refused"
	causeToolSession      = "tool_not_opened" // an MCP server did not open a session
	causeTool             = "tool_failed"     // an MCP server or its tool answered with an error
	causeUpload           = "upload"          // the request body did not arrive
	causeUnknown          = "unknown"
)

// limitCause reports whether a spending limit refused the request.
func limitCause(cause string) bool {
	return cause == causeLimit || cause == causeKeyLimit || cause == causeSpendingPaused
}

// lastRefusal links to a last request refused by a limit or one whose refusal could not be verified.
type lastRefusal struct {
	RequestID string `json:"request_id"`
	Cause     string `json:"cause"`
}

func refusedByLimit(last meter.LastRequest) *lastRefusal {
	cause := failureCauseWithEvidence(last.Status, last.Error, last.Called || last.Status == "unknown", last.AttemptsUnknown)
	if limitCause(cause) || last.AttemptsUnknown && cause == causeUnknown {
		return &lastRefusal{last.RequestID, cause}
	}
	return nil
}

func causeForFailureClass(class string) string {
	switch provider.FailureClass(strings.ToLower(strings.TrimSpace(class))) {
	case provider.FailureBalanceExhausted:
		return causeBalanceExhausted
	case provider.FailureKeyInvalid:
		return causeKeyInvalid
	case provider.FailureModelNotFound:
		return causeModelNotFound
	case provider.FailureRegionRefused:
		return causeRegionRefused
	case provider.FailureOverloaded:
		return causeOverloaded
	case provider.FailureRateLimited:
		return causeRateLimited
	case provider.FailureContextTooLong:
		return causeContextTooLong
	case provider.FailureContentRefused:
		return causeContentRefused
	default:
		return ""
	}
}

// failureTexts maps recorded errors to causes. A record matches when it is the
// text or starts with it. Texts come first from the errors the gateway stores.
var failureTexts = []struct{ text, cause string }{
	{pauseCode, causePaused},
	{model.ErrRequestTranslation.Error(), causeFormat},
	{"protocol_unsupported", causeFormat},
	{"unsupported_feature", causeFormat},
	{model.ErrIRVideoInputDisabled.Error(), causeVideoOff},
	{model.ErrIRVideoAddress.Error(), causeVideoLink},
	{model.ErrIRVideoType.Error(), causeVideoType},
	{model.ErrIRVideoTooLarge.Error(), causeVideoSize},
	{errChannelInput.Error(), causeInput},
	{errImageInputDisabled.Error(), causeInput},
	{errSessionPinRequired.Error(), causeHistory},
	{errInvalidSessionPin.Error(), causeHistory},
	{model.ErrThinkingToolHistory.Error(), causeHistory},
	{quota.ErrUnpriced.Error(), causePrice},
	{"unpriced_model", causePrice},
	{quota.ErrNoBound.Error(), causeBound},
	{quota.ErrMissingExchangeRate.Error(), causeRate},
	{quota.ErrReservationReleased.Error(), causeReleased},
	{access.ErrBudget.Error() + ": " + quota.PausedText, causeSpendingPaused},
	{access.ErrBudget.Error() + ": scoped key sub-budget exhausted", causeKeyLimit},
	{access.ErrBudget.Error() + ": scoped key sub-budget", causeKeyLimit},
	{"scoped key sub-budget exhausted", causeKeyLimit},
	{"key_budget_exceeded", causeKeyLimit},
	{access.ErrQuota.Error(), causeLimit},
	{access.ErrBudget.Error(), causeLimit},
	{"principal_rate_limited", causeLimit},
	{"batch_throttled", causeBusy},
	{access.ErrNotEntitled.Error(), causeAccess},
	{"not_entitled", causeAccess},
	{"forbidden", causeAccess},
	{"permission_denied", causeAccess},
	{"ip_not_allowed", causeAccess},
	{secretDetected, causePolicy},
	{errGuardrailPolicyUnavailable.Error(), causeGuardrail},
	{errZDRPolicyBlocked.Error(), causePolicy},
	{"input_blocked", causePolicy},
	{"guardrail_blocked", causePolicy},
	{"dlp_blocked", causePolicy},
	{ErrBulkheadSaturated.Error(), causeBusy},
	{"route_cooling_down", causeCooldown},
	{"rate_limited", causeCooldown},
	{"half_open_probe_in_flight", causeCooldown},
	{"credential_error", causeCredential},
	{"unopenable_credential", causeCredential},
	{category.ErrNoVendor.Error(), causeNoRoute},
	{errUploadTimeout.Error(), causeUpload},
	{errUploadStopped.Error(), causeUpload},
	{"context canceled", causeCanceled},
	{errProbeCanceled.Error(), causeCanceled},
	{"cancelled", causeCanceled},
	{model.ErrProviderNotReached.Error(), causeUnreachable},
	{model.ErrProxyNotReached.Error(), causeUnreachable},
	{model.ErrBlockedAddress.Error(), causeUnreachable},
	{model.ErrAcceptanceUnknown.Error(), causeUncertain},
	{mcp.ErrNotReached.Error(), causeUnreachable},
	{mcp.ErrNotOpened.Error(), causeToolSession},
	{mcp.ErrRefused.Error(), causeTool},
	{mcp.ErrToolFailed.Error(), causeTool},
}

// Older records use many codes for one refusal. These words are only trusted
// when nothing was sent: afterwards the text can be the provider's own.
var refusalWords = []struct{ word, cause string }{
	{"scoped key sub-budget", causeKeyLimit}, {"key_budget", causeKeyLimit},
	{"budget", causeLimit}, {"quota", causeLimit}, {"spending_limit", causeLimit}, {"pool_exceeded", causeLimit},
	{"secret", causePolicy}, {"guardrail", causePolicy}, {"dlp", causePolicy},
	{"not_allowed", causeAccess}, {"key_scope", causeAccess}, {"entitled", causeAccess},
	{"credential", causeCredential}, {"seal_key", causeCredential}, {"decrypt", causeCredential},
}

// failureCause names why a finished request did not succeed. sent reports
// whether any provider was called. It is empty for a request that succeeded or
// is still running.
func failureCause(status, recorded string, sent bool) string {
	return failureCauseWithEvidence(status, recorded, sent, false)
}

func failureCauseWithEvidence(status, recorded string, sent, attemptsUnknown bool) string {
	switch status {
	case "ok", "pending", "succeeded", "success", "inflight":
		return ""
	}
	text := strings.ToLower(strings.TrimSpace(recorded))
	for _, f := range failureTexts {
		known := strings.ToLower(f.text)
		if text == known || strings.HasPrefix(text, known+":") {
			return f.cause
		}
	}
	// A recorded error is authoritative. Without readable attempts,
	// neither a provider call nor a local refusal can be inferred.
	if attemptsUnknown {
		// A client can leave after the provider replied. Settlement
		// keeps the last upstream error even when it records the abort.
		if status == "aborted" {
			return causeCanceled
		}
		return causeUnknown
	}
	if sent {
		if status == "unknown" {
			return causeUncertain
		}
		return causeProvider
	}
	for _, w := range refusalWords {
		if strings.Contains(text, w.word) {
			return w.cause
		}
	}
	return causeUnknown
}

func isCooldownSkipReason(reason string) bool {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case "rate_limited", "overloaded", "half_open_probe_in_flight", "route_cooling_down", "timed_out", "upstream_5xx", "upstream_transient_failure":
		return true
	}
	return false
}

// skippedCause explains why a provider was passed over without a call.
func skippedCause(reason string) string {
	switch reason {
	case skipFormatRefused:
		return causeFormat
	case "batch_headroom_reserved", "bulkhead_provider_saturated":
		return causeBusy
	}
	if cause := skipReasonCause(reason); cause != "" {
		return cause
	}
	return failureCause("denied", reason, false)
}

func skipReasonCause(reason string) string {
	switch strings.ToLower(strings.TrimSpace(reason)) {
	case causeBalanceExhausted:
		return causeBalanceExhausted
	case causeKeyInvalid:
		return causeKeyInvalid
	case causeModelNotFound:
		return causeModelNotFound
	case causeRegionRefused:
		return causeRegionRefused
	}
	if isCooldownSkipReason(reason) {
		return causeCooldown
	}
	return ""
}

// stageCause reads the cause of a call without a complete reply from where it
// stopped. It is empty when the provider answered.
func stageCause(a meter.Attempt) string {
	switch a.FailureStage {
	case model.StageBlocked, model.StageDNS, model.StageConnect, model.StageProxy, model.StageTLS:
		return causeUnreachable
	case model.StageNoReply, model.StageReading:
		return causeUncertain
	}
	return ""
}

// untracedTest reports a test recorded before attempts were kept for tests.
// The provider was called, but nothing about the call is known.
func untracedTest(row meter.Row) bool {
	return meter.IsProbe(row.Capability) && row.Status == "error" && len(row.Attempts) == 0 && len(row.Skipped) == 0
}

func providerRefusedRequest(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusUnprocessableEntity
}

func rowCause(row meter.Row) string {
	// A crash during a call leaves the status "unknown" without the call.
	sent := len(row.Attempts) != 0 || row.Status == "unknown" || untracedTest(row)
	cause := failureCauseWithEvidence(row.Status, row.Error, sent, row.AttemptsUnknown)
	if row.AttemptsUnknown && cause == causeUnknown {
		return cause
	}
	if cause == causeUncertain || cause == causeProvider {
		if n := len(row.Attempts); row.Status == "aborted" || n > 0 && row.Attempts[n-1].EndedBy == meter.EndedByClient {
			return causeCanceled
		}
	}
	if cause == causeProvider && len(row.Attempts) > 0 {
		last := row.Attempts[len(row.Attempts)-1]
		// A backup's refusal of the search request supersedes an earlier overload.
		if row.Capability == access.WebSearch && providerRefusedRequest(last.HTTPStatus) {
			return callCause(last)
		}
		if c := stageCause(last); c != "" {
			return c
		}
		for i := len(row.Attempts) - 1; i >= 0; i-- {
			if c := causeForFailureClass(row.Attempts[i].FailureClass); c != "" {
				return c
			}
		}
	}
	if (cause == causeUnknown || cause == causeNoRoute || cause == causeCredential) && len(row.Attempts) == 0 && len(row.Skipped) > 0 {
		for i := len(row.Skipped) - 1; i >= 0; i-- {
			if c := skipReasonCause(row.Skipped[i].Reason); c != "" {
				if cause == causeUnknown || c != causeCooldown {
					return c
				}
			}
		}
	}
	return cause
}

// auditedRow adds the cause to a request record for the administrator.
type auditedRow struct {
	meter.Row
	Type string `json:"type"`
	// ToolName is the current display name of an MCP server or skill, when available.
	ToolName string `json:"tool_name,omitempty"`
	// ServiceAccount names the sender when it is a service account.
	ServiceAccount *callerAccount `json:"service_account,omitempty"`
	// Where the request came from. The address is missing in older records and
	// once its retention is over.
	ClientIP string `json:"client_ip,omitempty"`
	// ClientIPLocation is looked up for this answer and never stored.
	ClientIPLocation *iplocation.Place `json:"client_ip_location,omitempty"`
	ClientVersion    string            `json:"client_version,omitempty"`
	Cause            string            `json:"cause,omitempty"`
	Observed         observation       `json:"observed"`
	// Exchanges is the cleaned text of the failed calls by attempt ID, only in
	// the record of one request (see model.Exchange.Evidence).
	Exchanges map[string]meter.AttemptExchange `json:"exchanges,omitempty"`
	Hold      *quota.Hold                      `json:"hold,omitempty"`
	// FormatGuidance is available only in a conversion refusal's admin detail.
	FormatGuidance *formatGuidance `json:"format_guidance,omitempty"`
	// SkippedCauses explains each entry of skipped_channels.
	SkippedCauses []string `json:"skipped_causes,omitempty"`
	// DetailsUnrecorded marks a failed test from before its call was recorded.
	DetailsUnrecorded bool `json:"details_unrecorded,omitempty"`
	// Charge says why the cost is not a known amount, by the same rule as the
	// status events and the member's usage (see memberCharge).
	Charge string `json:"charge,omitempty"`
	// CostStatus is the verdict that the cost filter selects by (see costVerdict).
	CostStatus     string   `json:"cost_status"`
	CompatWarnings []string `json:"compat_warnings,omitempty"`
	// Adjustments explain what was changed for the provider, with its effect.
	Adjustments []callAdjustments `json:"adjustments,omitempty"`
	// CacheSaved is what the cache saved compared with the input price.
	CacheSaved      map[string]float64 `json:"cache_saved,omitempty"`
	GuardrailAction string             `json:"guardrail_action,omitempty"`
	RedactedCount   int                `json:"redacted_count,omitempty"`
	// GuardrailMatches splits the count by kind.
	GuardrailMatches map[string]int `json:"guardrail_matches,omitempty"`
	// GuardrailUnchecked names the kinds that were off when the request was sent.
	GuardrailUnchecked []string `json:"guardrail_unchecked,omitempty"`
}

func extractRowUnchecked(row meter.Row) []string {
	var out []string
	for _, att := range row.Attempts {
		for _, w := range att.Warnings {
			kinds, ok := strings.CutPrefix(w, guardrailUnchecked)
			if !ok {
				continue
			}
			for _, kind := range strings.Split(kinds, ",") {
				if kind != "" && !slices.Contains(out, kind) {
					out = append(out, kind)
				}
			}
		}
	}
	return out
}

func extractRowCompatWarnings(row meter.Row) []string {
	var out []string
	for _, att := range row.Attempts {
		for _, w := range att.Warnings {
			if tok, ok := strings.CutPrefix(w, "compat:"); ok && tok != "" && !slices.Contains(out, tok) {
				out = append(out, tok)
			}
		}
	}
	return out
}

// extractRowGuardrail reads what the guardrail did: the last attempt with a
// match, else the last recorded check. Older records only hold matches.
func extractRowGuardrail(row meter.Row) (action string, count int, matches map[string]int) {
	for i := len(row.Attempts) - 1; i >= 0; i-- {
		for _, w := range row.Attempts[i].Warnings {
			rest, ok := strings.CutPrefix(w, guardrailNote)
			if !ok || strings.HasPrefix(w, guardrailUnchecked) {
				continue
			}
			parts := strings.SplitN(rest, ":", 3)
			if len(parts) < 2 || parts[0] == "" {
				continue
			}
			n, err := strconv.Atoi(parts[1])
			if err != nil || n < 0 {
				continue
			}
			if n > 0 {
				if len(parts) == 3 {
					matches = map[string]int{}
					for _, item := range strings.Split(parts[2], ",") {
						category, times, _ := strings.Cut(item, "=")
						if k, err := strconv.Atoi(times); err == nil && k > 0 {
							matches[category] = k
						}
					}
				}
				return parts[0], n, matches
			}
			if action == "" {
				action = parts[0]
			}
		}
	}
	return action, 0, nil
}

// memberReasons are the reason codes of the member's usage. They name what the
// member can act on; internal provider account issues keep "provider_failed".
var memberReasons = map[string]string{
	causeLimit: "budget_exceeded", causeKeyLimit: "key_budget_exceeded",
	causePolicy: "policy_blocked", causeGuardrail: "guardrail_unavailable", causeAccess: "not_entitled",
	causeFormat: "unsupported_format", causeInput: "unsupported_input", causeHistory: "history_unavailable",
	causeVideoOff: causeVideoOff, causeVideoLink: causeVideoLink, causeVideoType: causeVideoType, causeVideoSize: causeVideoSize,
	causeCooldown: "route_cooling_down", causeNoRoute: "temporarily_unavailable", causeBusy: "temporarily_unavailable",
	causeCanceled:         "canceled",
	causeUpload:           "upload_incomplete",
	causeContextTooLong:   "context_too_long",
	causeContentRefused:   "content_refused",
	causeProvider:         "provider_failed",
	causeBalanceExhausted: "provider_failed",
	causeKeyInvalid:       "provider_failed",
	causeModelNotFound:    "provider_failed",
	causeRegionRefused:    "provider_failed",
	causeOverloaded:       "provider_failed",
	causeRateLimited:      "provider_failed",
	causeUnreachable:      "provider_failed",
	causeUncertain:        "outcome_unknown",
	causeTool:             "tool_failed",
	causeToolSession:      "tool_unavailable",
	causeSpendingPaused:   "spending_paused",
}
