package provider

import (
	"errors"
	"testing"
)

func TestPresetCredentialsMatchRegistryOrigins(t *testing.T) {
	for _, vendor := range Presets() {
		for _, deployment := range vendor.Deployments {
			base := resolveTestTemplates(deployment.BaseURL)
			if vendor.CredentialEnv == "" {
				// 不提供共享环境变量的云预设（azure/bedrock/vertex）必须通过 IdentifyEndpoint 识别且拒绝保留变量名。
				if supplier, catalog := IdentifyEndpoint(base); supplier != vendor.ID || catalog != vendor.ID {
					t.Errorf("registered origin for %s resolved to (%q, %q)", vendor.ID, supplier, catalog)
				}
				if err := CheckCredentialOrigin(reservedCredentialEnvName(vendor.ID), base); !errors.Is(err, ErrCredentialOrigin) {
					t.Errorf("%s accepted %s origin %s: %v", reservedCredentialEnvName(vendor.ID), vendor.ID, base, err)
				}
				continue
			}
			if err := CheckCredentialOrigin(vendor.CredentialEnv, base); err != nil {
				t.Errorf("registered origin for %s: %v", vendor.ID, err)
			}
		}
		if vendor.CredentialEnv == "" {
			if err := CheckCredentialOrigin(reservedCredentialEnvName(vendor.ID), "https://custom.example.invalid"); !errors.Is(err, ErrCredentialOrigin) {
				t.Errorf("%s accepted an unrelated origin: %v", reservedCredentialEnvName(vendor.ID), err)
			}
			continue
		}
		if err := CheckCredentialOrigin(vendor.CredentialEnv, "https://custom.example.invalid"); !errors.Is(err, ErrCredentialOrigin) {
			t.Errorf("%s accepted an unrelated origin", vendor.ID)
		}
	}
	if err := CheckCredentialOrigin("TOLLARCH_CHANNEL_KEY_PRIMARY", "http://localhost:3000/v1"); err != nil {
		t.Errorf("operator's custom credential: %v", err)
	}
}

func TestPresetOriginBoundaries(t *testing.T) {
	for _, tt := range []struct {
		key, url string
		ok       bool
	}{
		{"SAMBANOVA", "https://api.sambanova.ai/v1", true},
		{"SAMBANOVA", "https://api.sambanova.ai.example.invalid/v1", false},
		{"NEBIUS", "https://api.tokenfactory.nebius.com/v1", true},
		{"NEBIUS", "https://api.studio.nebius.ai/v1", false},
		{"OPENAI", "https://API.OPENAI.COM:443/v1", true},
		{"OPENAI", "http://api.openai.com/v1", false},
		{"OPENAI", "https://api.openai.com:444/v1", false},
		{"OPENAI", "https://api.deepseek.com", false},
		{"OPENAI", "https://api.openai.com.example.invalid/v1", false},
		{"QWEN", "https://workspace-1.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", true},
		{"QWEN", "https://workspace-2.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", true},
		{"QWEN", "https://cn-beijing.maas.aliyuncs.com", false},
		{"QWEN", "https://a.b.cn-beijing.maas.aliyuncs.com", false},
		{"QWEN", "https://a.cn-shanghai.maas.aliyuncs.com", false},
		{"QWEN", "https://-invalid.cn-beijing.maas.aliyuncs.com", false},
		{"QWEN", "https://invalid_.cn-beijing.maas.aliyuncs.com", false},
	} {
		if got := CheckCredentialOrigin("TOLLARCH_CHANNEL_KEY_"+tt.key, tt.url) == nil; got != tt.ok {
			t.Errorf("%s at %s: accepted=%v want %v", tt.key, tt.url, got, tt.ok)
		}
	}
}

func TestAzureOriginIdentificationAndSharedEnvRejection(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://my-res.openai.azure.com/openai/v1", true},
		{"https://MY-RES.OPENAI.AZURE.COM:443/openai/v1", true},
		{"https://a.openai.azure.com/openai/v1/chat/completions", true},
		{"https://res-01.openai.azure.com/openai/v1/responses", true},
		{"https://{workspace}.openai.azure.com/openai/v1", false},
		{"http://my-res.openai.azure.com/openai/v1", false},
		{"https://my-res.openai.azure.com:444/openai/v1", false},
		{"https://user@my-res.openai.azure.com/openai/v1", false},
		{"https://a.b.openai.azure.com/openai/v1", false},
		{"https://openai.azure.com/openai/v1", false},
		{"https://ai.azure.com/", false},
		{"https://my-res.openai.azure.com.evil.example/openai/v1", false},
		{"https://-bad.openai.azure.com/openai/v1", false},
		{"https://bad_.openai.azure.com/openai/v1", false},
		{"https://m\u00fc.openai.azure.com/openai/v1", false},
	} {
		supplier, catalog := IdentifyEndpoint(tc.url)
		got := supplier == "azure" && catalog == "azure"
		if got != tc.want {
			t.Errorf("IdentifyEndpoint(%q) = (%q, %q); want azure=%v", tc.url, supplier, catalog, tc.want)
		}
		// 无论地址是否属于合法 Azure 资源，保留变量 TOLLARCH_CHANNEL_KEY_AZURE 一律拒绝。
		if err := CheckCredentialOrigin("TOLLARCH_CHANNEL_KEY_AZURE", tc.url); !errors.Is(err, ErrCredentialOrigin) {
			t.Errorf("CheckCredentialOrigin(TOLLARCH_CHANNEL_KEY_AZURE, %q) = %v; want ErrCredentialOrigin", tc.url, err)
		}
	}
	// 空环境变量名（如密文库通道或无密钥通道）不得被误注册为受限保留变量。
	for _, u := range []string{"https://my-res.openai.azure.com/openai/v1", "http://localhost:3000/v1"} {
		if err := CheckCredentialOrigin("", u); err != nil {
			t.Errorf("CheckCredentialOrigin(\"\", %q) = %v; want nil", u, err)
		}
	}
}
