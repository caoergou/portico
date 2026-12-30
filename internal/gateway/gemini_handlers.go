package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

const maxGeminiJSONDepth = 128

// isGeminiPath 判断原始路径或经 path.Clean 规范化后的路径是否落在 /v1beta 命名空间内。
func isGeminiPath(rawPath string) bool {
	if rawPath == "/v1beta" || strings.HasPrefix(rawPath, "/v1beta/") {
		return true
	}
	cleaned := path.Clean("/" + rawPath)
	return cleaned == "/v1beta" || strings.HasPrefix(cleaned, "/v1beta/")
}

// rejectGeminiQueryKeyHandler 在 ServeMux 路径重定向与方法匹配之前拦截所有 /v1beta* 上的 ?key= 查询参数，
// 防止任意 HTTP 方法（含 OPTIONS）或 // 路径规范化在 Location 响应头及日志中反射个人密钥，并兜底未枚举方法请求 ID。
func (g *Gateway) rejectGeminiQueryKeyHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isGeminiPath(r.URL.Path) {
			if hasGeminiQueryKey(r.URL.RawQuery) {
				writeErr(w, badRequestHint("Send your API key in the x-goog-api-key or Authorization header, not in the URL query string."))
				return
			}
			switch r.Method {
			case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
			default:
				w.Header().Set("Allow", "GET, POST")
				writeActionableError(w, http.StatusMethodNotAllowed, "invalid_request", "invalid_request", false, nil)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// hasGeminiQueryKey 按原始查询段容错检测是否出现 key 参数（含空值 ?key=、大小写变体及畸形转义）。
func hasGeminiQueryKey(rawQuery string) bool {
	for rawQuery != "" {
		part := rawQuery
		if i := strings.IndexAny(part, "&;"); i >= 0 {
			part, rawQuery = part[:i], part[i+1:]
		} else {
			rawQuery = ""
		}
		if part == "" {
			continue
		}
		name := part
		if eq := strings.IndexByte(part, '='); eq >= 0 {
			name = part[:eq]
		}
		if unescaped, err := url.QueryUnescape(name); err == nil {
			name = unescaped
		}
		if strings.EqualFold(name, "key") {
			return true
		}
	}
	return false
}

// decodeStrictJSONObject 递归严格解码 JSON 对象，在每一层拒绝重复键、非对象根值及尾部多余 token。
func decodeStrictJSONObject(rawBody []byte) (map[string]any, error) {
	return decodeStrictJSON(bytes.NewReader(rawBody))
}

// decodeStrictJSON reads body as it arrives, without a copy of the whole.
func decodeStrictJSON(body io.Reader) (map[string]any, error) {
	dec := json.NewDecoder(body)
	dec.UseNumber()
	val, err := decodeStrictJSONValue(dec, 0)
	if err != nil {
		return nil, err
	}
	obj, ok := val.(map[string]any)
	if !ok {
		return nil, errors.New("request body must be a JSON object")
	}
	if _, err := dec.Token(); err == nil {
		return nil, errors.New("unexpected trailing JSON token")
	} else if err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing JSON token: %w", err)
	}
	return obj, nil
}

func decodeStrictJSONValue(dec *json.Decoder, depth int) (any, error) {
	if depth > maxGeminiJSONDepth {
		return nil, errors.New("JSON nesting depth exceeded")
	}
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	delim, isDelim := tok.(json.Delim)
	if !isDelim {
		return tok, nil
	}
	switch delim {
	case '{':
		obj := make(map[string]any)
		seen := make(map[string]struct{})
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyTok.(string)
			if !ok {
				return nil, errors.New("expected JSON object key")
			}
			if _, dup := seen[key]; dup {
				return nil, fmt.Errorf("duplicate JSON key %q", key)
			}
			seen[key] = struct{}{}
			val, err := decodeStrictJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			obj[key] = val
		}
		endTok, err := dec.Token()
		if err != nil {
			return nil, err // it can say that the body is too large
		}
		if endTok != json.Delim('}') {
			return nil, errors.New("expected closing brace")
		}
		return obj, nil
	case '[':
		arr := make([]any, 0)
		for dec.More() {
			item, err := decodeStrictJSONValue(dec, depth+1)
			if err != nil {
				return nil, err
			}
			arr = append(arr, item)
		}
		endTok, err := dec.Token()
		if err != nil {
			return nil, err
		}
		if endTok != json.Delim(']') {
			return nil, errors.New("expected closing bracket")
		}
		return arr, nil
	default:
		return nil, errors.New("unexpected JSON delimiter")
	}
}

// handleGeminiNotFound 为未实现的 /v1beta/* 路径返回带请求 ID 的标准 404 错误。
func (g *Gateway) handleGeminiNotFound(w http.ResponseWriter, _ *http.Request) {
	writeActionableError(w, http.StatusNotFound, "not_found", "not_found", false, nil)
}

// handleGeminiModels 处理 GET /v1beta/models，仅返回调用方已授权且支持原生 Gemini 协议的可用模型。
func (g *Gateway) handleGeminiModels(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeActionableError(w, http.StatusMethodNotAllowed, "invalid_request", "invalid_request", false, nil)
		return
	}
	p := principalFrom(r.Context())
	models := make([]map[string]any, 0)
	for _, c := range g.memberCapabilities(r.Context(), p) {
		if c.Kind != "model" || !c.Entitled || !c.Available {
			continue
		}
		if !slices.Contains(c.ClientProtocols, string(geminiAPI)) {
			continue
		}
		models = append(models, map[string]any{
			"name":                       "models/" + c.Name,
			"displayName":                c.Name,
			"supportedGenerationMethods": []string{"generateContent", "countTokens"},
		})
	}
	w.Header().Set("X-Tollarch-Request-Id", newID())
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// parseGeminiModelAction 解析 /v1beta/models/{model}:{action} 路径，保留目录公开名中的斜杠。
func parseGeminiModelAction(rawPath string) (asked, action string, ok bool) {
	rest, found := strings.CutPrefix(rawPath, "/v1beta/models/")
	if !found || rest == "" {
		return "", "", false
	}
	idx := strings.LastIndexByte(rest, ':')
	if idx <= 0 || idx == len(rest)-1 {
		return "", "", false
	}
	asked, action = rest[:idx], rest[idx+1:]
	if strings.HasPrefix(asked, "/") || strings.HasSuffix(asked, "/") ||
		strings.Contains(asked, "//") || strings.Contains(asked, "..") || strings.Contains(asked, `\`) ||
		strings.ContainsFunc(asked, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", "", false
	}
	if strings.Contains(action, "/") || strings.ContainsFunc(action, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return "", "", false
	}
	return asked, action, true
}

// handleGeminiModelAction 分发 /v1beta/models/{model}:{action}，仅放行 generateContent、streamGenerateContent(?alt=sse) 与 countTokens。
func (g *Gateway) handleGeminiModelAction(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeActionableError(w, http.StatusMethodNotAllowed, "invalid_request", "invalid_request", false, nil)
		return
	}
	show := g.showProviders()
	asked, action, ok := parseGeminiModelAction(r.URL.Path)
	if !ok {
		writeErr(w, badRequestHint("Use /v1beta/models/{model}:generateContent, :streamGenerateContent, or :countTokens."))
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeErr(w, badRequestCause("Send valid URL query parameters.", err))
		return
	}
	altVals := query["alt"]
	switch action {
	case "generateContent":
		if len(altVals) > 0 && (len(altVals) != 1 || altVals[0] != "json") {
			writeErr(w, badRequestHint("Unsupported alt query parameter for generateContent."))
			return
		}
		g.handleGeminiGenerate(w, r, asked, false, show)
	case "streamGenerateContent":
		// 流式端点严格要求携带唯一 alt=sse，防止缺省或多重 alt 参数引发响应帧格式分歧。
		if len(altVals) != 1 || altVals[0] != "sse" {
			writeErr(w, badRequestHint("Use alt=sse for streamGenerateContent."))
			return
		}
		g.handleGeminiGenerate(w, r, asked, true, show)
	case "countTokens":
		if len(altVals) > 0 && (len(altVals) != 1 || altVals[0] != "json") {
			writeErr(w, badRequestHint("Unsupported alt query parameter for countTokens."))
			return
		}
		g.handleGeminiCountTokens(w, r, asked, show)
	default:
		writeActionableError(w, http.StatusNotFound, "not_found", "not_found", false, nil)
	}
}

// readGeminiBody 有界读取并严格解码原生 Gemini JSON 请求体，同时提取并移除内部 provider 路由策略。
// S7 与输入模态校验延后至鉴权与候选筛选阶段统一执行，保证未授权先返回 403 且拒绝可追溯（INV-01 / INV-05）。
func (g *Gateway) readGeminiBody(w http.ResponseWriter, r *http.Request, capability string, show bool) (map[string]any, ProviderPrefs, bool) {
	body, err := decodeStrictJSON(http.MaxBytesReader(w, r.Body, 16<<20))
	if err != nil {
		g.failBody(w, r, capability, badRequestCause("Send a valid JSON request body.", err), writeErr)
		return nil, ProviderPrefs{}, false
	}
	pp, err := extractMemberRoutingPolicy(show, body)
	if err != nil {
		writeRoutingPolicyError(w, geminiAPI, err)
		return nil, ProviderPrefs{}, false
	}
	return body, pp, true
}

func (g *Gateway) handleGeminiGenerate(w http.ResponseWriter, r *http.Request, asked string, stream, show bool) {
	ctx, err := g.withBillingGroup(r.Context(), principalFrom(r.Context()))
	if err != nil {
		writeErr(w, err)
		return
	}
	r = r.WithContext(ctx)
	body, pp, ok := g.readGeminiBody(w, r, "model:", show)
	if !ok {
		return
	}
	q := modelRequest{
		api:           geminiAPI,
		showProviders: show,
		stream:        stream,
		body:          body,
		header:        r.Header,
	}
	g.runModelRequest(w, r, &q, asked, pp, writeErr)
}

func (g *Gateway) handleGeminiCountTokens(w http.ResponseWriter, r *http.Request, asked string, show bool) {
	body, pp, ok := g.readGeminiBody(w, r, "", show) // countTokens does not record upload failures
	if !ok {
		return
	}
	r = g.withTask(r, body)
	r = r.WithContext(g.deferBillingGroup(r.Context(), principalFrom(r.Context())))
	pubHint, _, _ := g.resolveVisibleModelRef(asked, show)
	aff := g.extractRequestAffinity(principalFrom(r.Context()), strings.TrimPrefix(pubHint, "managed/"), r, body, recognizedClient(recordedClient(r.Context())))
	r = withAffinityContext(r, aff)
	cands, pin, r, ok := g.resolveModelCandidates(w, r, geminiAPI, asked, pp, show, writeErr)
	if !ok {
		return
	}
	compPol, compErr := g.effectiveRequestCompliancePolicy(r)
	if compErr != nil {
		writeErr(w, compErr)
		return
	}
	if compliancePolicyActive(compPol) {
		zdrCands, zdrErr := g.filterCompliantCandidates(cands, compPol)
		if zdrErr != nil || len(zdrCands) == 0 {
			if accessErr := g.recheckModelAccess(r, cands[0].id, asked); accessErr != nil {
				writeErr(w, accessErr)
				return
			}
			writeErr(w, errZDRPolicyBlocked)
			return
		}
		cands = zdrCands
	}
	q := modelRequest{api: geminiAPI, body: body, header: r.Header}
	first := cands[0]
	if q.missingPlanPin(g, cands, asked, pin) {
		writeActionableError(w, http.StatusBadRequest, "session_pin_required", "invalid_request_error", false, errSessionPinRequired)
		return
	}
	eligible, why := q.compatibleCandidates(cands)
	if len(eligible) == 0 {
		if err := g.recheckModelAccess(r, first.id, asked); err != nil {
			writeErr(w, err)
			return
		}
		code := "unsupported_request_format"
		status := http.StatusBadRequest
		if errors.Is(why, errChannelInput) {
			status, code, _ = inputRefusal(why)
		}
		writeActionableError(w, status, code, "invalid_request_error", false, why)
		return
	}
	g.dispatchGeminiCountTokens(w, r, asked, body, eligible, pp, show)
}

// marshalGeminiCountTokensBody 序列化 countTokens 请求体，并将嵌套 generateContentRequest.model 对齐为上游模型名。
func marshalGeminiCountTokensBody(body map[string]any, upstreamModel string) ([]byte, error) {
	wire := copyBody(body)
	targetModel := "models/" + strings.TrimPrefix(strings.TrimSpace(upstreamModel), "models/")
	for _, key := range []string{"generateContentRequest", "generate_content_request"} {
		if nested, ok := wire[key].(map[string]any); ok {
			if _, hasModel := nested["model"]; hasModel {
				cloned := copyBody(nested)
				cloned["model"] = targetModel
				wire[key] = cloned
			}
		}
	}
	return json.Marshal(wire)
}

// dispatchGeminiCountTokens 独立于模型计费账本执行原生 countTokens：保留完整鉴权复核、健康调度与错误脱敏，
// 但不写入任何 model: 推理计费行或 chat 指标，避免污染 cost_pending 统计。
func (g *Gateway) dispatchGeminiCountTokens(w http.ResponseWriter, r *http.Request, asked string, body map[string]any, cands []candidate, pp ProviderPrefs, showProviders bool) {
	ctx := r.Context()
	selfhost := g.Cfg.Profile == "selfhost"
	managed := cands[0].revision != 0
	reqID := newID()
	w.Header().Set("X-Tollarch-Request-Id", reqID)
	if err := g.recheckModelAccess(r, cands[0].id, asked); err != nil {
		writeErr(w, err)
		return
	}
	if !guardrailReadsMustSucceed(g.configRepo()) {
		if err := g.checkCountTokensSecrets(ctx, asked, body); err != nil {
			writeErr(w, err)
			return
		}
	}
	var tiers []managedTier
	if managed {
		tiers, cands = g.planManagedTiers(strings.TrimPrefix(cands[0].id, "managed/"), cands, pp)
	}
	allowFallback := pp.FallbacksAllowed()
	if !allowFallback {
		if len(tiers) > 0 {
			tiers = tiers[:1]
		} else {
			cands = cands[:1]
		}
	}
	var batches [][]candidate
	if len(tiers) == 0 {
		batches = [][]candidate{cands}
	} else {
		batches = make([][]candidate, len(tiers))
	}
	var tried []string
	var a *attemptWriter
	var status int
	var err, preflightErr error
	var lastSkip *attemptSkip
	var advice countRetry
	stop := false
	for i := range batches {
		batch := batches[i]
		if len(tiers) > 0 {
			if a != nil && g.recheckModelAccess(r, cands[0].id, asked) != nil {
				break
			}
			batch = g.orderManagedTier(tiers[i])
			if !allowFallback {
				batch = batch[:1]
			}
		}
		for _, c := range batch {
			preflightErr = g.checkDeployment(r, &c, asked)
			if preflightErr != nil {
				continue
			}
			// The answer is only a number, so there is nothing to restore.
			qAttempt, restoreMap, _, guardBlocked := g.guardModelAttempt(ctx, principalFrom(ctx), &modelRequest{g: g, api: geminiAPI, asked: asked, body: body, countTokens: true}, c)
			ClearRestoreMap(&restoreMap)
			if guardBlocked != nil {
				advice.refused(w.Header(), guardBlocked)
				writeErr(w, guardBlocked)
				return
			}
			finishAttempt, skip := g.router().acquireAttempt(g, c)
			if skip != nil {
				lastSkip = skip
				continue
			}
			raw, marshalErr := marshalGeminiCountTokensBody(qAttempt.body, c.upstream)
			if marshalErr != nil {
				finishAttempt(0, nil, "", true)
				writeErr(w, badRequestCause("Send a valid JSON request body.", marshalErr))
				return
			}
			// Recheck after the policy read and before sending this count.
			if err := g.checkDeployment(r, &c, asked); err != nil {
				finishAttempt(0, nil, "", true)
				writeErr(w, err)
				return
			}
			a = newAttempt(w)
			a.hideProviders = !showProviders
			a.Header().Set("X-Tollarch-Request-Id", reqID)
			providerID := c.memberProviderID()
			setSupplierResponseHeaders(a.Header(), showProviders, providerID, tried)
			var usage pricing.Usage
			var target http.ResponseWriter = a
			var public *model.ResponseModelWriter
			if !c.exposeUpstreamModel(showProviders) {
				public = model.NewResponseModelWriter(a, string(geminiAPI), asked, false)
				target = public
			}
			usage, status, err = model.ProxyGeminiCountTokens(ctx, c.m, c.upstream, raw, target, selfhost || managed)
			if public != nil {
				if closeErr := public.Close(); err == nil {
					err = closeErr
				}
			}
			if err != nil && !errors.Is(err, model.ErrAcceptanceUnknown) {
				err = withFailureClass(err, classifyAttemptFailure(c.providerID, status, err))
			}
			finishAttempt(status, err, a.Header().Get("Retry-After"), ctx.Err() != nil)
			if err != nil && (errors.Is(err, model.ErrAcceptanceUnknown) || (managed && status >= 500)) {
				err = model.ErrAcceptanceUnknown
			}
			if err != nil {
				advice.failed(g, c, status, err, usage, a.Header())
			}
			if !c.maySwitchAccount() || !mayFailoverAttempt(allowFallback, managed, false, a.committed, a.firstByteMS != nil, usage, status, err, ctx.Err()) {
				stop = true
				break
			}
			if providerID != "" && !in(tried, providerID) {
				tried = append(tried, providerID)
			}
		}
		if stop {
			break
		}
	}
	if a == nil {
		if lastSkip != nil {
			if lastSkip.httpStatus == http.StatusUnauthorized || lastSkip.httpStatus == http.StatusForbidden || lastSkip.httpStatus == http.StatusNotFound {
				writeMappedUpstreamError(w, lastSkip.httpStatus, reqID, false)
				return
			}
			if lastSkip.retryAfterSec > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(lastSkip.retryAfterSec))
			}
			writeErr(w, allSkippedError(asked, lastSkip))
			return
		}
		if preflightErr == nil {
			preflightErr = fmt.Errorf("%w: no available channel for model %q", category.ErrNoVendor, asked)
		}
		writeErr(w, preflightErr)
		return
	}
	if a.committed {
		return
	}
	copyAttemptResponseHeaders(w.Header(), a.Header(), showProviders)
	advice.write(w.Header())
	if errors.Is(err, model.ErrAcceptanceUnknown) {
		writeOutcomeUnknown(w, status, false)
		return
	}
	if failureClassOf(err) == provider.FailureContextTooLong {
		writeContextTooLongError(w, geminiAPI, reqID)
		return
	}
	if _, _, mapped := upstreamErrorMapping(status); mapped {
		writeMappedUpstreamError(w, status, reqID, false)
		return
	}
	if a.status != 0 {
		a.release()
		return
	}
	writeModelFailure(w, status, false)
}
