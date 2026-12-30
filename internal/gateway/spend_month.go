package gateway

import (
	"context"
	"log/slog"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// spendMonth is the month in which every page counts what a member spent. It is
// the month of the limits, so that an amount can be compared with a limit.
type spendMonth struct {
	meter.Period
	Name string // as in 2026-12
	Zone string // the time zone that decides when the month starts
	// Carried reports a month that does not start with its first day, because the
	// time zone changed: the limits then keep the start they had.
	Carried bool
}

// nameStart adds month_start to an answer that names the month, when the name
// alone would be wrong.
func (m spendMonth) nameStart(answer map[string]any) {
	if m.Carried {
		answer["month_start"] = m.From
	}
}

// spendMonthAt is the month at now. While the settings cannot be read it is the
// UTC month, and Zone says so.
func (g *Gateway) spendMonthAt(ctx context.Context, now time.Time) spendMonth {
	settings := storedQuotaSettings{}
	read := func(tx access.QuotaTx) (err error) {
		settings, _, err = g.readQuotaSettings(ctx, tx)
		return err
	}
	var err error
	if store := g.quotaRepo(); store != nil {
		err = store.WithQuotaRead(ctx, read)
	} else {
		err = read(nil)
	}
	calendar := quota.Calendar{Location: time.UTC}
	zone := "UTC"
	if err == nil {
		var set quota.Calendar
		if set, err = settings.calendar(); err == nil {
			calendar, zone = set, settings.Timezone
		}
	}
	if err != nil {
		slog.Error("could not read the time zone of the limits, counting the UTC month", "error", err)
	}
	from, to := calendar.Window(now, quota.Monthly)
	firstDay, _ := quota.Window(now, calendar.Location, quota.Monthly)
	return spendMonth{meter.Period{From: from.UTC(), To: to.UTC()}, now.In(calendar.Location).Format("2006-01"), zone, !from.Equal(firstDay)}
}

func (m spendMonth) contains(at time.Time) bool { return !at.Before(m.From) && at.Before(m.To) }

// memberSpend is what one member spent this month.
func (g *Gateway) memberSpend(ctx context.Context, user string, month spendMonth) (meter.Spend, error) {
	months, err := g.Ledger.SpendByUser(ctx, user, month.Period)
	if err != nil {
		return meter.Spend{}, err
	}
	return months[0][user], nil
}

// memberMonth is one member in the month of the limits, as Members and Overview
// show it.
type memberMonth struct {
	spend   meter.Spend
	unknown int // requests with an unknown cost, tests left out
	policy  listedPolicy
	limits  memberLimits
}

// memberMonths reads the month of every listed person at once.
func (g *Gateway) memberMonths(ctx context.Context, people []access.Person, month spendMonth, now time.Time) (map[string]memberMonth, error) {
	return g.principalMonths(ctx, people, month, now, "")
}

func (g *Gateway) principalMonths(ctx context.Context, people []access.Person, month spendMonth, now time.Time, kind string) (map[string]memberMonth, error) {
	// Include settled token charges with an excluded search fee.
	unknown := map[string]int{}
	if err := g.Ledger.EachCost(ctx, meter.UsageFilter{From: month.From, To: month.To, Personal: true, Unsettled: true}, false, func(r meter.Row) {
		unknown[r.User] += requestCost(r).PendingCostRows
	}); err != nil {
		return nil, err
	}
	policies := g.readPrincipalPolicies(ctx, people, kind)
	limits, err := g.listMemberLimits(ctx, people, policies, now)
	if err != nil {
		return nil, err
	}
	var shown []*portalSpendLimit
	for _, member := range limits {
		for i := range member.rows {
			shown = append(shown, &member.rows[i].portalSpendLimit)
		}
	}
	spending, err := g.addNotCounted(ctx, "", month, shown...)
	if err != nil {
		return nil, err
	}
	out := make(map[string]memberMonth, len(people))
	for _, p := range people {
		out[p.User] = memberMonth{spending[p.User], unknown[p.User], policies[p.User], limits[p.User]}
	}
	return out, nil
}

// addNotCounted says beside each limit of one person what they spent in its
// period that does not count toward it, and returns what each person spent this
// month. One read serves all limits. An empty user stands for everyone.
func (g *Gateway) addNotCounted(ctx context.Context, user string, month spendMonth, limits ...*portalSpendLimit) (map[string]meter.Spend, error) {
	periods := []meter.Period{month.Period}
	at := map[limitPeriod]int{{month.From, month.To}: 0}
	for _, l := range limits {
		if period := periodOf(l); l.ofOnePerson() && !hasPeriod(at, period) {
			at[period] = len(periods)
			periods = append(periods, meter.Period{From: period.from, To: period.to})
		}
	}
	spent, err := g.Ledger.SpendByUser(ctx, user, periods...)
	if err != nil {
		return nil, err
	}
	for _, l := range limits {
		if !l.ofOnePerson() {
			continue
		}
		l.NotCounted = nil
		for currency, amount := range spent[at[periodOf(l)]][l.members[0]].NotCounted.Cost() {
			if amount > 0 {
				if l.NotCounted == nil {
					l.NotCounted = map[string]float64{}
				}
				l.NotCounted[currency] = amount
			}
		}
	}
	return spent[0], nil
}

func hasPeriod(at map[limitPeriod]int, period limitPeriod) bool {
	_, ok := at[period]
	return ok
}

// ofOnePerson reports a limit on what one person spends in a period. A shared
// limit counts a whole group, and the limit of a key its whole life.
func (l *portalSpendLimit) ofOnePerson() bool {
	return l.Layer != "group_pool" && l.Layer != "key" && len(l.members) == 1
}
