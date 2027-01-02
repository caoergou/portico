package gateway

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/catalog"
	"github.com/caoergou/tollarch/internal/config"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/seal"
)

// memberPin issues the pin a successful reply from deploymentID would carry.
func memberPin(t *testing.T, e *env, key, public, deploymentID string) string {
	t.Helper()
	p, err := e.g.Access.Authenticate(key)
	if err != nil {
		t.Fatal(err)
	}
	return e.g.issueSessionPin(p, public, deploymentID)
}

// pinPool builds a two-deployment model whose deployment IDs, account names
// and supplier IDs all differ, so a leaked or matched value is attributable.
func pinPool(t *testing.T, e *env, api modelAPI) (west, east *atomic.Int32) {
	t.Helper()
	_, west = addNamedPoolDeployment(t, e, "west-deployment", "West Account", api, 10, poolReply(api))
	_, east = addNamedPoolDeployment(t, e, "east-deployment", "East Account", api, 10, poolReply(api))
	setPoolProviders(t, e, map[string]string{"west-deployment": "west-relay", "east-deployment": "east-relay"})
	return west, east
}

func pinCall(e *env, key, path, body string, header map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+key)
	for k, v := range header {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(w, r)
	e.g.Bus.Wait()
	return w
}

const pinChat = `{"model":"pool","messages":[{"role":"user","content":"hi"}]}`

func TestSessionPinRoundTripReturnsToDeployment(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, chatAPI)
	first := pinCall(e, "kb", "/v1/chat/completions", pinChat, nil)
	pin := first.Header().Get(sessionPinHeader)
	if first.Code != http.StatusOK || !strings.HasPrefix(pin, sessionPinPrefix) {
		t.Fatalf("managed success must carry a pin: %d %v", first.Code, first.Header())
	}
	for _, internal := range []string{"west", "east", "deployment", "account", "relay"} {
		if strings.Contains(strings.ToLower(pin), internal) {
			t.Fatalf("pin reveals %q: %s", internal, pin)
		}
	}
	served := first.Header().Get("X-Tollarch-Provider")
	hits := map[string]*atomic.Int32{"west-relay": west, "east-relay": east}[served]
	if hits == nil {
		t.Fatalf("unexpected supplier %q", served)
	}
	// Without a pin the equal-weight pool alternates; with it every turn
	// returns to the first deployment, under either request header name.
	for i, name := range []string{"X-Tollarch-Channel", sessionPinHeader, "X-Tollarch-Channel"} {
		w := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{name: pin})
		if w.Code != http.StatusOK || w.Header().Get("X-Tollarch-Provider") != served || hits.Load() != int32(i+2) {
			t.Fatalf("turn %d via %s left the pinned deployment: %d %q west=%d east=%d", i, name, w.Code, w.Header().Get("X-Tollarch-Provider"), west.Load(), east.Load())
		}
		if w.Header().Get(sessionPinHeader) == "" {
			t.Fatal("pinned success must renew the pin")
		}
	}
	if west.Load()+east.Load() != 4 {
		t.Fatalf("unexpected egress: west=%d east=%d", west.Load(), east.Load())
	}
}

func TestSessionPinOnlyOnManagedSuccess(t *testing.T) {
	e := setup(t)
	var status atomic.Int32
	addNamedPoolDeployment(t, e, "busy-deployment", "Busy Account", chatAPI, 10, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(int(status.Load()))
	})
	// 400 passes straight through; 429 and 5xx are held back and rewritten.
	for _, code := range []int32{http.StatusBadRequest, http.StatusTooManyRequests, http.StatusInternalServerError} {
		status.Store(code)
		if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, nil); w.Code < 400 || w.Header().Get(sessionPinHeader) != "" {
			t.Fatalf("a failed reply (%d) must not carry a pin: %d %v", code, w.Code, w.Header())
		}
	}
	static := pinCall(e, "kb", "/v1/chat/completions", `{"model":"echo","messages":[{"role":"user","content":"hi"}]}`, nil)
	if static.Code != http.StatusOK || static.Header().Get(sessionPinHeader) != "" {
		t.Fatalf("a static model reply must not carry a pin: %d %v", static.Code, static.Header())
	}
}

// Every unusable pin gets the same status, code and message, and nothing
// leaves the gateway, so the header cannot probe which deployments exist.
func TestSessionPinRejectionsAreUniform(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, chatAPI)
	clock := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	e.g.pinNow = func() time.Time { return clock }
	valid := memberPin(t, e, "kb", "pool", "west-deployment")
	expired := memberPin(t, e, "kb", "pool", "west-deployment")
	tampered := []byte(valid)
	if last := len(tampered) - 1; tampered[last] == 'A' {
		tampered[last] = 'B'
	} else {
		tampered[last] = 'A'
	}
	cases := []struct {
		name, body string
		header     map[string]string
		advance    time.Duration
	}{
		{"tampered", pinChat, map[string]string{"X-Tollarch-Channel": string(tampered)}, 0},
		{"expired", pinChat, map[string]string{"X-Tollarch-Channel": expired}, sessionPinTTL + time.Second},
		{"foreign_member", pinChat, map[string]string{"X-Tollarch-Channel": memberPin(t, e, "kd", "pool", "west-deployment")}, 0},
		{"foreign_model", pinChat, map[string]string{"X-Tollarch-Channel": memberPin(t, e, "kb", "other-pool", "west-deployment")}, 0},
		{"unknown_deployment", pinChat, map[string]string{"X-Tollarch-Channel": "ghost-deployment"}, 0},
		{"member_raw_deployment", pinChat, map[string]string{"X-Tollarch-Channel": "west-deployment"}, 0},
		{"supplier_id", pinChat, map[string]string{"X-Tollarch-Channel": "west-relay"}, 0},
		{"malformed", pinChat, map[string]string{"X-Tollarch-Channel": "pp1.!!"}, 0},
		{"filter_conflict", `{"model":"pool","messages":[{"role":"user","content":"hi"}],"provider":{"only":["east-relay"]}}`, map[string]string{"X-Tollarch-Channel": valid}, 0},
		{"headers_disagree", pinChat, map[string]string{"X-Tollarch-Channel": valid, sessionPinHeader: memberPin(t, e, "kb", "pool", "east-deployment")}, 0},
	}
	var reference, referenceRow string
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clock = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC).Add(tc.advance)
			before := west.Load() + east.Load()
			w := pinCall(e, "kb", "/v1/chat/completions", tc.body, tc.header)
			var env struct {
				Error struct{ Code, Message, RequestID string } `json:"error"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &env)
			if w.Code != http.StatusBadRequest || env.Error.Code != "invalid_session_pin" || w.Header().Get("X-Tollarch-Request-Id") == "" || west.Load()+east.Load() != before {
				t.Fatalf("want uniform 400 invalid_session_pin with no egress: %d west=%d east=%d %s", w.Code, west.Load(), east.Load(), w.Body)
			}
			for _, v := range tc.header {
				if strings.Contains(w.Body.String(), v) {
					t.Fatalf("response echoes the pin: %s", w.Body)
				}
			}
			for _, internal := range []string{"west-deployment", "east-deployment", "ghost"} {
				if strings.Contains(w.Body.String(), internal) {
					t.Fatalf("response reveals %q: %s", internal, w.Body)
				}
			}
			if reference == "" {
				reference = env.Error.Message
			} else if env.Error.Message != reference {
				t.Fatalf("message differs between rejections: %q vs %q", env.Error.Message, reference)
			}
			// INV-05: the refusal is traceable by its request ID. The row has
			// one shape for every kind and holds no submitted header value.
			rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1)
			id := w.Header().Get("X-Tollarch-Request-Id")
			if len(rows) != 1 || rows[0].RequestID != id || rows[0].Status != "error" || len(rows[0].Attempts) != 0 {
				t.Fatalf("missing rejection row for %s: %+v", id, rows)
			}
			raw, _ := json.Marshal(rows[0])
			for _, v := range tc.header {
				if strings.Contains(string(raw), v) {
					t.Fatalf("ledger row holds the submitted pin: %s", raw)
				}
			}
			row := rows[0]
			row.Time, row.RequestID, row.LatencyMS, row.Upload = time.Time{}, "", 0, nil
			shape, _ := json.Marshal(row)
			if referenceRow == "" {
				referenceRow = string(shape)
			} else if string(shape) != referenceRow {
				t.Fatalf("ledger row differs between rejections:\n%s\n%s", shape, referenceRow)
			}
		})
	}
	clock = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC).Add(sessionPinTTL - time.Second)
	before := west.Load()
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": expired}); w.Code != http.StatusOK || west.Load() != before+1 {
		t.Fatalf("a pin is valid until it expires: %d %s", w.Code, w.Body)
	}
}

func TestSessionPinAdminRawDeploymentAndHint(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, chatAPI)
	for i := 1; i <= 2; i++ {
		w := pinCall(e, "ka", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": "east-deployment"})
		if w.Code != http.StatusOK || east.Load() != int32(i) || west.Load() != 0 {
			t.Fatalf("admin raw deployment pin: %d west=%d east=%d", w.Code, west.Load(), east.Load())
		}
	}
	for _, value := range []string{"ghost-deployment", "east-relay"} {
		if w := pinCall(e, "ka", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": value}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_session_pin") {
			t.Fatalf("admin pin %q must name a deployment of this model: %d %s", value, w.Code, w.Body)
		}
	}
	// Static models have no deployments to pin; the request is refused as
	// invalid (the managed-model hint is console-only) and nothing is sent.
	before := len(mustLedgerRecent(t, e.g.Ledger, "bob", 10))
	static := pinCall(e, "kb", "/v1/chat/completions", `{"model":"echo","messages":[{"role":"user","content":"hi"}]}`, map[string]string{"X-Tollarch-Channel": memberPin(t, e, "kb", "pool", "west-deployment")})
	if static.Code != http.StatusBadRequest || !strings.Contains(static.Body.String(), `"code": "invalid_request"`) || west.Load()+east.Load() != 2 || len(mustLedgerRecent(t, e.g.Ledger, "bob", 10)) != before {
		t.Fatalf("a pin on a static model must be refused before egress: %d %s", static.Code, static.Body)
	}
}

// A provider filter naming the supplier is not a deployment pin: with two
// accounts under one supplier, bound history still needs the session pin.
func TestSessionPinRequiredForBoundHistoryUnderOneSupplier(t *testing.T) {
	e := setup(t)
	_, first := addNamedPoolDeployment(t, e, "first-deployment", "First Account", messagesAPI, 10, poolReply(messagesAPI))
	_, second := addNamedPoolDeployment(t, e, "second-deployment", "Second Account", messagesAPI, 10, poolReply(messagesAPI))
	setPoolProviders(t, e, map[string]string{"first-deployment": "shared-relay", "second-deployment": "shared-relay"})
	body := `{"model":"pool","max_tokens":32,"provider":{"only":["shared-relay"]},"messages":[{"role":"assistant","content":[{"type":"thinking","thinking":"working","signature":"fixture"}]},{"role":"user","content":"next"}]}`
	w := pinCall(e, "kb", "/v1/messages", body, nil)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "session_pin_required") || !strings.Contains(w.Body.String(), sessionPinHeader) || first.Load()+second.Load() != 0 {
		t.Fatalf("only:[supplier] satisfied bound history: %d first=%d second=%d %s", w.Code, first.Load(), second.Load(), w.Body)
	}
	if rows := mustLedgerRecent(t, e.g.Ledger, "bob", 1); len(rows) != 1 || rows[0].RequestID != w.Header().Get("X-Tollarch-Request-Id") || len(rows[0].Attempts) != 0 {
		t.Fatalf("session_pin_required refusal is not traceable: %+v", rows)
	}
	zh := httptest.NewRequest(http.MethodPost, "/v1/messages", strings.NewReader(body))
	zh.Header.Set("Authorization", "Bearer kb")
	zh.Header.Set("Accept-Language", "zh")
	zw := httptest.NewRecorder()
	e.requestHandler().ServeHTTP(zw, zh)
	if zw.Code != http.StatusBadRequest || !strings.Contains(zw.Body.String(), "带上那次回复的 "+sessionPinHeader) {
		t.Fatalf("missing Chinese pin guidance: %s", zw.Body)
	}
	w = pinCall(e, "kb", "/v1/messages", body, map[string]string{"X-Tollarch-Channel": memberPin(t, e, "kb", "pool", "second-deployment")})
	if w.Code != http.StatusOK || first.Load() != 0 || second.Load() != 1 {
		t.Fatalf("pinned bound history: %d first=%d second=%d %s", w.Code, first.Load(), second.Load(), w.Body)
	}
}

// A pin never widens access: authorization is rechecked before every attempt.
func TestSessionPinDoesNotOutliveGrant(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, chatAPI)
	const capability = "model:managed/pool"
	code, pending, _ := e.do("POST", "/portal/api/requests", "kc", map[string]any{"capability": capability, "reason": "pilot"})
	if code != http.StatusCreated {
		t.Fatalf("create access request: %d", code)
	}
	if code, _, _ := e.do("POST", "/admin/api/requests/"+pending["id"].(string), "ka", map[string]bool{"approve": true}); code != http.StatusOK {
		t.Fatalf("grant: %d", code)
	}
	pin := memberPin(t, e, "kc", "pool", "west-deployment")
	if w := pinCall(e, "kc", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": pin}); w.Code != http.StatusOK || west.Load() != 1 {
		t.Fatalf("granted pinned call: %d %s", w.Code, w.Body)
	}
	if ok, err := revokeGrant(e, "carol", capability); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if w := pinCall(e, "kc", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": pin}); w.Code != http.StatusForbidden || west.Load()+east.Load() != 1 {
		t.Fatalf("pin outlived the grant: %d west=%d east=%d", w.Code, west.Load(), east.Load())
	}
}

func TestSessionPinKeyDerivation(t *testing.T) {
	secret := strings.Repeat("s", 32)
	cfg := &config.Config{OIDC: &config.OIDC{SessionSecret: secret}}
	if newSessionPinKey(cfg) != newSessionPinKey(cfg) {
		t.Fatal("pins must survive a restart when a session secret is set")
	}
	if newSessionPinKey(cfg) == newProbeKey(cfg) {
		t.Fatal("pin key must use its own label")
	}
	other := &config.Config{OIDC: &config.OIDC{SessionSecret: strings.Repeat("t", 32)}}
	if newSessionPinKey(cfg) == newSessionPinKey(other) {
		t.Fatal("pin key must depend on the session secret")
	}
	if none := (&config.Config{}); newSessionPinKey(none) == newSessionPinKey(none) {
		t.Fatal("without a session secret the key must be random per process")
	}
}

// Managed upstream errors are rendered by the gateway, so this guards the
// writer directly: a pin is attached only to a committed 2xx.
func TestAttemptWriterSendsSuccessHeaderOnlyOn2xx(t *testing.T) {
	for status, want := range map[int]bool{200: true, 201: true, 400: false, 409: false, 429: false, 500: false} {
		rec := httptest.NewRecorder()
		a := newAttempt(rec)
		a.successHeader = [2]string{sessionPinHeader, "pp1.fixture"}
		a.WriteHeader(status)
		a.release()
		if got := rec.Header().Get(sessionPinHeader) != ""; got != want || rec.Code != status {
			t.Errorf("status %d: pin sent=%v, want %v (code %d)", status, got, want, rec.Code)
		}
	}
}

// Replicas may disagree on the time by a little: a pin from a clock up to a
// minute ahead still verifies, one from further ahead does not.
func TestSessionPinToleratesSmallClockSkew(t *testing.T) {
	e := setup(t)
	west, _ := pinPool(t, e, chatAPI)
	clock := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	e.g.pinNow = func() time.Time { return clock }
	issue := func(ahead time.Duration) string {
		clock = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC).Add(ahead)
		pin := memberPin(t, e, "kb", "pool", "west-deployment")
		clock = time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
		return pin
	}
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": issue(2 * time.Second)}); w.Code != http.StatusOK || west.Load() != 1 {
		t.Fatalf("a pin from a clock 2s ahead must verify: %d %s", w.Code, w.Body)
	}
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": issue(sessionPinSkew + time.Second)}); w.Code != http.StatusBadRequest || west.Load() != 1 {
		t.Fatalf("a pin expiring more than 60s beyond the TTL must be refused: %d %s", w.Code, w.Body)
	}
}

// A pin outlives configuration changes only as far as the deployment does:
// a disabled deployment is temporarily unavailable, one that left the model is unknown.
func TestSessionPinAfterDeploymentDisabledOrDeleted(t *testing.T) {
	e := setup(t)
	west, east := pinPool(t, e, chatAPI)
	pin := memberPin(t, e, "kb", "pool", "west-deployment")
	for _, conn := range e.g.listConnections() {
		if conn.ID == "west-deployment" {
			conn.Deployments[0].Enabled = false
			if _, err := e.g.saveConnection(conn, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": pin}); w.Code != http.StatusServiceUnavailable || west.Load()+east.Load() != 0 {
		t.Fatalf("disabled pinned deployment: %d %s", w.Code, w.Body)
	}
	for _, conn := range e.g.listConnections() {
		if conn.ID == "west-deployment" {
			// The admin API has no deployment delete; moving it to another
			// public model removes it from this model's pool the same way.
			conn.Deployments[0].PublicModel = "elsewhere"
			conn.Deployments[0].Enabled = true
			if _, err := e.g.saveConnection(conn, false); err != nil {
				t.Fatal(err)
			}
		}
	}
	if w := pinCall(e, "kb", "/v1/chat/completions", pinChat, map[string]string{"X-Tollarch-Channel": pin}); w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "invalid_session_pin") || west.Load()+east.Load() != 0 {
		t.Fatalf("pinned deployment left the model: %d %s", w.Code, w.Body)
	}
}

func TestKeyringHierarchyWithoutOIDC_AndRotation(t *testing.T) {
	raw1 := make([]byte, 32)
	raw2 := make([]byte, 32)
	for i := range 32 {
		raw1[i] = byte(0x20 + i)
		raw2[i] = byte(0x80 + i)
	}
	k1 := base64.StdEncoding.EncodeToString(raw1)
	k2 := base64.StdEncoding.EncodeToString(raw2)

	// No OIDC, no TOLLARCH_SESSION_SECRET: two replicas sharing only TOLLARCH_CREDENTIAL_SEAL_KEYS.
	t.Setenv("TOLLARCH_SESSION_SECRET", "")
	t.Setenv(seal.EnvSealKey, "")
	t.Setenv(seal.EnvSealKeys, "k1:"+k1)

	cfgA := &config.Config{Profile: "selfhost"}
	cfgB := &config.Config{Profile: "selfhost"}
	gA := New(cfgA, nil, meter.New(), catalog.New())
	gB := New(cfgB, nil, meter.New(), catalog.New())
	t.Cleanup(func() { gA.Bus.Wait(); gB.Bus.Wait() })

	if gA.pinKey != gB.pinKey || gA.probeKey != gB.probeKey || gA.traceKey != gB.traceKey {
		t.Fatal("replicas without OIDC must derive identical pinKey, probeKey, and traceKey from root seal keyring")
	}
	if gA.pinKey == gA.probeKey || gA.pinKey == [32]byte(gA.traceKey) || gA.probeKey == [32]byte(gA.traceKey) {
		t.Fatal("HKDF subkeys must be domain-separated")
	}
	// Guardrail seed must NOT equal raw master key bytes (must be HKDF-derived via PurposeGuardrailRedact).
	if gA.guardrails.seed == [32]byte(raw1) {
		t.Fatal("guardrail seed leaked raw master sealing key instead of HKDF PurposeGuardrailRedact subkey")
	}
	if gA.guardrailKeyVersion() != gB.guardrailKeyVersion() {
		t.Fatal("replicas must share identical HKDF guardrail keyVersion")
	}

	alice := &access.Principal{User: "alice"}
	pinK1 := gA.issueSessionPin(alice, "coding", "dep-west")
	if got, err := gB.resolvePin(alice, "coding", pinK1, []string{"dep-west", "dep-east"}); err != nil || got != "dep-west" {
		t.Fatalf("replica B failed to verify replica A session pin without OIDC: got=%q err=%v", got, err)
	}

	// Rotate keyring to (k2, k1): replica C still verifies k1 pin and issues k2 pins.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2+",k1:"+k1)
	gC := New(&config.Config{Profile: "selfhost"}, nil, meter.New(), catalog.New())
	t.Cleanup(gC.Bus.Wait)
	if got, err := gC.resolvePin(alice, "coding", pinK1, []string{"dep-west", "dep-east"}); err != nil || got != "dep-west" {
		t.Fatalf("rotated replica C (k2,k1) rejected in-flight k1 pin: got=%q err=%v", got, err)
	}
	pinK2 := gC.issueSessionPin(alice, "coding", "dep-east")

	// Retire k1 -> (k2 only): k2 pin verifies, k1 pin is rejected.
	t.Setenv(seal.EnvSealKeys, "k2:"+k2)
	gD := New(&config.Config{Profile: "selfhost"}, nil, meter.New(), catalog.New())
	t.Cleanup(gD.Bus.Wait)
	if got, err := gD.resolvePin(alice, "coding", pinK2, []string{"dep-west", "dep-east"}); err != nil || got != "dep-east" {
		t.Fatalf("replica D (k2) rejected k2 pin: got=%q err=%v", got, err)
	}
	if _, err := gD.resolvePin(alice, "coding", pinK1, []string{"dep-west", "dep-east"}); err == nil {
		t.Fatal("replica D (k2) accepted retired k1 pin")
	}
}
