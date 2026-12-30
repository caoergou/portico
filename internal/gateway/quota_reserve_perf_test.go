package gateway

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/quota"
)

func reserveCandidate(e *env, currency string) candidate {
	c := candidate{id: "managed/sized", deploymentID: "sized", revision: 1, upstream: "sized",
		m: (&Channel{ID: "sized", Protocol: string(chatAPI), BaseURL: "https://gateway.example/v1"}).manifest()}
	if currency != "" {
		rate := int64(1_000_000)
		c.rateCard = &pricing.RateCard{Currency: currency, InputMicrodollarsPer1M: &rate, OutputMicrodollarsPer1M: &rate}
	}
	return c
}

func reserveDirect(e *env, user string, c candidate, body map[string]any) (*Call, error) {
	p, err := e.g.Access.PrincipalFor(user)
	if err != nil {
		return nil, err
	}
	q := &modelRequest{g: e.g, api: chatAPI, asked: "sized", body: body}
	call := &Call{RequestID: newID(), Principal: p, Capability: "model:" + c.id, Started: time.Now().UTC()}
	destination := e.g.describeDestination(c.m.Upstream.URL, c.upstream)
	return call, e.g.reserveModelAttempt(context.Background(), q, c, call, e.g.ratesForRequest(q, c, destination.CatalogID), destination, true)
}

func sizedBody(extra map[string]any) map[string]any {
	body := map[string]any{"model": "sized", "max_tokens": float64(64), "messages": []any{map[string]any{"role": "user", "content": "hi"}}}
	for k, v := range extra {
		body[k] = v
	}
	return body
}

// lockProbe asks for the write lock of the store while the request is encoded.
type lockProbe struct {
	e       *env
	encoded *int
	blocked *int
}

func (p lockProbe) MarshalJSON() ([]byte, error) {
	*p.encoded++
	free := make(chan struct{})
	go func() {
		_ = p.e.g.quotaRepo().WithQuotaTx(context.Background(), func(access.QuotaTx) error { return nil })
		close(free)
	}()
	select {
	case <-free:
	case <-time.After(3 * time.Second):
		*p.blocked++
	}
	return []byte(`"x"`), nil
}

// The larger a request, the longer it takes to size. Nobody else waits for that.
func TestRequestIsSizedOutsideTheWriteLock(t *testing.T) {
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000}]}`, 200)
	var encoded, blocked int
	call, err := reserveDirect(e, "bob", reserveCandidate(e, "USD"), sizedBody(map[string]any{"metadata": map[string]any{"probe": lockProbe{e, &encoded, &blocked}}}))
	if err != nil || !call.quotaHeld {
		t.Fatalf("held %v: %v", call.quotaHeld, err)
	}
	if encoded == 0 || blocked != 0 {
		t.Fatalf("encoded %d times, %d of them inside the transaction", encoded, blocked)
	}
}

// The size is known before the limits are read, so a request without one must
// still go out when no limit asks for it.
func TestOnlyALimitNeedsTheSizeOfARequest(t *testing.T) {
	requests := map[string]struct {
		currency string
		extra    map[string]any
		want     error
	}{
		"no price":        {"", nil, quota.ErrUnpriced},
		"a provider tool": {"USD", map[string]any{"web_search_options": map[string]any{}}, errProviderTool},
		"a bad count":     {"USD", map[string]any{"n": float64(0)}, quota.ErrNoBound},
	}
	pool := `{"name":"Eng","shared_pool_enabled":%t,"shared_pool_daily_micros":1000000}`
	budget := int64(1_000_000)
	for _, tc := range []struct {
		name    string
		set     func(t *testing.T, e *env)
		key     bool
		refused bool
	}{
		{name: "no limit"},
		{name: "a shared limit that is off", set: func(t *testing.T, e *env) {
			limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", fmt.Sprintf(pool, false), 200)
		}},
		{name: "an exempt model", key: true, set: func(t *testing.T, e *env) {
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000}]}`, 200)
			ctx := context.Background()
			if _, err := e.g.Access.SQLiteStore().UpdateSetting(ctx, quotaModel, "managed/sized", func(int64, func(any) error) (int64, any, access.AuditEvent, error) {
				return 0, true, access.AuditEvent{Actor: "alice", Action: "model.exempt", TargetKind: quotaModel, TargetID: "managed/sized"}, nil
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a limit of the member", refused: true, set: func(t *testing.T, e *env) {
			limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000}]}`, 200)
		}},
		{name: "an amount of the key", key: true, refused: true},
		{name: "a shared limit", refused: true, set: func(t *testing.T, e *env) {
			limitsRequest(t, e, "PUT", "/admin/api/budget-pools/eng", "alice", "", fmt.Sprintf(pool, true), 200)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := limitsFixture(t)
			if tc.set != nil {
				tc.set(t, e)
			}
			for name, request := range requests {
				c := reserveCandidate(e, request.currency)
				p, err := e.g.Access.PrincipalFor("bob")
				if err != nil {
					t.Fatal(err)
				}
				if tc.key {
					p.KeyID, p.KeySubBudgetMicros = "k", &budget
				}
				q := &modelRequest{g: e.g, api: chatAPI, asked: "sized", body: sizedBody(request.extra)}
				call := &Call{RequestID: newID(), Principal: p, Capability: "model:" + c.id, Started: time.Now().UTC()}
				err = e.g.reserveModelAttempt(context.Background(), q, c, call, e.g.ratesForRequest(q, c, ""), channelDestination{}, true)
				switch {
				case !tc.refused && (err != nil || call.quotaHeld):
					t.Errorf("%s: refused without a limit: held %v, %v", name, call.quotaHeld, err)
				case tc.refused && (call.quotaHeld || !errors.Is(err, request.want)):
					t.Errorf("%s: held %v, %v, want %v", name, call.quotaHeld, err, request.want)
				}
			}
		})
	}
}

// chargeMember writes one settled request of user.
func chargeMember(t *testing.T, e *env, user, key, currency string, micros int64) {
	t.Helper()
	ctx := context.Background()
	id, err := e.g.Ledger.BeginAttempt(ctx, meter.AttemptIntent{RequestID: newID(), UserID: user, KeyID: key, Capability: "model:echo", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.g.Ledger.SettleAttempt(ctx, meter.AttemptSettlement{ID: id, Status: "ok", Currency: currency, Microdollars: &micros, PriceSource: "rate_card"}); err != nil {
		t.Fatal(err)
	}
}

func checkSharedLimits(t *testing.T, e *env) {
	t.Helper()
	ctx := context.Background()
	setRates(t, e, 0, `{"CNY":0.14}`, "USD")
	for group, limit := range map[string]string{"eng": `"shared_pool_monthly_micros":1000,"shared_pool_daily_micros":100000`, "design": `"shared_pool_weekly_micros":3000`} {
		limitsRequest(t, e, "PUT", "/admin/api/budget-pools/"+group, "alice", "", `{"name":"`+group+`","shared_pool_enabled":true,`+limit+`}`, 200)
	}
	c := reserveCandidate(e, "USD")
	allowed := func(step, user string, want bool) {
		t.Helper()
		call, err := reserveDirect(e, user, c, sizedBody(nil))
		if (err == nil) != want || err != nil && !errors.Is(err, access.ErrBudget) {
			t.Fatalf("%s: %s: %v, want allowed %t", step, user, err, want)
		}
		if err == nil {
			if err := e.g.quotaRepo().WithQuotaTx(ctx, func(tx access.QuotaTx) error { return quota.ReleaseInTx(ctx, tx, call.RequestID) }); err != nil {
				t.Fatal(err)
			}
		}
	}
	allowed("nothing spent", "bob", true)
	for range 900 / 3 {
		if t.Failed() {
			return
		}
		chargeMember(t, e, "carol", "k", "CNY", 15) // 2.1 rounds up to 3 each: 900, or 630 if added up first
	}
	allowed("another group spent", "bob", true)

	if err := e.g.Access.SetGroupMembersBatch(ctx, "eng", []string{"bob", "carol"}); err != nil {
		t.Fatal(err)
	}
	allowed("carol joined", "bob", false)
	allowed("carol is in both groups", "carol", false)
	if err := e.g.Access.SetGroupMembersBatch(ctx, "eng", []string{"bob"}); err != nil {
		t.Fatal(err)
	}
	allowed("carol left", "bob", true)
	allowed("carol left", "carol", true)

	if err := e.g.quotaRepo().WithQuotaTx(ctx, func(tx access.QuotaTx) error {
		now := time.Now()
		spent, _, err := quota.SumKeySpendAndHoldsInTx(ctx, tx, "k", "carol", "", now, "CNY", nil)
		if err != nil || spent != 300*15 {
			t.Errorf("original amounts of the key: %d, %v", spent, err)
		}
		spent, _, err = quota.SumMembersWindowSpendAndHoldsInTx(ctx, tx, []string{"bob", "carol"}, "", now.Add(-time.Hour), now.Add(time.Hour), now, "USD", map[string]float64{"CNY": 0.14})
		if err != nil || spent != 900 {
			t.Errorf("converted amounts of the group: %d, %v", spent, err)
		}
		if _, _, err = quota.SumKeySpendAndHoldsInTx(ctx, tx, "k", "carol", "", now, "USD", nil); !errors.Is(err, quota.ErrMissingExchangeRate) {
			t.Errorf("without a rate: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Shared limits overlap, their members change between requests, and foreign
// amounts round up one by one.
func TestSharedLimitsFollowTheirMembers(t *testing.T) { checkSharedLimits(t, limitsFixture(t)) }

func TestPostgresSharedLimitsFollowTheirMembers(t *testing.T) {
	checkSharedLimits(t, postgresFixture(t, postgresTestDSN(t)))
}

// encodedAt notes when the request was last encoded, which ends its sizing.
type encodedAt struct{ at *time.Time }

func (e encodedAt) MarshalJSON() ([]byte, error) {
	*e.at = time.Now()
	return []byte(`"x"`), nil
}

// The log of this test shows how long a reservation takes after the sizing, which
// is about as long as it keeps the write lock, for small and large requests. Times
// are not asserted: they depend on the machine.
func TestReservationTimeBySize(t *testing.T) {
	e := limitsFixture(t)
	limitsRequest(t, e, "PUT", limitsMember+"bob", "alice", "", `{"revision":0,"limits":[{"period":"daily","currency":"USD","amount":1000000000}]}`, 200)
	c := reserveCandidate(e, "USD")
	for _, size := range []int{1 << 10, 1 << 20, 10 << 20} {
		var encoded time.Time
		body := sizedBody(map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": strings.Repeat("x", size)}},
			"metadata": map[string]any{"probe": encodedAt{&encoded}}, // encoded after the messages
		})
		var whole, rest []time.Duration
		for range 15 {
			start := time.Now()
			if _, err := reserveDirect(e, "bob", c, body); err != nil {
				t.Fatal(err)
			}
			whole, rest = append(whole, time.Since(start)), append(rest, time.Since(encoded))
		}
		slices.Sort(whole)
		slices.Sort(rest)
		t.Logf("%5d KiB: whole reservation %v, after sizing %v (medians)", size>>10, whole[7], rest[7])
	}
}
