package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/clientcfg"
)

func TestMemberCLILifecycleReuseStatusUsageModelsResetUpdate(t *testing.T) {
	const code1 = "abcdefghijklmnopqrstuvwxyz0123456789ABCDEFG"
	const code2 = "ZYXWVUTSRQPONMLKJIHGFEDCBA9876543210abcdefg"
	const personalKey = "tla_lasting_member_secret_987654"

	var exchangeCount atomic.Int32
	newBinaryPayload := []byte("#!/bin/sh\necho updated-tollarch-v2\n")
	newSum := sha256.Sum256(newBinaryPayload)
	newSHA := hex.EncodeToString(newSum[:])
	targetFilename := fmt.Sprintf("tollarch-%s-%s", runtime.GOOS, runtime.GOARCH)
	if runtime.GOOS == "windows" {
		targetFilename += ".exe"
	}

	var tamperUpdate atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/connect/exchange":
			var in map[string]string
			if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["code"] != code1 {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			exchangeCount.Add(1)
			ms := []clientcfg.Model{
				{ID: "tollarch/coding", Protocols: []string{"anthropic", "openai-chat", "openai-responses"}, ClaudeCode: true},
				{ID: "claude-sonnet-4-5", Protocols: []string{"anthropic"}, ClaudeCode: true},
				{ID: "gpt-5", Protocols: []string{"openai-chat", "openai-responses"}},
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"key":    personalKey,
				"models": ms,
				"claude": clientcfg.Claude(srv.URL, ms),
				"codex":  clientcfg.Codex(srv.URL, ms),
			})
		case "/v1/models":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"tollarch/coding"}]}`))
		case "/portal/api/me":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			// CNY rate = 0.14 USD per 1 CNY (so 1.40 USD == 10.00 CNY).
			_ = json.NewEncoder(w).Encode(map[string]any{
				"principal":  map[string]any{"user": "bob", "name": "Bob Builder", "groups": []string{"eng"}},
				"public_url": srv.URL,
				"currency":   map[string]any{"display": "CNY", "rates": map[string]float64{"CNY": 0.14}},
			})
		case "/portal/api/me/limits":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			spentDaily := int64(560_000)   // $0.56 spent and $0.14 reserved -> 5.00 CNY used
			remDaily := int64(700_000)     // $0.70 -> 5.00 CNY (tighter!)
			spentPool := int64(14_000_000) // $14.00 -> 100.00 CNY
			remPool := int64(7_000_000)    // $7.00 -> 50.00 CNY
			_ = json.NewEncoder(w).Encode(map[string]any{
				"limits": []map[string]any{
					{
						"layer": "group_pool", "period": "monthly", "currency": "USD",
						"limit": int64(21_000_000), "spent": spentPool, "held": 0, "remaining": remPool,
						"label": "Engineering", "resets_at": "2027-01-01T00:00:00Z",
					},
					{
						"layer": "person", "period": "daily", "currency": "USD",
						"limit": int64(1_400_000), "spent": spentDaily, "held": 140_000, "remaining": remDaily,
						"unpriced_requests": 1, "used_is_lower_bound": true, "resets_at": "2026-12-19T00:00:00Z",
					},
					{
						"layer": "key", "period": "total", "currency": "USD",
						"limit": int64(2_800_000), "spent": int64(700_000), "held": 0, "remaining": int64(2_100_000),
						"label": "bob-cli", "resets_at": "0001-01-01T00:00:00Z",
					},
				},
			})
		case "/portal/api/slots":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"slots": []map[string]string{{"name": "tollarch/coding"}},
			})
		case "/portal/api/models":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			inRate, outRate := 1.4, 7.0 // $1.40 -> 10.00 CNY, $7.00 -> 50.00 CNY
			_ = json.NewEncoder(w).Encode(map[string]any{
				"models": []map[string]any{
					{
						"id": "claude-sonnet-4-5", "availability": "ready", "claude_code": true,
						"client_protocols": []string{"anthropic"},
						"price":            map[string]any{"currency": "USD", "input": inRate, "output": outRate},
					},
					{
						"id": "gpt-5", "availability": "ready",
						"client_protocols": []string{"openai-chat", "openai-responses"},
						"price":            map[string]any{"currency": "USD", "input": inRate, "output": outRate},
					},
					{
						"id": "paused-model", "availability": "cooldown",
						"client_protocols": []string{"openai-chat"},
						"price":            nil,
					},
					{
						"id": "embedding-model", "availability": "cooldown", "model_type": "embedding",
						"price": map[string]any{"currency": "USD", "input": inRate, "output": 0},
					},
					{
						"id": "rerank-with-output", "availability": "cooldown", "model_type": "rerank",
						"price": map[string]any{"currency": "USD", "input": inRate, "output": outRate},
					},
				},
			})
		case "/portal/api/usage/daily":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"by_capability": []map[string]any{
					{"capability": "model:tollarch/coding", "calls": 4, "cost": map[string]float64{"USD": 1.4}, "unpriced_rows": 1, "pending_cost_rows": 0},
				},
			})
		case "/portal/api/usage":
			if r.Header.Get("Authorization") != "Bearer "+personalKey {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"recent": []map[string]any{
					{
						"time": time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC), "request_id": "req-1",
						"client": "claude-code", "capability": "model:tollarch/coding",
						"requested_model": "tollarch/coding", "is_slot": true, "status": "ok",
						"cost": map[string]float64{"USD": 0.14}, "charge": "unpriced_search_fee",
					},
					{
						"time": time.Date(2026, 12, 18, 11, 55, 0, 0, time.UTC), "request_id": "req-2",
						"client": "codex", "capability": "model:managed/gpt-5", "status": "denied",
						"charge": "not_billed",
					},
				},
			})
		case "/connect/bin/manifest.json":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"available": true,
				"targets": []map[string]any{
					{
						"os": runtime.GOOS, "arch": runtime.GOARCH, "filename": targetFilename,
						"url": "/connect/bin/" + runtime.GOOS + "/" + runtime.GOARCH, "sha256": newSHA,
					},
				},
			})
		case "/connect/bin/SHA256SUMS":
			_, _ = w.Write([]byte(newSHA + "  " + targetFilename + "\n"))
		case "/connect/bin/" + runtime.GOOS + "/" + runtime.GOARCH:
			if tamperUpdate.Load() {
				_, _ = w.Write([]byte("tampered-bytes"))
			} else {
				_, _ = w.Write(newBinaryPayload)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	home := t.TempDir()
	xdg := filepath.Join(home, ".config")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	t.Setenv("TOLLARCH_CONNECT_CODE", "")

	execCLI := func(stdinText string, args ...string) (string, error) {
		t.Helper()
		var out, errBuf bytes.Buffer
		err := run(args, strings.NewReader(stdinText), &out, &errBuf)
		combined := out.String() + errBuf.String()
		if strings.Contains(combined, personalKey) || strings.Contains(combined, code1) || strings.Contains(combined, code2) {
			t.Fatalf("CLI leaked secret in output:\n%s", combined)
		}
		return combined, err
	}

	// 0. Passing key or connect code as a positional CLI argument or --api-key flag must be rejected.
	if _, err := execCLI("", "setup", personalKey); err == nil {
		t.Fatal("expected rejection when personal key is passed as CLI argument")
	}
	if _, err := execCLI("", "setup", "--api-key", personalKey); err == nil {
		t.Fatal("expected rejection when --api-key flag is passed")
	}

	// 1. First setup exchanges connect code and creates 0600 credentials.json.
	outSetup1, err := execCLI(code1+"\n", "setup", "claude", "--base", srv.URL, "--allow-http")
	if err != nil {
		t.Fatalf("tollarch setup claude failed: %v\n%s", err, outSetup1)
	}
	if exchangeCount.Load() != 1 {
		t.Fatalf("expected 1 exchange on first setup, got %d", exchangeCount.Load())
	}
	credPath := credentialsFilePath(home)
	info, err := os.Stat(credPath)
	if err != nil {
		t.Fatalf("credentials.json missing: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("credentials.json mode = %o, want 0600", info.Mode().Perm())
	}

	// 2. Second setup (adding codex + switching claude model) reuses stored personal key without a connect code!
	outSetup2, err := execCLI("", "setup", "codex", "--model", "gpt-5")
	if err != nil {
		t.Fatalf("tollarch setup codex (reusing key) failed: %v\n%s", err, outSetup2)
	}
	if !strings.Contains(outSetup2, "Reused saved personal key.") || exchangeCount.Load() != 1 {
		t.Fatalf("expected stored key reuse without exchange, exchanges=%d out:\n%s", exchangeCount.Load(), outSetup2)
	}
	codexCfg, err := os.ReadFile(filepath.Join(home, ".codex", "config.toml"))
	if err != nil || !strings.Contains(string(codexCfg), `model = "gpt-5"`) {
		t.Fatalf("codex config missing gpt-5: %v\n%s", err, string(codexCfg))
	}

	// 2b. Adding opencode harness also reuses the stored personal key without a connect code!
	outSetup3, err := execCLI("", "setup", "opencode", "--model", "gpt-5")
	if err != nil || exchangeCount.Load() != 1 {
		t.Fatalf("tollarch setup opencode failed to reuse key: err=%v exchanges=%d\n%s", err, exchangeCount.Load(), outSetup3)
	}

	// 3. INV-17 origin binding: changing --base to a foreign origin must NOT reuse the stored key.
	foreignSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Authorization"), personalKey) {
			t.Errorf("INV-17 violation: stored personal key was sent to foreign gateway %s", r.URL.Path)
		}
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer foreignSrv.Close()
	if _, err := execCLI("not-a-valid-code\n", "setup", "claude", "--base", foreignSrv.URL, "--allow-http"); err == nil {
		t.Fatal("expected foreign gateway setup without valid connect code to fail")
	}

	// 4. tollarch status displays identity, gateway, configured clients, CNY display currency, and which limit stops first.
	outStatus, err := execCLI("", "status")
	if err != nil {
		t.Fatalf("tollarch status failed: %v\n%s", err, outStatus)
	}
	for _, want := range []string{
		"Account: Bob Builder (bob)",
		"Gateway: " + srv.URL,
		"Configured clients: claude, codex, opencode",
		"Display currency: CNY",
		"Stops first: Daily limit (Personal) — 5.00 CNY left of 10.00 CNY",
		"Monthly limit (Shared group limit · Engineering): 50.00 CNY left · 100.00 CNY of 150.00 CNY used",
		"Total key limit (Personal key · bob-cli): 15.00 CNY left · 5.00 CNY of 20.00 CNY used",
		"Daily limit (Personal): 5.00 CNY left · 5.00 CNY of 10.00 CNY used, including 1.00 CNY reserved for unfinished requests",
		"1 finished request has an unknown cost, so the amount left may be too high.",
	} {
		if !strings.Contains(outStatus, want) {
			t.Fatalf("tollarch status missing %q in:\n%s", want, outStatus)
		}
	}
	if strings.Contains(outStatus, "0001-01-01") {
		t.Fatalf("tollarch status printed zero reset timestamp:\n%s", outStatus)
	}

	// 5. tollarch usage displays current month bill and recent requests in CNY with portal status words.
	outUsage, err := execCLI("", "usage", "-n", "5")
	if err != nil {
		t.Fatalf("tollarch usage failed: %v\n%s", err, outUsage)
	}
	for _, want := range []string{
		"This month’s bill: 10.00 CNY + 1 unpriced (4 requests)",
		"Succeeded",
		"tollarch/coding",
		"1.00 CNY", "1.00 CNY (Search fee not included)",
		"Denied",
		"Not billed",
	} {
		if !strings.Contains(outUsage, want) {
			t.Fatalf("tollarch usage missing %q in:\n%s", want, outUsage)
		}
	}

	// 6. tollarch models displays fixed model names and models with Available / Paused and CNY prices.
	outModels, err := execCLI("", "models")
	if err != nil {
		t.Fatalf("tollarch models failed: %v\n%s", err, outModels)
	}
	for _, want := range []string{
		"Fixed model names:",
		"tollarch/coding",
		"Your models (2 of 5 available):",
		"claude-sonnet-4-5",
		"Available",
		"Input / output per 1M: 10.00 CNY / 50.00 CNY",
		"paused-model",
		"Paused",
		"Unpriced",
		"embedding-model               Paused       Input per 1M: 10.00 CNY\n",
		"rerank-with-output            Paused       Input / output per 1M: 10.00 CNY / 50.00 CNY\n",
	} {
		if !strings.Contains(outModels, want) {
			t.Fatalf("tollarch models missing %q in:\n%s", want, outModels)
		}
	}

	// 7. tollarch update verifies SHA-256 (aborts on tamper, replaces atomically on match, and detects up-to-date).
	fakeBin := filepath.Join(t.TempDir(), "tollarch")
	if err := os.WriteFile(fakeBin, []byte("old-binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	prevExecFn := executablePathFn
	executablePathFn = func() (string, error) { return fakeBin, nil }
	defer func() { executablePathFn = prevExecFn }()

	tamperUpdate.Store(true)
	if _, err := execCLI("", "update"); err == nil || !strings.Contains(err.Error(), "SHA-256 checksum verification failed") {
		t.Fatalf("expected tollarch update to reject tampered binary, got %v", err)
	}
	if got, _ := os.ReadFile(fakeBin); string(got) != "old-binary" {
		t.Fatal("tampered update modified installed binary")
	}

	tamperUpdate.Store(false)
	outUpd, err := execCLI("", "update")
	if err != nil || !strings.Contains(outUpd, "Updated tollarch at") {
		t.Fatalf("tollarch update failed: %v\n%s", err, outUpd)
	}
	if got, _ := os.ReadFile(fakeBin); !bytes.Equal(got, newBinaryPayload) {
		t.Fatal("tollarch update did not replace binary bytes")
	}
	outUpd2, err := execCLI("", "update")
	if err != nil || !strings.Contains(outUpd2, "already up to date") {
		t.Fatalf("second tollarch update should report up to date: %v\n%s", err, outUpd2)
	}

	// 8. Permission check on Unix: overly permissive 0644 credentials.json is refused.
	if runtime.GOOS != "windows" {
		if err := os.Chmod(credPath, 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := execCLI("", "status"); err == nil || !strings.Contains(err.Error(), "permissions are too open") {
			t.Fatalf("expected 0644 credentials.json rejection, got %v", err)
		}
		if err := os.Chmod(credPath, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// 9. tollarch reset [client] keeps credentials while other clients remain, then removes credentials when nothing is left!
	if _, err := execCLI("", "reset", "claude"); err != nil {
		t.Fatalf("tollarch reset claude failed: %v", err)
	}
	if _, err := os.Stat(credPath); err != nil {
		t.Fatalf("credentials.json should remain while codex & opencode are still managed: %v", err)
	}
	if _, err := execCLI("", "reset", "codex"); err != nil {
		t.Fatalf("tollarch reset codex failed: %v", err)
	}
	if _, err := os.Stat(credPath); err != nil {
		t.Fatalf("credentials.json should remain while opencode is still managed: %v", err)
	}
	outResetLast, err := execCLI("", "reset", "opencode")
	if err != nil {
		t.Fatalf("tollarch reset opencode failed: %v\n%s", err, outResetLast)
	}
	if _, err := os.Stat(credPath); !os.IsNotExist(err) {
		t.Fatal("expected credentials.json to be removed once the last managed client was reset")
	}

	// 10. tollarch version works both as subcommand and legacy --version flag.
	if outV, err := execCLI("", "version"); err != nil || strings.TrimSpace(outV) != Version {
		t.Fatalf("tollarch version = %q err=%v", outV, err)
	}
	if outVF, err := execCLI("", "--version"); err != nil || strings.TrimSpace(outVF) != Version {
		t.Fatalf("tollarch --version = %q err=%v", outVF, err)
	}
}

func TestStatusLimitAmounts(t *testing.T) {
	cur := displayCurrencySetting{Display: "USD"}
	draw := func(rows ...portalLimitRow) string {
		var b strings.Builder
		writeStatusLimits(&b, cur, rows)
		return b.String()
	}
	day := portalLimitRow{Layer: "person", Period: "daily", Currency: "USD", Limit: 5_000_000, Spent: new(int64(0)), Held: new(int64(0)), Remaining: new(int64(5_000_000))}
	if got := draw(day); !strings.Contains(got, "$5.00 left · $0.00 of $5.00 used") || strings.Contains(got, "reserved") {
		t.Error(got)
	}
	covered := day
	covered.UnpricedRequests = 1
	if got := draw(covered); !strings.Contains(got, "the amount left may be too high") {
		t.Errorf("an earlier gateway does not say whether the amount is complete: %s", got)
	}
	covered.LowerBound = new(false)
	if got := draw(covered); !strings.Contains(got, "unknown cost") || strings.Contains(got, "too high") {
		t.Error(got)
	}
	covered.Layer, covered.Limit = "everyone", 0
	if got := draw(covered); !strings.Contains(got, "default spending limit for everyone is zero") {
		t.Error(got)
	}
	other := day
	other.Currency = "EUR"
	other.Remaining = new(int64(10_000))
	other.Spent = new(int64(4_990_000))
	if got := draw(day, other); strings.Contains(got, "Stops first") || !strings.Contains(got, "0.01 EUR left") {
		t.Error(got)
	}
	cur.Rates = map[string]float64{"EUR": 2}
	if got := draw(day, other); !strings.Contains(got, "$0.02 left of $10.00") {
		t.Error(got)
	}
	cur.Rates = nil
	other.Held = nil
	other.Remaining = nil
	if got := draw(other); !strings.Contains(got, "Amount left: Pending · Used: Pending · Limit 5.00 EUR") || strings.Contains(got, "reserved") || strings.Contains(got, "4.99 EUR") || strings.Contains(got, "0.00") {
		t.Error(got)
	}
	other.Spent = nil
	other.Held = new(int64(200_000))
	if got := draw(other); !strings.Contains(got, "Pending") || !strings.Contains(got, "0.20 EUR reserved") || strings.Contains(got, "including") {
		t.Error(got)
	}
}

func TestStatusNamesEveryLimitThatStopsRequests(t *testing.T) {
	reset := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	row := func(period, currency string, limit int64, left *int64) portalLimitRow {
		r := portalLimitRow{Layer: "person", Period: period, Currency: currency, Limit: limit, Remaining: left, ResetsAt: reset}
		if left != nil {
			r.Spent, r.Held = new(limit-*left), new(int64(0))
		}
		return r
	}
	zero, some := new(int64(0)), new(int64(3_000_000))
	const refused, first = "New requests are refused: ", "Stops first"
	for name, tc := range map[string]struct {
		rows          []portalLimitRow
		want, without []string
	}{
		"two are used up": {[]portalLimitRow{row("daily", "USD", 5_000_000, zero), row("monthly", "USD", 9_000_000, zero)},
			[]string{refused + "Daily limit (Personal) — spending limit reached (Resets 2027-01-01 00:00 UTC)", refused + "Monthly limit (Personal) — spending limit reached"}, []string{first}},
		"paused, one row per currency": {[]portalLimitRow{row("monthly", "CNY", 0, zero), row("monthly", "USD", 0, zero)},
			[]string{"Spending paused (Personal). New requests are refused until an administrator resumes it."}, []string{first, "Resets", " used", "left"}},
		"one used up, one without a rate": {[]portalLimitRow{row("daily", "USD", 5_000_000, zero), row("monthly", "EUR", 9_000_000, nil)},
			[]string{refused + "Daily limit (Personal) — spending limit reached", refused + "Monthly limit (Personal) — an exchange rate is missing"}, []string{first}},
		"one without a rate beside a good one": {[]portalLimitRow{row("daily", "USD", 5_000_000, some), row("monthly", "EUR", 9_000_000, nil)},
			[]string{refused + "Monthly limit (Personal) — an exchange rate is missing", "$3.00 left"}, []string{first}},
		"both have money left": {[]portalLimitRow{row("daily", "USD", 5_000_000, some), row("monthly", "USD", 9_000_000, new(int64(4_000_000)))},
			[]string{first + ": Daily limit (Personal) — $3.00 left of $5.00 (Resets 2027-01-01 00:00 UTC)"}, []string{"refused"}},
	} {
		var b strings.Builder
		writeStatusLimits(&b, displayCurrencySetting{Display: "USD"}, tc.rows)
		got := b.String()
		for _, want := range tc.want {
			if strings.Count(got, want) != 1 {
				t.Errorf("%s: want once %q in\n%s", name, want, got)
			}
		}
		for _, without := range tc.without {
			if strings.Contains(got, without) {
				t.Errorf("%s: %q must not appear in\n%s", name, without, got)
			}
		}
	}
}

func TestStatusLimitCurrencyTies(t *testing.T) {
	for _, display := range []string{"USD", "CNY"} {
		cur := displayCurrencySetting{Display: display, Rates: map[string]float64{"CNY": 0.14}}
		for _, delta := range []int64{0, -1, 1} {
			dollars := portalLimitRow{Currency: "USD", Remaining: new(int64(1_400_000))}
			yuan := portalLimitRow{Currency: "CNY", Remaining: new(int64(10_000_000) + delta)}
			for _, rows := range [][]portalLimitRow{{dollars, yuan}, {yuan, dollars}} {
				got := firstStatusLimit(cur, rows)
				want := map[int64]string{0: "", -1: "CNY", 1: "USD"}[delta]
				code := ""
				if got >= 0 {
					code = rows[got].Currency
				}
				if code != want {
					t.Errorf("display %s, first %s, delta %d: got %q, want %q", display, rows[0].Currency, delta, code, want)
				}
			}
		}
	}
}
