package access

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestKeyAllowlistAndRecordUseTheCallerBehindAProxy(t *testing.T) {
	const caller, other, proxy, caller6 = "203.0.113.7", "198.51.100.9", "10.0.0.5", "2001:db8:1:2:3:4:5:6"
	authenticate := map[string]func(*Service, *http.Request) (*Principal, error){
		"request":       (*Service).AuthenticateRequest,
		"personal read": (*Service).AuthenticatePersonalRead,
	}
	for _, tc := range []struct {
		name, allow, remote, forwarded string
		direct                         bool // no trusted proxy is configured
		ok                             bool
	}{
		{name: "caller through the proxy", allow: caller, remote: proxy, forwarded: caller, ok: true},
		{name: "another caller through the proxy", allow: caller, remote: proxy, forwarded: other},
		{name: "forged hop before the real one", allow: caller, remote: proxy, forwarded: caller + ", " + other},
		{name: "forged header from an untrusted peer", allow: caller, remote: other, forwarded: caller},
		{name: "allowlist holds only the proxy", allow: proxy, remote: proxy, forwarded: caller},
		{name: "full IPv6 address", allow: caller6, remote: proxy, forwarded: caller6, ok: true},
		{name: "IPv6 neighbor in the same network", allow: caller6, remote: proxy, forwarded: "2001:db8:1:2::1"},
		{name: "no proxy", allow: caller, remote: caller, direct: true, ok: true},
		{name: "no proxy, forged header", allow: caller, remote: other, forwarded: caller, direct: true},
	} {
		for path, call := range authenticate {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				cfg := &config.Config{Users: map[string]config.User{"alice": {}}}
				if !tc.direct {
					cfg.TrustedProxies = []string{"10.0.0.0/8"}
				}
				svc := New(cfg)
				if err := svc.UseStore(filepath.Join(t.TempDir(), "tollarch.db")); err != nil {
					t.Fatal(err)
				}
				key, _, err := svc.CreateScopedKey(context.Background(), "alice", "k", ScopedKeyOptions{IPAllowlistCIDR: tc.allow})
				if err != nil {
					t.Fatal(err)
				}
				r, _ := http.NewRequest(http.MethodGet, "/v1/models", nil)
				r.RemoteAddr = net.JoinHostPort(tc.remote, "4000")
				r.Header.Set("Authorization", "Bearer "+key)
				if tc.forwarded != "" {
					r.Header.Set("X-Forwarded-For", tc.forwarded)
				}
				_, err = call(svc, r)
				if tc.ok && err != nil || !tc.ok && !errors.Is(err, ErrUnauthenticated) {
					t.Fatalf("allowed=%v err=%v", tc.ok, err)
				}
				want := ""
				if tc.ok && path == "request" {
					want = tc.allow
				}
				if keys := svc.ListKeys("alice"); len(keys) != 1 || keys[0].LastUsedIP != want {
					t.Fatalf("recorded %+v, want %q", keys, want)
				}
			})
		}
	}
}
