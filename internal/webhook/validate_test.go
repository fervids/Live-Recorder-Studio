package webhook

import (
	"errors"
	"net"
	"testing"
)

func withLookup(t *testing.T, fn func(string) ([]net.IP, error)) {
	t.Helper()
	orig := lookupIP
	lookupIP = fn
	t.Cleanup(func() { lookupIP = orig })
}

func TestValidURLStructuralRules(t *testing.T) {
	withLookup(t, func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	})
	cases := []struct {
		url  string
		want bool
	}{
		{"", false},
		{"http://hooks.example.org/x", false},
		{"https://user:pass@hooks.example.org/x", false},
		{"https://hooks.example.org:notaport/x", false},
		{"https://", false},
		{"https://hooks.example.org/x", true},
		{"https://hooks.example.org./x", true},
		{"https://notify.test/x", true},
		{"https://sub.example/x", true},
		{"https://invalid/x", true},
	}
	for _, tc := range cases {
		if got := ValidURL(tc.url); got != tc.want {
			t.Errorf("ValidURL(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}

func TestValidURLSafeAddressRules(t *testing.T) {
	cases := []struct {
		ip       string
		validURL bool
	}{
		{"127.0.0.1", false},
		{"10.0.0.5", false},
		{"192.168.1.1", false},
		{"172.16.0.1", false},
		{"169.254.169.254", false},
		{"100.64.0.1", false},
		{"192.0.2.1", false},
		{"198.51.100.1", false},
		{"203.0.113.1", false},
		{"240.0.0.1", false},
		{"::1", false},
		{"fc00::1", false},
		{"fe80::1", false},
		{"64:ff9b::7f00:1", false},
		{"2001:db8::1", false},
		{"93.184.216.34", true},
		{"2606:2800:220:1:248:1893:25c8:1946", true},
	}
	for _, tc := range cases {
		addr := net.ParseIP(tc.ip)
		withLookup(t, func(string) ([]net.IP, error) { return []net.IP{addr}, nil })
		target := "https://hooks.example.org/x"
		if got := ValidURL(target); got != tc.validURL {
			t.Errorf("ValidURL(%s) = %v, want %v", tc.ip, got, tc.validURL)
		}
		wantSend := tc.validURL
		if got := ValidForSend(target); got != wantSend {
			t.Errorf("ValidForSend(%s) = %v, want %v", tc.ip, got, wantSend)
		}
	}
}

func TestValidForSendRequiresResolution(t *testing.T) {
	withLookup(t, func(string) ([]net.IP, error) {
		return nil, errors.New("no such host")
	})
	if !ValidURL("https://unresolvable.invalid/x") {
		t.Error("ValidURL should accept unresolvable host (settings mode)")
	}
	if ValidForSend("https://unresolvable.invalid/x") {
		t.Error("ValidForSend must reject unresolvable host")
	}
	if ValidForSend("https://hooks.test/x") {
		t.Error("ValidForSend must reject reserved suffix that cannot resolve")
	}
}

func TestValidatorsRejectAnyUnsafeAddress(t *testing.T) {
	withLookup(t, func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("127.0.0.1")}, nil
	})
	if ValidForSend("https://hooks.example.org/x") {
		t.Error("ValidForSend must reject a host resolving to both public and loopback")
	}
	if ValidURL("https://hooks.example.org/x") {
		t.Error("ValidURL must reject any unsafe resolved address")
	}
}
