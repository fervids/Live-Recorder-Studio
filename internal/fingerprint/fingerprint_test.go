package fingerprint

import (
	"strings"
	"testing"
)

func TestDefaultProfileCoherence(t *testing.T) {
	p := DefaultProfile()
	if p.Version != "136" || p.Build != "136.0.7103.92" {
		t.Errorf("version/build = %s/%s", p.Version, p.Build)
	}
	// curl_cffi's native chrome136 target is a macOS build: UA and hints
	// must tell the macOS story.
	if p.OSName != "macOS" || p.PlatformHint != `"macOS"` {
		t.Errorf("os = %s hint = %s", p.OSName, p.PlatformHint)
	}
	ua := p.UserAgent()
	if !strings.Contains(ua, "Macintosh; Intel Mac OS X 10_15_7") || !strings.Contains(ua, "Chrome/136.0.7103.92") {
		t.Errorf("UA = %q", ua)
	}
	if p.ImpersonateTarget() != "chrome136" {
		t.Errorf("impersonate = %s", p.ImpersonateTarget())
	}
}

func TestMajorOSCoherence(t *testing.T) {
	p151 := NewProfile("152", "en-US", "chrome152", true, "auto", "1")
	if p151.OSName != "Windows" || !strings.Contains(p151.UserAgent(), "Windows NT 10.0") {
		t.Errorf("152 os/ua = %s %q", p151.OSName, p151.UserAgent())
	}
	// Unknown major coerces to the default (never a network-fetched spec).
	p999 := NewProfile("999", "en-US", "", true, "auto", "1")
	if p999.Version != "136" {
		t.Errorf("coerced version = %s, want 136", p999.Version)
	}
	// chrome136 spelling accepted.
	p2 := NewProfile("chrome136", "en-US", "", true, "auto", "1")
	if p2.Version != "136" {
		t.Errorf("chrome136 spelling version = %s", p2.Version)
	}
}

func TestHeadersKinds(t *testing.T) {
	p := DefaultProfile()
	// API kind: neutral, no browser hints/fetch metadata.
	api := p.HeadersFor(KindAPI, "https://tikrec.example/sign", "")
	for k := range api {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, "sec-fetch-") || strings.HasPrefix(lk, "sec-ch-ua") || lk == "origin" || lk == "cookie" {
			t.Errorf("API headers leak %q", k)
		}
	}
	// Media kind: no-cors video fetch shape, origin-only referer.
	media := p.HeadersFor(KindMedia, "https://pull.example/stream.flv", "https://www.tiktok.com/@x/live?y=1")
	if media["Sec-Fetch-Dest"] != "video" || media["Sec-Fetch-Mode"] != "no-cors" {
		t.Errorf("media headers = %v", media)
	}
	if media["Referer"] != "https://www.tiktok.com/" {
		t.Errorf("media referer = %q, want origin root only", media["Referer"])
	}
	if _, hasOrigin := media["Origin"]; hasOrigin {
		t.Error("media must not carry Origin")
	}
	// XHR to webcast: default referer is the TikTok root, same-site.
	xhr := p.HeadersFor(KindXHR, "https://webcast.tiktok.com/webcast/room/info/?aid=1988", "")
	if xhr["Sec-Fetch-Site"] != "same-site" {
		t.Errorf("xhr site = %q", xhr["Sec-Fetch-Site"])
	}
	if xhr["Origin"] != "https://www.tiktok.com" {
		t.Errorf("xhr origin = %q", xhr["Origin"])
	}
	if xhr["Sec-Ch-Ua"] == "" {
		t.Error("xhr missing Sec-Ch-Ua")
	}
	// FullHeaders nav without referer: Sec-Fetch-Site none and no Referer.
	nav := p.FullHeaders(KindNav, "https://www.tiktok.com/@x", "")
	if nav["Sec-Fetch-Site"] != "none" {
		t.Errorf("nav site = %q", nav["Sec-Fetch-Site"])
	}
	if _, hasRef := nav["Referer"]; hasRef {
		t.Error("nav with site=none must not carry Referer")
	}
}

func TestSiteRelation(t *testing.T) {
	cases := []struct{ url, ref, want string }{
		{"https://www.tiktok.com/@x", "", "none"},
		{"https://www.tiktok.com/@x", "https://www.tiktok.com/live", "same-origin"},
		{"https://webcast.tiktok.com/a", "https://www.tiktok.com/", "same-site"},
		{"https://pull.example.com/a", "https://www.tiktok.com/", "cross-site"},
	}
	for _, tc := range cases {
		if got := SiteRelation(tc.url, tc.ref); got != tc.want {
			t.Errorf("SiteRelation(%q,%q) = %q want %q", tc.url, tc.ref, got, tc.want)
		}
	}
}
