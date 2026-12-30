package gateway

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/meter"
)

func healthEvent(model string, input, read int64) meter.LedgerEvent {
	return meter.LedgerEvent{UpstreamModel: model, InputTokens: &input, CacheReadTokens: &read}
}

func TestSessionHealthPartialEvidence(t *testing.T) {
	for _, extra := range []string{
		`"cache_read_zero":true,"dims":[{"dim":"input_tokens","quantity":100}]`,
		`"dims":[{"dim":"input_tokens","quantity":100},{"dim":"cache_read_tokens","quantity":0}]`,
		`"cache_read_zero":true,"dims":[{"dim":"input_tokens","quantity":100},{"dim":"cache_read_tokens","quantity":0}]`,
	} {
		var s sessionTotals
		for range 4 {
			addSessionEvent(t, &s, meter.LedgerEvent{DimsJSON: `[{"dim":"input_tokens","quantity":100}]`})
		}
		s.finish()
		if s.CacheReports != 0 || s.CacheInputFraction != nil || s.SampleCoverage == nil || *s.SampleCoverage != 0 {
			t.Fatalf("fabricated reads %+v", s)
		}
		addSessionEvent(t, &s, meter.LedgerEvent{AttemptsJSON: `[{` + extra + `}]`, PriceSource: "unknown", CostPending: true})
		s.finish()
		if s.TotalTurns != 5 || s.CacheReports != 1 || s.CacheInputReports != 1 || *s.SampleCoverage != 0.2 ||
			s.CacheInputFraction == nil || *s.CacheInputFraction != 0 || s.CacheHealth != "insufficient" {
			t.Fatalf("missing or overcounted zero %+v", s)
		}
		raw, err := json.Marshal(s)
		if err != nil || !strings.Contains(string(raw), `"estimated_extra_microdollars":null`) || strings.Contains(string(raw), "cache_health_reason") {
			t.Fatalf("invented amount or reason %s (%v)", raw, err)
		}
	}
}

func TestSessionHealthValidPairsOnly(t *testing.T) {
	var s sessionTotals
	const in = `{"dim":"input_tokens","quantity":10}`
	const read = `{"dim":"cache_read_tokens","quantity":7}`
	const pair = `[` + in + `,` + read + `]`
	for _, a := range []string{
		`{"dims":[` + in + `]}, {"dims":[` + read + `]}`,
		`{"dims":` + pair + `},{"dims":` + pair + `}`,
		`{"cache_read_zero":true,"dims":` + pair + `}`,
		`{"dims":[` + in + `,` + read + `,` + read + `]}`,
		`{"dims":[` + read + `]}`,
		`{"dims":[` + in + `]}`,
		`{"dims":[` + in + `,{"dim":"cache_read_tokens","quantity":-1}]}`,
		`{"dims":[` + in + `,{"dim":"cache_read_tokens","quantity":1.5}]}`,
		`{"dims":[` + in + `,{"dim":"cache_read_tokens","quantity":9007199254740992}]}`,
	} {
		addSessionEvent(t, &s, meter.LedgerEvent{AttemptsJSON: "[" + a + "]", DimsJSON: pair})
	}
	for range 4 {
		addSessionEvent(t, &s, healthEvent("a", 0, 0))
	}
	addSessionEvent(t, &s, healthEvent("a", 0, 10))
	s.finish()
	if s.CacheInputReports != 1 || s.CacheInputFraction == nil || *s.CacheInputFraction != 1 || s.CacheHealth != "insufficient" {
		t.Fatalf("invalid pairing %+v", s)
	}
}

func TestSessionHealthWeightedLowHitRate(t *testing.T) {
	for _, tc := range []struct {
		input, read int64
		reason      string
	}{
		{100, 0, "low_hit_rate"}, {6, 4, ""}, {61, 39, "low_hit_rate"}, {3, 7, ""},
	} {
		var s sessionTotals
		for range 4 {
			addSessionEvent(t, &s, healthEvent("a", tc.input, tc.read))
		}
		s.finish()
		if s.CacheHealth != "insufficient" {
			t.Fatal("early diagnosis")
		}
		addSessionEvent(t, &s, healthEvent("a", tc.input, tc.read))
		s.finish()
		if s.CacheHealthReason != tc.reason || (s.CacheHealth == "degraded") != (tc.reason != "") {
			t.Fatalf("wrong cutoff %+v", s)
		}
	}
	var s sessionTotals
	for range 4 {
		addSessionEvent(t, &s, healthEvent("a", 0, 1))
	}
	addSessionEvent(t, &s, healthEvent("a", 96, 0))
	s.finish()
	if s.CacheHealthReason != "low_hit_rate" || *s.CacheInputFraction != 0.04 {
		t.Fatalf("weighted by requests %+v", s)
	}
}

func TestSessionHealthConsecutiveDrop(t *testing.T) {
	for _, tc := range []string{"exact", "short", "missing", "switched", "small", "unknown", "weighted"} {
		t.Run(tc, func(t *testing.T) {
			var s sessionTotals
			for i := 0; i < 8; i++ {
				ev := healthEvent("a", 30, 70)
				if i >= 5 {
					ev = healthEvent("a", 60, 40)
				}
				switch {
				case tc == "short" && i == 0:
					continue
				case tc == "missing" && i == 5:
					addSessionEvent(t, &s, meter.LedgerEvent{})
				case tc == "switched":
					ev.RequestedModel, ev.SlotRevision = "tollarch/coding", 1
					ev.AttemptsJSON = `[{"upstream_model":"a"}]`
					if i >= 5 {
						ev.AttemptsJSON = `[{"upstream_model":"b"}]`
					}
				case tc == "small" && i < 5:
					ev = healthEvent("a", 31, 69)
				case tc == "unknown":
					ev.UpstreamModel = ""
				case tc == "weighted" && i == 5:
					ev = healthEvent("a", 0, 1)
				case tc == "weighted" && i > 5:
					ev = healthEvent("a", 70, 30)
				}
				addSessionEvent(t, &s, ev)
			}
			s.finish()
			want := "normal"
			if tc == "exact" || tc == "weighted" {
				want = "degraded"
			}
			if s.CacheHealth != want || (s.CacheHealthReason == "sudden_drop") != (want == "degraded") {
				t.Fatalf("drop %+v", s)
			}
			addSessionEvent(t, &s, healthEvent("a", 0, 1000))
			s.finish()
			if s.CacheHealth != "normal" || s.CacheHealthReason != "" {
				t.Fatal("stale alert")
			}
		})
	}
}

func TestSessionHealthLargeTotals(t *testing.T) {
	const unit = int64(1 << 50)
	var s sessionTotals
	for range 4096 {
		addSessionEvent(t, &s, healthEvent("a", 3*unit, 2*unit))
	}
	s.finish()
	if s.CacheHealth != "normal" || *s.CacheInputFraction != 0.4 {
		t.Fatalf("overflow %+v", s)
	}
	addSessionEvent(t, &s, healthEvent("a", 1, 0))
	s.finish()
	if s.CacheHealthReason != "low_hit_rate" {
		t.Fatal("rounded away one input token below 40%")
	}
}
