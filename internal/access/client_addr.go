package access

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientAddr returns the caller's full address. Forwarded headers count only
// when the connection comes from a trusted proxy; hops are read from right to
// left, up to the first one that is not a trusted proxy.
func ClientAddr(remote string, header http.Header, trusted []netip.Prefix) (netip.Addr, bool) {
	remoteIP, ok := parseRemoteAddr(remote)
	if !ok {
		return netip.Addr{}, false
	}
	if !isTrustedProxy(remoteIP, trusted) || header == nil {
		return remoteIP, true
	}
	if values := header.Values("X-Forwarded-For"); hasNonEmptyHeader(values) {
		if ip, ok := extractXFFClientIP(values, trusted); ok {
			return ip, true
		}
		return remoteIP, true
	}
	if values := header.Values("X-Real-IP"); len(values) == 1 {
		if ip, ok := parseForwardedAddr(values[0]); ok {
			return ip, true
		}
	}
	return remoteIP, true
}

// KnownClientAddr is ClientAddr for showing to a person: it reports false when
// the caller cannot be told from a proxy, where ClientAddr falls back to the
// address of the connection.
func KnownClientAddr(remote string, header http.Header, trusted []netip.Prefix) (netip.Addr, bool) {
	remoteIP, ok := parseRemoteAddr(remote)
	if !ok {
		return netip.Addr{}, false
	}
	forwarded, real := header.Values("X-Forwarded-For"), header.Values("X-Real-IP")
	if !isTrustedProxy(remoteIP, trusted) {
		return remoteIP, !hasNonEmptyHeader(forwarded) && !hasNonEmptyHeader(real) && !hasNonEmptyHeader(header.Values("Forwarded"))
	}
	if hasNonEmptyHeader(forwarded) {
		return extractXFFClientIP(forwarded, trusted)
	}
	if len(real) == 1 {
		return parseForwardedAddr(real[0])
	}
	return netip.Addr{}, false
}

// ClientIP is the address that key allowlists, last-used records and request
// records refer to.
func (s *Service) ClientIP(r *http.Request) string {
	ip, ok := ClientAddr(r.RemoteAddr, r.Header, s.cfg.TrustedProxyPrefixes())
	if !ok {
		return ""
	}
	return ip.String()
}

// extractXFFClientIP 从右向左逐跳剥离可信代理，返回最右侧第一个不在可信代理列表内的合法 IP。
// 若所有跳均为可信代理中的合法 IP，则返回最左侧合法 IP；若剥离途中遇到非法项则立即中止并回退。
func extractXFFClientIP(values []string, trusted []netip.Prefix) (netip.Addr, bool) {
	parts := strings.Split(strings.Join(values, ","), ",")
	var leftmost netip.Addr
	var haveValid bool
	for i := len(parts) - 1; i >= 0; i-- {
		ip, ok := parseForwardedAddr(parts[i])
		if !ok {
			return netip.Addr{}, false
		}
		if !isTrustedProxy(ip, trusted) {
			return ip, true
		}
		leftmost = ip
		haveValid = true
	}
	return leftmost, haveValid
}

// hasNonEmptyHeader 判断同名请求头切片中是否包含非空白内容。
func hasNonEmptyHeader(values []string) bool {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

// parseRemoteAddr 解析 RemoteAddr（host:port）中的对端 IP 并剥离映射前缀与网卡作用域。
func parseRemoteAddr(remote string) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return netip.Addr{}, false
	}
	return NormalizeAddr(host)
}

// NormalizeAddr reads an address in the form it is compared and recorded in:
// without an IPv4 mapping and without a zone.
func NormalizeAddr(text string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(text)
	if err != nil {
		return netip.Addr{}, false
	}
	return ip.Unmap().WithZone(""), true
}

// parseForwardedAddr 解析转发头中的单个纯 IP 地址（拒绝端口、空值与网卡作用域）。
func parseForwardedAddr(raw string) (netip.Addr, bool) {
	tok := strings.TrimSpace(raw)
	if tok == "" {
		return netip.Addr{}, false
	}
	ip, err := netip.ParseAddr(tok)
	if err != nil || !ip.IsValid() || ip.Zone() != "" {
		return netip.Addr{}, false
	}
	return ip.Unmap(), true
}

// isTrustedProxy 判断 IP 是否命中任一可信代理网段前缀。
func isTrustedProxy(ip netip.Addr, trusted []netip.Prefix) bool {
	if len(trusted) == 0 {
		return false
	}
	unmapped := ip.Unmap().WithZone("")
	for _, p := range trusted {
		if p.Contains(unmapped) {
			return true
		}
		if p.Addr().Is4In6() && p.Bits() >= 96 {
			if netip.PrefixFrom(p.Addr().Unmap(), p.Bits()-96).Contains(unmapped) {
				return true
			}
		}
	}
	return false
}
