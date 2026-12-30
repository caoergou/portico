package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

// 官方文档，核实于 2026-12-18：
// https://docs.cloud.google.com/vertex-ai/generative-ai/docs/migrate/openai/examples
// https://docs.cloud.google.com/gemini-enterprise-agent-platform/reference/rest/v1beta1/publishers.models/list
// Vertex AI 的 OpenAI 兼容端点为
// https://{LOCATION}-aiplatform.googleapis.com/v1/projects/{PROJECT_ID}/locations/{LOCATION}/endpoints/openapi，
// global 端点使用 aiplatform.googleapis.com/.../locations/global/...。
// 模型 ID 带发布商前缀（如 google/gemini-…）。鉴权为 OAuth Bearer：
// 服务账号 JSON 密封进 connection，出站时经 gcpauth.go 换取 access token；
// 在线目录读取同源 https://{location}-aiplatform.googleapis.com/v1beta1/publishers/google/models
// （global 为 https://aiplatform.googleapis.com/v1beta1/publishers/google/models），分页归一化为 google/<model>。
const (
	vertexBase       = "https://{location}-aiplatform.googleapis.com/v1/projects/{project}/locations/{location}/endpoints/openapi"
	vertexGlobalBase = "https://aiplatform.googleapis.com/v1/projects/{project}/locations/global/endpoints/openapi"
	vertexCatalog    = "https://{location}-aiplatform.googleapis.com/v1beta1/publishers/google/models"
	vertexKeysURL    = "https://console.cloud.google.com/iam-admin/serviceaccounts"
)

var vertex = Definition{
	ID:            "google-vertex",
	Name:          "Google Vertex AI",
	Group:         groupCloud,
	KeysURL:       vertexKeysURL,
	CredentialEnv: "",
	ModelCatalog:  true,
	CatalogURL:    vertexCatalog,
	// A service account key goes only to a project address of the official API.
	Form: &Form{
		ServiceAccountAddresses: []string{vertexGlobalBase, vertexBase},
		ModelPrefix:             "google/",
		StageEachModel:          true,
	},
	credential: vertexCredential{},
	directory:  vertexDirectory{},
	endpoints:  map[string]string{"openai-chat": vertexBase},
	failures:   geminiFailureRules,
	Regions: []Region{
		{Name: "global", Endpoints: map[string]string{"openai-chat": vertexGlobalBase}, KeysURL: vertexKeysURL},
		vertexRegion("us-central1"),
		vertexRegion("us-east4"),
		vertexRegion("europe-west1"),
		vertexRegion("europe-west4"),
		vertexRegion("asia-northeast1"),
		vertexRegion("asia-southeast1"),
	},
	Deployments: []Deployment{
		vertexSuggested("google/gemini-3.1-pro-preview", "Gemini 3.1 Pro Preview", vertexRegionalBase("us-central1"), "us-central1"),
		vertexSuggested("google/gemini-3.1-pro-preview", "Gemini 3.1 Pro Preview", vertexGlobalBase, "global"),
	},
}

func vertexRegionalBase(location string) string {
	return "https://" + location + "-aiplatform.googleapis.com/v1/projects/{project}/locations/" + location + "/endpoints/openapi"
}

func vertexRegion(location string) Region {
	return Region{
		Name:      location,
		Endpoints: map[string]string{"openai-chat": vertexRegionalBase(location)},
		KeysURL:   vertexKeysURL,
	}
}

// vertexSuggested 构造按项目密封服务账号凭证的推荐部署；ChannelID 带上位置以免跨区冲突。
func vertexSuggested(model, label, base, location string) Deployment {
	d := suggested("google-vertex", model, label+" · "+location, "openai-chat", base)
	d.CredentialEnv = ""
	d.ChannelID = strings.TrimSuffix(d.ChannelID, "-chat") + "-" + location + "-chat"
	return d
}

// vertexCredential 把密封的服务账号 JSON 经官方 OAuth 端点换成 access token（缓存命中不重复换）；
// 已是 Bearer token 的凭证直接透传。解析失败立即返回固定错误，绝不把原始 JSON 发往上游。
type vertexCredential struct{}

func (vertexCredential) set(req *http.Request, key string, channel *manifest.Manifest, do Transport) error {
	if !strings.HasPrefix(strings.TrimSpace(key), "{") {
		return bearerCredential{}.set(req, key, channel, do)
	}
	if !IsServiceAccountJSON(key) {
		return ErrServiceAccountCredential
	}
	token, err := ServiceAccountToken(req.Context(), key, channel, do)
	if err != nil {
		return err
	}
	return bearerCredential{}.set(req, token, channel, do)
}

type vertexDirectory struct{}

func (vertexDirectory) budget() time.Duration { return 30 * time.Second }

func (vertexDirectory) address(d Definition, baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if strings.Contains(trimmed, "{") {
		return ""
	}
	host, ok := parseHTTPSOriginHost(trimmed)
	if !ok || !d.matchesOfficialOrigin("https://"+host) {
		return ""
	}
	return "https://" + host + "/v1beta1/publishers/google/models"
}

func (d vertexDirectory) list(ctx context.Context, q directoryQuery) (ModelList, error) {
	const (
		vertexPageSize = "100"
		maxVertexPages = maxCatalogModels/100 + 2
	)
	set, cards := newModelSet(), map[string]ModelCard{}
	seenTokens := map[string]bool{}
	nextToken := ""
	truncated := false

	for page := 0; page < maxVertexPages; page++ {
		pairs := []string{"pageSize", vertexPageSize}
		if nextToken != "" {
			pairs = append(pairs, "pageToken", nextToken)
		}
		addr, err := withQuery(q.url, pairs...)
		if err != nil {
			return ModelList{}, err
		}
		raw, err := d.fetchPage(ctx, q, addr)
		if err != nil {
			return ModelList{}, err
		}
		var body struct {
			PublisherModels []struct {
				Name        string `json:"name"`
				DisplayName string `json:"displayName"`
			} `json:"publisherModels"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return ModelList{}, errCatalogInvalid
		}
		if body.PublisherModels == nil && body.NextPageToken == "" && !strings.Contains(string(raw), "publisherModels") {
			return ModelList{}, errCatalogInvalid
		}
		for _, item := range body.PublisherModels {
			id := normalizeVertexPublisherModel(item.Name)
			if id == "" {
				continue
			}
			added, err := set.add(id)
			if err != nil {
				return ModelList{}, err
			}
			if set.full {
				break
			}
			if added && strings.TrimSpace(item.DisplayName) != "" {
				cards[id] = ModelCard{Name: strings.TrimSpace(item.DisplayName)}
			}
		}
		tok := strings.TrimSpace(body.NextPageToken)
		if set.full {
			truncated = true
			break
		}
		if tok == "" {
			break
		}
		if seenTokens[tok] || page == maxVertexPages-1 {
			truncated = true
			break
		}
		seenTokens[tok] = true
		nextToken = tok
	}

	if len(cards) == 0 {
		cards = nil
	}
	return ModelList{Models: set.ids, Cards: cards, Truncated: truncated || set.full}, nil
}

func (vertexDirectory) fetchPage(ctx context.Context, q directoryQuery, address string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, errCatalogAddress
	}
	req.Header.Set("Accept", "application/json")
	if q.key != "" {
		if err := ResolveCredential(req, q.key, q.channel, q.do); err != nil {
			return nil, err
		}
	}
	resp, err := q.do(q.channel, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("could not reach the provider model catalog; check the selected connection")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, catalogStatusError(resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if len(raw) > maxCatalogBytes || err != nil {
		return nil, errors.New("the model catalog response was unreadable or exceeded the size limit")
	}
	return raw, nil
}

func normalizeVertexPublisherModel(raw string) string {
	name := strings.TrimSpace(raw)
	if name == "" {
		return ""
	}
	if rest, ok := strings.CutPrefix(name, "publishers/"); ok {
		if pub, modelPart, ok := strings.Cut(rest, "/models/"); ok && pub != "" && modelPart != "" {
			return pub + "/" + modelPart
		}
	}
	name = strings.TrimPrefix(name, "models/")
	if strings.HasPrefix(name, "google/") {
		return name
	}
	return "google/" + name
}
