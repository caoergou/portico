package gateway

import (
	"encoding/csv"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

func TestAuditCSVNeutralizesFormulasAndSetsNoSniff(t *testing.T) {
	e := setup(t)
	now := time.Now().UTC()
	if err := e.g.Ledger.Record(meter.Row{
		Time:           now,
		RequestID:      "=req-1",
		User:           "+alice",
		Key:            "-key-1",
		Capability:     "@cap",
		Plugin:         " =plug",
		Status:         "ok",
		Error:          "\t=cmd|' /C calc'!A0",
		LatencyMS:      42,
		RequestedModel: "=SUM(A1:A2)",
		UpstreamModel:  "+HYPERLINK(\"http://evil.test\")",
		Client:         "@cursor",
		ClientVersion:  "-1.0",
		ClientIP:       "198.51.100.1",
		Dims:           []meter.Dim{{Dim: "input_tokens", Quantity: 10, Currency: "USD", Cost: 0.25}},
	}); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/admin/api/audit.csv", nil)
	req.Header.Set("Authorization", "Bearer ka")
	rec := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want %q", got, "nosniff")
	}

	records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
	if err != nil {
		t.Fatalf("parse csv: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("got %d rows, want 2", len(records))
	}
	header, row := records[0], records[1]
	col := map[string]string{}
	for i, name := range header {
		col[name] = row[i]
	}

	wantText := map[string]string{
		"request_id":      "'=req-1",
		"user":            "'+alice",
		"key":             "'-key-1",
		"capability":      "'@cap",
		"plugin":          "' =plug",
		"error":           "'\t=cmd|' /C calc'!A0",
		"requested_model": "'=SUM(A1:A2)",
		"upstream_model":  "'+HYPERLINK(\"http://evil.test\")",
		"client":          "'@cursor",
		"client_version":  "'-1.0",
		"client_ip":       "198.51.100.1",
	}
	for k, want := range wantText {
		if col[k] != want {
			t.Errorf("col %q = %q, want %q", k, col[k], want)
		}
	}
	// Numeric and boolean columns must remain unprefixed.
	if col["latency_ms"] != "42" {
		t.Errorf("latency_ms = %q, want 42", col["latency_ms"])
	}
	if col["cost_USD"] != "0.25" {
		t.Errorf("cost_USD = %q, want 0.25", col["cost_USD"])
	}
	if col["cost_pending"] != "false" {
		t.Errorf("cost_pending = %q, want false", col["cost_pending"])
	}
}

func TestAuditCSVFilenameUsesRouterClock(t *testing.T) {
	e := setup(t)
	// 2025-03-14 22:30:00 UTC-5 == 2025-03-15 03:30:00 UTC.
	fixed := time.Date(2025, 3, 14, 22, 30, 0, 0, time.FixedZone("UTC-5", -5*3600))
	e.g.SetRouterClock(func() time.Time { return fixed })
	wantDisposition := `attachment; filename="tollarch-calls-20250315.csv"`

	get := func(t *testing.T) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/admin/api/audit.csv", nil)
		req.Header.Set("Authorization", "Bearer ka")
		rec := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
		}
		return rec
	}

	t.Run("empty export", func(t *testing.T) {
		rec := get(t)
		if got := rec.Header().Get("Content-Disposition"); got != wantDisposition {
			t.Fatalf("Content-Disposition = %q, want %q", got, wantDisposition)
		}
	})

	t.Run("populated export", func(t *testing.T) {
		if err := e.g.Ledger.Record(meter.Row{
			Time:       time.Date(2025, 3, 15, 1, 0, 0, 0, time.UTC),
			RequestID:  "req-audit-clock",
			User:       "bob",
			Key:        "k-bob",
			Capability: "model:chat",
			Status:     "ok",
		}); err != nil {
			t.Fatal(err)
		}
		rec := get(t)
		if got := rec.Header().Get("Content-Disposition"); got != wantDisposition {
			t.Fatalf("Content-Disposition = %q, want %q", got, wantDisposition)
		}
		records, err := csv.NewReader(strings.NewReader(rec.Body.String())).ReadAll()
		if err != nil {
			t.Fatal(err)
		}
		if len(records) != 2 || !strings.Contains(rec.Body.String(), "req-audit-clock") {
			t.Fatalf("expected req-audit-clock row in CSV, got %v", records)
		}
	})
}
