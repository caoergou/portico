package provider

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// qwenDirectory reads the account directory of Alibaba Cloud Model Studio
// (Bailian). It paginates with page_no (from 1) and page_size, and output.total
// decides when to stop.
type qwenDirectory struct{ compatibleDirectory }

// The directory rate-limits bursts, so pages are paced and a refused page is
// retried. The caller's deadline bounds the total time.
const (
	qwenPagePause    = 250 * time.Millisecond
	qwenPagePauseMax = 2 * time.Second
	qwenRetryDelay   = 2 * time.Second
	qwenRetryMax     = 20 * time.Second
	qwenPageAttempts = 8
	qwenPageSize     = 20
)

// budget covers a full account, which can need dozens of page reads in a row.
func (qwenDirectory) budget() time.Duration { return 90 * time.Second }

// address is /api/v1/models on the workspace host, in both the Beijing and
// Singapore regions.
func (qwenDirectory) address(d Definition, baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if region := d.regionForBase(trimmed); region != nil && !strings.Contains(region.Endpoints["openai-chat"], "{workspace}") {
		if region.catalogURL == "" || !matchesHTTPSOrigin(trimmed, region.catalogURL) {
			return ""
		}
		return region.catalogURL
	}
	host, valid := parseHTTPSOriginHost(trimmed)
	if !valid || !d.matchesOfficialOrigin("https://"+host) {
		return ""
	}
	for _, r := range d.Regions {
		if !strings.Contains(r.Endpoints["openai-chat"], "{workspace}") && matchesHTTPSOrigin("https://"+host, r.Endpoints["openai-chat"]) {
			if r.catalogURL != "" && matchesHTTPSOrigin("https://"+host, r.catalogURL) {
				return r.catalogURL
			}
			return ""
		}
	}
	return "https://" + host + "/api/v1/models"
}

// list fails as a whole when one page cannot be read: a partial directory would
// make the caller mark the missing models as retired.
func (s qwenDirectory) list(ctx context.Context, q directoryQuery) (ModelList, error) {
	if !strings.HasSuffix(q.url, "/api/v1/models") {
		return s.compatibleDirectory.list(ctx, q)
	}
	set, cards := newModelSet(), map[string]ModelCard{}
	total, pause := -1, qwenPagePause
	for pageNo := 1; pageNo <= maxCatalogModels/qwenPageSize+1; pageNo++ {
		if pageNo > 1 {
			if err := sleepContext(ctx, pause); err != nil {
				return ModelList{}, err
			}
		}
		address, err := withQuery(q.url, "page_no", strconv.Itoa(pageNo), "page_size", strconv.Itoa(qwenPageSize))
		if err != nil {
			return ModelList{}, err
		}
		raw, limited, err := s.page(ctx, q, address)
		if err != nil {
			return ModelList{}, err
		}
		if limited {
			pause = min(pause*2, qwenPagePauseMax)
		}
		var page struct {
			Output struct {
				Total  int                `json:"total"`
				Models []qwenCatalogModel `json:"models"`
			} `json:"output"`
		}
		if err := json.Unmarshal(raw, &page); err != nil || page.Output.Models == nil {
			return ModelList{}, errCatalogInvalid
		}
		if page.Output.Total > 0 {
			total = page.Output.Total
		}
		if len(page.Output.Models) == 0 {
			break
		}
		for _, item := range page.Output.Models {
			id := strings.TrimSpace(item.Model)
			added, err := set.add(id)
			if err != nil {
				return ModelList{}, err
			}
			if set.full {
				break
			}
			if added {
				cards[id] = item.card()
			}
		}
		if set.full || (total >= 0 && len(set.ids) >= total) {
			break
		}
	}
	return ModelList{Models: set.ids, Cards: cards, Truncated: set.full || total > len(set.ids)}, nil
}

// page returns one page body. limited reports whether the provider refused it at
// least once, so the caller can slow down the following pages.
func (qwenDirectory) page(ctx context.Context, q directoryQuery, address string) (raw []byte, limited bool, err error) {
	delay := qwenRetryDelay
	for attempt := 1; ; attempt++ {
		raw, header, err := q.fetch(ctx, address, q.keyHeader("Authorization", "Bearer "))
		if !errors.Is(err, ErrCatalogRateLimited) {
			return raw, limited, err
		}
		limited = true
		wait := max(delay, catalogRetryAfter(header.Get("Retry-After"), time.Now()))
		if deadline, ok := ctx.Deadline(); attempt == qwenPageAttempts || ok && time.Until(deadline) <= wait {
			return nil, limited, ErrCatalogRateLimited
		}
		if err := sleepContext(ctx, wait); err != nil {
			return nil, limited, err
		}
		delay = min(delay*2, qwenRetryMax)
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// catalogRetryAfter reads a Retry-After header given as seconds or a date.
func catalogRetryAfter(value string, now time.Time) time.Duration {
	value = strings.TrimSpace(value)
	if seconds, err := strconv.Atoi(value); err == nil {
		return time.Duration(min(max(seconds, 0), 3600)) * time.Second
	}
	if at, err := http.ParseTime(value); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

type qwenCatalogModel struct {
	Model        string   `json:"model"`
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Features     []string `json:"features"`
	ModelInfo    struct {
		ContextWindow   int `json:"context_window"`
		MaxInputTokens  int `json:"max_input_tokens"`
		MaxOutputTokens int `json:"max_output_tokens"`
	} `json:"model_info"`
	InferenceMetadata struct {
		RequestModality  json.RawMessage `json:"request_modality"`
		ResponseModality json.RawMessage `json:"response_modality"`
	} `json:"inference_metadata"`
	InferenceOfflineInfo json.RawMessage `json:"inference_offline_info"`
}

func (m qwenCatalogModel) card() ModelCard {
	card := ModelCard{Name: strings.TrimSpace(m.Name)}
	if m.ModelInfo.ContextWindow > 0 {
		card.Context = m.ModelInfo.ContextWindow
	}
	if m.ModelInfo.MaxInputTokens > 0 {
		card.MaxInput = m.ModelInfo.MaxInputTokens
	}
	if m.ModelInfo.MaxOutputTokens > 0 {
		card.MaxOutput = m.ModelInfo.MaxOutputTokens
	}
	if m.Capabilities != nil {
		reasoning := slices.Contains(m.Capabilities, "Reasoning")
		card.Reasoning = &reasoning
	}
	if m.Features != nil {
		toolCall := slices.Contains(m.Features, "function-calling")
		structured := slices.Contains(m.Features, "structured-outputs")
		webSearch := slices.Contains(m.Features, "web-search")
		card.ToolCall, card.StructuredOutput, card.WebSearch = &toolCall, &structured, &webSearch
	}
	card.InputModalities = qwenModalityList(m.InferenceMetadata.RequestModality)
	card.OutputModalities = qwenModalityList(m.InferenceMetadata.ResponseModality)
	if raw := strings.TrimSpace(string(m.InferenceOfflineInfo)); raw != "" && raw != "null" && raw != "{}" && raw != `""` {
		card.Retired = true
		var offline struct {
			OfflineTime string `json:"offline_time"`
		}
		if json.Unmarshal(m.InferenceOfflineInfo, &offline) == nil && offline.OfflineTime != "" {
			card.OfflineAt = offline.OfflineTime
		}
	}
	return card
}

func qwenModalityList(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var many []string
	if err := json.Unmarshal(raw, &many); err != nil {
		var one string
		if err := json.Unmarshal(raw, &one); err != nil || one == "" {
			return nil
		}
		many = []string{one}
	}
	out := make([]string, 0, len(many))
	for _, modality := range many {
		if lower := strings.ToLower(strings.TrimSpace(modality)); lower != "" {
			out = append(out, lower)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
