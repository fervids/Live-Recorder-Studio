// Package webhook holds the shared webhook URL validation rules used by both
// settings validation (persisting a URL) and notification delivery (POSTing).
package webhook

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// unsafeCIDRs covers special-use IPv4 ranges (CGNAT, benchmarking,
// documentation, reserved, broadcast) beyond netip's private/loopback/link-local
// classification.
var unsafeCIDRs = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("255.255.255.255/32"),
	// IPv6 reserved / documentation / NAT64 / discard / benchmarking ranges.
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:2::/48"),
	netip.MustParsePrefix("2001:10::/28"),
	netip.MustParsePrefix("2001:db8::/32"),
}

// lookupIP is a seam for deterministic DNS results in tests.
var lookupIP = net.LookupIP

func unsafeIP(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	ip = ip.Unmap()
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	for _, p := range unsafeCIDRs {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// validate parses and checks the structural rules plus resolved addresses.
// allowUnresolvable mirrors settings-mode validation: an unresolvable host is
// accepted because it cannot reach an internal service; delivery must set it
// false so lookups actually prove the destination is safe.
func validate(rawURL string, allowUnresolvable bool) bool {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return false
	}
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	if host == "" {
		return false
	}
	if ps := u.Port(); ps != "" {
		if _, err := strconv.Atoi(ps); err != nil {
			return false
		}
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	reservedSuffix := false
	for _, suffix := range []string{".test", ".example", ".invalid"} {
		if host == suffix[1:] || strings.HasSuffix(host, suffix) {
			reservedSuffix = true
			break
		}
	}
	if reservedSuffix && allowUnresolvable {
		return true
	}
	addrs, err := lookupIP(host)
	if err != nil || len(addrs) == 0 {
		return allowUnresolvable
	}
	for _, a := range addrs {
		ip, ok := netip.AddrFromSlice(a)
		if !ok || unsafeIP(ip) {
			return false
		}
	}
	return true
}

// ValidURL reports whether rawURL is acceptable to persist as a webhook URL
// (mirrors the server's settings-mode validation).
func ValidURL(rawURL string) bool { return validate(rawURL, true) }

// ValidForSend reports whether rawURL may actually be POSTed to: it must
// resolve and every resolved address must be outside private/reserved ranges.
// There is no special-case bypass to internal addresses.
func ValidForSend(rawURL string) bool { return validate(rawURL, false) }
