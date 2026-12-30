package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

func qwenPage(total int, models ...string) string {
	var b strings.Builder
	fmt.Fprintf(&b, `{"output":{"total":%d,"models":[`, total)
	for i, m := range models {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"model":%q,"name":"Display %s","capabilities":["TG","Reasoning"],"features":["function-calling","web-search"],"model_info":{"context_window":131072,"max_input_tokens":129024,"max_output_tokens":8192},"inference_metadata":{"request_modality":["text","image"],"response_modality":["text"]}}`, m, m)
	}
	b.WriteString(`]}}`)
	return b.String()
}

func TestQwenCatalogPaginatesWholeAccountDirectory(t *testing.T) {
	const key = "fixture-qwen-key"
	var pages []string
	do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
		if r.URL.Scheme != "https" || r.URL.Host != "ws-demo.cn-beijing.maas.aliyuncs.com" || r.URL.Path != "/api/v1/models" {
			t.Fatalf("unexpected qwen catalog route: %s", r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer "+key {
			t.Fatal("qwen catalog must use bearer auth")
		}
		if r.URL.Query().Get("page_size") != "20" {
			t.Fatalf("page_size: %s", r.URL.Query().Get("page_size"))
		}
		pageNo, _ := strconv.Atoi(r.URL.Query().Get("page_no"))
		pages = append(pages, r.URL.Query().Get("page_no"))
		switch pageNo {
		case 1:
			return catalogResponse(200, qwenPage(3, "qwen-plus", "qwen-max")), nil
		case 2:
			return catalogResponse(200, qwenPage(3, "qwen-turbo")), nil
		default:
			t.Fatalf("pagination did not stop at output.total: page %d", pageNo)
			return nil, nil
		}
	}
	list, err := ListModelsWithCredential(context.Background(), "qwen", "direct", key,
		"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", do)
	if err != nil {
		t.Fatal(err)
	}
	if len(list.Models) != 3 || list.Models[0] != "qwen-plus" || list.Models[2] != "qwen-turbo" || list.Truncated {
		t.Fatalf("full directory: %+v", list)
	}
	if len(pages) != 2 || pages[0] != "1" || pages[1] != "2" {
		t.Fatalf("page_no must start at 1 and advance: %v", pages)
	}
	card, ok := list.Cards["qwen-plus"]
	if !ok || card.Name != "Display qwen-plus" || card.Context != 131072 || card.MaxOutput != 8192 {
		t.Fatalf("live card metadata: %+v", card)
	}
	if card.Reasoning == nil || !*card.Reasoning || card.ToolCall == nil || !*card.ToolCall || card.WebSearch == nil || !*card.WebSearch {
		t.Fatalf("capabilities/features mapping: %+v", card)
	}
	if card.StructuredOutput == nil || *card.StructuredOutput {
		t.Fatalf("absent feature must be known false when the features list is present: %+v", card)
	}
	if len(card.InputModalities) != 2 || card.InputModalities[1] != "image" || len(card.OutputModalities) != 1 {
		t.Fatalf("modality mapping: %+v", card)
	}
	if card.Retired {
		t.Fatal("a model without inference_offline_info is not retired")
	}
}

func TestQwenCatalogMarksOfflineModelsRetiredAndKeepsUnknown(t *testing.T) {
	do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
		return catalogResponse(200, `{"output":{"total":2,"models":[
			{"model":"qwen-old","inference_offline_info":{"offline_time":"2026-11-01T00:00:00Z"}},
			{"model":"qwen-new"}
		]}}`), nil
	}
	list, err := ListModelsWithCredential(context.Background(), "qwen", "direct", "k",
		"https://ws-demo.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", do)
	if err != nil || len(list.Models) != 2 {
		t.Fatalf("singapore directory: %+v %v", list, err)
	}
	old := list.Cards["qwen-old"]
	if !old.Retired || old.OfflineAt != "2026-11-01T00:00:00Z" {
		t.Fatalf("offline info must mark retired: %+v", old)
	}
	fresh := list.Cards["qwen-new"]
	if fresh.Retired || fresh.Reasoning != nil || fresh.ToolCall != nil || fresh.Context != 0 {
		t.Fatalf("unstated metadata stays unknown: %+v", fresh)
	}
}

func TestQwenCatalogTruncationAndErrorBounds(t *testing.T) {
	t.Run("total_beyond_cap_truncates", func(t *testing.T) {
		do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
			pageNo, _ := strconv.Atoi(r.URL.Query().Get("page_no"))
			var b strings.Builder
			b.WriteString(`{"output":{"total":5000,"models":[`)
			for i := 0; i < 20; i++ {
				if i > 0 {
					b.WriteString(",")
				}
				fmt.Fprintf(&b, `{"model":"m-%d-%d"}`, pageNo, i)
			}
			b.WriteString(`]}}`)
			return catalogResponse(200, b.String()), nil
		}
		synctest.Test(t, func(t *testing.T) {
			list, err := ListModelsWithCredential(context.Background(), "qwen", "direct", "k",
				"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", do)
			if err != nil || len(list.Models) != maxCatalogModels || !list.Truncated {
				t.Fatalf("cap: %d truncated=%t err=%v", len(list.Models), list.Truncated, err)
			}
		})
	})
	t.Run("denied_credential", func(t *testing.T) {
		do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
			return catalogResponse(401, `{"error":"secret-marker"}`), nil
		}
		_, err := ListModelsWithCredential(context.Background(), "qwen", "direct", "k",
			"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", do)
		if err == nil || strings.Contains(err.Error(), "secret-marker") {
			t.Fatalf("denied catalog must redact: %v", err)
		}
	})
	t.Run("invalid_page_shape", func(t *testing.T) {
		do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
			return catalogResponse(200, `{"data":[]}`), nil
		}
		_, err := ListModelsWithCredential(context.Background(), "qwen", "direct", "k",
			"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", do)
		if err == nil {
			t.Fatal("a non-qwen page shape must fail, not read as empty success")
		}
	})
}

func TestQwenCatalogURLsStayOnWorkspaceOrigin(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1", "https://ws-demo.cn-beijing.maas.aliyuncs.com/api/v1/models"},
		{"https://ws-demo.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", "https://ws-demo.ap-southeast-1.maas.aliyuncs.com/api/v1/models"},
		{"https://ws-demo.cn-beijing.maas.aliyuncs.com/apps/anthropic", "https://ws-demo.cn-beijing.maas.aliyuncs.com/api/v1/models"},
		{"https://evil.example.test/compatible-mode/v1", ""},
		{"https://cn-beijing.maas.aliyuncs.com/compatible-mode/v1", ""},
	} {
		if got := CatalogURLForConnection("qwen", tc.base); got != tc.want {
			t.Errorf("CatalogURLForConnection(%q) = %q; want %q", tc.base, got, tc.want)
		}
	}
	if got := CatalogOverrideForConnection("qwen", "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"); got == "" {
		t.Error("workspace template must force the connection base override")
	}
	if got := CatalogOverrideForConnection("openai", "https://api.openai.com/v1"); got != "" {
		t.Errorf("standard preset keeps its official catalog URL: %q", got)
	}
	if got := CatalogOverrideForConnection("custom-relay", "https://relay.example.test/v1"); got != "https://relay.example.test/v1" {
		t.Errorf("custom compatible discovery must use the connection base: %q", got)
	}
}

func TestZhipuRegionalCatalogDiscovery(t *testing.T) {
	for _, tc := range []struct{ name, base, catalogPath string }{
		{"standard", "https://open.bigmodel.cn/api/paas/v4", "/api/paas/v4/models"},
		{"coding", "https://open.bigmodel.cn/api/coding/paas/v4", "/api/coding/paas/v4/models"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "fixture-zhipu-key"
			var hits int
			do := func(m *manifest.Manifest, r *http.Request) (*http.Response, error) {
				hits++
				if r.URL.Host != "open.bigmodel.cn" || r.URL.Path != tc.catalogPath {
					t.Fatalf("zhipu %s catalog route: %s", tc.name, r.URL)
				}
				if r.Header.Get("Authorization") != "Bearer "+key {
					t.Fatal("zhipu catalog must use bearer auth")
				}
				return catalogResponse(200, `{"data":[{"id":"glm-5.3"},{"id":"glm-5.3-air"}]}`), nil
			}
			list, err := ListModelsWithCredential(context.Background(), "zhipuai", "direct", key, tc.base, do)
			if err != nil || len(list.Models) != 2 || list.Models[0] != "glm-5.3" || hits != 1 {
				t.Fatalf("zhipu %s list: %+v hits=%d err=%v", tc.name, list, hits, err)
			}
			if got := CatalogURLForConnection("zhipuai", tc.base); got != "https://open.bigmodel.cn"+tc.catalogPath {
				t.Fatalf("resolved catalog URL: %s", got)
			}
			if got := CatalogOverrideForConnection("zhipuai", tc.base); got != tc.base {
				t.Fatalf("regional override: %q", got)
			}
		})
	}
	t.Run("unsubstituted_workspace_never_egresses", func(t *testing.T) {
		_, err := ListModelsWithCredential(context.Background(), "qwen", "direct", "k", "",
			func(*manifest.Manifest, *http.Request) (*http.Response, error) {
				t.Fatal("unsubstituted workspace template reached transport")
				return nil, nil
			})
		if !errors.Is(err, ErrNoModelCatalog) {
			t.Fatalf("workspace guard: %v", err)
		}
	})
}

// limitedQwenDirectory serves three pages of one model and answers 429 while
// refuse returns true for the requested page.
func limitedQwenDirectory(retryAfter string, refuse func(page, call int) bool) (Transport, *[]int) {
	calls := []int{}
	return func(_ *manifest.Manifest, r *http.Request) (*http.Response, error) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page_no"))
		calls = append(calls, page)
		if refuse(page, len(calls)) {
			resp := catalogResponse(http.StatusTooManyRequests, `{"message":"secret-marker"}`)
			if retryAfter != "" {
				resp.Header = http.Header{"Retry-After": {retryAfter}}
			}
			return resp, nil
		}
		return catalogResponse(http.StatusOK, qwenPage(3, fmt.Sprintf("model-%d", page))), nil
	}, &calls
}

func TestQwenCatalogRetriesTheRateLimitedPage(t *testing.T) {
	const base = "https://ws-demo.cn-beijing.maas.aliyuncs.com/compatible-mode/v1"
	t.Run("recovers_in_the_middle", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			do, calls := limitedQwenDirectory("7", func(_, call int) bool { return call == 2 || call == 3 })
			start := time.Now()
			list, err := ListModelsWithCredential(t.Context(), "qwen", "direct", "k", base, do)
			if err != nil || strings.Join(list.Models, ",") != "model-1,model-2,model-3" || list.Truncated {
				t.Fatalf("complete directory after 429: %+v %v", list, err)
			}
			if fmt.Sprint(*calls) != "[1 2 2 2 3]" {
				t.Fatalf("only the refused page is repeated: %v", *calls)
			}
			if waited := time.Since(start); waited < 14*time.Second {
				t.Fatalf("Retry-After was not honored: %s", waited)
			}
		})
	})
	t.Run("gives_up_without_a_partial_list", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			do, calls := limitedQwenDirectory("", func(page, _ int) bool { return page == 2 })
			start := time.Now()
			list, err := ListModelsWithCredential(t.Context(), "qwen", "direct", "k", base, do)
			if !errors.Is(err, ErrCatalogRateLimited) || len(list.Models) != 0 || strings.Contains(err.Error(), "secret-marker") {
				t.Fatalf("persistent 429: %+v %v", list, err)
			}
			if len(*calls) < 4 || time.Since(start) > 90*time.Second {
				t.Fatalf("retries=%d elapsed=%s", len(*calls), time.Since(start))
			}
		})
	})
	t.Run("does_not_wait_past_the_budget", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			do, calls := limitedQwenDirectory("600", func(int, int) bool { return true })
			start := time.Now()
			if _, err := ListModelsWithCredential(t.Context(), "qwen", "direct", "k", base, do); !errors.Is(err, ErrCatalogRateLimited) {
				t.Fatalf("long Retry-After: %v", err)
			}
			if len(*calls) != 1 || time.Since(start) != 0 {
				t.Fatalf("calls=%d elapsed=%s", len(*calls), time.Since(start))
			}
		})
	})
}
