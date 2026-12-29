package gateway

import (
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/caoergou/portico/internal/access"
	"github.com/caoergou/portico/internal/meter"
)

const statsDays = 30

type statsUpstream struct {
	ID           string   `json:"upstream_id"`
	Requests     int      `json:"requests"`
	Succeeded    int      `json:"succeeded"`
	Failed       int      `json:"failed"`
	SuccessRate  *float64 `json:"success_rate"` // of the two before
	P50          *int64   `json:"p50_latency_ms"`
	P95          *int64   `json:"p95_latency_ms"`
	FailoversOut int      `json:"failovers_out"`
	meter.CostSummary
	CooldownState *HealthState   `json:"cooldown_state"`
	CooldownUntil *time.Time     `json:"cooldown_until"`
	Daily         [statsDays]int `json:"daily"`
	ByModel       map[string]int `json:"requests_by_model"`
	TopFailures   []statsReason  `json:"top_failure_reasons"`
	RecentFailed  []string       `json:"recent_failed_request_ids"`
	latencies     []int64
	failures      map[string]int
	statsSpeed
	Models        []statsModelSpeed `json:"models"`
	speeds        speedSamples
	speedsByModel map[string]*modelSpeedSamples
}

type statsSpeed struct {
	TTFTP50      *int64   `json:"ttft_p50_ms"`
	TTFTP95      *int64   `json:"ttft_p95_ms"`
	OutputTPSP50 *float64 `json:"output_tps_p50"`
	OutputTPSP95 *float64 `json:"output_tps_p95"`
	SpeedSamples *int     `json:"speed_samples"`
}

type statsModelSpeed struct {
	UpstreamModel string `json:"upstream_model"`
	statsSpeed
	modelTiming
}

type speedSamples struct {
	ttft []int64
	tps  []float64
}

func (s *speedSamples) add(ttft int64, tps float64) {
	s.ttft = append(s.ttft, ttft)
	s.tps = append(s.tps, tps)
}

func (s *speedSamples) summary() statsSpeed {
	if s == nil || len(s.ttft) == 0 {
		return statsSpeed{}
	}
	slices.Sort(s.ttft)
	slices.Sort(s.tps)
	n := len(s.ttft)
	return statsSpeed{
		TTFTP50: statsPercentile(s.ttft, 50), TTFTP95: statsPercentile(s.ttft, 95),
		OutputTPSP50: statsPercentile(s.tps, 50), OutputTPSP95: statsPercentile(s.tps, 95), SpeedSamples: &n,
	}
}

// modelTiming keeps estimates separate from the existing paired stream fields.
type modelTiming struct {
	TotalP50        *int64   `json:"total_p50_ms"`
	NonStreamTPSP50 *float64 `json:"non_stream_tps_p50"`
	SpeedStatus     string   `json:"speed_status,omitempty"`
}

type modelSpeedSamples struct {
	speedSamples
	totals                                       []int64
	nonStreamRates                               []float64
	success, stream, reportedOutput, unknownMode bool
	askedStream                                  bool // also by requests that failed
}

func (s *modelSpeedSamples) observe(a meter.Attempt, requestStatus string) {
	if a.Test {
		return
	}
	if ttft, tps, ok := a.SpeedSample(); ok {
		s.add(ttft, tps)
	}
	s.askedStream = s.askedStream || a.Stream != nil && *a.Stream
	// An outcome that is not known, such as after a plain 5xx, says nothing
	// about how the successful requests were answered.
	if a.Status != "ok" || eventStatus(requestStatus) != "ok" {
		return
	}
	s.success = true
	if a.LatencyMS > 0 {
		s.totals = append(s.totals, a.LatencyMS)
	}
	if a.Stream == nil {
		s.unknownMode = true
		return
	}
	s.stream = s.stream || *a.Stream
	for _, d := range a.Dims {
		if d.Dim != "output_tokens" {
			continue
		}
		if *a.Stream {
			// Explicit zero is a usage report, but not a paired speed sample.
			s.reportedOutput = true
		} else if d.Quantity > 0 && d.Quantity <= 1<<53-1 && d.Quantity == float64(int64(d.Quantity)) && a.LatencyMS > 0 {
			s.nonStreamRates = append(s.nonStreamRates, d.Quantity/(float64(a.LatencyMS)/1000))
		}
		break
	}
}

func (s *modelSpeedSamples) timing() modelTiming {
	slices.Sort(s.totals)
	t := modelTiming{TotalP50: statsPercentile(s.totals, 50)}
	switch {
	case len(s.ttft) >= minimumModelSamples:
		t.SpeedStatus = "known"
		return t
	case len(s.ttft) > 0:
		t.SpeedStatus = "few"
	case s.stream && !s.reportedOutput:
		t.SpeedStatus = "missing_usage"
	case s.unknownMode || s.stream:
		t.SpeedStatus = "unmeasured"
	case !s.success:
		t.SpeedStatus = "no_success"
	case s.askedStream:
		t.SpeedStatus = "stream_failed"
	default:
		t.SpeedStatus = "no_stream"
	}
	if len(s.nonStreamRates) >= minimumModelSamples {
		slices.Sort(s.nonStreamRates)
		t.NonStreamTPSP50 = statsPercentile(s.nonStreamRates, 50)
	}
	return t
}

func (s *statsUpstream) modelSamples(name string) *modelSpeedSamples {
	if s.speedsByModel == nil {
		s.speedsByModel = make(map[string]*modelSpeedSamples)
	}
	if s.speedsByModel[name] == nil {
		s.speedsByModel[name] = &modelSpeedSamples{}
	}
	return s.speedsByModel[name]
}

type statsReason struct {
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type statsEdge struct {
	From     string         `json:"from"`
	To       string         `json:"to"`
	Count    int            `json:"count"`
	Reasons  map[string]int `json:"reasons"`
	Billed   int            `json:"billed"`
	Unbilled int            `json:"unbilled"`
	Unknown  int            `json:"billing_unknown"`
}

type statsRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

func (g *Gateway) statsAdmin(next http.HandlerFunc) http.HandlerFunc {
	admin := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Portico-Request-Id", newID())
		if g.Cfg.Profile != "selfhost" && hasKeyHeader(r) {
			writeErr(w, access.ErrNotEntitled)
			return
		}
		admin(w, r)
	}
}

// statsStart is the start of the 30 days that end at to.
func statsStart(to time.Time) time.Time { return daysUntil(to, statsDays) }

// daysUntil is the start of the first of the UTC days that end at to.
func daysUntil(to time.Time, days int) time.Time {
	return to.Add(-time.Nanosecond).Truncate(24*time.Hour).AddDate(0, 0, 1-days)
}

func statsWindow(r *http.Request, now time.Time) (statsRange, time.Time, error) {
	query := r.URL.Query()
	var err error
	out := statsRange{To: now.UTC()}
	if raw := query.Get("to"); raw != "" {
		if at, _, err := parseQueryTime(raw); err != nil || at.IsZero() {
			return out, time.Time{}, hintInvalidTo
		}
		out.To, _ = parseQueryEnd(raw)
	}
	chartStart := statsStart(out.To)
	out.From = chartStart
	if raw := query.Get("from"); raw != "" {
		out.From, _, err = parseQueryTime(raw)
		if err != nil || out.From.IsZero() {
			return out, time.Time{}, hintInvalidFrom
		}
	}
	if !out.From.Before(out.To) {
		return out, time.Time{}, hintTimeOrder
	}
	if out.To.Sub(out.From) > 90*24*time.Hour {
		return out, time.Time{}, hintHistoryRange
	}
	return out, chartStart, nil
}

func (g *Gateway) handleUpstreamStats(w http.ResponseWriter, r *http.Request) {
	if q := r.URL.Query(); q.Has("window") || q.Has("bucket") {
		g.handleLiveStats(w, r)
		return
	}
	g.handleAttemptStats(w, r, true)
}

type statsBucket struct {
	Requests  int `json:"requests"`
	Errors    int `json:"errors"`
	Failovers int `json:"failovers"`
}

func (b *statsBucket) add(result callResult, failover bool) {
	b.Requests++
	if result == callFailed {
		b.Errors++
	}
	if failover {
		b.Failovers++
	}
}

type liveUpstream struct {
	ID                       string        `json:"upstream_id"`
	Buckets                  []statsBucket `json:"buckets"`
	CooldownRemainingSeconds *int64        `json:"cooldown_remaining_seconds"`
}

// lastCallCanceled supplies the request-level fallback for both stats views.
// Search records interrupted reads in FailureStage, without the timing and
// stream fields of a model call. A search reply read without interruption
// can still be unusable before the caller leaves.
func lastCallCanceled(capability, status, recorded string, attempts []meter.Attempt) bool {
	if capability == access.WebSearch && len(attempts) > 0 {
		last := attempts[len(attempts)-1]
		if last.HTTPStatus > 0 && last.FailureStage == "" {
			return false
		}
	}
	return canceledRequest(status, recorded, attempts)
}

func (g *Gateway) handleLiveStats(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	window, windowErr := time.ParseDuration(q.Get("window"))
	width, widthErr := time.ParseDuration(q.Get("bucket"))
	if !q.Has("bucket") {
		width, widthErr = time.Minute, nil
	}
	if q.Has("from") || q.Has("to") || windowErr != nil || widthErr != nil ||
		window <= 0 || window > 24*time.Hour || width < time.Minute || width%time.Minute != 0 || window%width != 0 {
		writeErr(w, hintStatsWindow)
		return
	}
	now := g.router().nowTime().UTC()
	first := now.Add(-window)
	n := int(window / width)
	overall := make([]statsBucket, n)
	requests := make([]statsBucket, n)
	byID := make(map[string]*liveUpstream)
	account := func(id string) *liveUpstream {
		if byID[id] == nil {
			byID[id] = &liveUpstream{ID: id, Buckets: make([]statsBucket, n)}
		}
		return byID[id]
	}
	depToConn := g.deploymentToConnectionMap()
	// 单次扫描 [first, now) 同时聚合请求级（requests）与尝试级（overall/upstreams）指标：
	// requests 按最终请求计一次（含无尝试请求与管理员测试），overall/upstreams 按发往供应商的尝试计（排除管理员测试）。
	err := g.Ledger.VisitRequestEvents(r.Context(), first, now, func(row meter.Row) {
		if row.Time.Before(first) || !row.Time.Before(now) {
			return
		}
		i := int(row.Time.Sub(first) / width)
		b := &requests[i]
		b.Requests++
		if requestFailed(row) {
			b.Errors++
		}
		isTest := len(row.Attempts) > 0 && row.Attempts[0].Test
		canceled := lastCallCanceled(row.Capability, row.Status, row.Error, row.Attempts)
		var rowFailover bool
		for j, a := range row.Attempts {
			id := resolveAttemptConnectionID(a, depToConn)
			failover := resolveAttemptFailoverTo(row.Attempts, j, id, depToConn) != ""
			if failover {
				rowFailover = true
			}
			if !isTest {
				result := resultOf(a, canceled && j == len(row.Attempts)-1)
				overall[i].add(result, failover)
				if id != "" {
					account(id).Buckets[i].add(result, failover)
				}
			}
		}
		if rowFailover {
			b.Failovers++
		}
	})
	if err != nil {
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read attempt statistics.")
		return
	}
	for _, c := range g.listConnections() {
		account(c.ID)
	}
	for _, h := range g.RouterHealth() {
		u := account(resolveAttemptConnectionID(meter.Attempt{ConnectionID: h.ConnectionID, DeploymentID: h.DeploymentID}, depToConn))
		var remaining int64
		if left := h.CooldownUntil.Sub(now); left > 0 && (h.State == HealthCooldown || h.State == HealthCredentialPaused) {
			remaining = int64((left-1)/time.Second) + 1
		}
		if u.CooldownRemainingSeconds == nil || *u.CooldownRemainingSeconds < remaining {
			u.CooldownRemainingSeconds = &remaining
		}
	}
	upstreams := make([]*liveUpstream, 0, len(byID))
	for _, u := range byID {
		upstreams = append(upstreams, u)
	}
	sort.Slice(upstreams, func(i, j int) bool { return upstreams[i].ID < upstreams[j].ID })
	writeJSON(w, http.StatusOK, struct {
		statsRange
		BucketSeconds int64           `json:"bucket_seconds"`
		Overall       []statsBucket   `json:"overall"`
		Requests      []statsBucket   `json:"requests"`
		Upstreams     []*liveUpstream `json:"upstreams"`
	}{statsRange{From: first, To: now}, int64(width / time.Second), overall, requests, upstreams})
}

func (g *Gateway) handleRoutingStats(w http.ResponseWriter, r *http.Request) {
	g.handleAttemptStats(w, r, false)
}

func (g *Gateway) handleAttemptStats(w http.ResponseWriter, r *http.Request, upstreams bool) {
	window, chartStart, err := statsWindow(r, g.router().nowTime())
	if err != nil {
		writeErr(w, err)
		return
	}
	from := window.From
	if upstreams && chartStart.Before(from) {
		from = chartStart
	}
	conns := g.listConnections()
	depToConn := connectionDeploymentMap(conns)
	stats := attemptStats{
		accounts:   map[string]*statsUpstream{},
		edges:      map[[2]string]*statsEdge{},
		depToConn:  depToConn,
		knownConns: knownConnectionSet(conns),
	}
	var readErr error
	if upstreams {
		readErr = g.Ledger.VisitStats(r.Context(), from, window.To, func(row meter.StatsRow) {
			stats.addStatsRow(row, window.From, chartStart, true)
		})
	} else {
		readErr = g.Ledger.VisitAttempts(r.Context(), from, window.To, func(at time.Time, requestID string, attempts []meter.Attempt) {
			stats.add(attempts, requestID, "", at, window.From, chartStart, false, false, meter.CostSummary{}, false)
		})
	}
	if readErr != nil {
		setupError(w, http.StatusServiceUnavailable, "ledger_unavailable", "Could not read attempt statistics.")
		return
	}
	if upstreams {
		for _, conn := range conns {
			stats.account(conn.ID)
		}
		for _, h := range g.RouterHealth() {
			stats.account(resolveAttemptConnectionID(meter.Attempt{ConnectionID: h.ConnectionID, DeploymentID: h.DeploymentID}, depToConn)).addHealth(h)
		}
		accounts := make([]*statsUpstream, 0, len(stats.accounts))
		for _, s := range stats.accounts {
			s.SuccessRate = rateRatio(s.Succeeded, s.Succeeded+s.Failed)
			slices.Sort(s.latencies)
			s.P50 = statsPercentile(s.latencies, 50)
			s.P95 = statsPercentile(s.latencies, 95)
			s.statsSpeed = s.speeds.summary()
			s.Models = make([]statsModelSpeed, 0, len(s.ByModel))
			for model := range s.ByModel {
				samples := s.modelSamples(model)
				s.Models = append(s.Models, statsModelSpeed{model, samples.summary(), samples.timing()})
			}
			slices.SortFunc(s.Models, func(a, b statsModelSpeed) int { return strings.Compare(a.UpstreamModel, b.UpstreamModel) })
			for reason, count := range s.failures {
				s.TopFailures = append(s.TopFailures, statsReason{reason, count})
			}
			sort.Slice(s.TopFailures, func(i, j int) bool {
				a, b := s.TopFailures[i], s.TopFailures[j]
				if a.Count != b.Count {
					return a.Count > b.Count
				}
				return a.Reason < b.Reason
			})
			accounts = append(accounts, s)
		}
		sort.Slice(accounts, func(i, j int) bool { return accounts[i].ID < accounts[j].ID })
		writeJSON(w, http.StatusOK, struct {
			statsRange
			DailyFrom string           `json:"daily_from"`
			Upstreams []*statsUpstream `json:"upstreams"`
		}{window, chartStart.Format(time.DateOnly), accounts})
		return
	}
	edges := make([]*statsEdge, 0, len(stats.edges))
	for _, e := range stats.edges {
		edges = append(edges, e)
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		return edges[i].To < edges[j].To
	})
	writeJSON(w, http.StatusOK, struct {
		statsRange
		Pairs []*statsEdge `json:"pairs"`
	}{window, edges})
}

type attemptStats struct {
	accounts   map[string]*statsUpstream
	edges      map[[2]string]*statsEdge
	depToConn  map[string]string
	knownConns map[string]bool
}

func (g *Gateway) deploymentToConnectionMap() map[string]string {
	return connectionDeploymentMap(g.listConnections())
}

func connectionDeploymentMap(conns []Connection) map[string]string {
	m := make(map[string]string, len(conns)*2)
	for _, c := range conns {
		for _, d := range c.Deployments {
			if d.ID != "" && c.ID != "" {
				m[d.ID] = c.ID
			}
		}
	}
	return m
}

func knownConnectionSet(conns []Connection) map[string]bool {
	m := make(map[string]bool, len(conns))
	for _, c := range conns {
		if c.ID != "" {
			m[c.ID] = true
		}
	}
	return m
}

func hasStatsRowSettledCost(row meter.StatsRow) bool {
	return row.Microdollars != nil && !row.CostPending && row.PriceSource != "" && row.PriceSource != "unknown"
}

func hasCostValue(c meter.CostSummary) bool {
	for _, v := range c.Cost {
		if v > 0 {
			return true
		}
	}
	return false
}

// resolveConnID 将无 attempts 记录的部署/插件/渠道字段统一归并到所属供应商连接 ID。
func resolveConnID(depID, plugin, channelID string, depToConn map[string]string, knownConns map[string]bool) string {
	if depID != "" && depToConn != nil {
		if cid := depToConn[depID]; cid != "" {
			return cid
		}
	}
	if strings.HasPrefix(plugin, "channel-") && depToConn != nil {
		if cid := depToConn[strings.TrimPrefix(plugin, "channel-")]; cid != "" {
			return cid
		}
	}
	if channelID != "" && knownConns[channelID] {
		return channelID
	}
	return ""
}

func resolveAttemptConnectionID(a meter.Attempt, depToConn map[string]string) string {
	if a.ConnectionID != "" {
		return a.ConnectionID
	}
	depID := a.DeploymentID
	if depID == "" && strings.HasPrefix(a.Plugin, "channel-") {
		depID = strings.TrimPrefix(a.Plugin, "channel-")
	}
	if depID != "" && depToConn != nil {
		if cid := depToConn[depID]; cid != "" {
			return cid
		}
	}
	return statsUpstreamID(a)
}

func resolveAttemptFailoverTo(attempts []meter.Attempt, i int, from string, depToConn map[string]string) string {
	if from == "" || i+1 == len(attempts) || attempts[i].Status == "ok" {
		return ""
	}
	to := resolveAttemptConnectionID(attempts[i+1], depToConn)
	if to == from {
		return ""
	}
	return to
}

func (s attemptStats) account(id string) *statsUpstream {
	if s.accounts[id] == nil {
		s.accounts[id] = &statsUpstream{
			ID: id, CostSummary: meter.CostSummary{Cost: map[string]float64{}},
			ByModel: map[string]int{}, TopFailures: []statsReason{}, RecentFailed: []string{}, failures: map[string]int{},
		}
	}
	return s.accounts[id]
}

func statsUpstreamID(a meter.Attempt) string {
	if a.ConnectionID != "" {
		return a.ConnectionID
	}
	if a.DeploymentID != "" {
		return "deployment:" + a.DeploymentID
	}
	if a.Plugin != "" {
		return "plugin:" + a.Plugin
	}
	return ""
}

func (s attemptStats) addStatsRow(row meter.StatsRow, from, chartStart time.Time, upstreams bool) {
	if len(row.Attempts) > 0 {
		settled := hasStatsRowSettledCost(row)
		var rc meter.CostSummary
		if settled {
			rc = row.RowCostSummary()
		}
		s.add(row.Attempts, row.RequestID, row.Status, row.Time, from, chartStart, upstreams, settled, rc, lastCallCanceled(row.Capability, row.Status, row.ErrorCode, row.Attempts))
		return
	}
	if !upstreams || !strings.HasPrefix(row.Capability, "model:") || (row.Status != "ok" && row.Status != "succeeded") {
		return
	}
	id := resolveConnID(row.DeploymentID, row.Plugin, row.ChannelID, s.depToConn, s.knownConns)
	if id == "" {
		return
	}
	inWindow := !row.Time.Before(from)
	day := int(row.Time.Sub(chartStart) / (24 * time.Hour))
	inChart := !row.Time.Before(chartStart) && day < statsDays
	if !inWindow && !inChart {
		return
	}
	u := s.account(id)
	if inChart {
		u.Daily[day]++
	}
	if inWindow {
		u.Requests++
		u.Succeeded++
		if row.UpstreamModel != "" {
			u.ByModel[row.UpstreamModel]++
			u.modelSamples(row.UpstreamModel).unknownMode = true
		}
		u.CostSummary.Add(row.RowCostSummary())
	}
}

func (s attemptStats) add(attempts []meter.Attempt, requestID, requestStatus string, at, from, chartStart time.Time, upstreams, settledRow bool, rowCost meter.CostSummary, canceled bool) {
	inWindow := !at.Before(from)
	day := int(at.Sub(chartStart) / (24 * time.Hour))
	inChart := !at.Before(chartStart) && day < statsDays
	var lastOKConn, lastConn string
	var attemptCostAdded bool
	for i, a := range attempts {
		id := resolveAttemptConnectionID(a, s.depToConn)
		if id == "" {
			continue
		}
		lastConn = id
		if a.Status == "ok" {
			lastOKConn = id
		}
		if upstreams && (inWindow || inChart) {
			u := s.account(id)
			if inChart {
				u.Daily[day]++
			}
			if inWindow {
				u.Requests++
				if a.UpstreamModel != "" {
					u.ByModel[a.UpstreamModel]++
					u.modelSamples(a.UpstreamModel).observe(a, requestStatus)
				}
				switch resultOf(a, canceled && i == len(attempts)-1) {
				case callAnswered:
					u.Succeeded++
				case callFailed:
					u.Failed++
					u.failures[statsFailureReason(a.HTTPStatus)]++
					if requestID != "" && len(u.RecentFailed) < 10 && !slices.Contains(u.RecentFailed, requestID) {
						u.RecentFailed = append(u.RecentFailed, requestID)
					}
				}
				if a.LatencyMS > 0 {
					u.latencies = append(u.latencies, a.LatencyMS)
				}
				c := attemptCost(a, settledRow)
				if hasCostValue(c) || c.PendingCostRows > 0 {
					attemptCostAdded = true
				}
				u.CostSummary.Add(c)
				if ttft, tps, ok := a.SpeedSample(); ok {
					u.speeds.add(ttft, tps)
				}
			}
		}
		if !inWindow {
			continue
		}
		to := resolveAttemptFailoverTo(attempts, i, id, s.depToConn)
		if to == "" {
			continue
		}
		if upstreams {
			s.account(id).FailoversOut++
			continue
		}
		key := [2]string{id, to}
		edge := s.edges[key]
		if edge == nil {
			edge = &statsEdge{From: id, To: to, Reasons: map[string]int{}}
			s.edges[key] = edge
		}
		edge.Count++
		reason := statsFailureReason(a.HTTPStatus)
		edge.Reasons[reason]++
		cost := attemptCost(a, false)
		if hasCostValue(cost) {
			edge.Billed++
		} else if cost.PendingCostRows == 0 {
			edge.Unbilled++
		} else {
			edge.Unknown++
		}
	}
	if upstreams && inWindow && settledRow && !attemptCostAdded {
		target := lastOKConn
		if target == "" {
			target = lastConn
		}
		if target != "" {
			s.account(target).CostSummary.Add(rowCost)
		}
	}
}

func statsFailoverTo(attempts []meter.Attempt, i int, from string) string {
	if from == "" || i+1 == len(attempts) || attempts[i].Status == "ok" {
		return ""
	}
	to := statsUpstreamID(attempts[i+1])
	if to == from {
		return ""
	}
	return to
}

func statsFailureReason(status int) string {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return "credential_rejected"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusRequestTimeout, http.StatusGatewayTimeout:
		return "timeout"
	default:
		if status >= 500 && status < 600 {
			return "5xx"
		}
		return "other"
	}
}

func (s *statsUpstream) addHealth(h DeploymentHealth) {
	priority := func(state HealthState) int {
		switch state {
		case HealthCredentialPaused:
			return 3
		case HealthCooldown:
			return 2
		case HealthHalfOpen:
			return 1
		}
		return 0
	}
	if s.CooldownState != nil && priority(*s.CooldownState) > priority(h.State) {
		return
	}
	if s.CooldownState == nil || *s.CooldownState != h.State {
		s.CooldownState = &h.State
		s.CooldownUntil = nil
	}
	if (h.State == HealthCooldown || h.State == HealthCredentialPaused) && !h.CooldownUntil.IsZero() &&
		(s.CooldownUntil == nil || h.CooldownUntil.After(*s.CooldownUntil)) {
		until := h.CooldownUntil.UTC()
		s.CooldownUntil = &until
	}
}

func statsPercentile[T int64 | float64](sorted []T, percentile int) *T {
	n := len(sorted)
	if n == 0 {
		return nil
	}
	p := min(max(percentile, 0), 100)
	rank := (n/100)*p + ((n%100)*p+99)/100
	value := sorted[min(max(rank, 1), n)-1]
	return &value
}
