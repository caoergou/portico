package provider

import (
	"net/url"
	"strings"
)

// 官方文档，核实于 2026-12-07：
// https://learn.microsoft.com/en-us/azure/foundry/openai/api-version-lifecycle
// https://learn.microsoft.com/en-us/azure/foundry/openai/how-to/responses
// Azure OpenAI v1 API 使用 https://{workspace}.openai.azure.com/openai/v1 作为基础地址，
// 静态资源密钥通过 api-key 请求头传递（不发送 Authorization: Bearer）。
// 每个 {workspace} 对应独立租户资源，因此不提供跨资源的共享环境变量凭证。
const azureBase = "https://{workspace}.openai.azure.com/openai/v1"

var azure = Definition{
	ID:            "azure",
	Name:          "Azure OpenAI",
	Group:         groupCloud,
	KeysURL:       "https://ai.azure.com/",
	CredentialEnv: "",
	ModelCatalog:  true,
	CatalogURL:    azureBase + "/models",
	CatalogAuth:   "api-key",
	directory:     azureDirectory{},
	keyHeader:     "api-key",
	endpoints: map[string]string{
		"openai-chat":      azureBase,
		"openai-responses": azureBase,
	},
	Deployments: []Deployment{
		azureSuggested("gpt-5.2", "GPT-5.2", "openai-chat"),
		azureSuggested("gpt-5.2", "GPT-5.2", "openai-responses"),
	},
}

// azureSuggested 构造不绑定共享环境变量的 Azure OpenAI 推荐部署，避免跨资源复凭。
func azureSuggested(model, label, protocol string) Deployment {
	d := suggested("azure", model, label, protocol, azureBase)
	d.CredentialEnv = ""
	return d
}

type azureDirectory struct{ compatibleDirectory }

// Azure OpenAI 仅允许向经校验的官方单标签资源源发起目录发现，防止凭证发往非官方主机。
func (azureDirectory) address(d Definition, baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if !d.matchesOfficialOrigin(base) {
		return ""
	}
	if u, err := url.Parse(base); err == nil && strings.TrimRight(u.Path, "/") == "" {
		u.Path = "/openai/v1/models"
		return u.String()
	}
	return catalogURLForOverride(base, d.CatalogAuth)
}
