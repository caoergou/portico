package provider

import (
	"net/http"
	"strings"
)

// FailureClass names why an upstream attempt did not succeed, decided from the
// HTTP status, structured error type/code, inline base_resp status_code, and
// fixed documented phrases. Raw provider message text is never kept.
type FailureClass string

const (
	FailureNone             FailureClass = ""
	FailureBalanceExhausted FailureClass = "balance_exhausted"
	FailureKeyInvalid       FailureClass = "key_invalid"
	FailureModelNotFound    FailureClass = "model_not_found"
	FailureRegionRefused    FailureClass = "region_refused"
	FailureOverloaded       FailureClass = "overloaded"
	FailureRateLimited      FailureClass = "rate_limited"
	FailureContextTooLong   FailureClass = "context_too_long"
	FailureContentRefused   FailureClass = "content_refused"
)

// FailurePhrase is a closed token extracted transiently from an upstream error
// message before the raw message bytes are discarded (INV-07, INV-11).
type FailurePhrase string

const (
	PhraseNone             FailurePhrase = ""
	PhraseCreditBalanceLow FailurePhrase = "credit_balance_low"
	PhrasePromptTooLong    FailurePhrase = "prompt_too_long"
	PhraseInvalidAPIKey    FailurePhrase = "invalid_api_key"
	PhraseModelNotFound    FailurePhrase = "model_not_found"
	PhraseRegionRefused    FailurePhrase = "region_refused"
	PhraseContentRefused   FailurePhrase = "content_refused"
)

// FailureSignal carries only non-echoing classification signals extracted from
// an upstream failure body.
type FailureSignal struct {
	Status   int
	Type     string
	Code     string
	Param    string
	BaseCode int
	Phrase   FailurePhrase
}

type failureRule struct {
	status   int // 0 matches any non-5xx status when another field is set
	errType  string
	code     string
	baseCode int
	phrase   FailurePhrase
	class    FailureClass
}

func (r failureRule) matches(sig FailureSignal) bool {
	if r.status != 0 && r.status != sig.Status {
		return false
	}
	if r.status == 0 && sig.Status >= 500 {
		return false
	}
	if r.errType != "" && r.errType != sig.Type {
		return false
	}
	if r.code != "" && r.code != sig.Code {
		return false
	}
	if r.baseCode != 0 && r.baseCode != sig.BaseCode {
		return false
	}
	if r.phrase != "" && r.phrase != sig.Phrase {
		return false
	}
	return r.status != 0 || r.errType != "" || r.code != "" || r.baseCode != 0 || r.phrase != ""
}

var documentedPhrases = []struct {
	needle string
	phrase FailurePhrase
}{
	// Context length / token window phrases (checked first so messages mentioning
	// token limits or context limits do not collide with billing quota substrings).
	{"prompt is too long", PhrasePromptTooLong},
	{"maximum context length", PhrasePromptTooLong},
	{"context_length_exceeded", PhrasePromptTooLong},
	{"context length exceeded", PhrasePromptTooLong},
	{"context window", PhrasePromptTooLong},
	{"exceeds the maximum number of tokens", PhrasePromptTooLong},
	{"token count exceeds", PhrasePromptTooLong},
	{"input length and max_tokens exceed context limit", PhrasePromptTooLong},
	{"input is too long for requested model", PhrasePromptTooLong},
	{"range of input length should be", PhrasePromptTooLong},
	{"input token length too long", PhrasePromptTooLong},
	{"input token length exceeds", PhrasePromptTooLong},
	{"exceed max tokens", PhrasePromptTooLong},
	{"context token limit", PhrasePromptTooLong},
	{"input token limit", PhrasePromptTooLong},
	{"prompt token limit", PhrasePromptTooLong},
	{"上下文长度", PhrasePromptTooLong},
	{"超过最大长度", PhrasePromptTooLong},

	// Balance / billing phrases.
	{"credit balance is too low", PhraseCreditBalanceLow},
	{"insufficient balance", PhraseCreditBalanceLow},
	{"insufficient credit", PhraseCreditBalanceLow},
	{"insufficient funds", PhraseCreditBalanceLow},
	{"arrearage", PhraseCreditBalanceLow},
	{"billing hard limit", PhraseCreditBalanceLow},
	{"exceeded your current quota", PhraseCreditBalanceLow},
	{"account overdue", PhraseCreditBalanceLow},
	{"账户余额不足", PhraseCreditBalanceLow},
	{"账号已欠费", PhraseCreditBalanceLow},
	{"账户已欠费", PhraseCreditBalanceLow},

	// Region / location refusal phrases.
	{"unsupported_country_region_territory", PhraseRegionRefused},
	{"country, region, or territory not supported", PhraseRegionRefused},
	{"user location is not supported", PhraseRegionRefused},
	{"not available in your country", PhraseRegionRefused},
	{"not available in your region", PhraseRegionRefused},
	{"region is not supported", PhraseRegionRefused},

	// Invalid / revoked API key phrases.
	{"api key not valid", PhraseInvalidAPIKey},
	{"invalid api key", PhraseInvalidAPIKey},
	{"incorrect api key", PhraseInvalidAPIKey},
	{"invalid x-api-key", PhraseInvalidAPIKey},
	{"authentication fails", PhraseInvalidAPIKey},
	{"invalid authentication", PhraseInvalidAPIKey},
	{"api key expired", PhraseInvalidAPIKey},

	// Content / safety policy refusal phrases.
	{"output blocked by content filtering policy", PhraseContentRefused},
	{"content filtering policy", PhraseContentRefused},
	{"content exists risk", PhraseContentRefused},
	{"data inspection failed", PhraseContentRefused},
	{"content policy", PhraseContentRefused},
	{"sensitive content", PhraseContentRefused},
	{"不安全或敏感内容", PhraseContentRefused},

	// Missing / retired model phrases (must explicitly name the model so a
	// nonexistent file/tool/schema ID on HTTP 400 does not cool a shared route).
	{"model does not exist", PhraseModelNotFound},
	{"model is not exist", PhraseModelNotFound},
	{"model not found", PhraseModelNotFound},
	{"not found the model", PhraseModelNotFound},
	{"not support model", PhraseModelNotFound},
	{"模型不存在", PhraseModelNotFound},
}

// isOutputTokenLimitMsg detects messages referring to output token limits
// (max_tokens / max_completion_tokens / output token) so they are not
// misclassified as context-window overflows.
func isOutputTokenLimitMsg(lower string) bool {
	return strings.Contains(lower, "max_tokens") ||
		strings.Contains(lower, "max_completion_tokens") ||
		strings.Contains(lower, "output token")
}

// ExtractFailurePhrase matches fixed documented provider error phrases in msg
// and returns a fixed enum token so callers can discard msg immediately.
func ExtractFailurePhrase(msg string) FailurePhrase {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return PhraseNone
	}
	for _, entry := range documentedPhrases {
		if entry.phrase == PhrasePromptTooLong && isOutputTokenLimitMsg(lower) &&
			!strings.Contains(lower, "context") && !strings.Contains(lower, "input length") && !strings.Contains(lower, "prompt is too long") {
			continue
		}
		if strings.Contains(lower, entry.needle) {
			return entry.phrase
		}
	}
	// Match OpenAI-style "The model `<name>` does not exist" where the model name
	// sits between "model" and "does not exist".
	if mi := strings.Index(lower, "model "); mi >= 0 && strings.Contains(lower[mi:], "does not exist") {
		return PhraseModelNotFound
	}
	return PhraseNone
}

// ClassifyFailure classifies an upstream failure signal.
//
// For 5xx responses (Status >= 500), ONLY documented rules declared on the
// account's registered supplier Definition match (.agents/rules/protocol.md P1);
// accounts without a registered providerID or unregistered 5xx identities return
// FailureNone so unconfirmed server errors are never replayed.
//
// For non-5xx responses (4xx and HTTP 200 inline error envelopes), supplier
// rules run first when providerID is registered, followed by protocol-standard
// 4xx and inline base_resp rules.
func ClassifyFailure(providerID string, sig FailureSignal) FailureClass {
	if def, ok := Lookup(strings.TrimSpace(providerID)); ok {
		for _, rule := range def.failures {
			if rule.matches(sig) {
				return rule.class
			}
		}
	}
	if sig.Status >= 500 {
		return FailureNone
	}
	if sig.BaseCode != 0 {
		if class := classifyBaseRespCode(sig.BaseCode); class != FailureNone {
			return class
		}
	}
	return classifyStandardNon5xx(sig)
}

// classifyBaseRespCode handles documented MiniMax-compatible base_resp.status_code
// values even when an aggregator or custom endpoint forwards the envelope.
func classifyBaseRespCode(code int) FailureClass {
	switch code {
	case 1004, 2049, 2057:
		return FailureKeyInvalid
	case 1008, 2053, 2067:
		return FailureBalanceExhausted
	case 1002, 1041, 1045, 2045, 2046, 2047, 2056, 2062:
		return FailureRateLimited
	case 1039:
		return FailureContextTooLong
	case 1026, 1027, 1046:
		return FailureContentRefused
	case 2022, 2061:
		return FailureModelNotFound
	case 2064:
		return FailureOverloaded
	default:
		return FailureNone
	}
}

func classifyStandardNon5xx(sig FailureSignal) FailureClass {
	// 1. Explicit structured error codes and types across OpenAI, Anthropic, and Google RPC formats.
	switch sig.Code {
	case "context_length_exceeded", "model_context_window_exceeded", "request_too_large":
		return FailureContextTooLong
	case "insufficient_quota", "billing_hard_limit_reached", "credit_balance_exhausted",
		"organization_spend_limit_exceeded", "project_spend_limit_exceeded",
		"api_key_spend_limit_exceeded", "organization_usage_limit_exceeded",
		"billing_not_active", "Arrearage", "AllocationQuota.FreeTierOnly",
		"AccountOverdueError", "BILLING_DISABLED", "1113":
		return FailureBalanceExhausted
	case "invalid_api_key", "account_deactivated", "API_KEY_INVALID", "InvalidApiKey",
		"incorrect_api_key_error", "invalid_authentication_error":
		return FailureKeyInvalid
	case "model_not_found", "ModelNotFound", "InvalidEndpointOrModel.NotFound", "1211":
		return FailureModelNotFound
	case "unsupported_country_region_territory", "USER_LOCATION_DENIED":
		return FailureRegionRefused
	case "content_policy_violation", "content_filter", "DataInspectionFailed",
		"data_inspection_failed", "SensitiveContentDetected", "1301":
		return FailureContentRefused
	case "rate_limit_exceeded", "Throttling", "Throttling.RateQuota", "Throttling.AllocationQuota", "LimitRequests":
		return FailureRateLimited
	}

	switch sig.Type {
	case "request_too_large":
		return FailureContextTooLong
	case "insufficient_quota", "exceeded_current_quota_error", "billing_error":
		return FailureBalanceExhausted
	case "authentication_error", "invalid_authentication_error", "incorrect_api_key_error":
		return FailureKeyInvalid
	case "not_found_error", "resource_not_found_error":
		return FailureModelNotFound
	case "content_filter":
		return FailureContentRefused
	case "engine_overloaded_error":
		return FailureOverloaded
	case "rate_limit_error", "rate_limit_reached_error":
		return FailureRateLimited
	}

	// 2. Documented phrases combined with compatible HTTP status codes.
	switch sig.Phrase {
	case PhrasePromptTooLong:
		if sig.Param == "max_tokens" || sig.Param == "max_completion_tokens" {
			break
		}
		if sig.Status == http.StatusBadRequest || sig.Status == http.StatusRequestEntityTooLarge || sig.Status == http.StatusUnprocessableEntity || sig.BaseCode != 0 {
			return FailureContextTooLong
		}
	case PhraseCreditBalanceLow:
		if sig.Status == http.StatusBadRequest || sig.Status == http.StatusPaymentRequired || sig.Status == http.StatusForbidden || sig.Status == http.StatusTooManyRequests || sig.BaseCode != 0 {
			return FailureBalanceExhausted
		}
	case PhraseRegionRefused:
		if sig.Status == http.StatusBadRequest || sig.Status == http.StatusForbidden || sig.BaseCode != 0 {
			return FailureRegionRefused
		}
	case PhraseInvalidAPIKey:
		if sig.Status == http.StatusBadRequest || sig.Status == http.StatusUnauthorized || sig.Status == http.StatusForbidden || sig.BaseCode != 0 {
			return FailureKeyInvalid
		}
	case PhraseContentRefused:
		if sig.Status == http.StatusBadRequest || sig.Status == http.StatusForbidden || sig.Status == http.StatusUnprocessableEntity || sig.BaseCode != 0 {
			return FailureContentRefused
		}
	case PhraseModelNotFound:
		if sig.Status == http.StatusBadRequest || sig.Status == http.StatusNotFound || sig.BaseCode != 0 {
			return FailureModelNotFound
		}
	}

	if sig.Status == http.StatusBadRequest && sig.Param == "model" {
		return FailureModelNotFound
	}

	// 3. Unambiguous HTTP status codes.
	switch sig.Status {
	case http.StatusPaymentRequired:
		return FailureBalanceExhausted
	case http.StatusUnauthorized:
		return FailureKeyInvalid
	case http.StatusNotFound:
		return FailureModelNotFound
	case http.StatusTooManyRequests:
		return FailureRateLimited
	}
	return FailureNone
}
