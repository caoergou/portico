package gateway

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/model"
)

func TestManagedProxyPersistenceAndFailClosedReload(t *testing.T) {
	g := connectionTestGateway(t)
	t.Setenv(proxySealKey, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32)))
	t.Setenv(previousProxySealKey, "")
	const id = "proxy-shared"
	const password = "fixture-private-password"
	input := proxyInput{proxySpec: proxySpec{Name: "Shared", Scheme: "http", Address: "example.test:8080"},
		Auth: &proxyAuth{Username: "user", Password: password}}
	view, err := g.saveProxy(id, input, true)
	if err != nil || !view.HasAuth || !view.Configured {
		t.Fatalf("create proxy: %+v, %v", view, err)
	}
	input.Revision = view.Revision
	if _, err := g.saveProxy(id, input, false); err != nil {
		t.Fatal(err)
	}
	if _, err := g.saveProxy(id, input, false); !errors.Is(err, channelConflict) {
		t.Fatalf("stale edit must conflict: %v", err)
	}
	ch := testChannel("https://model.example")
	ch.Proxy = id
	ch.CredentialEnv = ""
	ch.Enabled = false
	if _, err := g.saveChannel(ch, true); err != nil {
		t.Fatal(err)
	}
	if err := g.deleteProxy(id, view.Revision+1); !errors.Is(err, channelConflict) {
		t.Fatalf("referenced proxy must not be deleted: %v", err)
	}
	recs, err := g.Access.SQLiteStore().ListProxies(context.Background())
	if err != nil || len(recs) != 1 || strings.Contains(recs[0].SealedSecret, password) {
		t.Fatalf("database must persist the sealed proxy without plaintext credentials: %+v (%v)", recs, err)
	}
	if err := g.LoadChannels(); err != nil || g.proxyURL(id) == nil {
		t.Fatalf("proxy did not load: %v", err)
	}
	t.Setenv(proxySealKey, "")
	if err := g.LoadChannels(); err != nil {
		t.Fatal(err)
	}
	row := g.channels.snapshot()[0]
	if row.proxyURL != nil || g.proxyURL(id) != nil || row.configurationProblem() != "missing_proxy" {
		t.Fatal("a missing key must never resolve the saved proxy")
	}
	if !strings.HasPrefix(recs[0].SealedSecret, "v2:") {
		t.Fatalf("expected v2 sealed proxy envelope, got %q", recs[0].SealedSecret)
	}
}

func TestProxyDiagnosticCannotAttributeForwardErrorsToUpstream(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		auth     string
		upstream string
	}{
		{"forwarded success", http.StatusOK, "ok", "ok"},
		{"proxy ACL denied", http.StatusForbidden, "not_checked", "unconfirmed"},
		{"proxy authentication rejected", http.StatusProxyAuthRequired, "failed", "not_checked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodHead || !r.URL.IsAbs() || r.Header.Get("Authorization") != "" {
					t.Error("expected an unauthenticated HEAD through the forward proxy")
				}
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			u, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			result := diagnoseProxy(context.Background(), u, "http://model.example/v1")
			if result.Connection != "ok" || result.Auth != tc.auth || result.Upstream != tc.upstream {
				t.Fatalf("unexpected diagnosis: %+v", result)
			}
		})
	}
}

func TestSOCKSAuthenticationRequiresPassword(t *testing.T) {
	for _, scheme := range []string{"socks5", "socks5h"} {
		if (proxyAuth{Username: "user"}).valid(scheme) {
			t.Fatalf("%s accepted credentials that the SOCKS client rejects", scheme)
		}
	}
}

// The connections of a proxy go with it: after its deletion here, after a new
// password, and when a replica reads the change. A refused deletion and a change
// of another proxy leave them in use.
func TestConnectionsGoWithTheirProxy(t *testing.T) {
	g := connectionTestGateway(t)
	t.Setenv(proxySealKey, base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{11}, 32)))
	type proxy struct {
		input  proxyInput
		m      *manifest.Manifest
		opened atomic.Int32
		closed chan struct{}
	}
	send := func(p *proxy) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, "http://fixture.invalid/v1/models", nil)
		resp, err := model.DoChannelRequest(p.m, req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}
	add := func(id string) *proxy {
		t.Helper()
		p := &proxy{closed: make(chan struct{}, 8)}
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
		srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
			switch s {
			case http.StateNew:
				p.opened.Add(1)
			case http.StateClosed:
				p.closed <- struct{}{}
			}
		}
		srv.Start()
		t.Cleanup(srv.Close)
		p.input = proxyInput{proxySpec: proxySpec{Name: id, Scheme: "http", Address: srv.Listener.Addr().String()}}
		view, err := g.saveProxy(id, p.input, true)
		if err != nil {
			t.Fatal(err)
		}
		p.input.Revision = view.Revision
		p.m = &manifest.Manifest{ProxyProfile: id, ProxyURL: g.proxyURL(id)}
		send(p)
		return p
	}
	reused := func(p *proxy) {
		t.Helper()
		before := p.opened.Load()
		if send(p); p.opened.Load() != before {
			t.Fatal("the connection was not in use any more")
		}
	}
	gone := func(p *proxy) {
		t.Helper()
		select {
		case <-p.closed:
		case <-time.After(20 * time.Second):
			t.Fatal("the connection is still open")
		}
	}
	one, two, three := add("proxy-one"), add("proxy-two"), add("proxy-three")

	if err := g.deleteProxy("proxy-one", one.input.Revision+1); !errors.Is(err, channelConflict) {
		t.Fatalf("stale deletion: %v", err)
	}
	reused(one)
	if err := g.deleteProxy("proxy-one", one.input.Revision); err != nil {
		t.Fatal(err)
	}
	gone(one)
	send(one) // it started before the deletion
	gone(one)
	reused(two)

	two.input.Auth = &proxyAuth{Username: "user", Password: "new"}
	if _, err := g.saveProxy("proxy-two", two.input, false); err != nil {
		t.Fatal(err)
	}
	gone(two)
	reused(three)

	// Another replica deletes the third one. This one learns it from the database.
	if _, err := g.Access.SQLiteStore().DB().Exec("DELETE FROM proxies WHERE id = 'proxy-three'"); err != nil {
		t.Fatal(err)
	}
	if err := g.LoadChannels(); err != nil || g.proxyURL("proxy-three") != nil {
		t.Fatalf("reload: %v", err)
	}
	gone(three)
}
