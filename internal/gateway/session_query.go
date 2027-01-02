package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

const sessionIdle = 10 * time.Minute

type taskSummary struct {
	sessionTotals
	*taskActivity
	// Timeline actions follow the live view, including pending calls on old tasks.
	Active            *bool        `json:"active,omitempty"`
	CacheWarningSince int          `json:"cache_warning_since,omitempty"`
	Pause             *pauseStatus `json:"pause,omitempty"`
	ID                string       `json:"id"`
	Source            string       `json:"source"`
	User              string       `json:"user,omitempty"`
	PrincipalKind     string       `json:"principal_kind,omitempty"`
	hasModel          bool
	hasPausableStep   bool
	owner             string // ownerKind: who may see and pause it
	// ServiceAccount names the sender when it is a service account; administrators only.
	ServiceAccount *callerAccount `json:"service_account,omitempty"`
	KeyName        string         `json:"key_name,omitempty"`
	Client         string         `json:"client,omitempty"`
	Model          string         `json:"model"`
	StartedAt      time.Time      `json:"started_at"`
	LastAt         time.Time      `json:"last_at"`
}

type taskActivity struct {
	State       string `json:"state"`
	InFlight    int    `json:"in_flight"`
	CostPending bool   `json:"cost_pending"`
}

type taskStep struct {
	AttemptCount     *int          `json:"attempt_count,omitempty"`
	Rates            []sessionRate `json:"rates,omitempty"`
	InputTokens      *int64        `json:"input_tokens,omitempty"`
	CacheReadTokens  *int64        `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens *int64        `json:"cache_write_tokens,omitempty"`
	OutputTokens     *int64        `json:"output_tokens,omitempty"`
	sessionCharge
	RequestID string    `json:"request_id"`
	At        time.Time `json:"at"`
	Model     string    `json:"model"`
	Client    string    `json:"client,omitempty"`
	Status    string    `json:"status"`
	LatencyMS int64     `json:"latency_ms"`
}

type taskPage struct {
	dayRange
	offset, limit int
	inferred      bool
	previousFor   string
}

func sessionCapability(id string) bool {
	return id == access.WebSearch || strings.HasPrefix(id, "model:") && len(id) > len("model:")
}

// Keep the read filter in step with access.sessionStepSQL. Only models and
// search establish a pause target. Other steps require an exact marker and
// display a category rather than a private plugin ID.
func (g *Gateway) sessionStepLabel(ev meter.LedgerEvent, show bool, lang string) (string, bool) {
	if sessionCapability(ev.Capability) {
		return g.sessionModelLabel(ev, show, lang), true
	}
	if ev.SessionKeyHash == "" {
		return "", false
	}
	// An interrupted image upload has a receipt and a task marker, but
	// generation never started. Keep it in billing, like a model upload.
	if ev.Capability == "tool:image-generation" && ev.Status == "error" {
		row := meter.EventRow(ev)
		if !row.AttemptsUnknown && len(row.Attempts) == 0 && rowCause(row) == causeUpload {
			return "", false
		}
	}
	if name := sessionToolName(ev.Capability); name != nil {
		return localized(name, lang), true
	}
	return "", false
}

func sessionToolName(id string) map[string]string {
	switch {
	case id == "tool:image-generation":
		return map[string]string{"en": "Image generation", "zh-CN": "图片生成"}
	case strings.HasPrefix(id, "mcp:") && len(id) > len("mcp:"):
		return map[string]string{"en": "MCP tool", "zh-CN": "MCP 工具"}
	case strings.HasPrefix(id, "skill:") && len(id) > len("skill:"):
		return map[string]string{"en": "Skill read", "zh-CN": "读取技能"}
	}
	return nil
}

// History names the first model. The live view follows the latest model.
// A tool or skill can start a task but cannot replace its model.
func (s *taskSummary) observeTarget(capability, label string, live bool) {
	s.hasPausableStep = s.hasPausableStep || sessionCapability(capability)
	if strings.HasPrefix(capability, "model:") && (live || !s.hasModel) {
		s.Model, s.hasModel = label, true
	}
}

func (g *Gateway) sessionModelLabel(ev meter.LedgerEvent, show bool, lang string) string {
	if ev.Capability == access.WebSearch {
		return localized(map[string]string{"en": "Web search", "zh-CN": "联网搜索"}, lang)
	}
	stripManaged := func(s string) string {
		for strings.HasPrefix(s, "managed/") {
			s = strings.TrimPrefix(s, "managed/")
		}
		return s
	}
	if ev.SlotRevision > 0 && ev.RequestedModel != "" {
		return stripManaged(ev.RequestedModel)
	}
	label := stripManaged(strings.TrimPrefix(g.publicCapabilityID(ev.Capability, show), "model:"))
	if label == "" {
		label = stripManaged(ev.RequestedModel)
	}
	return label
}

func sessionKeyLabel(ev meter.LedgerEvent) string {
	name := strings.TrimSpace(ev.KeyName)
	if name == "" || name == ev.KeyID || name == "portal" || strings.HasPrefix(name, "cfg_") {
		return ""
	}
	return name
}

// parseTaskRange reads UTC days as the overview does, or two exact RFC 3339
// times, the second excluded, for days in the reader's own zone.
func parseTaskRange(q url.Values, now time.Time) (dayRange, bool) {
	if !strings.Contains(q.Get("from"), "T") && !strings.Contains(q.Get("to"), "T") {
		return parseDayRange(q, now)
	}
	from, to, err := parseQueryRange(q.Get("from"), q.Get("to"))
	if err != nil {
		return dayRange{}, false
	}
	return newExactRange(from, to)
}

func parseTaskPage(raw string, now time.Time) (taskPage, bool) {
	q, err := url.ParseQuery(raw)
	span, ok := parseTaskRange(q, now)
	if err != nil || !ok {
		return taskPage{}, false
	}
	page := taskPage{dayRange: span, limit: 50}
	for key, values := range q {
		if len(values) != 1 || values[0] == "" {
			return taskPage{}, false
		}
		switch key {
		case "limit", "offset":
			n, err := strconv.ParseUint(values[0], 10, 31)
			if err != nil {
				return taskPage{}, false
			}
			if key == "limit" {
				if n == 0 || n > 100 {
					return taskPage{}, false
				}
				page.limit = int(n)
			} else {
				page.offset = int(n)
			}
		case "infer":
			if values[0] != "1" && values[0] != "0" {
				return taskPage{}, false
			}
			page.inferred = values[0] == "1"
		case "previous_for":
			if !validTaskDigest(values[0]) {
				return taskPage{}, false
			}
			page.previousFor = values[0]
		case "from", "to":
		default:
			return taskPage{}, false
		}
	}
	return page, true
}

func validTaskDigest(hash string) bool {
	if len(hash) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

type taskScope struct{ Kind, User, Key, Client, Requested string }
type taskWindow struct {
	id   string
	last time.Time
}

// Fold unmarked traffic only when all three hints exist. A window starts
// at its first request in the selected UTC range, never at the newest.
func (k traceKey) windowID(windows map[taskScope]taskWindow, ev meter.LedgerEvent) string {
	if ev.KeyID == "" || recognizedClient(ev.Client) == "" || ev.RequestedModel == "" {
		return ""
	}
	scope := taskScope{ownerKind(ev.PrincipalKind), ev.UserID, ev.KeyID, ev.Client, ev.RequestedModel}
	w := windows[scope]
	if w.id == "" || ev.CreatedAt.Sub(w.last) >= 15*time.Minute {
		mac := hmac.New(sha256.New, k[:])
		mac.Write([]byte("portico/inferred-window/v1"))
		enc := json.NewEncoder(mac)
		_ = enc.Encode(scope)
		_ = enc.Encode(ev.RequestID)
		w.id = "i-" + hex.EncodeToString(mac.Sum(nil))
	}
	w.last = ev.CreatedAt
	windows[scope] = w
	return w.id
}

func (g *Gateway) visitSessionRows(ctx context.Context, f access.UsageFilter, hash string, infer bool, visit func(meter.LedgerEvent) error) error {
	if st := g.Access.TelemetryRepo(); st != nil && g.Ledger.HasStore() {
		return st.VisitSessionRows(ctx, f, hash, infer, func(ev access.LedgerEvent) error { return visit(meter.LedgerEvent(ev)) })
	}
	rows, err := g.Ledger.QueryHistory(ctx, meter.UsageFilter{UserID: f.UserID, From: f.From, To: f.To})
	if err != nil {
		return err
	}
	for i := len(rows) - 1; i >= 0; i-- {
		if err := visit(rows[i]); err != nil {
			return err
		}
	}
	return nil
}

// The prompt total includes both kinds of cache traffic. Do not pass a
// missing input off as a cache-only prompt, or join cache hits across retries.
func (s *taskStep) tokens(ev meter.LedgerEvent) {
	// Project prices only for the requested page, never for the whole list.
	if s.attemptCount > 0 || ev.Status == "denied" {
		s.AttemptCount = new(s.attemptCount)
	}
	for _, d := range s.evidence {
		switch d.Dim {
		case "input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens":
			if d.knownRate() {
				s.Rates = append(s.Rates, sessionRate{d.Dim, sessionCurrency(d.Currency), *d.UnitPrice})
			}
		}
	}
	const maxTokens = 1<<53 - 1
	usable := func(n *int64) bool { return n != nil && *n >= 0 && *n <= maxTokens }
	if usable(ev.CacheWriteTokens) {
		s.CacheWriteTokens = ev.CacheWriteTokens
	}
	if usable(ev.OutputTokens) {
		s.OutputTokens = ev.OutputTokens
	}
	// This also captures an explicit cache miss recorded by the adapter
	// without a billed cache dimension, even after retries with no usage.
	if s.sample.paired {
		input, read := s.sample.total, s.sample.read
		s.InputTokens, s.CacheReadTokens = &input, &read
		return
	}
	if !usable(ev.InputTokens) {
		return
	}
	total := *ev.InputTokens
	for _, n := range []*int64{ev.CacheReadTokens, ev.CacheWriteTokens} {
		if n != nil {
			if !usable(n) || *n > maxTokens-total {
				return
			}
			total += *n
		}
	}
	s.InputTokens = &total
}

func (g *Gateway) taskView(admin, live bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		now := g.router().nowTime().UTC()
		page, ok := parseTaskPage(r.URL.RawQuery, now)
		if !ok || live && (page.inferred || page.asked) {
			writeErr(w, errBadRequest)
			return
		}
		id := r.PathValue("id")
		if page.previousFor != "" && (live || id != "" || page.inferred) {
			writeErr(w, errBadRequest)
			return
		}
		hash := id
		if strings.HasPrefix(id, "i-") && page.inferred && validTaskDigest(id[2:]) {
			hash = ""
		}
		if hash != "" && !validTaskDigest(hash) {
			writeMemberKeyStoreError(w, access.ErrNotFound, "Session not found.")
			return
		}
		f := access.UsageFilter{From: page.From, To: page.To}
		if live {
			f = access.UsageFilter{ActiveSince: now.Add(-sessionIdle), To: now}
		}
		if !admin {
			p := principalFrom(r.Context())
			if p == nil || p.User == "" || p.Kind == access.PrincipalKindService {
				writeErr(w, access.ErrNotEntitled)
				return
			}
			f.UserID = p.User
		}
		show := admin || g.showProviders()
		windows := make(map[taskScope]taskWindow)
		groups := make(map[string]*taskSummary)
		steps := []taskStep{}
		active := false
		err := g.visitSessionRows(r.Context(), f, hash, page.inferred, func(ev meter.LedgerEvent) error {
			kind := ownerKind(ev.PrincipalKind)
			if ev.RequestID == "" || !admin && (ev.UserID != f.UserID || kind != "human") {
				return nil
			}
			label, ok := g.sessionStepLabel(ev, show, requestLocale(r.Context()))
			if !ok {
				return nil
			}
			if ev.CreatedAt.IsZero() {
				return errors.New("invalid task timestamp")
			}
			key, source := ev.SessionKeyHash, ev.SessionSource
			if key == "" && source == "" && page.inferred {
				key, source = g.traceKey.windowID(windows, ev), "inferred"
			} else if !validTaskDigest(key) || (source != "header" && source != "client_native") {
				return nil
			}
			if key == "" || id != "" && key != id {
				return nil
			}
			keyName := sessionKeyLabel(ev)
			client := recognizedClient(ev.Client)
			s := groups[key]
			if s == nil {
				s = &taskSummary{ID: key, Source: source, StartedAt: ev.CreatedAt, User: ev.UserID, PrincipalKind: usagePrincipalKind(ev.PrincipalKind, ev.UserID), owner: kind, KeyName: keyName, Client: client, Model: label}
				groups[key] = s
			} else if s.User != ev.UserID || s.owner != kind || s.Source != source {
				return errors.New("inconsistent task ownership")
			}
			s.observeTarget(ev.Capability, label, live)
			if keyName != "" && s.KeyName == "" {
				s.KeyName = keyName
			}
			if live {
				if s.taskActivity == nil {
					s.taskActivity = &taskActivity{State: "passive_observed"}
				}
				if ev.Status == "pending" {
					s.InFlight++
				}
				s.Client = client
				if keyName != "" {
					s.KeyName = keyName
				}
			}
			s.LastAt = ev.CreatedAt
			charge, err := s.addProjected(ev, label, admin)
			if err != nil {
				return err
			}
			if id != "" {
				active = active || ev.Status == "pending" || !ev.CreatedAt.Before(now.Add(-sessionIdle))
				// Keep the first turn of the current warning, including earlier pages.
				previous := s.CacheHealthReason
				s.finishHealth()
				if s.CacheHealthReason == "" {
					s.CacheWarningSince = 0
				} else if previous != s.CacheHealthReason {
					s.CacheWarningSince = s.Requests
				}
			}
			if id != "" && s.Requests > page.offset && len(steps) < page.limit {
				steps = append(steps, taskStep{sessionCharge: charge,
					RequestID: ev.RequestID, At: ev.CreatedAt, Model: label, Client: client, Status: eventStatus(ev.Status), LatencyMS: ev.LatencyMS})
				steps[len(steps)-1].tokens(ev)
			}
			return nil
		})
		if err != nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		// 实时列表并集纳入当前仍处于有效暂停期的会话，避免被暂停超 10 分钟后从监控与成员页消失。
		activePausedIDs := map[string]bool{}
		if live && id == "" {
			pausedList, err := g.activePausedSessions(r.Context(), admin, f.UserID, now)
			if err != nil {
				writeErr(w, errLedgerUnavailable)
				return
			}
			for _, p := range pausedList {
				activePausedIDs[p.Hash] = true
				if groups[p.Hash] != nil {
					continue
				}
				// 回溯补查该被暂停会话的历史记录以便展示完整模型与客户端信息。
				// An SQL user filter selects human rows. For the admin view,
				// select by the exact hash and check the owner below, including services.
				pf := access.UsageFilter{UserID: f.UserID}
				var ps *taskSummary
				err := g.visitSessionRows(r.Context(), pf, p.Hash, false, func(ev meter.LedgerEvent) error {
					kind := ownerKind(ev.PrincipalKind)
					if ev.RequestID == "" || ev.UserID != p.UserID || kind != ownerKind(&p.PrincipalKind) {
						return nil
					}
					if ev.SessionKeyHash != p.Hash || ev.SessionSource != p.Source {
						return nil
					}
					label, ok := g.sessionStepLabel(ev, show, requestLocale(r.Context()))
					if !ok {
						return nil
					}
					keyName := sessionKeyLabel(ev)
					client := recognizedClient(ev.Client)
					if ps == nil {
						ps = &taskSummary{
							ID: p.Hash, Source: p.Source, StartedAt: ev.CreatedAt,
							User: ev.UserID, PrincipalKind: usagePrincipalKind(ev.PrincipalKind, ev.UserID), owner: kind, KeyName: keyName, Client: client, Model: label,
							taskActivity: &taskActivity{State: "paused"},
						}
					} else if keyName != "" && ps.KeyName == "" {
						ps.KeyName = keyName
					}
					ps.observeTarget(ev.Capability, label, false)
					ps.LastAt = ev.CreatedAt
					if _, err := ps.addProjected(ev, label, admin); err != nil {
						return err
					}
					return nil
				})
				if err != nil {
					writeErr(w, errLedgerUnavailable)
					return
				}
				if ps == nil {
					// A pause stores a missing kind as a person, so here the ID decides too.
					kind := &p.PrincipalKind
					if *kind == "human" {
						kind = nil
					}
					ps = &taskSummary{
						ID: p.Hash, Source: p.Source, StartedAt: p.CreatedAt, LastAt: p.CreatedAt,
						User: p.UserID, PrincipalKind: usagePrincipalKind(kind, p.UserID), owner: ownerKind(&p.PrincipalKind), Model: "—",
						taskActivity: &taskActivity{State: "paused"},
					}
				}
				groups[p.Hash] = ps
			}
		}
		// Resolve both sides inside the same authorized ledger window. Filter
		// before counting or paging, and never use a display name as identity.
		anchor := groups[page.previousFor]
		if page.previousFor != "" && (anchor == nil || anchor.User == "") {
			writeMemberKeyStoreError(w, access.ErrNotFound, "Session not found.")
			return
		}
		items := make([]*taskSummary, 0, len(groups))
		for _, s := range groups {
			if anchor != nil && (s.User != anchor.User || s.owner != anchor.owner || !s.LastAt.Before(anchor.StartedAt)) {
				continue
			}
			if live {
				// Apply the same rule to the demo ledger, which has no SQL prefilter.
				if s.LastAt.Before(f.ActiveSince) && s.InFlight == 0 && !activePausedIDs[s.ID] {
					continue
				}
				s.CostPending = s.PendingCostRows != 0
			}
			items = append(items, s)
		}
		finish := func(rows ...*taskSummary) bool {
			if err := g.attachPauseStatus(r.Context(), rows...); err != nil {
				writeErr(w, errLedgerUnavailable)
				return false
			}
			accounts := g.callerAccounts(r.Context())
			for _, s := range rows {
				if !s.hasPausableStep && s.Pause != nil && s.Pause.Revision == 0 {
					s.Pause = nil
				}
				if admin {
					s.ServiceAccount = accounts(&s.PrincipalKind, s.User)
				} else {
					s.User, s.PrincipalKind = "", ""
				}
				s.finish()
			}
			return true
		}
		if id != "" {
			s := groups[id]
			if s == nil {
				writeMemberKeyStoreError(w, access.ErrNotFound, "Session not found.")
				return
			}
			s.Active = &active
			// Dates limit the displayed steps and charges. Pause applies to
			// the whole marker, even when only a recent skill is visible.
			if active && !s.hasPausableStep && !live && s.Source != "inferred" {
				scope := access.UsageFilter{UserID: f.UserID}
				err := g.visitSessionRows(r.Context(), scope, id, false, func(ev meter.LedgerEvent) error {
					if ev.SessionKeyHash == id && ev.SessionSource == s.Source && ev.RequestID != "" &&
						ev.UserID == s.User && ownerKind(ev.PrincipalKind) == s.owner && sessionCapability(ev.Capability) {
						s.hasPausableStep = true
					}
					return nil
				})
				if err != nil {
					writeErr(w, errLedgerUnavailable)
					return
				}
			}
			if !finish(s) {
				return
			}
			writeJSON(w, 200, map[string]any{"session": s, "steps": steps, "total": s.Requests})
			return
		}
		slices.SortFunc(items, func(a, b *taskSummary) int {
			if v := b.LastAt.Compare(a.LastAt); v != 0 {
				return v
			}
			return strings.Compare(a.ID, b.ID)
		})
		total := len(items)
		items = items[min(total, page.offset):]
		items = items[:min(page.limit, len(items))]
		if !finish(items...) {
			return
		}
		writeJSON(w, 200, map[string]any{"sessions": items, "total": total})
	}
}
