package quota

import (
	"errors"
	"math"
	"math/big"
	"strconv"

	"github.com/caoergou/tollarch/internal/pricing"
)

var ErrMissingExchangeRate = errors.New("no configured exchange rate for this budget")

type MissingExchangeRate struct{ Currency string }

func (*MissingExchangeRate) Error() string { return ErrMissingExchangeRate.Error() }
func (*MissingExchangeRate) Unwrap() error { return ErrMissingExchangeRate }

// Convert rounds up for quota checks; ledger and hold rows keep original amounts.
// Zero is zero in every currency, so it needs no rate.
func Convert(amount int64, from, to string, rates map[string]float64) (int64, error) {
	if from == to || amount == 0 {
		return amount, nil
	}
	converted, err := exchange(amount, from, to, rates)
	if err != nil {
		return 0, err
	}
	var quotient, rem big.Int
	quotient.QuoRem(converted.Num(), converted.Denom(), &rem)
	if rem.Sign() > 0 {
		quotient.Add(&quotient, big.NewInt(1))
	}
	if !quotient.IsInt64() {
		return 0, ErrNoBound
	}
	return quotient.Int64(), nil
}

// RateMissing reports whether a limit in currency cannot count what a request
// costs at these prices, because no rate is configured. Prices of zero need none.
func RateMissing(r pricing.ResolvedRates, currency string, rates map[string]float64) bool {
	// A long prompt reaches every context tier.
	amount, err := ManagedAmount(r, math.MaxInt32, 1, 1)
	return !(err == nil && amount == 0) && noRate(r.Currency, currency, rates)
}

// StaticRateMissing is RateMissing for the prices of a configured model.
func StaticRateMissing(prices map[string]float64, from, to string, rates map[string]float64) bool {
	amount, err := StaticAmount(prices, math.MaxInt32, 1, 1)
	return !(err == nil && amount == 0) && noRate(from, to, rates)
}

func noRate(from, to string, rates map[string]float64) bool {
	_, err := Convert(1, from, to, rates)
	return errors.Is(err, ErrMissingExchangeRate)
}

// Settle converts a native cost to USD, rounded half up, for the ledger.
//
// bps is the rate in the ledger's unit: USD per unit of currency times 10000. It
// holds four decimals, which is too coarse for a rate such as 0.13895, so the USD
// amount always comes from the exact configured rate and bps is only its record.
func Settle(native int64, currency string, rates map[string]float64) (usd, bps int64, err error) {
	if currency == "USD" {
		return native, 10000, nil
	}
	amount, err := exchange(native, currency, "USD", rates)
	if err != nil {
		return 0, 0, err
	}
	rate, err := exchange(10000, currency, "USD", rates)
	if err != nil {
		return 0, 0, err
	}
	usd, okAmount := halfUp(amount)
	bps, okRate := halfUp(rate)
	if !okAmount || !okRate {
		return 0, 0, ErrNoBound
	}
	// The ledger reads a rate of 0 as "not recorded" and replaces it with 1.
	return usd, max(1, bps), nil
}

func halfUp(v *big.Rat) (int64, bool) {
	twice := new(big.Int).Lsh(v.Num(), 1)
	twice.Add(twice, v.Denom())
	twice.Quo(twice, new(big.Int).Lsh(v.Denom(), 1))
	return twice.Int64(), twice.IsInt64()
}

func exchange(amount int64, from, to string, rates map[string]float64) (*big.Rat, error) {
	rate := func(currency string) (*big.Rat, bool) {
		if currency == "USD" {
			return big.NewRat(1, 1), true
		}
		v := rates[currency]
		if !(v > 0) || math.IsInf(v, 0) {
			return nil, false
		}
		return new(big.Rat).SetString(strconv.FormatFloat(v, 'g', -1, 64))
	}
	fromRate, okFrom := rate(from)
	toRate, okTo := rate(to)
	if !okFrom {
		return nil, &MissingExchangeRate{Currency: from}
	}
	if !okTo {
		return nil, &MissingExchangeRate{Currency: to}
	}
	converted := new(big.Rat).Mul(big.NewRat(amount, 1), fromRate)
	return converted.Quo(converted, toRate), nil
}
