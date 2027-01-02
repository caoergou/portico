// Package quota reserves money before an upstream model attempt.
package quota

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math"
	"strconv"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota/cost"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

type Period string

const (
	Daily   Period = "daily"
	Weekly  Period = "weekly"
	Monthly Period = "monthly"
)

// Unit is the period as a refusal names it: day, week or month. The limit of a
// key covers its whole life and has the period total.
func (p Period) Unit() string {
	switch p {
	case Daily:
		return "day"
	case Weekly:
		return "week"
	case Monthly:
		return "month"
	}
	return string(p)
}

type Limit struct {
	Layer    string `json:"-"`
	Source   string `json:"-"`
	Currency string `json:"currency"`
	Period   Period `json:"period"`
	Amount   int64  `json:"amount"`
	// Unlimited is a deliberate personal choice: no group or everyone default
	// applies to the period. It carries no currency or amount.
	Unlimited bool `json:"unlimited,omitempty"`
}

// BudgetDetail names the limit that refused a request, with the amounts in the
// currency of the limit. A limit that others share comes without amounts, because
// they tell what the others spent.
type BudgetDetail struct {
	Layer, Period, Currency string
	Spent, Limit            float64
	ResetsAt                time.Time // zero when waiting does not help
	Paused                  bool
	Refusal                 *cost.Refusal `json:"-"` // private evidence for the ledger
}

// PausedText completes the recorded error of a request that a pause refused.
const PausedText = "spending paused"

func (*BudgetDetail) Unwrap() error { return access.ErrBudget }
func (b *BudgetDetail) Error() string {
	if b.Paused {
		return access.ErrBudget.Error() + ": " + PausedText
	}
	return access.ErrBudget.Error()
}

// CheckPaused refuses while a limit of zero applies, which is how a pause is
// stored. Nothing fits under it, so it is judged before any other limit, and
// needs neither a price nor an exchange rate.
func CheckPaused(limits []Limit) error {
	return checkPaused(limits, "")
}

func checkPaused(limits []Limit, user string) error {
	for _, limit := range limits {
		if limit.Amount == 0 {
			detail := limit.Refusal(user, nil, nil, nil, time.Time{})
			detail.Paused, detail.Refusal.Paused = true, true
			return detail
		}
	}
	return nil
}

// Source names the limit in an error, for example group.month or key.total.
func (b *BudgetDetail) Source() string { return b.Layer + "." + b.Period }

// LimitSource is the Source of limit.
func LimitSource(limit Limit) string {
	return (&BudgetDetail{Layer: limit.Layer, Period: limit.Period.Unit()}).Source()
}

// Refusal captures only amounts known when the decision was made, all in the
// limit's currency. The public error never carries another member's spending.
func (l Limit) Refusal(user string, spent, held, needed *int64, end time.Time) *BudgetDetail {
	if l.Layer == LayerPerson {
		l.Source = user
	}
	d := &BudgetDetail{Layer: l.Layer, Period: l.Period.Unit(), Currency: l.Currency, ResetsAt: end}
	d.Refusal = &cost.Refusal{Layer: d.Layer, Period: d.Period, Currency: d.Currency, OwnerID: l.Source,
		SpentMicros: spent, HeldMicros: held, NeededMicros: needed, LimitMicros: new(l.Amount), ResetsAt: end}
	if l.Layer != "group_pool" {
		d.Limit = float64(l.Amount) / 1e6
		if spent != nil {
			d.Spent = float64(*spent) / 1e6
		}
	}
	return d
}

func Window(now time.Time, loc *time.Location, period Period) (start, end time.Time) {
	y, m, d := now.In(loc).Date()
	date := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	var next time.Time
	switch period {
	case Daily:
		next = date.AddDate(0, 0, 1)
	case Weekly:
		date = date.AddDate(0, 0, -(int(date.Weekday())+6)%7)
		next = date.AddDate(0, 0, 7)
	case Monthly:
		date = date.AddDate(0, 0, 1-d)
		next = date.AddDate(0, 1, 0)
	default:
		return time.Time{}, time.Time{}
	}
	return firstLocalDate(date, loc), firstLocalDate(next, loc)
}

// Calendar carries forward the earliest start for the period of a zone change.
type Calendar struct {
	Location, Previous *time.Location
	ChangedAt          time.Time
	CarryStarts        map[Period]time.Time
}

func (c Calendar) Window(at time.Time, period Period) (start, end time.Time) {
	start, end = Window(at, c.Location, period)
	if c.Previous == nil {
		return start, end
	}
	if at.Before(c.ChangedAt) && !c.ChangedAt.Before(end) {
		return Window(at, c.Previous, period)
	}
	if carry := c.CarryStarts[period]; !carry.IsZero() && carry.Before(start) && !c.ChangedAt.Before(start) && c.ChangedAt.Before(end) {
		start = carry
	}
	return start, end
}

// Scan zone intervals in time order to handle both missing and repeated midnight.
func firstLocalDate(date time.Time, loc *time.Location) time.Time {
	from := date.Add(-36 * time.Hour).In(loc)
	for {
		_, offset := from.Zone()
		_, until := from.ZoneBounds()
		candidate := date.Add(-time.Duration(offset) * time.Second)
		if candidate.Before(from) {
			candidate = from
		}
		if until.IsZero() || candidate.Before(until) {
			return candidate.In(loc)
		}
		from = until.In(loc)
	}
}

type Store interface {
	WithTx(context.Context, func(*sql.Tx) error) error
}

// HoldDuration bounds how long a reservation can count without a known charge.
// The rule itself, shared by every reader, is in package hold.
const HoldDuration = hold.Duration

func timestamp(t time.Time) string { return hold.Timestamp(t) }

// Reserve uses the original request start for both its windows and ledger attribution.
// A repeated attempt retains the largest bound; already held money is counted once.
func Reserve(ctx context.Context, store Store, requestID, user, currency string, amount int64, at time.Time, loc *time.Location, limits []Limit, rates ...map[string]float64) error {
	var exchange map[string]float64
	if len(rates) != 0 {
		exchange = rates[0]
	}
	return store.WithTx(ctx, func(tx *sql.Tx) error {
		return ReserveTx(ctx, tx, requestID, user, currency, amount, at, at, Calendar{Location: loc}, limits, exchange)
	})
}

// ReserveTx permits the caller to read its active policy in the reservation transaction.
// at is the request start and picks the windows; now decides which holds still count.
func ReserveTx(ctx context.Context, tx *sql.Tx, requestID, user, currency string, amount int64, at, now time.Time, calendar Calendar, limits []Limit, exchange map[string]float64) error {
	return reserveTx(ctx, tx, false, requestID, user, currency, amount, at, now, calendar, limits, exchange)
}

var errOwnerChanged = errors.New("reservation owner changed")

// reserveTx cleans up what is over for everybody, or with ownOnly for user, whose
// lock is then the only one held.
func reserveTx(ctx context.Context, tx *sql.Tx, ownOnly bool, requestID, user, currency string, amount int64, at, now time.Time, calendar Calendar, limits []Limit, exchange map[string]float64) error {
	if requestID == "" || user == "" || currency == "" || amount < 0 || calendar.Location == nil || at.IsZero() || now.IsZero() {
		return errors.New("invalid reservation")
	}
	if err := checkPaused(limits, user); err != nil {
		return err
	}
	cleanUp := func(deleteOver string, until time.Time) error {
		args := []any{timestamp(until)}
		if ownOnly {
			deleteOver, args = deleteOver+` AND user_id = ?`, append(args, user)
		}
		_, err := tx.ExecContext(ctx, deleteOver, args...)
		return err
	}
	// No live attempt can still need a release older than the hold window.
	if err := cleanUp(deleteOldReleases, at.Add(-HoldDuration)); err != nil {
		return err
	}
	var (
		released    bool
		oldUser     sql.NullString
		oldCurrency sql.NullString
		oldAmount   sql.NullInt64
	)
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM quota_released WHERE request_id=?),
			r.user_id, r.currency, r.amount
		FROM (SELECT 1) AS _probe
		LEFT JOIN quota_reservations r ON r.request_id=?`, requestID, requestID).Scan(&released, &oldUser, &oldCurrency, &oldAmount)
	if err != nil {
		return err
	}
	if released {
		return ErrReservationReleased
	}
	if oldUser.Valid && oldUser.String != user {
		return errOwnerChanged
	}
	if oldUser.Valid && oldCurrency.String == currency {
		amount = max(amount, oldAmount.Int64)
	}
	expires := at.Add(HoldDuration)
	for _, limit := range limits {
		converted, err := Convert(amount, currency, limit.Currency, exchange)
		if err != nil {
			return err
		}
		start, end := calendar.Window(at, limit.Period)
		if start.IsZero() || limit.Amount < 0 {
			return errors.New("invalid budget limit")
		}
		spent, held, err := reserveTotals(ctx, tx, user, limit.Currency, requestID, start, end, now, exchange)
		if err != nil {
			return err
		}
		if room := headroom(limit.Amount, spent, held); room == 0 || converted > room {
			return limit.Refusal(user, new(spent), new(held), new(converted), end)
		}
	}
	if err := cleanUp(hold.DeleteExpired, now); err != nil {
		return err
	}
	if err := putHold(ctx, tx, requestID, user, currency, amount, at, expires); err != nil {
		return err
	}
	// A fallback can replace a foreign hold with a USD or unconvertible one.
	if oldCurrency.String != "" && oldCurrency.String != "USD" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM quota_reservation_usd WHERE hold_id=?`, requestID); err != nil {
			return err
		}
	}
	if currency == "USD" || exchange[currency] <= 0 {
		return nil
	}
	// Keep the exact source rate through renewal. Storing an intermediate
	// USD amount would round twice for a limit in a third currency.
	rate := strconv.FormatFloat(exchange[currency], 'g', -1, 64)
	_, err = tx.ExecContext(ctx, `INSERT INTO quota_reservation_usd(hold_id,usd_rate) VALUES(?,?)`, requestID, rate)
	return err
}

// RefusedTotalsInTx looks up a different, more restrictive limit selected
// while explaining an oversized request. Match ReserveInTx, excluding this
// request's own hold on a retry.
func RefusedTotalsInTx(ctx context.Context, tx access.QuotaTx, user, currency, requestID string, start, end, now time.Time, rates map[string]float64) (int64, int64, error) {
	return reserveTotals(ctx, tx.SQLTx(), user, currency, requestID, start, end, now, rates)
}

// putHold writes the hold of a request. Another member may have committed one with
// this ID since it was looked up, because each has only the lock of its own member.
func putHold(ctx context.Context, tx *sql.Tx, requestID, user, currency string, amount int64, at, expires time.Time) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO quota_reservations(request_id,user_id,currency,amount,created_at,expires_at)
		VALUES(?,?,?,?,?,?) ON CONFLICT(request_id) DO UPDATE SET currency=excluded.currency,amount=excluded.amount
		WHERE quota_reservations.user_id=excluded.user_id`,
		requestID, user, currency, amount, timestamp(at), timestamp(expires))
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n != 1 {
		return errOwnerChanged
	}
	return err
}

// countedSQL matches the ledger rows with a known charge that counts against a limit.
const countedSQL = hold.CountedSQL

func totals(ctx context.Context, tx *sql.Tx, user, currency, requestID string, start, end, at time.Time, rates map[string]float64) (spent, held int64, err error) {
	return sumSpendAndHolds(ctx, tx, currency, rates,
		`user_id=? AND created_at>=? AND created_at<? AND capability NOT LIKE 'channel:probe/%'`,
		[]any{user, timestamp(start), timestamp(end)},
		`user_id=? AND request_id<>? AND created_at>=? AND created_at<? AND `+hold.Live,
		[]any{user, requestID, timestamp(start), timestamp(end), timestamp(at)})
}

// The original amount of a row in the currency of a limit is exact, and a later
// rate cannot move it. Both queries take that currency twice before other values.
const (
	// sameCurrencySQL adds up the rows that need no rate and counts the others.
	// It names a row with an amount below zero or, as SQLite can store it, one
	// that is no whole number: a sum counts a text as 0.
	sameCurrencySQL = `SELECT CAST(COALESCE(SUM(amt),0) AS BIGINT), ` + othersAndDamaged + ` FROM (
		SELECT ` + sameCurrencyRows
	othersAndDamaged = `COUNT(*)-COUNT(amt),
		MIN(CASE WHEN COALESCE(amt,microdollars)<0 OR COALESCE(amt,microdollars)<>CAST(COALESCE(amt,microdollars) AS BIGINT) THEN request_id END)`
	sameCurrencyRows = `request_id, microdollars, CASE WHEN native_currency=? AND native_cost_micros>0 THEN native_cost_micros WHEN currency=? THEN microdollars END AS amt
		FROM ledger_events WHERE ` + countedSQL + ` AND `
	// otherCurrencySQL reads those others.
	otherCurrencySQL  = `SELECT 0, currency, microdollars, NULL` + otherCurrencyRows
	otherCurrencyRows = ` FROM ledger_events
		WHERE NOT (native_currency=? AND native_cost_micros>0) AND currency<>? AND ` + countedSQL + ` AND `
	holdSource = ` FROM quota_reservations LEFT JOIN quota_reservation_usd ON hold_id=request_id `
	holdsSQL   = `SELECT 1, currency, amount, usd_rate` + holdSource + `WHERE `
)

// Count the original hold for a matching limit. For any other limit,
// use the original source rate and the current rate of the limit.
// Legacy holds have no snapshot and still need the current rate.
func convertSpend(amount int64, from, to string, isHold bool, rate sql.NullFloat64, rates map[string]float64) (int64, error) {
	if isHold && from != to && rate.Valid {
		return Convert(amount, from, to, map[string]float64{from: rate.Float64, to: rates[to]})
	}
	if !isHold {
		from = cost.SettlementCurrency(from)
	}
	return Convert(amount, from, to, rates)
}

// sumSpendAndHolds adds up the counted ledger rows and the holds that match, in
// currency. The database only adds up amounts that need no rate: every other row
// rounds up by itself, and converting their sum would count too little.
func sumSpendAndHolds(ctx context.Context, tx *sql.Tx, currency string, rates map[string]float64, ledgerWhere string, ledgerArgs []any, holdWhere string, holdArgs []any) (spent, held int64, err error) {
	ledgerArgs = append([]any{currency, currency}, ledgerArgs...)
	var others int64
	var damaged sql.NullString
	if err := tx.QueryRowContext(ctx, sameCurrencySQL+ledgerWhere+`) counted`, ledgerArgs...).Scan(&spent, &others, &damaged); err != nil {
		return 0, 0, err
	}
	if damaged.Valid {
		slog.Error("the amount of a request cannot be counted", "request_id", damaged.String)
		return 0, 0, errInvalidTotals
	}
	query, args := holdsSQL+holdWhere, holdArgs
	if others != 0 {
		query, args = otherCurrencySQL+ledgerWhere+` UNION ALL `+query, append(ledgerArgs, holdArgs...)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var isHold bool
		var from string
		var amount int64
		var rate sql.NullFloat64
		if err := rows.Scan(&isHold, &from, &amount, &rate); err != nil {
			return 0, 0, err
		}
		converted, err := convertSpend(amount, from, currency, isHold, rate, rates)
		if err != nil {
			return 0, 0, err
		}
		total := &spent
		if isHold {
			total = &held
		}
		if converted < 0 || converted > math.MaxInt64-*total {
			return 0, 0, errInvalidTotals
		}
		*total += converted
	}
	return spent, held, rows.Err()
}

var errInvalidTotals = errors.New("invalid budget totals")

// Spend is one limit's use. The amounts are nil when an exchange rate is
// missing. A finished request without a known cost is not in them and refuses
// nothing; the gateway counts such requests beside the amounts.
type Spend struct{ Spent, Held, Remaining *int64 }

type readStore interface {
	WithReadTx(ctx context.Context, fn func(*sql.Tx) error) error
}

// ReadSpend uses the reservation totals for every limit in one ledger snapshot.
func ReadSpend(ctx context.Context, store Store, user string, at time.Time, calendar Calendar, limits []Limit, rates map[string]float64) ([]Spend, error) {
	if store == nil || len(limits) == 0 {
		return make([]Spend, len(limits)), nil
	}
	run := store.WithTx
	if rs, ok := store.(readStore); ok {
		run = rs.WithReadTx
	}
	var out []Spend
	err := run(ctx, func(tx *sql.Tx) (err error) {
		out, err = ReadSpendTx(ctx, tx, user, at, calendar, limits, rates)
		return err
	})
	return out, err
}

// ReadSpendTx is ReadSpend inside the caller's transaction.
func ReadSpendTx(ctx context.Context, tx *sql.Tx, user string, at time.Time, calendar Calendar, limits []Limit, rates map[string]float64) ([]Spend, error) {
	out := make([]Spend, len(limits))
	for i, limit := range limits {
		start, end := calendar.Window(at, limit.Period)
		spent, held, err := totals(ctx, tx, user, limit.Currency, "", start, end, at, rates)
		if errors.Is(err, ErrMissingExchangeRate) {
			continue
		}
		if err != nil {
			return nil, err
		}
		remaining := headroom(limit.Amount, spent, held)
		out[i] = Spend{Spent: &spent, Held: &held, Remaining: &remaining}
	}
	return out, nil
}

func headroom(amount, spent, held int64) int64 {
	return max(0, max(0, amount-spent)-held)
}

// CheckAvailable checks whether an unreserved capability still has any headroom.
func CheckAvailable(ctx context.Context, store Store, user string, at time.Time, loc *time.Location, limits []Limit, rates map[string]float64) error {
	return store.WithTx(ctx, func(tx *sql.Tx) error {
		return CheckAvailableTx(ctx, tx, user, at, Calendar{Location: loc}, limits, rates)
	})
}

// CheckAvailableTx uses the active policy and ledger from the same snapshot.
func CheckAvailableTx(ctx context.Context, tx *sql.Tx, user string, at time.Time, calendar Calendar, limits []Limit, rates map[string]float64) error {
	if err := checkPaused(limits, user); err != nil {
		return err
	}
	for _, limit := range limits {
		start, end := calendar.Window(at, limit.Period)
		spent, held, err := totals(ctx, tx, user, limit.Currency, "", start, end, at, rates)
		if err != nil {
			return err
		}
		if headroom(limit.Amount, spent, held) == 0 {
			return limit.Refusal(user, new(spent), new(held), nil, end)
		}
	}
	return nil
}

// Release is used only after positive evidence that no billable attempt occurred.
func Release(ctx context.Context, store Store, requestID string) error {
	return store.WithTx(ctx, func(tx *sql.Tx) error {
		return ReleaseTx(ctx, tx, requestID)
	})
}

// ReleaseTx removes a hold following positive evidence of no charge.
func ReleaseTx(ctx context.Context, tx *sql.Tx, requestID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM quota_reservations WHERE request_id=?`, requestID)
	return err
}

// Exclude unusable codes before summing or scanning their historical amounts.
const userRollupSQL = `scope_kind='user' AND scope_id=? AND bucket_start>=? AND bucket_start<? AND NOT ` + cost.InvalidCurrencySQL

// RollupTotals reads settled spend from O(1)-bounded hourly usage_window_rollups
// buckets plus active quota_reservations, avoiding raw ledger_events scans on
// high-volume accounts.
func RollupTotals(ctx context.Context, tx *sql.Tx, user, currency, requestID string, start, end, at time.Time, rates map[string]float64) (spent, held int64, err error) {
	bStart := timestamp(start.UTC().Truncate(time.Hour))
	bEnd := timestamp(end.UTC().Truncate(time.Hour))
	rows, err := tx.QueryContext(ctx, `SELECT currency, settled_micros, 0, NULL FROM usage_window_rollups
		WHERE `+userRollupSQL+`
		UNION ALL SELECT currency, amount, 1, usd_rate`+holdSource+`
		WHERE user_id=? AND request_id<>? AND created_at>=? AND created_at<? AND `+hold.Live,
		user, bStart, bEnd, user, requestID, timestamp(start), timestamp(end), timestamp(at))
	if err != nil {
		return 0, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var from string
		var amount int64
		var hold bool
		var rate sql.NullFloat64
		if err := rows.Scan(&from, &amount, &hold, &rate); err != nil {
			return 0, 0, err
		}
		if !hold {
			from = cost.SettlementCurrency(from)
			if from == "" {
				continue
			}
		}
		converted, err := convertSpend(amount, from, currency, hold, rate, rates)
		if err != nil {
			return 0, 0, err
		}
		total := &spent
		if hold {
			total = &held
		}
		if converted < 0 || converted > math.MaxInt64-*total {
			return 0, 0, errInvalidTotals
		}
		*total += converted
	}
	return spent, held, rows.Err()
}

func isUTCHourAligned(t time.Time) bool {
	u := t.UTC()
	return u.Minute() == 0 && u.Second() == 0 && u.Nanosecond() == 0
}

// reserveTotals uses O(1)-bounded hourly usage_window_rollups + active holds on
// whole-hour UTC-aligned windows whenever settled rollup currencies match the
// limit currency (or raw ledger_events have been pruned), falling back to raw
// per-row conversion only when unpruned foreign-currency rows require exact
// per-row ceiling FX rounding or native-currency matching.
func reserveTotals(ctx context.Context, tx *sql.Tx, user, currency, requestID string, start, end, at time.Time, rates map[string]float64) (spent, held int64, err error) {
	if !isUTCHourAligned(start) || !isUTCHourAligned(end) {
		return totals(ctx, tx, user, currency, requestID, start, end, at, rates)
	}
	bStart := timestamp(start.UTC().Truncate(time.Hour))
	bEnd := timestamp(end.UTC().Truncate(time.Hour))
	rows, err := tx.QueryContext(ctx, `SELECT 0 AS kind, currency,
			CAST(COALESCE(SUM(settled_micros), 0) AS BIGINT) AS amount,
			CAST(COALESCE(SUM(request_count), 0) AS BIGINT) AS cnt,
			MIN(CASE WHEN settled_micros<0 OR settled_micros<>CAST(settled_micros AS BIGINT) THEN bucket_start END) AS damaged,
			CAST(NULL AS TEXT) AS usd_rate
		FROM usage_window_rollups
		WHERE `+userRollupSQL+`
		GROUP BY currency
		UNION ALL
		SELECT 1 AS kind, currency, amount, CAST(0 AS BIGINT) AS cnt, CAST(NULL AS TEXT) AS damaged, usd_rate`+holdSource+`
		WHERE user_id=? AND request_id<>? AND created_at>=? AND created_at<? AND `+hold.Live,
		user, bStart, bEnd, user, requestID, timestamp(start), timestamp(end), timestamp(at))
	if err != nil {
		return 0, 0, err
	}
	type rollupPair struct {
		cur    string
		micros int64
	}
	type holdEntry struct {
		cur    string
		amount int64
		rate   sql.NullFloat64
	}
	var pairs []rollupPair
	var holds []holdEntry
	hasForeignRollup := false
	for rows.Next() {
		var kind int
		var cur string
		var amount, cnt int64
		var damaged sql.NullString // as in sameCurrencySQL
		var rate sql.NullFloat64
		if err := rows.Scan(&kind, &cur, &amount, &cnt, &damaged, &rate); err != nil {
			rows.Close()
			return 0, 0, err
		}
		if kind == 0 {
			if damaged.Valid {
				rows.Close()
				slog.Error("an hourly total has an amount that cannot be counted", "user", user, "hour", damaged.String, "currency", cur)
				return 0, 0, errInvalidTotals
			}
			cur = cost.SettlementCurrency(cur)
			if cur == "" || (cnt <= 0 && amount == 0) {
				continue
			}
			if cur != currency {
				hasForeignRollup = true
			}
			pairs = append(pairs, rollupPair{cur: cur, micros: amount})
			continue
		}
		holds = append(holds, holdEntry{cur: cur, amount: amount, rate: rate})
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, 0, err
	}
	rows.Close()

	// If non-USD limit (which may match native_currency on USD-settled rows) or
	// foreign rollup currencies exist, check if unpruned raw rows exist so settled
	// USD amounts and per-row ceiling FX remain authoritative before converting rollups.
	if currency != "USD" || hasForeignRollup {
		var hasRaw bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM ledger_events
			WHERE user_id=? AND created_at>=? AND created_at<? AND `+countedSQL+`
			AND capability NOT LIKE 'channel:probe/%')`, user, timestamp(start), timestamp(end)).Scan(&hasRaw); err != nil {
			return 0, 0, err
		}
		if hasRaw {
			return totals(ctx, tx, user, currency, requestID, start, end, at, rates)
		}
	}

	var rollupSpent int64
	for _, p := range pairs {
		conv, cerr := Convert(p.micros, p.cur, currency, rates)
		if cerr != nil {
			return 0, 0, cerr
		}
		if conv < 0 || conv > math.MaxInt64-rollupSpent {
			return 0, 0, errInvalidTotals
		}
		rollupSpent += conv
	}
	for _, h := range holds {
		conv, cerr := convertSpend(h.amount, h.cur, currency, true, h.rate, rates)
		if cerr != nil {
			return 0, 0, cerr
		}
		if conv < 0 || conv > math.MaxInt64-held {
			return 0, 0, errInvalidTotals
		}
		held += conv
	}
	return rollupSpent, held, nil
}
