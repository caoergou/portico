package gateway

import (
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// metrics keeps Prometheus counters fed by the MeterRecord hook. It has no
// dependency: the text format is small enough to write by hand. Token labels
// use OpenTelemetry GenAI attribute names (gen_ai.provider.name,
// gen_ai.request.model, gen_ai.token.type) with dots turned into underscores,
// alongside OTel GenAI v0.1.0 gen_ai_client_* metrics.
type metrics struct {
	mu                sync.Mutex
	started           time.Time
	attempts          map[string]float64
	fallbacks         map[string]float64
	requests          map[string]float64 // labels -> count
	tokens            map[string]float64
	cost              map[string]float64
	latency           map[string]*histogram // kind -> histogram
	otelTokens        map[string]float64
	otelDuration      map[string]*histogram // label set -> histogram
	softBudgetAlerts  map[string]float64
	cooldowns         map[string]float64
	guardrailActions  map[string]float64
	promptCacheEvents map[string]float64
	trafficAdmissions map[string]float64
}

var (
	latencyBuckets           = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	otelGenAIDurationBuckets = []float64{0.01, 0.02, 0.04, 0.08, 0.16, 0.32, 0.64, 1.28, 2.56, 5.12, 10.24, 20.48, 40.96, 81.92}
)

type histogram struct {
	counts []float64
	sum    float64
	n      float64
}

func newMetrics() *metrics {
	return &metrics{
		started:           time.Now(),
		attempts:          map[string]float64{},
		fallbacks:         map[string]float64{},
		requests:          map[string]float64{},
		tokens:            map[string]float64{},
		cost:              map[string]float64{},
		latency:           map[string]*histogram{},
		otelTokens:        map[string]float64{},
		otelDuration:      map[string]*histogram{},
		softBudgetAlerts:  map[string]float64{},
		cooldowns:         map[string]float64{},
		guardrailActions:  map[string]float64{},
		promptCacheEvents: map[string]float64{},
		trafficAdmissions: map[string]float64{},
	}
}

func label(pairs ...string) string {
	var b strings.Builder
	for i := 0; i+1 < len(pairs); i += 2 {
		if i > 0 {
			b.WriteByte(',')
		}
		v := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`).Replace(pairs[i+1])
		fmt.Fprintf(&b, `%s="%s"`, pairs[i], v)
	}
	return b.String()
}

func (m *metrics) observe(c *Call) {
	kind, _, _ := strings.Cut(c.Capability, ":")
	sec := time.Since(c.Started).Seconds()
	if sec < 0 {
		sec = 0
	}
	sys, opName, reqModel := deriveOTelGenAIAttributes(c)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[label("kind", kind, "capability", c.Capability, "plugin", c.Plugin, "status", c.Status)]++
	for i, attempt := range c.Attempts {
		m.attempts[label("channel", attempt.Plugin, "protocol", attempt.Protocol, "status", attempt.Status, "code", strconv.Itoa(attempt.HTTPStatus))]++
		if i > 0 {
			m.fallbacks[label("channel", attempt.Plugin, "status", attempt.Status)]++
		}
	}
	provider, model, _ := strings.Cut(strings.TrimPrefix(c.Capability, "model:"), "/")
	if n := len(c.Attempts); provider == "managed" && n > 0 && c.Attempts[n-1].SupplierID != "" {
		provider = c.Attempts[n-1].SupplierID
	}
	for _, d := range c.Dims {
		if strings.HasSuffix(d.Dim, "_tokens") && kind == "model" {
			tokType := strings.TrimSuffix(d.Dim, "_tokens")
			m.tokens[label("gen_ai_provider_name", provider, "gen_ai_request_model", model, "gen_ai_token_type", tokType)] += d.Quantity
			m.otelTokens[label("gen_ai_system", sys, "gen_ai_operation_name", opName, "gen_ai_request_model", reqModel, "gen_ai_token_type", tokType)] += d.Quantity
		}
		if d.Cost != 0 {
			m.cost[label("currency", d.Currency, "kind", kind, "plugin", c.Plugin)] += d.Cost
		}
	}
	if c.Status == "denied" {
		return
	}
	observeHistogram(m.latency, kind, latencyBuckets, sec)
	if kind == "model" {
		otelLbl := label("gen_ai_system", sys, "gen_ai_operation_name", opName, "gen_ai_request_model", reqModel)
		if c.Status != "ok" && c.Status != "succeeded" {
			otelLbl = label("gen_ai_system", sys, "gen_ai_operation_name", opName, "gen_ai_request_model", reqModel, "error_type", safeOTelErrorType(c))
		}
		observeHistogram(m.otelDuration, otelLbl, otelGenAIDurationBuckets, sec)
	}
}

func observeHistogram(m map[string]*histogram, key string, buckets []float64, sec float64) {
	h := m[key]
	if h == nil {
		h = &histogram{counts: make([]float64, len(buckets))}
		m[key] = h
	}
	for i, b := range buckets {
		if sec <= b {
			h.counts[i]++
		}
	}
	h.sum += sec
	h.n++
}

func deriveOTelGenAIAttributes(c *Call) (system, opName, reqModel string) {
	if n := len(c.Attempts); n > 0 {
		last := c.Attempts[n-1]
		supplierID := last.SupplierID
		if c.otelSupplierID != nil {
			supplierID = *c.otelSupplierID
		}
		switch {
		case supplierID != "":
			system = strings.ToLower(strings.TrimSpace(supplierID))
		case last.Protocol == "anthropic":
			system = "anthropic"
		case last.Protocol == "openai-chat" || last.Protocol == "openai-responses":
			system = "openai"
		case last.Protocol == "gemini":
			system = "gemini"
		case last.Protocol != "":
			system = strings.ToLower(strings.TrimSpace(last.Protocol))
		}
	}
	prov, capModel, _ := strings.Cut(strings.TrimPrefix(c.Capability, "model:"), "/")
	if system == "" {
		if prov != "" && prov != "managed" {
			system = prov
		} else if c.Plugin != "" {
			system = c.Plugin
		} else {
			system = "unknown"
		}
	}

	opName = "chat"
	if strings.Contains(strings.ToLower(c.Capability), "embed") || strings.Contains(strings.ToLower(c.RequestedModel), "embed") {
		opName = "embeddings"
	}

	switch {
	case capModel != "":
		reqModel = capModel
	case c.UpstreamModel != "":
		reqModel = c.UpstreamModel
	default:
		reqModel = "unknown"
	}
	return system, opName, reqModel
}

func safeOTelErrorType(c *Call) string {
	switch c.Status {
	case "denied":
		return "denied"
	case "unknown":
		return "outcome_unknown"
	case "aborted":
		return "aborted"
	}
	if n := len(c.Attempts); n > 0 {
		last := c.Attempts[n-1]
		if last.EgressFailure != "" {
			return last.EgressFailure
		}
		if last.HTTPStatus >= 400 {
			return strconv.Itoa(last.HTTPStatus)
		}
	}
	return "upstream_error"
}

func (m *metrics) recordSoftBudgetAlert(scope, state, currency string) {
	if scope == "" {
		scope = "user"
	}
	if state == "" {
		state = "unknown"
	}
	if currency == "" {
		currency = "USD"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.softBudgetAlerts[label("scope", scope, "state", state, "currency", strings.ToUpper(currency))]++
}

func (m *metrics) recordChannelCooldown(channelID, deploymentID, level, reason string) {
	if level == "" {
		level = "deployment"
	}
	if reason == "" {
		reason = "unknown"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cooldowns[label("channel", channelID, "deployment", deploymentID, "level", level, "reason", reason)]++
}

// RecordSoftBudgetAlert increments tollarch_soft_budget_alerts_total for soft monthly budget notifications.
func (g *Gateway) RecordSoftBudgetAlert(scope, state, currency string) {
	if g != nil && g.metrics != nil {
		g.metrics.recordSoftBudgetAlert(scope, state, currency)
	}
}

// RecordChannelCooldown increments tollarch_channel_cooldowns_total when a channel or deployment enters cooldown.
func (g *Gateway) RecordChannelCooldown(channelID, deploymentID, level, reason string) {
	if g != nil && g.metrics != nil {
		g.metrics.recordChannelCooldown(channelID, deploymentID, level, reason)
	}
}

// RecordGuardrailAction increments tollarch_guardrail_actions_total with low-cardinality action and outcome labels.
func (g *Gateway) RecordGuardrailAction(action, outcome string) {
	if g == nil || g.metrics == nil {
		return
	}
	if action == "" {
		action = "unknown"
	}
	if outcome == "" {
		outcome = "unknown"
	}
	g.metrics.mu.Lock()
	g.metrics.guardrailActions[label("action", action, "outcome", outcome)]++
	g.metrics.mu.Unlock()
}

// RecordPromptCacheEvent increments tollarch_prompt_cache_events_total with low-cardinality status and reason labels.
func (g *Gateway) RecordPromptCacheEvent(cacheStatus, reason string) {
	if g == nil || g.metrics == nil {
		return
	}
	if cacheStatus == "" {
		cacheStatus = "unknown"
	}
	if reason == "" {
		reason = "unknown"
	}
	g.metrics.mu.Lock()
	g.metrics.promptCacheEvents[label("cache_status", cacheStatus, "reason", reason)]++
	g.metrics.mu.Unlock()
}

// RecordTrafficAdmission increments tollarch_traffic_admissions_total with low-cardinality traffic_class and outcome labels.
func (g *Gateway) RecordTrafficAdmission(trafficClass, outcome string) {
	if g == nil || g.metrics == nil {
		return
	}
	if trafficClass == "" {
		trafficClass = "interactive"
	}
	if outcome == "" {
		outcome = "unknown"
	}
	g.metrics.mu.Lock()
	g.metrics.trafficAdmissions[label("traffic_class", trafficClass, "outcome", outcome)]++
	g.metrics.mu.Unlock()
}

func writeCounter(w http.ResponseWriter, name, help string, series map[string]float64) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s counter\n", name, help, name)
	keys := make([]string, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(w, "%s{%s} %g\n", name, k, series[k])
	}
}

func writeHistogram(w http.ResponseWriter, name, help string, buckets []float64, series map[string]*histogram, rawLabelKey bool) {
	fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s histogram\n", name, help, name)
	keys := make([]string, 0, len(series))
	for k := range series {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		h := series[k]
		prefix := k
		if !rawLabelKey {
			prefix = fmt.Sprintf("kind=%q", k)
		}
		for i, b := range buckets {
			fmt.Fprintf(w, "%s_bucket{%s,le=\"%g\"} %g\n", name, prefix, b, h.counts[i])
		}
		fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %g\n%s_sum{%s} %g\n%s_count{%s} %g\n", name, prefix, h.n, name, prefix, h.sum, name, prefix, h.n)
	}
}

func (m *metrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	m.mu.Lock()
	defer m.mu.Unlock()
	fmt.Fprintf(w, "# HELP tollarch_build_info Build information.\n# TYPE tollarch_build_info gauge\ntollarch_build_info{version=%q} 1\n", Version)
	fmt.Fprintf(w, "# HELP tollarch_uptime_seconds Seconds since the process started.\n# TYPE tollarch_uptime_seconds gauge\ntollarch_uptime_seconds %g\n", time.Since(m.started).Seconds())
	writeCounter(w, "tollarch_model_attempts_total", "Actual outbound model attempts, by channel and adapter outcome.", m.attempts)
	writeCounter(w, "tollarch_model_fallback_attempts_total", "Standby attempts for managed model requests.", m.fallbacks)
	writeCounter(w, "tollarch_requests_total", "Calls to a capability, by outcome (ok, error, denied, unknown).", m.requests)
	writeCounter(w, "tollarch_gen_ai_tokens_total", "Model tokens, labelled with OpenTelemetry GenAI attribute names.", m.tokens)
	writeCounter(w, "tollarch_cost_total", "Priced cost of calls, by currency.", m.cost)
	writeCounter(w, "tollarch_soft_budget_alerts_total", "Soft monthly budget warning and exceeded threshold events.", m.softBudgetAlerts)
	writeCounter(w, "tollarch_channel_cooldowns_total", "Upstream channel and deployment cooldown transitions.", m.cooldowns)
	writeCounter(w, "tollarch_guardrail_actions_total", "Egress guardrail policy evaluations with matches or blocks.", m.guardrailActions)
	writeCounter(w, "tollarch_prompt_cache_events_total", "Prompt cache hit, cold-start, and cache-break telemetry events.", m.promptCacheEvents)
	writeCounter(w, "tollarch_traffic_admissions_total", "Traffic shaping, bulkhead, and batch reserve events.", m.trafficAdmissions)
	writeCounter(w, "gen_ai_client_token_usage", "OpenTelemetry GenAI v0.1.0 client token usage by system, operation, model, and token type.", m.otelTokens)
	writeHistogram(w, "tollarch_request_duration_seconds", "Time from entitlement check to the last byte, by capability kind.", latencyBuckets, m.latency, false)
	writeHistogram(w, "gen_ai_client_operation_duration_seconds", "OpenTelemetry GenAI v0.1.0 client operation duration in seconds.", otelGenAIDurationBuckets, m.otelDuration, true)
}
