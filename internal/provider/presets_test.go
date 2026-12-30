package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestProviderPresetShape(t *testing.T) {
	seenID, seenEnv := map[string]bool{}, map[string]bool{}
	credentialName := regexp.MustCompile(`^TOLLARCH_CHANNEL_KEY_[A-Z0-9_]+$`)
	for _, d := range Presets() {
		t.Run(d.ID, func(t *testing.T) {
			if d.ID == "" || seenID[d.ID] {
				t.Errorf("missing or duplicate preset ID: %q", d.ID)
			}
			seenID[d.ID] = true
			if d.DisplayNames["en"] == "" || d.DisplayNames["zh-CN"] == "" {
				t.Errorf("preset %s missing SSOT display_names (en/zh-CN): %+v", d.ID, d.DisplayNames)
			}
			if d.CredentialEnv == "" {
				// 无共享环境变量的云预设（azure/bedrock/vertex）凭证按账号/项目密封，
				// 部署与区域都不得暴露环境变量，且保留变量名对资源地址也必须拒绝。
				reserved := reservedCredentialEnvName(d.ID)
				for _, deployment := range d.Deployments {
					if deployment.CredentialEnv != "" {
						t.Errorf("multi-tenant preset %s deployment %s must not expose a shared credential env: %q", d.ID, deployment.Label, deployment.CredentialEnv)
					}
				}
				for _, base := range d.endpoints {
					resolved := resolveTestTemplates(base)
					if err := CheckCredentialOrigin(reserved, resolved); !errors.Is(err, ErrCredentialOrigin) {
						t.Errorf("reserved env %s accepted %s: %v", reserved, resolved, err)
					}
				}
				for _, region := range d.Regions {
					if region.CredentialEnv != "" {
						t.Errorf("multi-tenant preset %s region %s must not expose a shared credential env: %q", d.ID, region.Name, region.CredentialEnv)
					}
				}
			} else {
				if seenEnv[d.CredentialEnv] || !credentialName.MatchString(d.CredentialEnv) {
					t.Errorf("invalid or duplicate credential reference: %q", d.CredentialEnv)
				}
				seenEnv[d.CredentialEnv] = true
			}
			switch d.Group {
			case "vendor", "cloud", "aggregator":
			default:
				t.Errorf("invalid group: %q", d.Group)
			}
			checkURL := func(raw string, keyLink bool) {
				u, err := url.Parse(resolveTestTemplates(raw))
				if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || (!keyLink && strings.Contains(raw, "#")) {
					t.Errorf("invalid preset URL: %q", raw)
				}
			}
			if d.KeysURL != "" {
				checkURL(d.KeysURL, true)
			}
			for _, region := range d.Regions {
				if region.DisplayNames["en"] == "" || region.DisplayNames["zh-CN"] == "" {
					t.Errorf("preset %s region %s missing SSOT display_names: %+v", d.ID, region.Name, region.DisplayNames)
				}
				if region.DefaultBillingMode != "paygo" && region.DefaultBillingMode != "subscription_quota" {
					t.Errorf("preset %s region %s invalid default_billing_mode: %q", d.ID, region.Name, region.DefaultBillingMode)
				}
				if d.CredentialEnv == "" {
					if region.CredentialEnv != "" {
						t.Errorf("sealed-only preset %s region %s changed credential reference: %s", d.ID, region.Name, region.CredentialEnv)
					}
				} else if maps.Equal(region.Endpoints, d.endpoints) {
					if region.CredentialEnv != d.CredentialEnv {
						t.Errorf("default region changed credential reference: %s", region.CredentialEnv)
					}
				} else {
					if seenEnv[region.CredentialEnv] || len(region.CredentialEnv) > 128 || !credentialName.MatchString(region.CredentialEnv) {
						t.Errorf("invalid or duplicate regional credential reference: %q", region.CredentialEnv)
					}
					seenEnv[region.CredentialEnv] = true
				}
				if region.Name == "" || len(region.Endpoints) == 0 {
					t.Errorf("incomplete region: %+v", region)
				}
				if region.KeysURL != "" {
					checkURL(region.KeysURL, true)
				}
				for _, base := range region.Endpoints {
					checkURL(base, false)
					if err := CheckCredentialOrigin(region.CredentialEnv, base); err != nil {
						t.Errorf("unregistered region endpoint %s: %v", base, err)
					}
					if supplier, _ := IdentifyEndpoint(base); supplier != d.ID {
						t.Errorf("region endpoint %s resolved to %s", base, supplier)
					}
				}
			}
			if d.ModelCatalog {
				checkURL(d.CatalogURL, false)
			}
			for _, base := range d.endpoints {
				checkURL(base, false)
			}
			for _, deployment := range d.Deployments {
				checkURL(deployment.BaseURL, false)
			}
		})
	}
}

// resolveTestTemplates 用固定夹具值替换全部官方模板占位符，模拟管理员填好资源后的地址。
func resolveTestTemplates(raw string) string {
	return strings.NewReplacer(
		"{workspace}", "test-workspace",
		"{region}", "us-east-1",
		"{location}", "us-central1",
		"{project}", "test-project-123456",
	).Replace(raw)
}

func TestPresetJSONPreservesCredentialRedaction(t *testing.T) {
	raw, err := json.Marshal(Presets())
	if err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"api_key", "sealed_secret", "v2:", "v1:"} {
		if strings.Contains(string(raw), value) {
			t.Errorf("preset JSON contains a reserved credential marker: %s", value)
		}
	}
}

func TestCatalogAliasStaysOnEndpointOrigin(t *testing.T) {
	for _, catalogURL := range []string{"http://api.example/v1/models", "https://other.example/v1/models", "https://api.example:444/v1/models"} {
		d := Definition{CatalogAuth: "bearer", CatalogURL: catalogURL, endpoints: map[string]string{"anthropic": "https://api.example/anthropic"}}
		if got, want := d.catalogURLForBase(d.endpoints["anthropic"]), "https://api.example/anthropic/models"; got != want {
			t.Errorf("catalog %s changes credential origin: got %s, want %s", catalogURL, got, want)
		}
	}
}

func TestHostedChatPresetCatalogCards(t *testing.T) {
	c := catalog.NewEmbedded()
	for _, tc := range []struct{ id, alias, model, name string }{
		{"sambanova", "sambacloud", "MiniMax-M3.1-Flash", "MiniMax-M3.1-Flash"},
		{"nebius", "nebius ai studio", "zai-org/GLM-5.3-Flash", "GLM-5.3-Flash"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			d, ok := Lookup(tc.id)
			if !ok || len(d.Deployments) == 0 {
				t.Fatalf("missing %s preset or suggestion", tc.id)
			}
			dep := d.Deployments[0]
			if !slices.Equal(d.FirstPartyStems, []string{tc.id}) {
				t.Errorf("third-party model families must not be promoted: %v", d.FirstPartyStems)
			}
			if d.Group != groupAggregator || !slices.Contains(d.Aliases, tc.alias) || dep.Model != tc.model {
				t.Fatalf("wrong provider metadata or suggestion: %s %v %s", d.Group, d.Aliases, dep.Model)
			}
			if r := d.regionForBase(dep.BaseURL); r == nil || r.DefaultBillingMode != "paygo" || r.CredentialEnv != dep.CredentialEnv {
				t.Fatalf("incorrect default billing or credential: %+v", r)
			}
			if got := CatalogURLForConnection(d.ID, dep.BaseURL); got != dep.BaseURL+"/models" {
				t.Errorf("catalog URL = %q", got)
			}
			supplier, entry := IdentifyEndpoint(dep.BaseURL)
			if supplier != tc.id || entry != tc.id {
				t.Fatalf("wrong origin match: (%q, %q)", supplier, entry)
			}
			card, ok := c.LookupCard(entry, dep.Model)
			if !ok || card.DisplayName != tc.name || card.Description == "" || card.DescriptionZH == "" ||
				card.ModelType != catalog.ModelTypeChat || card.ProtocolHint != dep.Protocol || card.PriceSource != catalog.PriceSourceCatalog {
				t.Errorf("expected a priced, bilingual chat card, got %+v", card)
			}
		})
	}
}

func TestVendorPresetCatalogAuth(t *testing.T) {
	for _, tc := range []struct {
		id, host, path, messagesBase, model string
		protocols                           []string
	}{
		{"xai", "api.x.ai", "/v1/models", "", "grok-4.7", []string{"openai-chat", "openai-responses"}},
		{"mistral", "api.mistral.ai", "/v1/models", "", "mistral-large-latest", []string{"openai-chat", "openai-responses"}},
		{"moonshotai-cn", "api.moonshot.cn", "/v1/models", "https://api.moonshot.cn/anthropic", "kimi-k3.1-pro", []string{"openai-chat", "openai-responses", "anthropic"}},
		{"minimax-cn", "api.minimax.cn", "/v1/models", "https://api.minimax.cn/anthropic", "MiniMax-M3.1-Flash", []string{"openai-chat", "openai-responses", "anthropic"}},
		{"groq", "api.groq.com", "/openai/v1/models", "", "openai/gpt-oss-20b", []string{"openai-chat", "openai-responses"}},
		{"volcengine", "ark.cn-beijing.volces.com", "/api/v3/models", "https://ark.cn-beijing.volces.com/api/compatible", "doubao-seed-2-1-pro-260915", []string{"openai-chat", "openai-responses", "anthropic"}},
		{"tencent-tokenhub", "tokenhub.tencentmaas.com", "/v1/models", "https://tokenhub.tencentmaas.com", "hy4", []string{"openai-chat", "openai-responses", "anthropic"}},
		{"qianfan", "qianfan.baidubce.com", "/v2/models", "https://qianfan.baidubce.com/anthropic", "deepseek-v3.2", []string{"openai-chat", "openai-responses", "anthropic"}},
		{"siliconflow-cn", "api.siliconflow.cn", "/v1/models", "https://api.siliconflow.cn", "deepseek-ai/DeepSeek-V4-Flash", []string{"openai-chat", "anthropic"}},
		{"togetherai", "api.together.ai", "/v1/models", "https://api.together.ai", "deepseek-ai/DeepSeek-V4.1-Flash-1017", []string{"openai-chat", "openai-responses", "anthropic"}},
		{"modelscope", "api-inference.modelscope.cn", "/v1/models", "", "Qwen/Qwen3.8-27B", []string{"openai-chat"}},
		{"infiniai", "cloud.infini-ai.com", "/maas/v1/models", "", "deepseek-v3.2", []string{"openai-chat"}},
		{"stepfun", "api.stepfun.com", "/v1/models", "", "step-5", []string{"openai-chat"}},
		{"nvidia", "integrate.api.nvidia.com", "/v1/models", "", "moonshotai/kimi-k3.1-pro", []string{"openai-chat"}},
		{"fireworks-ai", "api.fireworks.ai", "/inference/v1/models", "", "accounts/fireworks/models/deepseek-v4p1-flash-1214", []string{"openai-chat", "openai-responses"}},
		{"cerebras", "api.cerebras.ai", "/v1/models", "", "qwen-3.8-27b", []string{"openai-chat"}},
		{"sambanova", "api.sambanova.ai", "/v1/models", "", "MiniMax-M3.1-Flash", []string{"openai-chat"}},
		{"nebius", "api.tokenfactory.nebius.com", "/v1/models", "", "zai-org/GLM-5.3-Flash", []string{"openai-chat"}},
		{"cohere", "api.cohere.com", "/compatibility/v1/models", "", "command-a-plus-05-2026", []string{"openai-chat"}},
	} {
		t.Run(tc.id, func(t *testing.T) {
			d, ok := Lookup(tc.id)
			if !ok || !d.ModelCatalog {
				t.Fatalf("missing preset or catalog: %s", tc.id)
			}
			if len(d.endpoints) != len(tc.protocols) {
				t.Fatalf("protocols: %v; want %v", d.endpoints, tc.protocols)
			}
			for _, protocol := range tc.protocols {
				base := "https://" + tc.host + strings.TrimSuffix(tc.path, "/models")
				if protocol == "anthropic" {
					base = tc.messagesBase
				}
				if d.endpoints[protocol] != base || !slices.Contains(Endpoints(protocol), Endpoint{d.Name, base}) ||
					!slices.ContainsFunc(d.Deployments, func(dep Deployment) bool { return dep.Protocol == protocol && dep.BaseURL == base }) {
					t.Errorf("missing %s deployment or endpoint at %s", protocol, base)
				}
			}
			const key = "catalog-test-key"
			t.Setenv(d.CredentialEnv, key)
			catalogCalls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				catalogCalls++
				if r.Method != http.MethodGet || r.URL.RequestURI() != tc.path {
					t.Errorf("unexpected catalog request: %s %s", r.Method, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("x-api-key") != "" || r.Header.Get("api-key") != "" {
					t.Error("expected only the catalog Bearer credential")
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.id == "togetherai" && catalogCalls == 1 {
					fmt.Fprintf(w, `[{"id":%q}]`, tc.model)
				} else {
					fmt.Fprintf(w, `{"object":"list","data":[{"id":%q}]}`, tc.model)
				}
			}))
			defer srv.Close()
			do := func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
				if req.URL.Scheme != "https" || req.URL.Host != tc.host || req.URL.RequestURI() != tc.path || m.ProxyProfile != "direct" || m.Secret("api_key") != key {
					t.Fatalf("unexpected catalog target: %s via %s", req.URL, m.ProxyProfile)
				}
				if err := CheckCredentialOrigin(d.CredentialEnv, req.URL.String()); err != nil {
					t.Fatal(err)
				}
				loopback, err := http.NewRequestWithContext(req.Context(), req.Method, srv.URL+req.URL.RequestURI(), nil)
				if err != nil {
					return nil, err
				}
				loopback.Header = req.Header.Clone()
				return srv.Client().Do(loopback)
			}
			list, err := ListModels(context.Background(), tc.id, "direct", do)
			if err != nil || !slices.Equal(list.Models, []string{tc.model}) || list.Truncated {
				t.Fatalf("catalog: %+v, %v", list, err)
			}
			if tc.messagesBase != "" {
				list, err := ListModelsWithCredential(context.Background(), tc.id, "direct", key, tc.messagesBase+"/", do)
				if err != nil || !slices.Equal(list.Models, []string{tc.model}) || list.Truncated {
					t.Fatalf("catalog from Messages base: %+v, %v", list, err)
				}
				if got, want := d.catalogURLForBase("https://custom.example/anthropic"), "https://custom.example/anthropic/models"; got != want {
					t.Errorf("custom catalog URL = %q; want %q", got, want)
				}
			}
		})
	}
}

func TestRegionalModelDiscovery(t *testing.T) {
	for _, tc := range []struct{ provider, catalog, host, messages, env string }{
		{"moonshotai-cn", "moonshotai", "api.moonshot.ai", "/anthropic", "TOLLARCH_CHANNEL_KEY_MOONSHOT_GLOBAL"},
		{"minimax-cn", "minimax", "api.minimax.io", "/anthropic", "TOLLARCH_CHANNEL_KEY_MINIMAX_GLOBAL"},
		{"tencent-tokenhub", "tencent-tokenhub", "tokenhub-intl.tencentmaas.com", "", "TOLLARCH_CHANNEL_KEY_TENCENT_SINGAPORE"},
		{"siliconflow-cn", "siliconflow", "api.siliconflow.com", "", "TOLLARCH_CHANNEL_KEY_SILICONFLOW_GLOBAL"},
		{"stepfun", "stepfun-ai", "api.stepfun.ai", "/v1", "TOLLARCH_CHANNEL_KEY_STEPFUN_GLOBAL"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			const key = "regional-test-key"
			base := "https://" + tc.host + tc.messages
			d, _ := Lookup(tc.provider)
			t.Setenv(d.CredentialEnv, "default-test-key")
			t.Setenv(tc.env, "")
			_, err := ListModelsWithCredential(context.Background(), tc.provider, "direct", "", base,
				func(*manifest.Manifest, *http.Request) (*http.Response, error) {
					t.Fatal("regional discovery reached transport without a regional key")
					return nil, nil
				})
			if !errors.Is(err, ErrCatalogCredential) {
				t.Fatalf("missing regional key: %v", err)
			}
			t.Setenv(tc.env, key)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.RequestURI() != "/v1/models" || r.Header.Get("Authorization") != "Bearer "+key {
					t.Error("wrong regional catalog path or authorization")
				}
				fmt.Fprint(w, `{"data":[{"id":"example"}]}`)
			}))
			defer srv.Close()
			list, err := ListModelsWithCredential(context.Background(), tc.provider, "direct", "", base,
				func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
					if m.APIKeyEnv == nil || *m.APIKeyEnv != tc.env {
						t.Fatalf("expected regional credential %s", tc.env)
					}
					if req.URL.String() != "https://"+tc.host+"/v1/models" {
						t.Fatalf("regional catalog destination: %s", req.URL)
					}
					req = req.Clone(req.Context())
					req.URL, _ = url.Parse(srv.URL + req.URL.RequestURI())
					return srv.Client().Do(req)
				})
			if err != nil || !slices.Equal(list.Models, []string{"example"}) {
				t.Fatalf("regional model list: %+v, %v", list, err)
			}
			if supplier, catalog := IdentifyEndpoint(base); supplier != tc.provider || catalog != tc.catalog {
				t.Errorf("regional destination = %q, %q; want %q, %q", supplier, catalog, tc.provider, tc.catalog)
			}
		})
	}
}

func TestUndocumentedModelCatalogDoesNotSendRequest(t *testing.T) {
	for _, tc := range []struct{ id, base string }{
		{"volcengine", "https://ark.cn-beijing.volces.com/api/coding/v3"},
		{"volcengine", "https://ARK.cn-beijing.volces.com:443/api/coding/v3/"},
		{"tencent-tokenhub", "https://tokenhub-intl.tencentmaas.com/plan/v3"},
		{"qianfan", "https://qianfan.baidubce.com/v2/coding"},
		{"stepfun", "https://api.stepfun.com/step_plan/v1"},
	} {
		_, err := ListModelsWithCredential(context.Background(), tc.id, "direct", "test-key", tc.base,
			func(*manifest.Manifest, *http.Request) (*http.Response, error) {
				t.Fatal("discovery attempted an undocumented catalog")
				return nil, nil
			})
		if !errors.Is(err, ErrNoModelCatalog) {
			t.Errorf("%s %s: got %v; want ErrNoModelCatalog", tc.id, tc.base, err)
		}
	}
}

func TestPresetCredentialsRejectUnrelatedOrigins(t *testing.T) {
	// These consoles share the vendor's documented API origin.
	sharedConsole := map[string]string{
		"openrouter": "openrouter.ai",
		"togetherai": "api.together.ai",
		"infiniai":   "cloud.infini-ai.com",
	}
	for _, d := range Presets() {
		t.Run(d.ID, func(t *testing.T) {
			refs := map[string]bool{}
			if d.CredentialEnv != "" {
				refs[d.CredentialEnv] = true
			} else {
				// 保留的自然环境变量名对控制台及其他厂商来源一律拒绝。
				refs[reservedCredentialEnvName(d.ID)] = true
			}
			links := []string{d.KeysURL}
			for _, r := range d.Regions {
				if r.CredentialEnv != "" {
					refs[r.CredentialEnv] = true
				}
				links = append(links, r.KeysURL)
			}
			for ref := range refs {
				for _, link := range links {
					if link == "" {
						continue
					}
					u, err := url.Parse(link)
					if err != nil {
						t.Fatal(err)
					}
					if u.Hostname() == sharedConsole[d.ID] {
						continue
					}
					if err := CheckCredentialOrigin(ref, u.Scheme+"://"+u.Host); !errors.Is(err, ErrCredentialOrigin) {
						t.Errorf("%s accepted key console origin %s", ref, u.Host)
					}
				}
				for _, other := range Presets() {
					if other.ID == d.ID {
						continue
					}
					for _, deployment := range other.Deployments {
						base := strings.ReplaceAll(deployment.BaseURL, "{workspace}", "test-workspace")
						if err := CheckCredentialOrigin(ref, base); !errors.Is(err, ErrCredentialOrigin) {
							t.Errorf("%s accepted %s origin %s", ref, other.ID, base)
						}
					}
				}
				for _, r := range d.Regions {
					for _, base := range r.Endpoints {
						// Plans on the same HTTPS origin cannot be separated by origin checks.
						sameOrigin := false
						for _, own := range d.Regions {
							if own.CredentialEnv != ref {
								continue
							}
							for _, endpoint := range own.Endpoints {
								sameOrigin = sameOrigin || matchesHTTPSOrigin(base, endpoint)
							}
						}
						if !sameOrigin && !errors.Is(CheckCredentialOrigin(ref, base), ErrCredentialOrigin) {
							t.Errorf("%s accepted another region's origin %s", ref, base)
						}
					}
				}
			}
		})
	}
}

func TestAzurePresetCatalogAuthAndOriginBoundaries(t *testing.T) {
	d, ok := Lookup("azure")
	if !ok {
		t.Fatal("missing azure preset")
	}
	if d.Group != groupCloud || d.CredentialEnv != "" || !d.ModelCatalog || d.CatalogAuth != "api-key" ||
		d.CatalogURL != "https://{workspace}.openai.azure.com/openai/v1/models" {
		t.Fatalf("unexpected azure definition: %+v", d)
	}
	if len(d.endpoints) != 2 || d.endpoints["openai-chat"] != azureBase || d.endpoints["openai-responses"] != azureBase {
		t.Fatalf("unexpected azure endpoints: %+v", d.endpoints)
	}
	if _, hasAnthropic := d.endpoints["anthropic"]; hasAnthropic {
		t.Fatal("azure preset must not advertise an anthropic endpoint")
	}
	for _, dep := range d.Deployments {
		if dep.CredentialEnv != "" {
			t.Errorf("azure deployment %s has non-empty CredentialEnv %q", dep.Label, dep.CredentialEnv)
		}
	}

	// 未提供具体资源地址或传入非法/非 Azure 主机时，不得触发任何出站请求。
	for _, base := range []string{
		"",
		"https://{workspace}.openai.azure.com/openai/v1",
		"https://custom.example/openai/v1",
		"http://my-res.openai.azure.com/openai/v1",
		"https://a.b.openai.azure.com/openai/v1",
		"https://my-res.openai.azure.com:444/openai/v1",
		"https://ai.azure.com/openai/v1",
	} {
		_, err := ListModelsWithCredential(context.Background(), "azure", "direct", "azure-secret", base,
			func(*manifest.Manifest, *http.Request) (*http.Response, error) {
				t.Fatalf("unexpected egress for azure base %q", base)
				return nil, nil
			})
		if !errors.Is(err, ErrNoModelCatalog) {
			t.Errorf("azure base %q: got %v; want ErrNoModelCatalog", base, err)
		}
	}

	// 有效 Azure 资源地址必须携带 api-key 请求头，且不得附带 Authorization 或 x-api-key。
	const key = "azure-catalog-test-key"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.RequestURI() != "/openai/v1/models" {
			t.Errorf("unexpected azure catalog request: %s %s", r.Method, r.URL)
		}
		if r.Header.Get("api-key") != key || r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Errorf("unexpected azure catalog headers: api-key=%q auth=%q x-api-key=%q",
				r.Header.Get("api-key"), r.Header.Get("Authorization"), r.Header.Get("x-api-key"))
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"object":"list","data":[{"id":"gpt-5.2"}]}`)
	}))
	defer srv.Close()

	for _, validBase := range []string{
		"https://my-res.openai.azure.com/openai/v1/",
		"https://my-res.openai.azure.com",
	} {
		list, err := ListModelsWithCredential(context.Background(), "azure", "direct", key, validBase,
			func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
				if req.URL.String() != "https://my-res.openai.azure.com/openai/v1/models" || m.ProxyProfile != "direct" || m.Secret("api_key") != key {
					t.Fatalf("unexpected azure catalog target: %s via %s", req.URL, m.ProxyProfile)
				}
				loopback, err := http.NewRequestWithContext(req.Context(), req.Method, srv.URL+req.URL.RequestURI(), nil)
				if err != nil {
					return nil, err
				}
				loopback.Header = req.Header.Clone()
				return srv.Client().Do(loopback)
			})
		if err != nil || !slices.Equal(list.Models, []string{"gpt-5.2"}) || list.Truncated {
			t.Fatalf("azure catalog result for %s: %+v, err=%v", validBase, list, err)
		}
	}
}

func TestGeminiNativeEndpointAndOrigin(t *testing.T) {
	d, ok := Lookup("gemini")
	if !ok {
		t.Fatal("missing gemini preset")
	}
	if d.CatalogURL != geminiBase+"/models" || d.CatalogAuth != "bearer" || d.catalogIDPrefix != "models/" {
		t.Fatalf("unexpected default gemini catalog config: %+v", d)
	}
	if d.endpoints["openai-chat"] != geminiBase || d.endpoints["gemini"] != geminiNativeBase {
		t.Fatalf("unexpected gemini endpoints: %+v", d.endpoints)
	}
	if !slices.Contains(Endpoints("gemini"), Endpoint{Provider: d.Name, BaseURL: geminiNativeBase}) {
		t.Fatalf("Endpoints(gemini) missing native endpoint: %+v", Endpoints("gemini"))
	}
	if supplier, catalog := IdentifyEndpoint(geminiNativeBase); supplier != "gemini" || catalog != "google" {
		t.Fatalf("IdentifyEndpoint(%q) = (%q, %q); want (gemini, google)", geminiNativeBase, supplier, catalog)
	}
	if err := CheckCredentialOrigin(d.CredentialEnv, geminiNativeBase+"/models"); err != nil {
		t.Fatalf("CheckCredentialOrigin rejected native gemini endpoint: %v", err)
	}
}
