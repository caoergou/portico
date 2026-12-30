package quota_test

import (
	"errors"
	"math"
	"testing"

	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func TestSettleUsesTheExactRate(t *testing.T) {
	for _, tc := range []struct {
		native    int64
		currency  string
		rate      float64
		usd, bps  int64
		wantError error
	}{
		{6_000_000, "CNY", 0.1389, 833_400, 1389, nil},
		{6_000_000, "CNY", 0.13895, 833_700, 1390, nil},
		{1_000_000_000_000, "VND", 0.00004, 40_000_000, 1, nil},
		{5, "CNY", 0.1, 1, 1000, nil}, // half rounds up
		{4, "CNY", 0.1, 0, 1000, nil},
		{0, "CNY", 0.14, 0, 1400, nil},
		{7, "USD", 0, 7, 10000, nil},
		{7, "CNY", 0, 0, 0, quota.ErrMissingExchangeRate},
		{math.MaxInt64, "KWD", 3.2, 0, 0, quota.ErrNoBound},
	} {
		usd, bps, err := quota.Settle(tc.native, tc.currency, map[string]float64{tc.currency: tc.rate})
		if usd != tc.usd || bps != tc.bps || !errors.Is(err, tc.wantError) {
			t.Errorf("%d %s at %v: got %d at %d, %v", tc.native, tc.currency, tc.rate, usd, bps, err)
		}
	}
}

func TestACostOfZeroNeedsNoRate(t *testing.T) {
	if got, err := quota.Convert(0, "CNY", "USD", nil); got != 0 || err != nil {
		t.Errorf("0 CNY without a rate: %d, %v", got, err)
	}
	if got, err := quota.Convert(1, "CNY", "USD", nil); got != 0 || !errors.Is(err, quota.ErrMissingExchangeRate) {
		t.Errorf("1 CNY without a rate: %d, %v", got, err)
	}

	price := func(currency string, input, output int64) pricing.ResolvedRates {
		return pricing.ResolvedRates{Source: pricing.SourceCatalog, Currency: currency, InputMicrodollarsPer1M: &input, OutputMicrodollarsPer1M: &output}
	}
	tiered, cached, one := price("CNY", 0, 0), price("CNY", 0, 0), int64(1)
	tiered.Tiers = []pricing.PriceTier{{AboveTokens: 200_000, InputMicrodollarsPer1M: &one, OutputMicrodollarsPer1M: &one}}
	cached.CacheWriteMicrodollarsPer1M = &one
	for name, tc := range map[string]struct {
		price   pricing.ResolvedRates
		limit   string
		rates   map[string]float64
		missing bool
	}{
		"a plan":                     {price("CNY", 0, 0), "USD", nil, false},
		"input alone costs":          {price("CNY", 1, 0), "USD", nil, true},
		"output alone costs":         {price("CNY", 0, 1), "USD", nil, true},
		"only a long prompt costs":   {tiered, "USD", nil, true},
		"only the cache costs":       {cached, "USD", nil, true},
		"with a rate":                {price("CNY", 1, 1), "USD", map[string]float64{"CNY": 0.14}, false},
		"the currency of the limit":  {price("CNY", 1, 1), "CNY", nil, false},
		"the limit has no rate":      {price("USD", 1, 1), "CNY", nil, true},
		"the largest possible price": {price("CNY", math.MaxInt64, math.MaxInt64), "USD", map[string]float64{"CNY": 0.14}, false},
	} {
		if got := quota.RateMissing(tc.price, tc.limit, tc.rates); got != tc.missing {
			t.Errorf("%s: %v, want %v", name, got, tc.missing)
		}
	}
}
