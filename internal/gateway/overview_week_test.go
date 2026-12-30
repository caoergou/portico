package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestOverviewTrendBounds(t *testing.T) {
	// Only whole currency units are used here so sums can be checked exactly.
	type totals struct{ calls, errors, usd, cny int }
	type counts struct {
		Calls, Errors int
		Cost          struct{ USD, CNY int }
	}
	for _, storage := range []string{"memory", "sqlite"} {
		t.Run(storage, func(t *testing.T) {
			ledger := meter.New()
			g := New(&config.Config{
				PublicURL: "http://tollarch.test",
				Users:     map[string]config.User{"alice": {Groups: []string{"admins"}}, "bob": {}},
				Groups:    map[string]config.Group{"admins": {Admin: true}},
			}, nil, ledger, catalog.New())
			defer g.Access.Close()
			defer ledger.Close()
			if storage == "sqlite" {
				if err := g.Access.UseStore(filepath.Join(t.TempDir(), "state.sqlite")); err != nil {
					t.Fatal(err)
				}
				if err := ledger.AttachStore(g.Access.Store()); err != nil {
					t.Fatal(err)
				}
			}
			start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC) // Tuesday
			g.SetRouterClock(func() time.Time { return start.Add(12 * time.Hour) })
			// The Monday before the selected range is also its first weekly label.
			before := overviewRow(start.Add(-time.Nanosecond), "monday", 8)
			before.Status = "error"
			last := overviewRow(start.AddDate(0, 0, 60).Add(-time.Nanosecond), "day-60", 2)
			last.Status, last.Dims[0].Currency = "error", "CNY"
			for _, row := range []meter.Row{
				before, overviewRow(start, "tuesday", 1), last,
				overviewRow(start.AddDate(0, 0, 60), "day-61", 4),
				overviewRow(start.AddDate(0, 0, 61), "day-62", 16),
				overviewRow(start.AddDate(0, 0, 102), "day-103", 32),
			} {
				if err := ledger.Record(row); err != nil {
					t.Fatal(err)
				}
			}
			statsSession(t, &env{t: t, g: g})
			session := httptest.NewRecorder()
			setSession(g, session, "alice", time.Hour)
			handler := g.Handler()
			for _, tc := range []struct {
				name, query, bucket, first string
				length                     int
				want                       totals
			}{
				{"daily_60", "?from=2026-09-01&to=2026-10-30", "day", "2026-09-01", 60, totals{2, 1, 1, 2}},
				{"weekly_61", "?from=2026-09-01&to=2026-10-31", "week", "2026-08-31", 9, totals{3, 1, 5, 2}},
				{"weekly_102", "?from=2026-09-01&to=2026-12-11", "week", "2026-08-31", 15, totals{4, 1, 21, 2}},
				{"monday", "?from=2026-08-31&to=2026-12-11", "week", "2026-08-31", 15, totals{5, 2, 29, 2}},
				{"classic", "", "day", "2026-08-19", 14, totals{1, 0, 1, 0}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					req := httptest.NewRequest(http.MethodGet, "/admin/api/overview"+tc.query, nil)
					for _, cookie := range session.Result().Cookies() {
						req.AddCookie(cookie)
					}
					w := httptest.NewRecorder()
					handler.ServeHTTP(w, req)
					if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Request-Id") == "" {
						t.Fatalf("invalid overview response, HTTP %d", w.Code)
					}
					var got struct {
						counts
						Bucket string
						Daily  []struct {
							counts
							Day string
						}
					}
					if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
						t.Fatal(err)
					}
					if got.Bucket != tc.bucket || len(got.Daily) != tc.length || got.Daily[0].Day != tc.first {
						t.Fatalf("unexpected trend: %s, %d buckets", got.Bucket, len(got.Daily))
					}
					total := totals{got.Calls, got.Errors, got.Cost.USD, got.Cost.CNY}
					var trend totals
					for _, b := range got.Daily {
						trend.calls += b.Calls
						trend.errors += b.Errors
						trend.usd += b.Cost.USD
						trend.cny += b.Cost.CNY
					}
					wantTrend := tc.want
					if tc.query == "" {
						// August 31 belongs to the 14-day trend only.
						wantTrend = totals{2, 1, 9, 0}
					}
					if total != tc.want || trend != wantTrend {
						t.Fatalf("total %+v, want %+v; trend %+v, want %+v", total, tc.want, trend, wantTrend)
					}
				})
			}
		})
	}
}
