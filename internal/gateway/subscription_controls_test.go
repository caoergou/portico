package gateway

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/auth"
)

const controlsURL = "/admin/api/subscription-controls"

type changePreview struct {
	Kind      string `json:"kind"`
	ID        string `json:"id"`
	Paused    bool   `json:"paused"`
	Preview   string `json:"preview"`
	CanResume bool   `json:"can_resume"`
	Models    []struct {
		Model        string   `json:"model"`
		Total        int      `json:"total"`
		Available    int      `json:"available"`
		After        int      `json:"after"`
		Independent  []string `json:"independent"`
		Restoring    []string `json:"restoring"`
		Held         []string `json:"held"`
		ModelPaused  bool     `json:"model_paused"`
		Incompatible bool     `json:"incompatible"`
	} `json:"models"`
	revision int64
}

func (c changePreview) change() map[string]any {
	return map[string]any{"kind": c.Kind, "id": c.ID, "paused": !c.Paused, "preview": c.Preview, "revision": c.revision}
}
func controlRequest(e *consentEnv, method string, in any, want int) []byte {
	e.t.Helper()
	if e.g.Auth == nil {
		e.g.Cfg.PublicURL = "http://tollarch.test"
		var err error
		e.g.Auth, err = auth.New(e.t.Context(), auth.Config{Issuer: "mock", PublicURL: e.g.Cfg.PublicURL})
		if err != nil {
			e.t.Fatal(err)
		}
	}
	ui := &env{t: e.t, g: e.g, srv: e.srv}
	cookie := issueSessionCookie(e.t, e.g, "admin", time.Hour)
	code, _, raw := ui.doAdminCookie(method, controlsURL, cookie, in)
	if code != want {
		e.t.Fatalf("%s %d want %d: %.280s", method, code, want, raw)
	}
	return []byte(raw)
}

func controlFor(t *testing.T, e *consentEnv, kind, id string) changePreview {
	t.Helper()
	var out struct {
		Revision int64           `json:"revision"`
		Controls []changePreview `json:"controls"`
	}
	if err := json.Unmarshal(controlRequest(e, http.MethodGet, nil, 200), &out); err != nil {
		t.Fatal(err)
	}
	for _, c := range out.Controls {
		if c.Kind == kind && c.ID == id {
			c.revision = out.Revision
			if len(c.Models) == 0 || c.Preview == "" {
				t.Fatal("missing impact")
			}
			return c
		}
	}
	t.Fatalf("no control for %s %s", kind, id)
	return changePreview{}
}
func TestSubscriptionControls(t *testing.T) { testSubscriptionControls(t, newConsentEnv(t)) }
func TestPostgresSubscriptionControls(t *testing.T) {
	testSubscriptionControls(t, newConsentEnvOn(t, postgresTestDSN(t)))
}

func testSubscriptionControls(t *testing.T, e *consentEnv) {
	add := func(id string) {
		t.Helper()
		e.account(id, "subscription_quota", "studio", 20)
		e.mustEnable(id, nil)
		e.approve(id)
	}
	e.account("paid", "paygo", "studio", 1)
	e.mustEnable("paid", nil)
	add("alpha")
	for _, method := range []string{"GET", "PUT"} {
		if code, _ := doWaveBJSON(t, e.srv, method, controlsURL, consentBob, nil); code != 403 {
			t.Errorf("member %s %d", method, code)
		}
	}
	stale := e.replica()
	p, err := stale.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	queued, err := stale.g.candidatesForVisibility(p, "studio", ProviderPrefs{}, "", false)
	if err != nil || len(queued) != 1 {
		t.Fatal("missing queued candidate")
	}
	before := controlFor(t, e, "model", "studio")
	if before.Paused || before.Models[0].After != 0 || before.Models[0].Available != 1 || len(before.Models[0].Independent) > 0 {
		t.Fatalf("unexpected impact: %+v", before)
	}
	controlRequest(e, "PUT", before.change(), 200)
	if err := stale.g.checkRoute(p, &queued[0], "studio"); err == nil {
		t.Fatal("queued attempt ignored pause")
	}
	controlRequest(e, "PUT", before.change(), 409)
	stale.call(consentBob, "studio", "alpha", 403, 0)
	stale.g.Bus.Wait()
	add("beta")
	e.call(consentBob, "studio", "beta", 403, 0)
	paused := controlFor(t, e, "model", "studio")
	if !paused.Paused || !paused.CanResume || paused.Models[0].After != 2 {
		t.Fatalf("pending account passed the pause or wrong resume: %+v", paused)
	}
	e.revoke("beta")
	controlRequest(e, "PUT", paused.change(), 409)
	e.revoke("alpha")
	empty := controlFor(t, e, "model", "studio")
	if empty.CanResume || !empty.Paused {
		t.Fatal("resumed without approved accounts")
	}
	controlRequest(e, "PUT", empty.change(), 409)
	e.approve("alpha")
	controlRequest(e, "PUT", controlFor(t, e, "model", "studio").change(), 200)
	e.call(consentBob, "studio", "alpha", 200, 1)
	controlRequest(e, "PUT", controlFor(t, e, "account", "alpha").change(), 200)
	stale.call(consentBob, "studio", "alpha", 403, 0)
	stale.g.Bus.Wait()
	if e.calls("alpha") != 1 || e.calls("paid") != 0 {
		t.Fatal("pause allowed a hidden paid path")
	}
	controlRequest(e, "PUT", controlFor(t, e, "account", "alpha").change(), 200)
	if c := controlFor(t, e, "model", "studio"); c.revision != 4 {
		t.Fatalf("unexpected control writes: %d", c.revision)
	}
}

func TestSubscriptionTwentyPaused(t *testing.T) {
	e, dir := verifiedSubscriptions(t)
	for i := range 20 {
		id := "team" + strconv.Itoa(i)
		e.account(id, "subscription_quota", "studio", 10)
		e.mustEnable(id, nil)
		recordInstance(t, e, dir, id, "weekly")
		e.approve(id)
	}
	for _, id := range []string{"team2", "team8"} {
		controlRequest(e, "PUT", controlFor(t, e, "account", id).change(), 200)
	}
	pause := controlFor(t, e, "model", "studio")
	if m := pause.Models[0]; m.Total != 20 || m.Available != 18 || m.After != 0 {
		t.Fatalf("pause impact %+v", m)
	}
	controlRequest(e, "PUT", pause.change(), 200)
	e.start()
	e.g.agreements = nil
	e.call(consentBob, "studio", "team0", 403, 0)
	resume := controlFor(t, e, "model", "studio")
	if !resume.Paused || resume.Models[0].After != 18 {
		t.Fatal("restart lost a stop")
	}
	controlRequest(e, "PUT", resume.change(), 200)
	p, err := e.g.Access.PrincipalFor("bob")
	if err != nil {
		t.Fatal(err)
	}
	rows, _, err := e.g.channelCandidates(p, "studio", "studio", false, e.g.channels.snapshot())
	if err != nil || len(rows) != 18 {
		t.Fatalf("available after resume %d %v", len(rows), err)
	}
	for _, r := range rows {
		if r.connectionID == "team2" || r.connectionID == "team8" {
			t.Fatal("model resume cleared an account pause")
		}
	}
}

func TestSubscriptionPauseShowsActualAccounts(t *testing.T) {
	e := newConsentEnv(t)
	for _, id := range []string{"alpha", "beta"} {
		e.account(id, "subscription_quota", "studio", 10)
		e.mustEnable(id, nil)
		e.approve(id)
	}
	controlRequest(e, "PUT", controlFor(t, e, "model", "studio").change(), 200)
	alpha := controlFor(t, e, "account", "alpha")
	if !alpha.Models[0].ModelPaused {
		t.Error("missing model pause on account operation")
	}
	controlRequest(e, "PUT", alpha.change(), 200)
	resume := controlFor(t, e, "model", "studio")
	result := resume.Models[0]
	if result.After != 1 || !slices.Equal(result.Restoring, []string{"beta"}) || !slices.Equal(result.Held, []string{"alpha"}) {
		t.Errorf("unclear account outcomes: %+v", result)
	}
	controlRequest(e, "PUT", resume.change(), 200)
	if !controlFor(t, e, "account", "alpha").Paused {
		t.Error("resumed a manually stopped account")
	}
}
