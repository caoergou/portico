package gateway

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

const (
	operatorRequestsDefault = 50
	operatorRequestsMax     = 500
	operatorRequestsWindow  = 24 * time.Hour
)

// OperatorRequest is one recorded request on the operator socket. It never
// holds what the member sent or received.
type OperatorRequest struct {
	Time          time.Time `json:"time"`
	RequestID     string    `json:"request_id"`
	User          string    `json:"user"`
	Key           string    `json:"key,omitempty"`
	KeyID         string    `json:"key_id,omitempty"`
	Client        string    `json:"client,omitempty"`
	ClientVersion string    `json:"client_version,omitempty"`
	ClientIP      string    `json:"client_ip,omitempty"`
	Session       string    `json:"session,omitempty"`
	Model         string    `json:"model,omitempty"`
	UpstreamModel string    `json:"upstream_model,omitempty"`
	Provider      string    `json:"provider,omitempty"`
	Status        string    `json:"status"`
	HTTPStatus    int       `json:"http_status,omitempty"` // of the last provider call
	Cause         string    `json:"cause,omitempty"`
	Error         string    `json:"error,omitempty"`
	Calls         int       `json:"calls"` // provider calls made

	Upload      *meter.Upload `json:"upload,omitempty"`        // before latency_ms starts
	FirstByteMS *int64        `json:"first_byte_ms,omitempty"` // of the last provider call
	LatencyMS   int64         `json:"latency_ms"`
}

// operatorTime reads a moment, or a duration before now.
func operatorTime(text string, now time.Time) (time.Time, error) {
	if d, err := time.ParseDuration(text); err == nil {
		if d < 0 {
			return time.Time{}, errors.New("a duration must be positive")
		}
		return now.Add(-d), nil
	}
	return time.Parse(time.RFC3339, text)
}

func operatorRequestFilter(r *http.Request, now time.Time) (meter.UsageFilter, error) {
	q := r.URL.Query()
	get := func(name string) string { return strings.TrimSpace(q.Get(name)) }
	f := meter.UsageFilter{UserID: get("user"), Key: get("key"), SessionKeyHash: get("session"), RequestID: get("request_id"),
		Status: get("status"), Limit: operatorRequestsDefault}
	if text := get("limit"); text != "" {
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > operatorRequestsMax {
			return f, errors.New("limit must be between 1 and " + strconv.Itoa(operatorRequestsMax))
		}
		f.Limit = n
	}
	var err error
	if text := get("since"); text != "" {
		if f.From, err = operatorTime(text, now); err != nil {
			return f, errors.New("since must be a duration such as 2h or an RFC 3339 time")
		}
	} else if f.RequestID == "" {
		f.From = now.Add(-operatorRequestsWindow)
	}
	if text := get("until"); text != "" {
		if f.To, err = operatorTime(text, now); err != nil {
			return f, errors.New("until must be a duration such as 30m or an RFC 3339 time")
		}
	}
	return f, nil
}

func (g *Gateway) handleOperatorRequests(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	filter, err := operatorRequestFilter(r, time.Now().UTC())
	if err != nil {
		operatorError(w, http.StatusBadRequest, err.Error())
		return
	}
	events, err := g.Ledger.QueryHistory(r.Context(), filter)
	if err != nil {
		operatorError(w, http.StatusInternalServerError, "could not read the request records")
		return
	}
	rows := make([]meter.Row, len(events))
	for i, ev := range events {
		rows[i] = meter.EventRow(ev)
	}
	if err := g.Ledger.AddUploads(r.Context(), rows); err != nil {
		operatorError(w, http.StatusInternalServerError, "could not read the request records")
		return
	}
	if err := g.Ledger.AddSources(r.Context(), rows); err != nil {
		operatorError(w, http.StatusInternalServerError, "could not read the request records")
		return
	}
	names := g.connectionNames()
	out := make([]OperatorRequest, 0, len(rows))
	for _, row := range rows {
		nameAccounts(&row, names)
		item := OperatorRequest{Time: row.Time, RequestID: row.RequestID, User: row.User, Key: row.Key, KeyID: row.KeyID, Client: row.Client, ClientVersion: row.ClientVersion, ClientIP: row.ClientIP,
			Session: row.SessionKeyHash, Model: row.RequestedModel, UpstreamModel: row.UpstreamModel, Status: row.Status, Cause: rowCause(row),
			Error: row.Error, Calls: len(row.Attempts), Upload: row.Upload, LatencyMS: row.LatencyMS}
		if n := len(row.Attempts); n > 0 {
			last := row.Attempts[n-1]
			item.Provider, item.HTTPStatus, item.FirstByteMS = last.AccountName, last.HTTPStatus, last.FirstByteMS
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"requests": out})
}
