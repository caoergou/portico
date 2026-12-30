package category

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

type bocha struct{}

func (bocha) Search(ctx context.Context, m *manifest.Manifest, req SearchRequest) (SearchResponse, pricing.Usage, error) {
	key := m.Secret("api_key")
	if m.Upstream.URL != "https://api.bocha.cn/v1/web-search" || strings.TrimSpace(key) == "" {
		return SearchResponse{}, nil, errors.New("invalid Bocha search configuration")
	}
	// Web Search can include page summaries but has no deeper retrieval mode.
	freshness := map[string]string{"": "noLimit", "day": "oneDay", "week": "oneWeek", "month": "oneMonth", "year": "oneYear"}[req.TimeRange]
	if strings.TrimSpace(req.Query) == "" || freshness == "" || (req.Depth != "" && req.Depth != "basic") ||
		req.MaxResults < 0 || req.MaxResults > 20 || len(req.IncludeDomains) > 100 {
		return SearchResponse{}, nil, errSearchInput
	}
	if req.MaxResults == 0 {
		req.MaxResults = 10
	}
	body := map[string]any{"query": req.Query, "count": req.MaxResults, "summary": true, "freshness": freshness}
	if len(req.IncludeDomains) > 0 {
		// Bocha accepts a single delimited string. Each input must be one domain.
		for _, domain := range req.IncludeDomains {
			if !bochaDomain(domain) {
				return SearchResponse{}, nil, errSearchInput
			}
		}
		body["include"] = strings.Join(req.IncludeDomains, ",")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return SearchResponse{}, nil, errSearchInput
	}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, m.Upstream.URL, bytes.NewReader(data))
	if err != nil {
		return SearchResponse{}, nil, errSearchInput
	}
	post.Header.Set("Authorization", "Bearer "+key)
	post.Header.Set("Content-Type", "application/json")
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
	payload, err := bochaPayload(resp.StatusCode, raw)
	if err != nil {
		return SearchResponse{}, nil, err
	}
	var out struct {
		WebPages struct {
			Value []struct {
				Name                                 *string
				URL, Summary, Snippet, DatePublished string
			}
		}
	}
	if json.Unmarshal(payload, &out) != nil || out.WebPages.Value == nil || len(out.WebPages.Value) > req.MaxResults {
		return SearchResponse{}, nil, model.ErrAcceptanceUnknown
	}
	reply := SearchResponse{Results: make([]SearchResult, 0, len(out.WebPages.Value))}
	for _, hit := range out.WebPages.Value {
		u, err := url.Parse(hit.URL)
		if hit.Name == nil || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			return SearchResponse{}, nil, model.ErrAcceptanceUnknown
		}
		content := hit.Summary
		if content == "" {
			content = hit.Snippet
		}
		if strings.Contains(*hit.Name, key) || strings.Contains(hit.URL, key) || strings.Contains(content, key) || strings.Contains(hit.DatePublished, key) {
			return SearchResponse{}, nil, model.ErrAcceptanceUnknown
		}
		// dateLastCrawled has an incorrect time zone in Bocha v1.
		reply.Results = append(reply.Results, SearchResult{Title: *hit.Name, URL: hit.URL, Content: content, PublishedAt: hit.DatePublished})
	}
	return reply, pricing.Usage{"call": 1}, nil
}

func bochaDomain(domain string) bool {
	if len(domain) > 253 || !strings.Contains(domain, ".") {
		return false
	}
	for _, label := range strings.Split(domain, ".") {
		if label == "" || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if r != '-' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
				return false
			}
		}
	}
	return true
}

// Success has a numeric code and data. Error codes are strings. Only the
// documented three-field rate refusal permits another vendor to be tried.
func bochaPayload(status int, raw []byte) (json.RawMessage, error) {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return nil, model.ErrAcceptanceUnknown
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if open, _ := dec.Token(); open != json.Delim('{') {
		return nil, model.ErrAcceptanceUnknown
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		var value json.RawMessage
		// Bound the envelope to the documented code, log_id, msg and data.
		if err != nil || !ok || len(fields) >= 4 || fields[name] != nil || dec.Decode(&value) != nil {
			return nil, model.ErrAcceptanceUnknown
		}
		fields[name] = value
	}
	if status == http.StatusOK {
		if string(fields["code"]) != "200" || fields["error"] != nil || fields["message"] != nil || (fields["msg"] != nil && string(fields["msg"]) != "null") {
			return nil, model.ErrAcceptanceUnknown
		}
		return fields["data"], nil
	}
	var code, message, id string
	if len(fields) != 3 || json.Unmarshal(fields["code"], &code) != nil || code != strconv.Itoa(status) ||
		json.Unmarshal(fields["log_id"], &id) != nil || strings.TrimSpace(id) == "" ||
		json.Unmarshal(fields["message"], &message) != nil || strings.TrimSpace(message) == "" {
		return nil, model.ErrAcceptanceUnknown
	}
	switch {
	case status == http.StatusUnauthorized,
		status == http.StatusTooManyRequests && message == "You have reached the request limit":
		return nil, ErrSearchRefused
	case status == http.StatusBadRequest, status == http.StatusPaymentRequired, status == http.StatusForbidden:
		return nil, errors.New("search request rejected")
	default:
		return nil, model.ErrAcceptanceUnknown
	}
}
