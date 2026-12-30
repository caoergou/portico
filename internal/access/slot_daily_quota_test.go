package access

import (
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestSlotDailyQuotaContinuity(t *testing.T) {
	const old, next, all = "model:managed/alpha", "model:managed/beta", "model:managed/*"
	for _, tc := range []struct {
		name  string
		match string
		n     float64
		dim   string
		want  bool
	}{
		{"lower secondary ignored", next, 9, "input_tokens", true},
		{"equal alternate counter", next, 10, "input_tokens", false},
		{"ambiguous prior", old, 10, "input_tokens", false},
		{"higher ceiling", next, 11, "input_tokens", false},
		{"lost allowance", old, 11, "input_tokens", false},
		{"extra dimension", next, 1, "output_tokens", true},
		{"same pattern through two groups", all, 10, "input_tokens", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := New(&config.Config{Groups: map[string]config.Group{
				"all":   {Quota: map[string]map[string]float64{all: {"input_tokens": 10}}},
				"extra": {Quota: map[string]map[string]float64{tc.match: {tc.dim: tc.n}}},
			}})
			for _, groups := range [][]string{{"all", "extra"}, {"extra", "all"}} {
				p := &Principal{User: "bob", Groups: groups}
				if s.KeepsDailyQuotas(p, old, next) != tc.want || !s.KeepsDailyQuotas(p, old, old) {
					t.Fatal("counter decision differs for", groups)
				}
			}
		})
	}
}
