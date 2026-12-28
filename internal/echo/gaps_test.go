package echo

import (
	"compress/gzip"
	"io"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestOneQuotedCharacterIsFound(t *testing.T) {
	for _, word := range []string{"蓝", "蓝鹭", "🙂"} {
		request := JSON(body("请写 " + word + " 吧"))
		only := JSON([]byte(`{"messages":[{"content":"` + word + `"}]}`))
		for _, reply := range []string{"Rejected '" + word + "'", `{"error":{"message":"Rejected \"` + word + `\" here"}}`, `{"error":{"message":"bad","param":"` + word + `"}}`, "Rejected: " + word, "拒绝「" + word + "」", `值"` + word + `"无效`} {
			for _, source := range []Source{request, only} {
				if got := mask(t, reply, nil, source); strings.Contains(got, word) || !strings.Contains(got, mark) {
					t.Errorf("%s became %s", reply, got)
				}
			}
		}
	}
}

// Text that is equal byte for byte matches, whatever escapes it holds.
func TestEqualTextWithEscapesIsFound(t *testing.T) {
	for _, text := range []string{
		"alphabravo%2563harliedelta", "alphabravo%252563harliedelta", "alphabravo&amp;#99;harliedelta", "alphabravo&amp;amp;lt;harliedelta",
		`alphabravo\u0025\u0036\u0033harliedelta`, `alphabravo\\x63harliedelta`, "%41%42%43%44%45%46%47%48%49%4a%4b%4c", "%2541%2542%2543%2544%2545%2546%2547%2548%2549%254a%254b%254c", `\u005cu0063harliedelta golf`,
		"50%41 alphabravo", "a%zz%4&b;c&#x;delta echo golf",
	} {
		for shape, reply := range map[string]string{
			"text": "value " + text + " refused", "JSON": `{"error":{"message":` + quoted("value "+text+" refused") + `}}`, "encoded": "value " + url.QueryEscape(text) + " refused",
		} {
			for from, source := range map[string]Source{"as sent": JSON(body(text)), "decoded": Value(map[string]any{"content": text})} {
				got := mask(t, reply, nil, source)
				if !strings.Contains(got, mark) || strings.Contains(got, "harlie") || strings.Contains(got, "alphabravo") || strings.Contains(got, "%42") || !strings.Contains(got, "refused") {
					t.Errorf("%s, %s, %s: %s", text, shape, from, got)
				}
			}
		}
	}
}

// Six letters are too few, but as they were written there are eighteen characters.
func TestShortEncodedTextIsFoundAsWritten(t *testing.T) {
	if got := mask(t, "value %41%42%43%44%45%46 refused", nil, JSON(body("my %41%42%43%44%45%46 text"))); strings.Contains(got, "42") {
		t.Error(got)
	}
}

func TestShortPhraseIsFound(t *testing.T) {
	for _, reply := range []string{"Value jade fox is disallowed", `{"error":{"message":"Value jade fox is disallowed"}}`, "Value Jade-Fox is disallowed"} {
		if got := mask(t, reply, nil, JSON(body("please say jade fox now"))); got != strings.ReplaceAll(strings.ReplaceAll(reply, "jade fox", mark), "Jade-Fox", mark) {
			t.Errorf("%s became %s", reply, got)
		}
	}
}

func TestTruncatedRequestIsNotCompared(t *testing.T) {
	for _, request := range []string{``, `{"content":"text`, `{"content":"text"`, `{"content":["a","b"]`, `{"content":tr`, `{"content":"text\`, `{"a":12`, `{"a"`, `{"a":1}}`} {
		if spans, err := Find("text", nil, JSON([]byte(request))); err == nil {
			t.Errorf("%s was compared: %v", request, spans)
		}
	}
	// A reply may be cut.
	if got := mask(t, `{"error":{"message":"value alphabravo char`, nil, JSON(body("alphabravo charlie"))); strings.Contains(got, "alpha") {
		t.Error(got)
	}
}

// Reasons that providers give, in their own words.
var reasons = []struct {
	maskedBesideLongPrompt bool
	message                string
}{
	{false, "model not enabled for this workspace"},
	{true, "The model `gpt-5` does not exist or you do not have access to it."},
	{false, "Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead."},
	{false, "Unsupported value: 'temperature' does not support 0.2 with this model. Only the default (1) value is supported."},
	{false, "This model's maximum context length is 128000 tokens. However, your messages resulted in 130512 tokens. Please reduce the length of the messages."},
	{true, "prompt is too long: 215123 tokens > 200000 maximum"},
	{true, "max_tokens: 100000 > 64000, which is the maximum allowed number of output tokens for this model"},
	{false, "messages: roles must alternate between \"user\" and \"assistant\", but found multiple \"user\" roles in a row"},
	{true, "messages.3.content.0.tool_result: unexpected `tool_use_id` found in `tool_result` blocks. Each `tool_result` block must have a corresponding `tool_use` block in the previous message."},
	{true, "An assistant message with 'tool_calls' must be followed by tool messages responding to each 'tool_call_id'."},
	{false, "Your credit balance is too low to access the API. Please go to Plans & Billing to upgrade or purchase credits."},
	{true, "You exceeded your current quota, please check your plan and billing details."},
	{true, "Rate limit reached for requests per min (RPM): Limit 500, Used 500, Requested 1. Please try again in 120ms."},
	{false, "Requests rate limit exceeded, please try again later"},
	{false, "Number of request tokens has exceeded your per-minute rate limit"},
	{false, "Overloaded"},
	{false, "The server had an error while processing your request. Sorry about that!"},
	{true, "Incorrect API key provided. You can find your API key at https://platform.example.com/account/api-keys."},
	{true, "Authentication Fails, Your api key is invalid"},
	{false, "Your request was rejected as a result of our safety system. Your prompt may contain text that is not allowed by our safety system."},
	{false, "Output data may contain inappropriate content."},
	{false, "Input data may contain inappropriate content."},
	{true, "Invalid schema for function 'lookup': In context=('properties', 'q'), 'type' is not specified."},
	{true, "Invalid 'tools[0].function.name': string does not match pattern. Expected a string that matches the pattern '^[a-zA-Z0-9_-]+$'."},
	{true, "Image URL could not be downloaded. Please check that the URL is accessible."},
	{false, "Could not process image"},
	{false, "Request payload size exceeds the limit: 20971520 bytes."},
	{true, "Please ensure that function call turn comes immediately after a user turn or after a function response turn."},
	{false, "API key not valid. Please pass a valid API key."},
	{false, "Resource has been exhausted (e.g. check quota)."},
	{false, "The model is overloaded. Please try again later."},
	{true, "User location is not supported for the API use."},
	{false, "InternalError.Algo.InvalidParameter: Range of max_tokens should be [1, 8192]"},
	{false, "Access denied, please make sure your account is in good standing."},
	{false, "Free allocated quota exceeded."},
	{false, "thinking.budget_tokens: Input should be greater than or equal to 1024"},
	{false, "This response_format type is unavailable now"},
	{true, "Failed to deserialize the JSON body into the target type: messages[0]: missing field `content` at line 1 column 120"},
	{true, "The parameter `reasoning_effort` specified in the request are not valid: expected `low`, `medium`, `high`, but got `max`"},
	{true, "invalid params, tool result's tool id not found"},
	{false, "请求参数有误，请检查后重试"},
	{false, "该模型当前访问量过大，请您稍后再试"},
	{false, "余额不足或无可用资源包，请充值。"},
	{true, "<html><head><title>504 Gateway Time-out</title></head><body><center><h1>504 Gateway Time-out</h1></center><hr><center>nginx</center></body></html>"},
}

// The fixture freezes the original prompt at cbace057. Concatenate docs/*.md,
// then docs/guide/*.md (each in lexical order), README.md, DESIGN.md and
// PRODUCT.md without separators. Editing a guide must not move the baseline.
func TestReasonsStayBesideALongPrompt(t *testing.T) {
	limit := maxElapsed
	maxElapsed = time.Minute
	defer func() { maxElapsed = limit }()
	f, err := os.Open("testdata/long-prompt.txt.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	prompt, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	if len(prompt) < 200<<10 {
		t.Fatalf("only %d bytes of text", len(prompt))
	}
	request := JSON(body(string(prompt)))
	changed := 0
	for _, reason := range reasons {
		reply := `{"error":{"message":` + quoted(reason.message) + `}}`
		masked := mask(t, reply, nil, request) != reply
		if masked {
			changed++
		}
		if masked != reason.maskedBesideLongPrompt {
			t.Errorf("masked = %t, want %t for %q", masked, reason.maskedBesideLongPrompt, reason.message)
		}
	}
	t.Logf("%d of %d reasons changed beside %d KB", changed, len(reasons), len(prompt)>>10)
	if changed != 18 {
		t.Errorf("masked %d reasons, want 18", changed)
	}
}

// Beside a request of ordinary size every reason stays whole.
func TestReasonsStayBesideAShortPrompt(t *testing.T) {
	request := JSON(body("Please check why the build failed, then update the config file and run all tests again. Do not change the public interface. The error says the value is not valid."))
	for _, reason := range reasons {
		reply := `{"error":{"message":` + quoted(reason.message) + `}}`
		if got := mask(t, reply, nil, request); got != reply {
			t.Errorf("%s", got)
		}
	}
}
