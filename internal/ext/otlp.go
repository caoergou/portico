package ext

import (
	"context"
	"fmt"
	"strconv"
)

// OTLPMeterSink exports content-free MeterEvents over standard OTLP/HTTP JSON
// (POST /v1/logs) through Portico's injected INV-12 egress *http.Client.
//
// It intentionally uses stdlib JSON encoding with the official OTLP/HTTP v1
// Logs JSON schema so there are zero ambient OTEL_* env probes, zero extra
// transitive dependencies, and 100% CGO_ENABLED=0 portability.
type OTLPMeterSink struct {
	serviceName string
	wc          *webhookClient
}

// NewOTLPMeterSink creates an OTLP/HTTP JSON MeterSink.
func NewOTLPMeterSink(serviceName string, cfg WebhookConfig) (*OTLPMeterSink, error) {
	if serviceName == "" {
		serviceName = "portico"
	}
	cfg.Policy = FailOpen
	wc, err := newWebhookClient(cfg, FailOpen)
	if err != nil {
		return nil, err
	}
	return &OTLPMeterSink{serviceName: serviceName, wc: wc}, nil
}

// ID returns the sink identifier.
func (s *OTLPMeterSink) ID() string { return s.wc.cfg.ID }

type otlpAnyValue struct {
	StringValue *string `json:"stringValue,omitempty"`
	IntValue    *string `json:"intValue,omitempty"`
}

type otlpKeyValue struct {
	Key   string       `json:"key"`
	Value otlpAnyValue `json:"value"`
}

type otlpLogRecord struct {
	TimeUnixNano string         `json:"timeUnixNano"`
	SeverityText string         `json:"severityText"`
	Body         otlpAnyValue   `json:"body"`
	Attributes   []otlpKeyValue `json:"attributes"`
}

type otlpScope struct {
	Name string `json:"name"`
}

type otlpScopeLogs struct {
	Scope      otlpScope       `json:"scope"`
	LogRecords []otlpLogRecord `json:"logRecords"`
}

type otlpResource struct {
	Attributes []otlpKeyValue `json:"attributes"`
}

type otlpResourceLogs struct {
	Resource  otlpResource    `json:"resource"`
	ScopeLogs []otlpScopeLogs `json:"scopeLogs"`
}

type otlpLogsRequest struct {
	ResourceLogs []otlpResourceLogs `json:"resourceLogs"`
}

func otlpStr(k, v string) otlpKeyValue {
	return otlpKeyValue{Key: k, Value: otlpAnyValue{StringValue: &v}}
}

func otlpInt(k string, v int64) otlpKeyValue {
	s := strconv.FormatInt(v, 10)
	return otlpKeyValue{Key: k, Value: otlpAnyValue{IntValue: &s}}
}

// Emit sends one immutable, content-free MeterEvent using the OTLP/HTTP v1
// Logs JSON wire format. An unknown count or cost has no attribute.
func (s *OTLPMeterSink) Emit(ctx context.Context, ev MeterEvent) error {
	attrs := []otlpKeyValue{
		otlpStr("portico.request_id", ev.RequestID),
		otlpStr("portico.user_id", ev.UserID),
		otlpStr("portico.capability", ev.Capability),
		otlpStr("portico.status", ev.Status),
		otlpInt("portico.latency_ms", ev.LatencyMS),
	}
	for _, known := range []struct {
		key   string
		value *int64
	}{
		{"portico.input_tokens", ev.InputTokens},
		{"portico.output_tokens", ev.OutputTokens},
		{"portico.cache_read_tokens", ev.CacheRead},
		{"portico.cache_write_tokens", ev.CacheWrite},
		{"portico.cost_micros", ev.CostMicros},
	} {
		if known.value != nil {
			attrs = append(attrs, otlpInt(known.key, *known.value))
		}
	}
	if ev.CostIncomplete {
		attrs = append(attrs, otlpStr("portico.cost_incomplete", "true"))
	}
	if ev.KeyID != "" {
		attrs = append(attrs, otlpStr("portico.key_id", ev.KeyID))
	}
	if ev.Model != "" {
		attrs = append(attrs, otlpStr("gen_ai.request.model", ev.Model))
	}
	if ev.ChannelID != "" {
		attrs = append(attrs, otlpStr("portico.channel_id", ev.ChannelID))
	}
	if ev.Currency != "" {
		attrs = append(attrs, otlpStr("portico.currency", ev.Currency))
	}
	if ev.HTTPStatus > 0 {
		attrs = append(attrs, otlpInt("http.response.status_code", int64(ev.HTTPStatus)))
	}
	for k, v := range ev.Attributes {
		attrs = append(attrs, otlpStr("portico.attr."+k, v))
	}

	ts := strconv.FormatInt(ev.OccurredAt.UTC().UnixNano(), 10)
	body := fmt.Sprintf("portico.meter.%s", ev.Status)
	payload := otlpLogsRequest{
		ResourceLogs: []otlpResourceLogs{
			{
				Resource: otlpResource{
					Attributes: []otlpKeyValue{
						otlpStr("service.name", s.serviceName),
					},
				},
				ScopeLogs: []otlpScopeLogs{
					{
						Scope: otlpScope{Name: "github.com/caoergou/portico/internal/ext"},
						LogRecords: []otlpLogRecord{
							{
								TimeUnixNano: ts,
								SeverityText: "INFO",
								Body:         otlpAnyValue{StringValue: &body},
								Attributes:   attrs,
							},
						},
					},
				},
			},
		},
	}
	return s.wc.postJSON(ctx, payload, nil)
}
