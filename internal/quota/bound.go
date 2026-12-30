package quota

import (
	"encoding/json"
	"errors"
	"maps"
	"math"
	"math/big"
	"reflect"

	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

var (
	ErrUnpriced = errors.New("model pricing is unavailable")
	ErrNoBound  = errors.New("model request has no known maximum charge")
)

// Output uses the caller's cap if present. A malformed cap is not a missing cap.
func Output(body map[string]any, protocol string, fallback int) (int64, error) {
	keys := []string{"max_tokens"}
	switch protocol {
	case "openai-chat", "", "mock":
		keys = append(keys, "max_completion_tokens")
	case "openai-responses":
		keys = []string{"max_output_tokens"}
	case "gemini":
		return geminiOutput(body, fallback)
	}
	var limit int64
	for _, key := range keys {
		if v, present := body[key]; present {
			n, ok := positiveCount(v)
			if !ok || limit != 0 {
				return 0, ErrNoBound
			}
			limit = n
		}
	}
	if limit != 0 {
		return limit, nil
	}
	if fallback < 1 || int64(fallback) > maxCount {
		return 0, ErrNoBound
	}
	return int64(fallback), nil
}

const maxCount = 1<<53 - 1

func exactInt(v any) (int64, bool) {
	switch n := v.(type) {
	case float64:
		if !math.IsNaN(n) && !math.IsInf(n, 0) && n >= -maxCount && n <= maxCount && n == math.Trunc(n) {
			return int64(n), true
		}
	case int:
		return int64(n), int64(n) >= -maxCount && int64(n) <= maxCount
	case int64:
		return n, n >= -maxCount && n <= maxCount
	case json.Number:
		i, err := n.Int64()
		return i, err == nil && i >= -maxCount && i <= maxCount
	}
	return 0, false
}

// WithSearchFee adds the account’s USD search fee in millionths, saturating
// for the same large quantities as a token reservation.
func WithSearchFee(tokens, searches, unitMicros int64) int64 {
	return saturatingAdd(tokens, saturatingMul(searches, unitMicros))
}

func positiveCount(v any) (int64, bool) {
	n, ok := exactInt(v)
	return n, ok && n > 0
}

func validFallback(fallback int) (int64, bool) {
	return int64(fallback), fallback >= 1 && int64(fallback) <= maxCount
}

func saturatingAdd(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

func saturatingMul(a, b int64) int64 {
	if a > 0 && b > 0 && a > math.MaxInt64/b {
		return math.MaxInt64
	}
	return a * b
}

// singleAliasValue 读取互为别名的两个字段，同时存在时返回冲突错误。
func singleAliasValue(m map[string]any, camel, snake string) (any, bool, error) {
	if m == nil {
		return nil, false, nil
	}
	vCamel, hasCamel := m[camel]
	vSnake, hasSnake := m[snake]
	if hasCamel && hasSnake {
		return nil, false, ErrNoBound
	}
	if hasCamel {
		return vCamel, true, nil
	}
	if hasSnake {
		return vSnake, true, nil
	}
	return nil, false, nil
}

// geminiGenerationConfig 提取并校验 generationConfig / generation_config，双键冲突或非对象均拒绝。
func geminiGenerationConfig(body map[string]any) (map[string]any, error) {
	raw, present, err := singleAliasValue(body, "generationConfig", "generation_config")
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	cfg, ok := raw.(map[string]any)
	if !ok {
		return nil, ErrNoBound
	}
	return cfg, nil
}

// geminiOutput 计算原生 Gemini 请求的输出 token 上界（包含思考预算）。
func geminiOutput(body map[string]any, fallback int) (int64, error) {
	cfg, err := geminiGenerationConfig(body)
	if err != nil {
		return 0, ErrNoBound
	}
	var limit int64
	if rawMax, present, err := singleAliasValue(cfg, "maxOutputTokens", "max_output_tokens"); err != nil {
		return 0, ErrNoBound
	} else if present {
		n, ok := positiveCount(rawMax)
		if !ok {
			return 0, ErrNoBound
		}
		limit = n
	}

	var hasBudget bool
	var budget int64
	if rawTC, present, err := singleAliasValue(cfg, "thinkingConfig", "thinking_config"); err != nil {
		return 0, ErrNoBound
	} else if present {
		tc, ok := rawTC.(map[string]any)
		if !ok {
			return 0, ErrNoBound
		}
		if rawBudget, bPresent, err := singleAliasValue(tc, "thinkingBudget", "thinking_budget"); err != nil {
			return 0, ErrNoBound
		} else if bPresent {
			n, ok := exactInt(rawBudget)
			if !ok || n < -1 {
				return 0, ErrNoBound
			}
			hasBudget = true
			budget = n
		}
	}

	if hasBudget && budget == -1 {
		// 动态思考预算下必须具备有效回退上界，并取 max(limit, fallback) 防止低估。
		fb, ok := validFallback(fallback)
		if !ok {
			return 0, ErrNoBound
		}
		return max(limit, fb), nil
	}

	base := limit
	if base == 0 {
		fb, ok := validFallback(fallback)
		if !ok {
			return 0, ErrNoBound
		}
		base = fb
	}
	if hasBudget && budget > 0 {
		return saturatingAdd(base, budget), nil
	}
	return base, nil
}

// Input uses the encoded request size plus a fixed ceiling per image. Server-hosted
// tools and other non-text modalities can add billable tokens that never appeared
// in the request.
func Input(body map[string]any) (int64, error) {
	return InputForProtocol(body, "")
}

// Anthropic injects a tool-use system prompt that is not included in the body.
const anthropicToolInputOverhead = 600

// MaxImageInputTokens is the most input tokens one image part can bill. Providers
// resize an image before they tokenize it, so its tokens depend on the capped
// resolution, not on its bytes; the largest documented per-image cost is below
// this value. A base64 image also counts its encoded bytes through the body size.
const MaxImageInputTokens = 16384

func InputForProtocol(body map[string]any, protocol string) (int64, error) {
	return InputWithin(body, protocol, 0)
}

// InputWithin is InputForProtocol for a request with a video clip. Providers bill
// a clip by its length, which the request does not tell, but never for more than
// window, the most input tokens that the model reads. Zero is an unknown window.
func InputWithin(body map[string]any, protocol string, window int64) (int64, error) {
	return inputWithin(body, protocol, window, false)
}

// InputWithinForHostedSearch is InputWithin for a request that has already been
// qualified and priced for a recognized provider-hosted search tool. On Gemini
// it admits googleSearch / google_search object entries while still rejecting
// cachedContext, codeExecution, urlContext, googleSearchRetrieval, non-map
// search values, and unknown hosted tools.
func InputWithinForHostedSearch(body map[string]any, protocol string, window int64) (int64, error) {
	return inputWithin(body, protocol, window, true)
}

func inputWithin(body map[string]any, protocol string, window int64, allowGeminiSearch bool) (int64, error) {
	content := maps.Clone(body)
	delete(content, "tools") // a schema can name a parameter file_data
	images, clip, ok := countMedia(content)
	if !ok || clip && window <= 0 {
		return 0, ErrNoBound
	}
	if protocol == "gemini" {
		// Gemini 服务端缓存上下文与托管工具会引入请求体之外的计费 token，无法预估上界。
		if _, present := body["cachedContent"]; present {
			return 0, ErrNoBound
		}
		if _, present := body["cached_content"]; present {
			return 0, ErrNoBound
		}
		if rawTools, present := body["tools"]; present && hasGeminiHostedTool(rawTools, allowGeminiSearch) {
			return 0, ErrNoBound
		}
	}
	if window > 0 {
		return window, nil
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, ErrNoBound
	}
	input := saturatingAdd(int64(len(b)), saturatingMul(images, MaxImageInputTokens))
	if tools := reflect.ValueOf(body["tools"]); protocol == "anthropic" && tools.Kind() == reflect.Slice && tools.Len() != 0 {
		input += anthropicToolInputOverhead
	}
	return input, nil
}

// hasGeminiHostedTool 采用白名单 fail-closed 策略，仅放行客户端函数声明工具
// （以及 allowSearch 时已定价且为对象的 googleSearch / google_search），
// 其余任何服务端托管或未知工具键一律拦截以防请求体外计费（B7）。
func hasGeminiHostedTool(raw any, allowSearch bool) bool {
	if raw == nil {
		return false
	}
	list := reflect.ValueOf(raw)
	if list.Kind() != reflect.Slice && list.Kind() != reflect.Array {
		return true
	}
	for i := 0; i < list.Len(); i++ {
		item, ok := list.Index(i).Interface().(map[string]any)
		if !ok || len(item) == 0 {
			return true
		}
		for k, val := range item {
			switch k {
			case "functionDeclarations", "function_declarations":
			case "googleSearch", "google_search":
				if !allowSearch {
					return true
				}
				if m, isMap := val.(map[string]any); !isMap || m == nil {
					return true
				}
			default:
				return true
			}
		}
	}
	return false
}

// countMedia counts image parts and says whether there is a video clip. It reports
// false when the body carries other input whose tokens do not follow from the
// request: remote files, audio and documents.
func countMedia(v any) (images int64, clip, ok bool) {
	switch x := v.(type) {
	case map[string]any:
		if kind, hasType := x["type"].(string); hasType {
			switch kind {
			case "image_url", "input_image", "image":
				images++
			case "video", "input_video", "video_url":
				return 0, true, true
			case "audio", "input_audio", "input_file", "file", "document":
				return 0, false, false
			}
		}
		if model.IsGeminiClip(x) {
			return 0, true, true
		}
		for k, child := range x {
			switch k {
			// 拦截 Gemini 原生内联媒体、文件引用与代码执行分片字段。
			case "inlineData", "inline_data", "fileData", "file_data",
				"executableCode", "executable_code",
				"codeExecutionResult", "code_execution_result":
				return 0, false, false
			// What tools take and return is data of the caller, whatever it looks like.
			case "functionCall", "function_call":
				continue
			case "functionResponse", "function_response":
				if result, ok := child.(map[string]any); ok {
					child = result["parts"]
				}
			case "input":
				if x["type"] == "tool_use" {
					continue
				}
			}
			n, found, valid := countMedia(child)
			if !valid {
				return 0, false, false
			}
			images, clip = saturatingAdd(images, n), clip || found
		}
	default:
		list := reflect.ValueOf(v)
		if list.Kind() == reflect.Slice || list.Kind() == reflect.Array {
			for i := 0; i < list.Len(); i++ {
				n, found, valid := countMedia(list.Index(i).Interface())
				if !valid {
					return 0, false, false
				}
				images, clip = saturatingAdd(images, n), clip || found
			}
		}
	}
	return images, clip, true
}

func Choices(body map[string]any) (int64, error) {
	return ChoicesForProtocol(body, "")
}

// ChoicesForProtocol 返回指定协议请求的候选生成份数上界。
func ChoicesForProtocol(body map[string]any, protocol string) (int64, error) {
	n := int64(1)
	for _, key := range []string{"n", "best_of"} {
		if v, present := body[key]; present {
			count, ok := positiveCount(v)
			if !ok {
				return 0, ErrNoBound
			}
			n = max(n, count)
		}
	}
	if protocol == "gemini" {
		if raw, present, err := singleAliasValue(body, "candidateCount", "candidate_count"); err != nil {
			return 0, ErrNoBound
		} else if present {
			count, ok := positiveCount(raw)
			if !ok {
				return 0, ErrNoBound
			}
			n = max(n, count)
		}
		cfg, err := geminiGenerationConfig(body)
		if err != nil {
			return 0, ErrNoBound
		}
		if raw, present, err := singleAliasValue(cfg, "candidateCount", "candidate_count"); err != nil {
			return 0, ErrNoBound
		} else if present {
			count, ok := positiveCount(raw)
			if !ok {
				return 0, ErrNoBound
			}
			n = max(n, count)
		}
	}
	return n, nil
}

func ManagedAmount(r pricing.ResolvedRates, input, output, copies int64) (int64, error) {
	r = r.ForWriteHold()
	if r.Source == pricing.SourceUnknown || r.InputMicrodollarsPer1M == nil || r.OutputMicrodollarsPer1M == nil ||
		*r.InputMicrodollarsPer1M < 0 || *r.OutputMicrodollarsPer1M < 0 {
		return 0, ErrUnpriced
	}
	maxInput := *r.InputMicrodollarsPer1M
	maxOutput := *r.OutputMicrodollarsPer1M
	for _, v := range []*int64{r.CacheReadMicrodollarsPer1M, r.CacheWriteMicrodollarsPer1M} {
		if v != nil {
			if *v < 0 {
				return 0, ErrUnpriced
			}
			maxInput = max(maxInput, *v)
		}
	}
	for _, tier := range r.Tiers {
		if tier.AboveTokens <= 0 || tier.InputMicrodollarsPer1M == nil || tier.OutputMicrodollarsPer1M == nil ||
			*tier.InputMicrodollarsPer1M < 0 || *tier.OutputMicrodollarsPer1M < 0 {
			return 0, ErrUnpriced
		}
		for _, v := range []*int64{tier.CacheReadMicrodollarsPer1M, tier.CacheWriteMicrodollarsPer1M} {
			if v != nil && *v < 0 {
				return 0, ErrUnpriced
			}
		}
		if input > tier.AboveTokens {
			maxInput = max(maxInput, *tier.InputMicrodollarsPer1M)
			maxOutput = max(maxOutput, *tier.OutputMicrodollarsPer1M)
			for _, v := range []*int64{tier.CacheReadMicrodollarsPer1M, tier.CacheWriteMicrodollarsPer1M} {
				if v != nil {
					maxInput = max(maxInput, *v)
				}
			}
		}
	}
	cost := new(big.Int).Mul(big.NewInt(input), big.NewInt(maxInput))
	cost.Add(cost, new(big.Int).Mul(big.NewInt(output), big.NewInt(maxOutput)))
	cost.Mul(cost, big.NewInt(copies))
	cost.Add(cost, big.NewInt(999_999))
	cost.Div(cost, big.NewInt(1_000_000))
	if !cost.IsInt64() {
		return 0, ErrNoBound
	}
	return cost.Int64(), nil
}

func StaticAmount(rates map[string]float64, input, output, copies int64) (int64, error) {
	in, okIn := rates["input_tokens"]
	out, okOut := rates["output_tokens"]
	if !okIn || !okOut || !validRate(in) || !validRate(out) {
		return 0, ErrUnpriced
	}
	for _, dim := range []string{"cache_read_tokens", "cache_write_tokens"} {
		if v, ok := rates[dim]; ok {
			if !validRate(v) {
				return 0, ErrUnpriced
			}
			in = max(in, v)
		}
	}
	cost := math.Ceil((in*float64(input) + out*float64(output)) * float64(copies))
	if cost >= float64(math.MaxInt64) {
		return 0, ErrNoBound
	}
	return int64(cost), nil
}

func validRate(v float64) bool { return v >= 0 && !math.IsInf(v, 0) }
