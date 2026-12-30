package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/caoergou/tollarch/internal/manifest"
)

// directory is how one supplier publishes its model list. compatibleDirectory
// covers the common /models endpoint. A supplier that differs embeds it in its
// own file, overrides what differs and sets Definition.directory. The shared
// listing in models.go stays the same and never names a supplier.
type directory interface {
	// address returns the list address for an account base. Empty means the
	// base must not receive the credential.
	address(d Definition, baseURL string) string
	// budget bounds one whole listing.
	budget() time.Duration
	list(ctx context.Context, q directoryQuery) (ModelList, error)
}

// directoryQuery is one listing with its address and credential resolved.
type directoryQuery struct {
	supplier Definition
	base     string // the account base; empty for the preset address
	url      string
	key      string
	channel  *manifest.Manifest
	do       Transport
}

// fetch reads one bounded response. After HTTP 429 it returns
// ErrCatalogRateLimited with the response headers, so a source may retry.
func (q directoryQuery) fetch(ctx context.Context, address string, header http.Header) ([]byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, nil, errCatalogAddress
	}
	maps.Copy(req.Header, header)
	req.Header.Set("Accept", "application/json")
	resp, err := q.do(q.channel, req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		return nil, nil, errors.New("could not reach the provider model catalog; check the selected connection")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, nil, errors.New("the provider denied model catalog access; check the configured credential and its permissions")
	case http.StatusTooManyRequests:
		return nil, resp.Header, ErrCatalogRateLimited
	default:
		return nil, nil, fmt.Errorf("the provider model catalog returned HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if len(raw) > maxCatalogBytes || err != nil {
		return nil, nil, errors.New("the model catalog response was unreadable or exceeded the size limit")
	}
	return raw, resp.Header, nil
}

// keyHeader sends the credential in one header, or nothing without a credential.
func (q directoryQuery) keyHeader(name, prefix string) http.Header {
	header := http.Header{}
	if q.key != "" {
		header.Set(name, prefix+q.key)
	}
	return header
}

// withQuery adds name and value pairs to an address.
func withQuery(address string, pairs ...string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", errCatalogAddress
	}
	query := u.Query()
	for pair := range slices.Chunk(pairs, 2) {
		query.Set(pair[0], pair[1])
	}
	u.RawQuery = query.Encode()
	return u.String(), nil
}

// modelSet collects valid, distinct model IDs up to maxCatalogModels.
type modelSet struct {
	ids  []string
	seen map[string]bool
	full bool
}

func newModelSet() *modelSet { return &modelSet{ids: []string{}, seen: map[string]bool{}} }

// add reports whether id is new. At the limit it sets full and drops the ID.
func (s *modelSet) add(id string) (bool, error) {
	if id == "" || len(id) > 256 || strings.ContainsFunc(id, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return false, errors.New("the model catalog contains an invalid deployment ID")
	}
	if s.seen[id] {
		return false, nil
	}
	if len(s.ids) == maxCatalogModels {
		s.full = true
		return false, nil
	}
	s.seen[id] = true
	s.ids = append(s.ids, id)
	return true, nil
}

// onePage builds the list of a directory that answers in one response.
func (q directoryQuery) onePage(ids []string, more bool) (ModelList, error) {
	set := newModelSet()
	for _, id := range ids {
		if _, err := set.add(strings.TrimPrefix(id, q.supplier.catalogIDPrefix)); err != nil {
			return ModelList{}, err
		}
		if set.full {
			break
		}
	}
	return ModelList{Models: set.ids, Truncated: more || set.full}, nil
}

// compatibleDirectory reads an OpenAI-style or Anthropic-style /models endpoint.
type compatibleDirectory struct{}

func (compatibleDirectory) budget() time.Duration { return 15 * time.Second }

func (compatibleDirectory) address(d Definition, baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if region := d.regionForBase(base); region != nil {
		if region.catalogURL == "" || !matchesHTTPSOrigin(base, region.catalogURL) {
			return ""
		}
		return region.catalogURL
	}
	if d.CatalogAuth == "bearer" && base == d.endpoints["anthropic"] && matchesHTTPSOrigin(base, d.CatalogURL) {
		return d.CatalogURL
	}
	return catalogURLForOverride(baseURL, d.CatalogAuth)
}

func (compatibleDirectory) list(ctx context.Context, q directoryQuery) (ModelList, error) {
	baseAddr, header := q.url, http.Header{}
	switch q.supplier.CatalogAuth {
	case "anthropic":
		header = q.keyHeader("x-api-key", "")
		header.Set("anthropic-version", "2023-06-01")
		var err error
		if baseAddr, err = withQuery(baseAddr, "limit", fmt.Sprint(maxCatalogModels)); err != nil {
			return ModelList{}, err
		}
	case "api-key":
		// Azure OpenAI 静态密钥目录查询仅使用 api-key 请求头，不附带 Authorization 或 x-api-key。
		header = q.keyHeader("api-key", "")
	default:
		header = q.keyHeader("Authorization", "Bearer ")
	}

	set := newModelSet()
	cards := map[string]ModelCard{}
	var allItems []compatibleModelItem
	var firstHeader http.Header
	cursor := ""
	seenCursors := map[string]bool{}
	moreRemaining := false

	for pageIdx := 0; pageIdx < 20; pageIdx++ {
		address := baseAddr
		if cursor != "" {
			var err error
			if address, err = withQuery(baseAddr, "after_id", cursor); err != nil {
				return ModelList{}, err
			}
		}
		raw, respHeader, err := q.fetch(ctx, address, header)
		if err != nil {
			return ModelList{}, err
		}
		if pageIdx == 0 {
			firstHeader = respHeader
		}
		var page struct {
			Data          []compatibleModelItem `json:"data"`
			HasMore       bool                  `json:"has_more"`
			LastCursor    string                `json:"last_id"`
			NextPageToken string                `json:"nextPageToken"`
		}
		err = json.Unmarshal(raw, &page)
		if err != nil && q.supplier.catalogArray {
			err = json.Unmarshal(raw, &page.Data)
		}
		if err != nil || page.Data == nil {
			return ModelList{}, errCatalogInvalid
		}
		for _, item := range page.Data {
			trimmed := strings.TrimPrefix(item.ID, q.supplier.catalogIDPrefix)
			added, addErr := set.add(trimmed)
			if addErr != nil {
				return ModelList{}, addErr
			}
			if set.full {
				break
			}
			if added {
				item.ID = trimmed
				allItems = append(allItems, item)
				var price listPrice
				if q.supplier.listPrice != nil {
					price, item.Pricing = q.supplier.listPrice(item), nil // read once, by the rule of the supplier
				}
				card, ok := item.inlineCard()
				card.Price, card.PriceStated = price.quote, price.stated
				if price.quote != nil {
					card.suggestRate(price.quote.InputMicrosPer1M, price.quote.OutputMicrosPer1M)
				}
				if ok || card.PriceStated {
					cards[trimmed] = card
				}
			}
		}
		nextCursor := strings.TrimSpace(page.LastCursor)
		if q.supplier.CatalogAuth == "anthropic" && page.HasMore && nextCursor != "" && !seenCursors[nextCursor] && !set.full && len(page.Data) > 0 {
			seenCursors[nextCursor] = true
			cursor = nextCursor
			continue
		}
		moreRemaining = page.HasMore || page.NextPageToken != ""
		break
	}

	if q.supplier.probeRelays && len(allItems) > 0 {
		runMatchingRelayProbers(ctx, q, firstHeader, allItems, cards)
	}
	var outCards map[string]ModelCard
	if len(cards) > 0 {
		outCards = cards
	}
	return ModelList{Models: set.ids, Cards: outCards, Truncated: moreRemaining || set.full}, nil
}
