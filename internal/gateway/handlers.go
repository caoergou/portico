package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func (g *Gateway) handleModels(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	data := []map[string]any{}
	for _, c := range g.memberCapabilities(r.Context(), p) {
		if c.Kind == "model" && c.Entitled && c.Available {
			data = append(data, map[string]any{"id": c.Name, "object": "model", "owned_by": c.Plugin})
		}
	}
	writeJSON(w, 200, map[string]any{"object": "list", "data": data})
}

// resolveAlias maps a bare model name to provider/model using model_aliases.
func (g *Gateway) resolveAlias(id string) string {
	if strings.Contains(id, "/") {
		return id
	}
	if t, ok := g.Cfg.ModelAliases[id]; ok {
		return t
	}
	best, target := -1, ""
	for pat, t := range g.Cfg.ModelAliases {
		if strings.HasSuffix(pat, "*") && strings.HasPrefix(id, strings.TrimSuffix(pat, "*")) && len(pat) > best {
			best, target = len(pat), t
		}
	}
	if target != "" {
		return target
	}
	return id
}

// findModel finds a model of the configuration file by its qualified name. The
// manifest is nil when there is none.
func (g *Gateway) findModel(id string) (*manifest.Manifest, string, error) {
	id = g.resolveAlias(id)
	provider, name, ok := model.Split(id)
	if !ok {
		return nil, "", nil
	}
	for _, m := range g.Plugins() {
		if m.Kind != manifest.KindModel || m.Provider() != provider {
			continue
		}
		for _, mid := range g.modelIDs(m) {
			if mid == id {
				if miss := m.MissingSecrets(); len(miss) > 0 {
					return nil, "", fmt.Errorf("%w: %s is not configured (set %v)", category.ErrNoVendor, m.ID, miss)
				}
				return m, name, nil
			}
		}
	}
	return nil, "", nil
}

func (g *Gateway) recordChannelRejection(w http.ResponseWriter, r *http.Request, err error) {
	var rejected *channelRejection
	if !errors.As(err, &rejected) {
		return
	}
	call := &Call{
		RequestID: newID(), Principal: principalFrom(r.Context()), Started: time.Now(),
		Capability: "model:managed/" + rejected.publicModel, RequestedModel: recordedModelName(rejected.requestedModel),
		slotRevision: rejected.slotRevision, managedRoute: g.MeterOut.HasSinks(),
		Client: recordedClient(r.Context()), Status: "error", Err: err.Error(),
	}
	// Channel selection rejected this request before the first attempt.
	// Missing evidence in historical rows cannot establish the same fact.
	call.microdollars, call.priceSource = new(int64), priceNoEgress
	if errors.Is(err, errGuardrailPolicyUnavailable) {
		g.RecordGuardrailAction("unknown", "policy_unavailable")
	}
	if errors.Is(err, access.ErrNotEntitled) {
		call.accessDenied = true
		call.Status = "denied"
	}
	// A deferred attribution failure must leave the routing refusal intact.
	ctx, _ := withDeferredBillingGroup(r.Context())
	g.Bus.Emit(ctx, hooks.MeterRecord, call)
	w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
}

// No supplier call or billable usage exists for a request rejected by an adapter.
func (g *Gateway) rejectModelTranslation(w http.ResponseWriter, r *http.Request, call *Call, err error, anthropic bool) {
	reason := model.ErrRequestTranslation
	recorded := reason
	code, status := "unsupported_request_format", http.StatusBadRequest
	if errors.Is(err, errChannelInput) {
		status, code, recorded = inputRefusal(err)
	} else if err != nil && err != reason {
		// Keep the specific cause in the request record; it describes the
		// caller's payload, never upstream credentials.
		if !errors.Is(err, reason) {
			recorded = fmt.Errorf("%w: %v", reason, err)
		} else if !strings.HasPrefix(err.Error(), reason.Error()) {
			recorded = fmt.Errorf("%w: %s", reason, err.Error())
		} else {
			recorded = err
		}
	}
	g.finish(r.Context(), call, nil, "", nil, recorded)
	w.Header().Set("X-Tollarch-Request-Id", call.RequestID)
	w.Header().Del("X-Tollarch-Provider")
	w.Header().Del("X-Tollarch-Fallback-From")
	if errors.Is(err, errSessionPinRequired) {
		code = "session_pin_required"
	}
	writeActionableError(w, status, code, "invalid_request_error", anthropic, err)
}

var errModelFailure = errors.New("The model provider could not complete the request.")

func modelFailureForLedger(selfhost bool, err error) error {
	if selfhost && err != nil {
		return errModelFailure
	}
	return err
}

func writeModelFailure(w http.ResponseWriter, status int, anthropic bool) {
	if status < 300 {
		status = http.StatusBadGateway
	}
	response := map[string]any{}
	kind := "upstream_error"
	if anthropic {
		response["type"] = "error"
		switch status {
		case http.StatusBadRequest:
			kind = "invalid_request_error"
		case http.StatusUnauthorized:
			kind = "authentication_error"
		case http.StatusPaymentRequired:
			kind = "billing_error"
		case http.StatusForbidden:
			kind = "permission_error"
		case http.StatusNotFound:
			kind = "not_found_error"
		case http.StatusTooManyRequests:
			kind = "rate_limit_error"
		case 529:
			kind = "overloaded_error"
		default:
			kind = "api_error"
		}
	}
	response["error"] = map[string]string{"type": kind, "code": "upstream_error", "message": errModelFailure.Error()}
	writeJSON(w, status, response)
}

// copyBody gives each attempt its own request map; Proxy rewrites fields.
func copyBody(b map[string]any) map[string]any {
	out := make(map[string]any, len(b))
	for k, v := range b {
		out[k] = v
	}
	return out
}

const (
	tokenCountSourceHeader = "X-Tollarch-Token-Count-Source"
	tokenCountWarningValue = `299 tollarch "token count is an estimate"`
)

func (g *Gateway) hasAnyEntitledModel(p *access.Principal) bool {
	if p == nil {
		return false
	}
	for _, m := range g.Plugins() {
		if m.Kind != manifest.KindModel {
			continue
		}
		for _, id := range g.modelIDs(m) {
			if g.entitledForModel(p, id, "") {
				return true
			}
		}
	}
	for _, c := range g.channels.snapshot() {
		if !c.Enabled {
			continue
		}
		if g.entitledForModel(p, "managed/"+c.PublicModel, "") {
			return true
		}
	}
	return false
}

// handleCountTokens forwards /v1/messages/count_tokens to an eligible native
// Anthropic upstream through Tollarch's credentialed egress choke point when one
// exists, and otherwise returns a deterministic content-based estimate clearly
// marked with response headers.
func (g *Gateway) handleCountTokens(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := decode(r, &body); err != nil {
		g.failBody(w, r, "", err, writeAnthropicErr)
		return
	}
	show := g.showProviders()
	// 隐藏模式下与其他模型入口一致，拒绝顶层 provider。
	if err := hiddenProviderFieldError(show, body); err != nil {
		writeRoutingPolicyError(w, messagesAPI, err)
		return
	}
	asked, _ := body["model"].(string)
	asked = strings.TrimSpace(asked)
	if asked == "" {
		if !g.hasAnyEntitledModel(principalFrom(r.Context())) {
			writeAnthropicErr(w, access.ErrNotEntitled)
			return
		}
		if err := g.checkCountTokensSecrets(r.Context(), "", body); err != nil {
			writeAnthropicErr(w, err)
			return
		}
		delete(body, "provider")
		writeCountTokensEstimate(w, newID(), body)
		return
	}
	pp, err := extractMemberRoutingPolicy(show, body)
	if err != nil {
		writeRoutingPolicyError(w, messagesAPI, err)
		return
	}
	r = g.withTask(r, body)
	r = r.WithContext(g.deferBillingGroup(r.Context(), principalFrom(r.Context())))
	pubHint, _, _ := g.resolveVisibleModelRef(asked, show)
	aff := g.extractRequestAffinity(principalFrom(r.Context()), strings.TrimPrefix(pubHint, "managed/"), r, body, recognizedClient(recordedClient(r.Context())))
	r = withAffinityContext(r, aff)
	cands, pin, r, ok := g.resolveModelCandidates(w, r, messagesAPI, asked, pp, show, writeAnthropicErr)
	if !ok {
		return
	}
	compPol, compErr := effectiveRequestCompliancePolicy(r)
	if compErr != nil {
		writeAnthropicErr(w, compErr)
		return
	}
	if compliancePolicyActive(compPol) {
		zdrCands, zdrErr := filterCompliantCandidates(cands, compPol)
		if zdrErr != nil || len(zdrCands) == 0 {
			if accessErr := g.recheckModelAccess(r, cands[0].id, asked); accessErr != nil {
				writeAnthropicErr(w, accessErr)
				return
			}
			writeAnthropicErr(w, errZDRPolicyBlocked)
			return
		}
		cands = zdrCands
	}
	first := cands[0]
	if err := g.recheckModelAccess(r, first.id, asked); err != nil {
		writeAnthropicErr(w, err)
		return
	}
	if !guardrailReadsMustSucceed(g.configRepo()) {
		if err := g.checkCountTokensSecrets(r.Context(), asked, body); err != nil {
			writeAnthropicErr(w, err)
			return
		}
	}
	q := modelRequest{api: messagesAPI, body: body, header: r.Header}
	if q.missingPlanPin(g, cands, asked, pin) {
		writeActionableError(w, http.StatusBadRequest, "session_pin_required", "invalid_request_error", true, errSessionPinRequired)
		return
	}
	var inputErr error
	eligible := cands[:0]
	for _, c := range cands {
		if err := c.checkInputs(body); err != nil {
			inputErr = tellingRefusal(inputErr, err)
			continue
		}
		eligible = append(eligible, c)
	}
	if len(eligible) == 0 {
		status, code, _ := inputRefusal(inputErr)
		writeActionableError(w, status, code, "invalid_request_error", true, inputErr)
		return
	}
	g.dispatchAnthropicCountTokens(w, r, asked, body, eligible, pp, show)
}

func (g *Gateway) dispatchAnthropicCountTokens(w http.ResponseWriter, r *http.Request, asked string, body map[string]any, cands []candidate, pp ProviderPrefs, showProviders bool) {
	ctx := r.Context()
	managed := cands[0].revision != 0
	reqID := newID()
	w.Header().Set("X-Tollarch-Request-Id", reqID)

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
	var attempted bool
	var hasEstimateFallback bool
	var lastStatus int
	var lastErr, preflightErr error
	var lastSkip *attemptSkip
	var advice countRetry
	stop := false

	for i := range batches {
		batch := batches[i]
		if len(tiers) > 0 {
			if attempted && g.recheckModelAccess(r, cands[0].id, asked) != nil {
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
			if c.m.Upstream.Protocol != string(messagesAPI) {
				hasEstimateFallback = true
				continue
			}
			p := principalFrom(ctx)
			qAttempt, restoreMap, _, guardBlocked := g.guardModelAttempt(ctx, p, &modelRequest{g: g, api: messagesAPI, asked: asked, body: body, countTokens: true}, c)
			if guardBlocked != nil {
				ClearRestoreMap(&restoreMap)
				advice.refused(w.Header(), guardBlocked)
				writeAnthropicErr(w, guardBlocked)
				return
			}
			// After the policy, as for every other model request.
			if skip := g.router().checkSkip(g, c); skip != nil {
				ClearRestoreMap(&restoreMap)
				lastSkip = skip
				continue
			}
			// Reading the current guardrail policy can wait for another replica.
			if err := g.checkDeployment(r, &c, asked); err != nil {
				ClearRestoreMap(&restoreMap)
				writeAnthropicErr(w, err)
				return
			}
			attempted = true
			providerID := c.memberProviderID()
			tok, usage, respHdr, status, err := model.ProxyAnthropicCountTokens(ctx, c.m, c.upstream, qAttempt.body, r.Header)
			ClearRestoreMap(&restoreMap)
			if errors.Is(err, model.ErrCountTokensUnsupported) {
				hasEstimateFallback = true
				if !c.maySwitchAccount() {
					stop = true // a local estimate needs no second account
					break
				}
				continue
			}
			if errors.Is(err, model.ErrCountTokensMissing) {
				advice.failed(c, status, err, usage, respHdr)
				hasEstimateFallback = true
				stop = true
				break
			}
			if err == nil && status == http.StatusOK {
				setSupplierResponseHeaders(w.Header(), showProviders, providerID, tried)
				if c.exposeUpstreamModel(showProviders) && respHdr != nil {
					if upReqID := respHdr.Get("Request-Id"); upReqID != "" && len(upReqID) <= 160 {
						w.Header().Set("X-Request-Id", upReqID)
					} else if upReqID := respHdr.Get("X-Request-Id"); upReqID != "" && len(upReqID) <= 160 {
						w.Header().Set("X-Request-Id", upReqID)
					}
				}
				w.Header().Set(tokenCountSourceHeader, "provider")
				writeJSON(w, http.StatusOK, map[string]any{"input_tokens": tok})
				return
			}
			lastStatus, lastErr = status, err
			if len(usage) > 0 || err != nil && status >= 200 && status < 300 {
				// An estimate must not hide a provider's receipt, nor that a
				// provider took the request on and gave a broken answer.
				hasEstimateFallback = false
			}
			if errors.Is(err, model.ErrAcceptanceUnknown) && status >= 300 {
				// An unreadable provider receipt cannot become a successful estimate.
				writeOutcomeUnknown(w, status, true)
				return
			}
			if err != nil && managed && status >= 500 {
				lastErr = model.ErrAcceptanceUnknown
			}
			if lastErr != nil {
				advice.failed(c, status, lastErr, usage, respHdr)
			}
			if !c.maySwitchAccount() || !mayFailoverAttempt(allowFallback, managed, false, false, false, usage, status, lastErr, ctx.Err()) {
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

	if hasEstimateFallback && !errors.Is(lastErr, model.ErrAcceptanceUnknown) && (lastErr == nil || allowFallback) {
		if guardrailReadsMustSucceed(g.configRepo()) {
			if err := g.checkCountTokensSecrets(ctx, asked, body); err != nil {
				advice.refused(w.Header(), err)
				writeAnthropicErr(w, err)
				return
			}
		}
		setSupplierResponseHeaders(w.Header(), showProviders, "", nil)
		if advice.advice == retryUnsafe {
			advice.write(w.Header())
		}
		writeCountTokensEstimate(w, reqID, body)
		return
	}
	if !attempted {
		if lastSkip != nil {
			if lastSkip.httpStatus == http.StatusUnauthorized || lastSkip.httpStatus == http.StatusForbidden || lastSkip.httpStatus == http.StatusNotFound {
				writeMappedUpstreamError(w, lastSkip.httpStatus, reqID, true)
				return
			}
			if lastSkip.retryAfterSec > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(lastSkip.retryAfterSec))
			}
			writeAnthropicErr(w, allSkippedError(asked, lastSkip))
			return
		}
		if preflightErr == nil {
			preflightErr = fmt.Errorf("%w: no available channel for model %q", category.ErrNoVendor, asked)
		}
		writeAnthropicErr(w, preflightErr)
		return
	}
	setSupplierResponseHeaders(w.Header(), showProviders, "", tried)
	advice.write(w.Header())
	if _, _, mapped := upstreamErrorMapping(lastStatus); mapped {
		writeMappedUpstreamError(w, lastStatus, reqID, true)
		return
	}
	writeModelFailure(w, lastStatus, true)
}

func writeCountTokensEstimate(w http.ResponseWriter, reqID string, body map[string]any) {
	if reqID != "" && w.Header().Get("X-Tollarch-Request-Id") == "" {
		w.Header().Set("X-Tollarch-Request-Id", reqID)
	}
	w.Header().Set(tokenCountSourceHeader, "estimate")
	w.Header().Set("Warning", tokenCountWarningValue)
	writeJSON(w, http.StatusOK, map[string]any{"input_tokens": estimateAnthropicInputTokens(body)})
}

func estimateAnthropicInputTokens(body map[string]any) int {
	total := 0
	if sys, ok := body["system"]; ok && sys != nil {
		total += 3 + estimateContentValueTokens(sys)
	}
	if msgs, ok := body["messages"].([]any); ok {
		for _, item := range msgs {
			m, isMap := item.(map[string]any)
			if !isMap {
				total += estimateContentValueTokens(item)
				continue
			}
			total += 4 + estimateContentValueTokens(m["content"])
		}
	}
	if tools, ok := body["tools"].([]any); ok && len(tools) > 0 {
		total += 340
		for _, tool := range tools {
			total += 12 + estimateContentValueTokens(tool)
		}
	}
	if tc, ok := body["tool_choice"]; ok && tc != nil {
		total += estimateContentValueTokens(tc)
	}
	if total < 1 {
		total = 1
	}
	return total
}

func estimateContentValueTokens(v any) int {
	switch x := v.(type) {
	case nil:
		return 0
	case string:
		return estimateTextTokens(x)
	case bool, float64, int, int64, json.Number:
		return 1
	case []any:
		sum := 0
		for _, item := range x {
			sum += estimateContentValueTokens(item)
		}
		return sum
	case map[string]any:
		kind, _ := x["type"].(string)
		switch kind {
		case "image":
			return 1600
		case "document":
			if src, ok := x["source"].(map[string]any); ok {
				if data, ok := src["data"].(string); ok && len(data) > 0 {
					return min(max(len(data)/3000, 256), 32000)
				}
			}
			return 512
		case "text":
			if txt, ok := x["text"].(string); ok {
				return estimateTextTokens(txt)
			}
		}
		sum := 0
		for k, val := range x {
			if k == "type" || k == "cache_control" {
				continue
			}
			sum += estimateTextTokens(k) + estimateContentValueTokens(val)
		}
		return sum
	default:
		b, _ := json.Marshal(x)
		return (len(b) + 3) / 4
	}
}

func estimateTextTokens(s string) int {
	if s == "" {
		return 0
	}
	asciiBytes := 0
	nonASCIIRunes := 0
	for i := 0; i < len(s); {
		r, width := utf8.DecodeRuneInString(s[i:])
		if width == 1 && r < utf8.RuneSelf {
			asciiBytes++
		} else {
			nonASCIIRunes++
		}
		i += width
	}
	tokens := (asciiBytes+3)/4 + nonASCIIRunes
	if tokens < 1 {
		return 1
	}
	return tokens
}

func (g *Gateway) handleSearch(w http.ResponseWriter, r *http.Request) {
	var req category.SearchRequest
	if err := decode(r, &req); err != nil {
		g.failBody(w, r, "tool:web-search", err, writeErr)
		return
	}
	resp, id, err := g.search(r.Context(), principalFrom(r.Context()), req, r)
	if id != "" {
		w.Header().Set("X-Tollarch-Request-Id", id)
	}
	if errors.Is(err, model.ErrAcceptanceUnknown) {
		writeOutcomeUnknown(w, http.StatusBadGateway, false)
		return
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	if !g.showProviders() {
		resp.Vendor = ""
	}
	writeJSON(w, 200, resp)
}

// A missing query is rejected before entitlement and quota checks. Keep the
// same input error even if the caller could not have made a valid search.
func (g *Gateway) rejectMissingSearchQuery(ctx context.Context, p *access.Principal) (category.SearchResponse, string, error) {
	err := badRequestHint("Query is required.")
	if p == nil {
		return category.SearchResponse{}, "", err
	}
	call := &Call{
		RequestID: newID(), Principal: p, Started: time.Now(), Client: recordedClient(ctx),
		Capability: access.WebSearch, Status: "error", Err: err.Error(),
		microdollars: new(int64), priceSource: priceNoEgress,
	}
	bindRecordedRequestID(ctx, call.RequestID)
	// MCP defers attribution. A failed read or ledger write must not hide the input error.
	ctx, _ = withDeferredBillingGroup(ctx)
	_ = g.recordDurableCall(ctx, call)
	return category.SearchResponse{}, call.RequestID, err
}

func (g *Gateway) search(ctx context.Context, p *access.Principal, req category.SearchRequest, r *http.Request) (category.SearchResponse, string, error) {
	if strings.TrimSpace(req.Query) == "" {
		return g.rejectMissingSearchQuery(ctx, p)
	}
	ctx, err := withMCPBillingGroup(ctx)
	if err != nil {
		return category.SearchResponse{}, "", err
	}
	call, err := g.begin(ctx, p, access.WebSearch)
	if err != nil {
		return category.SearchResponse{}, callID(call), searchFailure{err}
	}
	pause, err := g.taskPause(ctx, p)
	if pause != nil {
		err = pause
		call.sessionPaused = true
	}
	if err != nil {
		call.deny(err)
		g.recordDenial(ctx, call)
		return category.SearchResponse{}, call.RequestID, err
	}
	resp, err := g.dispatchSearch(ctx, call, req, r)
	if err != nil {
		err = searchFailure{err}
	}
	return resp, call.RequestID, err
}

func (g *Gateway) handleImages(w http.ResponseWriter, r *http.Request) {
	var req category.ImageRequest
	if err := decode(r, &req); err != nil {
		g.failBody(w, r, "tool:image-generation", err, writeErr)
		return
	}
	resp, id, err := g.generate(r.Context(), principalFrom(r.Context()), req)
	if id != "" {
		w.Header().Set("X-Tollarch-Request-Id", id)
	}
	if err != nil {
		writeErr(w, err)
		return
	}
	data := make([]map[string]string, len(resp.Images))
	for i, im := range resp.Images {
		data[i] = map[string]string{"url": im.URL}
	}
	out := map[string]any{"created": time.Now().Unix(), "data": data}
	if g.showProviders() {
		out["vendor"] = resp.Vendor
	}
	writeJSON(w, 200, out)
}

func (g *Gateway) generate(ctx context.Context, p *access.Principal, req category.ImageRequest) (category.ImageResponse, string, error) {
	if req.Prompt == "" {
		return category.ImageResponse{}, "", badRequestHint("Prompt is required.")
	}
	ctx, err := withMCPBillingGroup(ctx)
	if err != nil {
		return category.ImageResponse{}, "", err
	}
	call, err := g.begin(ctx, p, "tool:image-generation")
	if err != nil {
		return category.ImageResponse{}, callID(call), err
	}
	resp, at, err := g.Router.Generate(ctx, g.Plugins(), req)
	g.finish(ctx, call, at.Plugin, "", at.Usage, err)
	return resp, call.RequestID, err
}

// --- portal API ---

func (g *Gateway) handleMe(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	showProviders := g.showProviders() // 单次读取同时决定 show_providers 字段与能力列表
	caps := g.memberCapabilitiesFor(r.Context(), p, showProviders)
	for i, c := range caps {
		if c.Kind == "model" && !p.CanAdminister() && !c.Entitled {
			// Discovery needs the public identity and access request, not route metadata.
			caps[i] = Capability{ID: c.ID, Kind: c.Kind, Name: c.Name, Model: c.Model, Available: c.Available, DataLeavesRegion: c.DataLeavesRegion, Request: c.Request}
		}
	}
	budgets, budgetsErr := g.budgets(r.Context(), p)
	resp := map[string]any{
		"principal":      p,
		"can_administer": p.CanAdminister(),
		"public_url":     g.Cfg.PublicURL,
		"capabilities":   caps,
		"budgets":        budgets,
		"version":        Version,
		"show_providers": showProviders,
		// The console shows tools, MCP and skills only when this installation serves them.
		"capability_hub": g.ExperimentalCapabilityHubEnabled(),
	}
	if p.CanAdminister() {
		resp["guide_preference"] = guidePreference(p.User)
	}
	if budgetsErr != nil {
		resp["budgets"] = nil
		resp["budgets_unavailable"] = true
	}
	// Without it the console shows each amount in the currency it was settled in.
	if settings, err := g.currentQuotaSettings(r.Context()); err == nil {
		resp["currency"] = displayCurrency{Display: settings.DisplayCurrency, Rates: settings.ExchangeRates}
	}
	writeJSON(w, 200, resp)
}

// Member usage is an allowlist; provider and transport evidence belongs in admin audit.
type memberUsageRow struct {
	Time           time.Time          `json:"time"`
	RequestID      string             `json:"request_id"`
	User           string             `json:"user"`
	Key            string             `json:"key,omitempty"`
	KeyID          string             `json:"key_id,omitempty"`
	Client         string             `json:"client,omitempty"`
	Capability     string             `json:"capability"`
	RequestedModel string             `json:"requested_model,omitempty"`
	IsSlot         bool               `json:"is_slot,omitempty"`
	Status         string             `json:"status"`
	LatencyMS      int64              `json:"latency_ms"`
	Dims           []meter.Dim        `json:"dims,omitempty"`
	Cost           map[string]float64 `json:"cost,omitempty"`
	CostPending    bool               `json:"cost_pending,omitempty"`
	CostEstimated  bool               `json:"cost_estimated,omitempty"`
	// Charge says why the cost is not a known amount: not_billed, unpriced or
	// pending. It is empty when the cost is known.
	Charge string `json:"charge,omitempty"`
	// Reason names why a request did not succeed, when the member can act on it.
	Reason string `json:"reason,omitempty"`
	memberUsageFacts
}

// memberRefusalReason names a failure for the member. Records read here do not
// say whether a provider was called.
func memberRefusalReason(status, rowError string) string {
	return memberReason(status, rowError, false)
}

func memberReason(status, rowError string, sent bool) string {
	cause := failureCause(status, rowError, sent)
	return memberReasonFromCause(status, cause)
}

func memberReasonForRow(row meter.Row) string {
	reason := memberReasonFromCause(row.Status, rowCause(row))
	if reason == memberReasons[causeProvider] && strings.HasPrefix(row.Capability, "mcp:") {
		return memberReasons[causeToolSession] // another model is no help
	}
	// The provider answered that the request itself is not acceptable, so
	// sending it again unchanged does not help.
	if n := len(row.Attempts); reason == "provider_failed" && rowCause(row) == causeProvider && n > 0 {
		if providerRefusedRequest(row.Attempts[n-1].HTTPStatus) {
			return "request_refused"
		}
	}
	return reason
}

func memberReasonFromCause(status, cause string) string {
	// Only a refusal carries these two codes.
	if cause == causePaused || cause == causePrice {
		if status != "denied" {
			return ""
		}
		return map[string]string{causePaused: pauseCode, causePrice: "unpriced_model"}[cause]
	}
	return memberReasons[cause]
}

// memberKeyMonth answers "this key this month" on My usage with the figures
// and the UTC window the key list uses.
type memberKeyMonth struct {
	KeyID string    `json:"key_id"`
	From  time.Time `json:"from"`
	To    time.Time `json:"to"`
	keyMonth
	// Daily splits the month by UTC day up to today, counted the same way.
	Daily []dayTotal `json:"daily"`
}

func (g *Gateway) handleMyUsage(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	if hasMemberUsageQuery(r) {
		f, err := parseMemberUsageFilter(r, p.User)
		if err != nil {
			writeErr(w, err)
			return
		}
		page, err := g.queryMemberUsage(r.Context(), f)
		if err != nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		recent := make([]memberUsageRow, 0, len(page.rows))
		for _, row := range page.rows {
			recent = append(recent, memberUsageRowFromMeter(row))
		}
		out := map[string]any{
			"recent":  recent,
			"matched": page.matched,
			"summary": page.summary,
			"buckets": page.buckets,
			"choices": page.choices,
			// Overview, Members and the limits count this month from here.
			"month_start": g.spendMonthAt(r.Context(), g.router().nowTime()).From,
		}
		if len(page.slotNames) > 0 {
			out["slot_names"] = page.slotNames
		}
		if page.mostExpensive != nil {
			out["most_expensive"] = memberUsageRowFromMeter(*page.mostExpensive)
		}
		writeJSON(w, 200, out)
		return
	}
	// Mark the start of the read on the ledger clock. HTTP Date is rounded
	// to seconds and can be written long after the first request arrived.
	w.Header().Set("X-Tollarch-Usage-Started", time.Now().UTC().Format(time.RFC3339Nano))
	n, _ := strconv.Atoi(r.URL.Query().Get("n"))
	if n <= 0 || n > 500 {
		n = 50
	}
	// A key narrows the recent rows and adds its month in the gateway, so the
	// page never filters a capped list.
	key := r.URL.Query().Get("key")
	recentRows, err := g.Ledger.RecentForKey(p.User, key, n)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	totals, err := g.Ledger.MemberTotals(p.User)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	recent := make([]memberUsageRow, 0, len(recentRows))
	for _, row := range recentRows {
		recent = append(recent, memberUsageRowFromMeter(row))
	}
	out := map[string]any{
		"recent": recent,
		"totals": totals,
	}
	if key != "" {
		month, err := g.buildMemberKeyMonth(r.Context(), p.User, key)
		if err != nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		out["key_month"] = month
	}
	writeJSON(w, 200, out)
}

func (g *Gateway) buildMemberKeyMonth(ctx context.Context, user, key string) (memberKeyMonth, error) {
	now := g.router().nowTime().UTC()
	month := memberKeyMonth{KeyID: key, keyMonth: *newKeyMonth(), Daily: []dayTotal{}}
	month.From, month.To = keyMonthWindow(now)
	idx := map[string]int{}
	for d := month.From; !d.After(now); d = d.AddDate(0, 0, 1) {
		idx[d.Format("2006-01-02")] = len(month.Daily)
		month.Daily = append(month.Daily, dayTotal{Day: d.Format("2006-01-02"), CostSummary: meter.CostSummary{Cost: map[string]float64{}}})
	}
	months, err := g.keyMonthTotals(ctx, user, key, now, func(row meter.Row) {
		if i, ok := idx[row.Time.UTC().Format("2006-01-02")]; ok {
			cost, unpriced := memberCost(row)
			month.Daily[i].add(row.MemberCapability(), cost, row.Status != "ok")
			if unpriced {
				month.Daily[i].UnpricedRows++
			}
		}
	})
	if err != nil {
		return month, err
	}
	if m := months[key]; m != nil {
		month.keyMonth = *m
	}
	return month, nil
}

func (g *Gateway) handleSetVault(w http.ResponseWriter, r *http.Request) {
	p := principalFrom(r.Context())
	id := r.PathValue("plugin")
	m := g.plugin(id)
	if m == nil || m.Credential != "per_user_oauth" {
		writeErr(w, badRequestHint("Choose a resource that accepts personal credentials."))
		return
	}
	token := ""
	if r.Method == http.MethodPut {
		var body struct {
			Token string `json:"token"`
		}
		if err := decode(r, &body); err != nil {
			writeErr(w, err)
			return
		}
		token = body.Token
	}
	g.Access.SetVaultToken(id, p.User, token)
	g.toolCache.Delete(id + "|" + p.User)
	writeJSON(w, 200, map[string]any{"plugin": id, "connected": token != ""})
}

// --- admin API ---

func (g *Gateway) handleAdminPlugins(w http.ResponseWriter, _ *http.Request) {
	type row struct {
		*manifest.Manifest
		Missing []string `json:"missing_secrets,omitempty"`
		Secrets []string `json:"secret_env,omitempty"`
	}
	var out []row
	for _, m := range g.Plugins() {
		var envs []string
		for _, f := range m.SecretFields() {
			envs = append(envs, m.SecretEnv(f))
		}
		out = append(out, row{m, m.MissingSecrets(), envs})
	}
	writeJSON(w, 200, map[string]any{"plugins": out, "catalog": g.Catalog.Status()})
}

// usagePrincipalKind says whether a record is of a person or a service account. A
// record from before records had a kind is told by the form of the ID.
func usagePrincipalKind(kind *string, id string) string {
	if (kind == nil || *kind == "") && access.IsServiceAccountID(id) {
		return access.PrincipalKindService
	}
	return ownerKind(kind)
}

// ownerKind is the kind that decides who may see and pause a session. Pauses are
// stored with it, so a missing kind stays a person here, as in the database.
func ownerKind(kind *string) string {
	if kind == nil || *kind == "" {
		return "human"
	}
	return *kind
}

func (g *Gateway) handleAdminUsage(w http.ResponseWriter, r *http.Request) {
	type identity struct {
		kind, user, capability string
		byCapability           bool
	}
	type total struct {
		meter.Total
		Kind string `json:"principal_kind"`
		// TestCost is what provider tests are known to have cost, beside Cost.
		TestCost map[string]float64 `json:"test_cost,omitempty"`

		cost, tests meter.Amounts
	}
	grouped := map[identity]*total{}
	funding := fundingTotals{}
	f, err := parseFOCUSQuery(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	filter := meter.UsageFilter{Evidence: true, UserID: f.user, From: f.from, To: f.to, Capability: f.capability, Status: f.status, RequestID: f.requestID, BillingGroupID: f.billingGroupID, RunID: f.runID}
	// Retain only the most recent matching references. Never sample the
	// global tail first: a busy caller could hide the entire selection.
	var latest [100]meter.RowRef
	count := 0
	if err := g.Ledger.EachCostRef(r.Context(), filter, true, func(ref meter.RowRef, row meter.Row) {
		if !f.includes(row) || f.unallocated && derefString(row.BillingGroupID) != "" || f.excludeTests && meter.IsProbe(row.Capability) {
			return
		}
		latest[count%len(latest)] = ref
		count++
		row = subscriptionMeasures(row, f.subscription)
		funding.add(row, true)
		kind := usagePrincipalKind(row.PrincipalKind, row.User)
		for _, key := range []identity{{kind: kind, user: row.User}, {kind: kind, user: row.User, capability: row.Capability, byCapability: true}} {
			t := grouped[key]
			if t == nil {
				t = &total{Total: meter.Total{User: key.user, Capability: key.capability, Quantities: map[string]float64{}}, Kind: kind,
					cost: meter.Amounts{}, tests: meter.Amounts{}}
				grouped[key] = t
			}
			t.Calls++
			if cost := requestCost(row); key.byCapability || !meter.IsProbe(row.Capability) {
				// The name of a capability says that it is a test.
				t.cost.AddCost(cost.Cost)
				t.PendingCostRows += cost.PendingCostRows
				t.EstimatedRequests += cost.EstimatedRequests
			} else {
				t.tests.AddCost(cost.Cost)
			}
			for _, dim := range row.Dims {
				if dim.Counted() {
					t.Quantities[dim.Dim] += dim.Quantity
				}
			}
		}
	}); err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	members, memberCaps, services, serviceCaps := []total{}, []total{}, []total{}, []total{}
	for key, t := range grouped {
		t.Cost, t.TestCost = t.cost.Cost(), t.tests.Cost()
		switch {
		case key.kind == access.PrincipalKindService && key.byCapability:
			serviceCaps = append(serviceCaps, *t)
		case key.kind == access.PrincipalKindService:
			services = append(services, *t)
		case key.byCapability:
			memberCaps = append(memberCaps, *t)
		default:
			members = append(members, *t)
		}
	}
	for _, totals := range [][]total{members, memberCaps, services, serviceCaps} {
		sort.Slice(totals, func(i, j int) bool {
			a, b := totals[i], totals[j]
			if a.User != b.User {
				return a.User < b.User
			}
			if a.Capability != b.Capability {
				return a.Capability < b.Capability
			}
			return a.Kind < b.Kind
		})
	}
	refs := make([]meter.RowRef, 0, min(count, len(latest)))
	for i := count - 1; i >= max(0, count-len(latest)); i-- {
		refs = append(refs, latest[i%len(latest)])
	}
	recent, err := g.Ledger.Rows(r.Context(), refs)
	for i, row := range recent {
		recent[i] = subscriptionMeasures(row, f.subscription)
	}
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, 200, map[string]any{
		"by_user_funding": funding.list(), "by_user": members, "by_user_capability": memberCaps,
		"by_service_account": services, "by_service_account_capability": serviceCaps,
		"recent": recent,
	})
}

func (g *Gateway) handleAdminHooks(w http.ResponseWriter, _ *http.Request) {
	type ev struct {
		Event     string   `json:"event"`
		Mode      string   `json:"mode"`
		Listeners []string `json:"listeners"`
	}
	reg := g.Bus.Registered()
	var out []ev
	for name, mode := range hooksModes() {
		out = append(out, ev{name, mode, reg[name]})
	}
	writeJSON(w, 200, out)
}

func hooksModes() map[string]string {
	out := map[string]string{}
	for k, v := range hooks.Modes {
		out[k] = v.String()
	}
	return out
}
