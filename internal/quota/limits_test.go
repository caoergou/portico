package quota

import "testing"

func TestWidestGroupIgnoresPausedCurrencies(t *testing.T) {
	for _, tc := range []struct {
		paused []Limit
		active Limit
	}{
		{[]Limit{{Currency: "CNY"}, {Currency: "USD"}}, Limit{Currency: "USD", Amount: 50}},
		{[]Limit{{Currency: "USD"}}, Limit{Currency: "CNY", Amount: 100}},
		{[]Limit{{Currency: "USD"}, {Currency: "EUR", Amount: 100}}, Limit{Currency: "USD", Amount: 50}},
	} {
		for i := range tc.paused {
			tc.paused[i].Source = "a"
		}
		tc.active.Source = "b"
		got, ok := WidestGroup(append(tc.paused, tc.active), nil)
		if !ok || len(got) != 1 || got[0] != tc.active {
			t.Errorf("%v: got %v, compared %v", tc, got, ok)
		}
	}
}
