package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/quota"
)

const (
	quotaGateway  = "gateway"
	quotaGroup    = "group"
	quotaMember   = "member"
	quotaModel    = "model"
	quotaEveryone = "everyone" // the default for members, one document
)

var errQuotaTargetNotFound = errors.New("quota settings target not found")

type quotaSettings struct {
	Timezone      string             `json:"timezone"`
	ExchangeRates map[string]float64 `json:"exchange_rates"`
	// DisplayCurrency only decides how the console shows amounts. A write may omit it.
	DisplayCurrency string `json:"display_currency"`
}

// Persist the time-zone transition in the settings document without exposing it as input.
type storedQuotaSettings struct {
	quotaSettings
	Shift *quotaZoneShift `json:"zone_transition,omitempty"`
}

type quotaZoneShift struct {
	Previous  string                     `json:"previous_timezone"`
	ChangedAt time.Time                  `json:"changed_at"`
	Starts    map[quota.Period]time.Time `json:"carry_starts"`
}

func (s storedQuotaSettings) calendar() (quota.Calendar, error) {
	location, err := config.BudgetLocation(s.Timezone)
	calendar := quota.Calendar{Location: location}
	if err != nil || s.Shift == nil {
		return calendar, err
	}
	calendar.Previous, err = config.BudgetLocation(s.Shift.Previous)
	calendar.ChangedAt, calendar.CarryStarts = s.Shift.ChangedAt, s.Shift.Starts
	return calendar, err
}

func (s storedQuotaSettings) update(next quotaSettings, at time.Time) (storedQuotaSettings, error) {
	if next.Timezone != s.Timezone {
		calendar, err := s.calendar()
		if err != nil {
			return storedQuotaSettings{}, err
		}
		shift := &quotaZoneShift{Previous: s.Timezone, ChangedAt: at.UTC(), Starts: make(map[quota.Period]time.Time)}
		for _, period := range []quota.Period{quota.Daily, quota.Weekly, quota.Monthly} {
			shift.Starts[period], _ = calendar.Window(at, period)
		}
		s.Shift = shift
	}
	s.quotaSettings = next
	return s, nil
}

type quotaPolicy struct {
	limits   []quota.Limit
	calendar quota.Calendar
	rates    map[string]float64
}

func (g *Gateway) readQuotaSettings(ctx context.Context, qtx access.QuotaTx) (storedQuotaSettings, int64, error) {
	var settings storedQuotaSettings
	var revision int64
	if qtx != nil {
		var err error
		revision, err = qtx.ReadSetting(ctx, quotaGateway, quotaGateway, &settings)
		if err != nil {
			return settings, 0, err
		}
	}
	if revision == 0 {
		settings.quotaSettings = quotaSettings{Timezone: g.Cfg.Timezone, ExchangeRates: g.Cfg.ExchangeRates}
		if settings.Timezone == "" {
			settings.Timezone = "UTC"
		}
		if settings.ExchangeRates == nil {
			settings.ExchangeRates = map[string]float64{}
		}
	}
	if settings.DisplayCurrency == "" {
		settings.DisplayCurrency = "USD"
	}
	return settings, revision, nil
}

// readQuotaLimits reads the limits that enforcement uses. While spending is paused that is an amount of zero.
func (g *Gateway) readQuotaLimits(ctx context.Context, qtx access.QuotaTx, kind, target string) ([]quota.Limit, int64, error) {
	doc, revision, err := g.readLimitsDoc(ctx, qtx, kind, target)
	return doc.enforced, revision, err
}

// effectiveQuota 通过只读快照读取成员展示用的生效配额策略，避免阻塞于写锁。
func (g *Gateway) effectiveQuota(ctx context.Context, p *access.Principal) (quotaPolicy, error) {
	var result quotaPolicy
	err := g.withQuotaPolicyRead(ctx, p, func(_ access.QuotaTx, policy quotaPolicy) error {
		result = policy
		return nil
	})
	return result, err
}

func (g *Gateway) quotaRepo() access.QuotaCoordinator {
	if g == nil || g.Access == nil {
		return nil
	}
	return g.Access.QuotaRepo()
}

// withQuotaPolicy 在写事务内读取生效配额策略，用于预留与执行路径（INV-01 / INV-15）。
func (g *Gateway) withQuotaPolicy(ctx context.Context, p *access.Principal, use func(access.QuotaTx, quotaPolicy) error) error {
	return g.runQuotaPolicy(ctx, p, access.QuotaCoordinator.WithQuotaTx, use)
}

// withReservationPolicy is withQuotaPolicy for the reservation of one attempt of p.
// On PostgreSQL it runs beside those of members who share no amount with p, so use
// must work with the context that it gets and cannot change settings.
func (g *Gateway) withReservationPolicy(ctx context.Context, p *access.Principal, use func(context.Context, access.QuotaTx, quotaPolicy) error) error {
	return g.withReservationPolicyForModel(ctx, p, "", use)
}

// withReservationPolicyForModel also prefetches the model quota exemption row
// in the same quota_settings batch read as the caller's limit layers.
func (g *Gateway) withReservationPolicyForModel(ctx context.Context, p *access.Principal, modelID string, use func(context.Context, access.QuotaTx, quotaPolicy) error) error {
	inside := ctx
	var extra []access.QuotaSettingKey
	if modelID != "" {
		extra = []access.QuotaSettingKey{{Kind: quotaModel, Target: modelID}}
	}
	return g.runQuotaPolicyWithKeys(ctx, p, extra, func(store access.QuotaCoordinator, ctx context.Context, fn func(access.QuotaTx) error) error {
		return store.WithReservationTx(ctx, p, func(ctx context.Context, tx access.QuotaTx) error {
			inside = ctx
			return fn(tx)
		})
	}, func(tx access.QuotaTx, policy quotaPolicy) error { return use(inside, tx, policy) })
}

// withOptionalReservationPolicyForModel is like withReservationPolicyForModel
// except PostgreSQL member locks are acquired lazily via QuotaTx.LockMembers
// only when limits, key sub-budgets, shared pools, or hold/exemption updates apply.
func (g *Gateway) withOptionalReservationPolicyForModel(ctx context.Context, p *access.Principal, modelID string, use func(context.Context, access.QuotaTx, quotaPolicy) error) error {
	inside := ctx
	var extra []access.QuotaSettingKey
	if modelID != "" {
		extra = []access.QuotaSettingKey{{Kind: quotaModel, Target: modelID}}
	}
	return g.runQuotaPolicyWithKeys(ctx, p, extra, func(store access.QuotaCoordinator, ctx context.Context, fn func(access.QuotaTx) error) error {
		return store.WithOptionalReservationTx(ctx, p, func(ctx context.Context, tx access.QuotaTx) error {
			inside = ctx
			return fn(tx)
		})
	}, func(tx access.QuotaTx, policy quotaPolicy) error { return use(inside, tx, policy) })
}

// withQuotaPolicyRead 在只读快照事务内读取生效配额策略，用于展示与只读检查路径。
func (g *Gateway) withQuotaPolicyRead(ctx context.Context, p *access.Principal, use func(access.QuotaTx, quotaPolicy) error) error {
	return g.runQuotaPolicy(ctx, p, access.QuotaCoordinator.WithQuotaRead, use)
}

func (g *Gateway) runQuotaPolicy(ctx context.Context, p *access.Principal, run func(access.QuotaCoordinator, context.Context, func(access.QuotaTx) error) error, use func(access.QuotaTx, quotaPolicy) error) error {
	return g.runQuotaPolicyWithKeys(ctx, p, nil, run, use)
}

func (g *Gateway) runQuotaPolicyWithKeys(ctx context.Context, p *access.Principal, extra []access.QuotaSettingKey, run func(access.QuotaCoordinator, context.Context, func(access.QuotaTx) error) error, use func(access.QuotaTx, quotaPolicy) error) error {
	read := func(qtx access.QuotaTx) error {
		if qtx != nil {
			var err error
			if qtx, err = withPrefetchedQuotaSettings(ctx, qtx, quotaLayerKeys(p, extra...)); err != nil {
				return errLedgerUnavailable
			}
		}
		policy, err := g.effectiveQuotaTx(ctx, qtx, p)
		if err != nil {
			return errLedgerUnavailable
		}
		return use(qtx, policy)
	}
	if store := g.quotaRepo(); store != nil {
		var policyErr error
		var ran bool
		if err := run(store, ctx, func(qtx access.QuotaTx) error {
			ran = true
			policyErr = read(qtx)
			return policyErr
		}); err != nil {
			if !ran || policyErr == nil || !sameError(err, policyErr) {
				return errLedgerUnavailable
			}
			return policyErr
		}
		return nil
	}
	return read(nil)
}

func sameError(a, b error) bool {
	if a == nil || b == nil {
		return a == b
	}
	ta := reflect.TypeOf(a)
	return ta == reflect.TypeOf(b) && ta.Comparable() && a == b
}

func quotaLayerKeys(p *access.Principal, extra ...access.QuotaSettingKey) []access.QuotaSettingKey {
	keys := make([]access.QuotaSettingKey, 0, 3+len(extra))
	keys = append(keys, access.QuotaSettingKey{Kind: quotaGateway, Target: quotaGateway})
	if p != nil {
		keys = append(keys, access.QuotaSettingKey{Kind: quotaMember, Target: p.User})
		for _, group := range p.Groups {
			keys = append(keys,
				access.QuotaSettingKey{Kind: quotaGroup, Target: group},
				access.QuotaSettingKey{Kind: quotaFromConfig, Target: group},
			)
		}
		if p.Kind != access.PrincipalKindService {
			keys = append(keys, access.QuotaSettingKey{Kind: quotaEveryone, Target: quotaEveryone})
		}
	}
	keys = append(keys, extra...)
	return keys
}

// prefetchedQuotaTx serves prefetched quota_settings rows from memory within
// one transaction while delegating un-prefetched keys to the underlying tx.
// Any WriteSetting or MarkSetting call clears the cache defensively.
type prefetchedQuotaTx struct {
	access.QuotaTx
	loaded map[access.QuotaSettingKey]bool
	rows   map[access.QuotaSettingKey]access.QuotaSettingRow
}

func withPrefetchedQuotaSettings(ctx context.Context, tx access.QuotaTx, keys []access.QuotaSettingKey) (access.QuotaTx, error) {
	if tx == nil {
		return nil, nil
	}
	if _, ok := tx.(savedSettings); ok {
		return tx, nil
	}
	rows, err := tx.ReadSettings(ctx, keys)
	if err != nil {
		return nil, err
	}
	loaded := make(map[access.QuotaSettingKey]bool, len(keys))
	for _, k := range keys {
		if k.Kind == "_watermark" {
			continue
		}
		loaded[k] = true
	}
	return &prefetchedQuotaTx{QuotaTx: tx, loaded: loaded, rows: rows}, nil
}

func (s *prefetchedQuotaTx) ReadSetting(ctx context.Context, kind, target string, value any) (int64, error) {
	if kind == "_watermark" {
		return 0, nil
	}
	key := access.QuotaSettingKey{Kind: kind, Target: target}
	if !s.loaded[key] {
		return s.QuotaTx.ReadSetting(ctx, kind, target, value)
	}
	row, ok := s.rows[key]
	if !ok {
		return 0, nil
	}
	return row.Revision, json.Unmarshal([]byte(row.Raw), value)
}

func (s *prefetchedQuotaTx) ReadSettings(ctx context.Context, keys []access.QuotaSettingKey) (map[access.QuotaSettingKey]access.QuotaSettingRow, error) {
	for _, k := range keys {
		if k.Kind == "_watermark" {
			continue
		}
		if !s.loaded[k] {
			return s.QuotaTx.ReadSettings(ctx, keys)
		}
	}
	out := make(map[access.QuotaSettingKey]access.QuotaSettingRow, len(keys))
	for _, k := range keys {
		if k.Kind == "_watermark" {
			continue
		}
		if row, ok := s.rows[k]; ok {
			out[k] = row
		}
	}
	return out, nil
}

func (s *prefetchedQuotaTx) WriteSetting(ctx context.Context, expected int64, value any, event access.AuditEvent) (int64, error) {
	s.loaded = nil
	s.rows = nil
	return s.QuotaTx.WriteSetting(ctx, expected, value, event)
}

func (s *prefetchedQuotaTx) MarkSetting(ctx context.Context, mark, target string, revision int64) error {
	s.loaded = nil
	s.rows = nil
	return s.QuotaTx.MarkSetting(ctx, mark, target, revision)
}

func (g *Gateway) effectiveQuotaTx(ctx context.Context, tx access.QuotaTx, p *access.Principal) (quotaPolicy, error) {
	layers, err := g.readQuotaLayers(ctx, tx, p)
	if err != nil {
		return quotaPolicy{}, err
	}
	return layers.policy()
}

// quotaLayers are the stored limits that can apply to one caller, before their
// order decides, and the settings with the rates that compare them.
type quotaLayers struct {
	groups, person, everyone []quota.Limit
	settings                 storedQuotaSettings
}

func (l quotaLayers) effective() []quota.Limit {
	return quota.Effective(l.settings.ExchangeRates, l.groups, l.person, l.everyone...)
}

func (l quotaLayers) policy() (quotaPolicy, error) {
	calendar, err := l.settings.calendar()
	return quotaPolicy{limits: l.effective(), calendar: calendar, rates: l.settings.ExchangeRates}, err
}

// readPersonalLayer reads the level that comes before every other one.
func (g *Gateway) readPersonalLayer(ctx context.Context, tx access.QuotaTx, p *access.Principal) (layers quotaLayers, err error) {
	if layers.settings, _, err = g.readQuotaSettings(ctx, tx); err != nil {
		return layers, err
	}
	layers.person, _, err = g.readQuotaLimits(ctx, tx, quotaMember, p.User)
	return layers, err
}

// readQuotaLayers reads every level. When one cannot be read there is no policy,
// so the request is refused.
func (g *Gateway) readQuotaLayers(ctx context.Context, tx access.QuotaTx, p *access.Principal) (quotaLayers, error) {
	if tx != nil {
		if _, isSaved := tx.(savedSettings); !isSaved {
			if _, isPrefetched := tx.(*prefetchedQuotaTx); !isPrefetched {
				var err error
				if tx, err = withPrefetchedQuotaSettings(ctx, tx, quotaLayerKeys(p)); err != nil {
					return quotaLayers{}, err
				}
			}
		}
	}
	layers, err := g.readPersonalLayer(ctx, tx, p)
	if err != nil {
		return layers, err
	}
	for _, group := range p.Groups {
		limits, _, err := g.readQuotaLimits(ctx, tx, quotaGroup, group)
		if err != nil {
			return layers, err
		}
		for _, limit := range limits {
			limit.Source = group
			layers.groups = append(layers.groups, limit)
		}
	}
	// The default for everyone never covers service accounts.
	if p.Kind != access.PrincipalKindService {
		layers.everyone, _, err = g.readQuotaLimits(ctx, tx, quotaEveryone, quotaEveryone)
	}
	return layers, err
}

type limitInput struct {
	Currency  string       `json:"currency"`
	Period    quota.Period `json:"period"`
	Amount    *int64       `json:"amount"`
	Unlimited bool         `json:"unlimited"`
}

func readModelQuotaExemption(ctx context.Context, qtx access.QuotaTx, id string) (bool, int64, error) {
	if qtx == nil {
		return false, 0, nil
	}
	var exempt *bool
	revision, err := qtx.ReadSetting(ctx, quotaModel, id, &exempt)
	if err != nil || (revision != 0 && exempt == nil) {
		return false, 0, errLedgerUnavailable
	}
	return exempt != nil && *exempt, revision, nil
}

const maxQuotaAmount = 1<<53 - 1

func parseQuotaLimits(in []limitInput) ([]quota.Limit, error) {
	limits := make([]quota.Limit, 0, len(in))
	seen := map[quota.Period]map[string]bool{quota.Daily: {}, quota.Weekly: {}, quota.Monthly: {}}
	free := map[quota.Period]bool{}
	for _, item := range in {
		currencies := seen[item.Period]
		if item.Unlimited {
			if currencies == nil || free[item.Period] || item.Currency != "" || (item.Amount != nil && *item.Amount != 0) {
				return nil, errBadRequest
			}
			free[item.Period] = true
			limits = append(limits, quota.Limit{Period: item.Period, Unlimited: true})
			continue
		}
		if currencies == nil || currencies[item.Currency] || len(item.Currency) != 3 ||
			strings.Trim(item.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" || item.Amount == nil || *item.Amount < 0 || *item.Amount > maxQuotaAmount {
			return nil, errBadRequest
		}
		currencies[item.Currency] = true
		limits = append(limits, quota.Limit{Currency: item.Currency, Period: item.Period, Amount: *item.Amount})
	}
	for period := range free {
		if len(seen[period]) != 0 {
			return nil, errBadRequest // a period is either free or limited
		}
	}
	return limits, nil
}

func checkLimitRates(limits []quota.Limit, rates map[string]float64) error {
	for _, limit := range limits {
		if !limit.Unlimited && limit.Currency != "USD" && rates[limit.Currency] <= 0 {
			return badRequestError{hint: "Add a fixed exchange rate for each non-USD limit currency, then try again.", param: "currency"}
		}
	}
	return nil
}

func quotaTargetExists(ctx context.Context, tx access.QuotaTx, kind, target string) error {
	ok, err := true, error(nil)
	switch kind {
	case quotaGroup:
		ok, err = tx.IsKnownGroup(ctx, target)
	case quotaMember:
		ok, err = tx.QuotaMemberExists(ctx, target)
	}
	if err == nil && !ok {
		err = errQuotaTargetNotFound
	}
	return err
}

// writeQuotaErr answers with an error the caller can act on, or with an unavailable store.
func writeQuotaErr(w http.ResponseWriter, err error) {
	if !errors.Is(err, access.ErrQuotaSettingsConflict) && !errors.Is(err, errQuotaTargetNotFound) && !errors.Is(err, errBadRequest) {
		err = errLedgerUnavailable
	}
	writeErr(w, err)
}

func readQuotaWrite(body io.Reader, kind string) (value any, fields []string, revision int64, err error) {
	if kind == quotaModel {
		var in struct {
			Revision *int64 `json:"revision"`
			Exempt   *bool  `json:"quota_exempt"`
		}
		if decodeChannelJSON(body, &in) != nil || in.Revision == nil || *in.Revision < 0 || in.Exempt == nil {
			return nil, nil, 0, errBadRequest
		}
		return *in.Exempt, []string{"quota_exempt"}, *in.Revision, nil
	}
	if kind == quotaGateway {
		var in struct {
			Revision *int64        `json:"revision"`
			Settings quotaSettings `json:"settings"`
		}
		if decodeChannelJSON(body, &in) != nil || in.Revision == nil || *in.Revision < 0 ||
			in.Settings.Timezone == "" || in.Settings.ExchangeRates == nil {
			return nil, nil, 0, errBadRequest
		}
		if _, err := config.BudgetLocation(in.Settings.Timezone); err != nil || config.ValidateExchangeRates(in.Settings.ExchangeRates) != nil {
			return nil, nil, 0, errBadRequest
		}
		return in.Settings, []string{"timezone", "exchange_rates"}, *in.Revision, nil
	}
	var in struct {
		Revision *int64       `json:"revision"`
		Limits   []limitInput `json:"limits"`
	}
	if decodeChannelJSON(body, &in) != nil || in.Revision == nil || *in.Revision < 0 || in.Limits == nil {
		return nil, nil, 0, errBadRequest
	}
	limits, err := parseQuotaLimits(in.Limits)
	if err == nil && kind != quotaMember && slices.ContainsFunc(limits, func(l quota.Limit) bool { return l.Unlimited }) {
		err = errBadRequest // only a person can be set free of the defaults
	}
	return limits, []string{"limits"}, *in.Revision, err
}

func (g *Gateway) quotaModelExists(id string) bool {
	if public, managed := strings.CutPrefix(id, "managed/"); managed {
		for _, route := range g.channels.snapshot() {
			if route.PublicModel == public {
				return true
			}
		}
		return false
	}
	for _, m := range g.Plugins() {
		if m.Kind == manifest.KindModel && slices.Contains(g.modelIDs(m), id) {
			return true
		}
	}
	return false
}

func (g *Gateway) quotaAdmin(kind string) http.HandlerFunc {
	return g.limitsAdmin(g.handleQuotaSettings(kind))
}

// limitsAdmin admits only administrator sessions; any key header is refused in every profile.
func (g *Gateway) limitsAdmin(next http.HandlerFunc) http.HandlerFunc {
	check := g.channelAdmin(next)
	return func(w http.ResponseWriter, r *http.Request) {
		g.auditActor(w, r)
		if hasKeyHeader(r) {
			writeErr(w, access.ErrNotEntitled)
			return
		}
		check(w, r)
	}
}

func (g *Gateway) handleQuotaSettings(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx, target := r.Context(), r.PathValue("target")
		if kind == quotaGateway || kind == quotaEveryone {
			target = kind
		}
		if kind == quotaModel && !g.quotaModelExists(target) {
			writeErr(w, errQuotaTargetNotFound)
			return
		}
		store := g.quotaRepo()
		if store == nil {
			writeErr(w, errLedgerUnavailable)
			return
		}
		var readback any
		var revision int64
		var input any
		var expected int64
		var event access.AuditEvent
		if r.Method == http.MethodPut {
			var fields []string
			var err error
			input, fields, expected, err = readQuotaWrite(http.MaxBytesReader(w, r.Body, 32<<10), kind)
			if err != nil {
				writeErr(w, err)
				return
			}
			actor := g.auditActor(w, r)
			event = access.AuditEvent{Action: "quota.settings.update", TargetKind: kind, TargetID: target,
				Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID, ChangedFields: fields}
		}
		// GET 展示查询走只读快照，PUT 变更严格保留在写事务中以维护修订 CAS 与审计（INV-15）。
		runQuota := store.WithQuotaRead
		if r.Method == http.MethodPut {
			runQuota = store.WithQuotaTx
		}
		err := runQuota(ctx, func(tx access.QuotaTx) error {
			err := quotaTargetExists(ctx, tx, kind, target)
			if err != nil {
				return err
			}
			if kind == quotaModel {
				if exempt, ok := input.(bool); ok {
					readback = exempt
					event.Summary = "quota_exempt=" + strconv.FormatBool(exempt)
					event.Changes = []access.AuditChange{{Field: "quota_exempt", To: strconv.FormatBool(exempt)}}
					revision, err = tx.WriteSetting(ctx, expected, exempt, event)
				} else {
					readback, revision, err = readModelQuotaExemption(ctx, tx, target)
				}
				return err
			}
			if kind == quotaGateway || input != nil {
				var settings storedQuotaSettings
				settings, revision, err = g.readQuotaSettings(ctx, tx)
				if err != nil {
					return err
				}
				readback = settings.quotaSettings
				if input == nil {
					return nil
				}
				readback = input
				switch value := input.(type) {
				case quotaSettings:
					if value.DisplayCurrency == "" {
						value.DisplayCurrency = settings.DisplayCurrency
					}
					if value.DisplayCurrency != "USD" && value.ExchangeRates[value.DisplayCurrency] <= 0 {
						return badRequestHint("Add a fixed exchange rate for the display currency, then try again.")
					}
					readback = value
					if value.DisplayCurrency != settings.DisplayCurrency {
						event.ChangedFields = append(event.ChangedFields, "display_currency")
					}
					var changes access.AuditChanges
					changes.Add("", "timezone", settings.Timezone, value.Timezone)
					changes.Add("", "exchange_rates", auditRates(settings.ExchangeRates), auditRates(value.ExchangeRates))
					changes.Add("", "display_currency", settings.DisplayCurrency, value.DisplayCurrency)
					event.Changes = changes.List
					updated, err := settings.update(value, g.router().nowTime())
					if err != nil {
						return err
					}
					input = updated
				case []quota.Limit:
					saved, current, err := g.readLimitsDoc(ctx, tx, kind, target)
					if err != nil {
						return err
					}
					if current != expected {
						return access.ErrQuotaSettingsConflict // before any answer about the limits themselves
					}
					next, err := saved.save(kind, value, settings.ExchangeRates)
					if err != nil {
						return err
					}
					before := saved.limits
					if before == nil {
						before = saved.enforced // an old pause: the record shows the zero that was stored
					}
					event.Changes = auditLimits(before, value)
					input, readback = next.encode(), next
				}
				revision, err = tx.WriteSetting(ctx, expected, input, event)
			} else {
				readback, revision, err = g.readLimitsDoc(ctx, tx, kind, target)
			}
			return err
		})
		if err != nil {
			writeQuotaErr(w, err)
			return
		}
		field := "limits"
		if doc, ok := readback.(limitsDoc); ok {
			if kind != quotaEveryone {
				writeJSON(w, http.StatusOK, limitsAnswer(revision, doc))
				return
			}
			readback = doc.limits
		}
		if kind == quotaGateway {
			field = "settings"
		} else if kind == quotaModel {
			field = "quota_exempt"
		}
		writeJSON(w, http.StatusOK, map[string]any{"revision": revision, field: readback})
	}
}

// handleQuotaHolds lists a member's live holds or releases one of them.
func (g *Gateway) handleQuotaHolds(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ctx, user, requestID := r.Context(), r.PathValue("target"), r.PathValue("request")
	store := g.quotaRepo()
	if store == nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	var event access.AuditEvent
	if r.Method == http.MethodDelete {
		actor := g.auditActor(w, r)
		event = access.AuditEvent{Action: "quota.hold.release", TargetKind: quotaMember, TargetID: user,
			Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID, ChangedFields: []string{"holds"}}
	}
	now := g.router().nowTime()
	var holds []quota.ListedHold
	var released quota.Hold
	// GET 仅列举当前冻结记录走只读快照，DELETE 释放冻结走写事务。
	runQuota := store.WithQuotaRead
	if r.Method == http.MethodDelete {
		runQuota = store.WithQuotaTx
	}
	err := runQuota(ctx, func(tx access.QuotaTx) error {
		err := quotaTargetExists(ctx, tx, quotaMember, user)
		if err != nil {
			return err
		}
		if r.Method != http.MethodDelete {
			holds, err = quota.ListHoldsInTx(ctx, tx, user, now)
			return err
		}
		released, err = quota.ReleaseHoldInTx(ctx, tx, user, requestID, now)
		if errors.Is(err, quota.ErrHoldNotFound) {
			return errQuotaTargetNotFound
		}
		if err != nil {
			return err
		}
		event.Summary = "request_id=" + released.RequestID
		_, err = tx.InsertAuditEvent(ctx, event)
		return err
	})
	if err != nil {
		writeQuotaErr(w, err)
		return
	}
	if r.Method == http.MethodDelete {
		writeJSON(w, http.StatusOK, map[string]any{"released": released})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"holds": holds})
}
