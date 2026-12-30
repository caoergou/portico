package meter

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
)

func openTestSQLiteLedger(t testing.TB) (*Ledger, *access.SQLiteStore) {
	t.Helper()
	st, err := access.OpenSQLiteStore(filepath.Join(t.TempDir(), "tollarch.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l, err := NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	return l, st
}

func seedOutlineRow(t testing.TB, l *Ledger, reqID string, at time.Time, attempts []Attempt, dims []Dim, skipped []SkippedChannel, status string, costPending bool) {
	t.Helper()
	ctx := WithSource(context.Background(), Source{Origin: OriginClient})
	id, err := l.BeginAttempt(ctx, AttemptIntent{
		RequestID:      reqID,
		UserID:         "member-1",
		KeyID:          "key-1",
		KeyName:        "laptop",
		Capability:     "model:gpt-5",
		RequestedModel: "gpt-5",
		Client:         "codex",
		CreatedAt:      at,
	})
	if err != nil {
		t.Fatal(err)
	}
	if status == "pending" {
		return
	}
	errCode := ""
	if status == "error" {
		errCode = "upstream_timeout"
	}
	micros := int64(1500)
	if err := l.SettleAttempt(context.Background(), AttemptSettlement{
		ID:           id,
		Status:       status,
		ErrorCode:    errCode,
		LatencyMS:    420,
		CostPending:  costPending,
		Microdollars: &micros,
		Currency:     "USD",
		PriceSource:  "catalog",
		Dims:         dims,
		Attempts:     attempts,
		Skipped:      skipped,
		SettledAt:    at.Add(420 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
}

// A row is decoded once, so its attempts may cost no more allocations than one
// decode of the same JSON. A second decode of any kind goes over the limit.
func TestEachOutlineEvidenceDecodesAttemptsOnce(t *testing.T) {
	attempts := make([]Attempt, 40)
	for i := range attempts {
		attempts[i] = Attempt{Status: "error", HTTPStatus: 429, ConnectionID: "conn-a", DeploymentID: "dep-a", SupplierName: "Provider A", AccountName: "Primary", LatencyMS: 120}
	}
	raw, err := json.Marshal(attempts)
	if err != nil {
		t.Fatal(err)
	}
	const rows = 5
	read := func(l *Ledger, want int) float64 {
		return testing.AllocsPerRun(20, func() {
			visited := 0
			if err := l.EachOutline(t.Context(), UsageFilter{Evidence: true}, func(_ RowRef, r Row) {
				if len(r.Attempts) == want {
					visited++
				}
			}); err != nil || visited != rows {
				t.Fatalf("visited %d rows with %d attempts: %v", visited, want, err)
			}
		})
	}
	ledger := func(attempts []Attempt) *Ledger {
		l, _ := openTestSQLiteLedger(t)
		for i := range rows {
			seedOutlineRow(t, l, fmt.Sprintf("req-%d", i), time.Date(2026, 12, 23, 10, i, 0, 0, time.UTC), attempts, nil, nil, "ok", false)
		}
		return l
	}
	full := testing.AllocsPerRun(20, func() {
		var out []Attempt
		_ = json.Unmarshal(raw, &out)
	})
	short := testing.AllocsPerRun(20, func() { outlineAttempts(raw) })
	got := (read(ledger(attempts), len(attempts)) - read(ledger(nil), 0)) / rows
	if limit := full + short/2; got > limit {
		t.Fatalf("the attempts of a row took %.0f allocations, want at most %.0f: one decode takes %.0f, the outline decode %.0f", got, limit, full, short)
	}
}

func TestEachOutlineEvidenceParityWithRows(t *testing.T) {
	l, st := openTestSQLiteLedger(t)
	base := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)

	attempts := []Attempt{
		{
			Status:        "error",
			FailureClass:  "rate_limited",
			HTTPStatus:    429,
			ConnectionID:  "conn-1",
			DeploymentID:  "dep-1",
			SupplierName:  "Alpha",
			AccountName:   "Alpha Main",
			UpstreamModel: "alpha-m",
			LatencyMS:     80,
		},
		{
			Status:        "ok",
			HTTPStatus:    200,
			ConnectionID:  "conn-2",
			DeploymentID:  "dep-2",
			SupplierName:  "Beta",
			AccountName:   "Beta Backup",
			UpstreamModel: "beta-m",
			LatencyMS:     240,
		},
	}
	dims := []Dim{
		{Dim: "input_tokens", Quantity: 512, UnitPrice: 2e-6, Currency: "USD", Cost: 0.001024},
		{Dim: "output_tokens", Quantity: 128, PriceStatus: "unknown"},
	}
	skipped := []SkippedChannel{{ConnectionID: "conn-0", DeploymentID: "dep-0", Reason: "cooldown"}}

	seedOutlineRow(t, l, "req-full", base, attempts, dims, skipped, "ok", true)
	seedOutlineRow(t, l, "req-empty", base.Add(time.Minute), nil, nil, nil, "error", false)
	seedOutlineRow(t, l, "req-pending", base.Add(2*time.Minute), nil, nil, nil, "pending", true)

	// Values that the rows above leave empty, where two wrong answers would agree.
	if _, err := st.DB().Exec(`UPDATE ledger_events SET slot_revision=7, principal_kind='service', quota_exempt=1 WHERE request_id='req-full'`); err != nil {
		t.Fatal(err)
	}

	// Insert a row with damaged JSON payloads to verify graceful empty fallback matches eventToRow.
	if _, err := st.DB().Exec(
		`INSERT INTO ledger_events (id, request_id, user_id, capability, requested_model, status, attempts_json, dims_json, skipped_json, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		"ev-damaged", "req-damaged", "member-1", "model:gpt-5", "gpt-5", "error", "{not-json", "[broken", "bad",
		formatTimeRFC3339Nano(base.Add(3*time.Minute)),
	); err != nil {
		t.Fatal(err)
	}

	var refs []RowRef
	var outlined []Row
	if err := l.EachOutline(context.Background(), UsageFilter{Evidence: true}, func(ref RowRef, r Row) {
		refs = append(refs, ref)
		outlined = append(outlined, r)
	}); err != nil {
		t.Fatal(err)
	}
	fullRows, err := l.Rows(context.Background(), refs)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.AddSources(context.Background(), fullRows); err != nil {
		t.Fatal(err)
	}
	if len(outlined) != len(fullRows) || len(outlined) != 4 {
		t.Fatalf("got outlined=%d full=%d, want 4", len(outlined), len(fullRows))
	}

	if r := outlined[0]; r.SlotRevision != 7 || r.PrincipalKind == nil || *r.PrincipalKind != "service" || !r.QuotaExempt {
		t.Fatalf("row %s: slot revision %d, principal kind %v, exempt %v", r.RequestID, r.SlotRevision, r.PrincipalKind, r.QuotaExempt)
	}

	for i := range outlined {
		got, want := outlined[i], fullRows[i]
		if got.RequestID != want.RequestID || !got.Time.Equal(want.Time) || got.User != want.User ||
			got.Capability != want.Capability || got.RequestedModel != want.RequestedModel ||
			got.Origin != want.Origin || got.Status != want.Status || got.Error != want.Error ||
			got.CostPending != want.CostPending || !reflect.DeepEqual(got.Microdollars, want.Microdollars) ||
			got.Currency != want.Currency || got.PriceSource != want.PriceSource ||
			got.LatencyMS != want.LatencyMS || got.KeyID != want.KeyID || got.Key != want.Key ||
			got.SlotRevision != want.SlotRevision || !reflect.DeepEqual(got.PrincipalKind, want.PrincipalKind) || got.QuotaExempt != want.QuotaExempt {
			t.Fatalf("row %s scalar mismatch:\ngot:  %+v\nwant: %+v", want.RequestID, got, want)
		}
		if !reflect.DeepEqual(got.Attempts, want.Attempts) {
			t.Fatalf("row %s attempts mismatch:\ngot:  %#v\nwant: %#v", want.RequestID, got.Attempts, want.Attempts)
		}
		if !reflect.DeepEqual(got.Dims, want.Dims) {
			t.Fatalf("row %s dims mismatch:\ngot:  %#v\nwant: %#v", want.RequestID, got.Dims, want.Dims)
		}
		if !reflect.DeepEqual(got.Skipped, want.Skipped) {
			t.Fatalf("row %s skipped mismatch:\ngot:  %#v\nwant: %#v", want.RequestID, got.Skipped, want.Skipped)
		}
	}
}

func TestEachOutlineBoundedRangeUsesCreatedIndex(t *testing.T) {
	_, st := openTestSQLiteLedger(t)
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	conds, args := buildUsageFilterWhere(UsageFilter{From: now.AddDate(0, 0, -7), To: now})
	q := `EXPLAIN QUERY PLAN SELECT id, request_id, user_id, capability, requested_model, COALESCE(client, ''), COALESCE(origin, ''), status, attempts_json, created_at FROM ledger_events
		LEFT JOIN (SELECT request_id AS origin_request, origin FROM request_origins) AS origins ON origin_request = request_id
		WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY created_at ASC, id ASC`

	rows, err := st.DB().Query(q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var plans []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		plans = append(plans, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(plans, "\n")
	if !strings.Contains(joined, "SEARCH ledger_events USING INDEX idx_ledger_events_created") {
		t.Fatalf("expected bounded EachOutline to use created_at index, got plan:\n%s", joined)
	}
	if strings.Contains(joined, "SCAN ledger_events") {
		t.Fatalf("bounded EachOutline unexpectedly full-scanned ledger_events:\n%s", joined)
	}
}

func BenchmarkEachOutlineEvidence(b *testing.B) {
	l, _ := openTestSQLiteLedger(b)
	base := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	sampleAttempts := []Attempt{
		{
			Status:        "error",
			FailureClass:  "rate_limited",
			HTTPStatus:    429,
			ConnectionID:  "conn-primary",
			DeploymentID:  "dep-primary",
			SupplierName:  "Provider One",
			AccountName:   "Production",
			UpstreamModel: "model-alpha",
			LatencyMS:     140,
		},
		{
			Status:        "ok",
			HTTPStatus:    200,
			ConnectionID:  "conn-backup",
			DeploymentID:  "dep-backup",
			SupplierName:  "Provider Two",
			AccountName:   "Fallback",
			UpstreamModel: "model-alpha",
			LatencyMS:     310,
			Dims:          []Dim{{Dim: "input_tokens", Quantity: 2048, UnitPrice: 3e-6, Currency: "USD", Cost: 0.006144}},
		},
	}
	sampleDims := []Dim{
		{Dim: "input_tokens", Quantity: 2048, UnitPrice: 3e-6, Currency: "USD", Cost: 0.006144},
		{Dim: "output_tokens", Quantity: 512, UnitPrice: 15e-6, Currency: "USD", Cost: 0.00768},
	}

	// Seed 180 days of history (1,800 rows = 10/day).
	const totalDays = 180
	const perDay = 10
	for day := range totalDays {
		for n := range perDay {
			at := base.Add(time.Duration(day)*24*time.Hour + time.Duration(n)*2*time.Hour)
			seedOutlineRow(b, l, fmt.Sprintf("req-%03d-%02d", day, n), at, sampleAttempts, sampleDims, nil, "ok", false)
		}
	}
	end := base.Add(totalDays * 24 * time.Hour)
	sevenDaysAgo := end.AddDate(0, 0, -7)

	b.Run("unbounded_180d_evidence", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			if err := l.EachOutline(context.Background(), UsageFilter{Evidence: true}, func(_ RowRef, _ Row) {
				count++
			}); err != nil {
				b.Fatal(err)
			}
			if count != totalDays*perDay {
				b.Fatalf("visited %d rows, want %d", count, totalDays*perDay)
			}
		}
	})

	b.Run("bounded_7d_evidence", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			if err := l.EachOutline(context.Background(), UsageFilter{From: sevenDaysAgo, To: end, Evidence: true}, func(_ RowRef, _ Row) {
				count++
			}); err != nil {
				b.Fatal(err)
			}
			if count != 7*perDay {
				b.Fatalf("visited %d rows, want %d", count, 7*perDay)
			}
		}
	})

	b.Run("bounded_7d_basic", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			count := 0
			if err := l.EachOutline(context.Background(), UsageFilter{From: sevenDaysAgo, To: end, Evidence: false}, func(_ RowRef, _ Row) {
				count++
			}); err != nil {
				b.Fatal(err)
			}
			if count != 7*perDay {
				b.Fatalf("visited %d rows, want %d", count, 7*perDay)
			}
		}
	})
}
