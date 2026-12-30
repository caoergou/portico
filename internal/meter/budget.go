package meter

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"math/big"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/quota/cost"
	"github.com/caoergou/tollarch/internal/quota/hold"
)

// SoftBudgetState identifies the threshold classification for a soft monthly budget.
type SoftBudgetState string

const (
	BudgetUnconfigured SoftBudgetState = "unconfigured"
	BudgetOK           SoftBudgetState = "ok"
	BudgetWarning80    SoftBudgetState = "warning_80"
	BudgetExceeded100  SoftBudgetState = "exceeded_100"
)

// SoftBudgetEvaluation reports threshold state as soft warning metadata only (v0.2 never blocks).
type SoftBudgetEvaluation struct {
	State                 SoftBudgetState `json:"state"`
	Mode                  string          `json:"mode"` // "soft"
	Currency              string          `json:"currency"`
	SpentMicrodollars     int64           `json:"spent_microdollars"`
	LimitMicrodollars     *int64          `json:"limit_microdollars,omitempty"`
	RemainingMicrodollars *int64          `json:"remaining_microdollars,omitempty"`
	PendingCostRows       int             `json:"pending_cost_rows"`
	SpentIsLowerBound     bool            `json:"spent_is_lower_bound,omitempty"`
	AlertTriggered        bool            `json:"alert_triggered"`
}

// SpendScope identifies the UTC month and optional attribution scope for microdollar spend queries.
type SpendScope struct {
	Month        string // UTC YYYY-MM; defaults to current UTC month when empty
	UserID       string
	DeploymentID string
	ChannelID    string
}

// MicrodollarSpend summarizes integer USD microdollar spend and pending reconciliation rows.
type MicrodollarSpend struct {
	Month             string `json:"month"`
	Currency          string `json:"currency"`
	SpentMicrodollars int64  `json:"spent_microdollars"`
	PendingCostRows   int    `json:"pending_cost_rows"`
	SettledRows       int    `json:"settled_rows"`
	SpentIsLowerBound bool   `json:"spent_is_lower_bound,omitempty"`
}

// EvaluateSoftBudget evaluates integer microdollar spend against an optional soft monthly limit.
// v0.2 budgets are soft reminders only and never block traffic.
func EvaluateSoftBudget(spentMicrodollars int64, limitMicrodollars *int64, pendingRows int) SoftBudgetEvaluation {
	if spentMicrodollars < 0 {
		spentMicrodollars = 0
	}
	if pendingRows < 0 {
		pendingRows = 0
	}
	eval := SoftBudgetEvaluation{
		State:             BudgetUnconfigured,
		Mode:              "soft",
		Currency:          "USD",
		SpentMicrodollars: spentMicrodollars,
		PendingCostRows:   pendingRows,
		SpentIsLowerBound: pendingRows > 0,
	}
	if limitMicrodollars == nil || *limitMicrodollars < 0 {
		return eval
	}
	limit := *limitMicrodollars
	limitCopy := limit
	rem := limit - spentMicrodollars
	if rem < 0 {
		rem = 0
	}
	eval.LimitMicrodollars = &limitCopy
	eval.RemainingMicrodollars = &rem

	if spentMicrodollars >= limit {
		eval.State = BudgetExceeded100
		eval.AlertTriggered = true
		return eval
	}

	lhs := new(big.Int).Mul(big.NewInt(spentMicrodollars), big.NewInt(5))
	rhs := new(big.Int).Mul(big.NewInt(limit), big.NewInt(4))
	if lhs.Cmp(rhs) >= 0 {
		eval.State = BudgetWarning80
		eval.AlertTriggered = true
		return eval
	}

	eval.State = BudgetOK
	return eval
}

// MonthlySpendMicrodollars sums settled USD microdollars for the requested UTC month and scope,
// strictly isolating non-USD rows (B5) and counting pending/unknown-cost rows as lower-bound markers.
// The spend of one user leaves out provider tests, which are a cost of the organization.
func (l *Ledger) MonthlySpendMicrodollars(ctx context.Context, scope SpendScope) (MicrodollarSpend, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	start, end, month, err := monthRangeUTC(scope.Month)
	if err != nil {
		return MicrodollarSpend{}, err
	}
	filter := UsageFilter{
		UserID:       scope.UserID,
		DeploymentID: scope.DeploymentID,
		ChannelID:    scope.ChannelID,
		From:         start,
		To:           end,
		Personal:     scope.UserID != "",
	}
	out := MicrodollarSpend{
		Month:    month,
		Currency: "USD",
	}
	if st := l.attachedStore(); st != nil {
		if err := addMicrodollarSpend(ctx, st, filter, &out); err != nil {
			return MicrodollarSpend{}, err
		}
		out.SpentIsLowerBound = out.PendingCostRows > 0
		return out, nil
	}
	events, err := l.QueryHistory(ctx, filter)
	if err != nil {
		return MicrodollarSpend{}, err
	}
	for _, ev := range events {
		if ev.Status == "pending" || ev.CostPending {
			out.PendingCostRows++
			continue
		}
		if ev.hasUnpricedSearch() {
			out.PendingCostRows++
		}
		if ev.Microdollars == nil || *ev.Microdollars < 0 || ev.PriceSource == "unknown" || !isUSD(ev.Currency) {
			continue
		}
		out.SettledRows++
		out.SpentMicrodollars = saturatingAddInt64(out.SpentMicrodollars, *ev.Microdollars)
	}
	out.SpentIsLowerBound = out.PendingCostRows > 0
	return out, nil
}

func isUSD(currency string) bool { return cost.SettlementCurrency(currency) == "USD" }

// halfSum splits an amount for a sum in SQL, see addMicrodollarSpend.
const halfSum = 1 << 32

func joinHalves(high, low int64) int64 {
	high += low / halfSum
	if high >= math.MaxInt64/halfSum+1 {
		return math.MaxInt64
	}
	return high*halfSum + low%halfSum
}

// addMicrodollarSpend adds up in the database, because this runs after every
// successful request of a member with a budget. Amounts are summed in two halves:
// a sum past int64 is an error in SQL and must saturate here.
func addMicrodollarSpend(ctx context.Context, st LedgerStore, filter UsageFilter, out *MicrodollarSpend) error {
	const (
		pending = unsettledCostSQL
		settled = hold.KnownSQL + ` AND microdollars >= 0`
	)
	conds, args := buildUsageFilterWhere(filter)
	// MAX finds a damaged amount: SQLite sorts text after every number, and the scan refuses it.
	q := db.Rebind(storeDialect(st), fmt.Sprintf(`SELECT currency, MAX(microdollars),
			SUM(CASE WHEN %[1]s THEN 1 ELSE 0 END), SUM(CASE WHEN %[2]s THEN 1 ELSE 0 END),
			SUM(CASE WHEN %[2]s THEN microdollars / %[3]d ELSE 0 END), SUM(CASE WHEN %[2]s THEN microdollars %% %[3]d ELSE 0 END)
		FROM ledger_events WHERE %[4]s GROUP BY currency`, pending, settled, int64(halfSum), strings.Join(conds, " AND ")))
	return readStore(ctx, st, q, args, func(rows *sql.Rows) error {
		for rows.Next() {
			var currency string
			var largest sql.NullInt64
			var pendingRows, settledRows int
			var high, low int64
			if err := rows.Scan(&currency, &largest, &pendingRows, &settledRows, &high, &low); err != nil {
				return err
			}
			out.PendingCostRows += pendingRows
			if !isUSD(currency) {
				continue
			}
			out.SettledRows += settledRows
			out.SpentMicrodollars = saturatingAddInt64(out.SpentMicrodollars, joinHalves(high, low))
		}
		return rows.Err()
	})
}

// UserMonthlyMicrodollars returns the UTC-month USD microdollar spend for one user.
func (l *Ledger) UserMonthlyMicrodollars(ctx context.Context, userID, month string) (MicrodollarSpend, error) {
	return l.MonthlySpendMicrodollars(ctx, SpendScope{Month: month, UserID: userID})
}

// DeploymentMonthlyMicrodollars returns the UTC-month USD microdollar spend for one deployment.
func (l *Ledger) DeploymentMonthlyMicrodollars(ctx context.Context, deploymentID, month string) (MicrodollarSpend, error) {
	return l.MonthlySpendMicrodollars(ctx, SpendScope{Month: month, DeploymentID: deploymentID})
}

// GlobalMonthlyMicrodollars returns the UTC-month USD microdollar spend across the whole workspace.
func (l *Ledger) GlobalMonthlyMicrodollars(ctx context.Context, month string) (MicrodollarSpend, error) {
	return l.MonthlySpendMicrodollars(ctx, SpendScope{Month: month})
}

// CheckSoftBudget combines MonthlySpendMicrodollars with EvaluateSoftBudget for one scope.
func (l *Ledger) CheckSoftBudget(ctx context.Context, scope SpendScope, limitMicrodollars *int64) (SoftBudgetEvaluation, error) {
	spend, err := l.MonthlySpendMicrodollars(ctx, scope)
	if err != nil {
		return SoftBudgetEvaluation{}, err
	}
	return EvaluateSoftBudget(spend.SpentMicrodollars, limitMicrodollars, spend.PendingCostRows), nil
}

func monthRangeUTC(month string) (time.Time, time.Time, string, error) {
	m := strings.TrimSpace(month)
	if m == "" {
		m = time.Now().UTC().Format("2006-01")
	}
	t, err := time.Parse("2006-01", m)
	if err != nil {
		return time.Time{}, time.Time{}, "", fmt.Errorf("invalid month %q: %w", month, err)
	}
	start := time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0), start.Format("2006-01"), nil
}

func saturatingAddInt64(a, b int64) int64 {
	if b > 0 && a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}
