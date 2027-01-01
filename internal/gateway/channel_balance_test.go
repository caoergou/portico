package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/provider"
)

func TestDeepSeekBalanceUsesChannelCredentialAndOfficialEndpoint(t *testing.T) {
	c := testChannel("https://api.deepseek.com/anthropic")
	c.BaseURL = "https://api.deepseek.com/anthropic"
	t.Setenv(c.CredentialEnv, "balance-test-key")
	for _, tc := range []struct {
		name  string
		code  int
		raw   string
		known bool
	}{
		{"known", 200, `{"is_available":false,"balance_infos":[{"currency":"CNY","total_balance":"0.00"},{"currency":"USD","total_balance":"-0.003"}]}`, true},
		{"expired", 401, `{"error":{"message":"balance-test-key"}}`, false},
		{"redirect", 302, "", false},
		{"empty balances", 200, `{"is_available":true,"balance_infos":[]}`, false},
		{"missing availability", 200, `{"balance_infos":[{"currency":"USD","total_balance":"4.23"}]}`, false},
		{"invalid decimal", 200, `{"is_available":false,"balance_infos":[{"currency":"CNY","total_balance":"balance-test-key"}]}`, false},
		{"malformed", 200, "balance-test-key", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := c.checkBalance(context.Background(), func(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
				deadline, ok := req.Context().Deadline()
				if !ok || time.Until(deadline) > 8*time.Second || m.ID != "channel-east" || req.Method != "GET" || req.URL.String() != "https://api.deepseek.com/user/balance" || req.Header.Get("Authorization") != "Bearer balance-test-key" {
					t.Fatal("incorrect credential/account/endpoint/timeout")
				}
				return &http.Response{StatusCode: tc.code, Body: io.NopCloser(strings.NewReader(tc.raw))}, nil
			})
			b, _ := json.Marshal(got)
			if (got.Status == "known") != tc.known || got.AsOf.IsZero() || strings.Contains(string(b), "balance-test-key") {
				t.Fatal("unexpected result or upstream details leaked")
			}
			if tc.known && (got.Available == nil || *got.Available || len(got.Balances) != 2 || got.Balances[0].Balance != "0.00" || got.Balances[1].Balance != "-0.003") {
				t.Fatal("lost precise balances or explicit false availability")
			}
			if !tc.known && (got.Available != nil || len(got.Balances) > 0) {
				t.Fatal("invented balances or available=false on unknown account")
			}
		})
	}
	for _, base := range []string{"http://api.deepseek.com", "https://api.deepseek.com.evil.example", "https://example.com", "https://api.deepseek.com:8443", "https://someone@api.deepseek.com", "https://api.deepseek.com?key=unrelated"} {
		c.BaseURL = base
		result := c.checkBalance(context.Background(), func(*manifest.Manifest, *http.Request) (*http.Response, error) {
			t.Fatal("unsupported channel made a request")
			return nil, nil
		})
		if result.Status != "unknown" {
			t.Fatal("unsupported host accepted")
		}
	}
	c.BaseURL = "https://api.deepseek.com"
	got := c.checkBalance(context.Background(), func(*manifest.Manifest, *http.Request) (*http.Response, error) {
		return nil, errors.New("sensitive transport error")
	})
	if strings.Contains(got.Reason, "sensitive") || got.Status != "unknown" {
		t.Fatal("transport error not sanitized")
	}
}

func TestBalanceAdminActionNeverTouchesRoutingOrLedger(t *testing.T) {
	e := setup(t)
	c := testChannel("https://example.invalid")
	c.Enabled = false
	c.CredentialEnv = ""
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	act := func(key, contentType string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/admin/api/channels/east/balance", nil)
		r.Header.Set("Authorization", "Bearer "+key)
		r.Header.Set("Content-Type", contentType)
		w := httptest.NewRecorder()
		e.requestHandler().ServeHTTP(w, r)
		return w
	}
	if w := act("kb", "application/json"); w.Code != 403 {
		t.Fatalf("member: %d", w.Code)
	}
	if w := act("ka", "text/plain"); w.Code != 415 {
		t.Fatalf("content type: %d", w.Code)
	}
	w := act("ka", "application/json")
	var result provider.BalanceResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result.Status != "unknown" || !strings.Contains(w.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("admin check: %d", w.Code)
	}
	e.g.Bus.Wait()
	if len(mustLedgerRecent(t, e.g.Ledger, "", 10)) != 0 || e.g.channels.snapshot()[0].Enabled {
		t.Fatal("balance check altered published state or ledger")
	}
}
