package quota_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/caoergou/tollarch/internal/quota"
)

func TestTheHighestLimitOfSeveralGroups(t *testing.T) {
	month, day := quota.Monthly, quota.Daily
	of := func(group string, period quota.Period, currency string, amount int64) quota.Limit {
		return quota.Limit{Source: group, Period: period, Currency: currency, Amount: amount}
	}
	rates := map[string]float64{"CNY": 0.125, "JPY": 0.01}
	for _, tc := range []struct {
		name     string
		rates    map[string]float64
		limits   []quota.Limit
		want     []string
		compared bool
	}{
		{"one currency", rates, []quota.Limit{of("a", month, "USD", 5), of("b", month, "USD", 9)}, []string{"b monthly 9 USD"}, true},
		{"one currency without a rate", nil, []quota.Limit{of("a", month, "CNY", 5), of("b", month, "CNY", 9)}, []string{"b monthly 9 CNY"}, true},
		{"the other currency is worth more", rates, []quota.Limit{of("a", month, "CNY", 80), of("b", month, "USD", 11)}, []string{"b monthly 11 USD"}, true},
		{"the larger number is worth less", rates, []quota.Limit{of("a", month, "CNY", 80), of("b", month, "USD", 9)}, []string{"a monthly 80 CNY"}, true},
		{"a difference below one unit", rates, []quota.Limit{of("a", month, "USD", 1), of("b", month, "CNY", 9)}, []string{"b monthly 9 CNY"}, true},
		{"three currencies", rates, []quota.Limit{of("a", month, "CNY", 80), of("b", month, "USD", 9), of("c", month, "JPY", 1001)}, []string{"c monthly 1001 JPY"}, true},
		{"equal amounts name the first group", rates, []quota.Limit{of("b", month, "USD", 10), of("a", month, "CNY", 80)}, []string{"a monthly 80 CNY"}, true},
		{"each period on its own", rates, []quota.Limit{of("a", month, "CNY", 80), of("b", month, "USD", 9), of("a", day, "CNY", 8), of("b", day, "USD", 2)},
			[]string{"b daily 2 USD", "a monthly 80 CNY"}, true},
		{"a period of one group", rates, []quota.Limit{of("a", month, "CNY", 80), of("b", day, "USD", 2)}, []string{"b daily 2 USD", "a monthly 80 CNY"}, true},
		{"all amounts of one group apply", rates, []quota.Limit{of("a", month, "CNY", 80), of("a", month, "USD", 5)}, []string{"a monthly 80 CNY", "a monthly 5 USD"}, true},
		{"a group allows its lowest amount", rates, []quota.Limit{of("a", month, "CNY", 800), of("a", month, "USD", 5), of("b", month, "CNY", 48)}, []string{"b monthly 48 CNY"}, true},
		{"the winner keeps all its amounts", rates, []quota.Limit{of("a", month, "CNY", 80), of("a", month, "USD", 9), of("b", month, "CNY", 56)}, []string{"a monthly 80 CNY", "a monthly 9 USD"}, true},
		{"a paused group", rates, []quota.Limit{of("a", month, "USD", 0), of("b", month, "CNY", 1)}, []string{"b monthly 1 CNY"}, true},
		{"two paused groups", rates, []quota.Limit{of("a", month, "USD", 0), of("b", month, "CNY", 0)}, []string{"a monthly 0 USD"}, true},
		{"a missing rate", map[string]float64{"JPY": 0.01}, []quota.Limit{of("a", month, "CNY", 80), of("b", month, "USD", 9), of("b", month, "CNY", 7)}, []string{"a monthly 80 CNY", "b monthly 9 USD"}, false},
		{"an invalid rate", map[string]float64{"CNY": 0}, []quota.Limit{of("a", month, "CNY", 80), of("b", month, "USD", 9)}, []string{"a monthly 80 CNY", "b monthly 9 USD"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for range 5 { // the result never depends on the order of the groups
				tc.limits = append(tc.limits[1:], tc.limits[0])
				var got []string
				for _, l := range quota.Effective(tc.rates, tc.limits, nil) {
					if l.Layer != quota.LayerGroup {
						t.Errorf("layer %q", l.Layer)
					}
					got = append(got, fmt.Sprintf("%s %s %d %s", l.Source, l.Period, l.Amount, l.Currency))
				}
				if !slices.Equal(got, tc.want) {
					t.Fatalf("got %v, want %v", got, tc.want)
				}
				monthly := slices.DeleteFunc(slices.Clone(tc.limits), func(l quota.Limit) bool { return l.Period != month })
				if _, compared := quota.WidestGroup(monthly, tc.rates); compared != tc.compared {
					t.Fatalf("compared = %v", compared)
				}
			}
		})
	}
}
