// Package provider: consolidated built-in platform presets, regional endpoints, and SSOT metadata.
package provider

import (
	"maps"
	"strings"
)

// Key console links were checked against the following official docs on 2026-12-05:
// https://developers.openai.com/api/docs/quickstart
// https://platform.claude.com/docs/en/get-api-key.md
// https://ai.google.dev/gemini-api/docs/api-key
// https://help.aliyun.com/en/model-studio/get-api-key
// https://openrouter.ai/docs/api_reference/authentication.md
// https://docs.grok.com/developers/quickstart
// https://docs.mistral.ai/getting-started/quickstarts/admin/manage-workspaces
// https://console.groq.com/docs/quickstart.md
var definitions = withRegionCredentials(withSSOTMetadata([]Definition{
	withMetadata(deepseek, groupVendor, ""),
	withMetadata(openai, groupVendor, "https://platform.openai.com/api-keys"),
	withMetadata(anthropic, groupVendor, "https://platform.claude.com/settings/keys"),
	withMetadata(gemini, groupVendor, "https://aistudio.google.com/apikey"),
	withMetadata(qwen, groupCloud, "https://bailian.console.aliyun.com/cn-beijing/model/settings/api-key"),
	withMetadata(openrouter, groupAggregator, "https://openrouter.ai/keys"),
	withMetadata(xai, groupVendor, "https://console.x.ai/team/default/api-keys"),
	withMetadata(mistral, groupVendor, "https://console.mistral.ai/api-keys"),
	moonshot, minimax,
	withMetadata(groq, groupAggregator, "https://console.groq.com/keys"),
	volcengine, tencent, qianfan, siliconflow, zhipu, together,
	modelscope, infiniai, stepfun, nvidia, fireworks, cerebras, sambanova, nebius, cohere,
	azure, bedrock, vertex,
}))

func withRegionCredentials(defs []Definition) []Definition {
	for i := range defs {
		d := &defs[i]
		for j := range d.Regions {
			r := &d.Regions[j]
			r.CredentialEnv = d.CredentialEnv
			// 无共享环境变量的云预设（凭证按账号/项目密封）的区域也不派生环境变量名。
			if d.CredentialEnv != "" && !maps.Equal(r.Endpoints, d.endpoints) {
				r.CredentialEnv += "_" + strings.ToUpper(strings.Join(strings.FieldsFunc(r.Name, func(c rune) bool {
					return !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9')
				}), "_"))
			}
		}
	}
	return defs
}

func withMetadata(d Definition, group, keysURL string) Definition {
	d.Group, d.KeysURL = group, keysURL
	return d
}

// --- openai ---
// https://developers.openai.com/api/docs/models/gpt-5.4-mini
// https://platform.openai.com/docs/guides/error-codes
const openaiBase = "https://api.openai.com/v1"

var openai = Definition{
	ID: "openai", Name: "OpenAI",
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENAI",
	ModelCatalog:  true, CatalogURL: openaiBase + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{"openai-responses": openaiBase, "openai-chat": openaiBase},
	failures: []failureRule{
		// "503 - Model temporarily overloaded | Type: service_unavailable_error Code: server_is_overloaded"
		{status: 503, errType: "service_unavailable_error", code: "server_is_overloaded", class: FailureOverloaded},
		{code: "context_length_exceeded", class: FailureContextTooLong},
		{code: "insufficient_quota", class: FailureBalanceExhausted},
		{code: "billing_hard_limit_reached", class: FailureBalanceExhausted},
		{code: "invalid_api_key", class: FailureKeyInvalid},
		{code: "account_deactivated", class: FailureKeyInvalid},
		{code: "model_not_found", class: FailureModelNotFound},
		{code: "unsupported_country_region_territory", class: FailureRegionRefused},
		{code: "content_policy_violation", class: FailureContentRefused},
	},
	behavior: &Behavior{RewriteRequest: openaiRewriteRequest, OfficialEndpointOnly: true},
	Deployments: []Deployment{
		suggested("openai", "gpt-5.4-mini", "GPT-5.4 mini", "openai-responses", openaiBase),
		suggested("openai", "gpt-5.4", "GPT-5.4", "openai-responses", openaiBase),
		suggested("openai", "gpt-5.4-mini", "GPT-5.4 mini", "openai-chat", openaiBase),
	},
}

// openaiRewriteRequest renames max_tokens on Chat Completions. OpenAI deprecated
// it, and its reasoning models refuse it with a 400.
// https://developers.openai.com/api/reference/resources/chat/subresources/completions/methods/create/
func openaiRewriteRequest(protocol, _ string, body map[string]any) ([]string, error) {
	if protocol != "openai-chat" || body["max_tokens"] == nil || body["max_completion_tokens"] != nil {
		return nil, nil
	}
	body["max_completion_tokens"] = body["max_tokens"]
	delete(body, "max_tokens")
	return []string{"renamed max_tokens to max_completion_tokens"}, nil
}

// --- anthropic ---
// https://platform.claude.com/docs/en/models/overview
// https://docs.anthropic.com/en/api/errors
const anthropicBase = "https://api.anthropic.com"

var anthropic = Definition{
	ID: "anthropic", Name: "Anthropic",
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_ANTHROPIC",
	ModelCatalog:  true, CatalogURL: anthropicBase + "/v1/models", CatalogAuth: "anthropic",
	endpoints: map[string]string{"anthropic": anthropicBase},
	failures: []failureRule{
		// "529 - overloaded_error: The API is temporarily overloaded."
		{status: 529, errType: "overloaded_error", class: FailureOverloaded},
		{status: 400, errType: "invalid_request_error", phrase: PhraseCreditBalanceLow, class: FailureBalanceExhausted},
		{status: 400, errType: "invalid_request_error", phrase: PhrasePromptTooLong, class: FailureContextTooLong},
		{status: 413, errType: "request_too_large", class: FailureContextTooLong},
		{status: 400, errType: "invalid_request_error", phrase: PhraseContentRefused, class: FailureContentRefused},
		{status: 401, errType: "authentication_error", class: FailureKeyInvalid},
		{status: 403, errType: "permission_error", phrase: PhraseRegionRefused, class: FailureRegionRefused},
		{status: 404, errType: "not_found_error", class: FailureModelNotFound},
		{status: 429, errType: "rate_limit_error", class: FailureRateLimited},
	},
	Deployments: []Deployment{
		suggested("anthropic", "claude-sonnet-5-5", "Claude Sonnet 5.5", "anthropic", anthropicBase),
		suggested("anthropic", "claude-haiku-5-5", "Claude Haiku 5.5", "anthropic", anthropicBase),
	},
}

// --- openrouter ---
// https://openrouter.ai/docs/quickstart
const openrouterBase = "https://openrouter.ai/api/v1"

var openrouter = Definition{
	ID: "openrouter", Name: "OpenRouter",
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_OPENROUTER",
	ModelCatalog:  true, CatalogURL: openrouterBase + "/models/user", CatalogAuth: "bearer",
	listPrice: openrouterListPrice,
	endpoints: map[string]string{"openai-chat": openrouterBase},
	Deployments: []Deployment{
		suggested("openrouter", "openai/gpt-5.4-mini", "OpenRouter \u00b7 GPT-5.4 mini", "openai-chat", openrouterBase),
	},
}

// --- xai ---
// 官方文档，读取于 2026-12-05：
// https://docs.grok.com/developers/rest-api-reference/inference/models
// https://docs.x.ai/developers/rest-api-reference/inference/chat-completions
// https://docs.grok.com/developers/rest-api-reference/inference/responses
const xaiBase = "https://api.x.ai/v1"

var xai = Definition{
	ID: "xai", Name: "xAI", Group: groupVendor,
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_XAI",
	ModelCatalog:  true, CatalogURL: xaiBase + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{"openai-chat": xaiBase, "openai-responses": xaiBase},
	Deployments: []Deployment{
		suggested("xai", "grok-4.7", "Grok 4.7", "openai-chat", xaiBase),
		suggested("xai", "grok-4.7", "Grok 4.7", "openai-responses", xaiBase),
	},
}

// --- mistral ---
// 官方文档，读取于 2026-12-05：
// https://docs.mistral.ai/resources/migration-guides
// https://docs.mistral.ai/getting-started/quickstarts/admin/manage-workspaces
// https://docs.mistral.ai/api/endpoint/models
// https://docs.mistral.ai/inference/conversations/responses
const mistralBase = "https://api.mistral.ai/v1"

var mistral = Definition{
	ID: "mistral", Name: "Mistral AI", Group: groupVendor,
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_MISTRAL",
	ModelCatalog:  true, CatalogURL: mistralBase + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{"openai-chat": mistralBase, "openai-responses": mistralBase},
	Deployments: []Deployment{
		suggested("mistral", "mistral-large-latest", "Mistral Large", "openai-chat", mistralBase),
		suggested("mistral", "mistral-large-4", "Mistral Large 4", "openai-responses", mistralBase),
	},
}

// --- groq ---
// 官方文档，读取于 2026-12-05：
// https://console.groq.com/docs/api-reference
// https://console.groq.com/docs/models
// https://console.groq.com/docs/responses-api
const groqBase = "https://api.groq.com/openai/v1"

var groq = Definition{
	ID: "groq", Name: "Groq", Group: groupAggregator,
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_GROQ",
	ModelCatalog:  true, CatalogURL: groqBase + "/models", CatalogAuth: "bearer",
	endpoints: map[string]string{"openai-chat": groqBase, "openai-responses": groqBase},
	Deployments: []Deployment{
		suggested("groq", "openai/gpt-oss-20b", "GPT-OSS 20B", "openai-chat", groqBase),
		suggested("groq", "openai/gpt-oss-20b", "GPT-OSS 20B", "openai-responses", groqBase),
	},
}

// --- qianfan ---
// Official docs, read 2026-12-05:
// https://cloud.baidu.com/doc/qianfan-api/s/Dmba8k71y
// https://cloud.baidu.com/doc/qianfan-api/s/pmwbl48ta
// https://cloud.baidu.com/doc/qianfan/s/wmh8l6tnf
// https://intl.cloud.baidu.com/zh/doc/qianfan/s/qm8qxemze-intl
// Messages x-api-key pending official confirmation; Baidu-hosted third-party example: https://cloud.baidu.com/article/10165790
var qianfan = func() Definition {
	const origin = "https://qianfan.baidubce.com"
	const base = origin + "/v2"
	const messages = origin + "/anthropic"
	const keys = "https://console.bce.baidu.com/iam/#/iam/apikey/list"
	return Definition{
		ID: "qianfan", Name: "Baidu Qianfan", Group: groupCloud,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_QIANFAN",
		KeysURL:       keys,
		ModelCatalog:  true, CatalogURL: base + "/models", CatalogAuth: "bearer",
		endpoints: compatibleEndpoints(base, messages),
		Regions: []Region{
			{Name: "Standard", Endpoints: compatibleEndpoints(base, messages), KeysURL: keys, catalogURL: base + "/models"},
			{Name: "Coding Plan", DefaultBillingMode: "subscription_quota", Endpoints: compatibleEndpoints(origin+"/v2/coding", ""), KeysURL: keys},
		},
		Deployments: []Deployment{
			suggested("qianfan", "deepseek-v3.2", "DeepSeek V3.2", "openai-chat", base),
			suggested("qianfan", "deepseek-v3.2", "DeepSeek V3.2", "anthropic", messages),
			suggested("qianfan", "deepseek-v3.2", "DeepSeek V3.2", "openai-responses", base),
		},
	}
}()

// --- siliconflow ---
// Official docs, read 2026-12-05:
// https://docs.siliconflow.cn/docs/userguide/quickstart
// https://docs.siliconflow.cn/docs/api/models-get
// https://docs.siliconflow.cn/docs/usercases/use-siliconcloud-in-ClaudeCode
// https://docs.siliconflow.com/en/userguide/quickstart
// https://docs.siliconflow.com/en/api-reference/models/get-model-list
// https://docs.siliconflow.com/en/usercases/use-siliconcloud-in-ClaudeCode
var siliconflow = func() Definition {
	const origin = "https://api.siliconflow.cn"
	const base = origin + "/v1"
	const messages = origin
	const keys = "https://cloud.siliconflow.cn/account/ak"
	return Definition{
		ID: "siliconflow-cn", Name: "SiliconFlow", Group: groupAggregator,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_SILICONFLOW",
		KeysURL:       keys,
		ModelCatalog:  true, CatalogURL: base + "/models", CatalogAuth: "bearer",
		endpoints: chatMessagesEndpoints(base, messages),
		Regions: []Region{
			{Name: "China", Endpoints: chatMessagesEndpoints(base, messages), KeysURL: keys, catalogURL: base + "/models"},
			{Name: "Global", Endpoints: chatMessagesEndpoints("https://api.siliconflow.com/v1", "https://api.siliconflow.com"), KeysURL: "https://cloud.siliconflow.com/account/ak", catalogURL: "https://api.siliconflow.com/v1/models", catalogID: "siliconflow"},
		},
		Deployments: []Deployment{
			suggested("siliconflow", "deepseek-ai/DeepSeek-V4-Flash", "DeepSeek V4 Flash", "openai-chat", base),
			suggested("siliconflow", "deepseek-ai/DeepSeek-V4-Flash", "DeepSeek V4 Flash", "anthropic", messages),
		},
	}
}()

// --- tencent ---
// Official docs, read 2026-12-05:
// https://cloud.tencent.com/document/product/1823/130078
// https://cloud.tencent.com/document/product/1823/130079
// https://cloud.tencent.com/document/product/1823/131173
var tencent = func() Definition {
	const origin = "https://tokenhub.tencentmaas.com"
	const base = origin + "/v1"
	const messages = origin
	const keys = "https://console.cloud.tencent.com/tokenhub/apikey"
	return Definition{
		ID: "tencent-tokenhub", Name: "Tencent Cloud TokenHub", Group: groupCloud,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_TENCENT",
		KeysURL:       keys,
		ModelCatalog:  true, CatalogURL: base + "/models", CatalogAuth: "bearer",
		endpoints: compatibleEndpoints(base, messages),
		Regions: []Region{
			{Name: "Guangzhou", Endpoints: compatibleEndpoints(base, messages), KeysURL: keys, catalogURL: base + "/models"},
			{Name: "Singapore", Endpoints: compatibleEndpoints("https://tokenhub-intl.tencentmaas.com/v1", "https://tokenhub-intl.tencentmaas.com"), KeysURL: keys, catalogURL: "https://tokenhub-intl.tencentmaas.com/v1/models"},
			{Name: "Guangzhou Token Plan", report: &reportSource{vendor: "tencent-tokenhub", product: "enterprise", region: "china"}, DefaultBillingMode: "subscription_quota", SubscriptionTerms: "https://cloud.tencent.com/document/product/1823/130659", Endpoints: compatibleEndpoints(origin+"/plan/v3", ""), catalogID: "tencent-token-plan"},
			{Name: "Singapore Token Plan", DefaultBillingMode: "subscription_quota", SubscriptionTerms: "https://cloud.tencent.com/document/product/1823/130659", Endpoints: compatibleEndpoints("https://tokenhub-intl.tencentmaas.com/plan/v3", ""), catalogID: "tencent-token-plan-intl"},
		},
		Deployments: []Deployment{
			suggested("tencent", "hy4", "Hy4", "openai-chat", base),
			suggested("tencent", "hy4", "Hy4", "anthropic", messages),
			suggested("tencent", "hy4", "Hy4", "openai-responses", base),
		},
	}
}()

// --- together ---
// Official docs, read 2026-12-05:
// https://docs.together.ai/docs/inference/openai-compatibility
// https://docs.together.ai/docs/inference/messages-api
// https://docs.together.ai/docs/inference/responses-api
// https://docs.together.ai/docs/api-keys-authentication
// https://github.com/togethercomputer/together-python/blob/main/src/together/resources/models.py
const (
	togetherOrigin = "https://api.together.ai"
	togetherBase   = togetherOrigin + "/v1"
	togetherModel  = "deepseek-ai/DeepSeek-V4.1-Flash-1017"
)

var together = Definition{
	ID: "togetherai", Name: "Together AI", Group: groupAggregator,
	CredentialEnv: "TOLLARCH_CHANNEL_KEY_TOGETHER",
	KeysURL:       "https://api.together.ai/settings/projects/~current/api-keys",
	ModelCatalog:  true, CatalogURL: togetherBase + "/models", CatalogAuth: "bearer",
	catalogArray: true,
	endpoints:    compatibleEndpoints(togetherBase, togetherOrigin),
	Deployments: []Deployment{
		suggested("together", togetherModel, "DeepSeek V4.1 Flash", "openai-chat", togetherBase),
		suggested("together", togetherModel, "DeepSeek V4.1 Flash", "openai-responses", togetherBase),
		suggested("together", togetherModel, "DeepSeek V4.1 Flash", "anthropic", togetherOrigin),
	},
}

// --- platforms_pack ---
// New synchronous platforms added under Backend SSOT (requiring zero frontend TS map edits):
// - ModelScope (魔搭社区 API-Inference)
// - Infini-AI GenStudio (无问芯穹)
// - StepFun (阶跃星辰: China, Global, Step Plan China, Step Plan Global)
// - NVIDIA NIM
// - Fireworks AI
// - Cerebras
// - SambaNova Cloud
// - Nebius Token Factory
// - Cohere

var modelscope = func() Definition {
	const base = "https://api-inference.modelscope.cn/v1"
	const keys = "https://modelscope.cn/my/myaccesstoken"
	return Definition{
		ID:            "modelscope",
		Name:          "ModelScope",
		DisplayNames:  map[string]string{"en": "ModelScope", "zh-CN": "魔搭社区 ModelScope"},
		Aliases:       []string{"魔搭", "魔搭社区", "modelscope", "alibaba", "ms"},
		Group:         groupAggregator,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_MODELSCOPE",
		KeysURL:       keys,
		ModelCatalog:  true,
		CatalogURL:    base + "/models",
		CatalogAuth:   "bearer",
		endpoints:     chatMessagesEndpoints(base, ""),
		Deployments: []Deployment{
			suggested("modelscope", "Qwen/Qwen3.8-27B", "Qwen 3.8 27B", "openai-chat", base),
		},
	}
}()

var infiniai = func() Definition {
	const base = "https://cloud.infini-ai.com/maas/v1"
	const keys = "https://cloud.infini-ai.com/iam/secret/key"
	return Definition{
		ID:            "infiniai",
		Name:          "Infini-AI",
		DisplayNames:  map[string]string{"en": "Infini-AI GenStudio", "zh-CN": "无问芯穹 Infini-AI"},
		Aliases:       []string{"无问芯穹", "芯穹", "infiniai", "infini-ai", "genstudio"},
		Group:         groupCloud,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_INFINIAI",
		KeysURL:       keys,
		ModelCatalog:  true,
		CatalogURL:    base + "/models",
		CatalogAuth:   "bearer",
		endpoints:     chatMessagesEndpoints(base, ""),
		Deployments: []Deployment{
			suggested("infiniai", "deepseek-v3.2", "DeepSeek V3.2", "openai-chat", base),
		},
	}
}()

var stepfun = func() Definition {
	const cnBase = "https://api.stepfun.com/v1"
	const globalBase = "https://api.stepfun.ai/v1"
	const cnPlanBase = "https://api.stepfun.com/step_plan/v1"
	const globalPlanBase = "https://api.stepfun.ai/step_plan/v1"
	const cnKeys = "https://platform.stepfun.com/interface-key"
	const globalKeys = "https://platform.stepfun.ai/interface-key"
	return Definition{
		ID:              "stepfun",
		Name:            "StepFun",
		DisplayNames:    map[string]string{"en": "StepFun", "zh-CN": "阶跃星辰 StepFun"},
		Aliases:         []string{"阶跃星辰", "阶跃", "跃问", "stepfun", "step"},
		FirstPartyStems: []string{"step"},
		Group:           groupVendor,
		CredentialEnv:   "TOLLARCH_CHANNEL_KEY_STEPFUN",
		KeysURL:         cnKeys,
		ModelCatalog:    true,
		CatalogURL:      cnBase + "/models",
		CatalogAuth:     "bearer",
		endpoints:       chatMessagesEndpoints(cnBase, ""),
		Regions: []Region{
			{
				Name:         "China",
				DisplayNames: map[string]string{"en": "China", "zh-CN": "中国内地"},
				Endpoints:    chatMessagesEndpoints(cnBase, ""),
				KeysURL:      cnKeys,
				catalogURL:   cnBase + "/models",
				catalogID:    "stepfun",
			},
			{
				Name:         "Global",
				DisplayNames: map[string]string{"en": "Global", "zh-CN": "全球"},
				Endpoints:    chatMessagesEndpoints(globalBase, ""),
				KeysURL:      globalKeys,
				catalogURL:   globalBase + "/models",
				catalogID:    "stepfun-ai",
			},
			{
				Name:               "Step Plan China",
				DisplayNames:       map[string]string{"en": "Step Plan (China)", "zh-CN": "Step 套餐（中国内地）"},
				DefaultBillingMode: "subscription_quota",
				SubscriptionTerms:  "https://platform.stepfun.com/docs/zh/agreement/step-plan", Restricted: true,
				Endpoints: chatMessagesEndpoints(cnPlanBase, ""),
				KeysURL:   cnKeys,
				catalogID: "stepfun-step-plan",
			},
			{
				Name:               "Step Plan Global",
				DisplayNames:       map[string]string{"en": "Step Plan (Global)", "zh-CN": "Step 套餐（全球）"},
				DefaultBillingMode: "subscription_quota",
				Endpoints:          chatMessagesEndpoints(globalPlanBase, ""),
				KeysURL:            globalKeys,
				catalogID:          "stepfun-ai-step-plan",
			},
		},
		Deployments: []Deployment{
			suggested("stepfun", "step-5", "Step 5", "openai-chat", cnBase),
		},
	}
}()

var nvidia = func() Definition {
	const base = "https://integrate.api.nvidia.com/v1"
	const keys = "https://build.nvidia.com/settings/api-keys"
	return Definition{
		ID:            "nvidia",
		Name:          "NVIDIA NIM",
		DisplayNames:  map[string]string{"en": "NVIDIA NIM", "zh-CN": "NVIDIA NIM"},
		Aliases:       []string{"英伟达", "nvidia", "nim", "build.nvidia"},
		Group:         groupCloud,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_NVIDIA",
		KeysURL:       keys,
		ModelCatalog:  true,
		CatalogURL:    base + "/models",
		CatalogAuth:   "bearer",
		endpoints:     chatMessagesEndpoints(base, ""),
		Deployments: []Deployment{
			suggested("nvidia", "moonshotai/kimi-k3.1-pro", "Kimi K3.1 Pro", "openai-chat", base),
		},
	}
}()

var fireworks = func() Definition {
	const base = "https://api.fireworks.ai/inference/v1"
	const keys = "https://fireworks.ai/account/api-keys"
	return Definition{
		ID:            "fireworks-ai",
		Name:          "Fireworks AI",
		DisplayNames:  map[string]string{"en": "Fireworks AI", "zh-CN": "Fireworks AI"},
		Aliases:       []string{"fireworks", "fireworks-ai", "fw"},
		Group:         groupAggregator,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_FIREWORKS",
		KeysURL:       keys,
		ModelCatalog:  true,
		CatalogURL:    base + "/models",
		CatalogAuth:   "bearer",
		endpoints:     compatibleEndpoints(base, ""),
		Deployments: []Deployment{
			suggested("fireworks", "accounts/fireworks/models/deepseek-v4p1-flash-1214", "DeepSeek V4.1 Flash", "openai-chat", base),
			suggested("fireworks", "accounts/fireworks/models/deepseek-v4p1-flash-1214", "DeepSeek V4.1 Flash", "openai-responses", base),
		},
	}
}()

var cerebras = func() Definition {
	const base = "https://api.cerebras.ai/v1"
	const keys = "https://cloud.cerebras.ai"
	return Definition{
		ID:            "cerebras",
		Name:          "Cerebras",
		DisplayNames:  map[string]string{"en": "Cerebras", "zh-CN": "Cerebras"},
		Aliases:       []string{"cerebras", "wafer-scale"},
		Group:         groupAggregator,
		CredentialEnv: "TOLLARCH_CHANNEL_KEY_CEREBRAS",
		KeysURL:       keys,
		ModelCatalog:  true,
		CatalogURL:    base + "/models",
		CatalogAuth:   "bearer",
		endpoints:     chatMessagesEndpoints(base, ""),
		Deployments: []Deployment{
			suggested("cerebras", "qwen-3.8-27b", "Qwen 3.8 27B", "openai-chat", base),
		},
	}
}()

// https://docs.sambanova.ai/docs/en/get-started/api-keys-urls
// https://docs.sambanova.ai/docs/en/models/sambacloud-models
var sambanova = func() Definition {
	const base = "https://api.sambanova.ai/v1"
	return Definition{
		ID: "sambanova", Name: "SambaNova Cloud", Group: groupAggregator,
		Aliases:         []string{"sambacloud", "samba nova"},
		FirstPartyStems: []string{"sambanova"},
		CredentialEnv:   "TOLLARCH_CHANNEL_KEY_SAMBANOVA",
		KeysURL:         "https://cloud.sambanova.ai/apis",
		ModelCatalog:    true, CatalogURL: base + "/models", CatalogAuth: "bearer",
		endpoints: chatMessagesEndpoints(base, ""),
		Regions: []Region{
			{Name: "Standard", Endpoints: chatMessagesEndpoints(base, ""), catalogURL: base + "/models"},
		},
		Deployments: []Deployment{
			suggested("sambanova", "MiniMax-M3.1-Flash", "MiniMax M3.1 Flash", "openai-chat", base),
		},
	}
}()

// https://docs.tokenfactory.nebius.com/api-reference/introduction
// https://docs.tokenfactory.nebius.com/api-reference/models/list-models
var nebius = func() Definition {
	const base = "https://api.tokenfactory.nebius.com/v1"
	return Definition{
		ID: "nebius", Name: "Nebius Token Factory", Group: groupAggregator,
		Aliases:         []string{"nebius ai studio", "tokenfactory"},
		FirstPartyStems: []string{"nebius"},
		CredentialEnv:   "TOLLARCH_CHANNEL_KEY_NEBIUS",
		KeysURL:         "https://tokenfactory.nebius.com/project/api-keys",
		ModelCatalog:    true, CatalogURL: base + "/models", CatalogAuth: "bearer",
		endpoints: chatMessagesEndpoints(base, ""),
		Regions: []Region{
			{Name: "Standard", Endpoints: chatMessagesEndpoints(base, ""), catalogURL: base + "/models"},
		},
		Deployments: []Deployment{
			suggested("nebius", "zai-org/GLM-5.3-Flash", "GLM 5.3 Flash", "openai-chat", base),
		},
	}
}()

var cohere = func() Definition {
	const base = "https://api.cohere.com/compatibility/v1"
	const keys = "https://dashboard.cohere.com/api-keys"
	return Definition{
		ID:              "cohere",
		Name:            "Cohere",
		DisplayNames:    map[string]string{"en": "Cohere", "zh-CN": "Cohere"},
		Aliases:         []string{"cohere", "command", "aya", "rerank", "embed"},
		FirstPartyStems: []string{"command", "c4ai-aya", "embed", "rerank"},
		Group:           groupVendor,
		CredentialEnv:   "TOLLARCH_CHANNEL_KEY_COHERE",
		KeysURL:         keys,
		ModelCatalog:    true,
		CatalogURL:      base + "/models",
		CatalogAuth:     "bearer",
		endpoints:       chatMessagesEndpoints(base, ""),
		Deployments: []Deployment{
			suggested("cohere", "command-a-plus-05-2026", "Command A Plus", "openai-chat", base),
		},
	}
}()

type ssotPresetMeta struct {
	zhName  string
	aliases []string
	stems   []string
}

var builtinSSOTMeta = map[string]ssotPresetMeta{
	"deepseek": {
		zhName:  "DeepSeek",
		aliases: []string{"深度求索", "deepseek"},
		stems:   []string{"deepseek"},
	},
	"openai": {
		zhName:  "OpenAI",
		aliases: []string{"openai", "chatgpt", "gpt"},
		stems:   []string{"gpt", "o1", "o3", "o4", "codex"},
	},
	"anthropic": {
		zhName:  "Anthropic",
		aliases: []string{"anthropic", "claude"},
		stems:   []string{"claude"},
	},
	"gemini": {
		zhName:  "Google Gemini",
		aliases: []string{"谷歌", "google", "gemini", "aistudio"},
		stems:   []string{"gemini"},
	},
	"qwen": {
		zhName:  "阿里云百炼",
		aliases: []string{"阿里云百炼", "百炼", "通义", "通义千问", "千问", "阿里", "阿里云", "dashscope", "bailian", "aliyun", "alibaba", "tongyi", "qwq"},
		stems:   []string{"qwen", "qwq"},
	},
	"openrouter": {
		zhName:  "OpenRouter",
		aliases: []string{"openrouter"},
	},
	"xai": {
		zhName:  "xAI",
		aliases: []string{"xai", "grok"},
		stems:   []string{"grok"},
	},
	"mistral": {
		zhName:  "Mistral",
		aliases: []string{"mistral", "codestral"},
		stems:   []string{"mistral", "codestral", "ministral", "magistral"},
	},
	"moonshotai-cn": {
		zhName:  "月之暗面 Kimi",
		aliases: []string{"月之暗面", "暗面", "moonshot", "kimi"},
		stems:   []string{"kimi", "moonshot"},
	},
	"minimax-cn": {
		zhName:  "MiniMax 稀宇",
		aliases: []string{"稀宇", "稀宇科技", "海螺", "minimax", "hailuo", "abab"},
		stems:   []string{"minimax"},
	},
	"groq": {
		zhName:  "Groq",
		aliases: []string{"groq"},
	},
	"volcengine": {
		zhName:  "火山方舟",
		aliases: []string{"火山方舟", "火山", "火山引擎", "豆包", "字节", "字节跳动", "doubao", "ark", "bytedance", "volces", "seed"},
		stems:   []string{"doubao", "seed"},
	},
	"tencent-tokenhub": {
		zhName:  "腾讯云 TokenHub",
		aliases: []string{"腾讯云", "腾讯", "混元", "hunyuan", "tencent", "tokenhub"},
		stems:   []string{"hy", "hunyuan"},
	},
	"qianfan": {
		zhName:  "百度智能云千帆",
		aliases: []string{"百度智能云千帆", "百度", "千帆", "文心", "文心一言", "ernie", "baidu", "baidubce"},
	},
	"siliconflow-cn": {
		zhName:  "硅基流动",
		aliases: []string{"硅基流动", "硅基", "siliconflow", "siliconcloud"},
	},
	"zhipuai": {
		zhName:  "智谱 AI",
		aliases: []string{"智谱", "智谱 AI", "智谱清言", "清言", "glm", "chatglm", "bigmodel", "zhipu", "zai"},
		stems:   []string{"glm", "chatglm"},
	},
	"togetherai": {
		zhName:  "Together AI",
		aliases: []string{"together", "togetherai"},
	},
	"azure": {
		zhName:  "Azure OpenAI",
		aliases: []string{"微软", "azure", "microsoft", "foundry"},
		stems:   []string{"gpt", "o1", "o3", "o4", "codex"},
	},
	"amazon-bedrock": {
		zhName:  "Amazon Bedrock",
		aliases: []string{"亚马逊", "aws", "bedrock", "amazon"},
	},
	"google-vertex": {
		zhName:  "Google Vertex AI",
		aliases: []string{"谷歌云", "vertex", "gcp", "google cloud"},
		stems:   []string{"gemini"},
	},
}

var builtinRegionDisplayNames = map[string]map[string]string{
	"Bailian China":        {"en": "Bailian Public (China)", "zh-CN": "百炼公有云（中国内地）"},
	"Bailian Global":       {"en": "Bailian Public (Singapore / Global)", "zh-CN": "百炼公有云（国际 / 新加坡）"},
	"Coding Plan China":    {"en": "Bailian Coding Plan (China)", "zh-CN": "百炼 Coding 套餐（中国内地）"},
	"Coding Plan Global":   {"en": "Bailian Coding Plan (Global)", "zh-CN": "百炼 Coding 套餐（国际）"},
	"China":                {"en": "China", "zh-CN": "中国内地"},
	"Global":               {"en": "Global", "zh-CN": "全球"},
	"Standard":             {"en": "Standard", "zh-CN": "标准端点"},
	"Coding Plan":          {"en": "Coding Plan", "zh-CN": "Coding 套餐"},
	"Guangzhou":            {"en": "Guangzhou", "zh-CN": "华南 1（广州）"},
	"Singapore":            {"en": "Singapore", "zh-CN": "新加坡"},
	"Guangzhou Token Plan": {"en": "Guangzhou Token Plan", "zh-CN": "广州 Token 套餐"},
	"Singapore Token Plan": {"en": "Singapore Token Plan", "zh-CN": "新加坡 Token 套餐"},
}

func withSSOTMetadata(defs []Definition) []Definition {
	for i := range defs {
		d := &defs[i]
		if len(d.DisplayNames) == 0 {
			zh := d.Name
			if meta, ok := builtinSSOTMeta[d.ID]; ok && meta.zhName != "" {
				zh = meta.zhName
			}
			d.DisplayNames = map[string]string{"en": d.Name, "zh-CN": zh}
		}
		if meta, ok := builtinSSOTMeta[d.ID]; ok {
			if len(d.Aliases) == 0 && len(meta.aliases) > 0 {
				d.Aliases = meta.aliases
			}
			if len(d.FirstPartyStems) == 0 && len(meta.stems) > 0 {
				d.FirstPartyStems = meta.stems
			}
		}
		for j := range d.Regions {
			r := &d.Regions[j]
			if len(r.DisplayNames) == 0 {
				if names, ok := builtinRegionDisplayNames[r.Name]; ok {
					r.DisplayNames = maps.Clone(names)
				} else {
					r.DisplayNames = map[string]string{"en": r.Name, "zh-CN": r.Name}
				}
			}
			if r.DefaultBillingMode == "" {
				r.DefaultBillingMode = "paygo"
			}
		}
	}
	return defs
}
