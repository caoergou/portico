package gateway

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/caoergou/tollarch/internal/config"
)

func TestRequestPeerFromHeaders(t *testing.T) {
	trustedPrivate := []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("127.0.0.1/32"),
		netip.MustParsePrefix("::1/128"),
	}

	hdr := func(pairs ...string) http.Header {
		h := make(http.Header)
		for i := 0; i+1 < len(pairs); i += 2 {
			h.Add(pairs[i], pairs[i+1])
		}
		return h
	}

	cases := []struct {
		name    string
		remote  string
		header  http.Header
		trusted []netip.Prefix
		want    string
	}{
		{
			name:    "unparsable remote returns empty",
			remote:  "invalid-remote",
			header:  hdr("X-Forwarded-For", "203.0.113.5"),
			trusted: trustedPrivate,
			want:    "",
		},
		{
			name:    "remote without port returns empty",
			remote:  "10.0.0.1",
			header:  hdr("X-Forwarded-For", "203.0.113.5"),
			trusted: trustedPrivate,
			want:    "",
		},
		{
			name:    "empty trusted list ignores XFF and X-Real-IP",
			remote:  "10.0.0.1:4321",
			header:  hdr("X-Forwarded-For", "203.0.113.5", "X-Real-IP", "203.0.113.6"),
			trusted: nil,
			want:    "10.0.0.1",
		},
		{
			name:    "untrusted direct peer ignores forged XFF and X-Real-IP",
			remote:  "198.51.100.10:5000",
			header:  hdr("X-Forwarded-For", "203.0.113.5", "X-Real-IP", "203.0.113.6"),
			trusted: trustedPrivate,
			want:    "198.51.100.10",
		},
		{
			name:    "untrusted IPv6 direct peer normalizes to /64 and ignores forged headers",
			remote:  "[2001:db8:1:2::99]:5000",
			header:  hdr("X-Forwarded-For", "203.0.113.5"),
			trusted: trustedPrivate,
			want:    "2001:db8:1:2::/64",
		},
		{
			name:    "trusted proxy single XFF hop",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "203.0.113.5"),
			trusted: trustedPrivate,
			want:    "203.0.113.5",
		},
		{
			name:    "multi-hop XFF strips trusted proxies right-to-left and ignores spoofed leftmost",
			remote:  "10.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "198.51.100.99, 203.0.113.5, 10.0.0.2"),
			trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
			want:    "203.0.113.5",
		},
		{
			name:    "multiple X-Forwarded-For header lines joined in order and scanned right-to-left",
			remote:  "10.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "198.51.100.99", "X-Forwarded-For", "203.0.113.5, 10.0.0.2"),
			trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
			want:    "203.0.113.5",
		},
		{
			name:    "garbage spoofed leftmost XFF does not poison valid client hop on right",
			remote:  "10.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "spoofed-garbage, 203.0.113.5, 10.0.0.2"),
			trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
			want:    "203.0.113.5",
		},
		{
			name:    "all XFF hops inside trusted proxies selects leftmost valid IP",
			remote:  "10.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "10.20.30.40, 10.0.0.2"),
			trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
			want:    "10.20.30.40",
		},
		{
			name:    "invalid hop encountered during right-to-left walk stops and falls back to RemoteAddr without reading X-Real-IP",
			remote:  "10.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "198.51.100.99, unknown, 10.0.0.2", "X-Real-IP", "198.51.100.88"),
			trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")},
			want:    "10.0.0.1",
		},
		{
			name:    "invalid XFF with port falls back to RemoteAddr",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "203.0.113.5:8080"),
			trusted: trustedPrivate,
			want:    "127.0.0.1",
		},
		{
			name:    "invalid XFF with zone falls back to RemoteAddr",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "fe80::1%eth0"),
			trusted: trustedPrivate,
			want:    "127.0.0.1",
		},
		{
			name:    "absent XFF falls back to single valid X-Real-IP",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Real-IP", " 203.0.113.9 "),
			trusted: trustedPrivate,
			want:    "203.0.113.9",
		},
		{
			name:    "blank XFF falls back to single valid X-Real-IP",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Forwarded-For", "   ", "X-Real-IP", "203.0.113.9"),
			trusted: trustedPrivate,
			want:    "203.0.113.9",
		},
		{
			name:    "multiple X-Real-IP headers rejected and fall back to RemoteAddr",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Real-IP", "198.51.100.1", "X-Real-IP", "203.0.113.9"),
			trusted: trustedPrivate,
			want:    "127.0.0.1",
		},
		{
			name:    "comma list in X-Real-IP rejected and falls back to RemoteAddr",
			remote:  "127.0.0.1:54321",
			header:  hdr("X-Real-IP", "198.51.100.1, 203.0.113.9"),
			trusted: trustedPrivate,
			want:    "127.0.0.1",
		},
		{
			name:    "IPv6 client extracted from XFF is normalized to /64",
			remote:  "[::1]:54321",
			header:  hdr("X-Forwarded-For", "2001:db8:abcd:0012::cafe, ::1"),
			trusted: trustedPrivate,
			want:    "2001:db8:abcd:12::/64",
		},
		{
			name:    "IPv4-mapped IPv6 remote and forwarded IP are unmapped",
			remote:  "[::ffff:127.0.0.1]:54321",
			header:  hdr("X-Forwarded-For", "::ffff:203.0.113.42"),
			trusted: trustedPrivate,
			want:    "203.0.113.42",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := requestPeerFromHeaders(tc.remote, tc.header, tc.trusted); got != tc.want {
				t.Fatalf("requestPeerFromHeaders(%q) = %q, want %q", tc.remote, got, tc.want)
			}
		})
	}

	g := &Gateway{Cfg: &config.Config{TrustedProxies: []string{"127.0.0.1"}}}
	if got := g.clientPeer(nil); got != "" {
		t.Fatalf("clientPeer(nil) = %q, want empty", got)
	}
	req := httptest.NewRequest(http.MethodPost, "/auth/password/login", nil)
	req.RemoteAddr = "127.0.0.1:12345"
	req.Header.Set("X-Forwarded-For", "203.0.113.77")
	if got := (*Gateway)(nil).clientPeer(req); got != "127.0.0.1" {
		t.Fatalf("nil gateway clientPeer = %q, want 127.0.0.1", got)
	}
	if got := g.clientPeer(req); got != "203.0.113.77" {
		t.Fatalf("configured gateway clientPeer = %q, want 203.0.113.77", got)
	}
}

func TestTrustedProxyPasswordLoginIsolationAndSpoofDefense(t *testing.T) {
	g, h, _ := localAccountFixture(t)
	g.Cfg.TrustedProxies = []string{"10.0.0.0/8"}

	loginWithHeaders := func(remote, xff, realIP, password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"email": "admin@example.test", "password": password})
		return setupRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = remote
			if xff != "" {
				r.Header.Set("X-Forwarded-For", xff)
			}
			if realIP != "" {
				r.Header.Set("X-Real-IP", realIP)
			}
			h.ServeHTTP(w, r)
		}), "POST", "/auth/password/login", setupOrigin, string(body), nil)
	}

	// 1. 经可信代理转发时，客户端 A（203.0.113.10）即使每次轮换最左侧伪造 XFF，连续输错 5 次后也被锁定（429）；
	//    同一可信代理后的客户端 B（203.0.113.20）不受影响，仍可正常登录（204）。
	for i := range 5 {
		xffA := fmt.Sprintf("198.51.100.%d, 203.0.113.10, 10.0.0.2", i+1)
		expectSetupStatus(t, loginWithHeaders("10.0.0.1:40000", xffA, "", "wrong-password"), 401)
	}
	expectSetupStatus(t, loginWithHeaders("10.0.0.1:40000", "198.51.100.250, 203.0.113.10, 10.0.0.2", "", setupPassword), 429)
	expectSetupStatus(t, loginWithHeaders("10.0.0.1:40001", "203.0.113.20, 10.0.0.2", "", setupPassword), 204)

	// 2. 直连且未在 trusted_proxies 内的客户端 C（198.51.100.50）即使轮换伪造 X-Forwarded-For / X-Real-IP，仍按真实连接地址计数。
	for i := range 5 {
		fake := fmt.Sprintf("203.0.113.%d", 100+i)
		expectSetupStatus(t, loginWithHeaders("198.51.100.50:50000", fake, fake, "wrong-password"), 401)
	}
	expectSetupStatus(t, loginWithHeaders("198.51.100.50:50001", "203.0.113.199", "203.0.113.199", setupPassword), 429)
}

func TestTrustedProxyUnifiedAcrossSetupLoginAndConnect(t *testing.T) {
	// Part 1 & 2: 验证 setup_handlers.go (/setup) 与 local_auth_handlers.go (/auth/password/login) 共用可信代理提取逻辑。
	g, h, _, token := setupFixture(t)
	g.Cfg.TrustedProxies = []string{"127.0.0.1", "10.0.0.0/8"}

	submitSetup := func(remote, xff, realIP, tok string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{
			"token":     tok,
			"email":     "admin@example.test",
			"password":  setupPassword,
			"publicURL": setupOrigin,
		})
		return setupRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = remote
			if xff != "" {
				r.Header.Set("X-Forwarded-For", xff)
			}
			if realIP != "" {
				r.Header.Set("X-Real-IP", realIP)
			}
			h.ServeHTTP(w, r)
		}), "POST", "/setup", setupOrigin, string(body), nil)
	}

	// 可信代理后客户端 A（203.0.113.11）提交错误初始化口令被限流（403 -> 429）。
	expectSetupStatus(t, submitSetup("127.0.0.1:30000", "198.51.100.99, 203.0.113.11", "", "wrong-token"), 403)
	expectSetupStatus(t, submitSetup("127.0.0.1:30000", "198.51.100.88, 203.0.113.11", "", token), 429)

	// 直连不可信客户端（198.51.100.77）伪造转发头提交错误口令后轮换伪造头重试，同样命中同一连接地址限流（429）。
	expectSetupStatus(t, submitSetup("198.51.100.77:30000", "203.0.113.61", "203.0.113.61", "wrong-token"), 403)
	expectSetupStatus(t, submitSetup("198.51.100.77:30001", "203.0.113.62", "203.0.113.62", token), 429)

	// 同一可信代理后的真实管理员客户端 B（203.0.113.22）不受影响，成功完成初始化（200）。
	expectSetupStatus(t, submitSetup("127.0.0.1:30001", "203.0.113.22", "", token), 200)

	// 初始化完成后，验证无 X-Forwarded-For 时经 X-Real-IP 的登录限流隔离。
	loginRealIP := func(remote, realIP, password string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"email": "admin@example.test", "password": password})
		return setupRequest(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.RemoteAddr = remote
			r.Header.Set("X-Real-IP", realIP)
			h.ServeHTTP(w, r)
		}), "POST", "/auth/password/login", setupOrigin, string(body), nil)
	}
	for range 5 {
		expectSetupStatus(t, loginRealIP("127.0.0.1:31000", "203.0.113.31", "wrong-password"), 401)
	}
	expectSetupStatus(t, loginRealIP("127.0.0.1:31000", "203.0.113.31", setupPassword), 429)
	expectSetupStatus(t, loginRealIP("127.0.0.1:31001", "203.0.113.32", setupPassword), 204)

	// Part 3: 验证 connect_handlers.go (/connect/exchange) 共用同一套可信代理提取逻辑。
	g2, h2, _, bob := newSelfhostSecurityEnv(t, connectTestURL)
	g2.Cfg.TrustedProxies = []string{"10.0.0.0/8"}
	t.Cleanup(func() {
		_ = g2.Access.Close()
		connectAttempts.Lock()
		defer connectAttempts.Unlock()
		for _, ip := range []string{"203.0.113.41", "203.0.113.42", "198.51.100.60"} {
			delete(connectAttempts.peers, ip)
		}
	})

	exchangeWithHeaders := func(code, remote, xff, realIP string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(connectExchangeInput{Code: code, Hostname: "test-laptop", Client: "api"})
		r := httptest.NewRequest("POST", "/connect/exchange", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.RemoteAddr = remote
		if xff != "" {
			r.Header.Set("X-Forwarded-For", xff)
		}
		if realIP != "" {
			r.Header.Set("X-Real-IP", realIP)
		}
		w := httptest.NewRecorder()
		h2.ServeHTTP(w, r)
		return w
	}

	badCode := strings.Repeat("Z", 43)
	// 可信代理后客户端 A（203.0.113.41）连续 20 次失败后触发 429，轮换最左侧伪造 XFF 无法绕过。
	for i := range connectAttemptsPerMinute {
		xff := fmt.Sprintf("198.51.100.%d, 203.0.113.41, 10.0.0.2", i+1)
		if w := exchangeWithHeaders(badCode, "10.0.0.1:41000", xff, ""); w.Code != 401 {
			t.Fatalf("proxied connect attempt %d status = %d, want 401", i, w.Code)
		}
	}
	if w := exchangeWithHeaders(badCode, "10.0.0.1:41000", "198.51.100.250, 203.0.113.41, 10.0.0.2", ""); w.Code != 429 {
		t.Fatalf("expected 429 for rate-limited proxied client A, got %d", w.Code)
	}

	// 同一可信代理后的客户端 B（203.0.113.42）仍可正常兑换有效接入码（201）。
	issued := issueConnectForTest(h2, bob, connectTestURL, "application/json", "")
	var issuedData struct{ Code string }
	if issued.Code != 201 || json.Unmarshal(issued.Body.Bytes(), &issuedData) != nil {
		t.Fatalf("issue connect code failed: %d", issued.Code)
	}
	if w := exchangeWithHeaders(issuedData.Code, "10.0.0.1:41001", "203.0.113.42, 10.0.0.2", ""); w.Code != 201 {
		t.Fatalf("expected 201 for independent proxied client B, got %d", w.Code)
	}

	// 直连不可信客户端 C（198.51.100.60）轮换伪造转发头，20 次失败后第 21 次仍触发 429。
	for i := range connectAttemptsPerMinute {
		fake := fmt.Sprintf("203.0.113.%d", 200+i)
		if w := exchangeWithHeaders(badCode, "198.51.100.60:42000", fake, fake); w.Code != 401 {
			t.Fatalf("direct spoofed connect attempt %d status = %d, want 401", i, w.Code)
		}
	}
	if w := exchangeWithHeaders(badCode, "198.51.100.60:42001", "203.0.113.254", "203.0.113.254"); w.Code != 429 {
		t.Fatalf("expected 429 for direct client spoofing forwarded headers, got %d", w.Code)
	}
}
