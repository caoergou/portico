package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/caoergou/tollarch/internal/access"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/provider"
)

// ModalityProbeOutcome reports the result of executing one modality-specific
// channel verification probe.
type ModalityProbeOutcome struct {
	ProbeMode string
	Usage     pricing.Usage
	Status    int
	Err       error
	guardErr  error // refused locally, before any attempt
	warnings  []string
}

// ModalityProbeSpec defines how one model modality verifies channel connectivity,
// authentication, and protocol compatibility without sending incompatible chat
// payloads to non-chat models (OCP: new modalities register here without altering
// handleProbeChannel or connection_publish).
type ModalityProbeSpec struct {
	Modality string
	Probe    func(ctx context.Context, g *Gateway, channel Channel) ModalityProbeOutcome
}

var (
	probeDecisionSlugRe = regexp.MustCompile(`(?i)(?:^|[-_/.\s])(?:decision|rubric|judge)(?:$|[-_/.\s\d])`)
	probeRerankSlugRe   = regexp.MustCompile(`(?i)(?:^|[-_/.\s])(?:rerank|reranker|bge-reranker)(?:$|[-_/.\s\d])`)
	probeEmbedSlugRe    = regexp.MustCompile(`(?i)(?:^|[-_/.\s])(?:embed|embedding|embeddings|text2vec|bge|gte|jina-embeddings|voyage)(?:$|[-_/.\s\d])`)
	probeAudioSlugRe    = regexp.MustCompile(`(?i)(?:^|[-_/.\s])(?:tts|asr|whisper|paraformer|cosyvoice|sensevoice|sambert)(?:$|[-_/.\s\d])`)
	probeImageSlugRe    = regexp.MustCompile(`(?i)(?:^|[-_/.\s])(?:gpt-image|wanx\d*|wan2\.\d+|z-image|flux|dall-e|imagen|cogview\d*|stable-diffusion|sdxl|kolors|seedream)(?:$|[-_/.\s\d])`)
)

var errProbeRetired = errors.New("The selected model is retired on this provider account.")

var modalityProbeRegistry = map[string]ModalityProbeSpec{
	catalog.ModelTypeChat:      {Modality: catalog.ModelTypeChat, Probe: runChatModalityProbe},
	catalog.ModelTypeDecision:  {Modality: catalog.ModelTypeDecision, Probe: runChatModalityProbe},
	catalog.ModelTypeEmbedding: {Modality: catalog.ModelTypeEmbedding, Probe: runEmbeddingModalityProbe},
	catalog.ModelTypeRerank:    {Modality: catalog.ModelTypeRerank, Probe: runRerankModalityProbe},
	catalog.ModelTypeImage:     {Modality: catalog.ModelTypeImage, Probe: runZeroTokenAuthProbe},
	catalog.ModelTypeAudio:     {Modality: catalog.ModelTypeAudio, Probe: runZeroTokenAuthProbe},
}

// resolveChannelModality determines the canonical modality of a channel using
// catalog truth (from BaseModel or UpstreamModel), output modality metadata, or
// deterministic slug classification for custom relays.
func (g *Gateway) resolveChannelModality(channel Channel) string {
	if g != nil {
		dest := g.describeChannelDestination(channel)
		cm := dest.CatalogModel
		if cm == nil && g.Catalog != nil {
			if rec, ok := g.Catalog.LookupCanonicalDisplay(dest.SupplierID, channel.effectiveCatalogModel()); ok {
				cm = &rec
			}
		}
		if cm != nil {
			if mt := strings.ToLower(strings.TrimSpace(cm.ModelType)); mt != "" {
				if _, known := modalityProbeRegistry[mt]; known {
					return mt
				}
			}
			if cm.Modalities != nil && len(cm.Modalities.Output) > 0 && !slices.Contains(cm.Modalities.Output, "text") {
				if slices.Contains(cm.Modalities.Output, "image") || slices.Contains(cm.Modalities.Output, "video") {
					return catalog.ModelTypeImage
				}
				if slices.Contains(cm.Modalities.Output, "audio") {
					return catalog.ModelTypeAudio
				}
			}
		}
	}
	corpus := channel.effectiveCatalogModel() + " " + channel.UpstreamModel + " " + channel.Name
	switch {
	case probeDecisionSlugRe.MatchString(corpus):
		return catalog.ModelTypeDecision
	case probeRerankSlugRe.MatchString(corpus) || strings.Contains(corpus, "重排"):
		return catalog.ModelTypeRerank
	case probeEmbedSlugRe.MatchString(corpus) || strings.Contains(corpus, "向量"):
		return catalog.ModelTypeEmbedding
	case probeAudioSlugRe.MatchString(corpus) || strings.Contains(corpus, "语音合成") || strings.Contains(corpus, "语音识别"):
		return catalog.ModelTypeAudio
	case probeImageSlugRe.MatchString(corpus) || strings.Contains(corpus, "文生图") || strings.Contains(corpus, "图像生成"):
		return catalog.ModelTypeImage
	default:
		return catalog.ModelTypeChat
	}
}

func (g *Gateway) resolveModalityProbe(channel Channel) ModalityProbeSpec {
	modality := g.resolveChannelModality(channel)
	if spec, ok := modalityProbeRegistry[modality]; ok {
		return spec
	}
	return modalityProbeRegistry[catalog.ModelTypeChat]
}

func runChatModalityProbe(ctx context.Context, g *Gateway, channel Channel) ModalityProbeOutcome {
	const prompt = "Reply with just OK."
	// A decision route has always tested connectivity with Chat. Keep the
	// probe's encoding and guard on that format, not a decision envelope.
	if channel.Protocol == string(decisionAPI) {
		channel.Protocol = string(chatAPI)
	}
	messages := []any{probeTurn("user", prompt)}
	q := &modelRequest{g: g, api: modelAPI(channel.Protocol), asked: channel.PublicModel, generate: true}
	switch q.api {
	case messagesAPI:
		q.body = map[string]any{"max_tokens": 64, "messages": messages}
	case responsesAPI:
		q.body = map[string]any{"input": prompt, "max_output_tokens": 64}
	case geminiAPI:
		q.body = map[string]any{
			"contents":         []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": prompt}}}},
			"generationConfig": map[string]any{"maxOutputTokens": 64},
		}
	default:
		// Chat Completions: GPT-5 and o-series reject max_tokens; feature probes use the same field.
		q.body = map[string]any{"max_completion_tokens": 64, "messages": messages}
	}
	c := channel.candidate("model:managed/" + channel.PublicModel)
	attempt, warnings, err := g.guardProbe(ctx, q, c)
	out := ModalityProbeOutcome{ProbeMode: "bounded_generation", warnings: warnings, guardErr: err}
	if err != nil {
		return out
	}
	recorder := model.NewRecorder()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	if !g.allowsPresetProbe(ctx, channel) {
		out.guardErr = access.ErrNotEntitled
		return out
	}
	out.Usage, out.Status, out.Err = attempt.send(req, c, recorder, true)
	if out.Err == nil && !probeHasText(channel.Protocol, recorder.Body.Bytes()) {
		out.Err = errProbeMissingCompletion
	}
	return out
}

func runEmbeddingModalityProbe(ctx context.Context, g *Gateway, channel Channel) ModalityProbeOutcome {
	raw, out := g.retrievalProbe(ctx, channel, "/embeddings", map[string]any{"input": "ok"})
	out.ProbeMode = "embedding_vector"
	if out.Err != nil || out.guardErr != nil {
		return out
	}
	var parsed struct {
		Data []struct {
			Embedding any `json:"embedding"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &parsed) != nil || len(parsed.Data) == 0 || !hasNonEmptyEmbedding(parsed.Data[0].Embedding) {
		out.Err = errors.New("The provider did not return a valid embedding vector.")
		return out
	}
	out.Usage = parseEmbeddingsUsage(raw)
	return out
}

func hasNonEmptyEmbedding(v any) bool {
	switch x := v.(type) {
	case []any:
		return len(x) > 0
	case string:
		return strings.TrimSpace(x) != ""
	default:
		return false
	}
}

func runRerankModalityProbe(ctx context.Context, g *Gateway, channel Channel) ModalityProbeOutcome {
	raw, out := g.retrievalProbe(ctx, channel, "/rerank", map[string]any{
		"query": "ping", "documents": []any{"ping", "other"}, "top_n": 1,
	})
	out.ProbeMode = "rerank_pair"
	if out.Err != nil || out.guardErr != nil {
		return out
	}
	var parsed struct {
		Results []map[string]any `json:"results"`
		Data    []map[string]any `json:"data"`
	}
	if json.Unmarshal(raw, &parsed) != nil || (len(parsed.Results) == 0 && len(parsed.Data) == 0) {
		out.Err = errors.New("The provider did not return valid rerank results.")
		return out
	}
	out.Usage = parseRerankUsage(raw)
	return out
}

// Native retrieval requests carry no generation envelope. Guard the text
// before adding the model selected by the administrator.
func (g *Gateway) retrievalProbe(ctx context.Context, channel Channel, path string, body map[string]any) ([]byte, ModalityProbeOutcome) {
	q := &modelRequest{g: g, asked: channel.PublicModel, bodyOnly: true, body: body}
	attempt, warnings, err := g.guardProbe(ctx, q, channel.candidate("model:managed/"+channel.PublicModel))
	out := ModalityProbeOutcome{warnings: warnings, guardErr: err}
	if err != nil {
		return nil, out
	}
	if !g.allowsPresetProbe(ctx, channel) {
		out.guardErr = access.ErrNotEntitled
		return nil, out
	}
	attempt.body["model"] = channel.UpstreamModel
	var raw []byte
	raw, out.Status, out.Err = doJSONModalityProbe(ctx, channel, path, attempt.body)
	return raw, out
}

func doJSONModalityProbe(ctx context.Context, channel Channel, endpointPath string, payload map[string]any) ([]byte, int, error) {
	upstream := channel.manifest()
	reqBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, 0, err
	}
	targetURL := retrievalUpstreamURL(upstream.Upstream.URL, endpointPath)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(reqBytes))
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.ContentLength = int64(len(reqBytes))
	if key := upstream.Secret("api_key"); key != "" {
		provider.SetAPIKey(req, key)
	}
	resp, err := model.DoChannelRequest(upstream, req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if readErr != nil {
		return nil, resp.StatusCode, readErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, resp.StatusCode, fmt.Errorf("upstream status %d", resp.StatusCode)
	}
	return raw, resp.StatusCode, nil
}

// runZeroTokenAuthProbe verifies authentication, TLS, proxy, and origin egress
// for image/audio routes without generating billable media artifacts or failing
// with chat-only 400 errors.
func runZeroTokenAuthProbe(ctx context.Context, g *Gateway, channel Channel) ModalityProbeOutcome {
	if g != nil && !g.permitsCatalog(channel.ConnectionID, channel.plan) {
		return ModalityProbeOutcome{guardErr: access.ErrNotEntitled}
	}
	upstream := channel.manifest()
	credential := upstream.Secret("api_key")
	providerID := channel.providerID
	override := channel.BaseURL
	if _, ok := provider.Lookup(providerID); ok {
		if ov := provider.CatalogOverrideForConnection(providerID, channel.BaseURL); ov != "" {
			override = ov
		} else {
			override = ""
		}
	}
	var lastStatus int
	list, err := provider.ListModelsWithCredential(ctx, providerID, channel.Proxy, credential, override, func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
		if g != nil {
			m.ProxyURL = g.proxyURL(channel.Proxy)
		} else {
			m.ProxyURL = channel.proxyURL
		}
		resp, doErr := model.DoChannelRequest(m, req)
		if resp != nil {
			lastStatus = resp.StatusCode
		}
		return resp, doErr
	})
	if err == nil {
		if card, ok := list.Cards[channel.UpstreamModel]; ok && card.Retired {
			return ModalityProbeOutcome{
				ProbeMode: "zero_token_directory_auth",
				Status:    http.StatusNotFound,
				Err:       errProbeRetired,
			}
		}
		return ModalityProbeOutcome{
			ProbeMode: "zero_token_directory_auth",
			Status:    http.StatusOK,
		}
	}
	if errors.Is(err, provider.ErrNoModelCatalog) {
		// Endpoints without a /models directory (such as subscription plan paths or cloud IAM templates)
		// pass zero-token staging once credential & proxy validation succeed.
		return ModalityProbeOutcome{
			ProbeMode: "zero_token_config_verified",
			Status:    http.StatusOK,
		}
	}
	if lastStatus == 0 {
		lastStatus = http.StatusBadGateway
	}
	return ModalityProbeOutcome{
		ProbeMode: "zero_token_directory_auth",
		Status:    lastStatus,
		Err:       err,
	}
}
