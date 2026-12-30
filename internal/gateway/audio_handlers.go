package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/category"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

const (
	// maxAudioSpeechBytes bounds JSON payloads sent to POST /v1/audio/speech.
	maxAudioSpeechBytes int64 = 1 << 20
	// maxAudioTranscriptionRespBytes bounds buffered JSON/text responses from
	// transcription and translation endpoints so duration extraction cannot OOM.
	maxAudioTranscriptionRespBytes int64 = 16 << 20
	// maxAudioMultipartParts and maxAudioFormFieldBytes bound non-file multipart
	// fields so malformed multipart requests cannot exhaust memory or CPU.
	maxAudioMultipartParts       = 32
	maxAudioFormFieldBytes int64 = 64 << 10

	audioEndpointTranscriptions = "/audio/transcriptions"
	audioEndpointTranslations   = "/audio/translations"
	audioEndpointSpeech         = "/audio/speech"
)

// maxAudioUploadBytes bounds multipart audio uploads (matching OpenAI's 25 MiB limit)
// before any upstream egress occurs. Overridable in tests.
var maxAudioUploadBytes int64 = 25 << 20

// handleAudioTranscriptions implements POST /v1/audio/transcriptions (OpenAI multipart shape).
func (g *Gateway) handleAudioTranscriptions(w http.ResponseWriter, r *http.Request) {
	g.handleAudioMultipart(w, r, audioEndpointTranscriptions)
}

// handleAudioTranslations implements POST /v1/audio/translations (OpenAI multipart shape).
func (g *Gateway) handleAudioTranslations(w http.ResponseWriter, r *http.Request) {
	g.handleAudioMultipart(w, r, audioEndpointTranslations)
}

type audioFormPart struct {
	name        string
	filename    string
	contentType string
	data        []byte
}

// Plain transcripts may themselves be valid JSON. Only project the protocol
// metadata of a structured transcription or translation.
func audioJSONResponse(parts []audioFormPart) bool {
	for _, p := range parts {
		if p.name == "response_format" {
			switch string(p.data) {
			case "text", "srt", "vtt":
				return false
			}
		}
	}
	return true
}

func (g *Gateway) handleAudioMultipart(w http.ResponseWriter, r *http.Request, endpointPath string) {
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		writeErr(w, badRequestHint("Send a multipart/form-data request with a boundary."))
		return
	}

	// Stream multipart directly over MaxBytesReader so oversized uploads abort
	// before egress without allocating a duplicate raw body buffer (INV-06 / #35).
	r.Body = http.MaxBytesReader(w, r.Body, maxAudioUploadBytes)
	parts, asked, hasFile, err := parseAudioMultipartStream(r.Body, params["boundary"])
	if err == nil {
		err = readToEnd(r.Body)
	}
	if err != nil {
		if isMaxBytesError(err) {
			writeActionableError(w, http.StatusRequestEntityTooLarge, "request_too_large", "invalid_request_error", false, nil)
			return
		}
		g.failBody(w, r, "model:", badRequestHint("Send a valid multipart/form-data audio payload."), writeErr)
		return
	}
	if asked == "" {
		writeErr(w, badRequestHint("Specify a model name in the \"model\" form field."))
		return
	}
	if !hasFile {
		writeErr(w, badRequestHint("Attach a non-empty audio file in the \"file\" form field."))
		return
	}

	show := g.showProviders()
	cands, _, r, ok := g.resolveModelCandidates(w, r, chatAPI, asked, ProviderPrefs{}, show, writeErr)
	if !ok {
		return
	}
	asked = recordedModelName(asked)

	ctx := r.Context()
	p := principalFrom(ctx)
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
	if bErr := g.checkBudget(ctx, p); bErr != nil {
		call.deny(bErr)
		g.recordDenial(ctx, call)
		writeErr(w, bErr)
		return
	}

	var (
		lastStatus int
		lastErr    error
		tried      []string
		advice     attemptRetry
	)
	for i, c := range cands {
		if c.m == nil || strings.TrimSpace(c.m.Upstream.URL) == "" {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, "no_base_url"))
			lastErr = category.ErrNoVendor
			continue
		}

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
			if intentErr != nil && (selfhost || call.slotRevision != 0) {
				if g.rejectSlotConflict(ctx, call, intentErr, w, writeErr) {
					return
				}
				call.Status = "denied"
				call.Err = errLedgerUnavailable.Error()
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				writeErr(w, errLedgerUnavailable)
				return
			}
			if intentErr == nil {
				call.ledgerIntentID = intentID
			}
		}

		bodyBuf, contentType, err := buildAudioMultipart(parts, c.upstream)
		if err != nil {
			lastErr = err
			break
		}

		targetURL := audioUpstreamURL(c.m.Upstream.URL, endpointPath)
		outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(bodyBuf))
		if err != nil {
			lastErr = err
			break
		}
		outReq.Header.Set("Content-Type", contentType)
		outReq.ContentLength = int64(len(bodyBuf))
		if key := c.m.Secret("api_key"); key != "" {
			provider.SetAPIKey(outReq, key)
		}

		// Intent creation and request encoding may wait. Revalidate at dispatch.
		if err := g.checkDeployment(r, &c, asked); err != nil {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, err.Error()))
			if accessLost(err) {
				call.accessDenied = errors.Is(err, access.ErrNotEntitled)
				call.Status = "denied"
				call.Err = err.Error()
				g.settleCallAttempt(ctx, p, call, lastStatus, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, err)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				advice.refused(w.Header(), err)
				writeErr(w, err)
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
		exchangeCtx, exchange := model.ObserveExchange(ctx, false)
		exchange.CompareWith(nil, c.upstream, asked, c.effectiveModel())
		outReq = outReq.WithContext(exchangeCtx)
		resp, reqErr := model.DoChannelRequest(c.m, outReq)
		latencyMS := time.Since(attemptStart).Milliseconds()

		at := meter.Attempt{Funding: c.funding, AccountName: c.accountName,
			ConnectionID:  c.connectionID,
			DeploymentID:  c.deploymentID,
			SupplierID:    c.providerID,
			ID:            fmt.Sprintf("%s-%d", call.RequestID, i+1),
			Plugin:        c.m.ID,
			UpstreamModel: c.upstream,
			Protocol:      c.m.Upstream.Protocol,
			Revision:      c.revision,
			EgressName:    c.egressName,
			LatencyMS:     latencyMS,
			Stream:        streamFlag(false),
		}

		if reqErr != nil {
			advice.consider(adviseAfterAttempt(computes, 0, reqErr, nil), "")
			if errors.Is(reqErr, model.ErrAcceptanceUnknown) {
				at.Status = "unknown"
				g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
				call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
				call.Plugin = c.m.ID
				call.UpstreamModel = c.upstream
				call.Status = "unknown"
				call.Err = reqErr.Error()
				g.settleCallAttempt(ctx, p, call, 0, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, model.ErrAcceptanceUnknown)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				writeAudioUpstreamError(w, 0, call.RequestID, advice)
				return
			}
			at.Status = "error"
			g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
			lastErr = reqErr
			lastStatus = 0
			if i+1 < len(cands) && c.maySwitchAccount() && mayFailoverAttempt(true, c.revision != 0, false, false, false, nil, 0, reqErr, ctx.Err()) {
				continue
			}
			break
		}

		at.HTTPStatus = resp.StatusCode
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxAudioTranscriptionRespBytes+1))
			_ = resp.Body.Close()
			if readErr != nil || int64(len(respBody)) > maxAudioTranscriptionRespBytes {
				at.Status = "unknown"
				g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
				call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
				call.Plugin = c.m.ID
				call.UpstreamModel = c.upstream
				call.Status = "unknown"
				if readErr == nil {
					readErr = errors.New("upstream audio response exceeded size limit")
				}
				call.Err = readErr.Error()
				advice.consider(adviseAfterAttempt(computes, resp.StatusCode, readErr, nil), "")
				g.settleCallAttempt(ctx, p, call, resp.StatusCode, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, model.ErrAcceptanceUnknown)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				writeAudioUpstreamError(w, http.StatusBadGateway, call.RequestID, advice)
				return
			}

			var usage pricing.Usage
			if dur, ok := extractAudioDurationSeconds(respBody); ok {
				usage = pricing.Usage{"audio_seconds": dur}
			}
			rates := g.resolveAttemptRates(c, g.describeDestination(c.m.Upstream.URL, c.upstream).CatalogID)
			dims, microPtr, cur, priceSrc, costPending := audioDims(c, rates, usage)
			dims, microPtr, cur = g.settleCurrency(ctx, call, dims, microPtr, cur)

			at.Status = "ok"
			at.Dims = dims
			g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
			call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
			call.Plugin = c.m.ID
			call.UpstreamModel = c.upstream
			call.Dims = dims
			call.microdollars = microPtr
			call.currency = cur
			call.priceSource = priceSrc
			call.costPending = costPending
			call.Status = "ok"

			g.settleCallAttempt(ctx, p, call, resp.StatusCode, microPtr, cur, priceSrc, costPending, false, nil)
			g.Bus.Emit(ctx, hooks.MeterRecord, call)

			setSupplierResponseHeaders(w.Header(), show, providerID, tried)
			ct := resp.Header.Get("Content-Type")
			if ct == "" {
				ct = "application/json"
			}
			if !c.exposeUpstreamModel(show) && audioJSONResponse(parts) {
				respBody = model.ProjectResponseJSON(respBody, string(chatAPI), asked)
			}
			w.Header().Set("Content-Type", ct)
			w.WriteHeader(resp.StatusCode)
			_, _ = w.Write(respBody)
			return
		}

		// Non-2xx upstream response: discard raw body (never log/echo upstream secrets).
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
		at.Status = "error"
		g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
		lastStatus = resp.StatusCode
		lastErr = fmt.Errorf("upstream returned status %d", resp.StatusCode)
		advice.consider(adviseAfterAttempt(computes, resp.StatusCode, lastErr, nil), refusedRetryAfter(resp))
		if i+1 < len(cands) && c.maySwitchAccount() && mayFailoverAttempt(true, c.revision != 0, false, false, false, nil, resp.StatusCode, lastErr, ctx.Err()) {
			continue
		}
		break
	}

	if lastErr == nil {
		lastErr = category.ErrNoVendor
	}
	clientCanceled := ctx.Err() != nil
	call.Status = "error"
	if clientCanceled {
		call.Status = "aborted"
	}
	call.Err = lastErr.Error()
	g.settleCallAttempt(ctx, p, call, lastStatus, nil, "", string(pricing.SourceUnknown), true, clientCanceled, lastErr)
	g.Bus.Emit(ctx, hooks.MeterRecord, call)
	writeAudioUpstreamError(w, lastStatus, call.RequestID, advice)
}

// handleAudioSpeech implements POST /v1/audio/speech (OpenAI JSON shape with streaming audio output).
func (g *Gateway) handleAudioSpeech(w http.ResponseWriter, r *http.Request) {
	// Enforce request size limit strictly before egress (INV-06 / #35).
	r.Body = http.MaxBytesReader(w, r.Body, maxAudioSpeechBytes)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		if isMaxBytesError(err) {
			writeActionableError(w, http.StatusRequestEntityTooLarge, "request_too_large", "invalid_request_error", false, nil)
			return
		}
		g.failBody(w, r, "model:", badRequestHint("Send a valid JSON object."), writeErr)
		return
	}

	body, err := decodeStrictJSONObject(rawBody)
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
	inputText, ok := body["input"].(string)
	if !ok || inputText == "" {
		writeErr(w, badRequestHint("Specify non-empty text in \"input\"."))
		return
	}
	voice, _ := body["voice"].(string)
	if strings.TrimSpace(voice) == "" {
		writeErr(w, badRequestHint("Specify a voice identifier in \"voice\"."))
		return
	}
	inputChars := utf8.RuneCountInString(inputText)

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

	ctx := r.Context()
	p := principalFrom(ctx)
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
	if bErr := g.checkBudget(ctx, p); bErr != nil {
		call.deny(bErr)
		g.recordDenial(ctx, call)
		writeErr(w, bErr)
		return
	}

	allowFallback := pp.FallbacksAllowed()
	if !allowFallback && len(cands) > 1 {
		cands = cands[:1]
	}

	outbound := make(map[string]any, 6)
	outbound["input"] = inputText
	outbound["voice"] = voice
	for _, field := range []string{"response_format", "speed", "instructions"} {
		if v, exists := body[field]; exists {
			outbound[field] = v
		}
	}

	var (
		lastStatus int
		lastErr    error
		tried      []string
		advice     attemptRetry
	)
	for i, c := range cands {
		if c.m == nil || strings.TrimSpace(c.m.Upstream.URL) == "" {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, "no_base_url"))
			lastErr = category.ErrNoVendor
			continue
		}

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
			if intentErr != nil && (selfhost || call.slotRevision != 0) {
				if g.rejectSlotConflict(ctx, call, intentErr, w, writeErr) {
					return
				}
				call.Status = "denied"
				call.Err = errLedgerUnavailable.Error()
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				writeErr(w, errLedgerUnavailable)
				return
			}
			if intentErr == nil {
				call.ledgerIntentID = intentID
			}
		}

		outBody := make(map[string]any, len(outbound)+1)
		for k, v := range outbound {
			outBody[k] = v
		}
		outBody["model"] = c.upstream
		payload, err := json.Marshal(outBody)
		if err != nil {
			lastErr = err
			break
		}

		targetURL := audioUpstreamURL(c.m.Upstream.URL, audioEndpointSpeech)
		outReq, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			break
		}
		outReq.Header.Set("Content-Type", "application/json")
		outReq.ContentLength = int64(len(payload))
		if key := c.m.Secret("api_key"); key != "" {
			provider.SetAPIKey(outReq, key)
		}

		// Intent creation and request encoding may wait. Revalidate at dispatch.
		if err := g.checkDeployment(r, &c, asked); err != nil {
			call.Skipped = append(call.Skipped, g.skippedChannelFor(c, err.Error()))
			if accessLost(err) {
				call.accessDenied = errors.Is(err, access.ErrNotEntitled)
				call.Status = "denied"
				call.Err = err.Error()
				g.settleCallAttempt(ctx, p, call, lastStatus, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, err)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				advice.refused(w.Header(), err)
				writeErr(w, err)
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
		exchangeCtx, exchange := model.ObserveExchange(ctx, false)
		exchange.CompareWith(nil, c.upstream, asked, c.effectiveModel())
		outReq = outReq.WithContext(exchangeCtx)
		resp, reqErr := model.DoChannelRequest(c.m, outReq)
		latencyMS := time.Since(attemptStart).Milliseconds()

		at := meter.Attempt{Funding: c.funding, AccountName: c.accountName,
			ConnectionID:  c.connectionID,
			DeploymentID:  c.deploymentID,
			SupplierID:    c.providerID,
			ID:            fmt.Sprintf("%s-%d", call.RequestID, i+1),
			Plugin:        c.m.ID,
			UpstreamModel: c.upstream,
			Protocol:      c.m.Upstream.Protocol,
			Revision:      c.revision,
			EgressName:    c.egressName,
			LatencyMS:     latencyMS,
			Stream:        streamFlag(false),
		}

		if reqErr != nil {
			advice.consider(adviseAfterAttempt(computes, 0, reqErr, nil), "")
			if errors.Is(reqErr, model.ErrAcceptanceUnknown) {
				at.Status = "unknown"
				g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
				call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
				call.Plugin = c.m.ID
				call.UpstreamModel = c.upstream
				call.Status = "unknown"
				call.Err = reqErr.Error()
				g.settleCallAttempt(ctx, p, call, 0, nil, "", string(pricing.SourceUnknown), true, ctx.Err() != nil, model.ErrAcceptanceUnknown)
				g.Bus.Emit(ctx, hooks.MeterRecord, call)
				writeAudioUpstreamError(w, 0, call.RequestID, advice)
				return
			}
			at.Status = "error"
			g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
			lastErr = reqErr
			lastStatus = 0
			if i+1 < len(cands) && c.maySwitchAccount() && mayFailoverAttempt(allowFallback, c.revision != 0, false, false, false, nil, 0, reqErr, ctx.Err()) {
				continue
			}
			break
		}

		at.HTTPStatus = resp.StatusCode
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			setSupplierResponseHeaders(w.Header(), show, providerID, tried)
			if ct := resp.Header.Get("Content-Type"); ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			if cl := resp.Header.Get("Content-Length"); cl != "" {
				w.Header().Set("Content-Length", cl)
			}
			if cc := resp.Header.Get("Cache-Control"); cc != "" {
				w.Header().Set("Cache-Control", cc)
			}
			w.WriteHeader(resp.StatusCode)

			streamErr := streamCopyWithFlush(w, resp.Body)
			_ = resp.Body.Close()

			usage := pricing.Usage{"characters": float64(inputChars)}
			rates := g.resolveAttemptRates(c, g.describeDestination(c.m.Upstream.URL, c.upstream).CatalogID)
			dims, microPtr, cur, priceSrc, costPending := audioDims(c, rates, usage)
			dims, microPtr, cur = g.settleCurrency(ctx, call, dims, microPtr, cur)

			var finalErr error
			if streamErr != nil {
				// Mid-stream interruption after 200 headers: outcome is ambiguous (INV-02).
				at.Status = "unknown"
				call.Status = "unknown"
				call.Err = streamErr.Error()
				finalErr = model.ErrAcceptanceUnknown
			} else {
				at.Status = "ok"
				call.Status = "ok"
			}
			at.Dims = dims
			g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
			call.Capability = "model:" + strings.TrimPrefix(c.id, "model:")
			call.Plugin = c.m.ID
			call.UpstreamModel = c.upstream
			call.Dims = dims
			call.microdollars = microPtr
			call.currency = cur
			call.priceSource = priceSrc
			call.costPending = costPending
			g.settleCallAttempt(ctx, p, call, resp.StatusCode, microPtr, cur, priceSrc, costPending, ctx.Err() != nil, finalErr)
			g.Bus.Emit(ctx, hooks.MeterRecord, call)
			return
		}

		// Non-2xx upstream response: discard raw body (never log/echo upstream secrets).
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		_ = resp.Body.Close()
		at.Status = "error"
		g.addAttempt(call, at, exchange, nil, ctx.Err() != nil)
		lastStatus = resp.StatusCode
		lastErr = fmt.Errorf("upstream returned status %d", resp.StatusCode)
		advice.consider(adviseAfterAttempt(computes, resp.StatusCode, lastErr, nil), refusedRetryAfter(resp))
		if i+1 < len(cands) && c.maySwitchAccount() && mayFailoverAttempt(allowFallback, c.revision != 0, false, false, false, nil, resp.StatusCode, lastErr, ctx.Err()) {
			continue
		}
		break
	}

	if lastErr == nil {
		lastErr = category.ErrNoVendor
	}
	clientCanceled := ctx.Err() != nil
	call.Status = "error"
	if clientCanceled {
		call.Status = "aborted"
	}
	call.Err = lastErr.Error()
	g.settleCallAttempt(ctx, p, call, lastStatus, nil, "", string(pricing.SourceUnknown), true, clientCanceled, lastErr)
	g.Bus.Emit(ctx, hooks.MeterRecord, call)
	writeAudioUpstreamError(w, lastStatus, call.RequestID, advice)
}

func parseAudioMultipartStream(body io.Reader, boundary string) (parts []audioFormPart, modelName string, hasFile bool, err error) {
	mr := multipart.NewReader(body, boundary)
	partCount := 0
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, "", false, err
		}
		partCount++
		if partCount > maxAudioMultipartParts {
			_ = part.Close()
			return nil, "", false, errors.New("too many multipart fields")
		}
		name := part.FormName()
		if name == "" {
			_ = part.Close()
			continue
		}
		filename := part.FileName()
		ct := part.Header.Get("Content-Type")
		var data []byte
		var readErr error
		if name == "file" || filename != "" {
			data, readErr = io.ReadAll(part)
		} else {
			data, readErr = io.ReadAll(io.LimitReader(part, maxAudioFormFieldBytes+1))
			if readErr == nil && int64(len(data)) > maxAudioFormFieldBytes {
				_ = part.Close()
				return nil, "", false, errors.New("multipart form field too large")
			}
		}
		_ = part.Close()
		if readErr != nil {
			return nil, "", false, readErr
		}
		if name == "model" {
			modelName = strings.TrimSpace(string(data))
		}
		if name == "file" && len(data) > 0 {
			hasFile = true
		}
		parts = append(parts, audioFormPart{
			name:        name,
			filename:    filename,
			contentType: ct,
			data:        data,
		})
	}
	return parts, modelName, hasFile, nil
}

func buildAudioMultipart(parts []audioFormPart, upstreamModel string) ([]byte, string, error) {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	wroteModel := false
	for _, p := range parts {
		if p.name == "model" {
			if err := mw.WriteField("model", upstreamModel); err != nil {
				return nil, "", err
			}
			wroteModel = true
			continue
		}
		if p.filename != "" {
			hdr := make(textproto.MIMEHeader)
			escName := strings.ReplaceAll(strings.ReplaceAll(p.name, "\\", "\\\\"), `"`, `\"`)
			escFile := strings.ReplaceAll(strings.ReplaceAll(p.filename, "\\", "\\\\"), `"`, `\"`)
			hdr.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escName, escFile))
			if p.contentType != "" {
				hdr.Set("Content-Type", p.contentType)
			} else {
				hdr.Set("Content-Type", "application/octet-stream")
			}
			pw, err := mw.CreatePart(hdr)
			if err != nil {
				return nil, "", err
			}
			if _, err := pw.Write(p.data); err != nil {
				return nil, "", err
			}
			continue
		}
		if err := mw.WriteField(p.name, string(p.data)); err != nil {
			return nil, "", err
		}
	}
	if !wroteModel {
		if err := mw.WriteField("model", upstreamModel); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func audioUpstreamURL(baseURL, endpointPath string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	for _, suffix := range []string{"/chat/completions", "/responses", "/messages", "/audio/transcriptions", "/audio/translations", "/audio/speech"} {
		if strings.HasSuffix(base, suffix) {
			base = strings.TrimSuffix(base, suffix)
			break
		}
	}
	base = strings.TrimRight(base, "/")
	if !strings.HasSuffix(base, "/v1") {
		base += "/v1"
	}
	return base + endpointPath
}

func extractAudioDurationSeconds(raw []byte) (float64, bool) {
	var payload struct {
		Duration *float64 `json:"duration"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Duration == nil {
		return 0, false
	}
	if *payload.Duration < 0 {
		return 0, false
	}
	return *payload.Duration, true
}

func audioDims(c candidate, rates attemptRates, u pricing.Usage) ([]meter.Dim, *int64, string, string, bool) {
	if len(u) == 0 {
		return nil, nil, "", string(pricing.SourceUnknown), true
	}
	if c.m != nil && (c.m.Kind != manifest.KindModel || len(c.m.Meter) > 0) {
		evalM := c.m
		if c.m.Kind == manifest.KindModel && len(c.m.Meter) > 0 {
			cp := *c.m
			cp.Kind = manifest.KindTool
			evalM = &cp
		}
		dims := pricing.Price(evalM, rates.catalog, c.upstream, u)
		if micros, cur, ok := dimsMicrosAndCurrency(dims); ok {
			return dims, &micros, cur, string(pricing.SourceRateCard), false
		}
		return dims, nil, "", string(pricing.SourceUnknown), true
	}
	keys := make([]string, 0, len(u))
	for k := range u {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	dims := make([]meter.Dim, 0, len(keys))
	for _, k := range keys {
		dims = append(dims, meter.Dim{
			Dim:         k,
			Quantity:    u[k],
			PriceStatus: "unknown",
		})
	}
	return dims, nil, "", string(pricing.SourceUnknown), true
}

func streamCopyWithFlush(dst http.ResponseWriter, src io.Reader) error {
	flusher, canFlush := dst.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return writeErr
			}
			if canFlush {
				flusher.Flush()
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}

func writeAudioUpstreamError(w http.ResponseWriter, status int, requestID string, advice attemptRetry) {
	advice.write(w.Header())
	if status > 0 && writeMappedUpstreamError(w, status, requestID, false) {
		return
	}
	w.Header().Set("X-Tollarch-Request-Id", requestID)
	w.Header().Del("X-Request-Id")

	outStatus := http.StatusBadGateway
	code := "upstream_error"
	switch status {
	case http.StatusTooManyRequests:
		outStatus = http.StatusTooManyRequests
		code = "rate_limited"
	case http.StatusBadRequest:
		outStatus = http.StatusBadRequest
		code = "invalid_request"
	}
	// Pass nil err so internal transport details never leak to external callers (INV-11).
	writeActionableError(w, outStatus, code, code, false, nil)
}
