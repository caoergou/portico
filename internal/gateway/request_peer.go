package gateway

import (
	"net/http"
	"net/netip"

	"github.com/caoergou/tollarch/internal/access"
)

// requestPeer 从连接对端地址（host:port）提取归一化限流来源。
func requestPeer(remote string) string {
	return requestPeerFromHeaders(remote, nil, nil)
}

// clientPeer 提取当前请求的客户端限流来源，统一供登录、初始化与接入码交换使用。
func (g *Gateway) clientPeer(r *http.Request) string {
	if r == nil {
		return ""
	}
	var trusted []netip.Prefix
	if g != nil && g.Cfg != nil {
		trusted = g.Cfg.TrustedProxyPrefixes()
	}
	return requestPeerFromHeaders(r.RemoteAddr, r.Header, trusted)
}

// clientAddress 返回可以给人核对的客户端 IP。分不清是客户端还是代理时返回 false。
func (g *Gateway) clientAddress(r *http.Request) (netip.Addr, bool) {
	return access.KnownClientAddr(r.RemoteAddr, r.Header, g.Cfg.TrustedProxyPrefixes())
}

// requestPeerFromHeaders 将 access.ClientAddr 解析出的真实客户端地址归一化为限流来源。
func requestPeerFromHeaders(remote string, header http.Header, trusted []netip.Prefix) string {
	ip, ok := access.ClientAddr(remote, header, trusted)
	if !ok {
		return ""
	}
	return normalizePeerIP(ip)
}

// normalizePeerIP 将地址归一化为限流桶键：IPv4 返回点分十进制，IPv6 返回 /64 掩码前缀。
func normalizePeerIP(ip netip.Addr) string {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() {
		return ""
	}
	if ip.Is6() {
		return netip.PrefixFrom(ip, 64).Masked().String()
	}
	return ip.String()
}
