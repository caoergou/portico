package model

import (
	"encoding/json"
	"testing"

	"github.com/caoergou/portico/internal/pricing"
)

func TestMessagesCacheWriteReceipt(t *testing.T) {
	var a anthropicUsage
	for _, wire := range []string{
		`{"input_tokens":10,"cache_creation_input_tokens":9,"cache_creation":{"ephemeral_1h_input_tokens":4}}`,
		`{"cache_creation":{"ephemeral_5m_input_tokens":5},"output_tokens":2}`,
		`{"cache_creation_input_tokens":6,"cache_creation":{"ephemeral_1h_input_tokens":1},"output_tokens":1}`,
	} {
		var delta anthropicUsage
		if err := json.Unmarshal([]byte(wire), &delta); err != nil {
			t.Fatal(err)
		}
		a.update(&delta)
	}
	u := a.toUsage()
	if u[pricing.Write5m] != 5 || u[pricing.Write1h] != 4 || u["cache_write_tokens"] != 9 || u["output_tokens"] != 2 {
		t.Fatal(u)
	}
	if wire := messageUsage(u); len(wire) != 3 || wire["cache_creation_input_tokens"] != 9 {
		t.Fatal(wire)
	}
	a.CacheCreationTokens = nil
	if got := a.toUsage()["cache_write_tokens"]; got != 9 {
		t.Fatal("missing computed total", got)
	}
}

func TestMessagesCacheWriteInvalidSplit(t *testing.T) {
	for _, s := range []string{
		`"cache_creation_input_tokens":8,"cache_creation":{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}`,
		`"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_5m_input_tokens":7,"ephemeral_1h_input_tokens":-1}`,
		`"cache_creation":{"ephemeral_1h_input_tokens":5}`,
		`"cache_creation_input_tokens":7,"cache_creation":{"ephemeral_1h_input_tokens":"bad"}`,
		`"cache_creation_input_tokens":7,"cache_creation":[]`,
	} {
		var a anthropicUsage
		if err := json.Unmarshal([]byte(`{"input_tokens":5,"output_tokens":2,`+s+`}`), &a); err != nil {
			t.Fatal(err)
		}
		if u := a.toUsage(); u["input_tokens"] != 5 || u["output_tokens"] != 2 {
			t.Fatalf("lost unaffected counts %v", u)
		}
		zero := new(int64)
		r := pricing.ResolvedRates{Source: pricing.SourceCatalog, InputMicrodollarsPer1M: zero, OutputMicrodollarsPer1M: zero, CacheWriteMicrodollarsPer1M: zero}
		if c, _, pending := pricing.ComputeMicrodollars(r, a.toUsage()); !pending || c != nil {
			t.Fatalf("accepted %s", s)
		}
	}
}

func TestMessagesCacheWritesOnError(t *testing.T) {
	for _, split := range []string{"null", `{"ephemeral_5m_input_tokens":3,"ephemeral_1h_input_tokens":4}`} {
		r := failureReceipt[anthropicUsage]{field: "usage", quantities: (*anthropicUsage).toUsage}
		r.envelope([]byte(`{"error":{"type":"overloaded_error"},"usage":{"input_tokens":5,"output_tokens":2,"cache_creation_input_tokens":7,"cache_creation":`+split+`}}`), 0)
		if r.unknown || r.usage["cache_write_tokens"] != 7 || r.usage["input_tokens"] != 5 || r.usage["output_tokens"] != 2 {
			t.Fatalf("lost usage on error: %v, unknown %v", r.usage, r.unknown)
		}
		if split != "null" && (r.usage[pricing.Write5m] != 3 || r.usage[pricing.Write1h] != 4) {
			t.Fatalf("lost breakdown on error: %v", r.usage)
		}
	}
}

func TestMessagesCacheWriteDerivedTotalNeverShrinks(t *testing.T) {
	const first = `{"input_tokens":8,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":100}}`
	for _, later := range []string{
		`{"output_tokens":10,"cache_creation":[]}`,
		`{"output_tokens":10,"cache_creation_input_tokens":995}`,
		`{"output_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":-1}}`,
	} {
		var total anthropicUsage
		for _, raw := range []string{first, later} {
			var frame anthropicUsage
			if err := json.Unmarshal([]byte(raw), &frame); err != nil {
				t.Fatal(err)
			}
			total.update(&frame)
		}
		u := total.toUsage()
		if u["cache_write_tokens"] != 1000 || u["output_tokens"] != 10 || u[pricing.InvalidCacheWrite] != 1 {
			t.Errorf("lost known writes or accepted a damaged receipt: %v", u)
		}
	}
	r := failureReceipt[anthropicUsage]{field: "usage", quantities: (*anthropicUsage).toUsage}
	r.add([]byte(first))
	r.add([]byte(`{"output_tokens":10,"cache_creation_input_tokens":995}`))
	if r.usage["cache_write_tokens"] != 1000 || r.usage[pricing.InvalidCacheWrite] != 1 {
		t.Errorf("lost known writes on an error stream: %v", r.usage)
	}
}

func TestMessagesCacheWriteNewerBreakdown(t *testing.T) {
	var a anthropicUsage
	r := failureReceipt[anthropicUsage]{field: "usage", quantities: (*anthropicUsage).toUsage}
	for i, raw := range []string{
		`{"input_tokens":8,"cache_creation_input_tokens":1000}`,
		`{"output_tokens":10,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":300}}`,
		`{"output_tokens":15,"cache_creation":{"ephemeral_1h_input_tokens":400}}`,
		`{"output_tokens":16,"cache_creation":{"ephemeral_1h_input_tokens":401},"cache_creation_input_tokens":1302}`,
	} {
		var frame anthropicUsage
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		a.update(&frame)
		r.add([]byte(raw))
		for _, u := range []pricing.Usage{a.toUsage(), r.usage} {
			if want := []float64{1000, 1200, 1300, 1302}[i]; u["cache_write_tokens"] != want {
				t.Errorf("frame %d: writes should be %g, got %v", i, want, u)
			}
			if i == 0 {
				continue
			}
			zero := new(int64)
			rates := pricing.ResolvedRates{Source: pricing.SourceCatalog, InputMicrodollarsPer1M: zero, OutputMicrodollarsPer1M: zero, CacheWriteMicrodollarsPer1M: zero}
			if _, _, pending := pricing.ComputeMicrodollars(rates, u); pending != (i == 3) {
				t.Errorf("frame %d pending=%v, want only last conflicting frame pending", i, pending)
			}
		}
	}
}

func TestMessagesCacheWriteRecovery(t *testing.T) {
	var a anthropicUsage
	for _, raw := range []string{
		`{"input_tokens":8,"output_tokens":-1,"cache_creation_input_tokens":1000}`,
		`{"cache_creation_input_tokens":-1,"cache_creation":{"ephemeral_1h_input_tokens":"bad"}}`,
		`{"output_tokens":10,"cache_creation_input_tokens":1200,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":300}}`,
	} {
		var frame anthropicUsage
		if err := json.Unmarshal([]byte(raw), &frame); err != nil {
			t.Fatal(err)
		}
		a.update(&frame)
	}
	u := a.toUsage()
	if u["cache_write_tokens"] != 1200 || u["output_tokens"] != 10 || u[pricing.Write1h] != 300 || u[pricing.InvalidCacheWrite] != 0 {
		t.Errorf("a valid later frame must recover the affected counters: %v", u)
	}
}
