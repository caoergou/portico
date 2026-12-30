package gateway

import (
	"database/sql"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
)

func TestTokensOneRuleSettlement(t *testing.T) {
	st, err := access.OpenSQLiteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ledger, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatal(err)
	}
	defer ledger.Close()
	g := &Gateway{Ledger: ledger}

	// Provider adapters already filter bad counts. Exercise the settlement boundary directly.
	for _, tc := range []struct {
		id    string
		input float64
		want  sql.NullInt64
	}{
		{"fraction", 12.5, sql.NullInt64{}},
		{"negative", -1, sql.NullInt64{}},
		{"inexact", 1<<53 + 1, sql.NullInt64{}},
		{"zero", 0, sql.NullInt64{Valid: true}},
		{"maximum", 1<<53 - 1, sql.NullInt64{Int64: 1<<53 - 1, Valid: true}},
	} {
		id, err := ledger.BeginAttempt(t.Context(), meter.AttemptIntent{
			RequestID: tc.id, UserID: "alice", KeyID: "key-a", ChannelID: "initial",
		})
		if err != nil {
			t.Fatal(err)
		}
		dims := []meter.Dim{
			{Dim: "input_tokens", Quantity: tc.input},
			{Dim: "output_tokens", Quantity: 3},
			{Dim: "output_tokens", Quantity: -1},
			{Dim: "cache_read_tokens", Quantity: 0},
			{Dim: "cache_write_tokens", Quantity: 4},
		}
		call := &Call{RequestID: tc.id, ledgerIntentID: id, Started: time.Now(), Dims: dims,
			Attempts: []meter.Attempt{{ConnectionID: "served", DeploymentID: "dep", Dims: dims}}}
		amount := int64(37)
		g.settleCallAttempt(t.Context(), nil, call, 200, &amount, "USD", "rate_card", false, false, nil)

		var in sql.NullInt64
		var out, read, write int64
		err = st.DB().QueryRow(`SELECT input_tokens, output_tokens, cache_read_tokens, cache_write_tokens
			FROM ledger_events WHERE id=? AND status='ok' AND user_id='alice' AND key_id='key-a'
			AND channel_id='served' AND deployment_id='dep' AND microdollars=37
			AND currency='USD' AND price_source='rate_card' AND cost_pending=0`, id).Scan(&in, &out, &read, &write)
		if err != nil || in != tc.want || out != 3 || read != 0 || write != 4 {
			t.Errorf("%s: settled tokens (%v, %d, %d, %d), want (%v, 3, 0, 4), err=%v", tc.id, in, out, read, write, tc.want, err)
		}
	}
}
