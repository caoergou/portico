package gateway

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestProxyIPLookupUsesDirectOnlyForComparison(t *testing.T) {
	e := setup(t)
	var viaProxy, direct atomic.Int32
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		_, _ = w.Write([]byte("192.0.2.4"))
	}))
	defer echo.Close()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.String() != echo.URL+"/" || r.Header.Get("X-API-Key") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected destination or credentials in the custom lookup")
		}
		viaProxy.Add(1)
		_, _ = w.Write([]byte(`{"ip":"2001:db8::1","location":{"country":"United States","city":"Example City"},"isp":{"asn":"AS64496","org":"Example Cloud"},"risk":{"is_datacenter":true}}`))
	}))
	defer proxy.Close()

	t.Setenv(proxyEchoEnv, echo.URL+"/")
	saved, err := e.g.saveProxy("proxy-lab", proxyInput{proxySpec: proxySpec{
		Name: "Lab", Scheme: "http", Address: strings.TrimPrefix(proxy.URL, "http://"),
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	path := "/admin/api/proxies/" + saved.ID
	if status, _, _ := e.do(http.MethodPost, path+"/ip", "kb", map[string]any{}); status != http.StatusForbidden {
		t.Fatalf("member returned %d, want 403", status)
	}
	status, result, _ := e.do(http.MethodPost, path+"/ip", "ka", map[string]any{})
	proxied, _ := result["proxy"].(map[string]any)
	if status != http.StatusOK || proxied["ip"] != "2001:db8::1" || proxied["is_hosting"] != true ||
		proxied["network"] != "Example Cloud" || result["direct"] != nil || viaProxy.Load() != 1 || direct.Load() != 0 {
		t.Fatalf("unexpected proxy-only lookup: code=%d, result=%v, proxy=%d, direct=%d", status, result, viaProxy.Load(), direct.Load())
	}
	status, result, _ = e.do(http.MethodPost, path+"/compare", "ka", map[string]any{})
	directResult, _ := result["direct"].(map[string]any)
	if status != http.StatusOK || directResult["ip"] != "192.0.2.4" || directResult["is_hosting"] != nil || viaProxy.Load() != 2 || direct.Load() != 1 {
		t.Fatalf("unexpected direct comparison: code=%d, result=%v, proxy=%d, direct=%d", status, result, viaProxy.Load(), direct.Load())
	}
}

func TestProxyEchoConfiguration(t *testing.T) {
	t.Setenv(proxyEchoEnv, "")
	if echo := configuredProxyEcho(); echo.url != ipQuerySelfLookup || echo.source != "ipquery" {
		t.Fatal("the default lookup should use IPQuery without setup")
	}
	t.Setenv(proxyEchoEnv, "off")
	if echo := configuredProxyEcho(); echo.url != "" {
		t.Fatal("an explicit off setting should send no lookups")
	}
	t.Setenv(proxyEchoEnv, "file:///tmp/not-an-echo-service")
	if echo := configuredProxyEcho(); echo.url != "" {
		t.Fatal("an invalid custom override must not silently switch providers")
	}
}

func TestProxyEchoDistinguishesMissingAndNegativeHostingFlags(t *testing.T) {
	unknown := parseProxyEcho([]byte(`{"ip":"203.0.113.3","asn":"a custom echo field"}`))
	if unknown.IP != "203.0.113.3" || unknown.IsHosting != nil {
		t.Fatal("a valid legacy response should retain its IP and leave hosting unreported")
	}
	negative := parseProxyEcho([]byte(`{"ip":"203.0.113.3","risk":{"is_datacenter":false}}`))
	if negative.IsHosting == nil || *negative.IsHosting {
		t.Fatal("a negative provider classification must stay distinct from missing data")
	}
	if result := parseProxyEcho([]byte("fe80::1%eth0")); result.State != "failed" {
		t.Fatal("a scoped address is not an exit IP")
	}
}
