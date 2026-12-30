package gateway

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

const retryHeader = "X-Should-Retry"

// retryAdvice says whether the client should send the same request again. This
// file is the only place that decides it (INV-13).
//
// The official SDKs and Claude Code obey the header. Without it they send 408,
// 409, 429 and every 5xx again on their own. A wrong "false" therefore costs a
// request that the next second would have answered, so a case that the gateway
// cannot judge gets no header. The order is the order of precedence.
type retryAdvice uint8

const (
	retryOpen    retryAdvice = iota // cannot tell: no header, the client decides by the status
	retryUseless                    // "false": the same answer comes until somebody changes something
	retryLater                      // "true": nothing was accepted, and waiting is enough
	retryUnclear                    // no header: a provider may have taken the request on, but nothing says so
	retryUnsafe                     // "false": a provider took the request on, or may have started an answer
)

// longestRetryWait is how far away the known end of a member's own limit may be
// for an automatic retry. Routes never rest longer either. The Anthropic SDK
// sleeps for as long as Retry-After says, so "true" for a daily limit would
// leave a program hanging until midnight without a word.
const longestRetryWait = MaxCooldownDuration

// callEffect tells apart what sending a request twice can do.
type callEffect uint8

const (
	// generates: a second run can use tools again and is another answer to pay for.
	generates callEffect = iota
	// computes: embeddings, rerank, audio and token counts leave nothing behind,
	// so the client may choose while no provider has accepted the request.
	// Tollarch also answers 502 for whatever a provider says about embeddings and
	// rerank, which hides the reason from the client.
	computes
)

// adviseAfterAttempt judges one failed attempt. status and err are what the
// attempt loop recorded, u is the usage that the provider reported.
func adviseAfterAttempt(effect callEffect, status int, err error, u pricing.Usage) retryAdvice {
	accepted := status >= 200 && status < 300
	switch {
	case len(u) > 0:
		return retryUnsafe
	case errors.Is(err, model.ErrAcceptanceUnknown), errors.Is(err, model.ErrStreamIdleTimeout),
		errors.Is(err, model.ErrThinkingToolHistory), errors.Is(err, model.ErrInvalidDecisionOutput):
		if effect == computes && !accepted {
			return retryUnclear
		}
		return retryUnsafe
	case errors.Is(err, model.ErrProviderNotReached), isRejectedByProvider(err), isRouteChanged(err):
		return retryLater
	}
	refused := retryUseless
	if effect == computes {
		refused = retryOpen
	}
	switch failureClassOf(err) {
	case provider.FailureNone:
	case provider.FailureContextTooLong, provider.FailureContentRefused:
		return refused
	case provider.FailureRateLimited, provider.FailureOverloaded:
		if status < http.StatusInternalServerError {
			return retryLater
		}
		return retryUnclear
	default:
		// The account or its access to the model was refused. Another route may
		// serve the next request, or an administrator repairs the account.
		return retryOpen
	}
	switch status {
	case http.StatusTooManyRequests:
		return retryLater
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return refused
	case http.StatusRequestTimeout, http.StatusConflict:
		return retryUnclear
	}
	switch {
	case accepted:
		return retryUnsafe // cut off, too large or not readable
	case status >= http.StatusInternalServerError:
		return retryUnclear
	}
	return retryOpen // refused, or it never left the gateway
}

// adviseAfterRefusal returns what is left of the advice from the attempts when
// the gateway refused the next model, or retryOpen where the refusal decides.
func adviseAfterRefusal(attempts retryAdvice, err error) retryAdvice {
	_, code := errStatus(nil, err)
	passing := adviseRefusal(code, err, limitEnds(code, err, time.Now())) == retryLater
	if attempts == retryUnsafe || attempts >= retryLater && (passing || refusesOneModel(err)) {
		return attempts
	}
	return retryOpen
}

// refusesOneModel finds the reasons that another model need not share. Spending
// limits are among them: a model that was tried had passed them.
func refusesOneModel(err error) bool {
	var secret *egressSecret
	for _, reason := range []error{access.ErrNotEntitled, access.ErrQuota, access.ErrBudget, quota.ErrNoBound, quota.ErrUnpriced,
		quota.ErrMissingExchangeRate, errZDRPolicyBlocked, model.ErrRequestTranslation, category.ErrNoVendor} {
		if errors.Is(err, reason) {
			return true
		}
	}
	return errors.As(err, &secret) && !secret.requestWide
}

// adviseRefusal judges a refusal by the gateway itself. Nothing was sent then,
// or every provider refused, so only the use of another try is in question.
// wait is the time until a limit of the caller ends, or 0 when it is not known.
func adviseRefusal(code string, err error, wait time.Duration) retryAdvice {
	switch {
	case isRouteChanged(err), errors.Is(err, errGuardrailPolicyUnread), wait > 0 && wait <= longestRetryWait:
		return retryLater
	case errors.Is(err, errGuardrailPolicyUnavailable):
		return retryUseless // damaged, until an administrator replaces it
	}
	return modelErrorCodes[code].retry
}

// limitEnds returns how long a refusal lasts that ends at a known time.
func limitEnds(code string, err error, now time.Time) time.Duration {
	var paused *pausedSession
	switch {
	case code == "quota_exhausted":
		now = now.UTC()
		return now.Truncate(24 * time.Hour).Add(24 * time.Hour).Sub(now)
	case code == pauseCode && errors.As(err, &paused):
		return paused.wait
	}
	return 0
}

func retryAfterSeconds(wait time.Duration) string {
	return strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10)
}

// setRetryAdvice writes the header. The first decision stands. Like in net/http,
// a key without a value means that the header is left out on purpose.
func setRetryAdvice(h http.Header, advice retryAdvice) {
	if _, decided := h[retryHeader]; decided {
		return
	}
	switch advice {
	case retryLater:
		h.Set(retryHeader, "true")
	case retryUseless, retryUnsafe:
		h.Set(retryHeader, "false")
		h.Del("Retry-After") // a time to come back would contradict it
	case retryUnclear:
		h[retryHeader] = nil
	}
}

// attemptRetry keeps the advice and its wait together. On a tie, prefer
// an attempt that supplied a time. A later, weaker refusal (such as a 401)
// cannot lend its wait to a provider that answered 429.
type attemptRetry struct {
	advice retryAdvice
	after  string
}

func (d *attemptRetry) consider(next retryAdvice, after string) {
	if next > d.advice || next == d.advice && d.after == "" {
		*d = attemptRetry{next, after}
	}
}

func (d attemptRetry) write(h http.Header) {
	setRetryAdvice(h, d.advice)
	if d.after != "" && (d.advice == retryLater || d.advice == retryUnclear) && h.Get(retryHeader) != "false" {
		h.Set("Retry-After", d.after)
	}
}

func (d attemptRetry) refused(h http.Header, err error) {
	left := adviseAfterRefusal(d.advice, err)
	if left == retryLater {
		d.write(h)
		return
	}
	setRetryAdvice(h, left)
}

// All native counts send the same body. If the policy now blocks that body
// except on private routes, only an earlier private route can justify waiting.
// A possible acceptance on any route still takes precedence.
type countRetry struct {
	attemptRetry
	private attemptRetry
}

func (d *countRetry) failed(g *Gateway, c candidate, status int, err error, usage pricing.Usage, h http.Header) {
	next, after := adviseAfterAttempt(computes, status, err, usage), model.RetryAfter(h)
	d.consider(next, after)
	if next == retryLater && g.isPrivateDeployment(c) {
		d.private.consider(next, after)
	}
}

func (d countRetry) refused(h http.Header, err error) {
	var hit *egressSecret
	if d.advice == retryLater && errors.As(err, &hit) {
		d.private.refused(h, err)
		return
	}
	d.attemptRetry.refused(h, err)
}

// Retrieval and audio accept only a numeric delay on rate limits.
func refusedRetryAfter(resp *http.Response) string {
	if resp.StatusCode == http.StatusTooManyRequests {
		if seconds, err := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 31); err == nil {
			return strconv.FormatUint(seconds, 10)
		}
	}
	return ""
}

// completeRetryAdvice runs when the status of a model API error is written. The
// clients never send these statuses again without the header, so stating it
// changes nothing for them and leaves no error of a route without an answer.
func completeRetryAdvice(h http.Header, status int) {
	switch {
	case status < 400 || status >= 500,
		status == http.StatusRequestTimeout, status == http.StatusConflict, status == http.StatusTooManyRequests:
		return
	}
	if h.Get(retryHeader) == "" {
		delete(h, retryHeader)
		setRetryAdvice(h, retryUseless)
	}
}

// routeChangedError reports that an administrator changed the route after the
// request had chosen it. The next request sees the new settings.
type routeChangedError struct{ what string }

func (e routeChangedError) Error() string {
	return category.ErrNoVendor.Error() + ": channel " + e.what
}
func (routeChangedError) Unwrap() error { return category.ErrNoVendor }

func isRouteChanged(err error) bool {
	var changed routeChangedError
	return errors.As(err, &changed)
}

const skipRouteChanged = "channel configuration changed"

// rests reports a route that only waits: it is not skipped for its account.
func (s *attemptSkip) rests() bool {
	return s.retryAfterSec > 0 && s.state != HealthCredentialPaused && (s.httpStatus < 400 || s.httpStatus == http.StatusTooManyRequests || s.httpStatus >= 500)
}

// allSkippedError answers a request whose routes were all passed over.
func allSkippedError(asked string, last *attemptSkip) error {
	cause := error(category.ErrNoVendor)
	if last.reason == skipRouteChanged {
		cause = routeChangedError{"configuration changed"}
	}
	return fmt.Errorf("%w: all deployments for %q are temporarily unavailable (%s)", cause, asked, last.reason)
}

// writeOutcomeUnknown answers a request that a provider may have accepted. It is
// never sent again, neither by the gateway nor by a client that reads the header.
var outcomeUnknownNextSteps = map[string]string{
	"en":    "Check this request ID in Request records or with your administrator before sending the request again.",
	"zh-CN": "请先在「请求记录」核对此请求 ID，或联系管理员确认结果，避免重复发送。",
}

func writeOutcomeUnknown(w http.ResponseWriter, status int, anthropic bool) {
	if status < 400 {
		status = http.StatusBadGateway
	}
	lang := serverFallbackLocale
	if sw, ok := w.(*statusWriter); ok && sw.errorLang != "" {
		lang = sw.errorLang
	}
	w.Header().Add("Vary", "Accept-Language")
	w.Header().Del(retryHeader)
	setRetryAdvice(w.Header(), modelErrorCodes["upstream_outcome_unknown"].retry)
	detail := map[string]string{
		"type":      "upstream_outcome_unknown",
		"code":      "upstream_outcome_unknown",
		"message":   model.ErrAcceptanceUnknown.Error(),
		"next_step": localized(outcomeUnknownNextSteps, lang),
	}
	response := map[string]any{"error": detail}
	if id := w.Header().Get("X-Tollarch-Request-Id"); id != "" {
		response["request_id"], detail["request_id"] = id, id
	}
	if anthropic {
		response["type"], detail["type"] = "error", "api_error"
	}
	writeJSON(w, status, response)
}

type modelErrorCode struct {
	status int // usual HTTP status; 200: inside a stream, too late for a header
	retry  retryAdvice
}

// modelErrorCodes has every code that a client of the model APIs can receive,
// with the advice that applies while nothing else is known. An entry with
// retryOpen has its reason in docs/api.md. TestEveryErrorCodeIsListed searches
// the source for codes that are missing here, and docs/api.md and the API
// reference of the console are checked against this table.
var modelErrorCodes = map[string]modelErrorCode{
	"rate_limited":           {503, retryLater},
	"principal_rate_limited": {429, retryLater},
	"batch_throttled":        {429, retryLater},
	"ledger_unavailable":     {503, retryLater},
	"upload_incomplete":      {408, retryLater},
	"reservation_released":   {409, retryLater},

	"no_vendor":                    {503, retryOpen},
	"guardrail_policy_unavailable": {503, retryOpen},
	"upstream_error":               {502, retryOpen},
	"upstream_credential_rejected": {502, retryOpen},
	"upstream_forbidden":           {502, retryOpen},
	"upstream_model_unavailable":   {502, retryOpen},
	"server_error":                 {200, retryOpen},
	"rate_limit_exceeded":          {200, retryOpen},
	"server_overloaded":            {200, retryOpen},
	"invalid_api_key":              {200, retryOpen},
	"insufficient_permissions":     {200, retryOpen},

	"upstream_outcome_unknown":  {502, retryUnsafe},
	"incompatible_tool_history": {502, retryUnsafe},
	"invalid_decision_output":   {502, retryUnsafe},

	"quota_exhausted":                      {429, retryUseless},
	"session_paused":                       {429, retryUseless},
	"unauthenticated":                      {401, retryUseless},
	"budget_exhausted":                     {402, retryUseless},
	"public_demo_day_limit":                {503, retryLater},
	"public_demo_visitor_limit":            {429, retryLater},
	"public_demo_not_available":            {403, retryUseless},
	"public_demo_full":                     {403, retryUseless},
	"not_entitled":                         {403, retryUseless},
	"zdr_policy_blocked":                   {403, retryUseless},
	"not_found":                            {404, retryUseless},
	"experimental_capability_hub_disabled": {404, retryUseless},
	"conflict":                             {409, retryUseless},
	"request_too_large":                    {413, retryUseless},
	"unsupported_content_encoding":         {415, retryUseless},
	"unpriced_model":                       {503, retryUseless},
	"missing_exchange_rate":                {503, retryUseless},
	"setup_required":                       {503, retryUseless},
	"guardrail_policy_unusable":            {503, retryUseless},

	"secret_detected":                {400, retryUseless},
	"invalid_request":                {400, retryUseless},
	"request_cost_unbounded":         {400, retryUseless},
	"unsupported_request_format":     {400, retryUseless},
	"unsupported_model_input":        {400, retryUseless},
	"image_input_disabled":           {400, retryUseless},
	"video_input_disabled":           {400, retryUseless},
	"video_link_unsupported":         {400, retryUseless},
	"video_type_unsupported":         {400, retryUseless},
	"video_too_large":                {413, retryUseless},
	"invalid_session_pin":            {400, retryUseless},
	"session_pin_required":           {400, retryUseless},
	"provider_conflict":              {400, retryUseless},
	"invalid_request_error":          {400, retryUseless},
	"context_length_exceeded":        {400, retryUseless},
	"max_tokens_required":            {400, retryUseless},
	"unsupported_feature":            {400, retryUseless},
	"unsupported_parameter":          {400, retryUseless},
	"conflicting_token_limits":       {400, retryUseless},
	"invalid_reasoning_effort":       {400, retryUseless},
	"unsupported_reasoning_effort":   {400, retryUseless},
	"conflicting_reasoning_controls": {400, retryUseless},
	"provider_routing_disabled":      {400, retryUseless},
	"invalid_provider_field_type":    {400, retryUseless},
	"empty_provider_field":           {400, retryUseless},
	"unknown_provider_field":         {400, retryUseless},
	"too_many_provider_entries":      {400, retryUseless},
	"invalid_provider_id":            {400, retryUseless},
	"duplicate_provider_entry":       {400, retryUseless},
	"conflicting_provider_filters":   {400, retryUseless},
}
