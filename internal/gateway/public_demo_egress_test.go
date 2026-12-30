package gateway

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/caoergou/tollarch/internal/egress"
)

func TestPublicDemoTestsNoProxy(t *testing.T) {
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request left the demo") }))
	defer canary.Close()
	defer egress.Only("127.0.0.1:1")()
	proxy, _ := url.Parse(canary.URL)
	if got := diagnoseProxy(context.Background(), proxy, "http://127.0.0.1:1/"); got.Connection != "failed" {
		t.Errorf("proxy test: %+v", got)
	}
	echo := proxyEcho{url: canary.URL}
	if got := queryProxyEcho(context.Background(), proxy, echo); got.State != "failed" {
		t.Errorf("address through the proxy: %+v", got)
	}
	if got := queryProxyEcho(context.Background(), nil, echo); got.State != "failed" {
		t.Errorf("address without a proxy: %+v", got)
	}
}

func TestPublicDemoPriceCatalogAndModelList(t *testing.T) {
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request left the demo") }))
	defer canary.Close()
	defer egress.Only("127.0.0.1:1")()
	g := connectionTestGateway(t)
	if _, err := connectionFields("probe", "Probe", canary.URL, "", "direct"); !errors.Is(err, egress.ErrPublicDemo) {
		t.Fatal(err)
	}
	if _, err := g.catalogHTTPClientForProfile("direct").Get(canary.URL); !errors.Is(err, egress.ErrPublicDemo) {
		t.Fatal(err)
	}
	if _, err := (proxySpec{Name: "Test", Address: canary.Listener.Addr().String(), Scheme: "http"}).addressURL(); !errors.Is(err, egress.ErrPublicDemo) {
		t.Fatal(err)
	}
}
