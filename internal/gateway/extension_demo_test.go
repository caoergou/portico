package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/caoergou/tollarch/internal/subscription"
)

func TestDemoExtensionPreview(t *testing.T) {
	var g Gateway
	t.Setenv("TOLLARCH_EXTENSION_DIR", "")
	if g.previewExtensions() {
		t.Fatal("a real gateway with no staged directory must not advertise sample data")
	}
	g.UseDemoSubscriptionOrigin("http://127.0.0.1:5619")
	if !g.previewExtensions() {
		t.Fatal("the local simulator should offer a sample")
	}
	t.Setenv("TOLLARCH_EXTENSION_DIR", t.TempDir())
	if g.previewExtensions() {
		t.Fatal("local simulator concealed the operator catalog")
	}
	g.PublicDemo = &PublicDemo{}
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		for _, path := range []string{"extensions", "subscription-providers"} {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(method, "/admin/api/"+path, nil)
			if path == "extensions" {
				g.handleExtensions(w, r)
			} else {
				g.handleSubscriptionProviders(w, r)
			}
			var v struct {
				Demo    bool `json:"demo"`
				Catalog struct {
					Configured bool
					Offers     []any
				}
				Installed          map[string]any
				Providers, Reports []any
				Sample             subscription.Snapshot
			}
			if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil || !v.Demo || v.Catalog.Configured ||
				len(v.Catalog.Offers)+len(v.Installed)+len(v.Providers)+len(v.Reports) != 0 {
				t.Fatalf("%s %s did not isolate the fixture", method, path)
			}
			if path == "subscription-providers" && (v.Sample.State != "ok" || len(v.Sample.Windows) != 1) {
				t.Fatal("missing example balance")
			}
		}
	}
}
