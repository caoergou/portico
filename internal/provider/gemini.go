package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// https://ai.google.dev/gemini-api/docs/openai
// https://ai.google.dev/api/generate-content
// https://ai.google.dev/gemini-api/docs/api-errors
// https://ai.google.dev/gemini-api/docs/troubleshooting
const (
	geminiBase       = "https://generativelanguage.googleapis.com/v1beta/openai"
	geminiNativeBase = "https://generativelanguage.googleapis.com/v1beta"
)

var geminiFailureRules = []failureRule{
	// "503 UNAVAILABLE: The service is temporarily overloaded or down."
	{status: 503, errType: "UNAVAILABLE", class: FailureOverloaded},
	{code: "API_KEY_INVALID", class: FailureKeyInvalid},
	{status: 400, errType: "INVALID_ARGUMENT", phrase: PhraseInvalidAPIKey, class: FailureKeyInvalid},
	{status: 400, errType: "INVALID_ARGUMENT", phrase: PhrasePromptTooLong, class: FailureContextTooLong},
	{status: 400, errType: "FAILED_PRECONDITION", phrase: PhraseRegionRefused, class: FailureRegionRefused},
	{code: "USER_LOCATION_DENIED", class: FailureRegionRefused},
	{code: "BILLING_DISABLED", class: FailureBalanceExhausted},
	{status: 404, errType: "NOT_FOUND", class: FailureModelNotFound},
	{status: 429, errType: "RESOURCE_EXHAUSTED", class: FailureRateLimited},
}

var gemini = Definition{
	catalogIDPrefix: "models/",
	directory:       geminiDirectory{},
	priceLists:      []priceList{{catalogID: "google"}},
	ID:              "gemini", Name: "Google Gemini",
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_GEMINI",
	ModelCatalog:  true, CatalogURL: geminiBase + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{
		"openai-chat": geminiBase,
		"gemini":      geminiNativeBase,
	},
	failures: geminiFailureRules,
	Deployments: []Deployment{
		suggested("gemini", "gemini-4-hydrogen", "Gemini 4 Hydrogen", "openai-chat", geminiBase),
	},
}

// geminiDirectory reads the native model list for a native /v1beta base and the
// compatible list for every other base.
type geminiDirectory struct{ compatibleDirectory }

func (s geminiDirectory) list(ctx context.Context, q directoryQuery) (ModelList, error) {
	if !isGeminiNativeBase(q.base) {
		return s.compatibleDirectory.list(ctx, q)
	}
	// Gemini 原生目录查询仅使用 x-goog-api-key 请求头与 pageSize 参数，不设 Authorization 且绝不拼 ?key=。
	address, err := withQuery(q.url, "pageSize", fmt.Sprint(maxCatalogModels))
	if err != nil {
		return ModelList{}, err
	}
	raw, _, err := q.fetch(ctx, address, q.keyHeader("x-goog-api-key", ""))
	if err != nil {
		return ModelList{}, err
	}
	var page struct {
		Models []struct {
			Name                       string   `json:"name"`
			DisplayName                string   `json:"displayName"`
			InputTokenLimit            int      `json:"inputTokenLimit"`
			OutputTokenLimit           int      `json:"outputTokenLimit"`
			Thinking                   *bool    `json:"thinking"`
			SupportedGenerationMethods []string `json:"supportedGenerationMethods"`
		} `json:"models"`
		NextPageToken string `json:"nextPageToken"`
	}
	if err := json.Unmarshal(raw, &page); err != nil || page.Models == nil {
		return ModelList{}, errCatalogInvalid
	}
	ids := make([]string, 0, len(page.Models))
	cards := map[string]ModelCard{}
	for _, item := range page.Models {
		if len(item.SupportedGenerationMethods) == 0 || slices.Contains(item.SupportedGenerationMethods, "generateContent") {
			ids = append(ids, item.Name)
			trimmed := strings.TrimPrefix(item.Name, q.supplier.catalogIDPrefix)
			if item.DisplayName != "" || item.InputTokenLimit > 0 || item.OutputTokenLimit > 0 || item.Thinking != nil {
				cards[trimmed] = ModelCard{
					Name:      strings.TrimSpace(item.DisplayName),
					Context:   item.InputTokenLimit,
					MaxInput:  item.InputTokenLimit,
					MaxOutput: item.OutputTokenLimit,
					Reasoning: item.Thinking,
				}
			}
		}
	}
	res, err := q.onePage(ids, page.NextPageToken != "")
	if err == nil && len(cards) > 0 {
		filtered := map[string]ModelCard{}
		for _, id := range res.Models {
			if c, ok := cards[id]; ok {
				filtered[id] = c
			}
		}
		if len(filtered) > 0 {
			res.Cards = filtered
		}
	}
	return res, err
}

// isGeminiNativeBase 判断给定基址是否为官方 Gemini 原生 /v1beta 端点（兼容主机大小写与 :443 端口）。
func isGeminiNativeBase(baseURL string) bool {
	trimmed := strings.TrimSpace(baseURL)
	if !matchesHTTPSOrigin(trimmed, geminiNativeBase) {
		return false
	}
	u, err := url.Parse(trimmed)
	return err == nil && strings.TrimRight(u.Path, "/") == "/v1beta" && u.RawQuery == "" && !u.ForceQuery && u.Fragment == ""
}
