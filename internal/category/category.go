// Package category implements standard capability interfaces (web-search@1,
// image-generation@1) with interchangeable vendor adapters and fallback.
package category

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/pricing"
)

// SearchRequest is web-search@1 input.
type SearchRequest struct {
	Query          string   `json:"query"`
	MaxResults     int      `json:"max_results,omitempty"`
	Depth          string   `json:"depth,omitempty"` // basic | advanced
	TimeRange      string   `json:"time_range,omitempty"`
	IncludeDomains []string `json:"include_domains,omitempty"`
}

// SearchResult is one hit.
type SearchResult struct {
	Title       string `json:"title"`
	URL         string `json:"url"`
	Content     string `json:"content"`
	PublishedAt string `json:"published_at,omitempty"`
}

// SearchResponse is web-search@1 output.
type SearchResponse struct {
	Results []SearchResult `json:"results"`
	Answer  string         `json:"answer,omitempty"`
	Vendor  string         `json:"vendor"`
}

// ImageRequest is image-generation@1 input.
type ImageRequest struct {
	Prompt          string   `json:"prompt"`
	Size            string   `json:"size,omitempty"`
	N               int      `json:"n,omitempty"`
	ReferenceImages []string `json:"reference_images,omitempty"`
	OutputFormat    string   `json:"output_format,omitempty"`
}

// Image is one generated image.
type Image struct {
	URL string `json:"url"`
}

// ImageResponse is image-generation@1 output.
type ImageResponse struct {
	Images []Image `json:"images"`
	Vendor string  `json:"vendor"`
}

// Searcher is a web-search vendor adapter.
type Searcher interface {
	Search(ctx context.Context, m *manifest.Manifest, req SearchRequest) (SearchResponse, pricing.Usage, error)
}

// Imager is an image-generation vendor adapter.
type Imager interface {
	Generate(ctx context.Context, m *manifest.Manifest, req ImageRequest) (ImageResponse, pricing.Usage, error)
}

// Built-in adapters by manifest "adapter" name.
var (
	Searchers = map[string]Searcher{"bocha": bocha{}, "exa": exa{}, "tavily": tavily{}, "mock-search": mockSearch{}}
	Imagers   = map[string]Imager{"seedream": seedream{}, "openai-image": openaiImage{}, "mock-image": mockImage{}}
)

// ErrNoVendor means no available vendor could serve the request.
var ErrNoVendor = errors.New("no vendor available")

// Router picks vendors in priority order and rests a vendor that failed.
type Router struct {
	mu      sync.Mutex
	resting map[string]time.Time
	RestFor time.Duration
}

// NewRouter returns a router with a 60s rest after a failure.
func NewRouter() *Router { return &Router{resting: map[string]time.Time{}, RestFor: time.Minute} }

// Vendors lists usable plugins of a category, best first.
func (r *Router) Vendors(plugins []*manifest.Manifest, category string) []*manifest.Manifest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []*manifest.Manifest
	for _, m := range plugins {
		if m.Kind != manifest.KindTool || m.CategoryName() != category || len(m.MissingSecrets()) > 0 {
			continue
		}
		if !hasRegisteredAdapter(category, m.Adapter) {
			continue
		}
		if until, ok := r.resting[m.ID]; ok && time.Now().Before(until) {
			continue
		}
		out = append(out, m)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Priority < out[j].Priority })
	return out
}

func hasRegisteredAdapter(category, adapter string) bool {
	switch category {
	case "web-search":
		_, ok := Searchers[adapter]
		return ok
	case "image-generation":
		_, ok := Imagers[adapter]
		return ok
	default:
		return adapter != ""
	}
}

func (r *Router) rest(id string) {
	r.mu.Lock()
	r.resting[id] = time.Now().Add(r.RestFor)
	r.mu.Unlock()
}

// Attempt is one vendor try, for the meter.
type Attempt struct {
	Plugin *manifest.Manifest
	Usage  pricing.Usage
	Err    error
}

// Search tries vendors until one succeeds.
func (r *Router) Search(ctx context.Context, plugins []*manifest.Manifest, req SearchRequest) (SearchResponse, Attempt, error) {
	return r.SearchWithAdmission(ctx, plugins, req, nil)
}

// ErrSkipVendor means the local policy cannot price or afford this vendor.
var ErrSkipVendor = errors.New("vendor not eligible for this search")

// validateSearchOptions enforces the shared web-search@1 option bounds.
func validateSearchOptions(req SearchRequest) error {
	if strings.TrimSpace(req.Query) == "" || req.MaxResults < 0 || req.MaxResults > 20 ||
		(req.Depth != "" && req.Depth != "basic" && req.Depth != "advanced") ||
		(req.TimeRange != "" && req.TimeRange != "day" && req.TimeRange != "week" && req.TimeRange != "month" && req.TimeRange != "year") {
		return ErrSearchInput
	}
	return nil
}

func validateSearchInput(m *manifest.Manifest, req SearchRequest) error {
	switch m.Adapter {
	case "exa":
		if err := validateSearchOptions(req); err != nil || len(req.IncludeDomains) > 1200 {
			return ErrSearchInput
		}
	case "bocha":
		if err := validateSearchOptions(req); err != nil || req.Depth == "advanced" || len(req.IncludeDomains) > 100 {
			return ErrSearchInput
		}
		for _, domain := range req.IncludeDomains {
			if !bochaDomain(domain) {
				return ErrSearchInput
			}
		}
	case "tavily":
		return validateSearchOptions(req)
	}
	return nil
}

// SearchWithAdmission checks vendor options and maximum usage before each
// vendor, including a backup after a confirmed refusal. A local refusal or
// incompatible backup never rests the vendor.
func (r *Router) SearchWithAdmission(ctx context.Context, plugins []*manifest.Manifest, req SearchRequest, admit func(*manifest.Manifest, pricing.Usage) (context.Context, error)) (SearchResponse, Attempt, error) {
	var last error = ErrNoVendor
	vendors := r.Vendors(plugins, "web-search")
	for _, m := range vendors {
		a, ok := Searchers[m.Adapter]
		if !ok {
			last = fmt.Errorf("%s: unknown adapter %q", m.ID, m.Adapter)
			continue
		}
		if err := validateSearchInput(m, req); err != nil {
			if !errors.Is(last, ErrNoVendor) {
				continue
			}
			return SearchResponse{}, Attempt{}, fmt.Errorf("%w: %w", err, model.ErrProviderNotReached)
		}
		attemptCtx := ctx
		if admit != nil {
			var err error
			attemptCtx, err = admit(m, req.maximumUsage(m))
			if errors.Is(err, ErrSkipVendor) {
				last = err
				continue
			}
			if err != nil {
				return SearchResponse{}, Attempt{}, err
			}
		}
		resp, u, err := a.Search(attemptCtx, m, req)
		if err == nil {
			resp.Vendor = m.ID
			return resp, Attempt{Plugin: m, Usage: u}, nil
		}
		if errors.Is(err, ErrSearchInput) {
			if !errors.Is(last, ErrNoVendor) {
				continue
			}
			return SearchResponse{}, Attempt{}, fmt.Errorf("%w: %w", err, model.ErrProviderNotReached)
		}
		r.rest(m.ID)
		safe := errors.Is(err, model.ErrProviderNotReached) || errors.Is(err, ErrSearchRefused) || m.Adapter == "mock-search"
		if ctx.Err() != nil || len(u) > 0 || !safe {
			return SearchResponse{}, Attempt{Plugin: m, Usage: u, Err: err}, err
		}
		last = fmt.Errorf("%s: %w", m.ID, err)
	}
	return SearchResponse{}, Attempt{}, last
}

func (req SearchRequest) maximumUsage(m *manifest.Manifest) pricing.Usage {
	switch m.Adapter {
	case "exa":
		return exaUsage(req.Depth, req.MaxResults)
	case "mock-search":
		return mockSearchUsage(m)
	case "bocha":
		return pricing.Usage{"call": 1}
	case "tavily":
		switch req.Depth {
		case "", "basic":
			return pricing.Usage{"credit": 1}
		case "advanced":
			return pricing.Usage{"credit": 2}
		}
	}
	return nil
}

// Generate tries image vendors until one succeeds.
func (r *Router) Generate(ctx context.Context, plugins []*manifest.Manifest, req ImageRequest) (ImageResponse, Attempt, error) {
	var last error = ErrNoVendor
	for _, m := range r.Vendors(plugins, "image-generation") {
		a, ok := Imagers[m.Adapter]
		if !ok {
			last = fmt.Errorf("%s: unknown adapter %q", m.ID, m.Adapter)
			continue
		}
		resp, u, err := a.Generate(ctx, m, req)
		if err == nil {
			resp.Vendor = m.ID
			return resp, Attempt{Plugin: m, Usage: u}, nil
		}
		r.rest(m.ID)
		last = fmt.Errorf("%s: %w", m.ID, err)
	}
	return ImageResponse{}, Attempt{}, last
}
