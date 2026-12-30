package gateway

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/meter"
)

// The charge is settled whatever happens to the text beside it.
func TestSettlementSurvivesAFailedTextWrite(t *testing.T) {
	run := func(t *testing.T, e *env, breakWrites string) {
		logs := captureLogs(t)
		ledger := e.g.Ledger
		if err := e.g.Access.Store().WithTx(t.Context(), func(tx *sql.Tx) error {
			_, err := tx.ExecContext(context.Background(), breakWrites)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		id, err := ledger.BeginAttempt(t.Context(), meter.AttemptIntent{RequestID: "r-money", UserID: "bob", Capability: "model:x", CreatedAt: time.Now()})
		if err != nil {
			t.Fatal(err)
		}
		cost := int64(4200)
		text := &meter.AttemptExchange{Reply: &meter.WireText{Start: "HTTP/1.1 400 Bad Request", Body: "refused marker"}}
		if err := ledger.SettleAttempt(t.Context(), meter.AttemptSettlement{ID: id, Status: "ok", Microdollars: &cost, Currency: "USD", PriceSource: "rate_card",
			Attempts: []meter.Attempt{{ID: "m1", Status: "error", Exchange: text}}}); err != nil {
			t.Fatalf("the settlement failed: %v", err)
		}
		if err := ledger.Record(meter.Row{Time: time.Now(), RequestID: "r-row", User: "bob", Capability: "model:x", Status: "error",
			Attempts: []meter.Attempt{{ID: "m2", Status: "error", Exchange: text}}}); err != nil || ledger.WriteError() != nil {
			t.Fatalf("the row failed: %v %v", err, ledger.WriteError())
		}
		row, record := auditRecord(t, e, "r-money")
		if row.Status != "ok" || row.CostPending || row.Microdollars == nil || *row.Microdollars != cost || len(row.Attempts) != 1 || len(row.Exchanges) != 0 {
			t.Errorf("record = %s", record)
		}
		if n := strings.Count(logs.String(), "the provider reply of a failed call was not stored"); n != 2 || strings.Contains(logs.String(), "refused marker") {
			t.Errorf("%d log lines: %s", n, logs)
		}
		// A whole request goes the same way.
		upstreamAt(t, e, "east", "openai-chat", 0, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"refused marker"}}`)
		})
		w := pinCall(e, "kb", "/v1/chat/completions", `{"model":"team-code","messages":[{"role":"user","content":"hi"}]}`, nil)
		row, record = auditRecord(t, e, w.Header().Get("X-Tollarch-Request-Id"))
		if row.Status != "error" || len(row.Attempts) != 1 || row.Attempts[0].HTTPStatus != 400 || len(row.Exchanges) != 0 {
			t.Errorf("record = %s", record)
		}
	}
	t.Run("SQLite", func(t *testing.T) {
		e, _ := storedEnv(t)
		run(t, e, `CREATE TRIGGER broken BEFORE INSERT ON attempt_exchanges BEGIN SELECT RAISE(ABORT, 'disk trouble'); END`)
	})
	t.Run("PostgreSQL", func(t *testing.T) {
		e := postgresFixture(t, postgresTestDSN(t))
		if err := e.g.Ledger.AttachStore(e.g.Access.Store()); err != nil {
			t.Fatal(err)
		}
		run(t, e, `ALTER TABLE attempt_exchanges ADD CONSTRAINT broken CHECK (attempt_id = 'never')`)
	})
}

// Header values are the provider's too, also those of a call that succeeded.
func TestReplyHeadersNeverRepeatTheMember(t *testing.T) {
	for name, status := range map[string]int{"failed": 400, "succeeded": 200} {
		t.Run(name, func(t *testing.T) {
			logs := captureLogs(t)
			e, disk := storedEnv(t)
			upstreamAt(t, e, "east", "openai-chat", 0, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json; note=zebra")
				w.Header().Set("Retry-After", "orchid 7741")
				w.Header().Set("X-Request-Id", "req-zebra-quartz")
				w.WriteHeader(status)
				fmt.Fprint(w, `{"id":"c","object":"chat.completion","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":7,"completion_tokens":3}}`)
			})
			w := pinCall(e, "kb", "/v1/chat/completions", markedRequests["openai-chat"].body, nil)
			_, record := auditRecord(t, e, w.Header().Get("X-Tollarch-Request-Id"))
			for place, content := range map[string]string{"record": record, "database": disk(), "log": logs.String()} {
				for _, marker := range markers {
					if strings.Contains(content, marker) {
						t.Errorf("%q is in the %s", marker, place)
					}
				}
			}
		})
	}
}
