package gateway

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/affinity"
	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/guardrails"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
	"github.com/caoergou/tollarch/internal/quota"
)

type modelAPI string

const (
	chatAPI      modelAPI = "openai-chat"
	messagesAPI  modelAPI = "anthropic"
	responsesAPI modelAPI = "openai-responses"
	geminiAPI    modelAPI = "gemini"
	decisionAPI  modelAPI = "tollarch-decision"
)

// modelRequest holds the original input and at most one cross-protocol
// translation. A pool with several deployments only translates the input once.
// requestStreams reports whether a client body asks for a streamed reply.
func requestStreams(body map[string]any) bool {
	stream, _ := body["stream"].(bool)
	return stream
}

// streamFlag gives each recorded attempt its own copy of the stream mode.
func streamFlag(stream bool) *bool { return &stream }

type modelRequest struct {
	g                      *Gateway
	showProviders          bool
	principalID            string
	api                    modelAPI
	asked                  string
	generate               bool
	stream                 bool
	bodyOnly               bool // a native probe has no generation envelope
	retrieval              bool // embeddings and rerank have input only
	countTokens            bool // native counting also scans for secrets before route exemptions
	body                   map[string]any
	ir                     *model.CanonicalRequest
	irByCand               map[string]*model.CanonicalRequest
	plansByCand            map[string]*model.IREncodedPlan
	header                 http.Header
	translated             map[modelAPI]map[string]any
	translatedByCand       map[string]map[string]any
	supplierWarningsByCand map[string][]string
	compatWarningsByCand   map[string][]string
}

func mapIRValidationError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, model.ErrIRImageInputDisabled) {
		return fmt.Errorf("%w: %w", errChannelInput, errImageInputDisabled)
	}
	return err
}

func (q *modelRequest) ensureDefaultIR() {
	if q == nil || q.bodyOnly || q.countTokens || q.ir != nil || q.api == decisionAPI || (q.api == geminiAPI && !q.generate) || q.body == nil {
		return
	}
	if q.api == geminiAPI && q.body["contents"] == nil && q.body["generateContentRequest"] == nil &&
		q.body["generate_content_request"] == nil && (q.body["messages"] != nil || q.body["input"] != nil) {
		return
	}
	ir, err := model.DecodeCanonicalRequest(model.Protocol(q.api), q.body, q.header, model.IRDecodeOptions{})
	if err != nil || ir == nil {
		return
	}
	ir.Stream = q.stream
	if ir.PublicModel == "" && q.asked != "" {
		ir.PublicModel = q.asked
	}
	q.ir = ir
}

func (q *modelRequest) canonicalForCandidate(c candidate) (*model.CanonicalRequest, error) {
	if q.api == decisionAPI {
		return q.ir, nil
	}
	if q.api == geminiAPI && q.body["contents"] == nil && q.body["generateContentRequest"] == nil &&
		q.body["generate_content_request"] == nil && (q.body["messages"] != nil || q.body["input"] != nil) {
		return nil, fmt.Errorf("no compatible %s route on this deployment", q.api)
	}
	key := candidateTranslationKey(c)
	if q.irByCand != nil {
		if cached := q.irByCand[key]; cached != nil {
			return cached, nil
		}
	}
	wc := resolveCandidateWireConstraints(q.g, c)
	if q.ir != nil && (wc == nil || len(wc.AllowedParams) == 0) {
		return q.ir, nil
	}
	decOpts := model.IRDecodeOptions{}
	if wc != nil {
		decOpts.AllowedParams = wc.AllowedParams
		decOpts.VendorOnlyParams = wc.VendorOnlyParams
	}
	ir, err := model.DecodeCanonicalRequest(model.Protocol(q.api), q.body, q.header, decOpts)
	if err != nil {
		return nil, mapIRValidationError(err)
	}
	ir.Stream = q.stream
	if ir.PublicModel == "" && q.asked != "" {
		ir.PublicModel = q.asked
	}
	if q.ir == nil && (wc == nil || len(wc.AllowedParams) == 0) {
		q.ir = ir
	}
	if q.irByCand == nil {
		q.irByCand = map[string]*model.CanonicalRequest{}
	}
	q.irByCand[key] = ir
	return ir, nil
}

func (q *modelRequest) buildIRExecuteOptions(c candidate, ir *model.CanonicalRequest, selfhost bool) model.IRExecuteOptions {
	protocol := modelAPI(c.m.Upstream.Protocol)
	isCross := q.translates(protocol)
	omitFail := selfhost
	pubOverride := ""
	if isCross {
		omitFail = true
		pubOverride = q.asked
	}
	var allowed, vendorOnly []string
	if wc := resolveCandidateWireConstraints(q.g, c); wc != nil {
		allowed = wc.AllowedParams
		vendorOnly = wc.VendorOnlyParams
	}
	originVendor := ""
	if ir != nil {
		originVendor = ir.Ext.OriginVendor
	}
	return model.IRExecuteOptions{
		UpstreamModel:       c.upstream,
		UpstreamVendor:      candidateUpstreamVendor(c),
		PublicModelOverride: pubOverride,
		AllowedParams:       allowed,
		VendorOnlyParams:    vendorOnly,
		FallbackMaxTokens:   q.responsesToMessagesFallbackMaxTokens(c),
		OmitFailureResponse: omitFail,
		NegotiateSpec:       buildNegotiationSpecForGateway(q.g, originVendor, c),
	}
}

func (q *modelRequest) candidateReasoningScope(c candidate) model.ReasoningScope {
	return model.ReasoningScope{
		PrincipalID:  q.principalID,
		ConnectionID: c.connectionID,
		DeploymentID: c.deploymentID,
	}
}

// The formats of one model share an id and an upstream name, so the key also
// carries the deployment and its wire format.
func candidateTranslationKey(c candidate) string {
	protocol := ""
	if c.m != nil {
		protocol = c.m.Upstream.Protocol
	}
	return strings.Join([]string{c.id, c.deploymentID, protocol, c.upstream}, "\x00")
}

func (q *modelRequest) translatedForCandidate(c candidate) map[string]any {
	if q.translatedByCand != nil {
		if body := q.translatedByCand[candidateTranslationKey(c)]; body != nil {
			return body
		}
	}
	if c.m == nil {
		return nil
	}
	return q.translated[modelAPI(c.m.Upstream.Protocol)]
}

// ratesForRequest are the prices for sending q to c. The hold and the settlement
// must use the same ones; only an off-peak discount waits for the settlement. A
// static plugin holds its manifest price, so request markers do not change it.
func (g *Gateway) ratesForRequest(q *modelRequest, c candidate, catalogID string) attemptRates {
	r := g.resolveAttemptRates(c, catalogID)
	if c.revision != 0 {
		marked, hour := q.cacheMarkers(c)
		r.managed = r.managed.WithExplicitCache(marked, hour)
		if c.billingPolicy.Mode == pricing.BillingSubscriptionQuota {
			// Use the price the metered route would have selected at dispatch.
			query := c.priceQuery(catalogID)
			query.policy = pricing.AccountBillingPolicy{Mode: pricing.BillingPayGo}
			ref := g.resolvePrice(query).WithExplicitCache(marked, hour)
			if ref.Source != pricing.SourceUnknown {
				r.reference = &ref
			}
		}
	}
	return r
}

// cacheMarkers reports whether the body sent to c marks prompt content with
// cache_control, and whether a marker asks for a one-hour cache. Markers on
// tools alone do not count: Model Studio, the only provider with separate
// prices here, ignores them. A marker on the request itself only counts for the
// lifetime: the models that accept one there have no separate read price.
func (q *modelRequest) cacheMarkers(c candidate) (marked, oneHour bool) {
	body := q.body
	if q.translates(modelAPI(c.m.Upstream.Protocol)) {
		if translated := q.translatedForCandidate(c); translated != nil {
			body = translated
		}
	}
	// Looks at messages, their blocks and the blocks of a tool result. It never
	// enters tool arguments, which are the caller's data.
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case []map[string]any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			if marker, ok := v["cache_control"].(map[string]any); ok {
				marked = true
				oneHour = oneHour || marker["ttl"] == "1h"
			}
			walk(v["content"])
		}
	}
	walk(map[string]any{"cache_control": body["cache_control"]})
	marked = false
	walk(body["system"])
	walk(body["messages"])
	return marked, oneHour
}

func sanitizedResponsesTranslationAuditErr(rte *model.ResponsesTranslationError) error {
	if rte == nil || rte.Code == "" {
		return model.ErrRequestTranslation
	}
	return fmt.Errorf("%w: %s", model.ErrRequestTranslation, rte.Code)
}

func sanitizedSupplierRequestAuditErr(reqErr *provider.RequestError) error {
	if reqErr == nil || reqErr.Code == "" {
		return model.ErrRequestTranslation
	}
	return fmt.Errorf("%w: %s", model.ErrRequestTranslation, reqErr.Code)
}

func (q *modelRequest) checkSupplierRules(c candidate, targetProtocol modelAPI, targetBody map[string]any) error {
	if c.m == nil || targetBody == nil {
		return nil
	}
	probe := model.DeepCopyBody(targetBody)
	if _, err := model.ApplySupplierRequestRules(c.m, string(targetProtocol), c.upstream, probe); err != nil {
		return err
	}
	if targetProtocol == chatAPI {
		if _, err := model.CheckChatReasoningHistory(c.m, string(targetProtocol), c.upstream, probe); err != nil {
			if errors.Is(err, model.ErrThinkingToolHistory) {
				return errSessionPinRequired
			}
			return err
		}
	}
	return nil
}

// Responses translated between Chat and Messages already carry the caller's model name.
func (q *modelRequest) translates(protocol modelAPI) bool {
	if q.api == decisionAPI {
		return true
	}
	return q.api == chatAPI && (protocol == messagesAPI || protocol == responsesAPI || protocol == geminiAPI) ||
		q.api == messagesAPI && protocol != messagesAPI ||
		q.api == responsesAPI && (chatShaped(protocol) || protocol == messagesAPI || protocol == geminiAPI) ||
		q.api == geminiAPI && q.generate && protocol != geminiAPI
}

func (q *modelRequest) responsesToMessagesFallbackMaxTokens(c candidate) int {
	if q.g == nil || c.m == nil {
		return 0
	}
	return q.g.routeMaxOutput(c, q.g.describeDestination(c.m.Upstream.URL, c.upstream))
}

// chatShaped reports upstreams that answer in the Chat Completions format.
func chatShaped(protocol modelAPI) bool { return protocol == chatAPI || protocol == "mock" }

func (q *modelRequest) check(c candidate) error {
	protocol := modelAPI(c.m.Upstream.Protocol)
	if q.api == decisionAPI {
		if err := model.ValidateIRS7AndModalities(q.ir, c.inputModalities); err != nil {
			return mapIRValidationError(err)
		}
		fb := q.responsesToMessagesFallbackMaxTokens(c)
		translated, err := model.EncodeDecisionCanonicalForUpstream(q.ir, model.Protocol(protocol), c.upstream, fb)
		if err != nil {
			return err
		}
		if err := q.checkSupplierRules(c, protocol, translated); err != nil {
			return err
		}
		if q.translated == nil {
			q.translated = map[modelAPI]map[string]any{}
		}
		if q.translatedByCand == nil {
			q.translatedByCand = map[string]map[string]any{}
		}
		q.translated[protocol] = translated
		q.translatedByCand[candidateTranslationKey(c)] = translated
		return nil
	}

	// countTokens 端点遵循 P6 保持原生协议直通，不进入生成类 Canonical IR 跨协议转换。
	if q.api == geminiAPI && !q.generate {
		if protocol != geminiAPI {
			return fmt.Errorf("no compatible %s route on this deployment", q.api)
		}
		if q.body["contents"] == nil && q.body["generateContentRequest"] == nil && q.body["generate_content_request"] == nil &&
			(q.body["messages"] != nil || q.body["input"] != nil) {
			return fmt.Errorf("no compatible %s route on this deployment", q.api)
		}
		return c.checkGeminiInputs(q.body)
	}

	// The body shows every field that a supplier could read, also those that the
	// canonical request leaves out.
	if err := model.CheckBodyClips(q.body, c.inputModalities); err != nil {
		return err
	}
	ir, decErr := q.canonicalForCandidate(c)
	if decErr != nil {
		// 同协议原生路径若仅因最小化/特殊结构未能解析为跨协议 IR（且非 S7 通道输入拒绝），回退原生输入与供应商规则检查。
		if !q.translates(protocol) && !errors.Is(decErr, errChannelInput) {
			switch q.api {
			case responsesAPI:
				if err := c.checkResponsesInputs(q.body); err != nil {
					return err
				}
			case geminiAPI:
				if err := c.checkGeminiInputs(q.body); err != nil {
					return err
				}
			default:
				if err := c.checkInputs(q.body); err != nil {
					return err
				}
			}
			return q.checkSupplierRules(c, protocol, q.body)
		}
		return decErr
	}

	// S7 共享凭据隔离与通道输入模态校验（静态插件且未声明 inputModalities 的 Chat/Messages 保持原有兼容放行，视频已在上面检查）。
	if c.revision != 0 || c.inputModalities != nil || q.api == responsesAPI || q.api == geminiAPI {
		if err := model.ValidateIRS7AndModalities(ir, c.inputModalities); err != nil {
			return mapIRValidationError(err)
		}
	}

	ctx := model.WithReasoningScope(context.Background(), q.candidateReasoningScope(c))
	execOpts := q.buildIRExecuteOptions(c, ir, true)
	plan, supWarns, prepErr := model.PrepareCanonicalPlan(ctx, c.m, ir, execOpts)
	if prepErr != nil {
		if errors.Is(prepErr, model.ErrThinkingToolHistory) {
			return errSessionPinRequired
		}
		return prepErr
	}

	key := candidateTranslationKey(c)
	if q.plansByCand == nil {
		q.plansByCand = map[string]*model.IREncodedPlan{}
	}
	if q.translated == nil {
		q.translated = map[modelAPI]map[string]any{}
	}
	if q.translatedByCand == nil {
		q.translatedByCand = map[string]map[string]any{}
	}
	if q.supplierWarningsByCand == nil {
		q.supplierWarningsByCand = map[string][]string{}
	}
	if q.compatWarningsByCand == nil {
		q.compatWarningsByCand = map[string][]string{}
	}
	q.plansByCand[key] = plan
	q.translated[protocol] = plan.Body
	q.translatedByCand[key] = plan.Body
	q.supplierWarningsByCand[key] = supWarns
	q.compatWarningsByCand[key] = plan.Warnings
	return nil
}

func (q *modelRequest) send(r *http.Request, c candidate, w http.ResponseWriter, selfhost bool) (pricing.Usage, int, error) {
	ctx := model.WithReasoningScope(r.Context(), q.candidateReasoningScope(c))
	protocol := modelAPI(c.m.Upstream.Protocol)
	if q.api == decisionAPI {
		fb := q.responsesToMessagesFallbackMaxTokens(c)
		translated := model.DeepCopyBody(q.translatedForCandidate(c))
		if translated == nil {
			var encErr error
			translated, encErr = model.EncodeDecisionCanonicalForUpstream(q.ir, model.Protocol(protocol), c.upstream, fb)
			if encErr != nil {
				return nil, http.StatusBadRequest, encErr
			}
		}
		paramWarns := negotiateOutboundBodyForGateway(q.g, translated, c)
		model.AddCompatWarnings(w.Header(), paramWarns...)
		canonResp, usage, st, execErr := model.ExecuteDecisionCanonical(ctx, c.m, c.upstream, translated, w.Header())
		if execErr != nil {
			return usage, st, execErr
		}
		var spec *model.IRDecisionSpec
		if q.ir != nil && q.ir.Output != nil {
			spec = q.ir.Output.Decision
		}
		out, projErr := model.ProjectCanonicalToDecision(canonResp, w.Header().Get("X-Tollarch-Request-Id"), recordedModelName(q.asked), spec, c.exposeUpstreamModel(q.showProviders))
		if projErr != nil {
			return usage, http.StatusOK, projErr
		}
		writeJSON(w, http.StatusOK, out)
		return usage, http.StatusOK, nil
	}

	key := candidateTranslationKey(c)
	ir, decErr := q.canonicalForCandidate(c)
	if decErr != nil {
		// 仅同协议最小化原生载荷（非跨协议）在此走原生透传兜底。
		if !q.translates(protocol) && !errors.Is(decErr, errChannelInput) {
			inBody, envWarns := prepareInboundEnvelopeForCandidate(copyBody(q.body), q.api, c)
			paramWarns := negotiateOutboundBodyForGateway(q.g, inBody, c)
			model.AddCompatWarnings(w.Header(), append(envWarns, paramWarns...)...)
			switch q.api {
			case geminiAPI:
				raw, mErr := model.CanonicalMarshal(inBody)
				if mErr != nil {
					return nil, 0, mErr
				}
				return model.ProxyGemini(ctx, c.m, c.upstream, q.stream, raw, w, selfhost)
			case responsesAPI:
				return model.ProxyResponses(ctx, c.m, c.upstream, inBody, q.header, w, selfhost)
			case messagesAPI:
				return model.ProxyAnthropic(ctx, c.m, c.upstream, inBody, q.header, w, selfhost)
			default:
				return model.Proxy(ctx, c.m, c.upstream, inBody, w, selfhost)
			}
		}
		return nil, http.StatusBadRequest, decErr
	}

	execOpts := q.buildIRExecuteOptions(c, ir, selfhost)
	var plan *model.IREncodedPlan
	var supWarns []string
	if q.plansByCand != nil {
		plan = q.plansByCand[key]
	}
	if q.supplierWarningsByCand != nil {
		supWarns = q.supplierWarningsByCand[key]
	}
	if plan == nil {
		var prepErr error
		plan, supWarns, prepErr = model.PrepareCanonicalPlan(ctx, c.m, ir, execOpts)
		if prepErr != nil {
			return nil, http.StatusBadRequest, prepErr
		}
	}
	execOpts.PreEncodedPlan = plan
	model.AddSupplierWarnings(w.Header(), supWarns...)
	return model.ExecuteCanonical(model.WithSupplierRulesApplied(ctx), c.m, ir, model.Protocol(q.api), execOpts, w)
}

// Hosted tools can already have executed before a failed HTTP response. Only
// replay calls with client-executed tools and portable input history.
func (q *modelRequest) replayable() bool {
	if q.searchKind() != "" {
		return false
	}
	q.ensureDefaultIR()
	if q.ir != nil && q.body["generateContentRequest"] == nil && q.body["generate_content_request"] == nil {
		return q.ir.IsReplayable()
	}
	return q.clientExecuted() && !q.boundHistory()
}

// costBoundable reports whether the body carries everything the upstream bills.
// Inline reasoning blocks are sized like any other input; server-held history is not visible.
// context_management can trigger server-side compaction whose billed input is not in the body.
func (q *modelRequest) costBoundable() bool {
	q.ensureDefaultIR()
	if q.ir != nil && q.body["generateContentRequest"] == nil && q.body["generate_content_request"] == nil {
		return q.ir.IsCostBoundable()
	}
	return q.clientExecuted() && q.body["previous_response_id"] == nil && q.body["conversation"] == nil &&
		q.body["prompt"] == nil && q.body["context_management"] == nil && !containsServerStateItem(q.body["input"])
}

// providerRunsTool reports whether the provider runs a tool of the request, such
// as web search. Anthropic also defines tools that run at the client.
func (q *modelRequest) providerRunsTool() bool {
	if q.ir == nil || !q.ir.HasHostedTools {
		return false
	}
	if q.api != messagesAPI || q.body["mcp_servers"] != nil {
		return true
	}
	tools, _ := q.body["tools"].([]any)
	return slices.ContainsFunc(tools, func(item any) bool {
		tool, _ := item.(map[string]any)
		kind, _ := tool["type"].(string)
		return kind != "" && kind != "custom" && !anthropicClientToolRe.MatchString(kind)
	})
}

var anthropicClientToolRe = regexp.MustCompile(`^(?:bash|text_editor|computer|memory)_\d`)

// containsServerStateItem finds Responses items the upstream resolves from its own storage:
// item_reference points at a stored item, compaction is a handle to server-side compacted history,
// and a tool_search_output carrying hosted tools bills search results outside the body. None is
// sized by the request body.
func containsServerStateItem(value any) bool {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if containsServerStateItem(item) {
				return true
			}
		}
	case map[string]any:
		if v["type"] == "item_reference" || v["type"] == "compaction" {
			return true
		}
		if v["type"] == "tool_search_output" {
			tools, _ := v["tools"].([]any)
			if !localModelTools(responsesAPI, tools) {
				return true
			}
		}
		return containsServerStateItem(v["content"]) || containsServerStateItem(v["output"])
	}
	return false
}

// clientExecuted reports whether the request uses no hosted tools or provider-held resources.
func (q *modelRequest) clientExecuted() bool {
	if q.body["web_search_options"] != nil || q.body["mcp_servers"] != nil {
		return false
	}
	if q.api == geminiAPI {
		// The countTokens wrapper can contain hosted tools or provider state.
		// It is not a portable generation request, even with no top-level tools.
		for _, field := range []string{"generateContentRequest", "generate_content_request"} {
			if _, present := q.body[field]; present {
				return false
			}
		}
		if _, present := q.body["cachedContent"]; present {
			return false
		}
		if _, present := q.body["cached_content"]; present {
			return false
		}
		if rawTools, present := q.body["tools"]; present && rawTools != nil {
			tools, ok := rawTools.([]any)
			if !ok || !localModelTools(q.api, tools) {
				return false
			}
		}
		return true
	}
	tools, _ := q.body["tools"].([]any)
	return localModelTools(q.api, tools)
}

// A namespace is replayable only if every tool within it executes on the client.
func localModelTools(api modelAPI, tools []any) bool {
	if api == geminiAPI {
		// 原生 Gemini 工具按白名单 fail-closed 判定：仅客户端函数声明允许重放。
		for _, item := range tools {
			tool, ok := item.(map[string]any)
			if !ok || len(tool) == 0 {
				return false
			}
			for k := range tool {
				switch k {
				case "functionDeclarations", "function_declarations":
				default:
					return false
				}
			}
		}
		return true
	}
	for _, item := range tools {
		tool, _ := item.(map[string]any)
		kind, _ := tool["type"].(string)
		switch {
		case kind == "function", api == messagesAPI && (kind == "" || kind == "custom"):
		case api == responsesAPI && (kind == "custom" || kind == "local_shell" || (kind == "tool_search" && tool["execution"] == "client")):
		case api == responsesAPI && kind == "namespace":
			nested, _ := tool["tools"].([]any)
			if !localModelTools(api, nested) {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// Resolution has already verified the signed pin against the caller, model
// and live target. Native counting carries the same provider state as a turn.
func (q *modelRequest) missingPlanPin(g *Gateway, cands []candidate, asked, pin string) bool {
	if len(cands) == 0 || cands[0].revision == 0 || strings.HasPrefix(pin, sessionPinPrefix) || !q.boundHistory() {
		return false
	}
	// Never infer the origin of an earlier turn from the accounts still
	// available now. An independent paid primary can outlive every
	// subscription to this name, including a paused or depleted source.
	if hasPlanRoute(cands) {
		return true
	}
	targets := []string{strings.TrimPrefix(cands[0].id, "managed/")}
	if plan := cands[0].slotPlan; plan != nil {
		targets = append(targets, plan.slot.PrimaryModel)
		targets = append(targets, plan.slot.FallbackModels...)
		if hasSubscriptionTarget(plan.channels, targets) {
			return true
		}
	}
	if hasSubscriptionTarget(g.channels.snapshot(), targets) {
		return true
	}
	// Archiving the last deployment removes it from the channel snapshot,
	// but not from an earlier conversation. Approval permanently reserves
	// each spelling, including fixed names and paid primaries. An unreadable
	// reservation cannot establish that the history is safe to send.
	if !slices.Contains(targets, asked) {
		targets = append(targets, asked)
	}
	for _, name := range targets {
		boundary, err := access.ReadSpendingBoundary(context.Background(), g.configRepo(), name)
		if err != nil || boundary.Owner != "" {
			return true
		}
	}
	return false
}

func (q *modelRequest) boundHistory() bool {
	q.ensureDefaultIR()
	if q.ir != nil && q.body["generateContentRequest"] == nil && q.body["generate_content_request"] == nil {
		return q.ir.HasBoundHistory()
	}
	return containsBoundHistory(q.body["input"]) || containsBoundHistory(q.body["messages"]) ||
		containsBoundHistory(q.body["contents"]) ||
		containsBoundHistory(q.body["systemInstruction"]) || containsBoundHistory(q.body["system_instruction"]) ||
		containsBoundHistory(q.body["generateContentRequest"]) || containsBoundHistory(q.body["generate_content_request"]) ||
		q.body["previous_response_id"] != nil || q.body["conversation"] != nil
}

func containsBoundHistory(value any) bool {
	switch v := value.(type) {
	case []any:
		for _, item := range v {
			if containsBoundHistory(item) {
				return true
			}
		}
	case map[string]any:
		// Native deployments can carry provider-specific structured history outside content.
		// Raw provider tokens bind the turn, while gateway-authenticated tollarch:rs1 envelopes remain portable.
		return isRawBoundReasoningMap(v) ||
			containsBoundHistory(v["content"]) || containsBoundHistory(v["parts"]) ||
			containsBoundHistory(v["contents"]) ||
			containsBoundHistory(v["systemInstruction"]) || containsBoundHistory(v["system_instruction"]) ||
			containsBoundHistory(v["functionResponse"]) || containsBoundHistory(v["function_response"])
	}
	return false
}

// checkGeminiSharedResources 在出站前拦截引用共享上游账号状态资源的字段与工具（cachedContent、fileData、非白名单 tools）。
func checkGeminiSharedResources(body map[string]any) error {
	if body == nil {
		return nil
	}
	if _, present := body["cachedContent"]; present {
		return fmt.Errorf("%w: cachedContent requires provider-side state; send the input inline", errChannelInput)
	}
	if _, present := body["cached_content"]; present {
		return fmt.Errorf("%w: cached_content requires provider-side state; send the input inline", errChannelInput)
	}
	if rawTools, present := body["tools"]; present {
		if err := checkGeminiTools(rawTools); err != nil {
			return err
		}
	}
	for _, key := range []string{"contents", "systemInstruction", "system_instruction"} {
		if err := checkGeminiContentFileData(body[key]); err != nil {
			return err
		}
	}
	for _, key := range []string{"generateContentRequest", "generate_content_request"} {
		rawNested, present := body[key]
		if !present || rawNested == nil {
			continue
		}
		nested, ok := rawNested.(map[string]any)
		if !ok {
			return fmt.Errorf("%w: invalid %s object", errChannelInput, key)
		}
		if err := checkGeminiSharedResources(nested); err != nil {
			return err
		}
	}
	return nil
}

// checkGeminiTools 按白名单校验 Gemini tools 字段，阻断 fileSearch/retrieval 等服务端文件或向量存储工具及未知工具键。
func checkGeminiTools(raw any) error {
	tools, ok := raw.([]any)
	if !ok {
		return fmt.Errorf("%w: Gemini tools must be a JSON array", errChannelInput)
	}
	for _, item := range tools {
		tool, ok := item.(map[string]any)
		if !ok || len(tool) == 0 {
			return fmt.Errorf("%w: each Gemini tool entry must be a non-empty object", errChannelInput)
		}
		for k := range tool {
			switch k {
			case "functionDeclarations", "function_declarations",
				"googleSearch", "google_search",
				"googleSearchRetrieval", "google_search_retrieval",
				"codeExecution", "code_execution",
				"urlContext", "url_context":
			default:
				return fmt.Errorf("%w: unsupported Gemini tool %q for a shared channel", errChannelInput, k)
			}
		}
	}
	return nil
}

func checkGeminiContentFileData(raw any) error {
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if err := checkGeminiContentFileData(item); err != nil {
				return err
			}
		}
	case map[string]any:
		if model.IsGeminiClip(v) {
			return nil // CheckBodyClips has checked it
		}
		if _, present := v["fileData"]; present {
			return fmt.Errorf("%w: supply media inline; provider fileData references are unsupported", errChannelInput)
		}
		if _, present := v["file_data"]; present {
			return fmt.Errorf("%w: supply media inline; provider file_data references are unsupported", errChannelInput)
		}
		for _, key := range []string{"parts", "functionResponse", "function_response"} {
			if child, ok := v[key]; ok {
				if err := checkGeminiContentFileData(child); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// checkGeminiInputs 校验原生 Gemini 请求的共享资源禁令与输入模态白名单（覆盖 systemInstruction、contents 及嵌套 generateContentRequest）。
func (c candidate) checkGeminiInputs(body map[string]any) error {
	if err := model.CheckBodyClips(body, c.inputModalities); err != nil {
		return err
	}
	if err := checkGeminiSharedResources(body); err != nil {
		return err
	}
	if c.inputModalities == nil {
		return nil
	}
	return checkGeminiBodyModalities(body, c.inputModalities)
}

func checkGeminiBodyModalities(body map[string]any, policy []string) error {
	if body == nil {
		return nil
	}
	for _, key := range []string{"systemInstruction", "system_instruction", "contents"} {
		if err := checkGeminiContentModalities(body[key], policy); err != nil {
			return err
		}
	}
	for _, key := range []string{"generateContentRequest", "generate_content_request"} {
		if nested, ok := body[key].(map[string]any); ok {
			if err := checkGeminiBodyModalities(nested, policy); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkGeminiContentModalities(raw any, policy []string) error {
	switch v := raw.(type) {
	case []any:
		for _, item := range v {
			if err := checkGeminiContentModalities(item, policy); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, key := range []string{"inlineData", "inline_data"} {
			if inlineRaw, ok := v[key]; ok && inlineRaw != nil {
				inline, _ := inlineRaw.(map[string]any)
				mimeType, _ := inline["mimeType"].(string)
				if mimeType == "" {
					mimeType, _ = inline["mime_type"].(string)
				}
				mimeNorm := strings.ToLower(strings.TrimSpace(mimeType))
				if strings.HasPrefix(mimeNorm, "image/") {
					if slices.Contains(policy, "image") {
						continue
					}
					return fmt.Errorf("%w: %w", errChannelInput, errImageInputDisabled)
				}
				if model.IsGeminiClip(v) {
					continue // CheckBodyClips has checked it
				}
				return fmt.Errorf("%w: inline media type is outside the channel's declared input modalities", errChannelInput)
			}
		}
		for _, key := range []string{"parts", "functionResponse", "function_response"} {
			if child, ok := v[key]; ok {
				if err := checkGeminiContentModalities(child, policy); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (g *Gateway) modelHandler(api modelAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.serveModelRequest(w, r, api, g.showProviders())
	}
}

func (g *Gateway) serveModelRequest(w http.ResponseWriter, r *http.Request, api modelAPI, show bool) {
	fail := writeErr
	if api == messagesAPI {
		fail = writeAnthropicErr
	}
	var pid string
	if p := principalFrom(r.Context()); p != nil {
		pid = p.User
		if pid == "" {
			pid = p.KeyID
		}
	}
	q := modelRequest{api: api, header: r.Header, showProviders: show, principalID: pid}
	if err := decode(r, &q.body); err != nil {
		g.failBody(w, r, "model:", err, fail)
		return
	}
	q.stream = requestStreams(q.body)
	asked, _ := q.body["model"].(string)
	pp, err := extractMemberRoutingPolicy(show, q.body)
	if err != nil {
		writeRoutingPolicyError(w, api, err)
		return
	}
	g.runModelRequest(w, r, &q, asked, pp, fail)
}

// resolveModelCandidates 解析模型候选并统一处理策略冲突、会话固定错误与未授权拒绝记录。
func (g *Gateway) resolveModelCandidates(w http.ResponseWriter, r *http.Request, api modelAPI, asked string, pp ProviderPrefs, show bool, fail func(http.ResponseWriter, error)) ([]candidate, string, *http.Request, bool) {
	pin := requestPin(r.Header)
	cands, err := g.requestCandidates(r, asked, pp, pin, show)
	if err != nil {
		var policyError *provider.RoutingPolicyError
		if errors.As(err, &policyError) {
			g.recordChannelRejection(w, r, err)
			if policyError.Code == "provider_conflict" {
				writeActionableError(w, http.StatusBadRequest, "provider_conflict", "invalid_request_error", api == messagesAPI, err)
				return nil, "", r, false
			}
			writeRoutingPolicyError(w, api, err)
			return nil, "", r, false
		}
		if errors.Is(err, errInvalidSessionPin) {
			g.recordChannelRejection(w, r, err)
			writeActionableError(w, http.StatusBadRequest, "invalid_session_pin", "invalid_request_error", api == messagesAPI, err)
			return nil, "", r, false
		}
		g.recordChannelRejection(w, r, err)
		fail(w, err)
		return nil, "", r, false
	}
	asked = recordedModelName(asked)
	if cands[0].slotRevision != 0 && asked != "" {
		w.Header().Set("X-Tollarch-Slot", asked)
	}
	if g.rejectPausedSession(w, r, cands[0], asked, api, fail) {
		return nil, "", r, false
	}
	return cands, pin, r, true
}

// runModelRequest 对任意协议的模型请求执行统一的候选路由、兼容性预检与共享调度。
func (g *Gateway) runModelRequest(w http.ResponseWriter, r *http.Request, q *modelRequest, asked string, pp ProviderPrefs, fail func(http.ResponseWriter, error)) {
	r = g.withTask(r, q.body)
	pubHint, _, _ := g.resolveVisibleModelRef(asked, q.showProviders)
	aff := g.extractRequestAffinity(principalFrom(r.Context()), strings.TrimPrefix(pubHint, "managed/"), r, q.body, recognizedClient(recordedClient(r.Context())))
	r = withAffinityContext(r, aff)
	if q.principalID == "" {
		if p := principalFrom(r.Context()); p != nil {
			q.principalID = firstNonEmptyStr(p.User, p.KeyID)
		}
	}
	q.g = g
	q.asked = asked
	q.generate = true
	cands, pin, r, ok := g.resolveModelCandidates(w, r, q.api, asked, pp, q.showProviders, fail)
	if !ok {
		return
	}
	// Retain the original name in q.asked for the post-authorization check.
	asked = recordedModelName(asked)
	first := cands[0]
	if firstPub := strings.TrimPrefix(first.id, "managed/"); firstPub != strings.TrimPrefix(pubHint, "managed/") {
		aff = g.extractRequestAffinity(principalFrom(r.Context()), firstPub, r, q.body, recognizedClient(recordedClient(r.Context())))
		r = withAffinityContext(r, aff)
	}
	compPol, compErr := effectiveRequestCompliancePolicy(r)
	if compErr != nil {
		fail(w, compErr)
		return
	}
	if compliancePolicyActive(compPol) {
		zdrCands, zdrErr := filterCompliantCandidates(cands, compPol)
		if zdrErr != nil || len(zdrCands) == 0 {
			call, err := g.beginModel(w, r, first.id, asked, first.slotRevision, first.revision != 0)
			if err != nil {
				fail(w, err)
				return
			}
			call.Status, call.Err = "denied", errZDRPolicyBlocked.Error()
			call.accessDenied = true
			g.Bus.Emit(r.Context(), hooks.MeterRecord, call)
			fail(w, errZDRPolicyBlocked)
			return
		}
		cands = zdrCands
		first = cands[0]
	}
	eligible, why := q.compatibleCandidates(cands)
	if q.missingPlanPin(g, cands, asked, pin) {
		// Even a single deployment can be reassigned to another account.
		why = errSessionPinRequired
		eligible = nil
	} else if first.revision != 0 && pin == "" && q.boundHistory() {
		// A slot can change accounts even when its current target has only one route.
		if first.slotRevision != 0 || g.multipleRouteGroups(first.id, q.api) {
			why = errSessionPinRequired
			eligible = nil
		} else if native := nativeCandidates(eligible, q.api); len(native) > 0 {
			// One account serves every route, so its bound history stays valid;
			// keep it on the endpoint that speaks the caller's protocol.
			eligible = native
		}
	}
	if pin == "" && !q.boundHistory() {
		eligible = g.avoidToolBlindRoutes(q, eligible)
	}
	if len(eligible) == 0 {
		call, err := g.beginModel(w, r, first.id, asked, first.slotRevision, first.revision != 0)
		if err != nil {
			fail(w, err)
			return
		}
		var reqErr *provider.RequestError
		supplierRefusal := errors.As(why, &reqErr)
		if !errors.Is(why, errChannelInput) && !errors.Is(why, errSessionPinRequired) {
			call.Skipped = q.rejectedFormats(cands, !supplierRefusal && pin == "" && pp.IsZero() && r.Header.Get(RequireZDRHeader) == "")
		}
		if supplierRefusal {
			g.finish(r.Context(), call, nil, "", nil, sanitizedSupplierRequestAuditErr(reqErr))
			w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
			w.Header().Del("X-Tollarch-Provider")
			w.Header().Del("X-Tollarch-Fallback-From")
			writeRoutingPolicyError(w, q.api, reqErr)
			return
		}
		var rte *model.ResponsesTranslationError
		if q.api == responsesAPI && errors.As(why, &rte) {
			g.finish(r.Context(), call, nil, "", nil, sanitizedResponsesTranslationAuditErr(rte))
			w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
			w.Header().Del("X-Tollarch-Provider")
			w.Header().Del("X-Tollarch-Fallback-From")
			w.Header().Set("Content-Type", "application/json")
			status := rte.StatusCode
			if status == 0 {
				status = http.StatusBadRequest
			}
			w.WriteHeader(status)
			_, _ = w.Write(rte.ToResponsesErrorBody())
			return
		}
		// Translation errors can quote caller-supplied roles and field names.
		// Retain only fixed causes and diagnostics from the error catalog.
		if !errors.Is(why, errChannelInput) && !errors.Is(why, errSessionPinRequired) && unsupportedTranslationItem(why).param == "" {
			why = model.ErrRequestTranslation
		}
		g.rejectModelTranslation(w, r, call, why, q.api == messagesAPI)
		return
	}
	g.dispatchModel(w, r, q, asked, eligible, pp, fail)
}

func (q *modelRequest) compatibleCandidates(cands []candidate) ([]candidate, error) {
	var why error
	eligible := cands[:0]
	for _, c := range cands {
		if err := q.check(c); err != nil {
			why = tellingRefusal(why, err)
			continue
		}
		eligible = append(eligible, c)
	}
	return eligible, why
}

// Disabled or temporarily unconfigured deployments may have served the previous
// turn. Their presence still matters when replaying provider-bound history.
// Endpoints of one account and upstream model share that history, so several
// protocols of the same account count once.
func (g *Gateway) multipleRouteGroups(id string, api modelAPI) bool {
	var first string
	for _, c := range g.channels.snapshot() {
		if "managed/"+c.PublicModel != id ||
			(c.Protocol == string(responsesAPI)) != (api == responsesAPI) && !clientTranslates(api, c.Protocol) ||
			(c.Protocol == string(geminiAPI)) != (api == geminiAPI) && !clientTranslates(api, c.Protocol) {
			continue
		}
		key := c.routeGroup()
		if first == "" {
			first = key
		} else if key != first {
			return true
		}
	}
	return false
}

// routeGroup names the account and upstream model behind a deployment. Chat,
// Messages and Responses endpoints of one account form one group.
func (c Channel) routeGroup() string {
	if c.ConnectionID == "" {
		return "deployment/" + c.ID
	}
	return c.ConnectionID + "/" + c.UpstreamModel
}

// clientTranslates reports whether a client protocol reaches an upstream
// protocol through Tollarch's translators.
func clientTranslates(api modelAPI, upstream string) bool {
	switch api {
	case responsesAPI:
		return chatShaped(modelAPI(upstream)) || upstream == string(messagesAPI) || upstream == string(geminiAPI)
	case chatAPI:
		return upstream == string(messagesAPI) || upstream == string(responsesAPI) || upstream == string(geminiAPI)
	case messagesAPI:
		return chatShaped(modelAPI(upstream)) || upstream == string(responsesAPI) || upstream == string(geminiAPI)
	case geminiAPI:
		return chatShaped(modelAPI(upstream)) || upstream == string(messagesAPI) || upstream == string(responsesAPI)
	case decisionAPI:
		return chatShaped(modelAPI(upstream)) || upstream == string(messagesAPI) || upstream == string(responsesAPI) || upstream == string(geminiAPI)
	}
	return false
}

func nativeCandidates(cands []candidate, api modelAPI) []candidate {
	var out []candidate
	for _, c := range cands {
		if c.m != nil && modelAPI(c.m.Upstream.Protocol) == api {
			out = append(out, c)
		}
	}
	return out
}

// preferNative keeps the routing order but moves deployments that speak the
// caller's protocol ahead of those that need translation.
func preferNative(batch []candidate, api modelAPI) []candidate {
	out := slices.Clone(batch)
	native := func(c candidate) int {
		if c.m != nil && modelAPI(c.m.Upstream.Protocol) == api {
			return 0
		}
		return 1
	}
	// A native format on B must never override preference for A. Groups
	// already follow the account order chosen by affinity and weights.
	for rest := out; len(rest) > 0; {
		n := 1
		for n < len(rest) && rest[n].planRoute.account == rest[0].planRoute.account {
			n++
		}
		slices.SortStableFunc(rest[:n], func(a, b candidate) int { return native(a) - native(b) })
		rest = rest[n:]
	}
	return out
}

// currentModelPrincipal reads the caller of a running request again, from the key
// or the browser session. Unlike the check at the start, it records no use.
func (g *Gateway) currentModelPrincipal(r *http.Request) (*access.Principal, error) {
	var p *access.Principal
	var err error
	if access.BearerKey(r) != "" {
		p, err = g.Access.RevalidateRequest(r)
	} else {
		var s auth.Session
		if s, err = g.session(r); err == nil {
			p, err = g.Access.PrincipalFor(s.User)
		}
	}
	if start := principalFrom(r.Context()); err == nil && start != nil && (p.User != start.User || p.Kind != start.Kind) {
		err = access.ErrUnauthenticated // the request belongs to someone else
	}
	if err != nil {
		return nil, err
	}
	return p, nil
}

// modelPrincipal returns the caller as of now, who may use the model.
func (g *Gateway) modelPrincipal(r *http.Request, modelID, asked string) (*access.Principal, error) {
	capID := modelCapabilityID(modelID)
	var (
		p            *access.Principal
		baseEntitled bool
		err          error
	)
	if access.BearerKey(r) != "" {
		p, baseEntitled, err = g.Access.RevalidateRequestForCapability(r, capID)
	} else {
		var s auth.Session
		if s, err = g.session(r); err == nil {
			p, baseEntitled, err = g.Access.PrincipalForCapability(s.User, capID)
		}
	}
	if start := principalFrom(r.Context()); err == nil && start != nil && (p.User != start.User || p.Kind != start.Kind) {
		err = access.ErrUnauthenticated // the request belongs to someone else
	}
	if err != nil {
		return nil, err
	}
	if !g.entitledForModelWithBase(p, baseEntitled, capID, asked) {
		return nil, access.ErrNotEntitled
	}
	return p, nil
}

// 复核当前调用方的实时凭据与模型授权，避免使用过期的上下文主体。
func (g *Gateway) recheckModelAccess(r *http.Request, modelID string, requestedModel ...string) error {
	asked := ""
	if len(requestedModel) > 0 {
		asked = requestedModel[0]
	}
	_, err := g.modelPrincipal(r, modelID, asked)
	return err
}

// The member and deployment may have changed between reading the request and
// dispatch, both before the first attempt and while awaiting a previous one.
func (g *Gateway) checkDeployment(r *http.Request, c *candidate, requestedModel ...string) error {
	asked := ""
	if len(requestedModel) > 0 {
		asked = requestedModel[0]
	}
	p, err := g.modelPrincipal(r, c.id, asked)
	if err != nil {
		return err
	}
	if c.revision == 0 {
		return g.staticSpending(r.Context(), asked)
	}
	return g.checkRoute(p, c, asked)
}

// checkRoute reports a deployment that changed since the request was read, or
// whose subscription no longer serves the caller. It is the last check before an
// attempt.
func (g *Gateway) checkRoute(p *access.Principal, c *candidate, asked string) error {
	ch, err := g.currentRoute(*c)
	if err != nil {
		return err
	}
	return g.checkSubscription(p, ch, asked, c)
}

func (g *Gateway) currentRoute(c candidate) (Channel, error) {
	for _, ch := range g.channels.snapshot() {
		if ch.ID == c.deploymentID {
			switch {
			case !ch.routable():
				if !ch.Enabled {
					return Channel{}, routeChangedError{"disabled"}
				}
				return Channel{}, routeChangedError{"not configured"}
			case !c.matchesConfig(ch):
				return Channel{}, routeChangedError{"revision changed"}
			}
			return ch, nil
		}
	}
	return Channel{}, routeChangedError{"removed"}
}

func (g *Gateway) skippedChannelFor(c candidate, reason string) meter.SkippedChannel {
	protocol := ""
	plugin := ""
	if c.m != nil {
		protocol = c.m.Upstream.Protocol
		plugin = c.m.ID
	}
	return meter.SkippedChannel{
		AccountName:  g.accountName(c.connectionID, plugin),
		ConnectionID: c.connectionID,
		DeploymentID: c.deploymentID,
		Revision:     c.revision,
		Protocol:     protocol,
		Plugin:       plugin,
		Reason:       reason,
	}
}

type attemptRates struct {
	reference *pricing.ResolvedRates
	managed   pricing.ResolvedRates
	static    map[string]float64
	catalog   *catalog.Catalog
	currency  string
}

// at returns the rates for a response that ended at t.
func (r attemptRates) at(t time.Time) attemptRates {
	r.managed = r.managed.At(t)
	return r
}

func (g *Gateway) resolveAttemptRates(c candidate, catalogID string) (r attemptRates) {
	if c.revision != 0 {
		r.managed = g.resolvePrice(c.priceQuery(catalogID))
		r.currency = r.managed.Currency
	} else {
		if g.Catalog != nil {
			if cm, ok := g.Catalog.Lookup(c.m.Provider(), c.upstream); ok {
				r.catalog = catalog.New()
				r.catalog.SetModels(c.m.Provider(), cm)
			}
		}
		r.managed = pricing.ResolveManifestModelRates(c.m, r.catalog, c.upstream)
		r.static, r.currency, _ = pricing.ModelRates(c.m, r.catalog, c.upstream)
		if r.managed.Currency != "" {
			r.currency = r.managed.Currency
		}
	}
	r.currency = strings.ToUpper(r.currency)
	return r
}

var errMixedModelExemption = errors.New("spend exemption differs from prior attempt")

type foldedIntentError struct {
	err    error
	exempt bool
	held   bool
}

func (e *foldedIntentError) Error() string { return e.err.Error() }
func (e *foldedIntentError) Unwrap() error { return e.err }
func (e *foldedIntentError) mustFail(selfhost bool, slotRevision int64) bool {
	return selfhost || e.exempt || e.held || slotRevision != 0
}

func (g *Gateway) reserveModelAttempt(ctx context.Context, q *modelRequest, c candidate, call *Call, rates attemptRates, destination channelDestination, priorUncharged bool) error {
	return g.tryModelReservation(ctx, q, c, call, rates, destination, priorUncharged, true, nil, nil)
}

func (g *Gateway) reserveModelAttemptWithIntent(ctx context.Context, q *modelRequest, c candidate, call *Call, rates attemptRates, destination channelDestination, priorUncharged bool, intent *meter.AttemptIntent) error {
	return g.tryModelReservation(ctx, q, c, call, rates, destination, priorUncharged, true, intent, nil)
}

func (g *Gateway) reserveModelAttemptWithIntentAndSearchPlan(ctx context.Context, q *modelRequest, c candidate, call *Call, rates attemptRates, destination channelDestination, priorUncharged bool, intent *meter.AttemptIntent, searchPlanOut *hostedSearchBoundPlan) error {
	return g.tryModelReservation(ctx, q, c, call, rates, destination, priorUncharged, true, intent, searchPlanOut)
}

var errNotKept = errors.New("reservation not kept")

// couldReserve asks whether the caller's limits leave room for a model that the
// request passed over before they were looked at. It keeps nothing.
func (g *Gateway) couldReserve(ctx context.Context, q *modelRequest, c candidate, call *Call) bool {
	destination := g.describeDestination(c.m.Upstream.URL, c.upstream)
	rates := g.ratesForRequest(q, c, destination.CatalogID)
	return errors.Is(g.tryModelReservation(ctx, q, c, call, rates, destination, true, false, nil, nil), errNotKept)
}

func (g *Gateway) tryModelReservation(ctx context.Context, q *modelRequest, c candidate, call *Call, rates attemptRates, destination channelDestination, priorUncharged, keep bool, intent *meter.AttemptIntent, searchPlanOut *hostedSearchBoundPlan) error {
	var (
		exempt          bool
		held            = call.quotaHeld
		exchangeRates   map[string]float64
		intentID        string
		writtenIntent   meter.AttemptIntent
		attemptedIntent bool
	)
	// Sizing a request reads its whole body, and the transaction below holds locks
	// that others wait for. The result, an error included, only matters where
	// a limit applies: without one, a request with no known maximum goes out.
	boundVal, searchPlan, boundErr := int64(0), hostedSearchBoundPlan{}, error(quota.ErrNoBound)
	hasClip := false
	if g.quotaRepo() != nil && g.Ledger.HasStore() {
		boundVal, searchPlan, boundErr = modelAttemptBoundWithPlan(q, c, rates, destination)
		hasClip = !q.retrieval && model.HasClip(q.body)
	}
	bound := func() (int64, error) { return boundVal, boundErr }
	err := g.withOptionalReservationPolicyForModel(ctx, call.Principal, c.id, func(ctx context.Context, tx access.QuotaTx, policy quotaPolicy) error {
		// Reset per-attempt locals in case errNeedsStoreLock retries the callback.
		exempt, held, exchangeRates, intentID, writtenIntent, attemptedIntent = false, call.quotaHeld, nil, "", meter.AttemptIntent{}, false
		var err error
		exempt, _, err = readModelQuotaExemption(ctx, tx, c.id)
		if err != nil {
			return err
		}
		if len(call.Attempts) != 0 && call.quotaExempt != exempt && call.Capability != "model:"+c.id {
			return errMixedModelExemption
		}
		if exempt && held {
			if !priorUncharged {
				return errMixedModelExemption
			}
			if tx != nil {
				if err := tx.LockMembers(ctx, call.Principal); err != nil {
					return err
				}
			}
			if err := quota.ReleaseInTx(ctx, tx, call.RequestID); err != nil {
				return errLedgerUnavailable
			}
			held = false
		}
		if !exempt {
			if err := quota.CheckPaused(policy.limits); err != nil {
				return err
			}
			amounts, err := readSpendAmountsTx(ctx, tx, call.Principal)
			if err != nil {
				return err
			}
			if len(policy.limits) > 0 || amounts.any() {
				if tx != nil {
					if err := tx.LockMembers(ctx, call.Principal); err != nil {
						return err
					}
				}
				refusal := func(err error) error {
					if !hasClip {
						return err
					}
					return g.clipRefusal(ctx, tx, q, c, call, policy, boundVal, rates.currency, err)
				}
				reserved, reserveErr := g.reserveSpend(ctx, tx, call, rates.currency, bound, policy)
				if reserveErr != nil {
					if errors.Is(reserveErr, errLedgerUnavailable) {
						return reserveErr
					}
					return refusal(reserveErr)
				}
				held = held || reserved
				exchangeRates = holdRates(reserved, policy.rates)
			}
		}
		if call.ledgerIntentID != "" && call.quotaExempt != exempt {
			if tx == nil {
				return errLedgerUnavailable
			}
			if err := tx.LockMembers(ctx, call.Principal); err != nil {
				return err
			}
			if err := tx.SetPendingQuotaExemption(ctx, call.ledgerIntentID, exempt); err != nil {
				return errLedgerUnavailable
			}
		}
		if !keep {
			return errNotKept
		}
		if intent != nil && call.ledgerIntentID == "" && tx != nil && g.canFoldIntent() {
			writtenIntent = *intent
			writtenIntent.QuotaExempt = exempt
			attemptedIntent = true
			id, ierr := g.Ledger.BeginAttemptTx(ctx, tx.SQLTx(), writtenIntent)
			if ierr != nil {
				return &foldedIntentError{err: ierr, exempt: exempt, held: held}
			}
			intentID = id
		}
		return nil
	})
	if err == nil {
		call.quotaExempt, call.quotaHeld = exempt, held
		call.holdRates = exchangeRates
		if searchPlanOut != nil && held && !exempt {
			*searchPlanOut = searchPlan
		}
		if intentID != "" {
			g.recordFoldedIntent(call, intentID, writtenIntent)
		}
		return nil
	}
	var fie *foldedIntentError
	if errors.As(err, &fie) {
		g.noteFoldedIntentErr(call, fie.err)
		return fie
	}
	if attemptedIntent && !errors.Is(err, errNotKept) {
		g.noteFoldedIntentErr(call, err)
		return &foldedIntentError{err: err, exempt: exempt, held: held}
	}
	return err
}

// reserveSpend checks all limits and writes one hold in the same transaction.
// Only callers subject to a limit need a known maximum.
func (g *Gateway) reserveSpend(ctx context.Context, tx access.QuotaTx, call *Call, currency string, bound func() (int64, error), policy quotaPolicy) (bool, error) {
	extra, err := g.checkScopedKeyAndSharedPoolsTx(ctx, tx, call, currency, bound, policy)
	if err != nil || (!extra && len(policy.limits) == 0) {
		return false, err
	}
	if tx == nil || !g.Ledger.HasStore() {
		return false, errLedgerUnavailable
	}
	amount, err := bound()
	if err != nil {
		return false, err
	}
	err = quota.ReserveInTx(ctx, tx, call.RequestID, call.Principal.User, currency, amount, call.Started, g.router().nowTime(), policy.calendar, policy.limits, policy.rates)
	if err != nil && !errors.Is(err, access.ErrBudget) && !errors.Is(err, quota.ErrMissingExchangeRate) && !errors.Is(err, quota.ErrNoBound) && !errors.Is(err, quota.ErrReservationReleased) {
		return false, errLedgerUnavailable
	}
	return err == nil, err
}

func modelAttemptBound(q *modelRequest, c candidate, rates attemptRates, destination channelDestination) (int64, error) {
	amount, _, err := modelAttemptBoundWithPlan(q, c, rates, destination)
	return amount, err
}

func modelAttemptBoundWithPlan(q *modelRequest, c candidate, rates attemptRates, destination channelDestination) (int64, hostedSearchBoundPlan, error) {
	if q.retrieval {
		amount, err := retrievalAttemptBound(q.body, c, rates)
		return amount, hostedSearchBoundPlan{}, err
	}
	searchPlan, err := q.planHostedSearchBound(c)
	if err != nil {
		return 0, hostedSearchBoundPlan{}, err
	}
	body := q.body
	if translated := q.translatedForCandidate(c); translated != nil {
		body = translated
	}
	if c.revision == 0 {
		if _, err := quota.StaticAmount(rates.static, 0, 0, 1); err != nil {
			return 0, hostedSearchBoundPlan{}, err
		}
	} else if rates.managed.Source == pricing.SourceUnknown {
		return 0, hostedSearchBoundPlan{}, quota.ErrUnpriced
	}
	if searchPlan.active && searchPlan.unitMicros > 0 {
		tokenCur := strings.ToUpper(strings.TrimSpace(rates.currency))
		if tokenCur == "" {
			tokenCur = "USD"
		}
		if tokenCur != searchPlan.currency {
			return 0, hostedSearchBoundPlan{}, errProviderTool
		}
	}
	if !searchPlan.active && !q.costBoundable() {
		if q.providerRunsTool() {
			return 0, hostedSearchBoundPlan{}, errProviderTool
		}
		return 0, hostedSearchBoundPlan{}, quota.ErrNoBound
	}
	fallback := q.g.routeMaxOutput(c, destination)
	// Read the client's cap so a translator's implicit default cannot stand in for a known cap.
	output, err := quota.Output(q.body, string(q.api), fallback)
	if err != nil {
		return 0, hostedSearchBoundPlan{}, err
	}
	if body != nil && string(q.api) != c.m.Upstream.Protocol && c.m.Upstream.Protocol == string(messagesAPI) {
		if translated, err := quota.Output(body, string(messagesAPI), fallback); err == nil {
			output = max(output, translated)
		}
	}
	var wire map[string]any
	if searchPlan.active && searchPlan.injectCap > 0 {
		wire = model.DeepCopyBody(body)
		applyInjectedSearchCapToBody(wire, searchPlan)
	} else {
		wire = copyBody(body)
	}
	if c.m.Upstream.Protocol != string(geminiAPI) {
		wire["model"] = c.upstream
	}
	if c.m.Upstream.Protocol == string(responsesAPI) && wire["store"] == nil {
		wire["store"] = false
	}
	if stream, _ := wire["stream"].(bool); stream && c.m.Upstream.Protocol != string(messagesAPI) && c.m.Upstream.Protocol != string(responsesAPI) && c.m.Upstream.Protocol != string(geminiAPI) && c.m.Upstream.Protocol != "mock" {
		options, _ := wire["stream_options"].(map[string]any)
		options = copyBody(options)
		options["include_usage"] = true
		wire["stream_options"] = options
	}
	window := 0
	if model.HasClip(q.body) {
		if window = q.g.routeMaxInput(c, destination); window == 0 {
			return 0, hostedSearchBoundPlan{}, errClipUnbounded
		}
	}
	var input int64
	if searchPlan.active {
		input, err = quota.InputWithinForHostedSearch(wire, c.m.Upstream.Protocol, int64(window))
	} else {
		input, err = quota.InputWithin(wire, c.m.Upstream.Protocol, int64(window))
	}
	if err != nil {
		return 0, hostedSearchBoundPlan{}, err
	}
	copies, err := quota.ChoicesForProtocol(body, string(q.api))
	if err != nil {
		return 0, hostedSearchBoundPlan{}, err
	}
	if searchPlan.active {
		var cfg *config.Config
		if q.g != nil {
			cfg = q.g.Cfg
		}
		bufferTokens := saturatingMulInt64(searchPlan.searchCap, cfg.HostedSearchContextBufferTokens())
		totalInput := saturatingAddInt64(input, bufferTokens)
		tokenHold, err := rates.bound(c, totalInput, output, copies)
		if err != nil {
			return 0, hostedSearchBoundPlan{}, err
		}
		totalSearches := saturatingMulInt64(searchPlan.searchCap, copies)
		return quota.WithSearchFee(tokenHold, totalSearches, searchPlan.unitMicros), searchPlan, nil
	}
	amount, err := rates.bound(c, input, output, copies)
	return amount, hostedSearchBoundPlan{}, err
}

// bound is the most that these tokens can cost.
func (r attemptRates) bound(c candidate, input, output, copies int64) (int64, error) {
	if c.revision == 0 {
		return quota.StaticAmount(pricing.ModelBoundRates(c.m, r.catalog, c.upstream, input), input, output, copies)
	}
	return quota.ManagedAmount(r.managed, input, output, copies)
}

// A fallback is a new authorization and pricing decision inside the same
// logical request. Leave the last attempted capability intact until send.
func (g *Gateway) prepareSlotFallback(r *http.Request, q *modelRequest, call *Call, pp ProviderPrefs, target string, plan *slotRoutePlan) ([]candidate, error) {
	p, err := g.currentModelPrincipal(r)
	if err != nil {
		return nil, err
	}
	rows, err := g.slotTargetCandidates(p, call.RequestedModel, pp, "", q.showProviders, target, call.slotRevision, plan.channels)
	if err != nil {
		if errors.Is(err, access.ErrStoreUnreadable) {
			return nil, access.ErrStoreUnreadable
		}
		if errors.Is(err, access.ErrNotEntitled) {
			return nil, access.ErrNotEntitled
		}
		return nil, category.ErrNoVendor
	}
	check := &Call{
		RequestID: call.RequestID, Client: call.Client, Principal: p, Started: call.Started,
		Capability: "model:" + rows[0].id, RequestedModel: call.RequestedModel, slotRevision: call.slotRevision,
	}
	if err := g.checkCallPolicy(r.Context(), check); err != nil {
		return nil, err
	}
	if compPol, compErr := effectiveRequestCompliancePolicy(r); compErr == nil && compliancePolicyActive(compPol) {
		filteredRows, zdrErr := filterCompliantCandidates(rows, compPol)
		if zdrErr != nil || len(filteredRows) == 0 {
			return nil, errZDRPolicyBlocked
		}
		rows = filteredRows
	}
	eligible, _ := q.compatibleCandidates(rows)
	if len(eligible) == 0 {
		return nil, model.ErrRequestTranslation
	}
	for i := range eligible {
		eligible[i].slotPlan = plan
	}
	call.Principal = p
	return g.avoidToolBlindRoutes(q, eligible), nil
}

func dispatchBatches(tiers []managedTier, cands []candidate) [][]candidate {
	if len(tiers) == 0 {
		return [][]candidate{cands}
	}
	return make([][]candidate, len(tiers))
}

func (g *Gateway) dispatchModel(w http.ResponseWriter, r *http.Request, q *modelRequest, asked string, cands []candidate, pp ProviderPrefs, fail func(http.ResponseWriter, error)) {
	ctx := r.Context()
	p := principalFrom(ctx)
	task := taskFromContext(ctx)
	aff := affinityFromContext(ctx)
	pin := requestPin(r.Header)
	trafficClass := ClassifyTrafficClass(p, r.Header)
	selfhost := g.Cfg.Profile == "selfhost"
	showProviders := q.showProviders
	managed := cands[0].revision != 0
	offered := cands
	oneCall := managed
	var call *Call
	var prechecked *access.Principal
	var precheckedModel string
	var err, preflightErr, reservationErr, unpricedErr error
	var tiers []managedTier
	if oneCall {
		id := cands[0].id
		call, err = g.beginModel(w, r, id, asked, cands[0].slotRevision, managed)
		if err != nil {
			fail(w, err)
			return
		}
		aff.requestID = call.RequestID
		// 在推进共享 WRR 桶状态前复核实时授权，避免配额预留期间被撤销的请求消耗轮次。
		if prechecked, err = g.modelPrincipal(r, id, asked); err != nil {
			call.Status, call.Err = "error", err.Error()
			if accessLost(err) {
				call.accessDenied = errors.Is(err, access.ErrNotEntitled)
				call.Status = "denied"
			}
			g.Bus.Emit(ctx, hooks.MeterRecord, call)
			fail(w, err)
			return
		}
		precheckedModel = id
		if managed {
			tiers, cands = g.planManagedTiers(strings.TrimPrefix(id, "managed/"), cands, pp)
		}
	}
	allowFallback := pp.FallbacksAllowed() && q.replayable()
	if !allowFallback {
		if len(tiers) > 0 {
			tiers = tiers[:1]
		} else {
			cands = cands[:1]
		}
	}
	plan := cands[0].slotPlan
	var fallbacks []string
	if plan != nil {
		fallbacks = plan.targets
	}
	batches := dispatchBatches(tiers, cands)
	var tried []string
	var a *attemptWriter
	var status int
	var lastSkip *attemptSkip
	var callMicrodollars *int64
	var callCurrency, callPriceSource string
	var callCostPending bool
	var batchThrottleRetrySec int
	var bulkheadRejectErr error
	var refusedFormats []string
	var advice attemptRetry // from every attempt so far
	// The route that is back first, and what it would have been asked.
	var resting *attemptSkip
	var restingRoute candidate
	var restingRequest *modelRequest
	refuse := func(err error) {
		advice.refused(w.Header(), err)
		fail(w, err)
	}
	routingReason := affinity.ReasonNoSessionKey
	stop, keepingHold := false, false
	targetStart := 0
	for i := 0; ; i++ {
		// Only arrive here after mayFailoverAttempt allowed another attempt and
		// the current target exhausted its own deployments. Never skip a refused
		// or unusable target to reach a later one.
		if i == len(batches) {
			// Routing skipped every route of this target for its health and nothing
			// was sent, so a fixed name moves on to its next model, as the
			// status page says it does (routeReach.servedBy).
			healthSkipped := len(call.Attempts) == targetStart && lastSkip != nil && preflightErr == nil &&
				unpricedErr == nil && bulkheadRejectErr == nil && batchThrottleRetrySec == 0 && len(fallbacks) > 0
			if targetStart > 0 && len(call.Attempts) == targetStart && reservationErr == nil && !healthSkipped {
				switch {
				case accessLost(preflightErr):
					reservationErr = preflightErr
				case unpricedErr != nil:
					reservationErr = unpricedErr
				default:
					reservationErr = category.ErrNoVendor
				}
			}
			if len(fallbacks) == 0 || !allowFallback || reservationErr != nil || ctx.Err() != nil {
				break
			}
			rejected := mayFailoverAttempt(allowFallback, managed, true, false, false, nil, status, err, ctx.Err())
			if !healthSkipped && (len(call.Attempts) == targetStart || !rejected) {
				break
			}
			next, checkErr := g.prepareSlotFallback(r, q, call, pp, fallbacks[0], plan)
			if checkErr != nil {
				reservationErr = checkErr
				break
			}
			prechecked, precheckedModel = nil, ""
			fallbacks = fallbacks[1:]
			targetStart = len(call.Attempts)
			refusedFormats = nil
			unpricedErr, preflightErr, lastSkip, batchThrottleRetrySec, bulkheadRejectErr = nil, nil, nil, 0, nil
			tiers, cands = g.planManagedTiers(strings.TrimPrefix(next[0].id, "managed/"), next, pp)
			batches = dispatchBatches(tiers, cands)
			i = 0
		}
		batch := batches[i]
		if len(tiers) > 0 {
			if a != nil {
				var accessErr error
				if prechecked, accessErr = g.modelPrincipal(r, cands[0].id, asked); accessErr != nil {
					if targetStart > 0 {
						reservationErr = accessErr
					}
					break
				}
				precheckedModel = cands[0].id
			}
			// 仅在真正进入当前层出站时推进该层 WRR 或无状态加权 HRW 亲和排序，未触达的备用层保持原状。
			var ordered []candidate
			ordered, routingReason = g.orderManagedTierForRequest(tiers[i], strings.TrimPrefix(cands[0].id, "managed/"), aff, pin, pp)
			batch = preferNative(ordered, q.api)
			if !allowFallback {
				batch = batch[:1]
			}
		}
		for _, c := range batch {
			if slices.Contains(refusedFormats, c.m.Upstream.Protocol) {
				call.Skipped = append(call.Skipped, g.skippedChannelFor(c, skipFormatRefused))
				continue
			}
			if !oneCall {
				call, err = g.beginModel(w, r, c.id, asked, c.slotRevision, managed)
				if err != nil {
					refuse(err)
					return
				}
				callMicrodollars = nil
				callCurrency = ""
				callPriceSource = ""
				callCostPending = false
			}
			var current *access.Principal
			if prechecked != nil && precheckedModel == c.id {
				current, preflightErr = prechecked, nil
				prechecked, precheckedModel = nil, ""
			} else {
				current, preflightErr = g.modelPrincipal(r, c.id, asked)
			}
			if preflightErr == nil && managed {
				_, preflightErr = g.currentRoute(c) // the approval of a subscription is read once, before sending
			}
			if preflightErr != nil {
				call.Skipped = append(call.Skipped, g.skippedChannelFor(c, preflightErr.Error()))
				if accessLost(preflightErr) {
					// No other route changes that.
					if targetStart > 0 {
						reservationErr = preflightErr
					}
					stop = true
					break
				}
				continue
			}
			call.Principal = current // the limits that apply to this attempt
			qAttempt, restoreMap, guardRes, guardBlocked := g.guardModelAttempt(ctx, p, q, c)
			if guardBlocked != nil {
				ClearRestoreMap(&restoreMap)
				call.guardBlocked = true
				reservationErr, stop = guardBlocked, true
				break
			}
			if trafficClass == TrafficClassBatch && c.deploymentID != "" {
				if throttled, retrySec := g.shouldThrottleBatchCandidate(c); throttled {
					ClearRestoreMap(&restoreMap)
					if batchThrottleRetrySec == 0 || retrySec < batchThrottleRetrySec {
						batchThrottleRetrySec = retrySec
					}
					call.Skipped = append(call.Skipped, g.skippedChannelFor(c, "batch_headroom_reserved"))
					continue
				}
			}
			bhProviderKey := firstNonEmptyStr(c.routingProviderID(), c.deploymentID)
			releaseBulkhead, bhErr := g.acquireModelBulkhead(ctx, p, bhProviderKey)
			if bhErr != nil {
				ClearRestoreMap(&restoreMap)
				bulkheadRejectErr = bhErr
				var satErr *BulkheadSaturatedError
				if allowFallback && errors.As(bhErr, &satErr) && satErr.Scope == BulkheadScopeProvider {
					call.Skipped = append(call.Skipped, g.skippedChannelFor(c, "bulkhead_provider_saturated"))
					continue
				}
				stop = true
				break
			}
			finishAttempt, skip := g.router().acquireRequestAttemptWithHeaders(g, c, call.RequestID)
			if skip != nil {
				releaseBulkhead()
				ClearRestoreMap(&restoreMap)
				lastSkip = skip
				if skip.rests() && (resting == nil || skip.retryAfterSec < resting.retryAfterSec) {
					resting, restingRoute, restingRequest = skip, c, qAttempt
				}
				call.Skipped = append(call.Skipped, g.skippedChannelFor(c, skip.reason))
				continue
			}
			destination := g.describeDestination(c.m.Upstream.URL, c.upstream)
			rates := g.ratesForRequest(qAttempt, c, destination.CatalogID)
			var intent *meter.AttemptIntent
			var foldedAttempted bool
			if g.canFoldIntent() && call.ledgerIntentID == "" {
				intent = &meter.AttemptIntent{
					SessionKeyHash: task.hash, SessionSource: task.source,
					RequestID:      call.RequestID,
					UserID:         p.User,
					KeyID:          p.KeyID,
					KeyName:        p.KeyName,
					Client:         call.Client,
					PrincipalKind:  p.LedgerKind(),
					Capability:     call.Capability,
					Plugin:         c.m.ID,
					ChannelID:      c.connectionID,
					DeploymentID:   c.deploymentID,
					RequestedModel: asked,
					SlotRevision:   call.slotRevision,
					UpstreamModel:  c.upstream,
					Protocol:       c.m.Upstream.Protocol,
					CreatedAt:      call.Started,
				}
				foldedAttempted = true
			}
			var searchPlan hostedSearchBoundPlan
			reserveErr := g.reserveModelAttemptWithIntentAndSearchPlan(ctx, qAttempt, c, call, rates, destination, noChargeAttempt(status, err), intent, &searchPlan)
			if reserveErr != nil {
				var fie *foldedIntentError
				if errors.As(reserveErr, &fie) {
					if fie.mustFail(selfhost, call.slotRevision) {
						releaseBulkhead()
						ClearRestoreMap(&restoreMap)
						finishAttempt(0, nil, attemptHeaders{}, true)
						if g.rejectSlotConflict(ctx, call, fie.err, w, fail) {
							return
						}
						if !fie.held && !call.quotaHeld && len(call.Attempts) == 0 {
							if fie.exempt {
								// Let hooks and traces see the refusal; nothing went upstream.
								call.Status, call.Err = "denied", errLedgerUnavailable.Error()
								g.Bus.Emit(ctx, hooks.MeterRecord, call)
							}
							refuse(errLedgerUnavailable)
							return
						}
						// Release any hold from an earlier attempt; the finish path below records attempts that already went out.
						g.releaseModelReservation(ctx, call)
						reservationErr, stop = errLedgerUnavailable, true
						break
					}
				} else {
					releaseBulkhead()
					ClearRestoreMap(&restoreMap)
					finishAttempt(0, nil, attemptHeaders{}, true)
					if errors.Is(reserveErr, errMixedModelExemption) {
						call.Skipped = append(call.Skipped, g.skippedChannelFor(c, reserveErr.Error()))
						continue
					}
					// Skip a search model only when the request itself is portable to
					// an ordinary model. An explicit search still fails before egress.
					routeSearch := errors.Is(reserveErr, errAutomaticSearch) && q.searchKind() == ""
					if managed && (routeSearch || errors.Is(reserveErr, quota.ErrUnpriced) || errors.Is(reserveErr, quota.ErrMissingExchangeRate) || errors.Is(reserveErr, errClipUnbounded) ||
						errors.Is(reserveErr, access.ErrBudget) && model.HasClip(q.body)) {
						// Prices belong to a deployment. One without a price, without a rate
						// for its currency, without a known limit for a clip, or with a clip
						// that costs more than is left is skipped like any route that cannot
						// take the request, so the outcome does not depend on which protocol's
						// route was ordered first.
						unpricedErr = clearerRefusal(unpricedErr, reserveErr)
						call.Skipped = append(call.Skipped, g.skippedChannelFor(c, reserveErr.Error()))
						continue
					}
					reservationErr, stop = reserveErr, true
					break
				}
			}
			// Static attempts share a ledger row once this request has a reservation.
			oneCall = oneCall || call.quotaHeld
			if call.quotaHeld && !keepingHold {
				keepingHold = true
				defer g.keepQuotaHold(call.RequestID, defaultHoldRenewal)()
			}
			if !foldedAttempted && g.Ledger != nil && g.Ledger.HasStore() && call.ledgerIntentID == "" {
				intentErr := g.beginIntent(ctx, call, meter.AttemptIntent{
					SessionKeyHash: task.hash, SessionSource: task.source,
					RequestID:      call.RequestID,
					UserID:         p.User,
					KeyID:          p.KeyID,
					KeyName:        p.KeyName,
					Client:         call.Client,
					PrincipalKind:  p.LedgerKind(),
					Capability:     call.Capability,
					Plugin:         c.m.ID,
					ChannelID:      c.connectionID,
					DeploymentID:   c.deploymentID,
					RequestedModel: asked,
					SlotRevision:   call.slotRevision,
					UpstreamModel:  c.upstream,
					Protocol:       c.m.Upstream.Protocol,
					QuotaExempt:    call.quotaExempt,
					CreatedAt:      call.Started,
				})
				if intentErr != nil && (selfhost || call.quotaExempt || call.quotaHeld || call.slotRevision != 0) {
					releaseBulkhead()
					ClearRestoreMap(&restoreMap)
					finishAttempt(0, nil, attemptHeaders{}, true)
					if g.rejectSlotConflict(ctx, call, intentErr, w, fail) {
						return
					}
					if !call.quotaHeld && len(call.Attempts) == 0 {
						if call.quotaExempt {
							// Let hooks and traces see the refusal; nothing went upstream.
							call.Status, call.Err = "denied", errLedgerUnavailable.Error()
							g.Bus.Emit(ctx, hooks.MeterRecord, call)
						}
						refuse(errLedgerUnavailable)
						return
					}
					// Release any hold; the finish path below records attempts that already went out.
					g.releaseModelReservation(ctx, call)
					reservationErr, stop = errLedgerUnavailable, true
					break
				}
			}
			if call.quotaHeld && ctx.Err() != nil {
				releaseBulkhead()
				ClearRestoreMap(&restoreMap)
				g.releaseModelReservation(ctx, call)
				finishAttempt(0, nil, attemptHeaders{}, true)
				reservationErr, stop = ctx.Err(), true
				break
			}
			// The wait for a slot and the reservation take time, in which the
			// route or the approval of its subscription may have ended.
			sender, refused := g.modelPrincipal(r, c.id, asked)
			if refused == nil {
				if managed {
					refused = g.checkRoute(sender, &c, asked)
				} else {
					refused = g.staticSpending(r.Context(), asked)
				}
			}
			if refused != nil {
				releaseBulkhead()
				ClearRestoreMap(&restoreMap)
				finishAttempt(0, nil, attemptHeaders{}, true)
				preflightErr = refused
				call.Skipped = append(call.Skipped, g.skippedChannelFor(c, refused.Error()))
				if !accessLost(refused) {
					continue // another route may take the request
				}
				call.accessDenied = errors.Is(refused, access.ErrNotEntitled)
				if len(call.Attempts) == 0 {
					g.releaseModelReservation(ctx, call)
				}
				if a == nil || targetStart > 0 {
					reservationErr = refused
				}
				stop = true
				break
			}
			call.Principal = sender
			needs := q.slotNeeds(call.slotRevision, pin, pp, r.Header.Get(RequireZDRHeader) != "")
			if len(call.Attempts) == 0 && call.slotRevision != 0 {
				g.slots.observe(call, needs, q.stream, string(q.api))
			}
			if call.quotaHeld && !call.quotaExempt && searchPlan.injectCap > 0 {
				qAttempt = qAttempt.withInjectedSearchCap(c, searchPlan)
			}
			g.RecordTrafficAdmission(string(trafficClass), "admitted")
			a = newAttempt(w)
			var delivered *model.StreamOutputCounter
			if qAttempt.stream {
				delivered = model.NewStreamOutputCounter(string(qAttempt.api))
				a.w = countedStream{ResponseWriter: w, output: delivered}
			}
			a.hideProviders = !showProviders
			a.guardResult = guardRes
			a.restoreMap = restoreMap
			a.Header().Set("X-Tollarch-Request-Id", call.RequestID)
			if c.revision != 0 {
				a.successHeader = [2]string{sessionPinHeader, g.issueSessionPin(p, strings.TrimPrefix(c.id, "managed/"), c.historyTarget())}
			}
			providerID := c.memberProviderID()
			setSupplierResponseHeaders(a.Header(), showProviders, providerID, tried)
			attemptCtx, exchange := model.ObserveExchange(r.Context(), false)
			var headers attemptHeaders
			if c.revision != 0 && c.deploymentID != "" {
				rs := g.router()
				clock := rs.attemptClock()
				exchange.OnRateLimits(func(h http.Header) {
					headers.arrival = replyArrival{order: rs.replyOrder.Add(1), at: clock()}
					if len(h) > 0 {
						g.observeHeadroom(c, h, headers.arrival)
					}
				})
			}
			exchange.CompareWith(q.body, c.upstream, asked, c.effectiveModel())
			var u pricing.Usage
			func() {
				defer releaseBulkhead()
				defer func() {
					_ = a.closeRestore()
					if rec := recover(); rec != nil {
						finishAttempt(http.StatusInternalServerError, model.ErrAcceptanceUnknown, attemptHeaders{Header: a.Header()}, false)
						panic(rec)
					}
				}()
				var target http.ResponseWriter = a
				var projector *model.ResponseModelWriter
				if !c.exposeUpstreamModel(showProviders) && asked != "" && !qAttempt.translates(modelAPI(c.m.Upstream.Protocol)) {
					projector = model.NewResponseModelWriter(a, string(qAttempt.api), asked, qAttempt.stream)
					target = projector
				}
				u, status, err = qAttempt.send(r.WithContext(attemptCtx), c, target, selfhost || managed)
				if projector != nil {
					if closeErr := projector.Close(); err == nil && closeErr != nil {
						err = closeErr
					}
				}
				if closeErr := a.closeRestore(); err == nil && closeErr != nil {
					err = closeErr
				}
			}()
			failureClass := provider.FailureNone
			if err != nil && !errors.Is(err, model.ErrAcceptanceUnknown) {
				failureClass = classifyAttemptFailure(c.providerID, status, err)
				err = withFailureClass(err, failureClass)
			}
			clientCanceled := ctx.Err() != nil && !errors.Is(err, model.ErrStreamIdleTimeout)
			headers.Header = a.Header()
			if status >= 400 {
				headers.Header = exchange.RateLimitHeaders(headers.Get("Retry-After"))
			}
			finishAttempt(status, err, headers, clientCanceled)
			result, sendErr := "ok", err
			if err != nil {
				result = "error"
				switch {
				case managed && status >= 500 && !errors.Is(err, model.ErrAcceptanceUnknown) && confirmedNotAccepted(c.providerID, status, err):
					// The provider documents this exact answer as "not taken on".
					err = withFailureClass(rejectedByProvider{err}, failureClass)
				case errors.Is(err, model.ErrAcceptanceUnknown) || (managed && status >= 500):
					// An intermediary's server error is no receipt of non-execution.
					err, result, failureClass = model.ErrAcceptanceUnknown, "unknown", provider.FailureNone
				}
			}
			finishedAt := g.router().nowTime()
			terms := qAttempt.searchTerms(c)
			count, reported := exchange.Searches()
			effective := rates.at(finishedAt)
			priced, estimated := u, false
			if delivered != nil && err != nil && a.status >= 200 && a.status < 300 && !terms.requested && count == 0 && !errors.Is(err, model.ErrAcceptanceUnknown) && exchange.CanEstimateStreamUsage(u) {
				priced, estimated = qAttempt.interruptedUsage(u, delivered.Tokens())
			}
			dims, microPtr, currency, priceSource, costPending, tierApplied := priceAttemptWithTier(c, effective, priced)
			if estimated && (costPending || microPtr == nil) {
				dims, microPtr, currency, priceSource, costPending, tierApplied = priceAttemptWithTier(c, effective, u)
				estimated = false
			}
			call.costEstimated = estimated
			if count > 0 || reported || len(u) > 0 || !noChargeAttempt(status, err) {
				dims, microPtr = terms.settleReceipt(dims, microPtr, currency, count, reported)
			}
			funding := c.funding
			if funding != nil && funding.Mode == "subscription_quota" {
				funding.RouteReason = string(affinityTraceReason(routingReason))
				if routingReason == affinity.ReasonStickyHit && batch[0].planRoute.account != c.planRoute.account {
					funding.RouteReason = "released_preflight"
				}
			}
			if rates.reference != nil && err == nil && status >= 200 && status < 300 && !costPending && !terms.requested && count == 0 {
				ref := rates.reference.At(finishedAt)
				funding = referenceFunding(funding, &ref, u)
			}
			dims, microPtr, currency = g.settleCurrency(ctx, call, dims, microPtr, currency)
			callMicrodollars, callCurrency, callPriceSource, callCostPending = microPtr, currency, priceSource, costPending
			call.contextTierApplied = tierApplied
			if err == nil && status >= 200 && status < 300 {
				g.observeAffinityAttempt(aff, strings.TrimPrefix(c.id, "managed/"), routingReason, c, qAttempt.translates(modelAPI(c.m.Upstream.Protocol)), u, g.router().nowTime())
			}
			egress := c.m.ProxyProfile
			if egress == "" {
				egress = "system"
			}
			egressFailure := ""
			if errors.Is(err, model.ErrProxyNotReached) {
				egressFailure = "proxy_unreachable"
			}
			supplierID, supplierName := destination.recordedSupplier(c)
			call.otelSupplierID = &destination.SupplierID
			read, reported := u["cache_read_tokens"]
			g.addAttempt(call, meter.Attempt{SlotNeeds: needs, Funding: funding, AccountName: c.accountName, SupplierID: supplierID, SupplierName: supplierName, Egress: egress, EgressName: c.egressName, EgressFailure: egressFailure, FirstByteMS: a.firstByteMS, ID: newID(), Plugin: c.m.ID, UpstreamModel: c.upstream,
				ContextThresholdTokens: rates.managed.ContextThresholdTokens, CacheReadZero: reported && read == 0,
				ConnectionID: c.connectionID, DeploymentID: c.deploymentID, Revision: c.revision,
				Protocol: c.m.Upstream.Protocol, Stream: streamFlag(q.stream), QuotaExempt: call.quotaExempt, FailureClass: string(failureClass), HTTPStatus: status, Status: result,
				ClientProtocol: string(q.api), Converted: qAttempt.translates(modelAPI(c.m.Upstream.Protocol)), LatencyMS: time.Since(a.started).Milliseconds(), Dims: dims, Warnings: combineAttemptWarnings(a.Header(), guardRes)}, exchange, sendErr, clientCanceled)
			// Only the model we reached could have searched. A backup that
			// searches by itself cannot have acted on an earlier refusal.
			replay := allowFallback && c.maySwitchAccount() && (!searchModel(c.upstream) || errors.Is(err, model.ErrProviderNotReached))
			tryNextFormat := formatRefused(replay, managed, a.committed, a.firstByteMS != nil, u, status, err, ctx.Err())
			tryNext := tryNextFormat || mayFailoverAttempt(replay, managed, true, a.committed, a.firstByteMS != nil, u, status, err, ctx.Err())
			if err != nil && !tryNext && otherAccount(offered, call.Attempts) {
				call.Attempts[len(call.Attempts)-1].NotSwitched = notSwitched(replay, a.committed || a.firstByteMS != nil, len(u), err, ctx.Err())
			}
			call.Dims = append(call.Dims, dims...)
			if c.slotRevision != 0 {
				call.Capability = "model:" + c.id
			}
			call.Plugin, call.UpstreamModel = c.m.ID, c.upstream
			if !oneCall {
				finalErr := dispatchLedgerError(selfhost, status, err)
				g.settleCallAttempt(ctx, call.Principal, call, status, callMicrodollars, callCurrency, callPriceSource, callCostPending, clientCanceled && !errors.Is(err, model.ErrStreamIdleTimeout), finalErr)
				var rteAudit *model.ResponsesTranslationError
				if errors.As(finalErr, &rteAudit) {
					finalErr = sanitizedResponsesTranslationAuditErr(rteAudit)
				}
				g.finish(ctx, call, nil, "", nil, finalErr)
			}
			if err != nil {
				advice.consider(adviseAfterAttempt(generates, status, err, u), model.RetryAfter(a.Header()))
			}
			if tryNextFormat {
				refusedFormats = append(refusedFormats, c.m.Upstream.Protocol)
			} else if !tryNext {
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
	if a == nil && reservationErr == nil {
		if bulkheadRejectErr != nil {
			g.RecordTrafficAdmission(string(trafficClass), "bulkhead_rejected")
			retrySec := 1
			var satErr *BulkheadSaturatedError
			if errors.As(bulkheadRejectErr, &satErr) && satErr.RetryAfter > 0 {
				retrySec = max(1, int((satErr.RetryAfter+time.Second-1)/time.Second))
			}
			w.Header().Set("Retry-After", strconv.Itoa(retrySec))
			if call != nil {
				w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
				call.Status, call.Err = "denied", "principal_rate_limited"
				g.releaseModelReservation(ctx, call)
				g.settleCallAttempt(ctx, call.Principal, call, http.StatusTooManyRequests, nil, "", "", true, ctx.Err() != nil, bulkheadRejectErr)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
			}
			writeActionableError(w, http.StatusTooManyRequests, "principal_rate_limited", "rate_limit_error", q.api == messagesAPI, bulkheadRejectErr)
			return
		}
		if batchThrottleRetrySec > 0 && lastSkip == nil {
			g.RecordTrafficAdmission(string(trafficClass), "batch_throttled")
			w.Header().Set("Retry-After", strconv.Itoa(batchThrottleRetrySec))
			if call != nil {
				w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
				call.Status, call.Err = "denied", "batch_throttled"
				g.releaseModelReservation(ctx, call)
				g.settleCallAttempt(ctx, call.Principal, call, http.StatusTooManyRequests, nil, "", "", true, ctx.Err() != nil, category.ErrNoVendor)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
			}
			writeActionableError(w, http.StatusTooManyRequests, "batch_throttled", "rate_limit_error", q.api == messagesAPI, nil)
			return
		}
	}
	if a == nil && reservationErr == nil && lastSkip == nil && unpricedErr != nil {
		// Every remaining route was unpriced under the member's spend limit.
		reservationErr = unpricedErr
		var over *clipOverLimit
		if errors.As(unpricedErr, &over) && len(call.Attempts) == 0 {
			// A route that rests was not asked. Waiting for one that is cheap enough helps.
			for _, c := range cands {
				skip := g.router().checkSkip(g, c)
				if skip != nil && skip.rests() && (lastSkip == nil || skip.retryAfterSec < lastSkip.retryAfterSec) && g.couldReserve(ctx, q, c, call) {
					lastSkip, reservationErr = skip, nil
				}
			}
		}
	}
	if reservationErr != nil && len(call.Attempts) == 0 {
		// A canceled or rejected request with an open intent needs a local
		// settlement. A refusal before any reservation keeps its absent amount.
		if call.ledgerIntentID != "" {
			call.microdollars, call.priceSource = new(int64), priceNoEgress
		}
		call.deny(reservationErr)
		g.settleCallAttempt(ctx, call.Principal, call, 0, nil, "", "", true, ctx.Err() != nil, reservationErr)
		g.recordDenial(ctx, call)
		if resting != nil && refusesOneModel(reservationErr) && g.couldReserve(ctx, restingRequest, restingRoute, call) {
			// A fixed name went on to its next model, which refused. The first
			// one can take the request as soon as it is back.
			setRetryAdvice(w.Header(), retryLater)
			w.Header().Set("Retry-After", strconv.Itoa(resting.retryAfterSec))
		}
		refuse(reservationErr)
		return
	}
	if a == nil {
		// A route refused right before sending leaves a hold and an intent.
		// Record the same local zero for a skipped or changed route.
		call.microdollars, call.priceSource = new(int64), priceNoEgress
		g.releaseModelReservation(ctx, call)
		if preflightErr != nil {
			g.settleCallAttempt(ctx, call.Principal, call, 0, nil, "", "", true, ctx.Err() != nil, preflightErr)
		}
		// Nothing left the gateway. Keep the reason and request ID without
		// attributing an upstream attempt or usage to a skipped channel.
		if lastSkip != nil {
			skipErr := fmt.Sprintf("%v: %s", category.ErrNoVendor, lastSkip.reason)
			switch {
			case lastSkip.httpStatus == http.StatusUnauthorized || lastSkip.httpStatus == http.StatusForbidden:
				skipErr = "credential_error"
			case lastSkip.state == HealthCooldown || lastSkip.state == HealthHalfOpen || isCooldownSkipReason(lastSkip.reason):
				skipErr = "route_cooling_down"
			}
			call.Status, call.Err = "error", skipErr
			if lastSkip.httpStatus == http.StatusUnauthorized || lastSkip.httpStatus == http.StatusForbidden || lastSkip.httpStatus == http.StatusNotFound {
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				writeMappedUpstreamError(w, lastSkip.httpStatus, call.RequestID, q.api == messagesAPI)
				return
			}
			if lastSkip.retryAfterSec > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(lastSkip.retryAfterSec))
			}
			g.Bus.Emit(ctx, hooks.MeterRecord, call)
			fail(w, allSkippedError(asked, lastSkip))
			return
		}
		call.Status, call.Err = "error", preflightErr.Error()
		if accessLost(preflightErr) {
			call.accessDenied = errors.Is(preflightErr, access.ErrNotEntitled)
			call.Status = "denied"
		}
		g.Bus.Emit(ctx, hooks.MeterRecord, call)
		fail(w, preflightErr)
		return
	}
	if oneCall {
		finalErr := dispatchLedgerError(selfhost || managed, status, err)
		clientCanceled := ctx.Err() != nil && !errors.Is(err, model.ErrStreamIdleTimeout)
		if reservationErr != nil {
			call.rememberRefusal(reservationErr)
			finalErr = reservationErr
		}
		g.settleCallAttempt(ctx, call.Principal, call, status, callMicrodollars, callCurrency, callPriceSource, callCostPending, clientCanceled, finalErr)
		if len(call.Dims) == 0 && noChargeAttempt(status, err) {
			g.releaseModelReservation(ctx, call)
		}
		g.finish(ctx, call, nil, "", nil, finalErr)
	}
	if a.committed {
		return
	}
	if reservationErr == nil {
		advice.write(w.Header())
	}
	if errors.Is(reservationErr, model.ErrRequestTranslation) {
		advice.refused(w.Header(), reservationErr)
		writeActionableError(w, http.StatusBadRequest, "unsupported_request_format", "invalid_request_error", q.api == messagesAPI, reservationErr)
		return
	}
	var rte *model.ResponsesTranslationError
	if q.api == responsesAPI && errors.As(err, &rte) {
		copyAttemptResponseHeaders(w.Header(), a.Header(), false)
		w.Header().Set("Content-Type", "application/json")
		status := rte.StatusCode
		if status == 0 {
			status = http.StatusBadRequest
		}
		w.WriteHeader(status)
		_, _ = w.Write(rte.ToResponsesErrorBody())
		return
	}
	copyAttemptResponseHeaders(w.Header(), a.Header(), showProviders)
	if reservationErr != nil {
		refuse(reservationErr)
		return
	}
	if errors.Is(err, model.ErrInvalidDecisionOutput) {
		writeActionableError(w, http.StatusBadGateway, "invalid_decision_output", "upstream_error", false, err)
		return
	}
	if errors.Is(err, model.ErrAcceptanceUnknown) {
		writeOutcomeUnknown(w, status, q.api == messagesAPI)
		return
	}
	if failureClassOf(err) == provider.FailureContextTooLong && len(call.Dims) == 0 {
		writeContextTooLongError(w, q.api, call.RequestID)
		return
	}
	if _, _, mapped := upstreamErrorMapping(status); mapped {
		writeMappedUpstreamError(w, status, call.RequestID, q.api == messagesAPI)
		return
	}
	if a.status != 0 {
		a.release()
		return
	}
	if errors.Is(err, model.ErrThinkingToolHistory) {
		writeJSON(w, http.StatusBadGateway, map[string]any{"error": map[string]string{"type": "incompatible_tool_history", "code": "incompatible_tool_history", "message": err.Error()}})
	} else if failureClassOf(err) == provider.FailureContentRefused && status < 400 {
		writeModelFailure(w, http.StatusBadRequest, q.api == messagesAPI)
	} else {
		writeModelFailure(w, status, q.api == messagesAPI)
	}
}

// mayFailoverAttempt decides whether a failed attempt may go to the next candidate.
//
// A 5xx from a managed deployment is no receipt that the upstream did nothing, so
// it stays on its deployment to avoid running and billing one request twice. The
// exception is an answer listed in notAcceptedRegistry: the account's provider,
// the status and the error identity in the body all match an answer that the
// provider documents as overloaded or temporarily unavailable. Such an answer
// moves on in the text inference loop (Chat, Messages, Responses, Gemini
// generateContent) when nothing reached the client, no first byte arrived, no
// usage was reported and the client is still waiting. Unregistered providers,
// accounts without a provider, other error identities, 500 and 504 keep the old
// rule. Other callers (Gemini countTokens) pass textInference=false.
func mayFailoverAttempt(allowFallback, managed, textInference, committed, hasFirstByte bool, u pricing.Usage, status int, err, ctxErr error) bool {
	if !allowFallback || err == nil || committed || hasFirstByte || len(u) > 0 || ctxErr != nil {
		return false
	}
	if errors.Is(err, model.ErrAcceptanceUnknown) || errors.Is(err, model.ErrStreamIdleTimeout) || errors.Is(err, model.ErrRequestTranslation) || errors.Is(err, model.ErrInvalidDecisionOutput) {
		return false
	}
	var rte *model.ResponsesTranslationError
	if errors.As(err, &rte) {
		return false
	}
	if errors.Is(err, model.ErrProviderNotReached) {
		return true
	}
	switch failureClassOf(err) {
	case provider.FailureContextTooLong, provider.FailureContentRefused:
		return false
	case provider.FailureBalanceExhausted, provider.FailureKeyInvalid, provider.FailureModelNotFound, provider.FailureRegionRefused, provider.FailureRateLimited:
		return true
	case provider.FailureOverloaded:
		if status >= 500 {
			return !managed || (textInference && isRejectedByProvider(err))
		}
		return true
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusPaymentRequired:
		return true
	default:
		if !retryable(status) {
			return false
		}
		return !managed || (textInference && isRejectedByProvider(err))
	}
}

func upstreamErrorMapping(status int) (code, message string, ok bool) {
	switch status {
	case http.StatusUnauthorized:
		return "upstream_credential_rejected", "The model provider rejected the configured upstream credential.", true
	case http.StatusForbidden:
		return "upstream_forbidden", "The model provider refused access for the configured upstream account.", true
	case http.StatusNotFound:
		return "upstream_model_unavailable", "The requested model deployment is unavailable at the upstream provider.", true
	default:
		return "", "", false
	}
}

func writeMappedUpstreamError(w http.ResponseWriter, status int, requestID string, anthropic bool) bool {
	code, _, ok := upstreamErrorMapping(status)
	if !ok {
		return false
	}
	w.Header().Set("X-Tollarch-Request-Id", requestID)
	w.Header().Del("X-Request-Id")
	if w.Header().Get(retryHeader) != "true" {
		w.Header().Del("Retry-After")
	}
	writeActionableError(w, http.StatusBadGateway, code, code, anthropic, nil)
	return true
}

// hiddenProviderFieldError 隐藏模式下任何顶层 provider 字段都按同一规则拒绝，各入口共用。
func hiddenProviderFieldError(show bool, body map[string]any) error {
	if show {
		return nil
	}
	if _, present := body["provider"]; !present {
		return nil
	}
	return &provider.RoutingPolicyError{
		Code: "provider_routing_disabled", Field: "provider", Message: "provider routing preferences are not supported",
	}
}

// extractMemberRoutingPolicy 提取请求体中的 provider 路由偏好；隐藏模式下统一在出站前拒绝。
func extractMemberRoutingPolicy(show bool, body map[string]any) (ProviderPrefs, error) {
	if !show {
		err := hiddenProviderFieldError(false, body)
		delete(body, "provider")
		return ProviderPrefs{}, err
	}
	pp, _, err := provider.ExtractRoutingPolicy(body)
	return pp, err
}

// setSupplierResponseHeaders 按成员供应商可见开关写入或清理供应商路由响应头，不影响 X-Tollarch-Request-Id。
func setSupplierResponseHeaders(hdr http.Header, showProviders bool, providerID string, tried []string) {
	if !showProviders {
		hdr.Del("X-Tollarch-Provider")
		hdr.Del("X-Tollarch-Fallback-From")
		return
	}
	if providerID != "" {
		hdr.Set("X-Tollarch-Provider", providerID)
	}
	if len(tried) > 0 {
		hdr.Set("X-Tollarch-Fallback-From", strings.Join(tried, ","))
	}
}

// copyAttemptResponseHeaders 将尝试层诊断头复制到最终响应，隐藏模式下显式删除供应商头。
func copyAttemptResponseHeaders(dst, src http.Header, showProviders bool) {
	if dst == nil {
		return
	}
	if v := src.Get("X-Tollarch-Request-Id"); v != "" {
		dst.Set("X-Tollarch-Request-Id", v)
	}
	model.AddCompatWarnings(dst, src.Values(model.CompatWarningsHeader)...)
	supWarns := model.ExtractSupplierWarnings(src)
	if !showProviders && len(supWarns) > 0 {
		supWarns = neutralizeHiddenSupplierWarnings(supWarns)
	}
	model.AddSupplierWarnings(dst, supWarns...)
	if !showProviders {
		dst.Del("X-Tollarch-Provider")
		dst.Del("X-Tollarch-Fallback-From")
		return
	}
	for _, key := range []string{"X-Tollarch-Provider", "X-Tollarch-Fallback-From"} {
		if v := src.Get(key); v != "" {
			dst.Set(key, v)
		}
	}
}

func writeRoutingPolicyError(w http.ResponseWriter, api modelAPI, err error) {
	ensureRequestID(w)
	reqID := w.Header().Get("X-Tollarch-Request-Id")
	code := "invalid_request_error"
	param := ""
	var rpe *provider.RoutingPolicyError
	if errors.As(err, &rpe) && rpe.Code != "" {
		code = rpe.Code
	}
	var reqErr *provider.RequestError
	if errors.As(err, &reqErr) {
		if reqErr.Code != "" {
			code = reqErr.Code
		}
		param = reqErr.Param
	}
	errBody := map[string]any{
		"type":       "invalid_request_error",
		"code":       code,
		"message":    err.Error(),
		"request_id": reqID,
	}
	if param != "" && api != messagesAPI {
		errBody["param"] = param
	}
	response := map[string]any{"request_id": reqID, "error": errBody}
	if api == messagesAPI {
		response["type"] = "error"
	}
	setRetryAdvice(w.Header(), retryUseless)
	writeJSON(w, http.StatusBadRequest, response)
}

func dispatchLedgerError(redact bool, status int, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, model.ErrAcceptanceUnknown) || errors.Is(err, model.ErrThinkingToolHistory) {
		return err
	}
	if status == http.StatusUnauthorized || status == http.StatusForbidden || status == http.StatusNotFound {
		return errModelFailure
	}
	return modelFailureForLedger(redact, err)
}

func noChargeAttempt(status int, err error) bool {
	if err == nil || errors.Is(err, model.ErrAcceptanceUnknown) {
		return false
	}
	if errors.Is(err, model.ErrProviderNotReached) || isRejectedByProvider(err) {
		return true
	}
	if class := failureClassOf(err); class != provider.FailureNone && status < 500 {
		return true
	}
	switch status {
	case http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound,
		http.StatusBadRequest, http.StatusPaymentRequired, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	}
	return false
}

func (g *Gateway) releaseModelReservation(ctx context.Context, call *Call) {
	if !call.quotaHeld || g.quotaRepo() == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := quota.Release(ctx, g.quotaRepo(), call.RequestID); err != nil {
		slog.Error("quota release failed", "request_id", call.RequestID)
	}
}

func priceAttempt(c candidate, rates attemptRates, u pricing.Usage) ([]meter.Dim, *int64, string, string, bool) {
	dims, microPtr, cur, src, pending, _ := priceAttemptWithTier(c, rates, u)
	return dims, microPtr, cur, src, pending
}

func priceAttemptWithTier(_ candidate, rates attemptRates, u pricing.Usage) ([]meter.Dim, *int64, string, string, bool, int) {
	if len(u) == 0 {
		return nil, nil, "", string(pricing.SourceUnknown), true, 0
	}
	microPtr, dims, costPending, tierApplied := pricing.ComputeMicrodollarsWithTier(rates.managed, u)
	cur := ""
	if !costPending && microPtr != nil {
		cur = rates.currency
	}
	return dims, microPtr, cur, string(rates.managed.Source), costPending, tierApplied
}

func (g *Gateway) settleCallAttempt(ctx context.Context, p *access.Principal, call *Call, status int, microPtr *int64, currency, priceSource string, costPending, clientCanceled bool, finalErr error) {
	if call.ledgerIntentID == "" {
		return
	}
	if call.localRefusal() || (call.priceSource == priceNoEgress && len(call.Attempts) == 0) {
		microPtr, priceSource, costPending = new(int64), priceNoEgress, false
	}
	settleStatus := "ok"
	errCode := ""
	if finalErr != nil {
		errCode = finalErr.Error()
		// "aborted" without usage shortens the hold, so it means the client left.
		// A provider's 5xx or a shutdown leaves the outcome unknown.
		uncertain := costPending && len(call.Attempts) > 0 && (status >= 500 || !clientLeft(ctx))
		switch {
		case clientCanceled && !uncertain:
			settleStatus = "aborted"
		case clientCanceled, errors.Is(finalErr, model.ErrAcceptanceUnknown):
			settleStatus = "unknown"
		default:
			settleStatus = "error"
		}
	}
	var httpStatusPtr *int
	if status > 0 {
		s := status
		httpStatusPtr = &s
	}
	inTok, outTok, crTok, cwTok := meter.TokenCounts(call.Dims)
	settleCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	settlement := meter.AttemptSettlement{
		Refusal:            call.refusal,
		ID:                 call.ledgerIntentID,
		Status:             settleStatus,
		HTTPStatus:         httpStatusPtr,
		InputTokens:        inTok,
		OutputTokens:       outTok,
		CacheReadTokens:    crTok,
		CacheWriteTokens:   cwTok,
		Microdollars:       microPtr,
		Currency:           currency,
		PriceSource:        priceSource,
		CostPending:        costPending,
		CostEstimated:      call.costEstimated,
		ContextTierApplied: call.contextTierApplied,
		LatencyMS:          time.Since(call.Started).Milliseconds(),
		ErrorCode:          errCode,
		Dims:               call.Dims,
		Attempts:           call.Attempts,
		Skipped:            call.Skipped,
	}
	if p != nil {
		settlement.UserID = p.User
	}
	if microPtr != nil {
		settlement.NativeCurrency, settlement.NativeCostMicros, settlement.FXRateBps = call.native.currency, call.native.micros, call.native.bps
	}
	// 若存在实际出站尝试，将结算归属更新为最后一次实际应答或产生计价用量的候选；未出站则保留初始意图归属。
	if n := len(call.Attempts); n > 0 {
		last := call.Attempts[n-1]
		if call.slotRevision != 0 {
			settlement.Capability = call.Capability
		}
		settlement.Plugin = last.Plugin
		settlement.ChannelID = last.ConnectionID
		settlement.DeploymentID = last.DeploymentID
		settlement.UpstreamModel = last.UpstreamModel
		settlement.Protocol = last.Protocol
	}
	err := g.Ledger.SettleAttempt(settleCtx, settlement)
	if err != nil && !errors.Is(err, meter.ErrAttemptAlreadySettled) && settleCtx.Err() == nil {
		// 重试原行的本地事务，不重发上游请求。
		err = g.Ledger.SettleAttempt(settleCtx, settlement)
	}
	if err != nil && !errors.Is(err, meter.ErrAttemptAlreadySettled) {
		slog.Error("usage ledger settlement failed", "request_id", call.RequestID)
		return
	}
	if call.intent != nil && err == nil { // only with a sink; &settlement would move it to the heap for every call (TestSettlementWithoutMeterSinkStaysOffTheHeap)
		kept := meter.RecordedSettlement(*call.intent, settlement)
		call.settled = &kept
	}
	if settleStatus == "ok" && p != nil && g.Access != nil {
		if usdLim, ok := g.Access.Budgets(p)["USD"]; ok && usdLim >= 0 {
			limMicro := int64(math.Round(usdLim * 1_000_000))
			if eval, bErr := g.Ledger.CheckSoftBudget(settleCtx, meter.SpendScope{UserID: p.User}, &limMicro); bErr == nil && eval.AlertTriggered {
				g.RecordSoftBudgetAlert("user", string(eval.State), "USD")
			}
		}
	}
}

const (
	// guardrailNote starts every note of the guardrail. Older versions skip
	// all of them when they list what was changed for a provider.
	guardrailNote = "guardrail:"
	// guardrailUnchecked starts the note that names the kinds that were off.
	// It is not a result, which reads guardrail:<action>:<count>.
	guardrailUnchecked = guardrailNote + "unchecked:"
)

// combineAttemptWarnings also records what the guardrail did, including a check
// that matched nothing, so a record can tell that apart from no check at all.
func combineAttemptWarnings(hdr http.Header, guard guardrails.RedactResult) []string {
	sup := model.ExtractSupplierWarnings(hdr)
	compat := model.ExtractCompatWarnings(hdr)
	hasGuard := guard.Action != ""
	if len(sup) == 0 && len(compat) == 0 && !hasGuard {
		return nil
	}
	out := make([]string, 0, len(sup)+len(compat)+1)
	out = append(out, sup...)
	for _, cw := range compat {
		tok := "compat:" + cw
		if !slices.Contains(out, tok) {
			out = append(out, tok)
		}
	}
	if hasGuard {
		tok := guardrailNote + string(guard.Action) + ":" + strconv.Itoa(guard.RedactedCount)
		sep := ":"
		for _, category := range slices.Sorted(maps.Keys(guard.CategoryCounts)) {
			tok += sep + category + "=" + strconv.Itoa(guard.CategoryCounts[category])
			sep = ","
		}
		out = append(out, tok)
	}
	if len(guard.Unchecked) > 0 {
		out = append(out, guardrailUnchecked+strings.Join(guard.Unchecked, ","))
	}
	return out
}

func neutralizeHiddenSupplierWarnings(supWarns []string) []string {
	if len(supWarns) == 0 {
		return nil
	}
	neutral := make([]string, len(supWarns))
	for i, w := range supWarns {
		w = strings.ReplaceAll(w, "reasoning_split=true", "separated reasoning output")
		w = strings.ReplaceAll(w, "reasoning_split", "separated reasoning output")
		neutral[i] = w
	}
	return neutral
}
