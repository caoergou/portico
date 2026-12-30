package quota

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

var errMemberLockRequired = errors.New("member locks are required before modifying a reservation")

func checkNeedsMemberLock(qtx access.QuotaTx) error {
	if nl, ok := qtx.(interface{ NeedsMemberLock() bool }); ok && nl.NeedsMemberLock() {
		return errMemberLockRequired
	}
	return nil
}

// ReserveInTx runs ReserveTx against an abstract access.QuotaTx.
func ReserveInTx(ctx context.Context, qtx access.QuotaTx, requestID, user, currency string, amount int64, at, now time.Time, calendar Calendar, limits []Limit, exchange map[string]float64) error {
	if err := checkNeedsMemberLock(qtx); err != nil {
		return err
	}
	return reserveTx(ctx, qtx.SQLTx(), qtx.LocksOneMember(), requestID, user, currency, amount, at, now, calendar, limits, exchange)
}

// CheckAvailableInTx runs CheckAvailableTx against an abstract access.QuotaTx.
func CheckAvailableInTx(ctx context.Context, qtx access.QuotaTx, user string, at time.Time, calendar Calendar, limits []Limit, rates map[string]float64) error {
	return CheckAvailableTx(ctx, qtx.SQLTx(), user, at, calendar, limits, rates)
}

// ReleaseInTx runs ReleaseTx against an abstract access.QuotaTx.
func ReleaseInTx(ctx context.Context, qtx access.QuotaTx, requestID string) error {
	if err := checkNeedsMemberLock(qtx); err != nil {
		return err
	}
	return ReleaseTx(ctx, qtx.SQLTx(), requestID)
}

// ListHoldsInTx runs ListHoldsTx against an abstract access.QuotaTx.
func ListHoldsInTx(ctx context.Context, qtx access.QuotaTx, user string, now time.Time) ([]ListedHold, error) {
	return ListHoldsTx(ctx, qtx.SQLTx(), user, now)
}

// HeldRequestsInTx returns the IDs of all requests whose hold counts against a limit at now.
func HeldRequestsInTx(ctx context.Context, qtx access.QuotaTx, now time.Time) (map[string]bool, error) {
	rows, err := qtx.SQLTx().QueryContext(ctx, qtx.Rebind(`SELECT request_id FROM quota_reservations WHERE `+hold.Live), timestamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		held[id] = true
	}
	return held, rows.Err()
}

// ReleaseHoldInTx runs ReleaseHoldTx against an abstract access.QuotaTx.
func ReleaseHoldInTx(ctx context.Context, qtx access.QuotaTx, user, requestID string, now time.Time) (Hold, error) {
	return ReleaseHoldTx(ctx, qtx.SQLTx(), user, requestID, now)
}

// RenewHoldInTx keeps the hold of a request that is still running at now.
func RenewHoldInTx(ctx context.Context, qtx access.QuotaTx, requestID string, now time.Time) error {
	return hold.Renew(ctx, qtx.SQLTx(), qtx.Rebind, requestID, now)
}

// SumKeySpendAndHoldsInTx sums settled spend and live holds for a scoped key
// inside an active access.QuotaTx without exposing database/sql to callers.
//
// The record of a request names its key. A hold counts unless its record names
// another key or none, as for a request from the browser. Until the record is
// written, and with an old one that has only the name of a key, the key is not
// known, and the hold counts for every key of the member.
func SumKeySpendAndHoldsInTx(ctx context.Context, qtx access.QuotaTx, keyID, userID, requestID string, at time.Time, targetCurrency string, rates map[string]float64) (spent, held int64, err error) {
	return sumSpendAndHolds(ctx, qtx.SQLTx(), cmp.Or(targetCurrency, "USD"), rates,
		`key_id=? AND capability NOT LIKE 'channel:probe/%'`, []any{keyID},
		keyHoldsSQL, []any{userID, requestID, timestamp(at), keyID})
}

// keyHoldsSQL matches the holds that count toward the limit of one key.
const keyHoldsSQL = `user_id=? AND request_id<>? AND ` + hold.Live + ` AND NOT EXISTS(SELECT 1 FROM ledger_events l
	WHERE l.request_id=quota_reservations.request_id AND l.key_id<>? AND (l.key_id<>'' OR l.key_name IN ('','` + access.PortalKeyName + `')))`

// CheckSharedAccounts checks all enabled periods once per transaction.
// Their windows overlap at started, even when a week crosses a month.
func CheckSharedAccounts(ctx context.Context, qtx access.QuotaTx, pools []access.GroupSharedPool, cal Calendar, started, now time.Time) error {
	var start, end time.Time
	for _, pool := range pools {
		if !pool.SharedPoolEnabled {
			continue
		}
		for period, amount := range map[Period]int64{Daily: pool.SharedPoolDailyMicros, Weekly: pool.SharedPoolWeeklyMicros, Monthly: pool.SharedPoolMonthlyMicros} {
			if amount <= 0 {
				continue
			}
			from, to := cal.Window(started, period)
			if start.IsZero() || from.Before(start) {
				start = from
			}
			if to.After(end) {
				end = to
			}
		}
	}
	if start.IsZero() {
		return nil
	}
	var id string
	from, to := timestamp(start), timestamp(end)
	err := qtx.SQLTx().QueryRowContext(ctx, qtx.Rebind(hold.UnplacedSQL), from, to, from, to, timestamp(now)).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		err = fmt.Errorf("quota: the groups of the deleted service account %s are not known", id)
	}
	return err
}

// SumMembersWindowSpendAndHoldsInTx sums settled spend and live holds across
// group members in [start, end) after CheckSharedAccounts in the same transaction.
func SumMembersWindowSpendAndHoldsInTx(ctx context.Context, qtx access.QuotaTx, members []string, requestID string, start, end, at time.Time, targetCurrency string, rates map[string]float64) (spent, held int64, err error) {
	if len(members) == 0 {
		return 0, 0, nil
	}
	ledgerWhere, holdWhere, users := membersSQL(members, start, end)
	return sumSpendAndHolds(ctx, qtx.SQLTx(), cmp.Or(targetCurrency, "USD"), rates,
		ledgerWhere, users, holdWhere, append(users, requestID, timestamp(at)))
}

// SpendersInTx names the members with something that counts in [start, end): a
// charge or a live hold. The others have used nothing.
func SpendersInTx(ctx context.Context, qtx access.QuotaTx, members []string, start, end, at time.Time) (map[string]bool, error) {
	out := map[string]bool{}
	if len(members) == 0 {
		return out, nil
	}
	ledgerWhere, holdWhere, users := membersSQL(members, start, end)
	rows, err := qtx.SQLTx().QueryContext(ctx, qtx.Rebind(`SELECT user_id FROM ledger_events WHERE `+countedSQL+` AND `+ledgerWhere+`
		UNION SELECT user_id FROM quota_reservations WHERE `+holdWhere), append(append(users, users...), "", timestamp(at))...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var user string
		if err := rows.Scan(&user); err != nil {
			return nil, err
		}
		out[user] = true
	}
	return out, rows.Err()
}

// membersSQL matches what counts for the members in [start, end). Both conditions
// take the members; that of the holds then takes a request to leave out and the time.
func membersSQL(members []string, start, end time.Time) (ledgerWhere, holdWhere string, users []any) {
	in := `user_id IN (?` + strings.Repeat(",?", len(members)-1) + `) AND ` + periodSQL(start, end)
	users = make([]any, len(members))
	for i, m := range members {
		users[i] = m
	}
	return in + ` AND capability NOT LIKE 'channel:probe/%'`, in + ` AND request_id<>? AND ` + hold.Live, users
}

// periodSQL matches what was created in [start, end). The times stand in the query,
// because PostgreSQL reuses one plan for all values of a parameter. It then takes
// a month for a short period and compares each request with every member.
func periodSQL(start, end time.Time) string {
	return `created_at>='` + timestamp(start) + `' AND created_at<'` + timestamp(end) + `'`
}

// ReadSpendInTx runs ReadSpendTx against an abstract access.QuotaTx.
func ReadSpendInTx(ctx context.Context, qtx access.QuotaTx, user string, at time.Time, calendar Calendar, limits []Limit, rates map[string]float64) ([]Spend, error) {
	return ReadSpendTx(ctx, qtx.SQLTx(), user, at, calendar, limits, rates)
}
