package meter

import (
	"encoding/json"
	"testing"
)

func TestFundingDamageKeepsTheReceipt(t *testing.T) {
	const prefix = `[{"status":"error","failure_stage":"not_sent","funding":{"mode":"paygo"}},{"status":"ok","account_name":"historical","dims":[{"dim":"tokens","quantity":4}],"funding":`
	for _, bad := range []string{
		`{"mode":"subscription_quota"}`,
		`{"mode":"subscription_quota","subscription_id":"paygo"}`,
		`{"mode":"paygo","subscription_id":"sub_11111111111111111111111111111111"}`,
		`{"mode":"subscription_quota","subscription_id":"sub_11111111111111111111111111111111","metered_equivalent":"bad"}`,
		`{"mode":"subscription_quota","subscription_id":"sub_11111111111111111111111111111111","metered_equivalent":{"USD":-1}}`,
		`"broken"`,
	} {
		raw := prefix + bad + `}]`
		paid := int64(7500)
		r := EventRow(LedgerEvent{AttemptsJSON: raw, Microdollars: &paid, Currency: "USD", DimsJSON: `[{"dim":"tokens","quantity":4}]`})
		if r.Funding().Mode != "unknown" || len(r.Attempts) != 2 || r.Attempts[1].AccountName != "historical" || len(r.Attempts[1].Dims) != 1 || r.Attempts[1].Dims[0].Quantity != 4 || len(r.Dims) != 1 || r.CostSummary().Cost["USD"] != .0075 {
			t.Errorf("corrupt evidence lost receipt or changed source (%s), attempts=%d mode=%s", bad, len(r.Attempts), r.Funding().Mode)
		}
		for _, list := range [][]Attempt{r.Attempts, outlineAttempts([]byte(raw))} {
			if len(list) != 2 || list[1].Funding == nil || list[1].Funding.Mode != "unknown" || list[1].Funding.SubscriptionID != "" || len(list[1].Funding.MeteredEquivalent) != 0 {
				t.Errorf("invalid metadata reached detail or summary for %s", bad)
			}
		}
	}
}

func TestSubscriptionHistoryValidReference(t *testing.T) {
	const id = "sub_1234567890abcdef1234567890abcdef"
	ev := LedgerEvent{AttemptsJSON: `[{"status":"ok","funding":{"mode":"subscription_quota","subscription_id":"` + id + `","metered_equivalent":{"USD":0.01}}}]`}
	r := EventRow(ev)
	if r.Funding().Key() != id || r.Funding().MeteredEquivalent["USD"] != .01 {
		t.Fatal("lost valid evidence")
	}
	if _, err := json.Marshal(r.Attempts); err != nil {
		t.Fatal(err)
	}
}
