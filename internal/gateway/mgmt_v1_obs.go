package gateway

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

const (
	mgmtObsDefaultLimit = 100
	mgmtObsMaxLimit     = 500
)

// forbiddenObsKeyParams lists query parameter names that could carry a
// plaintext API key or bearer token. Passing any of them is rejected with 400
// so credentials never appear in URLs, proxy logs, or referer headers.
var forbiddenObsKeyParams = map[string]struct{}{
	"api_key":       {},
	"apikey":        {},
	"key":           {},
	"token":         {},
	"access_token":  {},
	"secret":        {},
	"bearer":        {},
	"x-api-key":     {},
	"authorization": {},
}

type mgmtObsCursor struct {
	CreatedAt  string `json:"t"`
	ID         string `json:"i"`
	FilterHash string `json:"f,omitempty"`
}

func computeMgmtObsFilterHash(f meter.UsageFilter, externalID string) string {
	users := append([]string(nil), f.UserIDs...)
	sort.Strings(users)
	var fromStr, toStr string
	if !f.From.IsZero() {
		fromStr = f.From.UTC().Format(time.RFC3339Nano)
	}
	if !f.To.IsZero() {
		toStr = f.To.UTC().Format(time.RFC3339Nano)
	}
	canonical := strings.Join([]string{
		f.UserID,
		strings.Join(users, ","),
		f.KeyID,
		externalID,
		f.ChannelID,
		f.Model,
		f.Status,
		fromStr,
		toStr,
	}, "\x00")
	sum := sha256.Sum256([]byte(canonical))
	return hex.EncodeToString(sum[:8])
}

func encodeMgmtObsCursor(createdAt time.Time, id, filterHash string) string {
	raw, err := json.Marshal(mgmtObsCursor{
		CreatedAt:  createdAt.UTC().Format(time.RFC3339Nano),
		ID:         id,
		FilterHash: filterHash,
	})
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeMgmtObsCursor(raw, expectedFilterHash string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		return time.Time{}, "", errors.New("invalid cursor encoding")
	}
	var c mgmtObsCursor
	if err := json.Unmarshal(b, &c); err != nil {
		return time.Time{}, "", errors.New("invalid cursor payload")
	}
	if strings.TrimSpace(c.CreatedAt) == "" || strings.TrimSpace(c.ID) == "" {
		return time.Time{}, "", errors.New("cursor missing required fields")
	}
	if c.FilterHash != "" && expectedFilterHash != "" && c.FilterHash != expectedFilterHash {
		return time.Time{}, "", errors.New("cursor filter mismatch")
	}
	t, err := time.Parse(time.RFC3339Nano, c.CreatedAt)
	if err != nil {
		return time.Time{}, "", errors.New("invalid cursor timestamp")
	}
	return t.UTC(), c.ID, nil
}

type mgmtObsRequestRow struct {
	ID                string     `json:"id"`
	RequestID         string     `json:"request_id"`
	Principal         string     `json:"principal"`
	PrincipalKind     string     `json:"principal_kind"`
	KeyID             string     `json:"key_id,omitempty"`
	KeyName           string     `json:"key_name,omitempty"`
	ExternalID        string     `json:"external_id,omitempty"`
	Capability        string     `json:"capability,omitempty"`
	ChannelID         string     `json:"channel_id,omitempty"`
	DeploymentID      string     `json:"deployment_id,omitempty"`
	RequestedModel    string     `json:"requested_model,omitempty"`
	UpstreamModel     string     `json:"upstream_model,omitempty"`
	Protocol          string     `json:"protocol,omitempty"`
	Status            string     `json:"status"`
	Settled           bool       `json:"settled"`
	HTTPStatus        *int       `json:"http_status,omitempty"`
	InputTokens       *int64     `json:"input_tokens,omitempty"`
	OutputTokens      *int64     `json:"output_tokens,omitempty"`
	CacheReadTokens   *int64     `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens  *int64     `json:"cache_write_tokens,omitempty"`
	Microdollars      *int64     `json:"microdollars,omitempty"`
	Currency          string     `json:"currency,omitempty"`
	NativeCurrency    string     `json:"native_currency,omitempty"`
	NativeCostMicros  int64      `json:"native_cost_micros,omitempty"`
	FXRateBps         int64      `json:"fx_rate_bps,omitempty"`
	SettledCostMicros int64      `json:"settled_cost_micros,omitempty"`
	OrgShareBps       int        `json:"org_share_bps,omitempty"`
	PriceSource       string     `json:"price_source"`
	CostStatus        string     `json:"cost_status"`
	CostPending       bool       `json:"cost_pending"`
	CostEstimated     bool       `json:"cost_estimated,omitempty"`
	QuotaExempt       bool       `json:"quota_exempt,omitempty"`
	LatencyMS         int64      `json:"latency_ms"`
	ErrorCode         string     `json:"error_code,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	SettledAt         *time.Time `json:"settled_at,omitempty"`
}

func ledgerEventToMgmtObsRow(ev meter.LedgerEvent) mgmtObsRequestRow {
	settled := ev.Status != "pending"
	var settledAt *time.Time
	if settled && ev.SettledAt != nil && !ev.SettledAt.IsZero() {
		t := ev.SettledAt.UTC()
		settledAt = &t
	}
	nativeCur := ""
	var nativeMicros, fxBps, settledMicros int64
	var orgBps int
	if settled && !ev.CostPending && ev.Microdollars != nil && ev.PriceSource != "unknown" {
		nativeCur = strings.ToUpper(strings.TrimSpace(ev.NativeCurrency))
		nativeMicros = ev.NativeCostMicros
		fxBps = ev.FXRateBps
		settledMicros = ev.SettledCostMicros
		orgBps = ev.OrgShareBps
	}
	return mgmtObsRequestRow{
		ID:                ev.ID,
		RequestID:         ev.RequestID,
		Principal:         ev.UserID,
		PrincipalKind:     usagePrincipalKind(ev.PrincipalKind, ev.UserID),
		KeyID:             ev.KeyID,
		KeyName:           ev.KeyName,
		Capability:        ev.Capability,
		ChannelID:         ev.ChannelID,
		DeploymentID:      ev.DeploymentID,
		RequestedModel:    ev.RequestedModel,
		UpstreamModel:     ev.UpstreamModel,
		Protocol:          ev.Protocol,
		Status:            ev.Status,
		Settled:           settled,
		HTTPStatus:        ev.HTTPStatus,
		InputTokens:       ev.InputTokens,
		OutputTokens:      ev.OutputTokens,
		CacheReadTokens:   ev.CacheReadTokens,
		CacheWriteTokens:  ev.CacheWriteTokens,
		Microdollars:      ev.Microdollars,
		Currency:          ev.Currency,
		NativeCurrency:    nativeCur,
		NativeCostMicros:  nativeMicros,
		FXRateBps:         fxBps,
		SettledCostMicros: settledMicros,
		OrgShareBps:       orgBps,
		PriceSource:       ev.PriceSource,
		CostStatus:        costVerdict(meter.VerdictRow(ev, true)),
		CostPending:       ev.CostPending,
		CostEstimated:     ev.CostEstimated,
		QuotaExempt:       ev.QuotaExempt,
		LatencyMS:         ev.LatencyMS,
		ErrorCode:         ev.ErrorCode,
		CreatedAt:         ev.CreatedAt.UTC(),
		SettledAt:         settledAt,
	}
}

type mgmtObsParsedQuery struct {
	filter     meter.UsageFilter
	externalID string
	filterHash string
	limit      int
	emptySet   bool
}

func parseMgmtObsQuery(r *http.Request, tok *access.IntegrationToken, allowCursor bool) (mgmtObsParsedQuery, string) {
	q := r.URL.Query()
	for name := range q {
		if _, forbidden := forbiddenObsKeyParams[strings.ToLower(strings.TrimSpace(name))]; forbidden {
			return mgmtObsParsedQuery{}, "Plaintext keys or tokens are not accepted as query parameters; use key_id instead."
		}
	}

	out := mgmtObsParsedQuery{
		limit: mgmtObsDefaultLimit,
		filter: meter.UsageFilter{
			KeyID:     strings.TrimSpace(q.Get("key_id")),
			ChannelID: strings.TrimSpace(q.Get("channel")),
			Model:     strings.TrimSpace(q.Get("model")),
			Status:    strings.TrimSpace(q.Get("status")),
		},
		externalID: strings.TrimSpace(q.Get("external_id")),
	}

	principal := strings.TrimSpace(q.Get("principal"))
	if tok != nil && !tok.AllowsAllPrincipals() {
		if principal != "" {
			if !tok.AllowsPrincipal(principal) {
				out.emptySet = true
			} else {
				out.filter.UserID = principal
			}
		} else {
			if len(tok.Principals) == 0 {
				out.emptySet = true
			} else {
				out.filter.UserIDs = append([]string(nil), tok.Principals...)
			}
		}
	} else if principal != "" {
		out.filter.UserID = principal
	}

	if out.externalID != "" {
		out.emptySet = true
	}

	if fromRaw := strings.TrimSpace(q.Get("from")); fromRaw != "" {
		t, _, err := parseQueryTime(fromRaw)
		if err != nil {
			return mgmtObsParsedQuery{}, "Enter from as YYYY-MM-DD or an RFC 3339 timestamp."
		}
		out.filter.From = t
	}
	if toRaw := strings.TrimSpace(q.Get("to")); toRaw != "" {
		t, err := parseQueryEnd(toRaw)
		if err != nil {
			return mgmtObsParsedQuery{}, "Enter to as YYYY-MM-DD or an RFC 3339 timestamp."
		}
		out.filter.To = t
	}
	if !out.filter.From.IsZero() && !out.filter.To.IsZero() && out.filter.From.After(out.filter.To) {
		return mgmtObsParsedQuery{}, "The from timestamp must not be after to."
	}

	out.filterHash = computeMgmtObsFilterHash(out.filter, out.externalID)

	if allowCursor {
		if limitRaw := strings.TrimSpace(q.Get("limit")); limitRaw != "" {
			n, err := strconv.Atoi(limitRaw)
			if err != nil || n < 1 || n > mgmtObsMaxLimit {
				return mgmtObsParsedQuery{}, "Enter limit as an integer from 1 to 500."
			}
			out.limit = n
		}
		if cursorRaw := strings.TrimSpace(q.Get("cursor")); cursorRaw != "" {
			t, id, err := decodeMgmtObsCursor(cursorRaw, out.filterHash)
			if err != nil {
				return mgmtObsParsedQuery{}, "Invalid pagination cursor or filter mismatch."
			}
			out.filter.AfterCreatedAt = t
			out.filter.AfterID = id
		}
	}

	return out, ""
}

func (g *Gateway) handleMgmtListRequests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tok := integrationTokenFrom(r.Context())
	pq, errMsg := parseMgmtObsQuery(r, tok, true)
	if errMsg != "" {
		writeMgmtV1Error(w, http.StatusBadRequest, "invalid_request", errMsg)
		return
	}
	if pq.emptySet {
		writeJSON(w, http.StatusOK, map[string]any{
			"requests":    []mgmtObsRequestRow{},
			"next_cursor": "",
			"has_more":    false,
		})
		return
	}

	pq.filter.Limit = pq.limit + 1
	events, err := g.Ledger.QueryHistoryAsc(r.Context(), pq.filter)
	if err != nil {
		writeMgmtV1Error(w, http.StatusInternalServerError, "ledger_error", "Failed to query request ledger.")
		return
	}
	hasMore := len(events) > pq.limit
	if hasMore {
		events = events[:pq.limit]
	}

	rows := make([]mgmtObsRequestRow, 0, len(events))
	for _, ev := range events {
		rows = append(rows, ledgerEventToMgmtObsRow(ev))
	}
	nextCursor := ""
	if hasMore && len(events) > 0 {
		last := events[len(events)-1]
		nextCursor = encodeMgmtObsCursor(last.CreatedAt, last.ID, pq.filterHash)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"requests":    rows,
		"next_cursor": nextCursor,
		"has_more":    hasMore,
	})
}

type mgmtObsCurrencyTotal struct {
	Microdollars int64   `json:"microdollars"`
	Cost         float64 `json:"cost"`
}

type mgmtObsUsageBucket struct {
	Key               string                          `json:"key"`
	RequestCount      int64                           `json:"request_count"`
	SettledCount      int64                           `json:"settled_count"`
	PendingCount      int64                           `json:"pending_count"`
	CostPendingCount  int64                           `json:"cost_pending_count"`
	EstimatedRequests int64                           `json:"estimated_requests,omitempty"`
	InputTokens       int64                           `json:"input_tokens"`
	OutputTokens      int64                           `json:"output_tokens"`
	CacheReadTokens   int64                           `json:"cache_read_tokens"`
	CacheWriteTokens  int64                           `json:"cache_write_tokens"`
	TotalsByCurrency  map[string]mgmtObsCurrencyTotal `json:"totals_by_currency"`
}

func toMgmtObsBucket(src meter.UsageAggregateBucket) mgmtObsUsageBucket {
	totals := make(map[string]mgmtObsCurrencyTotal, len(src.MicrosByCurrency))
	for cur, micros := range src.MicrosByCurrency {
		totals[cur] = mgmtObsCurrencyTotal{
			Microdollars: micros,
			Cost:         float64(micros) / 1_000_000.0,
		}
	}
	return mgmtObsUsageBucket{
		Key:               src.Key,
		RequestCount:      src.RequestCount,
		SettledCount:      src.SettledCount,
		PendingCount:      src.PendingCount,
		CostPendingCount:  src.CostPendingCount,
		EstimatedRequests: src.EstimatedRequests,
		InputTokens:       src.InputTokens,
		OutputTokens:      src.OutputTokens,
		CacheReadTokens:   src.CacheReadTokens,
		CacheWriteTokens:  src.CacheWriteTokens,
		TotalsByCurrency:  totals,
	}
}

func sortedMgmtObsBuckets(m map[string]*meter.UsageAggregateBucket) []mgmtObsUsageBucket {
	out := make([]mgmtObsUsageBucket, 0, len(m))
	for _, b := range m {
		out = append(out, toMgmtObsBucket(*b))
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].Key < out[j].Key
	})
	return out
}

func (g *Gateway) handleMgmtGetUsage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	tok := integrationTokenFrom(r.Context())
	pq, errMsg := parseMgmtObsQuery(r, tok, false)
	if errMsg != "" {
		writeMgmtV1Error(w, http.StatusBadRequest, "invalid_request", errMsg)
		return
	}

	if pq.emptySet {
		writeJSON(w, http.StatusOK, map[string]any{
			"request_count":      int64(0),
			"settled_count":      int64(0),
			"pending_count":      int64(0),
			"cost_pending_count": int64(0),
			"estimated_requests": int64(0),
			"input_tokens":       int64(0),
			"output_tokens":      int64(0),
			"cache_read_tokens":  int64(0),
			"cache_write_tokens": int64(0),
			"totals_by_currency": map[string]mgmtObsCurrencyTotal{},
			"by_principal":       []mgmtObsUsageBucket{},
			"by_model":           []mgmtObsUsageBucket{},
			"by_channel":         []mgmtObsUsageBucket{},
		})
		return
	}

	sum, err := g.Ledger.AggregateUsage(r.Context(), pq.filter)
	if err != nil {
		slog.Error("could not add up the usage", "error", err)
		writeMgmtV1Error(w, http.StatusInternalServerError, "ledger_error", "Failed to query usage ledger.")
		return
	}
	total := toMgmtObsBucket(sum.Total)

	writeJSON(w, http.StatusOK, map[string]any{
		"request_count":      total.RequestCount,
		"settled_count":      total.SettledCount,
		"pending_count":      total.PendingCount,
		"cost_pending_count": total.CostPendingCount,
		"estimated_requests": total.EstimatedRequests,
		"input_tokens":       total.InputTokens,
		"output_tokens":      total.OutputTokens,
		"cache_read_tokens":  total.CacheReadTokens,
		"cache_write_tokens": total.CacheWriteTokens,
		"totals_by_currency": total.TotalsByCurrency,
		"by_principal":       sortedMgmtObsBuckets(sum.ByPrincipal),
		"by_model":           sortedMgmtObsBuckets(sum.ByModel),
		"by_channel":         sortedMgmtObsBuckets(sum.ByChannel),
	})
}
