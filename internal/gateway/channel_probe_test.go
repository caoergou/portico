package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
	"github.com/caoergou/tollarch/internal/pricing"
	"github.com/caoergou/tollarch/internal/seal"
)

func TestProbeStagedChannelWithAdminSession(t *testing.T) {
	for _, protocol := range []string{"openai-chat", "anthropic", "openai-responses"} {
		t.Run(protocol, func(t *testing.T) {
			const secret = "test-probe-upstream-only"
			t.Setenv("TOLLARCH_CHANNEL_KEY_EAST", secret)
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				var request struct {
					Model           string
					MaxTokens       int `json:"max_tokens"`
					MaxCompletion   int `json:"max_completion_tokens"`
					MaxOutputTokens int `json:"max_output_tokens"`
					Input           string
					Store           *bool
					Messages        []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Model != "deployment-v1" {
					t.Error("probe did not address the saved deployment")
				}
				if protocol == "openai-responses" {
					if r.URL.Path != "/v1/responses" || request.Input != "Reply with just OK." || request.MaxOutputTokens != 64 ||
						request.Store == nil || *request.Store || r.Header.Get("Authorization") != "Bearer "+secret {
						t.Error("invalid native Responses probe")
					}
					fmt.Fprint(w, `{"id":"resp1","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"private reply"}]}],"usage":{"input_tokens":8,"output_tokens":1}}`)
					return
				}
				if len(request.Messages) != 1 || request.Messages[0].Content != "Reply with just OK." {
					t.Error("probe did not send a fixed, bounded request")
				}
				// Messages requires max_tokens; Chat Completions must use max_completion_tokens (GPT-5 rejects max_tokens).
				if protocol == "anthropic" && request.MaxTokens != 64 {
					t.Error("Messages probe must bound output with max_tokens")
				}
				if protocol == "openai-chat" && (request.MaxCompletion != 64 || request.MaxTokens != 0) {
					t.Errorf("Chat probe must send only max_completion_tokens=64, got max_tokens=%d max_completion_tokens=%d", request.MaxTokens, request.MaxCompletion)
				}
				if protocol == "anthropic" {
					if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != secret || r.Header.Get("anthropic-version") == "" {
						t.Error("incorrect Messages endpoint or headers")
					}
					fmt.Fprint(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"private reply"}],"usage":{"input_tokens":8,"output_tokens":1}}`)
				} else {
					if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer "+secret {
						t.Error("incorrect Chat endpoint or headers")
					}
					fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"private reply"}}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`)
				}
			}))
			defer up.Close()
			e := setup(t)
			c := testChannel(up.URL)
			c.Enabled, c.Protocol = false, protocol
			if protocol == "anthropic" {
				c.BaseURL = up.URL
			}
			c.RateCard = &pricing.RateCard{Currency: "USD", InputMicrodollarsPer1M: new(int64(1_000_000)), OutputMicrodollarsPer1M: new(int64(4_000_000))}
			if _, err := e.g.saveChannel(c, true); err != nil {
				t.Fatal(err)
			}
			e.g.Cfg.Profile = "selfhost"
			e.g.Cfg.PublicURL = "http://example.test"
			mgr, err := auth.New(context.Background(), auth.Config{Issuer: "mock", PublicURL: "http://example.test"})
			if err != nil {
				t.Fatal(err)
			}
			e.g.Auth = mgr
			h := e.g.Handler()
			probe := func(user, key, contentType string) *httptest.ResponseRecorder {
				r := httptest.NewRequest("POST", "/admin/api/channels/east/probe", nil)
				r.Header.Set("Content-Type", contentType)
				if user != "" {
					r.Header.Set("Origin", "http://example.test")
					login := httptest.NewRecorder()
					setSession(e.g, login, user, time.Hour)
					r.AddCookie(login.Result().Cookies()[0])
				}
				if key != "" {
					r.Header.Set("Authorization", "Bearer "+key)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				e.g.Bus.Wait()
				return w
			}
			for _, tc := range []struct {
				user, key, media string
				status           int
			}{
				{"", "", "application/json", 401},
				{"bob", "", "application/json", 403},
				{"alice", "ka", "application/json", 403},
				{"alice", "", "text/plain", 415},
			} {
				if w := probe(tc.user, tc.key, tc.media); w.Code != tc.status {
					t.Fatalf("access boundary: got %d, want %d", w.Code, tc.status)
				}
			}
			result := probe("alice", "", "application/json")
			if result.Code != 200 || calls.Load() != 1 || strings.Contains(result.Body.String(), secret) ||
				strings.Contains(result.Body.String(), "private reply") {
				t.Fatalf("unexpected probe result or call count: %d, %d calls", result.Code, calls.Load())
			}
			var details struct {
				RequestID string `json:"request_id"`
				Revision  int
				Usage     map[string]float64
			}
			if err := json.Unmarshal(result.Body.Bytes(), &details); err != nil || details.RequestID == "" ||
				details.Revision != 1 || details.Usage["output_tokens"] != 1 {
				t.Fatalf("missing probe result: %s", result.Body)
			}
			if personal := mustLedgerRecent(t, e.g.Ledger, "alice", 2); len(personal) != 0 {
				t.Fatalf("a provider test is not personal usage: %+v", personal)
			}
			if spend, err := e.g.Ledger.MonthlySpend("alice", ""); err != nil || len(spend.Cost) != 0 || spend.PendingCostRows != 0 {
				t.Fatalf("a provider test is not personal spend: %+v %v", spend, err)
			}
			rows := mustLedgerRecent(t, e.g.Ledger, "", 2)
			if cost := rows[0].CostSummary(); rows[0].CostPending || rows[0].Microdollars == nil || *rows[0].Microdollars != 12 || rows[0].PriceSource != "rate_card" || cost.PendingCostRows != 0 {
				t.Fatalf("a test on a priced route needs a known cost: %+v", rows[0])
			}
			if len(rows) != 1 || rows[0].RequestID != details.RequestID || rows[0].Plugin != "channel-east" ||
				rows[0].Capability != "channel:probe/east" || rows[0].UpstreamModel != c.UpstreamModel || rows[0].Status != "ok" {
				t.Fatalf("wrong probe attribution: %+v", rows)
			}
			if e.g.channels.snapshot()[0].Enabled {
				t.Fatal("probe published a disabled channel")
			}
		})
	}
}

func TestProbeRejectsFailedInference(t *testing.T) {
	const secret = "test-probe-upstream-only"
	var nextStatus atomic.Int32
	var calls atomic.Int32
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(int(nextStatus.Load()))
		fmt.Fprintf(w, `{"error":{"message":%q}}`, secret)
	}))
	defer up.Close()
	e := setup(t)
	c := testChannel(up.URL)
	c.Enabled = false
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	const path = "/admin/api/channels/east/probe"
	t.Setenv(c.CredentialEnv, "")
	if code, _, _ := e.do("POST", path, "ka", nil); code != 400 {
		t.Fatalf("missing credential: %d", code)
	}
	if code, _, _ := e.do("POST", "/admin/api/channels/absent/probe", "ka", nil); code != 404 || calls.Load() != 0 {
		t.Fatalf("absent configuration: %d, %d calls", code, calls.Load())
	}
	t.Setenv(c.CredentialEnv, secret)
	for _, status := range []int{401, 429, 200} {
		nextStatus.Store(int32(status))
		code, obj, raw := e.do("POST", path, "ka", nil)
		if code != http.StatusBadGateway || obj["request_id"] == "" || strings.Contains(raw, secret) {
			t.Fatalf("upstream %d: result %d, missing ID or unsafe body", status, code)
		}
		rows := mustLedgerRecent(t, e.g.Ledger, "", 1)
		if len(rows) != 1 || rows[0].Status != "error" || strings.Contains(rows[0].Error, secret) ||
			rows[0].RequestID != obj["request_id"] {
			t.Fatalf("failed probe audit for upstream %d: %+v", status, rows)
		}
	}
}

func TestProbeCancelsUpstreamOnDisconnect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stopped := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		cancel()
		select {
		case <-r.Context().Done():
			close(stopped)
		case <-time.After(3 * time.Second):
			t.Error("upstream request stayed active after the administrator disconnected")
		}
	}))
	defer up.Close()
	e := setup(t)
	c := testChannel(up.URL)
	c.CredentialEnv = ""
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequestWithContext(ctx, "POST", "/admin/api/channels/east/probe", nil)
	r.Header.Set("Authorization", "Bearer ka")
	r.Header.Set("Content-Type", "application/json")
	result := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(result, r)
	e.g.Bus.Wait()
	rows := mustLedgerRecent(t, e.g.Ledger, "", 1)
	if result.Code != http.StatusBadGateway || len(rows) != 1 || rows[0].Error != "The probe was canceled." {
		t.Fatalf("canceled probe: %d, audit %+v", result.Code, rows)
	}
	select {
	case <-stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("provider did not observe the canceled request")
	}
}

func TestProbeUnavailableEndpointReportsConnectionFailure(t *testing.T) {
	e := setup(t)
	up := httptest.NewServer(http.NotFoundHandler())
	up.Close()
	c := testChannel(up.URL)
	c.Enabled, c.CredentialEnv = false, ""
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	code, _, raw := e.do("POST", "/admin/api/channels/east/probe", "ka", nil)
	if code != http.StatusBadGateway || !strings.Contains(raw, "Could not connect") || strings.Contains(raw, "HTTP 0") || strings.Contains(raw, up.URL) {
		t.Fatalf("unreachable provider probe: %d %s", code, raw)
	}
}

func TestChannelDirectoryCredentialEncryptionAndEgressBlockedProbe(t *testing.T) {
	e := setup(t)
	t.Setenv(seal.EnvSealKeys, "")
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvPreviousSealKey, "")

	code, obj, _ := e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK || obj["credential_encryption"] != false {
		t.Fatalf("expected credential_encryption=false when seal key unset, got code=%d val=%#v", code, obj["credential_encryption"])
	}

	t.Setenv(seal.EnvSealKeys, "k1:"+testSealKey(17))
	code, obj, _ = e.do("GET", "/admin/api/channels", "ka", nil)
	if code != http.StatusOK || obj["credential_encryption"] != true {
		t.Fatalf("expected credential_encryption=true when seal key configured, got code=%d val=%#v", code, obj["credential_encryption"])
	}

	// Private intranet address blocked by default SSRF rules must report egress_address_blocked on probe.
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "")
	c := testChannel("http://127.0.0.1:19999/v1")
	c.Enabled, c.CredentialEnv = false, ""
	if _, err := e.g.saveChannel(c, true); err != nil {
		t.Fatal(err)
	}
	pCode, _, pRaw := e.do("POST", "/admin/api/channels/east/probe", "ka", nil)
	if pCode != http.StatusBadGateway || !strings.Contains(pRaw, `"egress_address_blocked"`) || strings.Contains(pRaw, "127.0.0.1") {
		t.Fatalf("expected egress_address_blocked on blocked intranet probe without leaking IP, got %d %s", pCode, pRaw)
	}
}
