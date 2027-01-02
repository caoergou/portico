package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

// The demo shows one month of an invented team. Its request records go through
// the ledger like real ones and are priced by the same code, so every page
// computes its figures from them. The data is the same on every start, placed
// relative to the time of the start.

// demoMember is one person of the team. Alice, Bob and Carol can sign in, see
// auth.NewMockIDP.
type demoMember struct {
	id, name        string
	groups          []string
	client, version string
	models          []string // what they ask for, in turn
}

func (m demoMember) email() string { return m.id + "@example.com" }

// team is the group that the spending of the member counts for.
func (m demoMember) team() string { return m.groups[len(m.groups)-1] }

var demoTeam = []demoMember{
	{"alice", "Alice Admin", []string{"admins", "engineering"}, "claude-code", "2.1.4", []string{"tollarch/coding", "tollarch/fast"}},
	{"bob", "Bob Builder", []string{"engineering"}, "claude-code", "2.1.4", []string{"tollarch/coding"}},
	{"maya", "Maya Chen", []string{"engineering"}, "claude-code", "2.1.2", []string{"tollarch/coding", "tollarch/fast"}},
	{"alex", "Alex Rivera", []string{"engineering"}, "codex", "0.142.0", []string{"demo-gpt-6-2-sol"}},
	{"tom", "Tom Weber", []string{"engineering"}, "codex", "0.140.2", []string{"demo-gpt-6-2-sol", "tollarch/coding"}},
	{"priya", "Priya Nair", []string{"data"}, "openai-sdk", "2.8.1", []string{"demo-gpt-6-2-sol", "demo-gpt-6-luna"}},
	{"omar", "Omar Haddad", []string{"data"}, "anthropic-sdk", "0.71.0", []string{"tollarch/fast"}},
	{"yuki", "Yuki Tanaka", []string{"data"}, "cursor", "2.2.9", []string{"demo-gpt-6-2-sol"}},
	{"carol", "Carol Design", []string{"product"}, "claude-code", "2.1.4", []string{"tollarch/coding"}},
	{"lena", "Lena Fischer", []string{"product"}, "cursor", "2.2.9", []string{"tollarch/fast", "tollarch/coding"}},
}

const reportID = "svc_00000000000000000000000000000722"

var report = demoMember{reportID, "Weekly report", []string{"data"}, "openai-sdk", "2.8.1", []string{"demo-gpt-6-2-sol"}}

func demoPerson(id string) demoMember {
	if id == reportID {
		return report
	}
	return demoTeam[slices.IndexFunc(demoTeam, func(m demoMember) bool { return m.id == id })]
}

var demoGroupNames = map[string]string{"engineering": "Engineering", "data": "Data", "product": "Product"}

type demoModel struct {
	public, upstream, name, account string
	list, model                     string
	groups                          []string
}

type demoAccount struct {
	id, name, protocol string
	path               string // of the simulated provider
	call               string // the rest of the address of a call
	priority           int32
	weight             int
}

const reserveAccount = "demo-reserve"

var demoExchangeRates = map[string]float64{"CNY": 0.14}

// Two OpenAI accounts offer the same catalog model at different rates.
func (a demoAccount) providerID() string {
	if a.id == reserveAccount {
		return "demo-openai"
	}
	return a.id
}

var demoAccounts = []demoAccount{
	{"demo-google", "Demo Google", "openai-chat", "/backup/v1", "/chat/completions", 100, 1},
	{reserveAccount, "Demo Reserve", "openai-chat", "/backup/v1", "/chat/completions", 90, 1},
	{"demo-anthropic", "Demo Anthropic", "anthropic", "/primary", "/v1/messages", 100, 1},
	{"demo-openai", "Demo OpenAI", "openai-chat", "/backup/v1", "/chat/completions", 90, 9},
}

// Every route has a fictional name. Only its capabilities and price come
// from the bundled catalog. Reserve and OpenAI share the Qwen route.
var demoModels = []demoModel{
	{"demo-sonnet-5-6", "claude-sonnet-5-6-demo", "Demo Claude Sonnet 5.6", "demo-anthropic", "anthropic", "claude-sonnet-5-6", []string{"engineering", "product"}},
	{"demo-haiku-5-5", "claude-haiku-5-5-demo", "Demo Claude Haiku 5.5", "demo-anthropic", "anthropic", "claude-haiku-5-5", []string{"data", "engineering", "product"}},
	{"demo-opus-5-6", "claude-opus-5-6-demo", "Demo Claude Opus 5.6", "demo-anthropic", "anthropic", "claude-opus-5-6", []string{"engineering"}},
	{"demo-gpt-6-2-sol", "gpt-6.2-sol-demo", "Demo GPT-6.2 Sol", "demo-openai", "openai", "gpt-6.2-sol", []string{"data", "engineering"}},
	{"demo-gpt-6-luna", "gpt-6-luna-demo", "Demo GPT-6 Luna", "demo-openai", "openai", "gpt-6-luna", []string{"data", "engineering", "product"}},
	{"demo-gpt-6-3-astra", "gpt-6.3-astra-demo", "Demo GPT-6.3 Astra", "demo-openai", "openai", "gpt-6.3-astra", []string{"engineering"}},
	{"demo-gemini-4-hydrogen", "gemini-4-hydrogen-demo", "Demo Gemini 4 Hydrogen", "demo-google", "google", "gemini-4-hydrogen", []string{"engineering"}},
	{"demo-preview", "preview-demo", "Demo Preview", "demo-openai", "", "", []string{"engineering"}},
	{"demo-qwen4-max", "qwen4-max-demo", "Demo Qwen4 Max", "demo-openai", "alibaba-cn", "qwen4-max", []string{"engineering"}},
	{"demo-qwen4-max", "qwen4-max-demo", "Demo Qwen4 Max", reserveAccount, "alibaba-cn", "qwen4-max", []string{"engineering"}},
}

// demoFixedNames lead to a first choice and a backup at the other provider.
var demoFixedNames = map[string][2]string{
	"tollarch/coding": {"demo-sonnet-5-6", "demo-gpt-6-2-sol"},
	"tollarch/fast":   {"demo-haiku-5-5", "demo-gpt-6-luna"},
}

const demoMaxOutput = 8192

func (m demoModel) deployment() string {
	if m.account == reserveAccount {
		return "dep-reserve"
	}
	return "dep-" + m.public
}

func usd(dollars float64) int64 { return int64(dollars * 1_000_000) }

// Limits of the demo. Two more follow the records, see monthlyLimits.
var (
	demoEngineeringMonth = usd(50) // for each member
	demoProductMonth     = usd(30)
	demoCarolDay         = usd(5)
	demoWorkshopLimit    = usd(10) // includes the hold for the large log
)

// demoHistory builds the request records.
type demoHistory struct {
	base        string // address of the simulated providers
	now         time.Time
	rates       map[string]pricing.ResolvedRates
	cards       map[string]catalog.Model
	reserveRate string
	rows        []meter.Row
	ids         int
	// running is the task that goes on while the demo runs.
	running   *demoTask
	dataLimit int64
	// The dates in Change history also determine which spending counts.
	carolSince, dataSince          time.Time
	engineeringSince, productSince time.Time
}

func newDemoHistory(cat *catalog.Catalog, base string, now time.Time) (*demoHistory, error) {
	h := &demoHistory{base: base, now: now.UTC(), rates: map[string]pricing.ResolvedRates{}}
	h.cards = map[string]catalog.Model{}
	for _, m := range demoModels {
		card, ok := m.card(cat)
		if !ok || card.Modalities == nil || card.Context <= demoMaxOutput {
			return nil, fmt.Errorf("missing demo model %s", m.model)
		}
		h.cards[m.deployment()] = card
		if m.list == "" {
			continue
		}
		rates := pricing.Resolve(pricing.Request{Catalog: cat, Official: &pricing.OfficialLink{List: m.list, Model: m.model}})
		if rates.Source == pricing.SourceUnknown {
			return nil, fmt.Errorf("missing demo price %s", m.model)
		}
		if m.account == reserveAccount {
			// The snapshot quotes Qwen4 in USD. Reserve offers a custom CNY
			// price at the same exchange rate used to settle the request.
			convert := func(v *int64) *int64 {
				if v == nil {
					return nil
				}
				return new(int64(math.Round(float64(*v) / demoExchangeRates["CNY"])))
			}
			own := pricing.RateCard{Currency: "CNY", InputMicrodollarsPer1M: convert(rates.InputMicrodollarsPer1M), OutputMicrodollarsPer1M: convert(rates.OutputMicrodollarsPer1M), CacheReadMicrodollarsPer1M: convert(rates.CacheReadMicrodollarsPer1M), CacheWriteMicrodollarsPer1M: convert(rates.CacheWriteMicrodollarsPer1M)}
			raw, err := json.Marshal(own)
			if err != nil {
				return nil, err
			}
			h.reserveRate = string(raw)
			rates = pricing.ResolveModelRates(&own, nil, "", "")
		}
		h.rates[m.deployment()] = rates
	}
	if err := h.build(); err != nil {
		return nil, err
	}
	return h, nil
}

// id is another one on every call, in the same order on every start.
func (h *demoHistory) id() string {
	h.ids++
	return sha256Hex(fmt.Sprintf("demo:%d", h.ids))
}

func demoModelNamed(name string) demoModel {
	if fixed, ok := demoFixedNames[name]; ok {
		name = fixed[0]
	}
	return demoModels[slices.IndexFunc(demoModels, func(m demoModel) bool { return m.public == name })]
}

func (m demoModel) provider() demoAccount {
	return demoAccounts[slices.IndexFunc(demoAccounts, func(a demoAccount) bool { return a.id == m.account })]
}

// demoTask is a run of requests that belong together.
type demoTask struct {
	who    demoMember
	model  string // as the client asks for it
	key    string // synthetic digest of a distinct X-Tollarch-Run-Id
	r      *rand.Rand
	weight float64 // how much a step reads and writes
	size   float64 // tokens that the conversation has reached
}

// task starts one. Its steps depend on seed alone.
func (h *demoHistory) task(id, model string, seed uint64, weight float64) *demoTask {
	t := &demoTask{who: demoPerson(id), model: model, key: h.id(),
		r: rand.New(rand.NewPCG(616, seed)), weight: weight}
	t.size = 40_000 + t.r.Float64()*50_000
	return t
}

// step is what the next request of the task uses, and how long the answer takes.
func (t *demoTask) step(m demoModel) (pricing.Usage, time.Duration) {
	fresh := 300 + t.r.IntN(1800)
	added := int(t.weight * (4000 + t.r.Float64()*15_000))
	out := min(int(t.weight*(500+t.r.Float64()*4200)), demoMaxOutput)
	u := pricing.Usage{"input_tokens": float64(fresh), "output_tokens": float64(out), "cache_read_tokens": float64(int(t.size)), "cache_write_tokens": float64(added)}
	if m.account != "demo-anthropic" { // writing the cache is not billed apart there
		u["input_tokens"] += u["cache_write_tokens"]
		delete(u, "cache_write_tokens")
	}
	t.size = min(t.size+float64(added+out), 170_000)
	return u, time.Duration(900+out*(6+t.r.IntN(5))) * time.Millisecond
}

// row is the record of a request before its result is known.
func (h *demoHistory) row(t *demoTask, at time.Time) meter.Row {
	m, revision := demoModelNamed(t.model), int64(0)
	if _, ok := demoFixedNames[t.model]; ok {
		revision = 1
	}
	person := slices.IndexFunc(demoTeam, func(o demoMember) bool { return o.id == t.who.id })
	kind, key := "human", t.who.id+"-laptop"
	if t.who.id == reportID {
		kind, key = "service", "report-job"
	}
	// The seeded rows go straight to RecordDurable. Give them the same
	// billing attribution as later requests that go through BeginAttempt.
	ctx := meter.WithBillingGroup(context.Background(), demoPerson(t.who.id).team())
	group, run := meter.BillingAttribution(ctx, t.key)
	return meter.Row{PrincipalKind: &kind, BillingGroupID: group, RunID: run, Time: at.UTC(), RequestID: h.id()[:16], User: t.who.id, KeyID: "key-demo-" + t.who.id, Key: key,
		Client: t.who.client, ClientVersion: t.who.version, ClientIP: fmt.Sprintf("192.0.2.%d", 10+person), Origin: meter.OriginClient,
		Capability: "model:managed/" + m.public, RequestedModel: t.model, SlotRevision: revision, SessionKeyHash: t.key, SessionSource: "header"}
}

func (t *demoTask) protocol() string {
	switch t.who.client {
	case "claude-code", "anthropic-sdk":
		return "anthropic"
	case "codex":
		return "openai-responses"
	}
	return "openai-chat"
}

// attempt is one call to the provider of m.
func (h *demoHistory) attempt(t *demoTask, m demoModel, took time.Duration) meter.Attempt {
	a, stream := m.provider(), true
	ms := took.Milliseconds()
	first, zero := min(ms, 600+ms/20), int64(0)
	egress := "direct"
	if a.id == reserveAccount {
		egress = "proxy-demo"
	}
	var needs *meter.SlotNeeds
	if _, fixed := demoFixedNames[t.model]; fixed {
		needs = &meter.SlotNeeds{} // The script generates plain streaming text.
	}
	return meter.Attempt{ID: h.id()[:16], SlotNeeds: needs, ConnectionID: a.id, DeploymentID: m.deployment(), SupplierName: "channel-" + m.deployment(), SupplierID: a.providerID(),
		Funding: &meter.FundingSource{Mode: string(pricing.BillingPayGo)},
		Plugin:  "channel-" + m.deployment(), UpstreamModel: m.upstream, Protocol: a.protocol, Revision: 1, Egress: egress, Stream: &stream, Warnings: []string{"guardrail:redact_restore:0"},
		AccountName: a.name, ClientProtocol: t.protocol(), Converted: t.protocol() != a.protocol, Status: "ok", HTTPStatus: 200, LatencyMS: ms,
		FirstByteMS: &first, ConnectedMS: &zero, SentMS: &zero, RepliedMS: &first, RequestLine: "POST " + h.base + a.path + a.call}
}

// answer settles the row with the usage that the provider of m reported.
func (h *demoHistory) answer(t *demoTask, row *meter.Row, m demoModel, u pricing.Usage, took time.Duration) {
	// The demo's synthetic prompts always use five-minute cache writes.
	if writes, ok := u["cache_write_tokens"]; ok {
		u[pricing.Write5m], u[pricing.Write1h] = writes, 0
	}
	a, rates := h.attempt(t, m, took), h.rates[m.deployment()]
	micros, dims, pending, tier := pricing.ComputeMicrodollarsWithTier(rates, u)
	row.ContextTierApplied = tier
	a.Dims = dims
	row.Attempts = append(row.Attempts, a)
	row.Capability = "model:managed/" + m.public
	row.Status, row.LatencyMS = "ok", row.LatencyMS+took.Milliseconds()
	row.Microdollars, row.Currency, row.PriceSource, row.CostPending, row.Dims = micros, rates.Currency, string(rates.Source), pending, dims
}

// refuse adds a call that the provider of m refused.
func (h *demoHistory) refuse(t *demoTask, row *meter.Row, m demoModel, status int, class, reason string, headers ...string) {
	const took = 240 * time.Millisecond
	a := h.attempt(t, m, took)
	body, _ := json.Marshal(map[string]any{"type": "error", "error": map[string]any{"type": reason, "message": "Simulated answer of the demo."}})
	a.Status, a.HTTPStatus, a.FailureClass, a.ErrorType, a.FirstByteMS = "error", status, class, reason, nil
	a.Endpoint, a.ReplyFormat, a.ReplyBytes = strings.TrimPrefix(a.RequestLine, "POST http://"), "json", int64(len(body))
	a.Exchange = &meter.AttemptExchange{Reply: &meter.WireText{Start: fmt.Sprintf("HTTP/1.1 %d %s", status, demoStatusText[status]),
		Headers: append([]string{"content-type: application/json"}, headers...), Body: string(body), Bytes: a.ReplyBytes}}
	row.Attempts = append(row.Attempts, a)
	row.LatencyMS += took.Milliseconds()
}

var demoStatusText = map[int]string{401: "Unauthorized", 429: "Too Many Requests", 503: "Service Unavailable"}

// next answers one more step of the task and returns when it ended.
func (h *demoHistory) next(t *demoTask, at time.Time) time.Time {
	m, row := demoModelNamed(t.model), h.row(t, at)
	u, took := t.step(m)
	h.answer(t, &row, m, u, took)
	h.rows = append(h.rows, row)
	return at.Add(took)
}

// switched is a step whose first provider answered 429, so that the backup of
// the fixed name took over.
func (h *demoHistory) switched(t *demoTask, at time.Time) time.Time {
	first, row := demoModelNamed(t.model), h.row(t, at)
	backup := demoModelNamed(demoFixedNames[t.model][1])
	u, took := t.step(backup)
	h.refuse(t, &row, first, 429, "rate_limited", "rate_limit_error", "retry-after: 30")
	h.answer(t, &row, backup, u, took)
	h.rows = append(h.rows, row)
	return at.Add(took)
}

// canceled is a step that the member stopped while the answer came in. The
// provider had not reported what it used, so the cost stays open.
func (h *demoHistory) canceled(t *demoTask, at time.Time) time.Time {
	const took = 11 * time.Second
	m, row := demoModelNamed(t.model), h.row(t, at)
	a := h.attempt(t, m, took)
	a.Status, a.EndedBy, a.FailureStage, a.ReplyFormat, a.ReplyBytes = "error", meter.EndedByClient, "reading", "stream", 5482
	a.Endpoint = strings.TrimPrefix(a.RequestLine, "POST http://")
	row.Attempts = append(row.Attempts, a)
	row.Status, row.Error, row.PriceSource, row.CostPending, row.LatencyMS = "aborted", "The model provider could not complete the request.", "unknown", true, took.Milliseconds()
	h.rows = append(h.rows, row)
	return at.Add(took)
}

// failed is a request that ended with an error of its only provider.
func (h *demoHistory) failed(t *demoTask, at time.Time, class, reason string) time.Time {
	row := h.row(t, at)
	h.refuse(t, &row, demoModelNamed(t.model), 503, class, reason)
	row.Status, row.Error, row.PriceSource, row.CostPending = "error", "The model provider could not complete the request.", "unknown", true
	h.rows = append(h.rows, row)
	return at.Add(time.Second)
}

// run adds steps with a short pause between them.
func (h *demoHistory) run(t *demoTask, at time.Time, steps int) time.Time {
	for range steps {
		at = h.next(t, at).Add(time.Duration(6+t.r.IntN(45)) * time.Second)
	}
	return at
}

func (h *demoHistory) build() error {
	h.month()
	h.lastDay()
	h.bobsTask()
	day := h.now.Truncate(24 * time.Hour)
	h.engineeringSince = day.AddDate(0, 0, -28).Add(9 * time.Hour)
	h.productSince = h.engineeringSince.Add(4 * time.Minute)
	end := h.now
	if end.Sub(day) < 2*time.Minute {
		// Before a new task can finish, show yesterday’s last one.
		end = day.Add(-time.Minute)
	}
	h.carolSince, _ = quota.Window(end, time.UTC, quota.Monthly)
	if err := h.carolsDay(end); err != nil {
		return err
	}
	if err := h.examples(); err != nil {
		return err
	}
	h.running = h.task("maya", "tollarch/fast", 9001, 0.5)
	h.run(h.running, h.now.Add(-9*time.Minute), 6)
	slices.SortStableFunc(h.rows, func(a, b meter.Row) int { return a.Time.Compare(b.Time) })
	return nil
}

// month fills the days before the last 24 hours: busy on working days, quiet at
// the weekend.
func (h *demoHistory) month() {
	turns := []string{"bob", "alex", "priya", "maya", "tom", "carol", "yuki", "bob", "omar", "maya", "alex", "lena", "priya", "bob", "tom", "yuki", "alice"}
	today, turn := h.now.Truncate(24*time.Hour), 0
	for ago := 35; ago >= 1; ago-- {
		day := today.AddDate(0, 0, -ago)
		r := rand.New(rand.NewPCG(99, uint64(ago)))
		tasks := 3 + r.IntN(4)
		if ago > 24 {
			tasks-- // the team grew into it
		}
		if day.Weekday() == time.Saturday || day.Weekday() == time.Sunday {
			tasks = 1
		}
		for i := range tasks {
			who := demoPerson(turns[turn%len(turns)])
			turn++
			at := day.Add(7*time.Hour + time.Duration(r.IntN(11*60))*time.Minute)
			if at.After(h.now.Add(-25*time.Hour)) || (who.id == "carol" && ago == 1 && h.now.Sub(today) < 2*time.Minute) {
				continue
			}
			weight := 1.2 + r.Float64()*1.2
			if who.id == "bob" && r.IntN(3) == 0 {
				weight = 3
			}
			t := h.task(who.id, who.models[turn%len(who.models)], uint64(ago*100+i), weight)
			h.run(t, at, 3+r.IntN(6))
		}
		at := day.Add(13 * time.Hour)
		switch ago {
		case 9, 17:
			t := h.task("maya", "tollarch/coding", uint64(ago), 1.5)
			h.run(t, h.switched(t, h.run(t, at, 3)).Add(30*time.Second), 2)
		case 5, 20:
			t := h.task("alex", "demo-gpt-6-2-sol", uint64(ago), 1.5)
			h.run(t, h.failed(t, h.run(t, at, 2), "overloaded", "server_is_overloaded").Add(time.Minute), 3)
		case 4, 11, 24: // large tasks, so that no two weeks look the same
			who := []string{"tom", "bob", "maya"}[ago%3]
			h.run(h.task(who, "tollarch/coding", uint64(ago), 2.6), at, 11)
		}
	}
}

// lastDay has enough requests to judge both providers whatever the weekday is.
func (h *demoHistory) lastDay() {
	for i, task := range []struct {
		who   string
		ago   time.Duration
		steps int
	}{
		{"tom", 23 * time.Hour, 5}, {"priya", 21 * time.Hour, 7}, {"maya", 19 * time.Hour, 6}, {"yuki", 16 * time.Hour, 5},
		{"omar", 13 * time.Hour, 6}, {"alex", 11 * time.Hour, 7}, {"alice", 9 * time.Hour, 5}, {"lena", 7 * time.Hour, 4}, {"priya", 5 * time.Hour, 6},
	} {
		who := demoPerson(task.who)
		h.run(h.task(who.id, who.models[i%len(who.models)], uint64(5000+i), 1.4), h.now.Add(-task.ago), task.steps)
	}
	h.run(h.task("maya", "demo-gemini-4-hydrogen", 5101, 0.4), h.now.Add(-14*time.Hour), 26)
	h.run(h.task("alice", "demo-opus-5-6", 5102, 0.6), h.now.Add(-12*time.Hour), 3)
	// A large document crosses Astra's long-context price threshold.
	astra := h.task("alex", "demo-gpt-6-3-astra", 5103, 0.6)
	doc := h.row(astra, h.run(astra, h.now.Add(-10*time.Hour), 2))
	h.answer(astra, &doc, demoModelNamed(astra.model), pricing.Usage{"input_tokens": 300_000, "output_tokens": 1000}, 18*time.Second)
	h.rows = append(h.rows, doc)
	t := h.task("alex", "tollarch/coding", 5100, 1.2)
	at := h.run(t, h.now.Add(-3*time.Hour-20*time.Minute), 3)
	h.run(t, h.switched(t, at).Add(40*time.Second), 2)
}

const demoBobSteps = 26

// bobsTask is the task that the tour of the demo follows. One step switched to
// the backup, one costs more than all others, and one was canceled.
func (h *demoHistory) bobsTask() {
	// The earlier run is also incomplete. Compare its 503 with the
	// canceled step of the workshop without treating either as free.
	earlier := h.task("bob", "demo-gpt-6-2-sol", 7000, 0.8)
	// No documented refusal class: this 503 does not prove that the
	// provider rejected the request before it started billing.
	failed := h.failed(earlier, h.run(earlier, h.now.Add(-6*time.Hour), 3), "", "service_unavailable")
	h.run(earlier, failed.Add(time.Minute), 3)
	t := h.task("bob", "tollarch/coding", 7001, 0.8)
	at := h.now.Add(-105 * time.Minute)
	for step := 1; step <= demoBobSteps; step++ {
		switch step {
		case 9:
			at = h.switched(t, at)
		case 17:
			// The client sent a large log with every line new to the cache.
			m, row := demoModelNamed(t.model), h.row(t, at)
			h.answer(t, &row, m, pricing.Usage{"input_tokens": 2180, "output_tokens": 6900, "cache_read_tokens": 0, "cache_write_tokens": 486_000}, 74*time.Second)
			h.rows = append(h.rows, row)
			at = at.Add(74 * time.Second)
		case 22:
			at = h.canceled(t, at)
		default:
			at = h.next(t, at)
		}
		row := &h.rows[len(h.rows)-1]
		row.KeyID, row.Key = "key-demo-workshop", "workshop"
		at = at.Add(time.Duration(20+t.r.IntN(70)) * time.Second)
	}
}

// carolsDay ends with a refusal. Early in the morning she reviews three
// large files instead of building up a conversation over many turns.
func (h *demoHistory) carolsDay(end time.Time) error {
	t := h.task("carol", "tollarch/coding", 8001, 8.5)
	start := end.Truncate(24 * time.Hour)
	span := min(end.Sub(start), 4*time.Hour)
	steps := 15
	if span < time.Hour {
		steps = 3
	}
	gap := span / time.Duration(steps)
	at := end.Add(-span)
	for range steps {
		m, row := demoModelNamed(t.model), h.row(t, at)
		u, took := t.step(m)
		if steps == 3 {
			u = pricing.Usage{"cache_write_tokens": 610000, "cache_read_tokens": 0, "input_tokens": 1200, "output_tokens": 1600}
			took = 19 * time.Second
		}
		h.answer(t, &row, m, u, took)
		h.rows = append(h.rows, row)
		at = at.Add(gap)
	}
	row := h.row(t, end.Add(-time.Second))
	row.Status, row.Error, row.PriceSource, row.CostPending, row.LatencyMS = "denied", access.ErrBudget.Error(), "unknown", true, 3
	spent := h.spent(start, func(m demoMember) bool { return m.id == "carol" })
	return h.deny(row, quota.Limit{Layer: quota.LayerPerson, Period: quota.Daily, Currency: "USD", Amount: demoCarolDay}, spent, 500_000)
}

// These tasks are sequential. Their previous steps have settled and hold nothing.
func (h *demoHistory) deny(row meter.Row, limit quota.Limit, spent, input int64) error {
	needed, err := quota.ManagedAmount(h.rates[demoModelNamed(row.RequestedModel).deployment()], input, demoMaxOutput, 1)
	if err != nil {
		return err
	}
	_, reset := quota.Window(row.Time, time.UTC, limit.Period)
	row.Refusal = limit.Refusal(row.User, &spent, new(int64), &needed, reset).Refusal
	row.Refusal.OwnerName = demoGroupNames[limit.Source]
	h.rows = append(h.rows, row)
	return nil
}

// spent sums the known costs of members since a time.
func (h *demoHistory) spent(since time.Time, of func(demoMember) bool) int64 {
	var sum int64
	for _, r := range h.rows {
		if !meter.IsProbe(r.Capability) && r.Microdollars != nil && !r.Time.Before(since) && of(demoPerson(r.User)) {
			sum += *r.Microdollars
		}
	}
	return sum
}

// monthlyLimits are the two amounts that follow the records: what an
// administrator would set after seeing them. Everything else is constant.
func (h *demoHistory) monthlyLimits() (carolMonth, dataMonth int64) {
	step := func(amount, by int64) int64 { return (amount/by + 1) * by }
	carol := h.spent(h.carolSince, func(m demoMember) bool { return m.id == "carol" })
	return max(step(carol+demoCarolDay, usd(2)), usd(10)), h.dataLimit
}

// reports places the refused job late enough in its month to have a
// meaningful limit, but within the seven dates shown in Request records.
func (h *demoHistory) reports() error {
	end := h.now.Add(-2 * time.Minute)
	// Even after another 24 hours, a request at most six days old
	// fits within seven calendar dates in every visitor’s time zone.
	if h.now.Day() <= 5 {
		start, _ := quota.Window(h.now, time.UTC, quota.Monthly)
		end = start.Add(-time.Second)
		// Avoid a second job just minutes after the month-end one.
		if h.now.Sub(start) >= 15*time.Minute {
			h.run(h.task(reportID, "demo-gpt-6-2-sol", 9104, 1), h.now.Add(-15*time.Minute), 5)
		}
	}
	for i := 1; i <= 3; i++ {
		h.run(h.task(reportID, "demo-gpt-6-2-sol", uint64(9100+i), 1), end.AddDate(0, 0, -7*i), 5)
	}
	h.dataSince, _ = quota.Window(end, time.UTC, quota.Monthly)
	var spent int64
	for _, r := range h.rows {
		if !r.Time.Before(h.dataSince) && r.Time.Before(end) && demoPerson(r.User).team() == "data" && r.Microdollars != nil {
			spent += *r.Microdollars
		}
	}
	t := h.task(reportID, "demo-gpt-6-2-sol", 9100, 1)
	m := demoModelNamed(t.model)
	// The report job gathers sources before processing the files.
	search := h.row(t, end.Add(-8*time.Minute))
	vendor := demoSearch()
	search.RequestedModel, search.SlotRevision, search.Capability, search.Plugin = "", 0, access.WebSearch, vendor.ID
	search.Dims = pricing.Price(vendor, nil, "", pricing.Usage{"call": 1})
	amount := usd(search.Dims[0].Cost)
	search.Status, search.PriceSource, search.Currency, search.Microdollars, search.LatencyMS = "ok", "rate_card", "USD", &amount, 1200
	search.Attempts = []meter.Attempt{{ID: h.id()[:16], Plugin: vendor.ID, Status: "ok", Dims: search.Dims, LatencyMS: search.LatencyMS}}
	h.rows = append(h.rows, search)
	spent += amount
	// Seven independent source files. Round their sizes to thousands of
	// tokens and leave less than the price of a full output (8192 tokens).
	const files = 7
	h.dataLimit = max(usd(5), (spent/usd(1)+1)*usd(1))
	unit, _, _ := pricing.ComputeMicrodollars(h.rates[m.deployment()], pricing.Usage{"input_tokens": 1000, "output_tokens": 0})
	output, _, _ := pricing.ComputeMicrodollars(h.rates[m.deployment()], pricing.Usage{"input_tokens": 0, "output_tokens": 1500})
	if h.dataLimit-spent < usd(.25) {
		h.dataLimit += usd(1)
	}
	maxFile := int64(h.cards[m.deployment()].Context-demoMaxOutput) / 1000
	size := (h.dataLimit - spent - usd(.07) - files*(*output)) / *unit
	// A quiet first week can need an earlier batch to fit the model.
	if size > files*maxFile {
		earlier := h.task(reportID, t.model, 9105, 1)
		for i := 1; i <= 4; i++ {
			row := h.row(earlier, end.Add(-24*time.Hour-time.Duration(i)*time.Minute))
			h.answer(earlier, &row, m, pricing.Usage{"input_tokens": 200000, "output_tokens": 1500}, 18*time.Second)
			h.rows = append(h.rows, row)
			spent += *row.Microdollars
		}
		size = (h.dataLimit - spent - usd(.07) - files*(*output)) / *unit
	}
	for i := files; i > 0; i-- {
		part := size / int64(i)
		if i > 1 && part < maxFile {
			// The next file can be larger or smaller than the average.
			spread := min(part/3, maxFile-part, maxFile*int64(i)-size)
			part += int64(t.r.IntN(int(2*spread+1))) - spread
		}
		size -= part
		row := h.row(t, end.Add(-time.Duration(i)*time.Minute))
		h.answer(t, &row, m, pricing.Usage{"input_tokens": float64(part * 1000), "output_tokens": 1500}, 18*time.Second)
		spent += *row.Microdollars
		h.rows = append(h.rows, row)
	}
	row := h.row(t, end)
	row.Status, row.Error, row.PriceSource, row.CostPending = "denied", fmt.Sprintf("%s: group data %s shared budget pool exhausted", access.ErrBudget, quota.Monthly), "unknown", true
	return h.deny(row, quota.Limit{Layer: "group_pool", Source: "data", Period: quota.Monthly, Currency: "USD", Amount: h.dataLimit}, spent, 1000)
}

const demoTrialBody = `{"model":"demo-gpt-6-luna","messages":[{"role":"user","content":"Hello"}]}`

// examples adds the cases a visitor can follow from the guide.
func (h *demoHistory) examples() error {
	if err := h.reports(); err != nil {
		return err
	}
	// The policy replaces complete tokens. A secret split across text blocks
	// can survive replacement and is blocked by the final outbound check.
	t := h.task("bob", "tollarch/coding", 9200, 0.5)
	h.next(t, h.now.Add(-35*time.Minute))
	h.rows[len(h.rows)-1].Attempts[0].Warnings = []string{"guardrail:redact_restore:1:GITHUB_TOKEN=1"}
	r := h.row(t, h.now.Add(-32*time.Minute))
	r.Status, r.Error, r.PriceSource, r.Microdollars = "denied", "secret_detected:GITHUB_TOKEN", "no_egress", new(int64)
	h.rows = append(h.rows, r)

	// A trial and an administrator test use a browser session, without a key.
	for i, origin := range []string{meter.OriginTrial, meter.OriginTest} {
		t := h.task([]string{"bob", "alice"}[i], "demo-gpt-6-luna", 9300, 0.2)
		m := demoModelNamed(t.model)
		r := h.row(t, h.now.Truncate(24*time.Hour).AddDate(0, 0, -2-i).Add(6*time.Hour))
		r.Origin, r.KeyID, r.Key, r.Client, r.ClientVersion, r.SessionKeyHash, r.SessionSource = origin, "", "portal", "other", "", "", ""
		// The local chat simulator reports 120 prompt tokens, 64 cached.
		r.PrincipalKind, r.RunID, r.ClientIP = nil, nil, "127.0.0.1"
		h.answer(t, &r, m, pricing.Usage{"input_tokens": 56, "cache_read_tokens": 64, "output_tokens": 28}, 2*time.Second)
		a := &r.Attempts[0]
		a.Converted = false
		if origin == meter.OriginTest {
			a.Test = true
			a.Funding = nil // A route probe has no caller billing decision.
			a.Stream, a.FirstByteMS, a.ClientProtocol = nil, nil, ""
			r.BillingGroupID = nil // a test of a provider is booked to no billing group
			r.Capability, r.Tested = meter.ProbeCapability+m.deployment(), meter.TestedRoute
		} else {
			a.ClientProtocol = "openai-chat"
			*a.Stream = false
			r.Upload = &meter.Upload{Bytes: int64(len(demoTrialBody))}
		}
		h.rows = append(h.rows, r)
	}

	// The reserve account worked before its key was rejected. The other
	// account answered the same request. Alice then turned off the bad route.
	reserve := demoModels[slices.IndexFunc(demoModels, func(m demoModel) bool { return m.account == reserveAccount })]
	t = h.task("alex", reserve.public, 9400, 1)
	r = h.row(t, h.now.Truncate(24*time.Hour).AddDate(0, 0, -4).Add(6*time.Hour))
	h.answer(t, &r, reserve, pricing.Usage{"input_tokens": 10000, "output_tokens": 1000}, 8*time.Second)
	r.NativeCurrency, r.NativeCostMicros = r.Currency, *r.Microdollars
	usdCost, bps, err := quota.Settle(r.NativeCostMicros, r.Currency, demoExchangeRates)
	if err != nil {
		return err
	}
	for i, d := range r.Dims {
		rate := demoExchangeRates[d.Currency]
		r.Dims[i].Currency, r.Dims[i].UnitPrice, r.Dims[i].Cost = "USD", d.UnitPrice*rate, d.Cost*rate
	}
	r.Microdollars, r.Currency, r.FXRateBps = &usdCost, "USD", bps
	h.rows = append(h.rows, r)
	t = h.task("alex", reserve.public, 9401, 1)
	r = h.row(t, h.now.Add(-4*time.Hour))
	h.refuse(t, &r, reserve, 401, "key_invalid", "authentication_error")
	m := demoModelNamed(t.model)
	u, d := t.step(m)
	h.answer(t, &r, m, u, d)
	h.rows = append(h.rows, r)
	return nil
}
