package gateway

import (
	"context"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/quota"
)

// nativeCost is the supplier's own amount and the rate that settled it.
type nativeCost struct {
	currency    string
	micros, bps int64
}

// displayCurrency tells the console how to show amounts. It never changes the ledger.
type displayCurrency struct {
	Display string             `json:"display"`
	Rates   map[string]float64 `json:"rates"`
}

func (g *Gateway) currentQuotaSettings(ctx context.Context) (settings quotaSettings, err error) {
	read := func(qtx access.QuotaTx) error {
		stored, _, err := g.readQuotaSettings(ctx, qtx)
		settings = stored.quotaSettings
		return err
	}
	if store := g.quotaRepo(); store != nil {
		return settings, store.WithQuotaRead(ctx, read)
	}
	return settings, read(nil)
}

// A hold without a rate is different from an attempt without a hold.
// Keep an empty snapshot in the first case, even if settings change later.
func holdRates(held bool, rates map[string]float64) map[string]float64 {
	if !held {
		return nil
	}
	snapshot := make(map[string]float64, len(rates))
	maps.Copy(snapshot, rates)
	return snapshot
}

// settleCurrency converts a priced attempt to USD at the hold's rate and
// keeps the supplier's amount on the call. Every ledger total is then in one
// currency and a later rate cannot change it. Without a rate the amount stays in
// its own currency, where totals keep it apart.
func (g *Gateway) settleCurrency(ctx context.Context, call *Call, dims []meter.Dim, micros *int64, currency string) ([]meter.Dim, *int64, string) {
	call.native = nativeCost{}
	if micros != nil {
		call.native = nativeCost{currency: currency, micros: *micros, bps: 10000}
	}
	foreign := func(d meter.Dim) bool { return d.Currency != "" && d.Currency != "USD" }
	if !slices.ContainsFunc(dims, foreign) {
		return dims, micros, currency
	}
	rates := call.holdRates
	if rates == nil {
		// Without a hold, use the rate at settlement even if the client is gone.
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		settings, err := g.currentQuotaSettings(ctx)
		if err != nil {
			slog.Error("exchange rate read failed", "request_id", call.RequestID)
			return dims, micros, currency
		}
		rates = settings.ExchangeRates
	}
	if micros != nil {
		usd, bps, err := quota.Settle(*micros, currency, rates)
		if err != nil {
			return dims, micros, currency
		}
		call.native.bps = bps
		micros, currency = &usd, "USD"
	}
	dims = slices.Clone(dims)
	for i, d := range dims {
		if rate := rates[d.Currency]; foreign(d) && rate > 0 {
			dims[i].Currency, dims[i].UnitPrice, dims[i].Cost = "USD", d.UnitPrice*rate, d.Cost*rate
		}
	}
	return dims, micros, currency
}

// dimsMicrosAndCurrency extracts the exact total micro-units and currency when every
// priced dimension on a non-model call is known and shares a single currency.
func dimsMicrosAndCurrency(dims []meter.Dim) (int64, string, bool) {
	var total float64
	var cur string
	var hasKnown bool
	for _, d := range dims {
		if d.PriceStatus == "unknown" {
			return 0, "", false
		}
		if d.Currency == "" {
			continue
		}
		c := strings.ToUpper(strings.TrimSpace(d.Currency))
		if cur != "" && cur != c {
			return 0, "", false
		}
		cur = c
		total += d.Cost
		hasKnown = true
	}
	if !hasKnown || cur == "" || math.IsNaN(total) || math.IsInf(total, 0) || total < 0 {
		return 0, "", false
	}
	return int64(math.Round(total * 1_000_000)), cur, true
}

func isThreeLetterCurrency(code string) bool {
	return len(code) == 3 && strings.Trim(code, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") == ""
}

func (g *Gateway) validateLimitCurrency(ctx context.Context, raw string, missingRateErr error) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return "USD", nil
	}
	if !isThreeLetterCurrency(code) {
		return "", badRequestHint("Use a three-letter uppercase currency code, such as USD or CNY.")
	}
	if code == "USD" {
		return "USD", nil
	}
	settings, err := g.currentQuotaSettings(ctx)
	if err != nil {
		return "", errLedgerUnavailable
	}
	if settings.ExchangeRates[code] <= 0 {
		return "", missingRateErr
	}
	return code, nil
}

// convertCostMapToCurrency converts known cost totals into target currency using rates.
// Amounts without a configured conversion rate are omitted so unconverted currencies are never summed.
func convertCostMapToCurrency(cost map[string]float64, target string, rates map[string]float64) float64 {
	var sum float64
	for cur, v := range cost {
		if v == 0 {
			continue
		}
		if cur == target {
			sum += v
			continue
		}
		usd := v
		if cur != "USD" {
			r := rates[cur]
			if r <= 0 {
				continue
			}
			usd = v * r
		}
		if target == "USD" {
			sum += usd
			continue
		}
		tr := rates[target]
		if tr <= 0 {
			continue
		}
		sum += usd / tr
	}
	return sum
}
