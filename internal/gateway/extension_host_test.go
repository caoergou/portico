package gateway

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/extension"
)

type presetFixture struct {
	e     *consentEnv
	ui    *env
	actor *http.Cookie
	dir   string
	sign  ed25519.PrivateKey
}

const presetAddress = "enterprise.guangzhou"
const extensionURL = "/admin/api/extensions"

func presetLab(t *testing.T) *presetFixture {
	e := newConsentEnv(t)
	controlRequest(e, http.MethodGet, nil, 200)
	dir := t.TempDir()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(pub)
	t.Setenv("TOLLARCH_EXTENSION_DIR", dir)
	t.Setenv("TOLLARCH_EXTENSION_PUBLIC_KEY", base64.StdEncoding.EncodeToString(der))
	return &presetFixture{e: e, ui: &env{t: t, g: e.g, srv: e.srv}, actor: issueSessionCookie(t, e.g, "admin", time.Hour), dir: dir, sign: key}
}

func (x *presetFixture) stage(version string, reader bool) extension.Offer {
	x.e.t.Helper()
	permission := `"inference":{"driver":"host-preset","preset":"tencent-token-plan"}`
	if reader {
		permission = `"usage.read":{"driver":"local-report-v1","source":"api"}`
	}
	raw := []byte(`{"schema":2,"id":"enterprise","version":"` + version + `","publisher":"Test","entries":[{"kind":"provider","subtype":"subscription","contract":1,"id":"guangzhou","name":"Enterprise","terms":"https://cloud.tencent.com/document/product/1823/130659","reviewed":"2026-01-01","vendor":"tencent-tokenhub","product":"enterprise","regions":["china"],"capabilities":{` + permission + `}}]}`)
	b, _ := json.Marshal(map[string][]byte{"payload": raw, "signature": ed25519.Sign(x.sign, raw)})
	if err := os.WriteFile(filepath.Join(x.dir, "enterprise.tollarch.json"), b, 0600); err != nil {
		x.e.t.Fatal(err)
	}
	_, catalog, err := extensionDirectory()
	if err != nil || len(catalog.Offers) != 1 {
		x.e.t.Fatalf("fixture not verified: %v", err)
	}
	return catalog.Offers[0]
}

type presetData = map[string]any

func (x *presetFixture) read() presetData {
	x.e.t.Helper()
	status, _, raw := x.ui.doAdminCookie("GET", extensionURL, x.actor, nil)
	var v presetData
	if status != 200 || json.Unmarshal([]byte(raw), &v) != nil {
		x.e.t.Fatalf("read inventory %d", status)
	}
	return v
}
func (x *presetFixture) change(action string, o extension.Offer, extra presetData, want int) {
	x.e.t.Helper()
	state := x.read()
	data := presetData{"plugin": presetAddress, "action": action, "revision": state["revision"], "digest": o.Digest, "origin": o.Origin, "acknowledge_risk": true}
	if facts, ok := state["dependencies"].(presetData); ok {
		if d, ok := facts[presetAddress].(presetData); ok {
			data["preview"] = d["preview"]
		}
	}
	for k, v := range extra {
		data[k] = v
	}
	status, _, raw := x.ui.doAdminCookie("PUT", extensionURL, x.actor, data)
	if status != want {
		x.e.t.Fatalf("%s: %d want %d %.210s", action, status, want, raw)
	}
}

func TestHostPresetInstallation(t *testing.T) {
	x := presetLab(t)
	o := x.stage("1.0.0", false)
	x.change("install", o, presetData{"acknowledge_risk": false}, 400)
	if len(x.read()["installed"].(presetData)) != 0 {
		t.Fatal("declined install made a change")
	}
	x.change("install", o, nil, 200)
	get := func() presetData { return x.read()["installed"].(presetData)[presetAddress].(presetData) }
	if state := get(); state["permission"] != "inference" || state["activation"] != float64(1) {
		t.Fatalf("missing scoped activation: %v", state)
	}
	x.change("disable", o, nil, 200)
	x.change("enable", o, nil, 200)
	if get()["activation"] != float64(3) {
		t.Error("a new approval could resume an old consent")
	}
	v2 := x.stage("2.0.0", false)
	x.change("replace", v2, presetData{"previous": o.Digest, "acknowledge_risk": false}, 400)
	x.change("replace", v2, presetData{"previous": o.Digest}, 200)
	if get()["activation"] != float64(4) || get()["version"] != "2.0.0" {
		t.Fatal("new host version was not selected")
	}
	old := x.stage("1.0.0", false)
	x.change("replace", old, presetData{"previous": v2.Digest}, 200)
	if get()["activation"] != float64(5) {
		t.Fatal("rollback revived the first grant")
	}
	x.change("remove", old, nil, 200)
	reader := x.stage("1.0.0", true)
	x.change("install", reader, nil, 200)
	update := x.stage("2.0.0", false)
	x.change("replace", update, presetData{"previous": reader.Digest}, 400)
	if get()["digest"] != reader.Digest {
		t.Error("a usage reader became an inference source")
	}
	if len(x.e.g.channels.snapshot()) != 0 {
		t.Error("install created an account or model")
	}
}
