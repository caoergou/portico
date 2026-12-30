package model

import (
	"bufio"
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

func init() {
	// Tests spin up local httptest upstream servers; keep loopback disabled by default in production builds.
	_ = os.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "1")
}

func TestChannelProxyProfiles(t *testing.T) {
	t.Setenv(proxyPrefix+"REGION", "http://name:fixture@127.0.0.1:18080")
	t.Setenv(proxyPrefix+"BROKEN", "ftp://127.0.0.1")
	if got := ProxyProfiles(); !slices.Contains(got, "REGION") || slices.Contains(got, "BROKEN") || strings.Contains(strings.Join(got, " "), "fixture") {
		t.Fatalf("invalid displayable profiles")
	}
	if CheckProxyProfile("BROKEN") == nil || CheckProxyProfile("http://localhost:8080") == nil {
		t.Fatal("invalid proxy accepted")
	}
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "origin") }))
	defer origin.Close()
	req, _ := http.NewRequest("GET", origin.URL, nil)
	if _, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "MISSING_TEST_PROFILE"}, req); err == nil {
		t.Fatal("unavailable profile reached origin")
	}
	resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "origin" {
		t.Fatal("direct path failed")
	}
}

func TestHTTPAndTLSChannelProxies(t *testing.T) {
	for _, tlsProxy := range []bool{false, true} {
		t.Run(fmt.Sprintf("TLS=%t", tlsProxy), func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Host != "fixture.invalid" || r.URL.Path != "/responses" {
					t.Errorf("unexpected proxy target %s", r.URL)
				}
				io.WriteString(w, "upstream fixture")
			})
			var proxy *httptest.Server
			if tlsProxy {
				proxy = httptest.NewTLSServer(h)
			} else {
				proxy = httptest.NewServer(h)
			}
			defer proxy.Close()
			t.Setenv(proxyPrefix+"LAB", proxy.URL)
			base, err := clientForProfile("LAB")
			if err != nil {
				t.Fatal(err)
			}
			tr := base.Transport.(*http.Transport).Clone()
			defer tr.CloseIdleConnections()
			if tlsProxy {
				pool := x509.NewCertPool()
				pool.AddCert(proxy.Certificate())
				tr.TLSClientConfig.RootCAs = pool
			}
			ctx := context.Background()
			req, _ := http.NewRequestWithContext(ctx, "GET", "http://fixture.invalid/responses", nil)
			c := &http.Client{Transport: tr, Timeout: 3 * time.Second}
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if string(body) != "upstream fixture" {
				t.Fatal("proxy did not answer")
			}
		})
	}
}

// Warm a direct HTTP/2 connection first. A request to the same origin via
// the proxy must still attempt CONNECT, even while that connection is idle.
func TestHTTP2PoolsAreIsolatedByEgress(t *testing.T) {
	origin := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("expected HTTP/2, got %s", r.Proto)
		}
		io.WriteString(w, "direct")
	}))
	origin.EnableHTTP2 = true
	origin.StartTLS()
	defer origin.Close()
	proxyCalls := make(chan string, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyCalls <- r.Method
		http.Error(w, "blocked in fixture", http.StatusProxyAuthRequired)
	}))
	defer proxy.Close()
	t.Setenv(proxyPrefix+"ISOLATION", proxy.URL)
	direct, _ := clientForProfile("direct")
	via, err := clientForProfile("ISOLATION")
	if err != nil || direct.Transport == via.Transport {
		t.Fatal("shared HTTP/2 pool across egress profiles")
	}
	pool := x509.NewCertPool()
	pool.AddCert(origin.Certificate())
	for i, base := range []*http.Client{direct, via} {
		tr := base.Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.RootCAs = pool
		defer tr.CloseIdleConnections()
		c := &http.Client{Transport: tr, Timeout: 3 * time.Second}
		resp, err := c.Get(origin.URL)
		if i == 1 {
			if err == nil {
				resp.Body.Close()
				t.Fatal("proxy rejection was bypassed")
			}
			select {
			case method := <-proxyCalls:
				if method != "CONNECT" {
					t.Fatal(method)
				}
			default:
				t.Fatal("configured proxy not contacted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
}

// This fixture accepts a single SOCKS CONNECT for an unresolvable test hostname.
// It returns a canned response without opening an outbound connection.
func TestSOCKSChannelProxiesResolveAtProxy(t *testing.T) {
	for _, scheme := range []string{"socks5", "socks5h"} {
		t.Run(scheme, func(t *testing.T) {
			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			t.Setenv(proxyPrefix+"LAB", scheme+"://"+listener.Addr().String())
			outcome := make(chan error, 1)
			go func() { outcome <- serveProxyFixture(listener) }()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", "http://fixture.invalid/chat/completions", nil)
			resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "LAB"}, req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if string(body) != "ok" {
				t.Fatalf("unexpected SOCKS response")
			}
			if err := <-outcome; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func serveProxyFixture(l net.Listener) error {
	conn, err := l.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(3 * time.Second))
	reader := bufio.NewReader(conn)
	greeting := make([]byte, 2)
	if _, err := io.ReadFull(reader, greeting); err != nil {
		return err
	}
	if _, err := io.CopyN(io.Discard, reader, int64(greeting[1])); err != nil {
		return err
	}
	if _, err := conn.Write([]byte{5, 0}); err != nil {
		return err
	}
	header := make([]byte, 5)
	if _, err := io.ReadFull(reader, header); err != nil {
		return err
	}
	if header[0] != 5 || header[1] != 1 || header[3] != 3 {
		return fmt.Errorf("expected a SOCKS5 domain CONNECT")
	}
	target := make([]byte, int(header[4])+2)
	if _, err := io.ReadFull(reader, target); err != nil {
		return err
	}
	if string(target[:len(target)-2]) != "fixture.invalid" {
		return fmt.Errorf("unexpected hostname")
	}
	if _, err := conn.Write([]byte{5, 0, 0, 1, 127, 0, 0, 1, 0, 80}); err != nil {
		return err
	}
	r, err := http.ReadRequest(reader)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.URL.Path != "/chat/completions" {
		return fmt.Errorf("unexpected path")
	}
	_, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
	return err
}

func TestEgressBlocksRedirectsAndMetadata(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		io.WriteString(w, "leaked-target")
	}))
	defer target.Close()

	for _, tc := range []struct {
		name     string
		location string
	}{
		{name: "metadata", location: "http://169.254.169.254/latest/meta-data/"},
		{name: "loopback_target", location: target.URL + "/steal"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, tc.location, http.StatusFound)
			}))
			defer upstream.Close()
			envName := "TOLLARCH_TEST_EGRESS_KEY"
			t.Setenv(envName, "upstream-secret-marker")
			req, _ := http.NewRequest("POST", upstream.URL+"/v1/chat/completions", nil)
			req.Header.Set("Authorization", "Bearer upstream-secret-marker")
			resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct", APIKeyEnv: &envName}, req)
			if !errors.Is(err, ErrRedirectBlocked) {
				if resp != nil {
					resp.Body.Close()
				}
				t.Fatalf("expected ErrRedirectBlocked, got resp=%v err=%v", resp, err)
			}
		})
	}
	if got := targetHits.Load(); got != 0 {
		t.Fatalf("redirect target received %d hits, want 0", got)
	}
}

func TestEgressBlocksSSRFMetadataPrivateAndLoopback(t *testing.T) {
	blockedURLs := []string{
		"http://169.254.169.254/latest/meta-data/",
		"http://169.254.170.2/v2/credentials",
		"http://[::ffff:169.254.169.254]/latest/meta-data/",
		"http://[fd00:ec2::254]/latest/meta-data/",
		"http://[fe80::1]/",
		"http://[fc00::1]/",
		"http://10.0.0.1/v1",
		"http://172.16.0.1/v1",
		"http://192.168.1.1/v1",
		"http://100.100.100.200/latest/meta-data/",
		"http://0x7f000001/",
		"http://2130706433/",
		"http://[2001::1]/",
		"http://[64:ff9b::169.254.169.254]/",
	}
	for _, rawURL := range blockedURLs {
		req, err := http.NewRequest("POST", rawURL, nil)
		if err != nil {
			t.Fatalf("build request %s: %v", rawURL, err)
		}
		if _, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req); !errors.Is(err, ErrBlockedAddress) {
			t.Fatalf("destination %s was not blocked: %v", rawURL, err)
		}
	}

	// DNS rebinding caught at pre-flight lookup and dial-time Control hook.
	origLookup := lookupEgressIPs
	t.Cleanup(func() { lookupEgressIPs = origLookup })
	lookupEgressIPs = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	req, _ := http.NewRequest("POST", "https://rebind.example.test/v1/chat/completions", nil)
	if _, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req); !errors.Is(err, ErrBlockedAddress) {
		t.Fatalf("DNS-rebound host was not blocked: %v", err)
	}
	for _, dialAddr := range []string{"169.254.169.254:80", "[fe80::1%eth0]:443", "[::ffff:169.254.169.254]:80", "10.0.0.5:443"} {
		if err := egressDialControl("tcp", dialAddr, nil); !errors.Is(err, ErrBlockedAddress) {
			t.Fatalf("dial control did not block %s: %v", dialAddr, err)
		}
	}

	// Loopback is blocked when TOLLARCH_ALLOW_LOOPBACK_EGRESS is unset (production default).
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "")
	for _, loopbackURL := range []string{"http://127.0.0.1:8080/v1", "http://localhost:8080/v1", "http://[::1]:8080/v1", "http://[::ffff:127.0.0.1]:8080/v1"} {
		lreq, _ := http.NewRequest("GET", loopbackURL, nil)
		if _, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, lreq); !errors.Is(err, ErrBlockedAddress) {
			t.Fatalf("loopback %s was not blocked when disabled: %v", loopbackURL, err)
		}
	}
}

func TestEgressAllowsLoopbackAndPrivateProxiesInProductionWhileBlockingMetadata(t *testing.T) {
	// Production default: loopback destination disallowed, no CIDR override.
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "")
	t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", "")

	// 1. Named proxy on 127.0.0.1 must reach external target without TOLLARCH_ALLOW_LOOPBACK_EGRESS=1.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "proxied-ok")
	}))
	defer proxy.Close()
	t.Setenv(proxyPrefix+"PRODLOOP", proxy.URL)
	req, _ := http.NewRequest("GET", "http://fixture.invalid/v1/models", nil)
	resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "PRODLOOP"}, req)
	if err != nil {
		t.Fatalf("production named loopback proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "proxied-ok" {
		t.Fatalf("unexpected proxy body: %q", body)
	}

	// 2. System proxy (via HTTP_PROXY/HTTPS_PROXY at process start) on 127.0.0.1 must also pass validation & dial control in production.
	// Go caches http.ProxyFromEnvironment once per process; stub systemProxyFunc here to simulate process startup env deterministically.
	parsedProxy, err := url.Parse(proxy.URL)
	if err != nil {
		t.Fatal(err)
	}
	origSysProxy := systemProxyFunc
	t.Cleanup(func() { systemProxyFunc = origSysProxy })
	systemProxyFunc = http.ProxyURL(parsedProxy)
	reqSys, _ := http.NewRequest("GET", "http://fixture.invalid/v1/models", nil)
	respSys, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "system"}, reqSys)
	if err != nil {
		t.Fatalf("production system loopback proxy failed: %v", err)
	}
	respSys.Body.Close()

	// 3. Private RFC1918 (10.x) and Docker bridge (172.18.x) proxies pass host & dial control.
	for _, privProxy := range []string{"10.10.0.5:3128", "172.18.0.2:1080"} {
		if err := checkProxyHost(context.Background(), strings.Split(privProxy, ":")[0], false); err != nil {
			t.Fatalf("private proxy host %s rejected: %v", privProxy, err)
		}
		if err := egressProxyDialControl("tcp", privProxy, nil); err != nil {
			t.Fatalf("private proxy dial control rejected %s: %v", privProxy, err)
		}
	}

	// 4. Proxies pointing at cloud metadata / link-local stay blocked.
	for _, badProxy := range []string{"http://169.254.169.254:80", "http://[fe80::1]:3128", "http://100.100.100.200:8080"} {
		t.Setenv(proxyPrefix+"BADMETA", badProxy)
		mreq, _ := http.NewRequest("GET", "http://fixture.invalid/v1/models", nil)
		if _, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "BADMETA"}, mreq); !errors.Is(err, ErrBlockedAddress) {
			t.Fatalf("metadata proxy %s was not blocked: %v", badProxy, err)
		}
	}

	// 5. TOLLARCH_EGRESS_ALLOW_CIDRS unblocks explicit internal CIDR destinations while never unblocking IMDS.
	t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", "10.20.0.0/16,100.64.0.0/10,169.254.0.0/16")
	if err := checkEgressHost(context.Background(), "10.20.1.5", false); err != nil {
		t.Fatalf("allowlisted internal CIDR rejected: %v", err)
	}
	if err := egressDialControl("tcp", "10.20.1.5:443", nil); err != nil {
		t.Fatalf("allowlisted internal CIDR dial rejected: %v", err)
	}
	for _, alwaysBlocked := range []string{"169.254.169.254", "::ffff:169.254.169.254", "100.100.100.200", "fd00:ec2::254"} {
		if err := checkEgressHost(context.Background(), alwaysBlocked, false); !errors.Is(err, ErrBlockedAddress) {
			t.Fatalf("metadata address %s bypassed block via CIDR override: %v", alwaysBlocked, err)
		}
	}
}

func TestEgressStripsCallerCredentialHeaders(t *testing.T) {
	var gotCookie, gotAuth, gotAPIKey string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCookie = r.Header.Get("Cookie")
		gotAuth = r.Header.Get("Authorization")
		gotAPIKey = r.Header.Get("X-Api-Key")
		io.WriteString(w, "ok")
	}))
	defer upstream.Close()

	// Without channel credential: all caller credential headers must be stripped.
	req, _ := http.NewRequest("POST", upstream.URL, nil)
	req.Header.Set("Cookie", "tollarch_session=caller-cookie-marker")
	req.Header.Set("Authorization", "Bearer pk-caller-marker")
	req.Header.Set("x-api-key", "pk-caller-marker")
	resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if gotCookie != "" || gotAuth != "" || gotAPIKey != "" {
		t.Fatalf("caller credentials leaked upstream: cookie=%q auth=%q x-api-key=%q", gotCookie, gotAuth, gotAPIKey)
	}

	// With channel credential: mismatched caller credentials are stripped, channel credential passes.
	envName := "TOLLARCH_TEST_CHANNEL_KEY"
	t.Setenv(envName, "upstream-bound-secret")
	req2, _ := http.NewRequest("POST", upstream.URL, nil)
	req2.Header.Set("Cookie", "tollarch_session=caller-cookie-marker")
	req2.Header.Set("Authorization", "Bearer upstream-bound-secret")
	req2.Header.Set("x-api-key", "pk-caller-marker")
	resp2, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct", APIKeyEnv: &envName}, req2)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if gotCookie != "" || gotAuth != "Bearer upstream-bound-secret" || gotAPIKey != "" {
		t.Fatalf("unexpected header forwarding: cookie=%q auth=%q x-api-key=%q", gotCookie, gotAuth, gotAPIKey)
	}
}

func TestEgressBoundsResponseBodySize(t *testing.T) {
	origLimit := maxEgressResponseBytes.Load()
	maxEgressResponseBytes.Store(64)
	t.Cleanup(func() { maxEgressResponseBytes.Store(origLimit) })

	var size atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("a", int(size.Load())))
	}))
	defer upstream.Close()

	size.Store(64)
	req, _ := http.NewRequest("GET", upstream.URL, nil)
	resp, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || len(body) != 64 {
		t.Fatalf("exact-limit read failed: len=%d err=%v", len(body), err)
	}

	size.Store(65)
	req2, _ := http.NewRequest("GET", upstream.URL, nil)
	resp2, err := DoChannelRequest(&manifest.Manifest{ProxyProfile: "direct"}, req2)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if !errors.Is(err, ErrResponseTooLarge) {
		t.Fatalf("expected ErrResponseTooLarge on oversized response, got %v", err)
	}
}

// The entry of a client holds the credentials of its proxy, so it goes with the
// saved proxy, and a request that started earlier does not bring it back.
func TestProxyClientsFollowTheSavedProxies(t *testing.T) {
	address := func(password string) *url.URL {
		return &url.URL{Scheme: "http", User: url.UserPassword("user", password), Host: "proxy.example.test:8080"}
	}
	client := func(id string, u *url.URL) *http.Client { return clientForResolved(id, u.String(), u) }
	kept := func(id string) string {
		proxyClients.Lock()
		defer proxyClients.Unlock()
		return proxyClients.entries[id].address
	}
	const gone, changed, same, fromEnv = "proxy-gone", "proxy-changed", "proxy-same", "OFFICE_TEST"
	first, second := address("first"), address("second")
	SetManagedProxies(map[string]*url.URL{gone: first, changed: first, same: first, "proxy-unreadable": nil})
	t.Cleanup(func() {
		SetManagedProxies(nil)
		proxyClients.Lock()
		defer proxyClients.Unlock()
		delete(proxyClients.entries, fromEnv)
	})
	old := map[string]*http.Client{}
	for _, id := range []string{gone, changed, same, fromEnv} {
		old[id] = client(id, first)
		if client(id, first) != old[id] {
			t.Fatalf("%s: the client is not kept", id)
		}
	}

	SetManagedProxies(map[string]*url.URL{changed: second, same: first})
	if a, b := kept(gone), kept(changed); a != "" || b != "" {
		t.Fatalf("kept after the change: %q %q", a, b)
	}
	if client(same, first) != old[same] || client(fromEnv, first) != old[fromEnv] {
		t.Fatal("a proxy that did not change lost its client")
	}

	current := client(changed, second)
	for _, id := range []string{gone, changed} {
		late := client(id, first)
		if tr := late.Transport.(*http.Transport); !tr.DisableKeepAlives {
			t.Errorf("%s: an earlier request leaves its connection open", id)
		}
		if got := kept(id); got == first.String() {
			t.Errorf("%s: an earlier request brought the old address back", id)
		}
	}
	if client(changed, second) != current {
		t.Error("an earlier request replaced the client of the changed proxy")
	}
}
