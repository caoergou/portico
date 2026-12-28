package provider

import "testing"

func TestExtractFailurePhraseDiscardsRawTextAndMatchesDocumentedPhrases(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		msg  string
		want FailurePhrase
	}{
		{"anthropic low balance", "Your credit balance is too low to access the Anthropic API. Secret: sk-123", PhraseCreditBalanceLow},
		{"minimax insufficient balance", "insufficient balance for account", PhraseCreditBalanceLow},
		{"qwen arrearage text", "Account is in Arrearage, please top up", PhraseCreditBalanceLow},
		{"anthropic prompt too long", "prompt is too long: 205123 tokens > 200000 maximum", PhrasePromptTooLong},
		{"openai max context", "This model's maximum context length is 128000 tokens. However, your messages resulted in 140000 tokens.", PhrasePromptTooLong},
		{"gemini max tokens", "The input token count (1200000) exceeds the maximum number of tokens allowed (1048576).", PhrasePromptTooLong},
		{"bedrock input too long", "Input is too long for requested model.", PhrasePromptTooLong},
		{"qwen input range", "Range of input length should be [1, 131072]", PhrasePromptTooLong},
		{"kimi input token length", "Input token length too long", PhrasePromptTooLong},
		{"gemini invalid key", "API key not valid. Please pass a valid API key.", PhraseInvalidAPIKey},
		{"openai invalid key", "Incorrect API key provided: sk-proj-****.", PhraseInvalidAPIKey},
		{"gemini unsupported location", "User location is not supported for the API use.", PhraseRegionRefused},
		{"anthropic unsupported country", "Anthropic API is not available in your country or region.", PhraseRegionRefused},
		{"deepseek content risk", "Content Exists Risk", PhraseContentRefused},
		{"anthropic content filtering", "Output blocked by content filtering policy", PhraseContentRefused},
		{"openai model missing", "The model `gpt-retired` does not exist or you do not have access to it.", PhraseModelNotFound},
		{"ordinary generic error", "something unexpected happened with secret prompt text", PhraseNone},
	}
	for _, tc := range cases {
		if got := ExtractFailurePhrase(tc.msg); got != tc.want {
			t.Errorf("%s: ExtractFailurePhrase(%q) = %q, want %q", tc.name, tc.msg, got, tc.want)
		}
	}
}

func TestClassifyFailurePerProviderAndStandardSignals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		providerID string
		sig        FailureSignal
		want       FailureClass
	}{
		// Strict P1 5xx rules: only registered supplier + status + identity matches FailureOverloaded.
		{"anthropic 529 overloaded_error", "anthropic", FailureSignal{Status: 529, Type: "overloaded_error"}, FailureOverloaded},
		{"anthropic 529 wrong type", "anthropic", FailureSignal{Status: 529, Type: "api_error"}, FailureNone},
		{"openai 503 overloaded", "openai", FailureSignal{Status: 503, Type: "service_unavailable_error", Code: "server_is_overloaded"}, FailureOverloaded},
		{"openai 503 wrong code", "openai", FailureSignal{Status: 503, Type: "service_unavailable_error", Code: "server_error"}, FailureNone},
		{"deepseek 503 openai body unregistered", "deepseek", FailureSignal{Status: 503, Type: "service_unavailable_error", Code: "server_is_overloaded"}, FailureNone},
		{"no provider 503 openai body", "", FailureSignal{Status: 503, Type: "service_unavailable_error", Code: "server_is_overloaded"}, FailureNone},
		{"gemini 503 UNAVAILABLE", "gemini", FailureSignal{Status: 503, Type: "UNAVAILABLE"}, FailureOverloaded},
		{"vertex 503 UNAVAILABLE", "google-vertex", FailureSignal{Status: 503, Type: "UNAVAILABLE"}, FailureOverloaded},
		{"qwen 503 ServiceUnavailable", "qwen", FailureSignal{Status: 503, Code: "ServiceUnavailable"}, FailureOverloaded},
		{"qwen 503 service_unavailable", "qwen", FailureSignal{Status: 503, Code: "service_unavailable"}, FailureOverloaded},
		{"kimi 503 server_unavailable", "moonshotai-cn", FailureSignal{Status: 503, Type: "server_unavailable"}, FailureOverloaded},

		// MiniMax HTTP 200 inline base_resp.status_code rules.
		{"minimax 200 1008 balance", "minimax-cn", FailureSignal{Status: 200, BaseCode: 1008}, FailureBalanceExhausted},
		{"minimax 200 2053 credit", "minimax-cn", FailureSignal{Status: 200, BaseCode: 2053}, FailureBalanceExhausted},
		{"minimax 200 1004 auth", "minimax-cn", FailureSignal{Status: 200, BaseCode: 1004}, FailureKeyInvalid},
		{"minimax 200 2049 invalid key", "minimax-cn", FailureSignal{Status: 200, BaseCode: 2049}, FailureKeyInvalid},
		{"minimax 200 1002 rate limit", "minimax-cn", FailureSignal{Status: 200, BaseCode: 1002}, FailureRateLimited},
		{"minimax 200 2045 growth limit", "minimax-cn", FailureSignal{Status: 200, BaseCode: 2045}, FailureRateLimited},
		{"minimax 200 1039 token limit", "minimax-cn", FailureSignal{Status: 200, BaseCode: 1039}, FailureContextTooLong},
		{"minimax 200 1026 input sensitive", "minimax-cn", FailureSignal{Status: 200, BaseCode: 1026}, FailureContentRefused},
		{"minimax 200 1027 output sensitive", "minimax-cn", FailureSignal{Status: 200, BaseCode: 1027}, FailureContentRefused},
		{"minimax 200 2022 model missing", "minimax-cn", FailureSignal{Status: 200, BaseCode: 2022}, FailureModelNotFound},
		{"minimax 200 2064 high load", "minimax-cn", FailureSignal{Status: 200, BaseCode: 2064}, FailureOverloaded},

		// Balance exhausted across suppliers.
		{"deepseek 402", "deepseek", FailureSignal{Status: 402}, FailureBalanceExhausted},
		{"openrouter 402", "openrouter", FailureSignal{Status: 402}, FailureBalanceExhausted},
		{"openai 429 insufficient_quota", "openai", FailureSignal{Status: 429, Type: "insufficient_quota", Code: "insufficient_quota"}, FailureBalanceExhausted},
		{"openai 400 billing_hard_limit_reached", "openai", FailureSignal{Status: 400, Code: "billing_hard_limit_reached"}, FailureBalanceExhausted},
		{"anthropic 400 credit balance low", "anthropic", FailureSignal{Status: 400, Type: "invalid_request_error", Phrase: PhraseCreditBalanceLow}, FailureBalanceExhausted},
		{"qwen 400 Arrearage", "qwen", FailureSignal{Status: 400, Code: "Arrearage"}, FailureBalanceExhausted},
		{"kimi 429 exceeded_current_quota_error", "moonshotai-cn", FailureSignal{Status: 429, Type: "exceeded_current_quota_error"}, FailureBalanceExhausted},
		{"zhipu 429 1113", "zhipuai", FailureSignal{Status: 429, Code: "1113"}, FailureBalanceExhausted},
		{"volcengine 403 AccountOverdueError", "volcengine", FailureSignal{Status: 403, Code: "AccountOverdueError"}, FailureBalanceExhausted},

		// Key invalid across suppliers.
		{"openai 401 invalid_api_key", "openai", FailureSignal{Status: 401, Code: "invalid_api_key"}, FailureKeyInvalid},
		{"anthropic 401 authentication_error", "anthropic", FailureSignal{Status: 401, Type: "authentication_error"}, FailureKeyInvalid},
		{"gemini 400 API_KEY_INVALID", "gemini", FailureSignal{Status: 400, Type: "INVALID_ARGUMENT", Code: "API_KEY_INVALID"}, FailureKeyInvalid},
		{"gemini 400 invalid key phrase", "gemini", FailureSignal{Status: 400, Type: "INVALID_ARGUMENT", Phrase: PhraseInvalidAPIKey}, FailureKeyInvalid},
		{"zhipu 401 1002", "zhipuai", FailureSignal{Status: 401, Code: "1002"}, FailureKeyInvalid},

		// Model not found across suppliers.
		{"openai 404 model_not_found", "openai", FailureSignal{Status: 404, Code: "model_not_found"}, FailureModelNotFound},
		{"anthropic 404 not_found_error", "anthropic", FailureSignal{Status: 404, Type: "not_found_error"}, FailureModelNotFound},
		{"zhipu 400 1211", "zhipuai", FailureSignal{Status: 400, Code: "1211"}, FailureModelNotFound},
		{"volcengine 404 InvalidEndpointOrModel.NotFound", "volcengine", FailureSignal{Status: 404, Code: "InvalidEndpointOrModel.NotFound"}, FailureModelNotFound},

		// Region refused across suppliers.
		{"openai 403 unsupported_country_region_territory", "openai", FailureSignal{Status: 403, Code: "unsupported_country_region_territory"}, FailureRegionRefused},
		{"gemini 400 FAILED_PRECONDITION location", "gemini", FailureSignal{Status: 400, Type: "FAILED_PRECONDITION", Phrase: PhraseRegionRefused}, FailureRegionRefused},
		{"anthropic 403 region phrase", "anthropic", FailureSignal{Status: 403, Type: "permission_error", Phrase: PhraseRegionRefused}, FailureRegionRefused},

		// Overloaded (429 supplier-specific) & Rate limited.
		{"kimi 429 engine_overloaded_error", "moonshotai-cn", FailureSignal{Status: 429, Type: "engine_overloaded_error"}, FailureOverloaded},
		{"zhipu 429 1305", "zhipuai", FailureSignal{Status: 429, Code: "1305"}, FailureOverloaded},
		{"generic 429 rate_limited", "", FailureSignal{Status: 429}, FailureRateLimited},
		{"qwen 429 Throttling.RateQuota", "qwen", FailureSignal{Status: 429, Code: "Throttling.RateQuota"}, FailureRateLimited},

		// Context too long across suppliers.
		{"openai 400 context_length_exceeded", "openai", FailureSignal{Status: 400, Type: "invalid_request_error", Code: "context_length_exceeded"}, FailureContextTooLong},
		{"anthropic 400 prompt too long", "anthropic", FailureSignal{Status: 400, Type: "invalid_request_error", Phrase: PhrasePromptTooLong}, FailureContextTooLong},
		{"anthropic 413 request_too_large", "anthropic", FailureSignal{Status: 413, Type: "request_too_large"}, FailureContextTooLong},
		{"gemini 400 max tokens phrase", "gemini", FailureSignal{Status: 400, Type: "INVALID_ARGUMENT", Phrase: PhrasePromptTooLong}, FailureContextTooLong},
		{"qwen 400 InvalidParameter input range", "qwen", FailureSignal{Status: 400, Code: "InvalidParameter", Phrase: PhrasePromptTooLong}, FailureContextTooLong},
		{"bedrock 400 input too long", "amazon-bedrock", FailureSignal{Status: 400, Phrase: PhrasePromptTooLong}, FailureContextTooLong},

		// Content refused across suppliers.
		{"openai 400 content_policy_violation", "openai", FailureSignal{Status: 400, Code: "content_policy_violation"}, FailureContentRefused},
		{"qwen 400 DataInspectionFailed", "qwen", FailureSignal{Status: 400, Code: "DataInspectionFailed"}, FailureContentRefused},
		{"zhipu 400 1301", "zhipuai", FailureSignal{Status: 400, Code: "1301"}, FailureContentRefused},
		{"deepseek 400 content risk phrase", "deepseek", FailureSignal{Status: 400, Phrase: PhraseContentRefused}, FailureContentRefused},

		// Plain generic 400 without context/content/balance/key signal stays FailureNone.
		{"generic 400 invalid temperature", "openai", FailureSignal{Status: 400, Type: "invalid_request_error"}, FailureNone},
		// Param guards for false-positive prevention.
		{"400 prompt phrase with max_tokens param", "openai", FailureSignal{Status: 400, Param: "max_tokens", Phrase: PhrasePromptTooLong}, FailureNone},
		{"400 prompt phrase with max_completion_tokens param", "openai", FailureSignal{Status: 400, Param: "max_completion_tokens", Phrase: PhrasePromptTooLong}, FailureNone},
		{"400 with param=model", "openai", FailureSignal{Status: 400, Param: "model"}, FailureModelNotFound},
	}
	for _, tc := range cases {
		if got := ClassifyFailure(tc.providerID, tc.sig); got != tc.want {
			t.Errorf("%s: ClassifyFailure(%q, %+v) = %q, want %q", tc.name, tc.providerID, tc.sig, got, tc.want)
		}
	}
}
