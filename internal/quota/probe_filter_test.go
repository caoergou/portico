package quota

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/db"
	"github.com/caoergou/tollarch/internal/meter"
	_ "github.com/jackc/pgx/v5/stdlib"
)

func postgresQuotaTestDSN(t *testing.T) string {
	t.Helper()
	admin := os.Getenv("TOLLARCH_TEST_POSTGRES_URL")
	if admin == "" {
		t.Skip("set TOLLARCH_TEST_POSTGRES_URL to run PostgreSQL integration tests")
	}
	var b [6]byte
	_, _ = rand.Read(b[:])
	name := "tollarch_qp_" + hex.EncodeToString(b[:])
	conn, err := sql.Open("pgx", admin)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.Exec("CREATE DATABASE " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if c, err := sql.Open("pgx", admin); err == nil {
			_, _ = c.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			_ = c.Close()
		}
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	return u.String()
}

// assertProbeExcludedFromScopedKeyAndPoolSums 验证 scoped-key 与组共享池配额求和在同币种、外币种及无汇率外币种路径下均排除 channel:probe/* 探针行。
func assertProbeExcludedFromScopedKeyAndPoolSums(t *testing.T, st *access.SQLiteStore, l *meter.Ledger) {
	t.Helper()
	ctx := t.Context()
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	start, end := at.Add(-time.Hour), at.Add(time.Hour)

	settleRow := func(reqID, userID, keyID, capability, currency string, micros int64) {
		t.Helper()
		id, err := l.BeginAttempt(ctx, meter.AttemptIntent{
			RequestID:  reqID,
			UserID:     userID,
			KeyID:      keyID,
			Capability: capability,
			CreatedAt:  at,
		})
		if err != nil {
			t.Fatalf("BeginAttempt(%s): %v", reqID, err)
		}
		if err := l.SettleAttempt(ctx, meter.AttemptSettlement{
			ID:           id,
			Status:       "ok",
			Currency:     currency,
			Microdollars: &micros,
			PriceSource:  "rate_card",
			SettledAt:    at,
		}); err != nil {
			t.Fatalf("SettleAttempt(%s): %v", reqID, err)
		}
	}

	// 正常成员消费：alice(k1) = 100 USD + 10 CNY(按 0.14 向上取整为 2 USD) = 102 USD；bob(k2) = 250 USD。
	settleRow("req-alice-usd", "alice", "k1", "model:echo", "USD", 100)
	settleRow("req-alice-cny", "alice", "k1", "model:echo", "CNY", 10)
	settleRow("req-bob-usd", "bob", "k2", "model:echo", "USD", 250)

	// 探针消费：涵盖同币种、有汇率外币种、无汇率外币种，均不得计入总额或触发缺汇率报错。
	settleRow("req-probe-usd", "alice", "k1", "channel:probe/east", "USD", 5000)
	settleRow("req-probe-cny", "alice", "k1", "channel:probe/west", "CNY", 5000)
	settleRow("req-probe-jpy", "alice", "k1", "channel:probe/unrated", "JPY", 5000)
	settleRow("req-probe-bob", "bob", "k2", "channel:probe/bob", "USD", 9000)

	// 正常在途预留仍须照常计入。
	if err := Reserve(ctx, st, "req-live-hold", "alice", "USD", 75, at, time.UTC, nil); err != nil {
		t.Fatalf("Reserve: %v", err)
	}

	rates := map[string]float64{"CNY": 0.14}
	if err := st.WithQuotaTx(ctx, func(qtx access.QuotaTx) error {
		spentK1, heldK1, err := SumKeySpendAndHoldsInTx(ctx, qtx, "k1", "alice", "", at, "USD", rates)
		if err != nil {
			t.Fatalf("SumKeySpendAndHoldsInTx(k1): %v", err)
		}
		if spentK1 != 102 || heldK1 != 75 {
			t.Fatalf("SumKeySpendAndHoldsInTx(k1) = (spent=%d, held=%d), want (102, 75)", spentK1, heldK1)
		}

		spentK2, heldK2, err := SumKeySpendAndHoldsInTx(ctx, qtx, "k2", "bob", "", at, "USD", rates)
		if err != nil {
			t.Fatalf("SumKeySpendAndHoldsInTx(k2): %v", err)
		}
		if spentK2 != 250 || heldK2 != 0 {
			t.Fatalf("SumKeySpendAndHoldsInTx(k2) = (spent=%d, held=%d), want (250, 0)", spentK2, heldK2)
		}

		spentPool, heldPool, err := SumMembersWindowSpendAndHoldsInTx(ctx, qtx, []string{"alice", "bob"}, "", start, end, at, "USD", rates)
		if err != nil {
			t.Fatalf("SumMembersWindowSpendAndHoldsInTx: %v", err)
		}
		if spentPool != 352 || heldPool != 75 {
			t.Fatalf("SumMembersWindowSpendAndHoldsInTx = (spent=%d, held=%d), want (352, 75)", spentPool, heldPool)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestScopedKeyAndPoolSumsExcludeProbesSQLite(t *testing.T) {
	st, l := boundStore(t)
	assertProbeExcludedFromScopedKeyAndPoolSums(t, st, l)
}

func TestPostgresScopedKeyAndPoolSumsExcludeProbes(t *testing.T) {
	dsn := postgresQuotaTestDSN(t)
	st, err := access.OpenPostgresStore(t.Context(), dsn, db.PGPoolConfig{})
	if err != nil {
		t.Fatalf("OpenPostgresStore: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	l, err := meter.NewWithStore(st)
	if err != nil {
		t.Fatalf("NewWithStore: %v", err)
	}
	assertProbeExcludedFromScopedKeyAndPoolSums(t, st, l)
}
