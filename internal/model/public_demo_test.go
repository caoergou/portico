package model

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/manifest"
)

func TestPublicDemoReachesOnlyItsProvider(t *testing.T) {
	var left, looked atomic.Int32
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { left.Add(1) }))
	defer canary.Close()
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, canary.URL, http.StatusTemporaryRedirect)
		}
	}))
	defer provider.Close()
	_, port, _ := strings.Cut(provider.Listener.Addr().String(), ":")
	lookup, system := lookupEgressIPs, systemProxyFunc
	defer func() { lookupEgressIPs, systemProxyFunc = lookup, system }()
	lookupEgressIPs = func(context.Context, string) ([]netip.Addr, error) {
		looked.Add(1)
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	defer egress.Only(provider.Listener.Addr().String())()

	send := func(m *manifest.Manifest, address string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := DoChannelRequest(m, req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	through := func(address string) *manifest.Manifest {
		u, _ := url.Parse(address)
		return &manifest.Manifest{ProxyProfile: "proxy-test", ProxyURL: u}
	}
	for _, m := range []*manifest.Manifest{nil, {ProxyProfile: "direct"}, {ProxyProfile: "system"}, through(provider.URL)} {
		if err := send(m, provider.URL+"/v1"); err != nil {
			t.Fatalf("the simulated provider is not reached: %v", err)
		}
	}
	for name, err := range map[string]error{
		"another port":            send(nil, canary.URL),
		"a name for the provider": send(nil, "http://provider.example:"+port),
		"localhost":               send(nil, "http://localhost:"+port),
		"a public address":        send(nil, "https://api.example/v1/models"),
		"metadata":                send(nil, "http://169.254.169.254/latest"),
		"a proxy":                 send(through(canary.URL), provider.URL),
		"a SOCKS proxy":           send(through("socks5h://"+canary.Listener.Addr().String()), provider.URL),
		"the provider as a proxy": send(through(provider.URL), "http://api.example/"),
	} {
		if !errors.Is(err, egress.ErrPublicDemo) || !errors.Is(err, ErrBlockedAddress) {
			t.Errorf("%s: %v", name, err)
		}
	}
	systemProxyFunc = func(*http.Request) (*url.URL, error) { return url.Parse(canary.URL) }
	if err := send(nil, provider.URL); !errors.Is(err, egress.ErrPublicDemo) {
		t.Errorf("the proxy of the host: %v", err)
	}
	if err := send(&manifest.Manifest{ProxyProfile: "direct"}, provider.URL+"/redirect"); !errors.Is(err, ErrRedirectBlocked) {
		t.Errorf("a redirect: %v", err)
	}
	if left.Load() != 0 || looked.Load() != 0 {
		t.Errorf("%d requests and %d name lookups left the demo", left.Load(), looked.Load())
	}
}

// An operator's exceptions for private addresses do not open a public demo.
func TestPublicDemoIgnoresOperatorExceptions(t *testing.T) {
	canary := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a request left the demo") }))
	defer canary.Close()
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
	t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", "0.0.0.0/0")
	defer egress.Only("127.0.0.1:1")()
	req, _ := http.NewRequest(http.MethodGet, canary.URL, nil)
	if _, err := DoChannelRequest(nil, req); !errors.Is(err, egress.ErrPublicDemo) {
		t.Fatal(err)
	}
	if err := egressDialControl("tcp", canary.Listener.Addr().String(), nil); !errors.Is(err, egress.ErrPublicDemo) {
		t.Fatal(err)
	}
}
