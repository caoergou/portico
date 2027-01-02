package quota_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/quota"
)

type abortOnFrame struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (w abortOnFrame) Write(b []byte) (int, error) {
	n, err := w.ResponseRecorder.Write(b)
	if len(b) > 0 {
		w.cancel()
	}
	return n, err
}

func TestCanceledStreamSettlesKnownUsage(t *testing.T) {
	for _, tc := range []struct {
		name, frame string
		amount      sql.NullInt64
		estimated   bool
	}{
		{"reported", `{"choices":[],"usage":{"prompt_tokens":75,"completion_tokens":25}}`, sql.NullInt64{Int64: 100, Valid: true}, false},
		{"before text", `{"choices":[{"index":0,"delta":{"role":"assistant"}}]}`, sql.NullInt64{}, false},
		{"estimated", `{"choices":[{"index":0,"delta":{"content":"first"}}]}`, sql.NullInt64{Int64: 4, Valid: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hits atomic.Int64
			release := make(chan struct{})
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if hits.Add(1) > 1 {
					fmt.Fprint(w, reply)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprintf(w, "data: %s\n\n", tc.frame)
				w.(http.Flusher).Flush()
				<-release
			}))
			defer up.Close()
			defer close(release)
			budget := int64(220)
			g := gatewayFor(t, int(budget), catalog.New(), plugin("primary", up.URL, 1, 1))
			h := g.Handler()
			streamCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			body := strings.TrimSuffix(request, "}") + `,"stream":true}`
			// Force the next request's bound above what remains after the reported charge.
			nextBody := strings.Replace(request, "hello", strings.Repeat("x", 45), 1)
			req := httptest.NewRequestWithContext(streamCtx, http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+fixtureKey)
			rec := httptest.NewRecorder()
			h.ServeHTTP(abortOnFrame{rec, cancel}, req)
			id := rec.Header().Get("X-Tollarch-Request-Id")
			st := g.Access.SQLiteStore()
			var amount sql.NullInt64
			var status string
			var pending, estimated bool
			var held int
			if err := st.DB().QueryRow(`SELECT microdollars,status,cost_pending,cost_estimated,(SELECT count(*) FROM quota_reservations WHERE request_id=?) FROM ledger_events WHERE request_id=?`, id, id).Scan(&amount, &status, &pending, &estimated, &held); err != nil {
				t.Fatal(err)
			}
			if status != "aborted" || amount != tc.amount || estimated != tc.estimated || pending == tc.amount.Valid || (held == 0) != tc.amount.Valid {
				t.Fatalf("status=%s amount=%v pending=%t estimated=%t held=%d", status, amount, pending, estimated, held)
			}
			wantCode, wantHits := http.StatusPaymentRequired, int64(1)
			if tc.estimated {
				// The same request fits after the smaller estimated charge.
				wantCode, wantHits = http.StatusOK, 2
			}
			if next := send(h, nextBody, ctx); next.Code != wantCode || hits.Load() != wantHits {
				t.Fatalf("next status=%d, hits=%d, body=%s", next.Code, hits.Load(), next.Body)
			}
			if !tc.amount.Valid {
				var settled string
				if err := st.DB().QueryRow(`SELECT settled_at FROM ledger_events WHERE request_id=?`, id).Scan(&settled); err != nil {
					t.Fatal(err)
				}
				ended, err := time.Parse(time.RFC3339Nano, settled)
				if err != nil {
					t.Fatal(err)
				}
				lim := quota.Limit{Layer: "group", Currency: "USD", Period: quota.Monthly, Amount: budget}
				if !errors.Is(reserve(st, "early", budget, ended.Add(time.Minute+59*time.Second), time.UTC, lim), access.ErrBudget) {
					t.Fatal("cancelled request released its hold early")
				}
				if err := reserve(st, "expired", budget, ended.Add(2*time.Minute), time.UTC, lim); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
