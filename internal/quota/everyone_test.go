package quota_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/quota"
)

func TestLimitOrderPerPeriod(t *testing.T) {
	usd := func(p quota.Period, amount int64) quota.Limit {
		return quota.Limit{Currency: "USD", Period: p, Amount: amount}
	}
	free := func(p quota.Period) quota.Limit { return quota.Limit{Period: p, Unlimited: true} }
	day, week, month := quota.Daily, quota.Weekly, quota.Monthly
	for _, tc := range []struct {
		name                    string
		person, group, everyone []quota.Limit
		want                    []string
	}{
		{"nothing set", nil, nil, nil, nil},
		{"default only", nil, nil, []quota.Limit{usd(month, 10)}, []string{"everyone monthly 10 USD"}},
		{"group higher", nil, []quota.Limit{usd(month, 90)}, []quota.Limit{usd(month, 10)}, []string{"group monthly 90 USD"}},
		{"group lower", nil, []quota.Limit{usd(month, 1)}, []quota.Limit{usd(month, 10)}, []string{"group monthly 1 USD"}},
		{"group in another currency", nil, []quota.Limit{{Currency: "CNY", Period: month, Amount: 1}}, []quota.Limit{usd(month, 10)}, []string{"group monthly 1 CNY"}},
		{"person higher", []quota.Limit{usd(month, 90)}, nil, []quota.Limit{usd(month, 10)}, []string{"person monthly 90 USD"}},
		{"person lower", []quota.Limit{usd(month, 1)}, []quota.Limit{usd(month, 5)}, []quota.Limit{usd(month, 10)}, []string{"person monthly 1 USD"}},
		{"each period on its own", []quota.Limit{usd(day, 1)}, []quota.Limit{usd(week, 2)}, []quota.Limit{usd(day, 7), usd(week, 8), usd(month, 9)},
			[]string{"person daily 1 USD", "everyone monthly 9 USD", "group weekly 2 USD"}},
		{"no limit is a choice", []quota.Limit{free(month)}, []quota.Limit{usd(month, 5)}, []quota.Limit{usd(month, 10), usd(day, 3)}, []string{"everyone daily 3 USD"}},
		{"paused stays paused", []quota.Limit{usd(month, 0)}, nil, []quota.Limit{usd(month, 10)}, []string{"person monthly 0 USD"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			for _, l := range quota.Effective(nil, tc.group, tc.person, tc.everyone...) {
				got = append(got, fmt.Sprintf("%s %s %d %s", l.Layer, l.Period, l.Amount, l.Currency))
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
