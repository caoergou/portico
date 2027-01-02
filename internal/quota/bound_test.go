package quota

import (
	"errors"
	"math"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestGeminiOutputBounds(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     map[string]any
		fallback int
		want     int64
		wantErr  bool
	}{
		{
			name:     "fallback when generationConfig omitted",
			body:     map[string]any{"contents": []any{}},
			fallback: 8192,
			want:     8192,
		},
		{
			name:     "malicious top-level max_tokens cannot lower fallback",
			body:     map[string]any{"max_tokens": float64(1)},
			fallback: 8192,
			want:     8192,
		},
		{
			name:     "camelCase maxOutputTokens",
			body:     map[string]any{"generationConfig": map[string]any{"maxOutputTokens": float64(512)}},
			fallback: 8192,
			want:     512,
		},
		{
			name:     "snake_case max_output_tokens",
			body:     map[string]any{"generation_config": map[string]any{"max_output_tokens": float64(256)}},
			fallback: 8192,
			want:     256,
		},
		{
			name: "thinkingBudget zero disables extra budget",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(512),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(0)},
			}},
			fallback: 8192,
			want:     512,
		},
		{
			name: "positive thinkingBudget adds to maxOutputTokens",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(512),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(1024)},
			}},
			fallback: 8192,
			want:     1536,
		},
		{
			name: "large maxOutputTokens plus thinkingBudget stays exact",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(maxCount),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(maxCount)},
			}},
			fallback: 8192,
			want:     maxCount + maxCount,
		},
		{
			name: "positive thinking_budget adds to fallback when maxOutputTokens omitted",
			body: map[string]any{"generation_config": map[string]any{
				"thinking_config": map[string]any{"thinking_budget": float64(1024)},
			}},
			fallback: 4096,
			want:     5120,
		},
		{
			name: "positive thinkingBudget without maxOutputTokens or fallback rejected",
			body: map[string]any{"generationConfig": map[string]any{
				"thinkingConfig": map[string]any{"thinkingBudget": float64(1024)},
			}},
			fallback: 0,
			wantErr:  true,
		},
		{
			name: "dynamic thinkingBudget -1 takes max of limit and fallback",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(512),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(-1)},
			}},
			fallback: 8192,
			want:     8192,
		},
		{
			name: "dynamic thinkingBudget -1 keeps larger limit over fallback",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(16384),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(-1)},
			}},
			fallback: 8192,
			want:     16384,
		},
		{
			name: "dynamic thinkingBudget -1 without fallback rejected",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(512),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(-1)},
			}},
			fallback: 0,
			wantErr:  true,
		},
		{
			name: "dual generationConfig conflict rejected",
			body: map[string]any{
				"generationConfig":  map[string]any{"maxOutputTokens": float64(100)},
				"generation_config": map[string]any{"max_output_tokens": float64(100)},
			},
			fallback: 8192,
			wantErr:  true,
		},
		{
			name:     "non-map generationConfig rejected",
			body:     map[string]any{"generationConfig": "invalid"},
			fallback: 8192,
			wantErr:  true,
		},
		{
			name: "dual maxOutputTokens conflict rejected",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens":   float64(100),
				"max_output_tokens": float64(200),
			}},
			fallback: 8192,
			wantErr:  true,
		},
		{
			name:     "zero or negative maxOutputTokens rejected",
			body:     map[string]any{"generationConfig": map[string]any{"maxOutputTokens": float64(0)}},
			fallback: 8192,
			wantErr:  true,
		},
		{
			name: "thinkingBudget below -1 rejected",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(512),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(-2)},
			}},
			fallback: 8192,
			wantErr:  true,
		},
		{
			name: "fractional thinkingBudget rejected",
			body: map[string]any{"generationConfig": map[string]any{
				"maxOutputTokens": float64(512),
				"thinkingConfig":  map[string]any{"thinkingBudget": float64(12.5)},
			}},
			fallback: 8192,
			wantErr:  true,
		},
		{
			name: "non-map thinkingConfig rejected",
			body: map[string]any{"generationConfig": map[string]any{
				"thinkingConfig": "auto",
			}},
			fallback: 8192,
			wantErr:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Output(tc.body, "gemini", tc.fallback)
			if tc.wantErr {
				if !errors.Is(err, ErrNoBound) {
					t.Fatalf("Output() = (%d, %v); want ErrNoBound", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("Output() = (%d, %v); want (%d, nil)", got, err, tc.want)
			}
		})
	}
}

func TestGeminiInputBoundsRejectsNonTextCacheAndHostedTools(t *testing.T) {
	// 纯文本与普通函数声明工具（camelCase 与 snake_case）应正常返回上界。
	for _, fnKey := range []string{"functionDeclarations", "function_declarations"} {
		plain := map[string]any{
			"contents": []any{map[string]any{"role": "user", "parts": []any{map[string]any{"text": "hello"}}}},
			"tools":    []any{map[string]any{fnKey: []any{map[string]any{"name": "lookup"}}}},
		}
		if n, err := InputForProtocol(plain, "gemini"); err != nil || n <= 0 {
			t.Fatalf("plain gemini input with %s failed: n=%d err=%v", fnKey, n, err)
		}
	}

	// 非文本分片字段（camelCase 与 snake_case）一律返回 ErrNoBound。
	for _, field := range []string{
		"inlineData", "inline_data",
		"fileData", "file_data",
		"executableCode", "executable_code",
		"codeExecutionResult", "code_execution_result",
	} {
		t.Run("part_"+field, func(t *testing.T) {
			body := map[string]any{
				"contents": []any{map[string]any{
					"role":  "user",
					"parts": []any{map[string]any{field: map[string]any{"mimeType": "image/png"}}},
				}},
			}
			if _, err := InputForProtocol(body, "gemini"); !errors.Is(err, ErrNoBound) {
				t.Fatalf("part %s accepted: err=%v; want ErrNoBound", field, err)
			}
		})
	}

	// cachedContent / cached_content 拦截。
	for _, key := range []string{"cachedContent", "cached_content"} {
		t.Run(key, func(t *testing.T) {
			body := map[string]any{
				key:        "cachedContents/abc123",
				"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}},
			}
			if _, err := InputForProtocol(body, "gemini"); !errors.Is(err, ErrNoBound) {
				t.Fatalf("%s accepted: err=%v; want ErrNoBound", key, err)
			}
		})
	}

	// Gemini 已知及未知服务端托管工具一律 fail-closed 拦截（仅放行 functionDeclarations / function_declarations）。
	for _, toolKey := range []string{
		"googleSearch", "google_search",
		"googleSearchRetrieval", "google_search_retrieval",
		"codeExecution", "code_execution",
		"urlContext", "url_context",
		"googleMaps", "fileSearch", "computerUse",
		"retrieval", "enterpriseWebSearch", "mcpServers",
	} {
		t.Run("hosted_tool_"+toolKey, func(t *testing.T) {
			body := map[string]any{
				"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "search"}}}},
				"tools":    []any{map[string]any{toolKey: map[string]any{}}},
			}
			if _, err := InputForProtocol(body, "gemini"); !errors.Is(err, ErrNoBound) {
				t.Fatalf("hosted tool %s accepted: err=%v; want ErrNoBound", toolKey, err)
			}
		})
	}

	// 函数声明与未知托管工具混传或畸形 tools 字段也必须 fail-closed 拒绝。
	for _, tc := range []struct {
		name  string
		tools any
	}{
		{"mixed_function_and_unknown", []any{map[string]any{"functionDeclarations": []any{}, "googleMaps": map[string]any{}}}},
		{"empty_tool_object", []any{map[string]any{}}},
		{"non_slice_tools", "googleSearch"},
		{"non_object_tool_entry", []any{"googleSearch"}},
	} {
		t.Run("hosted_tool_"+tc.name, func(t *testing.T) {
			body := map[string]any{
				"contents": []any{map[string]any{"parts": []any{map[string]any{"text": "hi"}}}},
				"tools":    tc.tools,
			}
			if _, err := InputForProtocol(body, "gemini"); !errors.Is(err, ErrNoBound) {
				t.Fatalf("%s accepted: err=%v; want ErrNoBound", tc.name, err)
			}
		})
	}
}

func TestGeminiInputWithinForHostedSearch(t *testing.T) {
	baseContents := []any{map[string]any{"parts": []any{map[string]any{"text": "search"}}}}
	for _, tc := range []struct {
		name  string
		tools any
	}{
		{"googleSearch_empty", []any{map[string]any{"googleSearch": map[string]any{}}}},
		{"google_search_opts", []any{map[string]any{"google_search": map[string]any{"excludeDomains": []any{"a.com"}}}}},
		{"mixed_fn_and_search", []any{
			map[string]any{"functionDeclarations": []any{map[string]any{"name": "lookup"}}},
			map[string]any{"googleSearch": map[string]any{}},
		}},
	} {
		t.Run("allow/"+tc.name, func(t *testing.T) {
			body := map[string]any{"contents": baseContents, "tools": tc.tools}
			if n, err := InputWithinForHostedSearch(body, "gemini", 0); err != nil || n <= 0 {
				t.Fatalf("InputWithinForHostedSearch(%s) = %d, %v; want >0, nil", tc.name, n, err)
			}
			// Backward compatibility: InputWithin MUST keep rejecting googleSearch.
			if _, err := InputWithin(body, "gemini", 0); !errors.Is(err, ErrNoBound) {
				t.Fatalf("InputWithin(%s) accepted googleSearch: err=%v", tc.name, err)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		body   map[string]any
		window int64
	}{
		{"cachedContent", map[string]any{"cachedContent": "cachedContents/1", "contents": baseContents, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, 0},
		{"cached_content", map[string]any{"cached_content": "cachedContents/1", "contents": baseContents, "tools": []any{map[string]any{"google_search": map[string]any{}}}}, 0},
		{"codeExecution", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"codeExecution": map[string]any{}}}}, 0},
		{"code_execution", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"code_execution": map[string]any{}}}}, 0},
		{"urlContext", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"urlContext": map[string]any{}}}}, 0},
		{"url_context", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"url_context": map[string]any{}}}}, 0},
		{"googleSearchRetrieval", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"googleSearchRetrieval": map[string]any{}}}}, 0},
		{"google_search_retrieval", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"google_search_retrieval": map[string]any{}}}}, 0},
		{"mixed_search_and_codeExec", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"googleSearch": map[string]any{}, "codeExecution": map[string]any{}}}}, 0},
		{"bool_googleSearch", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"googleSearch": true}}}, 0},
		{"nil_googleSearch", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"googleSearch": nil}}}, 0},
		{"slice_googleSearch", map[string]any{"contents": baseContents, "tools": []any{map[string]any{"googleSearch": []any{}}}}, 0},
		{"inlineData_media", map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"inlineData": map[string]any{"mimeType": "image/png"}}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, 0},
		{"fileData_media", map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"fileData": map[string]any{"fileUri": "gs://x"}}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, 0},
		{"audio_part", map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"type": "audio"}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, 0},
		{"document_part", map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"type": "document"}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, 0},
		{"video_clip_no_window", map[string]any{"contents": []any{map[string]any{"parts": []any{map[string]any{"type": "video"}}}}, "tools": []any{map[string]any{"googleSearch": map[string]any{}}}}, 0},
	} {
		t.Run("reject/"+tc.name, func(t *testing.T) {
			if n, err := InputWithinForHostedSearch(tc.body, "gemini", tc.window); !errors.Is(err, ErrNoBound) {
				t.Fatalf("InputWithinForHostedSearch(%s) = %d, %v; want ErrNoBound", tc.name, n, err)
			}
		})
	}
}

func TestSaturatingAddBounds(t *testing.T) {
	for _, tc := range []struct {
		name       string
		a, b, want int64
	}{
		{"maxOutputTokens plus thinkingBudget", 512, 1024, 1536},
		{"saturates at MaxInt64", math.MaxInt64 - 1, 10, math.MaxInt64},
		{"already MaxInt64 stays MaxInt64", math.MaxInt64, 1, math.MaxInt64},
		{"exact boundary without overflow", math.MaxInt64 - 10, 10, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := saturatingAdd(tc.a, tc.b); got != tc.want {
				t.Fatalf("saturatingAdd(%d, %d) = %d; want %d", tc.a, tc.b, got, tc.want)
			}
		})
	}
}

func TestChoicesForProtocolGemini(t *testing.T) {
	for _, tc := range []struct {
		name     string
		protocol string
		body     map[string]any
		want     int64
		wantErr  bool
	}{
		{
			name:     "default single choice",
			protocol: "gemini",
			body:     map[string]any{"contents": []any{}},
			want:     1,
		},
		{
			name:     "generationConfig candidateCount",
			protocol: "gemini",
			body:     map[string]any{"generationConfig": map[string]any{"candidateCount": float64(3)}},
			want:     3,
		},
		{
			name:     "generation_config candidate_count",
			protocol: "gemini",
			body:     map[string]any{"generation_config": map[string]any{"candidate_count": float64(4)}},
			want:     4,
		},
		{
			name:     "top-level candidateCount",
			protocol: "gemini",
			body:     map[string]any{"candidateCount": float64(2)},
			want:     2,
		},
		{
			name:     "zero candidateCount rejected",
			protocol: "gemini",
			body:     map[string]any{"generationConfig": map[string]any{"candidateCount": float64(0)}},
			wantErr:  true,
		},
		{
			name:     "negative candidate_count rejected",
			protocol: "gemini",
			body:     map[string]any{"candidate_count": float64(-1)},
			wantErr:  true,
		},
		{
			name:     "fractional candidateCount rejected",
			protocol: "gemini",
			body:     map[string]any{"generationConfig": map[string]any{"candidateCount": float64(2.5)}},
			wantErr:  true,
		},
		{
			name:     "dual candidateCount keys rejected",
			protocol: "gemini",
			body:     map[string]any{"generationConfig": map[string]any{"candidateCount": float64(2), "candidate_count": float64(2)}},
			wantErr:  true,
		},
		{
			name:     "openai Choices delegates and preserves n/best_of",
			protocol: "openai-chat",
			body:     map[string]any{"n": float64(2), "best_of": float64(5)},
			want:     5,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ChoicesForProtocol(tc.body, tc.protocol)
			if tc.wantErr {
				if !errors.Is(err, ErrNoBound) {
					t.Fatalf("ChoicesForProtocol() = (%d, %v); want ErrNoBound", got, err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("ChoicesForProtocol() = (%d, %v); want (%d, nil)", got, err, tc.want)
			}
		})
	}
	if n, err := Choices(map[string]any{"n": float64(3)}); err != nil || n != 3 {
		t.Fatalf("Choices() = (%d, %v); want (3, nil)", n, err)
	}
}

func TestManagedAmountAccountsForContextTiers(t *testing.T) {
	i64 := func(v int64) *int64 { return &v }
	rates := pricing.ResolvedRates{
		Source:                  pricing.SourceCatalog,
		Currency:                "USD",
		InputMicrodollarsPer1M:  i64(2_000_000),
		OutputMicrodollarsPer1M: i64(12_000_000),
		Tiers: []pricing.PriceTier{
			{
				AboveTokens:             200_000,
				InputMicrodollarsPer1M:  i64(4_000_000),
				OutputMicrodollarsPer1M: i64(18_000_000),
			},
		},
	}

	// Input bound <= 200,000 cannot trigger >200K tier; reserves at base rates.
	below, err := ManagedAmount(rates, 200_000, 1_000, 1)
	if err != nil || below != 412_000 {
		t.Fatalf("ManagedAmount(<=200K) = (%d, %v), want (412000, nil)", below, err)
	}

	// Input bound > 200,000 can trigger >200K tier; must reserve using the higher tier upper bound (B7).
	above, err := ManagedAmount(rates, 250_000, 1_000, 1)
	if err != nil || above != 1_018_000 {
		t.Fatalf("ManagedAmount(>200K) = (%d, %v), want (1018000, nil)", above, err)
	}
}

func TestInputBoundsImagesWithPerImageCeiling(t *testing.T) {
	text := map[string]any{"messages": []any{map[string]any{"role": "user", "content": "describe"}}}
	base, err := InputForProtocol(text, "openai-chat")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, protocol string
		part           map[string]any
	}{
		{"chat image_url", "openai-chat", map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.invalid/a.png"}}},
		{"responses input_image", "openai-responses", map[string]any{"type": "input_image", "image_url": "data:image/png;base64,iVBORw0KGgo="}},
		{"messages image", "anthropic", map[string]any{"type": "image", "source": map[string]any{"type": "base64", "media_type": "image/png", "data": "iVBORw0KGgo="}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, n := range []int{1, 3} {
				content := []any{map[string]any{"type": "text", "text": "describe"}}
				for range n {
					content = append(content, tc.part)
				}
				// Nest one copy inside a tool result, where coding agents return screenshots.
				content = append(content, map[string]any{"type": "tool_result", "content": []any{tc.part}})
				body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": content}}}
				got, err := InputForProtocol(body, tc.protocol)
				if err != nil {
					t.Fatalf("%d images refused: %v", n, err)
				}
				if min := base + int64(n+1)*MaxImageInputTokens; got < min {
					t.Fatalf("%d images bounded at %d, want at least %d", n+1, got, min)
				}
			}
		})
	}
	for _, kind := range []string{"audio", "input_audio", "input_file", "file", "document", "video", "input_video"} {
		body := map[string]any{"messages": []any{map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image_url", "image_url": map[string]any{"url": "https://example.invalid/a.png"}},
			map[string]any{"type": kind},
		}}}}
		if _, err := InputForProtocol(body, "openai-chat"); !errors.Is(err, ErrNoBound) {
			t.Fatalf("%s accepted: err=%v; want ErrNoBound", kind, err)
		}
	}
	if got := saturatingMul(math.MaxInt64/2, 3); got != math.MaxInt64 {
		t.Fatalf("image ceiling product wrapped: %d", got)
	}
}

func TestAnthropicCacheWriteHold(t *testing.T) {
	r := pricing.CatalogReferenceRates(catalog.NewEmbedded(), "anthropic", "claude-sonnet-4-6")
	for _, hasMarker := range []bool{false, true} {
		selected := r.WithExplicitCache(true, hasMarker)
		bound, err := ManagedAmount(selected, 100000, 0, 1)
		if err != nil || bound != 600000 {
			t.Fatalf("marker=%v hold=%d err=%v", hasMarker, bound, err)
		}
		cost, _, pending := pricing.ComputeMicrodollars(selected, pricing.Usage{"input_tokens": 0, "output_tokens": 0, "cache_write_tokens": 100000, pricing.Write1h: 100000})
		if pending || cost == nil || *cost != bound {
			t.Fatal("hour charge must fit the hold")
		}
	}
}
