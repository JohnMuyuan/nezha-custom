package singleton

import (
	"net/netip"
	"strings"
)

// Agents reach the dashboard on the same port as browsers, so that port is
// usually open to the internet even when the site itself sits behind a proxy. A
// real-IP header is therefore evidence only when the connection comes from a
// proxy; anyone else could name a fresh address per request, or a victim's.

// LocalProxyRanges are peers on the same host or private network.
var LocalProxyRanges = []string{
	"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10",
	"169.254.0.0/16", "fc00::/7", "fe80::/10",
}

// cloudflareRanges is https://www.cloudflare.com/ips/. They are accepted only for
// CF-Connecting-IP, which Cloudflare always overwrites.
var cloudflareRanges = []string{
	"173.245.48.0/20", "103.21.244.0/22", "103.22.200.0/22", "103.31.4.0/22", "141.101.64.0/18",
	"108.162.192.0/18", "190.93.240.0/20", "188.114.96.0/20", "197.234.240.0/22", "198.41.128.0/17",
	"162.158.0.0/15", "104.16.0.0/13", "104.24.0.0/14", "172.64.0.0/13", "131.0.72.0/22",
	"2400:cb00::/32", "2606:4700::/32", "2803:f800::/32", "2405:b500::/32", "2405:8100::/32",
	"2a06:98c0::/29", "2c0f:f248::/32",
}

var (
	localProxyPrefixes = mustParsePrefixes(LocalProxyRanges)
	cloudflarePrefixes = mustParsePrefixes(cloudflareRanges)
)

func mustParsePrefixes(raw []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(raw))
	for _, s := range raw {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func prefixesContain(prefixes []netip.Prefix, addr netip.Addr) bool {
	for _, p := range prefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// GinTrustedProxies returns LocalProxyRanges plus any valid IP/CIDR entries
// configured in trusted_proxies so Gin's c.ClientIP() (used by access logs and
// interactive session audit records) stays consistent with waf.RealIp.
// Malformed entries in config.yaml are skipped instead of crashing startup.
func GinTrustedProxies() []string {
	out := make([]string, 0, len(LocalProxyRanges)+4)
	out = append(out, LocalProxyRanges...)
	if Conf == nil || Conf.Config == nil {
		return out
	}
	for _, raw := range Conf.TrustedProxies {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		if single, err := netip.ParseAddr(raw); err == nil {
			out = append(out, single.Unmap().WithZone("").String())
			continue
		}
		if prefix, err := netip.ParsePrefix(raw); err == nil {
			out = append(out, prefix.Masked().String())
		}
	}
	return out
}

// TrustsRealIPHeader reports whether a connection from peer may state the client
// address in header. Proxies on other public addresses go into trusted_proxies.
func TrustsRealIPHeader(peer, header string) bool {
	addr, err := netip.ParseAddr(strings.TrimSpace(peer))
	if err != nil {
		return false
	}
	addr = addr.Unmap().WithZone("")
	if prefixesContain(localProxyPrefixes, addr) ||
		strings.EqualFold(header, "CF-Connecting-IP") && prefixesContain(cloudflarePrefixes, addr) {
		return true
	}
	if Conf == nil || Conf.Config == nil {
		return false
	}
	for _, raw := range Conf.TrustedProxies {
		raw = strings.TrimSpace(raw)
		if single, err := netip.ParseAddr(raw); err == nil && single.Unmap() == addr {
			return true
		}
		if prefix, err := netip.ParsePrefix(raw); err == nil && prefix.Contains(addr) {
			return true
		}
	}
	return false
}
