package category

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

func postRequest(ctx context.Context, m *manifest.Manifest, url, bearer string, body any) (*http.Response, error) {
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	return model.DoChannelRequest(m, req)
}

func postJSON(ctx context.Context, m *manifest.Manifest, url, bearer string, body any, out any) error {
	resp, err := postRequest(ctx, m, url, bearer, body)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil {
		return err
	}
	if len(raw) > 8<<20 {
		return fmt.Errorf("upstream response exceeds 8 MiB limit")
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("upstream %d: %s", resp.StatusCode, truncate(string(raw), 300))
	}
	return json.Unmarshal(raw, out)
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n] + "…"
	}
	return s
}

// --- Tavily (web-search@1) ---

type tavily struct{}

func (tavily) Search(ctx context.Context, m *manifest.Manifest, req SearchRequest) (SearchResponse, pricing.Usage, error) {
	if err := validateSearchInput(m, req); err != nil {
		return SearchResponse{}, nil, err
	}
	body := map[string]any{"query": req.Query, "include_usage": true}
	if req.MaxResults > 0 {
		body["max_results"] = req.MaxResults
	}
	if req.Depth != "" {
		body["search_depth"] = req.Depth
	}
	if req.TimeRange != "" {
		body["time_range"] = req.TimeRange
	}
	if len(req.IncludeDomains) > 0 {
		body["include_domains"] = req.IncludeDomains
	}
	var out struct {
		Answer  string `json:"answer"`
		Results []struct {
			Title         string `json:"title"`
			URL           string `json:"url"`
			Content       string `json:"content"`
			PublishedDate string `json:"published_date"`
		} `json:"results"`
		Usage struct {
			Credits *float64 `json:"credits"`
		} `json:"usage"`
	}
	url := m.Upstream.URL
	if url == "" {
		url = "https://api.tavily.com/search"
	}
	reply, err := postRequest(ctx, m, url, m.Secret("api_key"), body)
	if err != nil {
		if errors.Is(err, model.ErrAcceptanceUnknown) || errors.Is(err, model.ErrRedirectBlocked) {
			return SearchResponse{}, nil, model.ErrAcceptanceUnknown
		}
		return SearchResponse{}, nil, model.ErrProviderNotReached
	}
	defer reply.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(reply.Body, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 {
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	decoded := json.Unmarshal(raw, &out) == nil
	if model.UnbilledRejection(reply.StatusCode) && out.Results == nil {
		var receipt map[string]json.RawMessage
		if len(bytes.TrimSpace(raw)) == 0 || (decoded && json.Unmarshal(raw, &receipt) == nil && receipt["usage"] == nil) {
			return SearchResponse{}, nil, ErrSearchRefused
		}
	}
	if !decoded {
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	var usage pricing.Usage
	if credits := out.Usage.Credits; credits != nil && *credits >= 0 && *credits <= 1<<53-1 && *credits == float64(int64(*credits)) {
		usage = pricing.Usage{"credit": *credits}
	}
	if reply.StatusCode != http.StatusOK || out.Results == nil {
		if usage != nil {
			return SearchResponse{}, usage, errors.New("search failed with reported usage")
		}
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	resp := SearchResponse{Answer: out.Answer}
	for _, r := range out.Results {
		resp.Results = append(resp.Results, SearchResult{Title: r.Title, URL: r.URL, Content: r.Content, PublishedAt: r.PublishedDate})
	}
	return resp, usage, nil
}

// --- Mock search: deterministic results, no network ---

type mockSearch struct{}

// A flat calls dimension already counts this request. Do not add a
// second, unpriced call alongside it.
func mockSearchUsage(m *manifest.Manifest) pricing.Usage {
	if len(m.Meter) == 1 && m.Meter[0].Dim == "calls" && m.Meter[0].Quantity == 1 {
		return pricing.Usage{"calls": 1}
	}
	return pricing.Usage{"call": 1}
}

func (mockSearch) Search(_ context.Context, m *manifest.Manifest, req SearchRequest) (SearchResponse, pricing.Usage, error) {
	if strings.Contains(req.Query, "#fail") {
		return SearchResponse{}, nil, fmt.Errorf("mock vendor asked to fail")
	}
	n := req.MaxResults
	if n <= 0 || n > 5 {
		n = 3
	}
	resp := SearchResponse{Answer: "Mock answer for: " + req.Query}
	for i := 1; i <= n; i++ {
		resp.Results = append(resp.Results, SearchResult{
			Title:   fmt.Sprintf("Result %d for %q", i, req.Query),
			URL:     "https://example.com/search/" + strconv.Itoa(i),
			Content: "This is a mock search result. Configure a real vendor (e.g. Tavily) to get live results.",
		})
	}
	return resp, mockSearchUsage(m), nil
}

// --- Doubao Seedream (image-generation@1) ---

type seedream struct{}

func sizePixels(size string) float64 {
	switch strings.ToUpper(size) {
	case "1K":
		return 1024 * 1024
	case "", "2K":
		return 2048 * 2048
	case "4K":
		return 4096 * 4096
	}
	if w, h, ok := strings.Cut(strings.ToLower(size), "x"); ok {
		a, _ := strconv.Atoi(w)
		b, _ := strconv.Atoi(h)
		return float64(a * b)
	}
	return 2048 * 2048
}

func (seedream) Generate(ctx context.Context, m *manifest.Manifest, req ImageRequest) (ImageResponse, pricing.Usage, error) {
	body := map[string]any{"model": m.Upstream.Model, "prompt": req.Prompt, "response_format": "url", "watermark": false}
	for k, v := range m.Upstream.Fixed {
		body[k] = v
	}
	if req.Size != "" {
		body["size"] = req.Size
	}
	if req.OutputFormat != "" {
		body["output_format"] = req.OutputFormat
	}
	if len(req.ReferenceImages) > 0 {
		body["image"] = req.ReferenceImages
	}
	var out struct {
		Data []struct {
			URL string `json:"url"`
		} `json:"data"`
	}
	if err := postJSON(ctx, m, m.Upstream.URL, m.Secret("api_key"), body, &out); err != nil {
		return ImageResponse{}, nil, err
	}
	var resp ImageResponse
	for _, d := range out.Data {
		resp.Images = append(resp.Images, Image{URL: d.URL})
	}
	u := pricing.Usage{"output_image": float64(len(out.Data)), "pixels": sizePixels(req.Size)}
	if len(req.ReferenceImages) > 0 {
		u["input_image"] = float64(len(req.ReferenceImages))
	}
	return resp, u, nil
}

// --- Mock image: an SVG placeholder as a data URL ---

type mockImage struct{}

func (mockImage) Generate(_ context.Context, _ *manifest.Manifest, req ImageRequest) (ImageResponse, pricing.Usage, error) {
	n := req.N
	if n <= 0 || n > 4 {
		n = 1
	}
	label := req.Prompt
	if len(label) > 60 {
		label = label[:60] + "…"
	}
	var resp ImageResponse
	for i := 0; i < n; i++ {
		svg := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" width="512" height="512"><rect width="512" height="512" fill="#f3dccd"/><text x="256" y="240" font-family="sans-serif" font-size="22" text-anchor="middle" fill="#2a241d">mock image %d</text><text x="256" y="280" font-family="sans-serif" font-size="14" text-anchor="middle" fill="#6f6558">%s</text></svg>`, i+1, htmlEscape(label))
		resp.Images = append(resp.Images, Image{URL: "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))})
	}
	return resp, pricing.Usage{"output_image": float64(n), "pixels": sizePixels(req.Size)}, nil
}

func htmlEscape(s string) string {
	r := strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;")
	return r.Replace(s)
}

// --- OpenAI Images (image-generation@1, b64_json / url + token usage) ---

type openaiImage struct{}

func (openaiImage) Generate(ctx context.Context, m *manifest.Manifest, req ImageRequest) (ImageResponse, pricing.Usage, error) {
	modelID := m.Upstream.Model
	if modelID == "" {
		modelID = "gpt-image-2"
	}
	body := map[string]any{"model": modelID, "prompt": req.Prompt}
	for k, v := range m.Upstream.Fixed {
		// OpenAI gpt-image-* endpoints always return b64_json and reject response_format with HTTP 400.
		if k == "response_format" && strings.HasPrefix(strings.ToLower(modelID), "gpt-image") {
			continue
		}
		body[k] = v
	}
	if req.Size != "" {
		body["size"] = req.Size
	}
	if req.N > 0 {
		body["n"] = req.N
	}
	if req.OutputFormat != "" {
		body["output_format"] = req.OutputFormat
	}
	url := m.Upstream.URL
	if url == "" {
		url = "https://api.openai.com/v1/images/generations"
	}
	var out struct {
		Data []struct {
			URL     string `json:"url"`
			B64JSON string `json:"b64_json"`
		} `json:"data"`
		OutputFormat string `json:"output_format"`
		Usage        *struct {
			InputTokens  *float64 `json:"input_tokens"`
			OutputTokens *float64 `json:"output_tokens"`
			TotalTokens  *float64 `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := postJSON(ctx, m, url, m.Secret("api_key"), body, &out); err != nil {
		return ImageResponse{}, nil, err
	}
	mime := "image/png"
	fmtName := strings.ToLower(strings.TrimSpace(out.OutputFormat))
	if fmtName == "" {
		fmtName = strings.ToLower(strings.TrimSpace(req.OutputFormat))
	}
	switch fmtName {
	case "jpeg", "jpg":
		mime = "image/jpeg"
	case "webp":
		mime = "image/webp"
	}
	var resp ImageResponse
	for _, d := range out.Data {
		if d.URL != "" {
			resp.Images = append(resp.Images, Image{URL: d.URL})
		} else if d.B64JSON != "" {
			resp.Images = append(resp.Images, Image{URL: "data:" + mime + ";base64," + d.B64JSON})
		}
	}
	u := pricing.Usage{
		"output_image": float64(len(resp.Images)),
		"pixels":       sizePixels(req.Size),
	}
	if out.Usage != nil {
		if out.Usage.InputTokens != nil {
			u["input_tokens"] = *out.Usage.InputTokens
		}
		if out.Usage.OutputTokens != nil {
			u["output_tokens"] = *out.Usage.OutputTokens
		}
	}
	return resp, u, nil
}
