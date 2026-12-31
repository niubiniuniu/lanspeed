package main

import (
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

var cgnat = netip.MustParsePrefix("100.64.0.0/10") // Tailscale 等组网也用这一段

// clientIP 返回访问者地址。只有请求来自本机（同机的 Caddy 等反代）时才采信 X-Forwarded-For。
func clientIP(r *http.Request) netip.Addr {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}
	}
	ip := ap.Addr().Unmap().WithZone("")
	if isOwnAddr(ip) {
		if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
			parts := strings.Split(xff[len(xff)-1], ",")
			fwd, err := netip.ParseAddr(strings.TrimSpace(parts[len(parts)-1]))
			if err != nil {
				return netip.Addr{}
			}
			return fwd.Unmap().WithZone("")
		}
	}
	return ip
}

// isOwnAddr 判断地址是不是本机的。反代写 127.0.0.1 或本机的局域网 IP，都算来自本机。
func isOwnAddr(ip netip.Addr) bool {
	if ip.IsLoopback() {
		return true
	}
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if own, ok := netip.AddrFromSlice(n.IP); ok && own.Unmap() == ip {
				return true
			}
		}
	}
	return false
}

// isPrivate 判断地址是否只在内网有效，这类地址显示出来不会暴露访问者。
func isPrivate(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || cgnat.Contains(ip)
}

// isLAN 判断地址是否属于局域网。
func isLAN(ip netip.Addr) bool {
	if isPrivate(ip) {
		return true
	}
	if !ip.IsValid() || ip.Is4() {
		return false
	}
	// 内网设备常带公网 IPv6：和本机某块网卡同一个 /64 就算局域网。
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		n, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		own, ok := netip.AddrFromSlice(n.IP)
		if !ok || own.Unmap().Is4() || !own.IsGlobalUnicast() {
			continue
		}
		if p, err := own.Prefix(64); err == nil && p.Contains(ip) {
			return true
		}
	}
	return false
}

// accessURLs 列出可以在其他设备上打开的地址。
func accessURLs(a net.Addr) []string {
	tcp, ok := a.(*net.TCPAddr)
	if !ok {
		return []string{a.String()}
	}
	url := func(ip string) string {
		return "http://" + net.JoinHostPort(ip, strconv.Itoa(tcp.Port))
	}
	if !tcp.IP.IsUnspecified() {
		return []string{url(tcp.IP.String())}
	}
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			out = append(out, url(n.IP.String()))
		}
	}
	if len(out) == 0 {
		out = append(out, url("127.0.0.1"))
	}
	return out
}
