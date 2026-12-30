package model

import (
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/pricing"
)

func TestMessagesCacheReadReceipt(t *testing.T) {
	for _, tc := range []struct {
		field string
		want  pricing.Usage
	}{
		{"", pricing.Usage{}},
		{`,"cache_read_input_tokens":null`, pricing.Usage{}},
		{`,"cache_read_input_tokens":0`, pricing.Usage{"cache_read_tokens": 0}},
		{`,"cache_read_input_tokens":-1`, pricing.Usage{pricing.InvalidCacheRead: 1}},
		{`,"cache_read_input_tokens":0.5`, pricing.Usage{pricing.InvalidCacheRead: 1}},
		{`,"cache_read_input_tokens":9007199254740992`, pricing.Usage{pricing.InvalidCacheRead: 1}},
	} {
		raw := `{"type":"message","role":"assistant","content":[],"usage":{"input_tokens":8,"output_tokens":100` + tc.field + `}}`
		resp, err := (messagesProtocolCodec{}).DecodeResponse(t.Context(), []byte(raw), nil)
		if err != nil {
			t.Fatal(err)
		}
		tc.want["input_tokens"], tc.want["output_tokens"] = 8, 100
		if !maps.Equal(resp.Usage, tc.want) {
			t.Errorf("%s: got %v, want %v", tc.field, resp.Usage, tc.want)
		}
	}
}

func TestMessagesCacheReadStream(t *testing.T) {
	const start = `data: {"type":"message_start","message":{"id":"msg_mock","usage":{"input_tokens":8,"output_tokens":100,"cache_creation_input_tokens":3,"cache_read_input_tokens":`
	const damaged = `data: {"type":"message_delta","delta":{},"usage":{"cache_read_input_tokens":-1}}` + "\n\n"
	const both = `data: {"type":"message_delta","delta":{},"usage":{"cache_read_input_tokens":-1,"cache_creation_input_tokens":-1}}` + "\n\n"
	for _, tc := range []struct {
		name, first, middle, last, invalid string
		wantRead                           float64
	}{
		{"omitted", "2", "", "", "", 2},
		{"smaller", "2", "", `"cache_read_input_tokens":1`, "", 2},
		{"invalid final", "2", "", `"cache_read_input_tokens":-1`, pricing.InvalidCacheRead, 2},
		{"still missing", "2", damaged, "", pricing.InvalidCacheRead, 2},
		{"insufficient correction", "2", damaged, `"cache_read_input_tokens":1`, pricing.InvalidCacheRead, 2},
		{"corrected to zero", "-1", "", `"cache_read_input_tokens":0`, "", 0},
		{"corrected", "2", damaged, `"cache_read_input_tokens":4`, "", 4},
		{"only read repaired", "2", both, `"cache_read_input_tokens":2`, pricing.InvalidCacheWrite, 2},
		{"only write repaired", "2", both, `"cache_creation_input_tokens":3`, pricing.InvalidCacheRead, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := start + tc.first + "}}}\n\n" + tc.middle + `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{` + tc.last + `}}` + "\n\n" +
				`data: {"type":"message_stop"}` + "\n\n"
			want := pricing.Usage{"input_tokens": 8, "output_tokens": 100, "cache_read_tokens": tc.wantRead, "cache_write_tokens": 3}
			if tc.invalid != "" {
				want[tc.invalid] = 1
			}
			direct, err := readMessagesStream(strings.NewReader(wire), func(messageEvent, []byte) error { return nil })
			if err != nil || !maps.Equal(direct, want) {
				t.Errorf("direct: got %v, err %v, want %v", direct, err, want)
			}
			state := &IRCodecState{OriginProtocol: ProtocolResponses, TargetProtocol: ProtocolMessages}
			converted, err := (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(wire), state, func(CanonicalStreamEvent) error { return nil })
			if err != nil || !maps.Equal(converted, want) {
				t.Errorf("converted: got %v, err %v, want %v", converted, err, want)
			}
		})
	}
}

func TestMessagesInvalidCacheReadStaysOffWire(t *testing.T) {
	u := pricing.Usage{"input_tokens": 8, "output_tokens": 100, "cache_read_tokens": 2, "cache_write_tokens": 3, pricing.InvalidCacheRead: 1}
	if got := messageUsage(u); !maps.Equal(got, map[string]float64{"input_tokens": 8, "output_tokens": 100, "cache_creation_input_tokens": 3}) {
		t.Errorf("Messages must keep independent counts only: %v", got)
	}
	for _, protocol := range []Protocol{ProtocolMessages, ProtocolChat, ProtocolResponses, ProtocolGemini} {
		codec, _ := LookupProtocolCodec(protocol)
		raw, err := codec.EncodeResponse(&CanonicalResponse{Usage: u, StopReason: StopEndTurn}, &IRCodecState{OriginProtocol: protocol})
		if err != nil || strings.Contains(string(raw), pricing.InvalidCacheRead) {
			t.Errorf("%s: invalid cache read marker in client response or encoding failed: %v", protocol, err)
		}
		if protocol != ProtocolMessages {
			checkCacheReadOutputOnly(t, protocol, string(raw))
		}
	}
	if u["cache_read_tokens"] != 2 || u[pricing.InvalidCacheRead] != 1 {
		t.Error("client encoding changed the receipt")
	}
}

func checkCacheReadOutputOnly(t *testing.T, client Protocol, raw string) {
	t.Helper()
	want := map[Protocol]string{
		ProtocolChat:      `"usage":{"completion_tokens":100}`,
		ProtocolResponses: `"usage":{"output_tokens":100}`,
		ProtocolGemini:    `"usageMetadata":{"candidatesTokenCount":100}`,
	}
	if !strings.Contains(raw, want[client]) || strings.Count(raw, `"usage":`)+strings.Count(raw, `"usageMetadata":`) != 1 {
		t.Errorf("%s: unknown prompt size, want only confirmed output: %s", client, raw)
	}
}

func TestMessagesCacheReadClientStream(t *testing.T) {
	const end = `data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"cache_read_input_tokens":-1}}` + "\n\n" +
		`data: {"type":"message_stop"}` + "\n\n"
	for _, tc := range []struct {
		name, initial string
		metered       pricing.Usage
	}{
		{"damaged", `"input_tokens":8,"output_tokens":100,"cache_read_input_tokens":2`,
			pricing.Usage{"input_tokens": 8, "output_tokens": 100, "cache_read_tokens": 2, pricing.InvalidCacheRead: 1}},
		{"independent write", `"input_tokens":8,"output_tokens":100,"cache_read_input_tokens":2,"cache_creation_input_tokens":3`,
			pricing.Usage{"input_tokens": 8, "output_tokens": 100, "cache_read_tokens": 2, "cache_write_tokens": 3, pricing.InvalidCacheRead: 1}},
		{"write alone", `"cache_creation_input_tokens":3`, pricing.Usage{"cache_write_tokens": 3, pricing.InvalidCacheRead: 1}},
		{"marker alone", "", pricing.Usage{pricing.InvalidCacheRead: 1}},
		{"only a lower bound", `"cache_read_input_tokens":2`, pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}},
	} {
		wire := `data: {"type":"message_start","message":{"id":"msg_mock","usage":{` + tc.initial + `}}}` + "\n\n" + end
		for _, client := range []Protocol{ProtocolMessages, ProtocolChat, ProtocolResponses, ProtocolGemini} {
			t.Run(tc.name+"/"+string(client), func(t *testing.T) {
				state := &IRCodecState{OriginProtocol: client, TargetProtocol: ProtocolMessages, Stream: true, IncludeUsage: true}
				resp := &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(wire))}
				w := httptest.NewRecorder()
				codec, _ := LookupProtocolCodec(client)
				u, status, err := executeCanonicalStream(t.Context(), nil, ProtocolMessages, client, "", messagesProtocolCodec{}, codec, state, resp, false, w)
				if err != nil || status != http.StatusOK || !maps.Equal(u, tc.metered) {
					t.Fatalf("status=%d err=%v metered=%v, want %v", status, err, u, tc.metered)
				}
				got := w.Body.String()
				if client == ProtocolMessages {
					if got != wire {
						t.Error("native Messages stream changed")
					}
					return
				}
				if got == "" || strings.Contains(got, pricing.InvalidCacheRead) || strings.Contains(got, `"cached_tokens":2`) || strings.Contains(got, `"cachedContentTokenCount"`) {
					t.Errorf("unexpected client stream: %s", got)
				}
				if _, known := u["output_tokens"]; !known {
					if strings.Contains(got, `"usage"`) || strings.Contains(got, `"usageMetadata"`) || strings.Contains(got, `"choices":[]`) {
						t.Errorf("extra usage in stream: %s", got)
					}
					return
				}
				checkCacheReadOutputOnly(t, client, got)
			})
		}
	}
}

func TestMessagesInvalidCacheReadOnFailure(t *testing.T) {
	for _, count := range []string{"null", `"bad"`, `"2"`, "false", "{}", "[]", "-1"} {
		for _, partial := range []bool{false, true} {
			r := failureReceipt[anthropicUsage]{field: "usage", quantities: (*anthropicUsage).toUsage}
			var want pricing.Usage
			if partial {
				r.add([]byte(`{"output_tokens":100}`))
				want = pricing.Usage{"output_tokens": 100}
				if count != "null" {
					want[pricing.InvalidCacheRead] = 1
				}
			}
			r.add([]byte(`{"cache_read_input_tokens":` + count + `}`))
			if !r.unknown || !maps.Equal(r.usage, want) || (r.usage == nil) != (want == nil) {
				t.Errorf("error receipt %s: got %v, unknown=%v, want %v and unknown", count, r.usage, r.unknown, want)
			}
		}
	}
}

func TestMessagesCacheReadErrorReceipt(t *testing.T) {
	const base = `"input_tokens":8,"output_tokens":100`
	const two = `"cache_read_input_tokens":2`
	const bad = `"cache_read_input_tokens":-1`
	frame := func(fields string) string { return `data: {"type":"error","usage":{` + fields + "}}\n\n" }
	start := frame(base+","+two) + frame(bad)
	duplicate := frame(base + `,"cache_read_input_tokens":{},"cache_read_input_tokens":2`)
	rates := pricing.ResolvedRates{Source: pricing.SourceRateCard,
		InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(2_000_000)),
		CacheReadMicrodollarsPer1M: new(int64(3_000_000)), CacheWriteMicrodollarsPer1M: new(int64(4_000_000))}
	free := pricing.Resolve(pricing.Request{Policy: pricing.AccountBillingPolicy{Mode: pricing.BillingFreePool}})
	for _, tc := range []struct {
		name, wire string
		want       pricing.Usage
		micros     int64
	}{
		{"json", `{"error":{},"usage":{` + base + "," + bad + "}}", pricing.Usage{pricing.InvalidCacheRead: 1}, -1},
		{"wrong type", frame(base + `,"cache_read_input_tokens":"2"`), pricing.Usage{pricing.InvalidCacheRead: 1}, -1},
		{"valid duplicate cannot repair", duplicate, pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"later frame can repair", duplicate + frame(two), pricing.Usage{"cache_read_tokens": 2}, 214},
		{"repeated usage", `{"error":{},"usage":{"cache_read_input_tokens":"bad"},"usage":{` + base + "," + two + "}}", pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"nested usage", `{"error":{"usage":{"cache_read_input_tokens":"bad"}},"usage":{` + base + "," + two + "}}", pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"object after count", frame(base+","+two) + frame(`"cache_read_input_tokens":{}`), pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"array then correction", frame(base+`,"cache_read_input_tokens":[]`) + frame(two), pricing.Usage{"cache_read_tokens": 2}, 214},
		{"boolean then lower", frame(base+","+two) + frame(`"cache_read_input_tokens":false`) + frame(`"cache_read_input_tokens":1`), pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"null leaves prior count", frame(base+","+two) + frame(`"cache_read_input_tokens":null`), pricing.Usage{"cache_read_tokens": 2}, 214},
		{"damage before usage", frame(bad) + frame(base), pricing.Usage{pricing.InvalidCacheRead: 1}, -1},
		{"overflow", frame(base + `,"cache_read_input_tokens":1e309`), pricing.Usage{pricing.InvalidCacheRead: 1}, -1},
		{"escaped duplicate", frame(base + "," + two + `,"cache_read_input_\u0074okens":0.5`), pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"prior maximum", start, pricing.Usage{"cache_read_tokens": 2, pricing.InvalidCacheRead: 1}, -1},
		{"write and lower read", start + frame(`"cache_creation_input_tokens":3,"cache_read_input_tokens":1`),
			pricing.Usage{"cache_read_tokens": 2, "cache_write_tokens": 3, pricing.InvalidCacheRead: 1}, -1},
		{"equal repair", start + frame(two), pricing.Usage{"cache_read_tokens": 2}, 214},
		{"larger repair", start + frame(`"cache_read_input_tokens":4`), pricing.Usage{"cache_read_tokens": 4}, 220},
		{"zero repair", frame(base+","+bad) + frame(`"cache_read_input_tokens":0`), pricing.Usage{"cache_read_tokens": 0}, 208},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &http.Response{StatusCode: 429, Body: io.NopCloser(strings.NewReader(tc.wire))}
			got, status, err := providerFailure(resp, httptest.NewRecorder(), true, (*anthropicUsage).toUsage)
			tc.want["input_tokens"], tc.want["output_tokens"] = 8, 100
			if status != 429 || !errors.Is(err, ErrAcceptanceUnknown) || !maps.Equal(got, tc.want) {
				t.Errorf("status=%d err=%v usage=%v want=%v", status, err, got, tc.want)
			}
			cost, dims, pending := pricing.ComputeMicrodollars(rates, got)
			if tc.micros < 0 {
				if cost != nil || !pending {
					t.Errorf("damaged receipt was priced: %v", dims)
				}
			} else if pending || cost == nil || *cost != tc.micros {
				t.Errorf("repaired receipt: got %v, want %d microdollars", dims, tc.micros)
			}
			if cost, _, pending := pricing.ComputeMicrodollars(free, got); pending || cost == nil || *cost != 0 {
				t.Error("free plan lost its known zero price")
			}
		})
	}
}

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

func TestMessagesCacheWriteStreamRecovery(t *testing.T) {
	for _, tc := range []struct {
		name, first, last string
		pending           bool
	}{
		{"corrected", `"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":"bad"`, `"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":100`, false},
		{"shrinking component", `"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":100`, `"ephemeral_5m_input_tokens":950,"ephemeral_1h_input_tokens":50`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wire := `data: {"type":"message_start","message":{"id":"msg_mock","role":"assistant","type":"message","content":[],"usage":{"input_tokens":8,"output_tokens":1,"cache_creation_input_tokens":1000,"cache_creation":{` + tc.first + `}}}}

data: {"type":"message_delta","delta":{},"usage":{"cache_creation":{"ephemeral_1h_input_tokens":-1}}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":10,"cache_creation_input_tokens":1000,"cache_creation":{` + tc.last + `}}}

data: {"type":"message_stop"}

`
			direct, err := readMessagesStream(strings.NewReader(wire), func(messageEvent, []byte) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			state := &IRCodecState{OriginProtocol: ProtocolResponses, TargetProtocol: ProtocolMessages}
			converted, err := (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(wire), state, func(CanonicalStreamEvent) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			rates := pricing.CatalogReferenceRates(catalog.NewEmbedded(), "anthropic", "claude-sonnet-4-6")
			for name, u := range map[string]pricing.Usage{"direct": direct, "converted": converted} {
				cost, _, pending := pricing.ComputeMicrodollars(rates, u)
				if pending != tc.pending || u["cache_write_tokens"] != 1000 || u[pricing.Write1h] != 100 || !pending && (cost == nil || *cost != 4149) {
					t.Errorf("%s: unexpected usage or settlement: %v pending=%v", name, u, pending)
				}
			}
		})
	}
}

func TestMessagesCacheWriteConflictingFrame(t *testing.T) {
	var total anthropicUsage
	r := failureReceipt[anthropicUsage]{field: "usage", quantities: (*anthropicUsage).toUsage}
	for _, wire := range []string{
		`{"input_tokens":8,"cache_creation_input_tokens":1000,"cache_creation":{"ephemeral_5m_input_tokens":900,"ephemeral_1h_input_tokens":100}}`,
		`{"output_tokens":10,"cache_creation_input_tokens":1050,"cache_creation":{"ephemeral_5m_input_tokens":950,"ephemeral_1h_input_tokens":50}}`,
	} {
		var frame anthropicUsage
		if err := json.Unmarshal([]byte(wire), &frame); err != nil {
			t.Fatal(err)
		}
		total.update(&frame)
		r.add([]byte(wire))
	}
	for _, u := range []pricing.Usage{total.toUsage(), r.usage} {
		if u[pricing.InvalidCacheWrite] != 1 || u["cache_write_tokens"] != 1050 {
			t.Errorf("maxima hid a conflicting raw split: %v", u)
		}
	}
}

func TestMessagesCacheWriteCorrectedPartial(t *testing.T) {
	wire := `data: {"type":"message_start","message":{"id":"msg_mock","role":"assistant","type":"message","content":[],"usage":{"input_tokens":8,"cache_creation_input_tokens":100,"cache_creation":{"ephemeral_1h_input_tokens":"bad"}}}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":10,"cache_creation":{"ephemeral_1h_input_tokens":25}}}

data: {"type":"message_stop"}

`
	state := &IRCodecState{OriginProtocol: ProtocolResponses, TargetProtocol: ProtocolMessages}
	u, err := (messagesProtocolCodec{}).DecodeStream(t.Context(), strings.NewReader(wire), state, func(CanonicalStreamEvent) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	zero := new(int64)
	rates := pricing.ResolvedRates{Source: pricing.SourceRateCard, InputMicrodollarsPer1M: zero, OutputMicrodollarsPer1M: zero, CacheWriteMicrodollarsPer1M: new(int64(4000000))}
	if c, _, pending := pricing.ComputeMicrodollars(rates, u); pending || c == nil || *c != 400 {
		t.Errorf("single rate must accept corrected partial receipt: %v", u)
	}
}

func TestMessagesCacheWriteMalformedFinalOutput(t *testing.T) {
	wire := `data: {"type":"message_start","message":{"usage":{"input_tokens":8,"output_tokens":100}}}

data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":-1}}

data: {"type":"message_stop"}

`
	u, err := readMessagesStream(strings.NewReader(wire), func(messageEvent, []byte) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, present := u["output_tokens"]; present || u["input_tokens"] != 8 {
		t.Errorf("malformed final output was treated as known: %v", u)
	}
}
