package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/manifest"
)

// 官方文档，核实于 2026-12-18：
// https://docs.aws.amazon.com/bedrock/latest/userguide/inference-chat-completions-mantle.html
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_ListFoundationModels.html
// https://docs.aws.amazon.com/bedrock/latest/APIReference/API_ListInferenceProfiles.html
// Bedrock 的 OpenAI 兼容推理端点为 https://bedrock-runtime.{region}.amazonaws.com/openai/v1，
// 控制面目录端点为同区域 https://bedrock.{region}.amazonaws.com/foundation-models（及 /inference-profiles）。
// 鉴权同时支持单槽密封的 AWS IAM 凭证（标准库 SigV4 AWS4-HMAC-SHA256，含可选 STS session_token）
// 与 Bedrock API key（Authorization: Bearer），严格绑定官方 AWS Bedrock HTTPS 源。
const (
	bedrockBase    = "https://bedrock-runtime.{region}.amazonaws.com/openai/v1"
	bedrockCatalog = "https://bedrock.{region}.amazonaws.com/foundation-models"
	bedrockKeysURL = "https://console.aws.amazon.com/bedrock/home#/api-keys"
)

var errBedrockCatalogDenied = errors.New("the provider denied model catalog access; check the configured credential and its permissions")

var bedrock = Definition{
	ID:            "amazon-bedrock",
	Name:          "AWS Bedrock",
	Group:         groupCloud,
	KeysURL:       bedrockKeysURL,
	CredentialEnv: "",
	ModelCatalog:  true,
	CatalogURL:    bedrockCatalog,
	Form: &Form{
		IAMAddresses: []string{bedrockBase},
	},
	credential: bedrockCredential{},
	directory:  bedrockDirectory{},
	endpoints:  map[string]string{"openai-chat": bedrockBase},
	Regions: []Region{
		bedrockRegion("us-east-1"),
		bedrockRegion("us-east-2"),
		bedrockRegion("us-west-2"),
		bedrockRegion("eu-central-1"),
		bedrockRegion("eu-west-1"),
		bedrockRegion("eu-west-2"),
		bedrockRegion("ap-northeast-1"),
		bedrockRegion("ap-southeast-1"),
		bedrockRegion("ap-southeast-2"),
		bedrockRegion("ap-south-1"),
		bedrockRegion("ca-central-1"),
		bedrockRegion("sa-east-1"),
	},
	Deployments: []Deployment{
		bedrockSuggested("anthropic.claude-sonnet-4-6", "Claude Sonnet 4.6", "us-east-1"),
		bedrockSuggested("openai.gpt-oss-120b-1:0", "GPT OSS 120B", "us-east-1"),
	},
}

func bedrockRegion(region string) Region {
	return Region{
		Name:      region,
		Endpoints: map[string]string{"openai-chat": "https://bedrock-runtime." + region + ".amazonaws.com/openai/v1"},
		KeysURL:   bedrockKeysURL,
	}
}

// bedrockSuggested 构造按账号密封凭证的推荐部署，避免跨账号复用环境变量密钥。
func bedrockSuggested(model, label, region string) Deployment {
	d := suggested("amazon-bedrock", model, label, "openai-chat", "https://bedrock-runtime."+region+".amazonaws.com/openai/v1")
	d.CredentialEnv = ""
	// Bedrock 模型 ID 含版本后缀冒号（如 -1:0），通道 ID 只允许小写字母、数字与短横线。
	d.ChannelID = strings.ReplaceAll(d.ChannelID, ":", "-")
	return d
}

// bedrockCredential 支持两类单槽密封凭证：
// 1. AWS IAM 凭证（JSON、AKIA/ASIA 紧凑冒号串、AWS INI/环境变量键值块）→ 标准库 SigV4 签名；
// 2. Bedrock API Key（如 ABSK... / bedrock-api-key-... 单令牌）→ Authorization: Bearer。
// 任何损坏或不完整的 IAM/JSON 凭证一律失败关闭，绝不原样透传至上游（INV-01 / INV-07 / INV-17）。
type bedrockCredential struct{}

func (bedrockCredential) set(req *http.Request, key string, channel *manifest.Manifest, do Transport) error {
	trimmed := strings.TrimSpace(key)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "{") || IsAWSIAMCredential(trimmed) {
		creds, err := ParseAWSIAMCredential(trimmed)
		if err != nil {
			return ErrAWSIAMCredential
		}
		return SignBedrockRequest(req, creds, time.Now().UTC())
	}
	if strings.ContainsFunc(trimmed, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) {
		return ErrAWSIAMCredential
	}
	return bearerCredential{}.set(req, trimmed, channel, do)
}

type bedrockDirectory struct{}

func (bedrockDirectory) budget() time.Duration { return 30 * time.Second }

func (bedrockDirectory) address(d Definition, baseURL string) string {
	host, ok := parseHTTPSOriginHost(strings.TrimRight(strings.TrimSpace(baseURL), "/"))
	if !ok || !d.matchesOfficialOrigin("https://"+host) {
		return ""
	}
	rest, ok := strings.CutPrefix(host, "bedrock-runtime.")
	if !ok {
		return ""
	}
	region, ok := strings.CutSuffix(rest, ".amazonaws.com")
	if !ok || !awsRegionHostRe.MatchString(region) {
		return ""
	}
	return "https://bedrock." + region + ".amazonaws.com/foundation-models"
}

func (d bedrockDirectory) list(ctx context.Context, q directoryQuery) (ModelList, error) {
	raw, status, err := d.fetchSigned(ctx, q, q.url)
	if err != nil {
		return ModelList{}, err
	}
	if status != http.StatusOK {
		return ModelList{}, catalogStatusError(status)
	}
	var fmResp struct {
		ModelSummaries []bedrockFoundationModel `json:"modelSummaries"`
	}
	if err := json.Unmarshal(raw, &fmResp); err != nil || fmResp.ModelSummaries == nil {
		return ModelList{}, errCatalogInvalid
	}

	set, cards := newModelSet(), map[string]ModelCard{}
	for _, item := range fmResp.ModelSummaries {
		if !item.invokable() {
			continue
		}
		id := strings.TrimSpace(item.ModelID)
		added, err := set.add(id)
		if err != nil {
			return ModelList{}, err
		}
		if set.full {
			break
		}
		if added {
			cards[id] = item.card()
		}
	}

	// Merge regional / cross-region inference profiles when accessible.
	profilesBase := strings.TrimSuffix(q.url, "/foundation-models") + "/inference-profiles"
	if !set.full && strings.HasPrefix(profilesBase, "https://bedrock.") {
		if err := d.appendInferenceProfiles(ctx, q, profilesBase, set, cards); err != nil {
			return ModelList{}, err
		}
	}

	if len(cards) == 0 {
		cards = nil
	}
	return ModelList{Models: set.ids, Cards: cards, Truncated: set.full}, nil
}

func (d bedrockDirectory) appendInferenceProfiles(ctx context.Context, q directoryQuery, profilesBase string, set *modelSet, cards map[string]ModelCard) error {
	const maxProfilePages = maxCatalogModels/100 + 2
	seenTokens := map[string]bool{}
	nextToken := ""
	for page := 0; page < maxProfilePages && !set.full; page++ {
		pairs := []string{"maxResults", "100"}
		if nextToken != "" {
			pairs = append(pairs, "nextToken", nextToken)
		}
		addr, err := withQuery(profilesBase, pairs...)
		if err != nil {
			return err
		}
		raw, status, err := d.fetchSigned(ctx, q, addr)
		if err != nil {
			return err
		}
		switch status {
		case http.StatusOK:
		case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			// An IAM policy with bedrock:ListFoundationModels only (or a key type
			// without inference-profile read permission) keeps foundation models.
			return nil
		default:
			return catalogStatusError(status)
		}
		var ipResp struct {
			Summaries []struct {
				ID     string `json:"inferenceProfileId"`
				Name   string `json:"inferenceProfileName"`
				Status string `json:"status"`
			} `json:"inferenceProfileSummaries"`
			NextToken string `json:"nextToken"`
		}
		if err := json.Unmarshal(raw, &ipResp); err != nil || ipResp.Summaries == nil {
			return errCatalogInvalid
		}
		for _, prof := range ipResp.Summaries {
			st := strings.TrimSpace(prof.Status)
			if st != "" && !strings.EqualFold(st, "ACTIVE") {
				continue
			}
			id := strings.TrimSpace(prof.ID)
			added, err := set.add(id)
			if err != nil {
				return err
			}
			if set.full {
				break
			}
			if added && strings.TrimSpace(prof.Name) != "" {
				cards[id] = ModelCard{Name: strings.TrimSpace(prof.Name)}
			}
		}
		tok := strings.TrimSpace(ipResp.NextToken)
		if tok == "" || seenTokens[tok] {
			break
		}
		seenTokens[tok] = true
		nextToken = tok
	}
	return nil
}

func (bedrockDirectory) fetchSigned(ctx context.Context, q directoryQuery, address string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, 0, errCatalogAddress
	}
	req.Header.Set("Accept", "application/json")
	if q.key != "" {
		if err := ResolveCredential(req, q.key, q.channel, q.do); err != nil {
			return nil, 0, err
		}
	}
	resp, err := q.do(q.channel, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		return nil, 0, errors.New("could not reach the provider model catalog; check the selected connection")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, resp.StatusCode, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if len(raw) > maxCatalogBytes || err != nil {
		return nil, resp.StatusCode, errors.New("the model catalog response was unreadable or exceeded the size limit")
	}
	return raw, http.StatusOK, nil
}

func catalogStatusError(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return errBedrockCatalogDenied
	case http.StatusTooManyRequests:
		return ErrCatalogRateLimited
	default:
		return fmt.Errorf("the provider model catalog returned HTTP %d", status)
	}
}

type bedrockFoundationModel struct {
	ModelID                 string   `json:"modelId"`
	ModelName               string   `json:"modelName"`
	InputModalities         []string `json:"inputModalities"`
	OutputModalities        []string `json:"outputModalities"`
	InferenceTypesSupported []string `json:"inferenceTypesSupported"`
	ModelLifecycle          struct {
		Status string `json:"status"`
	} `json:"modelLifecycle"`
}

func (m bedrockFoundationModel) invokable() bool {
	if strings.TrimSpace(m.ModelID) == "" {
		return false
	}
	if st := strings.TrimSpace(m.ModelLifecycle.Status); st != "" && !strings.EqualFold(st, "ACTIVE") {
		return false
	}
	if len(m.InferenceTypesSupported) == 0 {
		return true
	}
	return slices.ContainsFunc(m.InferenceTypesSupported, func(t string) bool {
		return strings.EqualFold(t, "ON_DEMAND") || strings.EqualFold(t, "INFERENCE_PROFILE")
	})
}

func (m bedrockFoundationModel) card() ModelCard {
	return ModelCard{
		Name:             strings.TrimSpace(m.ModelName),
		InputModalities:  lowerModalities(m.InputModalities),
		OutputModalities: lowerModalities(m.OutputModalities),
	}
}

func lowerModalities(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		if v := strings.ToLower(strings.TrimSpace(item)); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
