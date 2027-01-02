package gateway

import (
	"context"
	"crypto/tls"
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
)

func TestSearchDialCancellation(t *testing.T) {
	for _, tc := range []struct {
		name, status, cause, endedBy string
		failures                     int
	}{
		{"client canceled", "aborted", causeCanceled, meter.EndedByClient, 0},
		{"connection failed", "error", causeUnreachable, "", 1},
		{"canceled after handshake failure", "error", causeUnreachable, "", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			eachLedger(t, func(t *testing.T, e *env) {
				statsSession(t, e)
				// A TLS handshake with a plain HTTP server fails before the
				// search is sent. In the first case the caller leaves first.
				m := searchServer(t, e, func(http.ResponseWriter, *http.Request) {
					t.Error("search reached the provider")
				})
				m.Upstream.URL = strings.Replace(m.Upstream.URL, "http:", "https:", 1)
				m.ProxyProfile = "direct"
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				late := tc.name == "canceled after handshake failure"
				if late {
					ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
						if err != nil {
							cancel()
						}
					}})
				} else if tc.endedBy == meter.EndedByClient {
					ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{TLSHandshakeStart: cancel})
				}
				r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/search", strings.NewReader(searchBody))
				r.Header.Set("Authorization", "Bearer kb")
				r.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				e.requestHandler().ServeHTTP(w, r)
				e.g.Bus.Wait()

				if late && ctx.Err() != context.Canceled {
					t.Fatal("did not cancel after a failed handshake")
				}
				if w.Code != http.StatusBadGateway {
					t.Fatalf("search status %d, want 502", w.Code)
				}
				id := w.Header().Get("X-Tollarch-Request-Id")
				row := auditRowOf(t, e, id)
				if row.Status != tc.status || row.Cause != tc.cause || row.Charge != chargeNotBilled || row.CostPending {
					t.Errorf("status=%s cause=%s charge=%s pending=%v", row.Status, row.Cause, row.Charge, row.CostPending)
				}
				if len(row.Attempts) != 1 || row.Attempts[0].Status != "error" || row.Attempts[0].FailureStage != model.StageTLS || row.Attempts[0].EndedBy != tc.endedBy {
					t.Errorf("attempts %+v", row.Attempts)
				}
				now := time.Now().UTC().Add(time.Second)
				e.g.SetRouterClock(func() time.Time { return now })
				bucket := statsBucket{Requests: 1, Errors: tc.failures}
				checkLiveAndHistory(t, e, bucket, bucket, map[string]statsBucket{"plugin:search-mock": bucket})
				for filter, want := range map[string]int{"status=provider_failure": tc.failures, "status=canceled": 1 - tc.failures, "cause=canceled": 1 - tc.failures} {
					var got listedRequests
					readAsAdmin(t, e, "audit?type=search&"+filter, &got)
					if got.Matched != want || len(got.Rows) != want || want == 1 && got.Rows[0].RequestID != id {
						t.Errorf("%s: matched %d, rows %v, want %d", filter, got.Matched, requestIDs(got.Rows), want)
					}
				}
				export := limitsResponse(e, http.MethodGet, "/admin/api/audit.csv?type=search&status=provider_failure", "alice", "", "")
				rows, err := csv.NewReader(export.Body).ReadAll()
				if export.Code != http.StatusOK || err != nil || len(rows) != 1+tc.failures || tc.failures == 1 && rows[1][indexCSVColumns(rows[0])["request_id"]] != id {
					t.Errorf("provider failure CSV: status %d, rows %v, err %v", export.Code, rows, err)
				}
			})
		})
	}
}
