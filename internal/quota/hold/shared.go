package hold

import "github.com/caoergou/tollarch/internal/quota/cost"

// KnownSQL selects the requests that ended with a known cost. Part of a cost can
// be known without this, see meter.SpendByUser.
const KnownSQL = `microdollars IS NOT NULL AND cost_pending=0 AND price_source<>'unknown' AND status<>'pending' AND NOT ` + cost.InvalidCurrencySQL

// CountedSQL selects the known charges that count toward a limit, for totals and
// missing accounts. An exempt request costs money but counts toward no limit.
const CountedSQL = KnownSQL + `
	AND status NOT IN ('denied','unknown') AND quota_exempt=0`

// UnplacedSQL finds a deleted service account with money in the window.
// Keys survive deletion. A zero charge can still have a positive native cost.
const UnplacedSQL = `SELECT k.user_id FROM api_keys k
 WHERE k.principal_kind = 'service' AND NOT EXISTS(SELECT 1 FROM principals p WHERE p.id = k.user_id)
 AND (EXISTS(SELECT 1 FROM ledger_events l WHERE l.user_id = k.user_id AND l.created_at >= ? AND l.created_at < ?
 AND (l.microdollars <> 0 OR l.native_cost_micros > 0) AND ` + CountedSQL + `)
 OR EXISTS(SELECT 1 FROM quota_reservations r WHERE r.user_id = k.user_id AND r.created_at >= ? AND r.created_at < ?
 AND r.amount > 0 AND ` + Live + `)) LIMIT 1`
