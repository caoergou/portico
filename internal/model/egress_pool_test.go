package model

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
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/manifest"
)

func TestEgressPoolLimits(t *testing.T) {
	// Run each case in a fresh process so it exercises startup and the real cache.
	cases := []struct {
		name, total, host   string
		wantTotal, wantHost int
	}{
		{"default", "", "", 512, 128},
		{"override", "640", "256", 640, 256},
		{"clamped", "64", "256", 64, 64},
		{"zero", "0", "0", 512, 128},
		{"negative", "-1", "-2", 512, 128},
		{"invalid", "invalid-pool-value", "250", 512, 250},
		{"overflow", "18446744073709551616", "18446744073709551616", 512, 128},
		{"invalidHost", "96", "invalid-pool-value", 96, 96},
	}
	const child = "TOLLARCH_TEST_POOL_CASE"
	const total = "TOLLARCH_EGRESS_MAX_IDLE_CONNS"
	const host = "TOLLARCH_EGRESS_MAX_IDLE_CONNS_PER_HOST"
	if index := os.Getenv(child); index != "" {
		i, err := strconv.Atoi(index)
		if err != nil || i < 0 || i >= len(cases) {
			t.Fatal("invalid test case")
		}
		c := cases[i]
		// New transports must still see the startup values after an env change.
		t.Setenv(total, "7")
		t.Setenv(host, "3")
		p := &url.URL{Scheme: "http", Host: "127.0.0.1:8080"}
		clients := []*http.Client{
			clientForSystemDefault(), clientForResolved("system:direct", "", nil),
			clientForResolved("system:proxy", p.String(), p),
			clientForResolved("direct", "", nil), clientForResolved("proxy-lab", p.String(), p),
		}
		seen := make(map[http.RoundTripper]bool)
		for _, client := range clients {
			tr := client.Transport.(*http.Transport)
			if seen[tr] || tr.DialContext == nil || client.CheckRedirect == nil || client.CheckRedirect(nil, nil) != http.ErrUseLastResponse {
				t.Fatal("transport isolation or outbound guard missing")
			}
			seen[tr] = true
			if tr.MaxIdleConns != c.wantTotal || tr.MaxIdleConnsPerHost != c.wantHost || tr.ReadBufferSize != 32<<10 || tr.WriteBufferSize != 32<<10 ||
				tr.IdleConnTimeout != 90*time.Second || tr.TLSHandshakeTimeout != 10*time.Second || !tr.ForceAttemptHTTP2 || tr.MaxConnsPerHost != 0 {
				t.Fatalf("unexpected transport limits: total=%d host=%d", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
			}
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal("missing test executable")
	}
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestEgressPoolLimits$")
			cmd.Env = append(os.Environ(), child+"="+strconv.Itoa(i), total+"="+c.total, host+"="+c.host)
			out, err := cmd.CombinedOutput()
			if err != nil || !bytes.Contains(out, []byte("PASS")) || bytes.Contains(out, []byte("invalid-pool-value")) {
				t.Fatal("startup limits, guards or silent fallback failed")
			}
		})
	}
}

func TestEgressPoolProxyReplacement(t *testing.T) {
	t.Setenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS", "")
	t.Setenv("TOLLARCH_EGRESS_ALLOW_CIDRS", "")
	closed := make(chan struct{}, 2)
	proxy := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte(strings.TrimPrefix(r.URL.Path, "/")+":fixture"))
		if !r.URL.IsAbs() || r.Header.Get("Proxy-Authorization") != want {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	proxy.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			closed <- struct{}{}
		}
	}
	proxy.Start()
	defer proxy.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	direct, err := clientForProfile("direct")
	if err != nil {
		t.Fatal("direct client unavailable")
	}
	conn, err := direct.Transport.(*http.Transport).DialContext(ctx, "tcp", proxy.Listener.Addr().String())
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, ErrBlockedAddress) {
		t.Fatal("direct loopback dial allowed")
	}
	var first *http.Client
	for _, user := range []string{"first", "second"} {
		u, err := url.Parse(proxy.URL)
		if err != nil {
			t.Fatal("invalid mock proxy")
		}
		u.User = url.UserPassword(user, "fixture")
		m := &manifest.Manifest{ProxyProfile: "proxy-lab", ProxyURL: u}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://fixture.invalid/"+user, nil)
		if err != nil {
			t.Fatal("invalid test request")
		}
		resp, err := DoChannelRequest(m, req)
		if err != nil {
			t.Fatal("proxy request failed")
		}
		_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, 1))
		if err := resp.Body.Close(); err != nil || readErr != nil || resp.StatusCode != http.StatusNoContent {
			t.Fatal("invalid proxy response")
		}
		c, err := clientForProfile(m.ProxyProfile, u)
		if err != nil || c == direct || c == first {
			t.Fatal("proxy client not isolated")
		}
		selected, err := c.Transport.(*http.Transport).Proxy(req)
		if err != nil || selected == nil || selected.User == nil || selected.User.Username() != user {
			t.Fatal("stale proxy credentials")
		}
		if first == nil {
			first = c
			continue
		}
		defer c.CloseIdleConnections()
		select {
		case <-closed:
		case <-ctx.Done():
			t.Fatal("old idle connection not retired")
		}
	}
}
