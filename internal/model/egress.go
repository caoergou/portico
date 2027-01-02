// Named network egress profiles are resolved separately from channel configuration.
package model

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/caoergou/tollarch/internal/egress"
	"github.com/caoergou/tollarch/internal/manifest"
	"github.com/caoergou/tollarch/internal/provider"
)

const proxyPrefix = "TOLLARCH_CHANNEL_PROXY_"

// DefaultMaxResponseBytes bounds upstream response bodies read through egress.
const DefaultMaxResponseBytes int64 = 64 << 20

// DefaultResponseHeaderTimeout and DefaultStreamIdleTimeout bound response
// header acquisition and idle gaps between streamed response chunks without
// truncating valid long-running streams by total wall-clock duration.
const (
	DefaultResponseHeaderTimeout = 10 * time.Minute
	DefaultStreamIdleTimeout     = 90 * time.Second
)

var (
	maxEgressResponseBytes     atomic.Int64
	responseHeaderTimeoutNanos atomic.Int64
	streamIdleTimeoutNanos     atomic.Int64
)

func init() {
	maxEgressResponseBytes.Store(DefaultMaxResponseBytes)
	responseHeaderTimeoutNanos.Store(int64(DefaultResponseHeaderTimeout))
	streamIdleTimeoutNanos.Store(int64(DefaultStreamIdleTimeout))
	credentialTokenTransport = DoChannelRequest
}

// SetStreamIdleTimeout overrides the per-read idle timeout applied to outbound
// response bodies and returns the previous duration. Non-positive disables it.
func SetStreamIdleTimeout(d time.Duration) time.Duration {
	return time.Duration(streamIdleTimeoutNanos.Swap(int64(d)))
}

// SetResponseHeaderTimeout overrides the pre-header wait timeout in
// DoChannelRequest and returns the previous duration. Non-positive disables it.
func SetResponseHeaderTimeout(d time.Duration) time.Duration {
	return time.Duration(responseHeaderTimeoutNanos.Swap(int64(d)))
}

// RedirectDirectEgressForTest redirects outbound dials on the "direct" profile
// to a local TLS test listener so cross-package gateway tests can exercise the
// full official-hostname DoChannelRequest pipeline without external network I/O.
func RedirectDirectEgressForTest(addr string, tlsConfig *tls.Config) func() {
	if !testing.Testing() {
		panic("RedirectDirectEgressForTest is only permitted in go test")
	}
	originalLookup := lookupEgressIPs
	lookupEgressIPs = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	client, err := clientForProfile("direct")
	if err != nil {
		panic(err)
	}
	transport := client.Transport.(*http.Transport)
	originalDial := transport.DialContext
	originalTLS := transport.TLSClientConfig
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}
	transport.TLSClientConfig = tlsConfig
	return func() {
		client.CloseIdleConnections()
		lookupEgressIPs = originalLookup
		transport.DialContext = originalDial
		transport.TLSClientConfig = originalTLS
	}
}

var proxyName = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

var managedProxyName = regexp.MustCompile(`^proxy-[a-z0-9][a-z0-9-]{0,57}$`)

func IsManagedProxy(name string) bool { return managedProxyName.MatchString(name) }

func ValidProxyProfile(name string) bool {
	return name == "" || name == "system" || name == "direct" || proxyName.MatchString(name) || IsManagedProxy(name)
}

func namedProxy(name string) (*url.URL, error) {
	if !proxyName.MatchString(name) {
		return nil, errors.New("invalid channel proxy profile name")
	}
	u, err := url.Parse(os.Getenv(proxyPrefix + name))
	if err != nil || u.Hostname() == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, errors.New("channel proxy profile is missing or invalid")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
		return u, nil
	}
	return nil, errors.New("channel proxy profile uses an unsupported protocol")
}

func CheckProxyProfile(name string) error {
	if name == "" || name == "system" || name == "direct" {
		return nil
	}
	_, err := namedProxy(name)
	return err
}

// ChannelRuntimeTag binds verification to the credential and the effective
// outbound proxy. Only the keyed digest leaves this package. A keyless direct
// route has no runtime secrets to bind.
func ChannelRuntimeTag(profile, endpoint, credentialEnv string, signingKey []byte, overrides ...*url.URL) string {
	var proxy *url.URL
	var err error
	switch profile {
	case "", "system":
		var req *http.Request
		req, err = http.NewRequest(http.MethodPost, endpoint, nil)
		if err == nil && http.DefaultTransport.(*http.Transport).Proxy != nil {
			proxy, err = http.DefaultTransport.(*http.Transport).Proxy(req)
		}
	case "direct":
	default:
		if len(overrides) > 0 && overrides[0] != nil {
			proxy = overrides[0]
		} else {
			proxy, err = namedProxy(profile)
		}
	}
	if err != nil {
		return "unavailable"
	}
	credential := os.Getenv(credentialEnv)
	if credential == "" && proxy == nil {
		return ""
	}
	address := ""
	if proxy != nil {
		address = proxy.String()
	}
	mac := hmac.New(sha256.New, signingKey)
	_ = json.NewEncoder(mac).Encode([2]string{credential, address})
	return hex.EncodeToString(mac.Sum(nil))
}

// ProxyProfiles returns displayable names only.
func ProxyProfiles() []string {
	profiles := []string{"system", "direct"}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if name, ok := strings.CutPrefix(key, proxyPrefix); ok && proxyName.MatchString(name) && CheckProxyProfile(name) == nil {
			profiles = append(profiles, name)
		}
	}
	sort.Strings(profiles[2:])
	return profiles
}

// Carry only bounded, printable supplier IDs to the attempt ledger.
func captureRequestID(h http.Header, src http.Header) {
	id := src.Get("X-Request-Id")
	if id == "" {
		id = src.Get("Request-Id")
	}
	if id == "" || len(id) > 160 {
		return
	}
	for _, c := range id {
		if c < 33 || c > 126 {
			return
		}
	}
	h.Set("X-Request-Id", id)
}

type proxyClient struct {
	address string
	client  *http.Client
}

var proxyClients = struct {
	sync.Mutex
	entries map[string]proxyClient
	managed map[string]string // the address of each saved proxy, with its credentials
}{entries: make(map[string]proxyClient)}

// Separate connection pools prevent an HTTP/2 connection opened through one
// egress path from being reused on a different path to the same provider.
func clientForProfile(name string, overrides ...*url.URL) (*http.Client, error) {
	if name == "" {
		name = "system"
	}
	if name == "direct" {
		return clientForResolved("direct", "", nil), nil
	}
	if name == "system" {
		return clientForSystemDefault(), nil
	}
	var proxyURL *url.URL
	if len(overrides) > 0 && overrides[0] != nil {
		proxyURL = overrides[0]
	} else {
		var err error
		proxyURL, err = namedProxy(name)
		if err != nil {
			return nil, err
		}
	}
	return clientForResolved(name, proxyURL.String(), proxyURL), nil
}

func clientForSystemDefault() *http.Client {
	proxyClients.Lock()
	defer proxyClients.Unlock()
	prev := proxyClients.entries["system"]
	if prev.client != nil && prev.address == "system-default" {
		return prev.client
	}
	tr := newEgressTransport()
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   egressDialControl,
	}
	tr.DialContext = egress.Dial(dialer.DialContext)
	c := &http.Client{Transport: tr, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	proxyClients.entries["system"] = proxyClient{address: "system-default", client: c}
	if prev.client != nil {
		prev.client.CloseIdleConnections()
	}
	return c
}

// SetManagedProxies names the saved proxies as they are now. The client of a
// deleted or changed one is forgotten with its credentials.
func SetManagedProxies(saved map[string]*url.URL) {
	managed := make(map[string]string, len(saved))
	for id, u := range saved {
		if u != nil {
			managed[id] = u.String()
		}
	}
	proxyClients.Lock()
	defer proxyClients.Unlock()
	proxyClients.managed = managed
	for id, entry := range proxyClients.entries {
		if IsManagedProxy(id) && managed[id] != entry.address {
			delete(proxyClients.entries, id)
			entry.client.CloseIdleConnections()
		}
	}
}

func clientForResolved(cacheKey, proxyAddress string, proxyURL *url.URL) *http.Client {
	proxyClients.Lock()
	defer proxyClients.Unlock()
	prev := proxyClients.entries[cacheKey]
	if prev.client != nil && prev.address == proxyAddress {
		return prev.client
	}
	tr := newEgressTransport()
	dialControl := egressDialControl
	if proxyURL != nil {
		// All dialed hops for a proxied client target the admin-configured proxy endpoint itself.
		dialControl = egressProxyDialControl
		tr.Proxy = http.ProxyURL(proxyURL)
	} else {
		tr.Proxy = nil
	}
	dialer := &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control:   dialControl,
	}
	tr.DialContext = egress.Dial(dialer.DialContext)
	c := &http.Client{Transport: tr, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	if IsManagedProxy(cacheKey) && proxyClients.managed[cacheKey] != proxyAddress {
		// The request started before the proxy was deleted or changed. It keeps
		// its route, and nothing of the old proxy is kept after it.
		tr.DisableKeepAlives = true
		return c
	}
	proxyClients.entries[cacheKey] = proxyClient{address: proxyAddress, client: c}
	if prev.client != nil {
		prev.client.CloseIdleConnections()
	}
	return c
}

// ResetProxyClients closes idle connections for all cached proxy clients and clears the cache.
func ResetProxyClients() {
	proxyClients.Lock()
	entries := proxyClients.entries
	proxyClients.managed = nil
	proxyClients.entries = make(map[string]proxyClient)
	proxyClients.Unlock()
	for _, entry := range entries {
		if entry.client != nil {
			entry.client.CloseIdleConnections()
		}
	}
}

var errPublicDemo = fmt.Errorf("%w: %w", ErrBlockedAddress, egress.ErrPublicDemo)

// These errors contain no endpoint or proxy credentials. A transport failure
// after acquiring a connection cannot establish whether the provider ran the POST.
var (
	ErrProviderNotReached = errors.New("could not connect to the model provider")
	ErrProxyNotReached    = errors.New("could not connect to the outbound proxy")
	ErrAcceptanceUnknown  = errors.New("the provider may have accepted the request; its outcome is unknown")
	ErrBlockedAddress     = errors.New("outbound destination address is blocked by security policy")
	ErrRedirectBlocked    = errors.New("outbound redirect blocked")
	ErrResponseTooLarge   = errors.New("upstream response exceeded size limit")
	ErrStreamIdleTimeout  = errors.New("upstream stream idle timeout exceeded")
)

var (
	teredoPrefix   = netip.MustParsePrefix("2001::/32")
	nat64WellKnown = netip.MustParsePrefix("64:ff9b::/96")
	nat64Local     = netip.MustParsePrefix("64:ff9b:1::/48")
	sixToFour      = netip.MustParsePrefix("2002::/16")

	cgnatPrefix = netip.MustParsePrefix("100.64.0.0/10")

	// neverAllowEgressPrefixes stays blocked for both destinations and proxies even under env overrides.
	neverAllowEgressPrefixes = []netip.Prefix{
		netip.MustParsePrefix("169.254.0.0/16"),     // link-local & cloud metadata (169.254.169.254, 169.254.170.2)
		netip.MustParsePrefix("fe80::/10"),          // IPv6 link-local
		netip.MustParsePrefix("fd00:ec2::254/128"),  // AWS IPv6 IMDS
		netip.MustParsePrefix("100.100.100.200/32"), // Alibaba Cloud metadata
		netip.MustParsePrefix("0.0.0.0/8"),          // unspecified
		netip.MustParsePrefix("::/128"),             // IPv6 unspecified
		netip.MustParsePrefix("255.255.255.255/32"), // broadcast
		netip.MustParsePrefix("224.0.0.0/4"),        // IPv4 multicast
		netip.MustParsePrefix("ff00::/8"),           // IPv6 multicast
	}

	blockedEgressPrefixes = []netip.Prefix{
		netip.MustParsePrefix("10.0.0.0/8"),    // RFC 1918
		netip.MustParsePrefix("172.16.0.0/12"), // RFC 1918
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("fc00::/7"),     // IPv6 ULA
		cgnatPrefix,                           // CGNAT
		netip.MustParsePrefix("192.0.0.0/24"), // IETF protocol assignments
		netip.MustParsePrefix("192.0.2.0/24"), // TEST-NET-1
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("198.18.0.0/15"), // benchmark
		netip.MustParsePrefix("240.0.0.0/4"),   // reserved
		netip.MustParsePrefix("2001:db8::/32"), // documentation
	}
)

var lookupEgressIPs = func(ctx context.Context, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

func allowLoopback() bool {
	return os.Getenv("TOLLARCH_ALLOW_LOOPBACK_EGRESS") == "1"
}

func egressAllowedCIDRs() []netip.Prefix {
	raw := strings.TrimSpace(os.Getenv("TOLLARCH_EGRESS_ALLOW_CIDRS"))
	if raw == "" {
		return nil
	}
	var out []netip.Prefix
	for _, item := range strings.Split(raw, ",") {
		tok := strings.TrimSpace(item)
		if tok == "" {
			continue
		}
		if p, err := netip.ParsePrefix(tok); err == nil {
			out = append(out, p)
			continue
		}
		if ip, err := netip.ParseAddr(tok); err == nil {
			ip = ip.Unmap()
			out = append(out, netip.PrefixFrom(ip, ip.BitLen()))
		}
	}
	return out
}

func ipInPrefixes(addr netip.Addr, prefixes []netip.Prefix) bool {
	if len(prefixes) == 0 {
		return false
	}
	unmapped := addr.Unmap()
	for _, p := range prefixes {
		if p.Contains(addr) || p.Contains(unmapped) {
			return true
		}
	}
	return false
}

func unpackEgressIP(addr netip.Addr) (netip.Addr, bool) {
	if addr.Zone() != "" {
		return netip.Addr{}, false
	}
	if addr.Is4In6() {
		return addr.Unmap(), true
	}
	if !addr.Is6() {
		return addr, true
	}
	if teredoPrefix.Contains(addr) {
		return netip.Addr{}, false
	}
	a := addr.As16()
	if nat64WellKnown.Contains(addr) || nat64Local.Contains(addr) {
		return netip.AddrFrom4([4]byte(a[12:16])), true
	}
	if sixToFour.Contains(addr) {
		return netip.AddrFrom4([4]byte(a[2:6])), true
	}
	// Unpack IPv4-compatible ::/96 when not :: or ::1.
	allZeroPrefix := true
	for i := range 12 {
		if a[i] != 0 {
			allZeroPrefix = false
			break
		}
	}
	if allZeroPrefix && (a[12] != 0 || a[13] != 0 || a[14] != 0 || (a[15] != 0 && a[15] != 1)) {
		return netip.AddrFrom4([4]byte(a[12:16])), true
	}
	return addr, true
}

func checkAddr(addr netip.Addr, isProxy bool) error {
	return checkAddrExcept(addr, isProxy, allowLoopback(), egressAllowedCIDRs())
}

// checkAddrExcept takes the exceptions that an operator can make for the egress.
func checkAddrExcept(addr netip.Addr, isProxy, loopback bool, allowCIDRs []netip.Prefix) error {
	if !addr.IsValid() || addr.Zone() != "" {
		return ErrBlockedAddress
	}
	// Check both the outer IPv6 wrapper (e.g. ULA/link-local) and any embedded IPv4.
	if err := checkRawIPWithPolicy(addr, isProxy, loopback, allowCIDRs); err != nil {
		return err
	}
	unpacked, ok := unpackEgressIP(addr)
	if !ok {
		return ErrBlockedAddress
	}
	if unpacked != addr {
		return checkRawIPWithPolicy(unpacked, isProxy, loopback, allowCIDRs)
	}
	return nil
}

func isNeverAllowedRawIP(addr netip.Addr) bool {
	if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, prefix := range neverAllowEgressPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func checkRawIPWithPolicy(addr netip.Addr, isProxy, loopback bool, allowCIDRs []netip.Prefix) error {
	if isNeverAllowedRawIP(addr) {
		return ErrBlockedAddress
	}
	if isProxy {
		if addr.IsLoopback() || addr.IsPrivate() || cgnatPrefix.Contains(addr) || ipInPrefixes(addr, allowCIDRs) {
			return nil
		}
	} else {
		if addr.IsLoopback() {
			if loopback || ipInPrefixes(addr, allowCIDRs) {
				return nil
			}
			return ErrBlockedAddress
		}
		if ipInPrefixes(addr, allowCIDRs) {
			return nil
		}
		if addr.IsPrivate() {
			return ErrBlockedAddress
		}
	}
	for _, prefix := range blockedEgressPrefixes {
		if prefix.Contains(addr) {
			return ErrBlockedAddress
		}
	}
	return nil
}

func isAmbiguousNumericHost(host string) bool {
	if _, err := strconv.ParseUint(host, 0, 64); err == nil {
		return true
	}
	parts := strings.Split(host, ".")
	if len(parts) == 0 || len(parts) > 4 {
		return false
	}
	for _, part := range parts {
		if part == "" {
			return false
		}
		if strings.HasPrefix(part, "0x") || strings.HasPrefix(part, "0X") {
			if len(part) <= 2 {
				return false
			}
			for _, r := range part[2:] {
				if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')) {
					return false
				}
			}
			continue
		}
		for _, r := range part {
			if r < '0' || r > '9' {
				return false
			}
		}
	}
	return true
}

func checkEgressHost(ctx context.Context, host string, resolveDNS bool) error {
	return checkHost(ctx, host, resolveDNS, false)
}

func checkProxyHost(ctx context.Context, host string, resolveDNS bool) error {
	return checkHost(ctx, host, resolveDNS, true)
}

func checkHost(ctx context.Context, host string, resolveDNS, isProxy bool) error {
	clean := strings.TrimSuffix(strings.TrimSpace(host), ".")
	if clean == "" {
		return ErrBlockedAddress
	}
	if ip, err := netip.ParseAddr(clean); err == nil {
		return checkAddr(ip, isProxy)
	}
	if strings.EqualFold(clean, "localhost") || strings.HasSuffix(strings.ToLower(clean), ".localhost") {
		if !isProxy && !allowLoopback() && !ipInPrefixes(netip.MustParseAddr("127.0.0.1"), egressAllowedCIDRs()) {
			return ErrBlockedAddress
		}
		return nil
	}
	if isAmbiguousNumericHost(clean) {
		return ErrBlockedAddress
	}
	if resolveDNS {
		if ips, err := lookupEgressIPs(ctx, clean); err == nil {
			for _, ip := range ips {
				if err := checkAddr(ip, isProxy); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func dialControlCheck(address string, isProxy bool) error {
	if limited, err := egress.Check(address); limited {
		return err
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return ErrBlockedAddress
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return ErrBlockedAddress
	}
	return checkAddr(ip, isProxy)
}

func egressDialControl(_, address string, _ syscall.RawConn) error {
	return dialControlCheck(address, false)
}

func egressProxyDialControl(_, address string, _ syscall.RawConn) error {
	return dialControlCheck(address, true)
}

var systemProxyFunc = func(req *http.Request) (*url.URL, error) {
	if tr, ok := http.DefaultTransport.(*http.Transport); ok && tr.Proxy != nil {
		return tr.Proxy(req)
	}
	return nil, nil
}

func resolveRequestProxy(m *manifest.Manifest, req *http.Request) (*url.URL, error) {
	if m != nil {
		switch {
		case m.ProxyURL != nil:
			return m.ProxyURL, nil
		case m.ProxyProfile != "" && m.ProxyProfile != "direct" && m.ProxyProfile != "system":
			return namedProxy(m.ProxyProfile)
		case m.ProxyProfile == "direct":
			return nil, nil
		}
	}
	return systemProxyFunc(req)
}

func validateAndResolveRequest(m *manifest.Manifest, req *http.Request) (*url.URL, error) {
	if req == nil || req.URL == nil {
		return nil, errors.New("invalid outbound request")
	}
	if req.URL.User != nil || req.URL.Hostname() == "" || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return nil, errors.New("outbound request requires an HTTP(S) destination without userinfo")
	}
	proxyURL, err := resolveRequestProxy(m, req)
	if err != nil {
		return nil, err
	}
	if limited, err := egress.Check(req.URL.Host); limited {
		if err == nil && proxyURL != nil {
			_, err = egress.Check(proxyURL.Host) // a proxy only when it is the simulated provider
		}
		if err != nil {
			return nil, errPublicDemo
		}
		return proxyURL, nil
	}
	if proxyURL != nil {
		if err := checkProxyHost(req.Context(), proxyURL.Hostname(), true); err != nil {
			return nil, err
		}
	}
	if err := checkEgressHost(req.Context(), req.URL.Hostname(), proxyURL == nil); err != nil {
		return nil, err
	}
	return proxyURL, nil
}

func sanitizeOutboundRequest(m *manifest.Manifest, req *http.Request) *http.Request {
	out := req.Clone(req.Context())
	out.Header.Del("Cookie")
	upstreamKey := ""
	if m != nil {
		upstreamKey = m.Secret("api_key")
	}
	if vals := out.Header.Values("Authorization"); len(vals) > 0 {
		if upstreamKey == "" || len(vals) != 1 || vals[0] != "Bearer "+upstreamKey {
			out.Header.Del("Authorization")
		}
	}
	if vals := out.Header.Values("X-Api-Key"); len(vals) > 0 {
		if upstreamKey == "" || len(vals) != 1 || vals[0] != upstreamKey {
			out.Header.Del("X-Api-Key")
		}
	}
	// 同步校验并清理非当前上游凭证或多值的 X-Goog-Api-Key，防止跨源或调用方密钥外泄（INV-07 / S3）。
	if vals := out.Header.Values("X-Goog-Api-Key"); len(vals) > 0 {
		if upstreamKey == "" || len(vals) != 1 || vals[0] != upstreamKey {
			out.Header.Del("X-Goog-Api-Key")
		}
	}
	return out
}

// credentialTokenTransport 指向统一出站函数，仅允许包内单测替换以模拟官方 OAuth token 端点。
// 在 init 中赋值以避免与 DoChannelRequest 的初始化环。
var credentialTokenTransport func(*manifest.Manifest, *http.Request) (*http.Response, error)

// applyUpstreamCredential 是「凭证→鉴权头」解析钩子：在清洗之后、出站之前，
// 按上游官方源把密封凭证解析成正确的鉴权头。各供应商的规则写在 provider 包自己的文件里；
// 解析失败立即返回固定错误，请求不会发出。
// 不改动 SSRF/代理/清洗/禁重定向逻辑；非云预设端点保持原有鉴权头不变。
func applyUpstreamCredential(m *manifest.Manifest, req *http.Request) error {
	if m == nil {
		return nil
	}
	key := m.Secret("api_key")
	if key == "" {
		return nil
	}
	return provider.ResolveCredential(req, key, m, credentialTokenTransport)
}

type boundedReadCloser struct {
	rc        io.ReadCloser
	remaining int64
}

func (b *boundedReadCloser) Read(p []byte) (int, error) {
	if b.remaining <= 0 {
		var probe [1]byte
		n, err := b.rc.Read(probe[:])
		if n > 0 {
			return 0, ErrResponseTooLarge
		}
		if err == nil {
			return 0, io.EOF
		}
		return 0, err
	}
	if int64(len(p)) > b.remaining {
		p = p[:b.remaining]
	}
	n, err := b.rc.Read(p)
	b.remaining -= int64(n)
	return n, err
}

func (b *boundedReadCloser) Close() error { return b.rc.Close() }

type idleTimeoutReadCloser struct {
	rc        io.ReadCloser
	cancel    context.CancelCauseFunc
	idle      time.Duration
	timedOut  atomic.Bool
	closeOnce sync.Once
}

func (r *idleTimeoutReadCloser) Read(p []byte) (int, error) {
	if r.idle <= 0 {
		return r.rc.Read(p)
	}
	var readDone atomic.Bool
	timer := time.AfterFunc(r.idle, func() {
		if readDone.CompareAndSwap(false, true) {
			r.timedOut.Store(true)
			r.cancel(ErrStreamIdleTimeout)
		}
	})
	n, err := r.rc.Read(p)
	readDone.CompareAndSwap(false, true)
	timer.Stop()
	if err != nil && !errors.Is(err, io.EOF) && r.timedOut.Load() {
		return n, ErrStreamIdleTimeout
	}
	return n, err
}

func (r *idleTimeoutReadCloser) Close() error {
	err := r.rc.Close()
	r.closeOnce.Do(func() { r.cancel(nil) })
	return err
}

func DoChannelRequest(m *manifest.Manifest, req *http.Request) (*http.Response, error) {
	if m != nil && m.APIKeyEnv != nil {
		if err := provider.CheckCredentialOrigin(*m.APIKeyEnv, req.URL.String()); err != nil {
			return nil, err
		}
	}
	proxyURL, err := validateAndResolveRequest(m, req)
	if err != nil {
		return nil, err
	}
	var profile string
	var proxyOverride *url.URL
	if m != nil {
		profile = m.ProxyProfile
		proxyOverride = m.ProxyURL
	}
	var c *http.Client
	if profile == "" || profile == "system" {
		if proxyURL != nil {
			c = clientForResolved("system:proxy", proxyURL.String(), proxyURL)
		} else {
			c = clientForResolved("system:direct", "", nil)
		}
	} else {
		c, err = clientForProfile(profile, proxyOverride)
		if err != nil {
			return nil, err
		}
	}
	origCtx := req.Context()
	outReq := sanitizeOutboundRequest(m, req).WithContext(signingIn(origCtx))
	if err := applyUpstreamCredential(m, outReq); err != nil {
		return nil, err
	}
	var connected atomic.Bool
	reqCtx, cancelReq := context.WithCancelCause(origCtx)
	var headersDone atomic.Bool
	var hdrTimedOut atomic.Bool
	var hdrTimer *time.Timer
	if hdrTimeout := time.Duration(responseHeaderTimeoutNanos.Load()); hdrTimeout > 0 {
		hdrTimer = time.AfterFunc(hdrTimeout, func() {
			if headersDone.CompareAndSwap(false, true) {
				hdrTimedOut.Store(true)
				cancelReq(context.DeadlineExceeded)
			}
		})
	}
	exchange := exchangeFrom(origCtx)
	if origCtx.Value(signInKey{}) == nil {
		outReq = outReq.WithContext(origCtx)
	}
	exchange.start(m, outReq)
	// Transport can replace a connection error with a later cancellation
	// while waiting for a dial. Capture the order in the per-call trace.
	// A new address attempt supersedes a failed one.
	var dialFailed, connectedTCP atomic.Bool
	var dialing atomic.Int32
	done := func(err error) {
		dialFailed.Store(err != nil && reqCtx.Err() == nil && !errors.Is(err, context.Canceled))
	}
	trace := &httptrace.ClientTrace{
		DNSDone:      func(info httptrace.DNSDoneInfo) { done(info.Err) },
		ConnectStart: func(string, string) { dialing.Add(1); dialFailed.Store(false) },
		ConnectDone: func(_, _ string, err error) {
			// IPv4 and IPv6 can race. A failed alternative does not
			// establish that the request failed.
			if err == nil {
				connectedTCP.Store(true)
			}
			if dialing.Add(-1) == 0 && !connectedTCP.Load() {
				done(err)
			}
		},
		TLSHandshakeStart: func() { dialFailed.Store(false) },
		TLSHandshakeDone:  func(_ tls.ConnectionState, err error) { done(err) },
		GotConn:           func(httptrace.GotConnInfo) { connected.Store(true) },
	}
	traced := httptrace.WithClientTrace(httptrace.WithClientTrace(reqCtx, exchange.trace()), trace)
	resp, err := c.Do(outReq.WithContext(traced))
	headersDone.CompareAndSwap(false, true)
	if hdrTimer != nil {
		hdrTimer.Stop()
	}
	if err == nil && hdrTimedOut.Load() {
		resp.Body.Close()
		err = context.DeadlineExceeded
	}
	if err == nil {
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			exchange.reply(resp)
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
			resp.Body.Close()
			cancelReq(nil)
			return nil, ErrRedirectBlocked
		}
		bounded := &boundedReadCloser{rc: resp.Body, remaining: maxEgressResponseBytes.Load()}
		resp.Body = &idleTimeoutReadCloser{
			rc:     bounded,
			cancel: cancelReq,
			idle:   time.Duration(streamIdleTimeoutNanos.Load()),
		}
		exchange.reply(resp)
		return resp, nil
	}
	cancelReq(nil)
	result := classifyTransportFailure(err, connected.Load(), origCtx, hdrTimedOut.Load())
	exchange.fail(result, err, dialFailed.Load())
	return nil, result
}

func classifyTransportFailure(err error, connected bool, ctx context.Context, headersTimedOut bool) error {
	if errors.Is(err, egress.ErrPublicDemo) {
		return errPublicDemo
	}
	if errors.Is(err, ErrBlockedAddress) {
		return ErrBlockedAddress
	}
	// Err on the side of preserving the original attempt. Even a failed write
	// can have delivered bytes to the peer before the transport reports it.
	failure := ErrProviderNotReached
	if connected {
		failure = ErrAcceptanceUnknown
	} else {
		var network *net.OpError
		if errors.As(err, &network) && network.Op == "proxyconnect" {
			failure = errors.Join(failure, ErrProxyNotReached)
		}
	}
	if ctx.Err() != nil {
		return errors.Join(failure, ctx.Err())
	}
	if headersTimedOut {
		return errors.Join(failure, context.DeadlineExceeded)
	}
	var timeout interface{ Timeout() bool }
	if errors.As(err, &timeout) && timeout.Timeout() {
		return errors.Join(failure, context.DeadlineExceeded)
	}
	return failure
}
