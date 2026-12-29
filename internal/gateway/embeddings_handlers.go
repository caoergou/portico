package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/category"
	"github.com/caoergou/portico/internal/hooks"
	"github.com/caoergou/portico/internal/meter"
	"github.com/caoergou/portico/internal/model"
	"github.com/caoergou/portico/internal/pricing"
	"github.com/caoergou/portico/internal/provider"
	"github.com/caoergou/portico/internal/quota"
)

const (
	maxEmbeddingRerankResponseBytes = 16 << 20
	maxEmbeddingsBatchInputs        = 2048
	maxRerankDocuments              = 1000
)

// handleEmbeddings implements POST /v1/embeddings (OpenAI wire shape).
// It reuses candidate resolution, grants, routing prefs, failover, bound-origin
// egress transport (INV-06/INV-12/INV-17), error redaction (INV-11), and ledger metering.
func (g *Gateway) handleEmbeddings(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if isMaxBytesError(err) {
			writeActionableError(w, http.StatusRequestEntityTooLarge, "request_too_large", "invalid_request_error", false, nil)
			return
		}
		g.failBody(w, r, "model:", badRequestCause("Send a valid JSON object.", err), writeErr)
		return
	}
	body, err := decodeStrictJSONObject(raw)
	if err != nil {
		writeErr(w, badRequestHint("Send a valid JSON object."))
		return
	}

	asked, _ := body["model"].(string)
	asked = strings.TrimSpace(asked)
	if asked == "" {
		writeErr(w, badRequestHint("Specify a model name in the \"model\" field."))
		return
	}
	inputVal, ok := body["input"]
	if !ok || !validEmbeddingInput(inputVal) {
		writeErr(w, badRequestHint("Specify a non-empty string, array of strings, or token array in \"input\" (up to 2048 items)."))
		return
	}

	show := g.showProviders()
	if err := hiddenProviderFieldError(show, body); err != nil {
		writeRoutingPolicyError(w, chatAPI, err)
		return
	}
	pp, err := extractMemberRoutingPolicy(show, body)
	if err != nil {
		writeRoutingPolicyError(w, chatAPI, err)
		return
	}

	cands, _, r, ok := g.resolveModelCandidates(w, r, chatAPI, asked, pp, show, writeErr)
	if !ok {
		return
	}
	asked = recordedModelName(asked)

	outbound := make(map[string]any, len(body))
	outbound["input"] = inputVal
	for _, field := range []string{"dimensions", "encoding_format", "user"} {
		if v, exists := body[field]; exists {
			outbound[field] = v
		}
	}

	g.dispatchRetrievalRequest(w, r, asked, cands, pp, show, outbound, "/embeddings", parseEmbeddingsUsage, nil)
}

// handleRerank implements POST /v1/rerank (Cohere / Jina wire shape).
// Accepts model, query, documents, optional top_n, and optional return_documents.
func (g *Gateway) handleRerank(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		if isMaxBytesError(err) {
			writeActionableError(w, http.StatusRequestEntityTooLarge, "request_too_large", "invalid_request_error", false, nil)
			return
		}
		g.failBody(w, r, "model:", badRequestCause("Send a valid JSON object.", err), writeErr)
		return
	}
	body, err := decodeStrictJSONObject(raw)
	if err != nil {
		writeErr(w, badRequestHint("Send a valid JSON object."))
		return
	}

	asked, _ := body["model"].(string)
	asked = strings.TrimSpace(asked)
	if asked == "" {
		writeErr(w, badRequestHint("Specify a model name in the \"model\" field."))
		return
	}
	query, ok := body["query"].(string)
	if !ok || strings.TrimSpace(query) == "" {
		writeErr(w, badRequestHint("Specify a non-empty string in \"query\"."))
		return
	}
	docs, ok := body["documents"].([]any)
	if !ok || len(docs) == 0 || len(docs) > maxRerankDocuments || !validRerankDocuments(docs) {
		writeErr(w, badRequestHint("Specify a non-empty array of strings or objects in \"documents\" (up to 1000 items)."))
		return
	}

	outbound := map[string]any{
		"query":     query,
		"documents": docs,
	}
	if topNRaw, exists := body["top_n"]; exists && topNRaw != nil {
		topN, ok := parsePositiveJSONInt(topNRaw)
		if !ok {
			writeErr(w, badRequestHint("Specify \"top_n\" as a positive integer."))
			return
		}
		outbound["top_n"] = topN
	}
	var stripDocuments bool
	if retDocsRaw, exists := body["return_documents"]; exists && retDocsRaw != nil {
		retDocs, ok := retDocsRaw.(bool)
		if !ok {
			writeErr(w, badRequestHint("Specify \"return_documents\" as a boolean."))
			return
		}
		outbound["return_documents"] = retDocs
		stripDocuments = !retDocs
	}

	show := g.showProviders()
	if err := hiddenProviderFieldError(show, body); err != nil {
		writeRoutingPolicyError(w, chatAPI, err)
		return
	}
	pp, err := extractMemberRoutingPolicy(show, body)
	if err != nil {
		writeRoutingPolicyError(w, chatAPI, err)
		return
	}

	cands, _, r, ok := g.resolveModelCandidates(w, r, chatAPI, asked, pp, show, writeErr)
	if !ok {
		return
	}
	asked = recordedModelName(asked)

	var postProcess func([]byte) ([]byte, error)
	if stripDocuments {
		postProcess = stripRerankDocuments
	}
	g.dispatchRetrievalRequest(w, r, asked, cands, pp, show, outbound, "/rerank", parseRerankUsage, postProcess)
}

func (g *Gateway) dispatchRetrievalRequest(
	w http.ResponseWriter,
	r *http.Request,
	asked string,
	cands []candidate,
	pp ProviderPrefs,
	showProviders bool,
	outbound map[string]any,
	endpointPath string,
	extractUsage func([]byte) pricing.Usage,
	postProcess func([]byte) ([]byte, error),
) {
	ctx := r.Context()
	selfhost := g.Cfg.Profile == "selfhost"

	firstID := strings.TrimPrefix(cands[0].id, "model:")
	call, err := g.beginModel(w, r, firstID, asked, cands[0].slotRevision)
	if err != nil {
		writeErr(w, err)
		return
	}
	if cands[0].m != nil {
		call.Plugin = cands[0].m.ID
	}
	call.UpstreamModel = cands[0].upstream
	allowFallback := pp.FallbacksAllowed()
	if !allowFallback && len(cands) > 1 {
		cands = cands[:1]
	}

	var tried []string
	var lastStatus int
	var lastErr error
	var advice attemptRetry
	var keepingHold bool
	deny := func(err error) {
		call.deny(err)
		call.accessDenied = errors.Is(err, access.ErrNotEntitled)
		if call.ledgerIntentID != "" && len(call.Attempts) == 0 {
			call.microdollars, call.priceSource = new(int64), priceNoEgress
		}
		g.settleCallAttempt(ctx, call.Principal, call, lastStatus, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, err)
		g.releaseModelReservation(ctx, call)
		g.recordDenial(ctx, call)
		advice.refused(w.Header(), err)
		writeErr(w, err)
	}

	for i, c := range cands {
		if c.m == nil || strings.TrimSpace(c.m.Upstream.URL) == "" {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, "missing upstream url"))
			lastErr = category.ErrNoVendor
			continue
		}

		payload := make(map[string]any, len(outbound)+1)
		for k, v := range outbound {
			payload[k] = v
		}
		payload["model"] = c.upstream
		reqBytes, err := json.Marshal(payload)
		if err != nil {
			call.Status = "error"
			call.Err = err.Error()
			g.settleCallAttempt(ctx, call.Principal, call, 0, nil, "", string(pricing.SourceUnknown), true, false, err)
			g.Bus.Emit(ctx, hooks.MeterRecord, call)
			writeErr(w, badRequestHint("Could not encode upstream request."))
			return
		}

		targetURL := retrievalUpstreamURL(c.m.Upstream.URL, endpointPath)
		outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(reqBytes))
		if err != nil {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, err.Error()))
			lastErr = err
			continue
		}
		outReq.Header.Set("Content-Type", "application/json")
		outReq.Header.Set("Accept", "application/json")
		outReq.ContentLength = int64(len(reqBytes))
		if key := c.m.Secret("api_key"); key != "" {
			provider.SetAPIKey(outReq, key)
		}

		// Each fallback can have a different price, account or limit. Resolve
		// the price once and keep its snapshot through settlement.
		p, err := g.modelPrincipal(r, c.id, asked)
		if err != nil {
			deny(err)
			return
		}
		call.Principal = p
		destination := g.describeDestination(c.m.Upstream.URL, c.upstream)
		rates := g.resolveAttemptRates(c, destination.CatalogID)
		q := &modelRequest{body: payload, retrieval: true}
		err = g.reserveModelAttempt(ctx, q, c, call, rates, destination, noChargeAttempt(lastStatus, lastErr))
		if err != nil {
			if errors.Is(err, errMixedModelExemption) {
				call.Skipped = append(call.Skipped, g.skippedChannelFor(c, err.Error()))
				continue
			}
			if i+1 < len(cands) && (errors.Is(err, quota.ErrUnpriced) || errors.Is(err, quota.ErrMissingExchangeRate)) {
				call.Skipped = append(call.Skipped, g.skippedChannelFor(c, err.Error()))
				lastErr = err
				continue
			}
			deny(err)
			return
		}
		if call.quotaHeld && !keepingHold {
			keepingHold = true
			defer g.keepQuotaHold(call.RequestID, defaultHoldRenewal)()
		}

		// Begin durable ledger intent once on the first eligible candidate.
		if g.Ledger != nil && g.Ledger.HasStore() && call.ledgerIntentID == "" {
			task := taskFromContext(ctx)
			intentID, intentErr := g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{
				SessionKeyHash: task.hash,
				SessionSource:  task.source,
				RequestID:      call.RequestID,
				UserID:         p.User,
				KeyID:          p.KeyID,
				KeyName:        p.KeyName,
				Client:         call.Client,
				PrincipalKind:  p.LedgerKind(),
				Capability:     "model:" + strings.TrimPrefix(c.id, "model:"),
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
			if intentErr != nil && (selfhost || call.quotaHeld || call.quotaExempt || call.slotRevision != 0) {
				if g.rejectSlotConflict(ctx, call, intentErr, w, writeErr) {
					return
				}
				deny(errLedgerUnavailable)
				return
			}
			if intentErr == nil {
				call.ledgerIntentID = intentID
			}
		}

		// Intent creation and request encoding may wait. Revalidate at dispatch.
		if err := g.checkDeployment(r, &c, asked); err != nil {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, err.Error()))
			if accessLost(err) {
				deny(err)
				return
			}
			lastErr = err
			advice.consider(adviseAfterAttempt(computes, 0, err, nil), "")
			continue
		}
		providerID := c.memberProviderID()
		if providerID != "" {
			tried = append(tried, providerID)
		}
		attemptStart := time.Now()
		attempt := meter.Attempt{Funding: c.funding, AccountName: c.accountName,
			ID:            fmt.Sprintf("%s-%d", call.RequestID, i+1),
			ConnectionID:  c.connectionID,
			DeploymentID:  c.deploymentID,
			SupplierID:    c.providerID,
			Plugin:        c.m.ID,
			UpstreamModel: c.upstream,
			Protocol:      c.m.Upstream.Protocol,
			Revision:      c.revision,
			EgressName:    c.egressName,
			Stream:        streamFlag(false),
		}

		exchangeCtx, exchange := model.ObserveExchange(ctx, false)
		exchange.CompareWith(nil, c.upstream, asked, c.effectiveModel())
		outReq = outReq.WithContext(exchangeCtx)
		resp, doErr := model.DoChannelRequest(c.m, outReq)
		attempt.LatencyMS = time.Since(attemptStart).Milliseconds()
		if doErr != nil {
			advice.consider(adviseAfterAttempt(computes, 0, doErr, nil), "")
			if errors.Is(doErr, model.ErrAcceptanceUnknown) {
				attempt.Status = "unknown"
				g.addAttempt(call, attempt, exchange, nil, ctx.Err() != nil)
				call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
				call.Plugin = c.m.ID
				call.UpstreamModel = c.upstream
				call.Status = "unknown"
				call.Err = doErr.Error()
				g.settleCallAttempt(ctx, call.Principal, call, 0, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, model.ErrAcceptanceUnknown)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				advice.write(w.Header())
				writeActionableError(w, http.StatusBadGateway, "upstream_error", "upstream_error", false, nil)
				return
			}
			attempt.Status = "error"
			g.addAttempt(call, attempt, exchange, nil, ctx.Err() != nil)
			lastErr = doErr
			lastStatus = 0
			if i+1 < len(cands) && c.maySwitchAccount() && mayFailoverAttempt(allowFallback, c.revision != 0, false, false, false, nil, 0, doErr, ctx.Err()) {
				continue
			}
			break
		}

		attempt.HTTPStatus = resp.StatusCode
		respBytes, readErr := io.ReadAll(io.LimitReader(resp.Body, maxEmbeddingRerankResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil || len(respBytes) > maxEmbeddingRerankResponseBytes {
			// Upstream already accepted and sent headers; never replay (INV-02).
			attempt.Status = "unknown"
			g.addAttempt(call, attempt, exchange, nil, ctx.Err() != nil)
			call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
			call.Plugin = c.m.ID
			call.UpstreamModel = c.upstream
			call.Status = "unknown"
			if readErr == nil {
				readErr = errors.New("upstream response exceeded size limit")
			}
			call.Err = readErr.Error()
			g.settleCallAttempt(ctx, call.Principal, call, resp.StatusCode, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, model.ErrAcceptanceUnknown)
			g.Bus.Emit(ctx, hooks.MeterRecord, call)
			advice.consider(adviseAfterAttempt(computes, resp.StatusCode, readErr, nil), "")
			advice.write(w.Header())
			writeActionableError(w, http.StatusBadGateway, "upstream_error", "upstream_error", false, nil)
			return
		}

		usage := extractUsage(respBytes)
		dims, microPtr, cur, priceSource, costPending := priceRetrievalAttempt(c, rates.at(g.router().nowTime()), usage)
		dims, microPtr, cur = g.settleCurrency(ctx, call, dims, microPtr, cur)
		attempt.Dims = dims
		call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
		call.Plugin, call.UpstreamModel = c.m.ID, c.upstream
		call.Dims, call.microdollars, call.currency = dims, microPtr, cur
		call.priceSource, call.costPending = priceSource, costPending

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			lastStatus = resp.StatusCode
			lastErr = fmt.Errorf("upstream status %d", resp.StatusCode)
			attempt.Status = "error"
			if len(usage) == 0 && uncertainRetrievalUsage(respBytes) {
				lastErr = model.ErrAcceptanceUnknown
				attempt.Status = "unknown"
			}
			g.addAttempt(call, attempt, exchange, nil, ctx.Err() != nil)
			advice.consider(adviseAfterAttempt(computes, resp.StatusCode, lastErr, usage), refusedRetryAfter(resp))
			// A hold only covers one attempt. Do not replace it after a
			// server error that leaves this attempt's charge uncertain.
			if i+1 < len(cands) && c.maySwitchAccount() && mayFailoverAttempt(allowFallback, c.revision != 0 || call.quotaHeld, false, false, false, usage, resp.StatusCode, lastErr, ctx.Err()) {
				continue
			}
			call.Status, call.Err = attempt.Status, lastErr.Error()
			g.settleCallAttempt(ctx, call.Principal, call, lastStatus, microPtr, cur, priceSource, costPending, ctx.Err() != nil, lastErr)
			if len(usage) == 0 && noChargeAttempt(lastStatus, lastErr) {
				g.releaseModelReservation(ctx, call)
			}
			g.Bus.Emit(ctx, hooks.MeterRecord, call)
			advice.write(w.Header())
			if !writeMappedUpstreamError(w, lastStatus, call.RequestID, false) {
				if lastStatus == http.StatusTooManyRequests {
					writeActionableError(w, http.StatusTooManyRequests, "rate_limited", "rate_limited", false, nil)
					return
				}
				writeActionableError(w, http.StatusBadGateway, "upstream_error", "upstream_error", false, nil)
			}
			return
		}

		outBytes := respBytes
		if postProcess != nil {
			processed, procErr := postProcess(respBytes)
			if procErr != nil {
				attempt.Status = "error"
				g.addAttempt(call, attempt, exchange, nil, ctx.Err() != nil)
				call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
				call.Plugin = c.m.ID
				call.UpstreamModel = c.upstream
				call.Status = "error"
				call.Err = procErr.Error()
				g.settleCallAttempt(ctx, call.Principal, call, http.StatusBadGateway, microPtr, cur, priceSource, costPending, false, procErr)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				setRetryAdvice(w.Header(), adviseAfterAttempt(computes, resp.StatusCode, procErr, nil))
				writeActionableError(w, http.StatusBadGateway, "upstream_error", "upstream_error", false, nil)
				return
			}
			outBytes = processed
		}

		if !c.exposeUpstreamModel(showProviders) {
			outBytes = model.ProjectResponseJSON(outBytes, string(chatAPI), asked)
		}

		attempt.Status = "ok"
		g.addAttempt(call, attempt, exchange, nil, ctx.Err() != nil)
		call.Status = "ok"

		g.settleCallAttempt(ctx, call.Principal, call, resp.StatusCode, microPtr, cur, priceSource, costPending, false, nil)
		g.Bus.Emit(ctx, hooks.MeterRecord, call)

		setSupplierResponseHeaders(w.Header(), showProviders, providerID, tried)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(outBytes)
		return
	}

	if lastErr == nil {
		lastErr = category.ErrNoVendor
	}
	clientCanceled := ctx.Err() != nil
	call.Status = "error"
	if clientCanceled {
		call.Status = "aborted"
	} else if errors.Is(lastErr, model.ErrAcceptanceUnknown) {
		call.Status = "unknown"
	}
	call.Err = lastErr.Error()
	if len(call.Attempts) == 0 {
		call.microdollars, call.priceSource = new(int64), priceNoEgress
	}
	if len(call.Attempts) == 0 || noChargeAttempt(lastStatus, lastErr) {
		g.releaseModelReservation(ctx, call)
	}
	g.settleCallAttempt(ctx, call.Principal, call, lastStatus, nil, "", string(pricing.SourceUnknown), true, clientCanceled, lastErr)
	g.Bus.Emit(ctx, hooks.MeterRecord, call)
	advice.write(w.Header())
	if lastStatus > 0 && writeMappedUpstreamError(w, lastStatus, call.RequestID, false) {
		return
	}
	writeActionableError(w, http.StatusBadGateway, "upstream_error", "upstream_error", false, nil)
}

// Embeddings and rerank have no generated output. Count the encoded input
// just as for chat. A reranker may pair the query with every document, even
// when the caller only wants the top result.
func retrievalAttemptBound(body map[string]any, c candidate, rates attemptRates) (int64, error) {
	input, err := quota.Input(body)
	if err != nil {
		return 0, err
	}
	if docs, ok := body["documents"].([]any); ok {
		query, ok := body["query"].(string)
		if !ok || len(docs) == 0 {
			return 0, quota.ErrNoBound
		}
		// Both the body and the batch have hard limits at admission. Count
		// the extra copies arithmetically rather than expanding the request.
		input += int64(len(docs)-1) * int64(len(query))
	}
	return rates.bound(c, input, 0, 1)
}

// An error with a malformed receipt or unfamiliar units is not proof that
// nothing was billed. Do not replay it or free the outstanding hold.
func uncertainRetrievalUsage(raw []byte) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var reply struct {
		Usage json.RawMessage `json:"usage"`
		Meta  struct {
			Tokens json.RawMessage `json:"tokens"`
			Billed json.RawMessage `json:"billed_units"`
		} `json:"meta"`
	}
	return json.Unmarshal(raw, &reply) != nil || reply.Usage != nil || reply.Meta.Tokens != nil || reply.Meta.Billed != nil
}

func hasVersionedAPISuffix(base string) bool {
	for _, v := range []string{"/v1", "/v2", "/v3", "/v4", "/v1beta", "/v1beta/openai"} {
		if strings.HasSuffix(base, v) {
			return true
		}
	}
	return false
}

func retrievalUpstreamURL(baseURL, endpointPath string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/embeddings", "/rerank"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	base = strings.TrimRight(base, "/")
	if !hasVersionedAPISuffix(base) {
		base += "/v1"
	}
	return base + endpointPath
}

func priceRetrievalAttempt(c candidate, rates attemptRates, usage pricing.Usage) ([]meter.Dim, *int64, string, string, bool) {
	if len(usage) == 0 {
		return nil, nil, "", string(pricing.SourceUnknown), true
	}
	evalUsage := make(pricing.Usage, len(usage)+1)
	for k, v := range usage {
		evalUsage[k] = v
	}
	_, hadOutput := usage["output_tokens"]
	_, hasInput := usage["input_tokens"]
	if hasInput && !hadOutput {
		evalUsage["output_tokens"] = 0
	}
	rawDims, microPtr, cur, priceSource, costPending := priceAttempt(c, rates, evalUsage)
	dims := make([]meter.Dim, 0, len(rawDims)+len(usage))
	seenDims := make(map[string]bool, len(rawDims))
	for _, d := range rawDims {
		if d.Dim == "output_tokens" && !hadOutput {
			continue
		}
		seenDims[d.Dim] = true
		dims = append(dims, d)
	}
	for k, v := range usage {
		if !seenDims[k] {
			dims = append(dims, meter.Dim{
				Dim:         k,
				Quantity:    v,
				PriceStatus: "unknown",
			})
			// Never present partial token cost as total settled cost when an additional
			// billed dimension (e.g. search_units) has no known rate (INV-03).
			microPtr = nil
			cur = ""
			priceSource = string(pricing.SourceUnknown)
			costPending = true
		}
	}
	return dims, microPtr, cur, priceSource, costPending
}

func isMaxBytesError(err error) bool {
	var mbe *http.MaxBytesError
	return errors.As(err, &mbe)
}

func validEmbeddingInput(v any) bool {
	switch x := v.(type) {
	case string:
		return x != ""
	case []any:
		if len(x) == 0 || len(x) > maxEmbeddingsBatchInputs {
			return false
		}
		allStrings := true
		allNums := true
		allNumSlices := true
		for _, item := range x {
			switch t := item.(type) {
			case string:
				allNums, allNumSlices = false, false
			case json.Number, float64, int, int64:
				allStrings, allNumSlices = false, false
			case []any:
				allStrings, allNums = false, false
				if len(t) == 0 {
					allNumSlices = false
				}
				for _, sub := range t {
					switch sub.(type) {
					case json.Number, float64, int, int64:
					default:
						allNumSlices = false
					}
				}
			default:
				return false
			}
		}
		return allStrings || allNums || allNumSlices
	default:
		return false
	}
}

func validRerankDocuments(docs []any) bool {
	for _, item := range docs {
		switch item.(type) {
		case string, map[string]any:
		default:
			return false
		}
	}
	return true
}

func parsePositiveJSONInt(v any) (int, bool) {
	switch x := v.(type) {
	case json.Number:
		i, err := strconv.Atoi(x.String())
		return i, err == nil && i > 0
	case float64:
		i := int(x)
		return i, math.Trunc(x) == x && i > 0
	case int:
		return x, x > 0
	default:
		return 0, false
	}
}

func validRetrievalCount(n *float64) bool {
	return n != nil && *n >= 0 && *n <= 1<<53-1 && math.Trunc(*n) == *n
}

func parseEmbeddingsUsage(raw []byte) pricing.Usage {
	var resp struct {
		Usage *struct {
			PromptTokens *float64 `json:"prompt_tokens"`
			TotalTokens  *float64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil || resp.Usage == nil {
		return nil
	}
	if validRetrievalCount(resp.Usage.PromptTokens) {
		return pricing.Usage{"input_tokens": *resp.Usage.PromptTokens}
	}
	if validRetrievalCount(resp.Usage.TotalTokens) {
		return pricing.Usage{"input_tokens": *resp.Usage.TotalTokens}
	}
	return nil
}

func parseRerankUsage(raw []byte) pricing.Usage {
	var resp struct {
		Usage *struct {
			InputTokens  *float64 `json:"input_tokens"`
			PromptTokens *float64 `json:"prompt_tokens"`
			TotalTokens  *float64 `json:"total_tokens"`
		} `json:"usage"`
		Meta *struct {
			Tokens *struct {
				InputTokens *float64 `json:"input_tokens"`
			} `json:"tokens"`
			BilledUnits *struct {
				SearchUnits *float64 `json:"search_units"`
			} `json:"billed_units"`
		} `json:"meta"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil
	}
	u := pricing.Usage{}
	hasInput := false
	if resp.Usage != nil {
		switch {
		case validRetrievalCount(resp.Usage.InputTokens):
			u["input_tokens"] = *resp.Usage.InputTokens
			hasInput = true
		case validRetrievalCount(resp.Usage.PromptTokens):
			u["input_tokens"] = *resp.Usage.PromptTokens
			hasInput = true
		case validRetrievalCount(resp.Usage.TotalTokens):
			u["input_tokens"] = *resp.Usage.TotalTokens
			hasInput = true
		}
	}
	if resp.Meta != nil {
		if !hasInput && resp.Meta.Tokens != nil && validRetrievalCount(resp.Meta.Tokens.InputTokens) {
			u["input_tokens"] = *resp.Meta.Tokens.InputTokens
		}
		if resp.Meta.BilledUnits != nil && validRetrievalCount(resp.Meta.BilledUnits.SearchUnits) {
			u["search_units"] = *resp.Meta.BilledUnits.SearchUnits
		}
	}
	if len(u) == 0 {
		return nil
	}
	return u
}

func stripRerankDocuments(raw []byte) ([]byte, error) {
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	if results, ok := obj["results"].([]any); ok {
		for _, item := range results {
			if m, ok := item.(map[string]any); ok {
				delete(m, "document")
			}
		}
	}
	return json.Marshal(obj)
}
