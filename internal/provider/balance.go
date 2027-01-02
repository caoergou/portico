package provider

import (
	"context"
	"github.com/caoergou/tollarch/internal/manifest"
	"net/http"
	"time"
)

type BalanceEntry struct {
	Currency string `json:"currency"`
	Balance  string `json:"balance"`
}

type BalanceResult struct {
	Status    string         `json:"status"`
	Available *bool          `json:"available,omitempty"`
	Balances  []BalanceEntry `json:"balances,omitempty"`
	AsOf      time.Time      `json:"as_of"`
	Reason    string         `json:"reason,omitempty"`
}

type Transport func(*manifest.Manifest, *http.Request) (*http.Response, error)
type accountBalance struct {
	host  string
	check func(context.Context, *manifest.Manifest, Transport, BalanceResult) BalanceResult
}

func CheckBalance(ctx context.Context, baseURL string, channel *manifest.Manifest, do Transport) BalanceResult {
	result := BalanceResult{Status: "unknown", AsOf: time.Now().UTC()}
	if channel.APIKeyEnv != nil {
		if err := CheckCredentialOrigin(*channel.APIKeyEnv, baseURL); err != nil {
			result.Reason = err.Error()
			return result
		}
	}
	p := balanceVendor(baseURL)
	if p == nil {
		result.Reason = "This channel has no supported provider balance API."
		return result
	}
	return p.balance.check(ctx, channel, do, result)
}
