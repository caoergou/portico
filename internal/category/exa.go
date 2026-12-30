package category

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

// Exa Search uses one retrieval mode per request. Mapping depth to these two
// modes excludes synthesized answers and paid page summaries.
type exa struct{}

var errSearchInput = errors.New("unsupported search options")

// ErrSearchRefused is an answer that the provider documents: it ran no search.
var ErrSearchRefused = errors.New("search temporarily refused")

// Exa's ErrorResponse has exactly three string fields. Reading three pairs
// instead of unmarshalling a map rules out duplicate or extra keys (including
// usage or results) before deciding whether a different vendor may be tried.
func exaSearchError(status int, raw []byte) error {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return model.ErrAcceptanceUnknown
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, _ := dec.Token(); open != json.Delim('{') {
		return model.ErrAcceptanceUnknown
	}
	fields := make(map[string]string, 3)
	for range 3 {
		token, err := dec.Token()
		name, ok := token.(string)
		var value string
		if err != nil || !ok || dec.Decode(&value) != nil || strings.TrimSpace(value) == "" {
			return model.ErrAcceptanceUnknown
		}
		fields[name] = value
	}
	tag := fields["tag"]
	if dec.More() || fields["requestId"] == "" || fields["error"] == "" || tag == "" {
		return model.ErrAcceptanceUnknown
	}
	switch {
	case status == http.StatusUnauthorized,
		status == http.StatusTooManyRequests && tag == "RATE_LIMIT_EXCEEDED",
		status == http.StatusServiceUnavailable && tag == "SERVICE_OVERLOADED":
		return ErrSearchRefused
	case status == http.StatusBadRequest, status == http.StatusPaymentRequired, status == http.StatusForbidden:
		return errors.New("search request rejected")
	default:
		return model.ErrAcceptanceUnknown
	}
}

func (exa) Search(ctx context.Context, m *manifest.Manifest, req SearchRequest) (SearchResponse, pricing.Usage, error) {
	key := m.Secret("api_key")
	if m.Upstream.URL != "https://api.exa.ai/search" || strings.TrimSpace(key) == "" {
		return SearchResponse{}, nil, errors.New("invalid Exa search configuration")
	}
	// Keep the web-search@1 result limit advertised to MCP clients.
	if strings.TrimSpace(req.Query) == "" || req.MaxResults < 0 || req.MaxResults > 20 || len(req.IncludeDomains) > 1200 {
		return SearchResponse{}, nil, errSearchInput
	}
	if req.MaxResults == 0 {
		req.MaxResults = 10
	}
	mode := "lite"
	switch req.Depth {
	case "", "basic":
	case "advanced":
		mode = "auto"
	default:
		return SearchResponse{}, nil, errSearchInput
	}
	body := map[string]any{
		"query": req.Query, "type": mode, "numResults": req.MaxResults,
		"contents": map[string]bool{"highlights": true},
	}
	if len(req.IncludeDomains) > 0 {
		body["includeDomains"] = req.IncludeDomains
	}
	if req.TimeRange != "" {
		days := map[string]int{"day": 1, "week": 7, "month": 30, "year": 365}[req.TimeRange]
		if days == 0 {
			return SearchResponse{}, nil, errSearchInput
		}
		body["startPublishedDate"] = time.Now().UTC().AddDate(0, 0, -days).Format(time.RFC3339)
	}
	data, err := json.Marshal(body)
	if err != nil {
		return SearchResponse{}, nil, errSearchInput
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Upstream.URL, bytes.NewReader(data))
	if err != nil {
		return SearchResponse{}, nil, errSearchInput
	}
	post.Header.Set("Content-Type", "application/json")
	post.Header.Set("Authorization", "Bearer "+key)
	resp, err := model.DoChannelRequest(m, post)
	if err != nil {
		if errors.Is(err, model.ErrProviderNotReached) {
			return SearchResponse{}, nil, model.ErrProviderNotReached
		}
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 {
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	if resp.StatusCode != http.StatusOK {
		return SearchResponse{}, nil, exaSearchError(resp.StatusCode, raw)
	}
	var out struct {
		Error   json.RawMessage
		Results []struct {
			Title                    *string
			URL, PublishedDate, Text string
			Highlights               []string
		}
	}
	if json.Unmarshal(raw, &out) != nil || out.Error != nil || out.Results == nil || len(out.Results) > req.MaxResults {
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	reply := SearchResponse{Results: make([]SearchResult, 0, len(out.Results))}
	for _, hit := range out.Results {
		u, err := url.Parse(hit.URL)
		if hit.Title == nil || err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil {
			return SearchResponse{}, nil, model.ErrAcceptanceUnknown
		}
		content := strings.Join(hit.Highlights, "\n")
		if content == "" {
			content = hit.Text
		}
		if strings.Contains(*hit.Title, key) || strings.Contains(hit.URL, key) || strings.Contains(hit.PublishedDate, key) || strings.Contains(content, key) {
			return SearchResponse{}, nil, model.ErrAcceptanceUnknown
		}
		reply.Results = append(reply.Results, SearchResult{Title: *hit.Title, URL: hit.URL, Content: content, PublishedAt: hit.PublishedDate})
	}
	// costDollars is an estimate. The tariff is per completed call and
	// additional result, so measure the receipt and price it via the manifest.
	return reply, exaUsage(req.Depth, len(reply.Results)), nil
}

func exaUsage(depth string, count int) pricing.Usage {
	mode := "lite"
	if depth == "advanced" {
		mode = "auto"
	}
	usage := pricing.Usage{mode + "_search": 1}
	if n := count - 10; n > 0 {
		usage["additional_result"] = float64(n)
	}
	return usage
}
