package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// Keep the recorded reason stable for both a spent limit and a request that
// exceeds the whole limit. The detail stays available through errors.As.
func limitRefusal(limit quota.Limit, detail *BudgetDetail) error {
	switch limit.Layer {
	case "key":
		return fmt.Errorf("%w: scoped key sub-budget exhausted", detail)
	case "group_pool":
		if limit.Source != "" {
			return fmt.Errorf("%w: group %s %s shared budget pool exhausted", detail, limit.Source, limit.Period)
		}
		return fmt.Errorf("%w: %s shared budget pool exhausted", detail, limit.Period)
	}
	return detail
}

// checkScopedKeyAndSharedPoolsTx enforces optional per-key sub_budget_micros and enabled
// GroupSharedPool ceilings inside the active reservation SQL transaction tx.
// It returns needHold=true whenever either a key sub-budget or an enabled shared pool applies.
func (g *Gateway) checkScopedKeyAndSharedPoolsTx(
	ctx context.Context,
	tx access.QuotaTx,
	call *Call,
	currency string,
	bound func() (int64, error),
	policy quotaPolicy,
) (needHold bool, err error) {
	if call == nil || call.Principal == nil {
		return false, nil
	}
	p := call.Principal
	amounts, err := readSpendAmountsTx(ctx, tx, p)
	if err != nil || !amounts.any() {
		return false, err
	}
	if tx == nil || !g.Ledger.HasStore() {
		return false, errLedgerUnavailable
	}

	amount, err := bound()
	if err != nil {
		return false, err
	}

	// Availability checks do not size a request.
	needed := func(n int64) *int64 {
		if call.RequestID == "" {
			return nil
		}
		return &n
	}

	if amounts.key {
		keyCur := amounts.keyCurrency
		keyAmount, err := quota.Convert(amount, currency, keyCur, policy.rates)
		if err != nil {
			return false, err
		}
		spentKey, heldKey, err := sumKeySpendAndHolds(ctx, tx, p.KeyID, p.User, call.RequestID, g.router().nowTime(), keyCur, policy.rates)
		if err != nil {
			return false, err
		}
		room := max(int64(0), max(int64(0), *p.KeySubBudgetMicros-spentKey)-heldKey)
		if room == 0 || keyAmount > room {
			limit := quota.Limit{Layer: "key", Source: p.KeyID, Period: "total", Currency: keyCur, Amount: amounts.keyAmount}
			detail := limit.Refusal(p.User, new(spentKey), new(heldKey), needed(keyAmount), time.Time{})
			detail.Refusal.OwnerName = p.KeyName
			return false, limitRefusal(limit, detail)
		}
	}

	if err := checkSharedAccounts(ctx, tx, amounts.pools, policy.calendar, call.Started, g.router().nowTime()); err != nil {
		return false, err
	}
	for _, pool := range amounts.pools {
		poolCur := pool.Currency()
		poolAmount, err := quota.Convert(amount, currency, poolCur, policy.rates)
		if err != nil {
			return false, err
		}
		members, err := tx.ResolveGroupMemberIDs(ctx, pool.GroupID, p.User)
		if err != nil {
			return false, errLedgerUnavailable
		}
		for _, spec := range []struct {
			period    quota.Period
			capMicros int64
		}{
			{quota.Daily, pool.SharedPoolDailyMicros},
			{quota.Weekly, pool.SharedPoolWeeklyMicros},
			{quota.Monthly, pool.SharedPoolMonthlyMicros},
		} {
			if spec.capMicros <= 0 {
				continue
			}
			start, end := policy.calendar.Window(call.Started, spec.period)
			spentPool, heldPool, err := sumMembersWindowSpendAndHolds(ctx, tx, members, call.RequestID, start, end, g.router().nowTime(), poolCur, policy.rates)
			if err != nil {
				return false, err
			}
			room := max(int64(0), max(int64(0), spec.capMicros-spentPool)-heldPool)
			if room == 0 || poolAmount > room {
				limit := quota.Limit{Layer: "group_pool", Source: pool.GroupID, Period: spec.period, Currency: poolCur, Amount: spec.capMicros}
				detail := limit.Refusal(p.User, new(spentPool), new(heldPool), needed(poolAmount), end)
				detail.Refusal.OwnerName = pool.Name
				return false, limitRefusal(limit, detail)
			}
		}
	}

	return true, nil
}

func sumKeySpendAndHolds(
	ctx context.Context,
	qtx access.QuotaTx,
	keyID, userID, requestID string,
	at time.Time,
	targetCurrency string,
	rates map[string]float64,
) (spent, held int64, err error) {
	s, h, err := quota.SumKeySpendAndHoldsInTx(ctx, qtx, keyID, userID, requestID, at, targetCurrency, rates)
	if err != nil && !errors.Is(err, quota.ErrMissingExchangeRate) {
		return 0, 0, errLedgerUnavailable
	}
	return s, h, err
}

// checkSharedAccounts logs which account makes the shared limits unknown. The
// answer says only that the ledger is unavailable.
func checkSharedAccounts(ctx context.Context, tx access.QuotaTx, pools []access.GroupSharedPool, cal quota.Calendar, started, now time.Time) error {
	if err := quota.CheckSharedAccounts(ctx, tx, pools, cal, started, now); err != nil {
		slog.Error("could not add up a shared limit", "error", err)
		return errLedgerUnavailable
	}
	return nil
}

func sumMembersWindowSpendAndHolds(
	ctx context.Context,
	qtx access.QuotaTx,
	members []string,
	requestID string,
	start, end, at time.Time,
	targetCurrency string,
	rates map[string]float64,
) (spent, held int64, err error) {
	s, h, err := quota.SumMembersWindowSpendAndHoldsInTx(ctx, qtx, members, requestID, start, end, at, targetCurrency, rates)
	if err != nil && !errors.Is(err, quota.ErrMissingExchangeRate) {
		slog.Error("could not add up a shared limit", "error", err)
		return 0, 0, errLedgerUnavailable
	}
	return s, h, err
}

// adminBudgetPoolView 在组共享预算池配置基础上附带服务端按日/周/月窗口统计的实时消费与预留额。
type adminBudgetPoolView struct {
	access.GroupSharedPool
	SpentDailyMicros       *int64 `json:"spent_daily_micros,omitempty"`
	HeldDailyMicros        *int64 `json:"held_daily_micros,omitempty"`
	AvailableDailyMicros   *int64 `json:"available_daily_micros,omitempty"`
	SpentWeeklyMicros      *int64 `json:"spent_weekly_micros,omitempty"`
	HeldWeeklyMicros       *int64 `json:"held_weekly_micros,omitempty"`
	AvailableWeeklyMicros  *int64 `json:"available_weekly_micros,omitempty"`
	SpentMonthlyMicros     *int64 `json:"spent_monthly_micros,omitempty"`
	HeldMonthlyMicros      *int64 `json:"held_monthly_micros,omitempty"`
	AvailableMonthlyMicros *int64 `json:"available_monthly_micros,omitempty"`
	// The verdicts of judgeLimit, for the amounts that are set.
	DailyState   string `json:"daily_state,omitempty"`
	WeeklyState  string `json:"weekly_state,omitempty"`
	MonthlyState string `json:"monthly_state,omitempty"`
}

// enrichAdminBudgetPools 统一在单次事务中按日/周/月窗口计算共享预算池消费与预留，落实 INV-14。
func (g *Gateway) enrichAdminBudgetPools(ctx context.Context, pools []access.GroupSharedPool, now time.Time) ([]adminBudgetPoolView, error) {
	out := make([]adminBudgetPoolView, len(pools))
	for i, p := range pools {
		out[i] = adminBudgetPoolView{GroupSharedPool: p}
	}
	st := g.quotaRepo()
	if st == nil || g.Ledger == nil || !g.Ledger.HasStore() || len(pools) == 0 {
		return out, nil
	}
	err := st.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		settings, _, err := g.readQuotaSettings(ctx, tx)
		if err != nil {
			return err
		}
		cal, err := settings.calendar()
		if err != nil {
			return err
		}
		if err := checkSharedAccounts(ctx, tx, pools, cal, now, now); err != nil {
			return err
		}
		for i, pool := range pools {
			if !pool.SharedPoolEnabled {
				continue
			}
			members, err := tx.ResolveGroupMemberIDs(ctx, pool.GroupID, "")
			if err != nil {
				return err
			}
			for _, spec := range []struct {
				period    quota.Period
				capUSD    int64
				spent     **int64
				held      **int64
				available **int64
				state     *string
			}{
				{quota.Daily, pool.SharedPoolDailyMicros, &out[i].SpentDailyMicros, &out[i].HeldDailyMicros, &out[i].AvailableDailyMicros, &out[i].DailyState},
				{quota.Weekly, pool.SharedPoolWeeklyMicros, &out[i].SpentWeeklyMicros, &out[i].HeldWeeklyMicros, &out[i].AvailableWeeklyMicros, &out[i].WeeklyState},
				{quota.Monthly, pool.SharedPoolMonthlyMicros, &out[i].SpentMonthlyMicros, &out[i].HeldMonthlyMicros, &out[i].AvailableMonthlyMicros, &out[i].MonthlyState},
			} {
				if spec.capUSD <= 0 {
					continue
				}
				start, end := cal.Window(now, spec.period)
				s, h, err := sumMembersWindowSpendAndHolds(ctx, tx, members, "", start, end, now, pool.Currency(), settings.ExchangeRates)
				if errors.Is(err, quota.ErrMissingExchangeRate) {
					*spec.state = limitUnknown
					continue
				}
				if err != nil {
					return err
				}
				sv, hv, left := s, h, max(0, max(0, spec.capUSD-s)-h)
				*spec.spent, *spec.held, *spec.available = &sv, &hv, &left
				*spec.state = judgeLimit(portalSpendLimit{Limit: spec.capUSD, Spent: &sv, Held: &hv, Remaining: &left}).State
			}
		}
		return nil
	})
	return out, err
}

// readPortalSharedPoolLimits 返回当前成员所属组已启用的共享预算池各周期实耗与余量。
// 费用未知的请求数由调用方补上，见 countMissingCosts。
func (g *Gateway) readPortalSharedPoolLimits(ctx context.Context, p *access.Principal, now time.Time) ([]portalSpendLimit, error) {
	if p == nil || len(p.Groups) == 0 || g.Access == nil {
		return nil, nil
	}
	st := g.quotaRepo()
	if st == nil || g.Ledger == nil || !g.Ledger.HasStore() {
		return nil, nil
	}
	var out []portalSpendLimit
	err := st.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		settings, _, err := g.readQuotaSettings(ctx, tx)
		if err != nil {
			return errLedgerUnavailable
		}
		cal, err := settings.calendar()
		if err != nil {
			return errLedgerUnavailable
		}
		pools, err := tx.ReadEnabledGroupSharedPools(ctx, p.Groups)
		if err != nil {
			return errLedgerUnavailable
		}
		if err := checkSharedAccounts(ctx, tx, pools, cal, now, now); err != nil {
			return err
		}
		for _, pool := range pools {
			members, err := tx.ResolveGroupMemberIDs(ctx, pool.GroupID, p.User)
			if err != nil {
				return errLedgerUnavailable
			}
			rows, err := sharedLimitRows(ctx, tx, pool, members, cal, now, settings.ExchangeRates)
			if err != nil {
				return err
			}
			out = append(out, rows...)
		}
		return nil
	})
	return out, err
}

// sharedLimitRows has each amount that is set for a group and what the members used of
// it. For all members of the group that is the total, for one of them their part.
func sharedLimitRows(ctx context.Context, tx access.QuotaTx, pool access.GroupSharedPool, members []string, cal quota.Calendar, now time.Time, rates map[string]float64) ([]portalSpendLimit, error) {
	var out []portalSpendLimit
	label := groupLabel(pool.GroupID, pool.Name)
	for _, spec := range []struct {
		period quota.Period
		amount int64
	}{
		{quota.Daily, pool.SharedPoolDailyMicros},
		{quota.Weekly, pool.SharedPoolWeeklyMicros},
		{quota.Monthly, pool.SharedPoolMonthlyMicros},
	} {
		if spec.amount <= 0 {
			continue
		}
		start, end := cal.Window(now, spec.period)
		row := portalSpendLimit{
			Layer: "group_pool", Period: spec.period, Currency: pool.Currency(), Limit: spec.amount, ResetsAt: end,
			Label: label.text, defaultGroup: label.defaultGroup, group: pool.GroupID, StartsAt: start, members: members,
		}
		spent, held, err := sumMembersWindowSpendAndHolds(ctx, tx, members, "", start, end, now, row.Currency, rates)
		if err != nil && !errors.Is(err, quota.ErrMissingExchangeRate) {
			return nil, err
		}
		if err == nil {
			left := max(int64(0), max(int64(0), spec.amount-spent)-held)
			row.Spent, row.Held, row.Remaining = &spent, &held, &left
		}
		out = append(out, row)
	}
	return out, nil
}

// readPortalKeySubBudgetLimit 返回当前认证个人密钥设置的总额子上限与实时余量。
func (g *Gateway) readPortalKeySubBudgetLimit(ctx context.Context, p *access.Principal, now time.Time) (*portalSpendLimit, error) {
	if p == nil || p.KeyID == "" || p.KeySubBudgetMicros == nil || g.Access == nil {
		return nil, nil
	}
	st := g.quotaRepo()
	if st == nil || g.Ledger == nil || !g.Ledger.HasStore() {
		return nil, errLedgerUnavailable
	}
	keyCur := strings.ToUpper(strings.TrimSpace(p.KeySubBudgetCurrency))
	if keyCur == "" {
		keyCur = "USD"
	}
	label := firstNonEmptyStr(strings.TrimSpace(p.KeyName), strings.TrimSpace(p.KeyPrefix))
	capMicros := *p.KeySubBudgetMicros
	var out *portalSpendLimit
	err := st.WithQuotaRead(ctx, func(tx access.QuotaTx) error {
		settings, _, err := g.readQuotaSettings(ctx, tx)
		if err != nil {
			return errLedgerUnavailable
		}
		spentKey, heldKey, err := sumKeySpendAndHolds(ctx, tx, p.KeyID, p.User, "", now, keyCur, settings.ExchangeRates)
		if errors.Is(err, quota.ErrMissingExchangeRate) {
			out = &portalSpendLimit{
				Layer:    "key",
				Period:   quota.Period("total"),
				Currency: keyCur,
				Limit:    capMicros,
				Label:    label,
			}
			return nil
		}
		if err != nil {
			return err
		}
		rem := max(int64(0), max(int64(0), capMicros-spentKey)-heldKey)
		sv, hv := spentKey, heldKey
		out = &portalSpendLimit{
			Layer:     "key",
			Period:    quota.Period("total"),
			Currency:  keyCur,
			Limit:     capMicros,
			Spent:     &sv,
			Held:      &hv,
			Remaining: &rem,
			Label:     label,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// A key never changes its owner, so the user leaves out nothing. The ledger has an index for it.
	out.members = []string{p.User}
	if err := g.countMissingCostsOf(ctx, meter.UsageFilter{UserIDs: []string{p.User}, KeyID: p.KeyID}, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (g *Gateway) handleListBudgetPools(w http.ResponseWriter, r *http.Request) {
	pools, err := g.Access.ListGroupSharedPools(r.Context())
	if err != nil {
		if errors.Is(err, access.ErrNoStore) {
			writeJSON(w, http.StatusOK, map[string]any{"pools": []adminBudgetPoolView{}})
			return
		}
		writeErr(w, errLedgerUnavailable)
		return
	}
	if pools == nil {
		pools = []access.GroupSharedPool{}
	}
	now := g.router().nowTime()
	views, err := g.enrichAdminBudgetPools(r.Context(), pools, now)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"pools": views})
}

func (g *Gateway) handleGetBudgetPool(w http.ResponseWriter, r *http.Request) {
	groupID := strings.TrimSpace(r.PathValue("group"))
	pool, err := g.Access.GetGroupSharedPool(r.Context(), groupID)
	switch {
	case err == nil:
		views, enrichErr := g.enrichAdminBudgetPools(r.Context(), []access.GroupSharedPool{pool}, g.router().nowTime())
		if enrichErr != nil || len(views) == 0 {
			writeErr(w, errLedgerUnavailable)
			return
		}
		writeJSON(w, http.StatusOK, views[0])
	case errors.Is(err, access.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]any{
			"error": map[string]string{"type": "not_found", "message": "No shared budget pool is configured for this group."},
		})
	default:
		writeErr(w, errLedgerUnavailable)
	}
}

// proposedBudgetPool applies a change to the saved shared limit of a group. expected is the
// revision that the change is based on, if it names one.
func (g *Gateway) proposedBudgetPool(ctx context.Context, groupID string, body io.Reader) (before, next access.GroupSharedPool, expected *int64, err error) {
	var in struct {
		Revision                *int64  `json:"revision"`
		Name                    string  `json:"name"`
		SharedPoolEnabled       *bool   `json:"shared_pool_enabled"`
		SharedPoolDailyMicros   *int64  `json:"shared_pool_daily_micros"`
		SharedPoolWeeklyMicros  *int64  `json:"shared_pool_weekly_micros"`
		SharedPoolMonthlyMicros *int64  `json:"shared_pool_monthly_micros"`
		SharedPoolCurrency      *string `json:"shared_pool_currency"`
	}
	if err := decodeChannelJSON(body, &in); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return before, next, nil, err
		}
		return before, next, nil, badRequestHint("Send a valid group shared budget pool JSON object.")
	}
	cur, err := g.Access.GetGroupSharedPool(ctx, groupID)
	if err != nil && !errors.Is(err, access.ErrNotFound) {
		return before, next, nil, errLedgerUnavailable
	}
	before = cur
	if in.Revision != nil && *in.Revision != before.Revision {
		return before, next, nil, access.ErrQuotaSettingsConflict
	}
	cur.GroupID = groupID
	if in.Name != "" {
		cur.Name = strings.TrimSpace(in.Name)
	}
	if in.SharedPoolEnabled != nil {
		cur.SharedPoolEnabled = *in.SharedPoolEnabled
	}
	if in.SharedPoolDailyMicros != nil {
		cur.SharedPoolDailyMicros = *in.SharedPoolDailyMicros
	}
	if in.SharedPoolWeeklyMicros != nil {
		cur.SharedPoolWeeklyMicros = *in.SharedPoolWeeklyMicros
	}
	if in.SharedPoolMonthlyMicros != nil {
		cur.SharedPoolMonthlyMicros = *in.SharedPoolMonthlyMicros
	}
	if in.SharedPoolCurrency != nil {
		code, err := g.validateLimitCurrency(ctx, *in.SharedPoolCurrency, badRequestHint("Add a fixed exchange rate for each non-USD limit currency, then try again."))
		if err != nil {
			return before, next, nil, err
		}
		cur.SharedPoolCurrency = code
	} else if cur.SharedPoolCurrency == "" {
		cur.SharedPoolCurrency = "USD"
	}
	return before, cur, in.Revision, nil
}

// budgetPoolPreview is a proposed shared limit with what counts toward it now.
type budgetPoolPreview struct {
	adminBudgetPoolView
	// Blocks says that saving refuses requests which the saved limit accepts.
	Blocks bool `json:"blocks"`
}

func (v adminBudgetPoolView) reached() bool {
	return slices.Contains([]string{v.DailyState, v.WeeklyState, v.MonthlyState}, limitReached)
}

// handleBudgetPoolPreview evaluates the body of a PUT, sent as the pool parameter, without saving it.
func (g *Gateway) handleBudgetPoolPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	before, next, _, err := g.proposedBudgetPool(r.Context(), strings.TrimSpace(r.PathValue("group")), strings.NewReader(r.URL.Query().Get("pool")))
	if err != nil {
		writeErr(w, err)
		return
	}
	if min(next.SharedPoolDailyMicros, next.SharedPoolWeeklyMicros, next.SharedPoolMonthlyMicros) < 0 {
		writeErr(w, badRequestHint("Review the group ID and non-negative shared budget pool limits."))
		return
	}
	if g.quotaRepo() == nil || !g.Ledger.HasStore() {
		writeErr(w, errLedgerUnavailable)
		return
	}
	now := g.router().nowTime()
	saved, err := g.enrichAdminBudgetPools(r.Context(), []access.GroupSharedPool{before}, now)
	if err == nil {
		var views []adminBudgetPoolView
		if views, err = g.enrichAdminBudgetPools(r.Context(), []access.GroupSharedPool{next}, now); err == nil {
			writeJSON(w, http.StatusOK, budgetPoolPreview{views[0], views[0].reached() && !saved[0].reached()})
			return
		}
	}
	writeErr(w, errLedgerUnavailable)
}

func (g *Gateway) handlePutBudgetPool(w http.ResponseWriter, r *http.Request) {
	groupID := strings.TrimSpace(r.PathValue("group"))
	before, cur, expected, err := g.proposedBudgetPool(r.Context(), groupID, http.MaxBytesReader(w, r.Body, 8<<10))
	if err != nil {
		writeErr(w, err)
		return
	}
	if g.demoGroupFull(w, r, groupID) {
		return
	}
	if err := g.Access.SaveGroupSharedPool(r.Context(), cur, expected); err != nil {
		if errors.Is(err, access.ErrNoStore) {
			writeErr(w, errLedgerUnavailable)
			return
		}
		if errors.Is(err, access.ErrQuotaSettingsConflict) {
			writeErr(w, err)
			return
		}
		writeErr(w, badRequestHint("Review the group ID and non-negative shared budget pool limits."))
		return
	}
	saved, err := g.Access.GetGroupSharedPool(r.Context(), groupID)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	_ = g.recordConsoleEvent(w, r, withAuditChanges(access.AuditEvent{Action: "budget_pool.update", TargetKind: "group", TargetID: groupID,
		Summary: fmt.Sprintf("enabled=%t currency=%s daily=%d weekly=%d monthly=%d", saved.SharedPoolEnabled, saved.Currency(), saved.SharedPoolDailyMicros, saved.SharedPoolWeeklyMicros, saved.SharedPoolMonthlyMicros),
	}, saved.Name, auditSharedPool(before, saved)))
	writeJSON(w, http.StatusOK, saved)
}

func (g *Gateway) handlePutGroupMembers(w http.ResponseWriter, r *http.Request) {
	groupID := strings.TrimSpace(r.PathValue("group"))
	var in struct {
		Members []string `json:"members"`
	}
	if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 32<<10), &in); err != nil || in.Members == nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeErr(w, err)
			return
		}
		writeErr(w, badRequestHint("Send a valid JSON object with a members array."))
		return
	}
	if g.PublicDemo != nil && g.Cfg.Groups[groupID].Admin && (!slices.Contains(in.Members, "alice") || slices.Contains(in.Members, "bob")) || g.demoStrangers(in.Members) {
		demoRefusal(w, r)
		return
	}
	if g.demoGroupFull(w, r, groupID) {
		return
	}
	before, err := g.Access.GroupMembers(r.Context(), groupID)
	if err != nil {
		writeErr(w, errLedgerUnavailable)
		return
	}
	if err := g.Access.SetGroupMembersBatch(r.Context(), groupID, in.Members); err != nil {
		if errors.Is(err, access.ErrUnknownGroup) {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": map[string]string{"type": "unknown_group", "message": "Choose an existing group."}})
			return
		}
		if errors.Is(err, access.ErrNoStore) || errors.Is(err, access.ErrStoreUnreadable) {
			writeErr(w, errLedgerUnavailable)
			return
		}
		if errors.Is(err, access.ErrSignInMembership) {
			writeErr(w, badRequestCause("Some members join this group through organization sign-in. Remove them in your identity provider.", err))
			return
		}
		writeErr(w, badRequestCause("Review the group ID and human member user IDs.", err))
		return
	}
	dedup := make([]string, 0, len(in.Members))
	seen := make(map[string]bool, len(in.Members))
	for _, u := range in.Members {
		if u != "" && !seen[u] {
			seen[u] = true
			dedup = append(dedup, u)
		}
	}
	slices.Sort(dedup)
	var changes access.AuditChanges
	// The audit names what changed here, not the members who joined at sign-in.
	after, err := g.Access.GroupMembers(r.Context(), groupID)
	if err != nil {
		after = dedup
	}
	names := map[string]string{}
	for _, p := range g.Access.People() {
		names[p.User] = p.Name
	}
	if added := auditMissing(after, before, names); added != "" {
		changes.AddNames("members_added", "", added)
	}
	if removed := auditMissing(before, after, names); removed != "" {
		changes.AddNames("members_removed", "", removed)
	}
	_ = g.recordConsoleEvent(w, r, withAuditChanges(access.AuditEvent{Action: "group.members.update", TargetKind: "group", TargetID: groupID,
		Summary: fmt.Sprintf("count=%d", len(dedup))}, "", changes))
	writeJSON(w, http.StatusOK, map[string]any{
		"group_id": groupID,
		"members":  dedup,
	})
}

func (g *Gateway) handleBillingGroup(w http.ResponseWriter, r *http.Request) {
	ensureRequestID(w)
	w.Header().Set("Cache-Control", "no-store")
	id := r.PathValue("id")
	var state access.BillingGroup
	var err error
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		state, err = g.Access.PrimaryBilling(r.Context(), id)
	case http.MethodPut:
		var in struct {
			GroupID  *string `json:"primary_billing_group_id"`
			Revision *string `json:"revision"`
		}
		if err := decodeChannelJSON(http.MaxBytesReader(w, r.Body, 8<<10), &in); err != nil || in.GroupID == nil || in.Revision == nil {
			writeErr(w, badRequestHint("Send a billing group and revision."))
			return
		}
		actor := g.auditActor(w, r)
		state, err = g.Access.SavePrimaryBilling(r.Context(), id, access.BillingGroup{
			GroupID: *in.GroupID, Revision: *in.Revision,
		}, access.AuditEvent{Actor: actor.actor, AuthMethod: actor.authMethod, RequestID: actor.requestID, CreatedAt: actor.eventTime()})
	default:
		w.Header().Set("Allow", "GET, HEAD, PUT")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	switch {
	case errors.Is(err, access.ErrInvalidBillingGroup):
		writeErr(w, badRequestHint("Choose a known billing group."))
	case errors.Is(err, access.ErrNotFound):
		writeErr(w, errQuotaTargetNotFound)
	case errors.Is(err, access.ErrQuotaSettingsConflict):
		writeErr(w, err)
	case err != nil:
		writeErr(w, errLedgerUnavailable)
	default:
		writeJSON(w, http.StatusOK, state)
	}
}
