package provider

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/manifest"
)

func catalogResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestModelCatalogUsesProviderEndpointAndCredential(t *testing.T) {
	for _, tt := range []struct{ id, host, path, model, expected string }{
		{"deepseek", "api.deepseek.com", "/models", "deepseek-chat", "deepseek-chat"},
		{"openai", "api.openai.com", "/v1/models", "gpt-example", "gpt-example"},
		{"anthropic", "api.anthropic.com", "/v1/models", "claude-example", "claude-example"},
		{"openrouter", "openrouter.ai", "/api/v1/models/user", "vendor/example", "vendor/example"},
		{"gemini", "generativelanguage.googleapis.com", "/v1beta/openai/models", "models/gemini-example", "gemini-example"},
	} {
		t.Run(tt.id, func(t *testing.T) {
			vendor, _ := Lookup(tt.id)
			t.Setenv(vendor.CredentialEnv, "fixture-"+tt.id)
			list, err := ListModels(context.Background(), tt.id, "OFFICE", func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
				if r.Method != "GET" || r.URL.Scheme != "https" || r.URL.Host != tt.host || r.URL.Path != tt.path || m.ProxyProfile != "OFFICE" {
					t.Fatalf("unexpected model catalog route: %s %s via %s", r.Method, r.URL, m.ProxyProfile)
				}
				if _, ok := r.Context().Deadline(); !ok {
					t.Fatal("missing catalog deadline")
				}
				if tt.id == "anthropic" {
					if r.Header.Get("x-api-key") != "fixture-anthropic" || r.Header.Get("anthropic-version") == "" || r.Header.Get("Authorization") != "" || r.URL.Query().Get("limit") != strconv.Itoa(maxCatalogModels) {
						t.Fatal("wrong Claude catalog authentication or pagination")
					}
				} else if r.Header.Get("Authorization") != "Bearer fixture-"+tt.id || r.Header.Get("x-api-key") != "" {
					t.Fatal("wrong bearer credential")
				}
				return catalogResponse(200, fmt.Sprintf(`{"data":[{"id":%q},{"id":%q}]}`, tt.model, tt.model)), nil
			})
			if err != nil || len(list.Models) != 1 || list.Models[0] != tt.expected || list.Truncated {
				t.Fatalf("catalog: %+v %v", list, err)
			}
		})
	}
}

func TestModelCatalogBoundsAndErrors(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_ANTHROPIC", "offline-test")
	for _, tt := range []struct {
		name             string
		status           int
		body             string
		truncated, valid bool
	}{
		{"empty", 200, `{"data":[]}`, false, true},
		{"more", 200, `{"data":[{"id":"foo"}],"has_more":true}`, true, true},
		{"more token", 200, `{"data":[{"id":"foo"}],"nextPageToken":"public-cursor"}`, true, true},
		{"forbidden", 403, "private diagnostic", false, false},
		{"temporary", 429, "private diagnostic", false, false},
		{"malformed", 200, `{"error":"private diagnostic"}`, false, false},
		{"not object", 200, "null", false, false},
		{"oversized", 200, strings.Repeat("a", maxCatalogBytes+1), false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			list, err := ListModels(context.Background(), "anthropic", "direct", func(*manifest.Manifest, *http.Request) (*http.Response, error) {
				return catalogResponse(tt.status, tt.body), nil
			})
			if (err == nil) != tt.valid || list.Truncated != tt.truncated || (err != nil && strings.Contains(err.Error(), "private diagnostic")) {
				t.Fatalf("%+v %v", list, err)
			}
		})
	}
	var ids strings.Builder
	for i := 0; i <= maxCatalogModels; i++ {
		if i > 0 {
			ids.WriteString(",")
		}
		fmt.Fprintf(&ids, `{"id":"model-%d"}`, i)
	}
	list, err := ListModels(context.Background(), "anthropic", "direct", func(*manifest.Manifest, *http.Request) (*http.Response, error) {
		return catalogResponse(200, `{"data":[`+ids.String()+`]}`), nil
	})
	if err != nil || len(list.Models) != maxCatalogModels || !list.Truncated {
		t.Fatalf("incorrect model limit: %d %v %v", len(list.Models), list.Truncated, err)
	}
}

func TestModelCatalogRequiresFixedPresetAndCredentials(t *testing.T) {
	t.Setenv("TOLLARCH_CHANNEL_KEY_DEEPSEEK", "")
	for _, tt := range []struct {
		id  string
		err error
	}{{"deepseek", ErrCatalogCredential}, {"qwen", ErrNoModelCatalog}, {"custom", ErrNoModelCatalog}} {
		_, err := ListModels(context.Background(), tt.id, "direct", func(*manifest.Manifest, *http.Request) (*http.Response, error) {
			t.Fatal("unexpected upstream request")
			return nil, nil
		})
		if !errors.Is(err, tt.err) {
			t.Errorf("%s: %v", tt.id, err)
		}
	}
}

func TestGeminiNativeModelCatalogDiscovery(t *testing.T) {
	const key = "gemini-native-catalog-marker-key"
	t.Setenv("TOLLARCH_CHANNEL_KEY_GEMINI", key)

	t.Run("header auth filtering prefix strip and pagination", func(t *testing.T) {
		list, err := ListModelsWithCredential(context.Background(), "gemini", "direct", "", geminiNativeBase+"/", func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
			if r.Method != http.MethodGet || r.URL.Scheme != "https" || r.URL.Host != "generativelanguage.googleapis.com" || r.URL.Path != "/v1beta/models" {
				t.Fatalf("unexpected native gemini catalog URL: %s %s", r.Method, r.URL)
			}
			if r.Header.Get("x-goog-api-key") != key || r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
				t.Fatalf("unexpected native gemini headers: x-goog-api-key=%q Authorization=%q x-api-key=%q",
					r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization"), r.Header.Get("x-api-key"))
			}
			if r.URL.Query().Get("pageSize") != strconv.Itoa(maxCatalogModels) || r.URL.Query().Has("key") || strings.Contains(r.URL.RawQuery, key) {
				t.Fatalf("unexpected native gemini query: %q", r.URL.RawQuery)
			}
			if m.ProxyProfile != "direct" {
				t.Fatalf("unexpected proxy profile: %q", m.ProxyProfile)
			}
			return catalogResponse(http.StatusOK, `{
				"models": [
					{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent","countTokens"]},
					{"name":"models/text-embedding-004","supportedGenerationMethods":["embedContent"]},
					{"name":"models/gemini-untagged"},
					{"name":"models/gemini-empty-methods","supportedGenerationMethods":[]},
					{"name":"models/gemini-2.5-pro","supportedGenerationMethods":["generateContent"]}
				],
				"nextPageToken":"page-2"
			}`), nil
		})
		want := []string{"gemini-2.5-pro", "gemini-untagged", "gemini-empty-methods"}
		if err != nil || !slices.Equal(list.Models, want) || !list.Truncated {
			t.Fatalf("native catalog = %+v, err=%v; want models=%v truncated=true", list, err, want)
		}
	})

	t.Run("uppercase host and default 443 port stays native", func(t *testing.T) {
		list, err := ListModelsWithCredential(context.Background(), "gemini", "direct", "", "https://GENERATIVELANGUAGE.GOOGLEAPIS.COM:443/v1beta", func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/v1beta/models" || r.Header.Get("x-goog-api-key") != key || r.Header.Get("Authorization") != "" || r.URL.Query().Get("pageSize") != strconv.Itoa(maxCatalogModels) || r.URL.Query().Has("key") {
				t.Fatalf("unexpected uppercase/:443 native catalog request: %s goog=%q auth=%q query=%q", r.URL, r.Header.Get("x-goog-api-key"), r.Header.Get("Authorization"), r.URL.RawQuery)
			}
			return catalogResponse(http.StatusOK, `{"models":[{"name":"models/gemini-2.5-flash","supportedGenerationMethods":["generateContent"]}]}`), nil
		})
		if err != nil || !slices.Equal(list.Models, []string{"gemini-2.5-flash"}) || list.Truncated {
			t.Fatalf("uppercase/:443 native catalog = %+v, err=%v", list, err)
		}
	})

	t.Run("openai compat base stays bearer and data envelope", func(t *testing.T) {
		list, err := ListModelsWithCredential(context.Background(), "gemini", "direct", key, geminiBase, func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
			if r.URL.Path != "/v1beta/openai/models" || r.Header.Get("Authorization") != "Bearer "+key || r.Header.Get("x-goog-api-key") != "" || r.URL.RawQuery != "" {
				t.Fatalf("unexpected compat catalog request: %s auth=%q goog=%q", r.URL, r.Header.Get("Authorization"), r.Header.Get("x-goog-api-key"))
			}
			return catalogResponse(http.StatusOK, `{"data":[{"id":"models/gemini-compat"}]}`), nil
		})
		if err != nil || !slices.Equal(list.Models, []string{"gemini-compat"}) || list.Truncated {
			t.Fatalf("compat catalog = %+v, err=%v", list, err)
		}
	})

	t.Run("invalid id and truncation bounds", func(t *testing.T) {
		if _, err := ListModelsWithCredential(context.Background(), "gemini", "direct", key, geminiNativeBase, func(*manifest.Manifest, *http.Request) (*http.Response, error) {
			return catalogResponse(http.StatusOK, `{"models":[{"name":"models/bad id","supportedGenerationMethods":["generateContent"]}]}`), nil
		}); err == nil {
			t.Fatal("expected error for invalid model ID")
		}

		if _, err := ListModelsWithCredential(context.Background(), "gemini", "direct", key, geminiNativeBase, func(*manifest.Manifest, *http.Request) (*http.Response, error) {
			return catalogResponse(http.StatusOK, `{"error":{"message":"bad"}}`), nil
		}); err == nil {
			t.Fatal("expected error for missing models array")
		}

		var items strings.Builder
		for i := 0; i <= maxCatalogModels; i++ {
			if i > 0 {
				items.WriteString(",")
			}
			fmt.Fprintf(&items, `{"name":"models/gemini-%d","supportedGenerationMethods":["generateContent"]}`, i)
		}
		list, err := ListModelsWithCredential(context.Background(), "gemini", "direct", key, geminiNativeBase, func(*manifest.Manifest, *http.Request) (*http.Response, error) {
			return catalogResponse(http.StatusOK, `{"models":[`+items.String()+`]}`), nil
		})
		if err != nil || len(list.Models) != maxCatalogModels || !list.Truncated {
			t.Fatalf("native truncation = len:%d truncated:%v err:%v", len(list.Models), list.Truncated, err)
		}
	})
}
