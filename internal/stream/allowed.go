package stream

import (
	"context"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// Exact hosts (and their subdomains) TikTok serves media from; mirror of
// _ALLOWED_HOSTS (stream.py:88-98). Whole-label matching only: a substring
// test would admit lookalikes such as tiktok.evil.example.
var allowedHosts = []string{
	"tiktok.com",
	"tiktokcdn.com",
	"tiktokcdn-us.com",
	"realcrius.com",
	"ibytedtos.com",
	"byteoversea.com",
	"byteoversea.cn",
	"ttlivecdn.com",
	"byteimg.com",
	// Kick serves live playback from Amazon IVS. Host is validated by the
	// same suffix/DNS rules as every other entry.
	"playback.live-video.net",
}

// dnsLookupIPAddr resolves a host for Allowed. It is a package variable so
// same-package tests can stub DNS and avoid external network lookups.
var dnsLookupIPAddr = func(ctx context.Context, host string) ([]netip.Addr, error) {
	ipAddrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]netip.Addr, 0, len(ipAddrs))
	for _, ia := range ipAddrs {
		addr, _ := netip.AddrFromSlice(ia.IP)
		out = append(out, addr) // invalid Addr stays invalid -> unsafe -> denied
	}
	return out, nil
}

// allowedChecker is the _allowed seam used by PipeAsset; tests replace it
// to fetch from httptest servers (127.0.0.1 is never a real allowed host).
// Production code must leave it set to Allowed.
var allowedChecker = Allowed

// unsafePrefixes mirrors Python ipaddress is_private/is_reserved networks
// that must never be proxied to (stream.py:219-232 _unsafe_address).
var unsafePrefixes = parsePrefixes(
	// IPv4
	"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8",
	"169.254.0.0/16", "172.16.0.0/12", "192.0.0.0/24", "192.0.2.0/24",
	"192.88.99.0/24", "192.168.0.0/16", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "255.255.255.255/32",
	// IPv6
	"::/128", "::1/128", "64:ff9b::/96", "100::/64",
	"2001::/32", "2001:2::/48", "2001:db8::/32", "2001:10::/28",
	"fc00::/7", "fe80::/10",
)

func parsePrefixes(list ...string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		if p, err := netip.ParsePrefix(s); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// unsafeAddress reports whether ip must never be proxied to (mirror of
// _unsafe_address). Unparseable and zone-scoped inputs are unsafe; zone
// suffixes (%eth0) are stripped first, like Python's split("%", 1).
func unsafeAddress(ip string) bool {
	text := strings.Split(ip, "%")[0]
	addr, err := netip.ParseAddr(text)
	if err != nil {
		return true
	}
	return unsafeIPAddr(addr)
}

func unsafeIPAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap() // ::ffff:a.b.c.d is judged as a.b.c.d
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() {
		return true
	}
	for _, p := range unsafePrefixes {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

// Allowed validates a media URL before the local proxy fetches it (mirror
// of _allowed, stream.py:235-267): HTTPS only, no userinfo, whole-label
// host allowlist match, default TLS port, and every DNS answer globally
// routable. DNS failures and empty answers are refused, exactly as in
// Python where getaddrinfo exceptions and empty results both deny.
func Allowed(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	if u.User != nil {
		return false
	}
	host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	if host == "" {
		return false
	}
	hostAllowed := false
	for _, name := range allowedHosts {
		if host == name || strings.HasSuffix(host, "."+name) {
			hostAllowed = true
			break
		}
	}
	if !hostAllowed {
		return false
	}
	// url.Parse already rejects non-numeric ports; an out-of-range or
	// non-443 port is refused like Python's parsed.port check.
	if portStr := u.Port(); portStr != "" {
		port, err := strconv.Atoi(portStr)
		if err != nil || port != 443 {
			return false
		}
	}
	addrs, err := dnsLookupIPAddr(context.Background(), host)
	if err != nil || len(addrs) == 0 {
		return false
	}
	// Every resolved address must be safe: one private record in a mixed
	// A/AAAA answer must not let the connection slip through.
	for _, addr := range addrs {
		if unsafeIPAddr(addr) {
			return false
		}
	}
	return true
}
