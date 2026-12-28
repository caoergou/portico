package egress

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// server counts the connections that reach it.
func server(t *testing.T, h http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestOnlyRefusesEveryOtherSpelling(t *testing.T) {
	defer Only("127.0.0.1:41234")()
	if limited, err := Check("127.0.0.1:41234"); !limited || err != nil {
		t.Fatalf("the simulated provider is refused: %v %v", limited, err)
	}
	for _, address := range []string{
		"127.0.0.1:80", "127.0.0.1:8080", "127.0.0.1:041234", "127.0.0.1:0", "127.0.0.1", "127.0.0.1:41234 ", "127.0.0.1.:41234",
		"localhost:41234", "LOCALHOST:41234", "provider.example:41234", "127.0.0.1.nip.io:41234",
		"[::1]:41234", "[::ffff:127.0.0.1]:41234", "[::ffff:7f00:1]:41234", "[0:0:0:0:0:ffff:127.0.0.1]:41234", "[::ffff:127.0.0.1%lo]:41234",
		"127.1:41234", "127.0.1:41234", "2130706433:41234", "0x7f000001:41234", "0177.0.0.1:41234", "127.0.0.2:41234", "0.0.0.0:41234", ":41234",
		"169.254.169.254:80", "10.0.0.1:443", "api.openai.com:443", "192.0.2.1:41234", "",
	} {
		if _, err := Check(address); !errors.Is(err, ErrPublicDemo) {
			t.Errorf("%q is allowed", address)
		}
	}
	for _, raw := range []string{"https://127.0.0.1", "http://127.0.0.1", "https://user@api.openai.com/v1", "http://127.0.0.1:41234@evil.example/", "socks5://127.0.0.1", "http:///v1", "/v1"} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Check(u.Host); !errors.Is(err, ErrPublicDemo) {
			t.Errorf("%q is allowed", raw)
		}
	}
}

func TestNoLimitWithoutOnly(t *testing.T) {
	if limited, err := Check("api.openai.com:443"); limited || err != nil {
		t.Fatalf("an ordinary process is limited: %v %v", limited, err)
	}
	release := Only("127.0.0.1:1")
	release()
	if limited, err := Check("api.openai.com:443"); limited || err != nil {
		t.Fatalf("the limit stays after its release: %v %v", limited, err)
	}
}

// The default transport follows redirects and is what a library falls back to.
func TestOnlyHoldsForTheDefaultTransport(t *testing.T) {
	canary, reached := server(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "out") })
	allowed, _ := server(t, func(w http.ResponseWriter, r *http.Request) {
		if to := r.URL.Query().Get("to"); to != "" {
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
			return
		}
		_, _ = io.WriteString(w, "in")
	})
	defer Only(allowed.Listener.Addr().String())()

	resp, err := http.Get(allowed.URL)
	if err != nil {
		t.Fatalf("the simulated provider is not reached: %v", err)
	}
	resp.Body.Close()
	_, port, _ := strings.Cut(allowed.Listener.Addr().String(), ":")
	for name, address := range map[string]string{
		"another port":            canary.URL,
		"a redirect":              allowed.URL + "/?to=" + url.QueryEscape(canary.URL),
		"a redirect to a name":    allowed.URL + "/?to=" + url.QueryEscape("http://localhost:"+port),
		"a name for the provider": "http://localhost:" + port,
		"the internet":            "https://api.example/",
	} {
		resp, err := http.Get(address)
		if err == nil {
			resp.Body.Close()
		}
		if !errors.Is(err, ErrPublicDemo) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A proxy is a destination like any other.
	proxy, _ := url.Parse(canary.URL)
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.Proxy = http.ProxyURL(proxy)
	if _, err := (&http.Client{Transport: tr}).Get("http://192.0.2.1/"); !errors.Is(err, ErrPublicDemo) {
		t.Errorf("a proxy: %v", err)
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests left the demo", n)
	}
}
