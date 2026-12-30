package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/access"
	"github.com/caoergou/tollarch/internal/hooks"
	"github.com/caoergou/tollarch/internal/meter"
	"github.com/caoergou/tollarch/internal/model"
	"github.com/caoergou/tollarch/internal/provider"
)

// supplierUpstream answers both formats of rowAccount. reply decides per path
// and model; a nil result means a valid completion.
type supplierUpstream struct {
	*httptest.Server
	hits  atomic.Int32
	reply atomic.Pointer[func(path, model string) (int, string)]
}

func newSupplierUpstream(t *testing.T) *supplierUpstream {
	t.Helper()
	up := &supplierUpstream{}
	up.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		up.hits.Add(1)
		raw, _ := io.ReadAll(r.Body)
		var body struct{ Model string }
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		if reply := up.reply.Load(); reply != nil {
			if status, text := (*reply)(r.URL.Path, body.Model); status != 0 {
				w.WriteHeader(status)
				fmt.Fprint(w, text)
				return
			}
		}
		if strings.HasSuffix(r.URL.Path, "/responses") {
			fmt.Fprint(w, `{"id":"r","object":"response","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"OK"}]}],"usage":{"input_tokens":8,"output_tokens":1}}`)
			return
		}
		fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"OK"}}],"usage":{"prompt_tokens":8,"completion_tokens":1}}`)
	}))
	t.Cleanup(up.Close)
	return up
}

func (up *supplierUpstream) set(reply func(path, model string) (int, string)) { up.reply.Store(&reply) }

type supplierTest struct {
	Passed  bool             `json:"passed"`
	Works   bool             `json:"works"`
	Results []supplierResult `json:"results"`
}

func runSupplierTest(t *testing.T, e *env, admin *http.Cookie, body map[string]any) (supplierTest, string) {
	t.Helper()
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/suppliers/test", admin, body)
	var out supplierTest
	if err := json.Unmarshal([]byte(raw), &out); code != http.StatusOK || err != nil {
		t.Fatalf("test supplier: %d %v %s", code, err, raw)
	}
	return out, raw
}

type supplierDirectory struct {
	Suppliers []supplierView               `json:"suppliers"`
	Models    map[string]adminModelSummary `json:"model_summaries"`
	Routes    map[string]adminRouteStats   `json:"route_stats"`
}

func readSuppliers(t *testing.T, e *env, admin *http.Cookie) supplierDirectory {
	t.Helper()
	code, _, raw := e.doAdminCookie(http.MethodGet, "/admin/api/channels", admin, nil)
	var out supplierDirectory
	if err := json.Unmarshal([]byte(raw), &out); code != http.StatusOK || err != nil {
		t.Fatalf("read suppliers: %d %v", code, err)
	}
	return out
}

func (d supplierDirectory) of(t *testing.T, conn, model string) supplierView {
	t.Helper()
	var found []supplierView
	for _, s := range d.Suppliers {
		if s.ConnectionID == conn && s.Model == model {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s supplies %s through %d rows, want one", conn, model, len(found))
	}
	return found[0]
}

func putSupplier(t *testing.T, e *env, admin *http.Cookie, body map[string]any, want int) string {
	t.Helper()
	code, _, raw := e.doAdminCookie(http.MethodPut, "/admin/api/suppliers", admin, body)
	if code != want {
		t.Fatalf("write supplier: %d, want %d: %s", code, want, raw)
	}
	return raw
}

func liveDeployments(t *testing.T, e *env, conn, model string) []Deployment {
	t.Helper()
	c, ok := e.g.findConnection(conn)
	if !ok {
		t.Fatalf("account %s missing", conn)
	}
	return slices.DeleteFunc(c.Deployments, func(d Deployment) bool { return d.archivedAt != nil || d.PublicModel != model })
}

func TestSupplierStatusFollowsTestsAndProviderFailures(t *testing.T) {
	const id = "r"
	rows := []Channel{{ID: id, UpstreamModel: "m"}}
	ok := meter.Attempt{Status: "ok", HTTPStatus: 200}
	invalid := meter.Attempt{Status: "error", HTTPStatus: 400}
	server := meter.Attempt{Status: "unknown", HTTPStatus: 503}
	unreachable := meter.Attempt{Status: "error", FailureStage: model.StageConnect}
	broken := meter.Attempt{Status: "unknown", HTTPStatus: 200, FailureStage: model.StageReading}
	key := meter.Attempt{Status: "error", HTTPStatus: 401, FailureClass: "key_invalid"}
	long := meter.Attempt{Status: "error", HTTPStatus: 400, FailureClass: "context_too_long"}
	test := func(a meter.Attempt) meter.Attempt { a.Test = true; return a }
	ten := slices.Repeat([]meter.Attempt{invalid}, 10)
	for name, tc := range map[string]struct {
		newestFirst []meter.Attempt
		want        string
	}{
		"nothing":                                 {nil, supplierUntested},
		"only refused requests":                   {ten, supplierUntested},
		"ten invalid requests after a success":    {append(slices.Clone(ten), ok), supplierWorking},
		"refused content and long input":          {[]meter.Attempt{long, {Status: "error", HTTPStatus: 400, FailureClass: "content_refused"}, long, ok}, supplierWorking},
		"two failures after a success":            {[]meter.Attempt{server, unreachable, ok}, supplierWorking},
		"three failures after a success":          {[]meter.Attempt{server, unreachable, key, ok}, supplierFailing},
		"three failures with refusals between":    {[]meter.Attempt{server, invalid, broken, long, key, ok}, supplierFailing},
		"a success ends the run":                  {[]meter.Attempt{ok, server, server, server}, supplierWorking},
		"failed test after successes":             {[]meter.Attempt{test(invalid), ok, ok}, supplierFailing},
		"passed test after failures":              {[]meter.Attempt{test(ok), server, server, server}, supplierWorking},
		"one failure after a failed test":         {[]meter.Attempt{server, test(invalid), ok}, supplierFailing},
		"every known request failed":              {[]meter.Attempt{key}, supplierFailing},
		"another provider model does not count":   {[]meter.Attempt{{Status: "ok", UpstreamModel: "old"}}, supplierUntested},
		"a refusal inside the gateway is no sign": {[]meter.Attempt{{Status: "error", FailureStage: model.StageNotSent}}, supplierUntested},
	} {
		t.Run(name, func(t *testing.T) {
			log := newSupplierLog(rows)
			for _, a := range tc.newestFirst {
				a.DeploymentID = id
				if a.UpstreamModel == "" {
					a.UpstreamModel = "m"
				}
				log.add(meter.StatsRow{Status: a.Status, Attempts: []meter.Attempt{a}})
			}
			if got, _ := log.status(id); got != tc.want {
				t.Errorf("status %q, want %q", got, tc.want)
			}
		})
	}
	log := newSupplierLog(rows)
	canceled := meter.Attempt{DeploymentID: id, UpstreamModel: "m", Status: "unknown", FailureStage: model.StageNoReply}
	for range 5 {
		log.add(meter.StatsRow{Status: "aborted", Attempts: []meter.Attempt{canceled}})
	}
	if got, _ := log.status(id); got != supplierUntested {
		t.Errorf("client cancellations made the status %q", got)
	}
	var unread *supplierLog
	if got, _ := unread.status(id); got != supplierUnknown {
		t.Errorf("unreadable records made the status %q", got)
	}
}

func TestSupplierTestCoversEveryFormatAndDecidesTheStatus(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	routes := func() map[string]any { return map[string]any{"routes": routeRefs(t, e, "rows", "model-a")} }

	before := readSuppliers(t, e, admin)
	if s := before.of(t, "rows", "model-a"); s.Status != supplierUntested || len(s.Formats) != 2 || s.TestRequests != 2 {
		t.Fatalf("a supplier nobody used: %+v", s)
	}
	up.hits.Store(0)
	if got, raw := runSupplierTest(t, e, admin, routes()); !got.Passed || !got.Works || len(got.Results) != 2 || up.hits.Load() != 2 {
		t.Fatalf("both formats answer: %d requests, %s", up.hits.Load(), raw)
	}
	if s := readSuppliers(t, e, admin); s.of(t, "rows", "model-a").Status != supplierWorking || s.Models["model-a"].SupplierStatus != supplierWorking {
		t.Fatalf("after a passed test: %+v", s.Suppliers)
	}

	// One format fails: the supplier still works and the failure names the format.
	const sentence = "model not enabled for this workspace"
	refuse := func(path, _ string) (int, string) {
		return http.StatusBadRequest, `{"error":{"message":"` + sentence + ` test-r0w5-rows","code":"InvalidParameter"}}`
	}
	up.set(func(path, m string) (int, string) {
		if strings.HasSuffix(path, "/responses") {
			return refuse(path, m)
		}
		return 0, ""
	})
	got, raw := runSupplierTest(t, e, admin, routes())
	if got.Passed || !got.Works {
		t.Fatalf("one format fails: %s", raw)
	}
	s := readSuppliers(t, e, admin).of(t, "rows", "model-a")
	if s.Status != supplierWorking {
		t.Fatalf("one working format: %+v", s)
	}
	for _, f := range s.Formats {
		if (f.Protocol == "openai-responses") != (f.Failure != nil) {
			t.Fatalf("failure on the wrong format: %+v", s.Formats)
		}
		if f.Failure != nil && (f.Failure.HTTPStatus != 400 || !strings.HasPrefix(f.Failure.Message, sentence) || f.Failure.RequestID == "" || f.Failure.Reason != "http_error") {
			t.Fatalf("failure: %+v", f.Failure)
		}
	}

	// Both fail: never shown as working, and the key stays out.
	up.set(refuse)
	_, raw = runSupplierTest(t, e, admin, routes())
	after := readSuppliers(t, e, admin)
	if s := after.of(t, "rows", "model-a"); s.Status != supplierFailing || after.Models["model-a"].SupplierStatus != supplierFailing {
		t.Fatalf("after a failed test: %+v", s)
	}
	if strings.Contains(raw, "test-r0w5-rows") {
		t.Fatalf("the test leaked the key: %s", raw)
	}
	if s := after.of(t, "rows", "model-b"); s.Status != supplierUntested {
		t.Fatalf("another model of the account changed: %+v", s)
	}
}

func TestMemberRequestsDecideTheSupplierStatus(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	key, _, err := e.g.Access.CreateKey("bob", "laptop")
	if err != nil {
		t.Fatal(err)
	}
	send := func(n int, reply func(path, model string) (int, string)) string {
		up.set(reply)
		for range n {
			pinCall(e, key, "/v1/chat/completions", `{"model":"model-b","messages":[{"role":"user","content":"hi"}]}`, nil)
		}
		return readSuppliers(t, e, admin).of(t, "rows", "model-b").Status
	}
	if got := send(1, func(_, _ string) (int, string) { return 0, "" }); got != supplierWorking {
		t.Fatalf("after a success: %s", got)
	}
	invalid := func(_, _ string) (int, string) {
		return 400, `{"error":{"message":"bad parameter","code":"InvalidParameter"}}`
	}
	if got := send(10, invalid); got != supplierWorking {
		t.Fatalf("ten invalid requests made the supplier %s", got)
	}
	down := func(_, _ string) (int, string) { return 503, `{"error":{"message":"down"}}` }
	if got := send(2, down); got != supplierWorking {
		t.Fatalf("two server errors made the supplier %s", got)
	}
	if got := send(1, down); got != supplierFailing {
		t.Fatalf("three server errors left the supplier %s", got)
	}
}

func TestSupplierTestNamesTheCause(t *testing.T) {
	catalogTestSealKey(t)
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	for name, tc := range map[string]struct {
		reply  func(path, model string) (int, string)
		base   string
		deny   bool
		reason string
	}{
		"provider refusal": {reply: func(_, _ string) (int, string) { return 422, `{"error":{"message":"no"}}` }, reason: "http_error"},
		"invalid key": {reply: func(_, _ string) (int, string) {
			return 401, `{"error":{"message":"bad key","code":"invalid_api_key"}}`
		}, reason: causeKeyInvalid},
		"unusable reply": {reply: func(_, _ string) (int, string) { return 200, `{"choices":[]}` }, reason: "unusable_reply"},
		"unreachable":    {base: closed.URL, reason: model.StageConnect},
		"timeout": {reply: func(_, _ string) (int, string) {
			time.Sleep(300 * time.Millisecond)
			return 0, ""
		}, reason: "timeout"},
		"spending limit": {deny: true, reason: causeLimit},
	} {
		t.Run(name, func(t *testing.T) {
			e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
			up := newSupplierUpstream(t)
			if tc.reply != nil {
				up.set(tc.reply)
			}
			base := tc.base
			if base == "" {
				base = up.URL
			}
			rowAccount(t, e, admin, "rows", base+"/v1")
			if name == "timeout" {
				old := model.SetResponseHeaderTimeout(50 * time.Millisecond)
				defer model.SetResponseHeaderTimeout(old)
			}
			if tc.deny {
				e.g.Bus.On(hooks.QuotaReserve, "test/deny", 1, func(context.Context, any) (any, error) { return nil, access.ErrBudget })
			}
			got, raw := runSupplierTest(t, e, admin, map[string]any{"routes": routeRefs(t, e, "rows", "model-b")})
			if got.Passed || got.Works || len(got.Results) != 1 || got.Results[0].Reason != tc.reason || got.Results[0].RequestID == "" {
				t.Fatalf("want %q: %s", tc.reason, raw)
			}
			row, _ := e.g.Ledger.QueryHistory(t.Context(), meter.UsageFilter{RequestID: got.Results[0].RequestID})
			if len(row) != 1 {
				t.Fatalf("the test left %d records", len(row))
			}
			want := supplierFailing
			if tc.deny {
				want = supplierUntested // the gateway refused: that says nothing about the supplier
				if up.hits.Load() != 0 {
					t.Fatal("a refused test reached the provider")
				}
			}
			if s := readSuppliers(t, e, admin).of(t, "rows", "model-b"); s.Status != want {
				t.Fatalf("status %q, want %q", s.Status, want)
			}
		})
	}
}

func TestSupplierSettingsChangeEveryFormatOrNone(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, member := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	card := map[string]any{"currency": "USD", "input_microdollars_per_1m": 2_000_000, "output_microdollars_per_1m": 4_000_000}
	change := func(settings map[string]any) map[string]any {
		return map[string]any{"routes": routeRefs(t, e, "rows", "model-a"), "settings": settings}
	}
	before := liveDeployments(t, e, "rows", "model-a")

	partial := change(map[string]any{"upstream_model": "next"})
	partial["routes"] = partial["routes"].([]map[string]any)[:1]
	putSupplier(t, e, admin, partial, http.StatusConflict)
	putSupplier(t, e, admin, change(map[string]any{"upstream_model": "has space"}), http.StatusBadRequest)
	putSupplier(t, e, admin, change(map[string]any{"input_modalities": []string{"pdf"}}), http.StatusBadRequest)
	putSupplier(t, e, admin, change(map[string]any{"protocol": "anthropic"}), http.StatusBadRequest)
	putSupplier(t, e, member, change(map[string]any{"upstream_model": "next"}), http.StatusForbidden)
	if after := liveDeployments(t, e, "rows", "model-a"); !slices.EqualFunc(before, after, deploymentsEqual) {
		t.Fatalf("a refused write changed the supplier: %+v", after)
	}

	// Testing unsaved settings reaches the new model and changes nothing saved.
	up.set(func(_, m string) (int, string) {
		if m == "next" {
			return http.StatusServiceUnavailable, `{"error":{"message":"down"}}`
		}
		return 0, ""
	})
	runSupplierTest(t, e, admin, change(nil))
	health, conn := e.g.RouterHealth(), mustConnection(t, e, "rows")
	for range 3 {
		if got, raw := runSupplierTest(t, e, admin, change(map[string]any{"upstream_model": "next", "rate_card": card})); got.Works {
			t.Fatalf("the draft was not tested: %s", raw)
		}
	}
	if after := mustConnection(t, e, "rows"); after.Revision != conn.Revision || !slices.EqualFunc(conn.Deployments, after.Deployments, deploymentsEqual) {
		t.Fatal("a draft test changed the saved settings")
	}
	for id, h := range e.g.RouterHealth() {
		if h != health[id] {
			t.Fatalf("a draft test changed routing health: %+v", h)
		}
	}
	if s := readSuppliers(t, e, admin).of(t, "rows", "model-a"); s.Status != supplierWorking {
		t.Fatalf("a draft test of another model changed the status: %+v", s)
	}

	audits := auditCount(t, e, "supplier.update")
	putSupplier(t, e, admin, change(map[string]any{"upstream_model": "next", "rate_card": card, "input_modalities": []string{"text"}}), http.StatusOK)
	for _, d := range liveDeployments(t, e, "rows", "model-a") {
		if d.UpstreamModel != "next" || !d.Enabled || !slices.Equal(d.InputModalities, []string{"text"}) || auditRate(d.rateCardID) != "USD 2 / 4" {
			t.Fatalf("format %s kept old settings: %+v", d.Protocol, d)
		}
	}
	if n := auditCount(t, e, "supplier.update"); n != audits+1 {
		t.Fatalf("one save left %d audit records", n-audits)
	}
	// The earlier test of these exact settings now describes the saved supplier.
	if s := readSuppliers(t, e, admin).of(t, "rows", "model-a"); s.Status != supplierFailing {
		t.Fatalf("after saving what failed the test: %+v", s)
	}
	putSupplier(t, e, admin, change(map[string]any{"upstream_model": "next"}), http.StatusOK)
	if n := auditCount(t, e, "supplier.update"); n != audits+1 {
		t.Fatal("an unchanged save wrote an audit record")
	}
}

func mustConnection(t *testing.T, e *env, id string) Connection {
	t.Helper()
	c, ok := e.g.findConnection(id)
	if !ok {
		t.Fatalf("account %s missing", id)
	}
	return c
}

func TestSupplierSettingsKeepDifferences(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	conn := mustConnection(t, e, "rows")
	conn.Deployments[0].InputModalities = []string{"text"}
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatal(err)
	}
	putSupplier(t, e, admin, map[string]any{"routes": routeRefs(t, e, "rows", "model-a"), "settings": map[string]any{"upstream_model": "next"}}, http.StatusOK)
	got := liveDeployments(t, e, "rows", "model-a")
	if !slices.Equal(got[0].InputModalities, []string{"text"}) || got[1].InputModalities != nil {
		t.Fatalf("a field nobody edited changed: %+v", got)
	}
	// Taking the provider model of another row would merge the two rows.
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/rows/publish", admin,
		e.publishBody("rows", []any{map[string]any{"upstream_model": "second", "public_model": "model-a"}}, nil))
	// It comes in the two formats this custom account already uses.
	if code != http.StatusOK || len(liveDeployments(t, e, "rows", "model-a")) != 4 {
		t.Fatalf("add a second provider model: %d %s", code, raw)
	}
	var refs []map[string]any
	for _, d := range liveDeployments(t, e, "rows", "model-a") {
		if d.UpstreamModel == "next" {
			refs = append(refs, map[string]any{"id": d.ID, "revision": d.Revision})
		}
	}
	putSupplier(t, e, admin, map[string]any{"routes": refs, "settings": map[string]any{"upstream_model": "second"}}, http.StatusBadRequest)
}

// Turning one kind of input on or off leaves the other kinds of every format
// as they are, also when the formats differ and when a kind is unknown here.
func TestSupplierInputSwitchKeepsTheOtherKinds(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	set := func(policies ...[]string) {
		t.Helper()
		conn := mustConnection(t, e, "rows")
		for i := range policies {
			conn.Deployments[i].InputModalities = policies[i]
		}
		if _, err := e.g.saveConnection(conn, false); err != nil {
			t.Fatal(err)
		}
	}
	put := func(inputs map[string]any, status int) {
		t.Helper()
		putSupplier(t, e, admin, map[string]any{"routes": routeRefs(t, e, "rows", "model-a"), "settings": map[string]any{"inputs": inputs}}, status)
	}
	want := func(step string, policies ...[]string) {
		t.Helper()
		for i, d := range liveDeployments(t, e, "rows", "model-a") {
			if !slices.Equal(d.InputModalities, policies[i]) || (d.InputModalities == nil) != (policies[i] == nil) {
				t.Fatalf("%s: %s has %v, want %v", step, d.Protocol, d.InputModalities, policies[i])
			}
		}
	}
	set([]string{"text", "image", "video"}, []string{"text", "video"})
	put(map[string]any{"image": false}, http.StatusOK)
	want("pictures off", []string{"text", "video"}, []string{"text", "video"})
	put(map[string]any{"image": true}, http.StatusOK)
	want("pictures on again", []string{"text", "image", "video"}, []string{"text", "image", "video"})
	put(map[string]any{"video": false}, http.StatusOK)
	want("video off", []string{"text", "image"}, []string{"text", "image"})

	// Without a policy every kind passes: "on" changes nothing, "off" names the rest.
	set(nil, []string{"text"})
	put(map[string]any{"video": true}, http.StatusOK)
	want("video on", nil, []string{"text", "video"})
	put(map[string]any{"video": false}, http.StatusOK)
	want("video off", []string{"text", "image"}, []string{"text"})

	for _, wrong := range []map[string]any{{"text": false}, {"audio": true}} {
		put(wrong, http.StatusBadRequest)
	}
	d := Deployment{InputModalities: []string{"text", "image"}, laterInputs: []string{"audio"}}
	if err := (supplierSettings{Inputs: map[string]bool{"video": true}}).apply(&d); err != nil || !slices.Equal(d.storedInputs(), []string{"text", "image", "video", "audio"}) {
		t.Fatalf("a kind of a later release was lost: %v %v", d.storedInputs(), err)
	}
}

func supplierSwitchKeepsFormats(t *testing.T, e *env, admin *http.Cookie, reload func() *env) {
	t.Helper()
	enabled := func(e *env) map[string]bool {
		out := map[string]bool{}
		for _, d := range liveDeployments(t, e, "rows", "model-a") {
			out[d.Protocol] = d.Enabled
		}
		return out
	}
	// The Responses format was switched off on its own, before suppliers existed.
	conn := mustConnection(t, e, "rows")
	for i := range conn.Deployments {
		if conn.Deployments[i].ID == "rows-a-resp" {
			conn.Deployments[i].Enabled = false
		}
	}
	if _, err := e.g.saveConnection(conn, false); err != nil {
		t.Fatal(err)
	}
	flip := func(e *env, on bool) {
		if err := e.g.switchSupplier(refsOf(t, e, "rows", "model-a"), on, e.g.defaultAuditActor()); err != nil {
			t.Fatal(err)
		}
	}
	flip(e, false)
	if got := enabled(e); got["openai-chat"] || got["openai-responses"] {
		t.Fatalf("still on after disabling: %v", got)
	}
	e = reload()
	flip(e, true)
	if got := enabled(e); !got["openai-chat"] || got["openai-responses"] {
		t.Fatalf("enabling again: %v, want only the format that was on", got)
	}
}

func refsOf(t *testing.T, e *env, conn, model string) []routeRef {
	t.Helper()
	var out []routeRef
	for _, d := range liveDeployments(t, e, conn, model) {
		out = append(out, routeRef{ID: d.ID, Revision: d.Revision})
	}
	return out
}

func TestSwitchingASupplierKeepsFormatsThatWereOff(t *testing.T) {
	catalogTestSealKey(t)
	dir := t.TempDir()
	e, admin, _ := newVaultTestEnv(t, dir, true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	supplierSwitchKeepsFormats(t, e, admin, func() *env {
		if err := e.g.Access.Close(); err != nil {
			t.Fatal(err)
		}
		restarted, _, _ := newVaultTestEnv(t, dir, true)
		return restarted
	})
}

func TestSwitchingASupplierPostgres(t *testing.T) {
	catalogTestSealKey(t)
	dsn := postgresTestDSN(t)
	e := postgresFixture(t, dsn)
	up := newSupplierUpstream(t)
	session := httptest.NewRecorder()
	setSession(e.g, session, "alice", time.Hour)
	admin := session.Result().Cookies()[0]
	rowAccount(t, e, admin, "rows", up.URL+"/v1")
	supplierSwitchKeepsFormats(t, e, admin, func() *env {
		if err := e.g.LoadChannels(); err != nil {
			t.Fatal(err)
		}
		return e
	})
	renameMovesAccess(t, e)
}

func TestSupplierWithoutKeyIsFailing(t *testing.T) {
	rows := []Channel{{ID: "a", ConnectionID: "c", PublicModel: "m", UpstreamModel: "u", Enabled: true}}
	log := newSupplierLog(rows)
	log.add(meter.StatsRow{Status: "ok", Attempts: []meter.Attempt{{DeploymentID: "a", UpstreamModel: "u", Status: "ok"}}})
	got := supplierViews(rows, map[string]channelStatusEntry{"a": {State: "missing_credential"}}, nil, &recentCalls{log: log})[0]
	if got.Status != supplierFailing || got.Problem != "missing_credential" || got.Skipped {
		t.Fatalf("a supplier the gateway cannot call: %+v", got)
	}
	until := time.Now().Add(time.Minute)
	health := map[string]DeploymentHealth{"a": {ConnectionID: "c", State: HealthCooldown, CooldownUntil: until}}
	got = supplierViews(rows, map[string]channelStatusEntry{"a": {State: "cooldown"}}, health, &recentCalls{log: log})[0]
	if got.Status != supplierWorking || !got.Skipped || got.SkippedUntil == nil || !got.SkippedUntil.Equal(until) {
		t.Fatalf("a supplier routing skips for now: %+v", got)
	}
}

func TestAddingASupplierJoinsTheModelAsLastBackup(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	rowAccount(t, e, admin, "first", up.URL+"/v1")
	createSyncTestConnection(t, e, admin, "second", up.URL+"/v1", "test-p1u4-7b29-5", nil, nil)
	code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/second/publish", admin,
		e.publishBody("second", []any{map[string]any{"upstream_model": "vendor/model-a", "public_model": "model-a"}}, nil))
	added := liveDeployments(t, e, "second", "model-a")
	if code != http.StatusOK || len(added) != 1 || !added[0].Enabled || added[0].UpstreamModel != "vendor/model-a" {
		t.Fatalf("add a supplier: %d %s", code, raw)
	}
	for _, d := range liveDeployments(t, e, "first", "model-a") {
		if d.Priority <= added[0].Priority {
			t.Fatalf("the new supplier is not last: %d vs %d", added[0].Priority, d.Priority)
		}
	}
	// The same provider model can also be published under its own name.
	if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections/second/publish", admin,
		e.publishBody("second", []any{map[string]any{"upstream_model": "vendor/model-a", "public_model": "own"}}, nil)); code != http.StatusOK || len(liveDeployments(t, e, "second", "own")) != 1 {
		t.Fatalf("second name: %d %s", code, raw)
	}
}

func TestBare404IsNotAMissingModel(t *testing.T) {
	missing := string(provider.FailureModelNotFound)
	for _, tc := range []struct {
		a    meter.Attempt
		want string
	}{
		{meter.Attempt{HTTPStatus: 404, FailureClass: missing, ErrorCode: "unknown_url", ProviderMessage: "Unknown request URL."}, "http_error"},
		{meter.Attempt{HTTPStatus: 404, FailureClass: missing, ErrorCode: "model_not_found"}, causeModelNotFound},
		{meter.Attempt{HTTPStatus: 404, FailureClass: missing, ProviderMessage: "The model `x` does not exist."}, causeModelNotFound},
		{meter.Attempt{HTTPStatus: 400, FailureClass: missing}, causeModelNotFound},
	} {
		if got := attemptReason(tc.a); got != tc.want {
			t.Errorf("%+v: %q, want %q", tc.a, got, tc.want)
		}
	}
}

// One row of the model list has a provider, a price and a status. All three
// belong to the first provider in routing order, also when accounts share a
// priority and while requests pass over the first one.
func TestTheModelListDescribesOneSupplier(t *testing.T) {
	catalogTestSealKey(t)
	e, admin, _ := newVaultTestEnv(t, t.TempDir(), true)
	up := newSupplierUpstream(t)
	// The accounts sort the other way round than their routes.
	account := func(id, route string, input int) {
		t.Helper()
		body := map[string]any{"id": id, "name": id, "base_url": up.URL + "/" + id + "/v1", "provider": "custom-relay", "proxy": "direct", "api_key": "sk-" + id + "-key",
			"deployments": []map[string]any{{"id": route, "name": "shared", "protocol": "openai-chat", "public_model": "shared", "upstream_model": "shared",
				"rate_card": map[string]any{"currency": "USD", "input_microdollars_per_1m": input * 1_000_000, "output_microdollars_per_1m": 9_000_000}}}}
		if code, _, raw := e.doAdminCookie(http.MethodPost, "/admin/api/connections", admin, body); code != http.StatusCreated {
			t.Fatalf("create %s: %d %s", id, code, raw)
		}
	}
	enable := func(id string, on bool) {
		t.Helper()
		putSupplier(t, e, admin, map[string]any{"routes": routeRefs(t, e, id, "shared"), "enabled": on}, http.StatusOK)
	}
	account("alpha", "z-route", 7)
	account("zeta", "a-route", 1)
	enable("alpha", true)
	enable("zeta", true)
	check := func(when, first string, input float64, status, note string) {
		t.Helper()
		s := readSuppliers(t, e, admin).Models["shared"]
		if s.FirstSupplier == nil || *s.FirstSupplier != (supplierRef{first, "shared"}) || s.Price == nil || *s.Price.Input != input ||
			s.SupplierStatus != status || s.SupplierNote != note {
			t.Fatalf("%s: supplier %+v, price %+v, status %s %q; want %s at %v, %s %q", when, s.FirstSupplier, s.Price, s.SupplierStatus, s.SupplierNote, first, input, status, note)
		}
	}
	check("equal priority", "zeta", 1, supplierUntested, "")
	if order := readSuppliers(t, e, admin).Suppliers; order[0].ConnectionID != "zeta" {
		t.Fatalf("suppliers are not in routing order: %+v", order)
	}

	up.set(func(path, _ string) (int, string) {
		if strings.HasPrefix(path, "/zeta/") {
			return http.StatusUnauthorized, `{"error":{"message":"bad key","code":"invalid_api_key"}}`
		}
		return 0, ""
	})
	runSupplierTest(t, e, admin, map[string]any{"routes": routeRefs(t, e, "alpha", "shared")})
	runSupplierTest(t, e, admin, map[string]any{"routes": routeRefs(t, e, "zeta", "shared")})
	row, _ := e.g.findChannel("a-route")
	e.g.router().finishAttempt(e.g, row.ConnectionID, row.ID, row.Revision, e.g.channelRuntimeTag(row), false, http.StatusTooManyRequests, nil, "60", false)
	if s := readSuppliers(t, e, admin).of(t, "zeta", "shared"); !s.Skipped {
		t.Fatalf("requests still go to the first one: %+v", s)
	}
	check("the first one fails and is passed over", "zeta", 1, supplierFailing, "backup_working")

	enable("zeta", false)
	check("the first one is off", "alpha", 7, supplierWorking, "")
	enable("alpha", false)
	check("all are off", "zeta", 1, supplierDisabled, "")
}

// Requests never go to a route that is off or to an account without a key, so
// neither decides which provider describes the model.
func TestTheFirstSupplierIsTheOneThatRequestsReachFirst(t *testing.T) {
	route := func(account, id string, priority int32, enabled bool) Channel {
		return Channel{ConnectionID: account, ID: id, PublicModel: "m", UpstreamModel: "m", Priority: priority, Enabled: enabled}
	}
	for _, tc := range []struct {
		name  string
		rows  []Channel
		keyed string // the route without a key
		want  string
	}{
		{"a format that is off", []Channel{route("a", "a-chat", 20, false), route("a", "a-messages", 5, true), route("b", "b-chat", 10, true)}, "", "b"},
		{"an account that is off", []Channel{route("a", "a-chat", 20, false), route("b", "b-chat", 10, true)}, "", "b"},
		{"an account without a key", []Channel{route("a", "a-chat", 20, true), route("b", "b-chat", 10, true)}, "a-chat", "b"},
		{"only an account without a key", []Channel{route("a", "a-chat", 20, false), route("b", "b-chat", 10, true)}, "b-chat", "b"},
		{"everything on", []Channel{route("a", "a-chat", 20, true), route("b", "b-chat", 10, true)}, "", "a"},
		{"everything off", []Channel{route("a", "a-chat", 20, false), route("b", "b-chat", 10, false)}, "", "a"},
	} {
		sortChannels(tc.rows)
		statuses := map[string]channelStatusEntry{}
		for _, c := range tc.rows {
			statuses[c.ID] = channelStatusEntry{State: "ready"}
			if c.ID == tc.keyed {
				statuses[c.ID] = channelStatusEntry{State: "missing_credential"}
			}
		}
		views := supplierViews(tc.rows, statuses, nil, &recentCalls{log: newSupplierLog(tc.rows)})
		first := firstSupplier(views)
		if first.ConnectionID != tc.want {
			t.Errorf("%s: %q describes the model, want %q", tc.name, first.ConnectionID, tc.want)
		}
		if status, _ := modelSupplierStatus(views); status != first.Status {
			t.Errorf("%s: the status %q is not the one of the first provider, %q", tc.name, status, first.Status)
		}
	}
}

// The state of an account comes from the results of its models, so that it can
// not read healthy above a model that fails.
func TestAnAccountIsAsHealthyAsItsModels(t *testing.T) {
	view := func(statuses ...string) (out []supplierView) {
		for _, s := range statuses {
			out = append(out, supplierView{ConnectionID: "a", Status: s})
		}
		return append(out, supplierView{ConnectionID: "b", Status: supplierWorking})
	}
	for _, tc := range []struct {
		models []string
		want   accountResult
	}{
		{[]string{supplierFailing}, accountResult{supplierFailing, 1, 1}},
		{[]string{supplierWorking, supplierFailing, supplierUntested, supplierDisabled}, accountResult{supplierFailing, 1, 3}},
		{[]string{supplierUntested, supplierDisabled}, accountResult{supplierUntested, 0, 1}},
		{[]string{supplierUntested, supplierWorking}, accountResult{supplierWorking, 0, 2}},
		{[]string{supplierUnknown, supplierFailing}, accountResult{supplierUnknown, 1, 2}},
		{[]string{supplierDisabled}, accountResult{supplierDisabled, 0, 0}},
	} {
		got := accountResults(view(tc.models...))
		if got["a"] != tc.want || got["b"] != (accountResult{supplierWorking, 0, 1}) {
			t.Errorf("%v: %+v, want %+v", tc.models, got, tc.want)
		}
	}
}
