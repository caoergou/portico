// Package cost shares the settlement decision across ledger writers.
package cost

import "strings"

const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Currency accepts three ASCII letters padded only with ASCII spaces, like
// InvalidCurrencySQL. Validate before uppercasing so a Unicode letter cannot
// become a valid code. An empty result means the code is unusable.
func Currency(code string) string {
	code = strings.Trim(code, " ")
	if len(code) != 3 || strings.Trim(code, letters) != "" {
		return ""
	}
	return strings.ToUpper(code)
}

// SettlementCurrency preserves the legacy USD default for a missing ledger
// currency. Individual price dimensions never have that default.
func SettlementCurrency(code string) string {
	if strings.Trim(code, " ") == "" {
		return "USD"
	}
	return Currency(code)
}

// InvalidCurrencySQL applies the same rule to amounts recorded by older
// writers. Both SQLite and PostgreSQL accept a set of characters in TRIM.
const InvalidCurrencySQL = `(TRIM(currency) <> '' AND
	(LENGTH(TRIM(currency)) <> 3 OR TRIM(TRIM(currency), '` + letters + `') <> ''))`

func Resolve(status string, amount *int64, currency, source string, pending bool) (*int64, string, string, bool) {
	source = strings.TrimSpace(source)
	currency = SettlementCurrency(currency)
	if currency == "" || status == "unknown" || amount == nil || *amount < 0 || source == "unknown" || pending {
		return nil, "", "unknown", true
	}
	if source == "" {
		source = "rate_card"
	}
	value := *amount
	return &value, currency, source, false
}
